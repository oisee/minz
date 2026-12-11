package nextzx

// NextZXOS dot commands and .snx snapshots (mzx --model next --dot, --snx),
// started the way the system starts them, so programs need no hand-made
// launch stub.
//
// Source: NextZXOS_and_esxDOS_APIs.pdf of the official distribution
// (gitlab.com/thesmog358/tbblue docs/nextzxos, commit 3a892b03), sections
// "Dot commands" (pages 31-33) and IDE_SNAPLOAD (page 15).
//
// Dot command (pages 31-33): the first 8 KB of the file run at $2000 in
// DivMMC RAM, entered at $2000 with HL = the address of the arguments after
// the command name, or 0 when there are none, and BC = the whole command
// line (name and arguments, no leading "."), terminated by $0D. The file is
// left open after its first 8 KB; M_GETHANDLE (RST $08 $8D) returns its
// handle. While the command runs, esxDOS calls take addresses in HL instead
// of IX. Returning (RET to the caller) ends the command: carry clear =
// success, carry set with A = an esxDOS error, or A = 0 and HL = a message
// whose last character has bit 7 set. RST $20 with HL = an address ends the
// command and continues at that address with the normal memory map. RST $10
// prints through the 48K BASIC ROM, RST $18 + DEFW calls a routine in it.
// While the DivMMC is mapped, writes to MMU0/1 have no effect (page 33).
//
// The model: while the command runs, $0000-$1FFF reads the ROM image (the
// stand-in for the DivMMC ROM: RST $08 is trapped as for other programs
// (esxdos.go), IM 1 interrupts run the image's $0038) and $2000-$3FFF is an
// 8 KB RAM outside the 224 pages. MMU0/1 writes are recorded (they read
// back) and take effect when the overlay goes. RST $10 and RST $18 unmap
// the overlay until the ROM routine returns to the caller (SP back above
// the return address). Without a ROM image (--rom) $0038 holds EI; RET and
// RST $10 / RST $18 return at once. The return from the command stops the
// CPU (it idles as halted, interrupts off) and DotExit reports the result.
//
// UNVERIFIED (the document does not give them; the values are assumptions):
// the stack (here SP = $FF54 with the return address on it, below the
// default RAMTOP), interrupts on in IM 1, IY = $5C3A (BASIC's system
// variables), the command line placed at $5CCB (where a BASIC line would
// be), MMU2-7 = banks 5, 2, 0 and the rest of the machine as New leaves it,
// the stack pointer after RST $20 (the RST's return address is dropped),
// and what the DivMMC ROM really does at $0038.
//
// .snx (page 15): loaded as a .sna, except that the machine stays in Next
// mode with every feature enabled, file handle 0 is left open to the file
// (F_SEEK / F_READ fetch data appended to it), and a file of 64 KB or more
// is always a 128K snapshot. The .sna layout: 27 header bytes (I, HL', DE',
// BC', AF', HL, DE, BC, IY, IX, interrupt byte with IFF2 in bit 2, R, AF,
// SP, IM, border), 48 KB of RAM from $4000; a 48K snapshot takes PC from
// the stack (as RETN), a 128K one has PC, port $7FFD and a TR-DOS byte next,
// then the banks 0, 1, 3, 4, 6, 7 except the one paged at $C000. UNVERIFIED:
// the position of handle 0 (here just after the snapshot data), the CPU
// speed and the Next registers (left as they are), the 48K snapshot's port
// $7FFD (0, bank 0 at $C000, unlocked).

import (
	"errors"
	"fmt"
	"strings"
)

const (
	dotRet     = 0x1FF0 // return address pushed for the command (in the overlay ROM)
	dotSP      = 0xFF54 // UNVERIFIED: entry SP (the return address is at SP)
	dotCmdLine = 0x5CCB // UNVERIFIED: where the command line is written
	divRAMPage = 0xFE   // slot 1 value while the DivMMC RAM is mapped
)

