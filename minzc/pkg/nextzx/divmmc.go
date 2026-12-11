package nextzx

// DivMMC memory and automatic paging (zxnext.vhd "divmmc" and
// device/divmmc.vhd, core commit b047011d).
//
// Port $E3: bit 7 conmem, bit 6 mapram (once set it stays set until NextReg
// $09 bit 3 is written as 1 or a reset), bits 3-0 the RAM bank for
// $2000-$3FFF; reads give bits 7-6 and 3-0. With conmem or automap active,
// $0000-$1FFF shows the DivMMC ROM (read-only), or RAM bank 3 when mapram is
// set (read-only then), and $2000-$3FFF the selected RAM bank (read-only
// when mapram is set and the bank is 3). The overlay comes before Layer 2
// mapping and the MMU (and so also hides RAM mapped in MMU0/1). The port and
// automap need NextReg $83 bit 0; automap also needs NextReg $0A bit 4.
//
// Automap is decided at each instruction fetch (M1) from its address:
// the entry points $0000-$0038 (step 8) enabled in $B8, "always" or "ROM3
// only" in $B9, instant or delayed in $BA; from $BB: $3Dxx (instant, ROM3),
// $1FF8-$1FFF (delayed off), $04C6/$0562/$04D7/$056A (delayed, ROM3),
// $0066 with the NMI button (not modelled: no button, so never). Instant:
// the fetch at the entry point already sees DivMMC; delayed: the fetch
// sees the ROM and everything after it (the instruction's operands too)
// sees DivMMC; delayed off at $1FF8-$1FFF: the fetch still sees DivMMC,
// what follows does not. "ROM3" entry points act only when the address is
// in ROM (not MMU RAM, not Layer 2 mapped) and the selected ROM is ROM 3
// (48K BASIC), or the alternate ROM in its 48K role. RETN unmaps.
//
// Instruction-level simplification: the decision is made once per
// instruction from its first opcode byte; the extra M1 fetches of prefixed
// instructions (CB, DD, ED, FD) do not re-evaluate entry points.
// UNVERIFIED: whether any program depends on a prefixed instruction
// sitting on an entry point.

type divState struct {
	e3      byte
	held    bool // automap_held after the last fetch
	mapped  bool // the overlay seen by this instruction's non-fetch accesses
	fetchPC uint16
	fetchOn bool // the overlay state for the opcode fetch at fetchPC
	inFetch bool // an instruction is being executed (fetchPC valid)
	rom     [PageSize]byte
	ram     [16][PageSize]byte
}

// divPortEn: NextReg $83 bit 0 (port $E3 and DivMMC paging).
func (m *Machine) divPortEn() bool { return m.Regs[0x83]&1 != 0 }

// divAutomapEn: automap is reset unless the port and NextReg $0A bit 4 are on.
func (m *Machine) divAutomapEn() bool { return m.divPortEn() && m.Regs[0x0A]&0x10 != 0 }

// divOn reports whether the DivMMC overlay covers address a (< $4000) for
// this access.
func (m *Machine) divOn(a uint16) bool {
	if !m.divPortEn() {
		return false
	}
	if m.div.e3&0x80 != 0 {
		return true
	}
	if m.div.inFetch && a == m.div.fetchPC {
		return m.div.fetchOn
	}
	return m.div.mapped
}

// divRead reads the overlay at a (< $4000).
func (m *Machine) divRead(a uint16) byte {
	if a < 0x2000 {
		if m.div.e3&0x40 != 0 {
			return m.div.ram[3][a]
		}
		return m.div.rom[a]
	}
	return m.div.ram[m.div.e3&15][a-0x2000]
}

// divWrite writes the overlay at a (< $4000); read-only parts drop the write.
func (m *Machine) divWrite(a uint16, v byte) {
	if a < 0x2000 {
		return // ROM, or bank 3 under mapram: read-only
	}
	b := m.div.e3 & 15
	if m.div.e3&0x40 != 0 && b == 3 {
		return
	}
	m.div.ram[b][a-0x2000] = v
}

func (m *Machine) outE3(v byte) {
	if !m.divPortEn() {
		return
	}
	m.div.e3 = v&0x8F | (v|m.div.e3)&0x40
}

func (m *Machine) inE3() byte { return m.div.e3 & 0xCF }

// divRetn: RETN clears automap.
func (m *Machine) divRetn() { m.div.held, m.div.mapped = false, false }

// divFetch evaluates the automap entry points for the instruction fetched at
// pc and sets the overlay state for its fetch and its other accesses.
func (m *Machine) divFetch(pc uint16) {
	m.div.inFetch, m.div.fetchPC = true, pc
	if !m.divAutomapEn() {
		m.div.held, m.div.mapped, m.div.fetchOn = false, false, false
		return
	}
	active := pc < 0x4000 // sram_pre_override(2): no Multiface modelled
	var instant, delayed, off, r3instant, r3delayed bool
	if active {
		if pc&0xFFC7 == 0 { // $0000, $0008 ... $0038
			bit := byte(1) << (pc >> 3 & 7)
			if m.Regs[0xB8]&bit != 0 {
				valid := m.Regs[0xB9]&bit != 0
				inst := m.Regs[0xBA]&bit != 0
				switch {
				case valid && inst:
					instant = true
				case valid:
					delayed = true
				case inst:
					r3instant = true
				default:
					r3delayed = true
				}
			}
		}
		bb := m.Regs[0xBB]
		switch {
		case pc >= 0x1FF8 && pc <= 0x1FFF && bb&0x40 != 0:
			off = true
		case pc>>8 == 0x3D && bb&0x80 != 0:
			r3instant = true
		case pc == 0x04C6 && bb&0x04 != 0, pc == 0x0562 && bb&0x08 != 0,
			pc == 0x04D7 && bb&0x10 != 0, pc == 0x056A && bb&0x20 != 0:
			r3delayed = true
		}
	}
	rom3 := (r3instant || r3delayed) && m.divROM3At(pc)
	if !rom3 {
		r3instant, r3delayed = false, false
	}
	now := m.div.held || instant || r3instant
	hold := instant || delayed || r3instant || r3delayed || (m.div.held && !off)
	m.div.fetchOn = now
	m.div.held = hold
	m.div.mapped = hold
}

// divROM3At: the fetch at pc (< $4000) reads ROM 3, the 48K BASIC ROM
// (sram_divmmc_automap_rom3_en): a ROM slot, no Layer 2 read mapping there,
// and either the alternate ROM in its 48K role or ROM 3 selected.
func (m *Machine) divROM3At(pc uint16) bool {
	if m.slot[pc>>13] != ROMPage {
		return false
	}
	if m.l2Port&4 != 0 {
		if _, ok := m.l2Map(pc, false); ok {
			return false
		}
	}
	_, rom3, alt128n := m.romSelect()
	if m.altROMRead() {
		return alt128n
	}
	return rom3
}
