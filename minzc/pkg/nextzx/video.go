package nextzx

// Video: the ULA screen (bank 5, 256x192 with border), the tilemap, Layer 2
// and sprites, composed line by line into a 320x256 RGBA frame. A window row
// is rendered when the raster reaches it (see raster.go), with the registers,
// palettes and memory as they are at that moment.

import "math/bits"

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
// as 9-bit colours; New puts them in ink (0-15) and paper (16-31) entries,
// the ULA palette layout of nextreg.txt $40. UNVERIFIED: the palette RAM
// contents after a reset are not documented (the firmware programs them);
// here normal level %101, bright %111, all other entries RRRGGGBB = index.
// LoadNEX programs the palette the official .nexload does (nex.go).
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

// ulaPix is the ULA layer at one window position: its colour, whether it is
// transparent for blending (global transparency or clip; the "disable ULA"
// bit does not apply there) and for display (also disabled), and whether it
// is border.
type ulaPix struct {
	c         uint16
	mixOK, ok bool
	border    bool
}

// ulaPixel is the ULA layer (border included) at window position (x, y).
// The clip window ($1A) applies to the 256x192 area only, in its own
// coordinates, never to the border (zxula.vhd o_ula_clipped); NextReg $68
// bit 7 disables the ULA output (zxnext.vhd: ula_transparent includes
// ula_en, ula_mix_transparent does not). The border takes the paper entry
// 16 + border colour (nextreg.txt $40); in ULANext mode 128 + border colour
// (see ulaNextIndex).
//
// The Timex screen modes (timexMode, after zxula.vhd) change where the
// pixel and attribute bytes come from and, in hi-res, the pixel width and
// colours; half selects the left (0) or right (1) 14 MHz half-pixel, which
// differ only in hi-res (the 320 framebuffer shows the left one, the wide
// output both: wide.go).
func (m *Machine) ulaPixel(x, y int) ulaPix { return m.ulaPixelHalf(x, y, 0) }

func (m *Machine) ulaPixelHalf(x, y, half int) ulaPix {
	pal := &m.palette[0]
	if m.Regs[0x43]&2 != 0 {
		pal = &m.palette[4]
	}
	sx, sy := x-32, y-32
	var idx byte
	var u ulaPix
	next := m.Regs[0x43]&1 != 0 // ULANext (nextreg.txt $43 bit 0)
	bgnd := false               // the colour is the fallback colour $4A (zxula.vhd ula_select_bgnd)
	tm := m.timexMode()
	if sx < 0 || sx >= 256 || sy < 0 || sy >= 192 {
		border := m.border
		if tm&4 != 0 {
			// Hi-res: the border is the paper of the port $FF colour
			// attribute (zxula.vhd border_clr_tmx), bright.
			at := timexHiResAttr(m.portFF)
			border = at >> 3 & 7
			if !next {
				border += 8
			}
		}
		idx = 16 + border
		if next {
			// zxula.vhd "ULAnext", border branch: paper base 128 + the border
			// colour (attr bits 5-3, which hold it in the border); format
			// $FF takes the fallback colour instead.
			idx = 128 + border&7
			bgnd = m.Regs[0x42] == 0xFF
		}
		u.border = true
	} else {
		x1, x2, y1, y2 := m.clipBox(2)
		if sx < x1 || sx > x2 || sy < y1 || sy > y2 {
			return u
		}
		if m.Regs[0x15]&0x80 != 0 {
			// LoRes replaces the ULA pixel inside the ULA clip window
			// (zxnext.vhd: lores clip_*_i <= ula_clip_*_0; ulalores_pixel_1
			// <= lores_pixel_1 when lores_pixel_en_1, and the fallback
			// colour never replaces it), through the same palette.
			return m.ulaColour(u, pal, m.loresIndex(sx, sy), false)
		}
		scr := &m.pages[10] // bank 5: the bitmap and attributes fit in page 10
		if m.p7ffd&8 != 0 {
			// The shadow screen, bank 7 (its first 8 KB, page 14): port $7FFD
			// bit 3 or its alias NextReg $69 bit 6 (zxnext.vhd: port_7ffd_reg(3)
			// drives i_ula_shadow_en; the ULA then reads vram_bank7_do, the copy
			// of bank 7's first 8 KB that every CPU write to that bank updates).
			scr = &m.pages[14]
		}
		// Hardware scroll (NextReg $26 X, $27 Y; zxula.vhd): the clip above
		// compares the screen position, the fetch uses the scrolled one. X
		// wraps at 256 (the column adds mod 32, the pixel shift follows), Y
		// wraps at 192 (py_s mod 192 for every 8-bit offset). The attribute
		// moves with its byte. Not modelled: the half-pixel step ($68 bit 2)
		// and offset changes inside a row (the row is drawn with the values
		// current when it is rendered).
		sx = (sx + int(m.Regs[0x26])) & 0xFF
		sy = (sy + int(m.Regs[0x27])) % 192
		addr := (sy&0xC0)<<5 | (sy&7)<<8 | (sy&0x38)<<2 | sx>>3
		var bit bool
		var at byte
		if tm == 0 {
			bit = scr[addr]>>(7-uint(sx&7))&1 != 0
			at = scr[0x1800+(sy>>3)*32+sx>>3]
		} else {
			bit, at = m.timexFetch(tm, addr, sx, sy, half)
		}
		if next {
			idx, bgnd = ulaNextIndex(at, m.Regs[0x42], bit)
		} else {
			ink, paper := at&7, 16+(at>>3)&7
			if at&0x40 != 0 {
				ink, paper = ink+8, paper+8
			}
			idx = paper
			if bit {
				idx = ink
			}
		}
	}
	return m.ulaColour(u, pal, idx, bgnd)
}

