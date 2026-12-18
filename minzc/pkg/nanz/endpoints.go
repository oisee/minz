package nanz

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
)

// Typed channel endpoints and the `system` block (ADR 0060).
//
// `send T` / `recv T` parameters are channel numbers (u8) with an
// hir.Endpoint mark. Endpoint operations become hir.Ep* calls; per-CPU
// specialisation (pkg/meduzasys) gives them constant channels and lowers them
// to chan.nanz. The ownership rules of ADR 0060 §2 are checked after the
// module is parsed (checkEndpoints).

// epState is the parser's endpoint bookkeeping.
type epState struct {
	endpoints map[string]*hir.Endpoint      // endpoint parameters of the function being parsed
	lines     map[*hir.VarRefExpr]int       // source line of every reference to an endpoint name
	lambdas   map[*hir.Func]map[string]bool // lambda → endpoint names visible where it was written
	count     int                           // fresh names for lowered loops
	temps     map[*hir.VarDeclStmt]bool     // the declarations it made
}

func isEpIntrinsic(fn string) bool {
	switch fn {
	case hir.EpSend, hir.EpRecv, hir.EpTryRecv, hir.EpClose:
		return true
	}
	return false
}

func (p *parser) noteEndpointRef(ref *hir.VarRefExpr, line int) {
	if p.ep.endpoints[ref.Name] == nil {
		return
	}
	if p.ep.lines == nil {
		p.ep.lines = map[*hir.VarRefExpr]int{}
	}
	p.ep.lines[ref] = line
}

// noteLambdaEndpoints records the endpoints visible where a lambda is
// written, so a capture can be refused after captures are inferred.
func (p *parser) noteLambdaEndpoints(f *hir.Func) {
	if len(p.ep.endpoints) == 0 {
		return
	}
	if p.ep.lambdas == nil {
		p.ep.lambdas = map[*hir.Func]map[string]bool{}
	}
	names := map[string]bool{}
	for n := range p.ep.endpoints {
		names[n] = true
	}
	p.ep.lambdas[f] = names
}

// parseEndpointType parses `send T` / `recv T` in a parameter type. The
// words are contextual: they start an endpoint only when a type follows, so a
// type named `send` keeps working. `remote send T` is reserved (§8).
func (p *parser) parseEndpointType() (*hir.Endpoint, bool, error) {
	t := p.l.peek()
	if t.kind != tokIdent {
		return nil, false, nil
	}
	typeStart := func(k token) bool {
		return k.kind == tokIdent || k.kind == tokLBrack || k.kind == tokCaret
	}
	switch t.val {
	case "remote":
		n := p.l.peekN(1)
		if n.kind == tokIdent && (n.val == "send" || n.val == "recv") && typeStart(p.l.peekN(2)) {
			return nil, true, fmt.Errorf("line %d: remote endpoints (remote %s T) are not implemented yet (ADR 0060 §8)", t.line, n.val)
		}
		return nil, false, nil
	case "send", "recv":
		if !typeStart(p.l.peekN(1)) {
			return nil, false, nil
		}
	default:
		return nil, false, nil
	}
	p.l.next()
	elem, err := p.parseType()
	if err != nil {
		return nil, true, err
	}
	if _, err := hir.ElemSize(elem); err != nil {
		return nil, true, fmt.Errorf("line %d: %s %s: %v", t.line, t.val, elem, err)
	}
	dir := hir.EndpointSend
	if t.val == "recv" {
		dir = hir.EndpointRecv
	}
	return &hir.Endpoint{Dir: dir, Elem: elem}, true, nil
}

// elemSizeLit is the element size as the length argument of chan.nanz: 256
// travels as 0.
func elemSizeLit(elem mir2.Ty) *hir.IntLitExpr {
	n, _ := hir.ElemSize(elem)
	return &hir.IntLitExpr{Val: int64(n & 0xFF), Ty: mir2.TyU8}
}

