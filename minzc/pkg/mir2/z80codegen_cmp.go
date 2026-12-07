package mir2

import (
	"fmt"
	"slices"

	"github.com/minz/minzc/pkg/z80spec"
)

// emitFlagPredicateByte writes a canonical 0/1 bool to A from the current
// condition flags, including two-test predicates (C or Z, NC and NZ).
func (g *z80cg) emitFlagPredicateByte(cc string) {
	idx := g.trampIdx
	g.trampIdx++
	trueLabel := fmt.Sprintf(".bool_true_%d", idx)
	falseLabel := fmt.Sprintf(".bool_false_%d", idx)
	doneLabel := fmt.Sprintf(".bool_done_%d", idx)
	// Carry predicates materialize without branching. SBC A,A and NEG/INC A
	// keep C as it was, so a later branch on the same predicate still works.
	switch cc {
	case "C":
		g.emit("    SBC A, A")
		g.emit("    NEG")
		g.invalidate("A")
		return
	case "NC":
		g.emit("    SBC A, A")
		g.emit("    INC A")
		g.invalidate("A")
		return
	}
	switch cc {
	case "CLE":
		g.emitf("    JP C, %s", trueLabel)
		g.emitf("    JP Z, %s", trueLabel)
	case "CGT":
		g.emitf("    JP Z, %s", falseLabel)
		g.emitf("    JP C, %s", falseLabel)
		g.emitf("    JP %s", trueLabel)
	default:
		g.emitf("    JP %s, %s", cc, trueLabel)
	}
	g.emitf("%s:", falseLabel)
	g.emit("    LD A, 0")
	g.emitf("    JP %s", doneLabel)
	g.emitf("%s:", trueLabel)
	g.emit("    LD A, 1")
	g.emitf("%s:", doneLabel)
	g.invalidate("A")
}

// ── Compare ───────────────────────────────────────────────────────────────────

// flagStillNeeded uses instruction/CFG liveness, including call arguments and
// terminators. A newly defined comparison is not the previous pending value.
func (g *z80cg) flagStillNeeded(upcomingInst *Inst) bool {
	if g.curBlock == nil || upcomingInst == nil || upcomingInst.Dst == g.pendingFlagReg {
		return false
	}
	if g.regsLiveAfterInst(upcomingInst)[g.pendingFlagReg] {
		return true
	}
	for _, r := range upcomingInst.Uses() {
		if r == g.pendingFlagReg {
			return true
		}
	}
	return false
}

// accStillNeeded reports whether pendingAccReg is used as a source
// in any instruction AFTER upcomingInst in the current block, or by
// the block's terminal (e.g. passed as a block arg to a successor).
func (g *z80cg) accStillNeeded(upcomingInst *Inst) bool {
	if g.curBlock == nil {
		return false
	}
	seen := false
	for _, inst := range g.curBlock.Insts {
		if inst == upcomingInst {
			seen = true
			continue
		}
		if !seen {
			continue
		}
		for _, s := range inst.Src {
			if s == g.pendingAccReg {
				return true
			}
		}
	}
	// Also check the block terminal — block params are passed via term args
	// (e.g. TermBrIf passes acc through to the loop body block).
	if g.curBlock.Term != nil {
		for _, r := range g.curBlock.Term.termUses() {
			if r == g.pendingAccReg {
				return true
			}
		}
	}
	return false
}

// pickScratch8 returns an 8-bit scratch register that is not currently
// occupied by an operand, destination or value live after upcomingInst.
// Prefers E, H, L (unlikely to hold params) before D, B, C.
// Always excludes "A" and "F". Legacy multiplication callers retain the D
// fallback; preservation callers use freeScratch8 and handle exhaustion.
func (g *z80cg) pickScratch8(upcomingInst *Inst) string {
	if scratch := g.freeScratch8(upcomingInst); scratch != "" {
		return scratch
	}
	return "D" // legacy multiplication fallback; preservation must handle exhaustion
}

// freeScratch8 reports exhaustion rather than selecting an occupied register.
func (g *z80cg) freeScratch8(upcomingInst *Inst) string {
	live := g.regsLiveAfterInst(upcomingInst)
	for _, r := range g.instReads(upcomingInst) {
		live[r] = true
	}
	for _, r := range instWrites(upcomingInst) {
		live[r] = true
	}
	return g.freeScratch8Outside(live, nil)
}

// freeScratch8Outside returns an 8-bit register that holds none of the live
// values, no relocated value and none of the reserved locations, or "" when
// every candidate is occupied. A and F are never candidates.
func (g *z80cg) freeScratch8Outside(live map[Reg]bool, reserved []string) string {
	used := map[string]bool{"A": true, "F": true}
	mark := func(loc string) {
		used[loc] = true
		if isPairReg(loc) || isIXY(loc) {
			used[highByte(loc)] = true
			used[lowByte(loc)] = true
		}
	}
	for r := range live {
		mark(g.loc(r))
	}
	for _, loc := range g.physOverride {
		mark(loc)
	}
	for _, loc := range reserved {
		mark(loc)
	}
	for _, r := range []string{"E", "H", "L", "D", "B", "C", "IYH", "IYL", "IXH", "IXL"} {
		if !used[r] {
			return r
		}
	}
	return ""
}

// materializePendingFlag preserves a live predicate before another comparison
// overwrites F. Use its full condition (Z, C, NC, or compound), and retain A.
func (g *z80cg) materializePendingFlag(upcomingInst *Inst) {
	if g.pendingFlagReg == NoReg {
		return
	}
	if !g.flagStillNeeded(upcomingInst) {
		g.pendingFlagReg = NoReg
		return
	}
	scratch := g.freeScratch8(upcomingInst)
	if scratch == "" {
		scratch = g.spillLabel(g.pendingFlagReg)
	}
	g.emit("    PUSH AF")
	g.emitFlagPredicateByte(g.condCode(g.fn, g.pendingFlagReg))
	g.emitLD8(scratch, "A")
	g.emit("    POP AF")
	g.invalidate("A")
	g.invalidate(scratch)
	g.physOverride[g.pendingFlagReg] = scratch
	g.pendingFlagReg = NoReg
}

// materializePendingFlagForTerm gives the pending predicate a byte home when
// the terminator reads it as a value where F no longer holds it: after the
// test of another condition (BIT, OR A or the CP of a three-way branch), or
// in a trampoline, which is emitted after every block of the function. The
// scratch byte stays reserved until the terminator's copies have read it.
func (g *z80cg) materializePendingFlagForTerm(f *Func, t Term) {
	p := g.pendingFlagReg
	if p == NoReg || len(g.curBlock.Insts) == 0 {
		return
	}
	// A predicate allocated to a byte was written there by its comparison.
	if g.loc(p) != "F" {
		return
	}
	uses := func(regs []Reg) bool { return slices.Contains(regs, p) }
	switch t := t.(type) {
	case *TermBrIf:
		if !uses(t.ThenArgs) && !uses(t.ElseArgs) {
			return
		}
	case *TermBrIf2:
		if !uses(t.EqArgs) && !uses(t.LtArgs) && !uses(t.GtArgs) {
			return
		}
	case *TermDJNZ:
		if !uses(t.termUses()) {
			return
		}
	case *TermCondRet:
		// The return path follows the conditional jump directly, except for
		// the two-test "greater" condition, which moves it into a trampoline.
		inline := t.Cond == p && g.condCode(f, p) != "CGT"
		if !uses(t.ThenArgs) && (!uses(t.Vals) || inline) {
			return
		}
	default:
		return
	}
	// Every relocated value returns to its allocated register before the
	// terminator; the predicate's byte must not sit in one of them.
	var reserved []string
	for r := range g.physOverride {
		reserved = append(reserved, g.ar.Loc(r).Name)
	}
	last := g.curBlock.Insts[len(g.curBlock.Insts)-1]
	scratch := g.freeScratch8Outside(g.regsLiveAfterInst(last), reserved)
	if scratch == "" {
		scratch = g.spillLabel(p)
	}
	g.emit("    PUSH AF")
	g.emitFlagPredicateByte(g.condCode(f, p))
	g.emitLD8(scratch, "A")
	g.emit("    POP AF")
	g.invalidate("A")
	g.invalidate(scratch)
	g.physOverride[p] = scratch
	g.pendingFlagReg = NoReg
}

