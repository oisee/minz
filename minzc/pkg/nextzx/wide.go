package nextzx

// Wide output: the window at 640x256, a half-pixel per column, for the
// sources that are 640 pixels wide (the tilemap in 80x32 mode, NextReg $6B
// bit 6, Layer 2 in 640x256x4, $70 bits 5-4 = 2, and the ULA in Timex
// hi-res, port $FF bit 2: video.go timexFetch). The 320x256
// framebuffer (Framebuffer) is not affected: it keeps the left half-pixel of
// those sources, as before.
//
// The official core's mixer runs once per 14 MHz half-pixel (zxnext.vhd,
// "VIDEO PIPELINE STAGE 2": the tilemap and Layer 2 pixels are latched on
// the 14 MHz clock, the ULA pixel too; sprites, LoRes and the Layer 2 enable
// on the 7 MHz clock). So in the wide output each window pixel x is two
// half-pixels, 2x and 2x+1: the 320-wide layers (ULA, LoRes, border,
// Layer 2 256x192 and 320x256, sprites, the 40x32 tilemap, the fallback
// colour) give the same pixel to both, the 640-wide ones their left and
// right half-pixels, and the layer order, transparency, blending, stencil
// and clip windows apply to each half-pixel as to a full pixel (mixRow). The
// left half-pixel is then exactly the 320 framebuffer's pixel, and on a row
// without a 640-wide source both halves are. UNVERIFIED: that the two
// half-pixels of a 640-wide source line up with the 7 MHz pixel of the
// 320-wide layers they are mixed with (left half in the first 14 MHz cycle);
// the layers' pipeline delays were not traced through the core, and a
// half-pixel shift would move the 640-wide layers by one wide column.
//
// Cost: the wide output is off by default and then costs nothing. With
// SetWideOutput(true) a row without a 640-wide source is copied doubled
// from the 320 row; a row with one runs the mixer a second time for the
// right half-pixels.

import "encoding/binary"

// WideW is the width of the wide output (WideFramebuffer).
const WideW = 2 * ScreenW

type wideState struct {
	fb       []byte // RGBA WideW x ScreenH
	rowL2R   [ScreenW]pix
	rowTileR [ScreenW]pix
	rowULAR  [ScreenW]ulaPix
	this     bool // a 640-wide row in the frame being rendered
	active   bool // ... in the last rendered frame
}

// SetWideOutput turns the 640x256 output on or off (default off). When
// turned on, the wide buffer starts as the current frame doubled; the rows
// rendered from then on are wide.
func (m *Machine) SetWideOutput(on bool) {
	if !on {
		m.wide = nil
		return
	}
	if m.wide == nil {
		w := &wideState{fb: make([]byte, WideW*ScreenH*4)}
		doubleRows(w.fb, m.fb, 0, ScreenH)
		m.wide = w
	}
}

// WideOutput reports whether the wide output is on.
func (m *Machine) WideOutput() bool { return m.wide != nil }

// WideActive reports whether the last rendered frame had at least one row
// with a 640-wide source enabled and inside its clip window's rows (the
// tilemap in 80x32 mode, Layer 2 in 640x256). It is false while the wide
// output is off.
func (m *Machine) WideActive() bool { return m.wide != nil && m.wide.active }

// WideFramebuffer returns the last rendered frame at 640x256, RGBA (WideW x
// ScreenH). With the wide output on it is the machine's buffer, updated as
// rows are rendered; with it off it is a new copy of Framebuffer with every
// pixel doubled.
func (m *Machine) WideFramebuffer() []byte {
	if m.wide != nil {
		return m.wide.fb
	}
	fb := make([]byte, WideW*ScreenH*4)
	doubleRows(fb, m.fb, 0, ScreenH)
	return fb
}

// doubleRows writes rows y0..y1-1 of the 320 buffer src into the wide
// buffer dst with every pixel doubled.
func doubleRows(dst, src []byte, y0, y1 int) {
	for y := y0; y < y1; y++ {
		s := src[y*ScreenW*4 : (y+1)*ScreenW*4]
		d := dst[y*WideW*4 : (y+1)*WideW*4]
		for x := 0; x < ScreenW; x++ {
			v := uint64(binary.LittleEndian.Uint32(s[4*x:]))
			binary.LittleEndian.PutUint64(d[8*x:], v|v<<32)
		}
	}
}

// wideRow completes window row y of the wide output after renderRow has
// drawn it into the 320 buffer. l2Wide and tmWide tell whether Layer 2 and
// the tilemap were 640 wide on the row (their right half-pixels are then in
// rowL2R and rowTileR); ulaWide whether the ULA was in hi-res (its right
// half-pixels are computed here, into rowULAR).
func (m *Machine) wideRow(y int, l2Wide, tmWide, ulaWide bool, st *mixState) {
	w := m.wide
	if y == 0 {
		w.this = false
	}
	if !l2Wide && !tmWide && !ulaWide {
		doubleRows(w.fb, m.fb, y, y+1)
	} else {
		w.this = true
		sp := m.sprBuf[y&1][:]
		l2, tm := m.rowL2[:], m.rowTile[:]
		if l2Wide {
			l2 = w.rowL2R[:]
		}
		if tmWide {
			tm = w.rowTileR[:]
		}
		ula := m.rowULA[:]
		if ulaWide {
			ula = w.rowULAR[:]
			for x := range ula {
				ula[x] = m.ulaPixelHalf(x, y, 1)
			}
		}
		s := m.fb[y*ScreenW*4 : (y+1)*ScreenW*4]
		d := w.fb[y*WideW*4 : (y+1)*WideW*4]
		for x := 0; x < ScreenW; x++ {
			binary.LittleEndian.PutUint32(d[8*x:], binary.LittleEndian.Uint32(s[4*x:]))
		}
		m.mixRow(st, y, ula, false, tm, sp, l2, d[4:], 8)
	}
	if y == ScreenH-1 {
		w.active = w.this
	}
}
