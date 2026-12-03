package mir2

// PBQP (Partitioned Boolean Quadratic Program) register allocator.
//
// Replaces the greedy graph-colouring allocator for functions where
// weighted cost vectors produce a better assignment than simple class cost.
//
// Model
// ─────
//
//   Variables : each virtual register r has a set of candidate physical
//               locations (locs where locCompatible(r.Ty, loc) && ct.Cost(r.Cls,loc) < InfCost).
//
//   Node cost : nodeCost[r][i] = useCount[r] × ct.Cost(r.Cls, locs[i])
//               Weighted by use count: a reg used 5× pays 5× the slot cost.
//
//   Edge cost : for interfering pairs (r1,r2), assigning both to the same
//               physical location has cost ∞ (ColourConflict). Otherwise 0.
//
//   Objective : minimise  Σ_r nodeCost[r][colour[r]]
//                       + Σ_(r1,r2)∈E edgeCost[r1][r2][colour[r1]][colour[r2]]
//
// Reduction rules (applied iteratively until none apply)
// ───────────────────────────────────────────────────────
//
//   R0  Degree-0 node: assign cheapest candidate location immediately.
//
//   R1  Degree-1 node: for the (node, neighbour) pair, compute all
//       |cands(node)| × |cands(neighbour)| joint costs and pick the
//       globally-optimal pair (considering the neighbour's current
//       reduced cost vector, updated by folding in the edge).
//       The node is removed; the neighbour's cost vector is updated.
//
//   RN  Degree ≥ 2: use priority heuristic — choose the node whose
//       minimum candidate cost is highest (most constrained), assign it
//       greedily (min cost compatible with already-assigned neighbours),
//       and continue.  This is the same as the old greedy allocator but
//       operates on the weighted cost vectors, so it still improves over
//       the old purely-static ordering.
//
// The R0/R1 passes run to fixpoint before RN takes over.  For typical
// Z80 functions (≤15 live regs), the interference graph is a tree or
// near-tree, so R0/R1 alone solve ≥90% of nodes optimally.

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
)

// regState holds the per-virtual-register data used by the PBQP solver:
// the register's class/type info and a mutable cost vector indexed by allLocs.
type regState struct {
	info  RegInfo
	costs []int // cost per locs index; InfCost = excluded
}

// ── Cost vector ───────────────────────────────────────────────────────────────

