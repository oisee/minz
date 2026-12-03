package nextzx

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// NEX file: 512-byte header, optional palette and loading screens, then the
// present 16 KB banks in the order 5,2,0,1,3,4,6,7,8..111.
//
// Header fields used: 0 "Next", 4-7 version, 10 loading-screen flags,
// 11 border, 12 SP, 14 PC, 18..129 bank-present flags, 139 entry bank
// (mapped at $C000), 140-141 file handle option, 144-147 offset of the
// first bank (V1.2, when non-zero).
//
// Loading screens (byte 10): bit 7 no palette; bit 0 Layer 2 256x192
// (49152 bytes), bit 1 ULA (6912), bit 2 LoRes (12288), bit 3 Timex HiRes
// (12288), bit 4 Timex HiColour (12288), bit 5 Layer 2 320x256 (81920),
// bit 6 Layer 2 640x256 (81920), stored in that order after a 512-byte
// palette (9-bit pairs, as written through NextReg $44) that is present for
// Layer 2 and LoRes screens unless bit 7 is set. The Layer 2 screens are
// loaded into the Layer 2 bank ($12) with Layer 2 shown in that mode and the
// palette in the first Layer 2 palette; the ULA screen goes to bank 5. LoRes
// and Timex screens are refused (those modes are not modelled).
//
// File handle (140-141): 0 = no handle; 1-$3FFF = BC holds the handle of
// the .nex file, open for reading just after the last bank; $4000 and above
// = the handle is written to that address. The handle is served by the
// esxDOS traps (esxdos.go).
//
// Ignored: 8 RAM required, 16-17 extra files, 130-133 loading bar and
// delays (no loader time is modelled), 134 preserve registers (the machine
// starts from reset), 135-137 required core version, 138 Timex/palette
// offset byte, 142 expansion bus, 143 and 508-511 checksum, 148-151 command
// line buffer, any copper code block. PC = 0 is loaded as is.
//
// UNVERIFIED (no NEX documentation in this repository; written from
// memory of the NEX format description): the screen flag bits and sizes,
// the palette rule, the order of screen blocks, the file handle option
// values, the V1.2 bank offset field.

var nexScreens = []struct {
	bit     byte
	size    int
	l2mode  int // -1: not Layer 2
	palette bool
	name    string
}{
	{0x01, 49152, 0, true, "Layer 2 256x192"},
	{0x02, 6912, -1, false, "ULA"},
	{0x04, 12288, -1, true, "LoRes"},
	{0x08, 12288, -1, false, "Timex HiRes"},
	{0x10, 12288, -1, false, "Timex HiColour"},
	{0x20, 81920, 1, true, "Layer 2 320x256"},
	{0x40, 81920, 2, true, "Layer 2 640x256"},
}

// LoadNEX loads a NEX image and sets the CPU as NextZXOS's loader leaves it:
// MMU2-3 = bank 5, MMU4-5 = bank 2, MMU6-7 = the entry bank, SP, PC, DI.
func (m *Machine) LoadNEX(b []byte) error {
	if len(b) < 512 || string(b[0:4]) != "Next" {
		return errors.New("nex: no 'Next' header")
	}
	off := 512
	flags := b[10]
	needPal := false
	for _, s := range nexScreens {
		if flags&s.bit == 0 {
			continue
		}
		if s.l2mode < 0 && s.bit != 0x02 {
			return fmt.Errorf("nex: %s loading screen not supported", s.name)
		}
		needPal = needPal || s.palette
	}
	if needPal && flags&0x80 == 0 {
		if off+512 > len(b) {
			return errors.New("nex: palette truncated")
		}
		for i := 0; i < 256; i++ {
			m.palette[1][i] = uint16(b[off+2*i])<<1 | uint16(b[off+2*i+1]&1)
		}
		off += 512
	}
	for _, s := range nexScreens {
		if flags&s.bit == 0 {
			continue
		}
		if off+s.size > len(b) {
			return fmt.Errorf("nex: %s screen truncated", s.name)
		}
		data := b[off : off+s.size]
		off += s.size
		if s.l2mode < 0 { // ULA
			copy(m.pages[10][:], data)
			continue
		}
		p := 2 * int(m.Regs[0x12])
		if p+(s.size+PageSize-1)/PageSize > NumPages {
			return errors.New("nex: Layer 2 bank out of range")
		}
		m.LoadPages(p, data)
		m.SetNextReg(0x70, m.Regs[0x70]&0xCF|byte(s.l2mode)<<4)
		m.SetNextReg(0x69, 0x80)
	}
	if string(b[4:8]) >= "V1.2" {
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
	m.border = b[11] & 7
	m.CPU.SetSP(uint16(b[12]) | uint16(b[13])<<8)
	m.CPU.SetPC(uint16(b[14]) | uint16(b[15])<<8)
	m.CPU.IFF1, m.CPU.IFF2 = 0, 0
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
