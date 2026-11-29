package pipeline

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/hir"
)

// Signed i16 orderings consumed by cond_ret (and so by a carry test) use the
// difference's sign corrected by overflow (LD A,H / JP PO / CPL / RLA), and a
// compare with zero tests bit 15. Every 16-bit a against edge values of b is
// checked against the unsigned compare of the sign-flipped operands, on the
// Z80 and on the eZ80 (poisoned upper bytes).
const signedCmpCarrySource = `fun lt(a: i16, b: i16) -> u8 {
    if a < b { return 1 }
    return 0
}
fun le(a: i16, b: i16) -> u8 {
    if a <= b { return 1 }
    return 0
}
fun gt(a: i16, b: i16) -> u8 {
    if a > b { return 1 }
    return 0
}
fun ge(a: i16, b: i16) -> u8 {
    if a >= b { return 1 }
    return 0
}
fun ltz(a: i16) -> u8 {
    if a < 0 { return 1 }
    return 0
}
fun gez(a: i16) -> u8 {
    if a >= 0 { return 1 }
    return 0
}
fun gtz(a: i16) -> u8 {
    if a > 0 { return 1 }
    return 0
}
fun lez(a: i16) -> u8 {
    if a <= 0 { return 1 }
    return 0
}
fun ult(a: u16, b: u16) -> u8 {
    if a < b { return 1 }
    return 0
}
fun ule(a: u16, b: u16) -> u8 {
    if a <= b { return 1 }
    return 0
}
fun bad_for(b: i16, hi: u16) -> u16 {
    var bad: u16 = 0
    let bu: u16 = u16(b) ^ 0x8000
    var k: u16 = hi * 4096
    let end: u16 = k + 4095
    var done: bool = false
    while !done {
        let a: i16 = i16(k)
        let au: u16 = k ^ 0x8000
        if lt(a, b) != ult(au, bu) { bad = bad + 1 }
        if le(a, b) != ule(au, bu) { bad = bad + 1 }
        if gt(a, b) != ult(bu, au) { bad = bad + 1 }
        if ge(a, b) != ule(bu, au) { bad = bad + 1 }
        if k == end { done = true }
        k = k + 1
    }
    return bad
}
fun bad_zero(hi: u16) -> u16 {
    var bad: u16 = 0
    var k: u16 = hi * 4096
    let end: u16 = k + 4095
    var done: bool = false
    while !done {
        let a: i16 = i16(k)
        if ltz(a) != ult(k ^ 0x8000, 0x8000) { bad = bad + 1 }
        if gez(a) != ule(0x8000, k ^ 0x8000) { bad = bad + 1 }
        if gtz(a) != ult(0x8000, k ^ 0x8000) { bad = bad + 1 }
        if lez(a) != ule(k ^ 0x8000, 0x8000) { bad = bad + 1 }
        if k == end { done = true }
        k = k + 1
    }
    return bad
}
`

var signedCmpCarryBs = []string{"-32768", "-32767", "-1", "0", "1", "32766", "32767", "4660", "-4660"}

// signedCmpCarryAsserts covers every a in 16 chunks of 4096 (the Z80 assert
// runner stops at 10M T-states per assert).
func signedCmpCarryAsserts(via string) (string, int) {
	var b strings.Builder
	b.WriteString(signedCmpCarrySource)
	n := 0
	for _, v := range signedCmpCarryBs {
		for hi := 0; hi < 16; hi++ {
			fmt.Fprintf(&b, "assert bad_for(%s, %d) == 0%s\n", v, hi, via)
			n++
		}
	}
	for hi := 0; hi < 16; hi++ {
		fmt.Fprintf(&b, "assert bad_zero(%d) == 0%s\n", hi, via)
	}
	return b.String(), n + 16
}

func TestSignedCmpCarryExhaustiveZ80(t *testing.T) {
	src, n := signedCmpCarryAsserts(" via z80")
	want := hir.AssertStats{Executed: n, Passed: n}
	if stats := runNanzAsserts(t, src, "signed_cmp_carry.nanz"); stats != want {
		t.Fatalf("assert stats = %+v", stats)
	}
}

func TestEZ80SignedCmpCarryExhaustive(t *testing.T) {
	src, _ := signedCmpCarryAsserts("")
	runEZ80Native(t, "signed_cmp_carry.nanz", src)
}
