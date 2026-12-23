package hir

import (
	"fmt"

	"github.com/minz/minzc/pkg/mir2"
)

// SliceLoop describes a function rewritten by SliceLoopFunc.
type SliceLoop struct {
	// K is the most iterations of the source loop one call runs: the
	// literal trip count of the inner loop, kept equal to it by SetSliceK.
	// The frontend's value, Trips, runs the whole loop in one call; the
	// pipeline chooses the real one before lowering.
	K int64
	// Start and End are the source loop's constant bounds; Trips = End-Start.
	Start, End, Trips int64
	// Cursor is the static global holding the next iteration's index.
	Cursor string
}

// SliceLoopFunc checks that f has the shape @slices accepts and rewrites it
// in place into a function returning bool that runs at most K iterations per
// call (initially K = all of them). It returns the cursor global to add to
// the module. f must have no parameters and no result, and its body must be
// exactly one `for v in A..B` loop with constant bounds A < B over u8 or u16
// whose body has no return, no break or continue of that loop, no goto,
// does not assign or redeclare v, and declares no local whose storage could
// carry a value from one iteration to the next.
//
// The rewritten body is
//
//	var v: T = cursor
//	for step in 0..K { if v < B { body; v = v + 1 } }
//	if v == B { cursor = A; return true }
//	cursor = v
//	return false
//
// The inner loop has a constant trip count and no early exit, so the cost
// report proves it; the guard makes the last call of a pass run only the
// iterations left.
func SliceLoopFunc(f *Func, cursor string) (mir2.Global, error) {
	if len(f.Params) != 0 || len(f.RetTys) != 0 || f.RetTy != nil && f.RetTy != mir2.TyVoid || f.IsGen || f.IsExtern {
		return mir2.Global{}, fmt.Errorf("@slices needs a function with no parameters and no result")
	}
	if f.Body == nil || len(f.Body.Body) != 1 {
		return mir2.Global{}, fmt.Errorf("@slices needs a body that is exactly one `for i in A..B` loop")
	}
	loop, ok := f.Body.Body[0].(*ForRangeStmt)
	if !ok {
		return mir2.Global{}, fmt.Errorf("@slices needs a body that is exactly one `for i in A..B` loop")
	}
	ty := RangeType(loop.Start, loop.End)
	if ty != mir2.TyU8 && ty != mir2.TyU16 {
		return mir2.Global{}, fmt.Errorf("@slices needs a u8 or u16 loop variable (got %s)", ty)
	}
	start, okA := sliceConstant(loop.Start)
	end, okB := sliceConstant(loop.End)
	if !okA || !okB {
		return mir2.Global{}, fmt.Errorf("@slices needs constant loop bounds")
	}
	if start < 0 || end > int64(1)<<ty.Width()-1 {
		return mir2.Global{}, fmt.Errorf("@slices: loop bounds %d..%d do not fit %s", start, end, ty)
	}
	if end <= start {
		return mir2.Global{}, fmt.Errorf("@slices: loop %d..%d runs no iterations", start, end)
	}
	if err := checkSliceBody(loop.Body, loop.Var); err != nil {
		return mir2.Global{}, err
	}

	v := loop.Var
	ref := func(name string) *VarRefExpr { return &VarRefExpr{Name: name, Ty: ty} }
	lit := func(n int64) *IntLitExpr { return &IntLitExpr{Val: n, Ty: ty} }
	k := lit(end - start)
	guarded := append(append([]Stmt(nil), loop.Body.Body...),
		&AssignStmt{Target: ref(v), Val: &BinExpr{Op: "+", L: ref(v), R: lit(1), Ty: ty}})
	f.Body = &Block{Body: []Stmt{
		&VarDeclStmt{Name: v, Ty: ty, Init: ref(cursor)},
		&ForRangeStmt{Var: sliceStep, Start: lit(0), End: k, Body: &Block{Body: []Stmt{
			&IfStmt{Cond: &BinExpr{Op: "<", L: ref(v), R: lit(end), Ty: mir2.TyBool}, Then: &Block{Body: guarded}},
		}}},
		&IfStmt{Cond: &BinExpr{Op: "==", L: ref(v), R: lit(end), Ty: mir2.TyBool}, Then: &Block{Body: []Stmt{
			&AssignStmt{Target: ref(cursor), Val: lit(start)},
			&ReturnStmt{Val: &BoolLitExpr{Val: true}},
		}}},
		&AssignStmt{Target: ref(cursor), Val: ref(v)},
		&ReturnStmt{Val: &BoolLitExpr{Val: false}},
	}}
	f.RetTy = mir2.TyBool
	if f.Budget != nil {
		f.Budget.Slices = &SliceLoop{K: end - start, Start: start, End: end, Trips: end - start, Cursor: cursor}
	}
	init := make([]byte, ty.Width()/8)
	for i := range init {
		init[i] = byte(start >> (8 * i))
	}
	return mir2.Global{Name: cursor, Ty: ty, Init: init}, nil
}

func sliceConstant(e Expr) (int64, bool) {
	for {
		c, ok := e.(*CastExpr)
		if !ok {
			break
		}
		e = c.X
	}
	lit, ok := e.(*IntLitExpr)
	if !ok {
		return 0, false
	}
	return lit.Val, true
}

