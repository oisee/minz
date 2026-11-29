package mir2

import "fmt"

// eZ80 ADL widening multiplies (W29): code for the instructions marked by
// RecognizeADLWideMul (adl_wide_mul.go).
//
// Notation: a is the 16-bit operand (ah:al), b the 8-bit (or 16-bit, bh:bl)
// operand, bu/au their unsigned bit patterns. MLT rr is the unsigned 8x8
// product of the pair's two bytes; in ADL it writes all 24 bits (upper byte
// zero). For a signed operand the exact product is the unsigned one
// corrected by
//
//	a*b = au*bu - [a<0]*bu*2^16 - [b<0]*au*2^8      (16 x 8, modulo 2^24)
//
// 16 x 8, result bits k..k+15 (single product). With P1 = ah*bu and
// P0 = al*bu the product is P1*256 + P0, so
//
//	R8 = bits 8..23 = P1 - [b<0]*au - [a<0]*bu*256 + P0.hi   (mod 2^16)
//
// and bits 0..7 are P0.lo: no corrected bit lies below bit 8. The window is
// then (R8:P0.lo) shifted left 8-k times (k < 8), R8 itself (k = 8), or R8
// shifted right k-8 times with the product's sign (k > 8: the exact 16 x 8
// product fits 24 bits, signed when either operand is signed, so bit 23 is
// its sign). Code, a in DE and b in A, result in HL:
//
//	LD H,D / LD L,A / MLT HL          HL = P1
//	LD B,E / LD C,A / MLT BC          BC = P0
//	BIT 7,A / JR Z,1f / AND A / SBC HL,DE    (b signed)   HL -= a
//	BIT 7,D / JR Z,2f / NEG / ADD A,H / LD H,A  (a signed) H -= b
//	[LD A,C]                          P0.lo, k < 8
//	LD C,B / LD B,0 / ADD HL,BC       HL = R8
//
// 16 x 16, result bits k..k+15, k = 8..16: with Pxy = ax*by,
// T2 = P00.hi + P10 + P01 (at most 18 bits, summed in 24-bit HL) and
//
//	Y = P11 + (T2 >> 8) - [b<0]*au - [a<0]*bu        (mod 2^16)
//
// bits 8..31 of the product are Y:T2.lo, so the window is Y:T2.lo shifted
// left 16-k times. T2 >> 8 is read with DEC SP / PUSH HL / INC SP / POP HL
// (below).
//
// Accumulators (Acc24): the pair holds a 16 x 8 product modulo 2^24,
// (R8' << 8) + P0 where R8' is R8 before P0.hi is added; sums are 24-bit
// ADD/SBC; the window k..k+15 is (acc << (8-k)) >> 8 for k <= 8 and
// (acc >> 8) shifted right k-8 times for k > 8 (the recogniser proved the
// exact sum fits 24 bits).
//
// Bytes 1-2 of a pair. DEC SP / PUSH HL / INC SP / POP HL leaves HL = bits
// 8..23 of HL (bits 16..23 garbage): the PUSH writes the three bytes below
// the original SP-1 and the POP reads from one byte higher. SP never rises
// above its original value and every byte read lies at or above SP when it
// is read, so an interrupt (the Agon runs with interrupts enabled), which
// pushes below SP, cannot overwrite a byte still to be read or a byte of the
// caller's stack. PUSH HL / DEC SP / POP HL / INC SP is the converse (HL
// shifted left 8, garbage low byte) with the same property.

// adlRegWidth returns the width of r's type (16 when unknown).
func (g *z80cg) adlRegWidth(r Reg) int {
	if info, ok := g.regInfo[r]; ok && info.Ty != nil {
		return info.Ty.Width()
	}
	return 16
}

// adlStageByteA loads byte operand r into A.
func (g *z80cg) adlStageByteA(r Reg) {
	if cv, ok := g.constVals[r]; ok {
		g.emitf("    LD A, %d", cv&0xFF)
		return
	}
	switch loc := g.loc(r); {
	case loc == "A":
	case isSpill(loc):
		g.loadSpill8("A", loc)
	case isPairReg(loc):
		g.emitLD8("A", lowByte(loc))
	default:
		g.emitLD8("A", loc)
	}
}

