package z80asm

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"
)

// Line represents a parsed line from the source
type Line struct {
	Number    int
	Label     string
	Directive string
	Mnemonic  string
	Operands  []string
	Comment   string
	IsBlank   bool
	FromJRS   bool // true when expanded from JRS pseudo-instruction; pass 1 reserves 3 bytes
	// FakePair names the pseudo pair copy (e.g. "LD HL, DE") this line was
	// expanded from. The expansion copies two bytes; in eZ80 mode a pair is 24
	// bits wide, so the encoder refuses such lines instead of silently copying
	// only bits 0-15.
	FakePair string
	// Raw holds the body of a LUA ... ENDLUA block (Directive "LUA"),
	// unparsed: Lua text is not assembly.
	Raw string
}

// assemblyCommentIndex distinguishes comment delimiters from data bytes in
// quoted operands. Register primes (AF') are not string delimiters.
func assemblyCommentIndex(line string) int {
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote != 0 {
			if c == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == ';' {
			return i
		}
		if c == '"' || c == '\'' && (i == 0 || !assemblyIdentifierByte(line[i-1])) {
			quote = c
		}
	}
	return -1
}

func assemblyIdentifierByte(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_'
}

// ParseLine parses a single line of assembly
func ParseLine(line string, lineNum int) (*Line, error) {
	result := &Line{Number: lineNum}

	// Remove comments
	if idx := assemblyCommentIndex(line); idx >= 0 {
		result.Comment = strings.TrimSpace(line[idx+1:])
		line = line[:idx]
	}

	// Trim whitespace
	line = strings.TrimSpace(line)

	// Check if blank
	if line == "" {
		result.IsBlank = true
		return result, nil
	}

	// Check for label (ends with : OR contains : followed by more content)
	if strings.HasSuffix(line, ":") {
		result.Label = strings.TrimSuffix(line, ":")
		return result, nil
	}

	// Check for LABEL: INSTRUCTION pattern (label with colon followed by instruction)
	if colonIdx := strings.Index(line, ":"); colonIdx > 0 {
		// Make sure this isn't inside parentheses/brackets (like LD (IX+0), A or LD [IX+0], A)
		beforeColon := line[:colonIdx]
		if !strings.Contains(beforeColon, "(") && !strings.Contains(beforeColon, "[") && !strings.Contains(beforeColon, " ") {
			// This is a label with following content
			result.Label = beforeColon
			// Parse the rest of the line
			rest := strings.TrimSpace(line[colonIdx+1:])
			if rest != "" {
				// Recursively parse the rest as a new line
				restLine, err := ParseLine(rest, lineNum)
				if err != nil {
					return nil, err
				}
				// Copy directive/mnemonic/operands from rest
				result.Directive = restLine.Directive
				result.Mnemonic = restLine.Mnemonic
				result.Operands = restLine.Operands
			}
			return result, nil
		}
	}

	// Split into tokens
	tokens := strings.Fields(line)
	if len(tokens) == 0 {
		result.IsBlank = true
		return result, nil
	}

	// Check for LABEL EQU VALUE pattern
	if len(tokens) >= 3 && strings.ToUpper(tokens[1]) == "EQU" {
		result.Label = tokens[0]
		result.Directive = "EQU"
		// Everything after EQU is the value expression
		result.Operands = []string{strings.Join(tokens[2:], " ")}
		return result, nil
	}

	// Check if first token is a directive (starts with uppercase)
	if isDirective(tokens[0]) {
		result.Directive = strings.ToUpper(tokens[0])
		if len(tokens) > 1 {
			// Handle operands - could be comma-separated
			operandStr := strings.TrimSpace(line[len(tokens[0]):])
			result.Operands = parseOperands(operandStr)
		}
		return result, nil
	}

	// Otherwise it's a mnemonic
	result.Mnemonic = strings.ToUpper(tokens[0])
	if len(tokens) > 1 {
		// Handle operands
		operandStr := strings.TrimSpace(line[len(tokens[0]):])
		result.Operands = parseOperands(operandStr)
	}

	return result, nil
}

// isDirective checks if a token is a directive
func isDirective(token string) bool {
	upper := strings.ToUpper(token)
	directives := []string{
		"ORG", "END", "DB", "DEFB", "DW", "DEFW", "DW24", "DL", "DS", "DEFS", "EQU",
		"ALIGN", "INCLUDE", "INCBIN", "MACRO", "ENDM",
		".ASSUME", "ASSUME", // eZ80 ADL mode control
		"TARGET", "MODEL", // Platform-specific directives
		// sjasmplus directives (DISPLAY, ASSERT and DEVICE/SAVESNA are
		// implemented, the others refused with a reason)
		"DISPLAY", "ASSERT", "DEVICE", "SAVESNA", "ENDLUA",
		"SAVEBIN", "SAVETAP", "EMPTYTAP", "SAVETRD", "EMPTYTRD", "SAVEDEV", "SAVENEX",
		"SAVECPCSNA", "SAVECDT", "SAVE3DOS", "SAVEAMSDOS", "SAVEHOB",
	}
	for _, d := range directives {
		if upper == d {
			return true
		}
	}
	return false
}

