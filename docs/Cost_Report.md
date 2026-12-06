# Cost report: per-function T-state bounds

`mz --emit-costs FILE.json` reports, for every function of the final Z80
image, how many T-states one call can take: a proved range `min..max`, or a
minimum and the reasons why there is no maximum. It is meant for fitting work
into a time budget. Design: [ADR 0057](adr/0057-sound-function-cost-bounds.md).

```bash
mz prog.nanz -o prog.a80 --emit-costs prog.costs.json
mz prog.nanz -b z80n -o prog.a80 --emit-costs prog.costs.json
```

With the flag, each function header in the `.a80` gets one more comment line:

```
; fun sum8() -> u8 = A ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L
; cost: 471..471 T
...
; fun strl(p: ptr = DE) -> u16 = HL ; clobbers: ...
; cost: 32..? T (loop at .strl_loop_head1: trip count not proved)
```

Without the flag the output is byte-identical to a build without it.

## What the numbers mean

- **CPU T-states**, from the function's first instruction up to and including
  its `RET` (or the end of the function it tail-calls). A `CALL` to the
  function costs 17 T more, charged to the caller.
- **Uncontended, no interrupts, no wait states.** Memory contention, I/O wait
  states and interrupt handlers are not included. Machine-specific adders are
  a later stage.
- Timings are Zilog's, as executed by the in-repo emulator; Z80N extensions
  use their documented timings with `-b z80n`.

## Soundness rule

A bound is printed only if it holds for **every** execution: for any inputs,
`min <= T(call) <= max`. When that cannot be proved, `max` is `null` and the
reasons are listed; `min` is still a valid lower bound. The analysis never
guesses: a loop without a proved trip count has no maximum.

Bounds are computed on the final assembled bytes (after register allocation,
peephole, branch relaxation and trampolines), with:

- **Paths.** `max` is the longest path through the function's control-flow
  graph, `min` the shortest. Both arms of every branch are possible unless
  proved otherwise, so `max` can include paths that never run.
- **Loops.** A loop is costed as `back edges x iteration + exit path`. Trip
  counts come only from proofs:
  - compiler proofs: constant-bound counted loops whose body cannot leave
    early or change the counter (direct calls of functions without captures
    are allowed in the body: they cannot write the counter), the same loops
    after their test moved to the bottom, and DJNZ loops entered with a
    constant counter;
  - **counter loops**, proved on the image alone: every back edge is a
    `DJNZ` to the loop header, or a `JR NZ`/`JP NZ` to it whose only
    predecessor is a `DEC r` directly before it, and each such latch falls
    through out of the loop; no other instruction of the loop writes `r`
    (register effects come from the disassembled bytes; a `CALL`, `RST`,
    block instruction, indirect jump or any instruction with unknown effects
    refuses); and on every path into the header the last write of `r` is the
    same `LD r,n` or `LD rr,nn`, whose operand no absolute store patches.
    The loop then runs at most `n` times (256 for 0), exactly `n` when the
    latches are its only exits. The compiler's inline divide and 16-bit
    multiply loops and hand-written assembly of this shape are covered.

  A loop that can leave early is bounded by its full trip count for `max` and
  may leave in its first iteration for `min`.
- **Calls.** `CALL nn` adds 17 T plus the callee's range; `CALL cc` adds that
  when taken and 10 T when not. A `JP` (or fall-through) into another
  function's entry is a tail call and adds the callee's range. Callees are
  bounded first.
- **Runtime helpers.** A helper whose input domain is finite is bounded by
  running it on every input; it is recognised by its exact bytes, so a
  changed helper loses the bound. The 8-bit multiply `__mul8` is
  `343..463 T`. Other helpers are analysed like ordinary code.
- **Self-modifying code.** Patching an instruction's immediate operand is
  fine. A store to a fixed address that hits an opcode byte, or any byte of a
  jump or call, makes the patched function unbounded. Stores into code
  through a register are not detected.

## Reasons

