package wcet

import (
	"testing"

	"github.com/minz/minzc/pkg/emulator"
)

// TestExactTimingMatchesEmulator runs every opcode of every prefix (operands
// zero) on the FUSE-tested emulator in two machine states and requires the
// cost report's timing to match: unconditional instructions exactly, both
// arms of conditional ones, the repeating and final iteration of block
// repeats, and DJNZ with B = 1 and B = 2. Refused encodings are skipped.
func TestExactTimingMatchesEmulator(t *testing.T) {
	type enc struct{ code []byte }
	var all []enc
	for op := 0; op < 256; op++ {
		switch op {
		case 0xcb, 0xed, 0xdd, 0xfd, 0x76:
			continue
		}
		all = append(all, enc{[]byte{byte(op)}})
	}
	for _, prefix := range []byte{0xcb, 0xed, 0xdd, 0xfd} {
		for op := 0; op < 256; op++ {
			if (prefix == 0xdd || prefix == 0xfd) && op == 0xcb {
				continue
			}
			all = append(all, enc{[]byte{prefix, byte(op)}})
		}
	}
	for _, prefix := range []byte{0xdd, 0xfd} {
		for op := 0; op < 256; op++ {
			all = append(all, enc{[]byte{prefix, 0xcb, 0, byte(op)}})
		}
	}
	checked := 0
	for _, e := range all {
		// Full instruction bytes: opcode plus zero operands up to 4 bytes;
		// Decode only reads the bytes it needs for its classification.
		code := append([]byte{}, e.code...)
		for len(code) < 4 {
			code = append(code, 0)
		}
		length := len(e.code)
		switch {
		case len(e.code) == 1 && (code[0] == 0xc3 || code[0]&0xc7 == 0xc2 || code[0] == 0xcd || code[0]&0xc7 == 0xc4):
			length = 3
		case len(e.code) == 1 && (code[0] == 0x18 || code[0] == 0x10 || code[0]&0xe7 == 0x20):
			length = 2
		case len(e.code) == 4:
			length = 4
		}
		mnemonic := ""
		switch {
		case len(e.code) == 1 && code[0]&0xc7 == 0xc4:
			mnemonic = "CALL"
		case len(e.code) == 1 && code[0]&0xc7 == 0xc7:
			mnemonic = "RST"
		case len(e.code) == 2 && e.code[0] == 0xed && e.code[1]&0xf4 == 0xb0:
			mnemonic = "LDIR"
		}
		in, err := Decode(0x8000, code[:length], mnemonic, false)
		if err != nil {
			continue // unknown to the shared table: Build refuses the program
		}
		in, ok := exactTiming(in, code[:length], false)
		if !ok {
			continue
		}
		for state := 0; state < 2; state++ {
			z := emulator.NewRemogattoZ80()
			mem := z.Memory()
			copy(mem[0x8000:], code)
			f, bc := byte(0x00), uint16(0x0101)
			if state == 1 {
				f, bc = 0xff, 0x0202
			}
			if in.Kind == BlockRepeat && code[1]&3 < 2 { // LDIR/CPIR families count BC, not B
				bc = uint16(state + 1)
			}
			z.SetRegisters(emulator.Registers{A: 0x55, F: f, PC: 0x8000, SP: 0xeffe, BC: bc, HL: 0x9000, DE: 0x9100, IX: 0x9200, IY: 0x9300})
			got := z.Step()
			want := map[int]bool{in.Taken: true, in.NotTaken: true}
			if in.Kind == BlockRepeat {
				want = map[int]bool{in.NotTaken: state == 0, in.Taken: state == 1}
				if !want[got] {
					t.Errorf("% x state %d: emulator %d, model repeat %d final %d", code[:length], state, got, in.Taken, in.NotTaken)
				}
				continue
			}
			if !want[got] {
				t.Errorf("% x state %d: emulator %d, model %d/%d", code[:length], state, got, in.Taken, in.NotTaken)
			}
		}
		checked++
	}
	if checked < 1200 {
		t.Fatalf("only %d encodings checked", checked)
	}
}
