#!/usr/bin/env python3
"""Validate and summarise gateway WebSocket frame logs (JSONL written by -frame-log).

Each line is one direction-tagged frame:
  {"ts": "...", "dir": "c2s|s2c", "conn": "<name>#<n>", "frame": {...}, "dropped": true?}

Usage:
  python scripts/frames.py --dir evidence/frames                # summary of every log
  python scripts/frames.py --file evidence/frames/x/a.frames.jsonl --replay

Exit 0 when every log is well-formed and the replay invariants hold.
"""
import argparse, json, os, sys

ALLOWED_C2S = {"append", "sync", "subscribe"}
ALLOWED_S2C = {"ack", "msg", "sync", "subscribed", "error"}


def read_log(path):
    entries = []
    with open(path, "r", encoding="utf-8") as f:
        for n, line in enumerate(f, 1):
            line = line.strip()
            if not line:
                continue
            try:
                e = json.loads(line)
            except json.JSONDecodeError as exc:
                raise SystemExit("%s:%d: invalid JSON: %s" % (path, n, exc))
            entries.append(e)
    return entries


def validate(path, entries):
    problems = []
    for i, e in enumerate(entries, 1):
        if not isinstance(e, dict):
            problems.append("%s:%d not an object" % (path, i)); continue
        if e.get("dir") not in ("c2s", "s2c"):
            problems.append("%s:%d bad dir %r" % (path, i, e.get("dir")))
        if not e.get("conn"):
            problems.append("%s:%d missing conn" % (path, i))
        fr = e.get("frame")
        if not isinstance(fr, dict) or not isinstance(fr.get("type"), str) or not fr.get("type"):
            problems.append("%s:%d missing frame type" % (path, i))
        elif e.get("dir") == "s2c" and fr.get("type") not in ALLOWED_S2C:
            problems.append("%s:%d unknown server frame type %r" % (path, i, fr.get("type")))
        elif e.get("dir") == "c2s" and fr.get("type") not in ALLOWED_C2S:
            # A client is allowed to send an unknown type; the server must answer
            # it with an error frame, so the transcript stays well-formed.
            pass
    return problems


def replay(entries):
    """Replay the transcript and check the ack / msg invariants that the
    scenario assertions rely on:
      - one id is always acked with exactly one seq;
      - a deduped ack repeats a (seq, id) that was already acked before it;
      - a fresh ack never reuses a (seq, id) pair;
      - messages pushed to one connection are strictly increasing in seq (gaps
        are expected: a connection only receives the rooms it subscribed to)."""
    problems = []
    acked = {}          # (seq, id) -> conn
    by_id = {}          # id -> seq
    last_seq = {}       # conn -> last msg seq
    dropped_conns = set()
    for e in entries:
        fr = e.get("frame") or {}
        if e.get("dropped"):
            dropped_conns.add(e.get("conn"))
        if e.get("dir") == "s2c" and fr.get("type") == "ack":
            pair = (fr.get("seq"), fr.get("id"))
            if fr.get("deduped"):
                if pair not in acked:
                    problems.append("deduped ack for unseen pair %s" % (pair,))
            else:
                if pair in acked:
                    problems.append("fresh ack reuses pair %s" % (pair,))
                acked[pair] = e.get("conn")
            prev = by_id.get(fr.get("id"))
            if prev is not None and prev != fr.get("seq"):
                problems.append("id %s acked with seq %s and %s" % (fr.get("id"), prev, fr.get("seq")))
            by_id[fr.get("id")] = fr.get("seq")
        if e.get("dir") == "s2c" and fr.get("type") == "msg" and not e.get("dropped"):
            conn = e.get("conn")
            seq = fr.get("seq")
            if conn in dropped_conns:
                continue
            if conn in last_seq and seq <= last_seq[conn]:
                problems.append("msg seq on %s not increasing: %s after %s" % (conn, seq, last_seq[conn]))
            last_seq[conn] = seq
    return problems


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--dir", default="")
    ap.add_argument("--file", default="")
    ap.add_argument("--replay", action="store_true")
    ap.add_argument("--json", action="store_true")
    a = ap.parse_args()
    paths = []
    if a.file:
        paths = [a.file]
    elif a.dir:
        for dp, _, fs in os.walk(a.dir):
            for fn in fs:
                if fn.endswith(".jsonl"):
                    paths.append(os.path.join(dp, fn))
    else:
        print("one of --dir or --file is required", file=sys.stderr)
        return 2
    paths.sort()
    total_problems = []
    summary = {}
    for p in paths:
        entries = read_log(p)
        problems = validate(p, entries)
        if a.replay:
            problems += replay(entries)
        counts = {"c2s": 0, "s2c": 0, "dropped": 0}
        types = {}
        conns = set()
        for e in entries:
            counts[e.get("dir", "?")] = counts.get(e.get("dir", "?"), 0) + 1
            if e.get("dropped"):
                counts["dropped"] += 1
            t = (e.get("frame") or {}).get("type", "?")
            types[t] = types.get(t, 0) + 1
            conns.add(e.get("conn"))
        rel = p.replace(os.sep, "/")
        summary[rel] = {"frames": len(entries), "c2s": counts["c2s"], "s2c": counts["s2c"],
                        "dropped": counts["dropped"], "connections": len(conns), "types": types}
        total_problems += problems
    if a.json:
        print(json.dumps({"logs": summary, "problems": total_problems}, indent=2))
    else:
        for rel, s in summary.items():
            print("%s frames=%d c2s=%d s2c=%d dropped=%d conns=%d" % (rel, s["frames"], s["c2s"], s["s2c"], s["dropped"], s["connections"]))
        for pr in total_problems:
            print("PROBLEM " + pr)
        print("frames: %d logs, %d problems" % (len(summary), len(total_problems)))
    return 1 if total_problems else 0


if __name__ == "__main__":
    sys.exit(main())