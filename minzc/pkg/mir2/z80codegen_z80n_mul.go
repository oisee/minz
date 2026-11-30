package mir2

import "fmt"

// Z80N multiplies (ADR 0056 stage A): MUL D,E computes DE = D*E, 8x8 -> 16
// unsigned, in 8 T-states without touching the flags. The emitter asks the
// target (FeatMulDE) and compares the target's costs with the Z80 recipes;
// it never tests a backend name.
//
// A word product modulo 2^16 is the same for signed and unsigned operands:
//
//	x*y mod 2^16 = xl*yl + ((xh*yl + xl*yh) mod 256) << 8
//
// With x in HL and y in DE (mulDE16), the three partial products need three
// MUL D,E and B, C, A as scratch; when y is a byte (yh = 0) two are enough.

// mulDEWordCost is the cost of mulDE16 on the target.
func (g *z80cg) mulDEWordCost(byteMultiplier bool) (InstrCost, bool) {
	if byteMultiplier {
		return g.target.SeqCost(FormCount{FormLDrr, 8}, FormCount{FormMulDE, 2}, FormCount{FormADDAA, 1})
	}
	return g.target.SeqCost(FormCount{FormLDrr, 12}, FormCount{FormMulDE, 3}, FormCount{FormADDAA, 2})
}

// mulRecipeCost is the cost of genMul16's shift-and-add recipe for a
// constant (ADD HL,HL chains and LD B,H/LD C,L copies), ok=false when the
// constant has none.
func (g *z80cg) mulRecipeCost(cv int64) (InstrCost, bool) {
	cv &= 0xFFFF
	adds := map[int64]int{3: 2, 5: 3, 6: 3, 9: 4, 10: 4, 12: 4}
	copies := map[int64]int{3: 2, 5: 2, 6: 4, 9: 2, 10: 2, 12: 2}
	if n, ok := adds[cv]; ok {
		return g.target.SeqCost(FormCount{FormADDHLrr, n}, FormCount{FormLDrr, copies[cv]})
	}
	if cv > 0 && cv&(cv-1) == 0 {
		n := 0
		for k := cv; k > 1; k >>= 1 {
			n++
		}
		if cv >= 256 {
			// LD H,L / LD L,0 then the remaining doublings.
			return g.target.SeqCost(FormCount{FormLDrr, 1}, FormCount{FormLDrn, 1}, FormCount{FormADDHLrr, n - 8})
		}
		return g.target.SeqCost(FormCount{FormADDHLrr, n})
	}
	return InstrCost{}, false
}

// useMulDEWord reports whether genMul16's general path (x in HL, y staged in
// DE) should multiply with MUL D,E: the target has it and, for a constant
// with a shift-and-add recipe, the recipe is not cheaper.
func (g *z80cg) useMulDEWord(cv int64, isConst, byteMultiplier bool) bool {
	if !g.target.Has(FeatMulDE) {
		return false
	}
	if isConst && (cv == 0 || cv == 1) {
		return false
	}
	mul, ok := g.mulDEWordCost(byteMultiplier)
	if !ok {
		return false
	}
	if isConst {
		ld, _ := g.target.Cost(FormLDrrnn)
		mul = mul.Add(ld)
		if recipe, ok := g.mulRecipeCost(cv); ok && !g.cheaper(mul, recipe) {
			return false
		}
	}
	return true
}

// cheaper reports whether a costs less than b in the function's goal: bytes
// first under OptimizeForSize, T-states first otherwise.
func (g *z80cg) cheaper(a, b InstrCost) bool {
	if g.optimizeForSize {
		return a.Bytes < b.Bytes || a.Bytes == b.Bytes && a.T < b.T
	}
	return a.T < b.T || a.T == b.T && a.Bytes < b.Bytes
}

// emitMulDE16 multiplies HL by DE into HL with MUL D,E. It writes A, F, B,
// C, D, E, H, L; the caller saves what is live. byteMultiplier: D is
// zero (y < 256).
func (g *z80cg) emitMulDE16(byteMultiplier bool) {
	if byteMultiplier {
		g.comment("mul16 HL * E → HL (Z80N MUL D,E x2)")
		g.emit("    LD B, L")  // B = xl
		g.emit("    LD C, E")  // C = yl
		g.emit("    LD D, H")  // D = xh
		g.emit("    MUL D, E") // DE = xh*yl
		g.emit("    LD A, E")  // A = lo(xh*yl)
		g.emit("    LD D, B")  // D = xl
		g.emit("    LD E, C")  // E = yl
		g.emit("    MUL D, E") // DE = xl*yl
		g.emit("    ADD A, D") // high byte
		g.emit("    LD H, A")
		g.emit("    LD L, E")
	} else {
		g.comment("mul16 HL * DE → HL (Z80N MUL D,E x3)")
		g.emit("    LD B, L")  // B = xl
		g.emit("    LD C, E")  // C = yl
		g.emit("    LD A, H")  // A = xh
		g.emit("    LD E, L")  // DE = yh:xl
		g.emit("    MUL D, E") // DE = yh*xl
		g.emit("    LD H, E")  // H = lo(yh*xl)
		g.emit("    LD D, A")  // D = xh
		g.emit("    LD E, C")  // E = yl
		g.emit("    MUL D, E") // DE = xh*yl
		g.emit("    LD A, E")
		g.emit("    ADD A, H") // A = lo(xh*yl + yh*xl)
		g.emit("    LD D, B")  // D = xl
		g.emit("    LD E, C")  // E = yl
		g.emit("    MUL D, E") // DE = xl*yl
		g.emit("    ADD A, D") // high byte
		g.emit("    LD H, A")
		g.emit("    LD L, E")
	}
	g.invalidate("A")
	g.invalidate("F")
	g.invalidate("BC")
	g.invalidate("DE")
	g.invalidate("HL")
}

// genMul16BytesMulDE multiplies two unsigned byte operands into a word with
// one MUL D,E (u8*u8 -> u16), framed like the other byte products.
func (g *z80cg) genMul16BytesMulDE(inst *Inst, pairLive func(string) bool) {
	g.comment(fmt.Sprintf("mul16 %s * %s → HL (bytes, Z80N MUL D,E)", g.loc(inst.Src[0]), g.loc(inst.Src[1])))
	g.emitByteProductKeeping(inst, pairLive, false, func() {
		g.stageMulBytes(inst.Src[0], inst.Src[1], "E")
		g.emit("    LD D, A")
		g.emit("    MUL D, E")
		g.emit("    EX DE, HL")
	})
}
