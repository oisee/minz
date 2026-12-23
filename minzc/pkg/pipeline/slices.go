package pipeline

import (
	"fmt"
	"strings"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/wcet"
)

// SliceSearchStats records how the iteration counts of @slices functions
// were chosen: Trials is the number of trial compiles (the product's own
// compile is not counted).
type SliceSearchStats struct {
	Trials int
}

// maxSliceTrials caps the trial compiles of one module. The estimate and
// its neighbours normally settle in four; bisection needs at most 17 for a
// 16-bit trip count.
const maxSliceTrials = 40

// sliceState is the search state of one @slices function: lo is the
// largest K known to fit (cost max <= limit), hi the smallest K known not
// to fit, or Trips+1 when no K up to Trips is known not to. max holds the
// measured maximum of each compiled K that has one.
type sliceState struct {
	f       *hir.Func
	limit   int64
	trips   int64
	lo, hi  int64
	max     map[int64]int64
	guesses int
}

func (st *sliceState) done() bool { return st.lo+1 >= st.hi }

// next is the K to compile next, strictly between lo and hi. The cost of a
// sliced function is normally affine in K (K iterations plus a fixed
// part), so the line through two measured points, solved for the budget,
// is tried first; clamped into the bracket it also proposes lo+1 after an
// estimate that fits and hi-1 after one that does not, which settles
// maximality. After three estimates the search bisects.
func (st *sliceState) next() int64 {
	if st.guesses < 3 {
		if k, ok := st.estimate(); ok {
			st.guesses++
			return max64(st.lo+1, min64(k, st.hi-1))
		}
	}
	return (st.lo + st.hi) / 2
}

// estimate interpolates between lo and hi when both were measured, and
// otherwise extrapolates from K = 1 through the measured bracket end.
func (st *sliceState) estimate() (int64, bool) {
	a, b := int64(1), int64(0)
	mHi, hiMeasured := st.max[st.hi]
	switch {
	case st.lo > 1 && hiMeasured:
		a, b = st.lo, st.hi
	case st.lo > 1:
		b = st.lo
	case hiMeasured:
		b = st.hi
	default:
		return 0, false
	}
	mA, mB := st.max[a], st.max[b]
	if b == st.hi {
		mB = mHi
	}
	if mB <= mA {
		return 0, false
	}
	return a + (st.limit-mA)*(b-a)/(mB-mA), true
}

// record adds the measured maximum of K, nil when unbounded.
func (st *sliceState) record(k int64, m *int64) {
	if m != nil && st.f.Budget.Exact && *m < st.limit && st.limit-*m < 4 {
		// @slices(exact N): a call 1-3 T short of N has no filler to
		// reach it in straight code; count it as not fitting.
		over := st.limit + 1
		m = &over
	}
	if m != nil {
		st.max[k] = *m
	}
	if m == nil || *m > st.limit {
		st.hi = min64(st.hi, k)
		return
	}
	st.lo = max64(st.lo, k)
}

