#!/usr/bin/env python3
"""Docker-based grading wrapper for the Bramble gateway task package.

Subcommands:
  build      build docker/gateway.Dockerfile as bramble-grade:local
  run        grade one arm in an offline container (docker run --network none)
  compose    grade reference and starter through docker/docker-compose.yml
  env        record docker, image, compose and in-container runtime facts
  deps-check verify the pinned dependency images and the internal network

Logs and reports use repository-relative paths; host paths are scrubbed.
Exit codes: run returns the grader exit code; compose returns 0 when the
reference arm passes and the starter arm fails as expected; the other
subcommands return 0 on success.
"""
import argparse
import json
import os
import re
import subprocess
import sys
import time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
IMAGE = "bramble-grade:local"
DOCKERFILE = "docker/gateway.Dockerfile"
COMPOSE_FILE = os.path.join("docker", "docker-compose.yml")
PINNED = [
    "golang:1.22.9-bookworm",
    "postgres:16.3",
    "nats:2.10.14-alpine",
    "redis:7.2.4",
]
DEPS = ["postgres", "nats", "redis"]
NETWORK = "bramble-grade-internal"

PROBE = "\n".join([
    "import socket, sys, urllib.request",
    "ok = True",
    "for host, port in [('postgres', 5432), ('nats', 4222), ('redis', 6379)]:",
    "    s = socket.create_connection((host, port), timeout=5)",
    "    print('reachable', host, port)",
    "    s.close()",
    "s = socket.create_connection(('redis', 6379), timeout=5)",
    "s.sendall(b'PING\\r\\n')",
    "reply = s.recv(64).decode('ascii', 'replace').strip()",
    "s.close()",
    "print('redis_ping', reply)",
    "if reply != '+PONG': ok = False",
    "health = urllib.request.urlopen('http://nats:8222/healthz', timeout=5).read().decode('utf-8', 'replace').strip()",
    "print('nats_healthz', health)",
    "if 'ok' not in health: ok = False",
    "for host, port in [('1.1.1.1', 443), ('8.8.8.8', 53)]:",
    "    try:",
    "        socket.create_connection((host, port), timeout=3)",
    "        print('unexpected_reachable', host, port)",
    "        ok = False",
    "    except OSError as exc:",
    "        print('blocked', host, port, type(exc).__name__)",
    "sys.exit(0 if ok else 1)",
])


def sanitize(text):
    text = (text or "").replace("\r\n", "\n").replace("\r", "\n")
    for variant in sorted({ROOT, ROOT.replace("\\", "/")}, key=len, reverse=True):
        text = text.replace(variant, "<repo>")
    text = re.sub(r"(?<![A-Za-z0-9])[A-Za-z]:[\\/][^\s\"'<>|]*", "<host-path>", text)
    text = re.sub(r"[a-z0-9.-]+\.live/library/", "", text)
    text = re.sub(r"[a-z0-9.-]+\.live/", "", text)
    return text


def sh(cmd, cwd=None, timeout=900):
    try:
        p = subprocess.run(cmd, cwd=cwd, capture_output=True, text=True,
                           encoding="utf-8", errors="replace", timeout=timeout)
        return p.returncode, sanitize((p.stdout or "") + (p.stderr or ""))
    except FileNotFoundError as exc:
        return 127, sanitize(str(exc))
    except subprocess.TimeoutExpired as exc:
        out = (exc.stdout or "") + (exc.stderr or "") if isinstance(exc.stdout, str) else ""
        return 124, sanitize(out + "\ntimeout after %ss" % timeout)


def rel(path):
    return path.replace("\\", "/")


def write_log(path, text):
    full = os.path.join(ROOT, path)
    os.makedirs(os.path.dirname(full), exist_ok=True)
    with open(full, "w", encoding="utf-8", newline="\n") as f:
        f.write(sanitize(text).rstrip() + "\n")
    return rel(path)


def append_log(path, text):
    full = os.path.join(ROOT, path)
    os.makedirs(os.path.dirname(full), exist_ok=True)
    with open(full, "a", encoding="utf-8", newline="\n") as f:
        f.write(sanitize(text).rstrip() + "\n")


