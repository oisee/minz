package mir2

import (
	"testing"

	"github.com/minz/minzc/pkg/ez80emu"
	"github.com/minz/minzc/pkg/z80asm"
)

// ez80FormSamples is one ADL instruction per form TargetEZ80 prices.
var ez80FormSamples = map[Form]string{
	FormLDrr:    "LD B, C",
	FormLDrn:    "LD B, 5",
	FormLDrrnn:  "LD BC, 123456",
	FormEXDEHL:  "EX DE, HL",
	FormADDHLrr: "ADD HL, BC",
	FormADDAA:   "ADD A, B",
	FormINCrr:   "INC BC",
	FormSRLr:    "SRL B",
	FormANDn:    "AND 15",
	FormPUSHrr:  "PUSH BC",
	FormPOPrr:   "POP BC",
	FormCALL:    "CALL $041000",
	FormLDrHL:   "LD B, (HL)",
	FormLDAnn:   "LD A, ($042000)",
	FormLDnnA:   "LD ($042000), A",
	FormLDHLnn:  "LD HL, ($042000)",
	FormLDnnHL:  "LD ($042000), HL",
	FormLDrrnnM: "LD DE, ($042000)",
	FormLDnnrrM: "LD ($042000), DE",
	FormPUSHIX:  "PUSH IX",
	FormPOPIX:   "POP IX",
	FormLDrIXd:  "LD B, (IX+3)",
	FormLDIXdr:  "LD (IX+3), B",
	FormLDrrIXd: "LD DE, (IX+3)",
	FormLDIXdrr: "LD (IX+3), DE",
	FormMLT:     "MLT BC",
	FormLEA:     "LEA HL, IX+3",
	FormPEA:     "PEA IX+3",
	FormTSTn:    "TST A, 15",
	FormLDrIXH:  "LD IXH, D",
	FormEXAF:    "EX AF, AF'",
	FormADDIXrr: "ADD IX, DE",
}

// measureEZ80 assembles one ADL instruction at $040000 and runs it once on
// pkg/ez80emu with no wait states, returning its cycles and encoded bytes.
func measureEZ80(t *testing.T, insn string) InstrCost {
	t.Helper()
	r, err := z80asm.NewAssembler().AssembleString("    .ASSUME ADL=1\n    ORG $040000\n    " + insn + "\n")
	if err != nil || len(r.Errors) > 0 {
		t.Fatalf("assemble %q: %v %v", insn, err, r.Errors)
	}
	bus := &ez80emu.FlatBus{}
	bus.Load(0x040000, r.Binary)
	c := ez80emu.New(bus)
	c.Reset()
	c.ADL = true
	c.PC = 0x040000
	c.SPL = 0x0A0000
	c.IX, c.HL = 0x043000, 0x043000
	c.Step()
	return InstrCost{int(c.Cycles), len(r.Binary)}
}

// TestTargetEZ80CostsMatchEmulator checks every eZ80 form price against the
// cycle count pkg/ez80emu (UM0077 bus-cycle model, zero wait states) gives
// for it in ADL mode, and its byte count against the assembler.
func TestTargetEZ80CostsMatchEmulator(t *testing.T) {
	for f, insn := range ez80FormSamples {
		want := measureEZ80(t, insn)
		got, ok := TargetEZ80.Cost(f)
		if !ok {
			t.Errorf("%s: TargetEZ80 has no cost (ez80emu: %d cycles, %d bytes)", insn, want.T, want.Bytes)
			continue
		}
		if got != want {
			t.Errorf("%s: TargetEZ80 %d cycles %d bytes, ez80emu %d cycles %d bytes", insn, got.T, got.Bytes, want.T, want.Bytes)
		}
	}
}

// TestTargetEZ80SeqCost: the sequences the eZ80 emitter chooses between are
// priced in eZ80 cycles. A whole-pair copy through the stack (the only
// 24-bit pair copy in ADL) costs 8 cycles; a byte multiply with MLT staged
// through a saved BC (PUSH, LD C,A, MLT, LD A,C, POP) costs 16; the Z80
// prices of the same forms stay T-states.
func TestTargetEZ80SeqCost(t *testing.T) {
	cases := []struct {
		seq       []FormCount
		ez80, z80 int
	}{
		{[]FormCount{{FormPUSHrr, 1}, {FormPOPrr, 1}}, 8, 21},
		{[]FormCount{{FormLDrr, 2}}, 2, 8},
		{[]FormCount{{FormPUSHrr, 1}, {FormLDrr, 2}, {FormMLT, 1}, {FormPOPrr, 1}}, 16, 0},
		{[]FormCount{{FormLDHLnn, 1}, {FormLDnnHL, 1}}, 14, 32},
	}
	for _, c := range cases {
		got, ok := TargetEZ80.SeqCost(c.seq...)
		if !ok || got.T != c.ez80 {
			t.Errorf("eZ80 %v: %v %v, want %d cycles", c.seq, got, ok, c.ez80)
		}
		z, ok := TargetZ80.SeqCost(c.seq...)
		if c.z80 == 0 {
			if ok {
				t.Errorf("Z80 %v: priced %v, but the Z80 has no MLT", c.seq, z)
			}
		} else if !ok || z.T != c.z80 {
			t.Errorf("Z80 %v: %v %v, want %d T", c.seq, z, ok, c.z80)
		}
	}
}

// TestEZ80AllocPrices: the allocator prices derived from TargetEZ80 (eZ80
// cycles x allocUnitsPerCycle), and the part selection of TargetCosts.
func TestEZ80AllocPrices(t *testing.T) {
	p, ok := TargetEZ80.allocPricesFor()
	want := allocPrices{MemByte: 40, MemPair: 56, PairCopy: 32, CallSavePair: 32, CallSaveIndex: 40, CallSnapshot: 120, MulStage: 32}
	if !ok || p != want {
		t.Fatalf("eZ80 prices %+v %v, want %+v", p, ok, want)
	}
	for _, tg := range []*Target{nil, TargetZ80, TargetZ80N} {
		if _, ok := tg.allocPricesFor(); ok {
			t.Fatalf("%v has no prices of its own", tg)
		}
		if got, own := (Z80CostTable{Target: tg, TargetCosts: CostAllParts}).prices(); own || got != z80AllocPrices {
			t.Fatalf("%v: %+v %v", tg, got, own)
		}
	}
	got, own := Z80CostTable{Target: TargetEZ80, TargetCosts: CostMulStage}.prices()
	w := z80AllocPrices
	w.MulStage = 32
	if !own || got != w {
		t.Fatalf("mul-stage only: %+v %v", got, own)
	}
	if got, own := (Z80CostTable{Target: TargetEZ80}).prices(); own || got != z80AllocPrices {
		t.Fatalf("no parts: %+v %v", got, own)
	}
	// A memory home: the Z80 round trip (26 T + 2) becomes the eZ80 one.
	mem := PhysLoc{Kind: LocMem, Name: "mem"}
	if c := (Z80CostTable{Target: TargetEZ80, TargetCosts: CostMemHomes}).Cost(ClassGeneral, mem); c != 42 {
		t.Fatalf("eZ80 memory home %d, want 42", c)
	}
	if c := (Z80CostTable{Target: TargetEZ80, TargetCosts: CostMulStage}).Cost(ClassGeneral, mem); c != 28 {
		t.Fatalf("Z80-priced memory home %d, want 28", c)
	}
}
