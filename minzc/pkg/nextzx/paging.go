package nextzx

// ROM banking and the Spectrum paging ports (zxnext.vhd "rom address
// computation", "128K MEMORY PAGING" and "MMUs are set by nextreg and
// spectrum ports", core commit b047011d).
//
// ROM memory is 64 KB: four 16 KB ROMs (the core's SRAM $000000-$00FFFF),
// plus the two 16 KB alternate ROMs ($018000 "128K", $01C000 "48K"). Which
// ROM slots 0-1 show (when they hold page $FF) follows the machine type
// (NextReg $03): 48K always ROM 0; +3 (and the Next): ROM = port $1FFD bit 2
// : port $7FFD bit 4, ROM 3 being 48K BASIC; 128K/Pentagon: ROM = $7FFD
// bit 4. NextReg $8C bits 5-4 lock ROM1/ROM0 in place of the port
// selection. With $8C bit 7 the alternate ROM replaces the ROM on reads
// (bit 6 = 0) or receives the writes (bit 6 = 1); which of the two follows
// the 128/48 role of the selected ROM. Other ROM writes are dropped.
//
// Ports (write only here): $7FFD (A15 = 0, A1-0 = 01, not $1FFD; on the +3
// type also A14 = 1), $1FFD (A15-12 = 0001, A1-0 = 01), $DFFD (A15-12 =
// 1101, A1-0 = 01; bits 3-0 extend the $7FFD RAM bank to 7 bits). Bit 5 of
// $7FFD locks all three. NextReg $8E reads and writes the three as one
// register; $8F selects the mapping mode (only mode 0, standard +3, is
// modelled; the Pentagon 512K/1024K modes are not). Port $EFF7 is not
// modelled. After a write the MMU follows the core: +3 special (all-RAM)
// mode maps four RAM banks from $1FFD bits 2-1; otherwise MMU0/1 return to
// the ROM, MMU2-5 return to banks 5 and 2 only when leaving special mode,
// and MMU6/7 take the selected bank (except for a $8E write with bit 3
// clear).
//
// A model without a card boot keeps the paging decode it always had (no
// A14 condition on $7FFD): New sets the machine type to 0 ("legacy"), whose
// ROM selection is the +3 one; LoadROM with one 16 KB image puts it in all
// four ROM banks, so programs see one ROM whatever they page.

const (
	machLegacy = 0
	mach48     = 1
	mach128    = 2
	machP3     = 3
	machPent   = 4
)

// romSelect returns the selected ROM (0-3), whether it is ROM 3 (48K BASIC)
// and the alternate ROM's 128/48 role (true: the 48K alternate ROM).
func (m *Machine) romSelect() (bank int, rom3, alt128n bool) {
	lock1 := m.Regs[0x8C]&0x20 != 0
	lock0 := m.Regs[0x8C]&0x10 != 0
	p7 := m.p7ffd >> 4 & 1
	p1 := m.p1ffd >> 2 & 1
	switch m.machType {
	case mach48:
		return 0, true, !(!lock1 && lock0)
	case mach128, machPent:
		if lock1 || lock0 {
			return b2i(lock1), lock1, lock1
		}
		return int(p7), p7 == 1, p7 == 1
	default: // +3 / Next (and the legacy model)
		if lock1 || lock0 {
			return b2i(lock1)<<1 | b2i(lock0), lock1 && lock0, lock1
		}
		bank = int(p1<<1 | p7)
		return bank, bank == 3, p7 == 1
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// altROMRead: the alternate ROM replaces the ROM for reads.
func (m *Machine) altROMRead() bool { return m.Regs[0x8C]&0xC0 == 0x80 }

func (m *Machine) romRead(a uint16) byte {
	bank, _, alt := m.romSelect()
	if m.altROMRead() {
		return m.altROM[b2i(alt)][a&0x3FFF]
	}
	return m.rom[bank<<14|int(a&0x3FFF)]
}

func (m *Machine) romWrite(a uint16, v byte) {
	if m.Regs[0x8C]&0xC0 == 0xC0 {
		_, _, alt := m.romSelect()
		m.altROM[b2i(alt)][a&0x3FFF] = v
	}
}

// isPort7FFD applies the $7FFD decode (see the package comment above).
func (m *Machine) isPort7FFD(a uint16) bool {
	if a&0x8003 != 0x0001 || a&0xF000 == 0x1000 || a&0xF7 == 0xF1 {
		return false
	}
	return m.machType != machP3 || a&0x4000 != 0
}

func (m *Machine) pagingLocked() bool { return m.p7ffd&0x20 != 0 }

func (m *Machine) out1FFD(v byte) {
	if m.pagingLocked() {
		return
	}
	old := m.p1ffd & 1
	m.p1ffd = v & 7
	m.pagingChanged(old == 1, true)
}

func (m *Machine) outDFFD(v byte) {
	if m.pagingLocked() {
		return
	}
	m.pdffd = v & 0x1F
	m.pagingChanged(false, true)
}

// write8E is a NextReg $8E write.
func (m *Machine) write8E(v byte) {
	old := m.p1ffd & 1
	if v&8 != 0 {
		m.p7ffd = m.p7ffd&^7 | v>>4&7
		m.pdffd = m.pdffd&^0x0F | v>>7
	}
	if v&4 == 0 {
		m.p7ffd = m.p7ffd&^0x10 | (v&1)<<4
	}
	m.p1ffd = m.p1ffd&^7 | (v>>1&1)<<2 | (v&1)<<1 | v>>2&1
	m.Regs[0x69] = m.Regs[0x69]&^0x40 | m.p7ffd<<3&0x40
	m.pagingChanged(old == 1, v&8 != 0)
}

// read8E composes NextReg $8E from the paging ports.
func (m *Machine) read8E() byte {
	v := (m.pdffd&1)<<7 | (m.p7ffd&7)<<4 | 8 | (m.p1ffd&1)<<2 | (m.p1ffd>>2&1)<<1
	if m.p1ffd&1 == 0 {
		v |= m.p7ffd >> 4 & 1
	} else {
		v |= m.p1ffd >> 1 & 1
	}
	return v
}

// pagingChanged updates the MMU after a paging port or $8E write.
func (m *Machine) pagingChanged(specialOld, ramChange bool) {
	set := func(s int, p byte) {
		m.Regs[0x50+s] = p
		if s < 2 && m.dot != nil && m.dot.on {
			return // a dot command's DivMMC overlay stays (dotsnx.go)
		}
		m.slot[s] = p
	}
	if m.p1ffd&1 != 0 { // +3 special (all-RAM) mode
		b2, b1 := m.p1ffd>>2&1, m.p1ffd>>1&1
		hi := (b2 | b1) << 3
		set(0, hi)
		set(1, hi|1)
		set(2, hi|(b2&b1)<<2|2)
		set(3, hi|(b2&b1)<<2|3)
		set(4, hi|4)
		set(5, hi|5)
		lo := (^b2 & b1 & 1) << 3
		set(6, lo|6)
		set(7, lo|7)
		return
	}
	set(0, ROMPage)
	set(1, ROMPage)
	if specialOld {
		set(2, 0x0A)
		set(3, 0x0B)
		set(4, 0x04)
		set(5, 0x05)
	}
	if specialOld || ramChange {
		bank := (m.pdffd&0x0F)<<3 | m.p7ffd&7
		if m.machType == machLegacy {
			bank = m.p7ffd & 7
		}
		set(6, bank*2)
		set(7, bank*2+1)
	}
}
