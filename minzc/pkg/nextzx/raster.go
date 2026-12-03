package nextzx

// Raster: per-scanline rendering and the copper.
//
// RunFrame keeps a raster clock in 3.5 MHz T-states from the frame start
// (CPU T-states divided by the speed multiplier latched at the frame start).
// Before each instruction, every raster event up to the instruction's start
// is processed in time order: copper steps first, then window rows. A row is
// rendered at pixel 0 of its 256-pixel area (see VideoTiming), so a register,
// palette or memory write made before that moment shows on that row and one
// made after it shows from the next row. Resolution is one instruction for
// the CPU and one row for rendering: a change in the middle of a row does not
// split the row.
//
// Copper (NextRegs $60-$64): 2 KB of program memory, 1024 big-endian 16-bit
// instructions.
//
//	WAIT %1hhhhhhv_vvvvvvvv  wait until copper line v, horizontal h*8 pixels
//	MOVE %0rrrrrrr_dddddddd  NextReg r = d (MOVE 0,0 is a no-op)
//
// $60 writes a byte at the write index and advances it; $61 sets index bits
// 7-0; $62 bits 2-0 set index bits 10-8 and bits 7-6 the start mode; $63
// writes 16 bits (an even-index write is held and written together with the
// following odd-index write); $64 (the copper's vertical line offset) is
// stored but not applied. Start modes: 00 stop (the program counter is kept),
// 01 run from instruction 0 and wrap at the end of memory, 10 run from 0 and
// restart at 0 when the raster reaches copper line 0 (display row 0), 11 run
// from 0 and restart at 0 at every frame start (the interrupt). Writing the
// mode the copper already has does not restart it. A WAIT is satisfied when
// the raster is on line v at or after h; if line v has already passed in this
// frame it waits for the next frame; a line or position that never occurs
// stops the copper until a restart. MOVEs take no time: everything between
// two WAITs runs at the WAIT's position, through the same NextReg write path
// as the CPU. A program without a WAIT in 1024 instructions pauses until the
// next line.
//
// UNVERIFIED (no Next documentation in this repository): the instruction
// encoding; the meaning of start modes 10 and 11 (here: restart at copper
// line 0 vs. restart at the frame start); not restarting on an unchanged
// mode; the $63 latch rule; MOVE 0,0 as a no-op; zero MOVE time (the real
// copper takes a few 28 MHz cycles per instruction, so long MOVE runs spread
// across a line); the copper line origin and the horizontal unit (see
// copperLineT); $64 not applied.

type copperState struct {
	mem       [2048]byte
	wr        int  // write index 0-2047
	pc        int  // instruction 0-1023
	mode      byte // 0-3
	waiting   bool
	waitFrame uint64
	waitT     int // -1: never
	latch     byte
	busy      bool
	restarted bool // mode 10 restart done in this frame
	paused    bool // waiting after a pass without WAIT (pc is already past it)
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
		if mode != 0 {
			c.pc = 0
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

// copperExec runs the copper from raster time now until it waits.
func (m *Machine) copperExec(now int) {
	c := &m.cop
	if c.busy || c.mode == 0 {
		return
	}
	c.busy = true
	defer func() { c.busy = false }()
	c.waiting, c.paused = false, false
	for n := 0; n < 1024; n++ {
		ins := int(c.mem[2*c.pc])<<8 | int(c.mem[2*c.pc+1])
		if ins&0x8000 != 0 {
			v, h := ins&0x1FF, ins>>9&0x3F
			t := m.copperLineT(v, h)
			switch {
			case t >= 0 && t <= now && now < t-4*h+m.timing.LineT:
				// on line v at or after h: satisfied
			case t < 0:
				c.waiting, c.waitT = true, -1
				return
			case t > now:
				c.waiting, c.waitT, c.waitFrame = true, t, m.frames
				return
			default:
				c.waiting, c.waitT, c.waitFrame = true, t, m.frames+1
				return
			}
		} else if r, d := byte(ins>>8), byte(ins); r != 0 || d != 0 {
			m.SetNextReg(r, d)
			if c.mode == 0 { // the copper stopped itself
				return
			}
		}
		c.pc = (c.pc + 1) & 1023
	}
	// no WAIT in a whole pass: resume at the next line
	next := now - now%m.timing.LineT + m.timing.LineT
	c.waiting, c.paused, c.waitT, c.waitFrame = true, true, next, m.frames
	if next >= m.frameBaseT() {
		c.waitT, c.waitFrame = 0, m.frames+1
	}
}

// beginFrame resets the raster at the frame start.
func (m *Machine) beginFrame() {
	m.rowNext = 0
	m.cop.restarted = false
	if m.cop.mode == 3 {
		m.cop.pc = 0
		m.copperExec(0)
	}
}

// catchUp processes raster events up to frame time now (3.5 MHz T).
func (m *Machine) catchUp(now int) {
	c := &m.cop
	for {
		const none = 1 << 62
		rowT, copT, rstT := none, none, none
		if m.rowNext < ScreenH {
			rowT = m.rowT(m.rowNext)
		}
		if c.mode != 0 && c.waiting && c.waitT >= 0 && c.waitFrame == m.frames {
			copT = c.waitT
		}
		if c.mode == 2 && !c.restarted {
			rstT = m.copperLineT(0, 0)
		}
		switch {
		case rstT <= now && rstT <= copT && rstT <= rowT:
			c.restarted = true
			c.pc = 0
			m.copperExec(rstT)
		case copT <= now && copT <= rowT:
			c.waiting = false
			if !c.paused {
				c.pc = (c.pc + 1) & 1023 // past the WAIT that was satisfied
			}
			m.copperExec(copT)
		case rowT <= now:
			m.renderRow(m.rowNext)
			m.rowNext++
		default:
			return
		}
	}
}

// finishFrame processes the raster to the end of the frame.
func (m *Machine) finishFrame() {
	m.catchUp(m.frameBaseT() - 1)
	for m.rowNext < ScreenH {
		m.renderRow(m.rowNext)
		m.rowNext++
	}
}
