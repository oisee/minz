package nanz

import (
	"fmt"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
)

// Static initializers (global, const and the static storage behind a local
// array literal) are evaluated at compile time to exactly the value the same
// expression has at run time, or rejected with the initializer's position.
// They are never silently zeroed and array elements are never dropped.
//
// Accepted values:
//   - integer constant expressions: literals (including negative ones and
//     enum constants), bool literals, casts, unary - ~ !, binary arithmetic,
//     bitwise, shift and comparison operators, and references to `const`
//     scalars. They are evaluated by lowering `return <expr>` through HIR and
//     running it on the MIR2 VM, so the typing and wrapping rules are the ones
//     run-time code has (e.g. `200 + 100` is u8 arithmetic in Nanz, as in a
//     `let`).
//   - addresses: &global, &global[const], &global.field, a function address,
//     and those plus or minus an integer constant (byte offset, as run-time
//     pointer arithmetic), optionally cast to a pointer or a 16-bit integer.
//     They become symbolic relocations (mir2.GlobalRelocation), the mechanism
//     the C frontend uses for pointers to globals.
//   - struct literals whose fields are any of the above, and nested arrays.

// staticInit is the byte image and relocations of one initializer value.
type staticInit struct {
	data   []byte
	relocs []mir2.GlobalRelocation
}

// posOf renders a token position as file:line:col.
func (p *parser) posOf(t token) string {
	lineStart := t.start
	for lineStart > 0 && lineStart <= len(p.l.src) && p.l.src[lineStart-1] != '\n' {
		lineStart--
	}
	return fmt.Sprintf("%s:%d:%d", p.name, t.line, t.start-lineStart+1)
}

func (p *parser) initErr(at token, format string, args ...any) error {
	what := p.staticInitWhat
	if what == "" {
		what = "global initializer"
	}
	return fmt.Errorf("%s: %s: %s", p.posOf(at), what, fmt.Sprintf(format, args...))
}

// staticValue evaluates one initializer expression for storage of type ty.
func (p *parser) staticValue(e hir.Expr, ty mir2.Ty, at token) (staticInit, error) {
	width := mir2.ByteWidth(ty)
	if lit, ok := e.(*hir.StructLitExpr); ok {
		st, ok := ty.(*mir2.StructTy)
		if !ok || st.Name != lit.St.Name {
			return staticInit{}, p.initErr(at, "struct %s incompatible with %s", lit.St.Name, ty)
		}
		out := staticInit{data: make([]byte, width)}
		for _, value := range lit.Fields {
			index := -1
			for i, field := range st.Fields {
				if field.Name == value.Name {
					index = i
					break
				}
			}
			if index < 0 {
				return staticInit{}, p.initErr(at, "unknown field %s", value.Name)
			}
			field, err := p.staticValue(value.Val, st.Fields[index].Ty, at)
			if err != nil {
				return staticInit{}, err
			}
			off := st.ByteOffset(index)
			copy(out.data[off:], field.data)
			for _, r := range field.relocs {
				r.Offset += off
				out.relocs = append(out.relocs, r)
			}
		}
		return out, nil
	}
	if _, ok := ty.(*mir2.StructTy); ok {
		return staticInit{}, p.initErr(at, "%s requires a struct literal", ty)
	}
	if _, ok := ty.(*mir2.ArrayTy); ok {
		return staticInit{}, p.initErr(at, "%s requires an array initializer [...]", ty)
	}
	if sym, addend, ok, err := p.staticAddress(e, at); err != nil {
		return staticInit{}, err
	} else if ok {
		// A relocation fills one pointer-sized slot: 2 bytes, 3 under the
		// 24-bit (ADL) pointer ABI (R01).
		slot := 2
		if p.opts.PointerBits == 24 {
			slot = 3
		}
		if width != slot {
			return staticInit{}, p.initErr(at, "address of %s needs a %d-bit slot, %s is %d bytes", sym, 8*slot, ty, width)
		}
		return staticInit{data: make([]byte, slot), relocs: []mir2.GlobalRelocation{{Symbol: sym, Addend: addend}}}, nil
	}
	if width < 1 || width > 4 {
		return staticInit{}, p.initErr(at, "unsupported initializer type %s", ty)
	}
	value, err := p.staticInt(e, ty, at)
	if err != nil {
		return staticInit{}, err
	}
	data := make([]byte, width)
	for i := range data {
		data[i] = byte(value >> uint(8*i))
	}
	return staticInit{data: data}, nil
}

