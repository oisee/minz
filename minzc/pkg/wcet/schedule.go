package wcet

import (
	"fmt"
	"math/bits"
	"sort"
	"strings"

	"github.com/minz/minzc/pkg/z80effects"
)

// The weaver's scheduler (docs/Exact_Time.md, ADR 0061 stage 2a).
//
// A region body is a sequence of units: single instructions, or atomic
// pieces already balanced by stage 1 (a diamond with min = max). Each unit
// has a fixed cost and effects; dependencies keep every pair of units whose
// order matters in source order. Some units hold the anchor of a timed
// statement, whose start must fall in a window [lo, hi] measured from the
// start of the body. Between units the scheduler may put fillers of g T,
// g = 0 or g >= 4 when a safe filler of g T exists there.
//
// Fillers go immediately before a unit that holds an anchor (to move it into
// its window) and into the tail (to bring the body to its target length):
// the time before an anchor is the cost of the units placed before it plus
// the idle time, wherever that idle time sits, so one gap per anchor is as
// general as several, and one large gap is the easiest to fill.
//
// The search is exact: a depth-first branch and bound over (time, set of
// placed units) whose first descent is list scheduling in source order. It
// minimises the idle time before the last anchor (the background work
// placed early), ties broken by source order, and memoises states by
// (time, placed set). When no schedule exists, it reports a small set of
// conflicting constraints.

// memRef is one memory access of a unit: [lo, hi) when the address is a
// known constant, lo < 0 when unknown.
type memRef struct {
	write  bool
	lo, hi int
}

// schedUnit is one unit of a region body.
type schedUnit struct {
	cost          int64
	reads, writes z80effects.Registers
	// defs are the registers every path through the unit writes in full.
	defs    z80effects.Registers
	mem     []memRef
	port    bool // IN/OUT family: kept in order with every other port access
	barrier bool // calls, unknown instructions, interrupt state: kept in place
	anchor  int  // index of the timed statement it anchors, -1 for none
	off     int64
	name    string // for messages: "OUT ($FE),A at f+12"
}

// timedOp is a timed statement: its anchor must start in [lo, hi] and,
// when hasRef (@after), rlo..rhi T after the anchor of timed[ref].
type timedOp struct {
	lo, hi int64
	pos    string // "file:line"
	text   string // the anchor instruction
	// ref is the timed statement this one follows (@after) when hasRef;
	// rlo..rhi is the distance between the two anchors (>= 0, so ref is
	// always placed first), refName its @mark.
	hasRef   bool
	ref      int
	rlo, rhi int64
	refName  string
}

// schedProblem is one region to weave.
type schedProblem struct {
	units  []schedUnit
	timed  []timedOp
	target int64 // the body's exact length, or -1 when any length will do
	// liveOut is live after the body.
	liveOut z80effects.Registers
	// fill reports whether a safe filler of t T exists in context c.
	fill func(t int64, c FillContext) bool
	// flags is the known-flag state after unit i runs from state in; nil
	// knows nothing. A filler forgets every flag.
	flags func(i int, in flagState) flagState
	// limit caps the search steps (0: the default).
	limit int
	// resumeT and resumeCall: fillers may resume a background job.
	resumeT    int64
	resumeCall string
}

// schedResult is a schedule: order[k] is the unit at position k, gap[k] the
// filler before it; gap[len(order)] is the filler after the last unit.
type schedResult struct {
	order []int
	gap   []int64
	idle  int64 // filler T before the last anchor
	start []int64
}

const maxSchedUnits = 256

type unitSet [maxSchedUnits / 64]uint64

func (s *unitSet) add(i int)     { s[i>>6] |= 1 << (i & 63) }
func (s unitSet) has(i int) bool { return s[i>>6]&(1<<(i&63)) != 0 }
func (s unitSet) and(o unitSet) unitSet {
	for i := range s {
		s[i] &= o[i]
	}
	return s
}
func (s unitSet) andNot(o unitSet) unitSet {
	for i := range s {
		s[i] &^= o[i]
	}
	return s
}
func (s unitSet) subsetOf(o unitSet) bool {
	for i := range s {
		if s[i]&^o[i] != 0 {
			return false
		}
	}
	return true
}
func (s unitSet) count() int {
	n := 0
	for _, w := range s {
		n += bits.OnesCount64(w)
	}
	return n
}
func (s unitSet) each(fn func(int)) {
	for w, x := range s {
		for x != 0 {
			b := bits.TrailingZeros64(x)
			fn(w*64 + b)
			x &^= 1 << b
		}
	}
}

