package pipeline

import (
	"fmt"
	"sort"

	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/wcet"
)

// CostReport bounds the T-states of every function of the final image
// (docs/Cost_Report.md, ADR 0057). It reads the same assembled listing as
// the static variant scorer through the shared decoder (wcet.Decode) and
// takes loop trip counts only from proofs: StaticLoop facts mapped to the
// emitted labels exactly as the scorer maps them (staticLoopFacts), bodies of
// top-tested loops whose test moved to the latch (loopBodyFacts, the
// scorer's rotated loops and their DJNZ form), and DJNZ loops whose counter
// enters as a constant (djnzConstantTrips).
func CostReport(s Steps) (*wcet.Report, error) {
	if s.target().Has(mir2.FeatWide24) || s.ez80Body != "" {
		return nil, fmt.Errorf("cost report: -b ez80 is not supported yet")
	}
	if s.Assembly == "" {
		return nil, fmt.Errorf("cost report: no Z80 assembly was produced")
	}
	source := "ORG 0x8000\n" + s.Assembly
	assembled, err := newZ80Assembler(s.z80n).AssembleString(source)
	if err != nil {
		return nil, fmt.Errorf("cost report: %w", err)
	}
	if len(assembled.Errors) > 0 {
		return nil, fmt.Errorf("cost report: %v", assembled.Errors)
	}
	prog, err := wcet.Build(source, assembled, 0x8000, s.z80n)
	if err != nil {
		return nil, fmt.Errorf("cost report: %w", err)
	}
	// The scorer's label mapping reads only symbols and instruction owners.
	// Take them from the decoded program: assembleVariant refuses some
	// listings (data with a colon in a string) that the report handles.
	im := &variantImage{symbols: prog.Symbols, nodes: map[int]variantInstruction{}}
	for pc, n := range prog.Nodes {
		if n.Owner != nil {
			im.nodes[pc] = variantInstruction{owner: n.Owner.Name}
		}
	}
	facts := wcet.Facts{Loops: map[int]wcet.LoopBound{}, Guards: map[int]int{}}
	if s.MIR2Module != nil {
		for _, f := range s.MIR2Module.Funcs {
			if f.Attrs.IsExtern {
				continue
			}
			im.costFacts(f, facts)
		}
	}
	target := "z80"
	if s.z80n {
		target = "z80n"
	}
	return wcet.Analyze(prog, facts, target), nil
}

// costFacts adds f's proved loop bounds. An address with two different
// proofs keeps neither, so its loop stays unbounded.
func (im *variantImage) costFacts(f *mir2.Func, facts wcet.Facts) {
	conflict := map[int]bool{}
	put := func(pc int, b wcet.LoopBound) {
		if old, ok := facts.Loops[pc]; ok && old != b || conflict[pc] {
			conflict[pc] = true
			delete(facts.Loops, pc)
			return
		}
		facts.Loops[pc] = b
	}
	static := map[int]bool{}
	if loops, ok := im.staticLoopFacts(f); ok {
		for pc, fact := range loops {
			if fact.Trips >= 0 {
				put(pc, wcet.LoopBound{Trips: fact.Trips, Counted: fact.Counted})
				static[pc] = true
			}
		}
	}
	for pc, entry := range im.loopBodyFacts(f) {
		// As in the scorer, a body fact applies only where the address has
		// no fact of its own.
		if _, own := facts.Loops[pc]; own || static[pc] {
			continue
		}
		put(pc, wcet.LoopBound{Trips: entry.fact.Trips, Counted: true})
		if h := im.labelAddresses(f, entry.head); len(h) == 1 {
			facts.Guards[pc] = h[0]
		}
	}
	for label, trips := range djnzConstantTrips(f) {
		for _, pc := range im.labelAddresses(f, label) {
			if b, ok := facts.Loops[pc]; ok && static[pc] {
				// Both are proofs; keep the smaller bound.
				if trips < b.Trips {
					facts.Loops[pc] = wcet.LoopBound{Trips: trips, Counted: true}
				}
				continue
			}
			put(pc, wcet.LoopBound{Trips: trips, Counted: true})
		}
	}
}

type loopBodyFact struct {
	fact mir2.StaticLoop
	head string
}

