package main

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"log"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	readDBStats = `SELECT
	pg_table_size('jobs'),
	pg_indexes_size('jobs'),
	coalesce((SELECT n_dead_tup FROM pg_stat_user_tables WHERE relname = 'jobs'), 0),
	coalesce((SELECT max(age(backend_xmin)) FROM pg_stat_activity), 0)`
	readOrioleStats = `SELECT
	(SELECT coalesce(sum(lastusedlocation - minprocretainlocation), 0)::bigint FROM orioledb_get_undo_meta()),
	(SELECT coalesce(sum(count), 0)::bigint FROM orioledb_tree_stat('jobs')),
	(SELECT dead FROM orioledb_index_rows('jobs_pkey'::regclass))`
)

var header = []string{
	"elapsed_s", "holding", "enqueued", "completed", "backlog",
	"claims", "claim_p50_ms", "claim_p99_ms", "claim_max_ms", "empty_polls",
	"table_bytes", "index_bytes", "undo_retained_bytes", "tree_pages", "dead_tuples", "xmin_age", "stats_ms",
	"wall_unix", "repeat_claims", "empty_deletes",
}

type stats struct {
	enqueued   atomic.Int64
	completed  atomic.Int64
	emptyPolls atomic.Int64
	holding    atomic.Bool

	repeatClaims atomic.Int64
	emptyDeletes atomic.Int64

	mu     sync.Mutex
	claims []time.Duration
	seen   map[int64]struct{}
}

func (s *stats) noteClaimedID(id int64) {
	s.mu.Lock()
	_, again := s.seen[id]
	if s.seen == nil {
		s.seen = make(map[int64]struct{})
	}
	s.seen[id] = struct{}{}
	s.mu.Unlock()
	if again && s.repeatClaims.Add(1) <= 5 {
		log.Printf("job %d claimed a second time", id)
	}
}

func (s *stats) recordClaim(d time.Duration) {
	s.mu.Lock()
	s.claims = append(s.claims, d)
	s.mu.Unlock()
}

func (s *stats) takeClaims() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := s.claims
	s.claims = nil
	return taken
}

type dbStats struct {
	tableBytes   int64
	indexBytes   int64
	undoRetained int64
	treePages    int64
	deadTuples   int64
	xminAge      int64
	took         time.Duration
}

func record(ctx context.Context, pool *pgxpool.Pool, cfg config, st *stats, out io.Writer) error {
	w := csv.NewWriter(out)
	if err := w.Write(header); err != nil {
		return err
	}
	start := time.Now()
	ticker := time.NewTicker(cfg.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			w.Flush()
			return w.Error()
		case <-ticker.C:
		}
		db, err := queryDBStats(ctx, pool, cfg.am)
		if err != nil {
			return ignoreCancel(ctx, err)
		}
		row := sampleRow(time.Since(start), st, db)
		if err := w.Write(row); err != nil {
			return err
		}
		w.Flush()
		log.Printf("t=%ss hold=%s backlog=%s claims=%s p99=%sms table=%s index=%s undo=%s pages=%s dead=%s stats=%sms repeats=%s empty_deletes=%s",
			row[0], row[1], row[4], row[5], row[7], row[10], row[11], row[12], row[13], row[14], row[16], row[18], row[19])
	}
}

func queryDBStats(ctx context.Context, pool *pgxpool.Pool, am string) (dbStats, error) {
	began := time.Now()
	var db dbStats
	err := pool.QueryRow(ctx, readDBStats).Scan(&db.tableBytes, &db.indexBytes, &db.deadTuples, &db.xminAge)
	if err != nil {
		return db, fmt.Errorf("read db stats: %w", err)
	}
	if am == "orioledb" {
		err = pool.QueryRow(ctx, readOrioleStats).Scan(&db.undoRetained, &db.treePages, &db.deadTuples)
	}
	db.took = time.Since(began)
	if err != nil {
		return db, fmt.Errorf("read orioledb stats: %w", err)
	}
	return db, nil
}

func sampleRow(elapsed time.Duration, st *stats, db dbStats) []string {
	claims := st.takeClaims()
	slices.Sort(claims)
	enqueued, completed := st.enqueued.Load(), st.completed.Load()
	return []string{
		strconv.Itoa(int(elapsed.Seconds())),
		strconv.FormatBool(st.holding.Load()),
		itoa(enqueued), itoa(completed), itoa(enqueued - completed),
		strconv.Itoa(len(claims)),
		ms(percentile(claims, 0.50)), ms(percentile(claims, 0.99)), ms(percentile(claims, 1)),
		itoa(st.emptyPolls.Swap(0)),
		itoa(db.tableBytes), itoa(db.indexBytes), itoa(db.undoRetained), itoa(db.treePages),
		itoa(db.deadTuples), itoa(db.xminAge), ms(db.took),
		itoa(time.Now().Unix()), itoa(st.repeatClaims.Load()), itoa(st.emptyDeletes.Load()),
	}
}

func percentile(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[int(q*float64(len(sorted)-1))]
}

func ms(d time.Duration) string {
	return strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', 2, 64)
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}