// flagReadError rejects a read of F as a byte when no predicate is pending:
// the flags then hold no known value of any virtual register.
func (g *z80cg) flagReadError() {
	if g.err == nil {
		g.err = fmt.Errorf("z80 codegen: %s: read of F as a byte with no pending flag predicate", g.fn.Name)
	}
}

// materializePendingAcc checks whether pendingAccReg (a ClassAcc value
// currently in A) is still needed after upcomingInst. If so, it saves A
// to a scratch register that is not currently holding any live value,
// and reroutes pendingAccReg via physOverride so the upcoming "LD A, imm"
// in genCmp does not clobber the live value.
func (g *z80cg) materializePendingAcc(upcomingInst *Inst) {
	if g.pendingAccReg == NoReg {
		return
	}
	if !g.accStillNeeded(upcomingInst) {
		g.pendingAccReg = NoReg
		return
	}
	scratch := g.freeScratch8(upcomingInst)
	if scratch == "" {
		// Every byte may belong to live pairs/counters. Never borrow D:
		// that would corrupt the high byte of a live invariant in DE.
		scratch = g.spillLabel(g.pendingAccReg)
	}
	g.emitLD8(scratch, "A")
	g.comment(fmt.Sprintf("materialize r%d (pendingAcc)", g.pendingAccReg))
	g.physOverride[g.pendingAccReg] = scratch
	g.pendingAccReg = NoReg
}

// saveAccForCondRet preserves a live accumulator before CMP replaces A.
// CFG liveness includes values carried through blocks without block parameters.
// The caller must defer a nonnil restoration when no scratch byte is free.
func (g *z80cg) saveAccForCondRet(cmpInst *Inst) func() {
	if g.fn == nil || g.curBlock == nil || g.loc(cmpInst.Src[0]) == "A" {
		return nil
	}
	// A byte comparison with a nonconstant RHS in A uses CP lhs below,
	// swapping the predicate instead of loading lhs into A. CP preserves A,
	// so relocating it would needlessly consume a scratch register (and the
	// exhausted-register fallback can overwrite a live word's high byte).
	lhs := g.loc(cmpInst.Src[0])
	_, rhsConstant := g.constVals[cmpInst.Src[1]]
	if g.loc(cmpInst.Src[1]) == "A" && !rhsConstant &&
		(isSimpleReg(lhs) || isIXYReg(lhs)) && lhs != "F" &&
		g.cmpBytePath(cmpInst, lhs, "A") {
		return nil
	}
	for r := range g.regsLiveAfterInst(cmpInst) {
		if r == cmpInst.Dst || g.loc(r) != "A" {
			continue
		}
		scratch := g.freeScratch8(cmpInst)
		if scratch == "" {
			if g.wordCmpSavesOwnScratch(cmpInst) {
				// genCmp16's SBC path wraps its body in saveWrittenScratch,
				// which saves A only if the body writes it; SBC HL,rr does not.
				return nil
			}
			// All bytes belong to live words/counters. Save A on the stack;
			// restore it through H without replacing the comparison's flags.
			return g.saveLiveScratch(cmpInst, "AF")
		}
		g.emitf("    LD %s, A    ; preserve live accumulator before CMP", scratch)
		g.physOverride[r] = scratch
		if g.pendingAccReg == r {
			g.pendingAccReg = NoReg
		}
		return nil
	}
	return nil
}

// wordCmpSavesOwnScratch reports that genCmp will hand inst to genCmp16's
// general SBC HL,rr path, whose body runs under saveWrittenScratch: every live
// register the emitted sequence writes, A included, is saved there. The early
// genCmp16 paths for a zero right operand (BIT 7 / LD A,hi / OR lo) write A
// outside that wrapper, so a constant 0 keeps the caller's save. It is asked
// only while A holds a live value, when tryBytewiseUnsignedCmp16 refuses.
func (g *z80cg) wordCmpSavesOwnScratch(inst *Inst) bool {
	if len(inst.Src) != 2 || g.ptr24(inst.Src[0]) || g.ptr24(inst.Src[1]) {
		return false
	}
	if g.wideComparisonOperand(inst, inst.Src[0]) || g.wideComparisonOperand(inst, inst.Src[1]) {
		return false
	}
	if cv, ok := g.constVals[inst.Src[1]]; ok && cv == 0 {
		return false
	}
	lhs, rhs := g.loc(inst.Src[0]), g.loc(inst.Src[1])
	if lhs == "A" || rhs == "A" {
		return false
	}
	return !g.cmpBytePath(inst, lhs, rhs)
}