// adlStageWordDE loads the 16-bit value of r into DE (bits 16-23 not
// needed). It may clobber HL; A and BC are kept.
func (g *z80cg) adlStageWordDE(r Reg) {
	if cv, ok := g.constVals[r]; ok {
		g.emitf("    LD DE, %d", cv&0xFFFF)
		return
	}
	switch loc := g.loc(r); {
	case loc == "DE":
	case loc == "HL":
		g.emit("    EX DE, HL")
	case loc == "BC":
		g.emit("    LD D, B")
		g.emit("    LD E, C")
	case isIXY(loc):
		g.emitf("    PUSH %s", loc)
		g.emit("    POP DE")
	case isSpill(loc):
		g.loadSpill16("DE", loc)
	default:
		g.emitLD8("E", loc)
		g.emit("    LD D, 0")
	}
}

// adlStageWords loads x into DE and y into BC (16 or 24 bits: whole-pair
// moves). It may clobber HL; A is kept.
func (g *z80cg) adlStageWords(x, y Reg) {
	lx, ly := g.loc(x), g.loc(y)
	_, cx := g.constVals[x]
	_, cy := g.constVals[y]
	if !cx && !cy && lx == "DE" && ly == "BC" {
		return
	}
	push := func(r Reg) {
		if _, ok := g.constVals[r]; ok {
			return
		}
		g.pushWord(g.loc(r))
	}
	push(x)
	push(y)
	if cv, ok := g.constVals[y]; ok {
		g.emitf("    LD BC, %d", cv&0xFFFF)
	} else {
		g.emit("    POP BC")
	}
	if cv, ok := g.constVals[x]; ok {
		g.emitf("    LD DE, %d", cv&0xFFFF)
	} else {
		g.emit("    POP DE")
	}
}

// adlWideFrame runs body, which leaves the result in HL and may clobber A,
// F, BC, DE and HL, and moves the result to inst's destination; whole24
// keeps all 24 bits of HL in that move.
func (g *z80cg) adlWideFrame(inst *Inst, pairLive func(string) bool, whole24 bool, body func()) {
	dst := g.loc(inst.Dst)
	holds := func(p string) bool { return dst == p || parentPair(dst) == p }
	g.emit("    PUSH AF")
	saveDE := !holds("DE")
	saveHL := !holds("HL") && pairLive("HL")
	saveBC := !holds("BC") && pairLive("BC")
	if saveDE {
		g.emit("    PUSH DE")
	}
	if saveHL {
		g.emit("    PUSH HL")
	}
	if saveBC {
		g.emit("    PUSH BC")
	}
	body()
	switch {
	case dst == "HL":
	case dst == "DE" && whole24:
		g.emit("    EX DE, HL")
	case isIXY(dst) || whole24 && isWholePair(dst):
		g.emit("    PUSH HL")
		g.emitf("    POP %s", dst)
	case isSpill(dst):
		g.storeSpill16(dst, "HL")
	default:
		g.emitLD8(highByte(dst), "H")
		g.emitLD8(lowByte(dst), "L")
	}
	if saveBC {
		g.emit("    POP BC")
	}
	if saveHL {
		g.emit("    POP HL")
	}
	if saveDE {
		g.emit("    POP DE")
	}
	g.emit("    POP AF")
	for _, r := range []string{"A", "F", "BC", "DE", "HL", dst} {
		g.invalidate(r)
	}
	g.lastFlagsLhs, g.lastFlagsRhs = "", ""
}

// adlLiveExcept returns a pairLive function for inst (its destination
// excluded).
func (g *z80cg) adlLiveExcept(inst *Inst) func(string) bool {
	live := g.regsLiveAfterInst(inst)
	return func(pair string) bool {
		for r := range live {
			if r != inst.Dst && (g.loc(r) == pair || parentPair(g.loc(r)) == pair) {
				return true
			}
		}
		return false
	}
}

