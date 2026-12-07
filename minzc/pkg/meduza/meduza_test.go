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
ST_RX      EQU 1
ST_TX      EQU 2
CMD_COMMIT EQU 1
`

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

const (
	nRounds = 16
	msgLen  = 4
)

// pingPong: CPU 0 sends nRounds messages of msgLen bytes from $9000 on
// channel 0 and reads each reply on channel 1 into $A000; CPU 1 adds 1 to
// every byte and sends the message back.
func pingPong(t *testing.T, w wait) *Machine {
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
  pop af
  dec a
  jr nz,loop
  di
  halt
`, msgLen)

	pong := w.setup() + fmt.Sprintf("  ld e,%d\nloop:\n  xor a\n  out (MD_SEL),a\n", nRounds) + w.rx("wrx") + fmt.Sprintf(`
  ld hl,$9000
  ld bc,%[1]d*256+MD_DATA
  inir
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
  di
  halt
`, msgLen)

	m := New(2)
	m.TraceInstr = true
	m.Connect(0, 0, 1)
	m.Connect(1, 1, 0)
	for i, src := range []string{ping, pong} {
		c := m.CPUs[i]
		install(c)
		c.Load(0x8000, assemble(t, src))
		c.Core.Reset(0x8000)
	}
	for i := 0; i < nRounds*msgLen; i++ {
		m.CPUs[0].RAM[0x9000+i] = byte(i*37 + 11)
	}
	if stop := m.Run(1_000_000); stop != AllDone {
		t.Fatalf("%v: stopped: %v; errors %v", w, stop, m.Errors)
	}
	return m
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

func TestPingPong(t *testing.T) {
	for _, w := range []wait{poll, im1, im2} {
		t.Run(w.String(), func(t *testing.T) {
			m := pingPong(t, w)
			if len(m.Errors) != 0 {
				t.Fatalf("protocol errors: %v", m.Errors)
			}
			// (a) data and order
			for i := 0; i < nRounds*msgLen; i++ {
				want := byte(i*37+11) + 1
				if got := m.CPUs[0].RAM[0xA000+i]; got != want {
					t.Fatalf("reply byte %d = %02X, want %02X", i, got, want)
				}
			}
			for n, want := range []int{nRounds, nRounds} {
				if ch := m.Channel(n); ch.Commits != want || ch.Taken != want {
					t.Fatalf("channel %d: %d commits, %d taken, want %d", n, ch.Commits, ch.Taken, want)
				}
			}
			ints := 0
			for _, e := range m.Trace {
				if e.Op == OpInt {
					ints++
				}
			}
			if w != poll && ints == 0 {
				t.Fatalf("no interrupt was taken")
			}
			// (b) a second run gives the same trace, byte for byte
			m2 := pingPong(t, w)
			if !bytes.Equal(m.TraceBytes(), m2.TraceBytes()) {
				t.Fatalf("traces differ between runs")
			}
			// (c) round-trip latency
			rtt := roundTrips(m)
			if len(rtt) != nRounds {
				t.Fatalf("%d round trips, want %d", len(rtt), nRounds)
			}
			lo, hi, sum := rtt[0], rtt[0], int64(0)
			for _, r := range rtt {
				lo, hi, sum = min(lo, r), max(hi, r), sum+r
			}
			t.Logf("%s: %d rounds of %d bytes, round trip min %d / avg %d / max %d T; %d interrupts; end T cpu0 %d cpu1 %d; %d events, trace sha256 %.16s",
				w, nRounds, msgLen, lo, sum/int64(len(rtt)), hi, ints,
				m.CPUs[0].Time(), m.CPUs[1].Time(), len(m.Trace), m.TraceHash())
		})
	}
}

// lostWakeup: CPU 1 waits for one byte with DI; IN; test; EI; HALT. CPU 0
// commits it after `pad` NOPs, which sweeps the commit across the window
// between CPU 1's IN and its EI. Reports whether CPU 1 got the byte.
func lostWakeup(t *testing.T, w wait, pad int, noEIDelay bool) (bool, Stop) {
	send := w.setup() + strings.Repeat("  nop\n", pad) + `
  xor a
  out (MD_SEL),a
  ld a,$5A
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  di
  halt
`
	recv := w.setup() + `
  ld b,8
dly:
  djnz dly
  xor a
  out (MD_SEL),a
` + w.rx("wrx") + `
  in a,(MD_DATA)
  ld ($9000),a
  ld a,$AA
  ld ($9001),a
  di
  halt
`
	m := NewWith(2, Options{Core: CoreOptions{NoEIDelay: noEIDelay}})
	m.Connect(0, 0, 1)
	for i, src := range []string{send, recv} {
		c := m.CPUs[i]
		install(c)
		c.Load(0x8000, assemble(t, src))
		c.Core.Reset(0x8000)
	}
	stop := m.Run(100_000)
	r := m.CPUs[1].RAM
	return stop == AllDone && r[0x9000] == 0x5A && r[0x9001] == 0xAA && len(m.Errors) == 0, stop
}

func TestNoLostWakeup(t *testing.T) {
	const pads = 60 // NOPs of 4 T: commit times sweep ~240 T around the window
	for _, w := range []wait{im1, im2} {
		t.Run(w.String(), func(t *testing.T) {
			for pad := 0; pad < pads; pad++ {
				if ok, stop := lostWakeup(t, w, pad, false); !ok {
					t.Fatalf("pad %d: receiver did not get the byte (%v)", pad, stop)
				}
			}
			// Negative control: without the EI delay the interrupt is taken
			// between EI and HALT, the handler returns into HALT with
			// interrupts off, and the receiver sleeps for good. The sweep
			// must hit that window, or this test proves nothing.
			var lost []int
			for pad := 0; pad < pads; pad++ {
				if ok, _ := lostWakeup(t, w, pad, true); !ok {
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
	for i := range m.CPUs {
		c := m.CPUs[i]
		install(c)
		c.Load(0x8000, assemble(t, im1.setup()+fmt.Sprintf("  ld a,%d\n  out (MD_SEL),a\n", 1-i)+im1.rx("w")+"  di\n  halt\n"))
		c.Core.Reset(0x8000)
	}
	if stop := m.Run(1_000_000); stop != Deadlock {
		t.Fatalf("stopped: %v, want deadlock", stop)
	}
}

func TestProtocolErrors(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1)
	c := m.CPUs[0]
	c.Load(0x8000, assemble(t, `
  ld a,1
  out (MD_CMD),a    ; COMMIT with nothing staged
  out (MD_DATA),a
  out (MD_CMD),a    ; OK
  out (MD_DATA),a
  out (MD_CMD),a    ; slot full
  in a,(MD_STAT)
  ld ($9000),a
  in a,(MD_ID)
  ld ($9001),a
  di
  halt
`))
	c.Core.Reset(0x8000)
	m.CPUs[1].Load(0, []byte{0xF3, 0x76}) // DI; HALT
	if stop := m.Run(10_000); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	if len(m.Errors) != 2 || !strings.Contains(m.Errors[0], "empty COMMIT") || !strings.Contains(m.Errors[1], "slot is full") {
		t.Fatalf("errors %q", m.Errors)
	}
	if s := c.RAM[0x9000]; s != StErr {
		t.Fatalf("status %02X, want ERR only", s)
	}
	if id := c.RAM[0x9001]; id != 0 {
		t.Fatalf("CPU ID %d", id)
	}
}
