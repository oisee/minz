package mir2

import "reflect"

// collectKnownConsts returns a map of Reg → int64 for every OpConst-defined
// register in f.  This is the seed used by PropagateConstants, FoldConstants,
// and ConstantCallElim.
func collectKnownConsts(f *Func) map[Reg]int64 {
	m := make(map[Reg]int64)
	for _, b := range f.Blocks {
		for _, inst := range b.Insts {
			if inst.Op == OpConst {
				m[inst.Dst] = maskToWidth(inst.Imm, inst.Ty)
			}
		}
	}
	return m
}

// FoldConstants folds pure instructions whose operands are all compile-time
// constants into a single OpConst.
//
// Processes each block's instructions in forward order, updating the known-
// constant map after each fold so that later instructions in the same block
// can chain (e.g. x=Const(3); y=Mul(x,2) → y=Const(6); z=Add(y,1) → z=Const(7)).
//
// Supports:
//   - Unary:   OpNeg, OpNot, OpMove, OpExt, OpTrunc, OpSext
//   - Binary:  OpAdd, OpSub, OpMul, OpDiv, OpSDiv, OpMod
//     OpAnd, OpOr, OpXor, OpShl, OpShr, OpSar
//   - Compare: OpCmp (all conditions, signed and unsigned)
//   - Branch: TermBrIf and TermCondRet with known conditions
//
// Returns true if any instruction was folded.  Callers should follow with
// DeadStoreElim to remove the now-unused original operand definitions.
func FoldConstants(f *Func) bool {
	consts := collectKnownConsts(f)
	changed := false

	for _, b := range f.Blocks {
		for i, inst := range b.Insts {
			if inst.Dst == NoReg {
				continue
			}
			folded, ok := tryFoldInst(inst, consts)
			if !ok {
				continue
			}
			b.Insts[i] = &Inst{
				Op:      OpConst,
				Dst:     inst.Dst,
				Imm:     folded,
				Ty:      inst.Ty,
				Cls:     inst.Cls,
				ClsHard: inst.ClsHard,
				SrcFile: inst.SrcFile,
				SrcLine: inst.SrcLine,
			}
			consts[inst.Dst] = folded
			changed = true
		}
	}
	if foldConstantBranches(f, consts) {
		EliminateDeadBlocks(f)
		changed = true
	}
	return changed
}

// foldConstantBranches preserves the selected edge's arguments. CondRet
// returns on zero, the opposite of its continuation edge.
func foldConstantBranches(f *Func, consts map[Reg]int64) bool {
	changed := false
	for _, b := range f.Blocks {
		switch term := b.Term.(type) {
		case *TermBrIf:
			value, known := consts[term.Cond]
			if !known {
				continue
			}
			if value != 0 {
				b.Term = &TermJmp{Target: term.Then, Args: append([]Reg(nil), term.ThenArgs...)}
			} else {
				b.Term = &TermJmp{Target: term.Else, Args: append([]Reg(nil), term.ElseArgs...)}
			}
			changed = true
		case *TermCondRet:
			value, known := consts[term.Cond]
			if !known {
				continue
			}
			if value == 0 {
				b.Term = &TermRet{Vals: append([]Reg(nil), term.Vals...)}
			} else {
				b.Term = &TermJmp{Target: term.Then, Args: append([]Reg(nil), term.ThenArgs...)}
			}
			changed = true
		}
	}
	return changed
}

