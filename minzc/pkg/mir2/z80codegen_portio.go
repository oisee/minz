package mir2

// Port I/O (Nanz @in8/@out8/@in16/@out16).
//
//	OpIn8  Imm port            IN A,(n)                 writes A; no flags
//	OpIn8  Src[0] = u8 port    LD C,p / LD B,0 / IN A,(C)
//	OpOut8 Src[0] = value, Imm OUT (n),A                no registers, no flags
//	OpOut8 Src[1] = u8 port    LD C,p / LD B,0 / OUT (C),A
//	OpIn16 Imm / Src[0] = u16  LD BC,port / IN A,(C)    IN r,(C) sets S Z P/V, H=N=0
//	OpOut16 Imm / Src[1] = u16 LD BC,port / OUT (C),A   no flags
//
// The value goes through A. A live value in A, and a live BC when the (C)
// form is used, are preserved; a predicate held in F is materialised before
// IN r,(C). The result is copied to its home after BC is restored, so a
// result allocated to B or C is not lost.
func (g *z80cg) genPortIO(inst *Inst) {
	in := inst.Op == OpIn8 || inst.Op == OpIn16
	wide := inst.Op == OpIn16 || inst.Op == OpOut16
	portReg, valReg := inst.Src[0], NoReg
	if !in {
		portReg, valReg = inst.Src[1], inst.Src[0]
	}
	viaC := wide || portReg != NoReg
	if in && viaC {
		g.materializePendingFlag(inst) // IN r,(C) writes S, Z, P/V
		g.lastFlagsLhs, g.lastFlagsRhs = "", ""
	}
	dst := ""
	if in {
		dst = g.loc(inst.Dst)
	}
	// A port operand held in A and needed later is moved out first: the
	// (C) forms overwrite A after reading it.
	if portReg != NoReg && g.loc(portReg) == "A" {
		g.saveAccOperandIfLive(portReg, inst)
	}
	// A is overwritten unless it is the result's home or already the value.
	if (in && dst != "A") || (!in && g.loc(valReg) != "A") {
		g.materializePendingAcc(inst)
		g.saveABeforeOverwrite(inst)
		if restore := g.saveAccIfLive(inst); restore != nil {
			defer restore()
		}
	}
	portLoc := ""
	if portReg != NoReg {
		portLoc = g.loc(portReg)
	}
	valLoc := ""
	if !in {
		valLoc = g.loc(valReg)
	}
	if !viaC {
		if !in {
			g.emitLD8("A", valLoc)
			g.emitf("    OUT (0x%02X), A", inst.Imm&0xFF)
			return
		}
		g.emitf("    IN A, (0x%02X)", inst.Imm&0xFF)
		g.invalidate("A")
		if dst != "A" {
			g.emitLD8(dst, "A")
		}
		return
	}

	// (C) forms. Save BC if something other than this instruction's own
	// operands needs it afterwards.
	pushBC := false
	for r := range g.regsLiveAfterInst(inst) {
		if r == inst.Dst {
			continue
		}
		if l := g.loc(r); l == "B" || l == "C" || l == "BC" {
			pushBC = true
			break
		}
	}
	if pushBC {
		g.emit("    PUSH BC")
	}
	// Value into A first unless the port is in A (then the port goes to C
	// first; a value in B or C is parked in the other byte of BC, which is
	// saved or dead).
	if !in && portLoc != "A" {
		g.emitLD8("A", valLoc)
	}
	switch {
	case portReg == NoReg:
		g.emitf("    LD BC, 0x%04X", inst.Imm&0xFFFF)
	case wide:
		switch {
		case portLoc == "BC":
		case isSpill(portLoc):
			g.emitf("    LD BC, (%s)", portLoc)
		case isPairReg(portLoc):
			g.emitf("    LD B, %s", highByte(portLoc))
			g.emitf("    LD C, %s", lowByte(portLoc))
		default:
			g.comment("port: unsupported u16 port location " + portLoc)
			g.emitf("    LD BC, (%s)", portLoc)
		}
	default:
		if !in && portLoc == "A" && (valLoc == "B" || valLoc == "C") {
			if valLoc == "C" {
				g.emit("    LD B, C")
			}
			g.emit("    LD C, A")
			g.emit("    LD A, B")
		} else {
			switch {
			case isSpill(portLoc):
				g.emitf("    LD BC, (%s)", portLoc)
			case portLoc != "C":
				g.emitLD8("C", portLoc)
			}
			if !in && portLoc == "A" {
				g.emitLD8("A", valLoc)
			}
		}
		g.emit("    LD B, 0")
	}
	g.invalidate("B")
	g.invalidate("C")
	if in {
		g.emit("    IN A, (C)")
		g.invalidate("A")
	} else {
		g.emit("    OUT (C), A")
	}
	if pushBC {
		g.emit("    POP BC")
	}
	if in && dst != "A" {
		g.emitLD8(dst, "A")
	}
}
