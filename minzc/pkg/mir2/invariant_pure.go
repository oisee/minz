package mir2

// HoistInvariantPure moves pure, non-trapping arithmetic whose operands are
// loop-invariant from a natural loop into the loop's unconditional preheader,
// when doing so does not lengthen any value's life:
//
//	block @head(%n):              block @pre:  %k = const 4; %m = mul %x, %k
//	  %k = const 4                             jmp @head(%x)
//	  %m = mul %n, %k     ==>     block @head(%n):
//	  ... uses %m ...               ... uses %m ...
//	  jmp @head(%n)                 jmp @head(%n)    (%n is now dead)
//
// Before, the loop recomputed n*4 on every pass (a `while now() < n * 4 {}`
// wait loop paid the multiply, and the saves around it, each time).
//
// Soundness. The moved instructions read only their operands and write only
// Dst (add/sub/mul/and/or/xor/shifts/neg/not/conversions/const): no memory,
// no flags result, no division (which C-like backends may treat as
// undefined on zero). The preheader dominates the loop, and the operands are
// invariant (defined before the loop, or a header parameter that every
// backedge passes back unchanged), so the value is the same on every pass.
// Executing it once more on entry than a loop that exits before reaching
// the instruction is harmless for a pure operation.
//
// Profitability, so this never costs a register: every invariant operand
// that is not a constant must have no use left in the loop and none after
// it. Its uses are the hoisted instruction, the loop's entry/back edge
// arguments that carry it unchanged, and instructions of the preheader
// itself (which run before the jump). Then the hoisted result simply takes
// the place of that operand in the set of values live across the loop.
//
// Chains hoist one link at a time ((n*4)+1: the multiply, then the add,
// whose operand is now the hoisted product). Returns true if anything moved.
func HoistInvariantPure(f *Func) bool {
	changed := false
	for round := 0; round < 8; round++ {
		if !hoistInvariantPureOnce(f) {
			break
		}
		changed = true
	}
	return changed
}

var invariantPureOps = map[Op]bool{
	OpConst: true,
	OpAdd:   true, OpSub: true, OpMul: true,
	OpAnd: true, OpOr: true, OpXor: true,
	OpShl: true, OpShr: true, OpSar: true,
	OpNeg: true, OpNot: true,
	OpExt: true, OpSext: true, OpTrunc: true,
}

func invariantPureInst(i *Inst) bool {
	return invariantPureOps[i.Op] && !i.ClsHard && !i.Volatile && i.Dst != NoReg && i.Cls != ClassFlag &&
		len(i.ExtraRets) == 0 && !i.FallibleCY && !i.SequentialBytes && i.Ty != nil && IsInt(i.Ty)
}

