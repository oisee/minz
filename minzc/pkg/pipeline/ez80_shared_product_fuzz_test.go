package pipeline

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
)

// Shared 16 x 16 products on eZ80 (shareADLWordProducts, adl_wide_mul.go;
// genADLWideMulLow, z80codegen_mlt_wide_low.go): a window of a widening
// product, (a as i32 * b as i32 >> k) as i16, and the wrapping word product
// of the same two values, u16(a) * u16(b), computed by one instruction that
// returns both. These random straight-line functions put such pairs in
// either order, with the operands swapped, other statements and a call
// between them, other windows (signed, unsigned, k = 6..16) and many live
// words around them, so both results and the values live across land in
// every home the allocator uses. Each function is evaluated on the host
// and asserted on the emulator, default and --Osize; the default build
// must share at least one product per seed.
//
// MZ_SHAREDMUL_SEEDS=N runs N seeds (default 8).

type sharedMulGen struct {
	r     *rand.Rand
	nv    int
	lines []string
	ops   []func(v []int64)
}

func (g *sharedMulGen) other(not ...int) int {
	for {
		j := g.r.Intn(g.nv)
		ok := true
		for _, x := range not {
			ok = ok && j != x
		}
		if ok {
			return j
		}
	}
}

// window appends v[i] = bits k..k+15 of v[a]*v[b] (sign- or zero-extended).
func (g *sharedMulGen) window(i, a, b, k int, signed bool) {
	if signed {
		g.lines = append(g.lines, fmt.Sprintf("v%d = (v%d as i32 * v%d as i32 >> %d) as i16", i, a, b, k))
		g.ops = append(g.ops, func(v []int64) { v[i] = mulStageWrap16(v[a]*v[b]>>k, true) })
		return
	}
	g.lines = append(g.lines, fmt.Sprintf("v%d = ((u16(v%d) as u32 * u16(v%d) as u32) >> %d) as i16", i, a, b, k))
	g.ops = append(g.ops, func(v []int64) { v[i] = mulStageWrap16((v[a]&0xFFFF)*(v[b]&0xFFFF)>>k, true) })
}

// low appends v[i] = the wrapping word product of v[a] and v[b], masked.
func (g *sharedMulGen) low(i, a, b int) {
	mask := []int64{0xFFFF, 0x3FFF, 0xFF, 0x7FFF}[g.r.Intn(4)]
	if mask == 0xFFFF {
		g.lines = append(g.lines, fmt.Sprintf("v%d = i16(u16(v%d) * u16(v%d))", i, a, b))
	} else {
		g.lines = append(g.lines, fmt.Sprintf("v%d = i16((u16(v%d) * u16(v%d)) & %d)", i, a, b, mask))
	}
	g.ops = append(g.ops, func(v []int64) { v[i] = mulStageWrap16(v[a]*v[b]&mask, true) })
}

func (g *sharedMulGen) filler(not ...int) {
	i := g.other(not...)
	a, b := g.r.Intn(g.nv), g.r.Intn(g.nv)
	if g.r.Intn(2) == 0 {
		g.lines = append(g.lines, fmt.Sprintf("v%d = v%d + v%d", i, a, b))
		g.ops = append(g.ops, func(v []int64) { v[i] = mulStageWrap16(v[a]+v[b], true) })
		return
	}
	g.lines = append(g.lines, fmt.Sprintf("v%d = v%d - v%d", i, a, b))
	g.ops = append(g.ops, func(v []int64) { v[i] = mulStageWrap16(v[a]-v[b], true) })
}

