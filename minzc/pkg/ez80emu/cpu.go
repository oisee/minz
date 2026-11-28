// Package ez80emu is a pure-Go Zilog eZ80 CPU core (ADL and Z80 memory modes).
//
// Specification: Zilog eZ80 CPU User Manual UM0077 (UM007715-0415). Every
// decode-table entry cites the UM0077 instruction page it implements, and the
// cycle model is UM0077's "bus cycles": one cycle per byte fetched, per data
// byte read or written and per I/O access, plus the internal cycles the table
// lists, plus whatever wait states the Bus reports for each access.
//
// The core is validated against golden vectors produced by the tomm/ez80 Rust
// crate (the core of fab-agon-emulator); every place where this core and that
// reference (or CEmu, or UM0077 itself) disagree is listed in DISAGREEMENTS.md.
package ez80emu

import "fmt"

// Bus connects the CPU to memory and I/O. Memory addresses are 24-bit, ports
// are 16-bit (the eZ80 drives ADDR[15:0] for I/O; ADDR[23:16] is undefined).
type Bus interface {
	ReadMem(addr uint32) byte
	WriteMem(addr uint32, v byte)
	ReadPort(port uint16) byte
	WritePort(port uint16, v byte)
}

// WaitStater is optionally implemented by a Bus to add wait states to each
// access. Without it every access costs exactly one cycle (zero wait states).
type WaitStater interface {
	// MemWait returns the wait states for one memory access. fetch is true
	// for instruction-stream (opcode/operand) reads.
	MemWait(addr uint32, write, fetch bool) int
	// PortWait returns the wait states for one I/O access.
	PortWait(port uint16, write bool) int
}

// CPU is the eZ80 register file plus execution state.
//
// Multibyte registers hold 24 bits (bits 23:16 are BCU/DEU/HLU/IXU/IYU).
// In Z80 mode (ADL=0) PC holds 16 bits and the effective address is
// {MBASE, PC[15:0]}.
type CPU struct {
	A, F          byte
	BC, DE, HL    uint32
	A_, F_        byte
	BC_, DE_, HL_ uint32
	IX, IY        uint32
	SPS           uint16
	SPL           uint32
	PC            uint32
	I             uint16 // UM0077: 16-bit interrupt vector register (LD I,HL / LD HL,I)
	R             byte
	MBASE         byte
	ADL, MADL     bool
	IEF1, IEF2    bool
	IM            byte // 0, 1 or 2
	Halted        bool // HALT or SLP executed, waiting for an interrupt
	Cycles        uint64

	Bus Bus

	// OnTrap is called when an illegal instruction is fetched, before the
	// TRAP (an RST 00h-like call) is performed. start is the address of the
	// first byte of the instruction (including suffix/prefix bytes). If it
	// returns true the TRAP is not performed and the CPU halts (Halted=true,
	// TrapPending reports the address).
	OnTrap func(c *CPU, start uint32) bool
	// Trace, if set, is called after every executed instruction.
	Trace func(c *CPU, start uint32, mnemonic string)

	TrapAddr    uint32 // address of the last trapping instruction
	TrapPending bool   // OnTrap stopped the CPU

	// Interrupt inputs.
	nmiPending bool
	irqLine    bool
	irqVector  byte
	eiDelay    bool // EI executed: accept interrupts only after the next instruction

	waits WaitStater

	// Per-instruction decode context.
	l, il      bool // data width long (.L / ADL), immediate long (.IL / ADL)
	sfx        byte // suffix byte (0x40/0x49/0x52/0x5B) or 0
	idx        int  // 0 = HL, 1 = IX (DD), 2 = IY (FD)
	disp       int8 // (IX/IY+d) displacement
	dispLoaded bool // displacement already fetched (DDCB form)
	start      uint32
	noFetch    bool // block-instruction continuation: opcode bytes are not re-fetched
	blockPC    uint32
	blockCont  bool
	curOp      *op
}

// New returns a CPU in its reset state (UM0077 Table 5) attached to bus.
func New(bus Bus) *CPU {
	c := &CPU{Bus: bus}
	c.SetBus(bus)
	c.Reset()
	return c
}

// SetBus attaches a bus (and picks up its optional WaitStater).
func (c *CPU) SetBus(bus Bus) {
	c.Bus = bus
	c.waits, _ = bus.(WaitStater)
}

// Reset applies UM0077 Table 5: ADL=0, MADL=0, MBASE=0, PC=0, SPS=0, SPL=0,
// I=R=0, IX=IY=0, IM 0, interrupts disabled. A, F, BC, DE, HL are documented
// as undefined; they are left unchanged here.
func (c *CPU) Reset() {
	c.ADL, c.MADL = false, false
	c.MBASE = 0
	c.PC = 0
	c.SPS, c.SPL = 0, 0
	c.I, c.R = 0, 0
	c.IX, c.IY = 0, 0
	c.IM = 0
	c.IEF1, c.IEF2 = false, false
	c.Halted = false
	c.TrapPending = false
	c.nmiPending, c.irqLine, c.eiDelay = false, false, false
	c.blockCont = false
}

