package mir2

import (
	"crypto/sha256"
	"fmt"
	"github.com/minz/minzc/pkg/z80effects"
	"github.com/minz/minzc/pkg/z80validate"
	"sort"
	"strings"
	"sync"
)

func emitDBLine(sb *strings.Builder, data []byte) {
	sb.WriteString("    DB ")
	for i, b := range data {
		if i > 0 {
			sb.WriteString(", ")
		}
		fmt.Fprintf(sb, "%d", b)
	}
	sb.WriteByte('\n')
}

func emitDWLine(sb *strings.Builder, data []byte) {
	sb.WriteString("    DW ")
	for i := 0; i+1 < len(data); i += 2 {
		if i > 0 {
			sb.WriteString(", ")
		}
		w := uint16(data[i]) | (uint16(data[i+1]) << 8)
		fmt.Fprintf(sb, "%d", w)
	}
	sb.WriteByte('\n')
}

func paddedInitBytes(ty Ty, init []byte) []byte {
	w := ByteWidth(ty)
	if len(init) > w {
		panic("mir2: oversized global initializer reached emission")
	}
	if len(init) == w {
		return init
	}
	buf := make([]byte, w)
	copy(buf, init)
	return buf
}

// emitGlobalFieldEQUs emits one EQU label per struct field so that direct
// addressing (LD A,(sym__field)) works without pointer arithmetic.
// Format: sanitizeIdent(sym)__fieldName  EQU  sym + byteOffset
// The base symbol may itself be an EQU constant (absolute-address global);
// the assembler resolves the addition either way.
func emitGlobalFieldEQUs(sb *strings.Builder, sanitized string, ty Ty) {
	st, ok := ty.(*StructTy)
	if !ok {
		return
	}
	for index, f := range st.Fields {
		off := st.ByteOffset(index)
		var equLbl string
		if f.Name != "" {
			equLbl = sanitized + "__" + f.Name
		} else {
			equLbl = fmt.Sprintf("%s__off%d", sanitized, off)
		}
		if off == 0 {
			fmt.Fprintf(sb, "%s    EQU  %s\n", equLbl, sanitized)
		} else {
			fmt.Fprintf(sb, "%s    EQU  %s + %d\n", equLbl, sanitized, off)
		}
	}
}

func emitTypedGlobalData(sb *strings.Builder, ty Ty, init []byte) {
	init = paddedInitBytes(ty, init)
	switch t := ty.(type) {
	case *ArrayTy:
		if t.Layout != LayoutAoS {
			emitDBLine(sb, init)
			return
		}
		elemW := ByteWidth(t.Elem)
		switch elemW {
		case 0:
			return
		case 1:
			emitDBLine(sb, init)
		case 2:
			emitDWLine(sb, init)
		default:
			for off := 0; off < len(init); off += elemW {
				emitTypedGlobalData(sb, t.Elem, init[off:off+elemW])
			}
		}
	case *StructTy:
		if t.IsUnion || len(t.FieldOffsets) != 0 {
			emitDBLine(sb, init)
			return
		}
		off := 0
		for _, f := range t.Fields {
			fw := ByteWidth(f.Ty)
			emitTypedGlobalData(sb, f.Ty, init[off:off+fw])
			off += fw
		}
	default:
		switch ByteWidth(ty) {
		case 0:
			return
		case 1:
			emitDBLine(sb, init)
		case 2:
			emitDWLine(sb, init)
		default:
			emitDBLine(sb, init)
		}
	}
}

// Z80Codegen lowers allocated MIR2 to Z80 assembly text (.a80 format).
//
// Prerequisites:
//   - AllocResult covering every virtual register in the module
//   - Verified MIR2 module (Verify passed)
//
// Output: a string of Z80 assembly ready for MZA.
// Label format: @funcname_blockname (underscore-joined, no special chars).
//
// Supported opcodes (first pass):
//
//	OpConst        → LD r, n  /  LD rr, nn
//	OpMove         → LD r, r  /  EX DE,HL  /  PUSH+POP
//	OpAdd          → ADD A,r  /  ADD HL,rr
//	OpSub          → SUB r    /  SBC HL,rr
//	OpAnd/Or/Xor   → AND/OR/XOR r
//	OpNeg          → NEG
//	OpNot          → CPL
//	OpExt          → LD H,0 / LD L,r  (zero-extend u8→u16 via HL)
//	OpCmp          → CP r  (result stays in F; ClassFlag)
//	OpLoad         → LD A,(HL)  /  LD r,(HL)
//	OpStore        → LD (HL),A  /  LD (HL),r
//	OpCall         → CALL label
//	OpPatchSlot    → LD r, 0   (initial value; literal byte patchable)
//	OpLoadPatched  → LD r, r   (SMC: already patched in stream)
//	OpPatch        → (comment: SMC patch — no emission in pure assembler)
//	TermJmp        → JP label
//	TermBrIf       → JP Z/NZ/C/NC label  (flag-class cond)
//	TermRet        → RET

// ── Public entry point ────────────────────────────────────────────────────────

// Z80CodegenOptions controls optional codegen features.
// Z80FunctionOptions selects independently compiled native alternatives.
// The pipeline admits alternatives by the final encoded module size.
type Z80FunctionOptions struct {
	CompactByteLoops bool
	BitTests         bool
	DJNZTrampoline   bool
	CompactShifts    bool
}

type Z80CodegenOptions struct {
	FunctionOptions map[string]Z80FunctionOptions
	// validation, when set, memoises z80validate.Validate by function text.
	// Validate is a pure function of the text; most functions emit the same
	// text in every emission of a module and in most variant-search trials.
	validation *validationCache
	// inlineAsm maps the label of a proven asm-only callee to the emitted
	// instructions of its body (without RET); call sites with an exact
	// contract emit them in place of the CALL (see asmInlineBodies).
	inlineAsm   map[string][]string
	noAsmInline bool
	// CalledMain emits RET for a void main invoked by a platform wrapper.
	CalledMain bool
	// CPMApplicationEntry owns a resident stack and returns to the CP/M caller.
	// It is independent of the optional guarded Runtime contract.
	CPMApplicationEntry bool
	ZXApplicationEntry  bool
	OptimizeForSize     bool
	Runtime             Z80Runtime
	RuntimeStackBytes   int
	// UnsignedPairComparePolicy explicitly selects a register-only
	// unsigned comparison experiment. Legacy is the zero value; no pipeline enables this draft automatically.
	UnsignedPairComparePolicy UnsignedPairComparePolicy
	NativeMemoryAccessOrigins map[*Inst]GlobalMemoryOrigin
	NativeMemoryAccesses      *[]NativeMemoryAccess
	NativeCallFrames          *[]NativeCallFrameSnapshot
	NativeCallSpills          *[]NativeCallSpillSnapshot
	// AnnotateTStates adds T-state cost comments to every instruction line
	// and emits per-block and per-function totals.  Useful for hand-optimisation.
	AnnotateTStates bool
	// NoExactClobbers keeps the #245 straight-line byte-leaf proof instead of
	// proving whole emitted bodies of parameterless callees (--no-exact-clobbers).
	NoExactClobbers bool
	// FullABI names functions whose bodies may still be replaced after
	// codegen (checked local tables). They keep the conservative clobber set,
	// so their callers save for any body the replacement may write.
	FullABI map[string]bool
	// DisableLoopRotation keeps every loop back edge as a jump to the header
	// test instead of repeating a small header test at the latch.
	DisableLoopRotation bool
	// ValidationLog, when set, receives the Z80-VALIDATE report instead of
	// stdout, for a caller that prints it only for the product it emits.
	ValidationLog *[]string
	// ADL emits eZ80 ADL-mode code (ADR 0054): register pairs, stack slots
	// and pointers are 24 bits wide. Kept for callers that predate Target:
	// ADL with no 24-bit Target selects TargetEZ80. The emitter itself asks
	// the target (FeatWide24 and the eZ80 features), not this flag.
	ADL bool
	// Target is the processor description (ADR 0056); nil is TargetZ80.
	// Instruction choices beyond the Z80 base ask it (Has, Cost).
	Target *Target
	// AssertSandbox marks the assert-sandbox emission (RunAssertsZ80): calls
	// to symbols with no function in the module (dropped C prototypes,
	// host-only externs) pick up their convention-register result instead of
	// silently dropping it. Product output never sets this, so product bytes
	// stay identical to the historical behavior.
	AssertSandbox bool
}

// codegenTarget is the processor description an emission runs for: the
// option's Target (nil is the Z80), or TargetEZ80 for a caller that only set
// the legacy ADL flag.
func (opt Z80CodegenOptions) codegenTarget() *Target {
	t := opt.Target
	if t == nil {
		t = TargetZ80
	}
	if opt.ADL && !t.Has(FeatWide24) {
		t = TargetEZ80
	}
	return t
}

