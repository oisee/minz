package mir2

// Z80N ADD HL/DE/BC,A (ADR 0056 stage A): a word plus a zero-extended byte in
// A, 8 T-states. Carry is undefined afterwards on some cores and the other
// flags are kept (pkg/z80n REFERENCE.md Z1), so the form is used only where
// the add's flags are not observed (genWideningByteAdd's precondition).

// genAddRegA emits add16(acc, ext_u8(x)) into dst as ADD dst,A when the
// target has it and it costs less than the Z80 forms. It reports false,
// emitting nothing, otherwise.
func (g *z80cg) genAddRegA(ext, add *Inst, acc Reg) bool {
	if !g.target.Has(FeatAddRegA) {
		return false
	}
	dst, src, accLoc := g.loc(add.Dst), g.loc(ext.Src[0]), g.loc(acc)
	if dst != "HL" && dst != "DE" && dst != "BC" {
		return false
	}
	if _, c := g.constVals[acc]; c || g.deadConsts[acc] {
		return false
	}
	copyAcc := accLoc != dst
	if copyAcc && accLoc != "HL" && accLoc != "DE" && accLoc != "BC" {
		return false
	}
	switch src {
	case "A", "B", "C", "D", "E", "H", "L", "IXH", "IXL", "IYH", "IYL":
	default:
		return false
	}
	// A is the operand register; a different value living in A after the
	// add (or a flag) would have to be saved around it.
	for r := range g.regsLiveAfterInst(add) {
		if r == add.Dst || g.deadConsts[r] {
			continue
		}
		if l := g.loc(r); l == "F" || src != "A" && l == "A" {
			return false
		}
	}
	if src != "A" && (g.pendingAccReg != NoReg || g.byteLiveAfter(add, "A")) {
		return false
	}
	seq := []FormCount{{FormADDrrA, 1}}
	if src != "A" {
		seq = append(seq, FormCount{FormLDrr, 1})
	}
	if copyAcc {
		seq = append(seq, FormCount{FormLDrr, 2})
	}
	mine, ok := g.target.SeqCost(seq...)
	// The Z80 form: LD lo,x / LD hi,0 / ADD HL,rr (plus the move into HL
	// for another destination).
	z80, _ := g.target.SeqCost(FormCount{FormLDrr, 1}, FormCount{FormLDrn, 1}, FormCount{FormADDHLrr, 1})
	if !ok || !g.cheaper(mine, z80) {
		return false
	}
	g.comment("widening byte add (Z80N ADD rr,A)")
	// x is read into A before the copy of acc can overwrite it in dst.
	if src != "A" {
		g.emitLD8("A", src)
	}
	if copyAcc {
		g.emitf("    LD %s, %s", highByte(dst), highByte(accLoc))
		g.emitf("    LD %s, %s", lowByte(dst), lowByte(accLoc))
	}
	g.emitf("    ADD %s, A", dst)
	g.lastFlagsLhs, g.lastFlagsRhs = "", ""
	g.invalidate("A")
	g.invalidate("F")
	g.invalidate(dst)
	return true
}

// primaryPair reports whether loc is HL, DE or BC: the destinations of the
// Z80N ADD rr,A and ADD rr,nn.
func primaryPair(loc string) bool { return loc == "HL" || loc == "DE" || loc == "BC" }

