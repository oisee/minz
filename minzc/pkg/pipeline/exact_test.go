package pipeline

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/wcet"
	"github.com/minz/minzc/pkg/z80asm"
)

// exactCompile parses and compiles src with the default options.
func exactCompile(t *testing.T, src string) (Steps, error) {
	t.Helper()
	h, err := nanz.Parse(src, "exact.nanz")
	if err != nil {
		return Steps{}, err
	}
	return CompileHIRSteps(h, DefaultOptions())
}

// exactCost returns name's entry of the cost report of s.
func exactCost(t *testing.T, s Steps, name string) wcet.FuncCost {
	t.Helper()
	r, err := CostReport(s)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := r.Function(name)
	if !ok {
		t.Fatalf("%s not in the report\n%s", name, s.Assembly)
	}
	return c
}

// exactRun calls name with A = a (and B = b) on the emulator and returns the
// T-states from its first instruction through its RET.
func exactRun(t *testing.T, s Steps, name string, a, b byte, memory map[uint16]byte) int {
	t.Helper()
	r, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\n" + s.Assembly)
	if err != nil || len(r.Errors) > 0 {
		t.Fatalf("assemble: %v %v", err, r.Errors)
	}
	platform := emulator.NewRemogattoZ80WithScreen()
	platform.SetROMEnd(0)
	z := platform.RemogattoZ80
	z.SetSMCTracker(nil)
	if err := z.LoadMemory(0x8000, r.Binary); err != nil {
		t.Fatal(err)
	}
	for addr, v := range memory {
		z.SetMemory(addr, v)
	}
	regs := z.GetRegisters()
	regs.A = a
	regs.BC = uint16(b) << 8
	z.SetRegisters(regs)
	z.SetSP(0xF000)
	z.SetMemory(0xF000, 0x00)
	z.SetMemory(0xF001, 0xC0)
	z.SetPC(uint16(r.Symbols[name]))
	start := z.GetCycles()
	for i := 0; z.GetPC() != 0xC000 || z.GetSP() != 0xF002; i++ {
		if i > 2000000 {
			t.Fatalf("%s did not return", name)
		}
		z.Step()
	}
	return z.GetCycles() - start
}

const exactDiamondSource = `global total: u16 = 0
global hits: u8 = 0

EXACT
fun step(v: u8) -> u8 {
  if v > 10 {
    total = total + u16(v) * 3
    hits = hits + 1
  } else {
    hits = hits - 1
  }
  return hits
}

fun main() {
  var s: u8 = 0
  for i in 0..20 { s = s + step(i) }
}
`

// TestExactBalancesDiamond: an if/else whose arms differ becomes exact; the
// cost report proves min = max and the emulator measures it on both arms.
func TestExactBalancesDiamond(t *testing.T) {
	plain, err := exactCompile(t, strings.Replace(exactDiamondSource, "EXACT\n", "", 1))
	if err != nil {
		t.Fatal(err)
	}
	if c := exactCost(t, plain, "step"); c.Max == nil || c.Min == *c.Max {
		t.Fatalf("fixture: the plain function should not be exact: %d..%v", c.Min, c.Max)
	}
	s, err := exactCompile(t, strings.Replace(exactDiamondSource, "EXACT", "@exact", 1))
	if err != nil {
		t.Fatal(err)
	}
	c := exactCost(t, s, "step")
	if c.Max == nil || c.Min != *c.Max || c.Exact == nil || *c.Exact != c.Min || s.Exact["step"] != c.Min {
		t.Fatalf("step: %d..%v exact %v\n%s", c.Min, c.Max, c.Exact, s.Assembly)
	}
	if !strings.Contains(s.Assembly, fmt.Sprintf("; exact: %d T per call", c.Min)) {
		t.Fatalf("header annotation missing\n%s", s.Assembly)
	}
	for _, v := range []byte{0, 5, 11, 200} {
		if got := exactRun(t, s, "step", v, 0, nil); int64(got) != c.Min {
			t.Fatalf("step(%d): measured %d T, proved %d\n%s", v, got, c.Min, s.Assembly)
		}
	}
	// @exact(N): padded to N.
	for _, n := range []int64{c.Min, c.Min + 4, c.Min + 5, c.Min + 200} {
		s, err := exactCompile(t, strings.Replace(exactDiamondSource, "EXACT", fmt.Sprintf("@exact(%d)", n), 1))
		if err != nil {
			t.Fatalf("@exact(%d): %v", n, err)
		}
		for _, v := range []byte{3, 50} {
			if got := exactRun(t, s, "step", v, 0, nil); int64(got) != n {
				t.Fatalf("@exact(%d) step(%d): measured %d\n%s", n, v, got, s.Assembly)
			}
		}
	}
	// 1 T more cannot go on every path: refused with the balanced cost.
	_, err = exactCompile(t, strings.Replace(exactDiamondSource, "EXACT", fmt.Sprintf("@exact(%d)", c.Min+1), 1))
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("balanced at %d T; the missing 1 T fit neither", c.Min)) {
		t.Fatalf("@exact(%d): %v", c.Min+1, err)
	}
	// Under the natural cost: refused.
	_, err = exactCompile(t, strings.Replace(exactDiamondSource, "EXACT", "@exact(20)", 1))
	if err == nil || !strings.Contains(err.Error(), "exact.nanz:4: step: @exact: takes") || !strings.Contains(err.Error(), "over @exact(20)") {
		t.Fatalf("@exact(20): %v", err)
	}
}