// depends reports whether unit j (later in source order) must stay after
// unit i.
func depends(i, j *schedUnit) bool {
	if i.barrier || j.barrier {
		return true
	}
	if i.writes&(j.reads|j.writes) != 0 || i.reads&j.writes != 0 {
		return true
	}
	if i.port && j.port {
		return true
	}
	for _, a := range i.mem {
		for _, b := range j.mem {
			if !a.write && !b.write {
				continue
			}
			if a.lo < 0 || b.lo < 0 || a.lo < b.hi && b.lo < a.hi {
				return true
			}
		}
	}
	return false
}

type scheduler struct {
	p     *schedProblem
	n     int
	pred  []unitSet // direct predecessors
	anc   []unitSet // all predecessors
	desc  []unitSet // all successors
	all   unitSet
	steps int
	limit int
	fills map[fillKey]bool
	memo  map[memoKey]int64

	best    int64
	bestSeq []placement
	seq     []placement
	aborted bool

	// anchorUnit[k] is the unit of timed statement k; starts[k] its start
	// once placed.
	anchorUnit []int
	starts     []int64
	hasRel     bool
}

type placement struct {
	unit int
	gap  int64
}

type fillKey struct {
	t int64
	c FillContext
}

type memoKey struct {
	t      int64
	placed unitSet
	fs     flagState
	// rel holds the start of every placed anchor that an unplaced @after
	// statement follows: the rest of the search depends on it.
	rel string
}

const noSchedule = int64(1) << 60

func newScheduler(p *schedProblem) (*scheduler, error) {
	n := len(p.units)
	if n > maxSchedUnits {
		return nil, fmt.Errorf("the body has %d units; the weaver handles at most %d", n, maxSchedUnits)
	}
	s := &scheduler{p: p, n: n, pred: make([]unitSet, n), anc: make([]unitSet, n), desc: make([]unitSet, n), fills: map[fillKey]bool{}, memo: map[memoKey]int64{}, limit: p.limit}
	if s.limit == 0 {
		s.limit = 2000000
	}
	s.anchorUnit = make([]int, len(p.timed))
	s.starts = make([]int64, len(p.timed))
	for k := range s.anchorUnit {
		s.anchorUnit[k] = -1
	}
	for i, u := range p.units {
		if u.anchor >= 0 {
			s.anchorUnit[u.anchor] = i
		}
	}
	for k, w := range p.timed {
		if w.hasRef {
			s.hasRel = true
			if s.anchorUnit[k] < 0 || s.anchorUnit[w.ref] < 0 {
				return nil, fmt.Errorf("%s: the anchor of a timed statement is missing", w.pos)
			}
		}
	}
	for j := 0; j < n; j++ {
		s.all.add(j)
		for i := 0; i < j; i++ {
			if depends(&p.units[i], &p.units[j]) {
				s.pred[j].add(i)
			}
		}
	}
	for j := 0; j < n; j++ {
		a := s.pred[j]
		s.pred[j].each(func(i int) {
			for w := range a {
				a[w] |= s.anc[i][w]
			}
		})
		s.anc[j] = a
		a.each(func(i int) { s.desc[i].add(j) })
	}
	return s, nil
}

func (s *scheduler) costOf(set unitSet) int64 {
	var c int64
	set.each(func(i int) { c += s.p.units[i].cost })
	return c
}

// liveAt is live before the units not in placed run, in any order of them
// the dependencies allow: a register an unplaced unit reads unless an
// unplaced unit before it (an ancestor) writes it in full first, and a
// register live after the body unless an unplaced unit writes it in full.
// Dependencies keep every read after the write it reads, so the value a
// reader sees is the current one exactly when no such ancestor exists.
func (s *scheduler) liveAt(placed unitSet) z80effects.Registers {
	rest := s.all.andNot(placed)
	var written z80effects.Registers
	rest.each(func(i int) { written |= s.p.units[i].defs })
	live := s.p.liveOut &^ written
	rest.each(func(i int) {
		u := &s.p.units[i]
		var before z80effects.Registers
		s.anc[i].and(rest).each(func(j int) { before |= s.p.units[j].defs })
		live |= u.reads &^ before
	})
	return live
}

