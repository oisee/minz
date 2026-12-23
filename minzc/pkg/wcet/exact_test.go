package wcet

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/z80asm"
	"github.com/minz/minzc/pkg/z80effects"
)

// fillerRun assembles "f: prefix; filler; RET" and returns its proved cost,
// the cycles the emulator spends from f to its return, and whether the
// registers named in keep and (when F is kept) the flags are unchanged.
func fillerRun(t *testing.T, prefix string, filler []string, keep z80effects.Registers, seed int64) (proved int64, measured int, kept bool) {
	t.Helper()
	body := "; fun f() ; clobbers:\nf:\n"
	if prefix != "" {
		body += "    " + prefix + "\n"
	}
	for _, l := range filler {
		body += "    " + l + "\n"
	}
	body += "    RET\n"
	p, _ := build(t, body)
	r := Analyze(p, Facts{FlagPrune: true}, "z80")
	c, _ := r.Function("f")
	if c.Max == nil || c.Min != *c.Max {
		t.Fatalf("filler %v: cost %d..%v, want exact\n%s", filler, c.Min, c.Max, body)
	}
	res, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\n" + body)
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("assemble: %v %v", err, res.Errors)
	}
	platform := emulator.NewRemogattoZ80WithScreen()
	platform.SetROMEnd(0)
	z := platform.RemogattoZ80
	z.SetSMCTracker(nil)
	if err := z.LoadMemory(0x8000, res.Binary); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(seed))
	regs := z.GetRegisters()
	regs.A, regs.BC, regs.DE, regs.HL = byte(rng.Int()), uint16(rng.Int()), uint16(rng.Int()), uint16(rng.Int())
	regs.F = byte(rng.Int())
	if strings.HasPrefix(prefix, "SCF") {
		regs.F |= 1
	}
	z.SetRegisters(regs)
	z.SetSP(0xF000)
	z.SetMemory(0xF000, 0x00)
	z.SetMemory(0xF001, 0xC0)
	z.SetPC(0x8000)
	before := z.GetRegisters()
	start := z.GetCycles()
	for i := 0; z.GetPC() != 0xC000; i++ {
		if i > 200000 {
			t.Fatal("no return")
		}
		z.Step()
	}
	after := z.GetRegisters()
	kept = true
	check := func(r z80effects.Registers, a, b byte) {
		if keep&r != 0 && a != b {
			kept = false
		}
	}
	if prefix == "" {
		check(z80effects.F, before.F, after.F)
	}
	check(z80effects.A, before.A, after.A)
	check(z80effects.B, byte(before.BC>>8), byte(after.BC>>8))
	check(z80effects.C, byte(before.BC), byte(after.BC))
	check(z80effects.D, byte(before.DE>>8), byte(after.DE>>8))
	check(z80effects.E, byte(before.DE), byte(after.DE))
	check(z80effects.H, byte(before.HL>>8), byte(after.HL>>8))
	check(z80effects.L, byte(before.HL), byte(after.HL))
	return *c.Max, z.GetCycles() - start, kept
}

