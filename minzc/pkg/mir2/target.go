package mir2

import (
	"fmt"

	"github.com/minz/minzc/pkg/z80asm"

	"github.com/minz/minzc/pkg/z80n"
	"github.com/minz/minzc/pkg/z80timing"
)

// Target describes one processor the HIR → MIR2 → PBQP → emitter pipeline
// compiles for (ADR 0056 decision 2): the register file, the pointer width,
// the instructions available beyond the Z80 base (features), the cost of the
// instruction forms the emitter chooses between, and the ABI facts. Passes
// and the emitter ask the target (Has, Cost, SeqCost); they do not test a
// backend name.
//
// Stage A of ADR 0056: TargetZ80 is exactly today's Z80 (the allocator still
// gets Z80CostTable's numbers, through AllocCostTable), TargetZ80N is the Z80
// plus the Z80N features and their costs. TargetEZ80 is described for stage
// B; the eZ80 emitter mode still runs on its ADL flag.
type Target struct {
	// Name is the CLI spelling (-b z80, -b z80n, -b ez80).
	Name string
	// CPU names the instruction set the assembler and emulator need:
	// "z80", "z80n" or "ez80".
	CPU string
	// PointerBits and PairBits are the widths of a pointer and of a register
	// pair (16 on Z80/Z80N; 24 on eZ80 ADL).
	PointerBits, PairBits int
	// Locs is the register file the allocator chooses homes from.
	Locs []PhysLoc
	// Features are the instructions available beyond the Z80 base.
	Features TargetFeature
	// StackSlotBytes is the width of a PUSH/POP slot.
	StackSlotBytes int
	// DataBytes is the space the emitter allows for global data (the 64 KB
	// address space on Z80/Z80N; Agon RAM below the stack region on eZ80).
	DataBytes int
	// Policies are the speed-profile passes measured to pay on this target
	// (each was introduced and measured for one target; see TargetPolicy).
	Policies TargetPolicy
	// costs holds the cost of the instruction forms that exist on this
	// target beyond the Z80 base (from pkg/z80n for Z80N).
	costs map[Form]InstrCost
}

// TargetFeature is one instruction group a target may have.
type TargetFeature uint32

const (
	// Z80N (ZX Spectrum Next), pkg/z80n.
	FeatMulDE         TargetFeature = 1 << iota // MUL D,E: DE = D*E
	FeatAddRegA                                 // ADD HL/DE/BC,A (A zero-extended; carry undefined)
	FeatAddRegImm                               // ADD HL/DE/BC,nn (no flags)
	FeatBarrelShiftDE                           // BSLA/BSRA/BSRL/BSRF/BRLC DE,B
	FeatTestImm                                 // TEST n: flags of AND n, A kept
	FeatPushImm                                 // PUSH nn
	FeatMirror                                  // MIRROR A
	FeatSwapnib                                 // SWAPNIB
	// eZ80 (ADR 0054); described for stage B.
	FeatMLT    // MLT rr
	FeatLEA    // LEA rr,IX/IY+d
	FeatPEA    // PEA IX/IY+d
	FeatTST    // TST A,n
	FeatWide24 // 24-bit pairs and pointers (ADL)
)

// TargetPolicy is a speed-profile pass or allocation model the pipeline
// applies only where it was measured to pay. These are decisions, not
// instruction availability: each was calibrated on one target and is off
// elsewhere until measured there (the MZ_W39_Z80 / MZ_W46_Z80 switches
// measure them on the Z80).
type TargetPolicy uint32

const (
	// PolicyLoopAwareAlloc: frequency-weighted PBQP costs, callee-first
	// allocation with proven callee writes, and spilling as a MIR rewrite
	// (W39, #368).
	PolicyLoopAwareAlloc TargetPolicy = 1 << iota
	// PolicyAccPressure: the accumulator-pressure allocation term on every
	// function (on the Z80 the variant search picks it per function).
	PolicyAccPressure
	// PolicySmallInline: small acyclic leaves are inlined (InlineSmall).
	PolicySmallInline
	// PolicyInvariantParams: loop-invariant header parameters become plain
	// values (EliminateInvariantBlockParams, W46).
	PolicyInvariantParams
)

// Applies reports whether the speed-profile policy p is enabled for the
// target. A nil target is the Z80.
func (t *Target) Applies(p TargetPolicy) bool {
	return t != nil && t.Policies&p == p
}

// Has reports whether the target has every feature in f. A nil target is the
// Z80.
func (t *Target) Has(f TargetFeature) bool {
	return t != nil && t.Features&f == f
}

// InstrCost is the cost of one instruction form: T-states on the target's
// clock (or cycles on the eZ80) and bytes.
type InstrCost struct{ T, Bytes int }

// Add returns the sum of two costs.
func (c InstrCost) Add(d InstrCost) InstrCost { return InstrCost{c.T + d.T, c.Bytes + d.Bytes} }

// Form names an instruction form the emitter may choose. The Z80 forms are
// priced from pkg/z80timing on every Z80-family target; the extension forms
// exist only on a target with the matching feature.
type Form int

