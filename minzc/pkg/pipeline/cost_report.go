package pipeline

import (
	"fmt"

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
	facts := imageCostFacts(s, prog)
	target := "z80"
	if s.z80n {
		target = "z80n"
	}
	report := wcet.Analyze(prog, facts, target)
	attachBudgets(report, s)
	attachExact(report, s)
	return report, nil
}

// imageCostFacts returns the loop proofs of s mapped onto the decoded image.
func imageCostFacts(s Steps, prog *wcet.Program) wcet.Facts {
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
	facts.FlagPrune = s.timing
	return facts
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
			if trips := costTrips(fact); trips >= 0 {
				put(pc, wcet.LoopBound{Trips: trips, Counted: fact.Counted})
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
		put(pc, wcet.LoopBound{Trips: costTrips(entry.fact), Counted: true})
		if h := im.labelAddresses(f, entry.head); len(h) == 1 {
			facts.Guards[pc] = h[0]
		}
	}
	for label, trips := range mir2.DJNZConstantTrips(f) {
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

// costTrips is the trip count of a StaticLoop fact for the cost report:
// Trips, or else CallTrips (the same proof for a loop whose body makes direct
// calls of capture-free functions, which cannot write its induction
// variable; the calls themselves are costed like any other). -1 when unknown.
func costTrips(fact mir2.StaticLoop) int64 {
	if fact.Trips >= 0 {
		return fact.Trips
	}
	if fact.CallProof && fact.CallTrips >= 0 {
		return fact.CallTrips
	}
	return -1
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
		if !ok || fact.Counted || costTrips(fact) <= 0 || l.Header.Term == nil {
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
