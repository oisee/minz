# Exact time: `@exact`, `delay(N)`, `@mark` and `mzx --assert-window`

Raster code on the ZX Spectrum needs some operations at exact T-states: one
`OUT` per scanline, a write inside a window of a few T. This is the first
version of cycle-exact code in MinZ (issue #431):

- `@exact` / `@exact(N)` on a function: every call takes the same number of
  T-states (`N` when given). The compiler balances branches by padding the
  shorter side, or fails the build and says why.
- `@exact(N)` on a loop inside an `@exact` function: every iteration takes
  exactly `N` T.
- `delay(N)`: wait exactly `N` T.
- `@mark("name")`: a label in the image, for timing checks.
- `mzx --assert-window`: the emulator checks that each marked point runs
  inside a window of T-states after an anchor, and reports the slack.

Everything is proved on the **final Z80 image** with the cost report
([Cost report](Cost_Report.md), ADR 0057), the same analysis as
[`@budget` and `@slices`](Budgets_and_Slices.md). There is no second cost
model.

Not in this version: self-accounting for code that cannot be balanced
statically (a counter and a compensating jump into a sled), weaving a timed
and an untimed process, contended timing (48K/128K ULA contention). A woven
beeper (the second half of the issue's acceptance example) needs the weave
and is left for later.

## `@exact` and `@exact(N)`

```nanz
global hits: u8 = 0
global total: u16 = 0

@exact
fun step(v: u8) {
  if v > 10 {
    total = total + u16(v) * 3
    hits = hits + 1
  } else {
    hits = hits - 1
  }
}
```

The attribute stands directly before `fun`, like `@budget(N)`; a function
carries one attribute of the three. `N`, when given, is a positive integer
literal (decimal or `0x` hex) in T-states, counted like the cost report:
from the function's first instruction up to and including its `RET`; the
caller's `CALL` (17 T) is not included.

After the image is built (allocation, peephole, branch relaxation), the
compiler balances the function, assembles, and repeats until nothing is left
to pad. Then the cost report of the product must give `min = max` (`= N`).
With `--emit-costs`, the function's entry has `"exact": T` next to
`"min": T, "max": T`, and the `.a80` header gets a line:

```
; fun step(v: u8 = A) ; clobbers: A, ...
; exact: 167 T per call (balanced on the final image)
```

### How branches are balanced

Each region of the function is balanced separately: every loop body,
innermost first, and the function around its loops (inner loops counted as
their exact totals). For every conditional jump or return the compiler
computes, per arm, the longest cost to the end of the region and pads the
shorter arm by the difference. The pad goes where only that arm runs:

| Arm | Where the pad goes |
|---|---|
| fall-through of `JP cc` / `JR cc` | right after the jump |
| taken arm, target has no other predecessor | at the target |
| taken arm, target is a join | a trampoline after the function's last instruction: the jump goes to a new label, the pad, `JP target` (10 T) |
| returning arm of `RET cc` | `RET cc` is first rewritten to `JP !cc,skip` / `RET` / `skip:` |

When the difference cannot be built from safe fillers (below), both arms grow
by the same extra amount until both can; that keeps their difference and is
the neighbour swap of the issue (a `NOP` becomes a 5, 6 or 7 T filler). A
`JR cc` whose trampoline cannot be filled becomes `JP cc` (10 T on both arms).

`@exact(N)` above the balanced cost `M` adds `N - M` at the entry (when no
loop returns to it), else on both arms of the first branch every path runs,
else before every return.

### Loops

A loop is fine when its trip count is a proved constant (the cost report's
loop facts: `for i in A..B` with constant bounds, DJNZ loops with a constant
counter) and it has one exit. A data-dependent loop is refused.

`@exact(N)` before a loop inside an `@exact` function makes every iteration
take exactly `N` T:

```nanz
@exact
fun stripes() {
  var c: u8 = 0
  @exact(224) for i in 0..192 {
    if (i & 7) == 0 {
      c = colours[i >> 3]
    }
    border(c)
  }
}
```

The iteration is measured from a point of the loop back to the same point,
which is the time between two passes through any statement of the body. The
compiler balances the body and pads the loop's header by `N` minus the
balanced iteration. `for`, `while` and `loop` are accepted. With
`--emit-costs`, the loop's entry shows `"iter": [224, 224]` and
`"trips": [192, 192]`.

### Calls

An `@exact` function may call a function whose cost is exact (`min = max`):
another `@exact` function (balanced first), a straight-line function, a
helper with one cost. Calls into functions with a range of costs are
refused. A conditional call (`CALL cc`) with unequal arms is refused: both of
its arms continue at the next instruction, so no pad runs on one arm only.

An `@exact` function is never inlined (the compiler copies no function with
inline assembly into its callers), so the balanced body is the one that
runs.

## Fillers

Fillers change no register or flag whose value is read later. The compiler
knows which registers are dead (liveness over the final image; after `RET`
the function's results and every register outside its clobber list are
live) and which flags have a known value (after a conditional jump each arm
knows its flag).

| Filler | T | Needs |
|---|---|---|
| `NOP` | 4 | nothing |
| `JP $+3` | 10 | nothing |
| `PUSH HL` / `POP HL` | 21 | nothing (writes two bytes below SP, as a `CALL` does) |
| `LD r,0` | 7 | a dead register `r` |
| `INC rr` | 6 | a dead pair `rr` |
| `RET cc` not taken | 5 | a flag of known value (`cc` false) |
| `JR cc,$+2` not taken | 7 | Z or C of known value |
| `SCF` | 4 | dead flags; makes C known for the two above |
| `LD B,k` / `DJNZ $` | 13k+2 | dead B; `PUSH BC` / `POP BC` around it otherwise (+21) |

The search takes the fewest bytes. From 4 T, NOP and the 5, 6 and 7 T
fillers make every count except where the context lacks them; a remainder of
1-3 T is never an instruction of its own but a 5, 6 or 7 T filler in place
of a NOP. Long waits use whole 256-turn DJNZ loops plus a shorter one and a
remainder.

The never-taken `RET cc` and `JR cc` read a flag. The cost report proves
that they never branch from the same flag analysis
(`wcet.Facts.FlagPrune`), which it uses for images that contain exact-time
code.

## `delay(N)`

```nanz
delay(1000)   // exactly 1000 T
```

A statement. `N` is an integer literal, at least 4 and at most 1048576.
`delay` stays an ordinary name: a program that declares its own `fun delay`
calls that.

`delay(N)` declares that it may use F, B and C, so the allocator keeps
values out of them across it; the filler uses what is dead there. `delay(5)`
is a `RET cc` that never branches and needs a flag of known value, which
exists right after a branch (`if x == 0 { delay(5) ... }`); in straight
code, `delay(5)` is refused. Every other `N >= 4` works wherever F, B and C
are free.

Like `@exact`, the fillers are chosen on the final image, so the time is
exact whatever the allocator did around it. On other backends than `-b z80`
and `-b z80n` the statement has no time to keep: `-b ez80` refuses it.

## `@mark("name")`

```nanz
@mark("stripe_out")
asm z80 (in c) { OUT (0xFE), A }
```

A statement that leaves the local label `.mark_name` at that point of the
function: the time a marker is reached is the time the next instruction
starts. A name is used once per program. The assembler's symbol file names
it `function.mark_name`.

## `mzx --assert-window`

The headless emulator (`go build -tags mzx_headless -o mzx ./cmd/mzx`)
checks marked points while it runs:

```bash
mz exact_border_stripes.nanz -o stripes.sna
mz exact_border_stripes.nanz -o stripes.a80
mza stripes.a80 -o stripes.bin -s stripes.sym
mzx --model pentagon --snapshot stripes.sna --frames 5 \
    --symbols stripes.sym --assert-window stripe_out@stripe_out=224..224
```

```
timing stripe_out@stripe_out=224..224: ok: 764 checks, measured 224..224 T, slack 0 T early / 0 T late
```

`--assert-window NAME[@ANCHOR]=LO..HI` (repeatable): every execution of the
marker `NAME` must come `LO..HI` T after the anchor:

| Anchor | Measured from |
|---|---|
| `int` (default) | the start of the frame, when the ULA raises the interrupt |
| another marker | its most recent execution (checks before its first execution are skipped) |
| `NAME` itself | the previous execution of `NAME` in the same frame: the period |

`--symbols FILE` is an `mza -s` symbol file; a marker is found by its name,
or as `.mark_NAME` in any function. The report prints, per window, the
number of checks, the measured range and the slack to both edges; a window
with a check outside it, or never checked, fails, and `mzx` exits with
status 1. `--assert-window` uses the emulator's execution trap and does not
combine with `--trd` or `--rzx`.

Timing is the emulator's: uncontended on `--model pentagon`. On `48k` and
`128k` contention applies, which the cost report does not model. Keep
interrupts off (`DI`) inside exact code.

## Examples

- [`examples/nanz/exact_border_stripes.nanz`](../examples/nanz/exact_border_stripes.nanz):
  one `OUT (254),A` per scanline from a colour table, loop body
  `@exact(224)`. Without `@exact` the stripe edges move and the period check
  fails; `@exact(225)` fails it by one T.
- [`examples/nanz/exact_delay.nanz`](../examples/nanz/exact_delay.nanz):
  `delay(1000)` and `delay(37)` measured between markers.
- [`examples/nanz/exact_mark_window.nanz`](../examples/nanz/exact_mark_window.nanz):
  an `@exact` function with a data-dependent branch writes the port the same
  number of T after a sync point every frame.

## Refusals

Every message starts with `file:line:` of the attribute or statement, then
the function.

| Message | When |
|---|---|
| `expected @exact or @exact(N) with N a positive integer number of T-states` | malformed attribute |
| `@exact must be the only attribute of the function` | with `@budget`, `@slices` |
| `@exact must be followed by a function declaration (fun ...)` | anything else after it at top level |
| `@exact(N) on a loop needs an @exact function around it` | loop attribute outside an exact function |
| `@exact(N) inside a function must be followed by a loop (for, while or loop)` | any other statement |
| `f: @exact: no exact cost: loop at .L: trip count not proved` | a data-dependent loop, a loop left by `break` (and the cost report's other reasons) |
| `f: @exact: loop at .L runs a..b times (more than one exit)` | a proved loop that can also leave early |
| `f: @exact: calls g at X, which takes a..b T; @exact calls only functions whose cost is exact` | a call with a range of costs |
| `f: @exact: cannot balance the conditional call at X: ...` | `CALL cc` with unequal arms |
| `f: @exact: cannot balance the branch at X: the arm to .L costs a T, the fall-through arm costs b T; no safe filler closes the difference (live: ...)` | no filler fits |
| `f: @exact: takes M T, D T over @exact(N)` | the balanced cost exceeds `N` |
| `f: @exact: balanced at M T; the missing D T fit neither at the entry, nor on both arms of the first branch, nor before X (...)` | `N - M` cannot be added on every path, e.g. 1-3 T in straight code |
| `file:line: an iteration takes I T, D T over @exact(N)` | a loop body longer than `N` |
| `f: @exact: is recursive; ...`, `has irreducible control flow` | |
| `f: @exact: not in the final image ...` | the function was removed |
| `@exact and delay(N) support -b z80 and -b z80n; -b ez80 ...` | `-b ez80` |
| `delay(N): no instruction takes less than 4 T; ask for at least 4 ...` | `N < 4` |
| `delay(N): no safe filler of N T here (live: ...)` | e.g. `delay(5)` without a known flag |
| `@mark("x") is already used on line L` | a duplicate marker |

## What the numbers mean

As in the cost report: CPU T-states, uncontended, no interrupts, no wait
states; timings as executed by the in-repo emulator. The balanced code is
exact for every input: each path of the function, or of the loop body,
takes the same time.
