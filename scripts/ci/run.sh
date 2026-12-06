#!/usr/bin/env bash
set -euo pipefail
: "${CI_BIN:?}"
job=${1:?matrix, judges, sweep, fuzz, fuzz-direct, fuzz-bytes, or fuzz-targeted}
report_dir=${REPORT_DIR:-$CI_BIN/reports/$job}
mkdir -p "$report_dir"
chmod +x "$CI_BIN/candidate-mz" "$CI_BIN/baseline-mz"
[[ -f $CI_BIN/candidate-costcheck ]] && chmod +x "$CI_BIN/candidate-costcheck"
jobs=${JOBS:-$(nproc)}
controls=--no-controls
[[ ${CONTROLS:-false} == true ]] && controls=--controls
start=$SECONDS
# Capture the original judge status even through tee, then publish a summary
# before returning it, including direct-call findings and tool errors.
set +e
case "$job" in
  matrix)
    baseline_root=$(mktemp -d "$CI_BIN/base.XXXXXX")
    trap 'rm -rf "$baseline_root"' EXIT
    tar -xzf "$CI_BIN/base.tar.gz" -C "$baseline_root" || exit $?
    git -C "$baseline_root" init -q || exit $?
    git -C "$baseline_root" add -f . || exit $?
    extra=()
    # Release/nightly audits always use the complete default corpus. Keep the
    # PR smoke restriction out of that path, even when the workflow sets it.
    [[ ${NIGHTLY:-false} != true && -n ${MATRIX_GLOB:-} ]] && extra+=(--glob "$MATRIX_GLOB")
    python3 scripts/assert_matrix.py --root "${MATRIX_ROOT:-.}" --baseline "$CI_BIN/baseline-mz" \
      --candidate "$CI_BIN/candidate-mz" --baseline-root "$baseline_root" \
      "$controls" --runs "${RUNS:-1}" -j "$jobs" --json "$report_dir/matrix.json" "${extra[@]}" 2>&1 | tee "$report_dir/log.txt"
    status=${PIPESTATUS[0]}
    ;;
  judges)
    JUDGE_MZ="$CI_BIN/candidate-mz" python3 scripts/test_judges.py 2>&1 | tee "$report_dir/log.txt"
    status=${PIPESTATUS[0]}
    python3 scripts/test_ci.py 2>&1 | tee -a "$report_dir/log.txt"
    ci_status=${PIPESTATUS[0]}
    (( ci_status > status )) && status=$ci_status
    if [[ ${CONTROLS:-false} == true ]]; then
      python3 scripts/test_assert_mutants.py 2>&1 | tee -a "$report_dir/log.txt"
      mutant_status=${PIPESTATUS[0]}
      (( mutant_status > status )) && status=$mutant_status
    fi
    ;;
  sweep)
    python3 scripts/compile_sweep.py --baseline "$CI_BIN/baseline-mz" \
      --candidate "$CI_BIN/candidate-mz" -j "$jobs" --json "$report_dir/sweep.json" 2>&1 | tee "$report_dir/log.txt"
    status=${PIPESTATUS[0]}
    ;;
  fuzz|fuzz-direct|fuzz-bytes)
    extra=(--fail-on backend --mode folded)
    [[ ${NIGHTLY:-false} == true ]] && extra=(--fail-on all --mode folded)
    # The first 200 direct-call seeds also check every measured call against
    # the bounds of mz --emit-costs (fuzz_diff.py --check-costs, cmd/costcheck).
    [[ $job == fuzz-direct ]] && extra=(--fail-on all --mode direct-call --check-costs --cost-seeds 200 --costcheck "$CI_BIN/candidate-costcheck")
    # Spilled bytes, constant shifts and bit-accumulate steps: the corpus that
    # exposes the wrong code fixed in #338 and #339, which the default grammar
    # cannot generate.
    [[ $job == fuzz-bytes ]] && extra=(--fail-on all --mode direct-call --byte-shifts)
    python3 scripts/fuzz_diff.py --mz "$CI_BIN/candidate-mz" --seed 0 \
      --count "${FUZZ_COUNT:-3000}" -j "$jobs" --no-reduce \
      --output "$report_dir" "${extra[@]}" 2>&1 | tee "$report_dir/log.txt"
    status=${PIPESTATUS[0]}
    ;;
  fuzz-targeted)
    # Short fixed windows of the register-argument and range-fact fuzzers (z80 and
    # ez80), about 15 s of wall time; the long windows run in nightly-fuzz.yml.
    status=0
    for spec in "regargs z80" "regargs ez80" "nowrap ez80"; do
      set -- $spec
      if [[ $1 == regargs ]]; then
        python3 scripts/fuzz_regargs.py --mz "$CI_BIN/candidate-mz" --seed 0 --count 300 \
          -j "$jobs" --target "$2" --output "$report_dir/$1-$2" 2>&1 | tee -a "$report_dir/log.txt"
      else
        python3 scripts/fuzz_nowrap.py --mz "$CI_BIN/candidate-mz" --seed 0 --count 200 \
          -j "$jobs" --output "$report_dir/$1-$2" 2>&1 | tee -a "$report_dir/log.txt"
      fi
      (( ${PIPESTATUS[0]} != 0 )) && status=1
    done
    ;;
  *) echo "Unknown job: $job" >&2; exit 2 ;;
esac
set -e
printf '\n%s: exit %s, wall %ss, workers %s\n' "$job" "$status" "$((SECONDS-start))" "$jobs" | tee -a "$report_dir/log.txt"
python3 scripts/ci/summary.py "$job" "$status" "$((SECONDS-start))" "$report_dir"
cat "$report_dir/summary.md" >> "${GITHUB_STEP_SUMMARY:-/dev/null}"
exit "$status"
