package nextzx

// Video: the ULA screen (bank 5, 256x192 with border), the tilemap, Layer 2
// and sprites, composed line by line into a 320x256 RGBA frame. A window row
// is rendered when the raster reaches it (see raster.go), with the registers,
// palettes and memory as they are at that moment.

// pix is one layer's pixel: a 9-bit colour (bit 15: Layer 2 priority), and
// whether it is opaque.
type pix struct {
	c       uint16
	ok      bool
	ulaOver bool // tilemap only: the ULA is shown over this pixel
}

const prioBit = 0x8000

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

// RGB9 converts a 9-bit Next colour (RRRGGGBBB) to 8-bit RGB the way the
// framebuffer does.
func RGB9(c uint16) (byte, byte, byte) { return rgb9(c & 0x1FF) }

// rgb8to9 widens an RRRGGGBB colour: the third blue bit is B1|B0.
func rgb8to9(v byte) uint16 {
	b0 := uint16(0)
	if v&3 != 0 {
		b0 = 1
	}
	return uint16(v)<<1 | b0
}

func (m *Machine) put(x, y int, c uint16) {
	o := (y*ScreenW + x) * 4
	r, g, b := rgb9(c & 0x1FF)
	m.fb[o], m.fb[o+1], m.fb[o+2], m.fb[o+3] = r, g, b, 255
}

