// Package mzxmobile wraps the ZX Spectrum Next model of pkg/nextzx behind
// an API that gomobile bind can export to Swift / Objective-C (and Java):
// one type, Emu, whose methods take and return only int, int64, float64,
// bool, string, []byte, error and pointers to exported structs.
//
// The package has no windowing, audio or cgo dependency of its own. The host
// app owns pacing (it calls RunFrame about 50 times a second), presentation
// (it copies the RGBA frame after each RunFrame) and playback (it drains
// TakeAudio or ReadAudio into its own audio queue). Pause is the host not calling
// RunFrame.
//
// Threading: every method takes an internal lock, so calls from different
// threads do not corrupt the machine, but the intended use is one serial
// queue that runs frames, copies the picture and audio out and applies
// input. Byte slices returned by a method are copies the caller owns.
//
// Frame copying: under gomobile a []byte result is copied into a new
// NSData / byte[] on every call (one copy plus an allocation). A []byte
// argument is handed to Go without a copy only when it is an NSMutableData;
// from Swift that holds only as long as the bridging of Data keeps the
// NSMutableData object, which Swift does not promise. FrameRGBA and
// TakeAudio are the safe choice for Swift hosts (about 0.1 ms per frame);
// CopyFrameRGBA and ReadAudio suit Go and Objective-C callers. See
// docs/MZX_Mobile_Core.md for the measurements.
package mzxmobile

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/minz/minzc/pkg/disasm"
	"github.com/minz/minzc/pkg/nextzx"
)

// audioGain scales the core's mixed float samples to 16-bit PCM; the same
// factor the desktop live player uses.
const audioGain = 32767.0

// AudioBufferFrames is how many video frames of audio ReadAudio keeps when
// the host does not drain it; older audio is dropped first.
const AudioBufferFrames = 25

// BytesPerAudioFrame is the PCM size of one video frame of audio:
// SampleRate/50 stereo 16-bit samples.
const BytesPerAudioFrame = nextzx.SampleRate / 50 * 4

// Emu is one emulated machine.
type Emu struct {
	mu   sync.Mutex
	m    *nextzx.Machine
	rom  []byte
	last loaded

	audio []byte // ring of PCM bytes, len == cap
	aHead int    // read position
	aLen  int    // bytes held
	conv  []byte // per-frame conversion scratch
}

// loaded remembers the last program so Reset can start it again.
type loaded struct {
	kind string // "", "builtin", "nex", "snx", "dot", "sdcard"
	name string
	data []byte
}

// Registers is a read-only copy of the CPU registers. All fields are plain
// ints so gomobile exports them as properties.
type Registers struct {
	PC, SP                     int
	AF, BC, DE, HL             int
	AltAF, AltBC, AltDE, AltHL int // the alternate set
	IX, IY                     int
	I, R                       int
	Iff1, Iff2, Im             int
	Halted                     bool
	Tstates                    int // CPU T-states into the current frame
	SpeedMul                   int // 1, 2, 4, 8 for 3.5 / 7 / 14 / 28 MHz
	Mmu0, Mmu1, Mmu2, Mmu3     int
	Mmu4, Mmu5, Mmu6, Mmu7     int
}

// NewNext returns a Next after reset with no program loaded and no ROM
// (slots 0-1 read $FF until LoadROM).
func NewNext() *Emu {
	e := &Emu{audio: make([]byte, AudioBufferFrames*BytesPerAudioFrame)}
	e.m = nextzx.New()
	return e
}

