package spectrum

import "testing"

// runCode loads code at $8000 on a Pentagon 128 and runs it to HALT (DI).
func runCode(t *testing.T, m *Machine, code []byte) {
	t.Helper()
	for i, b := range code {
		m.Memory.Write(0x8000+uint16(i), b, false)
	}
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xFF00)
	m.CPU.SetIFF1(false)
	m.CPU.SetIFF2(false)
	for i := 0; i < 5 && !m.CPU.Halted(); i++ {
		m.RunFrame()
	}
	if !m.CPU.Halted() {
		t.Fatal("code did not reach HALT")
	}
}

// out emits LD BC,port / LD A,val / OUT (C),A.
func out(port uint16, val byte) []byte {
	return []byte{0x01, byte(port), byte(port >> 8), 0x3E, val, 0xED, 0x79}
}

func TestTurboSoundSelectsChips(t *testing.T) {
	m, err := NewPentagon128(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.EnableTurboSound(); err != nil {
		t.Fatal(err)
	}
	var code []byte
	code = append(code, out(0xFFFD, 0x00)...) // chip 0 is selected after reset
	code = append(code, out(0xBFFD, 0x11)...) // chip 0 R0 = $11
	code = append(code, out(0xFFFD, 0xFE)...) // select chip 1
	code = append(code, out(0xFFFD, 0x00)...)
	code = append(code, out(0xBFFD, 0x22)...) // chip 1 R0 = $22
	code = append(code, out(0xFFFD, 0x08)...)
	code = append(code, out(0xBFFD, 0x0F)...) // chip 1 R8 = $0F
	code = append(code, out(0xFFFD, 0xFF)...) // back to chip 0
	code = append(code, out(0xFFFD, 0x01)...)
	code = append(code, out(0xBFFD, 0x03)...) // chip 0 R1 = $03
	// read back chip 0 R1 into (9000), then chip 1 R8 into (9001)
	code = append(code, 0x01, 0xFD, 0xFF, 0xED, 0x78, 0x32, 0x00, 0x90) // IN A,(C); LD (9000),A
	code = append(code, out(0xFFFD, 0xFE)...)
	code = append(code, out(0xFFFD, 0x08)...)
	code = append(code, 0xED, 0x78, 0x32, 0x01, 0x90, 0x76)
	runCode(t, m, code)
	if g := m.AY.ReadRegister(0); g != 0x11 {
		t.Errorf("chip 0 R0 = %02X, want 11", g)
	}
	if g := m.AY.ReadRegister(1); g != 0x03 {
		t.Errorf("chip 0 R1 = %02X, want 03", g)
	}
	if g := m.AY2.ReadRegister(0); g != 0x22 {
		t.Errorf("chip 1 R0 = %02X, want 22", g)
	}
	if g := m.AY.ReadRegister(8); g != 0 {
		t.Errorf("chip 0 R8 = %02X, want 00 (write went to chip 1)", g)
	}
	if a, b := m.Memory.Read(0x9000), m.Memory.Read(0x9001); a != 0x03 || b != 0x0F {
		t.Errorf("read back %02X %02X, want 03 0F", a, b)
	}
}

func TestTurboSoundPSGCapturePerChip(t *testing.T) {
	m, _ := NewPentagon128(nil, nil)
	if err := m.EnableTurboSound(); err != nil {
		t.Fatal(err)
	}
	m.AY.SetPSGAutoCapture(true)
	m.AY2.SetPSGAutoCapture(true)
	var code []byte
	code = append(code, out(0xFFFD, 0x07)...)
	code = append(code, out(0xBFFD, 0x38)...)
	code = append(code, out(0xFFFD, 0xFE)...)
	code = append(code, out(0xFFFD, 0x09)...)
	code = append(code, out(0xBFFD, 0x0C)...)
	code = append(code, 0x76)
	runCode(t, m, code)
	m.RunFrame()
	p0, p1 := m.AY.PSGStop(), m.AY2.PSGStop()
	if len(p0) < 16 || len(p1) < 16 {
		t.Fatalf("captures %d / %d bytes", len(p0), len(p1))
	}
	if b := p0[16:19]; b[0] != 7 || b[1] != 0x38 || b[2] != 0xFF {
		t.Errorf("chip 0 stream % X", p0[16:])
	}
	if b := p1[16:19]; b[0] != 9 || b[1] != 0x0C || b[2] != 0xFF {
		t.Errorf("chip 1 stream % X", p1[16:])
	}
}

// Without TurboSound, $FE/$FF written to $FFFD stay plain register selects.
func TestNoTurboSoundKeepsSingleAY(t *testing.T) {
	m, _ := NewPentagon128(nil, nil)
	var code []byte
	code = append(code, out(0xFFFD, 0xFE)...) // plain select of R14 (masked), no chip switch
	code = append(code, out(0xFFFD, 0x02)...)
	code = append(code, out(0xBFFD, 0x5A)...) // R2 of the only chip
	code = append(code, 0x76)
	runCode(t, m, code)
	if m.AY2 != nil {
		t.Fatal("AY2 present without EnableTurboSound")
	}
	if g := m.AY.ReadRegister(2); g != 0x5A {
		t.Errorf("R2 = %02X, want 5A", g)
	}
	if m48, _ := New48K(nil); m48.EnableTurboSound() == nil {
		t.Error("EnableTurboSound on a 48K must fail")
	}
}

// Three chips, ZX Spectrum Next convention: $FF / $FE / $FD select chips 0 / 1 / 2.
func TestTurboSound3NextSelection(t *testing.T) {
	m, _ := NewPentagon128(nil, nil)
	if err := m.EnableTurboSoundN(3); err != nil {
		t.Fatal(err)
	}
	var code []byte
	for i, sel := range []byte{0xFF, 0xFE, 0xFD} {
		code = append(code, out(0xFFFD, sel)...)
		code = append(code, out(0xFFFD, 0x00)...)
		code = append(code, out(0xBFFD, byte(0x10+i))...)
	}
	// read back chip 2 R0 via $FFFD
	code = append(code, out(0xFFFD, 0xFD)...)
	code = append(code, out(0xFFFD, 0x00)...)
	code = append(code, 0x01, 0xFD, 0xFF, 0xED, 0x78, 0x32, 0x00, 0x90, 0x76)
	runCode(t, m, code)
	for i, ay := range []*AYChip{m.AY, m.AY2, m.AY3} {
		if g := ay.ReadRegister(0); g != byte(0x10+i) {
			t.Errorf("chip %d R0 = %02X, want %02X", i, g, 0x10+i)
		}
	}
	if g := m.Memory.Read(0x9000); g != 0x12 {
		t.Errorf("read back chip 2: %02X, want 12", g)
	}
}

// On a two-chip machine a selection of chip 2 ($FD) is ignored (chip 1 stays selected).
func TestTurboSound2IgnoresChip2(t *testing.T) {
	m, _ := NewPentagon128(nil, nil)
	if err := m.EnableTurboSoundN(2); err != nil {
		t.Fatal(err)
	}
	var code []byte
	code = append(code, out(0xFFFD, 0xFE)...)
	code = append(code, out(0xFFFD, 0xFD)...)
	code = append(code, out(0xFFFD, 0x00)...)
	code = append(code, out(0xBFFD, 0x33)...)
	code = append(code, 0x76)
	runCode(t, m, code)
	if g := m.AY2.ReadRegister(0); g != 0x33 {
		t.Errorf("chip 1 R0 = %02X, want 33", g)
	}
	if m.AY3 != nil {
		t.Error("AY3 fitted on a two-chip machine")
	}
	if err := m.EnableTurboSoundN(4); err == nil {
		t.Error("4 chips accepted")
	}
}
