// Package pipeline wires the HIR→MIR2→Z80 compilation pipeline.
//
// This is the "new" backend path:
//
//	Nanz source  → nanz.Parse()   → *hir.Module ─┐
//	PL/M source  → plm.Compile()  → *hir.Module ─┤
//	                                              ↓
//	                              hir.LowerModule → *mir2.Module
//	                              ReorderBlocks, DeadStoreElim, Verify
//	                              ComputeLiveness + Allocate (per func)
//	                              Z80Codegen → .a80 assembly text
//	                              z80asm.Assemble → binary
//
// Eventually the MinZ (pkg/ast) frontend will also route here,
// replacing the old pkg/ir + pkg/codegen pipeline.
package pipeline

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/minz/minzc/pkg/asmutil"
	"github.com/minz/minzc/pkg/blockprof"
	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/mir2llvm"
	"github.com/minz/minzc/pkg/mir2wasm"
	"github.com/minz/minzc/pkg/wcet"
	"github.com/minz/minzc/pkg/z80asm"
)

// Result holds the outputs of a full compilation.
type Result struct {
	Assembly string // .a80 text
	Binary   []byte // assembled binary (nil if AssembleOnly=false was not requested)
	Errors   []string
}

// Steps holds the intermediate outputs of each pipeline stage.
type Steps struct {
	// z80n records that the product targets the Z80N (ADR 0056): its text
	// assembles and runs only with the Z80N extensions enabled.
	z80n bool
	// tgt is the processor description the product was compiled for.
	tgt *mir2.Target

	VariantDecisions []VariantDecision
	VariantSearch    VariantSearchStats
	// Budgets holds the checked @budget and @slices functions of the image
	// by name (ADR 0058); nil without budgets.
	Budgets map[string]FunctionBudget
	// SliceSearch records the trial compiles that chose @slices counts.
	SliceSearch SliceSearchStats
	// Exact holds the cost of each @exact function by name
	// (docs/Exact_Time.md); nil without them. timing is set when the image
	// holds exact-time code (delay fillers or balanced functions): the cost
	// report then uses known flag values (wcet.Facts.FlagPrune).
	Exact  map[string]int64
	timing bool
	// Timed holds the woven @at statements of each @exact function.
	Timed map[string][]wcet.TimedResult
	// Background describes each @background job cut into chunks.
	Background map[string]*wcet.BackgroundCost

	UnsignedPairComparePolicy mir2.UnsignedPairComparePolicy // resolved policy replayed by native re-codegen
	DisableLoopRotation       bool                           // replayed by native re-codegen
	z80ValidationLog          []string                       // deferred Z80-VALIDATE report (deferZ80Validation)
	unrolled                  map[string]int                 // loops unrolled per lowered function
	OptSize                   bool                           // replayed by native re-codegen (rotation is size-gated)
	FlagReturns               mir2.FlagReturnReport          // Z80 bool return contracts chosen in Phase 5b
	ProfileDecisions          []hir.ProfileDecision
	HIRLoopSites              *hir.LoopSiteMap           // optional input-HIR origins, before Grace/splitting
	HIR                       string                     // HIR structural dump (hir.Module.Dump())
	MIR2Raw                   string                     // MIR2 module dump before optimisation passes
	MIR2Opt                   string                     // MIR2 module dump after DSE + ReorderBlocks
	MIR2Module                *mir2.Module               // MIR2 module (for LLVM/WASM/ABAP emit)
	Allocation                *mir2.AllocResult          // physical locations used by Z80 codegen
	Assembly                  string                     // Final .a80 text
	SandboxAssembly           string                     // assert-sandbox variant (AssertSandbox codegen); empty = reuse Assembly
	FunctionVariants          map[string]FunctionVariant // winning variant recipes of the emitted product
	sandboxValidationLog      []string                   // discarded Z80-VALIDATE report of the sandbox emission
	ez80Body                  string                     // eZ80: emitted body before the output-shape wrapper
	Traces                    map[string]*FuncTrace      // per-function compilation trace (keyed by func name)
	// BlockMap locates the product's MIR blocks in Assembly (Options.ProfileMap,
	// ADR 0056 Stage D); ProfileWarnings reports profile entries that were not
	// applied (Options.BlockProfile).
	BlockMap        *blockprof.Map
	ProfileWarnings []string
	profileFuncs    []blockprof.FuncMap
}

// FuncTrace records the full compilation provenance for one function.
// This data is emitted as ASM comment annotations for auditability.
type FuncTrace struct {
	Variant string // selected static-search recipe/model, if search ran

	Name          string // function name (mangled)
	SplitFrom     string // non-empty if this function was created by HIR-SPLIT
	SplitPressure int    // register pressure that triggered the split

	// Optimization pass counts (MIR2 level)
	ConstProp    int  // PropagateConstants iterations that changed something
	ConstFold    int  // FoldConstants
	IdentSimp    int  // SimplifyIdentities
	CallElim     int  // ConstantCallElim
	DSE          int  // DeadStoreElim
	DeadBlockArg int  // DeadBlockArgElim
	BranchEquiv  int  // BranchEquiv
	SplitJoinRet int  // SplitJoinRet
	CondRetSink  int  // CondRetSink
	FuseAbsDiff  int  // FuseAbsDiff
	PtrThreading int  // MIR2 loop-carried pointer threading
	PtrAddCSE    int  // MIR2 ptr_add local CSE
	Inlined      bool // function was inlined by InlineTrivial
	LUTReplaced  bool // function was replaced by LUTGen

	// Codegen provenance
	Backend    string // "VIR", "PBQP", "checked-local-table", "VIR+PBQP-fallback"
	BackendErr string // error message if primary backend failed (before fallback)
	WFCAttempt int    // WFC retry attempt (0 = first try)
	CondRets   int    // number of cond_ret terminators

	// Label audit
	LabelWarnings []string // referenced-but-undefined labels (if any)
}

// Options configures optional pipeline passes.
type Options struct {
	// FuseGenerators opts into checked immediate generator fusion (ADR 0050).
	FuseGenerators bool `json:",omitempty"`
	// DisableVariantSearch preserves the pre-search compilation policy.
	DisableVariantSearch bool `json:",omitempty"`
	// ForceVariantSearch searches modules larger than the default limit.
	ForceVariantSearch bool `json:",omitempty"`
	// FunctionVariants overrides recipes in complete-module candidate compiles.
	FunctionVariants map[string]FunctionVariant `json:",omitempty"`
	variantCandidate bool
	// deferZ80Validation collects the Z80-VALIDATE report into
	// Steps.z80ValidationLog; the variant search prints it for the product
	// it emits.
	deferZ80Validation bool
	// Search-only checkpoint: false refuses a trial before native compilation.
	variantPrepared          bool
	variantNativeAlternative bool
	variantRawCallers        map[string]bool
	variantInlinedCallers    map[string]bool
	variantMIRReady          func(*mir2.Module, bool) bool
	variantBranchEquivMisses map[[32]byte]bool
	// flagReturnPins fixes the flag-return contracts of variant trials to
	// those of the module's first complete compile.
	flagReturnPins map[string]mir2.CmpCond

	// DisableFlagReturns keeps every bool return in A on Z80 instead of
	// returning it in CPU flags where all call sites only branch on it.
	DisableFlagReturns bool `json:",omitempty"`
	// NoExactClobbers keeps the #245 byte-leaf caller-save proof instead of
	// proving whole emitted bodies of parameterless callees.
	NoExactClobbers bool `json:",omitempty"`

	// DisableLoopRotation keeps every Z80 loop back edge a jump to the header
	// test (--no-loop-rotation) instead of repeating a small test at the latch.
	DisableLoopRotation bool `json:",omitempty"`

	// DisableSmallInline keeps eZ80 calls to small multi-block leaves
	// (mir2.InlineSmall); an internal differential-testing switch.
	DisableSmallInline bool `json:",omitempty"`
	// DisableInvariantHoist turns off HoistInvariantPure (loop-invariant
	// arithmetic to the preheader). Measurements of HIR Grace's own
	// invariant hoist set it, since the default MIR pass performs the same
	// hoist when the operands die in the loop.
	DisableInvariantHoist bool `json:",omitempty"`

	disableEZ80AccPressure bool // measurement switch for the eZ80 accumulator-pressure default

	// DisableCountedLoops is an internal differential-testing switch.
	DisableCountedLoops bool `json:",omitempty"`
	// DisableLoopUnroll keeps short constant-trip loops as loops in the speed
	// profile (the size profile never unrolls).
	DisableLoopUnroll bool `json:",omitempty"`
	// Unroll gate state: functions refused by the measured byte budget, and
	// the loops the current lowering unrolled per function.
	unrollDeny    map[string]bool
	unrolledLoops map[string]int
	// unrollUngated keeps every admitted unroll (tests: correctness of the
	// unrolled code independent of the profitability gate).
	unrollUngated bool
	// unrollDecided marks options whose unrollDeny is already final.
	unrollDecided bool
	// quietDiagnostics: a measuring trial (decideUnroll) prints nothing;
	// the product that is emitted reports [HIR-SPLIT] and [label-audit], and
	// its Z80-VALIDATE report is deferred the same way (deferZ80Validation).
	quietDiagnostics bool
	// noBudgetCheck marks internal trial compiles (the unroll gate, the
	// @slices search): their candidates are not products, so @budget is
	// checked only on the compile that produces the image (ADR 0058).
	noBudgetCheck bool
	// disableShiftCarryPreference: the module's codegen refused the
	// preferred homes (see compileMIRProductSteps); allocate without it.
	disableShiftCarryPreference bool
	// assertSandboxEmission: generate Steps.SandboxAssembly even though the
	// trials compile with AssertMode none (compileVariantSearch sets this for
	// its products; the final winning product needs the assert-sandbox
	// emission without executing asserts per trial).
	assertSandboxEmission bool
	// CPMApplicationEntry selects ordinary native CP/M application entry,
	// independently of the guarded runtime and semantic bare/called harnesses.
	CPMApplicationEntry bool            `json:",omitempty"`
	ZXApplicationEntry  bool            `json:",omitempty"`
	Runtime             mir2.Z80Runtime `json:",omitempty"`
	RuntimeStackBytes   int             `json:",omitempty"`
	// CheckedLocalTablePath opts into admitted leaf function replacements under
	// OptSize. The selected function must assemble smaller than PBQP baseline.
	CheckedLocalTablePath string `json:",omitempty"`
	// CheckedLocalTableSHA256 optionally pins the exact JSON bytes. A mismatch is
	// an input error; it must never silently use another table or fallback.
	CheckedLocalTableSHA256 string `json:",omitempty"`

	UnsignedPairComparePolicy mir2.UnsignedPairComparePolicy `json:",omitempty"` // explicit opt-in; zero preserves Legacy
	ProfileSelection          *ProfileSelection              // opt-in refusing PGO input
	CollectHIRSites           bool                           // diagnostic loop sites; does not enable PGO
	// ContractOpt enables Phase 5b interprocedural contract optimisation.
	// Default true — only disable for A/B comparison or debugging.
	ContractOpt bool
	// ContractStrategy opts into joint PFCCO choices; empty keeps greedy.
	ContractStrategy string `json:",omitempty"`
	// AnnotateTStates adds T-state cost comments to every Z80 instruction line.
	AnnotateTStates bool
	// FuseByteWords opts into effect-safe sequential little-endian byte fusion.
	FuseByteWords bool `json:",omitempty"`
	// UseGrace replaces hand-coded optimization passes with declarative Grace rules.
	// GraceStats (if non-nil) collects per-rule application counts.
	UseGrace   bool
	GraceStats *mir2.GraceStats
	// UseHIRGrace runs structural HIR rules before splitting and lowering.
	// Independent of UseGrace, which controls MIR2 rules.
	UseHIRGrace bool
	// OptSize enables size optimizations (Grace reroll: repeated CALLs → DJNZ loop)
	// and excludes HIR Grace's code-growing versioned pointer-walk.
	// Trades ~4T/iteration for code size reduction. Use for ROM-constrained targets.
	OptSize bool

	// Internal baseline compilation for the affine-pointer size comparison.
	disableAffinePointers bool
	// z80n is set by normalizeTarget for Backend "z80n": the product is Z80
	// code (Backend becomes "z80", every Z80 path applies) that may use the
	// Z80N extensions TargetZ80N describes.
	z80n                bool
	disableExportCopies bool
	// Backend selects the codegen backend: "z80" (default), "z80n" (ZX
	// Spectrum Next: Z80 plus the Z80N instructions, ADR 0056), "ez80".
	// When "ez80", the pipeline generates eZ80 ADL assembly instead of Z80.
	Backend string
	// TargetAllocCosts makes the speed-profile allocator price memory homes,
	// pair copies, call-site saves and multiply staging in the target's own
	// cycles (only the eZ80 has them). By default only multiply staging is
	// (Target.AllocCostParts): the other parts made the large eZ80
	// benchmark program slower in ADR 0056 stage B (MZ_W51_TCOST=15 is the
	// same switch).
	TargetAllocCosts bool
	// EZ80Bare selects the bare eZ80 output shape (flat image at EZ80Origin,
	// main called once, exit through OUT ($00),A) instead of an Agon MOS
	// executable. Only meaningful with Backend "ez80".
	EZ80Bare bool
	// EZ80Origin is the bare image origin; zero means $040000.
	EZ80Origin int
	// ProfileMap records where each MIR block of the product starts
	// (Steps.BlockMap) and places probe labels after loop-rotation copies of
	// header tests; the assembled bytes are unchanged (ADR 0056 Stage D).
	ProfileMap bool `json:",omitempty"`
	// BlockProfile replaces the allocator's estimated block frequencies
	// (8^loop depth) by measured counts, for every function whose MIR hash
	// matches its profile entry. Nil: no change at all.
	BlockProfile *blockprof.Profile `json:",omitempty"`
	// AssertMode controls which assert backends run:
	//   "" or "all" = both MIR2 VM + Z80 emulator (default)
	//   "mir2"      = MIR2 VM only (skip Z80 — use when Z80 codegen has known bugs)
	//   "z80"       = Z80 emulator only (skip MIR2)
	//   "ez80"      = eZ80 ADL emulator only (skip MIR2); needs Backend "ez80"
	//   "none"      = skip all asserts
	AssertMode string
	// SkipZ80Emission asks CompileHIRSteps for MIR2/intermediate outputs only.
	// CompileHIRWithOptions always returns assembly. Z80 assertions
	// still require emission and validation, regardless of this option.
	SkipZ80Emission bool
}

// DefaultOptions returns the default pipeline options.
// Production uses MIR Grace and PBQP; HIR Grace and checked local tables are opt-in.
// Explicit Options retain their boolean values for pass-by-pass comparisons.
func DefaultOptions() Options {
	return Options{ContractOpt: true, UseGrace: true}
}

