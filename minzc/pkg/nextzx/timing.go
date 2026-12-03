package nextzx

import (
	"fmt"
	"sort"
	"strings"
)

// VideoTiming is the frame geometry of one Next video mode. All T-state
// counts are at 3.5 MHz (CPU speed 0); at 7/14/28 MHz each is multiplied by
// 2/4/8.
//
// The frame starts at the ULA (frame) interrupt: frame time 0. Display row 0
// of the 256x192 area shows its first pixel at frame time Pixel0T() =
// FirstLine*LineT + PixelT; row r starts LineT later per row. The 320x256
// window used for Layer 2 320x256, the tilemap, sprites and the border starts
// 32 rows earlier and 32 pixels to the left. Two pixels pass per T-state.
type VideoTiming struct {
	Name      string
	LineT     int     // T-states per line
	Lines     int     // lines per frame
	FirstLine int     // whole lines from the interrupt to display row 0
	PixelT    int     // T-states from that line's start to the first pixel
	ClockHz   float64 // CPU clock at speed 0, for converting rates into T-states
	IntT      int     // length of the interrupt pulse in CPU cycles
	Note      string
}

// Pixel0T is the frame time (3.5 MHz T) of the first pixel of display row 0.
func (v VideoTiming) Pixel0T() int { return v.FirstLine*v.LineT + v.PixelT }

// FrameT35 is the frame length of the default timing (VGA 50 Hz, 128K
// geometry) in T-states at 3.5 MHz.
const FrameT35 = 228 * 311

// Timings are the selectable video timings. DefaultTiming names the default.
//
// Source: official FPGA core, cores/zxnext/src/video/zxula_timing.vhd
// (commit b047011d, 2025-11-06), which counts 7 MHz pixels: 48K 448 per line
// x 312 lines (60 Hz: 264), 128K 456 x 311 (60 Hz: 264), Pentagon 448 x 320.
// The interrupt is at (line, pixel) 48K (0, 116), 128K (1, 128) [+3: 126],
// Pentagon (319, 439); display row 0 begins at line 64 (60 Hz: 40, Pentagon
// 80), pixel 128 (128K: 136). That gives the T-states from the interrupt to
// the first display pixel used below: 48K 14342, 128K 14368, Pentagon 17988
// (17988.5), 48K 60 Hz 8966, 128K 60 Hz 9124. The pulse lasts 32 CPU cycles
// on 48K/+3 timing and 36 on 128K/Pentagon (zxnext.vhd, "pulsed interrupt").
// The refresh-rate page of wiki.specnext.dev agrees on 224x312, 228x311 and
// 224x320 for VGA 50 Hz.
//
// HDMI: core 3.x does not change the machine timing for HDMI; it scales the
// selected machine's frame into a 27 MHz HDMI raster (zxnext_top_issue5.vhd:
// "vga-0 & vga-1 also produce hdmi"). The "hdmi50" timing is the core 2.x
// HDMI mode documented in COPPER-v0.1c.TXT (tbblue docs/extra-hw/copper):
// 216 T x 312 lines with a 27 MHz master clock (CPU 3.375 MHz) and the ULA
// interrupt on copper line 256, i.e. 56 lines before display row 0.
// UNVERIFIED: the position of the interrupt inside that line on core 2.x
// (taken as the start of the line, PixelT 0).
var Timings = map[string]VideoTiming{
	"vga50": {Name: "vga50", LineT: 228, Lines: 311, FirstLine: 63, PixelT: 4, ClockHz: 3500000, IntT: 36,
		Note: "VGA 50 Hz, 128K geometry (default)"},
	"vga50-48k": {Name: "vga50-48k", LineT: 224, Lines: 312, FirstLine: 64, PixelT: 6, ClockHz: 3500000, IntT: 32,
		Note: "VGA 50 Hz, 48K geometry"},
	"pentagon": {Name: "pentagon", LineT: 224, Lines: 320, FirstLine: 80, PixelT: 68, ClockHz: 3500000, IntT: 36,
		Note: "VGA 50 Hz, Pentagon geometry"},
	"vga60": {Name: "vga60", LineT: 228, Lines: 264, FirstLine: 40, PixelT: 4, ClockHz: 3500000, IntT: 36,
		Note: "VGA 60 Hz, 128K geometry"},
	"vga60-48k": {Name: "vga60-48k", LineT: 224, Lines: 264, FirstLine: 40, PixelT: 6, ClockHz: 3500000, IntT: 32,
		Note: "VGA 60 Hz, 48K geometry"},
	"hdmi50": {Name: "hdmi50", LineT: 216, Lines: 312, FirstLine: 56, ClockHz: 3375000, IntT: 32,
		Note: "HDMI 50 Hz of core 2.x (216x312, 27 MHz master clock); core 3.x keeps the machine timing on HDMI"},
}

