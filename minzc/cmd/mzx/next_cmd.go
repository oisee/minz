package main

// --model next: ZX Spectrum Next subset (pkg/nextzx). Shared by the graphical
// and the headless build; the window (next_window.go) exists only in the
// graphical build, the per-tick logic it runs is in next_live.go.

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/nextzx"
)

// isNextModel reports whether the command line asks for --model next.
func isNextModel(args []string) bool {
	for i, a := range args {
		if a == "--model=next" || a == "-model=next" {
			return true
		}
		if (a == "--model" || a == "-model") && i+1 < len(args) && args[i+1] == "next" {
			return true
		}
	}
	return false
}

type multiFlag []string

func (f *multiFlag) String() string     { return strings.Join(*f, ",") }
func (f *multiFlag) Set(v string) error { *f = append(*f, v); return nil }

const nextUsage = `mzx --model next: ZX Spectrum Next subset, headless or in a window

Window or headless:
  The run is headless when any of --frames, --screenshot, --dump-frames, --every,
  --from, --wav, --psg, --until-halt, --profile, --profile-tag-port, --profile-fbcrc,
  --profile-call, --profile-mark, --profile-events, --profile-summary, --profile-frames, --snap, --snap-dir, --peek, --stats, --trace-unmodelled,
  --nrlog, --nrlog-frames, --keys or --headless is given;
  otherwise the graphical mzx opens a window. mzx-headless (built with -tags mzx_headless) is always headless.
  --headless              run headless (50 frames unless --frames says otherwise)
  --window                open the window even with --frames N, which then quits after
                          N frames (counted from the last restart); any other headless
                          flag is an error with --window, and so is --window in mzx-headless
  --scale N               initial window size: N x 320x256 (default 3); the window is
                          resizable and keeps the aspect with nearest-neighbour scaling
  --no-audio              window without sound (otherwise the TurboSound and beeper mix plays live)
  Window keys: F1 pause/resume, F6 one frame while paused, F5 restart (reloads every
  file through the same loader), F4 held: turbo (8 frames per tick, sound dropped),
  F10 quit (or close the window). The PC keyboard drives the Spectrum key matrix as
  in the other models: letters, digits, Enter, Space, left Shift = CAPS SHIFT, right
  Shift / Ctrl = SYMBOL SHIFT, arrows = CAPS SHIFT+5-8, Backspace = DELETE, US
  punctuation through SYMBOL SHIFT. Arrows, Backspace (DELETE), Esc (EDIT), Tab (EXTEND),
  Caps Lock and unshifted ; , . are the Next's extra keys: they also read in NextRegs
  $B0/$B1, and NextReg $68 bit 4 removes their matrix combination as on the machine. The host mouse over the picture is the Kempston
  mouse (one count per Next pixel, left/right/middle buttons, wheel). The title shows
  frame, CPU speed and PAUSED/TURBO.

Booting the system from a card image (both modes):
  --sdcard IMAGE          boot the system on an SD card image (MBR + FAT16/FAT32): the
                          firmware's choice of ROMs and settings is taken from the card's
                          machines/next/config.ini and menu.ini/menu.def (default entry),
                          then the machine resets into the card's own DivMMC ROM and
                          system, which read the card over SPI (ports $E7/$EB). The boot ROM
                          and firmware screens are not run. The image is opened read-only;
                          the system's writes are kept in memory and dropped at exit
  --sdcard-write          write the system's card writes to IMAGE (use a copy)
  --next-rom FILE         the 64 KB machine ROM from the host instead of the card's
  --divmmc-rom FILE       the 8 KB DivMMC ROM from the host instead of the card's
                          (with both, a card without a readable menu boots the Next personality)
  --keys FRAME:KEY[+KEY...][/HOLD]
                          hold keys from FRAME for HOLD frames (default 5; repeatable;
                          headless): A-Z, 0-9, ENTER, SPACE, CS, SS, and the extra keys UP,
                          DOWN, LEFT, RIGHT, EDIT, BREAK, DELETE, EXTEND, GRAPH, CAPSLOCK,
                          TRUEVIDEO, INVVIDEO, PERIOD, COMMA, QUOTE, SEMICOLON
                          (e.g. --keys 120:SPACE --keys 250:DOWN --keys 300:CS+5/10)
  --type FRAME:TEXT       type TEXT from FRAME (repeatable; headless): one key per character,
                          letters unshifted, capitals with CS, symbols with SS as on the
                          Spectrum keyboard (. is SS+M, / SS+V, - SS+J, " SS+P ...), \n = ENTER,
                          \\ = backslash (e.g. --type '400:.command args\n')
  --type-rate HOLD/GAP    frames each typed key is held and released (default 4/6: a repeated
                          character needs the key up for 5 frames to count twice)

Serial lines (both modes):
  --uart0-cmd "PROG ARGS" start PROG directly (no shell; words split at blanks, '...' and "..."
  --uart1-cmd "PROG ARGS" quote, \ escapes) and connect its stdin and stdout, as raw bytes, to
                          UART 0 (the Wi-Fi module's) or UART 1 (the accelerator connector's,
                          reached while NextReg $A0 routes it): what the emulated program
                          sends arrives on PROG's stdin, PROG's stdout arrives at the UART at
                          the programmed baud rate in emulated time; PROG's stderr goes to
                          mzx's stderr. This gives the emulated program a channel to PROG:
                          only name a program you want it to talk to. The process ends with
                          the run (stdin closed, killed after a second)
  --uart0-baud N          the rate PROG's line runs at (default 0: whatever the Next programs);
  --uart1-baud N          at another rate (more than 5% off) nothing gets through and the
                          Next receives bytes with framing errors
  --uart-wait MS          when the Next has sent bytes and waits for an answer, wait up to MS
                          milliseconds of real time for PROG's output before emulated time goes
                          on (default 2000), so a slow host process does not look absent
  --uart-log FILE         log the bytes on both UARTs: frame, emulated seconds, uart, > (from
                          the Next) or < (to the Next), up to 16 bytes as hex and ASCII per line

Loading (both modes):
  --nex FILE              load a .nex (Layer 2 / ULA / LoRes loading screens, file handle option) and start it
  --dot FILE              start a NextZXOS dot command as the system does: its first 8 KB at $2000
                          in DivMMC RAM (the overlay hides MMU0/1 writes), PC = $2000, HL = the
                          arguments or 0, BC = the command line, IM 1 with interrupts on, the
                          file open after 8 KB (M_GETHANDLE), esxDOS addresses in HL; RST $10/$18
                          call the --rom image (give the 48K ROM), RST $20 continues at HL, and
                          the command's return ends the run (its result is printed)
  --dot-args "TEXT"       the argument string for --dot (default none: HL = 0)
  --snx FILE              load a .snx (a .sna snapshot started in Next mode; 64 KB or more = 128K)
                          and open file handle 0 on it for esxDOS reads
  --run FILE@ADDR         load a binary through the reset MMU and start at ADDR (DI, SP=$BFFE);
                          ADDR is hex, with or without $ or 0x: code.bin@8000 = code.bin@$8000
  --load FILE@ADDR        load a binary through the current MMU (repeatable); ADDR is hex
  --load-page FILE@PAGE   load into consecutive 8 KB pages from PAGE (repeatable; PAGE is
                          decimal, or hex with $ or 0x)
  --rom FILE              16 KB ROM for slots 0-1 (default: none, reads $FF)
  --speed N               start at CPU speed N (0-3 = 3.5/7/14/28 MHz)
  --cpu-wait28            charge one wait state on every CPU memory read cycle at 28 MHz
                          (the earlier model: about 81 % of nominal speed for typical code).
                          Default off: a real Next runs CPU-bound code at 28 MHz at 2x its
                          14 MHz speed (measured, issue 3 board, core 3.3.3)
  --core-version V        what NextRegs $01/$0E read, MAJOR.MINOR.SUB (default 3.02.03, the
                          core the model follows); only the version check sees it
  --video NAME            video timing: vga50 (default, 128K geometry 228x311),
                          vga50-48k (224x312), pentagon (224x320), vga60 (228x264),
                          vga60-48k (224x264), hdmi50 (core 2.x HDMI, 216x312);
                          the window always runs 50 frames per second
  --sd DIR                serve esxDOS file calls (RST $08) from DIR, read-only
  --sd-write              allow the esxDOS calls to create and write files in DIR
  --sd-rate N             charge N bytes/second for esxDOS reads/writes (default 0 = unlimited);
                          esxDOS file reads on a real Next measured 437000-730000 bytes/second
                          depending on block size and card

Headless outputs:
  --frames N              frames to run (50 Hz; default 50)
  --screenshot FILE.png   save the last frame (320x256)
  --dump-frames DIR       save frames as PNG (see --every, --from)
  --wide                  --screenshot and --dump-frames save 640x256: the 80-column tilemap
                          and Layer 2 640x256 at full width, everything else doubled (without
                          it those modes show the left pixel of each pair)
  --every K               with --dump-frames: every K-th frame (default 1)
  --from N                with --dump-frames: first frame to save (default 0)
  --wav FILE.wav          write the mixed TurboSound and beeper output (44.1 kHz stereo)
  --psg PREFIX            write PREFIX_chipN.psg for each AY that was written
  --stats                 print frame count, CPU speed, Layer 2 state, last PC
  --trace-unmodelled      after the run, list the NextRegs and ports the program used that
                          the model ignores (writes, reads, first frame), the UARTs' rate,
                          frame and device when changed, whether hw IM2, ULANext and the beeper were used,
                          LoRes enables, Timex screen mode selections, and the CTC channels' ZC/TO counts
  --until-halt            stop at HALT with interrupts disabled and print the T-states used
                          (at the speed set by --speed or by the program)
  --peek ADDR:LEN         print LEN bytes at ADDR (current mapping) after the run (repeatable)
  --mouse-click N         hold the Kempston mouse's left button during frames N to N+4
                          (repeatable; frames counted from 0)
  --nrlog FILE            write one line per NextReg write the program makes (streamed):
                          "frame line t reg val pc src" with frame from 0, line = the video line
                          $1E/$1F reads, t = 3.5 MHz T from the frame interrupt, reg/val/pc hex,
                          src port ($243B/$253B), nextreg (Z80N NEXTREG), copper (pc = index
                          of the MOVE) or dma (a DMA transfer to $253B; pc of the stalled CPU).
                          Loader writes (--nex and the other loaders) are not logged
  --nrlog-frames FROM-TO  with --nrlog: only writes in frames FROM..TO (inclusive, either
                          end may be left out)

Per-frame profile:
  --profile FILE.jsonl    write one JSON line per frame and a max/mean summary to stderr:
                          {"frame":N,"t_total":T,"t_isr":T,"t_halt":T,"t_main":T,
                           "int_lost":N,"int_late":T,"fbcrc":"8 hex digits","tags":{"TAG":T,...}}
                          T-states at the CPU speed; t_isr+t_halt+t_main = t_total.
                          t_isr: interrupt acknowledge to the RET/RETI/RETN that pops its
                          return address (nested handlers counted once); t_halt: HALT
                          repetitions outside handlers; int_lost: pulses not taken (DI over
                          the pulse, or replaced by the next one); int_late: frame start to
                          the frame interrupt's acknowledge (-1: not taken); fbcrc: CRC-32 of
                          the shown screen; tags: main T per tag (present once a tag is written)
  --profile-tag-port N    tag port (default $CF, not decoded otherwise): the byte written
                          there tags the main-loop T that follows (tag 0 until the first
                          write). N <= $FF matches the low address byte, larger N all 16 bits
  --profile-fbcrc MODE    ula (default): ULA bitmap + attributes of bank 5, or bank 7 when
                          the shadow screen is selected; render: the rendered 320x256 RGBA frame

Call profile and marks (headless; with or without --profile):
  --profile-call NAME=ADDR[@PAGE][:CAP]
                          profile the routine entered at ADDR (hex; repeatable). A call
                          starts when PC reaches ADDR outside an interrupt handler and
                          returns when SP = entry SP + 2 with PC = the word at the entry SP
                          (RET, RET cc, RETI/RETN, POP + JP (HL)). Abandoned: SP rises more
                          than 2 above the entry SP (JP out, LD SP), or the return slot was
                          popped and the routine is entered again at that SP, or the slot
                          was overwritten. Reaching ADDR again at the same SP with the same
                          return address is a loop head, not a new call; a deeper SP nests
                          (recursion). Entries inside handlers are skipped and counted. At
                          most 1024 calls open, else the run stops with an error. @PAGE:
                          only when MMU slot ADDR/$2000 holds that 8 KB page (decimal, or
                          hex with $/0x/#). :CAP samples a value at entry into "val": A B C
                          D E H L BC DE HL IX IY, or (HEX) for the byte at that address
  --profile-mark NAME=ADDR[@PAGE][:CAP]
                          record each pass of PC through ADDR (repeatable; also in handlers)
  --profile-events FILE.jsonl
                          stream the call and mark records as JSON lines while running
                          (buffered, flushed every frame); without it only aggregates are kept
  --profile-frames FROM-TO
                          write only records whose exit frame (calls) or frame (marks) is
                          in FROM..TO (inclusive, either end may be left out); aggregates
                          still cover the whole run
  --profile-summary FILE.json
                          write the aggregates as one JSON document (also printed to stderr):
                          per call count/min/max/sum/mean of t_excl, t_incl, t_self with the
                          frames of the maximum, abandoned/open/skipped/re-entered counts;
                          per mark count, hits in handlers, first and last frame
                          All T: CPU T-states as executed (across speed changes); t_isr =
                          handler T during the call, t_excl = t_incl - t_isr (nested
                          profiled calls not subtracted), t_self = t_excl minus nested
                          profiled calls. With --profile, each frame line gains
                          "calls":{"NAME":{"n":N,"max_excl":T}} (calls returned in the frame).
                          Schemas: docs/MZX_Design.md.

  --snap N                after frame N (counted from 0) write RAM, NextRegs and CPU registers
                          to the --snap-dir directory: ram.bin (224 x 8 KB pages, page p at
                          p*8192), nextregs.bin (256 bytes), state.json (CPU, MMU, ports)
  --snap-dir DIR          snapshot directory (default snap_N)

Modelled: Z80N, 8K MMU, CPU speed + 28 MHz wait state, frame and line
interrupts (pulse or hardware IM2 mode with vectors, daisy chain and the
status registers $C8-$CA), per-scanline rendering (row resolution), copper (cycle timing,
line offset), Layer 2 (256x192x8, 320x256x8, 640x256x4 left pixels) with
scroll, clip and the $123B memory mapping, sprites (128, 4/8-bit patterns,
attribute mirror registers, mirror/rotate, scale, relative sprites, clip,
priority, per-line cycle budget), tilemap (40x32 and 80x32, attributes,
text and 512-tile modes, scroll, clip), layer order $15, blend modes and
stencil, global transparency and fallback colour, all palettes, ULA screen
and ULANext, the Timex screen modes (second display file, hi-colour, hi-res), LoRes (128x96 8-bit and Radastan 4-bit, scroll, palette offset), esxDOS file traps, .nex loading as the official loader does it
(28 MHz, register reset), dot commands and .snx snapshots started as NextZXOS starts them, TurboSound Next (3 x AY at 1.75 MHz), the beeper
(port $FE EAR/MIC writes), the zxnDMA (with the $CC-$CE interrupt break-in), the CTC (4 channels, timer/counter,
chaining, interrupts), machine ID and core version 3.02.03, the key matrix on
port $FE reads, the Kempston mouse, the two UARTs (FIFOs, status, baud rate timing, frame
register, interrupts, NextReg $A0 routing). Not modelled: the EAR input, contention,
ULA+, flash attributes, the Multiface and NMI, the Pentagon/$EFF7 paging modes, sub-row raster effects. With
--sdcard: ROM banking ($7FFD/$1FFD/$DFFD, $8C, $8E), DivMMC (port $E3, automap entry points
$B8-$BB), the SPI SD card (ports $E7/$EB), soft reset ($02). Checked against the Next
documentation and the official FPGA core sources; what they leave open is
marked UNVERIFIED in the pkg/nextzx sources.
`

