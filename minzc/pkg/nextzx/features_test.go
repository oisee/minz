package nextzx

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// rgbOf is the expected framebuffer RGB of a 9-bit colour, written out here
// rather than taken from the renderer.
func rgbOf(c uint16) [3]byte {
	ch := func(v uint16) byte { return byte((int(v)*255 + 3) / 7) }
	return [3]byte{ch(c >> 6 & 7), ch(c >> 3 & 7), ch(c & 7)}
}

func fbAt(m *Machine, x, y int) [3]byte {
	o := (y*ScreenW + x) * 4
	return [3]byte{m.fb[o], m.fb[o+1], m.fb[o+2]}
}

// idle puts "JR $" at $8000 with interrupts off.
func idle(m *Machine) {
	m.Load(0x8000, []byte{0xF3, 0x18, 0xFE})
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
}

func TestTimings(t *testing.T) {
	m := New()
	if m.Timing().Name != DefaultTiming || m.FrameT() != FrameT35 || FrameT35 != 70908 {
		t.Fatalf("default timing %v %d", m.Timing(), m.FrameT())
	}
	for name, want := range map[string]int{"vga50": 228 * 311, "vga50-48k": 224 * 312, "pentagon": 224 * 320, "hdmi50": 216 * 312} {
		if err := m.SetTiming(name); err != nil {
			t.Fatal(err)
		}
		m.SetNextReg(0x07, 2)
		if m.FrameT() != want*4 {
			t.Errorf("%s: frame %d, want %d", name, m.FrameT(), want*4)
		}
		m.SetNextReg(0x07, 0)
		tm := m.Timing()
		if tm.FirstLine-32 < 0 || tm.FirstLine+224 > tm.Lines {
			t.Errorf("%s: 320x256 window does not fit the frame", name)
		}
	}
	if err := m.SetTiming("ntsc-ish"); err == nil {
		t.Fatal("unknown timing accepted")
	}
}

// A border colour change made by the CPU part-way through the frame shows
// from the first row the raster reaches after the write.
func TestMidFrameBorderChange(t *testing.T) {
	m := New()
	// LD C,10; 10 x (LD B,0; DJNZ $) $ (about 40*256*13 T) then OUT ($FE),2 (red), JR $
	m.Load(0x8000, []byte{0xF3, 0x0E, 10, 0x06, 0, 0x10, 0xFE, 0x0D, 0x20, 0xF9, 0x3E, 2, 0xD3, 0xFE, 0x18, 0xFE})
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	var outT int
	m.Trace = func(pc uint16) {
		if pc == 0x800C {
			outT = m.CPU.Tstates // start of OUT
		}
	}
	m.RunFrame()
	if outT == 0 {
		t.Fatal("OUT not reached")
	}
	boundary := -1
	for y := 0; y < ScreenH; y++ {
		if (m.timing.FirstLine-32+y)*m.timing.LineT > outT {
			boundary = y
			break
		}
	}
	black, red := rgbOf(defaultULA[0]), rgbOf(defaultULA[2])
	for y := 0; y < ScreenH; y++ {
		want := black
		if boundary >= 0 && y >= boundary {
			want = red
		}
		if got := fbAt(m, 0, y); got != want {
			t.Fatalf("row %d (boundary %d, OUT at T %d): %v want %v", y, boundary, outT, got, want)
		}
	}
	if boundary < 1 || boundary > 250 {
		t.Fatalf("boundary %d not mid-frame", boundary)
	}
}

func copperProg(m *Machine, ins ...uint16) {
	m.SetNextReg(0x61, 0)
	m.SetNextReg(0x62, 0)
	for _, w := range ins {
		m.SetNextReg(0x63, byte(w>>8))
		m.SetNextReg(0x63, byte(w))
	}
}

func wait(v, h int) uint16  { return 0x8000 | uint16(h)<<9 | uint16(v) }
func move(r, d byte) uint16 { return uint16(r&0x7F)<<8 | uint16(d) }
func borderRows(m *Machine) []uint16 {
	var rows []uint16
	for y := 0; y < ScreenH; y++ {
		rows = append(rows, uint16(m.fb[(y*ScreenW)*4]))
	}
	return rows
}

