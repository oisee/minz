package nanz_test

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/pipeline"
)

// A polling loop `while (s & bits) == 0 { s = read() }; return s` keeps s in
// A across the test. The AND already sets Z for s & bits, so the loop head
// is AND / RET NZ with s saved once around the AND: no LD A,r / AND A
// retest, no save of A before a comparison, and no dead copy of the masked
// value to its home.
func TestZeroResultFlagsPollingLoop(t *testing.T) {
	src := `
global seq: [u8; 8]
global idx: u8
fun rd() -> u8 {
    let v: u8 = seq[idx]
    idx = idx + 1
    return v
}
fun wait(bits: u8) -> u8 {
    var s: u8 = rd()
    while (s & bits) == 0 {
        s = rd()
    }
    return s
}
fun run(bits: u8) -> u8 {
    seq[0] = 0x10
    seq[1] = 0x20
    seq[2] = 0x84
    seq[3] = 0x03
    seq[4] = 0xFF
    idx = 0
    return wait(bits)
}
assert run(0x10) == 0x10
assert run(0x04) == 0x84
assert run(0x01) == 0x03
assert run(0x40) == 0xFF
assert run(0x80) == 0x84
assert run(0x20) == 0x20
`
	if err := g0RunAsserts(t, src); err != nil {
		t.Fatal(err)
	}
	m, err := nanz.Parse(src, "zero_result_flags")
	if err != nil {
		t.Fatal(err)
	}
	steps, err := pipeline.CompileHIRSteps(m, pipeline.DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(steps.Assembly, "\nwait:")
	if start < 0 {
		t.Fatal("wait not found in assembly")
	}
	body := steps.Assembly[start:]
	if end := strings.Index(body, "\n; fun "); end >= 0 {
		body = body[:end]
	}
	for _, bad := range []string{"AND A", "OR A", "preserve live accumulator before CMP"} {
		if strings.Contains(body, bad) {
			t.Fatalf("zero test of s & bits not taken from the AND (%q):\n%s", bad, body)
		}
	}
	saves := 0
	for _, line := range strings.Split(body, "\n") {
		if f := strings.Fields(strings.SplitN(line, ";", 2)[0]); len(f) == 3 && f[0] == "LD" && f[2] == "A" {
			saves++
		}
	}
	// One save of s per copy of the loop test (the head and its rotated copy).
	if saves > 2 {
		t.Fatalf("s saved more than once per test, or the masked value copied:\n%s", body)
	}
}
