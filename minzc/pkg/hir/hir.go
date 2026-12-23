// Package hir implements the High-level Intermediate Representation for MinZ.
//
// HIR sits between the AST (from pkg/ast) and MIR2 (from pkg/mir2).
// It is a "TypedAST": names are resolved, types are attached to every
// expression, but control flow is still structured (if/while/for) and
// variables are named (not SSA virtual registers).
//
// Pipeline:
//
//	MinZ source
//	    → Parser     → pkg/ast (raw AST)
//	    → Analyzer2  → pkg/hir (TypedAST)   ← this package
//	    → Lowerer    → pkg/mir2              ← lower.go in this package
//	    → Allocate   → AllocResult
//	    → Z80Codegen → .a80 assembly
//
// Compared to MIR1 (pkg/ir):
//   - No Z80-specific opcodes (no OpDJNZ, no SMC opcodes, no RegisterHint)
//   - No virtual register numbers (variables are named)
//   - Structured control flow (not basic blocks)
//   - Types reuse mir2.Ty (both are target-neutral)
//   - Structured rewrites can run before lowering (RunGrace, SplitHighPressure)
package hir

import "github.com/minz/minzc/pkg/mir2"

// ── Module ────────────────────────────────────────────────────────────────────

// InterfaceDecl is a Go-style interface declaration.
// It records the set of method names required by the interface.
// For now, Nanz interfaces are structural (duck-typed): any type that has all
// listed methods satisfies the interface.  No vtable is emitted; dispatch is
// monomorphised at call sites.
type InterfaceDecl struct {
	Name    string   // e.g. "Animal"
	Methods []string // method names, e.g. ["speak", "move"]
}

// Assert is a module-level compile-time assertion.
//
//	assert fn(arg1, arg2) == expected           — check both MIR2 VM and Z80 binary
//	assert fn(arg1, arg2) == expected via mir2  — check MIR2 VM only (fast)
//	assert fn(arg1, arg2) == expected via z80   — check Z80 binary only
//
// Assertions are checked after MIR2 optimisation.  They are NOT emitted into
// the generated binary.
type Assert struct {
	FuncName      string         // function to call
	Args          []int64        // literal integer arguments
	Expected      int64          // expected return value (single-return)
	ExpectedEZ80  *int64         `json:",omitempty"` // expectation on the eZ80 ADL backend (24-bit pointer ABI); nil uses Expected
	ExpectedMulti []int64        // expected values for multi-return; non-nil overrides Expected
	Source        string         // original source text (for error messages)
	Line          int            // source line number
	Via           string         // "" = both MIR2+Z80; "mir2" = MIR2 VM only; "z80" = Z80 only
	StringArgs    map[int]string // arg index → string symbol (e.g. "@mir2.str.0"); resolved to heap addr at VM time
}

// Sandbox groups compile-time assertions that share a single VM instance.
// Globals mutated by one assert are visible to subsequent asserts in the
// same sandbox (sequential execution, shared heap).
//
//	sandbox "arena" {
//	    assert test_alloc_sequence() == 0 via mir2
//	    assert test_oom() == 0 via mir2
//	}
type Sandbox struct {
	Name    string   // user-given label (for diagnostics)
	Asserts []Assert // executed sequentially on one shared VM
	Line    int      // source line of the sandbox keyword
}

// Target platform constants for @target() intrinsic.
const (
	TargetCPM        uint8 = 0
	TargetZXSpectrum uint8 = 1
	TargetAgon       uint8 = 2
	TargetMZV        uint8 = 3
	TargetGeneric    uint8 = 255
)

// TargetFromString converts a CLI target name to a Target constant.
func TargetFromString(s string) uint8 {
	switch s {
	case "cpm":
		return TargetCPM
	case "zxspectrum", "spectrum":
		return TargetZXSpectrum
	case "agon":
		return TargetAgon
	case "mzv":
		return TargetMZV
	default:
		return TargetGeneric
	}
}

