package mir2

import (
	"strings"
	"testing"
)

// ReprOf never gives a 24-bit pointer on a 16-bit-pair target, so the
// emitter's eZ80 width queries are false on the Z80 and the Z80N.
func TestValueReprOf(t *testing.T) {
	p24, p16 := PtrFor(24), PtrFor(16)
	cases := []struct {
		ty        Ty
		z80, ez80 ValueRepr
	}{
		{TyU8, ReprByte, ReprByte},
		{TyBool, ReprByte, ReprByte},
		{TyU16, ReprWord, ReprWord},
		{TyI16, ReprWord, ReprWord},
		{TyU24, ReprWide, ReprWide},
		{TyU32, ReprWide, ReprWide},
		{p16, ReprPtr16, ReprPtr24},
		{p24, ReprPtr16, ReprPtr24},
		{TyVoid, ReprNone, ReprNone},
		{nil, ReprNone, ReprNone},
	}
	for _, c := range cases {
		for _, tg := range []*Target{nil, TargetZ80, TargetZ80N} {
			if got := tg.ReprOf(c.ty); got != c.z80 {
				t.Errorf("%v on %v: %v, want %v", c.ty, tg, got, c.z80)
			}
		}
		if got := TargetEZ80.ReprOf(c.ty); got != c.ez80 {
			t.Errorf("%v on ez80: %v, want %v", c.ty, got, c.ez80)
		}
	}
}

// VerifyValueReprs rejects a narrow integer reaching a 24-bit pointer slot
// without a conversion, and a conversion whose stated source type disagrees
// with its source register; it accepts the explicit ext, a pointer read as a
// 16-bit integer, literals and a pointer moved through a u16.
func TestVerifyValueReprs(t *testing.T) {
	p24 := PtrFor(24)
	type build func(b *Builder)
	run := func(fn build) error {
		m := &Module{PointerBits: 24}
		f := m.AddFunc("f")
		b := NewBuilder(f)
		b.SwitchToNewBlock("entry")
		fn(b)
		AssignValueReprs(m, TargetEZ80)
		if err := VerifyValueReprs(m, TargetZ80); err != nil {
			t.Fatalf("checked on the Z80: %v", err)
		}
		return VerifyValueReprs(m, TargetEZ80)
	}
	wantErr := func(name, frag string, fn build) {
		t.Helper()
		if err := run(fn); err == nil || !strings.Contains(err.Error(), frag) {
			t.Errorf("%s: got %v, want an error containing %q", name, err, frag)
		}
	}
	wantOK := func(name string, fn build) {
		t.Helper()
		if err := run(fn); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	wantErr("u16 moved into a pointer", "flows into a ptr24 slot", func(b *Builder) {
		a := b.Param("a", TyU16, ClassPointer)
		p := b.Move(a, p24, ClassPointer)
		b.Load(p, TyU8, ClassAcc)
		b.Ret()
	})
	wantOK("u16 extended to a pointer", func(b *Builder) {
		a := b.Param("a", TyU16, ClassPointer)
		p := b.Ext(a, TyU16, p24, ClassPointer)
		b.Load(p, TyU8, ClassAcc)
		b.Ret()
	})
	wantErr("u16 block argument for a pointer parameter", "edge entry -> next", func(b *Builder) {
		a := b.Param("a", TyU16, ClassPointer)
		b.Jmp("next", a)
		next := b.SwitchToNewBlock("next")
		p := b.BlockParam(next, p24, ClassPointer)
		b.Load(p, TyU8, ClassAcc)
		b.Ret()
	})
	wantErr("conversion from a pointer type of a u16 register", "but r1 is word", func(b *Builder) {
		a := b.Param("a", TyU16, ClassPointer)
		b.Ext(a, p24, TyU32, ClassGeneral)
		b.Ret()
	})
	wantErr("pointer read as a wide integer", "as a wide integer", func(b *Builder) {
		p := b.Param("p", p24, ClassPointer)
		one := b.Const(1, TyU32, ClassGeneral)
		b.Add(p, one, TyU32, ClassGeneral)
		b.Ret()
	})
	wantOK("pointer read as a 16-bit integer", func(b *Builder) {
		p := b.Param("p", p24, ClassPointer)
		w := b.Move(p, TyU16, ClassGeneral)
		one := b.Const(1, TyU16, ClassGeneral)
		b.Add(w, one, TyU16, ClassGeneral)
		b.Ret()
	})
	wantOK("pointer moved through a u16 back into a pointer", func(b *Builder) {
		p := b.Param("p", p24, ClassPointer)
		w := b.Move(p, TyU16, ClassIndex)
		b.Jmp("next", w)
		next := b.SwitchToNewBlock("next")
		q := b.BlockParam(next, p24, ClassPointer)
		b.Load(q, TyU8, ClassAcc)
		b.Ret()
	})
	wantOK("literal into a pointer slot", func(b *Builder) {
		c := b.Const(0x4000, TyU16, ClassPointer)
		b.Jmp("next", c)
		next := b.SwitchToNewBlock("next")
		q := b.BlockParam(next, p24, ClassPointer)
		b.Load(q, TyU8, ClassAcc)
		b.Ret()
	})
	// A value whose recorded representation disagrees with its type.
	m := &Module{PointerBits: 24}
	f := m.AddFunc("f")
	b := NewBuilder(f)
	b.SwitchToNewBlock("entry")
	a := b.Param("a", TyU16, ClassPointer)
	b.Load(b.Ext(a, TyU16, p24, ClassPointer), TyU8, ClassAcc)
	b.Ret()
	AssignValueReprs(m, TargetEZ80)
	f.Reprs[a] = ReprPtr24
	if err := VerifyValueReprs(m, TargetEZ80); err == nil || !strings.Contains(err.Error(), "is recorded ptr24") {
		t.Errorf("stale representation: %v", err)
	}
}

// LowerADLConversions makes moves of the conversions that keep a value's
// bits in ADL (pointer to pointer, pointer to u16) and keeps the others.
func TestLowerADLConversions(t *testing.T) {
	p24, p16 := PtrFor(24), PtrFor(16)
	m := &Module{PointerBits: 24}
	f := m.AddFunc("f")
	b := NewBuilder(f)
	b.SwitchToNewBlock("entry")
	p := b.Param("p", p24, ClassPointer)
	a := b.Param("a", TyU16, ClassGeneral)
	b.Ext(p, p24, p16, ClassPointer)     // pointer -> pointer: move
	b.Trunc(p, p24, TyU16, ClassGeneral) // pointer -> u16: move
	b.Trunc(p, p24, TyU8, ClassGeneral)  // pointer -> u8: stays
	b.Ext(p, p24, TyU32, ClassGeneral)   // pointer -> u32: stays
	b.Ext(a, TyU16, p24, ClassPointer)   // u16 -> pointer: stays (widened)
	b.Ret()
	z := &Module{PointerBits: 24, Funcs: m.Funcs}
	LowerADLConversions(z, TargetZ80)
	for _, inst := range f.Blocks[0].Insts {
		if inst.Op == OpMove {
			t.Fatalf("lowered on the Z80: %s", DumpInst(inst))
		}
	}
	LowerADLConversions(m, TargetEZ80)
	want := []Op{OpMove, OpMove, OpTrunc, OpExt, OpExt}
	for i, inst := range f.Blocks[0].Insts {
		if inst.Op != want[i] {
			t.Errorf("inst %d: %s, want %s", i, DumpInst(inst), want[i])
		}
	}
}
