package nextzx

// Snapshot directory (mzx --model next --snap N): a plain dump of the RAM,
// the Next registers and the CPU, for inspection and diffing.
//
//	ram.bin       NumPages x 8 KB pages (1835008 bytes); page p at offset p*8192
//	nextregs.bin  256 bytes: the last value written to each Next register
//	state.json    {"format": "mzx-next-snap/1", "frames": ..., "cpu": {...},
//	              "mmu": [8 pages], "port_7ffd": ..., "port_123b": ...,
//	              "border": ...}
//
// frames is the number of frames run (N+1 for a dump at the end of frame N,
// frames counted from 0). The cpu object holds af, bc, de, hl, af_, bc_,
// de_, hl_ (the alternate set), ix, iy, sp, pc as 16-bit numbers, i, r, iff1, iff2, im as bytes,
// halted, and tstates (the CPU T-state counter relative to the next frame
// start). All numbers are decimal JSON numbers. The ROM, palettes, copper,
// sprites and sound state are not part of the dump.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// SnapshotFormat is the "format" value of state.json.
const SnapshotFormat = "mzx-next-snap/1"

// SnapCPU is the CPU part of state.json.
type SnapCPU struct {
	AF      uint16 `json:"af"`
	BC      uint16 `json:"bc"`
	DE      uint16 `json:"de"`
	HL      uint16 `json:"hl"`
	AF_     uint16 `json:"af_"`
	BC_     uint16 `json:"bc_"`
	DE_     uint16 `json:"de_"`
	HL_     uint16 `json:"hl_"`
	IX      uint16 `json:"ix"`
	IY      uint16 `json:"iy"`
	SP      uint16 `json:"sp"`
	PC      uint16 `json:"pc"`
	I       byte   `json:"i"`
	R       byte   `json:"r"`
	IFF1    byte   `json:"iff1"`
	IFF2    byte   `json:"iff2"`
	IM      byte   `json:"im"`
	Halted  bool   `json:"halted"`
	Tstates int    `json:"tstates"`
}

// SnapState is state.json.
type SnapState struct {
	Format   string  `json:"format"`
	Frames   uint64  `json:"frames"`
	CPU      SnapCPU `json:"cpu"`
	MMU      [8]byte `json:"mmu"`
	Port7FFD byte    `json:"port_7ffd"`
	Port123B byte    `json:"port_123b"`
	Border   byte    `json:"border"`
}

// Snapshot is a loaded snapshot directory.
type Snapshot struct {
	State    SnapState
	RAM      []byte // NumPages * PageSize
	NextRegs [256]byte
}

func w16(h, l byte) uint16 { return uint16(h)<<8 | uint16(l) }

// SnapshotState returns the machine's state.json contents.
func (m *Machine) SnapshotState() SnapState {
	c := m.CPU
	return SnapState{
		Format: SnapshotFormat,
		Frames: m.frames,
		CPU: SnapCPU{
			AF: w16(c.A, c.F), BC: c.BC(), DE: c.DE(), HL: c.HL(),
			AF_: w16(c.A_, c.F_), BC_: w16(c.B_, c.C_), DE_: w16(c.D_, c.E_), HL_: w16(c.H_, c.L_),
			IX: c.IX(), IY: c.IY(), SP: c.SP(), PC: c.PC(),
			I: c.I, R: c.R7&0x80 | byte(c.R&0x7F),
			IFF1: c.IFF1, IFF2: c.IFF2, IM: c.IM, Halted: c.Halted, Tstates: c.Tstates,
		},
		MMU:      m.slot,
		Port7FFD: m.p7ffd,
		Port123B: m.l2Port,
		Border:   m.border,
	}
}

// WriteSnapshot writes the snapshot directory dir (created if needed).
func (m *Machine) WriteSnapshot(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	ram := make([]byte, 0, NumPages*PageSize)
	for p := range m.pages {
		ram = append(ram, m.pages[p][:]...)
	}
	if err := os.WriteFile(filepath.Join(dir, "ram.bin"), ram, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "nextregs.bin"), m.Regs[:], 0o644); err != nil {
		return err
	}
	js, err := json.MarshalIndent(m.SnapshotState(), "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "state.json"), append(js, '\n'), 0o644)
}

// ReadSnapshot loads a snapshot directory written by WriteSnapshot.
func ReadSnapshot(dir string) (*Snapshot, error) {
	s := &Snapshot{}
	js, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(js, &s.State); err != nil {
		return nil, fmt.Errorf("state.json: %w", err)
	}
	if s.State.Format != SnapshotFormat {
		return nil, fmt.Errorf("state.json: format %q, want %q", s.State.Format, SnapshotFormat)
	}
	if s.RAM, err = os.ReadFile(filepath.Join(dir, "ram.bin")); err != nil {
		return nil, err
	}
	if len(s.RAM) != NumPages*PageSize {
		return nil, fmt.Errorf("ram.bin: %d bytes, want %d", len(s.RAM), NumPages*PageSize)
	}
	regs, err := os.ReadFile(filepath.Join(dir, "nextregs.bin"))
	if err != nil {
		return nil, err
	}
	if len(regs) != 256 {
		return nil, fmt.Errorf("nextregs.bin: %d bytes, want 256", len(regs))
	}
	copy(s.NextRegs[:], regs)
	return s, nil
}

// RestoreSnapshot puts the dumped state back: RAM, the register values (as
// stored, without replaying their side effects), MMU, ports $7FFD/$123B, the
// border and the CPU. The parts the dump does not hold keep their values.
func (m *Machine) RestoreSnapshot(s *Snapshot) {
	for p := range m.pages {
		copy(m.pages[p][:], s.RAM[p*PageSize:])
	}
	m.Regs = s.NextRegs
	st := s.State
	m.frames = st.Frames
	m.slot, m.p7ffd, m.l2Port, m.border = st.MMU, st.Port7FFD, st.Port123B, st.Border
	c, r := m.CPU, st.CPU
	c.A, c.F = byte(r.AF>>8), byte(r.AF)
	c.SetBC(r.BC)
	c.SetDE(r.DE)
	c.SetHL(r.HL)
	c.A_, c.F_ = byte(r.AF_>>8), byte(r.AF_)
	c.SetBC_(r.BC_)
	c.SetDE_(r.DE_)
	c.SetHL_(r.HL_)
	c.SetIX(r.IX)
	c.SetIY(r.IY)
	c.SetSP(r.SP)
	c.SetPC(r.PC)
	c.I, c.R7, c.R = r.I, r.R&0x80, uint16(r.R&0x7F)
	c.IFF1, c.IFF2, c.IM, c.Halted, c.Tstates = r.IFF1, r.IFF2, r.IM, r.Halted, r.Tstates
	m.frameT, m.frameSpd = m.FrameT(), m.Speed()
}
