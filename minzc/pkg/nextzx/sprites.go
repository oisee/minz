package nextzx

// Sprites: 128 hardware sprites with 16 KB of pattern memory.
//
// Ports: $303B write selects the sprite for attribute upload (bits 6-0) and
// the pattern slot for pattern upload (bits 5-0 = 256-byte slot, bit 7 = the
// upper 128-byte half for 4-bit patterns); $303B read returns the status
// (bit 0 collision, bit 1 more sprites on a line than the limit) and clears
// it; port $57 uploads attribute bytes; port $5B uploads pattern bytes (the
// index advances and wraps at 16 KB).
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
// When byte 3 bit 6 is clear, byte 4 is not uploaded (the port moves to the
// next sprite after byte 3) and reads as 0. An 8-bit pattern is 16x16 bytes;
// a 4-bit pattern is 16x16 nibbles (high nibble = left pixel), 128 bytes at
// slot*256 + N6*128. 8-bit pixel colour = pixel + palette offset*16; 4-bit
// pixel colour = palette offset*16 + nibble. A pixel equal to the sprite
// transparency index ($4B; its low nibble for 4-bit patterns) is transparent.
//
// Coordinates are window coordinates (X 0-319, Y 0-255; the 256x192 area
// starts at 32,32) and wrap at 512. A pattern is rotated 90 degrees clockwise
// first, then mirrored. NextReg $15: bit 0 sprites visible, bit 1 sprites
// over the border, bit 5 clip window also in over-border mode, bit 6 sprite 0
// on top (otherwise the highest-numbered sprite is on top). Clip window $19:
// without over-border, X and Y in 256x192 coordinates (offset 32,32); with
// over-border and bit 5, X doubled (x1*2 .. x2*2+1) and Y in window rows;
// with over-border without bit 5, the whole window.
//
// Relative sprites follow the nearest lower-numbered anchor. Composite:
// position = anchor position + signed byte 0/1 offsets, visibility = both
// visible, 4-bit flag from the anchor, own mirror/rotate/scale. Unified: the
// offset is rotated/mirrored and scaled by the anchor's transform, mirror and
// rotate flags are XORed with the anchor's, the scale is the anchor's.
//
// Line limit: at most SpriteLineLimit sprites (default 100) that cross a row
// are drawn, in sprite-number order; the rest are dropped on that row and
// status bit 1 is set.
//
// UNVERIFIED (no Next documentation in this repository): every port number
// and bit position above; the rotate-then-mirror order; 9-bit Y in byte 4
// bit 0; wrap at 512; the clip window coordinate rules; the 4-bit
// transparency using the low nibble of $4B; the unified-relative composition
// (offset transform order, XOR of flags); the per-line limit (the real
// limit is a pixel-time budget that this count only approximates; 100 is a
// guess) and the status bits. Not modelled: NextReg attribute mirror
// ($34-$39, $75-$79), reading attributes/patterns back through ports,
// collision detection at sub-row timing.

type spriteState struct {
	attr     [128][5]byte
	pat      [16384]byte
	attrIdx  int
	attrByte int
	patIdx   int
	status   byte
}

// DefaultSpriteLineLimit is the number of sprites drawn on one row.
const DefaultSpriteLineLimit = 100

// SpriteAttr returns the five attribute bytes of sprite i.
func (m *Machine) SpriteAttr(i int) [5]byte { return m.spr.attr[i&127] }

// SpritePatterns gives direct access to the 16 KB pattern memory.
func (m *Machine) SpritePatterns() []byte { return m.spr.pat[:] }

func (m *Machine) spriteSelect(v byte) {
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
		s.attr[s.attrIdx][4] = 0
		s.attrByte = 5
	}
	if s.attrByte == 5 {
		s.attrByte = 0
		s.attrIdx = (s.attrIdx + 1) & 127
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
	x, y          int
	pal           int
	xm, ym, rot   bool
	visible, h4   bool
	pattern, addr int
	xs, ys        int
	unified       bool // anchor only
	relative      bool
}

