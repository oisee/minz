package mir2

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// InlineSmall inlines calls to small acyclic leaf functions: up to maxBlocks
// blocks and maxInsts instructions in all, terminators that only branch
// forward or return, and no calls, asm, SMC, stack or port operations. It
// generalises InlineTrivial (one block) and InlineCompareSelect (one compare)
// to the small diamonds of real programs — min/max/clamp/abs, table lookups
// with a bound check — whose call costs more than their body on the eZ80.
//
// A call site
//
//	b:  head… ; %d = call @f(%a…) ; tail… ; term
//
// becomes
//
//	b:        head… ; jmp @inlN_<entry>()
//	inlN_*:   the callee's blocks, parameters replaced by %a…, every other
//	          register fresh; `ret %v` → `jmp @inlN_c(%v)` and
//	          `cond_ret %c, [%v], @t()` → `br_if %c, @inlN_t(), @inlN_c(%v)`
//	inlN_c(%d'): tail… (%d → %d') ; term
//
// Pointer operations are allowed when the caller says so (allowPointers): the
// restriction in isTrivialFunc answers a Z80 allocator failure of March 2026
// (inlined address arithmetic in a register-starved caller put pointers into
// byte registers, 47f277c75). Multiplies, divisions and wider-than-16-bit
// arithmetic are never inlined: they need most of the registers, and the
// call boundary is where the caller's values were saved anyway.
//
// growth bounds the instructions one caller may gain in all; keepCallers and
// inlinedCallers follow InlineTrivial.
func InlineSmall(m *Module, maxBlocks, maxInsts, growth int, allowPointers bool, keepCallers, inlinedCallers map[string]bool) bool {
	if m == nil {
		return false
	}
	symbolic := cmpSelectSymbolicRefs(m)
	small := map[string]*Func{}
	for _, f := range m.Funcs {
		if f != nil && !symbolic[f.Name] && smallInlinable(f, maxBlocks, maxInsts, allowPointers) {
			small[f.Name] = f
		}
	}
	if len(small) == 0 {
		return false
	}
	callerLimit := inlineSmallCallerLimit
	if v, err := strconv.Atoi(os.Getenv("MZ_W39_INLCAP")); err == nil {
		callerLimit = v // measurement override (W39 stage 4); 0 = no limit
	}
	changed := false
	for _, caller := range m.Funcs {
		if caller == nil || keepCallers[caller.Name] || small[caller.Name] != nil {
			continue
		}
		if callerLimit > 0 && smallInsts(caller) > callerLimit {
			continue
		}
		budget := growth
		work := append([]*Block(nil), caller.Blocks...)
		for len(work) > 0 {
			b := work[0]
			work = work[1:]
			for i, x := range b.Insts {
				f := small[x.Sym]
				if x.Op != OpCall || f == nil || f == caller || !smallCallSite(x, f) {
					continue
				}
				n := smallInsts(f)
				if n > budget {
					continue
				}
				budget -= n
				cont := inlineSmallSite(caller, b, i, f)
				changed = true
				if inlinedCallers != nil {
					inlinedCallers[caller.Name] = true
				}
				work = append(work, cont) // the tail may hold more calls
				break
			}
		}
	}
	return changed
}

func smallInsts(f *Func) int {
	n := 0
	for _, b := range f.Blocks {
		n += len(b.Insts)
	}
	return n
}

