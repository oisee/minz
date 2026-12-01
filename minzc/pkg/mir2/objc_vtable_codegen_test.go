package mir2_test

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/mir2"
)

// ObjC protocol vtable globals carry VtableSyms: function names whose
// addresses belong in the slots. The VM patches them into its heap at load;
// the Z80 emitter used to emit plain zero words (DW 0, 0), so a dynamic
// dispatch on Z80 jumped to address 0. Regression for the examples/objc
// dynamic.m / canvas_shapes.m / plasma.m z80 assert failures
// (`Drawable Circle{radius:7}.area() == 49` got -262).
func TestZ80VtableGlobalEmitsSymbols(t *testing.T) {
	m := &mir2.Module{Name: "objc_dyn"}
	f := m.AddFunc("Circle_area")
	f.Contract.Returns = []mir2.Return{{Ty: mir2.TyU16, Class: mir2.ClassPointer}}
	bld := mir2.NewBuilder(f)
	bld.SwitchToNewBlock("entry")
	zero := bld.Const(0, mir2.TyU16, mir2.ClassPointer)
	bld.Ret(zero)

	m.Globals = append(m.Globals, mir2.Global{
		Name:       "__vtable_Circle_Drawable",
		Ty:         mir2.NewArray(mir2.TyPtr, 2),
		VtableSyms: []string{"Circle_draw", "Circle_area"},
		Producer:   "c89.generateVtable",
	})

	lr := mir2.ComputeLiveness(f)
	ar := mir2.Allocate(f, lr, mir2.Z80CostTable{})
	asm := mustZ80Asm(mir2.Z80Codegen(m, ar))

	if !strings.Contains(asm, "DW Circle_area") || !strings.Contains(asm, "DW Circle_draw") {
		t.Errorf("vtable slots must be emitted as symbol addresses, got:\n%s", asm)
	}
	if strings.Contains(asm, "DW 0, 0") {
		t.Errorf("vtable slots must not be zero words, got:\n%s", asm)
	}
}
