package wcet

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/disasm"
	"github.com/minz/minzc/pkg/z80effects"
)

// Weaving timed statements into exact regions (docs/Exact_Time.md, ADR 0061
// stage 2a).
//
// An exact region is the body of an @exact function or of an @exact(N) loop.
// A statement of the body marked @at(T) or @at(LO..HI) is timed: its anchor
// must start T (or LO..HI) T-states after the start of the body. The anchor
// is the statement's first instruction with an effect outside the CPU: its
// first port access (IN/OUT family), otherwise its first memory store that
// is not a stack push. Everything else in the body is background.
//
// Like stage 1 this works on the final image, after balancing: each
// instruction of the body is a unit, and each balanced branch (a diamond and
// its trampolines) is one atomic unit of fixed cost. The scheduler
// (schedule.go) reorders the units within their dependencies and adds safe
// fillers so that every anchor lands in its window and the body takes
// exactly the time its region leaves for it. The cost report then proves the
// product like any other exact code (CheckTimed).

var (
	atBegin  = regexp.MustCompile(`^\s*; @at (\d+) (\d+) (\d+) (\S+)\s*$`)
	atEnd    = regexp.MustCompile(`^\s*; @at-end (\d+)\s*$`)
	atAnchor = regexp.MustCompile(`^\s*; @at-anchor (\d+) (\d+) (\S+)\s*$`)
	// afterLine follows the @at marker of a statement with @after(NAME, LO..HI).
	afterLine = regexp.MustCompile(`^\s*; @after (\d+) ([A-Za-z_][A-Za-z0-9_]*) (\d+) (\d+)\s*$`)
	// atAfter follows an @at-anchor line: the anchor must start LO..HI T
	// after the anchor of the timed statement at POS, marked NAME.
	atAfter  = regexp.MustCompile(`^\s*; @at-after (\d+) (\d+) (\S+) (\S+)\s*$`)
	markName = regexp.MustCompile(`^\s*\.mark_([A-Za-z0-9_]+):\s*$`)
	funBegin = regexp.MustCompile(`^\s*; @exact-fun\s*$`)
	markLine = regexp.MustCompile(`^\s*\.mark_[A-Za-z0-9_]+:\s*$`)
	// labelLine is a line that holds only a label.
	labelLine = regexp.MustCompile(`^\s*[.A-Za-z_][A-Za-z0-9_.]*:\s*(;.*)?$`)
)

// HasTimed reports whether source holds @at statements.
func HasTimed(source string) bool {
	for _, line := range strings.Split(source, "\n") {
		if atBegin.MatchString(line) {
			return true
		}
	}
	return false
}

// WeaveEdit replaces source lines From..To (1-based, inclusive).
type WeaveEdit struct {
	From, To int
	Lines    []string
}

// ApplyWeaveEdits returns source with the edits applied; edits must not
// overlap.
func ApplyWeaveEdits(source string, edits []WeaveEdit) string {
	lines := strings.Split(source, "\n")
	sorted := append([]WeaveEdit(nil), edits...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].From > sorted[j].From })
	for _, e := range sorted {
		tail := append([]string(nil), lines[e.To:]...)
		lines = append(append(lines[:e.From-1], e.Lines...), tail...)
	}
	return strings.Join(lines, "\n")
}

// timedStmt is one @at statement of the source.
type timedStmt struct {
	id         int
	lo, hi     int64
	pos        string
	begin, end int // lines of its markers
	// after names the @mark of the timed statement this one follows by
	// alo..ahi T (@after); empty for none.
	after    string
	alo, ahi int64
	refPos   string // the pos of the statement named by after, once resolved
}

// unboundedAt is the upper end of the window of a statement timed by
// @after alone (nanz maxBudget).
const unboundedAt = int64(1) << 40

// window is the absolute window as written: "@at(T)", "@at(LO..HI)" or ""
// for a statement timed by @after only.
func timedWindow(lo, hi int64) string {
	switch {
	case lo == 0 && hi >= unboundedAt:
		return ""
	case lo == hi:
		return fmt.Sprintf("@at(%d)", lo)
	}
	return fmt.Sprintf("@at(%d..%d)", lo, hi)
}

// afterText is "@after(NAME, N)" or "@after(NAME, LO..HI)".
func afterText(name string, lo, hi int64) string {
	if lo == hi {
		return fmt.Sprintf("@after(%s, %d)", name, lo)
	}
	return fmt.Sprintf("@after(%s, %d..%d)", name, lo, hi)
}

// describeTimed is the attributes of a timed statement for messages.
func describeTimed(lo, hi int64, after string, alo, ahi int64) string {
	parts := []string{}
	if w := timedWindow(lo, hi); w != "" {
		parts = append(parts, w)
	}
	if after != "" {
		parts = append(parts, afterText(after, alo, ahi))
	}
	return strings.Join(parts, " ")
}

