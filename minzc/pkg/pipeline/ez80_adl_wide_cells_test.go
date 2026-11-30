package pipeline

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
)

// Scalar 16-bit globals are three-byte cells in ADL (a padding byte after
// the value), so a 16-bit store from a pair is the single LD (nn),rr. The
// neighbours of every stored global must keep their values.
func TestEZ80ADLWideCells(t *testing.T) {
	src := `global a: i16 = 0
global b: i16 = 0
global c: u8 = 7
global d: u16 = 0
global e: [u16; 2]

fun put(x: i16, y: i16) -> void {
    a = x
    b = y
    d = u16(x + y)
}

fun t1() -> i16 {
    e[0] = 11
    e[1] = 22
    put(-3, 1000)
    return a + b + i16(c) + i16(d) + i16(e[0]) + i16(e[1])
}

fun t2() -> u16 {
    put(300, -301)
    return d
}

assert t1() == 2034
assert t2() == 65535
`
	runEZ80Native(t, "wide_cells.nanz", src)
	hm, err := nanz.ParseWithOpts(src, "wide_cells.nanz", nanz.ParseOpts{PointerBits: 24})
	if err != nil {
		t.Fatal(err)
	}
	hm.AssertStats = &hir.AssertStats{}
	opt := DefaultOptions()
	opt.Backend = "ez80"
	s, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatal(err)
	}
	asm := s.Assembly
	if !strings.Contains(asm, "LD (v_a), ") || !strings.Contains(asm, "LD (v_b), ") {
		t.Errorf("16-bit global stores are not single pair stores:\n%s", asm)
	}
	if strings.Contains(asm, "LD (v_a+1), A") || strings.Contains(asm, "LD (v_b+1), A") {
		t.Errorf("byte-wise store of a three-byte cell:\n%s", asm)
	}
	if n := strings.Count(asm, "padding byte of a 16-bit cell"); n != 3 {
		t.Errorf("want 3 padded cells (a, b, d), got %d:\n%s", n, asm)
	}
}
