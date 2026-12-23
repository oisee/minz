package pipeline

import (
	"strconv"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/z80asm"
)

// runMarks calls fn of s on the emulator and returns, per marker name, the
// cycles (from fn's first instruction) of each of its executions, and a
// reader of memory at a symbol plus an offset after fn returned.
func runMarks(t *testing.T, s Steps, fn string, names ...string) (map[string][]int, func(sym string, off int) byte) {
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
		if i > 5000000 {
			t.Fatalf("%s did not return", fn)
		}
		if name, ok := at[int(z.GetPC())]; ok {
			out[name] = append(out[name], z.GetCycles()-start)
		}
		z.Step()
	}
	out["return"] = []int{z.GetCycles() - start}
	return out, func(sym string, off int) byte {
		addr, ok := r.Symbols[sym]
		if !ok {
			t.Fatalf("no symbol %s", sym)
		}
		return z.GetMemory(uint16(int(addr) + off))
	}
}

const backgroundTableSrc = `global tab: [u8; 40]
global sum: u8 = 0
global finished: u8 = 0
global col: u8 = 1

@background
fun job() {
  var s: u8 = 0
  for i in 0..40 {
    var v: u8 = i + i + i
    tab[i] = v
    s = s + v
  }
  sum = s
  finished = 1
}

@exact @weave(job)
fun frame() {
  @exact(400) for i in 0..100 {
    @mark("line") asm z80 { LD A, (col) / OUT (0xFE), A }
  }
}

fun main() { frame() }
`

// TestBackgroundCoroutine: a @background job with a loop runs, resumed
// from the padding of an @exact(N) loop, as a coroutine: every chunk and
// every resume costs the same, the woven loop keeps exactly N T per
// iteration, and the job's result is right when the frame ends.
func TestBackgroundCoroutine(t *testing.T) {
	s, err := exactCompile(t, backgroundTableSrc)
	if err != nil {
		t.Fatal(err)
	}
	bg := s.Background["job"]
	if bg == nil || len(bg.Chunks) < 3 || bg.Resume != bg.Chunk+35 || bg.ResumeFunc != "job__resume" {
		t.Fatalf("background: %+v\n%s", bg, s.Assembly)
	}
	for _, name := range bg.Chunks {
		if c := exactCost(t, s, name); c.Max == nil || c.Min != *c.Max || c.Min != bg.Chunk {
			t.Fatalf("chunk %s: %d..%v, want %d", name, c.Min, c.Max, bg.Chunk)
		}
	}
	if c := exactCost(t, s, "job__resume"); c.Max == nil || c.Min != *c.Max || c.Min+17 != bg.Resume {
		t.Fatalf("job__resume: %d..%v (%v)", c.Min, c.Max, c.Reasons)
	}
	if c := exactCost(t, s, "job"); c.Background == nil {
		t.Fatal("no background entry in the cost report")
	}
	if !strings.Contains(s.Assembly, "    CALL job__resume") || !strings.Contains(s.Assembly, "; background: ") {
		t.Fatalf("no resume in the woven function:\n%s", s.Assembly)
	}
	hits, mem := runMarks(t, s, "frame", "line")
	lines := hits["line"]
	if len(lines) != 100 {
		t.Fatalf("%d lines", len(lines))
	}
	for i := 1; i < len(lines); i++ {
		if lines[i]-lines[i-1] != 400 {
			t.Fatalf("line %d after %d T", i, lines[i]-lines[i-1])
		}
	}
	want := 0
	for i := 0; i < 40; i++ {
		v := byte(3 * i)
		if got := mem("tab", i); got != v {
			t.Fatalf("tab[%d] = %d, want %d", i, got, v)
		}
		want += int(v)
	}
	if mem("sum", 0) != byte(want) || mem("finished", 0) != 1 {
		t.Fatalf("sum %d (want %d), finished %d", mem("sum", 0), byte(want), mem("finished", 0))
	}
}

// TestBackgroundSplitsChunks: with @background(N) the compiler cuts the
// job finer (inside a loop iteration) so every resume costs N; the result
// is the same.
func TestBackgroundSplitsChunks(t *testing.T) {
	src := strings.Replace(backgroundTableSrc, "@background\n", "@background(120)\n", 1)
	src = strings.Replace(src, "@exact(400)", "@exact(300)", 1)
	src = strings.Replace(src, "0..100 {", "0..200 {", 1)
	s, err := exactCompile(t, src)
	if err != nil {
		t.Fatal(err)
	}
	bg := s.Background["job"]
	if bg == nil || bg.Resume != 120 || len(bg.Chunks) < 5 {
		t.Fatalf("background: %+v", bg)
	}
	hits, mem := runMarks(t, s, "frame", "line")
	lines := hits["line"]
	for i := 1; i < len(lines); i++ {
		if lines[i]-lines[i-1] != 300 {
			t.Fatalf("line %d after %d T", i, lines[i]-lines[i-1])
		}
	}
	want := byte(0)
	for i := 0; i < 40; i++ {
		v := byte(3 * i)
		if got := mem("tab", i); got != v {
			t.Fatalf("tab[%d] = %d, want %d", i, got, v)
		}
		want += v
	}
	if mem("sum", 0) != want || mem("finished", 0) != 1 {
		t.Fatalf("sum %d (want %d), finished %d", mem("sum", 0), want, mem("finished", 0))
	}
}

