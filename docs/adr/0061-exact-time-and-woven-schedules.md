# ADR 0061 Exact-time code and woven schedules

## Status

Stage 1 accepted (issue #431). Stage 2a implemented (`@at` and the
weaver, see below and [Exact_Time.md](../Exact_Time.md)). Stage 2b
implemented (`@after`, coroutine background, `costof`, `@slices(exact N)`;
register ownership by the alternate set only, see below). Stages 2c–2d
proposed.
Date: 2026-12-20; stage 2a 2026-12-21; stage 2b 2026-12-23.

## Context

ADR 0057 bounds every function of the final Z80 image (`min <= T <= max`)
and ADR 0058 checks upper budgets and slices loops to "not more than N" T.
Raster-synchronised code needs more: operations at exact T-states relative
to an anchor (the frame interrupt, a sync point), mixed with ordinary work
that fills the time in between. Done by hand, one unbalanced branch shifts
everything after it.

## Decision

### Stage 1 (implemented)

- `@exact` / `@exact(N)` on a function, and `@exact(N)` on a loop inside an
  exact function. The compiler balances branches on the final image by
  padding the cheaper arm with fillers that touch no live register or flag,
  and proves min = max (= N) with the ADR 0057 analysis. Where it cannot,
  the build fails and names the cause. No second cost model.
- `delay(N)`, N >= 4: the shortest exact filler.
- `@mark("name")` and `mzx --assert-window NAME[@ANCHOR]=LO..HI`: the
  emulator checks every execution of a marked instruction against a
  window. The check is able to fail; tests break it on purpose.
- Uncontended timing only; interrupts off inside exact code.

Details: [Exact_Time.md](../Exact_Time.md).

### Model for the following stages

An exact block is a timeline (a scanline, or a frame made of scanlines).
Four layers share it, from most to least important:

1. **hard** timed operations: the window must hold, or the build fails;
2. **soft** timed operations: a preferred point and a tolerance; the
   compiler may move them inside the tolerance and reports by how much;
   `@optional` operations may be skipped in a period;
3. a **background** task that receives the remaining time in chunks;
4. **fillers**.

Proposed per-operation annotations: `@at(lo..hi)`, `@hard` / `@soft`,
`@jitter(n)`, `@optional`, `@pair` / `@before(x)` / `@after(x)` (grouping,
order and data dependence), `@every(n)` / `@every(lines: k)`, `@atomic`.
Port and memory contention belong to the machine profile, not to
annotations.

**Placement** is a scheduling problem with release times and deadlines.
It is NP-hard in general, but the instances are small (tens of operations,
a few hundred T per line), so dynamic programming over (time, operation)
solves them exactly. Objective: the most T for the background task, minus
penalties for moved soft operations. When no placement exists, the compiler
reports a minimal set of constraints that conflict, not just "does not fit".

**Register ownership** between timed code and the background task is chosen
by cost: the background task in the alternate set (`EXX`, `EX AF,AF'`
counted per gap) or a static split (timed code on IX/IY/A', background on
the main set, free switching, fewer registers).

**Cutting the background task:**

- constant trip count: unroll at compile time and cut along the gaps (no
  run-time overhead, longer code);
- otherwise a coroutine whose resume point lives in a `JP` operand
  (self-modifying, as TSMC already does). Entry costs about 10 T plus the
  register switch, so gaps shorter than roughly 20 T get fillers only.
  Branches inside the task are balanced locally or end the chunk.

`costof(f)` becomes a compile-time constant, so a caller can compensate for
a fixed quantum (for example add a constant to a counter that measures
time in loop turns). `@slices(exact N)` makes every call of a sliced
function cost exactly N.

### Stage 2a (implemented)

- `@at(T)` / `@at(LO..HI)` on a statement of an `@exact` function body or
  an `@exact(N)` loop body; the anchor is the statement's first port
  access, else its first non-stack store.
- Units are the final image's instructions and its balanced branches;
  dependencies come from `pkg/z80effects` (registers, flags, memory with
  constant addresses told apart, ports in order, calls and interrupt
  changes as barriers). `for` loops with literal bounds in such a region
  are unrolled by the front end; other loops are refused.
- Exact scheduler: list scheduling in source order, then branch and bound
  over (time, placed units, known flags) with memoisation; objective: all
  windows hold, least filler before the last anchor, ties by source order.
  Infeasible windows fail the build with the statements, windows and the
  times their dependencies allow.
