package mir2

import "slices"

// Widening multiplies for the eZ80 ADL target (W29; ADR 0054).
//
// The scene code of the first real ADL program multiplies 16-bit values by
// 8- or 16-bit values and keeps a 16-bit window of the product:
//
//	(a as i32 * b as i32 >> 7) as i16        (rotation by a table sine)
//	((x as i32 * c as i32 - z as i32 * s as i32) >> 7) as i16
//
// In MIR that is a 32-bit multiply of two extensions, a 32-bit shift and a
// truncation, which the emitter would run through its generic two-pair
// 32-bit paths (several hundred cycles, every value spilled). This pass
// recognises the shapes just before register allocation, where nothing but
// the allocator runs before the ADL emitter, and replaces them by 16-bit
// instructions annotated with Inst.WideMul:
//
//   - single product: trunc16(shift(mul(ext a, ext b), k)) becomes
//     `mul a, b : i16 {Shift k}`: the result is bits k..k+15 of the exact
//     product of a and b (each zero- or sign-extended as in the source).
//     Operand widths (16, 8) and (16, 16); k in 1..16 and k <= W-16 (W the
//     width of the multiply), which makes the source's bits k..k+15 exactly
//     those of the mathematical product, for sar and shr alike.
//   - whole products: a (16, 8) widening multiply whose product is used
//     as a 24/32-bit value keeps its type, reads the narrow operands
//     directly and is marked {Full}.
//   - sums: trunc16(shift(T, k)) where T is a tree of add/sub over (16, 8)
//     widening products becomes one `mul : i16 {Acc24}` per product (the
//     pair holds the product modulo 2^24, all 24 bits significant), 24-bit
//     add/sub `{Acc24}`, the root of which extracts bits k..k+15 of its sum
//     (`{Acc24, Extract, Shift k}`, the truncation's result). For k <= 8 the window lies in bits 0..23, which
//     arithmetic modulo 2^24 keeps exactly. For k > 8 the pass proves by
//     interval arithmetic over the operand types that the exact sum fits 24
//     bits (signed or unsigned), so its bits above 23 copy bit 23 (or are
//     zero); otherwise the shape is left alone.
//
// Why here and not in the emitter: the emitter sees one instruction at a
// time with allocated homes, and by then the 32-bit temporaries already have
// two-pair homes (or spill slots) and the extensions have run. Recognised in
// MIR, the allocator sees only 16-bit values (pairs) and byte operands. Why a
// marked OpMul and not a new opcode: every MIR consumer between here and the
// emitter (allocation, liveness, interference) treats it as an ordinary
// two-operand 16-bit instruction, which is exactly right for allocation; a
// new opcode would have to be taught to each of them. The rewrite runs for
// `-b ez80` only, after every MIR optimisation, so no pass ever reasons about
// the marked instructions' values. The low 16 bits of an Acc24 value are its
// value as an ordinary i16 multiply/add/sub would compute it.
//
// Admission: every intermediate (extensions, products, adds, the shift) has
// one definition and one use, all in one block; an operand register is not
// redefined between its extension and the instruction that replaces the
// multiply. A constant operand is admitted when it fits 8 or 16 bits.

// WideMul is the annotation of a recognised widening multiply (see above).
type WideMul struct {
	// Shift is k: the instruction's 16-bit result is bits k..k+15 of the
	// exact product (OpMul without Acc24) or of the 24-bit accumulator
	// (OpSar/OpShr with Acc24).
	Shift int
	// ASigned, BSigned: Src[0] / Src[1] of an OpMul are sign-extended in the
	// source (else zero-extended).
	ASigned, BSigned bool
	// Acc24: the value is a 24-bit accumulator held in one pair, all bits
	// significant (OpMul: product modulo 2^24; OpAdd/OpSub: 24-bit add/sub);
	// on OpSar/OpShr the instruction extracts the window from such a value.
	Acc24 bool
	// FillSigned (extraction with Shift > 8): bits above 23 of the exact sum
	// are copies of bit 23 (else zero).
	FillSigned bool
	// Full: a 16 x 8 multiply whose whole product is used; the result keeps
	// the instruction's 24/32-bit type and representation.
	Full bool
	// Extract (the root OpAdd/OpSub of a sum): the instruction's result is
	// the window Shift..Shift+15 of its 24-bit sum, not the sum.
	Extract bool
}

