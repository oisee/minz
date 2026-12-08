package nextzx

import "testing"

// loresScene: idle CPU, the first ULA palette entry i = RRRGGGBB i (so the
// expected colour of index i is rgbOf(rgb8to9(i))), LoRes on with control
// byte ctl, the rest of the $15 bits from order.
func loresScene(m *Machine, ctl, l15 byte) {
	idle(m)
	m.SetNextReg(0x43, 0)
	m.SetNextReg(0x40, 0)
	for i := 0; i < 256; i++ {
		m.SetNextReg(0x41, byte(i))
	}
	m.SetNextReg(0x6A, ctl)
	m.SetNextReg(0x15, 0x80|l15)
}

// bank5 writes v at offset off of bank 5 (pages 10-11).
func bank5(m *Machine, off int, v byte) { m.pages[10+off>>13][off&(PageSize-1)] = v }

func idxColour(i byte) [3]byte { return rgbOf(rgb8to9(i)) }

// screenAt is the framebuffer at position (sx, sy) of the 256x192 area.
func screenAt(m *Machine, sx, sy int) [3]byte { return fbAt(m, sx+32, sy+32) }

// Standard LoRes (lores.vhd, mode 0): 128x96 bytes, each 2x2 screen pixels;
// rows 0-47 from $4000, rows 48-95 from $6000 of bank 5; the byte is the
// palette index.
func TestLoResStandardPixels(t *testing.T) {
	m := New()
	loresScene(m, 0, 0)
	bank5(m, 0x0000, 0x41)   // row 0, column 0
	bank5(m, 0x0001, 0x52)   // row 0, column 1
	bank5(m, 0x0080, 0x63)   // row 1, column 0
	bank5(m, 0x17FF, 0x74)   // row 47, column 127
	bank5(m, 0x2000, 0x85)   // row 48, column 0
	bank5(m, 0x37FF, 0x96)   // row 95, column 127
	bank5(m, 0x1800, 0xA7)   // what row 48 would read without the $800 step
	m.pages[14][0] = 0x11    // the shadow screen bank does not feed LoRes
	m.SetNextReg(0x69, 0x40) // shadow screen on
	m.Render()
	for _, c := range []struct {
		sx, sy int
		idx    byte
	}{
		{0, 0, 0x41}, {1, 0, 0x41}, {0, 1, 0x41}, {1, 1, 0x41},
		{2, 0, 0x52}, {3, 1, 0x52}, {0, 2, 0x63},
		{254, 94, 0x74}, {255, 95, 0x74},
		{0, 96, 0x85}, {1, 97, 0x85},
		{255, 191, 0x96},
	} {
		if got, want := screenAt(m, c.sx, c.sy), idxColour(c.idx); got != want {
			t.Errorf("(%d,%d): %v, want index %02X %v", c.sx, c.sy, got, c.idx, want)
		}
	}
	// The border stays the ULA border (lores_pixel_en is 0 outside the area).
	if got, want := fbAt(m, 0, 0), idxColour(16); got != want {
		t.Errorf("border %v, want entry 16 %v", got, want)
	}
}

// The palette offset ($6A bits 3-0) adds to the high nibble in standard
// mode (carry dropped) and is the high nibble in Radastan mode.
func TestLoResPaletteOffset(t *testing.T) {
	m := New()
	loresScene(m, 0x03, 0)
	bank5(m, 0, 0xE5)
	m.Render()
	if got, want := screenAt(m, 0, 0), idxColour(0x15); got != want { // E+3 = $11 -> 1
		t.Errorf("offset 3 on $E5: %v, want index $15 %v", got, want)
	}
	m.SetNextReg(0x6A, 0x2C) // Radastan, offset $C
	m.Render()
	if got, want := screenAt(m, 0, 0), idxColour(0xCE); got != want {
		t.Errorf("radastan offset C, left nibble E: %v, want index $CE %v", got, want)
	}
}