// CompileHIRSteps runs the full HIR→MIR2→Z80 pipeline and returns all intermediate outputs.
func CompileHIRSteps(hm *hir.Module, opts ...Options) (Steps, error) {
	s, err := compileBudgeted(hm, opts...)
	if err == nil && len(opts) > 0 && opts[0].ProfileMap && s.Assembly != "" {
		finishBlockMap(&s, opts[0])
	}
	return s, err
}

func compileHIRSteps(hm *hir.Module, opts ...Options) (Steps, error) {
	// Runtime and ABI admission below inspect fields and traverse bodies.
	// Unsupported iterator chains and unknown methods are source errors, not
	// CALLs to undefined labels. Checked before Verify: an unknown method's
	// call has no type, and Verify would report only that.
	if err := hir.CheckIterChains(hm); err != nil {
		return Steps{}, err
	}
	if err := hir.Verify(hm); err != nil {
		return Steps{}, err
	}
	// Unrolling is decided once per module, before the variant search and
	// outside its trials (see decideUnroll).
	if len(opts) == 0 {
		opts = []Options{DefaultOptions()}
	}
	opts = normalizeTarget(opts)
	if opts[0].wide24() && hm.PointerBits == opts[0].target().PointerBits {
		hm.NarrowAddressOffsets = true // ADR 0054: 16-bit offsets, widened at the pointer add
	}
	if opts[0].AssertMode == "ez80" && opts[0].target().CPU != "ez80" {
		return Steps{}, fmt.Errorf("eZ80 assertions (--asserts-force ez80) need the eZ80 backend (-b ez80)")
	}
	if !opts[0].unrollDecided {
		decided, err := decideUnroll(hm, opts[0])
		if err != nil {
			return Steps{}, err
		}
		opts = append([]Options{decided}, opts[1:]...)
	}
	if variantSearchEnabled(hm, opts) {
		return compileVariantSearch(hm, opts...)
	}
	opt := DefaultOptions()
	if len(opts) > 0 {
		opt = opts[0]
	}
	if opt.FuseGenerators && (opt.ProfileSelection != nil || opt.CollectHIRSites || len(opt.FunctionVariants) != 0 || opt.ForceVariantSearch) {
		return Steps{}, fmt.Errorf("generator fusion cannot yet combine with explicit profiles, loop sites or variant policies")
	}
	if opt.FuseGenerators {
		hm = hir.CloneModule(hm)
		if _, err := hir.FuseSimpleGenerators(hm); err != nil {
			return Steps{}, err
		}
	}
	if needsZXApplication(hm) && !opt.SkipZ80Emission {
		opt.ZXApplicationEntry = true
	}
	var s Steps
	// Measured profile configurations fit loop costs affine in the trip
	// count from zero; a rotated loop's zero-trip path is not on that line.
	// They keep test-at-top loops so evidence and product stay comparable.
	// (Options stay untouched: they identify the measured compilation.)
	s.DisableLoopRotation = opt.DisableLoopRotation || measuredLoopConfiguration(hm, opt)
	if opt.ZXApplicationEntry && (hm.Target != hir.TargetZXSpectrum || opt.Runtime != "" || opt.CPMApplicationEntry || opt.Backend != "" && opt.Backend != "z80" || opt.ProfileSelection != nil || opt.SkipZ80Emission || len(hm.Asserts) > 0 || len(hm.Sandboxes) > 0) {
		return s, fmt.Errorf("ZX application requires emitted ordinary ZX Z80 without assertion/profile workloads")
	}
	if opt.CheckedLocalTableSHA256 != "" && opt.CheckedLocalTablePath == "" {
		return s, fmt.Errorf("checked local table: SHA256 requires a path")
	}
	if err := ValidateContractStrategy(opt); err != nil {
		return s, err
	}
	policy, err := resolveUnsignedPairComparePolicy(opt)
	if err != nil {
		return s, err
	}
	if err := mir2.ValidateRuntimeStack(opt.Runtime, opt.RuntimeStackBytes); err != nil {
		return Steps{}, err
	}
	if opt.Runtime == mir2.Z80RuntimeAgonZ80 && opt.AssertMode != "none" && (len(hm.Asserts) > 0 || len(hm.Sandboxes) > 0) {
		return s, fmt.Errorf("agon-z80 application runtime assertions require a separate workload; use AssertMode none")
	}
	if opt.Runtime != "" && opt.AssertMode != "none" && len(hm.Asserts) > 0 {
		return s, fmt.Errorf("CP/M application runtime assertions require a separate workload; use AssertMode none")
	}
	if opt.Runtime == mir2.Z80RuntimeAgonZ80 {
		if hm.Target != hir.TargetAgon || opt.Backend != "" && opt.Backend != "z80" || opt.ProfileSelection != nil || opt.SkipZ80Emission || opt.CheckedLocalTablePath != "" {
			return s, fmt.Errorf("agon-z80 runtime requires emitted Agon Z80 without measured profile selection")
		}
		// Inspect source HIR before inlining/pruning. Opaque dead bodies or
		// caller-supplied Internal markers must not grant native ABI admission.
		for _, fact := range hir.AnalyzeFacts(hm).Functions {
			if fact.Direct&hir.UnknownEffect != 0 || fact.Recursive {
				return s, fmt.Errorf("agon-z80 rejects opaque/unsupported or recursive HIR body %s", fact.Name)
			}
		}
	} else if opt.Runtime != "" && (opt.Runtime != mir2.Z80RuntimeCPM || hm.Target != hir.TargetCPM || opt.Backend != "" && opt.Backend != "z80" || opt.ProfileSelection != nil || opt.SkipZ80Emission) {
		return s, fmt.Errorf("CP/M runtime requires emitted CPM Z80 without measured profile selection")
	}
	if opt.CPMApplicationEntry && (opt.Runtime != "" || hm.Target != hir.TargetCPM || opt.Backend != "" && opt.Backend != "z80" || opt.ProfileSelection != nil || opt.SkipZ80Emission || opt.AssertMode != "none" && (len(hm.Asserts) > 0 || len(hm.Sandboxes) > 0)) {
		return s, fmt.Errorf("CP/M application entry requires emitted CPM Z80 without guarded runtime, assertion workloads or measured profile selection")
	}
	if opt.CheckedLocalTablePath != "" && (!opt.OptSize || opt.Backend != "" && opt.Backend != "z80" || opt.SkipZ80Emission || opt.ProfileSelection != nil && opt.CheckedLocalTableSHA256 == "") {
		return s, fmt.Errorf("checked local tables require emitted Z80 OptSize and a content pin for PGO")
	}
	if !opt.variantPrepared {
		hir.OptimizeAggregateABI(hm)
	}
	if err := hir.Verify(hm); err != nil {
		return Steps{}, fmt.Errorf("aggregate ABI: %w", err)
	}
	s.UnsignedPairComparePolicy = policy
	s.OptSize = opt.OptSize
	s.Traces = make(map[string]*FuncTrace)

	if !opt.variantPrepared {
		if err := hir.ResolveErrorABI(hm); err != nil {
			return s, err
		}
	}
	if opt.Backend != "" && opt.Backend != "z80" {
		for _, f := range hm.Funcs {
			if f.FallibleCY {
				return s, fmt.Errorf("CY error ABI requires Z80 backend")
			}
		}
	}
	if !opt.variantPrepared {
		if err := hir.ResolveCallSignatures(hm); err != nil {
			return s, err
		}
	}

	if opt.CollectHIRSites {
		var err error
		s.HIRLoopSites, err = hir.BuildLoopSiteMap(hm)
		if err != nil {
			return s, err
		}
	}
	if opt.ProfileSelection != nil {
		decisions, err := applyPipelineProfile(hm, opt)
		if err != nil {
			return s, err
		}
		s.ProfileDecisions = decisions
	}
	// Capture HIR before lowering.
	s.HIR = hm.Dump()
	if variantHasHIRGrace(hm, opt) {
		if _, err := hir.RunGraceWithOptions(hm, hir.GraceOptions{OptimizeForSize: opt.OptSize, Functions: variantHIRFunctions(hm, opt)}); err != nil {
			return s, err
		}
		s.HIR = hm.Dump()
	}

	// Great Autorefactor: split high-pressure functions before lowering.
	// Each sub-function gets independent PBQP allocation → fewer spills.
	splitInfo := make(map[string]hir.SplitResult) // splitFunc → SplitResult
	if splits := hir.SplitHighPressure(hm); len(splits) > 0 {
		for _, sp := range splits {
			if !opt.quietDiagnostics {
				fmt.Fprintf(os.Stderr, "[HIR-SPLIT] %s → %s (%d inputs, pressure %d)\n",
					sp.OrigFunc, sp.SubFunc, sp.Inputs, sp.Pressure)
			}
			splitInfo[sp.SubFunc] = sp
		}
	}

	if err := hir.ResolveCallSignatures(hm); err != nil {
		return s, err
	}
	// Lower HIR → MIR2 (raw, before optimisation).
	unrolled := map[string]int{}
	m := hir.LowerModuleWithOptions(hm, lowerOptions(hm, opt, unrolled))
	opt.unrolledLoops = unrolled
	s.unrolled = unrolled
	s.MIR2Raw = m.Dump()
	// Record call dependencies before constant folding can erase them. A global
	// dry Grace toggle alone cannot establish a caller's axis is an identity.
	if opt.variantRawCallers != nil {
		for _, f := range m.Funcs {
			for _, b := range f.Blocks {
				for _, inst := range b.Insts {
					if inst.Op == mir2.OpCall || inst.Op == mir2.OpCallIndirect {
						opt.variantRawCallers[f.Name] = true
					}
				}
			}
		}
	}
	return compileMIRSteps(hm, opt, s, splitInfo, m)
}

// Compile alternatives without executing user assertions. Only the selected
// product owns assertion execution and its invocation-local receipt.
func compileMIRSteps(hm *hir.Module, opt Options, s Steps, splitInfo map[string]hir.SplitResult, m *mir2.Module) (Steps, error) {
	s, err := compileMIRProductSteps(hm, opt, s, splitInfo, m)
	if err != nil {
		return s, err
	}
	m = s.MIR2Module
	// MIR2 VM assertion checks (skip "z80"-only asserts).
	if opt.AssertMode != "z80" && opt.AssertMode != "ez80" && opt.AssertMode != "none" {
		if err := RunAssertsMIR2(hm, m); err != nil {
			return s, err
		}
	}
	if !opt.SkipZ80Emission || NeedsZ80Asserts(hm, opt.AssertMode) {
		// Z80 binary assertion checks (skip for eZ80 — different encoding).
		if opt.target().CPU != "ez80" && opt.AssertMode != "mir2" && opt.AssertMode != "none" && opt.AssertMode != "wasm" {
			assertAsm := s.SandboxAssembly
			if assertAsm == "" {
				assertAsm = s.Assembly
			}
			if err := RunAssertsZ80Target(hm, m, s.Allocation, assertAsm, opt.target()); err != nil {
				return s, err
			}
		}
		// eZ80 ADL assertion checks: only when forced (--asserts-force ez80).
		if opt.target().CPU == "ez80" && opt.AssertMode == "ez80" {
			if err := RunAssertsEZ80(hm, m, s.Allocation, s.ez80Body); err != nil {
				return s, err
			}
		}
	}
	// WASM assertion checks — only when explicit "via wasm" or --asserts-force wasm.
	if opt.AssertMode == "wasm" {
		if err := mir2wasm.RunAsserts(hm, m, true); err != nil {
			return s, err
		}
	}

	// LLVM assertion checks — only when explicit "via llvm" or --asserts-force llvm.
	if opt.AssertMode == "llvm" {
		if err := mir2llvm.RunAsserts(hm, m, true); err != nil {
			return s, err
		}
	}

	return s, nil
}

