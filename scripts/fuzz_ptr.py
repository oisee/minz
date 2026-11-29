#!/usr/bin/env python3
"""Pointer-aware differential fuzzer for -b ez80 (ADR 0054).

Each seed generates one program over 24-bit data: regions placed above 64 KB
and straddling a bank boundary ($04FF80.., $07FFF0..), and a 64 KB region at
$060000 for 16-bit offsets >= 0x8000. The program uses pointer + literal /
u8 / u16 / i16 (negative) / u16 global (F04 shape) / offset built from bytes
(F05 shape), pointer - int, pointer difference, all six pointer relations,
p[i] with u8/u16 indices, *p++ walks, two-pointer copy loops, pointers in
locals across calls and loops, in globals, struct fields and pointer arrays,
passed to and returned from helpers (a small helper that is inlined and a
looped helper called from two sites that is not), with constant and runtime
operands. The same random program is emitted three ways:

  - target C (pointers are (u8 *)0x04FF80 ...), and target Nanz (ptr(...));
  - host C, the oracle: the same statements over a host byte array that
    models $040000-$09FFFF, with 16-bit integer arithmetic made explicit,
    compiled with cc -fsanitize=address,undefined.

The oracle's result becomes `assert f() == V`; the target files are compiled
with mz -b ez80 --asserts-force ez80 (registers poisoned, pkg/ez80emu,
Agon memory map), default and --Osize. All statements stay in bounds by
construction: the generator tracks every pointer's region and offset.

  scripts/fuzz_ptr.py --mz MZ --seed 0 --count 2000 -j 4 --output DIR
"""
import argparse, concurrent.futures, json, os, random, re, subprocess, sys, tempfile
from pathlib import Path

REGIONS = [(0x04FF80, 256), (0x07FFF0, 64), (0x05FFC0, 128)]  # straddle $050000, $080000, $060000
BIG = (0x060100, 0x10000 - 0x200)  # 16-bit offsets >= 0x8000 stay inside
NP = 4  # pointer locals p0..p3


