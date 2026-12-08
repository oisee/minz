# ADR 0059 Meduza channels as an ADR 0053 transport

## Status

Draft. Date: 2026-12-07. Spike branch `spike/meduza-mp0`; emulator model in
`minzc/pkg/meduza` (MP0–MP3). Nothing here is a Nanz ABI yet. The working
notes behind the decisions of 2026-12-07 stay on the spike branch
(`docs/meduza/`).

## Context

Meduza is an experimental machine of 1–9 identical Z80s, each with its own
RAM, linked by hardware channels (ports + FIFO in the FPGA); shared memory
only for large buffers passed by descriptor. ADR
0053 already defines the stage contract (typed records, bounded read/write,
progress/EOF/error, "an empty temporary chunk is not EOF") with
interchangeable transports. ADR 0048 keeps channels, temporary lack of
input and scheduler yield as separate contracts, and leaves the provenance
of borrowed pointers open.

## Decision

1. **A hardware channel is one more ADR 0053 transport.** A stage does not
   know whether its peer is a call, a generator, a memory channel, another
   CPU or (later) another machine.

2. **Odd ports; the low byte names the port.** The Spectrum ULA answers
   every even port. Scorpion/Next/Kempston conflicts are not checked yet.
   **High-byte decoding is configurable** (emulator: `PortHighMask`,
   `PortHigh`) and belongs to the CPU kind, not to the channel contract: the
   Z80 default ignores the high byte (needed for OTIR/INIR blocks, see 3);
   an eZ80 keeps `$0000–$00FF` for its own peripherals (not checked). Under
   a full decode `OUT (n),A` puts A on A8–A15, so programs must use
   `OUT (C),r` with a fixed B.

   | Port | Read | Write |
   |---|---|---|
   | `$E1` | CPU ID (`$FF`: no Meduza / not enabled) | control: `$01` EXIT, `$A5` ENABLE (CPU 0, compat mode) |
   | `$E3` | SELECT | SELECT: channel `$00–$EF`, barrier `$F0–$F7`, signal `$FF` |
   | `$E5` | next byte of the element; barrier: generation | stage a byte |
   | `$E7` | STATUS of the selected object | — |
   | `$E9` | lowest channel with an element for this CPU (`$FF` none) | CMD |
   | `$EB` | MASK | MASK |
   | `$ED` | PENDING (unmasked) | ACK: 1 clears that latched edge |
   | `$EF` | DMA, reserved (`$FF`) | reserved |

   STATUS: bit 0 RX_READY, 1 TX_FREE, 2 CLOSED, 3 DELIVERED (sender: the slot
   is empty), 4 BAR_WAIT, 5 MORE (receiver: the element was read in part,
   at least one byte read and at least one left), 6 UNREAD (receiver: the
   element has bytes not read yet), 7 ERR.
   CMD: 1 COMMIT, 2 CLOSE, 3 WAIT (reserved), 4 ABORT (drop the selected
   object's staged bytes, rewind the receiver's partial read of the element
   so it is read again from its first byte, clear its ERR), 5 TAKE,
   6 ARRIVE, 7 LEN (see §4).

   **ERR is per object and sticky**: a CPU's protocol error is kept for the
   object SELECT named when it happened (a channel, a barrier, the signal),
   and STATUS reports the error of the selected object only. It stays set
   until that CPU issues ABORT on the object (or is restarted); the start of
   a new operation does not clear it. While it is set the object refuses
   the CPU's operations (**fail-stop**): DATA writes are dropped, DATA reads
   return `$FF` without consuming (a barrier's generation read too), COMMIT,
   TAKE, LEN, CLOSE, ARRIVE and a signal COMMIT do nothing, and none of them logs a new error. Each new
   error raises the edge event **EV_ERR** (bit 6 of PENDING/MASK, IM 2
   vector `$FC`), acknowledged like the other edges. Both ends of a channel
   on one CPU share its ERR.

   Why sticky, fail-stop and an event (decided 2026-12-07 over the first
   "ERR describes the last operation" draft):
   - **Nothing lost silently.** With a clearing ERR, a program that did not
     read STATUS right after a failed COMMIT lost the error at its next
     element, and kept sending into a channel whose last element was
     dropped. Sticky ERR plus fail-stop turns that into a stop at the first
     unchecked failure, where it is visible.
   - **Handlers cannot erase the foreground's result.** With a clearing ERR,
     an ISR or NMI handler that started an operation on the same object
     between the foreground's failure and its STATUS read cleared the error
     (and could append to the foreground's staging). Sticky ERR keeps it and
     the handler's operation is refused (`TestStickyErrSurvivesISR`). The
     rule "one operation at a time per object and CPU" still holds, but a
     breach now fails safe.
   - **Block transfers.** A block INIR started before RX_READY that fails on
     an empty channel no longer has its error cleared by reading a newly
     committed element: the rest of the block is refused.
   - **The event is needed now, not only later.** A program that fails an
     operation and then sleeps waiting for its outcome (EI; HALT on TX_FREE
     after a refused COMMIT, say) waits for good without it
     (`TestEvErr`: deadlock with the event removed). Link loss, DMA and the
     MMU trap (MP6, MP-NET) will raise errors while a CPU sleeps; they get
     the same event instead of a second mechanism.
   - **Cost.** Recovery needs an explicit ABORT. On the hand-written ping-pong
     the round trip is unchanged (556 / 640 T); the library pays one STATUS
     read per call (about +5 %).

   Rules that remain: one operation at a time per object and CPU (a loopback
   channel, both ends on one CPU, is one object); wait for RX_READY before a
   block read and transfer exactly the element.

3. **The object is chosen by SELECT, not by A8–A15**, because OTIR/INIR put
   the falling B on the high address byte.

4. **COMMIT publishes a whole element; TAKE releases it.** Bytes written to
   DATA are staged; the receiver sees nothing until COMMIT. The receiver
   reads the bytes and releases the element with CMD TAKE; reading alone
   does not release it, so a partial read keeps backpressure, a select can
   look at STATUS without taking, and a receiver interrupted mid-read leaves
   no half-taken state. A read past the element or a TAKE with no element is
   an error. `AutoTake` (release on the last byte read) is a per-channel
   optimisation flag; the library (which TAKEs, and rewinds on a length
   mismatch) does not support AutoTake channels.
   - **Element length: CMD LEN.** On the receiver's channel, LEN arms a
     one-shot query for that (CPU, channel): the next DATA read on that
     channel returns the number of unread bytes instead of a byte, without
     moving the read, changing MORE or triggering AutoTake; 256 reads as 0,
     and UNREAD tells it apart from an exhausted element (0 without
     UNREAD). The query survives SELECT changes (a handler on another
     channel neither steals nor cancels it), is cleared by TAKE, ABORT and
     Start, and LEN with no element for this CPU is an error that leaves no
     query behind. LEN does not clear ERR: with ERR set it is refused like
     every other operation (§2), so check ERR in the same STATUS read that
     looks at UNREAD. Read the length with a
     single IN, then set B and run INIR: an INIR started with LEN armed
     would store the length as the first byte. A length prefix in the
     protocol (as in the ADR 0053 binding) remains a good wire format but
     does not replace checking the committed extent.
   - A channel may have a fixed **width**: a COMMIT of any other size is an
     error, the staged bytes are dropped and the receiver sees no event.
   - An element holds at most 256 bytes (a signal 2). A byte past the limit
     is an error and sets ERR, so the COMMIT that follows is refused
     (fail-stop, §2) and publishes nothing; ABORT drops the staged bytes.
   - Only the sender stages (DATA write), COMMITs and CLOSEs; only the
     receiver reads and TAKEs; anything else, and a COMMIT after CLOSE, is
     an error with no effect on the channel. Both ends may be on one CPU
     (a loopback). CLOSE drops the sender's staged, uncommitted bytes.
     SELECT and STATUS of an unconnected channel are not errors (STATUS
     reads 0); DATA and commands on it are. The emulator refuses (panics
     on) channel numbers, CPU ids and barrier members out of range.
   - **An empty COMMIT is an error.** This does not contradict ADR 0053:
     "an empty chunk is not EOF" is about a transport read result
     (progress(0)), not about an element on the wire. EOF is only an explicit
     CLOSE after the committed elements are drained (receiver: CLOSED
     without RX_READY); the sender sees DELIVERED without TX_FREE.

5. **One slot, rendezvous by default.** A rendezvous send is COMMIT then wait
   for TX_FREE (the receiver has TAKEn the element); a depth-1 buffered send
   is wait for TX_FREE then COMMIT. Same hardware. Nanz send is a rendezvous;
   the buffered form only where it cannot change observable behaviour, so a
   program behaves the same on 1 and on 9 CPUs.

6. **Events.** `PENDING = live levels | latched edges`, `INT = eligible PENDING & MASK`:
   MASK hides, never loses. A level is eligible only from a channel armed
   for it: CMD `$10|bits` on a channel (bits: RX, TX_FREE, CLOSED) sets what
   it raises on INT, per CPU, by channel number (connected or not); after
   reset every channel is armed for all three. Arming filters INT only:
   PENDING and STATUS show every level (built). `$E9` reads the lowest channel
   raising the highest-priority armed level (RX, then TX_FREE, then CLOSED,
   the vector order). Without it a CPU waiting for RX on one channel was
   woken over and over by an idle sender's TX_FREE or a closed input's
   CLOSED on another (23 667 wakes against 1 in `TestChannelInterest`). Levels follow channel state and cannot be ACKed: RX
   and CLOSED over the channels to the CPU, TX_FREE over the channels from
   it (a sender does not get a CLOSED level for its own CLOSE). Edges (bit 4 BARRIER,
   bit 5 SIGNAL, bit 6 EV_ERR) are latched until a write-one-to-clear ACK; a set and an ACK
   with the same stamp: the set wins. The latch is a function of time, not
   of the order in which the emulator steps CPUs. IM 2 vector: `$F0 + 2·b`
   for the lowest set bit b of INT (bit 0 RX has the highest priority); the
   RX source channel is read from `$E9`.
   - **Barrier** with a generation: a fixed member set, one arrival per
     member per generation (a second arrival, or one by a non-member, is an
     error); the last arrival completes the generation and latches BARRIER
     for every member. The completion is stamped with the latest arrival
     stamp of the generation, not with the arrival the emulator processed
     last.
   - **Signal**: a 1–2 byte CPU mask (bit n = CPU n) staged on SELECT `$FF`
     and sent with COMMIT; latches SIGNAL on each target.

7. **Waiting without lost wakeups:** `DI; check; EI; HALT; JR loop`. After EI
   the CPU accepts an interrupt only after the next instruction, so it is
   taken after HALT. For an edge, check the latch (or ACK it first and check
   the state it reports). **ISR rule (hardware):** ACK or mask the source
   before EI; then `EI; RETI` is safe. Returning with interrupts off is only
   the runtime's convention for the ISR of a wait primitive. A premature
   `EI; RETI` with RX still held re-enters the ISR (tested).

8. **CPU end and HALT.** A CPU ends by writing EXIT to `$E1`. HALT is always
   a sleep that something may end (INT, NMI, host); when nothing can, the
   machine reports a deadlock. The deadlock check counts scheduled NMIs.
   Starting (or restarting) a CPU resets it and its state in the device:
   SELECT, MASK, errors, staged bytes, LEN queries, latched edges (also
   those raised while it slept) and scheduled NMIs. It also abandons what
   the restarted program had half done in shared objects: its arrival in a
   barrier's current generation is withdrawn (it will arrive again) and its
   partial read of an element it receives is rewound (it will read it
   again from the first byte; replay is possible, exactly-once application
   effects are not promised). Published effects stay: committed elements,
   CLOSE (Start does not reopen a channel), signals already sent and
   completed generations, even ones a lagging member has not seen yet.

9. **NMI only from the host/debugger and the MMU ownership trap** (MP6).
   CPU→CPU notification is IM 2 (signal, channels). The NMI is latched on
   the edge and taken at the next instruction boundary regardless of DI,
   before INT; IFF2 keeps IFF1 so RETN restores it. The MMU trap suppresses
   the forbidden write, latches address/CPU/cause, then raises the NMI; it
   does not roll back the instruction. A watchdog NMI is not planned now.
   An NMI between a wait's EI and HALT whose handler ends with RETN
   re-enables interrupts before the HALT, so a pending INT is taken there;
   an IM 1 handler that returns with interrupts off into that HALT would
   sleep for good. The library's handler therefore returns past a HALT it
   interrupted, and the wait loop rechecks STATUS (tested by a sweep).

10. **Ownership of shared pages is checked by the MMU** (owner register per
    page, sending a descriptor transfers it). Local pointers never cross CPUs
    in the first profile (ADR 0048 gap).

11. **CPU 0 after reset is a plain Spectrum 128/Scorpion.** Until CPU 0
    writes ENABLE (`$A5` to `$E1`), every Meduza port reads `$FF`, writes are
    ignored, no Meduza event reaches INT, NMI requests are refused (not
    queued) and the other CPUs sleep until started. A compatibility
    regression test guards this on every MP.

12. **Core model.** The machine drives each CPU through a thin `Core`
    interface (`Reset`, `Time`, `Stall`, `State`, `SetINT`, `PulseNMI`,
    `Step`). `Time` is in ticks of the machine's master clock, a unit shared
    by every kind of core (a Z80 counts T-states, an eZ80 bus cycles; each
    converts); with a Z80 at the master clock a tick is a T-state. The
    core also reports its instruction set, `ISA()`: **Z80 or Z80N per CPU,
    nothing wider** (decided 2026-12-07; ADR 0056 describes the
    Z80/Z80N/eZ80 targets, Meduza uses only the first two). CPU 0 in
    compatibility mode is always a plain Z80 (the compat test checks that a
    Z80N opcode runs as the Z80's 8 T no-op); whether it may switch to Z80N
    after ENABLE is open. The
    adapter owns interrupt acceptance, the EI delay, HALT and
    acknowledge timing; devices own PENDING. Up to and including MP6 the core
    is instruction-stepped (remogatto), with arbiter wait states injected via
    stalls. **Known limitation:** the order of simultaneous accesses is exact
    only to one instruction (≤ ~23 T with the default options; in
    permutation mode plus the router delay `MaxDelay`): a read late in a long instruction can
    miss a change stamped earlier by a CPU that is behind; contention timings
    are approximate. `TestLateAccessGap` documents it as expected-failing
    against a cycle-by-cycle reference and becomes the gate for a bus-cycle
    core if one is needed (MP9, HDL comparison).

13. **The channel contract does not depend on the processor.** An element is
    bytes of a fixed width, little endian, with a type hash agreed when the
    channel (or link) opens; no native pointers or structs. Address widths
    are not fixed at 16 bits in descriptors or APIs (the 8-byte descriptor:
    region, bank, offset, length, flags, is kept). A Z80, an eZ80 node or a
    program on a PC can be either end.

14. **Determinism and races.** The scheduler runs the CPU with the fewest
    T-states, lower id on a tie; ping-pong traces are frozen as golden
    sha256 (same on two linux/amd64 machines). Determinism is not absence of races: a
    permutation mode replaces the tie rule and adds 0..N router delays from
    a seed (master-clock ticks, i.e. T-states with the default clocking);
    tests run K seeds (`MEDUZA_SEEDS`).

## Measurements (emulator, 2026-12-07)

Ping-pong, 16 rounds of 4 bytes, round trip from CPU 0's COMMIT to its read
of the last reply byte, T-states:

| Release | poll min / avg / max | IM 1 + HALT | IM 2 + HALT |
|---|---|---|---|
| TAKE (default) | 553 / 556 / 583 | 638 / 640 / 642 | 652 / 652 / 652 |
| AutoTake | 523 / 534 / 553 | 622 / 622 / 622 | 632 / 634 / 636 |

TAKE costs 18–22 T per round trip (3–4 %): one `LD A,n; OUT (n),A` on the
reply path. The estimate before measuring was ~12 T.

**MP4 library** (`stdlib/meduza/chan.nanz`: `md_send` rendezvous, `md_post`
depth-1, `md_recv`, `md_try_recv`, `md_close` (returns a result), `md_exit`, `md_sleep_init`;
ports through `OUT (C),r`/`IN r,(C)` with B = 0, blocks with OTIR/INIR). The
same ping-pong written in Nanz with it: round trip min 1505 / avg 1573 / max
1605 T polling, 2227 / 2229 / 2231 T sleeping in HALT, i.e. 2.8–3.5× the
hand-written assembly (call overhead and a status read per poll; not yet
optimised; the port intrinsics of #419 and the codegen fix in progress
will change these). The sticky-ERR check at the start of each call costs
about 76 T polling / 100 T sleeping per round trip (+5 %); before it:
1429 / 1497 / 1529 and 2129 T. The NMI-safe IM 1 handler costs about 85 T
per wake (two wakes per round trip) and the RX check before TAKE about
40 T. (With #418's
library: 1401 / 1457 / 1501 and 1919 T. Before the error contract below:
1355 / 1411 / 1455 and 1857 / 1859 / 1861 T. The first wait of a call no longer adds ERR to the
bits it waits for, about −6 T; a receive reads STATUS once more before
TAKE to detect a length mismatch, about +65 T per round trip.)

Library results and errors: `MD_OK` (a send: the element was delivered),
`MD_EOF`, `MD_REJECTED` (= the former `MD_ERR`, same value 2: nothing was
sent or taken, safe to retry after fixing the cause), `MD_EMPTY`,
`MD_UNKNOWN` (4, reserved for remote or reset peers: outcome unknown, must
not be retried, at-most-once; cannot occur with local channels). A call
that finds ERR already set on its channel does nothing and returns
`MD_REJECTED`; the error belongs to whoever caused it and `md_clear(ch)`
(ABORT, EV_ERR acknowledged) is the explicit way back. An error raised by
the call's own steps is returned as `MD_REJECTED` and cleaned up by the
call (ABORT, and EV_ERR acknowledged when an ERR was cleared), so the next
call starts clean; waits after the call's own COMMIT include ERR in the
STATUS test but never put EV_ERR in MASK: that error is in STATUS before
the wait, and EV_ERR is one bit per CPU, so a latch left by another
object would wake every HALT (732 interrupts instead of 1 in the
reviewer's repro). The library acknowledges EV_ERR only when it clears an
ERR (`md_clear`, `md_discard`, a rejected call). `md_close` returns
`MD_REJECTED` when ERR is set on the channel (CLOSE is refused: the
receiver would wait for ever) and `MD_OK` once closed; `md_len` returns
`MD_LEN_REJECTED` (`$FFFF`) under ERR. A receive
whose length does not match the element (shorter or longer) returns
`MD_REJECTED` and does not take it: the read is rewound and the element
stays in the channel; `md_discard(ch)` drops it (ABORT, then TAKE only if
an element is there; `MD_EMPTY`, or `MD_EOF` once closed, otherwise) and
`md_len(ch)` reads its unread length (1–256, 0 for none). A length of 0 is
refused with `MD_REJECTED` before any port access (the block transfers
read 0 as 256). `md_take` with no element returns `MD_EMPTY`/`MD_EOF` and
issues no TAKE. The ADR 0053 binding is `stdlib/meduza/stream0053.nanz`
(frame `[count][bytes]`, count 0 = progress(0), EOF = CLOSE);
tested with chunks of 5, 0 and 200 bytes.

## Remote channels (proposal, not for implementation before MP6)

A network link is one more transport, so processes on
different machines talk through the same channel ports. In short:

- The remote end of a channel lives in the channel device (FPGA / BL616
  companion), not in a Z80: the Z80 uses the same SELECT/DATA/STATUS/CMD.
  A software gateway with the same channel API is a fallback for hardware
  without the device.
- Frame = committed element; under it a reliable ordered stream.
- Rendezvous by end-to-end TAKE (TX_FREE after the remote TAKE). A credit
  window is a different contract (a bounded buffer whose fate is unknown on
  failure), so it must be visible in the channel's type, not only in host
  configuration.
- Link loss is an explicit per-channel state, distinct from CLOSE; values
  only (no descriptors or pointers); element width and type hash agreed when
  the link opens; static wiring by the host first.
- The peer need not be a Z80 (a Go program speaking the frame format).
- Determinism in tests: a seeded link model between machines; record/replay
  for real TCP.

## Interrupt sources (decided 2026-12-08, not yet built unless stated)

Advice from codex astra and Fable, independently; decisions recorded in
`docs/meduza/advice-2026-12-08-interrupts/` on the spike branch.

- **Fix first (built):** per-channel arming (§6); the library keeps the
  program's MASK, arms only the channel it waits on, and has an IM 2 sleep
  path that leaves `$0038` alone. The deadlock check counts a future frame
  pulse and future timer expiries as wakes (built). Periodic sources
  (the timer built; VIDEO next) are computed as a function of time (no
  growing latch).
- **Frame timebase (built, `Options.Frame`, `frame.go`)** from a machine profile (line length, line count, pulse
  length: 128K 228 × 311 T, Scorpion 224 × 312 T), shared by the frame
  interrupt, the line interrupt and later the video.
- **CPU 0 legacy frame INT (built):** a 36 T pulse, not latched (lost under
  DI as on a Spectrum), `$FF` on the bus, outside ENABLE and MASK; taken
  before a coinciding Meduza request, which stays pending; off unless the
  machine has a frame profile, so golden traces stay; after ENABLE CPU 0
  turns it off with bit 0 of the interrupt control object (SELECT `$FA`,
  DATA, CPU 0 only). `intVector` with no Meduza source gives `$FF`. The
  trace marks a legacy acceptance with port `$FF`.
- **Timer per CPU (built, `timer.go`):** SELECT `$F8`, reachable only by
  its own CPU; event bit 3 EV_TIMER (`$F6`), a latched edge ACKed like the
  others. DATA writes stage the delay in master-clock ticks, 1–4 bytes
  little endian (1 to 2³²−1); CMD COMMIT starts a one-shot, CMD 8 PERIODIC
  a periodic timer (expiries at start + k·d), CLOSE stops it, ABORT drops
  the staged bytes and clears ERR. A start replaces a running timer. DATA
  read: expiries since the start mod 256, so a handler sees missed
  periods; expiries before the ACK merge into one pending edge. STATUS
  bit 0 EXPIRED, bit 1 RUNNING, bit 7 ERR. A delay of 0, a fifth byte or
  another command is an error. The schedule is a function of time (a
  periodic timer stores nothing per period); start and stop move passed
  expiries into the latch; the deadlock check sees future expiries;
  `Start` clears the timer. Master ticks: the period does not change with
  the CPU clock (tested at 1 and 2 ticks per T). Library: `md_timer_start`
  (u32 ticks, periodic), `md_timer_stop`, `md_timer_count`,
  `md_timer_ack`, `md_timer_wait` (polling or HALT).
- **VIDEO, event bit 7 (`$FE`), opt-in per CPU:** causes VBLANK and RASTER
  (a line compare, line granularity, compare on the fly so a handler can
  re-arm a later line in the same frame). An arbitrary fraction of a frame
  is a one-shot timer at frame start + frame × p / q.
- **NMI (built for the host):** the host/debugger NMI is allowed in
  compatibility mode too (a Scorpion Magic button); Meduza NMI sources (the
  MMU trap) only after ENABLE. No CPU→CPU NMI, no watchdog NMI.
- **Later:** a per-CPU "who signalled" register (for the MP5 scheduler);
  CPU 0 START/STOP of other CPUs; a watchdog that restarts a CPU and raises
  EV_ERR on CPU 0.
- **Kept:** vectors `$F0 + 2b`, fixed priority; IM 0 `$FF`; no signal payload;
  no programmable priority, per-device vectors or daisy chain.
- **Scrolling** belongs to the video design: a ring with a start register
  for linear framebuffer modes only, pixel-line granularity, a shadow
  register latched at frame start (optionally at line start later).

## Plan

MP4 Nanz channel library → **Z80N cores** (small step: the
option exists, `ISA: Z80N` is refused until the adapter runs `z80n.Lookup`
/ `z80n.Exec` before the Z80 step as `pkg/nextzx` does, machine.go around
lines 527–531; tests for a Z80N worker next to a Z80 CPU 0) → MP5 stackless tasks → MP6 shared memory, handles,
DMA, MMU ownership trap → **MP-NET remote channels** (emulator link between
two machines, failure states; handling link loss in programs needs MP7
timers) → MP7 select/timers → MP8 placement → MP9 FPGA (when the board
arrives: synthesise 1 and 9 T80 cores, measure LUT, BSRAM, fmax).

Meduza stays on the Z80 (decided 2026-12-07):
no eZ80 variant, no eZ80F91 purchase. The **Z80 ↔ eZ80 link ping-pong** step
(`pkg/ez80emu` as a service node on a channel) is optional and deferred.
From the eZ80 study the block RAM budget, the
configurable port high-byte decode and the processor-independent channel
contract stay: the last one is needed for remote peers on a PC.

## Open questions

- **Block RAM budget.** GW5AST-138 has 340 BSRAM blocks (~765 KB, to check
  against the datasheet). CPU 0 with 128 KB plus 8 × 64 KB is 640 KB before
  ROM, FIFOs and buffers; with 9 cores about 4 blocks would remain (an
  estimate). Options: 32 KB per worker CPU, external memory for CPU 0, fewer
  cores by default. Logic is not the limit (9 cores ≈ 18 % LUT, estimate).
- Port conflicts with Scorpion, Next, Kempston.
- Link loss as a per-channel state (ERR is per object and sticky since
  2026-12-07; link loss is a channel state, not a protocol error of the CPU:
  its own STATUS bit, raising EV_ERR).
- Descriptor format (8 bytes draft in the handoff) and its relation to
  ADR 0051 region handles.
- CPU-side start of other CPUs (today only the host's `Machine.Start`).

## References

- Working notes (handoff, decisions, remote channels, eZ80 findings):
  `docs/meduza/` on the branch `spike/meduza-mp0`
- ADR 0048, ADR 0051, ADR 0053
- `minzc/pkg/meduza` (emulator), `minzc/pkg/nextzx` (EI delay and IM 2
  acknowledge it follows)
