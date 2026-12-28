# pg-queue-oriole

A Postgres job queue, one transaction left open for an hour, and three storage setups.

In 2015 Brandur Leach wrote [Postgres Job Queues & Failure By MVCC](https://brandur.org/postgres-queues):
a single long-running transaction stops Postgres from cleaning up finished jobs, the workers
spend more and more time stepping over dead rows, and the queue falls behind. Supabase now
lists job queues as a workload where [OrioleDB](https://github.com/orioledb/orioledb) should help,
because it keeps old row versions in an undo log instead of the table. This repo runs the same
queue on:

| arm | server | table |
|---|---|---|
| `heap17` | `orioledb/orioledb:latest-pg17` (PostgreSQL 17.11 + OrioleDB 1.10.3) | `USING heap` |
| `oriole17` | same image | `USING orioledb` |
| `heap19` | `postgres:19` (PostgreSQL 19.0) | `USING heap` |

## The workload

- A producer inserts 500 jobs a second.
- 8 workers claim a job with `FOR UPDATE SKIP LOCKED`, set it to `running`, then delete it.
- At minute 10 a `REPEATABLE READ` transaction runs `SELECT 1` and stays open for 60 minutes.
- Every 5 seconds a row goes to `results/<arm>-<utc time>.csv`: backlog, claim latency
  (p50/p99/max), table and index size, dead tuples, oldest `backend_xmin` age, and for
  OrioleDB the undo it keeps and the number of pages in the table's tree.

The claim query is the one in [`queue.go`](queue.go). The partial index
`jobs (id) WHERE status = 'queued'` is what the workers scan.

## Running it

Needs Docker and Go 1.26.

```sh
./run.sh heap17   -duration 90m -hold-at 10m -hold-for 60m
./run.sh oriole17 -duration 90m -hold-at 10m -hold-for 60m
./run.sh heap19   -duration 90m -hold-at 10m -hold-for 60m

python3 -m venv .venv && .venv/bin/pip install matplotlib
.venv/bin/python plot.py results
```

Each run starts from a fresh container. `run.sh` writes the server version and image digest
next to the CSV. On a laptop, run it under `caffeinate -ims` (macOS) or the timings break when
the machine sleeps. The `wall_unix` column shows a gap if that happened.

Both containers get 4 CPUs, 4 GB of memory, `shared_buffers=1GB` and `max_wal_size=8GB`. The
OrioleDB image also gets `orioledb.main_buffers=1GB` and keeps its default
`orioledb.undo_buffers=256MB`, so the OrioleDB arm has more memory to work with.
