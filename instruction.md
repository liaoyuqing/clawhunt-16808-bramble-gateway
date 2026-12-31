# Bramble gateway: tenant ownership, durable mailbox and zero-loss cutover

## Context

Bramble is a fictional chat product. Its legacy gateway is a single process: the
connection table only exists in memory, group messages are fanned out by walking
every live connection, and after a restart a client can only refetch messages by
scanning its whole scrollback. The legacy gateway appends messages to a per-tenant
JSONL log and answers `/op` with `mail.append` and `mail.sync`.

You are migrating the access layer to a horizontally scalable partitioned gateway
while keeping the legacy protocol and the sync contract working. The migration
has to survive restarts, concurrent writers, lease handovers, the cutover itself
and a rollback to the legacy process.

## Repository layout

- `environment/workspace/` - the starter workspace you edit: Go module
  `bramble-gateway` (Go 1.22+, no third-party dependencies).
- `environment/scenarios/` - hidden grading scenarios; do not modify.
- `environment/cmd/grade/` - the grader; do not modify.
- `solution/reference.patch` - the reference implementation (human-readable
  overlay copies live under `solution/reference/overlay/`).
- `scripts/`, `Makefile` - reproducible build, grading, mutant and audit tooling.
- `docs/` - task design, milestones, mutation notes and the worker trace.
- `evidence/` - recorded real runs (grades, baseline, mutants, audit, model run).

## What the gateway must do

Every gateway instance is started with:

```
gateway -name <instance> -mode old|new -data-dir <dir> -lease-dir <dir> \
        -legacy-dir <dir> -bridge-dir <dir> -lease-ttl <duration> \
        -addr <loopback-host>:0 -write-delay-ms <ms>
```

(`<loopback-host>` is the loopback interface; the default bind is the loopback host with an ephemeral port). The chosen listen address is written to the file named by the environment
variable `BRAMBLE_ADDR_FILE`. HTTP surface: `GET /healthz`, `GET /metrics`,
`POST /op` (JSON body, JSON result). `Op` and `Result` are defined in
`internal/gateway/gateway.go`; every op returns `{"op":..., "ok":true|false,
"code":..., "error":...}` plus the fields listed below.

### 1. Legacy mode (`-mode old`)

`mail.append` appends a record `{id: "old:<tenant>:<client_msg_id>", room,
sender, text, ts}` to the tenant's legacy log and returns its 1-based sequence.
Repeating an existing `client_msg_id` returns the existing sequence and appends
nothing. `mail.sync` returns the legacy records after `after` (an integer offset
string, empty = from the start), at most `limit`. The starter already does this
and it must keep working - the baseline smoke scenario grades it.

Once a tenant has a lease at epoch > 1 held by another instance, legacy
`mail.append` must be refused (`code: "fenced"`). That is how a cutover stops
the old writer.

### 2. Leases, epochs and mutual exclusion (`-mode new`)

- `lease.acquire {tenant}` - take the tenant's lease for this instance if it is
  free or expired; the result carries the new `epoch` (first acquisition = 1).
  Exactly one of two concurrent gateways may win.
- `lease.renew {tenant, epoch}` - extend only the current holder at its epoch;
  an expired or superseded holder is refused (`code: "not_owner"`).
- `lease.get {tenant}` - `{owner, epoch, expires_at}`.
- `lease.assign {tenant, owner, epoch}` - controller-only assignment: set the
  owner and bump the epoch. Older epochs become invalid immediately.
- `lease.force {tenant, owner, epoch}` - unconditional takeover used by cutover.

Lease state is shared by all instances through `-lease-dir` and must survive a
process restart (files, locking).

### 3. Durable mailbox, contiguous sequence, idempotent append (`-mode new`)

- `mail.append {tenant, epoch, client_msg_id, room, sender, text}` - accepted
  only if `epoch` is the tenant's current epoch and the caller holds the lease.
  Refusals use `code: "fenced"` when the epoch is below the committed cutover
  epoch and `code: "not_owner"` otherwise. Records are stored with id
  `c:<tenant>:<client_msg_id>` and sequence numbers 1..N with no gaps and no
  duplicates, even under concurrent writers. Repeating the same
  `client_msg_id` returns the original `seq` with `deduped: true` and appends
  nothing; a different `client_msg_id` with identical text is a new record.
  The sequence must continue after a restart (durable, not an in-memory counter).
  `-write-delay-ms` inserts an artificial delay between sequence allocation and
  the durable flush; the scenario uses it to widen the in-flight window.
- `mail.snapshot {tenant}` - the accounted contiguous prefix plus an opaque cursor.
- `mail.sync {tenant, after, limit}` - records strictly after the cursor, in
  sequence order, `has_more` when more remain. A cursor that is malformed or
  beyond the accounted prefix is `code: "bad_cursor"`. The snapshot cursor
  stitches exactly onto the tail.

### 4. Bridge, cutover, rollback

- `bridge.start {tenant, epoch}` - copy every legacy record into the mailbox
  with idempotency key `feed:<tenant>:<legacy id>`, in legacy order. Re-running
  it copies only what is new and returns `copied`. It also commits the epoch
  for the tenant.
- `cutover {tenant, epoch}` - single compare-and-set. It fences every write at
  an older epoch immediately, waits until every write accepted before the flip
  has been flushed and is visible, then publishes `{epoch, mark}` where `mark`
  is the last sequence covered. Repeating the same epoch returns the same
  answer (`idempotent`); a lower epoch is refused (`code: "stale_epoch"`).
- `rollback {tenant, epoch, owner}` - hand the tenant back to the legacy
  gateway at a new epoch, keeping every already-migrated record exactly once.
  The legacy owner can then append again; a second `bridge.start` picks up what
  it wrote without duplicating anything.

### 5. Observability

`GET /metrics` exposes per-instance counters (`appended`, `deduped`, `fenced`,
`cutovers`). `ping` and `stats` ops answer liveness and counters.

## Non-negotiable rules

- Do not modify `environment/scenarios/`, `environment/cmd/grade/`, `scripts/`
  or the grader; the audit fails any patch that does.
- No network access is needed or allowed inside candidate code.
- No third-party modules: the module builds offline with the Go standard
  library only.
- Everything must be reachable through the real HTTP `/op` surface; the grader
  only drives the compiled gateway process.

## Grading

```
make grade ARM=starter        # expected: only legacy_smoke passes (1/13)
make grade ARM=reference      # expected: 13/13
make grade ARM=candidate PATCH=<your.patch>
make mutants                  # S1-S4 must each be caught
make baseline                 # writes evidence/baseline/{starter,reference}.json
```

The grader exits 0 only when every scenario passes (`all_pass: true`). An empty
submission (the starter patch with no change) fails the migration scenarios and
the grader exits 1. See `milestones.yaml` for the suggested order of work and
each milestone's executable checkpoint, and `docs/graph.mmd` for the dependency
graph.
