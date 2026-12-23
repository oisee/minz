package wcet

import (
	"fmt"
	"math"
	"sort"

	"github.com/minz/minzc/pkg/z80effects"
)

// LoopBound is a proved trip count for the loop whose emitted header is at a
// given address. Trips is the number of executions of the loop body when the
// loop is left through its controlling test. A top-tested loop (Counted
// false) takes its back edge Trips times, its header test running Trips+1
// times; a bottom-tested loop (Counted true: DJNZ, rotated while loops)
// takes it Trips-1 times. With other exits the counts are upper bounds.
type LoopBound struct {
	Trips   int64
	Counted bool
}

// Facts carries the proofs the analysis may use. Nothing else bounds a loop.
type Facts struct {
	// Loops maps an emitted loop header address to its proved bound.
	Loops map[int]LoopBound
	// FlagPrune drops the arm of a conditional jump, return or call whose
	// flag holds a value, proved on every path to it, that contradicts the
	// arm (flags.go). The exact-time fillers (RET cc and JR cc never taken)
	// rely on it; without it both arms of such a filler are costed.
	FlagPrune bool
	// Guards maps the header of a rotated loop (the body S whose test was
	// repeated at the latch) to the address of the original header test H,
	// which then only guards entry. With a proved positive trip count, H
	// always enters the loop; the analysis drops H's skipping arm from the
	// minimum when that arm cannot reach S.
	Guards map[int]int
}

// Report is the versioned machine form written by --emit-costs.
type Report struct {
	Version   int        `json:"version"`
	Target    string     `json:"target"`
	Model     string     `json:"model"`
	Functions []FuncCost `json:"functions"`
	// Mode is "mz" (compiled by mz) or "mza" (hand-written assembly).
	Mode string `json:"mode"`
	// Assumptions lists what the bounds take for granted.
	Assumptions []string `json:"assumptions"`
}

// FuncCost is the bound of one function: T-states from its first
// instruction up to and including its RET (or the end of a tail call). A
// CALL to it costs 17 T more.
type FuncCost struct {
	Name    string     `json:"name"`
	Min     int64      `json:"min"`
	Max     *int64     `json:"max"`
	Status  string     `json:"status"`
	Reasons []string   `json:"reasons"`
	Callees []string   `json:"callees"`
	Loops   []LoopCost `json:"loops"`
	// Address is the entry address in the analysed image.
	Address int `json:"address"`
	// Size is the number of bytes of the instructions reachable from the
	// entry without entering another function (code shared by several
	// functions counts in each).
	Size int `json:"size"`
	// SelfMax is the part of Max spent in the function's own instructions
	// (CALL instructions included) on the worst path; WorstPath lists the
	// calls and loops of that path. Both only for bounded functions.
	SelfMax   *int64     `json:"self_max,omitempty"`
	WorstPath []PathStep `json:"worst_path,omitempty"`
	// Budget is the function's @budget or @slices limit in T-states, when
	// it has one (docs/Budgets_and_Slices.md); absent otherwise.
	Budget *int64 `json:"budget,omitempty"`
	// Slices describes a @slices function: present only for those.
	Slices *SliceCost `json:"slices,omitempty"`
	// Exact is the cost of an @exact function, equal to Min and Max
	// (docs/Exact_Time.md); absent for other functions.
	Exact *int64 `json:"exact,omitempty"`
	// Timed lists the woven @at statements of an @exact function with the
	// proved start of each anchor (docs/Exact_Time.md); absent otherwise.
	Timed []TimedResult `json:"timed,omitempty"`
	// Background describes a @background job cut into chunks
	// (docs/Exact_Time.md); absent otherwise.
	Background *BackgroundCost `json:"background,omitempty"`
}

// BackgroundCost is a @background job as a coroutine: its chunk functions
// (each exact, Chunk T from its entry to its RET), the function a gap calls
// and the exact cost of one resume, the CALL included.
type BackgroundCost struct {
	Chunks     []string `json:"chunks"`
	Chunk      int64    `json:"chunk"`
	ResumeFunc string   `json:"resume_func"`
	Resume     int64    `json:"resume"`
}

