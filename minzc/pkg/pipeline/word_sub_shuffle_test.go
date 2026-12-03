package pipeline

import (
	"strings"
	"testing"
)

// TestWordSubOperandsInPlaceNoShuffle: `lost = lost + (want - got)` with
// want in HL, got in DE and the difference going to DE emitted
// PUSH HL / PUSH DE / POP DE / POP HL to "move" the operands where they
// already were, then copied the sum through HL with HL saved around it.
// The subtraction now uses the operands in place and the sum goes
// EX DE,HL / ADD HL,BC / EX DE,HL.
func TestWordSubOperandsInPlaceNoShuffle(t *testing.T) {
	const source = `global lost: u16 = 0

fun settle(want: u16, got: u16) -> u16 {
    if want > got {
        lost = lost + (want - got)
        return want
    }
    return got
}

fun run() -> u16 {
    lost = 5
    let a: u16 = settle(12, 10)
    let b: u16 = settle(3, 9)
    let c: u16 = settle(1000, 1)
    return lost + a + b + c
}

assert run() == 2027
assert settle(7, 7) == 7
`
	asm, stats := compileNanzAssembly(t, source, "word_sub_shuffle.nanz")
	if stats.Executed != 4 || stats.Passed != 4 {
		t.Fatalf("assert stats = %+v", stats)
	}
	body := functionText(asm, "settle")
	if strings.Contains(body, "PUSH DE\n    POP DE") {
		t.Errorf("empty PUSH DE / POP DE pair:\n%s", body)
	}
	if !strings.Contains(body, "EX DE, HL\n    ADD HL, BC\n    EX DE, HL") {
		t.Errorf("sum into DE is not EX DE,HL / ADD HL,BC / EX DE,HL:\n%s", body)
	}
}