type wideOperand struct {
	reg    Reg
	width  int
	signed bool
	ext    *Inst // the extension (nil for a constant)
	extPos int
	konst  bool
	val    int64
	ty     Ty
}

func (o wideOperand) interval() (lo, hi int64) {
	if o.konst {
		return o.val, o.val
	}
	if o.signed {
		return -(int64(1) << (o.width - 1)), int64(1)<<(o.width-1) - 1
	}
	return 0, int64(1)<<o.width - 1
}

// RecognizeADLWideMul rewrites the widening-multiply shapes described above.
// It returns the number of shapes rewritten.
func RecognizeADLWideMul(f *Func) int {
	if f == nil {
		return 0
	}
	defs := map[Reg]int{}
	for _, p := range f.Contract.Params {
		defs[p.Reg]++
	}
	constDef := map[Reg]*Inst{}
	for _, b := range f.Blocks {
		for _, p := range b.Params {
			defs[p.Dst]++
		}
		for _, in := range b.Insts {
			if in.Dst != NoReg {
				defs[in.Dst]++
				if in.Op == OpConst {
					constDef[in.Dst] = in
				}
			}
			for _, r := range in.ExtraRets {
				defs[r]++
			}
			if in.Asm != nil {
				for _, r := range in.Asm.Outs {
					defs[r]++
				}
			}
		}
	}
	uses := countRegUses(f)
	n := 0
	for _, b := range f.Blocks {
		pos := map[*Inst]int{}
		defAt := map[Reg]int{}
		for i, in := range b.Insts {
			pos[in] = i
			if in.Dst != NoReg {
				defAt[in.Dst] = i
			}
		}
		retired := map[*Inst]bool{}
		// local returns the single-definition, single-use instruction of
		// this block that defines r before index `before`.
		local := func(r Reg, before int) *Inst {
			if r == NoReg || defs[r] != 1 || uses[r] != 1 {
				return nil
			}
			i, ok := defAt[r]
			if !ok || i >= before || retired[b.Insts[i]] {
				return nil
			}
			return b.Insts[i]
		}
		width := func(t Ty) int {
			if t == nil {
				return 0
			}
			return t.Width()
		}
		// operand describes one multiply operand of width w (the multiply's).
		operand := func(r Reg, at int, w int) (wideOperand, bool) {
			if c := constDef[r]; c != nil && defs[r] == 1 && width(c.Ty) == w {
				v := c.Imm
				if w < 64 {
					v &= int64(1)<<w - 1
					if IsSigned(c.Ty) && v >= int64(1)<<(w-1) {
						v -= int64(1) << w
					}
				}
				o := wideOperand{konst: true, val: v}
				switch {
				case v >= 0 && v <= 255:
					o.width, o.ty = 8, TyU8
				case v >= -128 && v < 0:
					o.width, o.signed, o.ty = 8, true, TyI8
				case v >= 0 && v <= 65535:
					o.width, o.ty = 16, TyU16
				case v >= -32768 && v < 0:
					o.width, o.signed, o.ty = 16, true, TyI16
				default:
					return o, false
				}
				return o, true
			}
			e := local(r, at)
			if e == nil || (e.Op != OpExt && e.Op != OpSext) || width(e.Ty) != w || e.Src[0] == NoReg {
				return wideOperand{}, false
			}
			sw := width(e.SrcTy)
			if sw != 8 && sw != 16 {
				return wideOperand{}, false
			}
			return wideOperand{reg: e.Src[0], width: sw, signed: e.Op == OpSext, ext: e, extPos: pos[e], ty: e.SrcTy}, true
		}
		// product reads a widening multiply; the wider operand comes first.
		product := func(x *Inst, w int) (wideOperand, wideOperand, bool) {
			if x.Op != OpMul || width(x.Ty) != w || x.ClsHard {
				return wideOperand{}, wideOperand{}, false
			}
			a, okA := operand(x.Src[0], pos[x], w)
			bb, okB := operand(x.Src[1], pos[x], w)
			if !okA || !okB || a.konst && bb.konst {
				return a, bb, false
			}
			if a.width < bb.width {
				a, bb = bb, a
			}
			if a.width != 16 {
				return a, bb, false
			}
			return a, bb, true
		}
		// stable reports that an operand's register holds, at index at, the
		// value its extension read.
		stable := func(o wideOperand, at int) bool {
			return o.konst || !redefinedBetween(b, o.extPos, at, o.reg)
		}
		// materialise returns the register of an operand, creating a narrow
		// constant before `before` for a constant operand.
		var inserts []struct {
			before *Inst
			c      *Inst
		}
		materialise := func(o wideOperand, before *Inst) Reg {
			if !o.konst {
				return o.reg
			}
			r := f.AllocReg()
			c := &Inst{Op: OpConst, Dst: r, Imm: o.val, Ty: o.ty, Cls: ClassGeneral}
			if o.width == 16 {
				c.Cls = ClassPair
			}
			inserts = append(inserts, struct {
				before *Inst
				c      *Inst
			}{before, c})
			return r
		}
		retireOperand := func(o wideOperand) {
			if o.ext != nil {
				retired[o.ext] = true
			}
		}
		// 16 x 16 single products (k >= 8) whose operands are registers:
		// candidates for taking over a plain word multiply of the same
		// operands (shareADLWordProducts).
		var words []*Inst
		for i, t := range b.Insts {
			if retired[t] || t.Op != OpTrunc || width(t.Ty) != 16 || t.ClsHard || t.SrcTy == nil {
				continue
			}
			w := width(t.SrcTy)
			if w != 24 && w != 32 {
				continue
			}
			s := local(t.Src[0], i)
			if s == nil || (s.Op != OpSar && s.Op != OpShr) || width(s.Ty) != w {
				continue
			}
			kc := constDef[s.Src[1]]
			if kc == nil || defs[s.Src[1]] != 1 {
				continue
			}
			k := int(kc.Imm)
			if k < 1 || k > 16 || k > w-16 {
				continue
			}
			x := local(s.Src[0], pos[s])
			if x == nil || width(x.Ty) != w {
				continue
			}
			if x.Op == OpMul {
				a, bb, ok := product(x, w)
				if !ok || !stable(a, i) || !stable(bb, i) {
					continue
				}
				nm := &Inst{Op: OpMul, Dst: t.Dst, Ty: t.Ty, Cls: t.Cls, SrcLine: t.SrcLine, SrcFile: t.SrcFile,
					WideMul: &WideMul{Shift: k, ASigned: a.signed, BSigned: bb.signed}}
				nm.Src[0] = materialise(a, t)
				nm.Src[1] = materialise(bb, t)
				*t = *nm
				retired[s], retired[x] = true, true
				retireOperand(a)
				retireOperand(bb)
				if a.width == 16 && bb.width == 16 && !a.konst && !bb.konst && k >= 8 {
					words = append(words, t)
				}
				n++
				continue
			}
			if x.Op != OpAdd && x.Op != OpSub {
				continue
			}
			type leaf struct {
				mul  *Inst
				a, b wideOperand
			}
			var leaves []leaf
			var nodes []*Inst
			// walk returns the interval of the exact value of r.
			var walk func(r Reg, before int) (int64, int64, bool)
			walk = func(r Reg, before int) (int64, int64, bool) {
				y := local(r, before)
				if y == nil || width(y.Ty) != w || y.ClsHard || len(leaves) > 4 || len(nodes) > 4 {
					return 0, 0, false
				}
				switch y.Op {
				case OpMul:
					a, bb, ok := product(y, w)
					if !ok || bb.width != 8 || !stable(a, pos[y]) || !stable(bb, pos[y]) {
						return 0, 0, false
					}
					leaves = append(leaves, leaf{y, a, bb})
					alo, ahi := a.interval()
					blo, bhi := bb.interval()
					c := []int64{alo * blo, alo * bhi, ahi * blo, ahi * bhi}
					lo, hi := c[0], c[0]
					for _, v := range c[1:] {
						lo, hi = min(lo, v), max(hi, v)
					}
					return lo, hi, true
				case OpAdd, OpSub:
					nodes = append(nodes, y)
					llo, lhi, ok := walk(y.Src[0], pos[y])
					if !ok {
						return 0, 0, false
					}
					rlo, rhi, ok := walk(y.Src[1], pos[y])
					if !ok {
						return 0, 0, false
					}
					if y.Op == OpAdd {
						return llo + rlo, lhi + rhi, true
					}
					return llo - rhi, lhi - rlo, true
				}
				return 0, 0, false
			}
			lo, hi, ok := walk(s.Src[0], pos[s])
			if !ok || len(leaves) < 2 {
				continue
			}
			// The root takes over the truncation's result below: nothing
			// between the two may read or write that register.
			if touchedBetween(b, pos[x], i, t.Dst) {
				continue
			}
			fill := false
			if k > 8 {
				switch {
				case lo >= 0 && hi < 1<<24:
				case lo >= -(1<<23) && hi < 1<<23:
					fill = true
				default:
					continue
				}
			}
			for _, l := range leaves {
				nm := &Inst{Op: OpMul, Dst: l.mul.Dst, Ty: TyI16, Cls: ClassPointer, SrcLine: l.mul.SrcLine, SrcFile: l.mul.SrcFile,
					WideMul: &WideMul{Acc24: true, ASigned: l.a.signed, BSigned: l.b.signed}}
				nm.Src[0] = materialise(l.a, l.mul)
				nm.Src[1] = materialise(l.b, l.mul)
				*l.mul = *nm
				retireOperand(l.a)
				retireOperand(l.b)
			}
			for _, y := range nodes {
				y.Ty, y.Cls, y.ClsHard = TyI16, ClassPointer, false
				y.WideMul = &WideMul{Acc24: true}
			}
			// The root add/sub extracts the window itself: it takes over the
			// truncation's result (defined once, used only after it).
			x.Dst, x.Ty, x.Cls = t.Dst, t.Ty, t.Cls
			x.WideMul = &WideMul{Acc24: true, Extract: true, Shift: k, FillSigned: fill}
			retired[s], retired[t] = true, true
			n++
		}
		n += shareADLWordProducts(f, b, words, retired, defs, uses)
		// Whole products: a widening 16 x 8 multiply left over by the shapes
		// above keeps its wide type and loses its extensions.
		for i, x := range b.Insts {
			if retired[x] || x.Op != OpMul || x.WideMul != nil {
				continue
			}
			w := width(x.Ty)
			if w != 24 && w != 32 {
				continue
			}
			a, bb, ok := product(x, w)
			if !ok || bb.width != 8 || !stable(a, i) || !stable(bb, i) {
				continue
			}
			x.Src[0] = materialise(a, x)
			x.Src[1] = materialise(bb, x)
			x.WideMul = &WideMul{Full: true, ASigned: a.signed, BSigned: bb.signed}
			retireOperand(a)
			retireOperand(bb)
			n++
		}
		if len(retired) == 0 && len(inserts) == 0 {
			continue
		}
		// Shift constants left without a use go too.
		after := countRegUsesExcept(f, retired)
		kept := make([]*Inst, 0, len(b.Insts)+len(inserts))
		for _, in := range b.Insts {
			for _, ins := range inserts {
				if ins.before == in {
					kept = append(kept, ins.c)
				}
			}
			if retired[in] {
				continue
			}
			if in.Op == OpConst && in.Dst != NoReg && defs[in.Dst] == 1 && after[in.Dst] == 0 && uses[in.Dst] > 0 {
				continue
			}
			kept = append(kept, in)
		}
		b.Insts = kept
	}
	return n
}

