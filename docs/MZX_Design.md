# MZX Design — ZX Spectrum Emulator

MZX is the MinZ toolchain's ZX Spectrum emulator. It's a T-state accurate emulator built on Ebitengine (graphics/input) and oto (audio), wrapping a remogatto/z80 CPU core with custom ULA, memory, and I/O subsystems.

**Source:** `minzc/cmd/mzx/main.go` + `minzc/pkg/spectrum/`

---

## Architecture

```
┌──────────────────────────────────────────────┐
│                    MZX                        │
│                                               │
│  ┌──────────┐  ┌──────┐  ┌────────────────┐  │
│  │ Ebitengine│  │ oto  │  │  CLI / Headless│  │
│  │ (window)  │  │(audio)│  │  (screenshots) │  │
│  └─────┬─────┘  └──┬───┘  └───────┬────────┘  │
│        │           │               │           │
│  ┌─────▼───────────▼───────────────▼────────┐  │
│  │           spectrum.Machine               │  │
│  │                                          │  │
│  │  CPU ──── Memory ──── ULA ──── Ports     │  │
│  │   │                    │         │       │  │
│  │   │       Keyboard ────┘    ┌────┘       │  │
│  │   │                        │             │  │
│  │   └── Beeper ─────── AYChip             │  │
│  └──────────────────────────────────────────┘  │
│                                               │
│  ┌──────────────────────────────────────────┐  │
│  │            formats package               │  │
│  │  .tap  .trd/.scl  .sna  console  BASIC  │  │
│  └──────────────────────────────────────────┘  │
└──────────────────────────────────────────────┘
```

### Components

| Component | File | Description |
|-----------|------|-------------|
| **Machine** | `machine.go` | Orchestrates frame execution, connects all subsystems |
| **CPU** | `cpu.go` | `CPUCore` interface wrapping remogatto/z80 (all Z80 ops including undocumented) |
| **Memory** | `memory.go` | 64KB address space, 128K paging, contention timing |
| **ULA** | `ula.go`, `ula_timing.go` | T-state accurate video: border, screen, attribute flash, contention |
| **Ports** | `ports.go` | I/O port dispatch ($FE keyboard/border/beeper, $FFFD/$BFFD AY, $7FFD paging) |
| **Keyboard** | (in ports) | 8-row matrix, directly mapped from Ebitengine key state |
| **Beeper** | `beeper.go` | 1-bit audio from port $FE bit 4, sample-accurate edge detection |
| **AY** | `ay.go` | AY-3-8912 PSG: 3 tone channels + noise + envelopes, stereo panning (ACB) |
| **Formats** | `formats/` | .tap (tape), .trd/.scl (TR-DOS disk), .sna (48K+128K snapshot), BASIC tokenizer, console capture |

---

## Machine Models

| Model | Flag | Timing | Memory | Features |
|-------|------|--------|--------|----------|
| **48K** | `--model 48k` | 69888 T/frame, 48 border top | 48KB RAM + 16KB ROM | Standard Spectrum |
| **128K** | `--model 128k` | 70908 T/frame, 63 border top | 128KB RAM + 32KB ROM | AY, paging, 2 ROMs |
| **Pentagon** | `--model pentagon` | 71680 T/frame, 64 border top | 128KB RAM + 32KB ROM | Russian clone timing |
| **Scorpion ZS 256** | `--model scorpion` | 69888 T/frame (312 x 224 T), INT 36 T, no contention | 256KB RAM, ports `$7FFD` + `$1FFD` | Scorpion frame timing (Fuse/libspectrum `timings.c`; ZXMAK2 agrees on the frame, uses a 32 T INT) |
| Scorpion memory only | `--model scorpion-memory` | 71680 T/frame (Pentagon timing) | 256KB RAM, ports `$7FFD` + `$1FFD` | Kept for compatibility |

---

## Audio System

Two independent audio sources mixed to stereo PCM via oto (direct CoreAudio/ALSA):

### Beeper
- 1-bit output from port $FE bit 4
- Sample-accurate: timestamps each edge within the frame
- Generates waveform at 44100 Hz matching the exact T-state positions
- Disabled with `--no-beeper`

### AY-3-8912
- 3 tone channels (A/B/C) + 1 noise channel
- Hardware envelope generator (16 shapes)
- ACB stereo panning (A=left, C=center, B=right)
- Register access via ports $FFFD (select) / $BFFD (write)
- Disabled with `--no-ay`

### Mixing
- Beeper × 0.6 + AY × 0.8 per channel
- 40ms buffer (2 frames) for low latency without underruns
- Partial reads allowed (never blocks the audio thread)

---

## Video / ULA

T-state accurate rendering — the ULA draws pixels as the CPU executes:

- **Screen area**: 256×192 pixels at $4000-$57FF (bitmap) + $5800-$5AFF (attributes)
- **Border**: Colored ring around screen, set by port $FE bits 0-2
- **Contention**: Memory access at $4000-$7FFF adds wait states matching real hardware
- **Flash**: Attribute bit 7 toggles foreground/background every 16 frames
- **Pipeline**: ULA pre-fetches bitmap+attr 2 T-states before screen pixel output (no border tooth artifact)
- **Screen page**: Double-buffering via port $7FFD bit 3 (page 5 or 7), ULA stepped before page switch

### Framebuffer sizes
- 48K: 352×296 (48px border top/bottom, 48px border left/right)
- Pentagon: 352×304 (64px border top, 48px border bottom)

---

## Keyboard Mapping

US keyboard layout → ZX Spectrum 8×5 matrix:

