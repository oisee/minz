package mir2

// No-wrap range facts for narrow index arithmetic (eZ80 ADL).
//
// Under the ADL pointer ABI a 16-bit offset is widened to 24 bits before the
// address add, so rewriting sym + (i + k) as (sym + k) + i, or a ptr_add of
// i + c as a field access c past ptr_add i, is exact only when i + k does not
// wrap at i's width (#370: arr[i + 1] with i = 65535 must read arr[0]).
// rangeFacts proves that from what the MIR shows, conservatively: every
// question it cannot answer gets the full range of the value's width.
//
// A value's range at a block b is its range at its definition, intersected
// with the comparison facts that hold at b:
//
//   - definition: constants; moves; zero extension of an unsigned byte; AND
//     with a value of known range; logical right shift, left shift and
//     multiply by a constant; add and sub whose exact result stays inside
//     the width (otherwise the full range); a byte-typed value is 0..255;
//     a block parameter is the union of its incoming arguments, each
//     refined by the branch that passes it (a loop-carried parameter comes
//     out as the full range: the recursion through the back edge is cut;
//     an edge passing the parameter itself back adds nothing).
//     Loads and everything else get the full range of their width.
//   - facts: a br_if on an unsigned compare (ult, ule, ugt, uge, eq; the
//     else edge with the negated condition), a cond_ret on one (its Then
//     edge) and a br_if2 (eq, ult, ugt edges) give a fact on each edge;
//     when the edge's target has the branching block as its only
//     predecessor, the fact holds in every block that target dominates.
//     Signed compares and ne give nothing.
//     "x < y" bounds x by hi(y)-1 and y by lo(x)+1; "x <= y" by hi(y) and
//     lo(x). SSA makes the fact hold for the compared values wherever the
//     successor dominates (no redefinition is possible in between).
//
// Operands of a fact are matched by register through moves, and two loads
// of the same global (addr_of @G, non-volatile, same type) count as one
// value when the first dominates the second and no instruction that could
// write memory (anything but pure arithmetic, address formation and
// non-volatile loads) lies on any path between them. That is what C
// lowering produces for "if (n > limit) n = limit": the global is loaded
// once for the test and again for the assignment.
//
// Every register involved must have exactly one definition (instruction,
// block parameter or function parameter); otherwise its range is the full
// range of its width. Only 8- and 16-bit integer values are tracked, as
// unsigned bit patterns (exact for add and sub, whose wrap is what is
// being excluded).
type rangeFacts struct {
	f        *Func
	dom      map[string]map[string]bool
	blocks   map[string]*Block
	preds    map[string][]*Block
	def      map[Reg]*Inst
	defBlock map[Reg]*Block
	defPos   map[Reg]int
	param    map[Reg]*Block // block parameters: their block
	paramIdx map[Reg]int
	ndef     map[Reg]int
	width    map[Reg]int
	facts    []rangeEdgeFact
	memo     map[rangeKey]valueRange
	busy     map[rangeKey]bool
	pure     map[string]int // per block: index of the first memory barrier, -1 none
	lastBar  map[string]int // per block: index of the last memory barrier, -1 none
	fwd      map[string][]string
}

type valueRange struct{ lo, hi int64 }

type rangeKey struct {
	r     Reg
	block string
}

// rangeEdgeFact: "x cond y" (an unsigned compare or eq) holds on the edge
// from block at to block to, for the values x and y had when at's
// terminator ran.
type rangeEdgeFact struct {
	x, y Reg
	cond CmpCond
	at   string
	to   string
}

const rangeFactsDepth = 12

