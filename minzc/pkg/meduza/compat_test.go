package meduza

import (
	"strings"
	"testing"
)

// TestCompatCPU0 is the CPU 0 compatibility regression: until CPU 0 writes
// the enable key, every Meduza port reads $FF, writes do nothing, no Meduza
// event reaches INT, NMIs are refused (not queued), and the other CPUs
// sleep. It must keep passing on every later MP.
func TestCompatCPU0(t *testing.T) {
	const n = 3
	m := NewWith(n, Options{Compat: true})
	m.TraceInstr = true
	m.Connect(0, 1, 0)
	m.Connect(1, 0, 1) // from CPU 0: its TX_FREE level is on once enabled
	m.Barrier(0, 0, 1)
	// CPU 0: read every Meduza port into $9000-$9007, try to use them, run
	// with IM 1 and EI (mask written as $FF), then enable and read the ID.
	src := `
  di
  ld sp,$FF00
  im 1
  ld hl,$9000
  ld c,$E1
rd:
  in a,(c)
  ld (hl),a
  inc hl
  inc c
  inc c
  ld a,c
  cp $F1
  jr nz,rd
  ld a,$FF
  out (MD_MASK),a
  out (MD_PEND),a
  xor a
  out (MD_SEL),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  ld a,SEL_SIG
  out (MD_SEL),a
  ld a,1
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  ld a,CTL_EXIT
  out (MD_CTL),a     ; ignored: not enabled
  ld de,$1234
  ld hl,0
  db $ED,$94         ; Z80N PIXELAD; on a plain Z80 an 8 T no-op
  ld ($900A),hl
  ei
  ld b,50
spin:
  djnz spin
  di
  ld a,CTL_ENABLE
  out (MD_CTL),a
  in a,(MD_ID)
  ld ($9008),a
  in a,(MD_MASK)
  ld ($9009),a
` + exit
	c := m.CPUs[0]
	// MASK preset by the host so that only the compatibility mode keeps the
	// live TX_FREE level off INT (the program's own MASK write is ignored)
	c.mask = 0x07
	c.RAM[0x38] = 0xC9
	c.Load(0x8000, assemble(t, src))
	c.Core.Reset(0x8000)

	if m.Enabled() {
		t.Fatalf("enabled at reset")
	}
	if err := m.NMI(0); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("NMI before enable: %v", err)
	}
	if stop := m.Run(200_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	for i := 0; i < 8; i++ {
		if v := c.RAM[0x9000+i]; v != 0xFF {
			t.Fatalf("port $%02X read %02X before enable, want $FF", 0xE1+2*i, v)
		}
	}
	if c.Core.ISA() != ISAZ80 {
		t.Fatalf("CPU 0 is %v, want a plain Z80", c.Core.ISA())
	}
	if c.RAM[0x900A] != 0 || c.RAM[0x900B] != 0 {
		t.Fatalf("ED 94 changed HL to %02X%02X: CPU 0 ran a Z80N instruction", c.RAM[0x900B], c.RAM[0x900A])
	}
	if c.RAM[0x9008] != 0 || c.RAM[0x9009] != 0x07 {
		t.Fatalf("after enable: ID %02X, MASK %02X (want 0, 07: writes before enable ignored)", c.RAM[0x9008], c.RAM[0x9009])
	}
	if len(m.Errors) != 0 {
		t.Fatalf("errors %v", m.Errors)
	}
	if countOps(m, 0, OpInt)+countOps(m, 0, OpNMI) != 0 {
		t.Fatalf("an interrupt reached CPU 0")
	}
	// the test is not vacuous: CPU 0 had a live event source all along
	// (TX_FREE of channel 1), hidden only by the compatibility mode
	if m.events(c, c.Time())&EvTxFree == 0 {
		t.Fatalf("no TX_FREE level after enable: the event source is missing")
	}
	for _, l := range c.latch {
		if len(l.sets) != 0 {
			t.Fatalf("an edge was latched before enable")
		}
	}
	// the only Meduza port events are the enable key and what follows it
	var ports []string
	for _, e := range m.Trace {
		if e.Op == OpIn || e.Op == OpOut {
			ports = append(ports, e.String()[14:])
		}
		if e.CPU != 0 {
			t.Fatalf("CPU %d ran: %v", e.CPU, e)
		}
	}
	if len(ports) != 4 || !strings.Contains(ports[0], "O E1 A5") {
		t.Fatalf("port events %q", ports)
	}
	for i := 1; i < n; i++ {
		if m.CPUs[i].Time() != 0 || m.CPUs[i].Running() {
			t.Fatalf("CPU %d not asleep", i)
		}
	}
	// after enable the host can start another CPU, and NMIs are accepted
	m.Start(1, 0x8000)
	m.CPUs[1].Load(0x8000, assemble(t, exit))
	if err := m.NMI(1); err != nil {
		t.Fatal(err)
	}
}

func TestCompatCPU0MustBeZ80(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatalf("a Z80N CPU 0 in compatibility mode was accepted")
		}
	}()
	NewWith(2, Options{Compat: true, ISA: []ISA{ISAZ80N}})
}

// TestUndefinedED: on a plain Z80 an undefined ED xx (here Z80N PIXELAD,
// ED 94) is an 8 T no-op, not a fault.
func TestUndefinedED(t *testing.T) {
	m := New(1)
	m.TraceInstr = true
	load(t, m, "  db $ED,$94\n  nop\n"+exit)
	if stop := m.Run(1000); stop != AllDone {
		t.Fatalf("stopped: %v %v", stop, m.Errors)
	}
	if m.Trace[0].PC != 0x8000 || m.Trace[1].PC != 0x8002 || m.Trace[1].T-m.Trace[0].T != 8 {
		t.Fatalf("trace %v %v", m.Trace[0], m.Trace[1])
	}
}
