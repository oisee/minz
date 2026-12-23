package nanz

import (
	"fmt"
	"strconv"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
)

// maxBudget caps N in @budget(N) and @slices(N); larger budgets are not
// meaningful per call and would only invite overflow.
const maxBudget = 1 << 40

// parseBudgetedFun parses `@budget(N) fun ...` or `@slices(N) fun ...`; the
// "@" is consumed, the attribute name is next. For @slices it rewrites the
// function (hir.SliceLoopFunc) and returns its cursor global. See
// docs/Budgets_and_Slices.md.
func (p *parser) parseBudgetedFun() (*hir.Func, *mir2.Global, error) {
	attr := p.l.next()
	pos := fmt.Sprintf("%s:%d", p.name, attr.line)
	usage := fmt.Errorf("%s: expected @%s(N) with N a positive integer number of T-states", pos, attr.val)
	if attr.val == "slices" {
		usage = fmt.Errorf("%s: expected @slices(N) with N a positive integer number of T-states (or @slices(exact N))", pos)
	}
	if _, err := p.l.eat(tokLParen); err != nil {
		return nil, nil, usage
	}
	exact := false
	if attr.val == "slices" && p.l.isIdent("exact") {
		p.l.next()
		exact = true
	}
	nTok, err := p.l.eat(tokInt)
	if err != nil {
		return nil, nil, usage
	}
	limit, err := strconv.ParseInt(nTok.val, 0, 64)
	if err != nil || limit <= 0 || limit > maxBudget {
		return nil, nil, usage
	}
	if _, err := p.l.eat(tokRParen); err != nil {
		return nil, nil, usage
	}
	if p.l.is(tokAt) {
		return nil, nil, fmt.Errorf("%s: @%s must be the only attribute of the function", pos, attr.val)
	}
	if !p.l.isIdent("fun") {
		return nil, nil, fmt.Errorf("%s: @%s must be followed by a function declaration (fun ...)", pos, attr.val)
	}
	f, err := p.parseFunDecl(false)
	if err != nil {
		return nil, nil, err
	}
	if f.Body == nil {
		return nil, nil, fmt.Errorf("%s: @%s needs a function with a body", pos, attr.val)
	}
	f.Budget = &hir.Budget{Limit: limit, File: p.name, Line: attr.line, Exact: exact}
	if attr.val == "budget" {
		return f, nil, nil
	}
	cursor := f.Name + "__slice_cursor"
	for n := 2; p.globalTypes[cursor] != nil; n++ {
		cursor = fmt.Sprintf("%s__slice_cursor%d", f.Name, n)
	}
	g, err := hir.SliceLoopFunc(f, cursor)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %s: %w", pos, f.Name, err)
	}
	p.globalTypes[cursor] = g.Ty
	// Callers see name() -> bool.
	p.funcSigs[f.Name] = f.RetTy
	if exact {
		// @slices(exact N): every call, the last of a pass included, is
		// balanced to N like an @exact(N) function (docs/Budgets_and_Slices.md);
		// the marker keeps it out of the inliner.
		f.Exact = &hir.Exact{Target: limit, File: p.name, Line: attr.line}
		f.Body.Body = append([]hir.Stmt{&hir.AsmStmt{Target: "z80", Code: "; @exact-fun", ClobberAuto: true}}, f.Body.Body...)
	}
	return f, &g, nil
}
