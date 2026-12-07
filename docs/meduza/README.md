# Meduza: several Z80s linked by hardware channels

Meduza is an experimental machine of 1 to 9 identical Z80 (optionally Z80N)
processors. Each CPU runs from its own local RAM; there is no shared bus for
instruction fetch. CPUs talk through hardware channels in a router (I/O
ports plus one-element slots in the FPGA). Shared memory is planned only for
large buffers passed by descriptor. The language is Nanz and the toolchain
MinZ; the long-term goal is a compiler that places computations on CPUs and
channels, not only values in registers.

The target hardware is an FPGA board (GW5AST-138 class); the emulator comes
first. CPU 0 after reset behaves as a plain ZX Spectrum 128 / Scorpion until
software enables Meduza; the other CPUs sleep until started.

Status: research spike. Nothing here is a stable ABI.

## Where things are

| What | Where |
|---|---|
| Design, port map, semantics, measurements, plan | `docs/adr/0059-meduza-channels-as-0053-transport.md` |
| Emulator (N cores, deterministic scheduler, channels, events, NMI, trace) | `minzc/pkg/meduza` |
| Nanz channel library | `stdlib/meduza/chan.nanz` |
| ADR 0053 stream binding over two channels | `research/autosiril-native/transports/meduza.nanz` |

```bash
cd minzc && go test ./pkg/meduza            # ~5 s
MEDUZA_SEEDS=200 go test ./pkg/meduza       # longer permutation run
```

## Model in one paragraph

Channels are single-producer single-consumer with one element slot. A
sender stages bytes and publishes them with COMMIT; the receiver reads them
and releases the element with TAKE, so a send is a rendezvous by default.
Waiting uses `DI; check; EI; HALT` with level interrupts from channel state
and latched edges for barriers and signals. The emulator runs, at every
step, one instruction of the CPU with the smallest time (lower id on a tie),
so runs are byte-for-byte repeatable; a seeded permutation mode varies tie
order and arbitration delays to look for races. Its timing is exact to one
instruction, not to the bus cycle (see ADR 0059, "Core model").

## Roadmap

MP0–MP4 done (emulator, events and barriers, Nanz library). Next: Z80N
cores, MP5 stackless tasks, MP6 shared memory with MMU ownership and DMA,
remote channels over a network link, MP7 select and timers, MP8 placement,
MP9 FPGA.
