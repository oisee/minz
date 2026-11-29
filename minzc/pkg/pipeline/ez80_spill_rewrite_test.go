package pipeline

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/mir2"
)

// spillPressureSource keeps more 16-bit values live through a loop than the
// eZ80 has pairs, so the first solve gives some of them memory homes, and
// calls a function in the loop so that homes live across a call.
const spillPressureSource = `unsigned short tab[8] = {3, 1, 4, 1, 5, 9, 2, 6};
unsigned short mix(unsigned short x) { return (x << 1) ^ (x >> 3); }
unsigned short pressure(unsigned short n, unsigned short seed) {
    unsigned short a = seed, b = seed + 1, c = seed + 2, d = seed + 3;
    unsigned short e = seed ^ 5, f = seed ^ 9, g = 7, h = 11, i;
    for (i = 0; i < n; i++) {
        a += tab[i & 7] + h;
        b ^= a + g;
        c += b >> 2;
        d = d + c + (i & 3);
        e ^= d << 1;
        f += mix(e) + a;
        g += f & 15;
        h ^= g + b;
    }
    return a + b + c + d + e + f + g + h;
}
`

func spillPressureRef(n, seed int) int {
	tab := []int{3, 1, 4, 1, 5, 9, 2, 6}
	m := func(x int) int { return x & 0xFFFF }
	mix := func(x int) int { return m(x<<1 ^ x>>3) }
	a, b, c, d := seed, m(seed+1), m(seed+2), m(seed+3)
	e, f, g, h := seed^5, seed^9, 7, 11
	for i := 0; i < n; i++ {
		a = m(a + tab[i&7] + h)
		b ^= m(a + g)
		c = m(c + b>>2)
		d = m(d + c + i&3)
		e ^= m(d << 1)
		f = m(f + mix(e) + a)
		g = m(g + f&15)
		h ^= m(g + b)
	}
	return m(a + b + c + d + e + f + g + h)
}

// TestEZ80SpillRewrite checks the spill rewrite (W39 stage 2) three ways:
// the rewritten values pass VerifySpillRewrite (the pipeline refuses the
// product otherwise), the MIR VM computes the same
// results on it as on the module allocated without the rewrite, and the eZ80
// product runs the asserts with poisoned registers.
func TestEZ80SpillRewrite(t *testing.T) {
	var b strings.Builder
	b.WriteString(spillPressureSource)
	cases := []struct{ n, seed int }{{0, 0}, {1, 3}, {7, 100}, {40, 65000}, {300, 12345}}
	for _, c := range cases {
		fmt.Fprintf(&b, "// assert pressure(%d, %d) == %d\n", c.n, c.seed, spillPressureRef(c.n, c.seed))
	}
	src := b.String()
	memMoves := 0
	compile := func(rewrite string) *mir2.Module {
		t.Setenv("MZ_W39_SPILLRW", rewrite)
		hm, err := c89.CompileWithOpts(src, "spill_rewrite.c", c89.CompileOpts{NoLibc: true, PointerBits: 24})
		if err != nil {
			t.Fatal(err)
		}
		opt := DefaultOptions()
		opt.Backend, opt.AssertMode = "ez80", "none"
		s, err := CompileHIRSteps(hm, opt)
		if err != nil {
			t.Fatal(err)
		}
		if rewrite == "1" {
			for _, f := range s.MIR2Module.Funcs {
				for _, bl := range f.Blocks {
					for _, x := range bl.Insts {
						if x.Op == mir2.OpMove && (s.Allocation.Locs[x.Dst].Kind == mir2.LocMem || s.Allocation.Locs[x.Src[0]].Kind == mir2.LocMem) {
							memMoves++
						}
					}
				}
			}
		}
		return s.MIR2Module
	}
	plain := compile("0")
	for _, cfg := range []struct{ perUse, rounds string }{{"0", "1"}, {"1", "1"}, {"0", "4"}, {"1", "4"}} {
		t.Setenv("MZ_W39_SPILLPERUSE", cfg.perUse)
		t.Setenv("MZ_W39_SPILLROUNDS", cfg.rounds)
		memMoves = 0
		rewritten := compile("1")
		checkSpillRewriteVM(t, plain, rewritten, cases, memMoves)
	}
	t.Setenv("MZ_W39_SPILLRW", "1")
	runEZ80Native(t, "spill_rewrite.c", src)
}

func checkSpillRewriteVM(t *testing.T, plain, rewritten *mir2.Module, cases []struct{ n, seed int }, memMoves int) {
	t.Helper()
	if memMoves == 0 {
		t.Fatalf("no store or reload of a memory home in the rewritten module")
	}
	for _, c := range cases {
		want := spillPressureRef(c.n, c.seed)
		for name, m := range map[string]*mir2.Module{"plain": plain, "rewritten": rewritten} {
			got, err := mir2.NewVM(m).Call("pressure", []mir2.Value{{I: int64(c.n)}, {I: int64(c.seed)}})
			if err != nil {
				t.Fatalf("%s VM: %v", name, err)
			}
			if len(got) != 1 || int(got[0].I&0xFFFF) != want {
				t.Fatalf("%s VM: pressure(%d, %d) = %v, want %d", name, c.n, c.seed, got, want)
			}
		}
	}
}
