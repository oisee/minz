package pipeline

import (
	"fmt"
	"sort"
	"strings"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/wcet"
)

// FunctionBudget is the outcome of a @budget(N) check on the final image
// (docs/Budgets_and_Slices.md, ADR 0058).
type FunctionBudget struct {
	Limit int64
	// Min and Max are the function's bounds from the cost report.
	Min, Max int64
}

// budgetedFuncs returns the functions of hm with a budget, in source order.
func budgetedFuncs(hm *hir.Module) []*hir.Func {
	var out []*hir.Func
	for _, f := range hm.Funcs {
		if f.Budget != nil {
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Budget, out[j].Budget
		return a.File < b.File || a.File == b.File && a.Line < b.Line
	})
	return out
}

// budgetTargetError refuses targets whose images the cost report does not
// bound. Nil when the compile produces a Z80 or Z80N image, or no Z80 image
// at all (another backend, SkipZ80Emission): the check then has nothing to
// read and is skipped.
func budgetTargetError(f *hir.Func, opt Options) error {
	if opt.Backend == "ez80" || opt.wide24() {
		return fmt.Errorf("%s: %s: @budget: the cost report does not support -b ez80 yet", f.Budget.Pos(), f.Name)
	}
	return nil
}

// budgetChecked reports whether opt produces a Z80 image whose budgets are
// checked.
func budgetChecked(opt Options) bool {
	opt = normalizeTarget([]Options{opt})[0]
	return !opt.SkipZ80Emission && opt.z80Backend()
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
		return fmt.Errorf("%s: %s: @budget: %w", f.Budget.Pos(), f.Name, err)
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
			s.Budgets[f.Name] = FunctionBudget{Limit: b.Limit, Min: cost.Min, Max: *cost.Max}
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
		if b, ok := s.Budgets[r.Functions[i].Name]; ok {
			limit := b.Limit
			r.Functions[i].Budget = &limit
		}
	}
}
