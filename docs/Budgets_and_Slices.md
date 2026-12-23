# Time budgets: `@budget(N)` and `@slices(N)`

A compiler feature for fitting work into time budgets. `@budget(N)` asks
the compiler to prove that one call of a function takes at most `N`
T-states, and to fail the build when it cannot. `@slices(N)` splits a
counted loop into calls that each fit `N`. The proof is the cost report of
the final Z80 image ([Cost report](Cost_Report.md), ADR 0057). Design:
[ADR 0058](adr/0058-budgets-and-sliced-loops.md).
For code that must take an exact number of T-states (min = max), see
[Exact time](Exact_Time.md).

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
attribute stands directly before `fun`; a function carries at most one of
`@budget` and `@slices`.

After the final image is built (allocation, peephole, branch relaxation,
trampolines), the function's `max` from the cost report must be `<= N`.
Otherwise compilation fails with one line per function, in source order
(here with `@budget(400)` on `sum8`, whose proved maximum is 471 T):

```
prog.nanz:3: sum8: up to 471 T per call, budget 400
prog.nanz:17: strl: no bound (budget 5000): loop at .strl_loop_head1: trip count not proved
```

The second form lists every stage-1 reason, separated by `; ` (see the
reasons table of the cost report).

- **No code changes.** The image is byte-identical to the same program
  without the attribute; the attribute only adds a check.
- **Only when used.** The check assembles and analyses the image, and runs
  only when some function carries `@budget` or `@slices`.
- **Both entry points.** The check runs inside `pipeline.CompileHIRSteps`,
  so the `mz` compiler and every program that compiles through the pipeline
  get it. Internal trial compiles (variant search, unroll gate) are not
  checked; the product they lead to is.
- **`-b z80` and `-b z80n`** are checked. **`-b ez80` is refused**
  (`f: @budget: the cost report does not support -b ez80 yet`; `@slices`
  likewise), before compiling. A compile that produces no Z80 image
  (another backend, or MIR-only output) has nothing to check and skips it.
- **Inlined or removed functions.** A budgeted function must be in the final
  image. If inlining and pruning removed it, compilation fails:
  `f: not in the final image (inlined into its callers or removed); a budget
  needs an emitted function`. The compiler does not keep a function alive
  for its budget, so the attribute never changes code.
- With `--emit-costs`, the function's JSON entry gets an optional
  `"budget": N` field. Consumers of version 1 that ignore unknown fields are
  unaffected.

## `@slices(N)`

```nanz
global buf: [u8; 64]
global acc: u16 = 0

@slices(2000)
fun scan() {
  for i in 0..37 {
    if buf[i] > 100 { acc = acc + u16(buf[i]) }
    buf[i] = buf[i] / 3
  }
}

fun main() {
  while !scan() { }
}
```

### Accepted shape

- No parameters and no result.
- The body is exactly one counted loop `for i in A..B` with constant
  bounds (integer literals or constants), `A < B`, and a `u8` or `u16` loop
  variable.
- The loop body does not `return`, does not `break` or `continue` the
  sliced loop (inside a loop nested in the body they are fine), does not use
  `goto`, labels or `yield`, and does not assign or redeclare `i`.
- Values carried from one iteration to the next live in globals. A local of
  the body whose storage could carry a value into the next iteration is
  refused by name: a fixed-size array local (its constant initialiser is
  applied once, at load), an array or struct local without an initialiser,
  and an address-taken or volatile scalar without an initialiser. Scalar
  locals are fine: they are initialised in every iteration (zero without an
  initialiser).
- The body may call other functions, but not another `@slices` function.

### Semantics

The function becomes `name() -> bool`; callers see that type. Each call
runs the next at most `k` iterations of the loop, in order, and returns
`true` on the call that runs the last iteration (`i = B - 1`); the cursor
then resets to `A`, so the next call starts a new pass. Every other call
returns `false`. A pass takes `ceil((B - A) / k)` calls. The loop's
iterations run exactly as in the unsliced loop, with `i` taking the same
values; only the points where the CPU leaves the function differ.

The cursor is one static cell per function (named `NAME__slice_cursor`,
the width of `i`), initialised to `A`. Because it is static, a sliced
function must not be re-entered (from an interrupt handler or recursively)
while a pass is in progress.

### Choosing k

`k` is the largest iteration count for which the function's `max` on the
**final** image is `<= N`. The compiler never trusts an estimate:

1. It compiles the module with `k = 1`. No bound: refused with the stage-1
   reasons. Over `N`: refused with `one iteration costs up to X T, budget
   N`, where `X` is the whole call with one iteration (entry, the iteration,
   the cursor update and the return).
2. It compiles with `k = 2`; the difference is the cost of one more
   iteration. The line through both points, solved for `N`, is the
   estimate.
3. It compiles the estimate and its neighbour until it holds a `k` that fits
   and `k + 1` that does not (or `k` equals the trip count `B - A`, which
   runs the whole loop in one call). After three estimates it bisects.
