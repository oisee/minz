# ADR 0054 eZ80 ADL as a target mode of the Z80 emitter

## Status

Accepted; implementation staged. Date: 2026-11-29 (revised the same day:
`.SIL` stores, see §3). Stage 2 of native eZ80
support (stage 1: the eZ80 assembler, disassembler, `pkg/ez80emu` and the Agon
harness). This record lists the rules as implemented and, per rule, how far the
emitter audit has got; the "Audit" section is the ledger and is updated with
every change.

## Context

Until now `mz -b ez80` wrapped the Z80 emitter's text in `.ASSUME ADL=1` /
`ORG $040045`. ADL mode changes the meaning of that text: every register pair,
`PUSH`/`POP`/`CALL`/`RET`, `LD (nn),rr` and `ADD/ADC/SBC HL,rr` are 24 bits
wide, and programs run at $04xxxx, so an address never fits 16 bits. Measured
with the poisoned in-process runner (below), the wrapper passes 800 of 1071
corpus asserts (217 fail, 22 crash, 32 not runnable; 1056 pass on Z80).

`pkg/ez80/mir2codegen.go` is an older separate generator; it bypasses the
allocator contracts and every Z80 correctness fix since, and is not used here.

## Decision

1. **One code generator.** ADL is an option of the existing MIR2 → allocator
   → `pkg/mir2` Z80 emitter (`Z80CodegenOptions.ADL`, `z80cg.adl`), set by the
   pipeline for `Backend == "ez80"`. Every ADL difference is behind that flag,
   so Z80 output is byte-identical by construction; the corpus and the 26
   benchmark cases are checked for it after every change.

2. **Widths.** `u8/i8`, `u16/i16`, `u32/i32` keep size and layout. Pointers
   (data and function) are 24 bits in ADL: 3 bytes in memory, struct layout,
   `sizeof`, tables and arithmetic. C `int` stays 16 bits.

   Implementation (stage 2, second slice):
   - frontends parse with a 24-bit pointer ABI for `-b ez80`
     (`c89.CompileOpts.PointerBits`: the `cc` ABI gives `Ptr`/`Function`
     3 bytes, every C pointer type is `mir2.PtrFor(24)`; Nanz
     `ParseOpts.PointerBits`, whose refusals of `gen`, `interface`, `@`
     forms, metafunctions and `.minz`/`.c` imports are lifted). Layout,
     `sizeof` and static-data relocations (`DL`, `relocationBytes`) follow;
   - array-index offsets stay 16-bit (`hir.Module.NarrowAddressOffsets`,
     set by the pipeline for `ez80`), `i16` for a signed index, and are
     widened at the pointer add; `u24/i24` integers are not introduced;
   - before codegen `mir2.NarrowADLPointerTypes` relabels the types of
     values (instructions, parameters, returns, block parameters) to 16-bit
     pointers: the emitter represents a pointer as one pair, and its width
     tests send anything wider than 16 bits to the main+shadow paths.
     Storage keeps the 24-bit types. Conversions between the two pointer
     types become moves; `add(ptr, int)` (Nanz types it as an integer add)
     becomes `ptr_add`;
   - pointer loads and stores move 3 bytes (`LD rr,(HL)`, `LD rr,(IX+d)`,
     `LD (HL),rr`, `LD (IX+d),rr`, `LD rr,(nn)`; `adlPointerMemory`);
     an operation with a pointer operand is address arithmetic (24-bit); an
     integer operand of `ptr - int` is widened in its home; an integer
     converted to a pointer is widened; a pointer converted to a 24/32-bit
     integer keeps bits 16-23 (through a 3-byte static cell, not a stack
     trick, because the Agon runs with interrupts enabled);
   - `u24/i24` integers keep the Z80 representation (low word in a main
     pair, third byte in the alternate pair); the assert runner reads them
     so. Only pointers are one 24-bit pair. (Deviation from the brief's
     "u24/i24 in one pair": no corpus program needs it.)
   - `sizeof(void *)` is 3: the corpus asserts `sizeof(ptr) == 2` in
     sizeof_test.c, c99_enum_typedef.c and c99_pointers.c are Z80-only
     facts and fail on ez80 by design.

