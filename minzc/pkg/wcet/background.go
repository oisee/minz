package wcet

import (
	"fmt"
	"sort"
	"strings"

	"github.com/minz/minzc/pkg/z80effects"
)

// Background jobs as coroutines (docs/Exact_Time.md, ADR 0061 stage 2b).
//
// A @background function is cut, on the final image, into chunks: straight
// pieces of its code from one cut point to the next. A cut sits at the
// entry, at the target of every edge that closes a cycle (each loop head),
// wherever the code would otherwise flow between two chunks' text, and
// wherever a chunk would exceed its budget. Every way into a cut point from
// the chunk before it runs a yield block instead:
//
//	LD HL, job__yK          ; or another dead pair; PUSH/POP HL when none
//	LD (job__jp+1), HL      ; the resume point, in the operand of a JP
//	EX AF, AF'
//	EXX
//	RET
//
// and the chunk that starts there is a function of its own, job__yK, which
// the stage-1 balancer makes exact like any @exact function. The job runs in
// the alternate register set: job__resume swaps it in and jumps to the
// stored chunk,
//
//	job__resume:  EXX / EX AF, AF' / job__jp: JP job
//
// so its registers keep their values between resumes and the caller's main
// registers and flags are untouched. A RET of the job yields to job__done,
// which only returns. A "; @dispatch" line before the JP lists every chunk
// it may reach; the cost report follows all of them (analyze.go) and
// accepts the stores into its operand that load one of them.

// Fixed costs of a resume, in T-states.
const (
	// ResumeEntryT is CALL job__resume (17), EXX (4), EX AF,AF' (4) and the
	// JP to the chunk (10).
	ResumeEntryT = 17 + 4 + 4 + 10
	// yieldTailT is EX AF,AF', EXX and RET at the end of a chunk.
	yieldTailT = 4 + 4 + 10
)

// BackgroundRequest asks to cut the @background function Name.
type BackgroundRequest struct {
	Name string
	// Budget is the most T-states a chunk may take before balancing,
	// its yield block included; 0 cuts at the required points only.
	Budget int64
}

// BackgroundChunk is one chunk function of a cut job.
type BackgroundChunk struct {
	Name string
	// RetLive is live after the chunk's RET: the caller's main registers
	// and, in the alternate set, the job's registers the next chunks read.
	RetLive z80effects.Registers
}

// BackgroundResult is a cut job.
type BackgroundResult struct {
	// Source is the new text (in the form the input had).
	Source string
	// Chunks are the chunk functions, the job's own name first and its
	// __done chunk last.
	Chunks []BackgroundChunk
	// Resume is the function a gap calls to resume the job.
	Resume string
	// Longest is the longest chunk before balancing.
	Longest int64
}

// cutInfo is a cut point of the job's code.
type cutInfo struct {
	pc   int
	name string
}

