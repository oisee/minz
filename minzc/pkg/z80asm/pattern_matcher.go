package z80asm

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// idxDisp holds an index register name and displacement for OpTypeIdxDisp (LEA, PEA).
type idxDisp struct {
	Reg  string // "IX" or "IY"
	Disp int8   // -128..+127
}

// processInstruction handles instruction encoding using the table-driven approach
func (a *Assembler) processInstruction(line *Line) error {
	// Try table-driven encoding first
	encoded, err := a.encodeInstructionTable(line)
	if err == nil {
		// Track instruction size for multi-pass convergence
		if a.instructionSizes != nil {
			a.instructionSizes[line.Number] = len(encoded)
		}

		// In passes 2+, add to output
		if a.pass >= 2 {
			inst := &AssembledInstruction{
				Address: a.currentAddr,
				Line:    line,
				Bytes:   encoded,
			}
			a.instructions = append(a.instructions, inst)
			a.output = append(a.output, encoded...)
		}
		a.currentAddr += len(encoded)
		return nil
	}

	// The eZ80 encoder's errors name the reason; keep them. So does the
	// refusal of a Z80N instruction outside the z80n target, and a relative
	// jump whose target is out of range.
	var rangeErr *relativeRangeError
	if a.IsEZ80() || isZ80NRefusal(err) || errors.As(err, &rangeErr) {
		return err
	}

	// Table-driven encoding handles all Z80 instructions
	return fmt.Errorf("unknown instruction or invalid operands: %s", line.Mnemonic)
}

// encodeInstructionTable uses the table-driven approach to encode instructions
func (a *Assembler) encodeInstructionTable(line *Line) ([]byte, error) {
	// eZ80 modes encode from the eZ80 decode table (ez80_encoder.go).
	if a.IsEZ80() {
		if line.FakePair != "" {
			return nil, fmt.Errorf("%s is a Z80 pseudo-instruction that copies 16 bits by halves; eZ80 pairs are 24 bits wide, so it is refused in eZ80 mode (write PUSH/POP, EX DE,HL or the byte moves explicitly)", line.FakePair)
		}
		return a.encodeEZ80(line)
	}
	// Thread JRS flag so encodeJRRel can reserve 3 bytes in pass 1
	a.currentFromJRS = line.FromJRS
	a.currentLine = line

	// Parse ADL suffix (e.g., "RST.LIL" -> "RST", ADLSuffixLIL)
	baseMnemonic, adlSuffix := a.ParseADLSuffix(line.Mnemonic)
	// MB is an eZ80-only special register, not a Z80 byte-register encoding.
	// Keep ordinary Z80 symbol resolution (including a label named MB) intact.
	// ED6E is also present in pinned MOS exec16 at physical $00084B.
	if a.IsEZ80() && baseMnemonic == "LD" && len(line.Operands) == 2 && strings.EqualFold(strings.TrimSpace(line.Operands[0]), "A") && strings.EqualFold(strings.TrimSpace(line.Operands[1]), "MB") {
		if adlSuffix != ADLSuffixNone {
			return nil, fmt.Errorf("explicit width suffix on LD A,MB is unsupported")
		}
		return []byte{0xED, 0x6E}, nil
	}
	// Prefixes select operand width as well as contributing a byte. Scope
	// this override to encoding so later instructions and data retain ADL.
	previousSuffix := a.instructionSuffix
	a.instructionSuffix = adlSuffix
	defer func() { a.instructionSuffix = previousSuffix }()

	// Get all patterns for the base mnemonic (without suffix)
	patterns := GetInstructionPatterns(baseMnemonic)
	if len(patterns) == 0 {
		if adlSuffix == ADLSuffixNone {
			if out, matched, err := a.encodeZ80N(line, baseMnemonic); matched {
				return out, err
			}
		}
		return nil, fmt.Errorf("unknown instruction: %s", line.Mnemonic)
	}

	// Try to match each pattern
	for _, pattern := range patterns {
		if match, values := a.matchPattern(pattern, line); match {
			var encoded []byte
			var err error

			// Generate encoding
			if pattern.EncodingFunc != nil {
				encoded, err = pattern.EncodingFunc(a, &pattern, values)
			} else {
				// Simple encoding (no operands or fixed encoding)
				encoded = make([]byte, len(pattern.Encoding))
				copy(encoded, pattern.Encoding)
			}

			if err != nil {
				return nil, err
			}

			// Prepend ADL suffix byte if specified (eZ80 mode)
			if adlSuffix != ADLSuffixNone {
				result := make([]byte, 1+len(encoded))
				result[0] = adlSuffix
				copy(result[1:], encoded)
				return result, nil
			}

			return encoded, nil
		}
	}

	// No Z80 pattern matched: a Z80N form (z80n.go)?
	if adlSuffix == ADLSuffixNone {
		if out, matched, err := a.encodeZ80N(line, baseMnemonic); matched {
			return out, err
		}
	}
	return nil, fmt.Errorf("no matching pattern for %s with operands %v",
		line.Mnemonic, line.Operands)
}

