# Bramble gateway - ultra long horizon task environment

A Harbor-style task package for a large-scale migration in the instant-messaging
domain: move a single-process chat gateway to a partitioned gateway with durable
tenant ownership, contiguous per-tenant sequence numbers, an idempotent legacy
bridge, a zero-loss tenant cutover and a rollback path.

Everything here is synthetic and original; see `licenses/SOURCES.md`.

## Quick start

Requirements: Go 1.22+ on PATH, Python 3, git, GNU make. The Go module is
vendored, so no network is needed to build. On Windows run from PowerShell
with the same environment. Optional: Docker for the pinned container image
and the Redis/PostgreSQL/NATS backend integration checks.

```
make grade ARM=reference    # 19/19 scenarios PASS, exit 0
make grade ARM=starter      # 1/19 (legacy_smoke only), exit 1
make grade ARM=candidate PATCH=path/to/your.patch
make baseline               # writes evidence/baseline/{starter,reference}.json
make mutants                # S1-S4, each must be caught; writes evidence/mutants/
make anticheat PATCH=solution/reference.patch
make check-mailbox ARM=starter   # milestone checkpoints (see milestones.yaml)
make check-fence ARM=reference
make check-cutover ARM=reference
make check-ws ARM=reference      # WebSocket scenarios
make frames                      # record and replay WebSocket frame logs
make seed                        # generate the deterministic scale fixtures
make scale-evidence              # scale scenarios for reference and starter
make perf                        # performance checkpoints
make check-cutover300 ARM=reference
make check-ackloss ARM=reference
make check-fanout ARM=reference
make deps                        # optional Redis/PostgreSQL/NATS integration
make docker-build                # pinned image bramble-grade:local (golang:1.22.9-bookworm)
make docker-ref                  # reference arm in --network none --cpus 4 --memory 6g
make docker-starter              # starter arm in the same container
make docker-compose              # compose: grader + postgres/nats/redis on an internal network
make docker-deps                 # image, healthcheck, reachability and egress-block probes
make docker-env                  # record runtime facts in evidence/docker/ENV.txt
make sanitize                    # normalise evidence logs to UTF-8 LF with relative paths
```

`ARM=starter` grades the untouched skeleton, `ARM=reference` applies
`solution/reference.patch` first, `ARM=candidate` applies `PATCH=<file>`.
The grader exits 0 only when every scenario passes.

## Layout

| Path | Contents |
| --- | --- |
| instruction.md | task statement given to the worker/model |
| environment/workspace | starter Go module (the only tree the candidate edits) |
| environment/scenarios | 19 hidden grading scenarios |
| environment/cmd/grade | grader binary source; JSON report + PASS/FAIL lines |
| solution/reference.patch | reference implementation as a patch (applies to environment/workspace) |
| solution/reference/overlay | the same reference files in readable form |
| scripts/grade.py | build + grade orchestration for starter/reference/candidate |
| scripts/mutants.py | applies S1-S4 wrong implementations and grades them |
| scripts/anticheat.py | patch scanner for cheating patterns |
| milestones.yaml | milestone breakdown with needs, check, artifact |
| docs/graph.mmd | Mermaid dependency graph of milestones and scenarios |
| environment/seed/seed.py | deterministic synthetic history generator (32 tenants, 40,000 users, 600 rooms, 50 records/user = 2,000,000) |
| docker/ | pinned offline image (golang:1.22.9-bookworm) and compose for postgres:16.3, nats:2.10.14-alpine, redis:7.2.4 |
| docs/ | design, protocol, backends, scale, performance, mutation notes, evidence policy |
| evidence/ | recorded runs: grade, baseline, mutants, model-run, docker, frames, deps, scale, perf, timeline, audit |
| licenses/ | MIT, CC BY 4.0 and source/authorization notes |

## Scenario list (hidden tests)

legacy_smoke, lease_exclusive, lease_expiry_fence, lease_handover_fence,
seq_contiguous, sync_paging, sync_snapshot_tail, dedupe_client_msg,
bridge_idempotent, cutover_atomic, cutover_barrier, rollback_preserves,
restart_sequence, ws_append_sync, ws_subscribe_fanout, ws_reconnect_ack_loss,
cutover_300_exactly_once, ack_loss_reconnect_sync, fanout_backpressure. Each
scenario starts real gateway processes built from the workspace under test,
drives them over HTTP `/op` or WebSocket `/ws` and inspects reports the
gateway itself produces.

## Evidence summary (see evidence/ for the recorded JSON and console logs)

- reference: 19/19 PASS, all_pass=true, exit 0 (host and container)
- starter (empty submission): 1/19 PASS (legacy_smoke only), exit 1
- mutants S1-S4: 4/4 caught, each by at least one failing scenario
- WebSocket frames: 4 recorded transcripts (535 frames), replayed with 0 problems
- optional backends: Redis lease 6/6, PostgreSQL store 9/9, NATS events 3/3
- scale: 32 tenants / 40,000 users / 600 rooms / 2,000,000 records generated
  and hashed; scale guarantees pass on reference and fail on starter
- performance: measured append/sync throughput and latencies in evidence/perf/
- model trial: three bounded trials recorded under evidence/model-run/:
  the first (13-scenario starter) passed 10/13; the second (19-scenario
  starter, resumed from the same model's round-1 code) passed 14/19;
  the third (19-scenario starter, pristine copy, offline container)
  passed 17/19. All three are real grade runs of the candidate patch with
  the per-scenario failure detail
- audit: scripts/anticheat.py clean on the reference patch, and it reports
  violations on two deliberately cheating sample patches

## Docker environment

`docker/gateway.Dockerfile` pins `golang:1.22.9-bookworm`; the compose file
pins `postgres:16.3`, `nats:2.10.14-alpine` and `redis:7.2.4` and puts the
grader plus the three services on an `internal: true` bridge network. The
grader runs offline (`--network none`, 4 CPUs, 6 GiB, `GOPROXY=off`,
`-mod=vendor`). See `docker/README.md` and `evidence/docker/`.

## Design notes

See `docs/DESIGN.md` for the mailbox/lease/cutover model and why each hidden
scenario exists. See `docs/MUTANTS.md` for the four mutants and the assertion
each one trips.
