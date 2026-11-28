package ez80emu

import "fmt"

// op is one decode-table entry.
//
// The cycle cost of an instruction is the number of bus accesses it makes
// (each fetched byte including suffix/prefix bytes, each data byte read or
// written, each I/O access; every access also pays the Bus's wait states)
// plus `internal`. Instructions whose internal cycles depend on the outcome
// (taken branches, repeat iterations) add them in exec and say so in `note`.
// `um` names the UM0077 instruction page; TestUM0077Cycles checks the sum
// against the UM0077 "Cycle" column for every attribute row we transcribed.
type op struct {
	mn       string
	exec     func(c *CPU, code byte)
	internal int
	um       string
	note     string
}

// The six decode pages. A nil entry is an illegal instruction (TRAP).
var (
	pageMain  [256]*op // unprefixed
	pageCB    [256]*op // CB xx
	pageED    [256]*op // ED xx
	pageIdx   [256]*op // DD xx / FD xx (exec uses c.idx to pick IX or IY)
	pageIdxCB [256]*op // DD CB d xx / FD CB d xx
)

var (
	r8n  = [8]string{"B", "C", "D", "E", "H", "L", "(HL)", "A"}
	rpn  = [4]string{"BC", "DE", "HL", "SP"}
	rp2n = [4]string{"BC", "DE", "HL", "AF"}
	ccn  = [8]string{"NZ", "Z", "NC", "C", "PO", "PE", "P", "M"}
	alun = [8]string{"ADD A,", "ADC A,", "SUB A,", "SBC A,", "AND A,", "XOR A,", "OR A,", "CP A,"}
	rotn = [8]string{"RLC ", "RRC ", "RL ", "RR ", "SLA ", "SRA ", "SLL ", "SRL "}
)

func umALU(y int) string { return [8]string{"ADD", "ADC", "SUB", "SBC", "AND", "XOR", "OR", "CP"}[y] }

func init() {
	buildMain()
	buildIdx()
	buildCB()
	buildIdxCB()
	buildED()
}

func set(page *[256]*op, code int, o *op) {
	if page[code] != nil {
		panic(fmt.Sprintf("decode: duplicate entry %02X (%s / %s)", code, page[code].mn, o.mn))
	}
	page[code] = o
}

// ---------------------------------------------------------------------------
// Unprefixed page (UM0077 Table 106).

func buildMain() {
	for code := 0; code < 256; code++ {
		x, y, z := code>>6, code>>3&7, code&7
		p, q := y>>1, y&1
		var o *op
		switch x {
		case 0:
			o = mainX0(code, y, z, p, q)
		case 1:
			if code == 0x76 {
				o = &op{mn: "HALT", um: "HALT", exec: func(c *CPU, _ byte) { c.Halted = true }}
			} else if code == 0x40 || code == 0x49 || code == 0x52 || code == 0x5B {
				continue // memory-mode suffixes (.SIS .LIS .SIL .LIL), consumed by the decoder
			} else {
				o = ldRR(y, z, false)
			}
		case 2:
			o = aluR(y, z, false)
		case 3:
			o = mainX3(code, y, z, p, q)
		}
		if o != nil {
			set(&pageMain, code, o)
		}
	}
}

