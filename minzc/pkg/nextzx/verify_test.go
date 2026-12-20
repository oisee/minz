package nextzx

// Checks against the ZX Spectrum Next documentation and the official FPGA
// core (see the source notes in each file). Each test pins one documented
// behaviour that the first version of this package got wrong or lacked.

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// nextRegHook records the NextReg writes made to register r.
func nextRegHook(m *Machine, r byte) *[]byte {
	var seen []byte
	m.NextReg = func(reg, v byte, _ uint64, _ int) {
		if reg == r {
			seen = append(seen, v)
		}
	}
	return &seen
}

// Mode 10 continues from the kept program counter (nextreg.txt $62,
// copper.vhd: only modes 01 and 11 reset the address).
func TestCopperMode10Resumes(t *testing.T) {
	m := New()
	idle(m)
	copperProg(m, move(0x7F, 1), wait(300, 0), move(0x7F, 2), wait(511, 63))
	seen := nextRegHook(m, 0x7F)
	m.SetNextReg(0x62, 0x40)
	m.RunFrame()
	m.SetNextReg(0x62, 0x00)
	m.SetNextReg(0x62, 0x80)
	m.RunFrame()
	if !bytes.Equal(*seen, []byte{1, 2}) || m.CopperPC() != 3 {
		t.Fatalf("mode 10 after stop: %v, pc %d", *seen, m.CopperPC())
	}
}

// A MOVE to register 0 writes nothing (copper.vhd: no write pulse when the
// register field is 0).
func TestCopperMoveToRegister0(t *testing.T) {
	m := New()
	idle(m)
	copperProg(m, move(0, 5), wait(511, 63))
	seen := nextRegHook(m, 0)
	m.SetNextReg(0x62, 0x40)
	m.RunFrame()
	if len(*seen) != 0 {
		t.Fatalf("MOVE 0,5 wrote register 0: %v", *seen)
	}
}

// NextReg $64 offsets the copper's line count: with offset 32, copper line
// 32 is display row 0 (nextreg.txt $64).
func TestCopperLineOffset(t *testing.T) {
	m := New()
	idle(m)
	m.SetNextReg(0x64, 32)
	copperProg(m, move(0x40, 16), move(0x41, 0x00), wait(32+50, 0), move(0x40, 16), move(0x41, 0xE0), wait(511, 63))
	m.SetNextReg(0x62, 0xC0)
	m.RunFrame()
	m.RunFrame()
	for _, c := range []struct {
		y   int
		red bool
	}{{32 + 49, false}, {32 + 50, true}} {
		if got := fbAt(m, 0, c.y); (got[0] == 255) != c.red {
			t.Errorf("row %d: %v, red %v", c.y, got, c.red)
		}
	}
}

// A MOVE takes 2 copper cycles at 28 MHz (copper.vhd; wiki "Copper"), so
// 900 MOVEs after a WAIT take 225 T and the change after them shows one row
// later than a change right after the WAIT.
func TestCopperMoveTime(t *testing.T) {
	prog := []uint16{move(0x40, 16), move(0x41, 0), wait(100, 0)}
	for i := 0; i < 900; i++ {
		prog = append(prog, move(0x7F, 0))
	}
	prog = append(prog, move(0x40, 16), move(0x41, 0xE0), wait(511, 63))
	m := New()
	idle(m)
	copperProg(m, prog...)
	m.SetNextReg(0x62, 0x40)
	m.RunFrame()
	if got := fbAt(m, 0, 32+100); got[0] != 0 {
		t.Fatalf("row 132 red already: %v", got)
	}
	if got := fbAt(m, 0, 32+101); got[0] != 255 {
		t.Fatalf("row 133 not red: %v", got)
	}
}

// Frame geometry from the official core (zxula_timing.vhd): T-states from
// the interrupt to the first pixel of display row 0.
func TestTimingPixel0(t *testing.T) {
	for name, want := range map[string]int{"vga50": 14368, "vga50-48k": 14342, "pentagon": 17988, "vga60": 9124, "vga60-48k": 8966, "hdmi50": 56 * 216} {
		m := New()
		if err := m.SetTiming(name); err != nil {
			t.Fatal(err)
		}
		if got := m.rowT(32); got != want {
			t.Errorf("%s: display row 0 at %d T, want %d", name, got, want)
		}
	}
}