func patAddr(pattern int, h4, n6 bool) int {
	a := (pattern & 63) << 8
	if h4 && n6 {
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
	if a[3]&0x40 != 0 && b4&0xC0 == 0x40 { // relative
		if !*haveAnchor {
			return sprite{}
		}
		an := *anchor
		s := sprite{relative: true, h4: an.h4}
		s.visible = an.visible && a[3]&0x80 != 0
		s.pal = int(a[2] >> 4)
		if a[2]&1 != 0 {
			s.pal = (s.pal + an.pal) & 15
		}
		s.pattern = int(a[3] & 63)
		if b4&1 != 0 {
			s.pattern = (s.pattern + an.pattern) & 63
		}
		s.addr = patAddr(s.pattern, s.h4, b4&0x20 != 0)
		s.xm, s.ym, s.rot = a[2]&8 != 0, a[2]&4 != 0, a[2]&2 != 0
		ox, oy := int(int8(a[0])), int(int8(a[1]))
		if an.unified {
			if an.rot {
				ox, oy = -oy, ox
			}
			if an.xm {
				ox = -ox
			}
			if an.ym {
				oy = -oy
			}
			ox *= an.xs
			oy *= an.ys
			s.xm, s.ym, s.rot = s.xm != an.xm, s.ym != an.ym, s.rot != an.rot
			s.xs, s.ys = an.xs, an.ys
		} else {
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
		pattern: int(a[3] & 63),
		xs:      1 << (b4 >> 3 & 3),
		ys:      1 << (b4 >> 1 & 3),
		unified: b4&0x20 != 0,
	}
	s.addr = patAddr(s.pattern, s.h4, b4&0x40 != 0)
	*anchor, *haveAnchor = s, true
	return s
}

// patternXY maps display pixel (px, py) of an n x n cell to the pattern pixel
// shown there: the pattern is rotated 90 degrees clockwise, then mirrored.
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

// spriteRow fills out with the sprite layer of window row y.
func (m *Machine) spriteRow(y int, out []pix) {
	for i := range out {
		out[i] = pix{}
	}
	ctl := m.Regs[0x15]
	if ctl&1 == 0 {
		return
	}
	xa, xb, ya, yb := 0, ScreenW-1, 0, ScreenH-1
	x1, x2, y1, y2 := m.clipBox(1)
	switch {
	case ctl&2 == 0:
		xa, xb, ya, yb = 32+x1, 32+x2, 32+y1, 32+min(y2, 191)
	case ctl&0x20 != 0:
		xa, xb, ya, yb = 2*x1, 2*x2+1, y1, y2
	}
	if y < ya || y > yb {
		return
	}
	pal := &m.palette[2]
	if m.Regs[0x43]&8 != 0 {
		pal = &m.palette[6]
	}
	tr := m.Regs[0x4B]
	zeroOnTop := ctl&0x40 != 0
	limit := m.SpriteLineLimit
	count := 0
	var anchor sprite
	have := false
	for i := 0; i < 128; i++ {
		s := m.resolve(i, &anchor, &have)
		if !s.visible {
			continue
		}
		dy := (y - s.y) & 511
		if dy >= 16*s.ys {
			continue
		}
		count++
		if count > limit {
			m.spr.status |= 2
			break
		}
		py := dy / s.ys
		for dx := 0; dx < 16*s.xs; dx++ {
			x := (s.x + dx) & 511
			if x < xa || x > xb || x >= ScreenW {
				continue
			}
			tx, ty := patternXY(dx/s.xs, py, 16, s.xm, s.ym, s.rot)
			var idx byte
			if s.h4 {
				b := m.spr.pat[(s.addr+ty*8+tx/2)&0x3FFF]
				nib := b >> 4
				if tx&1 != 0 {
					nib = b & 15
				}
				if nib == tr&15 {
					continue
				}
				idx = byte(s.pal)<<4 | nib
			} else {
				b := m.spr.pat[(s.addr+ty*16+tx)&0x3FFF]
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
}
