package pipeline

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/hir"
)

// Q05: i16 >> 8..15 is a byte move, a sign fill and count-8 byte shifts, also
// with the accumulator live across the shift. Checked on the Z80 (with MIR2)
// and on the eZ80 in ADL over edge values.
func TestSarWordByteMoveNative(t *testing.T) {
	vals := []int{-32768, -32767, -30000, -257, -256, -255, -129, -128, -127, -2, -1, 0, 1, 127, 128, 255, 256, 257, 30000, 32766, 32767}
	var src, asserts strings.Builder
	n := 0
	for c := 8; c <= 15; c++ {
		fmt.Fprintf(&src, "fun sar%d(v: i16) -> i16 {\n    return v >> %d\n}\n", c, c)
		// A byte stays live across the shift.
		fmt.Fprintf(&src, "fun sarlive%d(v: i16, b: u8) -> i16 {\n    let s: i16 = v >> %d\n    return s + i16(b)\n}\n", c, c)
		for _, v := range vals {
			fmt.Fprintf(&asserts, "assert sar%d(%d) == %d\n", c, v, v>>c)
			fmt.Fprintf(&asserts, "assert sarlive%d(%d, 77) == %d\n", c, v, (v>>c)+77)
			n += 2
		}
	}
	source := src.String() + asserts.String()
	if stats := runNanzAsserts(t, source, "sar_bytes.nanz"); stats != (hir.AssertStats{Executed: 2 * n, Passed: 2 * n}) {
		t.Fatalf("asserts %+v, want %d per backend", stats, n)
	}
	runEZ80Native(t, "sar_bytes.nanz", source)
}
