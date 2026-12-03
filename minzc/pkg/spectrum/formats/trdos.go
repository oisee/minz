package formats

import (
	"fmt"
	"os"

	"github.com/minz/minzc/pkg/spectrum"
	"github.com/minz/minzc/pkg/spectrum/trdos"
)

// TR-DOS high-level emulation on a spectrum.Machine.
//
// InstallTRDOS attaches pkg/spectrum/trdos to a machine: the disk is the
// TRDFile's own image (so write-back keeps working), and the DOS entry points
// are served by an exec trap that is only consulted while the PC is in
// #3D00-#3DFF (paged out) or anywhere (paged in, until the PC leaves the ROM).
// No TR-DOS ROM is involved.
//
// This is the path for real disk images.  InstallTRDTraps further down in
// trd.go is the older sector API used by native MinZ programs; it keeps its
// own coordinates and error convention.

// TRDOSOptions configures InstallTRDOS.
type TRDOSOptions struct {
	// HonestTiming makes the DOS disk functions take the time a drive needs
	// (seek, rotation, sector transfer) with interrupts held off.  Otherwise
	// each call costs a token 1000 T-states.  Programs that drive the
	// controller themselves through ROM routines always get real timing.
	HonestTiming bool
	// Log, when set, receives one line per DOS call.
	Log func(string)
	// OnStop, when set, replaces the default report on stderr when a program
	// asks for something the emulation does not cover.
	OnStop func(reason string)
}

// trdosBootFrames is how long the 48K ROM is given to initialise before the
// TR-DOS memory layout is installed.
const trdosBootFrames = 120

// LoadDiskImage reads a .trd or .scl file (told apart by content) into a
// TRDFile with the standard TRD layout: logical track = cylinder*2 + side.
// An SCL container is unpacked onto a blank disk the way TR-DOS would write
// the files, from track 1 on.
func LoadDiskImage(path string) (*TRDFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading disk image: %w", err)
	}
	return DiskImageFromBytes(data, path)
}

// DiskImageFromBytes is LoadDiskImage for data already in memory.
func DiskImageFromBytes(data []byte, path string) (*TRDFile, error) {
	d, err := trdos.FromBytes(data)
	if err != nil {
		return nil, err
	}
	t := &TRDFile{Path: path}
	copy(t.Data[:], d.Data)
	return t, nil
}

// trdosHost adapts spectrum.Machine to trdos.Host.
type trdosHost struct{ m *spectrum.Machine }

func (h trdosHost) PC() uint16         { return h.m.CPU.PC() }
func (h trdosHost) SetPC(v uint16)     { h.m.CPU.SetPC(v) }
func (h trdosHost) SP() uint16         { return h.m.CPU.SP() }
func (h trdosHost) SetSP(v uint16)     { h.m.CPU.SetSP(v) }
func (h trdosHost) AF() uint16         { return h.m.CPU.AF() }
func (h trdosHost) SetAF(v uint16)     { h.m.CPU.SetAF(v) }
func (h trdosHost) BC() uint16         { return h.m.CPU.BC() }
func (h trdosHost) SetBC(v uint16)     { h.m.CPU.SetBC(v) }
func (h trdosHost) DE() uint16         { return h.m.CPU.DE() }
func (h trdosHost) SetDE(v uint16)     { h.m.CPU.SetDE(v) }
func (h trdosHost) HL() uint16         { return h.m.CPU.HL() }
func (h trdosHost) SetHL(v uint16)     { h.m.CPU.SetHL(v) }
func (h trdosHost) SetIY(v uint16)     { h.m.CPU.SetIY(v) }
func (h trdosHost) IFF1() bool         { return h.m.CPU.IFF1() }
func (h trdosHost) SetIFF(v bool)      { h.m.CPU.SetIFF1(v); h.m.CPU.SetIFF2(v) }
func (h trdosHost) Peek(a uint16) byte { return h.m.Memory.ReadByteInternal(a) }
func (h trdosHost) Poke(a uint16, v byte) {
	if a >= 0x4000 {
		h.m.Memory.WriteByteInternal(a, v)
	}
}
func (h trdosHost) T() int                   { return h.m.CPU.Tstates() }
func (h trdosHost) FrameT() int              { return h.m.Mode.TStatesPerFrame() }
func (h trdosHost) AddT(n int)               { h.m.CPU.SetTstates(h.m.CPU.Tstates() + n) }
func (h trdosHost) Now() int64               { return h.m.AbsoluteTStates() }
func (h trdosHost) PortOut(a uint16, v byte) { h.m.Ports.WritePort(a, v) }
func (h trdosHost) PortIn(a uint16) byte     { return h.m.Ports.ReadPort(a) }

// BasicROM: the interface only pages its ROM in while the 48K BASIC ROM is
// the one mapped at 0 (always on a 48K machine, bit 4 of #7FFD on a 128K).
func (h trdosHost) BasicROM() bool {
	return h.m.Memory.Is48K() || h.m.Memory.PagingState()&0x10 != 0
}

