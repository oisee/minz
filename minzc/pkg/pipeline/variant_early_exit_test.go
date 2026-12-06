package pipeline

import (
	"regexp"
	"testing"

	"github.com/minz/minzc/pkg/nanz"
)

// A loop with a return inside has two exits. The worst-path scorer prices
// the early exit as its path plus every repeat, so the search still scores
// such a function instead of skipping it (trace "0->0"). The asserts run on
// the MIR VM and the Z80 emulator for whichever recipe the search keeps.
func TestVariantSearchScoresEarlyExitLoops(t *testing.T) {
	const source = `
fun twomiss(x: u8, y: u8) -> u8 {
    var a: u8 = x
    var b: u8 = y
    var miss: u8 = 0
    for i in 0..8 {
        if (a & 1) != (b & 1) {
            miss = miss + 1
            if miss == 2 { return 0 }
        }
        a = a >> 1
        b = b >> 1
    }
    return 1
}
assert twomiss(0x55, 0x55) == 1
assert twomiss(0x55, 0x54) == 1
assert twomiss(0x55, 0x56) == 0
assert twomiss(0, 0x80) == 1
assert twomiss(0, 0x81) == 0
`
	h, err := nanz.Parse(source, "early_exit.nanz")
	if err != nil {
		t.Fatal(err)
	}
	s, err := CompileHIRSteps(h, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	tr := s.Traces["twomiss"]
	if tr == nil {
		t.Fatal("no trace for twomiss")
	}
	m := regexp.MustCompile(`/(\d+)->(\d+)$`).FindStringSubmatch(tr.Variant)
	if m == nil || m[1] == "0" {
		t.Fatalf("early-exit loop was not scored: variant %q", tr.Variant)
	}
}
