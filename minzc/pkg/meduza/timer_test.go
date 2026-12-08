package meduza

import "testing"

// timerISR counts timer interrupts in $9000, records the DATA count (the
// expiries since the start) in $9001, acknowledges EV_TIMER and returns
// with EI.
const timerISR = `
  push af
  in a,(MD_DATA)
  ld ($9001),a
  ld a,EV_TIMER
  out (MD_PEND),a
  ld a,($9000)
  inc a
  ld ($9000),a
  pop af
  ei
  ret
`

// timerProg starts the timer with delay d by cmd and sleeps until n
// interrupts were counted.
func timerProg(d int, cmd string, n int) string {
	return "  ld sp,$FF00\n  im 1\n  ld a,SEL_TIMER\n  out (MD_SEL),a\n  ld a,EV_TIMER\n  out (MD_MASK),a\n" +
		dataBytes(d) + "  ld a," + cmd + "\n  out (MD_CMD),a\n  ei\nw:\n  halt\n  ld a,($9000)\n  cp " + itoa(n) + "\n  jr nz,w\n  di\n" + exit
}

func dataBytes(d int) string {
	s := ""
	for d > 0 {
		s += "  ld a," + itoa(d&0xFF) + "\n  out (MD_DATA),a\n"
		d >>= 8
	}
	return s
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	s := ""
	for ; v > 0; v /= 10 {
		s = string(rune('0'+v%10)) + s
	}
	return s
}

func timerMachine(t *testing.T, opt Options, src string) *Machine {
	t.Helper()
	m := NewWith(1, opt)
	load(t, m, src)
	m.CPUs[0].Load(0x38, assemble(t, timerISR))
	return m
}

// startAndInts are the time of the timer's start command and of CPU 0's
// interrupt acknowledges.
func startAndInts(m *Machine) (int, []int) {
	start, ints := -1, []int(nil)
	for _, e := range m.Trace {
		switch {
		case e.CPU == 0 && e.Op == OpOut && e.Port == PortCmd && start < 0:
			start = int(e.T)
		case e.CPU == 0 && e.Op == OpInt:
			ints = append(ints, int(e.T))
		}
	}
	return start, ints
}

// TestTimerPeriodic: a periodic timer of 5000 ticks interrupts at start +
// k*5000 (accepted at the next instruction boundary of the HALT), the
// count read in the handler is k, and the period is in master-clock ticks:
// the same with the CPU at half the master clock.
func TestTimerPeriodic(t *testing.T) {
	for _, k := range []int{1, 2} {
		m := timerMachine(t, Options{Core: CoreOptions{TicksPerT: k}}, timerProg(5000, "CMD_PERIODIC", 10))
		if stop := m.Run(1 << 20); stop != AllDone {
			t.Fatalf("ticks/T %d: stopped: %v; errors %v", k, stop, m.Errors)
		}
		start, ints := startAndInts(m)
		if len(ints) != 10 {
			t.Fatalf("ticks/T %d: %d interrupts", k, len(ints))
		}
		for i, at := range ints {
			due := start + (i+1)*5000
			if at < due || at > due+8*k {
				t.Fatalf("ticks/T %d: interrupt %d at %d, due %d", k, i+1, at, due)
			}
		}
		if c := m.CPUs[0].RAM[0x9001]; c != 10 {
			t.Fatalf("ticks/T %d: count in the 10th handler %d", k, c)
		}
	}
}

// TestTimerOneShot: one interrupt, then the timer is not running and the
// CPU, asleep with nothing else to wake it, is reported as deadlocked.
func TestTimerOneShot(t *testing.T) {
	m := timerMachine(t, Options{}, timerProg(3000, "CMD_COMMIT", 2))
	if stop := m.Run(1 << 20); stop != Deadlock {
		t.Fatalf("stopped: %v, want deadlock after the one expiry", stop)
	}
	start, ints := startAndInts(m)
	if len(ints) != 1 || ints[0] < start+3000 || ints[0] > start+3008 {
		t.Fatalf("interrupts %v, start %d", ints, start)
	}
}

