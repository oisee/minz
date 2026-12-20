package mir2

import (
	"slices"
	"strings"

	"github.com/minz/minzc/pkg/z80effects"
)

// z80CodegenEmit is the single emission used by Z80Codegen. Tests replace it
// to check that a second emission adding writes falls back to the original.
var z80CodegenEmit = z80CodegenWithLeafWrites

// Z80Codegen uses the emitted bodies of parameterless call-free callees to
// refine caller saves. It emits once with the conservative ABI, proves each
// callee's register writes from that assembly, emits again with the proven
// sets and re-proves every narrowed callee in the final product. Unknown forms
// retain the full ABI. Runtime products keep the ordinary single emission
// path.
//
// Native-annotated products (memory host) must assemble to the same bytes as
// the plain product. Their sinks record every emission, so the proof runs on
// plain emissions first and only the final emission is annotated, with the
// accepted sets; it is re-proved like any other final product.
func Z80Codegen(m *Module, ar *AllocResult, opts ...Z80CodegenOptions) (string, error) {
	var o Z80CodegenOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	native := o.NativeMemoryAccesses != nil || o.NativeMemoryAccessOrigins != nil || o.NativeCallFrames != nil || o.NativeCallSpills != nil
	if o.Runtime != "" || o.RuntimeStackBytes != 0 || native && o.NoExactClobbers {
		return z80CodegenEmit(m, ar, nil, opts...)
	}
	// Every emission below validates each function; most functions emit the
	// same text each time.
	o.validation = sharedValidation
	if native {
		plain := o
		plain.NativeMemoryAccesses, plain.NativeMemoryAccessOrigins, plain.NativeCallFrames, plain.NativeCallSpills = nil, nil, nil, nil
		// The annotated emission records every CALL; keep call sites as calls.
		plain.noAsmInline = true
		_, cache, err := exactCodegen(m, ar, plain)
		if err != nil || cache == nil {
			return z80CodegenEmit(m, ar, nil, o)
		}
		lens := nativeSinkLens(o)
		annotated, err := z80CodegenEmit(m, ar, cache, o)
		if err == nil && exactProductHolds(m, annotated, cache, cachedExactWrites(cache)) {
			return annotated, nil
		}
		truncateNativeSinks(o, lens)
		return z80CodegenEmit(m, ar, nil, o)
	}
	asm, _, err := exactCodegen(m, ar, o)
	return asm, err
}

// exactCodegen is the two-emission proof. It returns the accepted product and
// the clobber sets it was emitted with (nil when the original was kept).
func exactCodegen(m *Module, ar *AllocResult, o Z80CodegenOptions) (string, map[string]map[string]bool, error) {
	original, err := z80CodegenEmit(m, ar, nil, o)
	if err != nil {
		return original, nil, err
	}
	if !o.NoExactClobbers {
		return exactTransitiveCodegen(m, ar, o, original)
	}
	proof, legacy := emittedLeafByteWrites, true
	cache := map[string]map[string]bool{}
	for _, caller := range m.Funcs {
		for _, b := range caller.Blocks {
			for _, x := range b.Insts {
				// The #245 proof covers argument-free sites only; exact sets
				// also serve sites with arguments, whose copies are measured.
				if x.Op == OpCall && (len(x.Args) == 0 || !legacy) && len(x.ExtraRets) == 0 {
					if f := m.FuncByName(x.Sym); f != nil && (legacy || !o.FullABI[f.Name]) {
						if writes, ok := proof(f, original); ok {
							cache[f.Name] = writes
						}
					}
				}
			}
		}
	}
	if len(cache) == 0 {
		return original, nil, nil
	}
	candidate, err := z80CodegenEmit(m, ar, cache, o)
	if err != nil || !exactProductHolds(m, candidate, cache, proof) {
		return original, nil, nil
	}
	return candidate, cache, nil
}

// exactTransitiveCodegen proves callees leaves first, so that a callee whose
// calls all go to proven functions is proven too (exactWritesWith). Only
// called functions outside FullABI enter the cache. Recursive cycles never
// reach it: a cycle member's callee is proved after it, or never.
//
// When the final product does not hold for some functions (a narrowed body
// that no longer proves, or a measured argument site that changed), only
// those functions are dropped, with every function whose proof relied on
// them, and the module is emitted again; it falls back to the conservative
// product only when a failure cannot be attributed. An accepted product is
// re-proved once: sets proved from the first emission can be larger than what
// the final bodies write, and a narrower set that holds is kept.
func exactTransitiveCodegen(m *Module, ar *AllocResult, o Z80CodegenOptions, original string) (string, map[string]map[string]bool, error) {
	prove := exactWriteProver(m, o)
	return exactTransitiveCodegenWith(m, ar, o, original, prove)
}

