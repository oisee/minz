// Package meduza is an emulator of the Meduza multi-Z80 machine (spike MP0-MP3).
//
// Meduza is N identical Z80s, each with its own RAM, linked by hardware
// channels in a router (see docs/adr/0059). This package models:
//
//   - N CPUs, each behind the Core interface (core.go; today an adapter of
//     github.com/remogatto/z80) with a flat 64 KB RAM and a CPU ID (no MMU,
//     no ROM, no shared memory yet);
//   - a deterministic scheduler: every step runs one core step (an
//     instruction, an interrupt acknowledge, a HALT cycle) of the running
//     CPU with the smallest T-state count, the lower id on a tie; there are
//     no goroutines. A permutation mode (Options.Perturb) replaces the tie
//     rule and adds router delays from a seed, to look for races;
//   - the channel device on odd ports (channel.go): SPSC channels with one
//     element slot, SELECT/DATA/STATUS/CMD, COMMIT publishing and TAKE
//     releasing a whole element, every state change stamped with the T-state
//     of the port cycle;
//   - events (events.go): PENDING = live levels | latched edges, INT =
//     PENDING & MASK, write-one-to-clear ACK of edges, barriers with a
//     generation, signals to a set of CPUs; the one instruction delay after
//     EI, IM 1 and IM 2 with a vector supplied by the device;
//   - the NMI from the host (Machine.NMI, NMIAt), latched and taken at the
//     next instruction boundary;
//   - CPU 0 compatibility mode (Options.Compat): until CPU 0 writes the
//     enable key, every Meduza port reads $FF, no Meduza event or NMI
//     reaches a CPU and the other CPUs sleep;
//   - a trace of (t, cpu, pc, op, port, value) events for byte-exact
//     determinism checks (trace.go).
//
// A CPU ends by writing CtlExit to the control port. HALT always waits for
// something that can wake it; when nothing can, Run reports Deadlock.
//
// Times are master-clock ticks (Core.Time); with the default clocking a
// tick is a Z80 T-state.
//
// Timing granularity: the core runs whole instructions. A port access knows
// its T-state inside the instruction, and a reader sees a change only when
// the change's stamp is not later than the reader's own time, so nothing is
// seen before it happens. The converse is approximate: a CPU that is ahead
// by part of an instruction can miss a change stamped slightly before its
// own access, by at most one instruction length (<= 23 T; see
// TestLateAccessGap), plus Perturb.MaxDelay in permutation mode. Interrupts
// are taken only at instruction boundaries.
//
// Not modelled: memory wait states and contention, CPU 0's Spectrum memory
// layout and ROM, starting sleeping CPUs by command (only Machine.Start),
// shared memory, page ownership and its NMI trap, DMA (port $EF reads $FF,
// writes are ignored).
package meduza

import (
	"fmt"
	"math"
)

// CPU is one Meduza processor.
type CPU struct {
	ID   int
	Core Core
	RAM  [0x10000]byte

	m        *Machine
	started  bool              // running or able to run (false: asleep since reset)
	exited   bool              // wrote CtlExit: will not run again
	nmiAt    []int             // scheduled NMI times, ascending
	pc       uint16            // PC of the step being executed (for the trace)
	src      byte              // event bits presented on INT for this step
	sel      byte              // SELECT register
	mask     byte              // event mask (port $EB)
	err      [256]bool         // protocol error per object, indexed by SELECT (STATUS bit 7)
	lenQ     [NumChannels]bool // CMD LEN armed: the next DATA read on the channel is the length
	interest [NumChannels]byte // per channel: which levels raise INT (CmdArm; all after reset)
	legacy   bool              // the INT presented for this step is the legacy frame pulse
	tmr      timer             // the CPU's timer (timer.go)
	count    int               // expiries of the last stopped timer
	tx       [][]byte          // staged, uncommitted element per channel this CPU sends on
	sig      []byte            // staged signal mask (events.go)
	latch    [8]latch          // edge events (events.go)
}

// Running reports whether the CPU has started and not exited.
func (c *CPU) Running() bool { return c.started && !c.exited }

// Exited reports whether the CPU has ended with CtlExit.
func (c *CPU) Exited() bool { return c.exited }

// Load copies data into RAM at addr.
func (c *CPU) Load(addr uint16, data []byte) {
	for i, b := range data {
		c.RAM[addr+uint16(i)] = b
	}
}

// Time is the CPU's T-state count.
func (c *CPU) Time() int { return c.Core.Time() }

// cpuBus is the CPU's memory and the machine's ports, as a core sees them.
type cpuBus struct{ c *CPU }

