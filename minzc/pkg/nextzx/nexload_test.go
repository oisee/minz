package nextzx

import "testing"

// minimalNEX is a minimal V1.2 header starting at $8000 with bank 2 present.
func minimalNEX() []byte {
	h := make([]byte, 512)
	copy(h, "NextV1.2")
	h[11] = 3 // border
	h[14], h[15] = 0x00, 0x80
	h[18+2] = 1
	return h
}

// The register reset of nexload.asm (lines 326-407) ends with the sprite
// palette selected for writing: $43 = $20, index 0 after the 256 writes,
// $42 = 15. A $41 write then lands in the first sprite palette, as on the
// machine. Without a loading screen the border is 0 (line 319), not the
// header's.
func TestLoadNEXPaletteStateAfterReset(t *testing.T) {
	m := New()
	if err := m.LoadNEX(append(minimalNEX(), make([]byte, 0x4000)...)); err != nil {
		t.Fatal(err)
	}
	if m.Regs[0x43] != 0x20 || m.Regs[0x42] != 15 || m.palIdx != 0 || m.Regs[0x07] != 3 {
		t.Fatalf("$43 %02X $42 %02X index %d $07 %d, want $20 15 0 3", m.Regs[0x43], m.Regs[0x42], m.palIdx, m.Regs[0x07])
	}
	if m.border != 0 {
		t.Errorf("border %d without a loading screen, want 0", m.border)
	}
	if m.Regs[0x08]&0xEF != 0xCE || m.Regs[0x06]&0x18 != 0x08 {
		t.Errorf("$06 %02X $08 %02X", m.Regs[0x06], m.Regs[0x08])
	}
	ula := m.palette[0][5]
	m.SetNextReg(0x41, 0x1C)
	if m.palette[2][0] != rgb8to9(0x1C) || m.palette[0][5] != ula || m.palette[1][0] != defaultColour(0) {
		t.Errorf("$41 after the loader: sprite %03X, want %03X; ULA or Layer 2 changed", m.palette[2][0], rgb8to9(0x1C))
	}
	if m.palette[0][0x18] != rgb8to9(nexLoaderULA[8]) {
		t.Errorf("ULA entry $18 %03X: the reset palette overwrites the preamble's $E3", m.palette[0][0x18])
	}
}

// With byte 134 set the reset is skipped, but loadbig still runs (lines
// 249-284): 14 MHz, $42 = 15, $43 = 0, ULA entry $18 = $E3 with the index
// left at $19, Layer 2 off, $15 = 1.
func TestLoadNEXPreserveRegisters(t *testing.T) {
	m := New()
	m.SetNextReg(0x43, 0x30)
	m.SetNextReg(0x15, 0x08)
	m.out(0x123B, 2)
	h := minimalNEX()
	h[134] = 1
	if err := m.LoadNEX(append(h, make([]byte, 0x4000)...)); err != nil {
		t.Fatal(err)
	}
	if m.Regs[0x43] != 0 || m.Regs[0x42] != 15 || m.palIdx != 0x19 || m.Regs[0x07] != 2 {
		t.Fatalf("$43 %02X $42 %02X index %02X $07 %d, want 0 15 $19 2", m.Regs[0x43], m.Regs[0x42], m.palIdx, m.Regs[0x07])
	}
	if m.palette[0][0x18] != rgb8to9(0xE3) || m.Layer2Enabled() || m.Regs[0x15] != 1 {
		t.Errorf("entry $18 %03X, layer 2 %v, $15 %02X", m.palette[0][0x18], m.Layer2Enabled(), m.Regs[0x15])
	}
}

// A LoRes loading screen (byte 10 bit 2): the palette goes to the first ULA
// palette with ULANext on ($43 = $01, line 430), the 12288 bytes to $4000
// and $6000, and the loader leaves $15 = $81, port $FF = 3, Layer 2 off and
// the header's border.
func TestLoadNEXLoResScreen(t *testing.T) {
	h := minimalNEX()
	h[10] = 0x04
	pal := make([]byte, 512)
	pal[2*0x5A], pal[2*0x5A+1] = 0x1C, 1 // entry $5A = RRRGGGBB $1C, blue LSB 1
	scr := make([]byte, 12288)
	scr[0] = 0x5A    // $4000: row 0, column 0
	scr[6144] = 0x77 // $6000: row 48, column 0
	img := append(append(append(h, pal...), scr...), make([]byte, 0x4000)...)
	m := New()
	if err := m.LoadNEX(img); err != nil {
		t.Fatal(err)
	}
	if m.Regs[0x43] != 0x01 || m.Regs[0x15] != 0x81 || m.portFF != 3 || m.Layer2Enabled() || m.border != 3 {
		t.Fatalf("$43 %02X $15 %02X port $FF %d layer 2 %v border %d", m.Regs[0x43], m.Regs[0x15], m.portFF, m.Layer2Enabled(), m.border)
	}
	if m.palette[0][0x5A] != 0x1C<<1|1 || m.pages[10][0] != 0x5A || m.pages[11][0] != 0x77 {
		t.Fatalf("palette %03X, $4000 %02X, $6000 %02X", m.palette[0][0x5A], m.pages[10][0], m.pages[11][0])
	}
	m.Render()
	if got, want := screenAt(m, 0, 0), rgbOf(0x1C<<1|1); got != want {
		t.Errorf("LoRes pixel %v, want %v", got, want)
	}
}
