package mir2

import "fmt"

// ADL pointer memory access (ADR 0054 §2): a 24-bit pointer occupies three
// bytes in memory and is loaded and stored whole with the eZ80 forms
// LD rr,(HL) / LD rr,(IX+d) / LD (HL),rr / LD (IX+d),rr / LD rr,(nn). The Z80
// byte-wise word paths cannot reach bits 16-23 of a pair.

// adlPointerMemory reports a load or store of a 24-bit pointer in ADL.
func (g *z80cg) adlPointerMemory(inst *Inst) bool {
	return g.adl && g.mod != nil && g.mod.PointerBits == 24 && IsPointer(inst.Ty)
}

// adlAddress places the address operand of inst in HL, IX or IY (or names a
// global directly) and returns the operand text for an indirect access plus
// the instructions that undo any save. avoid is a pair that must keep its
// value (the load destination or the store value).
func (g *z80cg) adlAddress(inst *Inst, avoid string) (operand string, restore []string) {
	p := g.loc(inst.Src[0])
	// Address registers folded by the global-field and direct-global
	// matchers have no materialised value: name the address.
	if info, ok := g.globalFieldAddr[inst.Src[0]]; ok && g.globalFieldSkip[inst.Src[0]] {
		return "(" + globalFieldLabel(info.sym, info.offset, info.fieldName) + ")", nil
	}
	if sym, ok := g.globalU16LoadSym[inst.Src[0]]; ok && inst.Op == OpLoad {
		return "(" + sanitizeIdent(sym) + ")", nil
	}
	if sym, ok := g.globalU16StoreSym[inst.Src[0]]; ok && inst.Op == OpStore {
		return "(" + sanitizeIdent(sym) + ")", nil
	}
	if g.deadConsts[inst.Src[0]] {
		if sym := g.ptrAddBaseSymbol(inst.Src[0]); sym != "" {
			return "(" + sym + ")", nil
		}
	}
	switch p {
	case "HL":
		return "(HL)", nil
	case "IX", "IY":
		return "(" + p + "+0)", nil
	}
	tmp := "IY"
	if avoid == "IY" {
		tmp = "IX"
	}
	g.emitf("    PUSH %s", tmp)
	switch {
	case isSpill(p):
		g.emitNativeSpillf(p, 0, 3, false, "    LD %s, (%s)", tmp, p)
	case isWholePair(p):
		g.emitf("    PUSH %s", p)
		g.emitf("    POP %s", tmp)
	default:
		if g.err == nil {
			g.err = fmt.Errorf("z80 codegen (ADL): %s: pointer address r%d has unsupported home %s", g.fn.Name, inst.Src[0], p)
		}
	}
	return "(" + tmp + "+0)", []string{"    POP " + tmp}
}

func (g *z80cg) genADLPointerLoad(inst *Inst, dst string) {
	target := dst
	spillDst := !isWholePair(dst)
	if spillDst {
		if !isSpill(dst) {
			if g.err == nil {
				g.err = fmt.Errorf("z80 codegen (ADL): %s: pointer load into %s", g.fn.Name, dst)
			}
			return
		}
		target = "HL"
		g.emit("    PUSH HL")
	}
	operand, restore := g.adlAddress(inst, target)
	g.emitNativeMemoryf(inst, 0, 3, "    LD %s, %s", target, operand)
	for _, s := range restore {
		g.emit(s)
	}
	if spillDst {
		g.emitNativeSpillf(dst, 0, 3, true, "    LD (%s), HL", dst)
		g.emit("    POP HL")
	}
	g.invalidate(target)
	g.invalidate(dst)
	if g.ptrAddPushHL == inst.Src[0] {
		if dst == "HL" && g.err == nil {
			g.err = fmt.Errorf("z80 codegen (ADL): %s: pointer load into HL over a saved base", g.fn.Name)
		}
		g.emit("    POP HL         ; restore base ptr (saved by ptr_add)")
		g.ptrAddPushHL = NoReg
		g.invalidate("HL")
	}
}

