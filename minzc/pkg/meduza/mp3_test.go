package meduza

import (
	"fmt"
	"strings"
	"testing"
)

func TestLatchSetWins(t *testing.T) {
	var l latch
	l.set(100)
	l.ack(100) // same stamp: the set wins
	if !l.visible(100) {
		t.Fatalf("set and ACK at the same T: set lost")
	}
	l.ack(101)
	if l.visible(1 << 30) {
		t.Fatalf("ACK after the set did not clear it")
	}
	l.set(200) // a set the ACKing CPU cannot see yet survives
	l.ack(150)
	if l.visible(199) || !l.visible(200) {
		t.Fatalf("future set: visible(199)=%v visible(200)=%v", l.visible(199), l.visible(200))
	}
	l.set(120) // a lagging CPU's set stamped before the ACK at 150: covered by it
	if l.visible(149) {
		t.Fatalf("a set stamped before an ACK survived it")
	}
}

// waitSig waits for the signal edge without losing it: check the latch
// with interrupts off, then EI; HALT (the edge stays latched until ACK).
const waitSig = `
ws:
  di
  in a,(MD_PEND)
  and EV_SIG
  jr nz,ws_ok
  ei
  halt
  jr ws
ws_ok:
`

func sigSetup() string {
	return "  di\n  ld sp,$FF00\n  im 1\n  ld a,EV_SIG\n  out (MD_MASK),a\n"
}

// TestSignalAckWindow sweeps a second signal across the receiver's
// check / ACK / EI / HALT sequence. The edges coalesce until ACK, so the
// second signal is lost exactly when it is stamped before the ACK of the
// first; at the same stamp the set wins. Every run must follow that rule.
func TestSignalAckWindow(t *testing.T) {
	recv := sigSetup() + "  ld e,0\nloop:\n" + strings.ReplaceAll(waitSig, "ws", "w") + `
  ld a,EV_SIG
  out (MD_PEND),a   ; ACK
  inc e
  ld a,e
  cp 2
  jr nz,loop
  ld ($9000),a
` + exit
	sig := "  ld a,SEL_SIG\n  out (MD_SEL),a\n  ld a,2\n  out (MD_DATA),a\n  ld a,CMD_COMMIT\n  out (MD_CMD),a\n"
	runs, kept, lost, equal := 0, 0, 0, 0
	for s := 0; s < seeds(); s++ {
		for pad := 0; pad < 40; pad++ {
			var opt Options
			if s > 0 {
				opt.Perturb = &Perturb{Seed: uint64(s), MaxDelay: 3}
			}
			m := NewWith(2, opt)
			load(t, m, "  ld sp,$FF00\n"+sig+strings.Repeat("  nop\n", pad)+sig+exit, recv)
			stop := m.Run(100_000)
			var sigT []int64
			ackT := int64(-1)
			for _, e := range m.Trace {
				if e.CPU == 0 && e.Op == OpOut && e.Port == PortCmd {
					sigT = append(sigT, e.T)
				}
				if e.CPU == 1 && e.Op == OpOut && e.Port == PortPend && ackT < 0 {
					ackT = e.T
				}
			}
			got := stop == AllDone && m.CPUs[1].RAM[0x9000] == 2
			want := sigT[1] >= ackT
			if got != want || len(m.Errors) != 0 {
				t.Fatalf("seed %d pad %d: signal 2 at %d, first ACK at %d: received both %v (%v), want %v; errors %v",
					s, pad, sigT[1], ackT, got, stop, want, m.Errors)
			}
			if sigT[1] == ackT {
				equal++
			}
			if got {
				kept++
			} else {
				lost++
			}
			runs++
		}
	}
	t.Logf("%d runs: second signal kept %d, coalesced %d; set and ACK at the same T in %d", runs, kept, lost, equal)
}

