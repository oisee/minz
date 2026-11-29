#!/bin/bash
# Self-test of the Agon harness: assemble the hand-written ADL probes in
# scripts/agon/probes with OUR assembler (mza, target agon / generic) and run them
# through scripts/agon/run.sh. Needs fab-agon-emulator (see run.sh, AGON_EMU_DIR).
#
#   scripts/agon/selftest.sh [--gui]      (--gui also runs the VDP throughput probe)
#
# Checks:
#   hello   RST.LIL 10h text, returns to MOS with HL=0   -> run.sh exit 125, "HELLO-ADL"
#   cksum   24-bit pointer walk over $05FF00..$06015F     -> exit 0, "012ACC"
#   cycles  per-instruction cycles in external RAM        -> equal to UM0077 within 0.05
#   bare    flat ROM image instead of MOS (--bare)        -> exit 0, "BARE-OK"
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/agon-selftest.XXXXXX") || exit 2
mza="$work/mza"
(cd "$repo/minzc" && go build -o "$mza" ./cmd/mza) || { echo "selftest: cannot build mza"; exit 2; }
fail=0
check() { if [ "$1" = ok ]; then echo "PASS $2"; else echo "FAIL $2: $3"; fail=1; fi; }

"$mza" -t agon -o "$work/hello.bin" "$here/probes/hello.asm" > /dev/null || fail=1
"$mza" -t agon -o "$work/cksum.bin" "$here/probes/cksum.asm" > /dev/null || fail=1
"$mza" -t agon -o "$work/cycles.bin" "$here/probes/cycles.asm" > /dev/null || fail=1
"$mza" -t generic -f bin -o "$work/bare.rom" "$here/probes/bare.asm" > /dev/null || fail=1

out=$("$here/run.sh" "$work/hello.bin" --timeout 10 2> "$work/err"); rc=$?
[ $rc = 125 ] && echo "$out" | grep -q '^HELLO-ADL' && check ok hello || check no hello "rc=$rc out=$out"

out=$("$here/run.sh" "$work/cksum.bin" --timeout 10 2> "$work/err"); rc=$?
[ $rc = 0 ] && [ "$out" = 012ACC ] && check ok cksum || check no cksum "rc=$rc out=$out"

out=$("$here/run.sh" "$work/cycles.bin" --timeout 10 2> "$work/err"); rc=$?
if [ $rc = 0 ]; then
  # name k expected-cycles-per-instance (UM0077 ADL-mode "Cycle" column; push_pop and
  # call_ret are pairs: PUSH 4 + POP 4, CALL 7 + RET 6)
  res=$(echo "$out" | awk '
    BEGIN {
      split("nop 1|ld_a_b 1|ld_a_hl 2|ld_hl_a 2|ld_a_n 2|ld_hl_nn 4|ld_hl_mnn 7|ld_mnn_hl 7|ld_a_mnn 5|ld_a_ix 4|ld_hl_ix_db 6|ld_ix_hl_db 6|ld_hl_mhl_db 5|inc_hl 1|add_hl_de 1|sbc_hl_de 2|ex_de_hl 1|push_pop 8|mlt_de 6|lea_hl_ix 3|jr_taken 3|jp_taken 5|call_ret 13|add_a_hl 2|inc_mhl 4|ld_a_b_sis 4|rlc_b 2", t, "|")
      for (i in t) { split(t[i], p, " "); want[p[1]] = p[2] }
    }
    /k=/ { name = $1; k = substr($2, 3) + 0; c = $(NF - 6) + 0;
           if (name == "djnz_only") base = c; else if (k > 0) { got[name] = c; kk[name] = k } }
    END {
      bad = 0
      for (n in want) {
        if (!(n in got)) { print "missing " n; bad = 1; continue }
        per = (got[n] - base) / (256 * kk[n])
        d = per - want[n]; if (d < 0) d = -d
        if (d > 0.05) { printf "%s %.3f want %d\n", n, per, want[n]; bad = 1 }
      }
      if (!bad) print "ok"
    }')
  [ "$res" = ok ] && check ok cycles || check no cycles "$res"
else
  check no cycles "rc=$rc"
fi

out=$("$here/run.sh" "$work/bare.rom" --bare --timeout 10 2> "$work/err"); rc=$?
[ $rc = 0 ] && echo "$out" | grep -q '^BARE-OK' && check ok bare || check no bare "rc=$rc out=$out"

if [ "${1:-}" = --gui ]; then
  python3 -I "$here/probes/vdp_probe.py" "$work/vdp.asm" 0 8 136 &&
    "$mza" -t agon -o "$work/vdp.bin" "$work/vdp.asm" > /dev/null &&
    "$here/run.sh" "$work/vdp.bin" --gui --realtime --timeout 60
  rc=$?
  [ $rc = 0 ] && check ok vdp-probe || check no vdp-probe "rc=$rc"
fi

rm -f "$work"/*.bin "$work"/*.rom "$work"/*.asm "$work/err" "$mza"
rmdir "$work" 2>/dev/null
exit $fail