const (
	FormLDrr     Form = iota // LD r,r'
	FormLDrn                 // LD r,n
	FormLDrrnn               // LD rr,nn
	FormEXDEHL               // EX DE,HL
	FormADDHLrr              // ADD HL,rr
	FormADDAA                // ADD A,A (and other ADD A,r)
	FormINCrr                // INC rr
	FormSRLr                 // SRL r / SRA r / SLA r / RL r / RR r (CB rotates)
	FormANDn                 // AND n
	FormPUSHrr               // PUSH rr
	FormPOPrr                // POP rr
	FormCALL                 // CALL nn
	FormMulDE                // MUL D,E
	FormADDrrA               // ADD HL/DE/BC,A
	FormADDrrnn              // ADD HL/DE/BC,nn
	FormBarrelDE             // BSLA/BSRA/BSRL/BSRF/BRLC DE,B
	FormTESTn                // TEST n
	FormPUSHnn               // PUSH nn
	formCount
)

var z80BaseCosts = map[Form]InstrCost{
	FormLDrr:    {z80timing.LD_r_r, 1},
	FormLDrn:    {z80timing.LD_r_n, 2},
	FormLDrrnn:  {z80timing.LD_rr_nn, 3},
	FormEXDEHL:  {z80timing.EX_DE_HL, 1},
	FormADDHLrr: {z80timing.ADD_HL_rr, 1},
	FormADDAA:   {z80timing.ADD_A_r, 1},
	FormINCrr:   {z80timing.INC_rr, 1},
	FormSRLr:    {z80timing.SRL_r, 2},
	FormANDn:    {z80timing.AND_n, 2},
	FormPUSHrr:  {z80timing.PUSH_rr, 1},
	FormPOPrr:   {z80timing.POP_rr, 1},
	FormCALL:    {z80timing.CALL_nn, 3},
}

// Cost returns the cost of an instruction form and whether the target has
// it.
func (t *Target) Cost(f Form) (InstrCost, bool) {
	if c, ok := z80BaseCosts[f]; ok {
		return c, true
	}
	if t == nil {
		return InstrCost{}, false
	}
	c, ok := t.costs[f]
	return c, ok
}

// SeqCost returns the summed cost of a sequence of forms, each repeated by
// its count; ok is false when the target lacks one of them.
func (t *Target) SeqCost(seq ...FormCount) (InstrCost, bool) {
	var sum InstrCost
	for _, fc := range seq {
		c, ok := t.Cost(fc.Form)
		if !ok {
			return InstrCost{}, false
		}
		sum.T += c.T * fc.N
		sum.Bytes += c.Bytes * fc.N
	}
	return sum, true
}

// FormCount is a form repeated N times (for SeqCost).
type FormCount struct {
	Form Form
	N    int
}

// AllocCostTable returns the per-location cost table the allocator solves
// with. Z80 and Z80N have the same register file and the same per-location
// costs, so both get Z80CostTable — the numbers the allocator used before
// targets existed. The eZ80 also allocates with it until stage B (ADR 0054
// §8, ADR 0056 decision 3).
func (t *Target) AllocCostTable() Z80CostTable { return Z80CostTable{} }

// z80nCost prices a Z80N instruction from the pkg/z80n table.
func z80nCost(op byte) InstrCost {
	in := z80n.Lookup(op)
	return InstrCost{in.T, in.Size()}
}

var (
	// TargetZ80 is the Z80: the pipeline's behaviour before targets.
	TargetZ80 = &Target{Name: "z80", CPU: "z80", PointerBits: 16, PairBits: 16, Locs: Z80PhysLocs, StackSlotBytes: 2, DataBytes: 65536}
	// TargetZ80N is the ZX Spectrum Next CPU: the Z80 plus the Z80N
	// instructions. Same registers, widths and ABI as the Z80.
	TargetZ80N = &Target{
		Name: "z80n", CPU: "z80n", PointerBits: 16, PairBits: 16, Locs: Z80PhysLocs, StackSlotBytes: 2, DataBytes: 65536,
		Features: FeatMulDE | FeatAddRegA | FeatAddRegImm | FeatBarrelShiftDE | FeatTestImm | FeatPushImm | FeatMirror | FeatSwapnib,
		costs: map[Form]InstrCost{
			FormMulDE:    z80nCost(0x30),
			FormADDrrA:   z80nCost(0x31),
			FormADDrrnn:  z80nCost(0x34),
			FormBarrelDE: z80nCost(0x28),
			FormTESTn:    z80nCost(0x27),
			FormPUSHnn:   z80nCost(0x8A),
		},
	}
	// TargetEZ80 is the eZ80 in ADL mode (ADR 0054), described for stage B.
	// Its costs are still the Z80's: the emitter's ADL mode decides eZ80 code.
	TargetEZ80 = &Target{Name: "ez80", CPU: "ez80", PointerBits: 24, PairBits: 24, Locs: Z80PhysLocs, StackSlotBytes: 3,
		DataBytes: 0x0B0000 - 0x040000, // Agon RAM below the stack region
		Features:  FeatMLT | FeatLEA | FeatPEA | FeatTST | FeatWide24,
		Policies:  PolicyLoopAwareAlloc | PolicyAccPressure | PolicySmallInline | PolicyInvariantParams}
)

// TargetByName returns the target for a backend name ("" is the Z80).
func TargetByName(name string) (*Target, error) {
	switch name {
	case "", "z80":
		return TargetZ80, nil
	case "z80n", "next":
		return TargetZ80N, nil
	case "ez80":
		return TargetEZ80, nil
	}
	return nil, fmt.Errorf("unknown target %q (z80, z80n, ez80)", name)
}

// z80nAssembler returns an assembler for Z80 text, with the Z80N extensions
// when z80n is set (a TargetZ80N product).
func z80nAssembler(z80n bool) *z80asm.Assembler {
	a := z80asm.NewAssembler()
	if z80n {
		a.SetCPUMode(z80asm.CPUModeZ80N)
	}
	return a
}
