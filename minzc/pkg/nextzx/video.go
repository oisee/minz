package nextzx

// Video: the ULA screen (bank 5, 256x192 with border) and Layer 2 on top of it,
// composed into a 320x256 RGBA frame at the end of each frame.

// Layer2Enabled reports whether Layer 2 is shown (port $123B bit 1 / NextReg $69 bit 7).
func (m *Machine) Layer2Enabled() bool { return m.l2Port&2 != 0 }

// Layer2Mode is NextReg $70 bits 5-4: 0 = 256x192x8, 1 = 320x256x8, 2 = 640x256x4.
func (m *Machine) Layer2Mode() int { return int(m.Regs[0x70]>>4) & 3 }

// Framebuffer returns the last rendered frame, RGBA, ScreenW x ScreenH.
func (m *Machine) Framebuffer() []byte { return m.fb }

func rgb9(c uint16) (byte, byte, byte) {
	e := func(v uint16) byte { return byte((v*255 + 3) / 7) }
	return e(c >> 6 & 7), e(c >> 3 & 7), e(c & 7)
}

func (m *Machine) put(x, y int, c uint16) {
	o := (y*ScreenW + x) * 4
	r, g, b := rgb9(c)
	m.fb[o], m.fb[o+1], m.fb[o+2], m.fb[o+3] = r, g, b, 255
}

func (m *Machine) ulaInk(i byte) uint16 {
	// standard ULA colours: 0-7 normal, 8-15 bright (Next reset ULA palette
	// entries 0-15 hold these as RRRGGGBB, see defaultULA)
	return defaultULA[i&15]
}

var defaultULA = func() [16]uint16 {
	var t [16]uint16
	for i := 0; i < 16; i++ {
		lv := uint16(5) // non-bright level %101
		if i >= 8 {
			lv = 7
		}
		var r, g, b uint16
		if i&2 != 0 {
			r = lv
		}
		if i&4 != 0 {
			g = lv
		}
		if i&1 != 0 {
			b = lv
		}
		t[i] = r<<6 | g<<3 | b
	}
	return t
}()

func (m *Machine) render() {
	// ULA layer with border
	bc := m.ulaInk(m.border)
	scr := &m.pages[10] // bank 5 (pages 10-11); the bitmap and attributes fit in page 10
	for y := 0; y < ScreenH; y++ {
		for x := 0; x < ScreenW; x++ {
			sx, sy := x-32, y-32
			if sx < 0 || sx >= 256 || sy < 0 || sy >= 192 {
				m.put(x, y, bc)
				continue
			}
			addr := (sy&0xC0)<<5 | (sy&7)<<8 | (sy&0x38)<<2 | sx>>3
			bit := scr[addr]>>(7-uint(sx&7))&1 != 0
			at := scr[0x1800+(sy>>3)*32+sx>>3]
			ink, paper := at&7, (at>>3)&7
			if at&0x40 != 0 {
				ink, paper = ink+8, paper+8
			}
			if bit {
				m.put(x, y, m.ulaInk(ink))
			} else {
				m.put(x, y, m.ulaInk(paper))
			}
		}
	}
	if !m.Layer2Enabled() {
		return
	}
	pal := &m.palette[1]
	if m.Regs[0x43]&4 != 0 {
		pal = &m.palette[5]
	}
	tr := m.Regs[0x14]
	base := int(m.Regs[0x12]) * 2 // 16 KB bank -> first 8 KB page
	px := func(off int) byte {
		p := base + off/PageSize
		if p >= NumPages {
			return 0
		}
		return m.pages[p][off%PageSize]
	}
	show := func(x, y int, idx byte) {
		c := pal[idx]
		if byte(c>>1) == tr { // global transparency compares RRRGGGBB
			return
		}
		m.put(x, y, c)
	}
	switch m.Layer2Mode() {
	case 0: // 256x192, row-major, shown inside the border
		for y := 0; y < 192; y++ {
			for x := 0; x < 256; x++ {
				show(x+32, y+32, px(y*256+x))
			}
		}
	case 1: // 320x256, column-major
		for x := 0; x < 320; x++ {
			for y := 0; y < 256; y++ {
				show(x, y, px(x*256+y))
			}
		}
	case 2: // 640x256 4 bpp, column-major; the 320-wide frame shows the left pixel of each pair
		off := int(m.Regs[0x70]&15) << 4
		for x := 0; x < 320; x++ {
			for y := 0; y < 256; y++ {
				show(x, y, byte(off)+px(x*256+y)>>4)
			}
		}
	}
}
