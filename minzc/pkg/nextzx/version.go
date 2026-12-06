package nextzx

// The machine identification and core version registers.
//
// The values are those of the official core at commit b047011d
// (zxnext_top_issue5.vhd generics g_machine_id X"0A", g_version X"32" =
// 3.02, g_sub_version X"03" = .03, g_board_issue X"3"), read back through
// zxnext.vhd's NextReg read multiplexer: $00 g_machine_id, $01 g_version,
// $0E g_sub_version, $0F "0000" & g_board_issue. nextreg.txt: machine ID
// $0A = ZX Spectrum Next; board ID 3 = issue 5 (XC7A35T). The registers are
// read-only: a write does not change what they read.
// UNVERIFIED: whether 3.02.03 was published as a release build; it is the
// version the reference source carries.
const (
	CoreMachineID  = 0x0A // NextReg $00: ZX Spectrum Next
	CoreVersion    = 0x32 // NextReg $01: major 3, minor 2
	CoreSubVersion = 0x03 // NextReg $0E: sub-minor 3
	CoreBoardID    = 0x03 // NextReg $0F: issue 5 board
)

// versionRead returns the read value of the read-only identification
// registers, or ok false for any other register.
func versionRead(r byte) (byte, bool) {
	switch r {
	case 0x00:
		return CoreMachineID, true
	case 0x01:
		return CoreVersion, true
	case 0x0E:
		return CoreSubVersion, true
	case 0x0F:
		return CoreBoardID, true
	}
	return 0, false
}
