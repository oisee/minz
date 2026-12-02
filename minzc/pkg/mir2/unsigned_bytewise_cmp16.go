package mir2

import (
	"strconv"
	"strings"
)

// tryBytewiseUnsignedCmp16 lowers a branch-only unsigned 16-bit ordering
// through A instead of SBC HL, rr:
//
//	LD A, lo(lhs) / SUB lo(rhs) / LD A, hi(lhs) / SBC A, hi(rhs)   ; 16T for registers
//
// The final borrow is exactly lhs < rhs. Neither operand pair is written, so
// the PUSH HL / OR A / SBC HL, rr / POP HL save (40T) disappears when lhs is
// live after the comparison. Z is not the equality flag here, so only
// predicates read from carry are accepted; Ugt/Ule swap their operands.
//
// Signed orderings (Q03) use the same chain: the 8-bit SBC of the high bytes
// leaves S xor V = (lhs < rhs) for the 16-bit signed values, which the branch
// reads directly (emitSignedBranch); Gt/Le swap their operands, since Z is
// again not equality.
//
// A cond_ret is the other flag-only consumer: it reads the condition from F
// through condCode, which knows C/NC but not the branch's S xor V test, so
// a signed ordering there turns S xor V into carry with the high byte of
// the difference already in A (JP PO, +1 / CPL / RLA). The operand loaded
// into A (lhs after the swap) may also be a two-byte spill home: LD A,(nn)
// and LD A,(nn+1) leave the flags alone, so the borrow of SUB reaches SBC.
// Registers written: A and F only. These two forms are enabled on the eZ80.
func (g *z80cg) tryBytewiseUnsignedCmp16(inst *Inst) bool {
	signed := false
	switch inst.Cond {
	case CmpUlt, CmpUge, CmpUgt, CmpUle:
	case CmpLt, CmpGe, CmpGt, CmpLe:
		if !isSignedOrdering(inst) || regWidth(inst.SrcTy) != 16 {
			return false
		}
		signed = true
	default:
		return false
	}
	if inst.SrcTy != nil && regWidth(inst.SrcTy) != 16 {
		return false
	}
	if inst.Dst == NoReg || !g.flagOnlyCmp(inst) {
		return false
	}
	branch := g.branchOnlyCmp(inst)
	// The cond_ret and spill-home forms are enabled on the eZ80 only
	// (Z80/Z80N products stay as they were).
	if !branch && !g.wide24() {
		return false
	}
	lhsReg, rhsReg := inst.Src[0], inst.Src[1]
	swapped := inst.Cond == CmpUgt || inst.Cond == CmpUle || inst.Cond == CmpGt || inst.Cond == CmpLe
	if swapped {
		lhsReg, rhsReg = rhsReg, lhsReg
	}
	lhsLo, lhsHi, ok := g.bytewiseCmpOperand(lhsReg)
	lhsSpill := ""
	if !ok {
		if !g.wide24() {
			return false
		}
		if lhsSpill = g.bytewiseCmpSpill(lhsReg); lhsSpill == "" {
			return false
		}
	}
	rhsLo, rhsHi, ok := g.bytewiseCmpOperand(rhsReg)
	if !ok {
		return false
	}
	if _, c := g.constVals[lhsReg]; c {
		if _, c2 := g.constVals[rhsReg]; c2 {
			return false
		}
	}
	live := g.scratchLiveAfter(inst)
	for r := range live {
		if loc := g.loc(r); loc == "A" || loc == "AF" {
			return false
		}
	}
	if g.pendingAccReg != NoReg && live[g.pendingAccReg] {
		return false
	}
	if g.pendingFlagReg != NoReg && live[g.pendingFlagReg] {
		return false
	}
	if lhsSpill != "" {
		g.emitNativeSpillf(lhsSpill, 0, 1, false, "    LD A, (%s)", lhsSpill)
		g.emitf("    SUB %s", rhsLo)
		g.emitNativeSpillf(lhsSpill, 1, 1, false, "    LD A, (%s+1)", lhsSpill)
	} else {
		g.emitf("    LD A, %s", lhsLo)
		g.emitf("    SUB %s", rhsLo)
		g.emitf("    LD A, %s", lhsHi)
	}
	g.emitf("    SBC A, %s", rhsHi)
	if signed && !branch {
		// cond_ret: S xor V -> carry (A holds the high byte of lhs - rhs).
		idx := g.trampIdx
		g.trampIdx++
		g.emitf("    JP PO, .scarry_%d", idx)
		g.emit("    CPL")
		g.emitf(".scarry_%d:", idx)
		g.emit("    RLA")
	}
	g.invalidate("A")
	g.pendingAccReg = NoReg
	g.pendingFlagReg = inst.Dst
	g.lastFlagsLhs, g.lastFlagsRhs = "", ""
	if swapped {
		g.cmpSwapped[inst.Dst] = true
	} else {
		delete(g.cmpSwapped, inst.Dst)
	}
	delete(g.cmpNeedsTwo, inst.Dst)
	if signed && branch {
		g.setCmpBranchCC(inst.Dst, "signed")
	}
	return true
}

// bytewiseCmpSpill returns the spill home of a word operand that can be read
// a byte at a time with LD A,(nn): a plain (not TSMC) home of at least two
// bytes. "" otherwise.
func (g *z80cg) bytewiseCmpSpill(r Reg) string {
	if _, c := g.constVals[r]; c {
		return ""
	}
	if info, known := g.regInfo[r]; !known || info.Ty == nil || regWidth(info.Ty) != 16 {
		return ""
	}
	loc := g.loc(r)
	if !strings.HasPrefix(loc, "_spill_") || g.tsmcPairByAddr(loc) != nil || g.spillSlotWidth(loc) < 2 {
		return ""
	}
	return loc
}

// bytewiseCmpOperand names the low and high byte of a word operand as A-ALU
// operands: an immediate, a primary pair's halves, or IX/IY halves.
func (g *z80cg) bytewiseCmpOperand(r Reg) (lo, hi string, ok bool) {
	if cv, c := g.constVals[r]; c {
		v := uint16(cv)
		return strconv.Itoa(int(v & 255)), strconv.Itoa(int(v >> 8)), true
	}
	if info, known := g.regInfo[r]; !known || info.Ty == nil || regWidth(info.Ty) != 16 {
		return "", "", false
	}
	switch loc := g.loc(r); loc {
	case "BC", "DE", "HL", "IX", "IY":
		return lowByte(loc), highByte(loc), true
	}
	return "", "", false
}