class Prog:
    def __init__(s, seed):
        s.r = random.Random(seed)
        s.c, s.n, s.h = [], [], []   # target C, target Nanz, host C statement lines
        s.ptr = [None] * NP          # (region, offset) or None
        s.g16 = [s.r.randrange(1, 40) for _ in range(3)]
        s.g8 = [s.r.randrange(1, 30) for _ in range(3)]
        s.tmp = 0

    def emit(s, c, n, h=None):
        s.c.append(c); s.n.append(n); s.h.append(h if h is not None else c)

    def base(s, reg):
        a = REGIONS[reg][0] if reg < len(REGIONS) else BIG[0]
        return f"((u8 *)0x{a:06X})", f"ptr(0x{a:06X})", f"(M + 0x{a - 0x040000:X})"

    def size(s, reg):
        return REGIONS[reg][1] if reg < len(REGIONS) else BIG[1]

    def fresh(s):
        s.tmp += 1
        return f"t{s.tmp}"

    # Offset expressions: (C, Nanz, host) source that evaluates to delta.
    def offset(s, delta):
        r = s.r
        k = r.random()
        if delta < 0:
            v = s.fresh()
            s.emit(f"short {v} = {delta};", f"let {v}: i16 = {delta}", f"int16_t {v} = (int16_t){delta};")
            return v, v, v, 'i16'
        if k < 0.25:
            return str(delta), str(delta), str(delta), 'lit'
        if k < 0.45 and delta < 256:
            v = s.fresh()
            s.emit(f"unsigned char {v} = {delta};", f"let {v}: u8 = {delta}", f"uint8_t {v} = {delta};")
            return v, v, v, 'u8'
        if k < 0.65:
            v = s.fresh()
            s.emit(f"unsigned short {v} = {delta};", f"let {v}: u16 = {delta}", f"uint16_t {v} = {delta};")
            return v, v, v, 'u16'
        if k < 0.8:
            # F04 shape: offset loaded from a u16 global (g16[i] holds a known value)
            i = r.randrange(3)
            g = s.g16[i]
            v = s.fresh()
            x = (delta - g) & 0xFFFF  # g16_i + x wraps to delta
            s.emit(f"unsigned short {v} = (unsigned short)(g16_{i} + {x}u);",
                   f"let {v}: u16 = g16_{i} + {x}",
                   f"uint16_t {v} = (uint16_t)(g16_{i} + {x}u);")
            return v, v, v, 'u16'
        # F05 shape: offset built from two bytes through int
        v = s.fresh()
        lo, hi = delta & 255, delta >> 8
        s.emit(f"{{ unsigned char bb[2]; bb[0] = {lo}; bb[1] = {hi}; {v} = bb[0] | (bb[1] << 8); }}",
               f"{v} = u16({lo}) | (u16({hi}) << 8)",
               f"{{ uint8_t bb[2]; bb[0] = {lo}; bb[1] = {hi}; {v} = (uint16_t)(bb[0] | (bb[1] << 8)); }}")
        s.decl_u16.append(v)
        return v, v, v, 'u16'

    def pick(s, live=True):
        idx = [i for i in range(NP) if (s.ptr[i] is not None) == live]
        return s.r.choice(idx) if idx else None

    def set_ptr(s, i, reg, off):
        d = off
        cb, nb, hb = s.base(reg)
        oc, on, oh, kind = s.offset(d) if d else ("0", "0", "0", "lit")
        if d == 0:
            s.emit(f"p{i} = {cb};", f"p{i} = {nb}", f"p{i} = {hb};")
        else:
            s.emit(f"p{i} = {cb} + {oc};", f"p{i} = {nb} + {on}", f"p{i} = {hb} + {oh};")
        s.ptr[i] = (reg, off)

    def stmt(s, depth):
        r = s.r
        live = [i for i in range(NP) if s.ptr[i] is not None]
        k = r.random()
        if not live or k < 0.10:
            i = r.randrange(NP); reg = r.randrange(len(REGIONS)); s.set_ptr(i, reg, r.randrange(s.size(reg)))
            return
        i = r.choice(live); reg, off = s.ptr[i]; sz = s.size(reg)
        if k < 0.22:   # p_j = p_i + d / - d
            j = r.randrange(NP)
            d = r.randrange(-off, sz - off)
            if r.random() < 0.3 and d > 0:
                oc, on, oh, kind = s.offset(d)
                s.emit(f"p{j} = p{i} + {oc};", f"p{j} = p{i} + {on}", f"p{j} = p{i} + {oh};")
            elif d >= 0 and r.random() < 0.5:
                # pointer - int with a non-negative operand going down
                d2 = r.randrange(0, off + 1)
                oc, on, oh, kind = s.offset(d2)
                s.emit(f"p{j} = p{i} - {oc};", f"p{j} = p{i} - {on}", f"p{j} = p{i} - {oh};")
                d = -d2
            else:
                oc, on, oh, kind = s.offset(d)
                s.emit(f"p{j} = p{i} + {oc};", f"p{j} = p{i} + {on}", f"p{j} = p{i} + {oh};")
            s.ptr[j] = (reg, off + d)
        elif k < 0.32:  # store
            v = r.randrange(256)
            s.emit(f"*p{i} = {v};", f"p{i}^ = {v}", f"*p{i} = {v};")
        elif k < 0.42:  # load / index
            if off < sz - 1 and r.random() < 0.6:
                n = r.randrange(0, sz - off)
                if r.random() < 0.5:
                    s.emit(f"ix8 = {n}; acc = (unsigned short)(acc + p{i}[ix8]);", f"ix8 = {n}\n    acc = acc + u16(p{i}[ix8])",
                           f"ix8 = {n}; acc = (uint16_t)(acc + p{i}[ix8]);")
                else:
                    s.emit(f"ix16 = {n}; acc = (unsigned short)(acc + p{i}[ix16]);", f"ix16 = {n}\n    acc = acc + u16(p{i}[ix16])",
                           f"ix16 = {n}; acc = (uint16_t)(acc + p{i}[ix16]);")
            else:
                s.emit(f"acc = (unsigned short)(acc * 3 + *p{i});", f"acc = acc * 3 + u16(p{i}^)", f"acc = (uint16_t)(acc * 3 + *p{i});")
        elif k < 0.50 and off < sz - 1:  # *p++ walk
            n = r.randrange(1, min(12, sz - off))
            s.emit(f"for (k = 0; k < {n}; k++) acc = (unsigned short)(acc + *p{i}++);",
                   f"k = 0\n    while k < {n} {{\n        acc = acc + u16(p{i}^)\n        p{i} = p{i} + 1\n        k = k + 1\n    }}",
                   f"for (k = 0; k < {n}; k++) acc = (uint16_t)(acc + *p{i}++);")
            s.ptr[i] = (reg, off + n)
        elif k < 0.58:  # difference and compare with a pointer in the same region
            same = [j for j in live if s.ptr[j][0] == reg]
            j = r.choice(same)
            s.emit(f"acc = (unsigned short)(acc + (unsigned short)(p{i} - p{j}));", f"acc = acc + u16(p{i} - p{j})",
                   f"acc = (uint16_t)(acc + (uint16_t)(p{i} - p{j}));")
            rel = r.choice(['<', '<=', '>', '>=', '==', '!='])
            kk = r.randrange(1, 100)
            s.emit(f"if (p{i} {rel} p{j}) acc = (unsigned short)(acc + {kk});",
                   f"if p{i} {rel} p{j} {{ acc = acc + {kk} }}", f"if (p{i} {rel} p{j}) acc = (uint16_t)(acc + {kk});")
        elif k < 0.64:  # compare across regions (bank boundary)
            j = r.choice(live)
            rel = r.choice(['<', '<=', '>', '>=', '==', '!='])
            s.emit(f"if (p{i} {rel} p{j}) acc = (unsigned short)(acc ^ 0x55);",
                   f"if p{i} {rel} p{j} {{ acc = acc xor 0x55 }}", f"if (p{i} {rel} p{j}) acc = (uint16_t)(acc ^ 0x55);")
        elif k < 0.70:  # global / struct field / pointer array round trip
            j = r.randrange(NP)
            how = r.randrange(3)
            if how == 0:
                s.emit(f"gp = p{i}; p{j} = gp;", f"gp = p{i}\n    p{j} = gp", f"gp = p{i}; p{j} = gp;")
            elif how == 1:
                s.emit(f"st.p = p{i}; st.a = 0x1111; st.b = 0x2222; p{j} = st.p;",
                       f"st.p = p{i}\n    st.a = 4369\n    st.b = 8738\n    p{j} = st.p",
                       f"st.p = p{i}; st.a = 0x1111; st.b = 0x2222; p{j} = st.p;")
            else:
                q = r.randrange(3)
                s.emit(f"pa[{q}] = p{i}; p{j} = pa[{q}];", f"pa[{q}] = p{i}\n    p{j} = pa[{q}]", f"pa[{q}] = p{i}; p{j} = pa[{q}];")
            s.ptr[j] = (reg, off)
        elif k < 0.80:  # helpers: inlined small one and a looped one
            j = r.randrange(NP)
            d = r.randrange(-off, sz - off)
            if r.random() < 0.5:
                s.emit(f"p{j} = adv(p{i}, {d});", f"p{j} = adv(p{i}, {d})", f"p{j} = adv(p{i}, {d});")
                s.ptr[j] = (reg, off + d)
            else:
                n = r.randrange(0, sz - off)
                s.emit(f"p{j} = walk(p{i}, {n});", f"p{j} = walk(p{i}, {n})", f"p{j} = walk(p{i}, {n});")
                s.ptr[j] = (reg, off + n)
        elif k < 0.88 and depth < 2:  # loop with a call, pointers live across it
            n = r.randrange(1, 4)
            s.emit(f"for (k2 = 0; k2 < {n}; k2++) {{ acc = (unsigned short)(acc + sum3(p{i})); acc = (unsigned short)(acc + *p{i}); }}",
                   f"k2 = 0\n    while k2 < {n} {{\n        acc = acc + sum3(p{i})\n        acc = acc + u16(p{i}^)\n        k2 = k2 + 1\n    }}",
                   f"for (k2 = 0; k2 < {n}; k2++) {{ acc = (uint16_t)(acc + sum3(p{i})); acc = (uint16_t)(acc + *p{i}); }}")
        elif k < 0.94:  # two pointers in one loop (copy)
            j = r.choice(live); rj, oj = s.ptr[j]
            n = r.randrange(1, max(2, min(10, sz - off, s.size(rj) - oj)))
            if off + n <= sz and oj + n <= s.size(rj):
                s.emit(f"for (k = 0; k < {n}; k++) p{j}[k] = (unsigned char)(p{i}[k] + 1);",
                       f"k = 0\n    while k < {n} {{\n        p{j}[k] = p{i}[k] + 1\n        k = k + 1\n    }}",
                       f"for (k = 0; k < {n}; k++) p{j}[k] = (uint8_t)(p{i}[k] + 1);")
        else:  # 16-bit offset >= 0x8000 in the big region (F05 shape)
            big = (len(REGIONS), 0)
            d = r.randrange(0x8000, BIG[1] - 4)
            v = r.randrange(256)
            s.emit(f"p{i} = (u8 *)0x{BIG[0]:06X};", f"p{i} = ptr(0x{BIG[0]:06X})", f"p{i} = (M + 0x{BIG[0] - 0x040000:X});")
            oc, on, oh, kind = s.offset(d)
            s.emit(f"p{i} = p{i} + {oc}; *p{i} = {v};", f"p{i} = p{i} + {on}\n    p{i}^ = {v}", f"p{i} = p{i} + {oh}; *p{i} = {v};")
            oc, on, oh, kind = s.offset(d)
            s.emit(f"p{i} = p{i} - {oc}; acc = (unsigned short)(acc + p{i}[{d}]);",
                   f"p{i} = p{i} - {on}\n    acc = acc + u16(p{i}[{d}])", f"p{i} = p{i} - {oh}; acc = (uint16_t)(acc + p{i}[{d}]);")
            s.ptr[i] = None

    def program(s):
        s.decl_u16 = []
        s.groups = []  # [start, end) line ranges of each generated statement
        n = s.r.randrange(8, 24)
        for _ in range(n):
            start = len(s.c)
            s.stmt(0)
            s.groups.append((start, len(s.c)))
        inits = []
        for ri, (a, sz) in enumerate(REGIONS):
            mul, add = s.r.randrange(1, 256, 2), s.r.randrange(256)
            inits.append((a, sz, mul, add))
        return inits


