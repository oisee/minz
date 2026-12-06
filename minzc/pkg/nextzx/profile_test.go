package nextzx

import (
	"hash/crc32"
	"reflect"
	"testing"
)

// isrMachine: IM 1, EI, then HALT; JR back to the HALT. The IM 1 handler at
// $0038 (RAM page 0 mapped into slot 0) is given.
func isrMachine(handler []byte) *Machine {
	m := New()
	m.SetNextReg(0x50, 0)
	m.Load(0x0038, handler)
	m.Load(0x8000, []byte{
		0xED, 0x56, // IM 1          8 T
		0xFB,       // EI            4 T
		0x76,       // HALT          4 T, then 4 T per repetition
		0x18, 0xFD, // JR $8003     12 T
	})
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	m.SetProfiler(&Profiler{})
	return m
}

// The T table (pkg remogatto/z80 and the 3.5 MHz frame of the default
// vga50 timing, 228 x 311 = 70908 T): acknowledge in IM 1 13, PUSH AF 11,
// POP AF 10, EI 4, RET 10, HALT 4, JR 12, IM 1 8.
func TestProfileISRAndHalt(t *testing.T) {
	m := isrMachine([]byte{0xF5, 0xF1, 0xFB, 0xC9}) // PUSH AF; POP AF; EI; RET
	const frameT, isr = 70908, 13 + 11 + 10 + 4 + 10
	want := []FrameProfile{
		// frame 0: IM 1 and EI run first (12 T). EI holds the interrupt off
		// for one instruction, so the HALT runs (4 T) and the pulse (0-32 T)
		// is taken at T 16; the handler returns past the HALT to the JR
		// (12 T), then HALT (4 T) and the CPU halts to the frame end.
		{Frame: 0, TTotal: frameT, TISR: isr, TMain: 12 + 4 + 12 + 4, THalt: frameT - isr - 32, IntLate: 16},
		// later frames: halted at the frame start, taken at T 0; the handler
		// returns past the HALT to the JR (12 T), then HALT (4 T)
		{Frame: 1, TTotal: frameT, TISR: isr, TMain: 16, THalt: frameT - isr - 16, IntLate: 0},
		{Frame: 2, TTotal: frameT, TISR: isr, TMain: 16, THalt: frameT - isr - 16, IntLate: 0},
	}
	for i, w := range want {
		m.RunFrame()
		got := m.prof.Last
		w.FBCRC = crc32.ChecksumIEEE(make([]byte, 6912))
		if !reflect.DeepEqual(got, w) {
			t.Fatalf("frame %d:\n got %+v\nwant %+v", i, got, w)
		}
	}
}

// A handler that enables interrupts at once and runs long enough for the
// line interrupt to nest inside it: the nested RET must not close the outer
// handler, so t_isr runs from the frame interrupt's acknowledge to the
// outer RET.
func TestProfileNestedISR(t *testing.T) {
	// EI; LD B,0; DJNZ $; RET: 13 + 4 + 7 + 3323 + 10 T without nesting
	m := isrMachine([]byte{0xFB, 0x06, 0x00, 0x10, 0xFE, 0xC9})
	line := -1
	for l := 0; l < 311; l++ {
		if lt := m.lineIntT(l); lt > 200 && lt < 2000 {
			line = l
			break
		}
	}
	if line < 0 {
		t.Fatal("no line interrupt inside the handler")
	}
	m.SetNextReg(0x22, 2|byte(line>>8)) // line interrupt on, ULA interrupt on
	m.SetNextReg(0x23, byte(line))
	m.RunFrame() // frame 0 starts outside HALT; check frame 1
	acks, back := 0, -1
	m.Trace = func(pc uint16) {
		if pc == 0x0038 {
			acks++
		}
		if pc == 0x8004 && back < 0 { // JR after the HALT: the outer RET is done
			back = m.CPU.Tstates
		}
	}
	m.RunFrame()
	f := m.prof.Last
	if acks != 2 {
		t.Fatalf("handler entered %d times, want 2 (nested)", acks)
	}
	// the long handler of frame 0 ran past its end, so frame 1 starts a few
	// T late and its pulse is taken at that T
	if f.IntLate < 0 || f.TISR != back-f.IntLate {
		t.Fatalf("t_isr %d int_late %d, want %d (outer RET end at T %d)", f.TISR, f.IntLate, back, back)
	}
	if f.TISR <= 2*3357 {
		t.Fatalf("t_isr %d: the nested handler did not run inside the outer one", f.TISR)
	}
	if f.TMain != 16 || f.TISR+f.THalt+f.TMain != f.TTotal || f.IntLost != 0 {
		t.Fatalf("columns %+v", f)
	}
}