// nextClickFrames is how long --mouse-click holds the button (100 ms).
const nextClickFrames = 5

// nextConfig is a parsed --model next command line.
type nextConfig struct {
	fs                        *flag.FlagSet
	set                       map[string]bool // flags given explicitly
	nex, runF, rom, video, sd string
	sdcard, nextROM, divROM   string
	sdcardWrite               bool
	keys, types               multiFlag
	typeRate                  string
	uart0Cmd, uart1Cmd        string
	uart0Baud, uart1Baud      int
	uartWait                  int
	uartLog                   string
	dot, dotArgs, snx         string
	coreVersion               string
	loads, pageLoads, peeks   multiFlag
	clicks                    multiFlag
	sdWrite                   bool
	sdRate                    float64
	cpuWait28                 bool
	speed                     int
	frames, every, from, snap int
	shot, dump, wav, psg      string
	stats, untilHalt, unmod   bool
	profile, tagPort, fbcrc   string
	profCalls, profMarks      multiFlag
	profEvents, profSummary   string
	profFrames                string
	nrlog, nrlogFrames        string
	snapDir                   string
	window, headless, noAudio bool
	wide                      bool // the 640x256 output (on in the window; --wide headless)
	scale                     int
}

// nextHeadlessFlags are the flags that ask for a headless run: their output
// or check only exists there. --frames is among them unless --window is given.
var nextHeadlessFlags = []string{"frames", "screenshot", "dump-frames", "every", "from", "wav", "psg",
	"until-halt", "profile", "profile-tag-port", "profile-fbcrc",
	"profile-call", "profile-mark", "profile-events", "profile-summary", "profile-frames", "snap", "snap-dir", "peek", "stats", "trace-unmodelled", "headless", "mouse-click",
	"nrlog", "nrlog-frames", "keys", "type"}

