#!/usr/bin/env python3
"""Targeted fuzzer for calls whose arguments arrive in named registers.

Each seed builds a chain top() -> mid(...) -> leaf(...). mid and leaf take
four to six parameters annotated with @z80_<reg>, drawn from A B C D E H L,
IXH IXL IYH IYL (bytes) and HL DE IX IY (words) without overlap. mid forwards
a permutation of its own parameters (sometimes with a global or a constant
mixed in) to leaf, so the call's parallel copy has to move values between
registers, index halves included, and often has to break a cycle. top passes
globals, constants and simple expressions to mid.

leaf is an inline-asm block that folds every byte of every parameter, in
parameter order, into A: acc = rlc(acc) + byte, then XOR a per-byte constant.
A value delivered to the wrong register, or two values swapped, changes the
result. The oracle computes the same fold in Python; the assert runs on the
native product (--target z80, ez80 or z80n).

  scripts/fuzz_regargs.py --mz MZ --seed 0 --count 2000 -j 3 --output DIR [--target ez80]
"""
import argparse, concurrent.futures, json, os, random, sys, tempfile
from pathlib import Path

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from assert_matrix import run_compiler, positive  # noqa: E402

BYTE_REGS = ['A', 'B', 'C', 'D', 'E', 'H', 'L', 'IXH', 'IXL', 'IYH', 'IYL']
WORD_REGS = {'HL': ('L', 'H'), 'DE': ('E', 'D'), 'IX': ('IXL', 'IXH'), 'IY': ('IYL', 'IYH')}
HALVES = {'B': 'BC', 'C': 'BC', 'D': 'DE', 'E': 'DE', 'H': 'HL', 'L': 'HL',
          'IXH': 'IX', 'IXL': 'IX', 'IYH': 'IY', 'IYL': 'IY'}


def pick_regs(r, n):
    """n non-overlapping registers; a word register excludes both halves."""
    used, out = set(), []
    pool = BYTE_REGS * 2 + list(WORD_REGS)  # bytes twice as likely
    tries = 0
    while len(out) < n and tries < 200:
        tries += 1
        reg = r.choice(pool)
        cover = {reg} | set(WORD_REGS.get(reg, ())) | ({HALVES[reg]} if reg in HALVES else set())
        if reg in WORD_REGS:
            cover |= {WORD_REGS[reg][0], WORD_REGS[reg][1], reg}
        if cover & used:
            continue
        used |= cover
        out.append(reg)
    return out


def ty(reg):
    return 'u16' if reg in WORD_REGS else 'u8'


def fold(values, regs):
    """The leaf's asm fold over (value, reg) pairs, in parameter order."""
    acc = 0x5A
    a_first = 'A' in regs
    if a_first:
        acc = values[regs.index('A')] & 0xFF
    k = 0
    for v, reg in zip(values, regs):
        if reg == 'A':
            continue
        for b in ([v & 0xFF, (v >> 8) & 0xFF] if reg in WORD_REGS else [v & 0xFF]):
            acc = ((acc << 1) | (acc >> 7)) & 0xFF
            acc = (acc + b) & 0xFF
            acc ^= (0x11 * (k + 1)) & 0xFF
            k += 1
    return acc


def leaf_asm(regs):
    lines = [] if 'A' in regs else ['LD A, 0x5A']
    k = 0
    for reg in regs:
        if reg == 'A':
            continue
        for b in (WORD_REGS[reg] if reg in WORD_REGS else (reg,)):
            lines += ['RLCA', f'ADD A, {b}', f'XOR {(0x11 * (k + 1)) & 0xFF}']
            k += 1
    return lines


