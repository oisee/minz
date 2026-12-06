package hir

import "github.com/minz/minzc/pkg/mir2"

// CountedLoopPolicy chooses profitability policy, independently of legality.
type CountedLoopPolicy uint8

const (
	CountedDefault CountedLoopPolicy = iota
	CountedOrdinary
	CountedPermit
)

func (l *lowerer) recordStaticLoop(header string, fact mir2.StaticLoop) {
	if l.mf.StaticLoops == nil {
		l.mf.StaticLoops = map[string]mir2.StaticLoop{}
	}
	l.mf.StaticLoops[header] = fact
}

// staticLoopFact proves only a constant, unsigned, non-wrapping +1 recurrence.
// Early transfers, shadowing, additional writes and aliasing refuse the proof.
// A refused fact remains an unknown-trip loop; it never changes lowering.
func (l *lowerer) staticLoopFact(st *WhileStmt) mir2.StaticLoop {
	fact := mir2.StaticLoop{ID: l.loopCostIndex, Condition: dumpExpr(st.Cond), Trips: -1}
	l.loopCostIndex++
	cmp, ok := st.Cond.(*BinExpr)
	if !ok || cmp.Op != "<" && cmp.Op != "!=" || len(st.Body.Body) == 0 {
		return fact
	}
	iv, ok := countedValue(cmp.L).(*VarRefExpr)
	if !ok || iv.Volatile || l.localCells[iv.Name] || l.addressTaken[iv.Name] || iv.Ty != mir2.TyU8 && iv.Ty != mir2.TyU16 {
		return fact
	}
	if !l.countedRegHasType(l.env[iv.Name], iv.Ty) {
		return fact
	}
	lo, known := l.countedEndpointConstant(l.env[iv.Name])
	if !known {
		return fact
	}
	var hi int64
	switch b := countedValue(cmp.R).(type) {
	case *IntLitExpr:
		if !mir2.IsInt(b.Ty) {
			return fact
		}
		bits := b.Ty.Width()
		if mir2.IsSigned(b.Ty) {
			bits--
		}
		if b.Val < 0 || bits < 32 && b.Val >= int64(1)<<bits {
			return fact
		}
		hi = b.Val
	case *VarRefExpr:
		if b.Ty != iv.Ty || b.Volatile || l.localCells[b.Name] || l.addressTaken[b.Name] {
			return fact
		}
		hi, known = l.countedEndpointConstant(l.env[b.Name])
	default:
		return fact
	}
	if !known || hi < lo || hi >= int64(1)<<iv.Ty.Width() {
		return fact
	}
	n := len(st.Body.Body)
	step, ok := st.Body.Body[n-1].(*AssignStmt)
	if !ok {
		return fact
	}
	target, ok := step.Target.(*VarRefExpr)
	if !ok || target.Name != iv.Name || target.Ty != iv.Ty || target.Volatile {
		return fact
	}
	value := step.Val
	if c, ok := value.(*CastExpr); ok && c.Ty == iv.Ty {
		value = c.X
	}
	add, ok := value.(*BinExpr)
	if !ok || add.Op != "+" || !mir2.IsInt(add.Ty) || add.Ty.Width() < iv.Ty.Width() {
		return fact
	}
	one, ok := add.R.(*IntLitExpr)
	if !ok || one.Val != 1 {
		return fact
	}
	src, ok := countedValue(add.L).(*VarRefExpr)
	if !ok || src.Ty != iv.Ty {
		return fact
	}
	if src.Name != iv.Name {
		if n < 2 {
			return fact
		}
		d, ok := st.Body.Body[n-2].(*VarDeclStmt)
		if !ok || d.Name != src.Name || d.Ty != iv.Ty || d.Volatile {
			return fact
		}
		v, ok := d.Init.(*VarRefExpr)
		if !ok || v.Name != iv.Name {
			return fact
		}
		n--
	}
	body := &Block{Body: st.Body.Body[:n-1]}
	// The lowerer's scan also sees captures assigned inside iterator lambdas.
	muts := l.scanMutations(body, l.env)
	if muts[iv.Name] {
		return fact
	}
	if b, ok := countedValue(cmp.R).(*VarRefExpr); ok && muts[b.Name] {
		return fact
	}
	safe, calls := true, false
	walkGraceBlocks(body, "", func(_ string, b *Block) {
		for _, s := range b.Body {
			switch s.(type) {
			case *BreakStmt, *ContinueStmt, *ReturnStmt, *GotoStmt, *LabelStmt:
				safe = false
			}
			if d, ok := s.(*VarDeclStmt); ok && d.Name == iv.Name {
				safe = false
			}
			visitStmtExprs(s, func(e Expr) {
				switch e := e.(type) {
				case *CallExpr:
					if l.plainCall(e) {
						calls = true
					} else {
						safe = false
					}
				case *CallIndirectExpr, *LetInExpr, *GenNextExpr, *GenMakeExpr:
					safe = false
				}
			})
		}
	})
	switch {
	case safe && !calls:
		fact.Trips = hi - lo
	case safe:
		// Calls stay refused for Trips, which drives lowering and the
		// variant search; the cost report alone reads CallTrips.
		fact.CallProof, fact.CallTrips = true, hi-lo
	}
	return fact
}

// plainCall reports whether call is a direct call of a top-level function
// that cannot write the caller's locals: the callee is a function of the
// module with no captures, the name is not a local or an alias, the call is
// not a chain method, and no argument names a function (a callback could
// write its captures). Such a callee cannot change an induction variable
// that is neither address-taken nor a cell.
func (l *lowerer) plainCall(call *CallExpr) bool {
	if call.Method || l.hirFuncs == nil {
		return false
	}
	if _, local := l.env[call.Fn]; local {
		return false
	}
	if _, alias := l.fnAliases[call.Fn]; alias {
		return false
	}
	fn := l.hirFuncs[call.Fn]
	if fn == nil || len(fn.Captures) > 0 {
		return false
	}
	for _, arg := range call.Args {
		ok := true
		walkExpr(arg, func(x Expr) {
			switch x := x.(type) {
			case *VarRefExpr:
				if l.resolveFunc(x) != "" || l.hirFuncs[x.Name] != nil {
					ok = false
				}
			case *AddrOfExpr:
				if l.resolveFunc(x) != "" {
					ok = false
				}
			}
		})
		if !ok {
			return false
		}
	}
	return true
}
