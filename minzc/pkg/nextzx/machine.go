// Package nextzx is a headless subset of the ZX Spectrum Next for automated
// checks: the Z80N CPU (pkg/z80n), 2 MB of RAM in 8 KB pages behind the
// MMU0-7 slots, the CPU speed register with the 28 MHz wait state, Layer 2
// (256x192 and 320x256 at 8 bpp, 640x256 at 4 bpp) with its palettes and
// double buffering, the ULA screen underneath, and TurboSound Next (three AY
// chips through port $FFFD). Frames are 50 Hz with one maskable interrupt at
// the start of each frame.
//
// Not modelled (yet): sprites, tilemap, copper, zxnDMA, ULA contention,
// NextZXOS/esxDOS, the 128K/+3 paging ports, line interrupts, Layer 2 clip
// windows and scrolling, per-scanline timing (a frame is rendered at its end).
// The frame length is the 128K one (70908 T at 3.5 MHz) times the speed
// multiplier; the real Next video timing differs by mode (HDMI/VGA, 50/60 Hz).
package nextzx

import (
	"github.com/minz/minzc/pkg/spectrum"
	"github.com/minz/minzc/pkg/z80n"
	"github.com/remogatto/z80"
)

const (
	PageSize    = 0x2000
	NumPages    = 224 // 1792 KB of RAM (a 2 MB Next minus the 256 KB the firmware keeps)
	FrameT35    = 70908
	ScreenW     = 320
	ScreenH     = 256
	SampleRate  = 44100
	AYClock     = 1750000
	ROMPage     = 0xFF
	transparent = 0xE3
)

// Machine is a Next subset.
type Machine struct {
	CPU   *z80.Z80
	pages [NumPages][PageSize]byte
	rom   [0x4000]byte
	slot  [8]byte

	Regs    [256]byte // last value written to each Next register
	sel     byte      // port $243B
	l2Port  byte      // port $123B
	border  byte
	palette [8][256]uint16 // 9-bit colours: ULA, L2, sprites, tilemap x first/second
	palIdx  byte
	pal44   bool // first byte of a $44 pair written
	pal44v  byte

	AY        [3]*spectrum.AYChip
	ayCur     int
	ayRegs    [3]byte
	frameT    int
	frames    uint64
	fb        []byte // RGBA ScreenW x ScreenH
	audioL    []float64
	audioR    []float64
	keepAudio bool
	Trace     func(pc uint16) // optional per-instruction hook
	NextReg   func(reg, v byte, frame uint64, t int)
}

// New returns a Next after reset: MMU 255,255,10,11,4,5,0,1, 3.5 MHz, Layer 2
// off, default palettes.
func New() *Machine {
	m := &Machine{fb: make([]byte, ScreenW*ScreenH*4)}
	for i := range m.rom {
		m.rom[i] = 0xFF
	}
	m.slot = [8]byte{ROMPage, ROMPage, 10, 11, 4, 5, 0, 1}
	for i, p := range m.slot {
		m.Regs[0x50+i] = p
	}
	m.Regs[0x12] = 8
	m.Regs[0x13] = 11
	m.Regs[0x14] = transparent
	for p := 0; p < 8; p++ {
		for i := 0; i < 256; i++ {
			m.palette[p][i] = defaultColour(byte(i))
		}
	}
	for i := range m.AY {
		m.AY[i] = spectrum.NewAYChip(false, AYClock, SampleRate)
	}
	m.CPU = z80.NewZ80(&mem{m}, &ports{m})
	m.CPU.Reset()
	m.frameT = m.FrameT()
	return m
}

// defaultColour is the reset palette: index RRRGGGBB, blue LSB = B1|B0.
func defaultColour(i byte) uint16 {
	b0 := uint16(0)
	if i&3 != 0 {
		b0 = 1
	}
	return uint16(i)<<1 | b0
}

// LoadROM installs a 16 KB ROM image for slots 0-1 when they hold page 255.
func (m *Machine) LoadROM(data []byte) { copy(m.rom[:], data) }

// Speed returns the CPU speed multiplier (1, 2, 4, 8 for 3.5/7/14/28 MHz).
func (m *Machine) Speed() int { return 1 << (m.Regs[0x07] & 3) }

// FrameT is the frame length in CPU T-states at the current speed.
func (m *Machine) FrameT() int { return FrameT35 * m.Speed() }

// Frames returns the number of frames run.
func (m *Machine) Frames() uint64 { return m.frames }

// Slot returns the 8 KB page mapped in slot s (0-7).
func (m *Machine) Slot(s int) byte { return m.slot[s] }

