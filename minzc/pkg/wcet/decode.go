// Package wcet computes sound per-function T-state bounds on the final
// assembled Z80 image (docs/Cost_Report.md, ADR 0057).
//
// The decoder in this file is shared with the static variant scorer in
// pkg/pipeline (variant_cost.go): both read the same listing bytes through
// Decode, so the search and the cost report cannot disagree about what an
// instruction costs or where it may transfer control.
package wcet

import (
	"fmt"

	"github.com/minz/minzc/pkg/z80n"
	"github.com/minz/minzc/pkg/z80timing"
)

// Kind classifies an instruction by its effect on control flow.
type Kind uint8

const (
	// Seq falls through to the next instruction.
	Seq Kind = iota
	// Ret is RET: the function returns.
	Ret
	// RetCC is RET cc: returns when taken, falls through otherwise.
	RetCC
	// Jump is JP nn or JR e (Target holds the destination).
	Jump
	// JumpCC is JP cc,nn, JR cc,e or DJNZ e.
	JumpCC
	// Call is CALL nn.
	Call
	// CallCC is CALL cc,nn.
	CallCC
	// Restart is RST n (Target holds the vector).
	Restart
	// JumpIndirect is JP (HL), JP (IX), JP (IY) or the Z80N JP (C).
	JumpIndirect
	// Halt is HALT.
	Halt
	// BlockRepeat is a repeating block instruction (LDIR, CPIR, OTIR, the
	// Z80N LDIRX, ...); its repeat count is a run-time value.
	BlockRepeat
	// RetInterrupt is RETI or RETN.
	RetInterrupt
	// Unsupported marks, in the cost report only, an encoding whose timing
	// or control flow is not modelled (exactTiming). Decode never returns it.
	Unsupported
)

// Instr is one decoded instruction.
type Instr struct {
	Kind Kind
	// Taken is the T-state cost of the instruction, or of its taken arm when
	// it is conditional. NotTaken is the cost of the fall-through arm and
	// equals Taken for unconditional instructions. For BlockRepeat, Taken is
	// the cost of one repeating iteration and NotTaken the final iteration.
	Taken, NotTaken int
	// Target is the destination of a branch, call or restart; -1 otherwise.
	Target int
	// Next is the address of the following instruction.
	Next int
}

// Conditional reports whether the instruction has two successors.
func (in Instr) Conditional() bool {
	return in.Kind == RetCC || in.Kind == JumpCC || in.Kind == CallCC
}

// IsData reports whether a source mnemonic emits data rather than code.
func IsData(mnemonic string) bool {
	switch mnemonic {
	case "DB", "DW", "DS", "DEFB", "DEFW":
		return true
	}
	return false
}

// Decode classifies the instruction encoded in b at address addr. mnemonic is
// the upper-case first word of its source text; it separates the indirect
// and repeating forms that share a byte pattern class with ordinary
// instructions. nextExt selects the Z80N timing of ED-prefixed extensions.
func Decode(addr int, b []byte, mnemonic string, nextExt bool) (Instr, error) {
	if len(b) == 0 {
		return Instr{}, fmt.Errorf("empty instruction")
	}
	prefix, op := byte(0), b[0]
	if op == 0xcb || op == 0xed || op == 0xdd || op == 0xfd {
		if len(b) < 2 {
			return Instr{}, fmt.Errorf("truncated opcode")
		}
		prefix, op = op, b[1]
	}
	t, nt := z80timing.Lookup(prefix, op)
	var ext *z80n.Instr
	if nextExt && prefix == 0xed {
		if ext = z80n.Lookup(op); ext != nil {
			t, nt = ext.T, ext.T
		}
	}
	if (prefix == 0xdd || prefix == 0xfd) && op == 0xcb {
		if len(b) != 4 {
			return Instr{}, fmt.Errorf("indexed bit opcode")
		}
		t = 23
		if b[3]>>6 == 1 {
			t = 20
		}
		nt = t
	}
	if t <= 0 || nt <= 0 {
		return Instr{}, fmt.Errorf("unknown timing")
	}
	next := addr + len(b)
	in := Instr{Kind: Seq, Taken: t, NotTaken: nt, Target: -1, Next: next}
	c := b[0]
	switch {
	case c == 0xc9:
		in.Kind = Ret
	case c&0xc7 == 0xc0:
		in.Kind = RetCC
	case c == 0xc3 || c&0xc7 == 0xc2:
		if len(b) != 3 {
			return Instr{}, fmt.Errorf("jump length")
		}
		in.Target = int(b[1]) | int(b[2])<<8
		in.Kind = Jump
		if c != 0xc3 {
			in.Kind = JumpCC
		}
	case c == 0x18 || c == 0x10 || c&0xe7 == 0x20:
		if len(b) != 2 {
			return Instr{}, fmt.Errorf("relative length")
		}
		in.Target = next + int(int8(b[1]))
		in.Kind = Jump
		if c != 0x18 {
			in.Kind = JumpCC
		}
	case c == 0xcd:
		if len(b) != 3 {
			return Instr{}, fmt.Errorf("call length")
		}
		in.Target = int(b[1]) | int(b[2])<<8
		in.Kind = Call
	default:
		switch mnemonic {
		case "CALL":
			in.Kind = CallCC
			if len(b) == 3 {
				in.Target = int(b[1]) | int(b[2])<<8
			}
		case "RST":
			in.Kind = Restart
			in.Target = int(c & 0x38)
		case "JP":
			in.Kind = JumpIndirect
		case "HALT":
			in.Kind = Halt
		case "LDIR", "LDDR", "CPIR", "CPDR", "INIR", "INDR", "OTIR", "OTDR", "LDIRX", "LDDRX", "LDPIRX":
			in.Kind = BlockRepeat
			in.NotTaken = 16
			if ext != nil && ext.TLast > 0 {
				in.NotTaken = ext.TLast
			}
			if in.NotTaken > in.Taken {
				in.NotTaken = in.Taken
			}
		case "RETI", "RETN":
			in.Kind = RetInterrupt
		}
	}
	return in, nil
}
