package pipeline

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/nanz"
)

// An 8.8 fraction kept in a word and masked back to a byte each step
// (yl = yl + sl; yh += sh + yl>>8; yl &= 255) is computed in bytes on the
// eZ80 (NarrowByteCarryWords, then JR NC / INC for the carry). The walk's
// results must match the word arithmetic for steps with and without carry,
// a zero and a full fraction step, and negative integer steps.
func TestEZ80NarrowCarryWords(t *testing.T) {
	type call struct {
		n      int
		y0, sh int16
		sl, f0 uint16
	}
	calls := []call{{40, 200, -2, 77, 0}, {33, -5, 3, 255, 0}, {20, 1000, 0, 0, 0}, {50, -300, -1, 128, 0}, {17, 7, 1, 1, 0}, {25, 0, 2, 200, 0}}
	var body strings.Builder
	for _, c := range calls {
		fmt.Fprintf(&body, "    walk(%d, %d, %d, %d)\n    show16(sum())\n", c.n, c.y0, c.sh, c.sl)
	}
	src := `global outv: [i16; 64]
fun walk(n: u8, y0: i16, sh: i16, s: u16) -> void {
    let sl: u16 = s & 255
    var yh: i16 = y0
    var yl: u16 = 0
    var k: u8 = 0
    while k < n {
        outv[k] = yh
        yl = yl + sl
        yh = yh + sh + i16(yl >> 8)
        yl = yl & 255
        k = k + 1
    }
}
fun sum() -> i16 {
    var s: i16 = 0
    var k: u8 = 0
    while k < 64 {
        s = s + outv[k] * i16(k + 1)
        outv[k] = 0
        k = k + 1
    }
    return s
}
fun main() -> void {
` + body.String() + "}\n"
	var want []byte
	for _, c := range calls {
		var out [64]int16
		yh, yl := c.y0, uint16(0)
		for k := 0; k < c.n; k++ {
			out[k] = yh
			yl += c.sl & 255
			yh += c.sh + int16(yl>>8)
			yl &= 255
		}
		var s int16
		for k := 0; k < 64; k++ {
			s += out[k] * int16(k+1)
		}
		want = append(want, byte(s), byte(uint16(s)>>8))
	}
	_, shown, asm := runEZ80HarnessSource(t, "narrow_carry", src)
	if bytesHex(shown) != bytesHex(want) {
		t.Fatalf("shown %s, want %s", bytesHex(shown), bytesHex(want))
	}
	if !strings.Contains(asm, ".carry_inc_") {
		t.Errorf("fraction carry not fused into JR NC / INC:\n%s", asm)
	}
}

// An index whose array access is bounded only by an exit inside the loop
// (x2's shape: while c <= c1 { if c > 80 { return } ... col[c] ... }) and a
// descending walk guarded inside the body become pointer walks on the
// eZ80 (affineGuardedIndexRange). Results must match for starts inside,
// at and past the guard, with the byte index running to 255.
func TestEZ80GuardedPointerWalk(t *testing.T) {
	type call struct{ c0, c1, y int }
	calls := []call{{5, 120, 200}, {0, 255, -7}, {80, 80, 3}, {81, 200, 9}, {200, 255, 1}, {10, 20, 50}, {79, 255, -300}}
	var body strings.Builder
	for _, c := range calls {
		fmt.Fprintf(&body, "    up(%d, %d, %d)\n    show16(sum())\n    down(%d, %d)\n    show16(sum())\n", c.c0, c.c1, c.y, c.c1, c.c0)
	}
	src := `global col: [i16; 81]
fun up(c0: u8, c1: u8, y: i16) -> void {
    var c: u8 = c0
    var v: i16 = y
    while c <= c1 {
        if c > 80 { return }
        if v < col[c] {
            col[c] = v
        }
        v = v + 3
        c = c + 1
    }
}
fun down(hi: u8, lo: u8) -> void {
    var c: u8 = hi
    while c > lo {
        if c <= 80 {
            col[c] = col[c] + i16(c)
        }
        c = c - 1
    }
}
fun sum() -> i16 {
    var s: i16 = 0
    var k: u8 = 0
    while k <= 80 {
        s = s + col[k] * i16(k + 1)
        col[k] = 100
        k = k + 1
    }
    return s
}
fun main() -> void {
    var k: u8 = 0
    while k <= 80 {
        col[k] = 100
        k = k + 1
    }
` + body.String() + "}\n"
	var col [81]int16
	for k := range col {
		col[k] = 100
	}
	var want []byte
	sum := func() {
		var s int16
		for k := range col {
			s += col[k] * int16(k+1)
			col[k] = 100
		}
		want = append(want, byte(s), byte(uint16(s)>>8))
	}
	for _, c := range calls {
		v := int16(c.y)
		for k := c.c0; k <= c.c1; k++ {
			if k > 80 {
				break
			}
			if v < col[k] {
				col[k] = v
			}
			v += 3
		}
		sum()
		for k := c.c1; k > c.c0; k-- {
			if k <= 80 {
				col[k] += int16(k)
			}
		}
		sum()
	}
	_, shown, _ := runEZ80HarnessSource(t, "guarded_walk", src)
	if bytesHex(shown) != bytesHex(want) {
		t.Fatalf("shown %s, want %s", bytesHex(shown), bytesHex(want))
	}
}

