package pipeline

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/z80asm"
)

// markHits runs fn of s and returns, per marker name, the cycles (from fn's
// first instruction) of each of its executions.
func markHits(t *testing.T, s Steps, fn string, names ...string) map[string][]int {
	t.Helper()
	r, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\n" + s.Assembly)
	if err != nil || len(r.Errors) > 0 {
		t.Fatalf("assemble: %v %v", err, r.Errors)
	}
	at := map[int]string{}
	for _, name := range names {
		found := false
		for sym, pc := range r.Symbols {
			if strings.HasSuffix(sym, ".mark_"+name) || sym == "mark_"+name {
				at[int(pc)] = name
				found = true
			}
		}
		if !found {
			t.Fatalf("no marker %s", name)
		}
	}
	platform := emulator.NewRemogattoZ80WithScreen()
	platform.SetROMEnd(0)
	z := platform.RemogattoZ80
	z.SetSMCTracker(nil)
	if err := z.LoadMemory(0x8000, r.Binary); err != nil {
		t.Fatal(err)
	}
	z.SetSP(0xF000)
	z.SetMemory(0xF000, 0x00)
	z.SetMemory(0xF001, 0xC0)
	z.SetPC(uint16(r.Symbols[fn]))
	start := z.GetCycles()
	out := map[string][]int{}
	for i := 0; z.GetPC() != 0xC000 || z.GetSP() != 0xF002; i++ {
		if i > 2000000 {
			t.Fatalf("%s did not return", fn)
		}
		if name, ok := at[int(z.GetPC())]; ok {
			out[name] = append(out[name], z.GetCycles()-start)
		}
		z.Step()
	}
	return out
}

// TestWeaveBeeperExample: the acceptance example compiles with both OUTs
// proved at 21 and 133 T into scanline(), 224 T per line, the inner loop
// unrolled.
func TestWeaveBeeperExample(t *testing.T) {
	s, err := exactCompile(t, exampleSource(t, "exact_weave_beeper.nanz"))
	if err != nil {
		t.Fatal(err)
	}
	timed := s.Timed["scanline"]
	if len(timed) != 2 || timed[0].T != 21 || timed[1].T != 133 {
		t.Fatalf("timed: %+v", timed)
	}
	c := exactCost(t, s, "scanline")
	if len(c.Loops) != 0 || len(c.Timed) != 2 {
		t.Fatalf("scanline: loops %+v, timed %+v", c.Loops, c.Timed)
	}
	st := exactCost(t, s, "stripes")
	if it := st.Loops; len(it) != 1 || it[0].Iter[0] == nil || it[0].Iter[1] == nil || *it[0].Iter[0] != 224 || *it[0].Iter[1] != 224 {
		t.Fatalf("stripes loops: %+v", st.Loops)
	}
	if !strings.Contains(s.Assembly, "; timed: exact.nanz:40 @at(133): OUT ($FE),A starts at 133 T (woven)") {
		t.Fatalf("no timed annotation:\n%s", s.Assembly)
	}
}

// TestWeaveLoopRegion: @at inside an @exact(N) loop. Both anchors keep
// their time in every iteration (measured on the emulator), every iteration
// takes N, and the background (an unrolled constant loop) is correct.
func TestWeaveLoopRegion(t *testing.T) {
	src := `global cur: u8 = 3
global tab: [u8; 4] = [0, 0, 0, 0]

@exact
fun lines() {
  @exact(500) for i in 0..5 {
    @at(40) @mark("a") asm z80 { LD A, (cur) / OUT (0xFE), A }
    for k in 0..4 { tab[k] = tab[k] + 1 }
    @at(340) @mark("b") asm z80 { LD A, (cur) / XOR 0x10 / OUT (0xFE), A }
  }
}

fun main() { lines() }
`
	s, err := exactCompile(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Timed["lines"]) != 2 {
		t.Fatalf("timed: %+v", s.Timed)
	}
	hits := markHits(t, s, "lines", "a", "b")
	a, b := hits["a"], hits["b"]
	if len(a) != 5 || len(b) != 5 {
		t.Fatalf("hits %v", hits)
	}
	for i := range a {
		if b[i]-a[i] != 300 || i > 0 && a[i]-a[i-1] != 500 {
			t.Fatalf("iteration %d: a at %d, b at %d (%v)", i, a[i], b[i], hits)
		}
	}
	// The background ran five times on every byte.
	r, _ := z80asm.NewAssembler().AssembleString("ORG 0x8000\n" + s.Assembly)
	platform := emulator.NewRemogattoZ80WithScreen()
	platform.SetROMEnd(0)
	z := platform.RemogattoZ80
	z.SetSMCTracker(nil)
	_ = z.LoadMemory(0x8000, r.Binary)
	z.SetSP(0xF000)
	z.SetMemory(0xF000, 0x00)
	z.SetMemory(0xF001, 0xC0)
	z.SetPC(uint16(r.Symbols["lines"]))
	for i := 0; z.GetPC() != 0xC000; i++ {
		if i > 100000 {
			t.Fatal("no return")
		}
		z.Step()
	}
	for k := 0; k < 4; k++ {
		if v := z.GetMemory(uint16(r.Symbols["tab"] + k)); v != 5 {
			t.Fatalf("tab[%d] = %d, want 5\n%s", k, v, s.Assembly)
		}
	}
}

// TestWeaveRefusals: what cannot be woven is refused with a reason.
func TestWeaveRefusals(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"outside an exact function", "fun main() {\n  @at(4) asm z80 { OUT (0xFE), A }\n}\n",
			"exact.nanz:2: @at needs an @exact function"},
		{"declaration", "@exact\nfun f() {\n  @at(4) var x: u8 = 1\n}\nfun main() { f() }\n",
			"@at times a statement with an effect"},
		{"window before the dependencies", "global col: u8 = 1\n@exact\nfun f() {\n  @at(5) asm z80 { LD A, (col) / OUT (0xFE), A }\n}\nfun main() { f() }\n",
			"exact.nanz:4 @at(5): its anchor OUT ($FE),A at f+3 can start at 13 T or later"},
		{"loop left", "global t: [u8; 100]\nglobal col: u8 = 1\n@exact\nfun f() {\n  for k in 0..80 { t[k] = 1 }\n  @at(400..100000) asm z80 { LD A, (col) / OUT (0xFE), A }\n}\nfun main() { f() }\n",
			"a loop remains in the woven body"},
		{"no effect to time", "global col: u8 = 1\n@exact\nfun f() {\n  @at(4) asm z80 { LD A, (col) }\n}\nfun main() { f() }\n",
			"has no port access and no memory store to time"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := exactCompile(t, c.src)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}
