package wcet

import (
	"github.com/minz/minzc/pkg/disasm"
	"github.com/minz/minzc/pkg/z80effects"
	"github.com/minz/minzc/pkg/z80n"
)

// Counter loops: a trip count proved from the image alone.
//
// A natural loop is a counter loop of the 8-bit register R when
//
//  1. every back edge is a latch: DJNZ to the header (R = B), or JR NZ / JP NZ
//     to the header whose only predecessor is a DEC R placed directly before
//     it, and the latch's fall-through leaves the loop;
//  2. no other instruction of the loop writes R (register effects from the
//     disassembled bytes, pkg/z80effects; an instruction whose effects are
//     unknown, a CALL, RST, indirect jump, HALT or block repeat refuses);
//  3. every entry into the header comes from outside the loop along paths on
//     which the last write to R is a load of the same constant (LD r,n or
//     LD rr,nn) whose immediate no absolute store patches, and which do not
//     start at the function's entry.
//
// Then the header runs with R = n, n-1, ... (n = 256 for a zero load): each
// pass from the header to a back edge executes exactly one latch decrement
// (any other decrement belongs to a latch whose fall-through leaves the loop),
// and a back edge is taken only while the decremented R is non-zero. So the
// header runs at most n times per entry and the back edges are taken at most
// n-1 times. When every exit of the loop is a latch fall-through, the loop
// runs exactly n times.
//
// The compiler's inline divide (".div8_N", ".div16_N") and 16-bit multiply
// ("_m16_N_lp", "_m16b_N_lp") loops have this shape, and so does hand-written
// assembly in the same form.

type counterProof struct {
	trips    int64
	controls map[int]bool // latch branch addresses: their fall-through exits
}

// counterLoop proves loop l a counter loop, or reports false.
func (a *analyzer) counterLoop(f *Func, g *graph, l *loop) (counterProof, bool) {
	none := counterProof{}
	if l.head == f.Entry {
		return none, false
	}
	var reg z80effects.Registers
	controls := map[int]bool{}
	decs := map[int]bool{}
	for pc := range l.members {
		for _, e := range g.edges[pc] {
			if e.to != l.head {
				continue
			}
			r, dec, ok := a.latch(g, l, pc)
			if !ok || reg != 0 && r != reg {
				return none, false
			}
			reg = r
			controls[pc] = true
			if dec >= 0 {
				decs[dec] = true
			}
		}
	}
	if reg == 0 {
		return none, false
	}
	if depth := a.depth[f]; depth != nil {
		if !a.counterPreserved(g, l, reg, controls, decs, depth) {
			return none, false
		}
	} else {
		for pc := range l.members {
			if controls[pc] || decs[pc] {
				continue
			}
			w, ok := a.writes(a.p.Nodes[pc])
			if !ok || w&reg != 0 {
				return none, false
			}
		}
	}
	trips := int64(-1)
	for _, p := range g.preds[l.head] {
		if l.members[p] {
			continue
		}
		n, ok := a.enteringConstant(f, g, l, p, reg)
		if !ok || trips >= 0 && n != trips {
			return none, false
		}
		trips = n
	}
	if trips < 0 {
		return none, false
	}
	return counterProof{trips: trips, controls: controls}, true
}

// latch checks that the back edge from pc is a counted latch and returns the
// counter register and the address of its DEC (-1 for DJNZ).
func (a *analyzer) latch(g *graph, l *loop, pc int) (z80effects.Registers, int, bool) {
	n := a.p.Nodes[pc]
	if n == nil || n.Instr.Kind != JumpCC || n.Instr.Target != l.head {
		return 0, -1, false
	}
	// The fall-through must leave the loop.
	for _, e := range g.edges[pc] {
		if e.to != l.head && e.to >= 0 && l.members[e.to] {
			return 0, -1, false
		}
	}
	if n.Instr.Next == l.head {
		return 0, -1, false
	}
	switch n.Bytes[0] {
	case 0x10: // DJNZ
		return z80effects.B, -1, true
	case 0x20, 0xc2: // JR NZ / JP NZ
	default:
		return 0, -1, false
	}
	preds := g.preds[pc]
	if len(preds) != 1 {
		return 0, -1, false
	}
	d := a.p.Nodes[preds[0]]
	if d == nil || !l.members[d.PC] || d.Instr.Kind != Seq || d.Instr.Next != pc || len(d.Bytes) != 1 {
		return 0, -1, false
	}
	r, ok := byteRegister(d.Bytes[0], 0x05) // DEC r
	if !ok {
		return 0, -1, false
	}
	return r, d.PC, true
}