// `x >= 0 && x < K` on a signed value is one unsigned comparison on the
// eZ80 (FoldSignedRangeTests), and x <u K with a zero low byte in K reads
// the high byte only. Both orders and the x > -1 / x <= K-1 spellings, a
// byte and a word, values at and around both bounds.
func TestEZ80SignedRangeFold(t *testing.T) {
	src := `global gv: [i16; 12] = [0, -1, 79, 80, 81, -32768, 32767, 16383, 16384, 255, 256, -200]
fun w1(x: i16) -> u8 {
    if x >= 0 && x < 80 { return 1 }
    return 0
}
fun w2(x: i16) -> u8 {
    if x < 16384 && x > -1 { return 1 }
    return 0
}
fun w3(x: i16) -> u8 {
    if x <= 255 && x >= 0 { return 1 }
    return 0
}
fun b1(x: i8) -> u8 {
    if x > -1 && x <= 99 { return 1 }
    return 0
}
fun main() -> void {
    var k: u8 = 0
    while k < 12 {
        let v: i16 = gv[k]
        show(w1(v) + w2(v) * 2 + w3(v) * 4 + b1(i8(u8(u16(v) & 255))) * 8)
        k = k + 1
    }
}
`
	vals := []int16{0, -1, 79, 80, 81, -32768, 32767, 16383, 16384, 255, 256, -200}
	var want []byte
	for _, v := range vals {
		b := int8(uint8(uint16(v) & 255))
		r := 0
		if v >= 0 && v < 80 {
			r |= 1
		}
		if v >= 0 && v < 16384 {
			r |= 2
		}
		if v >= 0 && v <= 255 {
			r |= 4
		}
		if b >= 0 && b <= 99 {
			r |= 8
		}
		want = append(want, byte(r))
	}
	_, shown, _ := runEZ80HarnessSource(t, "range_fold", src)
	if bytesHex(shown) != bytesHex(want) {
		t.Fatalf("shown %s, want %s", bytesHex(shown), bytesHex(want))
	}
}

// Found by fuzz_diff --target ez80 (seed 1919): the high-byte form of
// `b >=u 256` (LD A,hi / CP 1) overwrote a byte kept in A across the
// comparison (d, read by the branch it guards): 60369 instead of 60365.
// It now applies only to a branch-only comparison with nothing live in A.
func TestEZ80HighByteCompareKeepsA(t *testing.T) {
	src := `fun h0(p0: u16) -> u16 {
let t0: u16 = 256
return (t0)
}
fun h1(p0: u16, p1: u16, p2: u16) -> u16 {
let b1: u8 = 248
return (((p1 - p0) + p2))
}
fun fuzz_entry(a: u16, b: u16, c: u16) -> u16 {
let d: u8 = ((a as u8) xor (c as u8))
var v0: u16 = a
var v1: u16 = (b xor c)
var lp2: u16 = 0
while lp2 < 1 {
if v1 == lp2 {
v1 = ((lp2 + c) | (b + v0))
}
let t3: u16 = a
lp2 = (lp2 + 1)
}
v1 = (256 % ((v0 & (d as u16)) | 1))
let t4: u16 = h0((v0 + v1))
if b >= t4 {
let t5: u16 = (((d as u16) / (v1 | 1)) + (2 - v1))
var lp6: u16 = 0
while lp6 < 1 {
let t7: u16 = ((v1 + v1) + (v1 - t5))
lp6 = (lp6 + 1)
}
}
return (((d as u16) xor 1) + (v0 xor 38) + (v1 xor 75) + (b xor 112) + (t4 xor 149) + (a xor 186) + (c xor 223))
}
fun g() -> u16 { return fuzz_entry(36860, 51340, 56) }
assert fuzz_entry(36860, 51340, 56) == 60365 via z80
`
	hm, err := nanz.ParseWithOpts(src, "high_byte_keeps_a.nanz", nanz.ParseOpts{PointerBits: 24})
	if err != nil {
		t.Fatal(err)
	}
	opt := DefaultOptions()
	opt.Backend = "ez80"
	opt.AssertMode = "ez80"
	if _, err := CompileHIRSteps(hm, opt); err != nil {
		t.Fatal(err)
	}
}
