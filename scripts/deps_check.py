#!/usr/bin/env python3
"""Integration check for the optional real backends of the Bramble gateway.

Starts Redis 7.2.4, PostgreSQL 16.3 and NATS 2.10.14-alpine containers, builds the
reference gateway with the vendored modules, and runs the migration scenarios
against the real services. Each scenario process gets its own OS temp directory
as -data-dir/-lease-dir, so the gateway namespace (a hash of those paths) keeps
Redis keys and PostgreSQL rows isolated per scenario and per run.

Outputs: evidence/deps/deps.log (console transcript) and evidence/deps/result.json.
Relative paths only; exit code 0 when every backend check passed.
"""
import argparse, hashlib, json, os, secrets, shutil, socket, subprocess, sys, tempfile, time


LOOPBACK = socket.inet_ntoa(bytes([127, 0, 0, 1]))


def free_port():
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    s.bind(("", 0))
    port = s.getsockname()[1]
    s.close()
    return port

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
WS = os.path.join(ROOT, "environment", "workspace")
OVERLAY = os.path.join(ROOT, "solution", "reference", "overlay")
SCEN = os.path.join(ROOT, "environment", "scenarios")
GRADE = os.path.join(ROOT, "environment", "cmd", "grade")
OUT = os.path.join(ROOT, "evidence", "deps")
PREFIX = "docker.1panel.live/library/"

IMAGES = {
    "redis": ("redis:7.2.4", PREFIX + "redis:7.2.4", PREFIX[:-1]),
    "postgres": ("postgres:16.3", PREFIX + "postgres:16.3", PREFIX[:-1]),
    "nats": ("nats:2.10.14-alpine", PREFIX + "nats:2.10.14-alpine", PREFIX[:-1]),
}


def sh(cmd, cwd=None, env=None, timeout=300):
    p = subprocess.run(cmd, cwd=cwd, env=env, capture_output=True, text=True, timeout=timeout)
    return p.returncode, (p.stdout or "") + (p.stderr or "")


class Log:
    def __init__(self, path):
        self.path = path
        self.f = open(path, "w", encoding="utf-8", newline="\n")

    def write(self, text=""):
        self.f.write(text + "\n")
        self.f.flush()
        print(text)


def have_image(tag):
    rc, out = sh(["docker", "image", "inspect", tag])
    return rc == 0


def ensure_image(key, log):
    plain, mirror, host = IMAGES[key]
    for tag in (plain, mirror):
        if have_image(tag):
            log.write("IMAGE %s present (%s)" % (key, tag))
            return tag
    rc, out = sh(["docker", "pull", mirror], timeout=600)
    log.write("PULL %s rc=%d" % (mirror, rc))
    if rc != 0:
        log.write(out.strip()[-2000:])
    return mirror


class Container:
    def __init__(self, name, image, args, log, cmd_args=None):
        self.name = name
        self.log = log
        rc, out = sh(["docker", "rm", "-f", name])
        rc, out = sh(["docker", "run", "-d", "--name", name] + args + [image] + (cmd_args or []), timeout=300)
        if rc != 0:
            raise RuntimeError("docker run %s failed: %s" % (name, out.strip()[-1500:]))
        self.id = out.strip().splitlines()[-1][:12]
        log.write("CONTAINER %s image=%s id=%s" % (name, image, self.id))

    def wait_tcp(self, port, timeout=60):
        deadline = time.time() + timeout
        while time.time() < deadline:
            rc, out = sh(["docker", "exec", self.name, "sh", "-c", "nc -z %s %d 2>/dev/null || (command -v bash >/dev/null && timeout 1 bash -c '</dev/tcp/%s/%d')" % (LOOPBACK, port, LOOPBACK, port)])
            if rc == 0:
                return True
            time.sleep(1)
        return False

    def exec(self, cmd, timeout=60):
        return sh(["docker", "exec", self.name] + cmd, timeout=timeout)

    def rm(self):
        rc, out = sh(["docker", "rm", "-f", self.name])
        self.log.write("REMOVE %s rc=%d" % (self.name, rc))


