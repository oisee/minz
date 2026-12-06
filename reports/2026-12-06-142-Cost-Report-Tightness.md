# Cost report: soundness fuzzing and tightness

Date: 2026-12-06. Branch `test/emit-costs-fuzz`, on top of `feat/emit-costs`
(1d9020c5b, `mz --emit-costs`, [ADR 0057](../docs/adr/0057-sound-function-cost-bounds.md),
[Cost report](../docs/Cost_Report.md)). Informational: the analysis was not
changed or tuned for this report.

## What is measured

The report bounds the T-states of one call of each function, from its first
instruction through its `RET` (or the end of a function it tail-calls), CPU
only, interrupts off. The measurements below use exactly that span: a frame
opens when a `CALL` or taken `CALL cc` lands on a reported function's entry and
closes when SP rises above the pushed return address
(`pipeline.CallTracker`, `minzc/pkg/pipeline/cost_measure.go`). A frame that
closes on anything other than a `RET` variant is counted as irregular and not
compared; there were none. Functions entered by a jump or fall-through (tail
calls) are measured only as part of their caller.

A call is a soundness bug if its measured T is below the reported `min`, or
above `max` for a bounded function.

## Fuzzed soundness check

`scripts/fuzz_diff.py --check-costs` (new, opt-in): for each seed whose
differential check passes, it runs `mz FILE --asserts-force z80 -o F.a80
--emit-costs F.json`, then `cmd/costcheck`, which recompiles the seed as mz does
and stops with an error unless its `.a80` and JSON are byte-identical to mz's.
The helper then calls the asserted function with the assertion's arguments
and 8 random argument sets (bootstrap and argument locations as a Z80
assertion), and checks every measured call of every reported function.
`mz` and `costcheck` built from this branch.

| Corpus | Seeds | Calls measured | Functions bounded (all / called) | Violations | max / observed max (called, bounded): median, p90, p99, worst |
|---|---|---:|---|---:|---|
| direct-call | 0–2999 | 41402 | 8350/12045 (69%) / 1081/3872 (28%) | **0** | 1.000, 1.003, 1.314, 2.047 |
| direct-call `--signed` | 0–999 | 19582 | 4324/5284 (82%) / 1265/2225 (57%) | **0** | 1.000, 1.033, 1.293, 1.500 |
| direct-call `--byte-shifts` | 0–999 | 9000 | 2000/2000 (100%) / 1000/1000 (100%) | **0** | 1.001, 1.115, 1.855, 3.023 |
| direct-call `--target z80n` | 0–499 | 6644 | 1359/1975 (69%) / 165/632 (26%) | **0** | 1.000, 1.000, 1.184, 2.047 |

All 5500 programs passed the differential check and the cost check; no
irregular frames, no skipped calls, no product mismatch between `mz` and the
helper. No violation was found, so there is no reproducer and no fix in this
change. The observed maximum is over at most 9 argument sets per program, so
the ratio column says more about the inputs tried than about the bound; a
ratio of 1.000 means some call hit the maximum exactly.

"Called" counts functions entered by `CALL` in these runs (mostly the fuzz
entry; small helpers are usually inlined). Unbounded functions are still
checked against `min`.

Reasons for unbounded functions (first reason per function):

| Corpus | Reason | Functions |
|---|---|---:|
| direct-call | `loop at .div16_N: trip count not proved` (inline 16-bit division loop) | 2959 |
| direct-call | `call F: no bound` | 519 |
| direct-call | `loop at .fuzz_entry_loop_headN: trip count not proved` (constant-bound `while` loops without a fact, e.g. a loop whose body called a helper before inlining) | 217 |
| signed | `loop at .div8_N` / `.div16_N` (inline division) | 579 |
| signed | `loop at .fuzz_entry_m16_N_lp` (inline 16-bit multiply) | 381 |
| byte-shifts | none | 0 |

### CI

The `fuzz-direct` job now passes `--check-costs --cost-seeds 200`: the first 200
seeds of its window are checked, PR and nightly. The check costs about 0.4 s
of CPU per checked seed here (two processes), about 20 s on four cores.
`build.sh` builds the helper as `candidate-costcheck`; the workflow uploads it
with the compilers. See `scripts/ci/TESTING.md`.

## Tightness on the C benchmark workloads

`research/c89-benchmark/measure.go -cost-out FILE` (new, MinZ only) writes the
cost report of the measured product with the T-states observed per function
over the benchmark's own workload: `execute()` (entered with a synthetic return
address) and every `CALL` to a reported function. 12 main cases, 6 held-out
cases and 7 Nanz cases, default and size profiles; every run passed its
result checks.

Summary over all 86 function rows:

