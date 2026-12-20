package nextzx

import "testing"

// Timex screen modes (zxula.vhd): port $FF bits 2-0, also written through
// NextReg $69 bits 5-0. Synthetic screens only.

// timexCell is the bitmap offset of pixel row y, column cx (0-31).
func timexCell(y, cx int) int { return (y&0xC0)<<5 | (y&7)<<8 | (y&0x38)<<2 | cx }

func ulaColour(c byte, bright bool) [3]byte {
	if bright {
		c += 8
	}
	return rgbOf(defaultULA[c])
}

// Mode %001: bitmap and attributes come from bank 5 offset $2000.
func TestTimexSecondDisplayFile(t *testing.T) {
	m := New()
	idle(m)
	bank5(m, timexCell(0, 0), 0x00)        // standard screen: all paper
	bank5(m, 0x1800, 2<<3)                 // paper red
	bank5(m, 0x2000+timexCell(0, 0), 0xF0) // second screen: left half ink
	bank5(m, 0x2000+0x1800, 4|1<<3)        // ink green, paper blue
	m.out(0x00FF, 0x01)
	m.Render()
	if got, want := screenAt(m, 0, 0), ulaColour(4, false); got != want {
		t.Errorf("ink pixel %v, want green %v", got, want)
	}
	if got, want := screenAt(m, 4, 0), ulaColour(1, false); got != want {
		t.Errorf("paper pixel %v, want blue %v", got, want)
	}
	m.out(0x00FF, 0x00)
	m.Render()
	if got, want := screenAt(m, 0, 0), ulaColour(2, false); got != want {
		t.Errorf("mode 0: %v, want the standard screen's red paper %v", got, want)
	}
}

// Mode %010 (hi-colour): the bitmap at $0000, one attribute per 8x1 cell at
// the pixel byte's offset + $2000; the standard attribute area is unused.
// Selected through port $FF and through NextReg $69 alike.
func TestTimexHiColour(t *testing.T) {
	for _, viaNR := range []bool{false, true} {
		m := New()
		idle(m)
		bank5(m, 0x1800+32, 7<<3)                     // standard attribute of row 8: white paper (unused)
		bank5(m, timexCell(9, 0), 0xF0)               // row 9
		bank5(m, 0x2000+timexCell(9, 0), 2|1<<3|0x40) // bright: ink red, paper blue
		bank5(m, timexCell(10, 0), 0x0F)              // row 10
		bank5(m, 0x2000+timexCell(10, 0), 4|6<<3)     // ink green, paper yellow
		if viaNR {
			m.SetNextReg(0x69, 0x02)
		} else {
			m.out(0x00FF, 0x02)
		}
		m.Render()
		for x := 0; x < 8; x++ {
			w9, w10 := ulaColour(1, true), ulaColour(4, false)
			if x < 4 {
				w9, w10 = ulaColour(2, true), ulaColour(6, false)
			}
			if got := screenAt(m, x, 9); got != w9 {
				t.Errorf("via NextReg %v: (%d,9) %v, want %v", viaNR, x, got, w9)
			}
			if got := screenAt(m, x, 10); got != w10 {
				t.Errorf("via NextReg %v: (%d,10) %v, want %v", viaNR, x, got, w10)
			}
		}
		m.out(0x243B, 0x69)
		if got := m.in(0x253B) & 0x3F; got != 0x02 {
			t.Errorf("via NextReg %v: $69 reads %02X, want mode 2", viaNR, got)
		}
	}
}

// Hi-colour with ULANext (format $0F): ink = attribute AND format, paper =
// 128 + the bits above the format, border = 128 + border colour.
func TestTimexHiColourULANext(t *testing.T) {
	m := New()
	idle(m)
	m.SetNextReg(0x43, 0x01) // first ULA palette, ULANext on
	m.SetNextReg(0x42, 0x0F)
	set := func(i byte, c uint16) {
		m.SetNextReg(0x40, i)
		m.SetNextReg(0x44, byte(c>>1))
		m.SetNextReg(0x44, byte(c&1))
	}
	set(5, 0x1C0)   // ink 5: red
	set(6, 0x038)   // ink 6: green
	set(128, 0x007) // paper 0: blue
	set(129, 0x000) // paper 1 = border 1: black
	m.out(0x00FE, 1)
	m.out(0x00FF, 0x02)
	bank5(m, timexCell(9, 0), 0xF0)
	bank5(m, 0x2000+timexCell(9, 0), 5)
	bank5(m, timexCell(10, 0), 0x0F)
	bank5(m, 0x2000+timexCell(10, 0), 6)
	m.Render()
	red, green, blue := rgbOf(0x1C0), rgbOf(0x038), rgbOf(0x007)
	for x := 0; x < 8; x++ {
		w9, w10 := blue, blue
		if x < 4 {
			w9 = red
		} else {
			w10 = green
		}
		if got := screenAt(m, x, 9); got != w9 {
			t.Errorf("(%d,9) %v, want %v", x, got, w9)
		}
		if got := screenAt(m, x, 10); got != w10 {
			t.Errorf("(%d,10) %v, want %v", x, got, w10)
		}
	}
	if got := fbAt(m, 5, 5); got != rgbOf(0) {
		t.Errorf("border %v, want black (entry 129)", got)
	}
}

