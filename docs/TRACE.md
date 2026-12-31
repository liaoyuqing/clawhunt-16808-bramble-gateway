# Trace replay

The gateway's primary public contract is the HTTP `/op` JSON surface and the
append-only JSONL logs it writes; the WebSocket transport `GET /ws` exchanges
JSON frames that are recorded when the gateway runs with `-frame-log <file>`
(or `BRAMBLE_FRAMES_DIR`). `python scripts/frames.py --dir evidence/frames
--replay` validates those frame logs and replays the ack/dedupe/cursor
invariants; `make frames` regenerates them. For the HTTP surface the
deterministic equivalent of a trace is a named scenario driven by the grader's
driver: every request, response and resulting prefix is observable.

`make frames` runs the three WebSocket scenarios (`ws_append_sync`,
`ws_subscribe_fanout`, `ws_reconnect_ack_loss`) with frame logging on and
writes one transcript per scenario into `evidence/frames/`; `make trace`
does the same for the HTTP surface.

`make trace` runs `sync_snapshot_tail` against the reference build: it writes
10 records, takes a snapshot with its cursor, writes 3 more and syncs from the
snapshot cursor, requiring exactly records 11..13 on the tail. The JSON report
is written to `evidence/grade/trace.json`.

All scenarios carry their own per-case duration and pass/fail detail in the
grade report, so a failed run shows which assertion broke and the record list
it saw (e.g. `want 5 records in contiguous prefix, got 3: [1 2 3]`).

To reproduce an individual failing case:

```
python scripts/grade.py --arm reference --only cutover_barrier
python scripts/grade.py --arm candidate --patch my.patch --only sync_paging
```