// SliceCost is the iteration count the compiler chose for a @slices
// function and the bounds of one call (docs/Budgets_and_Slices.md).
type SliceCost struct {
	K     int64 `json:"k"`     // iterations of the source loop per call
	Trips int64 `json:"trips"` // iterations of the source loop
	Calls int64 `json:"calls"` // calls per pass, ceil(trips / k)
	Min   int64 `json:"min"`   // T-states of one call, as the function's min
	Max   int64 `json:"max"`   // and max
}

// LoopCost describes one natural loop of a function.
type LoopCost struct {
	Label string    `json:"label"`
	Trips *[2]int64 `json:"trips"`
	Iter  [2]*int64 `json:"iter"`
}

// Bounded reports whether the function has a finite maximum.
func (f FuncCost) Bounded() bool { return f.Max != nil }

// Comment is the one-line form used in the assembly header.
func (f FuncCost) Comment() string {
	if f.Max != nil {
		return fmt.Sprintf("; cost: %d..%d T", f.Min, *f.Max)
	}
	reason := "no bound"
	if len(f.Reasons) > 0 {
		reason = f.Reasons[0]
		if len(f.Reasons) > 1 {
			reason += fmt.Sprintf("; +%d more", len(f.Reasons)-1)
		}
	}
	return fmt.Sprintf("; cost: %d..? T (%s)", f.Min, reason)
}

// Function returns the named function's cost.
func (r *Report) Function(name string) (FuncCost, bool) {
	for _, f := range r.Functions {
		if f.Name == name {
			return f, true
		}
	}
	return FuncCost{}, false
}

const (
	exitPC = -1
	backPC = -2
	noHead = -3
	// limit caps sums; a maximum reaching it is reported as unbounded.
	limit int64 = 1 << 55
	// inf marks an unbounded maximum or, as a minimum, a path that the
	// minimum ignores (proved infeasible).
	inf int64 = math.MaxInt64
)

// cost is a [min, max] range of T-states. path records the calls and loops
// on a path that realises max (the worst path of the report); it never takes
// part in a bound.
type cost struct {
	min, max int64
	path     *trail
}

func sat(a, b int64) int64 {
	if a == inf || b == inf {
		return inf
	}
	if a+b >= limit {
		return limit
	}
	return a + b
}

func (a cost) add(b cost) cost {
	c := cost{min: sat(a.min, b.min), max: sat(a.max, b.max), path: concat(a.path, b.path)}
	if c.max == limit {
		c.max = inf
	}
	return c
}

func (a cost) join(b cost) cost {
	c := cost{min: min(a.min, b.min), max: max(a.max, b.max), path: a.path}
	if b.max > a.max {
		c.path = b.path
	}
	return c
}

func times(n int64, v int64) int64 {
	if n == 0 {
		return 0
	}
	if v == inf {
		return inf
	}
	if v != 0 && n > limit/v {
		return limit
	}
	return n * v
}

type edge struct {
	to     int
	c      cost
	callee int // entry address whose cost is added, -1 for none
	reason string
}

type loop struct {
	head    int
	members map[int]bool
	exits   map[int]cost
	report  LoopCost
}

type summary struct {
	c       cost
	reasons []string
	callees []string
	loops   []LoopCost
	size    int
	// broken is set when the function, or a function it calls, breaks stack
	// discipline: no call of it is known to return to its caller, so it has
	// no bound either way.
	broken bool
}

type analyzer struct {
	p       *Program
	facts   Facts
	done    map[*Func]*summary
	inSCC   map[*Func]map[*Func]bool
	patched map[*Func][]string
	stores  map[int]bool // every address an absolute store writes
	// depth is, per function that passed the stack check, the stack depth
	// in bytes before each instruction, relative to the entry.
	depth map[*Func]map[int]int
	// known caches the flag values proved at each instruction (flags.go).
	known map[*Func]map[int]flagState
	// live caches liveness (live.go), per function.
	live map[*Func]map[int]z80effects.Registers
}

// patchedRange reports whether an absolute store writes into [addr, addr+n).
func (a *analyzer) patchedRange(addr, n int) bool {
	for k := 0; k < n; k++ {
		if a.stores[addr+k] {
			return true
		}
	}
	return false
}