// Module is the top-level HIR unit.
type Module struct {
	PointerBits int `json:",omitempty"` // explicit language pointer ABI; zero means 16
	// NarrowAddressOffsets keeps array-index byte offsets 16-bit (signed when
	// the index is) under a 24-bit pointer ABI: the eZ80 ADL backend widens
	// them at the pointer add (ADR 0054). Zero keeps 24-bit offsets.
	NarrowAddressOffsets bool                      `json:",omitempty"`
	NonNullObjects       bool                      `json:",omitempty"` // C objects must not occupy the VM null address, even in data-only imports
	OrderedByteRWPolicy  map[string]FunctionChoice `json:"-"`          // typed opt-in read/write function choices
	OrderedBytePolicy    map[string]bool           `json:"-"`          // opt-in ordered-byte function choices; distinct from loop sites
	RegionComparePolicy  map[string]bool           `json:"-"`          // explicit measured region-site allowlist; nil never enables the rule
	InvariantBasePolicy  map[string]bool           `json:"-"`          // nil defaults; source-site allowlist requires seeded lineage
	GraceRulePolicy      map[string]bool           `json:"-"`          // nil: defaults; explicit common-rule choices for measured variants
	ForwardCopyPolicy    map[string]bool           `json:"-"`          // explicit measured copy-site allowlist; nil only for manual rule opt-in
	PointerWalkPolicy    map[string]bool           `json:"-"`          // opt-in sticky PGO choice, independent of legality
	LoopLineage          map[Stmt]LoopLineage      `json:"-"`          // attribution after explicit seeding
	SourceUnits          map[string]string         `json:"-"`          // hashes of actual frontend inputs, including loop-free units
	SourceUnitsComplete  bool                      `json:"-"`          // frontend recorded its transitive source dependencies
	SourceLocations      map[Stmt]SourceLocation   `json:"-"`          // optional frontend origins; not semantic evidence
	AssertStats          *AssertStats              // optional invocation-local execution accounting
	Name                 string
	Target               uint8 // platform target (TargetCPM, TargetZXSpectrum, etc.)
	Funcs                []*Func
	Globals              []mir2.Global     // reuse mir2.Global directly
	Structs              []*mir2.StructTy  // named struct type declarations
	Interfaces           []*InterfaceDecl  // interface declarations (zero-cost, monomorphised)
	Strings              []string          // interned string literals (index = position)
	StrKinds             []mir2.StringKind // encoding per string (SString/LString/CString)
	Warnings             []string          // use-before-init and other diagnostic warnings
	Asserts              []Assert          // top-level compile-time assertions (each gets fresh VM)
	UsesDelay            bool              `json:",omitempty"` // some body calls the delay(N) builtin (docs/Exact_Time.md)
	Sandboxes            []Sandbox         // grouped assertions (shared VM per sandbox)

	// Frontend diagnostic side tables for CheckIterChains; not semantics, so
	// excluded from the HIR fingerprints.
	MethodCallLines map[*CallExpr]int  `json:"-" fingerprint:"-"` // x.name(...) calls naming no declared function → line
	MethodSyntax    map[*CallExpr]bool `json:"-" fingerprint:"-"` // x.name(...) calls named like chain methods
}

// FuncByName returns the first HIR function with the given name, or nil.
func (m *Module) FuncByName(name string) *Func {
	for _, f := range m.Funcs {
		if f.Name == name {
			return f
		}
	}
	return nil
}

// ── Function ──────────────────────────────────────────────────────────────────

// Func is a HIR function.
type Func struct {
	// Private proves module-local linkage, not absence of address/ASM references.
	// Internal only controls implicit pruning roots; runtime helpers use it too.
	Private bool `json:",omitempty"`
	// ReferencedByName retains a callable entry for providers and other lookups
	// outside the IR call graph. It takes precedence over Private and Internal.
	ReferencedByName bool `json:",omitempty"`

	Internal       bool    `json:",omitempty"` // compiler/library helper; not an implicit exported pruning root
	CValueABI      bool    `json:",omitempty"` // C by-value aggregate semantics; delay ABI selection until linking
	FallibleCY     bool    // derived CY/error ABI, part of semantic identity
	IsGen          bool    `json:",omitempty"` // generator declaration (gen … -> ElemTy); expanded before lowering
	ElemTy         mir2.Ty `json:",omitempty"` // element type when IsGen (RetTy stays TyVoid: `return` is valueless)
	Name           string
	Params         []Param
	Captures       []Param   // explicit lexical dependencies; not ABI parameters
	RetTy          mir2.Ty   // mir2.TyVoid for void functions (single-return)
	RetTys         []mir2.Ty // non-empty → multiple return values (overrides RetTy)
	Body           *Block    // nil for extern
	ExternClobbers []string  // nil = unknown; non-nil = explicit Z80 write contract
	IsExtern       bool
	ExternAddr     uint16 // non-zero → @extern(addr) — call via CALL/RST to fixed address
	IsIO           bool   // true = effectful (IO); false = pure (compile-time safe)
	// Budget is a @budget(N) or @slices(N) attribute; nil for most functions.
	Budget *Budget `json:",omitempty" fingerprint:"omitzero"`
	// Exact is an @exact or @exact(N) attribute; nil for most functions.
	Exact *Exact `json:",omitempty" fingerprint:"omitzero"`
	// Background is a @background attribute; nil for most functions.
	Background *Background `json:",omitempty" fingerprint:"omitzero"`
}

// Param is a typed, named function parameter.
type Param struct {
	Name     string
	Ty       mir2.Ty
	RegClass mir2.RegClass // 0 (ClassGeneral) = auto-assign; non-zero overrides classForParam
	SMC      bool          // @smc: baked as LD HL,imm16 immediate — not a register param
}

