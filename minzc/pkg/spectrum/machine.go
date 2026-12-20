package spectrum

import (
	"fmt"
	"os"
)

// Machine is the top-level ZX Spectrum emulator orchestrator.
type Machine struct {
	CPU      CPUCore
	Memory   *Memory
	ULA      *ULA
	Ports    *Ports
	Keyboard *Keyboard
	Beeper   *Beeper
	Mode     *VideoMode

	frameTStates int
	frameCount   uint64

	// Pause state
	paused bool

	// PC traps: address → handler (for ROM trap loading)
	pcTraps map[uint16]func()

	// Exec trap: one handler consulted before every instruction whose PC
	// lies in [execLo, execLo+execSpan] (see SetExecTrap). nil = unused.
	execTrap func(pc uint16) bool
	execLo   uint16
	execSpan uint16

	// AY sound chip (nil for 48K without AY)
	AY *AYChip
	// AY2 is the second TurboSound chip (nil unless EnableTurboSound was called)
	AY2 *AYChip
	// AY3 is the third chip (nil unless EnableTurboSoundN(3) was called)
	AY3 *AYChip

	// Covox DAC (nil if not enabled)
	Covox *Covox

	// Profiler (nil = disabled, zero overhead when nil)
	Profiler *Profiler

	// Real-time tape signal provider (nil if no tape or using trap loading)
	Tape *TapeSignalProvider

	// Absolute T-state counter (never resets, used for tape timing)
	absoluteTStates int64

	// T-state trap: one-shot callback when AbsoluteTStates >= target.
	// Used for T-state precise snapshot saving and breakpoints.
	tstateTrapTarget int64
	tstateTrapCB     func(actualTState int64)

	// WarnOnHalt: print warning to stderr when HALT executes with DI
	WarnOnHalt bool
	haltWarned bool // only warn once

	intPending bool // INT asserted by the ULA and not yet taken or timed out
	afterEI    bool // the previous instruction was EI
}

// New48K creates a 48K ZX Spectrum machine.
func New48K(romData []byte) (*Machine, error) {
	mode := Mode48K
	mem := NewMemory48K(mode)

	if romData != nil {
		if err := mem.LoadROM(0, romData); err != nil {
			return nil, fmt.Errorf("loading ROM: %w", err)
		}
	}

	kb := NewKeyboard()
	beep := NewBeeper(mode)
	ula := NewULA(mode, mem)
	hasContention := mode.ContentionPattern != nil
	ports := NewPorts(ula, mem, kb, beep, hasContention)

	cpu := NewRemogattoAdapter(mem, ports)

	// Wire T-state accessors
	getTstates := func() int { return cpu.Tstates() }
	addTstates := func(t int) { cpu.SetTstates(cpu.Tstates() + t) }
	mem.SetTstateAccessors(getTstates, addTstates)
	ports.SetTstateAccessors(getTstates, addTstates)

	// Covox DAC (mono, port $FB)
	covox := NewCovox(mode)
	ports.SetCovox(covox)

	m := &Machine{
		CPU:          cpu,
		Memory:       mem,
		ULA:          ula,
		Ports:        ports,
		Keyboard:     kb,
		Beeper:       beep,
		Covox:        covox,
		Mode:         mode,
		frameTStates: mode.TStatesPerFrame(),
	}

	cpu.Reset()
	ula.ClearFramebuffer()

	return m, nil
}

// NewPentagon128 creates a Pentagon 128K machine.
func NewPentagon128(rom0, rom1 []byte) (*Machine, error) {
	return newBankedMachine(rom0, rom1, false)
}

// NewScorpionMemory256 uses Scorpion 16-bank paging with existing Pentagon
// timing/peripherals. It does not emulate Scorpion ROM, disk hardware or turbo.
// Kept for compatibility; NewScorpion256 adds the Scorpion's frame timing.
func NewScorpionMemory256(rom0, rom1 []byte) (*Machine, error) {
	return newBankedMachine(rom0, rom1, true)
}

