package hir

import (
	"fmt"
	"strings"
)

// Unrolling for woven exact regions (docs/Exact_Time.md, ADR 0061 stage 2a).
//
// The weaver reorders straight code only. A `for i in A..B` with literal
// bounds inside a region that holds @at statements is therefore copied
// B - A times, with the loop variable replaced by its value in each copy.
// Declarations inside the body get a fresh name per copy.

// MaxExactUnroll caps the trip count of a loop unrolled for the weaver.
const MaxExactUnroll = 64

// UnrollConstantRanges unrolls, in b and the blocks nested in it, every
// ForRangeStmt with integer literal bounds, innermost first. keep reports
// statements to leave alone (with everything inside them): nested @exact(N)
// loops. A loop whose body cannot be copied (break, continue, an assignment
// to the loop variable, a label, @at or @mark inside, more than
// MaxExactUnroll turns) stays a loop; unrolled reports how many were
// unrolled.
func UnrollConstantRanges(b *Block, keep func(Stmt) bool) (unrolled int) {
	if b == nil {
		return 0
	}
	var out []Stmt
	for _, s := range b.Body {
		if keep != nil && keep(s) {
			out = append(out, s)
			continue
		}
		for _, child := range stmtBlocks(s) {
			unrolled += UnrollConstantRanges(child, keep)
		}
		if f, ok := s.(*ForRangeStmt); ok {
			if copies, ok := unrollRange(f, unrolled); ok {
				out = append(out, copies)
				unrolled++
				continue
			}
		}
		out = append(out, s)
	}
	b.Body = out
	return unrolled
}

// stmtBlocks lists the blocks directly inside s.
func stmtBlocks(s Stmt) []*Block {
	switch x := s.(type) {
	case *Block:
		return []*Block{x}
	case *IfStmt:
		if x.Else != nil {
			return []*Block{x.Then, x.Else}
		}
		return []*Block{x.Then}
	case *WhileStmt:
		return []*Block{x.Body}
	case *ForRangeStmt:
		return []*Block{x.Body}
	case *ForEachStmt:
		return []*Block{x.Body}
	}
	return nil
}

func intLit(e Expr) (int64, bool) {
	switch x := e.(type) {
	case *IntLitExpr:
		return x.Val, true
	}
	return 0, false
}

// unrollRange returns the copies of f's body, or false when f stays a loop.
func unrollRange(f *ForRangeStmt, serial int) (*Block, bool) {
	lo, ok1 := intLit(f.Start)
	hi, ok2 := intLit(f.End)
	if !ok1 || !ok2 || hi < lo || hi-lo > MaxExactUnroll || !copyable(f.Body, f.Var) {
		return nil, false
	}
	ty := RangeType(f.Start, f.End)
	var copies []Stmt
	for v := lo; v < hi; v++ {
		body := fusionClone(f.Body)
		names := map[string]string{}
		fusionWalk(body, func(s Stmt) {
			if d, ok := s.(*VarDeclStmt); ok {
				names[d.Name] = fmt.Sprintf("%s__u%d_%d", d.Name, serial, v-lo)
			}
		})
		val := v
		mapBlockExprs(body, func(e Expr) Expr {
			if r, ok := e.(*VarRefExpr); ok {
				if r.Name == f.Var {
					t := r.Ty
					if t == nil {
						t = ty
					}
					return &IntLitExpr{Val: val, Ty: t}
				}
				if n, ok := names[r.Name]; ok {
					r.Name = n
				}
			}
			return e
		})
		fusionWalk(body, func(s Stmt) {
			switch x := s.(type) {
			case *VarDeclStmt:
				if n, ok := names[x.Name]; ok {
					x.Name = n
				}
			case *AsmStmt:
				for i := range x.Ins {
					if n, ok := names[x.Ins[i].Name]; ok {
						x.Ins[i].Name = n
					}
				}
				for i := range x.Outs {
					if n, ok := names[x.Outs[i].Name]; ok {
						x.Outs[i].Name = n
					}
				}
			}
		})
		copies = append(copies, body)
	}
	return &Block{Body: copies}, true
}

// copyable reports whether body can be copied once per turn of a loop over
// v: no break or continue of this loop, no write to v, no label, no
// generator or nested declaration of v, and no @at or @mark (they name one
// point of the program).
func copyable(body *Block, v string) bool {
	ok := true
	var visit func(b *Block, depth int)
	visit = func(b *Block, depth int) {
		for _, s := range b.Body {
			switch x := s.(type) {
			case *BreakStmt, *ContinueStmt:
				if depth == 0 {
					ok = false
				}
			case *LabelStmt, *GotoStmt, *YieldStmt, *GenForStmt, *ReturnStmt, *SwitchStmt:
				ok = false
			case *VarDeclStmt:
				if x.Name == v {
					ok = false
				}
			case *AssignStmt:
				if r, isVar := x.Target.(*VarRefExpr); isVar && r.Name == v {
					ok = false
				}
			case *AsmStmt:
				if strings.HasPrefix(x.Code, "; @at ") || strings.HasPrefix(x.Code, ".mark_") || strings.HasPrefix(x.Code, "; @exact-iter") {
					ok = false
				}
			case *ForRangeStmt:
				if x.Var == v {
					ok = false
				}
			case *TupleLetStmt:
				for _, n := range x.Names {
					if n == v {
						ok = false
					}
				}
			}
			inner := depth
			switch s.(type) {
			case *WhileStmt, *ForRangeStmt, *ForEachStmt:
				inner++
			}
			for _, c := range stmtBlocks(s) {
				visit(c, inner)
			}
		}
	}
	visit(body, 0)
	return ok
}
