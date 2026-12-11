# ADR 0060 Meduza programs: typed channels, stages and a wiring block

## Status

Draft for review. Date: 2026-12-11. Nothing here is implemented. It is the
first compiler step towards ADR 0059's goal (the compiler places computation
on CPUs and channels): one Nanz source describes a whole Meduza program, the
placement is still written by hand. Network channels (ADR 0059, "Remote
channels") are covered as a later step that the syntax must not block.

## Context

Today a Meduza program is several separate Nanz programs. The tests compile
one image per CPU (`pkg/meduza/nanz_test.go`, `nanzProgram`), the host wires
channels with `Machine.Connect(n, from, to)` and starts CPUs with
`Machine.Start`, and every stage passes raw channel numbers to `chan.nanz`
(`md_select(ch)`, `md_send(ch, buf, len)`). Nothing checks that both ends of a
channel agree on the element, that every channel has exactly one sender and
one receiver, or that a channel number in one image means the same channel
in another. A wrong number is found by the emulator's deadlock check, or not
at all.

ADR 0053 already wants stages that do not know their transport, and ADR 0059
makes a hardware channel one more transport. What is missing is a place in
the language that says "these stages, joined by these channels, on these
CPUs", so the compiler can check it and build every image from it.

Constraints from the hardware (ADR 0059): a channel is one-way, single
producer and single consumer, one element slot, an element is 1-256 bytes,
rendezvous by default (`md_send`) or depth 1 (`md_post`), channel numbers
$00-$EF, values only (no pointers across CPUs), optional fixed element width
in the device (`Channel.Width`).

## Decision

### 1. Three parts: element types, stages, a wiring block

A program has element types (ordinary structs and scalars), stages
(functions whose parameters include channel endpoints) and one `meduza`
block that declares the channels and puts each stage on a CPU.

```nanz
import meduza.chan { * }

struct Sample { t: u16, v: u8 }          // 3 bytes, no padding

fun sensor(out: send Sample) {
    var s: Sample
    for t in 0..1000 {
        s.t = t
        s.v = read_adc()
        out.send(s)                       // rendezvous: returns when taken
    }
    out.close()
}

fun smooth(inp: recv Sample, out: send u8) {
    var acc: u16 = 0
    for s in inp {                        // until the sender closes
        acc = acc - acc / 8 + u16(s.v)
        out.send(u8(acc / 8))
    }
    out.close()
}

fun show(inp: recv u8) {
    for v in inp { plot(v) }
}

meduza Scope {
    chan raw: Sample
    chan level: u8 post                   // depth 1 (md_post), not rendezvous

    cpu 1: sensor(raw)
    cpu 2: smooth(raw, level)
    cpu 0: show(level)
}
```

Stages stay ordinary functions: nothing in `smooth` says which CPU it runs
on or which channel number it uses, so it can be tested in one process with a
memory channel and moved to another CPU by editing one line of the block.
This is ADR 0053's rule applied to placement.

### 2. Endpoint types

- `send T` and `recv T` are parameter types of a stage. `T` is an element
  type (§3). They cannot be stored in globals, struct fields or arrays, cannot
  be returned and cannot be compared; a stage may pass an endpoint on to a
  function it calls (that function then also takes `send T` / `recv T`).
- An endpoint is a compile-time value: each `cpu n: stage(...)` line
  specialises the stage for its channel numbers, so `out.send(s)` compiles to
  the same code as today's `md_send(3, &s, 3)` with a constant channel. No
  runtime handle, no table.
- Angle brackets (`chan<T>`) are not used: `u8<lo..hi>` already means a
  ranged type, and Nanz has no generics (parked).

Operations (UFCS methods, lowered to `chan.nanz`; results are the library's
`MD_*` codes):

| Call | Meaning |
|---|---|
| `out.send(v) -> u8` | rendezvous or depth 1 as the channel says; `MD_OK` or `MD_REJECTED` |
| `out.close() -> u8` | no more elements |
| `inp.recv(&v) -> u8` | `MD_OK`, `MD_EOF`, `MD_REJECTED` (length or element error) |
| `inp.try_recv(&v) -> u8` | as `recv`, or `MD_EMPTY` without waiting |
| `for v in inp { }` | `recv` until `MD_EOF`; any other result ends the loop and is kept in `inp.last()` |

Ignoring the result of `send` or `recv` is allowed (Nanz has no must-use);
`for v in inp` is the form that cannot lose an EOF.

### 3. Element types

An element type is a scalar (`u8`, `i8`, `u16`, `i16`, `u32`, `bool`), a
fixed array of element types, or a struct whose fields are element types.
Pointers (`^T`, `ptr`), interfaces, endpoints and generator frames are
refused with a source line: a pointer means nothing on another CPU (ADR 0059:
values only; shared memory by descriptor comes with MP6 and will be its own
type, not `^T`). The size must be 1-256 bytes. The wire layout is the Nanz
struct layout: fields in order, no padding, little endian; it is the same on
every Meduza CPU and is the layout a remote peer must use (§7).

A fixed-size element sets the device width (`Channel.Width`), so a wrong
length is an error in hardware, not only in the library.

### 4. The `meduza` block

```
meduza Name {
    chan name: T [post]
    cpu N: stage(arg, ...)
}
```

- One block per program. `chan` names are local to it; the compiler assigns
  numbers $00 upwards in declaration order (an explicit number, `chan raw:
  Sample = 0x10`, is allowed for matching hand-written assembly or a fixed
  board wiring).
- Arguments of a placed stage are channel names or compile-time constants
  (for example a CPU-specific slice of work: `cpu 3: worker(jobs3, res3, 3)`).
- Checks, each an error with a line:
  - every channel has exactly one `send` and one `recv` use, on different
    CPUs (the device links two CPUs; a channel inside one CPU needs MP5
    tasks);
  - the element type of the channel equals the endpoint's `T` (same type, not
    the same size);
  - an endpoint parameter is bound to a channel, not a constant, and the
    direction matches;
  - one stage per CPU, CPU numbers 0-8, at most 240 channels;
  - every CPU that appears gets an image; a CPU without a line stays asleep.
