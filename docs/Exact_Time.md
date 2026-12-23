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
- `@at(T)` / `@at(LO..HI)` on a statement inside an exact region: the
  compiler weaves the region's other code around it so that the statement's
  port write (or store) happens at that time (ADR 0061 stage 2a).
- `@after(NAME, N)` / `@after(NAME, LO..HI)`: the same, relative to the
  anchor of another timed statement marked `@mark("NAME")`.
- `@background fun job()` and `@exact @weave(job) fun f()`: a background
  job that runs as a coroutine in the gaps of exact code, every resume of
  the same exact cost (ADR 0061 stage 2b).
- `costof(f)`: the exact cost of an `@exact` function as a `u16` constant.
- `@slices(exact N)`: a sliced loop whose every call takes exactly `N` T
  ([Budgets and slices](Budgets_and_Slices.md)).

Everything is proved on the **final Z80 image** with the cost report
([Cost report](Cost_Report.md), ADR 0057), the same analysis as
[`@budget` and `@slices`](Budgets_and_Slices.md). There is no second cost
model.

Not in this version: self-accounting for code that cannot be balanced
statically (a counter and a compensating jump into a sled), contended
timing (48K/128K ULA contention).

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
live) and which flags have a known value: after a conditional jump each arm
knows its flag; `AND`, `OR` and `XOR` (any operand) reset C; `XOR A`,
`SUB A` and `CP A` also fix Z, S and P/V; `SCF` sets C and `CCF` inverts a
known C (values as the Z80 manual defines them).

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
exists right after a branch (`if x == 0 { delay(5) ... }`) or a logic
instruction (`AND`, `OR`, `XOR` reset C); in straight code without one,
`delay(5)` is refused. Every other `N >= 4` works wherever F, B and C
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

## `@at`: timed statements and weaving

```nanz
@exact
fun scanline() {
  @at(21) @mark("tone") asm z80 { LD A, (cur) / SET 4, A / OUT (0xFE), A }
  var h: u8 = cur
  for k in 0..6 {
    h = h + k
  }
  cur = h & 7
  @at(133) @mark("edge") asm z80 { LD A, (cur) / OUT (0xFE), A }
}
```

`@at(T)` or `@at(LO..HI)` stands before a statement of an **exact
region**: the body of an `@exact` function, or the body of an `@exact(N)`
loop (the innermost one around the statement). T is in T-states from the
start of the region's body: the function's first instruction, or the first
instruction of the loop body (one iteration starts there). The statement is
**timed**; every other instruction of the region is **background**.

The **anchor** of a timed statement is its first instruction with an effect
outside the CPU: its first port access (`IN`/`OUT` family), otherwise its
first memory store that is not a push. The anchor must start inside the
window; the rest of the statement is code like any other. `@mark("x")`
inside the timed statement, or written directly before or after `@at(...)`,
labels the anchor itself, so `mzx --assert-window` measures what the window
promises.

### What the compiler does

On the final image, after the usual balancing (branches only, no padding
of targets yet):

1. The region's body becomes a list of **units**: one per instruction, and
   one per balanced `if` (the branch, both arms and their trampolines, with
   one fixed cost). A `for` with literal bounds inside a region that holds
   `@at` is unrolled by the front end (up to 64 turns) with the loop
   variable replaced by its value; a loop that remains is refused.
2. **Dependencies** keep the source order of every pair of units that
   share a register or a flag (read/write, write/read, write/write), of
   memory accesses where one writes (unless both addresses are distinct
   constants; addresses through `HL`, `DE`, `BC`, `IX`, `IY` count as
   constant when the source order loaded the pair with a constant), of port
   accesses, and of calls, interrupt changes and unknown instructions with
   everything.
3. A **scheduler** looks for an order within the dependencies and
   **fillers** (the stage-1 fillers, which touch no live register or flag)
   so that every anchor starts in its window and the body takes exactly the
   time its region leaves for it: `N` minus the loop control for an
   `@exact(N)` loop, `N` minus the return for an `@exact(N)` function, its
   own length for a plain `@exact` function. Fillers go just before an
   anchor and at the end of the body. Among the schedules that work it
   takes the one with the least filler before the last anchor (background
   work as early as possible), ties broken by source order. The search is
   exact: list scheduling in source order first, then branch and bound over
   (time, units placed, known flags), so "no schedule" is a proof, not a
   heuristic giving up (a step limit exists and says so when it is hit).
