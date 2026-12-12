# ADR 0060 Meduza programs: typed channels, stages and a wiring block

## Status

Step 1 implemented (branch `meduza-lang`, 2026-12-12; see "Step 1 as
built"). Drafted 2026-12-11, revised after one critic round (codex); open
questions decided 2026-12-12 (see "Decided"). It is the first compiler step
towards ADR 0059's goal (the compiler places computation on CPUs and
channels): one Nanz source describes a whole Meduza program, the placement is
still written by hand. Network channels (ADR 0059, "Remote channels") are a
later step; step 1 only reserves their syntax.

Prerequisite: #420 (`md_close` returns a result; sticky ERR contract).

## Context

Today a Meduza program is several separate Nanz programs. The tests compile
one image per CPU (`pkg/meduza/nanz_test.go`, `nanzProgram`), the host wires
channels with `Machine.Connect(n, from, to)` and starts CPUs with
`Machine.Start`, and every stage passes raw channel numbers to `chan.nanz`
(`md_send(ch, buf, len)`). Nothing checks that both ends of a channel agree on
the element, that every channel has one sender and one receiver, or that a
channel number means the same channel in every image. A wrong number is found
by the emulator's deadlock check, or not at all.

ADR 0053 wants stages that do not know their transport, and ADR 0059 makes a
hardware channel one more transport. What is missing is a place in the
language that says "these stages, joined by these channels, on these CPUs",
so the compiler can check it and build every image from it.

Hardware constraints (ADR 0059): a channel is one-way, single producer and
single consumer, one element slot, an element is 1-256 bytes, rendezvous by
default, channel numbers $00-$EF, values only (no pointers across CPUs),
optional fixed element width in the device (`Channel.Width`).

## Decision

### 1. Three parts: element types, stages, a wiring block

A program has element types (scalars and structs of them), stages (functions
with channel endpoint parameters) and one `system` block that declares the
channels and puts each stage on a CPU.

```nanz
import meduza.chan { * }

struct Sample { t: u16, v: u8 }          // 3 bytes, no padding

fun sensor(out: send Sample) {
    var s: Sample
    for t in 0..1000 {
        s.t = t
        s.v = u8(t & 0xFF)
        out.send(s)                       // rendezvous: returns once taken
    }
}                                         // stage end closes `out` (§3)

fun smooth(inp: recv Sample, out: send u8) {
    var acc: u16 = 0
    for s in inp {                        // until EOF (§3)
        acc = acc - acc / 8 + u16(s.v)
        out.send(u8(acc / 8))
    }
}

global last_level: u8

fun show(inp: recv u8) {
    for v in inp { last_level = v }
}

system Scope {
    chan raw: Sample
    chan level: u8

    cpu 1: sensor(raw)
    cpu 2: smooth(raw, level)
    cpu 0: show(level)
}
```

Stages are ordinary functions: nothing in `smooth` names a CPU or a channel
number, so moving it to another CPU is one line of the block. Running stages
in one process (a memory channel, several stages on one CPU) needs MP5 and a
transport binding; it is a goal of this design, not a property of step 1.

### 2. Endpoint types and ownership

- `send T` and `recv T` are parameter types. `T` is an element type (§4).
  `send` and `recv` are contextual: they are type prefixes only in a
  parameter type followed by a type; elsewhere (including a user type named
  `send`) they stay identifiers. Angle brackets are not used (`u8<lo..hi>`
  is a ranged type; generics are parked).
- **One owner.** The `cpu` line gives each endpoint to its stage. A stage may
  lend an endpoint to a function it calls directly, for the duration of the
  call (an exclusive borrow); a call may not receive the same endpoint twice
  (`helper(out, out)` is an error), and the caller does not use the endpoint
  while it is lent (it cannot: the call is synchronous).
- Endpoints cannot be stored (locals, globals, fields, arrays), returned,
  compared, captured by a lambda, passed to an indirect call, an `@extern`
  function, a generator or `@asm`. Recursion through a function that takes
  an endpoint is refused. These checks are transitive over the call graph.
- Calling `md_send`/`md_recv` with a raw channel number stays possible and is
  outside the checks: the typed guarantee covers endpoints only.

