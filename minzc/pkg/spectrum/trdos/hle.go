package trdos

import "fmt"

// Host is what the emulation needs from the host emulator.
type Host interface {
	PC() uint16
	SetPC(uint16)
	SP() uint16
	SetSP(uint16)
	AF() uint16
	SetAF(uint16)
	BC() uint16
	SetBC(uint16)
	DE() uint16
	SetDE(uint16)
	HL() uint16
	SetHL(uint16)
	SetIY(uint16)
	IFF1() bool
	SetIFF(bool)
	Peek(addr uint16) byte
	Poke(addr uint16, v byte)
	// T is the T-state within the current frame, FrameT the frame length.
	T() int
	FrameT() int
	AddT(n int)
	// Now is the absolute T-state clock.
	Now() int64
	// PortOut/PortIn reach the machine's other ports (non-WD).
	PortOut(addr uint16, v byte)
	PortIn(addr uint16) byte
	// BasicROM reports whether the 48K BASIC ROM is mapped at 0 (the Beta
	// Disk only pages in on #3Dxx when it is).
	BasicROM() bool
}

// TR-DOS system variables used here.
const (
	svRetOpcode = 0x5CC2 // holds #C9
	svDriveMode = 0x5CC8 // 4 bytes, drives A..D
	svRWFlag    = 0x5CCE
	svBadCount  = 0x5CD6
	svName      = 0x5CDD // 8 name + type + start + length + sectors + sector + track
	svCurSector = 0x5CF4
	svCurTrack  = 0x5CF5
	svTmpDrive  = 0x5CF6
	svVerify    = 0x5CF9
	svStepRate  = 0x5CFA
	svLastCmd   = 0x5CFE
	svRWSector  = 0x5CFF
	svBuffer    = 0x5D00
	svCmpLen    = 0x5D06
	svBufFlag   = 0x5D0C
	svCmdMode   = 0x5D0E
	svError     = 0x5D0F
	svLatch     = 0x5D16
	svDrive     = 0x5D19
	svFoundNo   = 0x5D1E

	sysVarsLo = 0x5CB6
	sysVarsN  = 0x70 // TR-DOS inserts 112 bytes; PROG becomes #5D3B
)

// BASIC system variables.
const (
	bERR_NR = 0x5C3A
	bFLAGS  = 0x5C3B
	bERR_SP = 0x5C3D
	bNEWPPC = 0x5C42
	bNSPPC  = 0x5C44
	bVARS   = 0x5C4B
	bPROG   = 0x5C53
	bNXTLIN = 0x5C55
	bDATADD = 0x5C57
	bE_LINE = 0x5C59
	bK_CUR  = 0x5C5B
	bCH_ADD = 0x5C5D
	bWORKSP = 0x5C61
	bSTKBOT = 0x5C63
	bSTKEND = 0x5C65
	bRAMTOP = 0x5CB2
)

// 48K ROM addresses the emulation hands control to (ROM is run, not copied).
const (
	romSTMT_RET = 0x1B76 // statement return: jumps to NEWPPC when NSPPC bit 7 is clear
	romMAIN_4   = 0x1303 // report and back to the editor
)

// HLE is the TR-DOS high-level emulation state.
type HLE struct {
	M    Host
	Disk *Disk
	WD   *WD
	Log  func(string)

	// Honest makes the #3D13 sector/file functions take the time the drive
	// would need (seek, rotation, 16 sectors per revolution) with
	// interrupts held off; otherwise they cost InstantT T-states.
	Honest   bool
	InstantT int

	Paged bool
	// Stop is set when the program asks for something not covered; from then
	// on the CPU idles inside the ROM.  OnStop, when set, is told once.
	Stop   string
	OnStop func(reason string)

	// SectorsRd and SectorsWr count sectors moved by the DOS functions.
	SectorsRd int
	SectorsWr int
	// Interrupts counts interrupts accepted while the PC was in the ROM
	// (the caller's handler has to come back through #3D2F).
	Interrupts int

	rom      map[uint16]func()
	waitLeft int64
	waitDone func()
	pause    int64
	lastRet  bool // the last thing done in the ROM was a RET
}

// New creates the emulation for one disk in drive A.
func New(m Host, d *Disk) *HLE {
	h := &HLE{M: m, Disk: d, InstantT: 1000}
	h.WD = NewWD(d, m.Now)
	h.WD.Log = func(s string) { h.logf("%s", s) }
	h.rom = map[uint16]func(){}
	h.installROMContracts()
	return h
}

func (h *HLE) logf(f string, a ...any) {
	if h.Log != nil {
		h.Log(fmt.Sprintf(f, a...))
	}
}

func (h *HLE) word(a uint16) uint16 { return uint16(h.M.Peek(a)) | uint16(h.M.Peek(a+1))<<8 }
func (h *HLE) setWord(a, v uint16)  { h.M.Poke(a, byte(v)); h.M.Poke(a+1, byte(v>>8)) }
func (h *HLE) a() byte              { return byte(h.M.AF() >> 8) }
func (h *HLE) setA(v byte)          { h.M.SetAF(h.M.AF()&0x00FF | uint16(v)<<8) }
func (h *HLE) setF(v byte)          { h.M.SetAF(h.M.AF()&0xFF00 | uint16(v)) }
func (h *HLE) ret() {
	sp := h.M.SP()
	t := h.word(sp)
	h.M.SetPC(t)
	h.M.SetSP(sp + 2)
	h.lastRet = true
}

