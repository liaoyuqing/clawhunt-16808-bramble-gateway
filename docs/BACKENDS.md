# Optional real backends (explicit switches)

The default build and all 19 scenarios run on the file-backed lease table,
mailbox store and JSONL legacy log. The same binary can be pointed at real
services by environment variables. Every switch is off by default; with no
`BRAMBLE_*` variable set the gateway uses the file backends exactly as
before. The switches are read once at gateway startup in
`New()` (`solution/reference/overlay/internal/gateway/gateway.go`); they
are set on the gateway process environment (`driver.Start` inherits
`os.Environ()`, so setting them in the grading process is enough).

| variable | values | effect |
| --- | --- | --- |
| `BRAMBLE_LEASE_BACKEND` | `redis` (default file) | lease table in Redis |
| `BRAMBLE_REDIS_ADDR` | `host:port` | Redis address for the lease backend |
| `BRAMBLE_STORE_BACKEND` | `postgres` (default file) | mailbox store in PostgreSQL |
| `BRAMBLE_PG_DSN` | `postgres://user:pass@host:port/db?sslmode=disable` | PostgreSQL DSN |
| `BRAMBLE_EVENTS` | `nats` (default off) | publish durable records to JetStream |
| `BRAMBLE_NATS_URL` | `nats://host:port` | NATS address |
| `BRAMBLE_NATS_STREAM` | stream name (default `BRAMBLE_EVENTS`) | JetStream stream to create/use |

## Redis lease backend

Enabled by `BRAMBLE_LEASE_BACKEND=redis` with `BRAMBLE_REDIS_ADDR`.
`lease.OpenRedis` connects (PING) and stores the lease table in Redis:

- one key `bramble:lease:<ns>:<tenant>` holding the lease JSON
  (`owner`, `epoch`, `expires_at_ms`) with a PX expiry equal to the lease
  TTL;
- one key `bramble:lease-epoch:<ns>:<tenant>` for the monotonic epoch, bumped
  with `INCR` before a new owner is installed.

Namespacing: `<ns>` is the first 12 hex digits of the SHA-1 of the absolute
`-lease-dir` path. Every scenario starts its gateways with its own per-run
lease directory, so scenarios never share lease keys even though they all use
tenant `t1`; two gateways of the same scenario share the same directory and
therefore the same namespace, which is what the exclusivity and handover
scenarios need. The namespace is derived from the path only, so it is stable
across restarts of the gateways of one scenario.

Semantics preserved from the file table (implemented with Lua scripts so each
compare-and-set is atomic):

| operation | Redis mechanism |
| --- | --- |
| acquire / exclusive | `SET NX PX` equivalent: Lua reads the current holder; if none or expired it `INCR`s the epoch and sets the lease with PX; two concurrent acquirers never both win |
| refresh | Lua: extend PX only if the caller still owns it |
| expiry fence | the old owner checks the stored `epoch`/expiry; an expired lease is no longer current and its writes are fenced |
| handover fence | force/handover bumps the epoch with `INCR`; every older epoch is rejected (`fenced`) |
| release | delete only if the caller is the current owner |

The lease TTL is observable with `PTTL`; `evidence/deps/result.json` records
the lease keys and their `pttl_ms` sampled after the lease scenarios.

## PostgreSQL mailbox store

Enabled by `BRAMBLE_STORE_BACKEND=postgres` with `BRAMBLE_PG_DSN`.
`store.OpenPostgres` creates (if absent) the schema:

```sql
CREATE TABLE IF NOT EXISTS bramble_mailbox_state (
  ns text, tenant text, next_seq bigint, epoch bigint,
  cutover_epoch bigint, barrier_epoch bigint, cutover_at timestamptz,
  PRIMARY KEY (ns, tenant));
CREATE TABLE IF NOT EXISTS bramble_mailbox (
  ns text, tenant text, seq bigint, id text, room text, sender text,
  text text, ts timestamptz,
  PRIMARY KEY (ns, tenant, seq), UNIQUE (ns, tenant, id));
```

- Namespacing is the same SHA-1-of-`-data-dir` first 12 hex digits, so each
  scenario's rows are isolated in the shared database; all scenarios use tenant
  `t1` and never collide.
- `append` locks the tenant row (`SELECT ... FOR UPDATE`), checks the epoch
  fence and the unique dedupe key, allocates the next seq, inserts the row,
  and commits. Concurrent writers are serialised per tenant and `seq` stays
  contiguous with no gaps or duplicates.
- `snapshot`/`sync` read rows in seq order with the cursor rules of the file
  store; ``after`` beyond the accounted prefix is `bad_cursor`.
