package mir2

import "fmt"

// ValueRepr is how a value is held in registers on a target (ADR 0056
// decision 4, "Stage C design"): a fact about the value on that target,
// separate from its type and from its storage layout. On a 16-bit-pair
// target (Z80, Z80N) no value is ReprPtr24, so every eZ80 width decision
// that asks for it is false there.
type ValueRepr uint8

const (
	// ReprNone: no register value (void, or no type known).
	ReprNone ValueRepr = iota
	// ReprByte: an integer or bool of at most 8 bits in one byte register.
	ReprByte
	// ReprWord: a 16-bit integer in one pair. On a 24-bit pair bits 16-23
	// are unspecified.
	ReprWord
	// ReprPtr16: a pointer in one 16-bit pair.
	ReprPtr16
	// ReprPtr24: a pointer in one whole 24-bit pair; all 24 bits are
	// significant (eZ80 ADL).
	ReprPtr24
	// ReprAggr: a struct or array value, which HIR lowers to its address;
	// one pair, handled as a word by the emitter today.
	ReprAggr
	// ReprWide: an integer of 24 or 32 bits split across a main and an
	// alternate pair (a two-pair home).
	ReprWide
)

func (r ValueRepr) String() string {
	switch r {
	case ReprNone:
		return "none"
	case ReprByte:
		return "byte"
	case ReprWord:
		return "word"
	case ReprPtr16:
		return "ptr16"
	case ReprPtr24:
		return "ptr24"
	case ReprAggr:
		return "aggr"
	case ReprWide:
		return "wide"
	}
	return fmt.Sprintf("repr(%d)", r)
}

// IsPointer reports a pointer representation.
func (r ValueRepr) IsPointer() bool { return r == ReprPtr16 || r == ReprPtr24 }

// ReprOf is the register representation of a value of type ty on the
// target. A nil target is the Z80.
func (t *Target) ReprOf(ty Ty) ValueRepr {
	if ty == nil {
		return ReprNone
	}
	if IsPointer(ty) {
		if t != nil && t.PairBits > 16 {
			return ReprPtr24
		}
		return ReprPtr16
	}
	if isAddressAggregate(ty) {
		return ReprAggr
	}
	switch w := ty.Width(); {
	case w == 0:
		return ReprNone
	case w <= 8:
		return ReprByte
	case w <= 16:
		return ReprWord
	}
	return ReprWide
}

// AssignValueReprs records the register representation of every value of
// every function (Func.Reprs) from the current types. It is the eZ80 target
// lowering step of ADR 0056 Stage C: run on the 24-bit types before
// emission, the representation survives NarrowADLPointerTypes' relabelling,
// and the emitter reads value widths from it. Values without a type get no
// entry.
func AssignValueReprs(m *Module, t *Target) {
	for _, f := range m.Funcs {
		reprs := map[Reg]ValueRepr{}
		for r, info := range collectRegInfo(f) {
			if rep := t.ReprOf(info.Ty); rep != ReprNone {
				reprs[r] = rep
			}
		}
		f.Reprs = reprs
	}
}

// LowerADLConversions turns the conversions that do not change a value's
// bits on a 24-bit-pair target into moves (ADR 0056 Stage C, replacing the
// op rewrites NarrowADLPointerTypes made): a conversion between two pointer
// types (16- and 24-bit pointer types are both ReprPtr24: every pointer
// value holds 24 bits in ADL), and a pointer converted to a 16-bit integer
// (a word's bits 16-23 are unspecified, so the pointer's pair is the word).
// An integer converted to a pointer stays an ext: the emitter widens it.
// It decides on the stated types, which VerifyValueReprs checks against
// the source registers. Run before emission on the 24-bit types.
func LowerADLConversions(m *Module, t *Target) {
	if t == nil || t.PairBits <= 16 || m.PointerBits != 24 {
		return
	}
	for _, f := range m.Funcs {
		for _, b := range f.Blocks {
			for _, inst := range b.Insts {
				if inst.Op != OpExt && inst.Op != OpSext && inst.Op != OpTrunc || inst.SrcTy == nil || t.ReprOf(inst.SrcTy) != ReprPtr24 {
					continue
				}
				switch dst := t.ReprOf(inst.Ty); {
				case dst == ReprPtr24, dst == ReprWord && inst.Ty.Width() == 16:
					inst.Op, inst.SrcTy = OpMove, nil
				}
			}
		}
	}
}

// VerifyValueReprs checks, on a target with 24-bit pairs, that the recorded
// representations are consistent with the types and that every change of
// representation that needs code is an explicit instruction. It runs after
// AssignValueReprs and before NarrowADLPointerTypes; on other targets it
// checks nothing.
//
// The rule follows from what each representation leaves unspecified. A
// ReprWord's bits 16-23 are unspecified, so any ReprPtr24 bit pattern is a
// valid ReprWord of the pointer's low 16 bits: reading a pointer as a 16-bit
// integer needs no code. The reverse does: a ReprWord or ReprByte value in a
// ReprPtr24 slot (a move, a block or call argument, a return value, a
// pointer store, a pointer compare) would take the unspecified upper byte as
// the bank, and a pointer in a ReprWide slot would leave its alternate pair
// unspecified. Those flows must go through an ext (widened by the emitter,
// ADR 0054 §2). Literals are exempt: the emitter loads them with every bit
// of the slot.
func VerifyValueReprs(m *Module, t *Target) error {
	if t == nil || t.PairBits <= 16 {
		return nil
	}
	for _, f := range m.Funcs {
		if err := verifyFuncValueReprs(m, f, t); err != nil {
			return err
		}
	}
	return nil
}