3. **Upper-byte rule.** A pair holding a value of 16 bits or less has
   unspecified bits 16-23; a pair holding a 24-bit value has all 24 bits
   significant. Consequences:
   - word `ADD/ADC/SBC HL,rr` and `ADD IX/IY,rr` (rr not SP) use the `.S`
     suffix (assembled `.SIL`: 16-bit data; register-only, so the MBASE rule
     of `.SIL` memory writes does not arise), unless the instruction being
     emitted computes an address (`z80cg.addrMode`: a pointer-typed result
     or operand, or the address of a load or store, `z80AddressInst`). The
     rewrite is applied in `z80cg.emit` (`adlShortWordArith`), so every
     emission site, including compares, carry chains and runtime helpers
     emitted through `emit`, gets it. Decided: all non-address word
     arithmetic is 16-bit, not only arithmetic whose flags are consumed —
     the low 16 bits are the same either way and no flag-liveness proof is
     needed. `pkg/ez80emu` clears bits 16-23 of a `.S` result, as both
     reference emulators do; UM0077 p.11 calls them undefined, so the
     emitter treats them as unspecified. `pkg/z80effects` reads `ADD.S`,
     `ADC.S`, `SBC.S` as the Z80 instructions;
   - a narrow value that becomes part of a 24-bit one is zero- or
     sign-extended at that point (`OR A / SBC HL,HL` clears all 24 bits).
     Implemented so far for the offset of a pointer add
     (`emitADLExtendPair`, zero or sign by the offset's type; the fused
     pointer-add forms are off in ADL so only the generic form is used);
   - a 24-bit value moves between pairs as 24 bits; a copy by halves
     (`LD H,D / LD L,E`) moves 16 bits only. Decided: in ADL *every*
     pair-to-pair copy (`emitMov`, parallel copies, call results) is
     `PUSH src / POP dst`, whatever the value's width. That is correct for
     narrow values too (their bits 16-23 are unspecified) and needs no type
     at the copy site; the cost (PUSH+POP vs two `LD r,r'`) is for the next
     stage to measure. The assembler's fake `LD rr,rr'` is refused in eZ80
     mode, so no site can produce a silent half copy;
   - a 16-bit store writes exactly two bytes. `LD (nn),rr` writes three in
     ADL, and the `.S`-suffixed form is no substitute: `LD.SIL (Mmn),rr`
     writes to {MBASE, mn[15:0]} (UM0077 "Risks with Using the .SIL Suffix",
     p.21-22; `pkg/ez80emu` does the same, and a first attempt with it
     stored into bank 0). So a 16-bit store to a global goes by bytes
     through A, inside `PUSH AF`/`POP AF` (`z80cg.wordStore`). A 16-bit
     load may read three bytes; the upper byte is then unspecified. Spill
     homes of pair-width values are 3 bytes in ADL, so a whole pair is
     stored and reloaded with `LD (nn),rr` / `LD rr,(nn)`: this keeps a
     24-bit value without knowing the vreg's type;
   - `PUSH`/`POP`/`CALL`/`RET` move 3 bytes: every SP-relative offset, frame
     size and stack-argument position counts 3 bytes per stack slot.

4. **Spills.** TSMC tunnels are off in ADL; spills use `PUSH`/`POP` or
   static slots sized for the value. No IX frame is introduced.

5. **32-bit values** keep the Z80 convention. (The brief describes it as high
   word in DE, low word in HL; the convention actually implemented by the
   emitter and its assert runner is low word in a main pair and high word in
   the corresponding alternate pair, e.g. HL / HL'. That convention is kept.)
   Carries between the halves use 16-bit (`.S`) operations.

6. **Runtime helpers** emitted by the compiler follow the same rules; inline
   `asm` in user sources is the user's and is not translated.

7. **Mode and platform.** Pure ADL, no Z80-mode islands, no MBASE, no RST for
   our helpers. Output shapes: Agon (`ORG $040045`, MOS header, default) and
   bare (`--ez80-bare [--ez80-org HEX]`: flat image, `CALL main`,
   `OUT ($00),A`).

8. **Contracts.** The eZ80 backend allocates with the Z80 cost table, so its
   contracts and allocation are the Z80 ones. `pkg/ez80`'s `EZ80CostTable`
   gave an `i32` return the accumulator class (codegen then emitted the
   non-instruction `PUSH A`) and made one `@extern` allocation inconsistent;
   costs for ADL are the next stage's work, decided by measurement.
   Z80-only contract passes (flag returns, byte-mul narrowing, export copies)
   stay off for `ez80` as before.

## Verification

- `mz -b ez80 --asserts-force ez80` runs every assert on `pkg/ez80emu` in
  process (`pipeline.EZ80AssertEach`). Before each call every pair (HL DE BC
  IX IY HL' DE' BC') holds a distinct non-zero 24-bit pattern (rotated per
  assert) and A a non-zero byte; a register argument of 16 bits or less keeps
  its pair's pattern in bits 16-23. Results are judged at their width.
- `scripts/agon/ez80_sweep.sh` uses the same path (or fab-agon-emulator with
  the same poisoning, `EZ80_EMU=fab`); `mze80 -poison` starts a bare image
  with poisoned registers.

## Audit

Classes of width-dependent emission sites. Status: *done* (rule applied at
every site of the class, with a native test), *open* (not yet audited).

| Class | Sites | ADL behaviour | Status |
|---|---|---|---|
| SP-relative offsets into pushed registers | `z80codegen_inst.go` OpAlloca; `z80codegen_call.go` call-result snapshot (IX image); `z80codegen_cmp.go` genCmp32; `z80codegen_wide_muldiv.go` genWideArithmetic | `stackSlot()` = 3 bytes per slot, layout low/high/upper; pair results copied 3 bytes, reloaded with `LD rr,(IX+d)` | done |
| local frame release `INC SP` × n | `z80codegen_frame.go` | n is in bytes of the frame, not slots | unchanged, correct |
| caller-side spill save around calls | `z80codegen_call_spill.go` push/popCallSpillHomes | chunks of one slot (3 bytes) | done |
| spill homes | `z80codegen_spill.go` `spillBytes`; slot definitions in `z80codegen.go` | pair-width homes 3 bytes, whole-pair `LD (nn),rr` | done |
| 16-bit stores to globals / inside wide homes | `z80codegen_inst.go` u16 direct store; `z80codegen_move.go` emitMov32, storeSpill16; `z80codegen_spill.go` genWideSpills | `wordStore`: two byte stores through A | done |
| SMC immediate (`@smc` slot) | `z80codegen_inst.go` OpPatchSlot | `EQU $-3` for a word slot (3-byte immediate) | done |
| TSMC tunnels | `z80codegen.go` (scanTSMCSpillPairs) | off | done |
| word ADD/ADC/SBC (compares, carries, arithmetic) | every site, via `z80cg.emit` | `.S` unless addrMode | done |
| pair copies | `z80codegen_move.go` emitMov; `z80codegen_copy.go` parallel-copy moves; mixed pair/half shuffles (sources snapshotted with PUSH, byte shuffle, then POP); `z80codegen_cmp.go` operand staging | PUSH/POP | done |
| index into pointer add | `z80codegen_inst.go` OpPtrAdd generic form | extend offset (zero/sign) | done |
| other address arithmetic with a variable narrow operand | `z80codegen_ptradd.go` tryPtrAddForms: kept off in ADL (cost on the 26 benchmark cases: +258 bytes default, +260 `--Osize`, eZ80 bare images); `ptrAddFolds` feed the generic form (widened); LUT pattern replaces only L under a 24-bit `LD HL,sym` (page-aligned table); bit/field patterns use constant offsets; `add(ptr,int)` rewritten to `ptr_add` | widened or not emitted | done |
| block instructions (LDIR) | `z80codegen_byte_loop.go` fill/copy | BC zero-extended (LDIR counts 24 bits), DE copied 24-bit | done |
| pointer type in frontends (C, Nanz) | `c89`, `nanz`, `hir` (§2) | 24-bit | done |
| immediates `LD rr,-n` | — | 24-bit immediate is the sign extension: right for addresses, and a narrow value's upper byte is unspecified | no change needed |
| 32-bit return / wide paths | `z80codegen_wide*.go` | halves are 16-bit values (.S) | partly audited |
| runtime helpers | see the table below | — | done |

### Runtime helpers the ez80 target can emit

| Helper | Where | Verdict | Change |
|---|---|---|---|
| `__call_ix` (`JP (IX)`) | `z80codegen.go` tail | 24-bit jump through IX | none |
| `__call_stack` (swap continuation and target on the stack) | `z80codegen.go` tail | POP/PUSH of whole slots, width-agnostic | none |
| `__mul8` (A×B→A) | `z80codegen.go` tail | byte-only | none |
| `__rotate_N` RLCA sled | `z80codegen.go` tail | A only | none |
| `__qsq` quarter-square multiply (speed profile, byte product in a loop) | `z80codegen_muldiv.go` | was wrong: table address formed in a 16-bit pair (`.S`), bits 16-23 lost | `genMul16QuarterSquareADL`: HL cleared with `LD HL,0`, address arithmetic 24-bit |
| inline 16-bit multiply / divide / modulo loops | `z80codegen_muldiv.go` | 16-bit values; carries from `ADD/ADC/SBC` with `.S` | none (the `.S` rule) |
| wide (24/32-bit) arithmetic and compare on an IX stack image | `z80codegen_wide_muldiv.go`, `z80codegen_cmp.go` | offsets assumed 2-byte slots | `stackSlot()` (first slice) |
| byte scan (`CPIR`) | `z80codegen_byte_loop.go` | BC counts 24 bits from 0, the scan repeats until a match; result taken from the low 16 bits | none |
| byte fill / copy (`LDIR`) | `z80codegen_byte_loop.go` | BC upper byte unspecified, DE copied by halves | BC zero-extended, DE from HL by PUSH/POP |
| compact (scalar) byte loops | `z80codegen_byte_loop_size.go` | pointer walk with `INC HL`; count results 16-bit | none |
| `__adl_scratch` (new) | `z80codegen_adl_pointer.go` | 3-byte cell to read bits 16-23 of a pair | new |
| CP/M, Agon-Z80, ZX runtimes | `*_runtime*.go` | not reachable from `-b ez80` (no runtime option is set for it) | none |

### Measured state (stage 2, second slice)

- Corpus sweep, poisoned, in process: 1071 asserts, 1067 pass. Left: the
  three `sizeof(ptr) == 2` asserts (Z80 facts) and canvas_house's sandbox
  assert, which calls `@extern` host functions that have no body on either
  target (their labels fall through); it hangs under `--asserts-force z80`
  as well. The fab-agon-emulator sweep gives the same verdict on every
  assert, and 20 harness images print identical register dumps in fab and
  in `mze80 -agon-ram -rom mos_platform.bin`.
- Differential fuzzing on ADL (`scripts/fuzz_diff.py --target ez80`):
  direct-call 3000/3000, `--signed` 1000/1000, `--byte-shifts` 1000/1000.
  The generated programs are u8/u16/i8/i16 arithmetic and calls; they do
  not exercise pointers.
- `scripts/agon/ez80_bench.go`: the 26 benchmark workloads pass on the
  eZ80 (52/52 with `--Osize`).

### Known costs for the next stage

Counted in the eZ80 output of the 26 benchmark cases (default profile):
61 `PUSH`/`POP` pair copies (2 bytes, 8 cycles each where two `LD r,r'`
would do for a 16-bit value), 28 offset widenings at pointer adds
(`emitADLExtendPair`, 9-11 instructions each, inside loops for array
walks), 25 byte-wise 16-bit global stores (6 instructions instead of one
`LD (nn),rr`), 12 `.S` word operations (1 byte, 1 cycle each). The fused
pointer-add forms, off in ADL, cost 258 bytes (260 with `--Osize`). Spill
homes are 3 bytes for 16-bit values. Each could be narrowed by proving the
upper byte (an upper-byte-known lattice) or the value's width.

