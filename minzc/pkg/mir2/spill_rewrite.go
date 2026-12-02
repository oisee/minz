package mir2

import (
	"fmt"
	"os"
	"slices"
	"strconv"
)

// Spilling as a MIR rewrite (W39 stage 2).
//
// After a trial solve, a value that got a memory home is rewritten so that
// the home is an explicit MIR value and every access to it is a short-lived
// register value:
//
//	%t0 = <def>            (the original definition, renamed)
//	%r  = move %t0         (store: r keeps its memory home, the same
//	                        _spill_<f>_rN cell as before)
//	...
//	%t1 = move %r          (reload, once per block, before the first use)
//	      <use %t1>
//
// r is then pinned to memory and the function is solved again: the
// interference graph now sees short temporaries instead of one value live
// everywhere, so other values move instead of the emitter improvising
// PUSH/POP around each access. The store and reloads are ordinary moves to
// and from a memory home, which the emitter already lowers (LD (nn),rr /
// LD rr,(nn)) and the MIR verifier and VM treat as copies; because r keeps
// its home and name, call sites that may re-enter the function still
// snapshot the cell (callerSaveSpillHomes).
//
// A constant is not stored: each block that uses it gets its own copy of
// the constant instruction (rematerialisation), so the emitter keeps its
// immediate forms (a multiplier in a memory home is not a constant to it).
//
// Not rewritten: function parameters (their homes are part of the calling
// convention), hard-class values, flags, values wider than 24 bits, DJNZ
// counters, values read by inline asm, and functions with inline asm.

// SpillRewriteResult reports what RewriteSpills did.
type SpillRewriteResult struct {
	Pinned map[Reg]bool // values that now live only in memory
	Temps  map[Reg]bool // the reload/definition temporaries
	Origin map[Reg]Reg  // temporary -> the pinned value it stores or reloads
	Remat  int          // constants rematerialised per block
	// Hoisted are reloads placed in a loop's preheader for the whole loop
	// (W46). They are not pinned out of memory: if one finds no register,
	// foldSpilledTemps folds it back into the pinned value.
	Hoisted map[Reg]bool
}

// RewriteSpills rewrites the given memory-homed values of f (see above) and
// returns which values it pinned to memory. m supplies fresh register
// numbers unique in the module.
func RewriteSpills(m *Module, f *Func, spilled []Reg) SpillRewriteResult {
	return rewriteSpills(m, f, spilled, nil)
}