const exactChainSource = `global acc: u8 = 0

@exact
fun leaf(v: u8) {
  if v & 1 == 1 {
    acc = acc + v
  }
}

@exact
fun mid(v: u8) {
  if v > 100 {
    leaf(v)
    leaf(v + 1)
  } else {
    leaf(v)
  }
}

fun main() {
  for i in 0..10 { mid(i) }
}
`

// TestExactCallChain: an @exact function calls other @exact functions,
// which count with their exact cost.
func TestExactCallChain(t *testing.T) {
	s, err := exactCompile(t, exactChainSource)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"leaf", "mid"} {
		c := exactCost(t, s, name)
		if c.Max == nil || c.Min != *c.Max {
			t.Fatalf("%s: %d..%v\n%s", name, c.Min, c.Max, s.Assembly)
		}
		for _, v := range []byte{0, 1, 101, 150} {
			if got := exactRun(t, s, name, v, 0, nil); int64(got) != c.Min {
				t.Fatalf("%s(%d): measured %d, proved %d\n%s", name, v, got, c.Min, s.Assembly)
			}
		}
	}
}

// TestExactRefusals: code that cannot be exact fails the build with a
// message naming the reason.
func TestExactRefusals(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"data-dependent loop", `@exact
fun strl(p: ^u8) -> u8 {
  var n: u8 = 0
  while p^ != 0 { p = p + 1
    n = n + 1 }
  return n
}
fun main() { var x: u8 = strl(0x4000) }
`, "exact.nanz:1: strl: @exact: no exact cost: loop at"},
		{"inexact callee", `global g: u8 = 0
fun vary(v: u8) { if v > 3 { g = g + v } }
@exact
fun f(v: u8) { vary(v)
  vary(v) }
fun main() { f(1) }
`, "exact.nanz:3: f: @exact: calls vary at"},
		{"loop outside exact function", `fun f() { @exact(100) for i in 0..4 { } }
fun main() { f() }
`, "@exact(100) on a loop needs an @exact function around it"},
		{"iteration over budget", `global g: u8 = 0
@exact
fun f() { @exact(20) for i in 0..4 { g = g + i } }
fun main() { f() }
`, "over @exact(20)"},
		{"delay below 4", `fun f() { delay(3) }
fun main() { f() }
`, "delay(3): no instruction takes less than 4 T"},
		{"attribute twice", `@exact @budget(100) fun f() { }
fun main() { f() }
`, "@exact must be the only attribute"},
		{"unknown position", `@exact
var x: u8 = 0
`, "@exact must be followed by a function declaration"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := exactCompile(t, c.src)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v\nwant %q", err, c.want)
			}
		})
	}
}

