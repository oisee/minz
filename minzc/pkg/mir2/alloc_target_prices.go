package mir2

import "github.com/minz/minzc/pkg/z80timing"

// allocPrices are the allocator's prices for the emitter sequences a home
// choice triggers (ADR 0056 decision 3): a byte or pair round trip through a
// memory home, one copy between two register pairs, the save/restore of a
// pair or index register around a call, the snapshot of a memory home at a
// re-entrant call, and the save/restore of a pair around a multiply.
// Units are Z80 T-states; for a target with its own cycle prices they are
// allocUnitsPerCycle per cycle, so a register move (LD r,r') costs 4 on both
// and the PBQP terms that stay in Z80 units remain comparable.
type allocPrices struct {
	MemByte, MemPair            int
	PairCopy                    int // 0: a byte move per byte (copyCost)
	CallSavePair, CallSaveIndex int
	CallSnapshot                int
	MulStage                    int
}

// z80AllocPrices are the numbers the allocator has always used.
var z80AllocPrices = allocPrices{
	MemByte:       z80timing.MemRoundTrip8,
	MemPair:       z80timing.MemRoundTrip8,
	CallSavePair:  callSavePairCost,
	CallSaveIndex: callSaveIndexCost,
	CallSnapshot:  callSnapshotCost,
	MulStage:      ADLWideMulClobberCost,
}

// allocUnitsPerCycle converts target cycles to allocator units: LD r,r' is
// 4 T-states on the Z80 and 1 cycle on the eZ80.
const allocUnitsPerCycle = 4

// allocPricesFor derives the prices from the target's own form costs, or
// reports false when the target prices its base forms as the Z80 does.
func (t *Target) allocPricesFor() (allocPrices, bool) {
	if t == nil {
		return allocPrices{}, false
	}
	if _, own := t.costs[FormLDrr]; !own {
		return allocPrices{}, false
	}
	u := func(seq ...FormCount) int {
		c, _ := t.SeqCost(seq...)
		return c.T * allocUnitsPerCycle
	}
	pushPop := u(FormCount{FormPUSHrr, 1}, FormCount{FormPOPrr, 1})
	return allocPrices{
		MemByte:       u(FormCount{FormLDAnn, 1}, FormCount{FormLDnnA, 1}),
		MemPair:       u(FormCount{FormLDHLnn, 1}, FormCount{FormLDnnHL, 1}),
		PairCopy:      pushPop, // ADL pair copies go through the stack
		CallSavePair:  pushPop,
		CallSaveIndex: u(FormCount{FormPUSHIX, 1}, FormCount{FormPOPIX, 1}),
		// PUSH HL / LD HL,(nn) / EX (SP),HL and back, as callSnapshotCost.
		CallSnapshot: 2 * u(FormCount{FormPUSHrr, 1}, FormCount{FormLDHLnn, 1}, FormCount{FormLDrIXd, 1}),
		MulStage:     pushPop, // PUSH/POP of a live pair around MLT
	}, true
}

// TargetCostParts selects the allocator terms priced in the target's own
// cycles; the others keep the Z80 numbers.
type TargetCostParts uint8

const (
	// CostMemHomes: the round trip through a memory home.
	CostMemHomes TargetCostParts = 1 << iota
	// CostCallSaves: saving a register home around a call, and the
	// snapshot of a memory home at a re-entrant call.
	CostCallSaves
	// CostPairCopies: a copy between two register pairs (PUSH/POP in ADL).
	CostPairCopies
	// CostMulStage: the PUSH/POP of a home live across a multiply the
	// emitter stages through MLT (marked wide multiplies and word OpMul).
	CostMulStage

	// CostAllParts is every part (the full experiment of stage B step 4).
	CostAllParts = CostMemHomes | CostCallSaves | CostPairCopies | CostMulStage
)