// The line interrupt ($22/$23) fires before the line, at copper line n-1,
// display pixel 243; $22 bit 2 disables the frame interrupt (nextreg.txt,
// zxula_timing.vhd).
func TestLineInterrupt(t *testing.T) {
	m := New()
	m.SetNextReg(0x50, 20) // RAM in slot 0 for the IM 1 handler
	m.Load(0x0038, []byte{0xFB, 0xC9})
	m.Load(0x8000, []byte{0xED, 0x56, 0xFB, 0x18, 0xFE}) // IM 1; EI; JR $
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	m.SetNextReg(0x22, 0x06) // line interrupt on, ULA interrupt off
	m.SetNextReg(0x23, 10)
	var hits []int
	m.Trace = func(pc uint16) {
		if pc == 0x38 {
			hits = append(hits, m.CPU.Tstates)
		}
	}
	m.RunFrame()
	want := 14368 + 9*228 + 121
	if len(hits) != 1 || hits[0] < want || hits[0] > want+12+13 {
		t.Fatalf("line interrupt at %v, want one near %d", hits, want)
	}
}

// The interrupt is a pulse of 36 CPU cycles on 128K timing (zxnext.vhd):
// an EI 12 T after the frame start still catches it.
func TestInterruptPulse(t *testing.T) {
	m := New()
	m.SetNextReg(0x50, 20)
	m.Load(0x0038, []byte{0xC9})
	m.Load(0x8000, []byte{0xF3, 0x00, 0x00, 0xFB, 0x76}) // DI; NOP; NOP; EI; HALT
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	m.CPU.IM = 1
	taken := false
	m.Trace = func(pc uint16) {
		if pc == 0x38 {
			taken = true
		}
	}
	m.RunFrame()
	if !taken {
		t.Fatal("interrupt pulse missed")
	}
}

// NextRegs $1E/$1F read the active (copper) line.
func TestActiveLineRead(t *testing.T) {
	m := New()
	m.CPU.Tstates = 14368 + 5*228 + 10
	m.out(0x243B, 0x1F)
	if got := m.in(0x253B); got != 5 {
		t.Fatalf("active line %d, want 5", got)
	}
}

// Unified relative sprite under a rotated anchor: the relative's own mirror
// bits are swapped (each XOR its rotate bit) before the anchor's are XORed
// in (sprites.vhd spr_rel_xm / spr_rel_ym).
func TestSpriteUnifiedRotatedAnchor(t *testing.T) {
	m := New()
	idle(m)
	pat := m.SpritePatterns()
	for i := 0; i < 256; i++ {
		pat[i] = byte(i)
		pat[256+i] = 0xE3 // pattern 1: transparent
	}
	m.SetNextReg(0x15, 0x03)
	putSprite(m, 0, 100, 100, 0x02, 0xC1, 0x20) // anchor: rotate, unified, pattern 1
	putSprite(m, 1, 0, 0, 0x08, 0xC0, 0x40)     // relative: X mirror, pattern 0
	m.RunFrame()
	// own (xm=1, ym=0, rot=0) under a rotated anchor -> xm 0, ym 1, rot 1
	tx, ty := patternXY(0, 0, 16, false, true, true)
	if got, want := fbAt(m, 100, 100), rgbOf(defaultColour(byte(ty*16+tx))); got != want {
		t.Fatalf("relative pixel: %v want %v (pattern %d,%d)", got, want, tx, ty)
	}
}

// Relative pattern numbers add as 7-bit N5-N0:N6 values, so 4-bit halves
// carry into the next slot (sprites.vhd spr_rel_pattern).
func TestSpriteRelativePatternN6(t *testing.T) {
	m := New()
	idle(m)
	pat := m.SpritePatterns()
	for i := 0; i < 128; i++ {
		pat[0x80+i] = 0x11  // slot 0 upper half: nibble 1
		pat[0x100+i] = 0x22 // slot 1 lower half: nibble 2
	}
	m.SetNextReg(0x15, 0x03)
	putSprite(m, 0, 10, 100, 0x00, 0xC0, 0xC0) // anchor: 4-bit, N=0, N6=1 (0x80 half)
	putSprite(m, 1, 100, 0, 0x00, 0xC0, 0x61)  // relative: N6=1, pattern relative -> N=1, N6=0
	m.RunFrame()
	if got, want := fbAt(m, 110, 100), rgbOf(defaultColour(2)); got != want {
		t.Fatalf("relative 4-bit pattern: %v want %v", got, want)
	}
}

