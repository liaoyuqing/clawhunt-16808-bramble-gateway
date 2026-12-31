# WebSocket frame protocol

The gateway exposes `GET /ws` next to the HTTP `/op` surface. The HTTP
surface stays the primary contract for the mailbox, leases, bridge and cutover
ops; WebSocket carries the same mailbox operations as JSON text frames (one
JSON object per WebSocket text message). The implementation uses
`github.com/gorilla/websocket v1.5.3`, vendored in
`environment/workspace/vendor`.

## Handshake and connections

- The endpoint is `GET /ws` on the address the gateway announces
  (`-addr` or `BRAMBLE_ADDR_FILE`); no query string is needed.
- Every accepted WebSocket connection gets a connection id
  `<gateway name>#<n>`, used in the frame log.
- A connection may mix `append`, `sync` and `subscribe` frames. Replies
  to `append` and `sync` go to the requesting connection; `msg` frames go
  to every connection subscribed to the tenant (and room, when the
  subscription names one).

## Frames

### Client to server

| type | fields | meaning |
| --- | --- | --- |
| `append` | `tenant`, `epoch`, `client_msg_id`, `room`, `sender`, `text` | durable append, same rules as `mail.append` |
| `sync` | `tenant`, `after`, `limit` | records strictly after cursor `after`, at most `limit` |
| `subscribe` | `tenant`, `room` (optional) | receive `msg` frames for the tenant / room |

An unknown `type` is answered with `{"type":"error","code":"bad_request",...}`
and does not close the connection.

### Server to client

```json
{"type":"ack","seq":1,"deduped":false,"id":"c:t1:k1"}
{"type":"msg","seq":1,"tenant":"t1","id":"c:t1:k1","room":"r","sender":"u1","text":"one","ts":1767225600}
{"type":"sync","tenant":"t1","messages":[...],"cursor":"...","has_more":false}
{"type":"subscribed","tenant":"t1","room":"r","cursor":"..."}
{"type":"error","code":"bad_cursor","error":"bad cursor"}
```

- `ack` reports the allocated sequence (`seq`), the record id and whether
  the append was a duplicate (`deduped`). A duplicate append stores nothing
  and returns the original `seq` with `deduped: true`; the server does not fan
  it out again.
- `msg` is pushed to subscribers after a non-duplicate append; `ts` is the
  integer Unix epoch seconds value from `mailbox.Record.ts`. (The frame log
  envelope's own `ts` field in `frames.go` is an RFC 3339 timestamp; that is
  a different field on a different object.)
- `sync` is the reply to a `sync` request. `messages` have the `msg` shape;
  `cursor` is the cursor to pass as `after` next time; `has_more` is true
  when more records remain.
- `subscribed` confirms a subscription and carries the snapshot `cursor` at
  subscribe time, so a client can later `sync` from it without missing a
  record.

### Error codes

| code | when |
| --- | --- |
| `bad_request` | malformed JSON, unknown frame type, missing required field, bad limit |
| `not_implemented` | starter skeleton answer for new-mode WebSocket ops |
| `bad_cursor` | `sync` cursor malformed or beyond the accounted prefix |
| `not_owner` | `append` without the current lease holder |
| `fenced` | `append` at an epoch older than the current epoch |
| `stale_epoch` | epoch lower than an already committed epoch |
| `internal` | unexpected server-side failure (details in the gateway log) |

## Subscription and backpressure

Each connection has its own bounded outbound queue (capacity 8) drained by a
writer goroutine; the WebSocket read loop never blocks on a slow reader.

- A `msg` push for a connection whose queue is full is dropped **for that
  connection only** and recorded in the frame log with `"dropped":true`.
  The record itself is already durable in the mailbox, and every other
  subscriber still receives the message in order.
- The slow client recovers by reconnecting (or just continuing) and issuing
  `sync` from its last applied cursor; the cursor covers the dropped gap
  exactly once, with no duplicate and no loss.
- The writer is never blocked by a slow subscriber: an `append` is acked as
  soon as the record is durable, regardless of subscriber state.

This is what `ws_subscribe_fanout` asserts: a subscriber that never reads does
not delay the fast subscribers (all N messages arrive within the deadline),
and the slow subscriber catches up by cursor `sync`.

## Reconnect and ack loss

The client may send `append` and lose the connection before the `ack`
arrives. On reconnect:

1. Resend the same `append` with the same `client_msg_id` - the server
   returns the original `seq` with `deduped: true` and stores nothing new; or
2. do not resend at all and `sync` from the last applied cursor - the record
   is present exactly once.

A resend with a different `client_msg_id` and identical text is a new record.
This is what `ws_reconnect_ack_loss` asserts: the message appears exactly
once after reconnect, with no gap and no duplicate, and the tail `sync`
matches.

## Old mode

In `-mode old` the endpoint serves `append` and `sync` from the legacy JSONL
log and `subscribe` fans out appended records; `append` has no lease or
epoch fence in old mode, matching `mail.append_legacy`. In the starter
skeleton the new-mode WebSocket path answers `not_implemented`; the reference
implementation serves the full protocol.

## Frame log and replay

`-frame-log <file>` appends every exchanged frame as one JSON object per
line:

```json
{"ts":"2026-12-31T00:00:00Z","dir":"c2s","conn":"a#1","frame":{"type":"append","tenant":"t1", "...": "..."}}
{"ts":"2026-12-31T00:00:00Z","dir":"s2c","conn":"a#1","frame":{"type":"ack","seq":1,"deduped":false,"id":"c:t1:k1"}}
```

- `dir` is `c2s` (client to server) or `s2c` (server to client).
- `conn` is the connection id; `dropped:true` marks a push dropped for a
  slow subscriber.
- The record is the parsed frame, so a replay can feed `c2s` frames back into
  the scenario expectations.

`BRAMBLE_FRAMES_DIR=<dir>` makes the grader pass `-frame-log` to every
gateway it starts, writing `<dir>/<scenario id>/<instance>.frames.jsonl`.

```
python scripts/frames.py --dir evidence/frames --replay
```

validates every log (well-formed JSON, known directions, server frame types)
and replays the ack / msg invariants (one id -> one seq, deduped ack repeats
an earlier pair, fresh ack does not reuse a pair, msg seq per connection is
strictly increasing). `evidence/frames/` holds the reference transcripts for
`ws_append_sync` (old and new mode), `ws_subscribe_fanout` and
`ws_reconnect_ack_loss`.