4. The body is rewritten in the new order, balanced as usual (targets
   padded), and the cost report proves each anchor's time on the final
   image: one cost on every path from the start of the region, inside the
   window.

The `.a80` header of the function lists the result:

```
; exact: 154 T per call (balanced on the final image)
; timed: exact_weave_beeper.nanz:31 @at(21): OUT ($FE),A starts at 21 T (woven)
; timed: exact_weave_beeper.nanz:40 @at(133): OUT ($FE),A starts at 133 T (woven)
```

With `--emit-costs`, the function's entry has `"timed": [{"at": ..., "lo":
..., "hi": ..., "t": ..., "anchor": ...}]`.

### `@after`: relative windows

```nanz
@at(21) @mark("tone") asm z80 { LD A, (cur) / SET 4, A / OUT (0xFE), A }
...
@after(tone, 112) @mark("edge") asm z80 { LD A, (cur) / OUT (0xFE), A }
```

`@after(NAME, N)` or `@after(NAME, LO..HI)` before a statement of an exact
region times it relative to another timed statement: its anchor starts `N`
(or `LO..HI`, both `>= 0`) T after the anchor of the timed statement that
carries `@mark("NAME")` in the same region. It may stand alone or together
with `@at` (both must hold), in any order with `@at` and `@mark`. The
scheduler treats it as a difference constraint: the statement it follows is
placed first, and its own window is the intersection of `@at` with
`start(NAME) + LO..HI`. The cost report proves the distance on the final
image; the `.a80` header says

```
; timed: exact_weave_beeper.nanz:42 @after(tone, 112): OUT ($FE),A starts at 133 T, 112 T after tone (woven)
```

and the `--emit-costs` entry gains `"after": {"mark": "tone", "of": ..., "lo":
112, "hi": 112, "dist": 112}`.

### Writing woven code

- Two statements that use the same register keep their order: in 2a
  there is no register renaming. Code in the Z80's A register (almost all
  arithmetic) therefore stays where the source puts it relative to a timed
  statement that also uses A. Write background work between the timed
  statements it should run between; the weaver then moves what is free,
  pads the gaps and proves the times.
- A gap of 1-3 T has no filler, and 5, 6 or 7 T need a free register or a
  known flag. Not every window can be met; the error says why (below).
- An inline `asm` block that writes A makes the allocator keep every value
  that lives across it out of the general registers (its clobber list is
  trusted as before). In a loop body this spills the loop counter; putting
  the timed statements into a small `@exact` function called once per line
  keeps the loop control in registers.

### When there is no schedule

The build fails and names the conflicting statements:

```
the body of f: cannot place the timed statements: t.nanz:7 @at(13): its anchor
OUT ($FE),A at .mark_out can start at 33 T or later given its dependencies
(33 T of work must run before it)
```

| Message | When |
|---|---|
| `... @at(W): its anchor X can start at E..L T given its dependencies (...)` | the window misses everything the dependencies allow (E: all work it depends on runs first; L: all work that depends on it runs after) |
| `... @at(A) and ... @at(B): the second anchor (...) must follow the first (...) by at least D T, the windows allow at most M T` | two timed statements closer than the work between them |
| `no order of the body and safe fillers puts every anchor in its window (...)` | each window alone is reachable, together they are not (typically a 1-3 T gap), with each statement's reachable range |
| `a loop remains in the woven body at .L, N turns` | a loop the front end did not unroll (more than 64 turns, `break`, a bound that is not a literal, a `while`) |
| `the anchor X is inside a branch` | the timed statement's anchor is in an `if` |
| `the timed statement has no port access and no memory store to time` | nothing to anchor |
| `... @after(N, D): its anchor X must start D T after the anchor Y of P; its dependencies and windows allow A..B T` | the distance asked for is out of reach (the work between the two anchors, the windows of both, the region's length) |
| `... @after(N, D): no timed statement of this exact region carries @mark("N")` | an unknown name, or a mark on a statement that is not timed in the region |
| `... a statement cannot follow itself`, `... the @after relations form a cycle` | |
| `@after needs an @exact function (or an @exact(N) loop inside one) around it` | `@after` elsewhere |
| `@at needs an @exact function (or an @exact(N) loop inside one) around it` | `@at` elsewhere |
| `@at times a statement with an effect; a declaration has none` | `@at var ...` |
| `an iteration takes I T (body B T, loop control C T), D T over @exact(N)` | the background alone does not fit |

Code without `@at` compiles exactly as before: the weave runs only for
images that hold `@at` statements.

## `costof(f)`

```nanz
fun main() {
  for i in 0..20 {
    step(i)
    clock = clock + costof(step) + 17   // the call's CALL is 17 T
  }
}
```

`costof(f)` is a `u16` equal to the exact cost of the `@exact` function
`f` on the final image: T-states from its first instruction through its
`RET`, the number of its `; exact:` line and of `"exact"` in
`--emit-costs`. It is a link-time constant: the code reads the symbol
`costof__f` (an `EQU` the compiler sets after balancing), so it works
wherever a `u16` value does, but not where the compiler needs the number
itself (array sizes, `const`). No instruction's timing depends on the
value.

| Message | When |
|---|---|
| `g: costof(f): f is not an @exact function` | `f` has no exact cost |
| `g: costof(f) is used in itself` / `in g, which f calls` | the cost of `f` would depend on its own value |
| `costof(f): the exact cost exists for -b z80 and -b z80n images only` | other backends |

A program that declares its own `fun costof` calls that instead.

## `@background` and `@weave`: a coroutine in the gaps

```nanz
@background
fun job() {
  for i in 0..24 { tab[i] = i xor 0x5A }
  var s: u8 = 0
  for i in 0..24 { s = s + tab[i] }
  check = s
}