// context is the filler context before the units not in placed, with the
// known flags fs.
func (s *scheduler) context(placed unitSet, fs flagState) FillContext {
	return FillContext{Live: s.liveAt(placed), KnownMask: fs.mask, KnownVal: fs.val, ResumeT: s.p.resumeT, ResumeCall: s.p.resumeCall}
}

func (s *scheduler) canFill(t int64, c FillContext) bool {
	if t == 0 {
		return true
	}
	if t < 4 {
		return false
	}
	k := fillKey{t, c}
	if v, ok := s.fills[k]; ok {
		return v
	}
	v := s.p.fill(t, c)
	s.fills[k] = v
	return v
}

// window is the window of timed statement k given the anchors placed so
// far; ok is false while the statement it follows (@after) is not placed.
func (s *scheduler) window(k int, placed unitSet) (lo, hi int64, ok bool) {
	w := &s.p.timed[k]
	lo, hi = w.lo, w.hi
	if !w.hasRef {
		return lo, hi, true
	}
	if !placed.has(s.anchorUnit[w.ref]) {
		return lo, hi, false
	}
	st := s.starts[w.ref]
	return max(lo, st+w.rlo), min(hi, st+w.rhi), true
}

// relKey encodes the starts that the rest of the search depends on.
func (s *scheduler) relKey(placed unitSet) string {
	if !s.hasRel {
		return ""
	}
	var b []byte
	for k, w := range s.p.timed {
		if !w.hasRef || placed.has(s.anchorUnit[k]) || !placed.has(s.anchorUnit[w.ref]) {
			continue
		}
		v := s.starts[w.ref]
		b = append(b, byte(k), byte(v), byte(v>>8), byte(v>>16), byte(v>>24), byte(v>>32))
	}
	return string(b)
}

// after is the flag state once unit i has run from in.
func (s *scheduler) after(i int, in flagState) flagState {
	if s.p.flags == nil {
		return flagState{}
	}
	return s.p.flags(i, in)
}

// solve finds the best schedule, or nil.
func (s *scheduler) solve() *schedResult {
	s.best = noSchedule
	anchors := 0
	for _, u := range s.p.units {
		if u.anchor >= 0 {
			anchors++
		}
	}
	s.dfs(0, unitSet{}, 0, anchors, flagState{})
	if s.bestSeq == nil {
		return nil
	}
	r := &schedResult{idle: s.best, gap: make([]int64, s.n+1)}
	var t int64
	for k, pl := range s.bestSeq {
		if k == s.n {
			r.gap[s.n] = pl.gap
			break
		}
		r.order = append(r.order, pl.unit)
		r.gap[k] = pl.gap
		t += pl.gap
		r.start = append(r.start, t)
		t += s.p.units[pl.unit].cost
	}
	return r
}