// nodeCosts returns a map[Reg][]int: for each virtual reg, a slice of costs
// indexed by position in locs.  Cost = useCount[r] × ct.Cost(r.Cls, locs[i]).
// Locations that are incompatible or have InfCost get cost InfCost.
func nodeCosts(f *Func, info map[Reg]RegInfo, ct CostTable, locs []PhysLoc) map[Reg][]int {
	// Collect regs that are used in ALU ops (ADD/SUB/AND/OR/INC/DEC/MUL/SHL/SHR).
	// These CANNOT live in LocFlag (INC F is not valid Z80).
	aluUsed := make(map[Reg]bool)
	crossBlock := liveAcrossBlocks(f, ComputeLiveness(f))
	for _, b := range f.Blocks {
		for _, inst := range b.Insts {
			switch inst.Op {
			case OpAdd, OpSub, OpMul, OpDiv, OpSDiv, OpSMod, OpMod,
				OpShl, OpShr, OpSar, OpExt, OpSext, OpTrunc:
				if inst.Dst != NoReg {
					aluUsed[inst.Dst] = true
				}
				for _, s := range inst.Src {
					if s != NoReg {
						aluUsed[s] = true
					}
				}
			}
		}
		// Block params used as loop counters
		for _, p := range b.Params {
			aluUsed[p.Dst] = true
		}
	}

	// Count how many times each reg is used (defs + uses in instructions + terms).
	// With frequency weights (pbqp_frequency.go) each occurrence counts the
	// weight of its block instead of 1.
	useCount := make(map[Reg]int)
	weights := loopWeightsFor(f, ct)

	for _, p := range f.Contract.Params {
		useCount[p.Reg]++ // param = one definition
	}
	for _, b := range f.Blocks {
		w := 1
		if weights != nil {
			w = weights[b.Label]
		}
		for _, p := range b.Params {
			useCount[p.Dst] += w // block param = one def
		}
		for _, inst := range b.Insts {
			if inst.Dst != NoReg {
				useCount[inst.Dst] += w // definition
			}
			for _, s := range inst.Src {
				if s != NoReg {
					useCount[s] += w // use
				}
			}
			for _, a := range inst.Args {
				if a != NoReg {
					useCount[a] += w // call arg use
				}
			}
			if inst.Asm != nil {
				for _, r := range inst.Asm.Ins {
					if r != NoReg {
						useCount[r] += w // inline-asm input use
					}
				}
			}
		}
		if b.Term != nil {
			for _, r := range b.Term.termUses() {
				if r != NoReg {
					useCount[r] += w
				}
			}
		}
	}

	// Identify hard-pinned params: function contract params in HasAsm functions
	// must be in their EXACT class register (e.g., @z80_b → B only).
	hardPinned := make(map[Reg]bool)
	if f.Attrs.HasAsm {
		for _, cp := range f.Contract.Params {
			// ALL params in HasAsm functions are hard-pinned — the inline
			// asm reads directly from specific registers (@z80_a → A, etc.)
			hardPinned[cp.Reg] = true
		}
	}

	costs := make(map[Reg][]int, len(info))
	for r, ri := range info {
		uc := useCount[r]
		if uc == 0 {
			uc = 1
		}
		cv := make([]int, len(locs))
		for i, loc := range locs {
			if !locCompatibleFor(ct, ri.Ty, loc) {
				cv[i] = InfCost
				continue
			}
			if loc.Kind == LocFlag && (aluUsed[r] || crossBlock[r]) {
				cv[i] = InfCost
				continue
			}
			c := ct.Cost(ri.Cls, loc)
			if c >= InfCost {
				cv[i] = InfCost
				continue
			}
			// Hard-pinned params: zero cost for matching reg, InfCost for others.
			// This ensures @z80_b params ALWAYS get B, not just "prefer" B.
			if hardPinned[r] && c > 0 {
				cv[i] = InfCost
				continue
			}
			if loc.Kind == LocMem && weights != nil {
				c = c * memCostScale / 4
			}
			cv[i] = min(uc*c, InfCost-1)
		}
		costs[r] = cv
	}
	return costs
}

// ── PBQP solver ───────────────────────────────────────────────────────────────

// PBQPAllocate runs the PBQP allocator on function f.
// It is a drop-in replacement for Allocate.
//
// Constants that no use ever reads out of a home are first identified with a
// trial allocation and then re-solved with no physical location (LocRemat); see
// constremat.go and rematDecision for how that re-solve is admitted.  The
// candidate set only shrinks between iterations, so the reduction order — and
// therefore the result — stays deterministic.
func PBQPAllocate(f *Func, lr *LivenessResult, ct CostTable) *AllocResult {
	if f.Attrs.IsExtern {
		if AllocTarget(ct) != nil {
			if locs, e := Z80ExternParamLocations(f); e == nil {
				ar := &AllocResult{Locs: locs}
				for _, p := range f.Contract.Params {
					if locs[p.Reg].Kind == LocMem {
						ar.Spilled = append(ar.Spilled, p.Reg)
					}
				}
				return ar
			}
		}
	}
	remat, first := rematDecision(f, lr, ct)
	for {
		var ar *AllocResult
		if first != nil {
			ar, first = first, nil
		} else {
			ar = pbqpSolve(f, lr, ct, remat)
		}
		if len(remat) == 0 {
			return ar
		}
		// Re-check under the allocation the constants are actually emitted
		// with: freeing their pairs can move another operand to a location a
		// folding pattern does not cover, and then the home would be read.
		stillDead := computeDeadConsts(f, ar)
		stable := true
		for _, r := range slices.Sorted(maps.Keys(remat)) {
			if !stillDead[r] {
				delete(remat, r)
				stable = false
			}
		}
		if stable {
			return ar
		}
	}
}

