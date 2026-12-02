package mir2

import "strings"

// Rotated counter tests.
//
// A down-counted loop `while cnt != 0 { ...; cnt = cnt - 1 }` ends its latch
// with DEC r, and the rotated copy of the header then tests r for zero again:
// LD A,r / AND A (with a save of a live A around it) before JR NZ. DEC r has
// already set Z exactly as that test would, so when nothing between the DEC
// and the copy writes the flags or r, and the copy's branches read Z only,
// the test is dropped. The A load it drops goes to a register no value of
// the successors lives in (enterBlockState starts their emission with no
// register contents known), and the save around it moves A to a scratch
// register and back.

// zeroTestedReg matches the start of a rotated header copy (code lines,
// comments removed) against the zero tests the emitter writes: LD A,r / AND A
// (or OR A); the same between LD x,y and LD A,x, where the emitter saves a
// live A to a scratch x (or stages there the value A takes at the header,
// y); INC r / DEC r. It returns the tested register (or ""), how many lines
// the test takes, and what must remain of it once dropped: the load of y
// into A.
func zeroTestedReg(code []string) (r string, n int, keep string) {
	scratch, src, at := "", "", 0
	if len(code) > 0 && strings.HasPrefix(code[0], "LD ") {
		dst, y, ok := strings.Cut(strings.TrimPrefix(code[0], "LD "), ", ")
		if ok && dst != "A" && byteRegPair(dst) != "" && !strings.Contains(y, ",") {
			scratch, src, at = dst, y, 1
		}
	}
	if len(code) < at+2 {
		return "", 0, ""
	}
	if scratch == "" {
		if r, ok := strings.CutPrefix(code[0], "INC "); ok && code[1] == "DEC "+r && byteRegPair(r) != "" && r != "A" {
			return r, 2, ""
		}
	}
	r, ok := strings.CutPrefix(code[at], "LD A, ")
	if !ok || r == "A" || r == scratch || byteRegPair(r) == "" || code[at+1] != "AND A" && code[at+1] != "OR A" {
		return "", 0, ""
	}
	if scratch == "" {
		return r, 2, ""
	}
	if len(code) < 4 || code[3] != "LD A, "+scratch {
		return "", 0, ""
	}
	if src != "A" {
		keep = "    LD A, " + src + "\n"
	}
	return r, 4, keep
}

// byteRegPair returns the pair holding byte register r ("" if r is not one).
func byteRegPair(r string) string {
	switch r {
	case "B", "C":
		return "BC"
	case "D", "E":
		return "DE"
	case "H", "L":
		return "HL"
	case "IXH", "IXL":
		return "IX"
	case "IYH", "IYL":
		return "IY"
	case "A":
		return "AF"
	}
	return ""
}

// branchesReadZOnly reports whether every conditional transfer in text tests
// Z or NZ.
func branchesReadZOnly(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		c := strings.TrimSpace(strings.SplitN(line, ";", 2)[0])
		if c == "" {
			continue
		}
		f := strings.Fields(strings.ToUpper(strings.ReplaceAll(c, ",", " ")))
		switch f[0] {
		case "JR", "JRS", "JP", "RET", "CALL":
			if len(f) >= 2 && (f[0] == "RET" || len(f) >= 3) {
				if f[1] != "Z" && f[1] != "NZ" {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}

// latchSetsZeroOf reports whether the emitted text ends, after its last flag
// write, with DEC r or INC r and nothing after it that writes r or the flags
// or is a label.
func latchSetsZeroOf(text, r string) bool {
	pair := byteRegPair(r)
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-24; i-- {
		line := lines[i]
		c := strings.TrimSpace(strings.SplitN(line, ";", 2)[0])
		if c == "" {
			continue
		}
		if !strings.HasPrefix(line, "    ") || strings.HasSuffix(c, ":") {
			return false // a label: another path joins here
		}
		u := strings.ToUpper(c)
		mn, ops, _ := strings.Cut(u, " ")
		ops = strings.TrimSpace(ops)
		dst, _, _ := strings.Cut(ops, ",")
		dst = strings.TrimSpace(dst)
		writes := func(d string) bool {
			return d == r || d == pair
		}
		switch mn {
		case "DEC", "INC":
			if ops == r {
				return true
			}
			switch ops {
			case "BC", "DE", "HL", "SP", "IX", "IY":
				if ops == pair {
					return false
				}
				continue // a pair step leaves the flags
			}
			return false
		case "LD", "LEA":
			if ops == "A, I" || ops == "A, R" || writes(dst) {
				return false
			}
		case "PUSH":
		case "POP":
			if ops == "AF" || ops == pair {
				return false
			}
		case "EX":
			if ops != "DE, HL" || pair == "DE" || pair == "HL" {
				return false
			}
		default:
			return false
		}
	}
	return false
}

// dropRedundantZeroTest returns the rotated copy without its test when the
// latch text emitted so far already set Z for the tested register, and the
// new length of its test part.
func dropRedundantZeroTest(latch, text string, testLen int) (string, int) {
	var code, lines []string
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if c := strings.TrimSpace(strings.SplitN(line, ";", 2)[0]); c != "" {
			code = append(code, strings.ToUpper(c))
			lines = append(lines, line)
		}
	}
	r, n, keep := zeroTestedReg(code)
	if r == "" {
		return text, testLen
	}
	rest := strings.Join(lines[n:], "\n") + "\n"
	if !branchesReadZOnly(rest) || !latchSetsZeroOf(latch, r) {
		return text, testLen
	}
	return keep + rest, len(keep)
}
