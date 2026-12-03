package nextzx

import (
	"errors"
	"fmt"
)

// NEX file (wiki.specnext.dev/NEX_file_format): 512-byte header, optional
// loading screens, then the present 16 KB banks in the order 5,2,0,1,3,4,6,7,8..111.
// Header fields used: 4 version, 9 bank count, 10 screen flags (only "none"
// is supported here), 11 border, 12 SP, 14 PC, 18..129 bank-present flags,
// 139 entry bank (mapped at $C000).

// LoadNEX loads a NEX image and sets the CPU as NextZXOS's loader leaves it:
// MMU2-3 = bank 5, MMU4-5 = bank 2, MMU6-7 = the entry bank, SP, PC, DI.
func (m *Machine) LoadNEX(b []byte) error {
	if len(b) < 512 || string(b[0:4]) != "Next" {
		return errors.New("nex: no 'Next' header")
	}
	if b[10] != 0 {
		return fmt.Errorf("nex: loading screens (flags %02X) not supported", b[10])
	}
	order := []int{5, 2, 0, 1, 3, 4, 6, 7}
	for i := 8; i < 112; i++ {
		order = append(order, i)
	}
	off := 512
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
	return nil
}
