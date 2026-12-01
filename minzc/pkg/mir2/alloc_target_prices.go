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