// Analyze bounds every function of the program. target names the backend
// for the report ("z80" or "z80n").
func Analyze(p *Program, facts Facts, target string) *Report {
	a := newAnalyzer(p, facts)
	a.run()
	r := &Report{Version: 1, Target: target, Model: "cpu-uncontended", Functions: []FuncCost{}, Mode: p.Mode, Assumptions: assumptions(p)}
	for _, f := range p.Funcs {
		s := a.done[f]
		fc := FuncCost{Name: f.Name, Min: s.c.min, Reasons: s.reasons, Callees: s.callees, Loops: s.loops, Status: "unbounded", Address: f.Entry, Size: s.size}
		if fc.Reasons == nil {
			fc.Reasons = []string{}
		}
		if fc.Callees == nil {
			fc.Callees = []string{}
		}
		if fc.Loops == nil {
			fc.Loops = []LoopCost{}
		}
		if len(s.reasons) == 0 && s.c.max != inf {
			m := s.c.max
			fc.Max = &m
			fc.Status = "bounded"
			steps, callees := s.c.path.steps()
			self := m - callees
			fc.SelfMax = &self
			if len(steps) > 0 {
				fc.WorstPath = steps
			}
		}
		r.Functions = append(r.Functions, fc)
	}
	return r
}

func newAnalyzer(p *Program, facts Facts) *analyzer {
	return &analyzer{p: p, facts: facts, done: map[*Func]*summary{}, inSCC: map[*Func]map[*Func]bool{}, patched: map[*Func][]string{}, stores: map[int]bool{}, depth: map[*Func]map[int]int{}}
}

// run bounds every function, callees first.
func (a *analyzer) run() {
	a.findPatches()
	for _, scc := range a.sccs() {
		set := map[*Func]bool{}
		for _, f := range scc {
			set[f] = true
		}
		recursive := len(scc) > 1
		if !recursive {
			for _, e := range a.calls(scc[0]) {
				if e == scc[0] {
					recursive = true
				}
			}
		}
		if recursive {
			for _, f := range scc {
				a.inSCC[f] = set
			}
		}
		broken := false
		for _, f := range scc {
			a.done[f] = a.function(f)
			broken = broken || a.done[f].broken
		}
		// Members of a recursive cycle call each other: one that breaks
		// stack discipline breaks all of them.
		if broken {
			for _, f := range scc {
				a.done[f].broken = true
				a.done[f].c = cost{min: 0, max: inf}
			}
		}
	}
}

// findPatches finds absolute stores into opcode bytes or into any byte of a
// control transfer. Patched immediates (operands of non-branch instructions)
// do not change timing and are allowed. Stores through registers are not
// visible here; the compiler emits code patches only as absolute stores.
func (a *analyzer) findPatches() {
	for _, n := range a.p.Nodes {
		b := n.Bytes
		var addr, width int
		switch {
		case len(b) == 3 && b[0] == 0x32: // LD (nn),A
			addr, width = int(b[1])|int(b[2])<<8, 1
		case len(b) == 3 && b[0] == 0x22: // LD (nn),HL
			addr, width = int(b[1])|int(b[2])<<8, 2
		case len(b) == 4 && b[0] == 0xed && (b[1] == 0x43 || b[1] == 0x53 || b[1] == 0x63 || b[1] == 0x73): // LD (nn),rr
			addr, width = int(b[2])|int(b[3])<<8, 2
		case len(b) == 4 && (b[0] == 0xdd || b[0] == 0xfd) && b[1] == 0x22: // LD (nn),IX/IY
			addr, width = int(b[2])|int(b[3])<<8, 2
		default:
			continue
		}
		if a.dispatchStore(n, addr, width) {
			continue
		}
		for k := 0; k < width; k++ {
			a.stores[addr+k] = true
			pc, ok := a.p.timingBytes[addr+k]
			if !ok {
				continue
			}
			by := "code outside functions"
			if n.Owner != nil {
				by = n.Owner.Name
			}
			for _, victim := range a.p.ownersOf(pc) {
				a.patched[victim] = append(a.patched[victim], fmt.Sprintf("opcode patched: %s stores into the instruction at %s", by, a.p.label(pc)))
			}
		}
	}
}