### Pointer invariant (third slice)

The first real program (a music player) found wrong code on pointer paths.
The classes behind the findings, and where each is now enforced:

- *Same-width casts lost their type.* HIR returned the source register for
  a cast between types of equal width, so `ptr(0x070000)` stayed a u24
  integer (with the two-pair home of a 24-bit integer) and `u16(int)`
  stayed signed. In ADL a same-width cast emits a typed constant or move.
- *Which operand is the pointer was decided by register or pattern.* Nanz
  and C coerced a literal offset to the pointer type, typed `p + n` as an
  integer, and C converted every offset to `int` (with a 16-bit int,
  `unsigned short` promotes to `unsigned int`). ADL lowering now emits
  `ptr_add` / pointer-minus-int from HIR operand types, and records the
  offset's signedness on the instruction (`Inst.OffsetSign`), so copy
  propagation replacing the offset register cannot change it.
- *16-bit assumptions in emission:* pair immediates masked to 16 bits,
  pointer compares through byte-wise / immediate compare paths, byte offsets
  promoted into a pair with an unspecified upper byte, IX/IY operands of
  ADD/SBC HL copied by halves, a pointer truncated to u16 emitted as an
  8-bit truncation. Pointer compares and pointer-minus-int have one 24-bit
  form each in ADL (`genADLPointerCmp`, `genADLPointerSub`).
