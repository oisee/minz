// Package z80n describes the Z80N extended instruction set of the ZX Spectrum
// Next CPU: the ~30 ED-prefixed instructions the Next core adds to the Z80.
//
// The table below is the single source the assembler (pkg/z80asm), the
// disassembler (pkg/disasm), the emulator (pkg/emulator) and the compiler's
// target description (pkg/mir2 Target) take encodings, sizes, T-states and flag
// effects from. Sources and the points where they disagree are recorded in
// REFERENCE.md next to this file.
package z80n

import "strings"

// Operand says what follows the two opcode bytes ED xx.
type Operand int

const (
	OpNone    Operand = iota // ED xx
	OpImm8                   // ED xx n
	OpImm16LE                // ED xx lo hi
	OpImm16BE                // ED xx hi lo (PUSH nn only)
	OpRegImm8                // ED xx reg val (NEXTREG reg,val)
	OpReg                    // ED xx reg (NEXTREG reg,A)
)

// Size returns the instruction size in bytes for an operand shape.
func (o Operand) Size() int {
	switch o {
	case OpImm8, OpReg:
		return 3
	case OpImm16LE, OpImm16BE, OpRegImm8:
		return 4
	}
	return 2
}

// Instr is one Z80N instruction.
type Instr struct {
	// Mnemonic is the canonical spelling: the mnemonic and its fixed register
	// operands; immediates are written n / nn / reg / val.
	Mnemonic string
	Opcode   byte // the byte after ED
	Operand  Operand
	// T is the T-state count; for the repeating block forms (LDIRX, LDDRX,
	// LDPIRX) it is the count of an iteration that repeats, TLast the count
	// of the final iteration (BC reaching zero). TLast is 0 otherwise.
	T, TLast int
	// Flags lists the effect on S Z H P/V N C, one character each, in that
	// order: '-' unchanged, '*' set by the result, '0'/'1' forced, '?'
	// undefined (the emulator documents the value it produces), 'P' parity,
	// 'V' overflow (LDWS: set when D held $7F, as INC D sets it).
	Flags string
	// Barrel marks the shift/rotate group that the wiki says exists on cores
	// v2+ only.
	Barrel bool
	// Note is a one-line effect, for listings.
	Note string
}

