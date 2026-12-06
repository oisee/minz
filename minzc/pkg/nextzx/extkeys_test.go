package nextzx

import "testing"

// An extra key reads in $B0/$B1 and enters its combination into the
// matrix (UP = CAPS SHIFT + 7, ; = SYMBOL SHIFT + O) until NextReg $68
// bit 4 cancels the matrix entries.
func TestExtendedKeys(t *testing.T) {
	m := New()
	nr := func(r byte) byte { m.out(0x243B, r); return m.in(0x253B) }
	m.SetExtendedKeys(ExtUp | ExtSemicolon | ExtBreak)
	if b0, b1 := nr(0xB0), nr(0xB1); b0 != 0x88 || b1 != 0x20 {
		t.Errorf("$B0 %02X $B1 %02X, want 88 20", b0, b1)
	}
	for _, c := range []struct {
		port uint16
		want byte
	}{
		{0xFEFE, 0xFE}, // CAPS SHIFT (UP, BREAK)
		{0xEFFE, 0xF7}, // 7 (UP)
		{0xDFFE, 0xFD}, // O (;)
		{0x7FFE, 0xFC}, // SYMBOL SHIFT (;) and SPACE (BREAK)
		{0xFBFE, 0xFF},
		{0x00FE, 0xE0 | 0x1F&^0x01&^0x08&^0x02&^0x03},
	} {
		if v := m.in(c.port); v != c.want {
			t.Errorf("port %04X reads %02X, want %02X", c.port, v, c.want)
		}
	}
	m.SetNextReg(0x68, 0x10)
	if v := m.in(0x00FE); v != 0xFF || nr(0xB0) != 0x88 {
		t.Errorf("$68 bit 4: port $FE reads %02X, $B0 %02X", v, nr(0xB0))
	}
	m.SetNextReg(0x68, 0)
	m.SetExtendedKeys(0)
	if v := m.in(0x00FE); v != 0xFF || nr(0xB1) != 0 {
		t.Errorf("released: port $FE reads %02X", v)
	}
}