// timexMode is the Timex screen mode, port $FF bits 2-0 (also written
// through NextReg $69 bits 5-0), as the ULA sees it: zxula.vhd forces it to
// 0 while the shadow screen is shown ("limit timex modes to bank 5 as bank
// 7 only has 8k bram"). Bit 0 moves the display file to bank 5 offset
// $2000, bit 1 is hi-colour, bit 2 hi-res (ports.txt: %000 standard, %001
// second screen, %010 hi-colour, %110 hi-res).
func (m *Machine) timexMode() byte {
	if m.p7ffd&8 != 0 {
		return 0
	}
	return m.portFF & 7
}

// timexHiResAttr is the attribute every hi-res pixel and the border use:
// bright, ink = port $FF bits 5-3, paper = its complement (zxula.vhd
// border_clr_tmx = "01" & not ff(5:3) & ff(5:3)).
func timexHiResAttr(ff byte) byte {
	c := ff >> 3 & 7
	return 0x40 | (^c&7)<<3 | c
}

// timexFetch is the pixel bit and attribute of scrolled screen position
// (sx, sy) in Timex mode tm (not 0), addr being the standard bitmap offset
// of the position. zxula.vhd fetches two bytes per 8-pixel column, from
// bank 5 (pages 10-11): the pixel byte at mode(0)*$2000 + addr and the
// attribute byte at $2000 + addr when mode(1) is set (hi-colour: one
// attribute per 8x1 cell) or else at mode(0)*$2000 + $1800 + the cell.
// With mode(2) (hi-res) the two bytes are 16 pixels of 14 MHz each, pixel
// byte first, shown with timexHiResAttr; the half-pixel half picks one of
// the two in each 7 MHz pixel.
func (m *Machine) timexFetch(tm byte, addr, sx, sy, half int) (bool, byte) {
	base := int(tm&1) << 13
	pb := bank5Byte(m, base+addr)
	var ab byte
	if tm&2 != 0 {
		ab = bank5Byte(m, 0x2000+addr)
	} else {
		ab = bank5Byte(m, base+0x1800+(sy>>3)*32+sx>>3)
	}
	if tm&4 == 0 {
		return pb>>(7-uint(sx&7))&1 != 0, ab
	}
	h := (sx&7)*2 + half
	b := pb
	if h >= 8 {
		b = ab
	}
	return b>>(7-uint(h&7))&1 != 0, timexHiResAttr(m.portFF)
}

// bank5Byte is the byte at offset off (0-$3FFF) of bank 5.
func bank5Byte(m *Machine, off int) byte { return m.pages[10+off>>13][off&(PageSize-1)] }

// ulaColour completes u with palette entry idx (or the fallback colour when
// bgnd) and the global transparency and "disable ULA" tests.
func (m *Machine) ulaColour(u ulaPix, pal *[256]uint16, idx byte, bgnd bool) ulaPix {
	if bgnd {
		u.c = rgb8to9(m.Regs[0x4A]) // zxnext.vhd: ula_rgb_1 <= fallback_rgb_1 when ula_select_bgnd_1
	} else {
		u.c = pal[idx] & 0x1FF
	}
	u.mixOK = byte(u.c>>1) != m.Regs[0x14]
	u.ok = u.mixOK && m.Regs[0x68]&0x80 == 0
	return u
}

