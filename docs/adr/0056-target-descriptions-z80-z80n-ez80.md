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

## Stage C design

Written 2026-12-01, after Stage B part 1 (#373). Scope: decision 4 for `ez80`.

### Representation

A value's register representation is a target fact, separate from its type
and from its storage layout (`mir2.ValueRepr`, `value_repr.go`):

| Repr | Held in | Bits 16–23 of a 24-bit pair | Typed as |
|---|---|---|---|
| `ReprByte` | one 8-bit register | — | integers and bools of ≤ 8 bits |
| `ReprWord` | one pair | unspecified | 16-bit integers |
| `ReprPtr16` | one pair | — | pointers on a 16-bit-pair target |
| `ReprPtr24` | one whole pair, all 24 bits significant | the pointer | pointers on a 24-bit-pair target |
| `ReprAggr` | one pair | as a word today | struct/array values (lowered to addresses) |
| `ReprWide` | a main and an alternate pair (two-pair home) | — | 24/32-bit integers |

`Target.ReprOf(ty)` derives it. On `z80`/`z80n` it never yields `ReprPtr24`, so
every query below is false there and Z80 output cannot change. Storage stays a
separate fact: a pointer in memory is `Module.PointerBits/8` bytes, and a scalar
16-bit global may own a padding byte (`adlWideCell`).

### Where it is set

- Part 1 (this stage): the eZ80 target lowering step records `Func.Reprs` from
  the final 24-bit types just before emission, where `NarrowADLPointerTypes`
  used to be the only width source (`pipeline.go`, the production emission and
  `predictCallWrites`). It is the same function of the types that
  `RepairADLPointerTypes` made exact, so nothing changes; the point is that the
  emitter reads widths from it instead of from the relabelled types.
- Part 2: set it in HIR→MIR lowering and keep it through MIR passes (a pass
  that creates a value states its representation), so that the verifier checks
  passes, not just the end state.

### Who reads it

- The verifier `VerifyValueReprs` (eZ80 only, before emission): every value has
  a representation consistent with its type, and every change of
  representation is an explicit instruction — no `ReprWord`/`ReprByte` value
  flows into a `ReprPtr24` slot (move, block argument, call argument, return,
  pointer store) and no `ReprPtr24` value is used as an integer operand without
  a conversion, except where the operation itself is the conversion (pointer
  difference, compare against a literal).
- The emitter's value-width decisions (`z80cg.repr`, step 3 below).
- Later: `affinePointerProfitable` (budgets HL/DE only and tests `== 24`), the
  inliner and the splitter, through `Target` costs of the forms a `ReprPtr24`
  value needs.

### How the emitter maps it to pairs

`ReprPtr24` and `ReprWord` both live in one pair; they differ in what a copy,
a spill and an address add must preserve. `ReprPtr24` is moved whole (PUSH/POP,
`LD rr,(IX+d)`, 3-byte homes) and computed with 24-bit arithmetic (no `.S`);
a `ReprWord` joining a `ReprPtr24` (an offset) is widened first
(`emitADLExtendPair`); `ReprWide` takes the main+alternate pair paths.
`NarrowADLPointerTypes` existed only because the emitter's paths were chosen
by `Ty.Width()`; they now read the representation width (`regWidth`: every
pointer is one pair), and the relabelling and its snapshot/restore are gone
(part 2).

### The 37 `wide24()` uses in the emitter (plus its definition), by meaning

- **V — width of a value (13):** become representation queries.
  `adlPointerMemory` (pointer load/store; also needs the 3-byte storage fact),
  `genCmp` pointer compare (cmp:313), pointer − integer (inst:290), a 16-bit load
  reading a third byte into the pair's unspecified upper byte (inst:735), offset
  widening at a pointer add (inst:1569, ptradd:182, ptradd:189), the byte-wise
  ptr_add form that cannot make 24 bits (ptradd:254), a 16-bit scan index that
  wraps where the 24-bit walk would not (byte_loop:30, byte_loop_size:7), the
  address-instruction mode of `genInst` (inst:15), and the Z80N `ADD rr,A/nn`
  forms that would drop bits 16–23 (z80n_add:89, :180).
- **P — every pair is 24 bits (11):** a copy between physical pairs moves all 24
  bits because the emitter does not know at that point which value it moves:
  alu:15, alu:41, cmp:1023, cmp:1040, cmp:1064, copy:185, copy:744, move:890,
  call:710, call:713, byte_loop:125. These become the register-file query
  `pairs24()`; making them value queries (a `ReprWord` copy may use two byte
  loads) changes output and is a part 2 measurement.
- **S — 16-bit storage next to a 24-bit pair (4):** a word store must not write
  a third byte unless the cell owns padding: frame:95, frame:100, move:396,
  inst:1311. Storage facts; they stay ADL-mode queries.
- **I — ADL instruction semantics, text and policy (9):** LDIR counts 24 bits of
  BC (byte_loop:159), `ADD IX,IX` in place (alu:940), inline-asm markers for
  the text passes (inst:1810), the commuted constant multiply kept off Z80
  (muldiv:303), the ADL quarter-square multiply (muldiv:773), ADL parsing of a
  scratch sequence (muldiv:1783), the per-line `.S`/self-load/no-wrap text
  step (codegen:1181), the no-wrap analysis (codegen:1477), TSMC off in ADL
  (codegen:1489). They stay ADL-mode queries.

### Status after part 1 (2026-12-01)

- `ValueRepr`, `Target.ReprOf`, `AssignValueReprs`, `VerifyValueReprs`
  (`value_repr.go`); the verifier found two wrong-code bugs (a 16-bit integer
  used as a pointer without a conversion kept the pair's unspecified upper byte
  as its bank), fixed in `RepairADLPointerTypes`.
- Emitter: `wide24()` uses 37 → 14. Group V (11) reads `repr`/`ptr24`/
  `address24`/`wordInWidePair`; inst:735 (a word load reading a third byte)
  joined group P; group P (12) asks `pairs24()`. `genInst`'s ADL guard (inst:15)
  stays an ADL-mode query, but the address-instruction decision under it
  (`z80AddressInst`) reads representations. Groups S (4) and I (9) are ADL mode.
- `LowerADLConversions` makes moves of the conversions that keep a value's bits
  (pointer→pointer, pointer→u16), decided on representations;
  `NarrowADLPointerTypes` is reduced to relabelling 24-bit pointer types as
  16-bit (its pointer-add repair was dead: `VerifyADLPointers` rejects such adds
  first).
- `verifyADLHeaderWidths`: the widths `adl_upper.go` reads from function-header
  type names are checked against the representations (a slot printed `u8`/`u16`/
  `i16`/`bool` must be a byte or word value).

### Retiring the relabelling (part 2)

Measured by skipping `NarrowADLPointerTypes` (all corpus files still compile):
61 eZ80 products change (corpus, player, C benchmark), because 24-bit pointer
types take the main+alternate pair paths. Steps, each eZ80 byte-identical:

1. `z80ValueWidth(ty)` (37 occurrences: copy 17, call 7, struct_return 4,
   spill 3, term 3, inst 2, ptradd 1, z80n_add 1) becomes a representation width
   (`ReprPtr24` → one pair) taking the value, not the type.
2. The `Ty.Width()` tests in the emitter files (about 150) that can see a
   pointer type: loads/stores, constants (`wordImm` already masks a pointer to
   24 bits), ptr_add/ptr_bump, compares, call arguments/returns, spills and
   their home sizes (`spillBytes`). The others see integer types only.
3. Function headers: any type name outside the narrow set keeps a pair's
   upper byte live in `adlCallUses`/`adlReturnUses`, so a 24-bit pointer's
   name stays safe; `verifyADLHeaderWidths` checks it.
4. eZ80 asserts (`checkEZ80AssertResult`) judge results from the contract
   types after emission; check the 24-bit pointer types judge the same.
5. Delete the relabelling and `SnapshotADLPointerTypes` (the snapshot then
   only restores `LowerADLConversions`' op changes, or that moves before
   allocation if measured neutral).

### `adl_upper.go` rewrites and explicit widths

- **Widening removal where the upper byte is known** (`adlRemoveExtends` →
  `adlReplaceSite`): becomes unnecessary for offsets whose representation fixes
  bits 16–23 at their definition: literals (24-bit immediates), values defined
  by an ext to 24 bits, MLT products. Part 2: a `ReprWord` offset widened once
  as an explicit MIR conversion (a widened-word representation) instead of a
  marked text sequence per use; the text pass then asserts that every 24-bit
  `ADD`/`SBC` operand that is a word has a known upper byte.
- **Hoisting a widening out of a loop** (`adlHoist`): with the widening an MIR
  value, loop-invariant code motion places it; the text hoist becomes a check.
- **Byte zero-extended then widened** (`adlByteExtend`, `adlByteExtendPair`): the
  emitter can emit the 24-bit zero extension of a byte directly when the
  consumer is a 24-bit address (`address24`).
- **Local rewrites** (`adlLocalRewrites`: dead loads, copy forwarding, short
  forms, `EX DE,HL`): peephole cleanup, not width decisions; they stay.
- **Upper-byte liveness across calls and returns** (`adlCallUses`,
  `adlReturnUses`): read from header type names; now verified against the
  representations (`verifyADLHeaderWidths`); part 2 passes the representations
  instead of parsing them.
- Emit-time text steps (`adlShortWordArith`, `adlDropSelfLoads`,
  `adlMarkNoWrap`): `.S` is decided by `addrMode`, which reads representations;
  the self-load drop is an encoding rule. Inline asm is never rewritten (#370's
  masking stays).

### Status after part 2 (2026-12-01)

- **Steps 1–2.** The emitter picks a value's path by width class through
  `regWidth(ty)` (8 = byte register, 16 = one pair, wider = main+alternate
  pair), which is 16 for every pointer; `z80ValueWidth` has the same pointer
  case. In the files that hold `z80cg` methods, `Ty.Width()` uses fell from 154
  to 8 (`PackBytePairs`, `byteLaneType`, `isZ80WideInt`, the module pointer
  type check, and the two width helpers). `wide24()` is unchanged at 14 uses
  plus its definition (groups S and I).
- Helpers that the allocator and the emitter both call (`computeDeadConsts`,
  `directStoreAddressValues`, `callArgumentAddressConstants`,
  `cmpOperandIsWord`, `byteComparison`, `verifySignedWordOperands`) take the
  width test as a parameter. The allocator passes `typeWidth`, the emitter
  and the codegen-time remat repair pass `regWidth`. Each side keeps what it
  saw before: the allocator ran on 24-bit types and the emitter on relabelled
  ones. Making the allocator use `regWidth` too is a follow-up that changes
  output: it was measured at 6 corpus files better by 1 byte
  (`LD (nn),HL` for `LD (nn),DE`) and 12 more files changed, some worse
  (extra `PUSH IY`), so it needs its own measurement.
- Byte-loop codegen asks `IsPointer` instead of comparing with `TyPtr`.
- Sites were found by tracing every `Width()` call on a 24-bit pointer type
  during emission, over the corpus, the player, the large program, the C
  benchmark, the eZ80 assert sweep and fuzz seeds. Type identity comparisons
  were checked by grep.
- **Assert judging (plan item 4).** With 24-bit contract types,
  `AssertValueMatches` masks a pointer result to 24 bits instead of 16.
  `readEZ80Return` already read 24 bits, so a result with a non-zero bank
  could only fail before. The eZ80 sweep gives the same verdicts as main.
- **Step 3.** `NarrowADLPointerTypes` and `SnapshotADLPointerTypes` are deleted.
  `LowerADLConversions` runs once, after the last MIR rewrite and before
  allocation, so no trial emission has to undo it. One eZ80 product changed:
  `examples/c89/func_ptr.c`, where a function-pointer copy coalesces and the
  image goes from 171 to 166 bytes. The 61 products that changed when the
  relabelling was simply skipped are now 0.
- **Step 6.** For module functions, `adlCallUses` and `adlReturnUses` take
  parameter and return widths from the representations (`adlSignatures`).
  Register homes and clobbers still come from the header text. A function
  outside the module falls back to its type names. No measured product
  changed.
- Left: items 4, 5, 7 and 8 of the part 2 plan (representations recorded at
  HIR→MIR lowering, widened words as MIR conversions, `pairs24()` as value
  queries, the target asked by `affinePointerProfitable`, the inliner and the
  splitter), and the allocator follow-up above.

### Tooling: Next machine model (2026-12-03)

`pkg/nextzx` and `mzx --model next` (headless) render line by line and
model the copper, sprites, the tilemap, layer order and blending, clip
windows, Layer 2 scroll and memory mapping, frame and line interrupts,
esxDOS file calls against a host directory (`--sd`, `--sd-write`,
`--sd-rate`) and selectable video timings (`--video`).

The model has since been checked against the Next documentation
(nextreg.txt and ports.txt of the FPGA core repository, the distribution's
COPPER-v0.1c.TXT, NextZXOS_and_esxDOS_APIs.pdf and nexload.asm, and
wiki.specnext.dev) and, where those are silent, the official FPGA core's
VHDL (read only). Corrected: copper start modes 10/11, MOVE timing and
register 0, the $64 line offset; the interrupt-to-display distance per
timing (Pentagon was 68 T off; HDMI 216x312 exists only on core 2.x);
relative sprites under rotated unified anchors and 4-bit relative pattern
numbers; the sprite line limit (a 28 MHz cycle budget, not a count);
collisions outside the clip; the blend modes and the border-under-sprite
rule of the layer mixer; 512-tile mode under the ULA; bank 7 wrap; the
fallback colour reset; several esxDOS register and error details; the NEX
screen flags, Layer 2 screen banks and the loader's register reset (28 MHz);
28 MHz wait states on Z80N data reads. Added: line interrupts, the sprite
attribute mirror registers, the $123B Layer 2 mapping, stencil mode, 60 Hz
timings. In `pkg/z80n` the LDIX group now sets flags like LDI and PIXELDN
wraps at line 255 as the core does; encodings and T-states were confirmed
unchanged, so compiler output does not change. What the sources leave open
is still marked `UNVERIFIED:` in the package sources. Contention is not
modelled. The zxnDMA was added on 2026-12-04 (`pkg/nextzx/dma.go`): ports
$6B and $0B, memory and I/O transfers, continuous and burst modes with the
prescaler, and the bus hold timing of the core's state machine (6N+5 CPU
clocks for a continuous N-byte copy with the reset timing).

