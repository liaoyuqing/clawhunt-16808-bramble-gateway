# Bramble gateway task package
# Requires: Go >= 1.22 on PATH, python3, git, GNU make.
PY ?= python
ARM ?= starter
PATCH ?=

.PHONY: test-old grade baseline mutants anticheat check-mailbox check-fence check-cutover trace check-cutover300 check-ackloss check-fanout perf seed scale-evidence check-ws frames deps docker-build docker-grade docker-baseline docker-deps-check docker-ref docker-starter docker-compose docker-env docker-deps sanitize

# Legacy smoke only: the old gateway path must work before the migration.
test-old:
	$(PY) scripts/grade.py --arm starter --only legacy_smoke

# make grade ARM=starter|reference|candidate PATCH=<file>
grade:
	$(PY) scripts/grade.py --arm $(ARM) --patch "$(PATCH)"

# Both baselines: starter must fail the migration cases, reference must pass all.
baseline:
	-$(PY) scripts/grade.py --arm starter --out evidence/baseline/starter.json
	$(PY) scripts/grade.py --arm reference --out evidence/baseline/reference.json

# Four wrong implementations (S1-S4): each must be caught by the grader.
mutants:
	$(PY) scripts/mutants.py

anticheat:
	$(PY) scripts/anticheat.py --patch "$(PATCH)" --out evidence/anticheat.json

check-mailbox:
	$(PY) scripts/grade.py --arm $(ARM) --only seq_contiguous

check-fence:
	$(PY) scripts/grade.py --arm $(ARM) --only lease_expiry_fence

check-cutover:
	$(PY) scripts/grade.py --arm $(ARM) --only cutover_barrier

# Replay of the fixed trace is described in docs/TRACE.md; frames come from the
# deterministic driver and each run records its own transcript under evidence/.
trace:
	$(PY) scripts/grade.py --arm reference --only sync_snapshot_tail --out evidence/grade/trace.json

# Scale and performance checkpoints (see docs/SCALE.md, docs/PERF.md).
check-cutover300:
	$(PY) scripts/grade.py --arm $(ARM) --only cutover_300_exactly_once --out evidence/scale/$(ARM)-cutover300.json

check-ackloss:
	$(PY) scripts/grade.py --arm $(ARM) --only ack_loss_reconnect_sync --out evidence/scale/$(ARM)-ackloss.json

check-fanout:
	$(PY) scripts/grade.py --arm $(ARM) --only fanout_backpressure --out evidence/scale/$(ARM)-fanout.json

# Deterministic seed across the three tiers (metadata / subset / full). Each
# run writes to a private temporary directory, verifies its own hashes and
# removes the data; evidence/scale/ keeps the hashes and timings only.
seed:
	$(PY) environment/seed/seed.py --tier metadata --evidence evidence/scale/seed-metadata.json --log evidence/scale/seed-metadata.log
	$(PY) environment/seed/seed.py --tier subset --evidence evidence/scale/seed-subset.json --log evidence/scale/seed-subset.log
	$(PY) environment/seed/seed.py --tier full --evidence evidence/scale/seed-full.json --log evidence/scale/seed-full.log

# Recorded scale evidence for both arms: reference must pass, starter must fail.
scale-evidence:
	$(PY) scripts/grade.py --arm reference --only cutover_300_exactly_once,ack_loss_reconnect_sync,fanout_backpressure --out evidence/scale/reference.json
	-$(PY) scripts/grade.py --arm starter --only cutover_300_exactly_once,ack_loss_reconnect_sync,fanout_backpressure --out evidence/scale/starter.json

# Throughput and latency benchmark (reference arm, 500 records, 8 writers).
perf:
	$(PY) scripts/perf.py --arm reference --records 500 --workers 8 --page 50 --serial 50 --out evidence/perf/perf.json --log evidence/perf/perf.log
# WebSocket transport: the three deterministic frame scenarios.
check-ws:
	$(PY) scripts/grade.py --arm $(ARM) --only ws_append_sync,ws_subscribe_fanout,ws_reconnect_ack_loss --out evidence/frames/$(ARM).json

# Record and replay the WebSocket frame transcripts under evidence/frames/.
frames:
	$(PY) -c "import os,subprocess,sys; env=dict(os.environ, BRAMBLE_FRAMES_DIR='evidence/frames'); sys.exit(subprocess.call([sys.executable,'scripts/grade.py','--arm','reference','--only','ws_append_sync,ws_subscribe_fanout,ws_reconnect_ack_loss','--out','evidence/frames/ws-reference.json'],env=env))"
	$(PY) scripts/frames.py --dir evidence/frames --replay

# Real-backend integration (Redis 7.2.4, PostgreSQL 16.3, NATS 2.10.14).
deps:
	$(PY) scripts/deps_check.py

# Docker: pinned image golang:1.22.9-bookworm, offline 4 CPU / 6 GiB runs.
docker-build:
	$(PY) scripts/docker_grade.py build
docker-grade:
	$(PY) scripts/docker_grade.py run --arm $(ARM) --out evidence/docker/$(ARM).json
docker-baseline:
	-$(PY) scripts/docker_grade.py run --arm starter
	$(PY) scripts/docker_grade.py run --arm reference
docker-deps-check:
	$(PY) scripts/docker_grade.py deps-check
docker-ref:
	$(PY) scripts/docker_grade.py run --arm reference
docker-starter:
	$(PY) scripts/docker_grade.py run --arm starter
docker-compose:
	$(PY) scripts/docker_grade.py compose --arms reference,starter --log evidence/docker/compose.log
docker-env:
	$(PY) scripts/docker_grade.py env
docker-deps:
	$(PY) scripts/docker_grade.py deps-check

# Normalise recorded evidence logs: UTF-8, LF, repository-relative paths.
sanitize:
	$(PY) scripts/sanitize_evidence.py