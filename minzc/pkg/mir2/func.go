package mir2

// LoopOrigin attributes a block to a source loop site. It is not a proof of
// loop shape, bounds, or the legality of an optimization.
type LoopOrigin struct {
	SiteID string `json:"site_id"`
	Role   string `json:"role"`
	Rule   string `json:"rule,omitempty"`
}

// Func is a MIR2 function. The first block is the entry. Register numbering is
// monotonically increasing (module-wide when created via Module.AddFunc).
// StaticLoop describes a source loop for the refusing final-code cost model.
// Trips == -1 means unknown. This is diagnostic metadata, not permission to
// transform a loop. Missing/deleted labels make scoring unsupported.
// With CallProof, CallTrips is the trip count proved for a loop whose only
// obstacle to Trips was direct calls of capture-free functions (which cannot
// write the induction variable); only the cost report (mz --emit-costs)
// reads it, so lowering and the variant search are unchanged.
type StaticLoop struct {
	ID        int
	Condition string
	Trips     int64
	Counted   bool
	CallProof bool
	CallTrips int64
}

type Func struct {
	StaticLoops map[string]StaticLoop

	SMCSetterFor string                `json:",omitempty"` // compiler-owned named immediate accessor
	LoopOrigins  map[string]LoopOrigin // attribution of existing block labels
	Name         string
	Contract     Contract  // calling ABI in target-independent terms
	Attrs        FuncAttrs // boolean property flags
	Blocks       []*Block  // first block = entry (label conventionally "entry")

	// Reprs is the register representation of each value on the target
	// (ADR 0056 Stage C, value_repr.go), recorded by AssignValueReprs
	// before emission; nil when not recorded (the emitter then derives it
	// from the types).
	Reprs map[Reg]ValueRepr `json:"-"`

	nextReg Reg     // next available virtual register
	mod     *Module // parent module; non-nil when created via AddFunc

	// noWrapAdds holds the no-wrap proofs MarkADLNoWrapAdds recorded on SSA
	// MIR for word adds of a constant (nowrap_range.go); the eZ80 address
	// fold reads them after allocation, where the MIR is no longer SSA.
	noWrapAdds map[*Inst]noWrapProof
}

// ── Contract ──────────────────────────────────────────────────────────────────

// Contract describes a function's calling ABI using register classes
// instead of physical register names.  Backends map classes to physical
// resources for each target.
type Contract struct {
	StructReturnBuffers []StructReturnBuffer `json:",omitempty"`
	Params              []Param              // ordered parameter slots
	Returns             []Return             // ordered return value slots (multi-return = len > 1)
	ExternClobbers      []string             // nil = unknown; non-nil = declared physical Z80 writes
	Clobbers            ClassSet             // register classes modified by this function (caller-save)
}

// Param is one parameter: a named, typed, class-constrained value that arrives
// in a specific virtual register at function entry.
type Param struct {
	ClassHard bool     `json:",omitempty"` // explicit source physical constraint; not a default ABI preference
	Name      string   // source-level parameter name (for diagnostics)
	Reg       Reg      // virtual register holding this param on entry
	Ty        Ty       // type of the parameter
	Class     RegClass // required register class
}

// Return is one return value slot (one element of a multi-return tuple).
//
// When Class == ClassFlag the return value is communicated via the CPU flag
// register rather than a general-purpose register.  FlagCond specifies which
// Z80 condition code means "true":
//
//	CmpLt  → C flag set   (e.g. "return a < b" after CP; no register needed)
//	CmpEq  → Z flag set   (e.g. "return a == b")
//	CmpNe  → NZ (Z clear) (e.g. "return a != b")
//	CmpGe  → NC (C clear)
//
// Callers test with JP <FlagCond_as_cc>, eliminating AND A / CP 0.
// Materialization to a register uses SBC A,A (for C-based) or JR+SCF (for Z-based).
type Return struct {
	Ty       Ty
	Class    RegClass
	FlagCond CmpCond // only meaningful when Class == ClassFlag
}

