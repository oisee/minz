// Package nextzx is a headless, deterministic subset of the ZX Spectrum Next
// for automated checks.
//
// Modelled:
//   - the Z80N CPU (pkg/z80n), 1792 KB of RAM in 8 KB pages behind MMU0-7,
//     the CPU speed register (no CPU wait state at 28 MHz by default, as
//     measured; CPUReadWait28 restores one wait per read cycle);
//   - video timing selectable per mode (timing.go: vga50 default with the
//     128K geometry, vga50-48k, pentagon, vga60, vga60-48k, and the core 2.x
//     hdmi50), the frame interrupt and the line interrupt as 32/36-cycle
//     pulses or, in hardware IM2 mode ($C0 bit 0), as vectored requests on
//     the device daisy chain with RETI, the interrupt status registers
//     $C8-$CA and $20 (im2.go), the active line registers $1E/$1F;
//   - per-scanline rendering (raster.go): each 320x256 window row is drawn
//     when the raster reaches it, so CPU or copper changes of registers,
//     palettes and memory show from the next row on; resolution is one
//     instruction / one row; the sprite line is prepared a line earlier;
//   - the copper ($60-$64, four start modes, WAIT/MOVE at 28 MHz cycle
//     timing through the NextReg write path, the line offset $64);
//   - the ULA screen and border through the ULA palette, with its clip window
//     and hardware scroll ($26/$27), the ULANext attribute mode ($43
//     bit 0, format $42; video.go ulaNextIndex) and the Timex screen modes
//     (port $FF bits 2-0 or NextReg $69: second display file, hi-colour,
//     hi-res; video.go timexFetch);
//   - LoRes in place of the ULA screen ($15 bit 7; video.go loresIndex):
//     128x96 at 8 bits or Radastan 4 bits ($6A), palette offset, scroll
//     $32/$33, the ULA clip window and palette, the Radastan display file
//     from port $FF bit 0;
//   - Layer 2 (256x192 and 320x256 at 8 bpp, 640x256 at 4 bpp: the left
//     pixel of each pair in the 320x256 framebuffer, both in the optional
//     640x256 output of wide.go) with palette offset, scroll ($16/$17/$71),
//     clip window, the palette priority bit and the port $123B memory
//     mapping for reads and writes;
//   - sprites (sprites.go): 128 sprites, 8-bit and 4-bit patterns, ports
//     $303B/$57/$5B and the attribute mirror NextRegs, attributes 0-4,
//     mirror/rotate, scale x1-x8, anchor and relative (composite and
//     unified) sprites, over-border mode, clip window, priority order, the
//     per-line cycle budget, status bits;
//   - the tilemap (tilemap.go): 40x32 and 80x32, with or without attribute
//     bytes, 512-tile and text modes, offsets, clip window, transparency;
//   - layer order ($15: the six orders and the two blend modes with the $68
//     blend source), stencil mode, global transparency $14, fallback colour
//     $4A, all eight palettes ($40-$44);
//   - TurboSound Next (three AY chips through port $FFFD, enabled by
//     NextReg $08 bit 1; when disabled only the selected AY is heard) and the beeper
//     (port $FE bits 4 EAR and 3 MIC on write, mixed at the T-state of each
//     change; sound.go);
//   - the Spectrum key matrix on port $FE reads (SetKey; bits 5-7 read 1)
//     and the Next's extra keys in $B0/$B1 and the matrix (extkeys.go);
//   - esxDOS file calls through RST $08 against a host directory
//     (esxdos.go), with a modelled transfer rate;
//   - .nex loading as the official loader does it, with Layer 2 / ULA /
//     tilemap loading screens, V1.3 screens and copper block, and the file
//     handle option, the registers and palette state the loader leaves (nex.go);
//   - NextZXOS dot commands (DivMMC overlay at $0000-$3FFF, entry registers,
//     RST $10/$18/$20, the return) and .snx snapshots (dotsnx.go);
//   - the zxnDMA (dma.go): ports $6B and $0B, memory and I/O transfers,
//     continuous and burst modes with the prescaler, bus hold timing, the
//     28 MHz read wait by region, interrupts breaking in ($CC-$CE);
//   - the CTC (ctc.go): the core's four channels on ports $183B-$1B3B,
//     timer and counter modes on the 28 MHz clock, chaining, ZC/TO
//     interrupts (devices 3-6) with the $C5 enables;
//   - the machine ID and core version registers (version.go);
//   - the Kempston mouse on ports $FADF/$FBDF/$FFDF with the $0A DPI and
//     button swap (mouse.go; MouseMove, MouseButtons, MouseWheel);
//   - a log of NextReg writes with their source, time and PC (nrlog.go);
//   - booting the real system from an SD card image (boot.go): ROM banking
//     with ports $7FFD/$1FFD/$DFFD and NextRegs $8C/$8E (paging.go), the
//     DivMMC with port $E3 and automap (divmmc.go), the SPI port and an SDHC
//     card in SPI mode backed by a card image (sdcard.go), NextReg $02
//     resets, the I2C lines of an empty bus;
//   - the two UARTs (uart.go): FIFOs, status, prescaler and frame
//     registers, bytes moving at the programmed baud rate, their interrupts,
//     and a far-end SerialDevice per UART (AttachUART).
//
// Not modelled: the EAR input (port $FE bit 6 on read), ULA contention,
// the NMI and stackless NMI, the Multiface,
// ULA+, the Pentagon and Profi paging
// modes ($8F, port $EFF7), the ULA half-pixel scroll ($68 bit 2), flash
// attributes, raster effects inside a row, reading sprite attributes or
// patterns back, the FPGA boot ROM and firmware (config mode, NextReg $04).
// Without a card boot, NextZXOS exists only as the esxDOS file traps and
// the dot command and .snx start.
//
// Sources (checked 2026-12-03; copies of the pages with their URLs are kept
// outside the repository): the FPGA core repository's nextreg.txt and
// ports.txt and its VHDL (gitlab.com/SpectrumNext/ZX_Spectrum_Next_FPGA,
// commit b047011d, GPL-3.0; read, nothing copied), the distribution's
// COPPER-v0.1c.TXT, NextZXOS_and_esxDOS_APIs.pdf and nexload.asm
// (gitlab.com/thesmog358/tbblue), and wiki.specnext.dev (Copper, Sprites,
// Tilemap, Layer 2, Palettes, NEX file format, Alternative NEX file
// formats, Refresh Rates). Where they disagree the core wins (noted at the
// place). Nothing here was run against real hardware or a reference
// emulator. What the sources leave open is marked "UNVERIFIED:" with the
// assumption made.
package nextzx

