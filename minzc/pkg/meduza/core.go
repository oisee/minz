package meduza

import (
	"fmt"

	"github.com/remogatto/z80"
)

// Core is the processor model behind one Meduza CPU. The machine drives it
// through this interface only, so the instruction-stepped remogatto core can
// later be replaced by a bus-cycle core without touching the scheduler or
// the devices.
//
// The core owns interrupt acceptance, the delay after EI, HALT and the
// acknowledge timing; devices own their pending state and present it as a
// level with SetINT.
type Core interface {
	// Reset puts the core in the Z80 reset state with PC = entry. Time is
	// not changed.
	Reset(entry uint16)
	// Time is the core's clock in ticks of the machine's master clock, a
	// unit shared by every kind of core (a Z80 counts T-states, an eZ80 bus
	// cycles; each converts). During a Bus call it is the time of that
	// access. With a Z80 clocked at the master clock, 1 tick = 1 T-state.
	Time() int
	// Stall adds t ticks of wait (arbitration, start-up skew).
	Stall(t int)
	State() CoreState
	// SetINT sets the maskable interrupt input: a level, and the vector the
	// device puts on the bus if it is acknowledged in IM 2.
	SetINT(level bool, vector byte)
	// PulseNMI latches a falling edge on /NMI.
	PulseNMI()
	// ISA is the instruction set the core executes.
	ISA() ISA
	// Step runs one resumable quantum: today one instruction, one interrupt
	// acknowledge or one HALT cycle. It is not promised to stay one
	// instruction.
	Step() (StepKind, error)
}

// CoreState is what the machine and the trace read from a core.
type CoreState struct {
	PC, SP     uint16
	Halted     bool
	IFF1, IFF2 bool
	IM         byte
	A          byte
}

// StepKind says what a Step did.
type StepKind byte

const (
	StepInstr StepKind = iota // an instruction
	StepInt                   // a maskable interrupt acknowledge
	StepNMI                   // an NMI acknowledge
	StepHalt                  // one HALT cycle (asleep)
)

// Bus is a core's view of its CPU's memory and ports. Accesses are untimed:
// the core charges the T-states and calls the bus at the access time.
// Begin is called at the start of every step, before any access of it,
// with the step kind, PC, and the opcode byte (for StepInstr).
type Bus interface {
	Read(a uint16) byte
	Write(a uint16, v byte)
	In(p uint16) byte
	Out(p uint16, v byte)
	Begin(k StepKind, pc uint16, op byte)
}

// ISA is a core's instruction set: the plain Z80, or the Z80N of the ZX
// Spectrum Next (the Z80 plus ~30 ED-prefixed instructions, pkg/z80n).
// Meduza allows nothing wider (no eZ80).
type ISA byte

const (
	ISAZ80  ISA = iota // plain Z80: undefined ED xx are 8 T no-ops
	ISAZ80N            // Z80N: not implemented yet (ADR 0059 plan)
)

func (i ISA) String() string { return [...]string{"Z80", "Z80N"}[i] }

// CoreOptions configure a core.
type CoreOptions struct {
	// ISA selects the instruction set (default Z80).
	ISA ISA
	// NoEIDelay is fault injection for tests: interrupts are accepted right
	// after EI, as a model without the EI delay would do.
	NoEIDelay bool
	// TicksPerT is the number of master-clock ticks per Z80 T-state
	// (0 means 1: the CPU runs at the master clock).
	TicksPerT int
}

// remogattoCore adapts github.com/remogatto/z80, which executes whole
// instructions and has no EI delay or interrupt input of its own.
type remogattoCore struct {
	z       *z80.Z80
	bus     Bus
	opt     CoreOptions
	afterEI bool // the previous instruction was EI: no interrupt before the next one
	intLvl  bool
	intVec  byte
	nmi     bool // latched NMI edge
	k       int  // ticks per T-state
	extra   int  // stalled ticks (Time = Tstates*k + extra)
}

// NewRemogattoCore returns a core on bus after reset with PC = 0.
func NewRemogattoCore(bus Bus, opt CoreOptions) Core {
	if opt.ISA != ISAZ80 {
		// Planned: z80n.Lookup / z80n.Exec before DoOpcode, as pkg/nextzx
		// step does (machine.go, the z80n.Lookup and z80n.Exec calls).
		panic(fmt.Sprintf("meduza: %v core not implemented yet", opt.ISA))
	}
	r := &remogattoCore{bus: bus, opt: opt, k: max(opt.TicksPerT, 1)}
	r.z = z80.NewZ80(&rmem{r}, &rports{r})
	r.z.Reset()
	return r
}

func (r *remogattoCore) Reset(entry uint16) {
	t := r.z.Tstates
	r.z.Reset()
	r.z.Tstates = t
	r.z.SetPC(entry)
	r.afterEI, r.nmi = false, false
}

func (r *remogattoCore) Time() int   { return r.z.Tstates*r.k + r.extra }
func (r *remogattoCore) Stall(t int) { r.extra += t }
func (r *remogattoCore) ISA() ISA    { return r.opt.ISA }
func (r *remogattoCore) PulseNMI()   { r.nmi = true }
func (r *remogattoCore) SetINT(level bool, vector byte) {
	r.intLvl, r.intVec = level, vector
}

func (r *remogattoCore) State() CoreState {
	z := r.z
	return CoreState{PC: z.PC(), SP: z.SP(), Halted: z.Halted, IFF1: z.IFF1 != 0, IFF2: z.IFF2 != 0, IM: z.IM, A: z.A}
}

