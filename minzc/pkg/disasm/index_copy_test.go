package disasm

import (
	"bytes"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/z80asm"
)

// TestIndexCopyFormsShowRegister: DD CB d op with a register in the low
// three bits is the undocumented form that also copies the result into that
// register. The listing must show the register (RL (IX+d),H), not hide it
// behind the plain form.
func TestIndexCopyFormsShowRegister(t *testing.T) {
	for _, tc := range []struct {
		bytes []byte
		want  string
	}{
		{[]byte{0xDD, 0xCB, 0x05, 0x14}, "RL (IX+$05),H"},
		{[]byte{0xDD, 0xCB, 0x05, 0x16}, "RL (IX+$05)"},
		{[]byte{0xFD, 0xCB, 0xFE, 0x00}, "RLC (IY-$02),B"},
		{[]byte{0xDD, 0xCB, 0x80, 0x3F}, "SRL (IX-$80),A"},
		{[]byte{0xDD, 0xCB, 0x04, 0x99}, "RES 3,(IX+$04),C"},
		{[]byte{0xFD, 0xCB, 0xFF, 0xFB}, "SET 7,(IY-$01),E"},
		{[]byte{0xDD, 0xCB, 0x02, 0x58}, "BIT 3,(IX+$02)"},
	} {
		got, n := Disasm(tc.bytes, 0)
		if got != tc.want || n != 4 {
			t.Errorf("% X: got %q (%d bytes), want %q", tc.bytes, got, n, tc.want)
		}
	}
}

// TestIndexCBRoundTrip disassembles every DD CB d op / FD CB d op with mzd's
// disassembler and assembles the text again with mza: the bytes must come
// back, except for BIT with a register field, which has no spelling of its
// own (it behaves as the plain BIT) and assembles to the canonical encoding.
func TestIndexCBRoundTrip(t *testing.T) {
	for _, prefix := range []byte{0xDD, 0xFD} {
		for _, d := range []byte{0x00, 0x05, 0x7F, 0x80, 0xFF} {
			var src strings.Builder
			src.WriteString("    ORG $8000\n")
			var want []byte
			for op := 0; op < 256; op++ {
				in := []byte{prefix, 0xCB, d, byte(op)}
				text, n := Disasm(in, 0x8000)
				if n != 4 {
					t.Fatalf("% X: size %d", in, n)
				}
				src.WriteString("    " + text + "\n")
				if op>>6 == 1 {
					in[3] = in[3]&^7 | 6
				}
				want = append(want, in...)
			}
			a := z80asm.NewAssembler()
			res, err := a.AssembleString(src.String())
			if err != nil {
				t.Fatalf("assemble: %v", err)
			}
			if len(res.Errors) > 0 {
				t.Fatalf("assemble: %v", res.Errors[0])
			}
			if !bytes.Equal(res.Binary, want) {
				for i := 0; i+4 <= len(want) && i+4 <= len(res.Binary); i += 4 {
					if !bytes.Equal(res.Binary[i:i+4], want[i:i+4]) {
						t.Fatalf("prefix %02X d %02X: % X assembled to % X", prefix, d, want[i:i+4], res.Binary[i:i+4])
					}
				}
				t.Fatalf("prefix %02X d %02X: %d bytes, want %d", prefix, d, len(res.Binary), len(want))
			}
		}
	}
}
