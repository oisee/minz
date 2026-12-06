// Command costcheck measures the T-states of executed calls and checks them
// against the bounds of mz --emit-costs (docs/Cost_Report.md).
//
//	costcheck [-a80 F.a80 -costs F.json] [-random N] [-seed S] [-z80n] case.nanz
//
// It compiles a Nanz file as `mz FILE --asserts-force z80 [-b z80n]` does,
// requires the product and report to be byte-identical to the given mz
// outputs (so the check is about mz's own product), then calls each
// top-level assertion's function with the assertion's arguments and N random
// argument sets, exactly as a Z80 assertion calls it, interrupts off. Every
// call made with CALL to a function of the report is measured from the
// callee's first instruction through its RET and compared with [min, max].
//
// It prints one JSON object. Exit status: 0 all calls within bounds, 1 a
// call outside its bounds, 2 tool error (including a product mismatch).
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/pipeline"
	"github.com/minz/minzc/pkg/wcet"
)

type funcSummary struct {
	Name     string   `json:"name"`
	Status   string   `json:"status"`
	Min      int64    `json:"min"`
	Max      *int64   `json:"max"`
	Calls    int      `json:"calls"`
	Observed [2]int64 `json:"observed"`
	Reason   string   `json:"reason,omitempty"`
}

type violation struct {
	Func string  `json:"func"`
	T    int64   `json:"t"`
	Min  int64   `json:"min"`
	Max  *int64  `json:"max"`
	Call string  `json:"call"`
	Args []int64 `json:"args"`
}

type result struct {
	Calls      int           `json:"calls"`
	Irregular  int           `json:"irregular"`
	Skipped    []string      `json:"skipped,omitempty"`
	Functions  []funcSummary `json:"functions"`
	Violations []violation   `json:"violations"`
	Error      string        `json:"error,omitempty"`
}

func main() {
	a80 := flag.String("a80", "", "mz .a80 output to compare with (written with --emit-costs)")
	costs := flag.String("costs", "", "mz --emit-costs JSON to compare with")
	random := flag.Int("random", 0, "random argument sets per asserted function, besides the assertion's own")
	seed := flag.Int64("seed", 1, "seed for -random")
	z80n := flag.Bool("z80n", false, "compile as mz -b z80n")
	maxSteps := flag.Int("max-steps", 2000000, "instruction limit per call")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: costcheck [flags] FILE.nanz")
		os.Exit(2)
	}
	r, err := run(flag.Arg(0), *a80, *costs, *random, *seed, *z80n, *maxSteps)
	if err != nil {
		r.Error = err.Error()
	}
	out, _ := json.Marshal(r)
	fmt.Println(string(out))
	switch {
	case err != nil:
		os.Exit(2)
	case len(r.Violations) > 0:
		os.Exit(1)
	}
}

func run(path, a80, costsPath string, random int, seed int64, z80n bool, maxSteps int) (result, error) {
	var r result
	src, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return r, err
	}
	stdlib := ""
	for dir := filepath.Dir(abs); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if st, err := os.Stat(filepath.Join(dir, "stdlib")); err == nil && st.IsDir() {
			stdlib = filepath.Join(dir, "stdlib")
			break
		}
	}
	h, err := nanz.ParseWithOpts(string(src), path, nanz.ParseOpts{BaseDir: filepath.Dir(abs), StdlibDir: stdlib})
	if err != nil {
		return r, err
	}
	h.Target = hir.TargetFromString("zxspectrum")
	asserts := append([]hir.Assert(nil), h.Asserts...)
	// As --asserts-force z80.
	for i := range h.Asserts {
		h.Asserts[i].Via = ""
	}
	for i := range h.Sandboxes {
		for j := range h.Sandboxes[i].Asserts {
			h.Sandboxes[i].Asserts[j].Via = ""
		}
	}
	backend := "z80"
	if z80n {
		backend = "z80n"
	}
	s, err := pipeline.CompileHIRSteps(h, pipeline.Options{
		Runtime:     mir2.Z80Runtime(""),
		ContractOpt: true,
		UseGrace:    true,
		Backend:     backend,
		AssertMode:  "z80",
	})
	if err != nil {
		return r, fmt.Errorf("compile: %w", err)
	}
	report, err := pipeline.CostReport(s)
	if err != nil {
		return r, err
	}
	if a80 != "" {
		want, err := os.ReadFile(a80)
		if err != nil {
			return r, err
		}
		if wcet.Annotate(s.Assembly, report) != string(want) {
			return r, fmt.Errorf("product mismatch: %s differs from this compilation", a80)
		}
	}
	if costsPath != "" {
		want, err := os.ReadFile(costsPath)
		if err != nil {
			return r, err
		}
		got, _ := json.MarshalIndent(report, "", "  ")
		if !bytes.Equal(append(got, '\n'), want) {
			return r, fmt.Errorf("report mismatch: %s differs from this compilation", costsPath)
		}
	}
	type call struct {
		fn     string
		args   []int64
		random bool
	}
	var calls []call
	rng := rand.New(rand.NewSource(seed))
	for _, a := range asserts {
		if len(a.StringArgs) > 0 {
			r.Skipped = append(r.Skipped, a.Source+": string arguments")
			continue
		}
		calls = append(calls, call{a.FuncName, a.Args, false})
		for k := 0; k < random; k++ {
			args := make([]int64, len(a.Args))
			for i := range args {
				switch rng.Intn(3) {
				case 0:
					args[i] = int64(rng.Intn(65536))
				case 1:
					args[i] = int64(rng.Intn(300))
				default:
					args[i] = []int64{0, 1, 2, 127, 128, 255, 256, 32767, 32768, 65535}[rng.Intn(10)]
				}
			}
			calls = append(calls, call{a.FuncName, args, true})
		}
	}
	sums := map[string]*funcSummary{}
	for _, f := range report.Functions {
		fs := &funcSummary{Name: f.Name, Status: f.Status, Min: f.Min, Max: f.Max, Observed: [2]int64{-1, -1}}
		if len(f.Reasons) > 0 {
			fs.Reason = f.Reasons[0]
		}
		sums[f.Name] = fs
	}
	for _, c := range calls {
		desc := fmt.Sprintf("%s(%s)", c.fn, strings.Trim(strings.Join(strings.Fields(fmt.Sprint(c.args)), ", "), "[]"))
		measured, err := pipeline.MeasureCalls(s, report, c.fn, c.args, maxSteps)
		if err != nil && !c.random {
			return r, fmt.Errorf("%s: %w", desc, err)
		}
		if err != nil {
			// A random call that does not finish proves nothing about the bounds of
			// its unfinished frames; the finished ones are still checked.
			r.Skipped = append(r.Skipped, desc+": "+err.Error())
		}
		for _, m := range measured {
			if m.Irregular {
				r.Irregular++
				continue
			}
			f, _ := report.Function(m.Func)
			fs := sums[m.Func]
			r.Calls++
			fs.Calls++
			if fs.Observed[0] < 0 || m.T < fs.Observed[0] {
				fs.Observed[0] = m.T
			}
			if m.T > fs.Observed[1] {
				fs.Observed[1] = m.T
			}
			if m.T < f.Min || f.Max != nil && m.T > *f.Max {
				r.Violations = append(r.Violations, violation{m.Func, m.T, f.Min, f.Max, desc, c.args})
			}
		}
	}
	for _, f := range report.Functions {
		r.Functions = append(r.Functions, *sums[f.Name])
	}
	if r.Violations == nil {
		r.Violations = []violation{}
	}
	return r, nil
}
