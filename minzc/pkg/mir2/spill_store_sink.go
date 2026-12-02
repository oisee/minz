package mir2

import (
	"fmt"
	"maps"
	"os"
	"slices"
)

// Spill stores where the value changes (W83).
//
// RewriteSpills stores a pinned value after every definition, and a block
// parameter of its web is a definition at the block's entry. A loop-carried
// value whose home is memory (typically because the loop calls a function
// that writes every register) is therefore stored at the loop header on
// every iteration — and again at each inner join — also on the paths that
// only pass the old value along (a reload of the same cell).
//
// sinkSpillStores removes such stores. A forward must-analysis tracks, at
// every point, which registers hold the value the cell r holds:
//
//   - r = move t (a store) leaves exactly {t};
//   - t = move r (a reload) adds t;
//   - any other definition of a register removes it;
//   - at a block entry the sets of the incoming edges meet (intersection);
//     a block parameter joins when its argument is in the set at the end of
//     every predecessor (the parameter is the argument's value on entry).
//
// The cell is private to the function (a call that may re-enter it
// snapshots and restores the cell, callerSaveSpillHomes, keyed by the
// liveness of r, which this rewrite keeps exact), so nothing else writes
// it. A store whose source is already in the set is redundant and goes. A
// store of a block parameter at the entry of block B that is not redundant
// moves to the edges whose argument is not already in the cell, when every
// such edge comes from a predecessor whose only successor is B: the store
// is placed at the end of that predecessor, where it writes the value the
// parameter takes on entry. Edges partition B's executions, so the dynamic
// number of stores never grows; the move is made only when some edge needs
// no store or a single edge does (no static growth).
//
// Every reload of r must stay dominated by a store (VerifySpillRewrite); a
// plan that breaks that is not applied. Registers are never renamed: a
// removed store's source keeps its own uses.

var spillStoreSink = os.Getenv("MZ_W83_STORESINK") != "0"

// spillStoreSinkDebug prints the changes per function (measurement aid).
var spillStoreSinkDebug = os.Getenv("MZ_W83_STORESINK_DEBUG") == "1"

// spillEq is a set of registers equal to the cell; top is the universe
// (an edge not yet reached by the analysis).
type spillEq struct {
	top bool
	m   map[Reg]bool
}

func (s spillEq) has(r Reg) bool { return s.top || s.m[r] }

func spillEqMeet(a, b spillEq) spillEq {
	switch {
	case a.top:
		return b
	case b.top:
		return a
	}
	out := spillEq{m: map[Reg]bool{}}
	for r := range a.m {
		if b.m[r] {
			out.m[r] = true
		}
	}
	return out
}

func spillEqEqual(a, b spillEq) bool {
	if a.top || b.top {
		return a.top == b.top
	}
	if len(a.m) != len(b.m) {
		return false
	}
	for r := range a.m {
		if !b.m[r] {
			return false
		}
	}
	return true
}

func isSpillStoreOf(x *Inst, r Reg) bool {
	return x.Op == OpMove && x.Dst == r && x.Src[0] != NoReg && x.Src[0] != r
}

func isSpillReloadOf(x *Inst, r Reg) bool {
	return x.Op == OpMove && x.Src[0] == r && x.Dst != NoReg && x.Dst != r
}

// spillEqTransfer applies x to s (s is not top).
func spillEqTransfer(s spillEq, x *Inst, r Reg) spillEq {
	switch {
	case isSpillStoreOf(x, r):
		return spillEq{m: map[Reg]bool{x.Src[0]: true}}
	case x.Dst == r || slices.Contains(x.ExtraRets, r):
		return spillEq{m: map[Reg]bool{}} // the cell changes some other way
	case x.Dst != NoReg || len(x.ExtraRets) != 0:
		out := spillEq{m: make(map[Reg]bool, len(s.m)+1)}
		for k := range s.m {
			if k != x.Dst && !slices.Contains(x.ExtraRets, k) {
				out.m[k] = true
			}
		}
		if isSpillReloadOf(x, r) {
			out.m[x.Dst] = true
		}
		return out
	}
	return s
}

type spillEdge struct {
	pred *Block
	args []Reg
	off  int
}