- **Invariant.** Every address operand (load/store/field/ptr_add base) is
  pointer-typed; a pointer value has one 24-bit pair or a 3-byte spill home,
  never a two-pair home; every add with a pointer operand is a `ptr_add`
  whose base and offset follow from operand types. `RepairADLPointerTypes`
  establishes it before allocation (address constants retyped, a 16-bit
  integer address gets an explicit zero extension — a bank-0 address, as a
  C cast of `unsigned short` — and a 24/32-bit integer address is refused);
  `VerifyADLPointers` checks it after allocation and fails the compile.
- `at()` accepts 24-bit addresses for globals with the 24-bit pointer ABI.
- A program that stores a pointer in a 16-bit cell (corpus
  30_stream_test: `[buf_ptr:2]`) now truncates and zero-extends as a cast
  would; its two asserts passed before only by reading bits 16-23 of that
  cell.
- `scripts/fuzz_ptr.py` is the pointer-aware differential generator (C and
  Nanz targets, host C oracle with sanitizers).

### Upper-byte facts and cost (W27, stage 3)

The conservative rules of §3 stay the contract; a pass on the final text
(`pkg/mir2/adl_upper.go`, `adlUpperPass`, run after the peephole pass with
`Options.ADL`) removes their cost where it can prove it unnecessary:

