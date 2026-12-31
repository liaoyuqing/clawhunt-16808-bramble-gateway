#!/usr/bin/env python3
"""Deterministic scale seed generator for the Bramble gateway task pack.

Zero third-party dependencies. Produces a reproducible tree of tenant, room and
user metadata plus per-tenant history streams for one of three tiers:

  metadata  32 tenants, 40,000 users, 600 rooms; the message stream is declared
            in the manifest but not written to disk
  subset     4 tenants, 100 users, 24 rooms, 3 messages per user (300)
  full      32 tenants, 40,000 users, 600 rooms, 50 messages per user (2,000,000)

The manifest has no wall-clock fields, so two runs with the same --seed write
byte-identical data files and hashes. --check verifies an existing output tree
against its manifest.
"""
import argparse
import hashlib
import json
import os
import shutil
import sys
import tempfile
import time

TIERS = {
    "metadata": {"tenants": 32, "users": 40000, "rooms": 600, "per_user": 50, "write_history": False},
    "subset": {"tenants": 4, "users": 100, "rooms": 24, "per_user": 3, "write_history": True},
    "full": {"tenants": 32, "users": 40000, "rooms": 600, "per_user": 50, "write_history": True},
}
DEFAULT_SEED = 20261231
SCHEMA = "bramble-seed-manifest/1"
WORDS = ("hello", "lunch", "build", "deploy", "patch", "review", "coffee", "standup",
         "bugfix", "release", "plan", "retro", "design", "test", "docs", "ship")
BASE_TS = 1700000000000
_B36 = "0123456789abcdefghijklmnopqrstuvwxyz"


def code36(n, width=4):
    out = ""
    while n:
        n, r = divmod(n, 36)
        out = _B36[r] + out
    return (out or "0").rjust(width, "0")


def user_hash(seed, u):
    h = hashlib.sha256(("%d:%d" % (seed, u)).encode("ascii")).digest()
    return int.from_bytes(h[:8], "big")


def layout(spec):
    n_tenants = spec["tenants"]
    n_users = spec["users"]
    n_rooms = spec["rooms"]
    if n_users % n_tenants or n_rooms < n_tenants:
        raise SystemExit("users must divide evenly across tenants and rooms >= tenants")
    users_per_tenant = n_users // n_tenants
    base_rooms, extra = divmod(n_rooms, n_tenants)
    tenants = []
    room_cursor = 0
    user_cursor = 0
    for ti in range(n_tenants):
        nr = base_rooms + (1 if ti < extra else 0)
        rooms = ["r%03d" % (room_cursor + j) for j in range(nr)]
        room_cursor += nr
        users = ["u" + code36(user_cursor + j) for j in range(users_per_tenant)]
        user_cursor += users_per_tenant
        tenants.append({"index": ti, "id": "s%02d" % (ti + 1), "rooms": rooms, "users": users})
    return tenants


class Stream(object):
    def __init__(self, path, rel):
        self.path = path
        self.rel = rel
        os.makedirs(os.path.dirname(path), exist_ok=True)
        self.f = open(path, "wb")
        self.h = hashlib.sha256()
        self.bytes = 0
        self.records = 0
        self.pending = []

    def emit(self, line):
        self.pending.append(line.encode("utf-8"))
        if len(self.pending) >= 4096:
            self.flush()

    def flush(self):
        if self.pending:
            data = b"".join(self.pending)
            self.pending = []
            self.f.write(data)
            self.h.update(data)
            self.bytes += len(data)

    def close(self):
        self.flush()
        self.f.close()
        return {"path": self.rel, "records": self.records, "bytes": self.bytes, "sha256": self.h.hexdigest()}