import (
	"github.com/minz/minzc/pkg/spectrum"
	"github.com/minz/minzc/pkg/z80n"
	"github.com/remogatto/z80"
)

const (
	PageSize    = 0x2000
	NumPages    = 224 // 1792 KB of RAM (a 2 MB Next minus the 256 KB the firmware keeps)
	ScreenW     = 320
	ScreenH     = 256
	SampleRate  = 44100
	AYClock     = 1750000
	ROMPage     = 0xFF
	transparent = 0xE3
)

// Machine is a Next subset.
type Machine struct {
	CPU    *z80.Z80
	pages  [NumPages][PageSize]byte
	rom    [0x10000]byte   // ROM 0-3, 16 KB each (paging.go)
	altROM [2][0x4000]byte // alternate ROMs: 128K role, 48K role (NextReg $8C)
	slot   [8]byte

	Regs    [256]byte // last value written to each Next register
	sel     byte      // port $243B
	l2Port  byte      // port $123B
	border  byte
	palette [8][256]uint16 // 9-bit colours (bit 15: Layer 2 priority): ULA, L2, sprites, tilemap x first/second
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
	frameL    []float64 // the last frame's mixed audio (FrameAudio)
	frameR    []float64
	chipL     []float64 // one chip's samples while mixing
	chipR     []float64
	keys      *spectrum.Keyboard // port $FE key matrix (SetKey)
	Trace     func(pc uint16)    // optional per-instruction hook
	NextReg   func(reg, v byte, frame uint64, t int)
	// PortOut is an optional hook on every I/O write, by the CPU or the
	// DMA, with the port, the value, the frame and the T-state (for a DMA
	// write the clock of its read cycle). Observation only: the write is
	// decoded as without it. It sees the writes to ports the model does not
	// decode too, such as the DAC ports.
	PortOut func(a uint16, v byte, frame uint64, t int)

	timing   VideoTiming
	frameSpd int // speed multiplier latched at the frame start
	rowNext  int // next window row to render in this frame
	cop      copperState
	spr      spriteState
	clip     [4][4]byte // x1, x2, y1, y2 of Layer 2, sprites, ULA, tilemap
	clipIdx  [4]int
	fs       *fileSys
	prof     *Profiler

	sprNext     int             // next window row whose sprite line is prepared
	sprBuf      [2][ScreenW]pix // prepared sprite lines (row y in sprBuf[y&1])
	rowL2       [ScreenW]pix
	rowTile     [ScreenW]pix
	rowULA      [ScreenW]ulaPix
	wide        *wideState // the 640x256 output (wide.go), nil while off
	lineIntDone bool       // the line interrupt fired in this frame
	lineIntFrom int        // frame time from which the line interrupt may fire (again)
	intPending  bool       // an interrupt pulse is active
	afterEI     bool       // the previous instruction was EI: no interrupt before the next one
	intEnd      int        // CPU T-state at which the pulse ends
	l2Off       byte       // port $123B bank offset (written with bit 4 set)
	p7ffd       byte       // port $7FFD latch (bit 3 is also NextReg $69 bit 6)
	portFF      byte       // Timex port $FF latch (bits 5-0 also NextReg $69 bits 5-0): screen mode (bits 2-0), hi-res colour (5-3)

	dma     dmaState    // zxnDMA (dma.go)
	beep    beeperState // port $FE EAR/MIC (sound.go)
	im2     im2State    // hardware IM2 devices and interrupt status (im2.go)
	ctc     ctcState    // CTC channels (ctc.go)
	mouse   mouseState  // Kempston mouse (mouse.go)
	extKeys uint16      // pressed extra keys, $B1:$B0 (extkeys.go)
	extRows [8]byte     // their matrix entries per row (1 = pressed)

	dot       *dotState // a running dot command (dotsnx.go), nil otherwise
	romLoaded bool      // LoadROM was called
	nrl       *nrLog    // NextReg write log, nil when off (nrlog.go)
	insPC     uint16    // PC of the instruction being run, kept while nrl is set
	dmaIO     bool      // the DMA is writing to a port (for the log's source)

	coreVer [2]byte     // NextRegs $01 and $0E (version.go)
	unm     *unmodelled // counts of ignored accesses, nil when off (unmodelled.go)

	machType byte     // NextReg $03 machine type (paging.go); 0: the legacy model
	p1ffd    byte     // port $1FFD bits 2-0
	pdffd    byte     // port $DFFD bits 4-0
	div      divState // DivMMC (divmmc.go)
	card     *sdCard  // SD card 0 on the SPI port, nil when none (sdcard.go)
	spi      spiState
	i2c      [2]byte   // I2C SCL, SDA output latches (ports $103B, $113B)
	sys      *sysBoot  // the ROMs of a system boot (boot.go), nil otherwise
	uart     uartState // the two UARTs (uart.go)

	// CPUReadWait28 charges one wait state on every CPU memory read cycle
	// (opcode fetch, operand and data read) at 28 MHz, the behaviour of
	// earlier versions of this model. Off by default: zxnext.vhd raises a
	// one-clock wait pulse (sram_wait_n) on such reads, but on a real
	// machine (issue 3 board, core 3.3.3) a 35 T busy loop runs 16196
	// passes per 567264 T frame at 28 MHz, 2.001 times the 14 MHz count
	// and within 0.1 % of 35 T per pass, so T80 does not stretch these
	// cycles measurably; with the wait the model ran 13181 passes (43 T
	// per pass). The zxnDMA read wait (dma.go) is a different consumer of
	// the same pulse, sampled only in its READ_4 state, and is unchanged.
	CPUReadWait28 bool
}

