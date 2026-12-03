package spectrum

import (
	"fmt"
)

// Memory implements z80.MemoryAccessor with banked ROM/RAM and ULA contention.
type Memory struct {
	// ROM pages (up to 4 x 16KB)
	ROM [4][16384]byte

	// RAM pages (up to 8 x 16KB for 128K models)
	RAM [8][16384]byte
	// Optional Scorpion memory extension; existing 128K snapshot API stays intact.
	ExtendedRAM    [8][16384]byte
	scorpionPaging bool
	scorpionPort   byte
	pagingPort     byte
	// Optional Pentagon 256/512/1024 memory: pentPages RAM pages in all,
	// pages 8.. live in pentExt; eff7 is the last value written to port $EFF7.
	pentPages int
	pentExt   [][16384]byte
	eff7      byte

	// Current page mappings (index into ROM/RAM arrays)
	romPage   int // which ROM page at $0000-$3FFF
	ramPage5  int // always page 5 at $4000-$7FFF (screen)
	ramPage2  int // always page 2 at $8000-$BFFF
	ramPageHi int // switchable page at $C000-$FFFF (default: 0)

	// Screen page: which RAM page contains the displayed screen.
	// Usually 5, but 128K can switch to page 7.
	screenPage int

	// Contention table (nil = no contention)
	contentionTable []int
	tstatesPerLine  int
	firstScreenLine int
	linesPerFrame   int

	// Paging locked (128K: bit 5 of $7FFD)
	pagingLocked bool

	// Reference to CPU T-state counter for contention calculations
	getTstates func() int
	addTstates func(int)

	// 48K mode (flat memory, no banking)
	is48K bool

	// Profiler (nil = disabled)
	profiler *Profiler
}

// NewMemory48K creates a flat 48K memory layout: ROM + pages 5, 2, 0.
func NewMemory48K(mode *VideoMode) *Memory {
	m := &Memory{
		romPage:    0,
		ramPage5:   5,
		ramPage2:   2,
		ramPageHi:  0,
		screenPage: 5,
		is48K:      true,
	}
	m.contentionTable = GenerateContentionTable(mode)
	m.tstatesPerLine = mode.TStatesPerLine
	m.firstScreenLine = mode.FirstScreenLine
	m.linesPerFrame = mode.LinesPerFrame
	return m
}

// NewMemory128K creates a banked 128K memory layout.
func NewMemory128K(mode *VideoMode) *Memory {
	m := &Memory{
		romPage:    0,
		ramPage5:   5,
		ramPage2:   2,
		ramPageHi:  0,
		screenPage: 5,
		is48K:      false,
	}
	m.contentionTable = GenerateContentionTable(mode)
	m.tstatesPerLine = mode.TStatesPerLine
	m.firstScreenLine = mode.FirstScreenLine
	m.linesPerFrame = mode.LinesPerFrame
	return m
}

// SetTstateAccessors provides functions to read and modify the CPU T-state counter.
func (m *Memory) SetTstateAccessors(get func() int, add func(int)) {
	m.getTstates = get
	m.addTstates = add
}

// LoadROM loads ROM data into the specified page.
func (m *Memory) LoadROM(page int, data []byte) error {
	if page < 0 || page >= 4 {
		return fmt.Errorf("invalid ROM page %d", page)
	}
	n := len(data)
	if n > 16384 {
		n = 16384
	}
	copy(m.ROM[page][:n], data[:n])
	return nil
}

// isContended returns true if the address is in contended memory ($4000-$7FFF).
func (m *Memory) isContended(addr uint16) bool {
	if m.contentionTable == nil {
		return false
	}
	return addr >= 0x4000 && addr < 0x8000
}

// contentionDelay returns the delay for a contended access at the current T-state.
func (m *Memory) contentionDelay() int {
	if m.getTstates == nil || m.contentionTable == nil {
		return 0
	}
	t := m.getTstates()
	line := t / m.tstatesPerLine
	displayLine := line - m.firstScreenLine
	if displayLine < 0 || displayLine >= 192 {
		return 0
	}
	col := t % m.tstatesPerLine
	if col >= len(m.contentionTable) {
		return 0
	}
	return m.contentionTable[col]
}

