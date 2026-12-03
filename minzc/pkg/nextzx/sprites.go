package nextzx

// Sprites: 128 hardware sprites with 16 KB of pattern memory.
//
// Sources: nextreg.txt and ports.txt (FPGA core repository), the wiki
// "Sprites" page, and the official core's sprites.vhd (commit b047011d),
// which settles the points the documents leave open.
//
// Ports: $303B write selects the sprite for attribute upload (bits 6-0) and
// the pattern slot for pattern upload (bits 5-0 = 256-byte slot, bit 7 = the
// upper 128-byte half for 4-bit patterns); $303B read returns the status
// (bit 0 collision, bit 1 the sprite engine ran out of time on a line) and
// clears it; port $57 uploads attribute bytes; port $5B uploads pattern bytes
// (the index advances and wraps at 16 KB). NextRegs $34-$39 and $75-$79 are
// the attribute mirror: $34 selects a sprite (with $09 bit 4 set it also acts
// as a port $303B write), $35-$39 write attribute bytes 0-4 of that sprite,
// $75-$79 do the same and then advance the sprite number.
//
// Attributes:
//
//	0: X bits 7-0
//	1: Y bits 7-0
//	2: bits 7-4 palette offset, 3 X mirror, 2 Y mirror, 1 rotate,
//	   0 X bit 8 (anchor) / palette offset is relative (relative sprite)
//	3: bit 7 visible, bit 6 byte 4 is used, bits 5-0 pattern N5-N0
//	4: anchor:   bit 7 4-bit pattern, 6 N6, 5 relatives are unified,
//	             4-3 X scale, 2-1 Y scale (x1 x2 x4 x8), 0 Y bit 8
//	   relative: bits 7-6 = 01, 5 N6, 4-3 X scale, 2-1 Y scale,
//	             0 pattern number is relative to the anchor's
//
// When byte 3 bit 6 is clear, the upload moves to the next sprite after
// byte 3; byte 4 keeps its old contents but is ignored (read as 0). An 8-bit
// pattern is 16x16 bytes; a 4-bit pattern is 16x16 nibbles (high nibble =
// left pixel), 128 bytes at slot*256 + N6*128. 8-bit pixel colour = pixel +
// palette offset*16; 4-bit pixel colour = palette offset*16 + nibble. A
// pixel equal to the sprite transparency index ($4B; its low nibble for
// 4-bit patterns) is transparent, compared before the palette offset.
//
// Coordinates are window coordinates (X 0-319, Y 0-255; the 256x192 area
// starts at 32,32) and wrap at 512. Display pixel (dx, dy) of a 16x16 cell
// shows pattern pixel: with rotate, the effective X mirror is X mirror XOR
// rotate and the pattern row/column are exchanged (a clockwise turn); the Y
// mirror applies to dy (sprites.vhd: spr_x_mirr_eff, the rotated address).
// NextReg $15: bit 0 sprites visible, bit 1 sprites over the border, bit 5
// clip window also in over-border mode, bit 6 sprite 0 on top (otherwise the
// highest-numbered sprite is on top). Clip window $19: without over-border,
// X and Y in 256x192 coordinates (offset 32,32) and nothing below window row
// 223; with over-border and bit 5, X doubled (x1*2 .. x2*2+1) and Y in window
// rows; with over-border without bit 5, the whole window. The clip is applied
// when the line is displayed, so collisions are detected outside it too.
//
// Relative sprites follow the nearest lower-numbered non-relative sprite
// (the anchor; a relative before any anchor is invisible). Visible = both
// visible; the 4-bit flag comes from the anchor; the pattern number (7 bits,
// N5-N0:N6) adds the anchor's when byte 4 bit 0 is set. Composite anchors
// (byte 4 bit 5 clear): position = anchor + signed offsets; own mirror,
// rotate and scale. Unified anchors: the offsets are swapped when the anchor
// is rotated, X negated when anchor rotate XOR X mirror, Y negated with the
// anchor's Y mirror, then scaled by the anchor's scale; the relative's own
// mirror bits are first swapped (each XOR its rotate bit) when the anchor is
// rotated, then XORed with the anchor's mirror and rotate bits; the scale is
// the anchor's.
//
// Line timing: the engine prepares each line during the previous line, at
// 28 MHz: 1 cycle to start, 1 cycle per sprite number examined (all 128),
// and 16 x X-scale + 1 cycles per sprite that crosses the line (fewer when
// it runs off the right edge). What does not fit in one line's cycles
// (LineT*8) is not drawn and status bit 1 is set. UNVERIFIED: the exact
// count per sprite (16 x scale + 1 is a reading of the state machine; its
// pipeline and memory-wait details are not modelled), so a line near the
// limit may differ by a sprite from the hardware.
//
// Not modelled: reading attributes or patterns back, the sub-row timing of
// collisions, sprites on lines outside the 256-row window.