// The copper changes the border colour (ULA paper entry 16) on a given
// line; the change shows on exactly the rows from that line on. Mode 11
// restarts at copper position (0,0) (display row 0, nextreg.txt $62), so the
// first MOVEs reset the colour there and the top border keeps the red of the
// previous frame.
func TestCopperPaletteSplit(t *testing.T) {
	for _, c := range []struct {
		h     int
		first int // first red window row
	}{{0, 32 + 100}, {1, 32 + 101}, {20, 32 + 101}} {
		m := New()
		idle(m)
		copperProg(m,
			move(0x40, 16), move(0x41, 0x00), // black
			wait(100, c.h),
			move(0x40, 16), move(0x41, 0xE0), // red
			wait(511, 0)) // never
		m.SetNextReg(0x62, 0xC0) // mode 11
		m.RunFrame()
		m.RunFrame()
		for y := 0; y < ScreenH; y++ {
			want := byte(0)
			if y >= c.first || y < 32 {
				want = 255
			}
			if got := fbAt(m, 0, y); got[0] != want || got[1] != 0 {
				t.Fatalf("h=%d row %d: %v, want red %d from row %d", c.h, y, got, want, c.first)
			}
		}
	}
}

// Start modes (nextreg.txt $62, copper.vhd): 01 resets to 0 and runs once
// through (a WAIT for a passed line waits for the next frame), 10 runs from
// the current program counter, 11 resets to 0 and again at every copper
// line 0, 00 stops, and rewriting the current mode does not restart.
func TestCopperStartModes(t *testing.T) {
	// counter program: each pass bumps the border via a MOVE of $7F (a spare
	// register) so we can count executions through the NextReg hook.
	prog := []uint16{move(0x7F, 1), wait(300, 0), move(0x7F, 2), wait(511, 0)}
	count := func(mode byte, frames int, rewrite bool) []byte {
		m := New()
		idle(m)
		copperProg(m, prog...)
		var seen []byte
		m.NextReg = func(r, v byte, _ uint64, _ int) {
			if r == 0x7F {
				seen = append(seen, v)
			}
		}
		m.SetNextReg(0x62, mode<<6)
		for i := 0; i < frames; i++ {
			m.RunFrame()
			if rewrite {
				m.SetNextReg(0x62, mode<<6)
			}
		}
		return seen
	}
	if s := count(1, 3, false); !bytes.Equal(s, []byte{1, 2}) {
		t.Errorf("mode 01: %v", s)
	}
	if s := count(2, 3, false); !bytes.Equal(s, []byte{1, 2}) {
		t.Errorf("mode 10: %v", s)
	}
	// copper line 300 is frame line 52, before copper line 0 (frame line 63)
	if s := count(3, 3, false); !bytes.Equal(s, []byte{1, 2, 1, 2, 1, 2, 1}) {
		t.Errorf("mode 11: %v", s)
	}
	if s := count(1, 3, true); !bytes.Equal(s, []byte{1, 2}) {
		t.Errorf("mode 01 rewritten: %v", s)
	}
	if s := count(0, 3, false); len(s) != 0 {
		t.Errorf("mode 00: %v", s)
	}
	// 8-bit writes through $60 land at the write index; $62 sets index bits 10-8
	m := New()
	m.SetNextReg(0x61, 0x34)
	m.SetNextReg(0x62, 0x05)
	m.SetNextReg(0x60, 0xAB)
	if m.CopperMemory()[0x534] != 0xAB {
		t.Fatal("$60 write index")
	}
}

func TestSpritePortsAndAttributes(t *testing.T) {
	m := New()
	m.out(0x303B, 3)
	for _, b := range []byte{10, 20, 0x00, 0x80} { // byte 3 bit 6 clear: 4 bytes
		m.out(0x57, b)
	}
	m.out(0x57, 11) // sprite 4, byte 0
	if a := m.SpriteAttr(3); a != [5]byte{10, 20, 0, 0x80, 0} || m.SpriteAttr(4)[0] != 11 {
		t.Fatalf("attrs %v %v", m.SpriteAttr(3), m.SpriteAttr(4))
	}
	m.out(0x303B, 0x81) // pattern slot 1, upper half
	m.out(0x5B, 0x5A)
	if m.SpritePatterns()[0x180] != 0x5A {
		t.Fatal("pattern index")
	}
}

// putSprite writes sprite i's five attribute bytes.
func putSprite(m *Machine, i int, a ...byte) {
	m.out(0x303B, byte(i))
	for _, b := range a {
		m.out(0x57, b)
	}
}