// TestTimerMissedPeriods: under DI for about three periods the expiries
// merge into one pending edge; the count says 3. After the ACK nothing is
// pending until the next expiry. STATUS shows EXPIRED and RUNNING.
func TestTimerMissedPeriods(t *testing.T) {
	m := timerMachine(t, Options{}, `
  ld a,SEL_TIMER
  out (MD_SEL),a
  ld a,$E8
  out (MD_DATA),a
  ld a,$03
  out (MD_DATA),a   ; 1000
  ld a,CMD_PERIODIC
  out (MD_CMD),a
  ld b,240          ; about 3 100 T
d:
  djnz d
  in a,(MD_DATA)
  ld ($9010),a      ; 3 expiries
  in a,(MD_PEND)
  ld ($9011),a      ; EV_TIMER
  in a,(MD_STAT)
  ld ($9012),a      ; EXPIRED | RUNNING
  ld a,EV_TIMER
  out (MD_PEND),a
  in a,(MD_PEND)
  ld ($9013),a      ; nothing
  ld a,CMD_CLOSE
  out (MD_CMD),a
  in a,(MD_STAT)
  ld ($9014),a      ; stopped, nothing pending
  in a,(MD_DATA)
  ld ($9015),a      ; the count stays readable after the stop
`+exit)
	if stop := m.Run(1 << 20); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	r := m.CPUs[0].RAM[0x9010:0x9016]
	want := []byte{3, EvTimer, StTimerFired | StTimerRun, 0, 0, 3}
	for i := range want {
		if r[i] != want[i] {
			t.Fatalf("got % X, want % X", r, want)
		}
	}
}

// TestTimerStopKeepsExpiry: an expiry that came before CLOSE stays pending
// until acknowledged; a restart with a new delay keeps it too.
func TestTimerStopKeepsExpiry(t *testing.T) {
	m := timerMachine(t, Options{}, `
  ld a,SEL_TIMER
  out (MD_SEL),a
  ld a,100
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  ld b,30
d:
  djnz d
  ld a,$FF
  out (MD_DATA),a
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a    ; restart: 65535 ticks
  in a,(MD_PEND)
  ld ($9010),a
  in a,(MD_STAT)
  ld ($9011),a      ; EXPIRED (the old one) | RUNNING
  ld a,CMD_CLOSE
  out (MD_CMD),a
  in a,(MD_PEND)
  ld ($9012),a
  in a,(MD_STAT)
  ld ($9013),a      ; EXPIRED only
  ld a,EV_TIMER
  out (MD_PEND),a
  in a,(MD_PEND)
  ld ($9014),a
`+exit)
	if stop := m.Run(1 << 20); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	r := m.CPUs[0].RAM[0x9010:0x9015]
	want := []byte{EvTimer, StTimerFired | StTimerRun, EvTimer, StTimerFired, 0}
	for i := range want {
		if r[i] != want[i] {
			t.Fatalf("got % X, want % X", r, want)
		}
	}
}

// TestTimerIM2: the timer's IM 2 vector is $F6.
func TestTimerIM2(t *testing.T) {
	m := timerMachine(t, Options{}, "  ld a,$7F\n  ld i,a\n  im 2\n  ld sp,$FF00\n  ld a,SEL_TIMER\n  out (MD_SEL),a\n  ld a,EV_TIMER\n  out (MD_MASK),a\n"+
		dataBytes(500)+"  ld a,CMD_COMMIT\n  out (MD_CMD),a\n  ei\n  halt\n  di\n"+exit)
	if stop := m.Run(1 << 20); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	for _, e := range m.Trace {
		if e.Op == OpInt {
			if e.Val != EvTimer || intVector(e.Val) != 0xF6 {
				t.Fatalf("INT source %02X, vector %02X", e.Val, intVector(e.Val))
			}
			return
		}
	}
	t.Fatal("no interrupt")
}

