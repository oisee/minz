# ADR 0060 decision log

Decisions taken while implementing ADR 0060 (typed channels, `system`
block). Alice asked on 2026-12-12 for autonomous work with every decision
logged here. Each entry: what, why, alternatives.

## 2026-12-12

1. **Endpoint prefixes `send T` / `recv T`** (not `tx` / `rx`). They match
   the methods `.send` / `.recv` and need no abbreviation to read; contextual,
   so no keyword cost. Second opinion (codex): same.
2. **Block keyword `system`** (not `meduza` / `machine`). With MP5 and
   network peers the block places stages on things that are not one Meduza
   board; `machine` suggests one hardware boundary. Codex: same.
3. **`for v in inp` fail-stops** on any result except `MD_OK` / `MD_EOF`. An
   error never looks like EOF; explicit `recv` already handles errors, so no
   new control-flow form. Alternative (an error arm) rejected for step 1.
4. **No drain on an abandoned `recv`.** Draining can wait forever and
   invents cancellation; the ADR now says abandoning *may* deadlock (not that
   the sender always blocks).
5. **Worker farms: explicit `cpu` lines with constant arguments.** Channel
   arrays and `cpu 1..8` add indexing, expansion and ownership rules; later
   sugar.
6. **Channel numbering**: explicit `= n` reserved first, then lowest free
   numbers in declaration order (codex: otherwise a later explicit number can
   collide with an earlier implicit one).
7. **Close state**: one byte per `send` channel per image, shared by every
   clone using that channel, set on the close *attempt*; automatic close
   ignores its result; fail-stop skips cleanup.
8. **Fail-stop report**: new control value `CtlFail | code` (code = `MD_*`
   result) on `PortCtl`; the emulator ends the CPU and records code and the
   selected channel. Alternative (a fault global read by the host via a
   symbol) rejected: needs symbols in the manifest and works only for our
   images.
9. **Type identity**: same type after alias resolution (aliases structural,
   structs nominal). Manifest hash v1 = SHA-256 (16 hex) over a canonical
   text including struct and field names. Names are in, so a renamed field is
   a schema change; for step 1 the hash is informational (no net yet).
10. **Reachability and `@asm`**: identifiers in a reachable `@asm` body that
    name a function or global count as uses (conservative).
11. **Base branch**: `meduza-lang` merges `meduza-next` (#420), because the
    lowering needs `md_close -> u8` and the sticky-ERR contract. When #420
    merges, nothing changes for this branch.
