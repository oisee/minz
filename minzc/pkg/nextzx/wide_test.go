package nextzx

import "testing"

// The wide (640x256) output: synthetic machines, no external files.

func wideAt(w []byte, x, y int) [3]byte {
	o := (y*WideW + x) * 4
	return [3]byte{w[o], w[o+1], w[o+2]}
}

// checkLeftIsFB checks wide[2x] == fb[x] for every pixel.
func checkLeftIsFB(t *testing.T, m *Machine) {
	t.Helper()
	w := m.WideFramebuffer()
	for y := 0; y < ScreenH; y++ {
		for x := 0; x < ScreenW; x++ {
			if l, f := wideAt(w, 2*x, y), fbAt(m, x, y); l != f {
				t.Fatalf("(%d,%d): left half %v, 320 buffer %v", x, y, l, f)
			}
		}
	}
}

// checkDoubled checks wide[2x] == wide[2x+1] == fb[x] for every pixel.
func checkDoubled(t *testing.T, m *Machine) {
	t.Helper()
	w := m.WideFramebuffer()
	for y := 0; y < ScreenH; y++ {
		for x := 0; x < ScreenW; x++ {
			f := fbAt(m, x, y)
			if l, r := wideAt(w, 2*x, y), wideAt(w, 2*x+1, y); l != f || r != f {
				t.Fatalf("(%d,%d): halves %v %v, 320 buffer %v", x, y, l, r, f)
			}
		}
	}
}

// under is the 320 frame of m with the tilemap and Layer 2 off (what shows
// through a transparent half-pixel), the machine left as it was.
func under(m *Machine) []byte {
	tm, l2 := m.Regs[0x6B], m.l2Port
	m.Regs[0x6B] &^= 0x80
	m.l2Port &^= 2
	m.Render()
	fb := append([]byte(nil), m.fb...)
	m.Regs[0x6B], m.l2Port = tm, l2
	m.Render()
	return fb
}

func at320(fb []byte, x, y int) [3]byte {
	o := (y*ScreenW + x) * 4
	return [3]byte{fb[o], fb[o+1], fb[o+2]}
}

// text80 sets up an 80x32 text-mode tilemap without attribute bytes: every
// map entry is tile 0, whose glyph rows are glyph; palette entries 0 and 1
// of the first tilemap palette are c0 and c1.
func text80(m *Machine, glyph byte, c0, c1 uint16) {
	for i := 0; i < 8; i++ {
		m.Poke(0x4C00+uint16(i), glyph)
	}
	for i := 0; i < 80*32; i++ {
		m.Poke(0x6C00+uint16(i), 0)
	}
	m.palette[3][0], m.palette[3][1] = c0, c1
	m.SetNextReg(0x6C, 0)
	m.SetNextReg(0x6B, 0x80|0x40|0x20|0x08) // on, 80x32, no attributes, text mode
}

func TestWideTilemap80Text(t *testing.T) {
	m := New()
	idle(m)
	a, b := uint16(0x007), uint16(0x1C0) // blue, red
	text80(m, 0xAA, a, b)                // tile pixels 0, 2, 4, 6 set
	m.SetWideOutput(true)
	m.RunFrame()
	if !m.WideActive() {
		t.Fatal("WideActive false with an 80x32 tilemap")
	}
	w := m.WideFramebuffer()
	for _, y := range []int{0, 100, 255} {
		for x := 0; x < ScreenW; x++ {
			// window pixel x: tile pixels 2x and 2x+1 (mod 8): set, then clear
			if l, r := wideAt(w, 2*x, y), wideAt(w, 2*x+1, y); l != rgbOf(b) || r != rgbOf(a) {
				t.Fatalf("(%d,%d): halves %v %v, want %v %v", x, y, l, r, rgbOf(b), rgbOf(a))
			}
		}
	}
	// the 320 buffer keeps the left half-pixel
	if got := fbAt(m, 7, 9); got != rgbOf(b) {
		t.Fatalf("320 buffer: %v want %v", got, rgbOf(b))
	}
	checkLeftIsFB(t, m)

	// a glyph column that is clear on the right half shows the right colour
	// for both halves of the next pixel: glyph %11000011
	text80(m, 0xC3, a, b)
	m.RunFrame()
	w = m.WideFramebuffer()
	want := [][3]byte{rgbOf(b), rgbOf(b), rgbOf(a), rgbOf(a), rgbOf(a), rgbOf(a), rgbOf(b), rgbOf(b)}
	for i, c := range want {
		if got := wideAt(w, 8+i, 50); got != c {
			t.Fatalf("glyph %%11000011 half-pixel %d: %v want %v", i, got, c)
		}
	}
	checkLeftIsFB(t, m)
}