// Mode %110 (hi-res): each 8-pixel column shows 16 half-pixels, the byte at
// $0000 + offset then the byte at $2000 + offset, in ink = port $FF bits 5-3
// and paper = its complement, both bright; the border is that paper. The
// 320 framebuffer keeps the left half-pixel, the wide output has both.
func TestTimexHiRes(t *testing.T) {
	m := New()
	idle(m)
	m.out(0x00FE, 2)                       // red border: replaced in hi-res
	bank5(m, timexCell(0, 0), 0xAA)        // half-pixels 0-7: 1,0,1,0,...
	bank5(m, 0x2000+timexCell(0, 0), 0xF0) // half-pixels 8-15: 1,1,1,1,0,0,0,0
	bank5(m, 0x1800, 0x38)                 // standard attribute: unused in hi-res
	m.out(0x00FF, 0x06|1<<3)               // hi-res, ink blue: paper yellow
	m.SetWideOutput(true)
	m.Render()
	ink, paper := ulaColour(1, true), ulaColour(6, true)
	if !m.WideActive() {
		t.Error("WideActive false in hi-res")
	}
	w := m.WideFramebuffer()
	for h := 0; h < 16; h++ {
		want := paper
		if h < 8 && h&1 == 0 || h >= 8 && h < 12 {
			want = ink
		}
		if got := wideAt(w, 64+h, 32); got != want {
			t.Errorf("half-pixel %d: %v, want %v", h, got, want)
		}
	}
	checkLeftIsFB(t, m)
	if got := fbAt(m, 0, 0); got != paper {
		t.Errorf("border %v, want the bright paper %v", got, paper)
	}
	// X scroll by one pixel moves the picture by two half-pixels.
	m.SetNextReg(0x26, 1)
	m.Render()
	w = m.WideFramebuffer()
	if got := wideAt(w, 64, 32); got != ink {
		t.Errorf("scrolled half-pixel 0 (source 2): %v, want ink", got)
	}
	if got := wideAt(w, 64+7, 32); got != ink {
		t.Errorf("scrolled half-pixel 7 (source 9): %v, want ink", got)
	}
	if got := wideAt(w, 64+10, 32); got != paper {
		t.Errorf("scrolled half-pixel 10 (source 12): %v, want paper", got)
	}
	// Back to mode 0: rows are doubled again.
	m.SetNextReg(0x26, 0)
	m.out(0x00FF, 0)
	m.Render()
	if m.WideActive() {
		t.Error("WideActive true after leaving hi-res")
	}
	checkDoubled(t, m)
}

// zxula.vhd limits the Timex modes to bank 5: with the shadow screen shown
// the ULA uses the standard layout from bank 7.
func TestTimexOffOnShadowScreen(t *testing.T) {
	m := New()
	idle(m)
	m.pages[14][0x1800] = 4 << 3 // bank 7: green paper
	bank5(m, 0x2000, 2<<3)       // what hi-colour would read: red paper
	m.SetNextReg(0x69, 0x42)     // shadow screen and mode %010
	m.Render()
	if got, want := screenAt(m, 0, 0), ulaColour(4, false); got != want {
		t.Errorf("%v, want bank 7's green paper %v", got, want)
	}
}

// The .nex loader (nexload.asm lines 479-511) puts HiRes and HiColour
// screens at $4000 and $6000 of bank 5 and selects the mode through port $FF:
// 2 for HiColour, 6 + header byte 138 bits 5-3 for HiRes.
func TestLoadNEXTimexScreens(t *testing.T) {
	for _, c := range []struct {
		flag, colour, ff byte
	}{{0x10, 0x00, 0x02}, {0x08, 0x2B, 0x2E}} {
		h := minimalNEX()
		h[10] = c.flag
		h[138] = c.colour
		scr := make([]byte, 12288)
		scr[0], scr[6143], scr[6144], scr[12287] = 0x11, 0x22, 0x33, 0x44
		m := New()
		if err := m.LoadNEX(append(append(h, scr...), make([]byte, 0x4000)...)); err != nil {
			t.Fatalf("flag %02X: %v", c.flag, err)
		}
		if m.portFF != c.ff || m.Layer2Enabled() || m.Regs[0x15] != 1 || m.border != 3 {
			t.Errorf("flag %02X: port $FF %02X want %02X, layer 2 %v, $15 %02X, border %d", c.flag, m.portFF, c.ff, m.Layer2Enabled(), m.Regs[0x15], m.border)
		}
		if bank5Byte(m, 0) != 0x11 || bank5Byte(m, 0x17FF) != 0x22 || bank5Byte(m, 0x2000) != 0x33 || bank5Byte(m, 0x37FF) != 0x44 {
			t.Errorf("flag %02X: screen not at $4000/$6000", c.flag)
		}
	}
}
