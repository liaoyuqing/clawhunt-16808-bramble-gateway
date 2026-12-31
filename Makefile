# Bramble gateway task package
# Requires: Go >= 1.22 on PATH, python3, git, GNU make.
PY ?= python
ARM ?= starter
PATCH ?=

.PHONY: test-old grade baseline mutants anticheat check-mailbox check-fence check-cutover trace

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
