package mir2

import "testing"

// p = φ(v, p) at a loop header becomes v; a single-edge exit parameter
// (a live-range split) and a parameter fed two different values stay.
func TestEliminateInvariantBlockParams(t *testing.T) {
	f := &Func{Name: "f"}
	n, k, i0, i, c, nx, one, out := Reg(1), Reg(2), Reg(3), Reg(4), Reg(5), Reg(6), Reg(7), Reg(8)
	inv, ex := Reg(9), Reg(10)
	f.Contract.Params = []Param{{Reg: n, Ty: TyU8}, {Reg: k, Ty: TyU8}}
	entry := &Block{Label: "entry"}
	entry.Insts = []*Inst{{Op: OpConst, Dst: i0, Ty: TyU8, Imm: 0}}
	entry.Term = &TermJmp{Target: "head", Args: []Reg{i0, k}}
	head := &Block{Label: "head", Params: []BlockParam{{Dst: i, Ty: TyU8}, {Dst: inv, Ty: TyU8}}}
	head.Insts = []*Inst{{Op: OpCmp, Dst: c, Ty: TyBool, Cond: CmpUlt, Src: [2]Reg{i, n}, SrcTy: TyU8}}
	head.Term = &TermBrIf{Cond: c, Then: "body", Else: "exit", ElseArgs: []Reg{i}}
	body := &Block{Label: "body"}
	body.Insts = []*Inst{
		{Op: OpConst, Dst: one, Ty: TyU8, Imm: 1},
		{Op: OpAdd, Dst: nx, Ty: TyU8, Src: [2]Reg{i, inv}},
	}
	body.Term = &TermJmp{Target: "head", Args: []Reg{nx, inv}}
	exit := &Block{Label: "exit", Params: []BlockParam{{Dst: ex, Ty: TyU8}}}
	exit.Insts = []*Inst{{Op: OpAdd, Dst: out, Ty: TyU8, Src: [2]Reg{ex, inv}}}
	exit.Term = &TermRet{Vals: []Reg{out}}
	f.Blocks = []*Block{entry, head, body, exit}
	f.Contract.Returns = []Return{{Ty: TyU8}}
	if err := verifyFunc(f); err != nil {
		t.Fatalf("input: %v", err)
	}
	if got := EliminateInvariantBlockParams(f); got != 1 {
		t.Fatalf("removed %d, want 1\n%s", got, dumpF(f))
	}
	if err := verifyFunc(f); err != nil {
		t.Fatalf("output: %v\n%s", err, dumpF(f))
	}
	if len(head.Params) != 1 || head.Params[0].Dst != i {
		t.Errorf("header params %v, want [i]", head.Params)
	}
	if len(exit.Params) != 1 {
		t.Errorf("exit parameter (single edge) removed")
	}
	if body.Insts[1].Src[1] != k || exit.Insts[0].Src[1] != k {
		t.Errorf("uses of the invariant not renamed to k:\n%s", dumpF(f))
	}
}

func dumpF(f *Func) string {
	m := &Module{Funcs: []*Func{f}}
	return m.Dump()
}