// pageForAddr returns a pointer to the RAM/ROM page and offset for a given address.
func (m *Memory) readByte(addr uint16) byte {
	switch {
	case addr < 0x4000:
		if m.scorpionPaging && m.scorpionPort&1 != 0 {
			return m.RAM[0][addr]
		}
		return m.ROM[m.romPage][addr]
	case addr < 0x8000:
		return m.RAM[m.ramPage5][addr-0x4000]
	case addr < 0xC000:
		return m.RAM[m.ramPage2][addr-0x8000]
	default:
		return m.ReadRAMDirect(m.ramPageHi, addr-0xC000)
	}
}

func (m *Memory) writeByte(addr uint16, val byte) {
	switch {
	case addr < 0x4000:
		if m.scorpionPaging && m.scorpionPort&1 != 0 {
			m.RAM[0][addr] = val
		}
		return
	case addr < 0x8000:
		m.RAM[m.ramPage5][addr-0x4000] = val
	case addr < 0xC000:
		m.RAM[m.ramPage2][addr-0x8000] = val
	default:
		m.WriteRAMDirect(m.ramPageHi, addr-0xC000, val)
	}
}

// ---- z80.MemoryAccessor implementation ----

func (m *Memory) ReadByte(addr uint16) byte {
	if m.isContended(addr) {
		delay := m.contentionDelay()
		if delay > 0 && m.addTstates != nil {
			m.addTstates(delay)
		}
	}
	if m.addTstates != nil {
		m.addTstates(3) // memory access = 3 T-states
	}
	if m.profiler != nil {
		if addr >= 0xC000 {
			m.profiler.OnMemReadPaged(addr, m.ramPageHi)
		} else {
			m.profiler.ReadCount[addr]++
		}
	}
	return m.readByte(addr)
}

func (m *Memory) WriteByte(addr uint16, val byte) {
	if m.isContended(addr) {
		delay := m.contentionDelay()
		if delay > 0 && m.addTstates != nil {
			m.addTstates(delay)
		}
	}
	if m.addTstates != nil {
		m.addTstates(3)
	}
	if m.profiler != nil {
		if addr >= 0xC000 {
			m.profiler.OnMemWritePaged(addr, m.ramPageHi)
		} else {
			m.profiler.WriteCount[addr]++
		}
	}
	m.writeByte(addr, val)
}

func (m *Memory) ReadByteInternal(addr uint16) byte {
	return m.readByte(addr)
}

func (m *Memory) WriteByteInternal(addr uint16, val byte) {
	m.writeByte(addr, val)
}

func (m *Memory) ContendRead(addr uint16, time int) {
	if m.isContended(addr) {
		delay := m.contentionDelay()
		if delay > 0 && m.addTstates != nil {
			m.addTstates(delay)
		}
	}
	if m.addTstates != nil {
		m.addTstates(time)
	}
}

func (m *Memory) ContendReadNoMreq(addr uint16, time int) {
	if m.isContended(addr) {
		delay := m.contentionDelay()
		if delay > 0 && m.addTstates != nil {
			m.addTstates(delay)
		}
	}
	if m.addTstates != nil {
		m.addTstates(time)
	}
}

func (m *Memory) ContendReadNoMreq_loop(addr uint16, time int, count uint) {
	for i := uint(0); i < count; i++ {
		m.ContendReadNoMreq(addr, time)
	}
}

func (m *Memory) ContendWriteNoMreq(addr uint16, time int) {
	if m.isContended(addr) {
		delay := m.contentionDelay()
		if delay > 0 && m.addTstates != nil {
			m.addTstates(delay)
		}
	}
	if m.addTstates != nil {
		m.addTstates(time)
	}
}

func (m *Memory) ContendWriteNoMreq_loop(addr uint16, time int, count uint) {
	for i := uint(0); i < count; i++ {
		m.ContendWriteNoMreq(addr, time)
	}
}

func (m *Memory) Read(addr uint16) byte {
	return m.readByte(addr)
}