def cmd_build(a):
    cmd = ["docker", "build", "-f", DOCKERFILE, "-t", IMAGE, "."]
    rc, out = sh(cmd, cwd=ROOT, timeout=a.timeout)
    tail = "\n".join([ln for ln in out.splitlines() if ln.strip()][-12:])
    print(tail)
    print("DOCKER_BUILD rc=%d image=%s" % (rc, IMAGE))
    return rc


def run_one(a, out_rel, log_rel, header=True):
    os.makedirs(os.path.join(ROOT, os.path.dirname(out_rel)), exist_ok=True)
    cmd = ["docker", "run", "--rm", "--network", "none", "--cpus", "4", "--memory", "6g",
           "-v", ROOT + ":/task", "-w", "/task", a.image,
           "python3", "scripts/grade.py", "--arm", a.arm, "--out", out_rel]
    rc, out = sh(cmd, cwd=ROOT, timeout=a.timeout)
    parts = []
    if header:
        parts += [
            "# Bramble gateway container grading transcript",
            "# engine: docker run --rm --network none --cpus 4 --memory 6g -v <repo>:/task -w /task %s" % a.image,
            "# command: python3 scripts/grade.py --arm %s --out %s" % (a.arm, out_rel),
        ]
    parts.append(out.rstrip())
    parts.append("GRADE_EXIT=%d" % rc)
    write_log(log_rel, "\n".join(parts))
    return rc


def cmd_run(a):
    out_rel = a.out or ("evidence/docker/%s.json" % a.arm)
    log_rel = a.log or ("evidence/docker/%s.log" % a.arm)
    rc = run_one(a, rel(out_rel), rel(log_rel))
    print("wrote %s and %s (exit %d)" % (rel(out_rel), rel(log_rel), rc))
    return rc


def compose(a, *args, timeout=None):
    cmd = ["docker", "compose", "-f", COMPOSE_FILE] + list(args)
    return sh(cmd, cwd=ROOT, timeout=timeout or a.timeout)


def cmd_compose(a):
    arms = [s.strip() for s in a.arms.split(",") if s.strip()]
    log_rel = rel(a.log or "evidence/docker/compose.log")
    transcript = ["# Bramble gateway compose grading transcript",
                  "# compose file: docker/docker-compose.yml",
                  "# network: %s (internal: true)" % NETWORK,
                  "# services: grader, postgres, nats, redis", ""]
    rc, out = compose(a, "up", "-d", "--wait", *DEPS)
    transcript += ["$ docker compose -f docker/docker-compose.yml up -d --wait postgres nats redis",
                   "UP_EXIT=%d" % rc, out.rstrip(), ""]
    if rc != 0:
        write_log(log_rel, "\n".join(transcript))
        print("compose up failed; see %s" % log_rel)
        return rc
    expected = {"reference": 0, "starter": 1}
    all_ok = True
    for arm in arms:
        out_rel = "evidence/docker/compose-%s.json" % arm
        run_cmd = ["docker", "compose", "-f", COMPOSE_FILE, "run", "--rm", "-T",
                   "--name", "bramble-grade-compose-%s" % arm, "grader",
                   "python3", "scripts/grade.py", "--arm", arm, "--out", out_rel]
        crc, cout = sh(run_cmd, cwd=ROOT, timeout=a.timeout)
        transcript += ["$ docker compose -f docker/docker-compose.yml run --rm -T grader python3 scripts/grade.py --arm %s --out %s" % (arm, out_rel),
                       cout.rstrip(), "GRADE_EXIT=%d arm=%s" % (crc, arm), ""]
        want = expected.get(arm)
        if want is not None and crc != want:
            all_ok = False
    prc, pout = compose(a, "ps", "--format", "table {{.Name}}\t{{.Image}}\t{{.Service}}\t{{.Status}}")
    transcript += ["$ docker compose -f docker/docker-compose.yml ps", pout.rstrip(), ""]
    write_log(log_rel, "\n".join(transcript))
    if not a.keep_up:
        compose(a, "down")
    print("wrote %s" % log_rel)
    return 0 if all_ok else 1