func (g *z80cg) genADLPointerStore(inst *Inst) {
	v := g.loc(inst.Src[1])
	val := v
	var after []string
	if !isWholePair(v) {
		val = "DE"
		if p := g.loc(inst.Src[0]); p == "DE" {
			val = "BC"
		}
		g.emitf("    PUSH %s", val)
		after = append(after, "    POP "+val)
		c, isConst := g.constVals[inst.Src[1]]
		switch {
		case isSpill(v):
			g.emitNativeSpillf(v, 0, 3, false, "    LD %s, (%s)", val, v)
		case isConst:
			g.emitf("    LD %s, %d", val, c&0xFFFFFF)
		case g.deadConsts[inst.Src[1]] && g.ptrAddBaseSymbol(inst.Src[1]) != "":
			g.emitf("    LD %s, %s", val, g.ptrAddBaseSymbol(inst.Src[1]))
		default:
			if g.err == nil {
				g.err = fmt.Errorf("z80 codegen (ADL): %s: pointer store value r%d has unsupported home %s", g.fn.Name, inst.Src[1], v)
			}
		}
	}
	operand, restore := g.adlAddress(inst, val)
	g.emitNativeMemoryf(inst, 0, 3, "    LD %s, %s", operand, val)
	for _, s := range restore {
		g.emit(s)
	}
	for i := len(after) - 1; i >= 0; i-- {
		g.emit(after[i])
	}
	if len(after) > 0 {
		g.invalidate(val)
	}
}

// NarrowADLPointerTypes prepares a module with the 24-bit pointer ABI for the
// Z80 emitter in ADL mode (ADR 0054). The emitter's register representation
// of a pointer is one pair whatever its width, and in ADL every pair copy,
// spill and pointer memory access already moves 24 bits; its width tests
// (Ty.Width() == 16 / >= 24) instead select the main+shadow "wide" paths
// for anything wider than 16. So the types of values (instructions, block
// parameters, function parameters and returns) are relabelled to 16-bit
// pointers with the same pointee. Storage — globals, struct and array
// layouts, sizeof, static-data relocations — keeps the 24-bit types and
// 3-byte pointers; Module.PointerBits stays 24 and records that pointers in
// memory are 3 bytes (adlPointerMemory). Idempotent.
func NarrowADLPointerTypes(m *Module) {
	if m.PointerBits != 24 {
		return
	}
	narrow := func(t Ty) Ty {
		if p, ok := t.(*ptrTy); ok && p.width == 24 {
			return PointerToFor(16, p.elem)
		}
		return t
	}
	for _, f := range m.Funcs {
		// Pointer + integer written as add: make it a ptr_add, whose ADL
		// form widens the 16-bit offset to 24 bits (ADR 0054 §3). Decided on
		// the 24-bit types, before relabelling.
		info := collectRegInfo(f)
		isPtr := func(r Reg) bool { i, ok := info[r]; return ok && IsPointer(i.Ty) }
		for _, b := range f.Blocks {
			for _, inst := range b.Insts {
				// Frontends may type ptr + int as an integer add (Nanz:
				// "p + u16(n)" is u16); the operand types decide.
				if inst.Op != OpAdd || isPtr(inst.Src[0]) == isPtr(inst.Src[1]) {
					continue
				}
				if !isPtr(inst.Src[0]) {
					inst.Src[0], inst.Src[1] = inst.Src[1], inst.Src[0]
				}
				inst.Op = OpPtrAdd
				inst.Ty = info[inst.Src[0]].Ty
			}
		}
		for i := range f.Contract.Params {
			f.Contract.Params[i].Ty = narrow(f.Contract.Params[i].Ty)
		}
		for i := range f.Contract.Returns {
			f.Contract.Returns[i].Ty = narrow(f.Contract.Returns[i].Ty)
		}
		for _, b := range f.Blocks {
			for i := range b.Params {
				b.Params[i].Ty = narrow(b.Params[i].Ty)
			}
			for _, inst := range b.Insts {
				// A conversion between the two pointer ABIs (an HIR address
				// expression typed with the 16-bit default flowing into a
				// 24-bit pointer) is a copy: in ADL every pointer value
				// already holds 24 bits.
				if (inst.Op == OpExt || inst.Op == OpSext || inst.Op == OpTrunc) && IsPointer(inst.Ty) && inst.SrcTy != nil && IsPointer(inst.SrcTy) {
					inst.Op, inst.SrcTy = OpMove, nil
				}
				inst.Ty = narrow(inst.Ty)
				if inst.SrcTy != nil {
					inst.SrcTy = narrow(inst.SrcTy)
				}
				for k := range inst.IndirectParamTys {
					inst.IndirectParamTys[k] = narrow(inst.IndirectParamTys[k])
				}
				for k := range inst.IndirectReturnTys {
					inst.IndirectReturnTys[k] = narrow(inst.IndirectReturnTys[k])
				}
				for k := range inst.ExtraRetTys {
					inst.ExtraRetTys[k] = narrow(inst.ExtraRetTys[k])
				}
			}
		}
	}
}

