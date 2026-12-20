package nextzx

import "testing"

// TestBusyLoopPassesPerFrame checks CPU-bound speed at the four CPU speeds
// against a measurement on a real ZX Spectrum Next (issue 3 board, core
// 3.3.3): a 35 T busy loop with 8 memory read cycles per pass, counted over
// one frame of 70908 T at 3.5 MHz (567264 T at 28 MHz), with an IM 1 frame
// interrupt running. Hardware: 2014 / 4040 / 8092 / 16196 passes at 3.5 /
// 7 / 14 / 28 MHz, exactly 2x per step including 14 -> 28 MHz. The model
// must agree within 1 %. With CPUReadWait28 (one wait per read cycle at
// 28 MHz, the earlier behaviour) a pass costs 43 T and the 28 MHz count
// drops to about 13181, which the hardware does not show.
func TestBusyLoopPassesPerFrame(t *testing.T) {
	loop := []byte{
		0x23,             // INC HL      6 T, 1 read  (the pass counter)
		0x03,             // INC BC      6 T, 1 read
		0x13,             // INC DE      6 T, 1 read
		0x1A,             // LD A,(DE)   7 T, 2 reads
		0xC3, 0x00, 0x80, // JP $8000   10 T, 3 reads
	} // 35 T, 8 read cycles
	passes := func(speed byte, wait bool) int {
		m := New()
		m.CPUReadWait28 = wait
		m.SetNextReg(0x50, 30)                   // RAM in slot 0 for the IM 1 handler
		m.Load(0x0038, []byte{0xFB, 0xC9})       // EI; RET
		m.Load(0x7FF0, []byte{0xED, 0x56, 0xFB}) // IM 1; EI; then falls into the loop
		m.Load(0x7FF3, make([]byte, 13))         // NOPs up to $8000
		m.Load(0x8000, loop)
		m.CPU.SetPC(0x7FF0)
		m.CPU.SetSP(0xBFF0)
		m.SetNextReg(0x07, speed)
		m.RunFrame() // settle into the loop at this speed
		h0 := m.CPU.HL()
		m.RunFrame()
		return int(m.CPU.HL() - h0)
	}
	for _, c := range []struct {
		speed byte
		wait  bool
		want  int // passes per frame (hardware, except the last row)
	}{
		{0, false, 2014},
		{1, false, 4040},
		{2, false, 8092},
		{3, false, 16196},
		{0, true, 2014},  // the option only matters at 28 MHz
		{3, true, 13181}, // the earlier model, not the hardware
	} {
		got := passes(c.speed, c.wait)
		if d := got - c.want; d*100 > c.want || -d*100 > c.want {
			t.Errorf("speed %d, CPUReadWait28 %v: %d passes per frame, want %d +-1%%", c.speed, c.wait, got, c.want)
		} else {
			t.Logf("speed %d, CPUReadWait28 %v: %d passes per frame (want %d)", c.speed, c.wait, got, c.want)
		}
	}
}
