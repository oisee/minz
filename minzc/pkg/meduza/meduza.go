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

	"github.com/remogatto/z80"
)

// CPU is one Meduza processor.
type CPU struct {
	ID  int
	Z   *z80.Z80
	RAM [0x10000]byte

	m       *Machine
	afterEI bool     // the previous instruction was EI: no interrupt before the next one
	done    bool     // HALT with interrupts disabled: this CPU will not run again
	pc      uint16   // PC of the instruction being executed (for the trace)
	sel     byte     // SELECT register
	mask    byte     // event mask (port $EB)
	err     bool     // sticky protocol error (STATUS bit 7)
	tx      [][]byte // staged, uncommitted element per channel this CPU sends on
}

// Done reports whether the CPU has stopped (HALT with interrupts disabled).
func (c *CPU) Done() bool { return c.done }

// Load copies data into RAM at addr.
func (c *CPU) Load(addr uint16, data []byte) {
	for i, b := range data {
		c.RAM[addr+uint16(i)] = b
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
	// NoEIDelay is fault injection for tests: interrupts are accepted right
	// after EI, as a model without the EI delay would do.
	NoEIDelay bool

	Trace  []Event
	Errors []string // protocol errors (writing to a full channel, ...)
}

// New returns a machine with n CPUs after reset (PC = 0, IM 0, interrupts off).
func New(n int) *Machine {
	m := &Machine{}
	for i := 0; i < n; i++ {
		c := &CPU{ID: i, m: m, tx: make([][]byte, NumChannels)}
		c.Z = z80.NewZ80(&mem{c}, &ports{c})
		c.Z.Reset()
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
// CPU would start an instruction at T-state maxT or later.
func (m *Machine) Run(maxT int) Stop {
	for {
		m.retire()
		c := m.next()
		if c == nil {
			return AllDone
		}
		if c.Z.Tstates >= maxT {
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

// next is the scheduler: the running CPU with the fewest T-states, the
// lower id on a tie.
func (m *Machine) next() *CPU {
	var best *CPU
	for _, c := range m.CPUs {
		if c.done {
			continue
		}
		if best == nil || c.Z.Tstates < best.Z.Tstates {
			best = c
		}
	}
	return best
}

// retire marks the CPUs that sleep in HALT with interrupts disabled as done.
func (m *Machine) retire() {
	for _, c := range m.CPUs {
		if !c.done && c.Z.Halted && c.Z.IFF1 == 0 {
			c.done = true
			m.event(c.Z.Tstates, c, c.Z.PC(), OpDone, 0, 0)
		}
	}
}

// deadlocked: every running CPU is in HALT and none of them has, or will
// get from changes already made, an interrupt it can accept.
func (m *Machine) deadlocked() bool {
	for _, c := range m.CPUs {
		if c.done {
			continue
		}
		if !c.Z.Halted || c.Z.IFF1 != 0 && m.intLine(c, math.MaxInt) != 0 {
			return false
		}
	}
	return true
}

// step runs one instruction or interrupt acknowledge of c; false on a fault.
func (m *Machine) step(c *CPU) bool {
	z := c.Z
	now := z.Tstates
	if z.IFF1 != 0 && !c.afterEI {
		if src := m.intLine(c, now); src != 0 {
			m.acceptInt(c, src)
			return true
		}
	}
	pc := z.PC()
	c.pc = pc
	c.afterEI = !z.Halted && !m.NoEIDelay && c.RAM[pc] == 0xFB
	if m.TraceInstr && !z.Halted {
		m.event(now, c, pc, OpInstr, 0, c.RAM[pc])
	}
	ok := true
	func() {
		defer func() {
			if r := recover(); r != nil {
				m.Errors = append(m.Errors, fmt.Sprintf("t=%d cpu%d pc=%04X: %v", now, c.ID, pc, r))
				ok = false
			}
		}()
		z.DoOpcode()
	}()
	return ok
}

// acceptInt is the interrupt response. IM 2 reads the vector the device
// puts on the bus (intVector); IM 0 and 1 go to $0038 (the IM 0 bus byte is
// taken to be RST $38).
func (m *Machine) acceptInt(c *CPU, src byte) {
	z := c.Z
	m.event(z.Tstates, c, z.PC(), OpInt, 0, src)
	c.afterEI = false
	if z.IM != 2 {
		z.Interrupt()
		return
	}
	// Z80 IM 2 response: 19 T (7 for the acknowledge cycle, two stack
	// writes, two table reads); same order as pkg/nextzx ackIM2.
	if z.Halted {
		z.SetPC(z.PC() + 1)
		z.Halted = false
	}
	z.Tstates += 7
	z.R = (z.R + 1) & 0x7F
	z.IFF1, z.IFF2 = 0, 0
	x := &mem{c}
	pc, sp := z.PC(), z.SP()
	sp--
	x.WriteByte(sp, byte(pc>>8))
	sp--
	x.WriteByte(sp, byte(pc))
	z.SetSP(sp)
	a := uint16(z.I)<<8 | uint16(intVector(src))
	lo := x.ReadByte(a)
	hi := x.ReadByte(a + 1)
	z.SetPC(uint16(hi)<<8 | uint16(lo))
}

// ---- memory and ports with remogatto's timing callbacks (no wait states) ----

type mem struct{ c *CPU }

func (x *mem) ReadByte(a uint16) byte {
	x.c.Z.Tstates += 3
	return x.c.RAM[a]
}
func (x *mem) ReadByteInternal(a uint16) byte { return x.c.RAM[a] }
func (x *mem) WriteByte(a uint16, v byte) {
	x.c.Z.Tstates += 3
	x.c.RAM[a] = v
}
func (x *mem) WriteByteInternal(a uint16, v byte) { x.c.RAM[a] = v }
func (x *mem) ContendRead(a uint16, t int)        { x.c.Z.Tstates += t }
func (x *mem) ContendReadNoMreq(a uint16, t int)  { x.c.Z.Tstates += t }
func (x *mem) ContendReadNoMreq_loop(a uint16, t int, n uint) {
	x.c.Z.Tstates += t * int(n)
}
func (x *mem) ContendWriteNoMreq(a uint16, t int) { x.c.Z.Tstates += t }
func (x *mem) ContendWriteNoMreq_loop(a uint16, t int, n uint) {
	x.c.Z.Tstates += t * int(n)
}
func (x *mem) Read(a uint16) byte               { return x.c.RAM[a] }
func (x *mem) Write(a uint16, v byte, rom bool) { x.c.RAM[a] = v }
func (x *mem) Data() []byte                     { return x.c.RAM[:] }

type ports struct{ c *CPU }

// The port is accessed at the end of the 4 T I/O cycle: that is the stamp.
func (p *ports) ReadPort(a uint16) byte {
	p.c.Z.Tstates += 4
	return p.c.m.in(p.c, a)
}
func (p *ports) WritePort(a uint16, v byte) {
	p.c.Z.Tstates += 4
	p.c.m.out(p.c, a, v)
}
func (p *ports) ReadPortInternal(a uint16, _ bool) byte     { return p.c.m.in(p.c, a) }
func (p *ports) WritePortInternal(a uint16, v byte, _ bool) { p.c.m.out(p.c, a, v) }
func (p *ports) ContendPortPreio(a uint16)                  {}
func (p *ports) ContendPortPostio(a uint16)                 {}
