# Fable: Meduza interrupt recommendations (2026-12-08)

Independent answer to QUESTIONS.md and QUESTIONS2.md (sub-agent on the Fable model, read-only, nothing built or run).
Line references are to the snapshot of `meduza-next` (`minzc/pkg/meduza/...`). Recorded here from the session; the
wording is the advisor's, lightly condensed.

## What in the current code gets in the way
- A. Levels are aggregated over all of a CPU's channels (events.go:76-86); CLOSED is a permanent level. `md_wait` sets
  MASK to `bits & 7` and includes CLOSED, so after any inbound channel closes, or while another channel has an
  element or a free slot, EI; HALT returns at once: correct, but polling, not sleeping. Fix first: a per-channel arm
  (a CMD on the selected channel sets which of RX/TX_FREE/CLOSED it contributes; `$E9` reports the lowest armed
  channel causing INT).
- B. `events()` returns 0 while not enabled; the ULA frame interrupt must not pass through it (a timed pulse, neither
  level nor latched edge).
- C. `intVector(0)` returns `$F0`; a legacy-only interrupt must put `$FF` on the bus.
- D. `deadlocked()` needs a "next timed wake" term.
- E. `latch.sets` grows per set until ACK; periodic sources must be computed as a function of time.
- F. The library sets MASK to 0 after every wait and its IM 1 stub returns with interrupts off: save and restore MASK.
- G. `md_sleep_init` pokes `$0038`; on CPU 0 with the Spectrum ROM the write is lost; CPU 0 needs an IM 2 path.
- H. Do not derive MASK from STATUS bits (they coincide only in bits 0-2).
- I. Narrow `TestCompatCPU0` to "no Meduza source"; keep the frame source optional and off by default.
- J. Split the host NMI pin (always allowed on a running CPU, e.g. a Scorpion Magic button) from Meduza NMI sources.

## 1. Frame interrupt
- CPU 0 compat: a ~32 T pulse per frame from a machine profile, not latched (lost under DI), `$FF` on the bus, ORed
  into SetINT independent of `enabled`. After ENABLE it stays on by default; a control bit turns it off.
- All CPUs after ENABLE: `EV_FRAME` on bit 3, latched, stamped at the same master tick. (The session chose
  astra's opt-in subscription instead.)
- Timer/VBlank must not be hardware channels (a timer cannot be a rendezvous sender).

## 2. Timers
- One global free-running 32-bit counter of master ticks plus one compare timer per CPU; SELECT `$F8`.
- Units: master ticks; a shared /256 prescaler and a 16-bit count per CPU (one prescaler + nine comparators).
- One-shot and periodic; arm by staging bytes + COMMIT; ABORT cancels; Start clears.
- `EV_TIMER` on bit 7, latched; periodic overruns coalesce. Pull the timer ahead of MP-NET.

## 3. Vectors
- Keep `$F0 + 2b`, fixed priority; `I` moves the page. No programmable priority, per-device vectors or daisy chain.
- A second event byte would use `$E0-$EE`. IM 0: always `$FF`.

## 4. CPU→CPU NMI
- Agree: no. Recovery of a stuck worker is a reset: a CPU-side START/STOP issued only by CPU 0 (or a supervisor mask
  CPU 0 writes once), refused before ENABLE, with `Machine.Start` semantics. A watchdog, if ever, resets the CPU and
  latches "CPU n died" raising EV_ERR on the supervisor, not an NMI.

## 5. Signals
- The mask is enough; no payload, no reason code, one line. Missing: the sender's identity: a 16-bit per-CPU source
  register (bit n = CPU n rang), read by DATA on SELECT `$FF`, write-one-to-clear; EV_SIGNAL = OR of it.

## 7. Raster-position interrupts
- Yes, later, with the video model; decide the timebase now (line length, line count, pulse length, as nextzx
  timing.go). Proposed as a frame-locked mode of the per-CPU timer (count = line number), continuous compare (a new
  line still ahead fires in the same frame), latched. Line granularity; no horizontal position or copper.
  (The session chose astra's separate compare under a VIDEO bit instead.)

## 8. Ring scroll
- Out of scope for the router; video design. Worth having for linear framebuffer modes only (inert in Spectrum
  layout); granularity: pixel line vertically, byte horizontally; a shadow register latched at frame start by
  default, optional latch at line start later; one CPU owns the video registers.

## Do now / later / don't (as given)
- Do now: per-channel arm; library MASK save/restore and IM 2 path for CPU 0; frame source as an option (legacy pulse
  with `$FF`, `intVector(0)`, timed-wake term in `deadlocked()`, compat test narrowed); reserve SELECT `$F8`/`$F9`;
  split host NMI pin from Meduza NMI sources.
- Later: timer object before MP-NET; signal source register before MP5; CPU-side START/STOP; second event byte;
  fast-forward of an all-halted machine.
- Don't: CPU→CPU or watchdog NMI; real instructions on the bus in IM 0; programmable priority / per-device vectors /
  daisy chain; signal payloads; timers or VBlank as hardware channels; T-states as the timer unit; a frame interrupt
  through `events()`/`enabled` or on by default.