// spillEqSolve returns the set at the entry and exit of every block.
func spillEqSolve(f *Func, r Reg, preds map[string][]spillEdge) (in, out map[string]spillEq) {
	in, out = map[string]spillEq{}, map[string]spillEq{}
	for _, b := range f.Blocks {
		in[b.Label] = spillEq{top: true}
		out[b.Label] = spillEq{top: true}
	}
	entry := f.Blocks[0].Label
	for changed, rounds := true, 0; changed && rounds < 4*len(f.Blocks)+8; rounds++ {
		changed = false
		for _, b := range f.Blocks {
			var s spillEq
			if b.Label == entry {
				s = spillEq{m: map[Reg]bool{}}
			} else {
				s = spillEq{top: true}
				for _, e := range preds[b.Label] {
					o := out[e.pred.Label]
					if o.top {
						continue
					}
					t := spillEq{m: make(map[Reg]bool, len(o.m))}
					for k := range o.m {
						t.m[k] = true
					}
					for i, p := range b.Params {
						delete(t.m, p.Dst)
						if j := i - e.off; j >= 0 && j < len(e.args) && o.m[e.args[j]] {
							t.m[p.Dst] = true
						}
					}
					s = spillEqMeet(s, t)
				}
			}
			if !spillEqEqual(s, in[b.Label]) {
				in[b.Label] = s
				changed = true
			}
			if !s.top {
				for _, x := range b.Insts {
					s = spillEqTransfer(s, x, r)
				}
			}
			if !spillEqEqual(s, out[b.Label]) {
				out[b.Label] = s
				changed = true
			}
		}
	}
	return in, out
}

func spillPreds(f *Func) map[string][]spillEdge {
	preds := map[string][]spillEdge{}
	for _, b := range f.Blocks {
		if b.Term == nil {
			continue
		}
		b.Term.ForEachEdge(func(target string, args []Reg, off int) {
			preds[target] = append(preds[target], spillEdge{pred: b, args: args, off: off})
		})
		// Successors without arguments are edges too.
		for _, s := range b.Term.Successors() {
			found := false
			for _, e := range preds[s] {
				if e.pred == b {
					found = true
					break
				}
			}
			if !found {
				preds[s] = append(preds[s], spillEdge{pred: b})
			}
		}
	}
	return preds
}

// sinkSpillStores removes redundant stores of the pinned value r and moves
// block-parameter stores to the edges that change the value (see above).
// It returns the number of changes applied.
func sinkSpillStores(f *Func, r Reg) int {
	if !spillStoreSink || len(f.Blocks) == 0 {
		return 0
	}
	applied := 0
	tried := map[*Inst]bool{} // stores whose removal broke dominance
	for iter := 0; iter < 32; iter++ {
		preds := spillPreds(f)
		in, out := spillEqSolve(f, r, preds)
		var lv *LivenessResult // computed when an edge store is considered
		type insert struct {
			pred *Block
			src  Reg
		}
		var plan []insert
		var drop *Inst
		var dropBlock *Block
	search:
		for _, b := range f.Blocks {
			s := in[b.Label]
			if s.top {
				continue // unreachable
			}
			for _, x := range b.Insts {
				if isSpillStoreOf(x, r) && !tried[x] {
					if s.has(x.Src[0]) {
						drop, dropBlock = x, b
						break search
					}
					// A store of one of b's parameters: try its edges.
					pi := slices.IndexFunc(b.Params, func(p BlockParam) bool { return p.Dst == x.Src[0] })
					// Nothing before it in b may read or write the cell: the
					// edge store would change what that reads. (A store of b's
					// parameter can follow another store of the cell: an edge
					// store this pass placed at the end of b for a successor.)
					first := true
					for _, y := range b.Insts {
						if y == x {
							break
						}
						if instUsesReg(y, r) || y.Dst == r {
							first = false
						}
					}
					if pi >= 0 && first && b != f.Blocks[0] {
						var need []insert
						ok, free := true, false
						for _, e := range preds[b.Label] {
							j := pi - e.off
							if j < 0 || j >= len(e.args) {
								ok = false
								break
							}
							if o := out[e.pred.Label]; o.has(e.args[j]) {
								free = true
								continue
							}
							if lv == nil {
								lv = ComputeLiveness(f)
							}
							if _, jmp := e.pred.Term.(*TermJmp); !jmp || spillTiedLiveAtEnd(f, r, e.pred, lv) {
								ok = false
								break
							}
							need = append(need, insert{e.pred, e.args[j]})
						}
						if ok && (free || len(need) <= 1) && len(preds[b.Label]) > 0 {
							plan, drop, dropBlock = need, x, b
							break search
						}
					}
				}
				s = spillEqTransfer(s, x, r)
			}
		}
		if drop == nil {
			break
		}
		// Apply on copies first; keep the plan only if every reload of r is
		// still dominated by a store.
		saved := map[*Block][]*Inst{}
		save := func(b *Block) {
			if _, ok := saved[b]; !ok {
				saved[b] = slices.Clone(b.Insts)
			}
		}
		save(dropBlock)
		dropBlock.Insts = slices.DeleteFunc(dropBlock.Insts, func(x *Inst) bool { return x == drop })
		for _, p := range plan {
			save(p.pred)
			st := &Inst{Op: OpMove, Dst: r, Ty: drop.Ty, Cls: drop.Cls}
			st.Src[0] = p.src
			p.pred.Insts = append(p.pred.Insts, st)
		}
		if !spillReloadsDominated(f, r) {
			for b, insts := range saved {
				b.Insts = insts
			}
			tried[drop] = true
			continue
		}
		applied++
	}
	return applied
}

