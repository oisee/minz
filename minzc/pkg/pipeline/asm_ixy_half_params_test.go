package pipeline

import (
	"testing"

	"github.com/minz/minzc/pkg/hir"
)

// ixyHalfParamsSource passes two bytes in named index-register halves next to
// three other register arguments. The template reads them back by name, so
// each must arrive in exactly the half its annotation names.
//
// @z80_ixh, @z80_ixl, @z80_iyh and @z80_iyl used to collapse into ClassIXY8,
// a class any of the four halves satisfies. The callee's allocation then put
// a in IXH and b in IXL, the caller followed that contract, and the template
// read the two values swapped (`LD IXL, IXH / LD IXH, A` at the call site).
const ixyHalfParamsSource = `fun five(@z80_ixl a: u8, @z80_ixh b: u8, @z80_de y: i16, @z80_iy s: i16, @z80_a t: u8) -> u8 {
    asm z80 (in IXL, IXH, DE, IY, A) (ret A) (clob A, F) {
        LD A, IXL
        SUB IXH
    }
}
fun four(@z80_iyh a: u8, @z80_iyl b: u8, @z80_ixh c: u8, @z80_ixl d: u8) -> u8 {
    asm z80 (in IYH, IYL, IXH, IXL) (ret A) (clob A, F) {
        LD A, IYH
        ADD A, A
        SUB IYL
        ADD A, A
        SUB IXH
        ADD A, A
        SUB IXL
    }
}
global ga: u8 = 5
global gb: u8 = 120
global gy: i16 = 200
global gs: i16 = -2
global gt: u8 = 77
fun call_five() -> u8 {
    return five(ga, gb, gy, gs, gt)
}
fun call_four() -> u8 {
    return four(ga, gb, gt, 3)
}
`

func TestAsmIXYHalfParamsArriveInTheirHalf(t *testing.T) {
	// five: 5 - 120 = 141 (mod 256).
	// four: ((5*2 - 120)*2 - 77)*2 - 3 = -597 = 171 (mod 256).
	src := ixyHalfParamsSource + `
assert call_five() == 141 via z80
assert call_four() == 171 via z80
`
	if stats := runNanzAsserts(t, src, "ixy_half_params.nanz"); stats != (hir.AssertStats{Executed: 2, Passed: 2}) {
		t.Fatalf("Z80 assert stats = %+v", stats)
	}
	runEZ80Native(t, "ixy_half_params.nanz", ixyHalfParamsSource+`
assert call_five() == 141
assert call_four() == 171
`)
}