func hoistInvariantPureOnce(f *Func) bool {
	if len(f.Blocks) < 2 {
		return false
	}
	insts := map[Reg]*Inst{}
	defBlock := map[Reg]*Block{}
	for _, b := range f.Blocks {
		for _, p := range b.Params {
			defBlock[p.Dst] = b
		}
		for _, i := range b.Insts {
			if i.Dst != NoReg {
				insts[i.Dst] = i
				defBlock[i.Dst] = b
			}
		}
	}
	for _, l := range AnalyzeNaturalLoops(f) {
		if l.Entry == nil || l.Preheader == nil {
			continue // needs an unconditional preheader to place the code
		}
		pre := l.Preheader
		// Where each register is read: by which instructions, and by edge
		// arguments (counted per edge) of which blocks.
		type use struct {
			inst  *Inst
			block *Block
		}
		uses := map[Reg][]use{}
		for _, b := range f.Blocks {
			for _, i := range b.Insts {
				for _, r := range i.Uses() {
					uses[r] = append(uses[r], use{i, b})
				}
			}
			if b.Term != nil {
				for _, r := range b.Term.termUses() {
					uses[r] = append(uses[r], use{nil, b})
				}
			}
		}
		// headerArg maps a header parameter to its entering root when the
		// back edge passes it unchanged (l.Invariant), and isCarry tells
		// whether a terminator use of r in block b is just that carrying.
		paramOf := map[Reg]int{}
		for k, p := range l.Header.Params {
			paramOf[p.Dst] = k
		}
		isCarry := func(r Reg, b *Block) bool {
			only := true
			found := false
			b.Term.ForEachEdge(func(target string, args []Reg, _ int) {
				for k, a := range args {
					if a != r {
						continue
					}
					found = true
					if target != l.Header.Label || k >= len(l.Header.Params) {
						only = false
						continue
					}
					p := l.Header.Params[k].Dst
					if root, ok := l.Invariant[p]; !ok || (root != r && p != r) {
						only = false
					}
				}
			})
			if !found {
				return false
			}
			// The terminator may also read r another way (a condition, a
			// return value): count those as real uses.
			n := 0
			for _, x := range b.Term.termUses() {
				if x == r {
					n++
				}
			}
			edgeArgs := 0
			b.Term.ForEachEdge(func(_ string, args []Reg, _ int) {
				for _, a := range args {
					if a == r {
						edgeArgs++
					}
				}
			})
			return only && n == edgeArgs
		}
		// operandFree: after hoisting `inst`, operand r (in-loop name) and
		// its root keep no other life: every other use is the carrying edge
		// argument or an instruction of the preheader.
		operandFree := func(inst *Inst, r Reg) bool {
			if d := insts[r]; d != nil && d.Op == OpConst {
				return true // constants rematerialise; not a live value
			}
			names := []Reg{r}
			if root, ok := l.Invariant[r]; ok && root != r {
				names = append(names, root)
			}
			for _, name := range names {
				if l.LiveOut[name] {
					return false
				}
				for _, u := range uses[name] {
					switch {
					case u.inst == inst:
					case u.inst != nil && u.block == pre:
					case u.inst == nil && isCarry(name, u.block):
					default:
						return false
					}
				}
			}
			return true
		}
		// A param that is not passed back unchanged is not invariant.
		invariantReg := func(r Reg) (Reg, bool) {
			if root, ok := l.Invariant[r]; ok {
				return root, true
			}
			return NoReg, false
		}
		for _, b := range f.Blocks {
			if !l.Blocks[b.Label] {
				continue
			}
			for idx, i := range b.Insts {
				if !invariantPureInst(i) || i.Op == OpConst {
					continue
				}
				var mapped [2]Reg
				ok := true
				var consts []*Inst
				freedBytes := 0
				for k, r := range i.Src {
					if r == NoReg {
						mapped[k] = NoReg
						continue
					}
					if d := insts[r]; d != nil && d.Op == OpConst && l.Blocks[defBlock[r].Label] {
						if !invariantPureInst(d) {
							ok = false
							break
						}
						consts = append(consts, d)
						mapped[k] = r
						continue
					}
					root, inv := invariantReg(r)
					if !inv || !operandFree(i, r) {
						ok = false
						break
					}
					mapped[k] = root
					if d := insts[r]; d == nil || d.Op != OpConst {
						if t := regType(f, r, insts, defBlock); t != nil {
							freedBytes += ByteWidth(t)
						}
					}
				}
				// The result must fit where the freed operands were: hoisting
				// a widening of a byte would trade a byte register for a pair.
				if !ok || len(i.Uses()) != countNonNil(i.Src) || ByteWidth(i.Ty) > freedBytes {
					continue
				}
				// Move the loop constants it reads when nothing else in the
				// loop reads them; otherwise copy them.
				for _, c := range consts {
					cp := *c
					cp.Dst = f.AllocReg()
					for k := range mapped {
						if mapped[k] == c.Dst {
							mapped[k] = cp.Dst
						}
					}
					pre.Insts = append(pre.Insts, &cp)
				}
				moved := *i
				moved.Src = mapped
				pre.Insts = append(pre.Insts, &moved)
				b.Insts = append(b.Insts[:idx:idx], b.Insts[idx+1:]...)
				DeadStoreElim(f) // drops the loop constants nothing reads now
				return true
			}
		}
	}
	return false
}

// regType is the type of r: its instruction's, or its block parameter's, or
// the function parameter's.
func regType(f *Func, r Reg, insts map[Reg]*Inst, defBlock map[Reg]*Block) Ty {
	if i := insts[r]; i != nil {
		return i.Ty
	}
	if b := defBlock[r]; b != nil {
		for _, p := range b.Params {
			if p.Dst == r {
				return p.Ty
			}
		}
	}
	for _, p := range f.Contract.Params {
		if p.Reg == r {
			return p.Ty
		}
	}
	return nil
}

func countNonNil(src [2]Reg) int {
	n := 0
	for _, r := range src {
		if r != NoReg {
			n++
		}
	}
	return n
}