- The cost report proves each anchor's time on the final image; code
  without `@at` compiles as before.
- Simplification against the model above: hard windows only; register
  ownership stays as the allocator left it (no renaming), so code that
  shares a register with a timed statement keeps its source order.

### Stage 2b (implemented)

- `@after(NAME, N)` / `@after(NAME, LO..HI)`: a timed statement relative to
  the anchor of the timed statement marked NAME in the same region, alone
  or with `@at`; a difference constraint in the scheduler (the statement it
  follows is placed first, the memo key holds the starts the rest depends
  on). Unreachable distances name both statements, the asked distance and
  the one the dependencies and windows allow.
- The stage-1 flag analysis knows the logic instructions (`AND`, `OR`,
  `XOR` reset C; `XOR A`, `SUB A`, `CP A` fix Z, S, P/V and C), which makes
  more 5 and 7 T fillers available in exact code.
- **Coroutine background**: `@background` / `@background(N)` on a function
  and `@weave(job)` after `@exact` on the function whose fillers resume it.
  No new statement: the compiler places the yields (`yield` of generators is
  a pull protocol with a caller-owned frame, not a scheduler point, so it is
  not reused). On the final image the job is cut at its entry, at every
  loop head, wherever control would cross between chunks' code, and, with
  `N`, wherever a chunk would not fit. Each chunk is an exact function
  (stage-1 balancing) of one common cost C; a yield stores the next chunk in
  the operand of the `JP` of `job__resume` (`EXX`, `EX AF,AF'`, `JP`) and
  returns. One resume costs `35 + C` T, `CALL` included; fillers of at
  least that length in woven functions call it. A `; @dispatch` line lets
  the cost report follow the `JP` to every chunk and accept exactly the
  stores that load one of them.
- **Register ownership**: the alternate set (`EXX`, `EX AF,AF'`, 16 T per
  resume, counted). Safe inside exact code because interrupts are off there
  (stage 1 rule); the job may use A, F, BC, DE, HL and memory only, and
  woven functions may not use the alternate set. The static split (timed
  code on IX/IY/A', background on the main set) is deferred: it needs
  allocator constraints across functions.
- `costof(f)`: a link-time `u16` constant (an `EQU` set after balancing)
  equal to the exact cost of the `@exact` function `f`; refused for other
  functions and where `f`'s cost would depend on it (in `f` or its callees).
- `@slices(exact N)`: `@slices(N)` whose sliced function is also
  `@exact(N)`; trials balance it, `k` is the largest count whose balanced
  cost is `N` or at most `N - 4`.
- Deferred to later stages: `@regs(alt)` as an explicit attribute and the
  static split, a cost-driven choice between them, background jobs that
  call functions, and jobs shared by several exact functions with
  different gaps (they work, but the quantum is one for the job).

### Stages

- **2a** weaver for a background task with a constant trip count
  (unrolled); proves the solver; checked in mzx. Done.
- **2b** coroutine background (resume in a `JP` operand), `costof()`,
  `@slices(exact N)`, `@after`; register ownership by the alternate set.
  Done (static split deferred).
- **2c** importance, tolerance, `@optional`, grouping and order.
- **2d** whole frames: `@every`, machine profiles (Pentagon 224 T per line,
  48K 224, 128K 228, Next at its clock), contention on 48K/128K.

Each stage keeps the border-stripes acceptance test from #431 and makes it
harder (2a: a woven beeper; 2c: a soft beeper that the compiler moves while
the border stays put).

## Consequences

### Positive
- Timing becomes a checked property of the source, not of hand counting.
- The same cost analysis serves reports, budgets, slices and exact code.

### Negative
- Fillers cost bytes; balanced code is never faster than its slowest path.
- The weaver adds compile time and a solver to maintain.

### Neutral
- Code without these annotations compiles exactly as before.

## Alternatives Considered

- Hand-balanced assembly with comments: the status quo; fragile.
- A separate scheduling language outside Nanz: more freedom, but a second
  front end; annotations on ordinary code keep one language and one cost
  model.

## References

- Issue #431 and its stage-2 comment.
- ADR 0057 (cost bounds), ADR 0058 (budgets and slices).
- Related practice: hand-scheduled raster kernels on the Atari 2600, modulo
  scheduling for VLIW, precision-timed (PRET) machines.
