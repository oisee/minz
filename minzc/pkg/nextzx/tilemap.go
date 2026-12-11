package nextzx

// Tilemap: 40x32 or 80x32 cells of 8x8 tiles over the 320x256 window
// (80x32 is 640 pixels wide; the 320-wide framebuffer shows the left pixel
// of each pair, the wide output of wide.go both).
//
// Sources: nextreg.txt ($6B, $6C, $6E, $6F, $4C, $2F-$31, $1B), the wiki
// "Tilemap" page and the official core's tilemap.vhd (commit b047011d).
//
// NextReg $6B: bit 7 enable, 6 80x32, 5 no attribute bytes (use $6C),
// 4 second tilemap palette, 3 text mode, 1 512-tile mode (attribute bit 0 is
// tile bit 8), 0 tilemap always over the ULA. $6C: default attribute.
// $6E / $6F (soft reset $6C / $0C, i.e. $6C00 / $4C00): map / tile
// definition base, bit 7 = bank 7 (else bank 5), bits 5-0 = offset in
// 256-byte units; addresses wrap at 16 KB in bank 5 and at 8 KB in bank 7.
// $4C: transparent nibble. X offset = $2F bits 1-0 : $30 (wraps at 320 or
// 640), Y offset = $31 (wraps at 256). Clip window $1B: X doubled
// (x1*2 .. x2*2+1), Y in window rows.
//
// Map entry: tile number, then (unless $6B bit 5) the attribute: bits 7-4
// palette offset, 3 X mirror, 2 Y mirror, 1 rotate, 0 ULA over this tile
// (tile bit 8 in 512-tile mode). A tile is 32 bytes, 8x8 nibbles, high
// nibble = left pixel; colour = palette offset*16 + nibble; nibble = $4C is
// transparent. The tile is below the ULA when its attribute bit 0 is set or
// 512-tile mode is on, unless $6B bit 0 forces it on top (tilemap.vhd:
// pixel_below = (attr0 or mode_512) and not tm_on_top). Text mode: 8 bytes
// per tile, 1 bit per pixel (bit 7 left), colour = attribute bits 7-1 * 2 +
// pixel, no mirror/rotate, transparent where the palette colour equals the
// global transparency $14 (nextreg.txt $14).

func (m *Machine) bankByte(sel byte, off int) byte {
	bank := 5
	if sel&0x80 != 0 {
		bank = 7
	}
	off = (int(sel&63)<<8 + off) & 0x3FFF
	if bank == 7 { // bank 7 is 8 KB: addresses wrap at 8 KB (nextreg.txt $6E)
		off &= 0x1FFF
	}
	return m.pages[2*bank+off>>13][off&0x1FFF]
}

// tileRow fills out with the tilemap for window row y. In 80x32 mode a tile
// pixel is a half-pixel of the window (tilemap.vhd: hcount_effsub is the
// 14 MHz count in 80x32, the 7 MHz count in 40x32): out[x] gets the left
// half-pixel of window pixel x and, when right is not nil, right[x] the
// right one, in text mode as in 4-bit mode. The clip window stays in window
// pixels in both modes (pixel_en_s compares the 320-wide hcounter with
// x1*2 .. x2*2+1), so both halves of a pixel are inside or outside it
// together. The result reports whether the row is an 80x32 row (tilemap on,
// in that mode, the row inside the clip window's Y range); right is only
// written then.
func (m *Machine) tileRow(y int, out, right []pix) bool {
	for i := range out {
		out[i] = pix{}
	}
	ctl := m.Regs[0x6B]
	if ctl&0x80 == 0 {
		return false
	}
	x1, x2, y1, y2 := m.clipBox(3)
	if y < y1 || y > y2 {
		return false
	}
	cols := 40
	if ctl&0x40 != 0 {
		cols = 80
	}
	halves := 1
	if cols == 80 && right != nil {
		halves = 2
		for i := range right {
			right[i] = pix{}
		}
	}
	width := cols * 8
	attrs := ctl&0x20 == 0
	text := ctl&8 != 0
	m512 := ctl&2 != 0
	pal := &m.palette[3]
	if ctl&0x10 != 0 {
		pal = &m.palette[7]
	}
	mapSel, defSel := m.Regs[0x6E], m.Regs[0x6F]
	scx := int(m.Regs[0x2F]&3)<<8 | int(m.Regs[0x30])
	sy := (y + int(m.Regs[0x31])) & 255
	row, py0 := sy>>3, sy&7
	trNib := m.Regs[0x4C] & 15
	for h := 0; h < halves; h++ { // left half-pixels (or 40x32 pixels), then right ones
		dst := out
		if h == 1 {
			dst = right
		}
		for x := 2 * x1; x <= 2*x2+1 && x < ScreenW; x++ {
			wx := x
			if cols == 80 {
				wx = 2*x + h
			}
			tx := (wx + scx) % width
			ent := row*cols + tx>>3
			var tile, attr byte
			if attrs {
				tile, attr = m.bankByte(mapSel, 2*ent), m.bankByte(mapSel, 2*ent+1)
			} else {
				tile, attr = m.bankByte(mapSel, ent), m.Regs[0x6C]
			}
			n := int(tile)
			ulaOver := (attr&1 != 0 || m512) && ctl&1 == 0
			if m512 {
				n |= int(attr&1) << 8
			}
			px, py := tx&7, py0
			if text {
				b := m.bankByte(defSel, n*8+py)
				idx := attr&0xFE | b>>(7-px)&1
				c := pal[idx] & 0x1FF
				if byte(c>>1) == m.Regs[0x14] {
					continue
				}
				dst[x] = pix{c: c, ok: true, ulaOver: ulaOver}
				continue
			}
			px, py = patternXY(px, py, 8, attr&8 != 0, attr&4 != 0, attr&2 != 0)
			b := m.bankByte(defSel, n*32+py*4+px/2)
			nib := b >> 4
			if px&1 != 0 {
				nib = b & 15
			}
			if nib == trNib {
				continue
			}
			dst[x] = pix{c: pal[attr&0xF0|nib] & 0x1FF, ok: true, ulaOver: ulaOver}
		}
	}
	return cols == 80
}
