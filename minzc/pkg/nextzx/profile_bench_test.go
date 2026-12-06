package nextzx

import "testing"

// BenchmarkRunFrame runs a busy loop with a frame interrupt (IM 1, EI; HALT
// in the main loop), so the cost of RunFrame with and without the per-frame
// profile can be compared.
func BenchmarkRunFrame(b *testing.B) {
	for _, prof := range []bool{false, true} {
		name := "off"
		if prof {
			name = "on"
		}
		b.Run(name, func(b *testing.B) {
			m := benchMachine()
			if prof {
				m.SetProfiler(&Profiler{})
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m.RunFrame()
			}
		})
	}
}

// benchMachine: a main loop of arithmetic with an IM 1 handler at $0038
// that does a short loop and returns.
func benchMachine() *Machine {
	m := New()
	m.SetNextReg(0x50, 0) // RAM in slot 0 so the IM 1 vector can be written
	m.Load(0x0038, []byte{
		0xF5, 0x06, 0x40, // PUSH AF; LD B,64
		0x10, 0xFE, // DJNZ $
		0xF1, 0xFB, 0xC9, // POP AF; EI; RET
	})
	m.Load(0x8000, []byte{
		0xED, 0x56, 0xFB, // IM 1; EI
		0x21, 0x00, 0x00, // LD HL,0
		0x23, 0x7C, 0xB5, 0x20, 0xFB, // loop: INC HL; LD A,H; OR L; JR NZ,loop
		0x18, 0xF9, // JR loop
	})
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	return m
}
