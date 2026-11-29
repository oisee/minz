#!/bin/bash
# Run one eZ80 program headless in fab-agon-emulator and report its exit code,
# its stdout and the cycle counts it printed.
#
#   scripts/agon/run.sh FILE [--timeout S] [--mos platform|console8|quark|PATH]
#                       [--gui] [--bare] [--realtime] [--input LINE]... [--keep DIR] [--raw]
#
# Modes
#   default  FILE is an Agon MOS executable. Text-only agon-cli-emulator (fake VDP that
#            prints text to stdout), real MOS firmware (default: Platform MOS 3.0.2).
#            FILE is copied into a fresh SD-card directory as prog.bin and started by
#            typing "prog" at the MOS prompt (the CLI feeds stdin lines to MOS as key
#            presses, one line per second). --input LINE types further lines.
#   --gui    Same executable, but in the graphical fab-agon-emulator with the real VDP
#            firmware (vdp_platform.so) and SDL_VIDEO_DRIVER=dummy (no window). The
#            program is started from autoexec.txt; no keyboard input; VDU text is not
#            visible on stdout, only debug-port output.
#   --bare   FILE is a flat ROM image loaded at $000000 instead of MOS (CLI emulator).
#            The CPU starts in Z80 mode (ADL=0) at reset; the image must switch to ADL
#            itself (e.g. DI / JP.LIL start). No MOS, no RST services, no interrupts
#            unless the image sets them up; only the debug ports.
#
# Debug-port contract (fab-agon-emulator 1.2.6, verified in all three modes):
#   OUT (0x00),A        terminate the emulator; A becomes the process exit code
#   OUT (0x30),A        write byte A to host stdout (immediately, not via the VDP)
#   OUT (0x40),A        set the cycle-counter baseline
#   OUT (0x41..0x4F),A  print "Debug OUT(0x4n): N CPU cycles elapsed since last OUT(0x40)"
# The upper address byte is ignored, so OUT (n),A works in ADL mode.  Cycle readings
# are quantised: the emulator adds elapsed cycles to its total every >=16 cycles.
#
# The CLI emulator also exits (status 0) when its stdin reaches EOF, so this wrapper
# holds stdin open and only trusts a run that wrote port 0.
#
# Exit status: the value written to port 0; 124 = timeout; 125 = the program returned
# to the MOS prompt without writing port 0 (any HL; MOS prints an error text for
# HL != 0, which appears in stdout; default mode only); 126 = setup error.
# Stdout: the program's output (default mode: after the MOS prompt; VDU text and port
# 0x30 bytes interleaved as the emulator prints them - port 0x30 is immediate while VDU
# text goes through the emulated UART at 1,152,000 baud, so their order is NOT kept).
# The emulator's own banner and shutdown lines are removed; --raw prints everything.
# Stderr: one summary line "agon-run: exit=N end=... cycles=a,b,... wall=S".
#
# --realtime  throttle the eZ80 to 18.432 MHz (default: --unlimited-cpu; cycle counts
#             are the same, only wall time and wall-clock events such as VSYNC differ).
#
# The emulator is not vendored. Set AGON_EMU_DIR to the unpacked release directory
# (default: ~/dev/agon-ref/fab-1.2.6/fab-agon-emulator-v1.2.6-macos-arm64).
set -u

emu_dir=${AGON_EMU_DIR:-$HOME/dev/agon-ref/fab-1.2.6/fab-agon-emulator-v1.2.6-macos-arm64}
timeout=20
mos=platform
mode=cli
realtime=0
keep=""
raw=0
bin=""
inputs=()
while [ $# -gt 0 ]; do
  case "$1" in
    --timeout) timeout=$2; shift 2 ;;
    --mos) mos=$2; shift 2 ;;
    --gui) mode=gui; shift ;;
    --bare) mode=bare; shift ;;
    --realtime) realtime=1; shift ;;
    --keep) keep=$2; shift 2 ;;
    --raw) raw=1; shift ;;
    --input) inputs+=("$2"); shift 2 ;;
    -h|--help) sed -n '2,48p' "$0"; exit 0 ;;
    *) if [ -z "$bin" ]; then bin=$1; shift; else echo "agon-run: unexpected argument $1" >&2; exit 126; fi ;;
  esac
done
if [ -z "$bin" ] || [ ! -f "$bin" ]; then echo "agon-run: no such file: ${bin:-<none>}" >&2; exit 126; fi
case "$mode" in
  gui) emu="$emu_dir/fab-agon-emulator" ;;
  *) emu="$emu_dir/agon-cli-emulator" ;;
