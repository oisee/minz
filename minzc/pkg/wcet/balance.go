package wcet

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/z80effects"
)

// Balancing for @exact (docs/Exact_Time.md).
//
// Every region of the function - each natural loop's body, innermost
// first, and the function around its loops - is a graph without cycles once
// inner loops are replaced by their summaries. For a sink k of a region
// (the return, the loop's back edge, or an exit of the loop) let L_k(v) be
// the longest cost from v to k. Padding each arm e = (u -> v) of a
// conditional instruction u with L_k(u) - c(e) - L_k(v) T makes every path
// from the region's head to k cost L_k(head). An arm that leads to several
// sinks needs the same padding for each, or the region cannot be balanced.
//
// Pads go where only that arm runs: after a conditional jump for its
// fall-through, before the target of its taken arm when that is the target's
// only predecessor, and otherwise into a trampoline (the jump is retargeted
// to a new label after the function's last instruction: pad, JP target). The
// taken arm of a RET cc is first rewritten into JP !cc,skip; RET; skip:.
// When a pad cannot be built from safe fillers (filler.go), both arms of the
// branch grow by the same extra d; that keeps their difference and is the
// neighbour swap of a NOP for a longer filler. Each round returns edits; the
// caller applies them, assembles and calls again until no edit is left.

// ExactEdit is one change to the assembled source, by 1-based line.
type ExactEdit struct {
	Line int
	// Before goes in front of the instruction on Line (after a label on the
	// same line); After follows the line.
	Before, After []string
	// Replace, when non-nil, replaces the instruction on Line (a label on
	// the same line stays).
	Replace []string
}

// ExactResult is the outcome of one balancing round.
type ExactResult struct {
	// Edits is empty when the function is balanced.
	Edits []ExactEdit
	// Cost is the function's exact cost once Edits is empty.
	Cost int64
	// Waiting is set when the function calls an @exact function that is
	// not balanced yet; nothing was changed.
	Waiting bool
}

// ExactRequest names the function to balance.
type ExactRequest struct {
	Name string
	// RetLive is live after the function's RET: its results and every
	// register the function must preserve.
	RetLive z80effects.Registers
	// Target is the wanted exact cost, or 0 for any.
	Target int64
	// Pending names the @exact functions not balanced yet: a call to one of
	// them makes this round wait (ExactResult.Waiting).
	Pending map[string]bool
	// Round numbers the labels this round creates.
	Round int
	// NoTarget balances branches only: no @exact(N) loop header or
	// function target is padded. The weaver (weave.go) runs on such a
	// product and fills the remaining time itself.
	NoTarget bool
	// ResumeT and ResumeCall, for a function with @weave(job): fillers may
	// resume the background job (FillContext.ResumeT).
	ResumeT    int64
	ResumeCall string
}

// Balance runs one balancing round on the function of req. source is the
// text the program was assembled from (Program.Nodes' lines refer to it).
func Balance(p *Program, facts Facts, source string, req ExactRequest) (*ExactResult, error) {
	facts.FlagPrune = true
	a := newAnalyzer(p, facts)
	a.run()
	f := p.Func(req.Name)
	if f == nil {
		return nil, fmt.Errorf("not in the final image (inlined into its callers or removed); @exact needs an emitted function")
	}
	if f.Alias != nil {
		return nil, fmt.Errorf("is an alias of %s; mark that function instead", f.Alias.Name)
	}
	b := &balancer{a: a, f: f, req: req, lines: strings.Split(source, "\n"), edits: map[int]*ExactEdit{}}
	return b.run()
}

type balancer struct {
	a       *analyzer
	f       *Func
	req     ExactRequest
	lines   []string
	g       *graph
	byHead  map[int]*loop
	loops   []*loop
	edits   map[int]*ExactEdit
	labels  int
	last    *Node // the function's last instruction in address order
	changed map[int]bool
}

