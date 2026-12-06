package hir_test

import (
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/nanz"
)

const staticLoopCallsSource = `type Transform = fun(u8) -> u8
global g: u8 = 0
fun inc(x: u8) -> u8 { return x + 1 }
fun apply(f: Transform, x: u8) -> u8 { return f(x) }
fun plain(a: u8) -> u8 {
  var s: u8 = 0
  var i: u8 = 0
  while i < 5 {
    s = s + inc(a)
    i = i + 1
  }
  return s
}
fun nocall(a: u8) -> u8 {
  var s: u8 = 0
  var i: u8 = 0
  while i < 5 {
    s = s + a
    i = i + 1
  }
  return s
}
fun callback(a: u8) -> u8 {
  var s: u8 = 0
  var i: u8 = 0
  while i < 5 {
    s = s + apply(inc, a)
    i = i + 1
  }
  return s
}
fun zero(a: u8) -> u8 {
  var s: u8 = 0
  var i: u8 = 0
  while i < 0 {
    s = s + inc(a)
    i = i + 1
  }
  return s
}
fun early(a: u8) -> u8 {
  var i: u8 = 0
  while i < 5 {
    if inc(a) == 3 { return 1 }
    i = i + 1
  }
  return 0
}
`

// TestStaticLoopCallTrips: a loop whose body calls a capture-free function
// keeps Trips unknown (lowering and the variant search do not change) and
// records the proved count in CallTrips for the cost report. A function
// argument (a callback could write captures) or an early exit refuses both.
func TestStaticLoopCallTrips(t *testing.T) {
	h, err := nanz.Parse(staticLoopCallsSource, "static_loop_calls.nanz")
	if err != nil {
		t.Fatal(err)
	}
	m := hir.LowerModuleWithOptions(h, hir.LowerOptions{})
	if err := mir2.Verify(m); err != nil {
		t.Fatal(err)
	}
	want := map[string][2]int64{ // name: {Trips, CallTrips or -1 without CallProof}
		"plain":    {-1, 5},
		"zero":     {-1, 0},
		"nocall":   {5, -1},
		"callback": {-1, -1},
		"early":    {-1, -1},
	}
	for name, w := range want {
		f := m.FuncByName(name)
		if f == nil {
			t.Fatalf("%s missing", name)
		}
		if len(f.StaticLoops) == 0 {
			t.Fatalf("%s: no loop facts", name)
		}
		for label, fact := range f.StaticLoops {
			call := int64(-1)
			if fact.CallProof {
				call = fact.CallTrips
			}
			if fact.Trips != w[0] || call != w[1] {
				t.Errorf("%s %s: Trips %d CallTrips %d, want %d %d", name, label, fact.Trips, call, w[0], w[1])
			}
		}
	}
}