// Radastan (mode 1): 64 bytes per row of two 4-bit pixels, left pixel in
// the high nibble; display file = port $FF bit 0 XOR $6A bit 4 picks $4000
// or $6000.
func TestLoResRadastan(t *testing.T) {
	m := New()
	loresScene(m, 0x20, 0)
	bank5(m, 0x0000, 0xA5) // row 0, pixels 0 and 1
	bank5(m, 0x0041, 0x3C) // row 1, pixels 2 and 3
	bank5(m, 0x2000, 0x96) // display file 1, row 0
	m.Render()
	for _, c := range []struct {
		sx, sy int
		idx    byte
	}{{0, 0, 0x0A}, {1, 1, 0x0A}, {2, 0, 0x05}, {3, 1, 0x05}, {4, 2, 0x03}, {6, 3, 0x0C}} {
		if got, want := screenAt(m, c.sx, c.sy), idxColour(c.idx); got != want {
			t.Errorf("(%d,%d): %v, want index %02X %v", c.sx, c.sy, got, c.idx, want)
		}
	}
	for _, c := range []struct {
		ctl, portFF byte
		idx         byte
	}{{0x30, 0, 0x09}, {0x20, 1, 0x09}, {0x30, 1, 0x0A}} {
		m.SetNextReg(0x6A, c.ctl)
		m.out(0x00FF, c.portFF)
		m.Render()
		if got, want := screenAt(m, 0, 0), idxColour(c.idx); got != want {
			t.Errorf("$6A %02X port $FF %d: %v, want index %02X %v", c.ctl, c.portFF, got, c.idx, want)
		}
	}
	// NextReg $69 bits 5-0 write the same latch (zxnext.vhd port_ff_reg).
	m.SetNextReg(0x6A, 0x20)
	m.SetNextReg(0x69, 0x01)
	m.Render()
	if got, want := screenAt(m, 0, 0), idxColour(0x09); got != want {
		t.Errorf("$69 bit 0: %v, want index 09 %v", got, want)
	}
}

// Scroll ($32 X, $33 Y) in screen pixels: X wraps at 256, Y follows
// lores.vhd y_pre/y (192 -> 0, 260 -> 68, 445 -> 253, whose address wraps
// in the 14-bit bank offset).
func TestLoResScrollWrap(t *testing.T) {
	m := New()
	loresScene(m, 0, 0)
	bank5(m, 0x007F, 0x21) // row 0, column 127
	bank5(m, 0x0000, 0x22) // row 0, column 0
	bank5(m, 0x1100, 0x23) // row 34
	bank5(m, 0x0700, 0x24) // row 126: (126*128 + $800) & $3FFF
	bank5(m, 0x0100, 0x25) // row 2
	m.SetNextReg(0x32, 0xFF)
	m.Render()
	if got, want := screenAt(m, 0, 0), idxColour(0x21); got != want {
		t.Errorf("X scroll 255 at x 0: %v, want column 127 %v", got, want)
	}
	if got, want := screenAt(m, 1, 0), idxColour(0x22); got != want {
		t.Errorf("X scroll 255 at x 1: %v, want column 0 %v", got, want)
	}
	m.SetNextReg(0x32, 0)
	for _, c := range []struct {
		scroll byte
		sy     int
		idx    byte
	}{{192, 0, 0x22}, {250, 10, 0x23}, {255, 190, 0x24}, {4, 0, 0x25}} {
		m.SetNextReg(0x33, c.scroll)
		m.Render()
		if got, want := screenAt(m, 0, c.sy), idxColour(c.idx); got != want {
			t.Errorf("Y scroll %d at y %d: %v, want %02X %v", c.scroll, c.sy, got, c.idx, want)
		}
	}
}

// LoRes uses the ULA clip window ($1A) in 256x192 coordinates; outside it
// the ULA layer is clipped (transparent), so the fallback colour shows.
func TestLoResClip(t *testing.T) {
	m := New()
	loresScene(m, 0, 0)
	for i := 0; i < 0x3800; i++ {
		bank5(m, i, 0x44)
	}
	m.SetNextReg(0x4A, 0x1C)
	m.SetNextReg(0x1C, 4) // reset the ULA clip index
	for _, v := range []byte{8, 200, 16, 100} {
		m.SetNextReg(0x1A, v)
	}
	m.Render()
	in, fb := idxColour(0x44), rgbOf(rgb8to9(0x1C))
	for _, c := range []struct {
		sx, sy int
		want   [3]byte
	}{{8, 16, in}, {200, 100, in}, {7, 50, fb}, {201, 50, fb}, {50, 15, fb}, {50, 101, fb}} {
		if got := screenAt(m, c.sx, c.sy); got != c.want {
			t.Errorf("(%d,%d): %v, want %v", c.sx, c.sy, got, c.want)
		}
	}
}

