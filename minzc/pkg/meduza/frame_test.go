package meduza

import "testing"

// frameMachine: a compatibility-mode machine with the frame timebase; CPU 0
// gets a ROM-like IM 1 handler at $0038 that counts frames in $9000 and
// returns with EI; RET.
func frameMachine(t *testing.T, f Frame, src string) *Machine {
	t.Helper()
	m := NewWith(2, Options{Compat: true, Frame: &f})
	m.TraceInstr = false
	c := m.CPUs[0]
	c.Load(0x38, assemble(t, "  push af\n  ld a,($9000)\n  inc a\n  ld ($9000),a\n  pop af\n  ei\n  ret\n"))
	c.Load(0x8000, assemble(t, src))
	c.Core.Reset(0x8000)
	return m
}

func legacyInts(m *Machine) int {
	n := 0
	for _, e := range m.Trace {
		if e.CPU == 0 && e.Op == OpInt && e.Port == 0xFF {
			n++
		}
	}
	return n
}

// TestLegacyFrame: five frames of a 128K profile give five frame interrupts
// to CPU 0 in compatibility mode, each a legacy one ($FF), none from Meduza.
func TestLegacyFrame(t *testing.T) {
	f := Frame128K
	f.Phase = 1000
	m := frameMachine(t, f, "  ld sp,$FF00\n  im 1\n  ei\nw:\n  halt\n  jr w\n")
	if stop := m.Run(1000 + 5*f.FrameTicks()); stop != Budget {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	if n := m.CPUs[0].RAM[0x9000]; n != 5 || legacyInts(m) != 5 || countOps(m, 0, OpInt) != 5 {
		t.Fatalf("%d frames counted, %d legacy INTs, %d INTs; want 5", n, legacyInts(m), countOps(m, 0, OpInt))
	}
	if f.FrameTicks() != 70908 || FrameScorpion.FrameTicks() != 69888 {
		t.Fatalf("frame lengths %d, %d", f.FrameTicks(), FrameScorpion.FrameTicks())
	}
}

// TestLegacyFrameLostUnderDI: the pulse is not latched; the three pulses
// spent under DI are lost, the next two are taken.
func TestLegacyFrameLostUnderDI(t *testing.T) {
	f := Frame128K
	f.Phase = 1000
	m := frameMachine(t, f, `
  ld sp,$FF00
  im 1
  di
  ld bc,7500        ; about 195 000 T under DI: pulses at 1000, 71908, 142816
d:
  dec bc
  ld a,b
  or c
  jr nz,d
  ei
w:
  halt
  jr w
`)
	m.Run(1000 + 5*f.FrameTicks())
	if n := m.CPUs[0].RAM[0x9000]; n != 2 {
		t.Fatalf("%d frames counted, want 2 (three pulses lost under DI)", n)
	}
}

// TestLegacyFrameIM2: in IM 2 the legacy pulse reads its vector from I:$FF
// (the floating bus), whatever Meduza table the program has.
func TestLegacyFrameIM2(t *testing.T) {
	f := Frame128K
	f.Phase = 1000
	m := frameMachine(t, f, "  ld sp,$FF00\n  ld a,$7E\n  ld i,a\n  im 2\n  ei\nw:\n  halt\n  jr w\n")
	c := m.CPUs[0]
	c.RAM[0x7EFF], c.RAM[0x7F00] = 0x38, 0x00 // I:$FF -> $0038
	m.Run(1000 + 2*f.FrameTicks())
	if n := c.RAM[0x9000]; n != 2 {
		t.Fatalf("%d frames counted in IM 2, want 2", n)
	}
}

// TestLegacyFrameFirst: after ENABLE, a frame pulse and a Meduza RX request
// pending together: the pulse is taken first ($FF), the RX request after it
// ($F0). Then CPU 0 turns the pulse off through SELECT $FA.
func TestLegacyFrameFirst(t *testing.T) {
	f := Frame{LineT: 100, Lines: 100, PulseT: 2000, Phase: 3000}
	m := NewWith(2, Options{Compat: true, Frame: &f})
	m.Connect(0, 1, 0)
	c := m.CPUs[0]
	// IM 2: $FF -> $9100 logs 1; $F0 -> $9200 logs 2 and masks RX
	c.RAM[0x7EFF], c.RAM[0x7F00] = 0x00, 0x91
	c.RAM[0x7EF0], c.RAM[0x7EF1] = 0x00, 0x92
	// the frame handler returns with interrupts off: the 2000 T test pulse
	// is longer than the handler (a real 36 T pulse is not)
	c.Load(0x9100, assemble(t, "  push af\n  push hl\n  ld hl,($9000)\n  ld (hl),1\n  inc hl\n  ld ($9000),hl\n  pop hl\n  pop af\n  ret\n"))
	c.Load(0x9200, assemble(t, "  push af\n  push hl\n  ld hl,($9000)\n  ld (hl),2\n  inc hl\n  ld ($9000),hl\n  xor a\n  out (MD_MASK),a\n  pop hl\n  pop af\n  ei\n  ret\n"))
	c.RAM[0x9000], c.RAM[0x9001] = 0x10, 0x90 // log pointer -> $9010
	c.Load(0x8000, assemble(t, `
  di
  ld sp,$FF00
  ld a,$7E
  ld i,a
  im 2
  ld a,CTL_ENABLE
  out (MD_CTL),a
  ld a,ST_RX
  out (MD_MASK),a
  ld b,0
d:
  djnz d            ; DI past T 3000: RX pending (committed early) and the pulse active
  ei
  nop               ; the frame pulse is taken here, first
  ld bc,100
p:
  dec bc
  ld a,b
  or c
  jr nz,p           ; under DI until the pulse is over (T 5000)
  ei
  nop               ; now the RX request
  nop
  di
  ld a,SEL_INTCTL
  out (MD_SEL),a
  xor a
  out (MD_DATA),a   ; legacy frame pulse off
  ei
  ld bc,3000
w:
  dec bc
  ld a,b
  or c
  jr nz,w           ; past the next pulse at T 13000: none taken
  di
`+exit))
	c.Core.Reset(0x8000)
	m.Start(1, 0x8000)
	m.CPUs[1].Load(0x8000, assemble(t, "  ld b,50\nd:\n  djnz d\n  xor a\n  out (MD_SEL),a\n  ld a,$5A\n  out (MD_DATA),a\n  ld a,CMD_COMMIT\n  out (MD_CMD),a\n"+exit))
	m.CPUs[1].Core.Reset(0x8000)
	if stop := m.Run(200_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	if log := c.RAM[0x9010:0x9013]; log[0] != 1 || log[1] != 2 || log[2] != 0 {
		t.Fatalf("handler log % X, want 01 02 00 (frame pulse, then RX, then nothing)", log)
	}
}

// TestLegacyFrameNoDeadlock: CPU 0 in EI; HALT with nothing else to wake it
// is not deadlocked while the frame pulse runs; without the profile it is.
func TestLegacyFrameNoDeadlock(t *testing.T) {
	f := Frame128K
	m := frameMachine(t, f, "  ld sp,$FF00\n  im 1\n  ei\nw:\n  halt\n  jr w\n")
	if stop := m.Run(3 * f.FrameTicks()); stop != Budget {
		t.Fatalf("with the frame pulse: %v, want budget", stop)
	}
	m = NewWith(1, Options{Compat: true})
	load(t, m, "  ld sp,$FF00\n  im 1\n  ei\nw:\n  halt\n  jr w\n")
	if stop := m.Run(1_000_000); stop != Deadlock {
		t.Fatalf("without it: %v, want deadlock", stop)
	}
}

// TestHostNMIInCompat: the host's NMI (a Scorpion Magic button) reaches
// CPU 0 in compatibility mode, before ENABLE.
func TestHostNMIInCompat(t *testing.T) {
	m := NewWith(1, Options{Compat: true})
	c := m.CPUs[0]
	c.Load(0x66, []byte{0x3E, 0x77, 0x32, 0x00, 0x90, 0xED, 0x45}) // ld a,$77 / ld ($9000),a / retn
	load(t, m, "  di\nw:\n  halt\n  jr w\n")
	if err := m.NMIAt(0, 500); err != nil {
		t.Fatalf("host NMI in compatibility mode refused: %v", err)
	}
	m.Run(10_000)
	if c.RAM[0x9000] != 0x77 || countOps(m, 0, OpNMI) != 1 {
		t.Fatalf("NMI handler did not run")
	}
}
