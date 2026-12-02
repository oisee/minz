package mir2

import "fmt"

// eZ80 MLT multiplies (ADL only; W27 item 3).
//
// MLT rr multiplies the two bytes of a pair, unsigned 8x8 -> 16 (2 bytes,
// 6 cycles on pkg/ez80emu: two fetches and four internal cycles; in ADL the
// product is written to all 24 bits, so its upper byte is zero). A word
// product modulo 2^16 is the same for signed and unsigned operands:
//
//	a*b mod 2^16 = al*bl + ((ah*bl + al*bh) mod 256) << 8
//
// With a in DE and b in BC:
//
//	LD H,E / LD L,C / MLT HL      HL = al*bl
//	LD A,E / LD E,C / MLT DE      DE = ah*bl
//	LD C,A / MLT BC               BC = bh*al     (skipped when bh = 0)
//	LD A,H / ADD A,E / ADD A,C / LD H,A
//
// u8 x u8 -> u16 is LD H,x / LD L,y / MLT HL.

// adlMulConstCheap lists the constants the shift-add recipes of genMul16
// handle in fewer cycles than the MLT forms (powers of two and 3, 5, 6, 9,
// 10, 12: at most three ADD HL,rr and moves).
func adlMulConstCheap(k int64) bool {
	k &= 0xFFFF
	if k != 0 && k&(k-1) == 0 {
		return true
	}
	switch k {
	case 0, 3, 5, 6, 9, 10, 12:
		return true
	}
	return false
}

// genMul16MLT emits a word multiply with MLT. It reports false (emitting
// nothing) for operand homes it does not stage.
func (g *z80cg) genMul16MLT(inst *Inst, pairLive func(string) bool) bool {
	if !g.target.Has(FeatMLT|FeatWide24) || inst.Ty == nil || regWidth(inst.Ty) != 16 {
		return false
	}
	if g.mulByteOperand(inst.Src[0]) && g.mulByteOperand(inst.Src[1]) {
		g.comment(fmt.Sprintf("mul16 %s * %s → HL (bytes, MLT)", g.loc(inst.Src[0]), g.loc(inst.Src[1])))
		g.emitByteProduct(inst, pairLive, func() {
			g.stageMulBytes(inst.Src[0], inst.Src[1], "E")
			g.emit("    LD H, A")
			g.emit("    LD L, E")
			g.emit("    MLT HL")
		})
		return true
	}
	a, b := inst.Src[0], inst.Src[1]
	ca, aConst := g.constVals[a]
	cb, bConst := g.constVals[b]
	if aConst && bConst {
		return false
	}
	if aConst {
		a, b, ca, cb, aConst, bConst = b, a, cb, ca, bConst, aConst
	}
	if bConst && adlMulConstCheap(cb) {
		return false
	}
	stageable := func(r Reg) bool {
		loc := g.loc(r)
		if info, ok := g.regInfo[r]; !ok || info.Ty == nil || regWidth(info.Ty) != 16 {
			return false
		}
		return loc == "HL" || loc == "DE" || loc == "BC" || loc == "IX" || loc == "IY" || isSpill(loc) && g.spillWidths[loc] >= 2
	}
	if !stageable(a) || !bConst && !stageable(b) {
		return false
	}
	byteB := bConst && cb&0xFF00 == 0 || !bConst && g.provablyBelow256(b, 16, make(map[Reg]bool))
	byteA := g.provablyBelow256(a, 16, make(map[Reg]bool))
	if !byteB && !bConst && byteA {
		a, b = b, a
		byteA, byteB = false, true
	}
	bothBytes := byteA && byteB
	_ = ca
	g.comment(fmt.Sprintf("mul16 %s * %s → HL (MLT)", g.loc(a), g.loc(b)))
	// Direct moves into DE (a) and BC (b) when the homes allow; with
	// neither operand known below 256 the product commutes freely, so the
	// cheaper assignment is taken.
	var stage func()
	if !bConst {
		if c1, e1, ok := g.adlStageWordPair(a, b); ok {
			stage = e1
			if !byteA && !byteB {
				if c2, e2, ok2 := g.adlStageWordPair(b, a); ok2 && c2 < c1 {
					stage = e2
				}
			}
		}
	} else if g.adlWordSrc(a) != "" {
		stage = func() {
			// DE first: a may be in BC (loading DE writes only DE, or HL
			// for EX DE,HL).
			g.adlStageWordTo(a, "DE")
			g.emitf("    LD BC, %d", cb&0xFFFF)
		}
	}
	g.emitByteProduct(inst, pairLive, func() {
		push := func(r Reg) {
			loc := g.loc(r)
			if isSpill(loc) {
				g.emit("    PUSH HL")
				g.loadSpill16("HL", loc)
				g.emit("    EX (SP), HL")
				return
			}
			g.emitf("    PUSH %s", loc)
		}
		if stage != nil {
			stage()
		} else {
			push(a)
			if !bConst {
				push(b)
				g.emit("    POP BC")
			} else {
				g.emitf("    LD BC, %d", cb&0xFFFF)
			}
			g.emit("    POP DE")
		}
		g.emit("    LD H, E")
		g.emit("    LD L, C")
		g.emit("    MLT HL")
		if bothBytes {
			return // a, b < 256: the one byte product is the result
		}
		if !byteB {
			g.emit("    LD A, E")
		}
		g.emit("    LD E, C")
		g.emit("    MLT DE")
		if byteB {
			g.emit("    LD A, H")
			g.emit("    ADD A, E")
		} else {
			g.emit("    LD C, A")
			g.emit("    MLT BC")
			g.emit("    LD A, H")
			g.emit("    ADD A, E")
			g.emit("    ADD A, C")
		}
		g.emit("    LD H, A")
	})
	return true
}
