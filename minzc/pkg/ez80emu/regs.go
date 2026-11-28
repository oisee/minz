package ez80emu

// Register-file helpers. Z80 register encoding r: 0=B 1=C 2=D 3=E 4=H 5=L
// 6=(HL) 7=A; register pairs p: 0=BC 1=DE 2=HL 3=SP (rp) or AF (rp2).

func set8hi(r *uint32, v byte) { *r = *r&^0xFF00 | uint32(v)<<8 }
func set8lo(r *uint32, v byte) { *r = *r&^0xFF | uint32(v) }

// idxReg returns a pointer to HL, IX or IY according to the DD/FD prefix.
func (c *CPU) idxReg() *uint32 {
	switch c.idx {
	case 1:
		return &c.IX
	case 2:
		return &c.IY
	}
	return &c.HL
}

func (c *CPU) otherIdx() *uint32 {
	if c.idx == 1 {
		return &c.IY
	}
	return &c.IX
}

// reg8 reads register r (not 6). sub selects IXH/IXL/IYH/IYL for H/L under
// a DD/FD prefix.
func (c *CPU) reg8(r int, sub bool) byte {
	switch r {
	case 0:
		return byte(c.BC >> 8)
	case 1:
		return byte(c.BC)
	case 2:
		return byte(c.DE >> 8)
	case 3:
		return byte(c.DE)
	case 4, 5:
		p := &c.HL
		if sub {
			p = c.idxReg()
		}
		if r == 4 {
			return byte(*p >> 8)
		}
		return byte(*p)
	case 7:
		return c.A
	}
	panic("reg8: (HL)")
}

func (c *CPU) setReg8(r int, v byte, sub bool) {
	switch r {
	case 0:
		set8hi(&c.BC, v)
	case 1:
		set8lo(&c.BC, v)
	case 2:
		set8hi(&c.DE, v)
	case 3:
		set8lo(&c.DE, v)
	case 4, 5:
		p := &c.HL
		if sub {
			p = c.idxReg()
		}
		if r == 4 {
			set8hi(p, v)
		} else {
			set8lo(p, v)
		}
	case 7:
		c.A = v
	default:
		panic("setReg8: (HL)")
	}
}

// memHL returns the logical address of the (HL) / (IX+d) / (IY+d) operand,
// fetching the displacement if it has not been fetched yet.
func (c *CPU) memHL() uint32 {
	if c.idx == 0 {
		return c.HL
	}
	if !c.dispLoaded {
		c.disp = int8(c.fetch())
		c.dispLoaded = true
	}
	return uint32(int32(*c.idxReg()) + int32(c.disp))
}

// rp reads register pair p (BC, DE, HL/IX/IY, SP) masked to the data width.
func (c *CPU) rp(p int) uint32 {
	switch p {
	case 0:
		return c.mask(c.BC)
	case 1:
		return c.mask(c.DE)
	case 2:
		return c.mask(*c.idxReg())
	}
	return c.mask(c.sp())
}

// setRP writes register pair p at the data width. A 16-bit (.S / Z80 mode)
// write clears bits 23:16 (UM0077 calls them undefined; both reference
// emulators clear them -- see DISAGREEMENTS.md).
func (c *CPU) setRP(p int, v uint32) {
	v = c.mask(v)
	switch p {
	case 0:
		c.BC = v
	case 1:
		c.DE = v
	case 2:
		*c.idxReg() = v
	default:
		c.setSP(v)
	}
}

func (c *CPU) rp2(p int) uint32 {
	if p == 3 {
		return uint32(c.A)<<8 | uint32(c.F)
	}
	return c.rp(p)
}

func (c *CPU) setRP2(p int, v uint32) {
	if p == 3 {
		c.A = byte(v >> 8)
		c.F = byte(v)
		return
	}
	c.setRP(p, v)
}

// cond evaluates condition code y (NZ Z NC C PO PE P M).
func (c *CPU) cond(y int) bool {
	switch y {
	case 0:
		return c.F&fZ == 0
	case 1:
		return c.F&fZ != 0
	case 2:
		return c.F&fC == 0
	case 3:
		return c.F&fC != 0
	case 4:
		return c.F&fPV == 0
	case 5:
		return c.F&fPV != 0
	case 6:
		return c.F&fS == 0
	}
	return c.F&fS != 0
}
