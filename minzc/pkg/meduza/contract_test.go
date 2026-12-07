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