func (g *z80cg) genCmp(inst *Inst) {
	if g.ptr24(inst.Src[0]) || g.ptr24(inst.Src[1]) {
		g.genADLPointerCmp(inst)
		return
	}
	if inst == g.shiftCarryCmp {
		if g.shiftCarryDeferred {
			return
		}
		if g.carryFrom != g.shiftCarryInst {
			g.err = fmt.Errorf("z80 codegen: shift carry lost before fused comparison in %s", g.fn.Name)
			return
		}
		cc := "C"
		if inst.Cond == CmpEq {
			cc = "NC"
		}
		g.cmpBranchCC[inst.Dst] = cc
		g.pendingFlagReg = inst.Dst
		return
	}
	if g.genFusedExtCmp16(inst) {
		return
	}
	if g.tryAddCarryCmp(inst) {
		return
	}
	if g.tryUnsignedPreservePairCmp(inst) {
		return
	}
	// CmpSubCarry / CmpSubCarryNot: carry flag set by the preceding SUB when
	// that SUB published its borrow (genSubCarryCmp) — carry encodes a < b (C)
	// or a >= b (NC). The predicate is pending like any other comparison, so a
	// later flag writer saves it and a byte read resolves its condition.
	if inst.Cond == CmpSubCarry || inst.Cond == CmpSubCarryNot {
		g.genSubCarryCmp(inst)
		return
	}
	// A zero test of a flag-return call result that dies here, read while
	// the result is the pending predicate in F: cmp.ne keeps the callee's
	// condition and cmp.eq inverts it. No instruction is needed.
	if cc, ok := g.flagResultZeroTest(inst); ok {
		g.cmpBranchCC[inst.Dst] = cc
		g.pendingFlagReg = inst.Dst
		return
	}
	// A live predicate is saved first: its byte conversion writes Z, which
	// withdraws a published zero result (zero_result_flags.go).
	g.materializePendingFlag(inst)
	// A zero test of a byte result whose producer left Z describing it, with
	// nothing since that writes Z: no instruction is needed.
	if g.zeroResultCmp(inst) {
		return
	}

	// Before emitting any flag-clobbering comparison instruction:
	// 1. Materialize any live ClassFlag register whose carry would be overwritten.
	// 2. Save any live ClassAcc register whose A value would be overwritten by
	//    the "LD A, imm" used to set up the CP operand.
	// 3. Preserve A values live through this block or needed by later instructions.
	// Relocated values use a free scratch register through physOverride; on
	// exhaustion, stack restoration preserves A and the new comparison flags.
	// (Step 1, materializePendingFlag, ran above.)
	// A fused BIT preserves A. Emit it before CP setup can relocate its live
	// source to an index half (which BIT cannot address). The fusion scan has
	// already suppressed the mask/zero producers, so a late CP fallback would
	// read values that were never materialized.
	if pat, ok := g.bitCmpPat[inst.Dst]; ok {
		if pat.useMem {
			ptr := g.loc(pat.ptrReg)
			restoreHL := func() {}
			if isSpill(ptr) {
				// The reload borrows HL. A value living there is saved around
				// the test; POP leaves the flags of BIT alone.
				restoreHL = g.saveLiveScratch(inst, "HL")
				g.emitf("    LD HL, (%s)   ; reload spilled ptr", ptr)
				g.invalidate("HL")
				ptr = "HL"
			}
			ok := g.emitBitMemOp("BIT", pat.bit, ptr, pat.byteOffset)
			restoreHL()
			if ok {
				g.pendingFlagReg = inst.Dst
				return
			}
		} else if pat.testMask != 0 {
			g.emitTestImm(g.loc(pat.srcReg), pat.testMask)
			g.pendingFlagReg = inst.Dst
			return
		} else {
			src := g.loc(pat.srcReg)
			src = selectBitReg(src, pat.byteOffset)
			if isSimpleReg(src) && !isSpill(src) && !isIXYReg(src) {
				g.emitf("    BIT %d, %s", pat.bit, src)
				g.pendingFlagReg = inst.Dst
				return
			}
		}
	}

	// A byte comparison against a right operand already in A can retain A:
	// CP lhs sets the reversed predicate without writing either operand.
	// Decide before relocating a live accumulator, otherwise the relocation
	// itself hides this opportunity and introduces save/restore moves.
	lhsBeforeSave, rhsBeforeSave := g.loc(inst.Src[0]), g.loc(inst.Src[1])
	_, lhsConstant := g.constVals[inst.Src[0]]
	_, rhsConstant := g.constVals[inst.Src[1]]
	_, bitPattern := g.bitCmpPat[inst.Dst]
	if rhsBeforeSave == "A" && lhsBeforeSave != "A" &&
		!lhsConstant && !rhsConstant && !bitPattern &&
		isSimpleReg(lhsBeforeSave) && lhsBeforeSave != "F" &&
		!isSignedOrdering(inst) && g.cmpBytePath(inst, lhsBeforeSave, rhsBeforeSave) {
		g.lastFlagsLhs, g.lastFlagsRhs = "", ""
		g.emit8ALU("CP", lhsBeforeSave)
		g.cmpSwapped[inst.Dst] = true
		swapped := inst.Cond.Swap()
		if swapped == CmpGt || swapped == CmpUgt || swapped == CmpLe || swapped == CmpUle {
			g.cmpNeedsTwo[inst.Dst] = true
		}
		g.pendingFlagReg = inst.Dst
		return
	}
	if g.tryWordSignZero(inst) {
		return
	}
	g.materializePendingAcc(inst)
	if restore := g.saveAccForCondRet(inst); restore != nil {
		defer restore()
	}

	lhs := g.loc(inst.Src[0])
	rhs := g.loc(inst.Src[1])

	// 32-bit DWord comparison: must dispatch before isPairReg (DWord locs also
	// have pair names like "HL", so they'd otherwise fall into genCmp16).
	if g.wideComparisonOperand(inst, inst.Src[0]) || g.wideComparisonOperand(inst, inst.Src[1]) {
		g.genCmp32(inst)
		return
	}

	// Z80 only supports SBC HL, rr for 16-bit flag-setting subtraction.
	if !g.cmpBytePath(inst, lhs, rhs) {
		g.genCmp16(inst)
		return
	}

	// CmpGt / CmpUgt and CmpLe / CmpUle are not directly expressible as a
	// single Z80 flag after a normal CP (which would need NC+NZ or C+Z).
	// Fix: force-swap the operands.
	//   CmpGt(a,b): a>b ↔ b<a → put b in A, CP a → C flag single-condition ✓
	//   CmpLe(a,b): a≤b ↔ b≥a → put b in A, CP a → NC flag single-condition ✓
	// Exception: rhs==0 is handled by the AND A path below (cmpAndZero mechanism
	// already returns NZ for Gt and Z for Le in condCode, so no swap needed).
	isGtOrLe := inst.Cond == CmpGt || inst.Cond == CmpUgt ||
		inst.Cond == CmpLe || inst.Cond == CmpUle
	if isGtOrLe {
		rhsIsZero := false
		if cv, ok := g.constVals[inst.Src[1]]; ok && cv == 0 && !isSignedOrdering(inst) {
			rhsIsZero = true
		}
		if !rhsIsZero {
			if lhs != "A" {
				// Force-swap: put rhs in A, emit CP lhs → single condition.
				//   CmpGt(a,b) → b<a → C flag ✓
				//   CmpLe(a,b) → b≥a → NC flag ✓
				if cv, ok := g.constVals[inst.Src[1]]; ok {
					g.emitf("    LD A, %d", cv)
					g.invalidate("A")
				} else if !g.holdsValue("A", rhs) {
					g.emitLDA(rhs)
				}
				g.emit8ALU("CP", lhs)
				g.normalizeSignedCmp(inst)
				g.cmpSwapped[inst.Dst] = true
				g.pendingFlagReg = inst.Dst
				return
			}
			// lhs IS "A": force-swap would clobber the live value in A.
			// When A dies here, SCF / SBC A, rhs computes a − b − 1, whose
			// borrow is exactly a ≤ b: one carry predicate instead of C-or-Z.
			if g.tryCarryUnsignedLeA(inst, rhs) {
				return
			}
			// Emit normally (A=lhs already, CP rhs); TermBrIf will use two JPs.
			g.cmpNeedsTwo[inst.Dst] = true
			// Fall through to normal CP code (which will find A=lhs and emit CP rhs).
		}
		// rhsIsZero: fall through to AND A path (cmpAndZero handles NZ/Z).
	}

	// Z80 CP instruction: computes A − operand and sets flags.
	// We need A = lhs, then CP rhs.
	//
	// Peephole: if rhs is a known constant, use CP imm8 directly.
	// This avoids an extra register load (e.g. LD C,0 / LD A,B / CP C
	// → LD A,B / CP 0), and the constant no longer needs to be
	// materialised into a register (eliminating a dead store).
	if cv, ok := g.constVals[inst.Src[1]]; ok {
		if !g.holdsValue("A", lhs) {
			g.emitLDA(lhs)
		}
		g.lastFlagsLhs = ""
		g.lastFlagsRhs = ""
		if cv == 0 && !isSignedOrdering(inst) {
			g.emit("    AND A") // AND A ≡ CP 0 for all flags; 1B/4T vs 2B/7T
			g.cmpAndZero[inst.Dst] = true
		} else {
			g.emitf("    CP %d", cv&0xFF)
		}
		g.normalizeSignedCmp(inst)
		// CP/AND A does not modify A; aliases remain valid.
		g.pendingFlagReg = inst.Dst
		return
	}

	// Two-address conflict: if rhs is already in A and lhs is elsewhere,
	// loading lhs into A would destroy rhs.
	// Fix: swap operands (emit CP lhs with A=rhs) and mark as swapped.
	// condCode() will invert the CmpCond to compensate.
	if rhs == "A" && lhs != "A" {
		// A already holds rhs. CP lhs computes A−lhs = rhs−lhs.
		// This is the swapped comparison; condCode will invert it.
		// For CmpLt/CmpGe (and unsigned variants), the equality case (A==lhs)
		// is not captured by a single carry flag after the reversal, so we need
		// two jumps (CGT/CLE) in TermBrIf.
		g.lastFlagsLhs = ""
		g.lastFlagsRhs = ""
		g.emit8ALU("CP", lhs)
		g.normalizeSignedCmp(inst)
		g.cmpSwapped[inst.Dst] = true
		swappedCond := inst.Cond.Swap()
		if swappedCond == CmpGt || swappedCond == CmpUgt ||
			swappedCond == CmpLe || swappedCond == CmpUle {
			g.cmpNeedsTwo[inst.Dst] = true
		}
		// CP does not modify A; aliases remain valid.
		g.pendingFlagReg = inst.Dst
		return
	}

	// Sub+Cmp flag fusion: if the immediately preceding instruction was
	// SUB with the same operands, the carry flag is already set correctly.
	//   CmpLt/CmpUlt  → C  (borrow from SUB)
	//   CmpGe/CmpUge  → NC (no borrow from SUB)
	// CRITICAL: check BEFORE loading lhs into A, because if r = Sub(a,b)
	// lives in A and lhs is somewhere else (e.g. B), emitLDA would overwrite
	// r.  The IAR abs_diff pattern depends on this: r must survive to the
	// return path after the comparison.
	subCmpFused := ((inst.Cond == CmpUlt || inst.Cond == CmpUge) ||
		((inst.Cond == CmpLt || inst.Cond == CmpGe) && !isSignedOrdering(inst))) &&
		g.lastFlagsLhs == lhs && g.lastFlagsRhs == rhs && g.subFlagsDescribeCmp(inst)
	if subCmpFused {
		// Flags valid from preceding SUB — skip both LD A and CP.
		g.pendingFlagReg = inst.Dst
		return
	}

	// Special case: rhs is currently in A but lhs is not.
	// We cannot emit "LD A, lhs; CP A" (overwrites rhs before compare).
	// Instead keep A=rhs and emit "CP lhs" — the comparison is reversed.
	// Record the swap so condCode inverts the condition.  The swapped condition
	// may require two jumps (CmpGt/CmpLe) to handle the equality case.
	if rhs == "A" && !g.holdsValue("A", lhs) {
		g.emit8ALU("CP", lhs)
		g.normalizeSignedCmp(inst)
		g.cmpSwapped[inst.Dst] = true
		swappedCond := inst.Cond.Swap()
		if swappedCond == CmpGt || swappedCond == CmpUgt ||
			swappedCond == CmpLe || swappedCond == CmpUle {
			g.cmpNeedsTwo[inst.Dst] = true
		}
		g.pendingFlagReg = inst.Dst
		return
	}

	// Coalescing: A already holds lhs — skip LD A, lhs.
	if !g.holdsValue("A", lhs) {
		g.emitLDA(lhs)
	}
	g.lastFlagsLhs = ""
	g.lastFlagsRhs = ""
	g.emit8ALU("CP", rhs)
	g.normalizeSignedCmp(inst)
	// CP does not modify A; aliases remain valid.
	g.pendingFlagReg = inst.Dst
}

