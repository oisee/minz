package wcet

import (
	"fmt"
	"sort"
	"strings"

	"github.com/minz/minzc/pkg/z80asm"
)

// Node is one decoded instruction of the image.
type Node struct {
	PC    int
	Bytes []byte
	Text  string // upper-case source text without label or comment
	Instr Instr
	Owner *Func
}

// Func is one function of the image: a "; fun NAME(" section of compiled
// code, or a label of a "; runtime:" section.
type Func struct {
	Name    string
	Entry   int
	Runtime bool
	Line    int // 1-based line of the "; fun" header in the source text (0 for runtime)
	// Alias is the function whose code this one's entry label names (an
	// "f EQU g" alias); its cost is the alias target's.
	Alias *Func
}

// Program is the decoded final image.
type Program struct {
	Origin  int
	Binary  []byte
	Nodes   map[int]*Node
	Funcs   []*Func
	Symbols map[string]int

	entries map[int]*Func
	labels  map[int]string
	// opcodeOwner maps every opcode byte (prefixes included) and every byte
	// of a control-transfer instruction to the instruction's address.
	timingBytes map[int]int
	// nextExt selects Z80N decoding (ED-prefixed extensions).
	nextExt bool
}

// Build decodes an assembled listing. source is the exact text given to the
// assembler (its line numbers are the listing's), r the assembler result,
// origin the address of the image's first byte, nextExt the Z80N switch.
func Build(source string, r *z80asm.Result, origin int, nextExt bool) (*Program, error) {
	p := &Program{Origin: origin, Binary: r.Binary, Nodes: map[int]*Node{}, Symbols: r.Symbols, entries: map[int]*Func{}, labels: map[int]string{}, timingBytes: map[int]int{}, nextExt: nextExt}
	owners := map[int]*Func{}
	var owner *Func
	runtime := false
	var pending []*Func // runtime labels whose address is known only from symbols
	for i, line := range strings.Split(source, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "; fun "):
			name, _, _ := strings.Cut(strings.TrimPrefix(line, "; fun "), "(")
			name = strings.TrimSpace(name)
			owner, runtime = nil, false
			pc, ok := r.Symbols[name]
			if !ok { // the emitter sanitizes names such as "safe_div?"
				pc, ok = r.Symbols[sanitize(name)]
			}
			if ok && name != "" {
				owner = &Func{Name: name, Entry: pc, Line: i + 1}
				p.Funcs = append(p.Funcs, owner)
			}
		case strings.HasPrefix(line, "; globals") || strings.HasPrefix(line, "; strings"):
			owner, runtime = nil, false
		case strings.HasPrefix(trimmed, "; runtime:"):
			owner, runtime = nil, true
		case runtime && line != "" && line[0] != ' ' && line[0] != '\t' && line[0] != ';' && line[0] != '.':
			if label, _, ok := strings.Cut(line, ":"); ok && !strings.ContainsAny(label, " \t") {
				if pc, ok := r.Symbols[label]; ok {
					owner = &Func{Name: label, Entry: pc, Runtime: true}
					pending = append(pending, owner)
				}
			}
		}
		owners[i+1] = owner
	}
	for _, line := range r.Listing {
		if len(line.Bytes) == 0 {
			continue
		}
		f := owners[line.LineNumber]
		source, _, _ := strings.Cut(line.SourceLine, ";")
		text := strings.ToUpper(strings.TrimSpace(source))
		// A leading label ends at the first colon; a colon inside an operand
		// (a string) is not one.
		if colon := strings.Index(text, ":"); colon >= 0 && !strings.ContainsAny(text[:colon], " \t\"'") {
			text = strings.TrimSpace(text[colon+1:])
		}
		mnemonic, _, _ := strings.Cut(text, " ")
		if IsData(mnemonic) {
			continue
		}
		in, err := Decode(line.Address, line.Bytes, mnemonic, nextExt)
		if err != nil {
			// Refused when reached, like any unmodelled encoding.
			in = Instr{Kind: Unsupported, Target: -1, Next: line.Address + len(line.Bytes)}
		} else if !supportedEncoding(line.Bytes) {
			in.Kind = Unsupported
		}
		p.Nodes[line.Address] = &Node{PC: line.Address, Bytes: line.Bytes, Text: text, Instr: in, Owner: f}
		opcodes := 1
		if b := line.Bytes[0]; b == 0xcb || b == 0xed || b == 0xdd || b == 0xfd {
			opcodes = 2
		}
		switch in.Kind {
		case Jump, JumpCC, Call, CallCC:
			opcodes = len(line.Bytes)
		}
		for k := 0; k < opcodes && k < len(line.Bytes); k++ {
			p.timingBytes[line.Address+k] = line.Address
		}
		if (line.Bytes[0] == 0xdd || line.Bytes[0] == 0xfd) && len(line.Bytes) == 4 && line.Bytes[1] == 0xcb {
			p.timingBytes[line.Address+3] = line.Address
		}
	}
	// A runtime label that labels no instruction (a table) is not a function.
	for _, f := range pending {
		if n := p.Nodes[f.Entry]; n != nil && n.Owner == f {
			p.Funcs = append(p.Funcs, f)
		}
	}
	// The function that owns the code at an address is its entry's function;
	// other headers naming the same address are aliases of it.
	for _, f := range p.Funcs {
		if n := p.Nodes[f.Entry]; n != nil && n.Owner == f {
			p.entries[f.Entry] = f
		}
	}
	for _, f := range p.Funcs {
		if g := p.entries[f.Entry]; g != nil && g != f {
			f.Alias = g
		} else if g == nil {
			if _, dup := p.entries[f.Entry]; !dup {
				p.entries[f.Entry] = f
			}
		}
	}
	names := make([]string, 0, len(r.Symbols))
	for name := range r.Symbols {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := names[i], names[j]
		if la, lb := strings.Contains(a, "."), strings.Contains(b, "."); la != lb {
			return la
		}
		if len(a) != len(b) {
			return len(a) < len(b)
		}
		return a < b
	})
	for _, name := range names {
		if _, ok := p.labels[r.Symbols[name]]; !ok {
			p.labels[r.Symbols[name]] = name
		}
	}
	return p, nil
}

// Func returns the function with the given name.
func (p *Program) Func(name string) *Func {
	for _, f := range p.Funcs {
		if f.Name == name {
			return f
		}
	}
	return nil
}

// label names an address for messages: its label if it has one.
// The assembler qualifies local labels with their scope ("f.f_loop1"); the
// message uses the spelling of the source (".f_loop1"). An unlabelled
// instruction is named by its offset from its function's entry.
func (p *Program) label(pc int) string {
	if l, ok := p.labels[pc]; ok {
		if i := strings.Index(l, "."); i > 0 {
			l = l[i:]
		}
		return l
	}
	if n := p.Nodes[pc]; n != nil && n.Owner != nil {
		return fmt.Sprintf("%s+%d", n.Owner.Name, pc-n.Owner.Entry)
	}
	return fmt.Sprintf("$%04X", pc)
}

// sanitize mirrors the emitter's label spelling of a function name.
func sanitize(name string) string {
	b := []byte(name)
	for i, c := range b {
		if c != '_' && (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			b[i] = '_'
		}
	}
	return string(b)
}
