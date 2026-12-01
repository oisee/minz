package mir2_test

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/mir2"
)

// An extern declaration without an address has no implementation on this
// target. The Z80 emitter used to emit only the label, so a CALL fell through
// into whatever function followed. It must emit a defined stub that returns
// zeroes. Regression for the examples/nanz/canvas_house.nanz z80 assert
// (execution limit exceeded while running off into unrelated code).
func TestZ80AddresslessExternStubReturns(t *testing.T) {
	m := &mir2.Module{Name: "externs"}

	u16fn := m.AddFunc("canvas_pixel")
	u16fn.Attrs.IsExtern = true
	u16fn.Attrs.NoImpl = true
	u16fn.Contract.Returns = []mir2.Return{{Ty: mir2.TyU16, Class: mir2.ClassPointer}}

	voidfn := m.AddFunc("canvas_clear")
	voidfn.Attrs.IsExtern = true
	voidfn.Attrs.NoImpl = true

	lr := mir2.ComputeLiveness(u16fn)
	ar := mir2.Allocate(u16fn, lr, mir2.Z80CostTable{})
	asm := mustZ80Asm(mir2.Z80Codegen(m, ar))

	for _, name := range []string{"canvas_pixel", "canvas_clear"} {
		idx := strings.Index(asm, name+":")
		if idx < 0 {
			t.Fatalf("missing label for %s:\n%s", name, asm)
		}
		tail := asm[idx:]
		if !strings.Contains(tail[:min(len(tail), 120)], "RET") {
			t.Errorf("%s: stub must RET instead of falling through:\n%s", name, tail[:min(len(tail), 120)])
		}
	}
	if !strings.Contains(asm, "LD HL, 0") {
		t.Errorf("u16-returning extern stub should return HL=0:\n%s", asm)
	}
}
