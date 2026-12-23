package nanz

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
)

// Exact time (docs/Exact_Time.md): @exact / @exact(N) on a function, the
// delay(N) builtin and @mark("name") points.

// maxDelay caps delay(N); longer waits are loops the program should write.
const maxDelay = 1 << 20

// parseExactFun parses `@exact fun ...` or `@exact(N) fun ...`; the "@" is
// consumed, the attribute name is next.
func (p *parser) parseExactFun() (*hir.Func, error) {
	attr := p.l.next()
	pos := fmt.Sprintf("%s:%d", p.name, attr.line)
	var target int64
	if p.l.is(tokLParen) {
		usage := fmt.Errorf("%s: expected @exact or @exact(N) with N a positive integer number of T-states", pos)
		p.l.next()
		nTok, err := p.l.eat(tokInt)
		if err != nil {
			return nil, usage
		}
		target, err = strconv.ParseInt(nTok.val, 0, 64)
		if err != nil || target <= 0 || target > maxBudget {
			return nil, usage
		}
		if _, err := p.l.eat(tokRParen); err != nil {
			return nil, usage
		}
	}
	weave := ""
	if p.l.is(tokAt) && p.l.peekN(1).kind == tokIdent && p.l.peekN(1).val == "weave" {
		p.l.next()
		p.l.next()
		wusage := fmt.Errorf("%s: expected @weave(job) with job a @background function", pos)
		if _, err := p.l.eat(tokLParen); err != nil {
			return nil, wusage
		}
		nameTok, err := p.l.eat(tokIdent)
		if err != nil {
			return nil, wusage
		}
		if _, err := p.l.eat(tokRParen); err != nil {
			return nil, wusage
		}
		weave = nameTok.val
	}
	if p.l.is(tokAt) {
		return nil, fmt.Errorf("%s: @exact must be the only attribute of the function (besides @weave(job))", pos)
	}
	if !p.l.isIdent("fun") {
		return nil, fmt.Errorf("%s: @exact must be followed by a function declaration (fun ...)", pos)
	}
	p.inExactFun = true
	f, err := p.parseFunDecl(false)
	p.inExactFun = false
	if err != nil {
		return nil, err
	}
	if f.Body == nil {
		return nil, fmt.Errorf("%s: @exact needs a function with a body", pos)
	}
	if hasTimed(f.Body) {
		hir.UnrollConstantRanges(f.Body, isExactLoop)
	}
	f.Exact = &hir.Exact{Target: target, File: p.name, Line: attr.line, Weave: weave}
	// An exact function keeps its own body: no inliner copies a function
	// with inline assembly into its callers, where it would not be balanced.
	f.Body.Body = append([]hir.Stmt{&hir.AsmStmt{Target: "z80", Code: "; @exact-fun", ClobberAuto: true}}, f.Body.Body...)
	return f, nil
}

// parseBackgroundFun parses `@background fun job() { ... }` or
// `@background(N) fun ...`: the function runs as a coroutine in the gaps of
// the exact functions that @weave it, N T-states per resume (the CALL
// included) or a length the compiler chooses. The "@" is consumed.
func (p *parser) parseBackgroundFun() (*hir.Func, error) {
	attr := p.l.next()
	pos := fmt.Sprintf("%s:%d", p.name, attr.line)
	var quantum int64
	if p.l.is(tokLParen) {
		usage := fmt.Errorf("%s: expected @background or @background(N) with N the T-states of one resume, the CALL included", pos)
		p.l.next()
		nTok, err := p.l.eat(tokInt)
		if err != nil {
			return nil, usage
		}
		quantum, err = strconv.ParseInt(nTok.val, 0, 64)
		if err != nil || quantum <= 0 || quantum > maxBudget {
			return nil, usage
		}
		if _, err := p.l.eat(tokRParen); err != nil {
			return nil, usage
		}
	}
	if p.l.is(tokAt) {
		return nil, fmt.Errorf("%s: @background must be the only attribute of the function", pos)
	}
	if !p.l.isIdent("fun") {
		return nil, fmt.Errorf("%s: @background must be followed by a function declaration (fun ...)", pos)
	}
	f, err := p.parseFunDecl(false)
	if err != nil {
		return nil, err
	}
	if f.Body == nil {
		return nil, fmt.Errorf("%s: @background needs a function with a body", pos)
	}
	if len(f.Params) != 0 || len(f.RetTys) != 0 || f.RetTy != nil && f.RetTy != mir2.TyVoid || f.IsGen {
		return nil, fmt.Errorf("%s: %s: @background needs a function with no parameters and no result", pos, f.Name)
	}
	f.Background = &hir.Background{Quantum: quantum, File: p.name, Line: attr.line}
	// Nothing calls the job: the pipeline turns it into chunks resumed from
	// woven gaps. Keep it, and keep it out of the inliner.
	f.ReferencedByName = true
	f.Body.Body = append([]hir.Stmt{&hir.AsmStmt{Target: "z80", Code: "; @background-fun", ClobberAuto: true}}, f.Body.Body...)
	return f, nil
}

