package nanz_test

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/nanz"
)

// An explicit asm clobber list must name every register the text itself
// writes: a missing one is a live value the block silently destroys.
func TestAsmExplicitClobberListChecked(t *testing.T) {
	for _, tc := range []struct{ asm, err string }{
		{"asm z80 (ret A) (clob BC) { LD BC,0x10e2\n IN A,(C) }", "line 2: asm (clob BC): the text writes F"},
		{"asm z80 (ret A) (clob BC, F) { LD BC,0x10e2\n IN A,(C) }", ""},
		{"asm z80 (clob A) { PUSH BC / LD B, 2 / POP BC / LD A, B }", ""},
		{"asm z80 (clob A) { INC A }", "the text writes F"},
		{"asm z80 (clob all) { INC A }", ""},
		{"asm z80 { INC A }", ""},
		{"asm z80 (clob A) { RST $10 }", ""}, // effects outside the text
	} {
		src := "fun f() -> u8 {\n    " + tc.asm + "\n    return 0\n}\n"
		_, err := nanz.Parse(src, "clob")
		if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: err %v, want %q", tc.asm, err, tc.err)
		}
	}
}