func (s *scheduler) dfs(t int64, placed unitSet, idle int64, anchorsLeft int, fs flagState) {
	if s.aborted {
		return
	}
	s.steps++
	if s.steps > s.limit {
		s.aborted = true
		return
	}
	rest := s.all.andNot(placed)
	remaining := s.costOf(rest)
	if s.p.target >= 0 && t+remaining > s.p.target {
		return
	}
	if anchorsLeft == 0 {
		if idle < s.best && s.finish(t, placed, fs) {
			s.best = idle
		}
		return
	}
	// Bounds from every anchor still to place.
	var need int64
	for i := 0; i < s.n; i++ {
		u := &s.p.units[i]
		if u.anchor < 0 || placed.has(i) {
			continue
		}
		wlo, whi, _ := s.window(u.anchor, placed)
		if wlo > whi {
			return
		}
		before := s.costOf(s.anc[i].and(rest))
		if t+before+u.off > whi {
			return
		}
		// Units that may still go before it: all but itself and its
		// successors.
		may := rest.andNot(s.desc[i])
		var mayCost int64
		may.each(func(j int) {
			if j != i {
				mayCost += s.p.units[j].cost
			}
		})
		if lb := wlo - u.off - t - mayCost; lb > need {
			need = lb
		}
	}
	if idle+need >= s.best {
		return
	}
	key := memoKey{t, placed, fs, s.relKey(placed)}
	budget := s.best - idle
	if v, ok := s.memo[key]; ok && v >= budget {
		return
	}
	for i := 0; i < s.n; i++ {
		if placed.has(i) || !s.pred[i].subsetOf(placed) {
			continue
		}
		u := &s.p.units[i]
		next := placed
		next.add(i)
		if u.anchor < 0 {
			s.seq = append(s.seq, placement{unit: i})
			s.dfs(t+u.cost, next, idle, anchorsLeft, s.after(i, fs))
			s.seq = s.seq[:len(s.seq)-1]
			continue
		}
		wlo, whi, ready := s.window(u.anchor, placed)
		if !ready {
			continue // after the statement it follows
		}
		ctx := s.context(placed, fs)
		for g := max(0, wlo-u.off-t); t+g+u.off <= whi; g++ {
			if idle+g >= s.best || s.p.target >= 0 && t+g+remaining > s.p.target {
				break
			}
			if !s.canFill(g, ctx) {
				continue
			}
			in := fs
			if g > 0 {
				in = flagState{}
			}
			s.seq = append(s.seq, placement{unit: i, gap: g})
			s.starts[u.anchor] = t + g + u.off
			s.dfs(t+g+u.cost, next, idle+g, anchorsLeft-1, s.after(i, in))
			s.seq = s.seq[:len(s.seq)-1]
		}
	}
	if v := s.best - idle; v > s.memo[key] {
		s.memo[key] = v
	}
}

// finish places the units left after the last anchor in source order and
// fills the tail. It records the schedule when it succeeds.
func (s *scheduler) finish(t int64, placed unitSet, fs flagState) bool {
	var tail []int
	cur := placed
	for len(tail) < s.n-placed.count() {
		for i := 0; i < s.n; i++ {
			if !cur.has(i) && s.pred[i].subsetOf(cur) {
				tail = append(tail, i)
				cur.add(i)
				break
			}
		}
	}
	end := t + s.costOf(s.all.andNot(placed))
	g := int64(0)
	if s.p.target >= 0 {
		g = s.p.target - end
	}
	// The tail filler goes at the end, or before one of the tail units.
	at := -1
	if g == 0 {
		at = len(tail)
	} else {
		states := []flagState{fs}
		for _, i := range tail {
			states = append(states, s.after(i, states[len(states)-1]))
		}
		for k := len(tail); k >= 0; k-- {
			before := placed
			for _, i := range tail[:k] {
				before.add(i)
			}
			if s.canFill(g, s.context(before, states[k])) {
				at = k
				break
			}
		}
	}
	if at < 0 {
		return false
	}
	seq := append([]placement(nil), s.seq...)
	for k, i := range tail {
		pl := placement{unit: i}
		if k == at {
			pl.gap = g
		}
		seq = append(seq, pl)
	}
	end2 := placement{unit: -1}
	if at == len(tail) {
		end2.gap = g
	}
	s.bestSeq = append(seq, end2)
	return true
}

