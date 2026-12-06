package nextzx

// The Kempston mouse: a PS/2 mouse presented on ports $FADF, $FBDF, $FFDF.
//
// Sources: ports.txt ("Kempston mouse"), zxnext.vhd (port_fadf / port_fbdf
// / port_ffdf: A11-8 = $A / $B / $F with low byte $DF, A15-12 ignored; the
// read data under "-- mouse"), and ps2_mouse.v (xcount/ycount/zcount,
// control_i = NextReg $0A bit 3 button reverse and bits 1-0 DPI), commit
// b047011d.
//
//	$FBDF  X position 0-255, + right, wrapping
//	$FFDF  Y position 0-255, + up, wrapping (PS/2 Y is positive upwards)
//	$FADF  bits 7-4 wheel position (zcount 3-0), bit 3 = 1, bit 2 middle,
//	       bit 1 left, bit 0 right, buttons 0 = pressed (zxnext.vhd
//	       port_fadf_dat: '1' & not M & not L & not R; ports.txt says
//	       "1 for press", the VHDL wins)
//
// DPI ($0A bits 1-0, reset 01) scales each PS/2 movement packet: 00 x2, 01
// x1, 10 /2, 11 /4 (ps2_mouse.v xydelta, arithmetic shifts). $0A bit 3
// swaps left and right (mbutton).
// UNVERIFIED: the sign of the PS/2 Z (wheel) movement for "scroll up" on a
// real mouse; MouseWheel adds its argument to zcount as the packet would.

type mouseState struct {
	x, y, z byte
	buttons byte // bit 0 left, 1 right, 2 middle (1 = pressed), as the host gives them
}

// MouseMove moves the mouse by dx counts right and dy counts down, as a
// PS/2 mouse reports movement (packets of at most 255 counts, each scaled
// by the DPI setting).
func (m *Machine) MouseMove(dx, dy int) {
	m.mouse.x += m.mouseAxis(dx)
	m.mouse.y += m.mouseAxis(-dy)
}

// mouseAxis is the counter change for a movement of d counts.
func (m *Machine) mouseAxis(d int) byte {
	var sum byte
	for d != 0 {
		p := max(-256, min(255, d)) // a 9-bit PS/2 delta
		d -= p
		switch m.Regs[0x0A] & 3 {
		case 0:
			p <<= 1
		case 2:
			p >>= 1
		case 3:
			p >>= 2
		}
		sum += byte(p)
	}
	return sum
}

// MouseButtons sets the pressed buttons: bit 0 left, bit 1 right, bit 2
// middle.
func (m *Machine) MouseButtons(mask byte) { m.mouse.buttons = mask & 7 }

// MouseWheel turns the wheel by n steps (the PS/2 Z movement).
func (m *Machine) MouseWheel(n int) { m.mouse.z += byte(n) }

// mouseRead is the read value of port $xADF/$xBDF/$xFDF (A11-8 = sel).
func (m *Machine) mouseRead(sel byte) byte {
	switch sel {
	case 0xB:
		return m.mouse.x
	case 0xF:
		return m.mouse.y
	}
	l, r, mid := m.mouse.buttons&1, m.mouse.buttons>>1&1, m.mouse.buttons>>2&1
	if m.Regs[0x0A]&8 != 0 {
		l, r = r, l
	}
	return m.mouse.z<<4 | 8 | (^(mid<<2 | l<<1 | r))&7
}

// ReadPort reads I/O port a as the CPU's IN would, side effects included.
func (m *Machine) ReadPort(a uint16) byte { return m.in(a) }

// isMousePort reports whether a is one of the three mouse ports.
func isMousePort(a uint16) bool {
	if a&0xFF != 0xDF {
		return false
	}
	switch a >> 8 & 0xF {
	case 0xA, 0xB, 0xF:
		return true
	}
	return false
}
