package wcet

import "github.com/minz/minzc/pkg/z80n"

// Exact timing for the cost report.
//
// The shared table (pkg/z80timing) feeds the register allocator and the
// variant scorer, whose decisions are frozen by output gates; a few of its
// entries are wrong (LD (HL),A, SBC A,n, LD (IX+d),A, the ED forms of
// LD (nn),rr, RETN aliases, RRD/RLD, CPIR and friends, IM n and the unused ED
// opcodes). Correcting them changes code generation, so it is left to its
// own change. The cost report must not under-count, so it applies the
// corrections below on top of the shared decoder. TestExactTimingMatchesEmulator
// checks every opcode of every prefix against the FUSE-tested emulator.

// exactTiming corrects in (decoded from b by Decode). It reports false for
// encodings the analysis refuses: a DD/FD prefix on an instruction that does
// not use IX/IY but transfers control or is itself a prefix (the assembler
// never emits these; Decode would not see their control transfer).
func exactTiming(in Instr, b []byte, nextExt bool) (Instr, bool) {
	prefix, op := byte(0), b[0]
	if op == 0xcb || op == 0xed || op == 0xdd || op == 0xfd {
		prefix, op = op, b[1]
	}
	set := func(t int) { in.Taken, in.NotTaken = t, t }
	switch prefix {
	case 0:
		switch op {
		case 0x77, 0xde: // LD (HL),A; SBC A,n
			set(7)
		}
	case 0xed:
		if nextExt && lookupExt(op) {
			return in, true
		}
		switch op {
		case 0x43, 0x4b, 0x53, 0x5b, 0x63, 0x6b, 0x73, 0x7b: // LD (nn),rr / LD rr,(nn)
			set(20)
		case 0x55, 0x5d, 0x65, 0x6d, 0x75, 0x7d: // RETN aliases
			set(14)
		case 0x67, 0x6f: // RRD, RLD
			set(18)
		case 0xb1, 0xb2, 0xb3, 0xb9, 0xba, 0xbb: // CPIR, INIR, OTIR, CPDR, INDR, OTDR
			in.Taken, in.NotTaken = 21, 16
		default:
			if in.Taken == 4 { // the table's default: IM n and unused ED opcodes take 8
				set(8)
			}
		}
	case 0xdd, 0xfd:
		switch op {
		case 0x77: // LD (IX+d),A
			set(19)
		case 0x10, 0x18, 0x20, 0x28, 0x30, 0x38, 0xc3, 0xcd, 0xc9, 0xdd, 0xfd, 0xed, 0xde:
			return in, false
		default:
			if op&0xc7 == 0xc0 || op&0xc7 == 0xc2 || op&0xc7 == 0xc4 || op&0xc7 == 0xc7 {
				return in, false
			}
		}
	}
	return in, true
}

func lookupExt(op byte) bool { return z80n.Lookup(op) != nil }
