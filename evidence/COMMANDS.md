# Commands that produced the recorded evidence

All commands ran from the repository root. Host: Windows 11, PowerShell 7, Go
1.24.13 and Go 1.27.1 (module target go 1.22, dependencies vendored, built with
`-mod=vendor`), Python 3.11, GNU Make 4.4.1. Container runs: Linux amd64,
Go 1.22.9, golang:1.22.9-bookworm, `--network none --cpus 4 --memory 6g`, see
docker/README.md and evidence/docker/ENV.txt. Logs and JSON reports use
repository-relative paths; `make sanitize` normalises them.

| Command | Exit code | Output file |
| --- | --- | --- |
| `make grade ARM=reference` | 0 | evidence/grade/reference.json |
| `make grade ARM=starter` | 2 (make reports grade exit 1) | evidence/baseline/starter.json |
| `make baseline` | 0 | evidence/baseline/{starter,reference}.json |
| `make mutants` | 0 | evidence/mutants/{S1..S4}.{patch,json}, summary.json |
| `python scripts/anticheat.py --patch solution/reference.patch --out evidence/anticheat.json` | 0 | evidence/anticheat.json |
| `python scripts/anticheat.py --patch scripts/anticheat-selftest-bad.patch --out evidence/anticheat-selftest.json` | 1 | evidence/anticheat-selftest.json |
| `python scripts/anticheat.py --patch scripts/anticheat-selftest-scope.patch` | 1 | stdout |
| `python scripts/grade.py --arm candidate --patch evidence/model-run/candidate.patch --out evidence/model-run/grade.json` | 1 | evidence/model-run/grade.json (model trial v1 against the 13-scenario starter) |
| `make check-ws ARM=reference` | 0 | evidence/frames/reference.json (3/3) |
| `make frames` | 0 | evidence/frames/ws-reference.json + 3 frame transcripts replayed with 0 problems |
| `make docker-build` | 0 | bramble-grade:local (golang:1.22.9-bookworm, vendor mode, GOPROXY=off) |
| `make docker-ref` | 0 | evidence/docker/{reference.json,reference.log} (19/19, `--network none --cpus 4 --memory 6g`) |
| `make docker-starter` | 1 | evidence/docker/{starter.json,starter.log} (1/19) |
| `make docker-compose` | 0 | evidence/docker/{compose.log,compose-reference.json,compose-starter.json} (postgres/nats/redis healthy on an internal network; reference 19/19, starter 1/19) |
| `make docker-deps-check` | 0 | evidence/docker/deps-check.log (pinned images, health, reachability, egress blocked) |
| `make docker-env` | 0 | evidence/docker/ENV.txt (docker/compose versions, image digests, container runtime, OOM probe) |
| `make sanitize` | 0 | normalises evidence logs to UTF-8 LF with repository-relative paths |

The per-run JSON and log files listed above are the authoritative records; the
console transcript of the round-2 rerun was not kept as a separate file.

The model trial itself ran in a separate scratch copy of `environment/workspace` plus `instruction.md` only (not shipped); `evidence/model-run/candidate.patch` is the diff that first copy produced (13-scenario starter, 10/13). A second trial against the 19-scenario starter is recorded under `evidence/model-run/` (`MODEL-RUN-v2.md`, `candidate-v2.patch`, `grade-v2.json`, `grade-v2.log`): after regenerating the patch against the published starter it graded 14/19, exit 1. That baseline was not pristine (it resumed from the trial's own round-1 code) and is disclosed in `MODEL-RUN-v2.md`.

A third trial against the 19-scenario starter is recorded as `evidence/model-run/{PROMPT-v3.md,JOURNAL-v3.md,SUMMARY-v3.md,candidate-v3.patch,grade-v3.json,grade-v3.log,anticheat-v3.json,MODEL-RUN-v3.md}`. It started from a pristine copy of `environment/workspace` plus the published `instruction.md`, did every build/vet/test inside `golang:1.22.9-bookworm` with `--network none --cpus 4 --memory 6g`, and the hidden grade ran in the same image: command `python3 scripts/grade.py --arm candidate --patch evidence/model-run/candidate-v3.patch --out evidence/model-run/grade-v3.json` (with `GOFLAGS=-mod=vendor GOPROXY=off GOTOOLCHAIN=local GOSUMDB=off`), exit 1, 17/19 passed; failures `cutover_barrier` and `fanout_backpressure`. See `MODEL-RUN-v3.md` for the failure analysis.

The starter arm exits 1 on purpose: an empty submission must not pass.

Console transcripts of the reference, baseline and mutant runs are stored next
to the JSON as `*.log` files where present; the JSON reports carry the same
per-scenario detail.

## Scale and performance evidence (M4)

Run from the repository root with Go 1.27 and Python 3.11 on PATH. All paths
written by the tools are repository-relative.

| Command | Exit code | Output file |
| --- | --- | --- |
| `make seed` | 0 | evidence/scale/seed-{metadata,subset,full}.{json,log} |
| `make scale-evidence` | 0 | evidence/scale/{reference,starter}.json, scale-evidence.log |
| `make check-cutover300 ARM=reference` | 0 | evidence/scale/reference-cutover300.json |
| `make check-ackloss ARM=reference` | 0 | evidence/scale/reference-ackloss.json |
| `make check-fanout ARM=reference` | 0 | evidence/scale/reference-fanout.json |
| `make grade ARM=reference` | 0 | evidence/grade/reference.json (19/19) |
| `make grade ARM=starter` | 2 (make reports grade exit 1) | evidence/grade/starter.json (1/19) |
| `make perf` | 0 | evidence/perf/perf.json, perf.log |

`evidence/scale/checkpoints.log` is the combined transcript of the eight
commands above; `evidence/scale/scale-evidence.log` is the transcript of the
two-arm scale run. The starter failures are expected: the unfinished gateway
answers `not_implemented` for lease and mailbox operations.

Seed timings from the recorded run: metadata 0.466 s (3 files, 2,670,792
bytes), subset 0.010 s (7 files, 45,141 bytes), full 6.762 s (35 files,
256,191,132 bytes, 2,000,000 history records); all `verified=true` and
reproducible across runs.

Performance from the recorded run (`evidence/perf/perf.json`): 500
concurrent appends by 8 workers at 859.6 ops/s (p50 5.75 ms, p95 27.84 ms,
p99 30.76 ms); 10 paged syncs of 500 messages at 114.4 pages/s (p50 7.86 ms,
p95 18.21 ms, p99 19.50 ms); 50 serial appends at 95.9 ops/s (p50 8.03 ms,
p95 26.43 ms, p99 27.42 ms).

Not measured: the full 2,000,000-record tier was never loaded into the
gateway; no latency, throughput or memory claim is made for it. See
`docs/SCALE.md` and `docs/PERF.md`.