package wcet

import "github.com/minz/minzc/pkg/z80effects"

// allRegisters is every resource of the effect model.
const allRegisters = z80effects.A | z80effects.F | z80effects.BC | z80effects.DE | z80effects.HL |
	z80effects.IX | z80effects.IY | z80effects.I | z80effects.R | z80effects.SP |
	z80effects.AFAlt | z80effects.BCAlt | z80effects.DEAlt | z80effects.HLAlt

// allFlags are the flag bits a condition or a carry-in can observe.
const allFlags byte = 0xd7

// liveIn returns, for each instruction of f, the registers that may be read
// before they are written on some path from it (F counts as one register).
// retLive is live after a RET of f; every other way out of the function (a
// tail call, an indirect jump, an unknown instruction) keeps everything
// live. Pruned arms (Facts.FlagPrune) are not paths.
func (a *analyzer) liveIn(f *Func, retLive z80effects.Registers) map[int]z80effects.Registers {
	if m, ok := a.live[f]; ok {
		return m
	}
	if a.live == nil {
		a.live = map[*Func]map[int]z80effects.Registers{}
	}
	nodes := a.reach(f)
	type useDef struct{ use, def z80effects.Registers }
	ud := map[int]useDef{}
	for _, pc := range nodes {
		n := a.p.Nodes[pc]
		e, ok := a.effect(n)
		switch {
		case !ok, n.Instr.Kind == Call, n.Instr.Kind == CallCC, n.Instr.Kind == Restart:
			ud[pc] = useDef{use: allRegisters}
		default:
			def := e.Writes
			// A partial flag write keeps the other flags: F stays live.
			if e.FlagsWrite&allFlags != allFlags {
				def &^= z80effects.F
			}
			if n.Instr.Conditional() {
				def &^= e.Writes &^ z80effects.SP // only SP changes on the taken arm of RET cc
			}
			use := e.Reads
			if e.FlagsRead != 0 {
				use |= z80effects.F
			}
			ud[pc] = useDef{use: use, def: def}
		}
	}
	in := map[int]z80effects.Registers{}
	for changed := true; changed; {
		changed = false
		for i := len(nodes) - 1; i >= 0; i-- {
			pc := nodes[i]
			n := a.p.Nodes[pc]
			var out z80effects.Registers
			for _, e := range a.raw(f, n) {
				switch {
				case e.to >= 0:
					out |= in[e.to]
				case n.Instr.Kind == Ret || n.Instr.Kind == RetCC && e.callee < 0:
					out |= retLive
				default:
					out |= allRegisters
				}
			}
			u := ud[pc]
			v := u.use | out&^u.def
			if sw, ok := bankSwap(n); ok {
				// EXX and EX AF,AF' move values between the banks: what is
				// live after them is live before them in the other bank.
				v = swapBanks(out, sw)
			}
			if v != in[pc] {
				in[pc] = v
				changed = true
			}
		}
	}
	a.live[f] = in
	return in
}

// bankSwap reports EXX (0xD9) and EX AF,AF' (0x08) and which pairs they
// exchange with the alternate set.
func bankSwap(n *Node) (z80effects.Registers, bool) {
	if len(n.Bytes) != 1 {
		return 0, false
	}
	switch n.Bytes[0] {
	case 0xd9:
		return z80effects.BC | z80effects.DE | z80effects.HL, true
	case 0x08:
		return z80effects.AF, true
	}
	return 0, false
}

// bankPairs maps each main register to its alternate.
var bankPairs = []struct{ main, alt z80effects.Registers }{
	{z80effects.A, z80effects.AAlt}, {z80effects.F, z80effects.FAlt},
	{z80effects.B, z80effects.BAlt}, {z80effects.C, z80effects.CAlt},
	{z80effects.D, z80effects.DAlt}, {z80effects.E, z80effects.EAlt},
	{z80effects.H, z80effects.HAlt}, {z80effects.L, z80effects.LAlt},
}

// swapBanks exchanges, in r, the main and alternate registers of the pairs
// in which.
func swapBanks(r, which z80effects.Registers) z80effects.Registers {
	out := r
	for _, p := range bankPairs {
		if which&p.main == 0 {
			continue
		}
		out &^= p.main | p.alt
		if r&p.main != 0 {
			out |= p.alt
		}
		if r&p.alt != 0 {
			out |= p.main
		}
	}
	return out
}
