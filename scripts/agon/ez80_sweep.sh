#!/bin/bash
# Measure `mz -b ez80` over the example corpus: compile, assemble, and run every
# assert on the eZ80 with poisoned registers (see ez80_asserts.go). EZ80_EMU=fab runs the
# images in fab-agon-emulator instead of pkg/ez80emu in process (the default).
#
#   scripts/agon/ez80_sweep.sh OUTDIR [FILE...]
#
# Default files: examples/agon/*.{nanz,minz} examples/nanz/*.nanz examples/c89/*.c
# examples/c/*.c. Runs at most 3 files in parallel. Writes OUTDIR/results.jsonl
# (one JSON object per source), OUTDIR/keep/ (harness .asm/.bin/.out per image) and
# prints a per-directory summary.
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
out=${1:?usage: ez80_sweep.sh OUTDIR [FILE...]}
shift
mkdir -p "$out/keep" || exit 2
out=$(cd "$out" && pwd)
(cd "$repo/minzc" && go build -o "$out/ez80_asserts" ../scripts/agon/ez80_asserts.go) || exit 2
cd "$repo/minzc" || exit 2
if [ $# -eq 0 ]; then
  set -- ../examples/agon/*.nanz ../examples/agon/*.minz ../examples/nanz/*.nanz ../examples/c89/*.c ../examples/c/*.c
fi
printf '%s\n' "$@" | xargs -P3 -n1 "$out/ez80_asserts" -emu "${EZ80_EMU:-internal}" -run "$here/run.sh" -keep "$out/keep" -timeout 6 \
  > "$out/raw.jsonl" 2> "$out/stderr.txt"
# The compiler prints diagnostics on stdout too; keep only the JSON lines.
grep '^{' "$out/raw.jsonl" > "$out/results.jsonl"
python3 -I - "$out/results.jsonl" <<'EOF'
import collections, json, sys
rows = [json.loads(l) for l in open(sys.argv[1])]
agg = collections.OrderedDict()
for r in rows:
    d = r['file'].split('/')[-2]
    a = agg.setdefault(d, collections.Counter())
    a['files'] += 1
    a['compile_ok'] += r['compile'] == 'ok'
    a['asm_as_emitted_ok'] += r['assemble_as_emitted'] == 'ok'
    a['files_with_asserts'] += r['asserts'] > 0
    a['asm_harness_ok'] += r['assemble_harness'] == 'ok'
    for k in ('asserts', 'pass', 'fail', 'crash', 'not_runnable'):
        a[k] += r[k]
    a['z80_ref_pass'] += sum(c.get('z80') == 'pass' for c in r.get('cases', []))
cols = ['files', 'compile_ok', 'asm_as_emitted_ok', 'files_with_asserts', 'asm_harness_ok',
        'asserts', 'pass', 'fail', 'crash', 'not_runnable', 'z80_ref_pass']
print('dir ' + ' '.join(cols))
tot = collections.Counter()
for d, a in agg.items():
    tot += a
    print(d, ' '.join(str(a[c]) for c in cols))
print('TOTAL', ' '.join(str(tot[c]) for c in cols))
EOF
