# Sources and authorization

Everything in this task package was written on 2026-12-31 and is original
work. No real chat logs, phone numbers, email addresses, valid
credentials, personal data or third-party restricted material are included.

## Original material

| Component | Path | Origin | License |
| --- | --- | --- | --- |
| Task statement | instruction.md | Original authoring | CC BY 4.0 |
| Legacy gateway, protocol, driver, harness, starter workspace | environment/workspace | Original authoring | MIT |
| Hidden grading scenarios | environment/scenarios | Original authoring | MIT |
| Grader | environment/cmd/grade | Original authoring | MIT |
| Reference implementation | solution/reference, solution/reference.patch | Original authoring | MIT |
| Scripts (grade, mutants, anticheat) | scripts/ | Original authoring | MIT |
| Milestones, dependency graph, design docs | milestones.yaml, docs/, README.md | Original authoring | CC BY 4.0 |
| Evidence, audit and model-trial records | evidence/, evidence/model-run/MODEL-RUN.md, evidence/model-run/MODEL-RUN-v2.md | Original authoring | CC BY 4.0 |

All messages, tenant names (`t1`), user names (`u`, `u0`..), rooms (`r`,
`general`) and ids in scenarios and evidence are synthetic fixtures generated
by the authors. The legacy gateway is deliberately simple and is not a copy of
any production system.

## External runtimes

The starter and reference module builds offline with `-mod=vendor`;
all third-party Go modules are vendored under
`environment/workspace/vendor/` and listed in `go.mod`. The following tools
and services are used to run or verify the package; the binaries are not
redistributed by this repository:

| Tool | Version used for evidence | License | Role |
| --- | --- | --- | --- |
| Go toolchain | go1.24.13 windows/amd64 (module declares go 1.22) | BSD-3-Clause | build and run |
| Python | 3.11 | PSF-2.0 | grade/mutant/audit scripts |
| Git | 2.54 | GPL-2.0 | patch application and repo checks |
| GNU Make | 4.4.1 | GPL-3.0 | task entry points |
| gorilla/websocket | v1.5.3 | BSD-3-Clause | WebSocket transport for GET /ws (vendored) |
| go-redis/v9 | v9.7.3 | BSD-2-Clause | optional Redis lease backend (vendored) |
| pgx/v5 | v5.7.1 | MIT | optional PostgreSQL mailbox store (vendored) |
| nats.go | v1.37.0 | Apache-2.0 | optional NATS JetStream event publisher (vendored) |
| Redis server | 7.2.4 | BSD-2-Clause | optional lease backend runtime in the integration check |
| PostgreSQL server | 16.3 | PostgreSQL License | optional mailbox store runtime in the integration check |
| NATS server | 2.10.14-alpine | Apache-2.0 | optional event stream runtime in the integration check |

The default grading path needs no external services: it runs the gateway
with file-backed lease, store and legacy JSONL log over the HTTP `/op`
surface, and the WebSocket transport speaks the JSON frames in
`internal/gateway/frames.go`. PostgreSQL, NATS JetStream and Redis are
optional backends switched on by environment variables
(`BRAMBLE_STORE_BACKEND=postgres`, `BRAMBLE_EVENTS=nats`,
`BRAMBLE_LEASE_BACKEND=redis`; see `docs/BACKENDS.md`) and verified by
`scripts/deps_check.py` against pinned `postgres:16.3`,
`nats:2.10.14-alpine` and `redis:7.2.4` images. The container image
`docker/gateway.Dockerfile` pins `golang:1.22.9-bookworm`.

## License of the delivery

- Code and tests: MIT (licenses/LICENSE-MIT.txt). Allows use, modification,
  redistribution and AI training/evaluation.
- Task text, diagrams, milestones and documents: CC BY 4.0
  (licenses/LICENSE-CC-BY-4.0.txt). Allows use, modification, redistribution
  and AI training/evaluation with attribution.
- Attribution: "Bramble gateway task package, 2026-12-31".