// prices returns the table's allocator prices: the target's own for the
// parts TargetCosts names (when the target has its own prices), the Z80
// numbers for the rest; own reports whether any part is the target's.
func (ct Z80CostTable) prices() (p allocPrices, own bool) {
	p = z80AllocPrices
	if ct.TargetCosts == 0 {
		return p, false
	}
	t, ok := ct.Target.allocPricesFor()
	if !ok {
		return p, false
	}
	if ct.TargetCosts&CostMemHomes != 0 {
		p.MemByte, p.MemPair = t.MemByte, t.MemPair
	}
	if ct.TargetCosts&CostCallSaves != 0 {
		p.CallSavePair, p.CallSaveIndex, p.CallSnapshot = t.CallSavePair, t.CallSaveIndex, t.CallSnapshot
	}
	if ct.TargetCosts&CostPairCopies != 0 {
		p.PairCopy = t.PairCopy
	}
	if ct.TargetCosts&CostMulStage != 0 {
		p.MulStage = t.MulStage
	}
	return p, true
}

// targetMemCost re-prices the memory round trip inside a Z80 memory-home
// cost c (which includes z80timing.MemRoundTrip8) with the target's own.
func targetMemCost(c int, cls RegClass, p allocPrices) int {
	mem := p.MemByte
	if cls == ClassPair || cls == ClassDWord {
		mem = p.MemPair
	}
	return c - z80timing.MemRoundTrip8 + mem
}

// CostHalfCopies and CostWordCopies: a copy-affinity edge between two
// register homes costs the sequence the eZ80 emitter emits for that copy
// (copyForms), per direction, instead of a register move per byte: byte
// copies (an index half meeting H, L or the other index pair goes through
// the shadow A, 5-6 cycles) and word/pointer copies between pairs. Only
// targets whose forms are priced in their own cycles have them. Measured
// on the eZ80 (ADR 0056, "Decision 3 status"): byte copies pay and are on
// by default; word copies help the measured-profile build but not every
// static one and stay opt-in.
const (
	CostHalfCopies TargetCostParts = 1 << 4
	CostWordCopies TargetCostParts = 1 << 6
)

// CostShiftHomes: the result of a word left shift by 1..4 is charged the
// shift's price in each register home relative to HL (shiftForms).
// Measured and rejected as a default: see ADR 0056 "Decision 3 status".
const CostShiftHomes TargetCostParts = 1 << 5

// copyForms is the sequence the emitter (emitMov, emitLD8) and the ADL text
// pass (adlLocalRewrites) produce for one copy of a value of the given width
// from home `from` to home `to`, when the source dies at the copy — the only
// copies that carry an affinity edge, since the two values do not interfere.
// It is the single description of those sequences for the allocator; the
// inventory test (TestPriceInventory) and TestEZ80CopyFormsMatchEmitter check
// it against what the emitter really emits. ok is false for a home it does
// not describe (memory, shadow, flags); the caller keeps its own price.
//
// Word values (9..16 bits) and wide ones (17..24 bits: pointers in ADL):
//   - HL <-> DE: EX DE,HL (the source is dead).
//   - IX/IY -> any pair: LEA rr,IX+0.
//   - between BC and HL/DE: a word is two byte loads (the text pass turns
//     the emitter's PUSH/POP into them when the destination's upper byte is
//     dead, as it is for a word stored, compared or used by byte operations;
//     a later 24-bit read keeps the PUSH/POP); a pointer (all 24 bits)
//     stays PUSH/POP.
//   - a word HL -> IX/IY: EX DE,HL / LD IXH,D / LD IXL,E / EX DE,HL; DE/BC
//     -> IX/IY: two prefixed byte loads. A wide value needs all 24 bits:
//     PUSH rr / POP IX.
//
// Bytes: LD r,r'; a DD/FD-prefixed load when one side is an index half and
// the other A..E; through the shadow A (EX AF,AF' / LD A,src / LD dst,A /
// EX AF,AF') when an index half meets H or L or a half of the other index
// pair (the prefix would substitute H/L).
func copyForms(from, to string, width int) ([]FormCount, bool) {
	if from == to {
		return nil, true
	}
	index := func(r string) bool { return r == "IX" || r == "IY" }
	primary := func(r string) bool { return r == "HL" || r == "DE" || r == "BC" }
	if width > 8 {
		if !(index(from) || primary(from)) || !(index(to) || primary(to)) {
			return nil, false
		}
		switch {
		case from == "HL" && to == "DE" || from == "DE" && to == "HL":
			return []FormCount{{FormEXDEHL, 1}}, true
		case index(from):
			return []FormCount{{FormLEA, 1}}, true
		case primary(to) && width > 16:
			return []FormCount{{FormPUSHrr, 1}, {FormPOPrr, 1}}, true
		case primary(to):
			return []FormCount{{FormLDrr, 2}}, true
		case width > 16:
			return []FormCount{{FormPUSHrr, 1}, {FormPOPIX, 1}}, true
		case from == "HL":
			return []FormCount{{FormEXDEHL, 2}, {FormLDrIXH, 2}}, true
		default:
			return []FormCount{{FormLDrIXH, 2}}, true
		}
	}
	half := func(r string) bool { return r == "IXH" || r == "IXL" || r == "IYH" || r == "IYL" }
	reg8 := func(r string) bool {
		switch r {
		case "A", "B", "C", "D", "E", "H", "L":
			return true
		}
		return false
	}
	if !(half(from) || reg8(from)) || !(half(to) || reg8(to)) {
		return nil, false
	}
	hl := func(r string) bool { return r == "H" || r == "L" }
	switch {
	case reg8(from) && reg8(to):
		return []FormCount{{FormLDrr, 1}}, true
	case half(from) && half(to) && from[:2] == to[:2]:
		return []FormCount{{FormLDrIXH, 1}}, true
	case half(from) && half(to):
		return []FormCount{{FormEXAF, 2}, {FormLDrIXH, 2}}, true
	case hl(from) || hl(to):
		return []FormCount{{FormEXAF, 2}, {FormLDrIXH, 1}, {FormLDrr, 1}}, true
	}
	return []FormCount{{FormLDrIXH, 1}}, true
}

