package mir2

import (
	"os"
	"slices"
)

// Copy-affinity edges of the PBQP model (W39 stage 1).
//
// The solver's edges were interference only (∞ for the same location, 0
// otherwise); copies were left to the post-allocation coalescer, which
// recolours one side greedily and often cannot (the other side is already
// fixed, or a third value holds the location). An affinity edge between a
// copy's source and destination — an OpMove, or a block argument and the
// parameter it lands in — costs copyUnit(width) × weight(block) when the two
// get different locations and 0 when they share one. The R1 reduction folds
// it like any edge; R0/RN fold it into the unassigned partner once a node is
// placed. Pairs that interfere never share a location and get no edge.

// copyAffinity holds the edges; pairCopy, when nonzero, is the price of one
// copy between two register pairs of a wide value (the eZ80 moves a 24-bit
// pair only through PUSH/POP), replacing a byte move per byte.
type copyAffinity = *copyEdges

type copyEdges struct {
	e        map[Reg]map[Reg]int
	pairCopy int
	// into[x][y] is the part of e[x][y] where y is copied into x (the
	// edges are symmetric, a copy's price is not: HL -> IX is not IX -> HL).
	into map[Reg]map[Reg]int
	// price, when set, is the target's price of one copy between two
	// homes (Target.copyPrice; CostHalfCopies, CostWordCopies).
	price func(from, to PhysLoc, width int) (int, bool)
}

// add records a copy of y into x (or a two-address result x of operand y).
func (a *copyEdges) add(x, y Reg, w int) {
	if x == y || x == NoReg || y == NoReg {
		return
	}
	if a.e[x] == nil {
		a.e[x] = map[Reg]int{}
	}
	if a.e[y] == nil {
		a.e[y] = map[Reg]int{}
	}
	a.e[x][y] += w
	a.e[y][x] += w
	if a.into == nil {
		a.into = map[Reg]map[Reg]int{}
	}
	if a.into[x] == nil {
		a.into[x] = map[Reg]int{}
	}
	a.into[x][y] += w
}

// neighbors returns x's affinity partners in ascending order.
func (a *copyEdges) neighbors(x Reg) []Reg {
	if a == nil {
		return nil
	}
	out := make([]Reg, 0, len(a.e[x]))
	for y := range a.e[x] {
		out = append(out, y)
	}
	slices.Sort(out)
	return out
}

// buildCopyAffinity collects the copy relations of f between values that
// both take part in the solve (in states) and do not interfere.
func buildCopyAffinity(f *Func, ig *InterferenceGraph, states map[Reg]*regState, weights map[string]int) copyAffinity {
	aff := &copyEdges{e: map[Reg]map[Reg]int{}}
	blocks := map[string]*Block{}
	for _, b := range f.Blocks {
		blocks[b.Label] = b
	}
	ok := func(x, y Reg) bool {
		return states[x] != nil && states[y] != nil && x != y && !ig.Neighbors(x).Has(y)
	}
	for _, b := range f.Blocks {
		w := 1
		if weights != nil && weights[b.Label] > 0 {
			w = weights[b.Label]
		}
		for _, x := range b.Insts {
			if x.Op == OpMove && x.Dst != NoReg && x.Src[0] != NoReg && ok(x.Dst, x.Src[0]) {
				aff.add(x.Dst, x.Src[0], w)
			}
			// Z80 ALU and shift forms are destructive two-address operations
			// (ADD A,r / SLA r / ADD HL,rr): a result in another location than
			// its first operand costs a copy of that operand.
			if twoAddressOp(x) && ok(x.Dst, x.Src[0]) {
				aff.add(x.Dst, x.Src[0], w)
			}
		}
		if b.Term == nil {
			continue
		}
		b.Term.ForEachEdge(func(target string, args []Reg, offset int) {
			tb := blocks[target]
			if tb == nil {
				return
			}
			for i, arg := range args {
				if p := i + offset; p < len(tb.Params) && ok(tb.Params[p].Dst, arg) {
					aff.add(tb.Params[p].Dst, arg, w)
				}
			}
		})
	}
	return aff
}

