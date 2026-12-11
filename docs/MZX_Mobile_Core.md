# MZX Mobile Core

`minzc/pkg/mzxmobile` wraps the ZX Spectrum Next model (`minzc/pkg/nextzx`)
behind an API that `gomobile bind` can export to Swift / Objective-C. It has
no windowing, audio or cgo dependency of its own: the host app paces frames,
presents the picture and plays the audio.

```bash
cd minzc
go list -deps ./pkg/mzxmobile | grep -i -E 'ebiten|oto|glfw|purego'   # prints nothing
go test ./pkg/mzxmobile/
```

## API

All methods are on `*Emu`; Swift sees them as `MzxmobileEmu` methods
(gomobile prefixes the package name).

| Go | Purpose |
|----|---------|
| `NewNext() *Emu` | A Next after reset, no program, no ROM (slots 0-1 read `$FF`). |
| `LoadROM(data []byte) error` | Optional 16 KB ROM for slots 0-1, kept across loads. None is built in. |
| `LoadFile(name string, data []byte) error` | Start a program on a fresh machine, by extension: `.nex`, `.snx`, `.sna` (loaded as `.snx`, the machine stays in Next mode), `.dot` (no arguments). On error the old machine keeps running. |
| `LoadBuiltinTest()` | A hand-assembled test program: striped coloured screen, cycling border, a beeper tone of about 1.86 kHz, the key matrix stored at `BuiltinKeyAddr` (`$9000`). Needs no ROM. |
| `Reset() error` | Start the last program again on a fresh machine. |
| `RunFrame()`, `RunFrames(n int)` | Run one (n) video frames; each queues one frame of audio. |
| `FramesRun() int64` | Frames since the program started. |
| `FrameRateHz() float64` | The machine's frame rate (about 49.4 Hz at the default timing). |
| `Model() string`, `Program() string` | Status text; `"builtin"`, `"nex"`, `"snx"`, `"dot"` or `""`. |
| `FrameWidth() int`, `FrameHeight() int` | 320 x 256 (256 x 192 screen plus border). |
| `CopyFrameRGBA(dst []byte) int` | Copy the last frame (RGBA, 4 bytes per pixel, rows top to bottom) into `dst`. |
| `FrameRGBA() []byte` | The same as a new slice. |
| `SetWideOutput(on bool)` | Turn the 640x256 output on or off (default off, no cost while off; kept across `Reset` and loads). The 80x32 tilemap and Layer 2 640x256 are 640 pixels wide: the 320-wide frame shows the left pixel of each pair, the wide frame both. |
| `WideActive() bool` | The last frame showed a 640-wide source (false while the wide output is off): draw the wide frame, in the same rectangle as the 320-wide one, instead of the normal frame. |
| `WideFrameWidth() int` | 640 (height: `FrameHeight`). |
| `CopyWideFrame(dst []byte) int` | Copy the last frame at 640x256 (RGBA, rows top to bottom) into `dst`; with the wide output off, the 320-wide frame with every pixel doubled. |
| `WideFrameRGBA() []byte` | The same as a new slice (for Swift hosts, as `FrameRGBA`). |
| `AudioSampleRate() int` | 44100. |
| `ReadAudio(dst []byte) int` | Move queued audio into `dst`: interleaved stereo 16-bit little-endian PCM, returns bytes written (multiple of 4). |
| `TakeAudio(maxBytes int) []byte` | The same as a new slice (`maxBytes <= 0`: everything queued). |
| `AudioBuffered() int` | Queued PCM bytes. |
| `SetKey(row, bit int, down bool)`, `ReleaseKeys()` | The 8 x 5 key matrix (row 0 = CAPS SHIFT Z X C V ... row 7 = SPACE, SYMBOL SHIFT, M, N, B). |
| `SetExtendedKeys(mask int)` | The Next's extra keys (`ExtUp`, `ExtLeft`, `ExtDelete`, ...). |
| `MouseMove(dx, dy int)`, `MouseButtons(b int)` | The Kempston mouse. |
| `Registers() *Registers`, `RegistersText() string` | CPU registers (PC, SP, AF ... IFF1/2, IM, halted, speed, MMU0-7) as int fields. |
| `Peek(addr int) int`, `ReadMemory(addr, n int) []byte` | Memory as the CPU sees it now, no side effects. |
| `Disassemble(addr, count int) string` | Z80 / Z80N disassembly, one instruction per line. |
| `NextReg(r int) int` | Last value written to a Next register. |