// tryFoldInst attempts to evaluate inst at compile time using the known
// constant values in consts.  Returns (result, true) on success.
func tryFoldInst(inst *Inst, consts map[Reg]int64) (int64, bool) {
	src0, ok0 := consts[inst.Src[0]]
	src1, ok1 := consts[inst.Src[1]]

	switch inst.Op {

	// ── Unary ────────────────────────────────────────────────────────────────
	case OpMove:
		if !ok0 {
			return 0, false
		}
		return maskToWidth(src0, inst.Ty), true
	case OpNeg:
		if !ok0 {
			return 0, false
		}
		return maskToWidth(-src0, inst.Ty), true
	case OpNot:
		if !ok0 {
			return 0, false
		}
		return maskToWidth(^src0, inst.Ty), true
	case OpBitGet:
		if !ok0 {
			return 0, false
		}
		return (maskToWidth(src0, inst.SrcTy) >> uint(inst.Imm)) & 1, true
	case OpBitSet:
		if !ok0 {
			return 0, false
		}
		return maskToWidth(src0|(int64(1)<<uint(inst.Imm)), inst.Ty), true
	case OpBitReset:
		if !ok0 {
			return 0, false
		}
		return maskToWidth(src0 & ^(int64(1)<<uint(inst.Imm)), inst.Ty), true
	case OpPackBytes:
		if !ok0 || !ok1 {
			return 0, false
		}
		return (src0 & 255) | (src1&255)<<8, true
	case OpExt, OpTrunc:
		if !ok0 {
			return 0, false
		}
		return maskToWidth(src0, inst.Ty), true
	case OpSext:
		if !ok0 {
			return 0, false
		}
		// Sign-extend from SrcTy width to inst.Ty width.
		srcBits := 8
		if inst.SrcTy != nil {
			srcBits = inst.SrcTy.Width()
		}
		v := src0
		if srcBits < 64 {
			shift := 64 - srcBits
			v = (v << shift) >> shift // arithmetic right shift
		}
		return maskToWidth(v, inst.Ty), true

	// ── Binary arithmetic ─────────────────────────────────────────────────────
	case OpAdd:
		if !ok0 || !ok1 {
			return 0, false
		}
		return maskToWidth(src0+src1, inst.Ty), true
	case OpSub:
		if !ok0 || !ok1 {
			return 0, false
		}
		return maskToWidth(src0-src1, inst.Ty), true
	case OpMul:
		if !ok0 || !ok1 {
			return 0, false
		}
		return maskToWidth(src0*src1, inst.Ty), true
	case OpDiv:
		if !ok0 || !ok1 || src1 == 0 {
			return 0, false
		}
		// Unsigned division.
		return maskToWidth(int64(uint64(src0)/uint64(src1)), inst.Ty), true
	case OpSDiv:
		if !ok0 || !ok1 {
			return 0, false
		}
		w := inst.Ty.Width()
		lhs, rhs := signExtend(Value{I: src0}, w).I, signExtend(Value{I: src1}, w).I
		if rhs == 0 {
			return 0, false
		}
		return maskToWidth(lhs/rhs, inst.Ty), true
	case OpSMod:
		if !ok0 || !ok1 {
			return 0, false
		}
		lhs := signExtend(Value{I: src0}, inst.Ty.Width()).I
		rhs := signExtend(Value{I: src1}, inst.Ty.Width()).I
		if rhs == 0 {
			return 0, false
		}
		return maskToWidth(lhs%rhs, inst.Ty), true
	case OpMod:
		if !ok0 || !ok1 || src1 == 0 {
			return 0, false
		}
		return maskToWidth(int64(uint64(src0)%uint64(src1)), inst.Ty), true

	// ── Bitwise ───────────────────────────────────────────────────────────────
	case OpAnd:
		if !ok0 || !ok1 {
			return 0, false
		}
		return maskToWidth(src0&src1, inst.Ty), true
	case OpOr:
		if !ok0 || !ok1 {
			return 0, false
		}
		return maskToWidth(src0|src1, inst.Ty), true
	case OpXor:
		if !ok0 || !ok1 {
			return 0, false
		}
		return maskToWidth(src0^src1, inst.Ty), true
	case OpShl:
		if !ok0 || !ok1 {
			return 0, false
		}
		return maskToWidth(src0<<uint(src1), inst.Ty), true
	case OpShr:
		if !ok0 || !ok1 {
			return 0, false
		}
		return maskToWidth(int64(uint64(src0)>>uint(src1)), inst.Ty), true
	case OpSar:
		if !ok0 || !ok1 {
			return 0, false
		}
		lhs := signExtend(Value{I: src0}, inst.Ty.Width()).I
		return maskToWidth(lhs>>uint(src1), inst.Ty), true

	// ── Comparison ────────────────────────────────────────────────────────────
	case OpCmp:
		if !ok0 || !ok1 {
			return 0, false
		}
		// Synthetic carry predicates depend on an earlier subtraction and its
		// operand width. Do not silently turn an unknown condition into false.
		if inst.Cond > CmpUge {
			return 0, false
		}
		return foldCmpCond(inst.Cond, src0, src1, inst.SrcTy), true
	}
	return 0, false
}