// ── Statements ────────────────────────────────────────────────────────────────

// Stmt is the HIR statement interface.
type Stmt interface{ hirStmt() }

// Block is a sequence of statements.
type Block struct{ Body []Stmt }

func (*Block) hirStmt() {}

// VarDeclStmt declares a new local variable.
// In HIR, variables are mutable (assignments create new bindings in lowering).
type VarDeclStmt struct {
	Volatile bool `json:",omitempty"` // observable memory access; preserve count and order
	Name     string
	Ty       mir2.Ty // element type (for arrays) or scalar type
	ArrayLen int     // if > 0: this is a [ArrayLen]Ty array; Ty is the element type
	Init     Expr    // nil = zero-initialised (scalar only; use Initial for arrays)
	Initial  []Expr  // array initializer values (len must equal ArrayLen or be 0)
	At       *uint16 // if non-nil: variable is at this absolute address (AT attribute)
}

func (*VarDeclStmt) hirStmt() {}

// AssignStmt assigns a new value to an existing variable or through a pointer.
// For simple var = expr: Target is VarRefExpr.
// For *ptr = expr: Target is a DerefExpr.
type AssignStmt struct {
	Target Expr // VarRefExpr or DerefExpr
	Val    Expr
}

func (*AssignStmt) hirStmt() {}

// ReturnStmt exits the current function.
//   - Single-return: Val is the (possibly nil for void) value.
//   - Multi-return:  Vals is non-empty (Val is nil); corresponds to Func.RetTys.
type ReturnStmt struct {
	Val  Expr   // single return value (nil for void or multi-return)
	Vals []Expr // multi-return values; non-empty overrides Val
}

func (*ReturnStmt) hirStmt() {}

// TupleLetStmt binds the multiple return values of a function call:
//
//	let (a, b) = minmax(x, y)
//
// Names and Tys correspond positionally to the callee's RetTys.
// Use "_" in Names to discard a position (like Go's blank identifier).
type TupleLetStmt struct {
	Names []string  // variable names; "_" = discard
	Tys   []mir2.Ty // type for each position (must match callee's RetTys)
	Call  *CallExpr // the multi-return call expression
}

func (*TupleLetStmt) hirStmt() {}

// IfStmt is a conditional branch.  Else may be nil.
type IfStmt struct {
	Cond Expr
	Then *Block
	Else *Block // nil if no else branch
}

func (*IfStmt) hirStmt() {}

// WhileStmt is a pre-condition loop.
type WhileStmt struct {
	Cond Expr
	Body *Block
}

func (*WhileStmt) hirStmt() {}

// ForRangeStmt is a counted loop: for Var in Start..End.
// Equivalent to: Var = Start; while Var < End { ...; Var++ }
type ForRangeStmt struct {
	Var   string
	Start Expr
	End   Expr
	Body  *Block
}

func (*ForRangeStmt) hirStmt() {}

// RangeType gives literal bounds the other bound's signedness, widening when
// necessary. Typed mixed bounds use the smallest signed type holding both
// domains. If none exists (u32 with a signed bound), retain the historical
// end-bound type.
func RangeType(start, end Expr) mir2.Ty {
	al, aLit := start.(*IntLitExpr)
	bl, bLit := end.(*IntLitExpr)
	return integerDomainType(start.ExprTy(), end.ExprTy(), al, bl, aLit, bLit)
}

// ExprStmt evaluates an expression for its side effects (typically a call).
type ExprStmt struct{ Expr Expr }

func (*ExprStmt) hirStmt() {}

// ForEachStmt iterates over a contiguous slice of memory:
//
//	for x: ElemTy in ptr[start..end] { body }
//
// Lowers to a DJNZ-friendly loop in MIR2:
//
//	ptr → ClassPointer (HL); counter → ClassCounter (B)
//	loop: x = *ptr; body; ptr += stride; counter--; if counter != 0 goto loop
type ForEachStmt struct {
	Var           string  // element variable name (bound in body)
	ElemTy        mir2.Ty // type of each element
	ElemStride    int     // override stride in bytes (0 = use ByteWidth(ElemTy))
	PtrIter       bool    // if true: bind Var to pointer (not loaded value) — for struct iteration
	Ptr           Expr    // base pointer (TyPtr)
	Start         Expr    // start index (often IntLitExpr{0})
	Len           Expr    // element count (= end - start when start=0)
	Body          *Block
	MutateInPlace bool // if true: store transformed element back to ptr after body
}

func (*ForEachStmt) hirStmt() {}

// BreakStmt exits the nearest enclosing loop.
type BreakStmt struct{}

func (*BreakStmt) hirStmt() {}

// ContinueStmt jumps to the next iteration of the nearest enclosing loop.
type ContinueStmt struct{}

