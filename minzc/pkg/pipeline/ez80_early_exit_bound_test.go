package pipeline

import (
	"strings"
	"testing"
)

// TestEZ80EarlyExitBound runs the opt-in fold of a loop's first-in-the-body
// constant exit into its bound (FoldEarlyExitIntoLoopBound, early_exit_bound.go;
// MZ_W90_EXITBOUND=1): x9 must keep its result, get faster and show the
// fold; the near misses (a store before the test, another value returned
// after the loop) must keep their results and not fold. scripts/fuzz_nowrap.py
// generates the random shapes (exitb).
func TestEZ80EarlyExitBound(t *testing.T) {
	t.Setenv("MZ_W90_EXITBOUND", "1")
	cycles, shown, asm := runGapExample(t, "x9_early_exit_bound")
	if got := bytesHex(shown); got != "75ce" {
		t.Fatalf("x9 shown %s, want 75ce", got)
	}
	if !strings.Contains(asm, "_eb_min:") {
		t.Fatalf("x9 not folded")
	}
	if cycles >= 13057 {
		t.Errorf("x9 %d cycles with the fold, want fewer than 13057", cycles)
	}
	t.Logf("x9 with the fold: %d cycles", cycles)

	near := map[string]string{
		// A store between the two tests: the iteration that leaves runs it.
		"store": `global lim: [i16; 48]
global seen: i16 = 0
fun span(lo: i16, hi: i16, y: i16) -> i16 {
    var c: i16 = lo
    var s: i16 = y
    while c <= hi {
        seen = c
        if c > 40 { return s }
        s = s + lim[u16(c & 31)] + c
        c = c + 1
    }
    return s
}
fun main() -> void {
    show16(span(30, 60, 5) + seen)
    show16(span(-3, 10, 7) + seen)
}`,
		// The loop's end returns another value than the exit.
		"diffret": `fun span(lo: i16, hi: i16, y: i16) -> i16 {
    var c: i16 = lo
    var s: i16 = y
    var q: i16 = 1
    while c <= hi {
        if c > 40 { return s }
        s = s + c
        q = q * 3 + 1
        c = c + 1
    }
    return q
}
fun main() -> void {
    show16(span(30, 60, 5))
    show16(span(-3, 10, 7))
}`,
	}
	want := map[string]string{"store": "af014200", "diffret": "86013579"}
	for name, src := range near {
		_, shown, asm := runEZ80HarnessSource(t, name, src)
		if got := bytesHex(shown); got != want[name] {
			t.Errorf("%s: shown %s, want %s", name, got, want[name])
		}
		if strings.Contains(asm, "_eb_min:") {
			t.Errorf("%s: folded", name)
		}
	}
}
