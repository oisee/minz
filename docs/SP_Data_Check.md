# SP-as-data check (`mza --check-sp-data`)

A common Z80 technique points SP at data: `LD SP,table` followed by `POP`
reads a table two bytes per instruction, and `LD SP,buffer_end` followed by
`PUSH` fills a buffer or screen. If a maskable interrupt is accepted while SP
points at data, the CPU pushes the return address at SP-2 and SP-1, and the
handler's own pushes go lower still: two or more bytes of the data are
destroyed. The code is correct only if interrupts cannot be accepted while
SP is not a real stack, or if the program is built to tolerate it. Such bugs
appear only when an interrupt lands inside the window, so they are rare and
hard to reproduce. This check finds them statically in the assembled image.

```bash
mza prog.a80 -o prog.bin --check-sp-data prog.sp.json
mza prog.a80 -o prog.bin --check-sp-data prog.sp.json --check-sp-data-strict
```

It works on any assembly source, not only compiler output. It reuses the
decoder, control flow and entry discovery of the [cost report](Cost_Report.md)
(`pkg/wcet`; analysis in `pkg/wcet/spdata.go`, annotations in
`spdata_annotate.go`). Without the flag `mza` output is unchanged.

Exit status: 2 when there is an untolerated `error` finding (with
`--check-sp-data-strict` also an untolerated `warning`); 1 for assembly
errors as before; 0 otherwise. The JSON is written in every case. eZ80
(`-t agon`) and Game Boy targets are refused.

## What it reports

| Kind | Severity | Meaning |
|---|---|---|
| `interrupt-in-window` | `error` if interrupts are definitely enabled, `warning` if unknown | SP may point at data and an interrupt may be accepted |
| `ei-in-window` | same | as above, where the interrupt is enabled by an `EI` executed while SP is data and more than the one delayed instruction runs before SP is restored |
| `call-in-window` | `warning` | `CALL` or `RST` while SP may be data: the return address is written into the data (independent of interrupts) |
| `ret-in-window` | `note` | `RET`/`RETI`/`RETN` while SP may be data: returns to a data word (sometimes intended: RET-threaded dispatch) |
| `annotation` | `error` | a malformed or misplaced `@sp` annotation; never tolerable |

One interrupt finding is reported per window (per instruction that made SP
data), however many times SP is re-pointed inside it, with the runs of
consecutive instructions where an interrupt may come listed in `ranges`.
Each record says which entry it was found from, why interrupts may be
enabled (which `EI`, or "unknown at entry X"), and whether the window pops,
pushes or both.

stderr gets one line per finding, `file:line: severity: message`, one per
place the analysis did not follow (`note: sp-data check gave up (...)`) and
a summary line. A tolerated finding is printed as a `note`.

## The rule

The analysis is a forward dataflow over the instruction-level control-flow
graph, per entry, of two facts at every program point.

### Interrupts: may one be accepted before this instruction?

IFF1 is `off`, `on` or `unknown` (unknown counts as may-be-on); joins of
`off` and `on` give `unknown`.

- `DI` sets `off`. `EI` sets `on` from the instruction after the next one:
  no interrupt is accepted between `EI` and the following instruction, so
  `EI / LD SP,(save)` and `EI / RET` are safe, `EI / NOP / LD SP,(save)` is
  not. Consecutive `EI`s keep the delay.
- `RETI`/`RETN` end the routine with the state `unknown` (they copy IFF2).
- `HALT` with interrupts `off` waits for ever (NMI is not modelled);
  otherwise the path continues.
- `CALL nn` and `RST n` into code of the image use a summary of the
  routine, computed to a fixed point: the state at its returns as a function
  of the state at its entry (unchanged, forced off, forced on, unknown),
  together with the SP state at its returns and the saves it makes. A call
  to an address outside the image (ROM, BDOS) leaves the state `unknown`.
- An interrupt can be accepted before an instruction when IFF1 may be on and
  the previous instruction was not `EI`. The state before an instruction is
  the state an interrupt would find.

### SP: real stack or data?

- SP becomes **data** when it is loaded (`LD SP,nn`, `LD SP,HL/IX/IY`,
  `LD SP,(nn)`) while the old stack pointer is saved on the path:
  - in a memory cell: `LD (nn),SP`, or `LD (nn),HL/DE/IX/IY` of a register
    holding the saved SP; the self-modifying form `LD (restore+1),SP ...
    restore: LD SP,0` counts (the cell is the immediate of that `LD SP,nn`);
  - in a register: `LD HL,0 / ADD HL,SP` (also IX, IY); `EX DE,HL` moves the
    fact between HL and DE. The register holds the save until anything
    writes it (register effects from `pkg/z80effects`).
