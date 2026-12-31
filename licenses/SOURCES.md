# Sources and authorization (order 16808)

Everything in this task package was written for this order on 2026-12-31 and
is original work. No real chat logs, phone numbers, email addresses, valid
credentials, personal data or third-party restricted material are included.

## Original material

| Component | Path | Origin | License |
| --- | --- | --- | --- |
| Task statement | instruction.md | Original authoring for this order | CC BY 4.0 |
| Legacy gateway, protocol, driver, harness, starter workspace | environment/workspace | Original authoring | MIT |
| Hidden grading scenarios | environment/scenarios | Original authoring | MIT |
| Grader | environment/cmd/grade | Original authoring | MIT |
| Reference implementation | solution/reference, solution/reference.patch | Original authoring | MIT |
| Scripts (grade, mutants, anticheat) | scripts/ | Original authoring | MIT |
| Milestones, dependency graph, design docs | milestones.yaml, docs/, README.md | Original authoring | CC BY 4.0 |
| Evidence, audit and model-trial records | evidence/, docs/model-run.md | Original authoring | CC BY 4.0 |

All messages, tenant names (`t1`), user names (`u`, `u0`..), rooms (`r`,
`general`) and ids in scenarios and evidence are synthetic fixtures generated
by the authors. The legacy gateway is deliberately simple and is not a copy of
any production system.

## External runtimes

The task builds offline with the Go standard library only; no third-party Go
modules are required at runtime. The following tools are used to run the
package and are not redistributed by this repository:

| Tool | Version used for evidence | License | Role |
| --- | --- | --- | --- |
| Go toolchain | go1.24.13 windows/amd64 (module declares go 1.22) | BSD-3-Clause | build and run |
| Python | 3.11 | PSF-2.0 | grade/mutant/audit scripts |
| Git | 2.54 | GPL-2.0 | patch application and repo checks |
| GNU Make | 4.4.1 | GPL-3.0 | task entry points |

The starter skeleton was kept dependency-free on purpose, so no
gorilla/websocket, PostgreSQL, NATS or Redis binaries are needed: the grading
contract is the gateway's HTTP `/op` surface with an append-only legacy JSONL
log, which every component in this package speaks. The protocol frames are
plain JSON in `internal/protocol` and `internal/mailbox`.

## License of the delivery

- Code and tests: MIT (licenses/LICENSE-MIT.txt). Allows use, modification,
  redistribution and AI training/evaluation.
- Task text, diagrams, milestones and documents: CC BY 4.0
  (licenses/LICENSE-CC-BY-4.0.txt). Allows use, modification, redistribution
  and AI training/evaluation with attribution.
- Attribution: "Bramble gateway task package, delivered for ClawHunt order
  16808 by IronForge, 2026-12-31".
