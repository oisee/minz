package nextzx

import "testing"

// The mouse ports: X right, Y up, wrapping; buttons active low with bit 3
// set and the wheel in bits 7-4; NextReg $0A swaps the buttons and scales
// movement; the upper address nibble is not decoded.
func TestKempstonMouse(t *testing.T) {
	m := New()
	if b := m.in(0xFADF); b != 0x0F {
		t.Errorf("buttons idle: %02X, want 0F", b)
	}
	m.MouseMove(10, 3) // right 10, down 3
	if x, y := m.in(0xFBDF), m.in(0xFFDF); x != 10 || y != 253 {
		t.Errorf("after (10, 3 down): x %d y %d, want 10, 253", x, y)
	}
	m.MouseMove(-20, -400) // two PS/2 packets up
	if x, y := m.in(0x0BDF), m.in(0x3FDF); x != 246 || y != (253+400)%256 {
		t.Errorf("after (-20, 400 up): x %d y %d", x, y)
	}
	m.MouseButtons(1) // left
	if b := m.in(0xFADF); b != 0x0D {
		t.Errorf("left pressed: %02X, want 0D", b)
	}
	m.MouseButtons(6) // right and middle
	if b := m.in(0xFADF); b != 0x0A {
		t.Errorf("right+middle pressed: %02X, want 0A", b)
	}
	m.SetNextReg(0x0A, 0x08) // reverse buttons, DPI 00 (x2)
	if b := m.in(0xFADF); b != 0x09 {
		t.Errorf("reversed: %02X, want 09", b)
	}
	m.MouseWheel(3)
	if b := m.in(0xFADF); b != 0x39 {
		t.Errorf("wheel 3: %02X, want 39", b)
	}
	x := m.in(0xFBDF)
	m.MouseMove(5, 0)
	if d := m.in(0xFBDF) - x; d != 10 {
		t.Errorf("DPI 00: moved %d, want 10", d)
	}
	m.SetNextReg(0x0A, 0x03) // DPI /4: -5 >> 2 = -2
	x = m.in(0xFBDF)
	m.MouseMove(-5, 0)
	if d := int8(m.in(0xFBDF) - x); d != -2 {
		t.Errorf("DPI 11: moved %d, want -2", d)
	}
	if m.in(0xFEDF) != 0xFF {
		t.Error("port $FEDF decoded as a mouse port")
	}
}