// TestDelayExactCosts: delay(N) costs exactly N T in the cost report and on
// the emulator, for N = 4 and 6..64 and some long waits. Each function is
// delay(N) and RET (10 T). delay(5) is RET cc not taken, which needs a flag
// of known value: right after a branch it works, in straight code it is
// refused.
func TestDelayExactCosts(t *testing.T) {
	ns := []int64{4}
	for n := int64(6); n <= 64; n++ {
		ns = append(ns, n)
	}
	ns = append(ns, 100, 255, 1000, 3333, 5000, 20000, 70000)
	var b strings.Builder
	for _, n := range ns {
		fmt.Fprintf(&b, "fun d%d() { delay(%d) }\n", n, n)
	}
	b.WriteString("fun main() {\n")
	for _, n := range ns {
		fmt.Fprintf(&b, "  d%d()\n", n)
	}
	b.WriteString("}\n")
	s, err := exactCompile(t, b.String())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range ns {
		name := fmt.Sprintf("d%d", n)
		c := exactCost(t, s, name)
		if c.Max == nil || c.Min != *c.Max || c.Min != n+10 {
			t.Fatalf("%s: cost %d..%v, want %d\n%s", name, c.Min, c.Max, n+10, s.Assembly)
		}
		if got := exactRun(t, s, name, 0, 0, nil); int64(got) != n+10 {
			t.Fatalf("%s: measured %d, want %d", name, got, n+10)
		}
	}
	// delay(5) after a branch on a flag, inside an @exact function.
	s, err = exactCompile(t, `global g: u8 = 0
@exact
fun fd(v: u8) {
  if v == 0 {
    delay(5)
    g = 1
  }
}
fun main() { fd(0) }
`)
	if err != nil {
		t.Fatal(err)
	}
	c := exactCost(t, s, "fd")
	if c.Max == nil || c.Min != *c.Max {
		t.Fatalf("fd: %d..%v\n%s", c.Min, c.Max, s.Assembly)
	}
	for _, v := range []byte{0, 1} {
		if got := exactRun(t, s, "fd", v, 0, nil); int64(got) != c.Min {
			t.Fatalf("fd(%d): measured %d, proved %d\n%s", v, got, c.Min, s.Assembly)
		}
	}
	_, err = exactCompile(t, "fun f() { delay(5) }\nfun main() { f() }\n")
	if err == nil || !strings.Contains(err.Error(), "exact.nanz:1: delay(5): no safe filler of 5 T here") {
		t.Fatalf("delay(5) in straight code: %v", err)
	}
}

