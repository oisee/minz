package mir2

import (
	"fmt"
	"os"
)

// applyAccumulatorPressureCosts charges the A home of a byte value that stays
// live across an instruction which needs A as its own working register: a byte
// ALU operation or comparison (the Z80 has them only as A-forms) and a byte
// load (BC/DE loads go through A). Keeping the value in A there costs the
// emitter an EX AF,AF' pair or a save/restore move, about 8T, every time the
// instruction runs, so the charge is scaled by loop nesting (×8 per level, at
// most three levels). Values the instruction itself reads are not charged:
// A is where an ALU operand or comparison lhs wants to be.
//
// These are candidate costs like applyByteMemoryCosts; interference, ABI pins
// and the ordinary PBQP reductions still decide the final homes.
func applyAccumulatorPressureCosts(f *Func, lr *LivenessResult, states map[Reg]*regState, locs []PhysLoc, ct CostTable) {
	aIdx := -1
	for i, loc := range locs {
		if loc.Kind == LocReg && loc.Name == "A" {
			aIdx = i
		}
	}
	if aIdx < 0 {
		return
	}
	// With frequency weights on, the pressure uses the same block weights as
	// the node costs it competes with (pbqp_frequency.go); otherwise its own
	// ×8-per-level loop scaling.
	pressure := accumulatorPressure(f, lr)
	if weights := loopWeightsFor(f, ct); weights != nil {
		perUse := 8
		if z, ok := AllocKnobs(ct); ok && z.AccPressurePerUse > 0 {
			perUse = z.AccPressurePerUse
		}
		pressure = accumulatorPressureWith(f, lr, func(b *Block) int { return weights[b.Label] }, perUse, accLiveThrough)
		// A loop-header value in A holds A through the whole body, and
		// every save the emitter makes around an A-working instruction
		// also takes a scratch byte register from the other loop values;
		// such values pay loopCarriedAccPercent of the charge.
		if k := loopCarriedAccPercent; k != 100 {
			for r := range loopHeaderValues(f) {
				if c, ok := pressure[r]; ok {
					pressure[r] = c * k / 100
				}
			}
		}
	}
	if pbqpDebugFunc == f.Name {
		fmt.Fprintf(os.Stderr, "  acc pressure %v weights=%v\n", pressure, loopWeightsFor(f, ct))
	}
	for r, cost := range pressure {
		if state := states[r]; state != nil && state.costs[aIdx] < InfCost {
			state.costs[aIdx] += cost
		}
	}
}

// accumulatorPressure returns, per byte value, the modelled cost of homing it
// in A (see applyAccumulatorPressureCosts).
func accumulatorPressure(f *Func, lr *LivenessResult) map[Reg]int {
	depth := map[string]int{}
	for _, loop := range AnalyzeNaturalLoops(f) {
		for label := range loop.Blocks {
			depth[label]++
		}
	}
	return accumulatorPressureWith(f, lr, func(b *Block) int {
		weight := 1
		for d := 0; d < depth[b.Label] && d < 3; d++ {
			weight *= 8
		}
		return weight
	}, 8, false) // EX AF,AF' twice, or LD r,A / LD A,r
}

// accumulatorPressureWith is accumulatorPressure with a block weight and a
// per-instruction cost.
func accumulatorPressureWith(f *Func, lr *LivenessResult, blockWeight func(*Block) int, perUse int, liveThrough bool) map[Reg]int {
	if lr == nil {
		return nil
	}
	info := collectRegInfo(f)
	defs := map[Reg]*Inst{}
	consts := map[Reg]int64{}
	for _, b := range f.Blocks {
		for _, i := range b.Insts {
			if i.Dst != NoReg {
				defs[i.Dst] = i
			}
			if i.Op == OpConst {
				consts[i.Dst] = i.Imm
			}
		}
	}
	// Values whose every use is an equality test against zero.
	zeroTestedOnly := map[Reg]bool{}
	if liveThrough {
		bad := map[Reg]bool{}
		for _, b := range f.Blocks {
			for _, i := range b.Insts {
				for k, r := range i.Uses() {
					if i.Op == OpCmp && k == 0 && (i.Cond == CmpEq || i.Cond == CmpNe) {
						if v, ok := consts[i.Src[1]]; ok && v == 0 {
							zeroTestedOnly[r] = true
							continue
						}
					}
					bad[r] = true
				}
			}
			if b.Term != nil {
				for _, r := range b.Term.termUses() {
					bad[r] = true
				}
			}
		}
		for r := range bad {
			delete(zeroTestedOnly, r)
		}
	}
	pressure := map[Reg]int{}
	for bi, b := range f.Blocks {
		weight := blockWeight(b)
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
			bitTest := bitTestable(inst, defs, consts)
			// A single-bit mask is a BIT n,r only when its result is just
			// tested for zero; as a value (count += x & 1) it goes through A.
			if liveThrough && bitTest && inst.Op == OpAnd && !zeroTestedOnly[inst.Dst] {
				bitTest = false
			}
			if (needsAccumulator(inst) || liveThrough && needsAccumulatorWide(inst)) && !bitTest {
				read := map[Reg]bool{}
				for _, r := range inst.Uses() {
					read[r] = true
				}
				// An operand that stays live after an instruction whose result
				// lands in A is overwritten there too (a compare leaves A).
				through := liveThrough && inst.Op != OpCmp
				live.Each(func(r Reg) {
					if ri, ok := info[r]; (!read[r] || through) && ok && ri.Ty != nil && ri.Ty.Width() <= 8 {
						pressure[r] += perUse * weight
					}
				})
			}
			for _, r := range inst.Uses() {
				live.Add(r)
			}
		}
	}
	return pressure
}