// InstallTRDOS attaches the TR-DOS emulation to m with trd in drive A and
// returns it.  It does not touch BASIC memory: call BootTRDOS for a machine
// that should start from the disk, or use the returned emulation directly
// when the program comes from elsewhere (a snapshot that calls #3D13).
//
// With trd.Writeback set, every completed change to the image is published
// with trd.Flush; a failed flush restores the image and is reported to the
// program as a disk error (trd.LastWriteError keeps the cause).
func InstallTRDOS(m *spectrum.Machine, trd *TRDFile, opt TRDOSOptions) *trdos.HLE {
	disk := &trdos.Disk{Data: trd.Data[:]}
	dos := trdos.New(trdosHost{m}, disk)
	dos.Honest = opt.HonestTiming
	dos.Log = opt.Log
	dos.OnStop = opt.OnStop
	if dos.OnStop == nil {
		dos.OnStop = func(reason string) {
			fmt.Fprintf(os.Stderr, "TR-DOS emulation stopped: %s\n", reason)
		}
	}

	var published *[TRDDiskSize]byte // last image known to be on the host
	disk.Commit = func() error {
		if !trd.Writeback {
			return nil
		}
		if published == nil {
			return fmt.Errorf("TRD writeback was enabled after the disk was attached")
		}
		trd.LastWriteError = trd.Flush()
		if trd.LastWriteError != nil {
			trd.Data = *published
			return trd.LastWriteError
		}
		*published = trd.Data
		return nil
	}
	if trd.Writeback {
		published = new([TRDDiskSize]byte)
		*published = trd.Data
	}

	paged := false
	m.SetExecTrap(0x3D00, 0x3DFF, func(pc uint16) bool {
		handled := dos.PreExec(pc)
		if dos.Paged != paged {
			paged = dos.Paged
			if paged {
				m.SetExecTrapRange(0x0000, 0xFFFF)
			} else {
				m.SetExecTrapRange(0x3D00, 0x3DFF)
			}
		}
		return handled
	})
	return dos
}

// StartTRDOS prepares a freshly created machine for TR-DOS programs without
// starting one: the 48K ROM initialises, the emulation is attached and BASIC
// gets the TR-DOS memory layout (112 bytes of DOS variables, PROG at #5D3B).
func StartTRDOS(m *spectrum.Machine, trd *TRDFile, opt TRDOSOptions) (*trdos.HLE, error) {
	if !m.Memory.Is48K() {
		m.Memory.SetPagingForce(0x10) // TR-DOS runs under the 48K BASIC ROM
	}
	for i := 0; i < trdosBootFrames; i++ {
		m.RunFrameFast()
	}
	dos := InstallTRDOS(m, trd, opt)
	if !dos.InitSystem() {
		return dos, fmt.Errorf("the ROM did not reach the 48K BASIC start-up state (TR-DOS needs the 48K BASIC ROM)")
	}
	return dos, nil
}

// BootTRDOS starts m from the disk the way a machine with a Beta Disk
// interface does after reset with a disk in drive A: StartTRDOS, then
// RUN "boot" - the BASIC file is loaded and the real 48K interpreter runs it,
// with every disk request it makes served by the emulation.  A disk without
// "boot" starts its first BASIC file.  A non-empty run names another BASIC
// file to RUN instead.  The machine must be freshly created.
func BootTRDOS(m *spectrum.Machine, trd *TRDFile, run string, opt TRDOSOptions) (*trdos.HLE, error) {
	dos, err := StartTRDOS(m, trd, opt)
	if err != nil {
		return dos, err
	}
	if run == "" {
		return dos, dos.Boot()
	}
	e, ok := dos.Disk.FindName(run, 'B')
	if !ok {
		return dos, fmt.Errorf("no BASIC file %q on the disk", run)
	}
	dos.RunBasic(dos.LoadBasic(e))
	return dos, nil
}

// LoadTRDOSCode copies a file's bytes from the disk into RAM at addr (the
// catalogue address when addr is 0) and returns the address and length used.
func LoadTRDOSCode(m *spectrum.Machine, dos *trdos.HLE, name string, typ byte, addr uint16) (uint16, int, error) {
	e, ok := dos.Disk.FindName(name, typ)
	if !ok {
		return 0, 0, fmt.Errorf("file not found on disk: %s.%c", name, typ)
	}
	if addr == 0 {
		addr = e.Start
	}
	data := dos.Disk.FileData(e)
	n := int(e.Length)
	if n > len(data) {
		n = len(data)
	}
	for i := 0; i < n; i++ {
		if a := int(addr) + i; a >= 0x4000 && a <= 0xFFFF {
			m.Memory.WriteByteInternal(uint16(a), data[i])
		}
	}
	return addr, n, nil
}
