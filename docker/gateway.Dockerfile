# syntax=docker/dockerfile:1
# Pinned Linux grading image for the Bramble gateway task package.
# Build from the repository root:
#   docker build -f docker/gateway.Dockerfile -t bramble-grade:local .
FROM golang:1.22.9-bookworm AS bramble-grade

SHELL ["/bin/bash", "-euxo", "pipefail", "-c"]

# The pinned base is Go 1.22.9 on Debian bookworm. python3, make and git are
# present in that base; install them only when a future base trims them, and
# keep DEBIAN_FRONTEND pinned so apt never prompts.
RUN need=0; \
    for tool in python3 make git; do command -v "$tool" >/dev/null 2>&1 || need=1; done; \
    if [ "$need" = 1 ]; then \
      DEBIAN_FRONTEND=noninteractive apt-get update && \
      DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends python3 make git && \
      rm -rf /var/lib/apt/lists/*; \
    fi; \
    ln -sf /usr/bin/python3 /usr/local/bin/python; \
    python3 --version; \
    make --version | head -1; \
    git --version

WORKDIR /task
COPY . /task

# Prebuild the starter gateway and the assembled grader so the image proves the
# toolchain works before any container run. Grading itself rebuilds the
# candidate workspace on every run; vendor mode is used when vendor/ exists.
RUN set -euxo pipefail; \
    mod_flag="-mod=mod"; \
    if [ -f /task/environment/workspace/vendor/modules.txt ]; then mod_flag="-mod=vendor"; fi; \
    build_dir="$(mktemp -d)"; \
    cp -a /task/environment/workspace/. "$build_dir/"; \
    cp -a /task/environment/scenarios "$build_dir/scenarios"; \
    cp -a /task/environment/cmd/grade "$build_dir/cmd/grade"; \
    mkdir -p /opt/bramble/bin; \
    cd "$build_dir"; \
    GOFLAGS="$mod_flag" GOTOOLCHAIN=local CGO_ENABLED=0 go build -o /opt/bramble/bin/bramble-gateway ./cmd/gateway; \
    GOFLAGS="$mod_flag" GOTOOLCHAIN=local CGO_ENABLED=0 go build -o /opt/bramble/bin/bramble-grade ./cmd/grade; \
    rm -rf "$build_dir"; \
    test -x /opt/bramble/bin/bramble-gateway; \
    test -x /opt/bramble/bin/bramble-grade

# Grading containers run offline. Vendor mode resolves the pinned third-party
# modules copied with the repository; GOPROXY=off makes any accidental fetch
# fail fast instead of reaching the network.
ENV GOFLAGS=-mod=vendor \
    GOTOOLCHAIN=local \
    GOPROXY=off \
    GOSUMDB=off \
    PYTHONDONTWRITEBYTECODE=1

CMD ["/bin/bash"]