// region is one exact region of a function with timed statements in it.
type region struct {
	begin, end int // lines: the body is strictly between them
	iter       int64
	isLoop     bool
	pos        string
	timed      []*timedStmt
}

// weaveUnit is a unit of a region: body[first..last] and the nodes outside
// the body its branches use (trampolines).
type weaveUnit struct {
	first, last int
	set         map[int]bool
}

// Weave reorders the timed regions of the function of req. It runs on a
// product balanced with ExactRequest.NoTarget and returns no edits when the
// function has no timed statement.
func Weave(p *Program, facts Facts, source string, req ExactRequest) ([]WeaveEdit, error) {
	facts.FlagPrune = true
	a := newAnalyzer(p, facts)
	a.run()
	f := p.Func(req.Name)
	if f == nil {
		return nil, fmt.Errorf("not in the final image (inlined into its callers or removed); @exact needs an emitted function")
	}
	b := &balancer{a: a, f: f, req: req, lines: strings.Split(source, "\n"), edits: map[int]*ExactEdit{}}
	regions, err := b.timedRegions()
	if err != nil || len(regions) == 0 {
		return nil, err
	}
	waiting, err := b.setup()
	if err != nil {
		return nil, err
	}
	if waiting {
		return nil, fmt.Errorf("calls an @exact function that is not balanced yet")
	}
	var edits []WeaveEdit
	for _, r := range regions {
		e, err := b.weave(r)
		if err != nil {
			return nil, err
		}
		edits = append(edits, e)
	}
	return edits, nil
}

// funcLines is the range of source lines of f: from its header to the last
// line before the next section.
func (b *balancer) funcLines() (int, int) {
	start := b.f.Line
	end := len(b.lines)
	for i := start; i < len(b.lines); i++ {
		l := b.lines[i]
		if strings.HasPrefix(l, "; fun ") || strings.HasPrefix(l, "; globals") || strings.HasPrefix(l, "; strings") || strings.HasPrefix(strings.TrimSpace(l), "; runtime:") {
			end = i
			break
		}
	}
	return start, end
}

// timedRegions finds the regions of the function that hold @at statements.
// A statement belongs to the innermost @exact(N) loop around it, else to the
// function's body.
func (b *balancer) timedRegions() ([]*region, error) {
	start, end := b.funcLines()
	var loops []*region
	open := map[string]*region{}
	var fun *region
	var stmts []*timedStmt
	byID := map[int]*timedStmt{}
	for i := max(start, 1); i <= end; i++ {
		line := b.lines[i-1]
		switch {
		case funBegin.MatchString(line):
			fun = &region{begin: i, pos: b.f.Name}
		case iterBegin.MatchString(line):
			m := iterBegin.FindStringSubmatch(line)
			n, _ := strconv.ParseInt(m[2], 10, 64)
			r := &region{begin: i, iter: n, isLoop: true, pos: m[3]}
			open[m[1]] = r
			loops = append(loops, r)
		case iterEnd.MatchString(line):
			m := iterEnd.FindStringSubmatch(line)
			if r := open[m[1]]; r != nil {
				r.end = i
			}
		case atBegin.MatchString(line):
			m := atBegin.FindStringSubmatch(line)
			id, _ := strconv.Atoi(m[1])
			lo, _ := strconv.ParseInt(m[2], 10, 64)
			hi, _ := strconv.ParseInt(m[3], 10, 64)
			if byID[id] != nil {
				return nil, fmt.Errorf("%s: the timed statement appears twice in the image (in a loop that was not unrolled, or copied); @at needs exactly one instance", m[4])
			}
			t := &timedStmt{id: id, lo: lo, hi: hi, pos: m[4], begin: i}
			byID[id] = t
			stmts = append(stmts, t)
		case afterLine.MatchString(line):
			m := afterLine.FindStringSubmatch(line)
			id, _ := strconv.Atoi(m[1])
			if t := byID[id]; t != nil {
				t.after = m[2]
				t.alo, _ = strconv.ParseInt(m[3], 10, 64)
				t.ahi, _ = strconv.ParseInt(m[4], 10, 64)
			}
		case atEnd.MatchString(line):
			m := atEnd.FindStringSubmatch(line)
			id, _ := strconv.Atoi(m[1])
			if t := byID[id]; t != nil {
				t.end = i
			}
		}
	}
	var out []*region
	for _, t := range stmts {
		if t.end == 0 {
			return nil, fmt.Errorf("%s: the end of the timed statement is missing from the image", t.pos)
		}
		var in *region
		for _, r := range loops {
			if r.end > 0 && r.begin < t.begin && t.end < r.end && (in == nil || r.begin > in.begin) {
				in = r
			}
		}
		if in == nil {
			if fun == nil || t.begin < fun.begin {
				return nil, fmt.Errorf("%s: @at outside an exact region", t.pos)
			}
			in = fun
		}
		if len(in.timed) == 0 {
			out = append(out, in)
		}
		in.timed = append(in.timed, t)
	}
	return out, nil
}