func (b *balancer) edit(line int) *ExactEdit {
	e := b.edits[line]
	if e == nil {
		e = &ExactEdit{Line: line}
		b.edits[line] = e
	}
	return e
}

func (b *balancer) newLabel(kind string) string {
	b.labels++
	return fmt.Sprintf(".exact_%s%d_%d", kind, b.req.Round, b.labels)
}

func (b *balancer) run() (*ExactResult, error) {
	waiting, err := b.setup()
	if err != nil {
		return nil, err
	}
	if waiting {
		return &ExactResult{Waiting: true}, nil
	}
	b.changed = map[int]bool{}
	for _, l := range b.loops { // innermost first
		if err := b.region(l.head, l.members, b.skipFor(l)); err != nil {
			return nil, err
		}
	}
	if err := b.region(noHead, nil, nil); err != nil {
		return nil, err
	}
	if len(b.edits) > 0 {
		return b.result(0), nil
	}
	f, g := b.f, b.g
	if !b.req.NoTarget {
		if err := b.iterations(b.loops); err != nil {
			return nil, err
		}
		if len(b.edits) > 0 {
			return b.result(0), nil
		}
	}
	total, ok := g.walk(f.Entry, noHead, nil, b.byHead, nil)[exitPC]
	if !ok {
		return nil, fmt.Errorf("never returns")
	}
	if total.min != total.max {
		return nil, fmt.Errorf("paths still differ after balancing: %d..%d T", total.min, total.max)
	}
	if b.req.NoTarget {
		return b.result(total.max), nil
	}
	if b.req.Target > 0 && total.max > b.req.Target {
		return nil, fmt.Errorf("takes %d T, %d T over @exact(%d)", total.max, total.max-b.req.Target, b.req.Target)
	}
	if b.req.Target > 0 && total.max < b.req.Target {
		if err := b.padExit(b.req.Target - total.max); err != nil {
			return nil, err
		}
		return b.result(0), nil
	}
	return b.result(total.max), nil
}

// setup analyses the function: its graph, loops and their summaries. It
// refuses what has no exact cost; waiting reports a call to an @exact
// function that is not balanced yet.
func (b *balancer) setup() (waiting bool, err error) {
	a, f := b.a, b.f
	s := &summary{}
	for _, r := range a.patched[f] {
		s.reasons = addReason(s.reasons, r)
	}
	if a.inSCC[f] != nil {
		return false, fmt.Errorf("is recursive; exact code cannot recurse")
	}
	nodes := a.reach(f)
	if len(nodes) == 0 {
		return false, fmt.Errorf("has no code at its entry")
	}
	b.last = a.p.Nodes[nodes[len(nodes)-1]]
	edges := a.foldEdges(f, nodes, s)
	g := newGraph(f.Entry, nodes, edges)
	if !g.reducible() {
		return false, fmt.Errorf("has irreducible control flow")
	}
	loops := g.loops()
	byHead := map[int]*loop{}
	for _, l := range loops {
		byHead[l.head] = l
	}
	a.pruneGuards(f, edges, byHead)
	for _, l := range loops {
		a.summarize(f, g, l, byHead, s)
	}
	if len(s.reasons) > 0 {
		return false, fmt.Errorf("no exact cost: %s", strings.Join(s.reasons, "; "))
	}
	b.g, b.byHead, b.loops = g, byHead, loops
	for _, pc := range nodes {
		for _, e := range edges[pc] {
			if e.callee >= 0 && e.c.min != e.c.max {
				name := a.p.label(e.callee)
				if callee := a.p.entries[e.callee]; callee != nil {
					name = callee.Name
				}
				if b.req.Pending[name] {
					return true, nil
				}
				return false, fmt.Errorf("calls %s at %s, which takes %d..%d T; @exact calls only functions whose cost is exact", name, a.p.label(pc), e.c.min, e.c.max)
			}
		}
	}
	for _, l := range loops {
		t := l.report.Trips
		if t == nil {
			return false, fmt.Errorf("loop at %s: trip count not proved (a data-dependent loop has no exact cost)", l.report.Label)
		}
		if t[0] != t[1] {
			return false, fmt.Errorf("loop at %s runs %d..%d times (more than one exit); exact code needs a constant trip count", l.report.Label, t[0], t[1])
		}
	}
	return false, nil
}

