package hir

import "fmt"

// Budget is a function's @budget(N) attribute (docs/Budgets_and_Slices.md,
// ADR 0058). The pipeline checks, on the final Z80 image, that the cost
// report bounds one call of the function by Limit T-states. A budget never
// changes generated code.
type Budget struct {
	Limit int64
	File  string // source file of the attribute, for diagnostics
	Line  int    // source line of the attribute
}

// Pos is the attribute's "file:line" position.
func (b *Budget) Pos() string { return fmt.Sprintf("%s:%d", b.File, b.Line) }

// HasBudgets reports whether any function of m carries @budget.
func HasBudgets(m *Module) bool {
	for _, f := range m.Funcs {
		if f.Budget != nil {
			return true
		}
	}
	return false
}
