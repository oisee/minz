package mir2

// ShareADLIndexArithmetic shares the index arithmetic of array accesses
// across blocks for the eZ80 ADL target (speed profile), before allocation.
//
// The frontends lower every subscript separately: ptx[i] and pty[i] each
// zero-extend i and shift it, and ptx[i+1] adds 1 to the byte index, extends
// and shifts again. In ADL each separately computed offset is a 16-bit value
// whose bits 16-23 are unspecified, so every ptr_add widens it again unless
// the text pass (adl_upper.go) can prove the upper byte. Two rewrites, both
// plain MIR that the verifier and the MIR VM check like any other:
//
//  1. Dominator-scoped value numbering of the pure arithmetic that feeds an
//     address (ext, sext, shl, add, sub, mul, ptr_add, field; constants and
//     address symbols compare by value). A later copy of an available value
//     becomes a move. A value is reused only when no call or inline assembly
//     lies on any path from its definition to the reuse, so sharing never
//     makes a value live across a call (which would cost caller saves).
//
//  2. Adjacent elements: ptr_add B, scale(ext(i + c)) with a dominating
//     ptr_add P = B + scale(ext(i)) becomes field P, c<<k when i + c is
//     proven not to wrap at the width of i (a loop induction counting up by
//     1 from a constant under an unsigned exit test, adlIndexNoWrap, or an
//     upper bound on i from rangeFacts, nowrap_range.go). Without
//     the proof the two forms differ (the byte sum wraps, the address does
//     not), so the rewrite is skipped.
//
// Returns the number of instructions rewritten.
func ShareADLIndexArithmetic(f *Func, cse bool) int {
	if f == nil || len(f.Blocks) < 2 || f.Attrs.HasAsm || !wordMaskFlagsUnobserved(f, NoReg) || verifyFunc(f) != nil {
		return 0
	}
	s := newADLIndexShare(f)
	s.cse = cse
	n := s.run()
	if n > 0 {
		PropagateCopies(f)
		DeadStoreElim(f)
	}
	return n
}

type adlIndexShare struct {
	f        *Func
	dom      map[string]map[string]bool
	blocks   map[string]*Block
	children map[string][]*Block
	preds    map[string][]*Block
	defs     map[Reg]*Inst
	types    map[Reg]Ty
	needed   map[Reg]bool
	replaced map[Reg]Reg
	loops    []*NaturalLoop
	hasCall  map[string]bool
	cse      bool
	changed  int
	ranges   *rangeFacts // built on first use (nowrap_range.go)
}

type adlValueKey struct {
	op         Op
	ty, srcTy  Ty
	a, b       string
	imm        int64
	sym        string
	offsetSign OffsetSign
}

type adlAvail struct {
	reg   Reg
	block *Block
	pos   int
}

// adlAdjKey names the base address, the index register and the scaling of
// an access ptr_add B, scale_k(ext(i)).
type adlAdjKey struct {
	base  string
	index Reg
	shift int64
	ext   bool
}

func newADLIndexShare(f *Func) *adlIndexShare {
	s := &adlIndexShare{
		f:        f,
		dom:      reachableDominators(f),
		blocks:   map[string]*Block{},
		children: map[string][]*Block{},
		preds:    map[string][]*Block{},
		defs:     map[Reg]*Inst{},
		types:    map[Reg]Ty{},
		needed:   map[Reg]bool{},
		replaced: map[Reg]Reg{},
		hasCall:  map[string]bool{},
	}
	for _, p := range f.Contract.Params {
		s.types[p.Reg] = p.Ty
	}
	for _, b := range f.Blocks {
		s.blocks[b.Label] = b
		for _, p := range b.Params {
			s.types[p.Dst] = p.Ty
		}
		for _, x := range b.Insts {
			if x.Dst != NoReg {
				s.defs[x.Dst] = x
				s.types[x.Dst] = x.Ty
			}
			if adlIndexBarrier(x) {
				s.hasCall[b.Label] = true
			}
		}
	}
	for _, b := range f.Blocks {
		if b.Term == nil {
			continue
		}
		for _, l := range b.Term.Successors() {
			if t := s.blocks[l]; t != nil {
				s.preds[l] = append(s.preds[l], b)
			}
		}
	}
	// Immediate dominator: the strict dominator with the largest set.
	for _, b := range f.Blocks {
		ds, ok := s.dom[b.Label]
		if !ok || b == f.Blocks[0] {
			continue
		}
		var idom string
		best := -1
		for d := range ds {
			if d == b.Label {
				continue
			}
			if n := len(s.dom[d]); n > best {
				best, idom = n, d
			}
		}
		if idom != "" {
			s.children[idom] = append(s.children[idom], b)
		}
	}
	// Values that feed an address.
	var mark func(Reg)
	mark = func(r Reg) {
		if r == NoReg || s.needed[r] {
			return
		}
		s.needed[r] = true
		if x := s.defs[r]; x != nil {
			switch x.Op {
			case OpAdd, OpSub, OpShl, OpMul, OpExt, OpSext, OpPtrAdd, OpField, OpMove:
				mark(x.Src[0])
				if x.Op != OpField && x.Op != OpMove && x.Op != OpExt && x.Op != OpSext {
					mark(x.Src[1])
				}
			}
		}
	}
	for _, b := range f.Blocks {
		for _, x := range b.Insts {
			switch x.Op {
			case OpPtrAdd:
				mark(x.Src[0])
				mark(x.Src[1])
			case OpLoad, OpStore, OpField:
				mark(x.Src[0])
			}
		}
	}
	s.loops = AnalyzeNaturalLoops(f)
	return s
}