func (b *balancer) result(cost int64) *ExactResult {
	r := &ExactResult{Cost: cost}
	for _, e := range b.edits {
		r.Edits = append(r.Edits, *e)
	}
	sort.Slice(r.Edits, func(i, j int) bool { return r.Edits[i].Line < r.Edits[j].Line })
	return r
}

// tails returns the sinks reached by arm e of a region and their costs.
func (b *balancer) tails(e edge, head int, members map[int]bool, skip func(int, edge) bool) map[int]cost {
	switch {
	case e.to == exitPC:
		return map[int]cost{exitPC: {}}
	case members != nil && e.to == head:
		return map[int]cost{backPC: {}}
	case members != nil && !members[e.to]:
		return map[int]cost{e.to: {}}
	}
	return b.g.walk(e.to, head, members, b.byHead, skip)
}

// region balances the conditional instructions of one region.
func (b *balancer) region(head int, members map[int]bool, skip func(int, edge) bool) error {
	start := head
	if members == nil {
		start = b.f.Entry
	}
	seen := map[int]bool{}
	var order []int
	var visit func(pc int)
	visit = func(pc int) {
		if seen[pc] {
			return
		}
		seen[pc] = true
		order = append(order, pc)
		if l := b.byHead[pc]; l != nil && pc != head {
			for to := range l.exits {
				if to >= 0 && (members == nil || members[to] && to != head) {
					visit(to)
				}
			}
			return
		}
		for _, e := range b.g.edges[pc] {
			if skip != nil && skip(pc, e) {
				continue
			}
			if e.to >= 0 && (members == nil || members[e.to] && e.to != head) {
				visit(e.to)
			}
		}
	}
	visit(start)
	sort.Ints(order)
	for _, pc := range order {
		if l := b.byHead[pc]; l != nil && pc != head {
			continue // a summarized inner loop
		}
		var arms []edge
		for _, e := range b.g.edges[pc] {
			if skip != nil && skip(pc, e) || e.c.min == inf { // proved infeasible
				continue
			}
			arms = append(arms, e)
		}
		if len(arms) < 2 {
			continue
		}
		if err := b.branch(pc, arms, head, members, skip); err != nil {
			return err
		}
	}
	return nil
}

// armPlace is where the pad of one arm goes.
type armPlace struct {
	kind  string // "after", "before", "tramp", "ret", "refuse"
	node  *Node  // the node the pad goes after/before
	ctx   FillContext
	extra int64 // cost the placement itself adds (trampoline JP)
}

func (b *balancer) context(pc int, known flagState) FillContext {
	live := b.a.liveIn(b.f, b.req.RetLive)[pc]
	return FillContext{Live: live, KnownMask: known.mask, KnownVal: known.val, ResumeT: b.req.ResumeT, ResumeCall: b.req.ResumeCall}
}