| PC Key | Spectrum | Notes |
|--------|----------|-------|
| A-Z | A-Z | Direct mapping |
| 0-9 | 0-9 | Direct mapping |
| Enter | ENTER | |
| Space | SPACE | |
| Backspace | CS+0 | DELETE |
| Arrows | CS+5/6/7/8 | Cursor keys |
| Escape | CS+1 | EDIT mode (break) |
| Tab | CS+SS | Extended mode |
| Left Shift | Caps Shift | Unless consumed by shifted punctuation |
| Right Shift | Symbol Shift | |
| Ctrl | Symbol Shift | Always |
| Shift+1-0 | SS+key | Shifted punctuation (!, @, #, etc.) |

Shifted punctuation (e.g. Shift+8 = `*`) automatically maps to the correct Spectrum Symbol Shift combo (SS+B for `*`), consuming the Shift so it doesn't also trigger Caps Shift.

### Function Keys
| Key | Action |
|-----|--------|
| F1 | Pause/unpause |
| F2 | Save screenshot |
| F3 | Toggle turbo (20× speed) |
| F4 | Hold for turbo |
| F5 | Reset machine |
| F12 | Save .sna snapshot |
| Ctrl+F14 / Pause-Break | *Future: Monitor/debugger mode* |

---

## CLI Flags

### Machine Setup
| Flag | Description |
|------|-------------|
| `--model` | Machine model: `48k`, `128k`, `pentagon`, `scorpion`, `scorpion-memory` (headless also `pentagon256`/`512`/`1024`) |
| `--rom` | Custom ROM file |
| `--rom1` | Second ROM (128K models) |
| `--scale` | Display scale: 1-4 (default 2) |

### Loading
| Flag | Description |
|------|-------------|
| `--snapshot` | Load .sna snapshot |
| `--tap` | Load .tap tape (instant trap loading) |
| `--tap-realtime` | Load tape in real-time with audio |
| `--trd` | Boot a .trd disk image: `RUN "boot"` (see [TR-DOS disk images](#tr-dos-disk-images)) |
| `--scl` | Boot a .scl disk image (unpacked to a TRD in memory) |
| `--trd-run` | RUN this BASIC file from the disk instead of `boot` |
| `--trd-load` | Load specific file from disk: `name:ext:addr` |
| `--trd-dir` | List disk directory and exit |
| `--trd-timing` | `instant` (default) or `honest`: DOS disk functions take real drive time |
| `--trd-api` | `trdos`: TR-DOS emulation. `sector`: the legacy `$3D13` sector API for native MinZ programs. Default `auto`: `sector` when `--snapshot`/`--run`/`--load` supplies the program, otherwise `trdos` |
| `--trd-writeback` | Persist disk writes to the `--trd` image |
| `--load` | Load raw binary to memory: `FILE@ADDR` or `FILE@ADDR:PAGE` (repeatable) |
| `--run` | Load and run: `FILE@ADDR` (shortcut for `--load FILE@ADDR --set PC=ADDR,SP=FFFF,DI,IM=1`) |
| `--save-snapshot` | Save .sna snapshot after running frames (headless) |
| `--snapshot-at-tstate` | Save .sna at exact T-state: `T` or `T:FILE.sna` |

### TR-DOS disk images

`--trd` and `--scl` images start the way they do on a machine with a Beta Disk
interface and a disk in drive A: the 48K ROM initialises, BASIC gets the TR-DOS
memory layout, and `RUN "boot"` is performed. The BASIC loader on the disk is run
by the real 48K interpreter; what it then asks of TR-DOS is served by a high-level
emulation in `pkg/spectrum/trdos`. **No TR-DOS ROM is needed and none is shipped.**
Each DOS entry point is implemented from its call contract (registers, memory and
ports in and out, elapsed time) as a trap that is active only while the PC is
"inside" the paged DOS ROM, which in turn only pages in under the 48K BASIC ROM.

Emulated:

- TRD and SCL images, catalogue, files and sectors, with `--trd-writeback`.
- `RUN "boot"` (a disk without `boot` starts its first BASIC file), and `--trd-run NAME`.
- TR-DOS commands issued from BASIC through `#3D03`: `LOAD` and `RUN` of BASIC
  and CODE files.
- The `#3D13` function table: sector read/write, catalogue entries, find, load,
  verify, save, delete and the small set-up functions. Disk functions return with
  interrupts enabled and with the register state the real entry point leaves.
- The `#3D2F` trampoline, with the contracts of the ROM routines that known
  loaders reach through it: port output, command with wait, status check, and
  the sector read and write loops. These loops are resumable, so the frame
  interrupt keeps arriving while a loader is "in the ROM".
- A WD1793 at register level behind those routines: seek and step timing,
  disk rotation (16 sectors per track in the standard interleave), Read Address,
  Read/Write Sector, and Lost Data when a byte is not collected in time.

`--trd-timing instant` (default) makes each `#3D03`/`#3D13` disk operation cost a
token 1000 T-states; `honest` makes it take the seek and rotation time of a drive,
with interrupts held off as on the real thing. Loaders that drive the controller
themselves always see real timing.

Not emulated:

- The command processor (no TR-DOS prompt) and catalogue printing (`CAT`, `#3D13`
  function 7 prints nothing).
- Formatting, Read Track / Write Track, CRC errors and copy protections that rely
  on them.
- The disc-error dialogue and DOS error reports.
- Drives B-D: one drive, 80 tracks, two sides.
- `SAVE`, `ERASE`, `COPY` and other commands from BASIC (the `#3D13` save and
  delete functions are there).
- The DOS ROM's own interrupt handler. A program that keeps interrupts enabled
  while it is inside the DOS ROM must be in IM 2 with its own handler (as loaders
  that do this are); an IM 1 interrupt accepted while the DOS ROM is paged in
  stops the emulation at `#0038`.
- ROM routines outside the covered set. A program that reaches one stops with a
  message on stderr naming the address, rather than running on guessed behaviour.

There is no flag for a TR-DOS ROM image, and no Beta Disk hardware behind a real
ROM; `--rom`/`--rom1` replace the main ROMs as before.

**Native MinZ programs** (`stdlib/zx` sector modules, the embedded demos) use an
older, simpler sector API at `$3D13`: `formats.InstallTRDTraps`, `--trd-api sector`.
It is not TR-DOS compatible - sectors in E are 1-based, tracks in D are grouped by
head, errors come back in B, and the interrupt state is not changed - and it is
kept as it is for those programs. It is selected automatically when a disk is
combined with `--snapshot`, `--run` or `--load` (the program is already in memory
and was built against that API); `--trd-api trdos` attaches the TR-DOS emulation
to such a program instead.

### CPU Control
| Flag | Description |
|------|-------------|
| `--set` | Set CPU registers: `PC=8000,SP=FFFF,DI,IM=1` (hex values, comma-separated) |

Supported `--set` assignments:

| Name | Width | Description |
|------|-------|-------------|
| `PC`, `SP` | 16-bit | Program counter, stack pointer |
| `AF`, `BC`, `DE`, `HL` | 16-bit | Main register pairs |
| `IX`, `IY` | 16-bit | Index registers |
| `AF'`, `BC'`, `DE'`, `HL'` | 16-bit | Shadow register pairs |
| `A` | 8-bit | Accumulator (preserves flags) |
| `I`, `R` | 8-bit | Interrupt vector, refresh counter |
| `IM` | 8-bit | Interrupt mode (0, 1, or 2) |
| `DI` | command | Disable interrupts (IFF1=IFF2=false) |
| `EI` | command | Enable interrupts (IFF1=IFF2=true) |

### Automation
| Flag | Description |
|------|-------------|
| `--exec` | Execute BASIC command (tokenized): `'LOAD ""'` |
| `--type` | Inject keystrokes: `'LOAD ""\n'` |
| `--console` | Mirror BASIC RST $10 output to stdout |

### Audio
| Flag | Description |
|------|-------------|
| `--no-audio` | Disable all audio |
| `--no-beeper` | Disable beeper only |
| `--no-ay` | Disable AY chip only |

### Headless / Screenshot
| Flag | Description |
|------|-------------|
| `--screenshot` | Save single PNG and exit |
| `--frames` | Frame spec: count, range, trigger (see below) |
| `--dump-frames` | Save every frame to directory |
| `--dump-keyframes` | Save only changed frames |
| `--skip` | Turbo-skip to first capture frame |
| `--no-border` | 256×192 crop |
| `--full-border` | Full ULA output |
| `--max-frames` | Safety limit for headless (default 5000) |

### Frame Spec Syntax (`--frames`)
```
50                  # Run 50 frames
100..200            # Capture frames 100-200
100-200,500,800-900 # Multi-range
PC=4000             # Trigger when PC reaches $4000
PC=4000+50          # 50 frames after PC trigger
T=100000            # Trigger at T-state count
DI:HALT             # Trigger on dead CPU (DI + HALT)
```

### ZX Spectrum Next (`--model next`, headless)

`--model next` runs the Next subset in `pkg/nextzx` (the header of `machine.go` lists what
is modelled and what is not). The ULA screen supports the classic attribute layout,
ULANext (NextReg `$43` bit 0, format `$42`) and the Timex screen modes from port `$FF` bits 2-0
(or their alias NextReg `$69`), after the core's `zxula.vhd`: the second display file at bank 5
offset `$2000`, hi-colour (one attribute per 8x1 cell at the pixel byte + `$2000`) and hi-res
(512 pixels from the two bitmaps, in the port `$FF` bits 5-3 ink and its complement as paper,
which also colours the border; the 320x256 framebuffer shows the left pixel of each pair, the
640x256 output both), all off while the shadow screen is shown; and LoRes (NextReg `$15` bit 7) replaces it
inside the ULA clip window: 128x96 at 8 bits from bank 5 (`$4000`/`$6000` halves) or Radastan
at 4 bits (`$6A` bit 5, display file from Timex port `$FF` bit 0 XOR `$6A` bit 4), palette
offset `$6A` bits 3-0, scroll `$32`/`$33`, after the core's `lores.vhd`; sound is TurboSound (3 AY; NextReg `$08` bit 1
enables the chip select on `$FFFD`: when clear, selects are ignored and only the selected AY,
AY 1 after reset, is heard; it starts set, as the firmware's default `turbosound=1` leaves
it, and a card boot takes it from `config.ini`) plus the beeper
(port `$FE` bits 4 EAR and 3 MIC on write, placed at the T-state of each change, levels from
the core's `audio_mixer.vhd`). Interrupts: the frame and line interrupts as pulses, or in
hardware IM2 mode (NextReg `$C0` bit 0) as held, vectored requests on the core's device
daisy chain (line > CTC > ULA, cleared by RETI), with the status registers `$C8`-`$CA` and
`$20`. The CTC has the core's four channels (ports `$183B`-`$1B3B`; `$1C3B`-`$1F3B` read 0):
timer and counter modes on the 28 MHz clock (prescaler 16/256, time constant, soft reset,
trigger edge and wait, channel n-1 clocking channel n), ZC/TO as interrupt devices 3-6 with
the `$C5` enables, read-back of the down counter (`pkg/nextzx/ctc.go`). The zxnDMA (ports `$6B`/`$0B`, `pkg/nextzx/dma.go`) follows the core's `dma.vhd`
state machine clock by clock: a byte is a read plus a write cycle of 4/3/2 clocks (timing
byte bits 1-0 = `00`/`01`/`10`; 3 + 3 after reset), so 6 clocks per byte at any speed with
the reset timing. At 28 MHz a read from the SRAM (every page but page 14, including bank 5
pages 10-11, the ROM and the Layer 2 read mapping) raises one wait clock that only a 2-clock
read cycle feels: 2 + 2 timing costs 5 clocks per byte from the SRAM and 4 from page 14 (the
block RAM half of bank 7). In hardware IM2 mode, a device enabled in `$CC`-`$CE` (DMA INT EN
0-2) that requests an interrupt makes a continuous or burst transfer give the bus back after
the byte in progress; the CPU takes the interrupt and the DMA resumes after the RETI (not
while a prescaler wait holds the bus in continuous mode). Without those enables, or in pulse
mode, the CPU sees no interrupt while the DMA holds the bus: a held IM2 request is taken
after the transfer, a pulse that the transfer covers is lost, as on the machine. The identification registers read as core 3.02.03 on an issue 5 board (`$00` = `$0A`,
`$01` = `$32`, `$0E` = `$03`, `$0F` = `$03`; `pkg/nextzx/version.go`); `--core-version 3.03.00` changes only what `$01`/`$0E`
read, for programs that demand a newer core. The Kempston mouse is on ports `$FADF` (wheel,
buttons active low), `$FBDF` (X) and `$FFDF` (Y) with the `$0A` DPI and button swap
(`pkg/nextzx/mouse.go`); the window feeds it from the host mouse over the picture, and the
headless `--mouse-click N` holds the left button for frames N to N+4. The Next keyboard's extra keys
(cursor keys, DELETE, EDIT, EXTEND, CAPS LOCK, `;` `,` `.` ...) read in NextRegs `$B0`/`$B1`
and enter their CAPS/SYMBOL SHIFT combination in the matrix unless NextReg `$68` bit 4 is set
(`Machine.SetExtendedKeys`, `pkg/nextzx/extkeys.go`); in the window the arrows, Backspace, Esc,
Tab, Caps Lock and unshifted `;` `,` `.` drive them. Not modelled include ULA+, flash attributes, the Multiface and the NMI button,
contention and the EAR input. Programs can be started directly, without the system:
`--dot FILE [--dot-args "..."]` starts a dot command as the system does (first
8 KB at `$2000` in DivMMC RAM, HL = arguments or 0, BC = command line, file open after
8 KB, esxDOS addresses in HL, RST `$10`/`$18` into the `--rom` image, RST `$20` continues
at HL, the return ends the run), `--snx FILE` loads a `.sna`-format snapshot in Next mode
with file handle 0 open on it (`pkg/nextzx/dotsnx.go` lists what the NextZXOS API
document leaves open).

The picture is a 320x256 window (the 256x192 screen with a 32-pixel border). Two sources
are 640 pixels wide: the tilemap in 80x32 mode (NextReg `$6B` bit 6; the system's
80-column text uses it), Layer 2 in 640x256x4 (`$70` bits 5-4 = 2) and the ULA in Timex
hi-res (port `$FF` bits 2-0 = `%110`). The 320x256
framebuffer (`Machine.Framebuffer`, the `render` frame CRC, `--screenshot` and
`--dump-frames` by default) keeps the left pixel of each pair there, and is unchanged by
what follows. The 640x256 output (`pkg/nextzx/wide.go`; `Machine.SetWideOutput(true)`,
`WideFramebuffer`, `WideActive`) has both: every window pixel is two half-pixels, the
320-wide layers (ULA, LoRes, border, Layer 2 256x192 and 320x256, sprites, the 40x32
tilemap, the fallback colour) fill both, the 640-wide ones give their left and right
half-pixels (tilemap: the next tile pixel, in text and 4-bit mode; Layer 2: the high nibble
left, the low nibble right, each with the palette offset), and the layer order, global
transparency, blending, stencil and clip windows apply per half-pixel, as in the core's
mixer, which runs at 14 MHz. The left half-pixel always equals the 320 framebuffer's pixel;
on a row without a 640-wide source both halves do. The output is off by default and then
costs nothing; when on, a row without a 640-wide source is copied doubled and a row with
one is mixed a second time. The window turns it on and, when the frame had a 640-wide row
(`WideActive`), draws the 640x256 picture in the same rectangle (a wide pixel half as
wide); mouse coordinates stay in 320x256 window pixels. Headless, `--wide` makes
`--screenshot` and `--dump-frames` write 640x256 PNGs (doubled when no 640-wide source was
shown).

#### Serial lines (the two UARTs)

Both UARTs of the core are modelled (`pkg/nextzx/uart.go`, after `uart.vhd`): UART 0 (the
Wi-Fi module's) and UART 1 (on the accelerator connector's GPIO 14/15) share ports `$133B`
(status / Tx), `$143B` (Rx / prescaler bits 13-0), `$153B` (selection, prescaler bits 16-14)
and `$163B` (frame: reset, break, flow control, data bits, parity, stop bits). Each has a
512-byte Rx FIFO and a 64-byte Tx FIFO with the core's status bits (Tx empty / full, Rx
available / near full / overflow, framing error, the per-byte error flag). One bit lasts
`prescaler` cycles of the 28 MHz system clock (power-on 243: 115200 baud), so bytes move at
the programmed rate in emulated time: 8N1 at 115200 is 11520 bytes per second, a 16 KB block
1.42 s. The Rx and Tx-empty interrupt sources (devices 1, 2, 12, 13) raise hardware IM2
requests or pulses under the `$C6` enables and set the `$CA` status. UART 1 reaches its far
end only while NextReg `$A0` routes it to the connector (bits 5 and 4 set); NextReg `$0B` can
take either UART to a joystick port, which cuts it off. Soft reset empties the FIFOs and
selects UART 0; prescalers and frame registers keep their values.

The far end is a `nextzx.SerialDevice` (`FromNext(byte, at)`, `ToNext(at)`, attached with
`Machine.AttachUART(n, dev)`); without one the line is idle. A device can declare its baud
rate (`SerialBaud`): at a rate more than 5% off nothing reaches it and the Next receives
framing errors, which is how speed detection by trial behaves. On the command line (window
or headless):

| Flag | Description |
|------|-------------|
| `--uart0-cmd "PROG ARGS"`, `--uart1-cmd ...` | Start PROG and connect its stdin/stdout, raw bytes, to the UART: what the emulated program transmits arrives on PROG's stdin, PROG's stdout arrives on the UART at the programmed baud rate; PROG's stderr goes to mzx's stderr. No shell is involved: the string is split into words (blanks; `'...'`, `"..."` and `\` quote) and run directly. This opens a channel between the emulated program and PROG and nothing more; name only programs you want it to talk to. The process ends with the run |
| `--uart0-baud N`, `--uart1-baud N` | The rate PROG's side runs at (default 0: any) |
| `--uart-wait MS` | When the Next has sent bytes and polls with nothing to receive and nothing left to send, wait up to MS ms of real time (default 2000) for PROG's output before emulated time goes on, once per burst: a host process is not "absent" just because the emulator outran it. The far end's processing time is therefore not part of the emulated time; the line time is |
| `--uart-log FILE` | One line per run of up to 16 bytes in one direction: frame, emulated seconds, `uartN`, `>` from the Next or `<` to it, hex and ASCII |
| `--type FRAME:TEXT` | Type text (headless): one key per character, capitals with CS, symbols with SS as on the Spectrum keyboard, `\n` for ENTER; `--type-rate HOLD/GAP` (default 4/6 frames) |

```bash
mzx-headless --model next --sdcard card.img --keys 160:SPACE --keys 200:DOWN --keys 210:ENTER \
  --type '300:.command args\n' --uart1-cmd "farend --opt" --uart-log uart.log --frames 900
```

A device is asked for its next byte when the line is free: straight after the previous byte,
at each access to a UART port and at each frame end, so a device that becomes ready while
the program does not touch the UART is seen at the next frame end at the latest.

#### Booting the system from an SD card image (`--sdcard`)

`--sdcard IMAGE` boots the real system from a card image (MBR + FAT16/FAT32, or a bare
FAT volume), as far as the system's own ROMs and files take it: on the distribution's
card this reaches the NextZXOS start menu, the browser, NextBASIC, and `.nex` files started
from the browser through the system's own loader.

The FPGA boot ROM and the firmware (`TBBLUE.FW`, "config mode") are not run. The model does
what the firmware's boot path does (firmware sources in the distribution repository,
`src/firmware/app/src/boot.c` `main`, `load_roms`, `init_registers`, `config.c`
`load_config`): it reads `machines/next/config.ini` (missing settings take the firmware
defaults) and `menu.ini` or else `menu.def`, takes the `default=` entry, loads that
entry's ROM file (4 x 16 KB for the Next/+3 personality) and DivMMC ROM from the card's
`machines/next/` (or from `--next-rom FILE` / `--divmmc-rom FILE` on the host), sets the
NextRegs the firmware sets (`$05`, `$06`, `$08`, `$09`, `$0A` incl. DivMMC automap, the port
enables `$82`-`$85`, the machine type in `$03`) and soft-resets into the machine. Not
reproduced: the boot screen and menu wait (the default entry is booted), the core version
check, the keymap upload (the model maps keys straight to the matrix), the Multiface ROM.
From the reset on only the system's code runs, on this hardware (`pkg/nextzx/boot.go`,
`paging.go`, `divmmc.go`, `sdcard.go`):

- ROM banking: four 16 KB ROMs selected by the machine type and ports `$7FFD`/`$1FFD`,
  NextReg `$8C` (ROM locks, alternate ROM for reads or writes); ports `$1FFD` (including the
  +3 all-RAM modes) and `$DFFD`, the `$7FFD` lock, NextReg `$8E`; `$8F` mapping mode 0 only.
- DivMMC: port `$E3` (conmem, mapram, bank), its 8 KB ROM and 128 KB RAM, automap at
  instruction fetch with the `$B8`-`$BB` entry points (instant/delayed, ROM3-only, `$3Dxx`,
  `$1FF8`-`$1FFF` unmap), RETN unmap; decided once per instruction from its first opcode byte.
- SPI: ports `$E7` (chip select) and `$EB` (data; a read returns the previous exchange and
  starts a new one, as the core's SPI master does). The card is an SDHC card in SPI mode
  (CMD0/1/8/9/10/12/13/16/17/18/24/25/55/58/59, ACMD13/23/41), read from the image on
  demand.
- NextReg `$02` soft reset (and hard reset = the firmware path again), `$03` timing/lock
  bits; the I2C lines read as an empty bus (no RTC); NextReg read-back of the palette
  (`$40`/`$41`/`$44`), clip windows (`$18`-`$1C`) and `$69`.

The image is opened read-only and never loaded whole. The system's writes go to an
in-memory overlay and are dropped at exit; `--sdcard-write` writes them to the image file
(use it only on a copy). `--sdcard` excludes `--nex`, `--dot`, `--snx`, `--run`, `--rom` and
`--sd`: the esxDOS `RST $08` traps are off, the system's own DivMMC ROM serves them. A
truncated image (shorter than its FAT volume) is reported when a needed file lies past
its end. `--keys FRAME:KEY[+KEY...][/HOLD]` (repeatable) holds keys for headless runs, e.g.
`--keys 120:SPACE --keys 250:DOWN --keys 300:ENTER` (matrix keys A-Z, 0-9, ENTER, SPACE, CS,
SS; extended keys UP, DOWN, LEFT, RIGHT, EDIT, BREAK, DELETE, EXTEND, ...; HOLD default 5
frames).

```bash
mzx-headless --model next --sdcard card.img --frames 500 \
  --keys 120:SPACE --keys 250:ENTER --dump-frames out --every 25
```

Measured on the distribution's files (NextZXOS 2.10a) on a 200 MB FAT32 image: frame 0
runs at 3.5 MHz, from frame 1 the system runs itself at 28 MHz (a `--speed` given on the
command line is overridden by the system at once); the first-boot welcome page is complete
at frame 82 (1.6 s); with SPACE pressed at frame 120 the start menu is complete at frame 141.
Headless, 300 frames of this boot take about 1.3 s on a desktop machine. `pkg/mzxmobile` has
`Emu.BootSDCard(path)`.

CPU speed (NextReg `$07`, `--speed`): the frame is 70908 T at 3.5 MHz and 2x, 4x, 8x that at
7, 14 and 28 MHz, and instructions take their nominal T-states at every speed. A 35 T busy
loop on a real Next (issue 3 board, core 3.3.3) runs 2014 / 4040 / 8092 / 16196 passes per
frame at 3.5 / 7 / 14 / 28 MHz, exactly 2x per step, so the model charges no CPU wait state
at 28 MHz (`pkg/nextzx/speed28_test.go` checks those counts within 1 %). The core does raise a
one-clock wait pulse on 28 MHz memory reads (`zxnext.vhd`, `sram_wait_n`); the zxnDMA feels it
in a 2-clock read cycle (above), the CPU does not measurably. `--cpu-wait28`
(`Machine.CPUReadWait28`) restores the earlier model, one wait per CPU read cycle at 28 MHz
(the same loop: 13191 passes, 81 %), for comparison. Untested on hardware: loops in other
memory regions (bank 5, page 14) and loops dominated by data reads.

`--sd-rate N` charges N bytes per second of emulated time for the esxDOS reads and writes of
`--sd DIR` (default 0: no time). esxDOS file reads on a real Next measured 437000 to 730000
bytes per second depending on block size and card, so a value in that range times streaming
code realistically.

`mzx --model next --help`
lists all its flags (`--nex`, `--dot`, `--snx`, `--run`, `--load`, `--load-page`, `--frames N`, `--screenshot`,
`--dump-frames`, `--wide`, `--until-halt`, `--video`, `--sd`, ...). The per-frame profile, the
snapshot dump and the unmodelled-access trace:

| Flag | Description |
|------|-------------|
| `--profile FILE.jsonl` | One JSON line per frame (schema below); max/mean of each column on stderr at the end |
| `--profile-tag-port N` | Tag port, default `$CF` (not decoded by the model). `N <= $FF` matches the low address byte, larger `N` all 16 bits |
| `--profile-fbcrc ula\|render` | `ula` (default): CRC of the 6912 bytes of ULA bitmap + attributes of bank 5, or bank 7 when port `$7FFD` bit 3 selects the shadow screen. `render`: CRC of the rendered 320x256 RGBA frame |
| `--snap N` | After frame N (counted from 0), dump RAM, NextRegs and CPU registers to a directory |
| `--snap-dir DIR` | Snapshot directory (default `snap_N`) |
| `--nrlog FILE` | One text line per NextReg write the program makes, streamed: `frame line t reg val pc src` (frame from 0; line as `$1E`/`$1F` read it; t in 3.5 MHz T from the frame interrupt; reg, val, pc in hex; src `port`, `nextreg`, `copper` with pc = the MOVE's index, or `dma`). Loader writes are not logged (`pkg/nextzx/nrlog.go`) |
| `--nrlog-frames FROM-TO` | With `--nrlog`: only frames FROM..TO (inclusive, either end optional) |
| `--trace-unmodelled` | After the run, list the NextRegs and ports the program used that the model ignores (writes, reads, first frame), the UARTs' baud rate, frame and device when not at power-on state, whether hardware IM2, ULANext and the beeper were used, LoRes enables, Timex screen mode selections, and the CTC channels' ZC/TO counts: a quick first look at why a program written for the real machine misbehaves |

Profile line (all T-states are CPU T-states at the frame's speed):

```json
{"frame":3,"t_total":70908,"t_isr":48,"t_halt":70844,"t_main":16,"int_lost":0,"int_late":2,"fbcrc":"74ce8394","tags":{"7":16}}
```

| Key | Meaning |
|-----|---------|
| `frame` | Frame number, from 0 |
| `t_total` | Frame length; always `t_isr + t_halt + t_main` (an instruction crossing the frame end is split, the remainder goes to the next frame) |
| `t_isr` | From the interrupt acknowledge to the end of the RET/RETI/RETN (or taken RET cc) that pops the return address the acknowledge pushed. SP is recorded at each acknowledge, so nested handlers are counted once; a handler that leaves without such a return stays open |
| `t_halt` | HALT repetitions outside handlers (the first execution of the HALT counts as main time) |
| `t_main` | The rest |
| `int_lost` | Interrupt pulses not taken: IFF1 = 0 for the whole pulse, or replaced by a new pulse first |
| `int_late` | T from the frame start to the acknowledge of the frame (ULA) interrupt; `-1` when it was not taken in this frame |
| `fbcrc` | CRC-32 (IEEE) of the shown screen at the frame end, 8 hex digits (see `--profile-fbcrc`) |
| `tags` | Main T per tag, present once the program has written to the tag port. The byte written selects the tag for the main-loop instructions that start after it (tag 0 before the first write); handler and halt time are not split by tag |

Call profile and marks (`pkg/nextzx/profile_events.go`; headless, with or without `--profile`):

| Flag | Description |
|------|-------------|
| `--profile-call NAME=ADDR[@PAGE][:CAP]` | Profile the routine entered at hex `ADDR` (repeatable) |
| `--profile-mark NAME=ADDR[@PAGE][:CAP]` | Record every pass of PC through `ADDR` (repeatable) |
| `--profile-events FILE.jsonl` | Stream the call and mark records as JSON lines while running (64 KB buffer, flushed at every frame end). Without it nothing per record is kept: aggregates only |
| `--profile-frames FROM-TO` | Write only records whose exit frame (calls) or frame (marks) lies in `FROM..TO` (inclusive; `N-`, `-N`, `N` also accepted). Aggregates still cover the whole run; the summary counts records written and filtered |
| `--profile-summary FILE.json` | The aggregates as one JSON document (they are also printed to stderr) |

`@PAGE` (decimal, or hex with `$`/`0x`/`#`): the address only counts while MMU slot
`ADDR/$2000` holds that 8 KB page, so overlays at one address can be told apart; without it
the address alone is matched. `:CAP` samples a value into the record's `val` field, at the
call's entry or the mark's hit: `A B C D E H L BC DE HL IX IY` or `(HEX)` for the byte at that
address (read through the current mapping, no timing effect). Library use: `Profiler.AddCall`,
`AddMark` (with `ParseWatch`), `Events` (an `io.Writer`), `SetEventFrames`, `Finish`, `Summary`,
`Err`. Cost: with no call or mark nothing changes; with them, one bitset test per instruction
plus one SP compare while a profiled call is open.

Semantics (all T are CPU T-states as executed, across `NextReg $07` speed changes):

- An address is reached when PC is at it at an instruction boundary (not during HALT repetition
  or while the DMA holds the bus).
- A **call** starts when PC reaches its entry outside an interrupt handler (the `t_isr`
  tracking above). SP then is the entry SP; the word there is the return address. It
  **returns** when SP = entry SP + 2 and PC equals the word at the entry SP (RET, RET cc,
  RETI/RETN, POP + JP (HL); a return address changed in place still counts).
- **Abandoned**: SP rises more than 2 above the entry SP (JP out after dropping the frame,
  `LD SP`); or the return slot was popped (SP above the entry SP without returning) and then the
  same entry is reached at the same SP, or another profiled entry at or below the entry SP while
  the slot no longer holds the return address; or the slot was overwritten while SP sits on it.
  Abandoned calls are written as records and counted, not aggregated.
- **Loop head**: the open call's entry reached again at the same SP, with the same return address
  and its slot not popped, is counted as `reentered` and opens nothing. A deeper SP nests
  (recursion, or another profiled routine inside).
- **Open**: calls still running at the end of the run are written with status `open`.
- At most 1024 calls are open; past that the run stops with an error.
- Entries reached inside a handler are skipped and counted (`skipped_isr`); profile a handler
  with the per-frame `t_isr`. SP is not examined while a handler is open. Marks count
  everywhere and record whether they were inside a handler.
- `t_isr` of a call: handler T between entry and exit (acknowledge included). `t_excl` =
  `t_incl - t_isr`; nested profiled calls are **not** subtracted. `t_self` = `t_excl` minus the
  `t_excl` of the profiled calls that nested directly inside and ended before it.
- `frame*` are machine frame numbers (`Machine.Frames`); `t_*` within the frame, `abs_t*` since
  the profiler was attached (monotonic).

With `--profile-call` the `--profile` lines gain `"calls":{"NAME":{"n":N,"max_excl":T}}`: the
calls that returned in that frame and their largest `t_excl`. Without call options the per-frame
file is unchanged (marks alone do not change it).

Events file (`--profile-events`), one JSON object per line; the first line is the header:

```json
{"type":"header","format":"mzx-next-events/1","t_unit":"cpu"}
{"type":"call","name":"f","status":"ret","depth":0,"frame_in":0,"t_in":21,"frame_out":0,"t_out":163,"abs_t_in":21,"abs_t_out":163,"t_incl":142,"t_isr":0,"t_excl":142,"t_self":142,"val":5}
{"type":"mark","name":"m","frame":0,"t":30,"abs_t":30,"isr":false,"val":90}
```

`status` is `ret`, `abandoned` or `open`; `depth` is the number of profiled calls still open
around it; `val` only with a capture. Records come in the order they close (a nested call
before its caller).

Summary (`--profile-summary`):

```json
{
  "format": "mzx-next-profile-summary/1",
  "frames": 3, "abs_t": 212724,
  "records_written": 1650, "records_filtered": 3300,
  "max_depth": 1, "error": "only when the run failed",
  "calls": [{"name": "f", "addr": 36864, "page": 20,
             "count": 4945, "abandoned": 0, "open": 1, "skipped_isr": 0, "reentered": 0,
             "excl": {"min": 14, "max": 14, "sum": 69230, "mean": 14.0, "max_frame_in": 0, "max_frame_out": 0},
             "incl": {...}, "self": {...}}],
  "marks": [{"name": "m", "addr": 32771, "count": 4946, "in_isr": 0, "first_frame": 0, "last_frame": 2}]
}
```

`count`, `min`, `max`, `sum`, `mean` cover returned calls; `max_frame_in`/`max_frame_out` are the
entry and exit frames of the call with the maximum. `page` only with a page qualifier.
`first_frame`/`last_frame` are meaningful when `count` > 0. Memory is constant per name.

Snapshot directory (`--snap N`):

| File | Contents |
|------|----------|
| `ram.bin` | 224 x 8 KB RAM pages (1835008 bytes), page p at offset p*8192 |
| `nextregs.bin` | 256 bytes: the last value written to each Next register |
| `state.json` | `format` (`"mzx-next-snap/1"`), `frames` (frames run: N+1), `cpu` (`af bc de hl af_ bc_ de_ hl_ ix iy sp pc i r iff1 iff2 im halted tstates`), `mmu` (8 pages), `port_7ffd`, `port_123b`, `border`; decimal numbers |

ROM, palettes, copper, sprites and sound state are not dumped. `nextzx.ReadSnapshot` and
`Machine.RestoreSnapshot` read a directory back.

TODO: the 48K/128K/Pentagon headless path (`pkg/spectrum`) has its own frame loop with
contention and a separate code profiler; `--profile` is not wired there yet.

---

## Initialization Order

```
1. Create machine (model selection, ROM loading)
2. Audio setup (disable beeper/AY per flags)
3. Load snapshot (--snapshot)
4. Apply --load files (raw binary → memory)       ← NEW
5. Apply --set registers (CPU state)               ← NEW
6. Install tape/disk traps (--tap, --trd, --scl)
7. Auto-load from tape (if no snapshot)
8. Console capture (--console)
9. BASIC execution (--exec)
10. Keystroke injection (--type)
11. Headless capture OR interactive window
```

Steps 4-5 happen after snapshot but before tape/disk, so `--load`+`--set` can fully control execution without ROM involvement.

---

## Typical Usage

```bash
# Interactive Spectrum
mzx

# Load and run a tape
mzx --tap game.tap

# Load compiled MinZ binary directly (long form)
mzx --load program.bin@8000 --set PC=8000,SP=FFFF,DI

# Load and run (shortcut — same thing)
mzx --run program.bin@8000

# Headless screenshot of a tape program
mzx --tap demo.tap --screenshot demo.png --frames 500

# Capture specific frames from a demo
mzx --tap demo.tap --dump-keyframes frames/ --frames 100..500 --skip

# Boot a TR-DOS disk (RUN "boot"), instant or honest disk timing
mzx --model pentagon --trd disk.trd
mzx --model pentagon --scl disk.scl --trd-timing honest

# 128K with disk image, one CODE file loaded to an address
mzx --model pentagon --trd game.trd --trd-load "GAME:C:32768"

# Load binary into specific 128K RAM page
mzx --model pentagon --load data.bin@C000:3 --set PC=8000
```

---

## File Structure

```
minzc/cmd/mzx/
├── main.go          # CLI, Game loop, flag parsing, headless capture
├── suppress_*.go    # stderr suppression (macOS CAMetalLayer warnings)
└── roms/
    └── 48.rom       # Embedded 48K ROM

minzc/pkg/spectrum/
├── machine.go       # Machine orchestrator, frame execution, PC and exec traps
├── cpu.go           # CPUCore interface + RemogattoAdapter
├── memory.go        # 64KB + 128K paging + contention
├── ula.go           # Video rendering (T-state accurate)
├── ula_timing.go    # Contention tables per model
├── ports.go         # I/O port dispatch
├── beeper.go        # 1-bit audio
├── ay.go            # AY-3-8912 sound chip
├── tape_signal.go   # Real-time tape audio provider
└── formats/
    ├── tap.go       # .tap tape loading + traps
    ├── trd.go       # .trd image, write-back, legacy $3D13 sector API
    ├── trdos.go     # TR-DOS emulation attached to a machine, RUN "boot"
    ├── sna.go       # .sna snapshot format (48K + 128K)
    ├── sna_test.go  # SNA roundtrip tests (48K, 128K, collision, cross-machine)
    ├── console.go   # BASIC output capture
    └── basic.go     # BASIC tokenizer + exec

minzc/pkg/spectrum/trdos/   # TR-DOS high-level emulation (no ROM code)
├── image.go         # TRD/SCL images, catalogue, files, sectors
├── hle.go           # DOS paging state, memory layout, RUN "boot"
├── command.go       # #3D03 commands from BASIC
├── functions.go     # #3D13 function table
├── romcalls.go      # contracts of ROM routines reached through #3D2F
└── wd1793.go        # controller model: seek, rotation, lost data
```

---

## SNA Snapshot Format

Two variants, auto-detected by file size:

### 48K (.sna) — 49179 bytes
```
Offset  Size    Content
0       27      Register header (I, HL', DE', BC', AF', HL, DE, BC, IY, IX, IFF2, R, AF, SP, IM, Border)
27      49152   RAM dump ($4000-$FFFF: pages 5, 2, PageHi)
```
PC is pushed onto the stack (SP-=2 in header). On load, PC is popped.

### 128K (.sna) — 131103 bytes
```
Offset  Size    Content
0       27      Register header (same as 48K)
27      49152   RAM dump ($4000-$FFFF: pages 5, 2, PageHi)
49179   2       PC (not on stack)
49181   1       Port $7FFD state (paging register)
49182   1       TR-DOS ROM flag
49183   81920   5 extra RAM pages (16384 each, ascending order, skipping 5/2/PageHi)
```

All 8 RAM pages are preserved. Paging state (RAM page at $C000, screen page, ROM page) is fully restored.
