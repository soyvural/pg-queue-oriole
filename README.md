# pg-queue-oriole

One idle transaction, held for an hour, cut a heap job queue from 500 to about 110 jobs a
second and left 1.1 million jobs waiting, on PostgreSQL 17 and 19 alike. On OrioleDB the
queue didn't notice. The undo log grew to 1.4 GB instead.

![Jobs claimed per second](runs/2026-12-28/throughput.png)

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

## Results

One 90-minute run per arm on 28 December 2026, on a MacBook (10 cores, 32 GB) under Docker.
The CSVs, server versions and charts are in [`runs/2026-12-28`](runs/2026-12-28).

| | heap17 | heap19 | oriole17 |
|---|---|---|---|
| jobs claimed per second, first 10 min | 500 | 500 | 500 |
| jobs claimed per second, last 10 min of the hold | 107 | 112 | 500 |
| claim p50, first 10 min | 0.75 ms | 0.84 ms | 0.87 ms |
| claim p50, last 10 min of the hold | 84 ms | 81 ms | 0.86 ms |
| claim p99, first 10 min | 2.3 ms | 2.3 ms | 2.6 ms |
| claim p99, last 10 min of the hold | 103 ms | 102 ms | 2.5 ms |
| largest backlog | 1,121,075 | 1,086,498 | 5 |
| table + indexes at the end of the hold | 492 MB | 499 MB | see below |
| index size 20 min after the hold | 96 MB (1.5 MB before) | 97 MB (1.8 MB before) | see below |
| undo kept at the end of the hold | – | – | 1,418 MB |

![Jobs waiting in the queue](runs/2026-12-28/backlog.png)

![Time to claim one job, p99](runs/2026-12-28/claim_p99.png)

- On both heap arms the backlog went past 1,000 jobs about 5 minutes into the hold. From
  there it grew for the rest of the hour. PostgreSQL 19 behaves the same as 17 here.
- When the transaction closed, the heap workers peaked at 7,600–7,900 jobs a second and
  cleared the backlog in about 200 seconds. The table went back to 1.8 MB. The indexes stayed at
  96–97 MB until the end of the run.
- On OrioleDB the queue did not notice the open transaction. The table's tree never had more
  than 6 pages (49 KB). `pg_table_size` never went above 49 KB and `pg_indexes_size` stayed
  at 8 KB.
- The cost moved to the undo log. It grew at about 394 KB a second, which is about 790 bytes
  for each job that went through the queue. It dropped to almost zero within 5 seconds of the
  transaction ending.

![Size of the jobs table and its indexes](runs/2026-12-28/size.png)

![OrioleDB undo kept for the open snapshot](runs/2026-12-28/undo.png)

### A busy query instead of an idle transaction

`-hold-busy` holds the snapshot with one running `SELECT pg_sleep(...)` instead of an idle
transaction. These are 16-minute runs with a 12-minute hold. The data is in
[`runs/2026-12-28-busy`](runs/2026-12-28-busy).

- heap17: over minutes 7 to 12 of the hold, 273 jobs a second and a 16.0 ms median claim.
  The idle transaction gave 267 jobs a second and 16.4 ms at the same point. The backlog
  reached about 89,000 in both.
- oriole17, five runs: four kept 500 jobs a second with a backlog of 10 at most. In the first
  run (`oriole17-20261228T201631Z`), about 11 minutes into the hold, the tree grew to 531
  pages and the workers completed 14,549 more jobs than were inserted, so some jobs were
  claimed more than once. The four later runs count repeated claims (`repeat_claims`,
  `empty_deletes`) and saw none. I don't know the cause yet.
- The laptop slept after the hold in `oriole17-20261228T212222Z`, so only its hold window is
  usable.

What this does not show:

- One run per arm, on a laptop. The numbers will move on other hardware.
- 1,418 MB of undo is more than the 256 MB of undo buffers, so most of it must have been
  written to undo files. I did not measure disk use.
- OrioleDB tables get their own 1 GB of `main_buffers` and 256 MB of undo buffers. Heap
  tables only use `shared_buffers`.
- Claim latency counts only claims that returned a job.
- OrioleDB is in public beta and its README says it is not recommended for production.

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
.venv/bin/python plot.py results   # or runs/2026-12-28
```

Each run starts from a fresh container. `run.sh` writes the server version and image digest
next to the CSV. On a laptop, run it under `caffeinate -ims` (macOS) or the timings break when
the machine sleeps. The `wall_unix` column shows a gap if that happened.

Both containers get 4 CPUs, 4 GB of memory, `shared_buffers=1GB` and `max_wal_size=8GB`. The
OrioleDB image also gets `orioledb.main_buffers=1GB` and keeps its default
`orioledb.undo_buffers=256MB`, so the OrioleDB arm has more memory to work with.