// rematDecision runs the trial allocation and decides which constants, if any,
// hold no home.  The first return value is the rematerialisation set; the
// second is an allocation the caller should use for its first solve instead of
// re-solving, or nil when the caller should solve normally.
//
// When the spill or the live-across-a-call clause admits the constants, the
// trial allocation is simply discarded as before — those premises already
// imply the reserved home is costing something.  When only the index-half
// clause does, the re-solve is a *candidate* that has to earn its place: it is
// returned as `first` only if every vreg the clause was justified with reached
// the primary register file and the modelled cost went down.  Freeing a pair
// re-ties the whole allocation, and the model's belief that a primary register
// beats an index register for a dereferenced walking pointer is wrong (the
// emitter still reaches the pointer through IX), so the premise alone is not
// evidence of a win.
func rematDecision(f *Func, lr *LivenessResult, ct CostTable) (map[Reg]bool, *AllocResult) {
	if !constRematSupported(ct) || !funcHasConstDefs(f) {
		return nil, nil
	}
	trial := pbqpSolve(f, lr, ct, nil)
	locs := ct.Locs()
	costs := nodeCosts(f, collectRegInfo(f), ct, locs)
	remat, blockers := constRematCandidates(f, trial, lr, ct, costs, locs)
	if len(remat) == 0 || len(blockers) == 0 {
		return remat, nil
	}
	candidate := pbqpSolve(f, lr, ct, remat)
	// The LocReg check is the whole guard: the re-solve is kept only when every
	// vreg that justified it actually reached the primary register file.  A
	// modelled-cost comparison was tried and rejected — it never fired in 502
	// candidate re-solves across the benchmark corpus and examples/ (157
	// rejected here, 51 accepted, 0 by cost), so it guarded nothing.
	for v := range blockers {
		if candidate.Locs[v].Kind != LocReg {
			return nil, trial
		}
	}
	return remat, candidate
}

// affEdges returns the affinity edges (none without affinity).
func affEdges(aff copyAffinity) map[Reg]map[Reg]int {
	if aff == nil {
		return nil
	}
	return aff.e
}