// The size baseline starts at the same lowered HIR, without repeating source
// transformations or profile selection. Both alternatives run the full MIR,
// contract, allocation and codegen pipeline, so spills count toward the gate.
func compileMIRProductSteps(hm *hir.Module, opt Options, s Steps, splitInfo map[string]hir.SplitResult, m *mir2.Module) (Steps, error) {
	initialSteps := s
	s.z80n = opt.z80n
	s.tgt = opt.target()
	inlineStats := &mir2.SingleCallInlineStats{DisableExportCopies: opt.disableExportCopies || opt.Backend != "" && opt.Backend != "z80" || opt.SkipZ80Emission}
	inlineStats.InlinedCallers = opt.variantInlinedCallers
	inlineStats.KeepCallers = map[string]bool{}
	for name, v := range opt.FunctionVariants {
		inlineStats.KeepCallers[name] = v.KeepCalls
	}
	// Reads of read-only scalar globals (Nanz `const`) are immediates; the
	// storage stays only for a const whose address is taken.
	mir2.FoldConstGlobals(m)
	mir2.InlineSingleCallSites(m, functionPruneRoots(hm), inlineStats)
	// eZ80: small acyclic leaves (min/max/clamp/abs, bounded lookups) cost
	// more as a CALL than as code; pointer operations are fine in ADL. Before
	// the per-function passes, so the inlined copies are optimised in place.
	// Not under --Osize, and not on Z80 (see InlineSmall).
	if opt.target().Applies(mir2.PolicySmallInline) && !opt.OptSize && !opt.DisableSmallInline {
		mir2.InlineSmall(m, 5, 12, 48, true, inlineStats.KeepCallers, opt.variantInlinedCallers)
	}
	for _, f := range m.Funcs {
		mir2.EliminateDeadGlobalLoads(m, f)
	}
	s.Traces = make(map[string]*FuncTrace)
	affineChanged := false
	var err error

	// Initialize per-function traces.
	for _, f := range m.Funcs {
		tr := &FuncTrace{Name: f.Name}
		if sp, ok := splitInfo[f.Name]; ok {
			tr.SplitFrom = sp.OrigFunc
			tr.SplitPressure = sp.Pressure
		}
		// Count cond_ret terminators
		for _, b := range f.Blocks {
			if _, ok := b.Term.(*mir2.TermCondRet); ok {
				tr.CondRets++
			}
		}
		s.Traces[f.Name] = tr
	}

	// Per-function optimisation passes.
	for _, f := range m.Funcs {
		tr := s.Traces[f.Name]
		mir2.EliminateDeadBlocks(f)
		mir2.ReorderBlocks(f)
		// Constant pipeline: propagate → fold → identity-simplify → call-elim → repeat to fixpoint.
		for iter := 0; iter < 100; iter++ {
			p := mir2.PropagateConstants(f)
			c := mir2.FoldConstants(f)
			si := mir2.SimplifyIdentities(f)
			e := mir2.ConstantCallElim(m, f)
			if p {
				tr.ConstProp++
			}
			if c {
				tr.ConstFold++
			}
			if si {
				tr.IdentSimp++
			}
			if e {
				tr.CallElim++
			}
			if !p && !c && !si && !e {
				break
			}
		}
		if opt.target().Applies(mir2.PolicyNarrowCarryWords) {
			mir2.NarrowByteCarryWords(f)
		}
		// Branch straight on a short-circuit condition before CondRetSink and
		// Grace see (and sink returns into) the boolean join.
		mir2.ThreadBoolJoins(f)
		if opt.target().Applies(mir2.PolicyRangeTestFold) {
			mir2.FoldSignedRangeTests(f)
		}
		if variantFor(opt, f.Name).MIRGrace {
			// ── Grace declarative path ──────────────────────────────
			localGrace := mir2.NewGraceStats()
			mir2.RunGracePassesWithOptions(f, localGrace, mir2.GracePassOptions{OptimizeForSize: opt.OptSize, ExtendedRoundBudget: opt.unrolledLoops[f.Name] > 0})
			mergeGraceStats(opt.GraceStats, localGrace)
			applyGraceStatsToTrace(tr, localGrace)
			mir2.EliminateDeadBlocks(f)
			if runVariantBranchEquiv(m, f, opt.variantBranchEquivMisses) {
				tr.BranchEquiv++
				mir2.EliminateDeadBlocks(f)
				localGrace = mir2.NewGraceStats()
				mir2.RunGracePassesWithOptions(f, localGrace, mir2.GracePassOptions{OptimizeForSize: opt.OptSize, ExtendedRoundBudget: opt.unrolledLoops[f.Name] > 0})
				mergeGraceStats(opt.GraceStats, localGrace)
				applyGraceStatsToTrace(tr, localGrace)
				mir2.EliminateDeadBlocks(f)
			}
			for _, blk := range f.Blocks {
				mir2.FusionSubCmpInBlock(blk)
			}
		} else {
			// ── Go original path ────────────────────────────────────
			mir2.DeadStoreElim(f)
			tr.DSE++
			if mir2.DeadBlockArgElim(f) {
				tr.DeadBlockArg++
			}
			if runVariantBranchEquiv(m, f, opt.variantBranchEquivMisses) {
				tr.BranchEquiv++
				mir2.EliminateDeadBlocks(f)
				mir2.DeadStoreElim(f)
				tr.DSE++
			}
			if mir2.SplitJoinRet(f) {
				tr.SplitJoinRet++
				mir2.EliminateDeadBlocks(f)
			}
			if mir2.CondRetSink(f) {
				tr.CondRetSink++
				mir2.EliminateDeadBlocks(f)
			}
			if mir2.FuseAbsDiff(f) {
				tr.FuseAbsDiff++
			}
		}
		mir2.HoistDiamondCommon(f)
		mir2.SinkIntoSingleUseSuccessor(f)
		// Loop-invariant arithmetic whose operands die in the loop moves to
		// the preheader (n*4 of a wait loop was recomputed every pass).
		if !opt.DisableInvariantHoist {
			mir2.HoistInvariantPure(f)
		}
		if !variantFor(opt, f.Name).BitTests {
			mir2.PrepareShiftCarry(f)
		}
		// Return sinking/splitting (including Grace rewrites) can leave newly
		// dead edge arguments. Remove them before allocation sees their copies.
		if mir2.DeadBlockArgElim(f) {
			tr.DeadBlockArg++
		}
		// Run after DSE exposes the byte subtractions in both returning arms.
		// This whole-CFG proof is independent of the Go/Grace pass driver.
		if mir2.FuseByteAbsDiffCFG(f) {
			tr.FuseAbsDiff++
		}
		if opt.target().Applies(mir2.PolicyEarlyExitBound) && w39Int("MZ_W90_EXITBOUND", 0) != 0 {
			mir2.FoldEarlyExitIntoLoopBound(f)
		}
		if (opt.z80Backend() || opt.wide24()) && opt.Runtime == "" && !opt.CPMApplicationEntry && !opt.ZXApplicationEntry {
			tr.PtrThreading += mir2.RecognizeByteLoops(f)
		}
		n := mir2.StrengthReduceCountedPointersWithOptions(f, mir2.PointerWalkOptions{DisableAffine: opt.disableAffinePointers || variantFor(opt, f.Name).IndexedPointers, Guarded: opt.target().Applies(mir2.PolicyGuardedPointerWalks)})
		tr.PtrThreading += n
		affineChanged = affineChanged || n > 0
		if opt.OptSize {
			mir2.MergeConstantReturnTails(f)
		}
		if opt.Backend == "" || opt.Backend == "z80" {
			mir2.ReuseAdjacentPointers(f)
		}
		if opt.FuseByteWords {
			mir2.FuseSequentialByteWords(f)
		}
		if opt.Backend == "" || opt.Backend == "z80" {
			mir2.MaterializeAddressMoves(f)
			mir2.ForwardCallArgumentMoves(f)
			mir2.ReassociatePointerOffsets(f)
			mir2.PackBytePairs(f)
		}
		// Re-count cond_ret after optimization (CondRetSink creates them)
		tr.CondRets = 0
		for _, b := range f.Blocks {
			if _, ok := b.Term.(*mir2.TermCondRet); ok {
				tr.CondRets++
			}
		}
	}
	// Fold conditional calls: BrIf → single-call-block → join → CALL cc.
	for _, f := range m.Funcs {
		mir2.FoldConditionalCalls(f)
	}

	// Inline compare-and-select callbacks (`if x > a { return x } return a`).
	// Those bodies are multi-block, so InlineTrivial refuses them and a fused
	// fold would pay PUSH/PUSH/CALL/POP/POP per element.  Runs before Verify so
	// a malformed rewrite fails compilation instead of reaching codegen.
	if mir2.InlineCompareSelect(m, inlineStats.KeepCallers, opt.variantInlinedCallers) {
		for _, f := range m.Funcs {
			mir2.PropagateCopies(f)
			mir2.DeadStoreElim(f)
		}
	}

	s.MIR2Opt = m.Dump()
	s.MIR2Module = m

	if opt.variantMIRReady != nil && !opt.variantMIRReady(m, opt.variantNativeAlternative || opt.OptSize && affineChanged && !opt.disableAffinePointers) {
		return s, nil
	}

	// Structural verification.
	if err := mir2.Verify(m); err != nil {
		return s, fmt.Errorf("MIR2 verify: %w", err)
	}

	// Phase 6f: inline trivial functions (≤4 instructions, 6 on eZ80 by
	// trivialInlineSize; single block, leaf).
	// Run BEFORE contract optimisation: inlining removes call-graph edges,
	// shrinking the optimiser's search space and eliminating degenerate cases
	// (e.g. bare-RET swap when the return value is identity-projected).
	if mir2.InlineTrivial(m, trivialInlineSize(opt), inlineStats.KeepCallers, opt.variantInlinedCallers) {
		for _, f := range m.Funcs {
			mir2.PropagateCopies(f)
			mir2.DeadStoreElim(f)
		}
	}
	mir2.PruneUnreachableFuncs(m, functionPruneRoots(hm))
	// Renumber regs to guarantee uniqueness after inlining may have
	// allocated regs in earlier functions that overlap later functions.
	m.RenumberRegs()
	// eZ80 ADL: pointer-typed addresses and typed pointer adds before the
	// allocator chooses homes (ADR 0054 §2).
	if opt.wide24() {
		if err := mir2.RepairADLPointerTypes(m); err != nil {
			return s, err
		}
		if os.Getenv("ADL_DEBUG") != "" {
			fmt.Fprintln(os.Stderr, m.Dump())
		}
	}

	// Phase 5b: interprocedural contracts (greedy default, opt-in joint PFCCO).
	// Run BEFORE LUTGen so that synthetic LUT functions (which have hardcoded
	// class requirements in their Sub instructions) are not re-optimised and
	// given a conflicting class (BUG-004).
	// The eZ80 target allocates with the Z80 table (ADR 0054 §8): its
	// contracts are the Z80 ones until ADL costs are decided by measurement.
	var ct mir2.CostTable = opt.target().AllocCostTable()
	if opt.ContractOpt {
		mir2.PrepareByteLoopContracts(m)
		cs := optimizePipelineContracts(m, ct, opt.ContractStrategy)
		mir2.ApplyContracts(m, cs)
	}
	// Bool returns in flags are a Z80 code generation contract. Other
	// emitters, and compiles that stop before Z80, keep the MIR untouched.
	if !opt.DisableFlagReturns && (opt.Backend == "" || opt.Backend == "z80") && (!opt.SkipZ80Emission || NeedsZ80Asserts(hm, opt.AssertMode)) {
		if s.FlagReturns, err = mir2.ApplyFlagReturnContracts(m, opt.flagReturnPins); err != nil {
			return s, err
		}
	}

	// Module-level: replace ranged-param pure functions with LUTs.
	// Must run AFTER contract optimisation — LUT synthesis inherits the
	// already-chosen param class and the contract optimizer never sees the
	// synthetic Sub instruction.
	mir2.LUTGen(m)

	// A word multiply of two zero-extended bytes reads the bytes directly, so
	// the extensions need no 16-bit homes. Z80 only, like flag returns: other
	// emitters keep the MIR untouched.
	if (opt.Backend == "" || opt.Backend == "z80") && (!opt.SkipZ80Emission || NeedsZ80Asserts(hm, opt.AssertMode)) {
		for _, f := range m.Funcs {
			mir2.NarrowWideningByteMul(f)
		}
	}
	// eZ80 speed: loop invariants passed around a loop as header
	// parameters become plain values (invariant_block_params.go), so a
	// spilled invariant is stored once, not on every iteration.
	// MZ_W46_Z80=1 applies it to the Z80 speed profile too, to measure
	// whether it pays there (it is not enabled for Z80).
	if (opt.target().Applies(mir2.PolicyInvariantParams) || opt.z80Backend() && w39Int("MZ_W46_Z80", 0) != 0) && !opt.OptSize && w39Int("MZ_W46_INV", 1) != 0 {
		for _, f := range m.Funcs {
			mir2.EliminateInvariantBlockParams(f)
		}
		if err := mir2.Verify(m); err != nil {
			return s, fmt.Errorf("MIR2 verify after invariant block parameters: %w", err)
		}
	}
	// eZ80 ADL speed: share index arithmetic across blocks and address
	// adjacent elements from one scaled index (adl_index_share.go).
	if opt.wide24() && !opt.OptSize && w39Int("MZ_W46_IDX", 1) != 0 {
		for _, f := range m.Funcs {
			mir2.ShareADLIndexArithmetic(f, w39Int("MZ_W46_IDX", 1) == 1)
		}
		if err := mir2.Verify(m); err != nil {
			return s, fmt.Errorf("MIR2 verify after ADL index sharing: %w", err)
		}
	}
	// eZ80 ADL: widening multiplies whose product is shifted and truncated
	// become MLT forms (adl_wide_mul.go). The last MIR rewrite before
	// allocation: no other pass sees the marked instructions.
	if opt.wide24() && opt.target().Has(mir2.FeatMLT) {
		for _, f := range m.Funcs {
			mir2.RecognizeADLWideMul(f)
		}
	}

	// eZ80 ADL: no-wrap proofs for word adds of a constant, taken while the
	// MIR is still SSA (nowrap_range.go). The emitter folds sym + (i + k)
	// into (sym+k) + i only with such a proof (#370).
	if opt.wide24() && w39Int("MZ_W59_NOWRAP", 1) != 0 {
		for _, f := range m.Funcs {
			mir2.MarkADLNoWrapAdds(f)
		}
	}
	// eZ80 ADL: the conversions that keep a value's bits (pointer->pointer,
	// pointer->u16) are moves from here on (ADR 0056 Stage C), for the
	// allocator as for the emitter.
	if opt.wide24() {
		mir2.LowerADLConversions(m, opt.target())
	}

	// Register allocation: per-function PBQP, combined result for codegen.
	for _, f := range m.Funcs {
		mir2.PreallocCoalesce(f) // BUG-001 fix: union block-arg/param pairs before PBQP
	}
	profileWeights := prepareBlockProfile(m, opt, &s)
	var spillErr error
	allocate := func(calls *mir2.CallCostModel, final bool) *mir2.AllocResult {
		combined := &mir2.AllocResult{Locs: make(map[mir2.Reg]mir2.PhysLoc)}
		funcs := m.Funcs
		if calls != nil {
			funcs = allocationOrder(m)
		}
		for _, f := range funcs {
			lr := mir2.ComputeLiveness(f)
			allocationCost := allocationTable(opt, ct, f.Name)
			if w := profileWeights[f.Name]; w != nil {
				// Speed allocation only: the size profile counts bytes.
				if z, ok := mir2.AllocKnobs(allocationCost); ok && !opt.OptSize && !z.OptimizeForSize {
					z.BlockWeights = w
					allocationCost = z
				}
			}
			if z, ok := mir2.AllocKnobs(allocationCost); ok && calls != nil {
				z.Calls = calls
				allocationCost = z
			}
			var ar *mir2.AllocResult
			if z, ok := mir2.AllocKnobs(allocationCost); ok && final && spillRewriteEnabled(opt) {
				var st mir2.SpillRewriteStats
				ar, st = mir2.AllocateWithSpillRewrite(m, f, z, w39Int("MZ_W39_SPILLROUNDS", 8))
				if st.Err != nil && spillErr == nil {
					spillErr = st.Err
				}
			} else {
				ar = mir2.PBQPAllocate(f, lr, allocationCost)
			}
			for r, loc := range ar.Locs {
				combined.Locs[r] = loc
			}
			combined.Spilled = append(combined.Spilled, ar.Spilled...)
		}
		return combined
	}
	callRound := callCostsEnabled(opt) && (!opt.SkipZ80Emission || NeedsZ80Asserts(hm, opt.AssertMode))
	combined := allocate(nil, !callRound)
	// Call-aware allocation (W39 stage 1): callers are allocated again with
	// the register writes proven for their callees from a first emission
	// (pbqp_frequency.go). The final product proves its own contracts.
	if callRound {
		if writes, ok := predictCallWrites(m, combined, opt, &s); ok {
			combined = allocate(mir2.NewCallCostModel(m, writes), true)
		} else {
			combined = allocate(nil, true)
		}
	}
	if spillErr != nil {
		return s, fmt.Errorf("MIR2 verify after spill rewrite: %w", spillErr)
	}
	s.Allocation = combined

	if !opt.SkipZ80Emission || NeedsZ80Asserts(hm, opt.AssertMode) {
		// Generate the complete production module, including runtime routines.
		for _, f := range m.Funcs {
			if tr := s.Traces[f.Name]; tr != nil {
				tr.Backend = "PBQP"
			}
		}
		if err := mir2.ValidateZ80Symbols(m); err != nil {
			return s, err
		}
		if err := mir2.ValidateZ80IndirectCalls(m); err != nil {
			return s, err
		}
		fullABI, err := checkedLocalTableFullABI(m, combined, opt)
		if err != nil {
			return s, err
		}
		if opt.wide24() {
			if err := mir2.VerifyADLPointers(m, combined); err != nil {
				return s, err
			}
			mir2.AssignValueReprs(m, opt.target())
			if err := mir2.VerifyValueReprs(m, opt.target()); err != nil {
				return s, err
			}
		}
		var codegenErr error
		var validationLog *[]string
		if opt.deferZ80Validation {
			validationLog = &s.z80ValidationLog
		}
		s.Assembly, codegenErr = mir2.Z80Codegen(m, combined, mir2.Z80CodegenOptions{
			FullABI:                   fullABI,
			OptimizeForSize:           opt.OptSize,
			FunctionOptions:           variantCodegenOptions(opt),
			CalledMain:                opt.wide24() || opt.CPMApplicationEntry || opt.Runtime == mir2.Z80RuntimeAgonZ80,
			CPMApplicationEntry:       opt.CPMApplicationEntry,
			ZXApplicationEntry:        opt.ZXApplicationEntry,
			Runtime:                   opt.Runtime,
			RuntimeStackBytes:         opt.RuntimeStackBytes,
			AnnotateTStates:           opt.AnnotateTStates,
			UnsignedPairComparePolicy: s.UnsignedPairComparePolicy,
			NoExactClobbers:           opt.NoExactClobbers,
			DisableLoopRotation:       s.DisableLoopRotation,
			ValidationLog:             validationLog,
			ADL:                       opt.wide24(),
			Target:                    opt.target(),
		})
		if codegenErr != nil {
			// The shift-carry home preference can leave a relocated live-out
			// to restore between the shift and its branch; codegen refuses
			// that (the carry would be lost). A cost preference must never
			// turn a compiling module into an error: compile the complete
			// product again without it.
			if strings.Contains(codegenErr.Error(), "shift carry lost") && !opt.OptSize && !opt.disableShiftCarryPreference {
				retry := opt
				retry.disableShiftCarryPreference = true
				retry.GraceStats = nil
				retry.variantMIRReady = nil
				return compileMIRProductSteps(hm, retry, initialSteps, splitInfo, hir.LowerModuleWithOptions(hm, lowerOptions(hm, opt, nil)))
			}
			return s, codegenErr
		}

		if opt.CheckedLocalTablePath != "" {
			s.Assembly, err = applyCheckedLocalTables(s.Assembly, m, combined, opt, s.Traces)
			if err != nil {
				return s, err
			}
		}

		// Emit stubs for @extern functions not already defined in the assembly.
		// Ensure CALL targets for extern functions resolve.
		s.Assembly = emitExternStubs(s.Assembly, m)

		// Inject per-function trace annotations into the assembly.
		s.Assembly = injectTraceAnnotations(s.Assembly, s.Traces)

		// Post-assembly label audit: find referenced-but-undefined labels.
		labelWarnings := auditLabels(s.Assembly)
		if len(labelWarnings) > 0 && !opt.quietDiagnostics {
			fmt.Fprintf(os.Stderr, "[label-audit] %d undefined labels:\n", len(labelWarnings))
			for _, w := range labelWarnings {
				fmt.Fprintf(os.Stderr, "  %s\n", w)
			}
		}

		// Inject module-level compilation summary at the top.
		s.Assembly = injectModuleSummary(s.Assembly, s.Traces, labelWarnings)

		// Deduplicate labels in assembly.
		s.Assembly = dedupAsmLabels(s.Assembly)

		// Assert-sandbox variant: the same codegen options (the caller's
		// FunctionVariants are the selected variant decisions here) with
		// AssertSandbox enabled, so calls to symbols with no function in the
		// module (dropped C prototypes, host-only externs) pick up their
		// convention-register result when an assert executes them. Product
		// output above is never affected. Generated only for the final
		// product, never inside variant-search trials.
		s.FunctionVariants = opt.FunctionVariants
		assertsAllowSandbox := (opt.AssertMode != "none" && opt.AssertMode != "mir2" && opt.AssertMode != "wasm") || opt.assertSandboxEmission
		if assertsAllowSandbox && !opt.SkipZ80Emission && moduleHasAsserts(hm) {
			sandboxValidationLog := []string{}
			sandboxAsm, sandboxErr := mir2.Z80Codegen(m, combined, mir2.Z80CodegenOptions{
				FullABI:                   fullABI,
				OptimizeForSize:           opt.OptSize,
				FunctionOptions:           variantCodegenOptions(opt),
				CalledMain:                opt.wide24() || opt.CPMApplicationEntry || opt.Runtime == mir2.Z80RuntimeAgonZ80,
				CPMApplicationEntry:       opt.CPMApplicationEntry,
				ZXApplicationEntry:        opt.ZXApplicationEntry,
				Runtime:                   opt.Runtime,
				RuntimeStackBytes:         opt.RuntimeStackBytes,
				UnsignedPairComparePolicy: s.UnsignedPairComparePolicy,
				NoExactClobbers:           opt.NoExactClobbers,
				DisableLoopRotation:       s.DisableLoopRotation,
				Target:                    opt.target(),
				AssertSandbox:             true,
				ValidationLog:             &sandboxValidationLog,
			})
			if sandboxErr == nil {
				s.SandboxAssembly = emitExternStubs(sandboxAsm, m)
			}
			// A sandbox codegen error never breaks the build: the runners fall
			// back to the product assembly (the historical behavior).
		}

		// eZ80: place the ADL body in the selected output shape.
		if opt.target().CPU == "ez80" {
			s.ez80Body = s.Assembly
			s.Assembly = ez80Wrap(s.Assembly, m, opt)
		}

	}

	// Retained exported bodies make inlining a code-growth tradeoff. Assemble
	// both real allocated products; never keep a larger exported-copy variant.
	if inlineStats.ExportCopies > 0 && !opt.disableExportCopies && !opt.SkipZ80Emission && (opt.Backend == "" || opt.Backend == "z80") {
		baselineOpt := opt
		baselineOpt.disableExportCopies = true
		baselineOpt.GraceStats = nil
		// Mandatory size comparisons must produce complete allocated code even
		// when a search trial's MIR was seen before.
		baselineOpt.variantMIRReady = nil
		baselineModule := hir.LowerModuleWithOptions(hm, lowerOptions(hm, opt, nil))
		baseline, err := compileMIRProductSteps(hm, baselineOpt, initialSteps, splitInfo, baselineModule)
		if err != nil {
			return s, err
		}
		candidateBytes, candidateErrors := Assemble(s.Assembly, opt.asmTarget())
		baselineBytes, baselineErrors := Assemble(baseline.Assembly, opt.asmTarget())
		if len(candidateErrors) != 0 || len(baselineErrors) != 0 || len(candidateBytes) > len(baselineBytes) {
			return baseline, nil
		}
	}

	if opt.OptSize && !opt.disableAffinePointers && affineChanged && !opt.SkipZ80Emission && (opt.Backend == "" || opt.Backend == "z80") {
		baselineOpt := opt
		baselineOpt.disableAffinePointers = true
		baselineOpt.GraceStats = nil
		// This is the native size gate's mandatory comparison, not a search trial.
		// Refusing it at a cached MIR checkpoint would yield an empty product.
		baselineOpt.variantMIRReady = nil
		baselineModule := hir.LowerModuleWithOptions(hm, lowerOptions(hm, opt, nil))
		baseline, err := compileMIRProductSteps(hm, baselineOpt, initialSteps, splitInfo, baselineModule)
		if err != nil {
			return s, err
		}
		candidateBytes, candidateErrors := Assemble(s.Assembly, opt.asmTarget())
		baselineBytes, baselineErrors := Assemble(baseline.Assembly, opt.asmTarget())
		// Unknown sizes cannot establish profitability. In particular, do not
		// retain a candidate just because an external symbol prevents assembly.
		if len(candidateErrors) != 0 || len(baselineErrors) != 0 || len(candidateBytes) > len(baselineBytes) {
			return baseline, nil
		}
	}
	return s, nil
}

