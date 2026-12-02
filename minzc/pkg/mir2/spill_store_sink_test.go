package mir2

import "testing"

// A store of a block parameter that follows another store of the cell in
// its block (here: an edge store the pass placed at the end of the block
// for its successor, after the block's own parameter store) must stay. If
// it were moved to the incoming edges, the parameter store at the head of
// the block would run after it and the successor would read the other
// parameter. The incoming edge passes a value already in the cell, so every
// other condition of the move holds; only the "first access of the cell in
// its block" precondition refuses it.
func TestSinkSpillStoresKeepsStoreAfterAnotherStore(t *testing.T) {
	const cell, t1, t3, q, p, u = Reg(1), Reg(2), Reg(3), Reg(4), Reg(5), Reg(6)
	mv := func(d, s Reg) *Inst { return &Inst{Op: OpMove, Dst: d, Src: [2]Reg{s}, Ty: TyI16, Cls: ClassPointer} }
	edge := mv(cell, p)
	f := &Func{Name: "f", Blocks: []*Block{
		{Label: "entry", Insts: []*Inst{
			{Op: OpConst, Dst: t1, Imm: 1, Ty: TyI16, Cls: ClassPointer},
			{Op: OpConst, Dst: t3, Imm: 3, Ty: TyI16, Cls: ClassPointer},
			mv(cell, t1),
		}, Term: &TermJmp{Target: "b", Args: []Reg{t3, t1}}},
		{Label: "b", Params: []BlockParam{{Dst: q, Ty: TyI16, Class: ClassPointer}, {Dst: p, Ty: TyI16, Class: ClassPointer}},
			Insts: []*Inst{mv(cell, q), edge}, Term: &TermJmp{Target: "c"}},
		{Label: "c", Insts: []*Inst{mv(u, cell)}, Term: &TermRet{Vals: []Reg{u}}},
	}}
	sinkSpillStores(f, cell)
	b := f.Blocks[1]
	if len(b.Insts) == 0 || b.Insts[len(b.Insts)-1] != edge {
		t.Fatalf("the store of p at the end of b was moved: %v", b.Insts)
	}
}
