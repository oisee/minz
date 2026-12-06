package pipeline

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
)

const budgetSource = `global buf: [u8; 16]

@budget(BUDGET_SUM8)
fun sum8() -> u8 {
  var s: u8 = 0
  for i in 0..8 { s = s + buf[i] }
  return s
}

fun strl(p: ^u8) -> u16 {
  var n: u16 = 0
  while p^ != 0 {
    p = p + 1
    n = n + 1
  }
  return n
}
fun main() { }
`

func budgetCompile(t *testing.T, src string, opt Options) (Steps, error) {
	t.Helper()
	h, err := nanz.Parse(src, "budget.nanz")
	if err != nil {
		t.Fatal(err)
	}
	return CompileHIRSteps(h, opt)
}

// TestBudgetWithinAndOver compiles a function with @budget at, above and
// below its proved maximum: within budget the image equals the one without
// the attribute, over budget compilation fails with the stated message.
func TestBudgetWithinAndOver(t *testing.T) {
	plain := strings.Replace(budgetSource, "@budget(BUDGET_SUM8)\n", "", 1)
	ref, err := budgetCompile(t, plain, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	report, err := CostReport(ref)
	if err != nil {
		t.Fatal(err)
	}
	cost, ok := report.Function("sum8")
	if !ok || cost.Max == nil {
		t.Fatalf("sum8: %+v", cost)
	}
	max := *cost.Max
	for _, limit := range []int64{max, max + 1, 100000} {
		src := strings.Replace(budgetSource, "BUDGET_SUM8", budgetItoa(limit), 1)
		s, err := budgetCompile(t, src, DefaultOptions())
		if err != nil {
			t.Fatalf("budget %d: %v", limit, err)
		}
		if s.Assembly != ref.Assembly {
			t.Fatalf("budget %d changed the image", limit)
		}
		if b := s.Budgets["sum8"]; b.Limit != limit || b.Max != max || b.Min != cost.Min {
			t.Fatalf("budget %d: recorded %+v", limit, b)
		}
		r, err := CostReport(s)
		if err != nil {
			t.Fatal(err)
		}
		f, _ := r.Function("sum8")
		if f.Budget == nil || *f.Budget != limit {
			t.Fatalf("report budget: %+v", f)
		}
		data, _ := json.Marshal(r)
		if strings.Count(string(data), `"budget"`) != 1 {
			t.Fatalf("json: %s", data)
		}
	}
	src := strings.Replace(budgetSource, "BUDGET_SUM8", budgetItoa(max-1), 1)
	_, err = budgetCompile(t, src, DefaultOptions())
	want := "budget.nanz:3: sum8: up to " + budgetItoa(max) + " T per call, budget " + budgetItoa(max-1)
	if err == nil || err.Error() != want {
		t.Fatalf("over budget: got %v, want %q", err, want)
	}
	// Size mode and Z80N are checked the same way.
	for _, opt := range []Options{{ContractOpt: true, UseGrace: true, OptSize: true}, {ContractOpt: true, UseGrace: true, Backend: "z80n"}} {
		src := strings.Replace(budgetSource, "BUDGET_SUM8", "1", 1)
		_, err := budgetCompile(t, src, opt)
		if err == nil || !strings.Contains(err.Error(), "budget.nanz:3: sum8: up to ") || !strings.HasSuffix(err.Error(), "T per call, budget 1") {
			t.Fatalf("%+v: %v", opt, err)
		}
	}
}

// TestBudgetUnbounded requires the stage-1 reasons in the error.
func TestBudgetUnbounded(t *testing.T) {
	src := strings.Replace(budgetSource, "@budget(BUDGET_SUM8)\n", "", 1)
	src = strings.Replace(src, "fun strl(", "@budget(5000)\nfun strl(", 1)
	_, err := budgetCompile(t, src, DefaultOptions())
	want := "budget.nanz:9: strl: no bound (budget 5000): loop at .strl_loop_head1: trip count not proved"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}

// TestBudgetRefusesEZ80 refuses -b ez80 before compiling, and skips the
// check when no Z80 image is produced.
func TestBudgetRefusesEZ80(t *testing.T) {
	src := strings.Replace(budgetSource, "BUDGET_SUM8", "1", 1)
	_, err := budgetCompile(t, src, Options{Backend: "ez80", AssertMode: "none"})
	if err == nil || err.Error() != "budget.nanz:3: sum8: @budget: the cost report does not support -b ez80 yet" {
		t.Fatalf("ez80: %v", err)
	}
	if _, err := budgetCompile(t, src, Options{ContractOpt: true, UseGrace: true, SkipZ80Emission: true}); err != nil {
		t.Fatalf("no image: %v", err)
	}
}

// TestBudgetMissingFunction: a budgeted function that is not in the image
// is an error naming it.
func TestBudgetMissingFunction(t *testing.T) {
	h, err := nanz.Parse(strings.Replace(budgetSource, "BUDGET_SUM8", "100000", 1), "budget.nanz")
	if err != nil {
		t.Fatal(err)
	}
	s, err := CompileHIRSteps(hir.CloneModule(h), DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	// Remove the function from the product as inlining and pruning would.
	var budgeted []*hir.Func
	for _, f := range h.Funcs {
		if f.Budget != nil {
			g := *f
			g.Name = "gone"
			budgeted = append(budgeted, &g)
		}
	}
	err = checkBudgets(&s, budgeted)
	if err == nil || !strings.Contains(err.Error(), "budget.nanz:3: gone: not in the final image") {
		t.Fatalf("missing: %v", err)
	}
}

func budgetItoa(n int64) string { return strconv.FormatInt(n, 10) }
