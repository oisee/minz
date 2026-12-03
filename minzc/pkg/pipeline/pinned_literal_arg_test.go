package pipeline

import (
	"strings"
	"testing"
)

// TestLiteralForPinnedParamLoadsItsRegister: a literal passed to a
// parameter pinned with @z80_e is loaded straight into E. It used to be built
// in the positional class's register and copied: LD C,15 / LD E,C.
func TestLiteralForPinnedParamLoadsItsRegister(t *testing.T) {
	const source = `fun pair_sum(@z80_a r: u8, @z80_e v: u8) -> u8 {
    asm z80 (in r, v) (ret A) (clob A, F) {
        ADD A, E
    }
}

fun use_pins() -> u8 {
    return pair_sum(8, 15)
}

assert use_pins() == 23 via z80
`
	asm, stats := compileNanzAssembly(t, source, "pinned_literal.nanz")
	if stats.Executed != 1 || stats.Passed != 1 {
		t.Fatalf("assert stats = %+v", stats)
	}
	caller := functionText(asm, "use_pins")
	if !strings.Contains(caller, "LD E, 15") || strings.Contains(caller, "LD E, C") {
		t.Errorf("literal for @z80_e is not loaded into E:\n%s", caller)
	}
}
