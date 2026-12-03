package spectrum

import "testing"

// The exec trap is consulted only for PCs inside its window, can take over
// an address (no opcode executed) and can move its own window.
func TestExecTrapWindowAndTakeover(t *testing.T) {
	for _, fast := range []bool{false, true} {
		m, err := NewPentagon128(nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		// #8000: INC A x4, then JP #9000; #9000: INC B, HALT.
		for i, b := range []byte{0x3C, 0x3C, 0x3C, 0x3C, 0xC3, 0x00, 0x90} {
			m.Memory.Write(0x8000+uint16(i), b, false)
		}
		m.Memory.Write(0x9000, 0x04, false)
		m.Memory.Write(0x9001, 0x76, false)
		m.CPU.SetPC(0x8000)
		m.CPU.SetSP(0xBF00)
		m.CPU.SetAF(0)
		m.CPU.SetBC(0)
		m.CPU.SetIFF1(false)
		m.CPU.SetIFF2(false)

		var seen []uint16
		m.SetExecTrap(0x8001, 0x8002, func(pc uint16) bool {
			seen = append(seen, pc)
			switch pc {
			case 0x8001: // take the instruction over: skip it, 4 T-states
				m.CPU.SetPC(0x8002)
				m.CPU.SetTstates(m.CPU.Tstates() + 4)
				return true
			case 0x8002: // let it run, then watch only #9000-#9000
				m.SetExecTrapRange(0x9000, 0x9000)
				return false
			}
			return false
		})
		if fast {
			m.RunFrameFast()
		} else {
			m.RunFrame()
		}
		if a := m.CPU.AF() >> 8; a != 3 {
			t.Errorf("fast=%v: A = %d, want 3 (one INC A taken over by the trap)", fast, a)
		}
		if b := m.CPU.BC() >> 8; b != 1 {
			t.Errorf("fast=%v: B = %d, want 1", fast, b)
		}
		want := []uint16{0x8001, 0x8002, 0x9000}
		if len(seen) != len(want) {
			t.Fatalf("fast=%v: trap saw %04x, want %04x", fast, seen, want)
		}
		for i := range want {
			if seen[i] != want[i] {
				t.Fatalf("fast=%v: trap saw %04x, want %04x", fast, seen, want)
			}
		}
		// removing the trap stops the calls
		m.SetExecTrap(0, 0xFFFF, nil)
		m.CPU.SetPC(0x8000)
		if m.HandlePCTrap() {
			t.Error("a removed exec trap still handled a PC")
		}
	}
}

// HandlePCTrap gives instruction-stepping harnesses the same trap order as
// the frame runners.
func TestHandlePCTrapRunsExecTrap(t *testing.T) {
	m, err := NewPentagon128(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.SetExecTrap(0x3D00, 0x3DFF, func(pc uint16) bool { m.CPU.SetPC(0x8000); return true })
	m.CPU.SetPC(0x3D13)
	if !m.HandlePCTrap() || m.CPU.PC() != 0x8000 {
		t.Fatal("exec trap not dispatched by HandlePCTrap")
	}
	if m.HandlePCTrap() {
		t.Fatal("exec trap dispatched outside its window")
	}
}
