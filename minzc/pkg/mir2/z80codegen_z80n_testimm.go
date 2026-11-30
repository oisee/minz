package mir2

import (
	"fmt"
	"math/bits"
)

// Z80N TEST n (ADR 0056 stage A): the flags of AND n without writing A.
// `cmp eq/ne (and x, m), 0` with a multi-bit byte mask, x in A and live after
// the compare, is one TEST m instead of saving A around AND m (BIT already
// takes single-bit masks on every target).

// testImmAdmissible reports whether the mask test feeding cmp takes TEST n:
// the target has it, x is a byte in A that is live after cmp, and TEST costs
// less than AND n plus the save and restore of A.
func (g *z80cg) testImmAdmissible(cmp *Inst, x Reg, mask uint16) bool {
	if !g.target.Has(FeatTestImm) || mask > 0xFF || bits.OnesCount16(mask) < 2 {
		return false
	}
	if info, ok := g.regInfo[x]; !ok || info.Ty == nil || info.Ty.Width() != 8 {
		return false
	}
	if g.loc(x) != "A" || !g.regsLiveAfterInst(cmp)[x] {
		return false
	}
	test, ok := g.target.Cost(FormTESTn)
	if !ok {
		return false
	}
	and, _ := g.target.SeqCost(FormCount{FormANDn, 1}, FormCount{FormLDrr, 2})
	return g.cheaper(test, and)
}

// emitTestImm sets Z as (src & mask) == 0 without writing src: TEST mask
// when src is A, otherwise (a relocation moved the byte after admission) a
// chain of BIT tests that leaves NZ as soon as one bit is set.
func (g *z80cg) emitTestImm(src string, mask byte) {
	if src == "A" {
		g.emitf("    TEST %d", mask)
		g.lastFlagsLhs, g.lastFlagsRhs = "", ""
		g.invalidate("F")
		return
	}
	if !isSimpleReg(src) || isSpill(src) || isIXYReg(src) || isPairReg(src) {
		g.err = fmt.Errorf("z80 codegen: %s: TEST mask operand moved to %s", g.fn.Name, src)
		return
	}
	done := fmt.Sprintf(".%s_test_%d", sanitizeIdent(g.fn.Name), g.trampIdx)
	g.trampIdx++
	last := 7 - bits.LeadingZeros8(mask)
	for b := 0; b <= last; b++ {
		if mask&(1<<b) == 0 {
			continue
		}
		g.emitf("    BIT %d, %s", b, src)
		if b != last {
			g.emitf("    JR NZ, %s", done)
		}
	}
	g.emitf("%s:", done)
	g.lastFlagsLhs, g.lastFlagsRhs = "", ""
	g.invalidate("F")
}