func newRangeFacts(f *Func) *rangeFacts {
	u := &rangeFacts{
		f:        f,
		dom:      reachableDominators(f),
		blocks:   map[string]*Block{},
		preds:    map[string][]*Block{},
		def:      map[Reg]*Inst{},
		defBlock: map[Reg]*Block{},
		defPos:   map[Reg]int{},
		param:    map[Reg]*Block{},
		paramIdx: map[Reg]int{},
		ndef:     map[Reg]int{},
		width:    map[Reg]int{},
		memo:     map[rangeKey]valueRange{},
		busy:     map[rangeKey]bool{},
		pure:     map[string]int{},
		lastBar:  map[string]int{},
		fwd:      map[string][]string{},
	}
	setWidth := func(r Reg, t Ty) {
		if t != nil && IsInt(t) && !IsPointer(t) && (t.Width() == 8 || t.Width() == 16) {
			u.width[r] = t.Width()
		}
	}
	for _, p := range f.Contract.Params {
		u.ndef[p.Reg]++
		setWidth(p.Reg, p.Ty)
	}
	for _, b := range f.Blocks {
		u.blocks[b.Label] = b
		for n, p := range b.Params {
			u.ndef[p.Dst]++
			u.param[p.Dst] = b
			u.paramIdx[p.Dst] = n
			setWidth(p.Dst, p.Ty)
		}
		first, last := -1, -1
		for n, x := range b.Insts {
			if x.Dst != NoReg {
				u.ndef[x.Dst]++
				u.def[x.Dst] = x
				u.defBlock[x.Dst] = b
				u.defPos[x.Dst] = n
				setWidth(x.Dst, x.Ty)
			}
			for _, r := range x.ExtraRets {
				u.ndef[r] += 2
			}
			if x.Asm != nil {
				for _, r := range x.Asm.Outs {
					u.ndef[r] += 2
				}
			}
			if rangeMemoryBarrier(x) {
				if first < 0 {
					first = n
				}
				last = n
			}
		}
		u.pure[b.Label], u.lastBar[b.Label] = first, last
	}
	if len(f.Blocks) > 0 {
		for _, p := range f.Blocks[0].Params {
			u.ndef[p.Dst] += 2 // entry parameters: values from outside
		}
	}
	for _, b := range f.Blocks {
		for _, l := range b.Successors() {
			if u.blocks[l] != nil {
				u.preds[l] = append(u.preds[l], b)
				u.fwd[b.Label] = append(u.fwd[b.Label], l)
			}
		}
	}
	for _, b := range f.Blocks {
		for _, e := range u.edgeFacts(b) {
			if p := u.preds[e.to]; len(p) == 1 && p[0] == b {
				u.facts = append(u.facts, e)
			}
		}
	}
	return u
}

// edgeFacts lists the compare facts of b's terminator, one per outgoing
// edge it decides: br_if on a compare (both edges, the else edge with the
// negated condition), cond_ret on a compare (the edge to Then) and br_if2
// (lhs == rhs, lhs < rhs, lhs > rhs, unsigned). An edge whose target is
// also reached by another edge of the same terminator gets no fact.
func (u *rangeFacts) edgeFacts(b *Block) []rangeEdgeFact {
	cmpOf := func(r Reg) *Inst {
		if r == NoReg || u.ndef[r] != 1 {
			return nil
		}
		c := u.def[r]
		for c != nil && c.Op == OpMove && u.ndef[c.Src[0]] == 1 {
			c = u.def[c.Src[0]]
		}
		if c == nil || c.Op != OpCmp {
			return nil
		}
		return c
	}
	var out []rangeEdgeFact
	add := func(x, y Reg, cond CmpCond, to string) {
		switch cond {
		case CmpUlt, CmpUle, CmpUgt, CmpUge, CmpEq:
			out = append(out, rangeEdgeFact{x: x, y: y, cond: cond, at: b.Label, to: to})
		}
	}
	switch t := b.Term.(type) {
	case *TermBrIf:
		if c := cmpOf(t.Cond); c != nil && t.Then != t.Else {
			add(c.Src[0], c.Src[1], c.Cond, t.Then)
			add(c.Src[0], c.Src[1], c.Cond.Negate(), t.Else)
		}
	case *TermCondRet:
		if c := cmpOf(t.Cond); c != nil {
			add(c.Src[0], c.Src[1], c.Cond, t.Then)
		}
	case *TermBrIf2:
		if t.Lhs != NoReg && t.Rhs != NoReg && t.Eq != t.Lt && t.Eq != t.Gt && t.Lt != t.Gt {
			add(t.Lhs, t.Rhs, CmpEq, t.Eq)
			add(t.Lhs, t.Rhs, CmpUlt, t.Lt)
			add(t.Lhs, t.Rhs, CmpUgt, t.Gt)
		}
	}
	return out
}