func mainX0(code, y, z, p, q int) *op {
	switch z {
	case 0:
		switch y {
		case 0:
			return &op{mn: "NOP", um: "NOP", exec: func(c *CPU, _ byte) {}}
		case 1:
			return &op{mn: "EX AF,AF'", um: "EX AF, AF’", exec: func(c *CPU, _ byte) {
				c.A, c.A_ = c.A_, c.A
				c.F, c.F_ = c.F_, c.F
			}}
		case 2:
			return &op{mn: "DJNZ d", um: "DJNZ d", note: "+2 if taken", exec: func(c *CPU, _ byte) {
				d := int8(c.fetch())
				b := byte(c.BC>>8) - 1
				set8hi(&c.BC, b)
				if b != 0 {
					c.jr(d)
					c.Cycles += 2
				}
			}}
		case 3:
			return &op{mn: "JR d", um: "JR d", internal: 1, exec: func(c *CPU, _ byte) {
				c.jr(int8(c.fetch()))
			}}
		default:
			cc := y - 4
			return &op{mn: "JR " + ccn[cc] + ",d", um: "JR cc’, d", note: "+1 if taken", exec: func(c *CPU, _ byte) {
				d := int8(c.fetch())
				if c.cond(cc) {
					c.jr(d)
					c.Cycles++
				}
			}}
		}
	case 1:
		if q == 0 {
			um := "LD rr, Mmn"
			if p == 3 {
				um = "LD SP, Mmn"
			}
			return &op{mn: "LD " + rpn[p] + ",Mmn", um: um, exec: func(c *CPU, _ byte) {
				c.setRP(p, c.imm())
			}}
		}
		um := "ADD HL, rr"
		if p == 3 {
			um = "ADD HL, SP"
		}
		return &op{mn: "ADD HL," + rpn[p], um: um, exec: func(c *CPU, _ byte) {
			c.setRP(2, c.addW(c.rp(2), c.rp(p)))
		}}
	case 2:
		switch code {
		case 0x02, 0x12:
			rr := p
			return &op{mn: "LD (" + rpn[rr] + "),A", um: "LD (rr), A", exec: func(c *CPU, _ byte) {
				c.wr8(c.rp(rr), c.A)
			}}
		case 0x0A, 0x1A:
			rr := p
			return &op{mn: "LD A,(" + rpn[rr] + ")", um: "LD A, (rr)", exec: func(c *CPU, _ byte) {
				c.A = c.rd8(c.rp(rr))
			}}
		case 0x22:
			return &op{mn: "LD (Mmn),HL", um: "LD (Mmn), rr", exec: func(c *CPU, _ byte) {
				c.wrW(c.imm(), c.rp(2))
			}}
		case 0x2A:
			return &op{mn: "LD HL,(Mmn)", um: "LD rr, (Mmn)", exec: func(c *CPU, _ byte) {
				c.setRP(2, c.rdW(c.imm()))
			}}
		case 0x32:
			return &op{mn: "LD (Mmn),A", um: "LD (Mmn), A", exec: func(c *CPU, _ byte) {
				c.wr8(c.imm(), c.A)
			}}
		case 0x3A:
			return &op{mn: "LD A,(Mmn)", um: "LD A, (Mmn)", exec: func(c *CPU, _ byte) {
				c.A = c.rd8(c.imm())
			}}
		}
	case 3:
		um := "INC rr"
		if q == 1 {
			um = "DEC rr"
		}
		if p == 3 {
			um = um[:4] + "SP"
		}
		delta := uint32(1)
		name := "INC "
		if q == 1 {
			delta = 0xFFFFFFFF
			name = "DEC "
		}
		return &op{mn: name + rpn[p], um: um, exec: func(c *CPU, _ byte) {
			c.setRP(p, c.rp(p)+delta)
		}}
	case 4, 5:
		inc := z == 4
		name := "INC "
		if !inc {
			name = "DEC "
		}
		if y == 6 {
			return &op{mn: name + "(HL)", um: name + "(HL)", internal: 1, exec: func(c *CPU, _ byte) {
				a := c.memHL()
				v := c.rd8(a)
				if inc {
					v = c.inc8(v)
				} else {
					v = c.dec8(v)
				}
				c.wr8(a, v)
			}}
		}
		return &op{mn: name + r8n[y], um: name + "r", exec: func(c *CPU, _ byte) {
			v := c.reg8(y, true)
			if inc {
				v = c.inc8(v)
			} else {
				v = c.dec8(v)
			}
			c.setReg8(y, v, true)
		}}
	case 6:
		if y == 6 {
			return &op{mn: "LD (HL),n", um: "LD (HL), n", exec: func(c *CPU, _ byte) {
				a := c.memHL()
				c.wr8(a, c.fetch())
			}}
		}
		return &op{mn: "LD " + r8n[y] + ",n", um: "LD r, n", exec: func(c *CPU, _ byte) {
			c.setReg8(y, c.fetch(), true)
		}}
	case 7:
		switch y {
		case 0, 1, 2, 3:
			names := [4]string{"RLCA", "RRCA", "RLA", "RRA"}
			return &op{mn: names[y], um: names[y], exec: func(c *CPU, _ byte) {
				f := c.F
				r := c.rot(y, c.A) // computes C; S/Z/PV are restored below
				c.A = r
				c.F = f&(fS|fZ|fPV|fUnused) | c.F&fC
			}}
		case 4:
			return &op{mn: "DAA", um: "DAA", exec: func(c *CPU, _ byte) { c.daa() }}
		case 5:
			return &op{mn: "CPL", um: "CPL", exec: func(c *CPU, _ byte) {
				c.A = ^c.A
				c.F |= fH | fN
			}}
		case 6:
			return &op{mn: "SCF", um: "SCF", exec: func(c *CPU, _ byte) {
				c.F = c.F&^(fH|fN) | fC
			}}
		case 7:
			return &op{mn: "CCF", um: "CCF", exec: func(c *CPU, _ byte) {
				h := b2f(c.F&fC != 0, fH)
				c.F = c.F&^(fH|fN|fC) | h | (c.F&fC ^ fC)
			}}
		}
	}
	return nil
}

