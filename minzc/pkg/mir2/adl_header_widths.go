package mir2

import (
	"fmt"
	"strings"
)

// adlCallUses and adlReturnUses (adl_upper.go) decide, from the type names in
// the function headers the emitter writes ("; fun f(p: T = REG, ...) -> T =
// REG"), whether a parameter's or a return value's pair carries a live upper
// byte across a call or a RET: a name in their narrow set (u8, i8, bool, u16,
// i16) says bits 16-23 are dead. That is a width decided on text. With
// explicit value representations (ADR 0056 Stage C) the decision can be
// checked: a header slot the text calls narrow must be a ReprByte or
// ReprWord value. The other direction (a narrow value printed with another
// name, such as an alias) only keeps an upper byte live, which is safe.

// adlHeaderNarrowTypes is the set adlCallUses and adlReturnUses treat as
// narrow.
var adlHeaderNarrowTypes = map[string]bool{"u8": true, "i8": true, "bool": true, "u16": true, "i16": true}

// adlHeaderSlots splits a header line into its parameter type names and its
// return type name ("" when it has none). ok is false when the line is not a
// header.
func adlHeaderSlots(line string) (name string, params []string, ret string, ok bool) {
	c := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), ";"))
	if !strings.HasPrefix(c, "fun ") {
		return "", nil, "", false
	}
	i := strings.Index(c, "(")
	if i < 0 {
		return "", nil, "", false
	}
	name = strings.TrimSpace(c[4:i])
	depth, j := 0, -1
	for k := i; k < len(c); k++ {
		if c[k] == '(' {
			depth++
		} else if c[k] == ')' {
			depth--
			if depth == 0 {
				j = k
				break
			}
		}
	}
	if j < 0 {
		return "", nil, "", false
	}
	if ps := strings.TrimSpace(c[i+1 : j]); ps != "" {
		for _, prm := range strings.Split(ps, ",") {
			_, rest, _ := strings.Cut(prm, ":")
			ty, _, _ := strings.Cut(rest, "=")
			params = append(params, strings.TrimSpace(ty))
		}
	}
	if k := strings.Index(c[j:], ") -> "); k == 0 {
		r := c[j+len(") -> "):]
		if s := strings.Index(r, " ; "); s >= 0 {
			r = r[:s]
		}
		ty, _, _ := strings.Cut(r, " = ")
		ret = strings.TrimSpace(ty)
	}
	return name, params, ret, true
}

// verifyADLHeaderWidths checks the function headers in text against the
// representations of m's contract parameters and returns: no slot the text
// pass reads as narrow may hold a 24-bit pointer or a wide value. Headers of
// functions that are not in m, and headers whose slot count differs from the
// contract, are skipped. checked counts the headers compared.
func verifyADLHeaderWidths(text string, m *Module, t *Target) (checked int, err error) {
	if m == nil || t == nil || t.PairBits <= 16 {
		return 0, nil
	}
	funcs := map[string]*Func{}
	for _, f := range m.Funcs {
		funcs[f.Name] = f
		funcs[sanitizeIdent(f.Name)] = f
	}
	narrowRepr := func(r ValueRepr) bool { return r == ReprByte || r == ReprWord || r == ReprNone }
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "; fun ") {
			continue
		}
		name, params, ret, ok := adlHeaderSlots(line)
		f := funcs[name]
		if !ok || f == nil {
			continue
		}
		checked++
		if len(params) == len(f.Contract.Params) {
			for k, ty := range params {
				p := f.Contract.Params[k]
				rep := t.ReprOf(p.Ty)
				if r, ok := f.Reprs[p.Reg]; ok {
					rep = r
				}
				if adlHeaderNarrowTypes[ty] && !narrowRepr(rep) {
					return checked, fmt.Errorf("ADL header widths: %s: parameter %d is printed %s (bits 16-23 dead for adl_upper) but is %v", name, k, ty, rep)
				}
			}
		}
		if ret != "" && len(f.Contract.Returns) == 1 {
			if rep := t.ReprOf(f.Contract.Returns[0].Ty); adlHeaderNarrowTypes[ret] && !narrowRepr(rep) {
				return checked, fmt.Errorf("ADL header widths: %s: return value is printed %s (bits 16-23 dead for adl_upper) but is %v", name, ret, rep)
			}
		}
	}
	return checked, nil
}

// adlSig is what the ADL text pass needs to know about a module function's
// contract, from its value representations (ADR 0056 Stage C): per
// parameter, whether its register's bits 16-23 are dead across a call (a
// ReprByte or ReprWord value), and for a single return value whether it is
// narrow in the same sense or a 24-bit pointer (its pair's upper byte live
// at RET).
type adlSig struct {
	params                         []bool
	single, retNarrow, retPointer bool
}

// adlSignatures maps the name each function's header carries to its adlSig.
// A name that two functions share is left out (the text pass then gives
// such headers everything, as for any duplicate).
func adlSignatures(m *Module, t *Target) map[string]adlSig {
	if m == nil || t == nil || t.PairBits <= 16 {
		return nil
	}
	narrow := func(r ValueRepr) bool { return r == ReprByte || r == ReprWord }
	out := map[string]adlSig{}
	dup := map[string]bool{}
	for _, f := range m.Funcs {
		if _, seen := out[f.Name]; seen {
			dup[f.Name] = true
		}
		s := adlSig{params: make([]bool, len(f.Contract.Params))}
		for k, p := range f.Contract.Params {
			rep := t.ReprOf(p.Ty)
			if r, ok := f.Reprs[p.Reg]; ok {
				rep = r
			}
			s.params[k] = narrow(rep)
		}
		if len(f.Contract.Returns) == 1 {
			rep := t.ReprOf(f.Contract.Returns[0].Ty)
			s.single, s.retNarrow, s.retPointer = true, narrow(rep), rep == ReprPtr24
		}
		out[f.Name] = s
	}
	for name := range dup {
		delete(out, name)
	}
	return out
}