// maskToWidth masks v to the bit-width of ty (e.g. u8 → &0xFF).
// Returns v unchanged for wide or unknown types.
func maskToWidth(v int64, ty Ty) int64 {
	if ty == nil {
		return v
	}
	w := ty.Width()
	if w <= 0 || w >= 64 {
		return v
	}
	return v & int64((1<<w)-1)
}

// foldCmpCond evaluates a comparison at compile time.
func foldCmpCond(cond CmpCond, lhs, rhs int64, srcTy Ty) int64 {
	signedLHS, signedRHS := lhs, rhs
	if srcTy != nil {
		w := srcTy.Width()
		signedLHS = signExtend(Value{I: lhs}, w).I
		signedRHS = signExtend(Value{I: rhs}, w).I
	}
	var result bool
	switch cond {
	case CmpEq:
		result = lhs == rhs
	case CmpNe:
		result = lhs != rhs
	case CmpLt:
		result = signedLHS < signedRHS
	case CmpLe:
		result = signedLHS <= signedRHS
	case CmpGt:
		result = signedLHS > signedRHS
	case CmpGe:
		result = signedLHS >= signedRHS
	case CmpUlt:
		result = uint64(lhs) < uint64(rhs)
	case CmpUle:
		result = uint64(lhs) <= uint64(rhs)
	case CmpUgt:
		result = uint64(lhs) > uint64(rhs)
	case CmpUge:
		result = uint64(lhs) >= uint64(rhs)
	}
	if result {
		return 1
	}
	return 0
}