// parseEndpointMethod parses `ep.send(v)`, `ep.close()`, `ep.recv(&v)` and
// `ep.try_recv(&v)` after the method name.
func (p *parser) parseEndpointMethod(ep *hir.VarRefExpr, method token) (hir.Expr, error) {
	info := p.ep.endpoints[ep.Name]
	if !p.l.is(tokLParen) {
		return nil, fmt.Errorf("line %d: endpoint %s has no field %s (methods: send, close, recv, try_recv)", method.line, ep.Name, method.val)
	}
	p.l.next()
	var args []hir.Expr
	for !p.l.is(tokRParen) && !p.l.is(tokEOF) {
		a, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		args = append(args, a)
		if p.l.is(tokComma) {
			p.l.next()
		}
	}
	if _, err := p.l.eat(tokRParen); err != nil {
		return nil, err
	}
	need := func(dir hir.EndpointDir, n int) error {
		if info.Dir != dir {
			return fmt.Errorf("line %d: %s is a %s endpoint; %s needs a %s endpoint", method.line, ep.Name, info.Dir, method.val, dir)
		}
		if len(args) != n {
			return fmt.Errorf("line %d: %s.%s takes %d argument(s), got %d", method.line, ep.Name, method.val, n, len(args))
		}
		return nil
	}
	switch method.val {
	case "send":
		if err := need(hir.EndpointSend, 1); err != nil {
			return nil, err
		}
		v, err := p.endpointValue(args[0], info.Elem, method.line, ep.Name)
		if err != nil {
			return nil, err
		}
		return &hir.CallExpr{Fn: hir.EpSend, Args: []hir.Expr{ep, v}, Ty: mir2.TyU8}, nil
	case "close":
		if err := need(hir.EndpointSend, 0); err != nil {
			return nil, err
		}
		return &hir.CallExpr{Fn: hir.EpClose, Args: []hir.Expr{ep}, Ty: mir2.TyU8}, nil
	case "recv", "try_recv":
		if err := need(hir.EndpointRecv, 1); err != nil {
			return nil, err
		}
		if !isPointerTy(p.exprTy(args[0])) {
			return nil, fmt.Errorf("line %d: %s.%s takes a pointer to a %s (write &v)", method.line, ep.Name, method.val, info.Elem)
		}
		if a, ok := args[0].(*hir.AddrOfExpr); ok && a.Sym != "" {
			if ty, known := p.varTypes[a.Sym]; known && p.localArrayElems[a.Sym] == nil && !hir.SameElem(ty, info.Elem) {
				return nil, fmt.Errorf("line %d: %s.%s: &%s points to a %s, the channel carries %s", method.line, ep.Name, method.val, a.Sym, ty, info.Elem)
			}
		}
		fn := hir.EpRecv
		if method.val == "try_recv" {
			fn = hir.EpTryRecv
		}
		return &hir.CallExpr{Fn: fn, Args: []hir.Expr{ep, args[0], elemSizeLit(info.Elem)}, Ty: mir2.TyU8}, nil
	}
	return nil, fmt.Errorf("line %d: endpoint %s has no method %s (send, close, recv, try_recv)", method.line, ep.Name, method.val)
}

func isPointerTy(ty mir2.Ty) bool {
	if ty == nil {
		return false
	}
	return mir2.IsPointer(ty)
}

// endpointValue checks the value given to send: the element type, or an
// integer literal that fits a scalar element.
func (p *parser) endpointValue(v hir.Expr, elem mir2.Ty, line int, name string) (hir.Expr, error) {
	if lit, ok := v.(*hir.IntLitExpr); ok {
		if _, scalar := elem.(*mir2.StructTy); !scalar {
			w, _ := hir.ElemSize(elem)
			if intLiteralFits(lit.Val, w*8) || (lit.Val >= 0 && lit.Val < int64(1)<<(w*8)) {
				return &hir.IntLitExpr{Val: lit.Val, Ty: elem}, nil
			}
			return nil, fmt.Errorf("line %d: %d does not fit the %s elements of %s", line, lit.Val, elem, name)
		}
	}
	ty := p.exprTy(v)
	if vr, ok := v.(*hir.VarRefExpr); ok && p.localArrayElems[vr.Name] != nil {
		return nil, fmt.Errorf("line %d: %s.send: %s is an array; channel elements are scalars or structs", line, name, vr.Name)
	}
	if ty == nil || !hir.SameElem(ty, elem) {
		return nil, fmt.Errorf("line %d: %s.send: the value is %v, the channel carries %s", line, name, ty, elem)
	}
	return v, nil
}

