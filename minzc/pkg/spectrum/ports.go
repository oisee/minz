package spectrum

import (
	"io"
)

// PortDevice is a mask-based I/O device.
// A port matches when: (address & Mask) == Value
type PortDevice struct {
	Mask  uint16
	Value uint16
	Read  func(addr uint16) byte
	Write func(addr uint16, val byte)
	Name  string
}

// Ports implements z80.PortAccessor with mask-based device dispatch.
type Ports struct {
	devices []*PortDevice

	// Direct references for fast access
	ula      *ULA
	memory   *Memory
	keyboard *Keyboard
	beeper   *Beeper

	// Kempston joystick state (bits: 0=right, 1=left, 2=down, 3=up, 4=fire)
	kempstonState byte

	// AY-3-8912 sound chip (nil if not present)
	ay *AYChip
	// TurboSound: extra AY chips and the chip selected through $FFFD
	// (ZX Spectrum Next convention %1LR111cc: cc 11 = chip 0, 10 = chip 1, 01 = chip 2)
	ay2   *AYChip
	ay3   *AYChip
	ayCur int

	// Covox DAC (nil if not present)
	covox *Covox

	// T-state tracking for beeper and contention
	getTstates func() int
	addTstates func(int)

	// Contention for port access
	hasContention bool

	// Real-time tape signal
	tape          *TapeSignalProvider
	getAbsTStates func() int64

	// Profiler (nil = disabled)
	profiler *Profiler

	// RZX replay: when set, ReadPort returns recorded values instead of
	// querying devices. Set to nil to disable replay.
	rzxINValues []byte // IN values for current frame
	rzxINPos    int    // next byte to return
	rzxActive   bool   // true during replay
}

// NewPorts creates the port dispatcher and registers default devices.
func NewPorts(ula *ULA, mem *Memory, kb *Keyboard, beep *Beeper, hasContention bool) *Ports {
	p := &Ports{
		ula:           ula,
		memory:        mem,
		keyboard:      kb,
		beeper:        beep,
		hasContention: hasContention,
	}

	// ULA port: $FE (bit 0 of address = 0)
	p.Register(&PortDevice{
		Mask:  0x0001,
		Value: 0x0000,
		Read:  p.readULA,
		Write: p.writeULA,
		Name:  "ULA",
	})

	// 128K paging port: $7FFD (bits 1 and 15 = 0)
	// Only register for 128K models — 48K has no paging hardware.
	if !mem.is48K {
		mask, value := uint16(0x8002), uint16(0)
		if mem.scorpionPaging {
			mask, value = 0xc002, 0x4000
		}
		p.Register(&PortDevice{
			Mask: mask, Value: value,
			Read:  nil, // write only
			Write: p.writePaging,
			Name:  "128K Paging",
		})
	}

	if mem.pentPages == 64 {
		p.Register(&PortDevice{Mask: 0xffff, Value: 0xeff7, Name: "Pentagon 1024 EFF7", Write: func(addr uint16, val byte) { mem.SetEFF7(val) }})
	}
	if mem.scorpionPaging {
		p.Register(&PortDevice{Mask: 0xf002, Value: 0x1000, Name: "Scorpion 1FFD memory", Write: func(addr uint16, val byte) { mem.SetScorpionPaging(val) }})
	}
	// Kempston joystick: $1F (bits 5-7 of low byte = 0)
	p.Register(&PortDevice{
		Mask:  0x00E0,
		Value: 0x0000,
		Read:  p.readKempston,
		Write: nil,
		Name:  "Kempston",
	})

	return p
}

// SetTstateAccessors provides T-state access for port contention.
func (p *Ports) SetTstateAccessors(get func() int, add func(int)) {
	p.getTstates = get
	p.addTstates = add
}

// Register adds a new port device.
func (p *Ports) Register(dev *PortDevice) {
	p.devices = append(p.devices, dev)
}

// ---- ULA port ($FE) ----

func (p *Ports) readULA(addr uint16) byte {
	highByte := byte(addr >> 8)
	kbResult := p.keyboard.Read(highByte)
	// Bits 0-4: keyboard, bit 5: always 1, bit 6: EAR input, bit 7: always 1
	result := (kbResult & 0x1F) | 0xA0

	// Bit 6: tape signal (when real-time tape is playing)
	if p.tape != nil && p.tape.IsPlaying() && p.getAbsTStates != nil {
		if p.tape.GetSignal(p.getAbsTStates()) {
			result |= 0x40 // set bit 6
		} else {
			result &^= 0x40 // clear bit 6
		}
	}

	return result
}

