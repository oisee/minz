package pipeline

import "testing"

// Word arithmetic written in an ADL inline-asm block is the 24-bit
// instruction the programmer wrote. The emitter used to give it the .S
// suffix of its own 16-bit arithmetic, so $FFFF + 1 set the carry and an
// address add lost bits 16-23 whenever the flags were live afterwards.
func TestEZ80InlineAsmWordArithIsAsWritten(t *testing.T) {
	src := `fun carry24() -> u8 {
    asm z80 (ret A) (clob A, DE, HL, F) {
        LD HL, 65535
        LD DE, 1
        ADD HL, DE
        LD A, 0
        JR NC, .c_no
        LD A, 1
.c_no:
    }
}

assert carry24() == 0
`
	runEZ80Native(t, "asm_word.nanz", src)
}
