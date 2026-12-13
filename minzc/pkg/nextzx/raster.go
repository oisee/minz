package nextzx

// Raster: per-scanline rendering, the copper and the interrupts.
//
// RunFrame keeps a raster clock in 3.5 MHz T-states from the frame start
// (CPU T-states divided by the speed multiplier latched at the frame start).
// Before each instruction, every raster event up to the instruction's start
// is processed in time order: copper restarts and copper steps, the line
// interrupt, sprite line preparation, then window rows. A row is rendered at
// pixel 0 of its 256-pixel area (see VideoTiming), so a register, palette or
// memory write made before that moment shows on that row and one made after
// it shows from the next row. The sprite layer of a row is prepared one line
// earlier, as the hardware does (see sprites.go). Resolution is one
// instruction for the CPU and one row for rendering: a change in the middle
// of a row does not split the row.
//
// Copper (NextRegs $60-$64; nextreg.txt, COPPER-v0.1c.TXT and the official
// core's copper.vhd): 2 KB of program memory, 1024 big-endian 16-bit
// instructions.
//
//	WAIT %1hhhhhhv_vvvvvvvv  wait until copper line v, horizontal h*8 pixels
//	MOVE %0rrrrrrr_dddddddd  NextReg r = d; r = 0 writes nothing (NOOP)
//
// $60 writes a byte at the write index and advances it; $61 sets index bits
// 7-0; $62 bits 2-0 set index bits 10-8 and bits 7-6 the start mode; $63
// writes 16 bits (an even-index write is held and written together with the
// following odd-index write). Start modes: 00 stop (the program counter is
// kept), 01 reset the program counter to 0 and run, 10 run from the current
// program counter, 11 reset to 0, run, and reset to 0 again whenever the
// raster reaches copper position (0,0). Writing the mode the copper already
// has changes nothing. A WAIT holds until the raster is on line v exactly
// and at or past h; a line that has passed waits for the next frame; a
// position that never occurs (such as $FFFF) stops the copper until a mode
// change. The copper runs at 28 MHz (8 cycles per 3.5 MHz T-state): a MOVE
// that writes takes 2 cycles, a NOOP or a satisfied WAIT 1 (copper.vhd; the
// wiki "Copper" page: "MOVE ... 2 T in total", NOOP 1). MOVEs go through the
// same NextReg write path as the CPU, with the effect at the cycle's T-state.
// $64 offsets the copper's line count (timing.go).
//
// Interrupts: the frame (ULA) interrupt at frame time 0 unless NextReg $22
// bit 2 disables it, and the line interrupt ($22 bit 1, line $22 bit 0 :
// $23; timing.go lineIntT). Each is a pulse of the timing's IntT CPU cycles
// (32 or 36): the CPU takes it at the first instruction boundary inside the
// pulse with IFF1 set. Both go through intSource (im2.go), which records the
// interrupt status ($C8-$CA) and, in hardware IM2 mode ($C0 bit 0), raises
// a held, vectored request on the device daisy chain instead of the pulse.
// CTC events (ctc.go) are processed here too, at the T-state of their
// 28 MHz tick. Not modelled: UART interrupts.

type copperState struct {
	mem       [2048]byte
	wr        int  // write index 0-2047
	pc        int  // instruction 0-1023
	mode      byte // 0-3
	waiting   bool
	waitFrame uint64
	waitT     int // -1: never
	sub       int // copper cycles already used in the T-state being run (0-7)
	latch     byte
	busy      bool
	restarted bool // mode 11 restart done in this frame
}

// CopperMemory gives direct access to the 2 KB copper program memory.
func (m *Machine) CopperMemory() []byte { return m.cop.mem[:] }

// CopperPC returns the copper's instruction index.
func (m *Machine) CopperPC() int { return m.cop.pc }

func (m *Machine) copperWrite(r, v byte) {
	c := &m.cop
	switch r {
	case 0x60:
		c.mem[c.wr] = v
		c.wr = (c.wr + 1) & 2047
	case 0x61:
		c.wr = c.wr&0x700 | int(v)
	case 0x62:
		c.wr = int(v&7)<<8 | c.wr&0xFF
		mode := v >> 6
		if mode == c.mode {
			return
		}
		c.mode = mode
		c.waiting = false
		c.sub = 0
		if mode == 1 || mode == 3 {
			c.pc = 0
		}
		if mode != 0 {
			m.copperExec(m.rasterNow())
		}
	case 0x63:
		if c.wr&1 == 0 {
			c.latch = v
		} else {
			c.mem[c.wr-1] = c.latch
			c.mem[c.wr] = v
		}
		c.wr = (c.wr + 1) & 2047
	}
}

// rasterNow is the current raster time in 3.5 MHz T from the frame start.
func (m *Machine) rasterNow() int {
	t := m.CPU.Tstates / m.frameSpd
	return max(0, min(t, m.frameBaseT()-1))
}

// copperAt schedules the copper to continue at frame time t (wrapping into
// the next frame).
func (m *Machine) copperAt(t int) {
	c := &m.cop
	c.waiting, c.waitT, c.waitFrame = true, t, m.frames
	if t >= m.frameBaseT() {
		c.waitT, c.waitFrame = t-m.frameBaseT(), m.frames+1
	}
}