// loopBodyFacts generalizes rotatedLoopFacts to every emitted shape of a
// top-tested loop. For a while loop H with a proved positive trip count n
// whose in-loop successor S has H as its only predecessor and no fact of its
// own, S runs exactly n times per entry into the loop. When the emitted
// natural loop is headed by S's label (H's test rotated to the latch, or
// replaced by a DJNZ there), its header runs n times per entry, so its back
// edge is taken n-1 times: a bottom-tested (Counted) fact at S. When the
// emitted loop is still headed by H, S heads no loop and the fact is unused.
// The rotation marker the scorer requires is not needed for this argument;
// the conditions on H and S are the scorer's.
func (im *variantImage) loopBodyFacts(f *mir2.Func) map[int]loopBodyFact {
	out := map[int]loopBodyFact{}
	bad := map[int]bool{}
	preds := map[string]int{}
	for _, b := range f.Blocks {
		if b.Term != nil {
			for _, s := range b.Term.Successors() {
				preds[s]++
			}
		}
	}
	for _, l := range mir2.AnalyzeNaturalLoops(f) {
		fact, ok := f.StaticLoops[l.Header.Label]
		if !ok || fact.Counted || fact.Trips <= 0 || l.Header.Term == nil {
			continue
		}
		var body string
		for _, s := range l.Header.Term.Successors() {
			if l.Blocks[s] && s != l.Header.Label {
				if body != "" && body != s {
					body = ""
					break
				}
				body = s
			}
		}
		if body == "" || preds[body] != 1 {
			continue
		}
		if _, own := f.StaticLoops[body]; own {
			continue
		}
		for _, pc := range im.labelAddresses(f, body) {
			if old, exists := out[pc]; exists && (old.fact != fact || old.head != l.Header.Label) {
				bad[pc] = true
			}
			out[pc] = loopBodyFact{fact: fact, head: l.Header.Label}
		}
	}
	for pc := range bad {
		delete(out, pc)
	}
	return out
}

// djnzConstantTrips returns, per DJNZ loop body label, the number of body
// executions when every entry into the loop passes the same constant
// counter. DJNZ decrements B and repeats while it is non-zero, so a counter
// N runs the body N times (256 for N = 0) and its back edge at most N-1
// times; an early exit only shortens that. The loop is the body block plus
// every block that reaches the DJNZ latch without passing the body; the
// latch must decrement the body's own counter parameter, and the only
// in-loop edge into the body must be the DJNZ back edge.
func djnzConstantTrips(f *mir2.Func) map[string]int64 {
	out := map[string]int64{}
	consts := map[mir2.Reg]int64{}
	preds := map[string][]*mir2.Block{}
	for _, b := range f.Blocks {
		for _, in := range b.Insts {
			if in.Op == mir2.OpConst {
				consts[in.Dst] = in.Imm
			}
		}
		if b.Term == nil {
			continue
		}
		seen := map[string]bool{}
		for _, s := range b.Term.Successors() {
			if !seen[s] {
				seen[s] = true
				preds[s] = append(preds[s], b)
			}
		}
	}
	labels := make([]string, 0)
	latches := map[string][]*mir2.Block{}
	for _, b := range f.Blocks {
		if t, ok := b.Term.(*mir2.TermDJNZ); ok {
			if _, seen := latches[t.Body]; !seen {
				labels = append(labels, t.Body)
			}
			latches[t.Body] = append(latches[t.Body], b)
		}
	}
	sort.Strings(labels)
	for _, label := range labels {
		if len(latches[label]) != 1 {
			continue
		}
		latch := latches[label][0]
		t := latch.Term.(*mir2.TermDJNZ)
		body := f.BlockByLabel(label)
		if body == nil || len(body.Params) == 0 || body.Params[0].Dst != t.Counter || t.Exit == label {
			continue
		}
		members := map[string]bool{label: true}
		stack := []*mir2.Block{latch}
		for len(stack) > 0 {
			b := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if members[b.Label] {
				continue
			}
			members[b.Label] = true
			stack = append(stack, preds[b.Label]...)
		}
		trips, ok := int64(-1), true
		for _, p := range preds[label] {
			if p == latch {
				continue
			}
			if members[p.Label] {
				ok = false
				break
			}
			p.Term.ForEachEdge(func(target string, args []mir2.Reg, offset int) {
				if target != label {
					return
				}
				if offset != 0 || len(args) == 0 {
					ok = false
					return
				}
				v, known := consts[args[0]]
				if !known {
					ok = false
					return
				}
				n := v & 0xff
				if n == 0 {
					n = 256
				}
				if trips >= 0 && trips != n {
					ok = false
				}
				trips = n
			})
			if !ok {
				break
			}
		}
		if ok && trips > 0 {
			out[label] = trips
		}
	}
	return out
}