// TestTimerErrors: a delay of 0, a fifth delay byte and an unknown command
// are errors (and ERR is sticky until ABORT); ABORT drops the staged bytes
// and the timer still starts afterwards.
func TestTimerErrors(t *testing.T) {
	m := timerMachine(t, Options{}, `
  ld a,SEL_TIMER
  out (MD_SEL),a
  ld a,CMD_COMMIT
  out (MD_CMD),a    ; delay 0
  ld a,CMD_ABORT
  out (MD_CMD),a
  ld a,1
  out (MD_DATA),a
  out (MD_DATA),a
  out (MD_DATA),a
  out (MD_DATA),a
  out (MD_DATA),a   ; fifth byte
  ld a,CMD_ABORT
  out (MD_CMD),a
  ld a,CMD_TAKE
  out (MD_CMD),a    ; not a timer command
  ld a,CMD_ABORT
  out (MD_CMD),a
  ld a,200
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
  in a,(MD_STAT)
  ld ($9010),a      ; RUNNING, no ERR
`+exit)
	if stop := m.Run(1 << 20); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	if len(m.Errors) != 3 || m.CPUs[0].RAM[0x9010] != StTimerRun {
		t.Fatalf("errors %v; STATUS %02X", m.Errors, m.CPUs[0].RAM[0x9010])
	}
}

// TestTimerStartResets: Start stops the CPU's timer and drops its pending
// expiry.
func TestTimerStartResets(t *testing.T) {
	m := timerMachine(t, Options{}, "  ld a,SEL_TIMER\n  out (MD_SEL),a\n  ld a,50\n  out (MD_DATA),a\n  ld a,CMD_PERIODIC\n  out (MD_CMD),a\nspin:\n  jr spin\n")
	m.Run(500)
	c := m.CPUs[0]
	if m.events(c, c.Time())&EvTimer == 0 {
		t.Fatal("no expiry before the restart")
	}
	c.Load(0x9000, assembleAt(t, 0x9000, "  ld a,SEL_TIMER\n  out (MD_SEL),a\n  in a,(MD_STAT)\n  ld ($9100),a\n  in a,(MD_PEND)\n  ld ($9101),a\n"+exit))
	m.Start(0, 0x9000)
	if stop := m.Run(1 << 20); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	if r := c.RAM[0x9100:0x9102]; r[0] != 0 || r[1] != 0 {
		t.Fatalf("after Start: STATUS %02X, PENDING %02X", r[0], r[1])
	}
}

// TestTimerAckSameTick: an expiry and an ACK with the same stamp: the
// expiry wins (as for every latched edge), and the next ACK clears it.
func TestTimerAckSameTick(t *testing.T) {
	m := New(1)
	c := m.CPUs[0]
	c.sel = SelTimer
	m.timerWrite(c, 100, 0)
	m.timerCmd(c, CmdPeriodic, 0)
	m.ack(c, EvTimer, 200)
	if m.events(c, 200)&EvTimer == 0 {
		t.Fatal("expiry at 200 lost to an ACK at 200")
	}
	m.ack(c, EvTimer, 201)
	if m.events(c, 299)&EvTimer != 0 || m.events(c, 300)&EvTimer == 0 {
		t.Fatal("after the ACK at 201: pending before 300, or not at 300")
	}
}

// TestNanzTimer: the library starts a periodic timer of 2000 ticks, waits
// for five expiries (polling, and sleeping in HALT with one interrupt per
// expiry), reads the count and stops the timer; a start with 0 ticks is
// rejected.
func TestNanzTimer(t *testing.T) {
	src := `import meduza.chan { * }
global res: [u8; 4]
fun main() -> void {
    SLEEP
    res[0] = md_timer_start(u32(0), 1)
    res[1] = md_timer_start(u32(2000), 1)
    var i: u8 = 0
    while i < 5 {
        md_timer_wait()
        i = i + 1
    }
    res[2] = md_timer_count()
    md_timer_stop()
    res[3] = md_status(MD_SEL_TIMER)
    md_exit()
}
`
	for _, sleep := range []bool{false, true} {
		m := New(1)
		syms := loadNanz(t, m, sleepMode(src, sleep))
		if stop := m.Run(1 << 20); stop != AllDone {
			t.Fatalf("sleep %v: stopped: %v; errors %v", sleep, stop, m.Errors)
		}
		r := m.CPUs[0].RAM[syms[0]["res"] : syms[0]["res"]+4]
		if r[0] != 2 || r[1] != 0 || r[2] != 5 || r[3] != 0 || len(m.Errors) != 0 {
			t.Fatalf("sleep %v: results % X; errors %v", sleep, r, m.Errors)
		}
		if n := countOps(m, 0, OpInt); sleep && n != 5 || !sleep && n != 0 {
			t.Fatalf("sleep %v: %d interrupts", sleep, n)
		}
	}
}
