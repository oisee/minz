package meduza

import "testing"

// TestStickyErrSurvivesISR: the foreground's COMMIT fails (slot full) and,
// before the foreground reads STATUS, an interrupt handler starts a new
// element on the same channel. With ERR cleared by the start of the next
// operation (the earlier contract) the foreground would read a clean
// STATUS and never learn its element was lost; sticky ERR keeps it, and the
// handler's write is refused (fail-stop) instead of mixing into the
// foreground's channel.
func TestStickyErrSurvivesISR(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1)
	sender := `
  di
  ld sp,$FF00
  im 1
  xor a
  out (MD_SEL),a
  ld a,$11
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a    ; element 1: the receiver never takes it
  ld a,$AA
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a    ; slot full: ERR
  ld a,EV_SIG
  out (MD_MASK),a
  ei
w:
  ld a,($9001)
  or a
  jr z,w            ; until the handler ran
  di
  in a,(MD_STAT)
  ld ($9000),a      ; the foreground's view of its COMMIT
` + exit
	isr := `
  push af
  ld a,$BB
  out (MD_DATA),a   ; a new element on the same channel
  ld a,EV_SIG
  out (MD_PEND),a
  xor a
  out (MD_MASK),a
  ld a,1
  ld ($9001),a
  pop af
  ei
  ret
`
	signaller := "  ld b,40\nd:\n  djnz d\n  ld a,SEL_SIG\n  out (MD_SEL),a\n  ld a,1\n  out (MD_DATA),a\n  ld a,CMD_COMMIT\n  out (MD_CMD),a\n" + exit
	load(t, m, sender, signaller)
	m.CPUs[0].Load(0x38, assemble(t, isr))
	if stop := m.Run(100_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	if countOps(m, 0, OpInt) != 1 {
		t.Fatalf("the handler did not run")
	}
	if s := m.CPUs[0].RAM[0x9000]; s&StErr == 0 {
		t.Fatalf("STATUS %02X: the handler erased the foreground's error", s)
	}
	if len(m.CPUs[0].tx[0]) != 0 || m.Refused != 1 || len(m.Errors) != 1 {
		t.Fatalf("staged % X, %d refused, errors %q: the handler's byte must be refused", m.CPUs[0].tx[0], m.Refused, m.Errors)
	}
}

// TestEvErr: a protocol error raises EV_ERR (PENDING bit 6, IM 2 vector
// $FC); ACK clears it; a refused operation raises nothing new; with EV_ERR
// in MASK, EI; HALT after a failing operation wakes at once.
func TestEvErr(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1)
	load(t, m, `
  di
  ld sp,$FF00
  ld a,$7F
  ld i,a
  im 2
  xor a
  out (MD_SEL),a
  ld a,CMD_TAKE
  out (MD_CMD),a    ; the sender takes: error
  in a,(MD_PEND)
  ld ($9000),a      ; EV_ERR set
  ld a,$40
  out (MD_PEND),a   ; ACK
  ld a,CMD_TAKE
  out (MD_CMD),a    ; refused: no new event
  in a,(MD_PEND)
  ld ($9001),a
  ld a,CMD_ABORT
  out (MD_CMD),a
  ld a,$40
  out (MD_MASK),a
  ld a,CMD_CLOSE
  out (MD_CMD),a
  ld a,$11
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a    ; COMMIT on a closed channel: error, EV_ERR
  ei
  halt              ; wakes on EV_ERR
  ld a,$77
  ld ($9002),a
`+exit, exit)
	c := m.CPUs[0]
	for v := 0xF0; v <= 0xFE; v += 2 { // handler: record the vector, mask all, return
		h := uint16(0x0100 + (v-0xF0)*16)
		c.RAM[0x7F00+v], c.RAM[0x7F01+v] = byte(h), byte(h>>8)
		c.Load(h, []byte{0x3E, byte(v), 0x32, 0x03, 0x90, 0xAF, 0xD3, PortMask, 0xC9})
	}
	if stop := m.Run(100_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	r := c.RAM[:]
	if r[0x9000]&EvErr == 0 || r[0x9001]&EvErr != 0 || r[0x9002] != 0x77 || r[0x9003] != 0xFC {
		t.Fatalf("pending %02X then %02X, woke %02X, vector %02X", r[0x9000], r[0x9001], r[0x9002], r[0x9003])
	}
	if len(m.Errors) != 2 || m.Refused != 1 {
		t.Fatalf("errors %q, %d refused", m.Errors, m.Refused)
	}
}
