package c89_test

import (
	"os"
	"testing"

	c89 "github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/pipeline"
)

// compileAssertFile runs every assert of a C fixture on one backend.
func compileAssertFile(t *testing.T, path, backend string, size bool, wantAsserts int) pipeline.Steps {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := c89.Compile(string(src), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Asserts) != wantAsserts {
		t.Fatalf("%s: %d asserts, want %d", path, len(h.Asserts), wantAsserts)
	}
	for i := range h.Asserts {
		h.Asserts[i].Via = backend
	}
	steps, err := pipeline.CompileHIRSteps(h, pipeline.Options{ContractOpt: true, UseGrace: true, AssertMode: backend, OptSize: size})
	if err != nil {
		t.Fatalf("%s %s size=%v: %v", path, backend, size, err)
	}
	return steps
}

// HIR split forwarded a local array (`u16 la[8]`) as a value parameter of
// array type; MIR2 verify refused the call ("incompatible type ptr for
// [8]u16"). The split-off function now receives the caller's array object by
// address and binds it as the original declaration was bound.
func TestSplitLocalArrayInputVMZ80(t *testing.T) {
	for _, c := range []struct {
		path    string
		asserts int
	}{{"testdata/split_local_array/refused.c", 1}, {"testdata/split_local_array/mem_49.c", 1}} {
		for _, backend := range []string{"mir2", "z80"} {
			for _, size := range []bool{false, true} {
				steps := compileAssertFile(t, c.path, backend, size, c.asserts)
				split := false
				for _, tr := range steps.Traces {
					split = split || tr.SplitFrom != ""
				}
				if !split {
					t.Fatalf("%s: no HIR split happened; the fixture no longer covers the split interface", c.path)
				}
			}
		}
	}
}
