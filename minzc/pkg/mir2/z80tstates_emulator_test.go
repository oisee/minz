package mir2

import (
	"sort"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/z80asm"
)

// TestZ80TStatesMatchEmulator assembles instruction lines of the forms the
// code generator emits and runs each on the FUSE-tested emulator with flags
// clear and set: z80TStates (used by --annotate-tstates and asmTStates) must
// give the cost observed, and for conditional instructions both arms.
func TestZ80TStatesMatchEmulator(t *testing.T) {
	lines := []string{
		"NOP", "EXX", "CPL", "DAA", "SCF", "CCF", "RLA", "RRA", "RLCA", "RRCA", "DI", "EI",
		"EX DE, HL", "EX AF, AF'", "EX (SP), HL", "EX (SP), IX", "EX (SP), IY",
		"LD A, B", "LD H, L", "LD A, 5", "LD A, (HL)", "LD (HL), A", "LD (HL), B", "LD (HL), 7",
		"LD A, (BC)", "LD A, (DE)", "LD (BC), A", "LD (DE), A", "LD A, (0x9000)", "LD (0x9000), A",
		"LD A, (IX+3)", "LD (IX+3), A", "LD (IY-2), C", "LD (IX+1), 9",
		"LD A, I", "LD A, R", "LD I, A", "LD R, A",
		"LD A, IXH", "LD IXL, B", "LD IYH, 3",
		"LD HL, 0x1234", "LD BC, sym", "LD SP, 0xF000", "LD IX, 0x1234", "LD IY, sym",
		"LD HL, (0x9000)", "LD (0x9000), HL", "LD BC, (0x9000)", "LD (0x9000), DE",
		"LD IX, (0x9000)", "LD (0x9000), IY", "LD SP, (0x9000)",
		"LD SP, HL", "LD SP, IX", "LD SP, IY",
		"ADD A, B", "ADD A, 3", "ADD A, (HL)", "ADD A, (IX+2)", "ADD HL, DE", "ADD IX, BC", "ADD IY, SP",
		"ADC A, C", "ADC A, 1", "ADC A, (HL)", "ADC HL, BC", "SBC A, D", "SBC A, 1", "SBC A, (IY+0)", "SBC HL, DE",
		"SUB B", "SUB 4", "SUB (HL)", "AND C", "AND 0x0F", "OR (HL)", "XOR A", "XOR (IX+1)", "CP 9", "CP (HL)", "CP (IY+4)",
		"SUB IXL", "ADD A, IYH",
		"NEG", "INC A", "DEC B", "INC HL", "DEC SP", "INC (HL)", "DEC (HL)", "INC (IX+1)", "DEC (IY+2)", "INC IX", "DEC IY",
		"INC IXH", "DEC IYL",
		"SRL A", "SLA (HL)", "RR (IX+1)", "RL C", "RLC (IY+0)", "BIT 3, A", "BIT 3, (HL)", "BIT 7, (IX+2)",
		"SET 1, B", "SET 1, (HL)", "RES 2, (IY+3)",
		"PUSH BC", "PUSH IX", "POP DE", "POP IY", "PUSH AF", "POP AF",
		"JP 0x8100", "JP NZ, 0x8100", "JP C, 0x8100", "JP (HL)", "JP (IX)", "JP (IY)",
		"JR 0x8010", "JR NZ, 0x8010", "JR Z, 0x8010", "JR NC, 0x8010", "JR C, 0x8010",
		"CALL 0x8100", "CALL NZ, 0x8100", "CALL C, 0x8100",
		"RET", "RET NZ", "RET C", "RET PO", "RETI", "RETN", "RST 0x38",
		"OUT (C), A", "OUT (0xFE), A", "IN A, (C)", "IN A, (0xFE)",
		"LDI", "LDD", "CPI", "CPD", "INI", "OUTI", "IM 1", "RLD", "RRD",
	}
	for _, line := range lines {
		res, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\nsym EQU 0x1234\n    " + line + "\n")
		if err != nil || len(res.Errors) > 0 {
			t.Errorf("%s: assemble: %v %v", line, err, res.Errors)
			continue
		}
		seen := map[int]bool{}
		for state := 0; state < 2; state++ {
			z := emulator.NewRemogattoZ80()
			mem := z.Memory()
			copy(mem[0x8000:], res.Binary)
			f := byte(0x00)
			if state == 1 {
				f = 0xff
			}
			z.SetRegisters(emulator.Registers{A: 0x55, F: f, PC: 0x8000, SP: 0xeffe, BC: 0x0101, HL: 0x9000, DE: 0x9100, IX: 0x9200, IY: 0x9300})
			seen[z.Step()] = true
		}
		p, s := z80TStates("    " + line)
		want := map[int]bool{p: true}
		if s != 0 {
			want[s] = true
		}
		if !sameSet(seen, want) {
			t.Errorf("%-18s emulator %v, z80TStates %d/%d", line, sortedKeys(seen), p, s)
		}
	}
	// Repeating block instructions and DJNZ: repeat / final iteration.
	for _, c := range []struct {
		line   string
		bc     uint16
		repeat bool
	}{
		{"LDIR", 2, true}, {"LDIR", 1, false}, {"LDDR", 2, true}, {"CPIR", 2, true}, {"CPDR", 1, false},
		{"INIR", 0x0200, true}, {"OTIR", 0x0100, false}, {"INDR", 0x0200, true}, {"OTDR", 0x0100, false},
		{"DJNZ 0x8010", 0x0200, true}, {"DJNZ 0x8010", 0x0100, false},
	} {
		res, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\n    " + c.line + "\n")
		if err != nil || len(res.Errors) > 0 {
			t.Errorf("%s: assemble: %v %v", c.line, err, res.Errors)
			continue
		}
		z := emulator.NewRemogattoZ80()
		copy(z.Memory()[0x8000:], res.Binary)
		z.SetRegisters(emulator.Registers{A: 0x55, PC: 0x8000, SP: 0xeffe, BC: c.bc, HL: 0x9000, DE: 0x9100})
		got := z.Step()
		p, s := z80TStates("    " + c.line)
		want := s
		if c.repeat {
			want = p
		}
		if got != want {
			t.Errorf("%s (BC=%04x): emulator %d, z80TStates %d/%d", c.line, c.bc, got, p, s)
		}
	}
}

func sameSet(a, b map[int]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func sortedKeys(m map[int]bool) []int {
	var out []int
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}