// parseOperands splits operands by comma, handling parentheses and quoted strings
func parseOperands(operandStr string) []string {
	var operands []string
	var current strings.Builder
	parenDepth := 0
	inQuotes := false
	quoteChar := rune(0)

	bracketDepth := 0

	for _, ch := range operandStr {
		switch ch {
		case '"', '\'':
			if !inQuotes {
				inQuotes = true
				quoteChar = ch
				current.WriteRune(ch)
			} else if ch == quoteChar {
				inQuotes = false
				quoteChar = 0
				current.WriteRune(ch)
			} else {
				current.WriteRune(ch)
			}
		case '(':
			if !inQuotes {
				parenDepth++
			}
			current.WriteRune(ch)
		case ')':
			if !inQuotes {
				parenDepth--
			}
			current.WriteRune(ch)
		case '[':
			if !inQuotes {
				bracketDepth++
			}
			current.WriteRune(ch)
		case ']':
			if !inQuotes {
				bracketDepth--
			}
			current.WriteRune(ch)
		case ',':
			if parenDepth == 0 && bracketDepth == 0 && !inQuotes {
				operands = append(operands, strings.TrimSpace(current.String()))
				current.Reset()
			} else {
				current.WriteRune(ch)
			}
		default:
			current.WriteRune(ch)
		}
	}

	// Add last operand
	if current.Len() > 0 {
		operands = append(operands, strings.TrimSpace(current.String()))
	}

	return operands
}

// ParseSource parses a complete assembly source file
func ParseSource(source string) ([]*Line, error) {
	var lines []*Line
	scanner := bufio.NewScanner(strings.NewReader(source))
	// A line may be as long as the source (one data line of a large table):
	// the scanner's default 64 KB token limit refused such sources.
	scanner.Buffer(make([]byte, 0, 64*1024), len(source)+1)
	lineNum := 1

	for scanner.Scan() {
		text := scanner.Text()
		if opt, ok := luaBlockStart(text); ok {
			// LUA [pass] ... ENDLUA: the body is Lua, kept as raw text.
			start := lineNum
			var body []string
			closed := false
			for scanner.Scan() {
				lineNum++
				if isLuaBlockEnd(scanner.Text()) {
					closed = true
					break
				}
				body = append(body, scanner.Text())
			}
			if !closed {
				return nil, fmt.Errorf("line %d: LUA block without ENDLUA", start)
			}
			l := &Line{Number: start, Directive: "LUA", Raw: strings.Join(body, "\n")}
			if opt != "" {
				l.Operands = []string{opt}
			}
			lines = append(lines, l)
			lineNum++
			continue
		}
		for _, stmt := range splitStatements(text) {
			line, err := ParseLine(stmt, lineNum)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", lineNum, err)
			}
			lines = append(lines, line)
		}
		lineNum++
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}

	return lines, nil
}

// luaBlockStart recognises "LUA" / "LUA ALLPASS" (any case, after
// optional leading blanks) and returns the pass option.
func luaBlockStart(text string) (string, bool) {
	if idx := assemblyCommentIndex(text); idx >= 0 {
		text = text[:idx]
	}
	f := strings.Fields(text)
	if len(f) == 0 || len(f) > 2 || !strings.EqualFold(f[0], "LUA") {
		return "", false
	}
	if len(f) == 2 {
		return strings.ToUpper(f[1]), true
	}
	return "", true
}

func isLuaBlockEnd(text string) bool {
	if idx := assemblyCommentIndex(text); idx >= 0 {
		text = text[:idx]
	}
	f := strings.Fields(text)
	return len(f) == 1 && strings.EqualFold(f[0], "ENDLUA")
}