// matchPattern checks if a line matches an instruction pattern
func (a *Assembler) matchPattern(pattern InstructionPattern, line *Line) (bool, []interface{}) {
	// Check operand count
	if len(pattern.Operands) != len(line.Operands) {
		return false, nil
	}

	// No operands - simple match
	if len(pattern.Operands) == 0 {
		return true, nil
	}

	// Match each operand
	values := make([]interface{}, len(line.Operands))
	for i, opPattern := range pattern.Operands {
		operand := line.Operands[i]

		// Parse operand based on expected type
		value, ok := a.parseOperandAs(operand, opPattern)
		if !ok {
			return false, nil
		}
		values[i] = value
	}

	return true, values
}

// parseOperandAs tries to parse an operand as a specific type
func (a *Assembler) parseOperandAs(operand string, pattern OperandPattern) (interface{}, bool) {
	operand = strings.TrimSpace(operand)
	operand = normalizeBrackets(operand)

	switch pattern.Type {
	case OpTypeReg8:
		reg := parseReg8(operand)
		if reg == "" {
			return nil, false
		}
		// Check constraint if specified
		if pattern.Constraint != "" && reg != pattern.Constraint {
			return nil, false
		}
		return reg, true

	case OpTypeReg16:
		reg := parseReg16(operand)
		if reg == "" {
			return nil, false
		}
		// Check constraint if specified
		if pattern.Constraint != "" && reg != pattern.Constraint {
			return nil, false
		}
		return reg, true

	case OpTypeImm8, OpTypeImm16:
		// Reject register names — they must match OpTypeReg8/OpTypeReg16, not immediate
		upper := strings.ToUpper(operand)
		switch upper {
		case "A", "B", "C", "D", "E", "F", "H", "L",
			"BC", "DE", "HL", "SP", "AF", "IX", "IY",
			"I", "R", "IXH", "IXL", "IYH", "IYL", "AF'":
			return nil, false
		}

		// Try to resolve value (number or symbol)
		value, err := a.resolveValue(operand)
		if err != nil {
			return nil, false
		}

		// Check size constraint for 8-bit
		if pattern.Type == OpTypeImm8 && value > 0xFF {
			return nil, false
		}

		return value, true

	case OpTypeIndReg:
		// Check for indirect register addressing
		if !strings.HasPrefix(operand, "(") || !strings.HasSuffix(operand, ")") {
			return nil, false
		}

		inner := strings.ToUpper(operand[1 : len(operand)-1])
		upperOperand := strings.ToUpper(operand)

		// Check constraint if specified (case-insensitive)
		if pattern.Constraint != "" {
			if !strings.EqualFold(operand, pattern.Constraint) {
				return nil, false
			}
			return upperOperand, true
		}

		// Check if it's a valid indirect register (case-insensitive)
		if inner == "HL" || inner == "BC" || inner == "DE" || inner == "SP" ||
			inner == "IX" || inner == "IY" || inner == "C" {
			return upperOperand, true
		}

		return nil, false

	case OpTypeIndImm:
		// Check for indirect immediate (memory address)
		if !strings.HasPrefix(operand, "(") || !strings.HasSuffix(operand, ")") {
			return nil, false
		}

		inner := operand[1 : len(operand)-1]

		// Reject IX/IY indexed addressing — those use OpTypeIndIdx
		upperInner := strings.ToUpper(strings.TrimSpace(inner))
		if isIndexExpr(upperInner) {
			return nil, false
		}

		// Reject register names — those use OpTypeIndReg
		switch upperInner {
		case "HL", "BC", "DE", "SP", "C",
			"A", "B", "D", "E", "H", "L":
			return nil, false
		}

		// Resolve the address
		addr, err := a.resolveValue(inner)
		if err != nil {
			return nil, false
		}

		return addr, true

	case OpTypeRelative:
		// For relative jumps, resolve target and calculate offset
		target, err := a.resolveValue(operand)
		if err != nil {
			return nil, false
		}

		// In pass 2, calculate actual offset
		if a.pass >= 2 {
			offset := target - a.currentAddr - 2
			if offset >= -128 && offset <= 127 {
				return int8(offset), true
			}
			// Out of JR range — return absolute target as int so
			// encodeJRRel can auto-promote JR → JP (3 bytes).
			return target, true
		}

		// In pass 1, just accept it (return absolute address)
		return target, true

	case OpTypeCondition:
		// Check if it's a valid condition code
		cond := strings.ToUpper(operand)
		if pattern.Constraint != "" && cond != pattern.Constraint {
			return nil, false
		}

		// Valid conditions
		validConds := []string{"NZ", "Z", "NC", "C", "PO", "PE", "P", "M"}
		for _, valid := range validConds {
			if cond == valid {
				return cond, true
			}
		}

		return nil, false

	case OpTypeIndIdx:
		// Check for (IX+d) or (IY+d) indexed addressing
		if !strings.HasPrefix(operand, "(") || !strings.HasSuffix(operand, ")") {
			return nil, false
		}
		inner := strings.TrimSpace(operand[1 : len(operand)-1])
		upper := strings.ToUpper(inner)

		// Check constraint (IX or IY)
		prefix := pattern.Constraint
		if prefix == "" {
			if strings.HasPrefix(upper, "IX") {
				prefix = "IX"
			} else if strings.HasPrefix(upper, "IY") {
				prefix = "IY"
			} else {
				return nil, false
			}
		}
		if !strings.HasPrefix(upper, prefix) {
			return nil, false
		}

		rest := strings.TrimSpace(inner[len(prefix):])
		if rest == "" {
			// (IX) = (IX+0)
			return int8(0), true
		}
		disp, ok := a.indexDisplacement(rest)
		if !ok {
			return nil, false
		}
		return disp, true

	case OpTypeIdxDisp:
		// Bare IX+d or IY+d without parentheses (used by LEA, PEA)
		upper := strings.ToUpper(strings.TrimSpace(operand))

		// Determine IX or IY
		var prefix string
		if strings.HasPrefix(upper, "IX") {
			prefix = "IX"
		} else if strings.HasPrefix(upper, "IY") {
			prefix = "IY"
		} else {
			return nil, false
		}

		rest := strings.TrimSpace(operand[len(prefix):])
		disp := int8(0)
		if rest != "" {
			// IX alone = IX+0
			d, ok := a.indexDisplacement(rest)
			if !ok {
				return nil, false
			}
			disp = d
		}

		// Return both the index register and displacement as an idxDisp struct
		return &idxDisp{Reg: prefix, Disp: disp}, true

	case OpTypeBit:
		// Parse bit number (0-7) — try literal first, then resolve EQU constants
		bit, err := strconv.Atoi(operand)
		if err != nil {
			// Try resolving as symbol (e.g., EQU constant)
			val, resolveErr := a.resolveValue(operand)
			if resolveErr != nil {
				return nil, false
			}
			bit = val
		}
		if bit < 0 || bit > 7 {
			return nil, false
		}
		return uint8(bit), true

	default:
		return nil, false
	}
}

