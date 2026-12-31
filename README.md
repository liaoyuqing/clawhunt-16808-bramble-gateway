# Bramble gateway - ultra long horizon task environment (ClawHunt 16808)

A Harbor-style task package for a large-scale migration in the instant-messaging
domain: move a single-process chat gateway to a partitioned gateway with durable
tenant ownership, contiguous per-tenant sequence numbers, an idempotent legacy
bridge, a zero-loss tenant cutover and a rollback path.

Delivered for ClawHunt order 16808 by account IronForge. Everything here is
synthetic and original; see `licenses/SOURCES.md`.

## Quick start

Requirements: Go 1.22+ on PATH, Python 3, git, GNU make. No network and no
third-party Go modules are needed. On Windows run from PowerShell with the same
environment.

```
make grade ARM=reference    # 13/13 scenarios PASS, exit 0
make grade ARM=starter      # 1/13 (legacy_smoke only), exit 1
make grade ARM=candidate PATCH=path/to/your.patch
make baseline               # writes evidence/baseline/{starter,reference}.json
make mutants                # S1-S4, each must be caught; writes evidence/mutants/
make anticheat PATCH=solution/reference.patch
make check-mailbox ARM=starter   # milestone checkpoints (see milestones.yaml)
make check-fence ARM=reference
make check-cutover ARM=reference
```

`ARM=starter` grades the untouched skeleton, `ARM=reference` applies
`solution/reference.patch` first, `ARM=candidate` applies `PATCH=<file>`.
The grader exits 0 only when every scenario passes.

## Layout

| Path | Contents |
| --- | --- |
| instruction.md | task statement given to the worker/model |
| environment/workspace | starter Go module (the only tree the candidate edits) |
| environment/scenarios | 13 hidden grading scenarios |
| environment/cmd/grade | grader binary source; JSON report + PASS/FAIL lines |
| solution/reference.patch | reference implementation as a patch (applies to environment/workspace) |
| solution/reference/overlay | the same reference files in readable form |
| scripts/grade.py | build + grade orchestration for starter/reference/candidate |
| scripts/mutants.py | applies S1-S4 wrong implementations and grades them |
| scripts/anticheat.py | patch scanner for cheating patterns |
| milestones.yaml | milestone breakdown with needs, check, artifact |
| docs/graph.mmd | Mermaid dependency graph of milestones and scenarios |
| docs/ | design, mutation notes, model trial and audit notes |
| evidence/ | recorded runs: grade, baseline, mutants, model-run, timeline, audit |
| licenses/ | MIT, CC BY 4.0 and source/authorization notes |

## Scenario list (hidden tests)

legacy_smoke, lease_exclusive, lease_expiry_fence, lease_handover_fence,
seq_contiguous, sync_paging, sync_snapshot_tail, dedupe_client_msg,
bridge_idempotent, cutover_atomic, cutover_barrier, rollback_preserves,
restart_sequence. Each scenario starts real gateway processes built from the
workspace under test, drives them over HTTP `/op` and inspects reports the
gateway itself produces.

## Evidence summary (see evidence/ for the recorded JSON and console logs)

- reference: 13/13 PASS, all_pass=true, exit 0
- starter (empty submission): 1/13 PASS (legacy_smoke only), exit 1
- mutants S1-S4: 4/4 caught, each by at least one failing scenario
- model trial: one real bounded trial against the starter, recorded under
  evidence/model-run/ with the candidate patch and grade result
- audit: scripts/anticheat.py clean on the reference patch, and it reports
  violations on two deliberately cheating sample patches

## Design notes

See `docs/DESIGN.md` for the mailbox/lease/cutover model and why each hidden
scenario exists. See `docs/MUTANTS.md` for the four mutants and the assertion
each one trips.