// rewriteSpills is RewriteSpills; memory lists the values already pinned to
// memory by earlier rounds (they hold no register), which the loop-reload
// hoisting needs for its register-pressure estimate.
func rewriteSpills(m *Module, f *Func, spilled []Reg, memory map[Reg]bool) SpillRewriteResult {
	res := SpillRewriteResult{Pinned: map[Reg]bool{}, Temps: map[Reg]bool{}, Origin: map[Reg]Reg{}, Hoisted: map[Reg]bool{}}
	if f.Attrs.HasAsm || f.Attrs.IsExtern || len(f.Blocks) == 0 {
		return res
	}
	next := moduleNextReg(m)
	fresh := func() Reg {
		r := next
		next++
		return r
	}
	defer func() {
		if next > m.nextReg {
			m.nextReg = next
		}
		if next > f.nextReg {
			f.nextReg = next
		}
	}()
	info := collectRegInfo(f)
	params := map[Reg]bool{}
	for _, p := range f.Contract.Params {
		params[p.Reg] = true
	}
	// After PreallocCoalesce a register can be a web: a block parameter
	// merged with the values that feed it, so it has several definitions.
	// Every definition is renamed and stored; a reload is valid until the
	// next store in its block.
	defInsts := map[Reg][]*Inst{}
	paramBlocks := map[Reg][]*Block{}
	for _, b := range f.Blocks {
		for _, p := range b.Params {
			paramBlocks[p.Dst] = append(paramBlocks[p.Dst], b)
		}
		for _, x := range b.Insts {
			if x.Dst != NoReg {
				defInsts[x.Dst] = append(defInsts[x.Dst], x)
			}
		}
	}
	var hoistPressure map[string]int
	excluded := map[Reg]bool{}
	for _, b := range f.Blocks {
		if t, ok := b.Term.(*TermDJNZ); ok {
			excluded[t.Counter] = true
		}
		for _, x := range b.Insts {
			if x.Asm != nil {
				for _, r := range x.Asm.Ins {
					excluded[r] = true
				}
				for _, r := range x.Asm.Outs {
					excluded[r] = true
				}
			}
			for _, r := range x.ExtraRets {
				excluded[r] = true
			}
		}
	}
	for _, r := range slices.Sorted(slices.Values(spilled)) {
		ri, ok := info[r]
		if !ok || params[r] || excluded[r] || ri.Ty == nil || ri.Ty.Width() > 24 || ri.Cls == ClassFlag {
			continue
		}
		ds, ps := defInsts[r], paramBlocks[r]
		if len(ds)+len(ps) == 0 {
			continue
		}
		bad := false
		for _, d := range ds {
			if d.ClsHard || d.Volatile || len(d.ExtraRets) != 0 {
				bad = true
			}
		}
		if bad {
			continue
		}
		if len(ds) == 1 && len(ps) == 0 && ds[0].Op == OpConst {
			res.Remat += rematConstPerBlock(f, ds[0], fresh, res.Temps)
			continue
		}
		stores := map[*Inst]bool{}
		newStore := func(src Reg) *Inst {
			res.Origin[src] = r
			st := &Inst{Op: OpMove, Dst: r, Ty: ri.Ty, Cls: ri.Cls}
			st.Src[0] = src
			stores[st] = true
			return st
		}
		for _, b := range ps {
			for i := range b.Params {
				if b.Params[i].Dst == r {
					t0 := fresh()
					res.Temps[t0] = true
					b.Params[i].Dst = t0
					b.Insts = append([]*Inst{newStore(t0)}, b.Insts...)
				}
			}
		}
		for _, d := range ds {
			t0 := fresh()
			res.Temps[t0] = true
			d.Dst = t0
			for _, b := range f.Blocks {
				if at := slices.Index(b.Insts, d); at >= 0 {
					b.Insts = slices.Insert(b.Insts, at+1, newStore(t0))
					break
				}
			}
		}
		// Uses: one reload per block, before the first use after the last
		// store in that block; after a store the stored temporary serves the
		// rest of the block (localReuse).
		reloadAt := func(b *Block, at int) Reg {
			t := fresh()
			res.Temps[t] = true
			res.Origin[t] = r
			ld := &Inst{Op: OpMove, Dst: t, Ty: ri.Ty, Cls: ri.Cls}
			ld.Src[0] = r
			if at < 0 {
				b.Insts = append(b.Insts, ld)
			} else {
				b.Insts = slices.Insert(b.Insts, at, ld)
			}
			return t
		}
		// A value neither stored nor redefined in a call-free loop and read
		// in it is reloaded once in the loop's preheader (W46, live-range
		// splitting at loop boundaries).
		hoist := map[string]Reg{}
		if hoistLoopReloads {
			if hoistPressure == nil {
				hoistPressure = loopHeaderPressure(f, spilled, memory)
			}
			for _, l := range hoistLoops(f, ds, ps, r) {
				need := 2
				if ri.Ty.Width() <= 8 {
					need = 1
				}
				if hoistPressure[l.Header.Label]+need > hoistLimit {
					continue
				}
				hoistPressure[l.Header.Label] += need
				t := fresh()
				res.Origin[t] = r
				res.Hoisted[t] = true
				ld := &Inst{Op: OpMove, Dst: t, Ty: ri.Ty, Cls: ri.Cls}
				ld.Src[0] = r
				l.Preheader.Insts = append(l.Preheader.Insts, ld)
				for label := range l.Blocks {
					hoist[label] = t
				}
			}
		}
		for _, b := range f.Blocks {
			reload := hoist[b.Label]
			for k := 0; k < len(b.Insts); k++ {
				x := b.Insts[k]
				if stores[x] {
					// The value just stored is still in its temporary.
					reload = NoReg
					if localReuse && !perUseReload {
						reload = x.Src[0]
					}
					continue
				}
				if !instUsesReg(x, r) {
					continue
				}
				if reload == NoReg || perUseReload {
					reload = reloadAt(b, k)
					k++
				}
				x.ReplaceUse(r, reload)
			}
			if b.Term != nil && slices.Contains(b.Term.termUses(), r) {
				if reload == NoReg {
					reload = reloadAt(b, -1)
				}
				renameTermReg(b.Term, r, reload)
			}
		}
		res.Pinned[r] = true
	}
	return res
}

