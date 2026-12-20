# ADR 0061 Exact-time code and woven schedules

## Status

Stage 1 accepted (this change, issue #431). Stages 2a–2d proposed.
Date: 2026-12-20.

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

### Stages

- **2a** weaver for a background task with a constant trip count
  (unrolled); proves the solver; checked in mzx.
- **2b** coroutine background (`yield`, resume in a `JP` operand),
  `costof()`, `@slices(exact N)`, `@regs(alt)`.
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
