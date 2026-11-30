package mir2

// EliminateInvariantBlockParams removes block parameters that every incoming
// edge sets either to the parameter itself or to one value v that dominates
// the block, with at least one edge passing the parameter back: the trivial
// phi p = φ(v, p, …, p) of a loop invariant. The frontends pass every
// variable in scope around a loop, so a loop header carries the loop's
// invariants (the bound, a step) as parameters that the back edge passes
// back unchanged.
//
// Why it matters for allocation (W46): after PreallocCoalesce such a
// parameter is one web with its incoming value, and when that web gets a
// memory home the spill rewrite (spill_rewrite.go) stores the header
// parameter on every iteration and the back edge reloads it, although the
// value never changes. As a plain value defined before the loop it is
// stored once after its definition and only read inside the loop.
//
// Exact for every input: on every path into the block the parameter holds
// v (by induction over the edges). v must dominate the block so that its
// uses stay dominated after renaming; types must be identical (an edge may
// otherwise convert). Blocks entered by DJNZ (an implicit counter
// argument) and the entry block are left alone. Returns the number of
// parameters removed.
func EliminateInvariantBlockParams(f *Func) int {
	if f == nil || len(f.Blocks) < 2 {
		return 0
	}
	removed := 0
	for round := 0; round < 4*len(f.Blocks)+8; round++ {
		n := eliminateInvariantBlockParamsRound(f)
		if n == 0 {
			break
		}
		removed += n
	}
	return removed
}

func eliminateInvariantBlockParamsRound(f *Func) int {
	dom := reachableDominators(f)
	info := collectRegInfo(f)
	defBlock := map[Reg]string{}
	params := map[Reg]bool{}
	for _, p := range f.Contract.Params {
		params[p.Reg] = true
	}
	for _, b := range f.Blocks {
		for _, p := range b.Params {
			defBlock[p.Dst] = b.Label
		}
		for _, x := range b.Insts {
			if x.Dst != NoReg {
				defBlock[x.Dst] = b.Label
			}
			for _, r := range x.ExtraRets {
				defBlock[r] = b.Label
			}
			if x.Asm != nil {
				for _, r := range x.Asm.Outs {
					defBlock[r] = b.Label
				}
			}
		}
	}
	djnzTarget := map[string]bool{}
	for _, b := range f.Blocks {
		if t, ok := b.Term.(*TermDJNZ); ok {
			djnzTarget[t.Body] = true
			djnzTarget[t.Exit] = true
		}
	}
	removed := 0
	for bi, b := range f.Blocks {
		if bi == 0 || len(b.Params) == 0 || djnzTarget[b.Label] || dom[b.Label] == nil {
			continue
		}
		// Incoming arguments per parameter position, over every edge.
		incoming := make([][]Reg, len(b.Params))
		ok := true
		for _, pred := range f.Blocks {
			if pred.Term == nil {
				continue
			}
			pred.Term.ForEachEdge(func(target string, args []Reg, _ int) {
				if target != b.Label {
					return
				}
				if len(args) != len(b.Params) {
					ok = false
					return
				}
				for i, a := range args {
					incoming[i] = append(incoming[i], a)
				}
			})
		}
		if !ok {
			continue
		}
		keep := make([]bool, len(b.Params))
		rename := map[Reg]Reg{}
		any := false
		for i, p := range b.Params {
			keep[i] = true
			v := NoReg
			single := len(incoming[i]) > 0
			self := false
			for _, a := range incoming[i] {
				if a == p.Dst {
					self = true
					continue
				}
				if v == NoReg {
					v = a
				} else if a != v {
					single = false
				}
			}
			// Only φ(v, p, …): a parameter fed by one edge (a loop exit
			// receiving the header's values) is a live-range split the
			// allocator uses — removing it made proj hold x1/y2 through the
			// loop in memory.
			if !single || v == NoReg || !self {
				continue
			}
			vi, okv := info[v]
			if !okv || vi.Ty != p.Ty {
				continue
			}
			if !params[v] {
				d, okd := defBlock[v]
				if !okd || d == b.Label || !dom[b.Label][d] {
					continue
				}
			}
			keep[i] = false
			rename[p.Dst] = v
			any = true
		}
		if !any {
			continue
		}
		var newParams []BlockParam
		for i, p := range b.Params {
			if keep[i] {
				newParams = append(newParams, p)
			}
		}
		b.Params = newParams
		for _, pred := range f.Blocks {
			if pred.Term != nil {
				compactEdgeArgs(pred.Term, b.Label, keep)
			}
		}
		for p, v := range rename {
			renameUsesInFunc(f, p, v)
			removed++
		}
		// Later blocks in this round see stale dominance/def facts only for
		// renamed registers, which no longer occur; recompute next round.
		return removed
	}
	return removed
}
