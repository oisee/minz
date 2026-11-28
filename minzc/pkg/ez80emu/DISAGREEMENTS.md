# eZ80 core: disagreement ledger

This core follows Zilog's eZ80 CPU User Manual **UM0077** (UM007715-0415;
"UM0077 line N" means line N of the PDF text extraction kept under
`~/dev/agon-ref/research/um0077.txt`, "p.N" is the manual's page). It is checked
against:

- **ref** — the `ez80` Rust crate by Tom Morton (`tomm/ez80`, BSD-3), pinned to
  rev `13c151e89f520b3bae3343bea9d67d06e8037cfa`, the revision
  fab-agon-emulator 1.2.6 uses. File:line references are to that revision.
  `refgen/` is the runner that produced `testdata/vectors.jsonl.gz`.
- **CEmu** — `CE-Programming/CEmu` `core/cpu.c` and `core/registers.h` at
  commit `dd38ccec41cf201dcd360b2928f6db301cfbe9da` (read only, as a second
  opinion; nothing is copied from it).

Every case where the three differ is listed below with the way the tests treat
it. `TestVectors` replays all 74 132 vectors; a vector may differ from the
reference only inside one of the classes `D2`–`D24` (implemented in
`classify_test.go`, each with the fields it may change and, where possible, a
predicate on the exact difference). Two fields are masked globally (D1, D2).
Nothing else is masked.

Vector totals at the time of writing (`go test ./pkg/ez80emu -run TestVectors -v`):
74 132 vectors, 32 499 identical after the global masks, 35 960 on slots this
core treats as illegal (D3), 5 673 in the other classes.

## Global masks

### D1 — F bits 3 and 5
- UM0077 Table 6 (p.14-15): "Bits 3 and 5 are not used."
- ref: copies result bits 5/3 into F on every flag-setting operation, Z80 style
  (`src/registers.rs:386`, block forms `:394`).
- CEmu: preserves them (`registers.h:207` `cpuflag_undef(a) ((a) & (FLAG_3 | FLAG_5))`,
  ORed into every result).
- Here: preserved (CEmu behaviour; no instruction derives them).
- Test: F is compared under mask `0xD7` in every vector. Bits 3/5 actually differ in
  22 680 vectors. FUSE: 264 tests differ only there.

### D2 — R register
- UM0077 p.10: "The 7 least significant bits (lsb) of the R register are automatically
  incremented after each instruction fetch. The most significant bit (msb) can only be
  changed by writing to the R register."
- ref: `R = R + 1` once per instruction, all 8 bits (`src/cpu.rs:88`, `:152`).
- CEmu: +1 (stored rotated, `+= 2`) per opcode byte fetched (`cpu.c:979`, `:1377`), CB
  counted only unprefixed (`:1282`), extra increments on taken RET cc (`:1200`), block
  repeats (`:825-833`), mixed CALL (`:448`).
- Here: +1 on the low 7 bits for every opcode-position byte (suffix, DD/FD, ED, CB and
  the opcode; DD CB d op counts DD and CB), i.e. the Z80 M1 rule.
- Test: R is not compared in vectors (it differs in 71 831 of them). It *is* compared in
  the FUSE run, where all non-trapping tests agree. `LD A,R` (ED 5F) copies R into A, so
  its A and F may differ: class `D2-ld-a-r` (48 vectors).

## Classes

### D3 — illegal instructions trap; the reference executes them
- UM0077 p.46: "Binary values and sequences for which no operation is defined are illegal
  instructions. When an eZ80 processor fetches one of these illegal instructions, it
  performs a TRAP operation." The legal set here is exactly the encodings listed on the
  UM0077 instruction pages (see `testdata/decode_table.txt`): main 248, CB 248 (CB 30-37
  SLL traps), ED 133, DD/FD 95 each, DD CB / FD CB 31 each.
- ref: invalid ED slots are "NONI + NOP" (`src/decoder_ez80.rs` `build_noni_nop`); DD/FD
  before a non-index opcode is ignored Z80-style (the `state.index` hack,
  `decoder_ez80.rs:69-90`); SLL and the DD CB register-copy forms execute.
- CEmu: traps on the same classes (`cpu.c:1283`, `:1287`, `:1443`, `:1551`, `cpu_trap()` in
  every unassigned slot) **except** ED 30 / ED 70 (IN0/IN without store, `:1381-1389`,
  `:1433-1441`) and ED 63 / ED 6B (alternate LD (nn),HL, `:1468-1474`), which it executes.
  UM0077 lists none of the four (Tables 54, 55, 72), so they trap here.