def generate(root, tier, seed):
    spec = TIERS[tier]
    tenants = layout(spec)
    per_user = spec["per_user"]
    write_history = spec["write_history"]
    files = []

    st = Stream(os.path.join(root, "tenants.jsonl"), "tenants.jsonl")
    for t in tenants:
        t["history_messages"] = len(t["users"]) * per_user
        rec = {"id": t["id"], "name": "tenant %02d" % (t["index"] + 1), "users": len(t["users"]),
               "rooms": len(t["rooms"]), "history_messages": t["history_messages"]}
        st.emit(json.dumps(rec, separators=(",", ":"), sort_keys=True) + "\n")
        st.records += 1
    files.append(st.close())

    st = Stream(os.path.join(root, "rooms.jsonl"), "rooms.jsonl")
    room_rows = []
    for t in tenants:
        for r in t["rooms"]:
            room_rows.append({"id": r, "tenant": t["id"], "name": "room %s" % r[1:]})
            st.emit(json.dumps(room_rows[-1], separators=(",", ":"), sort_keys=True) + "\n")
            st.records += 1
    files.append(st.close())

    st = Stream(os.path.join(root, "users.jsonl"), "users.jsonl")
    assigned = {}
    u = 0
    for t in tenants:
        for uid in t["users"]:
            h = user_hash(seed, u)
            room = t["rooms"][h % len(t["rooms"])]
            assigned[uid] = room
            rec = {"id": uid, "tenant": t["id"], "room": room, "display": "user " + code36(u)}
            st.emit(json.dumps(rec, separators=(",", ":"), sort_keys=True) + "\n")
            st.records += 1
            u += 1
    files.append(st.close())

    generated_messages = 0
    for t in tenants:
        if not write_history:
            t["history_file"] = ""
            continue
        rel = "tenants/%s/history.jsonl" % t["id"]
        t["history_file"] = rel
        hs = Stream(os.path.join(root, rel), rel)
        seq = 0
        for uid in t["users"]:
            uh = user_hash(seed, int(uid[1:], 36))
            room = assigned[uid]
            for k in range(per_user):
                seq += 1
                text = "%s %s %s" % (WORDS[(uh + seq) % len(WORDS)],
                                     WORDS[((uh >> 8) + seq // 7) % len(WORDS)],
                                     WORDS[((uh >> 16) + k * 5 + seq // 11) % len(WORDS)])
                ts = BASE_TS + t["index"] * 10000000 + seq * 137
                line = ('{"k":"msg","seq":%d,"id":"seed:%s:%s:%02d","room":"%s","sender":"%s",' +
                        '"text":"%s","ts":%d}\n') % (seq, t["id"], uid, k, room, uid, text, ts)
                hs.emit(line)
                hs.records += 1
        files.append(hs.close())
        generated_messages += seq

    manifest = {
        "schema": SCHEMA,
        "tier": tier,
        "seed": seed,
        "spec": {
            "tenants": spec["tenants"],
            "users": spec["users"],
            "rooms": spec["rooms"],
            "messages_per_user": per_user,
            "declared_messages": spec["users"] * per_user,
            "generated_messages": generated_messages,
            "history_written": write_history,
        },
        "tenants": tenants,
        "files": sorted(files, key=lambda f: f["path"]),
    }
    mpath = os.path.join(root, "manifest.json")
    raw = (json.dumps(manifest, indent=2, sort_keys=True) + "\n").encode("utf-8")
    with open(mpath, "wb") as f:
        f.write(raw)
    manifest_sha = hashlib.sha256(raw).hexdigest()
    return manifest, manifest_sha


def check_tree(root):
    mpath = os.path.join(root, "manifest.json")
    with open(mpath, "rb") as f:
        raw = f.read()
    manifest = json.loads(raw.decode("utf-8"))
    bad = []
    for entry in manifest["files"]:
        path = os.path.join(root, entry["path"])
        if not os.path.isfile(path):
            bad.append((entry["path"], "missing"))
            continue
        h = hashlib.sha256()
        size = 0
        records = 0
        with open(path, "rb") as f:
            while True:
                chunk = f.read(1 << 20)
                if not chunk:
                    break
                h.update(chunk)
                size += len(chunk)
                records += chunk.count(b"\n")
        if h.hexdigest() != entry["sha256"] or size != entry["bytes"] or records != entry["records"]:
            bad.append((entry["path"], "hash/bytes/records mismatch"))
    return manifest, hashlib.sha256(raw).hexdigest(), bad


def main():
    ap = argparse.ArgumentParser(description="deterministic Bramble scale seed generator")
    ap.add_argument("--tier", choices=sorted(TIERS), default="subset")
    ap.add_argument("--seed", type=int, default=DEFAULT_SEED)
    ap.add_argument("--out", default="", help="output directory (default: private temp directory, removed afterwards)")
    ap.add_argument("--keep", action="store_true", help="keep the default temporary output directory")
    ap.add_argument("--check", default="", help="verify an existing output directory against its manifest")
    ap.add_argument("--evidence", default="", help="write a JSON summary (relative paths only)")
    ap.add_argument("--log", default="", help="also write the console lines to this file")
    a = ap.parse_args()
    lines = []

    def say(msg):
        print(msg)
        lines.append(msg)

    started = time.time()
    if a.check:
        manifest, msha, bad = check_tree(a.check)
        say("seed check tier=%s files=%d manifest_sha256=%s ok=%s" %
            (manifest["tier"], len(manifest["files"]), msha, "true" if not bad else "false"))
        for p, why in bad:
            say("seed check mismatch file=%s reason=%s" % (p, why))
        if a.log:
            os.makedirs(os.path.dirname(os.path.abspath(a.log)), exist_ok=True)
            with open(a.log, "w", encoding="utf-8", newline="\n") as f:
                f.write("\n".join(lines) + "\n")
        return 0 if not bad else 1

    temp = not a.out
    root = tempfile.mkdtemp(prefix="bramble-seed-") if temp else a.out
    os.makedirs(root, exist_ok=True)
    try:
        manifest, msha = generate(root, a.tier, a.seed)
        wall = time.time() - started
        _, checked_sha, bad = check_tree(root)
        spec = manifest["spec"]
        say("seed tier=%s seed=%d tenants=%d users=%d rooms=%d messages_per_user=%d "
            "declared_messages=%d generated_messages=%d" %
            (a.tier, a.seed, spec["tenants"], spec["users"], spec["rooms"],
             spec["messages_per_user"], spec["declared_messages"], spec["generated_messages"]))
        for entry in manifest["files"]:
            say("seed file %s records=%d bytes=%d sha256=%s" %
                (entry["path"], entry["records"], entry["bytes"], entry["sha256"]))
        say("seed manifest sha256=%s verified=%s wall_seconds=%.3f" %
            (msha, "true" if not bad else "false", wall))
        if a.evidence:
            tenants_meta = [
                {"id": t["id"], "users": t["users"], "rooms": t["rooms"],
                 "history_messages": t["history_messages"], "history_file": t["history_file"]}
                for t in manifest["tenants"]
            ]
            ev = {
                "schema": "bramble-seed-evidence/1",
                "generated_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                "tier": a.tier,
                "seed": a.seed,
                "wall_seconds": round(wall, 3),
                "verified": not bad,
                "manifest_sha256": msha,
                "manifest": {
                    "schema": manifest["schema"],
                    "tier": manifest["tier"],
                    "seed": manifest["seed"],
                    "spec": manifest["spec"],
                    "tenants": tenants_meta,
                    "files": manifest["files"],
                },
            }
            os.makedirs(os.path.dirname(os.path.abspath(a.evidence)), exist_ok=True)
            with open(a.evidence, "w", encoding="utf-8", newline="\n") as f:
                json.dump(ev, f, indent=2, sort_keys=True)
                f.write("\n")
        if a.log:
            os.makedirs(os.path.dirname(os.path.abspath(a.log)), exist_ok=True)
            with open(a.log, "w", encoding="utf-8", newline="\n") as f:
                f.write("\n".join(lines) + "\n")
        return 0 if not bad else 1
    finally:
        if temp and not a.keep:
            shutil.rmtree(root, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())