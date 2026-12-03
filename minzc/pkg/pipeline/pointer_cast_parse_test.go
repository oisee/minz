package pipeline

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/nanz"
)

// TestCastToPointerType: `x as ^u8` / `(x + 2) as ^u16` parse and give typed
// pointers (the word store and load go through the cast). It used to fail
// with "expected token kind 1, got ^".
func TestCastToPointerType(t *testing.T) {
	const source = `global base: u16 = 0x9000

fun poke_via_cast(v: u8) -> u8 {
    let q: ^u8 = base as ^u8
    q^ = v
    let w: ^u16 = (base + 2) as ^u16
    w^ = 0x1234
    return q^ + (w^ as u8)
}

assert poke_via_cast(7) == 0x3B via z80
`
	if _, stats := compileNanzAssembly(t, source, "pointer_cast.nanz"); stats.Executed != 1 || stats.Passed != 1 {
		t.Fatalf("assert stats = %+v", stats)
	}
	_, err := nanz.Parse("global p: u16 = 0\nfun f() -> void {\n    let q: ^u8 = p as Foo\n}\n", "bad_cast.nanz")
	if err == nil || !strings.Contains(err.Error(), "or a pointer type ^T") {
		t.Fatalf("unknown cast target: %v", err)
	}
}
