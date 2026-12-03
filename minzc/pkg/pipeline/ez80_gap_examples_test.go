package pipeline

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/minz/minzc/pkg/ez80emu"
	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/z80asm"
)

// gapExample is one reduced eZ80 benchmark from the natural-source gap map:
// a loop shape where compiled Nanz loses to hand-written code. Each program
// (testdata/ez80_gap_examples, with harness.nanz appended) marks the measured
// region with OUT ($40) / OUT ($41) and shows its results on port $30.
//
// budget is the cycle count of the measured region on this compiler, so a
// change that makes an example slower fails here; lower it when a change
// makes one faster. hand is the hand-written version of the same contract
// (or, for x3/x5, the source after the wanted transformation compiled by the
// compiler of that time), the target for the compiler work the example
// stands for; 0 when no hand version was written.
type gapExample struct {
	file   string
	shown  string // hex of the bytes written to port $30
	budget uint64
	hand   uint64
	item   string
}

var gapExamples = []gapExample{
	{"x1_loop_regs", "960073001f00", 6745, 3664, "A1 leaf-loop register allocation"},
	{"x2_bounded_index_walk", "96008c004800", 7573, 2792, "A2 exit -> trip count, index -> pointer, byte fraction"},
	{"x3_affine_phase_sr", "10ff0300f102", 9285, 3233, "A3 loop invariants, induction-variable strength reduction"},
	{"x4_call_in_loop", "4200b2c1", 14652, 10322, "A1 loop around a call"},
	{"x5_inline_mul_helpers", "022a", 4206, 3608, "A4 inline a helper with a multiply, fold constant arguments"},
	{"x6_guard_range_multiply", "9f3b", 4132, 3894, "A7 guard ranges -> narrow product"},
	{"x7_step_loop_preamble", "d8fffbf8e6f1", 30358, 0, "A1 loop-carried words kept in registers past a preamble that needs every pair"},
	{"x8_shared_wide_product", "971b0807", 8728, 0, "shared 16x16 products: window and low word from one multiply"},
	{"x9_early_exit_bound", "75ce", 12715, 0, "early return folded into the loop bound (FoldEarlyExitIntoLoopBound, opt-in)"},
}

// runGapExample compiles one example for the bare eZ80 shape and runs it
// with poisoned registers. It returns the cycles between OUT ($40) and
// OUT ($41) and the bytes written to port $30.
func runGapExample(t *testing.T, name string) (uint64, []byte, string) {
	t.Helper()
	dir := filepath.Join("testdata", "ez80_gap_examples")
	src, err := os.ReadFile(filepath.Join(dir, name+".nanz"))
	if err != nil {
		t.Fatal(err)
	}
	return runEZ80HarnessSource(t, name, string(src))
}

// runEZ80HarnessSource is runGapExample for a program given as text.
func runEZ80HarnessSource(t *testing.T, name, src string) (uint64, []byte, string) {
	t.Helper()
	dir := filepath.Join("testdata", "ez80_gap_examples")
	harness, err := os.ReadFile(filepath.Join(dir, "harness.nanz"))
	if err != nil {
		t.Fatal(err)
	}
	hm, err := nanz.ParseWithOpts(src+"\n"+string(harness), name+".nanz", nanz.ParseOpts{PointerBits: 24})
	if err != nil {
		t.Fatal(err)
	}
	opt := DefaultOptions()
	opt.Backend, opt.EZ80Bare, opt.EZ80Origin, opt.AssertMode = "ez80", true, 0x040000, "none"
	steps, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatal(err)
	}
	res, err := z80asm.NewAssembler().AssembleString(steps.Assembly)
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("assemble %s: %v %v", name, err, res.Errors)
	}
	bus := &ez80emu.FlatBus{}
	c := ez80emu.New(agonBus{bus})
	exit := false
	var mark, cycles uint64
	var shown bytes.Buffer
	bus.In = func(uint16) byte { return 0xFF }
	bus.Out = func(port uint16, v byte) {
		switch byte(port) {
		case 0x00:
			exit = true
		case 0x30:
			shown.WriteByte(v)
		case 0x40:
			mark = c.Cycles
		case 0x41:
			cycles = c.Cycles - mark
		}
	}
	bus.Load(uint32(res.Origin), res.Binary)
	c.Reset()
	c.ADL = true
	p := EZ80PoisonPattern(3)
	rep3 := func(b byte) uint32 { return uint32(b)<<16 | uint32(b^0xFF)<<8 | uint32(b) }
	c.HL, c.DE, c.BC, c.IX, c.IY = rep3(p[0]), rep3(p[1]), rep3(p[2]), rep3(p[3]), rep3(p[4])
	c.HL_, c.DE_, c.BC_, c.A = rep3(p[5]), rep3(p[6]), rep3(p[7]), p[8]
	c.SPL = 0x0AFF00
	c.PC = uint32(res.Origin)
	for !exit {
		if c.Cycles > 50_000_000 || c.Halted {
			t.Fatalf("%s: no exit (PC $%06X)", name, c.PCAddr())
		}
		c.Step()
	}
	return cycles, shown.Bytes(), steps.Assembly
}

// TestEZ80GapExamples runs the reduced gap-map examples: results must match
// and the measured region must stay within its cycle budget.
func TestEZ80GapExamples(t *testing.T) {
	for _, ex := range gapExamples {
		t.Run(ex.file, func(t *testing.T) {
			cycles, shown, _ := runGapExample(t, ex.file)
			if got := bytesHex(shown); got != ex.shown {
				t.Fatalf("shown %s, want %s", got, ex.shown)
			}
			if ex.hand > 0 {
				t.Logf("%d cycles (budget %d, hand %d, %.2fx hand; %s)", cycles, ex.budget, ex.hand, float64(cycles)/float64(ex.hand), ex.item)
			} else {
				t.Logf("%d cycles (budget %d; %s)", cycles, ex.budget, ex.item)
			}
			if cycles > ex.budget {
				t.Errorf("%d cycles, budget %d", cycles, ex.budget)
			}
		})
	}
}

func bytesHex(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, 2*len(b))
	for _, v := range b {
		out = append(out, digits[v>>4], digits[v&15])
	}
	return string(out)
}