// dispatchStore reports a store that sets the operand of a resume JP
// (Program.dispatch) to one of its chunk entries: a 16-bit store to exactly
// the operand, right after an instruction that loads the same pair with
// one of the entries. Such a store changes where the JP goes, among the
// targets the analysis already follows, not its timing.
func (a *analyzer) dispatchStore(n *Node, addr, width int) bool {
	targets, ok := a.p.dispatch[addr-1]
	if !ok || width != 2 {
		return false
	}
	b := n.Bytes
	var load byte // the opcode of LD rr,nn for the stored pair
	switch {
	case len(b) == 3 && b[0] == 0x22:
		load = 0x21
	case len(b) == 4 && b[0] == 0xed && b[1] == 0x63:
		load = 0x21
	case len(b) == 4 && b[0] == 0xed && b[1] == 0x43:
		load = 0x01
	case len(b) == 4 && b[0] == 0xed && b[1] == 0x53:
		load = 0x11
	default:
		return false
	}
	// Nothing may jump to the store: the pair must hold what the load put
	// there.
	for _, m := range a.p.Nodes {
		if m.Instr.Target == n.PC && m.Instr.Kind != Seq {
			return false
		}
	}
	for _, m := range a.p.Nodes {
		if m.Instr.Next != n.PC || m.Instr.Kind != Seq || m.Owner != n.Owner || len(m.Bytes) != 3 || m.Bytes[0] != load {
			continue
		}
		v := int(m.Bytes[1]) | int(m.Bytes[2])<<8
		for _, t := range targets {
			if t == v {
				return true
			}
		}
	}
	return false
}

// raw returns the transfers of node n without callee costs. With
// Facts.FlagPrune, the arm of a conditional instruction whose flag has a
// known value that contradicts it is dropped (flags.go).
func (a *analyzer) raw(f *Func, n *Node) []edge {
	es := a.rawAll(f, n)
	if a.facts.FlagPrune {
		es = a.pruneByFlags(f, n, es)
	}
	return es
}

// rawAll returns every transfer of node n, without callee costs.
func (a *analyzer) rawAll(f *Func, n *Node) []edge {
	in := n.Instr
	at := a.p.label(n.PC)
	dest := func(to int, c cost) edge {
		if a.p.owns(f, to) {
			return edge{to: to, c: c, callee: -1}
		}
		if g := a.p.entries[to]; g != nil {
			return edge{to: exitPC, c: c, callee: to}
		}
		if m := a.p.Nodes[to]; m != nil && m.Owner != nil {
			return edge{to: exitPC, c: cost{min: c.min, max: inf}, callee: -1, reason: fmt.Sprintf("jump into the body of %s at %s", m.Owner.Name, a.p.label(to))}
		}
		return edge{to: exitPC, c: cost{min: c.min, max: inf}, callee: -1, reason: fmt.Sprintf("control leaves the function at %s to $%04X", at, to)}
	}
	t, nt := cost{min: int64(in.Taken), max: int64(in.Taken)}, cost{min: int64(in.NotTaken), max: int64(in.NotTaken)}
	call := func(c cost) edge {
		if a.p.owns(f, in.Next) {
			return edge{to: in.Next, c: c, callee: in.Target}
		}
		return edge{to: exitPC, c: cost{min: c.min, max: inf}, callee: -1, reason: fmt.Sprintf("call at %s is the last instruction of the function", at)}
	}
	switch in.Kind {
	case Seq:
		return []edge{dest(in.Next, t)}
	case Ret, RetInterrupt:
		return []edge{{to: exitPC, c: t, callee: -1}}
	case RetCC:
		return []edge{{to: exitPC, c: t, callee: -1}, dest(in.Next, nt)}
	case Jump:
		if targets, ok := a.p.dispatch[n.PC]; ok && len(n.Bytes) == 3 && n.Bytes[0] == 0xc3 {
			// A resume JP: any chunk entry its operand may hold.
			var es []edge
			for _, to := range targets {
				es = append(es, dest(to, t))
			}
			return es
		}
		return []edge{dest(in.Target, t)}
	case JumpCC:
		return []edge{dest(in.Target, t), dest(in.Next, nt)}
	case Call:
		return []edge{call(t)}
	case CallCC:
		return []edge{call(t), dest(in.Next, nt)}
	case Restart:
		return []edge{{to: in.Next, c: cost{min: t.min, max: inf}, callee: -1, reason: fmt.Sprintf("RST $%02X at %s: restart target not modelled", in.Target, at)}}
	case JumpIndirect:
		return []edge{{to: exitPC, c: cost{min: t.min, max: inf}, callee: -1, reason: fmt.Sprintf("indirect jump at %s", at)}}
	case Halt:
		return []edge{{to: exitPC, c: cost{min: t.min, max: inf}, callee: -1, reason: fmt.Sprintf("HALT at %s", at)}}
	case BlockRepeat:
		mnemonic := n.Text
		if i := indexSpace(mnemonic); i >= 0 {
			mnemonic = mnemonic[:i]
		}
		e := dest(in.Next, cost{min: nt.min, max: inf})
		if e.reason == "" {
			e.reason = fmt.Sprintf("%s at %s: repeat count not proved", mnemonic, at)
		}
		return []edge{e}
	}
	return []edge{{to: exitPC, c: cost{min: 0, max: inf}, callee: -1, reason: fmt.Sprintf("unsupported instruction encoding at %s", at)}}
}

