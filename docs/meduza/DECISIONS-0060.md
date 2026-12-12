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
12. **Element types: scalars and structs; 1-255 bytes.** Found while
    testing: #420's `md_send` / `md_recv` return `MD_REJECTED` for length 0,
    which is how 256 would travel. Rather than change the library in this
    step, 256 is refused with a message; a bare array is refused too (a
    by-value array parameter is not supported by the code generator; a
    struct with an array field is), so it is wrapped in a struct.
13. **Constant stage arguments stay parameters** (the stub passes the
    literal); they are not substituted into the body, because a parameter
    may be assigned. Only endpoints are erased (they cannot be assigned).
14. **`send` of a variable goes straight to `md_send(n, &v, size)`**; other
    values go through a per-channel helper that has their address. Measured:
    with globals the typed ping-pong round trip is 2136 T against 2137 T
    hand-wired. With local structs it is 2348 T: the code generator keeps
    the frame pointer in a spill slot; that is a code-generation issue, not
    a channel one, and is left to the compiler work.
15. **`mz --meduza` compiles every image with the pipeline defaults** (plus
    `--Osize`); other code-generation flags are not passed through yet. A
    system program compiled without `--meduza` is refused with a message.
16. **Image symbols go to `Name.cpuN.sym`** ("name 0xADDR" per line) so that
    `mzm -peek cpu:symbol:n` works without re-assembling; the manifest stays
    free of symbols.
17. **The example lives in `docs/meduza/examples/`**, not `examples/`: the
    corpus sweep compiles every file under `examples/` without `--meduza`.
18. **Pruning**: every string field of a reachable node that is not a local
    name of its function counts as a use (calls and addresses always). Found
    by a test: chan.nanz has `var s`, which kept a stage named `s` alive.
    A function that still takes endpoints never enters an image.
19. **A function that takes endpoints cannot be used as a value** (no
    function pointer to it): an indirect call could pass a raw number.
20. **Review of step 1 (codex, by probes; its final answer was cut off by a
    filter, the probe results were read from its log).** Fixed:
    a user function named `__md_ep_*` could receive an endpoint (intrinsics
    are now matched by exact name, and every user name starting with `__md_`
    is refused: functions, globals, parameters, locals); `eat(o.send(7))` was
    refused (call arguments are now checked recursively); `|| &o` escaped the
    capture check; `h()` with a missing endpoint argument panicked; a user
    `md_exit` replaced the library's in the stub (the library's mangled name
    is preferred); a user function `s__ch0` collided with a clone (clones are
    `__md_<f>__ch<n>`); a global was pruned when a local of the same name
    existed in another scope (a name of a global now always keeps it).
21. **The meduza tests stay out of `ci.yml` in this PR.** Ten autosiril
    receipts pin the SHA-256 of `.github/workflows/ci.yml`; one added
    `go test ./pkg/meduza ./pkg/meduzasys` line failed the frozen echo
    replay ("refresh complete echo evidence"). Refreshing ten chained
    receipts for one line is out of proportion here, and #420 does not run
    these packages in CI either. Follow-up: one small PR that adds the line
    together with the receipt refresh, coordinated with minz-m2. Until then
    the packages are run by hand (`pkg/hir`, `pkg/meduza`, `pkg/meduzasys`,
    `pkg/nanz` green on 2026-12-12).
