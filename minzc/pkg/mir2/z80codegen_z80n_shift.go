package mir2

// Z80N barrel shifts (ADR 0056 stage A): BSLA/BSRA/BSRL DE,B shift DE by
// B&31 places in 8 T-states and leave the flags alone. A word in HL is
// shifted in DE through EX DE,HL / ... / EX DE,HL, which also hands DE back
// intact. The target's costs decide against the Z80 shift chains, so a
// shift by one stays ADD HL,HL.

// barrelMnemonic maps a Z80 single-bit word shift to its barrel form.
func barrelMnemonic(mnem string) string {
	switch mnem {
	case "SLA":
		return "BSLA"
	case "SRL":
		return "BSRL"
	case "SRA":
		return "BSRA"
	}
	return ""
}

// barrelCost is the cost of shifting the word in shiftDst by a constant with
// a barrel shift, B saved around it when saveB.
func (g *z80cg) barrelCost(shiftDst string, saveB bool) (InstrCost, bool) {
	seq := []FormCount{{FormLDrn, 1}, {FormBarrelDE, 1}}
	if shiftDst == "HL" {
		seq = append(seq, FormCount{FormEXDEHL, 2})
	}
	if saveB {
		seq = append(seq, FormCount{FormPUSHrr, 1}, FormCount{FormPOPrr, 1})
	}
	return g.target.SeqCost(seq...)
}

// chainShiftCost is the cost of genShift's Z80 chain for a word: ADD HL,HL
// per place for a left shift of HL, a CB pair (SLA/RL, SRL/RR, SRA/RR)
// otherwise.
func (g *z80cg) chainShiftCost(mnem, shiftDst string, count int64) InstrCost {
	if mnem == "SLA" && shiftDst == "HL" {
		c, _ := g.target.SeqCost(FormCount{FormADDHLrr, int(count)})
		return c
	}
	c, _ := g.target.SeqCost(FormCount{FormSRLr, 2 * int(count)})
	return c
}

// genBarrelShiftConst shifts the word in shiftDst (HL or DE) by a constant
// count when the target has barrel shifts and they cost less than the Z80
// chain. It reports false, emitting nothing, otherwise. The shift's flags
// are not produced: callers exclude a shift whose carry is consumed.
func (g *z80cg) genBarrelShiftConst(mnem string, inst *Inst, shiftDst string, count int64) bool {
	op := barrelMnemonic(mnem)
	if !g.target.Has(FeatBarrelShiftDE) || op == "" || count < 1 || count > 15 || inst == g.shiftCarryInst ||
		shiftDst != "HL" && shiftDst != "DE" {
		return false
	}
	saveB := g.byteLiveAfter(inst, "B")
	barrel, ok := g.barrelCost(shiftDst, saveB)
	if !ok || !g.cheaper(barrel, g.chainShiftCost(mnem, shiftDst, count)) {
		return false
	}
	if saveB {
		g.emit("    PUSH BC")
	}
	g.emitf("    LD B, %d", count)
	if shiftDst == "HL" {
		g.emit("    EX DE, HL")
	}
	g.emitf("    %s DE, B", op)
	if shiftDst == "HL" {
		g.emit("    EX DE, HL")
	}
	if saveB {
		g.emit("    POP BC")
	}
	g.invalidate("B")
	g.invalidate("DE")
	g.invalidate("HL")
	return true
}

// byteLiveAfter reports whether a value other than inst's result lives in
// reg (or a pair containing it) after inst, or a scratch relocation uses it.
func (g *z80cg) byteLiveAfter(inst *Inst, reg string) bool {
	for r := range g.regsLiveAfterInst(inst) {
		if r == inst.Dst || g.deadConsts[r] {
			continue
		}
		loc := g.loc(r)
		if loc == reg || isPairReg(loc) && (highByte(loc) == reg || lowByte(loc) == reg) {
			return true
		}
	}
	for _, loc := range g.physOverride {
		if loc == reg || isPairReg(loc) && (highByte(loc) == reg || lowByte(loc) == reg) {
			return true
		}
	}
	return false
}
