package pipeline

import (
	"testing"

	"github.com/minz/minzc/pkg/hir"
)

// A word `i = i + 1` whose constant 1 the allocator put in HL and whose
// result shares lhs's pair (BC) was emitted as PUSH BC / POP HL / ADD HL,HL:
// genBinOp did not swap the operands away from HL because it expected the
// in-place INC peephole, which only fires when the add's flags are
// unobserved. Here they are observed, the ADD path loaded lhs over the
// constant, and the loop from 0 never ended. The shape (a conditional call
// before the loop, a callee with its own loop, an index base + i) is what
// gives the constant HL on the eZ80; the defect is target-independent.
const wordUnitStepSource = `global blk: [u8; 64]
global base: u16 = 0
global n: u16 = 0

fun clear() -> void {
    var j: u16 = 0
    while j < base {
        blk[j] = 0
        j = j + 1
    }
    base = 0
}

fun g() -> void {
    if base > 40 {
        clear()
    }
    var i: u16 = 0
    while i < n {
        blk[base + i] = 7
        i = i + 1
    }
}

fun run() -> u16 {
    n = 5
    base = 2
    g()
    var s: u16 = 0
    var k: u16 = 0
    while k < 10 {
        s = s + u16(blk[k]) * (k + 1)
        k = k + 1
    }
    return s
}
`

func TestWordUnitStepWithConstantInHL(t *testing.T) {
	// blk[2..6] = 7: 7 * (3 + 4 + 5 + 6 + 7) = 175.
	runEZ80Native(t, "word_unit_step.nanz", wordUnitStepSource+"\nassert run() == 175\n")
	if stats := runNanzAsserts(t, wordUnitStepSource+"\nassert run() == 175 via z80\n", "word_unit_step.nanz"); stats != (hir.AssertStats{Executed: 1, Passed: 1}) {
		t.Fatalf("Z80 assert stats = %+v", stats)
	}
}
