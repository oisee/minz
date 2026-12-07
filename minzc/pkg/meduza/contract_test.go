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
