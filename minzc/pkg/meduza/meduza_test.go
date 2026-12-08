package meduza

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/z80asm"
)

const header = `
MD_ID      EQU $E1
MD_SEL     EQU $E3
MD_DATA    EQU $E5
MD_STAT    EQU $E7
MD_CMD     EQU $E9
MD_MASK    EQU $EB
MD_PEND    EQU $ED
MD_CTL     EQU $E1
ST_RX      EQU 1
ST_TX      EQU 2
ST_CLOSED  EQU 4
ST_DELIV   EQU 8
ST_BARWAIT EQU $10
EV_BAR     EQU $10
EV_SIG     EQU $20
SEL_BAR0   EQU $F0
SEL_SIG    EQU $FF
SEL_INTCTL EQU $FA
SEL_TIMER  EQU $F8
EV_TIMER   EQU $08
CMD_PERIODIC EQU 8
CMD_COMMIT EQU 1
CMD_CLOSE  EQU 2
CMD_ABORT  EQU 4
CMD_TAKE   EQU 5
CMD_ARRIVE EQU 6
CTL_EXIT   EQU 1
CTL_ENABLE EQU $A5
`

// exit ends a program.
const exit = "  ld a,CTL_EXIT\n  out (MD_CTL),a\n"

func assemble(t *testing.T, src string) []byte {
	t.Helper()
	a := z80asm.NewAssembler()
	res, err := a.AssembleString(header + "  ORG $8000\n" + src)
	if err == nil && len(res.Errors) > 0 {
		err = res.Errors[0]
	}
	if err != nil {
		t.Fatalf("assemble: %v\n%s", err, src)
	}
	return res.Binary
}

// wait mode for the receive loop.
type wait int

const (
	poll wait = iota // spin on STATUS
	im1              // DI; IN STAT; test; EI; HALT under IM 1
	im2              // the same under IM 2 with the device vector
)

func (w wait) String() string { return [...]string{"poll", "im1", "im2"}[w] }

// setup is the start of every program: stack, interrupt mode, event mask.
func (w wait) setup() string {
	s := "  di\n  ld sp,$FF00\n"
	switch w {
	case im1:
		s += "  im 1\n  ld a,ST_RX\n  out (MD_MASK),a\n"
	case im2:
		s += "  ld a,$7F\n  ld i,a\n  im 2\n  ld a,ST_RX\n  out (MD_MASK),a\n"
	}
	return s
}

// rx waits until the selected channel has an element; interrupts are off after it.
func (w wait) rx(label string) string {
	if w == poll {
		return fmt.Sprintf("%[1]s:\n  in a,(MD_STAT)\n  and ST_RX\n  jr z,%[1]s\n", label)
	}
	// The window between IN and EI is where a wakeup would be lost without
	// the EI delay: the interrupt is taken only after HALT.
	return fmt.Sprintf("%[1]s:\n  di\n  in a,(MD_STAT)\n  and ST_RX\n  jr nz,%[1]s_ok\n  ei\n  halt\n  jr %[1]s\n%[1]s_ok:\n", label)
}

// install puts the interrupt handler (a bare RET, interrupts stay off) at
// $0038 and the IM 2 table entries for vectors $F0-$FE at $7FF0.
func install(c *CPU) {
	c.RAM[0x38] = 0xC9
	for v := 0xF0; v <= 0xFE; v += 2 {
		c.RAM[0x7F00+v], c.RAM[0x7F01+v] = 0x38, 0x00
	}
}

// load assembles each program at $8000 for CPU i, installs the handlers and
// starts it there.
func load(t *testing.T, m *Machine, srcs ...string) {
	t.Helper()
	for i, src := range srcs {
		c := m.CPUs[i]
		install(c)
		c.Load(0x8000, assemble(t, src))
		c.Core.Reset(0x8000)
	}
}

func countOps(m *Machine, cpu int, op byte) int {
	n := 0
	for _, e := range m.Trace {
		if int(e.CPU) == cpu && e.Op == op {
			n++
		}
	}
	return n
}

