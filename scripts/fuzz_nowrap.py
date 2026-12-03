#!/usr/bin/env python3
"""Differential fuzzer for narrow index arithmetic near the 16-bit wrap, -b ez80.

Under the eZ80 ADL pointer ABI a 16-bit index is widened to 24 bits before
the address add, so sym + (i + k) may be emitted as (sym + k) + i only when
i + k provably does not wrap (#370; mir2 nowrap_range.go). Each seed
generates one function f(p0, p1, ...) -> u16 of one to three statements over
a 32-byte array arr and a 256-byte array tab, each accessing arr[i + K] (or
tab[j + K] with a byte index) with i in a window that keeps the access in
bounds: either 0 <= i + K < 32, or i in 65536-K .. 65535, where the 16-bit
sum wraps to 0 .. K-1. The shapes:

  - up:    i = start; while i < bound { s = s*3 + arr[i + K]; i += 1 },
           bound a literal, a parameter, parameter & mask, a byte
           (u8 of a parameter), or the clamped count of
           "c = 0; if n > K0 { c = n - K0 }; if c > lim { c = lim }";
           start a literal 0 (low window only) or a parameter;
  - down:  i = start; while i > bound { s = s*3 + arr[i + K]; i -= 1 };
  - guard: if i < C (or <=, >, >=, either branch) { s = s*3 + arr[i + K] };
  - mask:  s = s*3 + arr[(i & M) + K];
  - ext:   s = s*3 + arr[u16(b >> SH) + K] or arr[u16(b & M) + K], b a byte;
  - byte:  j: u8 = start; while j < bound { s = s*3 + tab[j] + tab[j + K] }
           (the u8 index wraps at 256; adjacent elements, index sharing).
  - exitb: a helper whose loop leaves the function when its index passes a
           constant, first thing in the body (the early-exit bound fold),
           with near misses (a store before the test, another result after
           the loop).

Every statement's parameters get two value sets chosen by the generator (both
keep every executed access in bounds); the oracle is a Python model of the
16-bit arithmetic. The same function is emitted in C and Nanz with
`assert f(...) == V` for both sets and compiled with mz -b ez80
--asserts-force ez80 (pkg/ez80emu), default and --Osize. The number of folded
addresses (arr+K / tab+K in the assembly) is reported to show how often the
proven path is taken.

  scripts/fuzz_nowrap.py --mz MZ --seed 0 --count 2000 -j 3 --output DIR
"""
import argparse, concurrent.futures, json, re, subprocess, sys, tempfile
from pathlib import Path

N = 32          # arr size
SETS = 2        # assert value sets per program
MAXIT = 48      # loop iterations at most


def arr_val(k, mul, add):
    return (k * mul + add) & 255