// TestDelayKeepsLiveValues: values live across a delay survive it (the
// registers it declares, F, B and C, are the allocator's to avoid), on the
// final image with the fillers in place.
func TestDelayKeepsLiveValues(t *testing.T) {
	src := `fun mixer(a: u8, b: u8, c: u8) -> u8 {
  var x: u8 = a + b
  var y: u8 = a ^ c
  delay(DELAY)
  return x + y + b + c
}
fun main() { var r: u8 = mixer(3, 4, 5) }
`
	for _, n := range []int{4, 5, 6, 7, 9, 13, 37, 1000} {
		h, err := nanz.Parse(strings.Replace(src, "DELAY", fmt.Sprint(n), 1), "exact.nanz")
		if err != nil {
			t.Fatal(err)
		}
		s, err := CompileHIRSteps(h, DefaultOptions())
		if n == 5 {
			// Nothing here gives 5 T without a known flag.
			if err == nil || !strings.Contains(err.Error(), "delay(5)") {
				t.Fatalf("delay(5): %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("delay(%d): %v", n, err)
		}
		if !strings.Contains(s.Assembly, fmt.Sprintf("; delay(%d): %d T", n, n)) {
			t.Fatalf("no delay expansion\n%s", s.Assembly)
		}
		for _, args := range [][3]int64{{3, 4, 5}, {200, 100, 7}, {0, 255, 128}} {
			want := ((args[0] + args[1]) + (args[0] ^ args[2]) + args[1] + args[2]) & 255
			measureGraceZ80Compiled(t, h, s, "mixer", args[:], nil, want, 100000)
		}
	}
}

// exampleSource reads an example program of the repository.
func exampleSource(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "examples", "nanz", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestExactBorderStripes is the acceptance example: one OUT per scanline,
// a loop body of exactly 224 T, and the break tests.
func TestExactBorderStripes(t *testing.T) {
	src := exampleSource(t, "exact_border_stripes.nanz")
	s, err := exactCompile(t, src)
	if err != nil {
		t.Fatal(err)
	}
	c := exactCost(t, s, "stripes")
	if c.Max == nil || c.Min != *c.Max {
		t.Fatalf("stripes: %d..%v\n%s", c.Min, c.Max, s.Assembly)
	}
	var line *wcet.LoopCost
	for i := range c.Loops {
		if c.Loops[i].Trips != nil && c.Loops[i].Trips[0] == 192 {
			line = &c.Loops[i]
		}
	}
	if line == nil || line.Iter[0] == nil || line.Iter[1] == nil || *line.Iter[0] != 224 || *line.Iter[1] != 224 || line.Trips[1] != 192 {
		t.Fatalf("line loop: %+v\n%s", c.Loops, s.Assembly)
	}
	// Break: without @exact the colour change makes the iterations differ.
	plain, err := exactCompile(t, strings.NewReplacer("@exact(224) ", "", "@exact\n", "").Replace(src))
	if err != nil {
		t.Fatal(err)
	}
	pc := exactCost(t, plain, "stripes")
	if pc.Max == nil || pc.Min == *pc.Max {
		t.Fatalf("plain stripes should vary: %d..%v", pc.Min, pc.Max)
	}
	// Break: one T more per line shows in the report as a 225 T iteration
	// (and fails the emulator's 224 T period check, cmd/mzx).
	longer, err := exactCompile(t, strings.Replace(src, "@exact(224) for", "@exact(225) for", 1))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range exactCost(t, longer, "stripes").Loops {
		if l.Trips != nil && l.Trips[0] == 192 && l.Iter[0] != nil && *l.Iter[0] == 225 && *l.Iter[1] == 225 {
			found = true
		}
	}
	if !found {
		t.Fatalf("@exact(225): %+v", exactCost(t, longer, "stripes").Loops)
	}
	// Break: a line budget below what the body needs is refused.
	_, err = exactCompile(t, strings.Replace(src, "@exact(224) for", "@exact(60) for", 1))
	if err == nil || !strings.Contains(err.Error(), "over @exact(60)") {
		t.Fatalf("@exact(60): %v", err)
	}
}

// TestExactExamplesCompile keeps the exact-time examples compiling, with
// their exact functions exact.
func TestExactExamplesCompile(t *testing.T) {
	for _, name := range []string{"exact_border_stripes.nanz", "exact_delay.nanz", "exact_mark_window.nanz"} {
		s, err := exactCompile(t, exampleSource(t, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(s.Assembly, ".mark_") {
			t.Fatalf("%s: no marker in the image", name)
		}
		for fn := range s.Exact {
			c := exactCost(t, s, fn)
			if c.Max == nil || c.Min != *c.Max {
				t.Fatalf("%s: %s: %d..%v", name, fn, c.Min, c.Max)
			}
		}
	}
}

// TestUserAsmClobberListUnchanged: only the delay(N) builtin's block counts
// its declared registers as written. A user asm block whose explicit clobber
// list names more than its text writes compiles exactly as with the list of
// what it writes, as before exact time existed.
func TestUserAsmClobberListUnchanged(t *testing.T) {
	src := `global g: u8 = 0
fun leaf(a: u8, b: u8, c: u8) -> u8 {
  var x: u8 = a + b
  var y: u8 = b ^ c
  asm z80 CLOB { LD (g), A }
  return x + y + c
}
fun main() { var r: u8 = leaf(1, 2, 3)
  g = r }
`
	compile := func(clob string) Steps {
		t.Helper()
		s, err := exactCompile(t, strings.Replace(src, "CLOB", clob, 1))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range s.MIR2Module.Funcs {
			for _, b := range f.Blocks {
				for _, x := range b.Insts {
					if x.Asm != nil && x.Asm.DeclaredWrites != 0 {
						t.Fatalf("%s: user asm got DeclaredWrites %v", clob, x.Asm.DeclaredWrites)
					}
				}
			}
		}
		return s
	}
	narrow := compile("")
	wide := compile("(clob A, B, C, D, E, F)")
	if narrow.Assembly != wide.Assembly {
		t.Fatalf("an over-declared user clob list changed the output\n--- auto\n%s\n--- (clob A, B, C, D, E, F)\n%s", narrow.Assembly, wide.Assembly)
	}
}