// PropagateConstants performs forward constant propagation over block params.
//
// A block param at position i is folded when every predecessor edge that passes
// an argument for position i supplies the same compile-time constant.
//
// When a param is folded:
//  1. A fresh OpConst instruction is prepended to the block body.
//  2. Every use of the original param Dst inside the block (instructions and
//     terminator args) is rewritten to the fresh reg.
//  3. The original block param is kept structurally (predecessors still pass
//     the arg), but its Dst now has zero uses and DeadStoreElim will not clean
//     it up (block params are not instructions).  The wasted block param does
//     not affect correctness — it is invisible to the register allocator because
//     only instruction Dsts are coloured.
//
// Returns true if at least one param was folded.  Callers may iterate until
// false to reach a fixpoint (needed when one block's params feed another's).
//
// Integration: run after EliminateDeadBlocks (fewer predecessors to track) and
// before Allocate.  DeadStoreElim should run after to clean up newly-dead consts.
func PropagateConstants(f *Func) bool {
	if len(f.Blocks) == 0 {
		return false
	}

	// ── Step 1: seed const map from all OpConst instructions ─────────────────

	consts := collectKnownConsts(f) // reg → compile-time value
	constTy := make(map[Reg]Ty)
	constCls := make(map[Reg]RegClass)
	for _, b := range f.Blocks {
		for _, inst := range b.Insts {
			if inst.Op == OpConst {
				constTy[inst.Dst] = inst.Ty
				constCls[inst.Dst] = inst.Cls
			}
		}
	}

	// ── Step 2: collect incoming args for each (blockLabel, paramIndex) ──────

	type paramKey struct {
		label string
		idx   int
	}
	incoming := make(map[paramKey][]Reg) // → arg regs from each predecessor

	for _, b := range f.Blocks {
		// ForEachEdge handles paramOffset (DJNZ body=1, everything else=0).
		b.Term.ForEachEdge(func(target string, args []Reg, paramOffset int) {
			for i, a := range args {
				k := paramKey{target, i + paramOffset}
				incoming[k] = append(incoming[k], a)
			}
		})
		// DJNZ back-edge: the implicit counter (Params[0]) receives a
		// decremented value each iteration.  Record it as a non-constant
		// incoming so PropagateConstants doesn't "prove" the counter is
		// always the initial constant (which would loop forever).
		if t, ok := b.Term.(*TermDJNZ); ok {
			incoming[paramKey{t.Body, 0}] = append(incoming[paramKey{t.Body, 0}], t.Counter)
		}
	}

	// ── Step 3: fold params where all incoming args are the same constant ─────

	changed := false
	for _, b := range f.Blocks {
		for pi, param := range b.Params {
			srcs := incoming[paramKey{b.Label, pi}]
			if len(srcs) == 0 {
				continue // entry-block params (function args) — no predecessors
			}

			// All sources must be the same known constant.
			cv, ok := consts[srcs[0]]
			if !ok {
				continue
			}
			// Block entry truncates every incoming value to the parameter's
			// width. Propagate that value, not the predecessor's wider value.
			cv = maskToWidth(cv, param.Ty)
			allSame := true
			for _, s := range srcs[1:] {
				if v, ok2 := consts[s]; !ok2 || maskToWidth(v, param.Ty) != cv {
					allSame = false
					break
				}
			}
			if !allSame {
				continue
			}

			// Param is provably constant — record it for step 4.
			consts[param.Dst] = cv
			constTy[param.Dst] = param.Ty
			constCls[param.Dst] = param.Class
			changed = true
		}
	}

	if !changed {
		return false
	}

	// ── Step 4: materialise OpConst + rewrite uses for each folded param ─────
	//
	// For each block B, find which of its params are now in `consts` (were folded
	// in step 3, not just the original OpConst seeds — block param Dsts are never
	// the same reg as an OpConst Dst because AllocReg is monotonically increasing).

	// Build a set of regs that are OpConst-originated (step 1 seeds) so we
	// don't accidentally double-fold them in step 4.
	opConstRegs := make(map[Reg]bool)
	for _, b := range f.Blocks {
		for _, inst := range b.Insts {
			if inst.Op == OpConst {
				opConstRegs[inst.Dst] = true
			}
		}
	}

	for _, b := range f.Blocks {
		var prepend []*Inst
		for _, param := range b.Params {
			if opConstRegs[param.Dst] {
				continue // not a block param; shouldn't happen, but be safe
			}
			cv, ok := consts[param.Dst]
			if !ok {
				continue
			}

			// Emit a fresh OpConst for this param's constant value.
			nr := f.AllocReg()
			prepend = append(prepend, &Inst{
				Op:  OpConst,
				Dst: nr,
				Imm: cv,
				Ty:  constTy[param.Dst],
				Cls: constCls[param.Dst],
			})

			// Rewrite all uses of param.Dst in this block to nr.
			rewriteBlockUses(b, param.Dst, nr)

			// Make the new reg visible to further propagation.
			consts[nr] = cv
			opConstRegs[nr] = true
		}

		if len(prepend) > 0 {
			b.Insts = append(prepend, b.Insts...)
		}
	}

	return true
}

// foldConstSymbolIndex turns ptr_add(addr_of @sym, const k) into
// field(addr_of @sym, k): a constant index into a symbol is a compile-time
// displacement (`tab+k`), so the backend can address it directly (LD A,(tab+k),
// LD HL,tab+k) instead of materialising k and adding it at run time. It is the
// MIR form of the HIR rule for literal global-array indices (lowerIndexAddr),
// and also covers stores and indices that only become constant after folding
// or unrolling. Only 16-bit pointers with an unsigned constant are rewritten:
// k is then a displacement in 0..65535 and both forms wrap at 16 bits alike.
// k = 0 is left to the PtrAdd(x, 0) → Move rule.
func foldConstSymbolIndex(f *Func, consts map[Reg]int64) bool {
	defs := map[Reg]*Inst{}
	multi := map[Reg]bool{}
	for _, b := range f.Blocks {
		for _, p := range b.Params {
			multi[p.Dst] = true
		}
		for _, x := range b.Insts {
			if x.Dst == NoReg {
				continue
			}
			if defs[x.Dst] != nil {
				multi[x.Dst] = true
			}
			defs[x.Dst] = x
		}
	}
	constTy := func(r Reg) (int64, bool) {
		k, ok := consts[r]
		d := defs[r]
		if !ok || multi[r] || d == nil || d.Op != OpConst || d.Ty == nil || IsSigned(d.Ty) || d.Ty.Width() > 16 {
			return 0, false
		}
		return k, true
	}
	changed := false
	for _, b := range f.Blocks {
		for _, x := range b.Insts {
			if x.Op != OpPtrAdd || x.Ty == nil || x.Ty.Width() != 16 {
				continue
			}
			base := defs[x.Src[0]]
			if base == nil || multi[x.Src[0]] || base.Op != OpAddrOf || base.Sym == "" || base.Ty == nil || base.Ty.Width() != 16 {
				continue
			}
			k, ok := constTy(x.Src[1])
			if !ok || k <= 0 || k > 0xffff {
				continue
			}
			x.Op = OpField
			x.Src = [2]Reg{x.Src[0]}
			x.Imm = k
			x.InBounds = false
			changed = true
		}
	}
	return changed
}