- SP is a **stack** again when it is reloaded from the save: `LD SP,(nn)` of
  a saved cell, the patched `LD SP,nn`, or `LD SP,rr` of a register still
  holding the save. Any other load of SP inside a window (`LD SP,HL` per
  row, `LD SP,nn` per segment, `ADD HL,DE / LD SP,HL` in a loop) re-points
  the data pointer and keeps the window open.
- A load of SP with **no save** on the path is a stack setup: SP stays a
  stack.
- `LD SP,rr` of a register holding SP plus a constant (`LD HL,-n /
  ADD HL,SP`) moves SP within what it points at: a stack frame stays a stack,
  a window stays a window.
- The window state flows across jumps, shared exit paths, and out of called
  routines (summaries), so a save in one routine and the restore on a shared
  exit or in a routine reached by `JP` are paired.
- Joins: SP *may* be data when it is data on any path. A restore missing on
  one branch therefore leaves the window open after the join.

A stack switch with a save (`LD (old),SP / LD SP,own_stack / ... /
LD SP,(old)`) has the same shape as a data window and is reported as one;
mark it with `; @sp stack` after the load (the compiler's CP/M runtime
does).

### Entries

The entries are those of the cost report: the program entry (`END` label,
else the first `ORG`), every `; @func` label and every `CALL` target, plus
`RST` vectors with code and labels annotated `@sp entry` or `@sp isr`. Each
is analysed from SP = stack. The interrupt state at an entry is

- the annotated one (`@sp entry di|ei`, `@sp isr` = off);
- for a routine entered only by `CALL`/`RST`, the join of the states at its
  call sites (so a routine only called between `DI` and `EI` is analysed with
  interrupts off);
- otherwise `unknown` (the program entry, `; @func` entries, routines whose
  callers are never reached).

The JSON lists every entry with the state assumed and its source
(`declared`, `callers`, `default`).

## Annotations

Comments, like `; @func`. A word `@sp` starts the annotation; anything
after the keyword is checked. Unknown keywords, `@sp-...`/`@sp:` spellings,
missing arguments and misplaced annotations are `annotation` errors.

| Annotation | Applies to | Meaning |
|---|---|---|
| `; @sp data` | the first instruction on a later line | SP is data from here on (for shapes the save rule cannot see, e.g. the old SP is never restored) |
| `; @sp stack` | the first instruction on a later line | SP is a real stack from here on (ends a window; marks a stack switch) |
| `; @sp tolerate REASON` | the instruction on its line, or the next one | the windows opened by this instruction are tolerated |
| `; @sp tolerate guard=N [REASON]` | same | as above, stating that N bytes below SP are scratch. N >= 2 (accepting an interrupt alone writes 2 bytes); a handler that pushes k words before switching stack needs 2+2k; nested interrupts more. N is recorded, not verified |
| `; @sp tolerate begin [guard=N] REASON` ... `; @sp tolerate end` | lines between | findings lying wholly between the two lines are tolerated |
| `; @sp entry di` / `; @sp entry ei` | the instruction on its line, or the next one | this entry is reached with interrupts disabled / enabled (also makes it an entry) |
| `; @sp isr` | same | an interrupt handler entry: starts with interrupts disabled |

A tolerated finding stays in the JSON with `"tolerated": true`, the reason
and `guard_bytes`, but does not fail the check. A `tolerate` on an
instruction that opens no window is an error.

## JSON

For the source `main: EI / LD (save),SP / LD SP,table / POP HL /
LD SP,(save) / RET` (one instruction per line after `ORG $8000`):

```json
{
  "version": 1,
  "target": "z80",
  "file": "prog.a80",
  "findings": [
    {
      "kind": "interrupt-in-window",
      "severity": "error",
      "message": "SP is data from line 5 (LD SP, table) and an interrupt may be accepted (EI at line 3)",
      "start": {"line": 6, "address": 32776, "label": "main+8", "text": "POP HL"},
      "end":   {"line": 7, "address": 32777, "label": "main+9", "text": "LD SP, (save)"},
      "ranges": [{"start": {...}, "end": {...}}],
      "opened_by": {"line": 5, "address": 32773, "label": "main+5", "text": "LD SP, table"},
      "opened_how": "save",
      "interrupts": ["EI at line 3"],
      "entries": ["main"],
      "stack_ops": "pops",
      "tolerated": false
    }
  ],
  "summary": {
    "entries_analysed": 1,
    "windows": 1,
    "findings_by_severity": {"error": 1, "warning": 0, "note": 0},
    "untolerated_by_severity": {"error": 1, "warning": 0, "note": 0},
    "tolerated": 0,
    "gave_up": [],
    "assumptions": ["..."],
    "entries": [{"name": "main", "address": 32768, "interrupts": "unknown", "source": "default"}]
  }
}
```

