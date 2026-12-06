package wcet

import "bytes"

// Helper is a runtime routine whose exact cost range was established by
// exhaustive emulation over its whole input domain. Recognition is by the
// complete encoded body, independent of the symbol name: a changed byte
// (opcode, operand or branch offset) no longer matches and the routine is
// analysed, or refused, like any other code.
type Helper struct {
	Name string
	Body []byte
	// Min and Max are the T-states from the first instruction up to and
	// including the final RET, over every input.
	Min, Max int
}

// byteMultiply is the add-and-shift A*B leaf emitted as __mul8. D starts at
// eight and is decremented exactly once per bit; only B's bits affect
// timing. All-zero B gives the minimum and all-ones B the maximum:
//
//	min = 14 + 8*(8+12+4+4+12) - 5 + 4 + 10 = 343
//	max = 14 + 8*(8+7+20+4+4+12) - 5 + 4 + 10 = 463
//
// TestByteMultiplyHelperExhaustive checks both against the emulator for all
// 65536 (A, B) inputs.
var byteMultiply = Helper{
	Name: "__mul8",
	Body: []byte{0x0e, 0, 0x16, 8, 0xcb, 0x38, 0x30, 5,
		0x5f, 0x79, 0x83, 0x4f, 0x7b, 0x87, 0x15, 0x20, 0xf3, 0x79, 0xc9},
	Min: 14 + 8*(8+12+4+4+12) - 5 + 4 + 10,
	Max: 14 + 8*(8+7+20+4+4+12) - 5 + 4 + 10,
}

// CheckedHelpers lists the helpers with exhaustively established bounds.
var CheckedHelpers = []Helper{byteMultiply}

// MatchHelper returns the checked helper whose body is encoded at target in
// an image that starts at origin.
func MatchHelper(binary []byte, origin, target int) (Helper, bool) {
	offset := target - origin
	for _, h := range CheckedHelpers {
		if offset >= 0 && offset+len(h.Body) <= len(binary) && bytes.Equal(binary[offset:offset+len(h.Body)], h.Body) {
			return h, true
		}
	}
	return Helper{}, false
}

// ByteMultiplyCost returns the worst-case cost of the byte multiply leaf at
// target, the figure the static variant scorer charges for a CALL to it.
func ByteMultiplyCost(binary []byte, origin, target int) (int, bool) {
	offset := target - origin
	h := byteMultiply
	if offset < 0 || offset+len(h.Body) > len(binary) || !bytes.Equal(binary[offset:offset+len(h.Body)], h.Body) {
		return 0, false
	}
	return h.Max, true
}