func smallInlinable(f *Func, maxBlocks, maxInsts int, allowPointers bool) bool {
	a := f.Attrs
	if a.IsExtern || a.IsRecursive || a.FallibleCY || a.IsComptime || a.HasAsm || a.ReferencedByName || a.FixedIndirectABI || a.ExternAddr != 0 {
		return false
	}
	if len(f.Blocks) == 0 || len(f.Blocks) > maxBlocks || smallInsts(f) > maxInsts || len(f.Contract.Returns) > 1 || len(f.Contract.StructReturnBuffers) != 0 {
		return false
	}
	if len(f.Entry().Params) != 0 {
		return false
	}
	for _, p := range f.Contract.Params {
		if p.ClassHard || p.Class == ClassFlag {
			return false
		}
	}
	if len(f.Contract.Returns) == 1 && f.Contract.Returns[0].Class == ClassFlag {
		return false
	}
	// Forward branches only: blocks reached in an order where every edge
	// goes to a later block (the builder's layout for structured code).
	index := map[string]int{}
	for i, b := range f.Blocks {
		index[b.Label] = i
	}
	for i, b := range f.Blocks {
		for _, x := range b.Insts {
			if x.SequentialBytes || len(x.SequentialAddressDefs) != 0 || len(x.SequentialByteOrigins) != 0 || x.ByteLoop != nil || x.WideMul != nil || x.FallibleCY || len(x.ExtraRets) != 0 {
				return false
			}
			switch x.Op {
			case OpCall, OpCallIndirect, OpCallCond, OpPatch, OpPatchSlot, OpLoadPatched, OpAsm, OpAlloca, OpPush, OpPop, OpIn8, OpIn16, OpOut8, OpOut16:
				return false
			case OpAddrOf, OpPtrAdd:
				if !allowPointers {
					return false
				}
			case OpMul, OpDiv, OpMod, OpSDiv, OpSMod:
				// A multiply needs most of the registers; inlined into a
				// caller with live values it spills them (measured: m14 into
				// madd14 cost 139 cycles per call more than the call).
				return false
			}
			if x.Ty != nil && x.Ty.Width() > 16 && x.Ty != TyPtr && !(x.Op == OpAddrOf || x.Op == OpPtrAdd) {
				return false // wide (i32) arithmetic: two-pair values, same pressure
			}
		}
		switch t := b.Term.(type) {
		case *TermRet:
			if len(t.Vals) != len(f.Contract.Returns) {
				return false
			}
		case *TermCondRet:
			if len(t.Vals) != len(f.Contract.Returns) {
				return false
			}
		case *TermJmp, *TermBrIf:
		default:
			return false
		}
		for _, s := range b.Term.Successors() {
			if j, ok := index[s]; !ok || j <= i {
				return false
			}
		}
	}
	return true
}

func smallCallSite(x *Inst, f *Func) bool {
	return len(x.Args) == len(f.Contract.Params) && len(x.ExtraRets) == 0 && !x.FallibleCY && x.ByteLoop == nil &&
		!x.CallAttr.IsComptime && !x.CallAttr.IsHost && !x.CallAttr.IsTailCall && !x.SequentialBytes && x.StructReturnBuffers == nil
}