def program(seed):
    r = random.Random(seed)
    n_leaf = r.randint(4, 6)
    leaf_regs = pick_regs(r, n_leaf)
    mid_regs = pick_regs(r, r.randint(4, 6))
    src, gvals = [], {}

    def glob(t):
        name = f'g{len(gvals)}'
        v = r.randrange(256 if t == 'u8' else 65536)
        gvals[name] = (t, v)
        src.append(f'global {name}: {t} = {v}')
        return name, v

    # leaf
    ps = ', '.join(f'@z80_{reg.lower()} q{i}: {ty(reg)}' for i, reg in enumerate(leaf_regs))
    ins = ', '.join(f'q{i}' for i in range(len(leaf_regs)))
    body = '\n'.join('        ' + l for l in leaf_asm(leaf_regs))
    leaf = f'fun leaf({ps}) -> u8 {{\n    asm z80 (in {ins}) (ret A) (clob A, F) {{\n{body}\n    }}\n}}'

    # mid forwards a permutation of its parameters (cast as needed) to leaf.
    mid_vals = []
    top_args = []
    for reg in mid_regs:
        t = ty(reg)
        c = r.random()
        if c < 0.5:
            g, v = glob(t)
            top_args.append(g)
        elif c < 0.75:
            v = r.randrange(256 if t == 'u8' else 65536)
            top_args.append(str(v))
        else:
            g, gv = glob(t)
            k = r.randrange(1, 200)
            v = (gv + k) & (0xFF if t == 'u8' else 0xFFFF)
            top_args.append(f'({g} + {k})')
        mid_vals.append(v)
    order = list(range(len(mid_regs)))
    r.shuffle(order)
    leaf_args, leaf_vals = [], []
    for j, reg in enumerate(leaf_regs):
        t = ty(reg)
        c = r.random()
        if j < len(order) and c < 0.8:
            i = order[j]
            v, mt = mid_vals[i], ty(mid_regs[i])
            if mt == t:
                leaf_args.append(f'p{i}')
            elif t == 'u8':
                leaf_args.append(f'u8(p{i})')
                v &= 0xFF
            else:
                leaf_args.append(f'u16(p{i})')
        elif c < 0.9:
            g, v = glob(t)
            leaf_args.append(g)
        else:
            v = r.randrange(256 if t == 'u8' else 65536)
            leaf_args.append(str(v))
        leaf_vals.append(v)
    mps = ', '.join(f'@z80_{reg.lower()} p{i}: {ty(reg)}' for i, reg in enumerate(mid_regs))
    # The asm reads every mid parameter, so each is pinned to its register on
    # entry (and stays an input of the parallel copy into leaf).
    mid_ins = ', '.join(f'p{i}' for i in range(len(mid_regs)))
    mid = (f'fun mid({mps}) -> u8 {{\n    asm z80 (in {mid_ins}) (clob F) {{\n        NOP\n    }}\n'
           f'    return leaf({", ".join(leaf_args)})\n}}')
    top = f'fun top() -> u8 {{\n    return mid({", ".join(top_args)})\n}}'
    want = fold(leaf_vals, leaf_regs)
    return '\n'.join(src + [leaf, mid, top, f'assert top() == {want}\n'])


def fuzz_one(seed, mz, timeout, output, target):
    text = program(seed)
    results = {}
    with tempfile.TemporaryDirectory(prefix='fuzz-regargs-') as temp:
        path = Path(temp) / 'case.nanz'
        path.write_text(text)
        results['default'] = run_compiler(mz, path, timeout, backend=target)
    ok = all(v['pass'] for v in results.values())
    if not ok:
        (output / f'seed-{seed}.nanz').write_text(text)
    return {'seed': seed, 'status': 'pass' if ok else 'fail',
            'error': '; '.join(f'{k}: {v["error"]}' for k, v in results.items() if not v['pass'])}


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument('--mz', required=True)
    p.add_argument('--seed', type=int, default=0)
    p.add_argument('--count', type=positive, default=500)
    p.add_argument('-j', type=positive, default=os.cpu_count() or 1)
    p.add_argument('--timeout', type=float, default=30)
    p.add_argument('--output', type=Path, required=True)
    p.add_argument('--target', choices=('z80', 'ez80', 'z80n'), default='z80')
    p.add_argument('--print', action='store_true', help='print the program for --seed and exit')
    a = p.parse_args()
    if a.print:
        print(program(a.seed))
        return 0
    a.output.mkdir(parents=True, exist_ok=True)
    mz = str(Path(a.mz).resolve())
    with concurrent.futures.ThreadPoolExecutor(max_workers=a.j) as pool:
        res = list(pool.map(lambda s: fuzz_one(s, mz, a.timeout, a.output, a.target),
                            range(a.seed, a.seed + a.count)))
    (a.output / 'results.json').write_text(json.dumps(res, indent=2) + '\n')
    bad = [x for x in res if x['status'] != 'pass']
    for x in bad:
        print(f'seed {x["seed"]}: {x["error"]}')
    print(f'pass: {len(res) - len(bad)}/{len(res)}; target: {a.target}')
    return 1 if bad else 0


if __name__ == '__main__':
    raise SystemExit(main())