func TestSpriteFeatures(t *testing.T) {
	m := New()
	idle(m)
	pat := m.SpritePatterns()
	for i := 0; i < 256; i++ {
		pat[i] = byte(i) // pattern 0: value = y*16+x (contains the transparent $E3)
		pat[256+i] = 0x11
	}
	// 4-bit pattern in slot 2: nibble = x (0..15), lower half
	for y := 0; y < 16; y++ {
		for x := 0; x < 8; x++ {
			pat[512+y*8+x] = byte(2*x)<<4 | byte(2*x+1)
		}
	}
	m.SetNextReg(0x15, 0x03)                     // visible, over border
	putSprite(m, 0, 10, 10, 0x00, 0xC0, 0x00)    // plain
	putSprite(m, 1, 40, 10, 0x08, 0xC0, 0x00)    // X mirror
	putSprite(m, 2, 70, 10, 0x02, 0xC0, 0x00)    // rotate
	putSprite(m, 3, 100, 10, 0x00, 0xC0, 0x0A)   // x2 both
	putSprite(m, 4, 20, 20, 0x00, 0xC1, 0x00)    // pattern 1 over sprite 0
	putSprite(m, 5, 0x2C, 100, 0x31, 0xC2, 0x80) // X=300 (bit 8), 4-bit, palette offset 3
	putSprite(m, 6, 16, 0, 0x00, 0xC1, 0x40)     // relative: +16,+0 from sprite 5, pattern 1
	m.RunFrame()
	pv := func(x, y int) int { return y*16 + x }
	exp := map[[2]int]int{}
	set := func(x, y, v int) {
		if v != 0xE3 {
			exp[[2]int{x, y}] = v
		} else {
			delete(exp, [2]int{x, y})
		}
	}
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			set(10+x, 10+y, pv(x, y))
			set(40+x, 10+y, pv(15-x, y))
			set(70+x, 10+y, pv(y, 15-x))
		}
	}
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			set(100+x, 10+y, pv(x/2, y/2))
		}
	}
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			exp[[2]int{20 + x, 20 + y}] = 0x11
			if 300+x < 316 && x != 3 { // nibble 3 = low nibble of $4B ($E3) = transparent
				exp[[2]int{300 + x, 100 + y}] = 0x30 | x
			}
		}
	}
	// relative sprite at 316: 4-bit inherited, pattern 1 slot 256 read as nibbles (1,1) with palette 0
	for y := 0; y < 16; y++ {
		for x := 0; x < 4; x++ {
			exp[[2]int{316 + x, 100 + y}] = 0x01
		}
	}
	for y := 0; y < 60; y++ {
		for x := 0; x < ScreenW; x++ {
			if y >= 50 && y < 100 {
				continue
			}
			v, ok := exp[[2]int{x, y}]
			got := fbAt(m, x, y)
			if ok {
				if want := rgbOf(defaultColour(byte(v))); got != want {
					t.Fatalf("(%d,%d): %v want %v (index %02X)", x, y, got, want, v)
				}
			} else if got != rgbOf(defaultULA[0]) && y < 32 {
				t.Fatalf("(%d,%d): %v want border", x, y, got)
			}
		}
	}
	for y := 100; y < 116; y++ {
		for x := 300; x < ScreenW; x++ {
			v, ok := exp[[2]int{x, y}]
			want := rgbOf(defaultULA[0])
			if ok {
				want = rgbOf(defaultColour(byte(v)))
			}
			if got := fbAt(m, x, y); got != want {
				t.Fatalf("4-bit/relative (%d,%d): %v want %v", x, y, got, want)
			}
		}
	}
	if m.spriteStatus()&1 == 0 {
		t.Fatal("collision not flagged")
	}
	// sprite 0 on top: the plain pattern shows where sprite 4 overlaps it
	m.SetNextReg(0x15, 0x43)
	m.RunFrame()
	if got, want := fbAt(m, 22, 22), rgbOf(defaultColour(byte(pv(12, 12)))); got != want {
		t.Fatalf("sprite 0 on top: %v want %v", got, want)
	}
	// without over-border the default clip hides sprites in the border
	m.SetNextReg(0x15, 0x01)
	m.RunFrame()
	if got := fbAt(m, 12, 12); got != rgbOf(defaultULA[0]) {
		t.Fatalf("sprite in border without over-border: %v", got)
	}
}

