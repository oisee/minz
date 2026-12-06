package pipeline

import (
	"bytes"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/wcet"
)

// sliceCase is one loop for the @slices differential: the loop header and
// body of `work`, the globals it touches (name and size in bytes) and the
// declarations it needs.
type sliceCase struct {
	name    string
	decls   string
	globals map[string]int
	loop    string
}

const sliceDecls = `global buf: [u8; 64]
global out: [u8; 64]
global big: [u8; 320]
global acc: u16 = 0
global cnt: u8 = 0
fun mix(a: u8, b: u8) -> u8 {
  if a > b { return a - b }
  return b + 3
}
`

var sliceGlobals = map[string]int{"buf": 64, "out": 64, "big": 320, "acc": 2, "cnt": 1}

var sliceCases = []sliceCase{
	{"u8_plain", sliceDecls, sliceGlobals, "for i in 0..37 { buf[i] = buf[i] + 1 }"},
	{"u8_branches", sliceDecls, sliceGlobals, `for i in 2..41 {
    if buf[i] > 100 { acc = acc + u16(buf[i]) } else { cnt = cnt + 1 }
    if out[i] == 7 { out[i] = buf[i] } else { out[i] = out[i] xor buf[i] }
  }`},
	{"u8_call", sliceDecls, sliceGlobals, "for i in 0..29 { out[i] = mix(buf[i], out[i]) + i }"},
	{"u8_div", sliceDecls, sliceGlobals, `for i in 0..23 {
    var d: u8 = buf[i] / (out[i] | 1)
    acc = acc + u16(d) + u16(buf[i]) % 7
  }`},
	{"u16_div16", sliceDecls, sliceGlobals, "for i in 0..19 { acc = acc + (u16(buf[i]) * 251) / (u16(out[i]) + 3) }"},
	{"u16_index", sliceDecls, sliceGlobals, "for i in 3..301 { big[i] = big[i] + u8(i) }"},
	{"short", sliceDecls, sliceGlobals, "for i in 0..5 { out[i] = buf[i] + out[i] }"},
}

func sliceSource(c sliceCase, attr string) string {
	return c.decls + attr + "fun work() {\n  " + c.loop + "\n}\nfun main() { }\n"
}

// sliceImage is an assembled product ready to run calls of work.
type sliceImage struct {
	s       Steps
	bin     []byte
	symbols map[string]int
	ret     *mir2.Return
	entry   uint16
}

func loadSliceImage(t *testing.T, s Steps) *sliceImage {
	t.Helper()
	var mf *mir2.Func
	for _, f := range s.MIR2Module.Funcs {
		if f.Name == "work" {
			mf = f
		}
	}
	if mf == nil {
		t.Fatal("work not in MIR2")
	}
	boot := buildAssertBootstrap(assertLoadAddr, hir.Assert{FuncName: "work"}, mf, s.Allocation)
	res, err := newZ80Assembler(false).AssembleString(boot + "\n" + s.Assembly)
	if err != nil || len(res.Errors) > 0 {
		t.Fatal(err, res.Errors)
	}
	im := &sliceImage{s: s, bin: res.Binary, symbols: res.Symbols, entry: uint16(res.Symbols["work"])}
	if len(mf.Contract.Returns) > 0 {
		r := mf.Contract.Returns[0]
		im.ret = &r
	}
	return im
}

func (im *sliceImage) global(t *testing.T, name string) int {
	if pc, ok := im.symbols[name]; ok {
		return pc
	}
	if pc, ok := im.symbols["v_"+name]; ok {
		return pc
	}
	t.Fatalf("global %s not found", name)
	return 0
}

// newMachine loads the image and fills the case's globals from seed.
func (im *sliceImage) newMachine(t *testing.T, c sliceCase, seed int64) *emulator.RemogattoZ80 {
	z := emulator.NewRemogattoZ80()
	if err := z.LoadMemory(assertLoadAddr, im.bin); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(seed))
	for _, name := range sortedGlobalNames(c.globals) {
		at := im.global(t, name)
		for i := 0; i < c.globals[name]; i++ {
			z.SetMemory(uint16(at+i), byte(rng.Intn(256)))
		}
	}
	return z
}

