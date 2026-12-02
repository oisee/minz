package pipeline

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
)

// Multiply operand staging on eZ80 (z80codegen_mlt.go, z80codegen_mlt_wide.go):
// the MLT word multiplies move their operands into DE and BC with direct
// moves, commuting the operands when that is cheaper. These random
// straight-line functions keep many words live, so the operands of the
// products come from every home the allocator uses (HL, DE, BC, IX, IY,
// spill slots, constants, the same value twice), and a call in the middle
// forces values across it. Each function is evaluated on the host and
// asserted on the emulator, default and --Osize.
//
// MZ_MULSTAGE_SEEDS=N runs N seeds (default 6).

type mulStageGen struct {
	r     *rand.Rand
	nv    int
	lines []string
	ops   []func(v []int64)
}

func mulStageWrap16(x int64, signed bool) int64 {
	x &= 0xFFFF
	if signed && x >= 0x8000 {
		x -= 0x10000
	}
	return x
}

func (g *mulStageGen) operand() (string, func(v []int64) int64) {
	if g.r.Intn(5) == 0 {
		k := int64(g.r.Intn(65536) - 32768)
		if g.r.Intn(3) == 0 {
			k = int64(g.r.Intn(256))
		}
		return fmt.Sprintf("(%d as i16)", k), func([]int64) int64 { return k }
	}
	j := g.r.Intn(g.nv)
	return fmt.Sprintf("v%d", j), func(v []int64) int64 { return v[j] }
}

func (g *mulStageGen) stmt() {
	i := g.r.Intn(g.nv)
	a, fa := g.operand()
	b, fb := g.operand()
	switch g.r.Intn(6) {
	case 0, 1: // 16 x 16 widening product, window k
		k := []int{6, 8, 10, 14, 15, 16}[g.r.Intn(6)]
		g.lines = append(g.lines, fmt.Sprintf("v%d = (%s as i32 * %s as i32 >> %d) as i16", i, a, b, k))
		g.ops = append(g.ops, func(v []int64) { v[i] = mulStageWrap16(fa(v)*fb(v)>>k, true) })
	case 2: // unsigned 16 x 16 window
		k := []int{8, 12, 16}[g.r.Intn(3)]
		g.lines = append(g.lines, fmt.Sprintf("v%d = ((u16(%s) as u32 * u16(%s) as u32) >> %d) as i16", i, a, b, k))
		g.ops = append(g.ops, func(v []int64) {
			v[i] = mulStageWrap16((fa(v)&0xFFFF)*(fb(v)&0xFFFF)>>k, true)
		})
	case 3: // word product modulo 2^16
		g.lines = append(g.lines, fmt.Sprintf("v%d = i16(u16(%s) * u16(%s))", i, a, b))
		g.ops = append(g.ops, func(v []int64) { v[i] = mulStageWrap16(fa(v)*fb(v), true) })
	case 4:
		g.lines = append(g.lines, fmt.Sprintf("v%d = %s + %s", i, a, b))
		g.ops = append(g.ops, func(v []int64) { v[i] = mulStageWrap16(fa(v)+fb(v), true) })
	default:
		g.lines = append(g.lines, fmt.Sprintf("v%d = %s - %s", i, a, b))
		g.ops = append(g.ops, func(v []int64) { v[i] = mulStageWrap16(fa(v)-fb(v), true) })
	}
}

func TestEZ80MulStagingHomes(t *testing.T) {
	seeds := 6
	if s, err := strconv.Atoi(os.Getenv("MZ_MULSTAGE_SEEDS")); err == nil && s > 0 {
		seeds = s
	}
	for seed := 0; seed < seeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)*7919 + 83))
		var src strings.Builder
		src.WriteString("global sink: i16 = 0\nfun touch(x: i16) -> void {\n    sink = sink + x\n}\n")
		for fn := 0; fn < 12; fn++ {
			g := &mulStageGen{r: r, nv: 3 + r.Intn(7)}
			var params []string
			for p := 0; p < 4; p++ {
				params = append(params, fmt.Sprintf("p%d: i16", p))
			}
			fmt.Fprintf(&src, "fun f%d(%s) -> i16 {\n", fn, strings.Join(params, ", "))
			init := make([]func(p []int64) int64, g.nv)
			for j := 0; j < g.nv; j++ {
				pa, pb, k := r.Intn(4), r.Intn(4), int64(r.Intn(2000)-1000)
				fmt.Fprintf(&src, "    var v%d: i16 = p%d + p%d + (%d as i16)\n", j, pa, pb, k)
				init[j] = func(p []int64) int64 { return mulStageWrap16(p[pa]+p[pb]+k, true) }
			}
			n := 3 + r.Intn(6)
			callAt := -1
			if r.Intn(2) == 0 {
				callAt = r.Intn(n)
			}
			for s := 0; s < n; s++ {
				if s == callAt {
					g.lines = append(g.lines, fmt.Sprintf("touch(v%d)", r.Intn(g.nv)))
					g.ops = append(g.ops, func([]int64) {})
				}
				g.stmt()
			}
			for _, l := range g.lines {
				fmt.Fprintf(&src, "    %s\n", l)
			}
			var ret []string
			for j := 0; j < g.nv; j++ {
				ret = append(ret, fmt.Sprintf("v%d", j))
			}
			fmt.Fprintf(&src, "    return %s\n}\n", strings.Join(ret, " + "))
			for a := 0; a < 4; a++ {
				p := make([]int64, 4)
				var args []string
				for k := range p {
					p[k] = int64(r.Intn(65536) - 32768)
					if r.Intn(6) == 0 {
						p[k] = []int64{-32768, -1, 0, 1, 32767, 255, -256}[r.Intn(7)]
					}
					args = append(args, strconv.FormatInt(p[k], 10))
				}
				v := make([]int64, g.nv)
				for j := range v {
					v[j] = init[j](p)
				}
				for _, op := range g.ops {
					op(v)
				}
				var sum int64
				for _, x := range v {
					sum += x
				}
				fmt.Fprintf(&src, "assert f%d(%s) == %d\n", fn, strings.Join(args, ", "), mulStageWrap16(sum, true))
			}
		}
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) {
			runEZ80Native(t, fmt.Sprintf("mulstage%d.nanz", seed), src.String())
		})
	}
}