// explain describes why no schedule exists: single timed statements whose
// window misses what their dependencies allow, pairs that cannot be far
// enough apart, else every window with its reachable range.
func (s *scheduler) explain() string {
	if s.aborted {
		return fmt.Sprintf("the search gave up after %d steps without a schedule", s.limit)
	}
	type info struct {
		unit             int
		earliest, latest int64
	}
	var all []info
	for i := 0; i < s.n; i++ {
		u := &s.p.units[i]
		if u.anchor < 0 {
			continue
		}
		e := s.costOf(s.anc[i]) + u.off
		l := int64(-1)
		if s.p.target >= 0 {
			l = s.p.target - s.costOf(s.desc[i]) - u.cost + u.off
		}
		all = append(all, info{i, e, l})
	}
	sort.Slice(all, func(a, b int) bool { return all[a].earliest < all[b].earliest })
	window := func(w timedOp) string {
		return describeTimed(w.lo, w.hi, w.refName, w.rlo, w.rhi)
	}
	reach := func(x info) string {
		if x.latest < 0 {
			return fmt.Sprintf("%d T or later", x.earliest)
		}
		return fmt.Sprintf("%d..%d T", x.earliest, x.latest)
	}
	out := s.explainAfter()
	if len(out) > 0 {
		return strings.Join(out, "; ")
	}
	for _, x := range all {
		u := &s.p.units[x.unit]
		w := s.p.timed[u.anchor]
		if w.hi < x.earliest || x.latest >= 0 && w.lo > x.latest {
			out = append(out, fmt.Sprintf("%s %s: its anchor %s can start at %s given its dependencies (%d T of work must run before it)", w.pos, window(w), u.name, reach(x), s.costOf(s.anc[x.unit])))
		}
	}
	if len(out) > 0 {
		return strings.Join(out, "; ")
	}
	for a := range all {
		for b := range all {
			i, j := all[a].unit, all[b].unit
			if !s.anc[j].has(i) {
				continue
			}
			ui, uj := &s.p.units[i], &s.p.units[j]
			between := s.desc[i].and(s.anc[j])
			d := ui.cost - ui.off + s.costOf(between) + uj.off
			wi, wj := s.p.timed[ui.anchor], s.p.timed[uj.anchor]
			if wj.hi-wi.lo < d {
				out = append(out, fmt.Sprintf("%s %s and %s %s: the second anchor (%s) must follow the first (%s) by at least %d T, the windows allow at most %d T", wi.pos, window(wi), wj.pos, window(wj), uj.name, ui.name, d, wj.hi-wi.lo))
			}
		}
	}
	if len(out) > 0 {
		return strings.Join(out, "; ")
	}
	for _, x := range all {
		u := &s.p.units[x.unit]
		w := s.p.timed[u.anchor]
		out = append(out, fmt.Sprintf("%s %s (anchor %s, reachable %s)", w.pos, window(w), u.name, reach(x)))
	}
	return "no order of the body and safe fillers puts every anchor in its window (a gap of 1-3 T has no filler; odd gaps need a free register or flag): " + strings.Join(out, "; ")
}

// explainAfter checks each @after relation alone: the distance between the
// two anchors that their dependencies and absolute windows allow against
// the distance asked for.
func (s *scheduler) explainAfter() []string {
	const far = int64(1) << 62
	earliest := func(i int) int64 { return s.costOf(s.anc[i]) + s.p.units[i].off }
	latest := func(i int) int64 {
		if s.p.target < 0 {
			return far
		}
		u := &s.p.units[i]
		return s.p.target - s.costOf(s.desc[i]) - u.cost + u.off
	}
	var out []string
	for k, w := range s.p.timed {
		if !w.hasRef {
			continue
		}
		i, r := s.anchorUnit[k], s.anchorUnit[w.ref]
		ref := s.p.timed[w.ref]
		ui, ur := &s.p.units[i], &s.p.units[r]
		asked := fmt.Sprintf("%d T", w.rlo)
		if w.rlo != w.rhi {
			asked = fmt.Sprintf("%d..%d T", w.rlo, w.rhi)
		}
		head := fmt.Sprintf("%s %s: its anchor %s must start %s after the anchor %s of %s", w.pos, describeTimed(w.lo, w.hi, w.refName, w.rlo, w.rhi), ui.name, asked, ur.name, ref.pos)
		if s.anc[r].has(i) {
			out = append(out, head+", but the statement it follows depends on it (runs after it)")
			continue
		}
		dmin := ur.cost - ur.off + ui.off
		if s.anc[i].has(r) {
			dmin += s.costOf(s.desc[r].and(s.anc[i]))
		}
		ei, li := max(earliest(i), w.lo), min(latest(i), w.hi)
		er, lr := max(earliest(r), ref.lo), min(latest(r), ref.hi)
		dmin = max(dmin, ei-lr)
		dmax := far
		if li < far && li < unboundedAt {
			dmax = li - er
		}
		if w.rhi >= dmin && w.rlo <= dmax {
			continue
		}
		allowed := fmt.Sprintf("%d T or more", dmin)
		if dmax < far {
			allowed = fmt.Sprintf("%d..%d T", dmin, dmax)
			if dmax < dmin {
				allowed = "no distance"
			}
		}
		out = append(out, fmt.Sprintf("%s; its dependencies and windows allow %s", head, allowed))
	}
	return out
}
