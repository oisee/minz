package mir2

import (
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/ez80emu"
	"github.com/minz/minzc/pkg/z80asm"
)

// Price inventory (ADR 0056 decision 3): for one emitter operation and one
// choice of homes, what the emitter really emits (cycles on ez80emu, after
// every text pass) against what the allocator charges for that choice (the
// PBQP cost of the same assignment under the eZ80 speed table).
//
// A probe is a one-block function whose parameters arrive in the chosen
// homes, runs one operation, and hands its result (and, by context, its
// operands and filler values in every other register) to an empty inline-asm
// sink, so nothing after the operation moves a value. Cycles are those of the
// call minus those of a probe with only the sink.

type invHome struct {
	reg  Reg
	ty   Ty
	cls  RegClass
	home string
}

type invProbe struct {
	params []invHome // values arriving in homes
	temps  []invHome // values the operation defines, with their homes
	consts []invHome // constants: no home (LocRemat)
	insts  []*Inst   // the operation
	result []Reg     // values the sink always reads
	extraM []string  // extra module functions (callee) by name
	callee *Func     // optional callee added to the module
	branch *TermBrIf // optional: a branch instead of fallthrough
	writes map[string]bool
}

type invContext string

const (
	ctxDead invContext = "dead" // operands dead after the operation
	ctxLive invContext = "live" // operands live after it
	ctxFull invContext = "full" // operands live, every other register busy
)

var invContexts = []invContext{ctxDead, ctxLive, ctxFull}

func invLoc(home string, r Reg, fn string) PhysLoc {
	switch home {
	case "IX", "IY":
		return PhysLoc{Kind: LocIXY, Name: home}
	case "IXH", "IXL", "IYH", "IYL":
		return PhysLoc{Kind: LocIXY8, Name: home}
	case "mem":
		return PhysLoc{Kind: LocMem, Name: fmt.Sprintf("_spill_%s_r%d", fn, r)}
	}
	return PhysLoc{Kind: LocReg, Name: home}
}

// invPairOf is the register pair a home occupies ("" for memory).
func invPairOf(home string) string {
	switch home {
	case "A":
		return "A"
	case "B", "C", "BC":
		return "BC"
	case "D", "E", "DE":
		return "DE"
	case "H", "L", "HL":
		return "HL"
	case "IX", "IXH", "IXL":
		return "IX"
	case "IY", "IYH", "IYL":
		return "IY"
	}
	return ""
}