// ProvenCallWrites emits m once with the conservative ABI and returns the
// register writes proven for every called function, leaves first (the first
// proof of exactTransitiveCodegen). The allocator uses them as predictions of
// what a call clobbers (CallCostModel); the final product is proved again.
func ProvenCallWrites(m *Module, ar *AllocResult, o Z80CodegenOptions) (map[string]map[string]bool, error) {
	o.validation = sharedValidation
	original, err := z80CodegenEmit(m, ar, nil, o)
	if err != nil {
		return nil, err
	}
	return exactWriteProver(m, o)(original, map[string]bool{}), nil
}

// exactWriteProver returns the leaves-first proof of called functions'
// writes from an emitted product, skipping FullABI and dropped functions.
func exactWriteProver(m *Module, o Z80CodegenOptions) func(string, map[string]bool) map[string]map[string]bool {
	called := map[string]bool{}
	for _, caller := range m.Funcs {
		for _, b := range caller.Blocks {
			for _, x := range b.Insts {
				if x.Op == OpCall || x.Op == OpCallCond {
					called[x.Sym] = true
				}
			}
		}
	}
	order := BuildCallGraph(m).Order()
	asmCalls := asmCallsModuleCode(m)
	prove := func(text string, drop map[string]bool) map[string]map[string]bool {
		cache := map[string]map[string]bool{}
		for _, name := range order {
			f := m.FuncByName(name)
			if f == nil || !called[name] || o.FullABI[name] || drop[name] {
				continue
			}
			if writes, reason := exactWritesWith(f, text, cache); reason == "" {
				cache[name] = writes
			}
		}
		// Calls written in inline asm are not in the MIR call graph, so its
		// order may put such a caller before its callee: retry until nothing
		// new holds.
		for again := asmCalls; again; {
			again = false
			for _, f := range m.Funcs {
				if f == nil || !called[f.Name] || o.FullABI[f.Name] || drop[f.Name] || cache[f.Name] != nil {
					continue
				}
				if writes, reason := exactWritesWith(f, text, cache); reason == "" {
					cache[f.Name] = writes
					again = true
				}
			}
		}
		return cache
	}
	return prove
}

func exactTransitiveCodegenWith(m *Module, ar *AllocResult, o Z80CodegenOptions, original string, prove func(string, map[string]bool) map[string]map[string]bool) (string, map[string]map[string]bool, error) {
	emit := func(cache map[string]map[string]bool, text string) (string, map[string]bool, error) {
		eo := o
		if !o.noAsmInline {
			eo.inlineAsm = asmInlineBodies(m, text, cache, o.OptimizeForSize)
		}
		candidate, err := z80CodegenEmit(m, ar, cache, eo)
		if err == nil && len(eo.inlineAsm) != 0 && !asmInlineBodiesHold(candidate, eo.inlineAsm) {
			eo.inlineAsm = nil
			candidate, err = z80CodegenEmit(m, ar, cache, eo)
		}
		if err != nil {
			return "", nil, err
		}
		return candidate, exactProductFailures(m, candidate, cache, cachedExactWrites(cache)), nil
	}
	drop := map[string]bool{}
	cache := prove(original, drop)
	var candidate string
	for attempt := 0; ; attempt++ {
		if len(cache) == 0 {
			return original, nil, nil
		}
		var bad map[string]bool
		var err error
		candidate, bad, err = emit(cache, original)
		if err != nil || bad[""] || attempt == 4 && len(bad) != 0 {
			return original, nil, nil
		}
		if len(bad) == 0 {
			break
		}
		for name := range bad {
			drop[name] = true
		}
		cache = prove(original, drop)
	}
	// One refinement from the accepted product's own bodies.
	refined := prove(candidate, drop)
	narrower := len(refined) != 0
	changed := false
	for name, w := range refined {
		before, ok := cache[name]
		if !ok {
			narrower = false
			break
		}
		for reg := range w {
			if !before[reg] {
				narrower = false
			}
		}
		if len(w) < len(before) {
			changed = true
		}
	}
	if narrower && changed && len(refined) == len(cache) {
		again, bad, err := emit(refined, candidate)
		if err == nil && len(bad) != 0 && !bad[""] {
			// Keep the first sets for the functions the narrower ones broke.
			for name := range bad {
				refined[name] = cache[name]
			}
			again, bad, err = emit(refined, candidate)
		}
		if err == nil && len(bad) == 0 {
			return again, refined, nil
		}
	}
	return candidate, cache, nil
}

