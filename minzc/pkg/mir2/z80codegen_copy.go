package mir2

import (
	"fmt"

	"github.com/minz/minzc/pkg/z80spec"
)

// parallelCopy is a single register-to-register move in a parallel copy sequence.
type parallelCopy struct {
	srcName string
	dstName string
	ty      Ty
	// isImm marks a constant rematerialisation: no source register, just emit
	// LD dstName, immVal after all register-to-register copies are resolved.
	// An immediate copy with a srcName carries a link-time address: the
	// symbol in srcName is loaded instead of immVal (LD rr, sym).
	isImm  bool
	immVal int64
}

// buildReturnCopies computes the parallel copies needed to move return values
// into their calling-convention physical registers.
// Using parallel copy resolution (instead of sequential emitMov) is essential
// when two return values are allocated to the same physical register after
// constant folding/PBQP — sequential moves would clobber one value.
func (g *z80cg) buildReturnCopies(vals []Reg) []parallelCopy {
	var copies []parallelCopy
	for i, rv := range vals {
		if i >= len(g.fn.Contract.Returns) {
			break
		}
		if rv == NoReg {
			continue // void call result; return register already correct
		}
		ret := g.fn.Contract.Returns[i]
		retLoc := canonicalReturnLoc(ret.Class, ret.Ty)
		src := g.loc(rv)
		if src != retLoc && !g.holdsValue(retLoc, src) {
			copies = append(copies, parallelCopy{srcName: src, dstName: retLoc, ty: ret.Ty})
		}
	}
	return copies
}

// buildBlockCopies computes the parallel copies needed to pass args to a
// target block's formal parameters, including coalesced destinations so scratch
// selection knows which registers already hold their final values.
func (g *z80cg) buildBlockCopies(f *Func, targetName string, args []Reg) []parallelCopy {
	if len(args) == 0 {
		return nil
	}
	var target *Block
	for _, b := range f.Blocks {
		if b.Label == targetName {
			target = b
			break
		}
	}
	if target == nil {
		return nil
	}
	var copies []parallelCopy
	for i, arg := range args {
		if i >= len(target.Params) {
			break
		}
		// The destination is the target's entry state, where no relocation
		// exists (enterBlockState clears physOverride): always the allocated
		// home. A parameter can share its vreg with a value this block reads
		// (a loop header's parameter read in the latch); that value's
		// block-local relocation must not redirect the copy, or the target
		// reads its stale home (the header test spun on C while i+1 went to B).
		param := target.Params[i].Dst
		dst := g.physNameFor(g.ar.Loc(param), param)
		ty := target.Params[i].Ty
		// Use g.loc (which respects physOverride) so that values saved to scratch
		// registers by materializePendingAcc/materializePendingFlag are correctly
		// moved to their canonical destination in the target block.
		src := g.loc(arg)
		if src == dst {
			// Keep coalesced destinations visible to cycle scratch selection.
			copies = append(copies, parallelCopy{srcName: src, dstName: dst, ty: ty})
			continue
		}
		// If this argument is a compile-time constant, mark it for deferred
		// rematerialisation AFTER all register-to-register copies are resolved.
		// Emitting LD dst, imm inline would clobber live source registers that
		// other copies still need (BUG-002).
		// Guard: only rematerialise if src != dst (handled above) to avoid
		// overwriting a live value when a const reg was pre-coalesced with its
		// loop param (they share a root; the const check would fire spuriously).
		if cv, isConst := g.constVals[arg]; isConst && dst != "" {
			copies = append(copies, parallelCopy{dstName: dst, ty: ty, isImm: true, immVal: cv})
			continue
		}
		if src != "" {
			copies = append(copies, parallelCopy{srcName: src, dstName: dst, ty: ty})
		}
	}
	return copies
}