Operations (UFCS methods on endpoints, lowered to `chan.nanz`; results are
the library's `MD_*` codes):

| Call | Meaning |
|---|---|
| `out.send(v) -> u8` | rendezvous; `MD_OK` once the receiver took it, else `MD_REJECTED` |
| `out.close() -> u8` | no more elements; `MD_OK`, or `MD_REJECTED` under ERR |
| `inp.recv(&v) -> u8` | `MD_OK`, `MD_EOF`, `MD_REJECTED` |
| `inp.try_recv(&v) -> u8` | as `recv`, or `MD_EMPTY` without waiting |
| `for v in inp { }` | see §3 |

Step 1 has rendezvous only. Depth-1 posting (`md_post`) makes "sent" mean
"committed", lets two CPUs that both send first make progress where
rendezvous deadlocks, and so changes observable behaviour (ADR 0059 keeps
buffering only where it does not); it needs its own endpoint contract and is
deferred.

### 3. Lifecycle: EOF, errors, the end of a stage

- **Stage end closes its outputs.** When a placed stage returns, every `send`
  endpoint it owns that is not closed yet is closed by the generated code, so
  a receiver always sees EOF and never waits for a finished sender. Each
  `send` endpoint has one byte of per-image state ("closed") so that an
  explicit `close()` followed by the stage end closes once. Sending after
  close is `MD_REJECTED` (the device refuses it).
- **`for v in inp`** receives until `MD_EOF` and then ends. Any other result
  (`MD_REJECTED`: wrong length, ERR on the channel) is a **fail-stop of the
  CPU**: the generated code reports it to the host (`md_exit` with an error
  code, shown in the run result) and does not run the code after the loop,
  so an error never looks like a normal end. A stage that wants to handle
  errors writes the loop with `recv` and checks the result.
- `break` or `return` inside `for v in inp` leaves the element stream
  unfinished; a sender that sends again then waits forever and the emulator
  reports a deadlock (a sender that has nothing more to send just finishes).
  No drain in step 1; a stage that must drain writes the loop itself.
- A `recv` endpoint has nothing to close; abandoning it is the case above.

### 4. Element types

An element type is a scalar (`u8`, `i8`, `u16`, `i16`, `u32`, `bool`), a
struct of element types (fields may be fixed arrays). Pointers (`^T`,
`ptr`), interfaces, endpoints and generator frames are refused with a source
line: a pointer means nothing on another CPU (shared memory by descriptor is
MP6 and will be its own type). The size is 1-255 bytes in step 1: the
hardware takes 256, but `md_send` / `md_recv` refuse a length of 0 (#420),
so 256 needs its own library path first. A bare array is wrapped in a
struct (`struct Block { b: [u8; 64] }`). The
wire layout is the Nanz layout: fields in order, no padding, little endian.
Each channel sets the device width to the element size, so a wrong length is
a hardware error, not only a library one.

### 5. The `system` block

```
system Name {
    chan name: T [= n]
    cpu N: stage(arg, ...)
}
```

Items are separated by newlines or `;`; the block keyword `system` is contextual at
top level.

- One block per program. `= n` fixes a number (to match hand-written
  assembly or a board); explicit numbers are reserved first, then the other
  channels get the lowest free numbers in declaration order; duplicate or
  out-of-range numbers are errors.
- Arguments of a placed stage are channel names (for endpoint parameters)
  and compile-time constants (other parameters).
- Checks, each an error with a line: every channel is bound to exactly one
  `send` and one `recv` parameter, on two different CPUs; the channel's
  element type is the same type as the endpoint's `T`; directions match; one
  stage per CPU; CPU numbers 0-8; the §2 ownership rules.
- Deadlock is not checked statically; the emulator finds it at run time.

### 6. Startup, images and the manifest

**Startup.** Step 1 targets the emulator in Meduza mode (ENABLE already
written; no Spectrum compatibility phase). CPU 0 always gets an image, even
without a stage: its stub enables the machine, then runs its stage or exits.
Every image is loaded at $8000 with SP = $FF00 (as the tests today); the stub
calls the library's sleep setup (IM 1, which writes `$0038`; IM 2 when the
program uses it), calls the stage, closes its outputs (§3) and ends with
`md_exit()`. The host order is: connect channels and set widths, load all
images, start CPU 0, start the others. Coexistence with a CPU 0 that boots as
a Spectrum is a later step.

**Per-CPU compilation.** A real compiler pass, after parsing and before
ordinary lowering:

- For each `cpu` line, a fresh copy of the module's HIR (lowering mutates
  generators, so images must not share it).
