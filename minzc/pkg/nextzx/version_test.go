package nextzx

import "testing"

// The identification registers read the core's constants through port
// $253B, also after a write, and the port decoding enables read their reset
// value.
func TestVersionRegisters(t *testing.T) {
	m := New()
	read := func(r byte) byte {
		m.out(0x243B, r)
		return m.in(0x253B)
	}
	m.SetNextReg(0x01, 0x11) // read-only: ignored for reads
	for _, c := range []struct{ r, want byte }{
		{0x00, 0x0A}, {0x01, 0x32}, {0x0E, 0x03}, {0x0F, 0x03},
		{0x82, 0xFF}, {0x83, 0xFF}, {0x84, 0xFF}, {0x85, 0x8F},
		{0x86, 0xFF}, {0x89, 0x8F},
	} {
		if v := read(c.r); v != c.want {
			t.Errorf("NextReg $%02X reads %02X, want %02X", c.r, v, c.want)
		}
	}
}