// defaultULA holds the 16 standard Spectrum colours (0-7 normal, 8-15 bright)
// as 9-bit colours; the reset ULA palettes hold them as ink (0-15) and paper
// (16-31) entries. UNVERIFIED: the reset contents of the ULA palette (here:
// entries 0-15 ink and 16-31 paper are the standard colours, normal level
// %101, bright %111; all other entries RRRGGGBB = index).
var defaultULA = func() [16]uint16 {
	var t [16]uint16
	for i := 0; i < 16; i++ {
		lv := uint16(5)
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

// clipBox returns clip window w (0 Layer 2, 1 sprites, 2 ULA, 3 tilemap) as
// x1, x2, y1, y2.
func (m *Machine) clipBox(w int) (int, int, int, int) {
	c := m.clip[w]
	return int(c[0]), int(c[1]), int(c[2]), int(c[3])
}

// ulaPixel is the ULA layer (border included) at window position (x, y).
// The border is not clipped. UNVERIFIED: the ULA clip window ($1A) applies
// to the 256x192 area only, in its own coordinates; NextReg $68 bit 7 = 1
// disables the ULA (transparent everywhere, border included).
func (m *Machine) ulaPixel(x, y int) pix {
	if m.Regs[0x68]&0x80 != 0 {
		return pix{}
	}
	pal := &m.palette[0]
	if m.Regs[0x43]&2 != 0 {
		pal = &m.palette[4]
	}
	sx, sy := x-32, y-32
	var idx byte
	if sx < 0 || sx >= 256 || sy < 0 || sy >= 192 {
		idx = 16 + m.border
	} else {
		x1, x2, y1, y2 := m.clipBox(2)
		if sx < x1 || sx > x2 || sy < y1 || sy > y2 {
			return pix{}
		}
		scr := &m.pages[10] // bank 5: the bitmap and attributes fit in page 10
		addr := (sy&0xC0)<<5 | (sy&7)<<8 | (sy&0x38)<<2 | sx>>3
		bit := scr[addr]>>(7-uint(sx&7))&1 != 0
		at := scr[0x1800+(sy>>3)*32+sx>>3]
		ink, paper := at&7, 16+(at>>3)&7
		if at&0x40 != 0 {
			ink, paper = ink+8, paper+8
		}
		idx = paper
		if bit {
			idx = ink
		}
	}
	c := pal[idx] & 0x1FF
	if byte(c>>1) == m.Regs[0x14] {
		return pix{}
	}
	return pix{c: c, ok: true}
}

// l2Row fills out with Layer 2 for window row y. Clip windows: 256x192 in
// its own coordinates; 320x256 and 640x256 with X in units of 2 window pixels
// (x1*2 .. x2*2+1) and Y over the full window. Scroll: X = $71 bit 0 : $16,
// Y = $17, wrapping at the mode's size; in 640x256 the X scroll is in
// window pixels (2 Layer 2 pixels). UNVERIFIED: clip X doubling for the wide
// modes, scroll units in 640x256, the $70 palette offset added to the high
// nibble in the 8-bit modes, and the Layer 2 priority bit (palette bit 15,
// set by the second $44 byte bit 7) putting a pixel above all layers.
func (m *Machine) l2Row(y int, out []pix) {
	for i := range out {
		out[i] = pix{}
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
	off := m.Regs[0x70] & 15
	scx := int(m.Regs[0x71]&1)<<8 | int(m.Regs[0x16])
	scy := int(m.Regs[0x17])
	x1, x2, y1, y2 := m.clipBox(0)
	show := func(x int, idx byte) {
		c := pal[idx]
		if byte(c>>1) == tr { // global transparency compares RRRGGGBB
			return
		}
		out[x] = pix{c: c, ok: true}
	}
	switch m.Layer2Mode() {
	case 0: // 256x192, row-major, inside the border
		sy := y - 32
		if sy < 0 || sy >= 192 || sy < y1 || sy > y2 {
			return
		}
		row := (sy + scy) % 192
		for sx := x1; sx <= x2 && sx < 256; sx++ {
			show(sx+32, px(row*256+(sx+scx)&255)+off<<4)
		}
	case 1: // 320x256, column-major
		if y < y1 || y > y2 {
			return
		}
		row := (y + scy) & 255
		for x := 2 * x1; x <= 2*x2+1 && x < 320; x++ {
			show(x, px(((x+scx)%320)*256+row)+off<<4)
		}
	case 2: // 640x256 4 bpp, column-major; window pixel x shows the left pixel of each pair
		if y < y1 || y > y2 {
			return
		}
		row := (y + scy) & 255
		for x := 2 * x1; x <= 2*x2+1 && x < 320; x++ {
			show(x, off<<4+px(((x+scx)%320)*256+row)>>4)
		}
	}
}

// renderRow composes window row y (0-255) into the framebuffer.
//
// Layers: S = sprites, L = Layer 2, U = the ULA combined with the tilemap
// (the tilemap is over the ULA unless the tile's "ULA over" attribute is set
// and $6B bit 0 is clear). NextReg $15 bits 4-2 give the order:
// 0 SLU, 1 LSU, 2 SUL, 3 LUS, 4 USL, 5 ULS; 6 and 7 put S on top of a blend
// of L and U (6: L+U per channel, clamped to 7; 7: L+U-5, clamped to 0..7);
// where only one of L/U is opaque it shows unblended. A Layer 2 pixel with
// the priority bit is above everything in orders 0-5. Where every layer is
// transparent the fallback colour ($4A, RRRGGGBB) shows.
// UNVERIFIED: the blend arithmetic of orders 6 and 7 and the handling of
// one transparent layer in them; whether the tilemap takes part in the blend
// as part of U.
func (m *Machine) renderRow(y int) {
	sp := m.rowSpr[:]
	l2 := m.rowL2[:]
	tm := m.rowTile[:]
	m.spriteRow(y, sp)
	m.l2Row(y, l2)
	m.tileRow(y, tm)
	order := (m.Regs[0x15] >> 2) & 7
	fallback := rgb8to9(m.Regs[0x4A])
	tileOverAll := m.Regs[0x6B]&1 != 0
	for x := 0; x < ScreenW; x++ {
		u := m.ulaPixel(x, y)
		if t := tm[x]; t.ok && (!t.ulaOver || tileOverAll || !u.ok) {
			u = t
		}
		s, l := sp[x], l2[x]
		var out pix
		if l.ok && l.c&prioBit != 0 && order < 6 {
			out = l
		} else {
			switch order {
			case 0:
				out = first(s, l, u)
			case 1:
				out = first(l, s, u)
			case 2:
				out = first(s, u, l)
			case 3:
				out = first(l, u, s)
			case 4:
				out = first(u, s, l)
			case 5:
				out = first(u, l, s)
			default:
				switch {
				case s.ok:
					out = s
				case l.ok && u.ok:
					out = pix{c: blend(l.c, u.c, order == 7), ok: true}
				default:
					out = first(l, u)
				}
			}
		}
		if !out.ok {
			out.c = fallback
		}
		m.put(x, y, out.c)
	}
}

func first(p ...pix) pix {
	for _, q := range p {
		if q.ok {
			return q
		}
	}
	return pix{}
}

func blend(a, b uint16, minus5 bool) uint16 {
	var c uint16
	for sh := 0; sh <= 6; sh += 3 {
		v := int(a>>sh&7) + int(b>>sh&7)
		if minus5 {
			v -= 5
		}
		v = max(0, min(7, v))
		c |= uint16(v) << sh
	}
	return c
}

// render draws the whole frame with the current state (the whole-frame API;
// RunFrame renders row by row instead).
func (m *Machine) render() {
	for y := 0; y < ScreenH; y++ {
		m.renderRow(y)
	}
}

// Render draws the whole frame now from the current state, as if every row
// were reached at this moment.
func (m *Machine) Render() { m.render() }