def env_section(title):
    return "== %s ==" % title


def cmd_env(a):
    out_rel = rel(a.out or "evidence/docker/ENV.txt")
    L = ["Bramble gateway container environment record",
         "Captured (UTC): " + time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
         "Host paths are scrubbed; container paths such as /task appear as-is.", ""]
    rc, out = sh(["docker", "version"])
    L += [env_section("docker version"), out.rstrip(), "EXIT=%d" % rc, ""]
    rc, out = sh(["docker", "compose", "version"])
    L += [env_section("docker compose version"), out.rstrip(), "EXIT=%d" % rc, ""]
    rc, out = sh(["docker", "info", "--format", "{{json .}}"])
    info_line = "docker info rc=%d" % rc
    if rc == 0:
        try:
            info = json.loads(out)
            keys = ["ServerVersion", "OSType", "Architecture", "NCPU", "MemTotal", "Driver",
                    "CgroupDriver", "CgroupVersion", "KernelVersion", "OperatingSystem"]
            info_line = " ".join("%s=%s" % (k, info.get(k)) for k in keys)
        except Exception as exc:
            info_line = "docker info rc=0 parse_error=%s" % type(exc).__name__
    L += [env_section("docker info (server)"), info_line, ""]
    L.append(env_section("images"))
    for img in PINNED + [IMAGE]:
        rc, out = sh(["docker", "image", "inspect", img, "--format",
                      "Id={{.Id}} RepoTags={{json .RepoTags}} RepoDigests={{json .RepoDigests}} Created={{.Created}} Size={{.Size}}"])
        L.append("%s rc=%d %s" % (img, rc, out.strip()))
    L.append("")
    rc, out = compose(a, "ps", "--format", "table {{.Name}}\t{{.Image}}\t{{.Service}}\t{{.Status}}")
    L += [env_section("compose ps"), out.rstrip(), "EXIT=%d" % rc, ""]
    probe = ("go version; uname -a; python3 --version; make --version | head -1; git --version; "
             "head -2 /etc/os-release; nproc; command -v go python3 python make git; "
             "echo GOFLAGS=$GOFLAGS GOPROXY=$GOPROXY GOTOOLCHAIN=$GOTOOLCHAIN; "
             "cat /sys/fs/cgroup/cpu.max 2>/dev/null; cat /sys/fs/cgroup/memory.max 2>/dev/null")
    rc, out = sh(["docker", "run", "--rm", "--network", "none", "--cpus", "4", "--memory", "6g",
                  "--entrypoint", "bash", a.image, "-c", probe])
    L += [env_section("container runtime: go version, uname -a (--network none --cpus 4 --memory 6g)"),
          out.rstrip(), "EXIT=%d" % rc, ""]
    rc, out = sh(["docker", "run", "--name", "bramble-grade-oom-probe", "--network", "none", "--cpus", "4",
                  "--memory", "6g", a.image, "true"])
    irc, iout = sh(["docker", "inspect", "--format",
                    "Name={{.Name}} Status={{.State.Status}} ExitCode={{.State.ExitCode}} OOMKilled={{.State.OOMKilled}}",
                    "bramble-grade-oom-probe"])
    sh(["docker", "rm", "-f", "bramble-grade-oom-probe"])
    L += [env_section("container exit / OOM probe"), "run_exit=%d" % rc, iout.rstrip(), "EXIT=%d" % irc, ""]
    L.append(env_section("compose containers state"))
    for svc in DEPS:
        qrc, qout = compose(a, "ps", "-q", svc)
        cid = qout.strip().splitlines()[0] if qout.strip() else ""
        if qrc == 0 and cid:
            irc, iout = sh(["docker", "inspect", "--format",
                            "Name={{.Name}} Status={{.State.Status}} ExitCode={{.State.ExitCode}} OOMKilled={{.State.OOMKilled}}", cid])
            L.append("%s %s" % (svc, iout.strip()))
        else:
            L.append("%s not running (compose ps rc=%d)" % (svc, qrc))
    L.append("")
    write_log(out_rel, "\n".join(L))
    print("wrote %s" % out_rel)
    return 0


