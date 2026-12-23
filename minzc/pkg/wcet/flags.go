package wcet

import (
	"github.com/minz/minzc/pkg/disasm"
	"github.com/minz/minzc/pkg/z80effects"
	"github.com/minz/minzc/pkg/z80n"
)

// Known flag values (Facts.FlagPrune, docs/Exact_Time.md).
//
// A forward analysis over one function proves which of the four tested
// flags (S, Z, P/V, C) hold a known value before each instruction. A
// conditional jump, return or call fixes its flag on each arm: the taken
// arm has the condition true, the fall-through arm false. An instruction
// clears what it may write (effects from its bytes, pkg/z80effects); SCF
// sets C. Calls, restarts and unknown encodings clear everything. At a
// join only the values every predecessor agrees on survive. Paths are
// those of the unpruned graph, so the result holds on every execution.

// flagState is a set of flags with known values: bits in mask are known,
// their values are the same bits of val.
type flagState struct {
	mask, val byte
}

func (s flagState) meet(o flagState) flagState {
	m := s.mask & o.mask &^ (s.val ^ o.val)
	return flagState{mask: m, val: s.val & m}
}

func (s flagState) set(bit byte, v bool) flagState {
	s.mask |= bit
	if v {
		s.val |= bit
	} else {
		s.val &^= bit
	}
	return s
}

// Flag bits of the F register tested by conditions.
const (
	flagS  byte = 0x80
	flagZ  byte = 0x40
	flagPV byte = 0x04
	flagC  byte = 0x01
)

// branchCondition returns the flag a conditional jump, return or call tests
// and the value that takes its branch. ok is false for every other
// instruction, DJNZ included.
func branchCondition(b []byte) (bit byte, want bool, ok bool) {
	if len(b) == 0 {
		return 0, false, false
	}
	c := b[0]
	var cc byte
	switch {
	case c == 0x20 || c == 0x28 || c == 0x30 || c == 0x38: // JR cc
		cc = (c >> 3) & 3
	case c&0xc7 == 0xc0 || c&0xc7 == 0xc2 || c&0xc7 == 0xc4: // RET, JP, CALL cc
		cc = (c >> 3) & 7
	default:
		return 0, false, false
	}
	bits := [4]byte{flagZ, flagC, flagPV, flagS}
	return bits[cc>>1], cc&1 == 1, true
}

// effect returns the register and flag effects of n, read from its bytes.
// ok is false when they are not known.
func (a *analyzer) effect(n *Node) (z80effects.Effect, bool) {
	b := n.Bytes
	if len(b) == 0 {
		return z80effects.Effect{}, false
	}
	if a.p.nextExt && len(b) >= 2 && b[0] == 0xed && z80n.Lookup(b[1]) != nil {
		return z80effects.Effect{}, false
	}
	text, size := disasm.Disasm(b, uint16(n.PC))
	if size != len(b) {
		return z80effects.Effect{}, false
	}
	e := z80effects.Instruction(text)
	return e, e.Known
}

// flagTransfer is the state after n executes (before its arm is chosen).
func (a *analyzer) flagTransfer(n *Node, in flagState) flagState {
	switch n.Instr.Kind {
	case Call, CallCC, Restart, Unsupported, JumpIndirect, Halt, BlockRepeat:
		return flagState{}
	}
	e, ok := a.effect(n)
	if !ok {
		return flagState{}
	}
	out := in
	out.mask &^= e.FlagsWrite
	out.val &= out.mask
	switch {
	case len(n.Bytes) == 1 && n.Bytes[0] == 0x37: // SCF
		out = out.set(flagC, true)
	case len(n.Bytes) == 1 && n.Bytes[0] == 0x3f && in.mask&flagC != 0: // CCF
		out = out.set(flagC, in.val&flagC == 0)
	default:
		out = logicFlags(n.Bytes, out)
	}
	return out
}