// TestFillerExactAndSafe builds fillers for every count up to 300 and some
// long ones, in several contexts, and checks that the cost report proves
// exactly the count, that the emulator spends exactly that, and that no
// live register (or live flag) changes.
func TestFillerExactAndSafe(t *testing.T) {
	everything := allRegisters
	contexts := []struct {
		name   string
		ctx    FillContext
		prefix string // establishes the known flags of ctx (4 T)
	}{
		{"all-live", FillContext{Live: everything}, ""},
		{"carry-known", FillContext{Live: everything, KnownMask: flagC, KnownVal: flagC}, "SCF"},
		{"flags-dead", FillContext{Live: everything &^ z80effects.F}, ""},
		{"bc-f-dead", FillContext{Live: everything &^ (z80effects.F | z80effects.BC)}, ""},
		{"a-dead", FillContext{Live: everything &^ z80effects.A}, ""},
	}
	// Counts no safe filler reaches in each context. Everything live: only
	// NOP (4), JP $+3 (10), PUSH/POP (21) and a DJNZ loop saving BC. A known
	// carry adds RET NC (5) and JR NC,$+2 (7); dead flags add SCF first;
	// a dead A adds LD A,0 (7); dead BC adds INC BC (6) and LD B,0 (7).
	impossible := map[string]map[int64]bool{
		"all-live":    {5: true, 6: true, 7: true, 9: true, 11: true, 13: true, 15: true, 17: true, 19: true, 23: true, 27: true},
		"carry-known": {6: true},
		"flags-dead":  {5: true, 6: true, 7: true},
		"bc-f-dead":   {5: true},
		"a-dead":      {5: true, 6: true, 9: true, 13: true},
	}
	counts := []int64{}
	for n := int64(4); n <= 300; n++ {
		counts = append(counts, n)
	}
	counts = append(counts, 1000, 3333, 3500, 7000, 20000)
	for _, c := range contexts {
		for _, n := range counts {
			text, err := Filler(n, c.ctx)
			if impossible[c.name][n] {
				if err == nil {
					t.Fatalf("%s: %d T: got %v, want no filler", c.name, n, text)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%s: %d T: %v", c.name, n, err)
			}
			if n > 600 && n%97 != 0 && n != 1000 && n != 3333 && n != 3500 && n != 7000 && n != 20000 {
				continue
			}
			proved, measured, kept := fillerRun(t, c.prefix, text, c.ctx.Live, n)
			extra := int64(10) // RET
			if c.prefix != "" {
				extra += 4
			}
			if proved != n+extra || int64(measured) != n+extra {
				t.Fatalf("%s: %d T: proved %d, measured %d, want %d\n%s", c.name, n, proved, measured, n+extra, strings.Join(text, "\n"))
			}
			if !kept {
				t.Fatalf("%s: %d T: a live register changed\n%s", c.name, n, strings.Join(text, "\n"))
			}
		}
	}
	if _, err := Filler(3, FillContext{}); err == nil {
		t.Fatal("3 T: want an error")
	}
}

// balanceRounds runs Balance and applies its edits until none are left.
func balanceRounds(t *testing.T, asm, name string, retLive z80effects.Registers, target int64) (string, int64, error) {
	t.Helper()
	for round := 1; round < 20; round++ {
		p, source := build(t, asm)
		res, err := Balance(p, Facts{}, source, ExactRequest{Name: name, RetLive: retLive, Target: target, Round: round})
		if err != nil {
			return asm, 0, err
		}
		if len(res.Edits) == 0 {
			return asm, res.Cost, nil
		}
		asm = strings.TrimPrefix(ApplyExactEdits(source, res.Edits), "ORG 0x8000\n")
	}
	t.Fatal("did not settle")
	return "", 0, nil
}

// TestBalanceHandWrittenBranches balances branches whose arms differ by
// 1..40 T, including a RET cc and an if without else, and checks the cost
// report and the emulator on both arms.
func TestBalanceHandWrittenBranches(t *testing.T) {
	for gap := 1; gap <= 40; gap++ {
		for _, shape := range []string{"diamond", "skip", "retcc"} {
			t.Run(fmt.Sprintf("%s/%d", shape, gap), func(t *testing.T) {
				extra := ""
				for i := 0; i < gap/4; i++ {
					extra += "    NOP\n"
				}
				if gap%4 != 0 {
					extra += "    LD H, 0\n" // 7 T
				}
				var asm string
				switch shape {
				case "diamond":
					asm = "; fun f(a: u8 = A) -> u8 = A ; clobbers: A, F, H\nf:\n    OR A\n    JR Z, .f_else\n" + extra + "    JR .f_join\n.f_else:\n    INC A\n.f_join:\n    RET\n"
				case "skip":
					asm = "; fun f(a: u8 = A) -> u8 = A ; clobbers: A, F, H\nf:\n    OR A\n    JR Z, .f_join\n" + extra + "    INC A\n.f_join:\n    RET\n"
				case "retcc":
					asm = "; fun f(a: u8 = A) -> u8 = A ; clobbers: A, F, H\nf:\n    OR A\n    RET Z\n" + extra + "    INC A\n    RET\n"
				}
				out, cost, err := balanceRounds(t, asm, "f", z80effects.A|z80effects.SP|z80effects.BC|z80effects.DE|z80effects.L|z80effects.IX|z80effects.IY, 0)
				if err != nil {
					t.Fatalf("%v\n%s", err, asm)
				}
				p, _ := build(t, out)
				r := Analyze(p, Facts{FlagPrune: true}, "z80")
				c, _ := r.Function("f")
				if c.Max == nil || c.Min != *c.Max || *c.Max != cost {
					t.Fatalf("cost %d..%v, balanced %d\n%s", c.Min, c.Max, cost, out)
				}
				for _, a := range []byte{0, 7} {
					if got := runF(t, out, a); int64(got) != cost {
						t.Fatalf("A=%d: measured %d, want %d\n%s", a, got, cost, out)
					}
				}
			})
		}
	}
}

// runF runs f with A = a and returns the cycles to its return.
func runF(t *testing.T, asm string, a byte) int {
	t.Helper()
	res, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\n" + asm)
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("assemble: %v %v", err, res.Errors)
	}
	platform := emulator.NewRemogattoZ80WithScreen()
	platform.SetROMEnd(0)
	z := platform.RemogattoZ80
	z.SetSMCTracker(nil)
	if err := z.LoadMemory(0x8000, res.Binary); err != nil {
		t.Fatal(err)
	}
	regs := z.GetRegisters()
	regs.A = a
	z.SetRegisters(regs)
	z.SetSP(0xF000)
	z.SetMemory(0xF000, 0x00)
	z.SetMemory(0xF001, 0xC0)
	z.SetPC(uint16(res.Symbols["f"]))
	start := z.GetCycles()
	for i := 0; z.GetPC() != 0xC000; i++ {
		if i > 100000 {
			t.Fatal("no return")
		}
		z.Step()
	}
	return z.GetCycles() - start
}

