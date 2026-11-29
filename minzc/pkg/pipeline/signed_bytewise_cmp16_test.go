package pipeline

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
)

// signedCmp16Source builds branch-only i16 orderings against constants and
// between registers, with asserts over edge values and the expected results
// computed here on the host.
func signedCmp16Source() (string, int) {
	vals := []int{-32768, -32767, -257, -256, -255, -129, -128, -1, 0, 1, 15, 16, 17, 127, 128, 255, 256, 32766, 32767}
	ks := []int{-32768, -256, -1, 0, 16, 255, 256, 32767}
	ops := []struct {
		name, op string
		f        func(a, b int) bool
	}{
		{"lt", "<", func(a, b int) bool { return a < b }},
		{"le", "<=", func(a, b int) bool { return a <= b }},
		{"gt", ">", func(a, b int) bool { return a > b }},
		{"ge", ">=", func(a, b int) bool { return a >= b }},
	}
	var src, asserts strings.Builder
	src.WriteString("global gs: u8 = 0\n")
	n := 0
	want := func(ok bool) int {
		if ok {
			return 3
		}
		return 7
	}
	for _, o := range ops {
		for i, k := range ks {
			fmt.Fprintf(&src, "fun %s_k%d(x: i16) -> void {\n    if x %s %d { gs = 3 }\n}\nfun t_%s_k%d(x: i16) -> u8 {\n    gs = 7\n    %s_k%d(x)\n    return gs\n}\n", o.name, i, o.op, k, o.name, i, o.name, i)
			for _, v := range vals {
				fmt.Fprintf(&asserts, "assert t_%s_k%d(%d) == %d\n", o.name, i, v, want(o.f(v, k)))
				n++
			}
		}
		fmt.Fprintf(&src, "fun %s_r(x: i16, y: i16) -> void {\n    if x %s y { gs = 3 }\n}\nfun t_%s_r(x: i16, y: i16) -> u8 {\n    gs = 7\n    %s_r(x, y)\n    return gs\n}\n", o.name, o.op, o.name, o.name)
		for a := 0; a < len(vals); a += 2 {
			for b := 1; b < len(vals); b += 3 {
				fmt.Fprintf(&asserts, "assert t_%s_r(%d, %d) == %d\n", o.name, vals[a], vals[b], want(o.f(vals[a], vals[b])))
				n++
			}
		}
	}
	return src.String() + asserts.String(), n
}

// Q03: a branch-only signed i16 ordering is LD A,lo / SUB / LD A,hi / SBC A
// with the branch on S xor V, on the Z80 and in eZ80 ADL (default, --Osize).
func TestSignedBytewiseCmp16Native(t *testing.T) {
	src, n := signedCmp16Source()
	if stats := runNanzAsserts(t, src, "signed_cmp16.nanz"); stats != (hir.AssertStats{Executed: 2 * n, Passed: 2 * n}) {
		t.Fatalf("Z80/MIR2 asserts %+v, want %d each", stats, n)
	}
	runEZ80Native(t, "signed_cmp16.nanz", src)
	hm, err := nanz.Parse(src, "signed_cmp16.nanz")
	if err != nil {
		t.Fatal(err)
	}
	steps, err := CompileHIRSteps(hm, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if c := strings.Count(steps.Assembly, "SBC A, "); c < 32 {
		t.Fatalf("bytewise signed compares: %d SBC A, want at least 32\n%s", c, steps.Assembly)
	}
}