// allocationOrder is the order functions are allocated in: callees before
// callers (BuildCallGraph order, cycle members last). Allocation of one
// function never reads another's result, so the order only matters for what
// a caller may know about its callees.
func allocationOrder(m *mir2.Module) []*mir2.Func {
	var out []*mir2.Func
	seen := map[*mir2.Func]bool{}
	for _, name := range mir2.BuildCallGraph(m).Order() {
		for _, f := range m.Funcs {
			if f.Name == name && !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	for _, f := range m.Funcs {
		if !seen[f] {
			out = append(out, f)
		}
	}
	return out
}

// w39Int reads a measurement override of a W39 allocation default
// (MZ_W39_LOOPCAP, MZ_W39_LOOPBASE, MZ_W39_ACCUSE, MZ_W39_AFF, MZ_W39_CALLS,
// MZ_W39_NOACC). Products are defined by the defaults; the overrides exist so
// the measurements in the W39 report can be repeated.
func w39Int(name string, def int) int {
	if v := os.Getenv(name); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
			return n
		}
	}
	return def
}

// w39Target reports whether the W39 allocation model applies: the eZ80 speed
// profile. MZ_W39_Z80=1 applies it to the Z80 speed profile too, for the
// measurement of whether it pays there (it is not enabled for Z80).
func w39Target(opt Options) bool {
	if opt.OptSize {
		return false
	}
	return opt.target().Applies(mir2.PolicyLoopAwareAlloc) || opt.z80Backend() && w39Int("MZ_W39_Z80", 0) != 0
}

// spillRewriteEnabled reports whether memory-homed values are rewritten into
// explicit memory moves and allocated again (W39 stage 2, eZ80 speed).
func spillRewriteEnabled(opt Options) bool {
	return w39Target(opt) && w39Int("MZ_W39_SPILLRW", 1) != 0
}

// callCostsEnabled reports whether callers are allocated with the proven
// writes of their callees (eZ80 speed profile).
func callCostsEnabled(opt Options) bool {
	return w39Target(opt) && w39Int("MZ_W39_CALLS", 1) != 0
}

// predictCallWrites emits the module once with the first allocation and
// proves the callees' register writes from that text. In ADL the emission
// reads the value representations recorded here; the module is not changed
// otherwise.
func predictCallWrites(m *mir2.Module, ar *mir2.AllocResult, opt Options, s *Steps) (map[string]map[string]bool, bool) {
	if mir2.ValidateZ80Symbols(m) != nil || mir2.ValidateZ80IndirectCalls(m) != nil {
		return nil, false
	}
	fullABI, err := checkedLocalTableFullABI(m, ar, opt)
	if err != nil {
		return nil, false
	}
	if opt.wide24() {
		mir2.AssignValueReprs(m, opt.target())
	}
	writes, err := mir2.ProvenCallWrites(m, ar, mir2.Z80CodegenOptions{
		FullABI:                   fullABI,
		OptimizeForSize:           opt.OptSize,
		FunctionOptions:           variantCodegenOptions(opt),
		CalledMain:                opt.wide24() || opt.CPMApplicationEntry || opt.Runtime == mir2.Z80RuntimeAgonZ80,
		CPMApplicationEntry:       opt.CPMApplicationEntry,
		ZXApplicationEntry:        opt.ZXApplicationEntry,
		Runtime:                   opt.Runtime,
		RuntimeStackBytes:         opt.RuntimeStackBytes,
		UnsignedPairComparePolicy: s.UnsignedPairComparePolicy,
		NoExactClobbers:           opt.NoExactClobbers,
		DisableLoopRotation:       s.DisableLoopRotation,
		ADL:                       opt.wide24(),
		Target:                    opt.target(),
	})
	return writes, err == nil
}

// allocationTable is the PBQP cost table of one function: the recipe's
// size/accumulator variants, and the shift-carry home preference, which is
// a speed-profile term only (the size profile keeps its allocation byte for
// byte).
func allocationTable(opt Options, ct mir2.CostTable, name string) mir2.CostTable {
	allocationCost := ct
	if variantFor(opt, name).SizeAllocation {
		allocationCost = mir2.Z80CostTable{OptimizeForSize: true, Target: mir2.AllocTarget(ct)}
	}
	// eZ80 has no variant search (it is Z80-measured), so the accumulator
	// pressure term that the search picks per function on Z80 is on for
	// every eZ80 function in the speed profile.
	if z, ok := mir2.AllocKnobs(allocationCost); ok && (variantFor(opt, name).AccPressure || opt.target().Applies(mir2.PolicyAccPressure) && !opt.OptSize && !opt.disableEZ80AccPressure && w39Int("MZ_W39_NOACC", 0) == 0) {
		z.AccumulatorPressure = true
		allocationCost = z
	}
	// Execution-frequency weights (W39 stage 1, pbqp_frequency.go).
	if z, ok := mir2.AllocKnobs(allocationCost); ok && w39Target(opt) {
		z.LoopWeightCap = w39Int("MZ_W39_LOOPCAP", 3)
		// Base 7, not 8 (W95): measured after the emitter's index-pair
		// sequences and copy prices (ADR 0056 decision 3), the large eZ80
		// program gained on both sources with the benchmark unchanged.
		z.LoopWeightBase = w39Int("MZ_W39_LOOPBASE", 7)
		z.AccPressurePerUse = w39Int("MZ_W39_ACCUSE", 8)
		z.CopyAffinity = w39Int("MZ_W39_AFF", 1) != 0
		allocationCost = z
	}
	// Measurement switch (Stage D): the 8^depth weights alone on a target
	// whose allocation does not weight by frequency (Z80, Z80N), to compare
	// with what --profile-use does there.
	if z, ok := mir2.AllocKnobs(allocationCost); ok && !w39Target(opt) && !opt.OptSize && !z.OptimizeForSize && w39Int("MZ_W94_STATICW", 0) != 0 {
		z.LoopWeightCap, z.LoopWeightBase = 3, 8
		allocationCost = z
	}
	if z, ok := mir2.AllocKnobs(allocationCost); ok && !opt.OptSize && !opt.disableShiftCarryPreference && !z.OptimizeForSize {
		z.ShiftCarryPreference = true
		allocationCost = z
	}
	// The target's own allocator prices (ADR 0056 decision 3), speed profile
	// only: the parts the target was measured to gain from by default, all
	// parts under TargetAllocCosts; MZ_W51_TCOST=N selects the parts for
	// measurement (a mir2.TargetCostParts mask).
	if z, ok := mir2.AllocKnobs(allocationCost); ok && !opt.OptSize && !z.OptimizeForSize {
		parts := opt.target().AllocCostParts
		if opt.TargetAllocCosts {
			parts = mir2.CostAllParts
		}
		if v := w39Int("MZ_W51_TCOST", -1); v >= 0 {
			parts = mir2.TargetCostParts(v)
		}
		if parts != 0 {
			z.TargetCosts = parts
			allocationCost = z
		}
	}
	return allocationCost
}