// NewScorpion256 is a Scorpion ZS 256: the 16-bank paging of
// NewScorpionMemory256 (ports $7FFD and $1FFD) with the Scorpion's own
// frame timing (ModeScorpion: 69888 T, 312 x 224, INT 36 T). It does not
// emulate the Scorpion ROMs, disk hardware or turbo.
func NewScorpion256(rom0, rom1 []byte) (*Machine, error) {
	return newBankedMachineMode(rom0, rom1, true, 128, ModeScorpion)
}

// NewPentagon creates a Pentagon with 128, 256, 512 or 1024 KB of RAM (see
// Memory.EnablePentagonMemory for the paging scheme).
func NewPentagon(rom0, rom1 []byte, kb int) (*Machine, error) {
	if kb == 128 {
		return NewPentagon128(rom0, rom1)
	}
	return newBankedMachineKB(rom0, rom1, false, kb)
}

func newBankedMachine(rom0, rom1 []byte, scorpionMemory bool) (*Machine, error) {
	return newBankedMachineKB(rom0, rom1, scorpionMemory, 128)
}

func newBankedMachineKB(rom0, rom1 []byte, scorpionMemory bool, ramKB int) (*Machine, error) {
	return newBankedMachineMode(rom0, rom1, scorpionMemory, ramKB, ModePentagon128)
}

func newBankedMachineMode(rom0, rom1 []byte, scorpionMemory bool, ramKB int, mode *VideoMode) (*Machine, error) {
	mem := NewMemory128K(mode)
	if scorpionMemory {
		mem.EnableScorpionPaging()
	}
	if ramKB != 128 {
		if err := mem.EnablePentagonMemory(ramKB); err != nil {
			return nil, err
		}
	}

	if rom0 != nil {
		if err := mem.LoadROM(0, rom0); err != nil {
			return nil, fmt.Errorf("loading ROM 0: %w", err)
		}
	}
	if rom1 != nil {
		if err := mem.LoadROM(1, rom1); err != nil {
			return nil, fmt.Errorf("loading ROM 1: %w", err)
		}
	}

	kb := NewKeyboard()
	beep := NewBeeper(mode)
	ula := NewULA(mode, mem)
	hasContention := mode.ContentionPattern != nil
	ports := NewPorts(ula, mem, kb, beep, hasContention)

	cpu := NewRemogattoAdapter(mem, ports)

	getTstates := func() int { return cpu.Tstates() }
	addTstates := func(t int) { cpu.SetTstates(cpu.Tstates() + t) }
	mem.SetTstateAccessors(getTstates, addTstates)
	ports.SetTstateAccessors(getTstates, addTstates)

	// AY-3-8912 sound chip for 128K
	ay := NewAYChip(false, float64(mode.CPUClockHz)/2, BeeperSampleRate)
	ports.SetAY(ay)

	// Covox DAC (mono, port $FB)
	covox := NewCovox(mode)
	ports.SetCovox(covox)

	m := &Machine{
		CPU:          cpu,
		Memory:       mem,
		ULA:          ula,
		Ports:        ports,
		Keyboard:     kb,
		Beeper:       beep,
		Covox:        covox,
		Mode:         mode,
		frameTStates: mode.TStatesPerFrame(),
		AY:           ay,
	}

	cpu.Reset()
	ula.ClearFramebuffer()

	return m, nil
}

// EnableTurboSound adds a second AY chip selected through port $FFFD
// (TurboSound: $FF selects chip 0, $FE chip 1). It returns an error on a
// machine without an AY (48K). Calling it twice keeps the existing chip.
func (m *Machine) EnableTurboSound() error {
	if m.AY == nil {
		return fmt.Errorf("TurboSound needs a machine with an AY")
	}
	if m.AY2 != nil {
		return nil
	}
	m.AY2 = NewAYChip(false, float64(m.Mode.CPUClockHz)/2, BeeperSampleRate)
	m.Ports.SetTurboSound(m.AY2)
	return nil
}