- **Facts.** Forward dataflow per pair (BC DE HL IX IY and the alternate
  set): bits 16-23 ZERO and/or SIGN extension of bit 15. Sources: `LD rr,nn`
  with a constant (0..65535 zero, -32768..32767 sign; the assembler emits the
  24-bit immediate), `OR A / SBC HL,HL`, `MLT`, a widening, `INC rr` marked
  `@adlnw` (a loop induction proven <= 65534 by its test,
  `adl_nowrap.go`). Pushed slots carry facts (modelled stack). Kills: any
  whole-pair write, `.S` arithmetic (UM0077: bits 16-23 undefined), POP of
  an unknown slot, calls (decided: no convention about upper bytes across
  calls or returns), anything not modelled.
- **Liveness** of every byte register, carry / other flags and each upper
  byte. RET reads the non-clobbered registers, the return registers and the
  upper byte of a pointer return, from the function header the emitter
  writes.
- **Rewrites**, each checked by recomputing the facts (`@adluse`
  requirements): a widening is deleted where its fact holds, hoisted before
  a loop header where the pair's old upper byte is dead and the fact then
  survives the back edge, or replaced by `LD pair,0` at the last point where
  the whole pair is dead with only byte writes after it; `.S` is dropped
  where the flags are dead; `PUSH X ... POP X` is deleted where what is
  written in between is dead; `PUSH X / POP Y` becomes two byte loads where
  Y's upper byte is dead; dead register loads go; `LD X,Y / LD Z,X` with X
  dead becomes `LD Z,Y`.
- **Pointer walks** (`counted_pointer_walk.go`, `affine_pointer_walk.go`)
  accept 24-bit pointers where the 16-bit index provably does not wrap.
- **Fused pointer-add forms** run in ADL, widening the offset first; the
  byte-wise form (a 16-bit sum) does not.
- **MLT** (`z80codegen_mlt.go`): u8xu8, u16xu8, u16xu16 (three MLT) and
  byte multiplies.
- Pointer compare with an immediate rhs loads it into DE directly.

Measured on pkg/ez80emu: `PUSH rr / POP rr'` 2 bytes 8 cycles, `LD D,H /
LD E,L` 2 bytes 2 cycles, the widening 8 bytes 14 cycles, `MLT` 6 cycles.
A 16-bit store to a global stays byte-wise (`LD (nn),rr` writes three
bytes); only its `PUSH AF / POP AF` goes when A is dead.

### Widening multiplies (W29, stage 4)

