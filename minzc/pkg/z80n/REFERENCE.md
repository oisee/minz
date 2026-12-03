# Z80N instruction reference: sources and disagreements

`table.go` in this directory is the only copy of the Z80N instruction data in
MinZ. The assembler (`pkg/z80asm/z80n.go`), the disassembler
(`pkg/disasm/z80n.go`), the emulator (`pkg/emulator/z80n.go`) and the compiler's
target description (`pkg/mir2/target.go`) all read it.

## Sources (read 2026-11-30)

- **W1**: wiki.specnext.dev, *Extended Z80 instruction set*: opcodes,
  T-states, flag columns, effect pseudo-code, and dated notes (2021-09-16 on core
  3.1.5, 2025-01-25 on core 3.02.x).
- **W2**: wiki.specnext.dev, *Z80 Instruction Table*: T-states and flags for
  every Z80 and Z80N instruction. No encodings.
- **W3**: table.specnext.dev: the opcode matrix (encodings only).
- **C** (read 2026-12-03): the official FPGA core, gitlab.com/SpectrumNext/ZX_Spectrum_Next_FPGA
  commit b047011d (2025-11-06, GPL-3.0), `cores/zxnext/src/cpu/t80n_mcode.vhd`
  (machine cycles and T-states per instruction) and `t80n.vhd` (the Z80N
  operations and flag updates). Read only; nothing copied.
- **V**: `docs/2026-01-02-266-Z80N_eZ80_Extended_Support_Vision.md`, the
  MinZ vision note from 2026-01. It is not a source; it is listed because
  it disagrees with W1 in places.

No reference emulator was run. The 2026-12-03 check against C confirms every
encoding and T-state count in the table (M1 4 T, memory cycles 3 T, the extra
T-state of an I/O cycle in JP (C) and OUTINB, the 5 T cycles of the block
copies). It changed the flags of the LDIX group (Z2) and the PIXELDN wrap at
the last line (Z10).

## Table (from W1; W2 and W3 agree unless noted below)

Flags are in the order S Z H P/V N C: `-` unchanged, `*` from the result,
`0`/`1` forced, `P` parity, `V` overflow, `?` undefined.

| Mnemonic | Bytes | Encoding | T | Flags | Effect |
|---|---|---|---|---|---|
| SWAPNIB | 2 | ED 23 | 8 | ------ | swap the nibbles of A |
| MIRROR A | 2 | ED 24 | 8 | ------ | reverse the bits of A |
| TEST n | 3 | ED 27 n | 11 | \*\*1P00 | flags of AND n; A unchanged |
| BSLA DE,B | 2 | ED 28 | 8 | ------ | DE <<= B&31 |
| BSRA DE,B | 2 | ED 29 | 8 | ------ | DE = signed DE >> (B&31) |
| BSRL DE,B | 2 | ED 2A | 8 | ------ | DE = unsigned DE >> (B&31) |
| BSRF DE,B | 2 | ED 2B | 8 | ------ | DE = ~(~DE >> (B&31)) (fills with 1s) |
| BRLC DE,B | 2 | ED 2C | 8 | ------ | DE rotated left by B&15 |
| MUL D,E | 2 | ED 30 | 8 | ------ | DE = D*E |
| ADD HL,A | 2 | ED 31 | 8 | -----? | HL += A (A zero-extended) |
| ADD DE,A | 2 | ED 32 | 8 | -----? | DE += A |
| ADD BC,A | 2 | ED 33 | 8 | -----? | BC += A |
| ADD HL,nn | 4 | ED 34 lo hi | 16 | ------ | HL += nn |
| ADD DE,nn | 4 | ED 35 lo hi | 16 | ------ | DE += nn |
| ADD BC,nn | 4 | ED 36 lo hi | 16 | ------ | BC += nn |
| PUSH nn | 4 | ED 8A **hi lo** | 23 | ------ | push nn (only big-endian operand) |
| OUTINB | 2 | ED 90 | 16 | ?????? | OUT (C),(HL); HL++; B unchanged |
| NEXTREG reg,val | 4 | ED 91 reg val | 20 | ------ | Next register reg = val |
| NEXTREG reg,A | 3 | ED 92 reg | 17 | ------ | Next register reg = A |
| PIXELDN | 2 | ED 93 | 8 | ------ | HL one ULA pixel row down |
| PIXELAD | 2 | ED 94 | 8 | ------ | HL = ULA address of (x=E, y=D) |
| SETAE | 2 | ED 95 | 8 | ------ | A = $80 >> (E&7) |
| JP (C) | 2 | ED 98 | 13 | ?????? | PC = (PC & $C000) + IN(C)<<6 |
| LDIX | 2 | ED A4 | 16 | --0\*0- | if (HL)!=A: (DE)=(HL); DE++; HL++; BC-- |
| LDWS | 2 | ED A5 | 14 | \*\*\*V0- | (DE)=(HL); INC L; INC D (flags of INC D) |
| LDDX | 2 | ED AC | 16 | --0\*0- | if (HL)!=A: (DE)=(HL); DE++; **HL--**; BC-- |
| LDIRX | 2 | ED B4 | 21/16 | --0\*0- | repeat LDIX while BC != 0 |
| LDPIRX | 2 | ED B7 | 21/16 | --0\*0- | t=((HL&$FFF8)+(E&7)); if t!=A: (DE)=t; DE++; BC--; repeat |
| LDDRX | 2 | ED BC | 21/16 | --0\*0- | repeat LDDX while BC != 0 |