// rematConstPerBlock gives every block that uses the constant d its own copy
// of d before the first use; the original definition is left for the dead
// code pass (or the first block's use). It returns the number of copies.
func rematConstPerBlock(f *Func, d *Inst, fresh func() Reg, temps map[Reg]bool) int {
	n := 0
	r := d.Dst
	for _, b := range f.Blocks {
		var copyReg Reg
		insert := func(at int) {
			copyReg = fresh()
			temps[copyReg] = true
			c := *d
			c.Dst = copyReg
			if at < 0 {
				b.Insts = append(b.Insts, &c)
			} else {
				b.Insts = slices.Insert(b.Insts, at, &c)
			}
			n++
		}
		for k := 0; k < len(b.Insts); k++ {
			x := b.Insts[k]
			if x == d || !instUsesReg(x, r) {
				continue
			}
			if copyReg == NoReg {
				insert(k)
				k++
			}
			x.ReplaceUse(r, copyReg)
		}
		if b.Term != nil && slices.Contains(b.Term.termUses(), r) {
			if copyReg == NoReg {
				insert(-1)
			}
			renameTermReg(b.Term, r, copyReg)
		}
	}
	return n
}

func moduleNextReg(m *Module) Reg {
	next := m.nextReg
	for _, f := range m.Funcs {
		if f.nextReg > next {
			next = f.nextReg
		}
		for _, p := range f.Contract.Params {
			next = max(next, p.Reg+1)
		}
		for _, b := range f.Blocks {
			for _, p := range b.Params {
				next = max(next, p.Dst+1)
			}
			for _, x := range b.Insts {
				next = max(next, x.Dst+1)
				for _, r := range x.ExtraRets {
					next = max(next, r+1)
				}
			}
		}
	}
	return max(next, 1)
}

func instUsesReg(x *Inst, r Reg) bool {
	return slices.Contains(x.Uses(), r)
}

// applySpillPins restricts pinned values to their memory home and keeps the
// rewrite's temporaries out of memory.
func applySpillPins(states map[Reg]*regState, locs []PhysLoc, pins *SpillPins) {
	for r, st := range states {
		switch {
		case pins.Mem[r]:
			for i, loc := range locs {
				if loc.Kind == LocMem {
					st.costs[i] = 0
				} else {
					st.costs[i] = InfCost
				}
			}
		case pins.NoMem[r]:
			for i, loc := range locs {
				if loc.Kind == LocMem {
					st.costs[i] = InfCost
				}
			}
		}
	}
}