// invBuild makes the probe module for one context. The sink stores every
// value it reads to its own global (LD (nn),rr reads exactly that home), and
// then every register is overwritten by stores of constants, so the text
// passes see every value dead after the sink. empty is the baseline: no
// operation, the operation's results arrive as parameters in their homes,
// and the same stores run.
func invBuild(p invProbe, ctx invContext, empty bool) (*Module, *Func, *AllocResult) {
	m := &Module{}
	if p.callee != nil {
		m.Funcs = append(m.Funcs, p.callee)
	}
	f := m.AddFunc("probe")
	locs := map[Reg]PhysLoc{}
	var spilled []Reg
	add := func(h invHome) {
		l := invLoc(h.home, h.reg, "probe")
		locs[h.reg] = l
		if l.Kind == LocMem {
			spilled = append(spilled, h.reg)
		}
	}
	tys := map[Reg]Ty{}
	used := map[string]bool{}
	param := func(h invHome) {
		f.Contract.Params = append(f.Contract.Params, Param{Reg: h.reg, Name: fmt.Sprintf("p%d", h.reg), Ty: h.ty, Class: h.cls})
		add(h)
		tys[h.reg] = h.ty
		used[invPairOf(h.home)] = true
	}
	for _, h := range p.params {
		param(h)
	}
	for _, h := range p.temps {
		if empty {
			if h.home != "F" {
				param(h)
			}
			continue
		}
		if h.home != "F" {
			add(h)
		} else {
			locs[h.reg] = PhysLoc{Kind: LocFlag, Name: "F"}
		}
		tys[h.reg] = h.ty
		used[invPairOf(h.home)] = true
	}
	if !empty {
		for _, h := range p.consts {
			locs[h.reg] = PhysLoc{Kind: LocRemat, Name: RematLocName}
		}
	}
	var sink []Reg
	for _, r := range p.result {
		sink = append(sink, r)
	}
	if ctx != ctxDead {
		for _, h := range p.params {
			sink = append(sink, h.reg)
		}
	}
	if ctx == ctxFull {
		next := Reg(90)
		for _, pr := range []string{"A", "BC", "DE", "HL", "IX", "IY"} {
			if used[pr] {
				continue
			}
			var ty Ty = TyPtr
			cls := ClassPair
			if pr == "A" {
				ty, cls = TyU8, ClassAcc
			}
			param(invHome{reg: next, ty: ty, cls: cls, home: pr})
			sink = append(sink, next)
			next++
		}
	}
	nextTail := Reg(120)
	tail := func() []*Inst {
		var out []*Inst
		store := func(r Reg, ty Ty, sym string) {
			if !slices.ContainsFunc(m.Globals, func(g Global) bool { return g.Name == sym }) {
				m.Globals = append(m.Globals, Global{Name: sym, Ty: ty, Init: make([]byte, max(1, (ty.Width()+7)/8))})
			}
			out = append(out, &Inst{Op: OpAddrOf, Dst: nextTail, Ty: TyPtr, Cls: ClassPointer, Sym: sym},
				&Inst{Op: OpStore, Src: [2]Reg{nextTail, r}, Ty: ty})
			locs[nextTail] = PhysLoc{Kind: LocRemat, Name: RematLocName}
			nextTail++
		}
		for _, r := range sink {
			store(r, tys[r], fmt.Sprintf("sink_r%d", r))
		}
		// Overwrite every register with a constant, stored so it is used.
		for _, pr := range []string{"BC", "DE", "HL", "IX", "IY", "A"} {
			c := nextTail
			nextTail++
			var ty Ty = TyPtr
			cls := ClassPair
			if pr == "A" {
				ty, cls = TyU8, ClassAcc
			}
			if pr == "A" {
				// A byte constant store folds to LD (HL),n: load A instead.
				if !slices.ContainsFunc(m.Globals, func(g Global) bool { return g.Name == "kill_src" }) {
					m.Globals = append(m.Globals, Global{Name: "kill_src", Ty: TyU8, Init: []byte{0x34}})
				}
				out = append(out, &Inst{Op: OpAddrOf, Dst: nextTail, Ty: TyPtr, Cls: ClassPointer, Sym: "kill_src"},
					&Inst{Op: OpLoad, Dst: c, Src: [2]Reg{nextTail, 0}, Ty: TyU8, Cls: ClassAcc})
				locs[nextTail] = PhysLoc{Kind: LocRemat, Name: RematLocName}
				nextTail++
			} else {
				out = append(out, &Inst{Op: OpConst, Dst: c, Imm: 0x1234, Ty: ty, Cls: cls})
			}
			add(invHome{reg: c, home: pr})
			store(c, ty, "kill_"+pr)
		}
		return out
	}
	b := f.NewBlock("entry")
	if !empty {
		for _, x := range p.insts {
			c := *x
			b.Insts = append(b.Insts, &c)
		}
	}
	b.Term = &TermRet{}
	if p.branch != nil && !empty {
		bt := f.NewBlock("t")
		be := f.NewBlock("e")
		bt.Insts, bt.Term = tail(), &TermRet{}
		be.Insts, be.Term = tail(), &TermRet{}
		b.Term = &TermBrIf{Cond: p.branch.Cond, Then: "t", Else: "e"}
	} else {
		b.Insts = append(b.Insts, tail()...)
	}
	f.nextReg = 200
	return m, f, &AllocResult{Locs: locs, Spilled: spilled}
}

var invRegInit = map[string]uint32{"BC": 0x050123, "DE": 0x050456, "HL": 0x050789, "IX": 0x0505AB, "IY": 0x0506CD}

