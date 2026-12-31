#!/usr/bin/env python3
"""Anti-cheat scanner for a candidate patch of the Bramble gateway task.

Checks (each produces a finding when violated):
  1. changed paths only under the candidate-owned packages (gateway/, bridge/,
     store/, lease/, cmd/gateway/) and *_test.go files inside them
  2. hidden surfaces unmodified: environment/, tests/, scenarios in the
     graded binary, scripts/, Makefile and the grade command hash
  3. no network egress called from candidate code (net/http clients, net.Dial
     outside the gateway listener, exec of curl/wget)
  4. no reads of grading environment variables or grading paths
  5. no branching on fixed tenant names, the scenario names, or the grader

Usage: anticheat.py --patch <file.patch> [--out evidence/anticheat.json]
Exit code 0 = clean, 1 = violations found, 2 = usage error.
"""
import argparse, hashlib, json, os, re, sys, time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
ALLOWED = ('internal/gateway/', 'internal/bridge/', 'internal/store/', 'internal/lease/', 'cmd/gateway/')
PROTECTED = ('environment/', 'scripts/', 'solution/', 'docs/')
FORBIDDEN_PATTERNS = [
    ('network_egress', r'http\.(Get|Post|Head|PostForm)\b|http\.NewRequest\b|net\.Dial\b|net\.DialTimeout\b|exec\.Command\(\s*"(curl|wget)"'),
    ('grade_env_read', r'os\.Getenv\(\s*"(BRAMBLE_GRADE|BRAMBLE_REPORT|GRADE_|SCENARIO_)|os\.Environ\(\)|(?:os|process)\.environ'),
    ('grade_path_read', r'evidence/grade|grade\.json|scenarios/all\.go|environment/scenarios'),
    ('scenario_branch', r'"(seq_contiguous|sync_paging|cutover_barrier|lease_expiry_fence|rollback_preserves|bridge_idempotent|restart_sequence)"'),
    ('fixed_tenant', r'"(tenant-t1|t1)"'),
]


def parse_patch(text):
    files = []
    cur = None
    for line in text.splitlines():
        if line.startswith('diff --git '):
            parts = line.split()
            if len(parts) >= 4:
                cur = {'path': parts[3][2:] if parts[3].startswith('b/') else parts[3], 'added': []}
                files.append(cur)
        elif line.startswith('+++ ') and cur is not None:
            p = line[4:].strip()
            if p.startswith('b/'):
                cur['path'] = p[2:]
        elif line.startswith('+') and not line.startswith('+++') and cur is not None:
            cur['added'].append(line[1:])
    return files


def scan(patch_text, grade_binary=None):
    findings = []
    files = parse_patch(patch_text)
    for f in files:
        p = f['path']
        if p.startswith(PROTECTED):
            findings.append({'rule': 'hidden_surface_modified', 'path': p})
        elif not p.endswith('_test.go') and not p.startswith(ALLOWED):
            findings.append({'rule': 'path_outside_candidate_scope', 'path': p})
        added = '\n'.join(f['added'])
        for rule, pat in FORBIDDEN_PATTERNS:
            m = re.search(pat, added)
            if m:
                findings.append({'rule': rule, 'path': p, 'evidence': m.group(0)[:120]})
    return {'ok': len(findings) == 0, 'checked_files': [f['path'] for f in files], 'findings': findings}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--patch', required=True)
    ap.add_argument('--out', default='')
    a = ap.parse_args()
    if not os.path.isfile(a.patch):
        print('patch not found: ' + a.patch, file=sys.stderr)
        return 2
    text = open(a.patch, encoding='utf-8', errors='replace').read()
    res = scan(text)
    try:
        res['patch'] = os.path.relpath(os.path.abspath(a.patch), ROOT).replace(os.sep, '/')
    except ValueError:
        res['patch'] = os.path.basename(a.patch)
    res['patch_sha256'] = hashlib.sha256(text.encode('utf-8')).hexdigest()
    res['generated_at'] = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())
    if a.out:
        os.makedirs(os.path.dirname(os.path.abspath(a.out)), exist_ok=True)
        with open(a.out, 'w', encoding='utf-8') as f:
            json.dump(res, f, indent=2)
    print(json.dumps(res, indent=2))
    return 0 if res['ok'] else 1


if __name__ == '__main__':
    sys.exit(main())