- Not specified by UM0077 and chosen here: the pushed return address is the first byte of
  the illegal instruction (CEmu pushes the address of the offending byte after any
  prefix, `cpu_trap_rewind`); the TRAP costs its fetched bytes, the pushes and 2 internal
  cycles (as RST).
- Test: 35 960 vectors trapped here; only "we trapped" is asserted for them. The TRAP
  frame (ADL / Z80, MADL 0/1) and the `OnTrap` hook are directed tests (`TestTrapADL`,
  `TestTrapZ80MADL`, `TestTrapHook`).

### D4 — H flag of 24-bit ADD/ADC/SBC
- UM0077 ADC HL,ss p.85: "H Set if carry from bit 11; reset otherwise." (same text for
  ADD HL,rr, SBC HL,rr, ADD IX/Y; no mode distinction).
- ref: in long mode H is the carry out of bit 19 (`src/registers.rs:402-410`,
  `:427-429` shift the operands right by 16 before the 8-bit rule).
- CEmu: bit 11 in both widths (`registers.h:216-217`).
- Here: bit 11.
- Test: class allows only H to differ and only for the .L data width (299 vectors);
  `TestHalfCarry24`.

### D5 — BIT b,(HL) / BIT b,(IX/Y+d) cycles
- UM0077 line 5339 `BIT b,(HL) X 3 CB,kk`; line 5408 `BIT b,(IX+d) X 5 DD,CB,dd,kk`.
- ref: one extra internal cycle (commit 0cc7363 "Fix timing of memory-to-memory ops ...
  set/res/bit (hl): 1 internal cycle"), i.e. 4 / 6.
- Here: UM0077 (3 / 5). Class: cycles only, ref = ours + 1 (960 vectors).

### D6 — RES/SET b,(HL) and (IX/Y+d) cycles
- UM0077 lines 12496/14593 print 3 for RES/SET b,(HL) and lines 12546/14639 print 5 for
  the (IX+d) forms — the same numbers as BIT, which only reads. A read-modify-write cannot
  take fewer cycles than fetches + read + write (4 / 6).
- ref: 5 for (HL) (one internal cycle), 6 for (IX+d) (none).
- Here: 5 / 7, the RL (HL) / RL (IX+d) timing (UM0077 lines 13141, 13189), one internal
  cycle for every CB-page read-modify-write. These are listed as UM0077 exceptions in
  `TestUM0077Cycles`. Class `D6` covers the (IX+d) forms, cycles only, ref = ours − 1
  (1 280 vectors); the (HL) forms agree with the reference.

### D7 — JP (HL) / JP (IX) / JP (IY): suffix mode switch and cycles
- UM0077 Table 16 (p.27-28): `JP.L (rr)` from Z80 mode "Write the 3-byte value stored in
  rr[23:0] to PC[23:0]. Set the ADL mode bit to 1."; `JP.S (rr)` from ADL mode "Reset ADL
  mode bit to 0". Cycles: line 8346 `JP (HL) 0/1 3`, line 8397 `JP (IX) 4`, line 8398
  `JP.S (IX) 5`.
- ref: never changes ADL for JP (rr) and charges 1 internal cycle (2 / 3)
  (`src/opcode_jumps.rs:101-110`).
- CEmu: `cpu_jump(cpu_read_index(), cpu.L)` — mode follows the data width (`cpu.c:1251`).
- Here: UM0077 / CEmu. Class allows ADL, PC, cycles (160 vectors); `TestJPSuffixes`.

### D8 — RET / RET cc / RETI / RETN with .SIS or .SIL
- UM0077 Table 18-20: `RET.S`, `RETI.S`, `RETN.S`: "An invalid suffix."
- ref: plain RET plus a message on stderr (`src/environment.rs` `subroutine_return`).
- CEmu: any suffix selects the mixed return that pops the mode byte (`cpu_return`,
  `if (cpu.SUFFIX)`).
- Here: as CEmu. Not compared (UM0077 leaves it undefined): class allows SPS, SPL, ADL,
  PC, cycles (162 vectors).

### D9 — JP Mmn / JP cc,Mmn with a suffix
- UM0077 Table 15: `JP.SIL`, `JP.LIS` "An illegal suffix for this instruction" (they do
  not trap, p.46); Table 58 (JP cc) defines `JP.SIS cc` from ADL (to Z80 mode) and
  `JP.LIL cc` from Z80 mode (to ADL).
- ref: JP Mmn switches only for .SIS/.LIL (`handle_jump_adl_state`,
  `src/opcode_jumps.rs:54-75`); JP cc never switches (`build_jp_eq`, `:88-99`), which
  contradicts Table 58.
- CEmu: new mode = data width L for both (`cpu.c:1264`, `:1277`).
- Here: as CEmu. Class allows ADL and PC (58 vectors); `TestJPSuffixes` checks
  `JP.SIS Z,mn` from ADL mode.

### D10 — RRD / RLD cycles
- UM0077 lines 13569 `RLD X 5`, 14044 `RRD X 5` (2 fetches + read + write + 1).
- ref: 4 (no internal cycle). CEmu: `cpu.cycles++` (`cpu.c:1592`, `:1604`) = 5.
- Here: 5. Class: cycles only, ref = ours − 1 (80 vectors).

### D11 — LD MB,A in Z80 mode
- UM0077 p.215: "In ADL mode (ADL mode bit = 1), the CPU writes the contents of the
  accumulator, A, to the MBASE register. otherwise., no operation occurs (two-cycle NOP)."
- ref: writes MBASE in both modes (`src/opcode_ld.rs:335-341`).
- CEmu: `if (cpu.ADL)` (`cpu.c:1535`).
- Here: UM0077. Class: MB only, Z80 mode only (24 vectors); `TestLDMB`.

### D12 — instructions the reference does not implement (stopped class)
- ref decodes these as `build_log_unimplemented` (prints "Unimplemented opcode", fetches
  no operand, changes nothing; `src/decoder_ez80.rs`): TSTIO n (ED 74), SLP (ED 76),
  LD I,HL (ED C7), LD HL,I (ED D7), INIM/INDM/INIMR/INDMR (ED 82/8A/92/9A),
  OTIM/OTDM/OTIMR/OTDMR (ED 83/8B/93/9B), INI2/IND2/INI2R/IND2R (ED 84/8C/94/9C),
  OUTI2/OUTD2/OTI2R/OTD2R (ED A4/AC/B4/BC), INIRX/INDRX (ED C2/CA).
- Here: implemented from the UM0077 pages (p.367 TSTIO, p.347 SLP, p.200 LD I,HL, p.195
  LD HL,I, p.163-178 and p.256-274 for the block I/O family). Vectors are not compared
  (940); directed tests: `TestIN0andTSTIO`, `TestSLP`, `TestLDAIandIHL`,
  `TestBlockIOeZ80`. Cycle counts of all of them are checked against UM0077 in
  `TestUM0077Cycles`.
- Choices UM0077 leaves open: INIM/INDM/OTIM/OTDM S, H, P/V, C are "Undefined" — we
  follow CEmu (`cpu.c:735-737`: S, Z from B, H = borrow from bit 4, P/V = C = 0).
  LD HL,I: UM0077 lists S ("Set if the I register is negative"), Z, H=0, P/V=IEF2, N=0;
  we take S from I bit 15. CEmu sets no flags and loads `I | MBASE<<16` into HL
  (`cpu.c:1648-1650`); we load `I` (HLU = 0).

### D13 — MLT SP uses the data width
- UM0077 lines 10822 `MLT.L SP 0 6 49 ED 7C`, 10823 `MLT.S SP 1 6 52 ED 7C`: the suffix
  selects SPL or SPS as for every other SP operand (p.87: "In ADL mode, or when the .L
  suffix is employed, SPL is used for SP").
- ref: `get16(SP)` / `set16(SP)` always, i.e. SPS (`src/opcode_alu.rs:153-162`).
- Here: SPL for .L, SPS for .S. Class: SPS/SPL only (20 vectors); `TestMLT`.
- MLT and the upper byte (UM0077 p.246: "rr[15:0] ← rr[15:8] × rr[7:0]"): bits 23:16
  are cleared here, by the reference (`set16`) and by CEmu (`cpu_write_rp`, `cpu.c:1508`),
  so no test difference.

### D14 — IN0 r,(n) flags
- UM0077 p.153: S, Z, P/V from the byte, "H Reset", "N Reset", C not affected.
- ref: flags of a subtraction `data - data` (`src/opcode_io.rs:61-70`): N=1 and H/P from
  the arithmetic rule.
- CEmu: S, Z, parity, C kept (`cpu.c:1386-1388`).
- Here: UM0077. Class: F only (280 vectors); `TestIN0andTSTIO`.

### D15 — Z80 block I/O: INI/IND/INIR/INDR/OUTI/OUTD/OTIR/OTDR
- UM0077 p.171 (INI): "(HL) ← ({UU, BC[15:0]}); B ← B – 1; HL ← HL+1"; only Z
  ("Set if B – 1 = 0") and N ("Set if msb of data is a logical 1") are affected; cycles
  5 and 2 + 3·B (lines 7873, 8143).
- ref: undocumented-Z80 (TUZD) flag rules (`update_block_flags`,
  `src/registers.rs:478`), IN forms read the port **after** decrementing B
  (`src/opcode_io.rs:119-121`), no internal cycle, repeats re-fetch the opcode and
  rewind by 2 bytes, dropping a suffix on the repeated iterations.
- CEmu: port BC before decrementing B, only Z and N change (`cpu.c:745-750`, `:774-779`).
- Here: UM0077. Not compared (320 vectors); `TestINIandOUTI`.

### D16 — CPIR / CPDR repeats
- UM0077 lines 6188/6091: CPIR/CPDR `1 + 3·BC`, .S/.L forms `2 + 3·BC`.
- ref: re-fetches the opcode on every iteration and rewinds by 2, so a suffix is lost on
  the second iteration (`src/opcode_alu.rs:144-148`).
- CEmu: 2 internal cycles per repeated iteration, 1 on the last (`cpu.c:708-727`), the
  same total as UM0077.
- Here: UM0077 (as CEmu). Class allows F, BC, HL, PC, cycles (200 vectors);
  `TestCPIRSuffixRepeats`.

### D17 — JR cc,d taken
- UM0077 line 8518 `JR cc',d X 2/3`. ref: +2 when taken (`src/opcode_jumps.rs:40`) = 4.
  CEmu: +1 (`cpu.c:1013`). Here: 3. Class: cycles only, ref = ours + 1 (87 vectors).

### D18 — RET cc taken
- UM0077 line 12815 `RET cc 0/1 2 if cc false, 6/7 if cc true`.
- ref: taken = fetch + 2 + pops = 5 / 6 (`src/opcode_jumps.rs:283-292`).
- Here: UM0077. Class: cycles only, ref = ours − 1 (98 vectors).

### D19 — CALL.IL cc,Mmn from Z80 mode loses the upper address byte
- UM0077 Table 47 (p.112-113), ADL 0 / .IL: "Load the 3-byte address {MM, mm, nn} from the
  instruction into PC[23:0]."
- ref: CALL cc fetches with `advance_immediate_16mbase_or_24` (`src/opcode_jumps.rs:181`),
  which replaces MM by MBASE for a short data width. (Unconditional CALL uses
  `advance_immediate16or24` and is correct.)
- Here: UM0077. Class: PC only (20 vectors); `TestCallSISAndLIL`.

### D20 — CALL with a suffix UM0077 does not define for the mode
- UM0077 Table 14 defines `40 CD`/`52 CD` from Z80 mode and `49 CD`/`5B CD` from ADL mode
  only.
- ref: `52 CD` from ADL and `49 CD` from Z80 mode push a plain return address without a
  mode byte and print "invalid call size prefix" (`src/opcode_jumps.rs:133-136`,
  `:157-160`).
- CEmu: pushes `(MADL << 1) | ADL` and picks the stack by `IL || (L && !ADL)`
  (`cpu.c:446-459`).
- Here: the .IS/.IL half decides (`49 CD` in Z80 mode behaves as `40 CD`, `52 CD` in ADL as
  `5B CD`), mode byte 02h/03h. Not compared: class allows SPS, SPL, ADL, PC, cycles,
  writes (58 vectors).

### D21 — RST n
- UM0077 lines 14163-14165: `RST n 0/1 5/6`, `RST.S n 1 8 52,kk`, `RST.L n 0 7 49,kk`
  (fetches + pushes + 2 internal). UM0077 p.34: "When the MADL control bit is set to 1, the
  CPU pushes a byte onto the stack that contains the current memory mode whenever an
  interrupt, trap, or restart occurs."
- ref: no internal cycles (3 / 4 unsuffixed); no mode byte for unsuffixed RST with
  MADL=1; `40 kk` in ADL mode does nothing at all (`src/opcode_jumps.rs:190-248`).
- CEmu: one internal cycle (`cpu.c:425`) and the mode byte only for suffixed RST
  (`cpu_rst(..., cpu.SUFFIX)`, `:1681`).
- Here: UM0077 (2 internal cycles, mode byte when MADL=1; `40 kk` in ADL = `52 kk`).
  Class: unsuffixed MADL=0 and defined suffixes may differ only by ref = ours − 2 cycles;
  MADL=1 may also differ in SPL and writes; `40 kk` in ADL mode is not compared
  (410 vectors); `TestRST`.

### D22 — CALL cc,mn taken, Z80 mode, no suffix
- UM0077 line 5603 `CALL cc,mn 0 3/6` (while `CALL mn` is 5): one internal cycle when
  taken. CEmu agrees (`cpu.c:1346`). ref: 5.
- Here: UM0077. Class: cycles only, ref = ours − 1 (21 vectors).

### D23 — partial runs of repeating block instructions
- UM0077 `LDIR 2 + 3·BC`: the opcode is fetched once (CEmu issue #33, observed on
  hardware). Here the opcode fetch is charged on the first iteration (5, 3, 3, ...).
- ref: refunds the opcode on repeated iterations and charges it on the last (3, 3, ..., 5;
  `src/opcode_ld.rs:306-321`).
- Totals agree whenever the instruction completes (those vectors compare exactly). Class:
  cycles only, for vectors that stop mid-instruction (99 vectors).

### D24 — (IX/IY+d) in Z80 mode wraps inside the 64 KB page
- UM0077 p.11: in Z80 mode every address is {MBASE, ADDR[15:0]}.
- ref: adds d to the 24-bit {MBASE, IX} (`src/environment.rs:328-339`), so IX+d crosses
  into the neighbouring 64 KB bank.
- CEmu: masks IX+d to 16 bits before adding MBASE (`cpu.c:237-243`).
- Here: UM0077 / CEmu. Class: vectors whose IX/IY+d leaves 0000-FFFF in short mode
  (49 vectors); `TestIndexWrapZ80`.

## Choices with no reference disagreement in the vectors

- **Upper byte after 16-bit (.S or Z80-mode) results.** UM0077 p.11: "the upper byte
  (bits 23:16) of each multibyte register is undefined". The reference (`set16`) and CEmu
  (`cpu_write_rp` masks then writes the whole register) clear it; so do we. Exception:
  EX (SP),HL/IX/IY keeps it (CEmu issue #427, hardware report; ref
  `set16_preserve_17_to_24`; CEmu `cpu_write_index_partial_mode`, `cpu.c:218-228`).
  CEmu also keeps BCU when a 16-bit block instruction decrements BC ("Do not mask BC",
  `cpu.c:410-419`); we and the reference clear it. `TestUpperByteRules`.
- **Mode byte value.** UM0077 Tables 14, 17: 02h from Z80 mode, 03h from ADL mode.
  CEmu pushes `(MADL << 1) | ADL` (`cpu.c:429`, `:434`, `:452`, `:458`), i.e. 00h/01h when
  MADL=0. The reference and this core push 02h/03h. Returns use bit 0 only in all three.
- **LD A,I / LD A,R P/V.** UM0077 p.36, p.189, p.193: "Contains contents of IEF2". CEmu
  uses IEF1 (`cpu.c:1580`, `:1586`); the reference and this core use IEF2 (vectors with
  IEF1 ≠ IEF2 agree). `TestLDAIandIHL`.
- **RETI does not copy IEF2 into IEF1.** UM0077 Table 19 / p.297 name `IEF1 ← IEF2` only
  for RETN. CEmu copies for both (`cpu.c:1514-1517`, "identical to reti on the z80"); the
  reference and this core do not. `TestNMIAndRETN`.
- **RET.L cycles.** UM0077 prints `RET.L 0 6` / `RET.L 1 7` (lines 12720-12721) while
  `RET.L cc` taken is 8 (to Z80) / 9 (to ADL) and `RETI.L`/`RETN.L` are 8 / 9 (lines
  12832-12841, 12970-12977, 13089-13096). We use 2 internal cycles for all of them
  (RET.L = 7 / 8), as the reference does; the two RET.L rows are UM0077 exceptions in
  `TestUM0077Cycles`.
- **DD/FD before ED** is ignored (UM0077 does not list the sequence; CEmu `cpu.c:1375`,
  ref `clear_index`).
- **Repeated suffixes**: the last one wins, each costs a fetch cycle (CEmu `cpu.c:1161-1168`,
  ref decoder loop). Directed vectors "suffix chain" agree.
- **HALT** leaves PC after the HALT opcode (UM0077 p.148: "The Program Counter, PC, stops
  incrementing while in HALT mode"); an interrupt pushes that address.
- **Interrupt entry** (not in the vectors): pushes as UM0077 Tables 21/23 describe plus 2
  internal cycles. The cycle count is our assumption (the reference charges 5 extra and
  quotes a measured 11 on an eZ80F92). IM 2 is a documented stub (vector at
  {I[15:0], data byte}, 2 or 3 bytes). IM 0 executes only RST n.

## UM0077 misprints and how they are handled

`TestUM0077Cycles` runs 1 281 checks over the 827 transcribed attribute rows: 1 232 match,
49 are listed exceptions (`um0077Exceptions`, each with the value used):

| Rows | Printed | Used | Why |
|---|---|---|---|
| 10093-10098 `LD DE/HL,(IY+d)` | 4/5 | 5/6 | all sibling (IX+d)/(IY+d) multibyte loads are 5/6; 3 fetches + 2/3 reads |
| 10388-10391 `LD SP,(Mmn)` | 5/6 | 6/8 | `LD BC/DE,(Mmn)` are 6/8; 4/5 fetches + 2/3 reads |
| 10822-10823 `MLT.L/MLT.S SP` | 6 | 7 | every other suffixed row costs one more cycle than the bare form |
| 12496-12551, 14593-14644 `RES/SET b,(HL)/(IX+d)` | 3 / 5 | 5 / 7 | see D6 |
| 12720-12721 `RET.L` | 6 / 7 | 7 / 8 | see "RET.L cycles" above |
| 9097-9100 `LD IXH/IXL/IYH/IYL,n` | 2 | 3 | the opcode column also omits the n byte; 3 bytes are fetched |
| 9582 `LD.IL (Mmn),A` (ADL 0) | 5 | 6 | 5 fetches + 1 write; `LD.LIL A,(Mmn)` in the same mode is 6 |

Opcode-column misprints corrected before execution (`um0077OpcodeFix`): NEG printed
`EE, 44` (line 10862), `LD.L A,(HL)` printed `40, 7E` (line 8776), `TST.L A,(HL)` printed
`49, ED, 73` (line 15537). Other misprints seen and harmless for the test: line 8738 labels
`ED 5F` as `LD A,I` (it is LD A,R); Table 17 prints RST as `CD nn`; the LDIR page says
"CPDR" in its counter text; rows 8398-8416 give `JP.S/JP.L (IX)` the ADL column X with the
`40`/`5B` prefixes.

## FUSE Z80 tests in Z80 mode

`TestFUSEZ80Mode` runs the 1 335 FUSE tests from `pkg/emulator/testdata` with ADL=0,
MBASE=0 (registers, IFFs, IM, R, halt state and memory compared; T-states never):

| Category | Tests | Cause |
|---|---|---|
| identical | 564 | |
| flags-bits-3-5 | 264 | D1: FUSE expects the NMOS Z80 copies of result bits 3/5 |
| trap-ddcb-reg-copy-or-sll | 450 | DD CB / FD CB with z ≠ 6 and SLL: undocumented Z80, TRAP on the eZ80 |
| trap-sll | 8 | CB 30-37 |
| trap-ed-undocumented | 7 | ED 4E, 5D, 63, 6B, 70, 71, 75 |
| trap-dd-fd-no-index-form | 2 | DD 00, DD FD 00: the Z80 ignores the prefix |
| ed-reassigned-on-ez80 | 15 | Z80 NEG/RETN/IM mirrors and NOP slots that are eZ80 instructions (MLT, LEA, TST, PEA, LD MB, TSTIO, SLP, STMIX, RSMIX) |
| block-io-flags | 20 | INI/OUTI family: UM0077 changes only Z and N (D15) |
| suffix-not-ld-r-r | 4 | 40/49/52/5B are the .SIS/.LIS/.SIL/.LIL suffixes, not LD r,r |
| halt-pc | 1 | FUSE keeps PC on the HALT opcode |

No FUSE test differs for any other reason; R agrees with FUSE everywhere it is compared.