// The sprite engine has LineT*8 cycles per line: 1 start, 1 per sprite
// number, 17 per x1 sprite on the line (sprites.vhd state machine). With 128
// overlapping sprites on 128K timing sprite 101 is the last to draw a pixel.
func TestSpriteLineBudget(t *testing.T) {
	m := New()
	idle(m)
	for i := 0; i < 256; i++ {
		m.SpritePatterns()[i] = 1
	}
	m.SetNextReg(0x15, 0x03)
	for i := 0; i < 128; i++ {
		putSprite(m, i, 100, 100, byte(i&15)<<4, 0x80)
	}
	m.spriteStatus()
	m.RunFrame()
	if m.spriteStatus()&2 == 0 {
		t.Fatal("overtime not flagged")
	}
	if got, want := fbAt(m, 100, 100), rgbOf(defaultColour(byte(101&15)<<4|1)); got != want {
		t.Fatalf("leftmost pixel %v want sprite 101's %v", got, want)
	}
}

// Collisions are detected in the line buffer, before the clip window
// (sprites.vhd: the clip only gates the output).
func TestSpriteCollisionOutsideClip(t *testing.T) {
	m := New()
	idle(m)
	for i := 0; i < 256; i++ {
		m.SpritePatterns()[i] = 1
	}
	m.SetNextReg(0x15, 0x01) // no over-border: the border is clipped
	putSprite(m, 0, 0, 0, 0, 0x80)
	putSprite(m, 1, 4, 4, 0, 0x80)
	m.spriteStatus()
	m.RunFrame()
	if m.spriteStatus()&1 == 0 {
		t.Fatal("collision in the clipped border not flagged")
	}
}

// NextRegs $34-$39 / $75-$79 write sprite attributes (nextreg.txt).
func TestSpriteAttributeMirror(t *testing.T) {
	m := New()
	m.SetNextReg(0x34, 5)
	for i, v := range []byte{1, 2, 3, 0xC4, 5} {
		m.SetNextReg(byte(0x35+i), v)
	}
	m.SetNextReg(0x75, 9) // sprite 5 byte 0, then sprite 6
	m.SetNextReg(0x76, 7) // sprite 6 byte 1
	if m.SpriteAttr(5) != [5]byte{9, 2, 3, 0xC4, 5} || m.SpriteAttr(6)[1] != 7 {
		t.Fatalf("mirror: %v %v", m.SpriteAttr(5), m.SpriteAttr(6))
	}
}

// Uploading four attribute bytes leaves byte 4 as it was (sprites.vhd
// writes only the bytes sent; rendering ignores byte 4 when byte 3 bit 6 is
// clear).
func TestSpriteByte4Kept(t *testing.T) {
	m := New()
	putSprite(m, 2, 1, 2, 3, 0x40, 0x55)
	putSprite(m, 2, 1, 2, 3, 0x00)
	if a := m.SpriteAttr(2); a[4] != 0x55 {
		t.Fatalf("byte 4 = %02X", a[4])
	}
}

// Order 6 shows only the blend of Layer 2 with the ULA: where Layer 2 is
// transparent the plain ULA does not show (zxnext.vhd mixer, $68 bits 6-5
// = 00: the tilemap is the only top/bottom layer).
func TestBlendWithoutLayer2(t *testing.T) {
	m := New()
	idle(m)
	m.Poke(0x5800, 2<<3) // red paper at (0,0)
	m.SetNextReg(0x4A, 0x03)
	m.SetNextReg(0x15, 6<<2)
	m.Render()
	if got, want := fbAt(m, 32, 32), rgbOf(rgb8to9(0x03)); got != want {
		t.Fatalf("order 6, no Layer 2: %v want fallback %v", got, want)
	}
	// with $68 bits 6-5 = 01 (no blending) the ULA is the bottom layer
	m.SetNextReg(0x68, 0x20)
	m.Render()
	if got, want := fbAt(m, 32, 32), rgbOf(defaultULA[2]); got != want {
		t.Fatalf("order 6, blend none: %v want ULA %v", got, want)
	}
}

// In U-over-S orders a ULA border pixel goes under an opaque sprite when the
// tilemap is transparent (zxnext.vhd, orders 011/100/101).
func TestBorderUnderSprite(t *testing.T) {
	m := New()
	idle(m)
	for i := 0; i < 256; i++ {
		m.SpritePatterns()[i] = 0x1C
	}
	putSprite(m, 0, 0, 0, 0, 0x80)
	m.SetNextReg(0x15, 0x03|4<<2) // USL, sprites over the border
	m.Render()
	if got, want := fbAt(m, 2, 2), rgbOf(defaultColour(0x1C)); got != want {
		t.Fatalf("border over sprite: %v want sprite %v", got, want)
	}
}

