package mir2

import (
	"slices"
	"strings"
)

// FoldSignedRangeTests turns the short-circuit range test of a signed value
//
//	A: c1 = cmp.ge x, 0        ; br_if c1, B, F
//	B: c2 = cmp.lt x, K        ; br_if c2, T, F
//
// (either test first; x >= 0 also as x > -1, x < K also as x <= K-1) into
// one unsigned comparison in A: c = cmp.ult x, K ; br_if c, T, F. For
// 0 < K <= the signed maximum, 0 <= x < K (signed) holds exactly when the
// bit pattern of x read unsigned is below K: negative values read as at
// least 2^(w-1) > K. B must be entered only from A, hold nothing but
// constants before its test (they move to A, which then dominates B's
// successors in its place), and leave to the same F with the same
// arguments; both tests must feed only their branch. Returns the number of
// tests folded.
func FoldSignedRangeTests(f *Func) int {
	if f == nil || len(f.Blocks) < 2 {
		return 0
	}
	defs := map[Reg]*Inst{}
	types := map[Reg]Ty{}
	ndef := map[Reg]int{}
	for _, p := range f.Contract.Params {
		types[p.Reg] = p.Ty
		ndef[p.Reg]++
	}
	for _, b := range f.Blocks {
		for _, p := range b.Params {
			types[p.Dst] = p.Ty
			ndef[p.Dst]++
		}
		for _, x := range b.Insts {
			if x.Dst != NoReg {
				defs[x.Dst] = x
				types[x.Dst] = x.Ty
				ndef[x.Dst]++
			}
		}
	}
	uses := countRegUses(f)
	constOf := func(r Reg) (int64, bool) {
		x := defs[r]
		if x == nil || x.Op != OpConst || x.ClsHard || ndef[r] != 1 {
			return 0, false
		}
		return x.Imm, true
	}
	// half classifies a comparison: lower (x >= 0) or upper (x < K, K > 0)
	// bound of the signed value x.
	type half struct {
		x     Reg
		lower bool
		k     int64
	}
	classify := func(c *Inst) (half, bool) {
		if c == nil || c.Op != OpCmp || c.ClsHard || c.FlagsOnly || ndef[c.Dst] != 1 || uses[c.Dst] != 1 {
			return half{}, false
		}
		x := c.Src[0]
		t := types[x]
		if t != TyI16 && t != TyI8 || ndef[x] != 1 || c.SrcTy != nil && c.SrcTy.Width() != t.Width() {
			return half{}, false
		}
		v, ok := constOf(c.Src[1])
		if !ok {
			return half{}, false
		}
		w := uint(t.Width())
		v &= int64(1)<<w - 1
		if v >= int64(1)<<(w-1) {
			v -= int64(1) << w
		}
		max := int64(1)<<(w-1) - 1
		switch {
		case c.Cond == CmpGe && v == 0, c.Cond == CmpGt && v == -1:
			return half{x: x, lower: true}, true
		case c.Cond == CmpLt && v >= 1 && v <= max:
			return half{x: x, k: v}, true
		case c.Cond == CmpLe && v >= 0 && v < max:
			return half{x: x, k: v + 1}, true
		}
		return half{}, false
	}
	folded := 0
	for _, a := range f.Blocks {
		ta, ok := a.Term.(*TermBrIf)
		if !ok || len(a.Insts) == 0 {
			continue
		}
		c1 := a.Insts[len(a.Insts)-1]
		if c1.Dst != ta.Cond {
			continue
		}
		h1, ok := classify(c1)
		if !ok {
			continue
		}
		b := f.BlockByLabel(ta.Then)
		if b == nil || b == a || len(b.Params) != 0 || len(ta.ThenArgs) != 0 || countPredecessors(f, b.Label) != 1 || len(b.Insts) == 0 {
			continue
		}
		tb, ok := b.Term.(*TermBrIf)
		if !ok || tb.Else != ta.Else || !slices.Equal(tb.ElseArgs, ta.ElseArgs) || tb.Then == b.Label {
			continue
		}
		c2 := b.Insts[len(b.Insts)-1]
		if c2.Dst != tb.Cond {
			continue
		}
		h2, ok := classify(c2)
		if !ok || h2.x != h1.x || h1.lower == h2.lower {
			continue
		}
		pure := true
		for _, x := range b.Insts[:len(b.Insts)-1] {
			if x.Op != OpConst || x.ClsHard {
				pure = false
			}
		}
		if !pure {
			continue
		}
		k := h1.k
		if h2.k != 0 {
			k = h2.k
		}
		ut := TyU16
		if types[h1.x] == TyI8 {
			ut = TyU8
		}
		kr, cr := f.AllocReg(), f.AllocReg()
		l, fl := c1.SrcLine, c1.SrcFile
		insts := append([]*Inst{}, a.Insts[:len(a.Insts)-1]...)
		insts = append(insts, b.Insts[:len(b.Insts)-1]...)
		insts = append(insts,
			&Inst{Op: OpConst, Dst: kr, Imm: k, Ty: ut, Cls: ClassGeneral, SrcLine: l, SrcFile: fl},
			&Inst{Op: OpCmp, Dst: cr, Src: [2]Reg{h1.x, kr}, Cond: CmpUlt, SrcTy: ut, Ty: TyBool, Cls: ClassFlag, SrcLine: l, SrcFile: fl})
		a.Insts = insts
		a.Term = &TermBrIf{Cond: cr, Then: tb.Then, ThenArgs: tb.ThenArgs, Else: ta.Else, ElseArgs: ta.ElseArgs}
		b.Insts = nil
		b.Term = &TermUnreachable{}
		folded++
	}
	if folded > 0 {
		EliminateDeadBlocks(f)
	}
	return folded
}