// staticAddress recognises a symbolic address initializer.
func (p *parser) staticAddress(e hir.Expr, at token) (string, int64, bool, error) {
	switch x := e.(type) {
	case *hir.CastExpr:
		if mir2.IsPointer(x.Ty) || mir2.IsInt(x.Ty) && mir2.ByteWidth(x.Ty) == 2 {
			return p.staticAddress(x.X, at)
		}
		if sym, _, ok, _ := p.staticAddress(x.X, at); ok {
			return "", 0, false, p.initErr(at, "address of %s cast to %s does not fit 16 bits", sym, x.Ty)
		}
	case *hir.AddrOfExpr:
		if x.X == nil {
			if !p.staticSymbol(x.Sym) {
				return "", 0, false, p.initErr(at, "&%s is not the address of a global or function", x.Sym)
			}
			return x.Sym, 0, true, nil
		}
		return p.staticLvalueAddress(x.X, at)
	case *hir.BinExpr:
		if x.Op != "+" && x.Op != "-" {
			break
		}
		if sym, addend, ok, err := p.staticAddress(x.L, at); err != nil || ok {
			if err != nil {
				return "", 0, false, err
			}
			offset, err := p.staticInt(x.R, intOperandTy(x.R), at)
			if err != nil {
				return "", 0, false, err
			}
			if x.Op == "-" {
				offset = -offset
			}
			return sym, addend + offset, true, nil
		}
		if x.Op == "+" {
			if sym, addend, ok, err := p.staticAddress(x.R, at); err != nil || ok {
				if err != nil {
					return "", 0, false, err
				}
				offset, err := p.staticInt(x.L, intOperandTy(x.L), at)
				if err != nil {
					return "", 0, false, err
				}
				return sym, addend + offset, true, nil
			}
		}
	}
	return "", 0, false, nil
}

func intOperandTy(e hir.Expr) mir2.Ty {
	if ty := e.ExprTy(); ty != nil && mir2.IsInt(ty) {
		return ty
	}
	return mir2.TyU16
}

// staticLvalueAddress folds &global[const] and &global.field.
func (p *parser) staticLvalueAddress(e hir.Expr, at token) (string, int64, bool, error) {
	switch x := e.(type) {
	case *hir.VarRefExpr:
		if p.staticSymbol(x.Name) {
			return x.Name, 0, true, nil
		}
	case *hir.AddrOfExpr:
		return p.staticAddress(x, at)
	case *hir.IndexExpr:
		sym, addend, ok, err := p.staticLvalueAddress(x.Base, at)
		if err != nil || !ok {
			return "", 0, false, err
		}
		idx, err := p.staticInt(x.Idx, intOperandTy(x.Idx), at)
		if err != nil {
			return "", 0, false, err
		}
		stride := int64(x.ElemStride)
		if stride == 0 {
			stride = int64(mir2.ByteWidth(x.ElemTy))
		}
		return sym, addend + idx*stride, true, nil
	case *hir.FieldExpr:
		sym, addend, ok, err := p.staticLvalueAddress(x.X, at)
		if err != nil || !ok {
			return "", 0, false, err
		}
		return sym, addend + int64(x.Offset), true, nil
	}
	return "", 0, false, p.initErr(at, "address is not a global, a global element or field, or a function")
}

// staticSymbol reports whether name is a global or function symbol known here.
func (p *parser) staticSymbol(name string) bool {
	if name == "" {
		return false
	}
	if _, ok := p.globalTypes[name]; ok {
		return true
	}
	for _, g := range p.module.Globals {
		if g.Name == name {
			return true
		}
	}
	if _, ok := p.funcSigs[name]; ok {
		return true
	}
	return false
}

// staticInt evaluates an integer constant expression as type ty.
func (p *parser) staticInt(e hir.Expr, ty mir2.Ty, at token) (int64, error) {
	switch lit := e.(type) {
	case *hir.IntLitExpr:
		return lit.Val, nil
	case *hir.BoolLitExpr:
		if lit.Val {
			return 1, nil
		}
		return 0, nil
	case *hir.ConstPtrExpr:
		return int64(lit.Addr), nil
	}
	consts := map[string]bool{}
	if err := p.checkStaticInt(e, consts, at); err != nil {
		return 0, err
	}
	m := &hir.Module{Name: "__static_init", PointerBits: p.opts.PointerBits}
	for _, g := range p.module.Globals {
		if consts[g.Name] {
			m.Globals = append(m.Globals, g)
		}
	}
	m.Funcs = []*hir.Func{{Name: "__static_init", RetTy: ty, Body: hir.Blk(hir.Ret(e))}}
	value, err := runStaticInit(m)
	if err != nil {
		return 0, p.initErr(at, "cannot evaluate constant expression: %v", err)
	}
	return value, nil
}

func runStaticInit(m *hir.Module) (value int64, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	vm := mir2.NewVM(hir.LowerModule(m))
	vm.MaxSteps = 100000
	values, err := vm.Call("__static_init", nil)
	if err != nil {
		return 0, err
	}
	if len(values) != 1 {
		return 0, fmt.Errorf("no value")
	}
	return values[0].I, nil
}