// $68 bit 0: stencil mode ANDs the ULA and tilemap colours.
func TestStencilMode(t *testing.T) {
	m := New()
	idle(m)
	m.Poke(0x5800, 7<<3) // white paper at (0,0)
	for i := 0; i < 32; i++ {
		m.Poke(0x4C00+uint16(32+i), 0x11) // tile 1 all nibble 1
	}
	m.Poke(0x6C00+2*(4*40+4), 1) // map cell (4,4) = window (32,32)
	m.SetNextReg(0x6B, 0x81)
	m.SetNextReg(0x68, 0x01)
	m.Render()
	want := defaultULA[7] & defaultColour(1)
	if got := fbAt(m, 32, 32); got != rgbOf(want) {
		t.Fatalf("stencil: %v want %v", got, rgbOf(want))
	}
}

// Reset values from nextreg.txt: fallback colour $4A = $E3.
func TestResetFallback(t *testing.T) {
	m := New()
	m.SetNextReg(0x68, 0x80) // ULA off: everything transparent
	m.Render()
	if got, want := fbAt(m, 100, 100), rgbOf(rgb8to9(0xE3)); got != want {
		t.Fatalf("fallback after reset: %v want %v", got, want)
	}
}

// A write to $41 or $43 returns $44 to its first byte (nextreg.txt $44).
func TestPalette44Reset(t *testing.T) {
	m := New()
	m.SetNextReg(0x40, 5)
	m.SetNextReg(0x44, 0xFF) // first byte, then abandoned
	m.SetNextReg(0x43, 0x00)
	m.SetNextReg(0x44, 0x1C)
	m.SetNextReg(0x44, 0x01)
	if got := m.Palette(0, 5); got != 0x1C<<1|1 {
		t.Fatalf("entry 5 = %03X", got)
	}
}

// In 512-tile mode the tile is below the ULA unless $6B bit 0 (tilemap.vhd
// pixel_below = (attr0 or mode_512) and not on_top).
func TestTilemap512Below(t *testing.T) {
	m := New()
	idle(m)
	m.Poke(0x5800, 2<<3) // red paper at (0,0)
	for i := 0; i < 32; i++ {
		m.Poke(0x4C00+uint16(i), 0x11) // tile 0 nibble 1
	}
	m.SetNextReg(0x6B, 0x82) // enabled, 512-tile mode; map is zero: tile 0, attribute 0
	m.Render()
	if got, want := fbAt(m, 32, 32), rgbOf(defaultULA[2]); got != want {
		t.Fatalf("512 mode: %v want ULA %v", got, want)
	}
	m.SetNextReg(0x6B, 0x83)
	m.Render()
	if got, want := fbAt(m, 32, 32), rgbOf(defaultColour(1)); got != want {
		t.Fatalf("512 mode on top: %v want tile %v", got, want)
	}
}

// Bank 7 tilemap addresses wrap at 8 KB (nextreg.txt $6E/$6F).
func TestTilemapBank7Wrap(t *testing.T) {
	m := New()
	idle(m)
	m.SetNextReg(0x68, 0x80)
	for i := 0; i < 32; i++ {
		m.Page(14)[0x1F00+i] = 0x22 // what an 8 KB wrap reads
		m.Page(15)[0x1F00+i] = 0x33
	}
	m.SetNextReg(0x6F, 0x80|0x3F)
	m.SetNextReg(0x6B, 0x80)
	m.Render()
	if got, want := fbAt(m, 0, 0), rgbOf(defaultColour(2)); got != want {
		t.Fatalf("bank 7 tile: %v want %v", got, want)
	}
}

