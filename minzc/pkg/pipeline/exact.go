package pipeline

import (
	"fmt"
	"strings"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/wcet"
	"github.com/minz/minzc/pkg/z80asm"
	"github.com/minz/minzc/pkg/z80effects"
)

// Exact time (docs/Exact_Time.md): delay(N) fillers and @exact balancing
// happen on the final Z80 image, after allocation, peephole and branch
// relaxation, so that the cost report (ADR 0057) proves what runs.

// maxExactRounds bounds the balance-assemble iterations. Each round fixes
// every branch it can; later rounds only see costs moved by rewritten
// branches (RET cc, JR promoted to JP).
const maxExactRounds = 24

// compileTimed is compileHIRSteps followed by exact-time finishing.
func compileTimed(hm *hir.Module, opts ...Options) (Steps, error) {
	opt := DefaultOptions()
	if len(opts) > 0 {
		opt = opts[0]
	}
	exact := exactFuncs(hm)
	timed := len(exact) > 0 || hm != nil && hm.UsesDelay
	if timed && (opt.Backend == "ez80" || opt.wide24()) {
		where := ""
		if len(exact) > 0 {
			where = exact[0].Exact.Pos() + ": " + exact[0].Name + ": "
		}
		return Steps{}, fmt.Errorf("%s@exact and delay(N) support -b z80 and -b z80n; -b ez80 has other timings and is not supported yet", where)
	}
	s, err := compileHIRSteps(hm, opts...)
	// s.timing: a variant search returns a product compiled (and finished)
	// through CompileHIRSteps already.
	if err != nil || !timed || s.timing || opt.SkipZ80Emission || s.Assembly == "" || !z80Image(opt) {
		return s, err
	}
	if err := finishTiming(&s, exact); err != nil {
		return s, err
	}
	return s, nil
}

// exactFuncs returns the @exact functions of hm in source order.
func exactFuncs(hm *hir.Module) []*hir.Func {
	var out []*hir.Func
	if hm == nil {
		return nil
	}
	for _, f := range hm.Funcs {
		if f != nil && f.Exact != nil {
			out = append(out, f)
		}
	}
	return out
}

// assembleForTiming assembles s.Assembly at the cost report's origin.
func assembleForTiming(s *Steps) (string, *z80asm.Result, *wcet.Program, error) {
	source := "ORG 0x8000\n" + s.Assembly
	r, err := newZ80Assembler(s.z80n).AssembleString(source)
	if err != nil {
		return "", nil, nil, err
	}
	if len(r.Errors) > 0 {
		return "", nil, nil, fmt.Errorf("%v", r.Errors)
	}
	prog, err := wcet.Build(source, r, 0x8000, s.z80n)
	if err != nil {
		return "", nil, nil, err
	}
	return source, r, prog, nil
}

// applyTimingEdits applies edits to the text assembleForTiming used.
func applyTimingEdits(s *Steps, source string, edits []wcet.ExactEdit) {
	text := wcet.ApplyExactEdits(source, edits)
	s.Assembly = strings.TrimPrefix(text, "ORG 0x8000\n")
}