## Stage D status (2026-12-03): measured block profiles, opt-in

Decision 5 is implemented as an opt-in path. Without its flags no product
changes (compile_sweep, the Z80N corpus and the eZ80 corpus, benchmark,
player and large program are byte-identical to main).

### Where block weights are read

`loopWeightsFor` (`pbqp_frequency.go`) is the single source; it returns
`LoopWeightBase^min(depth, LoopWeightCap)` (8^depth, capped at 512) and only
when the cost table enables frequency weights, which today is the eZ80 speed
profile (`PolicyLoopAwareAlloc`; `MZ_W39_Z80=1` for Z80). Its readers:

- PBQP node costs: weighted def/use counts (`pbqp.go`);
- call-crossing save costs (`applyCallCrossingCosts`);
- HL/DE pressure for loop-carried words (`applyHLPressureCosts`, W77);
- accumulator pressure (`applyAccumulatorPressureCosts`; without weights it
  has its own ×8-per-level scaling, `accumulatorPressure`);
- copy-affinity edges (`buildCopyAffinity`);
- index-shape costs (`applyIndexShapeCosts`, off by default);
- the eZ80 wide-multiply clobber charge (`wideMulWeights`, capped at 8);
- spill rewrite: Chaitin victim choice by weighted uses and the victim
  guard ratio (`weightedUseCounts`, `victimWeightRatio`, W83).

