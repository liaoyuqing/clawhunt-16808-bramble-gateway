#!/usr/bin/env python3
"""Throughput and latency benchmark for a built Bramble gateway binary.

Drives the real HTTP /op surface of one gateway process (ephemeral loopback
port announced through a temporary address file) and writes
evidence/perf/perf.json plus evidence/perf/perf.log. Zero third-party
dependencies; Python 3 standard library only.

Measured phases:
  append_concurrent  N concurrent mail.append across a thread pool
  sync_paged         full readback through mail.sync pages of --page records
  sync_tail          single sync from the final cursor (empty tail)
  append_serial      N sequential appends on a second tenant

Latency percentiles are reported for every phase. All paths in the report are
relative to the repository root. Console and JSON contain no wall-clock host
details beyond generated_at.
"""
import argparse
import json
import os
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import urllib.request

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
def _post_json(opener, url, payload, timeout=30.0):
    data = json.dumps(payload).encode("utf-8")
    req = urllib.request.Request(url, data=data, headers={"content-type": "application/json"})
    with opener.open(req, timeout=timeout) as resp:
        return json.loads(resp.read().decode("utf-8"))


def percentile(sorted_values, p):
    if not sorted_values:
        return 0.0
    if len(sorted_values) == 1:
        return float(sorted_values[0])
    k = (len(sorted_values) - 1) * (p / 100.0)
    lo = int(k)
    hi = min(lo + 1, len(sorted_values) - 1)
    frac = k - lo
    return float(sorted_values[lo] * (1 - frac) + sorted_values[hi] * frac)


def summarize_ms(sorted_values):
    if not sorted_values:
        return {}
    return {
        "count": len(sorted_values),
        "min_ms": round(sorted_values[0], 3),
        "p50_ms": round(percentile(sorted_values, 50), 3),
        "p95_ms": round(percentile(sorted_values, 95), 3),
        "p99_ms": round(percentile(sorted_values, 99), 3),
        "max_ms": round(sorted_values[-1], 3),
        "mean_ms": round(sum(sorted_values) / len(sorted_values), 3),
    }


def build_gateway(arm, workspace, tmp_root):
    root = ROOT
    env = os.environ.copy()
    env.setdefault("GOFLAGS", "-mod=mod")
    env.setdefault("GOTOOLCHAIN", "local")
    go = env.get("GO", "go")
    src = workspace if workspace else os.path.join(ROOT, "environment", "workspace")
    tree = os.path.join(tmp_root, "tree")
    shutil.copytree(src, tree)
    if arm == "reference":
        rc = subprocess.call([
            "git", "-c", "core.autocrlf=false", "apply", "--ignore-whitespace", "--whitespace=nowarn",
            os.path.join(root, "solution", "reference.patch"),
        ], cwd=tree, env=env)
        if rc != 0:
            raise RuntimeError("apply reference.patch failed")
    exe = os.path.join(tmp_root, "gateway-perf.exe" if os.name == "nt" else "gateway-perf")
    rc = subprocess.call([go, "build", "-o", exe, "./cmd/gateway"], cwd=tree, env=env)
    if rc != 0:
        raise RuntimeError("go build ./cmd/gateway failed")
    return exe