The scene code multiplies 16-bit values by 8- or 16-bit values and keeps a
16-bit window of the product. `RecognizeADLWideMul` (`adl_wide_mul.go`)
rewrites these shapes for `-b ez80` just before allocation, after every MIR
optimisation, into 16-bit instructions marked `Inst.WideMul`; the ADL emitter
(`z80codegen_mlt_wide.go`) emits them with `MLT`. Decided there, not in the
emitter, because by emission the 32-bit temporaries already have two-pair
homes or spill slots; and as a marked `OpMul`/`OpAdd`/`OpSub`/`OpSar`, not a
new opcode, because allocation and liveness then need no change (they see an
ordinary two-operand 16-bit instruction). Signed operands correct the
unsigned `MLT` product (`a*b = au*bu - [a<0]*bu*2^16 - [b<0]*au*2^8`), two
conditional subtractions; nothing measured cheaper.

**Source idioms that trigger a form.** `a`, `x`, `z` 16-bit (`i16`/`u16`),
`b`, `c`, `s` 8-bit (`i8`/`u8`), `w` 16-bit; `k` a constant. In Nanz the
widening is `as i32` (or `as u32`, `as i24`, `as u24`), in C a cast to
`long`/`unsigned long` of one operand (the other is converted by the usual
arithmetic conversions); either operand may instead be an integer constant
that fits 8 or 16 bits.

| Form | Nanz | C |
|---|---|---|
| 16x8, window `k` = 1..16 | `(a as i32 * b as i32 >> k) as i16` | `(short)(((long)a * b) >> k)` |
| 16x16, window `k` = 1..16 | `(a as i32 * w as i32 >> k) as i16` | `(short)(((long)a * w) >> k)` |
| sum of 16x8 products | `((x as i32 * c as i32 - z as i32 * s as i32) >> k) as i16` (up to 5 products, `+`/`-`) | `(short)(((long)x * c - (long)z * s) >> k)` |
| whole 16x8 product | `a as i32 * b as i32` (any later use) | `(long)a * b` |

Conditions: each intermediate (extension, product, sum, shift) is used once,
inside one statement (one basic block); the result is truncated to 16 bits
(`as i16`/`as u16`, `(short)`); `>>` is arithmetic or logical (the same bits
for these windows); `k <= 16` with a 32-bit multiply, `k <= 8` with a 24-bit
one. A sum is admitted for `k <= 8` always (the window lies in bits 0..23,
which 24-bit arithmetic keeps exactly), and for `k > 8` only when the exact sum
provably fits 24 bits by the operand types: a difference of two `i16 x i8`
products does, a sum of two does not (`-32768 * -128` twice is 2^23). A
shape that does not match compiles as before (the generic 32-bit code: several
thousand cycles). Not recognised: 16x16 terms of a
sum, an 8x8 widening (u8 x u8 is already one `MLT`), shapes whose
intermediates are named variables used twice.

Measured on `pkg/ez80emu` (`mze80 -trace`), function body of a one-statement
function including its register saves and `RET`, both operands negative /
both positive; core = the multiply sequence without saves, operand staging and
`RET`; before = the generic 32-bit code of the same function:

| Form | bytes | core cycles | body cycles | before |
|---|---|---|---|---|
| i16 x i8 >> 6 | 36 | 41 / 36 | 49 / 44 | 4344 |
| i16 x i8 >> 7 | 33 | 38 / 33 | 46 / 41 | 4362 |
| i16 x i8 >> 8 | 29 | 34 / 29 | 42 / 37 | 4372 |
| i16 x i8 >> 11, >> 14 | 41 | 46 / 41 | 54 / 49 | 4402, 4432 |
| i16 x u8 >> 8 | 22 | 27 / 24 | 35 / 32 | 3150 |
| u16 x u8 >> 8 | 14 | 19 | 27 | 3150 |
| i16 x i16 >> 6, >> 7 | 65, 60 | 93 / 89, 88 / 84 | 114 / 110, 109 / 105 | - |
| i16 x i16 >> 8 | 49 | 67 / 63 | 88 / 84 | 4287 |
| i16 x i16 >> 10 | 59 | 77 / 73 | 98 / 94 | 4307 |
| i16 x i16 >> 14 | 53 | 71 / 67 | 92 / 88 | 4347 |
| i16 x u16 >> 10 | 52 | 70 / 68 | 91 / 89 | 3367 |
| (i16 x i8 - i16 x i8) >> 7 | 81 | 126 / 116 | 138 / 128 | 8684 |
| sum of three i16 x i8, >> 6 | 119 | 181 / 166 | 197 / 182 | 12972 |