Loop structure without weights is used elsewhere: the Z80 variant search
prices loops by static trip counts (`variant_cost.go`), the quarter-square
multiply gate and loop rotation ask for natural loops, and the inliners use
size only. These do not read the weights and are unchanged.

### Format and collection

1. `mz ... --profile-map MAP.json` records, at allocation entry, every
   function's MIR hash (sha256 of its dump, 16 hex digits) and, per block,
   label, loop depth, successors and the assembler symbols where an
   execution of the block starts: its label, plus an unreferenced probe label
   (`.__prof_rotN`) placed after each loop-rotation copy of a header test.
   Labels assemble to no bytes; the binary is unchanged (tested).
2. `mze80 -pc-counts FILE` (eZ80) writes `ADDR COUNT` per executed
   instruction address; for Z80/Z80N the existing `mze --profile` heatmap
   (`exec`) is read as is. The C benchmark tools count in process
   (`ez80_bench -profile-out DIR`, `measure -profile-out FILE`).
3. `mzprof fold -map -sym -counts` folds counts into
   `minz.block-profile/v1` JSON (sorted keys): per function the hash and
   every block's count. Blocks whose test the emitter folded elsewhere (a
   header test inside the latch's DJNZ) or that emitted no code (an empty
   arm sharing its successor's address) are corrected by two sound flow
   bounds and an exact derivation, and reported (`repaired`, `shared`,
   `unmapped`). `mzprof report` prints measured vs 8^depth per block;
   `mzprof diff` compares two profiles.