// DefaultTiming is the timing New uses. It keeps the frame length of the
// first version of this package (70908 T).
const DefaultTiming = "vga50"

// TimingNames lists the timing names in a stable order.
func TimingNames() []string {
	var n []string
	for k := range Timings {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// SetTiming selects a video timing by name. It takes effect at the next frame.
func (m *Machine) SetTiming(name string) error {
	t, ok := Timings[name]
	if !ok {
		return fmt.Errorf("unknown video timing %q (have %s)", name, strings.Join(TimingNames(), ", "))
	}
	m.timing = t
	return nil
}

// Timing returns the selected video timing.
func (m *Machine) Timing() VideoTiming { return m.timing }

// frameBaseT is the frame length in T-states at 3.5 MHz.
func (m *Machine) frameBaseT() int { return m.timing.LineT * m.timing.Lines }

// rowT is the frame time (3.5 MHz T) at which window row y (0-255) is
// rendered: the first pixel of the 256-pixel area on that row. The row's
// first 320-window pixel is displayed 16 T earlier; a row is rendered with
// the state in effect at pixel 0 of the 256-pixel area.
func (m *Machine) rowT(y int) int { return m.timing.Pixel0T() + (y-32)*m.timing.LineT }

// cuLineStartT is the frame time of the first display pixel position of
// copper line v (with the $64 offset applied), or -1 if line v does not occur.
//
// The copper's vertical counter is 0 on display row 0 unless NextReg $64
// holds an offset: it is loaded with the offset at display row 0 and wraps
// to 0 after the last line (nextreg.txt $64; zxula_timing.vhd "copper offset
// vertical counter"). A line that falls after the frame end wraps to the
// start of the frame (the frame is periodic).
func (m *Machine) cuLineStartT(v int) int {
	tm := m.timing
	if v >= tm.Lines {
		return -1
	}
	r := ((v-int(m.Regs[0x64]))%tm.Lines + tm.Lines) % tm.Lines
	t := tm.Pixel0T() + r*tm.LineT
	for t >= m.frameBaseT() {
		t -= m.frameBaseT()
	}
	return t
}

// copperLineT is the frame time of copper line v, horizontal position h, or
// -1 if the position does not occur. The horizontal compare is in units of
// 8 pixels (4 T) from the left edge of the 256-pixel area: the core compares
// its ULA horizontal counter against h*8+12, and that counter is 12 pixels
// ahead of the display (copper.vhd, zxula_timing.vhd); COPPER-v0.1c.TXT
// table 3.6 agrees (compare 0 = first display pixel, 32 = right border).
func (m *Machine) copperLineT(v, h int) int {
	if 4*h >= m.timing.LineT {
		return -1
	}
	t := m.cuLineStartT(v)
	if t < 0 {
		return -1
	}
	return t + 4*h
}

// cuLine returns the copper (active video) line at frame time now: the
// value NextRegs $1E/$1F read. The counter advances 6 T before the first
// display pixel of each line (the ULA counter leads the display by 12 pixels).
func (m *Machine) cuLine(now int) int {
	tm := m.timing
	d := now - (tm.Pixel0T() - 6)
	r := d / tm.LineT
	if d < 0 && d%tm.LineT != 0 {
		r--
	}
	r = (r%tm.Lines + tm.Lines) % tm.Lines
	return (r + int(m.Regs[0x64])) % tm.Lines
}

// lineIntT is the frame time of the line interrupt for line value n ($22
// bit 0 : $23), or -1 if it never fires. The core raises it "before the line
// is drawn": on copper line n-1 (the last line for n = 0) when its ULA
// horizontal counter reaches 255, which is display pixel 243 = 121 T after
// that line's first pixel (zxula_timing.vhd, "line interrupt").
func (m *Machine) lineIntT(n int) int {
	if n >= m.timing.Lines {
		return -1
	}
	prev := n - 1
	if n == 0 {
		prev = m.timing.Lines - 1
	}
	t := m.cuLineStartT(prev)
	if t < 0 {
		return -1
	}
	t += 121
	if t >= m.frameBaseT() {
		t -= m.frameBaseT()
	}
	return t
}
