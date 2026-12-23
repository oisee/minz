package hir

import "fmt"

// Budget is a function's @budget(N) or @slices(N) attribute
// (docs/Budgets_and_Slices.md, ADR 0058). The pipeline checks, on the final
// Z80 image, that the cost report bounds one call of the function by Limit
// T-states. @budget never changes generated code; @slices rewrites the
// function before lowering (SliceLoopFunc) and the pipeline chooses its K.
type Budget struct {
	Limit int64
	File  string // source file of the attribute, for diagnostics
	Line  int    // source line of the attribute
	// Slices is non-nil for @slices(N).
	Slices *SliceLoop `json:",omitempty"`
	// Exact is set for @slices(exact N): every call costs exactly Limit
	// (the function also carries Exact with that target).
	Exact bool `json:",omitempty" fingerprint:"omitzero"`
}

// Pos is the attribute's "file:line" position.
func (b *Budget) Pos() string { return fmt.Sprintf("%s:%d", b.File, b.Line) }

// HasBudgets reports whether any function of m carries @budget or @slices.
func HasBudgets(m *Module) bool {
	if m == nil {
		return false
	}
	for _, f := range m.Funcs {
		if f != nil && f.Budget != nil {
			return true
		}
	}
	return false
}

// Exact is a function's @exact or @exact(N) attribute (docs/Exact_Time.md).
// The pipeline balances the function on the final Z80 image so that every
// call takes the same number of T-states (Target when non-zero), or fails.
type Exact struct {
	Target int64 // 0: any constant
	File   string
	Line   int
	// Weave names the @background function whose resumes fill this
	// function's gaps (@weave(job)); empty for none.
	Weave string `json:",omitempty" fingerprint:"omitzero"`
}

// Background is a function's @background or @background(N) attribute
// (docs/Exact_Time.md): the function runs as a coroutine in the gaps of the
// exact functions that @weave it. Quantum is the exact cost of one resume,
// the CALL included, or 0 for the compiler's choice.
type Background struct {
	Quantum int64
	File    string
	Line    int
}

// Pos is the attribute's "file:line" position.
func (b *Background) Pos() string { return fmt.Sprintf("%s:%d", b.File, b.Line) }

// Pos is the attribute's "file:line" position.
func (e *Exact) Pos() string { return fmt.Sprintf("%s:%d", e.File, e.Line) }

// HasExact reports whether any function of m carries @exact.
func HasExact(m *Module) bool {
	if m == nil {
		return false
	}
	for _, f := range m.Funcs {
		if f != nil && f.Exact != nil {
			return true
		}
	}
	return false
}

// WalkAddrOf calls visit for every address-of expression in b, nested
// blocks included.
func WalkAddrOf(b *Block, visit func(*AddrOfExpr)) {
	walkGraceBlocks(b, "", func(_ string, blk *Block) {
		for _, s := range blk.Body {
			visitStmtExprs(s, func(e Expr) {
				if a, ok := e.(*AddrOfExpr); ok {
					visit(a)
				}
			})
			if g, ok := s.(*GenForStmt); ok {
				for _, a := range g.Args {
					walkExpr(a, func(e Expr) {
						if x, ok := e.(*AddrOfExpr); ok {
							visit(x)
						}
					})
				}
				WalkAddrOf(g.Body, visit)
			}
		}
	})
}
