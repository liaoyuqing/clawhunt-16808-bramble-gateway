# Mutation testing notes

`make mutants` (or `python scripts/mutants.py`) applies four wrong implementations
to the reference tree, one at a time, and grades each build with the same
hidden scenarios used for the reference. A mutant counts as caught when the
grader exits non-zero and at least one scenario fails. Patches and per-mutant
grade reports are written to `evidence/mutants/`.

| ID | Wrong implementation | Scenarios that fail |
| --- | --- | --- |
| S1 | Tenant sequence from an in-process counter (`localSeq`) instead of the durable log | requirement failures on epoch handover and restart: `lease_expiry_fence`, `lease_handover_fence`, `restart_sequence` (prefixes restart at 1) |
| S2 | `Sync` treats the cursor as inclusive (>=) | `sync_paging`, `sync_snapshot_tail` and any scenario that pages with `All` |
| S3 | Dedupe key is the message text instead of `client_msg_id` | `dedupe_client_msg` first, cascading into the rest |
| S4 | `CommitCutover` flips and returns the epoch/mark without waiting for in-flight writes | `cutover_barrier`: the snapshot taken immediately after cutover returns does not yet contain all in-flight records |

Result of the recorded run: 4/4 caught, `all_caught: true` in
`evidence/mutants/summary.json`.

Why S4 needed a grader change: the first version of `cutover_barrier` only
checked the returned mark after all writers had finished, so 'flip then wait'
still passed. The scenario now snapshots the prefix immediately after cutover
returns and requires all in-flight records to be visible at that instant —
the mark is a promise that the data is readable, not a future reservation.

Mutants are intentionally small and local so that each failed scenario maps
to one broken guarantee. Each patch file contains the complete diff against
the reference tree.