func TestWideTilemap80FourBit(t *testing.T) {
	m := New()
	idle(m)
	// tile 0: nibbles 1..8 on every row except row 0, whose pixel 3 is the
	// transparent nibble 15
	for r := 0; r < 8; r++ {
		row := []byte{0x12, 0x34, 0x56, 0x78}
		if r == 0 {
			row[1] = 0x3F
		}
		for i, v := range row {
			m.Poke(0x4C00+uint16(r*4+i), v)
		}
	}
	for i := 0; i < 80*32; i++ {
		m.Poke(0x6C00+uint16(i), 0)
	}
	m.SetNextReg(0x6C, 0x30)                // palette offset 3
	m.SetNextReg(0x6B, 0x80|0x40|0x20|0x01) // on, 80x32, no attributes, on top
	m.SetWideOutput(true)
	m.RunFrame()
	if !m.WideActive() {
		t.Fatal("WideActive false")
	}
	w := m.WideFramebuffer()
	for x := 0; x < 40; x++ {
		for h := 0; h < 2; h++ {
			want := rgbOf(defaultColour(byte(0x30 | ((2*x+h)%8 + 1))))
			if got := wideAt(w, 2*x+h, 9); got != want {
				t.Fatalf("x %d half %d: %v want %v", x, h, got, want)
			}
		}
	}
	// row 0 (window row 0, tile row 0): window pixel 1 is tile pixels 2, 3;
	// 3 is transparent, so its right half shows what is under the tilemap
	ul := under(m)
	w = m.WideFramebuffer()
	if got, want := wideAt(w, 2, 0), rgbOf(defaultColour(0x33)); got != want {
		t.Fatalf("left of a transparent pair: %v want %v", got, want)
	}
	if got, want := wideAt(w, 3, 0), at320(ul, 1, 0); got != want {
		t.Fatalf("transparent right half: %v want %v", got, want)
	}
	checkLeftIsFB(t, m)
}

// l2Fill640 fills Layer 2 640x256 memory (bank $12, column-major) with
// byte f(x, y) for window column x (0-319) and row y.
func l2Fill640(m *Machine, f func(x, y int) byte) {
	base := int(m.Regs[0x12]) * 2
	for x := 0; x < ScreenW; x++ {
		for y := 0; y < 256; y++ {
			off := x*256 + y
			m.pages[base+off/PageSize][off%PageSize] = f(x, y)
		}
	}
}

func TestWideLayer2_640(t *testing.T) {
	m := New()
	idle(m)
	l2Fill640(m, func(x, y int) byte { return byte(x&15)<<4 | byte((x+y+5)&15) })
	m.SetNextReg(0x70, 0x20|0x02) // 640x256x4, palette offset 2
	m.SetNextReg(0x69, 0x80)
	m.SetNextReg(0x18, 0) // clip: all columns, rows 0-255
	m.SetNextReg(0x18, 159)
	m.SetNextReg(0x18, 0)
	m.SetNextReg(0x18, 255)
	m.SetWideOutput(true)
	m.RunFrame()
	if !m.WideActive() {
		t.Fatal("WideActive false with Layer 2 640x256")
	}
	w := m.WideFramebuffer()
	for _, y := range []int{0, 37, 200, 255} {
		for x := 0; x < ScreenW; x++ {
			l := rgbOf(defaultColour(byte(0x20 | x&15)))
			r := rgbOf(defaultColour(byte(0x20 | (x+y+5)&15)))
			if gl, gr := wideAt(w, 2*x, y), wideAt(w, 2*x+1, y); gl != l || gr != r {
				t.Fatalf("(%d,%d): %v %v want %v %v", x, y, gl, gr, l, r)
			}
		}
	}
	checkLeftIsFB(t, m)

	// a right nibble whose colour is the global transparency shows what is under
	m.palette[1][0x2A] = uint16(transparent) << 1
	l2Fill640(m, func(x, y int) byte { return 0x1A })
	m.RunFrame()
	ul := under(m)
	w = m.WideFramebuffer()
	if got, want := wideAt(w, 100, 100), rgbOf(defaultColour(0x21)); got != want {
		t.Fatalf("opaque left nibble: %v want %v", got, want)
	}
	if got, want := wideAt(w, 101, 100), at320(ul, 50, 100); got != want {
		t.Fatalf("transparent right nibble: %v want %v", got, want)
	}
	checkLeftIsFB(t, m)
}