// New returns a Next after reset: MMU 255,255,10,11,4,5,0,1, 3.5 MHz, Layer 2
// off, default palettes.
func New() *Machine {
	m := &Machine{fb: make([]byte, ScreenW*ScreenH*4), timing: Timings[DefaultTiming]}
	for i := range m.rom {
		m.rom[i] = 0xFF
	}
	for b := range m.altROM {
		for i := range m.altROM[b] {
			m.altROM[b][i] = 0xFF
		}
	}
	for i := range m.div.rom {
		m.div.rom[i] = 0xFF
	}
	m.resetRegs()
	// TurboSound enable: the core's hard reset value is 0 (nextreg.txt $08
	// bit 1), but the firmware sets it from config.ini "turbosound" (default
	// 1, boot.go fwDefaults) before any program runs. Programs started here
	// without a card boot (--run, --nex, --dot, --snx) see it as the
	// firmware's default leaves it; BootFromCard applies the card's setting.
	m.Regs[0x08] |= 0x02
	m.clip = [4][4]byte{{0, 255, 0, 191}, {0, 255, 0, 191}, {0, 255, 0, 191}, {0, 159, 0, 255}}
	for p := 0; p < 8; p++ {
		for i := 0; i < 256; i++ {
			m.palette[p][i] = defaultColour(byte(i))
		}
	}
	for _, p := range []int{0, 4} {
		for i := 0; i < 32; i++ {
			m.palette[p][i] = defaultULA[i&15]
		}
	}
	for i := range m.AY {
		m.AY[i] = spectrum.NewAYChip(false, AYClock, SampleRate)
	}
	m.keys = spectrum.NewKeyboard()
	m.CPU = z80.NewZ80(&mem{m}, &ports{m})
	m.CPU.Reset()
	m.frameT, m.frameSpd = m.FrameT(), m.Speed()
	m.im2.lastAck = -1
	m.ctc.reset()
	m.uart.powerOn()
	m.coreVer = [2]byte{CoreVersion, CoreSubVersion}
	return m
}