// pair appends a window and a low product of the same operands.
func (g *sharedMulGen) pair() {
	a := g.r.Intn(g.nv)
	b := g.other(a)
	k := []int{8, 9, 12, 14, 15, 16}[g.r.Intn(6)]
	signed := g.r.Intn(4) != 0
	hi := g.other(a, b)
	lo := g.other(a, b, hi)
	x, y := a, b
	if g.r.Intn(2) == 0 {
		x, y = b, a
	}
	between := func() {
		for n := g.r.Intn(3); n > 0; n-- {
			if g.r.Intn(4) == 0 {
				// Redefine an operand: the two products then read different
				// values and must not be merged.
				g.filler(hi, lo)
			} else {
				g.filler(a, b, hi, lo)
			}
		}
	}
	if g.r.Intn(3) == 0 {
		g.low(lo, x, y)
		between()
		g.window(hi, a, b, k, signed)
	} else {
		g.window(hi, a, b, k, signed)
		between()
		g.low(lo, x, y)
	}
}

func TestEZ80SharedWordProducts(t *testing.T) {
	seeds := 8
	if s, err := strconv.Atoi(os.Getenv("MZ_SHAREDMUL_SEEDS")); err == nil && s > 0 {
		seeds = s
	}
	for seed := 0; seed < seeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)*104729 + 7))
		var src strings.Builder
		src.WriteString("global sink: i16 = 0\nfun touch(x: i16) -> void {\n    sink = sink + x\n}\n")
		for fn := 0; fn < 10; fn++ {
			g := &sharedMulGen{r: r, nv: 6 + r.Intn(5)}
			fmt.Fprintf(&src, "fun f%d(p0: i16, p1: i16, p2: i16, p3: i16) -> i16 {\n", fn)
			init := make([]func(p []int64) int64, g.nv)
			for j := 0; j < g.nv; j++ {
				pa, pb, k := r.Intn(4), r.Intn(4), int64(r.Intn(2000)-1000)
				fmt.Fprintf(&src, "    var v%d: i16 = p%d + p%d + (%d as i16)\n", j, pa, pb, k)
				init[j] = func(p []int64) int64 { return mulStageWrap16(p[pa]+p[pb]+k, true) }
			}
			n := 2 + r.Intn(4)
			callAt := -1
			if r.Intn(2) == 0 {
				callAt = r.Intn(n)
			}
			for s := 0; s < n; s++ {
				if s == callAt {
					j := r.Intn(g.nv)
					g.lines = append(g.lines, fmt.Sprintf("touch(v%d)", j))
					g.ops = append(g.ops, func([]int64) {})
				}
				switch r.Intn(5) {
				case 0:
					a, b := r.Intn(g.nv), r.Intn(g.nv)
					g.window(g.r.Intn(g.nv), a, b, []int{6, 8, 10, 14, 16}[r.Intn(5)], r.Intn(3) != 0)
				case 1:
					g.filler()
				default:
					g.pair()
				}
			}
			for _, l := range g.lines {
				fmt.Fprintf(&src, "    %s\n", l)
			}
			var ret []string
			for j := 0; j < g.nv; j++ {
				ret = append(ret, fmt.Sprintf("v%d * %d", j, 2*j+1))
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
				for j, x := range v {
					sum += x * int64(2*j+1)
				}
				fmt.Fprintf(&src, "assert f%d(%s) == %d\n", fn, strings.Join(args, ", "), mulStageWrap16(sum, true))
			}
		}
		name := fmt.Sprintf("sharedmul%d.nanz", seed)
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) {
			runEZ80Native(t, name, src.String())
			hm, err := nanz.ParseWithOpts(src.String(), name, nanz.ParseOpts{PointerBits: 24})
			if err != nil {
				t.Fatal(err)
			}
			hm.AssertStats = &hir.AssertStats{}
			opt := DefaultOptions()
			opt.Backend, opt.AssertMode = "ez80", "none"
			steps, err := CompileHIRSteps(hm, opt)
			if err != nil {
				t.Fatal(err)
			}
			if c := strings.Count(steps.Assembly, ", low word → "); c == 0 {
				t.Errorf("no product shared")
			} else {
				t.Logf("%d products shared", c)
			}
		})
	}
}