const (
	nRounds = 16
	msgLen  = 4
)

// take is how the receiver releases an element.
type take int

const (
	byTake take = iota // CMD TAKE after the bytes (the default)
	byAuto             // AutoTake: reading the last byte releases it
)

func (k take) String() string { return [...]string{"take", "auto"}[k] }

// takeCmd is the receiver's release after reading an element.
func (k take) cmd() string {
	if k == byTake {
		return "  ld a,CMD_TAKE\n  out (MD_CMD),a\n"
	}
	return ""
}

// pingPong: CPU 0 sends nRounds messages of msgLen bytes from $9000 on
// channel 0 and reads each reply on channel 1 into $A000; CPU 1 adds 1 to
// every byte and sends the message back. Channels have width msgLen.
func pingPong(t *testing.T, w wait, k take, opt Options) *Machine {
	ping := w.setup() + fmt.Sprintf(`
  ld hl,$9000
  ld de,$A000
  ld a,%d
loop:
  push af
  xor a
  out (MD_SEL),a
wtx:
  in a,(MD_STAT)
  and ST_TX
  jr z,wtx
  ld bc,%d*256+MD_DATA
  otir
  ld a,CMD_COMMIT
  out (MD_CMD),a
  ld a,1
  out (MD_SEL),a
`, nRounds, msgLen) + w.rx("wrx") + fmt.Sprintf(`
  ex de,hl
  ld bc,%d*256+MD_DATA
  inir
  ex de,hl
`, msgLen) + k.cmd() + `
  pop af
  dec a
  jr nz,loop
` + exit

	pong := w.setup() + fmt.Sprintf("  ld e,%d\nloop:\n  xor a\n  out (MD_SEL),a\n", nRounds) + w.rx("wrx") + fmt.Sprintf(`
  ld hl,$9000
  ld bc,%[1]d*256+MD_DATA
  inir
`, msgLen) + k.cmd() + fmt.Sprintf(`
  ld hl,$9000
  ld b,%[1]d
bump:
  inc (hl)
  inc hl
  djnz bump
  ld a,1
  out (MD_SEL),a
wtx:
  in a,(MD_STAT)
  and ST_TX
  jr z,wtx
  ld hl,$9000
  ld bc,%[1]d*256+MD_DATA
  otir
  ld a,CMD_COMMIT
  out (MD_CMD),a
  dec e
  jr nz,loop
`, msgLen) + exit

	m := NewWith(2, opt)
	m.TraceInstr = true
	for n := 0; n < 2; n++ {
		ch := m.Connect(n, n, 1-n)
		ch.Width, ch.AutoTake = msgLen, k == byAuto
	}
	load(t, m, ping, pong)
	for i := 0; i < nRounds*msgLen; i++ {
		m.CPUs[0].RAM[0x9000+i] = byte(i*37 + 11)
	}
	if stop := m.Run(1_000_000); stop != AllDone {
		t.Fatalf("%v/%v: stopped: %v; errors %v", w, k, stop, m.Errors)
	}
	return m
}

// checkPingPong checks data, order and the channel counts.
func checkPingPong(t *testing.T, m *Machine) {
	t.Helper()
	if len(m.Errors) != 0 {
		t.Fatalf("protocol errors: %v", m.Errors)
	}
	for i := 0; i < nRounds*msgLen; i++ {
		want := byte(i*37+11) + 1
		if got := m.CPUs[0].RAM[0xA000+i]; got != want {
			t.Fatalf("reply byte %d = %02X, want %02X", i, got, want)
		}
	}
	for n := 0; n < 2; n++ {
		if ch := m.Channel(n); ch.Commits != nRounds || ch.Taken != nRounds {
			t.Fatalf("channel %d: %d commits, %d taken, want %d", n, ch.Commits, ch.Taken, nRounds)
		}
	}
}

