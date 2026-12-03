package mir2

import "slices"

// FoldEarlyExitIntoLoopBound folds a constant early exit tested first in
// every iteration into the loop's bound:
//
//	P:  ...                         jmp H(init)
//	H(c, ...):  t1 = cmp.le c, U    exit unless t1      (return RV)
//	B:  ... (pure)  t2 = cmp.gt c, K    exit if t2      (return RV)
//	    ... rest of the body, back to H
//
// becomes
//
//	P:  k = const K ; s = cmp.le U, k ; br_if s, J(U), Pk
//	Pk: k' = const K ; jmp J(k')
//	J(m):  jmp H(init)
//	H(c, ...):  t1 = cmp.le c, m    exit unless t1      (return RV)
//	B:  ... (pure)  jmp N
//
// Exact conditions (each checked):
//   - H is the header of a natural loop with one entering block P that
//     jumps to it unconditionally; B is H's in-loop successor, entered only
//     from H, and the test is B's terminator.
//   - Both tests compare the same register c (a header parameter) on the
//     left, with the same signedness; U is loop-invariant (defined before
//     the loop), K a constant that fits c's type; each comparison feeds
//     only its branch.
//   - Both exits leave the function the same way: a return (cond_ret, or a
//     branch to a block that only returns) of the same registers, so the
//     function's result and every later effect are the same whichever test
//     fires. Those registers are defined before H's test, so they hold the
//     same values at both tests.
//   - Nothing between the two tests has an effect: B's instructions before
//     its test are pure (no store, call, I/O, asm, patch, volatile or
//     hard-class instruction, no division), so skipping them on the
//     iteration that leaves is invisible.
//
// Then in every iteration "c <= U and then c <= K" (leaving the same way
// when either fails) is "c <= min(U, K)", evaluated once before the loop.
// No monotonicity of c is needed: the two tests run back to back on the
// same value. A strict bound (c < U) folds with c <= K as c < min(U, K+1)
// and a test c >= K as c <= K-1, when K±1 fits the type; the header test
// may also exit on true (c > U). Returns the number of loops folded.
func FoldEarlyExitIntoLoopBound(f *Func) int {
	if f == nil || len(f.Blocks) < 3 {
		return 0
	}
	n := 0
	for {
		if !foldOneEarlyExit(f) {
			return n
		}
		n++
	}
}

// earlyExitPure reports an instruction that may be skipped on the
// iteration that leaves (no effect, cannot trap).
func earlyExitPure(x *Inst) bool {
	if x.Volatile || x.ClsHard || x.FallibleCY || x.Asm != nil || len(x.ExtraRets) != 0 || x.SequentialBytes {
		return false
	}
	switch x.Op {
	case OpConst, OpMove, OpCmp, OpAdd, OpSub, OpAnd, OpOr, OpXor, OpShl, OpShr, OpSar,
		OpExt, OpSext, OpTrunc, OpNeg, OpNot, OpAddrOf, OpPtrAdd, OpPtrBump, OpField, OpMul, OpLoad:
		return true
	}
	return false
}

