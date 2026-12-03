package trdos

// ROM routine contracts.
//
// Programs reach routines inside the DOS ROM through the #3D2F trampoline:
// they push the routine's address and jump to #3D2F, the interface pages its
// ROM in and control arrives at the pushed address.  Nothing here is ROM
// code.  Each routine is a contract - registers and ports in, registers,
// ports and elapsed time out - established from how callers use it, and it
// runs as a trap at the routine's address.
//
// The loops are resumable: one poll or one byte per trap, with the PC left
// on the routine's address in between.  Emulated time therefore passes at
// the rate of a real polling loop, and the frame interrupt can be accepted
// while the PC is "inside the ROM" - loaders that keep interrupts enabled
// during a transfer rely on that (their handler re-enters through #3D2F).

// in/out route a port access made by ROM code: WD1793 registers when the
// low byte is one of them, the machine's ports otherwise.
func (h *HLE) out(port uint16, v byte) {
	switch byte(port) {
	case 0x1F, 0x3F, 0x5F, 0x7F, 0xFF:
		h.WD.WriteReg(byte(port), v)
	default:
		h.M.PortOut(port, v)
	}
}

func (h *HLE) in(port uint16) byte {
	switch byte(port) {
	case 0x1F, 0x3F, 0x5F, 0x7F, 0xFF:
		return h.WD.ReadReg(byte(port))
	}
	return h.M.PortIn(port)
}

// flagsLogic returns F after AND n (S, Z, H set, parity, no carry).
func flagsLogic(v byte) byte {
	f := v&0xA8 | 0x10
	if v == 0 {
		f |= 0x40
	}
	p := v
	p ^= p >> 4
	p ^= p >> 2
	p ^= p >> 1
	if p&1 == 0 {
		f |= 0x04
	}
	return f
}

// T-state costs charged per step of the transfer loops (estimates for a
// tight port-polling loop; one byte must cost less than a byte time on the
// disk, 112 T-states, or data would be lost).
const (
	tPoll = 30 // nothing pending, poll again
	tByte = 58 // one byte moved
	tExit = 36 // INTRQ seen, return
)

// transferLoop is the shared body of the sector read (#3FE5) and write
// (#3FCA) loops.  Contract: watch the status port #FF; when the controller
// raises INTRQ return to the caller; whenever it raises DRQ move one byte
// between (HL) and the port in C, then HL+1 and B-1.  A and F come back as
// the last status tested.
func (h *HLE) transferLoop(write bool) {
	m := h.M
	st := h.in(0xFF) & 0xC0
	switch {
	case st&0x80 != 0:
		h.setA(st)
		h.setF(flagsLogic(st))
		m.AddT(tExit)
		h.ret()
	case st&0x40 != 0:
		bc, hl := m.BC(), m.HL()
		if write {
			h.out(bc, m.Peek(hl))
		} else {
			v := h.in(bc)
			if hl >= 0x4000 { // writes into ROM space are lost, as on the machine
				m.Poke(hl, v)
			}
		}
		m.SetHL(hl + 1)
		m.SetBC(bc - 0x100)
		h.setA(st)
		h.setF(flagsLogic(st))
		m.AddT(tByte)
	default:
		// idle polling: jump ahead to the controller's next event (or the
		// frame end, so the frame interrupt still arrives on time)
		n := int64(tPoll)
		if ev := h.WD.NextEvent(); ev >= 0 {
			if d := ev - m.Now(); d > n {
				n = d
			}
		} else {
			n = int64(m.FrameT() - m.T()) // nothing will ever happen: just burn time
		}
		if left := int64(m.FrameT() - m.T()); n > left && left > 0 {
			n = left
		}
		n = (n + tPoll - 1) / tPoll * tPoll
		m.AddT(int(n))
	}
}

