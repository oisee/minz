package mir2

import (
	"slices"

	"github.com/minz/minzc/pkg/z80spec"
)

// Execution-frequency and call-crossing terms of the PBQP cost model (W39
// stage 1).
//
// The node cost of a value is its class cost per location times the number
// of times the value is read or written. Without frequencies a use inside a
// loop nest counts like a use executed once, so a loop counter and a value
// read once on entry compete for the same register on equal terms. With
// LoopWeightCap set, every def and use counts weight(block) =
// LoopWeightBase^min(depth, cap), where depth is the block's natural-loop
// nesting (every back edge whose target dominates its source, loops with the
// same header merged, so multi-latch loops count too).
//
// With Calls set, a value live across a call pays, per location the callee
// writes, the caller save that location costs at that call (PUSH+POP), times
// the call's weight. Callees whose writes are not known (indirect calls,
// externs, recursion, unproven bodies) write everything. Memory homes are
// free across a call unless the callee may re-enter the caller (the static
// home is then snapshotted on the stack, see callerSaveSpillHomes).
//
// These are predictions: the emitter still saves whatever the final proven
// contracts require, so a wrong prediction costs time, never correctness.

// CallCostModel is what the allocator knows about the callees of a module
// before allocating their callers: the registers each callee is proven to
// write (physical names as in the exact-clobber proof) and which calls may
// re-enter their caller.
type CallCostModel struct {
	Writes map[string]map[string]bool
	reach  map[string]map[string]bool // callee -> functions it may run (callee included)
	opaque map[string]bool            // callee may reach code outside the module graph
}

// NewCallCostModel builds the model for m from proven callee write sets.
func NewCallCostModel(m *Module, writes map[string]map[string]bool) *CallCostModel {
	model := &CallCostModel{Writes: writes, reach: map[string]map[string]bool{}, opaque: map[string]bool{}}
	for f, info := range moduleReentry(m) {
		names := map[string]bool{}
		for g := range info.reach {
			names[g.Name] = true
		}
		model.reach[f.Name] = names
		model.opaque[f.Name] = info.unknown
	}
	return model
}

func (m *CallCostModel) mayReenter(caller, callee string) bool {
	if m == nil {
		return true
	}
	reach, ok := m.reach[callee]
	if !ok || m.opaque[callee] {
		return true
	}
	return reach[caller]
}

// blockWeights returns weight(block) = base^min(depth, cap) for every block of
// f. cap <= 0 disables the weighting (every block weighs 1).
func blockWeights(f *Func, base, cap int) map[string]int {
	w := make(map[string]int, len(f.Blocks))
	for _, b := range f.Blocks {
		w[b.Label] = 1
	}
	if cap <= 0 || base <= 1 || len(f.Blocks) == 0 {
		return w
	}
	for label, d := range loopDepths(f) {
		weight := 1
		for i := 0; i < d && i < cap; i++ {
			weight *= base
		}
		w[label] = weight
	}
	return w
}

// loopDepths returns the natural-loop nesting depth of every reachable block
// in a loop. A back edge t -> h is an edge whose target dominates its source;
// the loop of h is h plus every block that reaches a latch of h without
// passing through h.
func loopDepths(f *Func) map[string]int {
	depth := map[string]int{}
	for _, body := range naturalLoopBodies(f) {
		for label := range body {
			depth[label]++
		}
	}
	return depth
}

// naturalLoopBodies returns, per loop header, the blocks of its natural loop
// (loops with the same header merged).
func naturalLoopBodies(f *Func) map[string]map[string]bool {
	dom := reachableDominators(f)
	pred := map[string][]string{}
	for _, b := range f.Blocks {
		for _, s := range b.Successors() {
			pred[s] = append(pred[s], b.Label)
		}
	}
	bodies := map[string]map[string]bool{}
	for _, b := range f.Blocks {
		if !dom[b.Label][b.Label] {
			continue // unreachable
		}
		for _, h := range b.Successors() {
			if !dom[b.Label][h] {
				continue // not a back edge
			}
			body := bodies[h]
			if body == nil {
				body = map[string]bool{h: true}
				bodies[h] = body
			}
			stack := []string{b.Label}
			for len(stack) > 0 {
				x := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if body[x] || !dom[x][x] {
					continue
				}
				body[x] = true
				stack = append(stack, pred[x]...)
			}
		}
	}
	return bodies
}