// TestBackgroundRefusals: what cannot run as a coroutine is refused.
func TestBackgroundRefusals(t *testing.T) {
	frame := "\n@exact @weave(job)\nfun frame() {\n  @exact(400) for i in 0..10 {\n    asm z80 { LD A, (col) / OUT (0xFE), A }\n  }\n}\nfun main() { frame() }\n"
	head := "global col: u8 = 1\nglobal g: u8 = 0\n"
	cases := []struct{ name, src, want string }{
		{"call", head + "fun helper() { g = g + 1 }\n@background\nfun job() {\n  for i in 0..9 { helper() }\n}\n" + frame,
			"calls no functions"},
		{"port", head + "@background\nfun job() {\n  asm z80 { OUT (0xFE), A }\n}\n" + frame,
			"accesses a port"},
		{"parameters", head + "@background\nfun job(x: u8) { g = x }\n" + frame,
			"@background needs a function with no parameters and no result"},
		{"not background", head + "fun job() { g = 1 }\n" + frame,
			"@weave(job): job is not a @background function"},
		{"alternate set in the woven function", head + "@background\nfun job() { g = 1 }\n@exact @weave(job)\nfun frame() {\n  asm z80 { EXX / EXX }\n}\nfun main() { frame() }\n",
			"the background job keeps its registers in the alternate set"},
		{"too short", head + "@background(60)\nfun job() { g = 1 }\n" + frame,
			"@background(60): one resume needs"},
		{"called directly", head + "@background\nfun job() { g = 1 }\n@exact @weave(job)\nfun frame() { delay(400) }\nfun main() { job()\n frame() }\n",
			"job: @background: main calls it"},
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

// TestBackgroundConditionalReturn: a job whose loop is its last statement
// (the compiler leaves it by RET cc) yields to __done from there.
func TestBackgroundConditionalReturn(t *testing.T) {
	src := `global tab: [u8; 30]
global col: u8 = 1

@background
fun job() {
  for i in 0..30 {
    tab[i] = i + 7
  }
}

@exact @weave(job)
fun frame() {
  @exact(400) for i in 0..60 {
    @mark("line") asm z80 { LD A, (col) / OUT (0xFE), A }
  }
}

fun main() { frame() }
`
	s, err := exactCompile(t, src)
	if err != nil {
		t.Fatal(err)
	}
	hits, mem := runMarks(t, s, "frame", "line")
	for i := 1; i < len(hits["line"]); i++ {
		if d := hits["line"][i] - hits["line"][i-1]; d != 400 {
			t.Fatalf("line %d after %d T", i, d)
		}
	}
	for i := 0; i < 30; i++ {
		if got := mem("tab", i); got != byte(i+7) {
			t.Fatalf("tab[%d] = %d\n%s", i, got, s.Assembly)
		}
	}
}

// TestCostof: costof(f) is f's exact cost on the final image; the clock of
// the example counts it per call. Uses that would make f's cost depend on
// itself, and functions that are not exact, are refused.
func TestCostof(t *testing.T) {
	s, err := exactCompile(t, exampleSource(t, "exact_costof.nanz"))
	if err != nil {
		t.Fatal(err)
	}
	c := exactCost(t, s, "step")
	if c.Exact == nil || s.Exact["step"] != *c.Exact {
		t.Fatalf("step: %+v", c)
	}
	if !strings.Contains(s.Assembly, "costof__step    EQU  "+strconv.FormatInt(*c.Exact, 10)+" ;") {
		t.Fatalf("no costof value %d:\n%s", *c.Exact, s.Assembly)
	}
	_, mem := runMarks(t, s, "main")
	clock := int(mem("clock", 0)) | int(mem("clock", 1))<<8
	if clock != 20*(int(*c.Exact)+17) {
		t.Fatalf("clock = %d, want %d", clock, 20*(*c.Exact+17))
	}
	cases := []struct{ name, src, want string }{
		{"not exact", "global c: u16 = 0\nfun f() { c = 1 }\nfun main() { f()\n c = costof(f) }\n",
			"main: costof(f): f is not an @exact function"},
		{"itself", "global c: u16 = 0\n@exact\nfun f() { c = costof(f) }\nfun main() { f() }\n",
			"f: costof(f) is used in itself"},
		{"a callee", "global c: u16 = 0\nfun g() { c = costof(f) }\n@exact\nfun f() { g() }\nfun main() { f() }\n",
			"g: costof(f) is used in g, which f calls"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := exactCompile(t, tc.src)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// TestSlicesExact: with @slices(exact N) every call of the sliced function
// takes exactly N T on the emulator, the last (short) call of a pass and
// both arms of the body's branch included; the loop's result is that of
// the unsliced loop.
func TestSlicesExact(t *testing.T) {
	src := exampleSource(t, "exact_slices.nanz")
	s, err := exactCompile(t, src)
	if err != nil {
		t.Fatal(err)
	}
	c := exactCost(t, s, "scan")
	if c.Exact == nil || *c.Exact != 1500 || c.Slices == nil || c.Slices.Min != 1500 || c.Slices.Max != 1500 || c.Slices.K < 2 {
		t.Fatalf("scan: %+v %+v", c, c.Slices)
	}
	k := c.Slices.K
	r, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\n" + s.Assembly)
	if err != nil || len(r.Errors) > 0 {
		t.Fatalf("assemble: %v %v", err, r.Errors)
	}
	platform := emulator.NewRemogattoZ80WithScreen()
	platform.SetROMEnd(0)
	z := platform.RemogattoZ80
	z.SetSMCTracker(nil)
	_ = z.LoadMemory(0x8000, r.Binary)
	z.SetSP(0xF000)
	z.SetMemory(0xF000, 0x00)
	z.SetMemory(0xF001, 0xC0)
	z.SetPC(uint16(r.Symbols["main"]))
	scan := uint16(r.Symbols["scan"])
	var costs []int
	for i := 0; z.GetPC() != 0xC000; i++ {
		if i > 2000000 {
			t.Fatal("main did not return")
		}
		if z.GetPC() != scan {
			z.Step()
			continue
		}
		sp := z.GetSP()
		ret := uint16(z.GetMemory(sp)) | uint16(z.GetMemory(sp+1))<<8
		start := z.GetCycles()
		for z.GetPC() != ret || z.GetSP() != sp+2 {
			z.Step()
		}
		costs = append(costs, z.GetCycles()-start)
	}
	calls := (37 + int(k) - 1) / int(k)
	if len(costs) != calls {
		t.Fatalf("%d calls, want %d (k = %d)", len(costs), calls, k)
	}
	for i, c := range costs {
		if c != 1500 {
			t.Fatalf("call %d took %d T (%v)", i, c, costs)
		}
	}
	buf := []int{3, 140, 7, 200, 99, 101, 0, 255, 17, 120, 64, 65, 66, 180, 2, 9, 230, 111, 50, 51, 52, 53, 54, 210, 1, 77, 88, 199, 13, 14, 150, 160, 170, 8, 4, 6, 250}
	acc := 0
	for i, v := range buf {
		if v > 100 {
			acc += v
		}
		if got := z.GetMemory(uint16(r.Symbols["buf"] + i)); int(got) != v>>1 {
			t.Fatalf("buf[%d] = %d, want %d", i, got, v>>1)
		}
	}
	got := int(z.GetMemory(uint16(r.Symbols["acc"]))) | int(z.GetMemory(uint16(r.Symbols["acc"]+1)))<<8
	if got != acc&0xffff {
		t.Fatalf("acc = %d, want %d", got, acc)
	}
	// Over the budget for even one iteration: refused like @slices(N).
	_, err = exactCompile(t, strings.Replace(src, "@slices(exact 1500)", "@slices(exact 100)", 1))
	if err == nil || !strings.Contains(err.Error(), "one iteration costs up to") {
		t.Fatalf("got %v", err)
	}
}

// TestWeaveCalleeAltSet: the alternate set must stay free in every function
// a woven function reaches, not only in its own code. A callee (direct or
// through another callee) with EX AF,AF' or EXX is refused and named; a
// clean callee is accepted and the job still runs.
func TestWeaveCalleeAltSet(t *testing.T) {
	src := func(helper string) string {
		return `global col: u8 = 1
global g: u8 = 0
global tab: [u8; 8]

@background
fun job() {
  for i in 0..8 { tab[i] = i + 1 }
}

@exact
fun border() {
  ` + helper + `
}

fun outer() {
  g = g + 1
  border()
  g = g + 1
}

@exact @weave(job)
fun frame() {
  @exact(400) for i in 0..30 {
    outer()
  }
}

fun main() { frame() }
`
	}
	for _, c := range []struct{ name, helper, want string }{
		{"EX AF,AF'", "asm z80 { EX AF, AF' / LD A, (col) / OUT (0xFE), A / EX AF, AF' }", "calls border (from outer), which uses EX AF,AF'"},
		{"EXX", "asm z80 { EXX / LD A, (col) / OUT (0xFE), A / EXX }", "calls border (from outer), which uses EXX"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := exactCompile(t, src(c.helper))
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "frame: @weave(job)") {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
	s, err := exactCompile(t, src("asm z80 { LD A, (col) / OUT (0xFE), A }"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.Assembly, "    CALL job__resume") {
		t.Fatalf("no resume:\n%s", s.Assembly)
	}
	_, mem := runMarks(t, s, "frame")
	for i := 0; i < 8; i++ {
		if got := mem("tab", i); got != byte(i+1) {
			t.Fatalf("tab[%d] = %d", i, got)
		}
	}
}
