package mir2

import "fmt"

// tryCarryInc emits `w = add x, ext(c)` for a carry predicate c (a word
// plus a 0/1 carry, as NarrowByteCarryWords leaves the step of a fraction)
// as JR NC,skip / INC rr at the extension, when the add immediately
// follows it in the block, x and the sum share one register pair that x
// leaves dead, the extension is read by the add alone and c is the pending
// carry. INC rr leaves the flags alone; the add is then not emitted.
func (g *z80cg) tryCarryInc(e *Inst) bool {
	if g.target == nil || !g.target.Applies(PolicyNarrowCarryWords) || g.curBlock == nil {
		return false
	}
	if e.SrcTy != TyBool || regWidth(e.Ty) != 16 || e.Src[0] != g.pendingFlagReg || e.Src[0] == NoReg {
		return false
	}
	idx := -1
	for i, x := range g.curBlock.Insts {
		if x == e {
			idx = i
		}
	}
	if idx < 0 || idx+1 >= len(g.curBlock.Insts) {
		return false
	}
	add := g.curBlock.Insts[idx+1]
	if add.Op != OpAdd || regWidth(add.Ty) != 16 || add.Dst == NoReg || add.ClsHard {
		return false
	}
	x := add.Src[0]
	if x == e.Dst {
		x = add.Src[1]
	} else if add.Src[1] != e.Dst {
		return false
	}
	if x == e.Dst || x == NoReg {
		return false
	}
	cc := g.condCode(g.fn, e.Src[0])
	skip := map[string]string{"C": "NC", "NC": "C"}[cc]
	if skip == "" {
		return false
	}
	dst := g.loc(add.Dst)
	if dst != g.loc(x) || dst != "HL" && dst != "DE" && dst != "BC" && dst != "IX" && dst != "IY" {
		return false
	}
	if _, ok := g.physOverride[x]; ok {
		return false
	}
	for r, loc := range g.physOverride {
		if r != x && (loc == dst || isPairReg(dst) && (loc == lowByte(dst) || loc == highByte(dst))) {
			return false
		}
	}
	after := g.regsLiveAfterInst(add)
	if after[x] || after[e.Dst] || after[e.Src[0]] {
		return false
	}
	// the extension feeds this add only
	for _, b := range g.fn.Blocks {
		for _, y := range b.Insts {
			if y == add {
				continue
			}
			for _, r := range y.Uses() {
				if r == e.Dst {
					return false
				}
			}
		}
		for _, r := range termRegUses(b.Term) {
			if r == e.Dst {
				return false
			}
		}
	}
	label := fmt.Sprintf(".carry_inc_%d", g.trampIdx)
	g.trampIdx++
	g.emitf("    JR %s, %s", skip, label)
	g.emitf("    INC %s", dst)
	g.emitf("%s:", label)
	g.invalidate(dst)
	if g.carryIncSkip == nil {
		g.carryIncSkip = map[*Inst]bool{}
	}
	g.carryIncSkip[add] = true
	return true
}

// carryIncSource: cmp's only reader is the zero extension right after it,
// which reads a pending predicate from the flags itself (tryCarryInc, or
// genExt's materialisation), so the comparison need not publish a byte.
func (g *z80cg) carryIncSource(cmp *Inst) bool {
	if g.target == nil || !g.target.Applies(PolicyNarrowCarryWords) || g.curBlock == nil {
		return false
	}
	idx := -1
	for i, x := range g.curBlock.Insts {
		if x == cmp {
			idx = i
		}
	}
	if idx < 0 || idx+1 >= len(g.curBlock.Insts) {
		return false
	}
	e := g.curBlock.Insts[idx+1]
	if e.Op != OpExt || e.SrcTy != TyBool || e.Src[0] != cmp.Dst {
		return false
	}
	for _, b := range g.fn.Blocks {
		for _, y := range b.Insts {
			if y == e {
				continue
			}
			for _, r := range y.Uses() {
				if r == cmp.Dst {
					return false
				}
			}
		}
		for _, r := range termRegUses(b.Term) {
			if r == cmp.Dst {
				return false
			}
		}
	}
	return true
}