@exact @weave(job)
fun frame() {
  @exact(448) for i in 0..96 {
    @at(23) @mark("stripe") asm z80 { LD A, (cur) / OUT (0xFE), A }
    @after(stripe, 224) @mark("beep") asm z80 { LD A, (cur) / OR 0x10 / OUT (0xFE), A }
    cur = (cur + 1) & 7
  }
}
```

`@background` (or `@background(N)`) stands before a function with no
parameters and no result; it is the only attribute of the function. The
job may hold any loops, data-dependent ones included: nothing calls it
directly. `@weave(job)` follows `@exact` (or `@exact(N)`) on a function and
gives it the job: wherever that function needs a filler of at least one
resume (a woven gap, the padding of an `@exact(N)` loop or function, a
balanced branch), the filler calls the job instead of only waiting.

### How it runs

On the final image the compiler cuts the job into **chunks**: pieces of
straight code (with branches) between **resume points**. A resume point is
the job's entry, every loop head (the target of every edge that closes a
cycle), every place where control would flow between two chunks' code, and,
with `@background(N)`, wherever a chunk would not fit `N`. Each way into a
resume point from the chunk before it becomes a **yield**:

```
    LD HL, job__y2        ; a register pair the job does not need here
    LD (job__jp+1), HL    ; (PUSH HL / ... / POP HL when none is free)
    EX AF, AF'
    EXX
    RET
```

and each chunk is a function of its own (`job`, `job__y1`, ...,
`job__done`), which the stage-1 balancer makes exact; all chunks get the
same cost `C` (`@background(N)`: `C = N - 35`; else the longest chunk). A
gap resumes the job with

```
    CALL job__resume      ; 17 T
job__resume:
    EXX                   ; 4 T
    EX AF, AF'            ; 4 T
job__jp:
    JP job                ; 10 T; the operand is the next chunk (self-modifying)
```

so one resume takes exactly `35 + C` T. A `RET` of the job (or `RET cc`)
yields to `job__done`, which only returns: once finished, the job stays
finished and every later resume still takes the same time. To run forever,
write `loop { ... }` in the job.

The cost report proves it: a `; @dispatch` line before the `JP` lists every
chunk, the analysis follows the `JP` to each of them, and it accepts the
stores into the operand that load one of those chunks (any other store into
code is still an opcode patch, with no bound). `job__resume` therefore has
one cost, `C + 18`, and the woven functions are exact with the `CALL` in
them.

### Registers

The job runs in the **alternate register set**: `EXX` and `EX AF,AF'` at
each resume and yield swap it in and out (16 T, counted above), so the
job's registers keep their values between resumes and the exact code's
main registers and flags are untouched. This is safe because exact code
runs with interrupts off (stage 1 rule): no interrupt handler can see the
swapped set. The rules that make it hold, checked by the compiler:

- the job uses A, F, BC, DE, HL and memory only: no IX, IY, I, alternate
  registers, ports, interrupt changes, calls, block repeats or indirect
  jumps, and PUSH/POP only balanced between two resume points;