func verifyFuncValueReprs(m *Module, f *Func, t *Target) error {
	info := collectRegInfo(f)
	for r, ri := range info {
		want := t.ReprOf(ri.Ty)
		if got := f.Reprs[r]; got != want {
			return fmt.Errorf("value repr: func @%s: r%d of type %v is recorded %v, its type gives %v", f.Name, r, ri.Ty, got, want)
		}
	}
	consts := map[Reg]bool{}
	for _, b := range f.Blocks {
		for _, inst := range b.Insts {
			if inst.Op == OpConst && inst.Dst != NoReg {
				consts[inst.Dst] = true
			}
		}
	}
	rep := func(r Reg) ValueRepr { return f.Reprs[r] }
	// pointerBits reports a non-pointer-typed value that is a move of a
	// pointer (through moves only): Nanz types "p + n" as u16 and HIR then
	// moves the 24-bit ptr_add result into a u16. Every pair copy moves 24
	// bits, so the value still holds the pointer; it is a pointer typed as an
	// integer, not a narrow integer (part 2 records it as ReprPtr24).
	movesOf := map[Reg]Reg{}
	for _, b := range f.Blocks {
		for _, inst := range b.Insts {
			if inst.Op == OpMove && inst.Dst != NoReg {
				movesOf[inst.Dst] = inst.Src[0]
			}
		}
	}
	pointerBits := func(r Reg) bool {
		for k := 0; k < 64; k++ {
			src, ok := movesOf[r]
			if !ok {
				return false
			}
			if rep(src) == ReprPtr24 {
				return true
			}
			r = src
		}
		return false
	}
	needsConversion := func(got, want ValueRepr) bool {
		switch {
		case got == ReprNone || want == ReprNone || got == want:
			return false
		case want == ReprPtr24:
			return got != ReprAggr
		case got == ReprPtr24:
			return want == ReprWide
		}
		return false
	}
	flow := func(what string, r Reg, want ValueRepr) error {
		if r == NoReg || consts[r] || !needsConversion(rep(r), want) || want == ReprPtr24 && pointerBits(r) {
			return nil
		}
		return fmt.Errorf("value repr: func @%s: %s: r%d (%v) flows into a %v slot without a conversion", f.Name, what, r, rep(r), want)
	}
	blockParams := map[string][]BlockParam{}
	for _, b := range f.Blocks {
		blockParams[b.Label] = b.Params
	}
	for _, b := range f.Blocks {
		for _, inst := range b.Insts {
			switch inst.Op {
			case OpMove:
				if err := flow(fmt.Sprintf("r%d = move", inst.Dst), inst.Src[0], rep(inst.Dst)); err != nil {
					return err
				}
			case OpExt, OpSext, OpTrunc:
				// The conversion's stated source type must be what its
				// source register holds: a narrow integer read as a pointer
				// source would take the unspecified upper byte as the bank.
				if src := inst.Src[0]; src != NoReg && inst.SrcTy != nil && !consts[src] {
					if stated := t.ReprOf(inst.SrcTy); (stated == ReprPtr24) != (rep(src) == ReprPtr24) && rep(src) != ReprAggr && rep(src) != ReprNone {
						return fmt.Errorf("value repr: func @%s: r%d = %s from %v, but r%d is %v", f.Name, inst.Dst, inst.Op, inst.SrcTy, src, rep(src))
					}
				}
			case OpStore:
				if IsPointer(inst.Ty) {
					if err := flow("pointer store", inst.Src[1], ReprPtr24); err != nil {
						return err
					}
				}
			case OpCmp:
				for k := 0; k < 2; k++ {
					if rep(inst.Src[k]) == ReprPtr24 {
						if err := flow(fmt.Sprintf("r%d = compare with a pointer", inst.Dst), inst.Src[1-k], ReprPtr24); err != nil {
							return err
						}
					}
				}
			case OpAdd, OpSub, OpAnd, OpOr, OpXor, OpMul, OpShl, OpShr, OpSar:
				if rep(inst.Dst) == ReprWide {
					for k, r := range inst.Src {
						if r != NoReg && rep(r) == ReprPtr24 {
							return fmt.Errorf("value repr: func @%s: r%d = %s reads pointer r%d (operand %d) as a wide integer", f.Name, inst.Dst, inst.Op, r, k)
						}
					}
				}
			case OpCall:
				if callee := m.FuncByName(inst.Sym); callee != nil {
					for k, r := range inst.Args {
						if k < len(callee.Contract.Params) {
							if err := flow(fmt.Sprintf("argument %d of call %s", k, inst.Sym), r, t.ReprOf(callee.Contract.Params[k].Ty)); err != nil {
								return err
							}
						}
					}
				}
			}
		}
		if b.Term == nil {
			continue
		}
		var err error
		b.Term.ForEachEdge(func(target string, args []Reg, off int) {
			ps := blockParams[target]
			for k, r := range args {
				if err == nil && off+k < len(ps) {
					err = flow(fmt.Sprintf("edge %s -> %s argument %d", b.Label, target, k), r, t.ReprOf(ps[off+k].Ty))
				}
			}
		})
		if err != nil {
			return err
		}
		var vals []Reg
		switch tm := b.Term.(type) {
		case *TermRet:
			vals = tm.Vals
		case *TermCondRet:
			vals = tm.Vals
		}
		for k, r := range vals {
			if k < len(f.Contract.Returns) {
				if err := flow(fmt.Sprintf("return value %d", k), r, t.ReprOf(f.Contract.Returns[k].Ty)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