func parseNextArgs(args []string) *nextConfig {
	c := &nextConfig{}
	fs := flag.NewFlagSet("mzx-next", flag.ExitOnError)
	c.fs = fs
	fs.Usage = func() { fmt.Fprint(os.Stderr, nextUsage) }
	fs.String("model", "next", "")
	fs.StringVar(&c.nex, "nex", "", "")
	fs.StringVar(&c.runF, "run", "", "")
	fs.StringVar(&c.dot, "dot", "", "")
	fs.StringVar(&c.dotArgs, "dot-args", "", "")
	fs.StringVar(&c.snx, "snx", "", "")
	fs.Var(&c.loads, "load", "")
	fs.Var(&c.pageLoads, "load-page", "")
	fs.StringVar(&c.rom, "rom", "", "")
	fs.IntVar(&c.frames, "frames", 50, "")
	fs.StringVar(&c.shot, "screenshot", "", "")
	fs.StringVar(&c.dump, "dump-frames", "", "")
	fs.BoolVar(&c.wide, "wide", false, "")
	fs.IntVar(&c.every, "every", 1, "")
	fs.IntVar(&c.from, "from", 0, "")
	fs.StringVar(&c.wav, "wav", "", "")
	fs.StringVar(&c.psg, "psg", "", "")
	fs.BoolVar(&c.stats, "stats", false, "")
	fs.BoolVar(&c.untilHalt, "until-halt", false, "")
	fs.BoolVar(&c.unmod, "trace-unmodelled", false, "")
	fs.IntVar(&c.speed, "speed", 0, "")
	fs.Var(&c.peeks, "peek", "")
	fs.Var(&c.clicks, "mouse-click", "")
	fs.StringVar(&c.video, "video", nextzx.DefaultTiming, "")
	fs.StringVar(&c.coreVersion, "core-version", "", "")
	fs.StringVar(&c.sd, "sd", "", "")
	fs.StringVar(&c.sdcard, "sdcard", "", "")
	fs.BoolVar(&c.sdcardWrite, "sdcard-write", false, "")
	fs.StringVar(&c.nextROM, "next-rom", "", "")
	fs.StringVar(&c.divROM, "divmmc-rom", "", "")
	fs.Var(&c.keys, "keys", "")
	fs.Var(&c.types, "type", "")
	fs.StringVar(&c.typeRate, "type-rate", "4/6", "")
	fs.StringVar(&c.uart0Cmd, "uart0-cmd", "", "")
	fs.StringVar(&c.uart1Cmd, "uart1-cmd", "", "")
	fs.IntVar(&c.uart0Baud, "uart0-baud", 0, "")
	fs.IntVar(&c.uart1Baud, "uart1-baud", 0, "")
	fs.IntVar(&c.uartWait, "uart-wait", 2000, "")
	fs.StringVar(&c.uartLog, "uart-log", "", "")
	fs.BoolVar(&c.sdWrite, "sd-write", false, "")
	fs.Float64Var(&c.sdRate, "sd-rate", 0, "")
	fs.BoolVar(&c.cpuWait28, "cpu-wait28", false, "")
	fs.StringVar(&c.profile, "profile", "", "")
	fs.StringVar(&c.tagPort, "profile-tag-port", "", "")
	fs.StringVar(&c.fbcrc, "profile-fbcrc", "ula", "")
	fs.Var(&c.profCalls, "profile-call", "")
	fs.Var(&c.profMarks, "profile-mark", "")
	fs.StringVar(&c.profEvents, "profile-events", "", "")
	fs.StringVar(&c.profSummary, "profile-summary", "", "")
	fs.StringVar(&c.profFrames, "profile-frames", "", "")
	fs.StringVar(&c.nrlog, "nrlog", "", "")
	fs.StringVar(&c.nrlogFrames, "nrlog-frames", "", "")
	fs.IntVar(&c.snap, "snap", -1, "")
	fs.StringVar(&c.snapDir, "snap-dir", "", "")
	fs.BoolVar(&c.window, "window", false, "")
	fs.BoolVar(&c.headless, "headless", false, "")
	fs.BoolVar(&c.noAudio, "no-audio", false, "")
	fs.IntVar(&c.scale, "scale", 3, "")
	fs.Parse(args)
	c.set = map[string]bool{}
	fs.Visit(func(f *flag.Flag) { c.set[f.Name] = true })
	return c
}

