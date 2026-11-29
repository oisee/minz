# CLAUDE.md

This file provides guidance to Claude Code when working with the MinZ compiler repository.

---

## 🚨 CURRENT PRIORITIES

### 1. Register Allocator & Loop Codegen Correctness
**Status (2026-10-20):** The correctness sprint #205–#215 is merged; direct-call fuzz is blocking in CI (#210). On `605c7e8a2` (after #215), the manager recorded 20000/20000 direct-call seeds (0–19999), 4000/4000 signed seeds (0–3999), and 1000/1000 folded seeds. After #209, assert_matrix recorded 0 unexpected control passes, exit 0. These supplied results were not rerun for this documentation update and do not prove arbitrary program correctness.

P20–P22 fixed in #218–#220 (2026-10-21); on `3124c9b81` direct-call 0–19999 = 20000/20000, `--signed` 0–3999 = 4000/4000, assert_matrix controls 0 unexpected passes. G0-5 was resolved in #326 and G0-4/G0-9 in #327 (2026-11), which also fixed assignment to a local that shadows a global (it stored to the global; every frontend). Remaining findings: G0-3/8 plus G0-L1..L4. See the [current handover](docs/project/HANDOVER-2026-10-20-CORRECTNESS-AND-G1.md) for fixes, scope and repro pointers.