// chooseSlices sets K of every @slices function of hm to the largest value
// for which the function's maximum on the final image is within its
// budget, by compiling clones of hm (trials) and reading the cost report.
// K = 1 is compiled first: a function without a bound, or whose single
// iteration exceeds the budget, is refused. Then K = 2 gives the cost of
// one more iteration, and the estimate is compiled together with its
// neighbour, so the chosen K fits and K + 1 (when K < trips) is known not
// to. All functions are searched together, one trial per round; a sliced
// loop may not call another @slices function, so their costs do not
// interact.
func chooseSlices(hm *hir.Module, sliced []*hir.Func, opt Options) (SliceSearchStats, error) {
	names := map[string]*hir.Func{}
	for _, f := range sliced {
		names[f.Name] = f
	}
	for _, f := range sliced {
		if callee := callsSliced(f, names); callee != "" {
			return SliceSearchStats{}, fmt.Errorf("%s: %s: @slices: the loop body calls the @slices function %s", f.Budget.Pos(), f.Name, callee)
		}
	}
	trial := opt
	trial.noBudgetCheck = true
	trial.quietDiagnostics = true
	trial.deferZ80Validation = true
	trial.SkipZ80Emission = false
	trial.AssertMode = "none"
	trial.GraceStats = nil
	trial.ProfileMap = false

	var stats SliceSearchStats
	compile := func(ks map[string]int64) (*wcet.Report, error) {
		stats.Trials++
		m := hir.CloneModule(hm)
		for _, f := range m.Funcs {
			if k, ok := ks[f.Name]; ok && f.Budget != nil && f.Budget.Slices != nil {
				if err := hir.SetSliceK(f, k); err != nil {
					return nil, err
				}
				if f.Budget.Exact && f.Exact != nil {
					// A trial balances to the natural cost; the product
					// pads it to N.
					f.Exact.Target = 0
				}
			}
		}
		s, err := CompileHIRSteps(m, trial)
		if err != nil {
			return nil, err
		}
		if s.Assembly == "" {
			return nil, fmt.Errorf("no Z80 assembly was produced")
		}
		return CostReport(s)
	}

	states := make([]*sliceState, len(sliced))
	first := map[string]int64{}
	for i, f := range sliced {
		sl := f.Budget.Slices
		states[i] = &sliceState{f: f, limit: f.Budget.Limit, trips: sl.Trips, lo: 0, hi: sl.Trips + 1, max: map[int64]int64{}}
		first[f.Name] = 1
	}
	report, err := compile(first)
	if err != nil {
		f := sliced[0]
		return stats, fmt.Errorf("%s: %s: @slices: %w", f.Budget.Pos(), f.Name, err)
	}
	var errs []string
	for _, st := range states {
		f, b := st.f, st.f.Budget
		cost, ok := report.Function(f.Name)
		switch {
		case !ok:
			errs = append(errs, fmt.Sprintf("%s: %s: not in the final image (inlined into its callers or removed); a budget needs an emitted function", b.Pos(), f.Name))
		case cost.Max == nil:
			errs = append(errs, fmt.Sprintf("%s: %s: no bound (budget %d): %s", b.Pos(), f.Name, b.Limit, strings.Join(cost.Reasons, "; ")))
		case *cost.Max > b.Limit:
			errs = append(errs, fmt.Sprintf("%s: %s: one iteration costs up to %d T, budget %d", b.Pos(), f.Name, *cost.Max, b.Limit))
		default:
			st.record(1, cost.Max)
		}
	}
	if len(errs) > 0 {
		return stats, fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	for round := 0; ; round++ {
		ks := map[string]int64{}
		open := false
		for _, st := range states {
			if st.done() {
				ks[st.f.Name] = st.lo
				continue
			}
			open = true
			if round == 0 {
				ks[st.f.Name] = 2
			} else {
				ks[st.f.Name] = st.next()
			}
		}
		if !open {
			break
		}
		if stats.Trials >= maxSliceTrials {
			return stats, fmt.Errorf("%s: %s: @slices: no iteration count settled after %d trial compiles", sliced[0].Budget.Pos(), sliced[0].Name, stats.Trials)
		}
		report, err := compile(ks)
		if err != nil {
			f := sliced[0]
			return stats, fmt.Errorf("%s: %s: @slices: %w", f.Budget.Pos(), f.Name, err)
		}
		for _, st := range states {
			if st.done() {
				continue
			}
			cost, ok := report.Function(st.f.Name)
			if !ok {
				return stats, fmt.Errorf("%s: %s: not in the final image (inlined into its callers or removed); a budget needs an emitted function", st.f.Budget.Pos(), st.f.Name)
			}
			st.record(ks[st.f.Name], cost.Max)
		}
	}
	for _, st := range states {
		if err := hir.SetSliceK(st.f, st.lo); err != nil {
			return stats, err
		}
	}
	return stats, nil
}

// callsSliced returns the first @slices function other than f that f's body
// calls directly, or "".
func callsSliced(f *hir.Func, sliced map[string]*hir.Func) string {
	found := ""
	hir.WalkCalls(f.Body, func(c *hir.CallExpr) {
		if found == "" && c.Fn != f.Name && sliced[c.Fn] != nil {
			found = c.Fn
		}
	})
	return found
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
