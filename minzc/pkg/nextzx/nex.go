package nextzx

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// NEX file: 512-byte header, optional palette and loading screens, then the
// present 16 KB banks in the order 5,2,0,1,3,4,6,7,8..111.
//
// Sources: the wiki "NEX file format" page (V1.2, the version the official
// distribution supports), the wiki "Alternative NEX file formats" page (the
// V1.3 extensions sjasmplus also writes) and the official loader
// (tbblue src/asm/nexload/nexload.asm v18, commit 3a892b03).
//
// Header fields used: 0 "Next", 4-7 version, 10 loading-screen flags,
// 11 border, 12 SP, 14 PC, 18..129 bank-present flags, 134 preserve
// registers, 138 Layer 2 palette offset (V1.3 320/640 screens), 139 entry
// bank (mapped at $C000), 140-141 file handle option; V1.3: 144-147 offset
// of the first bank (used when non-zero), 152 screen flags 2, 153 copper
// block, 154-157 tilemap registers.
//
// Loading screens (byte 10): 128 no palette, 64 "flags 2" (V1.3: byte 152 =
// 1 Layer 2 320x256, 2 Layer 2 640x256, 3 tilemap), 16 Timex HiColour, 8
// Timex HiRes, 4 LoRes, 2 ULA, 1 Layer 2 256x192. Blocks follow the header in
// that order (bit 1 .. bit 4, then the flags-2 screen, then the V1.3 copper
// block): a 512-byte palette (9-bit pairs as written through NextReg $44)
// unless bit 7 is set or a ULA/HiRes/HiColour screen is present (nexload.asm
// reads it only then), Layer 2 256x192 49152 bytes, ULA 6912, LoRes / HiRes /
// HiColour 12288 each, Layer 2 320x256 / 640x256 81920, tilemap no data
// (its map is in bank 5). The loader shows a Layer 2 screen from banks 9-11
// (9-13 for 320x256 / 640x256), the ULA screen from bank 5 and the LoRes
// screen from bank 5 ($4000 and $6000, 6144 bytes each); the palette goes
// to the first Layer 2 palette, or with a LoRes screen to the first ULA
// palette with ULANext on ($43 = $01, nexload.asm line 430), or (V1.3, not
// in the official loader, which refuses V1.3 files) to the tilemap palette
// for a tilemap screen. Each screen sets port $123B (Layer 2 on for the
// Layer 2 screen, off otherwise), $15 (1, or $81 for LoRes) and port $FF
// (0, 3 for LoRes, 2 for HiColour, 6 + header byte 138 bits 5-3 for HiRes)
// as nexload.asm lines 440-511 do; the last one loaded wins. HiRes and
// HiColour screens go to $4000 and $6000 of bank 5 like LoRes. The
// border is the header's (byte 11) only when a loading screen is present,
// else 0 (nexload.asm lines 319 and 512).
//
// For every file nexload.asm first (loadbig, lines 249-284 and 319-320)
// sets 14 MHz, $42 = 15, $43 = 0, ULA palette entry $18 = $E3 through
// $40/$41, port $123B = 0, $15 = 1, MMU2-7 = banks 5, 2, 0, the border to 0
// and the attributes $5800-$5AFF to 0. Unless byte 134 asks to preserve
// them, the registers are then reset (lines 326-407): copper stopped, $06
// DivMMC automatic paging off and Multiface on, $08 bits 7, 6, 3, 2, 1 set
// and 5, 0 clear (bit 4, the speaker, kept), CPU 28 MHz ($07 = 3), Layer 2
// banks 9 / 12, global transparency $E3, $15 = 1 (sprites on, SLU), Layer 2
// scroll 0, all four clip windows reset, LoRes scroll 0, $42 = 15, the ULA
// palette set to the loader's 16 colours repeated, Layer 2 and sprite
// palettes RRRGGGBB = index, fallback colour 0, sprite transparency $E3,
// MMU0-1 = ROM. The palette writes leave $43 = $20 (the first sprite
// palette selected for writing, auto-increment on, ULANext off) and the
// index $40 at 0 after its wrap; nothing later in the loader writes $43
// unless a loading-screen palette follows ($43 = $10, or $01 for LoRes).
// So a program that writes $40/$41 without setting $43 changes the sprite
// palette, on the machine as here (lines 400-403).
//
// File handle (140-141): 0 = no handle; 1-$3FFF = BC holds the handle of
// the .nex file (B = 0), open for reading just after the last bank; $4000
// and above = the handle is written to that address. The handle is served
// by the esxDOS traps (esxdos.go).
//
// Ignored: 8 RAM required, 9 bank count, 16-17 extra files, 130-133 loading
// bar and delays (no loader time is modelled), 135-137 required core
// version, 142 expansion bus, 143 and 508-511 checksum, 148-151 command
// line buffer, 158 loading bar position.
//
// UNVERIFIED: the interrupt state at entry (the loader jumps through RST
// $20 into NextZXOS; here DI), whether NextZXOS's RST $20 changes any
// register on the way, and the machine state beyond the registers the
// loader sets (here the state New gives).