var userCostofDecl = regexp.MustCompile(`(?m)\bfun\s+costof\s*\(`)

// userCostof reports whether the source declares a function named costof.
func (p *parser) userCostof() bool {
	if p.costofDecl == nil {
		v := userCostofDecl.Match(p.l.src)
		p.costofDecl = &v
	}
	return *p.costofDecl
}

// CostofPrefix starts the symbol that holds costof(f): an absolute-address
// global "costof__f" whose address the pipeline sets, once f is balanced,
// to f's exact cost. Code reads the address, a link-time constant: no
// instruction's timing depends on it.
const CostofPrefix = "costof__"

// parseCostof parses `costof(f)`: a u16 equal to the exact cost of the
// @exact function f (from its first instruction through its RET).
func (p *parser) parseCostof() (hir.Expr, error) {
	kw := p.l.next() // costof
	pos := fmt.Sprintf("%s:%d", p.name, kw.line)
	usage := fmt.Errorf("%s: expected costof(f) with f an @exact function", pos)
	if _, err := p.l.eat(tokLParen); err != nil {
		return nil, usage
	}
	nameTok, err := p.l.eat(tokIdent)
	if err != nil {
		return nil, usage
	}
	if _, err := p.l.eat(tokRParen); err != nil {
		return nil, usage
	}
	sym := CostofPrefix + nameTok.val
	if p.module != nil {
		found := false
		for _, g := range p.module.Globals {
			if g.Name == sym {
				found = true
			}
		}
		if !found {
			zero := uint16(0)
			p.module.Globals = append(p.module.Globals, mir2.Global{Name: sym, Ty: mir2.TyU8, At: &zero})
			p.globalTypes[sym] = mir2.TyU8
		}
	}
	return &hir.CastExpr{X: &hir.AddrOfExpr{Sym: sym}, Ty: mir2.TyU16}, nil
}

var userDelayDecl = regexp.MustCompile(`(?m)\bfun\s+delay\s*\(`)

// userDelay reports whether the source declares a function named delay,
// which then takes the name from the builtin.
func (p *parser) userDelay() bool {
	if p.delayDeclared == nil {
		v := userDelayDecl.Match(p.l.src)
		p.delayDeclared = &v
	}
	return *p.delayDeclared
}

