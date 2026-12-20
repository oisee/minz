# Cost report: per-function T-state bounds

`mz --emit-costs FILE.json` (and `mza --emit-costs` for hand-written
assembly, see [Assembly sources](#assembly-sources-mza)) reports, for every
function of the final Z80 image, how many T-states one call can take: a proved range `min..max`, or a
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

| `stack pointer written at L` | `LD SP,...` (mza mode: the stack is not tracked past it) |
| `return address popped at L`, `return address exchanged at L` | a `POP`, `INC SP` or `EX (SP)` that reaches the caller's return address (mza mode) |
| `return with unbalanced stack at L (N bytes pushed)`, `tail call with unbalanced stack at L (...)` | a `RET` or a jump into another function with bytes still pushed (mza mode) |
| `stack depth differs at L (N and M bytes pushed)` | two paths, or a loop iteration, reach `L` with different stack depths (mza mode) |
| `call at L is the last instruction of the function` | the bytes after a `CALL` are data (a callee that skips them adjusts its return address) |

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
      ],
      "address": 32768,
      "size": 16,
      "self_max": 471,
      "worst_path": [
        {"loop": ".sum8_loop_body3", "repeats": 7, "iter_max": 49}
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
      ],
      "address": 32784,
      "size": 12
    }
  ],
  "mode": "mz",
  "assumptions": [
    "interrupts are disabled while the function runs (no interrupt handler time)",
    "..."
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
| `exact` | optional: the cost of an `@exact` function, equal to `min` and `max` ([Exact time](Exact_Time.md)); absent otherwise |
| `slices` | optional, `@slices` functions only: `k` iterations per call, `trips`, `calls` per pass, `min`/`max` T per call |
| `loops[].label` | the loop's header label in the `.a80` |
| `loops[].trips` | `[lo, hi]` body iterations allowed by the proof, `null` without one; `lo < hi` when the loop can leave early |
| `loops[].iter` | `[min, max]` T-states of one iteration (header back to header); `max` is `null` if an iteration is unbounded |
| `functions[].address` | entry address in the analysed image (`mz`: the image assembled at `$8000` for the report; `mza`: the program's own addresses) |
| `functions[].size` | bytes of the instructions reachable from the entry without entering another function (shared code counts in every function that reaches it) |
| `functions[].self_max` | bounded functions only: the part of `max` spent in the function's own instructions (its `CALL` instructions included) on the worst path |
| `functions[].worst_path` | bounded functions only, omitted when empty: the calls and loops of one path that realises `max`, in order (below) |
| `mode` | `mz` (compiled by `mz`) or `mza` (hand-written assembly) |
| `assumptions` | what the bounds take for granted, as sentences |

The fields from `address` on were added without a version change: a reader
of the earlier format can ignore them.

A `worst_path` step is one of

- `{"call": F, "t": T}`: a `CALL` of `F`, whose own maximum is `T` (the
  17 T of the `CALL` itself are part of `self_max`);
- `{"tail_call": F, "t": T}`: a jump or fall-through into `F`;
- `{"loop": L, "repeats": N, "iter_max": I, "steps": [...]}`: the loop at
  `L` takes its back edge `N` times, each time along its worst iteration of
  `I` T-states, whose calls and inner loops are `steps`; the path from the
  loop header to the loop's exit (the last, partial iteration) continues with
  the next steps of the enclosing list.

So `max = self_max +` the sum of every call's `t`, each multiplied by the
`repeats` of the loops around it.

## Assembly sources (mza)

Programs written directly in assembler get the same analysis from the
assembler:

```bash
mza prog.a80 -o prog.bin --emit-costs prog.costs.json
mza prog.a80 -o prog.bin --emit-costs prog.costs.json --cost-listing prog.cost.lst
```

For SP used as a data pointer while interrupts may be accepted, see the
[SP-as-data check](SP_Data_Check.md) (`mza --check-sp-data`), which reuses
this decoder and entry discovery.

The source is never changed. `--cost-listing` writes the assembly listing
(address, bytes, source) with a `; cost NAME: MIN..MAX T` line before each
function's first instruction. `-t next` selects the Z80N timings; eZ80
(`-t agon`) and Game Boy targets are refused. The JSON has `"mode": "mza"`.

### Which labels are functions

There are no `; fun` headers in hand-written assembly. The functions are

1. every label marked with the comment `; @func`, written on the label's
   line or on the comment line directly before it (further comment lines
   may come between, a blank line may not);
2. every target of a `CALL nn` or `CALL cc,nn` that is an instruction of
   the image;
3. the program entry (the `END` label, else the first `ORG`).

Call targets are always functions: a `CALL` can be costed only with its
callee's bound, so leaving them out would only turn bounds into refusals.
The directive adds what calls do not reveal: routines entered from outside
the program, interrupt handlers, entries of jump tables. A directive that
marks no label, or marks data, is reported as a warning. Functions are
named by their label (a global label before a scope-qualified local one).

```asm
; @func
draw_row:            ; entered from outside: marked
    LD B, 32
.loop:
    LD (HL), A
    INC L
    DJNZ .loop
    RET
```

A function's code is every instruction reachable from its entry along
jumps, branches, fall-through and the return points of calls, without
entering another function's entry: a jump or fall-through into an entry is a
tail call, costed with that function's bound. Local labels (`.loop`, scoped
to the previous global label) are ordinary jump targets. Code reachable from
two entries without being an entry itself belongs to both and is analysed in
each; this is sound because each function's bound is computed over all the
code any of its executions can run until it returns or tail-calls. Data
after a `CALL` ends the analysis of that path (`call at L is the last
instruction of the function`).

### Stack discipline

The analysis continues after a `CALL` and ends a function at `RET`; both are
right only if every `RET` pops the return address its caller pushed.
Compiled code keeps that rule by construction. For assembly sources it is
checked for every function, by following the stack depth (bytes pushed since
the entry) through the function:

- `PUSH` adds 2, `POP` subtracts 2, `DEC SP` adds 1, `INC SP` subtracts 1;
  a `CALL` leaves the depth unchanged, because the callee is checked by the
  same rule;
- a `POP` or `INC SP` that goes below depth 0 takes the return address, and
  so does `EX (SP),HL/IX/IY` at a depth below 2;
- `LD SP,nn`, `LD SP,HL/IX/IY` and `LD SP,(nn)` refuse;
- `RET`, a taken `RET cc`, `RETI`, `RETN` and tail calls need depth 0;
- every path into an instruction must arrive with the same depth: a branch
  that pushes on one arm only, or a loop that pushes on every iteration,
  refuses.

A function that fails gets `min` 0, no `max`, and the reason. Its callers
are unbounded with `min` 0 as well: once a callee does not return normally,
nothing after the `CALL` is known. This covers SP used as a data pointer
(`LD SP,HL` ... `POP DE` loops), popped return addresses, `PUSH addr / RET`
used as a jump, and data after a `CALL` that the callee skips by adjusting
the return address. `JP (HL)` and `RST` are refused as in compiled code;
`JR $` (wait forever) is a loop without a trip count, or `no path returns`.

Compiled code passes this check: enabled for `mz` output on 105 Nanz and C
examples (1462 functions) and on 300 direct-call fuzz programs, it changed
no bound. `mz` keeps it off.

### Counter loops in assembly

`LD B,n` ... `DJNZ` and `LD r,n` ... `DEC r / JR NZ` loops are proved as in
compiled code. In assembly sources the counter may also be saved and
restored on the stack inside the loop:

```asm
    LD B, 8
.outer:
    PUSH BC          ; save the outer counter
    LD B, 16         ; or CALL something that uses B
.inner:
    ...
    DJNZ .inner
    POP BC           ; restore it
    DJNZ .outer      ; proved: 8 iterations
```

The rule: with the stack depth known before each instruction, a dataflow
from the loop header tracks whether the counter still holds the header's
value and which stack slots (named by depth) hold a copy of it. A `PUSH` of
the counter's pair records a copy; a `POP` of that pair from a slot with a
copy restores the counter; anything else that may write the counter (a
`CALL` included) invalidates it; a `PUSH`, `CALL`, `RST` or `EX (SP)` that
writes a slot drops its copy. The loop is proved when the counter holds the
header's value at every latch decrement on every path. Popping into another
pair, from another slot, after `EX (SP)` on the slot, or on one path only
refuses. The argument needs the assumption that stack memory is written
only by stack instructions.

### Assumptions

Listed in the JSON's `assumptions`:

- interrupts are disabled: `DI`, `EI` and `IM` are timed as instructions,
  an interrupt handler's time is not included, `HALT` is refused;
- uncontended memory and I/O, no wait states;
- code is patched only by stores to absolute addresses: `LD (label+1),A`
  into an immediate is fine unless it is the counter load of a loop proof
  (then the loop is refused); into an opcode or any byte of a jump or call,
  the patched function is refused; stores into code through a register
  pointer are not seen;
- stack memory is written only by stack instructions, not by ordinary
  stores;
- code reached only through indirect jumps, `RST` or interrupts is analysed
  only if marked `; @func`.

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
- `TestAsmEmulatorOracle` (`pkg/wcet`) assembles hand-written routines
  (fill loops, nested loops with the counter saved by `PUSH BC`/`POP BC`, a
  loop of calls, table lookup, branches, a tail call, shared code, a stack
  frame, a patched immediate), runs each on the emulator 200 times with
  random registers and memory and fails if any call, nested calls included,
  lies outside its bounds; it also checks the refusals of `LD SP,HL` loops,
  `JP (HL)`, popped return addresses and `JR $`.
- `TestCostReportEmulatorOracle` (`pkg/pipeline`) compiles Nanz and C
  functions (including 8- and 16-bit divide, modulo and multiply, signed and
  unsigned, with operand edge values) in speed and size modes, runs every function with many inputs on
  the emulator and fails if any measured call lies outside its bounds.
