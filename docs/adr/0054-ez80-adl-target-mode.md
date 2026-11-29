# ADR 0054 eZ80 ADL as a target mode of the Z80 emitter

## Status

Accepted; implementation staged. Date: 2026-11-29. Stage 2 of native eZ80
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

3. **Upper-byte rule.** A pair holding a value of 16 bits or less has
   unspecified bits 16-23; a pair holding a 24-bit value has all 24 bits
   significant. Consequences:
   - a 16-bit `ADD/ADC/SBC HL,rr` (and `ADD IX/IY,rr`) whose flags or carry are
     consumed uses the `.S` suffix (assembled `.SIL` in ADL: 16-bit data, the
     instruction stream stays 24-bit). `pkg/ez80emu` clears bits 16-23 of a
     `.S` result, as both reference emulators do; UM0077 p.11 calls them
     undefined, so the emitter treats them as unspecified;
   - a narrow value that becomes part of a 24-bit one is zero- or
     sign-extended at that point (`OR A / SBC HL,HL` clears all 24 bits);
   - a 24-bit value moves between pairs as 24 bits (`PUSH`/`POP`, `EX DE,HL`,
     `LEA`); a copy by halves (`LD H,D / LD L,E`) moves 16 bits only. The
     assembler's fake `LD rr,rr'` is refused in eZ80 mode, so no emitter site
     can produce a silent half copy;
   - a 16-bit store writes exactly two bytes: `LD.S (nn),rr` (`.SIL`), not
     `LD (nn),rr`, which writes three in ADL (decided differently from the
     brief's "store by bytes": `.SIL` is one instruction with one extra prefix
     byte and the same two-byte effect, checked in `pkg/ez80emu` and UM0077
     `LD (Mmn),HL` with `.SIL`). A 16-bit load may read three bytes; the upper
     byte is then unspecified. A 24-bit value is loaded and stored as 3 bytes;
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
| SP-relative offsets, frames, stack arguments | see ledger | 3 bytes per slot | open |
| 16-bit stores `LD (nn),rr` | see ledger | `LD.S (nn),rr` | open |
| 16-bit flag-consuming `ADD/ADC/SBC HL` | see ledger | `.S` | open |
| extensions into 24-bit values | see ledger | explicit | open |
| pair copies of 24-bit values | see ledger | 24-bit moves | open |
| pointer type in frontends (C, Nanz) | — | 24-bit | open |
| immediates `LD rr,-n` | see ledger | — | open |
| 32-bit return / wide paths | see ledger | — | open |
| runtime helpers | see ledger | — | open |
| TSMC tunnels | `tsmc_spill.go` | off | open |

## Consequences

The ADL path shares every allocator and emitter fix with Z80. The cost is an
`adl` test at each width-dependent site, and an audit that must be completed
class by class before `-b ez80` can be called correct; until then the
assert runner and the sweep are the gate.