func (*ContinueStmt) hirStmt() {}

// LabelStmt marks a named jump target.
type LabelStmt struct{ Name string }

func (*LabelStmt) hirStmt() {}

// GotoStmt jumps to a named label.
type GotoStmt struct{ Label string }

func (*GotoStmt) hirStmt() {}

// YieldStmt suspends a generator body and publishes one element (ADR 0048).
// Only legal inside a gen declaration; expandGenerators turns it into an
// out-store, a continuation-tag store and a boolean return.
type YieldStmt struct{ Val Expr }

func (*YieldStmt) hirStmt() {}

// GenForStmt consumes a generator immediately:
//
//	for x in gen_name(args) { body }
//
// The loop owns a temporary frame: break abandons it without resuming the
// producer, continue requests the next element, return leaves the consumer.
type GenForStmt struct {
	Var    string         // element variable name (bound in body)
	Gen    string         // generator declaration name
	Frame  *mir2.StructTy // optional frontend layout; expansion derives the concrete frame
	Args   []Expr         // creation arguments, evaluated once
	ElemTy mir2.Ty        // element type of Gen
	Body   *Block
}

func (*GenForStmt) hirStmt() {}

// SwitchCase is one arm of a SwitchStmt.
type SwitchCase struct {
	Val  int64 // constant case value
	Body *Block
}

// SwitchStmt dispatches on a value: switch Val { case C1: body1; case C2: body2; ... default: bodyD }
// Lowered to a chain of if/else comparisons (suitable for small N).
type SwitchStmt struct {
	Val     Expr
	Cases   []*SwitchCase
	Default *Block // nil if no default
}

func (*SwitchStmt) hirStmt() {}

// StoreStmt writes through a pointer: *Ptr = Val
type StoreStmt struct {
	Volatile bool `json:",omitempty"` // observable memory access; preserve count and order
	Ptr      Expr // must have type mir2.TyPtr
	Val      Expr
}

func (*StoreStmt) hirStmt() {}

// AsmStmt is an inline assembly block.
//
//	asm z80 { LD A, $42 / OUT ($FE), A }         — clobber all (conservative)
//	asm z80 (in x @z80_a) clobbers(f) { ADD A, 1 } — explicit operands
//
// Target is the architecture tag ("z80", "ez80", "6502", ...).  An empty
// target matches the current compilation target.  A non-matching target block
// is silently skipped during lowering.
//
// Code is the raw assembly text, passed verbatim to the backend codegen.
// The "/" character may be used as an instruction separator (each "/" becomes
// a newline in the final output for readability).
//
// When ClobberAll is true (default when no explicit clobber list is given),
// every register class is considered clobbered.  This is conservative but safe.
// AsmOperand names a variable that the asm block reads (Ins) or writes (Outs).
// The lowerer resolves Name to the MIR2 virtual register currently bound in env.
type AsmOperand struct {
	Name string // variable name in scope
}

type AsmStmt struct {
	Target      string       // architecture tag, e.g. "z80"; "" = any
	Code        string       // verbatim assembly text
	ClobberAll  bool         // true when no explicit clobber list and no auto analysis
	Ins         []AsmOperand // explicit input operands  — (in x, y)
	Outs        []AsmOperand // explicit output operands — (out x)
	RetReg      string       // physical register name from (ret REG), e.g. "A", "HL"
	ClobberRegs []string     // explicit clobber list from (clob A, F); nil = auto
	ClobberAuto bool         // true when clobbers should be auto-computed from asm text
	// Delay marks the block the delay(N) builtin generates (docs/Exact_Time.md):
	// its text is a marker that becomes fillers after codegen, so its explicit
	// clobber list counts as written (mir2.AsmExtra.DeclaredWrites). User asm
	// blocks never set it.
	Delay bool `json:",omitempty"`
}

func (*AsmStmt) hirStmt() {}

// ── Expressions ───────────────────────────────────────────────────────────────

// Expr is the HIR expression interface.
// Every expression carries its resolved type.
type Expr interface {
	hirExpr()
	ExprTy() mir2.Ty
}

// IntLitExpr is an integer constant.
type IntLitExpr struct {
	// Untyped identifies source Nanz integer literals, excluding enums and casts.
	Untyped bool
	Val     int64
	Ty      mir2.Ty // TyU8, TyU16, TyI8, TyI16 …
}

func (*IntLitExpr) hirExpr()          {}
func (e *IntLitExpr) ExprTy() mir2.Ty { return e.Ty }

// BoolLitExpr is a boolean constant.
type BoolLitExpr struct{ Val bool }

func (*BoolLitExpr) hirExpr()        {}
func (*BoolLitExpr) ExprTy() mir2.Ty { return mir2.TyBool }

// VarRefExpr references a named variable or parameter.
type VarRefExpr struct {
	Volatile bool `json:",omitempty"` // observable memory access; preserve count and order
	Name     string
	Ty       mir2.Ty
}

