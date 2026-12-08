package meduza

import (
	"fmt"
	"testing"
)

// interestRun: CPU 1 waits for an element on channel 0 with DI; IN; EI;
// HALT and MASK = RX|CLOSED (what a receive waits for). It is also the
// receiver of channel 2, which CPU 0 closed long before, so CLOSED holds
// for good. Unarmed, that level wakes CPU 1 again and again: a busy loop.
// With channel 2 disarmed (CmdArm with no bits) it wakes once, for RX.
func interestRun(t *testing.T, disarm bool) (*Machine, int) {
	t.Helper()
	m := New(2)
	m.Connect(0, 0, 1)
	m.Connect(2, 0, 1)
	m.Connect(1, 1, 0) // CPU 1 also sends on channel 1: an idle TX_FREE
	arm := ""
	if disarm {
		arm = "  ld a,2\n  out (MD_SEL),a\n  ld a,$10\n  out (MD_CMD),a\n"
	}
	send := `
  ld a,2
  out (MD_SEL),a
  ld a,CMD_CLOSE
  out (MD_CMD),a
  ld bc,0
d:
  dec bc
  ld a,b
  or c
  jr nz,d           ; about 1.7 M T of nothing
  xor a
  out (MD_SEL),a
  ld a,$5A
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
` + exit
	recv := "  di\n  ld sp,$FF00\n  im 1\n" + arm + `
  ld a,ST_RX|ST_CLOSED
  out (MD_MASK),a
  xor a
  out (MD_SEL),a
w:
  di
  in a,(MD_STAT)
  and ST_RX
  jr nz,ok
  ei
  halt
  jr w
ok:
  ld a,$FF
  out (MD_MASK),a
  in a,(MD_CMD)     ; which channel the RX vector stands for
  ld ($9000),a
` + exit
	load(t, m, send, recv)
	if stop := m.Run(5_000_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	return m, countOps(m, 1, OpInt)
}

func TestChannelInterest(t *testing.T) {
	m, storm := interestRun(t, false)
	_, quiet := interestRun(t, true)
	if storm < 100 || quiet != 1 {
		t.Fatalf("interrupts: %d unarmed (want a storm), %d with channel 2 disarmed (want 1)", storm, quiet)
	}
	// $E9 names the RX channel (0), not the idle sender (1) or the closed one (2)
	if got := m.CPUs[1].RAM[0x9000]; got != 0 {
		t.Fatalf("$E9 read %d, want 0", got)
	}
	t.Logf("wakes while waiting: %d unarmed, %d with the closed channel disarmed", storm, quiet)
}

// TestInterestKeepsPending: disarming a channel filters INT only; PENDING
// and STATUS still show its level.
func TestInterestKeepsPending(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1)
	load(t, m, "  xor a\n  out (MD_SEL),a\n  ld a,1\n  out (MD_DATA),a\n  ld a,CMD_COMMIT\n  out (MD_CMD),a\n"+exit, `
  ld b,50
d:
  djnz d
  xor a
  out (MD_SEL),a
  ld a,$10
  out (MD_CMD),a
  in a,(MD_PEND)
  ld ($9000),a
  in a,(MD_STAT)
  ld ($9001),a
  in a,(MD_CMD)
  ld ($9002),a
`+exit)
	if stop := m.Run(100_000); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	r := m.CPUs[1].RAM[:]
	if r[0x9000]&EvRx == 0 || r[0x9001]&StRxReady == 0 || r[0x9002] != 0xFF {
		t.Fatalf("pending %02X status %02X $E9 %02X", r[0x9000], r[0x9001], r[0x9002])
	}
	if got := m.intLine(m.CPUs[1], 1<<30); got != 0 {
		t.Fatalf("INT %s with the channel disarmed", fmt.Sprintf("%02X", got))
	}
}
