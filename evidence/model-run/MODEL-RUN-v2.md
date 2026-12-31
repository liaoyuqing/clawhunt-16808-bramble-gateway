# MODEL-RUN v2 — bramble-gateway model trial 2

- Model: deepseek-v4.1-flash (DeepSeek Harness, subagent `trial-model` under the delivery subagent).
- Time: 2026-12-31 17:31–17:48 +08:00. Implementation 17:33–17:47.
- Input: a copy of `environment/workspace` (vendored gorilla/websocket v1.5.3, go-redis, pgx, nats) plus `instruction.md` only. No hidden scenarios, no `solution/`, no `scripts/grade.py`, no evidence, no web search, no network.
- Working copy: a scratch directory outside the graded tree; baseline commit 0e570d4 `starter baseline`.
- Offline build: `go build ./...` and `go vet ./...` with `GOFLAGS=-mod=vendor`, `GOPROXY=off`, `GOTOOLCHAIN=local`, Go 1.27.1.

## Important disclosure: the trial baseline was not pristine

The trial workspace was not a clean copy of the published starter. Before implementing, the trial copied five files from its own round-1 attempt into the copy and committed them as part of the baseline: `internal/lease/lease.go`, `internal/store/store.go`, `internal/store/epoch.go`, `internal/store/inflight.go`, `internal/bridge/bridge.go` (plus a new `internal/filelock/` package). Those files were the trial's own earlier answer to the round-1 13-scenario starter, not the reference solution, but they were not part of the starter either. The trial therefore measures a model that resumed from its own earlier partial work, not a cold start. The first patch export (`candidate-v2.patch` 147368 bytes at 17:47) therefore applied against the trial baseline, not against the published starter, and failed to build on the real starter because helper functions in `inflight.go` were absent from its diff.

For grading, the patch was regenerated against the published starter: a clean copy of `environment/workspace` was committed, the trial workspace was overlaid on it, and `git diff --cached` produced `evidence/model-run/candidate-v2.patch` (78913 bytes, 12 files, `.gitignore` left out because the starter has no `.gitignore`). This regenerated patch applies cleanly to the published starter and is the artifact that was graded.

## Real self-test output reported by the trial

- `go build ./...` exit 0; `go vet ./...` exit 0.
- `go test ./internal/driver -count=1 -v` all PASS, 19.4 s: `TestSelfCheck` 4.86 s, `TestSelfCheckWS` 5.88 s, `TestScaleCutover300` 6.44 s.
- `TestSelfCheckWS` covered subscribe/ack/msg/sync/subscribed/error, bad_cursor, not_owner, dedupe, 30×256KB messages to a slow subscriber, and a frame log entry with `dropped:true`.

## What was implemented

- Core ops: lease.acquire/renew/get/assign/force (file-locked table, persistent), bridge.start (idempotent `feed:<tenant>:<legacy id>` replay), cutover (CAS epoch, fence, WaitInflight barrier, marker {epoch, mark}, stale_epoch), rollback, mail.append (epoch/lease fence → fenced vs not_owner, `c:<tenant>:<client_msg_id>` dedupe with original seq, durable contiguous 1..N), mail.append_legacy, mail.snapshot, mail.sync (`c1.<n>` opaque cursor, bad_cursor on malformed/beyond-prefix, has_more), ping/stats, GET /metrics.
- WebSocket /ws: JSON text frames append/sync/subscribe (room optional) in new mode; replies ack {type,seq,deduped,id}, msg, sync, subscribed, error; old mode serves append/sync/subscribe over the legacy log; frame log JSONL with ts/dir/conn/frame/dropped:true; per-connection bounded queue (capacity 8) dropping pushes for slow subscribers only; watchLoop polls the shared mailbox every 15 ms so writes from another process reach subscribers.
- Not implemented: the optional real backends (Redis/PostgreSQL/NATS via BRAMBLE_* env); file-backed only.

## Grading result (real run on the published starter)

Command: `python scripts/grade.py --arm candidate --patch evidence/model-run/candidate-v2.patch --out evidence/model-run/grade-v2.json`

- Exit code 1. `BUILD_GATEWAY rc=0`, `BUILD_GRADE rc=0`.
- 14/19 passed, `all_pass=false`, wall 15.8 s. Log: `evidence/model-run/grade-v2.log`; report: `evidence/model-run/grade-v2.json`.
- Failed (5):
  - `cutover_300_exactly_once`: `op mail.append want ok, got code=fenced error=epoch below committed cutover epoch`
  - `cutover_atomic`: same fenced error on `mail.append`
  - `cutover_barrier`: `want 8 records in contiguous prefix, got 0: []`
  - `rollback_preserves`: same fenced error on `mail.append`
  - `ws_append_sync`: `fanout msg[1] = map[id:c:t1:c1 room:r sender:u1 seq:1 tenant:t1 text:m1 ts:2026-12-31T09:51:11Z type:msg]`
- Passed (14): legacy_smoke, lease_exclusive, lease_expiry_fence, lease_handover_fence, seq_contiguous, sync_paging, sync_snapshot_tail, dedupe_client_msg, bridge_idempotent, restart_sequence, ws_subscribe_fanout, ws_reconnect_ack_loss, ack_loss_reconnect_sync, fanout_backpressure.

The four cutover-epoch failures share one cause: the trial treats epoch 1 appends as fenced as soon as a higher epoch has been committed, while the scenarios expect the cutover to allocate the new epoch, drain in-flight writes and only then fence, with rollback restoring legacy ownership. The fifth failure was caused by a specification error in the task text of the time: `instruction.md` and `docs/PROTOCOL.md` described `msg.ts` as an RFC 3339 string, so the trial sent a string while `mailbox.Record.ts` (int64 epoch seconds) and the WebSocket scenario check `m.num("ts") > 0`. The specification has since been corrected to state that `msg.ts` is the integer epoch-seconds value from the record; the failure is recorded here as observed against the pre-fix text.

## Patch contents (12 files after regeneration)

- Modified: internal/bridge/bridge.go, internal/gateway/gateway.go, internal/gateway/ws.go, internal/lease/lease.go, internal/store/store.go
- Added: internal/driver/selftest_test.go, internal/filelock/{filelock.go,lock_unix.go,lock_windows.go}, internal/store/epoch.go, internal/store/inflight.go

## Caveats

- Not a clean-room trial (see disclosure above): it resumed from the trial's own round-1 code.
- Run on the host workspace, not inside a container; network was not used by the trial.
- The candidate does not implement the optional Redis/PostgreSQL/NATS backends.
- Only the trial's own self-tests were run by the trial; the 19-scenario grade above was run by the delivery agent afterwards.