// rangeMemoryBarrier: x may write memory (or is not known not to). Pure
// arithmetic, address formation and non-volatile loads are not barriers.
func rangeMemoryBarrier(x *Inst) bool {
	if x.Asm != nil || len(x.ExtraRets) != 0 {
		return true
	}
	switch x.Op {
	case OpAdd, OpSub, OpMul, OpAnd, OpOr, OpXor, OpShl, OpShr, OpSar,
		OpNeg, OpNot, OpExt, OpSext, OpTrunc, OpCmp, OpConst, OpMove,
		OpAddrOf, OpField, OpPtrAdd, OpPtrBump, OpPackBytes:
		return false
	case OpLoad:
		return x.Volatile
	}
	return true
}

func (u *rangeFacts) full(r Reg) (valueRange, bool) {
	w, ok := u.width[r]
	if !ok {
		return valueRange{}, false
	}
	return valueRange{0, int64(1)<<uint(w) - 1}, true
}

// dominates: block a dominates block b (both reachable).
func (u *rangeFacts) dominates(a, b string) bool {
	return u.dom[b] != nil && u.dom[b][a]
}

// RangeAt returns bounds on the bit pattern of r (read as unsigned) wherever
// block b executes, and false when r is not a tracked 8/16-bit integer.
func (u *rangeFacts) RangeAt(r Reg, b *Block) (lo, hi int64, ok bool) {
	v, ok := u.rangeAt(r, b.Label, 0)
	return v.lo, v.hi, ok
}

// AddNoWrap reports whether i + k, for a constant k >= 0, provably stays at
// or below limit (and so does not wrap at i's width when limit is the width
// maximum) wherever block b executes.
func (u *rangeFacts) AddNoWrap(i Reg, k int64, b *Block, limit int64) bool {
	if k < 0 {
		return false
	}
	_, hi, ok := u.RangeAt(i, b)
	return ok && hi+k <= limit
}

func (u *rangeFacts) rangeAt(r Reg, block string, depth int) (valueRange, bool) {
	fr, ok := u.full(r)
	if !ok {
		return valueRange{}, false
	}
	if u.ndef[r] != 1 || depth > rangeFactsDepth || u.dom[block] == nil {
		return fr, true
	}
	key := rangeKey{r, block}
	if v, ok := u.memo[key]; ok {
		return v, true
	}
	if u.busy[key] {
		return fr, true
	}
	u.busy[key] = true
	v := u.defRange(r, depth)
	for _, fact := range u.facts {
		if u.dominates(fact.to, block) {
			v = u.refine(r, v, fact, depth)
		}
	}
	delete(u.busy, key)
	if v.lo > v.hi { // contradictory facts: unreachable; keep it sound
		v = fr
	}
	u.memo[key] = v
	return v, true
}

