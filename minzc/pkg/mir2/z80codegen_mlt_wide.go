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
// its sign). Code, a in DE and b in A, result in HL; only A, F, DE and HL
// are written (MLT leaves the flags alone, so a's sign tested before DE is
// overwritten is still in Z when it is needed):
//
//	LD H,D / LD L,A / MLT HL          HL = P1
//	BIT 7,A / JR Z,1f / AND A / SBC HL,DE    (b signed)   HL -= a
//	[BIT 7,D]                         (a signed) Z = a >= 0
//	LD D,A / MLT DE                   DE = P0
//	[JR Z,2f / NEG / ADD A,H / LD H,A] (a signed) H -= b
//	[LD A,E]                          P0.lo, k < 8
//	LD E,D / LD D,0 / ADD HL,DE       HL = R8
//
// 16 x 16, result bits k..k+15, k = 1..16: with Pxy = ax*by,
// T2 = P00.hi + P10 + P01 (below 2^17; bit 16 is the carry of the last,
// 16-bit, add) and
//
//	Y = P11 + (T2 >> 8) - [b<0]*au - [a<0]*bu        (mod 2^16)
//
// bits 8..31 of the product are Y:T2.lo, so the window is Y:T2.lo shifted
// left 16-k times; below k = 8 the low byte P00.lo is computed again and the
// window taken from Y.lo:T2.lo:P00.lo.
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
		return regWidth(info.Ty)
	}
	return 16
}

// adlStageByte loads byte operand r into to (A or C; a load into C keeps A).
func (g *z80cg) adlStageByte(r Reg, to string) {
	if cv, ok := g.constVals[r]; ok {
		g.emitf("    LD %s, %d", to, cv&0xFF)
		return
	}
	switch loc := g.loc(r); {
	case loc == to:
	case isSpill(loc):
		g.loadSpill8(to, loc)
	case isPairReg(loc):
		g.emitLD8(to, lowByte(loc))
	default:
		g.emitLD8(to, loc)
	}
}

// adlStage16x8 loads the 16-bit operand a into DE and the byte operand b
// into byteReg (A or C).
func (g *z80cg) adlStage16x8(a, b Reg, byteReg string) {
	_, aConst := g.constVals[a]
	la, lb := g.loc(a), g.loc(b)
	if _, bConst := g.constVals[b]; bConst {
		lb = ""
	}
	if !aConst && la == "BC" && byteReg == "C" {
		if lb == "D" || lb == "E" {
			g.emit("    PUSH BC")
			g.adlStageByte(b, "C")
			g.emit("    POP DE")
			return
		}
		g.adlStageWordDE(a)
		g.adlStageByte(b, byteReg)
		return
	}
	// The byte first: staging a into DE (or EX DE,HL) would overwrite it.
	g.adlStageByte(b, byteReg)
	g.adlStageWordDE(a)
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
		g.emitf("    LD D, %sH", loc)
		g.emitf("    LD E, %sL", loc)
	case isSpill(loc):
		g.loadSpill16("DE", loc)
	default:
		g.emitLD8("E", loc)
		g.emit("    LD D, 0")
	}
}

// adlWordSrc classifies where a 16-bit multiply operand is for direct
// staging: "#" for a constant, a pair or index register, a spill home, or ""
// when only the stack path below applies.
func (g *z80cg) adlWordSrc(r Reg) string {
	if _, ok := g.constVals[r]; ok {
		return "#"
	}
	switch loc := g.loc(r); {
	case loc == "HL" || loc == "DE" || loc == "BC" || isIXY(loc) || isSpill(loc):
		return loc
	}
	return ""
}

