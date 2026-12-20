package nanz

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/hir"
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
	if p.l.is(tokAt) {
		return nil, fmt.Errorf("%s: @exact must be the only attribute of the function", pos)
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
	f.Exact = &hir.Exact{Target: target, File: p.name, Line: attr.line}
	// An exact function keeps its own body: no inliner copies a function
	// with inline assembly into its callers, where it would not be balanced.
	f.Body.Body = append([]hir.Stmt{&hir.AsmStmt{Target: "z80", Code: "; @exact-fun", ClobberAuto: true}}, f.Body.Body...)
	return f, nil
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
	p.exactLoops++
	id := p.exactLoops
	begin := &hir.AsmStmt{Target: "z80", Code: fmt.Sprintf("; @exact-iter %d %d %s", id, n, p.markerPos(at.line)), ClobberAuto: true}
	end := &hir.AsmStmt{Target: "z80", Code: fmt.Sprintf("; @exact-iter-end %d", id), ClobberAuto: true}
	body.Body = append(append([]hir.Stmt{begin}, body.Body...), end)
	return st, nil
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