// pbqpSolve is PBQPAllocate's solver core.  remat names vregs that hold no
// physical location: they are excluded from the interference graph so they
// constrain nothing, and get LocRemat in the result.
// pbqpProblem builds the solve's cost model: every value's cost vector over
// allLocs (class costs, nudges and pressure terms) and the copy-affinity
// edges. pbqpSolve minimises it; PBQPAssignmentCost prices one assignment
// with it (the allocator's charge for a home choice, ADR 0056 decision 3).
func pbqpProblem(f *Func, lr *LivenessResult, ct CostTable, remat map[Reg]bool) (info map[Reg]RegInfo, ig *InterferenceGraph, allLocs []PhysLoc, states map[Reg]*regState, raw map[Reg][]int, aff copyAffinity) {
	info = collectRegInfo(f)

	// Pre-PBQP: propagate class hints through phi-web edges and return values.
	// This ensures ALU op results (ClassAcc) flow to block params that feed
	// returns, so PBQP assigns them to A without spurious LD C,A copies.
	propagateClassHints(f, info)

	ig = BuildInterferenceGraph(f, lr)
	allLocs = ct.Locs()

	// Collect candidates for each virtual reg.  Rematerialised constants hold
	// no location, so they are not solved for and must not constrain their
	// neighbours either.
	states = make(map[Reg]*regState, len(info))
	for r, ri := range info {
		if remat[r] {
			ig.removeNode(r)
			continue
		}
		states[r] = &regState{info: ri}
	}

	// Build weighted cost vectors.
	raw = nodeCosts(f, info, ct, allLocs)
	for r, cv := range raw {
		if rs := states[r]; rs != nil {
			rs.costs = cv
		}
	}

	// Phase 6e: PBQP affinity nudges — applied before solver to bias allocation.
	applyLUTAffinityNudge(f, states, allLocs)         // LUT index → C/E (BC★/DE★ 14T path)
	applyMul16DEAffinityNudge(f, states, allLocs)     // mul16 rhs → DE (skip LD D/E setup, 8T)
	applyDJNZCounterAffinityNudge(f, states, allLocs) // DJNZ counter → B (skip LD B,r, 4T)

	if z, z80 := AllocKnobs(ct); z80 {
		prices, own := z.prices()
		if z.ShiftCarryPreference && !z.OptimizeForSize {
			applyShiftCarryAffinityNudge(f, states, allLocs) // carry shl → A (ADD A,A, 4T)
		}
		applyByteMemoryCosts(f, lr, states, allLocs)
		if z.AccumulatorPressure {
			applyAccumulatorPressureCosts(f, lr, states, allLocs, ct)
		}
		if z.Calls != nil {
			applyCallCrossingCosts(f, lr, states, allLocs, loopWeightsFor(f, ct), z.Calls, prices)
		}
		applyHLPressureCosts(f, lr, states, allLocs, loopWeightsFor(f, ct))
		if w := loopWeightsFor(f, ct); w != nil && indexShapeCosts {
			applyIndexShapeCosts(f, states, allLocs, w)
		}
		// Asm.Clobbers is a Z80 register-class set, so excluding homes by it is
		// only meaningful for a table that understands those classes.
		applyAsmClobberCosts(f, lr, states, allLocs, ct)
		applyADLWideMulClobberCosts(f, lr, states, allLocs, wideMulWeights(f, ct), prices.MulStage, own && z.TargetCosts&CostMulStage != 0)
		if own && z.TargetCosts&CostShiftHomes != 0 && z.Target != nil {
			applyWordShiftHomeCosts(f, states, allLocs, loopWeightsFor(f, ct), z.Target)
		}
	}

	if z, ok := AllocKnobs(ct); ok && z.Pins != nil {
		applySpillPins(states, allLocs, z.Pins)
	}
	if z, ok := AllocKnobs(ct); ok && z.CopyAffinity {
		aff = buildCopyAffinity(f, ig, states, loopWeightsFor(f, ct))
		if p, own := z.prices(); own {
			aff.pairCopy = p.PairCopy
			if t, parts := z.Target, z.TargetCosts&(CostHalfCopies|CostWordCopies); parts != 0 && t != nil {
				aff.price = func(from, to PhysLoc, width int) (int, bool) {
					if width <= 8 && parts&CostHalfCopies == 0 || width > 8 && parts&CostWordCopies == 0 {
						return 0, false
					}
					return t.copyPrice(from, to, width)
				}
			}
		}
	}
	return info, ig, allLocs, states, raw, aff
}