// subFlagsDescribeCmp reports whether the carry left by the tracked byte SUB
// is the carry of this comparison. Equal operand locations are not enough: a
// location is a register, and the SUB's destination or a later constant may
// have been written into it since. The flags describe a compare only when it
// reads the very values the SUB read: the same operands, neither of them
// written between the SUB and the compare in this block.
func (g *z80cg) subFlagsDescribeCmp(inst *Inst) bool {
	sub := g.lastFlagsSub
	if sub == nil || g.curBlock == nil || len(sub.Src) < 2 || len(inst.Src) < 2 ||
		sub.Src[0] != inst.Src[0] || sub.Src[1] != inst.Src[1] ||
		sub.Dst == inst.Src[0] || sub.Dst == inst.Src[1] {
		return false
	}
	at := slices.Index(g.curBlock.Insts, inst)
	from := slices.Index(g.curBlock.Insts, sub)
	if at < 0 || from < 0 || from >= at {
		return false
	}
	for _, between := range g.curBlock.Insts[from+1 : at] {
		for _, w := range instWrites(between) {
			if w == inst.Src[0] || w == inst.Src[1] {
				return false
			}
		}
	}
	return true
}

// branchOnlyCmp requires an immediately consumed flag with no value uses, even
// on successor edges. Nothing may overwrite S/PV between subtraction and br_if.
func (g *z80cg) branchOnlyCmp(inst *Inst) bool {
	return comparisonBranchOnly(g.fn, g.curBlock, inst)
}

func comparisonBranchOnly(f *Func, b *Block, inst *Inst) bool {
	if b == nil || len(b.Insts) == 0 || b.Insts[len(b.Insts)-1] != inst {
		return false
	}
	term, ok := b.Term.(*TermBrIf)
	if !ok || term.Cond != inst.Dst {
		return false
	}
	uses := 0
	for _, block := range f.Blocks {
		for _, i := range block.Insts {
			for _, r := range i.Uses() {
				if r == inst.Dst {
					uses++
				}
			}
		}
		if block.Term != nil {
			for _, r := range block.Term.termUses() {
				if r == inst.Dst {
					uses++
				}
			}
		}
	}
	return uses == 1
}

// flagOnlyCmp is branchOnlyCmp that also accepts a cond_ret as the single
// consumer: both read the condition code straight from F (condCode).
func (g *z80cg) flagOnlyCmp(inst *Inst) bool {
	b := g.curBlock
	if g.branchOnlyCmp(inst) {
		return true
	}
	if b == nil || len(b.Insts) == 0 || b.Insts[len(b.Insts)-1] != inst {
		return false
	}
	term, ok := b.Term.(*TermCondRet)
	if !ok || term.Cond != inst.Dst {
		return false
	}
	uses := 0
	for _, block := range g.fn.Blocks {
		for _, i := range block.Insts {
			for _, r := range i.Uses() {
				if r == inst.Dst {
					uses++
				}
			}
		}
		if block.Term != nil {
			for _, r := range block.Term.termUses() {
				if r == inst.Dst {
					uses++
				}
			}
		}
	}
	return uses == 1
}

func (g *z80cg) setCmpBranchCC(r Reg, cc string) {
	if g.cmpBranchCC == nil {
		g.cmpBranchCC = make(map[Reg]string)
	}
	g.cmpBranchCC[r] = cc
}

// Native pairs allow a sign test without touching A or the operand.
func (g *z80cg) tryWordSignZero(inst *Inst) bool {
	if !isSignedOrdering(inst) || regWidth(inst.SrcTy) != 16 || !g.flagOnlyCmp(inst) {
		return false
	}
	cv, ok := g.constVals[inst.Src[1]]
	lhs := g.loc(inst.Src[0])
	if !ok || cv != 0 || (lhs != "HL" && lhs != "DE" && lhs != "BC") {
		return false
	}
	cc := "NZ"
	switch inst.Cond {
	case CmpLt:
	case CmpGe:
		cc = "Z"
	default:
		return false
	}
	g.emitf("    BIT 7, %s", highByte(lhs))
	g.setCmpBranchCC(inst.Dst, cc)
	g.pendingFlagReg = inst.Dst
	return true
}

func isSignedOrdering(inst *Inst) bool {
	if inst.SrcTy == nil || !IsSigned(inst.SrcTy) {
		return false
	}
	c := inst.Cond
	return c == CmpLt || c == CmpLe || c == CmpGt || c == CmpGe
}