func (m *Memory) Write(addr uint16, val byte, protectROM bool) {
	if protectROM && addr < 0x4000 {
		return
	}
	m.writeByte(addr, val)
}

func (m *Memory) Data() []byte {
	// Return a flat 64KB view. This is mainly used by the disassembler.
	data := make([]byte, 65536)
	for i := 0; i < 16384; i++ {
		data[i] = m.readByte(uint16(i))
		data[0x4000+i] = m.RAM[m.ramPage5][i]
		data[0x8000+i] = m.RAM[m.ramPage2][i]
		data[0xC000+i] = m.ReadRAMDirect(m.ramPageHi, uint16(i))
	}
	return data
}

// ---- 128K paging ----

// SetPaging configures 128K memory paging from port $7FFD value.
//
//	Bits 0-2: RAM page at $C000
//	Bit 3:    Screen page (0=page 5, 1=page 7)
//	Bit 4:    ROM page (0=128K ROM, 1=48K ROM)
//	Bit 5:    Lock paging (no further changes until reset)
func (m *Memory) SetPaging(val byte) {
	if m.is48K || m.pagingLocked {
		return
	}

	m.pagingPort = val
	m.ramPageHi = int(val & 0x07)
	if m.pentPages > 8 {
		m.ramPageHi |= m.pentagonHighBits(val)
	}
	if m.scorpionPaging {
		m.ramPageHi |= int((m.scorpionPort & 0x10) >> 1)
	}

	if val&0x08 != 0 {
		m.screenPage = 7
	} else {
		m.screenPage = 5
	}

	if val&0x10 != 0 {
		m.romPage = 1
	} else {
		m.romPage = 0
	}

	if m.scorpionPaging && m.scorpionPort&2 != 0 {
		m.romPage = 2
	}
	if val&0x20 != 0 && !m.pentagon1024Mode() {
		m.pagingLocked = true
	}
}

// PageHi returns the RAM page index currently mapped at $C000-$FFFF.
func (m *Memory) PageHi() int {
	return m.ramPageHi
}

// SetPagingForce applies a port $7FFD value unconditionally (ignoring lock).
// Used by snapshot loaders that need to restore exact paging state.
func (m *Memory) SetPagingForce(val byte) {
	m.pagingLocked = false
	m.SetPaging(val)
}

// ScreenPage returns the RAM page index currently used for display.
func (m *Memory) ScreenPage() int {
	return m.screenPage
}

// ReadScreen reads a byte from the screen page at the given offset (0-16383).
func (m *Memory) ReadScreen(offset uint16) byte {
	if offset < 16384 {
		return m.RAM[m.screenPage][offset]
	}
	return 0
}

// ReadRAMDirect reads a byte directly from a specific RAM page and offset.
// Used by snapshot savers.
func (m *Memory) ReadRAMDirect(page int, offset uint16) byte {
	if offset < 16384 {
		if page >= 0 && page < 8 {
			return m.RAM[page][offset]
		}
		if m.scorpionPaging && page >= 8 && page < 16 {
			return m.ExtendedRAM[page-8][offset]
		}
		if page >= 8 && page < m.pentPages {
			return m.pentExt[page-8][offset]
		}
	}
	return 0
}

// WriteRAMDirect writes a byte directly to a specific RAM page and offset.
// Used by snapshot loaders.
func (m *Memory) WriteRAMDirect(page int, offset uint16, val byte) {
	if offset < 16384 {
		if page >= 0 && page < 8 {
			m.RAM[page][offset] = val
		}
		if m.scorpionPaging && page >= 8 && page < 16 {
			m.ExtendedRAM[page-8][offset] = val
		}
		if page >= 8 && page < m.pentPages {
			m.pentExt[page-8][offset] = val
		}
	}
}

// ResetPaging unlocks paging and resets to defaults.
func (m *Memory) ResetPaging() {
	m.pagingLocked = false
	m.scorpionPort = 0
	m.pagingPort = 0
	m.eff7 = 0
	m.romPage = 0
	m.ramPageHi = 0
	m.screenPage = 5
}

