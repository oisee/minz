package nextzx

import "fmt"

// The machine identification and core version registers.
//
// The values are those of the official core at commit b047011d
// (zxnext_top_issue5.vhd generics g_machine_id X"0A", g_version X"32" =
// 3.02, g_sub_version X"03" = .03, g_board_issue X"3"), read back through
// zxnext.vhd's NextReg read multiplexer: $00 g_machine_id, $01 g_version,
// $0E g_sub_version, $0F "0000" & g_board_issue. nextreg.txt: machine ID
// $0A = ZX Spectrum Next; board ID 3 = issue 5 (XC7A35T). The registers are
// read-only: a write does not change what they read.
// It is the newest version in the core's source repository ("Bump core
// number to 3.02.03", 2025-10-13); the NextZXOS distribution's CHANGELOG
// (26.11) lists a core 3.03.00 whose source is not in that repository, so
// the model keeps the version whose behaviour it follows. Programs that
// demand a newer core can be given one with SetCoreVersion (mzx
// --core-version); that changes only what $01 and $0E read.
const (
	CoreMachineID  = 0x0A // NextReg $00: ZX Spectrum Next
	CoreVersion    = 0x32 // NextReg $01: major 3, minor 2
	CoreSubVersion = 0x03 // NextReg $0E: sub-minor 3
	CoreBoardID    = 0x03 // NextReg $0F: issue 5 board
)

// SetCoreVersion sets what NextRegs $01 and $0E read, from "MAJOR.MINOR.SUB"
// (for example "3.03.00"): major and minor 0-15, sub-minor 0-255.
func (m *Machine) SetCoreVersion(v string) error {
	var major, minor, sub int
	if n, err := fmt.Sscanf(v, "%d.%d.%d", &major, &minor, &sub); n != 3 || err != nil ||
		major < 0 || major > 15 || minor < 0 || minor > 15 || sub < 0 || sub > 255 {
		return fmt.Errorf("core version %q: want MAJOR.MINOR.SUB, e.g. 3.02.03", v)
	}
	m.coreVer = [2]byte{byte(major<<4 | minor), byte(sub)}
	return nil
}

// versionRead returns the read value of the read-only identification
// registers, or ok false for any other register.
func (m *Machine) versionRead(r byte) (byte, bool) {
	switch r {
	case 0x00:
		return CoreMachineID, true
	case 0x01:
		return m.coreVer[0], true
	case 0x0E:
		return m.coreVer[1], true
	case 0x0F:
		return CoreBoardID, true
	}
	return 0, false
}