def start_gateway(bin_path, workdir, lease_ttl="300s"):
    addr_file = os.path.join(workdir, "addr.txt")
    if os.path.exists(addr_file):
        os.remove(addr_file)
    args = [
        bin_path, "-name", "perf", "-mode", "new",
        "-data-dir", os.path.join(workdir, "data"),
        "-lease-dir", os.path.join(workdir, "leases"),
        "-bridge-dir", os.path.join(workdir, "bridge"),
        "-legacy-dir", os.path.join(workdir, "legacy"),
        "-lease-ttl", lease_ttl,
    ]
    env = dict(os.environ)
    env["BRAMBLE_ADDR_FILE"] = addr_file
    proc = subprocess.Popen(args, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    deadline = time.time() + 15
    addr = ""
    while time.time() < deadline:
        if os.path.exists(addr_file):
            try:
                with open(addr_file, "r", encoding="ascii") as f:
                    addr = f.read().strip()
            except OSError:
                addr = ""
            if addr:
                break
        time.sleep(0.02)
    if not addr:
        proc.kill()
        proc.wait()
        raise RuntimeError("gateway did not announce an address")
    base = "http://" + addr
    return proc, base


def wait_healthy(base, timeout=10.0):
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(base + "/healthz", timeout=2) as resp:
                if resp.status == 200:
                    return True
        except Exception:
            time.sleep(0.02)
    return False


def phase_append(base, tenant, epoch, total, workers, cid_prefix, senders, opener_factory):
    client_opener = opener_factory()
    durations = []
    lock = threading.Lock()
    errors = []
    cursor = [0]

    def worker():
        local = []
        while True:
            with lock:
                if cursor[0] >= total:
                    break
                i = cursor[0]
                cursor[0] += 1
            cid = "%s-%05d" % (cid_prefix, i)
            payload = {
                "op": "mail.append", "tenant": tenant, "epoch": epoch,
                "client_msg_id": cid, "room": "perf",
                "sender": senders[i % len(senders)], "text": "perf payload %05d" % i,
            }
            t0 = time.perf_counter()
            try:
                r = _post_json(client_opener, base + "/op", payload, timeout=30.0)
                dt = (time.perf_counter() - t0) * 1000.0
                if not r.get("ok"):
                    with lock:
                        errors.append("append %s failed: code=%s error=%s" % (cid, r.get("code"), r.get("error")))
                else:
                    local.append(dt)
            except Exception as exc:
                with lock:
                    errors.append("append %s error: %s" % (cid, exc))
        with lock:
            durations.extend(local)

    threads = [threading.Thread(target=worker) for _ in range(workers)]
    t0 = time.perf_counter()
    for th in threads:
        th.start()
    for th in threads:
        th.join()
    wall = time.perf_counter() - t0
    return wall, durations, errors


def main():
    ap = argparse.ArgumentParser(description="Bramble gateway throughput benchmark")
    ap.add_argument("--bin", default="",
                    help="prebuilt gateway binary; default builds from --arm")
    ap.add_argument("--arm", default="reference", choices=["reference", "starter", "current"],
                    help="which tree to build when --bin is empty")
    ap.add_argument("--workspace", default="", help="workspace directory for --arm current")
    ap.add_argument("--records", type=int, default=500)
    ap.add_argument("--workers", type=int, default=8)
    ap.add_argument("--page", type=int, default=50)
    ap.add_argument("--serial", type=int, default=50)
    ap.add_argument("--tenant", default="perf-t1")
    ap.add_argument("--tenant2", default="perf-t2")
    ap.add_argument("--out", default="evidence/perf/perf.json")
    ap.add_argument("--log", default="evidence/perf/perf.log")
    ap.add_argument("--min-ops", type=float, default=0.0)
    a = ap.parse_args()

    out_path = a.out if os.path.isabs(a.out) else os.path.join(ROOT, a.out)
    log_path = a.log if os.path.isabs(a.log) else os.path.join(ROOT, a.log)
    os.makedirs(os.path.dirname(out_path), exist_ok=True)
    os.makedirs(os.path.dirname(log_path), exist_ok=True)

    lines = []
    def say(msg):
        print(msg)
        lines.append(msg)

    workdir = tempfile.mkdtemp(prefix="bramble-perf-")
    proc = None
    try:
        bin_path = a.bin
        if not bin_path:
            bin_path = build_gateway(a.arm, a.workspace, workdir)
        elif not os.path.isfile(bin_path):
            say("PERF error: gateway binary not found: %s" % bin_path)
            return 2
        proc, base = start_gateway(bin_path, workdir)
        if not wait_healthy(base):
            say("PERF error: gateway not healthy")
            return 2
        opener = urllib.request.build_opener()

        def opener_factory():
            return urllib.request.build_opener()

        acq = _post_json(opener, base + "/op", {"op": "lease.acquire", "tenant": a.tenant})
        acq2 = _post_json(opener, base + "/op", {"op": "lease.acquire", "tenant": a.tenant2})
        if not acq.get("ok") or not acq2.get("ok"):
            say("PERF error: lease.acquire failed: %s %s" % (acq, acq2))
            return 2
        epoch = int(acq.get("epoch", 1))
        epoch2 = int(acq2.get("epoch", 1))
        senders = ["u%02d" % i for i in range(min(32, max(1, a.workers)))]

        wall, durations, errors = phase_append(
            base, a.tenant, epoch, a.records, a.workers, "c", senders, opener_factory)
        if errors:
            for e in errors[:5]:
                say("PERF error: " + e)
            return 2
        ops = len(durations) / wall if wall > 0 else 0.0
        append_summary = summarize_ms(sorted(durations))
        append_summary["wall_seconds"] = round(wall, 3)
        append_summary["ops_per_second"] = round(ops, 1)
        append_summary["workers"] = a.workers
        append_summary["records"] = a.records
        say("perf phase=append_concurrent tenant=%s records=%d workers=%d wall_s=%.3f ops_per_second=%.1f "
            "p50_ms=%.3f p95_ms=%.3f p99_ms=%.3f" %
            (a.tenant, a.records, a.workers, wall, ops,
             append_summary["p50_ms"], append_summary["p95_ms"], append_summary["p99_ms"]))

        # Paged sync readback.
        sync_durations = []
        total_msgs = 0
        pages = 0
        cursor = ""
        t0 = time.perf_counter()
        while pages < 100000:
            p0 = time.perf_counter()
            r = _post_json(opener, base + "/op",
                           {"op": "mail.sync", "tenant": a.tenant, "after": cursor, "limit": a.page})
            sync_durations.append((time.perf_counter() - p0) * 1000.0)
            if not r.get("ok"):
                say("PERF error: sync failed: code=%s error=%s" % (r.get("code"), r.get("error")))
                return 2
            total_msgs += len(r.get("messages", []))
            pages += 1
            cursor = r.get("cursor", "")
            if not r.get("has_more"):
                break
        sync_wall = time.perf_counter() - t0
        sync_summary = summarize_ms(sorted(sync_durations))
        sync_summary["pages"] = pages
        sync_summary["messages"] = total_msgs
        sync_summary["page_size"] = a.page
        sync_summary["wall_seconds"] = round(sync_wall, 3)
        sync_summary["ops_per_second"] = round(pages / sync_wall, 1) if sync_wall > 0 else 0.0
        say("perf phase=sync_paged tenant=%s pages=%d messages=%d page_size=%d wall_s=%.3f "
            "p50_ms=%.3f p95_ms=%.3f p99_ms=%.3f" %
            (a.tenant, pages, total_msgs, a.page, sync_wall,
             sync_summary["p50_ms"], sync_summary["p95_ms"], sync_summary["p99_ms"]))
        if total_msgs != a.records:
            say("PERF error: sync readback got %d messages, want %d" % (total_msgs, a.records))
            return 2

        # Empty-tail sync from the final cursor.
        tl = []
        for _ in range(20):
            p0 = time.perf_counter()
            r = _post_json(opener, base + "/op",
                           {"op": "mail.sync", "tenant": a.tenant, "after": cursor, "limit": a.page})
            tl.append((time.perf_counter() - p0) * 1000.0)
            if not r.get("ok") or r.get("messages"):
                say("PERF error: tail sync returned unexpected result")
                return 2
        tail_summary = summarize_ms(sorted(tl))
        say("perf phase=sync_tail tenant=%s calls=20 p50_ms=%.3f p95_ms=%.3f p99_ms=%.3f" %
            (a.tenant, tail_summary["p50_ms"], tail_summary["p95_ms"], tail_summary["p99_ms"]))

        # Sequential appends on a second tenant.
        serial_durations = []
        t0 = time.perf_counter()
        for i in range(a.serial):
            p0 = time.perf_counter()
            r = _post_json(opener, base + "/op", {
                "op": "mail.append", "tenant": a.tenant2, "epoch": epoch2,
                "client_msg_id": "s-%05d" % i, "room": "perf", "sender": "u00",
                "text": "serial %05d" % i,
            })
            serial_durations.append((time.perf_counter() - p0) * 1000.0)
            if not r.get("ok"):
                say("PERF error: serial append failed: %s" % r)
                return 2
        serial_wall = time.perf_counter() - t0
        serial_summary = summarize_ms(sorted(serial_durations))
        serial_summary["wall_seconds"] = round(serial_wall, 3)
        serial_summary["ops_per_second"] = round(a.serial / serial_wall, 1) if serial_wall > 0 else 0.0
        serial_summary["records"] = a.serial
        say("perf phase=append_serial tenant=%s records=%d wall_s=%.3f ops_per_second=%.1f "
            "p50_ms=%.3f p95_ms=%.3f p99_ms=%.3f" %
            (a.tenant2, a.serial, serial_wall, serial_summary["ops_per_second"],
             serial_summary["p50_ms"], serial_summary["p95_ms"], serial_summary["p99_ms"]))

        report = {
            "schema": "bramble-perf-report/1",
            "generated_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
            "arm": a.arm if not a.bin else "prebuilt",
            "phases": {
                "append_concurrent": append_summary,
                "sync_paged": sync_summary,
                "sync_tail": tail_summary,
                "append_serial": serial_summary,
            },
            "passed": True,
        }
        with open(out_path, "w", encoding="utf-8", newline="\n") as f:
            json.dump(report, f, indent=2)
            f.write("\n")
        with open(log_path, "w", encoding="utf-8", newline="\n") as f:
            f.write("\n".join(lines) + "\n")
        say("PERF done append_ops_s=%.1f sync_ops_s=%.1f serial_ops_s=%.1f out=%s" %
            (append_summary["ops_per_second"], sync_summary["ops_per_second"],
             serial_summary["ops_per_second"],
             os.path.relpath(out_path, ROOT).replace(os.sep, "/")))
        return 0
    finally:
        if proc is not None:
            proc.kill()
            proc.wait()
        shutil.rmtree(workdir, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
