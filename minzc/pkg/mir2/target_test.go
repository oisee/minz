package mir2

import "testing"

func TestTargetDescriptions(t *testing.T) {
	for _, name := range []string{"", "z80", "z80n", "next", "ez80"} {
		if _, err := TargetByName(name); err != nil {
			t.Fatal(name, err)
		}
	}
	if _, err := TargetByName("6502"); err == nil {
		t.Fatal("unknown target accepted")
	}
	z80, _ := TargetByName("z80")
	z80n, _ := TargetByName("z80n")
	if z80.Features != 0 || z80.PointerBits != 16 || z80.PairBits != 16 {
		t.Fatalf("z80 = %+v", z80)
	}
	// Z80N = Z80 + features: same registers, widths and allocator costs.
	if z80n.PointerBits != 16 || z80n.PairBits != 16 || len(z80n.Locs) != len(z80.Locs) || z80n.AllocCostTable() != z80.AllocCostTable() || z80.AllocCostTable() != (Z80CostTable{}) {
		t.Fatal("z80n must keep the Z80 register file and allocator table")
	}
	for _, f := range []TargetFeature{FeatMulDE, FeatAddRegA, FeatAddRegImm, FeatBarrelShiftDE, FeatTestImm} {
		if !z80n.Has(f) || z80.Has(f) || TargetEZ80.Has(f) {
			t.Errorf("feature %b", f)
		}
	}
	var none *Target
	if none.Has(FeatMulDE) {
		t.Fatal("nil target is the Z80")
	}
	// Costs: Z80 base forms from z80timing everywhere, Z80N forms from the
	// pkg/z80n table only on Z80N.
	if c, ok := z80.Cost(FormADDHLrr); !ok || c != (InstrCost{11, 1}) {
		t.Fatalf("ADD HL,rr %v", c)
	}
	if _, ok := z80.Cost(FormMulDE); ok {
		t.Fatal("z80 has no MUL")
	}
	for f, want := range map[Form]InstrCost{FormMulDE: {8, 2}, FormADDrrA: {8, 2}, FormADDrrnn: {16, 4}, FormBarrelDE: {8, 2}, FormTESTn: {11, 3}, FormPUSHnn: {23, 4}} {
		if c, ok := z80n.Cost(f); !ok || c != want {
			t.Errorf("z80n form %d: %v want %v", f, c, want)
		}
	}
	if c, ok := z80n.SeqCost(FormCount{FormLDrr, 2}, FormCount{FormMulDE, 1}); !ok || c != (InstrCost{16, 4}) {
		t.Fatalf("SeqCost %v", c)
	}
}
