package nextzx

import "testing"

// Port $FE reads the key matrix: address bits 8-15 select half-rows (active
// low), bits 0-4 are the keys, bits 5-7 read 1. With no key down every read
// is $FF, as before the matrix was modelled.
func TestKeyMatrix(t *testing.T) {
	m := New()
	for _, a := range []uint16{0xFEFE, 0x7FFE, 0x00FE, 0xFFFE} {
		if v := m.in(a); v != 0xFF {
			t.Fatalf("no key: in($%04X) = $%02X", a, v)
		}
	}
	m.SetKey(1, 0, true) // A
	m.SetKey(7, 1, true) // SYMBOL SHIFT
	for _, c := range []struct {
		port uint16
		want byte
	}{
		{0xFDFE, 0xFE}, {0x7FFE, 0xFD}, {0xFEFE, 0xFF}, {0x7CFE, 0xFC}, {0x00FE, 0xFC}, {0xFDFF, 0xFF},
	} {
		if v := m.in(c.port); v != c.want {
			t.Errorf("in($%04X) = $%02X, want $%02X", c.port, v, c.want)
		}
	}
	m.SetKey(1, 0, false)
	if v := m.in(0xFDFE); v != 0xFF {
		t.Fatalf("released: $%02X", v)
	}
	m.ReleaseKeys()
	if v := m.in(0x7FFE); v != 0xFF {
		t.Fatalf("ReleaseKeys: $%02X", v)
	}
	// IN A,($FE) with A = $FD from a program.
	m.Load(0x8000, []byte{0x3E, 0xFD, 0xDB, 0xFE, 0x32, 0x00, 0x90, 0x76}) // LD A,$FD; IN A,($FE); LD ($9000),A; HALT
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFFE)
	m.SetKey(1, 2, true) // D
	m.RunUntilHalt(1)
	if v := m.Peek(0x9000); v != 0xFB {
		t.Fatalf("IN A,($FE) = $%02X, want $FB", v)
	}
}

// FrameAudio is the last frame's mix; AppendPCM16 clamps to the int16 range.
func TestFrameAudioAndPCM16(t *testing.T) {
	m := New()
	if l, _ := m.FrameAudio(); l != nil {
		t.Fatal("audio before the first frame")
	}
	m.RunFrame()
	l, r := m.FrameAudio()
	if len(l) != SampleRate/50 || len(r) != SampleRate/50 {
		t.Fatalf("%d/%d samples", len(l), len(r))
	}
	got := AppendPCM16(nil, []float64{0.5, 2, -2}, []float64{-0.5, 0, 1e-9}, 32767)
	want := []byte{0xFF, 0x3F, 0x01, 0xC0, 0xFF, 0x7F, 0, 0, 0x00, 0x80, 0, 0}
	if string(got) != string(want) {
		t.Fatalf("% X", got)
	}
}