// Z80 CP/SBC sets S and P/V for signed subtraction, but its carry is an
// unsigned borrow. Convert S xor V to carry while preserving Z (needed for
// <= and >). SCF/CCF preserve S, Z and P/V and do not change A or HL.
func (g *z80cg) normalizeSignedCmp(inst *Inst) {
	if !isSignedOrdering(inst) {
		return
	}
	if regWidth(inst.SrcTy) == 16 && g.branchOnlyCmp(inst) {
		g.setCmpBranchCC(inst.Dst, "signed")
		return
	}
	idx := g.trampIdx
	g.trampIdx++
	g.emitf("    JP M, .scmp_neg_%d", idx)
	g.emitf("    JP PE, .scmp_true_%d", idx)
	g.emitf("    JP .scmp_false_%d", idx)
	g.emitf(".scmp_neg_%d:", idx)
	g.emitf("    JP PO, .scmp_true_%d", idx)
	g.emitf(".scmp_false_%d:", idx)
	g.emit("    SCF")
	g.emit("    CCF")
	g.emitf("    JP .scmp_done_%d", idx)
	g.emitf(".scmp_true_%d:", idx)
	g.emit("    SCF")
	g.emitf(".scmp_done_%d:", idx)
}

// condCode returns the Z80 condition code for the virtual register holding
// the comparison result.  If genCmp swapped the operands, the condition
// is automatically inverted via CmpCond.Swap().
//
// For ClassFlag returns from CALL instructions, callFlags[cond] holds the
// agreed FlagCond directly — no AND A / CP 0 is needed at the call site.
func (g *z80cg) condCode(f *Func, cond Reg) string {
	if loc, ok := g.physOverride[cond]; ok && loc != "F" {
		return g.materializedCondCode(cond)
	}
	if cc := g.cmpBranchCC[cond]; cc != "" && cc != "signed" {
		return cc
	}
	// Fast path: call result with ClassFlag return — condition already in F.
	if fc, ok := g.callFlags[cond]; ok {
		return cmpCondCode(fc)
	}

	for _, b := range f.Blocks {
		for _, inst := range b.Insts {
			// A bool constant in F is SCF (true) or AND A (false): carry.
			if inst.Dst == cond && inst.Op == OpConst && g.loc(cond) == "F" {
				return "C"
			}
			if inst.Dst == cond && inst.Op == OpCmp {
				c := inst.Cond
				if g.cmpSwapped[cond] {
					c = c.Swap() // operands were swapped → invert condition
				}
				// When genCmp emitted AND A (rhs=0), carry is always 0.
				// Replace NC/C-based conditions with NZ/Z-based ones:
				//   CmpGt(n, 0) → n != 0 → NZ
				//   CmpGe(n, 0) → n >= 0 → always true → handled as NC (fine)
				//   CmpLt(n, 0) → never for unsigned → C (never fires)
				//   CmpLe(n, 0) → n == 0 → Z
				if g.cmpAndZero[cond] {
					switch c {
					case CmpGt, CmpUgt:
						return "NZ"
					case CmpLe, CmpUle:
						return "Z"
					}
				}
				if g.cmpNeedsTwo[cond] {
					switch c {
					case CmpGt, CmpUgt:
						return "CGT" // NC && NZ: JP Z,else; JP NC,then
					case CmpLe, CmpUle:
						return "CLE" // C || Z: JP C,then; JP Z,then
					}
				}
				return cmpCondCode(c)
			}
		}
	}
	return g.materializedCondCode(cond)
}

func (g *z80cg) materializedCondCode(cond Reg) string {
	// A block parameter or another materialized boolean carries a byte,
	// not the flags left by a predecessor's comparison. Test its location.
	loc := g.loc(cond)
	if loc == "F" {
		// F holds a predicate only for the flag producers handled by condCode.
		if g.err == nil {
			g.err = fmt.Errorf("z80 codegen: %s: r%d is allocated to F but has no known flag condition", g.fn.Name, cond)
		}
		return "NZ"
	}
	if loc == "B" || loc == "C" || loc == "D" || loc == "E" || loc == "H" || loc == "L" {
		g.emitf("    BIT 0, %s", loc)
	} else if loc == "A" {
		g.emit("    OR A")
	} else {
		// Preserve live A and HL without restoring stale flags.
		g.emit("    PUSH HL")
		g.emit("    PUSH AF")
		g.emitLD8("A", loc)
		g.emit("    OR A")
		g.emit("    POP HL")
		g.emit("    LD A, H")
		g.emit("    POP HL")
	}
	return "NZ" // materialized byte is nonzero exactly when true
}

// invertCC returns the Z80 condition code that is the logical negation of cc.
func invertCC(cc string) string {
	switch cc {
	case "Z":
		return "NZ"
	case "NZ":
		return "Z"
	case "C":
		return "NC"
	case "NC":
		return "C"
	case "PE":
		return "PO"
	case "PO":
		return "PE"
	case "M":
		return "P"
	case "P":
		return "M"
	}
	return cc
}

// cmpCondCode maps CmpCond → Z80 condition string.
func cmpCondCode(c CmpCond) string {
	switch c {
	case CmpEq:
		return "Z"
	case CmpNe:
		return "NZ"
	case CmpLt, CmpUlt, CmpSubCarry:
		return "C"
	case CmpGe, CmpUge, CmpSubCarryNot:
		return "NC"
	case CmpLe, CmpUle:
		// LE: JP Z / JP C — requires two jumps; emit Z for now (backend TODO).
		return "Z"
	case CmpGt, CmpUgt:
		return "NC"
	}
	return "NZ"
}