// LoadROM installs a 16 KB ROM image for slots 0-1. It is kept across Reset
// and LoadFile. The image is supplied by the host; none is built in.
func (e *Emu) LoadROM(data []byte) error {
	if len(data) != 0x4000 {
		return fmt.Errorf("rom: %d bytes, want 16384", len(data))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rom = append([]byte(nil), data...)
	e.m.LoadROM(e.rom)
	return nil
}

// LoadFile starts a program on a fresh machine, choosing the loader by the
// extension of name: .nex, .snx, .sna (loaded as .snx: the machine stays in
// Next mode) or .dot (a dot command, started with no arguments). On error
// the previous machine keeps running.
func (e *Emu) LoadFile(name string, data []byte) error {
	ext := strings.ToLower(filepath.Ext(name))
	var kind string
	switch ext {
	case ".nex":
		kind = "nex"
	case ".snx", ".sna":
		kind = "snx"
	case ".dot":
		kind = "dot"
	case "":
		return errors.New("load: file name has no extension (want .nex, .snx, .sna or .dot)")
	default:
		return fmt.Errorf("load: unsupported file type %q (want .nex, .snx, .sna or .dot)", ext)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	l := loaded{kind: kind, name: name, data: append([]byte(nil), data...)}
	m, err := e.start(l)
	if err != nil {
		return err
	}
	e.swap(m, l)
	return nil
}

// BootSDCard boots the system on an SD card image file (path) as the
// firmware would: the ROMs and the configuration come from the card's
// machines/next directory and the card is SD card 0 on the SPI port. The
// image is opened read-only; the system's writes are kept in memory and
// dropped with the machine (Reset boots the unmodified image again). On
// error the previous machine keeps running.
func (e *Emu) BootSDCard(path string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	l := loaded{kind: "sdcard", name: path}
	m, err := e.start(l)
	if err != nil {
		return err
	}
	e.swap(m, l)
	return nil
}

// LoadBuiltinTest starts the built-in test program (see builtin.go): a
// striped, coloured screen, a cycling border, a tone on the beeper, and the
// keyboard state stored at BuiltinKeyAddr every pass of its loop.
func (e *Emu) LoadBuiltinTest() {
	e.mu.Lock()
	defer e.mu.Unlock()
	l := loaded{kind: "builtin", name: "builtin"}
	m, _ := e.start(l) // cannot fail
	e.swap(m, l)
}

// Reset starts the last loaded program again on a fresh machine (a fresh
// machine with no program if none was loaded).
func (e *Emu) Reset() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.last.kind == "" {
		m := nextzx.New()
		if e.rom != nil {
			m.LoadROM(e.rom)
		}
		e.swap(m, e.last)
		return nil
	}
	m, err := e.start(e.last)
	if err != nil {
		return err
	}
	e.swap(m, e.last)
	return nil
}

// start builds a fresh machine with program l loaded.
func (e *Emu) start(l loaded) (*nextzx.Machine, error) {
	m := nextzx.New()
	if e.rom != nil {
		m.LoadROM(e.rom)
	}
	var err error
	switch l.kind {
	case "builtin":
		m.Load(BuiltinOrigin, builtinProgram)
		m.CPU.SetPC(BuiltinOrigin)
		m.CPU.SetSP(0xBFFE)
		m.CPU.IFF1, m.CPU.IFF2 = 0, 0
	case "nex":
		err = m.LoadNEX(l.data)
	case "snx":
		err = m.LoadSNX(l.data)
	case "dot":
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(l.name), filepath.Ext(l.name)))
		err = m.LoadDot(base, l.data, "")
	case "sdcard":
		var img *nextzx.SDImage
		if img, err = nextzx.OpenSDImage(l.name, false); err == nil {
			if _, err = m.BootFromCard(img, nil, nil); err != nil {
				img.Close()
			}
		}
	}
	if err != nil {
		m.Close()
		return nil, err
	}
	return m, nil
}

func (e *Emu) swap(m *nextzx.Machine, l loaded) {
	if e.m != m {
		m.SetWideOutput(e.m.WideOutput()) // the wide output setting carries over
		e.m.Close()
	}
	e.m, e.last = m, l
	e.aHead, e.aLen = 0, 0
}

// Program returns what is running: "builtin", "nex", "snx", "dot", "sdcard" or "".
func (e *Emu) Program() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.last.kind
}