func TestTilemapAndClip(t *testing.T) {
	m := New()
	idle(m)
	m.SetNextReg(0x68, 0x80) // ULA off: tile defs at $4C00 overlap the bitmap
	m.SetNextReg(0x4A, 0x03) // fallback blue
	// tile 0 transparent, tile 1: nibble = (x+y)&15 except where that is 15
	for i := 0; i < 32; i++ {
		m.Poke(0x4C00+uint16(i), 0xFF)
	}
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x += 2 {
			m.Poke(0x4C20+uint16(y*4+x/2), byte((x+y)&15)<<4|byte((x+1+y)&15))
		}
	}
	// map at $6C00, 40x32 with attributes: tile 1 at (2,1) palette offset 2, at (3,1) X mirrored
	m.Poke(0x6C00+2*(1*40+2), 1)
	m.Poke(0x6C00+2*(1*40+2)+1, 0x20)
	m.Poke(0x6C00+2*(1*40+3), 1)
	m.Poke(0x6C00+2*(1*40+3)+1, 0x08)
	m.SetNextReg(0x6B, 0x80)
	m.RunFrame()
	blue := rgbOf(rgb8to9(0x03))
	for y := 0; y < 24; y++ {
		for x := 0; x < 40; x++ {
			want := blue
			tx, ty := x&7, y&7
			if y >= 8 && y < 16 && x >= 16 && x < 24 {
				if n := (tx + ty) & 15; n != 15 {
					want = rgbOf(defaultColour(byte(0x20 | n)))
				}
			}
			if y >= 8 && y < 16 && x >= 24 && x < 32 {
				if n := (7 - tx + ty) & 15; n != 15 {
					want = rgbOf(defaultColour(byte(n)))
				}
			}
			if got := fbAt(m, x, y); got != want {
				t.Fatalf("tile (%d,%d): %v want %v", x, y, got, want)
			}
		}
	}
	// X offset 4 moves the picture 4 pixels left; clip x1=10 (window x 20) hides the left part
	m.SetNextReg(0x30, 4)
	m.SetNextReg(0x1C, 8)
	m.SetNextReg(0x1B, 10)
	m.RunFrame()
	if got := fbAt(m, 19, 8); got != blue {
		t.Fatalf("clip: %v", got)
	}
	// window x 20 + offset 4 = map x 24: first pixel of the mirrored tile (nibble 7)
	if got, want := fbAt(m, 20, 8), rgbOf(defaultColour(7)); got != want {
		t.Fatalf("scrolled tile: %v want %v", got, want)
	}
}

func TestLayerOrderAndL2Scroll(t *testing.T) {
	m := New()
	idle(m)
	// ULA: attribute (0,0) ink 0 paper 2 (red), bitmap 0 -> red paper at window 32..39
	m.Poke(0x5800, 2<<3)
	// Layer 2 256x192 in bank 9 (page 18): pixel (x,0) = x+1
	m.SetNextReg(0x12, 9)
	for x := 0; x < 256; x++ {
		m.Page(18)[x] = byte(x + 1)
	}
	m.SetNextReg(0x69, 0x80)
	// sprite 0 at window (32,32): pattern 0 all $1C
	for i := 0; i < 256; i++ {
		m.SpritePatterns()[i] = 0x1C
	}
	putSprite(m, 0, 32, 32, 0, 0x80)
	sprite, l2, ula := rgbOf(defaultColour(0x1C)), rgbOf(defaultColour(1)), rgbOf(defaultULA[2])
	for _, c := range []struct {
		order byte
		want  [3]byte
	}{{0, sprite}, {1, l2}, {2, sprite}, {3, l2}, {4, ula}, {5, ula}} {
		m.SetNextReg(0x15, 1|c.order<<2)
		m.Render()
		if got := fbAt(m, 32, 32); got != c.want {
			t.Errorf("order %d: %v want %v", c.order, got, c.want)
		}
	}
	// blend 6: L+U per channel, clamped to 7
	m.SetNextReg(0x15, 6<<2) // sprites off
	m.Render()
	lc, uc := defaultColour(2), defaultULA[2]
	want := uint16(0)
	for sh := 0; sh <= 6; sh += 3 {
		want |= uint16(min(7, int(lc>>sh&7)+int(uc>>sh&7))) << sh
	}
	if got := fbAt(m, 33, 32); got != rgbOf(want) {
		t.Errorf("blend: %v want %v", got, rgbOf(want))
	}
	// scroll: X offset 10 shows source column 10 at x=0
	m.SetNextReg(0x15, 1<<2) // LSU, sprites off
	m.SetNextReg(0x16, 10)
	m.Render()
	if got := fbAt(m, 32, 32); got != rgbOf(defaultColour(11)) {
		t.Errorf("scroll: %v", got)
	}
	// clip x1 = 5: columns 0-4 show the ULA
	m.SetNextReg(0x1C, 1)
	m.SetNextReg(0x18, 5)
	m.Render()
	if fbAt(m, 36, 32) != ula || fbAt(m, 37, 32) != rgbOf(defaultColour(16)) {
		t.Errorf("clip: %v %v", fbAt(m, 36, 32), fbAt(m, 37, 32))
	}
	// global transparency on the ULA and the fallback colour
	m.SetNextReg(0x69, 0)
	m.SetNextReg(0x14, byte(defaultULA[2]>>1))
	m.SetNextReg(0x4A, 0x1F)
	m.Render()
	if got := fbAt(m, 32, 32); got != rgbOf(rgb8to9(0x1F)) {
		t.Errorf("fallback: %v", got)
	}
}