// adlWordMoveCost is the cycle cost of loading a word from src into the
// pair dst with byte moves (only bits 0-15 of the operands are used by the
// 16 x 16 core: it reads B, C, D and E, and its 24-bit SBC/ADD only spill
// garbage into result bits 16-23, which the 16-bit window drops).
func adlWordMoveCost(src, dst string) int {
	switch {
	case src == dst:
		return 0
	case src == "#":
		return 4
	case src == "HL" && dst == "DE":
		return 1 // EX DE,HL
	case src == "HL" || src == "DE" || src == "BC":
		return 2
	case isIXY(src):
		return 4
	}
	return 6 // LD rr,(nn)
}

// adlStageWordTo loads the word r (adlWordSrc not "") into dst, DE or BC,
// with byte moves. Only dst (and HL for EX DE,HL) is written.
func (g *z80cg) adlStageWordTo(r Reg, dst string) {
	if dst == "DE" {
		g.adlStageWordDE(r)
		return
	}
	if cv, ok := g.constVals[r]; ok {
		g.emitf("    LD BC, %d", cv&0xFFFF)
		return
	}
	switch src := g.loc(r); {
	case src == "BC":
	case src == "HL" || src == "DE":
		g.emitf("    LD B, %s", highByte(src))
		g.emitf("    LD C, %s", lowByte(src))
	case isIXY(src):
		g.emitf("    LD B, %sH", src)
		g.emitf("    LD C, %sL", src)
	default:
		g.loadSpill16("BC", src)
	}
}

// adlStageWordPair plans loading p into DE and q into BC with direct moves
// (no stack). It returns the cost and the emitter, or ok false when an
// operand is somewhere the plan does not cover. Writes: DE, BC, and HL only
// when HL is a source (EX DE,HL) or the exchange scratch below.
func (g *z80cg) adlStageWordPair(p, q Reg) (cost int, emit func(), ok bool) {
	sp, sq := g.adlWordSrc(p), g.adlWordSrc(q)
	if sp == "" || sq == "" {
		return 0, nil, false
	}
	switch {
	case sp == "DE" && sq == "BC":
		return 0, func() {}, true
	case sp == "BC" && sq == "DE":
		// Exchange through HL (the body may clobber it).
		return 5, func() {
			g.emit("    LD H, B")
			g.emit("    LD L, C")
			g.emit("    LD B, D")
			g.emit("    LD C, E")
			g.emit("    EX DE, HL")
		}, true
	case sq == "DE":
		// BC first: loading DE would overwrite q.
		return adlWordMoveCost("DE", "BC") + adlWordMoveCost(sp, "DE"), func() {
			g.adlStageWordTo(q, "BC")
			g.adlStageWordTo(p, "DE")
		}, true
	case sp == "BC":
		return adlWordMoveCost("BC", "DE") + adlWordMoveCost(sq, "BC"), func() {
			g.adlStageWordTo(p, "DE")
			g.adlStageWordTo(q, "BC")
		}, true
	}
	// Neither move overwrites the other's source: BC is not p's home and
	// DE is not q's; EX DE,HL (p in HL) runs after q was read.
	return adlWordMoveCost(sq, "BC") + adlWordMoveCost(sp, "DE"), func() {
		g.adlStageWordTo(q, "BC")
		g.adlStageWordTo(p, "DE")
	}, true
}

