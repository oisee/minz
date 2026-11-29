package pipeline

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/nanz"
)

// mir2.InlineSmall on eZ80: small acyclic leaves (compare chains, a negate,
// a bounded table read through a pointer) are inlined at every call site, and
// the results match host arithmetic on the emulator with poisoned upper bytes.
func TestEZ80InlineSmallLeaves(t *testing.T) {
	var b strings.Builder
	b.WriteString(`fun absi(a: i16) -> i16 {
    if a < 0 { return -a }
    return a
}
fun clampi(v: i16, lo: i16, hi: i16) -> i16 {
    if v < lo { return lo }
    if v > hi { return hi }
    return v
}
global tab: [u8; 8] = [9, 2, 3, 4, 5, 6, 7, 8]
fun at(i: u8) -> u8 {
    if i > 7 { return 0 }
    return tab[i]
}
fun wat(p: ^u8, i: u8) -> u8 {
    return p[i] + 1
}
fun run(n: i16) -> i16 {
    var s: i16 = 0
    var i: i16 = 0
    while i < n {
        s = s + absi(i - 5) + clampi(i, -2, 4) + i16(at(u8(i))) + i16(wat(&tab[0], u8(i) & 7))
        i = i + 1
    }
    return s
}
`)
	tab := []int{9, 2, 3, 4, 5, 6, 7, 8}
	abs := func(x int) int {
		if x < 0 {
			return -x
		}
		return x
	}
	clamp := func(v, lo, hi int) int {
		if v < lo {
			return lo
		}
		if v > hi {
			return hi
		}
		return v
	}
	for _, n := range []int{0, 1, 7, 8, 9, 30} {
		s := 0
		for i := 0; i < n; i++ {
			at := 0
			if i <= 7 {
				at = tab[i]
			}
			s += abs(i-5) + clamp(i, -2, 4) + at + tab[i&7] + 1
		}
		fmt.Fprintf(&b, "assert run(%d) == %d\n", n, s)
	}
	for _, x := range []int{-32768, -32767, -300, -1, 0, 1, 32767} {
		fmt.Fprintf(&b, "assert absi(%d) == %d\n", x, int(int16(abs(x))))
		fmt.Fprintf(&b, "assert clampi(%d, -100, 100) == %d\n", x, clamp(x, -100, 100))
	}
	src := b.String()
	runEZ80Native(t, "inline_small.nanz", src)

	hm, err := nanz.ParseWithOpts(src, "inline_small.nanz", nanz.ParseOpts{PointerBits: 24})
	if err != nil {
		t.Fatal(err)
	}
	opt := DefaultOptions()
	opt.Backend, opt.AssertMode = "ez80", "none"
	steps, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatal(err)
	}
	run := steps.Assembly[strings.Index(steps.Assembly, "\nrun:"):]
	for _, callee := range []string{"absi", "clampi", "at", "wat"} {
		if strings.Contains(run, "CALL "+callee+"\n") {
			t.Fatalf("%s still called from run:\n%s", callee, run)
		}
	}
}