type spriteState struct {
	attr     [128][5]byte
	pat      [16384]byte
	attrIdx  int
	attrByte int
	patIdx   int
	status   byte
	mirNum   int // sprite selected by NextReg $34
}

// SpriteAttr returns the five attribute bytes of sprite i.
func (m *Machine) SpriteAttr(i int) [5]byte { return m.spr.attr[i&127] }

// SpritePatterns gives direct access to the 16 KB pattern memory.
func (m *Machine) SpritePatterns() []byte { return m.spr.pat[:] }

func (m *Machine) spriteSelect(v byte) {
	if m.Regs[0x09]&0x10 != 0 { // lockstep: $34 follows port $303B
		m.spr.mirNum = int(v & 127)
	}
	m.spr.attrIdx = int(v & 127)
	m.spr.attrByte = 0
	m.spr.patIdx = int(v&63) << 8
	if v&0x80 != 0 {
		m.spr.patIdx |= 0x80
	}
}

func (m *Machine) spriteAttrWrite(v byte) {
	s := &m.spr
	s.attr[s.attrIdx][s.attrByte] = v
	s.attrByte++
	if s.attrByte == 4 && s.attr[s.attrIdx][3]&0x40 == 0 {
		s.attrByte = 5
	}
	if s.attrByte == 5 {
		s.attrByte = 0
		s.attrIdx = (s.attrIdx + 1) & 127
	}
}

// spriteMirrorWrite handles NextRegs $34-$39 and $75-$79.
func (m *Machine) spriteMirrorWrite(r, v byte) {
	s := &m.spr
	if r == 0x34 {
		s.mirNum = int(v & 127)
		if m.Regs[0x09]&0x10 != 0 {
			m.spriteSelect(v)
		}
		return
	}
	s.attr[s.mirNum][r&0x0F-5] = v
	if r >= 0x75 {
		s.mirNum = (s.mirNum + 1) & 127
	}
}

func (m *Machine) spritePatWrite(v byte) {
	m.spr.pat[m.spr.patIdx] = v
	m.spr.patIdx = (m.spr.patIdx + 1) & 0x3FFF
}

func (m *Machine) spriteStatus() byte {
	v := m.spr.status
	m.spr.status = 0
	return v
}

// sprite is a resolved sprite: anchors and relatives both end up here.
type sprite struct {
	x, y        int
	pal         int
	xm, ym, rot bool
	visible, h4 bool
	pat7        int // pattern number N5-N0:N6
	xs, ys      int
	unified     bool // anchor only
}

// addr is the byte address of the sprite's pattern.
func (s *sprite) addr() int {
	a := (s.pat7 >> 1) << 8
	if s.h4 && s.pat7&1 != 0 {
		a |= 0x80
	}
	return a
}

// resolve computes sprite i given the last anchor (updated when i is one).
func (m *Machine) resolve(i int, anchor *sprite, haveAnchor *bool) sprite {
	a := m.spr.attr[i]
	b4 := a[4]
	if a[3]&0x40 == 0 {
		b4 = 0
	}
	if b4&0xC0 == 0x40 { // relative (byte 4 in use, bits 7-6 = 01)
		if !*haveAnchor {
			return sprite{}
		}
		an := *anchor
		s := sprite{h4: an.h4}
		s.visible = an.visible && a[3]&0x80 != 0
		s.pal = int(a[2] >> 4)
		if a[2]&1 != 0 {
			s.pal = (s.pal + an.pal) & 15
		}
		n6 := 0
		if s.h4 && b4&0x20 != 0 {
			n6 = 1
		}
		s.pat7 = int(a[3]&63)<<1 | n6
		if b4&1 != 0 {
			s.pat7 = (s.pat7 + an.pat7) & 127
		}
		ox, oy := int(int8(a[0])), int(int8(a[1]))
		xm, ym, rot := a[2]&8 != 0, a[2]&4 != 0, a[2]&2 != 0
		if an.unified {
			if an.rot {
				ox, oy = oy, ox
				xm, ym = ym != rot, xm != rot
			}
			if an.rot != an.xm {
				ox = -ox
			}
			if an.ym {
				oy = -oy
			}
			ox *= an.xs
			oy *= an.ys
			s.xm, s.ym, s.rot = xm != an.xm, ym != an.ym, rot != an.rot
			s.xs, s.ys = an.xs, an.ys
		} else {
			s.xm, s.ym, s.rot = xm, ym, rot
			s.xs, s.ys = 1<<(b4>>3&3), 1<<(b4>>1&3)
		}
		s.x, s.y = (an.x+ox)&511, (an.y+oy)&511
		return s
	}
	s := sprite{
		x:       int(a[0]) | int(a[2]&1)<<8,
		y:       int(a[1]) | int(b4&1)<<8,
		pal:     int(a[2] >> 4),
		xm:      a[2]&8 != 0,
		ym:      a[2]&4 != 0,
		rot:     a[2]&2 != 0,
		visible: a[3]&0x80 != 0,
		h4:      b4&0x80 != 0,
		xs:      1 << (b4 >> 3 & 3),
		ys:      1 << (b4 >> 1 & 3),
		unified: b4&0x20 != 0,
	}
	n6 := 0
	if s.h4 && b4&0x40 != 0 {
		n6 = 1
	}
	s.pat7 = int(a[3]&63)<<1 | n6
	an := s
	if !an.unified { // a composite anchor passes no transform to its relatives
		an.xm, an.ym, an.rot, an.xs, an.ys = false, false, false, 1, 1
	}
	*anchor, *haveAnchor = an, true
	return s
}