func adlIndexBarrier(x *Inst) bool {
	switch x.Op {
	case OpCall, OpCallIndirect, OpCallCond, OpAsm:
		return true
	}
	return x.ByteLoop != nil
}

func (s *adlIndexShare) resolve(r Reg) Reg {
	for n := 0; n < 64; n++ {
		t, ok := s.replaced[r]
		if !ok {
			return r
		}
		r = t
	}
	return r
}

// canon names a register's value: constants and address symbols by value,
// anything else by register.
func (s *adlIndexShare) canon(r Reg) string {
	r = s.resolve(r)
	if r == NoReg {
		return "-"
	}
	if x := s.defs[r]; x != nil && !x.ClsHard {
		switch x.Op {
		case OpConst:
			if x.Ty != nil {
				return "c" + x.Ty.String() + ":" + itoa64(truncate(Value{I: x.Imm}, x.Ty).I)
			}
		case OpAddrOf:
			return "a:" + x.Sym
		}
	}
	return "r" + itoa64(int64(r))
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [24]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func (s *adlIndexShare) shareable(x *Inst) bool {
	if x.Dst == NoReg || x.Ty == nil || x.ClsHard || x.WideMul != nil || x.SequentialBytes || x.FallibleCY || x.ByteLoop != nil || !s.needed[x.Dst] {
		return false
	}
	switch x.Op {
	case OpExt, OpSext, OpShl, OpAdd, OpSub, OpMul, OpPtrAdd, OpField:
		return true
	}
	return false
}

// adlShareAcrossBlocks: a one-instruction add, sub or extension of values
// that stay live anyway is cheaper to recompute than to keep in a register
// across blocks (measured: ct_window, whose v0+j shared between two
// subscripts in different blocks raised pressure and spilled); scaled
// indices and addresses are shared.
func adlShareAcrossBlocks(op Op) bool {
	switch op {
	case OpShl, OpMul, OpPtrAdd, OpField:
		return true
	}
	return false
}

func (s *adlIndexShare) key(x *Inst) adlValueKey {
	k := adlValueKey{op: x.Op, ty: x.Ty, srcTy: x.SrcTy, a: s.canon(x.Src[0]), imm: x.Imm, sym: x.Sym, offsetSign: x.OffsetSign}
	switch x.Op {
	case OpExt, OpSext, OpField:
	default:
		k.b = s.canon(x.Src[1])
	}
	if (x.Op == OpAdd || x.Op == OpMul) && k.b < k.a {
		k.a, k.b = k.b, k.a
	}
	return k
}

// callFree reports that no call lies after position i of d, before position
// j of c, or in any block on a path from d to c that avoids d.
func (s *adlIndexShare) callFree(d *Block, i int, c *Block, j int) bool {
	if d == c {
		for _, x := range d.Insts[i+1 : j] {
			if adlIndexBarrier(x) {
				return false
			}
		}
		return true
	}
	for _, x := range d.Insts[i+1:] {
		if adlIndexBarrier(x) {
			return false
		}
	}
	for _, x := range c.Insts[:j] {
		if adlIndexBarrier(x) {
			return false
		}
	}
	// Blocks reachable from d's successors without passing d.
	fwd := map[string]bool{}
	work := []string{}
	if d.Term != nil {
		work = append(work, d.Term.Successors()...)
	}
	for len(work) > 0 {
		l := work[len(work)-1]
		work = work[:len(work)-1]
		if l == d.Label || fwd[l] || s.blocks[l] == nil {
			continue
		}
		fwd[l] = true
		work = append(work, s.blocks[l].Term.Successors()...)
	}
	// Blocks that reach c (through at least one edge) without passing d.
	bwd := map[string]bool{}
	var wb []*Block
	wb = append(wb, s.preds[c.Label]...)
	for len(wb) > 0 {
		b := wb[len(wb)-1]
		wb = wb[:len(wb)-1]
		if b == d || bwd[b.Label] {
			continue
		}
		bwd[b.Label] = true
		wb = append(wb, s.preds[b.Label]...)
	}
	for l := range fwd {
		if bwd[l] && s.hasCall[l] {
			return false
		}
	}
	return true
}

// decompose reads an offset as scale_k(ext(i + c)): shl by a constant k
// (or none), an optional zero extension from u8 to u16, and an optional add
// of a small constant c. ok is false for anything else.
func (s *adlIndexShare) decompose(off Reg) (i Reg, c int64, k int64, ext bool, ok bool) {
	r := s.resolve(off)
	x := s.defs[r]
	if x != nil && x.Op == OpShl && !x.ClsHard && x.Ty != nil && x.Ty.Width() == 16 {
		cx := s.defs[s.resolve(x.Src[1])]
		if cx == nil || cx.Op != OpConst || cx.Imm < 1 || cx.Imm > 8 {
			return NoReg, 0, 0, false, false
		}
		k = cx.Imm
		r = s.resolve(x.Src[0])
		x = s.defs[r]
	}
	if x != nil && x.Op == OpExt && !x.ClsHard && x.Ty != nil && x.Ty.Width() == 16 && x.SrcTy != nil && x.SrcTy.Width() == 8 && !IsSigned(x.SrcTy) {
		ext = true
		r = s.resolve(x.Src[0])
		x = s.defs[r]
	}
	t := s.types[r]
	if t == nil || IsPointer(t) || !IsInt(t) || IsSigned(t) {
		return NoReg, 0, 0, false, false
	}
	if ext && t.Width() != 8 || !ext && (t.Width() != 16 || k != 0) {
		// A 16-bit index scaled by a shift wraps at 16 bits before the
		// 24-bit address add; only unscaled 16-bit indices are read.
		return NoReg, 0, 0, false, false
	}
	if x != nil && x.Op == OpAdd && !x.ClsHard && x.Ty != nil && x.Ty.Width() == t.Width() {
		for n := 0; n < 2; n++ {
			cx := s.defs[s.resolve(x.Src[n])]
			if cx != nil && cx.Op == OpConst && !cx.ClsHard {
				v := truncate(Value{I: cx.Imm}, x.Ty).I
				if v >= 1 && v <= 4 {
					return s.resolve(x.Src[1-n]), v, k, ext, true
				}
			}
		}
	}
	return r, 0, k, ext, true
}

// adlIndexNoWrap proves that i + c does not wrap at the width of i in
// block b: i is the header parameter of a natural loop containing b,
// starting at a constant and stepping by +1, and the header stays in the
// loop only when i + c2 < bound (unsigned, same width) for a constant c2.
// At the header i <= M-1-c2 (M = 2^width): true for the initial value, and
// when the test passes i + c2 <= M-2, so the next value i+1 <= M-1-c2
// (induction). Past the test, i <= M-2-c2. So i + c cannot wrap when c <= c2
// (header) or c <= c2+1 (other loop blocks).
func (s *adlIndexShare) noWrap(i Reg, c int64, b *Block) bool {
	t := s.types[i]
	if t == nil || IsSigned(t) || t.Width() != 8 && t.Width() != 16 {
		return false
	}
	m := int64(1) << uint(t.Width())
	if s.inductionNoWrap(i, c, b, t, m) {
		return true
	}
	// Otherwise the range facts: i's upper bound from compares, masks,
	// byte extensions and constants (nowrap_range.go).
	if s.ranges == nil {
		s.ranges = newRangeFacts(s.f)
	}
	return s.ranges.AddNoWrap(i, c, b, m-1)
}

func (s *adlIndexShare) inductionNoWrap(i Reg, c int64, b *Block, t Ty, m int64) bool {
	for _, l := range s.loops {
		// Calls in the loop (Opaque) do not matter: the induction is SSA.
		if !l.Blocks[b.Label] {
			continue
		}
		for _, iv := range l.Inductions {
			if iv.Param.Dst != i || iv.Step != 1 {
				continue
			}
			init := s.defs[s.resolve(iv.Initial)]
			if init == nil || init.Op != OpConst {
				continue
			}
			var cond Reg
			var stay string
			switch tm := l.Header.Term.(type) {
			case *TermCondRet:
				cond, stay = tm.Cond, tm.Then
			case *TermBrIf:
				cond, stay = tm.Cond, tm.Then
				if l.Blocks[tm.Else] {
					continue
				}
			default:
				continue
			}
			if !l.Blocks[stay] {
				continue
			}
			cmp := s.defs[s.resolve(cond)]
			if cmp == nil || cmp.Op != OpCmp || cmp.Cond != CmpUlt {
				continue
			}
			if bt := s.types[s.resolve(cmp.Src[1])]; bt == nil || bt.Width() != t.Width() {
				continue
			}
			lhs := s.resolve(cmp.Src[0])
			c2 := int64(-1)
			if lhs == i {
				c2 = 0
			} else if a := s.defs[lhs]; a != nil && a.Op == OpAdd && a.Ty != nil && a.Ty.Width() == t.Width() {
				for n := 0; n < 2; n++ {
					cx := s.defs[s.resolve(a.Src[n])]
					if s.resolve(a.Src[1-n]) == i && cx != nil && cx.Op == OpConst {
						if v := truncate(Value{I: cx.Imm}, a.Ty).I; v >= 0 && v < m {
							c2 = v
						}
					}
				}
			}
			if c2 < 0 {
				continue
			}
			iv0 := truncate(Value{I: init.Imm}, t).I
			if iv0 < 0 || iv0 > m-1-c2 {
				continue
			}
			limit := c2
			if b != l.Header {
				limit = c2 + 1
			}
			if c <= limit {
				return true
			}
		}
	}
	return false
}

func (s *adlIndexShare) run() int {
	avail := map[adlValueKey][]adlAvail{}
	adj := map[adlAdjKey][]adlAvail{}
	var walk func(b *Block)
	walk = func(b *Block) {
		var pushed []adlValueKey
		var pushedAdj []adlAdjKey
		for pos, x := range b.Insts {
			for n, r := range x.Src {
				if r != NoReg {
					x.Src[n] = s.resolve(r)
				}
			}
			if !s.shareable(x) {
				continue
			}
			if x.Op == OpPtrAdd && x.Ty != nil && IsPointer(x.Ty) {
				if s.adjacent(x, b, pos, adj) {
					continue
				}
			}
			k := s.key(x)
			if list := avail[k]; len(list) > 0 && s.cse {
				e := list[len(list)-1]
				if (e.block == b || adlShareAcrossBlocks(x.Op)) && s.callFree(e.block, e.pos, b, pos) {
					s.replaced[x.Dst] = e.reg
					x.Op, x.Src = OpMove, [2]Reg{e.reg, NoReg}
					x.Imm, x.Sym, x.SrcTy, x.OffsetSign, x.InBounds = 0, "", nil, 0, false
					s.changed++
					continue
				}
			}
			avail[k] = append(avail[k], adlAvail{x.Dst, b, pos})
			pushed = append(pushed, k)
			if x.Op == OpPtrAdd && x.Ty != nil && IsPointer(x.Ty) {
				if i, c, sh, ext, ok := s.decompose(x.Src[1]); ok && c == 0 {
					ak := adlAdjKey{s.canon(x.Src[0]), i, sh, ext}
					adj[ak] = append(adj[ak], adlAvail{x.Dst, b, pos})
					pushedAdj = append(pushedAdj, ak)
				}
			}
		}
		for _, c := range s.children[b.Label] {
			walk(c)
		}
		for _, k := range pushed {
			avail[k] = avail[k][:len(avail[k])-1]
		}
		for _, k := range pushedAdj {
			adj[k] = adj[k][:len(adj[k])-1]
		}
	}
	walk(s.f.Blocks[0])
	return s.changed
}

// adjacent rewrites x = ptr_add B, scale_k(ext(i + c)) into field P, c<<k for
// an available P = ptr_add B, scale_k(ext(i)).
func (s *adlIndexShare) adjacent(x *Inst, b *Block, pos int, adj map[adlAdjKey][]adlAvail) bool {
	i, c, sh, ext, ok := s.decompose(x.Src[1])
	if !ok || c == 0 {
		return false
	}
	list := adj[adlAdjKey{s.canon(x.Src[0]), i, sh, ext}]
	if len(list) == 0 {
		return false
	}
	e := list[len(list)-1]
	if !s.callFree(e.block, e.pos, b, pos) || !s.noWrap(i, c, b) {
		return false
	}
	x.Op = OpField
	x.Src = [2]Reg{e.reg, NoReg}
	x.Imm = c << uint(sh)
	x.SrcTy, x.OffsetSign, x.InBounds, x.Sym = nil, 0, false, ""
	s.changed++
	return true
}