// resetRegs sets the NextRegs and MMU to their reset values.
func (m *Machine) resetRegs() {
	m.Regs = [256]byte{}
	m.slot = [8]byte{ROMPage, ROMPage, 10, 11, 4, 5, 0, 1}
	for i, p := range m.slot {
		m.Regs[0x50+i] = p
	}
	m.Regs[0x12] = 8
	m.Regs[0x13] = 11
	m.Regs[0x14] = transparent
	m.Regs[0x42] = 0x07        // ULANext format (nextreg.txt $42: soft reset 0x07)
	m.Regs[0x4A] = transparent // fallback colour (nextreg.txt: soft reset 0xe3)
	m.Regs[0x4B] = transparent
	m.Regs[0x4C] = 0x0F
	m.Regs[0xC4] = 0x81 // INT EN 0 soft reset: ULA interrupt enabled
	// Port decoding enables $82-$89: all 1 after reset (zxnext.vhd
	// nr_82..nr_89 initial values; $85/$89 bit 7 is the reset type, 1).
	// The model decodes every port regardless; this is the read-back.
	for r := 0x82; r <= 0x89; r++ {
		m.Regs[r] = 0xFF
	}
	m.Regs[0x85], m.Regs[0x89] = 0x8F, 0x8F
	m.Regs[0x0A] = 0x01 // mouse DPI 01 (nr_0a_mouse_dpi initial value)
	m.Regs[0x7F] = 0xFF // user register (nextreg.txt $7F: soft reset 0xff)
	m.Regs[0x6E] = 0x6C
	m.Regs[0x6F] = 0x0C
	// DivMMC entry points (nextreg.txt $B8-$BB soft reset values)
	m.Regs[0xB8], m.Regs[0xB9], m.Regs[0xBA], m.Regs[0xBB] = 0x83, 0x01, 0x00, 0xCD
}

// defaultColour is the reset palette: index RRRGGGBB, blue LSB = B1|B0.
func defaultColour(i byte) uint16 {
	b0 := uint16(0)
	if i&3 != 0 {
		b0 = 1
	}
	return uint16(i)<<1 | b0
}

// SetKey presses (down) or releases key bit (0-4) of half-row row (0-7) of
// the Spectrum key matrix read through port $FE; row 0 is selected by
// address bit 8 (CAPS SHIFT, Z, X, C, V), row 7 by bit 15 (SPACE, SYMBOL
// SHIFT, M, N, B).
func (m *Machine) SetKey(row, bit int, down bool) {
	if down {
		m.keys.KeyPress(row, bit)
	} else {
		m.keys.KeyRelease(row, bit)
	}
}

// ReleaseKeys releases every key.
func (m *Machine) ReleaseKeys() { m.keys.Reset() }

// LoadROM installs the ROM for slots 0-1 (when they hold page 255): a
// 16 KB image (or less) goes into all four ROM banks, so the ROM selection
// does not matter; a larger image fills ROM 0, 1, ... in turn (64 KB: the
// four ROMs of a +3 or Next).
func (m *Machine) LoadROM(data []byte) {
	if len(data) <= 0x4000 {
		for b := 0; b < 4; b++ {
			copy(m.rom[b*0x4000:(b+1)*0x4000], data)
		}
	} else {
		copy(m.rom[:], data)
	}
	m.romLoaded = true
}

// Speed returns the CPU speed multiplier (1, 2, 4, 8 for 3.5/7/14/28 MHz).
func (m *Machine) Speed() int { return 1 << (m.Regs[0x07] & 3) }

// FrameT is the frame length in CPU T-states at the current speed and timing.
func (m *Machine) FrameT() int { return m.frameBaseT() * m.Speed() }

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

// l2Map returns the 8 KB page and offset that the port $123B Layer 2
// mapping puts at address a for a read (wr false) or a write, or ok false.
// ports.txt $123B: bit 0 maps for writes, bit 2 for reads, bit 3 selects the
// shadow bank ($13) instead of the active one ($12), bits 7-6 pick the 16 KB
// third shown at $0000-$3FFF (11: all 48 KB at $0000-$BFFF), and a write with
// bit 4 set stores a 16 KB bank offset (bits 2-0). Out-of-range banks: writes
// are dropped, reads give $FF.
func (m *Machine) l2Map(a uint16, wr bool) (page int, ok bool) {
	p := m.l2Port
	if wr && p&1 == 0 || !wr && p&4 == 0 {
		return 0, false
	}
	seg := int(p >> 6)
	if seg == 3 {
		if a >= 0xC000 {
			return 0, false
		}
		seg = int(a >> 14)
	} else if a >= 0x4000 {
		return 0, false
	}
	bank := int(m.Regs[0x12] & 0x7F)
	if p&8 != 0 {
		bank = int(m.Regs[0x13] & 0x7F)
	}
	bank += int(m.l2Off) + seg
	return 2*bank + int(a>>13&1), true
}