// loresIndex is the LoRes palette index at screen position (sx, sy) of the
// 256x192 area, after lores.vhd (official core): each LoRes pixel covers
// 2x2 screen pixels, so the window shows it doubled. The scroll is in screen
// pixels: x = sx + $32 wraps at 256; y = sy + $33 (9 bits) and, from 192 on,
// bits 7-6 step one further (192 -> 0, 256 -> 64, 384 -> 192: y_pre /
// y in lores.vhd). The data comes from bank 5 (vram_bank5, whatever
// the shadow screen bit says).
//
// Standard mode ($6A bit 5 = 0, 128x96 8-bit): byte (y/2)*128 + x/2, plus
// $800 from y = 96 on, so the top half reads $4000-$57FF and the bottom
// half $6000-$77FF; the palette offset $6A bits 3-0 adds to the high
// nibble. Radastan ($6A bit 5 = 1, 128x96 4-bit): byte dfile*$2000 +
// (y/2)*64 + x/4, high nibble for the left pixel, and the offset is the
// high nibble of the index. dfile is Timex port $FF bit 0 XOR $6A bit 4
// (zxnext.vhd lores_dfile_0). With ULA+ (not modelled) the radastan high
// nibble would be "11" & offset bits 1-0.
func (m *Machine) loresIndex(sx, sy int) byte {
	ctl := m.Regs[0x6A]
	x := (sx + int(m.Regs[0x32])) & 0xFF
	yp := sy + int(m.Regs[0x33])
	y := yp & 0xFF
	if yp >= 192 {
		y = (y + 0x40) & 0xFF
	}
	var a int
	if ctl&0x20 == 0 {
		a = (y>>1)<<7 | x>>1
		if y >= 96 {
			a = (a + 0x800) & 0x3FFF
		}
	} else {
		a = int((m.portFF^ctl>>4)&1)<<13 | (y>>1)<<6 | x>>2
	}
	d := m.pages[10+a>>13][a&(PageSize-1)]
	if ctl&0x20 == 0 {
		return (d>>4+ctl)<<4 | d&15
	}
	if x&2 == 0 {
		d >>= 4
	}
	return ctl<<4 | d&15
}

// ulaNextIndex is the ULA palette index of a screen pixel in ULANext mode
// (NextReg $43 bit 0) for attribute at, format $42 and the pixel bit, after
// zxula.vhd ("Standard ULA, ULAnext, ULA+" process) and nextreg.txt $42: ink
// is at AND format at base 0; paper is the attribute bits above the format
// at base 128, for the formats 1, 3, 7, 15, 31, 63 and 127 only; for $FF and
// any other format the paper is the fallback colour $4A (bgnd). There is no
// bright and no flash (pixel_en ignores attr bit 7 with i_ulanext_en).
func ulaNextIndex(at, format byte, ink bool) (idx byte, bgnd bool) {
	if ink {
		return at & format, false
	}
	switch format {
	case 0x01, 0x03, 0x07, 0x0F, 0x1F, 0x3F, 0x7F:
		return 0x80 | at>>bits.OnesCount8(format), false
	}
	return 0, true
}

