package hir

import (
	"testing"

	"github.com/minz/minzc/pkg/mir2"
)

// A local array used after a split point crosses the interface as the
// caller's array object (by address). C-style array declarations used to be
// refused by MIR2 verify ("incompatible type ptr for [8]u16"); the split-off
// function must read and write the caller's elements.
func TestSplitForwardsLocalArrayObject(t *testing.T) {
	for _, style := range []string{"c-u16", "c-u8", "legacy-u16", "legacy-u8"} {
		t.Run(style, func(t *testing.T) {
			elemTy := mir2.TyU16
			if style[len(style)-2:] == "u8" {
				elemTy = mir2.TyU8
			}
			arrTy := mir2.NewArray(elemTy, 4)
			decl := &VarDeclStmt{Name: "la", Ty: arrTy}
			base := Var("la", arrTy)
			if style[0] == 'l' {
				decl = &VarDeclStmt{Name: "la", Ty: elemTy, ArrayLen: 4}
				base = Var("la", elemTy)
			}
			elem := func(i int64) Expr {
				var e Expr = &IndexExpr{Base: base, Idx: U8(i), ElemTy: elemTy}
				if elemTy == mir2.TyU8 {
					e = &CastExpr{X: e, Ty: mir2.TyU16}
				}
				return e
			}
			slot := func(i int64) Expr { return &IndexExpr{Base: base, Idx: U8(i), ElemTy: elemTy} }
			narrow := func(e Expr) Expr {
				if elemTy == mir2.TyU8 {
					return &CastExpr{X: e, Ty: mir2.TyU8}
				}
				return e
			}
			f := &Func{Name: "arr", RetTy: mir2.TyU16, Params: []Param{{Name: "x", Ty: mir2.TyU16}}, Body: Blk(
				decl,
				&AssignStmt{Target: slot(1), Val: narrow(Var("x", mir2.TyU16))},
				&AssignStmt{Target: slot(2), Val: narrow(U16(7))},
				&AssignStmt{Target: slot(2), Val: narrow(&BinExpr{Op: "+", L: elem(2), R: elem(1), Ty: mir2.TyU16})},
				&ReturnStmt{Val: &BinExpr{Op: "+", L: elem(2), R: elem(1), Ty: mir2.TyU16}},
			)}
			m := &Module{Funcs: []*Func{f}}
			if err := Verify(m); err != nil {
				t.Fatal(err)
			}
			var sub *Func
			for _, c := range FindSplitPoints(f, []int{9, 9, 9, 9, 9}) {
				if c.splitAt == 2 {
					sub = ApplySplit(m, f, c)
				}
			}
			if sub == nil {
				t.Fatal("split at 2 not applied")
			}
			m.Funcs = append(m.Funcs, sub)
			mm := LowerModule(m)
			if err := mir2.Verify(mm); err != nil {
				t.Fatal(err)
			}
			for _, x := range []int64{0, 1, 300, 65535} {
				got, err := mir2.NewVM(mm).Call("arr", []mir2.Value{{I: x}})
				mask := int64(0xFFFF)
				if elemTy == mir2.TyU8 {
					mask = 0xFF
				}
				want := ((7+x)&mask + x&mask) & 0xFFFF
				if err != nil || len(got) != 1 || got[0].I != want {
					t.Fatalf("x=%d: got %v err %v, want %d", x, got, err, want)
				}
			}
		})
	}
}