func indexSpace(s string) int {
	for i, r := range s {
		if r == ' ' {
			return i
		}
	}
	return -1
}

// reach lists the function's reachable nodes in address order.
func (a *analyzer) reach(f *Func) []int {
	seen := map[int]bool{}
	var order []int
	stack := []int{f.Entry}
	for len(stack) > 0 {
		pc := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[pc] {
			continue
		}
		n := a.p.Nodes[pc]
		if n == nil || !a.p.owns(f, pc) {
			continue
		}
		seen[pc] = true
		order = append(order, pc)
		for _, e := range a.raw(f, n) {
			if e.to >= 0 {
				stack = append(stack, e.to)
			}
		}
	}
	sort.Ints(order)
	return order
}

// calls lists the functions f calls or tail-calls (checked helpers excluded).
func (a *analyzer) calls(f *Func) []*Func {
	if f.Alias != nil {
		return []*Func{f.Alias}
	}
	var out []*Func
	seen := map[*Func]bool{}
	for _, pc := range a.reach(f) {
		for _, e := range a.raw(f, a.p.Nodes[pc]) {
			if e.callee < 0 {
				continue
			}
			if _, ok := MatchHelper(a.p.Binary, a.p.Origin, e.callee); ok {
				continue
			}
			if g := a.p.entries[e.callee]; g != nil && !seen[g] {
				seen[g] = true
				out = append(out, g)
			}
		}
	}
	return out
}

// sccs returns the call graph's strongly connected components, callees first.
func (a *analyzer) sccs() [][]*Func {
	index := map[*Func]int{}
	low := map[*Func]int{}
	on := map[*Func]bool{}
	var stack []*Func
	var out [][]*Func
	next := 0
	var visit func(*Func)
	visit = func(f *Func) {
		index[f], low[f] = next, next
		next++
		stack = append(stack, f)
		on[f] = true
		for _, g := range a.calls(f) {
			if _, ok := index[g]; !ok {
				visit(g)
				low[f] = min(low[f], low[g])
			} else if on[g] {
				low[f] = min(low[f], index[g])
			}
		}
		if low[f] == index[f] {
			var scc []*Func
			for {
				g := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				on[g] = false
				scc = append(scc, g)
				if g == f {
					break
				}
			}
			out = append(out, scc)
		}
	}
	for _, f := range a.p.Funcs {
		if _, ok := index[f]; !ok {
			visit(f)
		}
	}
	return out
}

func addReason(list []string, r string) []string {
	for _, x := range list {
		if x == r {
			return list
		}
	}
	return append(list, r)
}