4. `mz ... --profile-use PROFILE.json`: for every function whose hash
   matches, the block weights are count/entry-count (rounded, at least 1,
   at most 4096) instead of 8^depth, in the speed allocation only; on Z80 and
   Z80N, which have no frequency weights, the measured weights switch them
   on. A stale entry (hash differs) or a missing one is reported and the
   function keeps the estimate. Same input and profile give the same output.

Round 2 (profile measured on the round-1 build) gave the same block counts
on the large program's natural source and the same product; on the
restructured source one block shared with an empty arm still differs, with
no effect on the product.

### Measured (profile taken from the same workload)

| | static (main) | measured profile |
|---|---|---|
| large program, natural source | 2,106,881 | 2,157,643 (+2.4 %) |
| large program, restructured | 1,598,144 | 1,601,879 (+0.2 %) |
| natural, early-exit fold on (`MZ_W90_EXITBOUND=1`) | 2,132,368 | 2,117,075 |
| eZ80 C benchmark, geomean | 1 | 1.0007 (worst +1.1 %, 24/26 unchanged) |
| Z80 C benchmark, geomean | 1 | 1.0076 (crc8 +74 %, window_sum −31 %) |
| Z80N C benchmark, geomean | 1 | 1.0086 |
| gap examples | x1–x9 | x4 −17.5 %, x7 +11 %, x9 +0.8 %, others equal |

