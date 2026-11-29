package mir2

import (
	"fmt"
	"slices"
)

// Absolute compiler spill homes are shared by recursive activations. Protect
// the caller's live homes before argument copies can overwrite callee slots.
// These snapshots supplement register saves; they do not authorize new native
// memory-host frame accesses.
//
// Homes are named per function (_spill_<func>_rN), so only an activation of
// the caller itself can write them: a call needs the snapshot exactly when the
// callee may re-enter the caller (see calleeMayReenter).
type callSpillHome struct {
	symbol string
	width  int
	call   *Inst
}

func (g *z80cg) callerSaveSpillHomes(inst *Inst, callee *Func, indirect bool) []callSpillHome {
	if !g.calleeMayReenter(callee, indirect) {
		return nil
	}
	excluded := map[Reg]bool{inst.Dst: true}
	for _, r := range inst.ExtraRets {
		excluded[r] = true
	}
	var regs []Reg
	for r := range g.regsLiveAfterInst(inst) {
		if !excluded[r] && g.loc(r) == g.spillLabel(r) {
			regs = append(regs, r)
		}
	}
	slices.Sort(regs)
	var homes []callSpillHome
	for _, r := range regs {
		info, ok := g.regInfo[r]
		// Respect dynamic relocation: a spill home containing an obsolete value
		// need not be restored over a newer call result.
		if !ok || g.loc(r) != g.spillLabel(r) || g.isTSMCSpill(r) {
			continue
		}
		width := g.spillBytes(info.Ty)
		if width != 1 && width != 2 && width != 3 && width != 4 {
			g.err = fmt.Errorf("caller spill save: unsupported width %d for r%d", width, r)
			continue
		}
		homes = append(homes, callSpillHome{symbol: g.spillLabel(r), width: width, call: inst})
	}
	return homes
}

func (g *z80cg) pushCallSpillHomes(homes []callSpillHome) {
	for _, h := range homes {
		g.beginNativeCallSpill(h, "save")
		// Snapshot each word independently without changing HL or either shadow bank.
		// A word is one stack slot: 2 bytes, 3 in ADL (LD HL,(nn) reads 3).
		chunk := g.stackSlot()
		for offset := 0; offset < h.width; offset += chunk {
			g.emit("    PUSH HL")
			width := min(chunk, h.width-offset)
			symbol := h.symbol
			if offset != 0 {
				symbol += fmt.Sprintf("+%d", offset)
			}
			if width == chunk {
				g.emitNativeSpill(h.symbol, offset, width, false, fmt.Sprintf("    LD HL, (%s)", symbol))
			} else if width == 2 {
				// ADL: a 3-byte load; bits 16-23 are not restored below.
				g.emitNativeSpill(h.symbol, offset, 2, false, fmt.Sprintf("    LD HL, (%s)", symbol))
			} else {
				g.emit("    PUSH AF")
				g.emitNativeSpill(h.symbol, offset, 1, false, fmt.Sprintf("    LD A, (%s)", symbol))
				g.emit("    LD L, A")
				g.emit("    POP AF")
			}
			g.emit("    EX (SP), HL")
		}
		g.endNativeCallSpill()
	}
}

func (g *z80cg) popCallSpillHomes(homes []callSpillHome) {
	for i := len(homes) - 1; i >= 0; i-- {
		h := homes[i]
		g.beginNativeCallSpill(h, "restore")
		chunk := g.stackSlot()
		for offset := ((h.width - 1) / chunk) * chunk; offset >= 0; offset -= chunk {
			g.emit("    EX (SP), HL")
			width := min(chunk, h.width-offset)
			symbol := h.symbol
			if offset != 0 {
				symbol += fmt.Sprintf("+%d", offset)
			}
			if width == chunk {
				g.emitNativeSpill(h.symbol, offset, width, true, fmt.Sprintf("    LD (%s), HL", symbol))
			} else if width == 2 {
				// ADL: exactly two bytes (LD (nn),HL would write three).
				g.emitNativeSpill(h.symbol, offset, 2, true, g.wordStore(symbol, "HL"))
			} else {
				g.emit("    PUSH AF")
				g.emit("    LD A, L")
				g.emitNativeSpill(h.symbol, offset, 1, true, fmt.Sprintf("    LD (%s), A", symbol))
				g.emit("    POP AF")
			}
			g.emit("    POP HL")
		}
		g.endNativeCallSpill()
	}
}

// calleeMayReenter reports whether a call to callee can run another activation
// of the function being emitted before it returns. Anything that cannot be
// followed statically may reach anything: indirect calls, calls to symbols
// outside the module, externs (ROM or FFI code may take callbacks), and inline
// asm (it may CALL any label).
func (g *z80cg) calleeMayReenter(callee *Func, indirect bool) bool {
	if indirect || callee == nil || g.mod == nil || g.fn == nil {
		return true
	}
	if g.reentry == nil {
		g.reentry = moduleReentry(g.mod)
	}
	r, ok := g.reentry[callee]
	if !ok || r.unknown {
		return true
	}
	return r.reach[g.fn]
}

type reentryInfo struct {
	reach   map[*Func]bool // functions callee transitively calls, callee included
	unknown bool           // callee may transitively reach code not followed here
}

// moduleReentry computes, for every function of m, the set of module
// functions it may transitively call (including itself) and whether it may
// reach code that the direct call graph does not describe.
func moduleReentry(m *Module) map[*Func]*reentryInfo {
	bySym := map[string][]*Func{}
	for _, f := range m.Funcs {
		bySym[sanitizeIdent(f.Name)] = append(bySym[sanitizeIdent(f.Name)], f)
	}
	direct := map[*Func][]*Func{}
	opaque := map[*Func]bool{}
	for _, f := range m.Funcs {
		if f.Attrs.IsExtern || len(f.Blocks) == 0 || f.Attrs.ExternAddr != 0 {
			opaque[f] = true
			continue
		}
		for _, b := range f.Blocks {
			for _, x := range b.Insts {
				switch x.Op {
				case OpCallIndirect:
					opaque[f] = true
				case OpAsm:
					// The template's own calls are edges; RST and numeric
					// addresses are code outside the module (ROM/MOS, which
					// takes no callbacks into it); anything indirect, data or
					// unknown may reach any label.
					if x.Asm == nil {
						opaque[f] = true
						continue
					}
					facts := AnalyzeAsm(x.Asm.Template)
					if facts.Opaque || !facts.Known {
						opaque[f] = true
						continue
					}
					for _, target := range facts.Calls {
						fs := bySym[target]
						if len(fs) != 1 {
							opaque[f] = true // an unknown label: maybe module code
							break
						}
						direct[f] = append(direct[f], fs[0])
					}
				case OpCall, OpCallCond:
					if x.Sym == "" {
						opaque[f] = true
						continue
					}
					if x.Sym[0] == '@' {
						continue // compiler intrinsics emit no call into module code
					}
					fs := bySym[sanitizeIdent(x.Sym)]
					if len(fs) != 1 {
						opaque[f] = true
						continue
					}
					direct[f] = append(direct[f], fs[0])
				}
			}
		}
	}
	out := make(map[*Func]*reentryInfo, len(m.Funcs))
	for _, f := range m.Funcs {
		info := &reentryInfo{reach: map[*Func]bool{f: true}}
		work := []*Func{f}
		for len(work) > 0 {
			h := work[len(work)-1]
			work = work[:len(work)-1]
			if opaque[h] {
				info.unknown = true
				break
			}
			for _, c := range direct[h] {
				if !info.reach[c] {
					info.reach[c] = true
					work = append(work, c)
				}
			}
		}
		out[f] = info
	}
	return out
}