func (p *Ports) writeULA(addr uint16, val byte) {
	// Step ULA to current T-state BEFORE changing border color.
	// Without this, the new color is retroactively applied to pixels
	// that already passed (causes border effects to shift left).
	if p.getTstates != nil {
		p.ula.StepTo(p.getTstates())
	}

	// Bits 0-2: border color
	p.ula.SetBorderColor(val & 0x07)

	// Bit 3: MIC output (tape save), Bit 4: EAR output (beeper)
	// On real hardware, both drive the speaker through different resistors:
	//   EAR (bit 4) ≈ 2/3 volume, MIC (bit 3) ≈ 1/3 volume.
	// The ROM BEEP routine sets MIC=1 always and toggles EAR only,
	// so a boolean OR would see no transitions → silence.
	var level float32
	if val&0x10 != 0 {
		level += 0.67 // EAR
	}
	if val&0x08 != 0 {
		level += 0.33 // MIC
	}

	// Mix tape signal into beeper: during real-time tape loading,
	// the tape signal adds to the speaker output.
	if p.tape != nil && p.tape.IsPlaying() && p.getAbsTStates != nil {
		if p.tape.GetSignal(p.getAbsTStates()) {
			level = 1.0
		}
	}

	tstate := 0
	if p.getTstates != nil {
		tstate = p.getTstates()
	}
	p.beeper.SetLevel(level, tstate)
}

// ---- 128K paging ($7FFD) ----

func (p *Ports) writePaging(addr uint16, val byte) {
	// Step ULA to current T-state BEFORE changing screen page.
	// Without this, screen page flips (e.g. page 5↔7 double buffering)
	// retroactively apply to already-passed scanlines.
	if p.getTstates != nil {
		p.ula.StepTo(p.getTstates())
	}
	p.memory.SetPaging(val)
}

// ---- Kempston joystick ($1F) ----

func (p *Ports) readKempston(addr uint16) byte {
	return p.kempstonState
}

// SetKempstonState sets the Kempston joystick state byte.
func (p *Ports) SetKempstonState(state byte) {
	p.kempstonState = state
}

// SetTape installs a real-time tape signal provider.
func (p *Ports) SetTape(tape *TapeSignalProvider, getAbsTStates func() int64) {
	p.tape = tape
	p.getAbsTStates = getAbsTStates
}

// SetAY attaches an AY-3-8912 chip and registers its ports.
func (p *Ports) SetAY(ay *AYChip) {
	p.ay = ay

	// AY register select: $FFFD (write: select register, read: read register)
	// Mask: bits 1, 14, 15 must be set → addr & 0xC002 == 0xC000
	p.Register(&PortDevice{
		Mask:  0xC002,
		Value: 0xC000,
		Read:  p.readAY,
		Write: p.writeAYSelect,
		Name:  "AY Register",
	})

	// AY data write: $BFFD
	// Mask: bits 15 set, 14 clear, 1 clear → addr & 0xC002 == 0x8000
	p.Register(&PortDevice{
		Mask:  0xC002,
		Value: 0x8000,
		Read:  nil,
		Write: p.writeAYData,
		Name:  "AY Data",
	})
}

// SetTurboSound attaches a second AY (TurboSound, as on many Pentagons).
// Writing $FF to $FFFD selects chip 0 and $FE selects chip 1; register
// selects and data writes then go to the selected chip. Chip 0 is selected
// after attaching. Without a second chip these values are ordinary register
// selects (masked to 0-15, as before).
func (p *Ports) SetTurboSound(ay2 *AYChip) {
	p.ay2 = ay2
	p.ayCur = 0
}

// curAY returns the chip that register selects and data writes address.
func (p *Ports) curAY() *AYChip {
	if p.ayCur == 1 && p.ay2 != nil {
		return p.ay2
	}
	if p.ayCur == 2 && p.ay3 != nil {
		return p.ay3
	}
	return p.ay
}

func (p *Ports) readAY(addr uint16) byte {
	ay := p.curAY()
	if ay == nil {
		return 0xFF
	}
	return ay.ReadRegister(ay.selectedReg)
}

func (p *Ports) writeAYSelect(addr uint16, val byte) {
	if p.ay2 != nil && val&0x9C == 0x9C {
		switch val & 3 {
		case 3:
			p.ayCur = 0
		case 2:
			p.ayCur = 1
		case 1:
			if p.ay3 != nil {
				p.ayCur = 2
			}
		}
		return
	}
	if ay := p.curAY(); ay != nil {
		ay.selectedReg = val & 0x0F
	}
}

func (p *Ports) writeAYData(addr uint16, val byte) {
	if ay := p.curAY(); ay != nil {
		ay.WriteRegister(ay.selectedReg, val)
	}
}

// SetCovox attaches a Covox DAC and registers port $FB.
func (p *Ports) SetCovox(covox *Covox) {
	p.covox = covox

	// Covox mono: port $FB (low byte = 0xFB)
	p.Register(&PortDevice{
		Mask:  0x00FF,
		Value: 0x00FB,
		Read:  nil,
		Write: p.writeCovox,
		Name:  "Covox",
	})
}

func (p *Ports) writeCovox(addr uint16, val byte) {
	if p.covox != nil {
		tstate := 0
		if p.getTstates != nil {
			tstate = p.getTstates()
		}
		p.covox.WriteSample(val, tstate)
	}
}

// ---- z80.PortAccessor implementation ----

// SetRZXFrame sets the recorded IN values for the current RZX replay frame.
// Call before each frame's execution. Pass nil to disable replay.
func (p *Ports) SetRZXFrame(inValues []byte) {
	if inValues == nil {
		p.rzxActive = false
		p.rzxINValues = nil
		p.rzxINPos = 0
		return
	}
	p.rzxActive = true
	p.rzxINValues = inValues
	p.rzxINPos = 0
}