// defRange bounds r where it is defined (its definition block's facts
// included through the operands' ranges at that block).
func (u *rangeFacts) defRange(r Reg, depth int) valueRange {
	fr, _ := u.full(r)
	max := fr.hi
	if pb := u.param[r]; pb != nil {
		return u.paramRange(r, pb, depth)
	}
	x := u.def[r]
	if x == nil {
		return fr
	}
	at := u.defBlock[r].Label
	opnd := func(n int) (valueRange, bool) {
		if x.Src[n] == NoReg {
			return valueRange{}, false
		}
		return u.rangeAt(x.Src[n], at, depth+1)
	}
	constant := func(n int) (int64, bool) {
		c := u.def[x.Src[n]]
		if x.Src[n] == NoReg || c == nil || c.Op != OpConst || u.ndef[x.Src[n]] != 1 || c.Ty == nil {
			return 0, false
		}
		return maskToWidth(c.Imm, c.Ty), true
	}
	clip := func(v valueRange) valueRange {
		if v.lo < 0 || v.hi > max || v.lo > v.hi {
			return fr
		}
		return v
	}
	switch x.Op {
	case OpConst:
		v := maskToWidth(x.Imm, x.Ty)
		return clip(valueRange{v, v})
	case OpMove:
		if a, ok := opnd(0); ok && u.width[x.Src[0]] == u.width[r] {
			return clip(a)
		}
	case OpExt:
		if x.SrcTy != nil && !IsSigned(x.SrcTy) && x.SrcTy.Width() == 8 {
			if a, ok := opnd(0); ok && a.hi <= 255 {
				return clip(a)
			}
			return clip(valueRange{0, 255})
		}
	case OpAnd:
		a, oka := opnd(0)
		b, okb := opnd(1)
		hi := max
		if oka && a.hi < hi {
			hi = a.hi
		}
		if okb && b.hi < hi {
			hi = b.hi
		}
		return clip(valueRange{0, hi})
	case OpShr:
		if k, ok := constant(1); ok && k < 16 {
			if a, ok := opnd(0); ok {
				return clip(valueRange{a.lo >> uint(k), a.hi >> uint(k)})
			}
			return clip(valueRange{0, max >> uint(k)})
		}
	case OpShl, OpMul:
		k, ok := constant(1)
		n := 0
		if !ok && x.Op == OpMul {
			k, ok = constant(0)
			n = 1
		}
		if !ok {
			break
		}
		factor := k
		if x.Op == OpShl {
			if k > 15 {
				break
			}
			factor = int64(1) << uint(k)
		}
		if a, ok := opnd(n); ok && a.hi*factor <= max {
			return clip(valueRange{a.lo * factor, a.hi * factor})
		}
	case OpAdd:
		a, oka := opnd(0)
		b, okb := opnd(1)
		if oka && okb && a.hi+b.hi <= max {
			return clip(valueRange{a.lo + b.lo, a.hi + b.hi})
		}
	case OpSub:
		a, oka := opnd(0)
		b, okb := opnd(1)
		if oka && okb && a.lo-b.hi >= 0 {
			return clip(valueRange{a.lo - b.hi, a.hi - b.lo})
		}
	}
	return fr
}

// paramRange: the union of the incoming arguments of block parameter r,
// each at its predecessor and refined by that predecessor's branch.
func (u *rangeFacts) paramRange(r Reg, pb *Block, depth int) valueRange {
	fr, _ := u.full(r)
	idx := u.paramIdx[r]
	var out valueRange
	seen := false
	for _, q := range u.preds[pb.Label] {
		if u.dom[q.Label] == nil {
			continue // unreachable predecessor
		}
		var args []Reg
		edges := 0
		q.Term.ForEachEdge(func(target string, a []Reg, off int) {
			if target != pb.Label {
				return
			}
			edges++
			if idx-off >= 0 && idx-off < len(a) {
				args = a
				args = args[idx-off : idx-off+1]
			} else {
				args = nil
			}
		})
		if edges != 1 || len(args) != 1 {
			return fr
		}
		a := args[0]
		if u.through(a) == r {
			continue // the parameter passed back unchanged (an invariant)
		}
		if u.width[a] != u.width[r] {
			return fr
		}
		v, ok := u.rangeAt(a, q.Label, depth+1)
		if !ok {
			return fr
		}
		for _, fact := range u.edgeFacts(q) {
			if fact.to == pb.Label {
				v = u.refine(a, v, fact, depth)
			}
		}
		if !seen {
			out, seen = v, true
		} else {
			if v.lo < out.lo {
				out.lo = v.lo
			}
			if v.hi > out.hi {
				out.hi = v.hi
			}
		}
	}
	if !seen || out.lo > out.hi {
		return fr
	}
	return out
}