// Is48K returns true if this is a 48K memory layout (no banking).
func (m *Memory) Is48K() bool {
	return m.is48K
}

// RAMPages returns a pointer to all 8 RAM pages (for profiler snapshot).
func (m *Memory) RAMPages() *[8][16384]byte {
	return &m.RAM
}

// ROMPages returns a pointer to all 4 ROM pages (for profiler snapshot).
func (m *Memory) ROMPages() *[4][16384]byte {
	return &m.ROM
}

// PagingState reconstructs the port $7FFD value from current state.
func (m *Memory) PagingState() byte {
	if m.scorpionPaging || m.pentPages > 8 {
		return m.pagingPort
	}
	var val byte
	val |= byte(m.ramPageHi & 0x07)
	if m.screenPage == 7 {
		val |= 0x08
	}
	if m.romPage == 1 {
		val |= 0x10
	}
	if m.pagingLocked {
		val |= 0x20
	}
	return val
}

// EnableScorpionPaging enables only the Scorpion 256K memory map, not ROM,
// disk hardware, video timings or turbo. Configure before constructing Ports.
func (m *Memory) EnableScorpionPaging()       { m.scorpionPaging = true; m.ResetPaging() }
func (m *Memory) ScorpionPagingEnabled() bool { return m.scorpionPaging }
func (m *Memory) ScorpionPagingState() byte   { return m.scorpionPort }

// $1FFD bit4 selects banks8..15; bit0 maps writable RAM0 at $0000;
// bit1 selects ROM2. The $7FFD lock prevents changing the memory map.
func (m *Memory) SetScorpionPaging(val byte) {
	if !m.scorpionPaging || m.pagingLocked {
		return
	}
	m.scorpionPort = val
	m.SetPaging(m.pagingPort)
}

// ---- Pentagon 256/512/1024 memory ----
//
// The common scheme (clones differ; this is the one modelled):
//   - $7FFD bits 0-2 select RAM page bits 0-2 at $C000, as on any 128K;
//   - Pentagon 256: bit 6 is page bit 3 (16 pages);
//   - Pentagon 512: bits 6 and 7 are page bits 3 and 4 (32 pages);
//   - Pentagon 1024: also bit 5 is page bit 5 (64 pages) while bit 2 of
//     port $EFF7 is 0 ("1024 mode", the value after reset); then bit 5 does
//     not lock paging. With $EFF7 bit 2 = 1 bit 5 locks as on a 128K and
//     only 32 pages are reachable.
// Unused page bits are ignored, so larger page numbers wrap (a program can
// size memory by writing signatures and looking for the wrap).

// EnablePentagonMemory switches the 128K layout to Pentagon 256, 512 or 1024
// KB (kb). Configure before constructing Ports (the $EFF7 port is registered
// only for 1024). It resets paging.
func (m *Memory) EnablePentagonMemory(kb int) error {
	pages := map[int]int{256: 16, 512: 32, 1024: 64}[kb]
	if pages == 0 || m.is48K || m.scorpionPaging {
		return fmt.Errorf("pentagon memory: %d KB not supported here (256, 512, 1024 on a 128K layout)", kb)
	}
	m.pentPages = pages
	m.pentExt = make([][16384]byte, pages-8)
	m.ResetPaging()
	return nil
}

// PentagonPages returns the number of RAM pages of a Pentagon 256/512/1024
// layout (0 for the plain 128K layout).
func (m *Memory) PentagonPages() int { return m.pentPages }

// SetEFF7 handles a write to port $EFF7 (Pentagon 1024: bit 2 = 128K mode).
// The new mode applies from the next $7FFD write.
func (m *Memory) SetEFF7(val byte) { m.eff7 = val }

func (m *Memory) pentagon1024Mode() bool { return m.pentPages == 64 && m.eff7&0x04 == 0 }

func (m *Memory) pentagonHighBits(val byte) int {
	hi := int(val>>6&1) << 3
	if m.pentPages >= 32 {
		hi |= int(val>>7&1) << 4
	}
	if m.pentagon1024Mode() {
		hi |= int(val>>5&1) << 5
	}
	return hi
}