| Reason | Meaning |
|---|---|
| `loop at .L: trip count not proved` | no proof of the loop's trip count (data-dependent condition, early exit depending on the loop variable, indirect call or callback in the body, ...) |
| `call F: no bound` | a callee has no maximum (its own entry lists why) |
| `helper F: no bound` | a runtime helper has no maximum |
| `call to $NNNN: not a function of the image` | call to ROM, the OS or another address outside the compiled functions |
| `recursion: F calls itself`, `recursion through [F G]` | recursive call cycle |
| `RST $NN at L: restart target not modelled` | restart instruction |
| `indirect jump at L` | `JP (HL)`, `JP (IX)`, `JP (IY)`, Z80N `JP (C)` |
| `HALT at L` | waits for an interrupt |
| `LDIR at L: repeat count not proved` | block repeat (`LDIR`, `LDDR`, `CPIR`, `CPDR`, `INIR`, `INDR`, `OTIR`, `OTDR`, `LDIRX`, `LDDRX`, `LDPIRX`) |
| `opcode patched: F stores into the instruction at L` | self-modifying code changes an opcode or a branch |
| `jump into the body of F at L`, `control leaves the function at L to $NNNN` | control transfer that is not a call, return or tail call |
| `irreducible control flow in F` | a cycle with more than one entry; only `min` is given |
| `no path returns` | the function never returns |
| `unsupported instruction encoding at L` | an encoding whose timing or control flow is not modelled |

`-b ez80` is refused: "not supported yet".

## JSON format

```json
{
  "version": 1,
  "target": "z80",
  "model": "cpu-uncontended",
  "functions": [
    {
      "name": "sum8",
      "min": 471,
      "max": 471,
      "status": "bounded",
      "reasons": [],
      "callees": [],
      "loops": [
        {"label": ".sum8_loop_body3", "trips": [8, 8], "iter": [49, 49]}
      ]
    },
    {
      "name": "strl",
      "min": 32,
      "max": null,
      "status": "unbounded",
      "reasons": ["loop at .strl_loop_head1: trip count not proved"],
      "callees": [],
      "loops": [
        {"label": ".strl_loop_head1", "trips": null, "iter": [56, 56]}
      ]
    }
  ]
}
```

| Field | Meaning |
|---|---|
| `version` | format version, currently 1 |
| `target` | `z80` or `z80n` |
| `model` | `cpu-uncontended`: CPU T-states, no contention, no interrupts |
| `functions[].name` | function name as in the `; fun` header; runtime helpers by label |
| `min`, `max` | T-states per call (first instruction to `RET`); `max` is `null` when unbounded |
| `status` | `bounded` or `unbounded` |
| `reasons` | why `max` is `null` (empty when bounded) |
| `callees` | functions called or tail-called |
| `budget` | optional: the function's `@budget` or `@slices` limit in T-states ([Budgets](Budgets_and_Slices.md)); absent otherwise |
| `slices` | optional, `@slices` functions only: `k` iterations per call, `trips`, `calls` per pass, `min`/`max` T per call |
| `loops[].label` | the loop's header label in the `.a80` |
| `loops[].trips` | `[lo, hi]` body iterations allowed by the proof, `null` without one; `lo < hi` when the loop can leave early |
| `loops[].iter` | `[min, max]` T-states of one iteration (header back to header); `max` is `null` if an iteration is unbounded |

## Verification

- `pkg/wcet` unit tests cover every rule on synthetic assembly and compare
  with the emulator where a function runs.
- `TestSeqWritesMatchesEmulator` checks the register writes the counter-loop
  proof relies on against the emulator, for every fall-through opcode of
  every prefix in random machine states.
- `TestExactTimingMatchesEmulator` checks the timing of every opcode of every
  prefix against the emulator, including both arms of conditional
  instructions.
- `TestByteMultiplyHelperExhaustive` runs the multiply helper on all 65536
  inputs.
- `TestCostReportEmulatorOracle` (`pkg/pipeline`) compiles Nanz and C
  functions (including 8- and 16-bit divide, modulo and multiply, signed and
  unsigned, with operand edge values) in speed and size modes, runs every function with many inputs on
  the emulator and fails if any measured call lies outside its bounds.