// NeedsZ80Asserts reports whether the selected assertions need a Z80 product.
func NeedsZ80Asserts(hm *hir.Module, mode string) bool {
	if mode == "mir2" || mode == "none" || mode == "wasm" || mode == "llvm" {
		return false
	}
	for _, a := range hm.Asserts {
		if a.Via != "mir2" {
			return true
		}
	}
	for _, sb := range hm.Sandboxes {
		for _, a := range sb.Asserts {
			if a.Via != "mir2" {
				return true
			}
		}
	}
	return false
}

// CompileHIR runs the full HIR→MIR2→Z80 pipeline with default options.
// It does NOT assemble to binary; call Assemble for that.
func CompileHIR(hm *hir.Module) (string, error) {
	return CompileHIRWithOptions(hm, DefaultOptions())
}

// CompileHIRWithOptions runs the HIR→MIR2→Z80 pipeline with explicit options.
// Use this to compare output with/without specific optimisation passes.
func CompileHIRWithOptions(hm *hir.Module, opts Options) (string, error) {
	opts = normalizeTarget([]Options{opts})[0]
	if opts.CheckedLocalTableSHA256 != "" && opts.CheckedLocalTablePath == "" {
		return "", fmt.Errorf("checked local table: SHA256 requires a path")
	}
	if err := hir.ResolveErrorABI(hm); err != nil {
		return "", err
	}
	if opts.Backend != "" && opts.Backend != "z80" {
		for _, f := range hm.Funcs {
			if f.FallibleCY {
				return "", fmt.Errorf("CY error ABI requires Z80 backend")
			}
		}
	}
	if err := ValidateContractStrategy(opts); err != nil {
		return "", err
	}
	// MIR Grace has one implementation and one option/size policy in the steps
	// pipeline. Do not silently run the legacy passes for an explicit request.
	if err := mir2.ValidateRuntimeStack(opts.Runtime, opts.RuntimeStackBytes); err != nil {
		return "", err
	}
	if opts.FuseGenerators || opts.OptSize || variantSearchEnabled(hm, []Options{opts}) || len(opts.FunctionVariants) > 0 || opts.UseGrace || opts.Runtime != "" || opts.CPMApplicationEntry || opts.ZXApplicationEntry || needsZXApplication(hm) || opts.ProfileSelection != nil {
		steps, err := CompileHIRSteps(hm, opts)
		return steps.Assembly, err
	}
	hir.OptimizeAggregateABI(hm)
	policy, err := resolveUnsignedPairComparePolicy(opts)
	if err != nil {
		return "", err
	}
	if err := hir.ResolveCallSignatures(hm); err != nil {
		return "", err
	}
	if opts.ProfileSelection != nil {
		if _, err := applyPipelineProfile(hm, opts); err != nil {
			return "", err
		}
	}
	if opts.UseHIRGrace {
		if _, err := hir.RunGraceWithOptions(hm, hir.GraceOptions{OptimizeForSize: opts.OptSize}); err != nil {
			return "", err
		}
	}
	// Great Autorefactor: split high-pressure functions.
	hir.SplitHighPressure(hm)

	if err := hir.ResolveCallSignatures(hm); err != nil {
		return "", err
	}
	// Lower HIR → MIR2.
	m := hir.LowerModuleWithOptions(hm, hir.LowerOptions{DisableCountedLoops: opts.DisableCountedLoops})
	mir2.FoldConstGlobals(m)

	// Per-function optimisation passes.
	for _, f := range m.Funcs {
		mir2.EliminateDeadBlocks(f)
		mir2.ReorderBlocks(f)
		for iter := 0; iter < 100; iter++ {
			p := mir2.PropagateConstants(f)
			c := mir2.FoldConstants(f)
			si := mir2.SimplifyIdentities(f)
			e := mir2.ConstantCallElim(m, f)
			if !p && !c && !si && !e {
				break
			}
		}
		mir2.ThreadBoolJoins(f)
		mir2.NarrowLowByteMaskTests(f)
		mir2.DeadStoreElim(f)
		mir2.DeadBlockArgElim(f)
		if mir2.BranchEquiv(m, f) {
			mir2.EliminateDeadBlocks(f)
			mir2.DeadStoreElim(f)
		}
		if mir2.SplitJoinRet(f) {
			mir2.EliminateDeadBlocks(f)
		}
		if mir2.CondRetSink(f) {
			mir2.EliminateDeadBlocks(f)
		}
		mir2.HoistDiamondCommon(f)
		mir2.PrepareShiftCarry(f)
		mir2.DeadBlockArgElim(f)
		mir2.FuseAbsDiff(f)
		mir2.FuseByteAbsDiffCFG(f)
		if (opts.Backend == "" || opts.Backend == "z80") && opts.Runtime == "" && !opts.CPMApplicationEntry && !opts.ZXApplicationEntry {
			mir2.RecognizeByteLoops(f)
		}
		mir2.StrengthReduceCountedPointers(f)
		if opts.Backend == "" || opts.Backend == "z80" {
			mir2.ReuseAdjacentPointers(f)
		}
		if opts.FuseByteWords {
			mir2.FuseSequentialByteWords(f)
		}
		if opts.Backend == "" || opts.Backend == "z80" {
			mir2.MaterializeAddressMoves(f)
			mir2.ForwardCallArgumentMoves(f)
			mir2.ReassociatePointerOffsets(f)
			mir2.PackBytePairs(f)
		}
	}

	// Compare-and-select callbacks (see compileMIRProductSteps).  The legacy
	// path never runs CondRetSink, so the plain branch+ret shape is what the
	// matcher sees here.
	if mir2.InlineCompareSelect(m, nil, nil) {
		for _, f := range m.Funcs {
			mir2.PropagateCopies(f)
			mir2.DeadStoreElim(f)
		}
	}

	// Structural verification.
	if err := mir2.Verify(m); err != nil {
		return "", fmt.Errorf("MIR2 verify: %w", err)
	}

	ct := opts.target().AllocCostTable()

	// Phase 6f: inline trivial functions (≤4 instructions, single block, leaf).
	if mir2.InlineTrivial(m, 4) {
		for _, f := range m.Funcs {
			mir2.PropagateCopies(f)
			mir2.DeadStoreElim(f)
		}
	}
	mir2.PruneUnreachableFuncs(m, functionPruneRoots(hm))
	m.RenumberRegs()

	// Phase 5b: interprocedural contracts (greedy default, opt-in joint PFCCO).
	// Run BEFORE LUTGen so synthetic LUT functions keep their original param class
	// and are not re-assigned a conflicting one (BUG-004).
	if opts.ContractOpt {
		mir2.PrepareByteLoopContracts(m)
		cs := optimizePipelineContracts(m, ct, opts.ContractStrategy)
		mir2.ApplyContracts(m, cs)
	}
	if !opts.DisableFlagReturns && (opts.Backend == "" || opts.Backend == "z80") {
		if _, err := mir2.ApplyFlagReturnContracts(m, nil); err != nil {
			return "", err
		}
	}

	// Module-level: replace ranged-param pure functions with LUTs.
	// Must run AFTER contract optimisation (see above).
	mir2.LUTGen(m)

	// Word multiplies of zero-extended bytes read the bytes (see above).
	if opts.Backend == "" || opts.Backend == "z80" {
		for _, f := range m.Funcs {
			mir2.NarrowWideningByteMul(f)
		}
	}

	// Register allocation: per-function PBQP, combined result for codegen.
	combined := &mir2.AllocResult{Locs: make(map[mir2.Reg]mir2.PhysLoc)}
	for _, f := range m.Funcs {
		mir2.PreallocCoalesce(f) // BUG-001 fix: union block-arg/param pairs before PBQP
		lr := mir2.ComputeLiveness(f)
		ar := mir2.PBQPAllocate(f, lr, ct)
		for r, loc := range ar.Locs {
			combined.Locs[r] = loc
		}
		combined.Spilled = append(combined.Spilled, ar.Spilled...)
	}

	// MIR2 VM assertion checks (skip "z80"-only asserts).
	if err := RunAssertsMIR2(hm, m); err != nil {
		return "", err
	}

	// Insert explicit A-register saves before destructive ops.
	for _, f := range m.Funcs {
		if err := mir2.InsertAccSaves(f, combined); err != nil {
			return "", err
		}
	}

	// Z80 assembly text.
	if err := mir2.ValidateZ80IndirectCalls(m); err != nil {
		return "", err
	}
	if err := mir2.ValidateZ80Symbols(m); err != nil {
		return "", err
	}
	fullABI, err := checkedLocalTableFullABI(m, combined, opts)
	if err != nil {
		return "", err
	}
	asm, err := mir2.Z80Codegen(m, combined, mir2.Z80CodegenOptions{UnsignedPairComparePolicy: policy, OptimizeForSize: opts.OptSize, NoExactClobbers: opts.NoExactClobbers, FullABI: fullABI, DisableLoopRotation: opts.DisableLoopRotation || measuredLoopConfiguration(hm, opts), Target: opts.target()})
	if err != nil {
		return "", err
	}

	if opts.CheckedLocalTablePath != "" {
		if !opts.OptSize || opts.Backend != "" && opts.Backend != "z80" || opts.ProfileSelection != nil && opts.CheckedLocalTableSHA256 == "" {
			return "", fmt.Errorf("checked local tables require Z80 OptSize and a content pin for PGO")
		}
		asm, err = applyCheckedLocalTables(asm, m, combined, opts, nil)
		if err != nil {
			return "", err
		}
	}

	// Z80 binary assertion checks (skip "mir2"-only asserts).
	if err := RunAssertsZ80Target(hm, m, combined, asm, opts.target()); err != nil {
		return "", err
	}
	return asm, nil
}

// RunAsserts evaluates all compile-time assertions on both MIR2 VM and Z80 binary.
// Kept for external callers; internally the pipeline calls RunAssertsMIR2 + RunAssertsZ80.
func RunAsserts(hm *hir.Module, m *mir2.Module) error {
	return RunAssertsMIR2(hm, m)
}

// RunAssertsMIR2 evaluates compile-time assertions via the MIR2 VM.
// Top-level asserts get a fresh VM each (fully isolated).
// Sandbox blocks share one VM across all their asserts (sequential, shared heap).
// Skips assertions with Via=="z80".
func RunAssertsMIR2(hm *hir.Module, m *mir2.Module) error {
	// Top-level asserts: fresh VM per assert (isolated).
	for _, a := range hm.Asserts {
		if a.Via == "z80" {
			continue
		}
		vm := mir2.NewVM(m)
		prepareVM(vm)
		if err := hm.RecordAssert(runOneAssertMIR2(vm, a)); err != nil {
			return err
		}
	}
	// Sandbox blocks: one shared VM per sandbox.
	for _, sb := range hm.Sandboxes {
		vm := mir2.NewVM(m)
		prepareVM(vm)
		for _, a := range sb.Asserts {
			if a.Via == "z80" {
				continue
			}
			if err := hm.RecordAssert(runOneAssertMIR2(vm, a)); err != nil {
				return fmt.Errorf("sandbox %q: %w", sb.Name, err)
			}
		}
	}
	return nil
}

// prepareVM registers optional host functions (canvas, etc.) on a fresh VM.
func prepareVM(vm *mir2.VM) {
	mir2.RegisterCanvasHosts(vm)
}

// runOneAssertMIR2 evaluates a single compile-time assertion on the given VM.
func runOneAssertMIR2(vm *mir2.VM, a hir.Assert) error {
	if vm == nil || vm.Module == nil {
		return fmt.Errorf("line %d: assert %q [mir2]: missing module", a.Line, a.Source)
	}
	fn := vm.Module.FuncByName(a.FuncName)
	if fn == nil {
		return fmt.Errorf("line %d: assert %q [mir2]: function %q not found", a.Line, a.Source, a.FuncName)
	}
	wants := a.ExpectedMulti
	if len(wants) == 0 {
		wants = []int64{a.Expected}
	}
	returns := fn.Contract.Returns
	if len(returns) < len(wants) {
		return fmt.Errorf("line %d: assert %q [mir2]: return contract has %d values, want %d", a.Line, a.Source, len(returns), len(wants))
	}
	for i := range wants {
		if returns[i].Ty == nil {
			return fmt.Errorf("line %d: assert %q [mir2]: return[%d] has no type", a.Line, a.Source, i)
		}
	}
	args := make([]mir2.Value, len(a.Args))
	for i, v := range a.Args {
		args[i] = mir2.Value{I: v}
	}
	// Resolve string args: replace placeholder 0 with actual heap address.
	for idx, sym := range a.StringArgs {
		addr, err := vm.ResolveSymbol(sym)
		if err != nil {
			return fmt.Errorf("line %d: assert %q: string arg %q: %w", a.Line, a.Source, sym, err)
		}
		args[idx] = mir2.Value{I: addr}
	}
	rets, err := vm.Call(a.FuncName, args)
	if err != nil {
		return fmt.Errorf("line %d: assert %q [mir2]: VM error: %w", a.Line, a.Source, err)
	}
	if len(rets) == 0 {
		return fmt.Errorf("line %d: assert %q [mir2]: function returned no value", a.Line, a.Source)
	}
	if len(a.ExpectedMulti) > 0 {
		if len(rets) < len(a.ExpectedMulti) {
			return fmt.Errorf("line %d: assert %q [mir2]: function returned %d values, want %d",
				a.Line, a.Source, len(rets), len(a.ExpectedMulti))
		}
		for i, want := range a.ExpectedMulti {
			if !hir.AssertValueMatches(rets[i].I, want, returns[i].Ty) {
				return fmt.Errorf("line %d: assert %q [mir2]: return[%d] got %s, want %d",
					a.Line, a.Source, i, hir.FormatAssertValue(rets[i].I, returns[i].Ty), want)
			}
		}
	} else {
		if !hir.AssertValueMatches(rets[0].I, a.Expected, returns[0].Ty) {
			return fmt.Errorf("line %d: assert %q [mir2]: got %s, want %d",
				a.Line, a.Source, hir.FormatAssertValue(rets[0].I, returns[0].Ty), a.Expected)
		}
	}
	return nil
}

const assertLoadAddr = 0x8000

// RunAssertsZ80 evaluates compile-time assertions by assembling the generated Z80
// and running each function call on the MZE emulator.  Skips Via=="mir2" asserts.
//
// Top-level asserts: fresh emulator per assert (isolated).
// Sandbox blocks: one shared emulator — memory (globals) persists between calls.
//
// Uses the actual register allocation (ar) to determine which physical register
// holds each parameter — the contract optimizer may place params in unexpected
// registers (e.g. second u8 param in C rather than B).
func RunAssertsZ80(hm *hir.Module, m *mir2.Module, ar *mir2.AllocResult, asmSrc string) error {
	return RunAssertsZ80Target(hm, m, ar, asmSrc, mir2.TargetZ80)
}