// AllocateWithSpillRewrite allocates f, rewrites the values that got a
// memory home (RewriteSpills) and allocates again, at most rounds times or
// until no new value spills. ct must be a Z80CostTable; the returned table
// carries the pins of the final solve.
func AllocateWithSpillRewrite(m *Module, f *Func, ct Z80CostTable, rounds int) (*AllocResult, SpillRewriteStats) {
	var stats SpillRewriteStats
	pins := &SpillPins{Mem: map[Reg]bool{}, NoMem: map[Reg]bool{}}
	origin := map[Reg]Reg{}
	hoisted := map[Reg]bool{}
	// Stage 3: values live through a loop that needs all registers, unused
	// in it, are spilled before the first solve.
	if limit := loopSplitLimit; limit > 0 {
		if cands := loopThroughCandidates(f, ComputeLiveness(f), limit); len(cands) != 0 {
			res := RewriteSpills(m, f, cands)
			if ct.Target.Applies(PolicySpillStoreSink) {
				sinkPinnedStores(f, &res)
			}
			if err := VerifySpillRewrite(f, res); err != nil {
				stats.Err = err
				return PBQPAllocate(f, ComputeLiveness(f), ct), stats
			}
			stats.Split += len(res.Pinned)
			for r := range res.Pinned {
				pins.Mem[r] = true
			}
			for r := range res.Temps {
				pins.NoMem[r] = true
			}
			for t, r := range res.Origin {
				origin[t] = r
			}
			for t := range res.Hoisted {
				hoisted[t] = true
			}
			ct.Pins = pins
		}
	}
	ar := PBQPAllocate(f, ComputeLiveness(f), ct)
	for round := 0; round < rounds; round++ {
		var todo []Reg
		victims := map[Reg]bool{}
		var ig *InterferenceGraph
		var weight map[Reg]int
		for _, r := range ar.Spilled {
			if pins.Mem[r] || hoisted[r] {
				continue
			}
			if !pins.NoMem[r] {
				todo = append(todo, r)
				continue
			}
			// A temporary of an earlier round found no register: the values
			// around it hold them all. Spill the cheapest register-resident
			// one it interferes with instead (Chaitin's choice by weighted
			// uses), not the temporary.
			if ig == nil {
				ig = BuildInterferenceGraph(f, ComputeLiveness(f))
				weight = weightedUseCounts(f, loopWeightsFor(f, ct))
			}
			best, bestW := NoReg, 0
			ig.Neighbors(r).Each(func(n Reg) {
				loc := ar.Locs[n]
				if pins.Mem[n] || pins.NoMem[n] || victims[n] || loc.Kind == LocMem || loc.Kind == LocRemat || loc.Kind == LocFlag {
					return
				}
				if w := weight[n]; best == NoReg || w < bestW || w == bestW && n < best {
					best, bestW = n, w
				}
			})
			// Unless that neighbour is far hotter than the temporary: then the
			// temporary keeps its memory home (foldSpilledTemps folds it), which
			// costs its own few accesses instead of a loop value's many.
			if best != NoReg && victimWeightRatio > 0 && bestW > victimWeightRatio*max(weight[r], 1) {
				best = NoReg
			}
			if best != NoReg {
				victims[best] = true
				todo = append(todo, best)
			}
		}
		if f.Name == pbqpDebugFunc {
			fmt.Fprintf(os.Stderr, "  SPILLRW round %d spilled=%v todo=%v victims=%v\n", round, ar.Spilled, todo, victims)
		}
		if len(todo) == 0 {
			break
		}
		res := rewriteSpills(m, f, todo, pins.Mem)
		if len(res.Pinned) == 0 && res.Remat == 0 {
			break
		}
		if ct.Target.Applies(PolicySpillStoreSink) {
			sinkPinnedStores(f, &res)
		}
		if err := VerifySpillRewrite(f, res); err != nil {
			stats.Err = err
			return ar, stats
		}
		stats.Rounds++
		stats.Pinned += len(res.Pinned)
		stats.Remat += res.Remat
		for r := range res.Pinned {
			pins.Mem[r] = true
		}
		for r := range res.Temps {
			pins.NoMem[r] = true
		}
		for t, r := range res.Origin {
			origin[t] = r
		}
		for t := range res.Hoisted {
			hoisted[t] = true
		}
		DeadStoreElim(f)
		ct.Pins = pins
		ar = PBQPAllocate(f, ComputeLiveness(f), ct)
	}
	if n := foldSpilledTemps(f, ar, origin); n > 0 {
		stats.Folded += n
		ar = PBQPAllocate(f, ComputeLiveness(f), ct)
	}
	return ar, stats
}

// foldSpilledTemps undoes the rewrite for temporaries that ended in memory
// anyway: a copy between two memory homes only moves the value through a
// staged register. A reload temporary's uses read the pinned value itself
// (no store of it lies between the reload and those uses: a store ends the
// reload's block segment); a stored temporary's definition writes the pinned
// value directly and its store goes. It returns how many were folded; the
// caller solves again.
func foldSpilledTemps(f *Func, ar *AllocResult, origin map[Reg]Reg) int {
	n := 0
	for _, b := range f.Blocks {
		kept := b.Insts[:0]
		for _, x := range b.Insts {
			if x.Op == OpMove && x.Dst != NoReg {
				if r, ok := origin[x.Dst]; ok && x.Src[0] == r && ar.Locs[x.Dst].Kind == LocMem {
					renameUsesInFunc(f, x.Dst, r)
					n++
					continue // reload dropped
				}
				if r, ok := origin[x.Src[0]]; ok && x.Dst == r && ar.Locs[x.Src[0]].Kind == LocMem {
					t := x.Src[0]
					renameDefInFunc(f, t, r)
					renameUsesInFunc(f, t, r)
					n++
					continue // store dropped
				}
			}
			kept = append(kept, x)
		}
		b.Insts = kept
	}
	return n
}