// tryHighByteUnsignedCmp16: x <u K and x >=u K for a constant K whose low
// byte is zero depend on the high byte of x alone (x < K exactly when
// hi(x) < K>>8), so they are LD A,hi / CP K>>8 — from a static spill slot
// without loading the pair (FoldSignedRangeTests leaves `x < 16384` on a
// value passed in memory). Only for a branch-only compare with nothing
// live in A (the guards of tryBytewiseUnsignedCmp16).
func (g *z80cg) tryHighByteUnsignedCmp16(inst *Inst, lhs string) bool {
	if g.target == nil || !g.target.Applies(PolicyRangeTestFold) || inst.SrcTy != nil && regWidth(inst.SrcTy) != 16 {
		return false
	}
	if inst.Cond != CmpUlt && inst.Cond != CmpUge {
		return false
	}
	cv, ok := g.constVals[inst.Src[1]]
	if !ok {
		return false
	}
	k := cv & 0xFFFF
	if k&0xFF != 0 || k == 0 {
		return false
	}
	// A must hold nothing live (as for the bytewise compare): a value kept
	// in A, or one pending there, would be lost.
	if inst.Dst == NoReg || !g.branchOnlyCmp(inst) {
		return false
	}
	live := g.scratchLiveAfter(inst)
	for r := range live {
		if loc := g.loc(r); loc == "A" || loc == "AF" {
			return false
		}
	}
	if g.pendingAccReg != NoReg && live[g.pendingAccReg] || g.pendingFlagReg != NoReg && live[g.pendingFlagReg] {
		return false
	}
	switch {
	case strings.HasPrefix(lhs, "_spill_"):
		g.emitf("    LD A, (%s+1)", lhs)
	case lhs == "HL" || lhs == "DE" || lhs == "BC" || lhs == "IX" || lhs == "IY":
		g.emitf("    LD A, %s", highByte(lhs))
	default:
		return false
	}
	g.emitf("    CP %d", k>>8)
	g.invalidate("A")
	g.pendingAccReg = NoReg
	g.pendingFlagReg = inst.Dst
	g.lastFlagsLhs, g.lastFlagsRhs = "", ""
	delete(g.cmpSwapped, inst.Dst)
	delete(g.cmpNeedsTwo, inst.Dst)
	return true
}