// RunAssertsZ80Target runs the Z80 assertions on the CPU target t names: the
// Z80N emulator for TargetZ80N (its text uses the Z80N instructions), the
// Z80 otherwise.
func RunAssertsZ80Target(hm *hir.Module, m *mir2.Module, ar *mir2.AllocResult, asmSrc string, t *mir2.Target) error {
	hasZ80 := false
	for _, a := range hm.Asserts {
		if a.Via != "mir2" {
			hasZ80 = true
			break
		}
	}
	if !hasZ80 {
		for _, sb := range hm.Sandboxes {
			for _, a := range sb.Asserts {
				if a.Via != "mir2" {
					hasZ80 = true
					break
				}
			}
			if hasZ80 {
				break
			}
		}
	}
	if !hasZ80 {
		return nil
	}

	// Build MIR2 function lookup for contract/ABI info.
	mir2Funcs := make(map[string]*mir2.Func, len(m.Funcs))
	for _, f := range m.Funcs {
		mir2Funcs[f.Name] = f
	}
	// Build HIR function lookup for return-type info.
	hirFuncs := make(map[string]*hir.Func, len(hm.Funcs))
	for _, f := range hm.Funcs {
		hirFuncs[f.Name] = f
	}

	// Top-level asserts: fresh emulator each.
	for _, a := range hm.Asserts {
		if a.Via == "mir2" {
			continue
		}
		z := newTargetEmulator(t)
		if err := hm.RecordAssert(runOneAssertZ80(z, a, mir2Funcs, hirFuncs, ar, asmSrc)); err != nil {
			return err
		}
	}

	// Sandbox blocks: one shared emulator per sandbox.
	// First assert loads program code; subsequent asserts only overwrite the
	// trampoline region — globals in Z80 memory persist between calls.
	for _, sb := range hm.Sandboxes {
		z := newTargetEmulator(t)
		first := true
		trampolineBytes := 64
		for _, a := range sb.Asserts {
			if mf := mir2Funcs[a.FuncName]; mf != nil {
				trampolineBytes = max(trampolineBytes, trampolineSize(a, mf, ar))
			}
		}
		for _, a := range sb.Asserts {
			if a.Via == "mir2" {
				continue
			}
			if err := hm.RecordAssert(runOneAssertZ80Sandbox(z, a, mir2Funcs, hirFuncs, ar, asmSrc, trampolineBytes, first)); err != nil {
				return fmt.Errorf("sandbox %q: %w", sb.Name, err)
			}
			first = false
		}
	}
	return nil
}

// runOneAssertZ80 runs a single assert on a fresh emulator (top-level, isolated).
func runOneAssertZ80(z *emulator.RemogattoZ80, a hir.Assert,
	mir2Funcs map[string]*mir2.Func, hirFuncs map[string]*hir.Func,
	ar *mir2.AllocResult, asmSrc string) error {

	mf := mir2Funcs[a.FuncName]
	if mf == nil {
		return fmt.Errorf("line %d: assert %q [z80]: function %q not found in MIR2", a.Line, a.Source, a.FuncName)
	}

	boot := buildAssertBootstrap(assertLoadAddr, a, mf, ar)
	src := boot + "\n" + withAssertSandboxStubs(asmSrc, mir2Funcs)

	as := assemblerFor(z)
	res, err := as.AssembleString(src)
	if err != nil {
		if os.Getenv("ASSERT_DEBUG_ASM") != "" {
			fmt.Fprintf(os.Stderr, "[ASSERT-ASM] %s:\n%s\n", a.FuncName, src)
		}
		return fmt.Errorf("line %d: assert %q [z80]: assemble: %w", a.Line, a.Source, err)
	}
	if len(res.Errors) > 0 {
		if os.Getenv("ASSERT_DEBUG_ASM") != "" {
			fmt.Fprintf(os.Stderr, "[ASSERT-ASM] %s:\n%s\n", a.FuncName, src)
		}
		return fmt.Errorf("line %d: assert %q [z80]: assemble errors: %v", a.Line, a.Source, res.Errors[0])
	}

	if lerr := z.LoadMemory(assertLoadAddr, res.Binary); lerr != nil {
		return fmt.Errorf("line %d: assert %q [z80]: load: %w", a.Line, a.Source, lerr)
	}
	z.SetPC(assertLoadAddr)
	if rerr := z.Run(); rerr != nil {
		return fmt.Errorf("line %d: assert %q [z80]: run: %w", a.Line, a.Source, rerr)
	}

	return checkAssertZ80Result(z, a, mf, hirFuncs)
}

// RunZ80Cycles executes one call of fnName with literal arguments on a fresh
// emulator, exactly as an assertion would, and reports the T-states spent
// plus the single return value. It exists for measurements: correctness
// verdicts belong to RunAssertsZ80.
func RunZ80Cycles(hm *hir.Module, m *mir2.Module, ar *mir2.AllocResult, asmSrc, fnName string, args []int64) (cycles int64, ret int64, err error) {
	mir2Funcs := make(map[string]*mir2.Func, len(m.Funcs))
	for _, f := range m.Funcs {
		mir2Funcs[f.Name] = f
	}
	hirFuncs := make(map[string]*hir.Func, len(hm.Funcs))
	for _, f := range hm.Funcs {
		hirFuncs[f.Name] = f
	}
	mf := mir2Funcs[fnName]
	if mf == nil {
		return 0, 0, fmt.Errorf("z80 cycles: function %q not found in MIR2", fnName)
	}
	a := hir.Assert{FuncName: fnName, Args: args, Source: "z80 cycles"}
	z := emulator.NewRemogattoZ80()
	if err := runOneAssertZ80Raw(z, a, mf, hirFuncs, ar, asmSrc, mir2Funcs); err != nil {
		return 0, 0, err
	}
	if len(mf.Contract.Returns) == 0 {
		return int64(z.GetCycles()), 0, nil
	}
	value, err := readAssertZ80Return(z, mf.Contract.Returns[0])
	if err != nil {
		return 0, 0, err
	}
	return int64(z.GetCycles()), value, nil
}

// runOneAssertZ80Raw is runOneAssertZ80 without the result check.
func runOneAssertZ80Raw(z *emulator.RemogattoZ80, a hir.Assert, mf *mir2.Func,
	hirFuncs map[string]*hir.Func, ar *mir2.AllocResult, asmSrc string, mir2Funcs map[string]*mir2.Func) error {
	boot := buildAssertBootstrap(assertLoadAddr, a, mf, ar)
	src := boot + "\n" + withAssertSandboxStubs(asmSrc, mir2Funcs)
	as := assemblerFor(z)
	res, err := as.AssembleString(src)
	if err != nil {
		return fmt.Errorf("assert %q [z80]: assemble: %w", a.Source, err)
	}
	if len(res.Errors) > 0 {
		return fmt.Errorf("assert %q [z80]: assemble errors: %v", a.Source, res.Errors[0])
	}
	if lerr := z.LoadMemory(assertLoadAddr, res.Binary); lerr != nil {
		return fmt.Errorf("assert %q [z80]: load: %w", a.Source, lerr)
	}
	z.SetPC(assertLoadAddr)
	if rerr := z.Run(); rerr != nil {
		return fmt.Errorf("assert %q [z80]: run: %w", a.Source, rerr)
	}
	return nil
}

// runOneAssertZ80Sandbox runs a single assert on a shared emulator (sandbox).
// Uses a NOP-padded trampoline sized for every assert in the sandbox so the
// code section (and globals) always lives at the same addresses.
// On subsequent calls, only overwrites the trampoline region — globals persist.
func runOneAssertZ80Sandbox(z *emulator.RemogattoZ80, a hir.Assert,
	mir2Funcs map[string]*mir2.Func, hirFuncs map[string]*hir.Func,
	ar *mir2.AllocResult, asmSrc string, trampolineBytes int, first bool) error {

	mf := mir2Funcs[a.FuncName]
	if mf == nil {
		return fmt.Errorf("line %d: assert %q [z80]: function %q not found in MIR2", a.Line, a.Source, a.FuncName)
	}

	// Build a fixed-size trampoline: bootstrap + NOP padding to trampolineBytes.
	boot := buildAssertBootstrap(assertLoadAddr, a, mf, ar)
	padCount := trampolineBytes - trampolineSize(a, mf, ar)
	nops := ""
	for i := 0; i < padCount; i++ {
		nops += "    NOP\n"
	}
	// Insert NOPs between the ORG line and the first instruction — actually,
	// the bootstrap starts with ORG, then instructions, then HALT.
	// Easier: append NOPs after HALT (they're unreachable, just padding).
	src := boot + nops + withAssertSandboxStubs(asmSrc, mir2Funcs)

	as := assemblerFor(z)
	res, err := as.AssembleString(src)
	if err != nil {
		return fmt.Errorf("line %d: assert %q [z80]: assemble: %w", a.Line, a.Source, err)
	}
	if len(res.Errors) > 0 {
		return fmt.Errorf("line %d: assert %q [z80]: assemble errors: %v", a.Line, a.Source, res.Errors[0])
	}

	if first {
		// Load everything: trampoline + code + globals (all zero-init).
		if lerr := z.LoadMemory(assertLoadAddr, res.Binary); lerr != nil {
			return fmt.Errorf("line %d: assert %q [z80]: load: %w", a.Line, a.Source, lerr)
		}
	} else {
		// Only overwrite the trampoline region — code is identical, globals persist.
		for i := 0; i < trampolineBytes && i < len(res.Binary); i++ {
			z.SetMemory(uint16(assertLoadAddr+i), res.Binary[i])
		}
	}

	z.Unhalt()
	z.SetPC(assertLoadAddr)
	if rerr := z.Run(); rerr != nil {
		return fmt.Errorf("line %d: assert %q [z80]: run: %w", a.Line, a.Source, rerr)
	}

	return checkAssertZ80Result(z, a, mf, hirFuncs)
}

// buildAssertBootstrap generates the ORG + LD SP + LD args + CALL + DI + HALT prefix.
func buildAssertBootstrap(org int, a hir.Assert, mf *mir2.Func, ar *mir2.AllocResult) string {
	var boot strings.Builder
	fmt.Fprintf(&boot, "    ORG 0x%04X\n", org)
	boot.WriteString("    LD SP, 0xFF00\n")
	// String arguments are interned as data labels in the emitted assembly
	// (_mir2_str_N); the raw value in a.Args is a placeholder 0. The mir2
	// runner resolves the same symbols via vm.ResolveSymbol; here we emit the
	// label so the assembler resolves the real address.
	strLabels := make(map[int]string, len(a.StringArgs))
	for idx, sym := range a.StringArgs {
		strLabels[idx] = asmutil.SanitizeZ80Label(sym)
	}
	// Hidden result storage is reserved below this invocation's initial SP;
	// source assertion arguments and their fingerprints remain unchanged.
	args := append([]int64(nil), a.Args...)
	bufferTop := int64(0xFF00)
	for _, slot := range mf.Contract.StructReturnBuffers {
		bufferTop -= int64(max(1, mir2.ByteWidth(slot.Ty)))
		args = append(args, bufferTop)
	}
	if len(mf.Contract.StructReturnBuffers) > 0 {
		fmt.Fprintf(&boot, "    LD SP, %d\n", bufferTop)
	}
	// Initialize spill slots before registers: the byte stores use A, which may
	// itself hold another argument at the call boundary.
	for i, arg := range args {
		if i >= len(mf.Contract.Params) {
			break
		}
		param := mf.Contract.Params[i]
		loc := assertParamLocation(param, ar)
		if loc.Kind != mir2.LocMem {
			continue
		}
		label := mir2.Z80SpillLabel(mf.Name, param.Reg)
		if strLabel, isStr := strLabels[i]; isStr {
			// A string pointer spilled to memory: build the address in HL
			// (registers are re-established by the loop below) and store both
			// bytes through A.
			fmt.Fprintf(&boot, "    LD HL, %s\n", strLabel)
			fmt.Fprintf(&boot, "    LD A, L\n    LD (%s), A\n", label)
			fmt.Fprintf(&boot, "    LD A, H\n    LD (%s+1), A\n", label)
			continue
		}
		for b := range mir2.NativeSpillWidth(param.Ty) {
			suffix := ""
			if b > 0 {
				suffix = fmt.Sprintf("+%d", b)
			}
			fmt.Fprintf(&boot, "    LD A, %d\n    LD (%s%s), A\n", (uint64(arg)>>(8*b))&0xff, label, suffix)
		}
	}
	for i, arg := range args {
		if i >= len(mf.Contract.Params) {
			break
		}
		param := mf.Contract.Params[i]
		loc := assertParamLocation(param, ar)
		if loc.Kind == mir2.LocMem || loc.Name == "" {
			continue
		}
		if strLabel, isStr := strLabels[i]; isStr {
			fmt.Fprintf(&boot, "    LD %s, %s\n", loc.Name, strLabel)
			continue
		}
		fmt.Fprintf(&boot, "    LD %s, %d\n", loc.Name, arg)
	}
	fmt.Fprintf(&boot, "    CALL %s\n", asmutil.SanitizeZ80Label(a.FuncName))
	boot.WriteString("    DI\n    HALT\n")
	return boot.String()
}

// assertParamLocation uses the production allocation when available. The
// contract class is the fallback for backends that do not publish locations.
func assertParamLocation(param mir2.Param, ar *mir2.AllocResult) mir2.PhysLoc {
	if ar != nil {
		if loc, ok := ar.Locs[param.Reg]; ok {
			return loc
		}
	}
	name := ""
	switch param.Class {
	case mir2.ClassAcc:
		name = "A"
	case mir2.ClassGeneral, mir2.ClassCounter:
		name = "B"
	case mir2.ClassRegC:
		name = "C"
	case mir2.ClassRegD:
		name = "D"
	case mir2.ClassRegE:
		name = "E"
	case mir2.ClassRegH:
		name = "H"
	case mir2.ClassRegL:
		name = "L"
	case mir2.ClassPointer:
		name = "HL"
	case mir2.ClassIndex:
		name = "DE"
	case mir2.ClassPair:
		name = "BC"
	}
	return mir2.PhysLoc{Kind: mir2.LocReg, Name: name}
}

// trampolineSize counts the emitted instruction bytes exactly, so sandbox
// trampolines keep their shared code and data at a stable address.
func trampolineSize(a hir.Assert, mf *mir2.Func, ar *mir2.AllocResult) int {
	size := 8 // LD SP,nn + CALL nn + DI + HALT
	strLabels := make(map[int]string, len(a.StringArgs))
	for idx, sym := range a.StringArgs {
		strLabels[idx] = asmutil.SanitizeZ80Label(sym)
	}
	for i := range a.Args {
		if i >= len(mf.Contract.Params) {
			break
		}
		param := mf.Contract.Params[i]
		loc := assertParamLocation(param, ar)
		if loc.Kind == mir2.LocMem {
			if _, isStr := strLabels[i]; isStr {
				// LD HL,label + LD A,L + LD (nn),A + LD A,H + LD (nn+1),A
				size += 11
			} else {
				size += 5 * max(1, (param.Ty.Width()+7)/8) // LD A,n + LD (nn),A per byte
			}
			continue
		}
		switch loc.Name {
		case "HL", "DE", "BC", "SP":
			size += 3
		case "IX", "IY":
			size += 4
		case "IXH", "IXL", "IYH", "IYL":
			size += 3
		case "":
			// No instruction emitted.
		default:
			size += 2
		}
	}
	return size
}