// sinkPinnedStores runs sinkSpillStores for every value res pinned, then
// drops the block parameters that lost their last use and forgets the
// temporaries that lost their definition.
func sinkPinnedStores(f *Func, res *SpillRewriteResult) {
	n := 0
	for _, r := range slices.Sorted(maps.Keys(res.Pinned)) {
		n += sinkSpillStores(f, r)
	}
	if spillStoreSinkDebug {
		fmt.Fprintf(os.Stderr, "STORESINK %s: %d\n", f.Name, n)
	}
	if n == 0 {
		return
	}
	DeadBlockArgElim(f)
	defined := map[Reg]bool{}
	for _, b := range f.Blocks {
		for _, p := range b.Params {
			defined[p.Dst] = true
		}
		for _, x := range b.Insts {
			if x.Dst != NoReg {
				defined[x.Dst] = true
			}
		}
	}
	for t := range res.Temps {
		if !defined[t] {
			delete(res.Temps, t)
			delete(res.Origin, t)
			delete(res.Hoisted, t)
		}
	}
}

// spillTiedLiveAtEnd reports a register tied to the cell r (a reload of r
// or the source of a store to r, spillTempOf) that is live at the end of b:
// read by its terminator or live into a successor. foldSpilledTemps may
// later keep such a register in the cell itself (a reload temporary reads
// the cell at its uses, a stored temporary is written there directly), so a
// store placed at the end of b would overwrite a value still to be read.
// The stored argument itself is read by the terminator, so a tied
// argument is refused here too. (Seed 206 of TestEZ80LoopStateAcrossCalls
// was the reload case; a block parameter stored to r and passed on by the
// jump was the store-source case, wrong code from #384.)
func spillTiedLiveAtEnd(f *Func, r Reg, b *Block, lv *LivenessResult) bool {
	idx := slices.Index(f.Blocks, b)
	if idx < 0 || b.Term == nil {
		return true
	}
	live := map[Reg]bool{}
	for _, u := range b.Term.termUses() {
		live[u] = true
	}
	lv.LiveOut[idx].Each(func(x Reg) { live[x] = true })
	for x := range live {
		if x != r && spillTempOf(f, r, x) {
			return true
		}
	}
	return false
}

// spillTempOf reports a register that the rewrite tied to the cell r: a
// reload of r or the source of a store to r. foldSpilledTemps may later
// read or write the cell in its place, so a store of it placed elsewhere
// would no longer store the value it held.
func spillTempOf(f *Func, r, a Reg) bool {
	for _, b := range f.Blocks {
		for _, x := range b.Insts {
			if isSpillReloadOf(x, r) && x.Dst == a || isSpillStoreOf(x, r) && x.Src[0] == a {
				return true
			}
		}
	}
	return false
}

// spillReloadsDominated: every reload of r is dominated by a store of r (a
// store earlier in its block, or one in a dominating block), and r keeps
// at least one store.
func spillReloadsDominated(f *Func, r Reg) bool {
	dom := reachableDominators(f)
	storeBlocks := map[string]bool{}
	for _, b := range f.Blocks {
		for _, x := range b.Insts {
			if isSpillStoreOf(x, r) {
				storeBlocks[b.Label] = true
			}
		}
	}
	if len(storeBlocks) == 0 {
		return false
	}
	for _, b := range f.Blocks {
		if !dom[b.Label][b.Label] {
			continue // unreachable
		}
		seen := false
		dominated := false
		for d := range storeBlocks {
			if d != b.Label && dom[b.Label][d] {
				dominated = true
				break
			}
		}
		for _, x := range b.Insts {
			if isSpillStoreOf(x, r) {
				seen = true
				continue
			}
			if instUsesReg(x, r) && !seen && !dominated {
				return false
			}
		}
		if b.Term != nil && slices.Contains(b.Term.termUses(), r) && !seen && !dominated {
			return false
		}
	}
	return true
}