func (h *HLE) installROMContracts() {
	// #2A53: write A to the port in BC.
	h.rom[0x2A53] = func() {
		h.out(h.M.BC(), h.a())
		h.M.AddT(22)
		h.ret()
	}
	// #1E3A: write A to the track register (#3F).
	// #1FF3: write A to the system latch (#FF); the copy kept at #5D16 is
	//        not updated.
	// #2FC3: write A to the command register (#1F).
	for addr, port := range map[uint16]uint16{0x1E3A: 0x3F, 0x1FF3: 0xFF, 0x2FC3: 0x1F} {
		port := port
		h.rom[addr] = func() {
			h.out(port, h.a())
			h.M.AddT(21)
			h.ret()
		}
	}
	// #2F57: issue the command in A, wait for INTRQ, then pause for about
	// 0.1 s; returns A = 0 with Z set.  (Callers use it for Restore.)  The
	// wait and the pause are served from a second trap address so that an
	// interrupt can come in between steps.
	h.rom[0x2F57] = func() {
		h.out(0x1F, h.a())
		h.pause = -1
		h.M.AddT(11)
		h.M.SetPC(0x2F59)
	}
	h.rom[0x2F59] = func() {
		m := h.M
		left := int64(m.FrameT() - m.T())
		if left < 4 {
			left = 4
		}
		if h.pause < 0 { // polling #FF for INTRQ
			if h.in(0xFF)&0x80 != 0 {
				h.pause = 330000 // the fixed pause, in T-states
				return
			}
			n := int64(tPoll)
			if ev := h.WD.NextEvent(); ev >= 0 && ev-m.Now() > n {
				n = ev - m.Now()
			}
			if n > left {
				n = left
			}
			m.AddT(int(n))
			return
		}
		n := h.pause
		if n > left {
			n = left
		}
		m.AddT(int(n))
		h.pause -= n
		if h.pause <= 0 {
			h.pause = 0
			h.setA(0)
			h.setF(0x42)
			m.AddT(30)
			h.ret()
		}
	}
	// #3F33: status check after a sector command.  B = controller status
	// (port #1F); with bits 0-6 all clear it returns A = 0, Z set.
	// Otherwise the command is stopped (force interrupt) and, unless the
	// track register reads 0 and the sector register 10, TR-DOS would open
	// its disc-error dialogue and wait for a key.  Programs set track 0 /
	// sector 10 beforehand to get the quiet return (A = 10, Z set) and test
	// B themselves; only that path is covered.
	h.rom[0x3F33] = func() {
		m := h.M
		st := h.in(0x1F)
		m.SetBC(m.BC()&0x00FF | uint16(st)<<8)
		m.AddT(34)
		if st&0x7F == 0 {
			h.setA(0)
			h.setF(0x44)
			h.ret()
			return
		}
		h.out(0x1F, 0xD0)
		if st&1 != 0 {
			h.stop("#3F33: controller still busy (no disk); the DOS error report is not covered")
			return
		}
		if h.in(0x3F) == 0 && h.in(0x5F) == 10 {
			h.setA(10)
			h.setF(0x44)
			m.AddT(60)
			h.ret()
			return
		}
		h.stop("#3F33: the disc-error dialogue is not covered, controller status %02x", st)
	}
	// #3FE5: sector read loop;  #3FCA: sector write loop
	h.rom[0x3FE5] = func() { h.transferLoop(false) }
	h.rom[0x3FCA] = func() { h.transferLoop(true) }

	// #2093: "issue a command, transfer, check the result, repeat over a
	// sector list".  Contract on entry: A = controller command, HL = buffer,
	// C = data port, B = tries; on the stack a pointer to a byte list, then
	// the return address.
	//   - The command is issued and the read loop above runs with BC kept.
	//   - The status is then checked (bits 0-6).  On an error the try count
	//     in B goes down and the sector is read again with interrupts
	//     disabled (command #80); when the tries run out the error counter at
	//     #5CD6 is incremented.
	//   - One byte is taken from the list.  #01 ends it: return with
	//     interrupts enabled.  Any other value: B = 3 tries, the next list
	//     byte goes to the sector register, and another sector is read with
	//     interrupts disabled.
	// So on return interrupts are ENABLED, A = 1 (Z set), HL = list pointer
	// + 1, and #5CD6 tells the caller whether a command failed.  The second
	// half is served from a trap at #2099, which is where the read loop
	// returns to.
	h.rom[0x2093] = func() {
		m := h.M
		h.out(0x1F, h.a())
		sp := m.SP() - 4
		h.setWord(sp+2, m.BC())
		h.setWord(sp, 0x2099)
		m.SetSP(sp)
		m.SetPC(0x3FE5)
		m.AddT(39)
	}
	h.rom[0x2099] = func() {
		m := h.M
		st := h.in(0x1F) & 0x7F
		sp := m.SP()
		bc := h.word(sp)
		sp += 2
		m.AddT(40)
		retry := func() {
			m.SetIFF(false)
			h.setA(0x80)
			m.SetPC(0x2093)
			m.AddT(11)
		}
		if st != 0 {
			bc -= 0x100
			if bc>>8 != 0 {
				m.SetBC(bc)
				m.SetSP(sp)
				retry()
				return
			}
			m.Poke(svBadCount, m.Peek(svBadCount)+1)
		}
		m.SetBC(bc)
		list := h.word(sp)
		sp += 2
		v := m.Peek(list)
		list++
		m.SetHL(list)
		if v != 1 {
			m.SetBC(0x0300 | bc&0xFF)
			h.out(0x5F, m.Peek(list))
			sp -= 2
			h.setWord(sp, list)
			m.SetSP(sp)
			retry()
			return
		}
		h.setA(1)
		h.setF(0x42) // Z and N set
		m.SetSP(sp)
		m.SetIFF(true)
		m.AddT(51)
		h.ret()
	}
}