func (h *HLE) stop(f string, a ...any) {
	if h.Stop == "" {
		h.Stop = fmt.Sprintf(f, a...)
		sp := h.M.SP()
		h.logf("STOP: %s | pc=%04x af=%04x bc=%04x de=%04x hl=%04x sp=%04x stack=%04x %04x %04x",
			h.Stop, h.M.PC(), h.M.AF(), h.M.BC(), h.M.DE(), h.M.HL(), sp, h.word(sp), h.word(sp+2), h.word(sp+4))
		if h.OnStop != nil {
			h.OnStop(h.Stop)
		}
	}
}

// wait keeps the CPU inside the ROM for n T-states with interrupts off
// (the way the ROM holds DI during a transfer), then runs done.
func (h *HLE) wait(n int64, done func()) {
	h.waitLeft, h.waitDone = n, done
	h.M.SetIFF(false)
}

// PreExec must be called before every instruction; it returns true when
// the emulation handled the PC itself (the host must not execute an opcode).
func (h *HLE) PreExec(pc uint16) bool {
	if !h.Paged {
		if pc&0xFF00 != 0x3D00 || !h.M.BasicROM() {
			return false
		}
		h.Paged = true
	} else if pc >= 0x4000 {
		h.Paged = false
		if !h.lastRet { // left the ROM without a RET: an interrupt was taken
			h.Interrupts++
		}
		return false
	}
	h.lastRet = false
	if h.Stop != "" {
		h.M.AddT(64)
		return true
	}
	if h.waitDone != nil {
		n := int64(h.M.FrameT() - h.M.T())
		if n < 4 {
			n = 4
		}
		if n > h.waitLeft {
			n = h.waitLeft
		}
		h.M.AddT(int(n))
		h.waitLeft -= n
		if h.waitLeft <= 0 {
			f := h.waitDone
			h.waitDone = nil
			f()
		}
		return true
	}
	switch pc {
	case 0x3D03:
		h.basicCommand()
	case 0x3D13:
		h.function()
	case 0x3D2F: // the trampoline: the address the caller pushed is entered
		h.M.AddT(4) // with the DOS ROM paged in (two steps, 14 T-states)
		h.M.SetPC(0x3D30)
	case 0x3D30:
		h.M.AddT(10)
		h.ret()
	default:
		if f, ok := h.rom[pc]; ok {
			f()
		} else {
			h.stop("uncovered TR-DOS ROM address #%04X", pc)
		}
	}
	return true
}

// leave pages the ROM out, as the real exit through the RAM trampoline does.
func (h *HLE) leave() { h.Paged = false; h.lastRet = true }

// ---------------------------------------------------------------------
// System set-up and BASIC program loading

var basicPointers = []uint16{0x5C4B, 0x5C4D, 0x5C4F, 0x5C51, 0x5C53, 0x5C55, 0x5C57,
	0x5C59, 0x5C5B, 0x5C5D, 0x5C5F, 0x5C61, 0x5C63, 0x5C65}

// shift moves BASIC memory [from, STKEND) by delta bytes and fixes the
// pointers at or above from (the effect of the BASIC ROM making or reclaiming room).
func (h *HLE) shift(from uint16, delta int) {
	if delta == 0 {
		return
	}
	end := h.word(bSTKEND)
	n := int(end) - int(from)
	if n > 0 {
		tmp := make([]byte, n)
		for i := range tmp {
			tmp[i] = h.M.Peek(from + uint16(i))
		}
		for i, v := range tmp {
			h.M.Poke(uint16(int(from)+delta+i), v)
		}
	}
	for _, p := range basicPointers {
		if v := h.word(p); v >= from {
			h.setWord(p, uint16(int(v)+delta))
		}
	}
}

// InitSystem gives BASIC the memory layout TR-DOS sets up at start-up:
// 112 bytes of DOS variables at #5CB6 (so PROG = #5D3B) with the
// documented initial values.  Call once after the 48K ROM has initialised;
// it reports false (and changes nothing) when BASIC is not in that state.
func (h *HLE) InitSystem() bool {
	if h.word(bPROG) != 0x5CCB {
		h.logf("InitSystem: PROG is %04x, expected 5CCB; layout left alone", h.word(bPROG))
		return false
	}
	h.shift(sysVarsLo, sysVarsN)
	for i := 0; i < sysVarsN; i++ {
		h.M.Poke(sysVarsLo+uint16(i), 0)
	}
	h.M.Poke(svRetOpcode, 0xC9)
	h.M.Poke(svDriveMode, 0x83) // drive A: 80 tracks, double sided (assumed value)
	for i := 1; i < 4; i++ {
		h.M.Poke(svDriveMode+uint16(i), 0xFF)
	}
	h.M.Poke(svCmpLen, 9)
	h.M.Poke(svBufFlag, 0xFF)
	h.M.Poke(svCmdMode, 0xFF)
	h.M.Poke(svLatch, 0x3C)
	h.M.Poke(svDrive, 0)
	h.M.Poke(svTmpDrive, 0)
	return true
}

