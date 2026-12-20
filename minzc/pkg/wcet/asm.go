package wcet

import (
	"fmt"
	"sort"
	"strings"

	"github.com/minz/minzc/pkg/z80asm"
)

// FuncDirective marks a function entry in hand-written assembly: a comment
// "; @func" on a label's line, or on a comment line before it.
const FuncDirective = "@func"

// BuildAsm decodes an image assembled by mza from hand-written assembly
// (mza --emit-costs, docs/Cost_Report.md "Assembly sources"). There are no
// "; fun" headers; the function entries are
//
//   - every label marked with "; @func" (on its line, or on comment lines
//     directly before it),
//   - every target of CALL nn / CALL cc,nn that is an instruction of the
//     image, and
//   - the program entry (END label, else the first ORG) if it is an
//     instruction.
//
// A function's code is every instruction reachable from its entry by
// jumps, branches, fall-through and the return point of calls, without
// entering another entry (a jump or fall-through into an entry is a tail
// call). Code reachable from two entries belongs to both: each function is
// analysed over its own reachable code, which contains every instruction any
// of its executions can run before it returns or tail-calls.
//
// Stack discipline is checked for every function (stack.go). The returned
// warnings name misplaced directives.
func BuildAsm(r *z80asm.Result, nextExt bool) (*Program, []string, error) {
	// The image as memory: listing bytes at their addresses, so that byte
	// matching (checked helpers) reads what is at an address even when ORG
	// moves backwards.
	memory := make([]byte, 0x10000)
	for _, line := range r.Listing {
		for k, b := range line.Bytes {
			if line.Address+k >= 0 && line.Address+k < len(memory) {
				memory[line.Address+k] = b
			}
		}
	}
	p := &Program{Origin: 0, Binary: memory, Nodes: map[int]*Node{}, Symbols: r.Symbols, entries: map[int]*Func{}, labels: map[int]string{}, timingBytes: map[int]int{}, nextExt: nextExt, Mode: "mza", owned: map[*Func]map[int]bool{}, stackCheck: true}
	for _, line := range r.Listing {
		if len(line.Bytes) == 0 || line.Directive != "" {
			continue
		}
		source, _, _ := strings.Cut(line.SourceLine, ";")
		text := strings.ToUpper(strings.TrimSpace(source))
		if colon := strings.Index(text, ":"); colon >= 0 && !strings.ContainsAny(text[:colon], " \t\"'") {
			text = strings.TrimSpace(text[colon+1:])
		}
		mnemonic, _, _ := strings.Cut(text, " ")
		if IsData(mnemonic) {
			continue
		}
		p.addNode(line.Address, line.Bytes, text, mnemonic, nil, line.LineNumber)
	}
	labelsAt := map[int][]string{}
	for name, pc := range r.Symbols {
		labelsAt[pc] = append(labelsAt[pc], name)
	}
	p.indexLabels()

	var warnings []string
	type entry struct {
		pc     int
		name   string
		marked bool
	}
	var found []entry
	for i, note := range r.Notes {
		if !hasDirective(note.Comment) {
			continue
		}
		label := note.Label
		// A directive on a comment-only line applies to the label on the
		// next line, across further comment lines (no blank line between).
		for j := i + 1; label == "" && !note.Body && j < len(r.Notes); j++ {
			next := r.Notes[j]
			if next.Line != r.Notes[j-1].Line+1 {
				break // a blank line, code or data in between
			}
			if next.Label != "" {
				label = next.Label
				break
			}
			if next.Body {
				break
			}
		}
		pc, ok := r.Symbols[label]
		if label == "" || !ok {
			warnings = append(warnings, fmt.Sprintf("line %d: %s does not mark a label", note.Line, FuncDirective))
			continue
		}
		if p.Nodes[pc] == nil {
			warnings = append(warnings, fmt.Sprintf("line %d: %s marks %s, which labels no instruction", note.Line, FuncDirective, label))
			continue
		}
		found = append(found, entry{pc, label, true})
	}
	addrs := make([]int, 0, len(p.Nodes))
	for pc := range p.Nodes {
		addrs = append(addrs, pc)
	}
	sort.Ints(addrs)
	for _, pc := range addrs {
		n := p.Nodes[pc]
		if (n.Instr.Kind == Call || n.Instr.Kind == CallCC) && n.Instr.Target >= 0 && p.Nodes[n.Instr.Target] != nil {
			found = append(found, entry{n.Instr.Target, entryName(labelsAt[n.Instr.Target], n.Instr.Target), false})
		}
	}
	if p.Nodes[r.EntryPoint] != nil {
		found = append(found, entry{r.EntryPoint, entryName(labelsAt[r.EntryPoint], r.EntryPoint), false})
	}
	for _, e := range found {
		if g := p.entries[e.pc]; g != nil {
			g.Marked = g.Marked || e.marked
			continue
		}
		f := &Func{Name: e.name, Entry: e.pc, Marked: e.marked}
		p.entries[e.pc] = f
		p.Funcs = append(p.Funcs, f)
	}
	sort.SliceStable(p.Funcs, func(i, j int) bool { return p.Funcs[i].Entry < p.Funcs[j].Entry })
	for _, f := range p.Funcs {
		p.owned[f] = p.ownCode(f)
	}
	for _, pc := range addrs {
		for _, f := range p.Funcs {
			if p.owned[f][pc] {
				p.Nodes[pc].Owner = f
				break
			}
		}
	}
	return p, warnings, nil
}

// hasDirective reports whether a comment holds the "@func" directive as a
// word of its own.
func hasDirective(comment string) bool {
	for _, w := range strings.Fields(comment) {
		if w == FuncDirective {
			return true
		}
	}
	return false
}

// entryName picks a function name among the labels of an address: a global
// label before a scope-qualified local one, then the shortest, then
// alphabetical.
func entryName(labels []string, pc int) string {
	if len(labels) == 0 {
		return fmt.Sprintf("$%04X", pc)
	}
	sorted := append([]string(nil), labels...)
	sort.Slice(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if la, lb := strings.Contains(a, "."), strings.Contains(b, "."); la != lb {
			return !la
		}
		if len(a) != len(b) {
			return len(a) < len(b)
		}
		return a < b
	})
	return sorted[0]
}

// ownCode returns the instructions reachable from f's entry without entering
// another function's entry. It follows the same transfers as raw: fall-through,
// branch targets, the return point of calls and restarts.
func (p *Program) ownCode(f *Func) map[int]bool {
	own := map[int]bool{}
	stack := []int{f.Entry}
	for len(stack) > 0 {
		pc := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		n := p.Nodes[pc]
		if own[pc] || n == nil {
			continue
		}
		if g := p.entries[pc]; g != nil && g != f {
			continue
		}
		own[pc] = true
		in := n.Instr
		switch in.Kind {
		case Seq, RetCC, Call, CallCC, Restart, BlockRepeat:
			stack = append(stack, in.Next)
		case Jump:
			stack = append(stack, in.Target)
		case JumpCC:
			stack = append(stack, in.Target, in.Next)
		}
	}
	return own
}
