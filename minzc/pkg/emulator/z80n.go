package emulator

import (
	"github.com/minz/minzc/pkg/z80n"
	"github.com/remogatto/z80"
)

// Z80N CPU option: the ZX Spectrum Next extensions of pkg/z80n, executed
// with the table's T-states and flag effects (REFERENCE.md records the
// choices where the sources disagree). Off by default: a plain Z80 treats
// ED xx for these opcodes as an 8 T-state no-op, as the hardware does.
//
// NEXTREG writes (the instructions, and port $243B select / $253B data) are
// recorded. Registers $50-$57 (MMU0-7) map 8 KB pages into the eight 8 KB
// slots of the 64 KB space: the flat memory array stays what the CPU sees,
// and switching a slot copies 8 KB out to the page it held and in from the
// page selected (pages are allocated on first use, zero-filled). Nothing
// else of the Next is modelled (no ROM paging, Layer 2, DMA, or contention);
// page 255 in MMU0/1 ("ROM") is treated as an ordinary page.

// NextRegWrite is one recorded write to a Next register.
type NextRegWrite struct {
	Reg, Value byte
	Cycle      int // CPU T-state count when the write happened
}

const nextPageSize = 0x2000

type z80nState struct {
	regs   [256]byte
	sel    byte // port $243B selection
	writes []NextRegWrite
	slot   [8]int
	pages  map[int]*[nextPageSize]byte
}

// nextMMUReset is the MMU0-7 mapping after reset on the Next.
var nextMMUReset = [8]int{255, 255, 10, 11, 4, 5, 0, 1}

// EnableZ80N switches the CPU to the Z80N instruction set.
func (z *RemogattoZ80) EnableZ80N() {
	st := &z80nState{slot: nextMMUReset, pages: map[int]*[nextPageSize]byte{}}
	for i, p := range nextMMUReset {
		st.regs[0x50+i] = byte(p)
	}
	z.z80n = st
	z.ports.z80n = st
	z.ports.z80nMem = z.memory
	z.ports.z80nCPU = z
}

// Z80N reports whether the Z80N instruction set is enabled.
func (z *RemogattoZ80) Z80N() bool { return z.z80n != nil }

// NextRegWrites returns the recorded Next register writes (nil without Z80N).
func (z *RemogattoZ80) NextRegWrites() []NextRegWrite {
	if z.z80n == nil {
		return nil
	}
	return z.z80n.writes
}

// NextReg returns the last value written to a Next register.
func (z *RemogattoZ80) NextReg(reg byte) byte {
	if z.z80n == nil {
		return 0
	}
	return z.z80n.regs[reg]
}

// NextPage reads one byte of an 8 KB page, whether or not it is mapped.
func (z *RemogattoZ80) NextPage(page int, offset uint16) byte {
	st := z.z80n
	offset &= nextPageSize - 1
	if st == nil {
		return 0
	}
	for s, p := range st.slot {
		if p == page {
			return z.memory.data[s*nextPageSize+int(offset)]
		}
	}
	if pg := st.pages[page]; pg != nil {
		return pg[offset]
	}
	return 0
}

func (st *z80nState) writeReg(m *Memory, reg, v byte, cycle int) {
	st.regs[reg] = v
	st.writes = append(st.writes, NextRegWrite{Reg: reg, Value: v, Cycle: cycle})
	if reg < 0x50 || reg > 0x57 {
		return
	}
	s := int(reg - 0x50)
	page := int(v)
	if st.slot[s] == page {
		return
	}
	flat := m.data[s*nextPageSize : (s+1)*nextPageSize]
	out := st.pages[st.slot[s]]
	if out == nil {
		out = new([nextPageSize]byte)
		st.pages[st.slot[s]] = out
	}
	copy(out[:], flat)
	// The page may also be mapped in another slot: that slot's flat copy is
	// the current one.
	in := st.pages[page]
	for o, p := range st.slot {
		if o != s && p == page {
			src := m.data[o*nextPageSize : (o+1)*nextPageSize]
			if in == nil {
				in = new([nextPageSize]byte)
				st.pages[page] = in
			}
			copy(in[:], src)
		}
	}
	if in == nil {
		clear(flat)
	} else {
		copy(flat, in[:])
	}
	st.slot[s] = page
}

func parity8(v byte) bool {
	v ^= v >> 4
	v ^= v >> 2
	v ^= v >> 1
	return v&1 == 0
}