// genCmp16 emits a 16-bit comparison using SBC HL, rr.
//
// Z80 only provides SBC HL, rr for 16-bit arithmetic that sets flags.
// The sequence is:
//
//	OR A           ; clear carry (preserves A; sets S/Z/H/PV from A)
//	SBC HL, rr     ; HL = lhs − rhs − 0; sets C (borrow) and Z (equal)
//
// SBC is destructive (clobbers HL).  We save/restore HL with PUSH/POP so
// that lhs remains available for subsequent uses (e.g. the "return a" branch
// of min16).
//
// Conditions after SBC HL, rr (unsigned):
//
//	C flag set   → lhs < rhs (CmpUlt / CmpUge after negation)
//	Z flag set   → lhs == rhs
//
// Signed comparisons consumed only by br_if retain S/PV. Value consumers
// normalize S xor V to carry for the existing materialization contract.
func (g *z80cg) genCmp16(inst *Inst) {
	lhs := g.loc(inst.Src[0])
	rhs := g.loc(inst.Src[1])
	if cv, ok := g.constVals[inst.Src[1]]; ok && cv == 0 && isSignedOrdering(inst) &&
		regWidth(inst.SrcTy) == 16 && g.flagOnlyCmp(inst) && (isPairReg(lhs) || isIXY(lhs)) {
		hi := highByte(lhs)
		if isIXY(lhs) {
			g.emitf("    LD A, %s", hi)
			g.invalidate("A")
			hi = "A"
		}
		g.emitf("    BIT 7, %s", hi)
		cc := "NZ"
		switch inst.Cond {
		case CmpGe:
			cc = "Z"
		case CmpGt, CmpLe:
			idx := g.trampIdx
			g.trampIdx++
			g.emitf("    JRS NZ, .word_nonpositive_%d", idx)
			g.emitf("    LD A, %s", highByte(lhs))
			g.emitf("    OR %s", lowByte(lhs))
			g.emitf("    JRS .word_zero_done_%d", idx)
			g.emitf(".word_nonpositive_%d:", idx)
			g.emit("    XOR A")
			g.emitf(".word_zero_done_%d:", idx)
			if inst.Cond == CmpLe {
				cc = "Z"
			}
			g.invalidate("A")
		}
		g.setCmpBranchCC(inst.Dst, cc)
		g.pendingFlagReg = inst.Dst
		return
	}
	// Equality only needs the pair's combined zero flag. A was preserved by
	// genCmp; index halves are legal LD/OR operands too.
	if cv, ok := g.constVals[inst.Src[1]]; ok && cv == 0 &&
		(inst.Cond == CmpEq || inst.Cond == CmpNe) && (isPairReg(lhs) || isIXY(lhs)) {
		g.emitf("    LD A, %s", highByte(lhs))
		g.emitf("    OR %s", lowByte(lhs))
		g.invalidate("A")
		g.pendingFlagReg = inst.Dst
		return
	}
	if g.tryHighByteUnsignedCmp16(inst, lhs) {
		return
	}
	if g.tryBytewiseUnsignedCmp16(inst) {
		return
	}
	defer g.saveWrittenScratch(inst)()

	// CmpGt/CmpLe traditionally swap operands so SBC HL,rr gives the C flag
	// directly.  However, when lhs=HL and rhs=DE (common case), the swap
	// forces EX DE,HL before+after SBC — 2 extra bytes, 16 extra T-states.
	//
	// Optimisation: when lhs is already in HL, do NOT swap; compute lhs-rhs
	// directly and use a two-jump pattern (CGT/CLE) at the branch site.
	// Cost: same bytes in branch, but saves the two EX DE,HL around the SBC.
	isGtOrLe := inst.Cond == CmpGt || inst.Cond == CmpUgt ||
		inst.Cond == CmpLe || inst.Cond == CmpUle
	if isGtOrLe {
		if lhs == "HL" && isPairReg(rhs) {
			// lhs already in HL — skip swap, use CGT/CLE two-jump pattern.
			g.cmpNeedsTwo[inst.Dst] = true
			// Do NOT set cmpSwapped — we keep original operand order.
		} else {
			// Fallback: swap operands as before.
			lhs, rhs = rhs, lhs
			g.cmpSwapped[inst.Dst] = true
		}
	}

	// A byte lhs must not be extended into HL while rhs still lives there.
	// Likewise a byte rhs in H/L would be destroyed while loading a word lhs
	// into HL, and promoting it afterwards would subtract HL from itself.
	// Stage both values before changing either register (also covers D/E).
	if (rhs == "H" || rhs == "L") && lhs != "F" || rhs == "HL" && (isIXYReg(lhs) || (isSimpleReg(lhs) && !isPairReg(lhs) && lhs != "F")) {
		g.pushWord(lhs)
		g.pushWord(rhs)
		g.emit("    POP DE")
		g.emit("    POP HL")
		g.invalidate("DE")
		g.invalidate("HL")
		lhs, rhs = "HL", "DE"
	}
	// Guard: materialise F or 8-bit operands to proper 16-bit regs.
	if lhs == "F" {
		g.emit("    SBC A, A") // materialise flag to A
		g.emit("    LD L, A")
		g.emit("    LD H, 0")
		g.invalidate("A")
		g.invalidate("HL")
		lhs = "HL"
	} else if isIXYReg(lhs) {
		// IXH/IXL/IYH/IYL → zero-extend to HL via shadow A.
		g.emitMovViaAltA("L", lhs)
		g.emit("    LD H, 0")
		g.invalidate("HL")
		lhs = "HL"
	} else if isSimpleReg(lhs) && !isPairReg(lhs) {
		// 8-bit reg → zero-extend to HL
		g.emitLD8("L", lhs)
		g.emit("    LD H, 0")
		g.invalidate("HL")
		lhs = "HL"
	}
	if rhs == "F" || isIXYReg(rhs) || (isSimpleReg(rhs) && !isPairReg(rhs)) {
		// Already handled below in the SBC guard, but mark for safety.
	}

	// SBC HL, rr requires lhs in HL.  If lhs is already HL we proceed.
	// If rhs is HL and lhs is DE, EX DE,HL is the cheapest fix.
	// Otherwise move lhs byte-by-byte into HL.
	origLhs, origRhs := lhs, rhs
	if lhs != "HL" {
		if lhs == "DE" && rhs == "HL" {
			// Swap via EX DE,HL: after EX, HL=old_DE=lhs, DE=old_HL=rhs.
			g.emit("    EX DE, HL")
			g.invalidate("HL")
			g.invalidate("DE")
			lhs, rhs = "HL", "DE"
		} else if rhs == "HL" {
			// rhs is HL, lhs is BC or IX/IY.  Swap: save rhs(HL)→DE, load lhs→HL.
			if g.pairs24() {
				g.emit("    PUSH HL") // ADL: all 24 bits of rhs
				g.emit("    POP DE")
			} else {
				g.emitf("    LD D, H") // save rhs high into D
				g.emitf("    LD E, L") // save rhs low  into E
			}
			if isIXY(lhs) {
				// IX→HL: byte-copy invalid. Use PUSH/POP.
				g.emitf("    PUSH %s", lhs)
				g.emit("    POP HL")
			} else if isIXYReg(lhs) || (isSimpleReg(lhs) && !isPairReg(lhs)) {
				// 8-bit register: zero-extend to HL.
				g.emitMovViaAltA("L", lhs)
				g.emit("    LD H, 0")
			} else if isSpill(lhs) {
				g.loadSpill16("HL", lhs)
			} else if g.pairs24() {
				g.emitf("    PUSH %s", lhs)
				g.emit("    POP HL")
			} else {
				g.emitf("    LD H, %s", highByte(lhs))
				g.emitLD8("L", lowByte(lhs))
			}
			g.invalidate("HL")
			g.invalidate("DE")
			lhs, rhs = "HL", "DE"
		} else if isIXY(lhs) {
			// IX/IY → HL: byte-copy invalid (DD prefix conflict). Use PUSH/POP.
			g.emitf("    PUSH %s", lhs)
			g.emit("    POP HL")
			g.invalidate("HL")
			lhs = "HL"
		} else if isIXYReg(lhs) || (isSimpleReg(lhs) && !isPairReg(lhs)) {
			// 8-bit register (including IXH/IXL): zero-extend into HL.
			g.emitMovViaAltA("L", lhs)
			g.emit("    LD H, 0")
			g.invalidate("HL")
		} else if isSpill(lhs) {
			g.loadSpill16("HL", lhs)
			g.invalidate("HL")
		} else if g.pairs24() && isWholePair(lhs) {
			g.emitf("    PUSH %s", lhs)
			g.emit("    POP HL")
			g.invalidate("HL")
			lhs = "HL"
		} else {
			// Neither operand is HL; move lhs into HL byte-by-byte.
			g.emitf("    LD H, %s", highByte(lhs))
			g.emitLD8("L", lowByte(lhs))
			g.invalidate("HL")
			lhs = "HL"
		}
	}

	// Restore the original operand orientation after SBC. The wrapper
	// restores any live values overwritten by staging or subtraction.

	swappedDE := origRhs == "HL" && origLhs != "HL"

	// SBC HL, rr requires rhs to be a 16-bit register pair (BC/DE/HL/SP).
	// Guard against invalid operands: F, single 8-bit regs, IXY halves.
	if rhs == "F" {
		// Flag result used as 16-bit comparison operand — materialise to BC.
		g.emit("    SBC A, A") // A = 0xFF if carry, 0x00 if not
		g.emit("    LD C, A")
		g.emit("    LD B, 0")
		g.invalidate("A")
		rhs = "BC"
	} else if isIXYReg(rhs) {
		// IXH/IXL/IYH/IYL: load into BC via A.
		g.emitf("    LD A, %s", rhs)
		g.emit("    LD C, A")
		g.emit("    LD B, 0")
		g.invalidate("A")
		rhs = "BC"
	} else if isSimpleReg(rhs) && !isPairReg(rhs) {
		// 8-bit register: promote to pair (handles A→BC, others→parentPair).
		rhs = g.promote8toPair(rhs)
	} else if isIXY(rhs) {
		// IX/IY: push to HL would conflict. Push rhs → stack, pop to BC.
		g.emitf("    PUSH %s", rhs)
		g.emit("    POP BC")
		rhs = "BC"
	} else if isSpill(rhs) {
		// LocMem spill: SBC HL,$F0xx is not valid. Load to BC first.
		g.loadSpill16("BC", rhs)
		rhs = "BC"
	}

	// The selected-sequence wrapper preserves HL only when its original
	// value is live. POP restores it without disturbing comparison flags.
	g.emit("    OR A")
	g.emitSBCHL(rhs)

	if swappedDE {
		// EX leaves the comparison flags intact; live originals are restored
		// by the wrapper after signed-flag normalization.

		g.emit("    EX DE, HL")
		g.invalidate("HL")
		g.invalidate("DE")
	} else {
		g.invalidate("HL")
	}
	diff := "H"
	if swappedDE {
		diff = "D"
	}
	if !g.signedCarryFromDifference(inst, diff) {
		g.normalizeSignedCmp(inst)
	}
	g.pendingFlagReg = inst.Dst
}

