package spectrum

import "testing"

// The Scorpion ZS 256 frame: 312 lines of 224 T-states = 69888 T (Fuse /
// libspectrum timings.c, ZXMAK2); scorpion-memory keeps the Pentagon frame.
func TestScorpionFrameTiming(t *testing.T) {
	m, err := NewScorpion256(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.Mode.TStatesPerLine != 224 || m.Mode.LinesPerFrame != 312 || m.Mode.TStatesPerFrame() != 69888 {
		t.Fatalf("mode %d x %d = %d", m.Mode.TStatesPerLine, m.Mode.LinesPerFrame, m.Mode.TStatesPerFrame())
	}
	if m.Mode.ContentionPattern != nil || m.Mode.CPUClockHz != 3500000 || m.Mode.IntT() != 36 {
		t.Fatalf("contention %v, clock %d, INT %d", m.Mode.ContentionPattern, m.Mode.CPUClockHz, m.Mode.IntT())
	}
	m.Memory.Write(0x8000, 0x18, false) // JR $
	m.Memory.Write(0x8001, 0xFE, false)
	m.CPU.SetPC(0x8000)
	m.CPU.SetIFF1(false)
	m.CPU.SetIFF2(false)
	a0 := m.AbsoluteTStates()
	for i := 0; i < 3; i++ {
		m.RunFrame()
	}
	if got := m.AbsoluteTStates() - a0; got != 3*69888 {
		t.Fatalf("3 frames = %d T, want %d", got, 3*69888)
	}
	if len(m.ULA.Framebuffer())/4 != 352*296 {
		t.Fatalf("framebuffer %d pixels, want 352x296", len(m.ULA.Framebuffer())/4)
	}

	old, err := NewScorpionMemory256(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if old.Mode.TStatesPerFrame() != 71680 || old.Mode.IntT() != 32 {
		t.Fatalf("scorpion-memory: frame %d, INT %d (want the Pentagon's 71680, 32)", old.Mode.TStatesPerFrame(), old.Mode.IntT())
	}
}

// The INT window: an EI whose following instruction ends before T 36 still
// takes the frame interrupt on the Scorpion; the 32 T window of the other
// models has closed by then.
func TestScorpionIntWindow(t *testing.T) {
	taken := func(m *Machine, nops int) bool {
		copy(m.Memory.ROM[0][0x38:], []byte{0x3E, 0xAA, 0x32, 0x00, 0x90, 0xC9}) // LD A,$AA; LD ($9000),A; RET
		m.Memory.Write(0x9000, 0, false)
		for i := 0; i < nops; i++ {
			m.Memory.Write(0x8000+uint16(i), 0x00, false)
		}
		p := 0x8000 + uint16(nops)
		m.Memory.Write(p, 0xFB, false)   // EI (4 T)
		m.Memory.Write(p+1, 0x18, false) // JR $ (12 T)
		m.Memory.Write(p+2, 0xFE, false)
		m.CPU.SetPC(0x8000)
		m.CPU.SetSP(0xBF00)
		m.CPU.SetIM(1)
		m.CPU.SetIFF1(false)
		m.CPU.SetIFF2(false)
		m.CPU.SetTstates(0)
		m.RunFrame()
		return m.Memory.Read(0x9000) == 0xAA
	}
	for _, c := range []struct {
		scorpion bool
		nops     int
		want     bool
	}{
		{true, 4, true},   // EI ends at 20 T, JR at 32 T < 36
		{true, 5, false},  // JR ends at 36 T
		{false, 3, true},  // 28 T < 32
		{false, 4, false}, // 32 T: the 32 T pulse is over
	} {
		var m *Machine
		var err error
		if c.scorpion {
			m, err = NewScorpion256(nil, nil)
		} else {
			m, err = NewScorpionMemory256(nil, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		if got := taken(m, c.nops); got != c.want {
			t.Errorf("scorpion %v, %d NOPs before EI: interrupt taken %v, want %v", c.scorpion, c.nops, got, c.want)
		}
	}
}

// Paging through $7FFD and $1FFD works with the Scorpion timing as with
// scorpion-memory (Fuse machines/scorpion.c: bank = ($1FFD & 16)/2 | ($7FFD & 7)).
func TestScorpionTimingPaging(t *testing.T) {
	m, err := NewScorpion256(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Memory.ScorpionPagingEnabled() {
		t.Fatal("Scorpion paging off")
	}
	for page := 0; page < 16; page++ {
		m.Memory.WriteRAMDirect(page, 7, byte(page+40))
	}
	for page := 0; page < 16; page++ {
		m.Ports.WritePort(0x1FFD, byte(page>>3<<4))
		m.Ports.WritePort(0x7FFD, byte(page&7|16))
		if m.Memory.PageHi() != page || m.Memory.Read(0xC007) != byte(page+40) {
			t.Fatalf("page %d: PageHi %d, read %d", page, m.Memory.PageHi(), m.Memory.Read(0xC007))
		}
	}
	m.Memory.ROM[2][9] = 0x5A
	m.Ports.WritePort(0x1FFD, 2) // ROM 2 (service monitor) at $0000
	if m.Memory.Read(9) != 0x5A {
		t.Fatal("$1FFD bit 1: ROM 2 not paged in")
	}
}