// Main time is split by the tag written to the tag port; the OUT that
// changes the tag is charged to the old tag. DI over the whole pulse counts
// as a lost interrupt.
func TestProfileTags(t *testing.T) {
	m := New()
	m.SetProfiler(&Profiler{})
	m.Load(0x8000, []byte{
		0xF3,       // DI               4  tag 0
		0x3E, 0x01, // LD A,1           7  tag 0
		0xD3, 0xCF, // OUT ($CF),A     11  tag 0
		0x06, 100, // LD B,100         7  tag 1
		0x10, 0xFE, // DJNZ $        1295  tag 1 (99 x 13 + 8)
		0x3E, 0x02, // LD A,2           7  tag 1
		0xD3, 0xCF, // OUT ($CF),A     11  tag 1
		0x06, 200, // LD B,200         7  tag 2
		0x10, 0xFE, // DJNZ $        2595  tag 2 (199 x 13 + 8)
		0x76, // HALT             4  tag 2
	})
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	m.RunFrame()
	f := m.prof.Last
	wantTags := map[byte]int{0: 22, 1: 1320, 2: 2606}
	if !reflect.DeepEqual(f.Tags, wantTags) || f.TMain != 22+1320+2606 {
		t.Fatalf("tags %v main %d, want %v", f.Tags, f.TMain, wantTags)
	}
	if f.THalt != 70908-f.TMain || f.TISR != 0 || f.IntLost != 1 || f.IntLate != -1 {
		t.Fatalf("columns %+v", f)
	}
	js := string(f.AppendJSON(nil))
	if want := `{"frame":0,"t_total":70908,"t_isr":0,"t_halt":66960,"t_main":3948,"int_lost":1,"int_late":-1,"fbcrc":"` +
		hex8(crc32.ChecksumIEEE(make([]byte, 6912))) + `","tags":{"0":22,"1":1320,"2":2606}}`; js != want {
		t.Fatalf("json\n got %s\nwant %s", js, want)
	}
	// a 16-bit tag port matches all 16 bits only
	m = New()
	m.SetProfiler(&Profiler{TagPort: 0x12CF})
	m.Load(0x8000, []byte{0xF3, 0x3E, 0x05, 0xD3, 0xCF, 0x76}) // OUT ($CF),A: port $05CF
	m.CPU.SetPC(0x8000)
	m.RunFrame()
	if m.prof.Last.Tags != nil {
		t.Fatalf("tags %v with port $12CF", m.prof.Last.Tags)
	}
}

func hex8(v uint32) string {
	const d = "0123456789abcdef"
	b := make([]byte, 8)
	for i := 7; i >= 0; i-- {
		b[i] = d[v&15]
		v >>= 4
	}
	return string(b)
}

// fbcrc follows the ULA memory of the screen shown (bank 5 or the shadow
// bank 7) or, as an option, the rendered framebuffer.
func TestProfileFBCRC(t *testing.T) {
	for _, rendered := range []bool{false, true} {
		m := New()
		m.SetProfiler(&Profiler{RenderedCRC: rendered})
		m.Load(0x8000, []byte{0xF3, 0x76})
		m.CPU.SetPC(0x8000)
		m.RunFrame()
		c0 := m.prof.Last.FBCRC
		m.RunFrame()
		if m.prof.Last.FBCRC != c0 {
			t.Fatalf("rendered=%v: unchanged screen, crc changed", rendered)
		}
		m.Page(10)[0] = 0xFF    // first bitmap byte of bank 5
		m.Page(10)[6144] = 0x38 // its attribute: white paper, black ink
		m.RunFrame()
		c1 := m.prof.Last.FBCRC
		if c1 == c0 {
			t.Fatalf("rendered=%v: crc did not change with the screen", rendered)
		}
		if !rendered && c1 != crc32.ChecksumIEEE(m.Page(10)[:6912]) {
			t.Fatal("crc is not the bank 5 bitmap + attributes")
		}
		if rendered && c1 != crc32.ChecksumIEEE(m.Framebuffer()) {
			t.Fatal("crc is not the framebuffer")
		}
		m.out(0x7FFD, 0x08) // the shadow screen, bank 7 (empty)
		m.RunFrame()
		if m.prof.Last.FBCRC == c1 {
			t.Fatalf("rendered=%v: crc did not follow the shadow screen", rendered)
		}
		if !rendered && m.prof.Last.FBCRC != crc32.ChecksumIEEE(m.Page(14)[:6912]) {
			t.Fatal("crc is not the bank 7 bitmap + attributes")
		}
	}
}

// A machine without a profiler runs exactly as one with it: the profile
// observes, it does not change the emulation.
func TestProfileDoesNotChangeEmulation(t *testing.T) {
	a, b := benchMachine(), benchMachine()
	b.SetProfiler(&Profiler{})
	for i := 0; i < 5; i++ {
		a.RunFrame()
		b.RunFrame()
	}
	if !reflect.DeepEqual(a.SnapshotState(), b.SnapshotState()) || a.Page(0)[0x38] != b.Page(0)[0x38] {
		t.Fatalf("state differs:\n%+v\n%+v", a.SnapshotState(), b.SnapshotState())
	}
	var sum int
	f := b.prof.Last
	sum = f.TISR + f.THalt + f.TMain
	if sum != f.TTotal || f.TISR == 0 || f.TMain == 0 {
		t.Fatalf("profile %+v", f)
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	m := isrMachine([]byte{0xF5, 0xF1, 0xFB, 0xC9})
	m.SetNextReg(0x12, 9)
	m.Page(200)[123] = 0x5A
	for i := 0; i < 3; i++ {
		m.RunFrame()
	}
	dir := t.TempDir()
	if err := m.WriteSnapshot(dir); err != nil {
		t.Fatal(err)
	}
	s, err := ReadSnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.State != m.SnapshotState() || s.NextRegs != m.Regs || s.RAM[200*PageSize+123] != 0x5A || s.State.Frames != 3 {
		t.Fatalf("read back %+v", s.State)
	}
	for p := 0; p < NumPages; p++ {
		if string(s.RAM[p*PageSize:(p+1)*PageSize]) != string(m.Page(p)) {
			t.Fatalf("page %d differs", p)
		}
	}
	// restored into a fresh machine, the program runs on identically
	r := New()
	r.RestoreSnapshot(s)
	r.SetProfiler(&Profiler{})
	m.RunFrame()
	r.RunFrame()
	if r.SnapshotState() != m.SnapshotState() || !reflect.DeepEqual(r.prof.Last, m.prof.Last) {
		t.Fatalf("after restore:\n%+v %+v\n%+v %+v", r.SnapshotState(), r.prof.Last, m.SnapshotState(), m.prof.Last)
	}
}