// EnableTurboSoundN fits n AY chips in all (1, 2 or 3). Three chips are
// selected the ZX Spectrum Next way (see Ports.SetTurboSound3).
func (m *Machine) EnableTurboSoundN(n int) error {
	if n < 1 || n > 3 {
		return fmt.Errorf("AY chips: %d (1, 2 or 3)", n)
	}
	if n == 1 {
		return nil
	}
	if err := m.EnableTurboSound(); err != nil {
		return err
	}
	if n == 3 && m.AY3 == nil {
		m.AY3 = NewAYChip(false, float64(m.Mode.CPUClockHz)/2, BeeperSampleRate)
		m.Ports.SetTurboSound3(m.AY3)
	}
	return nil
}

// RunFrame executes one complete frame (1/50th of a second).
// serviceInt offers the pending frame interrupt to the CPU. INT is a level
// held for Mode.IntT() T-states (32 unless the mode sets IntLength; the
// 128K's 36 is not distinguished), not an instant: a program that has interrupts
// disabled at the frame boundary but executes EI inside the window still
// takes the interrupt, and the instruction after EI always runs first.
func (m *Machine) serviceInt() {
	switch {
	case m.CPU.Tstates() >= m.Mode.IntT():
		m.intPending = false
	case m.CPU.IFF1() && !m.afterEI:
		m.CPU.Interrupt()
		m.intPending = false
	}
}

func (m *Machine) RunFrame() {
	if m.paused {
		return
	}

	// The ULA asserts INT at frame start; the CPU takes it in serviceInt
	m.intPending = true

	// Execute instructions until frame boundary
	prof := m.Profiler // local copy for hot loop
	for m.CPU.Tstates() < m.frameTStates {
		if m.intPending {
			m.serviceInt()
		}
		m.afterEI = m.Memory.ReadByteInternal(m.CPU.PC()) == 0xFB
		// Check PC traps before executing
		if m.pcTraps != nil {
			if trap, ok := m.pcTraps[m.CPU.PC()]; ok {
				trap()
				continue
			}
		}
		if m.execTrap != nil && m.CPU.PC()-m.execLo <= m.execSpan && m.execTrap(m.CPU.PC()) {
			m.ULA.StepTo(m.CPU.Tstates())
			continue
		}
		if prof != nil {
			pc := m.CPU.PC()
			prof.BeforeOpcode(pc, m.AbsoluteTStates())
			if pc >= 0xC000 {
				prof.OnExecPaged(pc, m.Memory.PageHi())
			}
		}
		m.CPU.DoOpcode()
		if prof != nil {
			prof.TrackSP(m.CPU.SP())
		}
		if m.WarnOnHalt && !m.haltWarned && m.CPU.Halted() && !m.CPU.IFF1() {
			fmt.Fprintf(os.Stderr, "WARNING: HALT with interrupts disabled at PC=$%04X (frame %d) — CPU is stuck\n",
				m.CPU.PC(), m.frameCount)
			m.haltWarned = true
		}
		m.ULA.StepTo(m.CPU.Tstates())

		// Check T-state trap (one-shot)
		if m.tstateTrapTarget > 0 && m.AbsoluteTStates() >= m.tstateTrapTarget {
			cb := m.tstateTrapCB
			m.tstateTrapTarget = 0
			m.tstateTrapCB = nil
			if cb != nil {
				cb(m.AbsoluteTStates())
			}
		}
	}

	// Track absolute T-states (for tape timing): add this frame's T-states
	m.absoluteTStates += int64(m.frameTStates)

	// Wrap T-states for next frame (overshoot carries forward)
	m.CPU.SetTstates(m.CPU.Tstates() - m.frameTStates)

	// Finalize frame
	m.ULA.EndFrame()
	m.Beeper.EndFrame()
	if m.AY != nil {
		m.AY.EndFrame()
	}
	if m.AY2 != nil {
		m.AY2.EndFrame()
	}
	if m.AY3 != nil {
		m.AY3.EndFrame()
	}
	if m.Covox != nil {
		m.Covox.EndFrame()
	}

	m.frameCount++
	if prof != nil {
		prof.OnFrameEnd(m.frameCount)
	}
}