// adlStageWordsCommute stages the operands of a commutative 16 x 16
// product into DE and BC, choosing the cheaper assignment. It reports
// whether y went to DE (the operands' roles, and signedness, swap).
func (g *z80cg) adlStageWordsCommute(x, y Reg) bool {
	c1, e1, ok1 := g.adlStageWordPair(x, y)
	c2, e2, ok2 := g.adlStageWordPair(y, x)
	switch {
	case ok2 && (!ok1 || c2 < c1):
		e2()
		return true
	case ok1:
		e1()
		return false
	}
	g.adlStageWords(x, y)
	return false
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

// adlAccLive reports a value live after inst in A (or F), inst's
// destination excluded.
func (g *z80cg) adlAccLive(inst *Inst) bool {
	return g.adlLiveIn(inst, "A") || g.adlLiveIn(inst, "F")
}

func (g *z80cg) adlLiveIn(inst *Inst, loc string) bool {
	for r := range g.regsLiveAfterInst(inst) {
		if r != inst.Dst && g.loc(r) == loc {
			return true
		}
	}
	return false
}

// adlWideFrame runs body, which leaves the result in HL and may clobber F,
// DE and HL (and A when writesA, BC when usesBC), and moves the result to
// inst's destination; whole24 keeps all 24 bits of HL in that move.
// Registers are saved only when they hold a value live after inst.
func (g *z80cg) adlWideFrame(inst *Inst, pairLive func(string) bool, whole24, usesBC, writesA bool, body func()) {
	dst := g.loc(inst.Dst)
	holds := func(p string) bool { return dst == p || parentPair(dst) == p }
	saveAF := writesA && g.adlLiveIn(inst, "A") || g.adlLiveIn(inst, "F")
	// A body that writes A stages its byte with plain loads (no EX AF,AF'
	// of its own), so a free A' keeps A and F in 2 cycles instead of 8.
	// Not when an operand is in A: the exchange would hide it from staging.
	exAF := saveAF && writesA && !g.adlLiveIn(inst, "A'")
	for _, r := range inst.Src {
		if _, c := g.constVals[r]; r != NoReg && !c && g.loc(r) == "A" {
			exAF = false
		}
	}
	if exAF {
		g.emit("    EX AF, AF'")
	} else if saveAF {
		g.emit("    PUSH AF")
	}
	saveDE := !holds("DE") && pairLive("DE")
	saveHL := !holds("HL") && pairLive("HL")
	saveBC := usesBC && !holds("BC") && pairLive("BC")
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
	if exAF {
		g.emit("    EX AF, AF'")
	} else if saveAF {
		g.emit("    POP AF")
	}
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

// adlMul16x8Core: a in DE, b in A; writes A, F, DE, HL only. Leaves
// HL = R8' (R8 before P0.hi) and DE = P0 when stopBeforeHi, else HL = R8
// and, when low, A = P0.lo.
func (g *z80cg) adlMul16x8Core(aSigned, bSigned, low, stopBeforeHi bool) {
	idx := g.trampIdx
	g.trampIdx++
	g.emit("    LD H, D")
	g.emit("    LD L, A")
	g.emit("    MLT HL")
	if bSigned {
		g.emit("    BIT 7, A")
		g.emitf("    JR Z, .wmb_%d", idx)
		g.emit("    AND A")
		g.emit("    SBC HL, DE")
		g.emitf(".wmb_%d:", idx)
	}
	if aSigned {
		g.emit("    BIT 7, D")
	}
	g.emit("    LD D, A")
	g.emit("    MLT DE") // flags unchanged
	if aSigned {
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
		g.emit("    LD A, E")
	}
	g.emit("    LD E, D")
	g.emit("    LD D, 0")
	g.emit("    ADD HL, DE")
}

// adlMul16x8CoreC is adlMul16x8Core with b in C, for k >= 8 and
// accumulators: it writes F, BC, DE and HL, never A.
func (g *z80cg) adlMul16x8CoreC(aSigned, bSigned, stopBeforeHi bool) {
	idx := g.trampIdx
	g.trampIdx++
	g.emit("    LD H, D")
	g.emit("    LD L, C")
	g.emit("    MLT HL")
	if bSigned {
		g.emit("    BIT 7, C")
		g.emitf("    JR Z, .wmb_%d", idx)
		g.emit("    OR A") // carry clear, A unchanged
		g.emit("    SBC HL, DE")
		g.emitf(".wmb_%d:", idx)
	}
	if aSigned {
		g.emit("    BIT 7, D")
	}
	g.emit("    LD D, C")
	g.emit("    MLT DE") // flags unchanged
	if aSigned {
		g.emitf("    JR Z, .wma_%d", idx)
		g.emit("    LD B, C")
		g.emit("    LD C, 0")
		g.emit("    OR A")
		g.emit("    SBC HL, BC") // HL -= b << 8
		g.emitf(".wma_%d:", idx)
	}
	if stopBeforeHi {
		return
	}
	g.emit("    LD E, D")
	g.emit("    LD D, 0")
	g.emit("    ADD HL, DE")
}

// adlWindow24 leaves in HL bits n..n+15 of the 24-bit value HL:A (A the low
// byte), n = 0..8, by the cheaper of n right shifts of the three bytes
// (5 cycles each, then two moves) and 8-n left shifts (3 cycles each).
func (g *z80cg) adlWindow24(n int) {
	if n <= 0 {
		g.emit("    LD H, L")
		g.emit("    LD L, A")
		return
	}
	if 5*n+2 < 3*(8-n) {
		for i := 0; i < n; i++ {
			g.emit("    SRL H")
			g.emit("    RR L")
			g.emit("    RRA")
		}
		g.emit("    LD H, L")
		g.emit("    LD L, A")
		return
	}
	g.adlWindowLeft(8 - n)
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
// (signed) or zeros; with noA it does not use A.
func (g *z80cg) adlWindowRight(n int, signed, noA bool) {
	if n <= 0 {
		return
	}
	if n >= 8 && !noA {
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
		g.adlWindowRight(n, signed, noA)
		return
	}
	if n <= 4 || noA {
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

// adlUseByteC reports whether a 16 x 8 form with k >= 8 (or an
// accumulator) should stage b in C to keep a live A (BC must be free).
func (g *z80cg) adlUseByteC(inst *Inst, pairLive func(string) bool) bool {
	w := inst.WideMul
	return (w.Acc24 || w.Shift >= 8) && g.adlLiveIn(inst, "A") && !pairLive("BC") && g.loc(inst.Dst) != "BC"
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
		useC := g.adlUseByteC(inst, pairLive)
		g.adlWideFrame(inst, pairLive, true, useC, !useC, func() {
			if useC {
				g.adlStage16x8(a, b, "C")
				g.adlMul16x8CoreC(w.ASigned, w.BSigned, true)
			} else {
				g.adlStage16x8(a, b, "A")
				g.adlMul16x8Core(w.ASigned, w.BSigned, false, true)
			}
			// HL = R8' (16 bits) -> R8' << 8 (24 bits), + P0.
			g.emit("    PUSH HL")
			g.emit("    DEC SP")
			g.emit("    POP HL")
			g.emit("    INC SP")
			g.emit("    LD L, 0")
			g.emit24("    ADD HL, DE")
		})
	case bw == 8:
		k := w.Shift
		g.comment(fmt.Sprintf("wide mul (%s * %s) >> %d → HL (MLT)", g.loc(a), g.loc(b), k))
		useC := g.adlUseByteC(inst, pairLive)
		g.adlWideFrame(inst, pairLive, false, useC, !useC, func() {
			if useC {
				g.adlStage16x8(a, b, "C")
				g.adlMul16x8CoreC(w.ASigned, w.BSigned, false)
				g.adlWindowRight(k-8, w.ASigned || w.BSigned, true)
				return
			}
			g.adlStage16x8(a, b, "A")
			g.adlMul16x8Core(w.ASigned, w.BSigned, k < 8, false)
			if k < 8 {
				g.adlWindow24(k)
			} else {
				g.adlWindowRight(k-8, w.ASigned || w.BSigned, false)
			}
		})
	case len(inst.ExtraRets) == 1:
		g.genADLWideMulLow(inst)
	default:
		k := w.Shift
		g.comment(fmt.Sprintf("wide mul (%s * %s) >> %d → HL (MLT 16x16)", g.loc(a), g.loc(b), k))
		g.adlWideFrame(inst, pairLive, false, true, true, func() {
			// DE gets one operand, BC the other: the product commutes, so
			// the cheaper assignment is taken and the signedness follows.
			aSigned, bSigned := w.ASigned, w.BSigned
			if g.adlStageWordsCommute(a, b) {
				aSigned, bSigned = bSigned, aSigned
			}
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
			// HL = P00.hi + P10 <= 254 + 65025 < 2^16, so T2 = HL + P01
			// < 2^17: the 16-bit ADD.S leaves bit 16 of T2 in carry (LD
			// keeps it), and HL = T2 >> 8 is carry:H. 8 cycles against a
			// 24-bit add and DEC SP / PUSH HL / INC SP / POP HL (12).
			g.emit("    ADD.S HL, DE")
			g.emit("    LD A, L") // T2.lo
			g.emit("    LD L, H")
			g.emit("    LD H, 0")
			g.emit("    RL H") // H = bit 16 of T2
			g.emit("    POP DE")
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
			if k < 8 {
				// P00.lo again (it was dropped above): C = al*bl, bl is
				// no longer needed.
				g.emit("    PUSH DE")
				g.emit("    LD D, C")
				g.emit("    MLT DE")
				g.emit("    LD C, E")
				g.emit("    POP DE")
			}
			g.emit("    LD E, B")
			g.emit("    MLT DE") // P11
			g.emit("    ADD HL, DE")
			if k < 8 {
				// bits k..k+15 of Y.lo:T2.lo:P00.lo
				for i := 0; i < 8-k; i++ {
					g.emit("    SLA C")
					g.emit("    RLA")
					g.emit("    RL L")
				}
				g.emit("    LD H, L")
				g.emit("    LD L, A")
				return
			}
			// bits k-8..k+7 of Y:T2.lo
			g.adlWindow24(k - 8)
		})
	}
}

// adlExtract leaves in HL bits k..k+15 of the 24-bit accumulator in HL
// (bits above 23 copies of bit 23 when fillSigned, else zero). It does not
// use A.
func (g *z80cg) adlExtract(k int, fillSigned bool) {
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
		g.adlWindowRight(k-8, fillSigned, true)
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
	w := inst.WideMul
	g.comment(fmt.Sprintf("acc24 %s %s, %s", inst.Op, g.loc(l), g.loc(r)))
	g.adlWideFrame(inst, pairLive, !w.Extract, false, false, func() {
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
		if w.Extract {
			g.adlExtract(w.Shift, w.FillSigned)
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
	g.adlWideFrame(inst, pairLive, false, false, false, func() {
		switch lx := g.loc(src); {
		case lx == "HL":
		case lx == "DE":
			g.emit("    EX DE, HL")
		default:
			g.pushWord(lx)
			g.emit("    POP HL")
		}
		g.adlExtract(k, w.FillSigned)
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
	saveAF := g.adlAccLive(inst)
	if saveAF {
		g.emit("    PUSH AF")
	}
	saveDE := dst != "DE" && pairLive("DE")
	saveHL := dst != "HL" && pairLive("HL")
	saveBC := false
	if saveDE {
		g.emit("    PUSH DE")
	}
	if saveHL {
		g.emit("    PUSH HL")
	}
	if saveBC {
		g.emit("    PUSH BC")
	}
	g.adlStage16x8(a, b, "A")
	g.adlMul16x8Core(w.ASigned, w.BSigned, true, false)
	// HL = bits 8..23, A = bits 0..7.
	g.emit("    LD E, H")
	g.emit("    LD H, L")
	g.emit("    LD L, A")
	if w.ASigned || w.BSigned {
		g.emit("    LD A, E")
		g.emit("    RLA")
		g.emit("    SBC A, A")
		g.emit("    LD D, A")
	} else {
		g.emit("    LD D, 0")
	}
	g.emit("    PUSH DE")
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
	if saveAF {
		g.emit("    POP AF")
	}
	for _, r := range []string{"A", "F", "BC", "DE", "HL", dst} {
		g.invalidate(r)
	}
	g.lastFlagsLhs, g.lastFlagsRhs = "", ""
}
