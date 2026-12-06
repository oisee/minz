package wcet

// Encodings the cost report refuses.
//
// Timing comes from the shared table (pkg/z80timing) through Decode; both
// TestTableMatchesEmulator there and TestExactTimingMatchesEmulator here check
// every opcode of every prefix against the FUSE-tested emulator. What the
// table cannot express is control flow: Decode classifies branches by their
// first byte, so a DD/FD prefix on an instruction that does not use IX/IY
// but transfers control (or on another prefix) would hide the transfer. The
// assembler never emits these; the analysis refuses them.

// supportedEncoding reports false for those refused encodings.
func supportedEncoding(b []byte) bool {
	if len(b) < 2 || (b[0] != 0xdd && b[0] != 0xfd) {
		return true
	}
	switch op := b[1]; op {
	case 0x10, 0x18, 0x20, 0x28, 0x30, 0x38, 0xc3, 0xcd, 0xc9, 0xdd, 0xfd, 0xed:
		return false
	default:
		return op&0xc7 != 0xc0 && op&0xc7 != 0xc2 && op&0xc7 != 0xc4 && op&0xc7 != 0xc7
	}
}