// parseEndpointFor lowers `for v in inp { body }` (ADR 0060 §3): receive
// until MD_EOF; any other result than MD_OK fail-stops the CPU.
func (p *parser) parseEndpointFor(varTok token, explicit mir2.Ty, inp *hir.VarRefExpr) (hir.Stmt, error) {
	info := p.ep.endpoints[inp.Name]
	if info.Dir != hir.EndpointRecv {
		return nil, fmt.Errorf("line %d: for %s in %s: %s is a send endpoint", varTok.line, varTok.val, inp.Name, inp.Name)
	}
	if explicit != nil && !hir.SameElem(explicit, info.Elem) {
		return nil, fmt.Errorf("line %d: for %s: %s in %s: the channel carries %s", varTok.line, varTok.val, explicit, inp.Name, info.Elem)
	}
	if p.ep.endpoints[varTok.val] != nil {
		return nil, fmt.Errorf("line %d: loop variable %s shadows an endpoint", varTok.line, varTok.val)
	}
	elem := info.Elem
	saved, had := p.varTypes[varTok.val]
	p.varTypes[varTok.val] = elem
	p.uninitVars = nil
	body, err := p.parseBlock()
	if had {
		p.varTypes[varTok.val] = saved
	} else {
		delete(p.varTypes, varTok.val)
	}
	if err != nil {
		return nil, err
	}
	rName := fmt.Sprintf("__md_r%d", p.ep.count)
	p.ep.count++
	if p.ep.temps == nil {
		p.ep.temps = map[*hir.VarDeclStmt]bool{}
	}
	r := func() *hir.VarRefExpr { return &hir.VarRefExpr{Name: rName, Ty: mir2.TyU8} }
	addrTy := p.pointerTo(elem)
	if _, st := elem.(*mir2.StructTy); st {
		addrTy = p.pointerType()
	}
	ref := &hir.VarRefExpr{Name: inp.Name, Ty: inp.Ty}
	p.noteEndpointRef(ref, varTok.line)
	recv := &hir.CallExpr{Fn: hir.EpRecv, Args: []hir.Expr{ref, &hir.AddrOfExpr{Sym: varTok.val, Ty: addrTy}, elemSizeLit(elem)}, Ty: mir2.TyU8}
	lit := func(v int64) *hir.IntLitExpr { return &hir.IntLitExpr{Val: v, Ty: mir2.TyU8} }
	loop := &hir.WhileStmt{Cond: &hir.BoolLitExpr{Val: true}, Body: hir.Blk(
		&hir.AssignStmt{Target: r(), Val: recv},
		&hir.IfStmt{Cond: &hir.BinExpr{Op: "!=", L: r(), R: lit(0), Ty: mir2.TyBool}, Then: hir.Blk(
			&hir.IfStmt{Cond: &hir.BinExpr{Op: "==", L: r(), R: lit(1), Ty: mir2.TyBool}, Then: hir.Blk(&hir.BreakStmt{})},
			&hir.ExprStmt{Expr: &hir.CallExpr{Fn: hir.EpFail, Args: []hir.Expr{r()}, Ty: mir2.TyVoid}},
		)},
		body,
	)}
	temp := &hir.VarDeclStmt{Name: rName, Ty: mir2.TyU8}
	p.ep.temps[temp] = true
	return hir.Blk(
		&hir.VarDeclStmt{Name: varTok.val, Ty: elem},
		temp,
		loop,
	), nil
}

// isSystemBlockStart: `system Name {` at module level.
func (p *parser) isSystemBlockStart() bool {
	t := p.l.peek()
	return t.kind == tokIdent && t.val == "system" && p.l.peekN(1).kind == tokIdent && p.l.peekN(2).kind == tokLBrace
}