Constants: `BytesPerAudioFrame` (3528 = 882 stereo samples), `AudioBufferFrames`
(25), `BuiltinOrigin`, `BuiltinKeyAddr`, `Ext*`.

Not offered: a Kempston *joystick* (the core does not model one; the
Kempston mouse is modelled), save states, the SD card / esxDOS directory
(the core's `AttachSD` takes a host directory; a mobile host would need a
sandboxed path, left for later), pausing (the host stops calling
`RunFrame`).

## Threading

Every method takes an internal mutex, so concurrent calls cannot corrupt the
machine, but call the core from **one serial queue**: run a frame, copy the
picture and the audio out, apply queued input, repeat. Do not call it from
the audio render callback; drain `ReadAudio` on the emulation queue into the
host's own ring buffer instead.

## Pacing and audio

The core renders `SampleRate/50` samples per frame whatever the video timing,
so a host that paces frames at exactly 50 Hz consumes audio at exactly 44100
samples per second (the machine then runs about 1.3% faster than its own
49.4 Hz frame rate). `ReadAudio` keeps at most `AudioBufferFrames` frames
(half a second); when the host does not drain it, the oldest audio is
dropped.

## Copying the frame across the binding

Under gomobile a `[]byte` **result** is copied into a new `NSData` on every
call (one copy plus an allocation). A `[]byte` **argument** is handed to Go
without a copy only when the object passed is an `NSMutableData`; otherwise
Go gets a private copy and its writes are lost.

Measured on the iOS Simulator (Apple silicon host, 500 calls each, 327680
bytes per frame):

| Call from Swift | Time per call |
|-----------------|---------------|
| `emu.frameRGBA()` (returned `Data`) | 0.098 ms |
| `emu.copyFrameRGBA(nsMutableData as Data)` | 0.017 ms, writes visible to Swift |

The second form works today only because Swift's bridging of `Data` hands
the original `NSMutableData` back to Objective-C; Swift does not promise
that. At 50 frames a second the returned-slice form costs about 5 ms of CPU
per second, so Swift hosts should use `FrameRGBA()` and `TakeAudio()`, and
keep `CopyFrameRGBA` / `ReadAudio` for Go and Objective-C callers.

Emulation cost, for scale: the built-in test program takes about 2.0 ms per
frame at 3.5 MHz and 3.1 ms at 28 MHz on an Apple silicon desktop
(`go test -bench . ./pkg/mzxmobile/`), and about 2.2 ms per frame in the
iOS Simulator on the same host.

## Producing the xcframework

`gomobile bind` needs `golang.org/x/mobile` in the go.mod of the module it
runs in. To keep this module's go.mod unchanged, run it from a small
separate module that requires this one through a `replace`:

```bash
go install golang.org/x/mobile/cmd/gomobile@latest golang.org/x/mobile/cmd/gobind@latest
mkdir bind && cd bind
go mod init example.invalid/mzxbind
go mod edit -require=github.com/minz/minzc@v0.0.0 -replace=github.com/minz/minzc=/path/to/minzc
cat > tools.go <<'EOF'
//go:build tools
package mzxbind
import (
	_ "github.com/minz/minzc/pkg/mzxmobile"
	_ "golang.org/x/mobile/bind"
)
EOF
go get golang.org/x/mobile/bind && go mod tidy
gomobile bind -target=ios,iossimulator -o MZXCore.xcframework github.com/minz/minzc/pkg/mzxmobile
```

The result holds the device (arm64) and simulator (arm64, x86_64) slices.
The framework module is named after the output (`import MZXCore` in
Swift); the Objective-C names carry the package prefix (`MzxmobileEmu`,
`MzxmobileNewNext()`, `MzxmobileExtUp`). Exported constants arrive as
`int64_t` (`Int64` in Swift). The framework is a static library: link it,
do not embed it.
