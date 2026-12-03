package mir2

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/minz/minzc/pkg/z80effects"
)

// nativeAllocaDepths proves a unique outstanding local allocation depth at each
// reachable block exit. Conditional disjoint returns are supported; unequal
// joins and allocations on cycles require a dynamic frame and are refused.
func nativeAllocaDepths(f *Func) (map[string]int, bool, error) {
	has := false
	for _, b := range f.Blocks {
		for _, i := range b.Insts {
			if i.Op == OpAlloca {
				has = true
			}
		}
	}
	depths := map[string]int{}
	if !has || f.Entry() == nil {
		return depths, has, nil
	}
	incoming := map[string]int{f.Entry().Label: 0}
	queue := []string{f.Entry().Label}
	for len(queue) > 0 {
		label := queue[0]
		queue = queue[1:]
		b := f.BlockByLabel(label)
		if b == nil {
			return nil, true, fmt.Errorf("%s: local frame missing block %s", f.Name, label)
		}
		n := incoming[label]
		for _, i := range b.Insts {
			switch i.Op {
			case OpAlloca:
				if i.Imm < 0 || i.Imm > 65535 || int64(n)+i.Imm > 65535 {
					return nil, true, fmt.Errorf("%s: invalid local frame size", f.Name)
				}
				n += int(i.Imm)
			case OpPush, OpPop:
				return nil, true, fmt.Errorf("%s: local frame with explicit stack operations unsupported", f.Name)
			case OpAsm:
				if i.Asm == nil {
					return nil, true, fmt.Errorf("%s: local frame with missing ASM contract", f.Name)
				}
				// Re-read the actual template; lexical metadata is not a
				// preservation certificate. A straight-line block with no
				// SP access cannot change the outstanding allocation depth.
				for _, effect := range z80effects.Block(i.Asm.Template) {
					if !effect.Known || effect.Flow != z80effects.Fallthrough || (effect.Reads|effect.Writes)&z80effects.SP != 0 {
						return nil, true, fmt.Errorf("%s: local frame requires known fallthrough ASM without SP access", f.Name)
					}
				}
			}
		}
		depths[label] = n
		if b.Term == nil {
			continue
		}
		for _, s := range b.Term.Successors() {
			if old, ok := incoming[s]; ok {
				if old != n {
					return nil, true, fmt.Errorf("%s: variable local frame depth at %s (%d versus %d)", f.Name, s, old, n)
				}
			} else {
				incoming[s] = n
				queue = append(queue, s)
			}
		}
	}
	return depths, true, nil
}

// stackSlot is the number of bytes one PUSH/POP/CALL/RET moves: 2 on the
// Z80, 3 in eZ80 ADL mode (ADR 0054). Every SP-relative offset into pushed
// registers is a multiple of it; within a slot the bytes are low, high and
// (ADL) upper.
func (g *z80cg) stackSlot() int {
	if g.target == nil {
		return 2
	}
	return g.target.StackSlotBytes
}

// wordStore stores a value of 16 bits or less from pair to addr: exactly two
// bytes. In ADL a plain LD (nn),rr stores three, and the .S-suffixed form is
// no substitute: LD.SIL (Mmn),rr writes to {MBASE, mn[15:0]} (UM0077 "Risks
// with Using the .SIL Suffix"; pkg/ez80emu does the same). So ADL stores by
// bytes through A, keeping A and the flags.
func (g *z80cg) wordStore(addr, pair string) string {
	if g.wide24() && g.adlWideCell(addr) {
		// a scalar 16-bit global owns a third (padding) byte in ADL, so the
		// 24-bit store is legal: bits 16-23 land in the padding. The
		// @adlpad marker tells the ADL text pass that the store reads only
		// bits 0-15 of the pair (nothing reads the padding as data).
		return fmt.Sprintf("    LD (%s), %s ; @adlpad", addr, pair)
	}
	if g.wide24() {
		return fmt.Sprintf("    PUSH AF\n    LD A, %s\n    LD (%s), A\n    LD A, %s\n    LD (%s+1), A\n    POP AF",
			lowByte(pair), addr, highByte(pair), addr)
	}
	return fmt.Sprintf("    LD (%s), %s", addr, pair)
}

// adlWordArith matches a word ADD/ADC/SBC between pairs (not SP).
var adlWordArith = regexp.MustCompile(`(?m)^(\s*)(ADD|ADC|SBC)(\s+)(HL|IX|IY)(\s*,\s*)(BC|DE|HL|IX|IY)\b`)

// adlShortWordArith gives every word ADD/ADC/SBC between pairs the .S suffix
// (ADR 0054 §3): the operation, its carry and its flags are those of the
// 16-bit values the Z80 code means, whatever bits 16-23 of the operands
// hold. Register-only, so .SIL's MBASE rule for memory writes never applies.
// Address arithmetic (z80cg.addrMode) and ADD rr,SP stay 24-bit.
// adlSelfLoad matches a byte self-load "LD r, r": a no-op on the Z80, but in
// eZ80 encoding LD B,B / LD C,C / LD D,D / LD E,E are the .SIS/.LIS/.SIL/.LIL
// suffix bytes, so ADL output must not contain them (ADR 0054).
var adlSelfLoad = regexp.MustCompile(`(?m)^\s*LD\s+([ABCDEHL])\s*,\s*([ABCDEHL])\s*(;.*)?$`)