// parseSystemBlock parses
//
//	system Name {
//	    chan name: T [= n]
//	    cpu N: stage(arg, ...)
//	}
//
// Items are separated by newlines or `;`. Checks that need the whole module
// (stage signatures) run in pkg/meduzasys.
func (p *parser) parseSystemBlock() (*hir.System, error) {
	kw := p.l.next() // system
	name := p.l.next()
	p.l.next() // {
	sys := &hir.System{Name: name.val, Line: kw.line}
	chans := map[string]int{}
	cpus := map[int]int{}
	for !p.l.is(tokRBrace) {
		if p.l.is(tokEOF) {
			return nil, fmt.Errorf("line %d: system %s: missing }", kw.line, name.val)
		}
		if p.l.is(tokSemi) {
			p.l.next()
			continue
		}
		t := p.l.next()
		switch {
		case t.kind == tokIdent && t.val == "chan":
			cn, err := p.l.eat(tokIdent)
			if err != nil {
				return nil, fmt.Errorf("line %d: chan: expected a name", t.line)
			}
			if prev, dup := chans[cn.val]; dup {
				return nil, fmt.Errorf("line %d: channel %s is already declared on line %d", cn.line, cn.val, prev)
			}
			if _, err := p.l.eat(tokColon); err != nil {
				return nil, fmt.Errorf("line %d: chan %s: expected `: type`", cn.line, cn.val)
			}
			elem, err := p.parseType()
			if err != nil {
				return nil, err
			}
			if _, err := hir.ElemSize(elem); err != nil {
				return nil, fmt.Errorf("line %d: chan %s: %v", cn.line, cn.val, err)
			}
			c := hir.SystemChan{Name: cn.val, Elem: elem, Num: -1, Line: cn.line}
			if p.l.is(tokEq) {
				p.l.next()
				nt, err := p.l.eat(tokInt)
				if err != nil {
					return nil, fmt.Errorf("line %d: chan %s = n: expected a number", cn.line, cn.val)
				}
				n, err := strconv.ParseInt(nt.val, 0, 64)
				if err != nil || n < 0 || n > 0xEF {
					return nil, fmt.Errorf("line %d: chan %s = %s: channel numbers are $00-$EF", cn.line, cn.val, nt.val)
				}
				c.Num = int(n)
			}
			if p.l.isIdent("net") {
				return nil, fmt.Errorf("line %d: chan %s: network channels (net in/out) are not implemented yet (ADR 0060 §8)", cn.line, cn.val)
			}
			chans[cn.val] = cn.line
			sys.Chans = append(sys.Chans, c)
		case t.kind == tokIdent && t.val == "cpu":
			if p.l.isIdent("auto") {
				return nil, fmt.Errorf("line %d: cpu auto is not implemented yet (ADR 0060 §7)", t.line)
			}
			nt, err := p.l.eat(tokInt)
			if err != nil {
				return nil, fmt.Errorf("line %d: cpu: expected a CPU number", t.line)
			}
			n, err := strconv.ParseInt(nt.val, 0, 64)
			if err != nil || n < 0 || n > 8 {
				return nil, fmt.Errorf("line %d: cpu %s: CPU numbers are 0-8", t.line, nt.val)
			}
			if prev, dup := cpus[int(n)]; dup {
				return nil, fmt.Errorf("line %d: cpu %d already runs a stage (line %d); one stage per CPU", t.line, n, prev)
			}
			if _, err := p.l.eat(tokColon); err != nil {
				return nil, fmt.Errorf("line %d: cpu %d: expected `: stage(...)`", t.line, n)
			}
			st, err := p.l.eat(tokIdent)
			if err != nil {
				return nil, fmt.Errorf("line %d: cpu %d: expected a stage name", t.line, n)
			}
			if _, err := p.l.eat(tokLParen); err != nil {
				return nil, fmt.Errorf("line %d: cpu %d: %s needs an argument list", t.line, n, st.val)
			}
			pl := hir.SystemCPU{CPU: int(n), Stage: st.val, Line: t.line}
			if alias, ok := p.funcAliases[st.val]; ok {
				pl.Stage = alias
			}
			for !p.l.is(tokRParen) {
				if p.l.is(tokEOF) {
					return nil, fmt.Errorf("line %d: cpu %d: missing )", t.line, n)
				}
				if a := p.l.peek(); a.kind == tokIdent {
					if _, isChan := chans[a.val]; isChan {
						p.l.next()
						pl.Args = append(pl.Args, hir.SystemArg{Chan: a.val})
					} else {
						return nil, fmt.Errorf("line %d: cpu %d: %s is not a channel of system %s (stage arguments are channels and integer constants)", a.line, n, a.val, name.val)
					}
				} else {
					e, err := p.parseExpr()
					if err != nil {
						return nil, err
					}
					v, ok := constInt(e)
					if !ok {
						return nil, fmt.Errorf("line %d: cpu %d: stage arguments are channels and integer constants", t.line, n)
					}
					pl.Args = append(pl.Args, hir.SystemArg{Const: v})
				}
				if p.l.is(tokComma) {
					p.l.next()
				}
			}
			p.l.next() // )
			cpus[int(n)] = t.line
			sys.CPUs = append(sys.CPUs, pl)
		default:
			return nil, fmt.Errorf("line %d: system %s: expected `chan` or `cpu`, got %q", t.line, name.val, t.val)
		}
	}
	p.l.next() // }
	return sys, nil
}

