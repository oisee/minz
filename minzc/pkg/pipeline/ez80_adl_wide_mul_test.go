package pipeline

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/nanz"
)

// Widening multiplies on eZ80 ADL (adl_wide_mul.go, z80codegen_mlt_wide.go):
// every recognised shape against a reference computed on the emulator by
// the generic 32-bit paths from a running sum (no multiply), over every
// value of the 8-bit operand (every one of 256 values spread over the
// 16-bit range for 16 x 16) and a dense set of 16-bit operands with all
// edges and sign combinations; plus seeded random host-checked asserts.
// Run with poisoned upper bytes, default and --Osize.

type wideShape struct {
	name   string
	aTy    string // i16 / u16
	bTy    string // i8 / u8 / i16 / u16
	resTy  string // i16 / u16
	k      int
	expr   string // body expression over a, b (for single products)
	params string
}

func wideMulShapes() []wideShape {
	var s []wideShape
	single := func(name, aTy, bTy, resTy string, k int) {
		s = append(s, wideShape{name: name, aTy: aTy, bTy: bTy, resTy: resTy, k: k,
			expr:   fmt.Sprintf("(a as i32 * b as i32 >> %d) as %s", k, resTy),
			params: fmt.Sprintf("a: %s, b: %s", aTy, bTy)})
	}
	for _, k := range []int{1, 5, 6, 7, 8, 9, 11, 12, 13, 14, 16} {
		single(fmt.Sprintf("ss%d", k), "i16", "i8", "i16", k)
	}
	single("su7", "i16", "u8", "i16", 7)
	single("su8", "i16", "u8", "i16", 8)
	single("su13", "i16", "u8", "i16", 13)
	single("us8", "u16", "i8", "i16", 8)
	single("uu8", "u16", "u8", "u16", 8)
	single("uu6", "u16", "u8", "u16", 6)
	single("uu13", "u16", "u8", "u16", 13)
	for _, k := range []int{1, 6, 7, 8, 10, 14, 15, 16} {
		single(fmt.Sprintf("ww%d", k), "i16", "i16", "i16", k)
	}
	single("wu10", "i16", "u16", "i16", 10)
	single("uw12", "u16", "i16", "i16", 12)
	single("uv16", "u16", "u16", "u16", 16)
	return s
}