func (c *CPU) jr(d int8) {
	t := uint32(int32(c.PC) + int32(d))
	if c.ADL {
		c.PC = t & 0xFFFFFF
	} else {
		c.PC = t & 0xFFFF
	}
}

// ldRR builds LD r,r' (x=1). Under DD/FD (idx=true) H/L become IXH/IXL or
// IYH/IYL unless the other operand is (IX+d).
func ldRR(y, z int, idx bool) *op {
	switch {
	case y == 6:
		return &op{mn: "LD (HL)," + r8n[z], um: "LD (HL), r", exec: func(c *CPU, _ byte) {
			a := c.memHL()
			c.wr8(a, c.reg8(z, false))
		}}
	case z == 6:
		return &op{mn: "LD " + r8n[y] + ",(HL)", um: "LD r, (HL)", exec: func(c *CPU, _ byte) {
			c.setReg8(y, c.rd8(c.memHL()), false)
		}}
	}
	return &op{mn: "LD " + r8n[y] + "," + r8n[z], um: "LD r, r’", exec: func(c *CPU, _ byte) {
		c.setReg8(y, c.reg8(z, true), true)
	}}
}

func aluR(y, z int, idx bool) *op {
	if z == 6 {
		return &op{mn: alun[y] + "(HL)", um: umALU(y) + " A, (HL)", exec: func(c *CPU, _ byte) {
			c.alu8(y, c.rd8(c.memHL()))
		}}
	}
	return &op{mn: alun[y] + r8n[z], um: umALU(y) + " A, r", exec: func(c *CPU, _ byte) {
		c.alu8(y, c.reg8(z, true))
	}}
}