func constInt(e hir.Expr) (int64, bool) {
	switch x := e.(type) {
	case *hir.IntLitExpr:
		return x.Val, true
	case *hir.UnaryExpr:
		if v, ok := constInt(x.X); ok && x.Op == "-" {
			return -v, true
		}
	case *hir.CastExpr:
		return constInt(x.X)
	}
	return 0, false
}

// endpointParams returns the endpoint parameters of f by name.
func endpointParams(f *hir.Func) map[string]*hir.Endpoint {
	var out map[string]*hir.Endpoint
	for _, prm := range f.Params {
		if prm.Endpoint != nil {
			if out == nil {
				out = map[string]*hir.Endpoint{}
			}
			out[prm.Name] = prm.Endpoint
		}
	}
	return out
}

// checkEndpoints enforces ADR 0060 §2 over the parsed module: an endpoint is
// used only as the receiver of an endpoint operation or as an argument to an
// endpoint parameter of a direct call (each endpoint at most once per call);
// never stored, returned, compared, captured, passed to an indirect call, an
// @extern, a generator or @asm; no recursion through functions that take
// endpoints.
func (p *parser) checkEndpoints(m *hir.Module) error {
	funcs := map[string]*hir.Func{}
	for _, f := range m.Funcs {
		funcs[f.Name] = f
	}
	line := func(ref *hir.VarRefExpr) string {
		if l, ok := p.ep.lines[ref]; ok {
			return fmt.Sprintf("line %d: ", l)
		}
		return ""
	}
	// Names starting with __md_ belong to the generated code (clones,
	// helpers, close flags, loop temporaries).
	reserved := func(kind, name string) error {
		if strings.HasPrefix(name, "__md_") {
			return fmt.Errorf("%s %s: names starting with __md_ are reserved for typed channels", kind, name)
		}
		return nil
	}
	for _, g := range m.Globals {
		if err := reserved("global", g.Name); err != nil {
			return err
		}
	}
	for _, f := range m.Funcs {
		if err := reserved("function", f.Name); err != nil {
			return err
		}
		for _, prm := range f.Params {
			if err := reserved("parameter", prm.Name); err != nil {
				return err
			}
		}
		if f.Body == nil {
			continue
		}
		var err error
		walkHIR(f.Body, func(n any) bool {
			if d, ok := n.(*hir.VarDeclStmt); ok && err == nil && !p.ep.temps[d] {
				err = reserved("local", d.Name)
			}
			return true
		})
		if err != nil {
			return err
		}
	}
	hasEndpoints := false
	for _, f := range m.Funcs {
		eps := endpointParams(f)
		if eps != nil {
			hasEndpoints = true
			if f.IsExtern || f.Body == nil {
				return fmt.Errorf("%s: an @extern function cannot take endpoints", f.Name)
			}
			if f.IsGen {
				return fmt.Errorf("%s: a generator cannot take endpoints", f.Name)
			}
		}
		if captured := p.ep.lambdas[f]; captured != nil && f.Body != nil {
			var err error
			walkHIR(f.Body, func(n any) bool {
				if vr, ok := n.(*hir.VarRefExpr); ok && captured[vr.Name] && err == nil {
					err = fmt.Errorf("%sendpoint %s is captured by a lambda; endpoints cannot be captured", line(vr), vr.Name)
				}
				if a, ok := n.(*hir.AddrOfExpr); ok && captured[a.Sym] && err == nil {
					err = fmt.Errorf("%s: endpoint %s is captured by a lambda; endpoints cannot be captured", f.Name, a.Sym)
				}
				return true
			})
			if err != nil {
				return err
			}
		}
		if f.Body == nil {
			continue
		}
		var err error
		fail := func(e error) {
			if err == nil {
				err = e
			}
		}
		locals := map[string]bool{}
		for _, prm := range f.Params {
			locals[prm.Name] = true
		}
		walkHIR(f.Body, func(n any) bool {
			switch x := n.(type) {
			case *hir.VarDeclStmt:
				locals[x.Name] = true
			case *hir.ForRangeStmt:
				locals[x.Var] = true
			case *hir.ForEachStmt:
				locals[x.Var] = true
			case *hir.GenForStmt:
				locals[x.Var] = true
			case *hir.TupleLetStmt:
				for _, n := range x.Names {
					locals[n] = true
				}
			}
			return true
		})
		var check func(n any) bool
		check = func(n any) bool {
			// A function that takes endpoints is only ever called directly:
			// as a value it could be called with anything.
			switch x := n.(type) {
			case *hir.VarRefExpr:
				if g := funcs[x.Name]; g != nil && endpointParams(g) != nil && !locals[x.Name] {
					fail(fmt.Errorf("%s: %s takes endpoints and cannot be used as a value (call it directly)", f.Name, x.Name))
				}
			case *hir.AddrOfExpr:
				if g := funcs[x.Sym]; g != nil && endpointParams(g) != nil && !locals[x.Sym] {
					fail(fmt.Errorf("%s: %s takes endpoints and cannot be used as a value (call it directly)", f.Name, x.Sym))
				}
			}
			switch x := n.(type) {
			case *hir.CallExpr:
				callee := funcs[x.Fn]
				seen := map[string]bool{}
				for i, a := range x.Args {
					vr, isRef := a.(*hir.VarRefExpr)
					var calleeEp *hir.Endpoint
					if callee != nil && !callee.IsExtern && i < len(callee.Params) {
						calleeEp = callee.Params[i].Endpoint
					}
					if isRef && eps[vr.Name] != nil {
						ep := eps[vr.Name]
						switch {
						case isEpIntrinsic(x.Fn) && i == 0:
						case calleeEp == nil:
							fail(fmt.Errorf("%s%s: endpoint %s is passed to %s, which does not take an endpoint there (endpoints go only to send/recv parameters of direct calls)", line(vr), f.Name, vr.Name, x.Fn))
						case calleeEp.Dir != ep.Dir:
							fail(fmt.Errorf("%s%s: %s is a %s endpoint; parameter %s of %s is %s", line(vr), f.Name, vr.Name, ep.Dir, callee.Params[i].Name, x.Fn, calleeEp.Dir))
						case !hir.SameElem(calleeEp.Elem, ep.Elem):
							fail(fmt.Errorf("%s%s: %s carries %s; parameter %s of %s carries %s", line(vr), f.Name, vr.Name, ep.Elem, callee.Params[i].Name, x.Fn, calleeEp.Elem))
						case seen[vr.Name]:
							fail(fmt.Errorf("%s%s: endpoint %s is passed twice to %s (one owner per endpoint)", line(vr), f.Name, vr.Name, x.Fn))
						}
						seen[vr.Name] = true
						continue
					}
					if calleeEp != nil {
						fail(fmt.Errorf("%s: argument %d of %s must be a %s endpoint", f.Name, i+1, x.Fn, calleeEp.Dir))
					}
					walkHIR(a, check)
				}
				if callee != nil && endpointParams(callee) != nil && len(x.Args) != len(callee.Params) {
					fail(fmt.Errorf("%s: %s takes %d arguments, got %d", f.Name, x.Fn, len(callee.Params), len(x.Args)))
				}
				return false
			}
			return checkEndpointUse(n, eps, f, line, fail)
		}
		walkHIR(f.Body, check)
		if err != nil {
			return err
		}
	}
	if !hasEndpoints {
		return nil
	}
	// No recursion through a function that takes endpoints.
	state := map[string]int{}
	var visit func(name string, path []string) error
	visit = func(name string, path []string) error {
		f := funcs[name]
		if f == nil || f.Body == nil {
			return nil
		}
		switch state[name] {
		case 1:
			for _, n := range append(path, name) {
				if endpointParams(funcs[n]) != nil {
					return fmt.Errorf("%s: recursion through %s, which takes endpoints (%s)", name, n, strings.Join(append(path, name), " -> "))
				}
			}
			return nil
		case 2:
			return nil
		}
		state[name] = 1
		var err error
		hir.WalkCalls(f.Body, func(c *hir.CallExpr) {
			if err == nil {
				err = visit(c.Fn, append(path, name))
			}
		})
		state[name] = 2
		return err
	}
	for _, f := range m.Funcs {
		if endpointParams(f) != nil {
			if err := visit(f.Name, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkEndpointUse refuses every use of an endpoint that is not an argument
// position checked by the caller.
func checkEndpointUse(n any, eps map[string]*hir.Endpoint, f *hir.Func, line func(*hir.VarRefExpr) string, fail func(error)) bool {
	switch x := n.(type) {
	case *hir.VarRefExpr:
		if eps[x.Name] != nil {
			fail(fmt.Errorf("%s%s: endpoint %s is used as a value; endpoints are not stored, returned, compared or computed with", line(x), f.Name, x.Name))
		}
	case *hir.AddrOfExpr:
		if eps[x.Sym] != nil {
			fail(fmt.Errorf("%s: the address of endpoint %s is taken", f.Name, x.Sym))
		}
	case *hir.VarDeclStmt:
		if eps[x.Name] != nil {
			fail(fmt.Errorf("%s: a local named %s shadows an endpoint", f.Name, x.Name))
		}
	case *hir.AsmStmt:
		for _, op := range append(append([]hir.AsmOperand{}, x.Ins...), x.Outs...) {
			if eps[op.Name] != nil {
				fail(fmt.Errorf("%s: endpoint %s is passed to @asm", f.Name, op.Name))
			}
		}
	}
	return true
}

var (
	hirExprType = reflect.TypeOf((*hir.Expr)(nil)).Elem()
	hirStmtType = reflect.TypeOf((*hir.Stmt)(nil)).Elem()
	mir2TyType  = reflect.TypeOf((*mir2.Ty)(nil)).Elem()
)

// walkHIR visits every HIR node reachable from root (statements, blocks,
// expressions), parents first; visit returns false to skip a node's children.
func walkHIR(root any, visit func(any) bool) {
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		if (v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer) && v.IsNil() {
			return
		}
		if v.Type().Implements(mir2TyType) && !v.Type().Implements(hirExprType) && !v.Type().Implements(hirStmtType) {
			return // types are not walked (and may be cyclic)
		}
		switch v.Kind() {
		case reflect.Interface:
			if !v.IsNil() {
				walk(v.Elem())
			}
		case reflect.Pointer:
			if v.IsNil() {
				return
			}
			if v.Type().Implements(hirExprType) || v.Type().Implements(hirStmtType) {
				if !visit(v.Interface()) {
					return
				}
			}
			if v.Elem().Kind() == reflect.Struct {
				walk(v.Elem())
			}
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if v.Type().Field(i).IsExported() {
					walk(v.Field(i))
				}
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < v.Len(); i++ {
				walk(v.Index(i))
			}
		}
	}
	walk(reflect.ValueOf(root))
}