// wantsWindow applies the selection rule (see nextUsage). It returns an
// error for contradictory requests.
func (c *nextConfig) wantsWindow(windowBuild bool) (bool, error) {
	if c.window {
		var bad []string
		for _, f := range nextHeadlessFlags {
			if c.set[f] && f != "frames" {
				bad = append(bad, "--"+f)
			}
		}
		if len(bad) > 0 {
			return false, fmt.Errorf("--window cannot be combined with %s", strings.Join(bad, ", "))
		}
		if !windowBuild {
			return false, fmt.Errorf("--window: this is the headless build of mzx (built with -tags mzx_headless); use the graphical mzx for a window")
		}
		if c.scale < 1 {
			return false, fmt.Errorf("--scale %d: want 1 or more", c.scale)
		}
		return true, nil
	}
	if !windowBuild {
		return false, nil
	}
	for _, f := range nextHeadlessFlags {
		if c.set[f] {
			return false, nil
		}
	}
	if c.scale < 1 {
		return false, fmt.Errorf("--scale %d: want 1 or more", c.scale)
	}
	return true, nil
}

// errNoProgram: no program to start was given.
var errNoProgram = errors.New("no program: give --sdcard IMAGE, --nex FILE, --dot FILE, --snx FILE or --run FILE@ADDR")