// selfFiller reports a DJNZ to itself: the counting loop of a filler.
func (b *balancer) selfFiller(pc int) bool {
	n := b.a.p.Nodes[pc]
	return n != nil && n.Instr.Kind == JumpCC && n.Instr.Target == pc && len(n.Bytes) > 0 && n.Bytes[0] == 0x10
}

// loopError names a loop left in a timed region.
func (b *balancer) loopError(what string, head int) error {
	label := b.a.p.label(head)
	trips := ""
	if l := b.byHead[head]; l != nil {
		label = l.report.Label
		if t := l.report.Trips; t != nil && t[0] == t[1] {
			trips = fmt.Sprintf(", %d turns", t[0])
		}
	}
	return fmt.Errorf("%s: a loop remains in the woven body at %s%s; 2a weaves straight code: a `for` with constant bounds is unrolled by the compiler, other loops cannot be woven", what, label, trips)
}

// weave reorders one region.
func (b *balancer) weave(r *region) (WeaveEdit, error) {
	a, f := b.a, b.f
	what := fmt.Sprintf("the @exact(%d) loop at %s", r.iter, r.pos)
	if !r.isLoop {
		what = "the body of " + f.Name
	}
	// The body: the function's instructions strictly between the markers;
	// for a function, up to its first RET.
	reach := a.reach(f)
	sort.Slice(reach, func(i, j int) bool { return a.p.Nodes[reach[i]].Line < a.p.Nodes[reach[j]].Line })
	var body []*Node
	var stop *Node
	for _, pc := range reach {
		n := a.p.Nodes[pc]
		if n.Line <= r.begin {
			continue
		}
		if r.isLoop && n.Line > r.end || !r.isLoop && n.Instr.Kind == Ret {
			stop = n
			break
		}
		body = append(body, n)
	}
	if stop == nil || len(body) == 0 {
		return WeaveEdit{}, fmt.Errorf("%s: no code to weave", what)
	}
	if !r.isLoop {
		r.end = stop.Line
	}
	index := map[int]int{}
	for i, n := range body {
		index[n.PC] = i
	}
	var l *loop
	var skip func(int, edge) bool
	var members map[int]bool
	if r.isLoop {
		for _, c := range b.loops { // innermost first
			if c.members[body[0].PC] && c.members[stop.PC] {
				l = c
				break
			}
		}
		if l == nil {
			return WeaveEdit{}, fmt.Errorf("%s is not a loop of the image (unrolled or removed)", what)
		}
		skip, members = b.skipFor(l), l.members
	}
	// Units: grow each from its first node until every transfer inside it
	// stays inside it or reaches the node after it.
	var units []weaveUnit
	for i := 0; i < len(body); {
		j := i
		var set map[int]bool
		for {
			stopPC := stop.PC
			if j+1 < len(body) {
				stopPC = body[j+1].PC
			}
			set = map[int]bool{}
			grow := -1
			var werr error
			var visit func(pc int)
			visit = func(pc int) {
				if set[pc] || werr != nil || grow >= 0 {
					return
				}
				set[pc] = true
				for _, e := range b.g.edges[pc] {
					if skip != nil && skip(pc, e) || e.c.min == inf {
						continue
					}
					switch k, inBody := index[e.to]; {
					case e.to == stopPC:
					case e.to == pc && b.selfFiller(pc):
					case e.to == exitPC:
						werr = fmt.Errorf("%s: the body leaves early at %s; 2a weaves straight code and balanced branches only", what, a.p.label(pc))
					case inBody && (k < i || k <= index[pc] && set[e.to]):
						werr = b.loopError(what, e.to)
					case inBody && k > j:
						grow = max(grow, k)
					case !inBody && (members != nil && !members[e.to] || l != nil && e.to == l.head):
						werr = fmt.Errorf("%s: the body leaves the iteration at %s", what, a.p.label(pc))
					default:
						visit(e.to)
					}
					if werr != nil || grow >= 0 {
						return
					}
				}
			}
			visit(body[i].PC)
			if werr != nil {
				return WeaveEdit{}, werr
			}
			if grow < 0 {
				break
			}
			j = grow - 1
		}
		units = append(units, weaveUnit{first: i, last: j, set: set})
		i = j + 1
	}
	// Costs and effects.
	problem := &schedProblem{units: make([]schedUnit, len(units)), target: -1, resumeT: b.req.ResumeT, resumeCall: b.req.ResumeCall}
	consts := constTracker{}
	var total int64
	for k, un := range units {
		su := &problem.units[k]
		su.anchor = -1
		stopPC := stop.PC
		if un.last+1 < len(body) {
			stopPC = body[un.last+1].PC
		}
		paths := b.g.walk(body[un.first].PC, noHead, un.set, b.byHead, skip)
		c, ok := paths[stopPC]
		if !ok || len(paths) != 1 || c.min != c.max {
			return WeaveEdit{}, fmt.Errorf("%s: the code at %s is not one piece of fixed cost (%s)", what, a.p.label(body[un.first].PC), describePaths(a.p, paths))
		}
		su.cost = c.max
		total += c.max
		nodes := make([]*Node, 0, len(un.set))
		for pc := range un.set {
			nodes = append(nodes, a.p.Nodes[pc])
		}
		sort.Slice(nodes, func(x, y int) bool { return nodes[x].Line < nodes[y].Line })
		single := len(nodes) == 1
		var defined z80effects.Registers
		branched := false
		for _, n := range nodes {
			e, known := a.effect(n)
			if !known || n.Instr.Kind == Call || n.Instr.Kind == CallCC || n.Instr.Kind == Restart || e.INT != z80effects.INTUnchanged || e.ReadsINT || e.ReplacesSP {
				su.barrier = true
				consts.forget(allRegisters)
				continue
			}
			su.reads |= e.Reads &^ defined
			su.writes |= e.Writes
			if !branched && !e.Conditional {
				def := e.Writes
				if e.FlagsWrite&allFlags != allFlags {
					def &^= z80effects.F
				}
				defined |= def
			}
			if n.Instr.Conditional() || n.Instr.Kind == Jump {
				branched = true
			}
			su.port = su.port || e.PortRead || e.PortWrite
			if e.MemoryRead || e.MemoryWrite {
				su.mem = append(su.mem, consts.ref(n, e, single))
			}
			if single {
				consts.step(n, e)
			}
		}
		if !single {
			consts.forget(su.writes)
		}
		if !su.barrier {
			su.defs = defined
		}
		su.name = fmt.Sprintf("%s at %s", disasmText(nodes[0]), a.p.label(nodes[0].PC))
	}
	// The time the region leaves for its body.
	if r.isLoop {
		iter, ok := b.g.walk(l.head, l.head, l.members, b.byHead, skip)[backPC]
		if !ok || iter.min != iter.max {
			return WeaveEdit{}, fmt.Errorf("%s: an iteration is not exact before weaving", what)
		}
		over := iter.max - total
		problem.target = r.iter - over
		if problem.target < total {
			return WeaveEdit{}, fmt.Errorf("%s: an iteration takes %d T (body %d T, loop control %d T), %d T over @exact(%d)", what, iter.max, total, over, iter.max-r.iter, r.iter)
		}
	} else if b.req.Target > 0 {
		all, ok := b.g.walk(f.Entry, noHead, nil, b.byHead, nil)[exitPC]
		if !ok || all.min != all.max {
			return WeaveEdit{}, fmt.Errorf("%s: not exact before weaving", what)
		}
		over := all.max - total
		problem.target = b.req.Target - over
		if problem.target < total {
			return WeaveEdit{}, fmt.Errorf("%s: takes %d T, %d T over @exact(%d)", what, all.max, all.max-b.req.Target, b.req.Target)
		}
	}
	problem.liveOut = a.liveIn(f, b.req.RetLive)[stop.PC]
	problem.fill = func(t int64, c FillContext) bool {
		_, err := Filler(t, c)
		return err == nil
	}
	// Known flags flow through single instructions; a balanced branch, as
	// any filler, leaves nothing known.
	unitNode := make([]*Node, len(units))
	for k, un := range units {
		if len(un.set) == 1 {
			unitNode[k] = body[un.first]
		}
	}
	problem.flags = func(i int, in flagState) flagState {
		if unitNode[i] == nil {
			return flagState{}
		}
		return a.flagTransfer(unitNode[i], in)
	}
	unitOf := map[int]int{}
	for k, un := range units {
		for i := un.first; i <= un.last; i++ {
			unitOf[i] = k
		}
	}
	// Anchors.
	anchors := map[int]int{} // anchor line -> timed index
	for ti, t := range r.timed {
		var anchor, store *Node
		for _, n := range body {
			if n.Line <= t.begin || n.Line >= t.end {
				continue
			}
			e, known := a.effect(n)
			if !known {
				continue
			}
			if e.PortRead || e.PortWrite {
				anchor = n
				break
			}
			if store == nil && e.MemoryWrite && e.StackDelta == 0 && n.Instr.Kind == Seq {
				store = n
			}
		}
		if anchor == nil {
			anchor = store
		}
		if anchor == nil {
			return WeaveEdit{}, fmt.Errorf("%s: the timed statement has no port access and no memory store to time", t.pos)
		}
		k := unitOf[index[anchor.PC]]
		if len(units[k].set) > 1 {
			return WeaveEdit{}, fmt.Errorf("%s: the anchor %s is inside a branch; time a statement outside if/else", t.pos, anchor.Text)
		}
		problem.units[k].anchor = ti
		problem.timed = append(problem.timed, timedOp{lo: t.lo, hi: t.hi, pos: t.pos, text: anchor.Text})
		anchors[anchor.Line] = ti
	}
	if err := b.resolveAfter(r, problem); err != nil {
		return WeaveEdit{}, err
	}
	s, err := newScheduler(problem)
	if err != nil {
		return WeaveEdit{}, fmt.Errorf("%s: %v", what, err)
	}
	res := s.solve()
	if res == nil {
		return WeaveEdit{}, fmt.Errorf("%s: cannot place the timed statements: %s", what, s.explain())
	}
	return b.rewrite(r, body, stop, units, s, res, anchors)
}