// asmInlineBodies picks the proven callees whose whole function is inline
// asm and whose emitted body is one or two straight-line instructions and a
// RET (one under --Osize, where the CALL is the smaller form only for longer
// bodies). A call site with the exact contract may emit those instructions
// instead of CALL: the argument copies have already put every parameter in
// the register the body reads, and the instructions neither read nor move SP,
// so the missing return address is not observable. The caller's saves are
// chosen from the same proven set either way.
func asmInlineBodies(m *Module, asm string, cache map[string]map[string]bool, optSize bool) map[string][]string {
	out := map[string][]string{}
	limit := 2
	if optSize {
		limit = 1
	}
	for name := range cache {
		f := m.FuncByName(name)
		if f == nil || len(f.Blocks) != 1 || f.Attrs.IsExtern || f.Attrs.FallibleCY || f.Attrs.IsRecursive {
			continue
		}
		only := true
		for _, x := range f.Entry().Insts {
			if x.Op != OpAsm {
				only = false
			}
		}
		if !only || len(f.Entry().Insts) == 0 {
			continue
		}
		insns, labels, reason := emittedBody(sanitizeIdent(name), asm)
		if reason != "" || len(insns) < 2 || len(insns)-1 > limit || len(labels) != 1 {
			continue
		}
		if last := insns[len(insns)-1]; last.op != "RET" || last.operands != "" {
			continue
		}
		var lines []string
		for _, in := range insns[:len(insns)-1] {
			e := in.effect
			if !e.Known || e.Flow != z80effects.Fallthrough || in.target != "" || e.StackDelta != 0 || e.ReplacesSP ||
				(e.Reads|e.Writes)&z80effects.SP != 0 || e.INT != z80effects.INTUnchanged || e.ReadsINT || e.MemoryWrite {
				lines = nil
				break
			}
			lines = append(lines, "    "+strings.TrimSpace(in.op+" "+in.operands))
		}
		if len(lines) != 0 {
			out[sanitizeIdent(name)] = lines
		}
	}
	return out
}

// asmInlineBodiesHold re-reads each inlined callee's body in the final
// product: it must still be exactly the instructions the call sites copied.
func asmInlineBodiesHold(asm string, bodies map[string][]string) bool {
	for label, want := range bodies {
		insns, _, reason := emittedBody(label, asm)
		if reason != "" || len(insns) != len(want)+1 {
			return false
		}
		for i, line := range want {
			if "    "+strings.TrimSpace(insns[i].op+" "+insns[i].operands) != line {
				return false
			}
		}
	}
	return true
}

// asmCallsModuleCode reports whether some inline asm names a label in a
// call or jump (an edge BuildCallGraph does not see).
func asmCallsModuleCode(m *Module) bool {
	for _, f := range m.Funcs {
		for _, b := range f.Blocks {
			for _, x := range b.Insts {
				if x.Op == OpAsm && x.Asm != nil && len(AnalyzeAsm(x.Asm.Template).Calls) != 0 {
					return true
				}
			}
		}
	}
	return false
}

// cachedExactWrites re-proves a function against the accepted sets of its
// callees. The sets are upper bounds once each holds, so a re-proof that
// stays within its own set keeps every set sound.
func cachedExactWrites(cache map[string]map[string]bool) func(*Func, string) (map[string]bool, bool) {
	return func(f *Func, asm string) (map[string]bool, bool) {
		writes, reason := exactWritesWith(f, asm, cache)
		return writes, reason == ""
	}
}

// exactProductHolds re-checks a final product emitted with cache: removing
// caller saves must not change any proof itself, so every narrowed callee must
// still be provable and write nothing new, and each call site's argument
// copies, measured where they were emitted, are re-measured.
func exactProductHolds(m *Module, asm string, cache map[string]map[string]bool, proof func(*Func, string) (map[string]bool, bool)) bool {
	return len(exactProductFailures(m, asm, cache, proof)) == 0
}

// exactProductFailures names the cached functions for which the product does
// not hold: a re-proof that fails or grows, or a measured argument site of a
// call to it that no longer measures within its marker. The empty name means
// a failure that names no function.
func exactProductFailures(m *Module, asm string, cache map[string]map[string]bool, proof func(*Func, string) (map[string]bool, bool)) map[string]bool {
	bad := map[string]bool{}
	for name, before := range cache {
		after, ok := proof(m.FuncByName(name), asm)
		if !ok {
			bad[name] = true
			continue
		}
		for reg := range after {
			if !before[reg] {
				bad[name] = true
			}
		}
	}
	for _, sym := range exactArgSiteFailures(asm) {
		name := ""
		for _, f := range m.Funcs {
			if sanitizeIdent(f.Name) == sym {
				name = f.Name
			}
		}
		if cache[name] == nil {
			name = ""
		}
		bad[name] = true
	}
	return bad
}

func nativeSinkLens(o Z80CodegenOptions) [3]int {
	var n [3]int
	if o.NativeMemoryAccesses != nil {
		n[0] = len(*o.NativeMemoryAccesses)
	}
	if o.NativeCallFrames != nil {
		n[1] = len(*o.NativeCallFrames)
	}
	if o.NativeCallSpills != nil {
		n[2] = len(*o.NativeCallSpills)
	}
	return n
}