func (*VarRefExpr) hirExpr()          {}
func (e *VarRefExpr) ExprTy() mir2.Ty { return e.Ty }

// BinExpr is a binary operation.
// Op is one of: + - * / % & | ^ << >> == != < <= > >=
type BinExpr struct {
	Op   string
	L, R Expr
	Ty   mir2.Ty
}

func (*BinExpr) hirExpr()          {}
func (e *BinExpr) ExprTy() mir2.Ty { return e.Ty }

// UnaryExpr is a unary operation.  Op is one of: - ! ~
type UnaryExpr struct {
	Op string
	X  Expr
	Ty mir2.Ty
}

func (*UnaryExpr) hirExpr()          {}
func (e *UnaryExpr) ExprTy() mir2.Ty { return e.Ty }

// CallExpr calls a named function.
type CallExpr struct {
	Fn   string
	Args []Expr
	Ty   mir2.Ty // return type; TyVoid for void calls
	// Method marks the method-syntax calls whose meaning depends on it: the
	// chain methods skip/take/zip/count/sum (a plain sum(...) is a call) and
	// a memory terminal written without its count (see MethodMarked). Text
	// forms spell it (call @.sum, (.sum ...), src.sum(n)). It is false on
	// every call of a program valid without it, and then omitted from the
	// HIR fingerprints, so their identities are unchanged.
	Method bool `json:",omitempty" fingerprint:"omitzero"`
}

func (*CallExpr) hirExpr()          {}
func (e *CallExpr) ExprTy() mir2.Ty { return e.Ty }

// CallSignature keeps source types and the derived aggregate-result ownership ABI.
// Nil at a call site means the frontend has not resolved its callable type.
type CallSignature struct {
	StructReturnBuffers []mir2.StructReturnBuffer `json:",omitempty"`
	Params              []mir2.Ty
	Returns             []mir2.Ty
}

func (s *CallSignature) Clone() *CallSignature {
	if s == nil {
		return nil
	}
	// Clone the recorded ABI exactly: cloning must not repair a malformed
	// descriptor or change alias relationships before the verifier checks it.
	source := &mir2.Inst{IndirectParamTys: s.Params, IndirectReturnTys: s.Returns, StructReturnBuffers: s.StructReturnBuffers}
	copy := &mir2.Inst{}
	mir2.CloneCallABIMetadata(copy, source)
	return &CallSignature{Params: copy.IndirectParamTys, Returns: copy.IndirectReturnTys, StructReturnBuffers: copy.StructReturnBuffers}
}

func (f *Func) Signature() *CallSignature {
	s := &CallSignature{}
	for _, p := range f.Params {
		s.Params = append(s.Params, p.Ty)
	}
	if len(f.RetTys) > 0 {
		s.Returns = append(s.Returns, f.RetTys...)
	} else if f.RetTy != mir2.TyVoid {
		s.Returns = []mir2.Ty{f.RetTy}
	}
	s.ResolveStructReturnABI()
	return s
}

// ResolveStructReturnABI records the ownership convention derived from source types.
func (s *CallSignature) ResolveStructReturnABI() {
	s.StructReturnBuffers = nil
	for ri, ret := range s.Returns {
		if ty, ok := mir2.BaseOf(ret).(*mir2.StructTy); ok {
			s.StructReturnBuffers = append(s.StructReturnBuffers, mir2.StructReturnBuffer{ReturnIndex: ri, ParamIndex: len(s.Params) + len(s.StructReturnBuffers), Ty: ty})
		}
	}

}

// CallIndirectExpr is an indirect function call through a pointer.
type CallIndirectExpr struct {
	Signature *CallSignature // optional resolved callable contract
	FnPtr     Expr           // expression yielding the function pointer
	Args      []Expr
	Ty        mir2.Ty // return type
}

func (*CallIndirectExpr) hirExpr()          {}
func (e *CallIndirectExpr) ExprTy() mir2.Ty { return e.Ty }

// FieldExpr accesses a struct field.  Offset is the byte offset from the base.
type FieldExpr struct {
	Volatile bool `json:",omitempty"` // observable memory access; preserve count and order
	X        Expr
	Field    string
	Offset   int
	Ty       mir2.Ty
}

func (*FieldExpr) hirExpr()          {}
func (e *FieldExpr) ExprTy() mir2.Ty { return e.Ty }

// BitExpr accesses a constant bit of an integer scalar.
// X must have scalar integer type; Bit is the zero-based bit index.
// The expression result type is always u8 (0 or 1).
type BitExpr struct {
	X   Expr
	Bit int
}

func (*BitExpr) hirExpr()        {}
func (*BitExpr) ExprTy() mir2.Ty { return mir2.TyU8 }