// Model is a short description of the emulated machine for a status line.
func (e *Emu) Model() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return fmt.Sprintf("Next %s x%d", e.m.Timing().Name, e.m.Speed())
}

// FrameRateHz is the machine's frame rate at the current video timing
// (about 49.4 Hz for the default 50 Hz timing). Audio is always produced at
// SampleRate/50 samples per frame, so a host that wants gap-free audio paces
// frames at 50 Hz.
func (e *Emu) FrameRateHz() float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	t := e.m.Timing()
	return float64(t.ClockHz) / float64(t.LineT*t.Lines)
}

// RunFrame runs one video frame and queues its audio.
func (e *Emu) RunFrame() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.m.RunFrame()
	l, r := e.m.FrameAudio()
	e.conv = nextzx.AppendPCM16(e.conv[:0], l, r, audioGain)
	e.pushAudio(e.conv)
}

// RunFrames runs n frames (saves n-1 boundary crossings when catching up).
func (e *Emu) RunFrames(n int) {
	for i := 0; i < n; i++ {
		e.RunFrame()
	}
}

// FramesRun is the number of frames run since the program started.
func (e *Emu) FramesRun() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return int64(e.m.Frames())
}

// FrameWidth is the frame buffer width in pixels (320: the 256-pixel screen
// plus a 32-pixel border on each side).
func (e *Emu) FrameWidth() int { return nextzx.ScreenW }

// FrameHeight is the frame buffer height in pixels (256).
func (e *Emu) FrameHeight() int { return nextzx.ScreenH }

// CopyFrameRGBA copies the last frame, RGBA 8 bits per channel, row by row,
// FrameWidth*4 bytes per row, into dst and returns the bytes copied (less
// than the frame if dst is short). Pass an NSMutableData of
// FrameWidth*FrameHeight*4 bytes from Swift to avoid an allocation.
func (e *Emu) CopyFrameRGBA(dst []byte) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return copy(dst, e.m.Framebuffer())
}

// FrameRGBA returns a copy of the last frame (see CopyFrameRGBA).
func (e *Emu) FrameRGBA() []byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]byte(nil), e.m.Framebuffer()...)
}

// SetWideOutput turns the 640x256 output on or off (default off; the
// setting is kept across Reset and loads). The tilemap in 80x32 mode and
// Layer 2 640x256 are 640 pixels wide: the 320-wide frame shows the left
// pixel of each pair, the wide frame both. With it off the core does no
// wide work.
func (e *Emu) SetWideOutput(on bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.m.SetWideOutput(on)
}

// WideActive reports whether the last frame showed a 640-wide source (and
// so differs from the 320-wide frame doubled). It is false while the wide
// output is off. A host draws the wide frame when it is true, else the
// normal one, in the same rectangle.
func (e *Emu) WideActive() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.m.WideActive()
}

// WideFrameWidth is the wide frame width in pixels (640); its height is
// FrameHeight.
func (e *Emu) WideFrameWidth() int { return nextzx.WideW }

// CopyWideFrame copies the last frame at 640x256, RGBA, WideFrameWidth*4
// bytes per row, into dst and returns the bytes copied (less than the frame
// if dst is short); see CopyFrameRGBA. With the wide output off it is the
// 320-wide frame with every pixel doubled.
func (e *Emu) CopyWideFrame(dst []byte) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return copy(dst, e.m.WideFramebuffer())
}

// WideFrameRGBA returns a copy of the last frame at 640x256 (see
// CopyWideFrame; the safe choice for Swift hosts, as FrameRGBA).
func (e *Emu) WideFrameRGBA() []byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]byte(nil), e.m.WideFramebuffer()...)
}

// AudioSampleRate is the PCM sample rate of ReadAudio (44100).
func (e *Emu) AudioSampleRate() int { return nextzx.SampleRate }

// AudioBuffered is the number of PCM bytes waiting for ReadAudio.
func (e *Emu) AudioBuffered() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.aLen
}