func (h *HLE) setDescriptor(e Entry) {
	for i := 0; i < 8; i++ {
		h.M.Poke(svName+uint16(i), e.Name[i])
	}
	h.M.Poke(svName+8, e.Type)
	h.setWord(svName+9, e.Start)
	h.setWord(svName+11, e.Length)
	h.M.Poke(svName+13, e.Sectors)
	h.M.Poke(svName+14, e.Sector)
	h.M.Poke(svName+15, e.Track)
}

func (h *HLE) descriptor() Entry {
	var e Entry
	for i := 0; i < 8; i++ {
		e.Name[i] = h.M.Peek(svName + uint16(i))
	}
	e.Type = h.M.Peek(svName + 8)
	e.Start = h.word(svName + 9)
	e.Length = h.word(svName + 11)
	e.Sectors = h.M.Peek(svName + 13)
	e.Sector = h.M.Peek(svName + 14)
	e.Track = h.M.Peek(svName + 15)
	return e
}

func (h *HLE) setCurrent(logical int) {
	h.M.Poke(svCurSector, byte(logical%SectorsTrack))
	h.M.Poke(svCurTrack, byte(logical/SectorsTrack))
}

// LoadBasic replaces the BASIC program and variables with file e, as
// LOAD "name" does, and leaves #5CF4/#5CF5 on the sector after the last
// one read.  It returns the autostart line (-1: none stored).
func (h *HLE) LoadBasic(e Entry) int {
	prog := h.word(bPROG)
	marker := h.word(bE_LINE) - 1 // the #80 that ends the variables
	newLen := int(e.Start)
	h.shift(marker, newLen-(int(marker)-int(prog)))
	h.setWord(bPROG, prog)           // an empty program has PROG == marker; PROG itself never moves
	nsec := (newLen + 4 + 255) / 256 // data plus the 4 autostart bytes
	if nsec > int(e.Sectors) {
		nsec = int(e.Sectors)
	}
	raw := h.Disk.Sectors(e.Logical(), nsec)
	for i := 0; i < newLen && i < len(raw); i++ {
		h.M.Poke(prog+uint16(i), raw[i])
	}
	h.setWord(bVARS, prog+e.Length)
	h.setWord(bNXTLIN, prog)
	h.setWord(bDATADD, prog-1)
	h.setDescriptor(e)
	h.M.Poke(svFoundNo, byte(e.Index))
	h.M.Poke(svError, 0)
	h.setCurrent(e.Logical() + nsec)
	h.SectorsRd += nsec
	line := -1
	if l, ok := h.Disk.BasicAutostart(e); ok {
		line = l
	}
	h.logf("LOAD BASIC %q: %d bytes (program %d) at %04x, %d sectors from log %d, autostart %d, next sector %d/%d",
		e.NameString(), newLen, e.Length, prog, nsec, e.Logical(), line,
		h.M.Peek(svCurTrack), h.M.Peek(svCurSector))
	return line
}

// RunBasic makes the 48K ROM continue at BASIC line `line` (first line at
// or after it), with the stack cut back to the BASIC error frame.
func (h *HLE) RunBasic(line int) {
	if line < 0 {
		line = 0
	}
	ramtop := h.word(bRAMTOP)
	errsp := ramtop - 3
	h.M.Poke(ramtop, 0x3E)
	h.M.Poke(ramtop-1, 0x00)
	h.setWord(errsp, romMAIN_4)
	h.setWord(bERR_SP, errsp)
	// empty editing line and workspace
	el := h.word(bE_LINE)
	h.M.Poke(el, 0x0D)
	h.M.Poke(el+1, 0x80)
	h.setWord(bK_CUR, el)
	h.setWord(bWORKSP, el+2)
	h.setWord(bSTKBOT, el+2)
	h.setWord(bSTKEND, el+2)
	h.M.Poke(bERR_NR, 0xFF)
	h.M.Poke(bFLAGS, h.M.Peek(bFLAGS)|0x80)
	h.setWord(bNEWPPC, uint16(line))
	h.M.Poke(bNSPPC, 0)
	h.M.SetIY(0x5C3A)
	h.M.SetSP(errsp)
	h.M.SetPC(romSTMT_RET)
	h.M.SetIFF(true)
	h.leave()
}

// Boot does what TR-DOS does after reset with a disk in the drive:
// RUN "boot".  With no "boot" it runs the first BASIC file.
func (h *HLE) Boot() error {
	e, ok := h.Disk.FindName("boot", 'B')
	if !ok {
		for _, c := range h.Disk.Catalogue() {
			if c.Type == 'B' && !c.Deleted() {
				e, ok = c, true
				break
			}
		}
	}
	if !ok {
		return fmt.Errorf("no BASIC file to boot")
	}
	h.RunBasic(h.LoadBasic(e))
	return nil
}
