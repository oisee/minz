package pipeline

import "testing"

// Inline asm is emitted as written in ADL: the text passes treated the RET
// of a local subroutine inside an asm function as the function's RET (where
// a "clob all" contract leaves DE dead) and removed the subroutine's
// PUSH DE / POP DE around a call that writes DE (wrong code: got 5).
func TestEZ80InlineAsmLocalSubroutineKeepsSaves(t *testing.T) {
	src := `global out: u16 = 0
global res: u16 = 0

fun g() -> void {
    asm z80 (clob A, DE, HL, F) {
        LD DE, 5
        LD HL, (out)
        ADD HL, DE
        LD (out), HL
    }
}

fun runner() -> void {
    asm z80 (clob all) {
        LD DE, 1234
        CALL .sub
        LD (res), DE
        JR .out
.sub:
        PUSH DE
        CALL g
        POP DE
        RET
.out:
    }
}

fun t() -> u16 {
    runner()
    return res
}

assert t() == 1234
`
	runEZ80Native(t, "asm_local_sub.nanz", src)
}