func mainX3(code, y, z, p, q int) *op {
	switch z {
	case 0:
		cc := y
		return &op{mn: "RET " + ccn[cc], um: "RET cc", internal: 1, note: "+2 if taken", exec: func(c *CPU, _ byte) {
			if c.cond(cc) {
				c.Cycles += 2
				c.doRet(false)
			}
		}}
	case 1:
		if q == 0 {
			um := "POP rr"
			if p == 3 {
				um = "POP AF"
			}
			return &op{mn: "POP " + rp2n[p], um: um, exec: func(c *CPU, _ byte) {
				c.setRP2(p, c.pop())
			}}
		}
		switch p {
		case 0:
			return &op{mn: "RET", um: "RET", internal: 2, note: "RET.L: internal 1 instead of 2", exec: func(c *CPU, _ byte) {
				if c.sfx != 0 {
					c.Cycles-- // UM0077 RET.L rows are one cycle cheaper than RET + mode byte
				}
				c.doRet(false)
			}}
		case 1:
			return &op{mn: "EXX", um: "EXX", exec: func(c *CPU, _ byte) {
				c.BC, c.BC_ = c.BC_, c.BC
				c.DE, c.DE_ = c.DE_, c.DE
				c.HL, c.HL_ = c.HL_, c.HL
			}}
		case 2:
			return &op{mn: "JP (HL)", um: "JP (HL)", internal: 2, exec: func(c *CPU, _ byte) {
				c.jump(c.rp(2), c.l)
			}}
		case 3:
			return &op{mn: "LD SP,HL", um: "LD SP, HL", exec: func(c *CPU, _ byte) {
				c.setSP(c.rp(2))
			}}
		}
	case 2:
		cc := y
		return &op{mn: "JP " + ccn[cc] + ",Mmn", um: "JP cc, Mmn", note: "+1 if taken", exec: func(c *CPU, _ byte) {
			t := c.imm()
			if c.cond(cc) {
				c.Cycles++
				c.jump(t, c.l)
			}
		}}
	case 3:
		switch y {
		case 0:
			return &op{mn: "JP Mmn", um: "JP Mmn", internal: 1, exec: func(c *CPU, _ byte) {
				c.jump(c.imm(), c.l)
			}}
		case 1:
			return nil // CB prefix
		case 2:
			return &op{mn: "OUT (n),A", um: "OUT (n), A", exec: func(c *CPU, _ byte) {
				n := c.fetch()
				c.portOut(uint16(c.A)<<8|uint16(n), c.A)
			}}
		case 3:
			return &op{mn: "IN A,(n)", um: "IN A, (n)", exec: func(c *CPU, _ byte) {
				n := c.fetch()
				c.A = c.portIn(uint16(c.A)<<8 | uint16(n))
			}}
		case 4:
			return &op{mn: "EX (SP),HL", um: "EX (SP), HL", exec: func(c *CPU, _ byte) {
				c.exSP()
			}}
		case 5:
			return &op{mn: "EX DE,HL", um: "EX DE, HL", exec: func(c *CPU, _ byte) {
				// EX DE,HL is never index-substituted.
				de, hl := c.mask(c.DE), c.mask(c.HL)
				c.DE, c.HL = hl, de
			}}
		case 6:
			return &op{mn: "DI", um: "DI", exec: func(c *CPU, _ byte) {
				c.IEF1, c.IEF2 = false, false
			}}
		case 7:
			return &op{mn: "EI", um: "EI", exec: func(c *CPU, _ byte) {
				c.IEF1, c.IEF2 = true, true
				c.eiDelay = true
			}}
		}
	case 4:
		cc := y
		return &op{mn: "CALL " + ccn[cc] + ",Mmn", um: "CALL cc, Mmn", note: "+1 if taken, unsuffixed, Z80 mode", exec: func(c *CPU, _ byte) {
			t := c.imm()
			if c.cond(cc) {
				if c.sfx == 0 && !c.ADL {
					c.Cycles++ // UM0077: CALL cc,mn (ADL=0) 3/6 while CALL mn is 5
				}
				c.doCall(t)
			}
		}}
	case 5:
		if q == 0 {
			um := "PUSH rr"
			if p == 3 {
				um = "PUSH AF"
			}
			return &op{mn: "PUSH " + rp2n[p], um: um, exec: func(c *CPU, _ byte) {
				c.push(c.rp2(p))
			}}
		}
		if p == 0 {
			return &op{mn: "CALL Mmn", um: "CALL Mmn", exec: func(c *CPU, _ byte) {
				c.doCall(c.imm())
			}}
		}
		return nil // DD, ED, FD prefixes
	case 6:
		return &op{mn: alun[y] + "n", um: umALU(y) + " A, n", exec: func(c *CPU, _ byte) {
			c.alu8(y, c.fetch())
		}}
	case 7:
		n := uint32(y * 8)
		return &op{mn: fmt.Sprintf("RST %02Xh", n), um: "RST n", internal: 2, exec: func(c *CPU, _ byte) {
			c.doRST(n)
		}}
	}
	return nil
}