// refine intersects v, the range of r, with what fact says about r.
func (u *rangeFacts) refine(r Reg, v valueRange, fact rangeEdgeFact, depth int) valueRange {
	x, y := fact.x, fact.y
	if x == NoReg || y == NoReg || u.width[x] == 0 || u.width[x] != u.width[y] || u.width[x] != u.width[r] {
		return v
	}
	// Normalise to a < b (strict), a <= b or a == b.
	var a, b Reg
	strict, eq := false, false
	switch fact.cond {
	case CmpEq:
		a, b, eq = x, y, true
	case CmpUlt:
		a, b, strict = x, y, true
	case CmpUle:
		a, b = x, y
	case CmpUgt:
		a, b, strict = y, x, true
	case CmpUge:
		a, b = y, x
	default:
		return v
	}
	// The other operand's range is taken at the block whose terminator
	// decided the edge (it dominates every block the fact holds in).
	at := u.blocks[fact.at]
	if at == nil {
		return v
	}
	d := int64(0)
	if strict {
		d = 1
	}
	if u.sameValue(r, a) {
		if eq {
			if o, ok := u.rangeAt(b, at.Label, depth+1); ok {
				v = intersectRange(v, o)
			}
		} else if o, ok := u.rangeAt(b, at.Label, depth+1); ok && o.hi-d < v.hi {
			v.hi = o.hi - d
		}
	}
	if u.sameValue(r, b) {
		if eq {
			if o, ok := u.rangeAt(a, at.Label, depth+1); ok {
				v = intersectRange(v, o)
			}
		} else if o, ok := u.rangeAt(a, at.Label, depth+1); ok && o.lo+d > v.lo {
			v.lo = o.lo + d
		}
	}
	return v
}

func intersectRange(a, b valueRange) valueRange {
	if b.lo > a.lo {
		a.lo = b.lo
	}
	if b.hi < a.hi {
		a.hi = b.hi
	}
	return a
}

// through follows single-definition moves of the same width.
func (u *rangeFacts) through(r Reg) Reg {
	for n := 0; n < 16; n++ {
		x := u.def[r]
		if x == nil || x.Op != OpMove || u.ndef[r] != 1 || u.ndef[x.Src[0]] != 1 || u.width[x.Src[0]] != u.width[r] {
			return r
		}
		r = x.Src[0]
	}
	return r
}

// sameValue: r and s hold the same value wherever r is read after s's
// definition point (see the type comment for loads).
func (u *rangeFacts) sameValue(r, s Reg) bool {
	r, s = u.through(r), u.through(s)
	if r == s {
		return u.ndef[r] == 1
	}
	return u.sameGlobalLoad(r, s) || u.sameGlobalLoad(s, r)
}