func pbqpSolve(f *Func, lr *LivenessResult, ct CostTable, remat map[Reg]bool) *AllocResult {
	info, ig, allLocs, states, raw, aff := pbqpProblem(f, lr, ct, remat)

	result := &AllocResult{Locs: make(map[Reg]PhysLoc)}
	debug := pbqpDebugFunc != "" && f.Name == pbqpDebugFunc
	if debug {
		initial := map[Reg]*regState{}
		for r, st := range states {
			initial[r] = &regState{info: st.info, costs: slices.Clone(st.costs)}
		}
		defer pbqpDebugDump(f, initial, allLocs, result)
		for r, ns := range affEdges(aff) {
			for n, w := range ns {
				if r < n {
					fmt.Fprintf(os.Stderr, "  aff r%d-r%d w=%d\n", r, n, w)
				}
			}
		}
	}

	// assigned[r] = index into allLocs, or -1 if not yet assigned.
	assigned := make(map[Reg]int, len(info))
	for r := range info {
		assigned[r] = -1
	}

	// Stack for R1 deferred assignments (processed in reverse after reduction).
	// allNeighbors stores the full neighbor set at the time of removal, so
	// back-assignment can check against ALL neighbors, not just the R1 one.
	type r1Entry struct {
		node         Reg
		neighbor     Reg
		allNeighbors []Reg // snapshot of ALL neighbors before removeNode
	}
	var r1Stack []r1Entry

	// ── R0/R1 reduction passes ────────────────────────────────────────────────

	changed := true
	for changed {
		changed = false
		// Visit virtual registers in definition order (ascending IDs), matching
		// the existing RN tie-break and the usual small-map insertion order.
		// R1 mutates its neighbour, so map order here changes the solution.
		for _, r := range slices.Sorted(maps.Keys(states)) {
			if assigned[r] >= 0 {
				continue
			}
			// A node pending R1 back-assignment has left the graph. Without
			// affinity edges the historical sweep R0-assigns it a provisional
			// home (overwritten at back-assignment); with them it is skipped.
			if aff != nil && assigned[r] == -2 {
				continue
			}
			deg := 0
			var theNeighbor Reg
			ig.Neighbors(r).Each(func(n Reg) {
				if assigned[n] < 0 {
					deg++
					theNeighbor = n
				}
			})
			for _, n := range aff.neighbors(r) {
				if assigned[n] == -1 && !ig.Neighbors(r).Has(n) {
					deg++
					theNeighbor = n
				}
			}

			switch deg {
			case 0: // R0: assign immediately to minimum-cost candidate.
				best := pbqpMinIdx(states[r].costs)
				if best < 0 {
					best = pbqpSpillIdx(allLocs)
				}
				assigned[r] = best
				result.Locs[r] = allLocs[best]
				aff.foldAssigned(states, allLocs, assigned, r, best)
				changed = true

			case 1: // R1: fold edge into neighbor, defer assignment.
				nb := theNeighbor
				// Update neighbor's cost vector to account for the joint cost
				// of the (r, nb) pair.  For each nb candidate j, find the
				// optimal r candidate i that doesn't conflict; add that cost.
				nbCV := states[nb].costs
				rCV := states[r].costs
				interferes := ig.Neighbors(r).Has(nb)
				for j := range nbCV {
					if nbCV[j] >= InfCost {
						continue
					}
					// Best r cost compatible with nb at j.
					best := InfCost
					for i, c := range rCV {
						if c >= InfCost {
							continue
						}
						// Conflict: r and nb overlap (same or aliased loc) → skip.
						if interferes && physicallyConflicts(allLocs[i], allLocs[j]) {
							continue
						}
						c = min(c+aff.cost(states, allLocs, r, nb, i, j), InfCost-1)
						if c < best {
							best = c
						}
					}
					if best < InfCost {
						nbCV[j] += best
					} else {
						nbCV[j] = InfCost
					}
				}
				// Snapshot ALL neighbors (assigned + unassigned) before removal,
				// so back-assignment checks against every interfering reg.
				var allNb []Reg
				ig.Neighbors(r).Each(func(n Reg) { allNb = append(allNb, n) })
				// Remove r from graph temporarily.
				r1Stack = append(r1Stack, r1Entry{node: r, neighbor: nb, allNeighbors: allNb})
				assigned[r] = -2 // sentinel: pending R1 back-assignment
				ig.removeNode(r)
				changed = true
			}
		}
	}

	// ── RN: greedy for remaining high-degree nodes ────────────────────────────

	remaining := make([]Reg, 0)
	for r := range states {
		if assigned[r] == -1 || assigned[r] < 0 && aff == nil {
			remaining = append(remaining, r)
		}
	}
	// Sort by descending cost-delta: (2nd_best - best).  The reg that pays the
	// highest penalty for missing its first-choice location is allocated first.
	// This is equivalent to "most to lose" — put it in the best slot first.
	// Ties broken by descending minimum cost, then by reg number.
	slices.SortFunc(remaining, func(a, b Reg) int {
		da := pbqpDelta(states[a].costs)
		db := pbqpDelta(states[b].costs)
		if da != db {
			return db - da // descending delta
		}
		ca := pbqpMinCost(states[a].costs)
		cb := pbqpMinCost(states[b].costs)
		if ca != cb {
			return cb - ca // descending min cost
		}
		return int(a) - int(b)
	})

	// With the W39 model (copy-affinity edges) the order is dynamic: each
	// step places the node that loses most if it misses its best location
	// among those its placed neighbours leave free (regret), so a value with
	// many equally cheap homes is not left for last when only expensive ones
	// remain.
	if aff != nil && regretOrder && len(remaining) > 1 {
		remaining = dynamicRegretOrder(remaining, states, assigned, ig, allLocs, aff)
	}

	nextMem := 0
	if debug {
		var sb strings.Builder
		dumpFunc(&sb, f)
		fmt.Fprint(os.Stderr, sb.String())
		fmt.Fprintf(os.Stderr, "  RN order %v\n", remaining)
	}
	for _, r := range remaining {
		rs := states[r]
		// Collect locs blocked by already-assigned neighbours (including aliases).
		blocked := make(map[int]bool)
		ig.Neighbors(r).Each(func(n Reg) {
			if idx := assigned[n]; idx >= 0 {
				blocked[idx] = true
				// Also block sub-register aliases (e.g. if neighbour is in DE,
				// block D and E; if neighbour is in D, block DE).
				for _, alias := range physicalAliases(allLocs[idx]) {
					for j, l := range allLocs {
						if l == alias {
							blocked[j] = true
							break
						}
					}
				}
			}
		})
		best := -1
		bestCost := InfCost + 1
		for i, c := range rs.costs {
			if blocked[i] || c >= InfCost {
				continue
			}
			if c < bestCost {
				bestCost = c
				best = i
			}
		}
		if best < 0 {
			// Spill.
			if debug {
				fmt.Fprintf(os.Stderr, "  RN spill r%d\n", r)
			}
			loc := PhysLoc{Kind: LocMem, Name: "mem", Offset: 0xF000 + nextMem}
			nextMem += (rs.info.Ty.Width() + 7) / 8
			result.Locs[r] = loc
			result.Spilled = append(result.Spilled, r)
			assigned[r] = pbqpSpillIdx(allLocs) // fake index for conflict avoidance
		} else {
			assigned[r] = best
			loc := allLocs[best]
			// LocMem from the cost table has Offset=0 (a template entry).
			// Assign a fresh spill address so each register gets its own slot.
			if loc.Kind == LocMem && loc.Offset == 0 {
				loc.Offset = 0xF000 + nextMem
				nextMem += (rs.info.Ty.Width() + 7) / 8
				result.Spilled = append(result.Spilled, r)
			}
			result.Locs[r] = loc
		}
		aff.foldAssigned(states, allLocs, assigned, r, assigned[r])
	}

	// ── R1 back-assignment (reverse stack order) ──────────────────────────────
	// Also reset assigned sentinel so coalescing sees correct state.
	for i := len(r1Stack) - 1; i >= 0; i-- {
		e := r1Stack[i]
		r := e.node

		// Build set of locs blocked by ALL neighbors (not just the R1 one).
		// Before this fix, only the R1 neighbor was checked, allowing silent
		// aliasing when other neighbors had already been assigned.
		blockedR1 := make(map[int]bool)
		for _, nb := range e.allNeighbors {
			if idx := assigned[nb]; idx >= 0 {
				blockedR1[idx] = true
				for _, alias := range physicalAliases(allLocs[idx]) {
					for j, l := range allLocs {
						if l == alias {
							blockedR1[j] = true
							break
						}
					}
				}
			}
		}

		// Assign r to the minimum-cost location not blocked by any neighbor.
		rCV := states[r].costs
		best := -1
		bestCost := InfCost + 1
		for i, c := range rCV {
			if c >= InfCost {
				continue
			}
			if blockedR1[i] {
				continue // conflict with a neighbor
			}
			if idx := assigned[e.neighbor]; idx >= 0 {
				c += aff.cost(states, allLocs, r, e.neighbor, i, idx)
			}
			if c < bestCost {
				bestCost = c
				best = i
			}
		}
		if best < 0 {
			loc := PhysLoc{Kind: LocMem, Name: "mem", Offset: 0xF000 + nextMem}
			nextMem += (states[r].info.Ty.Width() + 7) / 8
			result.Locs[r] = loc
			result.Spilled = append(result.Spilled, r)
		} else {
			assigned[r] = best
			loc := allLocs[best]
			if loc.Kind == LocMem && loc.Offset == 0 {
				loc.Offset = 0xF000 + nextMem
				nextMem += (states[r].info.Ty.Width() + 7) / 8
				result.Spilled = append(result.Spilled, r)
			}
			result.Locs[r] = loc
		}
	}

	// ── Phase 6c: post-allocation copy coalescing ─────────────────────────────
	// Eliminate parallel copies at block boundaries and within-block OpMoves
	// by reassigning block params / OpMove dsts to their source's PhysLoc
	// when no IG neighbour conflict prevents it.
	// Rematerialised constants take their no-location marker first so the
	// coalescer can recognise and leave them alone.
	for r := range remat {
		result.Locs[r] = PhysLoc{Kind: LocRemat, Name: RematLocName}
	}
	if debug {
		for _, r := range slices.Sorted(maps.Keys(result.Locs)) {
			fmt.Fprintf(os.Stderr, "  solved r%d -> %s\n", r, physName(result.Locs[r]))
		}
	}
	var oracle recolorOracle
	if aff != nil && coalesceCostAware {
		oracle = aff.oracle(f, raw, states, allLocs, result)
	}
	if z, ok := AllocKnobs(ct); ok && z.Pins != nil {
		oracle = z.Pins.guard(oracle)
	}
	coalesceAllocResultWith(f, result, lr, oracle, ct)
	for r := range remat {
		result.Locs[r] = PhysLoc{Kind: LocRemat, Name: RematLocName}
	}

	return result
}

