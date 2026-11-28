package z80asm

import (
	"strings"
	"testing"
)

// Each pass lays code out with the forward symbols of the pass before. JR and
// JRS start at two bytes in pass 1 and grow to JP when out of range, so in
// pass 2 every forward label after grown jumps still has its smaller pass-1
// address. 130 grown jumps put a DJNZ to a label three bytes ahead 129 bytes
// "behind" it in pass 2; pass 3 corrects the layout. Errors of non-final passes
// are not results, so the program assembles. A genuine error persists into
// the final pass and is reported exactly once.

// drift is n JRS to a label more than 127 bytes ahead (defined by tail): each
// is a 2-byte JR in pass 1 and a 3-byte JP from pass 2 on.
func drift(n int) string {
	return strings.Repeat("    JRS far\n", n)
}

const tail = "    DS 300\nfar:\n    RET\n"

func assemble(t *testing.T, src string, strict bool) (*Result, error) {
	t.Helper()
	a := NewAssembler()
	a.Strict = strict
	return a.AssembleString(src)
}

func TestDJNZOutOfRangeOnlyInStaleLayoutAssembles(t *testing.T) {
	// Forward DJNZ over one byte, after the drift.
	fwd := "ORG $8000\n" + drift(130) + "djnz_at:\n    DJNZ near\n    NOP\nnear:\n    NOP\n" + tail
	// Backward DJNZ over 50 JRS to the next line: in pass 2 each looks 130+
	// bytes away (JP, 3 bytes: a 150-byte body, DJNZ out of range); from pass
	// 3 on each is a 2-byte JR and the body is 100 bytes.
	var body strings.Builder
	for k := 0; k < 50; k++ {
		body.WriteString("    JRS n" + string(rune('A'+k/26)) + string(rune('a'+k%26)) + "\nn" + string(rune('A'+k/26)) + string(rune('a'+k%26)) + ":\n")
	}
	back := "ORG $8000\n" + drift(130) + "loop:\n" + body.String() + "djnz_at:\n    DJNZ loop\n" + tail
	for _, tc := range []struct {
		name, src string
		offset    byte
	}{{"forward", fwd, 1}, {"backward-body-shrinks", back, byte(256 - 102)}} {
		t.Run(tc.name, func(t *testing.T) {
			for _, strict := range []bool{false, true} {
				r, err := assemble(t, tc.src, strict)
				if err != nil || len(r.Errors) > 0 {
					t.Fatalf("strict=%t: %v %v", strict, err, r.Errors)
				}
				at := r.Symbols["djnz_at"] - r.Origin
				if got := r.Binary[at : at+2]; got[0] != 0x10 || got[1] != tc.offset {
					t.Fatalf("strict=%t: DJNZ bytes % X, want 10 %02X", strict, got, tc.offset)
				}
			}
		})
	}
}

func TestGenuineErrorsReportedOnceAfterRelaxation(t *testing.T) {
	for _, tc := range []struct {
		name, src, want string
		line            int
	}{
		{"djnz-out-of-range", "ORG $8000\n" + drift(130) + "loop:\n    DS 200\n    DJNZ loop\n" + tail, "DJNZ", 134},
		// An instruction operand reports the instruction (pre-existing message).
		{"undefined-symbol-jp", "ORG $8000\n" + drift(130) + "    JP nowhere\n" + tail, "JP", 132},
		{"undefined-symbol-dw", "ORG $8000\n" + drift(130) + "    DW nowhere\n" + tail, "nowhere", 132},
		{"bad-operands", "ORG $8000\n" + drift(130) + "    LD A, 256\n" + tail, "", 132},
		{"duplicate-label", "ORG $8000\n" + drift(130) + "dup:\n    NOP\ndup:\n    NOP\n" + tail, "already defined", 134},
		{"duplicate-equ", "ORG $8000\nK EQU 1\n" + drift(130) + "K EQU 2\n" + tail, "already defined", 133},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := assemble(t, tc.src, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Errors) != 1 || r.Errors[0].Line != tc.line || !strings.Contains(r.Errors[0].Error(), tc.want) {
				t.Fatalf("errors %v, want one at line %d containing %q", r.Errors, tc.line, tc.want)
			}
			if _, err := assemble(t, tc.src, true); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("strict: error %v, want one containing %q", err, tc.want)
			}
		})
	}
}