// parseDelay parses `delay(N)`: wait exactly N T-states. The statement
// becomes a marker in the assembly that the pipeline replaces by fillers on
// the final image; it may use F, B and C, which it declares clobbered.
func (p *parser) parseDelay() (hir.Stmt, error) {
	kw := p.l.next() // delay
	pos := fmt.Sprintf("%s:%d", p.name, kw.line)
	usage := fmt.Errorf("%s: expected delay(N) with N an integer number of T-states, at least 4", pos)
	if _, err := p.l.eat(tokLParen); err != nil {
		return nil, usage
	}
	nTok, err := p.l.eat(tokInt)
	if err != nil {
		return nil, usage
	}
	n, err := strconv.ParseInt(nTok.val, 0, 64)
	if err != nil {
		return nil, usage
	}
	if _, err := p.l.eat(tokRParen); err != nil {
		return nil, usage
	}
	if n < 4 {
		return nil, fmt.Errorf("%s: delay(%d): no instruction takes less than 4 T; ask for at least 4 (a 1-3 T difference is made by choosing other fillers, e.g. delay(5) for delay(4)+1)", pos, n)
	}
	if n > maxDelay {
		return nil, fmt.Errorf("%s: delay(%d): at most %d T", pos, n, maxDelay)
	}
	if p.module != nil {
		p.module.UsesDelay = true
	}
	return &hir.AsmStmt{
		Target:      "z80",
		Code:        fmt.Sprintf("; @delay %d %s", n, p.markerPos(kw.line)),
		ClobberRegs: []string{"F", "B", "C"},
		Delay:       true,
	}, nil
}

var markName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// parseMark parses `@mark("name")`: a label `.mark_name` at this point of
// the code, for timing checks in the emulator (mzx --assert-window).
func (p *parser) parseMark() (hir.Stmt, error) {
	at := p.l.next() // @
	p.l.next()       // mark
	pos := fmt.Sprintf("%s:%d", p.name, at.line)
	usage := fmt.Errorf("%s: expected @mark(\"name\") with a name of letters, digits and _", pos)
	if _, err := p.l.eat(tokLParen); err != nil {
		return nil, usage
	}
	nameTok, err := p.l.eat(tokString)
	if err != nil || !markName.MatchString(nameTok.val) {
		return nil, usage
	}
	if _, err := p.l.eat(tokRParen); err != nil {
		return nil, usage
	}
	if p.marks == nil {
		p.marks = map[string]int{}
	}
	if line, dup := p.marks[nameTok.val]; dup {
		return nil, fmt.Errorf("%s: @mark(%q) is already used on line %d", pos, nameTok.val, line)
	}
	p.marks[nameTok.val] = at.line
	return &hir.AsmStmt{Target: "z80", Code: ".mark_" + nameTok.val + ":", ClobberAuto: true}, nil
}

// parseExactLoop parses `@exact(N) for ...`, `@exact(N) while ...` or
// `@exact(N) loop ...` inside an @exact function: each iteration of the loop
// takes exactly N T-states, measured between two passes through the same
// point of the loop. Two markers bracket the body; the balancer finds the
// emitted loop that contains both and pads its header.
func (p *parser) parseExactLoop() (hir.Stmt, error) {
	at := p.l.next() // @
	p.l.next()       // exact
	pos := fmt.Sprintf("%s:%d", p.name, at.line)
	usage := fmt.Errorf("%s: expected @exact(N) before a loop, with N a positive integer number of T-states per iteration", pos)
	if _, err := p.l.eat(tokLParen); err != nil {
		return nil, usage
	}
	nTok, err := p.l.eat(tokInt)
	if err != nil {
		return nil, usage
	}
	n, err := strconv.ParseInt(nTok.val, 0, 64)
	if err != nil || n <= 0 || n > maxBudget {
		return nil, usage
	}
	if _, err := p.l.eat(tokRParen); err != nil {
		return nil, usage
	}
	if !p.inExactFun {
		return nil, fmt.Errorf("%s: @exact(%d) on a loop needs an @exact function around it", pos, n)
	}
	if !p.l.isIdent("for") && !p.l.isIdent("while") && !p.l.isIdent("loop") {
		return nil, fmt.Errorf("%s: @exact(%d) inside a function must be followed by a loop (for, while or loop)", pos, n)
	}
	st, err := p.parseStmt()
	if err != nil {
		return nil, err
	}
	var body *hir.Block
	switch x := st.(type) {
	case *hir.ForRangeStmt:
		body = x.Body
	case *hir.WhileStmt:
		body = x.Body
	}
	if body == nil {
		return nil, fmt.Errorf("%s: @exact(%d) supports `for i in A..B`, `while` and `loop`", pos, n)
	}
	if hasTimed(body) {
		hir.UnrollConstantRanges(body, isExactLoop)
	}
	p.exactLoops++
	id := p.exactLoops
	begin := &hir.AsmStmt{Target: "z80", Code: fmt.Sprintf("; @exact-iter %d %d %s", id, n, p.markerPos(at.line)), ClobberAuto: true}
	end := &hir.AsmStmt{Target: "z80", Code: fmt.Sprintf("; @exact-iter-end %d", id), ClobberAuto: true}
	body.Body = append(append([]hir.Stmt{begin}, body.Body...), end)
	return st, nil
}

