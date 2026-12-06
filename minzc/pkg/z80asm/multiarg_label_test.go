package z80asm

import (
	"bytes"
	"testing"
)

// A label on the same line as an instruction that goes through the
// multi-operand expansion (ADD A, r; INC r, r; PUSH rr, rr) must still be
// defined, on the first instruction of the expansion.
func TestLabelSurvivesMultiArgExpansion(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      []byte
	}{
		{"add", "    ORG $8000\n    LD B, 4\nlp: ADD A, C\n    DJNZ lp\n    RET\n",
			[]byte{0x06, 0x04, 0x81, 0x10, 0xFD, 0xC9}},
		{"local", "    ORG $8000\nf:\n    LD B, 4\n.m: ADD A, C\n    DJNZ .m\n    RET\n",
			[]byte{0x06, 0x04, 0x81, 0x10, 0xFD, 0xC9}},
		{"inc twice", "    ORG $8000\nlp: INC A, A\n    JR lp\n",
			[]byte{0x3C, 0x3C, 0x18, 0xFC}},
		{"push two", "    ORG $8000\nlp: PUSH BC, DE\n    JR lp\n",
			[]byte{0xC5, 0xD5, 0x18, 0xFC}},
	} {
		r, err := NewAssembler().AssembleString(tc.src)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(r.Errors) > 0 {
			t.Fatalf("%s: %v", tc.name, r.Errors)
		}
		if !bytes.Equal(r.Binary, tc.want) {
			t.Fatalf("%s: got % X, want % X", tc.name, r.Binary, tc.want)
		}
	}
}