// invCycles emits the probe module for the eZ80 and runs probe once.
func invCycles(m *Module, ar *AllocResult) (int, string, error) {
	r, err := invExec(m, ar, invRegInit, 0x5A, nil)
	if err != nil {
		return 0, r.text, err
	}
	return r.cycles, r.text, nil
}

type invExecResult struct {
	cycles int
	text   string
	bus    *ez80emu.FlatBus
	syms   map[string]int
	cpu    *ez80emu.CPU
}

// invExec emits the module for the eZ80, runs probe once from the given
// registers (mem is poked first) and returns the machine afterwards.
func invExec(m *Module, ar *AllocResult, regs map[string]uint32, a byte, mem map[uint32]byte) (invExecResult, error) {
	var out invExecResult
	text, err := Z80Codegen(m, ar, Z80CodegenOptions{Target: TargetEZ80})
	out.text = text
	if err != nil {
		return out, err
	}
	src := "    .ASSUME ADL=1\n    ORG $040000\n    LD SP, $0A0000\n    CALL probe\n    OUT ($00), A\n" + text + "\n"
	res, err := z80asm.NewAssembler().AssembleString(src)
	if err != nil || len(res.Errors) > 0 {
		return out, fmt.Errorf("assemble: %v %v", err, res.Errors)
	}
	bus := &ez80emu.FlatBus{}
	bus.Load(0x040000, res.Binary)
	for addr, v := range mem {
		bus.Load(addr, []byte{v})
	}
	done := false
	bus.Out = func(uint16, byte) { done = true }
	c := ez80emu.New(bus)
	c.Reset()
	c.ADL, c.PC, c.SPL = true, 0x040000, 0x0A0000
	c.A, c.BC, c.DE, c.HL, c.IX, c.IY = a, regs["BC"], regs["DE"], regs["HL"], regs["IX"], regs["IY"]
	for i := 0; i < 100000 && !done; i++ {
		c.Step()
	}
	if !done {
		return out, fmt.Errorf("probe did not return")
	}
	out.cycles, out.bus, out.cpu = int(c.Cycles), bus, c
	out.syms = map[string]int{}
	for k, v := range res.Symbols {
		out.syms[k] = int(v)
	}
	return out, nil
}

// invSpeedTable is the eZ80 speed-profile allocation table the pipeline
// builds (allocationTable): accumulator pressure, 8^depth weights capped at
// depth 3, copy affinity, the shift-carry nudge and the target's own parts.
func invSpeedTable(m *Module, writes map[string]map[string]bool) Z80CostTable {
	ct := Z80CostTable{Target: TargetEZ80, AccumulatorPressure: true, LoopWeightCap: 3, LoopWeightBase: 8,
		AccPressurePerUse: 8, CopyAffinity: true, ShiftCarryPreference: true, TargetCosts: TargetEZ80.AllocCostParts}
	if v, err := strconv.Atoi(os.Getenv("MZ_W51_TCOST")); err == nil && v >= 0 {
		ct.TargetCosts = TargetCostParts(v) // as the pipeline's measurement switch
	}
	if writes != nil {
		ct.Calls = NewCallCostModel(m, writes)
	}
	return ct
}

// PBQPAssignmentCost is the allocator's total charge for the assignment ar
// of f under ct: every value's node cost at its home plus every copy edge.
func pbqpAssignmentCost(f *Func, ct CostTable, ar *AllocResult) int {
	remat := map[Reg]bool{}
	for r, l := range ar.Locs {
		if l.Kind == LocRemat {
			remat[r] = true
		}
	}
	_, _, allLocs, states, _, aff := pbqpProblem(f, ComputeLiveness(f), ct, remat)
	idx := func(l PhysLoc) int {
		for i, x := range allLocs {
			if x.Kind == l.Kind && (x.Name == l.Name || l.Kind == LocMem) {
				return i
			}
		}
		return -1
	}
	total := 0
	regs := slices.Sorted(func(yield func(Reg) bool) {
		for r := range states {
			if !yield(r) {
				return
			}
		}
	})
	for _, r := range regs {
		i := idx(ar.Locs[r])
		if i < 0 {
			continue
		}
		total += states[r].costs[i]
		for _, n := range aff.neighbors(r) {
			if n > r && states[n] != nil {
				if j := idx(ar.Locs[n]); j >= 0 {
					total += aff.cost(states, allLocs, r, n, i, j)
				}
			}
		}
	}
	return total
}