// byteRegister decodes the 8-bit register of an unprefixed "op r" encoding
// with r in bits 3-5 (base is the encoding for B); (HL) is not a register.
func byteRegister(op, base byte) (z80effects.Registers, bool) {
	if op&0xc7 != base {
		return 0, false
	}
	switch (op >> 3) & 7 {
	case 0:
		return z80effects.B, true
	case 1:
		return z80effects.C, true
	case 2:
		return z80effects.D, true
	case 3:
		return z80effects.E, true
	case 4:
		return z80effects.H, true
	case 5:
		return z80effects.L, true
	case 7:
		return z80effects.A, true
	}
	return 0, false
}

// constantLoad returns the value an unpatched LD r,n or LD rr,nn at n puts
// in reg.
func (a *analyzer) constantLoad(n *Node, reg z80effects.Registers) (int64, bool) {
	b := n.Bytes
	var v byte
	switch {
	case len(b) == 2:
		r, ok := byteRegister(b[0], 0x06)
		if !ok || r != reg {
			return 0, false
		}
		v = b[1]
	case len(b) == 3 && (b[0] == 0x01 || b[0] == 0x11 || b[0] == 0x21):
		pair := [...][2]z80effects.Registers{{z80effects.B, z80effects.C}, {z80effects.D, z80effects.E}, {z80effects.H, z80effects.L}}[b[0]>>4]
		hi, lo := pair[0], pair[1]
		switch reg {
		case hi:
			v = b[2]
		case lo:
			v = b[1]
		default:
			return 0, false
		}
	default:
		return 0, false
	}
	if a.patchedRange(n.PC+1, len(b)-1) {
		return 0, false
	}
	if v == 0 {
		return 256, true
	}
	return int64(v), true
}

// enteringConstant follows every path backwards from p, the source of an
// entry edge into the loop, to the last write of reg, which must be a load of
// one constant on all of them.
func (a *analyzer) enteringConstant(f *Func, g *graph, l *loop, p int, reg z80effects.Registers) (int64, bool) {
	value := int64(-1)
	seen := map[int]bool{}
	stack := []int{p}
	for len(stack) > 0 {
		pc := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[pc] {
			continue
		}
		seen[pc] = true
		if l.members[pc] {
			return 0, false
		}
		n := a.p.Nodes[pc]
		if n == nil || !a.p.owns(f, pc) {
			return 0, false
		}
		if v, ok := a.constantLoad(n, reg); ok {
			if value >= 0 && v != value {
				return 0, false
			}
			value = v
			continue
		}
		w, ok := a.writes(n)
		if !ok || w&reg != 0 || pc == f.Entry {
			return 0, false
		}
		stack = append(stack, g.preds[pc]...)
	}
	return value, value >= 0
}

// writes returns the registers instruction n may write. ok is false when
// that is not known: calls, restarts, indirect jumps, HALT, block repeats,
// unmodelled encodings and anything the effect model does not know.
func (a *analyzer) writes(n *Node) (z80effects.Registers, bool) {
	if n == nil {
		return 0, false
	}
	switch n.Instr.Kind {
	case Jump, JumpCC:
		if n.Bytes[0] == 0x10 { // DJNZ
			return z80effects.B, true
		}
		return 0, true
	case Ret, RetCC, RetInterrupt:
		return z80effects.SP, true
	case Seq:
		return seqWrites(n.Bytes, a.p.nextExt)
	}
	return 0, false
}

// seqWrites returns the registers a fall-through instruction may write, from
// its bytes: disassembly (pkg/disasm) read by the effect model
// (pkg/z80effects). TestSeqWritesMatchesEmulator checks every opcode of
// every prefix against the emulator.
func seqWrites(b []byte, nextExt bool) (z80effects.Registers, bool) {
	if len(b) == 0 {
		return 0, false
	}
	if nextExt && len(b) >= 2 && b[0] == 0xed && z80n.Lookup(b[1]) != nil {
		return 0, false // Z80N extension: not decoded by the plain disassembler
	}
	text, size := disasm.Disasm(b, 0)
	if size != len(b) {
		return 0, false
	}
	e := z80effects.Instruction(text)
	if !e.Known || e.Flow != z80effects.Fallthrough {
		return 0, false
	}
	w := e.Writes
	switch {
	case len(b) == 1 && (b[0] == 0xb7 || b[0] == 0xa7): // OR A, AND A: A keeps its value
		w &^= z80effects.A
	case len(b) == 1 && b[0]&0xc0 == 0x40 && b[0]&7 == (b[0]>>3)&7 && b[0] != 0x76: // LD r,r
		w = 0
	}
	return w, true
}
