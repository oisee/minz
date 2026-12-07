// Package meduza is an emulator of the Meduza multi-Z80 machine (spike MP0-MP2).
//
// Meduza is N identical Z80s, each with its own RAM, linked by hardware
// channels in a router (see docs/meduza/HANDOFF.md). This package models:
//
//   - N CPUs, each a github.com/remogatto/z80 core with a flat 64 KB RAM and a
//     CPU ID (no MMU, no ROM, no shared memory yet);
//   - a deterministic scheduler: every step runs one instruction (or one
//     interrupt acknowledge) of the CPU with the smallest T-state count, the
//     lower id on a tie; there are no goroutines;
//   - the channel device on odd ports (channel.go): SPSC channels with one
//     element slot, SELECT/DATA/STATUS/CMD, COMMIT publishing a whole
//     element, every state change stamped with the T-state of the port cycle;
//   - level-triggered maskable interrupts from channel state, the one
//     instruction delay after EI, IM 1 and IM 2 with a vector supplied by the
//     device (the remogatto core would put $FF on the bus);
//   - a trace of (t, cpu, pc, op, port, value) events for byte-exact
//     determinism checks (trace.go).
//
// Timing granularity: the core runs whole instructions. A port access knows
// its T-state inside the instruction, and a reader sees a change only when
// the change's stamp is not later than the reader's own time, so nothing is
// seen before it happens. The converse is approximate: a CPU that is ahead
// by part of an instruction can miss a change stamped slightly before its
// own access, by at most one instruction length. Interrupts are taken only
// at instruction boundaries.
//
// Not modelled: memory wait states and contention, the NMI, CPU 0's
// Spectrum compatibility mode, starting sleeping CPUs by command, shared
// memory, page ownership, DMA (port $EF reads $FF, writes are ignored).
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

	m    *Machine
	done bool     // HALT with interrupts disabled: this CPU will not run again
	pc   uint16   // PC of the step being executed (for the trace)
	src  byte     // event bits presented on INT for this step
	sel  byte     // SELECT register
	mask byte     // event mask (port $EB)
	err  bool     // sticky protocol error (STATUS bit 7)
	tx   [][]byte // staged, uncommitted element per channel this CPU sends on
}

// Done reports whether the CPU has stopped (HALT with interrupts disabled).
func (c *CPU) Done() bool { return c.done }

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
		m.event(now, c, pc, OpInt, 0, c.src)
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

	// TraceInstr adds an 'X' event for every executed instruction (not for
	// the repeated HALT of a sleeping CPU).
	TraceInstr bool

	Trace  []Event
	Errors []string // protocol errors (writing to a full channel, ...)
}

// Options configure a machine.
type Options struct {
	Core CoreOptions
}

// New returns a machine with n CPUs after reset (PC = 0, IM 0, interrupts off).
func New(n int) *Machine { return NewWith(n, Options{}) }

// NewWith is New with options.
func NewWith(n int, opt Options) *Machine {
	m := &Machine{}
	for i := 0; i < n; i++ {
		c := &CPU{ID: i, m: m, tx: make([][]byte, NumChannels)}
		c.Core = NewRemogattoCore(cpuBus{c}, opt.Core)
		m.CPUs = append(m.CPUs, c)
	}
	return m
}

// Stop says why Run returned.
type Stop int

const (
	AllDone  Stop = iota // every CPU halted with interrupts disabled
	Deadlock             // every running CPU sleeps in HALT and nothing can wake it
	Budget               // the T-state budget ran out
	Fault                // a CPU hit an undefined opcode
)

func (s Stop) String() string {
	return [...]string{"all done", "deadlock", "budget", "fault"}[s]
}

// Run steps the machine until every CPU is done, a deadlock, a fault, or a
// CPU would start a step at T-state maxT or later.
func (m *Machine) Run(maxT int) Stop {
	for {
		m.retire()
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

// retire marks the CPUs that sleep in HALT with interrupts disabled as done.
func (m *Machine) retire() {
	for _, c := range m.CPUs {
		if s := c.Core.State(); !c.done && s.Halted && !s.IFF1 {
			c.done = true
			m.event(c.Time(), c, s.PC, OpDone, 0, 0)
		}
	}
}

// next is the scheduler: the running CPU with the fewest T-states, the
// lower id on a tie.
func (m *Machine) next() *CPU {
	var best *CPU
	for _, c := range m.CPUs {
		if c.done {
			continue
		}
		if best == nil || c.Time() < best.Time() {
			best = c
		}
	}
	return best
}

// deadlocked: every running CPU is in HALT and none of them has, or will
// get from changes already made, an interrupt it can accept.
func (m *Machine) deadlocked() bool {
	for _, c := range m.CPUs {
		if c.done {
			continue
		}
		if s := c.Core.State(); !s.Halted || s.IFF1 && m.intLine(c, math.MaxInt) != 0 {
			return false
		}
	}
	return true
}

// step presents c's INT level for its current time and runs one core step;
// false on a fault.
func (m *Machine) step(c *CPU) bool {
	now := c.Time()
	c.src = m.intLine(c, now)
	c.Core.SetINT(c.src != 0, intVector(c.src))
	if _, err := c.Core.Step(); err != nil {
		m.Errors = append(m.Errors, fmt.Sprintf("t=%d cpu%d %v", now, c.ID, err))
		return false
	}
	return true
}