// esxDOS calls as NextZXOS_and_esxDOS_APIs.pdf describes them.
func TestESXDOSAPIDetails(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.bin"), []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := New()
	if err := m.AttachSD(dir, false); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.Load(0x9000, []byte("f.bin\x00"))
	m.Load(0x9010, []byte("d\x00"))
	esxProgram(m, []byte{
		0xAF, 0xCF, 0x89, 0x32, 0x00, 0x91, // XOR A; M_GETSETDRV; LD ($9100),A
		0xDD, 0x21, 0x00, 0x90, 0x06, 0x01, 0xCF, 0x9A, 0x32, 0x01, 0x91, // open f.bin
		// seek: BCDE = 100 forward of the end, IXL = 0 (set), L = 1 ignored
		0xDD, 0x21, 0x00, 0x00, 0x01, 0x00, 0x00, 0x11, 0x64, 0x00, 0x2E, 0x01, 0xCF, 0x9F,
		0xED, 0x53, 0x02, 0x91, // LD ($9102),DE
		0x3A, 0x01, 0x91, 0xDD, 0x21, 0x00, 0x00, 0x11, 0x03, 0x00, 0x01, 0x00, 0x00, 0xCF, 0x9F, // seek to 3
		0x3A, 0x01, 0x91, 0xDD, 0x21, 0x00, 0xA0, 0x01, 0x04, 0x00, 0xCF, 0x9D, // read 4
		0xED, 0x53, 0x04, 0x91, // LD ($9104),DE
		0x3A, 0x01, 0x91, 0xDD, 0x21, 0x20, 0x91, 0xCF, 0xA1, // fstat -> $9120
		0x3A, 0x01, 0x91, 0xCF, 0x9B, 0x32, 0x06, 0x91, // close; A -> $9106
		0xDD, 0x21, 0x10, 0x90, 0x06, 0x01, 0xCF, 0x9A, 0x32, 0x07, 0x91, // open directory
		0xCF, 0xFE, 0x32, 0x08, 0x91, // unknown call
		0x76,
	})
	checks := []struct {
		name string
		addr uint16
		want byte
	}{
		{"default drive", 0x9100, 2 << 3},
		{"seek clamped to size", 0x9102, 10},
		{"DE after read", 0x9104, 4},
		{"fstat +1", 0x9121, 0x81},
		{"A after close", 0x9106, 0},
		{"open directory", 0x9107, 16},
		{"unknown call", 0x9108, 22},
	}
	for _, c := range checks {
		if got := m.Peek(c.addr); got != c.want {
			t.Errorf("%s: %d want %d", c.name, got, c.want)
		}
	}
	if string([]byte{m.Peek(0xA000), m.Peek(0xA003)}) != "36" {
		t.Errorf("read after seek: %q", []byte{m.Peek(0xA000), m.Peek(0xA003)})
	}
}

func nexHeader(ver string) []byte {
	h := make([]byte, 512)
	copy(h, "Next"+ver)
	h[14], h[15] = 0x00, 0x80
	h[18+2] = 1
	return h
}

// NEX loading as nexload.asm does it: Layer 2 screens in banks 9..,
// registers reset with the CPU at 28 MHz; V1.3 "flags 2" screens and
// copper block; byte 144 only in V1.3.
func TestLoadNEXOfficialLoader(t *testing.T) {
	bank := bytes.Repeat([]byte{0x76}, 0x4000)
	h := nexHeader("V1.2")
	h[10] = 0x01 | 0x80
	img := append(append(append([]byte{}, h...), bytes.Repeat([]byte{0x42}, 49152)...), bank...)
	m := New()
	if err := m.LoadNEX(img); err != nil {
		t.Fatal(err)
	}
	if m.Page(18)[0] != 0x42 || m.Regs[0x12] != 9 || m.Speed() != 8 || m.Peek(0x8000) != 0x76 {
		t.Fatalf("L2 screen page 18 %02X, $12 %d, speed %d", m.Page(18)[0], m.Regs[0x12], m.Speed())
	}
	// V1.3: flags 2 = 320x256 with palette offset 5, then a copper block
	h = nexHeader("V1.3")
	h[10], h[152], h[138], h[153] = 0x40|0x80, 1, 5, 1
	cop := make([]byte, 2048)
	cop[0], cop[1] = 0x7F, 0x99 // MOVE $7F,$99
	cop[2], cop[3] = 0xFF, 0xFF
	img = append(append(append(append([]byte{}, h...), bytes.Repeat([]byte{0x24}, 81920)...), cop...), bank...)
	m = New()
	if err := m.LoadNEX(img); err != nil {
		t.Fatal(err)
	}
	if m.Layer2Mode() != 1 || m.Regs[0x70]&15 != 5 || m.Page(18 + 9)[0] != 0x24 || m.Regs[0x7F] != 0x99 || m.Peek(0x8000) != 0x76 {
		t.Fatalf("V1.3 screen: mode %d $70 %02X page27 %02X $7F %02X bank2 %02X", m.Layer2Mode(), m.Regs[0x70], m.Page(27)[0], m.Regs[0x7F], m.Peek(0x8000))
	}
	// V1.2 ignores byte 144
	h = nexHeader("V1.2")
	h[144] = 0x10
	img = append(append([]byte{}, h...), bank...)
	m = New()
	if err := m.LoadNEX(img); err != nil || m.Peek(0x8000) != 0x76 {
		t.Fatalf("V1.2 with byte 144: %v %02X", err, m.Peek(0x8000))
	}
}

