package spectrum

import "testing"

// intMachine returns a Pentagon in IM 2 whose handler at $A000 increments
// ($B000) and returns with interrupts off, with prog loaded at $8000.
func intMachine(t *testing.T, prog ...byte) *Machine {
	t.Helper()
	m, err := NewPentagon128(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	load := func(addr uint16, b ...byte) {
		for i, v := range b {
			m.Memory.WriteByteInternal(addr+uint16(i), v)
		}
	}
	load(0x90FF, 0x00, 0xA0)
	load(0xA000, 0x21, 0x00, 0xB0, 0x34, 0xC9) // LD HL,$B000 : INC (HL) : RET
	load(0x8000, prog...)
	m.CPU.SetI(0x90)
	m.CPU.SetIM(2)
	m.CPU.SetSP(0xBFF0)
	m.CPU.SetPC(0x8000)
	return m
}

// An EI executed inside the 32 T INT window takes the frame interrupt, and
// the instruction after EI runs before the handler.
func TestIntWindowAfterEI(t *testing.T) {
	// NOP : NOP : EI : INC A : JR $   (EI ends at T = 12, INC A at 16)
	m := intMachine(t, 0x00, 0x00, 0xFB, 0x3C, 0x18, 0xFE)
	m.CPU.SetIFF1(false)
	m.CPU.SetAF(0)
	m.RunFrame()
	if got := m.Memory.ReadByteInternal(0xB000); got != 1 {
		t.Fatalf("interrupts taken: %d, want 1", got)
	}
	if a := m.CPU.AF() >> 8; a != 1 {
		t.Fatalf("A = %d: the instruction after EI did not run before the handler", a)
	}
	// The return address is the JR, after INC A.
	if lo, hi := m.Memory.ReadByteInternal(0xBFEE), m.Memory.ReadByteInternal(0xBFEF); lo != 0x04 || hi != 0x80 {
		t.Fatalf("return address %02X%02X, want 8004", hi, lo)
	}
}

// An EI after the window has closed does not take that frame's interrupt.
func TestIntWindowMissed(t *testing.T) {
	// 8 x NOP (32 T) : EI : JR $
	m := intMachine(t, 0, 0, 0, 0, 0, 0, 0, 0, 0xFB, 0x18, 0xFE)
	m.CPU.SetIFF1(false)
	m.RunFrame()
	if got := m.Memory.ReadByteInternal(0xB000); got != 0 {
		t.Fatalf("interrupts taken in the first frame: %d, want 0", got)
	}
	m.RunFrame()
	if got := m.Memory.ReadByteInternal(0xB000); got != 1 {
		t.Fatalf("interrupts taken by the second frame: %d, want 1", got)
	}
}

// With interrupts already enabled the interrupt is taken at the frame start,
// as before.
func TestIntAtFrameStart(t *testing.T) {
	m := intMachine(t, 0x18, 0xFE) // JR $
	m.CPU.SetIFF1(true)
	m.RunFrame()
	if got := m.Memory.ReadByteInternal(0xB000); got != 1 {
		t.Fatalf("interrupts taken: %d, want 1", got)
	}
	if lo, hi := m.Memory.ReadByteInternal(0xBFEE), m.Memory.ReadByteInternal(0xBFEF); lo != 0x00 || hi != 0x80 {
		t.Fatalf("return address %02X%02X, want 8000", hi, lo)
	}
}
