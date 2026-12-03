package mir2

import "strings"

// FoldConstGlobals turns reads of read-only scalar globals into constants.
//
// A Nanz `const N: u16 = 159` is a global with IsConst set. Its reads lowered
// to addr_of + load, so `while i < N` compared against LD HL,(N) on every
// pass instead of an immediate. A global qualifies when
//
//   - it is IsConst, not volatile, not placed with At, normal storage, an
//     integer or bool of at most 4 bytes, with an initializer and no
//     relocations (its value is a number known now);
//   - every addr_of of it in every function feeds only plain loads of its
//     own width (no store, no pointer arithmetic, no call argument, no copy,
//     no block argument): its address is never taken as a value, so nothing
//     can write it or read it another way;
//   - no inline assembly template and no other global's initializer
//     (relocation, vtable) names it.
//
// Each such load becomes a const; the addr_of instructions go. The global's
// storage is then unreferenced and is removed. A const whose address is taken
// keeps both its storage and its loads. Returns the number of loads folded.
func FoldConstGlobals(m *Module) int {
	cands := map[string]int64{}
	for i := range m.Globals {
		g := &m.Globals[i]
		if !g.IsConst || g.Volatile || g.At != nil || g.Storage != StorageNormal || len(g.Relocs) > 0 || len(g.VtableSyms) > 0 {
			continue
		}
		w := ByteWidth(g.Ty)
		if !IsInt(g.Ty) || w < 1 || w > 4 || len(g.Init) > w {
			continue
		}
		var v int64
		for k := 0; k < len(g.Init); k++ {
			v |= int64(g.Init[k]) << (8 * k)
		}
		cands[g.Name] = v
	}
	if len(cands) == 0 {
		return 0
	}
	for _, g := range m.Globals {
		for _, r := range g.Relocs {
			delete(cands, r.Symbol)
		}
		for _, s := range g.VtableSyms {
			delete(cands, s)
		}
	}
	global := map[string]*Global{}
	for i := range m.Globals {
		if _, ok := cands[m.Globals[i].Name]; ok {
			global[m.Globals[i].Name] = &m.Globals[i]
		}
	}

	// addr maps, per function, an addr_of result to the candidate it names.
	type fnAddrs map[Reg]string
	addrs := make([]fnAddrs, len(m.Funcs))
	for fi, f := range m.Funcs {
		addrs[fi] = fnAddrs{}
		for _, b := range f.Blocks {
			for _, inst := range b.Insts {
				if inst.Op == OpAsm && inst.Asm != nil {
					for name := range cands {
						if asmNamesSymbol(inst.Asm.Template, name) {
							delete(cands, name)
						}
					}
				}
				if _, ok := cands[inst.Sym]; !ok || inst.Sym == "" {
					continue
				}
				if inst.Op != OpAddrOf || inst.Dst == NoReg {
					delete(cands, inst.Sym)
					continue
				}
				addrs[fi][inst.Dst] = inst.Sym
			}
		}
	}
	// Every use of such an address must be a plain load of the global's type.
	for fi, f := range m.Funcs {
		a := addrs[fi]
		if len(a) == 0 {
			continue
		}
		for _, b := range f.Blocks {
			for _, p := range b.Params {
				if name, ok := a[p.Dst]; ok {
					delete(cands, name) // redefined by a block parameter: not SSA here
				}
			}
			for _, inst := range b.Insts {
				for _, r := range inst.Uses() {
					name, ok := a[r]
					if !ok {
						continue
					}
					g := global[name]
					if inst.Op != OpLoad || inst.Src[0] != r || inst.Src[1] == r || inst.Volatile || inst.SequentialBytes || g == nil || !IsInt(inst.Ty) || ByteWidth(inst.Ty) != ByteWidth(g.Ty) {
						delete(cands, name)
					}
				}
			}
			if b.Term != nil {
				for _, r := range termRegUses(b.Term) {
					if name, ok := a[r]; ok {
						delete(cands, name)
					}
				}
			}
		}
	}
	if len(cands) == 0 {
		return 0
	}

	folded := 0
	for fi, f := range m.Funcs {
		a := addrs[fi]
		if len(a) == 0 {
			continue
		}
		for _, b := range f.Blocks {
			out := b.Insts[:0]
			for _, inst := range b.Insts {
				if inst.Op == OpAddrOf {
					if _, ok := cands[inst.Sym]; ok {
						continue // its only uses become constants below
					}
				}
				if inst.Op == OpLoad {
					if name, ok := a[inst.Src[0]]; ok {
						if v, ok := cands[name]; ok {
							inst.Op = OpConst
							inst.Imm = maskToWidth(v, inst.Ty)
							inst.Src = [2]Reg{NoReg, NoReg}
							folded++
						}
					}
				}
				out = append(out, inst)
			}
			b.Insts = out
		}
	}
	kept := m.Globals[:0]
	for _, g := range m.Globals {
		if _, ok := cands[g.Name]; ok {
			continue
		}
		kept = append(kept, g)
	}
	m.Globals = kept
	return folded
}

// asmNamesSymbol reports whether an inline assembly template mentions name
// as a whole identifier.
func asmNamesSymbol(text, name string) bool {
	for i := 0; ; {
		k := strings.Index(text[i:], name)
		if k < 0 {
			return false
		}
		k += i
		before := k == 0 || !asmIdentByte(text[k-1])
		end := k + len(name)
		after := end == len(text) || !asmIdentByte(text[end])
		if before && after {
			return true
		}
		i = k + 1
	}
}

func asmIdentByte(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '$'
}