// ReadAudio moves queued audio into dst as interleaved stereo 16-bit
// little-endian PCM and returns the bytes written (a multiple of 4). Each
// RunFrame queues BytesPerAudioFrame bytes; at most AudioBufferFrames
// frames are kept, older audio is dropped first.
func (e *Emu) ReadAudio(dst []byte) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := min(len(dst)&^3, e.aLen)
	c := len(e.audio)
	k := copy(dst[:n], e.audio[e.aHead:min(c, e.aHead+n)])
	copy(dst[k:n], e.audio)
	e.aHead = (e.aHead + n) % c
	e.aLen -= n
	return n
}

// TakeAudio returns up to maxBytes of queued audio (rounded down to whole
// stereo samples; maxBytes <= 0 means all of it) as a new slice, in the
// format of ReadAudio. Swift hosts use this one: gomobile hands Swift's Data
// to Go as a copy, so what ReadAudio writes into it is not seen by Swift.
func (e *Emu) TakeAudio(maxBytes int) []byte {
	e.mu.Lock()
	n := e.aLen
	e.mu.Unlock()
	if maxBytes > 0 {
		n = min(n, maxBytes)
	}
	b := make([]byte, n&^3)
	return b[:e.ReadAudio(b)]
}

func (e *Emu) pushAudio(b []byte) {
	c := len(e.audio)
	if len(b) >= c {
		b = b[len(b)-c:]
	}
	if over := e.aLen + len(b) - c; over > 0 { // drop the oldest
		e.aHead = (e.aHead + over) % c
		e.aLen -= over
	}
	w := (e.aHead + e.aLen) % c
	k := copy(e.audio[w:], b)
	copy(e.audio, b[k:])
	e.aLen += len(b)
}

// SetKey presses or releases key bit (0-4) of half-row row (0-7) of the
// Spectrum key matrix: row 0 = CAPS SHIFT, Z, X, C, V; 1 = A S D F G;
// 2 = Q W E R T; 3 = 1 2 3 4 5; 4 = 0 9 8 7 6; 5 = P O I U Y;
// 6 = ENTER L K J H; 7 = SPACE, SYMBOL SHIFT, M, N, B. Out-of-range values
// are ignored.
func (e *Emu) SetKey(row, bit int, down bool) {
	if row < 0 || row > 7 || bit < 0 || bit > 4 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.m.SetKey(row, bit, down)
}

// ReleaseKeys releases every key, extended keys included.
func (e *Emu) ReleaseKeys() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.m.ReleaseKeys()
	e.m.SetExtendedKeys(0)
}

// Extended key bits for SetExtendedKeys (the Next's extra keys, read in
// NextRegs $B0/$B1 and pressed in the matrix as their key combinations).
const (
	ExtRight     = nextzx.ExtRight
	ExtLeft      = nextzx.ExtLeft
	ExtDown      = nextzx.ExtDown
	ExtUp        = nextzx.ExtUp
	ExtPeriod    = nextzx.ExtPeriod
	ExtComma     = nextzx.ExtComma
	ExtQuote     = nextzx.ExtQuote
	ExtSemicolon = nextzx.ExtSemicolon
	ExtExtend    = nextzx.ExtExtend
	ExtCapsLock  = nextzx.ExtCapsLock
	ExtGraph     = nextzx.ExtGraph
	ExtTrueVideo = nextzx.ExtTrueVideo
	ExtInvVideo  = nextzx.ExtInvVideo
	ExtBreak     = nextzx.ExtBreak
	ExtEdit      = nextzx.ExtEdit
	ExtDelete    = nextzx.ExtDelete
)

// SetExtendedKeys sets the pressed extended keys as a mask of Ext* bits
// (arrow keys, delete, break, ...); 0 releases them.
func (e *Emu) SetExtendedKeys(mask int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.m.SetExtendedKeys(uint16(mask))
}

