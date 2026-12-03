package pipeline

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
)

// A one-block leaf that is a single fused wide multiply, here the 2.14 fixed
// point product, is inlined on eZ80 in the default profile
// (trivialInlineSize): the call, the return and the caller's saves around it
// go. Not under --Osize, and not on the Z80.
const wideMulLeafSrc = `global out: [i16; 4]
fun qmul14(a: i16, b: i16) -> i16 {
    return (a as i32 * b as i32 >> 14) as i16
}
fun mix(a: i16, c: i16, b: i16, s: i16) -> i16 {
    return qmul14(a, c) - qmul14(b, s)
}
fun main() -> void {
    out[0] = mix(16384, 300, -8192, 1000)
    out[1] = mix(-12000, 15000, 9000, -9000)
    out[2] = qmul14(-32768, -32768)
    out[3] = qmul14(32767, -1)
}
`

func TestEZ80WideMulLeafInlined(t *testing.T) {
	_, asm, read := runEZ80Bare(t, "wide_mul_leaf.nanz", wideMulLeafSrc)
	for i, want := range []int{800, -6043, 0, -2} {
		if got := read("out", i); got != want {
			t.Fatalf("out[%d] = %d, want %d\n%s", i, got, want, asm)
		}
	}
	if strings.Contains(asmFunctionBody(asm, "mix"), "CALL qmul14") {
		t.Fatalf("qmul14 not inlined into mix on eZ80:\n%s", asmFunctionBody(asm, "mix"))
	}
	for _, c := range []struct {
		backend string
		size    bool
	}{{"ez80", true}, {"z80", false}} {
		hm, err := nanz.ParseWithOpts(wideMulLeafSrc, "wide_mul_leaf.nanz", nanz.ParseOpts{PointerBits: map[string]int{"ez80": 24, "z80": 16}[c.backend]})
		if err != nil {
			t.Fatal(err)
		}
		hm.AssertStats = &hir.AssertStats{}
		opt := DefaultOptions()
		opt.Backend, opt.OptSize, opt.AssertMode = c.backend, c.size, "none"
		steps, err := CompileHIRSteps(hm, opt)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(asmFunctionBody(steps.Assembly, "mix"), "CALL qmul14") {
			t.Errorf("%s OptSize=%v: qmul14 inlined, want a call:\n%s", c.backend, c.size, asmFunctionBody(steps.Assembly, "mix"))
		}
	}
}
