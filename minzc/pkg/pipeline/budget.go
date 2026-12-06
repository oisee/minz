package pipeline

import (
	"fmt"
	"sort"
	"strings"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/wcet"
)

// FunctionBudget is the outcome of a @budget(N) or @slices(N) check on the
// final image (docs/Budgets_and_Slices.md, ADR 0058).
type FunctionBudget struct {
	Limit int64
	// Min and Max are the function's bounds from the cost report.
	Min, Max int64
	// Slices is set for @slices functions.
	Slices *SliceChoice
}

// SliceChoice is the iteration count chosen for a @slices function.
type SliceChoice struct {
	K     int64 // iterations of the source loop per call
	Trips int64 // iterations of the source loop
	Calls int64 // calls per pass: ceil(Trips / K)
}

// budgetedFuncs returns the functions of hm with a budget, in source order.
func budgetedFuncs(hm *hir.Module) []*hir.Func {
	var out []*hir.Func
	if hm == nil {
		return nil
	}
	for _, f := range hm.Funcs {
		if f != nil && f.Budget != nil {
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Budget, out[j].Budget
		return a.File < b.File || a.File == b.File && a.Line < b.Line
	})
	return out
}

func attrName(f *hir.Func) string {
	if f.Budget.Slices != nil {
		return "@slices"
	}
	return "@budget"
}

// budgetTargetError refuses targets whose images the cost report does not
// bound.
func budgetTargetError(f *hir.Func, opt Options) error {
	if opt.Backend == "ez80" || opt.wide24() {
		return fmt.Errorf("%s: %s: %s: the cost report does not support -b ez80 yet", f.Budget.Pos(), f.Name, attrName(f))
	}
	return nil
}

// z80Image reports whether opt compiles for the Z80 or Z80N emitter, whose
// images the cost report bounds.
func z80Image(opt Options) bool {
	return normalizeTarget([]Options{opt})[0].z80Backend()
}

// compileBudgeted is CompileHIRSteps without the block map. Without budgets
// it is compileHIRSteps. With @slices functions it first chooses their
// iteration counts (chooseSlices) and sets them in hm. When the product has
// a Z80 image, every budget is then checked on it (checkBudgets) and the
// @slices headers get a "; slices:" comment. Trial compiles
// (noBudgetCheck) compile hm as it is.
func compileBudgeted(hm *hir.Module, opts ...Options) (Steps, error) {
	budgeted := budgetedFuncs(hm)
	opt := DefaultOptions()
	if len(opts) > 0 {
		opt = opts[0]
	}
	if len(budgeted) == 0 || opt.noBudgetCheck {
		return compileHIRSteps(hm, opts...)
	}
	if err := budgetTargetError(budgeted[0], opt); err != nil {
		return Steps{}, err
	}
	if !z80Image(opt) {
		// Another backend: no image to bound. @slices functions keep the
		// frontend's K, the whole loop per call.
		return compileHIRSteps(hm, opts...)
	}
	var sliced []*hir.Func
	for _, f := range budgeted {
		if f.Budget.Slices != nil {
			sliced = append(sliced, f)
		}
	}
	var stats SliceSearchStats
	if len(sliced) > 0 {
		var err error
		if stats, err = chooseSlices(hm, sliced, opt); err != nil {
			return Steps{}, err
		}
	}
	s, err := compileHIRSteps(hm, opts...)
	if err != nil || opt.SkipZ80Emission || s.Assembly == "" {
		return s, err
	}
	s.SliceSearch = stats
	if err := checkBudgets(&s, budgeted); err != nil {
		return s, err
	}
	if len(sliced) > 0 {
		s.Assembly = annotateSlices(s.Assembly, s.Budgets)
	}
	return s, nil
}

// checkBudgets checks every budgeted function of funcs against the cost
// report of s and records the outcome in s.Budgets. A function missing
// from the image (inlined into its callers and removed) is an error: the
// budget names a function that does not exist in the product.
func checkBudgets(s *Steps, funcs []*hir.Func) error {
	if len(funcs) == 0 {
		return nil
	}
	report, err := CostReport(*s)
	if err != nil {
		f := funcs[0]
		return fmt.Errorf("%s: %s: %s: %w", f.Budget.Pos(), f.Name, attrName(f), err)
	}
	var errs []string
	for _, f := range funcs {
		b := f.Budget
		cost, ok := report.Function(f.Name)
		switch {
		case !ok:
			errs = append(errs, fmt.Sprintf("%s: %s: not in the final image (inlined into its callers or removed); a budget needs an emitted function", b.Pos(), f.Name))
		case cost.Max == nil:
			errs = append(errs, fmt.Sprintf("%s: %s: no bound (budget %d): %s", b.Pos(), f.Name, b.Limit, strings.Join(cost.Reasons, "; ")))
		case *cost.Max > b.Limit:
			errs = append(errs, fmt.Sprintf("%s: %s: up to %d T per call, budget %d", b.Pos(), f.Name, *cost.Max, b.Limit))
		default:
			if s.Budgets == nil {
				s.Budgets = map[string]FunctionBudget{}
			}
			fb := FunctionBudget{Limit: b.Limit, Min: cost.Min, Max: *cost.Max}
			if sl := b.Slices; sl != nil {
				fb.Slices = &SliceChoice{K: sl.K, Trips: sl.Trips, Calls: (sl.Trips + sl.K - 1) / sl.K}
			}
			s.Budgets[f.Name] = fb
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return nil
}

// attachBudgets adds the budget outcomes of s to the report.
func attachBudgets(r *wcet.Report, s Steps) {
	if len(s.Budgets) == 0 {
		return
	}
	for i := range r.Functions {
		b, ok := s.Budgets[r.Functions[i].Name]
		if !ok {
			continue
		}
		limit := b.Limit
		r.Functions[i].Budget = &limit
		if c := b.Slices; c != nil {
			r.Functions[i].Slices = &wcet.SliceCost{K: c.K, Trips: c.Trips, Calls: c.Calls, Min: b.Min, Max: b.Max}
		}
	}
}

// annotateSlices adds a "; slices:" line under the header of each @slices
// function.
func annotateSlices(asm string, budgets map[string]FunctionBudget) string {
	lines := strings.SplitAfter(asm, "\n")
	var b strings.Builder
	b.Grow(len(asm) + 96*len(budgets))
	for _, line := range lines {
		b.WriteString(line)
		if !strings.HasPrefix(line, "; fun ") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(line, "; fun "), "(")
		fb, ok := budgets[strings.TrimSpace(name)]
		if !ok || fb.Slices == nil {
			continue
		}
		if !strings.HasSuffix(line, "\n") {
			b.WriteString("\n")
		}
		c := fb.Slices
		fmt.Fprintf(&b, "; slices: %d iterations per call, %d calls per pass of %d iterations, %d..%d T per call, budget %d T\n",
			c.K, c.Calls, c.Trips, fb.Min, fb.Max, fb.Limit)
	}
	return b.String()
}