// splitNextArg splits FILE@NUMBER. A number with $, 0x or # is hex; a bare
// number is read in bareBase: 16 for addresses (as --run and --load of the
// other models read them), 10 for page numbers.
func splitNextArg(s string, bareBase int) (string, int, error) {
	i := strings.LastIndex(s, "@")
	if i < 0 {
		return "", 0, fmt.Errorf("%q: want FILE@NUMBER", s)
	}
	v := s[i+1:]
	base := bareBase
	if strings.HasPrefix(v, "$") || strings.HasPrefix(v, "0x") || strings.HasPrefix(v, "#") {
		v = strings.TrimLeft(strings.TrimPrefix(v, "0x"), "$#")
		base = 16
	}
	n, err := strconv.ParseInt(v, base, 32)
	if err != nil {
		return "", 0, fmt.Errorf("%q: %v", s, err)
	}
	if bareBase == 16 && (n < 0 || n > 0xFFFF) {
		return "", 0, fmt.Errorf("%q: address $%X is outside $0000-$FFFF (a bare address is hex)", s, n)
	}
	return s[:i], int(n), nil
}

// newNextMachine builds and loads the machine a command line describes,
// reading every file from disk. The headless run, the window and its
// restart all start from it, so they run the same frames.
func newNextMachine(c *nextConfig) (*nextzx.Machine, error) {
	m := nextzx.New()
	fail := func(err error) (*nextzx.Machine, error) {
		m.Close()
		return nil, err
	}
	if err := m.SetTiming(c.video); err != nil {
		return fail(err)
	}
	m.SetWideOutput(c.wide)
	m.CPUReadWait28 = c.cpuWait28
	if c.coreVersion != "" {
		if err := m.SetCoreVersion(c.coreVersion); err != nil {
			return fail(err)
		}
	}
	if c.sd != "" {
		if err := m.AttachSD(c.sd, c.sdWrite); err != nil {
			return fail(err)
		}
		m.SetSDRate(c.sdRate)
	} else if c.sdWrite || c.sdRate != 0 {
		return fail(errors.New("--sd-write and --sd-rate need --sd DIR"))
	}
	if c.rom != "" {
		b, err := os.ReadFile(c.rom)
		if err != nil {
			return fail(err)
		}
		m.LoadROM(b)
	}
	for _, l := range c.pageLoads {
		f, p, err := splitNextArg(l, 10)
		if err != nil {
			return fail(err)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return fail(err)
		}
		if p+(len(b)+nextzx.PageSize-1)/nextzx.PageSize > nextzx.NumPages {
			return fail(fmt.Errorf("%s does not fit from page %d", f, p))
		}
		m.LoadPages(p, b)
	}
	for _, l := range c.loads {
		f, a, err := splitNextArg(l, 16)
		if err != nil {
			return fail(err)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return fail(err)
		}
		m.Load(uint16(a), b)
	}
	n := 0
	for _, s := range []string{c.nex, c.dot, c.snx, c.runF} {
		if s != "" {
			n++
		}
	}
	if n > 1 {
		return fail(errors.New("give only one of --nex, --dot, --snx and --run"))
	}
	if c.dotArgs != "" && c.dot == "" {
		return fail(errors.New("--dot-args needs --dot FILE"))
	}
	if c.sdcard == "" && (c.sdcardWrite || c.nextROM != "" || c.divROM != "") {
		return fail(errors.New("--sdcard-write, --next-rom and --divmmc-rom need --sdcard IMAGE"))
	}
	if c.sdcard != "" && (n > 0 || c.sd != "" || c.rom != "") {
		return fail(errors.New("--sdcard boots the system on the card: it cannot be combined with --nex, --dot, --snx, --run, --rom or --sd"))
	}
	switch {
	case c.sdcard != "":
		img, err := nextzx.OpenSDImage(c.sdcard, c.sdcardWrite)
		if err != nil {
			return fail(err)
		}
		var nr, dr []byte
		if c.nextROM != "" {
			if nr, err = os.ReadFile(c.nextROM); err != nil {
				img.Close()
				return fail(err)
			}
		}
		if c.divROM != "" {
			if dr, err = os.ReadFile(c.divROM); err != nil {
				img.Close()
				return fail(err)
			}
		}
		if _, err := m.BootFromCard(img, nr, dr); err != nil {
			img.Close()
			return fail(fmt.Errorf("--sdcard %s: %v", c.sdcard, err))
		}
		if c.set["speed"] {
			m.SetNextReg(0x07, byte(c.speed&3))
		}
		if err := attachUARTs(c, m); err != nil {
			return fail(err)
		}
		return m, nil
	case c.dot != "":
		b, err := os.ReadFile(c.dot)
		if err != nil {
			return fail(err)
		}
		name := strings.ToLower(strings.TrimSuffix(filepath.Base(c.dot), filepath.Ext(c.dot)))
		if err := m.LoadDot(name, b, c.dotArgs); err != nil {
			return fail(err)
		}
	case c.snx != "":
		b, err := os.ReadFile(c.snx)
		if err != nil {
			return fail(err)
		}
		if err := m.LoadSNX(b); err != nil {
			return fail(err)
		}
	case c.nex != "":
		b, err := os.ReadFile(c.nex)
		if err != nil {
			return fail(err)
		}
		if err := m.LoadNEX(b); err != nil {
			return fail(err)
		}
	case c.runF != "":
		f, a, err := splitNextArg(c.runF, 16)
		if err != nil {
			return fail(err)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return fail(err)
		}
		m.Load(uint16(a), b)
		m.CPU.SetPC(uint16(a))
		m.CPU.SetSP(0xBFFE)
		m.CPU.IFF1, m.CPU.IFF2 = 0, 0
	default:
		return fail(errNoProgram)
	}
	m.SetNextReg(0x07, byte(c.speed&3))
	if err := attachUARTs(c, m); err != nil {
		return fail(err)
	}
	return m, nil
}

