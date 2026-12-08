package meduza

// Per-CPU timer (ADR 0059, "Interrupt sources"). Each CPU has one timer,
// SELECT $F8, that only it can reach. It counts master-clock ticks, so its
// period does not change with the CPU's clock or with stalls.
//
//	DATA write  stage the delay, little endian, 1-4 bytes (missing high
//	            bytes are 0): ticks from the command to the first expiry,
//	            and the period of a periodic timer
//	CMD 1       COMMIT: start a one-shot timer with the staged delay
//	CMD 8       PERIODIC: start a periodic timer (expiries at
//	            now + d, now + 2d, ...)
//	CMD 2       CLOSE: stop the timer (an expiry already latched stays)
//	CMD 4       ABORT: drop the staged bytes, clear ERR (the timer runs on)
//	DATA read   the number of expiries since the last start, mod 256 (an
//	            interrupt handler sees how many periods it missed)
//	STATUS      bit 0 EXPIRED (= PENDING bit 3), bit 1 RUNNING, bit 7 ERR
//
// A start replaces the running timer and clears the staged bytes; the
// delay must be 1 to 2^32-1. Each expiry sets the latched edge EV_TIMER
// (bit 3 of PENDING/MASK, IM 2 vector $F6), acknowledged like the other
// edges; expiries that come before the acknowledgement merge into one
// pending edge, and the DATA count says how many there were.
//
// The schedule is a function of time, not a list of expiries: a periodic
// timer adds nothing per period, and the deadlock check sees its future
// expiries. A start or stop moves expiries already passed into the
// ordinary latch, so they stay pending until acknowledged.

const (
	SelTimer     = 0xF8
	CmdPeriodic  = 8
	EvTimer      = 1 << 3
	StTimerFired = 1 << 0
	StTimerRun   = 1 << 1
)

const timerBit = 3 // EvTimer's bit, the index of its latch

type timer struct {
	stage  []byte
	start  int // time of the start command
	first  int // first expiry
	period int // 0: one-shot
	on     bool
}

// lastFire is the latest expiry at or before now, if any.
func (t *timer) lastFire(now int) (int, bool) {
	if !t.on || now < t.first {
		return 0, false
	}
	if t.period == 0 {
		return t.first, true
	}
	return t.first + (now-t.first)/t.period*t.period, true
}

// fires is the number of expiries at or before now since the start.
func (t *timer) fires(now int) int {
	if !t.on || now < t.first {
		return 0
	}
	if t.period == 0 {
		return 1
	}
	return (now-t.first)/t.period + 1
}

// timerPending reports whether the running schedule has an expiry at or
// before now that the latest acknowledgement did not cover.
func (m *Machine) timerPending(c *CPU, now int) bool {
	f, ok := c.tmr.lastFire(now)
	return ok && f >= c.latch[timerBit].acked
}

// timerStop ends the running schedule at time now: its last expiry, if
// any, goes into the latch, so it stays pending until acknowledged.
func (m *Machine) timerStop(c *CPU, now int) {
	if f, ok := c.tmr.lastFire(now); ok {
		c.latch[timerBit].set(f)
	}
	c.count = c.tmr.fires(now)
	c.tmr.on = false
}

func (m *Machine) timerWrite(c *CPU, v byte, now int) {
	if len(c.tmr.stage) >= 4 {
		m.fail(c, now, "timer delay longer than 4 bytes")
		return
	}
	c.tmr.stage = append(c.tmr.stage, v)
}

func (m *Machine) timerCmd(c *CPU, v byte, now int) {
	switch v {
	case CmdCommit, CmdPeriodic:
		d := 0
		for i := len(c.tmr.stage) - 1; i >= 0; i-- {
			d = d<<8 | int(c.tmr.stage[i])
		}
		c.tmr.stage = nil
		if d == 0 {
			m.fail(c, now, "timer started with a delay of 0")
			return
		}
		m.timerStop(c, now)
		c.count = 0
		c.tmr = timer{start: now, first: now + d, on: true}
		if v == CmdPeriodic {
			c.tmr.period = d
		}
	case CmdClose:
		m.timerStop(c, now)
	default:
		m.fail(c, now, "command %d on the timer", v)
	}
}

func (m *Machine) timerRead(c *CPU, now int) byte {
	if c.tmr.on {
		return byte(c.tmr.fires(now))
	}
	return byte(c.count)
}

func (m *Machine) timerStatus(c *CPU, now int) byte {
	var s byte
	if c.latch[timerBit].visible(now) || m.timerPending(c, now) {
		s |= StTimerFired
	}
	if c.tmr.on && (c.tmr.period != 0 || now < c.tmr.first) {
		s |= StTimerRun
	}
	return s
}