// l2Row fills out with Layer 2 for window row y (official core layer2.vhd).
// Clip windows: 256x192 in its own coordinates; 320x256 and 640x256 with X
// in units of 2 window pixels (x1*2 .. x2*2+1) and Y over the full window;
// the clip compares the screen position, before scrolling. Scroll: X = $71
// bit 0 : $16, Y = $17, wrapping at the mode's size (192 rows in 256x192);
// in 640x256 the X scroll is in window pixels (2 Layer 2 pixels). The $70
// palette offset is added to the high nibble of the 8-bit pixel (in 4 bpp
// the pixel is the nibble, so offset*16 + nibble), the high nibble is the
// left pixel in 640x256, and a palette entry with the priority bit (second
// $44 byte bit 7) puts the pixel above every layer (nextreg.txt $44).
//
// In 640x256 out[x] is the left half-pixel of window pixel x (the high
// nibble) and, when right is not nil, right[x] the right one (the low
// nibble): layer2.vhd takes the high nibble while sc(1) = 0 and the low one
// after, adds the palette offset to the high nibble of the 8-bit index in
// both, and its clip enable is per 7 MHz pixel. The result reports whether
// the row is a 640x256 row (Layer 2 on, in that mode, the row inside the
// clip window's Y range); right is only written then.
func (m *Machine) l2Row(y int, out, right []pix) bool {
	for i := range out {
		out[i] = pix{}
	}
	if !m.Layer2Enabled() {
		return false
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
	show := func(out []pix, x int, idx byte) {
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
			return false
		}
		row := (sy + scy) % 192
		for sx := x1; sx <= x2 && sx < 256; sx++ {
			show(out, sx+32, px(row*256+(sx+scx)&255)+off<<4)
		}
	case 1: // 320x256, column-major
		if y < y1 || y > y2 {
			return false
		}
		row := (y + scy) & 255
		for x := 2 * x1; x <= 2*x2+1 && x < 320; x++ {
			show(out, x, px(((x+scx)%320)*256+row)+off<<4)
		}
	case 2: // 640x256 4 bpp, column-major; out gets the left pixel of each pair, right the right one
		if y < y1 || y > y2 {
			return false
		}
		if right != nil {
			for i := range right {
				right[i] = pix{}
			}
		}
		row := (y + scy) & 255
		for x := 2 * x1; x <= 2*x2+1 && x < 320; x++ {
			b := px(((x+scx)%320)*256 + row)
			show(out, x, off<<4+b>>4)
			if right != nil {
				show(right, x, off<<4+b&15)
			}
		}
		return true
	}
	return false
}

// renderRow composes window row y (0-255) into the framebuffer, following
// the official core's mixer (zxnext.vhd, "VIDEO PIPELINE STAGE 2"):
//
// U is the ULA combined with the tilemap: the tilemap is over the ULA unless
// the tile is "below" (its ULA-over attribute, or 512-tile mode, without $6B
// bit 0) and the ULA pixel is opaque; with $68 bit 0 (stencil) and both
// layers enabled, U is the AND of the two colours where both are opaque and
// transparent elsewhere. NextReg $15 bits 4-2 give the order: 0 SLU, 1 LSU,
// 2 SUL, 3 LUS, 4 USL, 5 ULS. A Layer 2 pixel with the priority bit is on
// top in every order. In orders 3-5 a border pixel of the ULA goes under an
// opaque sprite when the tilemap is transparent there.
//
// Orders 6 and 7 blend Layer 2 with a blend colour B chosen by $68 bits 6-5
// (00 ULA, 10 the combined U, 11 tilemap, 01 none). The sum L+B per channel
// is clamped to 7 (order 6) or, when B is opaque, mapped to 0 for sums up to
// 4, 7 for sums of 12 or more, else sum-5 (order 7). The stack is then:
// Layer 2 priority pixel (blended), the "top" layer, sprites, the "bottom"
// layer, the blended Layer 2 pixel. For B = ULA the tilemap is top (or bottom
// when below); for B = tilemap the ULA is top when the tile is below, else
// bottom; for B = U neither exists; for none, the tilemap and ULA are top and
// bottom by the below flag. Where every layer is transparent the fallback
// colour ($4A, RRRGGGBB) shows.
func (m *Machine) renderRow(y int) {
	sp := m.sprBuf[y&1][:]
	l2 := m.rowL2[:]
	tm := m.rowTile[:]
	ula := m.rowULA[:]
	w := m.wide
	var l2R, tmR []pix
	if w != nil {
		l2R, tmR = w.rowL2R[:], w.rowTileR[:]
	}
	l2Wide := m.l2Row(y, l2, l2R)
	tmWide := m.tileRow(y, tm, tmR)
	st := m.mixSetup()
	m.mixRow(&st, y, ula, true, tm, sp, l2, m.fb[y*ScreenW*4:(y+1)*ScreenW*4], 4)
	if w != nil {
		m.wideRow(y, l2Wide, tmWide, m.timexMode()&4 != 0, &st)
	}
}

// mixState holds the mixer settings of one row (renderRow).
type mixState struct {
	order, blendSel byte
	fallback        uint16
	tmEn, stencil   bool
	tmTop           bool // $6B bit 0: the tilemap is over the ULA when it is off
}

