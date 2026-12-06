package wcet

import "github.com/minz/minzc/pkg/z80effects"

// counterPreserved is condition 2 of a counter loop (counter.go) for a
// function whose stack discipline is proved (stack.go): instead of "no other
// instruction of the loop writes R" it requires that R holds the header's
// value V whenever a latch decrements it. That admits the common idiom of a
// counter saved around an inner loop or a call:
//
//	    LD B, 8
//	.outer:
//	    PUSH BC
//	    LD B, 16      ; or CALL work
//	.inner:
//	    ...
//	    DJNZ .inner
//	    POP BC        ; B is the outer counter again
//	    DJNZ .outer
//
// A forward dataflow over the loop, from the header to the latches, tracks
// two facts at each instruction: valid (R = V) and saved, the set of stack
// slots that hold V in R's half of a register pair. A slot is named by the
// stack depth right after the PUSH that writes it, and covers the two bytes
// at depths s-1 and s (stack.go: the depth before every instruction is a
// single number). Header: valid, nothing saved.
//
//   - PUSH P at depth d writes slot d+2: it holds V when P contains R and R
//     is valid; slots sharing a byte with it (depths can be odd after
//     INC SP / DEC SP) no longer do.
//   - POP P at depth d reads slot d: when P contains R, valid becomes "slot d
//     holds V". Slots d and deeper are dropped (they are below SP now).
//   - EX (SP),rr at depth d rewrites slot d: it and the slots sharing a byte
//     with it are dropped. INC SP drops the slots at and below the new top;
//     DEC SP writes nothing.
//   - CALL, CALL cc and RST at depth d push a return address into slot d+2
//     and the callee works below it: slots deeper than d are dropped, R is
//     no longer valid. Slots at depth d and above stay intact because the
//     callee keeps stack discipline itself (it is checked by the same rule; a
//     callee that fails makes this function unbounded, see summary.broken).
//   - Any other instruction that may write R, or whose effects are unknown,
//     makes R invalid.
//   - At a join both facts are intersected; the dataflow is iterated to its
//     fixed point (it only shrinks).
//
// Soundness: a stack slot is written only by PUSH, CALL, RST and EX (SP)
// (the report's assumption about stack memory, with interrupts off), and
// each of them is accounted for at the depth where it writes; so when POP P
// reads a slot in saved, every path to it last wrote the slot with a PUSH P
// of R = V, and the POP restores R = V. Hence R = V on entry to every latch
// decrement, which is all the trip-count argument of counter.go uses.
func (a *analyzer) counterPreserved(g *graph, l *loop, reg z80effects.Registers, controls, decs map[int]bool, depth map[int]int) bool {
	type state struct {
		valid bool
		saved uint64
	}
	slotBit := func(s int) uint64 {
		if s < 2 || s%2 != 0 || s/2-1 >= 64 {
			return 0
		}
		return 1 << uint(s/2-1)
	}
	// deeper keeps the slots at depths <= d.
	keepUpTo := func(saved uint64, d int) uint64 {
		var mask uint64
		for s := 2; s <= d && s/2-1 < 64; s += 2 {
			mask |= slotBit(s)
		}
		return saved & mask
	}
	// overlapping returns the slots sharing a byte with slot s (bytes s-1
	// and s): with INC SP / DEC SP depths can be odd.
	overlapping := func(s int) uint64 {
		return slotBit(s-1) | slotBit(s) | slotBit(s+1)
	}
	pairOp := pairOpcode(reg)
	in := map[int]state{l.head: {valid: true}}
	work := []int{l.head}
	for len(work) > 0 {
		pc := work[len(work)-1]
		work = work[:len(work)-1]
		n := a.p.Nodes[pc]
		st := in[pc]
		d, ok := depth[pc]
		if !ok {
			return false
		}
		generic := func() {
			if w, ok := a.writes(n); !ok || w&reg != 0 {
				st.valid = false
			}
		}
		switch n.Instr.Kind {
		case Seq:
			switch classifyStack(n.Bytes, a.p.nextExt) {
			case stackPush:
				st.saved &^= overlapping(d + 2)
				if st.valid && len(n.Bytes) == 1 && n.Bytes[0] == pairOp|0x04 {
					st.saved |= slotBit(d + 2)
				}
			case stackPop:
				if len(n.Bytes) == 1 && n.Bytes[0] == pairOp {
					st.valid = st.saved&slotBit(d) != 0
				} else {
					generic()
				}
				st.saved = keepUpTo(st.saved, d-2)
			case stackExchange:
				st.saved &^= overlapping(d)
				generic()
			case stackInc:
				st.saved = keepUpTo(st.saved, d-1)
			case stackDec:
			case stackWrite:
				return false
			default:
				generic()
			}
		case Call, CallCC, Restart:
			st.saved = keepUpTo(st.saved, d)
			st.valid = false
		default:
			generic()
			if _, ok := a.writes(n); !ok {
				st.saved = keepUpTo(st.saved, d)
			}
		}
		for _, e := range g.edges[pc] {
			if e.to < 0 || e.to == l.head || !l.members[e.to] {
				continue
			}
			old, seen := in[e.to]
			next := st
			if seen {
				next = state{valid: old.valid && st.valid, saved: old.saved & st.saved}
				if next == old {
					continue
				}
			}
			in[e.to] = next
			work = append(work, e.to)
		}
	}
	for pc := range controls {
		check := pc
		if a.p.Nodes[pc].Bytes[0] != 0x10 { // DEC r; JR NZ: the DEC must see V
			check = -1
			for dec := range decs {
				if a.p.Nodes[dec].Instr.Next == pc {
					check = dec
				}
			}
		}
		st, ok := in[check]
		if !ok || !st.valid {
			return false
		}
	}
	return true
}

// pairOpcode returns the POP opcode of the register pair that contains reg
// (the PUSH opcode is 4 more).
func pairOpcode(reg z80effects.Registers) byte {
	switch reg {
	case z80effects.B, z80effects.C:
		return 0xc1
	case z80effects.D, z80effects.E:
		return 0xd1
	case z80effects.H, z80effects.L:
		return 0xe1
	case z80effects.A:
		return 0xf1
	}
	return 0
}