// SimplifyIdentities replaces instructions whose result is trivially equal to
// one of their operands.  Currently handles:
//
//	OpPtrAdd(base, Const(0)) → OpMove(base)
//
// This fires after FoldConstants has turned any literal 0 offset into OpConst.
// Returns true if any instruction was rewritten.
func SimplifyIdentities(f *Func) bool {
	consts := collectKnownConsts(f)
	changed := simplifyTypedZeroIdentities(f)
	if foldTruncOfExtension(f) {
		changed = true
	}
	if CanonicalizeSingleBitTests(f) {
		changed = true
	}
	if NarrowLowByteMaskTests(f) {
		changed = true
	}
	if narrowZeroExtendedByteComparisons(f) {
		changed = true
	}
	if narrowTruncatedByteArithmetic(f) {
		changed = true
	}
	if fuseByteLoadMoves(f) {
		changed = true
	}
	if foldConstSymbolIndex(f, consts) {
		changed = true
	}
	for _, b := range f.Blocks {
		defs := map[Reg]*Inst{}
		for i, inst := range b.Insts {
			switch inst.Op {
			case OpTrunc:
				// trunc8(and16(x, 255)) == trunc8(x), including signed x.
				// Only inspect a dominating definition in this block; do not
				// touch the original byte memory instructions or remove an
				// AND whose full-width value has another consumer.
				mask := defs[inst.Src[0]]
				if !inst.ClsHard && inst.Ty != nil && inst.Ty.Width() == 8 && inst.SrcTy != nil && inst.SrcTy.Width() == 16 &&
					mask != nil && mask.Op == OpAnd && !mask.ClsHard && mask.Ty != nil && mask.Ty.Width() == 16 {
					for n := 0; n < 2; n++ {
						if k := defs[mask.Src[n]]; k != nil && k.Op == OpConst && k.Ty != nil && k.Ty.Width() == 16 && k.Imm == 255 {
							inst.Src[0] = mask.Src[1-n]
							changed = true
							break
						}
					}
				}
			case OpPtrAdd:
				// PtrAdd(x, 0) → Move(x)
				if v, ok := consts[inst.Src[1]]; ok && v == 0 {
					b.Insts[i] = &Inst{
						Op: OpMove, Dst: inst.Dst,
						Src: [2]Reg{inst.Src[0]}, Ty: inst.Ty, Cls: inst.Cls,
					}
					changed = true
				}
			case OpSub:
				// Sub(0, x) → Neg(x)
				if v, ok := consts[inst.Src[0]]; ok && v == 0 {
					b.Insts[i] = &Inst{
						Op: OpNeg, Dst: inst.Dst,
						Src: [2]Reg{inst.Src[1]}, Ty: inst.Ty, Cls: inst.Cls,
					}
					changed = true
				}
			case OpAdd:
				// Add(x, 0) or Add(0, x) → Move(x)
				if v, ok := consts[inst.Src[1]]; ok && v == 0 {
					b.Insts[i] = &Inst{
						Op: OpMove, Dst: inst.Dst,
						Src: [2]Reg{inst.Src[0]}, Ty: inst.Ty, Cls: inst.Cls,
					}
					changed = true
				} else if v, ok := consts[inst.Src[0]]; ok && v == 0 {
					b.Insts[i] = &Inst{
						Op: OpMove, Dst: inst.Dst,
						Src: [2]Reg{inst.Src[1]}, Ty: inst.Ty, Cls: inst.Cls,
					}
					changed = true
				}
			case OpCmp:
				// cmp.ne(p, 0) of a canonical 0/1 predicate p is p itself. Only
				// a comparison defined earlier in this block counts as canonical.
				// Only constants may sit between the two comparisons, so the
				// predicate's flags are still the current ones.
				adjacent := false
				for j := i - 1; j >= 0; j-- {
					if b.Insts[j].Dst == inst.Src[0] {
						adjacent = true
						break
					}
					if b.Insts[j].Op != OpConst {
						break
					}
				}
				if p := defs[inst.Src[0]]; adjacent && inst.Cond == CmpNe && inst.Ty == TyBool && !inst.ClsHard &&
					p != nil && p.Op == OpCmp && p.Ty == TyBool {
					// Rewrite the readers instead of emitting a move: a copy of a
					// flag-class predicate is not a reliable codegen operand.
					if v, ok := consts[inst.Src[1]]; ok && v == 0 && localOnlyUses(f, b, inst.Dst) {
						rewriteBlockUses(b, inst.Dst, inst.Src[0])
						changed = true
					}
				}
			case OpMul:
				// Mul(x, 1) → Move(x), Mul(1, x) → Move(x)
				if v, ok := consts[inst.Src[1]]; ok && v == 1 {
					b.Insts[i] = &Inst{
						Op: OpMove, Dst: inst.Dst,
						Src: [2]Reg{inst.Src[0]}, Ty: inst.Ty, Cls: inst.Cls,
					}
					changed = true
				} else if v, ok := consts[inst.Src[0]]; ok && v == 1 {
					b.Insts[i] = &Inst{
						Op: OpMove, Dst: inst.Dst,
						Src: [2]Reg{inst.Src[1]}, Ty: inst.Ty, Cls: inst.Cls,
					}
					changed = true
				}
			}
			if inst.Dst != NoReg {
				defs[inst.Dst] = b.Insts[i]
			}
		}
	}
	return changed
}