// tryPtrAddZ80N forms a ptr_add with the Z80N adds when the target has them
// and they cost less than the Z80 forms:
//
//	byte offset:            LD A,off / (LD dst,sym | copy base) / ADD dst,A
//	constant base, word off: (copy off) / ADD dst,sym
//
// It reports false, emitting nothing, otherwise. Address arithmetic flags
// are not observed (OpPtrAdd clears the flag tracking); ADD rr,A writes only
// the carry, ADD rr,nn no flag.
func (g *z80cg) tryPtrAddZ80N(inst *Inst) bool {
	if !g.target.Has(FeatAddRegA) && !g.target.Has(FeatAddRegImm) || g.address24(inst.Src[0]) {
		return false
	}
	sym, offReg := g.ptrAddImmediateBase(inst)
	dst, base, off := g.loc(inst.Dst), g.loc(inst.Src[0]), g.loc(offReg)
	if !primaryPair(dst) || inst.Src[0] == offReg {
		return false
	}
	if _, c := g.constVals[offReg]; c || g.deadConsts[offReg] {
		return false
	}
	if sym == "" && !primaryPair(base) {
		return false
	}
	byteOff := false
	if info, ok := g.regInfo[offReg]; ok && z80ValueWidth(info.Ty) <= 8 {
		byteOff = true
		if isPairReg(off) {
			off = lowByte(off)
		}
	}
	live := g.regsLiveAfterInst(inst)
	for r := range live {
		if r != inst.Dst && !g.deadConsts[r] && g.loc(r) == "F" {
			return false
		}
	}
	copyPair := func(to, from string) {
		g.emitf("    LD %s, %s", highByte(to), highByte(from))
		g.emitf("    LD %s, %s", lowByte(to), lowByte(from))
	}
	z80Form, _ := g.target.SeqCost(FormCount{FormLDrrnn, 1}, FormCount{FormADDHLrr, 1})
	switch {
	case byteOff && g.target.Has(FeatAddRegA) && fusedExtSourceByte(off):
		if off != "A" && (g.pendingAccReg != NoReg || g.byteLiveAfter(inst, "A")) {
			return false
		}
		// off is read into A first, so dst may overlap it.
		seq := []FormCount{{FormADDrrA, 1}}
		if off != "A" {
			seq = append(seq, FormCount{FormLDrr, 1})
		}
		if sym != "" {
			seq = append(seq, FormCount{FormLDrrnn, 1})
		} else if base != dst {
			seq = append(seq, FormCount{FormLDrr, 2})
		}
		mine, ok := g.target.SeqCost(seq...)
		z80, _ := g.target.SeqCost(FormCount{FormLDrr, 1}, FormCount{FormLDrn, 1}, FormCount{FormADDHLrr, 1})
		if !ok || !g.cheaper(mine, z80) {
			return false
		}
		g.comment("ptr_add: byte offset (Z80N ADD rr,A)")
		if off != "A" {
			g.emitLD8("A", off)
		}
		if sym != "" {
			g.emitf("    LD %s, %s", dst, sym)
		} else if base != dst {
			copyPair(dst, base)
		}
		g.emitf("    ADD %s, A", dst)
		g.invalidate("A")
		g.invalidate("F")
	case sym != "" && !byteOff && primaryPair(off) && g.target.Has(FeatAddRegImm):
		seq := []FormCount{{FormADDrrnn, 1}}
		if off != dst {
			seq = append(seq, FormCount{FormLDrr, 2})
		}
		mine, ok := g.target.SeqCost(seq...)
		if !ok || !g.cheaper(mine, z80Form) {
			return false
		}
		g.comment("ptr_add: constant base (Z80N ADD rr,nn)")
		if off != dst {
			copyPair(dst, off)
		}
		g.emitf("    ADD %s, %s", dst, sym)
	default:
		return false
	}
	g.invalidate(dst)
	return true
}

// genPtrAddExtRegA forms `ptr_add base, ext_u8(x)` (the extension used only
// there) as LD A,x / (LD dst,sym | copy base) / ADD dst,A when the target
// has ADD rr,A and it costs less than extending into a pair and ADD HL,rr.
// It reports false, emitting nothing, otherwise; on success the ptr_add is
// skipped (widenedByteAdds).
func (g *z80cg) genPtrAddExtRegA(ext, add *Inst) bool {
	if !g.target.Has(FeatAddRegA) || g.address24(add.Src[0]) || add.Op != OpPtrAdd || add.Src[1] != ext.Dst || add.Src[0] == ext.Dst ||
		g.ptrAddPushHL == add.Dst || add.ClsHard {
		return false
	}
	sym, offReg := g.ptrAddImmediateBase(add)
	if offReg != ext.Dst {
		return false
	}
	dst, base, src := g.loc(add.Dst), g.loc(add.Src[0]), g.loc(ext.Src[0])
	if !primaryPair(dst) || sym == "" && !primaryPair(base) || !fusedExtSourceByte(src) {
		return false
	}
	for r := range g.regsLiveAfterInst(add) {
		if r != add.Dst && !g.deadConsts[r] && g.loc(r) == "F" {
			return false
		}
	}
	if src != "A" && (g.pendingAccReg != NoReg || g.byteLiveAfter(add, "A") || g.byteLiveAfter(ext, "A")) {
		return false
	}
	seq := []FormCount{{FormADDrrA, 1}}
	if src != "A" {
		seq = append(seq, FormCount{FormLDrr, 1})
	}
	if sym != "" {
		seq = append(seq, FormCount{FormLDrrnn, 1})
	} else if base != dst {
		seq = append(seq, FormCount{FormLDrr, 2})
	}
	mine, ok := g.target.SeqCost(seq...)
	z80, _ := g.target.SeqCost(FormCount{FormLDrr, 1}, FormCount{FormLDrn, 1}, FormCount{FormADDHLrr, 1})
	if !ok || !g.cheaper(mine, z80) {
		return false
	}
	g.materializePendingFlag(add)
	g.comment("ptr_add: zero-extended byte offset (Z80N ADD rr,A)")
	// x is read into A before dst is written.
	if src != "A" {
		g.emitLD8("A", src)
	}
	if sym != "" {
		g.emitf("    LD %s, %s", dst, sym)
	} else if base != dst {
		g.emitf("    LD %s, %s", highByte(dst), highByte(base))
		g.emitf("    LD %s, %s", lowByte(dst), lowByte(base))
	}
	g.emitf("    ADD %s, A", dst)
	g.lastFlagsLhs, g.lastFlagsRhs = "", ""
	g.invalidate("A")
	g.invalidate("F")
	g.invalidate(dst)
	if g.widenedByteAdds == nil {
		g.widenedByteAdds = map[*Inst]bool{}
	}
	g.widenedByteAdds[add] = true
	return true
}