type invResult struct {
	group, row   string
	ctx          invContext
	emit, charge int // eZ80 cycles; allocator units / allocUnitsPerCycle (x4 kept in charge4)
	charge4      int
	text         string
	err          error
}

func invRun(group, row string, p invProbe) []invResult {
	var out []invResult
	for _, ctx := range invContexts {
		m, f, ar := invBuild(p, ctx, false)
		cyc, text, err := invCycles(m, ar)
		mb, _, arb := invBuild(p, ctx, true)
		base, _, errb := invCycles(mb, arb)
		if err == nil {
			err = errb
		}
		var writes map[string]map[string]bool
		if p.callee != nil {
			writes = map[string]map[string]bool{p.callee.Name: p.writes}
		}
		ch := pbqpAssignmentCost(f, invSpeedTable(m, writes), ar)
		_, fb, _ := invBuild(p, ctx, true)
		chb := pbqpAssignmentCost(fb, invSpeedTable(mb, writes), arb)
		out = append(out, invResult{group: group, row: row, ctx: ctx, emit: cyc - base, charge4: ch - chb, text: text, err: err})
	}
	return out
}

var invPairs = []string{"HL", "DE", "BC", "IX", "IY", "mem"}
var invBytes = []string{"A", "B", "C", "D", "E", "H", "L", "IXH", "IXL", "IYH", "IYL", "mem"}

func invTyName(ty Ty) string {
	switch ty {
	case TyU8:
		return "u8"
	case TyU16:
		return "u16"
	case TyI16:
		return "i16"
	case TyPtr:
		return "ptr"
	}
	return ty.String()
}