def render(p, inits, lang):
    g16 = ''.join(f"unsigned short g16_{i} = {v};\n" for i, v in enumerate(p.g16))
    if lang == 'nanz':
        g = ''.join(f"global g16_{i}: u16 = {v}\n" for i, v in enumerate(p.g16))
        out = ["struct S { a: u16, p: ^u8, b: u16 }", "global st: S", "global gp: ^u8", "global pa: [^u8; 3]", g,
               "fun adv(p: ^u8, n: i16) -> ^u8 { return p + n }",
               "fun walk(p: ^u8, n: u16) -> ^u8 {\n    var q: ^u8 = p\n    var i: u16 = 0\n    while i < n {\n        q = q + 1\n        i = i + 1\n    }\n    return q\n}",
               "fun sum3(p: ^u8) -> u16 { return u16(p^) + 3 }",
               "fun f() -> u16 {"]
        out += [f"    var p{i}: ^u8 = ptr(0x{REGIONS[0][0]:06X})" for i in range(NP)]
        out += ["    var acc: u16 = 0", "    var ix8: u8 = 0", "    var ix16: u16 = 0", "    var k: u16 = 0", "    var k2: u16 = 0"]
        out += [f"    var {v}: u16 = 0" for v in p.decl_u16]
        for (a, sz, mul, add) in inits:
            out.append(f"    k = 0\n    while k < {sz} {{\n        ptr(0x{a:06X})[k] = u8(k) * {mul} + {add}\n        k = k + 1\n    }}")
        out += ["    " + l for l in p.n]
        out += ["    return acc", "}"]
        return '\n'.join(out) + '\n'
    host = lang == 'host'
    u8, u16, i16 = ('uint8_t', 'uint16_t', 'int16_t') if host else ('unsigned char', 'unsigned short', 'short')
    out = []
    if host:
        out += ["#include <stdint.h>", "#include <stdio.h>", "static uint8_t MEM[0x60000];", "#define M MEM", "typedef uint8_t u8;"]
    else:
        out += ["typedef unsigned char u8;"]
    out += [f"struct S {{ {u16} a; u8 *p; {u16} b; }};", "struct S st;", "u8 *gp;", "u8 *pa[3];", g16.replace('unsigned short', u16),
            f"u8 *adv(u8 *p, {i16} n) {{ return p + n; }}",
            f"u8 *walk(u8 *p, {u16} n) {{ {u16} i; for (i = 0; i < n; i++) p++; return p; }}",
            f"{u16} sum3(u8 *p) {{ return ({u16})(*p + 3); }}",
            f"{u16} f(void) {{"]
    out += [f"    u8 *p{i} = {('(M + 0x%X)' % (REGIONS[0][0] - 0x040000)) if host else '(u8 *)0x%06X' % REGIONS[0][0]};" for i in range(NP)]
    out += [f"    {u16} acc = 0, k, k2;", f"    {u8} ix8; {u16} ix16;"]
    out += [f"    {u16} {v};" for v in p.decl_u16]
    for (a, sz, mul, add) in inits:
        base = f"(M + 0x{a - 0x040000:X})" if host else f"((u8 *)0x{a:06X})"
        out.append(f"    for (k = 0; k < {sz}; k++) {base}[k] = ({u8})(k * {mul} + {add});")
    out += ["    " + l for l in (p.h if host else p.c)]
    out += ["    return acc;", "}"]
    if host:
        out += ["int main(void) { printf(\"%u\\n\", (unsigned)f()); return 0; }"]
    return '\n'.join(out) + '\n'