// rewriteBlockUses replaces every *use* of `old` within block b (instructions
// and the terminator) with `new_`.  Instruction Dst fields are definitions —
// never rewritten.
func rewriteBlockUses(b *Block, old, new_ Reg) {
	for _, inst := range b.Insts {
		inst.ReplaceUse(old, new_)
	}
	rewriteTermUses(b.Term, old, new_)
}

// rewriteTermUses replaces every use of `old` in terminator t with `new_`.
func rewriteTermUses(t Term, old, new_ Reg) {
	rewriteSlice := func(s []Reg) {
		for i, r := range s {
			if r == old {
				s[i] = new_
			}
		}
	}
	switch t := t.(type) {
	case *TermJmp:
		rewriteSlice(t.Args)
	case *TermBrIf:
		if t.Cond == old {
			t.Cond = new_
		}
		rewriteSlice(t.ThenArgs)
		rewriteSlice(t.ElseArgs)
	case *TermBrIf2:
		if t.Lhs == old {
			t.Lhs = new_
		}
		if t.Rhs == old {
			t.Rhs = new_
		}
		rewriteSlice(t.EqArgs)
		rewriteSlice(t.LtArgs)
		rewriteSlice(t.GtArgs)
	case *TermDJNZ:
		if t.Counter == old {
			t.Counter = new_
		}
		rewriteSlice(t.BodyArgs)
		rewriteSlice(t.ExitArgs)
	case *TermErrorRet:
		if t.Code == old {
			t.Code = new_
		}
	case *TermRet:
		rewriteSlice(t.Vals)
	case *TermCondRet:
		if t.Cond == old {
			t.Cond = new_
		}
		rewriteSlice(t.Vals)
		rewriteSlice(t.ThenArgs)
	}
}