// truncateNativeSinks drops the records of a refused annotated emission.
func truncateNativeSinks(o Z80CodegenOptions, n [3]int) {
	if o.NativeMemoryAccesses != nil {
		*o.NativeMemoryAccesses = (*o.NativeMemoryAccesses)[:n[0]]
	}
	if o.NativeCallFrames != nil {
		*o.NativeCallFrames = (*o.NativeCallFrames)[:n[1]]
	}
	if o.NativeCallSpills != nil {
		*o.NativeCallSpills = (*o.NativeCallSpills)[:n[2]]
	}
}

// SpliceKeepsClobbers reports whether asm, a complete product in which f's
// body was replaced after Z80Codegen, still honours the clobber set f's header
// declares. Under exact clobbers that header is what callers were narrowed
// against; a header declaring every caller-save register constrains nothing.
// A spliced body that cannot be proved, or writes a register the header does
// not declare, must not be used.
func SpliceKeepsClobbers(f *Func, asm string) bool {
	if f == nil {
		return false
	}
	label := sanitizeIdent(f.Name)
	at := strings.Index(asm, "\n"+label+":\n")
	if at < 0 {
		return false
	}
	h := strings.LastIndex("\n"+asm[:at], "\n; fun ") // index into asm
	if h < 0 {
		return false
	}
	header, _, _ := strings.Cut(asm[h:], "\n")
	_, clause, ok := strings.Cut(header, " ; clobbers: ")
	if !ok {
		return false
	}
	var declared z80effects.Registers
	for _, name := range strings.Split(clause, ",") {
		declared |= z80effects.Register(name)
	}
	if declared&exactClobberMask() == exactClobberMask() {
		return true
	}
	writes, reason := exactWritesWith(f, asm, declaredCalleeClobbers(f, asm))
	if reason != "" {
		return false
	}
	for name := range writes {
		if declared&z80effects.Register(name) == 0 {
			return false
		}
	}
	return true
}

// declaredCalleeClobbers reads the header clobber sets of f's direct callees
// from a product. Headers narrower than the full ABI are proven sets (the
// product was accepted with them); a full-ABI header adds nothing to a proof
// and is left out, so a call to it keeps f unproven.
func declaredCalleeClobbers(f *Func, asm string) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, b := range f.Blocks {
		for _, x := range b.Insts {
			if x.Op != OpCall && x.Op != OpCallCond || x.Sym == "" || x.Sym == f.Name || out[x.Sym] != nil {
				continue
			}
			at := strings.Index(asm, "\n"+sanitizeIdent(x.Sym)+":\n")
			if at < 0 {
				continue
			}
			h := strings.LastIndex("\n"+asm[:at], "\n; fun ")
			if h < 0 {
				continue
			}
			header, _, _ := strings.Cut(asm[h:], "\n")
			_, clause, ok := strings.Cut(header, " ; clobbers: ")
			if !ok {
				continue
			}
			var declared z80effects.Registers
			for _, name := range strings.Split(clause, ",") {
				declared |= z80effects.Register(strings.TrimSpace(name))
			}
			if declared&exactClobberMask() == exactClobberMask() {
				continue
			}
			out[x.Sym] = writeNames(declared)
		}
	}
	return out
}

// emittedLeafByteWrites is the #245 proof, kept for --no-exact-clobbers:
// one straight-line block of a few ALU/LD forms returning a byte in A.
func emittedLeafByteWrites(f *Func, asm string) (map[string]bool, bool) {
	if f == nil || f.Attrs.IsExtern || f.Attrs.HasAsm || f.Attrs.FallibleCY || f.Attrs.IsRecursive || len(f.Contract.Params) != 0 || len(f.Contract.Returns) != 1 || f.Contract.Returns[0].Ty != TyU8 || canonicalReturnLoc(f.Contract.Returns[0].Class, TyU8) != "A" || len(f.Blocks) != 1 {
		return nil, false
	}
	if _, ok := f.Entry().Term.(*TermRet); !ok {
		return nil, false
	}
	for _, x := range f.Entry().Insts {
		if x.Op == OpAsm || x.Op == OpPatch || x.Op == OpPatchSlot || x.Op == OpLoadPatched || x.Op == OpCall || x.Op == OpCallIndirect || x.Op == OpCallCond || x.Volatile {
			return nil, false
		}
	}
	start := strings.Index(asm, "\n"+sanitizeIdent(f.Name)+":\n")
	if start < 0 {
		return nil, false
	}
	body := asm[start+len(sanitizeIdent(f.Name))+3:]
	main := exactClobberMask()
	var written z80effects.Registers
	for _, line := range strings.Split(body, "\n") {
		code, _, _ := strings.Cut(line, ";")
		fields := strings.Fields(code)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "LD", "INC", "DEC", "ADD", "SUB", "AND", "OR", "XOR", "CPL", "NEG", "CP", "RET":
		default:
			return nil, false
		}
		effect := z80effects.Instruction(code)
		if !effect.Known || effect.MemoryWrite || effect.PortRead || effect.PortWrite || effect.ReplacesSP || effect.INT != z80effects.INTUnchanged || effect.Writes & ^(main|z80effects.SP) != 0 {
			return nil, false
		}
		written |= effect.Writes & main
		if effect.Flow == z80effects.Return {
			if effect.Conditional {
				return nil, false
			}
			return writeNames(written), true
		}
		if effect.Flow != z80effects.Fallthrough || effect.Writes&z80effects.SP != 0 {
			return nil, false
		}
	}
	return nil, false
}