// sameGlobalLoad: a and b are loads of the same global symbol, a's
// definition dominates b's, and no memory barrier lies on any path from a
// to b.
func (u *rangeFacts) sameGlobalLoad(a, b Reg) bool {
	la, lb := u.def[a], u.def[b]
	if la == nil || lb == nil || u.ndef[a] != 1 || u.ndef[b] != 1 || la.Op != OpLoad || lb.Op != OpLoad ||
		la.Volatile || lb.Volatile || la.Ty == nil || lb.Ty == nil || la.Ty != lb.Ty {
		return false
	}
	sa, sb := u.globalSym(la.Src[0]), u.globalSym(lb.Src[0])
	if sa == "" || sa != sb {
		return false
	}
	ba, bb := u.defBlock[a], u.defBlock[b]
	pa, pb := u.defPos[a], u.defPos[b]
	if ba == bb {
		if pa >= pb {
			return false
		}
		for n := pa + 1; n < pb; n++ {
			if rangeMemoryBarrier(ba.Insts[n]) {
				return false
			}
		}
		// A path leaving the block and coming back would pass a's
		// definition again (a dominates b's position): no other path.
		return true
	}
	if !u.dominates(ba.Label, bb.Label) {
		return false
	}
	// a's block after a, b's block before b, and every block on a path
	// between them (reachable from a's block's successors and reaching b's
	// block) must be barrier-free.
	if l := u.lastBar[ba.Label]; l > pa {
		return false
	}
	if f := u.pure[bb.Label]; f >= 0 && f < pb {
		return false
	}
	// Blocks on some path from a's block to b's block: reachable from a's
	// block's successors and reaching b's block. Each must be barrier-free
	// as a whole, except a's block (a path leaving it has passed a again)
	// and b's block when it is not on a cycle (checked up to b above).
	reach := u.closure(u.fwd[ba.Label], func(l string) []string { return u.fwd[l] })
	var into []string
	for _, p := range u.preds[bb.Label] {
		into = append(into, p.Label)
	}
	back := u.closure(into, func(l string) []string {
		var out []string
		for _, p := range u.preds[l] {
			out = append(out, p.Label)
		}
		return out
	})
	for l := range reach {
		if !back[l] || l == ba.Label {
			continue
		}
		if u.pure[l] >= 0 {
			return false
		}
	}
	return true
}

func (u *rangeFacts) closure(start []string, next func(string) []string) map[string]bool {
	seen := map[string]bool{}
	stack := append([]string(nil), start...)
	for len(stack) > 0 {
		l := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[l] {
			continue
		}
		seen[l] = true
		stack = append(stack, next(l)...)
	}
	return seen
}

// globalSym: r is a single-definition addr_of of a global symbol.
func (u *rangeFacts) globalSym(r Reg) string {
	r = u.through(r)
	x := u.def[r]
	if x == nil || x.Op != OpAddrOf || u.ndef[r] != 1 || x.Sym == "" {
		return ""
	}
	return x.Sym
}

// noWrapProof: the exact (unwrapped) sum of a word add of the constant k
// is at most hi.
type noWrapProof struct {
	k, hi int64
}

// MarkADLNoWrapAdds records, for every 16-bit add of a constant k in 1..255
// to a non-constant word value i in f, an upper bound on the exact sum i + k
// when rangeFacts proves one below 2^16 (f must be in SSA form). The eZ80
// address fold (ptrAddConstantFolds) reads these proofs after allocation.
// Returns the number of adds with a proof.
func MarkADLNoWrapAdds(f *Func) int {
	f.noWrapAdds = nil
	if f == nil || len(f.Blocks) == 0 || verifyFunc(f) != nil {
		return 0
	}
	var u *rangeFacts
	n := 0
	for _, b := range f.Blocks {
		for _, x := range b.Insts {
			if x.Op != OpAdd || x.Ty == nil || x.Ty.Width() != 16 || x.Src[0] == NoReg || x.Src[1] == NoReg || x.Src[0] == x.Src[1] {
				continue
			}
			if u == nil {
				u = newRangeFacts(f)
			}
			for side := 0; side < 2; side++ {
				c := u.def[x.Src[side]]
				if c == nil || c.Op != OpConst || u.ndef[x.Src[side]] != 1 || c.Ty == nil {
					continue
				}
				k := maskToWidth(c.Imm, c.Ty)
				if k < 1 || k > 255 {
					continue
				}
				i := x.Src[1-side]
				if ci := u.def[i]; ci != nil && ci.Op == OpConst {
					continue
				}
				_, hi, ok := u.RangeAt(i, b)
				if !ok || u.width[i] != 16 || hi+k > 0xFFFF {
					continue
				}
				if f.noWrapAdds == nil {
					f.noWrapAdds = map[*Inst]noWrapProof{}
				}
				f.noWrapAdds[x] = noWrapProof{k: k, hi: hi + k}
				n++
				break
			}
		}
	}
	return n
}