// loopAccumulatorPressure is the pressure at which a value is kept out of A by
// the post-allocation coalescer too: one A-working instruction inside a loop.
const loopAccumulatorPressure = 64

// needsAccumulator reports byte operations whose Z80 forms work through A.
func needsAccumulator(inst *Inst) bool {
	byteTy := func(t Ty) bool { return t != nil && t.Width() <= 8 && t.Width() > 1 }
	switch inst.Op {
	case OpLoad:
		return byteTy(inst.Ty)
	case OpAnd, OpOr, OpXor, OpAdd, OpSub:
		return byteTy(inst.Ty)
	case OpCmp:
		return byteTy(inst.SrcTy)
	}
	return false
}

// bitTestable reports a single-bit mask and its zero test, which the emitter
// fuses into BIT n,r (or a shift carry) without touching A.
func bitTestable(inst *Inst, defs map[Reg]*Inst, consts map[Reg]int64) bool {
	single := func(r Reg) bool {
		v, ok := consts[r]
		return ok && v > 0 && v&(v-1) == 0
	}
	switch inst.Op {
	case OpAnd:
		return single(inst.Src[0]) || single(inst.Src[1])
	case OpCmp:
		if inst.Cond != CmpEq && inst.Cond != CmpNe {
			return false
		}
		if v, ok := consts[inst.Src[1]]; !ok || v != 0 {
			return false
		}
		d := defs[inst.Src[0]]
		return d != nil && d.Op == OpAnd && (single(d.Src[0]) || single(d.Src[1]))
	}
	return false
}

// loopCounters returns the induction variables of f's natural loops and
// their step results: the values the coalescer keeps out of A.
func loopCounters(f *Func) map[Reg]bool {
	counters := map[Reg]bool{}
	for _, loop := range AnalyzeNaturalLoops(f) {
		for _, ind := range loop.Inductions {
			counters[ind.Param.Dst] = true
			if ind.Next != NoReg {
				counters[ind.Next] = true
			}
		}
	}
	return counters
}

// loopHeaderValues returns the header parameters of f's natural loops (the
// values carried around them). The values the back edges pass are not
// included: they live only from their definition late in the body, and
// charging them more measured worse (a fraction kept in A by its compare).
func loopHeaderValues(f *Func) map[Reg]bool {
	out := map[Reg]bool{}
	for _, loop := range AnalyzeNaturalLoops(f) {
		for _, p := range loop.Header.Params {
			out[p.Dst] = true
		}
	}
	return out
}

// loopCarriedAccPercent scales the accumulator pressure of loop-header
// values with frequency weights on (MZ_W77_ACCLOOP, percent; 100 = off).
var loopCarriedAccPercent = envInt("MZ_W77_ACCLOOP", 200)

// accLiveThrough charges operands that stay live through an A-writing
// instruction (W39; MZ_W39_ACCTHRU=0 disables, for measurement).
var accLiveThrough = os.Getenv("MZ_W39_ACCTHRU") != "0"

// needsAccumulatorWide reports word operations the Z80 emitter also works
// through A: bitwise logic (no 16-bit AND/OR/XOR exists) and word compares
// (LD A,L / SUB E / LD A,H / SBC A,D).
func needsAccumulatorWide(inst *Inst) bool {
	wordTy := func(t Ty) bool { return t != nil && t.Width() == 16 }
	switch inst.Op {
	case OpAnd, OpOr, OpXor:
		return wordTy(inst.Ty)
	case OpCmp:
		return wordTy(inst.SrcTy)
	}
	return false
}