// copperExec runs the copper at raster time now for the cycles left in that
// T-state, then schedules itself.
func (m *Machine) copperExec(now int) {
	c := &m.cop
	if c.busy || c.mode == 0 {
		return
	}
	c.busy = true
	defer func() { c.busy = false }()
	c.waiting = false
	for {
		if c.sub >= 8 {
			c.sub -= 8
			m.copperAt(now + 1)
			return
		}
		ins := int(c.mem[2*c.pc])<<8 | int(c.mem[2*c.pc+1])
		if ins&0x8000 != 0 {
			v, h := ins&0x1FF, ins>>9&0x3F
			t := m.copperLineT(v, h)
			switch {
			case t >= 0 && t <= now && now < t-4*h+m.timing.LineT:
				c.pc = (c.pc + 1) & 1023
				c.sub++
				continue
			case t < 0:
				c.waiting, c.waitT = true, -1
			case t > now:
				c.waiting, c.waitT, c.waitFrame = true, t, m.frames
			default:
				c.waiting, c.waitT, c.waitFrame = true, t, m.frames+1
			}
			c.sub = 0
			return
		}
		at := c.pc
		c.pc = (c.pc + 1) & 1023
		if r := byte(ins >> 8); r != 0 {
			c.sub += 2
			m.nextRegFrom(nrSrcCopper, r, byte(ins), now, uint16(at))
			if c.mode == 0 { // the copper stopped itself
				return
			}
		} else {
			c.sub++
		}
	}
}

// lineIntRearm handles a write to $22 or $23: the core compares the line
// counter with the line value continuously (zxula_timing.vhd, hc_ula = 255
// and cvc = int_line_num), so a new value fires again in the same frame if
// its line is still ahead, and never for a line already passed.
func (m *Machine) lineIntRearm() {
	if now := m.CPU.Tstates / m.frameSpd; now > m.lineIntFrom {
		m.lineIntFrom = now
	}
}

// beginFrame resets the raster at the frame start and raises the frame
// interrupt.
func (m *Machine) beginFrame() {
	m.rowNext, m.sprNext = 0, 0
	m.cop.restarted = false
	m.lineIntDone = false
	m.lineIntFrom = 0
	if m.Regs[0x22]&4 == 0 {
		m.intSource(im2ULA, 0)
	}
}

// raiseInt starts an interrupt pulse at raster time t.
func (m *Machine) raiseInt(t int) {
	m.intPending = true
	m.intEnd = t*m.frameSpd + m.timing.IntT
}

// takeInterrupt lets the CPU accept a hardware IM2 request (im2.go) or a
// pending interrupt pulse, and reports whether it acknowledged one.
func (m *Machine) takeInterrupt() bool {
	if m.takeIM2() {
		return true
	}
	if !m.intPending {
		return false
	}
	c := m.CPU
	if c.Tstates >= m.intEnd {
		m.intPending = false
		return false
	}
	if m.dmaBusy() { // no interrupt while the DMA holds the bus
		return false
	}
	if c.IFF1 != 0 && !m.afterEI {
		m.intPending = false
		c.Interrupt()
		return true
	}
	return false
}

// sprPrepT is the frame time at which the sprite engine prepares window row
// y: when the previous row's 320-window line starts (16 T before its pixel 0).
func (m *Machine) sprPrepT(y int) int { return m.rowT(y-1) - 16 }

// catchUp processes raster events up to frame time now (3.5 MHz T).
func (m *Machine) catchUp(now int) {
	c := &m.cop
	for {
		const none = 1 << 62
		rowT, sprT, copT, rstT, intT, ctcT, uartT := none, none, none, none, none, none, none
		if m.rowNext < ScreenH {
			rowT = m.rowT(m.rowNext)
		}
		if m.sprNext < ScreenH {
			sprT = m.sprPrepT(m.sprNext)
		}
		if c.mode != 0 && c.waiting && c.waitT >= 0 && c.waitFrame == m.frames {
			copT = c.waitT
		}
		if c.mode == 3 && !c.restarted {
			if t := m.cuLineStartT(0) - 6; t >= 0 {
				rstT = t
			} else {
				rstT = t + m.frameBaseT()
			}
		}
		if m.Regs[0x22]&2 != 0 {
			if t := m.lineIntT(int(m.Regs[0x22]&1)<<8 | int(m.Regs[0x23])); t >= m.lineIntFrom {
				intT = t
			}
		}
		if m.ctc.next < ctcNone {
			ctcT = m.ctc.next >> 3
		}
		uartTick := m.uartNext()
		if uartTick < uartNever {
			uartT = int((uartTick - m.uart.base + 7) / 8)
		}
		first := min(rowT, sprT, copT, rstT, intT, ctcT, uartT)
		if first > now {
			return
		}
		switch first {
		case rstT:
			c.restarted = true
			c.pc, c.sub = 0, 0
			m.copperExec(rstT)
		case copT:
			m.copperExec(copT)
		case intT:
			m.lineIntDone = true
			m.lineIntFrom = intT + 1
			m.intSource(im2Line, intT)
		case ctcT:
			m.ctcRun(m.ctc.next)
		case uartT:
			m.uartAdvance(uartTick)
		case sprT:
			m.spriteRow(m.sprNext, m.sprBuf[m.sprNext&1][:])
			m.sprNext++
		default:
			m.renderRow(m.rowNext)
			m.rowNext++
		}
	}
}

// finishFrame processes the raster to the end of the frame.
func (m *Machine) finishFrame() {
	m.dma.reqT -= m.frameT // the frame loop rebases CPU time after this
	m.catchUp(m.frameBaseT() - 1)
	m.uartFrameEnd()
	m.ctcRebase(m.frameT / m.frameSpd * 8)
	for m.rowNext < ScreenH {
		if m.sprNext <= m.rowNext {
			m.spriteRow(m.rowNext, m.sprBuf[m.rowNext&1][:])
			m.sprNext = m.rowNext + 1
		}
		m.renderRow(m.rowNext)
		m.rowNext++
	}
}