// With CPUReadWait28, at 28 MHz every memory read gets a wait state, data
// reads of the Z80N copy instructions included; without it (the default,
// as measured on hardware) LDIX takes its nominal 16 T.
func TestZ80NDataReadWait(t *testing.T) {
	for _, c := range []struct {
		wait bool
		want int
	}{{false, 16}, {true, 16 + 2 + 1}} {
		m := New()
		m.CPUReadWait28 = c.wait
		m.SetNextReg(0x07, 3)
		m.Load(0x8000, []byte{0xED, 0xA4}) // LDIX
		m.CPU.SetPC(0x8000)
		m.CPU.SetHL(0x9000)
		m.CPU.SetDE(0xA000)
		m.CPU.SetBC(5)
		m.CPU.Tstates = 0
		m.step()
		if m.CPU.Tstates != c.want {
			t.Fatalf("LDIX at 28 MHz, wait %v: %d T, want %d", c.wait, m.CPU.Tstates, c.want)
		}
	}
}

// Port $123B maps Layer 2 into the bottom 16 KB for writes (ports.txt).
func TestLayer2WriteMapping(t *testing.T) {
	m := New()
	m.SetNextReg(0x12, 9)
	m.out(0x123B, 0x40|0x01) // second third, write mapping
	m.Poke(0x0010, 0x77)
	if m.Page(20)[0x10] != 0x77 {
		t.Fatalf("mapped write: page 20 = %02X", m.Page(20)[0x10])
	}
	m.out(0x123B, 0x10|1) // bank offset 1
	m.Poke(0x2000, 0x66)
	if m.Page(23)[0] != 0x66 {
		t.Fatal("bank offset not applied")
	}
	m.out(0x123B, 0x00)
	m.Poke(0x0010, 0x55)
	if m.Page(20)[0x10] != 0x77 {
		t.Fatal("write went to Layer 2 with mapping off")
	}
}

// TestLineInterruptRearm: a handler that moves the line value ($23) further
// down gets another line interrupt in the same frame, as the core compares
// the line counter with $23 continuously (zxula_timing.vhd); a value whose
// line has already passed does not fire until the next frame.
func TestLineInterruptRearm(t *testing.T) {
	m := New()
	m.SetNextReg(0x50, 20) // RAM in slot 0 for the IM 1 handler
	m.Load(0x0038, []byte{
		0xF5,             // PUSH AF
		0x3A, 0x00, 0x90, // LD A,($9000)
		0xC6, 64, // ADD A,64
		0x32, 0x00, 0x90, // LD ($9000),A
		0xED, 0x92, 0x23, // NEXTREG $23,A
		0xF1, 0xFB, 0xC9, // POP AF; EI; RET
	})
	m.Load(0x8000, []byte{0xED, 0x56, 0xFB, 0x18, 0xFE}) // IM 1; EI; JR $
	m.Load(0x9000, []byte{10})
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	m.SetNextReg(0x22, 0x06) // line interrupt on, ULA interrupt off
	m.SetNextReg(0x23, 10)
	var hits []int
	m.Trace = func(pc uint16) {
		if pc == 0x38 {
			hits = append(hits, m.CPU.Tstates)
		}
	}
	m.RunFrame()
	// Lines 10, 74, 138 and 202; then the 8-bit sum wraps to 266 & 255 = 10,
	// a line already passed, so nothing more fires in this frame.
	if len(hits) != 4 {
		t.Fatalf("got %d line interrupts at %v, want 4", len(hits), hits)
	}
	first := 14368 + 9*228 + 121
	check := func(frame int) {
		t.Helper()
		for i, h := range hits {
			want := first + i*64*228
			if h < want || h > want+12+13 {
				t.Fatalf("frame %d: interrupt %d at %d, want near %d (all: %v)", frame, i, h, want, hits)
			}
		}
	}
	check(0)
	hits = nil
	m.RunFrame() // $23 = 10 again: the same four lines
	if len(hits) != 4 {
		t.Fatalf("next frame: %v, want 4 interrupts", hits)
	}
	check(1)
}