// nexLoaderULA is the ULA palette nexload.asm programs (RRRGGGBB, written
// through NextReg $41): black, blue, red, magenta, green, cyan, yellow,
// white, then the bright set.
var nexLoaderULA = [16]byte{
	0x00, 0x02, 0xA0, 0xA2, 0x14, 0x16, 0xB4, 0xB6,
	0x00, 0x03, 0xE0, 0xE7, 0x1C, 0x1F, 0xFC, 0xFF,
}

type nexScreen struct {
	bit, flags2 byte
	size        int
	l2mode      int // -1: ULA or tilemap, -2: LoRes, -3: Timex HiRes, -4: Timex HiColour
	name        string
}

var nexScreens = []nexScreen{
	{bit: 0x01, size: 49152, l2mode: 0, name: "Layer 2 256x192"},
	{bit: 0x02, size: 6912, l2mode: -1, name: "ULA"},
	{bit: 0x04, size: 12288, l2mode: -2, name: "LoRes"},
	{bit: 0x08, size: 12288, l2mode: -3, name: "Timex HiRes"},
	{bit: 0x10, size: 12288, l2mode: -4, name: "Timex HiColour"},
	{bit: 0x40, flags2: 1, size: 81920, l2mode: 1, name: "Layer 2 320x256"},
	{bit: 0x40, flags2: 2, size: 81920, l2mode: 2, name: "Layer 2 640x256"},
	{bit: 0x40, flags2: 3, size: 0, l2mode: -1, name: "tilemap"},
}

// nexPreamble is what nexload.asm does for every file before the register
// reset (loadbig, lines 249-284; Set14mhz is NextReg $07 = 2).
func (m *Machine) nexPreamble() {
	for _, rv := range [][2]byte{
		{0x07, 2}, {0x42, 15}, {0x43, 0}, {0x43, 0}, {0x40, 0x18}, {0x41, 0xE3},
	} {
		m.SetNextReg(rv[0], rv[1])
	}
	m.out(0x123B, 0)
	m.SetNextReg(0x15, 1)
	for i, p := range []byte{10, 11, 4, 5, 0, 1} {
		m.SetNextReg(byte(0x52+i), p)
	}
}

// nexResetRegs is the register reset of nexload.asm (byte 134 = 0).
func (m *Machine) nexResetRegs() {
	m.SetNextReg(0x62, 0)
	m.SetNextReg(0x61, 0)
	m.SetNextReg(0x06, m.Regs[0x06]&^0x10|0x08) // lines 333-347: DivMMC automap off, Multiface on
	m.SetNextReg(0x08, m.Regs[0x08]&^0x21|0xCE) // lines 351-361
	for _, rv := range [][2]byte{
		{0x07, 3}, {0x12, 9}, {0x13, 12}, {0x14, 0xE3}, {0x15, 1},
		{0x16, 0}, {0x17, 0}, {0x1C, 0x0F},
		{0x18, 0}, {0x18, 255}, {0x18, 0}, {0x18, 191},
		{0x19, 0}, {0x19, 255}, {0x19, 0}, {0x19, 191},
		{0x1A, 0}, {0x1A, 255}, {0x1A, 0}, {0x1A, 191},
		{0x1B, 0}, {0x1B, 159}, {0x1B, 0}, {0x1B, 255},
		{0x2D, 0}, {0x32, 0}, {0x33, 0},
		{0x43, 0}, {0x42, 15}, {0x40, 0},
	} {
		m.SetNextReg(rv[0], rv[1])
	}
	for i := 0; i < 256; i++ {
		m.SetNextReg(0x41, nexLoaderULA[i&15])
	}
	for _, sel := range []byte{0x10, 0x20} { // Layer 2, sprites first palettes
		m.SetNextReg(0x43, sel)
		m.SetNextReg(0x40, 0)
		for i := 0; i < 256; i++ {
			m.SetNextReg(0x41, byte(i))
		}
	}
	m.SetNextReg(0x4A, 0)
	m.SetNextReg(0x4B, 0xE3)
	m.SetNextReg(0x50, ROMPage)
	m.SetNextReg(0x51, ROMPage)
}