class Gen:
    def __init__(s, seed):
        import random
        s.seed = seed
        s.r = random.Random(seed)
        s.params = []          # names
        s.vals = [[] for _ in range(SETS)]
        s.stmts = []           # (c_lines, nanz_lines, eval_fn)
        s.mul = s.r.randrange(1, 256, 2)
        s.add = s.r.randrange(256)
        s.tmul = s.r.randrange(1, 256, 2)
        s.tadd = s.r.randrange(256)
        s.locals = []          # (name, type) declared at the top
        s.helpers = []         # (c_lines, nanz_lines) functions before f

    def param(s, values):
        name = f"p{len(s.params)}"
        s.params.append(name)
        for n in range(SETS):
            s.vals[n].append(values[n] & 0xFFFF)
        return name

    def window(s, k):
        """A window of i values for which (i + k) & 0xFFFF < N."""
        if s.r.random() < 0.5:
            return (0, N - k - 1)
        return (0x10000 - k, 0xFFFF)

    def range_in(s, k, lo_hi=None):
        """start, end (exclusive) inside one window, at most MAXIT apart; may be empty."""
        lo, hi = lo_hi or s.window(k)
        a = s.r.randint(lo, hi)
        b = min(s.r.randint(a, min(hi, a + MAXIT - 1)) + 1, 0xFFFF)
        if s.r.random() < 0.1 or b < a:
            b = a  # empty
        return a, b

    def a(s, idx):  # arr element in the oracle
        return arr_val(idx & 0xFFFF, s.mul, s.add)

    def t(s, idx):
        return arr_val(idx & 0xFF, s.tmul, s.tadd)

    def up(s):
        r = s.r
        k = r.randint(1, 8)
        kind = r.choice(['lit', 'param', 'mask', 'byte', 'clamp'])
        lit_start = kind != 'lit' and r.random() < 0.3
        s.m = r.choice([0xFFFF, 0x7FFF, 0x00FF, 0x003F, 0xFFF8, 0x0FFF])
        s.k0 = r.randint(1, 8)
        sets = []
        for n in range(SETS):
            for _ in range(200):
                lohi = (0, N - k - 1) if lit_start else s.window(k)
                st, en = s.range_in(k, lohi)
                if lit_start:
                    st = 0
                    en = min(en, N - k)
                ok, extra = s.realise_bound(kind, en, k)
                if ok:
                    sets.append((st, en, extra))
                    break
            else:
                ok, extra = s.realise_bound(kind, 0, k)
                if not ok:
                    raise RuntimeError('bound 0 not realisable')
                sets.append((0, 0, extra))
        if kind == 'lit':
            st, en, _ = sets[0]
            sets = [(st, en, None)] * SETS
        i = s.fresh('i')
        cs, ns = [], []
        if lit_start:
            start_c = start_n = "0"
        elif kind == 'lit':
            start_c = start_n = str(sets[0][0])
        else:
            ps = s.param([x[0] for x in sets])
            start_c = start_n = ps
        bc, bn, bound_eval = s.bound_expr(kind, sets, k, cs, ns)
        s.locals.append((i, 'u16'))
        cs += [f"{i} = {start_c};", f"while ({i} < {bc}) {{ s = (unsigned short)(s * 3 + arr[{i} + {k}]); {i}++; }}"]
        ns += [f"{i} = {start_n}", f"while {i} < {bn} {{", f"    s = s * 3 + u16(arr[{i} + {k}])", f"    {i} = {i} + 1", "}"]

        def ev(s_, vals, n, st0=sets, lit=lit_start, kind=kind):
            st = 0 if lit else (st0[0][0] if kind == 'lit' else None)
            if st is None:
                st = vals[s.params.index(ps)]
            b = bound_eval(vals)
            i_ = st
            while i_ < b:
                s_ = (s_ * 3 + s.a(i_ + k)) & 0xFFFF
                i_ += 1
            return s_
        s.stmts.append((cs, ns, ev))

    def realise_bound(s, kind, en, k):
        """Parameter values giving the bound value en for this kind (ok, extra)."""
        r = s.r
        if kind in ('lit', 'param'):
            return True, en
        if kind == 'mask':
            m = s.m
            if en & ~m:
                return False, None
            x = en | (r.randrange(0x10000) & ~m & 0xFFFF)
            return True, (x, m)
        if kind == 'byte':
            if en > 255:
                return False, None
            return True, (en | (r.randrange(256) << 8))
        # clamp: c = n > K0 ? n - K0 : 0; c = min(c, lim); bound = c
        k0 = s.k0
        if r.random() < 0.5:   # the n side decides
            nval = en + k0 if en > 0 else r.randint(0, k0)
            if nval > 0xFFFF:
                return False, None
            lim = r.randint(en, 0xFFFF)
        else:                  # lim decides
            lim = en
            nval = r.randint(min(en + k0, 0xFFFF), 0xFFFF)
            if nval - k0 < en:
                return False, None
        return True, (nval, lim, k0)

    def bound_expr(s, kind, sets, k, cs, ns):
        if kind == 'lit':
            v = sets[0][1]
            return str(v), str(v), lambda vals: v
        if kind == 'param':
            p = s.param([x[1] for x in sets])
            return p, p, lambda vals: vals[s.params.index(p)]
        if kind == 'mask':
            m = s.m
            p = s.param([x[2][0] for x in sets])
            return f"({p} & {m})", f"({p} & {m})", lambda v: v[s.params.index(p)] & m
        if kind == 'byte':
            p = s.param([x[2] for x in sets])
            return f"(unsigned char){p}", f"u16(u8({p}))", lambda v: v[s.params.index(p)] & 0xFF
        # clamp
        k0 = s.k0
        pn = s.param([x[2][0] for x in sets])
        pl = s.param([x[2][1] for x in sets])
        c = s.fresh('c')
        s.locals.append((c, 'u16'))
        cs += [f"{c} = 0;", f"if ({pn} > {k0}) {c} = {pn} - {k0};", f"if ({c} > {pl}) {c} = {pl};"]
        ns += [f"{c} = 0", f"if {pn} > {k0} {{ {c} = {pn} - {k0} }}", f"if {c} > {pl} {{ {c} = {pl} }}"]

        def ev(v):
            n_, l_ = v[s.params.index(pn)], v[s.params.index(pl)]
            cc = (n_ - k0) & 0xFFFF if n_ > k0 else 0
            return l_ if cc > l_ else cc
        return c, c, ev

    def down(s):
        r = s.r
        k = r.randint(1, 8)
        lit = r.random() < 0.3
        sets = []
        for n in range(SETS):
            lo, hi = s.window(k)           # i runs start down to bound + 1, all >= max(lo, 1)
            st = r.randint(max(lo, 1), hi)
            bd = r.randint(max(lo, 1, st - MAXIT) - 1, st)
            sets.append((st, bd))
        if lit:
            sets = [sets[0]] * SETS
        i = s.fresh('i')
        s.locals.append((i, 'u16'))
        if lit:
            st_c, bd_c = str(sets[0][0]), str(sets[0][1])
            ps = pb = None
        else:
            ps = s.param([x[0] for x in sets])
            pb = s.param([x[1] for x in sets])
            st_c, bd_c = ps, pb
        cs = [f"{i} = {st_c};", f"while ({i} > {bd_c}) {{ s = (unsigned short)(s * 3 + arr[{i} + {k}]); {i}--; }}"]
        ns = [f"{i} = {st_c}", f"while {i} > {bd_c} {{", f"    s = s * 3 + u16(arr[{i} + {k}])", f"    {i} = {i} - 1", "}"]

        def ev(s_, vals, n):
            if lit:
                st, bd = sets[0]
            else:
                st, bd = vals[s.params.index(ps)], vals[s.params.index(pb)]
            i_ = st
            while i_ > bd:
                s_ = (s_ * 3 + s.a(i_ + k)) & 0xFFFF
                i_ -= 1
            return s_
        s.stmts.append((cs, ns, ev))

    def guard(s):
        r = s.r
        k = r.randint(1, 8)
        op = r.choice(['<', '<=', '>', '>='])
        c = r.choice([4, N - k - 1, N - k, 1000, 0x7FFF, 0xFFF0, 0x10000 - k - 1, 0xFFFE])
        inside = r.random() < 0.7    # access on the branch where the compare holds
        holds = {'<': lambda x: x < c, '<=': lambda x: x <= c, '>': lambda x: x > c, '>=': lambda x: x >= c}[op]
        safe = lambda x: holds(x) != inside or (x + k) & 0xFFFF < N
        vals = []
        for n in range(SETS):
            x = None
            for _ in range(200):
                lo, hi = s.window(k) if r.random() < 0.8 else (0, 0xFFFF)
                y = r.randint(lo, hi)
                if safe(y):
                    x = y
                    break
            if x is None:
                x = next((y for y in (0, 0xFFFF, c, c + 1, c - 1) if 0 <= y <= 0xFFFF and safe(y)), None)
            if x is None:
                return s.mask()
            vals.append(x)
        p = s.param(vals)
        acc_c = f"s = (unsigned short)(s * 3 + arr[{p} + {k}]);"
        acc_n = f"s = s * 3 + u16(arr[{p} + {k}])"
        if inside:
            cs = [f"if ({p} {op} {c}) {{ {acc_c} }} else {{ s = (unsigned short)(s + 1); }}"]
            ns = [f"if {p} {op} {c} {{", f"    {acc_n}", "} else {", "    s = s + 1", "}"]
        else:
            cs = [f"if ({p} {op} {c}) {{ s = (unsigned short)(s + 1); }} else {{ {acc_c} }}"]
            ns = [f"if {p} {op} {c} {{", "    s = s + 1", "} else {", f"    {acc_n}", "}"]

        def ev(s_, v, n):
            x = v[s.params.index(p)]
            if holds(x) == inside:
                return (s_ * 3 + s.a(x + k)) & 0xFFFF
            return (s_ + 1) & 0xFFFF
        s.stmts.append((cs, ns, ev))

    def mask(s):
        r = s.r
        k = r.randint(1, 8)
        m = r.choice([1, 3, 7, 15, N - k - 1, 0xFFFF])
        vals = []
        for n in range(SETS):
            if m == 0xFFFF or ((m + k) >= N):
                lo, hi = s.window(k)
                vals.append(r.randint(lo, hi))
            else:
                vals.append(r.randrange(0x10000))
        if any(((x & m) + k) & 0xFFFF >= N for x in vals):
            m = 0xFFFF
            vals = [r.randint(*s.window(k)) for _ in range(SETS)]
        p = s.param(vals)
        cs = [f"s = (unsigned short)(s * 3 + arr[({p} & {m}) + {k}]);"]
        ns = [f"s = s * 3 + u16(arr[({p} & {m}) + {k}])"]

        def ev(s_, v, n):
            x = v[s.params.index(p)]
            return (s_ * 3 + s.a((x & m) + k)) & 0xFFFF
        s.stmts.append((cs, ns, ev))

    def ext(s):
        """arr[u16(b >> sh) + K] / arr[u16(b & m) + K]: a zero-extended byte
        expression as the index (the extension feeds the folded add)."""
        r = s.r
        k = r.randint(1, 8)
        if r.random() < 0.5:
            sh = r.randint(4, 7)
            op_c, op_n, f = f">> {sh}", f">> {sh}", (lambda b, sh=sh: b >> sh)
        else:
            m = r.choice([1, 3, 7, 15, 31 - k])
            op_c, op_n, f = f"& {m}", f"& {m}", (lambda b, m=m: b & m)
        p = s.param([r.randrange(0x10000) for _ in range(SETS)])
        b = s.fresh('b')
        s.locals.append((b, 'u8'))
        cs = [f"{b} = (unsigned char){p};", f"s = (unsigned short)(s * 3 + arr[(unsigned short)({b} {op_c}) + {k}]);"]
        ns = [f"{b} = u8({p})", f"s = s * 3 + u16(arr[u16({b} {op_n}) + {k}])"]

        def ev(s_, v, n):
            x = f(v[s.params.index(p)] & 255)
            return (s_ * 3 + s.a(x + k)) & 0xFFFF
        s.stmts.append((cs, ns, ev))

    def byte(s):
        r = s.r
        k = r.randint(1, 4)
        lit = r.random() < 0.3
        sets = []
        for n in range(SETS):
            a = r.randint(0, 255)
            b = min(255, a + r.randint(0, MAXIT))
            sets.append((a, b))
        if lit:
            sets = [sets[0]] * SETS
        j = s.fresh('j')
        s.locals.append((j, 'u8'))
        if lit:
            st_c, bd_c = str(sets[0][0]), str(sets[0][1])
            ps = pb = None
            st_n, bd_n = st_c, bd_c
        else:
            ps = s.param([x[0] for x in sets])
            pb = s.param([x[1] for x in sets])
            st_c, bd_c = f"(unsigned char){ps}", f"(unsigned char){pb}"
            st_n, bd_n = f"u8({ps})", f"u8({pb})"
        cs = [f"{j} = {st_c};",
              f"while ({j} < {bd_c}) {{ s = (unsigned short)(s * 3 + tab[{j}] + tab[(unsigned char)({j} + {k})]); {j}++; }}"]
        ns = [f"{j} = {st_n}", f"while {j} < {bd_n} {{", f"    s = s * 3 + u16(tab[{j}]) + u16(tab[{j} + {k}])", f"    {j} = {j} + 1", "}"]

        def ev(s_, v, n):
            if lit:
                a, b = sets[0]
            else:
                a, b = v[s.params.index(ps)] & 255, v[s.params.index(pb)] & 255
            j_ = a
            while j_ < b:
                s_ = (s_ * 3 + s.t(j_) + s.t(j_ + k)) & 0xFFFF
                j_ += 1
            return s_
        s.stmts.append((cs, ns, ev))

    def frac(s, r):
        """An 8.8 fraction in a word, masked back to a byte every step (the
        byte-carry narrowing, mir2 narrow_carry_word.go): yl = yl + sl;
        yh = yh + sh + (yl >> 8); yl = yl & 255. Drawn from r, a stream of
        its own, so the shapes above keep their seeds."""
        n = r.randint(0, MAXIT)
        lit_n = r.random() < 0.5
        cnt_c = cnt_n = str(n)
        pc = None
        if not lit_n:
            pc = s.param([r.randint(0, MAXIT) | (r.randrange(256) << 8) for _ in range(SETS)])
            cnt_c, cnt_n = f"(unsigned char){pc}", f"u16(u8({pc}))"
        init = r.choice(['zero', 'param'])
        sl_kind = r.choice(['mask', 'lit', 'byte'])
        m = r.choice([255, 127, 15, 1])
        lit = r.randint(0, 255)
        py = s.param([r.randrange(0x10000) for _ in range(SETS)])
        psh = s.param([r.choice([0, 1, 2, 0xFFFF, 0xFFFE, r.randrange(0x10000)]) for _ in range(SETS)])
        pi = s.param([r.randrange(0x10000) for _ in range(SETS)]) if init == 'param' else None
        psl = s.param([r.randrange(0x10000) for _ in range(SETS)]) if sl_kind != 'lit' else None
        swap = r.random() < 0.3      # yh + (yl >> 8) + sh
        leak = r.random() < 0.15     # the word sum also read as a word
        yl, yh, i = s.fresh('yl'), s.fresh('yh'), s.fresh('fi')  # not 'i': i8 / i16 are type names
        s.locals += [(yl, 'u16'), (yh, 'u16'), (i, 'u16')]
        init_c = init_n = '0' if init == 'zero' else f"({pi} & 255)"
        if sl_kind == 'mask':
            sl_c = sl_n = f"({psl} & {m})"
        elif sl_kind == 'lit':
            sl_c = sl_n = str(lit)
        else:
            sl_c, sl_n = f"(unsigned short)(unsigned char){psl}", f"u16(u8({psl}))"
        if swap:
            step_c, step_n = f"{yh} + ({yl} >> 8) + {psh}", f"{yh} + ({yl} >> 8) + {psh}"
        else:
            step_c, step_n = f"{yh} + {psh} + ({yl} >> 8)", f"{yh} + {psh} + ({yl} >> 8)"
        cs = [f"{yl} = {init_c};", f"{yh} = {py};", f"for ({i} = 0; {i} < {cnt_c}; {i}++) {{",
              f"    {yl} = (unsigned short)({yl} + {sl_c});"]
        ns = [f"{yl} = {init_n}", f"{yh} = {py}", f"{i} = 0", f"while {i} < {cnt_n} {{", f"    {yl} = {yl} + {sl_n}"]
        if leak:
            cs.append(f"    s = (unsigned short)(s + {yl});")
            ns.append(f"    s = s + {yl}")
        cs += [f"    {yh} = (unsigned short)({step_c});", f"    {yl} = {yl} & 255;", f"    s = (unsigned short)(s * 3 + {yh});", "}",
               f"s = (unsigned short)(s + {yl} * 7);"]
        ns += [f"    {yh} = {step_n}", f"    {yl} = {yl} & 255", f"    s = s * 3 + {yh}", f"    {i} = {i} + 1", "}", f"s = s + {yl} * 7"]

        def ev(s_, v, _n):
            g = lambda p: v[s.params.index(p)]
            cnt = n if lit_n else g(pc) & 255
            y_l = 0 if init == 'zero' else g(pi) & 255
            y_h = g(py)
            sl = (g(psl) & m) if sl_kind == 'mask' else (lit if sl_kind == 'lit' else g(psl) & 255)
            for _ in range(cnt):
                y_l = (y_l + sl) & 0xFFFF
                if leak:
                    s_ = (s_ + y_l) & 0xFFFF
                y_h = (y_h + g(psh) + (y_l >> 8)) & 0xFFFF
                y_l &= 255
                s_ = (s_ * 3 + y_h) & 0xFFFF
            return (s_ + y_l * 7) & 0xFFFF
        s.stmts.append((cs, ns, ev))

    def gwalk(s, r):
        """An index loop whose array access is bounded only by an exit inside
        the body (the guarded pointer walk, mir2 affineGuardedIndexRange):
        j = start; while j <= end (or <) { if j > K { break }; s = s*3 + arr[j]; j += 1 },
        or descending with the guard on the way down. Byte or word index."""
        word = r.random() < 0.4
        down = r.random() < 0.3
        k = r.randint(0, N - 1)
        op = r.choice(['<=', '<'])
        ty, cast_c, cast_n = ('u16', '', '') if word else ('u8', '(unsigned char)', 'u8')
        top = 0xFFFF if word else 0xFF
        def pick():
            if r.random() < 0.5:
                return r.randint(0, min(top, N + 8))
            return r.randint(0, top)
        ps = s.param([pick() for _ in range(SETS)])
        pe = s.param([pick() for _ in range(SETS)])
        j = s.fresh('j')
        s.locals.append((j, ty))
        st_c = f"{cast_c}{ps}" if not word else ps
        en_c = f"{cast_c}{pe}" if not word else pe
        st_n = f"{cast_n}({ps})" if not word else ps
        en_n = f"{cast_n}({pe})" if not word else pe
        acc_c = f"s = (unsigned short)(s * 3 + arr[{j}]);"
        acc_n = f"s = s * 3 + u16(arr[{j}])"
        if not down:
            cs = [f"{j} = {st_c};", f"while ({j} {op} {en_c}) {{ if ({j} > {k}) break; {acc_c} {j}++; }}"]
            ns = [f"{j} = {st_n}", f"while {j} {op} {en_n} {{", f"    if {j} > {k} {{ break }}", f"    {acc_n}", f"    {j} = {j} + 1", "}"]
        else:
            cs = [f"{j} = {st_c};", f"while ({j} > {en_c}) {{ if ({j} <= {k}) {{ {acc_c} }} {j}--; }}"]
            ns = [f"{j} = {st_n}", f"while {j} > {en_n} {{", f"    if {j} <= {k} {{", f"        {acc_n}", "    }", f"    {j} = {j} - 1", "}"]

        def ev(s_, v, _n):
            a, b = v[s.params.index(ps)] & top, v[s.params.index(pe)] & top
            j_ = a
            steps = 0
            if not down:
                while (j_ <= b if op == '<=' else j_ < b):
                    if j_ > k:
                        break
                    s_ = (s_ * 3 + s.a(j_)) & 0xFFFF
                    j_ = (j_ + 1) & top
                    steps += 1
                    if steps > 70000:
                        raise RuntimeError('runaway')
            else:
                while j_ > b:
                    if j_ <= k:
                        s_ = (s_ * 3 + s.a(j_)) & 0xFFFF
                    j_ -= 1
            return s_
        s.stmts.append((cs, ns, ev))

    def srange(s, r):
        """A short-circuit range test of a signed word or byte (mir2
        FoldSignedRangeTests): x >= 0 && x < K in either order, as x > -1 or
        x <= K-1, with K near the type's limits, and values on both sides."""
        byte = r.random() < 0.3
        lim = 127 if byte else 32767
        k = r.choice([1, 2, 80, 255 if not byte else 100, 1024, 16384, lim, lim - 1, r.randint(1, lim)])
        k = min(k, lim)
        lo = r.choice(['x >= 0', 'x > -1'])
        hi = r.choice([f'x < {k}', f'x <= {k - 1}'])
        tests = [lo, hi] if r.random() < 0.5 else [hi, lo]
        def val():
            c = r.choice([0, -1, k - 1, k, k + 1 if k < lim else lim, -lim - 1, lim, r.randint(-lim - 1, lim)])
            return c & (0xFF if byte else 0xFFFF)
        p = s.param([val() | ((r.randrange(256) << 8) if byte else 0) for _ in range(SETS)])
        x = s.fresh('x')
        s.locals.append((x, 'i8' if byte else 'i16'))
        cty = 'signed char' if byte else 'short'
        cx, nx = f"({cty}){p}", (f"i8(u8({p}))" if byte else f"i16({p})")
        cond_c = ' && '.join(t.replace('x', x) for t in tests)
        cond_n = ' && '.join(t.replace('x', x) for t in tests)
        cs = [f"{x} = {cx};", f"if ({cond_c}) {{ s = (unsigned short)(s * 3 + (unsigned short){x}); }} else {{ s = (unsigned short)(s + 5); }}"]
        ns = [f"{x} = {nx}", f"if {cond_n} {{", f"    s = s * 3 + u16({x})", "} else {", "    s = s + 5", "}"]

        def ev(s_, v, _n):
            raw = v[s.params.index(p)] & (0xFF if byte else 0xFFFF)
            w = 8 if byte else 16
            xv = raw - (1 << w) if raw >= 1 << (w - 1) else raw
            if 0 <= xv < k:
                return (s_ * 3 + (xv & 0xFFFF)) & 0xFFFF
            return (s_ + 5) & 0xFFFF
        s.stmts.append((cs, ns, ev))

    def exitb(s, r):
        """A loop at the end of a helper whose first statement leaves the
        function when the index passes a constant (mir2
        FoldEarlyExitIntoLoopBound, MZ_W90_EXITBOUND=1):
        c = st; while c <= en (or <) { if c > K (or >= K) { return t }; t = t*3 + arr[c & 31]; c += 1 }; return t
        with signed or unsigned word or byte c, the exit test first or after a
        pure statement, and near misses the fold must leave alone: a store
        before the test, a different value returned after the loop."""
        ty = r.choice(['u16', 'i16', 'u8', 'i8'])
        signed = ty[0] == 'i'
        w = 16 if ty.endswith('16') else 8
        lo, hi = (-(1 << (w - 1)), (1 << (w - 1)) - 1) if signed else (0, (1 << w) - 1)
        k = r.choice([lo + 1, hi - 1, 0, 1, 40, -3 if signed else 3, r.randint(lo + 1, hi - 1)])
        k = max(lo + 1, min(hi - 1, k))
        hop = r.choice(['<=', '<'])
        xop = r.choice(['>', '>='])
        variant = r.choice(['plain', 'plain', 'plain', 'pure', 'store', 'diffret', 'mixed' if signed else 'plain'])
        uty = 'u16' if w == 16 else 'u8'
        if variant == 'mixed':
            # the exit test reads c's bits unsigned: k as an unsigned bound
            k = r.choice([1, 3, 40, (1 << w) - 2, (1 << (w - 1)) + 5, r.randint(1, (1 << w) - 2)])
        def near(x):
            return max(lo, min(hi, x + r.randint(-8, 8)))
        def pick():
            c = r.random()
            if c < 0.3:
                return near(k)
            if c < 0.5:
                return r.randint(lo, hi)
            return near(r.choice([lo, hi, 0, k - 30]))
        sts, ens = [], []
        for _ in range(SETS):
            st = pick()
            en = pick()
            # at most MAXIT iterations
            stop = en if variant == 'mixed' else min(en, k if xop == '>' else k - 1)
            if stop - st > MAXIT:
                st = stop - r.randint(0, MAXIT)
            if variant == 'mixed' and en >= hi:
                en = hi - 1
            sts.append(st)
            ens.append(en)
        ps = s.param([x & 0xFFFF for x in sts])
        pe = s.param([x & 0xFFFF for x in ens])
        name = f"ex{len(s.helpers)}"
        cty = {'u16': 'unsigned short', 'i16': 'short', 'u8': 'unsigned char', 'i8': 'signed char'}[ty]
        nconv = {'u16': '{}', 'i16': 'i16({})', 'u8': 'u8({})', 'i8': 'i8(u8({}))'}[ty]
        idx_c, idx_n = "arr[(unsigned char)c & 31]", "arr[u8(c) & 31]"
        cl = [f"unsigned short {name}({cty} st, {cty} en, unsigned short t) {{", f"    {cty} c = st;", "    unsigned short q = 1;", "    sink = 0;",
              f"    while (c {hop} en) {{"]
        nl = [f"fun {name}(st: {ty}, en: {ty}, t: u16) -> u16 {{", "    var c: " + ty + " = st", "    var u: u16 = t", "    var q: u16 = 1", "    sink = 0",
              f"    while c {hop} en {{"]
        if variant == 'pure':
            cl.append("        unsigned short z = (unsigned short)(t * 5);")
            nl.append("        let z: u16 = u * 5")
        if variant == 'store':
            cl.append("        sink = (unsigned short)c;")
            nl.append(f"        sink = u16({'i16(c)' if ty == 'i8' else 'c'})")
        tc = f"({'unsigned short' if w == 16 else 'unsigned char'})c" if variant == 'mixed' else "c"
        tn = f"{uty}(c)" if variant == 'mixed' else "c"
        # diffret: the loop's end returns another loop value (q) than the exit (t)
        cl += [f"        if ({tc} {xop} {k}) return t;", f"        t = (unsigned short)(t * 3 + {idx_c}{' + z' if variant == 'pure' else ''});",
               "        q = (unsigned short)(q * 5 + 1);", "        c++;", "    }",
               f"    return {'q' if variant == 'diffret' else 't'};", "}"]
        nl += [f"        if {tn} {xop} {k} {{ return u }}", f"        u = u * 3 + u16({idx_n}){' + z' if variant == 'pure' else ''}",
               "        q = q * 5 + 1", "        c = c + 1", "    }",
               f"    return {'q' if variant == 'diffret' else 'u'}", "}"]
        s.helpers.append((cl, nl))
        s.stmts.append(([f"s = (unsigned short)(s * 7 + {name}(({cty}){ps}, ({cty}){pe}, s) + sink);"],
                        [f"s = s * 7 + {name}({nconv.format(ps)}, {nconv.format(pe)}, s) + sink"], None))
        stmt = len(s.stmts) - 1

        def ev(s_, v, _n):
            def val(x):
                x &= (1 << w) - 1
                return x - (1 << w) if signed and x >= 1 << (w - 1) else x
            c, en, t = val(v[s.params.index(ps)]), val(v[s.params.index(pe)]), s_
            out, q = None, 1
            s.sink = 0
            while (c <= en if hop == '<=' else c < en):
                z = (t * 5) & 0xFFFF
                if variant == 'store':
                    s.sink = c & 0xFFFF
                cx = c & ((1 << w) - 1) if variant == 'mixed' else c
                if (cx > k if xop == '>' else cx >= k):
                    out = t
                    break
                t = (t * 3 + s.a(c & 31) + (z if variant == 'pure' else 0)) & 0xFFFF
                q = (q * 5 + 1) & 0xFFFF
                c += 1
            if out is None:
                out = q if variant == 'diffret' else t
            return (s_ * 7 + out + s.sink) & 0xFFFF
        cs, ns, _ = s.stmts[stmt]
        s.stmts[stmt] = (cs, ns, ev)

    def fresh(s, base):
        s.ntmp = getattr(s, 'ntmp', 0) + 1
        return f"{base}{s.ntmp}"

    def program(s):
        for _ in range(s.r.randint(1, 3)):
            s.r.choice([s.up, s.up, s.down, s.guard, s.mask, s.ext, s.byte])()
        # Shapes added later draw from a second stream: earlier seeds keep
        # their statements and gain these after them.
        import random
        r2 = random.Random(f"later-{s.seed}")
        if r2.random() < 0.5:
            s.frac(r2)
        if r2.random() < 0.4:
            s.gwalk(r2)
        if r2.random() < 0.3:
            s.srange(r2)
        r3 = random.Random(f"exit-{s.seed}")
        if r3.random() < 0.5:
            s.exitb(r3)
        if not s.params:
            s.param([s.r.randrange(0x10000) for _ in range(SETS)])

    def expected(s):
        out = []
        for n in range(SETS):
            acc = 0
            s.sink = 0
            for (_, _, ev) in s.stmts:
                acc = ev(acc, s.vals[n], n)
            out.append(acc)
        return out


