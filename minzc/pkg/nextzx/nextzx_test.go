package nextzx

import (
	"bytes"
	"testing"
)

// run loads code at $8000 (slot 4 = page 4), runs until HALT with DI, at most frames.
func run(t *testing.T, m *Machine, code []byte, frames int) {
	t.Helper()
	m.Load(0x8000, code)
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	for i := 0; i < frames && !(m.CPU.Halted && m.CPU.IFF1 == 0); i++ {
		m.RunFrame()
	}
	if !m.CPU.Halted {
		t.Fatalf("program did not halt; PC=%04X", m.CPU.PC())
	}
}

func TestMMUAndNextRegPorts(t *testing.T) {
	m := New()
	run(t, m, []byte{
		0xF3,                 // DI
		0xED, 0x91, 0x52, 20, // NEXTREG $52,20
		0x3E, 0x5A, 0x32, 0x00, 0x40, // LD A,$5A; LD ($4000),A
		0x01, 0x3B, 0x24, 0x3E, 0x53, 0xED, 0x79, // LD BC,$243B; LD A,$53; OUT (C),A
		0x06, 0x25, 0x3E, 21, 0xED, 0x79, // LD B,$25; LD A,21; OUT (C),A  (MMU3 = 21 via $253B)
		0x3E, 0xA5, 0x32, 0x01, 0x60, // LD A,$A5; LD ($6001),A
		0x76, // HALT
	}, 2)
	if m.Page(20)[0] != 0x5A || m.Page(21)[1] != 0xA5 {
		t.Fatalf("pages: %02X %02X", m.Page(20)[0], m.Page(21)[1])
	}
	if m.Slot(2) != 20 || m.Slot(3) != 21 || m.Regs[0x52] != 20 {
		t.Fatal("slots")
	}
	// ROM slots ignore writes
	m.Poke(0x0000, 1)
	if m.Peek(0x0000) != 0xFF {
		t.Fatal("ROM write")
	}
}

func TestSpeedAndWaitStates(t *testing.T) {
	for _, c := range []struct {
		speed byte
		wait  bool // CPUReadWait28
		nopT  int
	}{{0, false, 4}, {1, false, 4}, {2, false, 4}, {3, false, 4}, {0, true, 4}, {3, true, 5}} {
		m := New()
		m.CPUReadWait28 = c.wait
		m.SetNextReg(0x07, c.speed)
		m.Load(0x8000, []byte{0, 0, 0, 0})
		m.CPU.SetPC(0x8000)
		t0 := m.CPU.Tstates
		for i := 0; i < 4; i++ {
			m.step()
		}
		if got := m.CPU.Tstates - t0; got != 4*c.nopT {
			t.Errorf("speed %d wait %v: 4 NOPs %d T, want %d", c.speed, c.wait, got, 4*c.nopT)
		}
		if m.FrameT() != FrameT35<<c.speed {
			t.Errorf("speed %d: frame %d", c.speed, m.FrameT())
		}
	}
	// with CPUReadWait28 a Z80N instruction pays the wait on its fetches
	// and operands at 28 MHz; without it, its nominal 20 T
	for _, c := range []struct {
		wait bool
		want int
	}{{false, 20}, {true, 24}} {
		m := New()
		m.CPUReadWait28 = c.wait
		m.SetNextReg(0x07, 3)
		m.Load(0x8000, []byte{0xED, 0x91, 0x7F, 0x00}) // NEXTREG $7F,0
		m.CPU.SetPC(0x8000)
		t0 := m.CPU.Tstates
		m.step()
		if m.CPU.Tstates-t0 != c.want {
			t.Fatalf("NEXTREG at 28 MHz, wait %v: %d T, want %d", c.wait, m.CPU.Tstates-t0, c.want)
		}
	}
}

func TestLayer2320x256AndPalette(t *testing.T) {
	m := New()
	m.SetNextReg(0x70, 0x10) // 320x256
	m.SetNextReg(0x12, 9)    // displayed from bank 9 = page 18
	m.SetNextReg(0x43, 0x10) // write the first Layer 2 palette
	m.SetNextReg(0x40, 0x40)
	m.SetNextReg(0x41, 0xFC) // index $40 = yellow (RRRGGG00)
	m.SetNextReg(0x69, 0x80) // Layer 2 on
	// pixel (x=33, y=7): column-major, x*256+y -> page 18 + 33*256/8192 = 19, offset 256+7
	m.Page(19)[256+7] = 0x40
	m.Page(18)[0] = 0xE3 // transparent: the ULA shows through
	m.render()
	fb := m.Framebuffer()
	o := (7*ScreenW + 33) * 4
	if fb[o] != 255 || fb[o+1] != 255 || fb[o+2] != 0 {
		t.Fatalf("pixel colour %v", fb[o:o+3])
	}
	// (0,0) transparent -> border (black at reset)
	if fb[0] != 0 || fb[1] != 0 || fb[2] != 0 {
		t.Fatalf("transparent pixel %v", fb[0:3])
	}
	// 9-bit write through $44
	m.SetNextReg(0x40, 0x41)
	m.SetNextReg(0x44, 0x00)
	m.SetNextReg(0x44, 0x01)
	if m.Palette(1, 0x41) != 1 {
		t.Fatalf("$44 colour %03X", m.Palette(1, 0x41))
	}
}