func runNext(args []string) {
	c := parseNextArgs(args)
	window, err := c.wantsWindow(nextWindowBuild)
	if err != nil {
		log.Fatal(err)
	}
	if window {
		if err := runNextWindow(c); err != nil {
			if errors.Is(err, errNoProgram) {
				c.fs.Usage()
				os.Exit(2)
			}
			log.Fatal(err)
		}
		return
	}
	runNextHeadless(c)
}

// runNextHeadless is the run without a window: the outputs the flags ask for.
func runNextHeadless(c *nextConfig) {
	m, err := newNextMachine(c)
	if err == errNoProgram {
		c.fs.Usage()
		os.Exit(2)
	}
	if err != nil {
		log.Fatal(err)
	}
	defer m.Close()
	if c.unmod {
		m.TrackUnmodelled(true)
	}
	if closeLog, err := setupNRLog(c, m); err != nil {
		log.Fatal(err)
	} else {
		defer closeLog()
	}
	split := func(s string) (string, int) {
		f, n, err := splitNextArg(s, 10)
		if err != nil {
			log.Fatal(err)
		}
		return f, n
	}
	frames, shot, dump, every, from := &c.frames, &c.shot, &c.dump, &c.every, &c.from
	wav, psg, stats, untilHalt, peeks := &c.wav, &c.psg, &c.stats, &c.untilHalt, c.peeks
	profile, tagPort, fbcrc, snap, snapDir := &c.profile, &c.tagPort, &c.fbcrc, &c.snap, &c.snapDir
	if *untilHalt {
		t, ok := m.RunUntilHalt(*frames)
		fmt.Printf("T-states %d (%s), speed x%d, %.3f ms\n", t, map[bool]string{true: "halted", false: "frame limit"}[ok],
			m.Speed(), float64(t)/(3.5e3*float64(m.Speed())))
		return
	}
	if *wav != "" {
		m.KeepAudio(true)
	}
	if *psg != "" {
		m.CapturePSG()
	}
	if *dump != "" {
		if err := os.MkdirAll(*dump, 0o755); err != nil {
			log.Fatal(err)
		}
	}
	var prof *nextzx.Profiler
	var profOut *bufio.Writer
	var profFile *os.File
	var summary nextzx.ProfileSummary
	if *profile != "" {
		prof = &nextzx.Profiler{}
		if *tagPort != "" {
			_, p := split("x@" + *tagPort)
			if p <= 0 || p > 0xFFFF {
				log.Fatalf("--profile-tag-port %s: want 1-$FFFF", *tagPort)
			}
			prof.TagPort = uint16(p)
		}
		switch *fbcrc {
		case "ula":
		case "render":
			prof.RenderedCRC = true
		default:
			log.Fatalf("--profile-fbcrc %q: want ula or render", *fbcrc)
		}
		f, err := os.Create(*profile)
		if err != nil {
			log.Fatal(err)
		}
		profFile = f
		profOut = bufio.NewWriter(f)
		m.SetProfiler(prof)
	} else if *tagPort != "" || *fbcrc != "ula" {
		log.Fatal("--profile-tag-port and --profile-fbcrc need --profile FILE")
	}
	ev, err := setupNextEvents(c, prof)
	if err != nil {
		log.Fatal(err)
	}
	if ev != nil && prof == nil {
		prof = ev.prof
		m.SetProfiler(prof)
	}
	if *snapDir != "" && *snap < 0 {
		log.Fatal("--snap-dir needs --snap N")
	}
	if *snap >= *frames {
		log.Fatalf("--snap %d: only %d frames are run (--frames)", *snap, *frames)
	}
	var clicks []int
	for _, s := range c.clicks {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			log.Fatalf("--mouse-click %q: want a frame number", s)
		}
		clicks = append(clicks, n)
	}
	keyEvents, err := parseNextKeys(c.keys)
	if err != nil {
		log.Fatal(err)
	}
	hold, gap, err := parseTypeRate(c.typeRate)
	if err != nil {
		log.Fatal(err)
	}
	typed, err := parseNextType(c.types, hold, gap)
	if err != nil {
		log.Fatal(err)
	}
	keyEvents = append(keyEvents, typed...)
	var line []byte
	for i := 0; i < *frames; i++ {
		applyNextKeys(m, keyEvents, i)
		if len(clicks) > 0 {
			var b byte
			for _, n := range clicks {
				if i >= n && i < n+nextClickFrames {
					b = 1
				}
			}
			m.MouseButtons(b)
		}
		m.RunFrame()
		if done, how := m.DotExit(); done {
			fmt.Printf("dot command returned in frame %d: %s\n", i, how)
			*frames = i + 1
		}
		if ev != nil {
			if err := prof.Err(); err != nil {
				log.Fatal(err)
			}
		}
		if profOut != nil {
			line = append(prof.Last.AppendJSON(line[:0]), '\n')
			if _, err := profOut.Write(line); err != nil {
				log.Fatal(err)
			}
			summary.Add(prof.Last)
		}
		if *dump != "" && i >= *from && (i-*from)%*every == 0 {
			saveFramePNG(filepath.Join(*dump, fmt.Sprintf("frame_%05d.png", i)), m, c.wide)
		}
		if i == *snap {
			dir := *snapDir
			if dir == "" {
				dir = fmt.Sprintf("snap_%d", i)
			}
			if err := m.WriteSnapshot(dir); err != nil {
				log.Fatal(err)
			}
		}
	}
	if ev != nil {
		if err := ev.finish(m); err != nil {
			log.Fatal(err)
		}
	}
	if profOut != nil {
		if err := profOut.Flush(); err != nil {
			log.Fatal(err)
		}
		if err := profFile.Close(); err != nil {
			log.Fatal(err)
		}
		if err := summary.Write(os.Stderr); err != nil {
			log.Fatal(err)
		}
	}
	if *shot != "" {
		saveFramePNG(*shot, m, c.wide)
	}
	if *wav != "" {
		f, err := os.Create(*wav)
		if err != nil {
			log.Fatal(err)
		}
		if err := m.WriteWAV(f, 0.9); err != nil {
			log.Fatal(err)
		}
		f.Close()
	}
	if *psg != "" {
		for i := 0; i < 3; i++ {
			if b := m.PSG(i); len(b) > 16 {
				if err := os.WriteFile(fmt.Sprintf("%s_chip%d.psg", *psg, i), b, 0o644); err != nil {
					log.Fatal(err)
				}
			}
		}
	}
	for _, pk := range peeks {
		a, n, ok := strings.Cut(pk, ":")
		if !ok {
			log.Fatalf("--peek %q: want ADDR:LEN", pk)
		}
		_, addr := split("x@" + a)
		ln, err := strconv.Atoi(n)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%04X:", addr)
		for i := 0; i < ln; i++ {
			fmt.Printf(" %02X", m.Peek(uint16(addr+i)))
		}
		fmt.Println()
	}
	if *stats {
		fmt.Printf("frames %d speed x%d layer2 %v mode %d bank %d PC %04X halted %v\n", m.Frames(), m.Speed(),
			m.Layer2Enabled(), m.Layer2Mode(), m.Regs[0x12], m.CPU.PC(), m.CPU.Halted)
	}
	m.WriteUnmodelled(os.Stdout)
}

