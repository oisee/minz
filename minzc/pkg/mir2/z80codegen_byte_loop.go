package mir2

// Bulk intrinsics are expanded with explicit adapters and liveness-based
// preservation. They never rely on a soft register class landing in BC.
func (g *z80cg) genByteLoop(x *Inst) {
	g.materializePendingAcc(x)
	g.materializePendingFlag(x)
	if g.functionOptions.CompactByteLoops {
		g.genCompactByteLoop(x)
		return
	}
	if x.Sym == copyBytesIntrinsic {
		g.genCopyBytes(x)
		return
	}
	if x.Sym == fillBytesIntrinsic {
		g.genFillBytes(x)
		return
	}
	g.genScanZero(x)
}

// genScanZero emits the CPIR scan of a scan_zero16 intrinsic.
func (g *z80cg) genScanZero(x *Inst) {
	restore := g.saveByteLoopScratch(x, "AF", "HL", "BC")
	g.emitParallelCopy([]parallelCopy{{srcName: g.loc(x.Args[0]), dstName: "HL", ty: TyPtr}})
	g.emit("    XOR A")
	label := g.trampIdx
	g.trampIdx++
	if g.wordInWidePair(x.Ty) && x.Ty == TyU16 {
		// ADL, base+i scan with a 16-bit index: HL and BC count 24 bits, the
		// index wraps at 65536. Scan 65536 bytes per round (BC = $010000);
		// after a miss, HL steps back 65536 bytes to base+0 again.
		g.emitf(".byte_scan_%d:", label)
		g.emit("    LD BC, 65536")
		g.emit("    CPIR")
		g.emitf("    JR Z, .byte_scan_hit_%d", label)
		g.emit("    LD BC, -65536")
		g.emit24("    ADD HL, BC")
		g.emitf("    JR .byte_scan_%d", label)
		g.emitf(".byte_scan_hit_%d:", label)
	} else {
		g.emit("    LD BC, 0")
		g.emitf(".byte_scan_%d:", label)
		g.emit("    CPIR")
		// Exhaustion is not a successful match. A 16-bit scalar walk wraps and
		// continues searching, so the block search must do the same (in ADL:
		// a 24-bit pointer walk, as HL and BC count 24 bits).
		g.emitf("    JP NZ, .byte_scan_%d", label)
	}
	if IsPointer(x.Ty) {
		g.emit("    DEC HL")
	} else {
		// BC = -(length+1) modulo 65536. This is HL-1-base without
		// keeping the base alive across the scan.
		g.emit("    LD HL, 65535")
		g.emit("    OR A")
		g.emit("    SBC HL, BC")
	}
	g.emitMov(g.loc(x.Dst), "HL", 16)
	restore()
	for _, p := range []string{"A", "HL", "BC"} {
		g.invalidate(p)
	}
	g.lastFlagsLhs, g.lastFlagsRhs = "", ""
}