// AddrOfExpr takes the address of either a named symbol or an addressable
// expression such as a field/index lvalue.
type AddrOfExpr struct {
	Sym string  // global/function/string symbol name
	X   Expr    // optional addressable expression
	Ty  mir2.Ty // optional pointee-preserving pointer type; nil is legacy byte pointer
}

func (*AddrOfExpr) hirExpr() {}
func (e *AddrOfExpr) ExprTy() mir2.Ty {
	if e.Ty != nil {
		return e.Ty
	}
	return mir2.TyPtr
}

// LoadExpr dereferences a pointer: *Ptr
type LoadExpr struct {
	Volatile bool `json:",omitempty"` // observable memory access; preserve count and order
	Ptr      Expr // must have type TyPtr
	Ty       mir2.Ty
}

func (*LoadExpr) hirExpr()          {}
func (e *LoadExpr) ExprTy() mir2.Ty { return e.Ty }

// DerefExpr is an lvalue dereference (used as AssignStmt.Target).
// Same as LoadExpr but semantically marks "write target".
type DerefExpr struct {
	Volatile bool `json:",omitempty"` // observable memory access; preserve count and order
	Ptr      Expr
	Ty       mir2.Ty
}

func (*DerefExpr) hirExpr()          {}
func (e *DerefExpr) ExprTy() mir2.Ty { return e.Ty }

// CastExpr converts a value to another type (zero-extend, sign-extend, truncate).
type CastExpr struct {
	X  Expr
	Ty mir2.Ty
}

func (*CastExpr) hirExpr()          {}
func (e *CastExpr) ExprTy() mir2.Ty { return e.Ty }

// ConstPtrExpr is a typed pointer to a compile-time constant address.
// Syntax: @ptr(T, addr) — used for memory-mapped I/O and AT variables.
// Lowered to OpConst(addr, TyPtr) in MIR2 → LD HL, addr on Z80.
type ConstPtrExpr struct {
	ElemTy mir2.Ty // element type (for documentation; codegen uses TyPtr)
	Addr   uint16
}

func (*ConstPtrExpr) hirExpr()        {}
func (*ConstPtrExpr) ExprTy() mir2.Ty { return mir2.TyPtr }

// IndexExpr reads element i from an array pointer: base[i]
// Base must have type TyPtr (pointing to element type ElemTy).
// ElemStride is the byte size of each element (1 for u8, 2 for u16, etc.).
type IndexExpr struct {
	Volatile bool `json:",omitempty"` // observable memory access; preserve count and order
	// InBounds marks a C subscript whose base names a declared, complete,
	// static-storage array object: an element outside that object is
	// undefined behaviour (C89 3.3.6, C99 6.5.6p8). Only the C frontend sets
	// it; other frontends have made no such language rule. Lowering copies it
	// to the ptr_add (mir2.Inst.InBounds) only while Base is still a reference
	// to a visible global array.
	InBounds   bool `json:",omitempty"`
	Base       Expr // TyPtr — pointer to first element
	Idx        Expr // TyU8 or TyU16 — index
	ElemTy     mir2.Ty
	ElemStride int // bytes per element; 0 means derive from ElemTy.Width()/8
}

func (*IndexExpr) hirExpr()          {}
func (e *IndexExpr) ExprTy() mir2.Ty { return e.ElemTy }

// FieldInit is one field initializer inside a StructLitExpr.
type FieldInit struct {
	Name string
	Val  Expr
}

// StructLitExpr constructs a struct value inline: Color{r: 255, g: 0, b: 0}
// Lowered to a sequence of field stores.  When used as an expression value it
// allocates a temporary on the stack and returns a pointer (TyPtr) to it.
// When used directly as the RHS of an assignment whose target is a DerefExpr
// or a global VarRefExpr the lowerer writes fields in-place (no alloca needed).
type StructLitExpr struct {
	St     *mir2.StructTy
	Fields []FieldInit
}

func (*StructLitExpr) hirExpr()        {}
func (*StructLitExpr) ExprTy() mir2.Ty { return mir2.TyPtr }

// RangeSourceExpr is produced by range(lo..hi) / range(hi..lo).
// It is a pure counter source — no memory pointer, no Load.
// Elements are count..1: forward count is Hi-Lo; Rev selects Lo for range(n..0).
// This is the countdown contract in Nanz Language Book chapter 6, not Lo..Hi-1.
type RangeSourceExpr struct {
	Lo, Hi Expr
	Rev    bool // true when written as range(hi..lo), i.e. counting down
}

func (*RangeSourceExpr) hirExpr()        {}
func (*RangeSourceExpr) ExprTy() mir2.Ty { return mir2.TyU8 }