func TestEZ80ADLWideMul(t *testing.T) {
	var b strings.Builder
	add := func(f string, args ...any) { fmt.Fprintf(&b, f+"\n", args...) }
	shapes := wideMulShapes()
	for _, sh := range shapes {
		add("fun %s(%s) -> %s { return %s }", sh.name, sh.params, sh.resTy, sh.expr)
		// Check over the 8-bit operand (or 256 values of a 16-bit one, step 257).
		switch sh.bTy {
		case "i8", "u8":
			lo, hi := -128, 128
			if sh.bTy == "u8" {
				lo, hi = 0, 256
			}
			add(`fun chk_%s(a: %s, r0: i32) -> u16 {
    var bad: u16 = 0
    var r: i32 = r0
    var b: i16 = %d
    while b < %d {
        if %s(a, b as %s) != (r >> %d) as %s { bad = bad + 1 }
        r = r + a as i32
        b = b + 1
    }
    return bad
}`, sh.name, sh.aTy, lo, hi, sh.name, sh.bTy, sh.k, sh.resTy)
		default:
			add(`fun chk_%s(a: %s, b0: %s, step: %s, r0: i32, da: i32) -> u16 {
    var bad: u16 = 0
    var r: i32 = r0
    var b: %s = b0
    var j: u16 = 0
    while j < 256 {
        if %s(a, b) != (r >> %d) as %s { bad = bad + 1 }
        r = r + da
        b = b + step
        j = j + 1
    }
    return bad
}`, sh.name, sh.aTy, sh.bTy, sh.bTy, sh.bTy, sh.name, sh.k, sh.resTy)
		}
	}
	// Sums of 16 x 8 products (24-bit accumulator).
	add(`fun d7(x: i16, c: i8, z: i16, s: i8) -> i16 { return ((x as i32 * c as i32 - z as i32 * s as i32) >> 7) as i16 }
fun d11(x: i16, c: i8, z: i16, s: i8) -> i16 { return ((x as i32 * c as i32 - z as i32 * s as i32) >> 11) as i16 }
fun d14(x: i16, c: i8, z: i16, s: i8) -> i16 { return ((x as i32 * c as i32 - z as i32 * s as i32) >> 14) as i16 }
fun p8(x: i16, c: i8, z: i16, s: i8) -> i16 { return ((x as i32 * c as i32 + z as i32 * s as i32) >> 8) as i16 }
fun t6(x: i16, c: i8, y: i16, d: i8, z: i16, e: i8) -> i16 { return ((x as i32 * c as i32 + y as i32 * d as i32 + z as i32 * e as i32) >> 6) as i16 }
fun m8(x: i16, c: u8, z: u16, s: u8) -> i16 { return ((x as i32 * c as i32 + z as i32 * s as i32) >> 8) as i16 }`)
	for _, f := range []struct{ name, k string }{{"d7", "7"}, {"d11", "11"}, {"d14", "14"}, {"p8", "8"}} {
		add(`fun chk_%s(x: i16, z: i16, s: i8, r0: i32) -> u16 {
    var bad: u16 = 0
    var r: i32 = r0
    var c: i16 = -128
    while c < 128 {
        if %s(x, c as i8, z, s) != (r >> %s) as i16 { bad = bad + 1 }
        r = r + x as i32
        c = c + 1
    }
    return bad
}`, f.name, f.name, f.k)
	}
	add(`fun chk_t6(x: i16, y: i16, d: i8, z: i16, e: i8, r0: i32) -> u16 {
    var bad: u16 = 0
    var r: i32 = r0
    var c: i16 = -128
    while c < 128 {
        if t6(x, c as i8, y, d, z, e) != (r >> 6) as i16 { bad = bad + 1 }
        r = r + x as i32
        c = c + 1
    }
    return bad
}
fun chk_m8(x: i16, z: u16, s: u8, r0: i32) -> u16 {
    var bad: u16 = 0
    var r: i32 = r0
    var c: i16 = 0
    while c < 256 {
        if m8(x, c as u8, z, s) != (r >> 8) as i16 { bad = bad + 1 }
        r = r + x as i32
        c = c + 1
    }
    return bad
}`)

	rnd := rand.New(rand.NewSource(29))
	dense := []int{-32768, -32767, -16385, -16384, -256, -255, -129, -128, -127, -2, -1, 0, 1, 2, 127, 128, 129, 255, 256, 257, 16383, 16384, 32766, 32767}
	for i := 0; i < 8; i++ {
		dense = append(dense, rnd.Intn(65536)-32768)
	}
	cast := func(v int, ty string) int {
		switch ty {
		case "u16":
			return v & 0xFFFF
		case "i16":
			v &= 0xFFFF
			if v >= 0x8000 {
				v -= 0x10000
			}
			return v
		case "u8":
			return v & 0xFF
		case "i8":
			v &= 0xFF
			if v >= 0x80 {
				v -= 0x100
			}
			return v
		}
		panic(ty)
	}
	win := func(p int64, k int, ty string) int { return cast(int(p>>k), ty) }
	for _, sh := range shapes {
		for _, d := range dense {
			a := cast(d, sh.aTy)
			switch sh.bTy {
			case "i8":
				add("assert chk_%s(%d, %d) == 0", sh.name, a, a*-128)
			case "u8":
				add("assert chk_%s(%d, %d) == 0", sh.name, a, 0)
			default:
				min := -32768
				if sh.bTy == "u16" {
					min = 0
				}
				// 255 steps never leave the operand's range.
				for _, bs := range [][2]int{{0, 257}, {300, 251}, {12345, 199}} {
					b0 := min + bs[0]
					add("assert chk_%s(%d, %d, %d, %d, %d) == 0", sh.name, a, b0, bs[1], a*b0, a*bs[1])
				}
			}
		}
		// Random host-checked asserts, edges of the 8/16-bit operand included.
		for i := 0; i < 24; i++ {
			a := cast(rnd.Intn(65536), sh.aTy)
			bv := cast(rnd.Intn(65536), sh.bTy)
			if i < 4 {
				bv = cast([]int{-128, 127, -32768, 32767}[i], sh.bTy)
			}
			add("assert %s(%d, %d) == %d", sh.name, a, bv, win(int64(a)*int64(bv), sh.k, sh.resTy))
		}
	}
	for _, f := range []string{"d7", "d11", "d14", "p8"} {
		for i, x := range dense {
			z := dense[(i*7+3)%len(dense)]
			for _, s := range []int{-128, -1, 0, 1, 127, rnd.Intn(256) - 128} {
				add("assert chk_%s(%d, %d, %d, %d) == 0", f, x, z, s, x*-128-z*s*map[bool]int{true: -1, false: 1}[f == "p8"])
			}
		}
	}
	for i, x := range dense {
		y, z := dense[(i*5+1)%len(dense)], dense[(i*11+7)%len(dense)]
		for _, de := range [][2]int{{-128, -128}, {127, -128}, {-1, 1}, {rnd.Intn(256) - 128, rnd.Intn(256) - 128}} {
			add("assert chk_t6(%d, %d, %d, %d, %d, %d) == 0", x, y, de[0], z, de[1], x*-128+y*de[0]+z*de[1])
		}
		zu := cast(z, "u16")
		for _, s := range []int{0, 1, 128, 255} {
			add("assert chk_m8(%d, %d, %d, %d) == 0", x, zu, s, zu*s)
		}
	}
	// Constant operands (8- and 16-bit, either side, negative).
	add(`fun kc1(a: i16) -> i16 { return (a as i32 * 37 >> 8) as i16 }
fun kc2(b: i8) -> i16 { return (834 as i32 * b as i32 >> 7) as i16 }
fun kc3(a: i16) -> i16 { return (a as i32 * -100 >> 7) as i16 }
fun kc4(a: i16) -> i16 { return (a as i32 * 12516 >> 14) as i16 }
fun kc5(a: u16) -> u16 { return (a as u32 * 200 >> 8) as u16 }`)
	for _, d := range dense {
		a := cast(d, "i16")
		add("assert kc1(%d) == %d", a, win(int64(a)*37, 8, "i16"))
		add("assert kc2(%d) == %d", cast(d, "i8"), win(834*int64(cast(d, "i8")), 7, "i16"))
		add("assert kc3(%d) == %d", a, win(int64(a)*-100, 7, "i16"))
		add("assert kc4(%d) == %d", a, win(int64(a)*12516, 14, "i16"))
		add("assert kc5(%d) == %d", cast(d, "u16"), win(int64(cast(d, "u16"))*200, 8, "u16"))
	}
	// Whole products (24/32-bit results).
	add(`fun f1(a: i16, b: i8) -> i32 { return a as i32 * b as i32 }
fun f2(a: u16, b: u8) -> u32 { return a as u32 * b as u32 }
fun f3(a: i16, b: u8, c: i32) -> i32 { return a as i32 * b as i32 + c }
fun f4(a: u16, b: u8) -> u24 { return a as u24 * b as u24 }
fun f5(a: u16, b: i8) -> i32 { return a as i32 * b as i32 }`)
	for i, d := range dense {
		a, u := cast(d, "i16"), cast(d, "u16")
		s8, u8 := cast(dense[(i*5+2)%len(dense)], "i8"), cast(dense[(i*3+1)%len(dense)], "u8")
		if i%4 == 0 {
			s8, u8 = -128, 255
		}
		add("assert f1(%d, %d) == %d", a, s8, a*s8)
		add("assert f2(%d, %d) == %d", u, u8, u*u8)
		add("assert f3(%d, %d, %d) == %d", a, u8, d*7, a*u8+d*7)
		add("assert f4(%d, %d) == %d", u, u8, u*u8)
		add("assert f5(%d, %d) == %d", u, s8, u*s8)
	}
	src := b.String()
	runEZ80Native(t, "wide_mul.nanz", src)

	// Every shape is an MLT form: no 32-bit multiply helper call is left in
	// the shape functions.
	hm, err := nanz.ParseWithOpts(src, "wide_mul.nanz", nanz.ParseOpts{PointerBits: 24})
	if err != nil {
		t.Fatal(err)
	}
	opt := DefaultOptions()
	opt.Backend, opt.AssertMode = "ez80", "none"
	steps, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range append(shapeNames(shapes), "d7", "d11", "d14", "p8", "t6", "m8", "kc1", "kc2", "kc3", "kc4", "kc5", "f1", "f2", "f4", "f5") {
		body := asmFunctionBody(steps.Assembly, name)
		if !strings.Contains(body, "MLT ") || strings.Contains(body, "CALL") {
			t.Fatalf("%s is not an inline MLT form:\n%s", name, body)
		}
	}
}