func sortedGlobalNames(g map[string]int) []string {
	var names []string
	for n := range g {
		names = append(names, n)
	}
	for i := range names {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	return names
}

// call runs work once and returns its T-states (first instruction to RET)
// and its bool result.
func (im *sliceImage) call(t *testing.T, z *emulator.RemogattoZ80) (int64, bool) {
	t.Helper()
	z.SetPC(assertLoadAddr)
	z.Unhalt()
	tr := NewCallTracker(map[uint16]string{im.entry: "work"})
	for steps := 0; !z.IsHalted(); steps++ {
		if steps > 5_000_000 {
			t.Fatal("work did not return")
		}
		tr.Step(z)
	}
	if len(tr.Calls) != 1 || tr.Calls[0].Irregular {
		t.Fatalf("calls: %+v", tr.Calls)
	}
	done := false
	if im.ret != nil {
		v, err := readAssertZ80Return(z, *im.ret)
		if err != nil {
			t.Fatal(err)
		}
		done = v != 0
	}
	return tr.Calls[0].T, done
}

func (im *sliceImage) snapshot(t *testing.T, c sliceCase, z *emulator.RemogattoZ80) []byte {
	var out []byte
	for _, name := range sortedGlobalNames(c.globals) {
		at := im.global(t, name)
		out = append(out, z.Memory()[at:at+c.globals[name]]...)
	}
	return out
}

// compileSlicedK compiles the @slices source with K forced (a trial, no
// budget check) and returns the work function's cost.
func compileSlicedK(t *testing.T, src string, k int64) wcet.FuncCost {
	t.Helper()
	h, err := nanz.Parse(src, "slices.nanz")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range h.Funcs {
		if f.Name == "work" {
			if err := hir.SetSliceK(f, k); err != nil {
				t.Fatal(err)
			}
		}
	}
	opt := DefaultOptions()
	opt.noBudgetCheck = true
	s, err := CompileHIRSteps(h, opt)
	if err != nil {
		t.Fatal(err)
	}
	r, err := CostReport(s)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := r.Function("work")
	if !ok || f.Max == nil {
		t.Fatalf("K=%d: work %+v", k, f)
	}
	return f
}

// TestSlicesDifferential compiles loops with @slices(N) for several N and
// runs them on the emulator. Calling work until it returns true must leave
// the same globals as the unsliced loop, take exactly the reported number
// of calls, and every call must measure within the reported bounds and N.
// The next pass starts over. K must be maximal: K+1 exceeds N on the cost
// report.
func TestSlicesDifferential(t *testing.T) {
	for _, c := range sliceCases {
		t.Run(c.name, func(t *testing.T) { runSliceCase(t, c) })
	}
}

func runSliceCase(t *testing.T, c sliceCase) {
	// The unsliced loop: one call does the work.
	h, err := nanz.Parse(sliceSource(c, ""), "ref.nanz")
	if err != nil {
		t.Fatal(err)
	}
	refSteps, err := CompileHIRSteps(h, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	ref := loadSliceImage(t, refSteps)
	const seed = 11
	rz := ref.newMachine(t, c, seed)
	ref.call(t, rz)
	once := ref.snapshot(t, c, rz)
	ref.call(t, rz)
	twice := ref.snapshot(t, c, rz)

	probe := sliceSource(c, "@slices(1000000)\n")
	one := compileSlicedK(t, probe, 1)
	trips := int64(0)
	{
		h, _ := nanz.Parse(probe, "slices.nanz")
		for _, f := range h.Funcs {
			if f.Name == "work" {
				trips = f.Budget.Slices.Trips
			}
		}
	}
	iter := int64(0)
	if trips > 1 {
		iter = *compileSlicedK(t, probe, 2).Max - *one.Max
	}
	limits := []int64{*one.Max, *one.Max + 3*iter + iter/2, *one.Max + trips*iter*2 + 500}
	if trips > 20 {
		limits = append(limits, *one.Max+17*iter+5)
	}
	for _, limit := range limits {
		src := sliceSource(c, fmt.Sprintf("@slices(%d)\n", limit))
		h, err := nanz.Parse(src, "slices.nanz")
		if err != nil {
			t.Fatal(err)
		}
		s, err := CompileHIRSteps(h, DefaultOptions())
		if err != nil {
			t.Fatalf("N=%d: %v", limit, err)
		}
		b, ok := s.Budgets["work"]
		if !ok || b.Slices == nil || b.Limit != limit || b.Max > limit {
			t.Fatalf("N=%d: budgets %+v", limit, s.Budgets)
		}
		k := b.Slices.K
		if b.Slices.Trips != trips || b.Slices.Calls != (trips+k-1)/k {
			t.Fatalf("N=%d: %+v", limit, b.Slices)
		}
		if limit == *one.Max && k != 1 {
			t.Fatalf("N=%d (one iteration): K=%d", limit, k)
		}
		report, err := CostReport(s)
		if err != nil {
			t.Fatal(err)
		}
		fc, _ := report.Function("work")
		if fc.Max == nil || *fc.Max != b.Max || fc.Min != b.Min || fc.Slices == nil || fc.Slices.K != k || fc.Slices.Calls != b.Slices.Calls || fc.Budget == nil || *fc.Budget != limit {
			t.Fatalf("N=%d: report %+v slices %+v", limit, fc, fc.Slices)
		}
		comment := fmt.Sprintf("; slices: %d iterations per call, %d calls per pass of %d iterations, %d..%d T per call, budget %d T\n", k, b.Slices.Calls, trips, b.Min, b.Max, limit)
		if strings.Count(s.Assembly, "; slices:") != 1 || !strings.Contains(s.Assembly, comment) {
			t.Fatalf("N=%d: header comment %q missing", limit, comment)
		}
		// K is maximal: K+1 does not fit.
		if k < trips {
			if next := compileSlicedK(t, src, k+1); *next.Max <= limit {
				t.Fatalf("N=%d: K=%d chosen but K+1 fits (%d T)", limit, k, *next.Max)
			}
		}
		im := loadSliceImage(t, s)
		z := im.newMachine(t, c, seed)
		var lo, hi int64 = 1 << 62, 0
		for pass, want := range [][]byte{once, twice} {
			calls := int64(0)
			for {
				got, done := im.call(t, z)
				calls++
				lo, hi = min64(lo, got), max64(hi, got)
				if got > limit || got < b.Min || got > b.Max {
					t.Fatalf("N=%d pass %d call %d: %d T outside [%d, %d] or over budget", limit, pass, calls, got, b.Min, b.Max)
				}
				if done {
					break
				}
				if calls > trips+1 {
					t.Fatalf("N=%d: no completion after %d calls", limit, calls)
				}
			}
			if calls != b.Slices.Calls {
				t.Fatalf("N=%d pass %d: %d calls, reported %d", limit, pass, calls, b.Slices.Calls)
			}
			if got := im.snapshot(t, c, z); !bytes.Equal(got, want) {
				t.Fatalf("N=%d pass %d: globals differ from the unsliced loop", limit, pass)
			}
		}
		t.Logf("N=%-7d K=%-3d calls=%-3d bounds [%d, %d] measured [%d, %d] trials=%d", limit, k, b.Slices.Calls, b.Min, b.Max, lo, hi, s.SliceSearch.Trials)
	}
}

// TestSlicesRefusals checks the refusals that need the cost report.
func TestSlicesRefusals(t *testing.T) {
	c := sliceCases[0]
	probe := sliceSource(c, "@slices(1000000)\n")
	one := compileSlicedK(t, probe, 1)
	src := sliceSource(c, fmt.Sprintf("@slices(%d)\n", *one.Max-1))
	_, err := budgetCompile(t, src, DefaultOptions())
	want := fmt.Sprintf("budget.nanz:10: work: one iteration costs up to %d T, budget %d", *one.Max, *one.Max-1)
	if err == nil || err.Error() != want {
		t.Fatalf("one iteration: got %v, want %q", err, want)
	}
	unbounded := sliceDecls + "@slices(50000)\nfun work() {\n  for i in 0..8 {\n    var j: u8 = buf[i]\n    while j > 0 { j = j - 1\n      cnt = cnt + 1 }\n  }\n}\nfun main() { }\n"
	_, err = budgetCompile(t, unbounded, DefaultOptions())
	if err == nil || !strings.HasPrefix(err.Error(), "budget.nanz:10: work: no bound (budget 50000): loop at .work_") || !strings.HasSuffix(err.Error(), "trip count not proved") {
		t.Fatalf("unbounded: %v", err)
	}
	calls := sliceDecls + "@slices(50000)\nfun a() { for i in 0..8 { buf[i] = 1 } }\n@slices(50000)\nfun b() { for i in 0..8 { if a() { cnt = 1 } } }\nfun main() { }\n"
	_, err = budgetCompile(t, calls, DefaultOptions())
	if err == nil || err.Error() != "budget.nanz:12: b: @slices: the loop body calls the @slices function a" {
		t.Fatalf("sliced call: %v", err)
	}
	_, err = budgetCompile(t, sliceSource(c, "@slices(5000)\n"), Options{Backend: "ez80", AssertMode: "none"})
	if err == nil || err.Error() != "budget.nanz:10: work: @slices: the cost report does not support -b ez80 yet" {
		t.Fatalf("ez80: %v", err)
	}
}

// TestSlicesSearchCost bounds the trial compiles: K=1, K=2, then the
// estimate and its neighbour.
func TestSlicesSearchCost(t *testing.T) {
	c := sliceCases[0]
	for _, limit := range []int64{700, 2000, 4000} {
		s, err := budgetCompile(t, sliceSource(c, fmt.Sprintf("@slices(%d)\n", limit)), DefaultOptions())
		if err != nil {
			t.Fatal(err)
		}
		if s.SliceSearch.Trials > 5 {
			t.Fatalf("N=%d: %d trials", limit, s.SliceSearch.Trials)
		}
	}
}