// finishTiming expands delay(N) markers and balances every @exact function.
func finishTiming(s *Steps, exact []*hir.Func) error {
	s.timing = true
	live := returnLiveness(s.Assembly)
	retLive := func(name string) z80effects.Registers {
		if r, ok := live[name]; ok {
			return r
		}
		return wcetAllRegisters
	}
	if wcet.HasDelays(s.Assembly) {
		source, _, prog, err := assembleForTiming(s)
		if err != nil {
			return fmt.Errorf("delay: %w", err)
		}
		edits, err := wcet.ExpandDelays(prog, source, retLive)
		if err != nil {
			return err
		}
		applyTimingEdits(s, source, edits)
	}
	if s.SandboxAssembly != "" && wcet.HasDelays(s.SandboxAssembly) {
		// The assertion sandbox runs the same code: give it the same delays.
		sb := Steps{Assembly: s.SandboxAssembly, z80n: s.z80n}
		source, _, prog, err := assembleForTiming(&sb)
		if err == nil {
			if edits, err := wcet.ExpandDelays(prog, source, retLive); err == nil {
				applyTimingEdits(&sb, source, edits)
				s.SandboxAssembly = sb.Assembly
			}
		}
	}
	if len(exact) == 0 {
		return nil
	}
	weave := wcet.HasTimed(s.Assembly)
	if weave {
		// @at statements: balance branches only, weave each timed region
		// into the time its region leaves, then balance as usual.
		if _, err := balanceExact(s, exact, retLive, true, false); err != nil {
			return err
		}
		if err := weaveExact(s, exact, retLive); err != nil {
			return err
		}
	}
	costs, err := balanceExact(s, exact, retLive, false, weave)
	if err != nil {
		return err
	}
	// The proof is the cost report of the product, like any budget.
	report, err := CostReport(*s)
	if err != nil {
		return err
	}
	var errs []string
	for _, f := range exact {
		c, ok := report.Function(f.Name)
		switch {
		case !ok:
			errs = append(errs, fmt.Sprintf("%s: %s: @exact: not in the final image", f.Exact.Pos(), f.Name))
		case c.Max == nil:
			errs = append(errs, fmt.Sprintf("%s: %s: @exact: no bound: %s", f.Exact.Pos(), f.Name, strings.Join(c.Reasons, "; ")))
		case c.Min != *c.Max:
			errs = append(errs, fmt.Sprintf("%s: %s: @exact: the cost report gives %d..%d T", f.Exact.Pos(), f.Name, c.Min, *c.Max))
		case f.Exact.Target > 0 && *c.Max != f.Exact.Target:
			errs = append(errs, fmt.Sprintf("%s: %s: @exact(%d): the cost report gives %d T", f.Exact.Pos(), f.Name, f.Exact.Target, *c.Max))
		case *c.Max != costs[f.Name]:
			errs = append(errs, fmt.Sprintf("%s: %s: @exact: balanced to %d T, the cost report gives %d T", f.Exact.Pos(), f.Name, costs[f.Name], *c.Max))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	var timed map[string][]wcet.TimedResult
	if weave {
		if timed, err = checkTimed(s, exact, retLive); err != nil {
			return err
		}
	}
	s.Exact = costs
	s.Timed = timed
	s.Assembly = annotateExact(s.Assembly, costs, timed)
	return nil
}

// balanceExact runs balancing rounds until every @exact function is
// balanced; noTarget balances branches only (before weaving), weaved
// numbers the labels of the pass after it apart.
func balanceExact(s *Steps, exact []*hir.Func, retLive func(string) z80effects.Registers, noTarget, weaved bool) (map[string]int64, error) {
	costs := map[string]int64{}
	done := map[string]bool{}
	for round := 1; len(done) < len(exact); round++ {
		if round > maxExactRounds {
			f := exact[0]
			return nil, fmt.Errorf("%s: %s: @exact: balancing did not settle after %d rounds", f.Exact.Pos(), f.Name, maxExactRounds)
		}
		source, _, prog, err := assembleForTiming(s)
		if err != nil {
			f := exact[0]
			return nil, fmt.Errorf("%s: %s: @exact: %w", f.Exact.Pos(), f.Name, err)
		}
		facts := imageCostFacts(*s, prog)
		pending := map[string]bool{}
		for _, f := range exact {
			if !done[f.Name] {
				pending[f.Name] = true
			}
		}
		var edits []wcet.ExactEdit
		var errs []string
		progress := false
		for _, f := range exact {
			if done[f.Name] {
				continue
			}
			// Labels of the pass after weaving must not repeat those of the
			// pass before it.
			r := round
			if weaved {
				r += maxExactRounds
			}
			res, err := wcet.Balance(prog, facts, source, wcet.ExactRequest{Name: f.Name, RetLive: retLive(f.Name), Target: f.Exact.Target, Round: r, Pending: pending, NoTarget: noTarget})
			switch {
			case err != nil:
				errs = append(errs, fmt.Sprintf("%s: %s: @exact: %v", f.Exact.Pos(), f.Name, err))
			case res.Waiting:
			case len(res.Edits) == 0:
				costs[f.Name], done[f.Name], progress = res.Cost, true, true
			default:
				edits, progress = append(edits, res.Edits...), true
			}
		}
		if len(errs) > 0 {
			return nil, fmt.Errorf("%s", strings.Join(errs, "\n"))
		}
		if !progress {
			f := exact[0]
			return nil, fmt.Errorf("%s: %s: @exact: the @exact functions call each other in a cycle", f.Exact.Pos(), f.Name)
		}
		if len(edits) > 0 {
			applyTimingEdits(s, source, edits)
		}
	}
	return costs, nil
}

// weaveExact reorders the timed regions of every @exact function (one pass
// over the balanced product: regions do not overlap).
func weaveExact(s *Steps, exact []*hir.Func, retLive func(string) z80effects.Registers) error {
	source, _, prog, err := assembleForTiming(s)
	if err != nil {
		f := exact[0]
		return fmt.Errorf("%s: %s: @exact: %w", f.Exact.Pos(), f.Name, err)
	}
	facts := imageCostFacts(*s, prog)
	var edits []wcet.WeaveEdit
	var errs []string
	for _, f := range exact {
		e, err := wcet.Weave(prog, facts, source, wcet.ExactRequest{Name: f.Name, RetLive: retLive(f.Name), Target: f.Exact.Target})
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %s: @at: %v", f.Exact.Pos(), f.Name, err))
			continue
		}
		edits = append(edits, e...)
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	s.Assembly = strings.TrimPrefix(wcet.ApplyWeaveEdits(source, edits), "ORG 0x8000\n")
	return nil
}

// checkTimed proves the anchor of every timed statement on the product.
func checkTimed(s *Steps, exact []*hir.Func, retLive func(string) z80effects.Registers) (map[string][]wcet.TimedResult, error) {
	source, _, prog, err := assembleForTiming(s)
	if err != nil {
		return nil, err
	}
	facts := imageCostFacts(*s, prog)
	out := map[string][]wcet.TimedResult{}
	var errs []string
	for _, f := range exact {
		res, err := wcet.CheckTimed(prog, facts, source, wcet.ExactRequest{Name: f.Name, RetLive: retLive(f.Name), Target: f.Exact.Target})
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %s: @at: %v", f.Exact.Pos(), f.Name, err))
			continue
		}
		if len(res) > 0 {
			out[f.Name] = res
		}
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return out, nil
}

// wcetAllRegisters keeps every register live.
const wcetAllRegisters = z80effects.A | z80effects.F | z80effects.BC | z80effects.DE | z80effects.HL |
	z80effects.IX | z80effects.IY | z80effects.I | z80effects.R | z80effects.SP |
	z80effects.AFAlt | z80effects.BCAlt | z80effects.DEAlt | z80effects.HLAlt

// returnLiveness reads, from each "; fun" header of the assembly, what its
// caller may still read after it returns: the results and every register
// the clobber list leaves out. A header without a clobber list keeps
// everything live.
func returnLiveness(asm string) map[string]z80effects.Registers {
	out := map[string]z80effects.Registers{}
	for _, line := range strings.Split(asm, "\n") {
		if !strings.HasPrefix(line, "; fun ") {
			continue
		}
		rest := strings.TrimPrefix(line, "; fun ")
		name, _, _ := strings.Cut(rest, "(")
		name = strings.TrimSpace(name)
		sig, clob, ok := strings.Cut(rest, "; clobbers:")
		if !ok {
			out[name] = wcetAllRegisters
			continue
		}
		var clobbered z80effects.Registers
		for _, r := range strings.Split(clob, ",") {
			r = strings.TrimSpace(r)
			if r == "" {
				continue
			}
			reg := z80effects.Register(r)
			if reg == 0 {
				// An unknown name: assume nothing is dead.
				clobbered = 0
				break
			}
			clobbered |= reg
		}
		live := wcetAllRegisters &^ clobbered
		// Results: "-> T = REG" or "-> (T = REG, ...)"; a flag result
		// "F.NZ" keeps F.
		if _, ret, ok := strings.Cut(sig, "->"); ok {
			for _, part := range strings.Split(ret, "=")[1:] {
				words := strings.FieldsFunc(part, func(r rune) bool { return r == ',' || r == ')' || r == ' ' || r == ';' })
				if len(words) == 0 {
					live = wcetAllRegisters
					continue
				}
				word := words[0]
				if strings.HasPrefix(word, "F.") || word == "CY" {
					live |= z80effects.F
					continue
				}
				if reg := z80effects.Register(word); reg != 0 {
					live |= reg
				} else {
					live = wcetAllRegisters
				}
			}
		}
		out[name] = live
	}
	return out
}

// annotateExact adds an "; exact:" line under the header of each @exact
// function.
func annotateExact(asm string, costs map[string]int64, timed map[string][]wcet.TimedResult) string {
	lines := strings.SplitAfter(asm, "\n")
	var b strings.Builder
	for _, line := range lines {
		b.WriteString(line)
		if !strings.HasPrefix(line, "; fun ") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(line, "; fun "), "(")
		c, ok := costs[strings.TrimSpace(name)]
		if !ok {
			continue
		}
		if !strings.HasSuffix(line, "\n") {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "; exact: %d T per call (balanced on the final image)\n", c)
		for _, t := range timed[strings.TrimSpace(name)] {
			rel := ""
			if t.After != nil {
				rel = fmt.Sprintf(", %d T after %s", t.After.Dist, t.After.Mark)
			}
			fmt.Fprintf(&b, "; timed: %s %s: %s starts at %d T%s (woven)\n", t.Pos, t.Attributes(), t.Anchor, t.T, rel)
		}
	}
	return b.String()
}

// attachExact adds the exact costs of s to the report.
func attachExact(r *wcet.Report, s Steps) {
	for i := range r.Functions {
		if c, ok := s.Exact[r.Functions[i].Name]; ok {
			v := c
			r.Functions[i].Exact = &v
		}
		r.Functions[i].Timed = s.Timed[r.Functions[i].Name]
	}
}
