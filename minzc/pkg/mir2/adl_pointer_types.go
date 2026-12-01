package mir2

import "fmt"

// eZ80 ADL pointer invariant (ADR 0054 §2):
//
//  1. Every value used as an address (the address of a load or store, the
//     base of a field or pointer add) has a pointer type. A pointer value
//     lives in one 24-bit pair (or a 3-byte spill home), never in the
//     main+alternate two-pair home of a 24/32-bit integer.
//  2. Pointer arithmetic is a ptr_add whose Src[0] is pointer-typed and
//     whose Src[1] is a non-pointer integer offset; which operand is which
//     follows from the MIR operand types, never from registers or patterns.
//
// RepairADLPointerTypes establishes both from what frontends and MIR
// passes produce (constant addresses typed u24, integer adds of a pointer
// and an offset, offsets typed as pointers); VerifyADLPointers checks them
// after allocation and fails the compile when they do not hold.

// RepairADLPointerTypes runs before contracts and allocation for -b ez80
// on a module with the 24-bit pointer ABI.
func RepairADLPointerTypes(m *Module) error {
	if m.PointerBits != 24 {
		return nil
	}
	ptrTy := m.PointerType()
	for _, f := range m.Funcs {
		defs := map[Reg]*Inst{}
		for _, b := range f.Blocks {
			for _, inst := range b.Insts {
				if inst.Dst != NoReg {
					defs[inst.Dst] = inst
				}
			}
		}
		info := collectRegInfo(f)
		isPtr := func(r Reg) bool { i, ok := info[r]; return ok && IsPointer(i.Ty) }
		width := func(r Reg) int {
			if i, ok := info[r]; ok && i.Ty != nil {
				return i.Ty.Width()
			}
			return 0
		}
		// asPointer gives an address-valued integer constant the pointer type.
		asPointer := func(r Reg) bool {
			d := defs[r]
			if d == nil || d.Op != OpConst || IsPointer(d.Ty) {
				return isPtr(r)
			}
			d.Ty, d.Cls = ptrTy, ClassPointer
			info[r] = RegInfo{Ty: ptrTy, Cls: ClassPointer}
			return true
		}
		// addressOperand makes the address operand *slot of inst a pointer:
		// an integer constant is retyped; a narrow integer value (a 16-bit
		// address the source assigned to a pointer without a conversion) is
		// zero-extended by an explicit ext inserted before inst, so its
		// bits 16-23 are defined (bank 0, as a C cast of an unsigned short
		// to a pointer). Aggregate-typed values are already addresses.
		var inserts map[*Inst][]*Inst
		addressOperand := func(inst *Inst, slot *Reg) error {
			r := *slot
			if r == NoReg || asPointer(r) || isAddressAggregate(info[r].Ty) {
				return nil
			}
			ty := info[r].Ty
			if ty == nil || !IsInt(BaseOf(ty)) || ty.Width() > 16 {
				return fmt.Errorf("ADL: func @%s: r%d of type %v is used as an address (24/32-bit integers cannot be addresses; use a pointer type)", f.Name, r, ty)
			}
			nr := f.AllocReg()
			conv := &Inst{Op: OpExt, Dst: nr, Src: [2]Reg{r}, SrcTy: ty, Ty: ptrTy, Cls: ClassPointer}
			if inserts == nil {
				inserts = map[*Inst][]*Inst{}
			}
			inserts[inst] = append(inserts[inst], conv)
			info[nr] = RegInfo{Ty: ptrTy, Cls: ClassPointer}
			*slot = nr
			return nil
		}
		// Constants that are also used as addresses stay pointers even
		// where they appear as the right operand of a subtraction (a
		// pointer difference).
		usedAsAddress := map[Reg]bool{}
		for _, b := range f.Blocks {
			for _, inst := range b.Insts {
				switch inst.Op {
				case OpLoad, OpStore, OpField, OpPtrAdd:
					usedAsAddress[inst.Src[0]] = true
				}
			}
		}
		// asOffset gives a pointer-typed constant used as an offset an
		// integer type (signed when its value is negative).
		asOffset := func(r Reg) {
			d := defs[r]
			if d == nil || d.Op != OpConst || !IsPointer(d.Ty) || usedAsAddress[r] {
				return
			}
			d.Ty, d.Cls = TyU16, ClassIndex
			if d.Imm < 0 {
				d.Ty = TyI16
			}
			info[r] = RegInfo{Ty: d.Ty, Cls: d.Cls}
		}
		addInsert := func(inst, c *Inst) {
			if inserts == nil {
				inserts = map[*Inst][]*Inst{}
			}
			inserts[inst] = append(inserts[inst], c)
		}
		// pointerBits reports a value that is a move (through moves) of a
		// pointer: Nanz types "p + n" as u16 and HIR moves the 24-bit
		// ptr_add result into a u16; the pair still holds the pointer.
		pointerBits := func(r Reg) bool {
			for k := 0; k < 64; k++ {
				d := defs[r]
				if d == nil || d.Op != OpMove {
					return false
				}
				if isPtr(d.Src[0]) {
					return true
				}
				r = d.Src[0]
			}
			return false
		}
		// widen makes the value in *slot, flowing into a pointer slot (a
		// call argument, a block argument, a return value), a pointer: an
		// integer constant is retyped; a narrow integer that is not a moved
		// pointer is zero-extended by a returned ext the caller places
		// before the use (bank 0, as addressOperand does).
		widen := func(slot *Reg, retypeConst bool) *Inst {
			r := *slot
			if r == NoReg || isAddressAggregate(info[r].Ty) || pointerBits(r) {
				return nil
			}
			if d := defs[r]; !retypeConst && d != nil && d.Op == OpConst {
				return nil // loaded with every bit of the pair
			}
			if asPointer(r) {
				return nil
			}
			ty := info[r].Ty
			if ty == nil || !IsInt(BaseOf(ty)) || ty.Width() > 16 {
				return nil
			}
			nr := f.AllocReg()
			info[nr] = RegInfo{Ty: ptrTy, Cls: ClassPointer}
			*slot = nr
			return &Inst{Op: OpExt, Dst: nr, Src: [2]Reg{r}, SrcTy: ty, Ty: ptrTy, Cls: ClassPointer}
		}
		for _, b := range f.Blocks {
			for _, inst := range b.Insts {
				switch inst.Op {
				case OpMove:
					// A narrow integer moved into a pointer (Nanz "ptr: u16"
					// used as an address) is a conversion: its bits 16-23
					// are unspecified and must be zero-extended like the
					// explicit ext addressOperand inserts.
					src := inst.Src[0]
					if src != NoReg && IsPointer(inst.Ty) && !isPtr(src) && !isAddressAggregate(info[src].Ty) && !pointerBits(src) {
						if d := defs[src]; d == nil || d.Op != OpConst {
							ty := info[src].Ty
							if ty != nil && IsInt(BaseOf(ty)) && ty.Width() <= 16 {
								inst.Op, inst.SrcTy = OpExt, ty
							}
						}
					}
				case OpExt, OpSext, OpTrunc:
					// A conversion that names a pointer source type while its
					// source register is a narrow integer (the frontend folded
					// "let p: ^u8 = a" into the use of a) converts from the
					// integer: reading it as a pointer would take the
					// unspecified bits 16-23 of the pair as the bank.
					src := inst.Src[0]
					if src != NoReg && inst.SrcTy != nil && IsPointer(inst.SrcTy) && !isPtr(src) && !isAddressAggregate(info[src].Ty) && !pointerBits(src) {
						ty := info[src].Ty
						if ty != nil && IsInt(BaseOf(ty)) && ty.Width() <= 16 {
							inst.SrcTy = ty
						}
					}
				case OpLoad, OpStore, OpField:
					if err := addressOperand(inst, &inst.Src[0]); err != nil {
						return err
					}
				case OpPtrAdd:
					if err := addressOperand(inst, &inst.Src[0]); err != nil {
						return err
					}
					asOffset(inst.Src[1])
				case OpAdd:
					a, c := inst.Src[0], inst.Src[1]
					pa, pc := isPtr(a), isPtr(c)
					if !pa && !pc && !IsPointer(inst.Ty) {
						continue
					}
					// The base is decided from operand types: a pointer value
					// that is not a literal, else a 24-bit operand (an address
					// constant), else a pointer-typed literal. The other
					// operand is the offset (a literal typed as a pointer by
					// the frontend becomes an integer).
					rank := func(r Reg) int {
						d := defs[r]
						lit := d != nil && d.Op == OpConst
						switch {
						case isPtr(r) && !lit:
							return 3
						case !isPtr(r) && width(r) >= 24 || lit && IsPointer(d.Ty) && (d.Imm > 0xFFFF || d.Imm < 0):
							return 2
						case isPtr(r):
							return 1
						}
						return 0
					}
					ra, rc := rank(a), rank(c)
					if rc > ra {
						a, c, ra, rc = c, a, rc, ra
					}
					if ra == 3 && rc == 3 {
						return fmt.Errorf("ADL: func @%s: r%d = add of two pointers r%d, r%d", f.Name, inst.Dst, a, c)
					}
					if ra == 0 {
						return fmt.Errorf("ADL: func @%s: r%d = add has a pointer type but no pointer operand", f.Name, inst.Dst)
					}
					asPointer(a)
					asOffset(c)
					inst.Op, inst.Src[0], inst.Src[1] = OpPtrAdd, a, c
					inst.Ty, inst.Cls = ptrTy, ClassPointer
					info[inst.Dst] = RegInfo{Ty: ptrTy, Cls: ClassPointer}
					if err := addressOperand(inst, &inst.Src[0]); err != nil {
						return err
					}
				case OpSub:
					if isPtr(inst.Src[0]) {
						if d := defs[inst.Src[1]]; d != nil && d.Op == OpConst && !IsPointer(d.Ty) && usedAsAddress[inst.Src[1]] {
							asPointer(inst.Src[1]) // pointer difference with an address constant
						} else {
							asOffset(inst.Src[1])
						}
					}
				case OpCmp:
					if isPtr(inst.Src[0]) || isPtr(inst.Src[1]) {
						asPointer(inst.Src[0])
						asPointer(inst.Src[1])
					}
				case OpCall:
					if callee := m.FuncByName(inst.Sym); callee != nil {
						for k := range inst.Args {
							if k < len(callee.Contract.Params) && IsPointer(callee.Contract.Params[k].Ty) {
								if c := widen(&inst.Args[k], true); c != nil {
									addInsert(inst, c)
								}
							}
						}
					}
				}
			}
			// A narrow integer passed to a pointer block parameter or
			// returned as a pointer is widened at the end of its block.
			if b.Term != nil {
				params := map[string][]BlockParam{}
				for _, x := range f.Blocks {
					params[x.Label] = x.Params
				}
				var tail []*Inst
				b.Term.ForEachEdge(func(target string, args []Reg, off int) {
					ps := params[target]
					for k := range args {
						if off+k < len(ps) && IsPointer(ps[off+k].Ty) {
							if c := widen(&args[k], false); c != nil {
								tail = append(tail, c)
							}
						}
					}
				})
				var vals []Reg
				switch t := b.Term.(type) {
				case *TermRet:
					vals = t.Vals
				case *TermCondRet:
					vals = t.Vals
				}
				for k := range vals {
					if k < len(f.Contract.Returns) && IsPointer(f.Contract.Returns[k].Ty) {
						if c := widen(&vals[k], false); c != nil {
							tail = append(tail, c)
						}
					}
				}
				b.Insts = append(b.Insts, tail...)
			}
		}
		if len(inserts) > 0 {
			for _, b := range f.Blocks {
				var out []*Inst
				for _, inst := range b.Insts {
					out = append(out, inserts[inst]...)
					out = append(out, inst)
				}
				b.Insts = out
			}
		}
	}
	return nil
}