func (m *Machine) mixSetup() mixState {
	tmEn := m.Regs[0x6B]&0x80 != 0
	ulaEn := m.Regs[0x68]&0x80 == 0
	return mixState{
		order:    (m.Regs[0x15] >> 2) & 7,
		blendSel: m.Regs[0x68] >> 5 & 3,
		fallback: rgb8to9(m.Regs[0x4A]),
		tmEn:     tmEn,
		stencil:  m.Regs[0x68]&1 != 0 && ulaEn && tmEn,
		tmTop:    m.Regs[0x6B]&1 != 0,
	}
}

// mixRow is the mixer for one row y of output pixels (or half-pixels,
// wide.go): from the ULA, tilemap, sprite and Layer 2 pixels at each x it
// writes the colour shown, RGBA, to dst[x*stride:]. With fill it first
// computes the ULA pixels into ulaRow, else it takes them from there.
func (m *Machine) mixRow(st *mixState, y int, ulaRow []ulaPix, fill bool, tm, sp, l2 []pix, dst []byte, stride int) {
	for x := 0; x < ScreenW; x++ {
		if fill {
			ulaRow[x] = m.ulaPixel(x, y)
		}
		u, t, s, l := ulaRow[x], tm[x], sp[x], l2[x]
		ula := pix{c: u.c, ok: u.ok}
		below := t.ulaOver
		if !st.tmEn {
			below = !st.tmTop
		}
		var uf pix // U: ULA and tilemap combined
		switch {
		case st.stencil:
			if ula.ok && t.ok {
				uf = pix{c: ula.c & t.c, ok: true}
			}
		case t.ok && (!below || !ula.ok):
			uf = t
		default:
			uf = ula
		}
		lprio := l.ok && l.c&prioBit != 0
		var out pix
		switch st.order {
		case 0:
			out = first(prio(l, lprio), s, l, uf)
		case 1:
			out = first(l, s, uf)
		case 2:
			out = first(prio(l, lprio), s, uf, l)
		case 3, 4, 5:
			uu := uf
			if u.border && !t.ok && s.ok {
				uu = pix{}
			}
			switch st.order {
			case 3:
				out = first(l, uu, s)
			case 4:
				out = first(prio(l, lprio), uu, s, l)
			default:
				out = first(prio(l, lprio), uu, l, s)
			}
		default:
			var mix, top, bot pix
			switch st.blendSel {
			case 0:
				if u.mixOK {
					mix = pix{c: u.c, ok: true}
				}
				if t.ok && !below {
					top = t
				}
				if t.ok && below {
					bot = t
				}
			case 2:
				mix = uf
			case 3:
				mix = t
				if ula.ok && below {
					top = ula
				}
				if ula.ok && !below {
					bot = ula
				}
			default:
				top, bot = t, ula
				if below {
					top, bot = ula, t
				}
			}
			bl := pix{}
			if l.ok {
				bl = pix{c: blend(l.c, mix, st.order == 7), ok: true}
			}
			out = first(prio(bl, lprio), top, s, bot, bl)
		}
		if !out.ok {
			out.c = st.fallback
		}
		r, g, b := rgb9(out.c & 0x1FF)
		o := x * stride
		dst[o], dst[o+1], dst[o+2], dst[o+3] = r, g, b, 255
	}
}

// prio returns p when it is a Layer 2 priority pixel, else a transparent pixel.
func prio(p pix, on bool) pix {
	if on {
		return p
	}
	return pix{}
}

func first(p ...pix) pix {
	for _, q := range p {
		if q.ok {
			return q
		}
	}
	return pix{}
}

// blend adds Layer 2 colour l and blend colour b (zero when b is
// transparent) per channel: clamped to 7, or for order 7 with b opaque,
// <= 4 -> 0, >= 12 -> 7, else minus 5.
func blend(l uint16, b pix, minus5 bool) uint16 {
	var c uint16
	for sh := 0; sh <= 6; sh += 3 {
		v := int(l >> sh & 7)
		if b.ok {
			v += int(b.c >> sh & 7)
		}
		switch {
		case minus5 && b.ok && v <= 4:
			v = 0
		case minus5 && b.ok && v >= 12:
			v = 7
		case minus5 && b.ok:
			v -= 5
		}
		c |= uint16(min(7, v)) << sh
	}
	return c
}

// render draws the whole frame with the current state (the whole-frame API;
// RunFrame renders row by row instead).
func (m *Machine) render() {
	for y := 0; y < ScreenH; y++ {
		m.spriteRow(y, m.sprBuf[y&1][:])
		m.renderRow(y)
	}
}

// Render draws the whole frame now from the current state, as if every row
// were reached at this moment.
func (m *Machine) Render() { m.render() }