func (m *Machine) read(a uint16) byte {
	if a < 0x4000 && m.divOn(a) {
		return m.divRead(a)
	}
	if m.l2Port&4 != 0 {
		if p, ok := m.l2Map(a, false); ok {
			if p >= NumPages {
				return 0xFF
			}
			return m.pages[p][a&(PageSize-1)]
		}
	}
	s := a >> 13
	p := m.slot[s]
	if p == ROMPage {
		if s < 2 {
			return m.romRead(a)
		}
		return 0xFF
	}
	if int(p) >= NumPages {
		if p == divRAMPage && s == 1 && m.dot != nil && m.dot.on {
			return m.dot.ram[a&(PageSize-1)]
		}
		return 0xFF
	}
	return m.pages[p][a&(PageSize-1)]
}

func (m *Machine) write(a uint16, v byte) {
	if a < 0x4000 && m.divOn(a) {
		m.divWrite(a, v)
		return
	}
	if m.l2Port&1 != 0 {
		if p, ok := m.l2Map(a, true); ok {
			if p < NumPages {
				m.pages[p][a&(PageSize-1)] = v
			}
			return
		}
	}
	s := a >> 13
	p := m.slot[s]
	if p == ROMPage && s < 2 {
		m.romWrite(a, v)
		return
	}
	if p == ROMPage || int(p) >= NumPages {
		if p == divRAMPage && s == 1 && m.dot != nil && m.dot.on {
			m.dot.ram[a&(PageSize-1)] = v
		}
		return
	}
	m.pages[p][a&(PageSize-1)] = v
}

// SetNextReg performs a Next register write (NEXTREG or port $253B).
func (m *Machine) SetNextReg(r, v byte) {
	if m.NextReg != nil {
		m.NextReg(r, v, m.frames, m.CPU.Tstates)
	}
	if m.unm != nil {
		m.unm.nextRegWrite(m, r, v)
	}
	switch {
	case r >= 0x50 && r <= 0x57:
		if r <= 0x51 && m.dot != nil && m.dot.on {
			break // hidden by the DivMMC overlay of a dot command (dotsnx.go)
		}
		m.slot[r-0x50] = v
	case r == 0x40:
		m.palIdx = v
		m.pal44 = false
	case r == 0x43:
		m.pal44 = false // nextreg.txt $44: writes to $40, $41, $43 reset to the 1st write
	case r == 0x41:
		m.pal44 = false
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
		c := uint16(m.pal44v)<<1 | uint16(v&1)
		if sel := m.palSel(); v&0x80 != 0 && sel&3 == 1 { // nextreg.txt $44: bit 7 of the 2nd byte, L2 palettes only
			c |= prioBit
		}
		m.palette[m.palSel()][m.palIdx] = c
		m.pal44 = false
		m.palInc()
	case r >= 0x18 && r <= 0x1B: // clip windows: x1, x2, y1, y2 in turn
		w := int(r - 0x18)
		m.clip[w][m.clipIdx[w]] = v
		m.clipIdx[w] = (m.clipIdx[w] + 1) & 3
	case r == 0x1C: // bits 0-3 reset the Layer 2 / sprite / ULA / tilemap clip index
		for w := 0; w < 4; w++ {
			if v>>w&1 != 0 {
				m.clipIdx[w] = 0
			}
		}
	case r >= 0x60 && r <= 0x63:
		m.copperWrite(r, v)
	case r == 0x34, r >= 0x35 && r <= 0x39, r >= 0x75 && r <= 0x79:
		m.spriteMirrorWrite(r, v)
	case r == 0xC4: // INT EN 0: bit 1 line, bit 0 ULA (aliases of $22 bits 1 and 2)
		m.Regs[0x22] = m.Regs[0x22]&^6 | v&2 | (^v&1)<<2
	case r == 0x22:
		m.Regs[0xC4] = m.Regs[0xC4]&^3 | v&2 | (^v>>2)&1
		m.lineIntRearm()
	case r == 0x23:
		m.lineIntRearm()
	case r == 0xC0:
		m.im2Mode(v)
	case r == 0x20:
		m.im2Unq(v)
	case r == 0xC5:
		m.ctcIntEn(v)
	case r >= 0xC8 && r <= 0xCA:
		m.im2ClearStatus(r, v)
	case r == 0x07:
		v &= 3
	case r == 0x02:
		if m.sys != nil && v&3 != 0 {
			m.Regs[r] = v & 0x80
			m.resetFromReg(v)
			return
		}
		v &= 0x80
	case r == 0x03:
		v = m.write03(v)
	case r == 0x09:
		if v&8 != 0 {
			m.div.e3 &^= 0x40 // nextreg.txt $09 bit 3: reset DivMMC mapram
		}
	case r == 0x8E:
		m.write8E(v)
		return
	case r == 0x8F:
		v &= 3
	case r == 0x08:
		m.beep.spkOff = v&0x10 == 0 // internal speaker enable (beeper exclusive mode, sound.go)
		if v&0x80 != 0 {
			m.p7ffd &^= 0x20 // nextreg.txt $08 bit 7: unlock port $7FFD
		}
	case r == 0x69:
		if v&0x80 != 0 {
			m.l2Port |= 2
		} else {
			m.l2Port &^= 2
		}
		m.p7ffd = m.p7ffd&^8 | v>>3&8        // zxnext.vhd: nr_69_we sets port_7ffd_reg(3)
		m.setPortFF(m.portFF&^0x3F | v&0x3F) // and port_ff_reg(5 downto 0)
	}
	m.Regs[r] = v
}