// barrierLoop: CPUs 0-2 pass barrier 0 iters times; CPU 2 lags by lag
// DJNZ loops each time. Every CPU checks that the generation it sees after
// the barrier equals its own pass count.
func barrierLoop(t *testing.T, iters, lag int, opt Options) *Machine {
	prog := func(l int) string {
		return "  di\n  ld sp,$FF00\n  im 1\n  ld a,EV_BAR\n  out (MD_MASK),a\n" + fmt.Sprintf(`
  ld de,%d
  ld a,SEL_BAR0
  out (MD_SEL),a
loop:
  ld b,%d
d:
  djnz d
  ld a,CMD_ARRIVE
  out (MD_CMD),a
w:
  di
  ld a,EV_BAR
  out (MD_PEND),a   ; ACK the stale edge before the check
  in a,(MD_STAT)
  and ST_BARWAIT
  jr z,done
  ei
  halt
  jr w
done:
  in a,(MD_DATA)    ; generation as seen
  ld hl,$9000
  inc (hl)
  cp (hl)
  jr z,ok
  ld a,1
  ld ($9001),a
ok:
  dec de
  ld a,d
  or e
  jr nz,loop
`, iters, l) + exit
	}
	m := NewWith(3, opt)
	m.Barrier(0, 0, 1, 2)
	load(t, m, prog(1), prog(1), prog(lag))
	if stop := m.Run(1 << 30); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	return m
}

func TestBarrierLoop(t *testing.T) {
	const iters = 1000
	for s := 0; s < seeds(); s++ {
		var opt Options
		if s > 0 {
			opt.Perturb = &Perturb{Seed: uint64(s), MaxDelay: 7}
		}
		m := barrierLoop(t, iters, 40, opt)
		if len(m.Errors) != 0 {
			t.Fatalf("seed %d: errors %v", s, m.Errors)
		}
		if b := m.bar[0]; b.Completed != iters {
			t.Fatalf("seed %d: %d generations, want %d", s, b.Completed, iters)
		}
		for i, c := range m.CPUs {
			if c.RAM[0x9001] != 0 || c.RAM[0x9000] != byte(iters%256) {
				t.Fatalf("seed %d cpu%d: generation mismatch flag %d, passes %d", s, i, c.RAM[0x9001], c.RAM[0x9000])
			}
		}
		if s == 0 {
			t.Logf("%d generations; interrupts (sleeps woken) cpu0 %d cpu1 %d cpu2 %d; end T %d",
				iters, countOps(m, 0, OpInt), countOps(m, 1, OpInt), countOps(m, 2, OpInt), m.CPUs[2].Time())
		}
		if countOps(m, 0, OpInt) == 0 {
			t.Fatalf("seed %d: the fast CPU never slept: the lag did not lag", s)
		}
	}
}

// TestMaskHidesNotLoses: a signal arriving while masked raises no interrupt,
// also not when the mask is opened and closed again with interrupts off;
// opening it before EI; HALT delivers it exactly once.
func TestMaskHidesNotLoses(t *testing.T) {
	recv := `
  di
  ld sp,$FF00
  im 1
  xor a
  out (MD_MASK),a
  ei
  ld b,60
spin:
  djnz spin           ; the signal arrives here, masked
  di
  ld a,EV_SIG
  out (MD_MASK),a
  xor a
  out (MD_MASK),a     ; closed again before EI
  ei
  nop
  nop
  nop
  di
  ld a,EV_SIG
  out (MD_MASK),a
  ei
  halt                ; must wake at once
  ld a,$77
  ld ($9000),a
` + exit
	send := "  ld a,SEL_SIG\n  out (MD_SEL),a\n  ld a,2\n  out (MD_DATA),a\n  ld a,CMD_COMMIT\n  out (MD_CMD),a\n" + exit
	m := New(2)
	load(t, m, send, recv)
	if stop := m.Run(100_000); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	if m.CPUs[1].RAM[0x9000] != 0x77 || countOps(m, 1, OpInt) != 1 {
		t.Fatalf("marker %02X, %d interrupts, want 1", m.CPUs[1].RAM[0x9000], countOps(m, 1, OpInt))
	}
	var lastMask, intT, sigT int64
	for _, e := range m.Trace {
		switch {
		case e.CPU == 1 && e.Op == OpOut && e.Port == PortMask:
			lastMask = e.T
		case e.CPU == 1 && e.Op == OpInt:
			intT = e.T
		case e.CPU == 0 && e.Op == OpOut && e.Port == PortCmd:
			sigT = e.T
		}
	}
	if !(sigT < lastMask && lastMask < intT) {
		t.Fatalf("signal at %d, last mask write at %d, interrupt at %d", sigT, lastMask, intT)
	}
	if !m.CPUs[1].latch[5].visible(1 << 30) {
		t.Fatalf("the edge is gone without an ACK")
	}
}