// roundTrips are, per round, the T-states from CPU 0's COMMIT on channel 0
// to its read of the last reply byte.
func roundTrips(m *Machine) []int64 {
	var commits, lasts []int64
	sel, reads := byte(0), 0
	for _, e := range m.Trace {
		if e.CPU != 0 {
			continue
		}
		switch {
		case e.Op == OpOut && e.Port == PortSelect:
			sel = e.Val
		case e.Op == OpOut && e.Port == PortCmd && e.Val == CmdCommit && sel == 0:
			commits = append(commits, e.T)
		case e.Op == OpIn && e.Port == PortData:
			if reads++; reads%msgLen == 0 {
				lasts = append(lasts, e.T)
			}
		}
	}
	var rtt []int64
	for i := range lasts {
		rtt = append(rtt, lasts[i]-commits[i])
	}
	return rtt
}

func rttStats(rtt []int64) (lo, avg, hi int64) {
	lo, hi = rtt[0], rtt[0]
	var sum int64
	for _, r := range rtt {
		lo, hi, sum = min(lo, r), max(hi, r), sum+r
	}
	return lo, sum / int64(len(rtt)), hi
}

func TestPingPong(t *testing.T) {
	for _, k := range []take{byTake, byAuto} {
		for _, w := range []wait{poll, im1, im2} {
			t.Run(k.String()+"/"+w.String(), func(t *testing.T) {
				m := pingPong(t, w, k, Options{})
				checkPingPong(t, m)
				ints := countOps(m, 0, OpInt) + countOps(m, 1, OpInt)
				if w != poll && ints == 0 {
					t.Fatalf("no interrupt was taken")
				}
				if m2 := pingPong(t, w, k, Options{}); !bytes.Equal(m.TraceBytes(), m2.TraceBytes()) {
					t.Fatalf("traces differ between runs")
				}
				rtt := roundTrips(m)
				if len(rtt) != nRounds {
					t.Fatalf("%d round trips, want %d", len(rtt), nRounds)
				}
				lo, avg, hi := rttStats(rtt)
				t.Logf("%s/%s: %d rounds of %d bytes, round trip min %d / avg %d / max %d T; %d interrupts; end T cpu0 %d cpu1 %d; %d events, trace sha256 %s",
					k, w, nRounds, msgLen, lo, avg, hi, ints, m.CPUs[0].Time(), m.CPUs[1].Time(), len(m.Trace), m.TraceHash())
			})
		}
	}
}

// lostWakeup: CPU 1 waits for one byte with DI; IN; test; EI; HALT. CPU 0
// commits it after `pad` NOPs, which sweeps the commit across the window
// between CPU 1's IN and its EI. Reports whether CPU 1 got the byte.
func lostWakeup(t *testing.T, w wait, pad int, opt Options) (bool, Stop) {
	send := w.setup() + strings.Repeat("  nop\n", pad) + `
  xor a
  out (MD_SEL),a
  ld a,$5A
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
` + exit
	recv := w.setup() + `
  ld b,8
dly:
  djnz dly
  xor a
  out (MD_SEL),a
` + w.rx("wrx") + `
  in a,(MD_DATA)
  ld ($9000),a
  ld a,CMD_TAKE
  out (MD_CMD),a
  ld a,$AA
  ld ($9001),a
` + exit
	m := NewWith(2, opt)
	m.Connect(0, 0, 1)
	load(t, m, send, recv)
	stop := m.Run(100_000)
	r := m.CPUs[1].RAM
	return stop == AllDone && r[0x9000] == 0x5A && r[0x9001] == 0xAA && len(m.Errors) == 0, stop
}

