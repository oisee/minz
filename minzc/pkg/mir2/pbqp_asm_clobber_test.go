package mir2

import (
	"slices"
	"testing"

	"github.com/minz/minzc/pkg/z80effects"
)

// asmClobberFixture builds a function whose one value is read after an inline
// asm block that writes A, so the value is live across the block.  The block's
// clobber set is what z80AutoClobbers derives from "ADD A, 1".
func asmClobberFixture(t *testing.T, asmDst Reg) (*Func, ClassSet) {
	t.Helper()
	m := &Module{}
	f := m.AddFunc("asmclob")
	f.Attrs.HasAsm = true
	f.Contract.Returns = []Return{{Ty: TyU8, Class: ClassAcc}}
	var clobbers ClassSet
	clobbers.Add(ClassAcc)
	clobbers.Add(ClassGeneral)
	clobbers.Add(ClassFlag)
	b := f.NewBlock("entry")
	ins := []Reg{1}
	if asmDst != NoReg {
		ins = nil // a block with a result register reads its operands, not mutates them
	}
	b.Insts = []*Inst{
		{Op: OpConst, Dst: 1, Ty: TyU8, Imm: 7},
		{Op: OpAsm, Dst: asmDst, Ty: TyU8, Cls: ClassAcc,
			Asm: &AsmExtra{Template: "ADD A, 1", Ins: ins, Clobbers: clobbers}},
		{Op: OpConst, Dst: 2, Ty: TyU8, Imm: 1},
		{Op: OpAdd, Dst: 3, Ty: TyU8, Src: [2]Reg{1, 2}},
	}
	b.Term = &TermRet{Vals: []Reg{3}}
	if err := Verify(m); err != nil {
		t.Fatalf("fixture must verify: %v", err)
	}
	return f, clobbers
}

// TestAsmClobberExcludesLiveAcrossHomes: a value read after an asm block that
// writes A must not be homed anywhere the block writes — the template would
// silently overwrite it — but the registers the block leaves alone stay
// available: "ADD A, 1" writes A and F only, so the value keeps a register
// other than A instead of being forced into memory.
func TestAsmClobberExcludesLiveAcrossHomes(t *testing.T) {
	f, _ := asmClobberFixture(t, 4) // 4 is a fresh result register
	ct := Z80CostTable{}
	ar := PBQPAllocate(f, ComputeLiveness(f), ct)
	loc := ar.Locs[1]
	if locWrittenBy(z80effects.AF, loc) {
		t.Fatalf("%%r1 live across the asm block was homed in %v %q, which the template writes", loc.Kind, loc.Name)
	}
	if loc.Kind != LocReg {
		t.Fatalf("%%r1 should keep a register the template does not write, got %v %q", loc.Kind, loc.Name)
	}
}

// TestAsmClobberWritesExcludeExactHomes: the homes excluded for a value live
// across an analysable template are exactly those sharing a physical register
// with its writes, pairs and halves included.
func TestAsmClobberWritesExcludeExactHomes(t *testing.T) {
	cases := []struct {
		template string
		excluded []string // LocReg/LocIXY/LocIXY8/LocFlag names
	}{
		{"LD A, (x) / OUT (0xFE), A", []string{"A"}},
		{"ADD A, 1", []string{"A", "F"}},
		{"LD HL, 0", []string{"H", "L", "HL"}},
		{"LD L, 0", []string{"L", "HL"}},
		{"LD B, 3", []string{"B", "BC"}},
		{"LD IXL, 3", []string{"IX", "IXL"}},
		{"PUSH HL / LD HL, 0 / POP HL", nil}, // balanced save: HL comes back
	}
	ct := Z80CostTable{}
	for _, c := range cases {
		inst := &Inst{Op: OpAsm, Asm: &AsmExtra{Template: c.template, Clobbers: AllClasses}}
		a := asmAvoidOf(inst)
		if a.classes != 0 {
			t.Fatalf("%q: analysable template fell back to the class set", c.template)
		}
		for _, loc := range ct.Locs() {
			if loc.Kind != LocReg && loc.Kind != LocIXY && loc.Kind != LocIXY8 && loc.Kind != LocFlag {
				continue
			}
			want := slices.Contains(c.excluded, loc.Name)
			if got := asmAvoidsLoc(ct, a, loc); got != want {
				t.Errorf("%q: home %q excluded=%v, want %v", c.template, loc.Name, got, want)
			}
		}
		if asmAvoidsLoc(ct, a, PhysLoc{Kind: LocMem, Name: "mem"}) {
			t.Errorf("%q: memory must never be excluded", c.template)
		}
	}
	// A template that cannot be analysed keeps its declared class set.
	inst := &Inst{Op: OpAsm, Asm: &AsmExtra{Template: "CALL somewhere", Clobbers: AllClasses}}
	if a := asmAvoidOf(inst); a.classes != AllClasses || a.writes != 0 {
		t.Fatalf("unanalysable template: got %+v, want the declared classes", a)
	}
}

// TestAsmClobberInOutInputsExempt: a block with no result register can only
// affect the program through the registers it is handed, so its inputs are
// in-out — the template's write to the input's own register is the result, not
// a clobber of it.  `asm (in x) { RLCA }` keeps x in the accumulator.
func TestAsmClobberInOutInputsExempt(t *testing.T) {
	f, _ := asmClobberFixture(t, NoReg)
	ar := PBQPAllocate(f, ComputeLiveness(f), Z80CostTable{})
	if loc := ar.Locs[1]; loc.Kind != LocReg {
		t.Fatalf("in-out asm input was driven out of the registers, got %v %q", loc.Kind, loc.Name)
	}
}

// TestLocHomesClobbersIgnoresSpillSlots: absolute memory is the escape hatch
// that keeps a function whose template clobbers everything allocatable, so no
// clobber set may exclude it.  A frame slot is unsafe only when the template
// moves SP, which is what z80WrittenClasses maps a SP write to.
func TestLocHomesClobbersIgnoresSpillSlots(t *testing.T) {
	ct := Z80CostTable{}
	for _, loc := range ct.Locs() {
		if loc.Kind != LocMem {
			continue
		}
		if locHomesClobbers(ct, AllClasses, loc) {
			t.Fatalf("%v %q must never be treated as clobbered", loc.Kind, loc.Name)
		}
	}
	stack := PhysLoc{Kind: LocStack, Name: "stack"}
	var noStack ClassSet
	for c := RegClass(0); c < classCount; c++ {
		if c != ClassStack {
			noStack.Add(c)
		}
	}
	if locHomesClobbers(ct, noStack, stack) {
		t.Fatal("a frame slot is safe unless the template moves SP")
	}
	if !locHomesClobbers(ct, AllClasses, stack) {
		t.Fatal("a template that writes SP must exclude the frame slots")
	}
	if !locHomesClobbers(ct, AllClasses, PhysLoc{Kind: LocReg, Name: "A"}) {
		t.Fatal("AllClasses must exclude the accumulator")
	}
}
