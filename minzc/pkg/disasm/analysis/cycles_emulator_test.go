package analysis_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/disasm"
	"github.com/minz/minzc/pkg/disasm/analysis"
	"github.com/minz/minzc/pkg/emulator"
)

// TestCyclesMatchEmulator runs every opcode of every prefix (unprefixed, CB,
// ED, DD, FD, DDCB, FDCB; operands zero) that the disassembler decodes as one
// instruction on the FUSE-tested emulator in two machine states and requires
// Cycles (mzd --cycles) to give exactly the costs observed:
// both arms of conditional instructions (flags clear / flags set), DJNZ with
// B = 1 and B = 2, and the final and repeating iteration of block repeats
// (BC or B = 1 and 2). HALT is skipped (it does not complete); prefix chains
// (DD DD, DD ED, DD FD, ...) are skipped because the emulator executes the
// first prefix as one step.
func TestCyclesMatchEmulator(t *testing.T) {
	var codes [][]byte
	for op := 0; op < 256; op++ {
		switch op {
		case 0xcb, 0xed, 0xdd, 0xfd, 0x76:
			continue
		}
		codes = append(codes, []byte{byte(op)})
	}
	for _, prefix := range []byte{0xcb, 0xed, 0xdd, 0xfd} {
		for op := 0; op < 256; op++ {
			if prefix == 0xdd || prefix == 0xfd {
				switch op {
				case 0xcb, 0xdd, 0xed, 0xfd, 0x76:
					continue
				}
			}
			codes = append(codes, []byte{prefix, byte(op)})
		}
	}
	for _, prefix := range []byte{0xdd, 0xfd} {
		for op := 0; op < 256; op++ {
			codes = append(codes, []byte{prefix, 0xcb, 0, byte(op)})
		}
	}
	for _, code := range codes {
		if text, _ := disasm.Disasm(append(append([]byte{}, code...), 0, 0, 0, 0), 0x8000); strings.HasPrefix(text, "DB") {
			continue // not decoded as one instruction by the disassembler
		}
		tk, nt := analysis.Cycles(append(append([]byte{}, code...), 0, 0, 0, 0)[:max(len(code), 4)])
		block := len(code) == 2 && code[0] == 0xed && code[1]&0xf4 == 0xb0
		seen := map[int]bool{}
		for state := 0; state < 2; state++ {
			z := emulator.NewRemogattoZ80()
			mem := z.Memory()
			buf := append(append([]byte{}, code...), 0, 0, 0, 0)
			copy(mem[0x8000:], buf)
			f, bc := byte(0x00), uint16(0x0101)
			if state == 1 {
				f, bc = 0xff, 0x0202
			}
			if block && code[1]&3 < 2 { // LDIR/CPIR families count BC, not B
				bc = uint16(state + 1)
			}
			z.SetRegisters(emulator.Registers{A: 0x55, F: f, PC: 0x8000, SP: 0xeffe, BC: bc, HL: 0x9000, DE: 0x9100, IX: 0x9200, IY: 0x9300})
			got := z.Step()
			if block {
				want := nt
				if state == 1 {
					want = tk
				}
				if got != want {
					t.Errorf("% x: block state %d: emulator %d, table repeat %d final %d", code, state, got, tk, nt)
				}
				continue
			}
			seen[got] = true
		}
		if block {
			continue
		}
		want := map[int]bool{tk: true, nt: true}
		if fmt.Sprint(seen) != fmt.Sprint(want) {
			t.Errorf("% x: emulator %v, table %d/%d", code, keys(seen), tk, nt)
		}
	}
}

func keys(m map[int]bool) []int {
	var out []int
	for k := range m {
		out = append(out, k)
	}
	if len(out) == 2 && out[0] < out[1] {
		out[0], out[1] = out[1], out[0]
	}
	return out
}
