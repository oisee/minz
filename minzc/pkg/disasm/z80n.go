package disasm

import (
	"fmt"
	"strings"

	"github.com/minz/minzc/pkg/z80n"
)

// Z80N selects ZX Spectrum Next decoding for Disasm and DisasmFull: the
// ED-prefixed Z80N extensions of pkg/z80n decode as instructions instead of
// "DB $ED,$xx". It is process-wide (mzd sets it from --z80n before any
// decoding; the analysis engine sizes instructions through Disasm, so it must
// see the same decoding). Off by default: plain Z80 decoding is unchanged.
var Z80N bool

// disasmZ80N decodes mem (starting at the ED prefix) as a Z80N instruction.
// ok is false when the opcode is not a Z80N extension.
func disasmZ80N(mem []byte) (text string, size int, ok bool) {
	if len(mem) < 2 || mem[0] != 0xED {
		return "", 0, false
	}
	in := z80n.Lookup(mem[1])
	if in == nil {
		return "", 0, false
	}
	size = in.Size()
	if len(mem) < size {
		return fmt.Sprintf("DB $ED,$%02X", mem[1]), 2, true
	}
	text = in.Mnemonic
	b := func(i int) string { return fmt.Sprintf("$%02X", mem[i]) }
	switch in.Operand {
	case z80n.OpImm8:
		text = strings.Replace(text, " n", " "+b(2), 1)
	case z80n.OpImm16LE:
		text = strings.Replace(text, ",nn", fmt.Sprintf(",$%04X", uint16(mem[2])|uint16(mem[3])<<8), 1)
	case z80n.OpImm16BE:
		text = strings.Replace(text, " nn", fmt.Sprintf(" $%04X", uint16(mem[2])<<8|uint16(mem[3])), 1)
	case z80n.OpRegImm8:
		text = fmt.Sprintf("NEXTREG %s,%s", b(2), b(3))
	case z80n.OpReg:
		text = fmt.Sprintf("NEXTREG %s,A", b(2))
	}
	return text, size, true
}