func TestWideDoubledWithout640(t *testing.T) {
	m := New()
	idle(m)
	// ULA picture, a 40x32 tilemap and Layer 2 256x192 with something in each
	for i := 0; i < 6144; i++ {
		m.Poke(0x4000+uint16(i), byte(i*7))
	}
	for i := 0; i < 768; i++ {
		m.Poke(0x5800+uint16(i), byte(i))
	}
	for i := 0; i < 32; i++ {
		m.Poke(0x4C20+uint16(i), byte(0x1F+i))
	}
	m.Poke(0x6C00+2*(3*40+5), 1)
	m.Poke(0x6C00+2*(9*40+30), 1)
	m.SetNextReg(0x6B, 0x80)
	l2 := int(m.Regs[0x12]) * 2
	for i := 0; i < 256*192; i += 3 {
		m.pages[l2+i/PageSize][i%PageSize] = byte(i)
	}
	m.SetNextReg(0x69, 0x80)
	m.SetWideOutput(true)
	for _, mode := range []byte{0x00, 0x10} { // 256x192, 320x256
		m.SetNextReg(0x70, mode)
		m.RunFrame()
		if m.WideActive() {
			t.Fatalf("Layer 2 mode %#x: WideActive true", mode)
		}
		checkDoubled(t, m)
	}
	// once a 640 source is gone again, WideActive turns false
	m.SetNextReg(0x70, 0x20)
	m.RunFrame()
	if !m.WideActive() {
		t.Fatal("640x256: WideActive false")
	}
	checkLeftIsFB(t, m)
	m.SetNextReg(0x69, 0x00)
	m.RunFrame()
	if m.WideActive() {
		t.Fatal("Layer 2 off: WideActive true")
	}
	checkDoubled(t, m)
}

func TestWideOutputOff(t *testing.T) {
	m := New()
	idle(m)
	text80(m, 0xAA, 0x007, 0x1C0)
	m.RunFrame()
	if m.WideOutput() || m.WideActive() {
		t.Fatal("wide output on by default")
	}
	fb := append([]byte(nil), m.fb...)
	checkDoubled(t, m) // with the output off, WideFramebuffer is the 320 frame doubled
	m.SetWideOutput(true)
	checkDoubled(t, m) // turned on: starts as the current frame doubled
	m.RunFrame()
	if !m.WideActive() {
		t.Fatal("WideActive false")
	}
	if string(fb) != string(m.fb) {
		t.Fatal("the 320 buffer changed with the wide output on")
	}
	m.SetWideOutput(false)
	if m.WideActive() {
		t.Fatal("WideActive true after SetWideOutput(false)")
	}
}