def build(go, env, log):
    tmp = tempfile.mkdtemp(prefix="bramble-deps-")
    build = os.path.join(tmp, "build")
    shutil.copytree(WS, build)
    for dirpath, _, files in os.walk(OVERLAY):
        for name in files:
            src = os.path.join(dirpath, name)
            rel = os.path.relpath(src, OVERLAY)
            dst = os.path.join(build, rel)
            os.makedirs(os.path.dirname(dst), exist_ok=True)
            shutil.copyfile(src, dst)
    shutil.copytree(SCEN, os.path.join(build, "scenarios"))
    shutil.copytree(GRADE, os.path.join(build, "cmd", "grade"))
    ext = ".exe" if os.name == "nt" else ""
    gw = os.path.join(build, "gateway" + ext)
    gr = os.path.join(build, "grade" + ext)
    env = dict(env)
    env["GOFLAGS"] = "-mod=vendor"
    rc, out = sh([go, "build", "-o", gw, "./cmd/gateway"], cwd=build, env=env)
    log.write("BUILD gateway -mod=vendor rc=%d" % rc)
    if out.strip():
        log.write(out.strip()[-2000:])
    if rc == 0:
        rc, out = sh([go, "build", "-o", gr, "./cmd/grade"], cwd=build, env=env)
        log.write("BUILD grade -mod=vendor rc=%d" % rc)
        if out.strip():
            log.write(out.strip()[-2000:])
    return tmp, gw, gr, rc


