package main

import (
	"fmt"

	"github.com/minz/minzc/pkg/spectrum"
	"github.com/minz/minzc/pkg/spectrum/formats"
)

// Disk image handling shared by the graphical and the headless build.
//
// Two ways of serving a disk exist:
//
//	trdos   TR-DOS high-level emulation (pkg/spectrum/trdos): real disks
//	        boot with RUN "boot" and get the DOS call contracts and a
//	        WD1793 model.  No TR-DOS ROM is needed.
//	sector  the older sector API at $3D13 that native MinZ programs
//	        (stdlib/zx) are written against, with its own coordinates.
const (
	trdAPIHelp    = "Disk API: trdos (TR-DOS emulation, boots real disks), sector (legacy $3D13 sector API for native programs), auto (sector when --snapshot/--run/--load/--demo supplies the program, else trdos)"
	trdTimingHelp = "TR-DOS disk function timing: instant, or honest (seek + rotation time, interrupts held off)"
)

// resolveTRDAPI turns the --trd-api value into "trdos" or "sector".
// autoSector is what "auto" means when it does not mean trdos.
func resolveTRDAPI(v string, autoSector bool) (string, error) {
	switch v {
	case "trdos", "sector":
		return v, nil
	case "auto", "":
		if autoSector {
			return "sector", nil
		}
		return "trdos", nil
	}
	return "", fmt.Errorf("--trd-api: %q (trdos, sector or auto)", v)
}

func parseTRDTiming(v string) (honest bool, err error) {
	switch v {
	case "instant", "":
		return false, nil
	case "honest":
		return true, nil
	}
	return false, fmt.Errorf("--trd-timing: %q (instant or honest)", v)
}

// startTRDOSDisk serves trd through the TR-DOS emulation.  With attachOnly
// the program comes from elsewhere (a snapshot or loaded binary) and only the
// DOS entry points are installed; otherwise the machine boots from the disk:
// RUN "boot", or RUN of the BASIC file named by run.
func startTRDOSDisk(m *spectrum.Machine, trd *formats.TRDFile, attachOnly bool, run string, honest, verbose bool) error {
	opt := formats.TRDOSOptions{HonestTiming: honest}
	if verbose {
		opt.Log = func(s string) { fmt.Printf("[TRDOS] %s\n", s) }
	}
	if attachOnly {
		formats.InstallTRDOS(m, trd, opt)
		return nil
	}
	_, err := formats.BootTRDOS(m, trd, run, opt)
	return err
}

// loadTRDOSCode serves trd through the TR-DOS emulation without starting a
// program from it and copies one file into RAM (addr 0: its own address).
func loadTRDOSCode(m *spectrum.Machine, trd *formats.TRDFile, attachOnly bool, name string, typ byte, addr uint16, honest bool) (uint16, int, error) {
	opt := formats.TRDOSOptions{HonestTiming: honest}
	if attachOnly {
		return formats.LoadTRDOSCode(m, formats.InstallTRDOS(m, trd, opt), name, typ, addr)
	}
	dos, err := formats.StartTRDOS(m, trd, opt)
	if err != nil {
		return 0, 0, err
	}
	return formats.LoadTRDOSCode(m, dos, name, typ, addr)
}
