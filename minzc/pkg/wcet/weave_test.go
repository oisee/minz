package wcet

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/z80asm"
	"github.com/minz/minzc/pkg/z80effects"
)

// weaveFunc weaves f of asm, balances it to target and proves its anchors.
func weaveFunc(t *testing.T, asm string, retLive z80effects.Registers, target int64) (string, []TimedResult, error) {
	t.Helper()
	p, source := build(t, asm)
	edits, err := Weave(p, Facts{}, source, ExactRequest{Name: "f", RetLive: retLive, Target: target})
	if err != nil {
		return "", nil, err
	}
	out := strings.TrimPrefix(ApplyWeaveEdits(source, edits), "ORG 0x8000\n")
	out, _, err = balanceRounds(t, out, "f", retLive, target)
	if err != nil {
		return out, nil, err
	}
	p, source = build(t, out)
	res, err := CheckTimed(p, Facts{}, source, ExactRequest{Name: "f", RetLive: retLive, Target: target})
	return out, res, err
}

// runTo runs f and returns the cycles from its entry to the first execution
// of label, the cycles to its return, and the byte at addr afterwards.
func runTo(t *testing.T, asm, label string, addr uint16, a ...byte) (int, int, byte) {
	t.Helper()
	res, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\n" + asm)
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("assemble: %v %v", err, res.Errors)
	}
	mark := -1
	for name, pc := range res.Symbols {
		if strings.HasSuffix(name, label) {
			mark = int(pc)
		}
	}
	if mark < 0 {
		t.Fatalf("no symbol %s", label)
	}
	platform := emulator.NewRemogattoZ80WithScreen()
	platform.SetROMEnd(0)
	z := platform.RemogattoZ80
	z.SetSMCTracker(nil)
	if err := z.LoadMemory(0x8000, res.Binary); err != nil {
		t.Fatal(err)
	}
	if len(a) > 0 {
		regs := z.GetRegisters()
		regs.A = a[0]
		z.SetRegisters(regs)
	}
	z.SetSP(0xF000)
	z.SetMemory(0xF000, 0x00)
	z.SetMemory(0xF001, 0xC0)
	z.SetPC(uint16(res.Symbols["f"]))
	start := z.GetCycles()
	at := -1
	for i := 0; z.GetPC() != 0xC000; i++ {
		if i > 100000 {
			t.Fatal("no return")
		}
		if at < 0 && int(z.GetPC()) == mark {
			at = z.GetCycles() - start
		}
		z.Step()
	}
	return at, z.GetCycles() - start, z.GetMemory(addr)
}

const weaveHeader = "; fun f() ; clobbers: A, F, HL\nf:\n    ; @exact-fun\n"

// TestWeaveFeasible moves background work in front of a timed OUT so that
// the OUT starts exactly at 40 T with the least filler, and checks the cost
// report, the emulator and the background's result.
func TestWeaveFeasible(t *testing.T) {
	asm := weaveHeader +
		"    ; @at 1 40 40 t.nanz:3\n" +
		"    .mark_out:\n" +
		"    LD A, 2\n" +
		"    OUT (0xFE), A\n" +
		"    ; @at-end 1\n" +
		"    LD HL, 0x9000\n" +
		"    INC (HL)\n" +
		"    LD HL, 0x9001\n" +
		"    INC (HL)\n" +
		"    RET\n"
	out, res, err := weaveFunc(t, asm, z80effects.SP, 0)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(res) != 1 || res[0].T != 40 {
		t.Fatalf("timed %+v\n%s", res, out)
	}
	// 7 (LD A) + 21 (LD HL / INC (HL)) + 12 T of filler: the least idle.
	if !strings.Contains(out, "12 T of fillers before the last anchor") {
		t.Fatalf("not the least filler:\n%s", out)
	}
	// The marker moved with the anchor.
	if !strings.Contains(out, ".mark_out:\n    OUT (0xFE), A") {
		t.Fatalf("the marker does not mark the anchor:\n%s", out)
	}
	at, _, _ := runTo(t, out, ".mark_out", 0)
	if at != 40 {
		t.Fatalf("OUT at %d T in the emulator, want 40\n%s", at, out)
	}
}