// CutBackground cuts the job of req into chunks; see the package comment
// above. It refuses what a coroutine cannot run: calls, port accesses,
// changes of the interrupt state, IX, IY, I, the alternate registers, SP
// other than balanced PUSH/POP, and anything without a known effect.
func CutBackground(p *Program, source string, req BackgroundRequest) (*BackgroundResult, error) {
	a := newAnalyzer(p, Facts{})
	f := p.Func(req.Name)
	if f == nil {
		return nil, fmt.Errorf("not in the final image; a @background function must be emitted")
	}
	nodes := a.reach(f)
	if len(nodes) == 0 {
		return nil, fmt.Errorf("has no code at its entry")
	}
	edges := map[int][]edge{}
	forbidden := z80effects.IX | z80effects.IY | z80effects.I | z80effects.AFAlt | z80effects.BCAlt | z80effects.DEAlt | z80effects.HLAlt
	for _, pc := range nodes {
		n := p.Nodes[pc]
		at := p.label(pc)
		switch n.Instr.Kind {
		case Call, CallCC, Restart:
			return nil, fmt.Errorf("calls at %s; a background job runs in the gaps of exact code and calls no functions (write the work inline)", at)
		case JumpIndirect, Halt, BlockRepeat, RetInterrupt, Unsupported:
			return nil, fmt.Errorf("%s at %s cannot run in pieces of known cost", n.Text, at)
		}
		e, ok := a.effect(n)
		if !ok {
			return nil, fmt.Errorf("%s at %s has no known effect", n.Text, at)
		}
		switch {
		case e.PortRead || e.PortWrite:
			return nil, fmt.Errorf("accesses a port at %s (%s); ports belong to the timed code", at, n.Text)
		case e.INT != z80effects.INTUnchanged || e.ReadsINT:
			return nil, fmt.Errorf("changes or reads the interrupt state at %s", at)
		case e.ReplacesSP || (e.Reads|e.Writes)&forbidden != 0:
			return nil, fmt.Errorf("uses %s at %s; a background job keeps to A, F, BC, DE, HL and memory (it runs in the alternate set; IX and IY stay the timed code's)", n.Text, at)
		}
		for _, ed := range a.rawAll(f, n) {
			if ed.to == exitPC && n.Instr.Kind != Ret && n.Instr.Kind != RetCC {
				return nil, fmt.Errorf("leaves the function at %s", at)
			}
			edges[pc] = append(edges[pc], ed)
		}
	}
	// Stack depth: PUSH and POP must balance at every cut and return.
	depth := map[int]int{f.Entry: 0}
	work := []int{f.Entry}
	for len(work) > 0 {
		pc := work[len(work)-1]
		work = work[:len(work)-1]
		e, _ := a.effect(p.Nodes[pc])
		d := depth[pc] - e.StackDelta // StackDelta is the change of SP
		if k := p.Nodes[pc].Instr.Kind; k == Ret || k == RetCC {
			if depth[pc] != 0 {
				return nil, fmt.Errorf("returns at %s with %d bytes left on the stack", p.label(pc), depth[pc])
			}
			if k == Ret {
				continue
			}
			d = depth[pc]
		}
		for _, ed := range edges[pc] {
			if ed.to < 0 {
				continue
			}
			if old, ok := depth[ed.to]; ok {
				if old != d {
					return nil, fmt.Errorf("reaches %s with different stack depths", p.label(ed.to))
				}
				continue
			}
			depth[ed.to] = d
			work = append(work, ed.to)
		}
	}
	live := a.liveIn(f, 0)
	line := func(pc int) int { return p.Nodes[pc].Line }

	// Required cuts: the entry and every target of an edge that closes a
	// cycle.
	cuts := map[int]bool{f.Entry: true}
	state := map[int]int{} // 1 on the DFS stack, 2 done
	var dfs func(int)
	dfs = func(pc int) {
		state[pc] = 1
		for _, ed := range edges[pc] {
			if ed.to < 0 {
				continue
			}
			switch state[ed.to] {
			case 1:
				cuts[ed.to] = true
			case 0:
				dfs(ed.to)
			}
		}
		state[pc] = 2
	}
	dfs(f.Entry)
	entryJumped := false
	for _, pc := range nodes {
		for _, ed := range edges[pc] {
			if ed.to == f.Entry {
				entryJumped = true
			}
		}
	}
	// sorted lists the cut points in text order; the job's own section
	// starts at its header, so a jumped-to entry is a cut of its own.
	sorted := func() []int {
		var out []int
		for pc := range cuts {
			out = append(out, pc)
		}
		sort.Slice(out, func(i, j int) bool { return line(out[i]) < line(out[j]) })
		return out
	}
	// section of an instruction: the last cut at or before its line.
	section := func(list []int, pc int) int {
		s := -1
		for i, c := range list {
			if line(c) <= line(pc) {
				s = i
			}
		}
		return s
	}
	closeSections := func() {
		for changed := true; changed; {
			changed = false
			list := sorted()
			for _, pc := range nodes {
				for _, ed := range edges[pc] {
					if ed.to >= 0 && !cuts[ed.to] && section(list, pc) != section(list, ed.to) {
						cuts[ed.to] = true
						changed = true
					}
				}
			}
		}
	}
	closeSections()
	for _, c := range sorted() {
		if depth[c] != 0 {
			return nil, fmt.Errorf("a resume point at %s has %d bytes on the stack (PUSH and POP across a loop head)", p.label(c), depth[c])
		}
	}

	storeT := func(pc int) int64 {
		l := live[pc]
		switch {
		case l&z80effects.HL == 0:
			return 26
		case l&z80effects.DE == 0 || l&z80effects.BC == 0:
			return 30
		}
		return 47
	}
	yieldT := func(pc int) int64 {
		if pc < 0 {
			return 26 + yieldTailT // to __done: nothing is live
		}
		return storeT(pc) + yieldTailT
	}
	// longest returns, from cut c, the longest cost to the end of its chunk
	// (yield included) and the path to it.
	longest := func(c int) (int64, []int) {
		type res struct {
			t    int64
			next int
		}
		memo := map[int]res{}
		var rec func(pc int) int64
		rec = func(pc int) int64 {
			if r, ok := memo[pc]; ok {
				return r.t
			}
			memo[pc] = res{t: 0, next: -2}
			best, next := int64(-1), -2
			for _, ed := range edges[pc] {
				var t int64
				switch {
				case ed.to == exitPC:
					t = yieldT(-1) // the RET becomes a yield to __done
				case cuts[ed.to]:
					t = ed.c.max + yieldT(ed.to)
				default:
					t = ed.c.max + rec(ed.to)
				}
				if t > best {
					best, next = t, ed.to
				}
			}
			memo[pc] = res{t: best, next: next}
			return best
		}
		total := rec(c)
		path := []int{c}
		for pc := c; ; {
			nx := memo[pc].next
			if nx < 0 || cuts[nx] {
				break
			}
			path = append(path, nx)
			pc = nx
		}
		return total, path
	}
	var maxT int64
	for rounds := 0; ; rounds++ {
		if rounds > 4*len(nodes)+8 {
			return nil, fmt.Errorf("cutting into chunks did not settle")
		}
		split := false
		maxT = 0
		for _, c := range sorted() {
			t, path := longest(c)
			maxT = max(maxT, t)
			if req.Budget <= 0 || t <= req.Budget {
				continue
			}
			// Cut the longest path at the last point where the prefix and
			// its yield still fit.
			var prefix int64
			cut := -1
			for i := 1; i < len(path); i++ {
				prev := path[i-1]
				for _, ed := range edges[prev] {
					if ed.to == path[i] {
						prefix += ed.c.max
						break
					}
				}
				if depth[path[i]] == 0 && prefix+yieldT(path[i]) <= req.Budget {
					cut = path[i]
				}
			}
			if cut < 0 {
				return nil, fmt.Errorf("the code at %s does not fit a chunk of %d T (it needs %d T before its next resume point); give the job a longer resume", p.label(c), req.Budget, t)
			}
			cuts[cut] = true
			closeSections()
			split = true
			break
		}
		if !split {
			break
		}
	}

	// Names: the job's entry keeps its name unless it is jumped to.
	list := sorted()
	names := map[int]string{}
	for i, c := range list {
		if c == f.Entry && !entryJumped {
			names[c] = f.Name
			continue
		}
		names[c] = fmt.Sprintf("%s__y%d", f.Name, i)
	}
	done := f.Name + "__done"
	jp := f.Name + "__jp"
	resume := f.Name + "__resume"

	lines := strings.Split(source, "\n")
	yieldBlock := func(target string, at int) []string {
		var store []string
		l := z80effects.Registers(0)
		if at >= 0 {
			l = live[at]
		}
		switch {
		case l&z80effects.HL == 0:
			store = []string{"LD HL, " + target, "LD (" + jp + "+1), HL"}
		case l&z80effects.DE == 0:
			store = []string{"LD DE, " + target, "LD (" + jp + "+1), DE"}
		case l&z80effects.BC == 0:
			store = []string{"LD BC, " + target, "LD (" + jp + "+1), BC"}
		default:
			store = []string{"PUSH HL", "LD HL, " + target, "LD (" + jp + "+1), HL", "POP HL"}
		}
		out := []string{"    ; yield: the job resumes at " + target}
		for _, s := range append(store, "EX AF, AF'", "EXX", "RET") {
			out = append(out, "    "+s)
		}
		return out
	}
	// Edits by line: text inserted before a line, a replaced line, and text
	// appended at the end of a section.
	before := map[int][]string{}
	replace := map[int][]string{}
	sectionEnd := map[int][]string{} // section index -> trampolines
	headerOf := func(name string) []string {
		return []string{fmt.Sprintf("; fun %s() ; background chunk of %s", name, f.Name), name + ":"}
	}
	for _, c := range list {
		if names[c] == f.Name {
			continue
		}
		ln := line(c)
		label, rest := splitLabel(lines[ln-1])
		block := yieldBlock(names[c], c)
		if label != "" {
			block = append([]string{label}, block...)
			replace[ln] = []string{"    " + strings.TrimSpace(rest)}
		}
		before[ln] = append(append(block, headerOf(names[c])...), before[ln]...)
	}
	// Sections in text order: index i of list; the job's header starts
	// section 0 when the entry is not a cut of its own.
	sectionOf := func(pc int) int { return section(list, pc) }
	// The section whose text holds the labels of cut c (just before it).
	holder := func(c int) int {
		i := sectionOf(c)
		if c == f.Entry {
			return -1 // the job's header section, before the entry's cut
		}
		return i - 1
	}
	tramps := 0
	for _, pc := range nodes {
		n := p.Nodes[pc]
		if n.Instr.Kind == RetCC {
			// RET cc: a conditional jump to a yield to __done.
			tramps++
			label := fmt.Sprintf(".%s_yq%d", f.Name, tramps)
			_, rest := splitLabel(lines[n.Line-1])
			ins, _, _ := strings.Cut(rest, ";")
			cc := strings.TrimSpace(strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(ins)), "RET"))
			repl := []string{"    JP " + cc + ", " + label}
			if lb, _ := splitLabel(lines[n.Line-1]); lb != "" {
				repl = append([]string{lb}, repl...)
			}
			replace[n.Line] = repl
			from := sectionOf(pc)
			sectionEnd[from] = append(sectionEnd[from], label+":")
			sectionEnd[from] = append(sectionEnd[from], yieldBlock(done, -1)...)
			continue
		}
		if n.Instr.Kind == Ret {
			block := yieldBlock(done, -1)
			if lb, _ := splitLabel(lines[n.Line-1]); lb != "" {
				block = append([]string{lb}, block...)
			}
			replace[n.Line] = block
			continue
		}
		if n.Instr.Kind != Jump && n.Instr.Kind != JumpCC {
			continue
		}
		v := n.Instr.Target
		if v < 0 || !cuts[v] || v == n.Instr.Next {
			continue
		}
		from := sectionOf(pc)
		if holder(v) == from {
			continue // jumps to the label before the yield block
		}
		// A yield of its own in this section.
		tramps++
		label := fmt.Sprintf(".%s_yq%d", f.Name, tramps)
		_, rest := splitLabel(lines[n.Line-1])
		ins, _, _ := strings.Cut(rest, ";")
		ins = strings.TrimSpace(ins)
		mn := strings.Fields(ins)[0]
		ops := strings.Split(strings.TrimSpace(ins[len(mn):]), ",")
		ops[len(ops)-1] = " " + label
		if strings.EqualFold(mn, "JR") {
			mn = "JRS"
		}
		newIns := mn + " " + strings.TrimSpace(strings.Join(ops, ","))
		if lb, _ := splitLabel(lines[n.Line-1]); lb != "" {
			replace[n.Line] = []string{lb, "    " + newIns}
		} else {
			replace[n.Line] = []string{"    " + newIns}
		}
		sectionEnd[from] = append(sectionEnd[from], label+":")
		sectionEnd[from] = append(sectionEnd[from], yieldBlock(names[v], v)...)
	}
	// Each section ends just before the next cut's yield block (which ends
	// in RET); the last at the end of the job's text.
	_, end := (&balancer{a: a, f: f, lines: lines}).funcLines()
	for i := range list {
		if i == 0 {
			continue
		}
		ln := line(list[i])
		// Insert the previous section's trampolines after the yield block
		// of this cut: they follow its RET.
		blk := before[ln]
		hdr := len(blk) - 2 // the header and label of the new chunk
		blk = append(append(append([]string(nil), blk[:hdr]...), sectionEnd[i-1]...), blk[hdr:]...)
		before[ln] = blk
	}
	var out []string
	for i, l := range lines {
		ln := i + 1
		if b, ok := before[ln]; ok {
			out = append(out, b...)
		}
		if r, ok := replace[ln]; ok {
			out = append(out, r...)
		} else {
			out = append(out, l)
		}
		if ln == end {
			out = append(out, sectionEnd[len(list)-1]...)
			out = append(out, backgroundTail(f.Name, done, jp, resume, list, names)...)
		}
	}

	// RetLive of each chunk: the caller's main set, and in the alternate set
	// what the chunks it yields to read.
	mainAll := allRegisters &^ (z80effects.AFAlt | z80effects.BCAlt | z80effects.DEAlt | z80effects.HLAlt)
	retLive := func(c int) z80effects.Registers {
		var next z80effects.Registers
		seen := map[int]bool{}
		var visit func(pc int)
		visit = func(pc int) {
			if seen[pc] {
				return
			}
			seen[pc] = true
			for _, ed := range edges[pc] {
				switch {
				case ed.to < 0:
				case cuts[ed.to]:
					next |= live[ed.to]
				default:
					visit(ed.to)
				}
			}
		}
		visit(c)
		return mainAll | swapBanks(next&(z80effects.AF|z80effects.BC|z80effects.DE|z80effects.HL), z80effects.AF|z80effects.BC|z80effects.DE|z80effects.HL)
	}
	res := &BackgroundResult{Source: strings.Join(out, "\n"), Resume: resume, Longest: maxT}
	if entryJumped {
		res.Chunks = append(res.Chunks, BackgroundChunk{Name: f.Name, RetLive: mainAll | swapBanks(live[f.Entry]&(z80effects.AF|z80effects.BC|z80effects.DE|z80effects.HL), z80effects.AF|z80effects.BC|z80effects.DE|z80effects.HL)})
	}
	for _, c := range list {
		res.Chunks = append(res.Chunks, BackgroundChunk{Name: names[c], RetLive: retLive(c)})
	}
	res.Chunks = append(res.Chunks, BackgroundChunk{Name: done, RetLive: mainAll})
	return res, nil
}

