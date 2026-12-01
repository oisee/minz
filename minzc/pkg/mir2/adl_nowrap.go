package mir2

import "strings"

// adlNoWrapIncrements returns the word increments x+1 of loop inductions
// whose value before the increment is proven at most 65534 (the loop test
// x < bound, unsigned, or x < bound for i16 counting up from a non-negative
// start; affinePointerIndexRange). Emitted as a 24-bit INC rr, such an
// increment cannot carry into bits 16-23, so a zero upper byte survives it
// (adl_upper.go reads the "@adlnw" marker).
func adlNoWrapIncrements(f *Func) map[*Inst]bool {
	out := map[*Inst]bool{}
	defs := map[Reg]*Inst{}
	types := map[Reg]Ty{}
	for _, p := range f.Contract.Params {
		types[p.Reg] = p.Ty
	}
	for _, b := range f.Blocks {
		for _, p := range b.Params {
			types[p.Dst] = p.Ty
		}
		for _, x := range b.Insts {
			if x.Dst != NoReg {
				defs[x.Dst] = x
				types[x.Dst] = x.Ty
			}
		}
	}
	for _, l := range AnalyzeNaturalLoops(f) {
		if l.Opaque {
			continue
		}
		for _, iv := range l.Inductions {
			if iv.Step != 1 || iv.Param.Ty == nil || regWidth(iv.Param.Ty) != 16 {
				continue
			}
			low, high, ok := affinePointerIndexRange(l, iv, defs, types)
			if !ok || low < 0 || high > 65534 {
				continue
			}
			next := defs[iv.Next]
			if next == nil || next.Op != OpAdd || next.Src[0] != iv.Param.Dst || !adlInLoop(l, next) {
				continue
			}
			if c := defs[next.Src[1]]; c == nil || c.Op != OpConst || c.Imm != 1 {
				continue
			}
			out[next] = true
		}
	}
	return out
}

func adlInLoop(l *NaturalLoop, x *Inst) bool {
	for _, b := range []*Block{l.Latch} {
		for _, y := range b.Insts {
			if y == x {
				return true
			}
		}
	}
	return false
}

// adlMarkNoWrap tags "INC rr" emitted for a proven increment (the pair
// holding its operand or result) with "; @adlnw".
func (g *z80cg) adlMarkNoWrap(s string) string {
	x := g.adlCurInst
	if x == nil || !g.adlNoWrap[x] || strings.Contains(s, "\n") {
		return s
	}
	f := strings.Fields(strings.SplitN(s, ";", 2)[0])
	if len(f) != 2 || f[0] != "INC" {
		return s
	}
	if f[1] != g.loc(x.Dst) && f[1] != g.loc(x.Src[0]) {
		return s
	}
	return s + " ; @adlnw"
}