// checkAssertZ80Result reads the result register and compares against expected.
func checkAssertZ80Result(z *emulator.RemogattoZ80, a hir.Assert,
	mf *mir2.Func, hirFuncs map[string]*hir.Func) error {

	if len(a.ExpectedMulti) > 0 {
		if len(mf.Contract.Returns) < len(a.ExpectedMulti) {
			return fmt.Errorf("line %d: assert %q [z80]: function returned %d values, want %d",
				a.Line, a.Source, len(mf.Contract.Returns), len(a.ExpectedMulti))
		}
		for i, want := range a.ExpectedMulti {
			ret := mf.Contract.Returns[i]
			value, err := readAssertZ80Return(z, ret)
			if err != nil {
				return err
			}

			if !hir.AssertValueMatches(value, want, ret.Ty) {
				return fmt.Errorf("line %d: assert %q [z80]: return[%d] got %s, want %d",
					a.Line, a.Source, i, hir.FormatAssertValue(value, ret.Ty), want)
			}
		}
	} else {
		ret := mir2.Return{Ty: mir2.TyU8, Class: mir2.ClassAcc}
		if len(mf.Contract.Returns) > 0 {
			ret = mf.Contract.Returns[0]
		} else if hf := hirFuncs[a.FuncName]; hf != nil && hf.RetTy != mir2.TyVoid {
			ret.Ty = hf.RetTy
			if hf.RetTy.Width() > 8 {
				ret.Class = mir2.ClassPointer
			}
		}
		got, err := readAssertZ80Return(z, ret)
		if err != nil {
			return err
		}
		if !hir.AssertValueMatches(got, a.Expected, ret.Ty) {
			return fmt.Errorf("line %d: assert %q [z80]: got %s, want %d",
				a.Line, a.Source, hir.FormatAssertValue(got, ret.Ty), a.Expected)
		}
	}
	return nil
}

// Native MIR values use a bit-pattern representation, like VM.Value. Wide
// pair returns occupy the corresponding main and alternate pairs.
// flagReturnHolds reports whether the flag byte f holds true for a result
// returned as the flag condition cond.
func flagReturnHolds(cond mir2.CmpCond, f byte) (bool, error) {
	switch cond {
	case mir2.CmpEq:
		return f&0x40 != 0, nil
	case mir2.CmpNe:
		return f&0x40 == 0, nil
	case mir2.CmpLt:
		return f&1 != 0, nil
	case mir2.CmpGe:
		return f&1 == 0, nil
	}
	return false, fmt.Errorf("unsupported return flag condition %v", cond)
}

func readAssertZ80Return(z *emulator.RemogattoZ80, ret mir2.Return) (int64, error) {
	regs := z.GetRegisters()
	location := mir2.ReturnLocation(ret.Class, ret.Ty)
	var value uint64
	switch location {
	case "A":
		value = uint64(regs.A)
	case "B":
		value = uint64(regs.BC >> 8)
	case "C":
		value = uint64(regs.BC & 255)
	case "D":
		value = uint64(regs.DE >> 8)
	case "E":
		value = uint64(regs.DE & 255)
	case "H":
		value = uint64(regs.HL >> 8)
	case "L":
		value = uint64(regs.HL & 255)
	case "HL":
		value = uint64(regs.HL)
	case "DE":
		value = uint64(regs.DE)
	case "BC":
		value = uint64(regs.BC)
	case "IX":
		value = uint64(regs.IX)
	case "IY":
		value = uint64(regs.IY)
	case "F":
		truth, err := flagReturnHolds(ret.FlagCond, regs.F)
		if err != nil {
			return 0, err
		}
		if truth {
			value = 1
		}
	default:
		return 0, fmt.Errorf("unsupported return location %s", location)
	}
	width := ret.Ty.Width()
	if width > 16 {
		shadow := z.GetShadowRegisters()
		switch location {
		case "HL":
			value |= uint64(shadow.HL) << 16
		case "DE":
			value |= uint64(shadow.DE) << 16
		case "BC":
			value |= uint64(shadow.BC) << 16
		default:
			return 0, fmt.Errorf("unsupported wide return location %s", location)
		}
	}
	if width == 24 {
		value &= 0xffffff // The ABI returns three bytes, not the fourth shadow-register byte.
	}
	return int64(value), nil
}

// Assemble assembles .a80 text to a binary using MZA.
// target: "cpm", "zxspectrum", "generic" (default).
func Assemble(asmSrc string, target string) ([]byte, []error) {
	return AssembleCPU(asmSrc, target, false)
}

// AssembleCPU is Assemble with the Z80N extensions enabled when z80n is set
// (a -b z80n product), on any platform target.
func AssembleCPU(asmSrc string, target string, z80n bool) ([]byte, []error) {
	if dumpPath := os.Getenv("MINZ_DUMP_FINAL_ASM"); dumpPath != "" {
		_ = os.WriteFile(dumpPath, []byte(asmSrc), 0644)
	}
	a := z80asm.NewAssembler()
	if target != "" {
		t, err := z80asm.ParseTarget(target)
		if err == nil {
			a.SetTarget(t)
		}
	}
	if z80n {
		a.SetCPUMode(z80asm.CPUModeZ80N)
	}
	res, err := a.AssembleString(asmSrc)
	if err != nil {
		return nil, []error{err}
	}
	if len(res.Errors) > 0 {
		errs := make([]error, len(res.Errors))
		for i, e := range res.Errors {
			errs[i] = e
		}
		return nil, errs
	}
	// Apply target-specific output format (e.g. Agon MOS header).
	if target != "" {
		t2, _ := z80asm.ParseTarget(target)
		cfg := z80asm.GetTargetConfig(t2)
		if cfg != nil && cfg.OutputFormat.Generator != nil {
			formatted, fmtErr := cfg.OutputFormat.Generator(res)
			if fmtErr != nil {
				return nil, []error{fmtErr}
			}
			return formatted, nil
		}
	}
	return res.Binary, nil
}

// auditLabels scans assembly text for referenced-but-undefined labels.
// Returns a list of warning strings for each undefined label found.
func auditLabels(asm string) []string {
	defined := make(map[string]bool)
	referenced := make(map[string]bool)
	lines := strings.Split(asm, "\n")

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		// Skip comments and empty lines
		if trimmed == "" || strings.HasPrefix(trimmed, ";") {
			continue
		}
		// EQU creates a symbol without a colon, including function aliases.
		fields := strings.Fields(strings.SplitN(trimmed, ";", 2)[0])
		if len(fields) >= 3 && strings.EqualFold(fields[1], "EQU") && isLabel(fields[0]) {
			defined[fields[0]] = true
		}
		// Label definition: "label:" at start (possibly with indent)
		if idx := strings.IndexByte(trimmed, ':'); idx > 0 {
			candidate := trimmed[:idx]
			// Must be a valid label (letters, digits, _, $, .)
			if isLabel(candidate) && !isInstruction(candidate) {
				defined[candidate] = true
			}
		}
		// References: operands after instructions
		// Look for _spill_*, _tsmc_*, _mir2_str_*, _vir_mem*, and function calls
		for _, prefix := range []string{"_spill_", "_tsmc_", "_mir2_str_", "_vir_mem"} {
			for idx := 0; ; {
				pos := strings.Index(trimmed[idx:], prefix)
				if pos < 0 {
					break
				}
				pos += idx
				end := pos
				for end < len(trimmed) && (trimmed[end] == '_' || trimmed[end] == '.' ||
					(trimmed[end] >= 'a' && trimmed[end] <= 'z') ||
					(trimmed[end] >= 'A' && trimmed[end] <= 'Z') ||
					(trimmed[end] >= '0' && trimmed[end] <= '9')) {
					end++
				}
				label := trimmed[pos:end]
				if len(label) > len(prefix) {
					referenced[label] = true
				}
				idx = end
			}
		}
		// CALL/JP/JR targets
		for _, inst := range []string{"CALL ", "JP ", "JR ", "JP NZ, ", "JP Z, ", "JP NC, ", "JP C, ",
			"JR NZ, ", "JR Z, ", "JR NC, ", "JR C, ", "DJNZ "} {
			if idx := strings.Index(trimmed, inst); idx >= 0 {
				target := strings.TrimSpace(trimmed[idx+len(inst):])
				// Remove trailing comments
				if ci := strings.IndexByte(target, ';'); ci >= 0 {
					target = strings.TrimSpace(target[:ci])
				}
				if isLabel(target) && len(target) > 0 {
					referenced[target] = true
				}
			}
		}
	}

	var warnings []string
	for ref := range referenced {
		if !defined[ref] {
			warnings = append(warnings, ref)
		}
	}
	sort.Strings(warnings)
	return warnings
}

