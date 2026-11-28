package ez80emu

import "fmt"

// ED page (UM0077 Table 110). Slots not listed in UM0077 trap, including the
// Z80 mirrors (ED 4C/54/5C... were NEG/RETN/IM mirrors; most are now eZ80
// instructions), ED 70 (Z80 IN F,(C)), ED 71 (OUT (C),0), ED 30 and ED 63/6B
// (the Z80's alternate LD (nn),HL / LD HL,(nn)).
func buildED() {
	add := func(code int, o *op) { set(&pageED, code, o) }

	for y := 0; y < 8; y++ {
		if y == 6 {
			continue
		}
		r := y
		add(y<<3|0, &op{mn: "IN0 " + r8n[y] + ",(n)", um: "IN0 r, (n)", exec: func(c *CPU, _ byte) {
			v := c.portIn(uint16(c.fetch()))
			c.setReg8(r, v, false)
			c.setF(szp(v) | c.F&fC)
		}})
		add(y<<3|1, &op{mn: "OUT0 (n)," + r8n[y], um: "OUT0 (n), r", exec: func(c *CPU, _ byte) {
			n := c.fetch()
			c.portOut(uint16(n), c.reg8(r, false))
		}})
	}
	add(0x31, &op{mn: "LD IY,(HL)", um: "LD IX/Y, (HL)", exec: func(c *CPU, _ byte) { c.IY = c.mask(c.rdW(c.HL)) }})
	add(0x37, &op{mn: "LD IX,(HL)", um: "LD IX/Y, (HL)", exec: func(c *CPU, _ byte) { c.IX = c.mask(c.rdW(c.HL)) }})
	add(0x3E, &op{mn: "LD (HL),IY", um: "LD (HL), IX/Y", exec: func(c *CPU, _ byte) { c.wrW(c.HL, c.mask(c.IY)) }})
	add(0x3F, &op{mn: "LD (HL),IX", um: "LD (HL), IX/Y", exec: func(c *CPU, _ byte) { c.wrW(c.HL, c.mask(c.IX)) }})
	for p := 0; p < 3; p++ {
		pp := p
		add(0x07|p<<4, &op{mn: "LD " + rpn[p] + ",(HL)", um: "LD rr, (HL)", exec: func(c *CPU, _ byte) { c.setRP3(pp, c.rdW(c.HL)) }})
		add(0x0F|p<<4, &op{mn: "LD (HL)," + rpn[p], um: "LD (HL), rr", exec: func(c *CPU, _ byte) { c.wrW(c.HL, c.rp3(pp)) }})
	}

	// LEA (UM0077 p.242-245): rr = index + d at the data width, no flags.
	lea := func(code int, dst string, src int, um string, set func(c *CPU, v uint32)) {
		srcName := [3]string{"", "IX", "IY"}[src]
		add(code, &op{mn: "LEA " + dst + "," + srcName + "+d", um: um, exec: func(c *CPU, _ byte) {
			base := c.IX
			if src == 2 {
				base = c.IY
			}
			d := int8(c.fetch())
			set(c, c.mask(uint32(int32(base)+int32(d))))
		}})
	}
	for p := 0; p < 3; p++ {
		pp := p
		lea(0x02|p<<4, rpn[p], 1, "LEA rr, IX+d", func(c *CPU, v uint32) { c.setRP3(pp, v) })
		lea(0x03|p<<4, rpn[p], 2, "LEA rr, IY+d", func(c *CPU, v uint32) { c.setRP3(pp, v) })
	}
	lea(0x32, "IX", 1, "LEA IX/Y, IX+d", func(c *CPU, v uint32) { c.IX = v })
	lea(0x55, "IY", 1, "LEA IX/Y, IX+d", func(c *CPU, v uint32) { c.IY = v })
	lea(0x54, "IX", 2, "LEA IX/Y, IY+d", func(c *CPU, v uint32) { c.IX = v })
	lea(0x33, "IY", 2, "LEA IX/Y, IY+d", func(c *CPU, v uint32) { c.IY = v })

	// TST A,r / TST A,(HL) / TST A,n (UM0077 p.363-365): flags of A AND v.
	tst := func(c *CPU, v byte) { c.setF(szp(c.A&v) | fH) }
	for y := 0; y < 8; y++ {
		r := y
		if y == 6 {
			add(0x34, &op{mn: "TST A,(HL)", um: "TST A, (HL)", exec: func(c *CPU, _ byte) { tst(c, c.rd8(c.HL)) }})
			continue
		}
		add(y<<3|4, &op{mn: "TST A," + r8n[y], um: "TST A, r", exec: func(c *CPU, _ byte) { tst(c, c.reg8(r, false)) }})
	}
	add(0x64, &op{mn: "TST A,n", um: "TST A, n", exec: func(c *CPU, _ byte) { tst(c, c.fetch()) }})
	add(0x74, &op{mn: "TSTIO n", um: "TSTIO n", exec: func(c *CPU, _ byte) {
		n := c.fetch()
		tst(c, c.portIn(uint16(byte(c.BC)))&n) // port {00h, C} (UM0077 p.367)
	}})

	// x=1 page.
	for y := 0; y < 8; y++ {
		r := y
		if y != 6 {
			add(0x40|y<<3, &op{mn: "IN " + r8n[y] + ",(BC)", um: "IN r, (BC)—also IN r, (C) for Z80 compatibility", exec: func(c *CPU, _ byte) {
				v := c.portIn(uint16(c.BC))
				c.setReg8(r, v, false)
				c.setF(szp(v) | c.F&fC)
			}})
			add(0x41|y<<3, &op{mn: "OUT (BC)," + r8n[y], um: "OUT (BC), r—also OUT (C), r for Z80 compatibility", exec: func(c *CPU, _ byte) {
				c.portOut(uint16(c.BC), c.reg8(r, false))
			}})
		}
	}
	for p := 0; p < 4; p++ {
		pp := p
		sbcUM, adcUM := "SBC HL, rr", "ADC HL, rr"
		if p == 3 {
			sbcUM, adcUM = "SBC HL, SP", "ADC HL, SP"
		}
		add(0x42|p<<4, &op{mn: "SBC HL," + rpn[p], um: sbcUM, exec: func(c *CPU, _ byte) {
			c.HL = c.sbcW(c.mask(c.HL), c.rp(pp))
		}})
		add(0x4A|p<<4, &op{mn: "ADC HL," + rpn[p], um: adcUM, exec: func(c *CPU, _ byte) {
			c.HL = c.adcW(c.mask(c.HL), c.rp(pp))
		}})
		if p == 2 {
			continue // ED 63 / ED 6B are not eZ80 instructions (UM0077 Table 72)
		}
		stUM, ldUM := "LD (Mmn), rr", "LD rr, (Mmn)"
		if p == 3 {
			stUM, ldUM = "LD (Mmn), SP", "LD SP, (Mmn)"
		}
		add(0x43|p<<4, &op{mn: "LD (Mmn)," + rpn[p], um: stUM, exec: func(c *CPU, _ byte) {
			c.wrW(c.imm(), c.rp(pp))
		}})
		add(0x4B|p<<4, &op{mn: "LD " + rpn[p] + ",(Mmn)", um: ldUM, exec: func(c *CPU, _ byte) {
			c.setRP(pp, c.rdW(c.imm()))
		}})
	}
	add(0x44, &op{mn: "NEG", um: "NEG", exec: func(c *CPU, _ byte) {
		v := c.A
		c.A = 0
		c.alu8(2, v)
	}})
	for p := 0; p < 4; p++ {
		pp := p
		um := "MLT rr"
		if p == 3 {
			um = "MLT SP"
		}
		add(0x4C|p<<4, &op{mn: "MLT " + rpn[p], um: um, internal: 4, exec: func(c *CPU, _ byte) {
			v := c.rp(pp)
			c.setRP(pp, (v>>8&0xFF)*(v&0xFF))
		}})
	}
	add(0x45, &op{mn: "RETN", um: "RETN", internal: 2, exec: func(c *CPU, _ byte) {
		c.IEF1 = c.IEF2
		c.doRet(false)
	}})
	add(0x4D, &op{mn: "RETI", um: "RETI", internal: 2, exec: func(c *CPU, _ byte) {
		c.doRet(false)
	}})
	pea := func(code int, src int, um string) {
		add(code, &op{mn: "PEA " + [3]string{"", "IX", "IY"}[src] + "+d", um: um, exec: func(c *CPU, _ byte) {
			base := c.IX
			if src == 2 {
				base = c.IY
			}
			d := int8(c.fetch())
			c.push(uint32(int32(base) + int32(d)))
		}})
	}
	pea(0x65, 1, "PEA IX+d")
	pea(0x66, 2, "PEA IY+d")
	add(0x6D, &op{mn: "LD MB,A", um: "LD MB, A", exec: func(c *CPU, _ byte) {
		if c.ADL { // UM0077 p.215: otherwise a two-cycle NOP
			c.MBASE = c.A
		}
	}})
	add(0x6E, &op{mn: "LD A,MB", um: "LD A, MB", exec: func(c *CPU, _ byte) { c.A = c.MBASE }})
	add(0x7D, &op{mn: "STMIX", um: "STMIX", exec: func(c *CPU, _ byte) { c.MADL = true }})
	add(0x7E, &op{mn: "RSMIX", um: "RSMIX", exec: func(c *CPU, _ byte) { c.MADL = false }})
	add(0x76, &op{mn: "SLP", um: "SLP", exec: func(c *CPU, _ byte) { c.Halted = true }})
	for _, m := range []struct{ code, im int }{{0x46, 0}, {0x56, 1}, {0x5E, 2}} {
		im := byte(m.im)
		add(m.code, &op{mn: fmt.Sprintf("IM %d", m.im), um: "IM n", exec: func(c *CPU, _ byte) { c.IM = im }})
	}
	add(0x47, &op{mn: "LD I,A", um: "LD I, A", exec: func(c *CPU, _ byte) { c.I = c.I&0xFF00 | uint16(c.A) }})
	add(0x4F, &op{mn: "LD R,A", um: "LD R, A", exec: func(c *CPU, _ byte) { c.R = c.A }})
	add(0x57, &op{mn: "LD A,I", um: "LD A, I", exec: func(c *CPU, _ byte) {
		c.A = byte(c.I)
		c.setF(sz(c.A) | b2f(c.IEF2, fPV) | c.F&fC)
	}})
	add(0x5F, &op{mn: "LD A,R", um: "LD A, R", exec: func(c *CPU, _ byte) {
		c.A = c.R
		c.setF(sz(c.A) | b2f(c.IEF2, fPV) | c.F&fC)
	}})
	add(0x67, &op{mn: "RRD", um: "RRD", internal: 1, exec: func(c *CPU, _ byte) {
		v := c.rd8(c.HL)
		nv := c.A<<4 | v>>4
		c.A = c.A&0xF0 | v&0x0F
		c.wr8(c.HL, nv)
		c.setF(szp(c.A) | c.F&fC)
	}})
	add(0x6F, &op{mn: "RLD", um: "RLD", internal: 1, exec: func(c *CPU, _ byte) {
		v := c.rd8(c.HL)
		nv := v<<4 | c.A&0x0F
		c.A = c.A&0xF0 | v>>4
		c.wr8(c.HL, nv)
		c.setF(szp(c.A) | c.F&fC)
	}})
	add(0xC7, &op{mn: "LD I,HL", um: "LD I, HL", exec: func(c *CPU, _ byte) { c.I = uint16(c.HL) }})
	add(0xD7, &op{mn: "LD HL,I", um: "LD HL, I", exec: func(c *CPU, _ byte) {
		c.HL = c.mask(uint32(c.I))
		c.setF(b2f(c.I&0x8000 != 0, fS) | b2f(c.I == 0, fZ) | b2f(c.IEF2, fPV) | c.F&fC)
	}})

	buildBlock(add)
}