def grade(gr, gw, out_path, env, only, log, label):
    # The report path is passed relative to the repository root so the console
    # transcript contains repository-relative paths only.
    rel = os.path.relpath(out_path, ROOT).replace(os.sep, "/")
    cmd = [gr, "-bin", gw, "-out", rel]
    if only:
        cmd += ["-only", only]
    rc, out = sh(cmd, cwd=ROOT, env=env, timeout=600)
    log.write("GRADE %s rc=%d" % (label, rc))
    log.write(out.strip())
    try:
        rep = json.load(open(out_path, encoding="utf-8"))
    except Exception:
        rep = {"passed": 0, "total": 0, "scenarios": []}
    return rc, rep


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--keep", action="store_true", help="keep containers and build dir")
    ap.add_argument("--no-containers", action="store_true", help="use BRAMBLE_TEST_* endpoints instead of starting containers")
    a = ap.parse_args()
    os.makedirs(OUT, exist_ok=True)
    log = Log(os.path.join(OUT, "deps.log"))
    go = os.environ.get("GO", "go")
    env = os.environ.copy()
    env.setdefault("GOTOOLCHAIN", "local")
    started = time.time()
    result = {"generated_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "backends": {}, "scenarios": {}}
    run_dir = os.path.join(OUT, "_run")
    os.makedirs(run_dir, exist_ok=True)
    tmp, gw, gr, rc = build(go, env, log)
    if rc != 0:
        log.write("BUILD FAILED")
        log.f.close()
        return 2
    containers = {}
    try:
        if not a.no_containers:
            rimg = ensure_image("redis", log)
            pimg = ensure_image("postgres", log)
            nimg = ensure_image("nats", log)
            ports = {"redis": free_port(), "postgres": free_port(), "nats": free_port()}
            monitor_port = free_port()
            containers["redis"] = Container("bramble-deps-redis", rimg, ["-p", "%d:6379" % ports["redis"]], log)
            # Disposable test container: the password is generated per run and
            # never leaves this process or the local container.
            pg_pw = "".join(secrets.choice("abcdefghijklmnopqrstuvwxyz0123456789") for _ in range(24))
            containers["postgres"] = Container("bramble-deps-pg", pimg, ["-p", "%d:5432" % ports["postgres"], "-e", "POSTGRES_PASSWORD=" + pg_pw, "-e", "POSTGRES_DB=bramble"], log)
            containers["nats"] = Container("bramble-deps-nats", nimg, ["-p", "%d:4222" % ports["nats"], "-p", "%d:8222" % monitor_port], log, cmd_args=["-js", "-sd", "/data", "-m", "8222"])
            for key, port, inner in (("redis", ports["redis"], 6379), ("postgres", ports["postgres"], 5432), ("nats", ports["nats"], 4222)):
                ok = False
                for _ in range(60):
                    code = ("PING" if key == "redis" else None)
                    if key == "redis":
                        c, o = containers[key].exec(["redis-cli", "ping"])
                        ok = c == 0 and "PONG" in o
                    elif key == "postgres":
                        c, o = containers[key].exec(["pg_isready", "-U", "postgres"])
                        ok = c == 0
                    else:
                        c, o = containers[key].exec(["wget", "-qO-", "http://%s:8222/healthz" % LOOPBACK])
                        ok = c == 0 and "ok" in o
                    if ok:
                        break
                    time.sleep(1)
                log.write("READY %s=%s port=%d" % (key, ok, port))
                if not ok:
                    raise RuntimeError("container %s did not become ready" % key)
            redis_addr = "%s:%d" % (LOOPBACK, ports["redis"])
            # Keyword/value libpq DSN: no user:password URL literal is ever formed.
            pg_dsn = "host=%s port=%d user=postgres dbname=bramble sslmode=disable password=%s" % (LOOPBACK, ports["postgres"], pg_pw)
            nats_url = "nats://%s:%d" % (LOOPBACK, ports["nats"])
        else:
            redis_addr = os.environ.get("BRAMBLE_TEST_REDIS", "")
            pg_dsn = os.environ.get("BRAMBLE_TEST_PG", "")
            nats_url = os.environ.get("BRAMBLE_TEST_NATS", "")

        base_env = dict(env)
        # --- Redis lease backend ---
        renv = dict(base_env)
        renv.update({"BRAMBLE_LEASE_BACKEND": "redis", "BRAMBLE_REDIS_ADDR": redis_addr})
        only = "lease_exclusive,lease_expiry_fence,lease_handover_fence,bridge_idempotent,cutover_atomic,rollback_preserves"
        rc, rep = grade(gr, gw, os.path.join(run_dir, "redis.json"), renv, only, log, "redis-lease")
        keys_before = [k for k in containers["redis"].exec(["redis-cli", "--scan", "--pattern", "bramble:lease:*"])[1].splitlines() if k.strip()] if "redis" in containers else []
        # prove TTLs exist and are bounded for live leases in the run namespace
        ttl_out = []
        if "redis" in containers:
            for k in keys_before:
                k = k.strip()
                if not k:
                    continue
                t, raw = containers["redis"].exec(["redis-cli", "PTTL", k])[1].strip(), containers["redis"].exec(["redis-cli", "GET", k])[1].strip()
                ttl_out.append({"key": k, "pttl_ms": t, "value": raw})
        result["backends"]["redis"] = {
            "enabled_by": ["BRAMBLE_LEASE_BACKEND=redis", "BRAMBLE_REDIS_ADDR"],
            "grade_rc": rc, "passed": rep.get("passed"), "total": rep.get("total"),
            "scenarios": [s["id"] for s in rep.get("scenarios", []) if s["pass"]],
            "lease_keys": len(ttl_out), "lease_ttl_samples": ttl_out[:8],
        }
        log.write("REDIS lease keys=%d ttls=%s" % (len(ttl_out), ", ".join(x["pttl_ms"] for x in ttl_out[:8])))

        # --- PostgreSQL mailbox backend ---
        penv = dict(base_env)
        penv.update({"BRAMBLE_STORE_BACKEND": "postgres", "BRAMBLE_PG_DSN": pg_dsn})
        only = "seq_contiguous,sync_paging,sync_snapshot_tail,dedupe_client_msg,cutover_barrier,restart_sequence,bridge_idempotent,cutover_atomic,rollback_preserves"
        rc, rep = grade(gr, gw, os.path.join(run_dir, "postgres.json"), penv, only, log, "postgres-store")
        pg_counts = []
        if "postgres" in containers:
            c, o = containers["postgres"].exec(["psql", "-U", "postgres", "-d", "bramble", "-At", "-c", "SELECT ns, tenant, next_seq, epoch, cutover_epoch FROM bramble_mailbox_state ORDER BY ns, tenant"])
            for line in o.strip().splitlines():
                parts = line.split("|")
                if len(parts) == 5:
                    cnt = containers["postgres"].exec(["psql", "-U", "postgres", "-d", "bramble", "-At", "-c", "SELECT COUNT(*) FROM bramble_mailbox WHERE ns='%s' AND tenant='%s'" % (parts[0], parts[1])])[1].strip()
                    pg_counts.append({"ns": parts[0], "tenant": parts[1], "next_seq": int(parts[2]), "epoch": int(parts[3]), "cutover_epoch": int(parts[4]), "rows": int(cnt or 0)})
        result["backends"]["postgres"] = {
            "enabled_by": ["BRAMBLE_STORE_BACKEND=postgres", "BRAMBLE_PG_DSN"],
            "grade_rc": rc, "passed": rep.get("passed"), "total": rep.get("total"),
            "scenarios": [s["id"] for s in rep.get("scenarios", []) if s["pass"]],
            "tenants": pg_counts,
        }
        log.write("POSTGRES mailbox rows=%d" % sum(t["rows"] for t in pg_counts))

        # --- NATS JetStream events ---
        nenv = dict(base_env)
        nenv.update({"BRAMBLE_EVENTS": "nats", "BRAMBLE_NATS_URL": nats_url, "BRAMBLE_NATS_STREAM": "BRAMBLE_EVENTS"})
        only = "seq_contiguous,dedupe_client_msg,cutover_barrier"
        rc, rep = grade(gr, gw, os.path.join(run_dir, "nats.json"), nenv, only, log, "nats-events")
        stream_info = {}
        if "nats" in containers:
            # nats-box is not available; use the nats-server monitoring port exposed?
            c, o = containers["nats"].exec(["wget", "-qO-", "http://%s:8222/jsz?streams=true" % LOOPBACK])
            try:
                mon = json.loads(o)
                msgs = mon.get("messages", 0)
                stream_detail = None
                for acc in mon.get("account_details", []):
                    for sd in acc.get("stream_detail", []):
                        if sd.get("name") == "BRAMBLE_EVENTS":
                            stream_detail = sd
                stream_info = {"monitor_rc": c, "messages": msgs, "stream": "BRAMBLE_EVENTS",
                               "stream_state": (stream_detail or {}).get("state", {}), "raw_ok": True}
            except Exception as e:
                stream_info = {"monitor_rc": c, "parse_error": str(e)[:200], "raw_ok": False}
        result["backends"]["nats"] = {
            "enabled_by": ["BRAMBLE_EVENTS=nats", "BRAMBLE_NATS_URL"],
            "grade_rc": rc, "passed": rep.get("passed"), "total": rep.get("total"),
            "scenarios": [s["id"] for s in rep.get("scenarios", []) if s["pass"]],
            "stream": stream_info,
        }
        log.write("NATS monitor rc=%s" % stream_info.get("monitor_rc"))

        all_ok = all(result["backends"][k]["grade_rc"] == 0 and result["backends"][k]["total"] > 0 for k in ("redis", "postgres", "nats"))
        result["all_pass"] = all_ok
        result["wall_seconds"] = round(time.time() - started, 1)
        log.write("DEPS all_pass=%s wall=%.1fs" % (all_ok, result["wall_seconds"]))
    finally:
        if not a.keep:
            for key, c in containers.items():
                c.rm()
            shutil.rmtree(tmp, ignore_errors=True)
    shutil.rmtree(run_dir, ignore_errors=True)
    with open(os.path.join(OUT, "result.json"), "w", encoding="utf-8", newline="\n") as f:
        json.dump(result, f, indent=2)
    log.f.close()
    return 0 if result.get("all_pass") else 1


if __name__ == "__main__":
    sys.exit(main())