// accumulatorLiveBesides is accumulatorHoldsLiveValue for a comparison: the
// comparison's own result, which is about to be in F, does not count.
func (g *z80cg) accumulatorLiveBesides(inst *Inst) bool {
	if g.fn == nil || g.curBlock == nil || g.liveness == nil || g.pendingAccReg != NoReg || g.pendingFlagReg != NoReg {
		return true
	}
	for r := range g.regsLiveAfterInst(inst) {
		if loc := g.loc(r); r != inst.Dst && (loc == "A" || loc == "AF" || loc == "F") {
			return true
		}
	}
	for _, r := range inst.Uses() {
		if loc := g.loc(r); loc == "A" || loc == "F" {
			return true
		}
	}
	for _, loc := range g.physOverride {
		if loc == "A" {
			return true
		}
	}
	return false
}

// signedCarryFromDifference turns S xor V of a 16-bit SBC whose difference's
// high byte is in hi into carry when the consumer needs carry (not a direct
// branch, which tests S and P/V itself) and A holds nothing live:
//
//	LD A, hi / JP PO, +1 / CPL / RLA
//
// bit 7 of A is S; on overflow the true sign is its complement; RLA moves it
// into carry. LD, JP, CPL and RLA leave Z as SBC set it (<= and > need it).
func (g *z80cg) signedCarryFromDifference(inst *Inst, hi string) bool {
	if !isSignedOrdering(inst) || regWidth(inst.SrcTy) != 16 || g.branchOnlyCmp(inst) || g.accumulatorLiveBesides(inst) {
		return false
	}
	idx := g.trampIdx
	g.trampIdx++
	g.emitf("    LD A, %s", hi)
	g.emitf("    JP PO, .scarry_%d", idx)
	g.emit("    CPL")
	g.emitf(".scarry_%d:", idx)
	g.emit("    RLA")
	g.invalidate("A")
	return true
}

// byteComparison reports whether comparison inst compares two 8-bit values,
// which is when a byte CP computes it. SrcTy, when present, is the comparison
// width. Without it (unsigned and equality compares) the operands may differ
// in width: the frontend compares an unsigned u8 with a u16 without an
// extension, and Grace narrow-arith narrows a compared bitwise op of
// zero-extended bytes to u8 while the other operand stays u16. The compare
// reads the stored values, so it is a byte compare only when both values are
// bytes: a register of at most 8 bits, or a constant whose stored value is in
// 0..255 (a u16 constant 255 still is; 256 is not — CP takes its low byte).
// computeDeadConsts shares this with genCmp through its own maps.
func byteComparison(inst *Inst, info map[Reg]RegInfo, consts map[Reg]int64, width func(Ty) int) bool {
	if inst.SrcTy != nil {
		return width(inst.SrcTy) <= 8
	}
	for _, r := range inst.Src {
		ri, known := info[r]
		if cv, constant := consts[r]; constant {
			if known && ri.Ty != nil && width(ri.Ty) > 0 && width(ri.Ty) < 64 {
				cv &= int64(1)<<width(ri.Ty) - 1
			}
			if cv < 0 || cv > 0xFF {
				return false
			}
			continue
		}
		if known && ri.Ty != nil && width(ri.Ty) > 8 {
			return false
		}
	}
	return true
}

// cmpBytePath is genCmp's choice between its byte CP paths and genCmp16 /
// genCmp32, for operands located in lhs and rhs. Look-aheads that place an
// operand for the next comparison (byteResultStaysInA, readsRelocatedLastUse,
// saveAccForCondRet) ask it with the locations genCmp will see, so they agree
// with the emitter. A pair location takes the word path; a byte immediate
// (Src[1] a constant 0..255) is compared with CP n whatever its home.
func (g *z80cg) cmpBytePath(inst *Inst, lhs, rhs string) bool {
	if g.wideComparisonOperand(inst, inst.Src[0]) || g.wideComparisonOperand(inst, inst.Src[1]) ||
		!byteComparison(inst, g.regInfo, g.constVals, regWidth) || isPairReg(lhs) {
		return false
	}
	cv, immediate := g.constVals[inst.Src[1]]
	byteImmediate := immediate && cv >= 0 && cv <= 255 && (isSimpleReg(lhs) || isIXYReg(lhs)) && lhs != "F"
	return !isPairReg(rhs) || byteImmediate
}

// wideComparisonOperand includes semantic widths for memory-backed u32 values.
func (g *z80cg) wideComparisonOperand(inst *Inst, r Reg) bool {
	if inst.SrcTy != nil && regWidth(inst.SrcTy) > 16 {
		return true
	}
	if info, ok := g.regInfo[r]; ok && info.Ty != nil && regWidth(info.Ty) > 16 {
		return true
	}
	return g.isDWord(r)
}

