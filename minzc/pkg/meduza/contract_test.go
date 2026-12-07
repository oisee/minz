package meduza

import (
	"strings"
	"testing"
)

// errorsContaining counts the protocol errors that contain s.
func errorsContaining(m *Machine, s string) int {
	n := 0
	for _, e := range m.Errors {
		if strings.Contains(e, s) {
			n++
		}
	}
	return n
}

// TestOverlongElement: a 257th staged byte is an error, and the COMMIT that
// follows publishes nothing (a whole element or nothing, ADR 0059 §4). A
// signal of 3 bytes is dropped the same way.
func TestOverlongElement(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1)
	load(t, m, `
  xor a
  out (MD_SEL),a
  ld hl,$9100
  ld bc,MD_DATA     ; B = 0: 256 bytes
  otir
  out (MD_DATA),a   ; the 257th byte: error
  ld a,CMD_COMMIT
  out (MD_CMD),a    ; must publish nothing
  in a,(MD_STAT)
  ld ($9000),a
  ld a,SEL_SIG
  out (MD_SEL),a
  ld a,2
  out (MD_DATA),a
  out (MD_DATA),a
  out (MD_DATA),a   ; a 3rd signal byte: error
  ld a,CMD_COMMIT
  out (MD_CMD),a    ; must signal nobody
`+exit, exit)
	if stop := m.Run(100_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	if ch := m.Channel(0); ch.Commits != 0 || ch.slot != nil {
		t.Fatalf("over-long element published: %d commits, slot of %d bytes", ch.Commits, len(ch.slot))
	}
	if len(m.CPUs[1].latch[5].sets) != 0 {
		t.Fatalf("an over-long signal was delivered")
	}
	if s := m.CPUs[0].RAM[0x9000]; s&StErr == 0 {
		t.Fatalf("status after the dropped COMMIT %02X, want ERR", s)
	}
	if errorsContaining(m, "longer than 256 bytes") != 1 || errorsContaining(m, "COMMIT of an over-long element") != 1 ||
		errorsContaining(m, "signal element longer than 2 bytes") != 1 || errorsContaining(m, "over-long signal") != 1 {
		t.Fatalf("errors %q", m.Errors)
	}
}

// TestBarrierCompletionStamp: CPU 0 arrives at T 47 and is processed first;
// CPU 1 arrives at T 46. The generation completes with the latest arrival,
// at T 47: at T 46 nobody may see it yet (nothing is seen before it
// happens).
func TestBarrierCompletionStamp(t *testing.T) {
	m := New(2)
	b := m.Barrier(0, 0, 1)
	c0, c1 := m.CPUs[0], m.CPUs[1]
	c0.sel, c1.sel = SelBarrier, SelBarrier
	m.arrive(c0, b, 47)
	m.arrive(c1, b, 46)
	if b.Completed != 1 {
		t.Fatalf("%d generations completed", b.Completed)
	}
	if g := b.seenGen(46); g != 0 {
		t.Fatalf("generation %d visible at T 46, before the arrival at T 47", g)
	}
	if s := b.status(c1, 46); s != StBarWait {
		t.Fatalf("CPU 1 status at T 46 %02X, want BAR_WAIT", s)
	}
	for _, c := range m.CPUs {
		if m.events(c, 46)&EvBarrier != 0 || m.events(c, 47)&EvBarrier == 0 {
			t.Fatalf("cpu%d: BARRIER edge at T 46 %v, at T 47 %v, want only at 47", c.ID,
				m.events(c, 46)&EvBarrier != 0, m.events(c, 47)&EvBarrier != 0)
		}
	}
}

