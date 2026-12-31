# Performance and backpressure

`scripts/perf.py` benchmarks a built gateway over its HTTP `/op` endpoint
with no third-party dependencies. It copies `environment/workspace` to a
temporary directory, applies `solution/reference.patch` when `--arm
reference` is selected, builds `./cmd/gateway`, starts it with an ephemeral
loopback address, and writes a `bramble-perf-report/1` JSON report plus a
`perf.log` transcript to repository-relative paths.

## Phases

| Phase | What it measures |
| --- | --- |
| `append_concurrent` | N records appended by W worker threads to one tenant; per-request latency and aggregate ops/s |
| `sync_paged` | Reading the tenant back in pages of P; validates the total count and that every record appears once |
| `sync_tail` | 20 tail polls at the final cursor; confirms an empty, stable tail |
| `append_serial` | S records appended sequentially, isolating per-request latency from contention |

Latency percentiles are computed over per-request wall time and reported in
milliseconds as `p50`, `p95`, `p99`, `min`, `max`, `mean`. Throughput is
`ops_per_second` = record count divided by phase wall time.

## Recorded run

Reference arm, 500 records, 8 workers, page size 50, 50 serial records, as
produced by `make perf` and stored as `evidence/perf/perf.json` and
`evidence/perf/perf.log`. The table reproduces the recorded run on the
Windows 11 / Go 1.27 host. The two earlier repeats during development
measured 472.1 and 518.8 append ops/s with p95 33.4 and 32.3 ms, so latency
tails vary noticeably between runs while the order of magnitude is stable:

| Phase | Ops/s | p50 ms | p95 ms | p99 ms | max ms | wall s |
| --- | --- | --- | --- | --- | --- | --- |
| append_concurrent (500 records, 8 workers) | 859.6 | 5.753 | 27.839 | 30.761 | 33.588 | 0.582 |
| sync_paged (10 pages, 500 messages, page 50) | 114.4 | 7.862 | 18.211 | 19.495 | 19.816 | 0.087 |
| sync_tail (20 polls) | - | 1.797 | 20.415 | 24.747 | 25.830 | - |
| append_serial (50 records) | 95.9 | 8.028 | 26.428 | 27.417 | 27.457 | 0.521 |

The report carries the exact numbers from the run; the table is a summary.
Note the spread between p50 and p99: every request is a fresh TCP
connection and the store serialises appends behind a mutex, so tail latency
is dominated by connection setup and fsync, not by queueing.

## Slow-consumer backpressure

The `fanout_backpressure` scenario in `environment/scenarios/scale.go`
proves the fanout claim: 199 healthy subscribers and one slow subscriber that
never reads, 50 appended messages, and a set of assertions that together mean
a slow consumer cannot stall publishers or lose messages for anyone else:

- every append is acknowledged individually, the burst completes in under
  10 s, and no single ack takes longer than 3 s;
- all 199 fast subscribers receive seq 1..50 with matching text, room and
  sender within 20 s;
- the slow subscriber can reconnect and `sync` from its subscription cursor
  to recover all 50 messages with `has_more=false`;
- the HTTP `mail.sync` path agrees: 50 records, no duplicate ids.

## Limits of these numbers

These figures describe one process on one machine with a local filesystem
and no network latency. They are not a claim about production throughput, a
multi-node cluster, or the 2,000,000-record tier described in
`docs/SCALE.md`. The slow-consumer scenario tests bounded buffering and a
publish path that never blocks on a subscriber; it does not test a specific
queue depth or memory ceiling.