// RunFrameFast executes one frame without per-T-state ULA rendering.
// Used in turbo mode — runs ~10-20x faster than RunFrame() by skipping
// the ULA StepTo loop. Renders the screen once at the end of the frame.
func (m *Machine) RunFrameFast() {
	if m.paused {
		return
	}

	m.intPending = true

	prof := m.Profiler
	for m.CPU.Tstates() < m.frameTStates {
		if m.intPending {
			m.serviceInt()
		}
		m.afterEI = m.Memory.ReadByteInternal(m.CPU.PC()) == 0xFB
		if m.pcTraps != nil {
			if trap, ok := m.pcTraps[m.CPU.PC()]; ok {
				trap()
				continue
			}
		}
		if m.execTrap != nil && m.CPU.PC()-m.execLo <= m.execSpan && m.execTrap(m.CPU.PC()) {
			continue
		}
		if prof != nil {
			pc := m.CPU.PC()
			prof.BeforeOpcode(pc, m.AbsoluteTStates())
			if pc >= 0xC000 {
				prof.OnExecPaged(pc, m.Memory.PageHi())
			}
		}
		m.CPU.DoOpcode()
		if prof != nil {
			prof.TrackSP(m.CPU.SP())
		}
		if m.WarnOnHalt && !m.haltWarned && m.CPU.Halted() && !m.CPU.IFF1() {
			fmt.Fprintf(os.Stderr, "WARNING: HALT with interrupts disabled at PC=$%04X (frame %d) — CPU is stuck\n",
				m.CPU.PC(), m.frameCount)
			m.haltWarned = true
		}
	}

	m.absoluteTStates += int64(m.frameTStates)
	m.CPU.SetTstates(m.CPU.Tstates() - m.frameTStates)

	// Render screen from VRAM at end of frame (non-incremental)
	m.ULA.RenderFullScreen()
	m.ULA.EndFrame()

	// Discard audio to keep buffers from overflowing
	m.Beeper.EndFrame()
	if m.AY != nil {
		m.AY.EndFrame()
	}
	if m.AY2 != nil {
		m.AY2.EndFrame()
	}
	if m.AY3 != nil {
		m.AY3.EndFrame()
	}
	if m.Covox != nil {
		m.Covox.EndFrame()
	}

	m.frameCount++
	if prof != nil {
		prof.OnFrameEnd(m.frameCount)
	}
}

// Reset resets the machine to initial state.
func (m *Machine) Reset() {
	m.CPU.Reset()
	m.Keyboard.Reset()
	m.Memory.ResetPaging()
	m.ULA.ClearFramebuffer()
	m.frameCount = 0
}

// LoadROMFile loads a ROM from a file path.
func (m *Machine) LoadROMFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading ROM file: %w", err)
	}
	return m.Memory.LoadROM(0, data)
}

// FrameCount returns the number of frames executed.
func (m *Machine) FrameCount() uint64 {
	return m.frameCount
}

// SetPaused pauses or unpauses emulation.
func (m *Machine) SetPaused(paused bool) {
	m.paused = paused
}

// IsPaused returns the pause state.
func (m *Machine) IsPaused() bool {
	return m.paused
}

// Framebuffer returns the current RGBA framebuffer.
func (m *Machine) Framebuffer() []byte {
	return m.ULA.Framebuffer()
}

// ScreenWidth returns the total display width in pixels.
func (m *Machine) ScreenWidth() int {
	return m.Mode.TotalPixelWidth
}

// ScreenHeight returns the total display height in pixels.
func (m *Machine) ScreenHeight() int {
	return m.Mode.TotalPixelHeight
}

// SetPCTrap registers a handler that fires when PC reaches the given address.
// Used for ROM traps (tape loading, disk I/O).
func (m *Machine) SetPCTrap(addr uint16, handler func()) {
	if m.pcTraps == nil {
		m.pcTraps = make(map[uint16]func())
	}
	m.pcTraps[addr] = handler
}

// HandlePCTrap dispatches an installed trap at the current PC. It returns
// true when the handler executed. Instruction-by-instruction harnesses must
// call this before CPU.DoOpcode, just as the frame runners do.
func (m *Machine) HandlePCTrap() bool {
	if trap, ok := m.pcTraps[m.CPU.PC()]; ok {
		trap()
		return true
	}
	if m.execTrap != nil && m.CPU.PC()-m.execLo <= m.execSpan {
		return m.execTrap(m.CPU.PC())
	}
	return false
}