func describePaths(p *Program, paths map[int]cost) string {
	var parts []string
	for to, c := range paths {
		where := "the return"
		switch {
		case to == backPC:
			where = "the next iteration"
		case to >= 0:
			where = p.label(to)
		}
		parts = append(parts, fmt.Sprintf("%d..%d T to %s", c.min, c.max, where))
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

// timedMarks returns the mark labels that belong to a timed statement of r
// (line -> index in r.timed): inside it, or just before it with only
// comments in between.
func (b *balancer) timedMarks(r *region) map[int]int {
	from := r.begin + 1
	markOf := map[int]int{}
	for ti, t := range r.timed {
		for i := t.begin + 1; i < t.end; i++ {
			if markLine.MatchString(b.lines[i-1]) {
				markOf[i] = ti
			}
		}
		for i := t.begin - 1; i >= from; i-- {
			line := b.lines[i-1]
			if markLine.MatchString(line) {
				markOf[i] = ti
				continue
			}
			if trimmed := strings.TrimSpace(line); trimmed == "" || strings.HasPrefix(trimmed, ";") {
				continue
			}
			break
		}
	}
	return markOf
}

// resolveAfter turns the @after(NAME, ...) of the timed statements of r into
// relative windows of problem: NAME must be the @mark of another timed
// statement of the same region, and the relations must not form a cycle.
func (b *balancer) resolveAfter(r *region, problem *schedProblem) error {
	named := map[string]int{}
	for line, ti := range b.timedMarks(r) {
		if m := markName.FindStringSubmatch(b.lines[line-1]); m != nil {
			named[m[1]] = ti
		}
	}
	for ti, t := range r.timed {
		if t.after == "" {
			continue
		}
		what := fmt.Sprintf("%s %s", t.pos, afterText(t.after, t.alo, t.ahi))
		ref, ok := named[t.after]
		if !ok {
			start, end := b.funcLines()
			elsewhere := ""
			for i := max(start, 1); i <= end; i++ {
				if m := markName.FindStringSubmatch(b.lines[i-1]); m != nil && m[1] == t.after {
					elsewhere = fmt.Sprintf("; @mark(%q) is on a statement that is not timed in this region", t.after)
				}
			}
			return fmt.Errorf("%s: no timed statement of this exact region carries @mark(%q)%s", what, t.after, elsewhere)
		}
		if ref == ti {
			return fmt.Errorf("%s: a statement cannot follow itself", what)
		}
		t.refPos = r.timed[ref].pos
		op := &problem.timed[ti]
		op.hasRef, op.ref, op.rlo, op.rhi, op.refName = true, ref, t.alo, t.ahi, t.after
	}
	for ti := range problem.timed {
		seen := map[int]bool{}
		for k := ti; ; k = problem.timed[k].ref {
			if seen[k] {
				return fmt.Errorf("%s: the @after relations form a cycle", r.timed[ti].pos)
			}
			seen[k] = true
			if !problem.timed[k].hasRef {
				break
			}
		}
	}
	return nil
}

// rewrite builds the woven text of the region from the schedule.
func (b *balancer) rewrite(r *region, body []*Node, stop *Node, units []weaveUnit, s *scheduler, res *schedResult, anchors map[int]int) (WeaveEdit, error) {
	a := b.a
	from, to := r.begin+1, r.end-1
	isMarker := func(line string) bool {
		return atBegin.MatchString(line) || atEnd.MatchString(line) || afterLine.MatchString(line)
	}
	markOf := b.timedMarks(r)   // line -> timed index
	marks := map[int][]string{} // timed index -> mark lines
	for i := from; i <= to; i++ {
		if ti, ok := markOf[i]; ok {
			marks[ti] = append(marks[ti], strings.TrimSpace(b.lines[i-1]))
		}
	}
	// Which unit jumps to each address (labels at a unit's end stay with it).
	jumpers := map[int][]int{} // target pc -> units
	unitOfPC := map[int]int{}
	for k, un := range units {
		for pc := range un.set {
			unitOfPC[pc] = k
		}
	}
	for _, pc := range a.reach(b.f) {
		n := a.p.Nodes[pc]
		if n.Instr.Kind != Jump && n.Instr.Kind != JumpCC || n.Instr.Target < 0 || n.Instr.Target == pc {
			continue
		}
		k, ok := unitOfPC[pc]
		if !ok {
			k = -1
		}
		jumpers[n.Instr.Target] = append(jumpers[n.Instr.Target], k)
	}
	// Each line goes with the unit of the first body node at or after it;
	// a label that another unit jumps to ends that unit instead (the join
	// of a branch); lines before the first node stay at the start, lines
	// after the last node at the end.
	unitAt := map[int]int{} // body index -> unit
	for k, un := range units {
		for i := un.first; i <= un.last; i++ {
			unitAt[i] = k
		}
	}
	nodeFrom := func(line int) int {
		for i, n := range body {
			if n.Line >= line {
				return i
			}
		}
		return -1
	}
	var head, tail []string
	chunks := make([][]string, len(units))
	stopLabelled := false
	for i := from; i <= to; i++ {
		line := b.lines[i-1]
		if isMarker(line) {
			continue
		}
		if _, ok := markOf[i]; ok {
			continue
		}
		if i < body[0].Line {
			head = append(head, line)
			continue
		}
		bi := nodeFrom(i)
		target, owner := stop, -1
		if bi >= 0 {
			target, owner = body[bi], unitAt[bi]
		}
		instr := bi >= 0 && body[bi].Line == i
		if instr {
			if ti, ok := anchors[i]; ok {
				t := r.timed[ti]
				chunks[owner] = append(chunks[owner], fmt.Sprintf("    ; @at-anchor %d %d %s", t.lo, t.hi, t.pos))
				if t.after != "" {
					chunks[owner] = append(chunks[owner], fmt.Sprintf("    ; @at-after %d %d %s %s", t.alo, t.ahi, t.refPos, t.after))
				}
				chunks[owner] = append(chunks[owner], marks[ti]...)
			}
		}
		join := -2 // the unit that jumps here from before, if any
		for _, u := range jumpers[target.PC] {
			switch {
			case u == owner && owner >= 0:
			case u < 0:
				if owner >= 0 || !labelLine.MatchString(line) {
					return WeaveEdit{}, fmt.Errorf("the label at %s inside the woven body is the target of a jump from outside it", a.p.label(target.PC))
				}
			case join != -2 && join != u:
				return WeaveEdit{}, fmt.Errorf("the label at %s is the target of several parts of the woven body", a.p.label(target.PC))
			default:
				join = u
			}
		}
		switch {
		case join >= 0 && labelLine.MatchString(line):
			chunks[join] = append(chunks[join], line)
			if target == stop {
				stopLabelled = true
			}
		case join >= 0 && instr && strings.Contains(strings.SplitN(line, ";", 2)[0], ":"):
			return WeaveEdit{}, fmt.Errorf("the label on line %d is the join of a branch; put it on a line of its own", i)
		case owner >= 0:
			chunks[owner] = append(chunks[owner], line)
		default:
			tail = append(tail, line)
		}
	}
	// A unit that jumps to the node after the body by a label outside the
	// region must stay last with nothing after it.
	if !stopLabelled {
		for _, u := range jumpers[stop.PC] {
			if u >= 0 && (res.order[len(res.order)-1] != u || res.gap[len(units)] != 0) {
				return WeaveEdit{}, fmt.Errorf("a branch at %s joins after the end of the woven body; end the body with a statement after the if", a.p.label(body[units[u].first].PC))
			}
		}
	}
	out := append([]string(nil), head...)
	out = append(out, fmt.Sprintf("    ; woven: %d units, %d T of fillers before the last anchor", len(units), res.idle))
	placed := unitSet{}
	fs := flagState{}
	filler := func(g int64) error {
		if g == 0 {
			return nil
		}
		text, err := Filler(g, s.context(placed, fs))
		fs = flagState{}
		if err != nil {
			return fmt.Errorf("filler of %d T: %v", g, err)
		}
		out = append(out, fmt.Sprintf("    ; weave: %d T", g))
		for _, t := range text {
			out = append(out, "    "+t)
		}
		return nil
	}
	for pos, k := range res.order {
		if err := filler(res.gap[pos]); err != nil {
			return WeaveEdit{}, err
		}
		out = append(out, chunks[k]...)
		placed.add(k)
		fs = s.after(k, fs)
	}
	if err := filler(res.gap[len(units)]); err != nil {
		return WeaveEdit{}, err
	}
	out = append(out, tail...)
	return WeaveEdit{From: from, To: to, Lines: out}, nil
}

// constTracker follows constant values of the pointer pairs in source
// order, to tell memory accesses through them apart. The value a unit reads
// is the same in every order the dependencies allow (they keep each read
// after the write it reads), so the source order decides.
type constTracker map[z80effects.Registers]int

var pointerPairs = []struct {
	reg  z80effects.Registers
	name string
}{{z80effects.HL, "HL"}, {z80effects.DE, "DE"}, {z80effects.BC, "BC"}, {z80effects.IX, "IX"}, {z80effects.IY, "IY"}}

func (c constTracker) forget(w z80effects.Registers) {
	for _, p := range pointerPairs {
		if w&p.reg != 0 {
			delete(c, p.reg)
		}
	}
}

func disasmText(n *Node) string {
	text, _ := disasm.Disasm(n.Bytes, uint16(n.PC))
	return strings.ToUpper(text)
}

// step updates the tracked values after n.
func (c constTracker) step(n *Node, e z80effects.Effect) {
	text := disasmText(n)
	for _, p := range pointerPairs {
		if e.Writes&p.reg == 0 {
			continue
		}
		old, known := c[p.reg]
		delete(c, p.reg)
		switch {
		case strings.HasPrefix(text, "LD "+p.name+",$"):
			if v, err := strconv.ParseInt(strings.TrimPrefix(text, "LD "+p.name+",$"), 16, 32); err == nil {
				c[p.reg] = int(v)
			}
		case known && text == "INC "+p.name:
			c[p.reg] = (old + 1) & 0xffff
		case known && text == "DEC "+p.name:
			c[p.reg] = (old - 1) & 0xffff
		}
	}
}

// ref is the memory access of n: a constant range when the address is
// known, unknown otherwise.
func (c constTracker) ref(n *Node, e z80effects.Effect, single bool) memRef {
	unknown := memRef{write: e.MemoryWrite, lo: -1}
	text := disasmText(n)
	open, close := strings.Index(text, "("), strings.Index(text, ")")
	if e.StackDelta != 0 || open < 0 || close < open || strings.Count(text, "(") != 1 {
		return unknown
	}
	mn := text
	if sp := strings.IndexByte(text, ' '); sp >= 0 {
		mn = text[:sp]
	}
	switch mn {
	case "LD", "INC", "DEC", "ADD", "ADC", "SUB", "SBC", "AND", "XOR", "OR", "CP", "RLC", "RRC", "RL", "RR", "SLA", "SRA", "SLL", "SRL", "BIT", "SET", "RES":
	default:
		return unknown // block transfers, EX (SP),HL, ports
	}
	inner := text[open+1 : close]
	size := 1
	if mn == "LD" {
		ops := strings.Split(text[3:], ",")
		for _, op := range ops {
			switch strings.TrimSpace(op) {
			case "HL", "DE", "BC", "SP", "IX", "IY":
				size = 2
			}
		}
	}
	addr := -1
	switch {
	case strings.HasPrefix(inner, "$"):
		if v, err := strconv.ParseInt(inner[1:], 16, 32); err == nil {
			addr = int(v)
		}
	case !single:
	case inner == "HL" || inner == "DE" || inner == "BC":
		if v, ok := c[z80effects.Register(inner)]; ok {
			addr = v
		}
	case strings.HasPrefix(inner, "IX") || strings.HasPrefix(inner, "IY"):
		v, ok := c[z80effects.Register(inner[:2])]
		d, err := strconv.ParseInt(strings.TrimPrefix(inner[3:], "$"), 16, 32)
		if ok && err == nil && len(inner) > 3 {
			if inner[2] == '-' {
				d = -d
			}
			addr = (v + int(d)) & 0xffff
		}
	}
	if addr < 0 {
		return unknown
	}
	return memRef{write: e.MemoryWrite, lo: addr, hi: addr + size}
}

// TimedResult is a timed statement of the final image.
type TimedResult struct {
	Pos string `json:"at"`
	Lo  int64  `json:"lo"`
	Hi  int64  `json:"hi"`
	// T is the proved start of the anchor, from the start of its region's
	// body.
	T      int64  `json:"t"`
	Anchor string `json:"anchor"`
	// After is the relative window of @after, nil for none.
	After *TimedAfter `json:"after,omitempty"`
}

// TimedAfter is the @after(Mark, Lo..Hi) of a timed statement: its anchor
// starts Lo..Hi T after the anchor of the timed statement at Of; Dist is
// the proved distance.
type TimedAfter struct {
	Mark string `json:"mark"`
	Of   string `json:"of"`
	Lo   int64  `json:"lo"`
	Hi   int64  `json:"hi"`
	Dist int64  `json:"dist"`
}

// Attributes is the timing of the statement as written: "@at(133)",
// "@after(tone, 112)" or both.
func (t TimedResult) Attributes() string {
	if t.After == nil {
		return describeTimed(t.Lo, t.Hi, "", 0, 0)
	}
	return describeTimed(t.Lo, t.Hi, t.After.Mark, t.After.Lo, t.After.Hi)
}

// CheckTimed proves, on the final image, the time of every anchor of the
// function of req: one cost on every path from the start of its region's
// body, inside the window.
func CheckTimed(p *Program, facts Facts, source string, req ExactRequest) ([]TimedResult, error) {
	facts.FlagPrune = true
	a := newAnalyzer(p, facts)
	a.run()
	f := p.Func(req.Name)
	if f == nil {
		return nil, nil
	}
	b := &balancer{a: a, f: f, req: req, lines: strings.Split(source, "\n"), edits: map[int]*ExactEdit{}}
	start, end := b.funcLines()
	var anchors []int
	for i := max(start, 1); i <= end; i++ {
		if atAnchor.MatchString(b.lines[i-1]) {
			anchors = append(anchors, i)
		}
	}
	if len(anchors) == 0 {
		return nil, nil
	}
	if waiting, err := b.setup(); err != nil || waiting {
		return nil, fmt.Errorf("cannot prove the timed statements: %v", err)
	}
	var out []TimedResult
	for _, line := range anchors {
		m := atAnchor.FindStringSubmatch(b.lines[line-1])
		lo, _ := strconv.ParseInt(m[1], 10, 64)
		hi, _ := strconv.ParseInt(m[2], 10, 64)
		res := TimedResult{Pos: m[3], Lo: lo, Hi: hi}
		anchor := b.nextNode(line)
		// The region: the innermost @exact(N) loop around the anchor, else
		// the function.
		begin, isLoop := 0, false
		depth := map[string]int{}
		for i := line - 1; i >= start && begin == 0; i-- {
			l := b.lines[i-1]
			if m := iterEnd.FindStringSubmatch(l); m != nil {
				depth[m[1]]++
			} else if m := iterBegin.FindStringSubmatch(l); m != nil {
				if depth[m[1]] > 0 {
					depth[m[1]]--
				} else {
					begin, isLoop = i, true
				}
			} else if funBegin.MatchString(l) {
				begin = i
			}
		}
		first := b.nextNode(begin)
		if anchor == nil || first == nil || begin == 0 {
			return nil, fmt.Errorf("%s: the anchor of the timed statement is not in the image", res.Pos)
		}
		res.Anchor = disasmText(anchor)
		if first.PC != anchor.PC {
			members := map[int]bool{}
			head := noHead
			var skip func(int, edge) bool
			if isLoop {
				var l *loop
				for _, c := range b.loops {
					if c.members[first.PC] && c.members[anchor.PC] {
						l = c
						break
					}
				}
				if l == nil {
					return nil, fmt.Errorf("%s: the anchor is not in the loop of its region", res.Pos)
				}
				for pc := range l.members {
					members[pc] = true
				}
				head, skip = l.head, b.skipFor(l)
			} else {
				for _, pc := range b.g.nodes {
					members[pc] = true
				}
			}
			delete(members, anchor.PC)
			paths := b.g.walk(first.PC, head, members, b.byHead, skip)
			c, ok := paths[anchor.PC]
			if !ok || len(paths) != 1 || c.min != c.max {
				return nil, fmt.Errorf("%s: the anchor %s is not reached at one time from the start of its region (%s)", res.Pos, anchor.Text, describePaths(p, paths))
			}
			res.T = c.max
		}
		if res.T < lo || res.T > hi {
			return nil, fmt.Errorf("%s: the anchor %s starts at %d T, outside @at(%d..%d)", res.Pos, anchor.Text, res.T, lo, hi)
		}
		if line < len(b.lines) {
			if m := atAfter.FindStringSubmatch(b.lines[line]); m != nil {
				alo, _ := strconv.ParseInt(m[1], 10, 64)
				ahi, _ := strconv.ParseInt(m[2], 10, 64)
				res.After = &TimedAfter{Mark: m[4], Of: m[3], Lo: alo, Hi: ahi}
			}
		}
		out = append(out, res)
	}
	// Relative windows: both anchors are proved from the start of the same
	// region, so their distance is the difference.
	at := map[string]int64{}
	for _, r := range out {
		at[r.Pos] = r.T
	}
	for i := range out {
		r := &out[i]
		if r.After == nil {
			continue
		}
		ref, ok := at[r.After.Of]
		if !ok {
			return nil, fmt.Errorf("%s: %s: the anchor of %s is not in the image", r.Pos, afterText(r.After.Mark, r.After.Lo, r.After.Hi), r.After.Of)
		}
		r.After.Dist = r.T - ref
		if r.After.Dist < r.After.Lo || r.After.Dist > r.After.Hi {
			return nil, fmt.Errorf("%s: the anchor %s starts %d T after the anchor of %s, outside %s", r.Pos, r.Anchor, r.After.Dist, r.After.Of, afterText(r.After.Mark, r.After.Lo, r.After.Hi))
		}
	}
	return out, nil
}