// LoadNEX loads a NEX image and sets the CPU as NextZXOS's loader leaves it:
// MMU2-3 = bank 5, MMU4-5 = bank 2, MMU6-7 = the entry bank, SP, PC, DI.
func (m *Machine) LoadNEX(b []byte) error {
	if len(b) < 512 || string(b[0:4]) != "Next" {
		return errors.New("nex: no 'Next' header")
	}
	v13 := string(b[4:8]) >= "V1.3"
	off := 512
	flags := b[10]
	if flags&0x40 != 0 && !v13 {
		return errors.New("nex: loading-screen flag 64 needs a V1.3 header")
	}
	var screens []nexScreen
	for _, s := range nexScreens {
		if flags&s.bit == 0 || s.flags2 != 0 && s.flags2 != b[152] {
			continue
		}
		screens = append(screens, s)
	}
	if flags&0x40 != 0 && len(screens) == 0 || flags&0x20 != 0 {
		return fmt.Errorf("nex: unknown loading-screen flags %02X/%02X", flags, b[152])
	}
	m.nexPreamble()
	m.border = 0 // lines 319-320: border 0, attributes cleared
	clear(m.pages[10][0x1800:0x1B00])
	if b[134] == 0 {
		m.nexResetRegs()
	}
	if len(screens) > 0 && flags&0x80 == 0 && flags&0x1A == 0 {
		if off+512 > len(b) {
			return errors.New("nex: palette truncated")
		}
		sel := byte(0x10) // first Layer 2 palette
		switch {
		case flags&0x04 != 0:
			sel = 0x01 // line 430: first ULA palette, ULANext on
		case flags&0x40 != 0 && b[152] == 3:
			sel = 0x30 // first tilemap palette
		}
		m.SetNextReg(0x43, sel)
		m.SetNextReg(0x40, 0)
		for i := 0; i < 512; i++ {
			m.SetNextReg(0x44, b[off+i])
		}
		off += 512
	}
	for _, s := range screens {
		if off+s.size > len(b) {
			return fmt.Errorf("nex: %s screen truncated", s.name)
		}
		data := b[off : off+s.size]
		off += s.size
		switch {
		case s.flags2 == 3: // tilemap: registers from the header, map in bank 5
			for i, r := range []byte{0x6B, 0x6C, 0x6E, 0x6F} {
				m.SetNextReg(r, b[154+i])
			}
		case s.l2mode == -1: // ULA (lines 448-461)
			copy(m.pages[10][:], data)
			m.out(0x123B, 0)
			m.SetNextReg(0x15, 1)
			m.setPortFF(0)
		case s.l2mode == -2: // LoRes (lines 462-477): $4000 and $6000 of bank 5
			copy(m.pages[10][:], data[:6144])
			copy(m.pages[11][:], data[6144:])
			m.out(0x123B, 0)
			m.SetNextReg(0x15, 0x81)
			m.setPortFF(3)
		case s.l2mode == -3 || s.l2mode == -4: // HiRes (lines 479-494), HiColour (lines 496-510)
			copy(m.pages[10][:], data[:6144])
			copy(m.pages[11][:], data[6144:])
			m.out(0x123B, 0)
			m.SetNextReg(0x15, 1)
			if s.l2mode == -3 {
				m.setPortFF(b[138]&0x38 | 6)
			} else {
				m.setPortFF(2)
			}
		default: // Layer 2 (lines 440-447)
			m.SetNextReg(0x12, 9)
			m.LoadPages(18, data)
			l2 := m.Regs[0x70]&0xC0 | byte(s.l2mode)<<4
			if s.l2mode > 0 {
				l2 |= b[138] & 15 // palette offset
			}
			m.SetNextReg(0x70, l2)
			m.out(0x123B, 2)
			m.SetNextReg(0x15, 1)
			m.setPortFF(0)
		}
	}
	if len(screens) > 0 {
		m.border = b[11] & 7 // line 512: the header's border only with a loading screen
	}
	if v13 && b[153] == 1 { // copper block: loaded and started with mode 01
		if off+2048 > len(b) {
			return errors.New("nex: copper block truncated")
		}
		copy(m.cop.mem[:], b[off:off+2048])
		off += 2048
		m.SetNextReg(0x62, 0)
		m.SetNextReg(0x62, 0x40)
	}
	if v13 {
		if bo := int(binary.LittleEndian.Uint32(b[144:])); bo != 0 {
			off = bo
		}
	}
	order := []int{5, 2, 0, 1, 3, 4, 6, 7}
	for i := 8; i < 112; i++ {
		order = append(order, i)
	}
	for _, bank := range order {
		if b[18+bank] == 0 {
			continue
		}
		if off+0x4000 > len(b) {
			return fmt.Errorf("nex: bank %d truncated", bank)
		}
		if 2*bank+1 >= NumPages {
			return fmt.Errorf("nex: bank %d out of range", bank)
		}
		m.LoadPages(2*bank, b[off:off+0x4000])
		off += 0x4000
	}
	entry := b[139]
	for i, p := range []byte{ROMPage, ROMPage, 10, 11, 4, 5, 2 * entry, 2*entry + 1} {
		m.SetNextReg(byte(0x50+i), p)
	}
	m.CPU.SetSP(uint16(b[12]) | uint16(b[13])<<8)
	m.CPU.SetPC(uint16(b[14]) | uint16(b[15])<<8)
	m.CPU.IFF1, m.CPU.IFF2 = 0, 0
	m.frameT, m.frameSpd = m.FrameT(), m.Speed()
	if ho := binary.LittleEndian.Uint16(b[140:]); ho != 0 {
		h, ok := m.openMem(b, int64(off))
		if !ok {
			return errors.New("nex: no free file handle")
		}
		if ho < 0x4000 {
			m.CPU.SetBC(uint16(h))
		} else {
			m.write(ho, h)
		}
	}
	return nil
}
