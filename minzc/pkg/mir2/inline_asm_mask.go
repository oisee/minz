package mir2

import (
	"fmt"
	"strings"
)

// Inline assembly is emitted as written (W46). The module-wide text passes
// (asmPeepholePassWithSize, adlUpperPass) reason about the emitter's own
// code: register liveness up to the function's RET, CALL x / RET tails,
// jumps to a RET. Inside an asm function with local subroutines those
// assumptions are false — a PUSH DE / POP DE around a CALL in a local
// subroutine was removed because DE is dead at the function's real RET,
// while the subroutine's caller still needed DE (wrong code, reported on the
// large eZ80 benchmark program). In ADL the template is therefore replaced, while those
// passes run, by an opaque label and instruction the passes cannot see
// through (a label: never dead code, no straight-line fold across it; an
// unknown instruction: reads and writes everything), and restored after.

const (
	inlineAsmBegin = "    ;@@inline-asm{"
	inlineAsmEnd   = "    ;@@inline-asm}"
)

// maskInlineAsm replaces every marked inline-asm region of s by a
// placeholder and returns the regions' text in order.
func maskInlineAsm(s string) (string, []string) {
	if !strings.Contains(s, inlineAsmBegin) {
		return s, nil
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	var bodies []string
	for i := 0; i < len(lines); i++ {
		if lines[i] != inlineAsmBegin {
			out = append(out, lines[i])
			continue
		}
		j := i + 1
		for j < len(lines) && lines[j] != inlineAsmEnd {
			j++
		}
		n := len(bodies)
		bodies = append(bodies, strings.Join(lines[i+1:j], "\n"))
		out = append(out, fmt.Sprintf("__inline_asm_%d:", n), fmt.Sprintf("    __INLINE_ASM %d", n))
		i = j // skip the end marker (or run off the end)
	}
	return strings.Join(out, "\n"), bodies
}

// unmaskInlineAsm puts the regions back.
func unmaskInlineAsm(s string, bodies []string) string {
	if len(bodies) == 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(l), "__INLINE_ASM %d", &n); err == nil && strings.HasPrefix(strings.TrimSpace(l), "__INLINE_ASM ") && n >= 0 && n < len(bodies) {
			out = append(out, bodies[n])
			continue
		}
		if strings.HasPrefix(l, "__inline_asm_") && strings.HasSuffix(l, ":") {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}
