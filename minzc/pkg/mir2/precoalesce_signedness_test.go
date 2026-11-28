package mir2

import "testing"

// An edge that passes a u8 value into an i8 block parameter (C `a0 =
// (i8)a1`) must not merge the two names: the merged register carries one
// type, so the zero-extending byte mul of the u8 value in another branch
// read as a signed operand and the module was refused.
func TestPreallocCoalesceKeepsSignednessApart(t *testing.T) {
	f := &Func{Name: "f"}
	b := NewBuilder(f)
	b.SwitchToNewBlock("entry")
	x := b.Param("x", TyU8, ClassGeneral)
	k := b.Const(3, TyU8, ClassGeneral)
	v := b.Sub(x, k, TyU8, ClassGeneral)
	limit := b.Const(200, TyU8, ClassGeneral)
	big := b.Cmp(CmpUgt, v, limit, ClassFlag, false)
	b.BrIf(big, "square", nil, "signed", nil)
	b.SwitchToNewBlock("square")
	b.Ret(b.Mul(v, v, TyU16, ClassPointer))
	b.SwitchToNewBlock("signed")
	b.Jmp("next", v)
	next := b.SwitchToNewBlock("next")
	p := b.BlockParam(next, TyI8, ClassGeneral)
	b.Ret(b.Sext(p, TyI8, TyU16, ClassPointer))
	if err := verifySignedWordOperands(f); err != nil {
		t.Fatal(err)
	}
	PreallocCoalesce(f)
	if next.Params[0].Dst == v {
		t.Fatal("u8 argument merged into i8 block parameter")
	}
	if err := verifySignedWordOperands(f); err != nil {
		t.Fatal(err)
	}
	// Same-type byte edges still coalesce; word constants (C types them
	// i16) keep merging into u16 parameters as before.
	if !coalesceTypesAgree(TyU8, TyU8) || coalesceTypesAgree(TyU8, TyI8) || coalesceTypesAgree(TyU8, TyU16) || !coalesceTypesAgree(TyI16, TyU16) {
		t.Fatal("coalesceTypesAgree")
	}
}