def render(g, lang, want):
    arr = ', '.join(str(arr_val(k, g.mul, g.add)) for k in range(N))
    tab = ', '.join(str(arr_val(k, g.tmul, g.tadd)) for k in range(256))
    if lang == 'c':
        out = [f"unsigned char arr[{N}] = {{{arr}}};", f"unsigned char tab[256] = {{{tab}}};", "unsigned short sink;"]
        for (cl, _) in g.helpers:
            out += cl
        sig = ', '.join(f"unsigned short {p}" for p in g.params)
        out.append(f"unsigned short f({sig}) {{")
        out.append("    unsigned short s = 0;")
        for (name, ty) in g.locals:
            out.append(f"    {dict(u8='unsigned char', u16='unsigned short', i8='signed char', i16='short')[ty]} {name};")
        for (cs, _, _) in g.stmts:
            out += ["    " + l for l in cs]
        out += ["    return s;", "}"]
        for n in range(SETS):
            out.append(f"// assert f({', '.join(str(v) for v in g.vals[n])}) == {want[n]}")
        return '\n'.join(out) + '\n'
    out = [f"global arr: [u8; {N}] = [{arr}]", f"global tab: [u8; 256] = [{tab}]", "global sink: u16 = 0"]
    for (_, nl) in g.helpers:
        out += nl
    sig = ', '.join(f"{p}: u16" for p in g.params)
    out.append(f"fun f({sig}) -> u16 {{")
    out.append("    var s: u16 = 0")
    for (name, ty) in g.locals:
        out.append(f"    var {name}: {ty} = 0")
    for (_, ns, _) in g.stmts:
        out += ["    " + l for l in ns]
    out += ["    return s", "}"]
    for n in range(SETS):
        out.append(f"assert f({', '.join(str(v) for v in g.vals[n])}) == {want[n]}")
    return '\n'.join(out) + '\n'