func TestNoLostWakeup(t *testing.T) {
	const pads = 60 // NOPs of 4 T: commit times sweep ~240 T around the window
	for _, w := range []wait{im1, im2} {
		t.Run(w.String(), func(t *testing.T) {
			for pad := 0; pad < pads; pad++ {
				if ok, stop := lostWakeup(t, w, pad, Options{}); !ok {
					t.Fatalf("pad %d: receiver did not get the byte (%v)", pad, stop)
				}
			}
			// Negative control: without the EI delay the interrupt is taken
			// between EI and HALT, the handler returns into HALT with
			// interrupts off, and the receiver sleeps for good (deadlock).
			// The sweep must hit that window, or this test proves nothing.
			var lost []int
			for pad := 0; pad < pads; pad++ {
				ok, stop := lostWakeup(t, w, pad, Options{Core: CoreOptions{NoEIDelay: true}})
				if !ok {
					if stop != Deadlock {
						t.Fatalf("pad %d without EI delay: %v, want deadlock", pad, stop)
					}
					lost = append(lost, pad)
				}
			}
			if len(lost) == 0 {
				t.Fatalf("the sweep never hit the IN..EI window")
			}
			t.Logf("%s: %d/%d pads OK with the EI delay; without it the wakeup is lost at pads %v", w, pads, pads, lost)
		})
	}
}

func TestScheduler(t *testing.T) {
	// Three CPUs running NOPs: the one with the fewest T-states goes next,
	// the lower id on a tie. CPU 1 starts 2 T later.
	m := New(3)
	m.TraceInstr = true
	m.CPUs[1].Core.Stall(2)
	m.Run(12)
	var got []string
	for _, e := range m.Trace {
		got = append(got, fmt.Sprintf("%d@%d", e.CPU, e.T))
	}
	want := "0@0 2@0 1@2 0@4 2@4 1@6 0@8 2@8 1@10"
	if s := strings.Join(got, " "); s != want {
		t.Fatalf("order %s, want %s", s, want)
	}
}

func TestDeadlock(t *testing.T) {
	// Both CPUs wait to receive from each other: nothing can wake them.
	m := New(2)
	m.Connect(0, 0, 1)
	m.Connect(1, 1, 0)
	var srcs []string
	for i := 0; i < 2; i++ {
		srcs = append(srcs, im1.setup()+fmt.Sprintf("  ld a,%d\n  out (MD_SEL),a\n", 1-i)+im1.rx("w")+exit)
	}
	load(t, m, srcs...)
	if stop := m.Run(1_000_000); stop != Deadlock {
		t.Fatalf("stopped: %v, want deadlock", stop)
	}
	// DI; HALT is no longer an exit: it is a sleep that only an NMI can end.
	m = New(1)
	load(t, m, "  di\n  halt\n"+exit)
	if stop := m.Run(1_000_000); stop != Deadlock {
		t.Fatalf("DI; HALT: %v, want deadlock", stop)
	}
}

func TestProtocolErrors(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1).Width = 2
	load(t, m, `
  ld a,1
  out (MD_CMD),a    ; COMMIT with nothing staged
  out (MD_DATA),a   ; refused: ERR is sticky
  in a,(MD_STAT)
  ld ($9002),a
  ld a,CMD_ABORT
  out (MD_CMD),a
  ld a,1
  out (MD_DATA),a
  out (MD_CMD),a    ; 1 byte on a channel of width 2
  ld a,CMD_ABORT
  out (MD_CMD),a
  ld a,1
  out (MD_DATA),a
  out (MD_DATA),a
  out (MD_CMD),a    ; OK
  out (MD_DATA),a
  out (MD_DATA),a
  out (MD_CMD),a    ; slot full
  in a,(MD_STAT)
  ld ($9000),a
  in a,(MD_ID)
  ld ($9001),a
`+exit, exit)
	if stop := m.Run(10_000); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	want := []string{"empty COMMIT", "of width 2", "slot is full"}
	if len(m.Errors) != len(want) {
		t.Fatalf("errors %q", m.Errors)
	}
	for i, w := range want {
		if !strings.Contains(m.Errors[i], w) {
			t.Fatalf("error %d %q, want %q", i, m.Errors[i], w)
		}
	}
	if ch := m.Channel(0); ch.Commits != 1 {
		t.Fatalf("%d commits", ch.Commits)
	}
	if s := m.CPUs[0].RAM[0x9000]; s != StErr {
		t.Fatalf("status %02X, want ERR only", s)
	}
	if s := m.CPUs[0].RAM[0x9002]; s&StErr == 0 || m.Refused != 1 {
		t.Fatalf("status after the refused write %02X, %d refused", s, m.Refused)
	}
	if id := m.CPUs[0].RAM[0x9001]; id != 0 {
		t.Fatalf("CPU ID %d", id)
	}
}

