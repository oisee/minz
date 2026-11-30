# ADR 0056 Target descriptions: Z80, Z80N and eZ80 as three targets of one pipeline

## Status

Proposed. Date: 2026-11-30. Revises decision 1 of ADR 0054 ("one code generator,
ADL behind a flag"): the emitter stays shared, but what differs between processors
moves out of `if adl` branches into a target description and a target-specific
lowering step.

## Context

MinZ has one production path, HIR → MIR2 → PBQP allocation → the `pkg/mir2` Z80
emitter. eZ80 ADL (ADR 0054) was added as a mode of that emitter
(`Z80CodegenOptions.ADL`, `z80cg.adl`). That was the right first step: Z80 output
stayed byte-identical by construction and every Z80 correctness fix applied to eZ80
for free. Six PRs later (#357–#370) the costs of the arrangement are measured:

1. **Costs are the Z80's.** The allocator always uses `mir2.Z80CostTable` (T-states,
   Z80 register classes) — `pipeline.go` selects it for `-b ez80` too. An
   `EZ80CostTable` exists in `pkg/ez80/cost.go`, but only for the retired separate
   generator. W45 measured that giving the allocator real eZ80 memory costs alone
   made code *slower*: the allocator cannot see what the emitter will do with its
   choice (PUSH/POP staging around MLT and pair copies is ~15 % of the large eZ80
   benchmark's cycles).
2. **Width is recovered from text.** Pointers are 24 bits in storage but
   `NarrowADLPointerTypes` relabels them as 16-bit before codegen, so the emitter can
   treat a pointer as one pair; `adl_upper.go` then repairs the emitted text (`.S`
   suffixes, widenings, exchanges). Two wrong-code bugs came from text passes
   touching inline asm (#369, #370), and a third from folding a 16-bit index into a
   24-bit address (#370).
3. **Z80-shaped heuristics decide eZ80 code.** `affinePointerProfitable` budgets HL/DE
   only; the inliner, the splitter and the strength reducer reason with Z80 costs.
4. **ADL checks are scattered:** about 60 `adl` tests across 15 emitter files.
5. **A third processor is coming.** The owner will have a ZX Spectrum Next (KS3),
   whose Z80N CPU is a Z80 plus ~30 instructions (`MUL D,E`, `ADD rr,A`,
   `ADD rr,nn`, barrel shifts `BSLA/BSRA/BSRL/BSRF/BRLC DE,B`, `TEST n`, `PUSH nn`,
   `MIRROR`, `SWAPNIB`, `LDIX/LDIRX/LDWS/LDPIRX`, `NEXTREG`, `PIXELAD/PIXELDN/SETAE`,
   `OUTINB`, `JP (C)`) at 3.5/7/14/28 MHz with 8 KB MMU paging. MinZ has no Z80N code
   today (only the 2026-01 vision note `docs/2026-01-02-266-Z80N_eZ80_Extended_Support_Vision.md`).

Two independent reviews (`answer_fable_condensed.md`, `answer_astra.md`, 2026-11-30)
agree: do not fork a separate eZ80 emitter; do move width/extension facts into
structured IR before allocation and keep text passes as verifiers.

## Decision

1. **Three targets, one pipeline.** `z80`, `z80n` and `ez80` are targets of the same
   HIR → MIR2 → PBQP → emitter pipeline. HIR, MIR2 and machine-independent passes
   are shared. Nothing is copied per target.

2. **A target description** (`mir2.Target`, one value per target) is the single
   source of truth for what differs:
   - register file: physical locations, pair widths (16 or 24 bits), which halves are
     addressable, pointer width;
   - instruction availability: a feature set (`MulDE`, `AddRegA`, `AddRegImm`,
     `BarrelShiftDE`, `TestImm`, `PushImm`, `Mirror`, `Swapnib`, `MLT`, `LEA`, `PEA`,
     `TST`, `Wide24`, …);
   - costs in the target's own cycles for each instruction form the emitter can
     produce, and the per-location costs the allocator uses (`CostTable` becomes a
     view of the target, not a separate Z80-only table);
   - ABI: argument/return registers, callee-saved set, stack slot width.

   The allocator, the emitter's sequence choices, the inliner, the splitter, the
   strength reducer and the pointer-walk heuristic ask the target; they do not test
   `adl` or a backend name.

3. **One cost source for allocator and emitter.** Each emitter sequence that the
   allocator's choice can trigger (staging through HL, PUSH/POP saves, pair copies,
   multiply forms) reports its cost from the same target table, and the allocator's
   per-location cost is derived from those sequences. This is the backward channel
   W45 found missing: the allocator learns what the emitter will really emit.

4. **Target lowering before allocation.** A per-target MIR lowering step makes
   machine facts explicit while they are still structured:
   - `ez80`: explicit 16 → 24 widening and pointer-vs-integer representation (narrow
     scalar, full pointer, split wide integer), replacing `NarrowADLPointerTypes`'
     relabelling; MLT/LEA forms selected here;
   - `z80n`: `MUL D,E`, `ADD rr,A`, `ADD rr,nn`, barrel shifts and `TEST n` selected
     from MIR multiply/add/shift/compare patterns, with the target's costs deciding;
   - `z80`: identity.
   `adl_upper.go` and other text passes remain as **verifiers and peephole cleanup**,
   not as the place where width is decided. Inline asm is never rewritten (#370's
   masking stays).

5. **Profile feedback (later stage).** Loop weights may come from the cycle-exact
   emulators (`mze`, `ez80emu`, the Z80N extension of `mze`) instead of the
   8^loop-depth estimate. Deterministic: the same input and profile give the same
   output; a bounded number of iterations.

6. **Order of work.**
   - **Stage A — Z80N on the new layer (pilot).** Introduce `mir2.Target` with
     `z80` (exactly today's behaviour) and `z80n` (`z80` + features + costs).
     `-b z80n` / `--target=next`. Add the Z80N instructions to `mza`, `mzd` and the
     `mze` emulator (with T-states, checked against the official instruction list
     and a reference emulator), select `MUL D,E`, `ADD rr,A/nn`, barrel shifts and
     `TEST n` through the target. Gate: Z80 output byte-identical (compile_sweep 0
     changes, pinned evidence unchanged); Z80N runs the whole assert corpus and the
     differential fuzzers on the extended `mze`; the C benchmark gets a `z80n` column.
     Z80N first because it has the Z80's widths and ABI: it tests the layer without
     the 24-bit question.
   - **Stage B — eZ80 onto the layer.** `ez80` description with real eZ80 cycle
     counts; move `adl` branches behind target queries file by file, each step
     byte-exact on the eZ80 corpus, player and benchmark; unify the allocator and
     emitter costs (decision 3).
   - **Stage C — eZ80 lowering.** Explicit width representations in MIR (decision
     4), `NarrowADLPointerTypes` retired, `adl_upper.go` reduced to a verifier.
   - **Stage D — profile feedback** (decision 5).

## Consequences

### Positive
- Z80 cannot be changed by eZ80 or Z80N work except through the shared code it
  deliberately touches; each target's differences live in one place.
- eZ80 decisions are made with eZ80 prices before emission, not repaired after it.
- Z80N support costs a description and a lowering, not a new backend; a later
  target (e.g. 6502, where `m6502codegen.go` already exists in `pkg/mir2`) has a
  defined place to plug in.
- The allocator–emitter cost gap measured in W45 gets a structural fix.

### Negative
- Stage B touches every emitter file; it must be done in small byte-exact steps.
- Three targets triple the gate matrix (corpus, fuzzers, benchmark per target).
- Z80N needs emulator work (`mze` decode/timing of ~30 opcodes, `NEXTREG`/MMU
  paging) before the compiler can be verified on it.

### Neutral
- ADR 0054's widths, ABI and verification rules for eZ80 are unchanged.
- The shared emitter remains the code that prints instructions; only the decisions
  move.

## Alternatives Considered

- **A separate eZ80 (and Z80N) emitter.** Rejected: ~80 % of the instructions are
  identical, the shared emitter is what the Z80 corpus and fuzzers exercise daily,
  and the retired `pkg/ez80/mir2codegen.go` shows how a fork drifts from the
  correctness fixes.
- **Keep `if adl` / add `if z80n`.** Rejected: it is what produced points 1–4 of the
  context; a third target would multiply the branches.
- **Only recalibrate the eZ80 cost table.** Tried in W45: slower, because the
  allocator's cost and the emitter's sequences disagree (decision 3 is the fix).

## References
- ADR 0054 eZ80 ADL as a target mode of the Z80 emitter
- PRs #357–#370 (eZ80 work, wrong-code fixes in text passes)
- `docs/2026-01-02-266-Z80N_eZ80_Extended_Support_Vision.md`
- ZX Spectrum Next extended instruction set: https://wiki.specnext.dev/Extended_Z80_instruction_set
- Reviews of 2026-11-30 (Fable, Codex astra), summarised in the eZ80 project notes
