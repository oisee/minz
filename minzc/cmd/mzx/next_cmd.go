package main

// --model next: headless ZX Spectrum Next subset (pkg/nextzx). Shared by the
// graphical and the headless build; there is no window for this model yet.

import (
	"bufio"
	"flag"
	"fmt"
	"image"
	"image/png"
	"log"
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

const nextUsage = `mzx --model next: headless ZX Spectrum Next subset

  --nex FILE              load a .nex (Layer 2 / ULA loading screens, file handle option) and start it
  --run FILE@ADDR         load a binary through the reset MMU and start at ADDR (DI, SP=$BFFE)
  --load FILE@ADDR        load a binary through the current MMU (repeatable)
  --load-page FILE@PAGE   load into consecutive 8 KB pages from PAGE (repeatable)
  --rom FILE              16 KB ROM for slots 0-1 (default: none, reads $FF)
  --frames N              frames to run (50 Hz; default 50)
  --screenshot FILE.png   save the last frame
  --dump-frames DIR       save frames as PNG (see --every, --from)
  --every K               with --dump-frames: every K-th frame (default 1)
  --from N                with --dump-frames: first frame to save (default 0)
  --wav FILE.wav          write the mixed TurboSound output (44.1 kHz stereo)
  --psg PREFIX            write PREFIX_chipN.psg for each AY that was written
  --stats                 print frame count, CPU speed, Layer 2 state, last PC
  --until-halt            stop at HALT with interrupts disabled and print the T-states used
                          (at the speed set by --speed or by the program)
  --speed N               start at CPU speed N (0-3 = 3.5/7/14/28 MHz)
  --peek ADDR:LEN         print LEN bytes at ADDR (current mapping) after the run (repeatable)
  --video NAME            video timing: vga50 (default, 128K geometry 228x311),
                          vga50-48k (224x312), pentagon (224x320), vga60 (228x264),
                          vga60-48k (224x264), hdmi50 (core 2.x HDMI, 216x312)
  --sd DIR                serve esxDOS file calls (RST $08) from DIR, read-only
  --sd-write              allow the esxDOS calls to create and write files in DIR
  --sd-rate N             charge N bytes/second for esxDOS reads/writes (default 0 = unlimited)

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
  --snap N                after frame N (counted from 0) write RAM, NextRegs and CPU registers
                          to the --snap-dir directory: ram.bin (224 x 8 KB pages, page p at
                          p*8192), nextregs.bin (256 bytes), state.json (CPU, MMU, ports)
  --snap-dir DIR          snapshot directory (default snap_N)

Modelled: Z80N, 8K MMU, CPU speed + 28 MHz wait state, frame and line
interrupts, per-scanline rendering (row resolution), copper (cycle timing,
line offset), Layer 2 (256x192x8, 320x256x8, 640x256x4 left pixels) with
scroll, clip and the $123B memory mapping, sprites (128, 4/8-bit patterns,
attribute mirror registers, mirror/rotate, scale, relative sprites, clip,
priority, per-line cycle budget), tilemap (40x32 and 80x32, attributes,
text and 512-tile modes, scroll, clip), layer order $15, blend modes and
stencil, global transparency and fallback colour, all palettes, ULA screen,
esxDOS file traps, .nex loading as the official loader does it (28 MHz,
register reset), TurboSound Next (3 x AY at 1.75 MHz). Not modelled: zxnDMA,
contention, hardware IM2, ULANext/ULA+/LoRes/Timex modes, NextZXOS beyond
the file calls, sub-row raster effects. Checked against the Next
documentation and the official FPGA core sources; what they leave open is
marked UNVERIFIED in the pkg/nextzx sources.
`

func runNext(args []string) {
	fs := flag.NewFlagSet("mzx-next", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, nextUsage) }
	fs.String("model", "next", "")
	nex := fs.String("nex", "", "")
	runF := fs.String("run", "", "")
	var loads, pageLoads multiFlag
	fs.Var(&loads, "load", "")
	fs.Var(&pageLoads, "load-page", "")
	rom := fs.String("rom", "", "")
	frames := fs.Int("frames", 50, "")
	shot := fs.String("screenshot", "", "")
	dump := fs.String("dump-frames", "", "")
	every := fs.Int("every", 1, "")
	from := fs.Int("from", 0, "")
	wav := fs.String("wav", "", "")
	psg := fs.String("psg", "", "")
	stats := fs.Bool("stats", false, "")
	untilHalt := fs.Bool("until-halt", false, "")
	speed := fs.Int("speed", 0, "")
	var peeks multiFlag
	fs.Var(&peeks, "peek", "")
	video := fs.String("video", nextzx.DefaultTiming, "")
	sd := fs.String("sd", "", "")
	sdWrite := fs.Bool("sd-write", false, "")
	sdRate := fs.Float64("sd-rate", 0, "")
	profile := fs.String("profile", "", "")
	tagPort := fs.String("profile-tag-port", "", "")
	fbcrc := fs.String("profile-fbcrc", "ula", "")
	snap := fs.Int("snap", -1, "")
	snapDir := fs.String("snap-dir", "", "")
	fs.Parse(args)

	m := nextzx.New()
	defer m.Close()
	if err := m.SetTiming(*video); err != nil {
		log.Fatal(err)
	}
	if *sd != "" {
		if err := m.AttachSD(*sd, *sdWrite); err != nil {
			log.Fatal(err)
		}
		m.SetSDRate(*sdRate)
	} else if *sdWrite || *sdRate != 0 {
		log.Fatal("--sd-write and --sd-rate need --sd DIR")
	}
	if *rom != "" {
		b, err := os.ReadFile(*rom)
		if err != nil {
			log.Fatal(err)
		}
		m.LoadROM(b)
	}
	split := func(s string) (string, int) {
		i := strings.LastIndex(s, "@")
		if i < 0 {
			log.Fatalf("%q: want FILE@NUMBER", s)
		}
		v := s[i+1:]
		base := 10
		if strings.HasPrefix(v, "$") || strings.HasPrefix(v, "0x") || strings.HasPrefix(v, "#") {
			v = strings.TrimLeft(strings.TrimPrefix(v, "0x"), "$#")
			base = 16
		}
		n, err := strconv.ParseInt(v, base, 32)
		if err != nil {
			log.Fatalf("%q: %v", s, err)
		}
		return s[:i], int(n)
	}
	read := func(f string) []byte {
		b, err := os.ReadFile(f)
		if err != nil {
			log.Fatal(err)
		}
		return b
	}
	for _, l := range pageLoads {
		f, p := split(l)
		b := read(f)
		if p+(len(b)+nextzx.PageSize-1)/nextzx.PageSize > nextzx.NumPages {
			log.Fatalf("%s does not fit from page %d", f, p)
		}
		m.LoadPages(p, b)
	}
	for _, l := range loads {
		f, a := split(l)
		m.Load(uint16(a), read(f))
	}
	switch {
	case *nex != "":
		if err := m.LoadNEX(read(*nex)); err != nil {
			log.Fatal(err)
		}
	case *runF != "":
		f, a := split(*runF)
		m.Load(uint16(a), read(f))
		m.CPU.SetPC(uint16(a))
		m.CPU.SetSP(0xBFFE)
		m.CPU.IFF1, m.CPU.IFF2 = 0, 0
	default:
		fs.Usage()
		os.Exit(2)
	}
	m.SetNextReg(0x07, byte(*speed&3))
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
	if *snapDir != "" && *snap < 0 {
		log.Fatal("--snap-dir needs --snap N")
	}
	if *snap >= *frames {
		log.Fatalf("--snap %d: only %d frames are run (--frames)", *snap, *frames)
	}
	var line []byte
	for i := 0; i < *frames; i++ {
		m.RunFrame()
		if prof != nil {
			line = append(prof.Last.AppendJSON(line[:0]), '\n')
			if _, err := profOut.Write(line); err != nil {
				log.Fatal(err)
			}
			summary.Add(prof.Last)
		}
		if *dump != "" && i >= *from && (i-*from)%*every == 0 {
			savePNG(filepath.Join(*dump, fmt.Sprintf("frame_%05d.png", i)), m.Framebuffer())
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
	if prof != nil {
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
		savePNG(*shot, m.Framebuffer())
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
}

func savePNG(path string, rgba []byte) {
	img := &image.RGBA{Pix: append([]byte(nil), rgba...), Stride: nextzx.ScreenW * 4,
		Rect: image.Rect(0, 0, nextzx.ScreenW, nextzx.ScreenH)}
	f, err := os.Create(path)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		log.Fatal(err)
	}
}