func esxProgram(m *Machine, code []byte) {
	m.Load(0x8000, code)
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	if _, ok := m.RunUntilHalt(5); !ok {
		panic("no halt")
	}
}

func TestESXDOSRead(t *testing.T) {
	dir := t.TempDir()
	data := []byte("0123456789abcdef")
	if err := os.WriteFile(filepath.Join(dir, "data.bin"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "x"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	m := New()
	if err := m.AttachSD(dir, false); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.Load(0x9000, []byte("/data.bin\x00"))
	esxProgram(m, []byte{
		0xF3,
		0xDD, 0x21, 0x00, 0x90, 0x06, 0x01, 0x3E, '*', 0xCF, 0x9A, // LD IX,$9000; LD B,1; LD A,'*'; F_OPEN
		0x32, 0x00, 0x91, // LD ($9100),A
		0x01, 0x00, 0x00, 0x11, 0x04, 0x00, 0x2E, 0x00, 0xCF, 0x9F, // seek to 4
		0x3A, 0x00, 0x91, 0xDD, 0x21, 0x00, 0xA0, 0x01, 0x40, 0x00, 0xCF, 0x9D, // read 64 at $A000
		0xED, 0x43, 0x02, 0x91, // LD ($9102),BC
		0x3A, 0x00, 0x91, 0xDD, 0x21, 0x10, 0x91, 0xCF, 0xA1, // fstat -> $9110
		0x3A, 0x00, 0x91, 0xCF, 0x9B, // close
		0x76,
	})
	if got := m.Peek(0x9102); got != 12 {
		t.Fatalf("read count %d", got)
	}
	for i := 0; i < 12; i++ {
		if m.Peek(0xA000+uint16(i)) != data[4+i] {
			t.Fatalf("data at %d", i)
		}
	}
	if m.Peek(0x9110+7) != 16 {
		t.Fatalf("fstat size %d", m.Peek(0x9117))
	}
	if m.fs.h[0] != nil {
		t.Fatal("handle not closed")
	}
	// open with write, a missing file, and an escaping path all fail
	for _, c := range []struct {
		name string
		mode byte
		code byte
	}{{"data.bin", 0x02, esxEACCES}, {"none.bin", 0x01, esxENOENT}, {"../x", 0x01, esxEACCES}, {"a/../../x", 0x01, esxEACCES}, {"link/x", 0x01, esxEACCES}} {
		m.Load(0x9000, append([]byte(c.name), 0))
		m.CPU.Halted = false
		esxProgram(m, []byte{0xDD, 0x21, 0x00, 0x90, 0x06, c.mode, 0xCF, 0x9A, 0x32, 0x00, 0x91, 0xF5, 0xC1, 0x79, 0x32, 0x01, 0x91, 0x76})
		if m.Peek(0x9100) != c.code || m.Peek(0x9101)&1 == 0 {
			t.Errorf("%s mode %d: A=%d F=%02X, want error %d", c.name, c.mode, m.Peek(0x9100), m.Peek(0x9101), c.code)
		}
	}
}

func TestESXDOSWriteAndRate(t *testing.T) {
	dir := t.TempDir()
	m := New()
	if err := m.AttachSD(dir, true); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.Load(0x9000, []byte("out.bin\x00"))
	m.Load(0xA000, []byte("hello"))
	esxProgram(m, []byte{
		0xDD, 0x21, 0x00, 0x90, 0x06, 0x0E, 0xCF, 0x9A, // create always, write
		0xF5, 0xDD, 0x21, 0x00, 0xA0, 0x01, 0x05, 0x00, 0xCF, 0x9E, // write 5
		0xF1, 0xCF, 0x9B, 0x76,
	})
	if b, err := os.ReadFile(filepath.Join(dir, "out.bin")); err != nil || string(b) != "hello" {
		t.Fatalf("written %q %v", b, err)
	}
	// rate: 1000 bytes at 35000 B/s = 1/35 s = 100000 T at 3.5 MHz, plus 21 T and the instructions
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), make([]byte, 1000), 0o644); err != nil {
		t.Fatal(err)
	}
	prog := []byte{0xDD, 0x21, 0x00, 0x90, 0x06, 0x01, 0xCF, 0x9A, 0xDD, 0x21, 0x00, 0xA0, 0x01, 0xE8, 0x03, 0xCF, 0x9D, 0x76}
	measure := func(rate float64) int {
		m2 := New()
		if err := m2.AttachSD(dir, false); err != nil {
			t.Fatal(err)
		}
		defer m2.Close()
		m2.SetSDRate(rate)
		m2.Load(0x9000, []byte("big.bin\x00"))
		m2.Load(0x8000, prog)
		m2.CPU.SetPC(0x8000)
		n, _ := m2.RunUntilHalt(10)
		return n
	}
	if d := measure(35000) - measure(0); d != 100000 {
		t.Fatalf("rate cost %d T, want 100000", d)
	}
}