func renameUsesInFunc(f *Func, old, new Reg) {
	for _, b := range f.Blocks {
		for _, x := range b.Insts {
			x.ReplaceUse(old, new)
		}
		if b.Term != nil {
			renameTermReg(b.Term, old, new)
		}
	}
}

func renameDefInFunc(f *Func, old, new Reg) {
	for _, b := range f.Blocks {
		for i := range b.Params {
			if b.Params[i].Dst == old {
				b.Params[i].Dst = new
			}
		}
		for _, x := range b.Insts {
			if x.Dst == old {
				x.Dst = new
			}
		}
	}
}

// SpillRewriteStats counts the work of AllocateWithSpillRewrite.
type SpillRewriteStats struct {
	Rounds, Pinned, Remat int
	Split                 int   // values spilled around loops before the first solve
	Folded                int   // temporaries folded back into their memory value
	Err                   error // the rewrite produced MIR that fails VerifySpillRewrite
}

// VerifySpillRewrite checks the values a rewrite introduced or pinned: each
// has exactly one definition and that definition dominates every use. Verify
// itself cannot run here: the module is past PreallocCoalesce, which merges
// block parameters into their definitions on purpose (see Verify).
func VerifySpillRewrite(f *Func, res SpillRewriteResult) error {
	check := map[Reg]bool{}
	for r := range res.Pinned {
		check[r] = true
	}
	for r := range res.Temps {
		check[r] = true
	}
	for r := range res.Hoisted {
		check[r] = true
	}
	type site struct {
		b   string
		idx int // -1: block parameter
	}
	defs := map[Reg][]site{}
	for _, b := range f.Blocks {
		for _, p := range b.Params {
			if check[p.Dst] {
				defs[p.Dst] = append(defs[p.Dst], site{b.Label, -1})
			}
		}
		for i, x := range b.Insts {
			if check[x.Dst] {
				defs[x.Dst] = append(defs[x.Dst], site{b.Label, i})
			}
		}
	}
	dom := reachableDominators(f)
	// Temporaries are single definitions; a pinned web keeps one store per
	// original definition. Every use must be dominated by a definition (for
	// a web: by at least one, as before the rewrite).
	for r := range check {
		if n := len(defs[r]); n == 0 || n != 1 && !res.Pinned[r] {
			return fmt.Errorf("spill rewrite: func @%s: %%r%d has %d definitions", f.Name, r, n)
		}
	}
	dominated := func(r Reg, b string, idx int) bool {
		for _, d := range defs[r] {
			if d.b == b && d.idx < idx || d.b != b && dom[b][d.b] {
				return true
			}
		}
		return false
	}
	for _, b := range f.Blocks {
		if !dom[b.Label][b.Label] {
			continue // unreachable
		}
		for i, x := range b.Insts {
			for _, r := range x.Uses() {
				if check[r] && !dominated(r, b.Label, i) {
					return fmt.Errorf("spill rewrite: func @%s block @%s: use of %%r%d not dominated by its definition", f.Name, b.Label, r)
				}
			}
		}
		if b.Term != nil {
			for _, r := range b.Term.termUses() {
				if check[r] && !dominated(r, b.Label, len(b.Insts)) {
					return fmt.Errorf("spill rewrite: func @%s block @%s: terminator use of %%r%d not dominated", f.Name, b.Label, r)
				}
			}
		}
	}
	return nil
}

// guard wraps a recolouring oracle so that pinned values stay in memory and
// temporaries stay out of it.
func (p *SpillPins) guard(next recolorOracle) recolorOracle {
	return func(r Reg, from, to PhysLoc, gain int) bool {
		if p.Mem[r] && to.Kind != LocMem || p.NoMem[r] && to.Kind == LocMem {
			return false
		}
		return next == nil || next(r, from, to, gain)
	}
}

