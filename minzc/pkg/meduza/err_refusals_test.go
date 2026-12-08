package meduza

import "testing"

// TestErrRefusesSharedObjects: with ERR set on a barrier, the signal or a
// channel, the operations that would act on others are refused: ARRIVE
// counts no arrival, the barrier DATA read is $FF (not the generation),
// the signal COMMIT raises nothing, CLOSE leaves the channel open.
func TestErrRefusesSharedObjects(t *testing.T) {
	m := New(2)
	m.Barrier(0, 0, 1)
	m.Connect(0, 0, 1)
	load(t, m, `
  ld a,SEL_BAR0
  out (MD_SEL),a
  ld a,CMD_TAKE
  out (MD_CMD),a    ; error on the barrier
  ld a,CMD_ARRIVE
  out (MD_CMD),a    ; refused
  in a,(MD_DATA)
  ld ($9000),a      ; refused: $FF
  ld a,SEL_SIG
  out (MD_SEL),a
  ld a,1
  out (MD_DATA),a
  out (MD_DATA),a
  out (MD_DATA),a   ; third byte: error on the signal
  ld a,CMD_COMMIT
  out (MD_CMD),a    ; refused
  xor a
  out (MD_SEL),a
  ld a,CMD_TAKE
  out (MD_CMD),a    ; error on channel 0 (the sender's end)
  ld a,CMD_CLOSE
  out (MD_CMD),a    ; refused
`+exit, "  ld b,0\nd:\n  djnz d\n"+exit)
	if stop := m.Run(100_000); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	if v := m.CPUs[0].RAM[0x9000]; v != 0xFF {
		t.Errorf("barrier DATA read under ERR %02X, want $FF", v)
	}
	if b := m.bar[0]; b.arrived != 0 || b.Completed != 0 {
		t.Errorf("ARRIVE under ERR counted: arrived %b", b.arrived)
	}
	if e := m.events(m.CPUs[1], m.CPUs[1].Time()); e&EvSignal != 0 {
		t.Errorf("signal COMMIT under ERR delivered")
	}
	if m.Channel(0).closed {
		t.Errorf("CLOSE under ERR closed the channel")
	}
	if len(m.Errors) != 3 || m.Refused != 4 {
		t.Errorf("%d errors, %d refused (want 3, 4): %v", len(m.Errors), m.Refused, m.Errors)
	}
}

// TestStartResetsErrState: a restart clears the CPU's ERR, a pending LEN
// and the EV_ERR latch; it keeps the element it committed as a sender and
// its CLOSE.
func TestStartResetsErrState(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1) // CPU 0 sends
	m.Connect(1, 1, 0) // CPU 0 receives
	m.Connect(2, 1, 0) // empty
	load(t, m, `
  ld a,1
  out (MD_SEL),a
w:
  in a,(MD_STAT)
  and ST_RX
  jr z,w
  ld a,7
  out (MD_CMD),a    ; LEN pending on channel 1
  xor a
  out (MD_SEL),a
  ld a,$42
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  ld a,CMD_CLOSE
  out (MD_CMD),a
  ld a,2
  out (MD_SEL),a
  ld a,CMD_TAKE
  out (MD_CMD),a    ; error on channel 2: ERR, EV_ERR
spin:
  jr spin
`, `
  ld a,1
  out (MD_SEL),a
  ld a,$55
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  ld d,6
o:
  ld b,0
d:
  djnz d
  dec d
  jr nz,o
  xor a
  out (MD_SEL),a
r:
  in a,(MD_STAT)
  and ST_RX
  jr z,r
  in a,(MD_DATA)
  ld ($9100),a
  ld a,CMD_TAKE
  out (MD_CMD),a
  in a,(MD_STAT)
  ld ($9101),a
`+exit)
	m.Run(3000)
	c := m.CPUs[0]
	if !c.lenQ[1] || !c.err[2] || m.events(c, c.Time())&EvErr == 0 {
		t.Fatalf("before the restart: LEN %v, ERR %v, events %02X", c.lenQ[1], c.err[2], m.events(c, c.Time()))
	}
	c.Load(0x9000, assembleAt(t, 0x9000, `
  ld a,1
  out (MD_SEL),a
  in a,(MD_DATA)
  ld ($9100),a      ; payload, not the length
  ld a,CMD_TAKE
  out (MD_CMD),a
  ld a,2
  out (MD_SEL),a
  in a,(MD_STAT)
  ld ($9101),a
  in a,(MD_PEND)
  ld ($9102),a
`+exit))
	m.Start(0, 0x9000)
	if stop := m.Run(1 << 20); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	r0, r1 := c.RAM[0x9100:0x9103], m.CPUs[1].RAM[0x9100:0x9102]
	if r0[0] != 0x55 || r0[1]&StErr != 0 || r0[2]&EvErr != 0 {
		t.Errorf("after the restart: DATA %02X (want $55), STATUS %02X, PENDING %02X", r0[0], r0[1], r0[2])
	}
	if r1[0] != 0x42 || r1[1]&StClosed == 0 {
		t.Errorf("receiver: element %02X (want $42 kept), STATUS %02X (want CLOSED kept)", r1[0], r1[1])
	}
}