// TestTake: a partial read keeps the sender waiting; TAKE releases the slot
// once; an extra read or TAKE is an error; after CLOSE the receiver drains
// the element and then sees CLOSED without RX (end of stream), and the
// sender sees DELIVERED without TX_FREE.
func TestTake(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1)
	sender := `
  xor a
  out (MD_SEL),a
  ld a,$11
  out (MD_DATA),a
  ld a,$22
  out (MD_DATA),a
  ld a,$33
  out (MD_DATA),a
  ld a,$44
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  ld a,CMD_CLOSE
  out (MD_CMD),a
  in a,(MD_STAT)
  ld ($9000),a      ; closed, element in the slot
  ld de,0
w:
  inc de
  in a,(MD_STAT)
  and ST_DELIV
  jr z,w
  ld ($9002),de     ; polls until delivered
  in a,(MD_STAT)
  ld ($9001),a      ; closed and delivered
` + exit
	receiver := `
  xor a
  out (MD_SEL),a
  ld b,20
d0:
  djnz d0
w:
  in a,(MD_STAT)
  and ST_RX
  jr z,w
  in a,(MD_STAT)
  ld ($9000),a      ; RX and CLOSED
  ld hl,$9001
  ld bc,2*256+MD_DATA
  inir              ; partial read
  ld b,100
d1:
  djnz d1           ; hold the element: the sender must keep waiting
  ld bc,2*256+MD_DATA
  inir
  ld a,CMD_TAKE
  out (MD_CMD),a
  in a,(MD_STAT)
  ld ($9005),a      ; CLOSED only: end of stream
  in a,(MD_DATA)    ; error: no element
  ld a,CMD_TAKE
  out (MD_CMD),a    ; error: no element
` + exit
	load(t, m, sender, receiver)
	if stop := m.Run(100_000); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	s, r := m.CPUs[0].RAM[:], m.CPUs[1].RAM[:]
	if s[0x9000] != StClosed || s[0x9001] != StClosed|StDelivered {
		t.Fatalf("sender status %02X then %02X", s[0x9000], s[0x9001])
	}
	if r[0x9000] != StRxReady|StClosed|StUnread || r[0x9005] != StClosed {
		t.Fatalf("receiver status %02X then %02X", r[0x9000], r[0x9005])
	}
	if got := r[0x9001:0x9005]; !bytes.Equal(got, []byte{0x11, 0x22, 0x33, 0x44}) {
		t.Fatalf("data % X", got)
	}
	// delivered only after the TAKE, not after the partial or the full read
	var takeT, delivT int64 = -1, -1
	for _, e := range m.Trace {
		if e.CPU == 1 && e.Op == OpOut && e.Port == PortCmd && e.Val == CmdTake && takeT < 0 {
			takeT = e.T
		}
		if e.CPU == 0 && e.Op == OpIn && e.Port == PortStatus && e.Val&StDelivered != 0 && delivT < 0 {
			delivT = e.T
		}
	}
	if delivT < takeT {
		t.Fatalf("sender saw DELIVERED at %d, before the TAKE at %d", delivT, takeT)
	}
	if ch := m.Channel(0); ch.Commits != 1 || ch.Taken != 1 {
		t.Fatalf("%d commits, %d taken", ch.Commits, ch.Taken)
	}
	// the extra read is the error; the extra TAKE after it is refused
	if len(m.Errors) != 1 || !strings.Contains(m.Errors[0], "DATA read") || m.Refused != 1 {
		t.Fatalf("errors %q, %d refused", m.Errors, m.Refused)
	}
	t.Logf("sender polled %d times while the receiver held the element", int(s[0x9002])|int(s[0x9003])<<8)
}