// TestWeaveTarget pads a woven function to an @exact(N) target.
func TestWeaveTarget(t *testing.T) {
	asm := weaveHeader +
		"    ; @at 1 30 34 t.nanz:3\n" +
		"    LD A, 2\n" +
		"    .mark_out:\n" +
		"    OUT (0xFE), A\n" +
		"    ; @at-end 1\n" +
		"    LD HL, 0x9000\n" +
		"    INC (HL)\n" +
		"    RET\n"
	out, res, err := weaveFunc(t, asm, z80effects.SP, 120)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(res) != 1 || res[0].T < 30 || res[0].T > 34 {
		t.Fatalf("timed %+v\n%s", res, out)
	}
	at, total, _ := runTo(t, out, ".mark_out", 0)
	if int64(at) != res[0].T || total != 120 {
		t.Fatalf("emulator: OUT at %d, total %d; proved %d, 120\n%s", at, total, res[0].T, out)
	}
}

// TestWeaveDependency: a background store that the timed statement reads
// stays before it, so a window before the store's end is refused, with the
// earliest time in the message, and a later window keeps the order.
func TestWeaveDependency(t *testing.T) {
	asm := weaveHeader +
		"    LD A, 5\n" +
		"    LD (0x9000), A\n" +
		"    LD HL, 0x9001\n" +
		"    INC (HL)\n" +
		"    ; @at 1 %s t.nanz:7\n" +
		"    LD A, (0x9000)\n" +
		"    .mark_out:\n" +
		"    OUT (0xFE), A\n" +
		"    ; @at-end 1\n" +
		"    RET\n"
	_, _, err := weaveFunc(t, strings.Replace(asm, "%s", "13 13", 1), z80effects.SP, 0)
	if err == nil || !strings.Contains(err.Error(), "t.nanz:7 @at(13): its anchor OUT ($FE),A") || !strings.Contains(err.Error(), "can start at 33 T or later") {
		t.Fatalf("got %v", err)
	}
	out, res, err := weaveFunc(t, strings.Replace(asm, "%s", "33 33", 1), z80effects.SP, 0)
	if err != nil || len(res) != 1 || res[0].T != 33 {
		t.Fatalf("%v %+v\n%s", err, res, out)
	}
	if strings.Index(out, "LD (0x9000), A") > strings.Index(out, "LD A, (0x9000)") {
		t.Fatalf("store moved after the load:\n%s", out)
	}
	// The unrelated INC (HL) went after the OUT, and still runs.
	if strings.Index(out, "INC (HL)") < strings.Index(out, "OUT (0xFE), A") {
		t.Fatalf("background not moved after the anchor:\n%s", out)
	}
	at, _, v := runTo(t, out, ".mark_out", 0x9001)
	if at != 33 || v != 1 {
		t.Fatalf("emulator: OUT at %d, background byte %d\n%s", at, v, out)
	}
}

// TestWeaveInfeasible: windows that cannot hold are refused with the
// conflicting statements named.
func TestWeaveInfeasible(t *testing.T) {
	single := weaveHeader +
		"    ; @at 1 5 5 t.nanz:3\n" +
		"    LD A, 2\n" +
		"    OUT (0xFE), A\n" +
		"    ; @at-end 1\n" +
		"    RET\n"
	_, _, err := weaveFunc(t, single, z80effects.SP, 0)
	if err == nil || !strings.Contains(err.Error(), "t.nanz:3 @at(5): its anchor OUT ($FE),A at f+2 can start at 7 T or later") {
		t.Fatalf("got %v", err)
	}
	pair := weaveHeader +
		"    ; @at 1 12 12 t.nanz:3\n" +
		"    LD A, 2\n" +
		"    OUT (0xFE), A\n" +
		"    ; @at-end 1\n" +
		"    ; @at 2 25 29 t.nanz:4\n" +
		"    LD A, 3\n" +
		"    OUT (0xFE), A\n" +
		"    ; @at-end 2\n" +
		"    RET\n"
	_, _, err = weaveFunc(t, pair, z80effects.SP, 0)
	if err == nil || !strings.Contains(err.Error(), "t.nanz:3 @at(12) and t.nanz:4 @at(25..29): the second anchor") || !strings.Contains(err.Error(), "by at least 18 T, the windows allow at most 17 T") {
		t.Fatalf("got %v", err)
	}
	// A 1-3 T gap has no filler.
	gap := weaveHeader +
		"    ; @at 1 9 9 t.nanz:3\n" +
		"    LD A, 2\n" +
		"    OUT (0xFE), A\n" +
		"    ; @at-end 1\n" +
		"    RET\n"
	_, _, err = weaveFunc(t, gap, z80effects.SP, 0)
	if err == nil || !strings.Contains(err.Error(), "no order of the body and safe fillers") {
		t.Fatalf("got %v", err)
	}
	// A loop left in the body is named.
	loop := weaveHeader +
		"    LD B, 4\n" +
		".f_loop:\n" +
		"    INC (HL)\n" +
		"    DJNZ .f_loop\n" +
		"    ; @at 1 0 400 t.nanz:3\n" +
		"    OUT (0xFE), A\n" +
		"    ; @at-end 1\n" +
		"    RET\n"
	_, _, err = weaveFunc(t, loop, z80effects.SP, 0)
	if err == nil || !strings.Contains(err.Error(), "a loop remains in the woven body at .f_loop, 4 turns") {
		t.Fatalf("got %v", err)
	}
}