// saveFramePNG saves the last frame: 320x256, or with wide 640x256 (the
// wide output, each pixel doubled when no 640-wide source was shown).
func saveFramePNG(path string, m *nextzx.Machine, wide bool) {
	if wide {
		savePNG(path, m.WideFramebuffer(), nextzx.WideW)
		return
	}
	savePNG(path, m.Framebuffer(), nextzx.ScreenW)
}

func savePNG(path string, rgba []byte, w int) {
	img := &image.RGBA{Pix: append([]byte(nil), rgba...), Stride: w * 4,
		Rect: image.Rect(0, 0, w, nextzx.ScreenH)}
	f, err := os.Create(path)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		log.Fatal(err)
	}
}

// nextEvents is the call profile and marks of a headless run.
type nextEvents struct {
	prof    *nextzx.Profiler
	events  *os.File
	summary string
}

// setupNextEvents applies --profile-call, --profile-mark, --profile-events,
// --profile-frames and --profile-summary to prof (a new profiler when prof
// is nil). It returns nil when no call or mark is asked for.
func setupNextEvents(c *nextConfig, prof *nextzx.Profiler) (*nextEvents, error) {
	if len(c.profCalls) == 0 && len(c.profMarks) == 0 {
		if c.profEvents != "" || c.profSummary != "" || c.profFrames != "" {
			return nil, errors.New("--profile-events, --profile-summary and --profile-frames need --profile-call or --profile-mark")
		}
		return nil, nil
	}
	if c.profFrames != "" && c.profEvents == "" {
		return nil, errors.New("--profile-frames needs --profile-events FILE")
	}
	if prof == nil {
		prof = &nextzx.Profiler{}
	}
	e := &nextEvents{prof: prof, summary: c.profSummary}
	for _, s := range c.profCalls {
		w, err := nextzx.ParseWatch(s)
		if err != nil {
			return nil, fmt.Errorf("--profile-call %v", err)
		}
		if err := prof.AddCall(w); err != nil {
			return nil, fmt.Errorf("--profile-call: %v", err)
		}
	}
	for _, s := range c.profMarks {
		w, err := nextzx.ParseWatch(s)
		if err != nil {
			return nil, fmt.Errorf("--profile-mark %v", err)
		}
		if err := prof.AddMark(w); err != nil {
			return nil, fmt.Errorf("--profile-mark: %v", err)
		}
	}
	if c.profFrames != "" {
		from, to, err := parseFrameRange("--profile-frames", c.profFrames)
		if err != nil {
			return nil, err
		}
		prof.SetEventFrames(from, to)
	}
	if c.profEvents != "" {
		f, err := os.Create(c.profEvents)
		if err != nil {
			return nil, err
		}
		e.events = f
		prof.Events = f
	}
	return e, nil
}

