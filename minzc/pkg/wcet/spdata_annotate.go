package wcet

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/z80asm"
)

// Annotations of the SP-as-data check (docs/SP_Data_Check.md), written as
// comments like "; @func":
//
//	; @sp data                  SP is data from the next instruction on
//	; @sp stack                 SP is a real stack from the next instruction on
//	; @sp tolerate [guard=N] REASON
//	                            the windows opened by this line's instruction
//	                            (or the next one) are tolerated
//	; @sp tolerate begin [guard=N] REASON ... ; @sp tolerate end
//	                            findings lying wholly between the two lines
//	                            are tolerated
//	; @sp entry di | ei         this entry is reached with interrupts
//	                            disabled | enabled
//	; @sp isr                   this entry is an interrupt handler (entered
//	                            with interrupts disabled)
//
// data and stack apply at the first instruction on a later line. tolerate,
// entry and isr apply to the instruction on their own line, or to the first
// instruction on a later line when their line has none.

// SPDirective is the comment word that starts an annotation of the check.
const SPDirective = "@sp"

// tolerance is a "@sp tolerate" annotation.
type tolerance struct {
	reason string
	guard  int // bytes below SP the program declares as scratch; 0 when not stated
	line   int
}

// tolRange is a "@sp tolerate begin ... end" range of source lines.
type tolRange struct {
	from, to int
	tolerance
}

// spMarks holds the parsed annotations, keyed by instruction address.
type spMarks struct {
	data, stack map[int]int // address -> annotation line
	tolerate    map[int]tolerance
	ranges      []tolRange
	entry       map[int]iffFact // declared interrupt state at an entry
	entryLine   map[int]int
	errs        []annotationError
}

type annotationError struct {
	line int
	msg  string
}

// isSPWord reports whether a comment word is meant as the directive: "@sp"
// itself, or "@sp" followed by punctuation ("@sp-data", "@sp:"), which is
// malformed. Words such as "@spline" are not directives.
func isSPWord(w string) (directive, malformed bool) {
	if w == SPDirective {
		return true, false
	}
	if strings.HasPrefix(w, SPDirective) && len(w) > len(SPDirective) {
		c := w[len(SPDirective)]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return true, true
		}
	}
	return false, false
}

// parseSPMarks reads every "@sp" annotation of the source.
func parseSPMarks(r *z80asm.Result, p *Program) *spMarks {
	m := &spMarks{data: map[int]int{}, stack: map[int]int{}, tolerate: map[int]tolerance{}, entry: map[int]iffFact{}, entryLine: map[int]int{}}
	// Instruction lines in source order.
	type insn struct {
		line, pc int
		data     bool
	}
	var lines []insn
	for _, l := range r.Listing {
		if len(l.Bytes) == 0 {
			continue
		}
		_, isNode := p.Nodes[l.Address]
		lines = append(lines, insn{l.LineNumber, l.Address, l.Directive != "" || !isNode})
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].line < lines[j].line })
	// at returns the instruction on line (same=true) or the first one after it.
	at := func(line int, same bool) (int, string) {
		for _, l := range lines {
			if l.line < line || (l.line == line && !same) {
				continue
			}
			if l.data {
				return -1, "data, not an instruction"
			}
			return l.pc, ""
		}
		return -1, "no instruction"
	}
	fail := func(line int, format string, args ...any) {
		m.errs = append(m.errs, annotationError{line, fmt.Sprintf(format, args...)})
	}
	var open *tolRange
	for _, note := range r.Notes {
		words := strings.Fields(note.Comment)
		k := -1
		for i, w := range words {
			if d, bad := isSPWord(w); d {
				if bad {
					fail(note.Line, "unknown annotation %q (write \"@sp <keyword>\")", w)
					k = -2
					break
				}
				k = i
				break
			}
		}
		if k < 0 {
			continue
		}
		args := words[k+1:]
		if len(args) == 0 {
			fail(note.Line, "@sp needs a keyword: data, stack, tolerate, entry or isr")
			continue
		}
		mark := func(same bool) (int, bool) {
			pc, why := at(note.Line, same && note.Body)
			if pc < 0 {
				fail(note.Line, "@sp %s marks %s", args[0], why)
				return 0, false
			}
			return pc, true
		}
		switch args[0] {
		case "data", "stack":
			if len(args) != 1 {
				fail(note.Line, "@sp %s takes no arguments", args[0])
				continue
			}
			if pc, ok := mark(false); ok {
				if args[0] == "data" {
					m.data[pc] = note.Line
				} else {
					m.stack[pc] = note.Line
				}
			}
		case "entry":
			if len(args) != 2 || (args[1] != "di" && args[1] != "ei") {
				fail(note.Line, "write \"@sp entry di\" or \"@sp entry ei\"")
				continue
			}
			if pc, ok := mark(true); ok {
				f := iffFact{v: iffOff, why: cause{k: cAnnot, pc: pc}}
				if args[1] == "ei" {
					f.v = iffOn
				}
				m.entry[pc] = f
				m.entryLine[pc] = note.Line
			}
		case "isr":
			if len(args) != 1 {
				fail(note.Line, "@sp isr takes no arguments")
				continue
			}
			if pc, ok := mark(true); ok {
				m.entry[pc] = iffFact{v: iffOff, why: cause{k: cAnnot, pc: pc}}
				m.entryLine[pc] = note.Line
			}
		case "tolerate":
			rest := args[1:]
			switch {
			case len(rest) > 0 && rest[0] == "end":
				if len(rest) != 1 {
					fail(note.Line, "@sp tolerate end takes no arguments")
					continue
				}
				if open == nil {
					fail(note.Line, "@sp tolerate end without begin")
					continue
				}
				open.to = note.Line
				m.ranges = append(m.ranges, *open)
				open = nil
			case len(rest) > 0 && rest[0] == "begin":
				t, ok := parseTolerance(rest[1:], note.Line, fail)
				if !ok {
					continue
				}
				if open != nil {
					fail(note.Line, "@sp tolerate begin inside the range begun at line %d", open.line)
					continue
				}
				open = &tolRange{from: note.Line, tolerance: t}
			default:
				t, ok := parseTolerance(rest, note.Line, fail)
				if !ok {
					continue
				}
				if pc, ok := mark(true); ok {
					m.tolerate[pc] = t
				}
			}
		default:
			fail(note.Line, "unknown @sp keyword %q (data, stack, tolerate, entry, isr)", args[0])
		}
	}
	if open != nil {
		fail(open.line, "@sp tolerate begin without end")
	}
	return m
}

// parseTolerance reads "[guard=N] REASON...". A guard below 2 bytes is an
// error: accepting an interrupt alone writes the 2-byte return address.
func parseTolerance(args []string, line int, fail func(int, string, ...any)) (tolerance, bool) {
	t := tolerance{line: line}
	if len(args) > 0 && strings.HasPrefix(args[0], "guard=") {
		n, err := strconv.Atoi(strings.TrimPrefix(args[0], "guard="))
		if err != nil {
			fail(line, "@sp tolerate: guard=%s is not a number of bytes", strings.TrimPrefix(args[0], "guard="))
			return t, false
		}
		if n < 2 {
			fail(line, "@sp tolerate: guard=%d is below 2 bytes; accepting an interrupt writes 2 bytes below SP", n)
			return t, false
		}
		t.guard = n
		args = args[1:]
	}
	t.reason = strings.Join(args, " ")
	if t.reason == "" && t.guard == 0 {
		fail(line, "@sp tolerate needs a reason or guard=N")
		return t, false
	}
	return t, true
}
