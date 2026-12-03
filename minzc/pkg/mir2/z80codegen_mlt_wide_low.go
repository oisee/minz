package mir2

import "fmt"

// genADLWideMulLow emits a 16 x 16 window multiply that also returns the
// low word of its product (shareADLWordProducts, adl_wide_mul.go): Dst =
// bits k..k+15 (k >= 8), ExtraRets[0] = bits 0..15.
//
// It is the 16 x 16 core of genADLWideMul with P00.lo kept: with a in DE
// and b in BC,
//
//	PUSH DE                      a
//	LD H,E / LD L,C / MLT HL     HL = P00 = al*bl
//	LD A,L                       A = P00.lo (bits 0..7 of the product)
//	LD L,H / LD H,0
//	LD E,C / MLT DE              DE = P10 = ah*bl
//	ADD HL,DE                    (24-bit, below 2^16)
//	POP DE / PUSH DE             DE = a again (al was in A before)
//	LD D,B / MLT DE              DE = P01 = al*bh
//	ADD.S HL,DE                  T2, carry = bit 16
//	LD D,L / LD E,A              DE = T2.lo:P00.lo = bits 0..15 (LD keeps CY)
//	LD A,L                       A = T2.lo
//	LD L,H / LD H,0 / RL H       HL = T2 >> 8
//	EX DE,HL / EX (SP),HL / EX DE,HL    low word on the stack, DE = a
//
// and then the sign corrections, P11 and the window exactly as there. The
// low word stays on the stack until the window is in its destination and
// is popped into its own home before the frame's saved pairs come back.
// Written: A, F, BC, DE, HL (saved around when they hold other values live
// after the instruction) and the two destinations.
func (g *z80cg) genADLWideMulLow(inst *Inst) {
	w := inst.WideMul
	a, b := inst.Src[0], inst.Src[1]
	k := w.Shift
	low := inst.ExtraRets[0]
	dst, lo := g.loc(inst.Dst), g.loc(low)
	if k < 8 || k > 16 || dst == lo {
		if g.err == nil {
			g.err = fmt.Errorf("z80 codegen: %s: wide product with low word: shift %d, homes %s/%s", g.fn.Name, k, dst, lo)
		}
		return
	}
	g.comment(fmt.Sprintf("wide mul (%s * %s) >> %d → HL, low word → %s (MLT 16x16)", g.loc(a), g.loc(b), k, lo))
	live := g.regsLiveAfterInst(inst)
	other := func(r Reg) bool { return r != inst.Dst && r != low }
	inPair := func(pair string) bool {
		for r := range live {
			if other(r) && (g.loc(r) == pair || parentPair(g.loc(r)) == pair) {
				return true
			}
		}
		return false
	}
	liveIn := func(loc string) bool {
		for r := range live {
			if other(r) && g.loc(r) == loc {
				return true
			}
		}
		return false
	}
	holds := func(p string) bool {
		return dst == p || parentPair(dst) == p || lo == p || parentPair(lo) == p
	}
	saveAF := liveIn("A") || liveIn("F")
	exAF := saveAF && !liveIn("A'")
	if exAF {
		g.emit("    EX AF, AF'")
	} else if saveAF {
		g.emit("    PUSH AF")
	}
	var saved []string
	for _, p := range []string{"DE", "HL", "BC"} {
		if !holds(p) && inPair(p) {
			g.emitf("    PUSH %s", p)
			saved = append(saved, p)
		}
	}
	aSigned, bSigned := w.ASigned, w.BSigned
	if g.adlStageWordsCommute(a, b) {
		aSigned, bSigned = bSigned, aSigned
	}
	idx := g.trampIdx
	g.trampIdx++
	g.emit("    PUSH DE")
	g.emit("    LD H, E")
	g.emit("    LD L, C")
	g.emit("    MLT HL") // P00
	g.emit("    LD A, L")
	g.emit("    LD L, H")
	g.emit("    LD H, 0")
	g.emit("    LD E, C")
	g.emit("    MLT DE") // P10
	g.emit24("    ADD HL, DE")
	g.emit("    POP DE")
	g.emit("    PUSH DE")
	g.emit("    LD D, B")
	g.emit("    MLT DE") // P01
	g.emit("    ADD.S HL, DE")
	g.emit("    LD D, L")
	g.emit("    LD E, A")
	g.emit("    LD A, L")
	g.emit("    LD L, H")
	g.emit("    LD H, 0")
	g.emit("    RL H")
	g.emit("    EX DE, HL")
	g.emit24("    EX (SP), HL")
	g.emit("    EX DE, HL")
	if bSigned {
		g.emit("    BIT 7, B")
		g.emitf("    JR Z, .wmb_%d", idx)
		g.emit("    AND A")
		g.emit("    SBC HL, DE")
		g.emitf(".wmb_%d:", idx)
	}
	if aSigned {
		g.emit("    BIT 7, D")
		g.emitf("    JR Z, .wma_%d", idx)
		g.emit("    AND A")
		g.emit("    SBC HL, BC")
		g.emitf(".wma_%d:", idx)
	}
	g.emit("    LD E, B")
	g.emit("    MLT DE") // P11
	g.emit("    ADD HL, DE")
	g.adlWindow24(k - 8)
	// HL = window, low word on the stack.
	switch {
	case dst == "HL":
	case isIXY(dst):
		g.emit("    PUSH HL")
		g.emitf("    POP %s", dst)
	case isSpill(dst):
		g.storeSpill16(dst, "HL")
	default:
		g.emitLD8(highByte(dst), "H")
		g.emitLD8(lowByte(dst), "L")
	}
	switch {
	case lo == "HL" || lo == "DE" || lo == "BC" || isIXY(lo):
		g.emitf("    POP %s", lo)
	default:
		// A scratch pair that is neither destination's: its value (if
		// any) is saved above or dead.
		scratch := ""
		for _, p := range []string{"DE", "BC", "HL"} {
			if p != dst && p != parentPair(dst) {
				scratch = p
				break
			}
		}
		g.emitf("    POP %s", scratch)
		if isSpill(lo) {
			g.storeSpill16(lo, scratch)
		} else {
			g.emitLD8(highByte(lo), highByte(scratch))
			g.emitLD8(lowByte(lo), lowByte(scratch))
		}
	}
	for i := len(saved) - 1; i >= 0; i-- {
		g.emitf("    POP %s", saved[i])
	}
	if exAF {
		g.emit("    EX AF, AF'")
	} else if saveAF {
		g.emit("    POP AF")
	}
	for _, r := range []string{"A", "F", "BC", "DE", "HL", dst, lo} {
		g.invalidate(r)
	}
	g.lastFlagsLhs, g.lastFlagsRhs = "", ""
}