// Page returns 8 KB page p for direct access (loading, inspection).
func (m *Machine) Page(p int) []byte { return m.pages[p][:] }

// LoadPages copies data into consecutive 8 KB pages starting at page p.
func (m *Machine) LoadPages(p int, data []byte) {
	for len(data) > 0 {
		n := copy(m.pages[p][:], data)
		data = data[n:]
		p++
	}
}

// Poke writes through the current MMU mapping (ROM slots ignore writes).
func (m *Machine) Poke(addr uint16, v byte) { m.write(addr, v) }

// Peek reads through the current MMU mapping.
func (m *Machine) Peek(addr uint16) byte { return m.read(addr) }

// Load copies data to addr through the current mapping.
func (m *Machine) Load(addr uint16, data []byte) {
	for i, b := range data {
		m.write(addr+uint16(i), b)
	}
}

func (m *Machine) read(a uint16) byte {
	s := a >> 13
	p := m.slot[s]
	if p == ROMPage {
		if s < 2 {
			return m.rom[a]
		}
		return 0xFF
	}
	if int(p) >= NumPages {
		return 0xFF
	}
	return m.pages[p][a&(PageSize-1)]
}

func (m *Machine) write(a uint16, v byte) {
	s := a >> 13
	p := m.slot[s]
	if p == ROMPage || int(p) >= NumPages {
		return
	}
	m.pages[p][a&(PageSize-1)] = v
}

// SetNextReg performs a Next register write (NEXTREG or port $253B).
func (m *Machine) SetNextReg(r, v byte) {
	if m.NextReg != nil {
		m.NextReg(r, v, m.frames, m.CPU.Tstates)
	}
	switch {
	case r >= 0x50 && r <= 0x57:
		m.slot[r-0x50] = v
	case r == 0x40:
		m.palIdx = v
		m.pal44 = false
	case r == 0x41:
		b0 := byte(0)
		if v&3 != 0 {
			b0 = 1
		}
		m.palette[m.palSel()][m.palIdx] = uint16(v)<<1 | uint16(b0)
		m.palInc()
	case r == 0x44:
		if !m.pal44 {
			m.pal44, m.pal44v = true, v
			break
		}
		m.palette[m.palSel()][m.palIdx] = uint16(m.pal44v)<<1 | uint16(v&1)
		m.pal44 = false
		m.palInc()
	case r == 0x69:
		if v&0x80 != 0 {
			m.l2Port |= 2
		} else {
			m.l2Port &^= 2
		}
	}
	m.Regs[r] = v
}

// palSel maps NextReg $43 bits 6-4 to a palette: 0 ULA, 1 Layer 2, 2 sprites,
// 3 tilemap; +4 for the second palette of each.
func (m *Machine) palSel() int {
	sel := (m.Regs[0x43] >> 4) & 7
	return int(sel&3) + int(sel>>2)*4
}

func (m *Machine) palInc() {
	if m.Regs[0x43]&0x80 == 0 {
		m.palIdx++
	}
}

// Palette returns the 9-bit colour of entry i of palette p (see palSel).
func (m *Machine) Palette(p int, i byte) uint16 { return m.palette[p][i] }

// RunFrame runs one 50 Hz frame: interrupt, instructions to the frame end,
// then video and sound for the frame.
func (m *Machine) RunFrame() {
	c := m.CPU
	c.Interrupt()
	for c.Tstates < m.frameT {
		if m.Trace != nil {
			m.Trace(c.PC())
		}
		m.step()
	}
	c.Tstates -= m.frameT
	m.frameT = m.FrameT() // a speed change takes effect at the next frame
	m.render()
	m.sound()
	m.frames++
}

// RunUntilHalt runs without interrupts until HALT with IFF1 = 0 (or the
// frame budget is used) and returns the T-states spent; the speed must not
// change on the way (the count is in CPU T-states at that speed).
func (m *Machine) RunUntilHalt(maxFrames int) (int, bool) {
	c := m.CPU
	start := c.Tstates
	limit := maxFrames * m.FrameT()
	for c.Tstates-start < limit {
		if c.Halted && c.IFF1 == 0 {
			return c.Tstates - start - 4, true // the HALT itself
		}
		m.step()
	}
	return c.Tstates - start, false
}

func (m *Machine) step() {
	c := m.CPU
	if !c.Halted {
		var size int
		if m.read(c.PC()) == 0xED {
			if in := z80n.Lookup(m.read(c.PC() + 1)); in != nil {
				size = in.Size()
			}
		}
		if t, ok := z80n.Exec(c, busAdapter{m}); ok {
			// 28 MHz: the wait state on both M1 fetches and on each operand read
			// (data reads inside LDIX/LDWS/... are not charged).
			if m.Regs[0x07]&3 == 3 {
				t += size
			}
			c.Tstates += t
			return
		}
	}
	func() {
		defer func() {
			if r := recover(); r != nil { // undefined ED xx: an 8 T no-op
				c.Tstates += 8
			}
		}()
		c.DoOpcode()
	}()
}