- **Specialisation**: clone every function that takes endpoints, keyed by
  the function and the channel number bound to each endpoint parameter (and
  constant arguments the line promises); substitute transitively; erase the
  endpoint parameters; lower endpoint methods to `md_*` calls with constant
  channels. A helper called with two different channels gets two clones.
- **Reachability**: the roots of an image are its stub only. Functions,
  globals and strings not reached from it are dropped before lowering
  (today `functionPruneRoots` keeps every user function and lowering copies
  every global, so this is new work). Address-taken functions and `@asm`
  references count as uses.
- Costs to measure in the tests: clones per image, compile time (×CPUs),
  ROM, RAM and stack per image.

**Output.** `mz prog.nanz --meduza -o out/` writes `Name.cpuN.bin` (and
`.a80`) for every CPU and `Name.meduza.json`:

```json
{ "version": 1, "program": "Scope",
  "cpus": [ { "cpu": 0, "image": "Scope.cpu0.bin", "load": 32768, "entry": 32768 } ],
  "channels": [ { "n": 0, "name": "raw", "from": 1, "to": 2, "width": 3,
                  "type": "Sample", "hash": "…" } ] }
```

`pkg/meduza.LoadManifest` builds a `Machine` from it; `mzm` runs it from the
command line. The type hash is over a canonical, versioned description of
the type tree (scalar kinds with signedness, array lengths, nested structs,
field order), not names alone.

### 7. Placement: by hand now, `auto` later

`cpu N:` is the only form in step 1. Automatic placement (MP8) enters in the
same block (`cpu auto: stage(...)`), chosen from cost bounds (`--emit-costs`)
and channel traffic; with MP5 several stages may share a CPU. Stages do not
change, only the block.

### 8. Network channels (later; syntax reserved in step 1)

```nanz
system Probe {
    chan samples: Sample  net out "telemetry"   // this machine sends
    chan config:  Config  net in  "control"     // this machine receives
    cpu 1: sensor(samples)
    cpu 2: tune(config)
}
```

- `net out "name"` / `net in "name"`: one local end; the name is a port of
  the program, not an address. The host maps names to peers (another Meduza,
  a Go program on a PC); the manifest lists each port with its type, width
  and hash.
- **Admissibility.** A remote send can end with `MD_UNKNOWN` (the link failed
  after COMMIT: the element may or may not have arrived), which a local
  channel never returns. A stage parameter written for the network is
  `remote send T` / `remote recv T`. A local channel may be bound to a
  `remote` parameter (it gives a subset of the outcomes); a `net` channel may
  not be bound to a plain `send T` / `recv T` parameter. This is the "link
  loss visible in the type" rule of ADR 0059.
- **At most once.** `MD_UNKNOWN` must not be resent blindly, but that alone is
  not enough across reconnects: the link carries a session id and a sequence
  number per element, and the receiving device drops duplicates. A lost TAKE
  acknowledgement gives `MD_UNKNOWN` even though the element was consumed;
  the sender's program decides what to do (an application-level id, or
  give up).
- **Receive side**: link loss is its own result, distinct from `MD_EOF` (the
  peer closed) and from an element error.
- At link open the ends compare width and type hash; a mismatch refuses the
  link. `mz --emit-schema` writes the canonical type descriptions so a Go
  peer can encode and decode elements.
- Determinism: a seeded link model (delay, loss, reconnect) between two
  emulated machines; real TCP by record/replay.

Network channels need MP-NET (the emulator link) and the device's session
and sequence handling. Step 1 parses `net` and `remote` and refuses them with
"not implemented".

## Plan

1. Parser: contextual `send`/`recv` (and reserved `remote`), the `system`
   block, `net` refused; compatibility fixtures (a type named `send` still
   works).
2. Checks: element types, ownership (§2, transitive), block bindings (§5).
3. Per-CPU pass: HIR copy, specialisation, reachability, endpoint lowering,
   `for v in inp` with fail-stop, close at stage end.