// copyPrice is copyForms priced in allocator units on t, or false when t
// has no own cycle prices or copyForms does not describe the homes.
func (t *Target) copyPrice(from, to PhysLoc, width int) (int, bool) {
	if t == nil || from.Kind == LocMem || to.Kind == LocMem {
		return 0, false
	}
	if _, own := t.costs[FormLDrr]; !own {
		return 0, false
	}
	seq, ok := copyForms(from.Name, to.Name, width)
	if !ok {
		return 0, false
	}
	c, ok := t.SeqCost(seq...)
	return c.T * allocUnitsPerCycle, ok
}

// shiftForms is the sequence the emitter produces for a word left shift by
// k (1..4) whose result is in home `home` and whose operand is already
// there (genShift; a copy into the home is the copy edge's price): ADD HL,HL
// per bit in HL, ADD IX,IX in an index pair, SLA lo / RL hi in DE or BC.
func shiftForms(home string, k int) ([]FormCount, bool) {
	switch home {
	case "HL":
		return []FormCount{{FormADDHLrr, k}}, true
	case "IX", "IY":
		return []FormCount{{FormADDIXrr, k}}, true
	case "DE", "BC":
		return []FormCount{{FormSRLr, 2 * k}}, true
	}
	return nil, false
}

// applyWordShiftHomeCosts adds to the result of every word left shift by a
// constant 1..4 the price of the shift in each register home relative to HL
// (shiftForms on the target, CostShiftHomes): the class costs price every
// primary pair alike, while the shift costs 1 cycle per bit in HL and 4 in
// DE or BC.
func applyWordShiftHomeCosts(f *Func, states map[Reg]*regState, locs []PhysLoc, weights map[string]int, t *Target) {
	consts := map[Reg]int64{}
	for _, b := range f.Blocks {
		for _, x := range b.Insts {
			if x.Op == OpConst {
				consts[x.Dst] = x.Imm
			}
		}
	}
	price := func(home string, k int) (int, bool) {
		seq, ok := shiftForms(home, k)
		if !ok {
			return 0, false
		}
		c, ok := t.SeqCost(seq...)
		return c.T * allocUnitsPerCycle, ok
	}
	for _, b := range f.Blocks {
		w := 1
		if weights != nil && weights[b.Label] > 0 {
			w = weights[b.Label]
		}
		for _, x := range b.Insts {
			k, ok := consts[x.Src[1]]
			if x.Op != OpShl || x.Ty == nil || x.Ty.Width() != 16 || !ok || k < 1 || k > 4 || states[x.Dst] == nil {
				continue
			}
			base, _ := price("HL", int(k))
			cv := states[x.Dst].costs
			for i, l := range locs {
				if cv[i] >= InfCost {
					continue
				}
				if c, ok := price(l.Name, int(k)); ok && c > base {
					cv[i] = min(cv[i]+(c-base)*w, InfCost-1)
				}
			}
		}
	}
}