// branch balances the arms of the conditional instruction at pc.
func (b *balancer) branch(pc int, arms []edge, head int, members map[int]bool, skip func(int, edge) bool) error {
	n := b.a.p.Nodes[pc]
	costs := make([]map[int]int64, len(arms))
	longest := map[int]int64{}
	for i, e := range arms {
		costs[i] = map[int]int64{}
		for k, c := range b.tails(e, head, members, skip) {
			v := sat(e.c.max, c.max)
			costs[i][k] = v
			if old, ok := longest[k]; !ok || v > old {
				longest[k] = v
			}
		}
	}
	pads := make([]int64, len(arms))
	for i := range arms {
		first := true
		for k, v := range costs[i] {
			d := longest[k] - v
			if first {
				pads[i], first = d, false
			} else if d != pads[i] {
				return fmt.Errorf("cannot balance the branch at %s: its arms reach the loop's next iteration and its exit with different differences", b.a.p.label(pc))
			}
		}
	}
	need := false
	for _, p := range pads {
		need = need || p != 0
	}
	if !need {
		return nil
	}
	if b.changed[n.Line] {
		return nil // already rewritten this round
	}
	done, places, err := b.padArms(n, arms, pads, 40)
	if err != nil || done {
		return err
	}
	// A JR whose trampoline cannot be filled: as JP cc both arms cost 10 T.
	if mn := strings.Fields(b.instr(n.Line)); len(mn) > 0 && (strings.EqualFold(mn[0], "JR") || strings.EqualFold(mn[0], "JRS")) && n.Instr.Kind == JumpCC && n.Bytes[0] != 0x10 {
		ops := strings.TrimSpace(b.instr(n.Line)[len(mn[0]):])
		b.edit(n.Line).Replace = []string{"JP " + ops}
		b.changed[n.Line] = true
		return nil
	}
	var desc []string
	for i, e := range arms {
		desc = append(desc, fmt.Sprintf("%s costs %d T", b.armName(n, e), longestOf(costs[i])))
	}
	ctx := places[0].ctx
	for _, pl := range places {
		if pl.kind != "refuse" {
			ctx = pl.ctx
		}
	}
	if n.Instr.Kind == CallCC {
		return fmt.Errorf("cannot balance the conditional call at %s: %s; no place runs on one arm only (call from an if instead)", b.a.p.label(pc), strings.Join(desc, ", "))
	}
	return fmt.Errorf("cannot balance the branch at %s: %s; no safe filler closes the difference (%s)", b.a.p.label(pc), strings.Join(desc, ", "), describeContext(ctx))
}

// padArms pads arm i of the conditional n by pads[i] + d for the smallest d
// in 0..dmax that safe fillers can build at every arm's place. done reports
// that edits were recorded (or the RET cc rewritten).
func (b *balancer) padArms(n *Node, arms []edge, pads []int64, dmax int64) (bool, []armPlace, error) {
	pc := n.PC
	states := b.a.flagEdges(b.f, n, b.a.flagsIn(b.f)[pc])
	if len(states) != len(arms) || !n.Instr.Conditional() || n.Instr.Target == n.Instr.Next {
		return false, nil, fmt.Errorf("cannot balance the branch at %s: %s", b.a.p.label(pc), "unsupported branch form")
	}
	places := make([]armPlace, len(arms))
	for i, e := range arms {
		// arms are the instruction's two edges in rawAll order (taken first).
		places[i] = b.place(n, e, states[i])
	}
	for i, pl := range places {
		if pl.kind == "ret" && pads[i] >= 0 {
			return true, places, b.expandRet(n)
		}
	}
	for d := int64(0); d <= dmax; d++ {
		ok := true
		texts := make([][]string, len(arms))
		for i, pl := range places {
			want := pads[i] + d
			if want == 0 {
				continue
			}
			if pl.kind == "refuse" {
				ok = false
				break
			}
			body := want - pl.extra
			if body < 0 || body > 0 && body < 4 {
				ok = false
				break
			}
			t, err := Filler(body, pl.ctx)
			if err != nil {
				ok = false
				break
			}
			texts[i] = t
		}
		if !ok {
			continue
		}
		for i, pl := range places {
			if pads[i]+d == 0 {
				continue
			}
			b.apply(n, arms[i], pl, texts[i])
		}
		b.changed[n.Line] = true
		return true, places, nil
	}
	return false, places, nil
}

func longestOf(m map[int]int64) int64 {
	var v int64
	for _, x := range m {
		v = max(v, x)
	}
	return v
}

