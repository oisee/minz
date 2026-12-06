# ADR 0058 Checked time budgets and sliced loops (stage 2)

## Status

Proposed. Date: 2026-12-06.

## Context

ADR 0057 gives every function of the final Z80 image a sound bound
`min <= T per call <= max`, or the reasons why there is none. A user who
must fit work into a time budget still has to read the report and compare
by hand, and nothing stops a later change from breaking the budget
silently. Work that does not fit one call, typically a counted loop over a
table, has to be split by hand into resumable pieces, and the piece size
found by trial and error.

## Decision

1. **`@budget(N)`.** A Nanz function attribute. After the final image is
   built, the cost report must give the function `max <= N` T-states, else
   compilation fails with `file:line: f: up to X T per call, budget N` or
   `file:line: f: no bound (budget N): <reasons>`. The attribute never
   changes generated code.
2. **Where.** The check runs in `pipeline.CompileHIRSteps` on the product
   it returns, so the compiler CLI and library users get it. It runs only
   when some function carries the attribute (it assembles the image).
   Internal trial compiles (variant search, unroll gate) are marked and not
   checked: their candidates are not products, and failing them would change
   which product is chosen.
3. **Targets.** `-b z80` and `-b z80n`. `-b ez80` is refused before
   compiling, as the cost report refuses it. Compiles that produce no Z80
   image skip the check.
4. **Removed functions.** A budgeted function that inlining and pruning
   removed from the image is an error naming it. Keeping it alive would
   change code for an attribute that promises not to; and a budget on a
   function that does not exist cannot be checked.
5. **Report.** With `--emit-costs`, the function's JSON entry gets an
   optional `budget` field. The format stays version 1: the field is new and
   optional.
6. **`@slices(N)`.** A Nanz function attribute for a parameterless,
   resultless function whose body is one `for i in A..B` loop with constant
   bounds over `u8`/`u16`. The function becomes `name() -> bool`: each call
   runs the next at most `k` iterations and returns `true` on the call that
   completes the loop; a static cursor (one cell per function) then resets
   to `A`. Shape refusals (wrong shape, `return`, `break`/`continue` of the
   sliced loop, writes of `i`, a local that could carry a value between
   iterations, named) are reported by the frontend with `file:line`.
7. **Rewrite at source level.** The frontend rewrites the function before
   lowering into `i = cursor; for step in 0..k { if i < B { body; i += 1 } };
   if i == B { cursor = A; return true }; cursor = i; return false`, with
   `k = B - A` as the frontend's value. After the rewrite it is an ordinary
   function: type checking, lowering, the VM and other backends need nothing
   new. The inner loop has a constant count and no early exit, so the stage-1
   `StaticLoop` proof (with `CallTrips` when the body calls functions)
   bounds it; a guarded body instead of an early `return` keeps that proof.
8. **Choosing k on the final image.** The pipeline compiles clones of the
   module with `k = 1` (refusing an unbounded body with the stage-1 reasons,
   or `one iteration costs up to X T, budget N`), `k = 2`, then the line
   through the measured points solved for `N` and its neighbour, until `k`
   fits and `k + 1` does not (or `k = B - A`); after three estimates it
   bisects; at most 40 trials. The product is compiled once more with that
   `k` and checked as a budget. Module-level recompilation is used rather
   than per-function recompilation in the variant search: the bound must be
   read on the image that is emitted, and the trials are ordinary compiles.
   A sliced loop may not call another `@slices` function, so the searches of
   several functions in one module do not interact and share their trials.
9. **Report.** A `; slices:` line under the header of each `@slices`
   function in the `.a80`, and with `--emit-costs` an optional `slices`
   object (`k`, `trips`, `calls`, `min`, `max`) in its JSON entry.

## Consequences

### Positive
- A time budget becomes part of the source and is re-proved on every build.
- A long counted loop can be spread over calls that each fit a budget,
  with the largest step count the proof allows, without hand-written resume
  logic.
- The error names the function, the proved maximum and the budget, or the
  exact loop, call or instruction that prevents a bound.

### Negative
- A build with budgets assembles and analyses the image once more; a build
  with `@slices` compiles the module 3 to 5 extra times (more if costs are
  far from affine in `k`).
- The guard costs a compare per inner step, and the last call of a pass
  steps through its unused iterations.
- The cursor is static: a sliced function is not re-entrant.
- Bounds are pessimistic where paths are infeasible; a budget can fail on a
  path that never runs.

### Neutral
- Programs without the attribute compile byte-identically.

## Alternatives Considered
- **Checking in the CLI only.** Rejected: library users of the pipeline
  would silently skip it.
- **Keeping budgeted functions alive.** Rejected: it changes code.
- **An early `return` in the inner loop.** Rejected: the `StaticLoop` proof
  refuses loops with early exits, so the inner loop would be unbounded.
- **Estimating k without compiling.** Rejected: allocation and the emitter
  change the per-iteration cost; only the final image is trusted.

## References
- [Budgets](../Budgets_and_Slices.md), [Cost report](../Cost_Report.md)
- [ADR 0057](0057-sound-function-cost-bounds.md)
- `minzc/pkg/pipeline/budget.go`, `minzc/pkg/pipeline/slices.go`,
  `minzc/pkg/hir/slices.go`, `minzc/pkg/nanz/budget.go`