// function bounds one function; its callees outside its own recursive
// component are already done.
func (a *analyzer) function(f *Func) (s *summary) {
	s = &summary{}
	// A patched opcode or branch can change any path: no bound either way.
	defer func() {
		if len(a.patched[f]) > 0 || s.broken {
			s.c = cost{min: 0, max: inf}
		}
	}()
	for _, r := range a.patched[f] {
		s.reasons = addReason(s.reasons, r)
	}
	if set := a.inSCC[f]; set != nil {
		var names []string
		for g := range set {
			names = append(names, g.Name)
		}
		sort.Strings(names)
		if len(names) == 1 {
			s.reasons = addReason(s.reasons, fmt.Sprintf("recursion: %s calls itself", f.Name))
		} else {
			s.reasons = addReason(s.reasons, fmt.Sprintf("recursion through %v", names))
		}
	}
	if f.Alias != nil {
		c, name, reason := a.callee(f, f.Entry)
		c.path = callTrail(name, true, c.max)
		s.c, s.callees = c, []string{name}
		s.broken = a.brokenCallee(f.Entry)
		if reason != "" {
			s.reasons = addReason(s.reasons, reason)
		}
		return s
	}
	if h, ok := MatchHelper(a.p.Binary, a.p.Origin, f.Entry); ok && !a.patchedRange(f.Entry, len(h.Body)) && len(s.reasons) == 0 {
		s.c = cost{min: int64(h.Min), max: int64(h.Max)}
		return s
	}
	nodes := a.reach(f)
	for _, pc := range nodes {
		s.size += len(a.p.Nodes[pc].Bytes)
	}
	if len(nodes) == 0 {
		s.c = cost{min: 0, max: inf}
		s.reasons = addReason(s.reasons, "no code at the entry")
		return s
	}
	if a.p.stackCheck {
		depth, reasons := a.stackDepths(f, nodes)
		for _, r := range reasons {
			s.reasons = addReason(s.reasons, r)
		}
		if len(reasons) > 0 {
			s.broken = true
		} else {
			a.depth[f] = depth
		}
	}
	edges := a.foldEdges(f, nodes, s)

	g := newGraph(f.Entry, nodes, edges)
	if !g.reducible() {
		s.reasons = addReason(s.reasons, fmt.Sprintf("irreducible control flow in %s", f.Name))
		s.c = cost{min: g.shortest(), max: inf}
		return s
	}
	loops := g.loops()
	byHead := map[int]*loop{}
	for _, l := range loops {
		byHead[l.head] = l
	}
	a.pruneGuards(f, edges, byHead)
	for _, l := range loops { // innermost first
		a.summarize(f, g, l, byHead, s)
	}
	paths := g.walk(f.Entry, noHead, nil, byHead, nil)
	c, ok := paths[exitPC]
	if !ok {
		s.reasons = addReason(s.reasons, "no path returns")
		c = cost{min: 0, max: inf}
	} else if c.min == inf { // every path was pruned from the minimum: keep a trivial one
		c.min = 0
	}
	s.c = c
	sort.Slice(loops, func(i, j int) bool { return loops[i].head < loops[j].head })
	for _, l := range loops {
		s.loops = append(s.loops, l.report)
	}
	return s
}

// foldEdges returns the edges of f's nodes with callee costs folded in;
// pruning marks are applied later. Reasons and callees go to s.
func (a *analyzer) foldEdges(f *Func, nodes []int, s *summary) map[int][]edge {
	edges := map[int][]edge{}
	callees := map[string]bool{}
	for _, pc := range nodes {
		for _, e := range a.raw(f, a.p.Nodes[pc]) {
			if e.reason != "" {
				s.reasons = addReason(s.reasons, e.reason)
			}
			if e.callee >= 0 {
				c, name, reason := a.callee(f, e.callee)
				callees[name] = true
				if reason != "" {
					s.reasons = addReason(s.reasons, reason)
				}
				if a.brokenCallee(e.callee) {
					s.broken = true
				}
				c.path = callTrail(name, e.to == exitPC, c.max)
				e.c = e.c.add(c)
			}
			edges[pc] = append(edges[pc], e)
		}
	}
	for name := range callees {
		s.callees = append(s.callees, name)
	}
	sort.Strings(s.callees)
	return edges
}