// NMI requests a nonmaskable interrupt (taken before the next instruction).
func (c *CPU) NMI() { c.nmiPending = true }

// SetIRQ drives the maskable interrupt line. vector is the byte placed on the
// data bus during acknowledge (used by IM 2; IM 0 is executed as RST vector&0x38).
func (c *CPU) SetIRQ(active bool, vector byte) {
	c.irqLine = active
	c.irqVector = vector
}

// ---------------------------------------------------------------------------
// Bus accounting. Every access costs 1 cycle plus wait states.

func (c *CPU) memRead(a uint32, fetch bool) byte {
	a &= 0xFFFFFF
	c.Cycles++
	if c.waits != nil {
		c.Cycles += uint64(c.waits.MemWait(a, false, fetch))
	}
	return c.Bus.ReadMem(a)
}

func (c *CPU) memWrite(a uint32, v byte) {
	a &= 0xFFFFFF
	c.Cycles++
	if c.waits != nil {
		c.Cycles += uint64(c.waits.MemWait(a, true, false))
	}
	c.Bus.WriteMem(a, v)
}

func (c *CPU) portIn(p uint16) byte {
	c.Cycles++
	if c.waits != nil {
		c.Cycles += uint64(c.waits.PortWait(p, false))
	}
	return c.Bus.ReadPort(p)
}

func (c *CPU) portOut(p uint16, v byte) {
	c.Cycles++
	if c.waits != nil {
		c.Cycles += uint64(c.waits.PortWait(p, true))
	}
	c.Bus.WritePort(p, v)
}

// PCAddr returns the 24-bit address of the next instruction byte.
func (c *CPU) PCAddr() uint32 {
	if c.ADL {
		return c.PC & 0xFFFFFF
	}
	return uint32(c.MBASE)<<16 | c.PC&0xFFFF
}

func (c *CPU) advancePC() {
	if c.ADL {
		c.PC = (c.PC + 1) & 0xFFFFFF
	} else {
		c.PC = (c.PC + 1) & 0xFFFF
	}
}

// fetch reads one instruction-stream byte (operand).
func (c *CPU) fetch() byte {
	var v byte
	if c.noFetch {
		v = c.Bus.ReadMem(c.PCAddr())
	} else {
		v = c.memRead(c.PCAddr(), true)
	}
	c.advancePC()
	return v
}

// fetchM1 reads an opcode byte and bumps the 7-bit refresh counter
// (UM0077 p.10: "The 7 least significant bits of the R register are
// automatically incremented after each instruction fetch").
func (c *CPU) fetchM1() byte {
	c.R = c.R&0x80 | (c.R+1)&0x7F
	return c.fetch()
}

// imm fetches a 2- or 3-byte immediate according to the .IS/.IL width.
func (c *CPU) imm() uint32 {
	v := uint32(c.fetch())
	v |= uint32(c.fetch()) << 8
	if c.il {
		v |= uint32(c.fetch()) << 16
	}
	return v
}

// mask truncates v to the data width of the current instruction.
func (c *CPU) mask(v uint32) uint32 {
	if c.l {
		return v & 0xFFFFFF
	}
	return v & 0xFFFF
}

// addr forms the 24-bit address of a data access from a logical address:
// long data mode uses all 24 bits, short mode uses {MBASE, a[15:0]}.
func (c *CPU) addr(a uint32) uint32 {
	if c.l {
		return a & 0xFFFFFF
	}
	return uint32(c.MBASE)<<16 | a&0xFFFF
}

func (c *CPU) rd8(a uint32) byte    { return c.memRead(c.addr(a), false) }
func (c *CPU) wr8(a uint32, v byte) { c.memWrite(c.addr(a), v) }
func (c *CPU) rdW(a uint32) uint32 { // 2 or 3 bytes, little endian
	v := uint32(c.rd8(a)) | uint32(c.rd8(a+1))<<8
	if c.l {
		v |= uint32(c.rd8(a+2)) << 16
	}
	return v
}
func (c *CPU) wrW(a, v uint32) {
	c.wr8(a, byte(v))
	c.wr8(a+1, byte(v>>8))
	if c.l {
		c.wr8(a+2, byte(v>>16))
	}
}

