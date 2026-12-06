# Time budgets: `@budget(N)`

A compiler feature for fitting work into time budgets. `@budget(N)` asks
the compiler to prove that one call of a function takes at most `N`
T-states, and to fail the build when it cannot. The proof is the cost report
of the final Z80 image ([Cost report](Cost_Report.md), ADR 0057). Design:
[ADR 0058](adr/0058-budgets-and-sliced-loops.md).

## `@budget(N)`

```nanz
global buf: [u8; 16]

@budget(600)
fun sum8() -> u8 {
  var s: u8 = 0
  for i in 0..8 { s = s + buf[i] }
  return s
}
```

`N` is a positive integer literal (decimal or `0x` hex), in T-states. The
attribute stands directly before `fun`; a function carries at most one
attribute of this family.

After the final image is built (allocation, peephole, branch relaxation,
trampolines), the function's `max` from the cost report must be `<= N`.
Otherwise compilation fails with one line per function, in source order:

```
prog.nanz:3: sum8: up to 645 T per call, budget 600
prog.nanz:17: strl: no bound (budget 5000): loop at .strl_loop_head1: trip count not proved
```

The second form lists every stage-1 reason, separated by `; ` (see the
reasons table of the cost report).

- **No code changes.** The image is byte-identical to the same program
  without the attribute; the attribute only adds a check.
- **Only when used.** The check assembles and analyses the image, and runs
  only when some function carries `@budget`.
- **Both entry points.** The check runs inside `pipeline.CompileHIRSteps`,
  so the `mz` compiler and every program that compiles through the pipeline
  get it. Internal trial compiles (variant search, unroll gate) are not
  checked; the product they lead to is.
- **`-b z80` and `-b z80n`** are checked. **`-b ez80` is refused**
  (`f: @budget: the cost report does not support -b ez80 yet`), before
  compiling. A compile that produces no Z80 image (another backend, or
  MIR-only output) has nothing to check and skips it.
- **Inlined or removed functions.** A budgeted function must be in the final
  image. If inlining and pruning removed it, compilation fails:
  `f: not in the final image (inlined into its callers or removed); a budget
  needs an emitted function`. The compiler does not keep a function alive
  for its budget, so the attribute never changes code.
- With `--emit-costs`, the function's JSON entry gets an optional
  `"budget": N` field. Consumers of version 1 that ignore unknown fields are
  unaffected.

## What the numbers mean

The numbers are those of the cost report:

- **CPU T-states** from the function's first instruction up to and
  including its `RET`. The `CALL` that enters it (17 T) is the caller's.
- **Uncontended, no interrupts, no wait states.** Memory contention, I/O
  wait states and interrupt handlers are not included.
- **Sound.** A maximum is printed only when it holds for every execution;
  it can be pessimistic (infeasible paths are counted).