// ── Attributes ────────────────────────────────────────────────────────────────

// FuncAttrs are boolean flags on a function.
// IsLeaf and IsRecursive are computed by analysis; the rest are set during
// code generation from the source AST.
type FuncAttrs struct {
	// Private is positive frontend proof of module-local linkage.
	Private bool `json:",omitempty"`
	// ReferencedByName is an external entry even without an IR call/address edge.
	// It overrides Private and must survive inlining and reachability pruning.
	ReferencedByName bool `json:",omitempty"`
	// FixedIndirectABI fixes canonical physical parameters for address-taken
	// functions; contract classes alone are allocator preferences.
	FixedIndirectABI bool `json:",omitempty"`
	// FallibleCY fixes error ABI: success NC, failure CY+A code.
	FallibleCY bool
	// IsExtern: declaration only (no body blocks).
	// The function is defined elsewhere (ROM routine, stdlib, FFI).
	IsExtern bool

	// ExternAddr: if non-zero, the function lives at a fixed address.
	// Z80 codegen emits RST n (if addr is 0x00/0x08/0x10/0x18/0x20/0x28/0x30/0x38)
	// or CALL addr otherwise, instead of CALL sym.
	ExternAddr uint16

	// IsComptime: the function is an @-function that can be evaluated at
	// compile time on the MIR2 VM.  Callers with known arguments may fold
	// the call to a constant.
	IsComptime bool

	// HasAsm: set by the lowerer when the function contains inline asm.
	// Functions with asm have hard register expectations that OptimizeContracts
	// must not change.
	HasAsm bool

	// IsLeaf: computed — no OpCall instructions appear in the body.
	// Leaf functions have precise clobber sets without conservative widening.
	IsLeaf bool

	// IsRecursive: computed — the function calls itself (directly or transitively).
	// Recursive functions cannot use absolute $F0xx locals on Z80 — they need
	// a stack frame.
	IsRecursive bool
}

// ── Construction helpers ──────────────────────────────────────────────────────

// Entry returns the entry block (first block), or nil if the function has no blocks.
func (f *Func) Entry() *Block {
	if len(f.Blocks) == 0 {
		return nil
	}
	return f.Blocks[0]
}

// NewBlock appends a new, unsealed (no terminator) block and returns it.
// The caller is responsible for sealing the block before the function is verified.
func (f *Func) NewBlock(label string) *Block {
	b := &Block{Label: label}
	f.Blocks = append(f.Blocks, b)
	return b
}

// AllocReg returns the next available virtual register number and advances
// the counter.  Register 0 (NoReg) is never returned.
// If this Func was created via Module.AddFunc, the module-wide counter is
// kept in sync so subsequent functions start above this function's regs.
func (f *Func) AllocReg() Reg {
	// Other functions and module renumbering can advance the shared counter.
	if f.mod != nil && f.nextReg < f.mod.nextReg {
		f.nextReg = f.mod.nextReg
	}
	if f.nextReg < 1 {
		f.nextReg = 1
	}
	r := f.nextReg
	f.nextReg++
	// Keep module counter in sync so the next AddFunc starts past our regs.
	if f.mod != nil && f.nextReg > f.mod.nextReg {
		f.mod.nextReg = f.nextReg
	}
	return r
}

// NextRegNum returns the next register that would be allocated (without allocating).
func (f *Func) NextRegNum() Reg { return f.nextReg }

// BlockByLabel finds a block by label, returning nil if not found.
func (f *Func) BlockByLabel(label string) *Block {
	for _, b := range f.Blocks {
		if b.Label == label {
			return b
		}
	}
	return nil
}

// Sealed reports whether every block in the function has a terminator.
func (f *Func) Sealed() bool {
	for _, b := range f.Blocks {
		if !b.IsSealed() {
			return false
		}
	}
	return true
}