// MouseMove moves the Kempston mouse by dx, dy (screen direction: dy > 0 is
// down); MouseButtons sets its buttons (bit 0 left, 1 right, 2 middle).
func (e *Emu) MouseMove(dx, dy int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.m.MouseMove(dx, dy)
}

// MouseButtons sets the Kempston mouse buttons (bit 0 left, 1 right, 2 middle).
func (e *Emu) MouseButtons(b int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.m.MouseButtons(byte(b))
}

// Registers returns a copy of the CPU registers and the MMU slots.
func (e *Emu) Registers() *Registers {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.m.SnapshotState()
	c := s.CPU
	return &Registers{
		PC: int(c.PC), SP: int(c.SP),
		AF: int(c.AF), BC: int(c.BC), DE: int(c.DE), HL: int(c.HL),
		AltAF: int(c.AF_), AltBC: int(c.BC_), AltDE: int(c.DE_), AltHL: int(c.HL_),
		IX: int(c.IX), IY: int(c.IY), I: int(c.I), R: int(c.R),
		Iff1: int(c.IFF1), Iff2: int(c.IFF2), Im: int(c.IM),
		Halted: c.Halted, Tstates: c.Tstates, SpeedMul: e.m.Speed(),
		Mmu0: int(s.MMU[0]), Mmu1: int(s.MMU[1]), Mmu2: int(s.MMU[2]), Mmu3: int(s.MMU[3]),
		Mmu4: int(s.MMU[4]), Mmu5: int(s.MMU[5]), Mmu6: int(s.MMU[6]), Mmu7: int(s.MMU[7]),
	}
}

// RegistersText is Registers as one line of text.
func (e *Emu) RegistersText() string {
	r := e.Registers()
	return fmt.Sprintf("PC=%04X SP=%04X AF=%04X BC=%04X DE=%04X HL=%04X IX=%04X IY=%04X IFF=%d IM=%d",
		r.PC, r.SP, r.AF, r.BC, r.DE, r.HL, r.IX, r.IY, r.Iff1, r.Im)
}

// Peek reads the byte the CPU sees at addr (0-65535, taken modulo 65536)
// through the current memory map, without side effects.
func (e *Emu) Peek(addr int) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return int(e.m.Peek(uint16(addr)))
}

// ReadMemory returns n bytes the CPU sees from addr on (wrapping at 64 KB);
// n is limited to 65536.
func (e *Emu) ReadMemory(addr, n int) []byte {
	n = max(0, min(n, 0x10000))
	e.mu.Lock()
	defer e.mu.Unlock()
	b := make([]byte, n)
	for i := range b {
		b[i] = e.m.Peek(uint16(addr + i))
	}
	return b
}

// NextReg returns the last value written to Next register r (0-255).
func (e *Emu) NextReg(r int) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return int(e.m.Regs[byte(r)])
}

// Disassemble returns count instructions from addr on, one per line as
// "AAAA  BYTES  MNEMONIC" (Z80 and Z80N opcodes); count is limited to 1000.
func (e *Emu) Disassemble(addr, count int) string {
	count = max(0, min(count, 1000))
	e.mu.Lock()
	defer e.mu.Unlock()
	var sb strings.Builder
	pc := uint16(addr)
	var win [8]byte
	for i := 0; i < count; i++ {
		for j := range win {
			win[j] = e.m.Peek(pc + uint16(j))
		}
		text, size := disasm.Disasm(win[:], pc)
		size = max(1, min(size, len(win)))
		fmt.Fprintf(&sb, "%04X  ", pc)
		for j := 0; j < 4; j++ {
			if j < size {
				fmt.Fprintf(&sb, "%02X ", win[j])
			} else {
				sb.WriteString("   ")
			}
		}
		sb.WriteString(" ")
		sb.WriteString(text)
		sb.WriteByte('\n')
		pc += uint16(size)
	}
	return sb.String()
}