// exactClobberNames are the caller-save byte resources, in clobber-cache spelling.
var exactClobberNames = []string{"A", "F", "B", "C", "D", "E", "H", "L", "IXH", "IXL", "IYH", "IYL"}

func exactClobberMask() z80effects.Registers {
	var main z80effects.Registers
	for _, name := range exactClobberNames {
		main |= z80effects.Register(name)
	}
	return main
}

func writeNames(written z80effects.Registers) map[string]bool {
	out := map[string]bool{}
	for _, name := range exactClobberNames {
		if written&z80effects.Register(name) != 0 {
			out[name] = true
		}
	}
	return out
}

// clobberNames spells a proven write set like computeClobbers: sorted byte
// registers plus every pair whose halves are both written.
func clobberNames(w map[string]bool) []string {
	var names []string
	for name := range w {
		names = append(names, name)
	}
	for pair, halves := range map[string][2]string{"BC": {"B", "C"}, "DE": {"D", "E"}, "HL": {"H", "L"}, "IX": {"IXH", "IXL"}, "IY": {"IYH", "IYL"}} {
		if w[halves[0]] && w[halves[1]] {
			names = append(names, pair)
		}
	}
	sortStrings(names)
	return names
}

func emittedExactWrites(f *Func, asm string) (map[string]bool, bool) {
	writes, reason := exactWritesReason(f, asm)
	return writes, reason == ""
}

// exactWritesReason proves the registers a call to f can change, from f's
// emitted body. It returns the written byte registers, or a non-empty reason
// when no proof is possible and the caller must assume the full ABI.
//
// The MIR side keeps out everything whose emitted body does not show all of
// its effects: calls of any kind, inline asm and pinned parameters, SMC patch
// slots, fallible CY, volatile accesses and struct/wide results. Parameters
// are accepted: the caller's argument copies write registers too, and each
// call site measures those from its own emitted copies (genCall).
//
// Memory stores are accepted. A store can change a register only by
// rewriting code that runs later; the compiler emits such stores only for SMC
// (patch slots and TSMC spills, both rejected here) and everywhere else
// assumes that data stores do not hit code. PUSH writes the stack below the
// return address, and the depth check in bodyWrites makes every POP read a
// slot this body pushed.
func exactWritesReason(f *Func, asm string) (map[string]bool, string) {
	return exactWritesWith(f, asm, nil)
}

// exactWritesWith extends exactWritesReason to bodies that call module
// functions: a direct call (CALL, conditional CALL, or a tail JP) to a
// function in known writes what known says it writes, and the call returns
// at the depth it was made. known holds proven sets only (each one proved by
// this same rule, leaves first), so a call adds every register its callee and
// the callee's own callees can change. Anything else that calls keeps the full
// ABI.
func exactWritesWith(f *Func, asm string, known map[string]map[string]bool) (map[string]bool, string) {
	switch {
	case f == nil:
		return nil, "unknown callee"
	case f.Attrs.IsExtern || len(f.Blocks) == 0 || f.Attrs.ExternAddr != 0:
		return nil, "extern"
	case f.Attrs.FallibleCY:
		return nil, "fallible"
	case f.Attrs.IsRecursive || isRecursive(f):
		return nil, "recursive"
	case slices.ContainsFunc(f.Contract.Params, func(p Param) bool { return p.ClassHard }):
		return nil, "pinned param"
	case len(f.Contract.Returns) > 1:
		return nil, "multi-return"
	case len(f.Contract.StructReturnBuffers) != 0:
		return nil, "struct-return"
	case len(f.Contract.Returns) == 1 && isZ80WideInt(f.Contract.Returns[0].Ty):
		return nil, "wide-return"
	}
	var declared z80effects.Registers
	for _, b := range f.Blocks {
		for _, x := range b.Insts {
			if x.Op == OpAsm && x.Asm != nil {
				declared |= x.Asm.DeclaredWrites
			}
			switch {
			case (x.Op == OpCall || x.Op == OpCallCond) && x.Sym != f.Name && known[x.Sym] != nil:
				// Proven callee: its writes are added where the body calls it.
			case x.Op == OpCall || x.Op == OpCallIndirect || x.Op == OpCallCond:
				return nil, "calls"
			case x.Op == OpPatch || x.Op == OpPatchSlot || x.Op == OpLoadPatched:
				return nil, "patch"
			case x.Op == OpAsm:
				// The template is in the emitted body and the walk below reads
				// it like compiler code. Text whose effects the tables cannot
				// give (RST, numeric calls, data, indirect jumps) is refused
				// there too; this keeps the reason readable.
				if x.Asm == nil {
					return nil, "asm"
				}
				if facts := AnalyzeAsm(x.Asm.Template); !facts.Known || facts.Opaque || facts.External {
					return nil, "asm"
				}
			case x.Volatile:
				return nil, "volatile"
			}
		}
	}
	var calls map[string]z80effects.Registers
	if len(known) != 0 {
		calls = map[string]z80effects.Registers{}
		for name, w := range known {
			if name == f.Name {
				continue
			}
			var r z80effects.Registers
			for reg := range w {
				r |= z80effects.Register(reg)
			}
			calls[sanitizeIdent(name)] = r
		}
	}
	writes, reason := bodyWritesWith(sanitizeIdent(f.Name), asm, calls)
	if reason == "" && declared != 0 {
		for name := range writeNames(declared) {
			writes[name] = true
		}
	}
	return writes, reason
}

