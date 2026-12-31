#!/usr/bin/env python3
"""Regenerate solution/reference.patch from environment/workspace + solution/reference/overlay.

Copies the workspace twice (b = workspace with the overlay applied), diffs them with
`git diff --no-index`, normalises the a/ b/ headers to the form `git apply` expects
inside environment/workspace, writes solution/reference.patch and verifies that it
applies cleanly to a fresh copy of the workspace.
"""
import os, re, shutil, subprocess, sys, tempfile

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
WS = os.path.join(ROOT, "environment", "workspace")
OVERLAY = os.path.join(ROOT, "solution", "reference", "overlay")
PATCH = os.path.join(ROOT, "solution", "reference.patch")


def sh(cmd, cwd=None):
    p = subprocess.run(cmd, cwd=cwd, capture_output=True, text=True)
    return p.returncode, p.stdout, p.stderr


def main():
    tmp = tempfile.mkdtemp(prefix="bramble-refpatch-")
    try:
        a = os.path.join(tmp, "a")
        b = os.path.join(tmp, "b")
        shutil.copytree(WS, a)
        shutil.copytree(WS, b)
        for dirpath, _, files in os.walk(OVERLAY):
            for name in files:
                src = os.path.join(dirpath, name)
                rel = os.path.relpath(src, OVERLAY)
                dst = os.path.join(b, rel)
                os.makedirs(os.path.dirname(dst), exist_ok=True)
                shutil.copyfile(src, dst)
        env = os.environ.copy()
        env["GIT_CONFIG_COUNT"] = "1"
        env["GIT_CONFIG_KEY_0"] = "core.quotepath"
        env["GIT_CONFIG_VALUE_0"] = "false"
        p = subprocess.run(["git", "-c", "core.autocrlf=false", "diff", "--no-index", "--binary", "--", "a", "b"],
                           cwd=tmp, capture_output=True, text=True, env=env)
        if p.returncode not in (0, 1):
            print("git diff failed: " + p.stderr, file=sys.stderr)
            return 2
        diff = p.stdout.replace("\r\n", "\n")
        # git emits a/a/<path> b/b/<path> because the temp dirs are named a and b.
        diff = re.sub(r"^diff --git a/(?:a|b)/(.+?) b/b/(.+)$", r"diff --git a/\1 b/\2", diff, flags=re.M)
        diff = re.sub(r"^--- a/a/(.+)$", r"--- a/\1", diff, flags=re.M)
        diff = re.sub(r"^\+\+\+ b/b/(.+)$", r"+++ b/\1", diff, flags=re.M)
        with open(PATCH, "w", encoding="utf-8", newline="\n") as f:
            f.write(diff)
        check = os.path.join(tmp, "check")
        shutil.copytree(WS, check)
        rc, out, err = sh(["git", "-c", "core.autocrlf=false", "apply", "--ignore-whitespace", "--whitespace=nowarn", "--check", PATCH], cwd=check)
        if rc != 0:
            print("patch does not apply: " + err, file=sys.stderr)
            return 1
        files = re.findall(r"^diff --git a/(\S+) b/", diff, flags=re.M)
        print("wrote solution/reference.patch (%d bytes, %d files) and verified git apply --check" % (os.path.getsize(PATCH), len(files)))
        for f in files:
            print("  " + f)
        return 0
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())