// emitParallelCopy resolves and emits a set of parallel register moves,
// correctly handling cycles (e.g. HL↔DE → EX DE,HL).
// Constant rematerialisations (isImm=true) are emitted AFTER all register-to-
// register moves so they don't clobber live source registers.
func (g *z80cg) emitParallelCopy(copies []parallelCopy) {
	// A terminator's proof that A is dead outside this copy list applies to
	// this call only, not to nested or later copies.
	accFree := g.edgeAccFree
	g.edgeAccFree = false
	if len(copies) == 0 {
		return
	}
	// Snapshot wide inputs before any destination write. Word cycle shortcuts
	// only move the main bank; a DWord edge must also preserve shadow values.
	// Non-wide moves are resolved while all wide originals are on the stack.
	var wide, narrow []parallelCopy
	for _, c := range copies {
		if z80ValueWidth(c.ty) >= 24 && !c.isImm && c.srcName != c.dstName {
			wide = append(wide, c)
		} else {
			narrow = append(narrow, c)
		}
	}
	if len(wide) > 0 {
		for _, c := range wide {
			for bank := 0; bank < 2; bank++ {
				if isSpill(c.srcName) {
					g.emit("    PUSH HL")
					if bank == 0 {
						g.loadSpill16("HL", c.srcName)
					} else if z80ValueWidth(c.ty) == 24 {
						g.emit("    PUSH AF")
						g.emitLD8("L", c.srcName+"+2")
						g.emit("    LD H, 0")
						g.emit("    POP AF")
					} else {
						g.loadSpill16("HL", c.srcName+"+2")
					}
					g.emit("    EX (SP), HL")
				} else {
					g.emitf("    PUSH %s", c.srcName)
				}
				g.emit("    EXX")
			}
		}
		g.emitParallelCopy(narrow)
		for i := len(wide) - 1; i >= 0; i-- {
			c := wide[i]
			for bank := 1; bank >= 0; bank-- {
				g.emit("    EXX")
				if isSpill(c.dstName) {
					g.emit("    EX (SP), HL")
					if bank == 0 {
						g.storeSpill16(c.dstName, "HL")
					} else if z80ValueWidth(c.ty) == 24 {
						g.emit("    PUSH AF")
						g.emitLD8(c.dstName+"+2", "L")
						g.emit("    POP AF")
					} else {
						g.storeSpill16(c.dstName+"+2", "HL")
					}
					g.emit("    POP HL")
				} else {
					g.emitf("    POP %s", c.dstName)
				}
			}
		}
		return
	}
	// A pair and either of its halves are the same storage. Resolve mixed
	// pair/byte shuffles at byte granularity so both dependency ordering and
	// cycle breaking see the actual registers (e.g. IY->DE, C->IYH).
	partialOverlap := false
	for _, a := range copies {
		for _, b := range copies {
			if !a.isImm && !b.isImm && a.dstName != b.srcName &&
				z80spec.Overlaps(a.dstName, b.srcName) {
				partialOverlap = true
			}
		}
	}
	if partialOverlap && g.pairs24() {
		// ADL: a pair may hold a 24-bit value, so pair copies must not be
		// split into bytes. Snapshot their sources on the stack (3 bytes
		// each), resolve the remaining byte shuffle, then pop the pairs into
		// their destinations (ADR 0054 §3).
		var whole, rest []parallelCopy
		home := func(n string) bool { return isWholePair(n) || isSpill(n) && g.adlHomeWidth(n) == 3 }
		for _, c := range copies {
			if !c.isImm && z80ValueWidth(c.ty) > 8 && z80ValueWidth(c.ty) <= 16 && home(c.srcName) && home(c.dstName) && c.srcName != c.dstName {
				whole = append(whole, c)
			} else {
				rest = append(rest, c)
			}
		}
		if len(whole) > 0 {
			for _, c := range whole {
				if isSpill(c.srcName) {
					g.emit("    PUSH HL")
					g.emitf("    LD HL, (%s)", c.srcName)
					g.emit("    EX (SP), HL")
				} else {
					g.emitf("    PUSH %s", c.srcName)
				}
			}
			g.edgeAccFree = accFree
			g.emitParallelCopy(rest)
			for i := len(whole) - 1; i >= 0; i-- {
				c := whole[i]
				if isSpill(c.dstName) {
					g.emit("    EX (SP), HL")
					g.emitf("    LD (%s), HL", c.dstName)
					g.emit("    POP HL")
				} else {
					g.emitf("    POP %s", c.dstName)
					g.invalidate(c.dstName)
				}
			}
			return
		}
	}
	if partialOverlap {
		var bytes []parallelCopy
		for _, c := range copies {
			if c.isImm || z80ValueWidth(c.ty) > 16 || c.srcName == "F" || c.dstName == "F" {
				bytes = append(bytes, c)
				continue
			}
			if z80ValueWidth(c.ty) > 8 && (isPairReg(c.srcName) || isSpill(c.srcName)) &&
				(isPairReg(c.dstName) || isSpill(c.dstName)) {
				srcHi, srcLo := highByte(c.srcName), lowByte(c.srcName)
				dstHi, dstLo := highByte(c.dstName), lowByte(c.dstName)
				if isSpill(c.srcName) {
					srcHi, srcLo = c.srcName+"+1", c.srcName
				}
				if isSpill(c.dstName) {
					dstHi, dstLo = c.dstName+"+1", c.dstName
				}
				bytes = append(bytes,
					parallelCopy{srcName: srcHi, dstName: dstHi, ty: TyU8},
					parallelCopy{srcName: srcLo, dstName: dstLo, ty: TyU8})
			} else {
				// Match emitSingleCopy's truncation/zero-extension semantics.
				c.ty = TyU8
				if isPairReg(c.srcName) {
					c.srcName = lowByte(c.srcName)
				}
				if isPairReg(c.dstName) {
					bytes = append(bytes, parallelCopy{dstName: highByte(c.dstName), ty: TyU8, isImm: true})
					c.dstName = lowByte(c.dstName)
				}
				bytes = append(bytes, c)
			}
		}
		copies = bytes
	}
	type move struct {
		src, dst string
		ty       Ty
		done     bool
	}
	// Separate constants from register moves; emit register moves first.
	var immCopies []parallelCopy
	var regCopies []parallelCopy
	for _, c := range copies {
		if c.isImm {
			immCopies = append(immCopies, c)
		} else {
			regCopies = append(regCopies, c)
		}
	}
	moves := make([]move, len(regCopies))
	for i, c := range regCopies {
		moves[i] = move{src: c.srcName, dst: c.dstName, ty: c.ty, done: c.srcName == c.dstName}
	}
	// accInOtherMove reports whether a move other than i, pending or done
	// (including identities, which pin a value in place), touches A. Constant
	// copies are emitted after every register move and may overwrite A.
	accInOtherMove := func(i int) bool {
		inA := func(loc string) bool { return loc == "A" || z80spec.Overlaps(loc, "A") }
		for j := range moves {
			if j != i && (inA(moves[j].src) || inA(moves[j].dst)) {
				return true
			}
		}
		return false
	}

	for {
		// Emit any move whose dst is not a source of another pending move.
		progress := false
		for i := range moves {
			if moves[i].done {
				continue
			}
			dstNeeded := false
			for j := range moves {
				if j != i && !moves[j].done && moves[j].src == moves[i].dst {
					dstNeeded = true
					break
				}
			}
			if !dstNeeded {
				if moves[i].src == "F" && accFree && z80ValueWidth(moves[i].ty) <= 16 &&
					!isZ80WideInt(moves[i].ty) && !accInOtherMove(i) {
					// A is dead outside the list (accFree) and no other move of
					// the list reads or writes it: build the predicate there
					// without saving A.
					if !g.emitKnownFlagCopy(moves[i].dst, z80ValueWidth(moves[i].ty), true) {
						g.flagReadError()
					}
					moves[i].done = true
					progress = true
					break
				}
				g.emitSingleCopy(moves[i].src, moves[i].dst, moves[i].ty)
				moves[i].done = true
				progress = true
				break
			}
		}
		if progress {
			continue
		}

		// All remaining moves form cycles.  Find first undone.
		first := -1
		undone := 0
		for i := range moves {
			if !moves[i].done {
				undone++
				if first == -1 {
					first = i
				}
			}
		}
		if first == -1 {
			break
		}

		// Special case: HL↔DE two-node cycle → EX DE, HL.
		if undone == 2 {
			a, b := -1, -1
			for i := range moves {
				if !moves[i].done {
					if a == -1 {
						a = i
					} else {
						b = i
					}
				}
			}
			as, ad := moves[a].src, moves[a].dst
			bs, bd := moves[b].src, moves[b].dst
			if (as == "HL" && ad == "DE" && bs == "DE" && bd == "HL") ||
				(as == "DE" && ad == "HL" && bs == "HL" && bd == "DE") {
				g.emit("    EX DE, HL")
				moves[a].done = true
				moves[b].done = true
				continue
			}
		}

		// General cycle: break with a temporary.
		m := &moves[first]
		if z80ValueWidth(m.ty) <= 8 {
			// u8 cycle: break by saving the first node's source to a scratch register.
			//
			// Walk BACKWARD through the cycle so we always read old values.
			// Example 3-cycle D→C, C→E, E→D (scratch=A):
			//   LD A, D     (save D into scratch)
			//   LD D, E     (backward: who writes TO D? E→D. E still original.)
			//   LD E, C     (backward: who writes TO E? C→E. C still original.)
			//   LD C, A     (put D_old into C via scratch)
			//
			// Only borrow A, saving AF first. Other unused byte registers may
			// hold values live across the edge, outside this copy list.
			cycleRegs := map[string]bool{}
			for i := range moves {
				if !moves[i].done {
					cycleRegs[moves[i].src] = true
					cycleRegs[moves[i].dst] = true
				}
				// Also mark done-move destinations as live (they hold values).
				if moves[i].done {
					cycleRegs[moves[i].dst] = true
				}
			}
			scratch := "A"

			if cycleRegs[scratch] {
				// A main-bank byte cycle can borrow an entire disjoint pair.
				// Saving that pair preserves values live outside the copy list;
				// checking every original operand (including identities, completed
				// copies and immediates) protects values within the list too.
				var cycle []int
				cur := m.src
				mainByte := func(name string) bool {
					return name == "A" || name == "B" || name == "C" || name == "D" || name == "E" || name == "H" || name == "L"
				}
				closed := mainByte(m.src) && mainByte(m.dst)
				cycle = append(cycle, first)
				for closed && cur != m.dst {
					found := -1
					for i := range moves {
						if !moves[i].done && i != first && moves[i].dst == cur {
							found = i
							break
						}
					}
					if found < 0 || len(cycle) >= len(moves) || z80ValueWidth(moves[found].ty) > 8 ||
						!mainByte(moves[found].src) || !mainByte(moves[found].dst) {
						closed = false
						break
					}
					cycle = append(cycle, found)
					cur = moves[found].src
				}
				if closed {
					for _, pair := range []string{"BC", "DE", "HL"} {
						free := true
						for _, c := range copies {
							if z80spec.Overlaps(pair, c.dstName) || (!c.isImm && z80spec.Overlaps(pair, c.srcName)) {
								free = false
								break
							}
						}
						if !free {
							continue
						}
						tmp := highByte(pair)
						g.emitf("    PUSH %s", pair)
						g.emitLD8(tmp, m.src)
						for _, i := range cycle[1:] {
							g.emitLD8(moves[i].dst, moves[i].src)
						}
						g.emitLD8(m.dst, tmp)
						g.emitf("    POP %s", pair)
						for _, i := range cycle {
							moves[i].done = true
						}
						break
					}
				}
				if m.done {
					continue
				}
				// A participates in the shuffle. Snapshot the pending sources on
				// the stack; shadow AF protects the main accumulator.
				// Give shadow F the original flags too: a snapshot read through
				// shadow A may subsequently be popped into the main accumulator.
				g.emit("    PUSH AF")
				g.emit("    EX AF, AF'")
				g.emit("    POP AF")
				g.emit("    EX AF, AF'")
				var pending []int
				for i := range moves {
					if moves[i].done || z80ValueWidth(moves[i].ty) > 8 {
						continue
					}
					pending = append(pending, i)
					if moves[i].src != "A" {
						g.emit("    EX AF, AF'")
						g.emitLD8("A", moves[i].src)
					}
					g.emit("    PUSH AF")
					if moves[i].src != "A" {
						g.emit("    EX AF, AF'")
					}
				}
				for j := len(pending) - 1; j >= 0; j-- {
					i := pending[j]
					if moves[i].dst != "A" {
						g.emit("    EX AF, AF'")
					}
					g.emit("    POP AF")
					if moves[i].dst != "A" {
						g.emitLD8(moves[i].dst, "A")
						g.emit("    EX AF, AF'")
					}
					moves[i].done = true
				}
				continue
			}

			firstDst := m.dst
			// A is not in the cycle; save it only when a value outside
			// the copy list may live there.
			if !accFree {
				g.emit("    PUSH AF")
			}
			if m.src != scratch {
				g.emitSingleCopy(m.src, scratch, m.ty)
			}
			m.done = true
			cur := m.src // start at the freed slot (m.src saved to scratch)
			for {
				found := false
				for i := range moves {
					if !moves[i].done && moves[i].dst == cur {
						g.emitSingleCopy(moves[i].src, moves[i].dst, moves[i].ty)
						cur = moves[i].src // the source is the new freed slot
						moves[i].done = true
						found = true
						break
					}
				}
				if !found {
					break
				}
			}
			if firstDst != scratch {
				g.emitSingleCopy(scratch, firstDst, m.ty)
			}
			if accFree {
				g.invalidate("A")
			} else {
				g.emit("    POP AF")
			}
		} else {
			// Walk backwards around a word cycle, just as for byte cycles.
			// Saving src frees src, not dst: BC->HL, HL->DE, DE->BC
			// becomes PUSH BC; BC=DE; DE=HL; POP HL.
			if isSpill(m.src) {
				g.emit("    PUSH HL")
				g.loadSpill16("HL", m.src)
				g.emit("    EX (SP), HL")
			} else {
				g.emitf("    PUSH %s", m.src)
			}
			m.done = true
			cur := m.src
			for {
				found := false
				for i := range moves {
					if !moves[i].done && moves[i].dst == cur {
						g.emitSingleCopy(moves[i].src, moves[i].dst, moves[i].ty)
						cur = moves[i].src
						moves[i].done = true
						found = true
						break
					}
				}
				if !found {
					break
				}
			}
			if isSpill(m.dst) {
				g.emit("    EX (SP), HL")
				g.storeSpill16(m.dst, "HL")
				g.emit("    POP HL")
			} else {
				g.emitf("    POP %s", m.dst)
			}
		}
	}
	// After all register-to-register moves are resolved, emit constant assignments.
	// Done last so they cannot clobber live source registers.
	for _, c := range immCopies {
		if c.srcName != "" && isSpill(c.dstName) {
			// Every register copy is done; HL may hold one of them.
			g.emit("    PUSH HL")
			g.emitf("    LD HL, %s", sanitizeIdent(c.srcName))
			g.emitNativeSpillf(c.dstName, 0, 2, true, "    LD (%s), HL", c.dstName)
			g.emit("    POP HL")
		} else if c.srcName != "" {
			g.emitf("    LD %s, %s", c.dstName, sanitizeIdent(c.srcName))
		} else if c.dstName == "F" {
			// F register: use AND A (clear=0) or SCF (set=1).
			if c.immVal == 0 {
				g.emit("    AND A") // clears C, sets Z
			} else {
				g.emit("    SCF") // sets C
			}
		} else if isSpill(c.dstName) {
			g.emit("    EX AF, AF'")
			for i := 0; i < g.spillBytes(c.ty); i++ {
				g.emitf("    LD A, %d", (c.immVal>>(8*i))&0xFF)
				addr := c.dstName
				if i > 0 {
					addr += fmt.Sprintf("+%d", i)
				}
				g.emitNativeSpillf(c.dstName, i, 1, true, "    LD (%s), A", addr)
			}
			g.emit("    EX AF, AF'")
		} else if z80ValueWidth(c.ty) <= 8 {
			g.emitf("    LD %s, %d", c.dstName, c.immVal&0xFF)
		} else if z80ValueWidth(c.ty) >= 24 {
			g.emitf("    LD %s, %d", c.dstName, c.immVal&0xFFFF)
			g.emit("    EXX")
			hiMask := int64(0xFFFF)
			if z80ValueWidth(c.ty) == 24 {
				hiMask = 0xFF
			}
			g.emitf("    LD %s, %d", c.dstName, (c.immVal>>16)&hiMask)
			g.emit("    EXX")
		} else {
			g.emitf("    LD %s, %d", c.dstName, g.wordImm(c.ty, c.immVal))
		}
	}
}

