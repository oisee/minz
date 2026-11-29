package pipeline

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/nanz"
)

// MLT multiplies (z80codegen_mlt.go): every form against host arithmetic on
// edge values and a seeded random sample, run on pkg/ez80emu with poisoned
// upper bytes (default and --Osize).
func TestEZ80ADLMulMLT(t *testing.T) {
	var b strings.Builder
	b.WriteString(`fun m8(a: u8, b: u8) -> u16 { return u16(a) * u16(b) }
fun m16x8(a: u16, b: u8) -> u16 { return a * u16(b) }
fun m16(a: u16, b: u16) -> u16 { return a * b }
fun s16(a: i16, b: i16) -> i16 { return a * b }
fun hi8(a: u8, b: u8) -> u8 { return u8((u16(a) * u16(b)) >> 8) }
fun k91(a: u16) -> u16 { return a * 91 }
fun b8(a: u8, b: u8) -> u8 { return a * b }
fun sb8(a: i8, b: i8) -> i8 { return a * b }
fun k1000(a: u16) -> u16 { return a * 1000 }
global acc: u16 = 0
fun dot(n: u8) -> u16 {
    var i: u8 = 0
    var s: u16 = 0
    while i < n {
        s = s + u16(i) * u16(i + 3)
        i = i + 1
    }
    return s
}
`)
	r := rand.New(rand.NewSource(27))
	e8 := []int{0, 1, 2, 3, 127, 128, 129, 254, 255}
	e16 := []int{0, 1, 2, 255, 256, 257, 0x7FFF, 0x8000, 0x8001, 0xFF00, 0xFFFE, 0xFFFF, 0x1234}
	s16 := func(x int) int {
		x &= 0xFFFF
		if x >= 0x8000 {
			x -= 0x10000
		}
		return x
	}
	add := func(f string, args ...any) { fmt.Fprintf(&b, f+"\n", args...) }
	for _, x := range e8 {
		for _, y := range e8 {
			add("assert m8(%d, %d) == %d", x, y, x*y)
			add("assert hi8(%d, %d) == %d", x, y, x*y>>8)
			add("assert b8(%d, %d) == %d", x, y, x*y&255)
			sx, sy := int(int8(x)), int(int8(y))
			add("assert sb8(%d, %d) == %d", sx, sy, int(int8(sx*sy)))
		}
	}
	for k := 0; k < 40; k++ {
		x, y := r.Intn(256), r.Intn(256)
		add("assert m8(%d, %d) == %d", x, y, x*y)
	}
	for _, x := range e16 {
		for _, y := range e8 {
			add("assert m16x8(%d, %d) == %d", x, y, x*y&0xFFFF)
		}
		for _, y := range e16 {
			add("assert m16(%d, %d) == %d", x, y, x*y&0xFFFF)
			add("assert s16(%d, %d) == %d", s16(x), s16(y), s16(s16(x)*s16(y)))
		}
		add("assert k91(%d) == %d", x, x*91&0xFFFF)
		add("assert k1000(%d) == %d", x, x*1000&0xFFFF)
	}
	for k := 0; k < 60; k++ {
		x, y := r.Intn(65536), r.Intn(65536)
		add("assert m16(%d, %d) == %d", x, y, x*y&0xFFFF)
		add("assert s16(%d, %d) == %d", s16(x), s16(y), s16(s16(x)*s16(y)))
		add("assert m16x8(%d, %d) == %d", x, y&255, x*(y&255)&0xFFFF)
	}
	dot := 0
	for i := 0; i < 200; i++ {
		dot += i * (i + 3)
	}
	add("assert dot(200) == %d", dot&0xFFFF)
	src := b.String()
	runEZ80Native(t, "mlt.nanz", src)

	// The forms are MLT sequences, not shift-and-add loops.
	hm, err := nanz.ParseWithOpts(src, "mlt.nanz", nanz.ParseOpts{PointerBits: 24})
	if err != nil {
		t.Fatal(err)
	}
	opt := DefaultOptions()
	opt.Backend, opt.AssertMode = "ez80", "none"
	steps, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(steps.Assembly, "MLT "); n < 10 {
		t.Fatalf("%d MLT instructions, want MLT forms:\n%s", n, steps.Assembly)
	}
	if strings.Contains(steps.Assembly, "_m16_") {
		t.Fatalf("shift-and-add multiply loop left:\n%s", steps.Assembly)
	}

}

// Exhaustive u8 x u8 and, for eight multiplicands, every u16 multiplier:
// the product is compared with a running sum (ref(b+1) = ref(b) + a) on the
// emulator, the assert reads the number of mismatches.
func TestEZ80ADLMulMLTExhaustive(t *testing.T) {
	src := `fun m8(a: u8, b: u8) -> u16 { return u16(a) * u16(b) }
fun m16(a: u16, b: u16) -> u16 { return a * b }
fun bytes() -> u16 {
    var bad: u16 = 0
    var a: u16 = 0
    while a < 256 {
        var ref: u16 = 0
        var b: u16 = 0
        while b < 256 {
            if m8(u8(a), u8(b)) != ref { bad = bad + 1 }
            ref = ref + a
            b = b + 1
        }
        a = a + 1
    }
    return bad
}
fun words(a: u16) -> u16 {
    var bad: u16 = 0
    var ref: u16 = 0
    var b: u16 = 0
    var more: bool = true
    while more {
        if m16(a, b) != ref { bad = bad + 1 }
        ref = ref + a
        b = b + 1
        more = b != 0
    }
    return bad
}
assert bytes() == 0
assert words(65535) == 0
assert words(32768) == 0
assert words(4660) == 0
assert words(255) == 0
assert words(256) == 0
assert words(43981) == 0
assert words(1) == 0
assert words(32767) == 0
`
	runEZ80Native(t, "mlt_exhaustive.nanz", src)
}