// out7FFD is a write to the 128K paging port. zxnext.vhd decodes it as A15 = 0,
// A1-0 = 01 (port_7ffd; on the +3 machine type A14 must be 1 as well, applied
// after a card boot, isPort7FFD), minus $1FFD and minus the low bytes $F1/$F9
// that the Specdrum/Covox DAC ports claim (port_fd_conflict_wr). Unless bit 5
// has locked the port, the write latches the value and remaps memory (the
// process under "MMUs are set by nextreg and spectrum ports", paging.go):
// MMU0/1 go back to ROM, MMU6/7 to the two pages of the bank (bits 2-0, with
// port $DFFD above them), MMU2-5 stay. Bit 3 selects the shadow screen and
// reads back as $69 bit 6. Bit 4 is the low bit of the ROM selection.
func (m *Machine) out7FFD(v byte) {
	if m.pagingLocked() {
		return
	}
	m.p7ffd = v
	m.Regs[0x69] = m.Regs[0x69]&^0x40 | v<<3&0x40
	m.pagingChanged(false, true)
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

// RunFrame runs one frame: the interrupt, then instructions to the frame
// end with the video rendered row by row as the raster reaches each row and
// the copper running alongside (raster.go), then the frame's sound.
func (m *Machine) RunFrame() {
	if m.prof != nil {
		m.runFrameProfiled()
		return
	}
	c := m.CPU
	m.beginFrame()
	for c.Tstates < m.frameT {
		m.catchUp(c.Tstates / m.frameSpd)
		m.takeInterrupt()
		if m.Trace != nil {
			m.Trace(c.PC())
		}
		m.step()
	}
	m.finishFrame()
	ft := m.frameT
	c.Tstates -= ft
	m.intEnd -= ft
	// a speed or timing change takes effect at the next frame
	m.frameT, m.frameSpd = m.FrameT(), m.Speed()
	m.sound(ft)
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
	if m.nrl != nil {
		m.insPC = m.CPU.PC()
	}
	if m.dmaStep() { // the DMA holds the bus (dma.go)
		return
	}
	c := m.CPU
	if m.dot != nil && m.dotStep() { // dot command entry points (dotsnx.go)
		return
	}
	if !c.Halted {
		m.divFetch(c.PC()) // DivMMC automap at this fetch (divmmc.go)
	}
	m.stepCPU()
	m.div.inFetch = false
}

func (m *Machine) stepCPU() {
	c := m.CPU
	// EI enables interrupts only after the instruction that follows it
	// (Zilog UM0080 "EI"), so EI : RET returns before a pending interrupt.
	m.afterEI = !c.Halted && m.read(c.PC()) == 0xFB
	if !c.Halted && m.fs != nil && m.slot[0] == ROMPage && m.read(c.PC()) == 0xCF {
		m.esxCall() // RST $08 with a file system attached
		return
	}
	if m.hwIM2() && !c.Halted && m.read(c.PC()) == 0xED && m.read(c.PC()+1) == 0x4D {
		m.im2RETI() // RETI: the daisy chain sees reti_seen (im2.go)
	}
	if !c.Halted {
		var size int
		if m.read(c.PC()) == 0xED {
			if in := z80n.Lookup(m.read(c.PC() + 1)); in != nil {
				size = in.Size()
			}
		}
		op := m.read(c.PC() + 1)
		if size == 0 && m.read(c.PC()) == 0xED && op&0xC7 == 0x45 && op != 0x4D {
			defer m.divRetn() // RETN (any ED x5 but RETI): divmmc_retn_seen
		}
		if t, ok := z80n.Exec(c, busAdapter{m}); ok {
			// CPUReadWait28 at 28 MHz: one wait state on every memory read
			// cycle (the opcode and operand fetches and the data read of the
			// copy/OUTINB group).
			if m.cpuReadWait() == 1 {
				t += size + z80nDataReads(op)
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

// z80nDataReads is the number of memory data reads (beyond the instruction
// bytes) one execution of Z80N instruction ED op makes.
func z80nDataReads(op byte) int {
	switch op {
	case 0x90, 0xA4, 0xA5, 0xAC, 0xB4, 0xB7, 0xBC: // OUTINB, LDIX, LDWS, LDDX, LDIRX, LDPIRX, LDDRX
		return 1
	}
	return 0
}

// busAdapter gives z80n.Exec untimed access.
type busAdapter struct{ m *Machine }

func (b busAdapter) Read(a uint16) byte     { return b.m.read(a) }
func (b busAdapter) Write(a uint16, v byte) { b.m.write(a, v) }
func (b busAdapter) In(p uint16) byte       { return b.m.in(p) }
func (b busAdapter) Out(p uint16, v byte)   { b.m.out(p, v) }
func (b busAdapter) NextReg(r, v byte)      { b.m.nextRegFrom(nrSrcInstr, r, v, -1, b.m.insPC) }

// ---- memory with remogatto's timing callbacks ----

type mem struct{ m *Machine }

func (x *mem) wait() int { return x.m.cpuReadWait() }

// cpuReadWait is the wait state charged on a CPU memory read cycle: 1 at
// 28 MHz with CPUReadWait28 set, else 0 (see CPUReadWait28).
func (m *Machine) cpuReadWait() int {
	if m.CPUReadWait28 && m.Regs[0x07]&3 == 3 {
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
		if m.unm != nil && !modelledNextReg[m.sel] {
			if m.unm.nrW[m.sel]+m.unm.nrR[m.sel] == 0 {
				m.unm.firstNR[m.sel] = m.frames
			}
			m.unm.nrR[m.sel]++
		}
		switch m.sel {
		case 0x1E, 0x1F: // active video line (copper line count)
			l := m.cuLine(m.rasterNow())
			if m.sel == 0x1E {
				return byte(l >> 8)
			}
			return byte(l)
		case 0xB0, 0xB1: // extended keys (extkeys.go)
			return byte(m.extKeys >> (8 * (m.sel & 1)))
		case 0x07: // bits 5-4: current speed, 1-0: programmed speed
			return m.Regs[0x07]&3<<4 | m.Regs[0x07]&3
		case 0x08: // bit 7 reads as "port $7FFD is not locked"
			return m.Regs[0x08]&0x7F | (^m.p7ffd<<2)&0x80
		case 0x8E: // paging ports as one register (paging.go)
			return m.read8E()
		case 0x18, 0x19, 0x1A, 0x1B: // zxnext.vhd: the coordinate at the clip index (reads do not advance it)
			w := int(m.sel - 0x18)
			return m.clip[w][m.clipIdx[w]]
		case 0x1C: // the four clip indexes
			return byte(m.clipIdx[3]<<6 | m.clipIdx[2]<<4 | m.clipIdx[1]<<2 | m.clipIdx[0])
		case 0x69: // Layer 2 enable (port $123B bit 1), shadow screen, port $FF bits 5-0
			return (m.l2Port&2)<<6 | (m.p7ffd&8)<<3 | m.portFF&0x3F
		case 0x40: // the palette index, auto-incremented by the writes
			return m.palIdx
		case 0xA0: // zxnext.vhd: bits 5-3 and 0 read back
			return m.Regs[0xA0] & 0x39
		case 0x41: // nextreg.txt $41: reads the 8-bit colour at the index
			return byte(m.palette[m.palSel()][m.palIdx] >> 1)
		case 0x44: // $44 reads the second byte: bit 0 blue LSB, bit 7 L2 priority
			c := m.palette[m.palSel()][m.palIdx]
			v := byte(c & 1)
			if c&prioBit != 0 {
				v |= 0x80
			}
			return v
		}
		if v, ok := m.versionRead(m.sel); ok { // machine ID and core version (version.go)
			return v
		}
		if m.sel == 0xC5 { // CTC interrupt enables (ctc.go)
			return m.ctcIntEnRead()
		}
		if v, ok := m.im2Read(m.sel); ok { // interrupt control and status (im2.go)
			return v
		}
		return m.Regs[m.sel]
	case a == 0x123B:
		return m.l2Port
	case a&0xFF == 0xE3 && m.divPortEn(): // DivMMC control (divmmc.go)
		return m.inE3()
	case a&0xFF == 0xEB: // SPI data (sdcard.go)
		return m.inEB()
	case a == 0x103B, a == 0x113B:
		// I2C: no device is attached, so each line reads what the Next
		// drives (a released line floats high); the RTC driver sees no
		// acknowledge. UNVERIFIED: the core's pull-ups on an empty bus.
		return 0xFE | m.i2c[a>>12&1]
	case isUARTPort(a): // UART ports $133B-$163B (uart.go)
		return m.uartIn(a)
	case a == 0x303B:
		return m.spriteStatus()
	case isDMAPort(a):
		return m.dmaRead(a)
	case a&0xF8FF == 0x183B: // CTC (ctc.go)
		return m.ctcRead(ctcChannel(a))
	case isMousePort(a): // Kempston mouse (mouse.go)
		return m.mouseRead(byte(a >> 8 & 0xF))
	case a&0x00FF == 0xFE:
		// The key matrix: address bits 8-15 select half-rows (active low),
		// bits 0-4 are the keys (0 = pressed). Bits 5-7 read as 1: EAR input
		// is not modelled (UNVERIFIED: the level an unconnected EAR reads on
		// a Next), so with no key down the port reads $FF as before the
		// matrix existed. Only the low byte $FE is decoded, as for writes.
		return m.keyRead(byte(a>>8)) | 0xE0
	case a&0xC002 == 0xC000: // $FFFD: register of the selected AY
		return m.AY[m.ayCur].ReadRegister(m.ayRegs[m.ayCur])
	}
	if m.unm != nil {
		m.unm.port(m, a, false)
	}
	return 0xFF
}

func (m *Machine) out(a uint16, v byte) {
	if m.PortOut != nil {
		m.PortOut(a, v, m.frames, m.CPU.Tstates)
	}
	if m.prof != nil && m.prof.tagMatch(a) {
		m.prof.setTag(v) // the port is not decoded otherwise
	}
	switch {
	case a == 0x243B:
		m.sel = v
	case a == 0x253B:
		src := nrSrcPort
		if m.dmaIO {
			src = nrSrcDMA
		}
		m.nextRegFrom(src, m.sel, v, -1, m.insPC)
	case a == 0x123B:
		if v&0x10 == 0 {
			m.l2Port = v
		} else {
			m.l2Off = v & 7
		}
	case a == 0x303B:
		m.spriteSelect(v)
	case a&0xFF == 0xE3:
		m.outE3(v)
	case a&0xFF == 0xE7:
		m.outE7(v)
	case a&0xFF == 0xEB:
		m.spiExchange(v)
	case a == 0x103B, a == 0x113B:
		m.i2c[a>>12&1] = v & 1
	case isUARTPort(a): // UART ports $133B-$163B (uart.go)
		m.uartOut(a, v)
	case a&0xFF == 0x57:
		m.spriteAttrWrite(v)
	case a&0xFF == 0x5B:
		m.spritePatWrite(v)
	case isDMAPort(a):
		m.dmaWrite(a, v)
	case a&0xF8FF == 0x183B: // CTC (ctc.go)
		m.ctcWrite(ctcChannel(a), v)
	case a&0x00FF == 0xFE:
		m.border = v & 7
		m.beeperWrite(v) // bits 4 (EAR) and 3 (MIC): sound.go
	case a&0x00FF == 0xFF: // Timex port $FF (zxnext.vhd port_ff_lsb: low byte $FF)
		m.setPortFF(v)
	case m.isPort7FFD(a):
		m.out7FFD(v)
	case a&0xF003 == 0x1001 && a&0xF7 != 0xF1:
		m.out1FFD(v)
	case a&0xF003 == 0xD001 && a&0xF7 != 0xF1:
		m.outDFFD(v)
	case a&0xC002 == 0xC000: // $FFFD (ports.txt; AY clock 1.75 MHz per zxnext_top_issue5.vhd)
		// Not modelled: the L/R enable bits.
		if v&0x9C == 0x9C {
			// TurboSound Next: %1LR111cc selects AY (cc: 11 = AY1, 10 = AY2,
			// 01 = AY3), only while NextReg $08 bit 1 enables TurboSound
			// (turbosound.vhd: the select needs turbosound_en_i = 1). When it
			// is clear the write changes nothing, the selected AY stays as
			// it is ("frozen", nextreg.txt $08) and it is the only one heard
			// (sound.go). A select byte is never a register number (the core
			// latches one only with bits 7-5 = 000).
			if m.Regs[0x08]&0x02 == 0 {
				return
			}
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
	default:
		if m.unm != nil {
			m.unm.port(m, a, true)
		}
	}
}