func (b *balancer) armName(n *Node, e edge) string {
	switch {
	case e.to == exitPC:
		return "the returning arm"
	case n.Instr.Kind == CallCC && e.callee >= 0:
		return "the calling arm"
	case e.to == n.Instr.Next && n.Instr.Target != n.Instr.Next:
		return "the fall-through arm"
	}
	return "the arm to " + b.a.p.label(e.to)
}

// place decides where arm e of n gets its pad.
func (b *balancer) place(n *Node, e edge, known flagState) armPlace {
	switch {
	case n.Instr.Kind == RetCC && e.to == exitPC:
		return armPlace{kind: "ret"}
	case n.Instr.Kind == CallCC:
		// Both arms continue at the next instruction: no place is on one
		// arm only.
		return armPlace{kind: "refuse"}
	case e.to == n.Instr.Next && n.Instr.Target != n.Instr.Next || n.Instr.Kind == RetCC:
		return armPlace{kind: "after", node: n, ctx: b.context(e.to, known)}
	}
	t := b.a.p.Nodes[e.to]
	if t == nil {
		return armPlace{kind: "refuse"}
	}
	if preds := b.g.preds[e.to]; len(preds) == 1 && e.to != b.f.Entry && e.to != n.Instr.Next {
		return armPlace{kind: "before", node: t, ctx: b.context(e.to, known)}
	}
	// A trampoline after the function's last instruction, which must not
	// fall through.
	switch b.last.Instr.Kind {
	case Ret, Jump, JumpIndirect, RetInterrupt:
	default:
		return armPlace{kind: "refuse"}
	}
	return armPlace{kind: "tramp", node: t, ctx: b.context(e.to, known), extra: 10}
}

// instr is the text of a source line without a leading label and comment.
func (b *balancer) instr(line int) string {
	if line < 1 || line > len(b.lines) {
		return ""
	}
	_, rest := splitLabel(b.lines[line-1])
	text, _, _ := strings.Cut(rest, ";")
	return strings.TrimSpace(text)
}

// splitLabel separates a leading "label:" from a source line.
func splitLabel(line string) (label, rest string) {
	t := strings.TrimSpace(line)
	if colon := strings.Index(t, ":"); colon > 0 && !strings.ContainsAny(t[:colon], " \t\"';,()") {
		return t[:colon+1], t[colon+1:]
	}
	return "", line
}

// apply records the pad text of arm e at its place.
func (b *balancer) apply(n *Node, e edge, pl armPlace, text []string) {
	switch pl.kind {
	case "after":
		ed := b.edit(n.Line)
		ed.After = append(ed.After, text...)
	case "before":
		ed := b.edit(pl.node.Line)
		ed.Before = append(ed.Before, text...)
	case "tramp":
		label := b.newLabel("t")
		ins := b.instr(n.Line)
		mn := strings.Fields(ins)[0]
		ops := strings.Split(strings.TrimSpace(ins[len(mn):]), ",")
		target := strings.TrimSpace(ops[len(ops)-1])
		ops[len(ops)-1] = " " + label
		up := strings.ToUpper(mn)
		if up == "JR" {
			mn = "JRS" // the assembler may lengthen it to reach the trampoline
		}
		b.edit(n.Line).Replace = []string{mn + " " + strings.TrimSpace(strings.Join(ops, ","))}
		ed := b.edit(b.last.Line)
		ed.After = append(ed.After, label+":")
		ed.After = append(ed.After, text...)
		ed.After = append(ed.After, "JP "+target)
	}
}

// inverse names the opposite condition.
var inverse = map[string]string{"NZ": "Z", "Z": "NZ", "NC": "C", "C": "NC", "PO": "PE", "PE": "PO", "P": "M", "M": "P"}