type bodyInsn struct {
	op, operands, target string
	effect               z80effects.Effect
}

// emittedBody returns the instructions from label to the next top-level label
// or directive (local labels start with '.'), and the instruction index of
// each label in between.
func emittedBody(label, asm string) ([]bodyInsn, map[string]int, string) {
	start := strings.Index(asm, "\n"+label+":\n")
	if start < 0 {
		return nil, nil, "no emitted body"
	}
	insns, labels, reason := parseInsns(asm[start+len(label)+3:])
	if reason == "" {
		if _, own := labels[label]; !own {
			labels[label] = 0
		}
	}
	return insns, labels, reason
}

// parseInsns reads indented instructions and local labels up to the first
// top-level label or directive.
func parseInsns(text string) ([]bodyInsn, map[string]int, string) {
	var insns []bodyInsn
	labels := map[string]int{}
	for _, line := range strings.Split(text, "\n") {
		code := strings.TrimRight(strings.SplitN(line, ";", 2)[0], " \t\r")
		if strings.TrimSpace(code) == "" {
			continue
		}
		if code[0] != ' ' && code[0] != '\t' && code[0] != '.' {
			break // next top-level label or directive
		}
		code = strings.TrimSpace(code)
		if code[0] == '.' { // local label, possibly followed by an instruction
			name, rest, ok := strings.Cut(code, ":")
			if !ok || strings.ContainsAny(name, " \t") {
				return nil, nil, "unparsed line " + code
			}
			labels[name] = len(insns)
			if code = strings.TrimSpace(rest); code == "" {
				continue
			}
		}
		if strings.Contains(code, "_tsmc_") {
			return nil, nil, "TSMC patch"
		}
		mnemonic := strings.Fields(code)[0]
		op, operands := strings.ToUpper(mnemonic), strings.TrimSpace(code[len(mnemonic):])
		if op == "JRS" { // assembler pseudo-op for a short JR
			op = "JR"
		}
		in := bodyInsn{op: op, operands: operands, effect: z80effects.Instruction(op + " " + operands)}
		if op == "JP" || op == "JR" || op == "DJNZ" || op == "CALL" || op == "RST" {
			args := strings.Split(operands, ",")
			in.target = strings.TrimSpace(args[len(args)-1])
		}
		insns = append(insns, in)
	}
	return insns, labels, ""
}

// bodyWrites walks every path of an emitted body from its entry. Paths may
// branch only to the body's own labels and must end in RET at the entry stack
// depth; reached instructions must have fully known effects and must not
// touch ports, interrupt state, I/R, or SP other than by balanced PUSH/POP
// (EX (SP) only on a slot this body pushed), nor store into this body's code.
// Unreached lines (data after the last RET) are ignored. Writes to the
// alternate bank count as writes to the main registers they pair with, so a
// caller keeping a wide value in a pair and its shadow saves both.
func bodyWrites(label, asm string) (map[string]bool, string) {
	return bodyWritesWith(label, asm, nil)
}

// bodyWritesWith is bodyWrites where calls maps the labels of proven callees
// to their write sets (see exactWritesWith).
func bodyWritesWith(label, asm string, calls map[string]z80effects.Registers) (map[string]bool, string) {
	insns, labels, reason := emittedBody(label, asm)
	if reason != "" {
		return nil, reason
	}
	if len(insns) == 0 {
		return nil, "empty body"
	}
	written, reason := walkWrites(insns, labels, false, calls)
	if reason != "" {
		return nil, reason
	}
	return writeNames(written), ""
}