// TestBroadcast: CPU 0 signals CPUs 1-8 with one two-byte element.
func TestBroadcast(t *testing.T) {
	m := New(9)
	srcs := []string{"  ld a,SEL_SIG\n  out (MD_SEL),a\n  ld a,$FE\n  out (MD_DATA),a\n  ld a,$01\n  out (MD_DATA),a\n  ld a,CMD_COMMIT\n  out (MD_CMD),a\n" + exit}
	for i := 1; i < 9; i++ {
		srcs = append(srcs, sigSetup()+waitSig+"  in a,(MD_ID)\n  ld ($9000),a\n"+exit)
	}
	load(t, m, srcs...)
	if stop := m.Run(100_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	for i := 1; i < 9; i++ {
		if m.CPUs[i].RAM[0x9000] != byte(i) {
			t.Fatalf("cpu%d did not get the signal", i)
		}
	}
	if m.CPUs[0].latch[5].visible(1 << 30) {
		t.Fatalf("the sender signalled itself")
	}
}

// TestBarrierSubset: barrier 1 holds CPUs 1 and 3 only; CPUs 0 and 2 get no
// barrier events; arrivals by a non-member and a second arrival are errors.
func TestBarrierSubset(t *testing.T) {
	member := `
  ld a,SEL_BAR0+1
  out (MD_SEL),a
  ld e,50
loop:
  ld a,CMD_ARRIVE
  out (MD_CMD),a
w:
  in a,(MD_STAT)
  and ST_BARWAIT
  jr nz,w
  dec e
  jr nz,loop
` + exit
	m := New(4)
	m.Barrier(1, 1, 3)
	load(t, m, "  ld b,0\nd:\n  djnz d\n"+exit, member, "  ld b,0\nd:\n  djnz d\n"+exit, member)
	if stop := m.Run(1 << 24); stop != AllDone || len(m.Errors) != 0 {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	if m.bar[1].Completed != 50 {
		t.Fatalf("%d generations", m.bar[1].Completed)
	}
	for _, i := range []int{0, 2} {
		if m.CPUs[i].latch[4].visible(1 << 30) {
			t.Fatalf("cpu%d got a barrier event", i)
		}
	}

	m = New(3)
	m.Barrier(0, 0, 1)
	arrive := "  ld a,SEL_BAR0\n  out (MD_SEL),a\n  ld a,CMD_ARRIVE\n  out (MD_CMD),a\n"
	load(t, m, arrive+arrive+exit, "  ld b,0\nd:\n  djnz d\n"+exit, arrive+exit)
	m.Run(1 << 20)
	if len(m.Errors) != 2 || !strings.Contains(m.Errors[0], "non-member") && !strings.Contains(m.Errors[1], "non-member") ||
		!strings.Contains(strings.Join(m.Errors, ";"), "second arrival") {
		t.Fatalf("errors %q", m.Errors)
	}
}

// TestPrematureEI: an ISR that returns with EI; RETI while RX still holds
// is entered again at once (level INT); the handler counts entries and
// masks the source on the fifth.
func TestPrematureEI(t *testing.T) {
	isr := `
  push af
  ld a,($9000)
  inc a
  ld ($9000),a
  cp 5
  jr nz,r
  xor a
  out (MD_MASK),a
r:
  pop af
  ei
  reti
`
	recv := im1.setup() + `
  ei
w:
  ld a,($9000)
  cp 5
  jr nz,w
` + exit
	send := "  xor a\n  out (MD_SEL),a\n  out (MD_DATA),a\n  ld a,CMD_COMMIT\n  out (MD_CMD),a\n" + exit
	m := New(2)
	m.Connect(0, 0, 1)
	load(t, m, send, recv)
	m.CPUs[1].Load(0x38, assemble(t, isr))
	if stop := m.Run(100_000); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	if n := countOps(m, 1, OpInt); n != 5 {
		t.Fatalf("%d entries, want 5", n)
	}
}