- `cutover` checks that every accepted write is visible (`COUNT(*) ==
  next_seq`) before flipping `epoch`/`cutover_epoch`, which is the barrier;
  an in-flight writer that holds the row lock lands before the flip.
- A resend with the same `client_msg_id` is deduplicated by the unique
  `(ns, tenant, id)` index and returns the original `seq` with `deduped:
  true`.

`evidence/deps/result.json` records, per namespace/tenant, `next_seq`,
`epoch` and the real row count read back from PostgreSQL (247 rows after the
nine mailbox scenarios).

## NATS JetStream event stream

Enabled by `BRAMBLE_EVENTS=nats` with `BRAMBLE_NATS_URL`. On startup
`openEvents` connects, ensures the stream (subjects `<stream>.>`, file
storage, 2 minute duplicate window) and publishes one message per durable,
non-duplicate record with the NATS message id set to the record id; JetStream
collapses a retry with the same id. A publish failure is logged and does not
undo the durable record.

The stream count is read from the NATS monitoring endpoint; after the three
event scenarios `evidence/deps/result.json` records 162 messages in
`BRAMBLE_EVENTS` (stream state `messages: 162`).

## Dependencies and licenses

All third-party Go modules are vendored in `environment/workspace/vendor`
and the build uses `-mod=vendor`, so no network access is needed.

| module | version | license | role |
| --- | --- | --- | --- |
| github.com/gorilla/websocket | v1.5.3 | BSD-3-Clause | WebSocket transport for /ws |
| github.com/redis/go-redis/v9 | v9.7.3 | BSD-2-Clause | Redis lease backend |
| github.com/jackc/pgx/v5 | v5.7.1 | MIT | PostgreSQL mailbox store |
| github.com/nats-io/nats.go | v1.37.0 | Apache-2.0 | NATS JetStream events |
| github.com/jackc/puddle/v2 | v2.2.2 | MIT | pgx pool (transitive) |
| github.com/klauspost/compress | v1.17.2 | BSD-3-Clause | NATS transitive |
| github.com/cespare/xxhash/v2 | v2.2.0 | MIT | go-redis transitive |
| github.com/dgryski/go-rendezvous | v0.0.0-20200823014737-9f7001d12a5f | MIT | go-redis transitive |
| github.com/jackc/pgpassfile | v1.0.0 | MIT | pgx transitive |
| github.com/jackc/pgservicefile | v0.0.0-20240606120523-5a60cdf6a761 | MIT | pgx transitive |
| github.com/nats-io/nkeys | v0.4.7 | Apache-2.0 | NATS transitive |
| github.com/nats-io/nuid | v1.0.1 | Apache-2.0 | NATS transitive |
| golang.org/x/crypto | v0.27.0 | BSD-3-Clause | transitive |
| golang.org/x/sync | v0.8.0 | BSD-3-Clause | transitive |
| golang.org/x/sys | v0.25.0 | BSD-3-Clause | transitive |
| golang.org/x/text | v0.18.0 | BSD-3-Clause | transitive |

External runtimes used by the integration check (not redistributed):

| runtime | image / version | license |
| --- | --- | --- |
| Redis | redis:7.2.4 | BSD-2-Clause (Redis 7.2) |
| PostgreSQL | postgres:16.3 | PostgreSQL License |
| NATS server | nats:2.10.14-alpine | Apache-2.0 |

## Running the integration check

```
python scripts/deps_check.py
```

The script:

1. builds the reference gateway and grader from `environment/workspace` +
   `solution/reference/overlay` with `-mod=vendor`;
2. starts three Docker containers (`bramble-deps-redis`, `bramble-deps-pg`,
   `bramble-deps-nats`) from the images above, publishing Redis/PostgreSQL/NATS
   on free host ports and the NATS monitor on a free port as well; images are
   used from the local Docker cache, otherwise pulled from the configured
   mirror;
3. waits for readiness, then runs the same scenario suite through
   `environment/cmd/grade` with the `BRAMBLE_*` variables set:
   - Redis lease: 6 scenarios (lease exclusivity, expiry fence, handover fence,
     bridge idempotence, cutover, rollback);
   - PostgreSQL store: 9 scenarios (seq continuity, paging, snapshot tail,
     dedupe, cutover barrier, restart, bridge, cutover, rollback);
   - NATS events: 3 scenarios (seq continuity, dedupe, cutover barrier);
4. samples the Redis lease keys and TTLs, reads PostgreSQL row counts, and
   reads the NATS stream message count from the monitor; writes
   `evidence/deps/deps.log` and `evidence/deps/result.json`;
5. removes the containers.

The check passes only when every graded scenario passes and all three backend
assertions hold (Redis keys with a TTL, PostgreSQL rows, NATS stream
messages). Latest run: `DEPS all_pass=True`, exit 0, wall ~47-52 s.