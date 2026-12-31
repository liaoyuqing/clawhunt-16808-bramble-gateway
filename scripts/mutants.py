#!/usr/bin/env python3
"""Apply four wrong implementations (S1-S4) to the reference tree, grade each one
and write evidence/mutants/S*.{patch,grade.json}. Every mutant must be caught
(the grader must return non-zero and at least one scenario must fail).
"""
import json, os, shutil, subprocess, sys, tempfile, time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
WS = os.path.join(ROOT, 'environment', 'workspace')
REF_PATCH = os.path.join(ROOT, 'solution', 'reference.patch')
OUT = os.path.join(ROOT, 'evidence', 'mutants')

MUTANTS = {
    'S1': {
        'title': 'Tenant sequence comes from an in-process counter that resets on restart',
        'edits': [
            ('internal/store/store.go',
             '\tnextAlloc    int64\n',
             '\tnextAlloc    int64\n\tlocalSeq     int64\n'),
            ('internal/store/store.go',
             '\tnext := t.nextAlloc + 1\n\tt.nextAlloc = next\n\tt.inflight++',
             '\tt.localSeq++\n\tnext := t.localSeq\n\tt.nextAlloc = next\n\tt.inflight++'),
        ],
        'why': 'seq_contiguous and restart_sequence fail: duplicate or broken prefix',
    },
    'S2': {
        'title': 'Sync treats the cursor as inclusive (>=) instead of strictly after',
        'edits': [
            ('internal/store/store.go',
             '\tpage := make([]Record, end-int(afterN))\n\tcopy(page, p[afterN:end])',
             '\tif afterN > 0 {\n\t\tafterN--\n\t}\n\tpage := make([]Record, end-int(afterN))\n\tcopy(page, p[afterN:end])'),
        ],
        'why': 'sync_paging and sync_snapshot_tail fail: the page repeats the cursor record',
    },
    'S3': {
        'title': 'Dedupe is keyed by message text instead of client_msg_id',
        'edits': [
            ('internal/gateway/gateway.go',
             '\t\tkey := "c:" + op.Tenant + ":" + op.ClientMsgID',
             '\t\tkey := "c:" + op.Tenant + ":" + op.Text'),
        ],
        'why': 'dedupe_client_msg fails: a distinct client id with the same text is dropped',
    },
    'S4': {
        'title': 'Cutover flips the epoch and returns without waiting for in-flight writes',
        'edits': [
            ('internal/store/store.go',
             '\tt.barrierEpoch = epoch\n\tfor t.inflight > 0 {\n\t\tt.cond.Wait()\n\t}\n\tmark := t.nextAlloc\n\tt.epoch = epoch\n\tt.cutoverEpoch = epoch',
             '\tt.barrierEpoch = epoch\n\tmark := t.nextAlloc\n\tt.epoch = epoch\n\tt.cutoverEpoch = epoch'),
        ],
        'why': 'cutover_barrier fails: the flip is published before the in-flight writes are flushed, so the acknowledged prefix is incomplete',
    },
}


def sh(cmd, cwd=None, timeout=600):
    p = subprocess.run(cmd, cwd=cwd, capture_output=True, text=True, timeout=timeout)
    return p.returncode, (p.stdout or '') + (p.stderr or '')


def main():
    os.makedirs(OUT, exist_ok=True)
    summary = []
    for mid, m in MUTANTS.items():
        tmp = tempfile.mkdtemp(prefix='bramble-mutant-')
        try:
            tree = os.path.join(tmp, 'tree')
            shutil.copytree(WS, tree)
            rc, out = sh(['git', 'init', '-q'], cwd=tree)
            rc, out = sh(['git', 'apply', '--ignore-whitespace', '--whitespace=nowarn', REF_PATCH], cwd=tree)
            if rc != 0:
                print('reference patch failed for %s: %s' % (mid, out), file=sys.stderr)
                return 2
            sh(['git', 'add', '-A'], cwd=tree)
            sh(['git', '-c', 'user.email=task@example.invalid', '-c', 'user.name=task', 'commit', '-qm', 'reference'], cwd=tree)
            for rel, old, new in m['edits']:
                path = os.path.join(tree, rel)
                with open(path, 'r', encoding='utf-8') as f:
                    text = f.read()
                if old not in text:
                    print('mutant %s: anchor not found in %s' % (mid, rel), file=sys.stderr)
                    return 2
                text = text.replace(old, new, 1)
                with open(path, 'w', encoding='utf-8', newline='\n') as f:
                    f.write(text)
            rc, diff = sh(['git', 'diff'], cwd=tree)
            patch_path = os.path.join(OUT, mid + '.patch')
            with open(patch_path, 'w', encoding='utf-8', newline='\n') as f:
                f.write(diff)
            rc, out = sh([sys.executable, os.path.join(ROOT, 'scripts', 'grade.py'), '--arm', 'current',
                          '--workspace', tree, '--out', os.path.join(OUT, mid + '.json')], cwd=ROOT, timeout=900)
            print('=== %s %s ===' % (mid, m['title']))
            print(out.strip())
            caught = rc != 0
            try:
                rep = json.load(open(os.path.join(OUT, mid + '.json'), encoding='utf-8'))
                failed = [s['id'] for s in rep['scenarios'] if not s['pass']]
            except Exception as e:
                failed = []
                rep = None
            summary.append({'id': mid, 'title': m['title'], 'why': m['why'], 'patch': os.path.relpath(patch_path, ROOT).replace(os.sep, '/'),
                            'grade': os.path.relpath(os.path.join(OUT, mid + '.json'), ROOT).replace(os.sep, '/'),
                            'caught': caught, 'failed_scenarios': failed, 'grade_rc': rc})
            print('MUTANT %s caught=%s failed=%s rc=%d' % (mid, caught, ','.join(failed), rc))
        finally:
            shutil.rmtree(tmp, ignore_errors=True)
    ok = all(s['caught'] and s['failed_scenarios'] for s in summary)
    report = {'generated_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), 'all_caught': ok, 'mutants': summary}
    with open(os.path.join(OUT, 'summary.json'), 'w', encoding='utf-8') as f:
        json.dump(report, f, indent=2)
    print('mutants: %d/%d caught all_caught=%s' % (sum(1 for s in summary if s['caught']), len(summary), ok))
    return 0 if ok else 1


if __name__ == '__main__':
    sys.exit(main())
