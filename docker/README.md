# Docker grading environment

This directory ships the pinned Linux run environment for the Bramble gateway
task package. The same repository is graded two ways: directly in an offline
container (`docker run --network none`) and through the compose stack with the
three pinned dependency services on an internal network.

## Pinned inputs

| Image | Role |
| --- | --- |
| `golang:1.22.9-bookworm` | build and grade image base |
| `postgres:16.3` | compose service `postgres` (healthcheck `pg_isready`) |
| `nats:2.10.14-alpine` | compose service `nats`, started with `-js` |
| `redis:7.2.4` | compose service `redis` (healthcheck `redis-cli ping`) |

`golang:1.22.9-bookworm` is the Go toolchain used inside the image. It already
carries `python3` (3.11), GNU make and git; `docker/gateway.Dockerfile` checks
for them and only runs a non-interactive `apt-get` (`--no-install-recommends`)
when a future base image lacks one of them. The repository has a `vendor/`
directory, so every build in the image runs with `-mod=vendor` and
`GOPROXY=off`, `GOSUMDB=off`, `GOTOOLCHAIN=local`. Grading needs no network and
no third-party module download.

The prebuilt `bramble-grade` image contains the assembled starter gateway and
grader under `/opt/bramble/bin`; every grading run still rebuilds the gateway
from the mounted workspace so the workspace under test is what gets graded.

## Build the grading image

From the repository root:

```
docker build -f docker/gateway.Dockerfile -t bramble-grade:local .
```

The build context is the repository root and the Dockerfile copies the whole
package into `/task`. A one-command rebuild through the wrapper is:

```
python3 scripts/docker_grade.py build
```

Hosts whose registry mirror is a different name must alias or retag the four
pinned images locally; compose uses the plain tags above and runs with
`--pull` disabled by default.

## Offline grading (`docker run --network none`)

```
docker run --rm --network none --cpus 4 --memory 6g \
  -v "$(pwd)":/task -w /task bramble-grade:local \
  python3 scripts/grade.py --arm reference --out evidence/docker/reference.json
```

Use the same command with `--arm starter` (exit 1) or `--arm candidate --patch
<file>` (exit is the grader exit code). The wrapper does this and records the
console transcript next to the report:

```
python3 scripts/docker_grade.py run --arm reference   # exit 0, 19/19
python3 scripts/docker_grade.py run --arm starter     # exit 1, 1/19
```

The wrapper passes the repository root as a read-write bind mount and writes
`evidence/docker/<arm>.json` plus `evidence/docker/<arm>.log`. Logs are scrubbed
of host paths before being written.

## Compose stack (grader + postgres + nats + redis)

```
docker compose -f docker/docker-compose.yml up -d --wait postgres nats redis
docker compose -f docker/docker-compose.yml run --rm -T grader \
  python3 scripts/grade.py --arm reference --out evidence/docker/compose-reference.json
docker compose -f docker/docker-compose.yml down
```

`grader` depends on the three dependency services being healthy, mounts the
repository at `/task`, and runs on the `bramble-grade-internal` network, which
is declared `internal: true`: containers on it reach each other but have no
route to the outside. The gateway under test only binds loopback and never
connects to another container to be graded; the three services run alongside
so their pinned images and healthchecks are exercised in the same stack.

The wrapper runs both arms and writes the transcript to
`evidence/docker/compose.log`:

```
python3 scripts/docker_grade.py compose
```

`scripts/docker_grade.py compose` exits 0 when the reference arm passes and the
starter arm fails as expected.

## Verify the environment

```
python3 scripts/docker_grade.py deps-check   # pinned images, compose config, internal network, egress blocked
python3 scripts/docker_grade.py env          # docker version/info, image digests, compose ps, OOM state, go version/uname
```

`deps-check` probes `postgres:5432`, `nats:4222`, `redis:6379` from inside the
internal network, checks Redis answers `PONG` and NATS reports healthy, and
confirms unrouteable destinations time out (no egress). `env` records the
container runtime evidence into `evidence/docker/ENV.txt`, including
`go version go1.22.9 linux/amd64` and the `uname -a` line produced inside the
image, the image IDs and `RepoDigests`, the compose `ps` table and the
`OOMKilled=false` state of the exited probe container.

All of the commands above are run from the repository root; every path is
relative to it.

## Relation to the root Makefile

The root `Makefile` targets below wrap the same commands and are the
recommended entry points.

| Target | Equivalent |
| --- | --- |
| `make docker-build` | `docker build -f docker/gateway.Dockerfile -t bramble-grade:local .` |
| `make docker-grade ARM=reference` | `docker run --rm --network none ... python3 scripts/grade.py --arm $(ARM) --out evidence/docker/$(ARM).json` |
| `make docker-baseline` | `python3 scripts/docker_grade.py run --arm reference` then `run --arm starter` |
| `make docker-deps-check` | `python3 scripts/docker_grade.py deps-check` |

Suggested recipe block (tabs required by make):

```
BRAMBLE_IMAGE ?= bramble-grade:local
BRAMBLE_RUN   := docker run --rm --network none --cpus 4 --memory 6g -v "$$(pwd)":/task -w /task $(BRAMBLE_IMAGE)

docker-build:
	docker build -f docker/gateway.Dockerfile -t $(BRAMBLE_IMAGE) .

docker-grade:
	$(BRAMBLE_RUN) python3 scripts/grade.py --arm $(ARM) --out evidence/docker/$(ARM).json

docker-baseline:
	-$(BRAMBLE_RUN) python3 scripts/grade.py --arm starter --out evidence/docker/starter.json
	$(BRAMBLE_RUN) python3 scripts/grade.py --arm reference --out evidence/docker/reference.json

docker-deps-check:
	python3 scripts/docker_grade.py deps-check
```

## Recorded evidence

| File | Content |
| --- | --- |
| `evidence/docker/ENV.txt` | docker version/info, image digests, compose ps, OOM probe, in-container go version and uname |
| `evidence/docker/reference.log`, `reference.json` | offline container run, reference arm: 19/19 PASS, exit 0 |
| `evidence/docker/starter.log`, `starter.json` | offline container run, starter arm: 1/19, exit 1 |
| `evidence/docker/compose.log` | compose run of both arms with healthy dependencies |
| `evidence/docker/compose-reference.json`, `compose-starter.json` | the two compose grade reports |
| `evidence/docker/deps-check.log` | pinned images, internal network reachability, egress blocked |

All console transcripts store repository-relative paths only.