// ValidateZ80Symbols rejects distinct functions/data that emit the same symbol.
// Calls resolve by symbol, so uniqueness is required before using a callee ABI.
func ValidateZ80Symbols(m *Module) error {
	if err := validateNamedSMC(m); err != nil {
		return err
	}
	seen := make(map[string]string)
	// Runtime names and internal namespaces are reserved even when unused.
	for _, name := range []string{"__mul8", "__mul16", "__qsq", "__call_ix", "__call_stack", "__agon_entry"} {
		seen[name] = "compiler runtime"
	}
	for i := 0; i <= 7; i++ {
		seen[fmt.Sprintf("__rotate_%d", i)] = "compiler runtime"
	}
	add := func(name string) error {
		sym := sanitizeIdent(name)
		for _, prefix := range []string{"_mir2_str_", "_spill_", "_tsmc_", "__cpm_"} {
			if strings.HasPrefix(sym, prefix) {
				return fmt.Errorf("reserved Z80 symbol %q: %q", sym, name)
			}
		}
		if prev, ok := seen[sym]; ok {
			return fmt.Errorf("ambiguous Z80 symbol %q: %q and %q", sym, prev, name)
		}
		seen[sym] = name
		return nil
	}
	reserve := func(sym, owner string) error {
		if prev, ok := seen[sym]; ok {
			return fmt.Errorf("ambiguous Z80 symbol %q: %q and %q", sym, prev, owner)
		}
		seen[sym] = owner
		return nil
	}
	for _, f := range m.Funcs {
		for _, b := range f.Blocks {
			for _, inst := range b.Insts {
				if inst.Op == OpPatchSlot && inst.Sym != "" {
					patcher := SMCSetterName(inst.Sym)
					syms := []string{SMCImmediateLabel(inst.Sym)}
					if setter := m.FuncByName(patcher); setter == nil || setter.SMCSetterFor != inst.Sym {
						syms = append(syms, sanitizeIdent(patcher))
					}
					for _, sym := range syms {
						if err := reserve(sym, "generated patch slot for "+f.Name); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	for _, g := range m.Globals {
		if st, ok := g.Ty.(*StructTy); ok && ByteWidth(g.Ty) != 0 {
			for index, field := range st.Fields {
				off := st.ByteOffset(index)
				sym := sanitizeIdent(g.Name) + "__" + field.Name
				if field.Name == "" {
					sym = fmt.Sprintf("%s__off%d", sanitizeIdent(g.Name), off)
				}
				if err := reserve(sym, "generated field for "+g.Name); err != nil {
					return err
				}
			}
		}
	}

	for _, f := range m.Funcs {
		if err := add(f.Name); err != nil {
			return err
		}
	}
	for _, g := range m.Globals {
		if err := add(g.Name); err != nil {
			return err
		}
	}
	return nil
}

// Z80Codegen generates Z80 assembly for the entire module.
// An optional Z80CodegenOptions value may be passed as the third argument;
// callers that don't need options can omit it entirely.
// Invalid symbols return an error and no assembly.
func z80CodegenWithLeafWrites(m *Module, ar *AllocResult, leafWrites map[string]map[string]bool, opts ...Z80CodegenOptions) (string, error) {
	target := TargetZ80
	if len(opts) > 0 {
		target = opts[0].codegenTarget()
	}
	if w := m.PointerType().Width(); w != 16 && w != target.PointerBits {
		return "", fmt.Errorf("Z80 backend requires a 16-bit pointer ABI (got %d)", w)
	}
	for _, f := range m.Funcs {
		if err := verifySignedWordOperandsWith(f, regWidth); err != nil {
			return "", err
		}
	}
	if err := VerifyGlobalRelocations(m); err != nil {
		return "", err
	}
	for i := 0; i < m.Strings.Len(); i++ {
		n, k := len(m.Strings.At(i)), m.Strings.Kind(i)
		if (k == StrSString && n > 255) || (k == StrLString && n > 65535) {
			return "", fmt.Errorf("string %d has %d bytes outside representation limit", i, n)
		}
		if k != StrSString && k != StrLString && k != StrCString {
			return "", fmt.Errorf("string %d has invalid kind %d", i, k)
		}
	}
	if err := ValidateZ80Symbols(m); err != nil {
		return "", err
	}
	// Native Z80 addresses cannot represent a host-sized global allocation.
	// This checks data alone; code, alignment and runtime storage can reduce
	// the remaining capacity further and still require assembler/layout checks.
	// Absolute-address globals place no bytes in the image, so they cost none
	// of this budget.
	globalBytes := 0
	space := target.DataBytes
	for _, g := range m.Globals {
		if g.At != nil {
			continue
		}
		width := ByteWidth(g.Ty)
		if width < 0 || width > space-globalBytes {
			return "", fmt.Errorf("Z80 global %q exceeds 16-bit address space (data before global: %d bytes, global: %d bytes)", g.Name, globalBytes, width)
		}
		globalBytes += width
	}
	var opt Z80CodegenOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	if opt.Runtime != "" && opt.Runtime != Z80RuntimeCPM && opt.Runtime != Z80RuntimeAgonZ80 {
		return "", fmt.Errorf("unsupported Z80 runtime %q", opt.Runtime)
	}
	if err := ValidateRuntimeStack(opt.Runtime, opt.RuntimeStackBytes); err != nil {
		return "", err
	}
	if opt.ZXApplicationEntry {
		main := m.FuncByName("main")
		if opt.Runtime != "" || opt.CPMApplicationEntry || m.Target != 1 || main == nil || len(main.Contract.Params) != 0 || len(main.Contract.Returns) != 0 {
			return "", fmt.Errorf("ZX application entry requires ordinary ZX void main without parameters")
		}
		opt.CalledMain = true
	}
	if opt.CPMApplicationEntry {
		if opt.Runtime != "" {
			return "", fmt.Errorf("CP/M application entry cannot combine with guarded runtime")
		}
		if err := validateCPMApplicationEntry(m); err != nil {
			return "", err
		}
		opt.CalledMain = true
	}
	for _, f := range m.Funcs {
		if f.Attrs.IsExtern {
			locs, e := Z80ExternParamLocations(f)
			if e != nil {
				return "", e
			}
			for r, expected := range locs {
				if actual, ok := ar.Locs[r]; ok && actual != expected {
					return "", fmt.Errorf("external ABI %s inconsistent allocation for r%d", f.Name, r)
				}
			}
		}
	}
	if opt.Runtime == Z80RuntimeCPM {
		var closureErr error
		m, closureErr = cpmRuntimeClosure(m, ar)
		if closureErr != nil {
			return "", closureErr
		}
		if opt.RuntimeStackBytes == 0 && len(cpmGlobalStoreRoots(m)) > 0 {
			return "", fmt.Errorf("CP/M dynamic global stores require guarded runtime stack")
		}
		if err := validateCPMApplicationRuntime(m, ar); err != nil {
			return "", err
		}
	}
	if opt.Runtime == Z80RuntimeAgonZ80 {
		if err := validateAgonZ80Runtime(m); err != nil {
			return "", err
		}
		opt.CalledMain = true
	}
	if opt.UnsignedPairComparePolicy != UnsignedPairCompareLegacy && opt.UnsignedPairComparePolicy != UnsignedPairComparePreserveForSpeed {
		return "", fmt.Errorf("unsupported unsigned pair compare policy %d", opt.UnsignedPairComparePolicy)
	}
	if err := validateNativeMemoryOrigins(m, opt.NativeMemoryAccessOrigins, opt.NativeMemoryAccesses); err != nil {
		return "", err
	}
	if opt.NativeCallFrames != nil {
		*opt.NativeCallFrames = (*opt.NativeCallFrames)[:0]
	}
	var sb strings.Builder
	if opt.NativeCallSpills != nil {
		*opt.NativeCallSpills = (*opt.NativeCallSpills)[:0]
	}
	var guardedStores map[*Inst]*Global
	if opt.Runtime == Z80RuntimeCPM {
		guardedStores = cpmGlobalStoreRoots(m)
	}
	if opt.Runtime == Z80RuntimeAgonZ80 && opt.RuntimeStackBytes == 0 {
		opt.RuntimeStackBytes = 1024
	}
	// LocRemat promises no use reads a home.  Re-check that promise against the
	// allocation we were handed — callers may have edited it since the allocator
	// verified it — and give any constant that would now be read a real home.
	ar = repairRematerialisedConstants(m, ar)
	cg := &z80cg{target: target, clobberCache: leafWrites, legacyLeafClobbers: opt.NoExactClobbers, calledMain: opt.CalledMain, cpmApplicationEntry: opt.CPMApplicationEntry, cpmGlobalStores: guardedStores, runtimeStackBytes: opt.RuntimeStackBytes, runtime: opt.Runtime, nativeCallSpillSink: opt.NativeCallSpills, unsignedPairComparePolicy: opt.UnsignedPairComparePolicy, ar: ar, sb: &sb, mod: m, annotateT: opt.AnnotateTStates, disableLoopRotation: opt.DisableLoopRotation, nativeMemoryOrigins: opt.NativeMemoryAccessOrigins, nativeMemorySink: opt.NativeMemoryAccesses, nativeCallFrameSink: opt.NativeCallFrames, nativeAccessCount: map[*Inst]int{}, nativeOrphanLabels: map[string]string{}, assertSandbox: opt.AssertSandbox}

	sb.WriteString("; generated by MIR2 Z80 codegen\n\n")
	if opt.ZXApplicationEntry {
		sb.WriteString(zxApplicationEntry)
	}
	if opt.CPMApplicationEntry {
		sb.WriteString(cpmApplicationEntry)
	}
	if opt.Runtime == Z80RuntimeAgonZ80 {
		sb.WriteString(agonZ80Entry)
	}
	if opt.Runtime == Z80RuntimeCPM {
		if opt.RuntimeStackBytes != 0 {
			sb.WriteString(strings.Replace(cpmRuntimeEntry, "    CALL main", "    XOR A\n    LD (__cpm_status),A\n    CALL __cpm_stack_check\n    CALL main", 1))
		} else {
			sb.WriteString(cpmRuntimeEntry)
		}
	}

	// Emit main first so the binary entry point is at address 0 — no JP needed.
	funcs := m.Funcs
	if main := m.FuncByName("main"); main != nil && len(funcs) > 0 && funcs[0].Name != "main" {
		ordered := make([]*Func, 0, len(funcs))
		ordered = append(ordered, main)
		for _, f := range funcs {
			if f.Name != "main" {
				ordered = append(ordered, f)
			}
		}
		funcs = ordered
	}

	for _, f := range funcs {
		startLen := sb.Len()
		for fi, original := range m.Funcs {
			if original == f {
				cg.nativeFunctionIndex = fi
				break
			}
		}
		cg.optimizeForSize = opt.OptimizeForSize
		cg.inlineAsm = opt.inlineAsm
		cg.functionOptions = opt.FunctionOptions[f.Name]
		cg.genFunc(f)
		if cg.err != nil {
			return "", cg.err
		}
		sb.WriteByte('\n')
		// Z80 validation: catch invalid instructions at compile time.
		funcAsm := sb.String()[startLen:]
		errs := opt.validation.validate(funcAsm, target.CPU == "z80n")
		// A DJNZ whose loop body outgrew the 8-bit displacement cannot be
		// promoted to a long branch by the assembler. Route it through an
		// adjacent trampoline and validate what will actually be assembled.
		for round := 0; round < 8; round++ {
			relaxed, changed := relaxFarDJNZ(funcAsm, errs, sanitizeIdent(f.Name), &cg.trampIdx)
			if !changed {
				break
			}
			head := sb.String()[:startLen]
			sb.Reset()
			sb.WriteString(head)
			sb.WriteString(relaxed)
			funcAsm = relaxed
			errs = opt.validation.validate(funcAsm, target.CPU == "z80n")
		}
		if target.Has(FeatWide24) {
			// The Z80 validator does not know eZ80 forms (LD.S, LD rr,(IX+d));
			// the strict eZ80 assembler validates ADL output instead.
		} else if len(errs) > 0 && opt.ValidationLog != nil {
			*opt.ValidationLog = append(*opt.ValidationLog, z80validate.FormatErrors(f.Name, errs))
		} else if len(errs) > 0 {
			z80validate.LogErrors(f.Name, errs)
		}
		// A rematerialised constant must never reach an operand slot: its uses
		// are all served from immediates, so seeing the sentinel in an emitted
		// instruction means a folding pattern did not fire and the home would
		// have been read.  Comments may name the allocation (mul16 … → HL), so
		// only instruction lines are checked.
		for _, line := range strings.Split(funcAsm, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, ";") {
				continue
			}
			if strings.Contains(trimmed, RematLocName) {
				return "", fmt.Errorf("z80 codegen: %s uses rematerialised constant as a register operand: %s", f.Name, trimmed)
			}
		}
	}

	// Emit global variable data sections.
	if len(m.Globals) > 0 {
		sb.WriteString("; globals\n")
		for _, g := range m.Globals {
			sanitized := sanitizeIdent(g.Name)
			// Absolute-address global (Global.At): the symbol names a fixed
			// address — memory-mapped hardware, a resident buffer, VRAM. It
			// owns no storage in the program image and carries no initial
			// data (VerifyGlobalInitializers rejects one), so it becomes an
			// EQU constant. Every addressing form that names the symbol —
			// LD A,(nn), LD HL,nn, indexed (sym + off) and pointers taken
			// from it — then resolves to the fixed address.
			if g.At != nil {
				if g.AtBank != 0 {
					fmt.Fprintf(&sb, "%s    EQU  0x%02X%04X\n", sanitized, g.AtBank, *g.At)
				} else {
					fmt.Fprintf(&sb, "%s    EQU  0x%04X\n", sanitized, *g.At)
				}
				emitGlobalFieldEQUs(&sb, sanitized, g.Ty)
				continue
			}
			w := ByteWidth(g.Ty)
			if w == 0 {
				// Zero-size struct: emit the label so address-of references resolve,
				// but no data bytes — the struct occupies no memory at runtime.
				sb.WriteString(sanitized + ":\n")
				continue
			}
			// Page-aligned globals (e.g. LUT tables): emit ALIGN directive first.
			if at, ok := g.Ty.(*ArrayTy); ok && at.Align > 0 {
				fmt.Fprintf(&sb, "    ALIGN %d\n", at.Align)
			}
			sb.WriteString(sanitized + ":\n")
			switch {
			case len(g.Relocs) > 0:
				emitRelocatedGlobalData(&sb, g, relocationBytes(m))
			case len(g.VtableSyms) > 0:
				// ObjC protocol vtables: each slot holds a function address
				// (the VM patches the same syms into its heap at load).
				for _, sym := range g.VtableSyms {
					if sym == "" {
						sb.WriteString("    DW 0\n")
					} else {
						fmt.Fprintf(&sb, "    DW %s\n", sanitizeIdent(sym))
					}
				}
			default:
				emitTypedGlobalData(&sb, g.Ty, g.Init)
			}
			if target.Has(FeatWide24) && adlWideGlobal(g) {
				sb.WriteString("    DB 0 ; ADL: padding byte of a 16-bit cell (LD (nn),rr writes it)\n")
			}
			emitGlobalFieldEQUs(&sb, sanitized, g.Ty)
		}
	}

	// Emit string pool — encoding depends on StringKind.
	// Symbol names: @mir2.str.N → mir2_str_N (sanitized for assembler).
	if m.Strings.Len() > 0 {
		sb.WriteString("; strings\n")
		for i := 0; i < m.Strings.Len(); i++ {
			sym := sanitizeIdent(m.Strings.Symbol(i))
			s := m.Strings.At(i)
			kind := m.Strings.Kind(i)
			sb.WriteString(sym + ":\n")

			switch kind {
			case StrSString:
				// SString: [len:u8][bytes...]
				fmt.Fprintf(&sb, "    DB %d", len(s))
				if len(s) > 0 {
					sb.WriteString(", ")
					emitStringLiteral(&sb, []byte(s))
				}
				sb.WriteByte('\n')
			case StrLString:
				// LString: [len_lo:u8][len_hi:u8][bytes...]
				lo := len(s) & 0xFF
				hi := (len(s) >> 8) & 0xFF
				fmt.Fprintf(&sb, "    DB %d, %d", lo, hi)
				if len(s) > 0 {
					sb.WriteString(", ")
					emitStringLiteral(&sb, []byte(s))
				}
				sb.WriteByte('\n')
			case StrCString:
				// CString: [bytes...][0x00] — emit as DB "text", 0
				sb.WriteString("    DB ")
				if len(s) > 0 {
					emitStringLiteral(&sb, []byte(s))
					sb.WriteString(", ")
				}
				sb.WriteString("0\n")
			}
		}
	}

	// Emit runtime trampolines (indirect call support).
	if cg.needsCallIX {
		sb.WriteString("\n; runtime: indirect call trampoline\n")
		sb.WriteString("__call_ix:\n")
		sb.WriteString("    JP (IX)\n")
	}

	if cg.needsCallStack {
		// Entry: [continuation, target, caller frame]. Reorder to
		// [target, continuation, caller frame] without changing argument pairs.
		sb.WriteString("\n; runtime: stack-target indirect call\n__call_stack:\n")
		sb.WriteString("    EXX\n    POP HL\n    POP DE\n    PUSH HL\n    PUSH DE\n    EXX\n    RET\n")
	}

	// Emit __mul8 runtime: A = A * B (unsigned 8-bit multiply).
	// Algorithm: add-and-shift, 8 iterations. Clobbers A, B, C, D, E, F.
	if cg.needsMul8 {
		sb.WriteString("\n; runtime: 8-bit multiply A*B → A (~80T)\n")
		sb.WriteString("__mul8:\n")
		sb.WriteString("    LD C, 0\n") // C = result accumulator
		sb.WriteString("    LD D, 8\n") // D = bit counter
		sb.WriteString(".__mul8_loop:\n")
		sb.WriteString("    SRL B\n") // shift multiplier right, LSB → CF
		sb.WriteString("    JR NC, .__mul8_noadd\n")
		sb.WriteString("    LD E, A\n") // save A
		sb.WriteString("    LD A, C\n")
		sb.WriteString("    ADD A, E\n") // C += multiplicand
		sb.WriteString("    LD C, A\n")
		sb.WriteString("    LD A, E\n") // restore A
		sb.WriteString(".__mul8_noadd:\n")
		sb.WriteString("    ADD A, A\n") // shift multiplicand left
		sb.WriteString("    DEC D\n")
		sb.WriteString("    JR NZ, .__mul8_loop\n")
		sb.WriteString("    LD A, C\n") // result in A
		sb.WriteString("    RET\n")
	}

	if cg.needsADLScratch {
		sb.WriteString("\n; runtime: ADL scratch cell (pointer bits 16-23)\n" + adlScratch + ":\n    DB 0, 0, 0\n")
	}

	// Emit the shared quarter-square table for in-loop byte multiplies.
	if cg.needsQuarterSquare {
		sb.WriteString("\n" + quarterSquareTableAsm())
	}

	// Run peephole pass first (may introduce __rotate_N calls from RLCA folding).
	result := sb.String()
	var asmBodies []string
	if target.Has(FeatWide24) {
		result, asmBodies = maskInlineAsm(result)
	}
	// Guarded growth sites must remain adjacent to their checks. The legacy
	// peephole pass can introduce calls and inline wrappers after emission.
	if opt.RuntimeStackBytes == 0 {
		result = asmPeepholePassWithSize(result, opt.OptimizeForSize)
	}
	if target.Has(FeatWide24) {
		// The text pass reads widths from the headers; check them against
		// the value representations first (adl_header_widths.go).
		if _, err := verifyADLHeaderWidths(result, m, target); err != nil {
			return "", err
		}
		// Upper-byte facts on the final text (ADR 0054 §3, adl_upper.go).
		result = adlUpperPassWith(result, adlSignatures(m, target))
		result = unmaskInlineAsm(result, asmBodies)
	}

	// Emit __rotate runtime: multi-entry RLCA sled (barrel shifter).
	// CALL __rotate_N rotates A left by N bits. 8 bytes shared; each CALL adds 27 T-states.
	// Nibble swap = CALL __rotate_4. No loop, no counter.
	if cg.needsRotate || strings.Contains(result, "CALL __rotate_") {
		var sled strings.Builder
		sled.WriteString("\n; runtime: RLCA sled — multi-entry barrel shifter (8 bytes)\n")
		sled.WriteString("; CALL __rotate_N rotates A left by N bits (N×4T + 27T)\n")
		sled.WriteString("__rotate_7:  RLCA\n")
		sled.WriteString("__rotate_6:  RLCA\n")
		sled.WriteString("__rotate_5:  RLCA\n")
		sled.WriteString("__rotate_4:  RLCA    ; nibble swap\n")
		sled.WriteString("__rotate_3:  RLCA\n")
		sled.WriteString("__rotate_2:  RLCA\n")
		sled.WriteString("__rotate_1:  RLCA\n")
		sled.WriteString("__rotate_0:  RET     ; identity / shared return\n")
		result += sled.String()
	}

	if opt.NativeMemoryAccesses != nil {
		if err := CheckNativeMemoryAccessMarkers(result, *opt.NativeMemoryAccesses); err != nil {
			return "", err
		}
	}
	if opt.NativeCallFrames != nil {
		if e := CheckNativeCallFrameMarkers(result, *opt.NativeCallFrames); e != nil {
			return "", e
		}
	}
	if opt.NativeCallSpills != nil {
		if e := CheckNativeCallSpillMarkers(result, *opt.NativeCallSpills); e != nil {
			return "", e
		}
	}
	if opt.Runtime == Z80RuntimeCPM {
		if opt.RuntimeStackBytes != 0 {
			result += cpmRuntimeGuardedTail(opt.RuntimeStackBytes)
			if len(cg.cpmGlobalStores) > 0 {
				seenBounds := map[string]bool{}
				boundsLines := []string{}
				for inst, global := range cg.cpmGlobalStores {
					width := ByteWidth(inst.Ty)
					name := cpmGlobalBoundName(global, width)
					if !seenBounds[name] {
						boundsLines = append(boundsLines, fmt.Sprintf("\n%s EQU %s+%d\n", name, sanitizeIdent(global.Name), ByteWidth(global.Ty)-width))
						seenBounds[name] = true
					}
				}
				sort.Strings(boundsLines)
				result += strings.Join(boundsLines, "")
				result += cpmMemoryFailure
			}
			result = coalesceCPMStackGuards(result)
		} else {
			result += cpmRuntimeTail
		}
		adapters := map[string][]string{}
		for _, f := range m.Funcs {
			if body := cpmTUIAdapter(f, ar); body != nil {
				adapters[f.Name] = body
			}
			if body := cpmPascalOutputAdapter(f, ar); body != nil {
				adapters[f.Name] = body
			}
			if cpmSourceBDOS2(f, ar) {
				adapters[f.Name] = []string{"LDE,A", "LDC,2", "CALL5", "RET"}
			}
		}
		if err := validateCPMRuntimeAssemblyAdapters(result, opt.RuntimeStackBytes != 0, adapters); err != nil {
			return "", err
		}
	}
	if opt.CPMApplicationEntry {
		if cg.needsCPMApplicationFault {
			result += cpmApplicationFaultRuntime
		}
		result += cpmApplicationTail()
		if err := validateCPMApplicationImage(result, target.CPU == "z80n"); err != nil {
			return "", err
		}
	}
	if opt.Runtime == Z80RuntimeAgonZ80 {
		result += agonZ80Tail(opt.RuntimeStackBytes)
		var frontendErr error
		result, frontendErr = addAgonFrontendRuntime(result, m)
		if frontendErr != nil {
			return "", frontendErr
		}
		if err := validateAgonZ80Image(result); err != nil {
			return "", err
		}
	}
	if opt.ZXApplicationEntry {
		result += zxApplicationTail
		if err := validateZXApplicationImage(result, target.CPU == "z80n"); err != nil {
			return "", err
		}
	}
	return result, nil
}

// validationCache memoises z80validate.Validate by the SHA-256 of the text.
// Callers only read the returned errors. It is safe for concurrent use and
// starts afresh once it holds validationCacheLimit texts.
type validationCache struct {
	mu sync.Mutex
	m  map[[sha256.Size]byte][]z80validate.Error
}

const validationCacheLimit = 1 << 16

// sharedValidation serves every Z80Codegen call of the process.
var sharedValidation = &validationCache{}

// validate is z80validate.Validate(asm); a nil cache validates directly.
func (c *validationCache) validate(asm string, z80n bool) []z80validate.Error {
	if c == nil {
		return z80validate.ValidateCPU(asm, z80n)
	}
	key := sha256.Sum256([]byte(asm))
	if z80n {
		key[0] ^= 0xA5 // a Z80N text validates with another assembler mode
	}
	c.mu.Lock()
	errs, ok := c.m[key]
	c.mu.Unlock()
	if ok {
		return errs
	}
	errs = z80validate.ValidateCPU(asm, z80n)
	c.mu.Lock()
	if c.m == nil || len(c.m) >= validationCacheLimit {
		c.m = map[[sha256.Size]byte][]z80validate.Error{}
	}
	c.m[key] = errs
	c.mu.Unlock()
	return errs
}

// ── Internal codegen state ────────────────────────────────────────────────────

// wide24 reports eZ80 ADL mode (ADR 0054): its instruction semantics, text
// passes, storage rules and policies. Value widths are not decided here
// (repr, ptr24, address24) and neither is the register file (pairs24).
func (g *z80cg) wide24() bool { return g.target.Has(FeatWide24) }

// pairs24 reports a register file of 24-bit pairs: a copy between physical
// pairs, made where the emitter does not know which value it moves, keeps
// all 24 bits.
func (g *z80cg) pairs24() bool { return g.target != nil && g.target.PairBits > 16 }

// repr is the register representation of value r (ADR 0056 Stage C): the
// one the target lowering recorded (Func.Reprs), else the one its type
// gives.
func (g *z80cg) repr(r Reg) ValueRepr {
	if r == NoReg {
		return ReprNone
	}
	if g.fn != nil && g.fn.Reprs != nil {
		if rep, ok := g.fn.Reprs[r]; ok {
			return rep
		}
	}
	info, ok := g.regInfo[r]
	if !ok {
		return ReprNone
	}
	return g.target.ReprOf(info.Ty)
}

// reprOfTy is the register representation of a value of type ty.
func (g *z80cg) reprOfTy(ty Ty) ValueRepr { return g.target.ReprOf(ty) }

// ptr24 reports a 24-bit pointer value.
func (g *z80cg) ptr24(r Reg) bool { return g.repr(r) == ReprPtr24 }

// address24 reports a value that is a 24-bit address: a 24-bit pointer, or
// an aggregate (HIR lowers it to its address) on a 24-bit-pair target.
func (g *z80cg) address24(r Reg) bool {
	switch g.repr(r) {
	case ReprPtr24:
		return true
	case ReprAggr:
		return g.pairs24()
	}
	return false
}

// wordInWidePair reports a 16-bit integer type held in a wider pair, whose
// upper byte is then unspecified (ReprWord on a 24-bit-pair target).
func (g *z80cg) wordInWidePair(ty Ty) bool {
	return g.pairs24() && g.reprOfTy(ty) == ReprWord
}

// pointerBits is the target's pointer width (16 when no target is set).
func (g *z80cg) pointerBits() int {
	if g.target == nil {
		return 16
	}
	return g.target.PointerBits
}

// pairBytes is the width of a register pair, and so of a pair-width home or
// a LD rr,nn immediate (2 when no target is set).
func (g *z80cg) pairBytes() int {
	if g.target == nil {
		return 2
	}
	return g.target.PairBits / 8
}

type z80cg struct {
	// target is the processor description (ADR 0056); never nil.
	target *Target
	// adlWide: sanitized names of the scalar 16-bit globals emitted as
	// three-byte cells in ADL (adlWideCell), built on first use.
	adlWide map[string]bool
	// addrMode is set while an instruction that computes an address (a
	// pointer-typed value, or the address of a load/store) is emitted. Only
	// then does ADL word arithmetic stay 24-bit; otherwise it is 16-bit
	// (adlShortWordArith).
	addrMode        bool
	needsADLScratch bool           // emit __adl_scratch (ADL pointer-to-wide conversions)
	adlNoWrap       map[*Inst]bool // ADL: word increments that cannot carry out of bit 15
	adlCurInst      *Inst          // ADL: the instruction being emitted
	// foreignHomes caches the spill-home widths of every function (ADL).
	foreignHomes                          map[string]int
	functionOptions                       Z80FunctionOptions
	optimizeForSize                       bool
	inlineAsm                             map[string][]string
	cpmGlobalStores                       map[*Inst]*Global
	calledMain                            bool
	cpmApplicationEntry                   bool
	needsCPMApplicationFault              bool
	runtime                               Z80Runtime
	runtimeStackBytes                     int
	unsignedPairComparePolicy             UnsignedPairComparePolicy
	nativeCallFrameSink                   *[]NativeCallFrameSnapshot
	nativeCallSpillSink                   *[]NativeCallSpillSnapshot
	reentry                               map[*Func]*reentryInfo // module call-graph reachability (calleeMayReenter)
	nativeCallSpillActive                 *NativeCallSpillSnapshot
	nativeCallFrameActive                 *NativeCallFrameSnapshot
	nativeMemoryOrigins                   map[*Inst]GlobalMemoryOrigin
	nativeMemorySink                      *[]NativeMemoryAccess
	nativeAccessCount                     map[*Inst]int
	nativeFunctionIndex, nativeBlockIndex int
	nativeSpillCount                      int
	nativeOrphanLabels                    map[string]string
	err                                   error // first emission error, returned by Z80Codegen
	localFrameDepth                       map[string]int
	hasLocalFrame                         bool
	ar                                    *AllocResult
	sb                                    *strings.Builder
	mod                                   *Module                    // parent module (for callee contract lookup at call sites)
	fn                                    *Func                      // current function
	blockIdx                              int                        // index of current block in fn.Blocks (for fall-through)
	cmpBranchCC                           map[Reg]string             // branch-only word predicates
	cmpSwapped                            map[Reg]bool               // dst reg → operands were swapped in genCmp
	cmpAndZero                            map[Reg]bool               // dst reg → comparison used AND A (rhs=0), use NZ/Z not NC/C
	cmpNeedsTwo                           map[Reg]bool               // dst reg → CmpGt/CmpLe with lhs in A, needs two-JP in BrIf
	callFlags                             map[Reg]CmpCond            // dst reg of OpCall → FlagCond when callee returns ClassFlag
	clobberCache                          map[string]map[string]bool // func name → set of clobbered phys reg names
	legacyLeafClobbers                    bool                       // --no-exact-clobbers: keep the conservative header
	constVals                             map[Reg]int64              // virtual reg → compile-time constant value (for peepholes)
	blockParamRegs                        map[Reg]bool               // regs that are block parameters (loop-variant, not const)
	deadConsts                            map[Reg]bool               // OpConst dsts whose LD is suppressed by DSE
	needsCallStack                        bool                       // stack target trampoline, preserving all primary argument registers
	needsCallIX                           bool                       // emit __call_ix trampoline (JP (IX)) at end of module
	needsMul8                             bool                       // emit __mul8 runtime (A*B→A) at end of module
	needsQuarterSquare                    bool                       // emit __qsq quarter-square table at end of module
	needsRotate                           bool                       // emit __rotate RLCA sled (multi-entry barrel shifter)
	mulLoopBlocks                         map[string]bool            // blocks inside a natural loop, for the quarter-square gate
	mulLoopFn                             *Func                      // function the mulLoopBlocks cache belongs to
	tsmcPairs                             []tsmcSpillPair            // TSMC spill-reload pairs for current function
	curInstIdx                            int                        // current instruction index within block (for TSMC matching)

	// holdsPhys is a bidirectional alias map for local copy-propagation within a
	// basic block.  holdsPhys[r] = s means physical register r currently holds the
	// same value as s (and holdsPhys[s] = r by symmetry).  Used to eliminate
	// redundant LD instructions: if A ≡ D, we skip "LD A, D" before an ALU op.
	// The map is cleared at every block boundary and at any CALL.
	holdsPhys map[string]string

	// physOverride tracks dynamic relocation of virtual registers that happened
	// as a side-effect of call-argument setup (emitCallArgs parallel copies).
	// physOverride[r] = "B" means virtual register r is now in physical "B",
	// overriding the static allocator assignment g.ar.Loc(r).Name.
	// Cleared at every CALL (the call clobbers volatile state).
	physOverride map[Reg]string
	regInfo      map[Reg]RegInfo

	// spillWidths caches the declared byte width (z80SpillBytes) of every
	// vreg spill label in the current function. Slot homes are sized from the
	// same map, so a width-sensitive emitter can check that its access stays
	// inside the slot it reads or writes.
	spillWidths map[string]int

	// liveness gives cross-block live-out sets so that block-local
	// physOverride relocations can be undone for values a successor reads.
	liveness *LivenessResult

	// useCounts caches countRegUses(fn) for the duration of one genFunc call
	// (see fnUseCounts). useCountsOn is set only inside genFunc; while it is
	// set, fnLiveness also shares liveness instead of recomputing it.
	useCounts   map[Reg]int
	useCountsOn bool

	// trampolines: small glue blocks emitted after main function body that
	// perform block-argument parallel copies then jump to the real target.
	// Needed for BrIf edges where the non-fall-through path requires copies.
	trampolines []trampolineBlock
	trampIdx    int

	// Page-aligned LUT optimisation (21T vs 39T).
	// Pre-scanned per block; cleared at each new block.
	//
	// lutLoadPat: Load dst → pattern descriptor for page-aligned table accesses.
	//   When set, emit LD HL,sym + LD L,src8 + LD A,(HL) instead of the
	//   general Ext+PtrAdd+Load sequence.
	// lutSkip: virtual regs whose emit is merged into the Load instruction above.
	//   Affected: Ext(idx16), AddrOf(base), PtrAdd(ptr).
	lutLoadPat map[Reg]lutLoadPat
	lutSkip    map[Reg]bool

	// Global struct field direct-addressing optimisation.
	// Pre-scanned per block; cleared at each new block.
	//
	// globalFieldLoad[loadDst]  → info for emitting LD A,(sym__field) / LD (sym__field),A
	// globalFieldStore[addrReg] → info for emitting LD (sym__field),val
	// globalFieldSkip[r]        → these intermediate regs are no-ops in genInst
	//   Affected: AddrOf(base), Field(fptr), and (for stores) the store's addrReg.
	globalFieldLoad  map[Reg]globalFieldInfo
	globalFieldStore map[Reg]globalFieldInfo
	globalFieldAddr  map[Reg]globalFieldInfo // literal global displacement into a pair
	globalFieldSkip  map[Reg]bool

	// bitStorePat maps the stored value reg of a Store to a fused u8/u16 bit-update
	// on the same memory cell.
	// bitStoreSkip suppresses the intermediate Load / And / Or regs merged into that Store.
	bitStorePat  map[Reg]bitStorePat
	bitStoreSkip map[Reg]bool

	// bitCmpPat maps a cmp result reg to a fused u8/u16 bit-test feeding Z/NZ.
	// bitCmpSkip suppresses intermediate Load / Shr / And regs merged into that cmp.
	// carryFrom names the exact shift whose discarded bit currently occupies C.
	// Every emitted carry writer (including AF restores) invalidates it.
	carryFrom *Inst
	// carryShadow is carryFrom while an odd number of EX AF, AF' has parked
	// that F in F'. The matching EX AF, AF' brings the same flags back, so a
	// save/restore through A' between a shift and its fused branch keeps C.
	carryShadow *Inst
	// zeroFrom names the byte ALU instruction whose result Z currently
	// describes (publishZeroResult); zeroBuf is the buffer it was emitted
	// to and zeroCopy its copy to its home there (zero_result_flags.go).
	zeroFrom           *Inst
	zeroBuf            *strings.Builder
	zeroCopy           zeroResultCopy
	shiftCarryInst     *Inst
	shiftCarryCmp      *Inst
	shiftCarryDeferred bool
	// bitAccumAt/bitAccumSkip: fused "count += v & 1; v >>= 1" steps.
	bitAccumAt   map[*Inst]bitAccum
	bitAccumSkip map[*Inst]bool
	// addCarryInst/addCarryCmp: a u16 add whose unsigned overflow is tested by
	// the block's branch-only cmp; see scanAddCarryPattern.
	addCarryInst *Inst
	// carryIncSkip: a word add of a carry predicate emitted by tryCarryInc
	// at the predicate's extension (JR NC / INC rr).
	carryIncSkip map[*Inst]bool
	addCarryCmp  *Inst
	bitCmpPat    map[Reg]bitCmpPat
	bitCmpSkip   map[Reg]bool

	// globalU16StoreSym[addrReg] = sym: addrReg holds the address of a u16 global.
	// Enables emitting LD (sym), HL (16T, no A clobber) instead of the
	// byte-by-byte DE-based sequence (LD A,lo; LD (DE),A; INC DE; LD A,hi; LD (DE),A; DEC DE).
	globalU16StoreSym map[Reg]string
	// callAddrArgs[r] = sym: r is an address constant a call loads straight
	// into its parameter register (call_address_args.go).
	callAddrArgs map[Reg]string
	// callPinnedConsts[r] = v: r is a byte constant a call loads straight
	// into a pinned parameter register (callArgumentPinnedConstants).
	callPinnedConsts map[Reg]int64

	// globalU16LoadSym[addrReg] = sym: addrReg holds the address of a u16 global load.
	// Enables emitting LD HL, (sym) (20T, no A clobber) instead of the
	// byte-by-byte sequence LD A,(HL)/INC HL/LD H,(HL)/LD L,A that uses A as scratch.
	globalU16LoadSym map[Reg]string

	// lastFlagsLhs / lastFlagsRhs track the effective operands of the most recent
	// flags-setting instruction (SUB / CP / AND A) within the current block.
	// Empty strings mean "unknown / not tracked".
	// Used by genCmp to suppress a redundant CP when SUB already set the same flags.
	lastFlagsLhs string // physical location of the lhs (always A at time of emission)
	lastFlagsRhs string // physical location or immediate string of the rhs
	// lastFlagsSub is the byte subtraction that set lastFlagsLhs/Rhs. Locations
	// name registers, not values: a register can be reloaded between the SUB
	// and a compare, so the fusion also requires the compare to read the same
	// operand values (see subFlagsDescribeCmp).
	lastFlagsSub *Inst

	// curBlock is the block currently being code-generated.
	// Set at the start of genBlock; used by materializePendingFlag for forward scans.
	curBlock *Block

	// pendingFlagReg is the ClassFlag virtual register produced by the most
	// recent genCmp that has not yet been consumed (by OR/AND/brif).
	// Before any new CP that would clobber F, materializePendingFlag() checks
	// whether this register is still live and, if so, emits SBC A,A; LD D,A
	// so the value survives in "D" (via physOverride).
	pendingFlagReg Reg

	// edgeAccFree is set by a terminator, for exactly one emitParallelCopy
	// call, when no value read after that copy lives in physical A outside the
	// copy list (see accDeadOutside). emitParallelCopy clears it on entry.
	edgeAccFree bool

	// pendingAccReg is a ClassAcc virtual register currently in A that may be
	// clobbered by an upcoming "LD A, imm" in a subsequent genCmp.
	// When genCmp is about to emit "LD A, imm", if pendingAccReg is still live
	// downstream, it emits LD D,A and reroutes pendingAccReg to "D".
	widenedByteAdds map[*Inst]bool // adjacent ext/add pairs emitted at the extension
	fusedExt        map[Reg]string // suppressed zero-extensions → source byte location
	ptrAddFolds     map[*Inst]ptrAddFold
	ptrAddFoldedAdd map[*Inst]bool // adds emitted by their ptr_add (ptrAddConstantFolds)
	pendingAccReg   Reg
	// accTransitFree is set by a caller that has itself proved A free (or
	// saved it) for exactly one move: emitLD8 may then stage a spill byte in
	// A instead of the shadow A.
	accTransitFree bool

	// ptrAddPushHL: set by scanPtrAddBase when a ptr_add's base is in HL and
	// the base virtual is live after the instruction (needs to survive across
	// the loop body). The value is the ptr_add result virtual (Dst).
	// OpPtrAdd emits PUSH HL before ADD HL,rr; OpLoad emits POP HL after
	// the load to restore the saved base ptr.
	ptrAddPushHL Reg

	// tailCallInst: set by genBlock when the last instruction of a block is an
	// OpCall whose result feeds directly into TermRet (tail call pattern).
	// genCall emits JP instead of CALL; genTerm skips RET when this is set.
	tailCallInst *Inst

	// smcPatchers: synthesised patcher functions for @smc parameters.
	// Populated during OpPatchSlot codegen when inst.Sym != "".
	// Flushed after each function body is emitted.
	smcPatchers []smcPatcherInfo

	// T-state annotation (enabled via Z80CodegenOptions.AnnotateTStates).
	// annotateT: emit "; NNT" / "; NT/MT" trailing comments on instruction lines.
	// blockT:    accumulated T-states for the current block (reset at block entry).
	// fnWorstT:  worst-case T-state sum across all blocks in the current function.
	annotateT bool
	blockT    int
	fnWorstT  int

	// Loop rotation (z80codegen_looprot.go): off switch and the dominator
	// sets of domFn, computed on the first back-edge query in a function.
	disableLoopRotation bool
	domFn               *Func
	dom                 map[string]map[string]bool

	// assertSandbox: Z80CodegenOptions.AssertSandbox (RunAssertsZ80 builds).
	// Unknown-callee results are picked up from the convention register.
	assertSandbox bool
}

func (g *z80cg) emit(s string) {
	// Validate compiler-generated operands only. User assembly uses emitInlineAsm.
	// F is an allocator sentinel, except in the legal undocumented IN F,(C).
	// Inspect bare operands only: AF, labels, data and comments are legal.
	for _, line := range strings.Split(s, "\n") {
		code, _, _ := strings.Cut(line, ";")
		fields := strings.Fields(code)
		if len(fields) > 0 && strings.HasSuffix(fields[0], ":") {
			code = strings.TrimPrefix(strings.TrimSpace(code), fields[0])
			fields = strings.Fields(code)
		}
		if len(fields) < 2 {
			continue
		}
		switch strings.ToUpper(fields[0]) {
		case "DB", "DW", "DEFB", "DEFW", "DS", "DEFS", "JP", "JR", "CALL", "DJNZ":
			continue // data and branch targets may name a symbol F
		}
		_, operands, _ := strings.Cut(strings.TrimSpace(code), fields[0])
		parts := strings.Split(operands, ",")
		if strings.EqualFold(fields[0], "IN") && len(parts) == 2 &&
			strings.EqualFold(strings.TrimSpace(parts[0]), "F") &&
			strings.EqualFold(strings.TrimSpace(parts[1]), "(C)") {
			continue
		}
		for index, operand := range parts {
			if strings.EqualFold(strings.TrimSpace(operand), "F") {
				if strings.EqualFold(fields[0], "LD") && index == 1 {
					switch strings.ToUpper(strings.TrimSpace(parts[0])) {
					case "BC", "DE", "HL", "IX", "IY", "SP":
						continue // a 16-bit immediate may address a symbol named F
					}
				}
				if g.err == nil {
					g.err = fmt.Errorf("z80 codegen: flag location F used as byte operand: %s", strings.TrimSpace(line))
				}
				return
			}
		}
	}
	g.emitInlineAsm(s)
}

// emitInlineAsm preserves common emission hooks without interpreting user
// operands as allocator locations. Compiler-generated text must go through emit.
func (g *z80cg) emitInlineAsm(s string) {
	// Invalidate at the common emission boundary: raw loads, POP and EX
	// must obey the same alias rules as the higher-level move helpers.
	for _, line := range strings.Split(s, "\n") {
		e := z80effects.Instruction(line)
		if !e.Known {
			clear(g.holdsPhys)
			continue
		}
		for r := range g.holdsPhys {
			if z80effects.Register(r)&e.Writes != 0 {
				g.invalidate(r)
			}
		}
	}
	if g.zeroFrom != nil {
		for _, line := range strings.Split(s, "\n") {
			if zeroFlagsWithdrawnBy(line) {
				g.withdrawZeroFlags()
				break
			}
		}
	}
	if g.carryFrom != nil || g.carryShadow != nil {
		for _, line := range strings.Split(s, "\n") {
			e := z80effects.Instruction(line)
			if isExAFAlt(line) {
				g.carryFrom, g.carryShadow = g.carryShadow, g.carryFrom
				continue
			}
			if !e.Known {
				g.carryFrom, g.carryShadow = nil, nil
				break
			}
			if e.FlagsWrite&1 != 0 {
				g.carryFrom = nil
			}
		}
	}
	if g.runtimeStackBytes != 0 {
		fields := strings.Fields(s)
		if len(fields) > 0 && (fields[0] == "PUSH" || fields[0] == "CALL" || fields[0] == "DEC" && len(fields) > 1 && fields[1] == "SP") {
			if g.runtime == Z80RuntimeAgonZ80 {
				g.sb.WriteString("    CALL __agon_stack_check\n")
			} else {
				g.sb.WriteString("    CALL __cpm_stack_check\n")
			}
		}
	}
	s = g.annotateNativeCallFrame(s)
	s = g.annotateNativeCallSpill(s)
	if g.annotateT && strings.HasPrefix(s, "    ") && !strings.HasPrefix(s, "    ;") {
		ts, tsAlt := z80TStates(s)
		if ts > 0 {
			g.blockT += ts
			if tsAlt > 0 {
				s = fmt.Sprintf("%-40s; %dT/%dT", s, ts, tsAlt)
			} else {
				s = fmt.Sprintf("%-40s; %dT", s, ts)
			}
		}
	}
	if g.wide24() {
		if !g.addrMode {
			s = adlShortWordArith(s)
		}
		s = adlDropSelfLoads(s)
		if strings.TrimSpace(s) == "" {
			return
		}
		s = g.adlMarkNoWrap(s)
	}
	g.sb.WriteString(s)
	g.sb.WriteByte('\n')
}
func (g *z80cg) emitf(f string, args ...any) { g.emit(fmt.Sprintf(f, args...)) }
func (g *z80cg) comment(s string)            { g.emitf("    ; %s", s) }

// ── Function ──────────────────────────────────────────────────────────────────

// computeDeadConsts returns the set of OpConst dsts whose LD can be suppressed
// because every use of the constant is already handled by a codegen peephole:
//
//   - OpCmp with Src[1] being the const → CP imm8 fires (no register needed).
//   - OpAdd/OpSub with a small constant RHS → INC/DEC fires for words with
//     unobserved flags, or byte steps with unobserved flags (no register needed).
//
// Classify each operand occurrence by position: Src[0] still needs a register
// even when it names the same constant as the foldable Src[1]. Other immediate
// RHS paths (bitwise, division, store, multiply and shifts) are checked below.
// Constants with zero uses are also suppressed.
func computeDeadConsts(f *Func, ar *AllocResult) map[Reg]bool {
	return deadConstsWith(f, ar, typeWidth)
}

// deadConstsWith is computeDeadConsts with the width test of its folding
// rules given: the allocator tests type widths (typeWidth: a 24-bit pointer
// type is 24) and the emitter its own width classes (regWidth: every pointer
// is one pair), which is what it has always seen (until ADR 0056 Stage C
// part 2 the emitter's pointer types were relabelled 16-bit).
func deadConstsWith(f *Func, ar *AllocResult, width func(Ty) int) map[Reg]bool {
	// Collect all OpConst dsts and their immediate values.
	constVal := make(map[Reg]int64)
	for _, b := range f.Blocks {
		for _, inst := range b.Insts {
			if inst.Op == OpConst {
				constVal[inst.Dst] = inst.Imm
			}
		}
	}
	if len(constVal) == 0 {
		// Without value constants only the direct-store addresses (which need
		// no constant table) can be dead here.
		dead := directStoreAddressConstants(f, ar, width)
		for r := range callArgumentAddressConstantsWith(f, ar, width) {
			if dead == nil {
				dead = map[Reg]bool{}
			}
			dead[r] = true
		}
		return dead
	}

	physName := func(r Reg) string {
		if loc, ok := ar.Locs[r]; ok {
			return loc.Name
		}
		return ""
	}
	// Operand widths decide which cmp paths can fold; genCmp derives them from
	// SrcTy when present and from the operand types otherwise.
	regInfo := collectRegInfo(f)

	blockParam := make(map[Reg]bool)
	for _, b := range f.Blocks {
		for _, p := range b.Params {
			blockParam[p.Dst] = true
		}
	}
	totalUses := make(map[Reg]int)
	foldedUses := make(map[Reg]int)
	// A constant offset folded into a ptr_add's symbol immediate is not read
	// either (ptrAddConstantFolds): its add emits nothing.
	ptrAddFoldK := map[*Inst]Reg{}
	for _, fold := range ptrAddConstantFolds(f, constVal) {
		ptrAddFoldK[fold.add] = fold.k
	}

	for _, b := range f.Blocks {
		for _, inst := range b.Insts {
			// Call/CallIndirect args live in inst.Args, not inst.Src — count them
			// as non-peephole uses so their LD is not suppressed.
			for _, src := range inst.Args {
				if _, isConst := constVal[src]; isConst {
					totalUses[src]++
					// call args are never peephole-foldable
				}
			}
			// Inline-asm inputs live in inst.Asm.Ins, which Inst.Uses() reads but
			// the Src/Args walk above does not. The template reads the allocated
			// physical register directly, so such a use is never immediate-served
			// and its LD must not be suppressed.
			if inst.Asm != nil {
				for _, src := range inst.Asm.Ins {
					if _, isConst := constVal[src]; isConst {
						totalUses[src]++
					}
				}
			}
			for operand, src := range inst.Src {
				cv, isConst := constVal[src]
				if !isConst {
					continue
				}
				totalUses[src]++
				if k, ok := ptrAddFoldK[inst]; ok && k == src {
					foldedUses[src]++
					continue
				}
				switch inst.Op {
				case OpCmp:
					// Word zero tests do not read the RHS allocation. Require the
					// same pair/consumer shape as genCmp16 before eliding LD.
					// SrcTy is only set for signed compares, so an unsigned
					// eq/ne against 0 is recognised through the operand's own
					// type — exactly what genCmp derives wordOperand from.
					lhs := physName(inst.Src[0])
					if operand == 1 && cv == 0 && cmpOperandIsWord(regInfo, inst, width) &&
						(isPairReg(lhs) || isIXY(lhs)) &&
						(inst.Cond == CmpEq || inst.Cond == CmpNe ||
							isSignedOrdering(inst) && comparisonBranchOnly(f, b, inst)) {
						foldedUses[src]++
						break
					}
					// CP imm8: fires when rhs (Src[1]) is a known constant
					// that fits in 8 bits. 16-bit cmp uses SBC HL,DE — rhs
					// must be in a register and cannot be folded.
					// Note: inst.Ty is bool (the result), so check the constant
					// value and its allocation to determine operand width.
					// The other operand must be a byte too (byteComparison):
					// a u16 compared with a byte constant takes genCmp16.
					if operand == 1 && cv >= 0 && cv <= 0xFF && byteComparison(inst, regInfo, constVal, width) {
						// Also verify lhs is in an 8-bit register (not a pair).
						lhsLoc := physName(inst.Src[0])
						if lhsLoc == "A" || lhsLoc == "B" || lhsLoc == "C" ||
							lhsLoc == "D" || lhsLoc == "E" || lhsLoc == "H" || lhsLoc == "L" ||
							lhsLoc == "IXH" || lhsLoc == "IXL" || lhsLoc == "IYH" || lhsLoc == "IYL" {
							foldedUses[src]++
						}
					}
				case OpAdd, OpSub:
					if operand == 1 && width(inst.Ty) == 16 && smallWordStep(cv) &&
						wordMaskFlagsUnobserved(f, inst.Dst) {
						foldedUses[src]++
						break
					}
					// Every 8-bit ADD/SUB whose RHS is in g.constVals is emitted
					// as INC/DEC (small steps) or ADD A,n / SUB n (genBinOp); no
					// byte path reads the constant's home. A constant merged
					// with a block parameter is not in g.constVals (BUG-014), so
					// its home is read and its load must stay.
					if operand == 1 && (width(inst.Ty) == 8 && !blockParam[src] ||
						byteSmallStep(f, inst, cv, physName(inst.Src[0]), physName(inst.Dst))) {
						foldedUses[src]++
					}
				case OpDiv, OpSDiv, OpMod, OpSMod:
					signed := inst.Op == OpSDiv || inst.Op == OpSMod
					if operand == 1 && cv > 0 && cv&(cv-1) == 0 && width(inst.Ty) <= 16 && (!signed || cv < int64(1)<<(width(inst.Ty)-1)) {
						foldedUses[src]++
					}
				case OpAnd, OpOr, OpXor:
					// The 8/16-bit paths emit immediate bytes; wider paths read registers.
					if operand == 1 && width(inst.Ty) <= 16 {
						foldedUses[src]++
					}
				case OpStore:
					// LD (HL),n / LD (IX+d),n — 8-bit stores can take an immediate
					// operand directly; no register needed for the value.
					if operand == 1 && width(inst.Ty) <= 8 {
						foldedUses[src]++
					}
				case OpMul:
					// genMul folds constant Src[1] into shift sequences.
					if operand == 1 {
						foldedUses[src]++
					}
				case OpShl, OpShr, OpSar:
					// genShift/genShift32 consume the constant count directly
					// when emitting the repeated single-bit shifts.
					if operand == 1 {
						foldedUses[src]++
					}
				case OpPtrAdd:
					// tryPtrAddSmallConst: a base advanced in its own pair by
					// 1..3 is INC rr, which reads no home of the offset.
					_, constBase := constVal[inst.Src[0]]
					adl := f.mod != nil && f.mod.PointerBits > 16
					if dst := physName(inst.Dst); adl && operand == 1 && cv >= 1 && cv <= 3 && !constBase &&
						isPairReg(dst) && physName(inst.Src[0]) == dst {
						foldedUses[src]++
					}
				}
			}
		}
		// Block args in terminators (TermJmp.Args, TermBrIf.*Args, TermRet.Vals)
		// are general uses — they cannot be peephole-folded.
		if b.Term != nil {
			for _, src := range b.Term.termUses() {
				if _, isConst := constVal[src]; isConst {
					totalUses[src]++
					// no foldedUses increment — terminators are never peephole-dead
				}
			}
			// A flag return sets the flags of a returned constant with
			// XOR A / OR 1 / SCF / OR A; it reads no home.
			var returned []Reg
			switch t := b.Term.(type) {
			case *TermRet:
				returned = t.Vals
			case *TermCondRet:
				returned = t.Vals
			}
			if flagReturn(f) {
				for _, v := range returned {
					if _, ok := flagReturnConst(f, v); ok {
						foldedUses[v]++
					}
				}
			}
		}
	}

	dead := make(map[Reg]bool)
	for r := range constVal {
		total := totalUses[r]
		if total == 0 || total == foldedUses[r] {
			dead[r] = true
		}
	}
	for r := range deadAddressConstants(f) {
		dead[r] = true
	}
	for r := range directStoreAddressConstants(f, ar, width) {
		dead[r] = true
	}
	for r := range callArgumentAddressConstantsWith(f, ar, width) {
		dead[r] = true
	}
	for r := range callArgumentPinnedConstants(f, ar) {
		dead[r] = true
	}
	return dead
}

// cmpOperandIsWord reports whether an OpCmp's operands are 16-bit, mirroring
// the wordOperand derivation in genCmp: an explicit SrcTy wins, otherwise the
// operand vregs' own types decide (constants are skipped there and here).
func cmpOperandIsWord(info map[Reg]RegInfo, inst *Inst, width func(Ty) int) bool {
	if inst.SrcTy != nil {
		return width(inst.SrcTy) == 16
	}
	for _, r := range inst.Src {
		if ri, ok := info[r]; ok && ri.Ty != nil && width(ri.Ty) > 8 {
			return true
		}
	}
	return false
}

func (g *z80cg) genFunc(f *Func) {
	if f.Attrs.IsExtern && g.runtime != Z80RuntimeCPM {
		locs, e := Z80ExternParamLocations(f)
		if e != nil {
			g.err = e
			return
		}
		g.emit(sanitizeIdent(f.Name) + ":")
		for _, p := range f.Contract.Params {
			if locs[p.Reg].Kind == LocMem {
				g.emitf("%s: DS %d", locs[p.Reg].Name, ByteWidth(p.Ty))
			}
		}
		// Deliberately no stub body: externs are provided by the platform,
		// host, or a later link step, and a silent zero-return stub would
		// change real programs. The assert sandbox (RunAssertsZ80) appends
		// its own stubs for undefined call targets when executing asserts.
		return
	}
	var frameErr error
	g.localFrameDepth, g.hasLocalFrame, frameErr = nativeAllocaDepths(f)
	if frameErr != nil {
		g.err = frameErr
		return
	}
	g.fn = f
	g.liveness = nil
	g.setFnCaches(true)
	defer g.setFnCaches(false)
	g.regInfo = collectRegInfo(f)
	g.spillWidths = make(map[string]int, len(g.regInfo))
	for r, info := range g.regInfo {
		g.spillWidths[g.spillLabel(r)] = g.spillBytes(info.Ty)
	}
	g.cmpSwapped = make(map[Reg]bool)
	g.cmpBranchCC = make(map[Reg]string)
	g.bitAccumAt = make(map[*Inst]bitAccum)
	g.bitAccumSkip = make(map[*Inst]bool)
	g.cmpAndZero = make(map[Reg]bool)
	g.cmpNeedsTwo = make(map[Reg]bool)
	g.callFlags = make(map[Reg]CmpCond)
	g.constVals = make(map[Reg]int64)
	g.fusedExt = make(map[Reg]string)
	// Build set of block-parameter registers: their values change per iteration
	// (even if PreallocCoalesce merged an OpConst into the same Reg). Excluding
	// them from constVals prevents the codegen from treating loop counters as
	// compile-time constants (BUG-014: ADD A, 0 instead of ADD A, D).
	g.blockParamRegs = make(map[Reg]bool)
	for _, b := range f.Blocks {
		for _, p := range b.Params {
			g.blockParamRegs[p.Dst] = true
		}
	}
	g.deadConsts = deadConstsWith(f, g.ar, regWidth)
	if g.wide24() {
		g.adlNoWrap = adlNoWrapIncrements(f)
	}
	g.callAddrArgs = callArgumentAddressConstantsWith(f, g.ar, regWidth)
	g.callPinnedConsts = callArgumentPinnedConstants(f, g.ar)
	g.ptrAddFolds = ptrAddConstantFolds(f, functionConstants(f))
	g.ptrAddFoldedAdd = make(map[*Inst]bool, len(g.ptrAddFolds))
	for _, fold := range g.ptrAddFolds {
		g.ptrAddFoldedAdd[fold.add] = true
	}
	// TSMC spill: scan for spill-reload pairs in non-recursive functions.
	g.tsmcPairs = nil
	// TSMC tunnels are off in ADL (ADR 0054 §4).
	if !isRecursive(f) && g.runtime != Z80RuntimeCPM && !g.wide24() {
		g.tsmcPairs = scanTSMCSpillPairs(f, g.ar)
	}
	g.holdsPhys = make(map[string]string)
	g.physOverride = make(map[Reg]string)
	g.liveness = ComputeLiveness(f)
	g.trampolines = g.trampolines[:0]
	g.trampIdx = 0
	g.smcPatchers = g.smcPatchers[:0]
	g.lutLoadPat = make(map[Reg]lutLoadPat)
	g.lutSkip = make(map[Reg]bool)
	g.globalFieldLoad = make(map[Reg]globalFieldInfo)
	g.globalFieldStore = make(map[Reg]globalFieldInfo)
	g.globalFieldAddr = make(map[Reg]globalFieldInfo)
	g.globalFieldSkip = make(map[Reg]bool)
	g.bitStorePat = make(map[Reg]bitStorePat)
	g.bitStoreSkip = make(map[Reg]bool)
	g.bitCmpPat = make(map[Reg]bitCmpPat)
	g.bitCmpSkip = make(map[Reg]bool)
	g.globalU16StoreSym = make(map[Reg]string)
	g.globalU16LoadSym = make(map[Reg]string)
	g.fnWorstT = 0

	label := sanitizeIdent(f.Name)
	annotation := funcAnnotation(f, g.ar)
	if exact, ok := g.clobberCache[f.Name]; ok && !g.legacyLeafClobbers {
		// Declare the proven set, so mzd --verify-abi checks it independently.
		annotation, _, _ = strings.Cut(annotation, " ; clobbers: ")
		annotation += " ; clobbers: " + strings.Join(clobberNames(exact), ", ")
	}
	g.emitf("; %s", annotation)
	g.emitf("%s:", label)
	if g.runtime == Z80RuntimeCPM && f.Attrs.IsExtern {
		if f.Name == "peek" {
			g.emit("    LD A, (HL)")
		} else {
			g.emit("    LD (HL), C")
		}
		g.emit("    RET")
		return
	}

	if f.Attrs.FixedIndirectABI {
		g.curBlock = f.Entry()
		g.pendingAccReg = NoReg
		g.pendingFlagReg = NoReg
		// The public indirect ABI is canonical; allocation may place a
		// long-lived incoming pointer in a named spill slot. Bridge exactly
		// once before body code clobbers the incoming physical registers.
		var copies []parallelCopy
		used := map[Reg]bool{}
		for _, block := range f.Blocks {
			for _, inst := range block.Insts {
				for _, r := range inst.Uses() {
					used[r] = true
				}
			}
			if block.Term != nil {
				for _, r := range block.Term.termUses() {
					used[r] = true
				}
			}
		}
		for _, p := range f.Contract.Params {
			if !used[p.Reg] {
				continue
			}
			copies = append(copies, parallelCopy{srcName: canonicalReturnLoc(p.Class, p.Ty), dstName: g.loc(p.Reg), ty: p.Ty})
		}
		g.emitParallelCopy(copies)
	}
	for i, b := range f.Blocks {
		g.blockIdx = i
		g.nativeBlockIndex = i
		g.genBlock(f, b)
	}

	// Emit trampoline blocks: small copy+JR stubs for BrIf edges with block args.
	// MZA auto-promotes JR→JP if the target is beyond ±127 bytes.
	for _, tramp := range g.trampolines {
		g.emitf("%s:", tramp.label)
		g.emitParallelCopy(tramp.copies)
		if tramp.isRet {
			g.emitLocalFrameCleanup(tramp.frameBytes)
			g.emit("    RET")
		} else {
			g.emitf("    JRS %s", tramp.target)
		}
	}

	// Emit function-level T-state summary (worst-case block = deepest hot path).
	if g.annotateT && g.fnWorstT > 0 {
		g.emitf("; — %s worst-case block: %dT", label, g.fnWorstT)
	}

	// Emit synthesised @smc patcher functions for any named PatchSlots.
	// Each patcher: draw_player_set_r0(v: u16 in HL) → patches imm16 bytes in draw_player.
	for _, p := range g.smcPatchers {
		if setter := g.mod.FuncByName(SMCSetterName(p.sym)); setter != nil && setter.SMCSetterFor == p.sym {
			continue
		}
		// Derive patcher name: "funcName$paramName" → "funcName_set_paramName"
		patcherName := sanitizeIdent(SMCSetterName(p.sym))
		g.emitf("\n; synthesised @smc patcher — fun %s(v: u16 = HL)", patcherName)
		g.emitf("; patches imm16 at %s", p.eqLabel)
		g.emitf("%s:", patcherName)
		g.emitf("    LD A, L")
		g.emitf("    LD (%s), A", p.eqLabel)
		g.emitf("    LD A, H")
		g.emitf("    LD (%s+1), A", p.eqLabel)
		g.emitf("    RET")
	}

	// Redirect orphaned TSMC stores before collecting spill references: the
	// rewrite can introduce new spill slots that must also be defined.
	if g.nativeMemorySink != nil {
		if err := g.resolveNativeOrphanSpills(g.sb.String()); err != nil && g.err == nil {
			g.err = err
		}
	}
	fixOrphanedTSMCStores(g.sb, label)

	// Emit named spill data section — one label per spilled register.
	// DB for 8-bit, DW for 16-bit. Labels resolve forward references
	// from LD (label),A / LD A,(label) throughout the function.
	//
	// Two-pass approach:
	// 1. Emit from g.ar.Spilled for vregs in collectRegInfo (known width)
	// 2. Scan emitted asm for any _spill_ refs still missing a definition
	//    (catches vregs not in Spilled or filtered by TSMC/regInfo)
	regInfo := g.regInfo
	emittedSpills := make(map[string]bool)
	var spillCount int
	for _, r := range g.ar.Spilled {
		if _, ok := regInfo[r]; !ok {
			continue // vreg belongs to a different function
		}
		if g.isTSMCSpill(r) {
			continue // TSMC spill uses inline immediate, not data section
		}
		spillCount++
	}
	if spillCount > 0 {
		g.emitf("; — spill slots for %s (%d spills)", label, spillCount)
		for _, r := range g.ar.Spilled {
			if _, ok := regInfo[r]; !ok {
				continue
			}
			if g.isTSMCSpill(r) {
				continue
			}
			w := 1
			if info, ok := regInfo[r]; ok {
				w = g.spillBytes(info.Ty)
			}
			slabel := g.spillLabel(r)
			emittedSpills[slabel] = true
			switch w {
			case 1:
				g.emitf("%s: DB 0", slabel)
			case 2:
				g.emitf("%s: DW 0", slabel)
			case 3:
				g.emitf("%s: DB 0, 0, 0", slabel) // eZ80 24-bit
			default:
				g.emitf("%s: DB %s", slabel, strings.TrimSuffix(strings.Repeat("0, ", w), ", "))
			}
		}
	}

	// Pass 2: catch any _spill_ references in the emitted asm that were
	// not covered above (e.g. vregs missing from g.ar.Spilled due to
	// coalescing or TSMC filtering, but still referenced in codegen).
	funcAsm := g.sb.String()
	prefix := "_spill_" + label + "_r"
	var missingSpills []string
	for idx := 0; ; {
		pos := strings.Index(funcAsm[idx:], prefix)
		if pos < 0 {
			break
		}
		pos += idx
		// Extract full label: _spill_funcName_rNNN
		end := pos + len(prefix)
		for end < len(funcAsm) && funcAsm[end] >= '0' && funcAsm[end] <= '9' {
			end++
		}
		slabel := funcAsm[pos:end]
		if !emittedSpills[slabel] {
			emittedSpills[slabel] = true
			missingSpills = append(missingSpills, slabel)
		}
		idx = end
	}
	if len(missingSpills) > 0 {
		g.emitf("; — extra spill slots for %s (%d rescued)", label, len(missingSpills))
		for _, slabel := range missingSpills {
			// Preserve the full storage width, including main/shadow words.
			w := 2
			var r int
			if _, err := fmt.Sscanf(slabel[len(prefix):], "%d", &r); err == nil {
				if info, ok := regInfo[Reg(r)]; ok {
					w = g.spillBytes(info.Ty)
				}
			}
			g.emitf("%s: DB %s", slabel, strings.TrimSuffix(strings.Repeat("0, ", w), ", "))
		}
	}

}

// ── Block ─────────────────────────────────────────────────────────────────────

func (g *z80cg) genBlock(f *Func, b *Block) {
	if b.Label != "entry" {
		g.emitf(".%s_%s:", sanitizeIdent(f.Name), sanitizeIdent(b.Label))
	}
	g.blockT = 0 // reset per-block T-state accumulator
	g.enterBlockState(b)

	// Detect DJNZ peephole: DEC B + JP loop_head → DJNZ loop_body.
	peep := g.detectDJNZPeephole(f, b)

	// Detect tail call: last instruction is OpCall whose result feeds directly
	// into TermRet. genCall will emit JP instead of CALL; genTerm skips RET.
	g.tailCallInst = nil
	if len(b.Insts) > 0 && peep.bodyLbl == "" && !g.hasLocalFrame {
		last := b.Insts[len(b.Insts)-1]
		if len(last.StructReturnBuffers) == 0 && len(f.Contract.StructReturnBuffers) == 0 && last.Op == OpCall && !isIntrinsic(last.Sym) {
			if ret, ok := b.Term.(*TermRet); ok && !f.Attrs.FallibleCY {
				isTail := len(ret.Vals) == 0 ||
					(len(ret.Vals) == 1 && ret.Vals[0] == last.Dst)
					// A bare-metal void main must halt after the callee returns.
				// A tail JP would let the callee RET consume a nonexistent
				// program return address and skip main's termination boundary.
				haltingMain := f.Name == "main" && len(ret.Vals) == 0 && g.runtime != Z80RuntimeCPM && !g.calledMain
				if isTail && !haltingMain && !g.tailFlagReturnMismatch(f, last, ret) {
					g.tailCallInst = last
				}
			}
		}
	}

	limit := len(b.Insts)
	if peep.skipLast {
		limit-- // skip final DEC B; DJNZ handles it
	}

	// Instructions are emitted in block order: liveness, pending-A tracking
	// and the look-ahead peepholes (curBlock.Insts[curInstIdx+1]) all index
	// that order, so emission must not reorder them.
	for instIdx, inst := range b.Insts[:limit] {
		g.curInstIdx = instIdx
		g.genInst(inst)
	}

	if peep.bodyLbl != "" {
		g.restoreLiveOutOverrides(f, b.Term)
		g.emitf("    DJNZ %s", peep.bodyLbl)
		// Exit path after DJNZ falls through (B=0).
		// Use the check block's Else edge copies.
		exitCopies := g.buildBlockCopies(f, peep.checkBrif.Else, peep.checkBrif.ElseArgs)
		g.emitParallelCopy(exitCopies)
		if !g.isFallThrough(f, peep.checkBrif.Else) || len(exitCopies) != 0 {
			g.emitf("    JRS %s", blockLabel(f.Name, peep.checkBrif.Else))
		}
	} else {
		g.genTerm(f, b.Term)
	}

	// Emit per-block T-state total and accumulate into function worst-case.
	if g.annotateT && g.blockT > 0 {
		g.emitf("    ; — block %q: %dT", b.Label, g.blockT)
		if g.blockT > g.fnWorstT {
			g.fnWorstT = g.blockT
		}
	}
}

// fnUseCounts returns countRegUses(g.fn). Inside genFunc the function is
// read-only — emission never edits instructions, terminators, parameters or
// the block list (the same assumption that lets genFunc compute g.liveness
// once) — so the counts are computed once per genFunc and shared by every
// block's pattern pre-scans and emit-time single-use checks. genFunc resets
// the cache on entry and disables it on return; outside that window (unit
// tests driving a hand-built z80cg) every call recounts. Callers must treat
// the map as read-only.
func (g *z80cg) fnUseCounts() map[Reg]int {
	if !g.useCountsOn {
		return countRegUses(g.fn)
	}
	if g.useCounts == nil {
		g.useCounts = countRegUses(g.fn)
	}
	return g.useCounts
}

// setFnCaches opens (on) or closes the window in which fnUseCounts and
// fnLiveness may share whole-function facts. Either way the counts start
// empty, so a window never inherits counts from an earlier one.
func (g *z80cg) setFnCaches(on bool) {
	g.useCounts, g.useCountsOn = nil, on
}

// fnLiveness returns ComputeLiveness(g.fn). Inside genFunc that is
// g.liveness, which genFunc computes once for the function it emits (the
// function is read-only during emission, see fnUseCounts); outside genFunc
// every call recomputes. The result is shared: callers only read it.
func (g *z80cg) fnLiveness() *LivenessResult {
	if g.useCountsOn && g.liveness != nil {
		return g.liveness
	}
	return ComputeLiveness(g.fn)
}

// enterBlockState resets the per-position emission state to what holds at the
// entry of b and runs b's pattern pre-scans. genBlock uses it at b's own
// label; loop rotation uses it to emit a header test a second time at the end
// of a latch, where b's parameters are already in their allocated homes.
func (g *z80cg) enterBlockState(b *Block) {
	clear(g.holdsPhys) // all register aliases unknown at block entry
	// Relocations are block-local: the previous block restored everything a
	// successor reads (restoreLiveOutOverrides), and blocks are laid out in an
	// order unrelated to control flow, so nothing may leak into this one.
	clear(g.physOverride)
	g.lastFlagsLhs = "" // flags state unknown at block entry
	g.lastFlagsRhs = ""
	g.curBlock = b
	g.pendingFlagReg = NoReg
	g.pendingAccReg = NoReg
	g.carryFrom, g.carryShadow = nil, nil
	g.withdrawZeroFlags()

	// If a block param is allocated to A, any compare instruction in this block
	// would clobber it with "LD A, lhs". Mark it as pending so materializePendingAcc
	// can save it to a scratch register before the clobber occurs.
	for _, bp := range b.Params {
		if bp.Dst != NoReg && g.ar.Loc(bp.Dst).Name == "A" {
			g.pendingAccReg = bp.Dst
			break
		}
	}
	// Also check function contract params (entry block has no block params).
	if g.pendingAccReg == NoReg && b == g.fn.Entry() {
		for _, cp := range g.fn.Contract.Params {
			if cp.Reg != NoReg && g.ar.Loc(cp.Reg).Name == "A" {
				g.pendingAccReg = cp.Reg
				break
			}
		}
	}

	// Pre-scan: identify page-aligned LUT access patterns so we can merge
	// Ext + AddrOf + PtrAdd + Load into: LD HL,sym; LD L,src8; LD A,(HL).
	g.scanLUTPatterns(b)

	// Pre-scan: detect u8 bit-test compares against zero so Cmp can emit BIT.
	g.scanBitCmpPatterns(b)
	g.scanShiftCarryPattern(b)
	g.scanBitAccumPatterns(b)
	g.scanAddCarryPattern(b)

	// Pre-scan: detect u8 load-modify-store bit updates so Store can emit
	// SET/RES directly on memory and skip the intermediate Load/ALU regs.
	// Runs before the global-field scan so that scan can leave a fused store
	// to the bit emitter instead of claiming it with a direct-address path.
	g.scanBitStorePatterns(b)

	// Pre-scan: identify global struct field accesses so we can emit
	// LD A,(sym__field) / LD (sym__field),A instead of LD HL,sym + INC HL… + LD A,(HL).
	g.scanGlobalFieldPatterns(b)

	// Pre-scan: detect ptr_add+load patterns where the base (ptr) is in HL
	// and must survive across the instruction (e.g. in a loop).  Arranges
	// for PUSH HL / ADD HL,rr / LD dst,(HL) / POP HL to preserve the base.
	g.scanPtrAddBase(b)
}

// ── Label helpers ─────────────────────────────────────────────────────────────

func blockLabel(funcName, blockLabel string) string {
	if blockLabel == "entry" {
		return sanitizeIdent(funcName)
	}
	return fmt.Sprintf(".%s_%s", sanitizeIdent(funcName), sanitizeIdent(blockLabel))
}

// z80ReservedNames are Z80 register names that cannot be used as labels.
var z80ReservedNames = map[string]bool{
	"A": true, "B": true, "C": true, "D": true, "E": true, "F": true,
	"H": true, "L": true, "I": true, "R": true,
	"AF": true, "BC": true, "DE": true, "HL": true, "SP": true,
	"IX": true, "IY": true, "IXH": true, "IXL": true, "IYH": true, "IYL": true,
}

func sanitizeIdent(s string) string {
	var b strings.Builder
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' {
			b.WriteRune(c)
		} else {
			b.WriteByte('_')
		}
	}
	result := b.String()
	// Avoid Z80 register name collisions (e.g. Pascal variable "I").
	if z80ReservedNames[strings.ToUpper(result)] {
		return "v_" + result
	}
	return result
}

// ── Function annotation comment ───────────────────────────────────────────────

// funcAnnotation builds a one-line ABI summary for a function:
//
//	fn name(param0: type = REG, ...) -> ret = REG [recursive] [clobbers: REG, ...]
//
// This is emitted as a "; ..." comment immediately before the function label.
func funcAnnotation(f *Func, ar *AllocResult) string {
	var sb strings.Builder

	sb.WriteString("fun ")
	sb.WriteString(f.Name)
	sb.WriteByte('(')
	for i, p := range f.Contract.Params {
		if i > 0 {
			sb.WriteString(", ")
		}
		loc := ar.Loc(p.Reg)
		sb.WriteString(p.Name)
		sb.WriteString(": ")
		if p.Ty != nil {
			sb.WriteString(p.Ty.String())
		} else {
			sb.WriteString("?")
		}
		if loc.Name != "" {
			sb.WriteString(" = ")
			sb.WriteString(loc.Name)
		}
	}
	sb.WriteByte(')')

	// Return values (class → canonical register name).
	if len(f.Contract.Returns) == 1 {
		r := f.Contract.Returns[0]
		sb.WriteString(" -> ")
		if r.Ty != nil {
			sb.WriteString(r.Ty.String())
		} else {
			sb.WriteString("?")
		}
		if r.Class == ClassFlag {
			// A flag return names the condition that means true.
			sb.WriteString(" = F.")
			sb.WriteString(cmpCondCode(r.FlagCond))
		} else if reg := classToRegName(r.Class, r.Ty); reg != "" {
			sb.WriteString(" = ")
			sb.WriteString(reg)
		}
	} else if len(f.Contract.Returns) > 1 {
		// For multi-return, the contract optimizer may change Return[i].Class
		// after lowering (e.g. both u16 slots become ClassPointer).  Use the
		// actual allocated physical locations from the first TermRet instead,
		// which reflect what the allocator and codegen actually produce.
		retLocs := multiReturnLocs(f, ar)
		sb.WriteString(" -> (")
		for i, r := range f.Contract.Returns {
			if i > 0 {
				sb.WriteString(", ")
			}
			if r.Ty != nil {
				sb.WriteString(r.Ty.String())
			} else {
				sb.WriteString("?")
			}
			reg := ""
			if i < len(retLocs) && retLocs[i] != "" {
				reg = retLocs[i]
			} else {
				reg = classToRegName(r.Class, r.Ty)
			}
			if reg != "" {
				sb.WriteString(" = ")
				sb.WriteString(reg)
			}
		}
		sb.WriteByte(')')
	}

	// Recursive check: any OpCall instruction that calls f itself?
	if isRecursive(f) {
		sb.WriteString(" [recursive]")
	}

	// Conservative clobber contract, including implicit emitter/runtime writes.
	clobbers := computeClobbers(f, ar)
	if len(clobbers) > 0 {
		sb.WriteString(" ; clobbers: ")
		for i, name := range clobbers {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString(name)
		}
	}

	return sb.String()
}

// emitStringLiteral writes bytes as a mix of quoted text and numeric escapes.
// Printable ASCII runs are grouped into "...", non-printable bytes are emitted
// as individual numeric values. Example: "Hello", 10, "world"
func emitStringLiteral(sb *strings.Builder, data []byte) {
	first := true
	i := 0
	for i < len(data) {
		// Collect a run of printable ASCII (0x20-0x7E). A double quote can't be
		// embedded in DB "..."; backslashes are interpreted as ASM escapes. Both
		// are excluded from the run and emitted as a
		// byte by the branch below. Excluding it here rather than breaking out
		// of the inner loop matters: breaking left i unchanged, so the outer
		// loop re-entered this branch on the same quote and spun forever.
		if isPrintableASCII(data[i]) && data[i] != '"' && data[i] != '\\' {
			if !first {
				sb.WriteString(", ")
			}
			sb.WriteByte('"')
			for i < len(data) && isPrintableASCII(data[i]) && data[i] != '"' && data[i] != '\\' {
				sb.WriteByte(data[i])
				i++
			}
			sb.WriteByte('"')
			first = false
		} else {
			if !first {
				sb.WriteString(", ")
			}
			fmt.Fprintf(sb, "%d", data[i])
			i++
			first = false
		}
	}
}

func isPrintableASCII(b byte) bool {
	return b >= 0x20 && b <= 0x7E
}

// tailFlagReturnMismatch reports a tail call whose callee returns its value in
// flags while the caller returns it otherwise, or the reverse, or under another
// flag condition: a JP would hand the callee's convention to the caller's caller.
func (g *z80cg) tailFlagReturnMismatch(f *Func, call *Inst, ret *TermRet) bool {
	if len(ret.Vals) != 1 || len(f.Contract.Returns) == 0 || g.mod == nil {
		return false
	}
	callee := g.mod.FuncByName(call.Sym)
	if callee == nil || len(callee.Contract.Returns) == 0 {
		return false
	}
	mine, theirs := f.Contract.Returns[0], callee.Contract.Returns[0]
	if mine.Class != ClassFlag && theirs.Class != ClassFlag {
		return false
	}
	return mine.Class != theirs.Class || mine.FlagCond != theirs.FlagCond
}

// isExAFAlt reports whether one emitted line is EX AF, AF' (the only
// instruction that reads or writes F').
func isExAFAlt(line string) bool {
	code, _, _ := strings.Cut(line, ";")
	return strings.EqualFold(strings.Join(strings.Fields(strings.ReplaceAll(code, ",", " , ")), " "), "EX AF , AF'")
}
