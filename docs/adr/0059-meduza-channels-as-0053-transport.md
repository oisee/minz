# ADR 0059 Meduza channels as an ADR 0053 transport

## Status

Draft. Date: 2026-12-07. Spike branch `spike/meduza-mp0`; emulator model in
`minzc/pkg/meduza` (MP0–MP2). Nothing here is a Nanz ABI yet.

## Context

Meduza is an experimental machine of 1–9 identical Z80s, each with its own
RAM, linked by hardware channels (ports + FIFO in the FPGA); shared memory
only for large buffers passed by descriptor (docs/meduza/HANDOFF.md). ADR
0053 already defines the stage contract (typed records, bounded read/write,
progress/EOF/error, "an empty temporary chunk is not EOF") with
interchangeable transports. ADR 0048 keeps channels, temporary lack of
input and scheduler yield as separate contracts, and leaves the provenance
of borrowed pointers open.

## Decision

1. **A hardware channel is one more ADR 0053 transport.** A stage does not
   know whether its peer is a call, a generator, a memory channel or another
   CPU.
2. **Odd ports, low byte decoded.** `$E1` CPU ID, `$E3` SELECT, `$E5` DATA,
   `$E7` STATUS (bit 0 RX_READY, 1 TX_FREE, 2 CLOSED, 7 ERR), `$E9` CMD
   (1 COMMIT, 2 CLOSE, 3 WAIT reserved, 4 ABORT), `$EB` event MASK, `$ED`
   PENDING/ACK, `$EF` DMA (reserved). The Spectrum ULA answers every even
   port; Scorpion/Next/Kempston conflicts are not checked yet.
3. **The channel is chosen by SELECT, not by A8–A15**, because OTIR/INIR put
   the falling B on the high address byte.
4. **COMMIT publishes a whole element.** Bytes written to DATA are staged;
   the receiver sees nothing until COMMIT. The receiver takes the element by
   reading all of its bytes. An empty COMMIT is an error for now (see open
   questions).
5. **One slot, rendezvous by default.** The hardware keeps one committed
   element per channel. A rendezvous send is COMMIT then wait for TX_FREE;
   a depth-1 buffered send is wait for TX_FREE then COMMIT. Nanz send is a
   rendezvous; the compiler may use the buffered form only where it cannot
   change observable behaviour, so a program behaves the same on 1 and on 9
   CPUs.
6. **Waiting without lost wakeups:** `DI; IN STATUS; test; EI; HALT; JR loop`.
   INT is a level that holds while a masked event holds; after EI the CPU
   accepts an interrupt only after the next instruction, so it is taken
   after HALT. In IM 2 the device supplies the vector (draft: `$F0 + 2·bit`).
7. **Ownership of shared pages is checked by the MMU** (owner register per
   page, sending a descriptor transfers it, a foreign write traps to NMI).
   Local pointers never cross CPUs in the first profile (ADR 0048 gap).
8. **CPU 0 after reset is a plain Spectrum 128/Scorpion**; Meduza ports and
   interrupts are invisible until enabled; other CPUs sleep until started.
   Reading `$FF` from the ID port means no Meduza.

## Consequences

- Programs and the compiler can be tested now in a deterministic emulator:
  the CPU with the fewest T-states runs one instruction, lower id on a tie,
  and two runs give byte-identical traces. This shows determinism of the
  model, not absence of races; that needs a sweep of tie-breaks and
  arbitration delays.
- The model resolves channel visibility at the T-state of the port cycle,
  but a CPU ahead by part of an instruction can miss a change by up to one
  instruction. Bus-cycle accuracy is needed once shared memory arbitration
  is modelled (MP6).
- A level INT means a handler must not return with interrupts enabled while
  the event still holds; the MP0 tests use a bare `RET`.

## Open questions

- Zero-length elements (ADR 0053 "empty chunk is not EOF"): allow, and how
  the receiver takes one (CMD, or a LEN port).
- Edge events (barriers, timers) latched in PENDING and cleared by ACK (MP3).
- Port conflicts with Scorpion, Next, Kempston; IM 2 vector layout.
- Descriptor format (8 bytes draft in the handoff) and its relation to
  ADR 0051 region handles.

## References

- docs/meduza/HANDOFF.md, docs/meduza/meduza.html
- ADR 0048, ADR 0051, ADR 0053
- `minzc/pkg/meduza` (emulator), `minzc/pkg/nextzx` (EI delay and IM 2
  acknowledge it follows)
