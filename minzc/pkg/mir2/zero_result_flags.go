package mir2

import (
	"strings"

	"github.com/minz/minzc/pkg/z80effects"
)

// Zero tests of a byte result whose producer already set Z.
//
// `while (s & m) == 0` lowers to r = and s, m / p = cmp.eq r, 0. The
// comparison's default code loads r into A and tests it (LD A, r / AND A),
// and often saves a live accumulator around that load. The AND that computed
// r has already set Z to exactly (r == 0), and the loads between do not touch
// the flags, so the test can read the flags as they are.
//
// The producer publishes itself (zeroFrom) only when the code emitted for it
// ends, among the Z writers, in the instruction that computes its byte result:
// AND/OR/XOR/ADD A/SUB in A, or the INC/DEC of the result's home. Every later
// emission that writes Z, is not understood by z80effects, is a label or
// transfers control withdraws it (emitInlineAsm), as does block entry and
// every terminator. A comparison reads the flags only for r == 0 / r != 0 and
// for the unsigned r > 0 / r <= 0, which are the same tests: Z is the only
// flag it reads, so the carry, which INC/DEC leave alone and AND/OR/XOR
// clear, plays no part, nor do S and P/V.

// zeroFlagBit is Z in the z80effects flag masks.
const zeroFlagBit = 0x40

// zeroResultCopy is the byte copy "LD r, A" of a published result to its
// allocated home, located in the buffer it was written to.
type zeroResultCopy struct {
	start, end int
	reg        string
}

// zeroFlagsWithdrawnBy reports whether an emitted line may leave Z describing
// something other than the published result.
func zeroFlagsWithdrawnBy(line string) bool {
	code := strings.TrimSpace(strings.SplitN(line, ";", 2)[0])
	if code == "" {
		return false
	}
	if strings.Contains(code, ":") || strings.Contains(strings.ToUpper(code), "EQU") {
		return true // another path may join here, or an SMC patch site
	}
	e := z80effects.Instruction(line)
	return !e.Known || e.FlagsWrite&zeroFlagBit != 0 || e.Flow != z80effects.Fallthrough || e.Conditional
}

// withdrawZeroFlags forgets the published producer of Z.
func (g *z80cg) withdrawZeroFlags() {
	g.zeroFrom, g.zeroBuf, g.zeroCopy = nil, nil, zeroResultCopy{}
}

// publishZeroResult names inst as the producer of Z when the code emitted for
// it since start (offset into g.sb) ends, among its Z writers, in the
// instruction that computes inst's byte result, with only flag-preserving,
// understood instructions after it. A single "LD r, A" to the result's
// allocated home right after the writer is recorded, so a comparison that
// takes the flags can remove it when that comparison was the only reader.
func (g *z80cg) publishZeroResult(inst *Inst, start int) {
	g.withdrawZeroFlags()
	if inst.Dst == NoReg || inst.Ty == nil || regWidth(inst.Ty) != 8 || g.wide24() || g.curBlock == nil {
		return
	}
	out := g.sb.String()
	if start < 0 || start > len(out) {
		return
	}
	type line struct {
		code       string // upper case, single spaces, no comment
		start, end int    // offsets in out, end includes the newline
	}
	var lines []line
	for pos := start; pos < len(out); {
		end := strings.IndexByte(out[pos:], '\n')
		if end < 0 {
			end = len(out)
		} else {
			end += pos + 1
		}
		raw := strings.TrimRight(out[pos:end], "\n")
		if code := strings.TrimSpace(strings.SplitN(raw, ";", 2)[0]); code != "" {
			lines = append(lines, line{strings.ToUpper(strings.Join(strings.Fields(code), " ")), pos, end})
		}
		pos = end
	}
	writer := -1
	for i, l := range lines {
		if strings.Contains(l.code, ":") || strings.Contains(l.code, "EQU") {
			writer = -1
			continue
		}
		e := z80effects.Instruction(l.code)
		if !e.Known || e.Flow != z80effects.Fallthrough || e.Conditional {
			return
		}
		if e.FlagsWrite&zeroFlagBit != 0 {
			writer = i
		}
	}
	if writer < 0 {
		return
	}
	w := lines[writer].code
	home := g.loc(inst.Dst)
	inA := false
	switch inst.Op {
	case OpAnd:
		inA = strings.HasPrefix(w, "AND ")
	case OpOr:
		inA = strings.HasPrefix(w, "OR ")
	case OpXor:
		inA = strings.HasPrefix(w, "XOR ")
	case OpAdd:
		inA = strings.HasPrefix(w, "ADD A,")
		if !inA && (w != "INC "+home || !isByteHome(home)) {
			return
		}
	case OpSub:
		inA = strings.HasPrefix(w, "SUB ")
		if !inA && (w != "DEC "+home || !isByteHome(home)) {
			return
		}
	default:
		return
	}
	if (inst.Op == OpAnd || inst.Op == OpOr || inst.Op == OpXor) && !inA {
		return
	}
	g.zeroFrom, g.zeroBuf = inst, g.sb
	if inA && writer+2 == len(lines) && isByteHome(home) && home != "A" && lines[writer+1].code == "LD "+home+", A" {
		l := lines[writer+1]
		// Take the whole line, from its indent through its newline.
		g.zeroCopy = zeroResultCopy{start: l.start, end: l.end, reg: home}
	}
}