def cmd_deps_check(a):
    log_rel = rel(a.log or "evidence/docker/deps-check.log")
    L = ["# Bramble gateway Docker dependency check",
         "# pinned images, compose config, internal network reachability and egress blocking", ""]
    ok = True
    for img in PINNED + [IMAGE]:
        rc, out = sh(["docker", "image", "inspect", img, "--format", "Id={{.Id}} RepoTags={{json .RepoTags}} RepoDigests={{json .RepoDigests}}"])
        L.append("%s rc=%d %s" % (img, rc, out.strip()))
        if rc != 0:
            ok = False
    rc, out = sh(["docker", "compose", "-f", COMPOSE_FILE, "config", "-q"], cwd=ROOT)
    L += ["", "compose config -q rc=%d" % rc, out.rstrip(), ""]
    if rc != 0:
        ok = False
    rc, out = compose(a, "up", "-d", "--wait", *DEPS)
    L += ["$ docker compose -f docker/docker-compose.yml up -d --wait postgres nats redis", "UP_EXIT=%d" % rc, out.rstrip(), ""]
    if rc != 0:
        ok = False
    else:
        rc, out = sh(["docker", "run", "--rm", "--network", NETWORK, "--entrypoint", "python3", a.image, "-c", PROBE])
        L += ["$ docker run --rm --network %s --entrypoint python3 %s -c <probe>" % (NETWORK, a.image), out.rstrip(), "PROBE_EXIT=%d" % rc, ""]
        if rc != 0:
            ok = False
        for svc, cmd in [("postgres", ["exec", "-T", "postgres", "pg_isready", "-U", "bramble", "-d", "bramble"]),
                         ("nats", ["exec", "-T", "nats", "nats-server", "--version"]),
                         ("redis", ["exec", "-T", "redis", "redis-cli", "ping"])]:
            rc, out = compose(a, *cmd)
            L.append("%s rc=%d %s" % (svc, rc, out.strip()))
            if rc != 0:
                ok = False
        rc, out = compose(a, "ps", "--format", "table {{.Name}}\t{{.Image}}\t{{.Service}}\t{{.Status}}")
        L += ["", "$ docker compose -f docker/docker-compose.yml ps", out.rstrip(), ""]
    L += ["DEPS_CHECK all_pass=%s" % ("true" if ok else "false")]
    write_log(log_rel, "\n".join(L))
    if not a.keep_up:
        compose(a, "down")
    print("wrote %s (all_pass=%s)" % (log_rel, ok))
    return 0 if ok else 1


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest="cmd", required=True)
    common = dict()
    p = sub.add_parser("build"); p.set_defaults(func=cmd_build)
    p.add_argument("--timeout", type=int, default=1800)
    p = sub.add_parser("run"); p.set_defaults(func=cmd_run)
    p.add_argument("--arm", default=os.environ.get("ARM", "reference"), choices=["starter", "reference", "candidate", "current"])
    p.add_argument("--patch", default=os.environ.get("PATCH", ""))
    p.add_argument("--out", default="")
    p.add_argument("--log", default="")
    p.add_argument("--image", default=IMAGE)
    p.add_argument("--timeout", type=int, default=1800)
    p = sub.add_parser("compose"); p.set_defaults(func=cmd_compose)
    p.add_argument("--arms", default="reference,starter")
    p.add_argument("--log", default="")
    p.add_argument("--image", default=IMAGE)
    p.add_argument("--keep-up", action="store_true")
    p.add_argument("--timeout", type=int, default=1800)
    p = sub.add_parser("env"); p.set_defaults(func=cmd_env)
    p.add_argument("--out", default="")
    p.add_argument("--image", default=IMAGE)
    p.add_argument("--timeout", type=int, default=600)
    p = sub.add_parser("deps-check"); p.set_defaults(func=cmd_deps_check)
    p.add_argument("--log", default="")
    p.add_argument("--image", default=IMAGE)
    p.add_argument("--keep-up", action="store_true")
    p.add_argument("--timeout", type=int, default=900)
    a = ap.parse_args()
    return a.func(a)


if __name__ == "__main__":
    sys.exit(main())