// shareADLWordProducts gives a 16 x 16 window multiply `mul a, b {Shift k}`
// (k >= 8) the low word of its product as a second result when the same
// block also computes the wrapping word product of the same two values
// (`mul x, y : u16/i16`, either operand order): bits 0..15 of the exact
// product are the wrapping product whatever the operands' extensions, and
// the window code computes them on the way (z80codegen_mlt_wide.go).
// Operands are the same values when they are, or are word moves (bit
// reinterpretations such as u16(v)) of, the same register, every register
// on the way defined once. The plain multiply goes, with the moves that only
// fed it; its result becomes the window multiply's ExtraRets[0]. The merged
// instruction stands at the earlier of the two positions and reads the
// operands that instruction read. It returns the number of products shared.
func shareADLWordProducts(f *Func, b *Block, words []*Inst, retired map[*Inst]bool, defs, uses map[Reg]int) int {
	if len(words) == 0 {
		return 0
	}
	defInst := map[Reg]*Inst{}
	width := map[Reg]int{}
	for _, p := range f.Contract.Params {
		if p.Ty != nil {
			width[p.Reg] = p.Ty.Width()
		}
	}
	for _, bb := range f.Blocks {
		for _, p := range bb.Params {
			if p.Ty != nil {
				width[p.Dst] = p.Ty.Width()
			}
		}
		for _, x := range bb.Insts {
			if x.Dst != NoReg {
				defInst[x.Dst] = x
				if x.Ty != nil {
					width[x.Dst] = x.Ty.Width()
				}
			}
		}
	}
	root := func(r Reg) Reg {
		for i := 0; i < 8; i++ {
			d := defInst[r]
			if d == nil || d.Op != OpMove || d.ClsHard || defs[r] != 1 || width[r] != 16 || d.Src[0] == NoReg || width[d.Src[0]] != 16 {
				break
			}
			r = d.Src[0]
		}
		if defs[r] != 1 {
			return NoReg
		}
		return r
	}
	pos := map[*Inst]int{}
	for i, in := range b.Insts {
		pos[in] = i
	}
	n := 0
	for _, w := range words {
		if retired[w] || len(w.ExtraRets) != 0 {
			continue
		}
		wa, wb := root(w.Src[0]), root(w.Src[1])
		if wa == NoReg || wb == NoReg || wa == wb {
			continue
		}
		wi := pos[w]
		for pi, p := range b.Insts {
			if retired[p] || p == w || p.Op != OpMul || p.WideMul != nil || p.ClsHard || p.Volatile ||
				p.Ty == nil || p.Ty.Width() != 16 || p.Dst == NoReg || defs[p.Dst] != 1 || len(p.ExtraRets) != 0 {
				continue
			}
			pa, pb := root(p.Src[0]), root(p.Src[1])
			same := pa == wa && pb == wb
			if !same && !(pa == wb && pb == wa) {
				continue
			}
			merged := *w
			merged.ExtraRets = []Reg{p.Dst}
			merged.ExtraRetTys = []Ty{p.Ty}
			merged.ExtraRetClasses = []RegClass{p.Cls}
			dead := p
			if pi < wi {
				// p's slot takes the merged instruction with p's operands
				// (defined before it, same values), in w's order; nothing
				// before w reads w's result (defined once).
				if same {
					merged.Src = p.Src
				} else {
					merged.Src = [2]Reg{p.Src[1], p.Src[0]}
				}
				dead = &Inst{Src: w.Src}
				*p = merged
				retired[w] = true
			} else {
				*w = merged
				retired[p] = true
			}
			// Moves that fed only the multiply that went.
			for _, r := range dead.Src {
				if d := defInst[r]; d != nil && d.Op == OpMove && uses[r] == 1 && slices.Contains(b.Insts, d) && r != merged.Src[0] && r != merged.Src[1] {
					retired[d] = true
				}
			}
			n++
			break
		}
	}
	return n
}