func TestWideClipWindow(t *testing.T) {
	m := New()
	idle(m)
	a, b := uint16(0x007), uint16(0x1C0)
	text80(m, 0xAA, a, b)
	m.SetNextReg(0x1C, 8) // reset the tilemap clip index
	for _, v := range []byte{10, 20, 8, 15} {
		m.SetNextReg(0x1B, v) // window x 20-41, rows 8-15
	}
	m.SetWideOutput(true)
	m.RunFrame()
	if !m.WideActive() {
		t.Fatal("WideActive false")
	}
	ul := under(m)
	w := m.WideFramebuffer()
	for _, x := range []int{19, 20, 41, 42} {
		in := x >= 20 && x <= 41
		l, r := wideAt(w, 2*x, 10), wideAt(w, 2*x+1, 10)
		if in && (l != rgbOf(b) || r != rgbOf(a)) {
			t.Fatalf("x %d inside the clip: %v %v", x, l, r)
		}
		if u := at320(ul, x, 10); !in && (l != u || r != u) {
			t.Fatalf("x %d outside the clip: %v %v want %v", x, l, r, u)
		}
	}
	// rows outside the clip window are doubled
	for _, y := range []int{7, 16} {
		for x := 0; x < ScreenW; x++ {
			if l, r := wideAt(w, 2*x, y), wideAt(w, 2*x+1, y); l != r {
				t.Fatalf("row %d x %d: %v %v", y, x, l, r)
			}
		}
	}
	checkLeftIsFB(t, m)
	// an empty row range: no 640 row in the frame
	m.SetNextReg(0x1C, 8)
	for _, v := range []byte{0, 159, 200, 100} {
		m.SetNextReg(0x1B, v)
	}
	m.RunFrame()
	if m.WideActive() {
		t.Fatal("WideActive true with no tilemap row inside the clip window")
	}
	checkDoubled(t, m)
}

// TestWideLayerOrder: Layer 2 640x256 over a 40x32 tilemap of one colour.
// Per half-pixel the order, the global transparency and the Layer 2
// priority bit decide as for a full pixel.
func TestWideLayerOrder(t *testing.T) {
	m := New()
	idle(m)
	// tilemap 40x32, no attributes, tile 0 all nibble 1 (opaque), colour T
	for i := 0; i < 32; i++ {
		m.Poke(0x4C00+uint16(i), 0x11)
	}
	for i := 0; i < 40*32; i++ {
		m.Poke(0x6C00+uint16(i), 0)
	}
	tc := uint16(0x038) // green
	m.palette[3][1] = tc
	m.SetNextReg(0x6B, 0x80|0x20)
	// Layer 2: left nibble 1 (colour L), right nibble 2 (transparent) or 3
	// (colour P with the priority bit)
	lc, pc := uint16(0x1C0), uint16(0x1FF)
	m.palette[1][1] = lc
	m.palette[1][2] = uint16(transparent) << 1
	m.palette[1][3] = pc | prioBit
	l2Fill640(m, func(x, y int) byte {
		if x&1 == 0 {
			return 0x12
		}
		return 0x13
	})
	m.SetNextReg(0x70, 0x20)
	m.SetNextReg(0x69, 0x80)
	m.SetWideOutput(true)
	check := func(name string, x int, l, r uint16) {
		t.Helper()
		w := m.WideFramebuffer()
		if gl, gr := wideAt(w, 2*x, 50), wideAt(w, 2*x+1, 50); gl != rgbOf(l) || gr != rgbOf(r) {
			t.Fatalf("%s x %d: %v %v want %v %v", name, x, gl, gr, rgbOf(l), rgbOf(r))
		}
	}
	// order 0 (SLU): Layer 2 over the tilemap; the transparent right half
	// shows the tilemap
	m.SetNextReg(0x15, 0<<2)
	m.RunFrame()
	check("SLU", 40, lc, tc)
	check("SLU", 41, lc, pc)
	checkLeftIsFB(t, m)
	// order 4 (USL): the tilemap over Layer 2, except a priority half-pixel
	m.SetNextReg(0x15, 4<<2)
	m.RunFrame()
	check("USL", 40, tc, tc)
	check("USL", 41, tc, pc)
	checkLeftIsFB(t, m)
	// order 6 (blend, U as the blend colour): each opaque half adds the
	// tilemap colour, clamped; with U as the blend colour there is no top
	// or bottom layer, so the transparent half shows the fallback colour
	m.SetNextReg(0x68, 2<<5)
	m.SetNextReg(0x15, 6<<2)
	m.RunFrame()
	check("blend", 40, 0x1F8, rgb8to9(m.Regs[0x4A])) // red + green
	check("blend", 41, 0x1F8, 0x1FF)
	checkLeftIsFB(t, m)
}