// stepZ80N executes the Z80N instruction at pc when there is one. It reports
// whether it did.
func (z *RemogattoZ80) stepZ80N(pc uint16) bool {
	m := z.memory
	if m.data[pc] != 0xED {
		return false
	}
	in := z80n.Lookup(m.data[pc+1])
	if in == nil {
		return false
	}
	c := z.cpu
	// Two M1 fetches (ED, opcode) as for every ED instruction.
	m.readByte(pc)
	m.readByte(pc + 1)
	c.R = (c.R + 2) & 0x7f
	b2, b3 := m.readByteIf(in.Size() > 2, pc+2), m.readByteIf(in.Size() > 3, pc+3)
	next := pc + uint16(in.Size())
	t := in.T
	switch in.Opcode {
	case 0x23: // SWAPNIB
		c.A = c.A<<4 | c.A>>4
	case 0x24: // MIRROR A
		v, r := c.A, byte(0)
		for i := 0; i < 8; i++ {
			r = r<<1 | v&1
			v >>= 1
		}
		c.A = r
	case 0x27: // TEST n: the flags of AND n (REFERENCE.md Z3)
		r := c.A & b2
		f := r&(z80.FLAG_S|z80.FLAG_3|z80.FLAG_5) | z80.FLAG_H
		if r == 0 {
			f |= z80.FLAG_Z
		}
		if parity8(r) {
			f |= z80.FLAG_P
		}
		c.F = f
	case 0x28: // BSLA DE,B
		n := c.B & 31
		c.SetDE(uint16(uint32(c.DE()) << n))
	case 0x29: // BSRA DE,B
		n := c.B & 31
		c.SetDE(uint16(int16(c.DE()) >> n))
	case 0x2A: // BSRL DE,B
		n := c.B & 31
		c.SetDE(uint16(uint32(c.DE()) >> n))
	case 0x2B: // BSRF DE,B
		n := c.B & 31
		c.SetDE(^uint16(uint32(^c.DE()) >> n))
	case 0x2C: // BRLC DE,B
		n := c.B & 15
		de := c.DE()
		c.SetDE(de<<n | de>>(16-n))
	case 0x30: // MUL D,E
		c.SetDE(uint16(c.D) * uint16(c.E))
	case 0x31, 0x32, 0x33: // ADD rr,A; carry reset (REFERENCE.md Z1)
		a := uint16(c.A)
		switch in.Opcode {
		case 0x31:
			c.SetHL(c.HL() + a)
		case 0x32:
			c.SetDE(c.DE() + a)
		default:
			c.SetBC(c.BC() + a)
		}
		c.F &^= z80.FLAG_C
	case 0x34, 0x35, 0x36: // ADD rr,nn
		nn := uint16(b2) | uint16(b3)<<8
		switch in.Opcode {
		case 0x34:
			c.SetHL(c.HL() + nn)
		case 0x35:
			c.SetDE(c.DE() + nn)
		default:
			c.SetBC(c.BC() + nn)
		}
	case 0x8A: // PUSH nn: operand big-endian in the stream
		sp := c.SP() - 2
		c.SetSP(sp)
		m.writeByte(sp+1, b2)
		m.writeByte(sp, b3)
	case 0x90: // OUTINB
		z.ports.writePort(c.BC(), m.readByte(c.HL()))
		c.SetHL(c.HL() + 1)
	case 0x91: // NEXTREG reg,val
		z.z80n.writeReg(m, b2, b3, z.cycles)
	case 0x92: // NEXTREG reg,A
		z.z80n.writeReg(m, b2, c.A, z.cycles)
	case 0x93: // PIXELDN: y+1 within the 256-line ULA address space (official core t80n.vhd)
		h, l := c.H, c.L
		y := (h>>3&3)<<6 | (l>>5)<<3 | h&7
		y++
		c.H = h&0xE0 | (y>>6)<<3 | y&7
		c.L = (y>>3&7)<<5 | l&0x1F
	case 0x94: // PIXELAD
		d, e := uint16(c.D), uint16(c.E)
		c.SetHL(0x4000 + (d&0xC0)<<5 + (d&0x07)<<8 + (d&0x38)<<2 + e>>3)
	case 0x95: // SETAE
		c.A = 0x80 >> (c.E & 7)
	case 0x98: // JP (C)
		v := z.ports.readPort(c.BC())
		next = next&0xC000 + uint16(v)<<6
	case 0xA4, 0xAC, 0xB4, 0xBC: // LDIX, LDDX, LDIRX, LDDRX (flags: REFERENCE.md Z2)
		v := m.readByte(c.HL())
		if v != c.A {
			m.writeByte(c.DE(), v)
		}
		c.SetDE(c.DE() + 1)
		if in.Opcode == 0xA4 || in.Opcode == 0xB4 {
			c.SetHL(c.HL() + 1)
		} else {
			c.SetHL(c.HL() - 1)
		}
		c.SetBC(c.BC() - 1)
		c.F = z80n.BlockFlags(c.F, c.A+v, c.BC())
		if in.TLast != 0 {
			if c.BC() != 0 {
				next = pc
			} else {
				t = in.TLast
			}
		}
	case 0xA5: // LDWS: flags of INC D
		m.writeByte(c.DE(), m.readByte(c.HL()))
		c.L++
		c.D++
		d := c.D
		f := c.F&z80.FLAG_C | d&(z80.FLAG_S|z80.FLAG_3|z80.FLAG_5)
		if d == 0 {
			f |= z80.FLAG_Z
		}
		if d&0x0F == 0 {
			f |= z80.FLAG_H
		}
		if d == 0x80 {
			f |= z80.FLAG_V
		}
		c.F = f
	case 0xB7: // LDPIRX
		v := m.readByte(c.HL()&0xFFF8 + uint16(c.E&7))
		if v != c.A {
			m.writeByte(c.DE(), v)
		}
		c.SetDE(c.DE() + 1)
		c.SetBC(c.BC() - 1)
		c.F = z80n.BlockFlags(c.F, 0, c.BC())&^(z80.FLAG_3|z80.FLAG_5) | c.F&(z80.FLAG_3|z80.FLAG_5)
		if c.BC() != 0 {
			next = pc
		} else {
			t = in.TLast
		}
	}
	c.SetPC(next)
	c.Tstates += t
	return true
}

func (m *Memory) readByteIf(cond bool, addr uint16) byte {
	if !cond {
		return 0
	}
	return m.readByte(addr)
}

// z80nPortWrite handles the TBBlue register ports when Z80N is enabled.
func (p *Ports) z80nPortWrite(address uint16, b byte) bool {
	switch address {
	case 0x243B:
		p.z80n.sel = b
		return true
	case 0x253B:
		p.z80n.writeReg(p.z80nMem, p.z80n.sel, b, p.z80nCPU.cycles)
		return true
	}
	return false
}

func (p *Ports) z80nPortRead(address uint16) (byte, bool) {
	switch address {
	case 0x243B:
		return p.z80n.sel, true
	case 0x253B:
		return p.z80n.regs[p.z80n.sel], true
	}
	return 0, false
}