// emitADLExtendTo makes bits 16-23 of the 24-bit home of a value (any pair or
// a 3-byte spill home) the zero or sign extension of its low 16 bits: an
// integer converted to a pointer in ADL. Flags are clobbered.
func (g *z80cg) emitADLExtendTo(loc string, signed bool) {
	switch loc {
	case "BC", "DE":
		g.emitADLExtendPair(loc, signed)
	case "HL":
		g.emit("    PUSH DE")
		g.emit("    EX DE, HL")
		g.emitADLExtendPair("DE", signed)
		g.emit("    EX DE, HL")
		g.emit("    POP DE")
	case "IX", "IY":
		g.emit("    PUSH DE")
		g.emitf("    PUSH %s", loc)
		g.emit("    POP DE")
		g.emitADLExtendPair("DE", signed)
		g.emit("    PUSH DE")
		g.emitf("    POP %s", loc)
		g.emit("    POP DE")
	default:
		if isSpill(loc) {
			g.emit("    PUSH DE")
			g.emitf("    LD DE, (%s)", loc)
			g.emitADLExtendPair("DE", signed)
			g.emitf("    LD (%s), DE", loc)
			g.emit("    POP DE")
			return
		}
		if g.err == nil {
			g.err = fmt.Errorf("z80 codegen (ADL): %s: cannot widen a pointer in %s", g.fn.Name, loc)
		}
	}
	g.invalidate(loc)
}

// adlPointerOperand reports a pointer-typed vreg.
func (g *z80cg) adlPointerOperand(r Reg) bool {
	info, ok := g.regInfo[r]
	return ok && r != NoReg && IsPointer(info.Ty)
}

// adlScratch is a 3-byte static cell used to read bits 16-23 of a pair
// (ADL has no instruction that moves them to a byte register). Static
// storage, not stack tricks: the Agon runs with interrupts enabled.
const adlScratch = "__adl_scratch"

func (g *z80cg) adlCapturePointerUpper(src string) {
	g.needsADLScratch = true
	switch {
	case isWholePair(src):
		g.emitf("    LD (%s), %s", adlScratch, src)
	case isSpill(src):
		g.emit("    PUSH AF")
		g.emitf("    LD A, (%s+2)", src)
		g.emitf("    LD (%s+2), A", adlScratch)
		g.emit("    POP AF")
	default:
		if g.err == nil {
			g.err = fmt.Errorf("z80 codegen (ADL): %s: pointer in %s", g.fn.Name, src)
		}
	}
}

func (g *z80cg) adlStorePointerUpper(dst string) {
	g.emit("    PUSH AF")
	g.emitf("    LD A, (%s+2)", adlScratch)
	switch {
	case isSpill(dst):
		g.emitf("    LD (%s+2), A", dst)
	case dst == "HL" || dst == "DE" || dst == "BC":
		g.emit("    EXX")
		g.emitf("    LD %s, A", lowByte(dst))
		g.emit("    EXX")
	default:
		if g.err == nil {
			g.err = fmt.Errorf("z80 codegen (ADL): %s: wide pointer conversion into %s", g.fn.Name, dst)
		}
	}
	g.emit("    POP AF")
	g.invalidate(dst)
}

// wordImm is the immediate of a pair-width constant: its low 16 bits, or in
// ADL all 24 bits of a pointer constant (an address above 64 KB).
func (g *z80cg) wordImm(ty Ty, v int64) int64 {
	if g.adl && ty != nil && IsPointer(ty) {
		return v & 0xFFFFFF
	}
	return v & 0xFFFF
}

// adlOffsetSigned decides how a pointer-arithmetic offset is widened: from
// the instruction's recorded source signedness, else the register's type.
func (g *z80cg) adlOffsetSigned(inst *Inst, off Reg) bool {
	switch inst.OffsetSign {
	case OffsetSigned:
		return true
	case OffsetUnsigned:
		return false
	}
	info, ok := g.regInfo[off]
	return ok && info.Ty != nil && IsSigned(info.Ty)
}