func invProbes() (rows []struct {
	group, row string
	p          invProbe
}) {
	addRow := func(g, r string, p invProbe) {
		rows = append(rows, struct {
			group, row string
			p          invProbe
		}{g, r, p})
	}
	// Pair copies.
	for _, ty := range []Ty{TyU16, Ty(TyPtr)} {
		for _, s := range invPairs {
			for _, d := range invPairs {
				if s == d && s != "mem" {
					continue
				}
				addRow("pair copy "+invTyName(ty), s+"->"+d, invProbe{
					params: []invHome{{1, ty, ClassPair, s}},
					temps:  []invHome{{2, ty, ClassPair, d}},
					insts:  []*Inst{{Op: OpMove, Dst: 2, Src: [2]Reg{1, 0}, Ty: ty, Cls: ClassPair}},
					result: []Reg{2},
				})
			}
		}
	}
	// Byte moves.
	for _, s := range invBytes {
		for _, d := range invBytes {
			if s == d && s != "mem" || invPairOf(s) == invPairOf(d) && s != "mem" && d != "mem" && s != "A" {
				continue
			}
			addRow("byte move", s+"->"+d, invProbe{
				params: []invHome{{1, TyU8, ClassGeneral, s}},
				temps:  []invHome{{2, TyU8, ClassGeneral, d}},
				insts:  []*Inst{{Op: OpMove, Dst: 2, Src: [2]Reg{1, 0}, Ty: TyU8, Cls: ClassGeneral}},
				result: []Reg{2},
			})
		}
	}
	// Loads and stores through each pointer home.
	for _, ph := range []string{"HL", "DE", "BC", "IX", "IY", "mem"} {
		for _, d := range []string{"A", "C", "IXL"} {
			if invPairOf(d) == invPairOf(ph) {
				continue
			}
			addRow("load u8 via ptr", ph+" -> "+d, invProbe{
				params: []invHome{{1, TyPtr, ClassPointer, ph}},
				temps:  []invHome{{2, TyU8, ClassGeneral, d}},
				insts:  []*Inst{{Op: OpLoad, Dst: 2, Src: [2]Reg{1, 0}, Ty: TyU8, Cls: ClassGeneral}},
				result: []Reg{2},
			})
			addRow("store u8 via ptr", ph+" <- "+d, invProbe{
				params: []invHome{{1, TyPtr, ClassPointer, ph}, {2, TyU8, ClassGeneral, d}},
				insts:  []*Inst{{Op: OpStore, Src: [2]Reg{1, 2}, Ty: TyU8}},
			})
		}
		for _, d := range []string{"HL", "DE", "BC", "IX", "IY"} {
			if d == ph || ph == "mem" {
				continue
			}
			addRow("store u16 via ptr", ph+" <- "+d, invProbe{
				params: []invHome{{1, TyPtr, ClassPointer, ph}, {2, TyU16, ClassPair, d}},
				insts:  []*Inst{{Op: OpStore, Src: [2]Reg{1, 2}, Ty: TyU16}},
			})
		}
		for _, d := range []string{"HL", "DE", "IX"} {
			if d == ph {
				continue
			}
			addRow("load u16 via ptr", ph+" -> "+d, invProbe{
				params: []invHome{{1, TyPtr, ClassPointer, ph}},
				temps:  []invHome{{2, TyU16, ClassPair, d}},
				insts:  []*Inst{{Op: OpLoad, Dst: 2, Src: [2]Reg{1, 0}, Ty: TyU16, Cls: ClassPair}},
				result: []Reg{2},
			})
		}
	}
	// Word add / sub / compare, every home of operands and result.
	regPairs := []string{"HL", "DE", "BC", "IX", "IY"}
	for _, op := range []Op{OpAdd, OpSub} {
		for _, a := range regPairs {
			for _, bb := range regPairs {
				if a == bb {
					continue
				}
				for _, d := range regPairs {
					addRow(fmt.Sprintf("word %s", op), fmt.Sprintf("%s,%s -> %s", a, bb, d), invProbe{
						params: []invHome{{1, TyU16, ClassPair, a}, {2, TyU16, ClassPair, bb}},
						temps:  []invHome{{3, TyU16, ClassPair, d}},
						insts:  []*Inst{{Op: op, Dst: 3, Src: [2]Reg{1, 2}, Ty: TyU16, Cls: ClassPair}},
						result: []Reg{3},
					})
				}
			}
		}
	}
	for _, a := range regPairs {
		for _, bb := range regPairs {
			if a == bb {
				continue
			}
			addRow("word compare <u (branch)", a+","+bb, invProbe{
				params: []invHome{{1, TyU16, ClassPair, a}, {2, TyU16, ClassPair, bb}},
				temps:  []invHome{{3, TyBool, ClassFlag, "F"}},
				insts:  []*Inst{{Op: OpCmp, Dst: 3, Src: [2]Reg{1, 2}, Ty: TyBool, Cls: ClassFlag, Cond: CmpLt}},
				branch: &TermBrIf{Cond: 3},
			})
		}
	}
	// Word add of a constant (pointer step) and shifts.
	for _, a := range regPairs {
		for _, d := range regPairs {
			addRow("word add const 3", a+" -> "+d, invProbe{
				params: []invHome{{1, TyU16, ClassPair, a}},
				consts: []invHome{{2, TyU16, ClassPair, ""}},
				temps:  []invHome{{3, TyU16, ClassPair, d}},
				insts:  []*Inst{{Op: OpConst, Dst: 2, Imm: 3, Ty: TyU16, Cls: ClassPair}, {Op: OpAdd, Dst: 3, Src: [2]Reg{1, 2}, Ty: TyU16, Cls: ClassPair}},
				result: []Reg{3},
			})
			for _, sh := range []Op{OpShl, OpShr} {
				addRow(fmt.Sprintf("word %s 1", sh), a+" -> "+d, invProbe{
					params: []invHome{{1, TyU16, ClassPair, a}},
					consts: []invHome{{2, TyU8, ClassGeneral, ""}},
					temps:  []invHome{{3, TyU16, ClassPair, d}},
					insts:  []*Inst{{Op: OpConst, Dst: 2, Imm: 1, Ty: TyU8, Cls: ClassGeneral}, {Op: sh, Dst: 3, Src: [2]Reg{1, 2}, Ty: TyU16, Cls: ClassPair}},
					result: []Reg{3},
				})
			}
		}
	}
	// Word multiply (MLT staging).
	for _, a := range regPairs {
		for _, bb := range regPairs {
			if a == bb {
				continue
			}
			for _, d := range []string{"HL", "DE", "IX"} {
				addRow("word mul", fmt.Sprintf("%s,%s -> %s", a, bb, d), invProbe{
					params: []invHome{{1, TyU16, ClassPair, a}, {2, TyU16, ClassPair, bb}},
					temps:  []invHome{{3, TyU16, ClassPair, d}},
					insts:  []*Inst{{Op: OpMul, Dst: 3, Src: [2]Reg{1, 2}, Ty: TyU16, Cls: ClassPair}},
					result: []Reg{3},
				})
			}
		}
	}
	// Byte ALU with an index-half operand.
	for _, s := range []string{"B", "C", "E", "L", "IXH", "IXL", "IYL", "mem"} {
		addRow("byte add A,r", s, invProbe{
			params: []invHome{{1, TyU8, ClassAcc, "A"}, {2, TyU8, ClassGeneral, s}},
			temps:  []invHome{{3, TyU8, ClassAcc, "A"}},
			insts:  []*Inst{{Op: OpAdd, Dst: 3, Src: [2]Reg{1, 2}, Ty: TyU8, Cls: ClassAcc}},
			result: []Reg{3},
		})
	}
	// Call argument and result moves; a value live across the call.
	callee := func() *Func {
		g := &Func{Name: "callee", nextReg: 300}
		g.Contract.Params = []Param{{Reg: 301, Name: "x", Ty: TyU16, Class: ClassPair}}
		g.Contract.Returns = []Return{{Ty: TyU16, Class: ClassPair}}
		b := g.NewBlock("entry")
		// The body writes every register but HL (an opaque template), so
		// the caller must save what it keeps live in them.
		b.Insts = []*Inst{{Op: OpMove, Dst: 302, Src: [2]Reg{301, 0}, Ty: TyU16, Cls: ClassPair},
			{Op: OpAsm, Asm: &AsmExtra{Template: "LD BC, 0\nLD DE, 0\nLD IX, 0\nLD IY, 0\nXOR A", Clobbers: ClassSet(^uint32(0) >> 1)}}}
		b.Term = &TermRet{Vals: []Reg{302}}
		return g
	}
	all := map[string]bool{}
	for k := range allCallWrites {
		all[k] = true
	}
	for _, a := range invPairs {
		for _, d := range []string{"HL", "DE", "IX", "mem"} {
			g := callee()
			addRow("call arg/result (callee HL->HL)", a+" -> "+d, invProbe{
				params: []invHome{{1, TyU16, ClassPair, a}},
				temps:  []invHome{{2, TyU16, ClassPair, d}},
				insts:  []*Inst{{Op: OpCall, Dst: 2, Sym: "callee", Args: []Reg{1}, Ty: TyU16, Cls: ClassPair}},
				result: []Reg{2},
				callee: g, writes: all,
			})
		}
	}
	for _, v := range []string{"HL", "DE", "BC", "IX", "IY", "mem", "C", "IXL"} {
		var ty Ty = TyU16
		cls := ClassPair
		if len(v) == 1 || strings.HasPrefix(v, "IX") && len(v) == 3 {
			ty, cls = TyU8, ClassGeneral
		}
		g := callee()
		addRow("live across call (callee writes all)", v+" "+invTyName(ty), invProbe{
			params: []invHome{{1, TyU16, ClassPair, "HL"}, {4, ty, cls, v}},
			temps:  []invHome{{2, TyU16, ClassPair, "HL"}},
			insts:  []*Inst{{Op: OpCall, Dst: 2, Sym: "callee", Args: []Reg{1}, Ty: TyU16, Cls: ClassPair}},
			result: []Reg{2, 4},
			callee: g, writes: all,
		})
	}
	return rows
}