- Deadlock is not checked statically; the emulator still finds it at run
  time, and rendezvous keeps the result the same on 1 to 9 CPUs once MP5 can
  run several stages on one CPU.

CPU 0 is special in the hardware (ADR 0059: it boots as a Spectrum 128 /
Scorpion, the others sleep until started). In step 1 the host starts every
CPU from the manifest (§5); `cpu 0:` runs its stage after the usual startup
of the target. CPU-side start of other CPUs is an open question of ADR 0059
and stays out of this step.

### 5. What the compiler produces

`mz prog.nanz -b z80 --meduza -o out/` writes one image per CPU and a
manifest:

```
out/Scope.cpu0.bin  out/Scope.cpu1.bin  out/Scope.cpu2.bin   (+ .a80 each)
out/Scope.meduza.json
```

```json
{ "version": 1, "program": "Scope",
  "cpus": [ { "cpu": 0, "image": "Scope.cpu0.bin", "load": 32768, "entry": 32768 },
            { "cpu": 1, "image": "Scope.cpu1.bin", "load": 32768, "entry": 32768 } ],
  "channels": [ { "n": 0, "name": "raw", "from": 1, "to": 2, "width": 3,
                  "post": false, "type": "Sample", "hash": "…" } ] }
```

- Each image is compiled from the same module with only what its stage
  reaches; globals are per CPU (each CPU has its own RAM). A global used by
  two stages is two globals: the compiler says nothing because it is the
  normal case, and the manifest lists which images contain it.
- The entry stub sets SP, does the library's setup (sleep init, IM 2 page
  when used), calls the stage with its constant channel numbers and ends with
  `md_exit()`.
- A loader in `pkg/meduza` (`LoadManifest`) does `Connect`, sets `Width`,
  loads and starts every CPU; `mzm`, a small runner, takes the manifest for
  the command line. Tests move from hand-wired machines to manifests.
- The type hash covers the element's layout (names, widths, order): two
  separately built programs that disagree on an element fail at link time
  (§7), not with corrupted data.

### 6. Placement: by hand now, `auto` later

`cpu N:` is the only form in step 1. The block is also the place where
automatic placement (MP8) will enter: `cpu auto: stage(...)` lets the
compiler choose from cost bounds (`--emit-costs`) and channel traffic. With
MP5 tasks several stages may share a CPU, and a channel between them becomes
a memory channel; stages do not change, only the block.

### 7. Network channels (later step, syntax reserved now)

