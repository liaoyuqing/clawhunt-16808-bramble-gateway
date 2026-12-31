# Commands that produced the recorded evidence

All commands ran on Windows 11, PowerShell 7, Go go1.24.13 (module target go 1.22),
Python 3.11, GNU Make 4.4.1, in the delivered repository root. PATH included the
Go bin directory; GOPATH=C:\Users\Administrator\go; GOFLAGS=-mod=mod; GOTOOLCHAIN=local.

| Command | Exit code | Output file |
| --- | --- | --- |
| `make grade ARM=reference` | 0 | evidence/grade/reference.json |
| `make grade ARM=starter` | 1 | evidence/baseline/starter.json |
| `make baseline` | 0 | evidence/baseline/{starter,reference}.json |
| `make mutants` | 0 | evidence/mutants/{S1..S4}.{patch,json}, summary.json |
| `python scripts/anticheat.py --patch solution/reference.patch --out evidence/anticheat.json` | 0 | evidence/anticheat.json |
| `python scripts/anticheat.py --patch scripts/anticheat-selftest-bad.patch --out evidence/anticheat-selftest.json` | 1 | evidence/anticheat-selftest.json |
| `python scripts/anticheat.py --patch scripts/anticheat-selftest-scope.patch` | 1 | stdout |
| `python scripts/grade.py --arm candidate --patch evidence/model-run/candidate.patch --out evidence/model-run/grade.json` | 1 | evidence/model-run/grade.json |

The model trial itself ran in a separate scratch copy of `environment/workspace` plus `instruction.md` only (not shipped); `evidence/model-run/candidate.patch` is the diff that copy produced.

The starter arm exits 1 on purpose: an empty submission must not pass.

Console transcripts of the reference, baseline and mutant runs are stored next
to the JSON as `*.log` files where present; the JSON reports carry the same
per-scenario detail.
