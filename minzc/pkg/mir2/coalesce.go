package mir2

import "os"

// coalesceAllocResult performs post-allocation copy coalescing to eliminate
// parallel copies at block boundaries and within-block OpMove instructions.
//
// Strategy
// ────────
//
//  1. Collect affinity edges — pairs (dst, src) where assigning dst the same
//     physical location as src would eliminate a copy:
//     a. OpMove instructions:        dst affine with src
//     b. Block boundary args:        block_param affine with its arg
//     (one edge per predecessor per param position)
//
//  2. Build a fresh interference graph from liveness data.
//     (The PBQP solver may have removed nodes during R1 reduction, so we
//     cannot reuse the graph from PBQPAllocate.)
//
//  3. Iteratively: for each affinity edge (dst, src) where Locs differ,
//     recolor dst to src's location if no IG neighbour of dst currently
//     occupies src's location.  Repeat until fixpoint.
//
// Correctness
// ───────────
//   - Block params and their args have disjoint live ranges by SSA
//     construction, so they never appear as IG neighbours — coalescing
//     is always safe unless a *third* reg already occupies the target loc.
//   - OpMove coalescing is gated on the IG: if src and dst interfere,
//     src is a neighbour of dst ⟹ the check fails ⟹ no coalescing.
func coalesceAllocResult(f *Func, result *AllocResult, lr *LivenessResult, tables ...CostTable) {
	coalesceAllocResultWith(f, result, lr, nil, tables...)
}

// recolorOracle, when set, admits a recoloring of r from one location to
// another only when the modelled node cost does not rise by more than the
// copy it removes (gain): the solver with copy-affinity edges already priced
// those copies, so the coalescer may only take what the model agrees with.
type recolorOracle func(r Reg, from, to PhysLoc, gain int) bool