// emit24 emits s as 24-bit (address-mode) arithmetic: no .S suffix.
func (g *z80cg) emit24(s string) {
	saved := g.addrMode
	g.addrMode = true
	g.emit(s)
	g.addrMode = saved
}

// adlMul16x8Core: a in DE, b in A. Leaves HL = R8' (R8 before P0.hi) and
// BC = P0 when stopBeforeHi, else HL = R8 and, when low, A = P0.lo.
func (g *z80cg) adlMul16x8Core(aSigned, bSigned, low, stopBeforeHi bool) {
	idx := g.trampIdx
	g.trampIdx++
	g.emit("    LD H, D")
	g.emit("    LD L, A")
	g.emit("    MLT HL")
	g.emit("    LD B, E")
	g.emit("    LD C, A")
	g.emit("    MLT BC")
	if bSigned {
		g.emit("    BIT 7, A")
		g.emitf("    JR Z, .wmb_%d", idx)
		g.emit("    AND A")
		g.emit("    SBC HL, DE")
		g.emitf(".wmb_%d:", idx)
	}
	if aSigned {
		g.emit("    BIT 7, D")
		g.emitf("    JR Z, .wma_%d", idx)
		g.emit("    NEG")
		g.emit("    ADD A, H")
		g.emit("    LD H, A")
		g.emitf(".wma_%d:", idx)
	}
	if stopBeforeHi {
		return
	}
	if low {
		g.emit("    LD A, C")
	}
	g.emit("    LD C, B")
	g.emit("    LD B, 0")
	g.emit("    ADD HL, BC")
}

// adlWindowLeft shifts the 24-bit value HL:A (A the low byte) left n times,
// keeping HL.
func (g *z80cg) adlWindowLeft(n int) {
	for ; n > 0; n-- {
		g.emit("    ADD A, A")
		g.emit("    ADC HL, HL")
	}
}

// adlWindowRight shifts the 16-bit HL right n times, filling with its sign
// (signed) or zeros.
func (g *z80cg) adlWindowRight(n int, signed bool) {
	if n <= 0 {
		return
	}
	if n >= 8 {
		g.emit("    LD L, H")
		if signed {
			g.emit("    LD A, H")
			g.emit("    RLA")
			g.emit("    SBC A, A")
			g.emit("    LD H, A")
		} else {
			g.emit("    LD H, 0")
		}
		n -= 8
		g.adlWindowRight(n, signed)
		return
	}
	if n <= 4 {
		for ; n > 0; n-- {
			if signed {
				g.emit("    SRA H")
			} else {
				g.emit("    SRL H")
			}
			g.emit("    RR L")
		}
		return
	}
	// (ext:H:L) << (8-n), then the top 16 bits.
	if signed {
		g.emit("    LD A, H")
		g.emit("    RLA")
		g.emit("    SBC A, A")
	} else {
		g.emit("    LD A, 0")
	}
	for i := 0; i < 8-n; i++ {
		g.emit("    ADD HL, HL")
		g.emit("    RLA")
	}
	g.emit("    LD L, H")
	g.emit("    LD H, A")
}

// adlBytes12 replaces HL by bits 8..23 of HL (see the file comment).
func (g *z80cg) adlBytes12() {
	g.emit("    DEC SP")
	g.emit("    PUSH HL")
	g.emit("    INC SP")
	g.emit("    POP HL")
}