On the natural source the profile wins in the functions whose hot loop runs
few times per call or has cold arms (−26k, −18.5k, −4.6k, −2k) and loses
in two others (+49k, +28k). With the early-exit fold on, the profile keeps
the loop's induction variable and bound in registers in the function the fold
targets (no spill reloads in the loop; on one profiled picture 8k cycles
faster than that function on main), but the losses elsewhere remain, so fold + profile is
still 10k slower than main. On Z80 the measured weights give the same cycle
counts in every case as switching on the 8^depth weights
(`MZ_W94_STATICW=1`), on Z80N the same geomean, worst and best: there the
effect is the frequency model itself, not the profile's accuracy.

The losses are not wrong frequencies. In the function that loses most, the
measured weights move 16-bit values into IX/IY homes, and the emitter then
copies between IX and HL byte by byte through A (PUSH AF / LD A,IXL / ...)
where the allocator priced a pair copy. Small weight changes cross into
emitter paths the allocator misprices; perturbing the static estimate shows
the same sensitivity (base 7 instead of 8: natural −24.5k, restructured −0.4k,
benchmark and gap examples unchanged except x9 −88; base 10: +9k).
Measured weights are therefore not the binding constraint for allocation
quality on these programs; the allocator's per-location prices are.

### Estimate vs measured

Large program, natural source, dynamic block executions: 45 % run within
a factor √2 of 8^depth, 22 % are 4× hotter (inner loops of 30–300 trips per
entry where 8 or 64 is assumed), 21 % are 2–8× colder (a depth-1 loop of
5–6 trips; arms taken 0–4 % of iterations, which the estimate weighs like the
loop body). C benchmark loops run 30–130 times per entry against 8; each case
has one loop, so the order of values, which is what the allocator uses, is
the same and only 2 eZ80 cases change. No static improvement was enabled: a
better estimate would move the same way as the profile, which does not win
until the emitter-cost mismatch is fixed.

### Tests

`TestBlockProfileRoundTrip`, `TestBlockProfileStale`,
`TestBlockProfileRandomCounts` (pipeline; Z80, Z80N, eZ80), probe and weight
unit tests in `mir2` and fold tests in `blockprof`. `MZ_W94_RANDPROF=seed`
allocates every function with arbitrary weights; the differential fuzzers
run with it (results must not change).

### Next

Price the IX/IY pair copies and byte-wise half moves the emitter really
emits (decision 3) and measure the profile again; uncap the remaining
consumer that bounds weights at 8 only when it was tuned for 8^depth; make
the profile per call site for inlining decisions.

## Decision 3 status (2026-12-03): the allocator learns the emitter's prices (eZ80)

### Inventory