type dotState struct {
	ram    [PageSize]byte // the DivMMC RAM at $2000-$3FFF
	on     bool           // the DivMMC overlay is mapped over $0000-$3FFF
	handle byte           // esxDOS handle of the command's file
	inROM  bool           // an RST $10 / $18 call is running in the 48K ROM
	romRet uint16         // its return address and the SP after the return
	romSP  uint16
	exited bool
	status string
}

// LoadDot starts dot command file (named name, the command line's first
// word) with the argument string args, as NextZXOS does (see above).
func (m *Machine) LoadDot(name string, file []byte, args string) error {
	if len(file) == 0 {
		return errors.New("dot: empty file")
	}
	d := &dotState{}
	n := copy(d.ram[:], file)
	h, ok := m.openMem(file, int64(n))
	if !ok {
		return errors.New("dot: no free file handle")
	}
	d.handle = h
	m.dot = d
	for i, p := range []byte{ROMPage, ROMPage, 10, 11, 4, 5, 0, 1} {
		m.SetNextReg(byte(0x50+i), p)
	}
	line := name
	if args != "" {
		line += " " + args
	}
	for i := 0; i < len(line); i++ {
		m.write(dotCmdLine+uint16(i), line[i])
	}
	m.write(dotCmdLine+uint16(len(line)), 0x0D)
	c := m.CPU
	c.SetBC(dotCmdLine)
	c.SetHL(0)
	if args != "" {
		c.SetHL(dotCmdLine + uint16(len(name)) + 1)
	}
	c.SetIY(0x5C3A)
	c.SetSP(dotSP)
	m.write(dotSP, byte(dotRet&0xFF))
	m.write(dotSP+1, byte(dotRet>>8))
	c.SetPC(0x2000)
	c.IM, c.IFF1, c.IFF2 = 1, 1, 1
	if !m.romLoaded {
		for b := 0; b < 0x10000; b += 0x4000 {
			m.rom[b+0x38], m.rom[b+0x39] = 0xFB, 0xC9 // EI; RET
		}
	}
	m.dotOverlay(true)
	m.frameT, m.frameSpd = m.FrameT(), m.Speed()
	return nil
}

// DotExit reports whether the dot command has returned to its caller, and
// how ("ok", "esxDOS error N" or "error: MESSAGE").
func (m *Machine) DotExit() (bool, string) {
	if m.dot == nil || !m.dot.exited {
		return false, ""
	}
	return true, m.dot.status
}

// dotOverlay maps (on) or unmaps the DivMMC ROM and RAM over $0000-$3FFF.
func (m *Machine) dotOverlay(on bool) {
	m.dot.on = on
	if on {
		m.slot[0], m.slot[1] = ROMPage, divRAMPage
	} else {
		m.slot[0], m.slot[1] = m.Regs[0x50], m.Regs[0x51]
	}
}

