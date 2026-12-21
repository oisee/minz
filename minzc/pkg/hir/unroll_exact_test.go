package hir

import (
	"testing"

	"github.com/minz/minzc/pkg/mir2"
)

// TestUnrollConstantRanges copies a constant loop's body per turn with the
// loop variable replaced by its value and declarations renamed, and leaves
// loops it cannot copy alone.
func TestUnrollConstantRanges(t *testing.T) {
	u8 := mir2.TyU8
	lit := func(v int64) Expr { return &IntLitExpr{Val: v, Ty: u8} }
	body := &Block{Body: []Stmt{
		&VarDeclStmt{Name: "x", Ty: u8, Init: &VarRefExpr{Name: "k", Ty: u8}},
		&AssignStmt{Target: &VarRefExpr{Name: "s", Ty: u8}, Val: &BinExpr{Op: "+", L: &VarRefExpr{Name: "s", Ty: u8}, R: &VarRefExpr{Name: "x", Ty: u8}, Ty: u8}},
	}}
	breaking := &Block{Body: []Stmt{&BreakStmt{}}}
	b := &Block{Body: []Stmt{
		&ForRangeStmt{Var: "k", Start: lit(0), End: lit(3), Body: body},
		&ForRangeStmt{Var: "j", Start: lit(0), End: lit(3), Body: breaking},
		&ForRangeStmt{Var: "m", Start: lit(0), End: &VarRefExpr{Name: "n", Ty: u8}, Body: &Block{}},
	}}
	if n := UnrollConstantRanges(b, nil); n != 1 {
		t.Fatalf("unrolled %d loops, want 1", n)
	}
	copies, ok := b.Body[0].(*Block)
	if !ok || len(copies.Body) != 3 {
		t.Fatalf("first statement: %#v", b.Body[0])
	}
	for i, c := range copies.Body {
		blk := c.(*Block)
		decl := blk.Body[0].(*VarDeclStmt)
		if v, ok := decl.Init.(*IntLitExpr); !ok || v.Val != int64(i) {
			t.Fatalf("copy %d: init %#v", i, decl.Init)
		}
		ref := blk.Body[1].(*AssignStmt).Val.(*BinExpr).R.(*VarRefExpr)
		if ref.Name != decl.Name || decl.Name == "x" {
			t.Fatalf("copy %d: declaration %q, use %q", i, decl.Name, ref.Name)
		}
	}
	if _, ok := b.Body[1].(*ForRangeStmt); !ok {
		t.Fatal("a loop with break must stay a loop")
	}
	if _, ok := b.Body[2].(*ForRangeStmt); !ok {
		t.Fatal("a loop with a variable bound must stay a loop")
	}
}