// backgroundTail is the __done chunk and the resume function.
func backgroundTail(job, done, jp, resume string, list []int, names map[int]string) []string {
	targets := []string{}
	for _, c := range list {
		targets = append(targets, names[c])
	}
	if names[list[0]] != job {
		targets = append([]string{job}, targets...)
	}
	targets = append(targets, done)
	return []string{
		"",
		fmt.Sprintf("; fun %s() ; background chunk of %s: the job has finished", done, job),
		done + ":",
		"    EX AF, AF'",
		"    EXX",
		"    RET",
		"",
		fmt.Sprintf("; fun %s() ; resumes the background job %s (its registers live in the alternate set)", resume, job),
		resume + ":",
		"    EXX",
		"    EX AF, AF'",
		"    ; @dispatch " + jp + " " + strings.Join(targets, " "),
		jp + ":",
		"    JP " + job,
	}
}

// CheckAltSetFree proves that the function name, and every function it
// reaches by CALL or JP on the final image, leaves the alternate register
// set alone: no EXX and no EX AF,AF'. A background job keeps its registers
// there between resumes. Functions in skip (the job's resume function and
// chunks) are not followed. A transfer whose target is not a known function
// entry (an indirect jump, a restart, a jump into another function's body)
// is refused, since what it runs is unknown.
func CheckAltSetFree(p *Program, name string, skip map[string]bool) error {
	a := newAnalyzer(p, Facts{})
	root := p.Func(name)
	if root == nil {
		return fmt.Errorf("not in the final image")
	}
	seen := map[*Func]bool{root: true}
	via := map[*Func]string{root: ""}
	work := []*Func{root}
	for len(work) > 0 {
		f := work[len(work)-1]
		work = work[:len(work)-1]
		where := func() string {
			if f == root {
				return ""
			}
			return fmt.Sprintf("calls %s%s, which ", f.Name, via[f])
		}
		for _, pc := range a.reach(f) {
			n := p.Nodes[pc]
			if sw, ok := bankSwap(n); ok {
				what := "EXX"
				if sw == z80effects.AF {
					what = "EX AF,AF'"
				}
				return fmt.Errorf("%suses %s at %s; the background job keeps its registers in the alternate set", where(), what, p.label(pc))
			}
			for _, e := range a.rawAll(f, n) {
				switch {
				case e.callee >= 0:
					g := p.entries[e.callee]
					if g == nil {
						return fmt.Errorf("%scalls $%04X at %s, which is no function of the image; the alternate set cannot be proved free", where(), e.callee, p.label(pc))
					}
					if g.Alias != nil {
						g = g.Alias
					}
					if skip[g.Name] || seen[g] {
						continue
					}
					seen[g] = true
					via[g] = fmt.Sprintf(" (from %s)", f.Name)
					work = append(work, g)
				case e.reason != "" && n.Instr.Kind != BlockRepeat && n.Instr.Kind != Halt:
					return fmt.Errorf("%shas a transfer with no known target at %s (%s); the alternate set cannot be proved free", where(), p.label(pc), e.reason)
				}
			}
		}
	}
	return nil
}
