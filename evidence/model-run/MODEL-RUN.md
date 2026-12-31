# A model trial on this task

## Setup

- Date: 2026-12-31 (Asia/Shanghai), 15:32:29 – 15:53:19.
- Model: `deepseek-v4.1-flash` (provider DeepSeek Harness), a bounded trial run as an independent subagent.
- Input given: a clean copy of `environment/workspace` plus `instruction.md` only.
  Hidden scenarios, the grader and the reference solution were not placed in
  the trial directory and were withheld from the model.
- Time budget: about 25 minutes; the trial ended at about 21 minutes of wall
  time with the model's own summary.

## Prompt (original, in Chinese, as sent)

> You are performing a bounded model trial for a coding benchmark task. Work ONLY
> inside the directory ...\model-trial\workspace (a Go module named
> bramble-gateway ...). Read the task statement at ...\instruction.md and
> implement as much of the task as you can in the starter workspace (only
> standard library). Rules: do not create files outside model-trial\workspace;
> do not read any hidden tests ... — treat them as hidden; do not search the
> web. Run 'go build ./...' and 'go vet ./...' to verify compilation. Keep your
> own time budget to roughly 25 minutes ... At the end, reply with: (1) model/
> provider name if you know it, (2) a numbered list of the tool actions you took
> ... (3) a short summary of what works and what is unfinished. Do not run git
> push or network commands.

## Result (recorded, not adjusted)

- Candidate patch: `candidate.patch` in this directory (9 files added/edited:
  internal/filelock, internal/lease/lease.go, internal/store/store.go,
  internal/store/epoch.go, internal/store/inflight.go, internal/bridge/bridge.go,
  internal/gateway/gateway.go).
- Build and vet by the model: both exit 0. The model also ran its own three-
  process smoke test and observed append, lease, bridge, dedupe, sync, cutover,
  fencing, rollback and re-bridge state files.
- Hidden grade (this run, `make grade ARM=candidate PATCH=evidence/model-run/candidate.patch`):
  **10/13 PASS, all_pass=false, exit 1**.
  - PASS: bridge_idempotent, dedupe_client_msg, lease_exclusive,
    lease_expiry_fence, lease_handover_fence, legacy_smoke, restart_sequence,
    seq_contiguous, sync_paging, sync_snapshot_tail.
  - FAIL: cutover_atomic, cutover_barrier, rollback_preserves.
    All three failures share one cause: after cutover the candidate keeps the
    committed epoch at the old value, so writes at the new epoch are fenced
    (`code=fenced error=epoch below committed cutover epoch`). cutover_barrier
    then reads an empty prefix (0 of 8 in-flight records).
- The model's own report of unfinished work: no hidden tests or unit tests run;
  cross-process cutover racing a writer depends on file locks and a committed-
  epoch bump; bridge.start forces a lease which may differ from the contract.

## Token usage

The model service did not return input_tokens/output_tokens to this trial run,
so those fields are recorded as `null` with that reason in
`evidence/timeline.jsonl`. Wall time, tool-action log and the candidate and
grade artifacts are recorded here.

## Model action log (from the model's closing report, approximate local times)

1. 15:32:43 read instruction.md and listed starter files.
2. 15:32:46 read all starter source files.
3. 15:37:17 created internal/filelock (filelock.go, lock_windows.go, lock_unix.go).
4. 15:39:26 added SafeName to filelock.go.
5. 15:43:06 wrote internal/lease/lease.go.
6. 15:45:21 wrote internal/store/store.go (first version).
7. 15:47:14 rewrote store.go (Allocate/Flush, inflight, prefix, snapshot/sync, cutover) and created inflight.go.
8. 15:48:08 created epoch.go and rewrote bridge.go.
9. 15:49:07 rewrote gateway.go (all ops, metrics, legacy fence, mail.append_legacy, stats).
10. 15:49:21 go build/vet failed on an escape sequence in store.go imports.
11. 15:49:28–31 fixed imports.
12. 15:49:50 rebuild failed: syscall.LockFileEx undefined on Windows.
13. 15:50:10 rewrote lock_windows.go via kernel32 LockFileEx; build and vet exit 0.
14. 15:50:20 built gateway-test.exe (exit 0).
15. 15:52:28 ran a three-process PowerShell smoke script; tool call timed out at 120 s but state files showed the flow completed.
16. 15:52:39 inspected smoke-run state and killed leftover gateway processes.
17. 15:52:49 verified mailbox.jsonl prefix 1..6, epoch.json=3, lease owner legacy1 epoch 3.
18. 15:53:06 removed smoke artifacts, final go build (exit 0) and go vet (exit 0).

## Conclusion

The task is solvable and discriminating: a strong model with about 21 minutes
and the instructions alone produced a compiling solution that passes 10 of 13
hidden scenarios and fails exactly the three cutover/rollback scenarios. The
trial did not change the task statement or the grading scenarios.
