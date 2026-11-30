package z80effects

import "testing"

func TestInstructionImportantEffects(t *testing.T) {
	cases := []struct {
		code   string
		writes Registers
		flags  byte
	}{
		{"LD (HL), A", 0, 0}, {"LD DE, 0", DE, 0}, {"DJNZ loop", B, 0},
		{"XOR B", A | F, 255}, {"CP B", F, 255}, {"NEG", A | F, 255},
		{"INC HL", HL, 0}, {"INC B", B | F, 0xfe},
		{"EX AF, AF'", AF | AFAlt, 255}, {"EXX", BC | DE | HL | BCAlt | DEAlt | HLAlt, 0},
	}
	for _, c := range cases {
		t.Run(c.code, func(t *testing.T) {
			e := Instruction(c.code)
			if !e.Known || e.Writes != c.writes || e.FlagsWrite != c.flags {
				t.Fatalf("%s: %+v", c.code, e)
			}
		})
	}
}
func TestUnknownNeverClaimsPreservation(t *testing.T) {
	for _, s := range []string{"CALL helper", "RST 0x38", "DB 195", "DW next", "LD (HL), (DE)", "EX AF, HL", "NOTANOP", "LD DE, HL", "LD (0x6000), AF", "LD (SP), A", "LD IXH, H", "LD IYH, IXH", "LD IXH, (IX+1)", "LD (IX+1), IXH", "INC (SP)", "XOR (BC)", "JP (SP)", "JP (IX+1)", "RLC IXH", "IN IYH, (C)", "OUT (0xfe), B"} {
		if Instruction(s).Known {
			t.Fatalf("opaque/invalid accepted: %s", s)
		}
	}
}
func TestStackAndINTAreOrderedEffects(t *testing.T) {
	effects := Block("HALT / DI / LD SP, 0x5800 / PUSH DE / LD SP, 0xeff0 / EI")
	if len(effects) != 6 || effects[0].Flow != Wait || effects[1].INT != INTDisabled || !effects[2].ReplacesSP || effects[3].StackDelta != -2 || !effects[4].ReplacesSP || effects[5].INT != INTEnabled {
		t.Fatal(effects)
	}
	// Recording lexical effects deliberately does not promise safe paths or add DI.
}

func TestZ80NEffects(t *testing.T) {
	cases := []struct {
		line          string
		reads, writes Registers
		flags         byte
	}{
		{"MUL D,E", DE, DE, 0},
		{"ADD HL,A", HL | A, HL | F, 0x01},
		{"ADD DE, A", DE | A, DE | F, 0x01},
		{"ADD BC,1234", BC, BC, 0},
		{"ADD HL,-1", HL, HL, 0},
		{"BSLA DE,B", DE | B, DE, 0},
		{"BSRA DE,B", DE | B, DE, 0},
		{"BSRL DE,B", DE | B, DE, 0},
		{"TEST 15", A, F, 0xff},
		{"SWAPNIB", A, A, 0},
		{"MIRROR A", A, A, 0},
	}
	for _, c := range cases {
		e := Instruction(c.line)
		if !e.Known || e.Reads != c.reads || e.Writes != c.writes || e.FlagsWrite != c.flags {
			t.Errorf("%s: %+v", c.line, e)
		}
	}
	// Z80 forms keep their Z80 effects.
	if e := Instruction("ADD HL,DE"); !e.Known || e.Reads&(HL|DE) != HL|DE || e.Writes&HL != HL {
		t.Errorf("ADD HL,DE: %+v", e)
	}
	if e := Instruction("PUSH HL"); !e.Known || e.Reads&HL == 0 {
		t.Errorf("PUSH HL: %+v", e)
	}
}