// localReuse lets uses after a store in the same block read the stored
// temporary instead of reloading (MZ_W39_SPILLREUSE=0 disables).
var localReuse = os.Getenv("MZ_W39_SPILLREUSE") != "0"

// perUseReload reloads before every use instead of once per block
// (MZ_W39_SPILLPERUSE=1). Off: measured on the scene, per-use reloads cost
// more memory accesses than the registers they free are worth (v0 +9 %
// against per-block reloads with eviction).
var perUseReload = os.Getenv("MZ_W39_SPILLPERUSE") == "1"

// victimWeightRatio bounds the weighted uses of the neighbour spilled for a
// temporary that found no register, as a multiple of the temporary's own
// (MZ_W77_VICTIM; 0 = unbounded, the earlier rule). Unbounded, a preamble
// temporary next to a loop evicted the loop's carried values one round
// after another (the scene's add loop kept both accumulators in memory).
var victimWeightRatio = envInt("MZ_W77_VICTIM", 4)

// weightedUseCounts is the frequency-weighted number of defs and uses of
// every value (the node-cost multiplier of nodeCosts).
func weightedUseCounts(f *Func, weights map[string]int) map[Reg]int {
	out := map[Reg]int{}
	for _, b := range f.Blocks {
		w := 1
		if weights != nil && weights[b.Label] > 0 {
			w = weights[b.Label]
		}
		for _, p := range b.Params {
			out[p.Dst] += w
		}
		for _, x := range b.Insts {
			if x.Dst != NoReg {
				out[x.Dst] += w
			}
			for _, r := range x.Uses() {
				out[r] += w
			}
		}
		if b.Term != nil {
			for _, r := range b.Term.termUses() {
				out[r] += w
			}
		}
	}
	return out
}

// loopThroughCandidates returns values that are live through a natural loop
// whose register pressure exceeds the register file, but are neither read
// nor written inside it (W39 stage 3). Spilling them (store after the
// definition, reloads at the uses, all outside the loop) frees their
// registers for the loop's own values at the cost of memory accesses that
// run once per loop execution instead of once per iteration.
func loopThroughCandidates(f *Func, lr *LivenessResult, limit int) []Reg {
	info := collectRegInfo(f)
	params := map[Reg]bool{}
	for _, p := range f.Contract.Params {
		params[p.Reg] = true
	}
	index := map[string]int{}
	for i, b := range f.Blocks {
		index[b.Label] = i
	}
	seen := map[Reg]bool{}
	var out []Reg
	for _, loop := range loopBodies(f) {
		touched := map[Reg]bool{}
		pressure := 0
		for label := range loop {
			b := f.Blocks[index[label]]
			for _, p := range b.Params {
				touched[p.Dst] = true
			}
			for _, x := range b.Insts {
				touched[x.Dst] = true
				for _, r := range x.Uses() {
					touched[r] = true
				}
			}
			if b.Term != nil {
				for _, r := range b.Term.termUses() {
					touched[r] = true
				}
			}
			halves := 0
			lr.LiveIn[index[label]].Each(func(r Reg) {
				if ri, ok := info[r]; ok && ri.Ty != nil && ri.Ty.Width() <= 8 {
					halves++
				} else {
					halves += 2
				}
			})
			pressure = max(pressure, (halves+1)/2)
		}
		if pressure <= limit {
			continue
		}
		for label := range loop {
			lr.LiveIn[index[label]].Each(func(r Reg) {
				if !touched[r] && !seen[r] && !params[r] {
					seen[r] = true
					out = append(out, r)
				}
			})
		}
	}
	slices.Sort(out)
	return out
}

