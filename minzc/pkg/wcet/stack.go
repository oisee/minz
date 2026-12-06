package wcet

import "fmt"

// Stack discipline (mza mode).
//
// The analysis charges a CALL with the callee's cost and continues after the
// CALL, and it ends a function at RET. Both are right only when every RET of
// the callee pops the return address its caller's CALL pushed. Compiled code
// keeps that discipline by construction; hand-written assembly need not
// (SP used as a data pointer, a popped return address, PUSH addr / RET as a
// jump, data after a CALL skipped by adjusting the return address).
//
// stackDepths proves the discipline for one function with a forward dataflow
// of the stack depth d (bytes pushed since the entry, 0 at the entry) over
// the function's instructions:
//
//   - PUSH adds 2 (Z80N PUSH nn too), POP subtracts 2, DEC SP adds 1 and
//     INC SP subtracts 1; a POP at d < 2 or an INC SP at d < 1 pops (part
//     of) the return address;
//   - CALL and CALL cc leave d unchanged: the callee is checked by the same
//     rule, and a callee that fails it makes its callers unbounded too;
//   - EX (SP),HL/IX/IY rewrites the slot at the top of the stack; at d < 2
//     that slot is the return address;
//   - any other write of SP (LD SP,nn / HL / IX / IY / (nn)) refuses: its
//     value is not tracked;
//   - RET, RET cc (taken), RETI, RETN, a jump or fall-through into another
//     function's entry (a tail call) need d = 0;
//   - every path into an instruction must bring the same d (a join with two
//     depths, or a loop whose iteration changes d, refuses).
//
// If all hold, d is a function of the address, every return happens with
// exactly the caller's return address on top of the stack, and each stack
// slot the function writes lies below the return address. This assumes, as
// the whole report does, that interrupts are off and that the stack's memory
// is written only by stack instructions (PUSH, CALL, EX (SP)), not by
// ordinary stores.

// stackOp classifies an instruction's effect on SP.
type stackOp int

const (
	stackNone stackOp = iota
	stackPush
	stackPop
	stackExchange // EX (SP),HL / IX / IY
	stackInc      // INC SP: drops one byte
	stackDec      // DEC SP: reserves one byte
	stackWrite    // any other write of SP
)

func classifyStack(b []byte, nextExt bool) stackOp {
	if len(b) == 0 {
		return stackNone
	}
	op := b[0]
	if (op == 0xdd || op == 0xfd) && len(b) >= 2 {
		switch b[1] {
		case 0xe5:
			return stackPush
		case 0xe1:
			return stackPop
		case 0xe3:
			return stackExchange
		case 0xf9:
			return stackWrite
		}
		return stackNone
	}
	if op == 0xed && len(b) >= 2 {
		switch {
		case b[1] == 0x7b: // LD SP,(nn)
			return stackWrite
		case nextExt && b[1] == 0x8a: // Z80N PUSH nn
			return stackPush
		}
		return stackNone
	}
	switch {
	case op&0xcf == 0xc5:
		return stackPush
	case op&0xcf == 0xc1:
		return stackPop
	case op == 0xe3:
		return stackExchange
	case op == 0x33:
		return stackInc
	case op == 0x3b:
		return stackDec
	case op == 0x31, op == 0xf9:
		return stackWrite
	}
	return stackNone
}

// stackDepths returns the stack depth before each of f's instructions, or
// the reasons why stack discipline is not proved.
func (a *analyzer) stackDepths(f *Func, nodes []int) (map[int]int, []string) {
	depth := map[int]int{f.Entry: 0}
	var reasons []string
	fail := func(r string) {
		reasons = addReason(reasons, r)
	}
	work := []int{f.Entry}
	for len(work) > 0 {
		pc := work[len(work)-1]
		work = work[:len(work)-1]
		n := a.p.Nodes[pc]
		d := depth[pc]
		at := a.p.label(pc)
		after := d
		switch n.Instr.Kind {
		case Seq:
			switch classifyStack(n.Bytes, a.p.nextExt) {
			case stackPush:
				after = d + 2
			case stackPop:
				if d < 2 {
					fail(fmt.Sprintf("return address popped at %s", at))
					continue
				}
				after = d - 2
			case stackExchange:
				if d < 2 {
					fail(fmt.Sprintf("return address exchanged at %s", at))
				}
			case stackInc:
				if d < 1 {
					fail(fmt.Sprintf("return address popped at %s", at))
					continue
				}
				after = d - 1
			case stackDec:
				after = d + 1
			case stackWrite:
				fail(fmt.Sprintf("stack pointer written at %s", at))
				continue
			}
		case Ret, RetInterrupt:
			if d != 0 {
				fail(fmt.Sprintf("return with unbalanced stack at %s (%d bytes pushed)", at, d))
			}
			continue
		}
		for _, e := range a.raw(f, n) {
			if e.to == exitPC {
				switch {
				case n.Instr.Kind == RetCC && e.callee < 0 && e.reason == "":
					if d != 0 {
						fail(fmt.Sprintf("return with unbalanced stack at %s (%d bytes pushed)", at, d))
					}
				case e.callee >= 0 && after != 0:
					fail(fmt.Sprintf("tail call with unbalanced stack at %s (%d bytes pushed)", at, after))
				}
				continue
			}
			if e.to < 0 {
				continue
			}
			if old, ok := depth[e.to]; ok {
				if old != after {
					fail(fmt.Sprintf("stack depth differs at %s (%d and %d bytes pushed)", a.p.label(e.to), old, after))
				}
				continue
			}
			depth[e.to] = after
			work = append(work, e.to)
		}
	}
	return depth, reasons
}

// assumptions lists what a report's bounds take for granted.
func assumptions(p *Program) []string {
	out := []string{
		"interrupts are disabled while the function runs (no interrupt handler time)",
		"uncontended memory and I/O, no wait states",
		"code is patched only by stores to absolute addresses; stores into code through a register pointer are not detected",
		"stack memory is written only by stack instructions (PUSH, CALL, RST, EX (SP)), not by ordinary stores",
	}
	if p.Mode == "mza" {
		out = append(out,
			"functions are the entries marked '; @func', the targets of CALL instructions and the program entry; code reached only through indirect jumps, RST or interrupts is not analysed",
			"stack discipline is checked per function (balanced PUSH/POP at every return and tail call, no other write of SP); functions that fail it are reported unbounded")
	} else {
		out = append(out, "compiled functions keep stack discipline: every RET returns to the instruction after the CALL")
	}
	return out
}