// genADLWideMul emits an OpMul marked by RecognizeADLWideMul.
func (g *z80cg) genADLWideMul(inst *Inst) {
	w := inst.WideMul
	pairLive := g.adlLiveExcept(inst)
	a, b := inst.Src[0], inst.Src[1]
	bw := g.adlRegWidth(b)
	switch {
	case w.Acc24:
		g.comment(fmt.Sprintf("wide mul %s * %s → HL (24-bit product, MLT)", g.loc(a), g.loc(b)))
		g.adlWideFrame(inst, pairLive, true, func() {
			g.adlStageByteA(b)
			g.adlStageWordDE(a)
			g.adlMul16x8Core(w.ASigned, w.BSigned, false, true)
			// HL = R8' (16 bits) -> R8' << 8 (24 bits), + P0.
			g.emit("    PUSH HL")
			g.emit("    DEC SP")
			g.emit("    POP HL")
			g.emit("    INC SP")
			g.emit("    LD L, 0")
			g.emit24("    ADD HL, BC")
		})
	case bw == 8:
		k := w.Shift
		g.comment(fmt.Sprintf("wide mul (%s * %s) >> %d → HL (MLT)", g.loc(a), g.loc(b), k))
		g.adlWideFrame(inst, pairLive, false, func() {
			g.adlStageByteA(b)
			g.adlStageWordDE(a)
			g.adlMul16x8Core(w.ASigned, w.BSigned, k < 8, false)
			if k < 8 {
				g.adlWindowLeft(8 - k)
			} else {
				g.adlWindowRight(k-8, w.ASigned || w.BSigned)
			}
		})
	default:
		k := w.Shift
		g.comment(fmt.Sprintf("wide mul (%s * %s) >> %d → HL (MLT 16x16)", g.loc(a), g.loc(b), k))
		g.adlWideFrame(inst, pairLive, false, func() {
			g.adlStageWords(a, b)
			idx := g.trampIdx
			g.trampIdx++
			// DE = a, BC = b.
			g.emit("    PUSH DE")
			g.emit("    LD A, E")
			g.emit("    LD H, E")
			g.emit("    LD L, C")
			g.emit("    MLT HL") // P00
			g.emit("    LD L, H")
			g.emit("    LD H, 0")
			g.emit("    LD E, C")
			g.emit("    MLT DE") // P10 = ah*bl
			g.emit24("    ADD HL, DE")
			g.emit("    LD E, A")
			g.emit("    LD D, B")
			g.emit("    MLT DE") // P01 = al*bh
			g.emit24("    ADD HL, DE")
			g.emit("    LD A, L") // T2.lo
			g.adlBytes12()        // HL = T2 >> 8
			g.emit("    POP DE")
			if w.BSigned {
				g.emit("    BIT 7, B")
				g.emitf("    JR Z, .wmb_%d", idx)
				g.emit("    AND A")
				g.emit("    SBC HL, DE")
				g.emitf(".wmb_%d:", idx)
			}
			if w.ASigned {
				g.emit("    BIT 7, D")
				g.emitf("    JR Z, .wma_%d", idx)
				g.emit("    AND A")
				g.emit("    SBC HL, BC")
				g.emitf(".wma_%d:", idx)
			}
			g.emit("    LD E, B")
			g.emit("    MLT DE") // P11
			g.emit("    ADD HL, DE")
			// Y:T2.lo << (16-k)
			if k == 8 {
				g.emit("    LD H, L")
				g.emit("    LD L, A")
			} else {
				g.adlWindowLeft(16 - k)
			}
		})
	}
}

// genADLAcc24Arith emits a 24-bit add/sub of two accumulators.
func (g *z80cg) genADLAcc24Arith(inst *Inst) {
	g.materializePendingFlag(inst)
	pairLive := g.adlLiveExcept(inst)
	l, r := inst.Src[0], inst.Src[1]
	if inst.Op == OpAdd && g.loc(r) == "HL" && g.loc(l) != "HL" {
		l, r = r, l
	}
	g.comment(fmt.Sprintf("acc24 %s %s, %s", inst.Op, g.loc(l), g.loc(r)))
	g.adlWideFrame(inst, pairLive, true, func() {
		lx, rx := g.loc(l), g.loc(r)
		switch {
		case lx == "HL" && (rx == "DE" || rx == "BC"):
		case lx == "DE" && rx == "HL":
			g.emit("    EX DE, HL")
			rx = "DE"
		default:
			// Whole-pair moves through the stack.
			g.pushWord(lx)
			g.pushWord(rx)
			g.emit("    POP DE")
			g.emit("    POP HL")
			rx = "DE"
		}
		if inst.Op == OpAdd {
			g.emit24(fmt.Sprintf("    ADD HL, %s", rx))
		} else {
			g.emit("    OR A")
			g.emit24(fmt.Sprintf("    SBC HL, %s", rx))
		}
	})
}