// checkStaticInt admits only side-effect-free constant operands.
func (p *parser) checkStaticInt(e hir.Expr, consts map[string]bool, at token) error {
	switch x := e.(type) {
	case *hir.IntLitExpr, *hir.BoolLitExpr, *hir.ConstPtrExpr:
		return nil
	case *hir.CastExpr:
		if !mir2.IsInt(x.Ty) && x.Ty != mir2.TyBool && !mir2.IsPointer(x.Ty) {
			return p.initErr(at, "cast to %s is not a constant integer expression", x.Ty)
		}
		return p.checkStaticInt(x.X, consts, at)
	case *hir.UnaryExpr:
		switch x.Op {
		case "-", "~", "!":
			return p.checkStaticInt(x.X, consts, at)
		}
	case *hir.BinExpr:
		switch x.Op {
		case "+", "-", "*", "/", "%", "&", "|", "^", "<<", ">>", "==", "!=", "<", "<=", ">", ">=", "&&", "||":
			if x.Op == "<<" || x.Op == ">>" {
				if err := p.checkShift(x, consts, at); err != nil {
					return err
				}
			}
			if err := p.checkStaticInt(x.L, consts, at); err != nil {
				return err
			}
			return p.checkStaticInt(x.R, consts, at)
		}
	case *hir.VarRefExpr:
		for _, g := range p.module.Globals {
			if g.Name != x.Name {
				continue
			}
			if !g.IsConst {
				return p.initErr(at, "%s is a mutable global, not a constant", x.Name)
			}
			if len(g.Relocs) != 0 || g.At != nil || !mir2.IsInt(g.Ty) && g.Ty != mir2.TyBool {
				return p.initErr(at, "const %s is not an integer constant", x.Name)
			}
			consts[x.Name] = true
			return nil
		}
		return p.initErr(at, "%s is not a constant declared before this initializer", x.Name)
	case *hir.AddrOfExpr:
		return p.initErr(at, "an address can only initialize a pointer or 16-bit slot directly (optionally plus or minus a constant)")
	}
	return p.initErr(at, "not a constant expression (%T)", e)
}

// checkShift rejects a constant shift count outside the operand width: the
// run-time result of such a shift is not something to bake into data.
func (p *parser) checkShift(x *hir.BinExpr, consts map[string]bool, at token) error {
	if err := p.checkStaticInt(x.R, consts, at); err != nil {
		return err
	}
	count, err := p.staticInt(x.R, intOperandTy(x.R), at)
	if err != nil {
		return err
	}
	ty := x.Ty
	if common := hir.LiteralPeerType(x.L, x.R); common != nil {
		ty = common
	}
	bits := int64(8)
	if ty != nil && mir2.IsInt(ty) {
		bits = int64(ty.Width())
	}
	if count < 0 || count >= bits {
		return p.initErr(at, "shift count %d is out of range for %d-bit %s", count, bits, ty)
	}
	return nil
}

// parseStaticInitializer parses an initializer for storage of type ty: a
// string, an array literal (recursively for nested arrays), or an expression.
func (p *parser) parseStaticInitializer(ty mir2.Ty) (staticInit, error) {
	at := p.l.peek()
	if p.l.is(tokString) {
		data, err := p.parseStringInitializer(ty)
		return staticInit{data: data}, err
	}
	if p.l.is(tokLBrack) {
		p.l.next()
		array, ok := ty.(*mir2.ArrayTy)
		if !ok {
			return staticInit{}, p.initErr(at, "array initializer [...] for non-array type %s", ty)
		}
		elemWidth := mir2.ByteWidth(array.Elem)
		var out staticInit
		n := 0
		for !p.l.is(tokRBrack) && !p.l.is(tokEOF) {
			elemTok := p.l.peek()
			if n >= array.Len {
				return staticInit{}, p.initErr(elemTok, "more than %d elements for %s", array.Len, ty)
			}
			var elem staticInit
			var err error
			if _, nested := array.Elem.(*mir2.ArrayTy); nested && (p.l.is(tokLBrack) || p.l.is(tokString)) {
				elem, err = p.parseStaticInitializer(array.Elem)
			} else {
				var e hir.Expr
				e, err = p.parseExpr()
				if err == nil {
					elem, err = p.staticValue(e, array.Elem, elemTok)
				}
			}
			if err != nil {
				return staticInit{}, err
			}
			base := n * elemWidth
			out.data = append(out.data, make([]byte, elemWidth)...)
			copy(out.data[base:], elem.data)
			for _, r := range elem.relocs {
				r.Offset += base
				out.relocs = append(out.relocs, r)
			}
			n++
			if p.l.is(tokComma) {
				p.l.next()
			}
		}
		if _, err := p.l.eat(tokRBrack); err != nil {
			return staticInit{}, err
		}
		return out, nil
	}
	e, err := p.parseExpr()
	if err != nil {
		return staticInit{}, err
	}
	return p.staticValue(e, ty, at)
}
