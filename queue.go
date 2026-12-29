package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	produceTick       = 10 * time.Millisecond
	emptyQueueBackoff = 5 * time.Millisecond

	insertJobs = `INSERT INTO jobs (payload) SELECT repeat('x', 100) FROM generate_series(1, $1::bigint)`
	claimJob   = `UPDATE jobs SET status = 'running', claimed_at = now()
WHERE id = (
	SELECT id FROM jobs
	WHERE status = 'queued'
	ORDER BY id
	LIMIT 1
	FOR UPDATE SKIP LOCKED
)
RETURNING id`
	completeJob = `DELETE FROM jobs WHERE id = $1`
)

func createSchema(ctx context.Context, pool *pgxpool.Pool, am string) error {
	stmts := []string{"DROP TABLE IF EXISTS jobs"}
	if am == "orioledb" {
		stmts = append(stmts, "CREATE EXTENSION IF NOT EXISTS orioledb")
	}
	stmts = append(stmts,
		fmt.Sprintf(`CREATE TABLE jobs (
	id bigserial PRIMARY KEY,
	status text NOT NULL DEFAULT 'queued',
	payload text NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	claimed_at timestamptz
) USING %s`, am),
		"CREATE INDEX jobs_queued_idx ON jobs (id) WHERE status = 'queued'",
	)
	for _, stmt := range stmts {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("schema %q: %w", stmt, err)
		}
	}
	return nil
}

func produce(ctx context.Context, pool *pgxpool.Pool, rate int, st *stats) error {
	start := time.Now()
	ticker := time.NewTicker(produceTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		due := int64(time.Since(start).Seconds()*float64(rate)) - st.enqueued.Load()
		if due <= 0 {
			continue
		}
		if _, err := pool.Exec(ctx, insertJobs, due); err != nil {
			return ignoreCancel(ctx, fmt.Errorf("enqueue %d jobs: %w", due, err))
		}
		st.enqueued.Add(due)
	}
}

func work(ctx context.Context, pool *pgxpool.Pool, st *stats) error {
	for ctx.Err() == nil {
		began := time.Now()
		var id int64
		err := pool.QueryRow(ctx, claimJob).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			st.emptyPolls.Add(1)
			pause(ctx, emptyQueueBackoff)
			continue
		}
		if err != nil {
			return ignoreCancel(ctx, fmt.Errorf("claim job: %w", err))
		}
		st.recordClaim(time.Since(began))
		st.noteClaimedID(id)
		tag, err := pool.Exec(ctx, completeJob, id)
		if err != nil {
			return ignoreCancel(ctx, fmt.Errorf("complete job %d: %w", id, err))
		}
		if tag.RowsAffected() == 0 {
			st.emptyDeletes.Add(1)
		}
		st.completed.Add(1)
	}
	return nil
}

func holdSnapshot(ctx context.Context, pool *pgxpool.Pool, at, hold time.Duration, busy bool, st *stats) error {
	if !pause(ctx, at) {
		return nil
	}
	if busy {
		return runLongQuery(ctx, pool, hold, st)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ignoreCancel(ctx, fmt.Errorf("begin long transaction: %w", err))
	}
	if _, err := tx.Exec(ctx, "SELECT 1"); err != nil {
		return errors.Join(ignoreCancel(ctx, fmt.Errorf("take snapshot: %w", err)), tx.Rollback(context.WithoutCancel(ctx)))
	}
	st.holding.Store(true)
	pause(ctx, hold)
	st.holding.Store(false)
	return tx.Rollback(context.WithoutCancel(ctx))
}

func runLongQuery(ctx context.Context, pool *pgxpool.Pool, hold time.Duration, st *stats) error {
	st.holding.Store(true)
	defer st.holding.Store(false)
	if _, err := pool.Exec(ctx, "SELECT pg_sleep($1)", hold.Seconds()); err != nil {
		return ignoreCancel(ctx, fmt.Errorf("run long query: %w", err))
	}
	return nil
}

func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func ignoreCancel(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}