- 38 bounded, 48 unbounded.
- For the 30 bounded rows that were called, `max / observed max` is 1.000 in
  every case (median 1.000, worst 1.000): each bound was reached by some
  workload call. `min` equals the observed minimum in all 78 called rows,
  bounded or not.
- No observed call fell outside its bounds.
- First reasons for the 48 unbounded rows: `loop at L: trip count not proved`
  26 (loops over a run-time count `n`, the GCD loop, the shift-and-add multiply
  in `mul8x8`, a variable shift helper `.shift_size_0` in `fat12_decode -Osize`),
  `call F: no bound` 16 (callers of those), `LDIR at L: repeat count not
  proved` 5, `CPIR at L: repeat count not proved` 1.

Most benchmark kernels loop over a run-time length, so being unbounded there is
the documented stage-1 behaviour, not a defect. The bounded rows are mostly
loop-free or constant-trip code, where the workloads cover both extremes.

| Suite | Case | Profile | Function | Reported min | Reported max | Observed min | Observed max | Calls | max / observed max | First reason (unbounded) |
|---|---|---|---|---:|---:|---:|---:|---:|---:|---|
| main | abs_diff | default | `abs_diff` | 15 | 27 | 15 | 27 | 2048 | 1.000 |  |
| main | abs_diff | default | `execute` | 99 | 111 | 99 | 111 | 2048 | 1.000 |  |
| main | abs_diff | size | `abs_diff` | 15 | 27 | 15 | 27 | 2048 | 1.000 |  |
| main | abs_diff | size | `execute` | 99 | 111 | 99 | 111 | 2048 | 1.000 |  |
| main | bitwise8reg | default | `and8` | 122 | 122 | 122 | 122 | 2048 | 1.000 |  |
| main | bitwise8reg | default | `or8` | 122 | 122 | 122 | 122 | 2048 | 1.000 |  |
| main | bitwise8reg | default | `execute` | 316 | 316 | 316 | 316 | 2048 | 1.000 |  |
| main | bitwise8reg | size | `and8` | 122 | 122 | 122 | 122 | 2048 | 1.000 |  |
| main | bitwise8reg | size | `or8` | 122 | 122 | 122 | 122 | 2048 | 1.000 |  |
| main | bitwise8reg | size | `execute` | 316 | 316 | 316 | 316 | 2048 | 1.000 |  |
| main | copy_bytes | default | `copy_bytes` | 26 | – | 26 | 1369 | 130 | – | `LDIR at copy_bytes+5: repeat count not proved` |
| main | copy_bytes | default | `execute` | 130 | – | 130 | 1473 | 130 | – | `call copy_bytes: no bound` |
| main | copy_bytes | size | `copy_bytes` | 26 | – | 26 | 1369 | 130 | – | `LDIR at copy_bytes+5: repeat count not proved` |
| main | copy_bytes | size | `execute` | 130 | – | 130 | 1473 | 130 | – | `call copy_bytes: no bound` |
| main | crc8 | default | `execute` | 120 | – | 120 | 47307 | 1280 | – | `loop at .execute_loop_body2: trip count not proved` |
| main | crc8 | size | `execute` | 96 | – | 96 | 87073 | 1280 | – | `loop at .execute_loop_head1: trip count not proved` |
| main | fat12_decode | default | `fat12_decode` | 119 | 163 | 119 | 163 | 64 | 1.000 |  |
| main | fat12_decode | default | `execute` | 196 | 240 | 196 | 240 | 64 | 1.000 |  |
| main | fat12_decode | size | `fat12_decode` | 119 | – | 119 | 217 | 64 | – | `loop at .shift_size_0: trip count not proved` |
| main | fat12_decode | size | `execute` | 196 | – | 196 | 294 | 64 | – | `call fat12_decode: no bound` |
| main | gcd | default | `gcd` | 25 | – | 25 | 15553 | 2048 | – | `loop at .gcd_if_join4: trip count not proved` |
| main | gcd | default | `execute` | 113 | – | 113 | 15641 | 2048 | – | `call gcd: no bound` |
| main | gcd | size | `gcd` | 25 | – | 25 | 15553 | 2048 | – | `loop at .gcd_if_join4: trip count not proved` |
| main | gcd | size | `execute` | 113 | – | 113 | 15641 | 2048 | – | `call gcd: no bound` |
| main | memset_fill | default | `execute` | 104 | – | 104 | 5473 | 1280 | – | `LDIR at execute+23: repeat count not proved` |
| main | memset_fill | size | `execute` | 97 | – | 97 | 6730 | 1280 | – | `loop at .byte_fill_scalar_0: trip count not proved` |
| main | mul8x8 | default | `execute` | 89 | – | 89 | 543 | 2048 | – | `loop at .execute_loop_body2: trip count not proved` |
| main | mul8x8 | size | `execute` | 89 | – | 89 | 609 | 2048 | – | `loop at .execute_loop_head1: trip count not proved` |
| main | reverse_loop11 | default | `execute` | 140 | – | 140 | 16450 | 1280 | – | `loop at .execute_loop_body2: trip count not proved` |
| main | reverse_loop11 | size | `execute` | 100 | – | 100 | 25345 | 1280 | – | `loop at .execute_loop_head1: trip count not proved` |
| main | strlen_bytes | default | `execute` | 105 | – | 105 | 5460 | 1280 | – | `CPIR at .byte_scan_0: repeat count not proved` |
| main | strlen_bytes | size | `execute` | 84 | – | 84 | 9009 | 1280 | – | `loop at .byte_scan_scalar_0: trip count not proved` |
| main | struct_roundtrip | default | `make_pair` | 18 | 18 | – | – | 0 | – |  |
| main | struct_roundtrip | default | `consume` | 18 | 18 | – | – | 0 | – |  |
| main | struct_roundtrip | default | `caller` | 83 | 83 | 83 | 83 | 2048 | 1.000 |  |
| main | struct_roundtrip | default | `execute` | 156 | 156 | 156 | 156 | 2048 | 1.000 |  |
| main | struct_roundtrip | size | `make_pair` | 18 | 18 | – | – | 0 | – |  |
| main | struct_roundtrip | size | `consume` | 18 | 18 | – | – | 0 | – |  |
| main | struct_roundtrip | size | `caller` | 83 | 83 | 83 | 83 | 2048 | 1.000 |  |
| main | struct_roundtrip | size | `execute` | 156 | 156 | 156 | 156 | 2048 | 1.000 |  |
| main | sum_array | default | `sum_array` | 40 | – | 40 | 23755 | 512 | – | `loop at .sum_array_loop_head1: trip count not proved` |
| main | sum_array | default | `execute` | 114 | – | 114 | 23829 | 512 | – | `call sum_array: no bound` |
| main | sum_array | size | `sum_array` | 48 | – | 48 | 19428 | 512 | – | `loop at .sum_array_loop_head1: trip count not proved` |
| main | sum_array | size | `execute` | 122 | – | 122 | 19502 | 512 | – | `call sum_array: no bound` |
| heldout | checksum16 | default | `execute` | 102 | – | 102 | 40623 | 1280 | – | `loop at .execute_loop_head1: trip count not proved` |
| heldout | checksum16 | size | `execute` | 94 | – | 94 | 39079 | 1280 | – | `loop at .execute_loop_head1: trip count not proved` |
| heldout | count_less | default | `count_less` | 99 | – | 99 | 13868 | 4608 | – | `loop at .count_less_loop_body2: trip count not proved` |
| heldout | count_less | default | `execute` | 186 | – | 186 | 13955 | 4608 | – | `call count_less: no bound` |
| heldout | count_less | size | `count_less` | 99 | – | 99 | 15144 | 4608 | – | `loop at .count_less_loop_head1: trip count not proved` |
| heldout | count_less | size | `execute` | 186 | – | 186 | 15231 | 4608 | – | `call count_less: no bound` |
| heldout | find_max | default | `execute` | 112 | – | 112 | 15669 | 1280 | – | `loop at .execute_loop_body2: trip count not proved` |
| heldout | find_max | size | `execute` | 128 | – | 128 | 11860 | 1280 | – | `loop at .execute_loop_body2: trip count not proved` |
| heldout | in_interval | default | `in_interval` | 45 | 48 | 45 | 48 | 2048 | 1.000 |  |
| heldout | in_interval | default | `execute` | 129 | 132 | 129 | 132 | 2048 | 1.000 |  |
| heldout | in_interval | size | `in_interval` | 45 | 48 | 45 | 48 | 2048 | 1.000 |  |
| heldout | in_interval | size | `execute` | 129 | 132 | 129 | 132 | 2048 | 1.000 |  |
| heldout | popcount8 | default | `execute` | 72 | – | 72 | 69942 | 1280 | – | `loop at .execute_loop_head1: trip count not proved` |
| heldout | popcount8 | size | `execute` | 84 | – | 84 | 95454 | 1280 | – | `loop at .execute_loop_head1: trip count not proved` |
| nanz | abs_diff | default | `abs_diff` | 15 | 27 | 15 | 27 | 2048 | 1.000 |  |
| nanz | abs_diff | default | `execute` | 99 | 111 | 99 | 111 | 2048 | 1.000 |  |
| nanz | abs_diff | size | `abs_diff` | 15 | 27 | 15 | 27 | 2048 | 1.000 |  |
| nanz | abs_diff | size | `execute` | 99 | 111 | 99 | 111 | 2048 | 1.000 |  |
| nanz | copy_bytes | default | `copy_bytes` | 26 | – | 26 | 1369 | 130 | – | `LDIR at copy_bytes+5: repeat count not proved` |
| nanz | copy_bytes | default | `execute` | 130 | – | 130 | 1473 | 130 | – | `call copy_bytes: no bound` |
| nanz | copy_bytes | size | `copy_bytes` | 26 | – | 26 | 1369 | 130 | – | `LDIR at copy_bytes+5: repeat count not proved` |
| nanz | copy_bytes | size | `execute` | 130 | – | 130 | 1473 | 130 | – | `call copy_bytes: no bound` |
| nanz | fat12_decode | default | `fat12_decode` | 119 | 163 | 119 | 163 | 64 | 1.000 |  |
| nanz | fat12_decode | default | `execute` | 196 | 240 | 196 | 240 | 64 | 1.000 |  |
| nanz | fat12_decode | size | `fat12_decode` | 119 | – | 119 | 217 | 64 | – | `loop at .shift_size_0: trip count not proved` |
| nanz | fat12_decode | size | `execute` | 196 | – | 196 | 294 | 64 | – | `call fat12_decode: no bound` |
| nanz | gcd | default | `gcd` | 25 | – | 25 | 15553 | 2048 | – | `loop at .gcd_if_join4: trip count not proved` |
| nanz | gcd | default | `execute` | 113 | – | 113 | 15641 | 2048 | – | `call gcd: no bound` |
| nanz | gcd | size | `gcd` | 25 | – | 25 | 15553 | 2048 | – | `loop at .gcd_if_join4: trip count not proved` |
| nanz | gcd | size | `execute` | 113 | – | 113 | 15641 | 2048 | – | `call gcd: no bound` |
| nanz | struct_roundtrip | default | `make_pair` | 18 | 18 | – | – | 0 | – |  |
| nanz | struct_roundtrip | default | `consume` | 18 | 18 | – | – | 0 | – |  |
| nanz | struct_roundtrip | default | `caller` | 83 | 83 | 83 | 83 | 2048 | 1.000 |  |
| nanz | struct_roundtrip | default | `execute` | 156 | 156 | 156 | 156 | 2048 | 1.000 |  |
| nanz | struct_roundtrip | size | `make_pair` | 18 | 18 | – | – | 0 | – |  |
| nanz | struct_roundtrip | size | `consume` | 18 | 18 | – | – | 0 | – |  |
| nanz | struct_roundtrip | size | `caller` | 83 | 83 | 83 | 83 | 2048 | 1.000 |  |
| nanz | struct_roundtrip | size | `execute` | 156 | 156 | 156 | 156 | 2048 | 1.000 |  |
| nanz | sum_array | default | `sum_array` | 35 | – | 35 | 13695 | 512 | – | `loop at .sum_array_fe_body1: trip count not proved` |
| nanz | sum_array | default | `execute` | 105 | – | 105 | 13765 | 512 | – | `call sum_array: no bound` |
| nanz | sum_array | size | `sum_array` | 29 | – | 29 | 12397 | 512 | – | `loop at .sum_array_fe_body1: trip count not proved` |
| nanz | sum_array | size | `execute` | 99 | – | 99 | 12467 | 512 | – | `call sum_array: no bound` |


`make_pair` and `consume` in `struct_roundtrip` are inlined into `caller` and
never called.

## Limits

- Outside the `--byte-shifts` corpus the fuzz corpora produce few bounded
  functions with loops. Inline division and multiply loops make most
  arithmetic-heavy fuzz entries unbounded, so their `max` is not exercised.
- Each program gets 9 argument sets. They cannot show that a bound is reached,
  only that it is not exceeded on those inputs.
- The check covers `z80` and `z80n` products of the Nanz fuzz corpora and the
  benchmark workloads. C fuzzing, contention and interrupts are out of scope.

## Reproducing

```sh
cd minzc
go build -o /tmp/mz ./cmd/minzc && go build -o /tmp/costcheck ./cmd/costcheck
python3 ../scripts/fuzz_diff.py --mz /tmp/mz --costcheck /tmp/costcheck --check-costs \
  --mode direct-call --seed 0 --count 3000 -j 8 --no-reduce --output /tmp/fuzz-costs
go build -o /tmp/measure ../research/c89-benchmark/measure.go
/tmp/measure -compiler minz -source ../research/c89-benchmark/cases/gcd.c \
  -out /tmp/gcd -cost-out /tmp/gcd.costs.json
```