// genADLAcc24Extract emits bits k..k+15 of an accumulator.
func (g *z80cg) genADLAcc24Extract(inst *Inst) {
	g.materializePendingFlag(inst)
	w := inst.WideMul
	pairLive := g.adlLiveExcept(inst)
	src := inst.Src[0]
	k := w.Shift
	g.comment(fmt.Sprintf("acc24 bits %d..%d of %s", k, k+15, g.loc(src)))
	g.adlWideFrame(inst, pairLive, false, func() {
		switch lx := g.loc(src); {
		case lx == "HL":
		case lx == "DE":
			g.emit("    EX DE, HL")
		default:
			g.pushWord(lx)
			g.emit("    POP HL")
		}
		switch {
		case k < 8:
			for i := 0; i < 8-k; i++ {
				g.emit24("    ADD HL, HL")
			}
			g.adlBytes12()
		case k == 8:
			g.adlBytes12()
		default:
			g.adlBytes12()
			g.adlWindowRight(k-8, w.FillSigned)
		}
	})
}

// genADLWideMulFull emits a whole 16 x 8 product into a 24/32-bit
// destination (low word in the main pair, high word in its alternate).
func (g *z80cg) genADLWideMulFull(inst *Inst) {
	w := inst.WideMul
	a, b := inst.Src[0], inst.Src[1]
	dst := g.loc(inst.Dst)
	if !isWholePair(dst) || isIXY(dst) {
		if g.err == nil {
			g.err = fmt.Errorf("z80 codegen: %s: wide product r%d in %s: want a main/alternate pair", g.fn.Name, inst.Dst, dst)
		}
		return
	}
	pairLive := g.adlLiveExcept(inst)
	g.comment(fmt.Sprintf("wide mul %s * %s → %s:%s' (MLT)", g.loc(a), g.loc(b), dst, dst))
	g.emit("    PUSH AF")
	saveDE := dst != "DE"
	saveHL := dst != "HL" && pairLive("HL")
	saveBC := dst != "BC" && pairLive("BC")
	if saveDE {
		g.emit("    PUSH DE")
	}
	if saveHL {
		g.emit("    PUSH HL")
	}
	if saveBC {
		g.emit("    PUSH BC")
	}
	g.adlStageByteA(b)
	g.adlStageWordDE(a)
	g.adlMul16x8Core(w.ASigned, w.BSigned, true, false)
	// HL = bits 8..23, A = bits 0..7.
	g.emit("    LD C, H")
	g.emit("    LD H, L")
	g.emit("    LD L, A")
	if w.ASigned || w.BSigned {
		g.emit("    LD A, C")
		g.emit("    RLA")
		g.emit("    SBC A, A")
		g.emit("    LD B, A")
	} else {
		g.emit("    LD B, 0")
	}
	g.emit("    PUSH BC")
	g.emit("    EXX")
	g.emitf("    POP %s", dst)
	g.emit("    EXX")
	if dst != "HL" {
		g.emitLD8(highByte(dst), "H")
		g.emitLD8(lowByte(dst), "L")
	}
	if saveBC {
		g.emit("    POP BC")
	}
	if saveHL {
		g.emit("    POP HL")
	}
	if saveDE {
		g.emit("    POP DE")
	}
	g.emit("    POP AF")
	for _, r := range []string{"A", "F", "BC", "DE", "HL", dst} {
		g.invalidate(r)
	}
	g.lastFlagsLhs, g.lastFlagsRhs = "", ""
}