// TestRestartResetsDeviceState: Machine.Start is a reset of the CPU and of
// its state in the device. A first run leaves MASK, SELECT, an error, a
// staged byte, a latched signal and a scheduled NMI behind; the second run
// must see none of them.
func TestRestartResetsDeviceState(t *testing.T) {
	m := New(2)
	m.Connect(0, 1, 0)
	load(t, m, exit, `
  ld a,$FF
  out (MD_MASK),a
  xor a
  out (MD_SEL),a
  ld a,$77
  out (MD_DATA),a   ; staged, never committed
  ld a,CMD_TAKE
  out (MD_CMD),a    ; error on its own channel: ERR
  ld a,$22
  out (MD_SEL),a
`+exit)
	c := m.CPUs[1]
	if err := m.NMIAt(1, 1_000_000); err != nil {
		t.Fatal(err)
	}
	if stop := m.Run(10_000); stop != AllDone {
		t.Fatalf("first run: %v; errors %v", stop, m.Errors)
	}
	m.raise(c, EvSignal, c.Time())
	c.Load(0x8100, assemble(t, `
  in a,(MD_MASK)
  ld ($9000),a
  in a,(MD_SEL)
  ld ($9001),a
  in a,(MD_PEND)
  ld ($9002),a
  in a,(MD_STAT)
  ld ($9003),a      ; channel 0 (SELECT reads 0 after the reset)
  ld a,$11
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
`+exit))
	m.Errors = nil
	m.Start(1, 0x8100)
	if stop := m.Run(2_000_000); stop != AllDone {
		t.Fatalf("second run: %v; errors %v", stop, m.Errors)
	}
	r := c.RAM[:]
	if r[0x9000] != 0 || r[0x9001] != 0 || r[0x9002] != EvTxFree || r[0x9003] != StTxFree|StDelivered {
		t.Fatalf("after restart: MASK %02X, SELECT %02X, PENDING %02X, STATUS %02X; want 00 00 %02X %02X",
			r[0x9000], r[0x9001], r[0x9002], r[0x9003], EvTxFree, StTxFree|StDelivered)
	}
	if ch := m.Channel(0); len(ch.slot) != 1 || ch.slot[0] != 0x11 {
		t.Fatalf("committed element % X, want 11 (the old staged byte must be gone)", ch.slot)
	}
	if countOps(m, 1, OpNMI) != 0 || len(m.Errors) != 0 {
		t.Fatalf("%d NMIs after restart; errors %v", countOps(m, 1, OpNMI), m.Errors)
	}
}

// TestErrPerChannel: ERR belongs to the selected object. An error on
// channel 1 does not show on channel 0; the first DATA write of a new
// element clears it; ABORT clears it and drops only the selected object's
// staged bytes (a staged signal survives an ABORT on a channel).
func TestErrPerChannel(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1)
	m.Connect(1, 0, 1)
	load(t, m, `
  ld a,1
  out (MD_SEL),a
  ld a,CMD_TAKE
  out (MD_CMD),a    ; error on channel 1
  in a,(MD_STAT)
  ld ($9000),a
  xor a
  out (MD_SEL),a
  in a,(MD_STAT)
  ld ($9001),a      ; channel 0 has no error
  ld a,SEL_SIG
  out (MD_SEL),a
  ld a,2
  out (MD_DATA),a   ; staged signal for CPU 1
  ld a,1
  out (MD_SEL),a
  ld a,$55
  out (MD_DATA),a   ; a new element: clears channel 1's error
  in a,(MD_STAT)
  ld ($9002),a
  ld a,CMD_TAKE
  out (MD_CMD),a    ; error again
  ld a,CMD_ABORT
  out (MD_CMD),a    ; clears it and drops the staged $55
  in a,(MD_STAT)
  ld ($9003),a
  ld a,$66
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  ld a,SEL_SIG
  out (MD_SEL),a
  ld a,CMD_COMMIT
  out (MD_CMD),a    ; the signal staged before the ABORT
`+exit, exit)
	if stop := m.Run(10_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	r := m.CPUs[0].RAM[:]
	const free = StTxFree | StDelivered
	if r[0x9000] != StErr|free || r[0x9001] != free || r[0x9002] != free || r[0x9003] != free {
		t.Fatalf("status % X, want %02X %02X %02X %02X", r[0x9000:0x9004], StErr|free, free, free, free)
	}
	if ch := m.Channel(1); len(ch.slot) != 1 || ch.slot[0] != 0x66 {
		t.Fatalf("channel 1 element % X, want 66", ch.slot)
	}
	if len(m.CPUs[1].latch[5].sets) != 1 {
		t.Fatalf("the staged signal was lost")
	}
	if errorsContaining(m, "TAKE on channel 1") != 2 || len(m.Errors) != 2 {
		t.Fatalf("errors %q", m.Errors)
	}
}