// exSP implements EX (SP),HL/IX/IY. In 16-bit mode bits 23:16 of the
// register are preserved (CEmu issue #427, observed on hardware; tomm/ez80
// does the same).
func (c *CPU) exSP() {
	sp := c.sp()
	old := c.rdW(sp)
	r := c.idxReg()
	c.wrW(sp, *r)
	if c.l {
		*r = old & 0xFFFFFF
	} else {
		*r = *r&0xFF0000 | old&0xFFFF
	}
}

// doCall implements CALL / CALL cc (UM0077 Table 14).
func (c *CPU) doCall(target uint32) {
	pc := c.PC
	if c.sfx == 0 {
		c.push(pc)
		c.jump(target, c.ADL)
		return
	}
	if c.ADL {
		if c.il { // 5B CD (CALL.LIL), also 52 CD: 3-byte PC on SPL, 03h
			c.pushSPL(byte(pc >> 16))
			c.pushSPL(byte(pc >> 8))
			c.pushSPL(byte(pc))
		} else { // 49 CD (CALL.LIS), also 40 CD: PC[15:0] on SPS, PC[23:16] on SPL, 03h
			c.pushSPS(byte(pc >> 8))
			c.pushSPS(byte(pc))
			c.pushSPL(byte(pc >> 16))
		}
		c.pushSPL(3)
	} else {
		if c.il { // 52 CD (CALL.SIL), also 5B CD: PC[15:0] on SPL, 02h
			c.pushSPL(byte(pc >> 8))
			c.pushSPL(byte(pc))
		} else { // 40 CD (CALL.SIS), also 49 CD: PC[15:0] on SPS, 02h on SPL
			c.pushSPS(byte(pc >> 8))
			c.pushSPS(byte(pc))
		}
		c.pushSPL(2)
	}
	c.jump(target, c.il)
}

// doRet implements RET/RETI/RETN (UM0077 Tables 18-20). Any suffix selects
// the mixed-mode form that pops the mode byte from SPL first (RET.L; the
// .S forms are "invalid" in UM0077 and behave the same here).
func (c *CPU) doRet(_ bool) {
	if c.sfx == 0 {
		c.jump(c.pop(), c.ADL)
		return
	}
	adl := c.popSPL()&1 != 0
	var v uint32
	if c.ADL {
		v = uint32(c.popSPL())
		v |= uint32(c.popSPL()) << 8
		if adl {
			v |= uint32(c.popSPL()) << 16
		}
	} else {
		var u uint32
		if adl {
			u = uint32(c.popSPL())
		}
		v = uint32(c.popSPS())
		v |= uint32(c.popSPS())<<8 | u<<16
	}
	c.jump(v, adl)
}

// doRST implements RST n (UM0077 Table 17 and the MADL rules on p.34).
func (c *CPU) doRST(n uint32) {
	pc := c.PC
	if c.sfx == 0 {
		if c.ADL {
			c.pushSPL(byte(pc >> 16))
			c.pushSPL(byte(pc >> 8))
			c.pushSPL(byte(pc))
			if c.MADL {
				c.pushSPL(3)
			}
		} else {
			c.pushSPS(byte(pc >> 8))
			c.pushSPS(byte(pc))
			if c.MADL {
				c.pushSPL(2)
			}
		}
		c.jump(n, c.ADL)
		return
	}
	newADL := c.l // RST.S -> Z80 mode, RST.L -> ADL mode
	if c.ADL {
		if newADL {
			c.pushSPL(byte(pc >> 16))
			c.pushSPL(byte(pc >> 8))
			c.pushSPL(byte(pc))
		} else {
			c.pushSPS(byte(pc >> 8))
			c.pushSPS(byte(pc))
			c.pushSPL(byte(pc >> 16))
		}
		c.pushSPL(3)
	} else {
		if newADL {
			c.pushSPL(byte(pc >> 8))
			c.pushSPL(byte(pc))
		} else {
			c.pushSPS(byte(pc >> 8))
			c.pushSPS(byte(pc))
		}
		c.pushSPL(2)
	}
	c.jump(n, newADL)
}