func (r *remogattoCore) Step() (k StepKind, err error) {
	z := r.z
	pc := z.PC()
	switch {
	case r.nmi:
		r.nmi = false
		r.bus.Begin(StepNMI, pc, 0)
		r.acceptNMI()
		r.afterEI = false
		return StepNMI, nil
	case r.intLvl && z.IFF1 != 0 && !r.afterEI:
		r.bus.Begin(StepInt, pc, 0)
		r.acceptInt()
		r.afterEI = false
		return StepInt, nil
	case z.Halted:
		r.bus.Begin(StepHalt, pc, 0)
		r.afterEI = false
		z.DoOpcode() // the HALT again: 4 T
		return StepHalt, nil
	}
	op := r.bus.Read(pc)
	r.afterEI = !r.opt.NoEIDelay && op == 0xFB
	r.bus.Begin(StepInstr, pc, op)
	defer func() {
		if p := recover(); p != nil {
			if op == 0xED && p == "invalid opcode" {
				// An undefined ED xx is an 8 T no-op on the Z80 (R += 2);
				// remogatto has already charged the two fetches and moved
				// PC past both bytes before giving up.
				return
			}
			err = fmt.Errorf("pc=%04X: %v", pc, p)
		}
	}()
	z.DoOpcode()
	return StepInstr, nil
}

// acceptInt is the maskable interrupt response. IM 2 reads the vector the
// device supplies (remogatto would use $FF); IM 0 and 1 go to $0038 (the
// IM 0 bus byte is taken to be RST $38).
func (r *remogattoCore) acceptInt() {
	z := r.z
	if z.IM != 2 {
		z.Interrupt()
		return
	}
	// Z80 IM 2 response: 19 T (7 for the acknowledge cycle, two stack
	// writes, two table reads); same order as pkg/nextzx ackIM2.
	r.unhalt()
	z.Tstates += 7
	z.R = (z.R + 1) & 0x7F
	z.IFF1, z.IFF2 = 0, 0
	r.push(z.PC())
	x := &rmem{r}
	a := uint16(z.I)<<8 | uint16(r.intVec)
	lo := x.ReadByte(a)
	hi := x.ReadByte(a + 1)
	z.SetPC(uint16(hi)<<8 | uint16(lo))
}

// acceptNMI is the NMI response: 11 T (a 5 T opcode-fetch-like cycle, two
// stack writes), PC = $0066, IFF1 cleared and IFF2 kept so RETN restores
// it. remogatto's NonMaskableInterrupt clears IFF2 and takes 13 T, so it
// is not used.
func (r *remogattoCore) acceptNMI() {
	z := r.z
	r.unhalt()
	z.Tstates += 5
	z.R = (z.R + 1) & 0x7F
	z.IFF1 = 0
	r.push(z.PC())
	z.SetPC(0x0066)
}

func (r *remogattoCore) unhalt() {
	if r.z.Halted {
		r.z.SetPC(r.z.PC() + 1)
		r.z.Halted = false
	}
}

func (r *remogattoCore) push(v uint16) {
	z := r.z
	x := &rmem{r}
	sp := z.SP() - 1
	x.WriteByte(sp, byte(v>>8))
	sp--
	x.WriteByte(sp, byte(v))
	z.SetSP(sp)
}

// ---- remogatto's memory and port callbacks (no wait states) ----

type rmem struct{ r *remogattoCore }

func (x *rmem) ReadByte(a uint16) byte {
	x.r.z.Tstates += 3
	return x.r.bus.Read(a)
}
func (x *rmem) ReadByteInternal(a uint16) byte { return x.r.bus.Read(a) }
func (x *rmem) WriteByte(a uint16, v byte) {
	x.r.z.Tstates += 3
	x.r.bus.Write(a, v)
}
func (x *rmem) WriteByteInternal(a uint16, v byte) { x.r.bus.Write(a, v) }
func (x *rmem) ContendRead(a uint16, t int)        { x.r.z.Tstates += t }
func (x *rmem) ContendReadNoMreq(a uint16, t int)  { x.r.z.Tstates += t }
func (x *rmem) ContendReadNoMreq_loop(a uint16, t int, n uint) {
	x.r.z.Tstates += t * int(n)
}
func (x *rmem) ContendWriteNoMreq(a uint16, t int) { x.r.z.Tstates += t }
func (x *rmem) ContendWriteNoMreq_loop(a uint16, t int, n uint) {
	x.r.z.Tstates += t * int(n)
}
func (x *rmem) Read(a uint16) byte               { return x.r.bus.Read(a) }
func (x *rmem) Write(a uint16, v byte, rom bool) { x.r.bus.Write(a, v) }
func (x *rmem) Data() []byte                     { return nil }

type rports struct{ r *remogattoCore }

// The port is accessed at the end of the 4 T I/O cycle: that is the stamp.
func (p *rports) ReadPort(a uint16) byte {
	p.r.z.Tstates += 4
	return p.r.bus.In(a)
}
func (p *rports) WritePort(a uint16, v byte) {
	p.r.z.Tstates += 4
	p.r.bus.Out(a, v)
}
func (p *rports) ReadPortInternal(a uint16, _ bool) byte     { return p.r.bus.In(a) }
func (p *rports) WritePortInternal(a uint16, v byte, _ bool) { p.r.bus.Out(a, v) }
func (p *rports) ContendPortPreio(a uint16)                  {}
func (p *rports) ContendPortPostio(a uint16)                 {}