def run(cmd, timeout, cwd=None):
    try:
        p = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors='replace', timeout=timeout, cwd=cwd)
        return p.returncode, p.stdout
    except subprocess.TimeoutExpired:
        return None, 'timeout'


def fuzz_one(seed, mz, cc, timeout, outdir):
    p = Prog(seed)
    inits = p.program()
    res = {'seed': seed}
    with tempfile.TemporaryDirectory(prefix='fuzz-ptr-') as t:
        t = Path(t)
        (t / 'host.c').write_text(render(p, inits, 'host'))
        rc, out = run([cc, '-O0', '-fsanitize=address,undefined', '-fno-sanitize-recover=all', '-w', '-o', str(t / 'host'), str(t / 'host.c')], timeout)
        if rc != 0:
            res['status'] = 'oracle build error'; res['error'] = out[-300:]
            return res
        rc, out = run([str(t / 'host')], timeout)
        if rc != 0 or not out.strip().isdigit():
            res['status'] = 'oracle run error'; res['error'] = out[-300:]
            return res
        want = int(out.strip())
        res['want'] = want
        failures = []
        for lang, ext, assertline in (('c', '.c', f"// assert f() == {want}\n"), ('nanz', '.nanz', f"assert f() == {want}\n")):
            src = render(p, inits, lang) + assertline
            path = t / ('case' + ext)
            path.write_text(src)
            for prof in ([], ['--Osize']):
                rc, out = run([mz, str(path), '-b', 'ez80', '--asserts-force', 'ez80', '--assert-receipt', '-o', '/dev/null'] + prof, timeout)
                ok = rc == 0 and 'executed=1 passed=1' in out
                if not ok:
                    err = next((l for l in out.splitlines() if 'rror' in l or 'got' in l), out.strip()[-200:])
                    failures.append({'lang': lang, 'profile': prof[0] if prof else 'default', 'error': err})
                    (outdir / f"seed-{seed}{ext}").write_text(src)
        res['status'] = 'pass' if not failures else 'fail'
        res['failures'] = failures
        if failures:
            (outdir / f"seed-{seed}.host.c").write_text(render(p, inits, 'host'))
    return res