// inlineSmallSite rewrites the call at b.Insts[i] and returns the
// continuation block.
func inlineSmallSite(caller *Func, b *Block, i int, f *Func) *Block {
	call := b.Insts[i]
	prefix := freshInlineLabel(caller)
	regMap := map[Reg]Reg{}
	for k, p := range f.Contract.Params {
		regMap[p.Reg] = call.Args[k]
	}
	fresh := func(r Reg) {
		if r != NoReg {
			if _, ok := regMap[r]; !ok {
				regMap[r] = caller.AllocReg()
			}
		}
	}
	for _, fb := range f.Blocks {
		for _, p := range fb.Params {
			fresh(p.Dst)
		}
		for _, x := range fb.Insts {
			fresh(x.Dst)
		}
	}
	label := func(l string) string { return prefix + l }

	cont := &Block{Label: prefix[:len(prefix)-1] + "c_"} // never under prefix, which the callee labels use
	var retArgs func(vals []Reg) []Reg
	if call.Dst != NoReg && len(f.Contract.Returns) == 1 {
		r := f.Contract.Returns[0]
		cont.Params = []BlockParam{{Dst: caller.AllocReg(), Ty: call.Ty, Class: r.Class}}
		retArgs = func(vals []Reg) []Reg { return []Reg{remapReg(vals[0], regMap)} }
	} else {
		retArgs = func([]Reg) []Reg { return nil }
	}
	// The tail moves as it is (instructions keep their identity); the
	// result's uses, here or in blocks the call dominated, read the
	// continuation's parameter, which every path from the call reaches.
	cont.Insts = append([]*Inst(nil), b.Insts[i+1:]...)
	cont.Term = b.Term
	if call.Dst != NoReg {
		to := NoReg
		if len(cont.Params) == 1 {
			to = cont.Params[0].Dst
		}
		for _, cb := range caller.Blocks {
			for _, x := range cb.Insts {
				if x != call && to != NoReg {
					x.ReplaceUse(call.Dst, to)
				}
			}
			if cb.Term != nil && to != NoReg {
				rewriteTermUses(cb.Term, call.Dst, to)
			}
		}
	}

	var blocks []*Block
	for _, fb := range f.Blocks {
		nb := &Block{Label: label(fb.Label)}
		for _, p := range fb.Params {
			nb.Params = append(nb.Params, BlockParam{Dst: regMap[p.Dst], Ty: p.Ty, Class: p.Class})
		}
		for _, x := range fb.Insts {
			ni := remapInst(x, regMap)
			if call.SrcLine != 0 {
				ni.SrcLine, ni.SrcFile = call.SrcLine, call.SrcFile
			}
			nb.Insts = append(nb.Insts, ni)
		}
		switch t := fb.Term.(type) {
		case *TermRet:
			nb.Term = &TermJmp{Target: cont.Label, Args: retArgs(t.Vals)}
		case *TermCondRet:
			nb.Term = &TermBrIf{Cond: remapReg(t.Cond, regMap), Then: label(t.Then), ThenArgs: remapRegs(t.ThenArgs, regMap), Else: cont.Label, ElseArgs: retArgs(t.Vals)}
		case *TermJmp:
			nb.Term = &TermJmp{Target: label(t.Target), Args: remapRegs(t.Args, regMap)}
		case *TermBrIf:
			nb.Term = &TermBrIf{Cond: remapReg(t.Cond, regMap), Then: label(t.Then), ThenArgs: remapRegs(t.ThenArgs, regMap), Else: label(t.Else), ElseArgs: remapRegs(t.ElseArgs, regMap)}
		}
		blocks = append(blocks, nb)
	}
	// The callee's entry has no predecessors (branches only go forward), so
	// its code continues the call's block.
	b.Insts = append(b.Insts[:i:i], blocks[0].Insts...)
	b.Term = blocks[0].Term
	caller.Blocks = append(caller.Blocks, blocks[1:]...)
	caller.Blocks = append(caller.Blocks, cont)
	return cont
}

func freshInlineLabel(f *Func) string {
	for n := len(f.Blocks); ; n++ {
		prefix := fmt.Sprintf("inl%d_", n)
		taken := false
		for _, b := range f.Blocks {
			if strings.HasPrefix(b.Label, prefix) || strings.HasPrefix(b.Label, prefix[:len(prefix)-1]+"c_") {
				taken = true
				break
			}
		}
		if !taken {
			return prefix
		}
	}
}

// inlineSmallCallerLimit: callers with more MIR instructions than this (as
// lowered, before optimisation) keep their calls. Inlining into a large
// function raises the register pressure everywhere in it. Before the W39
// allocator (one home per value for the whole function) no limit made scene
// v0 8% slower and 100 was the best cap. With frequency-weighted costs and
// spilling as a MIR rewrite (W39 stages 1-2), measured on the scene (v0 / v4
// average cycles per picture): 100: 3,404,469 / 2,037,289; 150: 3,391,186 /
// 2,034,579; 200: 3,384,453 / 2,027,782; 300: 3,381,761 / 2,099,250; none:
// 3,411,223 / 2,099,258. Between 200 and 300 a large v4 caller still gets
// slower, so the limit stays, at 200.
var inlineSmallCallerLimit = 200