// loopBodies returns the block sets of f's natural loops (merged per header).
func loopBodies(f *Func) []map[string]bool {
	dom := reachableDominators(f)
	pred := map[string][]string{}
	for _, b := range f.Blocks {
		for _, s := range b.Successors() {
			pred[s] = append(pred[s], b.Label)
		}
	}
	bodies := map[string]map[string]bool{}
	var order []string
	for _, b := range f.Blocks {
		if !dom[b.Label][b.Label] {
			continue
		}
		for _, h := range b.Successors() {
			if !dom[b.Label][h] {
				continue
			}
			body := bodies[h]
			if body == nil {
				body = map[string]bool{h: true}
				bodies[h] = body
				order = append(order, h)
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
	out := make([]map[string]bool, 0, len(order))
	for _, h := range order {
		out = append(out, bodies[h])
	}
	return out
}

// hoistLoopReloads: reloads of spilled loop invariants move to the loop's
// preheader (MZ_W46_HOIST=0: off, for measurement).
var hoistLoopReloads = os.Getenv("MZ_W46_HOIST") != "0"

// hoistLimit is the register budget in byte halves (BC, DE, HL, IX, IY: 10)
// that live values at a loop header plus hoisted reloads may use
// (MZ_W46_HOISTLIM). Measured on a large eZ80 benchmark program (avg cycles/picture):
// 4: 2,774,475; 5: 2,773,771; 6: 2,757,936; 7, 8, none: 2,771,646.
var hoistLimit = func() int {
	if v, err := strconv.Atoi(os.Getenv("MZ_W46_HOISTLIM")); err == nil {
		return v
	}
	return 6
}()

// loopHeaderPressure estimates, per block, the byte halves held by values
// live into it that keep a register: not already in memory and not being
// spilled now.
func loopHeaderPressure(f *Func, spilled []Reg, memory map[Reg]bool) map[string]int {
	info := collectRegInfo(f)
	lr := ComputeLiveness(f)
	gone := map[Reg]bool{}
	for _, r := range spilled {
		gone[r] = true
	}
	out := map[string]int{}
	for i, b := range f.Blocks {
		n := 0
		lr.LiveIn[i].Each(func(r Reg) {
			if gone[r] || memory[r] {
				return
			}
			if ri, ok := info[r]; ok && ri.Ty != nil && ri.Ty.Width() <= 8 {
				n++
			} else {
				n += 2
			}
		})
		out[b.Label] = n
	}
	return out
}

// hoistLoops returns the outermost natural loops of f in which pinned value
// r (definitions ds, block-parameter definitions ps) is read but neither
// defined nor stored, that contain no call, inline asm or other opaque
// instruction, and whose preheader enters only the loop (an unconditional
// jump), so a reload at the preheader's end runs once per loop execution.
func hoistLoops(f *Func, ds []*Inst, ps []*Block, r Reg) []*NaturalLoop {
	var cands []*NaturalLoop
	for _, l := range AnalyzeNaturalLoops(f) {
		if l.Opaque || l.Entry == nil {
			continue
		}
		bad, used := false, false
		for _, b := range ps {
			if l.Blocks[b.Label] {
				bad = true
			}
		}
		for _, b := range f.Blocks {
			if !l.Blocks[b.Label] {
				continue
			}
			for _, x := range b.Insts {
				if slices.Contains(ds, x) || x.Dst == r {
					bad = true
				}
				if instUsesReg(x, r) {
					used = true
				}
			}
			if b.Term != nil && slices.Contains(b.Term.termUses(), r) {
				used = true
			}
		}
		if !bad && used {
			cands = append(cands, l)
		}
	}
	// Outermost first (innermost measured identical on a large eZ80 benchmark program).
	slices.SortFunc(cands, func(a, b *NaturalLoop) int { return len(b.Blocks) - len(a.Blocks) })
	var out []*NaturalLoop
	for _, l := range cands {
		overlap := false
		for _, o := range out {
			if o.Blocks[l.Header.Label] || l.Blocks[o.Header.Label] {
				overlap = true
			}
		}
		if !overlap {
			out = append(out, l)
		}
	}
	return out
}

// loopSplitLimit is the register-pair pressure above which loopThroughCandidates
// spills a loop's live-through values (MZ_W39_LOOPSPLIT; 0 = off).
var loopSplitLimit = func() int {
	if v, err := strconv.Atoi(os.Getenv("MZ_W39_LOOPSPLIT")); err == nil {
		return v
	}
	return 0
}()
