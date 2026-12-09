package meduza

import (
	"bytes"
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
// follows publishes nothing (a whole element or nothing, ADR 0059 §4): ERR
// is sticky and the COMMIT is refused (fail-stop). A signal of 3 bytes is
// dropped the same way.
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
  out (MD_CMD),a    ; refused: must publish nothing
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
	// each error is reported once; the COMMITs after it are refused, not new errors
	if errorsContaining(m, "longer than 256 bytes") != 1 || errorsContaining(m, "signal element longer than 2 bytes") != 1 ||
		len(m.Errors) != 2 || m.Refused != 2 {
		t.Fatalf("errors %q, %d refused", m.Errors, m.Refused)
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
  out (MD_DATA),a   ; refused: the error is sticky until ABORT
  in a,(MD_STAT)
  ld ($9002),a
  ld a,CMD_TAKE
  out (MD_CMD),a    ; refused too
  ld a,CMD_ABORT
  out (MD_CMD),a    ; clears it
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
	if r[0x9000] != StErr|free || r[0x9001] != free || r[0x9002] != StErr|free || r[0x9003] != free {
		t.Fatalf("status % X, want %02X %02X %02X %02X", r[0x9000:0x9004], StErr|free, free, StErr|free, free)
	}
	if ch := m.Channel(1); len(ch.slot) != 1 || ch.slot[0] != 0x66 {
		t.Fatalf("channel 1 element % X, want 66", ch.slot)
	}
	if len(m.CPUs[1].latch[5].sets) != 1 {
		t.Fatalf("the staged signal was lost")
	}
	if errorsContaining(m, "TAKE on channel 1") != 1 || len(m.Errors) != 1 || m.Refused != 2 {
		t.Fatalf("errors %q, %d refused", m.Errors, m.Refused)
	}
}

// TestIM2Vectors: every event source has its own IM 2 handler, which
// records its vector and masks its source. With RX, TX_FREE, CLOSED,
// BARRIER and SIGNAL pending at once the handlers must run in priority
// order (lowest bit first) with vectors $F0 + 2·bit; a wrong vector runs
// the wrong handler.
func TestIM2Vectors(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1) // TX_FREE for CPU 0
	m.Connect(1, 1, 0) // RX for CPU 0
	m.Connect(2, 1, 0) // CLOSED for CPU 0
	m.Barrier(0, 0)    // CPU 0 alone: its arrival completes a generation
	const cur = 0x9100 // the mask the handlers update
	load(t, m, `
  di
  ld sp,$FF00
  ld a,$7F
  ld i,a
  im 2
  ld b,0
dl:
  djnz dl           ; let CPU 1 commit, close and signal
  ld a,SEL_BAR0
  out (MD_SEL),a
  ld a,CMD_ARRIVE
  out (MD_CMD),a
  ld hl,$9000
  ld a,$37
  ld ($9100),a
  out (MD_MASK),a
  ei
wt:
  ld a,($9100)
  or a
  jr nz,wt
  di
`+exit, `
  ld a,1
  out (MD_SEL),a
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  ld a,2
  out (MD_SEL),a
  ld a,CMD_CLOSE
  out (MD_CMD),a
  ld a,SEL_SIG
  out (MD_SEL),a
  ld a,1
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
`+exit)
	c := m.CPUs[0]
	for b := 0; b < 6; b++ {
		v := 0xF0 + 2*b
		h := 0x6000 + 32*b
		c.RAM[0x7F00+v], c.RAM[0x7F01+v] = byte(h), byte(h>>8)
		c.Load(uint16(h), []byte{
			0x3E, byte(v), // ld a,v
			0x77,                       // ld (hl),a
			0x23,                       // inc hl
			0x3A, cur & 0xFF, cur >> 8, // ld a,(cur)
			0xE6, ^byte(1 << b), // and ~bit
			0x32, cur & 0xFF, cur >> 8, // ld (cur),a
			0xD3, PortMask, // out (MD_MASK),a
			0xFB,       // ei
			0xED, 0x4D, // reti
		})
	}
	if stop := m.Run(100_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	want := []byte{0xF0, 0xF2, 0xF4, 0xF8, 0xFA}
	if got := c.RAM[0x9000:0x9005]; !bytes.Equal(got, want) || len(m.Errors) != 0 {
		t.Fatalf("handlers ran for vectors % X, want % X; errors %v", got, want, m.Errors)
	}
}

// TestSignalErrors: an empty signal is an error and signals nobody.
func TestSignalErrors(t *testing.T) {
	m := New(2)
	load(t, m, `
  ld a,SEL_SIG
  out (MD_SEL),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  in a,(MD_STAT)
  ld ($9000),a
`+exit, exit)
	if stop := m.Run(10_000); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	for _, c := range m.CPUs {
		if len(c.latch[5].sets) != 0 {
			t.Fatalf("cpu%d got an empty signal", c.ID)
		}
	}
	if m.CPUs[0].RAM[0x9000] != StErr || errorsContaining(m, "empty signal") != 1 || len(m.Errors) != 1 {
		t.Fatalf("status %02X, errors %q", m.CPUs[0].RAM[0x9000], m.Errors)
	}
}

// TestCommitAfterClose: COMMIT on a closed channel is an error and
// publishes nothing.
func TestCommitAfterClose(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1)
	load(t, m, `
  xor a
  out (MD_SEL),a
  ld a,CMD_CLOSE
  out (MD_CMD),a
  ld a,$11
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  in a,(MD_STAT)
  ld ($9000),a
`+exit, exit)
	if stop := m.Run(10_000); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	if ch := m.Channel(0); ch.Commits != 0 || ch.slot != nil {
		t.Fatalf("%d commits after CLOSE", ch.Commits)
	}
	// closed: no TX_FREE; the slot is empty: DELIVERED
	if s := m.CPUs[0].RAM[0x9000]; s != StErr|StClosed|StDelivered || errorsContaining(m, "COMMIT on closed channel 0") != 1 || len(m.Errors) != 1 {
		t.Fatalf("status %02X, errors %q", s, m.Errors)
	}
}