A channel can have its other end outside the machine (ADR 0059, "Remote
channels": the remote end lives in the channel device or a gateway; the Z80
uses the same ports).

```nanz
meduza Probe {
    chan samples: Sample  net out "telemetry"   // this machine sends
    chan config:  Config  net in  "control"     // this machine receives
    cpu 1: sensor(samples)
    cpu 2: tune(config)
}
```

- `net out "name"` / `net in "name"`: the channel has one local end; the
  name is a port of the program, not an address. The host maps names to
  peers (another Meduza, a Go program on a PC) in its configuration; the
  manifest lists the port with its element type, width and hash.
- A remote send can end with an outcome the local device never gives:
  `MD_UNKNOWN` (link lost after COMMIT: the element may or may not have
  arrived, must not be resent blindly; at most once). So the endpoint types
  differ: a stage that takes `send T` is written for local channels and
  cannot be bound to a `net` channel; a stage written for the network takes
  `remote send T` / `remote recv T`, and a local channel may be bound to it
  (a local channel never returns `MD_UNKNOWN`, so the stronger contract
  holds). This keeps "a credit window or link loss is visible in the type"
  from ADR 0059.
- Link loss is its own state (`inp.last() == MD_UNKNOWN`, the device's link
  bit), distinct from `MD_EOF` and from an element error.
- At link open the two ends compare width and type hash; a mismatch refuses
  the link. `mz --emit-schema` writes the element layouts (JSON) so a Go peer
  can encode and decode frames without Nanz.
- Determinism: the emulator gets a seeded link model (delay, loss) between
  two `Machine`s; real TCP is record/replay.

Network channels need MP-NET (emulator link) and, for programs that react to
link loss, timers (built, ADR 0059). Step 1 parses `net` and refuses it with
"not implemented", so the syntax is reserved.

## Plan

1. Parser and HIR: endpoint types, `meduza` block, element-type check.
2. Lowering of endpoint methods and `for v in inp` to `chan.nanz` calls
   with constant channels; per-CPU reachability.
3. `--meduza` output: images, `.meduza.json`; `pkg/meduza.LoadManifest`;
   `mzm`.
4. Tests: the Scope example and the existing ping-pong rewritten as one
   program, compared with today's hand-wired versions (same trace or the same
   round trip within a few T); every check in §4 with a source that must be
   refused; a stage moved between CPUs gives the same output.
5. Later: `net` (with MP-NET), `cpu auto` (MP8), several stages per CPU
   (MP5).

## Open questions

- Keyword names: `send T` / `recv T` versus `tx T` / `rx T`; `meduza` block
  versus `system` / `machine` (the block is not Meduza-specific if MP5 makes
  one CPU run several stages).
- `for v in inp` ending on an error: end the loop and keep the code in
  `inp.last()` (this draft), or fail the CPU (`md_exit` with an error)?
- One stage per CPU in step 1, or allow a CPU to run stages one after
  another (sequential, not concurrent) before MP5?
- Constant arguments per CPU: enough for a worker farm (`worker(jobs, res,
  id)`), or is an array of channels needed (`chan jobs[8]: Job`,
  `cpu 1..8: worker(jobs[i], res[i])`)?
- Where CPU 0's Spectrum-compatible startup ends and the stage begins for a
  program that is also a normal Spectrum program.

## Consequences

- Positive: channel mistakes become compile errors with a line; stages are
  testable without Meduza; moving a stage is one line; the manifest replaces
  hand wiring in tests and is what a future loader on CPU 0 would read.
- Negative: a new top-level form and two parameter types in the parser; one
  module is compiled once per CPU (reachability per image), which multiplies
  compile time by the number of CPUs used.
- Neutral: `chan.nanz` stays the runtime; hand-written programs that use it
  directly keep working.

## Alternatives considered

- Annotations on stages (`@cpu(1) fun sensor(...)`): placement spread over
  the source, and wiring still needs a place; rejected for the block.
- Channels as globals with numbers (`global raw: chan Sample = 3`): no
  endpoint direction, nothing stops two senders; rejected.
- A separate wiring file (JSON/YAML) next to the source: the compiler would
  check two languages; kept only as the output (manifest), not the input.

## References

- ADR 0048 (generators), ADR 0053 (stage contract), ADR 0059 (channels,
  remote channels, interrupt sources)
- `stdlib/meduza/chan.nanz`, `minzc/pkg/meduza`
