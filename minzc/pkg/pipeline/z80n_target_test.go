package pipeline

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/nanz"
)

// compileZ80NSource compiles Nanz source for a backend with the Z80
// assertions enabled: for "z80n" they run on the Z80N emulator.
func compileZ80NSource(t *testing.T, backend, src string, optSize bool) Steps {
	t.Helper()
	hm, err := nanz.ParseWithOpts(src, "z80n.nanz", nanz.ParseOpts{})
	if err != nil {
		t.Fatal(err)
	}
	opt := DefaultOptions()
	opt.Backend, opt.AssertMode, opt.OptSize = backend, "z80", optSize
	steps, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatalf("%s (Osize=%v): %v", backend, optSize, err)
	}
	return steps
}

// ADR 0056 stage A: the Z80N forms are selected through the target and
// checked against host arithmetic on the Z80N emulator (edge values and a
// seeded sample, default and --Osize); the same source for the Z80 has none
// of them.
func TestZ80NTargetSelection(t *testing.T) {
	var b strings.Builder
	b.WriteString(`fun m8(a: u8, b: u8) -> u16 { return u16(a) * u16(b) }
fun m16x8(a: u16, b: u8) -> u16 { return a * u16(b) }
fun m16(a: u16, b: u16) -> u16 { return a * b }
fun s16(a: i16, b: i16) -> i16 { return a * b }
fun b8(a: u8, b: u8) -> u8 { return a * b }
fun k1000(a: u16) -> u16 { return a * 1000 }
fun k3(a: u16) -> u16 { return a * 3 }
fun shl5(a: u16) -> u16 { return a << 5 }
fun shl1(a: u16) -> u16 { return a << 1 }
fun shr6(a: u16) -> u16 { return a >> 6 }
fun sar11(a: i16) -> i16 { return a >> 11 }
fun shlv(a: u16, n: u8) -> u16 { return a << n }
fun shrv(a: u16, n: u8) -> u16 { return a >> n }
fun sarv(a: i16, n: u8) -> i16 { return a >> n }
fun addb(p: u16, x: u8) -> u16 { return p + u16(x) }
fun mask(x: u8, y: u8) -> u8 {
    var c: u8 = 0
    if (x & 12) == 0 { c = c + 1 }
    if (x & 48) != 0 { c = c + x }
    return c + y
}
`)
	r := rand.New(rand.NewSource(56))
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
			add("assert b8(%d, %d) == %d", x, y, x*y&255)
			c := 0
			if x&12 == 0 {
				c++
			}
			if x&48 != 0 {
				c += x
			}
			add("assert mask(%d, %d) == %d", x, y, (c+y)&255)
		}
	}
	for _, x := range e16 {
		for _, y := range e8 {
			add("assert m16x8(%d, %d) == %d", x, y, x*y&0xFFFF)
			add("assert addb(%d, %d) == %d", x, y, (x+y)&0xFFFF)
		}
		for _, y := range e16 {
			add("assert m16(%d, %d) == %d", x, y, x*y&0xFFFF)
			add("assert s16(%d, %d) == %d", s16(x), s16(y), s16(s16(x)*s16(y)))
		}
		add("assert k1000(%d) == %d", x, x*1000&0xFFFF)
		add("assert k3(%d) == %d", x, x*3&0xFFFF)
		add("assert shl5(%d) == %d", x, x<<5&0xFFFF)
		add("assert shl1(%d) == %d", x, x<<1&0xFFFF)
		add("assert shr6(%d) == %d", x, x>>6)
		add("assert sar11(%d) == %d", s16(x), s16(x)>>11)
		for _, n := range []int{0, 1, 7, 8, 9, 15, 16, 17, 31, 32, 200, 255} {
			sh := func(v int) int {
				if n >= 16 {
					return 0
				}
				return v << n & 0xFFFF
			}
			add("assert shlv(%d, %d) == %d", x, n, sh(x))
			sr := x >> min(n, 16)
			add("assert shrv(%d, %d) == %d", x, n, sr)
			add("assert sarv(%d, %d) == %d", s16(x), n, s16(x)>>min(n, 15))
		}
	}
	for k := 0; k < 60; k++ {
		x, y := r.Intn(65536), r.Intn(65536)
		add("assert m16(%d, %d) == %d", x, y, x*y&0xFFFF)
		add("assert s16(%d, %d) == %d", s16(x), s16(y), s16(s16(x)*s16(y)))
		add("assert m16x8(%d, %d) == %d", x, y&255, x*(y&255)&0xFFFF)
	}
	src := b.String()
	for _, optSize := range []bool{false, true} {
		next := compileZ80NSource(t, "z80n", src, optSize)
		if !next.z80n {
			t.Fatal("z80n compile did not record the Z80N target")
		}
		plain := compileZ80NSource(t, "z80", src, optSize)
		for _, form := range []string{"MUL D, E", "BSLA DE, B", "BSRL DE, B", "BSRA DE, B", "ADD HL, A", "TEST "} {
			if !strings.Contains(next.Assembly, form) {
				t.Errorf("Osize=%v: z80n assembly lacks %q", optSize, form)
			}
			if strings.Contains(plain.Assembly, form) {
				t.Errorf("Osize=%v: z80 assembly contains %q", optSize, form)
			}
		}
		if strings.Contains(next.Assembly, "_m16_") || strings.Contains(next.Assembly, "__mul8") || strings.Contains(next.Assembly, ".shift_loop_") {
			t.Errorf("Osize=%v: z80n kept a multiply or shift loop", optSize)
		}
		// Costs decide: a shift by one and a multiply by 3 keep the Z80 forms.
		for _, fn := range []string{"shl1:", "k3:"} {
			body := next.Assembly[strings.Index(next.Assembly, "\n"+fn):]
			body = body[:strings.Index(body, "RET")]
			if strings.Contains(body, "BSLA") || strings.Contains(body, "MUL") {
				t.Errorf("Osize=%v: %s took a Z80N form the costs reject:\n%s", optSize, fn, body)
			}
		}
	}
}

// Exhaustive u8 x u8 and every u16 multiplier for eight multiplicands, on
// the Z80N emulator: products against a running sum, as for the eZ80 MLT.
func TestZ80NMulExhaustive(t *testing.T) {
	// Chunks keep every assert inside the emulator's 10M T-state limit.
	src := `fun m8(a: u8, b: u8) -> u16 { return u16(a) * u16(b) }
fun m16(a: u16, b: u16) -> u16 { return a * b }
fun bytes(a0: u16) -> u16 {
    var bad: u16 = 0
    var a: u16 = a0
    while a < a0 + 32 {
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
fun words(a: u16, b0: u16) -> u16 {
    var bad: u16 = 0
    var ref: u16 = a * b0
    var b: u16 = b0
    var n: u16 = 0
    while n < 8192 {
        if m16(a, b) != ref { bad = bad + 1 }
        ref = ref + a
        b = b + 1
        n = n + 1
    }
    return bad
}
`
	var b strings.Builder
	b.WriteString(src)
	for a0 := 0; a0 < 256; a0 += 32 {
		fmt.Fprintf(&b, "assert bytes(%d) == 0\n", a0)
	}
	for _, a := range []int{1, 255, 256, 4097, 32767, 32768, 43981, 65535} {
		for b0 := 0; b0 < 65536; b0 += 8192 {
			fmt.Fprintf(&b, "assert words(%d, %d) == 0\n", a, b0)
		}
	}
	steps := compileZ80NSource(t, "z80n", b.String(), false)
	if !strings.Contains(steps.Assembly, "MUL D, E") {
		t.Fatal("no MUL D,E in the Z80N product")
	}
}
