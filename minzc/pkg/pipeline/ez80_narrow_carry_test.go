package pipeline

import (
	"fmt"
	"strings"
	"testing"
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