func foldOneEarlyExit(f *Func) bool {
	defs := map[Reg]*Inst{}
	ndef := map[Reg]int{}
	types := map[Reg]Ty{}
	for _, p := range f.Contract.Params {
		ndef[p.Reg]++
		types[p.Reg] = p.Ty
	}
	for _, b := range f.Blocks {
		for _, p := range b.Params {
			ndef[p.Dst]++
			types[p.Dst] = p.Ty
		}
		for _, x := range b.Insts {
			if x.Dst != NoReg {
				defs[x.Dst] = x
				ndef[x.Dst]++
				types[x.Dst] = x.Ty
			}
		}
	}
	uses := countRegUses(f)
	// retOf returns the values a block returns when it does nothing but
	// return.
	retOf := func(label string, args []Reg) ([]Reg, bool) {
		x := f.BlockByLabel(label)
		if x == nil || len(x.Params) != 0 || len(args) != 0 || len(x.Insts) != 0 {
			return nil, false
		}
		r, ok := x.Term.(*TermRet)
		if !ok {
			return nil, false
		}
		return r.Vals, true
	}
	// exitTest reads a block's terminator as "continue to next while cond
	// is (contOnTrue), else return rv".
	type exitTest struct {
		cond       Reg
		contOnTrue bool
		next       string
		nextArgs   []Reg
		rv         []Reg
	}
	readExit := func(b *Block, inLoop map[string]bool) (exitTest, bool) {
		switch t := b.Term.(type) {
		case *TermCondRet:
			return exitTest{t.Cond, true, t.Then, t.ThenArgs, t.Vals}, inLoop[t.Then]
		case *TermBrIf:
			if inLoop[t.Then] && !inLoop[t.Else] {
				rv, ok := retOf(t.Else, t.ElseArgs)
				return exitTest{t.Cond, true, t.Then, t.ThenArgs, rv}, ok
			}
			if inLoop[t.Else] && !inLoop[t.Then] {
				rv, ok := retOf(t.Then, t.ThenArgs)
				return exitTest{t.Cond, false, t.Else, t.ElseArgs, rv}, ok
			}
		}
		return exitTest{}, false
	}
	// contCond returns the comparison of an exit test as the condition to
	// continue: c cond bound.
	contCond := func(e exitTest, b *Block) (*Inst, CmpCond, bool) {
		x := defs[e.cond]
		if x == nil || x.Op != OpCmp || x.ClsHard || x.FlagsOnly || ndef[e.cond] != 1 || uses[e.cond] != 1 || !slices.Contains(b.Insts, x) {
			return nil, 0, false
		}
		c := x.Cond
		if !e.contOnTrue {
			c = c.Negate()
		}
		switch c {
		case CmpLt, CmpLe, CmpUlt, CmpUle:
			return x, c, true
		}
		return nil, 0, false
	}
	for _, l := range AnalyzeNaturalLoops(f) {
		h, p := l.Header, l.Preheader
		if l.Entry == nil || l.Entry.Target != h.Label {
			continue
		}
		eh, ok := readExit(h, l.Blocks)
		if !ok || len(eh.nextArgs) != 0 {
			continue
		}
		hc, condH, ok := contCond(eh, h)
		if !ok {
			continue
		}
		c, u := hc.Src[0], hc.Src[1]
		isParam := false
		for _, bp := range h.Params {
			isParam = isParam || bp.Dst == c
		}
		// U's value before the loop (a header parameter passed around
		// unchanged has its entering value).
		u0, inv := l.Invariant[u]
		if !isParam || !inv || ndef[u] != 1 || ndef[u0] != 1 || types[u0] != types[u] {
			continue
		}
		ty := types[c]
		if ty == nil || ty.Width() != 8 && ty.Width() != 16 || types[u] == nil || types[u].Width() != ty.Width() {
			continue
		}
		b := f.BlockByLabel(eh.next)
		if b == nil || b == h || len(b.Params) != 0 || countPredecessors(f, b.Label) != 1 {
			continue
		}
		eb, ok := readExit(b, l.Blocks)
		if !ok || !slices.Equal(eb.rv, eh.rv) {
			continue
		}
		bc, condB, ok := contCond(eb, b)
		if !ok || bc.Src[0] != c || bc != b.Insts[len(b.Insts)-1] {
			continue
		}
		signed := condH == CmpLt || condH == CmpLe
		if signed != (condB == CmpLt || condB == CmpLe) {
			continue
		}
		kd := defs[bc.Src[1]]
		if kd == nil || kd.Op != OpConst || kd.ClsHard || ndef[bc.Src[1]] != 1 {
			continue
		}
		pure := true
		for _, x := range b.Insts[:len(b.Insts)-1] {
			pure = pure && earlyExitPure(x)
		}
		if !pure {
			continue
		}
		w := uint(ty.Width())
		k := kd.Imm & (int64(1)<<w - 1)
		lo, hi := int64(0), int64(1)<<w-1
		if signed {
			if k >= int64(1)<<(w-1) {
				k -= int64(1) << w
			}
			lo, hi = -(int64(1) << (w - 1)), int64(1)<<(w-1)-1
		}
		// The test's bound in the header's strictness.
		strictH := condH == CmpLt || condH == CmpUlt
		strictB := condB == CmpLt || condB == CmpUlt
		switch {
		case strictH && !strictB:
			k++
		case !strictH && strictB:
			k--
		}
		if k < lo || k > hi {
			continue
		}
		// P: k = const ; s = cmp.le U, k ; br_if s, J(U), Pk
		// Pk: k' = const ; jmp J(k')
		// The edge constant is defined in Pk, so it does not interfere with
		// U and both can share m's home (U, m and the constant are then one
		// value to the allocator, as U alone was before).
		kr, sr, mr, kr2 := f.AllocReg(), f.AllocReg(), f.AllocReg(), f.AllocReg()
		leCond := CmpLe
		if !signed {
			leCond = CmpUle
		}
		line, file := hc.SrcLine, hc.SrcFile
		cls := ClassGeneral
		if ty.Width() == 16 {
			cls = ClassPair
		}
		p.Insts = append(p.Insts,
			&Inst{Op: OpConst, Dst: kr, Imm: k, Ty: ty, Cls: cls, SrcLine: line, SrcFile: file},
			&Inst{Op: OpCmp, Dst: sr, Cond: leCond, Src: [2]Reg{u0, kr}, SrcTy: ty, Ty: TyBool, Cls: ClassFlag, SrcLine: line, SrcFile: file})
		pk := &Block{Label: h.Label + "_eb_k", Insts: []*Inst{{Op: OpConst, Dst: kr2, Imm: k, Ty: ty, Cls: cls, SrcLine: line, SrcFile: file}}}
		j := &Block{Label: h.Label + "_eb_min", Params: []BlockParam{{Dst: mr, Ty: ty, Class: cls}}}
		pk.Term = &TermJmp{Target: j.Label, Args: []Reg{kr2}}
		j.Term = &TermJmp{Target: h.Label, Args: l.Entry.Args}
		p.Term = &TermBrIf{Cond: sr, Then: j.Label, ThenArgs: []Reg{u0}, Else: pk.Label}
		at := slices.Index(f.Blocks, p) + 1
		f.Blocks = slices.Insert(f.Blocks, at, pk, j)
		hc.Src[1] = mr
		// B leaves no more: its test goes.
		b.Insts = b.Insts[:len(b.Insts)-1]
		b.Term = &TermJmp{Target: eb.next, Args: eb.nextArgs}
		if uses[bc.Src[1]] == 1 {
			b.Insts = slices.DeleteFunc(b.Insts, func(x *Inst) bool { return x == kd })
		}
		EliminateDeadBlocks(f)
		return true
	}
	return false
}