// brokenCallee reports whether the function entered at addr breaks stack
// discipline, itself or through its callees.
func (a *analyzer) brokenCallee(addr int) bool {
	g := a.p.entries[addr]
	if g == nil {
		return false
	}
	s := a.done[g]
	return s != nil && s.broken
}

// callee returns the cost of entering the function at addr.
func (a *analyzer) callee(f *Func, addr int) (cost, string, string) {
	if h, ok := MatchHelper(a.p.Binary, a.p.Origin, addr); ok && !a.patchedRange(addr, len(h.Body)) {
		name := h.Name
		if g := a.p.entries[addr]; g != nil {
			name = g.Name
		}
		return cost{min: int64(h.Min), max: int64(h.Max)}, name, ""
	}
	g := a.p.entries[addr]
	if g == nil {
		return cost{min: 0, max: inf}, fmt.Sprintf("$%04X", addr), fmt.Sprintf("call to $%04X: not a function of the image", addr)
	}
	if set := a.inSCC[f]; set != nil && set[g] {
		return cost{min: 0, max: inf}, g.Name, ""
	}
	s := a.done[g]
	if s == nil { // cannot happen: callees are done first
		return cost{min: 0, max: inf}, g.Name, fmt.Sprintf("call %s: not analysed", g.Name)
	}
	if len(s.reasons) == 0 && s.c.max != inf {
		return s.c, g.Name, ""
	}
	if g.Runtime {
		return cost{min: s.c.min, max: inf}, g.Name, fmt.Sprintf("helper %s: no bound", g.Name)
	}
	return cost{min: s.c.min, max: inf}, g.Name, fmt.Sprintf("call %s: no bound", g.Name)
}

// pruneGuards drops, from the minimum only, the skipping arm of the entry
// test H of a loop whose body S carries a bottom-tested fact derived from
// H's proved positive trip count (Facts.Guards): each time control reaches
// H the loop runs at least once, so H's test always enters S.
func (a *analyzer) pruneGuards(f *Func, edges map[int][]edge, byHead map[int]*loop) {
	for s, h := range a.facts.Guards {
		b, ok := a.facts.Loops[s]
		l := byHead[s]
		// Only when S heads the emitted loop and H's test lies outside it;
		// a test at the loop's own header is its controlling exit.
		if !ok || b.Trips <= 0 || edges[s] == nil || l == nil || l.members[h] {
			continue
		}
		// The test is the first conditional jump or return reached from H by
		// plain fall-through.
		pc := h
		for steps := 0; steps < 64; steps++ {
			n := a.p.Nodes[pc]
			if n == nil || !a.p.owns(f, pc) || n.Instr.Kind != Seq {
				break
			}
			pc = n.Instr.Next
		}
		n := a.p.Nodes[pc]
		if n == nil || !a.p.owns(f, pc) || n.Instr.Kind != JumpCC && n.Instr.Kind != RetCC || n.Bytes[0] == 0x10 || len(edges[pc]) != 2 || l.members[pc] {
			continue
		}
		es := edges[pc]
		enter := -1
		for i, e := range es {
			if e.to == s {
				enter = i
			}
		}
		if enter < 0 {
			continue
		}
		skip := 1 - enter
		// Paths that come back through H enter the loop afresh; any other
		// way from the skipping arm into S means this is not the guard.
		if es[skip].to == s || reaches(edges, es[skip].to, s, h) {
			continue
		}
		es[skip].c.min = inf
	}
}

// reaches reports whether to is reachable from from without passing avoid.
func reaches(edges map[int][]edge, from, to, avoid int) bool {
	seen := map[int]bool{}
	stack := []int{from}
	for len(stack) > 0 {
		pc := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if pc == to {
			return true
		}
		if pc < 0 || pc == avoid || seen[pc] {
			continue
		}
		seen[pc] = true
		for _, e := range edges[pc] {
			stack = append(stack, e.to)
		}
	}
	return false
}

