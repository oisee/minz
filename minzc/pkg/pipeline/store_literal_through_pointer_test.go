package pipeline

import (
	"testing"

	"github.com/minz/minzc/pkg/hir"
)

// R02: an untyped integer literal stored through ^T takes T, also negative
// and in a loop that walks the pointer; Z80 (with MIR2) and eZ80 ADL.
func TestStoreUntypedLiteralThroughPointer(t *testing.T) {
	const source = `global hz: [i16; 4]
global hu: [u16; 2]
global hb: [i8; 2]

fun fill(n: u8) -> i16 {
    var hp: ^i16 = &hz[0]
    var k: u8 = n
    while k != 0 {
        hp^ = 5
        hp = hp + 2
        k = k - 1
    }
    return hz[0] + hz[1]
}

fun neg() -> i16 {
    var hp: ^i16 = &hz[2]
    hp^ = -300
    return hz[2]
}

fun wide() -> u16 {
    var p: ^u16 = &hu[1]
    p^ = 60000
    return hu[1]
}

fun small() -> i8 {
    var p: ^i8 = &hb[0]
    p^ = -7
    return hb[0]
}

assert fill(2) == 10
assert neg() == -300
assert wide() == 60000
assert small() == -7
`
	if stats := runNanzAsserts(t, source, "store_literal.nanz"); stats != (hir.AssertStats{Executed: 8, Passed: 8}) {
		t.Fatalf("asserts %+v", stats)
	}
	runEZ80Native(t, "store_literal.nanz", source)
}