// ---------------------------------------------------------------------------
// DD / FD page (UM0077 Table 107). Only listed index forms are legal; every
// other DD/FD xx sequence traps (unlike the Z80, which ignores the prefix).

func buildIdx() {
	add := func(code int, o *op) { set(&pageIdx, code, o) }
	for _, p := range []int{0, 1, 2, 3} {
		pp := p
		name := [4]string{"BC", "DE", "IX", "SP"}[p]
		um := "ADD IX/Y, rxy"
		if p == 3 {
			um = "ADD IX/Y, SP"
		}
		add(0x09|p<<4, &op{mn: "ADD IX," + name, um: um, exec: func(c *CPU, _ byte) {
			c.setRP(2, c.addW(c.rp(2), c.rp(pp)))
		}})
	}
	add(0x21, &op{mn: "LD IX,Mmn", um: "LD IX/Y, Mmn", exec: func(c *CPU, _ byte) { c.setRP(2, c.imm()) }})
	add(0x22, &op{mn: "LD (Mmn),IX", um: "LD (Mmn), IX/Y", exec: func(c *CPU, _ byte) { c.wrW(c.imm(), c.rp(2)) }})
	add(0x2A, &op{mn: "LD IX,(Mmn)", um: "LD IX/Y, (Mmn)", exec: func(c *CPU, _ byte) { c.setRP(2, c.rdW(c.imm())) }})
	add(0x23, &op{mn: "INC IX", um: "INC IX/Y", exec: func(c *CPU, _ byte) { c.setRP(2, c.rp(2)+1) }})
	add(0x2B, &op{mn: "DEC IX", um: "DEC IX/Y", exec: func(c *CPU, _ byte) { c.setRP(2, c.rp(2)-1) }})
	for _, y := range []int{4, 5} {
		yy := y
		hl := [2]string{"IXH", "IXL"}[y-4]
		add(0x04|y<<3, &op{mn: "INC " + hl, um: "INC ir", exec: func(c *CPU, _ byte) { c.setReg8(yy, c.inc8(c.reg8(yy, true)), true) }})
		add(0x05|y<<3, &op{mn: "DEC " + hl, um: "DEC ir", exec: func(c *CPU, _ byte) { c.setReg8(yy, c.dec8(c.reg8(yy, true)), true) }})
		add(0x06|y<<3, &op{mn: "LD " + hl + ",n", um: "LD ir, n", exec: func(c *CPU, _ byte) { c.setReg8(yy, c.fetch(), true) }})
	}
	add(0x34, &op{mn: "INC (IX+d)", um: "INC (IX/Y+d)", internal: 1, exec: pageMain[0x34].exec})
	add(0x35, &op{mn: "DEC (IX+d)", um: "DEC (IX/Y+d)", internal: 1, exec: pageMain[0x35].exec})
	add(0x36, &op{mn: "LD (IX+d),n", um: "LD (IX/Y+d), n", exec: pageMain[0x36].exec})

	// eZ80 multibyte indexed loads/stores (UM0077 p.207, 210, 214, 229).
	for p := 0; p < 3; p++ {
		pp := p
		add(0x07|p<<4, &op{mn: "LD " + rpn[p] + ",(IX+d)", um: "LD rr, (IX/Y+d)", exec: func(c *CPU, _ byte) {
			v := c.rdW(c.memHL())
			c.setRP3(pp, v)
		}})
		add(0x0F|p<<4, &op{mn: "LD (IX+d)," + rpn[p], um: "LD (IX/Y+d), rr", exec: func(c *CPU, _ byte) {
			a := c.memHL()
			c.wrW(a, c.rp3(pp))
		}})
	}
	add(0x31, &op{mn: "LD IY,(IX+d)", um: "LD IX/Y, (IX/Y+d)", note: "FD 31 = LD IX,(IY+d)", exec: func(c *CPU, _ byte) {
		v := c.rdW(c.memHL())
		*c.otherIdx() = c.mask(v)
	}})
	add(0x37, &op{mn: "LD IX,(IX+d)", um: "LD IX/Y, (IX/Y+d)", exec: func(c *CPU, _ byte) {
		v := c.rdW(c.memHL())
		*c.idxReg() = c.mask(v)
	}})
	add(0x3E, &op{mn: "LD (IX+d),IY", um: "LD (IX/Y+d), IX/Y", note: "FD 3E = LD (IY+d),IX", exec: func(c *CPU, _ byte) {
		a := c.memHL()
		c.wrW(a, c.mask(*c.otherIdx()))
	}})
	add(0x3F, &op{mn: "LD (IX+d),IX", um: "LD (IX/Y+d), IX/Y", exec: func(c *CPU, _ byte) {
		a := c.memHL()
		c.wrW(a, c.mask(*c.idxReg()))
	}})

	// LD r,r' with at least one of H, L, (HL) involved.
	for y := 0; y < 8; y++ {
		for z := 0; z < 8; z++ {
			if y == 6 && z == 6 {
				continue
			}
			code := 0x40 | y<<3 | z
			involved := y == 4 || y == 5 || y == 6 || z == 4 || z == 5 || z == 6
			if !involved {
				continue
			}
			o := ldRR(y, z, true)
			o.mn = idxName(o.mn, y == 6 || z == 6)
			switch {
			case y == 6:
				o.um = "LD (IX/Y+d), r"
			case z == 6:
				o.um = "LD r, (IX/Y+d)"
			case (y == 4 || y == 5) && (z == 4 || z == 5):
				o.um = "LD ir, ir’"
			case y == 4 || y == 5:
				o.um = "LD ir, r"
			default:
				o.um = "LD r, ir"
			}
			add(code, o)
		}
	}
	for y := 0; y < 8; y++ {
		for _, z := range []int{4, 5, 6} {
			o := aluR(y, z, true)
			o.mn = idxName(o.mn, z == 6)
			if z == 6 {
				o.um = umALU(y) + " A, (IX/Y+d)"
			} else {
				o.um = umALU(y) + " A, ir"
			}
			add(0x80|y<<3|z, o)
		}
	}
	add(0xE1, &op{mn: "POP IX", um: "POP IX/Y", exec: func(c *CPU, _ byte) { c.setRP(2, c.pop()) }})
	add(0xE5, &op{mn: "PUSH IX", um: "PUSH IX/Y", exec: func(c *CPU, _ byte) { c.push(c.rp(2)) }})
	add(0xE3, &op{mn: "EX (SP),IX", um: "EX (SP), IX/Y", exec: func(c *CPU, _ byte) { c.exSP() }})
	add(0xE9, &op{mn: "JP (IX)", um: "JP (IX/Y)", internal: 2, exec: func(c *CPU, _ byte) { c.jump(c.rp(2), c.l) }})
	add(0xF9, &op{mn: "LD SP,IX", um: "LD SP, IX/Y", exec: func(c *CPU, _ byte) { c.setSP(c.rp(2)) }})
}