// fragmentWrites measures straight-line emitted code that is entered at its
// first line and left by falling off its last one, such as a call's argument
// copies. The rules are bodyWrites' with two changes: a path must leave at
// the entry stack depth instead of returning, and SP must not be read at all
// (an SP-relative offset would see the caller saves pushed before the
// fragment, whose count the measurement decides).
func fragmentWrites(text string) (z80effects.Registers, string) {
	insns, labels, reason := parseInsns(text)
	if reason != "" {
		return 0, reason
	}
	if len(insns) == 0 {
		return 0, ""
	}
	return walkWrites(insns, labels, true, nil)
}

// walkWrites returns the registers some path can leave changed: the union,
// over the path exits, of what was written on the path and not restored. A
// POP restores a register when it pops the slot of a PUSH of the same
// register made while that register still held its entry value. The slot is
// trusted only while nothing can have written the stack: any read of SP other
// than PUSH/POP/EX (SP)/RET turns netting off for the whole body (an address
// derived from SP may later reach a slot), and a CALL marks every slot pushed
// so far as possibly changed (a callee may write above its return address).
func walkWrites(insns []bodyInsn, labels map[string]int, fragment bool, calls map[string]z80effects.Registers) (z80effects.Registers, string) {
	main := exactClobberMask()
	alt := map[z80effects.Registers]z80effects.Registers{
		z80effects.AAlt: z80effects.A, z80effects.FAlt: z80effects.F, z80effects.BAlt: z80effects.B, z80effects.CAlt: z80effects.C,
		z80effects.DAlt: z80effects.D, z80effects.EAlt: z80effects.E, z80effects.HAlt: z80effects.H, z80effects.LAlt: z80effects.L,
	}
	var altAll z80effects.Registers
	for r := range alt {
		altAll |= r
	}
	net := true
	for _, in := range insns {
		switch in.op {
		case "PUSH", "POP", "RET", "CALL", "RST", "JP", "JR", "DJNZ":
			continue
		}
		if in.op == "EX" && strings.Contains(in.operands, "(SP)") {
			continue
		}
		if in.effect.Reads&z80effects.SP != 0 {
			net = false
		}
	}
	type slot struct {
		reg   z80effects.Registers
		clean bool // holds reg's entry value
	}
	type pathState struct {
		depth int
		dirty z80effects.Registers
		slots []slot
	}
	states := make([]*pathState, len(insns))
	states[0] = &pathState{}
	work := []int{0}
	var written z80effects.Registers
	visit := func(i int, s *pathState) string {
		if i >= len(insns) {
			if fragment && s.depth == 0 {
				written |= s.dirty
				return ""
			}
			if fragment {
				return "leaves with pushed bytes"
			}
			return "falls off the body"
		}
		old := states[i]
		if old == nil {
			states[i] = &pathState{depth: s.depth, dirty: s.dirty, slots: slices.Clone(s.slots)}
			work = append(work, i)
			return ""
		}
		if old.depth != s.depth {
			return "unbalanced stack at a join"
		}
		changed := old.dirty|s.dirty != old.dirty
		old.dirty |= s.dirty
		for k := range old.slots {
			if old.slots[k].clean && (!s.slots[k].clean || s.slots[k].reg != old.slots[k].reg) {
				old.slots[k].clean = false
				changed = true
			}
		}
		if changed {
			work = append(work, i)
		}
		return ""
	}
	for len(work) > 0 {
		i := work[len(work)-1]
		work = work[:len(work)-1]
		in := insns[i]
		s := &pathState{depth: states[i].depth, dirty: states[i].dirty, slots: slices.Clone(states[i].slots)}
		d := s.depth
		e := in.effect
		if cw, ok := calls[in.target]; ok && !fragment && (in.op == "CALL" || in.op == "JP") {
			if _, local := labels[in.target]; !local {
				// A proven callee: it returns at this depth having written
				// cw; a tail JP returns for this body, so it must leave from
				// the entry depth like RET. Condition tests write nothing.
				s.dirty |= cw
				for k := range s.slots {
					s.slots[k].clean = false
				}
				if in.op == "JP" && d != 0 {
					return 0, "tail call with pushed bytes"
				}
				if in.op == "JP" {
					written |= s.dirty
				}
				if in.op == "CALL" || strings.Contains(in.operands, ",") { // CALL returns; JP cc falls through
					if r := visit(i+1, s); r != "" {
						return 0, r
					}
				}
				continue
			}
		}
		if n, w := byteShiftThroughStack(insns, labels, i); n != 0 {
			// The sequence leaves the depth as it found it and writes only
			// its POP register (and stack bytes below the depth).
			s.dirty |= w & main
			if r := visit(i+n, s); r != "" {
				return 0, r
			}
			continue
		}
		switch in.op {
		case "CALL", "RST":
			return 0, "calls " + in.target
		case "HALT", "DI", "EI", "IM", "RETI", "RETN":
			return 0, "interrupt state " + in.op
		}
		if !e.Known {
			return 0, "unknown " + in.op
		}
		if e.INT != z80effects.INTUnchanged || e.ReadsINT || e.Flow == z80effects.Wait {
			return 0, "interrupt state " + in.op
		}
		if e.Writes&^(main|altAll|z80effects.SP) != 0 {
			return 0, "writes I/R " + in.op
		}
		if e.MemoryWrite && in.op != "PUSH" {
			// A store into this code is SMC (see exactWritesReason).
			if strings.Contains(in.operands, "$") {
				return 0, "store into code " + in.operands
			}
			for _, word := range strings.FieldsFunc(in.operands, func(c rune) bool { return strings.ContainsRune(" \t(),+-*", c) }) {
				if _, ok := labels[word]; ok {
					return 0, "store into code " + in.operands
				}
			}
		}
		w := e.Writes & main
		for a, m := range alt {
			if e.Writes&a != 0 {
				w |= m
			}
		}
		switch {
		case in.op == "PUSH":
			r := z80effects.Register(in.operands)
			s.slots = append(s.slots, slot{reg: r, clean: net && r != 0 && s.dirty&r == 0})
			s.depth += 2
			w = 0
		case in.op == "POP":
			if d < 2 {
				return 0, "POP below entry stack"
			}
			r := z80effects.Register(in.operands)
			top := s.slots[len(s.slots)-1]
			s.slots = s.slots[:len(s.slots)-1]
			s.depth -= 2
			if top.clean && top.reg == r && r != 0 {
				s.dirty &^= r & main // back to its entry value
				w = 0
			}
		case in.op == "RET":
			if fragment {
				return 0, "returns"
			}
		case in.op == "EX" && strings.Contains(in.operands, "(SP)"):
			if d < 2 { // would swap the return address or a caller save
				return 0, "EX (SP) at entry stack"
			}
			r := z80effects.Register(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(in.operands), "(SP),")))
			top := &s.slots[len(s.slots)-1]
			back := top.clean && top.reg == r && r != 0
			*top = slot{reg: r, clean: net && r != 0 && s.dirty&r == 0}
			if back {
				s.dirty &^= r & main
				w = 0
			}
		default:
			// Reading SP (ADD HL, SP) is harmless in a body; any change is not.
			if e.Writes&z80effects.SP != 0 || e.ReplacesSP || e.StackDelta != 0 || (fragment && e.Reads&z80effects.SP != 0) {
				return 0, "SP access " + in.op
			}
		}
		s.dirty |= w
		var r string
		switch e.Flow {
		case z80effects.Return:
			if d != 0 {
				return 0, "RET with pushed bytes"
			}
			written |= s.dirty
			if e.Conditional {
				r = visit(i+1, s)
			}
		case z80effects.Jump, z80effects.ConditionalJump:
			t, ok := labels[in.target]
			if !ok {
				return 0, "jumps out to " + in.target
			}
			r = visit(t, s)
			if r == "" && e.Flow == z80effects.ConditionalJump {
				r = visit(i+1, s)
			}
		case z80effects.Fallthrough:
			r = visit(i+1, s)
		default:
			return 0, "flow " + in.op
		}
		if r != "" {
			return 0, r
		}
	}
	return written, ""
}