// emitSingleCopy emits a non-destructive register copy (src → dst).
// For 16-bit, this emits two LD instructions (not EX DE,HL which is a swap).
func (g *z80cg) emitSingleCopy(src, dst string, ty Ty) {
	if src == dst {
		return
	}
	if isZ80WideInt(ty) {
		g.emitMov32(dst, src)
		if z80ValueWidth(ty) == 24 && isPairReg(dst) {
			g.emit("    EXX")
			g.emitLD8(highByte(dst), "0")
			g.emit("    EXX")
		}
		return
	}
	// F register: cannot be accessed directly. Materialise flag→register or
	// register→flag via the same logic as emitMov.
	if src == "F" {
		// No liveness context here: keep A. emitParallelCopy emits the
		// proven-dead case itself before reaching this.
		if g.emitKnownFlagCopy(dst, z80ValueWidth(ty), false) {
			return
		}
		// Nothing is pending: F holds no known predicate.
		g.flagReadError()
		return
	}
	if dst == "F" {
		// Register → flag: set Z/NZ from value via AND A.
		if src != "A" {
			g.emitf("    LD A, %s", src)
		}
		g.emit("    AND A")
		g.invalidate("A")
		return
	}
	if z80ValueWidth(ty) <= 8 {
		switch {
		case isSpill(src) && dst == "A":
			g.emitNativeSpillf(src, 0, 1, false, "    LD A, (%s)", src)
		case isSpill(src):
			g.emitLD8(dst, src)
		case isSpill(dst) && src == "A":
			g.emitNativeSpillf(dst, 0, 1, true, "    LD (%s), A", dst)
		case isSpill(dst):
			g.emitLD8(dst, src)
		case (isIXYReg(src) && (dst == "H" || dst == "L")) ||
			(isIXYReg(dst) && (src == "H" || src == "L")):
			// DD/FD prefix conflict: LD H,IXH encodes as LD IXH,IXH (NOP).
			// Route through shadow A to preserve main A.
			g.emitMovViaAltA(dst, src)
		case isPairReg(src) && !isPairReg(dst):
			// Width mismatch: 16-bit source → 8-bit dest. Truncate (take low byte).
			lo := lowByte(src)
			if (isIXYReg(lo) && (dst == "H" || dst == "L")) ||
				((lo == "H" || lo == "L") && isIXYReg(dst)) {
				g.emitMovViaAltA(dst, lo)
			} else {
				g.emitLD8(dst, lo)
			}
		case !isPairReg(src) && isPairReg(dst):
			// Width mismatch: 8-bit source → 16-bit dest. Zero-extend.
			lo := lowByte(dst)
			if (isIXYReg(src) && (lo == "H" || lo == "L")) ||
				((src == "H" || src == "L") && isIXYReg(lo)) {
				g.emitMovViaAltA(lo, src)
			} else {
				g.emitLD8(lo, src)
			}
			g.emitf("    LD %s, 0", highByte(dst))
		default:
			g.emitLD8(dst, src)
		}
	} else if isSpill(src) && isSpill(dst) {
		// Spill-to-spill: HL is scratch. A TSMC destination additionally
		// uses A while patching immediate bytes; preserve both live sources.
		tsmcDestination := g.tsmcPairByAddr(dst) != nil
		if tsmcDestination {
			g.emit("    PUSH AF")
		}
		g.emit("    PUSH HL")
		g.loadSpill16("HL", src)
		g.storeSpill16(dst, "HL")
		g.emit("    POP HL")
		if tsmcDestination {
			g.emit("    POP AF")
			g.invalidate("A")
		}
	} else if isSpill(src) {
		// LocMem spill → register: use loadSpill16 (handles TSMC).
		if isPairReg(dst) {
			g.loadSpill16(dst, src)
		} else {
			// Spill → 8-bit: load low byte only
			g.loadSpill8(dst, src)
		}
	} else if isSpill(dst) {
		// Register → LocMem spill: use storeSpill16 (handles TSMC).
		if isPairReg(src) {
			g.storeSpill16(dst, src)
		} else {
			// A byte widened into a word home (a u8 value passed to an
			// i16/u16 block parameter): the value is the zero extension,
			// so the high byte is 0. A byte home keeps only the byte.
			// Both stores go through the shadow A, preserving A and F.
			g.emitLD8(dst, src)
			if g.spillSlotWidth(dst) != 1 {
				g.emitLD8(highByte(dst), "0")
			}
		}
	} else if isPairReg(src) && !isPairReg(dst) {
		// Width mismatch in 16-bit context: pair→8bit truncation.
		lo := lowByte(src)
		if (isIXYReg(lo) && (dst == "H" || dst == "L")) ||
			((lo == "H" || lo == "L") && isIXYReg(dst)) {
			g.emitMovViaAltA(dst, lo)
		} else {
			g.emitLD8(dst, lo)
		}
	} else if !isPairReg(src) && isPairReg(dst) {
		// Width mismatch in 16-bit context: 8bit→pair zero-extension.
		lo := lowByte(dst)
		if (isIXYReg(src) && (lo == "H" || lo == "L")) ||
			((src == "H" || src == "L") && isIXYReg(lo)) {
			g.emitMovViaAltA(lo, src)
		} else {
			g.emitLD8(lo, src)
		}
		g.emitf("    LD %s, 0", highByte(dst))
	} else {
		// 16-bit non-destructive copy: two 8-bit LDs.
		hi := highByte(dst)
		lo := lowByte(dst)
		hiS := highByte(src)
		loS := lowByte(src)
		// DD/FD prefix conflict: LD H,IXH / LD L,IXL encode as NOPs.
		// IX↔HL copies must use PUSH/POP or route through A.
		// ADL: every pair copy moves 24 bits (ADR 0054 §3).
		if g.pairs24() && isWholePair(src) && isWholePair(dst) || (isIXY(src) && dst == "HL") || (isIXY(dst) && src == "HL") {
			g.emitf("    PUSH %s", src)
			g.emitf("    POP %s", dst)
		} else if (isIXYReg(hiS) && (hi == "H" || hi == "L")) ||
			(isIXYReg(loS) && (lo == "H" || lo == "L")) ||
			((hiS == "H" || hiS == "L") && isIXYReg(hi)) ||
			((loS == "H" || loS == "L") && isIXYReg(lo)) {
			// Route through shadow A to avoid clobbering main A.
			g.emit("    EX AF, AF'")
			g.emitf("    LD A, %s", hiS)
			g.emitLD8(hi, "A")
			g.emitf("    LD A, %s", loS)
			g.emitLD8(lo, "A")
			g.emit("    EX AF, AF'")
		} else {
			g.emitLD8(hi, hiS)
			g.emitLD8(lo, loS)
		}
	}
}
