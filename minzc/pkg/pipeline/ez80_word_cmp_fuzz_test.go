package pipeline

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
)

// Word comparisons on eZ80 (unsigned_bytewise_cmp16.go and the SBC HL,rr
// path): random functions keep many words live (so the operands sit in
// pairs, index registers, spill homes, or are constants), compare two of
// them with every ordering, signed and unsigned, and consume the result as
// a branch, as an early return (a cond_ret, also inside a loop), or as a
// value. A call in the middle forces values into spill homes. Each function
// is evaluated on the host and asserted on the emulator, default and
// --Osize.
//
// MZ_WORDCMP_SEEDS=N runs N seeds (default 6).

type wordCmpGen struct {
	r     *rand.Rand
	nv    int
	void  bool // early returns are `res = v; if c { return }` (void cond_rets)
	lines []string
	// run executes the statements on the host; it returns (ret, true) at
	// an early return.
	ops []func(v []int64) (int64, bool)
}

func (g *wordCmpGen) operand(signed bool) (string, func(v []int64) int64) {
	ty := "u16"
	if signed {
		ty = "i16"
	}
	if g.r.Intn(5) == 0 {
		k := int64(g.r.Intn(65536))
		if g.r.Intn(3) == 0 {
			k = []int64{0, 1, 255, 256, 0x7FFF, 0x8000, 0xFFFF}[g.r.Intn(7)]
		}
		kv := mulStageWrap16(k, signed)
		return fmt.Sprintf("(%d as %s)", kv, ty), func([]int64) int64 { return kv }
	}
	j := g.r.Intn(g.nv)
	if signed {
		return fmt.Sprintf("v%d", j), func(v []int64) int64 { return v[j] }
	}
	return fmt.Sprintf("u16(v%d)", j), func(v []int64) int64 { return v[j] & 0xFFFF }
}

func (g *wordCmpGen) cond() (string, func(v []int64) bool) {
	signed := g.r.Intn(2) == 0
	a, fa := g.operand(signed)
	b, fb := g.operand(signed)
	ops := []string{"<", "<=", ">", ">=", "==", "!="}
	op := ops[g.r.Intn(len(ops))]
	return fmt.Sprintf("%s %s %s", a, op, b), func(v []int64) bool {
		x, y := fa(v), fb(v)
		switch op {
		case "<":
			return x < y
		case "<=":
			return x <= y
		case ">":
			return x > y
		case ">=":
			return x >= y
		case "==":
			return x == y
		}
		return x != y
	}
}

func (g *wordCmpGen) assign() (string, func(v []int64)) {
	i, j, k := g.r.Intn(g.nv), g.r.Intn(g.nv), int64(g.r.Intn(4000)-2000)
	if g.r.Intn(2) == 0 {
		return fmt.Sprintf("v%d = v%d + (%d as i16)", i, j, k), func(v []int64) { v[i] = mulStageWrap16(v[j]+k, true) }
	}
	return fmt.Sprintf("v%d = v%d - v%d", i, j, i), func(v []int64) { v[i] = mulStageWrap16(v[j]-v[i], true) }
}

func (g *wordCmpGen) stmt(retExpr func() (string, func(v []int64) int64)) {
	c, fc := g.cond()
	switch g.r.Intn(4) {
	case 0: // early return: a cond_ret
		if g.void {
			i := g.r.Intn(g.nv)
			g.lines = append(g.lines, fmt.Sprintf("res = v%d", i), fmt.Sprintf("if %s {\n        return\n    }", c))
			g.ops = append(g.ops, func(v []int64) (int64, bool) {
				if fc(v) {
					return v[i], true
				}
				return 0, false
			})
			return
		}
		e, fe := retExpr()
		g.lines = append(g.lines, fmt.Sprintf("if %s {\n        return %s\n    }", c, e))
		g.ops = append(g.ops, func(v []int64) (int64, bool) {
			if fc(v) {
				return fe(v), true
			}
			return 0, false
		})
	case 1: // branch
		s, fs := g.assign()
		g.lines = append(g.lines, fmt.Sprintf("if %s {\n        %s\n    }", c, s))
		g.ops = append(g.ops, func(v []int64) (int64, bool) {
			if fc(v) {
				fs(v)
			}
			return 0, false
		})
	case 2: // value
		i := g.r.Intn(g.nv)
		g.lines = append(g.lines, fmt.Sprintf("v%d = v%d + i16(u8(%s))", i, i, c))
		g.ops = append(g.ops, func(v []int64) (int64, bool) {
			if fc(v) {
				v[i] = mulStageWrap16(v[i]+1, true)
			}
			return 0, false
		})
	default:
		s, fs := g.assign()
		g.lines = append(g.lines, s)
		g.ops = append(g.ops, func(v []int64) (int64, bool) {
			fs(v)
			return 0, false
		})
	}
}