// countRegUsesExcept counts uses like countRegUses, ignoring the
// instructions in skip.
func countRegUsesExcept(f *Func, skip map[*Inst]bool) map[Reg]int {
	u := make(map[Reg]int)
	for _, b := range f.Blocks {
		for _, in := range b.Insts {
			if skip[in] {
				continue
			}
			for _, r := range in.Uses() {
				u[r]++
			}
		}
		if b.Term != nil {
			for _, r := range termRegUses(b.Term) {
				u[r]++
			}
		}
	}
	return u
}

// ADLWideMulClobberCost is the allocation cost added to a register home of
// a value live across a marked multiply instruction that overwrites that
// register (the emitter then saves and restores it: PUSH/POP, 21 T on the
// Z80 cost scale of the table).
const ADLWideMulClobberCost = 21

// mltStagedMul reports a word multiply the eZ80 emitter computes with MLT
// through emitByteProduct (genMul16MLT): a 16-bit OpMul with no WideMul mark.
func mltStagedMul(in *Inst) bool {
	return in.Op == OpMul && in.WideMul == nil && in.Ty != nil && in.Ty.Width() == 16
}

// applyADLWideMulClobberCosts nudges values live across the instructions
// marked by RecognizeADLWideMul away from the registers their code writes
// (A, DE, HL; BC for 16 x 16), so the allocator weighs the emitter's saves.
// Only functions with marked instructions (eZ80 ADL) are affected. stage is
// the price of one save/restore; plainMul (the target-cost experiment) also
// counts the word multiplies the emitter stages through MLT with
// emitByteProduct, which saves A, DE, HL and BC when live across it.
func applyADLWideMulClobberCosts(f *Func, lr *LivenessResult, states map[Reg]*regState, locs []PhysLoc, weights map[string]int, stage int, plainMul bool) {
	if lr == nil {
		return
	}
	marked := false
	for _, b := range f.Blocks {
		for _, in := range b.Insts {
			if in.WideMul != nil || plainMul && mltStagedMul(in) {
				marked = true
			}
		}
	}
	if !marked {
		return
	}
	info := collectRegInfo(f)
	for bi, b := range f.Blocks {
		// Weighted by execution frequency like the node costs it competes
		// with, when those are (pbqp_frequency.go).
		bw := 1
		if weights != nil && weights[b.Label] > 0 {
			bw = weights[b.Label]
		}
		live := lr.LiveOut[bi].Clone()
		if b.Term != nil {
			for _, r := range b.Term.termUses() {
				live.Add(r)
			}
		}
		for ii := len(b.Insts) - 1; ii >= 0; ii-- {
			in := b.Insts[ii]
			live.Remove(in.Dst)
			for _, r := range in.ExtraRets {
				live.Remove(r)
			}
			if in.WideMul != nil || plainMul && mltStagedMul(in) {
				names := map[string]bool{"A": true, "D": true, "E": true, "H": true, "L": true, "DE": true, "HL": true}
				if in.WideMul == nil || in.Op == OpMul && !in.WideMul.Acc24 && !in.WideMul.Full && in.Src[1] != NoReg && info[in.Src[1]].Ty != nil && info[in.Src[1]].Ty.Width() == 16 {
					names["B"], names["C"], names["BC"] = true, true, true
				}
				live.Each(func(r Reg) {
					st := states[r]
					if st == nil {
						return
					}
					for i, loc := range locs {
						if loc.Kind == LocReg && names[loc.Name] && st.costs[i] < InfCost {
							st.costs[i] = min(st.costs[i]+stage*bw, InfCost-1)
						}
					}
				})
			}
			for _, r := range in.Uses() {
				if r != NoReg {
					live.Add(r)
				}
			}
			for _, r := range in.Args {
				if r != NoReg {
					live.Add(r)
				}
			}
			if in.Asm != nil {
				for _, r := range in.Asm.Ins {
					live.Add(r)
				}
			}
		}
	}
}

// touchedBetween reports whether r is read or written by b.Insts[from+1 .. to-1].
func touchedBetween(b *Block, from, to int, r Reg) bool {
	if redefinedBetween(b, from, to, r) {
		return true
	}
	for _, in := range b.Insts[from+1 : to] {
		for _, u := range in.Uses() {
			if u == r {
				return true
			}
		}
		for _, u := range in.Args {
			if u == r {
				return true
			}
		}
		if in.Asm != nil {
			for _, u := range in.Asm.Ins {
				if u == r {
					return true
				}
			}
		}
	}
	return false
}
