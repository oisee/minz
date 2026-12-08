package hir

import (
	"fmt"

	"github.com/minz/minzc/pkg/mir2"
)

// CheckPortIO rejects port I/O calls the lowering cannot honour, as source
// diagnostics instead of a panic in lowerPortIO:
//
//   - a constant port out of range: 0-255 for @in8/@out8 (they use
//     IN A,(n) / OUT (n),A, which put A, not the constant's high byte, on
//     A15-A8), 0-65535 for @in16/@out16;
//   - a variable port wider than 8 bits in @in8/@out8, which the lowering
//     would truncate silently (B = 0). `as u8` states the truncation and is
//     accepted.
//
// Both messages name @in16/@out16, the form a 16-bit port ($7FFD, $FFFD,
// $243B) needs.
func CheckPortIO(m *Module) error {
	if m == nil {
		return nil
	}
	for _, f := range m.Funcs {
		if f == nil || f.Body == nil {
			continue
		}
		locals := map[string]bool{}
		for _, p := range f.Params {
			locals[p.Name] = true
		}
		walkChainBlocks(f.Body, func(s Stmt) {
			switch st := s.(type) {
			case *VarDeclStmt:
				locals[st.Name] = true
			case *ForRangeStmt:
				locals[st.Var] = true
			case *ForEachStmt:
				locals[st.Var] = true
			}
		})
		var err error
		walkChainBlocks(f.Body, func(s Stmt) {
			if err != nil || nilHIR(s) {
				return
			}
			visitStmtExprs(s, func(e Expr) {
				if c, ok := e.(*CallExpr); ok && err == nil {
					if msg := portIOError(m, locals, c); msg != "" {
						err = stmtError(m, f, s, msg)
					}
				}
			})
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func portIOError(m *Module, locals map[string]bool, c *CallExpr) string {
	wide := c.Fn == "@in16" || c.Fn == "@out16"
	if !wide && c.Fn != "@in8" && c.Fn != "@out8" {
		return ""
	}
	want := 1
	if c.Fn == "@out8" || c.Fn == "@out16" {
		want = 2
	}
	if len(c.Args) != want {
		return fmt.Sprintf("%s takes %d argument(s), got %d", c.Fn, want, len(c.Args))
	}
	wideFn := "@in16"
	if want == 2 {
		wideFn = "@out16"
	}
	if port, ok := portConstantIn(m.Globals, func(n string) bool { return locals[n] }, c.Args[0]); ok {
		switch {
		case wide && (port < 0 || port > 0xFFFF):
			return fmt.Sprintf("%s port %d is out of range 0-65535", c.Fn, port)
		case !wide && (port < 0 || port > 0xFF):
			return fmt.Sprintf("%s port $%X is out of range 0-255: %s takes an 8-bit port; use %s for a 16-bit port address", c.Fn, port, c.Fn, wideFn)
		}
		return ""
	}
	if ty := c.Args[0].ExprTy(); !wide && ty != nil && mir2.ByteWidth(ty) > 1 {
		return fmt.Sprintf("%s port is %s, wider than u8: %s takes an 8-bit port and would drop the high byte; use %s for a 16-bit port address, or `as u8` to truncate on purpose", c.Fn, ty, c.Fn, wideFn)
	}
	return ""
}

// portConstantIn is the value of a port expression known at compile time: a
// literal (through casts) or a const global that no local of the function
// shadows. Anything else is a variable port.
func portConstantIn(globals []mir2.Global, isLocal func(string) bool, e Expr) (int64, bool) {
	if v, ok := sliceConstant(e); ok {
		return v, true
	}
	for {
		c, ok := e.(*CastExpr)
		if !ok {
			break
		}
		e = c.X
	}
	v, ok := e.(*VarRefExpr)
	if !ok || isLocal(v.Name) {
		return 0, false
	}
	for _, g := range globals {
		if g.Name == v.Name && g.IsConst && len(g.Init) > 0 {
			val := int64(0)
			for k := min(len(g.Init), 2) - 1; k >= 0; k-- { // little endian, u8 or u16
				val = val<<8 | int64(g.Init[k])
			}
			return val, true
		}
	}
	return 0, false
}

func stmtError(m *Module, f *Func, s Stmt, msg string) error {
	if loc, ok := m.SourceLocations[s]; ok && loc.Line > 0 {
		return fmt.Errorf("line %d: %s", loc.Line, msg)
	}
	return fmt.Errorf("%s: %s", f.Name, msg)
}