Operand order quirks:
- `PUSH nn` is the only Z80N instruction whose 16-bit operand is
  **big-endian** in the instruction stream (`PUSH $1234` = `ED 8A 12 34`).
  The stack layout is the usual one: the low byte is at the lower address,
  so `POP HL` afterwards gives HL = $1234.
- `NEXTREG` takes the **register number first**, then the value:
  `NEXTREG $50,$20` = `ED 91 50 20`, and `NEXTREG $50,A` = `ED 92 50`.
- `ADD rr,nn` is little-endian like the Z80 (`ED 34 lo hi`).

## Disagreements and the choices made

| # | Point | Sources | MinZ (assembler / emulator / compiler) |
|---|---|---|---|
| Z1 | Carry after `ADD HL/DE/BC,A` (C: assigns the carry from an unset bit 16 of a temporary, i.e. not a real carry) | W1/W2 table: `?`. W1 2021 note (core 3.1.5): undefined, not preserved. W1 2025 note (core 3.02.x): "most probably always reset". | Emulator **resets C** (2025 note). The compiler treats C as clobbered and never reads it after `ADD rr,A`. All other flags are unchanged in every source. |
| Z2 | Flags of LDIX/LDDX/LDIRX/LDDRX/LDPIRX | W1/W2 table: no flags changed. W1 2025 note (core 3.02.x): like LDI/LDD/LDIR/LDDR. C: they share the LDI/LDD block-transfer microcode (`I_BT`). | Since 2026-12-03 both executors follow **C**: S, Z, C kept; H=0, N=0, P/V = (BC≠0) after the decrement; F3/F5 = bits 3/1 of A + the byte read (LDPIRX keeps F3/F5). `z80n.BlockFlags`. The compiler does not emit these instructions. |
| Z3 | N after `TEST n` | W1/W2: N is `?`; W1 calls it "like AND". | Emulator uses the AND n flags exactly: S, Z, F5/F3 from the result, H=1, P/V=parity, N=0, C=0. The compiler reads only Z (and S) after `TEST`. |
| Z4 | Flags of OUTINB, JP (C) | W1/W2: all `?`. | Emulator leaves F unchanged; the compiler does not emit these instructions. |
| Z5 | JP (C) base PC | W1: `PC&$C000` uses the PC *after* the instruction; at ..FE/..FF of a 16K block the jump lands in the next block. | Emulator uses PC after the two opcode bytes. |
| Z6 | Barrel shifts on older cores | W1: "cores v2+ only". | Assumed present (the KS3 runs a v3 core). |
| Z7 | `MIRROR DE` | W1: existed on early cores, removed. | Not assembled, not decoded. |
| Z8 | LDIX skip condition | V: "skip if 0". W1: skip when the byte equals **A**. | W1. |
| Z9 | LDDX direction | V: "LDD, skip". W1 pseudo-code: DE **increments**, HL decrements. | W1. |
| Z10 | PIXELDN, LDPIRX, BRLC pseudo-code precedence | W1 writes `HL&$F8FF+$20`, `HL&$FFF8+E&7`, `DE>>(16-B&15)` without parentheses. C computes PIXELDN as y+1 in 8 bits (y = H4-3:L7-5:H2-0) and keeps H7-5, so line 255 wraps to line 0 of the same 16 KB third ($5FFF -> $401F); W1's last case would give $601F. | Read as `(HL&$F8FF)+$20`, `(HL&$FFF8)+(E&7)`, `DE>>(16-(B&15))`. PIXELDN follows **C** since 2026-12-03 (identical to W1 for lines 0-254). |
| Z11 | Cycle claims in V | V's speedup table compares with guessed Z80 counts ("Add A to HL ~11 cycles"). | Not used; the compiler's costs come from `table.go` and `pkg/z80timing`. |

T-states: W1, W2 and C agree on every entry. W3 has no timings. No
disagreement on encodings between W1, W3 and C. Still open: the flags of
LDWS (C runs an ADD of 1 to D through the ALU and the block-transfer flag
path in the same cycle; W1 says "flags of INC D", which the executors keep).

## How the data is verified

- `pkg/z80asm/z80n_test.go`: every row assembles to the table encoding with
  the z80n target, and is refused under the plain Z80 target.
- `pkg/disasm/z80n_test.go`: assembler and disassembler round trip for every
  row, plus the operand byte-order quirks above.
- `pkg/emulator/z80n_test.go`: directed tests per instruction. Operands are
  chosen to hit flag edge cases (TEST with a zero result, parity, sign;
  barrel shift counts 0, 15, 16, 31 and >31 masked; ADD rr,A wrapping
  through $FFFF; LDWS with D=$7F and $FF). Each test checks the T-state count
  against `table.go`, and checks the NEXTREG/MMU page mapping.