// isByteHome reports whether loc is one of the main 8-bit registers.
func isByteHome(loc string) bool {
	switch loc {
	case "A", "B", "C", "D", "E", "H", "L":
		return true
	}
	return false
}

// zeroResultCmp emits nothing for a comparison of the published result with
// zero that Z already answers, and reports whether it did so.
func (g *z80cg) zeroResultCmp(inst *Inst) bool {
	src := g.zeroFrom
	if src == nil || g.zeroBuf != g.sb || g.curBlock == nil || len(inst.Src) != 2 ||
		inst.Src[0] != src.Dst || inst.Src[1] == src.Dst || g.loc(inst.Dst) != "F" {
		return false
	}
	if cv, ok := g.constVals[inst.Src[1]]; !ok || cv != 0 {
		return false
	}
	unsigned := inst.SrcTy != nil && !IsSigned(inst.SrcTy)
	var cc string
	switch inst.Cond {
	case CmpEq, CmpUle:
		cc = "Z"
	case CmpNe, CmpUgt:
		cc = "NZ"
	case CmpLe:
		if !unsigned {
			return false
		}
		cc = "Z"
	case CmpGt:
		if !unsigned {
			return false
		}
		cc = "NZ"
	default:
		return false
	}
	inBlock, before := false, false
	for _, x := range g.curBlock.Insts {
		if x == src {
			inBlock = true
		}
		if x == inst {
			before = inBlock
			break
		}
	}
	if !before {
		return false
	}
	g.dropDeadZeroResultCopy(inst)
	g.setCmpBranchCC(inst.Dst, cc)
	g.pendingFlagReg = inst.Dst
	return true
}

// dropDeadZeroResultCopy removes the copy of the published result to its home
// when the comparison taking the flags was the result's only reader: the
// result has one use in the function and is not live after the comparison,
// and nothing emitted after the copy reads or writes the copy's register or
// is a label. The register's stale contents then belong to no value.
func (g *z80cg) dropDeadZeroResultCopy(cmp *Inst) {
	c := g.zeroCopy
	r := g.zeroFrom.Dst
	if c.reg == "" || g.fnUseCounts()[r] != 1 || g.regsLiveAfterInst(cmp)[r] {
		return
	}
	if _, relocated := g.physOverride[r]; relocated {
		return
	}
	out := g.sb.String()
	if c.end > len(out) || c.start >= c.end || strings.TrimSpace(strings.SplitN(out[c.start:c.end], ";", 2)[0]) != "LD "+c.reg+", A" {
		return
	}
	reg := z80effects.Register(c.reg)
	for _, l := range strings.Split(out[c.end:], "\n") {
		code := strings.TrimSpace(strings.SplitN(l, ";", 2)[0])
		if code == "" {
			continue
		}
		e := z80effects.Instruction(l)
		if strings.Contains(code, ":") || !e.Known || (e.Reads|e.Writes)&reg != 0 {
			return
		}
	}
	if g.annotateT {
		ts, _ := z80TStates(strings.TrimRight(out[c.start:c.end], "\n"))
		g.blockT -= ts
	}
	g.sb.Reset()
	g.sb.Grow(len(out) - (c.end - c.start))
	g.sb.WriteString(out[:c.start])
	g.sb.WriteString(out[c.end:])
	g.invalidate(c.reg)
	g.zeroCopy = zeroResultCopy{}
}