`TestPriceInventory` (`pkg/mir2/price_inventory_test.go`, run with
`MZ_PRICE_INVENTORY=FILE`) builds one probe function per emitter operation
and choice of homes: the parameters arrive in the chosen homes, the
operation runs, and every value kept is stored to its own global, then
every register is overwritten, so the ADL text pass sees exactly what is
live. Each probe runs in three contexts (operands dead after the operation,
live, and live with every other register busy) and is compared with a
probe without the operation. The emitted cycles (ez80emu, after every text
pass) are set against the allocator's charge for the same assignment
(`pbqpProblem`, the solve's cost model, priced on the eZ80 speed table).
`TestPriceInventoryZ80` does the same for the Z80 with static T-states.
Rows: pair copies between HL, DE, BC, IX, IY and a memory home (word and
pointer), byte moves between every byte home, byte and word loads and
stores through every pointer home, word add, sub, compare, add of a
constant, shifts by one, word multiply, byte add with an index-half
operand, call argument and result moves, values live across a call.

What it found, on main before this change (emitted cycles vs charge, dead
context): a word sub with its result in BC copied the operand into BC and
back (27 vs 2); a word add with its result in IX went through HL even when
`ADD IX,DE` applies (10 vs 2); a NEG of an index-pair value copied it to HL
byte by byte through A and the stack (the `PUSH AF / LD A,IXL / LD H,A …`
of the Stage D note); a word in IX stored through HL took the shadow-A
transit and, with HL live, a PUSH/POP HL around it (22 vs 2); a word in IX
stored to a global went byte by byte. A copy between H or L and an index
half costs 5 cycles (shadow A) and between halves of IX and IY 6, charged 1.
Word copies: HL→IX 6, DE/BC→IX 4, IX→any 3 (LEA), HL↔DE 1, primary↔BC 2
(8 with a later 24-bit read), all charged 2.

### Changes

1. Emitter (ADL only): the word copy in NEG and wide truncation is one pair
   copy; `ADD IX,rr` in place; a word SUB's left operand goes straight into
   HL; `LD (nn),IX` into a padded word global; a word in IX/IY stored
   through HL is copied with `LEA` into a free DE/BC; the HL INC/DEC of such
   stores is recognised as restored. A pair store into a padded word cell
   is marked `@adlpad`, so the text pass knows it reads bits 0-15 only and
   keeps byte copies legal upstream. `TestEZ80HomeSequences` runs these
   with random homes, contents and liveness (mutation-checked).
2. One cost source: `copyForms` describes the copy sequences as target
   forms (new forms `FormLDrIXH`, `FormEXAF`, `FormADDIXrr`, checked against
   ez80emu), `Target.copyPrice` prices them, and copy-affinity edges are
   priced per direction from it. `TestEZ80CopyFormsMatchEmitter` checks
   every word pair copy and every byte copy touching an index half against
   what the emitter emits. Byte copies (`CostHalfCopies`) are on by
   default for the eZ80; word copies (`CostWordCopies`) and the word-shift
   home price (`CostShiftHomes`) are opt-in (`MZ_W51_TCOST`).

### Measured (merged main eafeddfc8 = reference)

| | main | emitter (1) | + byte copies (2) |
|---|---:|---:|---:|
| natural source, static | 2,074,919 | 2,061,126 | 2,057,539 |
| natural, measured profile | 2,140,661 | 2,127,560 | 2,127,530 |
| natural, fold on | 2,080,113 | 2,085,125 | 2,081,538 |
| natural, fold on + profile | 2,101,722 | 2,087,069 | 2,087,039 |
| restructured, static | 1,580,542 | 1,565,051 | 1,564,312 |
| restructured, profile | 1,584,091 | 1,568,404 | 1,568,364 |
| eZ80 benchmark (default / size) | 1 / 1 | 1.0000 / 0.9997 | unchanged |

Gap examples: x3 9319→9285, x4 14982→14652, x6 4164→4132, x7
30763→30358, x8 8776→8728, x9 13057→12803; budgets lowered.

Rejected, measured: word copies priced (natural −2.4k, profile −32.7k, but
restructured +4.6k and x9 above its budget); word copies only (natural
+1.2k); word copies with the shift home price (natural −13.9k but
restructured +16.2k and `mul8x8` 2.18x slower). Measured weights still lose
(+3.4 % on the natural source): with word copies priced the gap halves
(+1.8 %), so part of the loss is that price; the rest is in operations
whose cost depends on the result home (shifts, word add/sub into BC or
IX) that the class costs price alike.

Loop weight base 7 instead of 8 (`MZ_W39_LOOPBASE`), retried on top of
(1) and (2): natural 2,057,539 → 2,047,627, restructured 1,564,312 →
1,563,818, x9 12803 → 12715, benchmark and profile results unchanged; now
the default for the eZ80. The early-exit bound fold still loses (natural,
fold on: 2,071,626) and stays opt-in.
