package z80n

import "github.com/remogatto/z80"

// Bus is what Exec needs from a machine. Reads and writes are untimed: Exec
// returns the instruction's T-states and the caller charges them (plus any
// machine-specific wait states).
type Bus interface {
	Read(addr uint16) byte
	Write(addr uint16, v byte)
	In(port uint16) byte
	Out(port uint16, v byte)
	// NextReg receives NEXTREG reg,val and NEXTREG reg,A.
	NextReg(reg, v byte)
}

func parity8(v byte) bool {
	v ^= v >> 4
	v ^= v >> 2
	v ^= v >> 1
	return v&1 == 0
}

// Exec executes the Z80N instruction at c.PC() when there is one and reports
// its T-states; ok is false (and nothing is changed) for any other
// instruction. It has the semantics of pkg/emulator's stepZ80N (REFERENCE.md
// records the choices); the PC, R and the registers are updated, Tstates is
// not: the caller adds t.
func Exec(c *z80.Z80, bus Bus) (t int, ok bool) {
	pc := c.PC()
	if bus.Read(pc) != 0xED {
		return 0, false
	}
	in := Lookup(bus.Read(pc + 1))
	if in == nil {
		return 0, false
	}
	c.R = (c.R + 2) & 0x7f
	var b2, b3 byte
	if in.Size() > 2 {
		b2 = bus.Read(pc + 2)
	}
	if in.Size() > 3 {
		b3 = bus.Read(pc + 3)
	}
	next := pc + uint16(in.Size())
	t = in.T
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
	case 0x27: // TEST n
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
		c.SetDE(uint16(uint32(c.DE()) << (c.B & 31)))
	case 0x29: // BSRA DE,B
		c.SetDE(uint16(int16(c.DE()) >> (c.B & 31)))
	case 0x2A: // BSRL DE,B
		c.SetDE(uint16(uint32(c.DE()) >> (c.B & 31)))
	case 0x2B: // BSRF DE,B
		c.SetDE(^uint16(uint32(^c.DE()) >> (c.B & 31)))
	case 0x2C: // BRLC DE,B
		n := c.B & 15
		de := c.DE()
		c.SetDE(de<<n | de>>(16-n))
	case 0x30: // MUL D,E
		c.SetDE(uint16(c.D) * uint16(c.E))
	case 0x31, 0x32, 0x33: // ADD rr,A; carry reset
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
	case 0x8A: // PUSH nn (big-endian operand)
		sp := c.SP() - 2
		c.SetSP(sp)
		bus.Write(sp+1, b2)
		bus.Write(sp, b3)
	case 0x90: // OUTINB
		bus.Out(c.BC(), bus.Read(c.HL()))
		c.SetHL(c.HL() + 1)
	case 0x91: // NEXTREG reg,val
		bus.NextReg(b2, b3)
	case 0x92: // NEXTREG reg,A
		bus.NextReg(b2, c.A)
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
		v := bus.In(c.BC())
		next = next&0xC000 + uint16(v)<<6
	case 0xA4, 0xAC, 0xB4, 0xBC: // LDIX, LDDX, LDIRX, LDDRX
		v := bus.Read(c.HL())
		if v != c.A {
			bus.Write(c.DE(), v)
		}
		c.SetDE(c.DE() + 1)
		if in.Opcode == 0xA4 || in.Opcode == 0xB4 {
			c.SetHL(c.HL() + 1)
		} else {
			c.SetHL(c.HL() - 1)
		}
		c.SetBC(c.BC() - 1)
		c.F = BlockFlags(c.F, c.A+v, c.BC())
		if in.TLast != 0 {
			if c.BC() != 0 {
				next = pc
			} else {
				t = in.TLast
			}
		}
	case 0xA5: // LDWS
		bus.Write(c.DE(), bus.Read(c.HL()))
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
		v := bus.Read(c.HL()&0xFFF8 + uint16(c.E&7))
		if v != c.A {
			bus.Write(c.DE(), v)
		}
		c.SetDE(c.DE() + 1)
		c.SetBC(c.BC() - 1)
		c.F = BlockFlags(c.F, 0, c.BC())&^(z80.FLAG_3|z80.FLAG_5) | c.F&(z80.FLAG_3|z80.FLAG_5)
		if c.BC() != 0 {
			next = pc
		} else {
			t = in.TLast
		}
	}
	c.SetPC(next)
	return t, true
}

// BlockFlags is F after LDIX, LDDX, LDIRX, LDDRX and LDPIRX, which the
// official core runs through its LDI/LDD block-transfer microcode (t80n
// t80n_mcode.vhd, I_BT): S, Z and C kept, H = 0, N = 0, P/V = (BC != 0)
// after the decrement, F3 = bit 3 and F5 = bit 1 of n = A + the byte read.
// LDPIRX keeps F3/F5 (the core does not set up the ALU sum for it).
func BlockFlags(f, n byte, bc uint16) byte {
	f = f&(z80.FLAG_S|z80.FLAG_Z|z80.FLAG_C) | n&z80.FLAG_3
	if n&2 != 0 {
		f |= z80.FLAG_5
	}
	if bc != 0 {
		f |= z80.FLAG_P
	}
	return f
}