def main():
    a = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    a.add_argument('--mz', required=True)
    a.add_argument('--cc', default='cc')
    a.add_argument('--seed', type=int, default=0)
    a.add_argument('--count', type=int, default=200)
    a.add_argument('-j', type=int, default=4)
    a.add_argument('--timeout', type=float, default=60)
    a.add_argument('--output', type=Path, required=True)
    a.add_argument('--reduce', choices=('c', 'nanz'), help='reduce --seed in this language instead of fuzzing')
    o = a.parse_args()
    o.output.mkdir(parents=True, exist_ok=True)
    mz = str(Path(o.mz).resolve())
    if o.reduce:
        out = reduce_seed(o.seed, mz, o.cc, o.timeout, o.reduce, o.output)
        print(out if out else 'does not fail')
        return 0
    with concurrent.futures.ThreadPoolExecutor(max_workers=o.j) as pool:
        results = list(pool.map(lambda s: fuzz_one(s, mz, o.cc, o.timeout, o.output), range(o.seed, o.seed + o.count)))
    (o.output / 'results.json').write_text(json.dumps(results, indent=1) + '\n')
    by = {}
    for r in results:
        by[r['status']] = by.get(r['status'], 0) + 1
    for k, v in sorted(by.items()):
        print(f"{k}: {v}")
    for r in results:
        if r['status'] != 'pass':
            print(f"seed {r['seed']}: {r['status']}: {r.get('error') or r.get('failures')}")
    print(f"Passing seeds: {by.get('pass', 0)}/{len(results)} (C and Nanz, default and --Osize each)")
    return 0 if by.get('pass', 0) == len(results) else 1