func (b cpuBus) Read(a uint16) byte     { return b.c.RAM[a] }
func (b cpuBus) Write(a uint16, v byte) { b.c.RAM[a] = v }
func (b cpuBus) In(p uint16) byte       { return b.c.m.in(b.c, p) }
func (b cpuBus) Out(p uint16, v byte)   { b.c.m.out(b.c, p, v) }
func (b cpuBus) Begin(k StepKind, pc uint16, op byte) {
	c, m := b.c, b.c.m
	c.pc = pc
	now := c.Core.Time()
	switch k {
	case StepInt:
		if c.legacy {
			m.event(now, c, pc, OpInt, 0xFF, 0) // port $FF marks the legacy frame pulse
		} else {
			m.event(now, c, pc, OpInt, 0, c.src)
		}
	case StepNMI:
		m.event(now, c, pc, OpNMI, 0, 0)
	case StepInstr:
		if m.TraceInstr {
			m.event(now, c, pc, OpInstr, 0, op)
		}
	}
}

// Machine is a Meduza with N CPUs.
type Machine struct {
	CPUs []*CPU
	ch   [NumChannels]*Channel
	used []*Channel // connected channels in channel number order
	bar  [NumBarriers]*Barrier

	enabled bool   // Meduza ports and events visible (false only in compat mode before the key)
	frame   *Frame // frame timebase, nil when off
	intCtl  byte   // interrupt control (SELECT $FA)

	portHighMask, portHigh byte
	rng                    *rng // permutation mode, nil when off
	maxD                   int

	// TraceInstr adds an 'X' event for every executed instruction (not for
	// the repeated HALT of a sleeping CPU).
	TraceInstr bool

	Trace   []Event
	Refused int      // operations refused on an object with ERR set (fail-stop)
	Errors  []string // protocol errors (writing to a full channel, ...)
}

// Options configure a machine.
type Options struct {
	Core CoreOptions
	// Compat starts in CPU 0 compatibility mode: only CPU 0 runs, Meduza
	// ports read $FF and no Meduza event or NMI is delivered until CPU 0
	// writes CtlEnable to PortCtl.
	Compat bool
	// ISA, when not nil, sets the instruction set per CPU (index = CPU;
	// missing entries use Core.ISA). In compatibility mode CPU 0 must be a
	// plain Z80.
	ISA []ISA
	// Perturb, when not nil, turns on the permutation mode.
	Perturb *Perturb
	// Frame, when not nil, runs the frame timebase and CPU 0's legacy frame
	// interrupt (frame.go). Off by default.
	Frame *Frame
	// PortHighMask and PortHigh decode the high address byte of Meduza
	// ports: a port answers when (A15-A8 xor PortHigh) & PortHighMask == 0.
	// The default 0 ignores the high byte (needed for OTIR/INIR blocks).
	PortHighMask, PortHigh byte
}

// Perturb is the permutation mode: ties between CPUs at the same T-state
// are broken by a generator seeded with Seed instead of by the lower id,
// and every Meduza port access waits 0..MaxDelay master-clock ticks
// (router arbitration; T-states with the default clocking), drawn from the
// same generator. Runs stay deterministic for
// a seed; different seeds explore different legal interleavings.
type Perturb struct {
	Seed     uint64
	MaxDelay int
}

// New returns a machine with n running CPUs after reset (PC = 0, IM 0,
// interrupts off).
func New(n int) *Machine { return NewWith(n, Options{}) }

// NewWith is New with options.
func NewWith(n int, opt Options) *Machine {
	m := &Machine{enabled: !opt.Compat, portHighMask: opt.PortHighMask, portHigh: opt.PortHigh}
	if opt.Frame != nil {
		f := *opt.Frame
		m.frame, m.intCtl = &f, IntCtlLegacyFrame
	}
	if p := opt.Perturb; p != nil {
		m.rng, m.maxD = &rng{p.Seed}, p.MaxDelay
	}
	for i := 0; i < n; i++ {
		c := &CPU{ID: i, m: m, tx: make([][]byte, NumChannels)}
		c.resetInterest()
		c.started = !opt.Compat || i == 0
		co := opt.Core
		if i < len(opt.ISA) {
			co.ISA = opt.ISA[i]
		}
		if opt.Compat && i == 0 && co.ISA != ISAZ80 {
			panic("meduza: in compatibility mode CPU 0 is a plain Z80")
		}
		c.Core = NewRemogattoCore(cpuBus{c}, co)
		m.CPUs = append(m.CPUs, c)
	}
	return m
}

// Enabled reports whether the Meduza ports and events are visible.
func (m *Machine) Enabled() bool { return m.enabled }

// Start starts (or restarts) CPU n at entry, at the machine's current time:
// the earliest time of the other running CPUs, or its own if later. It is a
// reset of the CPU and of its state in the device: SELECT, MASK, errors,
// staged bytes, a pending LEN, latched edges (EV_ERR included) and
// scheduled NMIs are cleared, and so is what the CPU had half done in
// shared objects (see below). Committed elements, CLOSE and completed
// barrier generations stay.
func (m *Machine) Start(n int, entry uint16) {
	c := m.CPUs[n]
	c.Core.Reset(entry)
	c.started, c.exited = true, false
	c.nmiAt, c.src, c.sel, c.mask, c.err = nil, 0, 0, 0, [256]bool{}
	c.tx, c.sig, c.latch = make([][]byte, NumChannels), nil, [8]latch{}
	c.lenQ = [NumChannels]bool{}
	c.resetInterest()
	c.tmr, c.count = timer{}, 0
	// What the restarted program had half done in shared objects goes too:
	// its arrival in a barrier's current generation (it will arrive again)
	// and a partial read of an element it receives (it will read it again).
	// Committed elements, CLOSE and completed generations stay (ADR 0059).
	for _, b := range m.bar {
		if b != nil {
			b.arrived &^= 1 << c.ID
		}
	}
	for _, ch := range m.used {
		if ch.To == c.ID {
			ch.rd = 0
		}
	}
	t := -1
	for _, o := range m.CPUs {
		if o != c && o.Running() && (t < 0 || o.Time() < t) {
			t = o.Time()
		}
	}
	if d := t - c.Time(); d > 0 {
		c.Core.Stall(d)
	}
}