// copyCost is the cost of one copy between locations i and j of a value of
// the given width: free when they are the same register, a register move per
// byte otherwise, more when memory is involved.
func copyCost(locs []PhysLoc, i, j, width int) int {
	bytes := max(1, (width+7)/8)
	if i == j && locs[i].Kind != LocMem {
		return 0
	}
	c := 4 * bytes
	if locs[i].Kind == LocMem || locs[j].Kind == LocMem {
		c += 13 * bytes
	}
	return c
}

// isPairLoc reports a whole register pair (HL, DE, BC, IX, IY).
func isPairLoc(l PhysLoc) bool {
	return l.Kind == LocIXY || l.Kind == LocReg && (l.Name == "HL" || l.Name == "DE" || l.Name == "BC")
}

// affinityCost is the edge cost between r at location i and n at location j.
func (a *copyEdges) cost(states map[Reg]*regState, locs []PhysLoc, r, n Reg, i, j int) int {
	if a == nil {
		return 0
	}
	w := a.e[r][n]
	if w == 0 {
		return 0
	}
	width := max(states[r].info.Ty.Width(), states[n].info.Ty.Width())
	if a.price != nil && i != j {
		pw := width
		if IsPointer(states[r].info.Ty) || IsPointer(states[n].info.Ty) {
			pw = 24 // every pointer is a whole 24-bit pair where prices apply (ReprPtr24)
		}
		toR, toN := a.into[r][n], a.into[n][r] // n copied into r, r into n
		cr, ok1 := a.price(locs[j], locs[i], pw)
		cn, ok2 := a.price(locs[i], locs[j], pw)
		if ok1 && ok2 {
			return toR*cr + toN*cn
		}
	}
	if a.pairCopy > 0 && width > 8 && i != j && isPairLoc(locs[i]) && isPairLoc(locs[j]) {
		return w * a.pairCopy
	}
	return w * copyCost(locs, i, j, width)
}

// foldAssigned adds to every unassigned affinity partner of r the cost of
// its candidates against r's chosen location idx.
func (a *copyEdges) foldAssigned(states map[Reg]*regState, locs []PhysLoc, assigned map[Reg]int, r Reg, idx int) {
	if a == nil || idx < 0 {
		return
	}
	for _, n := range a.neighbors(r) {
		if assigned[n] != -1 || states[n] == nil {
			continue
		}
		cv := states[n].costs
		for j := range cv {
			if cv[j] < InfCost {
				cv[j] = min(cv[j]+a.cost(states, locs, n, r, j, idx), InfCost-1)
			}
		}
	}
}

// twoAddressOp reports instructions whose Z80 forms overwrite their first
// operand with the result.
func twoAddressOp(x *Inst) bool {
	if x.Dst == NoReg || x.Src[0] == NoReg || x.ClsHard {
		return false
	}
	switch x.Op {
	case OpAdd, OpSub, OpAnd, OpOr, OpXor, OpShl, OpShr, OpSar:
		return true
	case OpPtrBump, OpPtrAdd, OpField:
		// INC rr / ADD HL,rr / ADD IX,rr on the base pointer.
		return true
	}
	return false
}

// oracle prices a recoloring of r from one location to another by r's node
// cost (raw: before any folding) and the copy edges to its partners at their
// current homes; the recoloring is admitted when the total does not rise.
func (a *copyEdges) oracle(f *Func, raw map[Reg][]int, states map[Reg]*regState, locs []PhysLoc, result *AllocResult) recolorOracle {
	index := func(loc PhysLoc) int {
		for i, l := range locs {
			if l.Kind == loc.Kind && l.Name == loc.Name {
				return i
			}
		}
		return -1
	}
	return func(r Reg, from, to PhysLoc, _ int) bool {
		cv := raw[r]
		i, j := index(from), index(to)
		if cv == nil || i < 0 || j < 0 || states[r] == nil {
			return true
		}
		before, after := cv[i], cv[j]
		for _, n := range a.neighbors(r) {
			k := index(result.Locs[n])
			if k < 0 || states[n] == nil {
				continue
			}
			before += a.cost(states, locs, r, n, i, k)
			after += a.cost(states, locs, r, n, j, k)
		}
		return after <= before
	}
}