// indexDisplacement evaluates the displacement part of (IX+d) / (IY+d):
// rest is the text after the register name, "+expr" or "-expr". The
// displacement may be any expression (symbols, arithmetic): "+ENT_X",
// "+OFF+1", "-SIZE". It must lie in -128..127, or be that value written as
// a 16-bit two's complement ($FF80..$FFFF), as numeric displacements were
// accepted before.
func (a *Assembler) indexDisplacement(rest string) (int8, bool) {
	if rest == "" || (rest[0] != '+' && rest[0] != '-') {
		return 0, false
	}
	// "0+expr" / "0-expr" keeps the sign attached to the first term only:
	// IX-SIZE+1 is -SIZE+1, not -(SIZE+1).
	val, err := a.EvaluateExpression("0" + rest)
	if err != nil {
		return 0, false
	}
	switch {
	case val >= -128 && val <= 127:
	case val >= 0xFF80 && val <= 0xFFFF:
		// 16-bit two's complement written out: IX+$FFFF = IX-1.
	default:
		return 0, false
	}
	return int8(val), true
}

// isIndexExpr reports whether the (upper-cased, trimmed) text inside
// parentheses addresses through IX or IY: "IX", "IY+5", "IX - SIZE". A
// symbol that merely starts with the letters (IXTAB) is a memory address.
func isIndexExpr(upper string) bool {
	if !strings.HasPrefix(upper, "IX") && !strings.HasPrefix(upper, "IY") {
		return false
	}
	if len(upper) == 2 {
		return true
	}
	switch upper[2] {
	case '+', '-', ' ', '\t':
		return true
	}
	return false
}

// parseReg8 parses an 8-bit register name (including undocumented IX/IY halves)
func parseReg8(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	switch s {
	case "A", "B", "C", "D", "E", "H", "L", "I", "R", "F",
		"IXH", "IXL", "IYH", "IYL":
		return s
	default:
		return ""
	}
}

// parseReg16 parses a 16-bit register name
func parseReg16(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	switch s {
	case "BC", "DE", "HL", "SP", "IX", "IY", "AF", "AF'":
		return s
	default:
		return ""
	}
}

// resolveValue resolves an operand to a numeric value
func (a *Assembler) resolveValue(operand string) (int, error) {
	// Use the expression evaluator which handles numbers, symbols, and arithmetic
	return a.EvaluateExpression(operand)
}