// Table is every Z80N instruction, in opcode order. Encodings and T-states:
// wiki.specnext.dev "Extended Z80 instruction set" (read 2026-11-30), cross
// checked against wiki.specnext.dev "Z80 Instruction Table" (T-states) and
// table.specnext.dev (opcode matrix), and on 2026-12-03 against the official
// FPGA core's CPU microcode (t80n_mcode.vhd), which agrees on every encoding
// and T-state count and sets the LDIX-group flags like LDI. See REFERENCE.md.
var Table = []Instr{
	{Mnemonic: "SWAPNIB", Opcode: 0x23, T: 8, Flags: "------", Note: "A = A[3:0]:A[7:4]"},
	{Mnemonic: "MIRROR A", Opcode: 0x24, T: 8, Flags: "------", Note: "A = bit-reversed A"},
	{Mnemonic: "TEST n", Opcode: 0x27, Operand: OpImm8, T: 11, Flags: "**1P00", Note: "flags of AND n, A unchanged"},
	{Mnemonic: "BSLA DE,B", Opcode: 0x28, T: 8, Flags: "------", Barrel: true, Note: "DE = DE << (B&31)"},
	{Mnemonic: "BSRA DE,B", Opcode: 0x29, T: 8, Flags: "------", Barrel: true, Note: "DE = signed(DE) >> (B&31)"},
	{Mnemonic: "BSRL DE,B", Opcode: 0x2A, T: 8, Flags: "------", Barrel: true, Note: "DE = unsigned(DE) >> (B&31)"},
	{Mnemonic: "BSRF DE,B", Opcode: 0x2B, T: 8, Flags: "------", Barrel: true, Note: "DE = ~(unsigned(~DE) >> (B&31))"},
	{Mnemonic: "BRLC DE,B", Opcode: 0x2C, T: 8, Flags: "------", Barrel: true, Note: "DE = DE rotated left by (B&15)"},
	{Mnemonic: "MUL D,E", Opcode: 0x30, T: 8, Flags: "------", Note: "DE = D * E"},
	{Mnemonic: "ADD HL,A", Opcode: 0x31, T: 8, Flags: "-----?", Note: "HL += zero-extended A"},
	{Mnemonic: "ADD DE,A", Opcode: 0x32, T: 8, Flags: "-----?", Note: "DE += zero-extended A"},
	{Mnemonic: "ADD BC,A", Opcode: 0x33, T: 8, Flags: "-----?", Note: "BC += zero-extended A"},
	{Mnemonic: "ADD HL,nn", Opcode: 0x34, Operand: OpImm16LE, T: 16, Flags: "------", Note: "HL += nn"},
	{Mnemonic: "ADD DE,nn", Opcode: 0x35, Operand: OpImm16LE, T: 16, Flags: "------", Note: "DE += nn"},
	{Mnemonic: "ADD BC,nn", Opcode: 0x36, Operand: OpImm16LE, T: 16, Flags: "------", Note: "BC += nn"},
	{Mnemonic: "PUSH nn", Opcode: 0x8A, Operand: OpImm16BE, T: 23, Flags: "------", Note: "SP -= 2; (SP) = nn; operand big-endian"},
	{Mnemonic: "OUTINB", Opcode: 0x90, T: 16, Flags: "??????", Note: "OUT (C),(HL); HL++ (B unchanged)"},
	{Mnemonic: "NEXTREG reg,val", Opcode: 0x91, Operand: OpRegImm8, T: 20, Flags: "------", Note: "Next register reg = val"},
	{Mnemonic: "NEXTREG reg,A", Opcode: 0x92, Operand: OpReg, T: 17, Flags: "------", Note: "Next register reg = A"},
	{Mnemonic: "PIXELDN", Opcode: 0x93, T: 8, Flags: "------", Note: "HL = ULA address one pixel row down"},
	{Mnemonic: "PIXELAD", Opcode: 0x94, T: 8, Flags: "------", Note: "HL = ULA address of pixel (x=E, y=D)"},
	{Mnemonic: "SETAE", Opcode: 0x95, T: 8, Flags: "------", Note: "A = $80 >> (E&7)"},
	{Mnemonic: "JP (C)", Opcode: 0x98, T: 13, Flags: "??????", Note: "PC = (PC & $C000) + IN(C) << 6"},
	{Mnemonic: "LDIX", Opcode: 0xA4, T: 16, Flags: "--0*0-", Note: "if (HL) != A: (DE) = (HL); DE++; HL++; BC--"},
	{Mnemonic: "LDWS", Opcode: 0xA5, T: 14, Flags: "***V0-", Note: "(DE) = (HL); INC L; INC D"},
	{Mnemonic: "LDDX", Opcode: 0xAC, T: 16, Flags: "--0*0-", Note: "if (HL) != A: (DE) = (HL); DE++; HL--; BC--"},
	{Mnemonic: "LDIRX", Opcode: 0xB4, T: 21, TLast: 16, Flags: "--0*0-", Note: "repeat LDIX while BC != 0"},
	{Mnemonic: "LDPIRX", Opcode: 0xB7, T: 21, TLast: 16, Flags: "--0*0-", Note: "t = (HL&$FFF8 | E&7); if t != A: (DE) = t; DE++; BC--; repeat while BC != 0"},
	{Mnemonic: "LDDRX", Opcode: 0xBC, T: 21, TLast: 16, Flags: "--0*0-", Note: "repeat LDDX while BC != 0"},
}

var byOpcode = func() map[byte]*Instr {
	m := make(map[byte]*Instr, len(Table))
	for i := range Table {
		m[Table[i].Opcode] = &Table[i]
	}
	return m
}()

// Lookup returns the Z80N instruction with opcode ED op, or nil when ED op is
// not a Z80N extension.
func Lookup(op byte) *Instr { return byOpcode[op] }

// Name returns the mnemonic word (first token) of an instruction.
func (in *Instr) Name() string {
	if i := strings.IndexByte(in.Mnemonic, ' '); i >= 0 {
		return in.Mnemonic[:i]
	}
	return in.Mnemonic
}

// Size returns the instruction size in bytes.
func (in *Instr) Size() int { return in.Operand.Size() }

// IsMnemonic reports whether word is the mnemonic of a Z80N-only instruction
// (ADD, PUSH and JP are shared with the Z80 and are not reported).
func IsMnemonic(word string) bool {
	switch strings.ToUpper(word) {
	case "SWAPNIB", "MIRROR", "TEST", "BSLA", "BSRA", "BSRL", "BSRF", "BRLC", "MUL",
		"OUTINB", "NEXTREG", "PIXELDN", "PIXELAD", "SETAE", "LDIX", "LDWS", "LDDX",
		"LDIRX", "LDPIRX", "LDDRX":
		return true
	}
	return false
}