- a function with `@weave(job)`, and every function it reaches by `CALL`
  or `JP` on the final image (the job's own chunks and `job__resume`
  aside), does not use `EXX` or `EX AF,AF'`; this covers code the
  compiler generates, such as a spill that passes a byte through the
  shadow A. A call or jump whose target is not a known function (`JP
  (HL)`, `RST`) is refused, since what it runs is unknown.

Not checked, the programmer's part: between two resumes nothing else may
use the alternate set (an interrupt handler that does, when a job spans
frames with interrupts on in between), and the job and the exact code must
not share memory that one writes while the other reads (resumes run
anywhere in the gaps). The alternative, a static split of the main set
between the job and the timed code, is not implemented yet (ADR 0061).

### Choosing N

Without `N` the compiler cuts only where it must and the longest chunk sets
the cost. A resume fits a gap of `g` T when `g - (35 + C)` is 0 or a filler
exists for it; a remainder of 6 T needs a free register pair, 5 T a known
flag. `@background(N)` sets the resume to exactly `N` T and cuts finer when
needed (more resumes for the same work). With `--emit-costs` the job's
entry has `"background": {"chunks": [...], "chunk": C, "resume_func":
"job__resume", "resume": 35 + C}`; the `.a80` header of the job says

```
; background: 6 chunks of 137 T; one resume (CALL job__resume) takes 172 T
```

### Refusals

| Message | When |
|---|---|
| `job: @background: calls at X; a background job ... calls no functions` | a call in the job (helpers included) |
| `... accesses a port at X`, `... changes or reads the interrupt state at X` | `IN`/`OUT`, `DI`/`EI` |
| `... uses X at Y; a background job keeps to A, F, BC, DE, HL and memory` | IX, IY, I, the alternate set, `LD SP` |
| `... a resume point at X has N bytes on the stack` | PUSH/POP across a loop head |
| `... the code at X does not fit a chunk of N T` | `@background(N)` too short for one instruction and a yield |
| `@background(N): one resume needs 35 T ...` | `N` below the fixed cost |
| `f: @weave(job): job is not a @background function` | |
| `job: @background: f calls it` | a direct call of the job (it runs only through resumes) |
| `f: @weave(job): uses EXX at X` / `calls g (from h), which uses EX AF,AF' at X` | the woven function or a function it reaches touches the alternate set |
| `f: @weave(job): ... has a transfer with no known target at X` | an indirect jump or restart where the alternate set cannot be proved free |
| `@background needs a function with no parameters and no result` | |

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
- [`examples/nanz/exact_weave_beeper.nanz`](../examples/nanz/exact_weave_beeper.nanz):
  border stripes with a woven beeper. Each 224 T scanline writes port 254
  twice, `@at(21)` (old colour, beeper bit set) and `@after(tone, 112)` (new
  colour, beeper bit clear, so at 133 T); the next colour, with a constant
  inner loop, is woven into the gap. `mzx --assert-window edge@edge=224..224
  --assert-window tone@tone=224..224 --assert-window edge@tone=112..112`
  passes with zero slack; `edge@tone=113..113` fails; the same statements
  without `@at` measure 108 T.
- [`examples/nanz/exact_costof.nanz`](../examples/nanz/exact_costof.nanz):
  a clock in T-states advanced by `costof(step) + 17` per call of an
  `@exact` function; after 20 calls it holds 20 times the proved cost.
- [`examples/nanz/exact_slices.nanz`](../examples/nanz/exact_slices.nanz):
  `@slices(exact 1500)`: four iterations of a 37-byte scan per call, ten
  calls per pass, each exactly 1500 T (the last one too).
- [`examples/nanz/exact_weave_coroutine.nanz`](../examples/nanz/exact_weave_coroutine.nanz):
  border stripes and a beeper, two scanlines per `@exact(448)` iteration
  (`@at(23)` and `@after(stripe, 224)`), with a `@background(172)` job that
  fills a table and checksums it across about 150 scanlines of the first
  frame. `mzx --assert-window stripe@stripe=448..448 --assert-window
  beep@stripe=224..224 --assert-window beep@beep=448..448` passes with zero
  slack; `beep@stripe=225..225` fails; the table and checksum are right
  after the frame.

## Refusals

Every message starts with `file:line:` of the attribute or statement, then
the function.

| Message | When |
|---|---|
| `expected @exact or @exact(N) with N a positive integer number of T-states` | malformed attribute |
| `@exact must be the only attribute of the function (besides @weave(job))` | with `@budget`, `@slices` |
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
