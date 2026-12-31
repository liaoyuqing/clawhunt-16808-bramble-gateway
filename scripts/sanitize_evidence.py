import os, sys
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
EVID = os.path.join(ROOT, "evidence")
def read_text(path):
    b = open(path, "rb").read()
    if b[:2] in (b"\xff\xfe", b"\xfe\xff"):
        return b.decode("utf-16", "replace")
    if b[:3] == b"\xef\xbb\xbf":
        return b[3:].decode("utf-8", "replace")
    return b.decode("utf-8", "replace")
def scrub(text):
    text = text.replace("\r\n", "\n").replace("\r", "\n")
    out = []
    for line in text.split("\n"):
        for sep in ("\\evidence\\", "/evidence/", "\\evidence/", "/evidence\\"):
            idx = line.find(sep)
            if idx >= 0:
                line = "evidence/" + line[idx+len(sep):].replace("\\", "/")
                break
        if len(line) > 1 and line[1] == ":" and line[0].isalpha():
            parts = line.split(" ")
            parts = ["<host-path>" if (len(p) > 1 and p[1] == ":" and p[0].isalpha()) else p for p in parts]
            line = " ".join(parts)
        out.append(line)
    return "\n".join(out)
def main():
    n = 0
    for dirpath, dirnames, files in os.walk(EVID):
        for f in files:
            if not (f.endswith(".log") or f.endswith(".jsonl") or f.endswith(".json")):
                continue
            if f.endswith("timeline.jsonl"):
                continue
            path = os.path.join(dirpath, f)
            raw = read_text(path)
            new = scrub(raw)
            if new != raw or open(path, "rb").read()[:3] == b"\xef\xbb\xbf":
                open(path, "w", encoding="utf-8", newline="\n").write(new.rstrip("\n") + "\n")
                n += 1
    print("sanitised %d evidence files" % n)
    return 0
if __name__ == "__main__":
    sys.exit(main())