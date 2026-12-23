package mir2

import "github.com/minz/minzc/pkg/z80effects"

// Inline-asm clobber constraints.
//
// An inline-asm template writes whatever physical registers its text names;
// the lowerer reduces that to Asm.Clobbers.  A value that has to survive the
// block therefore cannot be homed in a register the template overwrites, or
// the template silently destroys it.  Stack and memory slots are never
// constrained — a template writes registers, and they are what keeps a
// function that clobbers everything allocatable.

// asmAvoid is what an inline-asm block can overwrite, for a value live across
// it. When the template can be analysed it is the physical registers the text
// writes (writes), and exactly the homes made of them are excluded: a value
// stays in B across `LD A,(x) / OUT (0xFE),A`. Otherwise it is the declared
// class set (classes), which excludes every home any of its classes could use.
type asmAvoid struct {
	classes ClassSet
	writes  z80effects.Registers
}

func (a asmAvoid) empty() bool { return a.classes.Empty() && a.writes == 0 }

// asmAvoidOf is the asmAvoid of one OpAsm instruction.
func asmAvoidOf(inst *Inst) asmAvoid {
	if inst.Op != OpAsm || inst.Asm == nil {
		return asmAvoid{}
	}
	if writes, ok := inst.Asm.EffectiveWrites(); ok {
		return asmAvoid{writes: writes}
	}
	return asmAvoid{classes: inst.Asm.Clobbers}
}

// asmAvoidsLoc reports whether loc can be overwritten by the asm blocks a value
// is live across.
func asmAvoidsLoc(ct CostTable, a asmAvoid, loc PhysLoc) bool {
	return locHomesClobbers(ct, a.classes, loc) || locWrittenBy(a.writes, loc)
}

// locWrittenBy reports whether a home shares a physical register with writes.
// A home this function does not know is treated as written.
func locWrittenBy(writes z80effects.Registers, loc PhysLoc) bool {
	if writes == 0 {
		return false
	}
	var regs z80effects.Registers
	switch loc.Kind {
	case LocReg, LocIXY, LocIXY8:
		regs = z80effects.Register(loc.Name)
	case LocShadow:
		switch loc.Name {
		case "A'":
			regs = z80effects.AAlt
		case "B'":
			regs = z80effects.BAlt
		case "C'":
			regs = z80effects.CAlt
		case "D'":
			regs = z80effects.DAlt
		case "E'":
			regs = z80effects.EAlt
		case "H'":
			regs = z80effects.HAlt
		case "L'":
			regs = z80effects.LAlt
		}
	case LocDWord:
		switch loc.Name {
		case "HL":
			regs = z80effects.HL | z80effects.HLAlt
		case "DE":
			regs = z80effects.DE | z80effects.DEAlt
		case "BC":
			regs = z80effects.BC | z80effects.BCAlt
		}
	case LocFlag:
		regs = z80effects.F
	case LocStack:
		// A frame slot is unsafe only when the template moves SP.
		regs = z80effects.SP
	case LocMem, LocRemat:
		// No template writes absolute memory the allocator owns.
		return false
	}
	if regs == 0 {
		return true
	}
	return writes&regs != 0
}

// asmClobberAvoid returns, per virtual register, what the inline-asm blocks it
// is live across can overwrite (see asmAvoid): locations that cannot hold it because it is live across an inline-asm block that
// clobbers them.  "Live across" means read after the block: the backward walk
// below holds exactly that set when it reaches the instruction.
//
// A register defined *by* the block is not live across it, so the walk removes
// the definition before recording — an asm result must keep the home its
// (ret REG) class asks for.
//
// A block that produces no result register can only affect the program through
// the registers it is given, so its inputs are in-out: the template's write to
// the input's own register is how the value escapes, not a clobber of it.  A
// block with a declared result has a declared output, and every other register
// it writes is a clobber its inputs must survive too.
func asmClobberAvoid(f *Func, lr *LivenessResult) map[Reg]asmAvoid {
	if lr == nil || !funcHasAsm(f) {
		return nil
	}
	avoid := make(map[Reg]asmAvoid)
	record := func(r Reg, a asmAvoid) {
		s := avoid[r]
		s.classes |= a.classes
		s.writes |= a.writes
		avoid[r] = s
	}
	for bi, b := range f.Blocks {
		live := lr.LiveOut[bi].Clone()
		if b.Term != nil {
			for _, r := range b.Term.termUses() {
				live.Add(r)
			}
		}
		for ii := len(b.Insts) - 1; ii >= 0; ii-- {
			inst := b.Insts[ii]
			live.Remove(inst.Dst)
			for _, r := range inst.ExtraRets {
				live.Remove(r)
			}
			if clobbers := asmAvoidOf(inst); inst.Op == OpAsm && !clobbers.empty() {
				inOut := inst.Dst == NoReg
				for _, r := range inst.Asm.Ins {
					if inOut {
						live.Remove(r)
					}
				}
				live.Each(func(r Reg) { record(r, clobbers) })
				for _, r := range inst.Asm.Ins {
					if inOut {
						live.Add(r)
					}
				}
			}
			for _, r := range inst.Uses() {
				live.Add(r)
			}
		}
	}
	if len(avoid) == 0 {
		return nil
	}
	return avoid
}

// locHomesClobbers reports whether loc can hold a value of a class in
// clobbers.  A clobber set names register classes, so a location is unsafe
// when it is a legal home for any of them.  Absolute memory is the one home no
// template can touch, which is what keeps a block declaring (clob all)
// allocatable; a frame slot is only unsafe when the template moves SP.
func locHomesClobbers(ct CostTable, clobbers ClassSet, loc PhysLoc) bool {
	switch loc.Kind {
	case LocStack:
		return clobbers.Has(ClassStack)
	case LocMem:
		return false
	}
	for c := RegClass(0); c < classCount; c++ {
		if clobbers.Has(c) && ct.Cost(c, loc) < InfCost {
			return true
		}
	}
	return false
}

// applyAsmClobberCosts excludes every clobbered location from the cost vector
// of each register that is live across the block, so PBQP prefers — and, when
// nothing else is legal, spills — rather than assigning a register the
// template will overwrite.
func applyAsmClobberCosts(f *Func, lr *LivenessResult, states map[Reg]*regState, locs []PhysLoc, ct CostTable) {
	avoid := asmClobberAvoid(f, lr)
	if avoid == nil {
		return
	}
	for r, clobbers := range avoid {
		state := states[r]
		if state == nil {
			continue
		}
		for i, loc := range locs {
			if asmAvoidsLoc(ct, clobbers, loc) {
				state.costs[i] = InfCost
			}
		}
	}
}