// TestWeaveFlagsLive: a filler never touches a live flag. A gap of 9 T is
// SCF + RET NC when the flags are dead and has no filler when they are
// live (every register live too).
func TestWeaveFlagsLive(t *testing.T) {
	problem := func(liveOut z80effects.Registers) *schedProblem {
		return &schedProblem{
			units: []schedUnit{
				{cost: 7, writes: z80effects.A, anchor: -1, name: "LD A,2"},
				{cost: 11, reads: z80effects.A, port: true, anchor: 0, name: "OUT ($FE),A"},
			},
			timed:   []timedOp{{lo: 16, hi: 16, pos: "t.nanz:3"}},
			target:  -1,
			liveOut: liveOut,
			fill: func(t int64, c FillContext) bool {
				_, err := Filler(t, c)
				return err == nil
			},
		}
	}
	s, _ := newScheduler(problem(allRegisters))
	if r := s.solve(); r != nil {
		t.Fatalf("scheduled a 9 T gap with every register and the flags live: %+v", r)
	}
	s, _ = newScheduler(problem(allRegisters &^ z80effects.F))
	r := s.solve()
	if r == nil || r.gap[1] != 9 {
		t.Fatalf("want a 9 T gap before the OUT with dead flags, got %+v", r)
	}
	// Through the image: F is a result of f, so the woven filler must leave
	// it alone; the only order with a filler of 9 T is refused.
	asm := "; fun f() -> bool = F.Z ; clobbers: A, F, HL\nf:\n    ; @exact-fun\n" +
		"    ADD A, A\n" +
		"    ; @at 1 20 20 t.nanz:3\n" +
		"    LD A, 2\n" +
		"    OUT (0xFE), A\n" +
		"    ; @at-end 1\n" +
		"    RET\n"
	_, _, err := weaveFunc(t, asm, allRegisters, 0)
	if err == nil {
		t.Fatal("wove a 9 T filler although the flags and every register are live")
	}
	out, res, err := weaveFunc(t, asm, allRegisters&^z80effects.F, 0)
	if err != nil || len(res) != 1 || res[0].T != 20 {
		t.Fatalf("%v %+v\n%s", err, res, out)
	}
	// OR A resets C: a RET C that never returns fills 5 T of the 9 without
	// touching the live flags.
	asm = strings.Replace(asm, "    ADD A, A\n", "    OR A\n", 1)
	out, res, err = weaveFunc(t, asm, allRegisters, 0)
	if err != nil || len(res) != 1 || res[0].T != 20 || !strings.Contains(out, "RET C") {
		t.Fatalf("%v %+v\n%s", err, res, out)
	}
}

// TestWeaveBalancedBranch keeps a balanced if as one atomic unit and moves
// it as a whole.
func TestWeaveBalancedBranch(t *testing.T) {
	asm := "; fun f(a: u8 = A) ; clobbers: A, F, HL\nf:\n    ; @exact-fun\n" +
		"    OR A\n" +
		"    JR Z, .f_join\n" +
		"    LD HL, 0x9000\n" +
		"    INC (HL)\n" +
		".f_join:\n" +
		"    ; @at 1 60 60 t.nanz:5\n" +
		"    LD A, 2\n" +
		"    .mark_out:\n" +
		"    OUT (0xFE), A\n" +
		"    ; @at-end 1\n" +
		"    RET\n"
	// Balance the branch first, as the pipeline does.
	out, _, err := balanceRounds(t, asm, "f", z80effects.SP, 0)
	if err != nil {
		t.Fatal(err)
	}
	out, res, err := weaveFunc(t, out, z80effects.SP, 0)
	if err != nil || len(res) != 1 || res[0].T != 60 {
		t.Fatalf("%v %+v\n%s", err, res, out)
	}
	for _, a := range []byte{0, 1} { // both arms
		if at, _, v := runTo(t, out, ".mark_out", 0x9000, a); at != 60 || v != a {
			t.Fatalf("A=%d: OUT at %d, byte %d\n%s", a, at, v, out)
		}
	}
	t.Log(out)
}