// dotStep handles the dot command's entry points before the instruction at
// PC runs, and reports whether it took the instruction's place.
func (m *Machine) dotStep() bool {
	d, c := m.dot, m.CPU
	if d.exited { // stopped: 4 T per step, as a HALT would take
		c.Tstates += 4
		return true
	}
	pc := c.PC()
	if c.Halted {
		return false
	}
	if d.inROM {
		if pc == d.romRet && c.SP() == d.romSP {
			d.inROM = false
			m.dotOverlay(true)
		}
		return false
	}
	if !d.on {
		return false
	}
	sp := c.SP()
	ret := uint16(m.read(sp)) | uint16(m.read(sp+1))<<8
	switch pc {
	case dotRet:
		if sp != dotSP+2 {
			return false
		}
		d.exited = true
		switch {
		case c.F&1 == 0:
			d.status = "ok"
		case c.A != 0:
			d.status = fmt.Sprintf("esxDOS error %d", c.A)
		default:
			var b strings.Builder
			for a := c.HL(); b.Len() < 128; a++ {
				ch := m.read(a)
				b.WriteByte(ch & 0x7F)
				if ch&0x80 != 0 {
					break
				}
			}
			d.status = "error: " + b.String()
		}
		m.dotOverlay(false)
		c.IFF1, c.IFF2 = 0, 0
		c.Halted = true
		return true
	case 0x0020: // RST $20: end the command, continue at HL
		m.dotOverlay(false)
		c.SetSP(sp + 2)
		c.SetPC(c.HL())
		c.Tstates += 4
		return true
	case 0x0010, 0x0018:
		target, back := uint16(0x0010), ret
		if pc == 0x0018 {
			target = uint16(m.read(ret)) | uint16(m.read(ret+1))<<8
			back = ret + 2
		}
		if !m.romLoaded {
			c.SetSP(sp + 2)
			c.SetPC(back)
			c.Tstates += 10
			return true
		}
		m.write(sp, byte(back))
		m.write(sp+1, byte(back>>8))
		d.inROM, d.romRet, d.romSP = true, back, sp+2
		m.dotOverlay(false)
		c.SetPC(target)
		return false
	}
	return false
}

// LoadSNX loads a .snx snapshot (see above) and opens handle 0 on it.
func (m *Machine) LoadSNX(b []byte) error {
	const hdr, ram48 = 27, 3 * 0x4000
	if len(b) < hdr+ram48 {
		return fmt.Errorf("snx: %d bytes, a snapshot has at least %d", len(b), hdr+ram48)
	}
	w := func(o int) uint16 { return uint16(b[o]) | uint16(b[o+1])<<8 }
	big := len(b) >= 0x10000
	page := byte(0)
	off := hdr + ram48
	var extra []int
	if big {
		if len(b) < off+4 {
			return errors.New("snx: 128K header truncated")
		}
		page = b[off+2] & 7
		for _, bank := range []int{0, 1, 3, 4, 6, 7} {
			if bank != int(page) {
				extra = append(extra, bank)
			}
		}
		if len(b) < off+4+len(extra)*0x4000 {
			return fmt.Errorf("snx: 128K snapshot truncated (%d banks follow the header)", len(extra))
		}
	}
	for i, p := range []byte{ROMPage, ROMPage, 10, 11, 4, 5, 2 * page, 2*page + 1} {
		m.SetNextReg(byte(0x50+i), p)
	}
	m.LoadPages(10, b[hdr:hdr+0x4000])
	m.LoadPages(4, b[hdr+0x4000:hdr+0x8000])
	m.LoadPages(2*int(page), b[hdr+0x8000:hdr+ram48])
	c := m.CPU
	c.I = b[0]
	c.SetHL_(w(1))
	c.SetDE_(w(3))
	c.SetBC_(w(5))
	c.A_, c.F_ = b[8], b[7]
	c.SetHL(w(9))
	c.SetDE(w(11))
	c.SetBC(w(13))
	c.SetIY(w(15))
	c.SetIX(w(17))
	c.IFF2 = b[19] >> 2 & 1
	c.IFF1 = c.IFF2
	c.R7, c.R = b[20]&0x80, uint16(b[20]&0x7F)
	c.A, c.F = b[22], b[21]
	c.SetSP(w(23))
	c.IM = b[25] & 3
	m.border = b[26] & 7
	if big {
		c.SetPC(w(off))
		m.out7FFD(b[off+2] &^ 0x20) // not locked: the machine stays in Next mode
		off += 4
		for _, bank := range extra {
			m.LoadPages(2*bank, b[off:off+0x4000])
			off += 0x4000
		}
	} else {
		sp := c.SP()
		c.SetPC(uint16(m.read(sp)) | uint16(m.read(sp+1))<<8)
		c.SetSP(sp + 2)
	}
	m.files().h0 = &sdHandle{mem: b, pos: int64(off), read: true}
	m.frameT, m.frameSpd = m.FrameT(), m.Speed()
	return nil
}