// genCmp32 snapshots operands before scratch writes, then compares bytes from
// most to least significant. Biasing the signed high byte gives signed ordering
// without overflowing subtraction. Final CP supplies full-value C and Z.
func (g *z80cg) genCmp32(inst *Inst) {
	g.emit("    PUSH IX")
	g.emit("    PUSH BC")
	g.emit("    PUSH AF")
	comparisonWidth := 32
	if isSignedOrdering(inst) && inst.SrcTy != nil {
		comparisonWidth = regWidth(inst.SrcTy)
	}
	pushedBytes := 0
	for _, r := range inst.Src {
		loc := g.loc(r)
		width := 32
		if info, ok := g.regInfo[r]; ok && info.Ty != nil {
			width = regWidth(info.Ty)
		}
		for i := 0; i < 4; i++ {
			if isSignedOrdering(inst) && i*8 >= comparisonWidth {
				// VM signExtend truncates BOTH operands at SrcTy width. The
				// preceding byte is its sign byte, regardless of operand type.
				if i*8 == comparisonWidth {
					g.emit("    RLCA")
					g.emit("    SBC A, A")
				}
			} else if i*8 >= width {
				g.emit("    LD A, 0")
			} else if cv, ok := g.constVals[r]; ok {
				g.emitf("    LD A, %d", uint64(cv)>>(8*i)&255)
			} else if isSpill(loc) {
				suffix := ""
				if i != 0 {
					suffix = fmt.Sprintf("+%d", i)
				}
				g.emitNativeSpillf(loc, i, 1, false, "    LD A, (%s%s)", loc, suffix)
			} else if isPairReg(loc) {
				if i >= 2 {
					g.emit("    EXX")
				}
				part := lowByte(loc)
				if i%2 != 0 {
					part = highByte(loc)
				}
				g.emitf("    LD A, %s", part)
				if i >= 2 {
					g.emit("    EXX")
				}
			} else if width <= 8 && (isSimpleReg(loc) || isIXYReg(loc)) && loc != "F" {
				if loc == "A" {
					// Read original A, before either operand's scratch snapshot.
					g.emit("    PUSH IX")
					g.emit("    LD IX, 0")
					g.emit("    ADD IX, SP")
					g.emitf("    LD A, (IX+%d)", g.stackSlot()+1+pushedBytes)
					g.emit("    POP IX")
				} else {
					g.emitf("    LD A, %s", loc)
				}
			} else {
				g.err = fmt.Errorf("wide comparison r%d has unsupported home %s", r, loc)
				return
			}
			g.emit("    PUSH AF")
			pushedBytes += g.stackSlot()
		}
	}
	g.emit("    LD IX, 0")
	g.emit("    ADD IX, SP")
	idx := g.trampIdx
	g.trampIdx++
	done := fmt.Sprintf(".wide_cmp_done_%d", idx)
	for i := 3; i >= 0; i-- {
		// A of the k-th PUSH AF from the top is at slot*k+1: the right
		// operand's byte i is k = 3-i, the left operand's k = 7-i.
		slot := g.stackSlot()
		g.emitf("    LD B, (IX+%d)", slot*(3-i)+1)
		if i == 3 && isSignedOrdering(inst) {
			g.emit("    LD A, B")
			g.emit("    XOR 128")
			g.emit("    LD B, A")
		}
		g.emitf("    LD A, (IX+%d)", slot*(7-i)+1)
		if i == 3 && isSignedOrdering(inst) {
			g.emit("    XOR 128")
		}
		g.emit("    CP B")
		if i != 0 {
			g.emitf("    JP NZ, %s", done)
		}
	}
	g.emitf("%s:", done)
	for i := 0; i < 8; i++ {
		g.emit("    POP BC")
	}
	// POP and LD retain the comparison flags while restoring original A.
	g.emit("    POP BC")
	g.emit("    LD A, B")
	g.emit("    POP BC")
	g.emit("    POP IX")
	g.invalidate("A")
	g.invalidate("BC")
	g.invalidate("IX")
	g.pendingFlagReg = inst.Dst
	if inst.Cond == CmpGt || inst.Cond == CmpUgt || inst.Cond == CmpLe || inst.Cond == CmpUle {
		g.cmpNeedsTwo[inst.Dst] = true
	}
}

// Comparisons can encode their result in Z, carry, or a two-flag predicate.
// A scalar copy must use that predicate, and must preserve a live A when
// writing another register (e.g. a short-circuit condition's block argument).
//
// accDead is the caller's proof that physical A holds nothing read after the
// copy; only then is the save omitted. Either way F leaves the copy as the
// predicate left it (the save neither restores nor disturbs F: PUSH, POP into
// a pair and LD keep flags), so C/NC stays valid for a later branch.
func (g *z80cg) emitKnownFlagCopy(dst string, width int, accDead bool) bool {
	if g.pendingFlagReg == NoReg {
		return false
	}
	pair := "BC"
	if dst == "BC" || dst == "B" || dst == "C" {
		pair = "HL"
	}
	if accDead && dst != "A" {
		g.emitFlagPredicateByte(g.condCode(g.fn, g.pendingFlagReg))
		g.emitMov(dst, "A", width)
		g.invalidate("A")
		g.invalidate(dst)
		return true
	}
	if dst != "A" {
		g.emitf("    PUSH %s", pair)
		g.emit("    PUSH AF")
	}
	g.emitFlagPredicateByte(g.condCode(g.fn, g.pendingFlagReg))
	g.emitMov(dst, "A", width)
	if dst != "A" {
		g.emitf("    POP %s", pair)
		g.emitf("    LD A, %s", highByte(pair))
		g.emitf("    POP %s", pair)
		g.invalidate(pair)
	}
	g.invalidate("A")
	g.invalidate(dst)
	return true
}

// accDeadOutside reports whether physical A is proved to hold nothing read
// after the current point, given live, every virtual register read after it.
// The proof: no pending accumulator (a value held in A without a home), no
// relocation into A, and no live register whose current or allocated home
// overlaps A. Values allocated elsewhere are untouched by a write of A; the
// shadow A' is not written. Without liveness the answer is false.
func (g *z80cg) accDeadOutside(live map[Reg]bool) bool {
	if g.fn == nil || g.curBlock == nil || g.ar == nil || g.pendingAccReg != NoReg {
		return false
	}
	inA := func(loc string) bool { return loc == "A" || z80spec.Overlaps(loc, "A") }
	for _, loc := range g.physOverride {
		if inA(loc) {
			return false
		}
	}
	for r := range live {
		if inA(g.loc(r)) || inA(g.ar.Loc(r).Name) {
			return false
		}
	}
	return true
}

// accDeadAfterInst proves A dead for a flag copy emitted inside inst: nothing
// live after inst is in A and, when operandsFollow (the copy precedes the
// code that reads inst's operands), none of inst's operands is in A either.
func (g *z80cg) accDeadAfterInst(inst *Inst, operandsFollow bool) bool {
	if g.curBlock == nil {
		return false
	}
	live := g.regsLiveAfterInst(inst)
	if operandsFollow {
		for _, r := range g.instReads(inst) {
			live[r] = true
		}
	}
	return g.accDeadOutside(live)
}

// publishShiftCarry binds the predicate to the actual shift, after all its
// operand setup and any old pending predicate materialization have finished.
func (g *z80cg) publishShiftCarry(inst *Inst) {
	if inst != g.shiftCarryInst {
		return
	}
	g.carryFrom = inst
	if g.shiftCarryDeferred {
		cc := "C"
		if g.shiftCarryCmp.Cond == CmpEq {
			cc = "NC"
		}
		g.cmpBranchCC[g.shiftCarryCmp.Dst] = cc
		g.pendingFlagReg = g.shiftCarryCmp.Dst
	}
}

// tryCarryUnsignedLeA lowers an unsigned a ≤ b / a > b with a in a dying A as
// SCF / SBC A, b. The borrow of a − b − 1 is a ≤ b, so the predicate is C (≤)
// or NC (>), materializable without branches. Z does not carry equality.
func (g *z80cg) tryCarryUnsignedLeA(inst *Inst, rhs string) bool {
	if isSignedOrdering(inst) || (inst.SrcTy != nil && regWidth(inst.SrcTy) > 8) {
		return false
	}
	cc := "C"
	switch inst.Cond {
	case CmpLe, CmpUle:
	case CmpGt, CmpUgt:
		cc = "NC"
	default:
		return false
	}
	operand := ""
	if cv, ok := g.constVals[inst.Src[1]]; ok {
		operand = fmt.Sprintf("%d", cv&0xFF)
	} else if isSimpleReg(rhs) && !isPairReg(rhs) && rhs != "A" && rhs != "F" {
		operand = rhs
	} else {
		return false
	}
	for r := range g.regsLiveAfterInst(inst) {
		if loc := g.loc(r); loc == "A" || loc == "AF" {
			return false
		}
	}
	if g.pendingAccReg != NoReg && g.pendingAccReg != inst.Src[0] {
		return false
	}
	g.lastFlagsLhs, g.lastFlagsRhs = "", ""
	g.emit("    SCF")
	g.emitf("    SBC A, %s", operand)
	g.invalidate("A")
	g.cmpBranchCC[inst.Dst] = cc
	delete(g.cmpNeedsTwo, inst.Dst)
	delete(g.cmpSwapped, inst.Dst)
	g.pendingFlagReg = inst.Dst
	return true
}
