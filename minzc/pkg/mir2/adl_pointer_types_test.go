package mir2

import (
	"strings"
	"testing"
)

// The ADL pointer verifier fails the compile when a pointer has a two-pair
// home, an address is not pointer-typed, or a pointer add without a typed
// pointer operand reaches emission; the repair pass turns the frontend
// shapes behind F01-F04 into typed ptr_adds.
func TestADLPointerRepairAndVerify(t *testing.T) {
	build := func() (*Module, *Func, *Builder) {
		m := &Module{PointerBits: 24, NarrowAddressOffsets: true}
		f := m.AddFunc("f")
		b := NewBuilder(f)
		b.SwitchToNewBlock("entry")
		return m, f, b
	}
	p24 := PtrFor(24)

	// add(ptr-typed literal, ptr): the literal is the offset (F01).
	m, f, b := build()
	lit := b.Const(2, p24, ClassPointer)
	p := b.Const(0x050000, TyU24, ClassGeneral) // an address constant typed u24 (F02/F03)
	sum := b.Add(lit, p, p24, ClassPointer)
	b.Load(sum, TyU8, ClassAcc)
	if err := RepairADLPointerTypes(m); err != nil {
		t.Fatal(err)
	}
	add := f.Blocks[0].Insts[2]
	if add.Op != OpPtrAdd || add.Src[0] != p || add.Src[1] != lit {
		t.Fatalf("repair: %s", DumpInst(add))
	}
	if d := f.Blocks[0].Insts[1]; !IsPointer(d.Ty) {
		t.Fatalf("address constant not retyped: %s", DumpInst(d))
	}
	if d := f.Blocks[0].Insts[0]; IsPointer(d.Ty) {
		t.Fatalf("offset literal still a pointer: %s", DumpInst(d))
	}

	// A pointer in a two-pair home is refused.
	ar := &AllocResult{Locs: map[Reg]PhysLoc{p: {Kind: LocDWord, Name: "HL"}}}
	if err := VerifyADLPointers(m, ar); err == nil || !strings.Contains(err.Error(), "two-pair home") {
		t.Fatalf("two-pair pointer accepted: %v", err)
	}

	// An address that is a 24-bit integer value (not a constant) is refused.
	m, _, b = build()
	x := b.Const(1, TyU24, ClassGeneral)
	y := b.Add(x, x, TyU24, ClassGeneral)
	b.Load(y, TyU8, ClassAcc)
	if err := RepairADLPointerTypes(m); err == nil {
		t.Fatal("u24 integer address accepted")
	}

	// A 16-bit integer used as an address gets an explicit zero extension.
	m, f, b = build()
	w := b.Const(0x4000, TyU16, ClassGeneral)
	w2 := b.Add(w, w, TyU16, ClassGeneral)
	b.Load(w2, TyU8, ClassAcc)
	if err := RepairADLPointerTypes(m); err != nil {
		t.Fatal(err)
	}
	if e := f.Blocks[0].Insts[2]; e.Op != OpExt || !IsPointer(e.Ty) {
		t.Fatalf("no widening before a 16-bit address: %s", DumpInst(e))
	}
	if err := VerifyADLPointers(m, &AllocResult{Locs: map[Reg]PhysLoc{}}); err != nil {
		t.Fatal(err)
	}
}