// TestBalanceRefusals: what cannot be made exact is refused with a reason.
func TestBalanceRefusals(t *testing.T) {
	cases := []struct {
		name, asm, want string
	}{
		{"data-dependent loop", "; fun f() ; clobbers: A, F, HL\nf:\n.f_loop:\n    LD A, (HL)\n    INC HL\n    OR A\n    JR NZ, .f_loop\n    RET\n", "trip count not proved"},
		{"inexact callee", "; fun f() ; clobbers: A, F\nf:\n    CALL g\n    RET\n; fun g() ; clobbers: A, F\ng:\n    OR A\n    RET Z\n    NOP\n    RET\n", "calls g at"},
		{"over target", "; fun f() ; clobbers:\nf:\n    NOP\n    NOP\n    RET\n", "takes 18 T, 8 T over @exact(10)"},
		{"recursive", "; fun f() ; clobbers:\nf:\n    CALL rec\n    RET\n; fun rec() ; clobbers:\nrec:\n    CALL rec\n    RET\n", "no exact cost"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			target := int64(0)
			if c.name == "over target" {
				target = 10
			}
			_, _, err := balanceRounds(t, c.asm, "f", allRegisters, target)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
	// A conditional call: both arms continue at the next instruction, so no
	// pad can go on one arm only.
	_, _, err := balanceRounds(t, "; fun f(a: u8 = A) ; clobbers: F\nf:\n    OR A\n    CALL Z, g\n    RET\n; fun g() ; clobbers:\ng:\n    RET\n", "f", allRegisters&^z80effects.F, 0)
	if err == nil || !strings.Contains(err.Error(), "cannot balance the conditional call at f+1: the calling arm costs 37 T, the fall-through arm costs 20 T") {
		t.Fatalf("got %v", err)
	}
}

// TestBalanceTarget pads a balanced function to an exact target.
func TestBalanceTarget(t *testing.T) {
	asm := "; fun f(a: u8 = A) -> u8 = A ; clobbers: A, F\nf:\n    OR A\n    JR Z, .f_join\n    INC A\n.f_join:\n    RET\n"
	for _, target := range []int64{40, 41, 57, 300} {
		out, cost, err := balanceRounds(t, asm, "f", z80effects.A|z80effects.SP, target)
		if err != nil || cost != target {
			t.Fatalf("target %d: cost %d, %v\n%s", target, cost, err, out)
		}
		for _, a := range []byte{0, 1} {
			if got := runF(t, out, a); int64(got) != target {
				t.Fatalf("target %d, A=%d: measured %d\n%s", target, a, got, out)
			}
		}
	}
}

// TestLogicFlagsKnown: AND, OR and XOR reset C; XOR A, SUB A and CP A fix
// Z, S, P/V and C. The analysis says so, and the emulator agrees for random
// registers and flags before the instruction.
func TestLogicFlagsKnown(t *testing.T) {
	cases := []struct {
		instr     string
		mask, val byte
	}{
		{"AND A", flagC, 0},
		{"OR A", flagC, 0},
		{"XOR B", flagC, 0},
		{"AND 0x0F", flagC, 0},
		{"OR 1", flagC, 0},
		{"XOR 0x80", flagC, 0},
		{"AND (HL)", flagC, 0},
		{"OR (IX+1)", flagC, 0},
		{"XOR (IY+2)", flagC, 0},
		{"XOR A", flagC | flagZ | flagS | flagPV, flagZ | flagPV},
		{"SUB A", flagC | flagZ | flagS | flagPV, flagZ},
		{"CP A", flagC | flagZ | flagS | flagPV, flagZ},
		{"SCF", flagC, flagC},
		{"ADD A, B", 0, 0},
		{"CP B", 0, 0},
		{"SUB 1", 0, 0},
	}
	for _, c := range cases {
		asm := "; fun f() ; clobbers: A, F\nf:\n    LD HL, 0x9000\n    LD IX, 0x9000\n    LD IY, 0x9000\n    " + c.instr + "\n.f_after:\n    NOP\n    RET\n"
		p, _ := build(t, asm)
		a := newAnalyzer(p, Facts{})
		f := p.Func("f")
		var after *Node
		for _, n := range p.Nodes {
			if n != nil && len(n.Bytes) == 1 && n.Bytes[0] == 0x00 {
				after = n
			}
		}
		got := a.flagsIn(f)[after.PC]
		if got.mask != c.mask || got.val != c.val {
			t.Fatalf("%s: known %02x = %02x, want %02x = %02x", c.instr, got.mask, got.val, c.mask, c.val)
		}
		res, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\n" + asm)
		if err != nil || len(res.Errors) > 0 {
			t.Fatalf("assemble: %v %v", err, res.Errors)
		}
		rng := rand.New(rand.NewSource(int64(len(c.instr))))
		for k := 0; k < 200; k++ {
			platform := emulator.NewRemogattoZ80WithScreen()
			platform.SetROMEnd(0)
			z := platform.RemogattoZ80
			z.SetSMCTracker(nil)
			_ = z.LoadMemory(0x8000, res.Binary)
			for i := 0; i < 8; i++ {
				z.SetMemory(uint16(0x9000+i), byte(rng.Int()))
			}
			regs := z.GetRegisters()
			regs.A, regs.F, regs.BC = byte(rng.Int()), byte(rng.Int()), uint16(rng.Int())
			z.SetRegisters(regs)
			z.SetPC(0x8000)
			for z.GetPC() != uint16(after.PC) {
				z.Step()
			}
			if f := z.GetRegisters().F; f&c.mask != c.val {
				t.Fatalf("%s: F = %02x, the analysis says bits %02x are %02x", c.instr, f, c.mask, c.val)
			}
		}
	}
}