esac
if [ ! -x "$emu" ]; then echo "agon-run: emulator not found at $emu (set AGON_EMU_DIR)" >&2; exit 126; fi
case "$mos" in
  platform|console8|quark) mos_bin="$emu_dir/firmware/mos_$mos.bin" ;;
  *) mos_bin=$mos ;;
esac
[ "$mode" = bare ] && mos_bin=$bin
if [ ! -f "$mos_bin" ]; then echo "agon-run: MOS firmware not found: $mos_bin" >&2; exit 126; fi

if [ -n "$keep" ]; then
  work=$keep; mkdir -p "$work" || exit 126
else
  work=$(mktemp -d "${TMPDIR:-/tmp}/agon-run.XXXXXX") || exit 126
fi
mkdir -p "$work/sd"
if [ "$mode" != bare ]; then cp "$bin" "$work/sd/prog.bin" || exit 126; fi
[ "$mode" = gui ] && printf 'prog\r\n' > "$work/sd/autoexec.txt"
fifo="$work/stdin.fifo"
out="$work/transcript.txt"
rm -f "$fifo"
mkfifo "$fifo" || exit 126

flags=(--mos "$mos_bin" --sdcard "$work/sd" -z)
[ "$realtime" = 1 ] || flags+=(-u)

t0=$(perl -MTime::HiRes=time -e 'printf "%.3f", time')
if [ "$mode" = gui ]; then
  # The graphical build runs from its own directory (it finds ./firmware/vdp_*.so).
  ( cd "$emu_dir" && SDL_VIDEO_DRIVER=dummy SDL_AUDIO_DRIVER=dummy exec "$emu" "${flags[@]}" ) < "$fifo" > "$out" 2>&1 &
else
  "$emu" "${flags[@]}" < "$fifo" > "$out" 2>&1 &
fi
epid=$!
exec 3> "$fifo"
if [ "$mode" = cli ]; then
  printf 'prog\n' >&3
  for line in ${inputs[@]+"${inputs[@]}"}; do printf '%s\n' "$line" >&3; done
fi
# Poll: emulator exited (port 0), program returned to MOS (a second "/ *" prompt
# appears; default mode only), or timeout.
status=running
while :; do
  if ! kill -0 "$epid" 2>/dev/null; then status=exited; break; fi
  if [ "$mode" = cli ] && [ "$(grep -ao '/ \*' "$out" | wc -l)" -ge 2 ]; then
    sleep 0.2; kill "$epid" 2>/dev/null; status=returned; break
  fi
  now=$(perl -MTime::HiRes=time -e 'printf "%.3f", time')
  if [ "$(echo "$now - $t0 > $timeout" | bc)" = 1 ]; then kill "$epid" 2>/dev/null; status=timeout; break; fi
  sleep 0.05
done
wait "$epid" 2>/dev/null
rc=$?
exec 3>&-
t1=$(perl -MTime::HiRes=time -e 'printf "%.3f", time')
wall=$(echo "$t1 - $t0" | bc)

if grep -aq 'Emulator shutdown triggered by writing' "$out"; then
  status=port0
elif [ "$status" = timeout ]; then
  rc=124
else
  rc=125
fi

cycles=$(grep -ao 'Debug OUT(0x4[1-9a-f]): [0-9]* CPU cycles' "$out" | awk '{print $3}' | paste -sd, -)
if [ "$raw" = 1 ]; then
  cat "$out"
else
  # Default mode: program output = everything after the first MOS prompt "/ *", minus
  # the echo of the typed command (which may lag behind port-0x30 bytes or never
  # appear). All modes: minus the emulator's banner lines, its shutdown notice and
  # anything printed after that notice.
  MODE=$mode perl -0777 -ne '
    if ($ENV{MODE} eq "cli") {
      my $i = index($_, "/ *"); exit 0 if $i < 0;
      $_ = substr($_, $i + 3);
      s/^prog\n//;
    } else {
      s/^Tom.s Fake VDP Version [^\n]*\n//m;
      s/^Video driver: [^\n]*\n//m;
      s/^Error reading [^\n]*hostfs integration disabled[^\n]*\n//m;
    }
    s/Emulator shutdown triggered by writing 0x[0-9a-f]+ IO 0x0\n.*//s;
    s/\/ \*$//;
    print;' "$out"
fi
echo "agon-run: exit=$rc end=$status cycles=${cycles:-none} wall=${wall}s" >&2

if [ -z "$keep" ]; then
  rm -f "$fifo" "$out" "$work/sd/prog.bin" "$work/sd/autoexec.txt"
  rmdir "$work/sd" "$work" 2>/dev/null
else
  rm -f "$fifo"
fi
exit "$rc"