func TestLoadNEXScreenAndHandle(t *testing.T) {
	h := make([]byte, 512)
	copy(h, "NextV1.2")
	h[10] = 0x01 | 0x80 // Layer 2 256x192 screen, no palette
	h[14], h[15] = 0x00, 0x80
	h[18+2] = 1
	h[140], h[141] = 0x01, 0x00 // handle in BC
	scr := bytes.Repeat([]byte{0x42}, 49152)
	b2 := bytes.Repeat([]byte{0x76}, 0x4000)
	tail := []byte("TAIL")
	img := append(append(append(h, scr...), b2...), tail...)
	m := New()
	if err := m.LoadNEX(img); err != nil {
		t.Fatal(err)
	}
	if !m.Layer2Enabled() || m.Layer2Mode() != 0 || m.Page(2 * int(m.Regs[0x12]))[100] != 0x42 || m.Peek(0x8000) != 0x76 {
		t.Fatal("screen or bank not loaded")
	}
	hd := m.CPU.BC()
	if hd == 0 {
		t.Fatal("no handle in BC")
	}
	m.CPU.A = byte(hd)
	m.Load(0x8000, []byte{0xDD, 0x21, 0x00, 0x90, 0x01, 0x10, 0x00, 0xCF, 0x9D, 0x76})
	m.CPU.A = byte(hd)
	m.CPU.SetPC(0x8000)
	m.RunUntilHalt(2)
	if string([]byte{m.Peek(0x9000), m.Peek(0x9001), m.Peek(0x9002), m.Peek(0x9003)}) != "TAIL" || m.CPU.BC() != 4 {
		t.Fatalf("handle read: BC=%d", m.CPU.BC())
	}
	h[10] = 0x08
	if err := New().LoadNEX(append(h, make([]byte, 20000)...)); err == nil {
		t.Fatal("Timex HiRes screen accepted")
	}
}

// TestULAShadowScreen: NextReg $69 bit 6 shows bank 7 (page 14) instead of
// bank 5 (nextreg.txt $69: "Enable ULA shadow display (alias port 0x7FFD
// bit 3)"); writes through the MMU to page 14 appear on the shadow screen.
func TestULAShadowScreen(t *testing.T) {
	m := New()
	idle(m)
	m.Poke(0x5800, 2<<3) // bank 5: paper red at cell (0,0)
	m.SetNextReg(0x56, 14)
	m.Poke(0xC000+0x1800, 4<<3) // bank 7: paper green at cell (0,0)
	m.Poke(0xC000, 0x80)        // and its first pixel set (ink 0)
	m.Render()
	if got := fbAt(m, 32, 32); got != rgbOf(defaultULA[2]) {
		t.Fatalf("bank 5 shown: %v", got)
	}
	m.SetNextReg(0x69, 0x40)
	m.Render()
	if got := fbAt(m, 32, 32); got != rgbOf(defaultULA[0]) {
		t.Fatalf("shadow ink pixel: %v", got)
	}
	if got := fbAt(m, 33, 32); got != rgbOf(defaultULA[4]) {
		t.Fatalf("shadow paper: %v", got)
	}
	m.SetNextReg(0x69, 0)
	m.Render()
	if got := fbAt(m, 33, 32); got != rgbOf(defaultULA[2]) {
		t.Fatalf("back to bank 5: %v", got)
	}
}