// isAddressAggregate reports a struct or array value: HIR lowers aggregate
// values to their addresses.
func isAddressAggregate(ty Ty) bool {
	switch BaseOf(ty).(type) {
	case *StructTy, *ArrayTy:
		return true
	}
	return false
}

// VerifyADLPointers checks the invariant after allocation (ADL only).
func VerifyADLPointers(m *Module, ar *AllocResult) error {
	if m.PointerBits != 24 {
		return nil
	}
	for _, f := range m.Funcs {
		info := collectRegInfo(f)
		for r, ri := range info {
			if IsPointer(ri.Ty) && ar.Loc(r).Kind == LocDWord {
				return fmt.Errorf("ADL: func @%s: pointer r%d has a two-pair home %s", f.Name, r, ar.Loc(r).Name)
			}
		}
		isPtr := func(r Reg) bool { i, ok := info[r]; return ok && IsPointer(i.Ty) }
		for _, b := range f.Blocks {
			for _, inst := range b.Insts {
				switch inst.Op {
				case OpLoad, OpStore, OpField, OpPtrAdd, OpPtrBump:
					if !isPtr(inst.Src[0]) && !isAddressAggregate(info[inst.Src[0]].Ty) {
						return fmt.Errorf("ADL: func @%s: %s address r%d is not pointer-typed", f.Name, inst.Op, inst.Src[0])
					}
				}
				if inst.Op == OpPtrAdd && isPtr(inst.Src[1]) {
					return fmt.Errorf("ADL: func @%s: ptr_add offset r%d is pointer-typed", f.Name, inst.Src[1])
				}
				if inst.Op == OpAdd && (isPtr(inst.Src[0]) || isPtr(inst.Src[1]) || IsPointer(inst.Ty)) {
					return fmt.Errorf("ADL: func @%s: r%d = add with a pointer operand reached emission", f.Name, inst.Dst)
				}
				// Same-width moves between a pointer and a two-pair integer
				// would read or write one pair of a two-pair home.
				if inst.Op == OpMove && inst.Src[0] != NoReg && IsPointer(inst.Ty) != isPtr(inst.Src[0]) {
					if ar.Loc(inst.Src[0]).Kind == LocDWord || ar.Loc(inst.Dst).Kind == LocDWord {
						return fmt.Errorf("ADL: func @%s: r%d = move between a pointer and a 24/32-bit integer (unsupported conversion)", f.Name, inst.Dst)
					}
				}
			}
		}
	}
	return nil
}