func shapeNames(s []wideShape) []string {
	var n []string
	for _, sh := range s {
		n = append(n, sh.name)
	}
	return n
}

// asmFunctionBody returns the lines of fn's body in asm (up to the next
// top-level label).
func asmFunctionBody(asm, fn string) string {
	lines := strings.Split(asm, "\n")
	var out []string
	in := false
	for _, l := range lines {
		if strings.HasPrefix(l, fn+":") {
			in = true
			continue
		}
		if in && len(l) > 0 && l[0] != ' ' && l[0] != '\t' && l[0] != ';' && l[0] != '.' {
			break
		}
		if in {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// The C idioms of the same shapes (casts to long, the usual arithmetic
// conversions of the narrow operand).
func TestEZ80ADLWideMulC(t *testing.T) {
	var b strings.Builder
	b.WriteString(`short ss7(short a, signed char b) { return (short)(((long)a * b) >> 7); }
short ss6(short a, signed char b) { return (short)((long)a * b >> 6); }
short su8(short a, unsigned char b) { return (short)(((long)a * b) >> 8); }
unsigned short uu8(unsigned short a, unsigned char b) { return (unsigned short)(((unsigned long)a * b) >> 8); }
short ww14(short a, short b) { return (short)(((long)a * b) >> 14); }
short ww10(short a, unsigned short b) { return (short)(((long)a * (long)b) >> 10); }
short d7(short x, signed char c, short z, signed char s) { return (short)(((long)x * c - (long)z * s) >> 7); }
short d11(short x, signed char c, short z, signed char s) { return (short)(((long)x * c - (long)z * s) >> 11); }
`)
	r := rand.New(rand.NewSource(291))
	s16 := func(v int) int {
		v &= 0xFFFF
		if v >= 0x8000 {
			v -= 0x10000
		}
		return v
	}
	s8 := func(v int) int {
		v &= 0xFF
		if v >= 0x80 {
			v -= 0x100
		}
		return v
	}
	edges := []int{-32768, -32767, -129, -128, -1, 0, 1, 127, 128, 255, 32767}
	for i := 0; i < 60; i++ {
		edges = append(edges, r.Intn(65536)-32768)
	}
	for i, a := range edges {
		b8 := s8(edges[(i*3+1)%len(edges)])
		if i%5 == 0 {
			b8 = -128
		}
		u8 := b8 & 0xFF
		b16 := s16(edges[(i*7+2)%len(edges)])
		x, z := a, s16(edges[(i*11+5)%len(edges)])
		c, s := s8(edges[(i*13+3)%len(edges)]), b8
		fmt.Fprintf(&b, "// assert ss7(%d, %d) == %d\n", a, b8, s16((a*b8)>>7))
		fmt.Fprintf(&b, "// assert ss6(%d, %d) == %d\n", a, b8, s16((a*b8)>>6))
		fmt.Fprintf(&b, "// assert su8(%d, %d) == %d\n", a, u8, s16((a*u8)>>8))
		fmt.Fprintf(&b, "// assert uu8(%d, %d) == %d\n", a&0xFFFF, u8, (((a&0xFFFF)*u8)>>8)&0xFFFF)
		fmt.Fprintf(&b, "// assert ww14(%d, %d) == %d\n", a, b16, s16((a*b16)>>14))
		fmt.Fprintf(&b, "// assert ww10(%d, %d) == %d\n", a, b16&0xFFFF, s16((a*(b16&0xFFFF))>>10))
		fmt.Fprintf(&b, "// assert d7(%d, %d, %d, %d) == %d\n", x, c, z, s, s16((x*c-z*s)>>7))
		fmt.Fprintf(&b, "// assert d11(%d, %d, %d, %d) == %d\n", x, c, z, s, s16((x*c-z*s)>>11))
	}
	runEZ80Native(t, "wide_mul.c", b.String())
}
