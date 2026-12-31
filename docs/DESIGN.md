# Design notes

## Why this is an expert-level transfer task

The difficulty comes from interdependent guarantees, not from volume. A lease
that is not durable breaks restart; a sequence that is not shared between
allocating and flushing writes produces gaps under concurrent cutover; a
fence checked after the lease check returns the wrong error; a cutover that
flips the epoch before waiting acknowledges a mark whose records are not yet
visible; a dedupe key that uses message text instead of the client id drops
distinct messages. Every one of these is visible only through a real process
driven over HTTP, so the hidden scenarios spawn the compiled gateway and
exercise concurrency.

## Mailbox model (reference)

- One JSONL log per tenant under `-data-dir/<tenant>/mailbox.jsonl` and a
  `epoch.json` cutover marker.
- `Append` is two-phase under a per-tenant lock: first it checks the cutover
  fence and lease, then reserves a sequence number and counts the write as
  in flight; the durable flush happens outside the lock and then the record
  becomes visible (`bySeq`), the in-flight counter drops and waiters wake.
  A duplicate key returns the original record with `deduped: true`; a
  concurrent duplicate waits on a condition variable for the first write.
- `Snapshot` and `Sync` expose only the contiguous prefix 1..N. A cursor is
  `c1.<n>` where n is the acknowledged prefix length; a malformed cursor or
  one beyond the prefix is `bad_cursor`.
- `CommitCutover` sets a barrier epoch, waits until `inflight == 0`, then
  writes `epoch.json` with `{epoch, mark}` where `mark` is the last allocated
  sequence. Writes at epochs below the barrier/committed epoch are fenced.

## Leases (reference)

`-lease-dir/leases.json` guarded by a lock file holds one entry per tenant:
`{owner, epoch, expires_at}`. `Acquire` takes a free or expired entry at
`epoch+1`; `Renew`/`Check` require the current owner and a live lease;
`Assign` bumps the epoch to a named owner; `ForceAcquire` takes the entry at
a given epoch. A restarted process reads the table, so fencing survives
restart.

## Gateway ops

- old mode: `mail.append` (legacy JSONL, legacy dedupe by
  `old:<tenant>:<client_msg_id>`, refused with `fenced` when a new lease at
  epoch > 1 is held by another instance), `mail.sync` over legacy records,
  `lease.assign` and `lease.get`.
- new mode: `lease.acquire|renew|get|assign|force`, `mail.append` (fence,
  lease check, then store append), `mail.snapshot`, `mail.sync`,
  `bridge.start` (replay legacy records with key `feed:<tenant>:<old id>`),
  `cutover` (epoch > current; idempotent for the same epoch; returns the
  recorded mark), `rollback` (epoch > current; hands the lease back to the
  legacy owner), `mail.append_legacy`, `ping`, `stats`.
- `GET /healthz` answers `{"ok":true,"name":...}`; `GET /metrics` exposes
  per-instance counters (`appended`, `deduped`, `fenced`, `cutovers`).
- `-write-delay-ms` delays the flush between sequence allocation and
  visibility; scenario `cutover_barrier` uses 250 ms to create a real
  in-flight window.

## Scenario intents

| Scenario | Guarantee checked |
| --- | --- |
| legacy_smoke | old gateway append/sync still works (the baseline that must never regress) |
| lease_exclusive | two racing gateways: exactly one lease winner at epoch 1 |
| lease_expiry_fence | expired owner cannot renew or append; new owner at epoch 2 |
| lease_handover_fence | after controller assignment to another owner, old-epoch writes never land |
| seq_contiguous | 5 concurrent writers x 30 records produce prefix 1..150, no duplicate ids |
| sync_paging | pages by opaque cursor, rejects malformed and beyond-prefix cursors |
| sync_snapshot_tail | snapshot cursor stitches exactly onto the incremental tail |
| dedupe_client_msg | same client_msg_id -> one record and same seq; same text with a new id is new |
| bridge_idempotent | bridge copy is idempotent; after cutover old gateway writes are fenced |
| cutover_atomic | cutover flips exactly once, idempotent repeat, stale epoch refused |
| cutover_barrier | cutover waits for in-flight writes; mark is visible immediately and never lost |
| rollback_preserves | rollback keeps all records once; legacy can write; re-bridge copies only new |
| restart_sequence | a restarted gateway continues the durable sequence (no in-memory counter) |

## Reproducibility

The package is pure Go stdlib. `scripts/grade.py` copies the workspace to a
temporary directory, applies the selected patch, copies the hidden scenarios
and grader into the copy, builds both and runs the grader; the temporary
tree is removed afterwards. The only environment requirements are documented
in the README. Recorded evidence files were produced by the commands in
`evidence/COMMANDS.md` on 2026-12-31 in the delivered workspace.
