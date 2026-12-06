# ADR 0057 Sound per-function T-state bounds on the final image (stage 1)

## Status

Proposed. Date: 2026-12-06.

## Context

Code for 8-bit machines often has to fit a time budget: an interrupt handler,
a step of a fixed-rate loop, a device's timing window. Today the
compiler can tell how many bytes a function takes but not how long it runs.
The only timing model in the pipeline is the static variant scorer
(`pkg/pipeline/variant_cost.go`). It compares candidate products and is
deliberately not a bound: unknown loops are charged 16 trips, it reports only
a maximum, it gives up on calls, and its "risky" regions are judged by a
side condition rather than costed.

Estimates on HIR or MIR are not acceptable either. The emitter adds copies,
saves, trampolines and range relaxation after the last MIR pass; only the
final bytes say what runs.

## Decision

1. **Where.** `mz --emit-costs FILE.json` analyses the final assembled image,
   after allocation, peephole, JRS relaxation and trampolines. It also adds a
   `; cost: MIN..MAX T` line (or `MIN..? T (reason)`) under each function
   header of the `.a80`; without the flag the output is unchanged.
2. **One decoder.** `wcet.Decode` turns listing bytes into control-flow kind,
   targets and taken/not-taken T-states. The variant scorer uses it too, with
   identical results, so the two cannot disagree about control flow. Its
   T-states come from the shared table (`pkg/z80timing`), which tests check
   against the emulator for every opcode of every prefix (an earlier version
   corrected wrong table entries in `wcet/exact.go`; the table was fixed
   instead and `exact.go` now only lists the encodings the report refuses).
3. **Soundness rule.** A number is reported only if it is proved:
   `min <= T(call) <= max` for every execution, measured from the function's
   first instruction to its `RET`, with no interrupts, no contention and no
   wait states. Otherwise `max` is `null` and every reason is listed.
4. **Loops.** Natural loops of the instruction CFG. Trip counts come only
   from proofs: HIR `StaticLoop` facts mapped to emitted labels as the scorer
   maps them, the body of a top-tested loop whose test moved to the latch
   (rotation, or a DJNZ at the latch), and `TermDJNZ` loops entered with a
   constant counter; and, from the image alone, counter loops (DJNZ or
   `DEC r`/`JR NZ` latches, counter written nowhere else in the loop, every
   entry loading the same constant; see the cost report document). No proof
   means no maximum. Never a default count.
5. **Max and min.** Max is the longest path with each loop as
   `back-edges x longest iteration + longest exit path`. Min is the shortest
   path; a proved loop whose only exit is its controlling test contributes
   exactly `back-edges x shortest iteration`, and a loop with another exit
   may leave in its first iteration.
6. **Calls.** Bottom-up over the call graph: `CALL nn` adds 17 T and the
   callee's range, `CALL cc` 17/10, a `JP` or fall-through into another
   function's entry is a tail call. Recursion, `RST`, indirect jumps, `HALT`
   and block repeats are refused with a reason. Runtime helpers are bounded by
   exhaustive emulation when their input domain is finite, recognised by
   their exact bytes (the byte multiply is the first); others are analysed
   like any code and named in the reason when unbounded.
7. **Self-modifying code.** Patching an immediate does not change timing. An
   absolute store into an opcode byte or into any byte of a control transfer
   makes the patched function unbounded.
8. **Targets.** `-b z80` and `-b z80n`; `-b ez80` is refused ("not supported
   yet").
9. **Verification in the same change.** Unit tests on synthetic assembly for
   every rule, with emulator cross-checks; an emulator oracle that runs
   compiled Nanz and C functions with many inputs and fails on any measured
   call outside the bounds; the exhaustive helper and opcode timing tests.
10. **Assembly sources.** `mza --emit-costs` applies the same analysis to
   hand-written assembly. Functions are the labels marked `; @func`, the
   targets of `CALL` and the program entry; a function owns the code
   reachable from its entry without entering another entry. Because humans
   use the stack in ways compiled code does not, every function's stack
   discipline is checked (depth dataflow: balanced at every return and tail
   call, no `LD SP`); a function that fails, and its callers, are unbounded.
   With the depth known, a counter saved by `PUSH`/`POP` of its pair inside
   the loop is proved too. The JSON gains `address`, `size`, `self_max`,
   `worst_path`, `mode` and `assumptions` (additive, still version 1).

## Consequences

### Positive
- Users can check a time budget against a number the compiler stands behind,
  or learn exactly which loop, call or instruction prevents a bound.
- The scorer and the report read one decoder.
- The report exposed wrong entries in the shared timing table.

### Negative
- Bounds are pessimistic where paths are infeasible; the report does not try
  to prove infeasibility beyond the cases above.
- Loops without a compile-time trip count (data-dependent loops, early exits
  that depend on the loop variable) stay unbounded until a later stage adds
  annotations.
- Stores into code through a register are not visible to the analysis.

### Neutral
- The JSON format is versioned (`version: 1`).
- Contention and wait-state models, annotations and loop slicing are later
  stages.

## Alternatives Considered
- **Reusing the variant scorer.** Rejected: it is not a bound (guessed trips,
  max only, no calls).
- **MIR-level estimates.** Rejected: the emitter changes the code afterwards.
- **Fixing the shared timing table first.** Deferred: it changes allocation
  and variant decisions, which needs its own measured change.

## References
- [Cost report](../Cost_Report.md)
- `minzc/pkg/wcet/`, `minzc/pkg/pipeline/cost_report.go`
