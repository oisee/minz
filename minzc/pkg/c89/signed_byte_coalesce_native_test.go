package c89_test

import "testing"

// PreallocCoalesce merged an i8 block parameter (`a0 = (i8)a1`) with the u8
// value feeding it, so the register's single type became i8 and a widening
// byte mul of that u8 value was refused ("mul signed operand ... requires
// explicit extension"). mix.c uses (u16)x and (i8)x of one byte side by side
// in add, sub, mul, compare, shifts, divide, remainder and call arguments,
// for x in 128..255 and below.
func TestSignedByteCoalesceVMZ80(t *testing.T) {
	for _, c := range []struct {
		path    string
		asserts int
	}{{"testdata/signed_byte_coalesce/refused.c", 1}, {"testdata/signed_byte_coalesce/mix.c", 189}} {
		// The coalescer runs before every backend's codegen; mir2 OptSize adds
		// nothing the other three configurations do not cover.
		compileAssertFile(t, c.path, "mir2", false, c.asserts)
		compileAssertFile(t, c.path, "z80", false, c.asserts)
		compileAssertFile(t, c.path, "z80", true, c.asserts)
	}
}