// setupNRLog applies --nrlog and --nrlog-frames; the returned function
// flushes and closes the log (fatal on a write error).
func setupNRLog(c *nextConfig, m *nextzx.Machine) (func(), error) {
	if c.nrlog == "" {
		if c.nrlogFrames != "" {
			return nil, errors.New("--nrlog-frames needs --nrlog FILE")
		}
		return func() {}, nil
	}
	from, to := uint64(0), uint64(math.MaxUint64)
	if c.nrlogFrames != "" {
		var err error
		if from, to, err = parseFrameRange("--nrlog-frames", c.nrlogFrames); err != nil {
			return nil, err
		}
	}
	f, err := os.Create(c.nrlog)
	if err != nil {
		return nil, err
	}
	m.LogNextRegs(f, from, to)
	return func() {
		err := m.FlushNextRegLog()
		m.LogNextRegs(nil, 0, 0)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			log.Fatalf("--nrlog: %v", err)
		}
	}, nil
}

// parseFrameRange reads FROM-TO, N-, -N or N (decimal, inclusive) for flag.
func parseFrameRange(flag, s string) (uint64, uint64, error) {
	bad := fmt.Errorf("%s %q: want FROM-TO (decimal frame numbers, either end optional)", flag, s)
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		b = a
	}
	from, to := uint64(0), uint64(math.MaxUint64)
	var err error
	if a != "" {
		if from, err = strconv.ParseUint(a, 10, 64); err != nil {
			return 0, 0, bad
		}
	}
	if b != "" {
		if to, err = strconv.ParseUint(b, 10, 64); err != nil {
			return 0, 0, bad
		}
	}
	if a == "" && b == "" || from > to {
		return 0, 0, bad
	}
	return from, to, nil
}

// finish closes the open calls, the events file, prints the summary and
// writes --profile-summary.
func (e *nextEvents) finish(m *nextzx.Machine) error {
	err := e.prof.Finish(m)
	if e.events != nil {
		if cerr := e.events.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		return err
	}
	s := e.prof.Summary()
	if err := s.WriteText(os.Stderr); err != nil {
		return err
	}
	if e.summary == "" {
		return nil
	}
	f, err := os.Create(e.summary)
	if err != nil {
		return err
	}
	if err := s.WriteJSON(f); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