// isLabel returns true if s looks like a valid assembly label.
func isLabel(s string) bool {
	if len(s) == 0 {
		return false
	}
	first := s[0]
	if first != '_' && first != '.' && !(first >= 'a' && first <= 'z') && !(first >= 'A' && first <= 'Z') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c != '_' && c != '.' && c != '$' &&
			!(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') &&
			!(c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// isInstruction returns true if s is a Z80 instruction mnemonic (to avoid
// treating "LD:" or "CP:" as labels in the audit).
func isInstruction(s string) bool {
	upper := strings.ToUpper(s)
	switch upper {
	case "LD", "CP", "ADD", "SUB", "AND", "OR", "XOR", "INC", "DEC",
		"PUSH", "POP", "CALL", "RET", "JP", "JR", "NOP", "HALT", "DI", "EI",
		"DB", "DW", "DS", "ORG", "EQU", "INCLUDE":
		return true
	}
	return false
}

// withAssertSandboxStubs gives call/jump targets that have no executable
// body a stub, in the assert sandbox only. Two shapes exist: labels the
// assembly never defines (prototypes dropped by the C frontend — they get an
// appended definition) and empty labels (addressless @extern functions whose
// body lives on the host — the stub is inserted directly after the bare
// label, which product output keeps so linking stays honest). Without this,
// a forced-z80 assert assembles to an error or falls through the label into
// unrelated code. The stub returns zeroes in A and HL, which covers void,
// u8 and u16 externs that asserted code treats as opaque host effects.
// A defined label only counts as empty when the module says the symbol is an
// extern function without blocks — a function whose body merely begins with
// a local label is never touched.
func withAssertSandboxStubs(asmSrc string, mir2Funcs map[string]*mir2.Func) string {
	lines := strings.Split(asmSrc, "\n")
	externNoBlocks := map[string]bool{}
	for _, f := range mir2Funcs {
		if len(f.Blocks) == 0 && !f.Attrs.HasAsm {
			externNoBlocks[asmutil.SanitizeZ80Label(f.Name)] = true
		}
	}
	hasBody := map[string]bool{} // label name → defined with an instruction or data
	seen := map[string]bool{}
	var referenced []string
	for i, line := range lines {
		code, _, _ := strings.Cut(line, ";")
		code = strings.TrimSpace(code)
		if code == "" {
			continue
		}
		if name, rest, ok := cutAsmLabelDef(code); ok {
			if rest != "" {
				// "name: DS 2, 0" — the definition carries its body on the
				// same line; appending a stub would define the label twice.
				hasBody[name] = true
				continue
			}
			// A bare label has a body when the next significant line is an
			// instruction or data; consecutive labels (the nanz @extern
			// section) are empty.
			body := ""
			for _, next := range lines[i+1:] {
				nc, _, _ := strings.Cut(next, ";")
				nc = strings.TrimSpace(nc)
				if nc == "" {
					continue
				}
				body = nc
				break
			}
			hasBody[name] = body != "" && !strings.HasSuffix(body, ":")
			continue
		}
		// "name EQU expr" defines the symbol too (function aliases): never
		// append a stub label for it.
		if fields := strings.Fields(code); len(fields) >= 3 && strings.EqualFold(fields[1], "EQU") {
			hasBody[fields[0]] = true
			continue
		}
		fields := strings.Fields(code)
		if len(fields) < 2 {
			continue
		}
		switch strings.ToUpper(fields[0]) {
		case "CALL", "JP", "JR", "JRS", "DJNZ":
		default:
			continue
		}
		target := fields[len(fields)-1]
		if !isAsmSymbolTarget(target) || seen[target] {
			continue
		}
		seen[target] = true
		referenced = append(referenced, target)
	}
	stubBody := []string{"    XOR A", "    LD L, A", "    LD H, A", "    RET", ""}
	out := make([]string, 0, len(lines)+4*len(referenced))
	appended := false
	for _, line := range lines {
		out = append(out, line)
		code, _, _ := strings.Cut(line, ";")
		code = strings.TrimSpace(code)
		name, _, ok := cutAsmLabelDef(code)
		if !ok || hasBody[name] || !seen[name] || !externNoBlocks[name] {
			continue
		}
		// Empty label of a referenced extern: insert the stub body in place
		// (appending would define the label twice).
		out = append(out, stubBody...)
		appended = true
	}
	var missing []string
	for _, target := range referenced {
		scoped := target
		if i := strings.LastIndexByte(scoped, '.'); i >= 0 {
			scoped = scoped[i:]
		}
		// A target the assembly defines as a label is handled by the in-place
		// insertion above (empty) or already has a body — either way done.
		if _, ok := hasBody[target]; ok {
			continue
		}
		if _, ok := hasBody[scoped]; ok {
			continue
		}
		missing = append(missing, target)
	}
	for _, target := range missing {
		out = append(out, "; "+target+" — assert-sandbox stub (extern provided at runtime)")
		out = append(out, target+":")
		out = append(out, stubBody...)
		appended = true
	}
	if !appended {
		return asmSrc
	}
	return strings.Join(out, "\n")
}

// cutAsmLabelDef splits a leading "name:" label definition from the rest of
// the line ("name: DS 2, 0" → name, "DS 2, 0", true). The name must be one
// whitespace-free token; an instruction line (no colon, or a colon inside an
// operand) is not a definition.
func cutAsmLabelDef(code string) (name, rest string, ok bool) {
	i := strings.IndexByte(code, ':')
	if i < 0 {
		return "", "", false
	}
	name = code[:i]
	if name == "" || strings.ContainsAny(name, " \t") {
		return "", "", false
	}
	return name, strings.TrimSpace(code[i+1:]), true
}

// isAsmSymbolTarget reports whether an operand field is a plausible label
// name (not an indirect register or a numeric address).
func isAsmSymbolTarget(target string) bool {
	if strings.ContainsAny(target, "()") {
		return false
	}
	for i, r := range target {
		switch {
		case r == '_' || r == '.' || r == '$':
		case r >= '0' && r <= '9':
			if i == 0 {
				return false
			}
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
		default:
			return false
		}
	}
	return true
}

// emitExternStubs appends label stubs for @extern functions that are called
// in the assembly but have no label definition after function emission.
func emitExternStubs(asm string, m *mir2.Module) string {
	var stubs strings.Builder
	for _, f := range m.Funcs {
		if len(f.Blocks) > 0 {
			continue // not extern — has a body
		}
		label := asmutil.SanitizeZ80Label(f.Name)
		// Only emit stub if the label is referenced but not defined.
		if strings.Contains(asm, label) && !strings.Contains(asm, label+":") {
			fmt.Fprintf(&stubs, "; %s — extern stub\n%s:\n    RET\n\n", label, label)
		}
	}
	if stubs.Len() > 0 {
		return asm + stubs.String()
	}
	return asm
}

// injectModuleSummary prepends a compilation summary block at the top of the assembly.
func injectModuleSummary(asm string, traces map[string]*FuncTrace, labelWarnings []string) string {
	if len(traces) == 0 {
		return asm
	}
	var sb strings.Builder
	total := len(traces)
	counts := map[string]int{} // backend → count
	splits, fallbacks, emitted := 0, 0, 0
	totalPasses := 0
	var fallbackNames, prunedNames []string
	for _, tr := range traces {
		counts[tr.Backend]++
		if tr.Backend != "" {
			emitted++
		} else {
			prunedNames = append(prunedNames, tr.Name)
		}
		if tr.SplitFrom != "" {
			splits++
		}
		if tr.BackendErr != "" {
			fallbacks++
			fallbackNames = append(fallbackNames, tr.Name)
		}
		totalPasses += tr.ConstProp + tr.ConstFold + tr.IdentSimp + tr.CallElim +
			tr.DSE + tr.DeadBlockArg + tr.BranchEquiv + tr.SplitJoinRet +
			tr.CondRetSink + tr.FuseAbsDiff + tr.PtrThreading + tr.PtrAddCSE
	}
	sb.WriteString("; ── compilation summary ──────────────────────────────────────\n")
	sb.WriteString(fmt.Sprintf("; functions: %d", total))
	for _, be := range []string{"VIR", "PBQP", "checked-local-table", "VIR+PBQP-fallback"} {
		if n := counts[be]; n > 0 {
			sb.WriteString(fmt.Sprintf("  %s=%d", be, n))
		}
	}
	sb.WriteByte('\n')
	if pruned := total - emitted; pruned > 0 {
		sort.Strings(prunedNames)
		sb.WriteString(fmt.Sprintf("; pruned functions: %d [%s]\n", pruned, strings.Join(prunedNames, ", ")))
	}
	if splits > 0 {
		sb.WriteString(fmt.Sprintf("; splits: %d (HIR-SPLIT high-pressure)\n", splits))
	}
	if fallbacks > 0 {
		sb.WriteString(fmt.Sprintf("; fallbacks: %d [%s]\n", fallbacks, strings.Join(fallbackNames, ", ")))
	}
	sb.WriteString(fmt.Sprintf("; optimization passes fired: %d\n", totalPasses))
	if len(labelWarnings) > 0 {
		sb.WriteString(fmt.Sprintf("; LABEL AUDIT: %d undefined labels\n", len(labelWarnings)))
		for _, w := range labelWarnings {
			sb.WriteString(fmt.Sprintf(";   %s\n", w))
		}
	} else {
		sb.WriteString("; label audit: OK\n")
	}
	sb.WriteString("; ─────────────────────────────────────────────────────────────\n")
	return sb.String() + asm
}

// injectTraceAnnotations inserts "; [trace] ..." comments after each
// "; fun NAME(...)" header line in the assembly. This provides per-function
// compilation provenance: backend, passes, split info, fallback reason.
func injectTraceAnnotations(asm string, traces map[string]*FuncTrace) string {
	if len(traces) == 0 {
		return asm
	}
	lines := strings.Split(asm, "\n")
	var result []string
	for _, line := range lines {
		result = append(result, line)
		// Match "; fun NAME(" or "; NAME — LIR codegen"
		if name := extractFuncName(line); name != "" {
			if tr := traces[name]; tr != nil {
				result = append(result, formatTrace(tr))
			}
		}
	}
	return strings.Join(result, "\n")
}

// extractFuncName extracts the function name from a "; fun NAME(...)" or
// "; NAME — LIR codegen" comment line.
func extractFuncName(line string) string {
	trimmed := strings.TrimSpace(line)
	// "; fun NAME(" — MIR2/VIR format
	if strings.HasPrefix(trimmed, "; fun ") {
		rest := trimmed[6:]
		if idx := strings.IndexByte(rest, '('); idx > 0 {
			return rest[:idx]
		}
		// "; fun NAME" without parens (stub functions)
		if idx := strings.IndexByte(rest, ' '); idx > 0 {
			return rest[:idx]
		}
		return strings.TrimSpace(rest)
	}
	// "; NAME — LIR codegen" format
	if strings.HasPrefix(trimmed, "; ") && strings.Contains(trimmed, " — LIR codegen") {
		rest := trimmed[2:]
		if idx := strings.Index(rest, " — "); idx > 0 {
			return rest[:idx]
		}
	}
	return ""
}

func mergeGraceStats(dst, src *mir2.GraceStats) {
	if dst == nil || src == nil {
		return
	}
	dst.Funcs += src.Funcs
	dst.Matches += src.Matches
	dst.Total += src.Total
	for name, count := range src.ByRule {
		dst.ByRule[name] += count
	}
}

func applyGraceStatsToTrace(tr *FuncTrace, stats *mir2.GraceStats) {
	if tr == nil || stats == nil {
		return
	}
	for name, count := range stats.ByRule {
		switch name {
		case "dead-store-elim":
			tr.DSE += count
		case "dead-block-arg":
			tr.DeadBlockArg += count
		case "split-join-ret":
			tr.SplitJoinRet += count
		case "cond-ret-sink":
			tr.CondRetSink += count
		case "fuse-abs-diff":
			tr.FuseAbsDiff += count
		case "ptr-threading":
			tr.PtrThreading += count
		case "ptr-add-cse":
			tr.PtrAddCSE += count
		}
	}
}

// formatTrace formats a FuncTrace as a single ASM comment line.
func formatTrace(tr *FuncTrace) string {
	var parts []string
	parts = append(parts, "backend="+tr.Backend)
	if tr.Variant != "" {
		parts = append(parts, "variant="+tr.Variant)
	}
	if tr.SplitFrom != "" {
		parts = append(parts, fmt.Sprintf("split-from=%s(pressure=%d)", tr.SplitFrom, tr.SplitPressure))
	}
	if tr.BackendErr != "" {
		parts = append(parts, "fallback-reason="+tr.BackendErr)
	}

	// Optimization passes — only show non-zero
	var passes []string
	if tr.ConstProp > 0 {
		passes = append(passes, fmt.Sprintf("const-prop=%d", tr.ConstProp))
	}
	if tr.ConstFold > 0 {
		passes = append(passes, fmt.Sprintf("const-fold=%d", tr.ConstFold))
	}
	if tr.IdentSimp > 0 {
		passes = append(passes, fmt.Sprintf("ident-simp=%d", tr.IdentSimp))
	}
	if tr.CallElim > 0 {
		passes = append(passes, fmt.Sprintf("call-elim=%d", tr.CallElim))
	}
	if tr.DSE > 0 {
		passes = append(passes, fmt.Sprintf("dse=%d", tr.DSE))
	}
	if tr.DeadBlockArg > 0 {
		passes = append(passes, fmt.Sprintf("dead-block-arg=%d", tr.DeadBlockArg))
	}
	if tr.BranchEquiv > 0 {
		passes = append(passes, fmt.Sprintf("branch-equiv=%d", tr.BranchEquiv))
	}
	if tr.SplitJoinRet > 0 {
		passes = append(passes, fmt.Sprintf("split-join-ret=%d", tr.SplitJoinRet))
	}
	if tr.CondRetSink > 0 {
		passes = append(passes, fmt.Sprintf("condret-sink=%d", tr.CondRetSink))
	}
	if tr.FuseAbsDiff > 0 {
		passes = append(passes, fmt.Sprintf("fuse-abs-diff=%d", tr.FuseAbsDiff))
	}
	if tr.PtrThreading > 0 {
		passes = append(passes, fmt.Sprintf("ptr-threading=%d", tr.PtrThreading))
	}
	if tr.PtrAddCSE > 0 {
		passes = append(passes, fmt.Sprintf("ptr-add-cse=%d", tr.PtrAddCSE))
	}
	if tr.CondRets > 0 {
		passes = append(passes, fmt.Sprintf("cond-rets=%d", tr.CondRets))
	}
	if tr.Inlined {
		passes = append(passes, "inlined")
	}
	if tr.LUTReplaced {
		passes = append(passes, "lut-replaced")
	}

	if len(passes) > 0 {
		parts = append(parts, "passes=["+strings.Join(passes, ",")+"]")
	}
	if len(tr.LabelWarnings) > 0 {
		parts = append(parts, fmt.Sprintf("label-warnings=%d", len(tr.LabelWarnings)))
	}
	return "; [trace] " + strings.Join(parts, " ")
}

// dedupAsmLabels removes duplicate label definitions from assembly text.
// When combined function output defines a label twice, keep the first definition.
func dedupAsmLabels(asm string) string {
	lines := strings.Split(asm, "\n")
	seen := make(map[string]bool)
	var result []string
	skipUntilNext := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		// Detect label definition: "name:" at start of line (not indented instruction)
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") &&
			strings.HasSuffix(trimmed, ":") && !strings.HasPrefix(trimmed, ";") &&
			!strings.HasPrefix(trimmed, ".") { // skip local labels
			label := strings.TrimSuffix(trimmed, ":")
			if seen[label] {
				// Skip this duplicate label and its data (DB/DW lines following it)
				skipUntilNext = true
				continue
			}
			seen[label] = true
			skipUntilNext = false
		} else if skipUntilNext {
			// Skip data lines (DB, DW) belonging to duplicate label
			if strings.HasPrefix(trimmed, "DB ") || strings.HasPrefix(trimmed, "DW ") ||
				trimmed == "" {
				continue
			}
			skipUntilNext = false
		}

		result = append(result, line)
	}

	return strings.Join(result, "\n")
}

// extractPBQPTrailingData extracts spill page and other non-function/non-global
// data from PBQP output. This includes $F0xx spill labels and _spill_ vars.
// Skips globals ("; globals" section) and strings ("; strings" section) to
// avoid duplicates with LIR-emitted versions.
func extractPBQPTrailingData(pbqpAsm string) string {
	var result strings.Builder
	lines := strings.Split(pbqpAsm, "\n")
	inSpill := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		// Detect spill page markers
		if strings.HasPrefix(trimmed, "$F0") || strings.HasPrefix(trimmed, "_spill_") {
			inSpill = true
		}
		if inSpill {
			// Stop at globals/strings sections
			if trimmed == "; globals" || trimmed == "; strings" {
				inSpill = false
				continue
			}
			result.WriteString(line + "\n")
		}
	}
	return result.String()
}

// splitVIRZeroStorage separates zero-initialized storage (_vir_memN, _spill_*)
// from VIR asm output so the caller can place them after strings.
// Returns (code, zeroStorage).
func splitVIRZeroStorage(virAsm string) (string, string) {
	var code, zeros strings.Builder
	for _, line := range strings.Split(virAsm, "\n") {
		trimmed := strings.TrimSpace(line)
		if (strings.HasPrefix(trimmed, "_vir_mem") || strings.HasPrefix(trimmed, "_spill_")) &&
			strings.Contains(trimmed, "DW 0") {
			zeros.WriteString(line + "\n")
		} else {
			code.WriteString(line + "\n")
		}
	}
	return code.String(), zeros.String()
}

func functionPruneRoots(hm *hir.Module) map[string]bool {
	roots := make(map[string]bool)

	if hm.FuncByName("main") != nil {
		roots["main"] = true
	}

	for _, f := range hm.Funcs {
		// Root explicit user-declared functions from the current module.
		// Imported module functions and compiler-generated helpers are kept only
		// when reachable from these roots, asserts, or address-taken edges.
		if f.ReferencedByName || !f.Private && !f.Internal && isUserFacingPruneRoot(f.Name) {
			roots[f.Name] = true
		}
	}

	for _, a := range hm.Asserts {
		roots[a.FuncName] = true
	}
	for _, sb := range hm.Sandboxes {
		for _, a := range sb.Asserts {
			roots[a.FuncName] = true
		}
	}

	return roots
}

func isUserFacingPruneRoot(name string) bool {
	if name == "" {
		return false
	}
	if isCompilerGeneratedFunc(name) {
		return false
	}
	if isImportedModuleFunc(name) {
		return false
	}
	return true
}

func isCompilerGeneratedFunc(name string) bool {
	return name == "__tag" ||
		name == "__payload" ||
		strings.HasPrefix(name, "__mpay_") ||
		strings.HasPrefix(name, "__arr_") ||
		strings.HasPrefix(name, "lambda_")
}

func isImportedModuleFunc(name string) bool {
	// Nanz import mangling uses "__" between module path segments and before
	// the imported symbol: "lib.math.add" -> "lib__math__add".
	return !strings.HasPrefix(name, "__") && strings.Count(name, "__") >= 2
}

// Generated ZX frontend storage marks an ordinary native application even if
// reachability pruning removed file operations (for example SALV-only code).
func needsZXApplication(hm *hir.Module) bool {
	if hm.Target != hir.TargetZXSpectrum {
		return false
	}
	for _, g := range hm.Globals {
		if g.Name == "_abap_zx_sector_buffer" {
			return true
		}
	}
	return false
}

// moduleHasAsserts reports whether the module (or one of its sandboxes) has any
// assert; the assert-sandbox emission is skipped otherwise, so a program without
// asserts is compiled once.
func moduleHasAsserts(hm *hir.Module) bool {
	if hm == nil {
		return false
	}
	if len(hm.Asserts) > 0 {
		return true
	}
	for _, sb := range hm.Sandboxes {
		if len(sb.Asserts) > 0 {
			return true
		}
	}
	return false
}

// trivialInlineSize is the instruction limit of InlineTrivial (one block,
// leaf). On targets with the small-inline policy (eZ80) outside --Osize it
// is 6, which takes a single fused wide multiply such as
// (a as i32 * b as i32 >> 14) as i16: inlined, the CALL, the RET and the
// argument and caller-save moves go, and the allocator sees the multiply's
// own register needs in the caller (W84: large program natural source
// -28k cycles per picture, no eZ80 benchmark case slower). The Z80 keeps 4.
func trivialInlineSize(opt Options) int {
	if opt.target().Applies(mir2.PolicySmallInline) && !opt.OptSize && !opt.DisableSmallInline {
		return 6
	}
	return 4
}