// SetExecTrap installs the handler consulted before every instruction whose
// PC lies in [lo, hi] (after the PC traps). When the handler returns true it
// has dealt with that PC itself - changed registers and/or let T-states pass -
// and no opcode is executed; when it returns false the instruction runs as
// usual. The handler may call SetExecTrapRange to move its window, which is
// how a device that pages a ROM in on one address range and out on another
// keeps the per-instruction cost to a range compare while it is paged out.
// A nil handler removes the trap; an unused trap costs one nil check per
// instruction.
func (m *Machine) SetExecTrap(lo, hi uint16, handler func(pc uint16) bool) {
	m.execTrap = handler
	m.SetExecTrapRange(lo, hi)
}

// SetExecTrapRange changes the PC window of the installed exec trap.
func (m *Machine) SetExecTrapRange(lo, hi uint16) {
	m.execLo, m.execSpan = lo, hi-lo
}

// RemovePCTrap removes a PC trap.
func (m *Machine) RemovePCTrap(addr uint16) {
	if m.pcTraps != nil {
		delete(m.pcTraps, addr)
	}
}

// AbsoluteTStates returns the absolute T-state count since boot.
// Within a frame, adds the current frame-local T-states for sub-frame accuracy.
func (m *Machine) AbsoluteTStates() int64 {
	return m.absoluteTStates + int64(m.CPU.Tstates())
}

// SetTStateTrap sets a one-shot callback that fires when AbsoluteTStates >= target.
// The callback receives the actual T-state value at the point of firing.
// Pass target=0 to clear the trap.
func (m *Machine) SetTStateTrap(target int64, cb func(int64)) {
	m.tstateTrapTarget = target
	m.tstateTrapCB = cb
}

// SetProfiler installs a profiler for execution/memory/IO heatmaps and tracing.
// Pass nil to disable profiling.
func (m *Machine) SetProfiler(p *Profiler) {
	m.Profiler = p
	m.Memory.profiler = p
	m.Ports.profiler = p
}

// SetTape installs a real-time tape signal provider.
// Pass nil to remove the tape.
func (m *Machine) SetTape(tape *TapeSignalProvider) {
	m.Tape = tape
	m.Ports.SetTape(tape, m.AbsoluteTStatesFunc())
}

// AbsoluteTStatesFunc returns a function that computes the current
// absolute T-state count. Used by Ports for tape signal timing.
func (m *Machine) AbsoluteTStatesFunc() func() int64 {
	return func() int64 {
		return m.absoluteTStates + int64(m.CPU.Tstates())
	}
}

// PlayTape starts real-time tape playback from the current T-state.
func (m *Machine) PlayTape() {
	if m.Tape != nil {
		m.Tape.Play(m.AbsoluteTStates())
	}
}

// StopTape stops real-time tape playback.
func (m *Machine) StopTape() {
	if m.Tape != nil {
		m.Tape.Stop()
	}
}

// RunRZXFrame executes one frame using RZX recorded input.
// inValues are the port read values for this frame (from rzx.Frame.INValues).
// For repeat frames (INCount == 0xFFFF), pass the previous frame's INValues.
func (m *Machine) RunRZXFrame(inValues []byte) {
	m.Ports.SetRZXFrame(inValues)
	m.RunFrame()
	m.Ports.SetRZXFrame(nil) // disable after frame
}

// RunRZXFrameFast is like RunRZXFrame but skips per-T-state ULA rendering.
func (m *Machine) RunRZXFrameFast(inValues []byte) {
	m.Ports.SetRZXFrame(inValues)
	m.RunFrameFast()
	m.Ports.SetRZXFrame(nil)
}

// ReadVRAM returns a copy of the current screen memory (6912 bytes:
// 6144 bitmap + 768 attributes). Compatible with .scr file format.
func (m *Machine) ReadVRAM() []byte {
	scr := make([]byte, 6912)
	for i := range scr {
		scr[i] = m.Memory.ReadScreen(uint16(i))
	}
	return scr
}