def reduce_seed(seed, mz, cc, timeout, lang, outdir):
    """Greedy statement deletion that keeps the target != oracle mismatch."""
    p = Prog(seed)
    inits = p.program()

    def fails(p):
        with tempfile.TemporaryDirectory(prefix='fuzz-ptr-r-') as t:
            t = Path(t)
            (t / 'host.c').write_text(render(p, inits, 'host'))
            rc, out = run([cc, '-O0', '-w', '-o', str(t / 'host'), str(t / 'host.c')], timeout)
            if rc != 0:
                return False
            rc, out = run([str(t / 'host')], timeout)
            if rc != 0 or not out.strip().isdigit():
                return False
            want = int(out.strip())
            ext, al = ('.c', f"// assert f() == {want}\n") if lang == 'c' else ('.nanz', f"assert f() == {want}\n")
            (t / ('case' + ext)).write_text(render(p, inits, lang) + al)
            rc, out = run([mz, str(t / ('case' + ext)), '-b', 'ez80', '--asserts-force', 'ez80', '--assert-receipt', '-o', '/dev/null'], timeout)
            return 'got' in out
    if not fails(p):
        return None
    # Delete whole generated statements (their lines together), so every
    # remaining statement keeps the setup lines it emitted.
    groups = list(p.groups)
    changed = True
    while changed:
        changed = False
        for gi in range(len(groups) - 1, -1, -1):
            a, b = groups[gi]
            q = Prog(seed); q.program()
            q.c, q.n, q.h = p.c[:a] + p.c[b:], p.n[:a] + p.n[b:], p.h[:a] + p.h[b:]
            q.decl_u16 = p.decl_u16
            if fails(q):
                p = q
                d = b - a
                groups = [(x, y) if y <= a else (x - d, y - d) for (x, y) in groups[:gi] + groups[gi+1:]]
                changed = True
                break
    out = render(p, inits, lang)
    (outdir / f"reduced-{seed}.{lang}").write_text(out)
    (outdir / f"reduced-{seed}.host.c").write_text(render(p, inits, 'host'))
    return out


if __name__ == '__main__':
    sys.exit(main())
