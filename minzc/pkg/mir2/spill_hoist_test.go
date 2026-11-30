package mir2

import "testing"

// A spilled value read in a call-free loop it does not redefine is reloaded
// once in the preheader, not in the loop body (W46).
func TestRewriteSpillsHoistsLoopReload(t *testing.T) {
	m := &Module{}
	f := &Func{Name: "f"}
	m.Funcs = []*Func{f}
	n, k, i0, i, c, nx, out := Reg(1), Reg(2), Reg(3), Reg(4), Reg(5), Reg(6), Reg(7)
	v := Reg(8)
	f.Contract.Params = []Param{{Reg: n, Ty: TyU8}, {Reg: k, Ty: TyU8}}
	f.Contract.Returns = []Return{{Ty: TyU8}}
	entry := &Block{Label: "entry"}
	entry.Insts = []*Inst{
		{Op: OpConst, Dst: i0, Ty: TyU8, Imm: 0},
		{Op: OpAdd, Dst: v, Ty: TyU8, Src: [2]Reg{k, k}},
	}
	entry.Term = &TermJmp{Target: "head", Args: []Reg{i0}}
	head := &Block{Label: "head", Params: []BlockParam{{Dst: i, Ty: TyU8}}}
	head.Insts = []*Inst{{Op: OpCmp, Dst: c, Ty: TyBool, Cond: CmpUlt, Src: [2]Reg{i, n}, SrcTy: TyU8}}
	head.Term = &TermBrIf{Cond: c, Then: "body", Else: "exit"}
	body := &Block{Label: "body"}
	body.Insts = []*Inst{{Op: OpAdd, Dst: nx, Ty: TyU8, Src: [2]Reg{i, v}}}
	body.Term = &TermJmp{Target: "head", Args: []Reg{nx}}
	exit := &Block{Label: "exit"}
	exit.Insts = []*Inst{{Op: OpAdd, Dst: out, Ty: TyU8, Src: [2]Reg{i, v}}}
	exit.Term = &TermRet{Vals: []Reg{out}}
	f.Blocks = []*Block{entry, head, body, exit}
	if err := verifyFunc(f); err != nil {
		t.Fatalf("input: %v", err)
	}
	res := RewriteSpills(m, f, []Reg{v})
	if err := VerifySpillRewrite(f, res); err != nil {
		t.Fatal(err)
	}
	if err := verifyFunc(f); err != nil {
		t.Fatal(err)
	}
	if !res.Pinned[v] || len(res.Hoisted) != 1 {
		t.Fatalf("pinned %v hoisted %v", res.Pinned, res.Hoisted)
	}
	reloadsIn := func(b *Block) int {
		n := 0
		for _, x := range b.Insts {
			if x.Op == OpMove && (x.Src[0] == v || res.Hoisted[x.Dst]) {
				n++
			}
		}
		return n
	}
	// The hoisted reload sits in the entry block (the preheader; there it
	// copies the just-stored temporary); the loop body has none; the exit
	// block (outside the loop) keeps its own.
	if reloadsIn(entry) != 1 || reloadsIn(body) != 0 || reloadsIn(head) != 0 || reloadsIn(exit) != 1 {
		t.Errorf("reloads entry=%d head=%d body=%d exit=%d\n%s", reloadsIn(entry), reloadsIn(head), reloadsIn(body), reloadsIn(exit), dumpF(f))
	}
}