- `findings` are sorted by start line, then kind. `start`/`end` are the
  first and last instruction before which an interrupt may be accepted (for
  call/ret findings: the instruction itself). `opened_how` is `save` or
  `annotation`. `stack_ops` is `pops`, `pushes`, `both` or `none`.
  `tolerate_reason` and `guard_bytes` appear on tolerated findings.
- `gave_up` lists places the analysis did not follow, sorted by address,
  each with `kind`, `at` and `message`:
  - `indirect-jump`: `JP (HL)/(IX)/(IY)`, targets not followed;
  - `leaves-code`: control reaches an address with no instruction (data,
    ROM, the end of the image);
  - `unsupported`: an encoding the decoder does not model;
  - `save-register-clobbered`: the register holding the saved SP is
    overwritten while SP may be data (the window stays open: its restore
    is no longer recognised);
  - `sp-adjust-in-window`: `INC SP`, `DEC SP` or `EX (SP),rr` inside a
    window; treated as a data access, never as a restore.

  "0 findings" with a non-empty `gave_up` means nothing was seen on the
  paths that were followed, not that the program is safe.
- Line numbers are those of the source as `mza` reads it (after `INCLUDE`
  expansion, as in the listing).

## Example

```asm
    ORG $8000
sum:                    ; called with interrupts enabled
    LD (save), SP
    LD SP, table
    POP HL              ; <- an interrupt here overwrites table+0..1
    POP DE
    ADD HL, DE
    LD SP, (save)
    RET
save:  DW 0
table: DW 100, 200
```

```
prog.a80:5: warning: SP is data from line 4 (LD SP, table) and an interrupt may be accepted (interrupt state unknown at entry sum) [to line 8] [entry sum]
```

Wrapping the window in `DI` ... `EI` clears it; `EI` directly before
`LD SP,(save)` is still safe (the delay), one instruction earlier is an
`ei-in-window` error. If the interrupt handler is known to cope, mark the
load: `LD SP, table ; @sp tolerate guard=2 handler does not use the data`.

## Assumptions and limits

This is a lint with stated assumptions (also in the JSON's `assumptions`),
not a proof:

- only maskable interrupts are modelled; NMI is ignored;
- computed jumps are not followed (listed in `gave_up`); calls to code
  outside the image leave the interrupt state unknown and are assumed to
  keep SP;
- self-modifying code is followed only for the patched restore
  `LD (L+1),SP ... L: LD SP,0`; a cell holding a save is assumed not to be
  overwritten by other stores;
- the save rule cannot see a window whose old SP is never saved, or is
  saved by other means (`PUSH` of a copy, `EX (SP),HL`, arithmetic other
  than `LD rr,const / ADD rr,SP`): mark those with `@sp data` / `@sp stack`;
- a stack switch with a save is reported as a window (annotate `@sp stack`);
- facts are joined per instruction, not per path: a register holding the
  save on only some of the paths into a load is not trusted (possible false
  positive), and a save on only some paths makes a later load of SP a window
  on all of them;
- `INC SP`/`DEC SP`/`EX (SP)` in a window are listed in `gave_up`, not
  modelled as a restore;
- there is no second "suspect" signal for `LD SP,label` loads without a save
  followed by `POP` of a data label: it was left out to keep the check
  low-noise; such shapes need `@sp data`;
- the routine summary does not follow which registers a callee preserves
  beyond "may write": a register save across a call to a routine that saves
  and restores that register is dropped (possible false positive).

## Verification

- `TestSPDataCheck` (`pkg/wcet`) covers each rule on small snippets: the
  classic window with interrupts on, inside `DI`/`EI`, unknown at entry,
  `EI` one instruction too early and directly before the restore, `EI/RET`,
  self-modified restore, restore missing on one branch, loops, calls before
  and inside the window to a routine that enables interrupts, a routine only
  called with interrupts off, entry and range annotations, tolerations with
  a guard, a stack setup, an interrupt handler on its own stack, stack
  frames through IX/HL, register saves in IX and via `EX DE,HL`, a clobbered
  save register, push windows, a shared exit path, a save made by a called
  routine, an indirect jump, `INC SP` in a window and malformed annotations.
- `TestSPDataCostCorpus` runs it over the cost report's hand-written test
  routines.
- `TestCheckSPData` (`cmd/mza`) checks the flag, the stderr form and the
  strict mode.
