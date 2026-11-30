package z80asm

import (
	"errors"
	"fmt"
	"strings"

	"github.com/minz/minzc/pkg/z80n"
)

// Z80N (ZX Spectrum Next) extended instructions. The encodings come from the
// one table in pkg/z80n. They assemble only in CPUModeZ80N (target "next",
// or SetCPUMode). In the plain Z80 mode a line that matches nothing in the
// Z80 table but is a Z80N instruction is refused with a message naming the
// target, instead of "unknown instruction". A line that assembles as Z80
// assembles to the same bytes in both modes.

// z80nPatterns are the operand patterns of every row of z80n.Table.
var z80nPatterns = func() map[string][]InstructionPattern {
	m := map[string][]InstructionPattern{}
	for i := range z80n.Table {
		in := &z80n.Table[i]
		fields := strings.Fields(in.Mnemonic)
		var ops []string
		if len(fields) > 1 {
			ops = strings.Split(fields[1], ",")
		}
		p := InstructionPattern{Mnemonic: fields[0], Encoding: []byte{0xED, in.Opcode}, Size: in.Size(), Cycles: in.T}
		for _, op := range ops {
			switch op {
			case "n", "reg", "val":
				p.Operands = append(p.Operands, OperandPattern{Type: OpTypeImm8})
			case "nn":
				p.Operands = append(p.Operands, OperandPattern{Type: OpTypeImm16})
			case "(C)":
				p.Operands = append(p.Operands, OperandPattern{Type: OpTypeIndReg, Constraint: "(C)"})
			case "DE", "HL", "BC":
				p.Operands = append(p.Operands, OperandPattern{Type: OpTypeReg16, Constraint: op})
			default:
				p.Operands = append(p.Operands, OperandPattern{Type: OpTypeReg8, Constraint: op})
			}
		}
		operand := in.Operand
		p.EncodingFunc = func(_ *Assembler, pat *InstructionPattern, values []interface{}) ([]byte, error) {
			out := append([]byte(nil), pat.Encoding...)
			var imms []int
			for _, v := range values {
				if n, ok := v.(int); ok {
					imms = append(imms, n)
				}
			}
			switch operand {
			case z80n.OpImm8, z80n.OpReg:
				out = append(out, byte(imms[0]))
			case z80n.OpRegImm8:
				out = append(out, byte(imms[0]), byte(imms[1]))
			case z80n.OpImm16LE:
				out = append(out, byte(imms[0]), byte(imms[0]>>8))
			case z80n.OpImm16BE:
				out = append(out, byte(imms[0]>>8), byte(imms[0]))
			}
			return out, nil
		}
		m[p.Mnemonic] = append(m[p.Mnemonic], p)
		// MUL and MIRROR are also written without their fixed operands.
		if in.Mnemonic == "MUL D,E" || in.Mnemonic == "MIRROR A" {
			bare := p
			bare.Operands = nil
			m[p.Mnemonic] = append(m[p.Mnemonic], bare)
		}
	}
	return m
}()

// IsZ80N reports whether the assembler accepts the Z80N extensions.
func (a *Assembler) IsZ80N() bool { return a.CPUMode == CPUModeZ80N }

// encodeZ80N tries the Z80N patterns for a line the Z80 table did not match.
// matched reports whether a Z80N pattern matched; the bytes are returned only
// in CPUModeZ80N, otherwise err names the target that would accept it.
func (a *Assembler) encodeZ80N(line *Line, mnemonic string) (out []byte, matched bool, err error) {
	for _, p := range z80nPatterns[strings.ToUpper(mnemonic)] {
		ok, values := a.matchPattern(p, line)
		if !ok {
			continue
		}
		if !a.IsZ80N() {
			return nil, true, z80nRefusal{fmt.Errorf("%s %s is a Z80N (ZX Spectrum Next) instruction; assemble with the z80n target (mza -t next, mz -b z80n)", strings.ToUpper(mnemonic), strings.Join(line.Operands, ","))}
		}
		out, err := p.EncodingFunc(a, &p, values)
		return out, true, err
	}
	return nil, false, nil
}

// z80nRefusal is the error for a Z80N instruction outside the z80n target.
type z80nRefusal struct{ error }

func isZ80NRefusal(err error) bool {
	var r z80nRefusal
	return errors.As(err, &r)
}
