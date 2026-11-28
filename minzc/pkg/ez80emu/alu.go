package ez80emu

// Flag bits (UM0077 Table 6). Bits 3 and 5 are "not used": no instruction in
// this core derives them from a result; they keep their previous value and
// change only through POP AF, EX AF,AF' and the like (see DISAGREEMENTS.md).
const (
	fC  = 0x01
	fN  = 0x02
	fPV = 0x04
	fX3 = 0x08
	fH  = 0x10
	fX5 = 0x20
	fZ  = 0x40
	fS  = 0x80

	fUnused = fX3 | fX5
)

var parityTable [256]bool // true = even parity

func init() {
	for i := 0; i < 256; i++ {
		n := 0
		for b := i; b != 0; b >>= 1 {
			n += b & 1
		}
		parityTable[i] = n%2 == 0
	}
}

func b2f(cond bool, flag byte) byte {
	if cond {
		return flag
	}
	return 0
}

func szp(v byte) byte {
	return b2f(v&0x80 != 0, fS) | b2f(v == 0, fZ) | b2f(parityTable[v], fPV)
}

func sz(v byte) byte { return b2f(v&0x80 != 0, fS) | b2f(v == 0, fZ) }

// setF replaces the documented flag bits, keeping bits 3 and 5.
func (c *CPU) setF(f byte) { c.F = c.F&fUnused | f&^fUnused }

// alu8 performs ALU operation y (ADD ADC SUB SBC AND XOR OR CP) on A and v.
func (c *CPU) alu8(y int, v byte) {
	a := c.A
	switch y {
	case 0, 1: // ADD, ADC
		cin := 0
		if y == 1 && c.F&fC != 0 {
			cin = 1
		}
		r := int(a) + int(v) + cin
		res := byte(r)
		c.setF(sz(res) | b2f((a^v^res)&0x10 != 0, fH) |
			b2f((a^^v)&(a^res)&0x80 != 0, fPV) | b2f(r > 0xFF, fC))
		c.A = res
	case 2, 3, 7: // SUB, SBC, CP
		cin := 0
		if y == 3 && c.F&fC != 0 {
			cin = 1
		}
		r := int(a) - int(v) - cin
		res := byte(r)
		c.setF(sz(res) | b2f((a^v^res)&0x10 != 0, fH) |
			b2f((a^v)&(a^res)&0x80 != 0, fPV) | fN | b2f(r < 0, fC))
		if y != 7 {
			c.A = res
		}
	case 4: // AND
		c.A = a & v
		c.setF(szp(c.A) | fH)
	case 5: // XOR
		c.A = a ^ v
		c.setF(szp(c.A))
	case 6: // OR
		c.A = a | v
		c.setF(szp(c.A))
	}
}

func (c *CPU) inc8(v byte) byte {
	r := v + 1
	c.setF(sz(r) | b2f(v&0x0F == 0x0F, fH) | b2f(v == 0x7F, fPV) | c.F&fC)
	return r
}

func (c *CPU) dec8(v byte) byte {
	r := v - 1
	c.setF(sz(r) | b2f(v&0x0F == 0, fH) | b2f(v == 0x80, fPV) | fN | c.F&fC)
	return r
}

// rot performs CB-page rotate/shift y (RLC RRC RL RR SLA SRA - SRL) and sets
// S, Z, P/V, H=0, N=0, C.
func (c *CPU) rot(y int, v byte) byte {
	var r, cy byte
	switch y {
	case 0: // RLC
		cy = v >> 7
		r = v<<1 | cy
	case 1: // RRC
		cy = v & 1
		r = v>>1 | cy<<7
	case 2: // RL
		cy = v >> 7
		r = v<<1 | c.F&fC
	case 3: // RR
		cy = v & 1
		r = v>>1 | (c.F&fC)<<7
	case 4: // SLA
		cy = v >> 7
		r = v << 1
	case 5: // SRA
		cy = v & 1
		r = v>>1 | v&0x80
	case 7: // SRL
		cy = v & 1
		r = v >> 1
	}
	c.setF(szp(r) | cy)
	return r
}

func (c *CPU) bit(b int, v byte) {
	m := v & (1 << uint(b))
	c.setF(b2f(m&0x80 != 0, fS) | b2f(m == 0, fZ|fPV) | fH | c.F&fC)
}

func (c *CPU) daa() {
	a := c.A
	corr := byte(0)
	carry := c.F&fC != 0
	if c.F&fH != 0 || a&0x0F > 9 {
		corr |= 0x06
	}
	if carry || a > 0x99 {
		corr |= 0x60
		carry = true
	}
	var h bool
	if c.F&fN != 0 {
		h = c.F&fH != 0 && a&0x0F < 6
		c.A = a - corr
	} else {
		h = a&0x0F > 9
		c.A = a + corr
	}
	c.setF(szp(c.A) | b2f(h, fH) | c.F&fN | b2f(carry, fC))
}

// add/adc/sbc on the data width (16 or 24 bits). H is the carry out of
// bit 11 in both widths (UM0077 ADC HL,ss: "H Set if carry from bit 11").
func (c *CPU) addW(a, b uint32) uint32 {
	w := c.width()
	r := uint64(a) + uint64(b)
	c.setF(c.F&(fS|fZ|fPV) | b2f((a^b^uint32(r))&0x1000 != 0, fH) | b2f(r>>w&1 != 0, fC))
	return uint32(r) & wmask(w)
}

func (c *CPU) adcW(a, b uint32) uint32 {
	w := c.width()
	cin := uint64(c.F & fC)
	r := uint64(a) + uint64(b) + cin
	res := uint32(r) & wmask(w)
	sign := uint32(1) << (w - 1)
	c.setF(b2f(res&sign != 0, fS) | b2f(res == 0, fZ) |
		b2f((a^b^uint32(r))&0x1000 != 0, fH) |
		b2f((a^^b)&(a^res)&sign != 0, fPV) | b2f(r>>w&1 != 0, fC))
	return res
}

func (c *CPU) sbcW(a, b uint32) uint32 {
	w := c.width()
	cin := int64(c.F & fC)
	r := int64(a) - int64(b) - cin
	res := uint32(r) & wmask(w)
	sign := uint32(1) << (w - 1)
	c.setF(b2f(res&sign != 0, fS) | b2f(res == 0, fZ) |
		b2f((a^b^uint32(r))&0x1000 != 0, fH) |
		b2f((a^b)&(a^res)&sign != 0, fPV) | fN | b2f(r < 0, fC))
	return res
}

func (c *CPU) width() uint {
	if c.l {
		return 24
	}
	return 16
}

func wmask(w uint) uint32 { return uint32(1)<<w - 1 }