// LoRes is the ULA layer for the mixer: a pixel whose colour is the global
// transparency shows the layer below, the layer order applies, $68 bit 7
// hides it, and ULANext's fallback paper does not replace it.
func TestLoResTransparencyAndPriority(t *testing.T) {
	m := New()
	loresScene(m, 0, 5<<2) // ULS: U on top
	bank5(m, 0, 0xE3)      // transparent ($14 = $E3)
	bank5(m, 1, 0x30)
	// Layer 2 256x192 filled with index $1F (Layer 2 palette: RRRGGGBB = index)
	for p := 18; p < 24; p++ {
		for i := range m.pages[p] {
			m.pages[p][i] = 0x1F
		}
	}
	m.SetNextReg(0x12, 9)
	m.SetNextReg(0x69, 0x80)
	m.Render()
	l2 := rgbOf(rgb8to9(0x1F))
	if got := screenAt(m, 0, 0); got != l2 {
		t.Errorf("transparent LoRes pixel: %v, want Layer 2 %v", got, l2)
	}
	if got, want := screenAt(m, 2, 0), idxColour(0x30); got != want {
		t.Errorf("ULS: %v, want LoRes %v", got, want)
	}
	m.SetNextReg(0x15, 0x80) // SLU: Layer 2 over LoRes
	m.Render()
	if got := screenAt(m, 2, 0); got != l2 {
		t.Errorf("SLU: %v, want Layer 2 %v", got, l2)
	}
	m.SetNextReg(0x69, 0) // Layer 2 off
	m.SetNextReg(0x68, 0x80)
	m.SetNextReg(0x4A, 0x1C)
	m.Render()
	if got, want := screenAt(m, 2, 0), rgbOf(rgb8to9(0x1C)); got != want {
		t.Errorf("$68 bit 7: %v, want fallback %v", got, want)
	}
	m.SetNextReg(0x68, 0)
	m.SetNextReg(0x43, 0x01) // ULANext on (writes still go to the first ULA palette)
	m.SetNextReg(0x42, 0xFF) // format $FF: ULA paper would be the fallback colour
	m.Render()
	if got, want := screenAt(m, 2, 0), idxColour(0x30); got != want {
		t.Errorf("ULANext $FF: %v, want LoRes palette entry %v", got, want)
	}
	m.SetNextReg(0x43, 0x02) // second ULA palette active (reset contents)
	m.Render()
	if got, want := screenAt(m, 2, 0), rgbOf(defaultColour(0x30)); got != want {
		t.Errorf("second ULA palette: %v, want %v", got, want)
	}
}

// A scroll change made by the copper part-way down the frame shows from the
// row of its line on, through the per-row raster path; the scrolled rows
// past 191 wrap to the top of the picture.
func TestLoResMidFrameScroll(t *testing.T) {
	m := New()
	loresScene(m, 0, 0)
	for r := 0; r < 96; r++ { // LoRes row r holds index r+$40 in column 0
		off := r * 128
		if r >= 48 {
			off += 0x800
		}
		bank5(m, off, byte(r+0x40))
	}
	copperProg(m,
		move(0x33, 0),
		wait(100, 0),
		move(0x33, 8),
		wait(511, 0))
	m.SetNextReg(0x62, 0xC0) // mode 11: restart every frame
	m.RunFrame()
	m.RunFrame()
	for sy := 0; sy < 192; sy++ {
		y := sy
		if sy >= 100 {
			y = (sy + 8) % 192 // lores.vhd: 192 + n -> n
		}
		if got, want := screenAt(m, 0, sy), idxColour(byte(y>>1+0x40)); got != want {
			t.Fatalf("row %d: %v, want LoRes row %d %v", sy, got, y>>1, want)
		}
	}
}