// busAdapter gives z80n.Exec untimed access.
type busAdapter struct{ m *Machine }

func (b busAdapter) Read(a uint16) byte     { return b.m.read(a) }
func (b busAdapter) Write(a uint16, v byte) { b.m.write(a, v) }
func (b busAdapter) In(p uint16) byte       { return b.m.in(p) }
func (b busAdapter) Out(p uint16, v byte)   { b.m.out(p, v) }
func (b busAdapter) NextReg(r, v byte)      { b.m.SetNextReg(r, v) }

// ---- memory with remogatto's timing callbacks ----

type mem struct{ m *Machine }

func (x *mem) wait() int {
	if x.m.Regs[0x07]&3 == 3 {
		return 1
	}
	return 0
}
func (x *mem) ReadByte(a uint16) byte {
	x.m.CPU.Tstates += 3 + x.wait()
	return x.m.read(a)
}
func (x *mem) ReadByteInternal(a uint16) byte { return x.m.read(a) }
func (x *mem) WriteByte(a uint16, v byte) {
	x.m.CPU.Tstates += 3
	x.m.write(a, v)
}
func (x *mem) WriteByteInternal(a uint16, v byte) { x.m.write(a, v) }
func (x *mem) ContendRead(a uint16, t int) {
	if t == 4 { // opcode fetch (M1)
		t += x.wait()
	}
	x.m.CPU.Tstates += t
}
func (x *mem) ContendReadNoMreq(a uint16, t int) { x.m.CPU.Tstates += t }
func (x *mem) ContendReadNoMreq_loop(a uint16, t int, n uint) {
	x.m.CPU.Tstates += t * int(n)
}
func (x *mem) ContendWriteNoMreq(a uint16, t int) { x.m.CPU.Tstates += t }
func (x *mem) ContendWriteNoMreq_loop(a uint16, t int, n uint) {
	x.m.CPU.Tstates += t * int(n)
}
func (x *mem) Read(a uint16) byte               { return x.m.read(a) }
func (x *mem) Write(a uint16, v byte, rom bool) { x.m.write(a, v) }
func (x *mem) Data() []byte                     { return nil }

// ---- ports ----

type ports struct{ m *Machine }

func (p *ports) ReadPort(a uint16) byte {
	p.m.CPU.Tstates += 4
	return p.m.in(a)
}
func (p *ports) WritePort(a uint16, v byte) {
	p.m.CPU.Tstates += 4
	p.m.out(a, v)
}
func (p *ports) ReadPortInternal(a uint16, c bool) byte     { return p.m.in(a) }
func (p *ports) WritePortInternal(a uint16, v byte, c bool) { p.m.out(a, v) }
func (p *ports) ContendPortPreio(a uint16)                  {}
func (p *ports) ContendPortPostio(a uint16)                 {}

func (m *Machine) in(a uint16) byte {
	switch {
	case a == 0x243B:
		return m.sel
	case a == 0x253B:
		return m.Regs[m.sel]
	case a == 0x123B:
		return m.l2Port
	case a&0xC002 == 0xC000: // $FFFD: register of the selected AY
		return m.AY[m.ayCur].ReadRegister(m.ayRegs[m.ayCur])
	}
	return 0xFF
}

func (m *Machine) out(a uint16, v byte) {
	switch {
	case a == 0x243B:
		m.sel = v
	case a == 0x253B:
		m.SetNextReg(m.sel, v)
	case a == 0x123B:
		if v&0x10 == 0 { // bit 4 set = bank offset write, not modelled
			m.l2Port = v
		}
	case a&0x00FF == 0xFE:
		m.border = v & 7
	case a&0xC002 == 0xC000: // $FFFD
		if v&0x9C == 0x9C {
			// TurboSound Next: %1LR111cc selects AY (cc: 11 = AY1, 10 = AY2, 01 = AY3)
			switch v & 3 {
			case 3:
				m.ayCur = 0
			case 2:
				m.ayCur = 1
			case 1:
				m.ayCur = 2
			}
			return
		}
		m.ayRegs[m.ayCur] = v & 0x0F
	case a&0xC002 == 0x8000: // $BFFD
		m.AY[m.ayCur].WriteRegister(m.ayRegs[m.ayCur], v)
	}
}