func TestEZ80WordCompareHomes(t *testing.T) {
	seeds := 6
	if s, err := strconv.Atoi(os.Getenv("MZ_WORDCMP_SEEDS")); err == nil && s > 0 {
		seeds = s
	}
	for seed := 0; seed < seeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)*104729 + 31))
		var src strings.Builder
		src.WriteString("global sink: i16 = 0\nglobal res: i16 = 0\nfun touch(x: i16) -> void {\n    sink = sink + x\n}\n")
		for fn := 0; fn < 12; fn++ {
			g := &wordCmpGen{r: r, nv: 3 + r.Intn(7), void: r.Intn(2) == 0}
			name := fmt.Sprintf("f%d", fn)
			if g.void {
				name = fmt.Sprintf("g%d", fn)
				fmt.Fprintf(&src, "fun %s(p0: i16, p1: i16, p2: i16, p3: i16) -> void {\n", name)
			} else {
				fmt.Fprintf(&src, "fun %s(p0: i16, p1: i16, p2: i16, p3: i16) -> i16 {\n", name)
			}
			init := make([]func(p []int64) int64, g.nv)
			for j := 0; j < g.nv; j++ {
				pa, pb, k := r.Intn(4), r.Intn(4), int64(r.Intn(2000)-1000)
				fmt.Fprintf(&src, "    var v%d: i16 = p%d + p%d + (%d as i16)\n", j, pa, pb, k)
				init[j] = func(p []int64) int64 { return mulStageWrap16(p[pa]+p[pb]+k, true) }
			}
			retExpr := func() (string, func(v []int64) int64) {
				i, k := g.r.Intn(g.nv), int64(g.r.Intn(200))
				if g.r.Intn(2) == 0 {
					// A plain value: the early return becomes a cond_ret.
					return fmt.Sprintf("v%d", i), func(v []int64) int64 { return v[i] }
				}
				return fmt.Sprintf("v%d + (%d as i16)", i, k), func(v []int64) int64 { return mulStageWrap16(v[i]+k, true) }
			}
			// A loop whose body ends in an early return keeps a cond_ret
			// at a loop header or in the body, with loop-carried words.
			loop := r.Intn(3) == 0
			n := 2 + r.Intn(5)
			callAt := -1
			if r.Intn(2) == 0 {
				callAt = r.Intn(n)
			}
			body := func() {
				for s := 0; s < n; s++ {
					if s == callAt {
						g.lines = append(g.lines, fmt.Sprintf("touch(v%d)", r.Intn(g.nv)))
						g.ops = append(g.ops, func([]int64) (int64, bool) { return 0, false })
					}
					g.stmt(retExpr)
				}
			}
			body()
			trips := 1
			if loop {
				trips = 1 + r.Intn(4)
			}
			// A void function loops while a word comparison holds; the
			// loop exit is the function's return (a cond_ret at the loop
			// header), and the body's early returns are void cond_rets.
			var hdr string
			var fhdr func(v []int64) bool
			if g.void {
				loop = true
				trips = 1 + r.Intn(4)
				hdr, fhdr = g.cond()
			}
			var ret []string
			for j := 0; j < g.nv; j++ {
				ret = append(ret, fmt.Sprintf("v%d", j))
			}
			sum := strings.Join(ret, " + ")
			switch {
			case g.void:
				fmt.Fprintf(&src, "    res = v0\n    var lc: u8 = 0\n    while %s {\n", hdr)
			case loop:
				fmt.Fprintf(&src, "    var lc: u8 = 0\n    while lc < %d {\n", trips)
			}
			for _, l := range g.lines {
				l = strings.ReplaceAll(l, "\n    ", "\n        ")
				if loop {
					l = strings.ReplaceAll(l, "\n", "\n    ")
					fmt.Fprintf(&src, "        %s\n", l)
				} else {
					fmt.Fprintf(&src, "    %s\n", l)
				}
			}
			switch {
			case g.void:
				fmt.Fprintf(&src, "        res = %s\n        lc = lc + 1\n        if lc >= %d {\n            return\n        }\n    }\n}\n", sum, trips)
				fmt.Fprintf(&src, "fun f%d(p0: i16, p1: i16, p2: i16, p3: i16) -> i16 {\n    %s(p0, p1, p2, p3)\n    return res\n}\n", fn, name)
			case loop:
				fmt.Fprintf(&src, "        lc = lc + 1\n    }\n    return %s\n}\n", sum)
			default:
				fmt.Fprintf(&src, "    return %s\n}\n", sum)
			}
			total := func(v []int64) int64 {
				var t int64
				for _, x := range v {
					t += x
				}
				return mulStageWrap16(t, true)
			}
			for a := 0; a < 5; a++ {
				p := make([]int64, 4)
				var args []string
				for k := range p {
					p[k] = int64(r.Intn(65536) - 32768)
					if r.Intn(4) == 0 {
						p[k] = []int64{-32768, -1, 0, 1, 32767, 255, -256, 128}[r.Intn(8)]
					}
					args = append(args, strconv.FormatInt(p[k], 10))
				}
				v := make([]int64, g.nv)
				for j := range v {
					v[j] = init[j](p)
				}
				var want int64
				if g.void {
					want = v[0]
				trip:
					for lc := 0; ; {
						if !fhdr(v) {
							break
						}
						for _, op := range g.ops {
							if rv, ret := op(v); ret {
								want = rv
								break trip
							}
						}
						want = total(v)
						if lc++; lc >= trips {
							break
						}
					}
				} else {
					done := false
					for trip := 0; trip < trips && !done; trip++ {
						for _, op := range g.ops {
							if rv, ret := op(v); ret {
								want, done = rv, true
								break
							}
						}
					}
					if !done {
						want = total(v)
					}
				}
				fmt.Fprintf(&src, "assert f%d(%s) == %d\n", fn, strings.Join(args, ", "), want)
			}
		}
		if dir := os.Getenv("MZ_WORDCMP_DUMP"); dir != "" {
			if err := os.WriteFile(fmt.Sprintf("%s/wordcmp%d.nanz", dir, seed), []byte(src.String()), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) {
			runEZ80Native(t, fmt.Sprintf("wordcmp%d.nanz", seed), src.String())
		})
	}
}
