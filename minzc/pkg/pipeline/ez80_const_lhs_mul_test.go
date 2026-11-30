package pipeline

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
)

// A constant left multiply operand (2 * lim) is strength-reduced like a
// constant right operand in ADL; it reached the 16-iteration shift-and-add
// loop whenever the other operand was not in HL.
const ez80ConstLHSMulSrc = `global g1: u16 = 0
global g2: u16 = 0

fun within(x: i16, lim: u16, y: i16) -> bool {
    if u16(x + i16(lim)) > 2 * lim || u16(y + i16(lim)) > 2 * lim {
        return false
    }
    return true
}

fun mix(a: u16, b: u16, c: u16) -> u16 {
    g1 = a + c
    g2 = b
    return 3 * b + 1000 * a + 4 * c
}

assert within(10, 2047, -20) == true
assert within(3000, 2047, 0) == false
assert within(0, 1023, -1100) == false
assert mix(1, 2, 3) == 1018
assert mix(65535, 7, 9) == 64593
`

func TestEZ80ConstLHSMul(t *testing.T) {
	runEZ80Native(t, "const_lhs_mul.nanz", ez80ConstLHSMulSrc)
	hm, err := nanz.ParseWithOpts(ez80ConstLHSMulSrc, "const_lhs_mul.nanz", nanz.ParseOpts{PointerBits: 24})
	if err != nil {
		t.Fatal(err)
	}
	hm.AssertStats = &hir.AssertStats{}
	opt := DefaultOptions()
	opt.Backend = "ez80"
	opt.AssertMode = "none"
	s, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.Assembly, "16-iter shift-and-add") {
		t.Errorf("constant multiply reached the shift-and-add loop:\n%s", s.Assembly)
	}
}
