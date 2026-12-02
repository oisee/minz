package mir2

import (
	"fmt"
	"os"
	"slices"
)

// HL pressure (W77). The emitter forms indexed addresses in HL: a pointer
// add is ADD HL,rr and a scaled index ADD HL,HL. A word value carried around
// a loop that stays live across such an instruction without being one of
// its operands, and is homed in HL, is saved and restored around it (PUSH HL
// ... POP HL; EX DE,HL pairs when it is in DE) each time the instruction
// runs. With frequency weights on (eZ80 speed profile), this term charges the
// HL and DE homes of loop-header word values by the weighted number of such
// instructions in the loop, so they go to BC/IX/IY.
//
// Only address arithmetic counts: charging word adds and subtracts too moved
// values of an arithmetic-heavy loop (no address temporaries) into memory.
// The steps on a carried value's update chain (p = p + 2; yh = yh + sh + 1,
// carriedUpdateChains) do not count: the emitter updates the value's own
// home in place. Address temporaries derived from it (hz + 2*c) do.

var (
	hlPressureHL  = envInt("MZ_W77_HLP", 12) // per weighted instruction, HL home
	hlPressureDE  = envInt("MZ_W77_DEP", 8)  // the same, DE home
	hlAddrOnly    = os.Getenv("MZ_W77_HLADDR") != "0"
	hlKeepAccum   = os.Getenv("MZ_W77_HLACC") != "0"
	hlSkipInPlace = os.Getenv("MZ_W77_HLINPLACE") != "0"
)

// wordStep reports word operations whose result the emitter forms in HL.
func wordStep(x *Inst) bool {
	word := x.Ty != nil && x.Ty.Width() >= 16
	switch x.Op {
	case OpPtrAdd:
		return true
	case OpAdd, OpSub, OpShl, OpShr, OpSar, OpMul:
		return word
	}
	return false
}

// needsHL reports the instructions the HL pressure counts.
func needsHL(x *Inst) bool {
	if !wordStep(x) {
		return false
	}
	return !hlAddrOnly || x.Op == OpPtrAdd || x.Op == OpShl
}

func applyHLPressureCosts(f *Func, lr *LivenessResult, states map[Reg]*regState, locs []PhysLoc, weights map[string]int) {
	if lr == nil || weights == nil || hlPressureHL == 0 && hlPressureDE == 0 {
		return
	}
	hl, de := -1, -1
	for i, loc := range locs {
		if loc.Kind == LocReg && loc.Name == "HL" {
			hl = i
		}
		if loc.Kind == LocReg && loc.Name == "DE" {
			de = i
		}
	}
	carried := loopHeaderValues(f)
	chain := carriedUpdateChains(f)
	// Accumulators: carried words summed with a non-constant on their own
	// update chain (sum = sum + word). Their sum is ADD HL,rr in place only
	// in HL; elsewhere it is staged through HL with PUSH/POP moves, which
	// costs more than the saves around the address arithmetic.
	accum := map[Reg]bool{}
	if hlKeepAccum {
		consts := map[Reg]bool{}
		for _, b := range f.Blocks {
			for _, x := range b.Insts {
				if x.Op == OpConst {
					consts[x.Dst] = true
				}
			}
		}
		for _, b := range f.Blocks {
			for _, x := range b.Insts {
				if (x.Op != OpAdd && x.Op != OpSub) || !chain[x.Dst] || x.Ty == nil || x.Ty.Width() < 16 {
					continue
				}
				a, c := x.Src[0], x.Src[1]
				if carried[a] && !consts[c] {
					accum[a] = true
				}
				if x.Op == OpAdd && carried[c] && !consts[a] {
					accum[c] = true
				}
			}
		}
	}
	info := collectRegInfo(f)
	pressure := map[Reg]int{}
	for bi, b := range f.Blocks {
		w := weights[b.Label]
		if w <= 1 {
			continue
		}
		live := lr.LiveOut[bi].Clone()
		if b.Term != nil {
			for _, r := range b.Term.termUses() {
				live.Add(r)
			}
		}
		for ii := len(b.Insts) - 1; ii >= 0; ii-- {
			x := b.Insts[ii]
			live.Remove(x.Dst)
			for _, r := range x.ExtraRets {
				live.Remove(r)
			}
			if needsHL(x) && !(hlSkipInPlace && chain[x.Dst]) {
				read := map[Reg]bool{}
				for _, r := range x.Uses() {
					read[r] = true
				}
				live.Each(func(r Reg) {
					if ri, ok := info[r]; ok && !read[r] && carried[r] && !accum[r] && ri.Ty != nil && ri.Ty.Width() >= 16 {
						pressure[r] += w
					}
				})
			}
			for _, r := range x.Uses() {
				live.Add(r)
			}
		}
	}
	if pbqpDebugFunc == f.Name {
		fmt.Fprintf(os.Stderr, "  hl pressure %v\n", pressure)
	}
	for r, n := range pressure {
		st := states[r]
		if st == nil {
			continue
		}
		if hl >= 0 && st.costs[hl] < InfCost {
			st.costs[hl] = min(st.costs[hl]+n*hlPressureHL, InfCost-1)
		}
		if de >= 0 && st.costs[de] < InfCost {
			st.costs[de] = min(st.costs[de]+n*hlPressureDE, InfCost-1)
		}
	}
}

// carriedUpdateChains returns the values on the update chains of f's loops:
// the values the back edges pass to the header, the edge arguments that
// feed block parameters on a chain, and, inside the loop, the operands of a
// chain value's word step (yh' = (yh + sh) + 1: both sums).
func carriedUpdateChains(f *Func) map[Reg]bool {
	chain := map[Reg]bool{}
	preds := map[string][]*Block{}
	for _, b := range f.Blocks {
		if b.Term != nil {
			for _, s := range b.Term.Successors() {
				preds[s] = append(preds[s], b)
			}
		}
	}
	for _, loop := range AnalyzeNaturalLoops(f) {
		var work []Reg
		add := func(r Reg) {
			if r != NoReg && !chain[r] {
				chain[r] = true
				work = append(work, r)
			}
		}
		if args, ok := invariantEdgeArgs(loop.Latch.Term, loop.Header.Label); ok {
			for _, r := range args {
				add(r)
			}
		}
		defs := map[Reg]*Inst{}
		params := map[Reg]*Block{}
		for _, b := range f.Blocks {
			if !loop.Blocks[b.Label] {
				continue
			}
			for _, x := range b.Insts {
				if x.Dst != NoReg {
					defs[x.Dst] = x
				}
			}
			if b != loop.Header {
				for _, p := range b.Params {
					params[p.Dst] = b
				}
			}
		}
		for len(work) > 0 {
			r := work[len(work)-1]
			work = work[:len(work)-1]
			if x := defs[r]; x != nil && wordStep(x) {
				for _, u := range x.Uses() {
					add(u)
				}
			}
			if b := params[r]; b != nil {
				i := slices.IndexFunc(b.Params, func(p BlockParam) bool { return p.Dst == r })
				for _, p := range preds[b.Label] {
					if args, ok := invariantEdgeArgs(p.Term, b.Label); ok && i < len(args) {
						add(args[i])
					}
				}
			}
		}
	}
	return chain
}