// expandRet rewrites RET cc into JP !cc,skip / RET / skip: so that its
// returning arm can be padded in the next round.
func (b *balancer) expandRet(n *Node) error {
	ins := strings.Fields(strings.ToUpper(b.instr(n.Line)))
	if len(ins) != 2 || ins[0] != "RET" || inverse[ins[1]] == "" {
		return fmt.Errorf("cannot rewrite %q at %s", b.instr(n.Line), b.a.p.label(n.PC))
	}
	label := b.newLabel("r")
	b.edit(n.Line).Replace = []string{"JP " + inverse[ins[1]] + ", " + label, "RET", label + ":"}
	b.changed[n.Line] = true
	return nil
}

// padExit adds t T to every path: at the entry when nothing jumps back to
// it, otherwise before each return.
func (b *balancer) padExit(t int64) error {
	entry := b.a.p.Nodes[b.f.Entry]
	if len(b.g.preds[b.f.Entry]) == 0 {
		text, err := Filler(t, b.context(b.f.Entry, flagState{}))
		if err == nil {
			ed := b.edit(entry.Line)
			ed.Before = append(ed.Before, text...)
			return nil
		}
	}
	// Both arms of the first branch every path passes, which know a flag.
	inLoop := func(pc int) bool {
		for _, l := range b.loops {
			if l.members[pc] {
				return true
			}
		}
		return false
	}
	for pc, steps := b.f.Entry, 0; steps < 1000 && pc >= 0 && !inLoop(pc); steps++ {
		es := b.g.edges[pc]
		if len(es) == 1 {
			pc = es[0].to
			continue
		}
		if len(es) == 2 && es[0].c.min != inf && es[1].c.min != inf && b.a.p.Nodes[pc].Instr.Conditional() {
			done, _, err := b.padArms(b.a.p.Nodes[pc], es, []int64{t, t}, 0)
			if err == nil && done {
				return nil
			}
		}
		break
	}
	var exits []*Node
	for _, pc := range b.g.nodes {
		for _, e := range b.g.edges[pc] {
			if e.to == exitPC {
				exits = append(exits, b.a.p.Nodes[pc])
				break
			}
		}
	}
	for _, x := range exits {
		if x.Instr.Kind == RetCC {
			return b.expandRet(x)
		}
	}
	for _, x := range exits {
		if x.Instr.Kind != Ret && x.Instr.Kind != Jump {
			return fmt.Errorf("cannot add the missing %d T before %s", t, b.a.p.label(x.PC))
		}
		text, err := Filler(t, b.context(x.PC, b.a.flagsIn(b.f)[x.PC]))
		if err != nil {
			return fmt.Errorf("balanced at %d T; the missing %d T fit neither at the entry, nor on both arms of the first branch, nor before %s (%v)", b.req.Target-t, t, b.a.p.label(x.PC), err)
		}
		ed := b.edit(x.Line)
		ed.Before = append(ed.Before, text...)
	}
	return nil
}

// ApplyExactEdits returns source with the edits applied.
func ApplyExactEdits(source string, edits []ExactEdit) string {
	lines := strings.Split(source, "\n")
	byLine := map[int]ExactEdit{}
	for _, e := range edits {
		old := byLine[e.Line]
		old.Line = e.Line
		old.Before = append(old.Before, e.Before...)
		old.After = append(old.After, e.After...)
		if e.Replace != nil {
			old.Replace = e.Replace
		}
		byLine[e.Line] = old
	}
	var out []string
	indent := func(text []string) {
		for _, t := range text {
			if strings.HasSuffix(t, ":") {
				out = append(out, t)
			} else {
				out = append(out, "    "+t)
			}
		}
	}
	for i, line := range lines {
		e, ok := byLine[i+1]
		if !ok {
			out = append(out, line)
			continue
		}
		label, rest := splitLabel(line)
		if len(e.Before) > 0 || e.Replace != nil {
			if label != "" {
				out = append(out, label)
			}
			indent(e.Before)
			if e.Replace != nil {
				comment := ""
				if _, c, ok := strings.Cut(rest, ";"); ok && !strings.HasPrefix(strings.TrimSpace(rest), ";") {
					comment = " ;" + c
				}
				for j, r := range e.Replace {
					if j == 0 && comment != "" && !strings.HasSuffix(r, ":") {
						r += comment
					}
					indent([]string{r})
				}
			} else if label != "" {
				out = append(out, "    "+strings.TrimSpace(rest))
			} else {
				out = append(out, line)
			}
		} else {
			out = append(out, line)
		}
		indent(e.After)
	}
	return strings.Join(out, "\n")
}