// rp3: BC, DE, HL (never index-substituted), used by the eZ80 multibyte
// indexed loads where the register operand is a plain pair.
func (c *CPU) rp3(p int) uint32 {
	switch p {
	case 0:
		return c.mask(c.BC)
	case 1:
		return c.mask(c.DE)
	}
	return c.mask(c.HL)
}

func (c *CPU) setRP3(p int, v uint32) {
	v = c.mask(v)
	switch p {
	case 0:
		c.BC = v
	case 1:
		c.DE = v
	default:
		c.HL = v
	}
}

func idxName(mn string, mem bool) string {
	out := []rune{}
	rs := []rune(mn)
	for i := 0; i < len(rs); i++ {
		switch {
		case mem && i+3 < len(rs)+1 && string(rs[i:min(i+4, len(rs))]) == "(HL)":
			out = append(out, []rune("(IX+d)")...)
			i += 3
		case !mem && (rs[i] == 'H' || rs[i] == 'L') && (i == 0 || rs[i-1] == ' ' || rs[i-1] == ',') && (i+1 == len(rs) || rs[i+1] == ',' || rs[i+1] == ' '):
			out = append(out, []rune("IX"+string(rs[i]))...)
		default:
			out = append(out, rs[i])
		}
	}
	return string(out)
}