// dynamicRegretOrder returns the RN nodes in the order the RN loop should
// place them, simulating the placement (each node takes its cheapest free
// location) and choosing at each step the node with the largest regret.
// The simulation folds affinity costs exactly as the RN loop does, on copies
// of the cost vectors; the RN loop then repeats the placement for real.
func dynamicRegretOrder(nodes []Reg, states map[Reg]*regState, assigned map[Reg]int, ig *InterferenceGraph, locs []PhysLoc, aff copyAffinity) []Reg {
	sim := map[Reg]int{}
	for r, v := range assigned {
		sim[r] = v
	}
	costs := map[Reg][]int{}
	for r, st := range states {
		costs[r] = slices.Clone(st.costs)
	}
	simStates := map[Reg]*regState{}
	for r, st := range states {
		simStates[r] = &regState{info: st.info, costs: costs[r]}
	}
	aliasIdx := make([][]int, len(locs))
	for i, l := range locs {
		aliasIdx[i] = []int{i}
		for _, alias := range physicalAliases(l) {
			for j, m := range locs {
				if m == alias {
					aliasIdx[i] = append(aliasIdx[i], j)
					break
				}
			}
		}
	}
	memIdx := pbqpSpillIdx(locs)
	left := slices.Clone(nodes)
	out := make([]Reg, 0, len(nodes))
	for len(left) > 0 {
		bestK, bestRegret, bestMin, bestLoc := -1, -1, -1, -1
		for k, r := range left {
			blocked := map[int]bool{}
			ig.Neighbors(r).Each(func(n Reg) {
				if idx := sim[n]; idx >= 0 {
					for _, j := range aliasIdx[idx] {
						blocked[j] = true
					}
				}
			})
			b1, b2, loc := InfCost, InfCost, -1
			for i, c := range costs[r] {
				if blocked[i] || c >= InfCost {
					continue
				}
				if c < b1 {
					b2, b1, loc = b1, c, i
				} else if c < b2 {
					b2 = c
				}
			}
			regret := InfCost // nothing or one location left: place first
			if b2 < InfCost {
				regret = b2 - b1
			}
			if loc < 0 {
				b1, loc = InfCost, memIdx
			}
			if regret > bestRegret || regret == bestRegret && (b1 > bestMin || b1 == bestMin && r < left[bestK]) {
				bestK, bestRegret, bestMin, bestLoc = k, regret, b1, loc
			}
		}
		r := left[bestK]
		left = append(left[:bestK], left[bestK+1:]...)
		out = append(out, r)
		sim[r] = bestLoc
		aff.foldAssigned(simStates, locs, sim, r, bestLoc)
	}
	return out
}

// regretOrder enables dynamicRegretOrder (MZ_W39_REGRET=1). Off: measured
// on the scene it moves operands that the emitter can only reach through
// slow fallbacks (a constant multiplier given a memory home loses its
// immediate form and becomes a 16-iteration loop), see the W39 report.
var regretOrder = os.Getenv("MZ_W39_REGRET") == "1"

// indexShapeCosts enables applyIndexShapeCosts (MZ_W39_IXSHAPE=1). Off:
// charging the index halves made the music player 17 % slower (its byte
// state moved from IXH/IXL into memory homes) for a 0.2 % gain on scene v4.
var indexShapeCosts = os.Getenv("MZ_W39_IXSHAPE") == "1"