**Update (2026-11-25, from merged PR descriptions; not rerun for this update):** silent wrong-code fixes merged since October include flag-held predicates (#307, #313), range proofs and CP/M store analyses that must hold for every definition of a coalesced register (#309, #310; `factorial(7)` returned 1456 instead of 5040), per-block folds whose skipped register has readers in other blocks (#311), bit-store fusion across intervening memory writes (#312), `BIT n,(HL)` through a spilled pointer (#316), and assignment to a local that shadows a global (#327). The per-PR gate those PRs report is direct-call fuzz seeds 0–2999 = 3000/3000 and `--signed` 0–999 = 1000/1000 (e.g. #309, #315, #317) — smaller than the October 20000-seed runs above. G0-10 (named chain callback saw a caller local instead of a global) is also resolved, per the [iteration audit](docs/Nanz_Iteration_Audit.md).

### 2. Iterator Chain Fusion (historical MIR1 status)
The former “11/11 E2E” and enumerate/reduce bug descriptions applied to the retired MIR1 pipeline, not the current Nanz production path. The old B-counter conflict and A-overwrite explanations were refuted by the [G0 iteration audit](docs/Nanz_Iteration_Audit.md) (#205); current legacy findings concern callback linking/ABI and array initialization. The audit records current Nanz semantics and remaining findings.

Scalar `gen`/`yield` with caller-owned pull frames is implemented in G1 (#216). Demand-preserving generator fusion is planned for G2 under [ADR 0050](docs/adr/0050-nanz-generator-fusion.md), with pull fallback; see the [generator design](reports/2026-10-18-nanz-generators-design.md).

### 3. MIR2 Open Bugs
**Status (BUG-001…008; 006 and 008 re-checked 2026-11-25):** 6 fixed, 2 open, none of the eight blocking. See **[docs/Open_Bugs_RCA.md](docs/Open_Bugs_RCA.md)** for full RCA and for BUG-009…014, which this list does not cover (BUG-014, Tetris v2 black screen, is still marked 🔴 open there and was not re-examined). Wrong-code fixes found since October are tracked by PR, not as BUG-nnn (see §1).
- 🟡 **BUG-001** GCD parallel-copy bloat + `$0000` ROM spills (PBQP affinity / spill relocation) — not re-examined
- 🟡 **BUG-007** Spurious adapter LD when caller/callee share PFCCO convention — not re-examined
- ✅ **BUG-008** Arena codegen (`LD IXL, (IX+d)`, self-pointer loss) — fixed 2026-03-16 (`3ffd5b6b9`); the arena example passes on Z80
- ✅ **BUG-006** Zero-size struct globals — label emitted on Z80; on the MIR2 VM the address of such a global is still 0
- ✅ **BUG-002** forEach constant rematerialization — fixed 2026-03-12
- ✅ **BUG-003** `ptr[i]` in while loop — fixed 2026-03-12
- ✅ **BUG-004** Non-zero-lo LUT pipeline ordering — fixed 2026-03-12
- ✅ **BUG-005** `applySubSwapNeg` u16 guard — fixed 2026-03-12

### 4. LIR Backend — RETIRED
**Status:** Retired by PR #85 (2026-10-13), following [ADR 0044](docs/adr/0044-lir-retirement-and-rule-migration.md). LIR experimented with MIR2 bridging, ISLE combining and PBQP-guided WFC allocation. Its pipeline-completion and VM corpus figures were historical experiments, not current production correctness evidence. There is no `--lir` flag or production `feat/lir-backend` path; ADR 0044's earlier CLI compatibility wording predates #85. Useful rules can migrate individually into HIR/MIR after independent checks. Production remains HIR → MIR2 → Z80; VIR is an offline oracle under [ADR 0047](docs/adr/0047-mir-native-candidates-and-offline-vir.md).

### 5. VIR — retired as a backend, kept as an offline oracle
**Status:** ⏸️ **Removed from the compiler on 2026-08-21.** See
[ADR-0043](docs/adr/0043-vir-demoted-to-offline-oracle.md).

The `--vir` flag no longer exists and the pipeline no longer calls the Z3 solver. VIR was the
default until it was measured against the path it replaced:

| Corpus | PBQP (production) | VIR |
|---|---|---|
| `examples/c89`, Z80 asserts on the emulator | **37 pass / 2 fail** | 33 / 6 |
| `examples/abap`, assembles | **28 / 30** | **0 / 30** |

Our own `TestVIR_Assert_GCD` fails — `gcd(12,8)` returns 0 — and nobody saw it because `pkg/vir`
takes ~25 minutes while `go test` gives up at 10. This also matches the April decision recorded in
`reports/2026-04-08-Session-Report-EN.md`: *"Z3 parked as `--vir` flag, PBQP stays production
default."* `DefaultOptions` honoured that; the CLI flag did not.

**What survives.** `pkg/vir` keeps the machine description, the regalloc tables, the GPU mul/div
tables and the peephole rules — all imported by `cmd/mzv`, `cmd/mir2asm` and `cmd/gpu-bench`, none
of which want an SMT solver. The solver itself is now `cmd/vir-oracle`, a research tool that
reports what an optimal allocation *would* be so the precomputed tables have something independent
to be checked against. It needs `z3` on PATH; the compiler needs nothing.

```bash
make vir-oracle
./vir-oracle prog.c            # human-readable comparison against production
./vir-oracle --json prog.nanz  # one record per function
```

It compares **size, not correctness** — it reports `gcd` as two instructions tighter than
production, on the function it miscompiles.

**PFCCO is unaffected.** The per-function calling-convention optimiser is `pkg/mir2/contracts.go`
and runs on the production path; `research/abi-paper/` documents that implementation. The separate
Z3 reimplementation in `pkg/vir/pfcco.go` is Phase 0 of the oracle's own solve and stays there for
now — but its encoding is broken (a bare `(ite …)` at SMT top level; z3 prints `unsupported` and
the bool-return cost term is silently dropped), so the oracle's convention choices should not be
trusted until it is fixed or removed.

> The performance claims previously in this section — "-60% vs SDCC", "645/645 functions (100%)",
> "non-leaf production", "O(1) regalloc for 91% of corpus" — were not supportable. See
> [Report 116](reports/2026-08-21-116-Prior-Art-and-Novelty-Audit.md).

### 6. Rewrite Triad (ISLE + Grace + Datalog)
**Status (2026-10-22):** MIR Grace enabled by default; HIR Grace opt-in (`--hir-grace`); `--no-grace` disables both. Historical convergence: 94.1%. See [Report 097](reports/2026-03-19-097-Rewrite-Triad-Infrastructure.md).
- **Package:** `pkg/rewrite/` — zero imports from hir/mir2/lir, operates on abstract `IRGraph`/`IRGraphMut` interfaces
- **ISLE:** Term rewriting with guards `(if (< ?n 256))` + extern Go callbacks. 542 LOC.
- **Grace:** Graph pattern matching on CFG (Cypher-equivalent). 1255 LOC, 13 tests across 7 Cypher categories.
- **Datalog:** Fact database with wildcard queries. 101 LOC.
- **Pipeline integration:** `DefaultOptions()` enables MIR Grace and leaves HIR Grace opt-in; explicit `Options` can select either pass independently. 5 rules (DSE, CondRetSink, SplitJoinRet, DeadBlockArgElim, FuseAbsDiff) with custom Go actions. 370 LOC runner.
- **Convergence:** 17/17 pass verification (100%), 16/17 byte-identical assembly (94.1%). 89 funcs processed, 63 rewrites applied.
- **Stats:** `GraceStats` tracks per-rule fire counts across module compilation.
- **NOT a Z80 constraint solver:** Grace handles CFG patterns. The WFC constraint work in LIR is historical (§4 above); production uses PFCCO/PBQP and Z80 codegen.

### 7. LSP / DAP / Developer Tooling
**Status:** Not started. Planned after core language stability.

### 9. Parity with SDCC 4.6
**Status (2026-11-25):** On the frozen C benchmark (`research/c89-benchmark`, 26 cases: 12 main, 5 heldout, 9 fusion), MinZ at `9daf7a8ba` against SDCC 4.6.0 (#16555); 220 rows, all PASS. Ratio = geometric mean of MinZ / SDCC over the cases both sides have; below 1 means MinZ needs less. Source: [`reports/c89-benchmark-2026-11-25/geomean.txt`](reports/c89-benchmark-2026-11-25/geomean.txt); per-case tables in [Report 139](reports/2026-11-25-139-SDCC-46-Benchmark.md).

| MinZ side | vs SDCC | cases | T-states | bytes |
|---|---|--:|--:|--:|
| C source, default profile | speed | 26 | 0.629 | 0.981 |
| C source, default profile | size | 26 | 0.598 | 0.983 |
| C source, size profile | size | 26 | 0.659 | 0.926 |
| idiomatic Nanz, default (fusion cases only) | speed | 9 | 0.511 | 1.117 |
| hand-written Z80 (fusion cases only) | speed | 9 | 0.392 | 0.951 |

The 26 cases are a small set chosen by this project; no general superiority is claimed. SDCC is faster than MinZ C default on 5 cases (`checksum16`, `fusion_map_filter_sum`, `fusion_map_store`, `fusion_two_ptr_xor`, `in_interval`; worst 1.635× on `fusion_two_ptr_xor`) and smaller than MinZ C size on 9. Next: those losses, and an independent case set before any broader claim.

---

## 🎓 Quick Start for AI Colleagues

- **[MinZ Crash Course for AI Colleagues](docs/_archive/root-legacy/AI_COLLEAGUES_MINZ_CRASH_COURSE.md)** - Historical training material
- **[GenPlan.md](docs/GenPlan.md)** - Development plan & roadmap
- **[Open Bugs & RCA](docs/Open_Bugs_RCA.md)** - Known issues with root cause analysis

## 🏗️ Architecture References

- **[LIR_Backend_Architecture.md](docs/LIR_Backend_Architecture.md)** - Historical PBQP+WFC+ISLE design; retired by #85
- **[LIR_Backend_Reference.md](docs/LIR_Backend_Reference.md)** - Historical pipeline, DSLs and data structures
- **VIR offline oracle** (`pkg/vir/`) - Research and shared machine data; see §5 in Current Priorities
- **[INTERNAL_ARCHITECTURE.md](minzc/docs/INTERNAL_ARCHITECTURE.md)** - Complete compiler internals
- **[COMPILER_SNAPSHOT.md](docs/_archive/root-legacy/COMPILER_SNAPSHOT.md)** - Historical snapshot; use dated reports for current evidence
- **[149_World_Class_Multi_Level_Optimization_Guide.md](https://github.com/oisee/minz/blob/main-archive/docs/_archive_2025/2025-08-07-149-World_Class_Multi_Level_Optimization_Guide.md)** - Historical optimization strategy
- **[Report 097: Rewrite Triad](reports/2026-03-19-097-Rewrite-Triad-Infrastructure.md)** - ISLE+Grace+Datalog declarative optimization engines (wired in behind `UseGrace`, see §6)
- **[Report 111: GPU Regalloc Table](reports/2026-03-24-111-GPU-Precomputed-Regalloc-Table.md)** - Precomputed register allocation from CUDA brute-force (61 entries, O(1) lookup)
- **[GPU Bruteforce Roadmap](../z80-optimizer/BRUTEFORCE_ROADMAP.md)** - Beyond peephole: constant multiply, division, screen address, sin/cos — all via exhaustive GPU search

## 🎯 Custom Commands

### Core Development
- `/upd` - Update all documentation
- `/release` - Prepare new release
- `/test-all` - Comprehensive test suite
- `/benchmark` - Performance benchmarks
- `/inbox` - Process articles from inbox/ to docs/

### AI Orchestration  
- `/ai-testing-revolution` - Build testing infrastructure
- `/parallel-development` - Execute multiple tasks
- `/performance-verification` - Verify optimization claims

### Fun Commands 🎉
- `/cuteify` - Add emojis and fun
- `/celebrate` - Achievement recognition

## 🛠️ Development Tools & Status (v0.22.0)

### Self-Contained Toolchain
- **MZC** - MinZ Compiler (Go, ~90K LOC)
- **MZA** - Z80 Assembler (table-driven, `[addr]` bracket syntax)
- **MZE** - Z80 Emulator (100% coverage via remogatto/z80)
- **MZX** - ZX Spectrum Emulator (T-state accurate, AY sound, Ebitengine)
- **MZD** - Z80 Disassembler (IDA-like analysis, ABI propagation, register tracking)
- **MZR** - Interactive REPL
- **MZRUN** - Remote runner (DZRP protocol)

---

## 📊 Feature Status Legend

| Tag | Meaning |
|-----|---------|
| ✅ **DONE** | Working in production |
| 🚧 **WIP** | In active development |
| 📋 **TOBE** | Planned for implementation |
| ⏸️ **PARKED** | Deferred, may return later |
| ❌ **REJECTED** | Will NOT be implemented |

---

## ✅ DONE (Working Features)

### Core Language
- Types: `u8`, `u16`, `i8`, `i16`, `bool`, `void`
- Functions: `fun`/`fn` declaration, multiple returns, nested functions
- Control flow: `if`/`else`, `while`, `for i in 0..n`
- `range(lo..hi)` iterates forward (`lo … hi-1`) in every chain stage, like `for i in lo..hi`; `range(n..0)` yields `n-1 … 0` (#306, 2026-11-14)
- `bool` result returned in Z80 flags when every caller only branches on it (`-> bool = F.NZ` in the ABI comment; `--no-flag-return` keeps A) (#314, 2026-11-15)
- Structs: declaration and field access
- Enums: `enum State { IDLE, RUNNING }` with values, `State.IDLE` dot syntax
- Type aliases: `type PlayerID = u8` — structural, zero-cost
- Arrays: declaration, indexing (literals need optimization)
- Global variables: `global` keyword
- Function overloading: multiple signatures
- **Native parser**: Participle-based (pure Go, replaced tree-sitter Feb 2026)

### Advanced Features
- **Ruby interpolation**: `"Hello #{name}!"` ✅
- **UFCS**: `obj.method()` via zero-cost interfaces ✅
- **Lambdas**: zero-cost non-capturing and capturing lambdas ✅; open defect: a capturing iterator callback with an early return (G0-8, see the [iteration audit](docs/Nanz_Iteration_Audit.md)).
- **Nested `forEach` with captured updates**: a `range(..).forEach` lambda inside an outer loop that assigns a captured variable keeps its updates (#305, 2026-11-15) ✅
- **Chain methods `skip`, `take`, `zip`, `count`, `sum`** on memory and range chains, with `map`/`filter`/`forEach`/`mapInPlace`/`fold`; unsupported chain shapes are compile errors with a source line (G0-5) (#326, 2026-11-24) ✅. Not done: local arrays do not supply a missing count (see #326).
- **TRUE SMC**: Self-modifying code optimization ✅
- **CTIE**: Compile-Time Interface Execution (trait monomorphization) ✅
- **@extern FFI**: Call external ROM/BIOS functions ✅
- **RST optimization**: Auto-convert to RST instructions ✅
- **Operator overloading**: Custom operators for types ✅

### Metafunctions
- `@define("template", args)` - Text substitution ✅
- `@print` - Optimized string output ✅
- `@if/@elif/@else` - Conditional compilation ✅
- `@error` - Error propagation with CY flag ✅

### Tooling
- Error messages with file:line:col format ✅
- Multi-backend: Z80 (production), C (partial), i8080/M68k (untested), 6502/GB/WASM/LLVM/Crystal (stubs/broken) ✅
- 100% Z80 instruction coverage in emulator ✅
- **Compilation provenance tracing**: per-function ASM annotations (backend, passes, splits, fallbacks) + module summary + label audit ✅

---

## 🚧 WIP (In Development)

- **Generator fusion (G2)**: planned demand-preserving fusion with pull fallback; scalar G1 is merged (#216). See the [iteration audit](docs/Nanz_Iteration_Audit.md) for existing chain semantics and findings.
- **Pattern matching**: Syntax parses, codegen partial
- **@minz[[[...]]]**: Limited compile-time execution
- **MIR VM**: Arrays/structs working (mirvm package, MZV runner works)
- **Array literal optimization**: IR skeleton exists, codegen not yet
- **Rewrite Triad**: ISLE+Grace+Datalog in `pkg/rewrite/` — wired into pipeline (`UseGrace: true`), 94.1% convergence with Go originals on Nanz corpus. 63 rewrites across 89 functions. See §6, [Report 097](reports/2026-03-19-097-Rewrite-Triad-Infrastructure.md)
- **MZR REPL**: ❌ Broken — `compileModule()` returns empty module, `:run` unimplemented

---

## 📋 TOBE (Planned)

- **DAP debugger** - Step-through debugging (native, beyond DeZog)
- **MZR REPL** - Fix compilation pipeline (semantic analysis not wired)
- **WASM playground** - Online demo
- **Generator follow-ups** - G2 fusion, G3 streaming workload, G4 bounded queue/ISR adapter. Scalar `gen`/`yield` is done (G1, #216).

---

## ⏸️ PARKED (Deferred)

- **Generics `<T>`** - Use function overloading instead
- **Option/Result types** - Use `@error` pattern instead
- **`?` operator** - Use explicit error checking

---

## ❌ REJECTED (Won't Implement)

- **C++ style templates** - Too complex for Z80 target
- **Multiple inheritance** - Use interfaces instead
- **Garbage collection** - Manual memory for retro targets
- **Exceptions** - Use `@error` with CY flag instead
- **Runtime reflection** - No runtime overhead allowed
- **Dynamic dispatch vtables** - Zero-cost interfaces only

## 🎯 Metafunction Design Decisions

**CRITICAL:** These are settled design decisions - do not confuse them!

- **@minz[[[...]]]** - Immediate compile-time execution
  - Takes NO ARGUMENTS (not a template!)
  - Uses @emit() to generate code line by line
  - Example: `@minz[[[ @emit("fun foo() -> void {}") ]]]`

- **@define("template", args...)** - Preprocessor macro substitution
  - Processed BEFORE parsing (pure text replacement)
  - Uses {0}, {1} placeholders for arguments
  - Example: `@define("fun {0}() -> {1}", "getName", "str")`
  - Status: ✅ FULLY IMPLEMENTED AND WORKING!

- **@lua[[[...]]]** - Lua compile-time execution
  - Full Lua scripting for complex metaprogramming
  - Has emit() function for code generation

The former `docs/Metafunction_Design_Decisions.md` was renamed in the docs migration (1ce0edaa4) and later dropped; see [ADR 0023](docs/adr/0023-comptime-metafunctions-via-lanz.md) for the current compile-time metafunction design.

## 🚀 TSMC: Revolutionary Paradigm

**True Self-Modifying Code** - Programs rewrite themselves for optimization:
- **Smart Patching**: Single-byte opcode changes (7-20 T-states vs 44+)
- **Parameter Injection**: Values patched into instruction immediates
- **Behavioral Morphing**: One function, infinite behaviors
- Docs: [ADR 0038 — TSMC spill tiers](docs/adr/0038-tsmc-spill-tiers.md), [TSMC reference plan](docs/technical/TSMC_REFERENCE_IMPLEMENTATION_PLAN.md) (the former `docs/145_TSMC_Complete_Philosophy.md` was renamed in 1ce0edaa4 and later dropped)

### TSMC Tunnels (Register Preservation Across CALLs)

TSMC tunnels save/restore register values across CALL instructions by patching the immediate byte of a subsequent LD instruction:

```z80
; 8-bit: save A across CALL (20T total, SP untouched)
LD (.tsmc_n+1), A      ; 13T — patch the NN byte below
CALL some_function      ; clobbers A
.tsmc_n:
LD A, 0                 ; 7T — 0 was overwritten! Reads saved value as immediate

; 16-bit: save DE across CALL via patching LD DE,NNNN (44T total)
LD A, E / LD (.tsmc+1), A / LD A, D / LD (.tsmc+2), A  ; 34T save
CALL func
.tsmc: LD DE, 0000      ; 10T — both bytes patched

; NOT recursion-safe: nested call overwrites the patched byte!
```

**Spill tier hierarchy (historical: written for the retired VIR Z3 solver; the tiers themselves are Z80 facts):**
- **L0: Primary regs (A-L)** — 0T, 7 slots
- **L1: IXH/IXL/IYH/IYL** — 8T, 4 slots, callee-saved, always safe
- **L2: I register** — 18T, 1 slot, clobbers P/V flag. **UNSAFE in IM 2** (I = interrupt vector table high byte). Safe in IM 0/1 or with DI/EI bracket. CP/M: usually safe. ZX Spectrum IM 2 demos: NEVER touch I.
- **L2b: R register** — 18T, 1 slot, R[7] preserved, R[6:0] auto-increments (recoverable if compiler knows instruction count N between save/restore)
- **L3: TSMC 8-bit tunnel** — 20T, unlimited, safe when no recursion between endpoints
- **L3b: Shadow regs (EXX/EX AF,AF')** — 4T batch swap, 7+7 slots, ALL swap simultaneously
- **L4: PUSH/POP pairs** — 21T, unlimited, always safe, @error needs N×POP cleanup
- **L5: Memory spill** — 26T, unlimited, always safe

**TSMC wins for 8-bit** (20T vs PUSH/POP 21T + saves whole pair). **PUSH/POP wins for 16-bit pairs** (21T vs TSMC 44T). For @error propagation: PUSH/POP + compiler-generated stack cleanup (N×POP on error path) is cheaper than TSMC for pairs.

## 🏆 Zero-Cost Abstractions on Z80

### Zero-Cost Lambda Iterators (v0.10.0, historical MIR1 pipeline — see §2 and the iteration audit for current Nanz status)
```minz
numbers.iter()
    .map(|x| x * 2)
    .filter(|x| x > 5)
    .forEach(|x| print_u8(x));
```
**Revolutionary**: Lambda-to-function transform with DJNZ optimization!

### ✅ Zero-Cost Interfaces
```minz
circle.draw()  // Direct CALL Circle_draw - NO vtables!
```

### ✅ Zero-Overhead Lambdas
```minz
let add = |x: u8, y: u8| => u8 { x + y };
add(5, 3)  // Direct CALL - 100% performance
```

## 📚 GPU-Optimal Arithmetic Library (NEW)

**Status:** Production. Scalar operator overloading + GPU-proven optimal sequences.

### Scalar Operator Overloading
`fun *(a: u8, b: u8) -> u16` — widening multiply fires transparently for scalar types.
Multi-dispatch by (lhsTy, rhsTy): exact type match for scalars, legacy struct match for custom types.
Enables zero-overhead widening/narrowing arithmetic via operator syntax.

### GPU-Precomputed Tables (from z80-optimizer)
| Table | Entries | Source | Used in |
|-------|---------|--------|---------|
| mul8 A×K→A | 254/254 | `mulopt8_clobber.json` | tables in `pkg/vir` (VIR backend retired; production use not re-verified) |
| mul16 HL×K→HL | 254/254 | `mulopt16_complete.json` | tables in `pkg/vir` (VIR backend retired; production use not re-verified) |
| u32 ops (DEHL) | 13 ops | `u32_ops.json` | Loaded, codegen pending |
| divmod8 A÷K | WIP | multiply-and-shift (analytical + GPU verify) | Pending |

### u32 Arithmetic (DEHL convention, verified optimal)
| Op | T-states | Insts | Key insight |
|----|----------|-------|-------------|
| SHL32 | 34T | 4 | ADD HL,HL + EX + ADC HL,HL + EX (proven optimal) |
| SHR32 | 32T | 4 | SRL D / RR E / RR H / RR L (proven optimal) |
| SAR32 | 32T | 4 | SRA D (preserves sign) / RR chain |
| ADD32 | 54T | 6 | POP BC / ADD HL,BC / POP BC / EX / ADC HL,BC / EX |
| SUB32 | 58T | 7 | OR A (clear CY) + SBC HL,BC chain |
| NEG32 | 57T | 12 | XOR A / SUB L / LD A,0 (not XOR! preserves CY) / SBC chain |
| CMP32==0 | 16T | 4 | LD A,D / OR E / OR H / OR L |
| SEXT16→32 | 24T | 5 | RLA + SBC A,A trick (sign → CY → 0xFF/0x00) |
| XOR32 | 100T | 16 | Byte-by-byte (no native 16-bit XOR) |
| ROTR32 | 32-40T | 6 | For SHA-256 rounds (~800T/round, 15ms/block @3.5MHz) |

### widemath.nanz — Arithmetic showcase (31 asserts)
Widening mul (u8×u8→u16), abs, sign, min, max, clamp, sat_add, sat_sub,
abs_diff, pixel_distance, brightness_blend. Both scalar overload + newtype W8 variants.

### mul16 GPU Speedups
| Constant | GPU-optimal | Generic loop | Speedup |
|----------|------------|--------------|---------|
| ×3 | 26T | ~200T | 7.7× |
| ×10 | 48T | ~200T | 4.2× |
| ×100 | 92T | ~200T | 2.2× |

## 📚 Standard Library (v0.15.0+)

MinZ includes a comprehensive stdlib optimized for Z80/retro systems:

| Module | Description |
|--------|-------------|
| `math/fast` | Sin/cos/sqrt lookup tables (256 entries each) |
| `math/random` | LFSR PRNG, noise functions, probability helpers |
| `graphics/screen` | Pixel/line/circle/rectangle (ZX Spectrum optimized) |
| `input/keyboard` | Keyboard matrix reading, debouncing, game helpers |
| `text/string` | strlen, strcmp, strcpy, strcat, trim, etc. |
| `text/format` | Number to string (decimal, hex, binary) |
| `sound/beep` | Beeper SFX (click, buzz, jump, explosion) |
| `time/delay` | Frame timing, delays, animation helpers |
| `mem/copy` | Fast memcpy/memset/memcmp using LDIR |
| `cpm/bdos` | CP/M BDOS system calls |
| `tui/render` | VT100 TUI primitives (cursor, color, input, box drawing) |
| `sql/sqlite` | Z80 SQLite bridge via I/O ports ($41/$43/$45/$47) |

### Usage Example
```minz
import stdlib.graphics.screen;
import stdlib.input.keyboard;
import stdlib.time.delay;

fun main() -> void {
    clear_screen();
    draw_circle(128, 96, 50);

    loop {
        wait_frame();
        let dx = get_key_dx();
        // Move sprite based on input...
    }
}
```

## 📋 Development Commands

### Cross-Session Communication (dedelulu)
Multiple Claude Code sessions can communicate via dedelulu:
```bash
# Discover all active sessions
dedelulu explore

# Send a message to another session
dedelulu send <session_id>:main "your message here"

# Example: send to the main minz repo session
dedelulu send bazyqg2s:main "Hey! VIR solver results for screen_alv.nanz..."
```
Sessions are identified by `session_id:worker_name`. Use `dedelulu explore` to find live sessions.
Messages appear as `[from:main]` in the recipient's conversation. Reply with `dedelulu send`.

Active project sessions:
- `~/dev/minz` — the only MinZ working copy (see note below)
- `~/dev/z80-optimizer` — CUDA superoptimizer (602K rules, GPU regalloc)
- `~/dev/dedelulu` — cross-session messaging tool itself

**One clone only (since 2026-09-17).** `~/dev/minz-abap`, `~/dev/minz-vir` and
`~/dev/minz-parallel` were deleted: all three were clones of this same repository
(`oisee/minz` and `oisee/minz-ts` resolve to one repo) and held no commits that
`master` lacked. Their unversioned content — untracked session notes, the
precomputed `enriched_4v.z80t` table, and 18 stashes as patches — is archived in
`~/dev/minz-clones-archive-2026-09-17/`, which has its own README.

### Releasing
**IMPORTANT:** Before creating a release, ALWAYS check the latest version on GitHub:
```bash
gh release list --repo oisee/minz --limit 3
```
Bump from the latest GitHub version, not from what CLAUDE.md says (it may be stale).

### Build & Test
```bash
# Build everything (mz, mza, mze, mzd, mzx, mzv, mzn, mzlsp, mzrun, mztap, mzr)
cd minzc && make all
make mz            # just the compiler
make help          # list every target

# Compile with optimizations
cd minzc && ./mz program.minz -O --enable-smc

# Corpus check — counts Z80-VALIDATE errors across all examples
cd minzc && go build -o mz ./cmd/minzc && bash ../scripts/validate_corpus.sh

# Go unit tests
cd minzc && make test-all
```
There is no `make build` target and no `./compile_all_examples.sh`; the compiler
binary is `mz`, not `minzc`. Example sweeps live in `scripts/` —
`validate_corpus.sh` is the maintained one.

### Multi-Backend Compilation
```bash
mz program.minz -b z80 -o program.a80       # Z80 (default, production)
mz program.minz -b c -o program.c           # C99 (testing)
mz program.minz -b crystal -o program.cr    # Crystal (testing)
```

### Codegen Debugging with mzd
```bash
# 1. Compile to .a80 (has ABI comments) and binary
mz program.minz -o program.a80
mza program.a80 -o program.bin

# 2. Disassemble with register annotations
mzd --regs program.bin               # shows IN/OUT/CLOBBER per function

# 3. Verify codegen against compiler-declared ABI
mzd --regs --verify-abi program.a80 program.bin
# Output: "ABI verify: 5/5 functions matched, all OK"
# ...or mismatches like:
#   board_set  IN: extra=D (declared=A,C,B detected=A,C,B,D)  ← codegen bug!

# 4. Other useful mzd flags
mzd --cycles program.bin              # T-state counts per instruction
mzd --regs --stats program.com        # full analysis with statistics
mzd -t cpm --regs program.com         # CP/M platform (auto-detect BDOS ABI)
```

**How --verify-abi works:**
- Parses `; fun name(p: type = REG) -> type = REG ; clobbers: REG` from .a80
- Assembles .a80 internally to resolve label→address mapping
- Compares declared IN/OUT/CLOBBER vs detected (provenance-tracked) register usage
- Mismatches = likely codegen bugs (register allocator, calling convention, clobber)

**Provenance tracking** traces values through `EX DE,HL`, `LD r,r'`, and PUSH/POP chains. ABI-aware CALL consumption uses BDOS/ROM profiles to avoid false inputs.

## 📁 Project Structure

```
minz/
├── minzc/              # Go compiler
│   ├── cmd/           # CLI tools (minzc, mza, mze, mzd, mzx, mzrun, ...)
│   ├── pkg/           # Compiler packages
│   │   ├── spectrum/  # MZX ZX Spectrum emulator
│   │   ├── emulator/  # Z80 CPU emulator (FUSE-tested)
│   │   ├── z80asm/    # MZA assembler
│   │   ├── disasm/    # MZD disassembler
│   │   └── ...        # Parser, semantic, IR, codegen, etc.
│   └── tests/         # Test files
├── stdlib/            # Standard library
│   ├── math/         # fast.minz, random.minz
│   ├── graphics/     # screen.minz
│   ├── input/        # keyboard.minz
│   ├── text/         # string.minz, format.minz
│   ├── sound/        # beep.minz
│   ├── time/         # delay.minz
│   ├── mem/          # copy.minz
│   ├── cpm/          # bdos.minz (CP/M BDOS API)
│   └── agon/         # mos.minz, vdp.minz (Agon Light 2)
├── examples/          # MinZ programs
├── docs/             # Technical documentation (by topic)
├── reports/          # Progress reports (date-numbered)
└── releases/         # Release packages
```

## 🎯 Design Philosophy

### Ruby-Style Developer Happiness
```minz
// Flexible function declaration
fn add(a: u8, b: u8) -> u8 { ... }    // or 'fun'
fun subtract(a: u8, b: u8) -> u8 { ... }

// Clear global variables
global counter: u8 = 0;

// Function overloading
print(42);     // No more print_u8!
print("Hi");   // Just print!
```

### Memory Access via Pointers
```nanz
// ^ = pointer type (in declarations), postfix deref (in expressions)
let p: ^u8 = 0x4000        // p points to address 0x4000
let val: u8 = p^            // READ: p^ → LD A,(HL) on Z80
p^ = val xor 0xFF           // WRITE: p^ = ... → LD (HL),A on Z80
p^ = p^ xor 0xFF            // READ-MODIFY-WRITE: LD A,(HL); XOR 0xFF; LD (HL),A

// Pointer arithmetic: byte pointees (^u8/^i8/^bool/ptr) keep p + n = n bytes
let next: ^u8 = p + 1       // next byte
let screen: ^u8 = 0x5800 + y * 32 + x   // ZX attribute address

// Wider pointees (^u16, ^i16, structs, pointers, ...): bare p + n / n + p / p - n
// is a compile error (ADR 0055). Name the unit instead — inline, zero cost:
let w: ^u16 = &table[0]
let w1 = w.next()           // one element on (+2 bytes); w.prev() = one back
let w3 = w.step(3)          // 3 elements (n may be signed); w.step(i)^ == w[i]
let wb = w.bytes(1)         // 1 byte on, still ^u16
// q - p (pointer difference) is unchanged and counts bytes. C keeps C rules.

// IMPORTANT: ^ in expressions = deref, NOT XOR!
// Use `xor` keyword for bitwise XOR:  a xor b
// Use `&` for AND, `|` for OR
```

### Target Architecture
One backend, multiple targets:
```bash
mz program.minz -b z80 --target=spectrum  # ZX Spectrum
mz program.minz -b z80 --target=cpm       # CP/M
mz program.minz -b z80 --target=agon      # Agon Light 2 (eZ80)
```

### Agon Light 2 Support (NEW)
Native eZ80 support with MOS/VDP APIs:
```minz
import stdlib.agon.mos;
import stdlib.agon.vdp;

fun main() {
    set_mode(MODE_320x240x64);
    fill_circle(160, 120, 50);
    mos_puts("Hello Agon!");
}
```

### 8. Self-Hosting Pipeline (Nanz compiles Nanz)
**Status:** 🚧 Stage 1+2 complete, Stage 3-4 in progress.
- **Stage 1**: .nanz → tokenizer → parser → .lanz ✅ (480 LOC Nanz, MZV)
- **Stage 2**: .lanz → S-expr parser → AST tree ✅ (262 LOC Nanz, MZV)
- **Stage 3**: AST → .mir2 → regalloc via enriched tables 🔧 (Go helper)
- **Stage 4**: assignment → peephole → .a80 🔧 (Go helper)
- **Stage 5**: .a80 → mza → .com ✅ (existing)
- Proven: `fun add(a: u8, b: u8) -> u8 { return a + b }` → `ADD A, C / RET`
- Interned strings (Pascal-style, pointer equality for keywords)
- Three arenas: strings (0x9000), AST (0x8000), tokens (0xB000)
- See [Self-Hosting Pipeline Report](reports/2026-03-29-Self-Hosting-Pipeline.md)

---

## 📊 Current Metrics (snapshot 2026-11-25)

Every row names its date and source. Fuzz/assert rows are bounded measurements reported by the named PR or handover, not rerun for this update. Rows marked "historical, not re-measured" are kept from earlier tables; where no file supporting them was found, the source column says so. None of them is current acceptance evidence.

| Metric | Value | Date | Source |
|--------|-------|------|--------|
| SDCC 4.6 parity, C default | **0.629** T / 0.981 bytes vs SDCC speed; 0.598 T / 0.983 bytes vs SDCC size; 26 cases on `9daf7a8ba` (geometric mean of MinZ/SDCC; below 1 = MinZ needs less) | 2026-11-25 | [`reports/c89-benchmark-2026-11-25/geomean.txt`](reports/c89-benchmark-2026-11-25/geomean.txt), keys `('minz','default','speed')`, `('minz','default','size')`; [Report 139](reports/2026-11-25-139-SDCC-46-Benchmark.md) |
| SDCC 4.6 parity, C size profile | 0.659 T / **0.926** bytes vs SDCC size, 26 cases | 2026-11-25 | same file, key `('minz','size','size')` |
| SDCC 4.6 parity, idiomatic Nanz | 0.511 T / 1.117 bytes vs SDCC speed, 9 fusion cases only | 2026-11-25 | same file, key `('nanz-idiom','default','speed')` |
| SDCC 4.6 parity, hand-written Z80 | 0.392 T / 0.951 bytes vs SDCC speed, 9 fusion cases only | 2026-11-25 | same file, key `('hand','asm','speed')` |
| SDCC 4.6, cases where SDCC is better | faster than MinZ C default on 5 of 26; smaller than MinZ C size on 9 of 26 | 2026-11-25 | [`reports/c89-benchmark-2026-11-25/tables.md`](reports/c89-benchmark-2026-11-25/tables.md), section `sdcc-wins` |
| Direct-call fuzz, per-PR gate | 3000/3000 seeds 0–2999; `--signed` 1000/1000 seeds 0–999 | 2026-11-16 | PR descriptions of #315 and #317 (also #309, #314) |
| Direct-call fuzz | **20000/20000**, seeds 0–19999 on `605c7e8a2` (manager result; #215 baseline) | 2026-10-20 | [handover](docs/project/HANDOVER-2026-10-20-CORRECTNESS-AND-G1.md) |
| Signed direct-call fuzz | **4000/4000**, seeds 0–3999, `--signed`, same baseline | 2026-10-20 | same handover |
| Folded fuzz | **1000/1000**, same baseline; mostly constant-folded, not parameterized Z80 coverage | 2026-10-20 | same handover |
| Assert matrix | **0 unexpected control passes; exit 0**, manager result after #209 | 2026-10-20 | same handover |
| Nanz examples | **35/35** | 2026-03-24 (historical, not re-measured) | [Report #110](reports/2026-03-24-110-Reliability-Sprint-35-of-35.md) |
| Core examples | 71/73 (97%) | 2026-03-04 (historical, not re-measured) | [Report 025](reports/2026-03-04-025-Honest_Assessment_Code_Verified.md) |
| All examples | 131/173 (75%) — failures in agon, cpm, feature_tests, zvdb, zx_demos | 2026-03-04 (historical, not re-measured) | [Report 025](reports/2026-03-04-025-Honest_Assessment_Code_Verified.md) |
| Stdlib modules | 12 documented (real), ~35-40 of 55 files compile | historical, not re-measured | no supporting file found |
| Z80 emulator coverage | 100% (1335/1335 FUSE) | 2026-03-09 (historical, not re-measured) | [Report 043](reports/2026-03-09-043-E2E_Overview_Architecture_And_Roadmap.md) |
| Peephole patterns | 67 (asm) + MIR passes + 500 GPU-proven peephole rules | historical, not re-measured | no supporting file found |
| GPU mul tables | 254 mul8 (A×K→A) + 254 mul16 (HL×K→HL) + 13 u32 ops | historical, not re-measured | tables in `pkg/vir`; production use not re-verified (see GPU section) |
| Scalar op overload | `fun *(a: u8, b: u8) -> u16` — widening arithmetic via operator syntax | historical, not re-measured | feature description, see GPU-Optimal Arithmetic section |
| Production backends | 1 (Z80) + 1 partial (C) + 1 QBE (correctness oracle) + 8 experimental | historical, not re-measured | no supporting file found |
| LIR backend | Retired by #85 / ADR 0044; no current production corpus metric | 2026-10-13 | PR #85, [ADR 0044](docs/adr/0044-lir-retirement-and-rule-migration.md) |
| VIR offline oracle | No current correctness/performance metric; earlier corpus/speed claims retracted (§5) | 2026-08-21 | [ADR 0043](docs/adr/0043-vir-demoted-to-offline-oracle.md) |
| MIR backend tests | 9/11 pass, 2 known bugs | historical, not re-measured | none: the earlier "(ADR-0006)" reference points at `docs/adr/0006-ez80-adl-address-widening.md`, which is about eZ80 address widening |
| Frontends | 8 (Nanz, C89, PL/M, Lanz, Lizp, Pascal, ABAP, **Frill**) — all route through HIR→MIR2→Z80 | 2026-03-28 (historical, not re-measured) | [Eight Languages, One Binary](docs/Eight_Languages_One_Binary.md) |
| Frill (.frl) | ML-style functional: 38 features — let, if/then/else, pipe \|>, compose >>, match+guards, ADT, lambda, currying, tuples, type classes, QTT linearity (!/~), while, for, mutation, peek/poke, property testing. 1000+ compile-time checks. See [Frill Guide](docs/Frill_Language_Guide.md) | 2026-03-23 (historical, not re-measured) | [session report](reports/2026-03-23-session-frill-ez80-z3.md) (38 features); "1000+ checks": no supporting file found |

> **Note on C frontend:** C17 conformant (freestanding) + C23 extensions. First Z80 compiler
> with C11/C17. Use for benchmarking against SDCC. Recommend **Nanz** as primary language.
>
> **C test asserts:** Always add DUAL asserts for new C test programs:
> ```c
> // assert func(args) == expected via mir2
> // assert func(args) == expected via z80
> ```
> `via mir2` = MIR2 VM (fast, u16 arithmetic). `via z80` = full Z80 compile+emulate.
> Exceptions: pointer tests → z80 only. u8 overflow → z80 only (mir2 does u16).
> Test files: `examples/c89/` (legacy C89) and `examples/c/` (C99+, new tests go here).

| Metric | Value | Date | Source |
|--------|-------|------|--------|
| C89 corpus | 350/350 asserts, 38 files in `examples/c89/` (MIR2) | historical, not re-measured | no supporting file found |
| C99+ corpus | 174/174 asserts, 13 files in `examples/c/` (MIR2) — C99/C11/C23 | historical, not re-measured | no supporting file found |
| C total | **524/524** asserts across 51 test files | historical, not re-measured | no supporting file found; [Report 119](reports/2026-08-21-119-Language-and-Codegen-Audit.md) (2026-08-21) notes that ~96% of these asserts run `via mir2`, so it is a MIR2-VM figure, not a Z80 one |
| C conformance | **C17** (freestanding) + C23 extensions (#embed, nullptr, bool) | historical, not re-measured | contradicted: the [C standards audit](reports/2026-10-16-c-standards-objc-audit.md) (2026-10-16) lists full C17/C23 conformance among claims to drop |
| ABAP examples | 8 programs (hello, fibonacci, fizzbuzz, guessing, bubblesort, forms, oop, sysinfo) | historical, not re-measured | no supporting file found |
| E2E Z80 tests | 24 (fibonacci, flag-return, div8, div16, mod8, divmod-combined + 6502) | historical, not re-measured | no supporting file found |
| Parser | Participle (native Go, zero deps) | historical, not re-measured | — |
| Toolchain binaries | 10 working (mz, mza, mze, mzx, mzd, mzn, mzlsp, mzrun, mztap, mzv) + vir-oracle (offline) + mzv1 (MIR1) + mzr (broken) | historical, not re-measured | `minzc/Makefile` target `all` (working status not re-checked) |
| Go test packages | Not measured in this update; prior package count removed | — | — |

---

## 🔧 Toolchain Component Status

| Tool | Status | Description |
|------|--------|-------------|
| **MZC** | ✅ DONE | MinZ Compiler (Go) |
| **MZA** | ✅ DONE | Z80 Assembler (table-driven encoder) |
| **MZE** | ✅ DONE | Z80 Emulator (1335/1335 FUSE tests) |
| **MZX** | ✅ DONE | ZX Spectrum emulator (T-state accurate, Ebitengine) |
| **MZD** | ✅ DONE | Z80 Disassembler (IDA-like analysis, `--regs` IN/OUT/CLOBBER, `--verify-abi`) |
| **MZN** | ✅ DONE | Native compiler — Nanz → C99/QBE → AMD64 (`--emit-c`, `--emit-qbe`, `--disasm`) |
| **MZLSP** | ✅ DONE | Language Server Protocol (diagnostics, hover, goto-def, completion) |
| **MZRUN** | ✅ DONE | Remote runner (DZRP) |
| **MZTAP** | ✅ DONE | TAP file loader |
| **MZV** | ✅ DONE | MIR2 VM runner with TUI display + ZX font OCR (Tetris verified) |
| **MZV1** | ⏸️ ARCHIVED | MIR1 Virtual Machine runner (superseded by MZV) |
| **MZR** | ❌ BROKEN | Interactive REPL (compileModule returns empty, :run unimplemented) |
| **DAP** | 📋 TOBE | Debug Adapter Protocol (native, beyond DeZog) |

### MZRUN Usage
```bash
# Start ZXSpeculator with DZRP on port 11000, then:
./mzrun program.minz --reset -v
```

## Documentation System

### Two directories, two purposes:

| Directory | Purpose | Naming Convention | Examples |
|-----------|---------|-------------------|----------|
| `reports/` | Progress reports, analysis, status updates | `YYYY-MM-DD-NNN-Topic.md` | `2026-02-23-009-MZX_Phase2_Progress_Report.md` |
| `docs/` | Technical documentation, guides, references | `Topic_Name.md` (or date-prefixed for legacy) | `INTERNAL_ARCHITECTURE.md`, `Metafunction_Design_Decisions.md` |

### Reports (`reports/`)
Date-numbered, chronologically sorted. Tracking progress over time.
- Format: `YYYY-MM-DD-NNN-Topic.md`
- Sequential NNN counter (check `ls reports/ | sort | tail -1` for next number)
- Content: progress reports, analysis results, benchmarks, status snapshots

### Docs (`docs/`)
Topic-organized, canonical reference material. One file per topic.
- Format: `Topic_Name.md` (descriptive, underscored)
- Legacy files keep their date-prefixed names
- Content: architecture guides, design decisions, ADRs, API references

### Workflow for Claude
```
# Writing a progress report:
Write to: reports/YYYY-MM-DD-NNN-Topic.md

# Writing technical documentation:
Write to: docs/Topic_Name.md

# DO NOT use inbox/ — write directly to the correct directory
```

### Finding Documents
```bash
ls reports/ | sort          # Reports chronologically
ls docs/ | sort             # Docs alphabetically
grep -rl "TSMC" docs/      # Find by topic
ls reports/2026-02-*        # All February 2026 reports
```

## 🤖 AI Colleague Consultation

**Purpose**: Leverage AI tools (GPT-4, o4-mini, Claude) as virtual colleagues for architectural decisions, debugging, and design reviews.

### When to Consult
- Major architectural choices (parser strategy, optimization approaches)
- Stuck issues or nonobvious bugs  
- Design trade-offs and brainstorming
- Sanity-checking assumptions before large refactors

### How to Consult Effectively
1. **Provide full context**: Problem statement, what you've tried, relevant code snippets, constraints
2. **End with specific ask**: "Pros/cons of ANTLR vs hand-written parser" vs "Help with parser"
3. **Cross-check multiple models**: Run same question through 2+ AI colleagues for consensus
4. **Include concrete constraints**: Performance targets, maintenance concerns, team skills

### Evaluating AI Advice
- Treat as input for team discussion, not final authority
- Cross-check factual claims against official docs
- Plan small proof-of-concept to validate suggestions  
- When multiple models agree, confidence increases (but still validate)

### Documentation
Keep an **AI Consultation Log** in relevant docs:
- Date, participants (which AI models), original prompt
- Key advice given and follow-up questions
- Outcome and rationale for following/rejecting advice
- Link to related issues/PRs/commits

**Example Success**: August 2024 - Consulted GPT-4 and o4-mini on ANTLR vs hand-written parser for Z80 assembler. Both recommended keeping hand-written parser and fixing encoder issues instead. Decision saved significant development time and led to identifying the real problem.

### Best Practices
- Never merge critical changes solely on AI advice
- Always do code reviews and team discussion for broad-impact decisions
- Create prompt templates for consistent, high-quality consultations
- Review consultation logs in retrospectives to improve question quality

## 🔧 Documentation Style: "Pragmatic Humble Solid"

- ✅ **Transparent**: "Core features work" / "Experimental"  
- 🚧 **Status indicators**: Working/In Progress/Missing
- 📊 **Specific**: "60% of examples compile"
- ⚠️ **Honest warnings**: "Not production ready"

Celebrate real achievements without hype. Ground excitement in facts.

---

*MinZ: Modern programming abstractions with zero-cost performance on vintage Z80 hardware.*