// adlDropSelfLoads removes byte self-loads from emitted text.
func adlDropSelfLoads(s string) string {
	if !strings.Contains(s, "LD ") {
		return s
	}
	lines := strings.Split(s, "\n")
	out := lines[:0]
	for _, l := range lines {
		if m := adlSelfLoad.FindStringSubmatch(l); m != nil && m[1] == m[2] {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

func adlShortWordArith(s string) string {
	if !strings.Contains(s, "ADD") && !strings.Contains(s, "ADC") && !strings.Contains(s, "SBC") {
		return s
	}
	return adlWordArith.ReplaceAllString(s, "${1}${2}.S${3}${4}${5}${6}")
}

// z80AddressInst reports an instruction whose word arithmetic computes an
// address: a pointer-typed result or operand, or the effective address of a
// load or store.
func (g *z80cg) z80AddressInst(inst *Inst) bool {
	switch inst.Op {
	case OpLoad, OpStore, OpAddrOf, OpAlloca, OpField, OpPtrAdd, OpPtrBump:
		return true
	}
	if g.reprOfTy(inst.Ty).IsPointer() || g.reprOfTy(inst.SrcTy).IsPointer() {
		return true
	}
	// An operation on pointer operands (a pointer compare, a pointer
	// difference) is 24-bit too, whatever its result type.
	for _, r := range inst.Src {
		if g.repr(r).IsPointer() {
			return true
		}
	}
	return false
}

// emitADLExtendPair makes bits 16-23 of pair (BC or DE) the zero or sign
// extension of its 16-bit value, keeping every other register (flags are
// clobbered). ADL only; the pair's 16-bit value is unchanged.
//
//	PUSH HL / OR A / SBC HL,HL        HL = 0 (24-bit)
//	[BIT 7,hi / JR Z,l / DEC HL / l:] HL = 0 or $FFFFFF for a signed value
//	LD H,hi / LD L,lo                 HL = extended value
//	EX DE,HL  (or PUSH HL / POP BC) / POP HL
func (g *z80cg) emitADLExtendPair(pair string, signed bool) {
	saved := g.addrMode
	g.addrMode = true // SBC HL,HL must clear all 24 bits
	defer func() { g.addrMode = saved }()
	hi, lo := highByte(pair), lowByte(pair)
	// The markers delimit the widening for adlUpperPass, which removes it
	// where the pair's upper byte is already known (adl_upper.go).
	kind := "z"
	if signed {
		kind = "s"
	}
	g.emitf("    ; @adlx %s %s", pair, kind)
	defer g.emit("    ; @adlx-end")
	g.emit("    PUSH HL")
	g.emit("    OR A")
	g.emit("    SBC HL, HL") // in addrMode: 24-bit
	if signed {
		g.trampIdx++
		l := fmt.Sprintf(".adl_sext_%d", g.trampIdx)
		g.emitf("    BIT 7, %s", hi)
		g.emitf("    JR Z, %s", l)
		g.emit("    DEC HL")
		g.emit(l + ":")
	}
	g.emitf("    LD H, %s", hi)
	g.emitf("    LD L, %s", lo)
	if pair == "DE" {
		g.emit("    EX DE, HL")
	} else {
		g.emit("    PUSH HL")
		g.emitf("    POP %s", pair)
	}
	g.emit("    POP HL")
	g.invalidate(pair)
}

// INC SP preserves all return registers and comparison flags. Allocation
// pointers are no longer used after return copies have been resolved.
func (g *z80cg) emitLocalFrameCleanup(n int) {
	for range n {
		g.emit("    INC SP    ; release local frame")
	}
}

// adlWideCell reports whether sym names a global that the ADL data section
// emits as a three-byte cell: a scalar 16-bit global (not an aggregate,
// not at a fixed address, not volatile or constant) followed by one byte of
// padding, so that LD (sym),rr — which writes bits 16-23 to sym+2 — is a
// legal 16-bit store. Loads LD rr,(sym) read the padding into the
// unspecified upper byte.
func (g *z80cg) adlWideCell(sym string) bool {
	if g.mod == nil {
		return false
	}
	if g.adlWide == nil {
		g.adlWide = map[string]bool{}
		for _, gl := range g.mod.Globals {
			if adlWideGlobal(gl) {
				g.adlWide[sanitizeIdent(gl.Name)] = true
			}
		}
	}
	return g.adlWide[sym]
}

func adlWideGlobal(gl Global) bool {
	if gl.At != nil || gl.Volatile || gl.IsConst || gl.Storage != StorageNormal || len(gl.Relocs) > 0 {
		return false
	}
	switch gl.Ty.(type) {
	case *ArrayTy, *StructTy:
		return false
	}
	return ByteWidth(gl.Ty) == 2
}
