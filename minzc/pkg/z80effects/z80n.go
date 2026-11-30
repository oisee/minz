package z80effects

// Z80N (ZX Spectrum Next) instructions the compiler emits for the z80n
// target (pkg/z80n). The text alone says whether a line is Z80N: these
// spellings are not Z80 instructions, so plain Z80 text never reaches them.
// Carry after ADD rr,A is undefined on some cores (pkg/z80n REFERENCE.md Z1):
// it is a write of C, never a guarantee.

// z80nEffect returns the effect of a Z80N line, ok=false when it is not one.
func z80nEffect(op string, args []string) (Effect, bool) {
	e := Effect{Known: true}
	pair := func(s string) bool { return s == "HL" || s == "DE" || s == "BC" }
	switch {
	case op == "MUL" && (len(args) == 0 || len(args) == 2 && args[0] == "D" && args[1] == "E"):
		e.Reads |= DE
		e.Writes |= DE
	case op == "ADD" && len(args) == 2 && pair(args[0]) && args[1] == "A":
		e.Reads |= Register(args[0]) | A
		e.Writes |= Register(args[0])
		e.flags(0, 0x01)
	case op == "ADD" && len(args) == 2 && pair(args[0]) && !indirect(args[1]) && Register(args[1]) == 0 && !pairOperand(args[1]):
		// ADD rr,nn: no flags.
		e.Reads |= Register(args[0])
		e.Writes |= Register(args[0])
	case (op == "BSLA" || op == "BSRA" || op == "BSRL" || op == "BSRF" || op == "BRLC") && len(args) == 2 && args[0] == "DE" && args[1] == "B":
		e.Reads |= DE | B
		e.Writes |= DE
	case op == "TEST" && len(args) == 1 && Register(args[0]) == 0 && !indirect(args[0]):
		e.Reads |= A
		e.flags(0, 0xff)
	case (op == "SWAPNIB" && len(args) == 0) || (op == "MIRROR" && (len(args) == 0 || len(args) == 1 && args[0] == "A")):
		e.Reads |= A
		e.Writes |= A
	case op == "SETAE" && len(args) == 0:
		e.Reads |= E
		e.Writes |= A
	case op == "PIXELAD" && len(args) == 0:
		e.Reads |= DE
		e.Writes |= HL
	case op == "PIXELDN" && len(args) == 0:
		e.Reads |= HL
		e.Writes |= HL
	case op == "PUSH" && len(args) == 1 && Register(args[0]) == 0 && !indirect(args[0]):
		e.Reads |= SP
		e.Writes |= SP
		e.MemoryWrite = true
		e.StackDelta = -2
	default:
		return Effect{}, false
	}
	return e, true
}