func TestTurboSoundSelect(t *testing.T) {
	m := New()
	m.CapturePSG()
	run(t, m, []byte{
		0xF3,
		0x01, 0xFD, 0xFF, 0x3E, 0xFE, 0xED, 0x79, // LD BC,$FFFD; LD A,$FE; OUT (C),A  -> AY2
		0x3E, 0x08, 0xED, 0x79, // register 8
		0x06, 0xBF, 0x3E, 0x0D, 0xED, 0x79, // LD B,$BF; LD A,13; OUT (C),A
		0x06, 0xFF, 0x3E, 0xFD, 0xED, 0x79, // select AY3
		0x3E, 0x09, 0xED, 0x79,
		0x06, 0xBF, 0x3E, 0x07, 0xED, 0x79,
		0x76,
	}, 2)
	if m.AY[1].ReadRegister(8) != 13 || m.AY[2].ReadRegister(9) != 7 || m.AY[0].ReadRegister(8) != 0 {
		t.Fatalf("AY regs %d %d %d", m.AY[0].ReadRegister(8), m.AY[1].ReadRegister(8), m.AY[2].ReadRegister(9))
	}
	m.RunFrame()
	if p := m.PSG(1); len(p) < 16 || !bytes.HasPrefix(p, []byte("PSG\x1a")) {
		t.Fatalf("psg capture %v", p)
	}
}

func TestLoadNEX(t *testing.T) {
	h := make([]byte, 512)
	copy(h, "NextV1.2")
	h[9] = 2
	h[12], h[13] = 0x00, 0xC0 // SP $C000
	h[14], h[15] = 0x00, 0x80 // PC $8000
	h[18+5], h[18+2] = 1, 1
	h[139] = 0
	b5 := bytes.Repeat([]byte{0x55}, 0x4000)
	b2 := bytes.Repeat([]byte{0x22}, 0x4000)
	b2[0] = 0x76 // HALT at $8000
	img := append(append(h, b5...), b2...)
	m := New()
	if err := m.LoadNEX(img); err != nil {
		t.Fatal(err)
	}
	if m.Peek(0x4000) != 0x55 || m.Peek(0x8000) != 0x76 || m.CPU.PC() != 0x8000 || m.CPU.SP() != 0xC000 {
		t.Fatalf("nex load: %02X %02X PC %04X SP %04X", m.Peek(0x4000), m.Peek(0x8000), m.CPU.PC(), m.CPU.SP())
	}
	if err := m.LoadNEX(img[:600]); err == nil {
		t.Fatal("truncated nex accepted")
	}
}

func TestFrameInterruptIM1(t *testing.T) {
	m := New()
	// ROM page 255 is $FF: put RAM in slot 0 with a counter at $0038
	m.SetNextReg(0x50, 30)
	m.Load(0x0038, []byte{0x21, 0x00, 0x90, 0x34, 0xFB, 0xC9}) // LD HL,$9000; INC (HL); EI; RET
	m.Load(0x8000, []byte{0xED, 0x56, 0xFB, 0x18, 0xFE})       // IM 1; EI; JR $
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	for i := 0; i < 10; i++ {
		m.RunFrame()
	}
	if n := m.Peek(0x9000); n < 9 || n > 10 {
		t.Fatalf("interrupts in 10 frames: %d", n)
	}
}

func TestRunUntilHalt(t *testing.T) {
	prog := []byte{0x06, 10, 0x10, 0xFE, 0xF3, 0x76} // LD B,10; DJNZ $; DI; HALT
	for _, c := range []struct {
		speed byte
		wait  bool // CPUReadWait28
		want  int
	}{{0, false, 7 + 9*13 + 8 + 4}, {3, false, 7 + 9*13 + 8 + 4}, {3, true, 9 + 9*15 + 10 + 5}} {
		m := New()
		m.CPUReadWait28 = c.wait
		m.SetNextReg(0x07, c.speed)
		m.Load(0x8000, prog)
		m.CPU.SetPC(0x8000)
		got, ok := m.RunUntilHalt(5)
		if !ok || got != c.want {
			t.Errorf("speed %d wait %v: %d T (halted %v), want %d", c.speed, c.wait, got, ok, c.want)
		}
	}
}