func (g *z80cg) genFillBytes(x *Inst) {
	restore := g.saveByteLoopScratch(x, "AF", "HL", "DE", "BC")
	e := x.ByteLoop
	preserveValueA := e.CountTy == TyU8 && e.CountSymbol == "" && e.ValueSymbol == ""
	moves := []parallelCopy{{srcName: g.loc(x.Args[0]), dstName: "HL", ty: TyPtr}}
	if e.CountSymbol == "" {
		dst := "BC"
		if e.CountTy == TyU8 {
			dst = "C"
		}
		moves = append(moves, parallelCopy{srcName: g.loc(x.Args[1]), dstName: dst, ty: e.CountTy})
	}
	if e.ValueSymbol == "" {
		valueHome := "E"
		if preserveValueA {
			valueHome = "A"
		}
		moves = append(moves, parallelCopy{srcName: g.loc(x.Args[2]), dstName: valueHome, ty: TyU8})
	}
	g.emitParallelCopy(moves)
	if e.CountSymbol != "" {
		g.emitf("    LD A, (%s)", sanitizeIdent(e.CountSymbol))
		g.emit("    LD C, A")
	}
	if e.CountTy == TyU8 {
		g.emit("    LD B, 0")
	}
	if preserveValueA {
		// INC/DEC tests the original byte count without destroying the fill value
		// in A. In particular, 255 wraps to 0 then back to 255 and stays nonzero.
		g.emit("    INC C")
		g.emit("    DEC C")
	} else {
		g.emit("    LD A, C")
		if e.CountTy == TyU8 {
			g.emit("    OR A")
		} else {
			g.emit("    OR B")
		}
	}
	label := g.trampIdx
	g.trampIdx++
	g.emitf("    JRS Z, .byte_fill_done_%d", label)
	if e.ValueSymbol != "" {
		g.emitf("    LD A, (%s)", sanitizeIdent(e.ValueSymbol))
	} else if !preserveValueA {
		g.emit("    LD A, E")
	}
	g.emit("    LD (HL), A")
	if e.CountTy == TyU8 {
		g.emit("    DEC C")
	} else {
		g.emit("    DEC BC")
		g.emit("    LD A, B")
		g.emit("    OR C")
	}
	g.emitf("    JRS Z, .byte_fill_done_%d", label)
	if g.pairs24() {
		// ADL: DE is a 24-bit address and LDIR counts all 24 bits of BC.
		g.emit("    PUSH HL")
		g.emit("    POP DE")
		g.emitADLExtendPair("BC", false)
	} else {
		g.emit("    LD D, H")
		g.emit("    LD E, L")
	}
	g.emit("    INC DE")
	g.emit("    LDIR")
	g.emitf(".byte_fill_done_%d:", label)
	restore()
	for _, p := range []string{"A", "HL", "DE", "BC"} {
		g.invalidate(p)
	}
	g.lastFlagsLhs, g.lastFlagsRhs = "", ""
}

func (g *z80cg) genCopyBytes(x *Inst) {
	restore := g.saveByteLoopScratch(x, "AF", "HL", "DE", "BC")
	counter := "BC"
	if x.ByteLoop.CountTy == TyU8 {
		counter = "C"
	}
	g.emitParallelCopy([]parallelCopy{{srcName: g.loc(x.Args[0]), dstName: "DE", ty: TyPtr}, {srcName: g.loc(x.Args[2]), dstName: "HL", ty: TyPtr}, {srcName: g.loc(x.Args[1]), dstName: counter, ty: x.ByteLoop.CountTy}})
	if x.ByteLoop.CountTy == TyU8 {
		g.emit("    LD B, 0")
	}
	g.emit("    LD A, C")
	g.emit("    OR B")
	label := g.trampIdx
	g.trampIdx++
	g.emitf("    JRS Z, .byte_copy_done_%d", label)
	if g.wide24() {
		g.emitADLExtendPair("BC", false) // LDIR counts all 24 bits of BC
	}
	g.emit("    LDIR")
	g.emitf(".byte_copy_done_%d:", label)
	restore()
	for _, p := range []string{"A", "HL", "DE", "BC"} {
		g.invalidate(p)
	}
	g.lastFlagsLhs, g.lastFlagsRhs = "", ""
}

// A predicate allocated directly to F need not be a pending comparison. Keep
// those flags as well; arithmetic scratch helpers intentionally preserve only A.
func (g *z80cg) saveByteLoopScratch(x *Inst, pairs ...string) func() {
	keepFlags := false
	for r := range g.scratchLiveAfter(x) {
		if r != x.Dst && g.loc(r) == "F" {
			keepFlags = true
		}
	}
	if keepFlags {
		g.emit("    PUSH AF")
	}
	restore := g.saveLiveScratch(x, pairs...)
	return func() {
		restore()
		if keepFlags {
			g.emit("    POP AF")
		}
	}
}