// parseAt parses `@at(T) stmt` or `@at(LO..HI) stmt` inside an exact
// region: the anchor of stmt (its first port access, else its first memory
// store) starts T, or LO..HI, T-states after the start of the region's body
// (an @exact function's body, or one iteration of an @exact(N) loop). The
// statement is bracketed by markers; the weaver (pkg/wcet) reorders the
// region's code on the final image. `@at(...) @mark("x") stmt` marks the
// anchor.
//
// `@after(NAME, N)` or `@after(NAME, LO..HI)` (alone or together with @at)
// times the statement relative to another timed statement of the same
// region: its anchor starts N (or LO..HI) T after the anchor of the timed
// statement marked @mark("NAME"). The weaver resolves the name.
func (p *parser) parseAt() (hir.Stmt, error) {
	first := p.l.peek() // @
	pos := fmt.Sprintf("%s:%d", p.name, first.line)
	var stmts []hir.Stmt
	hasAt, hasAfter, hasMark := false, false, false
	lo, hi := int64(0), int64(maxBudget)
	var afterName string
	var alo, ahi int64
attrs:
	for p.l.is(tokAt) && p.l.peekN(1).kind == tokIdent {
		attr := p.l.peekN(1).val
		switch attr {
		case "at":
			if hasAt {
				return nil, fmt.Errorf("%s: one @at per statement", pos)
			}
			p.l.next()
			p.l.next()
			usage := fmt.Errorf("%s: expected @at(T) or @at(LO..HI) with integer T-states from the start of the exact region", pos)
			if _, err := p.l.eat(tokLParen); err != nil {
				return nil, usage
			}
			var err error
			if lo, hi, err = p.parseTimeRange(usage); err != nil {
				return nil, err
			}
			if _, err := p.l.eat(tokRParen); err != nil {
				return nil, usage
			}
			if hi < lo {
				return nil, fmt.Errorf("%s: @at(%d..%d): the window ends before it starts", pos, lo, hi)
			}
			hasAt = true
		case "after":
			if hasAfter {
				return nil, fmt.Errorf("%s: one @after per statement", pos)
			}
			p.l.next()
			p.l.next()
			usage := fmt.Errorf("%s: expected @after(NAME, N) or @after(NAME, LO..HI): NAME is the @mark of another timed statement, N integer T-states", pos)
			if _, err := p.l.eat(tokLParen); err != nil {
				return nil, usage
			}
			nameTok, err := p.l.eat(tokIdent)
			if err != nil || !markName.MatchString(nameTok.val) {
				return nil, usage
			}
			if _, err := p.l.eat(tokComma); err != nil {
				return nil, usage
			}
			if alo, ahi, err = p.parseTimeRange(usage); err != nil {
				return nil, err
			}
			if _, err := p.l.eat(tokRParen); err != nil {
				return nil, usage
			}
			if ahi < alo {
				return nil, fmt.Errorf("%s: @after(%s, %d..%d): the window ends before it starts", pos, nameTok.val, alo, ahi)
			}
			afterName, hasAfter = nameTok.val, true
		case "mark":
			if hasMark {
				return nil, fmt.Errorf("%s: one @mark per timed statement", pos)
			}
			if !p.inExactFun {
				return nil, fmt.Errorf("%s: @at needs an @exact function (or an @exact(N) loop inside one) around it", pos)
			}
			mark, err := p.parseMark()
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, mark)
			hasMark = true
		default:
			break attrs
		}
		if !p.inExactFun {
			what := "@at"
			if attr == "after" {
				what = "@after"
			}
			return nil, fmt.Errorf("%s: %s needs an @exact function (or an @exact(N) loop inside one) around it", pos, what)
		}
	}
	if !hasAt && !hasAfter {
		return nil, fmt.Errorf("%s: @mark before @at/@after: expected a timed statement", pos)
	}
	st, err := p.parseStmt()
	if err != nil {
		return nil, err
	}
	switch st.(type) {
	case *hir.VarDeclStmt, *hir.TupleLetStmt:
		return nil, fmt.Errorf("%s: @at times a statement with an effect; a declaration has none", pos)
	case *hir.ForRangeStmt, *hir.WhileStmt:
		return nil, fmt.Errorf("%s: @at times one statement, not a loop", pos)
	}
	p.timedStmts++
	id := p.timedStmts
	head := []hir.Stmt{&hir.AsmStmt{Target: "z80", Code: fmt.Sprintf("; @at %d %d %d %s", id, lo, hi, p.markerPos(first.line)), ClobberAuto: true}}
	if hasAfter {
		head = append(head, &hir.AsmStmt{Target: "z80", Code: fmt.Sprintf("; @after %d %s %d %d", id, afterName, alo, ahi), ClobberAuto: true})
	}
	end := &hir.AsmStmt{Target: "z80", Code: fmt.Sprintf("; @at-end %d", id), ClobberAuto: true}
	stmts = append(append(head, stmts...), st, end)
	return &hir.Block{Body: stmts}, nil
}

