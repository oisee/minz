package pipeline

import (
	"testing"

	"github.com/minz/minzc/pkg/nanz"
)

// TestCostReportMeasureCalls checks the per-call measurement the fuzzer's
// bounds check (scripts/fuzz_diff.py --check-costs, cmd/costcheck) relies
// on: every CALL to a reported function is one frame, nested calls are
// reported innermost first, a constant-time function measures exactly its
// bound, and the outer call's span is the whole run minus the bootstrap
// instructions around it.
func TestCostReportMeasureCalls(t *testing.T) {
	src := `fun leaf(x: u8) -> u8 { return x + 3 }
fun mid(x: u8) -> u8 { return leaf(x) xor leaf(x + 1) }
fun top(x: u8) -> u8 {
  var s: u8 = 0
  for i in 0..4 { s = s + mid(x + i) }
  return s
}
fun main() { }
`
	h, err := nanz.Parse(src, "measure.nanz")
	if err != nil {
		t.Fatal(err)
	}
	s, err := CompileHIRSteps(h, Options{ContractOpt: true, UseGrace: true})
	if err != nil {
		t.Fatal(err)
	}
	report, err := CostReport(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []int64{0, 7, 250} {
		calls, err := MeasureCalls(s, report, "top", []int64{x}, 100000)
		if err != nil {
			t.Fatal(err)
		}
		count := map[string]int{}
		for _, c := range calls {
			if c.Irregular {
				t.Fatalf("irregular frame %+v", c)
			}
			count[c.Func]++
			f, ok := report.Function(c.Func)
			if !ok {
				t.Fatalf("%s not in report", c.Func)
			}
			if c.T < f.Min || f.Max != nil && c.T > *f.Max {
				t.Fatalf("%s: measured %d T outside [%d, %s]\n%s", c.Func, c.T, f.Min, maxText(f), s.Assembly)
			}
		}
		if len(calls) == 0 || calls[len(calls)-1].Func != "top" || count["top"] != 1 {
			t.Fatalf("outer call must be measured once and last: %+v", calls)
		}
		t.Logf("x=%d: calls %v", x, count)
		// mid and leaf may be inlined or tail-called; whatever is called
		// with CALL must nest inside top.
		if count["mid"] != 0 && count["mid"] != 4 || count["leaf"] > 8 {
			t.Fatalf("want 4 mid calls (or mid inlined) and at most 8 leaf calls: %v", count)
		}
		total, _, err := RunZ80Cycles(h, s.MIR2Module, s.Allocation, s.Assembly, "top", []int64{x})
		if err != nil {
			t.Fatal(err)
		}
		// Bootstrap: LD SP,nn (10) + LD A,n (7) + CALL (17) + DI (4) + HALT (4).
		if outer := calls[len(calls)-1].T; outer != total-42 {
			t.Fatalf("outer call %d T, whole run %d T: want run - 42", outer, total)
		}
		if f, _ := report.Function("top"); f.Bounded() && f.Min == *f.Max && calls[len(calls)-1].T != f.Min {
			t.Fatalf("top: exact bound %d, measured %d", f.Min, calls[len(calls)-1].T)
		}
	}
}
