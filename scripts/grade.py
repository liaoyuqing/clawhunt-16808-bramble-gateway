#!/usr/bin/env python3
"""Assemble a gateway build, run the hidden grading scenarios and write a report.

Arms:
  starter    grade the unmodified workspace skeleton
  reference  grade the workspace with solution/reference.patch applied
  candidate  grade the workspace with PATCH=<file> applied
  current    grade the workspace as it is on disk (used inside the container)

The report is copied to --out (default evidence/grade/<arm>.json).
Exit code is the grader's: 0 all pass, 1 failures, 2 build/setup error.
"""
import argparse, json, os, shutil, subprocess, sys, tempfile, time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
WORKSPACE = os.path.join(ROOT, "environment", "workspace")
SCENARIOS = os.path.join(ROOT, "environment", "scenarios")
GRADE_CMD = os.path.join(ROOT, "environment", "cmd", "grade")
REF_PATCH = os.path.join(ROOT, "solution", "reference.patch")


def run(cmd, cwd=None, env=None, timeout=600):
    p = subprocess.run(cmd, cwd=cwd, env=env, capture_output=True, text=True, timeout=timeout)
    return p.returncode, (p.stdout or "") + (p.stderr or "")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--arm", default=os.environ.get("ARM", "starter"), choices=["starter", "reference", "candidate", "current"])
    ap.add_argument("--patch", default=os.environ.get("PATCH", ""))
    ap.add_argument("--workspace", default="", help="for arm=current: workspace directory (default: environment/workspace)")
    ap.add_argument("--out", default="")
    ap.add_argument("--only", default="")
    ap.add_argument("--keep", action="store_true", help="keep the assembled build directory")
    a = ap.parse_args()

    go = os.environ.get("GO", "go")
    env = os.environ.copy()
    env.setdefault("GOFLAGS", "-mod=mod")
    env.setdefault("GOTOOLCHAIN", "local")
    started = time.time()
    tmp = tempfile.mkdtemp(prefix="bramble-build-")
    try:
        src = a.workspace if (a.arm == "current" and a.workspace) else WORKSPACE
        build = os.path.join(tmp, "build")
        shutil.copytree(src, build)
        if a.arm == "reference":
            rc, out = run(["git", "-c", "core.autocrlf=false", "apply", "--ignore-whitespace", "--whitespace=nowarn", REF_PATCH], cwd=build, env=env)
            if rc != 0:
                print("apply reference patch failed:\n" + out, file=sys.stderr)
                return 2
        if a.arm == "candidate":
            if not a.patch or not os.path.isfile(a.patch):
                print("ARM=candidate needs PATCH=<file>", file=sys.stderr)
                return 2
            rc, out = run(["git", "-c", "core.autocrlf=false", "apply", "--ignore-whitespace", "--whitespace=nowarn", os.path.abspath(a.patch)], cwd=build, env=env)
            if rc != 0:
                print("apply candidate patch failed:\n" + out, file=sys.stderr)
                return 2
        shutil.copytree(SCENARIOS, os.path.join(build, "scenarios"))
        shutil.copytree(GRADE_CMD, os.path.join(build, "cmd", "grade"))
        ext = ".exe" if os.name == "nt" else ""
        gw_exe = os.path.join(build, "gateway" + ext)
        gr_exe = os.path.join(build, "grade" + ext)
        rc, out = run([go, "build", "-o", gw_exe, "./cmd/gateway"], cwd=build, env=env)
        print("BUILD_GATEWAY rc=%d" % rc)
        if out.strip():
            print(out)
        if rc != 0:
            return 2
        rc, out = run([go, "build", "-o", gr_exe, "./cmd/grade"], cwd=build, env=env)
        print("BUILD_GRADE rc=%d" % rc)
        if out.strip():
            print(out)
        if rc != 0:
            return 2
        out_path = os.path.abspath(a.out) if a.out else os.path.join(ROOT, "evidence", "grade", a.arm + ".json")
        env["BRAMBLE_REPORT"] = out_path
        os.makedirs(os.path.dirname(os.path.abspath(out_path)), exist_ok=True)
        try:
            shown_out = os.path.relpath(out_path, ROOT).replace(os.sep, "/")
        except ValueError:
            shown_out = os.path.basename(out_path)
        cmd = [gr_exe, "-bin", gw_exe, "-out", out_path]
        if a.only:
            cmd += ["-only", a.only]
        rc, out = run(cmd, cwd=build, env=env, timeout=420)
        print(out.rstrip())
        print("GRADE rc=%d arm=%s wall=%.1fs out=%s" % (rc, a.arm, time.time() - started, shown_out))
        if a.keep:
            print("BUILD_DIR=" + build)
        return rc
    finally:
        if not a.keep:
            shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
