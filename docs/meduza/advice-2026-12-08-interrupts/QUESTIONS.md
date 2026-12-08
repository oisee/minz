Context: "Meduza" is an experimental machine of 1-9 Z80 CPUs (Z80N allowed, no eZ80), each with its own RAM, linked by hardware channels in an FPGA router (Sipeed Tang Console 138K target, emulator first). CPU 0 after reset must behave as a plain ZX Spectrum 128 / Scorpion until software enables Meduza. Language Nanz, toolchain MinZ. Read src/HANDOFF.md, src/docs/adr/0059-meduza-channels-as-0053-transport.md, and the emulator in src/minzc/pkg/meduza (events.go, channel.go, core.go, meduza.go) plus src/stdlib/meduza/chan.nanz.

Current interrupt model (verify in code):
- Per-CPU INT line = PENDING & MASK. Levels: RX (bit0), TX_FREE (1), CLOSED (2) over the CPU's channels. Latched edges, W1C ACK: BARRIER (4), SIGNAL (5), EV_ERR (6).
- SIGNAL: any CPU sends an edge to any set of CPUs (16-bit mask) via SELECT $FF + 1-2 DATA bytes + COMMIT. No payload.
- IM 2 vector on the bus = $F0 + 2*lowest set bit of INT; fixed priority; vector base fixed. IM 1 -> $0038. IM 0 modeled as RST $38 on the bus.
- NMI only from host/debugger (Machine.NMI/NMIAt); planned MMU ownership trap NMI (MP6). Deliberately no CPU->CPU NMI, no watchdog.
- Missing: timers (planned MP7), ULA 50 Hz frame interrupt for CPU 0 compatibility mode, programmable vector base/priorities, signal with payload, per-device vectors / daisy chain (as on ZX Next hardware IM2).

Question: which interrupt sources and controls should Meduza add, in what order, and how exactly? Please give a concrete, opinionated recommendation covering:
1. The 50 Hz frame interrupt for CPU 0 compat mode (and whether other CPUs should see a frame/VBlank event; how it relates to the planned TimerEvent/VBlankEvent channels in the brief).
2. Timers: per-CPU or global, one-shot/periodic, units (master-clock ticks vs T-states), how they appear (event bit, channel, both), interaction with deterministic emulation and sleep.
3. IM 2 vectors: keep fixed $F0+2b, or a vector-base register, per-source vectors, programmable priority? What goes on the bus and why. What about IM 0 (any reason to put real instructions on the bus)?
4. CPU->CPU NMI: confirm or challenge the decision against it; if you would allow anything (e.g. a supervisor-only NMI, a watchdog), specify its exact gating.
5. Targeted vs broadcast interrupts: is the SIGNAL mask enough, should signals carry a payload or a reason code, should there be multiple signal lines?
6. Anything in the current code that would make these additions awkward or wrong (bit allocation in MASK/PENDING, edge vs level choices, determinism, compat-mode rules).
Keep it under ~150 lines, cite file:line for claims about the code, and separate "do now", "later", "don't".