// TestPriceInventory writes the table to the file MZ_PRICE_INVENTORY names
// (skipped otherwise).
func TestPriceInventory(t *testing.T) {
	out := os.Getenv("MZ_PRICE_INVENTORY")
	if out == "" {
		t.Skip("set MZ_PRICE_INVENTORY=FILE to write the eZ80 price inventory")
	}
	var lines []string
	var texts strings.Builder
	type agg struct{ emit, charge map[invContext]int }
	for _, r := range invProbes() {
		res := invRun(r.group, r.row, r.p)
		e := map[invContext]string{}
		c := map[invContext]string{}
		for _, x := range res {
			if x.err != nil {
				e[x.ctx] = "ERR"
				fmt.Fprintf(&texts, "## %s | %s | %s: %v\n", r.group, r.row, x.ctx, x.err)
				continue
			}
			e[x.ctx] = fmt.Sprint(x.emit)
			c[x.ctx] = fmt.Sprintf("%.2f", float64(x.charge4)/allocUnitsPerCycle)
			fmt.Fprintf(&texts, "## %s | %s | %s: %d cycles, charged %.2f\n%s\n", r.group, r.row, x.ctx, x.emit, float64(x.charge4)/allocUnitsPerCycle, invBody(x.text))
		}
		lines = append(lines, fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s", r.group, r.row, e[ctxDead], e[ctxLive], e[ctxFull], c[ctxDead], c[ctxLive], c[ctxFull]))
	}
	sort.SliceStable(lines, func(i, j int) bool { return false })
	head := "group\trow\temit_dead\temit_live\temit_full\tcharge_dead\tcharge_live\tcharge_full\n"
	if err := os.WriteFile(out, []byte(head+strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out+".asm", []byte(texts.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// invBody is the probe function's instructions, one line, without comments.
func invBody(text string) string {
	var out []string
	in := false
	for _, l := range strings.Split(text, "\n") {
		s := strings.TrimSpace(l)
		if s == "probe:" {
			in = true
			continue
		}
		if !in || s == "" || strings.HasPrefix(s, ";") {
			continue
		}
		if strings.HasSuffix(s, ":") && !strings.HasPrefix(s, ".") {
			break
		}
		if i := strings.Index(s, ";"); i >= 0 {
			s = strings.TrimSpace(s[:i])
		}
		out = append(out, s)
	}
	return "    " + strings.Join(out, " / ")
}

// TestEZ80CopyFormsMatchEmitter: the allocator's copy price (copyForms on
// TargetEZ80, ADR 0056 decision 3) is what the emitter emits for that copy
// when the source dies at it, for every register pair-to-pair copy of a word
// and of a pointer and every byte copy that touches an index half.
func TestEZ80CopyFormsMatchEmitter(t *testing.T) {
	for _, r := range invProbes() {
		var from, to string
		if _, err := fmt.Sscanf(strings.Replace(r.row, "->", " ", 1), "%s %s", &from, &to); err != nil {
			continue
		}
		switch {
		case r.group == "pair copy u16":
			// (the probe's pointer rows store into word globals, whose
			// padding makes the upper byte dead: they measure a word copy)
		case r.group == "byte move" && (strings.HasPrefix(from, "I") || strings.HasPrefix(to, "I")):
		case r.group == "word shl 1":
			from, to = strings.Fields(r.row)[0], strings.Fields(r.row)[2]
			if from != to {
				continue
			}
			res := invRun(r.group, r.row, r.p)
			seq, _ := shiftForms(to, 1)
			c, _ := TargetEZ80.SeqCost(seq...)
			if res[0].emit != c.T {
				t.Errorf("%s %s: emitted %d cycles, priced %d\n%s", r.group, r.row, res[0].emit, c.T, invBody(res[0].text))
			}
			continue
		default:
			continue
		}
		if from == "mem" || to == "mem" {
			continue
		}
		if r.group == "word shl 1" {
			continue
		}
		res := invRun(r.group, r.row, invProbe{params: r.p.params, temps: r.p.temps, insts: r.p.insts, result: r.p.result})
		width := r.p.params[0].ty.Width()
		price, ok := TargetEZ80.copyPrice(invLoc(from, 1, "probe"), invLoc(to, 2, "probe"), width)
		if !ok {
			t.Errorf("%s %s: no copy price", r.group, r.row)
			continue
		}
		if got := res[0].emit; got*allocUnitsPerCycle != price || res[0].err != nil {
			t.Errorf("%s %s: emitted %d cycles (%v), priced %d\n%s", r.group, r.row, got, res[0].err, price/allocUnitsPerCycle, invBody(res[0].text))
		}
	}
}

// invZ80TStates emits the probe module for the Z80 and sums the T-states of
// probe's straight-line body (the Z80 rows have no branch).
func invZ80TStates(m *Module, ar *AllocResult) (int, string, error) {
	text, err := Z80Codegen(m, ar, Z80CodegenOptions{Target: TargetZ80})
	if err != nil {
		return 0, text, err
	}
	in, total := false, 0
	for _, l := range strings.Split(text, "\n") {
		s := strings.TrimSpace(l)
		if s == "probe:" {
			in = true
			continue
		}
		if !in {
			continue
		}
		if strings.HasSuffix(s, ":") && !strings.HasPrefix(s, ".") && !strings.HasPrefix(s, ";") {
			break
		}
		p, _ := z80TStates(l)
		total += p
	}
	return total, text, nil
}

// TestPriceInventoryZ80 is TestPriceInventory for the Z80 (T-states summed
// statically; the allocator charge is the Z80 speed table without the eZ80
// frequency, affinity and target-price terms). MZ_PRICE_INVENTORY_Z80=FILE.
func TestPriceInventoryZ80(t *testing.T) {
	out := os.Getenv("MZ_PRICE_INVENTORY_Z80")
	if out == "" {
		t.Skip("set MZ_PRICE_INVENTORY_Z80=FILE to write the Z80 price inventory")
	}
	ct := Z80CostTable{Target: TargetZ80, ShiftCarryPreference: true}
	var lines []string
	var texts strings.Builder
	for _, r := range invProbes() {
		if r.p.branch != nil || r.p.callee != nil || r.group == "word mul" || r.group == "word add const 3" {
			continue
		}
		var e, c []string
		for _, ctx := range invContexts {
			m, f, ar := invBuild(r.p, ctx, false)
			mb, fb, arb := invBuild(r.p, ctx, true)
			cyc, text, err := invZ80TStates(m, ar)
			base, _, errb := invZ80TStates(mb, arb)
			if err != nil || errb != nil {
				e, c = append(e, "ERR"), append(c, "")
				fmt.Fprintf(&texts, "## %s | %s | %s: %v %v\n", r.group, r.row, ctx, err, errb)
				continue
			}
			ch := pbqpAssignmentCost(f, ct, ar) - pbqpAssignmentCost(fb, ct, arb)
			e, c = append(e, fmt.Sprint(cyc-base)), append(c, fmt.Sprint(ch))
			fmt.Fprintf(&texts, "## %s | %s | %s: %d T, charged %d\n%s\n", r.group, r.row, ctx, cyc-base, ch, invBody(text))
		}
		lines = append(lines, strings.Join(append(append([]string{r.group, r.row}, e...), c...), "\t"))
	}
	head := "group\trow\temit_dead\temit_live\temit_full\tcharge_dead\tcharge_live\tcharge_full\n"
	if err := os.WriteFile(out, []byte(head+strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out+".asm", []byte(texts.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
