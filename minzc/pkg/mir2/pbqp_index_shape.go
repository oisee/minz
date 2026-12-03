package mir2

import (
	"os"
	"strconv"
)

// Operand-shape costs of the index registers (W39 stage 1).
//
// The class tables price IX/IY as a primary pair plus a prefix per use. That
// holds for loads, stores, INC/DEC, ADD IX,rr and moves, but the emitter has
// no IX/IY form of a shift, a widening, a 16-bit logic operation, a compare
// or a multiply: it stages the value through HL with PUSH/POP (about seven
// instructions, ~70 T-states) or through A byte by byte. Once node costs are
// weighted by frequency, an address temporary inside a loop is otherwise
// happy to take IX when the main pairs hold loop-carried values, and the
// staging dominates the loop. These terms charge, per execution, the staging
// of a result defined into IX/IY and of an operand read from IX/IY by those
// operations.

var (
	indexDefStaging = envInt("MZ_W39_IXDEF", 60) // result computed in HL and moved: PUSH/POP round trips
	indexUseStaging = envInt("MZ_W39_IXUSE", 30) // operand copied out of IX/IY first
	indexPairs      = os.Getenv("MZ_W39_IXPAIRS") == "1"
)

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

func indexStagedOp(x *Inst) bool {
	switch x.Op {
	case OpShl, OpShr, OpSar, OpExt, OpSext, OpMul, OpAnd, OpOr, OpXor:
		return true
	}
	// Subtracts, negations and pointer adds have IX/IY forms or short
	// staging (ADD IX,rr; LEA); charging them measured worse on the scene.
	return false
}

func applyIndexShapeCosts(f *Func, states map[Reg]*regState, locs []PhysLoc, weights map[string]int) {
	for _, b := range f.Blocks {
		w := 1
		if weights != nil && weights[b.Label] > 0 {
			w = weights[b.Label]
		}
		for _, x := range b.Insts {
			if !indexStagedOp(x) || x.ClsHard {
				continue
			}
			// The index halves take byte ALU forms (ADD A,IXH, CP IXL, INC
			// IXH) but no shift, and a widening into HL has no H/L form with
			// an IX prefix: those go through A with saves.
			halves := x.Op == OpShl || x.Op == OpShr || x.Op == OpSar || x.Op == OpExt || x.Op == OpSext || x.Op == OpMul
			charge := func(r Reg, c int) {
				st := states[r]
				if st == nil {
					return
				}
				for i, loc := range locs {
					if (indexPairs && loc.Kind == LocIXY || halves && loc.Kind == LocIXY8) && st.costs[i] < InfCost {
						st.costs[i] = min(st.costs[i]+c*w, InfCost-1)
					}
				}
			}
			if x.Dst != NoReg {
				charge(x.Dst, indexDefStaging)
			}
			for _, r := range x.Uses() {
				charge(r, indexUseStaging)
			}
		}
	}
}

// wideMulWeights returns the block weights for the ADL wide-multiply
// clobber term, saturated at one loop level (8). Unweighted, the term is
// eight times too small inside a loop once the node costs are weighted, and
// values stay in HL/DE across the multiplies (the vertex benchmark went from
// 714 to 1129 cycles per vertex); fully weighted, it pushes values live
// across the multiplies of deep loops into memory homes, which the model
// prices far below what the emitter pays for them (scene v0 +17 %, do_rows
// spilled four times as many values). MZ_W39_WMW overrides the cap
// (0 = unweighted).
func wideMulWeights(f *Func, ct CostTable) map[string]int {
	limit := envInt("MZ_W39_WMW", 8)
	// The cap is a bound on the estimate (8 = one loop level); measured
	// weights are bounded by the profile's own cap instead, so the multiply
	// charge keeps its proportion to the use counts it competes with.
	if z, ok := AllocKnobs(ct); ok && z.BlockWeights != nil && limit > 0 {
		limit = DefaultProfileWeightCap
	}
	w := loopWeightsFor(f, ct)
	if limit <= 0 || w == nil {
		return nil
	}
	out := make(map[string]int, len(w))
	for label, v := range w {
		out[label] = min(v, limit)
	}
	return out
}

// memCostScale scales (in quarters) the per-use cost of a memory home when
// frequency weights are on (MZ_W39_MEMX4, default 4 = unchanged).
var memCostScale = envInt("MZ_W39_MEMX4", 4)
