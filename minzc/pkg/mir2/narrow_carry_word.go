package mir2

// NarrowByteCarryWords rewrites the 8.8 fixed-point fraction idiom
//
//	t  = add yl, sl : u16       (yl, sl both zero-extended bytes)
//	hi = shr t, 8               (0 or 1: the carry out of the byte add)
//	yl' = and t, 255            (the byte sum)
//
// into byte arithmetic: t8 = add yl8, sl8 : u8; hi = ext (cmp.ult t8, yl8);
// yl' = ext t8. The 9-bit sum of two bytes has the byte sum as its low byte
// and the add's carry, which is t8 < yl8, as bit 8: exact for all inputs. A
// word block parameter whose incoming values are all zero-extended bytes
// (constants 0..255, ext of u8, AND with a constant 0..255, or the
// parameter itself / another such parameter) becomes a byte parameter,
// zero-extended once at the top of its block, so the loop carries the
// fraction and its step in byte registers rather than register pairs.
//
// An add is admitted only when every use of t is one of shr t,8 (or sar:
// t <= 510), and t,255, or trunc t to a byte, and nothing else reads t
// (no edge argument, no other instruction). A parameter is narrowed only
// when that lets an admitted add narrow (directly, or through another
// narrowed parameter); otherwise the extension would only add work.
// Returns the number of adds rewritten.
func NarrowByteCarryWords(f *Func) int {
	if f == nil || len(f.Blocks) < 2 || f.Attrs.HasAsm || verifyFunc(f) != nil {
		return 0
	}
	defs := map[Reg]*Inst{}
	defBlock := map[Reg]*Block{}
	ndef := map[Reg]int{}
	paramOf := map[Reg]*Block{}
	paramIdx := map[Reg]int{}
	for _, p := range f.Contract.Params {
		ndef[p.Reg]++
	}
	for _, b := range f.Blocks {
		if _, djnz := b.Term.(*TermDJNZ); djnz {
			// a DJNZ edge carries an implicit counter argument; keep it simple
			return 0
		}
		for i, p := range b.Params {
			ndef[p.Dst]++
			paramOf[p.Dst] = b
			paramIdx[p.Dst] = i
		}
		for _, x := range b.Insts {
			if x.Dst != NoReg {
				ndef[x.Dst]++
				defs[x.Dst] = x
				defBlock[x.Dst] = b
			}
			for _, r := range x.ExtraRets {
				ndef[r]++
			}
		}
	}
	users := map[Reg][]*Inst{}
	inTerm := map[Reg]bool{}
	for _, b := range f.Blocks {
		for _, x := range b.Insts {
			for _, r := range x.Uses() {
				users[r] = append(users[r], x)
			}
		}
		for _, r := range termRegUses(b.Term) {
			inTerm[r] = true
		}
	}
	word := func(t Ty) bool { return t != nil && t.Width() == 16 && (t == TyU16 || t == TyI16) }
	constOf := func(r Reg) (int64, bool) {
		x := defs[r]
		if x == nil || x.Op != OpConst || x.ClsHard {
			return 0, false
		}
		return x.Imm, true
	}
	// incoming[p] lists the values every edge passes for block parameter p.
	incoming := map[Reg][]Reg{}
	for _, b := range f.Blocks {
		b.Term.ForEachEdge(func(target string, args []Reg, off int) {
			t := f.BlockByLabel(target)
			if t == nil {
				return
			}
			for i, a := range args {
				if i+off < len(t.Params) {
					p := t.Params[i+off].Dst
					incoming[p] = append(incoming[p], a)
				}
			}
		})
	}
	// byteable: r is a 16-bit value that is the zero extension of a byte.
	// Parameters are assumed byteable while their incoming values are
	// checked (an optimistic fixpoint over the cycle through the back edge);
	// sums of admitted adds count through their `and t,255` use.
	var admitted map[*Inst]bool
	var params map[Reg]bool
	var byteable func(r Reg, assume map[Reg]bool) bool
	byteable = func(r Reg, assume map[Reg]bool) bool {
		if ndef[r] != 1 {
			return false
		}
		if v, ok := constOf(r); ok {
			return v >= 0 && v <= 255
		}
		if p := paramOf[r]; p != nil {
			if !word(p.Params[paramIdx[r]].Ty) || p == f.Blocks[0] {
				return false
			}
			if assume[r] || params[r] {
				return true
			}
			assume[r] = true
			ins := incoming[r]
			if len(ins) == 0 || len(ins) != countPredecessorEdges(f, p.Label) {
				return false
			}
			for _, a := range ins {
				if a != r && !byteable(a, assume) {
					return false
				}
			}
			return true
		}
		x := defs[r]
		if x == nil || x.ClsHard || !word(x.Ty) {
			return false
		}
		switch x.Op {
		case OpExt:
			return x.SrcTy == TyU8
		case OpAnd:
			for s := 0; s < 2; s++ {
				if v, ok := constOf(x.Src[s]); ok && v >= 0 && v <= 255 {
					return true
				}
			}
		}
		return false
	}
	// Admissible adds: every use is shr/sar 8, and 255 or trunc to a byte.
	admissible := func(x *Inst) bool {
		if x.Op != OpAdd || x.ClsHard || !word(x.Ty) || x.Dst == NoReg || ndef[x.Dst] != 1 || inTerm[x.Dst] || x.FallibleCY || x.Volatile {
			return false
		}
		if len(users[x.Dst]) == 0 {
			return false
		}
		for _, u := range users[x.Dst] {
			switch u.Op {
			case OpShr, OpSar:
				if u.Src[0] != x.Dst || u.Src[1] == x.Dst {
					return false
				}
				if v, ok := constOf(u.Src[1]); !ok || v != 8 {
					return false
				}
			case OpAnd:
				o := u.Src[0]
				if o == x.Dst {
					o = u.Src[1]
				}
				if v, ok := constOf(o); !ok || v != 255 || u.Src[0] == u.Src[1] {
					return false
				}
			case OpTrunc:
				if u.Ty != TyU8 && u.Ty != TyI8 {
					return false
				}
			default:
				return false
			}
			if u.ClsHard || !word(u.Ty) && u.Op != OpTrunc {
				return false
			}
		}
		return true
	}
	admitted = map[*Inst]bool{}
	params = map[Reg]bool{}
	for _, b := range f.Blocks {
		for _, x := range b.Insts {
			if !admissible(x) {
				continue
			}
			assume := map[Reg]bool{}
			if byteable(x.Src[0], assume) && byteable(x.Src[1], assume) {
				admitted[x] = true
				for r := range assume {
					params[r] = true
				}
			}
		}
	}
	if len(admitted) == 0 {
		return 0
	}
	// A parameter's incoming values must all resolve (an assumption made
	// for one add may have failed for another path); re-check them all
	// with the final set, dropping any that does not hold, to a fixpoint.
	for changed := true; changed; {
		changed = false
		for p := range params {
			ok := true
			for _, a := range incoming[p] {
				if a != p && !params[a] && !byteable(a, map[Reg]bool{}) {
					ok = false
				}
			}
			if !ok {
				delete(params, p)
				changed = true
			}
		}
		for x := range admitted {
			for s := 0; s < 2; s++ {
				r := x.Src[s]
				if paramOf[r] != nil && !params[r] {
					delete(admitted, x)
					changed = true
					break
				}
			}
		}
	}
	if len(admitted) == 0 {
		return 0
	}
	src := func(x *Inst) (int, string) { return x.SrcLine, x.SrcFile }
	// Narrow the parameters: the old register becomes `ext p8` at the top
	// of the block; edge arguments are replaced below.
	narrow := map[Reg]Reg{} // word value -> its byte
	for p := range params {
		b := paramOf[p]
		i := paramIdx[p]
		p8 := f.AllocReg()
		cls, ty := b.Params[i].Class, b.Params[i].Ty
		b.Params[i] = BlockParam{Dst: p8, Ty: TyU8, Class: ClassGeneral}
		ext := &Inst{Op: OpExt, Dst: p, Src: [2]Reg{p8}, SrcTy: TyU8, Ty: ty, Cls: cls}
		b.Insts = append([]*Inst{ext}, b.Insts...)
		defs[p] = ext
		defBlock[p] = b
		narrow[p] = p8
	}
	// byteOf returns the byte of a byteable word value, inserting a trunc
	// right after an AND that produces it, or a byte constant before the
	// instruction at index `at` of block `in` (at < 0: before the terminator).
	insertAfter := func(def *Inst, y *Inst) {
		b := defBlock[def.Dst]
		for k, z := range b.Insts {
			if z == def {
				b.Insts = append(b.Insts[:k+1], append([]*Inst{y}, b.Insts[k+1:]...)...)
				return
			}
		}
		panic("narrow carry: definition not found")
	}
	var byteOf func(r Reg, in *Block, before *Inst) Reg
	byteOf = func(r Reg, in *Block, before *Inst) Reg {
		if v, ok := narrow[r]; ok {
			return v
		}
		if v, ok := constOf(r); ok {
			c := f.AllocReg()
			y := &Inst{Op: OpConst, Dst: c, Imm: v, Ty: TyU8, Cls: ClassGeneral}
			if before == nil {
				in.Insts = append(in.Insts, y)
			} else {
				for k, z := range in.Insts {
					if z == before {
						in.Insts = append(in.Insts[:k], append([]*Inst{y}, in.Insts[k:]...)...)
						break
					}
				}
			}
			return c
		}
		x := defs[r]
		switch x.Op {
		case OpExt:
			narrow[r] = x.Src[0]
			return x.Src[0]
		case OpAnd:
			t := f.AllocReg()
			l, fl := src(x)
			insertAfter(x, &Inst{Op: OpTrunc, Dst: t, Src: [2]Reg{r}, SrcTy: x.Ty, Ty: TyU8, Cls: ClassGeneral, SrcLine: l, SrcFile: fl})
			narrow[r] = t
			return t
		}
		panic("narrow carry: value is not a byte")
	}
	// Rewrite the adds (in block order, so a sum's byte exists before an
	// edge or a later add reads it).
	n := 0
	for _, b := range f.Blocks {
		for k := 0; k < len(b.Insts); k++ {
			x := b.Insts[k]
			if !admitted[x] {
				continue
			}
			a8 := byteOf(x.Src[0], b, x)
			b8 := byteOf(x.Src[1], b, x)
			// byteOf may have inserted constants before x
			for b.Insts[k] != x {
				k++
			}
			l, fl := src(x)
			t8, c := f.AllocReg(), f.AllocReg()
			sum := &Inst{Op: OpAdd, Dst: t8, Src: [2]Reg{a8, b8}, Ty: TyU8, Cls: ClassGeneral, SrcLine: l, SrcFile: fl}
			// The carry is t8 < a8 and equally t8 < b8. Compare with the
			// operand that is not loop-carried state where there is one, so
			// the old fraction dies at the add and the sum can take its home.
			cmpWith := b8
			if params[x.Src[1]] && !params[x.Src[0]] {
				cmpWith = a8
			}
			carry := &Inst{Op: OpCmp, Dst: c, Src: [2]Reg{t8, cmpWith}, Cond: CmpUlt, SrcTy: TyU8, Ty: TyBool, Cls: ClassFlag, SrcLine: l, SrcFile: fl}
			needCarry := false
			var firstCarryUse *Inst
			for _, u := range users[x.Dst] {
				switch u.Op {
				case OpShr, OpSar:
					needCarry = true
					if firstCarryUse == nil {
						firstCarryUse = u
					}
					*u = Inst{Op: OpExt, Dst: u.Dst, Src: [2]Reg{c}, SrcTy: TyBool, Ty: u.Ty, Cls: u.Cls, SrcLine: u.SrcLine, SrcFile: u.SrcFile}
				case OpAnd:
					*u = Inst{Op: OpExt, Dst: u.Dst, Src: [2]Reg{t8}, SrcTy: TyU8, Ty: u.Ty, Cls: u.Cls, SrcLine: u.SrcLine, SrcFile: u.SrcFile}
					narrow[u.Dst] = t8
				case OpTrunc:
					*u = Inst{Op: OpMove, Dst: u.Dst, Src: [2]Reg{t8}, Ty: u.Ty, Cls: u.Cls, SrcLine: u.SrcLine, SrcFile: u.SrcFile}
				}
			}
			// x itself stays (dead now; DSE removes it). The compare goes
			// right before the carry's first use when that is later in this
			// block (no flag value held across other arithmetic), else after
			// the sum.
			b.Insts = append(b.Insts[:k+1], append([]*Inst{sum}, b.Insts[k+1:]...)...)
			k++
			if needCarry {
				at := k + 1
				for q := k + 1; q < len(b.Insts); q++ {
					if b.Insts[q] == firstCarryUse {
						at = q
						break
					}
				}
				b.Insts = append(b.Insts[:at], append([]*Inst{carry}, b.Insts[at:]...)...)
			}
			n++
		}
	}
	// Edge arguments of the narrowed parameters.
	for _, b := range f.Blocks {
		b.Term.ForEachEdge(func(target string, args []Reg, off int) {
			t := f.BlockByLabel(target)
			for i, a := range args {
				if i+off >= len(t.Params) {
					continue
				}
				p8 := t.Params[i+off].Dst
				var p Reg = NoReg
				for w, v := range narrow {
					if v == p8 && paramOf[w] == t {
						p = w
					}
				}
				if p == NoReg || !params[p] {
					continue
				}
				args[i] = byteOf(a, b, nil)
			}
		})
	}
	DeadStoreElim(f)
	PropagateCopies(f)
	if err := verifyFunc(f); err != nil {
		panic("narrow carry: " + err.Error())
	}
	return n
}

// countPredecessorEdges counts the edges (not blocks) entering label.
func countPredecessorEdges(f *Func, label string) int {
	n := 0
	for _, b := range f.Blocks {
		for _, s := range b.Successors() {
			if s == label {
				n++
			}
		}
	}
	return n
}