// patternXY maps display pixel (px, py) of an n x n cell to the pattern pixel
// shown there: mirrors apply to the display coordinates, then rotate turns
// the pattern 90 degrees clockwise. This is the same mapping as the core's
// effective X mirror (X mirror XOR rotate) with exchanged row and column.
func patternXY(px, py, n int, xm, ym, rot bool) (int, int) {
	if xm {
		px = n - 1 - px
	}
	if ym {
		py = n - 1 - py
	}
	if rot {
		return py, n - 1 - px
	}
	return px, py
}

// spriteRow prepares the sprite layer of window row y into out: the line
// buffer (in time order within the line's cycle budget), then the clip.
func (m *Machine) spriteRow(y int, out []pix) {
	for i := range out {
		out[i] = pix{}
	}
	ctl := m.Regs[0x15]
	if ctl&1 == 0 {
		return
	}
	pal := &m.palette[2]
	if m.Regs[0x43]&8 != 0 {
		pal = &m.palette[6]
	}
	tr := m.Regs[0x4B]
	zeroOnTop := ctl&0x40 != 0
	budget := m.timing.LineT*8 - 1 // cycles; 1 for the start state
	var anchor sprite
	have := false
	for i := 0; i < 128; i++ {
		budget-- // examining sprite i
		if budget < 0 {
			m.spr.status |= 2
			break
		}
		s := m.resolve(i, &anchor, &have)
		if !s.visible {
			continue
		}
		dy := (y - s.y) & 511
		if dy >= 16*s.ys {
			continue
		}
		budget-- // the cycle that leaves the sprite
		py := dy / s.ys
		for dx := 0; dx < 16*s.xs; dx++ {
			x := (s.x + dx) & 511
			if x >= ScreenW && x < 512-16*s.xs {
				break // ran off the right edge where it cannot wrap round to 0
			}
			if budget <= 0 {
				m.spr.status |= 2
				i = 128
				break
			}
			budget--
			if x >= ScreenW {
				continue
			}
			tx, ty := patternXY(dx/s.xs, py, 16, s.xm, s.ym, s.rot)
			var idx byte
			if s.h4 {
				b := m.spr.pat[(s.addr()+ty*8+tx/2)&0x3FFF]
				nib := b >> 4
				if tx&1 != 0 {
					nib = b & 15
				}
				if nib == tr&15 {
					continue
				}
				idx = byte(s.pal)<<4 | nib
			} else {
				b := m.spr.pat[(s.addr()+ty*16+tx)&0x3FFF]
				if b == tr {
					continue
				}
				idx = b + byte(s.pal)<<4
			}
			if out[x].ok {
				m.spr.status |= 1
				if zeroOnTop {
					continue
				}
			}
			out[x] = pix{c: pal[idx] & 0x1FF, ok: true}
		}
	}
	// clip, applied on display
	xa, xb, ya, yb := 0, ScreenW-1, 0, ScreenH-1
	x1, x2, y1, y2 := m.clipBox(1)
	switch {
	case ctl&2 == 0:
		xa, xb, ya, yb = 32+x1, 32+x2, 32+y1, 32+min(y2, 191)
	case ctl&0x20 != 0:
		xa, xb, ya, yb = 2*x1, 2*x2+1, y1, y2
	}
	for x := range out {
		if y < ya || y > yb || x < xa || x > xb {
			out[x] = pix{}
		}
	}
}
