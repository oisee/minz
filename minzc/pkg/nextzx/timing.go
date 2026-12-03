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
// The frame starts at the maskable interrupt (frame line 0). Display row 0 of
// the 256x192 area is frame line FirstLine; the 320x256 window used for
// Layer 2 320x256, the tilemap, sprites and the border starts 32 lines
// earlier (FirstLine-32) and 32 pixels to the left. Inside a line, T-state 0
// is the first pixel of the 256-pixel area; the right border, blanking and the
// left border follow, so the left border of a row is at the end of the
// previous frame line. Two pixels pass per T-state.
type VideoTiming struct {
	Name      string
	LineT     int     // T-states per line
	Lines     int     // lines per frame
	FirstLine int     // frame line of display row 0 (256x192 top)
	ClockHz   float64 // CPU clock at speed 0, for converting rates into T-states
	Note      string
}

// FrameT35 is the frame length of the default timing (VGA 50 Hz, 128K
// geometry) in T-states at 3.5 MHz.
const FrameT35 = 228 * 311

// Timings are the selectable video timings. DefaultTiming names the default.
//
// UNVERIFIED: none of these numbers come from a document in this repository.
// They are the classic Spectrum machine geometries (48K 224x312 with the
// display at line 64, 128K 228x311 at line 63, Pentagon 224x320 at line 80)
// that the Next is understood to reproduce in VGA modes at 28 MHz master
// clock, and for HDMI 50 Hz a 720x576p raster at 27 MHz master clock
// (1728 pixel clocks per two HDMI lines = 216 T per Spectrum line, 312 lines,
// CPU clock 27/8 MHz) with the display placed at line 64. Check against the
// Next documentation (video timing section) and the FPGA source.
var Timings = map[string]VideoTiming{
	"vga50": {Name: "vga50", LineT: 228, Lines: 311, FirstLine: 63, ClockHz: 3500000,
		Note: "VGA 50 Hz, 128K geometry (default)"},
	"vga50-48k": {Name: "vga50-48k", LineT: 224, Lines: 312, FirstLine: 64, ClockHz: 3500000,
		Note: "VGA 50 Hz, 48K geometry"},
	"pentagon": {Name: "pentagon", LineT: 224, Lines: 320, FirstLine: 80, ClockHz: 3500000,
		Note: "VGA 50 Hz, Pentagon geometry"},
	"hdmi50": {Name: "hdmi50", LineT: 216, Lines: 312, FirstLine: 64, ClockHz: 3375000,
		Note: "HDMI 50 Hz (720x576p, 27 MHz master clock)"},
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

// rowT is the frame time (3.5 MHz T) at which window row y (0-255) starts:
// the moment its first 320-window pixel would be displayed is 16 T earlier,
// at the end of the previous line, but a row is rendered here, at pixel 0 of
// the 256-pixel area, with the state in effect at that moment.
func (m *Machine) rowT(y int) int { return (m.timing.FirstLine - 32 + y) * m.timing.LineT }

// copperLineT is the frame time of copper line v, horizontal position h (in
// units of 8 pixels = 4 T), or -1 if the position does not occur.
// Copper line 0 is display row 0 of the 256x192 area; lines count up through
// the bottom border, blanking and the top border and wrap at the frame
// length. UNVERIFIED: the copper's vertical origin (display row 0) and the
// horizontal unit (8 pixels, compare at h*8 pixels from the left edge of the
// 256-pixel area).
func (m *Machine) copperLineT(v, h int) int {
	if v >= m.timing.Lines || 4*h >= m.timing.LineT {
		return -1
	}
	fl := (m.timing.FirstLine + v) % m.timing.Lines
	return fl*m.timing.LineT + 4*h
}
