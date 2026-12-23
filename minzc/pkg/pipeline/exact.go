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
	jobs := backgroundFuncs(hm)
	timed := len(exact) > 0 || len(jobs) > 0 || hm != nil && hm.UsesDelay
	if err := checkWeaveNames(hm, exact, jobs); err != nil {
		return Steps{}, err
	}
	costofs, err := checkCostof(hm, exact)
	if err != nil {
		return Steps{}, err
	}
	if len(costofs) > 0 && !z80Image(opt) {
		return Steps{}, fmt.Errorf("costof(%s): the exact cost exists for -b z80 and -b z80n images only", costofs[0])
	}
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
	if err := finishTiming(&s, exact, jobs); err != nil {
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

// backgroundFuncs returns the @background functions of hm in source order.
func backgroundFuncs(hm *hir.Module) []*hir.Func {
	var out []*hir.Func
	if hm == nil {
		return nil
	}
	for _, f := range hm.Funcs {
		if f != nil && f.Background != nil {
			out = append(out, f)
		}
	}
	return out
}

// checkWeaveNames refuses @weave(job) of a function that is not
// @background.
func checkWeaveNames(hm *hir.Module, exact, jobs []*hir.Func) error {
	names := map[string]bool{}
	for _, j := range jobs {
		names[j.Name] = true
	}
	for _, f := range exact {
		if w := f.Exact.Weave; w != "" && !names[w] {
			return fmt.Errorf("%s: %s: @weave(%s): %s is not a @background function", f.Exact.Pos(), f.Name, w, w)
		}
	}
	if len(names) == 0 || hm == nil {
		return nil
	}
	for _, f := range hm.Funcs {
		if f == nil || f.Body == nil {
			continue
		}
		var bad string
		hir.WalkCalls(f.Body, func(c *hir.CallExpr) {
			if names[c.Fn] && bad == "" {
				bad = c.Fn
			}
		})
		if bad != "" {
			for _, j := range jobs {
				if j.Name == bad {
					return fmt.Errorf("%s: %s: @background: %s calls it; a background job runs only through the gaps of the functions that @weave it", j.Background.Pos(), j.Name, f.Name)
				}
			}
		}
	}
	return nil
}

// checkCostof finds the costof(f) uses of hm and refuses those whose f is
// not @exact, and those that would make f's cost depend on itself: used in
// f, or in a function f calls (directly or not). It returns the f's.
func checkCostof(hm *hir.Module, exact []*hir.Func) ([]string, error) {
	if hm == nil {
		return nil, nil
	}
	// Only modules that hold a costof symbol are walked (the walk assumes
	// well-formed HIR, which the verifier checks later).
	used := false
	for _, g := range hm.Globals {
		used = used || strings.HasPrefix(g.Name, costofPrefix)
	}
	if !used {
		return nil, nil
	}
	isExact := map[string]bool{}
	for _, f := range exact {
		isExact[f.Name] = true
	}
	calls := map[string]map[string]bool{}
	type use struct{ in, of string }
	var uses []use
	for _, f := range hm.Funcs {
		if f == nil || f.Body == nil {
			continue
		}
		calls[f.Name] = map[string]bool{}
		hir.WalkCalls(f.Body, func(c *hir.CallExpr) { calls[f.Name][c.Fn] = true })
		hir.WalkAddrOf(f.Body, func(a *hir.AddrOfExpr) {
			if of, ok := strings.CutPrefix(a.Sym, costofPrefix); ok {
				uses = append(uses, use{f.Name, of})
			}
		})
	}
	var names []string
	seen := map[string]bool{}
	for _, u := range uses {
		if !isExact[u.of] {
			return nil, fmt.Errorf("%s: costof(%s): %s is not an @exact function; costof needs a function whose every call takes the same time", u.in, u.of, u.of)
		}
		reach := map[string]bool{}
		var visit func(string)
		visit = func(n string) {
			if reach[n] {
				return
			}
			reach[n] = true
			for c := range calls[n] {
				visit(c)
			}
		}
		visit(u.of)
		if reach[u.in] {
			who := "itself"
			if u.in != u.of {
				who = u.in + ", which " + u.of + " calls"
			}
			return nil, fmt.Errorf("%s: costof(%s) is used in %s: the cost of %s would depend on its own value; use it outside %s and its callees", u.in, u.of, who, u.of, u.of)
		}
		if !seen[u.of] {
			seen[u.of] = true
			names = append(names, u.of)
		}
	}
	return names, nil
}

// costofPrefix matches nanz.CostofPrefix.
const costofPrefix = "costof__"

// fillCostof sets each costof__f EQU to f's exact cost.
func fillCostof(asm string, costs map[string]int64) (string, error) {
	lines := strings.Split(asm, "\n")
	for i, l := range lines {
		name, rest, ok := strings.Cut(l, " ")
		if !strings.HasPrefix(name, costofPrefix) || !ok || !strings.HasPrefix(strings.TrimSpace(rest), "EQU") {
			continue
		}
		f := strings.TrimPrefix(name, costofPrefix)
		c, ok := costs[f]
		if !ok {
			return "", fmt.Errorf("costof(%s): %s has no exact cost in the image", f, f)
		}
		lines[i] = fmt.Sprintf("%s    EQU  %d ; costof(%s): exact T per call", name, c, f)
	}
	return strings.Join(lines, "\n"), nil
}

// resumeInfo is how a woven function resumes its background job.
type resumeInfo struct {
	t    int64
	call string
}

// timingCtx carries what every balancing request of finishTiming shares.
type timingCtx struct {
	retLive  func(string) z80effects.Registers
	override map[string]z80effects.Registers
	resume   map[string]resumeInfo // job name -> resume
	round    int                   // label numbering base of the next pass
	bgRound  int                   // the same for the passes over background chunks
}

func (c *timingCtx) request(f *hir.Func) wcet.ExactRequest {
	live := c.retLive(f.Name)
	if r, ok := c.override[f.Name]; ok {
		live = r
	}
	req := wcet.ExactRequest{Name: f.Name, RetLive: live, Target: f.Exact.Target}
	if r, ok := c.resume[f.Exact.Weave]; ok && f.Exact.Weave != "" {
		req.ResumeT, req.ResumeCall = r.t, r.call
	}
	return req
}

// nextRound returns a fresh label numbering base for one balancing pass.
func (c *timingCtx) nextRound() int {
	r := c.round
	c.round += maxExactRounds
	return r
}

// background switches the label numbering to the background passes (whose
// labels never meet the others') until the returned function is called.
func (c *timingCtx) background() func() {
	if c.bgRound == 0 {
		c.bgRound = 1000
	}
	old := c.round
	c.round = c.bgRound
	return func() { c.bgRound, c.round = c.round, old }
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

// finishTiming expands delay(N) markers, cuts every @background job into
// exact chunks and balances every @exact function.
func finishTiming(s *Steps, exact, jobs []*hir.Func) error {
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
	ctx := &timingCtx{retLive: retLive, override: map[string]z80effects.Registers{}, resume: map[string]resumeInfo{}}
	background := map[string]*wcet.BackgroundCost{}
	for _, job := range jobs {
		chunks, info, err := buildBackground(s, job, ctx)
		if err != nil {
			return err
		}
		exact = append(exact, chunks...)
		background[job.Name] = info
	}
	if len(exact) == 0 {
		return nil
	}
	weave := wcet.HasTimed(s.Assembly)
	if weave {
		// @at statements: balance branches only, weave each timed region
		// into the time its region leaves, then balance as usual.
		if _, err := balanceExact(s, exact, ctx, true); err != nil {
			return err
		}
		if err := weaveExact(s, exact, ctx); err != nil {
			return err
		}
	}
	costs, err := balanceExact(s, exact, ctx, false)
	if err != nil {
		return err
	}
	if err := checkWovenRegisters(s, exact); err != nil {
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
		if timed, err = checkTimed(s, exact, ctx); err != nil {
			return err
		}
	}
	for name, b := range background {
		if b.Chunks != nil {
			r, ok := report.Function(b.ResumeFunc)
			if !ok || r.Max == nil || r.Min != *r.Max || *r.Max+17 != b.Resume {
				return fmt.Errorf("%s: @background: the cost report does not prove one cost for %s (%v)", name, b.ResumeFunc, r.Reasons)
			}
		}
	}
	s.Exact = costs
	s.Timed = timed
	s.Background = background
	s.Assembly = annotateExact(s.Assembly, costs, timed)
	s.Assembly = annotateBackground(s.Assembly, background)
	if s.Assembly, err = fillCostof(s.Assembly, costs); err != nil {
		return err
	}
	if s.SandboxAssembly != "" {
		// The assertion sandbox reads the same values.
		if sb, err := fillCostof(s.SandboxAssembly, costs); err == nil {
			s.SandboxAssembly = sb
		}
	}
	return nil
}

// buildBackground cuts job into chunks, balances them to one exact cost
// and returns them as exact functions, with the resume its woven functions
// use. With @background(N) the chunks are cut to fit N; without, they are
// cut where the code requires it and the longest chunk sets the cost.
func buildBackground(s *Steps, job *hir.Func, ctx *timingCtx) ([]*hir.Func, *wcet.BackgroundCost, error) {
	q := job.Background.Quantum
	fail := func(err error) ([]*hir.Func, *wcet.BackgroundCost, error) {
		return nil, nil, fmt.Errorf("%s: %s: @background: %v", job.Background.Pos(), job.Name, err)
	}
	if q > 0 && q <= wcet.ResumeEntryT+18+30 {
		return fail(fmt.Errorf("@background(%d): one resume needs %d T for the CALL, the register swap and the jump, and about 48 T to yield; ask for more", q, wcet.ResumeEntryT))
	}
	defer ctx.background()()
	saved := s.Assembly
	var lastErr error
	for _, margin := range []int64{0, 8, 16, 32} {
		s.Assembly = saved
		var budget int64
		if q > 0 {
			budget = q - wcet.ResumeEntryT - margin
		}
		source, _, prog, err := assembleForTiming(s)
		if err != nil {
			return fail(err)
		}
		res, err := wcet.CutBackground(prog, source, wcet.BackgroundRequest{Name: job.Name, Budget: budget})
		if err != nil {
			return fail(err)
		}
		s.Assembly = strings.TrimPrefix(res.Source, "ORG 0x8000\n")
		var chunks []*hir.Func
		for _, c := range res.Chunks {
			ctx.override[c.Name] = c.RetLive
			chunks = append(chunks, &hir.Func{Name: c.Name, Exact: &hir.Exact{File: job.Background.File, Line: job.Background.Line}})
		}
		costs, err := balanceExact(s, chunks, ctx, false)
		if err != nil {
			lastErr = err
			if q > 0 {
				continue
			}
			return nil, nil, err
		}
		var longest int64
		for _, c := range costs {
			longest = max(longest, c)
		}
		target := longest
		if q > 0 {
			target = q - wcet.ResumeEntryT
			if longest > target {
				lastErr = fmt.Errorf("%s: %s: @background(%d): the longest chunk takes %d T after balancing, %d T are left for it", job.Background.Pos(), job.Name, q, longest, target)
				continue
			}
		}
		balanced := s.Assembly
		for tries := 0; ; tries++ {
			for _, c := range chunks {
				c.Exact.Target = target
			}
			if _, err = balanceExact(s, chunks, ctx, false); err == nil {
				break
			}
			s.Assembly = balanced
			if q > 0 || tries >= 12 {
				break
			}
			target++ // a pad of 1-3 T (or one without a filler) at some chunk
		}
		if err != nil {
			lastErr = err
			if q > 0 {
				continue
			}
			return nil, nil, err
		}
		names := make([]string, len(chunks))
		for i, c := range chunks {
			names[i] = c.Name
		}
		call := "CALL " + res.Resume
		ctx.resume[job.Name] = resumeInfo{t: wcet.ResumeEntryT + target, call: call}
		return chunks, &wcet.BackgroundCost{Chunks: names, Chunk: target, ResumeFunc: res.Resume, Resume: wcet.ResumeEntryT + target}, nil
	}
	s.Assembly = saved
	return nil, nil, lastErr
}

// checkWovenRegisters refuses a function with @weave(job) that uses the
// alternate register set: the job keeps its registers there between
// resumes.
func checkWovenRegisters(s *Steps, exact []*hir.Func) error {
	lines := strings.Split(s.Assembly, "\n")
	for _, f := range exact {
		if f.Exact.Weave == "" {
			continue
		}
		in := false
		for _, l := range lines {
			if strings.HasPrefix(l, "; fun ") {
				name, _, _ := strings.Cut(strings.TrimPrefix(l, "; fun "), "(")
				in = strings.TrimSpace(name) == f.Name
				continue
			}
			if !in {
				continue
			}
			_, rest := splitAsmLabel(l)
			ins, _, _ := strings.Cut(rest, ";")
			ins = strings.ToUpper(strings.Join(strings.Fields(ins), " "))
			if ins == "EXX" || strings.HasPrefix(ins, "EX AF") {
				return fmt.Errorf("%s: %s: @weave(%s): the function uses %s; the background job keeps its registers in the alternate set", f.Exact.Pos(), f.Name, f.Exact.Weave, ins)
			}
		}
	}
	return nil
}

// splitAsmLabel separates a leading "label:" from an assembly line.
func splitAsmLabel(line string) (string, string) {
	t := strings.TrimSpace(line)
	if colon := strings.Index(t, ":"); colon > 0 && !strings.ContainsAny(t[:colon], " \t\"';,()") {
		return t[:colon+1], t[colon+1:]
	}
	return "", line
}

// annotateBackground adds a "; background:" line under the header of each
// cut job.
func annotateBackground(asm string, jobs map[string]*wcet.BackgroundCost) string {
	if len(jobs) == 0 {
		return asm
	}
	lines := strings.SplitAfter(asm, "\n")
	var b strings.Builder
	for _, line := range lines {
		b.WriteString(line)
		if !strings.HasPrefix(line, "; fun ") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(line, "; fun "), "(")
		c, ok := jobs[strings.TrimSpace(name)]
		if !ok {
			continue
		}
		if !strings.HasSuffix(line, "\n") {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "; background: %d chunks of %d T; one resume (CALL %s) takes %d T\n", len(c.Chunks), c.Chunk, c.ResumeFunc, c.Resume)
	}
	return b.String()
}

// balanceExact runs balancing rounds until every @exact function is
// balanced; noTarget balances branches only (before weaving), weaved
// numbers the labels of the pass after it apart.
func balanceExact(s *Steps, exact []*hir.Func, ctx *timingCtx, noTarget bool) (map[string]int64, error) {
	costs := map[string]int64{}
	done := map[string]bool{}
	base := ctx.nextRound()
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
			// Labels of one pass must not repeat those of another.
			req := ctx.request(f)
			req.Round, req.Pending, req.NoTarget = base+round, pending, noTarget
			res, err := wcet.Balance(prog, facts, source, req)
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
func weaveExact(s *Steps, exact []*hir.Func, ctx *timingCtx) error {
	source, _, prog, err := assembleForTiming(s)
	if err != nil {
		f := exact[0]
		return fmt.Errorf("%s: %s: @exact: %w", f.Exact.Pos(), f.Name, err)
	}
	facts := imageCostFacts(*s, prog)
	var edits []wcet.WeaveEdit
	var errs []string
	for _, f := range exact {
		e, err := wcet.Weave(prog, facts, source, ctx.request(f))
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
func checkTimed(s *Steps, exact []*hir.Func, ctx *timingCtx) (map[string][]wcet.TimedResult, error) {
	source, _, prog, err := assembleForTiming(s)
	if err != nil {
		return nil, err
	}
	facts := imageCostFacts(*s, prog)
	out := map[string][]wcet.TimedResult{}
	var errs []string
	for _, f := range exact {
		res, err := wcet.CheckTimed(prog, facts, source, ctx.request(f))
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
		r.Functions[i].Background = s.Background[r.Functions[i].Name]
	}
}