// splitStatements splits a source line at the colons that separate
// several statements (sjasmplus: "ld a,1 : ld b,a"). A leading label keeps
// its colon and stays with the first statement ("lbl: ld a,1 : ret" gives
// "lbl: ld a,1" and "ret"), so "lbl: EQU 5" still works. Colons in quotes,
// parentheses or the comment do not split. A line without such a colon is
// returned unchanged.
func splitStatements(text string) []string {
	code, comment := text, ""
	if idx := assemblyCommentIndex(text); idx >= 0 {
		code, comment = text[:idx], text[idx:]
	}
	var cuts []int
	depth := 0
	var quote byte
	for i := 0; i < len(code); i++ {
		c := code[i]
		if quote != 0 {
			if c == '\\' && i+1 < len(code) {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch {
		case c == '"' || c == '\'' && (i == 0 || !assemblyIdentifierByte(code[i-1])):
			quote = c
		case c == '(' || c == '[':
			depth++
		case c == ')' || c == ']':
			depth--
		case c == ':' && depth == 0:
			cuts = append(cuts, i)
		}
	}
	if len(cuts) == 0 {
		return []string{text}
	}
	var parts []string
	prev := 0
	for _, c := range cuts {
		parts = append(parts, code[prev:c])
		prev = c + 1
	}
	parts = append(parts, code[prev:])

	var out []string
	first := 0
	// A label: one identifier directly followed by the first colon
	// ("lbl:"; "nop : nop" is two statements).
	if lbl := strings.TrimLeft(parts[0], " \t"); lbl != "" && !strings.ContainsAny(lbl, " \t") {
		head := parts[0] + ":"
		if len(parts) > 1 {
			head += parts[1]
			first = 2
		} else {
			first = 1
		}
		out = append(out, head)
	}
	for _, p := range parts[first:] {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return []string{text}
	}
	if comment != "" {
		out[0] += comment
	}
	return out
}

// parseRegister parses a register name
func parseRegister(s string) (Register, bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	switch s {
	case "A":
		return RegA, true
	case "B":
		return RegB, true
	case "C":
		return RegC, true
	case "D":
		return RegD, true
	case "E":
		return RegE, true
	case "H":
		return RegH, true
	case "L":
		return RegL, true
	case "I":
		return RegI, true
	case "R":
		return RegR, true
	case "BC":
		return RegBC, true
	case "DE":
		return RegDE, true
	case "HL":
		return RegHL, true
	case "AF":
		return RegAF, true
	case "AF'":
		return RegAF, true // Handle shadow register notation
	case "SP":
		return RegSP, true
	case "IX":
		return RegIX, true
	case "IY":
		return RegIY, true
	// Undocumented IX/IY halves
	case "IXH":
		return RegIXH, true
	case "IXL":
		return RegIXL, true
	case "IYH":
		return RegIYH, true
	case "IYL":
		return RegIYL, true
	default:
		return RegNone, false
	}
}

// parseCondition parses a condition code
func parseCondition(s string) (Condition, bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	switch s {
	case "NZ":
		return CondNZ, true
	case "Z":
		return CondZ, true
	case "NC":
		return CondNC, true
	case "C":
		return CondC, true
	case "PO":
		return CondPO, true
	case "PE":
		return CondPE, true
	case "P":
		return CondP, true
	case "M":
		return CondM, true
	default:
		return CondNone, false
	}
}

// parseNumber parses a numeric value (decimal, hex with $/#/0x, binary, or character literal)
func parseNumber(s string) (int, error) {
	s = strings.TrimSpace(s)

	// Check for character literal 'X' or "X"
	if (strings.HasPrefix(s, "'") && strings.HasSuffix(s, "'") && len(s) >= 3) ||
		(strings.HasPrefix(s, "\"") && strings.HasSuffix(s, "\"") && len(s) >= 3) {
		content := s[1 : len(s)-1]
		if len(content) == 2 && content[0] == '\\' {
			switch content[1] {
			case 'n':
				return int('\n'), nil
			case 'r':
				return int('\r'), nil
			case 't':
				return int('\t'), nil
			case '\\':
				return int('\\'), nil
			case '\'':
				return int('\''), nil
			case '"':
				return int('"'), nil
			case '0':
				return 0, nil
			default:
				return int(content[1]), nil
			}
		} else if len(content) == 1 {
			return int(content[0]), nil
		} else {
			return 0, fmt.Errorf("character literal must be a single character: %s", s)
		}
	}

	// Check for hex prefixes
	if strings.HasPrefix(s, "$") {
		v, err := strconv.ParseUint(s[1:], 16, 32)
		return int(v), err
	} else if strings.HasPrefix(s, "#") {
		v, err := strconv.ParseUint(s[1:], 16, 32)
		return int(v), err
	} else if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		v, err := strconv.ParseUint(s[2:], 16, 32)
		return int(v), err
	} else if strings.HasPrefix(s, "%") {
		v, err := strconv.ParseUint(s[1:], 2, 32)
		return int(v), err
	}

	// Try decimal (handle negative numbers for two's complement)
	if strings.HasPrefix(s, "-") {
		val, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, err
		}
		return int(val & 0xFFFFFF), nil
	}
	val, err := strconv.ParseUint(s, 10, 32)
	return int(val), err
}

// normalizeBrackets converts bracket indirection [x] to parenthesized (x).
func normalizeBrackets(s string) string {
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		return "(" + s[1:len(s)-1] + ")"
	}
	return s
}

// isIndirect checks if operand is indirect addressing (HL), (nn), [HL], [nn], etc
func isIndirect(s string) bool {
	return (strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")")) ||
		(strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]"))
}

// stripIndirect removes parentheses/brackets from indirect operand
func stripIndirect(s string) string {
	if isIndirect(s) {
		return s[1 : len(s)-1]
	}
	return s
}