// GenMakeExpr creates a generator frame in place (ADR 0048): arguments are
// evaluated once and stored together with continuation tag 0. The body does
// not run until the first request. The expression's value is the frame itself
// (its struct type), owned by the declaring scope — never a hidden global.
type GenMakeExpr struct {
	Gen   string         // generator declaration name
	Frame *mir2.StructTy // frame layout: continuation tag, params, cross-yield locals
	Args  []Expr         // creation arguments (one per generator param)
}

func (*GenMakeExpr) hirExpr()          {}
func (e *GenMakeExpr) ExprTy() mir2.Ty { return e.Frame }

// GenNextExpr is the compiler-known pull operation of ADR 0049:
//
//	pull_next(&frame, &out) -> bool
//
// Statically resolved to the generator's concrete next function: true
// publishes exactly one element through out; false is permanent completion
// and leaves out unchanged.
type GenNextExpr struct {
	Gen    string  // generator declaration name
	ElemTy mir2.Ty // element type of Gen
	Frame  Expr    // address of the frame (pointer to Gen's frame struct)
	Out    Expr    // address of the element output (pointer to ElemTy)
}

func (*GenNextExpr) hirExpr()          {}
func (e *GenNextExpr) ExprTy() mir2.Ty { return mir2.TyBool }

// CondExpr is an if-as-expression: if Cond { Then } else { Else }.
// Both branches must produce the same type Ty.
// Used for: let x = if c { a } else { b }
type CondExpr struct {
	Cond Expr
	Then Expr // value from then-branch
	Else Expr // value from else-branch
	Ty   mir2.Ty
}

func (*CondExpr) hirExpr()          {}
func (e *CondExpr) ExprTy() mir2.Ty { return e.Ty }

// LetInExpr is a scoped binding: let Name = Init in Body.
// Evaluates Init, binds the result to Name, then evaluates Body.
type LetInExpr struct {
	Name string
	Ty   mir2.Ty // type of the bound variable (= Init.ExprTy())
	Init Expr    // initializer expression
	Body Expr    // body expression (may reference Name)
}

func (*LetInExpr) hirExpr()          {}
func (e *LetInExpr) ExprTy() mir2.Ty { return e.Body.ExprTy() }

// ── Convenience constructors ──────────────────────────────────────────────────

func U8(n int64) *IntLitExpr                  { return &IntLitExpr{Val: n, Ty: mir2.TyU8} }
func U16(n int64) *IntLitExpr                 { return &IntLitExpr{Val: n, Ty: mir2.TyU16} }
func Bool(v bool) *BoolLitExpr                { return &BoolLitExpr{Val: v} }
func Var(name string, ty mir2.Ty) *VarRefExpr { return &VarRefExpr{Name: name, Ty: ty} }
func Add(l, r Expr, ty mir2.Ty) *BinExpr      { return &BinExpr{Op: "+", L: l, R: r, Ty: ty} }
func Sub(l, r Expr, ty mir2.Ty) *BinExpr      { return &BinExpr{Op: "-", L: l, R: r, Ty: ty} }
func Mul(l, r Expr, ty mir2.Ty) *BinExpr      { return &BinExpr{Op: "*", L: l, R: r, Ty: ty} }
func Lt(l, r Expr) *BinExpr                   { return &BinExpr{Op: "<", L: l, R: r, Ty: mir2.TyBool} }
func Le(l, r Expr) *BinExpr                   { return &BinExpr{Op: "<=", L: l, R: r, Ty: mir2.TyBool} }
func Gt(l, r Expr) *BinExpr                   { return &BinExpr{Op: ">", L: l, R: r, Ty: mir2.TyBool} }
func Eq(l, r Expr) *BinExpr                   { return &BinExpr{Op: "==", L: l, R: r, Ty: mir2.TyBool} }
func Ne(l, r Expr) *BinExpr                   { return &BinExpr{Op: "!=", L: l, R: r, Ty: mir2.TyBool} }
func Call(fn string, ty mir2.Ty, args ...Expr) *CallExpr {
	return &CallExpr{Fn: fn, Args: args, Ty: ty}
}
func Addr(sym string) *AddrOfExpr         { return &AddrOfExpr{Sym: sym} }
func AddrExpr(x Expr) *AddrOfExpr         { return &AddrOfExpr{X: x} }
func Load(ptr Expr, ty mir2.Ty) *LoadExpr { return &LoadExpr{Ptr: ptr, Ty: ty} }
func Cast(x Expr, ty mir2.Ty) *CastExpr   { return &CastExpr{X: x, Ty: ty} }

