# Scale envelope and deterministic seed

The proposal promises a fleet-scale scenario: 32 tenants, 40,000 users, 600
rooms and 50 historical messages per user (2,000,000 historical messages).
The grader cannot replay two million persisted records inside its time budget
on plain JSONL storage, so the package ships three deterministic tiers that
share one generator and one format. The proposal asks for a seed generator,
not for the full corpus to be imported into the running gateway. This
document states exactly which tier is materialised where, and what was
actually measured.

## Tiers

`environment/seed/seed.py` is a single-file, standard-library Python 3
generator. Every tier starts from the same fixed default seed (`20261231`)
and the same per-thread random stream, so two runs produce byte-identical
files. The generator writes a `manifest.json` holding the tier, the seed,
per-file record counts, byte sizes and SHA-256 digests; the manifest itself
contains no timestamps. `--check DIR` regenerates a directory and compares
every digest. `--evidence FILE --log FILE` records the same summary as a
machine-readable report and a transcript.

| Tier | Tenants | Users | Rooms | History per user | History messages written | Purpose |
| --- | --- | --- | --- | --- | --- | --- |
| metadata | 32 | 40000 | 600 | 50 (declared) | 0 | fleet inventory and hashes only |
| subset | 4 | 100 | 24 | 3 | 300 | materialised subset with real history records |
| full | 32 | 40000 | 600 | 50 | 2000000 | complete scale manifest and message stream |

Every tier writes `tenants.jsonl`, `rooms.jsonl`, `users.jsonl` and, when the
tier materialises history, `tenants/<tenant>/history.jsonl`. User, room and
message identifiers are deterministic functions of the seed. The metadata
tier and the full tier share the same tenant, room and user files byte for
byte; the full tier adds the history stream.

### Measured generator cost

Measured on the Windows 11 / Go 1.27 / Python 3.11 host, recorded by
`make seed` (each run writes to a private temporary directory, hash-checks it
and removes it):

| Tier | Wall time | Files | Blob bytes | Manifest SHA-256 | Verified |
| --- | --- | --- | --- | --- | --- |
| metadata | 0.466 s | 3 | 2,670,792 | 59d2a41bb00de4c25b52062ff21446d037055338d5066345d1e90002e1af309b | true |
| subset | 0.010 s | 7 | 45,141 | 119033a8996858977fcad55fc2a2e2e40aa2252ff0ff211945e3148c028f5b8e | true |
| full | 6.762 s | 35 | 256,191,132 | ef113b7c7eb2a62acce9e9c3213c94a00274bb76db45a4f27114ee63a000a71c | true |

The recorded reports are `evidence/scale/seed-{metadata,subset,full}.json`
with transcripts `seed-{metadata,subset,full}.log`. Repeated runs produced
identical manifest digests for the full and subset tiers.

### What is not claimed

- The full tier is a generated, hash-verified corpus. It was not loaded into
  the gateway, not indexed, and not queried. No latency, throughput or memory
  figure is claimed for a two-million-record store.
- The runtime scenarios run against the subset scale (hundreds of messages),
  not against the full corpus. Extrapolating gateway cost from the full
  generator timing would be invalid: generator cost is dominated by Python
  hashing and JSON encoding, storage cost by gateway fsync and indexing.
- The seed generator is an artefact of this package; the gateway's own legacy
  `mail.append` path can ingest the history stream, but no production import
  tool is claimed.

## Runtime scenarios and their scale

Two scenario classes exercise the scale claims without a multi-gigabyte
store:

- Cutover and reconnect scenarios in `environment/scenarios/scale.go` run on
  the default JSONL backend with counts large enough to cross the interesting
  barriers (300 records across a cutover; an append whose ack was lost followed
  by a reconnect).
- `scripts/perf.py` drives a real gateway process over HTTP with 500 records,
  8 concurrent writers, page size 50 and a 50-record serial phase. It writes
  p50/p95/p99 latencies and operations per second to `evidence/perf/perf.json`.

The relationship is: the seed proves the format and inventory at full scale;
the scenarios prove ordering and exactly-once semantics at a replayable
scale; the benchmark proves the gateway's latency and throughput at the
measured scale. None of the three is presented as a measurement of the other
two.

## Running it

```
make seed
python environment/seed/seed.py --tier full --out build/seed-full --keep
python environment/seed/seed.py --check build/seed-full
make scale-evidence
```

`make seed` leaves no data behind; it keeps only the evidence reports.
Passing `--out` with `--keep` leaves the generated corpus for inspection.