// simplifyTypedZeroIdentities transfers value identities before allocation.
// It never reasons about textual flag-producing Z80 instructions. Opaque ASM,
// first-class flag/CY consumers and fallible exits remain outside this domain.
func simplifyTypedZeroIdentities(f *Func) bool {
	if f == nil || f.Attrs.FallibleCY {
		return false
	}
	for _, p := range f.Contract.Params {
		if p.Class == ClassFlag {
			return false
		}
	}
	for _, r := range f.Contract.Returns {
		if r.Class == ClassFlag {
			return false
		}
	}
	for _, b := range f.Blocks {
		switch b.Term.(type) {
		case *TermErrorRet:
			return false
		}
		for _, p := range b.Params {
			if p.Class == ClassFlag {
				return false
			}
		}
		for _, x := range b.Insts {
			if x == nil || x.Op == OpAsm || x.Op == OpCallCond || x.Op == OpCmp || x.FallibleCY || x.FlagsOnly || x.Cls == ClassFlag {
				return false
			}
		}
	}
	integer := func(t Ty) bool { return t == TyU8 || t == TyI8 || t == TyU16 || t == TyI16 }
	changed := false
	for _, b := range f.Blocks {
		types := map[Reg]Ty{}
		for _, p := range f.Contract.Params {
			types[p.Reg] = p.Ty
		}
		for _, p := range b.Params {
			types[p.Dst] = p.Ty
		}
		defs := map[Reg]*Inst{}
		for i, x := range b.Insts {
			if x == nil {
				continue
			}
			clean := *x
			clean.Op = 0
			clean.Dst = 0
			clean.Src = [2]Reg{}
			clean.Ty = nil
			clean.Cls = 0
			clean.SrcLine = 0
			clean.SrcFile = ""
			// Unlisted metadata on a value opcode cannot be silently discarded.
			pure := reflect.DeepEqual(clean, Inst{}) && !x.ClsHard && integer(x.Ty) && x.Dst > 0 && types[x.Src[0]] == x.Ty && types[x.Src[1]] == x.Ty
			zero := func(r Reg) bool {
				k := defs[r]
				if k == nil || k.Op != OpConst || k.ClsHard || k.Ty != x.Ty || truncate(Value{I: k.Imm}, k.Ty).I != 0 {
					return false
				}
				plain := *k
				plain.Op, plain.Dst, plain.Imm, plain.Ty, plain.Cls = 0, 0, 0, nil, 0
				plain.SrcFile, plain.SrcLine = "", 0
				return reflect.DeepEqual(plain, Inst{})
			}
			replacement := -1
			constant := false
			if pure {
				switch x.Op {
				case OpOr, OpXor:
					if zero(x.Src[1]) {
						replacement = 0
					} else if zero(x.Src[0]) {
						replacement = 1
					}
				case OpSub, OpShl:
					if zero(x.Src[1]) {
						replacement = 0
					}
				case OpAnd, OpMul:
					// Byte multiply-by-zero already has a cheaper native XOR path.
					// Keep that path rather than forcing a general-class constant.
					if x.Op == OpMul && x.Ty.Width() == 8 {
						break
					}
					if zero(x.Src[0]) || zero(x.Src[1]) {
						constant = true
					}
				}
			}
			if replacement >= 0 || constant {
				y := *x
				if constant {
					y.Op = OpConst
					y.Imm = 0
					y.Src = [2]Reg{}
				} else {
					y.Op = OpMove
					y.Src = [2]Reg{x.Src[replacement]}
				}
				b.Insts[i] = &y
				x = &y
				changed = true
			}
			if x.Dst != NoReg {
				types[x.Dst] = x.Ty
				defs[x.Dst] = x
			}
		}
	}
	return changed
}

// localOnlyUses reports whether every read of r is inside block b.
func localOnlyUses(f *Func, b *Block, r Reg) bool {
	for _, other := range f.Blocks {
		if other == b {
			continue
		}
		for _, i := range other.Insts {
			for _, u := range i.Uses() {
				if u == r {
					return false
				}
			}
		}
		if other.Term != nil {
			for _, u := range termRegUses(other.Term) {
				if u == r {
					return false
				}
			}
		}
	}
	return true
}