// TestReceiverCannotSend: DATA write, COMMIT and CLOSE by the receiving
// end are errors with no effect on the channel.
func TestReceiverCannotSend(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1)
	load(t, m, exit, `
  xor a
  out (MD_SEL),a
  ld a,$11
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  ld a,CMD_CLOSE
  out (MD_CMD),a
  in a,(MD_STAT)
  ld ($9000),a
`+exit)
	if stop := m.Run(10_000); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	if ch := m.Channel(0); ch.Commits != 0 || ch.slot != nil || ch.closed {
		t.Fatalf("receiver changed the channel: %d commits, closed %v", ch.Commits, ch.closed)
	}
	if s := m.CPUs[1].RAM[0x9000]; s != StErr {
		t.Fatalf("receiver status %02X, want ERR only", s)
	}
	// the first misuse is the error; COMMIT and CLOSE after it are refused
	if errorsContaining(m, "DATA write on 00, not a channel this CPU sends on") != 1 || len(m.Errors) != 1 || m.Refused != 2 {
		t.Fatalf("errors %q, %d refused", m.Errors, m.Refused)
	}
}

// TestLoopback: both ends of a channel on one CPU work as a loopback.
func TestLoopback(t *testing.T) {
	m := New(1)
	m.Connect(0, 0, 0)
	load(t, m, `
  xor a
  out (MD_SEL),a
  in a,(MD_STAT)
  ld ($9000),a      ; empty: TX_FREE, DELIVERED
  ld a,$5A
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  in a,(MD_STAT)
  ld ($9001),a      ; full: RX only
  in a,(MD_DATA)
  ld ($9002),a
  ld a,CMD_TAKE
  out (MD_CMD),a
  in a,(MD_STAT)
  ld ($9003),a      ; empty again
`+exit)
	if stop := m.Run(10_000); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	want := []byte{StTxFree | StDelivered, StRxReady | StUnread, 0x5A, StTxFree | StDelivered}
	if got := m.CPUs[0].RAM[0x9000:0x9004]; !bytes.Equal(got, want) || len(m.Errors) != 0 {
		t.Fatalf("loopback % X, want % X; errors %v", got, want, m.Errors)
	}
}

// TestArgumentValidation: Connect and Barrier refuse ids outside the
// machine and numbers outside their range (a panic, like a channel
// connected twice), instead of wrapping silently.
func TestArgumentValidation(t *testing.T) {
	for name, f := range map[string]func(m *Machine){
		"channel number":       func(m *Machine) { m.Connect(NumChannels, 0, 1) },
		"negative channel":     func(m *Machine) { m.Connect(-1, 0, 1) },
		"sender id":            func(m *Machine) { m.Connect(0, 2, 1) },
		"receiver id":          func(m *Machine) { m.Connect(0, 0, -1) },
		"barrier number":       func(m *Machine) { m.Barrier(NumBarriers, 0, 1) },
		"barrier member":       func(m *Machine) { m.Barrier(0, 0, 2) },
		"member above 15":      func(m *Machine) { m.Barrier(0, 0, 16) },
		"barrier without CPUs": func(m *Machine) { m.Barrier(0) },
		"negative barrier":     func(m *Machine) { m.Barrier(-1, 0) },
		"negative member":      func(m *Machine) { m.Barrier(0, -1) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: accepted", name)
				}
			}()
			f(New(2))
		}()
	}
}

// TestCloseDropsStaged: CLOSE drops the sender's staged, uncommitted bytes
// (they could never be published).
func TestCloseDropsStaged(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1)
	load(t, m, `
  xor a
  out (MD_SEL),a
  ld a,$11
  out (MD_DATA),a
  ld a,CMD_CLOSE
  out (MD_CMD),a
`+exit, exit)
	if stop := m.Run(10_000); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	if len(m.CPUs[0].tx[0]) != 0 || len(m.Errors) != 0 {
		t.Fatalf("staged after CLOSE: % X; errors %v", m.CPUs[0].tx[0], m.Errors)
	}
}