4. Output and runtime: images, manifest, `LoadManifest`, `mzm`.
5. Tests: Scope and the existing ping-pong as one program, compared on
   values, results and termination with the hand-wired versions (round trip
   within a few T of today's); every check of §2/§4/§5 with a source that must
   be refused; explicit and duplicate channel numbers; elements of 1 and 255
   bytes (256 refused); helper called with two channels (two clones); close then stage
   end (one close); `for` ending on EOF and on an error; early `break`
   (deadlock reported); a stage moved to another CPU gives the same output;
   runs with several scheduler seeds.

Out of step 1: `post`, several stages per CPU, channel arrays, `cpu auto`,
network execution and schema tooling, Spectrum coexistence on CPU 0.

## Decided (2026-12-12)

Alice handed these to the implementer; the reasoning is in
`docs/meduza/DECISIONS-0060.md`.

- Endpoint prefixes stay `send T` / `recv T` (they match `.send` / `.recv`).
- The block keyword is `system` (it is not Meduza-specific once MP5 and
  network peers place stages too).
- `for v in inp` fail-stops (§3); no error arm.
- No drain of an abandoned `recv` in step 1; abandoning may deadlock.
- Worker farms use explicit `cpu` lines with constant arguments; channel
  arrays and `cpu 1..8` are later sugar.
- Channel numbers: explicit `= n` numbers are reserved first, then the
  others get the lowest free numbers in declaration order.
- Close state: one byte per `send` channel per image, shared by every clone
  that uses the channel; it records the close attempt, so a helper's
  `close()` suppresses the automatic close. The automatic close ignores its
  result. A fail-stop skips cleanup (the CPU stops where it is).
- Fail-stop report: the CPU writes `CtlFail | code` (code = the `MD_*`
  result) to the control port; the emulator ends the CPU, records the code
  and the selected channel, and `Machine` reports it.
- Element sizes 1-255 in step 1 (256 needs a library path; #420 refuses
  length 0); top-level arrays are wrapped in a struct.
- Type identity: an endpoint and a channel match when their element types
  are the same type after alias resolution (structural for `type` aliases,
  nominal for structs). Manifest hash v1: SHA-256 (first 16 hex digits) of a
  canonical text: `v1;` + the type tree with scalar kinds and signedness,
  array lengths, struct names, field names and order.
- Reachability and `@asm`: every identifier in a reachable `@asm` body that
  names a function or global is a use.

## Step 1 as built

- Parser (`pkg/nanz/endpoints.go`): endpoint parameters, methods,
  `for v in inp`, the `system` block, the §2 checks over the parsed module.
  `remote`, `net` and `cpu auto` are refused as not implemented.
- `pkg/meduzasys`: block checks and numbering, per-CPU clone,
  specialisation, lowering to `chan.nanz`, close flags, stub, pruning,
  images, manifest, `WriteDir`. `pkg/meduza`: `CtlFail`, `CPU.FailStop`,
  `Manifest`, `LoadManifest`. CLI: `mz prog.nanz --meduza -o dir`, `mzm`.
  Example: `docs/meduza/examples/scope.nanz`.
- Tests (`pkg/meduzasys`): Scope against a Go model; the ping-pong of
  `pkg/meduza` as one program, 8 scheduler seeds; 54 sources that must be
  refused (§2, §4, §5); contextual `send`/`recv`; numbering; 1- and
  255-byte elements; helper clones; one CLOSE after an explicit close;
  `for` fail-stop (code and channel reported, code after the loop not run);
  early `break` (deadlock); stages moved to other CPUs; write and load a
  manifest.
- Measured: the typed ping-pong round trip with elements in globals is
  2136 T against 2137 T for the hand-wired original (the lowering adds
  nothing); with local struct variables it is 2348 T, the cost of the code
  generator's stack frames, not of the channels. Images of Scope: 374, 416
  and 578 bytes; one clone per stage; 10-16 library functions pruned per
  image.

## Consequences

- Positive: channel mistakes become compile errors with a line; moving a
  stage is one line; outputs always end with EOF; the manifest replaces hand
  wiring in tests and is what a loader on CPU 0 would read later.
- Negative: a new top-level form, two contextual type prefixes, an ownership
  check over the call graph and a per-CPU specialisation and pruning pass;
  compile time grows with the number of CPUs and clones.
- Neutral: `chan.nanz` stays the runtime; programs that call it directly
  keep working, outside the checks.

## Alternatives considered

- Annotations on stages (`@cpu(1) fun sensor(...)`): placement spread over
  the source, and the wiring still needs a place.
- Channels as numbered globals (`global raw: chan Sample = 3`): no direction,
  nothing stops two senders.
- A separate wiring file (JSON/YAML): the compiler would check two
  languages; the manifest is kept as output only.

## References

- ADR 0048 (generators), ADR 0053 (stage contract), ADR 0059 (channels,
  remote channels, interrupt sources)
- `stdlib/meduza/chan.nanz`, `minzc/pkg/meduza`, `minzc/pkg/pipeline`
  (`functionPruneRoots`)