// loopWeightsFor returns the block weights the cost table asks for, or nil
// when the table does not weight by frequency.
func loopWeightsFor(f *Func, ct CostTable) map[string]int {
	z, ok := AllocKnobs(ct)
	if ok && z.BlockWeights != nil {
		return profileWeightsFor(f, z.BlockWeights.W)
	}
	if !ok || z.LoopWeightCap <= 0 {
		return nil
	}
	base := z.LoopWeightBase
	if base == 0 {
		base = 8
	}
	return blockWeights(f, base, z.LoopWeightCap)
}

// Caller-save costs in the table's units (Z80 T-states): PUSH rr + POP rr,
// and PUSH IX + POP IX. A memory home is snapshotted with PUSH HL / LD HL,(nn)
// / EX (SP),HL and the reverse.
const (
	callSavePairCost  = 21
	callSaveIndexCost = 29
	callSnapshotCost  = 2 * (11 + 16 + 19)
)

var allCallWrites = func() map[string]bool {
	out := map[string]bool{}
	for _, name := range allZ80Clobbers {
		out[name] = true
	}
	return out
}()

// applyCallCrossingCosts adds, for every value live across a call, the cost
// of saving each location the callee writes (see CallCostModel).
func applyCallCrossingCosts(f *Func, lr *LivenessResult, states map[Reg]*regState, locs []PhysLoc, weights map[string]int, model *CallCostModel, p allocPrices) {
	if lr == nil || model == nil {
		return
	}
	for bi, b := range f.Blocks {
		weight := 1
		if weights != nil && weights[b.Label] > 0 {
			weight = weights[b.Label]
		}
		live := lr.LiveOut[bi].Clone()
		if b.Term != nil {
			for _, r := range b.Term.termUses() {
				live.Add(r)
			}
		}
		for ii := len(b.Insts) - 1; ii >= 0; ii-- {
			inst := b.Insts[ii]
			live.Remove(inst.Dst)
			for _, r := range inst.ExtraRets {
				live.Remove(r)
			}
			if call, writes := callSiteWrites(inst, model); call {
				reenter := model.mayReenter(f.Name, inst.Sym) || inst.Op == OpCallIndirect
				var regs []Reg
				live.Each(func(r Reg) { regs = append(regs, r) })
				slices.Sort(regs)
				for _, r := range regs {
					state := states[r]
					if state == nil {
						continue
					}
					for i, loc := range locs {
						if state.costs[i] >= InfCost {
							continue
						}
						if c := callCrossingCostWith(p, loc, writes, reenter); c > 0 {
							state.costs[i] = min(state.costs[i]+c*weight, InfCost-1)
						}
					}
				}
			}
			for _, r := range inst.Uses() {
				live.Add(r)
			}
		}
	}
}

// callSiteWrites reports whether inst transfers control to code that may
// write registers, and the registers it may write.
func callSiteWrites(inst *Inst, model *CallCostModel) (bool, map[string]bool) {
	switch inst.Op {
	case OpCallIndirect:
		return true, allCallWrites
	case OpCall, OpCallCond:
		if inst.Sym == "" {
			return true, allCallWrites
		}
		if inst.Sym[0] == '@' {
			return false, nil // compiler intrinsics: no module call
		}
		if w, ok := model.Writes[inst.Sym]; ok {
			return true, w
		}
		return true, allCallWrites
	}
	return false, nil
}

func callCrossingCost(loc PhysLoc, writes map[string]bool, reenter bool) int {
	return callCrossingCostWith(z80AllocPrices, loc, writes, reenter)
}

// callCrossingCostWith is callCrossingCost with the given prices.
func callCrossingCostWith(p allocPrices, loc PhysLoc, writes map[string]bool, reenter bool) int {
	switch loc.Kind {
	case LocMem:
		if reenter {
			return p.CallSnapshot
		}
		return 0
	case LocReg, LocIXY, LocIXY8, LocDWord:
	default:
		return 0
	}
	hit := false
	for name := range writes {
		if z80spec.Overlaps(name, loc.Name) {
			hit = true
			break
		}
	}
	if !hit && loc.Kind != LocDWord {
		return 0
	}
	if loc.Kind == LocDWord && !hit {
		// The high half lives in the shadow bank, which calls may swap.
		return p.CallSavePair
	}
	if loc.Kind == LocIXY || loc.Kind == LocIXY8 {
		return p.CallSaveIndex
	}
	return p.CallSavePair
}