// logicFlags adds the flag values the Z80 manual defines for the logic
// instructions: AND, OR and XOR reset C (every operand: register, (HL),
// (IX+d), (IY+d), immediate). With A as its own operand the result is
// known too: XOR A and SUB A give 0 (Z set, S reset; P/V set by XOR as
// parity, reset by SUB as overflow, C reset), CP A compares equal (Z set,
// S, P/V and C reset).
func logicFlags(b []byte, out flagState) flagState {
	if len(b) == 0 {
		return out
	}
	op := b[0]
	if (op == 0xdd || op == 0xfd) && len(b) == 3 {
		op = b[1] // AND/OR/XOR (IX+d)
	}
	alu := -1 // ALU operation: 2 SUB, 4 AND, 5 XOR, 6 OR, 7 CP
	reg := -1 // its register operand (7 = A), -1 for others
	switch {
	case op >= 0x80 && op <= 0xbf:
		alu, reg = int(op>>3)&7, int(op&7)
		if op != b[0] {
			reg = -1 // (IX+d)
		}
	case op&0xc7 == 0xc6 && len(b) == 2 && op == b[0]: // ALU n
		alu = int(op>>3) & 7
	}
	switch alu {
	case 4, 5, 6:
		out = out.set(flagC, false)
	}
	if reg == 7 {
		switch alu {
		case 5: // XOR A
			out = out.set(flagZ, true).set(flagS, false).set(flagPV, true)
		case 2, 7: // SUB A, CP A
			out = out.set(flagZ, true).set(flagS, false).set(flagPV, false).set(flagC, false)
		}
	}
	return out
}

// flagEdges returns the state on each of n's unpruned edges, in rawAll order.
func (a *analyzer) flagEdges(f *Func, n *Node, in flagState) []flagState {
	es := a.rawAll(f, n)
	out := a.flagTransfer(n, in)
	states := make([]flagState, len(es))
	bit, want, cond := branchCondition(n.Bytes)
	for i := range es {
		states[i] = out
		if cond && len(es) == 2 && n.Instr.Conditional() {
			// rawAll lists the taken arm first.
			states[i] = out.set(bit, (i == 0) == want)
		}
	}
	return states
}

// flagsIn returns the known flags before each instruction of f.
func (a *analyzer) flagsIn(f *Func) map[int]flagState {
	if m, ok := a.known[f]; ok {
		return m
	}
	if a.known == nil {
		a.known = map[*Func]map[int]flagState{}
	}
	in := map[int]flagState{f.Entry: {}}
	work := []int{f.Entry}
	for len(work) > 0 {
		pc := work[len(work)-1]
		work = work[:len(work)-1]
		n := a.p.Nodes[pc]
		if n == nil || !a.p.owns(f, pc) {
			continue
		}
		es := a.rawAll(f, n)
		states := a.flagEdges(f, n, in[pc])
		for i, e := range es {
			if e.to < 0 || !a.p.owns(f, e.to) {
				continue
			}
			old, seen := in[e.to]
			next := states[i]
			if seen {
				next = old.meet(next)
				if next == old {
					continue
				}
			}
			in[e.to] = next
			work = append(work, e.to)
		}
	}
	a.known[f] = in
	return in
}

// knownArm reports, for a conditional instruction, whether its flag is
// known: taken tells which arm runs.
func (a *analyzer) knownArm(f *Func, n *Node) (taken bool, ok bool) {
	if !n.Instr.Conditional() {
		return false, false
	}
	bit, want, cond := branchCondition(n.Bytes)
	if !cond {
		return false, false
	}
	s, seen := a.flagsIn(f)[n.PC]
	if !seen || s.mask&bit == 0 {
		return false, false
	}
	return (s.val&bit != 0) == want, true
}

// pruneByFlags drops the arm of n that its known flag rules out.
func (a *analyzer) pruneByFlags(f *Func, n *Node, es []edge) []edge {
	if len(es) != 2 {
		return es
	}
	taken, ok := a.knownArm(f, n)
	if !ok {
		return es
	}
	if taken {
		return es[:1]
	}
	return es[1:]
}