def run(cmd, timeout):
    try:
        p = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors='replace', timeout=timeout)
        return p.returncode, p.stdout
    except subprocess.TimeoutExpired:
        return None, 'timeout'


FOLD = re.compile(r'\b(arr|tab)\+\d+')
EXITB = re.compile(r'^\.\w+_eb_min:', re.M)


def fuzz_one(seed, mz, timeout, outdir):
    g = Gen(seed)
    g.program()
    want = g.expected()
    res = {'seed': seed, 'want': want, 'folds': 0, 'exitb': 0}
    failures = []
    with tempfile.TemporaryDirectory(prefix='fuzz-nowrap-') as t:
        t = Path(t)
        for lang, ext in (('c', '.c'), ('nanz', '.nanz')):
            src = render(g, lang, want)
            path = t / ('case' + ext)
            path.write_text(src)
            for prof in ([], ['--Osize']):
                asm = t / 'out.asm'
                rc, out = run([mz, str(path), '-b', 'ez80', '--asserts-force', 'ez80', '--assert-receipt', '-o', str(asm)] + prof, timeout)
                ok = rc == 0 and f'executed={SETS} passed={SETS}' in out
                if ok and asm.exists():
                    text = asm.read_text(errors='replace')
                    res['folds'] += len(FOLD.findall(text))
                    res['exitb'] += len(EXITB.findall(text))
                if not ok:
                    err = next((l for l in out.splitlines() if 'rror' in l or 'got' in l), out.strip()[-200:])
                    failures.append({'lang': lang, 'profile': prof[0] if prof else 'default', 'error': err})
                    (outdir / f"seed-{seed}{ext}").write_text(src)
    res['status'] = 'pass' if not failures else 'fail'
    res['failures'] = failures
    return res