// RZXActive reports whether RZX replay is currently intercepting port reads.
func (p *Ports) RZXActive() bool { return p.rzxActive }

func (p *Ports) ReadPort(addr uint16) byte {
	// Port timing: 1 T-state pre-io
	if p.addTstates != nil {
		p.addTstates(1)
	}

	// Port contention
	p.contendPort(addr)

	result := byte(0xFF) // floating bus default

	// RZX replay: return recorded IN value instead of querying devices.
	if p.rzxActive {
		if p.rzxINPos < len(p.rzxINValues) {
			result = p.rzxINValues[p.rzxINPos]
			p.rzxINPos++
		}
		// Still do profiling/timing, skip device dispatch
	} else {
		// Find matching device (first match wins)
		for _, dev := range p.devices {
			if dev.Read != nil && (addr&dev.Mask) == dev.Value {
				result = dev.Read(addr)
				break
			}
		}
	}

	if p.profiler != nil {
		p.profiler.IORead[addr]++
	}

	// 3 T-states post-io
	if p.addTstates != nil {
		p.addTstates(3)
	}

	return result
}

func (p *Ports) WritePort(addr uint16, val byte) {
	// Port timing: 1 T-state pre-io
	if p.addTstates != nil {
		p.addTstates(1)
	}

	// Port contention
	p.contendPort(addr)

	// Dispatch to matching device
	for _, dev := range p.devices {
		if dev.Write != nil && (addr&dev.Mask) == dev.Value {
			dev.Write(addr, val)
			break
		}
	}

	if p.profiler != nil {
		p.profiler.IOWrite[addr]++
	}

	// 3 T-states post-io
	if p.addTstates != nil {
		p.addTstates(3)
	}
}

func (p *Ports) contendPort(addr uint16) {
	// Port contention only on ULA ports (bit 0 = 0) in contended mode
	if !p.hasContention {
		return
	}
	// Additional contention for ULA port accesses — already handled
	// by the 1+3 T-state timing above.
}

// SetConsolePort registers a port device that bridges Z80 OUT to a writer (stdout)
// and Z80 IN from a reader (stdin). The port is only active when this method is called.
// Recommended port: $23 (safe: odd, bit 1 set — avoids ULA/Kempston/128K paging/AY/Covox).
func (p *Ports) SetConsolePort(portNum byte, reader io.Reader, writer io.Writer) {
	inCh := make(chan byte, 256)

	// Background goroutine reads stdin byte-by-byte into channel
	if reader != nil {
		go func() {
			buf := make([]byte, 1)
			for {
				n, err := reader.Read(buf)
				if n > 0 {
					inCh <- buf[0]
				}
				if err != nil {
					return
				}
			}
		}()
	}

	p.Register(&PortDevice{
		Mask:  0x00FF,
		Value: uint16(portNum),
		Read: func(addr uint16) byte {
			// Bit 7 = data ready flag. $00 = no data, $80|byte = data present.
			// Z80: IN A,($23) / OR A / JR Z,nodata / AND $7F
			select {
			case b := <-inCh:
				return 0x80 | (b & 0x7F)
			default:
				return 0x00 // no data available
			}
		},
		Write: func(addr uint16, val byte) {
			if writer != nil {
				writer.Write([]byte{val})
			}
		},
		Name: "Console",
	})
}

// SetStderrPort registers a write-only port device for stderr output.
// Recommended port: $25 (safe: odd, avoids ULA/Kempston/128K paging/AY/Covox).
func (p *Ports) SetStderrPort(portNum byte, writer io.Writer) {
	p.Register(&PortDevice{
		Mask:  0x00FF,
		Value: uint16(portNum),
		Read: func(addr uint16) byte {
			return 0x00 // write-only port, IN always returns 0
		},
		Write: func(addr uint16, val byte) {
			if writer != nil {
				writer.Write([]byte{val})
			}
		},
		Name: "Stderr",
	})
}

func (p *Ports) ReadPortInternal(addr uint16, contend bool) byte {
	for _, dev := range p.devices {
		if dev.Read != nil && (addr&dev.Mask) == dev.Value {
			return dev.Read(addr)
		}
	}
	return 0xFF
}

func (p *Ports) WritePortInternal(addr uint16, val byte, contend bool) {
	for _, dev := range p.devices {
		if dev.Write != nil && (addr&dev.Mask) == dev.Value {
			dev.Write(addr, val)
			break
		}
	}
}

func (p *Ports) ContendPortPreio(addr uint16)  {}
func (p *Ports) ContendPortPostio(addr uint16) {}

// SetTurboSound3 attaches a third AY. Selection follows the ZX Spectrum Next
// TurboSound convention: a value %1LR111cc written to $FFFD selects chip 0
// (cc = 11, e.g. $FF), chip 1 (10, $FE) or chip 2 (01, $FD); the L/R bits
// are not modelled. A selection naming a chip that is not fitted is ignored.
func (p *Ports) SetTurboSound3(ay3 *AYChip) {
	p.ay3 = ay3
}