// Stack primitives.
func (c *CPU) pushSPL(v byte) {
	c.SPL = (c.SPL - 1) & 0xFFFFFF
	c.memWrite(c.SPL, v)
}
func (c *CPU) pushSPS(v byte) {
	c.SPS--
	c.memWrite(uint32(c.MBASE)<<16|uint32(c.SPS), v)
}
func (c *CPU) popSPL() byte {
	v := c.memRead(c.SPL, false)
	c.SPL = (c.SPL + 1) & 0xFFFFFF
	return v
}
func (c *CPU) popSPS() byte {
	v := c.memRead(uint32(c.MBASE)<<16|uint32(c.SPS), false)
	c.SPS++
	return v
}
func (c *CPU) pushByte(long bool, v byte) {
	if long {
		c.pushSPL(v)
	} else {
		c.pushSPS(v)
	}
}
func (c *CPU) popByte(long bool) byte {
	if long {
		return c.popSPL()
	}
	return c.popSPS()
}

// push/pop a data-width word on the data-width stack (SPL if .L, else SPS).
func (c *CPU) push(v uint32) {
	if c.l {
		c.pushSPL(byte(v >> 16))
	}
	c.pushByte(c.l, byte(v>>8))
	c.pushByte(c.l, byte(v))
}
func (c *CPU) pop() uint32 {
	v := uint32(c.popByte(c.l))
	v |= uint32(c.popByte(c.l)) << 8
	if c.l {
		v |= uint32(c.popSPL()) << 16
	}
	return v
}

// SP returns the stack pointer selected by the data width (SPL or SPS).
func (c *CPU) sp() uint32 {
	if c.l {
		return c.SPL
	}
	return uint32(c.SPS)
}
func (c *CPU) setSP(v uint32) {
	if c.l {
		c.SPL = v & 0xFFFFFF
	} else {
		c.SPS = uint16(v)
	}
}

// jump sets PC and the persistent memory mode.
func (c *CPU) jump(target uint32, adl bool) {
	c.ADL = adl
	if adl {
		c.PC = target & 0xFFFFFF
	} else {
		c.PC = target & 0xFFFF
	}
}

// ---------------------------------------------------------------------------
// Execution.

// Step executes one instruction (or one iteration of a repeating block
// instruction, or one idle cycle while halted, or an interrupt entry) and
// returns the number of cycles it took.
func (c *CPU) Step() int {
	before := c.Cycles
	if c.TrapPending {
		return 0
	}
	if c.serviceInterrupts() {
		return int(c.Cycles - before)
	}
	if c.Halted {
		c.Cycles++ // UM0077 HALT: "While in HALT mode, the CPU executes NOPs."
		return 1
	}
	eiWas := c.eiDelay
	c.execOne()
	if eiWas {
		c.eiDelay = false
	}
	return int(c.Cycles - before)
}

// Run executes instructions until the CPU halts (with no interrupt pending),
// stops on a trap hook, or maxCycles is reached (0 = no limit).
func (c *CPU) Run(maxCycles uint64) {
	for !c.TrapPending {
		if c.Halted && !c.nmiPending && !(c.irqLine && c.IEF1) {
			return
		}
		if maxCycles != 0 && c.Cycles >= maxCycles {
			return
		}
		c.Step()
	}
}

func (c *CPU) execOne() {
	c.start = c.PC
	c.l, c.il = c.ADL, c.ADL
	c.sfx = 0
	c.idx = 0
	c.dispLoaded = false
	c.noFetch = c.blockCont && c.PC == c.blockPC
	c.blockCont = false

	b := c.fetchM1()
	for isSuffix(b) {
		c.sfx = b
		c.l = b&1 != 0  // .L for 0x49, 0x5B
		c.il = b&2 != 0 // .IL for 0x52, 0x5B
		b = c.fetchM1()
	}
	var o *op
	var code byte
	switch b {
	case 0xCB:
		code = c.fetchM1()
		o = pageCB[code]
	case 0xED:
		code = c.fetchM1()
		o = pageED[code]
	case 0xDD, 0xFD:
		if b == 0xDD {
			c.idx = 1
		} else {
			c.idx = 2
		}
		b2 := c.fetchM1()
		switch b2 {
		case 0xCB:
			c.disp = int8(c.fetch())
			c.dispLoaded = true
			code = c.fetch()
			o = pageIdxCB[code]
		case 0xED:
			// DD/FD before ED is ignored (as in CEmu and tomm/ez80; UM0077
			// does not list such sequences). See DISAGREEMENTS.md.
			c.idx = 0
			code = c.fetchM1()
			o = pageED[code]
		default:
			code = b2
			o = pageIdx[code]
		}
	default:
		code = b
		o = pageMain[code]
	}
	c.noFetch = false
	if o == nil {
		c.trap()
		return
	}
	c.curOp = o
	o.exec(c, code)
	c.Cycles += uint64(o.internal)
	if c.Trace != nil {
		c.Trace(c, c.start, o.mn)
	}
}

