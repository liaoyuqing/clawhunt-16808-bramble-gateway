# Trace replay

The task does not record network-level WebSocket frames; its public contract is
the gateway's HTTP `/op` JSON surface and the append-only JSONL logs it writes.
The deterministic equivalent of a trace is a named scenario driven by the
grader's driver: every request, response and resulting prefix is observable.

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
