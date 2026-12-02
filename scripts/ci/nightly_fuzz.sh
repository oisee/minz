#!/usr/bin/env bash
# Nightly extended fuzz: one fuzzer on one target, over a fixed regression
# window (seeds 0..REG_COUNT-1) and a rolling window (ROLL_START..+ROLL_COUNT-1).
#
#   MZ=path/to/mz scripts/ci/nightly_fuzz.sh <fuzzer> <target> [extra fuzzer args...]
#
# fuzzer: diff (fuzz_diff.py direct-call), ptr, nowrap, regargs
# target: z80, ez80 or z80n (ptr and nowrap are ez80-only and ignore it)
#
# Environment: MZ, REPORT_DIR, REG_COUNT, ROLL_START, ROLL_COUNT, JOBS.
# Exit status is non-zero if either window has a finding. Failing seeds are
# printed (and written to $REPORT_DIR/failing-seeds.txt) with the exact command
# that reproduces each window; reproducer sources stay under $REPORT_DIR.
set -uo pipefail
fuzzer=${1:?diff, ptr, nowrap or regargs}
target=${2:?z80, ez80 or z80n}
shift 2
: "${MZ:?}"
report=${REPORT_DIR:-${RUNNER_TEMP:-/tmp}/nightly-fuzz/$fuzzer-$target}
reg_count=${REG_COUNT:-0}
roll_start=${ROLL_START:-0}
roll_count=${ROLL_COUNT:-0}
jobs=${JOBS:-$( (nproc 2>/dev/null || sysctl -n hw.ncpu) )}
mkdir -p "$report"
: > "$report/failing-seeds.txt"
status=0

command_for() { # window name, start, count
  case "$fuzzer" in
    diff)    echo python3 scripts/fuzz_diff.py --mz "$MZ" --seed "$2" --count "$3" -j "$jobs" --no-reduce --fail-on all --mode direct-call --target "$target" --output "$report/$1" "${@:4}" ;;
    ptr)     echo python3 scripts/fuzz_ptr.py --mz "$MZ" --seed "$2" --count "$3" -j "$jobs" --output "$report/$1" "${@:4}" ;;
    nowrap)  echo python3 scripts/fuzz_nowrap.py --mz "$MZ" --seed "$2" --count "$3" -j "$jobs" --output "$report/$1" "${@:4}" ;;
    regargs) echo python3 scripts/fuzz_regargs.py --mz "$MZ" --seed "$2" --count "$3" -j "$jobs" --target "$target" --output "$report/$1" "${@:4}" ;;
    *) echo "unknown fuzzer: $fuzzer" >&2; return 2 ;;
  esac
}

run_window() { # name start count
  local name=$1 start=$2 count=$3 cmd t0 rc
  (( count > 0 )) || return 0
  cmd=$(command_for "$name" "$start" "$count" "${@:4}") || return 2
  echo "::group::$fuzzer/$target $name window: seeds $start..$((start + count - 1))"
  echo "+ $cmd"
  t0=$SECONDS
  $cmd 2>&1 | tee "$report/$name.log"
  rc=${PIPESTATUS[0]}
  echo "$fuzzer/$target $name: exit $rc, $count seeds, $((SECONDS - t0))s wall"
  echo "::endgroup::"
  if (( rc != 0 )); then
    status=1
    # Every fuzzer prints "seed N: <status>..." per finding.
    grep -Eo '^seed [0-9]+' "$report/$name.log" | awk -v w="$name" -v f="$fuzzer" -v t="$target" '{print f"/"t" "w" seed "$2}' >> "$report/failing-seeds.txt"
    echo "::error title=nightly fuzz $fuzzer/$target $name window failed::seeds $start..$((start + count - 1)); reproduce: scripts/ci/nightly_fuzz.sh $fuzzer $target with REG_COUNT/ROLL_START/ROLL_COUNT, or: $cmd"
  fi
}

extra=("$@")
run_window regression 0 "$reg_count" ${extra[@]+"${extra[@]}"}
run_window rolling "$roll_start" "$roll_count" ${extra[@]+"${extra[@]}"}

if [[ -s "$report/failing-seeds.txt" ]]; then
  echo "Failing seeds:"
  cat "$report/failing-seeds.txt"
fi
exit "$status"