// TestPort7FFD: the 128K paging port on the Next (zxnext.vhd, port_7ffd and
// the MMU process): bank bits to MMU6/7, MMU0/1 back to ROM, MMU2-5 kept,
// bit 3 the shadow screen (reads back as $69 bit 6), bit 5 the lock that
// NextReg $08 bit 7 clears; $1FFD and the DAC ports $xxF1/$xxF9 are not it.
func TestPort7FFD(t *testing.T) {
	m := New()
	idle(m)
	for i := 0; i < 8; i++ {
		m.SetNextReg(0x50+byte(i), 20+byte(i))
	}
	m.out(0x7FFD, 0x03)
	if got, want := m.slot, [8]byte{ROMPage, ROMPage, 22, 23, 24, 25, 6, 7}; got != want {
		t.Fatalf("slots after $7FFD=3: %v", got)
	}
	if m.Regs[0x56] != 6 || m.Regs[0x50] != ROMPage {
		t.Fatalf("MMU registers not updated: %d %d", m.Regs[0x56], m.Regs[0x50])
	}
	m.out(0x00FD, 0x01) // incomplete decode: A15 = 0, A1-0 = 01
	if m.slot[6] != 2 {
		t.Fatalf("$00FD not decoded as $7FFD: slot 6 = %d", m.slot[6])
	}
	m.out(0x1FFD, 0x04) // $1FFD pages too (paging.go), but bit 0 = 0 keeps the bank
	m.out(0x7FF1, 0x05)
	m.out(0x7FF9, 0x05)
	m.out(0xFFFD, 0x05)
	if m.slot[6] != 2 {
		t.Fatalf("a foreign port paged memory: slot 6 = %d", m.slot[6])
	}

	m.SetNextReg(0x52, 10)
	m.Poke(0x5800, 2<<3)
	m.SetNextReg(0x56, 14)
	m.Poke(0xC000+0x1800, 4<<3)
	m.out(0x7FFD, 0x08)
	if m.slot[6] != 0 {
		t.Fatalf("bank 0 not paged: slot 6 = %d", m.slot[6])
	}
	m.Render()
	if got := fbAt(m, 33, 32); got != rgbOf(defaultULA[4]) {
		t.Fatalf("shadow screen through $7FFD bit 3: %v", got)
	}
	m.sel = 0x69
	if got := m.in(0x253B); got&0x40 == 0 {
		t.Fatalf("$69 bit 6 does not read the shadow bit: %02X", got)
	}
	m.SetNextReg(0x69, 0)
	m.Render()
	if got := fbAt(m, 33, 32); got != rgbOf(defaultULA[2]) {
		t.Fatalf("$69 did not clear the shadow bit: %v", got)
	}

	m.sel = 0x08
	if m.in(0x253B)&0x80 == 0 {
		t.Fatal("$08 bit 7 reads locked before the lock")
	}
	m.out(0x7FFD, 0x25) // bank 5 and lock
	m.out(0x7FFD, 0x02)
	if m.slot[6] != 10 {
		t.Fatalf("locked port paged memory: slot 6 = %d", m.slot[6])
	}
	if m.in(0x253B)&0x80 != 0 {
		t.Fatal("$08 bit 7 reads unlocked after the lock")
	}
	m.SetNextReg(0x08, 0x80)
	m.out(0x7FFD, 0x02)
	if m.slot[6] != 4 {
		t.Fatalf("unlock through $08 bit 7: slot 6 = %d", m.slot[6])
	}
}