// ---------------------------------------------------------------------------
// CB page (UM0077 Table 108). CB 30-37 (the Z80's undocumented SLL) traps.

func buildCB() {
	for code := 0; code < 256; code++ {
		x, y, z := code>>6, code>>3&7, code&7
		if x == 0 && y == 6 {
			continue
		}
		set(&pageCB, code, cbOp(x, y, z, false))
	}
}

func cbOp(x, y, z int, idx bool) *op {
	mem := z == 6
	target := r8n[z]
	if idx {
		target = "(IX+d)"
	}
	memUM := "(HL)"
	if idx {
		memUM = "(IX/Y+d)"
	}
	switch x {
	case 0:
		um := rotn[y][:len(rotn[y])-1] + " r"
		internal := 0
		if mem {
			um = rotn[y] + memUM
			internal = 1
		}
		return &op{mn: rotn[y] + target, um: um, internal: internal, exec: func(c *CPU, _ byte) {
			if mem {
				a := c.memHL()
				c.wr8(a, c.rot(y, c.rd8(a)))
			} else {
				c.setReg8(z, c.rot(y, c.reg8(z, false)), false)
			}
		}}
	case 1:
		um := "BIT b, r"
		if mem {
			um = "BIT b, " + memUM
		}
		return &op{mn: fmt.Sprintf("BIT %d,%s", y, target), um: um, exec: func(c *CPU, _ byte) {
			if mem {
				c.bit(y, c.rd8(c.memHL()))
			} else {
				c.bit(y, c.reg8(z, false))
			}
		}}
	default:
		setb := x == 3
		name := "RES"
		if setb {
			name = "SET"
		}
		um := name + " b, r"
		internal := 0
		if mem {
			um = name + " b, " + memUM
			internal = 1
		}
		m := byte(1) << uint(y)
		return &op{mn: fmt.Sprintf("%s %d,%s", name, y, target), um: um, internal: internal,
			note: "UM0077 prints 3 (HL) / 5 (IX+d) cycles, one less than a read-modify-write; see DISAGREEMENTS.md",
			exec: func(c *CPU, _ byte) {
				if mem {
					a := c.memHL()
					v := c.rd8(a)
					if setb {
						v |= m
					} else {
						v &^= m
					}
					c.wr8(a, v)
				} else {
					v := c.reg8(z, false)
					if setb {
						v |= m
					} else {
						v &^= m
					}
					c.setReg8(z, v, false)
				}
			}}
	}
}

// DD CB d xx (UM0077 Table 109): only the (IX+d) forms (z=6) exist; the Z80's
// undocumented register-copy forms and SLL trap.
func buildIdxCB() {
	for code := 0; code < 256; code++ {
		x, y, z := code>>6, code>>3&7, code&7
		if z != 6 || (x == 0 && y == 6) {
			continue
		}
		set(&pageIdxCB, code, cbOp(x, y, z, true))
	}
}
