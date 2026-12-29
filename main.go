package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"
)

type config struct {
	dsn      string
	am       string
	rate     int
	workers  int
	duration time.Duration
	holdAt   time.Duration
	holdFor  time.Duration
	holdBusy bool
	interval time.Duration
	out      string
}

func parseConfig() (config, error) {
	var c config
	flag.StringVar(&c.dsn, "dsn", "postgres://postgres:bench@localhost:55432/postgres", "connection string")
	flag.StringVar(&c.am, "am", "heap", "table access method of the jobs table: heap or orioledb")
	flag.IntVar(&c.rate, "rate", 500, "jobs enqueued per second")
	flag.IntVar(&c.workers, "workers", 8, "number of workers")
	flag.DurationVar(&c.duration, "duration", 70*time.Minute, "length of the run")
	flag.DurationVar(&c.holdAt, "hold-at", 10*time.Minute, "when the long transaction starts")
	flag.DurationVar(&c.holdFor, "hold-for", time.Hour, "how long the long transaction stays open")
	flag.BoolVar(&c.holdBusy, "hold-busy", false, "hold the snapshot with one long-running query instead of an idle transaction")
	flag.DurationVar(&c.interval, "interval", 5*time.Second, "sampling interval")
	flag.StringVar(&c.out, "out", "results.csv", "CSV file for the samples")
	flag.Parse()
	if c.am != "heap" && c.am != "orioledb" {
		return c, fmt.Errorf("-am must be heap or orioledb, got %q", c.am)
	}
	return c, nil
}

func main() {
	cfg, err := parseConfig()
	if err != nil {
		log.Fatal(err)
	}
	if err := run(cfg); err != nil {
		log.Fatal(err)
	}
}

func run(cfg config) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, cfg.duration)
	defer cancel()

	pool, err := connect(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := createSchema(ctx, pool, cfg.am); err != nil {
		return err
	}
	out, err := os.Create(cfg.out)
	if err != nil {
		return err
	}
	defer out.Close()

	var st stats
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return produce(ctx, pool, cfg.rate, &st) })
	for range cfg.workers {
		g.Go(func() error { return work(ctx, pool, &st) })
	}
	g.Go(func() error { return holdSnapshot(ctx, pool, cfg.holdAt, cfg.holdFor, cfg.holdBusy, &st) })
	g.Go(func() error { return record(ctx, pool, cfg, &st, out) })
	return g.Wait()
}

func connect(ctx context.Context, cfg config) (*pgxpool.Pool, error) {
	pc, err := pgxpool.ParseConfig(cfg.dsn)
	if err != nil {
		return nil, err
	}
	pc.MaxConns = int32(cfg.workers + 3)
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}