// parseTimeRange parses `T` or `LO..HI`, integers in T-states.
func (p *parser) parseTimeRange(usage error) (int64, int64, error) {
	num := func() (int64, error) {
		tok, err := p.l.eat(tokInt)
		if err != nil {
			return 0, usage
		}
		v, err := strconv.ParseInt(tok.val, 0, 64)
		if err != nil || v < 0 || v > maxBudget {
			return 0, usage
		}
		return v, nil
	}
	lo, err := num()
	if err != nil {
		return 0, 0, err
	}
	hi := lo
	if p.l.is(tokDotDot) {
		p.l.next()
		if hi, err = num(); err != nil {
			return 0, 0, err
		}
	}
	return lo, hi, nil
}

// hasTimed reports @at statements in b outside nested @exact(N) loops.
func hasTimed(b *hir.Block) bool {
	found := false
	var visit func(b *hir.Block)
	visit = func(b *hir.Block) {
		if b == nil {
			return
		}
		for _, s := range b.Body {
			if isExactLoop(s) {
				continue
			}
			switch x := s.(type) {
			case *hir.AsmStmt:
				if strings.HasPrefix(x.Code, "; @at ") {
					found = true
				}
			case *hir.Block:
				visit(x)
			case *hir.IfStmt:
				visit(x.Then)
				visit(x.Else)
			case *hir.WhileStmt:
				visit(x.Body)
			case *hir.ForRangeStmt:
				visit(x.Body)
			}
		}
	}
	visit(b)
	return found
}

// isExactLoop reports an @exact(N) loop (its body starts with the marker).
func isExactLoop(s hir.Stmt) bool {
	var body *hir.Block
	switch x := s.(type) {
	case *hir.ForRangeStmt:
		body = x.Body
	case *hir.WhileStmt:
		body = x.Body
	}
	if body == nil || len(body.Body) == 0 {
		return false
	}
	a, ok := body.Body[0].(*hir.AsmStmt)
	return ok && strings.HasPrefix(a.Code, "; @exact-iter ")
}

// markerPos is "file:line" for an assembly marker comment: the file's base
// name, since "/" separates instructions in inline assembly.
func (p *parser) markerPos(line int) string {
	name := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == ';' {
			return '_'
		}
		return r
	}, filepath.Base(p.name))
	return fmt.Sprintf("%s:%d", name, line)
}