// ---------------------------------------------------------------------------
// Block instructions. Each Step performs one iteration; a repeating form that
// has not finished rewinds PC to the instruction start and marks the next
// fetch as a continuation, whose opcode bytes are not charged again
// (UM0077: LDIR = 2 + 3*BC, i.e. the opcode is fetched once).

func (c *CPU) repeatBlock() {
	c.blockCont = true
	c.blockPC = c.start
	c.PC = c.start
}

// decBC decrements BC at the data width and reports whether it is now 0.
func (c *CPU) decBC() bool {
	c.BC = c.mask(c.BC - 1)
	return c.BC == 0
}

func buildBlock(add func(int, *op)) {
	type ld struct {
		code int
		name string
		dir  uint32
		rep  bool
	}
	for _, b := range []ld{{0xA0, "LDI", 1, false}, {0xA8, "LDD", 0xFFFFFFFF, false}, {0xB0, "LDIR", 1, true}, {0xB8, "LDDR", 0xFFFFFFFF, true}} {
		b := b
		add(b.code, &op{mn: b.name, um: b.name, internal: 1, note: "per iteration", exec: func(c *CPU, _ byte) {
			v := c.rd8(c.HL)
			c.wr8(c.DE, v)
			c.HL = c.mask(c.HL + b.dir)
			c.DE = c.mask(c.DE + b.dir)
			zero := c.decBC()
			c.setF(c.F&(fS|fZ|fC) | b2f(!zero, fPV))
			if b.rep && !zero {
				c.repeatBlock()
			}
		}})
	}
	for _, b := range []ld{{0xA1, "CPI", 1, false}, {0xA9, "CPD", 0xFFFFFFFF, false}, {0xB1, "CPIR", 1, true}, {0xB9, "CPDR", 0xFFFFFFFF, true}} {
		b := b
		note := ""
		if b.rep {
			note = "+2 per repeated iteration, +1 on the last (UM0077: 1 + 3*BC)"
		}
		add(b.code, &op{mn: b.name, um: b.name, note: note, exec: func(c *CPU, _ byte) {
			v := c.rd8(c.HL)
			r := c.A - v
			c.HL = c.mask(c.HL + b.dir)
			zero := c.decBC()
			c.setF(sz(r) | b2f((c.A^v^r)&0x10 != 0, fH) | b2f(!zero, fPV) | fN | c.F&fC)
			if b.rep {
				if !zero && r != 0 {
					c.Cycles += 2
					c.repeatBlock()
				} else {
					c.Cycles++
				}
			}
		}})
	}

	// Block I/O. port: 0 = BC[15:0], 1 = {00h, C}, 2 = DE[15:0].
	// cnt: 0 = B, 1 = BC (data width). dC/dDE: change of C / DE; dHL: of HL.
	type bio struct {
		code       int
		name       string
		in         bool
		port, cnt  int
		dHL        uint32
		dC, dDE    byte
		rep, mflag bool
	}
	const m1 = 0xFFFFFFFF
	list := []bio{
		{0xA2, "INI", true, 0, 0, 1, 0, 0, false, false},
		{0xAA, "IND", true, 0, 0, m1, 0, 0, false, false},
		{0xB2, "INIR", true, 0, 0, 1, 0, 0, true, false},
		{0xBA, "INDR", true, 0, 0, m1, 0, 0, true, false},
		{0x84, "INI2", true, 0, 0, 1, 1, 0, false, false},
		{0x8C, "IND2", true, 0, 0, m1, 0xFF, 0, false, false},
		{0x94, "INI2R", true, 2, 1, 1, 0, 1, true, false},
		{0x9C, "IND2R", true, 2, 1, m1, 0, 0xFF, true, false},
		{0x82, "INIM", true, 1, 0, 1, 1, 0, false, true},
		{0x8A, "INDM", true, 1, 0, m1, 0xFF, 0, false, true},
		{0x92, "INIMR", true, 1, 0, 1, 1, 0, true, false},
		{0x9A, "INDMR", true, 1, 0, m1, 0xFF, 0, true, false},
		{0xC2, "INIRX", true, 2, 1, 1, 0, 0, true, false},
		{0xCA, "INDRX", true, 2, 1, m1, 0, 0, true, false},
		{0xA3, "OUTI", false, 0, 0, 1, 0, 0, false, false},
		{0xAB, "OUTD", false, 0, 0, m1, 0, 0, false, false},
		{0xB3, "OTIR", false, 0, 0, 1, 0, 0, true, false},
		{0xBB, "OTDR", false, 0, 0, m1, 0, 0, true, false},
		{0xA4, "OUTI2", false, 0, 0, 1, 1, 0, false, false},
		{0xAC, "OUTD2", false, 0, 0, m1, 0xFF, 0, false, false},
		{0xB4, "OTI2R", false, 2, 1, 1, 0, 1, true, false},
		{0xBC, "OTD2R", false, 2, 1, m1, 0, 0xFF, true, false},
		{0x83, "OTIM", false, 1, 0, 1, 1, 0, false, true},
		{0x8B, "OTDM", false, 1, 0, m1, 0xFF, 0, false, true},
		{0x93, "OTIMR", false, 1, 0, 1, 1, 0, true, false},
		{0x9B, "OTDMR", false, 1, 0, m1, 0xFF, 0, true, false},
		{0xC3, "OTIRX", false, 2, 1, 1, 0, 0, true, false},
		{0xCB, "OTDRX", false, 2, 1, m1, 0, 0, true, false},
	}
	for _, b := range list {
		b := b
		add(b.code, &op{mn: b.name, um: b.name, internal: 1, note: "per iteration", exec: func(c *CPU, _ byte) {
			var port uint16
			switch b.port {
			case 0:
				port = uint16(c.BC)
			case 1:
				port = uint16(byte(c.BC))
			default:
				port = uint16(c.DE)
			}
			var v byte
			if b.in {
				v = c.portIn(port)
				c.wr8(c.HL, v)
			} else {
				v = c.rd8(c.HL)
				c.portOut(port, v)
			}
			c.HL = c.mask(c.HL + b.dHL)
			if b.dC != 0 {
				set8lo(&c.BC, byte(c.BC)+b.dC)
			}
			if b.dDE != 0 {
				c.DE = c.mask(c.DE + uint32(int32(int8(b.dDE))))
			}
			var zero bool
			if b.cnt == 0 {
				old := byte(c.BC >> 8)
				nb := old - 1
				set8hi(&c.BC, nb)
				zero = nb == 0
				if b.mflag {
					// UM0077: S, H, P/V, C "undefined"; we follow CEmu
					// (S, Z from B, H = borrow from bit 4, P/V = C = 0).
					c.setF(sz(nb) | b2f(old&0x0F == 0, fH) | b2f(v&0x80 != 0, fN))
				}
			} else {
				zero = c.decBC()
			}
			if !b.mflag {
				c.setF(c.F&^(fZ|fN) | b2f(zero, fZ) | b2f(v&0x80 != 0, fN))
			}
			if b.rep && !zero {
				c.repeatBlock()
			}
		}})
	}
}
