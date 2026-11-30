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
	if z80n.PointerBits != 16 || z80n.PairBits != 16 || len(z80n.Locs) != len(z80.Locs) {
		t.Fatal("z80n must keep the Z80 register file")
	}
	// Each target's table is bound to it (AllocTarget) and has no knob set:
	// the Z80 numbers for Z80 and Z80N.
	for _, tg := range []*Target{z80, z80n, TargetEZ80} {
		ct := tg.AllocCostTable()
		k, ok := AllocKnobs(ct)
		if !ok || AllocTarget(ct) != tg || k.Target != tg {
			t.Fatalf("%s: table %+v not bound to its target", tg.Name, ct)
		}
		k.Target = nil
		if k != (Z80CostTable{}) {
			t.Fatalf("%s: table knobs %+v", tg.Name, k)
		}
	}
	if AllocTarget(Z80CostTable{}) != z80 {
		t.Fatal("a table without a target is the Z80's")
	}
	for cls := RegClass(0); cls < 32; cls++ {
		for _, loc := range Z80PhysLocs {
			if a, b := z80n.AllocCostTable().Cost(cls, loc), (Z80CostTable{}).Cost(cls, loc); a != b {
				t.Fatalf("z80n cost %v %v = %d, Z80 %d", cls, loc, a, b)
			}
		}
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