// checkSliceBody refuses transfers out of the sliced loop, writes of its
// variable and locals that could carry a value between iterations.
func checkSliceBody(body *Block, v string) error {
	var err error
	fail := func(format string, args ...any) {
		if err == nil {
			err = fmt.Errorf(format, args...)
		}
	}
	addressed := map[string]bool{}
	var walk func(b *Block, nested bool)
	walkStmt := func(s Stmt, nested bool) {
		visitStmtExprs(s, func(e Expr) {
			if a, ok := e.(*AddrOfExpr); ok {
				if a.Sym != "" {
					addressed[a.Sym] = true
				}
				if r, ok := a.X.(*VarRefExpr); ok {
					addressed[r.Name] = true
				}
			}
		})
		switch st := s.(type) {
		case *Block:
			walk(st, nested)
		case *ReturnStmt:
			fail("@slices: the loop body must not return")
		case *BreakStmt:
			if !nested {
				fail("@slices: the loop body must not break out of the loop")
			}
		case *ContinueStmt:
			if !nested {
				fail("@slices: the loop body must not use continue")
			}
		case *GotoStmt, *LabelStmt:
			fail("@slices: the loop body must not use goto or labels")
		case *YieldStmt:
			fail("@slices: the loop body must not yield")
		case *AssignStmt:
			if r, ok := st.Target.(*VarRefExpr); ok && r.Name == v {
				fail("@slices: the loop body assigns the loop variable %s", v)
			}
		case *TupleLetStmt:
			for _, n := range st.Names {
				if n == v {
					fail("@slices: the loop body assigns the loop variable %s", v)
				}
			}
		case *VarDeclStmt:
			if st.Name == v {
				fail("@slices: the loop body redeclares the loop variable %s", v)
			}
		case *IfStmt:
			walk(st.Then, nested)
			walk(st.Else, nested)
		case *WhileStmt:
			walk(st.Body, true)
		case *ForRangeStmt:
			if st.Var == v {
				fail("@slices: the loop body redeclares the loop variable %s", v)
			}
			walk(st.Body, true)
		case *ForEachStmt:
			if st.Var == v {
				fail("@slices: the loop body redeclares the loop variable %s", v)
			}
			walk(st.Body, true)
		case *GenForStmt:
			if st.Var == v {
				fail("@slices: the loop body redeclares the loop variable %s", v)
			}
			walk(st.Body, true)
		case *SwitchStmt:
			for _, c := range st.Cases {
				walk(c.Body, nested)
			}
			walk(st.Default, nested)
		}
	}
	walk = func(b *Block, nested bool) {
		if b == nil {
			return
		}
		for _, s := range b.Body {
			walkStmt(s, nested)
		}
	}
	walk(body, false)
	if err != nil {
		return err
	}
	// A declaration whose storage survives the iteration without being
	// rewritten carries a value: static arrays (initialised once, at load),
	// aggregates without an initialiser, and addressable or volatile scalars
	// without one. Scalars without an initialiser start at zero each time.
	var carried string
	var decls func(b *Block)
	decls = func(b *Block) {
		if b == nil {
			return
		}
		for _, s := range b.Body {
			switch st := s.(type) {
			case *VarDeclStmt:
				if carried != "" || st.At != nil {
					continue
				}
				_, array := mir2.BaseOf(st.Ty).(*mir2.ArrayTy)
				_, aggregate := mir2.BaseOf(st.Ty).(*mir2.StructTy)
				switch {
				case st.ArrayLen > 0:
					carried = st.Name
				case (array || aggregate) && st.Init == nil:
					carried = st.Name
				case !array && !aggregate && st.Init == nil && (st.Volatile || addressed[st.Name]):
					carried = st.Name
				}
			case *Block:
				decls(st)
			case *IfStmt:
				decls(st.Then)
				decls(st.Else)
			case *WhileStmt:
				decls(st.Body)
			case *ForRangeStmt:
				decls(st.Body)
			case *ForEachStmt:
				decls(st.Body)
			case *GenForStmt:
				decls(st.Body)
			case *SwitchStmt:
				for _, c := range st.Cases {
					decls(c.Body)
				}
				decls(st.Default)
			}
		}
	}
	decls(body)
	if carried != "" {
		return fmt.Errorf("@slices: local %s may carry a value from one iteration to the next; make it a global", carried)
	}
	return nil
}

const sliceStep = "__slice_step"

// SetSliceK sets the iterations per call of a function rewritten by
// SliceLoopFunc, in its body and in f.Budget.Slices. It must run before
// any pass rewrites the body.
func SetSliceK(f *Func, k int64) error {
	sl := f.Budget.Slices
	if k < 1 || k > sl.Trips {
		return fmt.Errorf("@slices: %s: %d iterations per call is outside 1..%d", f.Name, k, sl.Trips)
	}
	if f.Body != nil {
		// The step loop follows the cursor load (and, for @slices(exact N),
		// the exact-function marker before it).
		for _, st := range f.Body.Body {
			if loop, ok := st.(*ForRangeStmt); ok && loop.Var == sliceStep {
				if lit, ok := loop.End.(*IntLitExpr); ok {
					lit.Val = k
					sl.K = k
					return nil
				}
			}
		}
	}
	return fmt.Errorf("@slices: %s: the sliced body was changed before its count was set", f.Name)
}

// WalkCalls calls visit for every direct call expression in b, nested
// blocks included.
func WalkCalls(b *Block, visit func(*CallExpr)) {
	walkGraceBlocks(b, "", func(_ string, blk *Block) {
		for _, s := range blk.Body {
			visitStmtExprs(s, func(e Expr) {
				if c, ok := e.(*CallExpr); ok {
					visit(c)
				}
			})
			if g, ok := s.(*GenForStmt); ok {
				for _, a := range g.Args {
					walkExpr(a, func(e Expr) {
						if c, ok := e.(*CallExpr); ok {
							visit(c)
						}
					})
				}
				WalkCalls(g.Body, visit)
			}
		}
	})
}