// summarize reduces loop l to costs from its header to each exit.
func (a *analyzer) summarize(f *Func, g *graph, l *loop, byHead map[int]*loop, s *summary) {
	b, proved := a.facts.Loops[l.head]
	counter, counted := a.counterLoop(f, g, l)
	overshoot := a.loopSkip(f, g, l, counted)
	paths := g.walk(l.head, l.head, l.members, byHead, overshoot)
	iter, repeats := paths[backPC]
	delete(paths, backPC)
	// Exit edges leaving the loop from any member, inner loops included.
	// otherExits counts the exits that are not the fall-through of a
	// counter loop's latch.
	exitsEdges, otherExits := 0, 0
	for pc := range l.members {
		for _, e := range g.edges[pc] {
			if e.to >= 0 && l.members[e.to] {
				continue
			}
			if overshoot != nil && overshoot(pc, e) {
				continue
			}
			exitsEdges++
			if !counted || !counter.controls[pc] {
				otherExits++
			}
		}
	}
	label := a.p.label(l.head)
	var back int64
	if proved {
		back = b.Trips
		if b.Counted {
			back--
		}
		if back < 0 {
			proved = false
		}
	}
	exact := proved && exitsEdges == 1
	if counted {
		// Both are proofs of the same loop: the smaller count bounds it. The
		// minimum stays sound with it, since the true count of an exact
		// counter loop cannot exceed any valid upper bound.
		if !proved || counter.trips-1 < back {
			back = counter.trips - 1
		}
		proved = true
		exact = otherExits == 0
	}
	if !proved {
		s.reasons = addReason(s.reasons, fmt.Sprintf("loop at %s: trip count not proved", label))
	}
	l.exits = map[int]cost{}
	for to, p := range paths {
		var c cost
		switch {
		case !repeats:
			c = p
		case !proved:
			c = cost{min: p.min, max: inf}
		default:
			c.max = sat(times(back, iter.max), p.max)
			if c.max == limit {
				c.max = inf
			}
			c.path = p.path
			if back > 0 {
				c.path = loopTrail(label, back, iter.max, iter.path, p.path)
			}
			c.min = p.min
			if exact {
				c.min = sat(times(back, iter.min), p.min)
			}
		}
		l.exits[to] = c
	}
	l.report = LoopCost{Label: label}
	if repeats {
		lo := iter.min
		if lo == inf {
			lo = 0
		}
		l.report.Iter[0] = &lo
		if iter.max != inf {
			hi := iter.max
			l.report.Iter[1] = &hi
		}
	} else {
		zero := int64(0)
		l.report.Iter = [2]*int64{&zero, &zero}
	}
	if proved {
		hi := b.Trips
		if counted {
			hi = back + 1
		}
		lo := hi
		if !exact {
			lo = 0
			if counted || b.Counted {
				lo = 1
			}
		}
		l.report.Trips = &[2]int64{lo, hi}
	}
}

// loopSkip returns the proved-infeasible edges of loop l's region (see
// overshoot), or nil.
func (a *analyzer) loopSkip(f *Func, g *graph, l *loop, counted bool) func(pc int, e edge) bool {
	b, proved := a.facts.Loops[l.head]
	if proved && !counted && !b.Counted && b.Trips >= 0 {
		return func(pc int, e edge) bool { return a.overshoot(g, l, pc, e) }
	}
	return nil
}

// overshoot recognizes the impossible second exit of a proved non-wrapping
// +1 loop: "JR Z,exit" followed by a second conditional exit to the same
// place (reversed unsigned '<' emits CP; JR Z,exit; JR C,exit). The
// comparison reaches equality exactly at the endpoint, so the second exit
// can be taken neither before nor at it. This matches the static scorer.
func (a *analyzer) overshoot(g *graph, l *loop, pc int, e edge) bool {
	if e.to >= 0 && l.members[e.to] || e.to < 0 {
		return false
	}
	preds := g.preds[pc]
	if len(preds) != 1 {
		return false
	}
	prev := a.p.Nodes[preds[0]]
	if prev == nil || prev.Instr.Kind != JumpCC || prev.Bytes[0] != 0x28 && prev.Bytes[0] != 0xca {
		return false
	}
	return prev.Instr.Target == e.to && prev.Instr.Next == pc
}