The multiply code writes only A, F, DE and HL (16x8; BC too for 16x16),
and saves a register only when it holds a value live after the instruction.
When A is live, a 16x8 form with k >= 8 or a product of a sum stages the
byte in C instead (BC free), and otherwise A is kept with `EX AF,AF'` when
A' holds nothing live and no operand is in A (else `PUSH AF`). The
allocator is told the cost of those saves: a value live across a marked
instruction pays 21 (a PUSH/POP pair on the cost table's Z80 scale) for a
home in A, DE or HL (and BC for 16x16), `applyADLWideMulClobberCosts`. The
root add/sub of a sum extracts the window itself.

**Rotate-and-project micro-benchmark** (`TestEZ80ADLVertexBench`, scene-like:
`x' = (x*c - z*s) >> 7`, `z' = (x*s + z*c) >> 7`, a table reciprocal `rk`,
`sx = 160 + (x'*rk >> 10)`, `sy = 120 - (y*rk >> 10)`; Nanz and C, 32 vertices,
cycles per vertex with a 900-cycle budget): generic 32-bit code 22548
(Nanz) / 22661 (C); first MLT forms 1199 / 1197; after the changes above and
the ADL word loads and stores below 765 / 823. Word accesses in ADL: a
16-bit load through HL, IX or IY into a pair is one `LD rr,(HL)` /
`LD rr,(IX+d)` (it reads a third byte into bits 16-23, unspecified; not
for volatile loads), through DE it is `EX DE,HL` around it; a 16-bit store
through DE of HL or BC is `EX DE,HL / LD (HL),lo / INC HL / LD (HL),hi /
DEC HL / EX DE,HL` (no A). Left in the loop: the array index is widened and
doubled again for each of the five arrays, and the products of a sum each
pay a 24-bit shift (`PUSH HL / DEC SP / POP HL / INC SP`, 10 cycles).

Verification (`TestEZ80ADLWideMul`, `TestEZ80ADLWideMulC`): every form
against a reference computed on the emulator from a running sum by the
generic 32-bit code, over all 256 values of the 8-bit operand (256 values
spread over the 16-bit range for 16x16) times 32 16-bit operands (all edges
and sign combinations), sums over all values of one 8-bit operand, constant
operands, whole products, and seeded random host-checked asserts; Nanz and
C, default and `--Osize`, poisoned upper bytes.

### Byte loops (W29)

`RecognizeByteLoops` runs for `-b ez80` (it was Z80-only). It accepts the
24-bit untyped pointer (`walkPointerTy`) where it accepted `TyPtr`, and
`AnalyzeNaturalLoops` reads `p = ptr_add p, k` of a 24-bit pointer as an
induction (ADL lowers `p + 1` so; the Z80 keeps `add`). Semantics checked
against `pkg/ez80emu`: in ADL `CPIR`, `LDIR` and `LDI` step 24-bit HL/DE and
count down the whole 24-bit BC. So:

- a pointer walk and a `base + i` walk whose 16-bit index is below the count
  (fill, copy) are exact with 24-bit HL/DE; the count is zero-extended to 24
  bits before `LDIR` (as before);
- a `base + i` index is admitted only zero-extended (`OffsetSign` not
  signed);
- the unbounded scan by a 16-bit index wraps the index at 65536 where HL
  would go on: `LD BC,$010000 / CPIR`, and on a miss `HL -= $10000` and
  again (a miss means the source loop never ends: no zero in the 64 KB
  window); the length is `65535 - BC` as on the Z80. `--Osize` uses the same
  code for that scan (the compact scalar scan walks HL without wrapping);
- a pointer-walk scan keeps `LD BC,0 / CPIR / JP NZ`.

Not recognised (also not on the Z80): copies whose index is an expression,
e.g. the player's LZ4 loops `dst[di + i] = src[si + i]` with u16 `di + i`. In
ADL such an index wraps at 65536 while a 24-bit `LDIR` walk would not, so
admitting them needs a proof that `di + count <= 65536` or a run-time guard.
Written as pointer walks (`var d: ^u8 = dst + di` ... `d[i] = s[i]`) they are
recognised.

## Consequences

The ADL path shares every allocator and emitter fix with Z80. The cost is an
`adl` test at each width-dependent site, and an audit that must be completed
class by class before `-b ez80` can be called correct; until then the
assert runner and the sweep are the gate.
