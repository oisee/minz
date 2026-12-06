package z80asm

import (
	"bytes"
	"strings"
	"testing"
)

// A plain JR out of range is still assembled as JP, but with
// WarnJRPromotion each promotion is reported once, on its own line.
func TestJRPromotionWarning(t *testing.T) {
	src := "    ORG 0x8000\nstart:\n    JR far\n    JR NZ, far\n    JR near\nnear:\n    DS 200\nfar:\n    RET\n"
	for _, warn := range []bool{false, true} {
		a := NewAssembler()
		a.WarnJRPromotion = warn
		r, err := a.AssembleString(src)
		if err != nil || len(r.Errors) != 0 {
			t.Fatalf("warn=%t: %v %v", warn, err, r.Errors)
		}
		// JP far, JP NZ,far, JR near (+0): bytes unchanged by the option.
		if want := []byte{0xC3, 0xD0, 0x80, 0xC2, 0xD0, 0x80, 0x18, 0x00}; !bytes.Equal(r.Binary[:8], want) {
			t.Fatalf("warn=%t: % X, want % X", warn, r.Binary[:8], want)
		}
		if !warn {
			if len(r.Warnings) != 0 {
				t.Fatalf("warnings without the option: %v", r.Warnings)
			}
			continue
		}
		if len(r.Warnings) != 2 || !strings.HasPrefix(r.Warnings[0], "line 3: JR target out of range") || !strings.HasPrefix(r.Warnings[1], "line 4: JR target out of range") {
			t.Fatalf("warnings: %q", r.Warnings)
		}
	}
	// JRS asks for the promotion: no warning.
	a := NewAssembler()
	a.WarnJRPromotion = true
	r, err := a.AssembleString("    ORG 0x8000\n    JRS far\n    DS 200\nfar:\n    RET\n")
	if err != nil || len(r.Errors) != 0 || len(r.Warnings) != 0 {
		t.Fatalf("JRS: %v %v %q", err, r.Errors, r.Warnings)
	}
}

// DJNZ has no long form: an out-of-range target names the range, not
// "unknown instruction or invalid operands".
func TestDJNZOutOfRangeError(t *testing.T) {
	r, err := NewAssembler().AssembleString("    ORG 0x8000\nl:\n    DS 200\n    DJNZ l\n")
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if r != nil {
		for _, e := range r.Errors {
			msg += e.Message
		}
	}
	if !strings.Contains(msg, "DJNZ target out of range: offset -202") {
		t.Fatalf("got %q", msg)
	}
	if r, err := NewAssembler().AssembleString("    ORG 0x8000\nl:\n    DS 100\n    DJNZ l\n"); err != nil || len(r.Errors) != 0 {
		t.Fatalf("in-range DJNZ: %v %v", err, r.Errors)
	}
}