// Markers of an @exact(N) loop: the first and last statement of its body.
var (
	iterBegin = regexp.MustCompile(`^\s*; @exact-iter (\d+) (\d+) (\S+)\s*$`)
	iterEnd   = regexp.MustCompile(`^\s*; @exact-iter-end (\d+)\s*$`)
)

// nextNode returns the first instruction of f after source line line.
func (b *balancer) nextNode(line int) *Node {
	var best *Node
	for _, n := range b.a.p.Nodes {
		if n.Line > line && n.Owner == b.f && (best == nil || n.Line < best.Line) {
			best = n
		}
	}
	return best
}

// iterations pads the header of every @exact(N) loop of the function so
// that one iteration takes N T. The loop is the innermost emitted loop that
// holds both the first instruction of its body and the one after it.
func (b *balancer) iterations(loops []*loop) error {
	type marker struct {
		begin, end int
		n          int64
		pos        string
	}
	marks := map[string]*marker{}
	var ids []string
	for i, line := range b.lines {
		if m := iterBegin.FindStringSubmatch(line); m != nil {
			n, _ := strconv.ParseInt(m[2], 10, 64)
			marks[m[1]] = &marker{begin: i + 1, n: n, pos: m[3]}
			ids = append(ids, m[1])
		} else if m := iterEnd.FindStringSubmatch(line); m != nil && marks[m[1]] != nil {
			marks[m[1]].end = i + 1
		}
	}
	for _, id := range ids {
		mk := marks[id]
		first, after := b.nextNode(mk.begin), b.nextNode(mk.end)
		if first == nil || after == nil || mk.end == 0 {
			continue // another function's loop
		}
		var l *loop
		for _, c := range loops { // innermost first
			if c.members[first.PC] && c.members[after.PC] {
				l = c
				break
			}
		}
		if l == nil {
			return fmt.Errorf("%s: the @exact(%d) loop is not a loop of the image (unrolled or removed)", mk.pos, mk.n)
		}
		iter, ok := b.g.walk(l.head, l.head, l.members, b.byHead, b.skipFor(l))[backPC]
		if !ok {
			return fmt.Errorf("%s: the @exact(%d) loop never repeats", mk.pos, mk.n)
		}
		if iter.min != iter.max {
			return fmt.Errorf("%s: an iteration of the @exact(%d) loop takes %d..%d T after balancing", mk.pos, mk.n, iter.min, iter.max)
		}
		if iter.max > mk.n {
			return fmt.Errorf("%s: an iteration takes %d T, %d T over @exact(%d)", mk.pos, iter.max, iter.max-mk.n, mk.n)
		}
		if iter.max == mk.n {
			continue
		}
		head := b.a.p.Nodes[l.head]
		text, err := Filler(mk.n-iter.max, b.context(l.head, b.a.flagsIn(b.f)[l.head]))
		if err != nil {
			return fmt.Errorf("%s: an iteration takes %d T; cannot add the missing %d T at %s: %v", mk.pos, iter.max, mk.n-iter.max, b.a.p.label(l.head), err)
		}
		ed := b.edit(head.Line)
		ed.Before = append(ed.Before, text...)
	}
	return nil
}

// skipFor is the infeasible-edge filter summarize used for loop l.
func (b *balancer) skipFor(l *loop) func(int, edge) bool {
	_, counted := b.a.counterLoop(b.f, b.g, l)
	return b.a.loopSkip(b.f, b.g, l, counted)
}