// NMI requests an NMI for CPU n at its current time; see NMIAt.
func (m *Machine) NMI(n int) error { return m.NMIAt(n, m.CPUs[n].Time()) }

// NMIAt schedules an NMI for CPU n, taken at its first instruction boundary
// at or after T-state t. The request is refused (not queued) while Meduza is
// not enabled, and for a CPU that is not running.
func (m *Machine) NMIAt(n, t int) error {
	c := m.CPUs[n]
	switch {
	case !c.Running():
		return fmt.Errorf("cpu%d: NMI refused: CPU not running", n)
	}
	i := len(c.nmiAt)
	for i > 0 && c.nmiAt[i-1] > t {
		i--
	}
	c.nmiAt = append(c.nmiAt[:i], append([]int{t}, c.nmiAt[i:]...)...)
	return nil
}

// Stop says why Run returned.
type Stop int

const (
	AllDone  Stop = iota // every started CPU has exited
	Deadlock             // every running CPU sleeps in HALT and nothing can wake it
	Budget               // the T-state budget ran out
	Fault                // a CPU hit an undefined opcode
)

func (s Stop) String() string {
	return [...]string{"all done", "deadlock", "budget", "fault"}[s]
}

// Run steps the machine until every CPU has exited, a deadlock, a fault, or
// a CPU would start a step at T-state maxT or later.
func (m *Machine) Run(maxT int) Stop {
	for {
		c := m.next()
		if c == nil {
			return AllDone
		}
		if c.Time() >= maxT {
			return Budget
		}
		if m.deadlocked() {
			return Deadlock
		}
		if !m.step(c) {
			return Fault
		}
	}
}

// next is the scheduler: the running CPU with the fewest T-states; on a tie
// the lower id, or in permutation mode one drawn from the seed.
func (m *Machine) next() *CPU {
	var best *CPU
	ties := 0
	for _, c := range m.CPUs {
		if !c.Running() {
			continue
		}
		switch {
		case best == nil || c.Time() < best.Time():
			best, ties = c, 1
		case c.Time() == best.Time() && m.rng != nil:
			// reservoir choice among the tied CPUs, in id order
			ties++
			if m.rng.intn(ties) == 0 {
				best = c
			}
		}
	}
	return best
}

// deadlocked: every running CPU is in HALT and none of them can be woken:
// no interrupt it can accept now or from changes already made, and no NMI
// scheduled for it.
func (m *Machine) deadlocked() bool {
	for _, c := range m.CPUs {
		if !c.Running() {
			continue
		}
		s := c.Core.State()
		if !s.Halted || len(c.nmiAt) > 0 || s.IFF1 && (m.intLine(c, math.MaxInt) != 0 || m.timedWake(c)) {
			return false
		}
	}
	return true
}

// step delivers due NMIs, presents c's INT level for its current time and
// runs one core step; false on a fault.
func (m *Machine) step(c *CPU) bool {
	now := c.Time()
	for len(c.nmiAt) > 0 && c.nmiAt[0] <= now {
		c.nmiAt = c.nmiAt[1:]
		c.Core.PulseNMI()
	}
	c.src = m.intLine(c, now)
	c.legacy = m.legacyPulse(c, now)
	switch {
	case c.legacy: // the frame pulse first; a Meduza request stays pending
		c.Core.SetINT(true, 0xFF)
	default:
		c.Core.SetINT(c.src != 0, intVector(c.src))
	}
	if _, err := c.Core.Step(); err != nil {
		m.Errors = append(m.Errors, fmt.Sprintf("t=%d cpu%d %v", now, c.ID, err))
		return false
	}
	return true
}

// rng is splitmix64: small, and fixed here so seeds mean the same on every
// Go version.
type rng struct{ s uint64 }

func (r *rng) next() uint64 {
	r.s += 0x9E3779B97F4A7C15
	z := r.s
	z = (z ^ z>>30) * 0xBF58476D1CE4E5B9
	z = (z ^ z>>27) * 0x94D049BB133111EB
	return z ^ z>>31
}

func (r *rng) intn(n int) int { return int(r.next() % uint64(n)) }

// resetInterest arms every channel for all its levels (the reset state).
func (c *CPU) resetInterest() {
	for i := range c.interest {
		c.interest[i] = EvRx | EvTxFree | EvClosed
	}
}
