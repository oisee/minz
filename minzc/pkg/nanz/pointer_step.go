package nanz

// Typed pointer steps (ADR 0055).
//
// For a pointer p: ^T, p[i] scales i by sizeof(T), but the language has
// always lowered p + n as n *bytes*. The two disagree as soon as T is wider
// than a byte, and nothing in the source said which unit a step used. Nanz
// therefore refuses bare p + n, n + p and p - n when sizeof(T) > 1 and names
// the unit in four built-in pointer methods instead:
//
//	p.next()    one element forward   (p + sizeof(T) bytes)
//	p.prev()    one element back      (p - sizeof(T) bytes)
//	p.step(n)   n elements, n signed or unsigned
//	p.bytes(n)  n bytes; the result keeps p's pointer type
//
// Each lowers to the single pointer add it stands for (a hir.BinExpr "+"
// typed as the pointer), the same node p + n produced before, so the add goes
// through the ordinary pointer-add lowering (on eZ80 ADL: lowerADLPointerArith,
// a ptr_add with an explicit offset sign). The refusal lives here in the Nanz
// parser only: other frontends that build hir.BinExpr pointer adds keep their
// own meaning (C scales in its own frontend).

import (
	"fmt"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
)

// pointerStepMethods are the built-in pointer methods. A pointer receiver
// always selects the built-in; a user function of the same name whose first
// parameter is a pointer is refused at its declaration (see
// checkPointerMethodName), so a call can never silently mean either.
var pointerStepMethods = map[string]bool{"next": true, "prev": true, "step": true, "bytes": true}

// pointee returns the pointed-to type of e as the Nanz frontend knows it, or
// nil when e is not a pointer. ^Struct pointers keep TyPtr as their HIR type
// and carry the struct in varPtrElem (variables) or ptrStructOf (results of
// a pointer step on such a variable).
func (p *parser) pointee(e hir.Expr) mir2.Ty {
	if vr, ok := e.(*hir.VarRefExpr); ok {
		if st := p.varPtrElem[vr.Name]; st != nil {
			return st
		}
	}
	if st := p.ptrStructOf[e]; st != nil {
		return st
	}
	ty := p.exprTy(e)
	if ty == nil || !mir2.IsPointer(ty) {
		return nil
	}
	return mir2.PointerElem(ty)
}

func pointeeSize(elem mir2.Ty) int {
	size := mir2.ByteWidth(elem)
	if size == 0 {
		size = 1
	}
	return size
}

// pointerTypeName spells the pointer type for diagnostics.
func pointerTypeName(elem mir2.Ty) string {
	if st, ok := elem.(*mir2.StructTy); ok {
		return "^" + st.Name
	}
	if mir2.IsPointer(elem) {
		return "^" + pointerTypeName(mir2.PointerElem(elem))
	}
	return "^" + elem.String()
}

// checkPointerArith refuses a bare pointer ± integer whose pointee is wider
// than a byte. Pointer - pointer (a difference) is unchanged.
func (p *parser) checkPointerArith(op string, lhs, rhs hir.Expr, at token) error {
	if op != "+" && op != "-" {
		return nil
	}
	lp, rp := p.pointee(lhs), p.pointee(rhs)
	if lp != nil && rp != nil {
		return nil
	}
	elem := lp
	if elem == nil && op == "+" {
		elem = rp
	}
	if elem == nil || pointeeSize(elem) <= 1 {
		return nil
	}
	return fmt.Errorf("%s: pointer arithmetic on %s is ambiguous: write p.step(n) for n elements, p.bytes(n) for n bytes, or index p[n]",
		p.posOf(at), pointerTypeName(elem))
}

// pointerStep builds the pointer add for a built-in pointer method call
// base.name(args...). ok is false when base is not a pointer or name is not
// a pointer method; the caller then continues with ordinary method lookup.
func (p *parser) pointerStep(base hir.Expr, name string, args []hir.Expr, at token) (hir.Expr, bool, error) {
	if !pointerStepMethods[name] {
		return nil, false, nil
	}
	elem := p.pointee(base)
	if elem == nil {
		return nil, false, nil
	}
	want := 1
	if name == "next" || name == "prev" {
		want = 0
	}
	if len(args) != want {
		return nil, true, fmt.Errorf("%s: pointer method %s takes %d argument(s), got %d", p.posOf(at), name, want, len(args))
	}
	ptrTy := p.exprTy(base)
	size := int64(pointeeSize(elem))
	var offset hir.Expr
	switch name {
	case "next":
		offset = &hir.IntLitExpr{Val: size, Ty: hir.DefaultLiteralType(size)}
	case "prev":
		offset = &hir.IntLitExpr{Val: -size, Ty: hir.DefaultLiteralType(-size)}
	case "bytes":
		n := args[0]
		if !mir2.IsInt(p.exprTy(n)) {
			return nil, true, fmt.Errorf("%s: %s.bytes(n) needs an integer byte count, got %s", p.posOf(at), pointerTypeName(elem), p.exprTy(n))
		}
		offset = n
	case "step":
		n := args[0]
		nTy := p.exprTy(n)
		if !mir2.IsInt(nTy) {
			return nil, true, fmt.Errorf("%s: %s.step(n) needs an integer element count, got %s", p.posOf(at), pointerTypeName(elem), nTy)
		}
		if lit, isLit := n.(*hir.IntLitExpr); isLit {
			v := lit.Val * size
			offset = &hir.IntLitExpr{Val: v, Ty: hir.DefaultLiteralType(v)}
			break
		}
		// An element count is an address offset: widen it to 16 bits with
		// its own signedness before scaling, so a negative i8 count stays
		// negative and a u8 count cannot wrap at 256 bytes.
		if nTy.Width() < 16 {
			wide := mir2.Ty(mir2.TyU16)
			if mir2.IsSigned(nTy) {
				wide = mir2.TyI16
			}
			n = &hir.CastExpr{X: n, Ty: wide}
			nTy = wide
		}
		offset = n
		if size > 1 {
			offset = &hir.BinExpr{Op: "*", L: n, R: &hir.IntLitExpr{Val: size, Ty: nTy}, Ty: nTy}
		}
	}
	result := &hir.BinExpr{Op: "+", L: base, R: offset, Ty: ptrTy}
	if st, isStruct := elem.(*mir2.StructTy); isStruct {
		if p.ptrStructOf == nil {
			p.ptrStructOf = map[hir.Expr]*mir2.StructTy{}
		}
		p.ptrStructOf[result] = st
	}
	return result, true, nil
}

// checkPointerMethodName refuses a function declaration that would compete
// with a built-in pointer method for a pointer receiver.
func (p *parser) checkPointerMethodName(name string, params []hir.Param, paramPtrStruct bool, at token) error {
	if !pointerStepMethods[name] || len(params) == 0 {
		return nil
	}
	if !paramPtrStruct && (params[0].Ty == nil || !mir2.IsPointer(params[0].Ty)) {
		return nil
	}
	return fmt.Errorf("%s: %s is a built-in pointer method (p.next(), p.prev(), p.step(n), p.bytes(n)); a function named %s cannot take a pointer as its first parameter",
		p.posOf(at), name, name)
}
