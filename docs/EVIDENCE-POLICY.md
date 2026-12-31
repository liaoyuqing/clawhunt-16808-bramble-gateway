# Evidence policy

All files under `evidence/` are produced by the scripts in this repository.
Their contents follow three rules:

1. Paths in reports and logs are relative to the repository root.
2. No host name, user name, drive letter or absolute path is stored.
3. Every console transcript is UTF-8 text with LF line endings.

`evidence/COMMANDS.md` lists the command behind each file. The
`evidence/*/*.json` reports are the machine-readable record; the matching
`*.log` files are the console transcripts of the same run.

## Evidence files

| Path | Producer |
| --- | --- |
| evidence/grade/reference.json | scripts/grade.py --arm reference |
| evidence/baseline/starter.json | scripts/grade.py --arm starter |
| evidence/baseline/reference.json | scripts/grade.py --arm reference |
| evidence/mutants/{S1..S4}.json, summary.json | scripts/mutants.py |
| evidence/model-run/{grade.json,candidate.patch,MODEL-RUN.md} | model trial v1 and scripts/grade.py --arm candidate |
| evidence/model-run/{grade-v2.json,candidate-v2.patch,MODEL-RUN-v2.md} | model trial v2 (not a pristine baseline) |
| evidence/model-run/{grade-v3.json,candidate-v3.patch,MODEL-RUN-v3.md,PROMPT-v3.md,JOURNAL-v3.md,SUMMARY-v3.md,anticheat-v3.json} | model trial v3: pristine starter, offline container |
| evidence/docker/* | container runs (see docker/README.md) |
| evidence/deps/* | backend integration checks (see docs/BACKENDS.md) |
| evidence/frames/* | WebSocket frame transcripts (see docs/PROTOCOL.md) |
| evidence/perf/* | throughput and latency runs (see docs/PERF.md) |
| evidence/scale/* | seed and cutover-scale runs (see docs/SCALE.md) |
| evidence/anticheat*.json | scripts/anticheat.py |
| evidence/timeline.jsonl | work log; one JSON object per line |

Token usage fields are `null` in the model-trial record because the model
service did not return them to the trial runner; wall time and the action log
are recorded instead.