// TestULAScroll: NextReg $26/$27 scroll the ULA screen (nextreg.txt: X 0-255,
// Y 0-191; zxula.vhd: the column wraps mod 32 with the pixel shift, py_s =
// vc + scroll wraps at 192 for every 8-bit offset). The attribute moves with
// its byte; the border does not scroll.
func TestULAScroll(t *testing.T) {
	m := New()
	idle(m)
	for i := 0; i < 768; i++ {
		m.Poke(0x5800+uint16(i), 7<<3) // paper white, ink black
	}
	m.Poke(0x5800, 2<<3) // cell (0,0): paper red
	m.Poke(0x4000, 0x80) // pixel (0,0) set: ink black
	ink, red, white := rgbOf(defaultULA[0]), rgbOf(defaultULA[2]), rgbOf(defaultULA[7])
	check := func(name string, x, y int, want [3]byte) {
		t.Helper()
		if got := fbAt(m, 32+x, 32+y); got != want {
			t.Fatalf("%s: screen (%d,%d) = %v, want %v", name, x, y, got, want)
		}
	}
	m.Render()
	check("no scroll ink", 0, 0, ink)
	check("no scroll paper", 1, 0, red)
	check("no scroll cell (1,0)", 8, 0, white)

	m.SetNextReg(0x26, 1)
	m.Render()
	check("x=1: source x 1", 0, 0, red)
	check("x=1: source x 0 wraps to the right edge", 255, 0, ink)
	check("x=1: source cell (1,0) starts at 7", 7, 0, white)
	check("x=1: attribute follows its byte", 6, 0, red)

	m.SetNextReg(0x26, 0)
	m.SetNextReg(0x27, 1)
	m.Render()
	check("y=1: source row 0 at the bottom", 0, 191, ink)
	check("y=1: source row 1 at the top", 0, 0, red)

	m.SetNextReg(0x27, 191)
	m.Render()
	check("y=191: source row 0 on row 1", 0, 1, ink)

	m.SetNextReg(0x27, 200) // out of the documented range: py_s mod 192
	m.Render()
	check("y=200: source row 0 on row 184", 0, 184, ink)

	m.SetNextReg(0x26, 3)
	m.SetNextReg(0x27, 5)
	m.Render()
	check("x=3,y=5: source (0,0) at (253,187)", 253, 187, ink)
	if got, want := fbAt(m, 0, 0), rgbOf(m.palette[0][16+m.border]&0x1FF); got != want {
		t.Fatalf("border scrolled: %v, want %v", got, want)
	}
}

// TestInterruptResponseTime: accepting a maskable interrupt costs 13 T in
// IM 1 and 19 T in IM 2 (Zilog UM0080 "Interrupt Response"; FUSE z80.c).
// The core charges 7 T for the acknowledge; the memory accessor adds 3 T for
// each byte of the PC push and, in IM 2, of the vector read.
func TestInterruptResponseTime(t *testing.T) {
	for _, tc := range []struct {
		im   byte
		want int
	}{{1, 13}, {2, 19}} {
		m := New()
		idle(m)
		c := m.CPU
		c.IM, c.I, c.IFF1, c.IFF2 = tc.im, 0x80, 1, 1
		c.SetSP(0xFF00)
		m.raiseInt(c.Tstates / m.frameSpd)
		before := c.Tstates
		m.takeInterrupt()
		if got := c.Tstates - before; got != tc.want {
			t.Fatalf("IM %d: response %d T, want %d", tc.im, got, tc.want)
		}
		if c.IFF1 != 0 {
			t.Fatalf("IM %d: interrupt not taken", tc.im)
		}
	}
}

// TestEIDelaysInterruptByOneInstruction: EI enables interrupts after the
// instruction that follows it, so EI : RET with an interrupt already pending
// returns first and the handler sees the caller's address on the stack.
func TestEIDelaysInterruptByOneInstruction(t *testing.T) {
	m := New()
	m.Load(0x8000, []byte{0xFB, 0xC9}) // EI : RET
	m.Load(0x8100, []byte{0x18, 0xFE}) // JR $
	c := m.CPU
	c.SetPC(0x8000)
	c.SetSP(0xBFF0)
	m.Poke(0xBFF0, 0x00)
	m.Poke(0xBFF1, 0x81)
	c.IM, c.IFF1, c.IFF2 = 1, 0, 0
	m.raiseInt(c.Tstates / m.frameSpd)

	m.takeInterrupt()
	m.step() // EI
	m.takeInterrupt()
	if c.PC() != 0x8001 || c.IFF1 == 0 {
		t.Fatalf("after EI: PC %04X IFF1 %d, want 8001 with interrupts enabled and none taken", c.PC(), c.IFF1)
	}
	m.step() // RET
	if c.PC() != 0x8100 {
		t.Fatalf("after RET: PC %04X, want 8100", c.PC())
	}
	m.takeInterrupt()
	if c.PC() != 0x0038 || c.IFF1 != 0 {
		t.Fatalf("interrupt not taken after the instruction following EI: PC %04X", c.PC())
	}
	if lo, hi := m.read(c.SP()), m.read(c.SP()+1); lo != 0x00 || hi != 0x81 {
		t.Fatalf("stacked return %02X%02X, want 8100", hi, lo)
	}
}
