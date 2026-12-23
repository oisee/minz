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
	if timed[1].After == nil || timed[1].After.Mark != "tone" || timed[1].After.Dist != 112 {
		t.Fatalf("edge: %+v", timed[1].After)
	}
	if !strings.Contains(s.Assembly, "; timed: exact.nanz:42 @after(tone, 112): OUT ($FE),A starts at 133 T, 112 T after tone (woven)") {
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

// TestWeaveAfter: @after(NAME, N) times a statement relative to another
// timed statement of the same region (feasible, with and without @at, in a
// loop region and with a range), and refuses an unreachable distance and an
// unknown name with the statements and distances involved.
func TestWeaveAfter(t *testing.T) {
	src := `global cur: u8 = 3
global tab: [u8; 4] = [0, 0, 0, 0]

@exact
fun lines() {
  @exact(600) for i in 0..3 {
    @at(40) @mark("a") asm z80 { LD A, (cur) / OUT (0xFE), A }
    for k in 0..4 { tab[k] = tab[k] + 1 }
    @after(a, 300) @mark("b") asm z80 { LD A, (cur) / XOR 0x10 / OUT (0xFE), A }
    @at(400..450) @after(b, 60..70) @mark("c") asm z80 { LD A, (cur) / OUT (0xFE), A }
  }
}

fun main() { lines() }
`
	s, err := exactCompile(t, src)
	if err != nil {
		t.Fatal(err)
	}
	hits := markHits(t, s, "lines", "a", "b", "c")
	a, b, c := hits["a"], hits["b"], hits["c"]
	if len(a) != 3 || len(b) != 3 || len(c) != 3 {
		t.Fatalf("hits %v", hits)
	}
	for i := range a {
		if b[i]-a[i] != 300 || c[i]-b[i] < 60 || c[i]-b[i] > 70 || c[i]-a[i] < 360 || c[i]-a[i] > 410 {
			t.Fatalf("iteration %d: %v", i, hits)
		}
	}
	timed := s.Timed["lines"]
	if len(timed) != 3 || timed[1].After == nil || timed[1].After.Dist != 300 || timed[2].After == nil || timed[2].After.Of != "exact.nanz:9" {
		t.Fatalf("timed: %+v", timed)
	}
	cases := []struct{ name, src, want string }{
		{"too close", "global col: u8 = 1\n@exact\nfun f() {\n  @at(20) @mark(\"p\") asm z80 { LD A, (col) / OUT (0xFE), A }\n  col = col + 1\n  @after(p, 12) asm z80 { LD A, (col) / OUT (0xFE), A }\n}\nfun main() { f() }\n",
			"exact.nanz:6 @after(p, 12): its anchor OUT ($FE),A at f+"},
		{"too close, distance", "global col: u8 = 1\n@exact\nfun f() {\n  @at(20) @mark(\"p\") asm z80 { LD A, (col) / OUT (0xFE), A }\n  col = col + 1\n  @after(p, 12) asm z80 { LD A, (col) / OUT (0xFE), A }\n}\nfun main() { f() }\n",
			"must start 12 T after the anchor OUT ($FE),A at f+3 of exact.nanz:4; its dependencies and windows allow 58 T or more"},
		{"too far for @exact(N)", "global col: u8 = 1\n@exact(100)\nfun f() {\n  @at(20) @mark(\"p\") asm z80 { LD A, (col) / OUT (0xFE), A }\n  @after(p, 200) asm z80 { LD A, (col) / OUT (0xFE), A }\n}\nfun main() { f() }\n",
			"its dependencies and windows allow 24..59 T"},
		{"unknown name", "global col: u8 = 1\n@exact\nfun f() {\n  @at(20) @mark(\"p\") asm z80 { LD A, (col) / OUT (0xFE), A }\n  @after(q, 30) asm z80 { LD A, (col) / OUT (0xFE), A }\n}\nfun main() { f() }\n",
			"exact.nanz:5 @after(q, 30): no timed statement of this exact region carries @mark(\"q\")"},
		{"untimed mark", "global col: u8 = 1\n@exact\nfun f() {\n  @mark(\"p\")\n  col = 2\n  @at(10) asm z80 { LD A, (col) / OUT (0xFE), A }\n  @after(p, 30) asm z80 { LD A, (col) / OUT (0xFE), A }\n}\nfun main() { f() }\n",
			"is on a statement that is not timed in this region"},
		{"self", "global col: u8 = 1\n@exact\nfun f() {\n  @after(p, 30) @mark(\"p\") asm z80 { LD A, (col) / OUT (0xFE), A }\n}\nfun main() { f() }\n",
			"a statement cannot follow itself"},
		{"outside an exact function", "fun main() {\n  @after(p, 4) asm z80 { OUT (0xFE), A }\n}\n",
			"exact.nanz:2: @after needs an @exact function"},
		{"malformed", "@exact\nfun f() {\n  @after(4) asm z80 { OUT (0xFE), A }\n}\nfun main() { f() }\n",
			"expected @after(NAME, N) or @after(NAME, LO..HI)"},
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