func Ret(val Expr) *ReturnStmt          { return &ReturnStmt{Val: val} }
func RetVoid() *ReturnStmt              { return &ReturnStmt{} }
func RetMulti(vals ...Expr) *ReturnStmt { return &ReturnStmt{Vals: vals} }
func Decl(name string, ty mir2.Ty, init Expr) *VarDeclStmt {
	return &VarDeclStmt{Name: name, Ty: ty, Init: init}
}
func Assign(target Expr, val Expr) *AssignStmt { return &AssignStmt{Target: target, Val: val} }
func If(cond Expr, then *Block, els *Block) *IfStmt {
	return &IfStmt{Cond: cond, Then: then, Else: els}
}
func While(cond Expr, body *Block) *WhileStmt { return &WhileStmt{Cond: cond, Body: body} }
func For(v string, start, end Expr, body *Block) *ForRangeStmt {
	return &ForRangeStmt{Var: v, Start: start, End: end, Body: body}
}
func Blk(stmts ...Stmt) *Block { return &Block{Body: stmts} }

func Break() *BreakStmt       { return &BreakStmt{} }
func Continue() *ContinueStmt { return &ContinueStmt{} }
func Switch(val Expr, cases []*SwitchCase, def *Block) *SwitchStmt {
	return &SwitchStmt{Val: val, Cases: cases, Default: def}
}
func Case(val int64, body *Block) *SwitchCase { return &SwitchCase{Val: val, Body: body} }

// Index reads arr[i] where arr is a TyPtr to elements of elemTy.
// Stride is derived from elemTy if stride == 0.
func Index(base, idx Expr, elemTy mir2.Ty) *IndexExpr {
	return &IndexExpr{Base: base, Idx: idx, ElemTy: elemTy}
}

// IndexStride reads arr[i] with an explicit stride (bytes per element).
func IndexStride(base, idx Expr, elemTy mir2.Ty, stride int) *IndexExpr {
	return &IndexExpr{Base: base, Idx: idx, ElemTy: elemTy, ElemStride: stride}
}

// Field accesses struct field at byte offset from base pointer.
func FieldAccess(base Expr, field string, offset int, ty mir2.Ty) *FieldExpr {
	return &FieldExpr{X: base, Field: field, Offset: offset, Ty: ty}
}

// ── GEP-style convenience builders ─────────────────────────────────────────

// GEPStep describes one step in a chained pointer access.
type GEPStep struct {
	Kind   GEPKind
	Field  string  // for GEPField: field name
	Offset int     // for GEPField: byte offset
	Ty     mir2.Ty // result type after this step
	Idx    Expr    // for GEPIndex: index expression
	Stride int     // for GEPIndex: element stride in bytes (0 = derive from Ty)
}

// GEPKind distinguishes field access from array indexing.
type GEPKind int

const (
	GEPField GEPKind = iota // constant-offset struct field
	GEPIndex                // runtime-indexed array element
)

// GEP builds a chain of FieldExpr/IndexExpr for multi-level access like
// a[i].inner.x[j]. Each step wraps the previous result. Consecutive
// GEPField steps with constant offsets are folded into a single FieldExpr.
//
// Usage from any frontend:
//
//	hir.GEP(basePtr,
//	    hir.GEPStep{Kind: hir.GEPIndex, Idx: iExpr, Stride: 4, Ty: pointTy},
//	    hir.GEPStep{Kind: hir.GEPField, Field: "x", Offset: 2, Ty: mir2.TyU8},
//	)
//
// → IndexExpr{base, i, stride=4} wrapping FieldExpr{_, "x", off=2}
func GEP(base Expr, steps ...GEPStep) Expr {
	cur := base
	pendingFieldOff := 0
	pendingFieldName := ""
	pendingFieldTy := mir2.Ty(nil)

	flush := func() {
		if pendingFieldTy != nil && pendingFieldOff >= 0 {
			cur = &FieldExpr{X: cur, Field: pendingFieldName, Offset: pendingFieldOff, Ty: pendingFieldTy}
			pendingFieldOff = 0
			pendingFieldName = ""
			pendingFieldTy = nil
		}
	}

	for _, s := range steps {
		switch s.Kind {
		case GEPField:
			if pendingFieldTy == nil {
				// Start accumulating field offsets.
				pendingFieldOff = s.Offset
				pendingFieldName = s.Field
				pendingFieldTy = s.Ty
			} else {
				// Fold consecutive fields: a.inner.x → single Field(off1+off2).
				pendingFieldOff += s.Offset
				pendingFieldName = pendingFieldName + "." + s.Field
				pendingFieldTy = s.Ty
			}
		case GEPIndex:
			flush() // emit any pending field before index
			cur = &IndexExpr{Base: cur, Idx: s.Idx, ElemTy: s.Ty, ElemStride: s.Stride}
		}
	}
	flush() // emit trailing field
	return cur
}

// AssertStats counts backend checks actually attempted, including failed checks.
type AssertStats struct{ Executed, Passed, Failed int }

func (m *Module) RecordAssert(err error) error {
	if m.AssertStats != nil {
		m.AssertStats.Executed++
		if err == nil {
			m.AssertStats.Passed++
		} else {
			m.AssertStats.Failed++
		}
	}
	return err
}