func coalesceAllocResultWith(f *Func, result *AllocResult, lr *LivenessResult, oracle recolorOracle, tables ...CostTable) {
	if len(result.Locs) == 0 {
		return
	}
	if z, ok := tableOrDefault(tables).(Z80CostTable); ok && z.CopyAffinity && coalesceAllOff {
		return
	}
	// Byte-lane homes for pack_bytes, after every coalescing step below.
	defer recolorPackLanes(f, result, lr, tableOrDefault(tables))

	// Fresh interference graph (independent of PBQP's internal modifications).
	ig := BuildInterferenceGraph(f, lr)

	// Block label → block for fast lookup.
	blockByLabel := make(map[string]*Block, len(f.Blocks))
	for _, b := range f.Blocks {
		blockByLabel[b.Label] = b
	}

	// ── Collect affinity edges ─────────────────────────────────────────────

	type affEdge struct{ dst, src Reg }
	var edges []affEdge

	addEdgesAt := func(target string, args []Reg, paramOffset int) {
		tb := blockByLabel[target]
		if tb == nil || len(args) == 0 {
			return
		}
		for i, arg := range args {
			paramIdx := i + paramOffset
			if paramIdx >= len(tb.Params) {
				break
			}
			edges = append(edges, affEdge{dst: tb.Params[paramIdx].Dst, src: arg})
		}
	}
	// Prefer the destructive operand's home for word unit steps before
	// considering phi edges. Recoloring the result (rather than its live-in
	// operand) lets the existing backedge affinity then keep the phi in place.
	// Interference and class legality are checked by the same guards below.
	constants := map[Reg]int64{}
	for _, b := range f.Blocks {
		for _, x := range b.Insts {
			if x.Op == OpConst && !x.ClsHard {
				constants[x.Dst] = x.Imm
			}
		}
	}
	// Only loop counters under accumulator pressure are kept out of A here; an
	// accumulator such as a running CRC still follows its A-form affinities.
	accPressure := map[Reg]int{}
	if z80ct, z80 := tableOrDefault(tables).(Z80CostTable); z80 && z80ct.AccumulatorPressure {
		counters := loopCounters(f)
		for r, p := range accumulatorPressure(f, lr) {
			if counters[r] {
				accPressure[r] = p
			}
		}
	}
	uses := countRegUses(f)
	for _, b := range f.Blocks {
		for _, x := range b.Insts {
			// A byte step by 1..3 is INC/DEC in place on any register too.
			if x.Ty != nil && x.Ty.Width() == 8 && !x.ClsHard && (x.Op == OpAdd || x.Op == OpSub) {
				if cv, ok := constants[x.Src[1]]; ok && cv >= 1 && cv <= 3 && wordMaskFlagsUnobserved(f, x.Dst) &&
					accPressure[x.Src[0]] >= loopAccumulatorPressure {
					edges = append(edges, affEdge{dst: x.Dst, src: x.Src[0]})
				}
				continue
			}
			if x.Ty == nil || x.Ty.Width() != 16 || x.ClsHard {
				continue
			}
			if cv, ok := constants[x.Src[1]]; ok && (x.Op == OpAdd || x.Op == OpSub) && smallWordStep(cv) && wordMaskFlagsUnobserved(f, x.Dst) {
				edges = append(edges, affEdge{dst: x.Dst, src: x.Src[0]})
				// INC/DEC destroys its input in place, so the result wants the
				// operand's home. When that pair is held across the step's
				// whole live range the recolour above is blocked and the step
				// pays a copy; an operand consumed only here has nothing else
				// to lose, so try the reverse direction as well.
				if uses[x.Src[0]] == 1 {
					edges = append(edges, affEdge{dst: x.Src[0], src: x.Dst})
				}
			}
		}
	}
	for _, b := range f.Blocks {
		// Within-block: OpMove affinities.
		for _, inst := range b.Insts {
			if inst.Op == OpMove && inst.Src[0] != NoReg && inst.Dst != NoReg {
				edges = append(edges, affEdge{dst: inst.Dst, src: inst.Src[0]})
			}
		}
		// Inter-block: block param/arg affinities per outgoing edge.
		b.Term.ForEachEdge(func(target string, args []Reg, paramOffset int) {
			addEdgesAt(target, args, paramOffset)
		})
	}

	if len(edges) == 0 {
		return
	}

	// Build a register-class index so we can guard recoloring below.
	// We must not recolor a register to a physical location that is
	// incompatible with its class (e.g. ClassRegC must stay in C).
	regClass := make(map[Reg]RegClass, len(result.Locs))
	hard := make(map[Reg]bool)
	for _, cp := range f.Contract.Params {
		regClass[cp.Reg] = cp.Class
		hard[cp.Reg] = cp.ClassHard || f.Attrs.HasAsm
	}
	for _, b := range f.Blocks {
		for _, bp := range b.Params {
			if bp.Dst != NoReg {
				regClass[bp.Dst] = bp.Class
			}
		}
		for _, inst := range b.Insts {
			if inst.Dst != NoReg {
				regClass[inst.Dst] = inst.Cls
				hard[inst.Dst] = hard[inst.Dst] || inst.ClsHard
			}
		}
	}

	// Preserve the allocating backend's widths and class costs during
	// recoloring. Direct callers retain the historical Z80 default.
	var ct CostTable = Z80CostTable{}
	if len(tables) > 0 {
		ct = tables[0]
	}
	info := collectRegInfo(f)
	// Asm.Clobbers is a Z80 register-class set; only a table that understands
	// those classes can exclude homes by it.
	_, z80Table := ct.(Z80CostTable)
	asmAvoid := asmClobberAvoid(f, lr)
	nonFlag := nonFlagDefs(f)
	canRecolor := func(r Reg, loc PhysLoc) bool {
		// Only a flag producer may live in F (see nonFlagDefs).
		if loc.Kind == LocFlag && nonFlag[r] {
			return false
		}
		// A byte value that a loop keeps live across A-working instructions
		// was priced out of A by PBQP; an affinity must not pull it back.
		if loc.Kind == LocReg && loc.Name == "A" && result.Locs[r] != loc &&
			accPressure[r] >= loopAccumulatorPressure {
			return false
		}
		// Preserve explicit instruction/ABI constraints, including a hard
		// register assignment whose affinity partner has spilled.
		if hard[r] && result.Locs[r] != loc {
			return false
		}
		if ri, ok := info[r]; ok && !locCompatibleFor(ct, ri.Ty, loc) {
			return false
		}
		// A value live across an inline-asm block must not be recoloured into
		// a register the template writes — PBQP already excluded those.
		if z80Table && locHomesClobbers(ct, asmAvoid[r], loc) {
			return false
		}
		cls, ok := regClass[r]
		return !ok || ct.Cost(cls, loc) < InfCost
	}

	// ── Single-pass coalescing ─────────────────────────────────────────────
	//
	// We do ONE scan over the affinity edges (not a fixpoint loop).
	//
	// Why not iterate to fixpoint?
	// Loop back-edges introduce affinity cycles, e.g.
	//   loop_head(a,b) → loop_body(a',b') → loop_head(b',a'+b')
	// creates a cycle  a↔a'↔b'↔a  in the affinity graph.  Since none of
	// these pairs interfere (disjoint live ranges), a fixpoint loop would
	// rotate their physical locations forever (A→DE,DE→HL,HL→A … repeat).
	//
	// One pass is sufficient for the common cases:
	//   • Direct block boundary: arg and param adjacent → coalesced in pass 1.
	//   • Direct OpMove: src and dst adjacent → coalesced in pass 1.
	// Transitive chains (A→B→C) may require ordering-dependent passes, but
	// such multi-hop coalescing is a bonus; correctness does not require it.
	//
	// Regs that have already been recolored in this pass are not moved again:
	// once a reg has been given its affinity partner's location we lock it so
	// that a later edge in the same scan cannot undo or rotate it.
	recolored := make(map[Reg]bool, len(result.Locs))

	// ── ISA output-constraint recoloring ──────────────────────────────────────
	// Instructions that always write to A on Z80 (ADD, SUB, AND, OR, XOR, NEG
	// with 8-bit operands) should live in A.  Recolor their Dst to A if safe,
	// so that subsequent block-arg affinity edges can chain from A to the
	// block params that receive the value.
	locA := PhysLoc{Kind: LocReg, Name: "A"}
	// With copy-affinity edges the solver has already priced the A forms
	// against the copies (pbqp_copy_edges.go); forcing results into A here
	// would split a chain it kept in one register.
	skipISA := false
	if z, ok := ct.(Z80CostTable); ok && z.CopyAffinity && coalesceISAOff {
		skipISA = true
	}
	for _, b := range f.Blocks {
		if skipISA {
			break
		}
		for _, inst := range b.Insts {
			if inst.Dst == NoReg || recolored[inst.Dst] {
				continue
			}
			if result.Locs[inst.Dst].Kind == LocRemat {
				continue // rematerialised: no home to recolour
			}
			if !isaAlwaysWritesA(inst) || !canRecolor(inst.Dst, locA) {
				continue
			}
			// A byte step by 1..3 is INC/DEC on any register. When its operand
			// is a loop value priced out of A, do not force the step into A.
			if cv, ok := constants[inst.Src[1]]; ok && (inst.Op == OpAdd || inst.Op == OpSub) &&
				inst.Ty != nil && inst.Ty.Width() == 8 && cv >= 1 && cv <= 3 &&
				accPressure[inst.Src[0]] >= loopAccumulatorPressure {
				continue
			}
			if result.Locs[inst.Dst] == locA {
				continue // already optimal
			}
			safe := true
			ig.Neighbors(inst.Dst).Each(func(n Reg) {
				if physicallyConflicts(result.Locs[n], locA) {
					safe = false
				}
			})
			if safe {
				result.Locs[inst.Dst] = locA
				recolored[inst.Dst] = true
			}
		}
	}

	for _, e := range edges {
		if recolored[e.dst] {
			continue // already committed this reg's location
		}
		if oracle != nil {
			if from, ok := result.Locs[e.dst]; ok {
				if to, ok := result.Locs[e.src]; ok && from != to && !oracle(e.dst, from, to, 0) {
					continue
				}
			}
		}
		srcLoc, srcOk := result.Locs[e.src]
		_, dstOk := result.Locs[e.dst]
		if !srcOk || !dstOk || result.Locs[e.dst] == srcLoc {
			continue // already coalesced or one reg is unallocated (spill)
		}
		if srcLoc.Kind == LocRemat || result.Locs[e.dst].Kind == LocRemat {
			continue // rematerialised constants have no home to share
		}
		// A finite soft cost does not override an explicit register constraint.
		if !canRecolor(e.dst, srcLoc) {
			continue
		}
		// Recolor dst → srcLoc if no IG neighbour of dst uses srcLoc or any
		// of its physical aliases (e.g. C and BC alias — coalescing to C is
		// unsafe if a neighbour is in BC, and vice versa).
		safe := true
		ig.Neighbors(e.dst).Each(func(n Reg) {
			if physicallyConflicts(result.Locs[n], srcLoc) {
				safe = false
			}
		})
		if safe {
			result.Locs[e.dst] = srcLoc
			recolored[e.dst] = true
		}
	}
	// A loop-carried one-bit byte shift can update its input in place. The
	// ordinary edge affinity only tries to recolor the loop parameter toward
	// its new value; that can fail because an earlier predicate temporary
	// occupies A. Try the reverse direction for this destructive instruction.
	// Restrict homes to ordinary byte registers: indexed halves need staging.
	definitions := map[Reg]*Inst{}
	blockParams := map[Reg]bool{}
	definitionCount := map[Reg]int{}
	countUses := map[Reg]int{}
	for _, p := range f.Contract.Params {
		definitionCount[p.Reg]++
		hard[p.Reg] = hard[p.Reg] || p.ClassHard
	}
	for _, b := range f.Blocks {
		for _, p := range b.Params {
			definitionCount[p.Dst]++
			blockParams[p.Dst] = true
		}
		localConstants := map[Reg]*Inst{}
		for _, i := range b.Insts {
			definitionCount[i.Dst]++
			for _, r := range i.ExtraRets {
				definitionCount[r]++
			}
			if (i.Op == OpShl || i.Op == OpShr || i.Op == OpSar) && i.Ty != nil && i.Ty.Width() <= 16 && i.Src[0] != i.Src[1] {
				if c := localConstants[i.Src[1]]; c != nil && c.Imm >= 0 && c.Imm <= 16 {
					countUses[c.Dst]++
				}
			}
			if i.Op == OpConst {
				localConstants[i.Dst] = i
			}
			if i.Op == OpAsm {
				return
			}
			if i.ClsHard {
				hard[i.Dst] = true
			}
			definitions[i.Dst] = i
		}
	}
	// Immediate shift counts have no machine register lifetime. Discount
	// only unique, unconstrained definitions whose every use is a same-block
	// count and whose load the code generator already proves dead. A count
	// used by an edge, call, arithmetic value, or variable phi stays interfering.
	dead := computeDeadConsts(f, result)
	immediateOnly := map[Reg]bool{}
	for r, n := range countUses {
		immediateOnly[r] = n == uses[r] && definitionCount[r] == 1 && !hard[r] && !blockParams[r] && dead[r] && result.Locs[r].Kind != LocFlag
	}
	for _, b := range f.Blocks {
		b.Term.ForEachEdge(func(target string, args []Reg, offset int) {
			tb := blockByLabel[target]
			if tb == nil {
				return
			}
			for k, r := range args {
				if k+offset >= len(tb.Params) {
					continue
				}
				i := definitions[r]
				if i == nil || (i.Op != OpShl && i.Op != OpShr) || i.Ty != TyU8 || hard[r] || recolored[r] || i.Src[0] != tb.Params[k+offset].Dst {
					continue
				}
				count := definitions[i.Src[1]]
				if count == nil || count.Op != OpConst || count.Imm != 1 || blockParams[count.Dst] {
					continue
				}
				home, old := result.Locs[i.Src[0]], result.Locs[r]
				if home.Kind != LocReg || old.Kind != LocReg || home == old || !canRecolor(r, home) {
					continue
				}
				switch home.Name {
				case "A", "B", "C", "D", "E", "H", "L":
				default:
					continue
				}
				safe := true
				ig.Neighbors(r).Each(func(n Reg) {
					if !immediateOnly[n] && physicallyConflicts(result.Locs[n], home) {
						safe = false
					}
				})
				if safe {
					recolored[r] = true
					result.Locs[r] = home
				}
			}
		})
	}

}

// isaAlwaysWritesA reports whether inst always writes its result to the A
// register on Z80 (8-bit ALU ops: ADD, SUB, AND, OR, XOR, NEG).
// 16-bit variants (ADD HL,rr etc.) write to HL, not A.
func isaAlwaysWritesA(inst *Inst) bool {
	if inst.Ty.Width() > 8 {
		return false
	}
	switch inst.Op {
	case OpAdd, OpSub, OpAnd, OpOr, OpXor, OpNeg:
		return true
	}
	return false
}

// tableOrDefault is the allocating backend's cost table, Z80 by default.
func tableOrDefault(tables []CostTable) CostTable {
	if len(tables) > 0 {
		return tables[0]
	}
	return Z80CostTable{}
}

// Experiment switches for the coalescer under copy affinity (W39).
var (
	coalesceISAOff    = os.Getenv("MZ_W39_COALISA") != "0"
	coalesceAllOff    = os.Getenv("MZ_W39_COALOFF") == "1"
	coalesceCostAware = os.Getenv("MZ_W39_COALCOST") != "0"
)