// byteShiftThroughStack recognises DEC SP / PUSH rr / INC SP / POP rr' (and
// PUSH rr / DEC SP / POP rr' / INC SP), the
// shift of a pair by one byte through the free stack below SP (eZ80 ADL, and
// Z80). PUSH writes below the entry SP and POP reads those bytes plus the one
// byte DEC SP skipped, which is also below the entry SP: nothing the body did
// not write or own is read or overwritten. It returns the length (0 if no
// match; no label may enter the middle) and the registers written.
func byteShiftThroughStack(insns []bodyInsn, labels map[string]int, i int) (int, z80effects.Registers) {
	if i+3 >= len(insns) {
		return 0, 0
	}
	push, pop := i+1, i+3
	switch {
	case insns[i].op == "DEC" && insns[i].operands == "SP" && insns[i+1].op == "PUSH" && insns[i+2].op == "INC" && insns[i+2].operands == "SP" && insns[i+3].op == "POP":
	case insns[i].op == "PUSH" && insns[i+1].op == "DEC" && insns[i+1].operands == "SP" && insns[i+2].op == "POP" && insns[i+3].op == "INC" && insns[i+3].operands == "SP":
		// PUSH rr / DEC SP / POP rr' / INC SP: the other direction.
		push, pop = i, i+2
	default:
		return 0, 0
	}
	for _, at := range labels {
		if at > i && at <= i+3 {
			return 0, 0
		}
	}
	src, dst := z80effects.Register(insns[push].operands), z80effects.Register(insns[pop].operands)
	if src == 0 || dst == 0 || insns[pop].operands == "AF" {
		return 0, 0
	}
	return 4, dst
}