4. The product is compiled once more with the chosen `k`, and its budget is
   checked like `@budget(N)`.

"Largest" is proved locally: the chosen `k` fits and `k + 1` was compiled
and does not fit. Costs normally grow with `k`, so no larger `k` fits
either, but the compiler does not compile every larger `k` to prove it.

A typical module needs 3 or 4 trial compiles plus the product, each a full
compile of the module. All `@slices` functions of a module are searched
together, one trial per round.

The rewrite, done on the source-level IR before lowering:

```
var i: T = cursor
for step in 0..k {          // constant count: the cost report bounds it
  if i < B { body; i = i + 1 }
}
if i == B { cursor = A; return true }
cursor = i
return false
```

The inner loop has no early exit, so its trip count is proved; on the last
call of a pass the remaining steps only test `i < B`.

### Refusals

| Message | When |
|---|---|
| `f: @slices needs a function with no parameters and no result` | parameters or a declared result |
| ``f: @slices needs a body that is exactly one `for i in A..B` loop`` | anything else in the body |
| `f: @slices needs constant loop bounds` | a bound that is not a constant |
| `f: @slices needs a u8 or u16 loop variable (got T)` | signed or wider loop variable |
| `f: @slices: loop A..B runs no iterations` | `A >= B` |
| `f: @slices: the loop body must not return` / `break out of the loop` / `use continue` / `use goto or labels` / `yield` | transfers out of the iteration |
| `f: @slices: the loop body assigns the loop variable i` (or `redeclares`) | writes of `i` |
| `f: @slices: local x may carry a value from one iteration to the next; make it a global` | a carried local, see above |
| `f: @slices: the loop body calls the @slices function g` | sliced functions calling each other |
| `f: one iteration costs up to X T, budget N` | `k = 1` does not fit |
| `f: no bound (budget N): <reasons>` | the body has no bound (stage-1 reasons) |

Every message starts with `file:line:` of the attribute.

### Report

- The `.a80` header of each `@slices` function gets one more line (other
  functions are unchanged):

  ```
  ; fun scan() -> bool = F.NZ ; clobbers: ...
  ; slices: 2 iterations per call, 19 calls per pass of 37 iterations, 173..1670 T per call, budget 2000 T
  ```

- With `--emit-costs`, the function's JSON entry gets `"budget": N` and

  ```json
  "slices": {"k": 2, "trips": 37, "calls": 19, "min": 173, "max": 1670}
  ```

  `k` iterations per call, `trips = B - A`, `calls = ceil(trips / k)` per
  pass, and `min`/`max` the bounds of one call (the function's `min` and
  `max`). Both fields are optional additions to format version 1.
- Other backends (`-b c`, ...) have no image to bound: the function keeps
  the bool signature and runs the whole loop in one call. A Z80 compile
  that emits no image (MIR-only output) still chooses `k` with Z80 trial
  compiles.

## `@slices(exact N)`

```nanz
@slices(exact 1500)
fun scan() {
  for i in 0..37 {
    if buf[i] > 100 { acc = acc + u16(buf[i]) }
    buf[i] = buf[i] >> 1
  }
}
```

Like `@slices(N)`, with one more promise: **every** call costs exactly `N`
T-states, the last (short) call of a pass and every branch of the body
included. The function is also an `@exact(N)` function
([Exact time](Exact_Time.md)): the compiler balances every path of the
sliced body on the final image (the `if i < B` guard that skips the steps
after the last iteration included) and pads it to `N`.

- The accepted shape, the semantics (`name() -> bool`, the cursor) and the
  refusals are those of `@slices(N)`, plus those of `@exact`: the body may
  call only functions of exact cost, and its own loops need constant trip
  counts.
- Choosing `k`: the trial compiles balance the function and measure its
  exact cost; `k` is the largest count whose balanced cost is `N`, or at
  most `N - 4` (1-3 T are not a filler in straight code). The product is
  then balanced to exactly `N`.
- The `.a80` header has both lines, and `--emit-costs` gives `"min"`,
  `"max"` and `"exact"` equal to `N`:

  ```
  ; slices: 4 iterations per call, 10 calls per pass of 37 iterations, 1500..1500 T per call, budget 1500 T
  ; exact: 1500 T per call (balanced on the final image)
  ```

Example: [`examples/nanz/exact_slices.nanz`](../examples/nanz/exact_slices.nanz).

## What the numbers mean

The numbers are those of the cost report:

- **CPU T-states** from the function's first instruction up to and
  including its `RET`. The `CALL` that enters it (17 T) is the caller's.
- **Uncontended, no interrupts, no wait states.** Memory contention, I/O
  wait states and interrupt handlers are not included.
- **Sound.** A maximum is printed only when it holds for every execution;
  it can be pessimistic (infeasible paths are counted).
- For `@slices`, `N` bounds each call, not a pass; the work done between
  calls is the caller's.