def main():
    a = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    a.add_argument('--mz', required=True)
    a.add_argument('--seed', type=int, default=0)
    a.add_argument('--count', type=int, default=200)
    a.add_argument('-j', type=int, default=3)
    a.add_argument('--timeout', type=float, default=60)
    a.add_argument('--output', type=Path, required=True)
    a.add_argument('--print', action='store_true', help='print the Nanz and C programs of --seed and exit')
    o = a.parse_args()
    o.output.mkdir(parents=True, exist_ok=True)
    if o.print:
        g = Gen(o.seed); g.program(); w = g.expected()
        print(render(g, 'nanz', w)); print(render(g, 'c', w))
        return 0
    mz = str(Path(o.mz).resolve())
    with concurrent.futures.ThreadPoolExecutor(max_workers=o.j) as pool:
        results = list(pool.map(lambda s: fuzz_one(s, mz, o.timeout, o.output), range(o.seed, o.seed + o.count)))
    (o.output / 'results.json').write_text(json.dumps(results, indent=1) + '\n')
    by = {}
    for r in results:
        by[r['status']] = by.get(r['status'], 0) + 1
    for k, v in sorted(by.items()):
        print(f"{k}: {v}")
    for r in results:
        if r['status'] != 'pass':
            print(f"seed {r['seed']}: {r['status']}: {r.get('failures')}")
    print(f"folded addresses (arr+K / tab+K) in passing products: {sum(r['folds'] for r in results)}, "
          f"seeds with a fold: {sum(1 for r in results if r['folds'])}; "
          f"early exits folded into a bound: {sum(r['exitb'] for r in results)}")
    print(f"Passing seeds: {by.get('pass', 0)}/{len(results)} (C and Nanz, default and --Osize each)")
    return 0 if by.get('pass', 0) == len(results) else 1


if __name__ == '__main__':
    sys.exit(main())