// removeNode removes r from the interference graph (for R1 reduction).
func (g *InterferenceGraph) removeNode(r Reg) {
	if neighbors, ok := g.adj[r]; ok {
		neighbors.Each(func(n Reg) {
			if ns, ok := g.adj[n]; ok {
				ns.Remove(r)
			}
		})
		delete(g.adj, r)
	}
}

// pbqpMinIdx returns the index of the minimum finite cost in cv, or -1 if all
// are InfCost.
func pbqpMinIdx(cv []int) int {
	best, bestCost := -1, InfCost
	for i, c := range cv {
		if c < bestCost {
			bestCost = c
			best = i
		}
	}
	return best
}

// pbqpMinCost returns the minimum finite cost in cv, or InfCost if all are ∞.
func pbqpMinCost(cv []int) int {
	best := InfCost
	for _, c := range cv {
		if c < best {
			best = c
		}
	}
	return best
}

// pbqpDelta returns the difference between the second-best and best finite
// cost in cv.  A large delta means the reg pays a high penalty if it misses
// its first-choice location — it should be allocated first.
// Returns 0 if cv has fewer than two finite entries.
func pbqpDelta(cv []int) int {
	best, second := InfCost, InfCost
	for _, c := range cv {
		if c < best {
			second = best
			best = c
		} else if c < second {
			second = c
		}
	}
	if second >= InfCost {
		return 0
	}
	return second - best
}

// physicallyConflicts reports whether two physical locations alias each other.
// Two locations conflict when one is a sub-register of the other
// (e.g. D and DE both alias because D is the high byte of DE).
// Uses physicalAliases from alloc.go for the sub-register mapping.
func physicallyConflicts(a, b PhysLoc) bool {
	if a == b {
		return true
	}
	for _, alias := range physicalAliases(a) {
		if alias == b {
			return true
		}
	}
	return false
}

// pbqpSpillIdx returns the index of the first LocMem location in locs, or 0.
func pbqpSpillIdx(locs []PhysLoc) int {
	for i, l := range locs {
		if l.Kind == LocMem {
			return i
		}
	}
	return 0
}