func isSuffix(b byte) bool { return b == 0x40 || b == 0x49 || b == 0x52 || b == 0x5B }

// trap performs the illegal-instruction TRAP (UM0077 p.46): like RST 00h in
// the current mode; with MADL=1 the mode byte (02h/03h) is also pushed on SPL.
func (c *CPU) trap() {
	c.TrapAddr = c.instAddr()
	if c.OnTrap != nil && c.OnTrap(c, c.TrapAddr) {
		c.TrapPending = true
		c.Halted = true
		return
	}
	c.l = c.ADL
	ret := c.start // pushed PC: first byte of the illegal instruction (see DISAGREEMENTS.md)
	if c.ADL {
		c.pushSPL(byte(ret >> 16))
		c.pushSPL(byte(ret >> 8))
		c.pushSPL(byte(ret))
		if c.MADL {
			c.pushSPL(3)
		}
		c.PC = 0
	} else {
		c.pushSPS(byte(ret >> 8))
		c.pushSPS(byte(ret))
		if c.MADL {
			c.pushSPL(2)
		}
		c.PC = 0
	}
	c.Cycles += 2
}

// instAddr returns the 24-bit address of the current instruction's first byte.
func (c *CPU) instAddr() uint32 {
	if c.ADL {
		return c.start & 0xFFFFFF
	}
	return uint32(c.MBASE)<<16 | c.start&0xFFFF
}

// ---------------------------------------------------------------------------
// Interrupts (UM0077 Tables 21-24).

func (c *CPU) serviceInterrupts() bool {
	if c.nmiPending {
		c.nmiPending = false
		c.Halted = false
		c.blockCont = false
		c.IEF2 = c.IEF1
		c.IEF1 = false
		c.interruptCall(0x0066)
		return true
	}
	if c.irqLine && c.IEF1 && !c.eiDelay {
		c.Halted = false
		c.blockCont = false
		c.IEF1, c.IEF2 = false, false
		switch c.IM {
		case 2:
			// Documented stub of UM0077 Table 24: the vector is read from
			// {I[15:0], data-bus byte} (2 bytes in Z80 mode / 3 bytes when the
			// ISR runs in ADL mode). Not validated against hardware.
			adlISR := c.ADL || c.MADL
			va := uint32(c.I)<<8 | uint32(c.irqVector)
			if !c.ADL {
				va = uint32(c.MBASE)<<16 | va&0xFFFF
			}
			v := uint32(c.memRead(va, false)) | uint32(c.memRead((va+1)&0xFFFFFF, false))<<8
			if adlISR {
				v |= uint32(c.memRead((va+2)&0xFFFFFF, false)) << 16
			}
			c.interruptCall(v)
		case 1:
			c.interruptCall(0x0038)
		default:
			// IM 0: the data-bus byte is executed; only RST n is modelled.
			c.interruptCall(uint32(c.irqVector & 0x38))
		}
		return true
	}
	return false
}

// interruptCall implements the push/mode part of Tables 21 and 23: with
// MADL=0 the return address goes on the current stack and the mode is kept;
// with MADL=1 the ISR runs in ADL mode, the return address is pushed as for a
// mixed-mode RST and the mode byte (02h/03h) is pushed on SPL.
func (c *CPU) interruptCall(target uint32) {
	pc := c.PC
	if c.blockCont {
		pc = c.blockPC
	}
	if !c.MADL {
		if c.ADL {
			c.pushSPL(byte(pc >> 16))
			c.pushSPL(byte(pc >> 8))
			c.pushSPL(byte(pc))
			c.PC = target & 0xFFFFFF
		} else {
			c.pushSPS(byte(pc >> 8))
			c.pushSPS(byte(pc))
			c.PC = target & 0xFFFF
		}
	} else {
		if c.ADL {
			c.pushSPL(byte(pc >> 16))
			c.pushSPL(byte(pc >> 8))
			c.pushSPL(byte(pc))
			c.pushSPL(3)
		} else {
			c.pushSPL(byte(pc >> 8))
			c.pushSPL(byte(pc))
			c.pushSPL(2)
		}
		c.ADL = true
		c.PC = target & 0xFFFFFF
	}
	c.Cycles += 2
}

// String renders the register file for traces.
func (c *CPU) String() string {
	adl := 0
	if c.ADL {
		adl = 1
	}
	madl := 0
	if c.MADL {
		madl = 1
	}
	return fmt.Sprintf("PC=%06X AF=%02X%02X BC=%06X DE=%06X HL=%06X IX=%06X IY=%06X SPS=%04X SPL=%06X MB=%02X ADL=%d MADL=%d cyc=%d",
		c.PCAddr(), c.A, c.F, c.BC, c.DE, c.HL, c.IX, c.IY, c.SPS, c.SPL, c.MBASE, adl, madl, c.Cycles)
}
