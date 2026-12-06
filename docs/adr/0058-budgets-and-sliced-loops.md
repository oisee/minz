# ADR 0058 Checked time budgets and sliced loops (stage 2)

## Status

Proposed. Date: 2026-12-06.

## Context

ADR 0057 gives every function of the final Z80 image a sound bound
`min <= T per call <= max`, or the reasons why there is none. A user who
must fit work into a time budget still has to read the report and compare
by hand, and nothing stops a later change from breaking the budget
silently.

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

## Consequences

### Positive
- A time budget becomes part of the source and is re-proved on every build.
- The error names the function, the proved maximum and the budget, or the
  exact loop, call or instruction that prevents a bound.

### Negative
- A build with budgets assembles and analyses the image once more.
- Bounds are pessimistic where paths are infeasible; a budget can fail on a
  path that never runs.

### Neutral
- Programs without the attribute compile byte-identically.

## Alternatives Considered
- **Checking in the CLI only.** Rejected: library users of the pipeline
  would silently skip it.
- **Keeping budgeted functions alive.** Rejected: it changes code.

## References
- [Budgets](../Budgets_and_Slices.md), [Cost report](../Cost_Report.md)
- [ADR 0057](0057-sound-function-cost-bounds.md)
- `minzc/pkg/pipeline/budget.go`, `minzc/pkg/nanz/budget.go`
