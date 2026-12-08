package meduza

// Frame timebase (ADR 0059, "Interrupt sources"). A machine profile gives the
// line length and line count of the video frame and the length of the
// frame interrupt pulse, in video T-states; TicksPerT converts them to
// master-clock ticks. The frame interrupt of CPU 0, and later the line
// interrupt and the video, run on this one counter.
//
// The legacy frame interrupt of CPU 0 is a pulse, as on a Spectrum: not
// latched (a pulse spent entirely under DI is lost), acknowledged with $FF
// on the bus (IM 1 and IM 0 go to $0038, IM 2 reads I:$FF), independent of
// ENABLE and of MASK. If it coincides with a Meduza request, the pulse is
// taken first and the Meduza request stays pending. After ENABLE, CPU 0 can
// turn it off through the interrupt control object (SELECT $FA).

// Frame is a frame timing profile.
type Frame struct {
	LineT     int // T-states per line
	Lines     int // lines per frame
	PulseT    int // length of the frame interrupt pulse
	Phase     int // T-state of the first pulse
	TicksPerT int // master-clock ticks per video T-state (0 means 1)
}

// Frame profiles. The numbers are the published timings of the machines
// (frame = line length x line count; 36 T pulse); they are a compatibility
// model, not an exact 50 Hz clock.
var (
	Frame128K     = Frame{LineT: 228, Lines: 311, PulseT: 36}
	FrameScorpion = Frame{LineT: 224, Lines: 312, PulseT: 36}
)

// SelIntCtl is the interrupt control object: DATA reads and writes its
// control byte (CPU 0 only).
const SelIntCtl = 0xFA

// IntCtlLegacyFrame is the control bit that lets CPU 0's legacy frame pulse
// through (set after reset).
const IntCtlLegacyFrame = 1 << 0

func (f *Frame) k() int { return max(f.TicksPerT, 1) }

// FrameTicks is the frame length in master-clock ticks.
func (f *Frame) FrameTicks() int { return f.LineT * f.Lines * f.k() }

// legacyPulse reports whether CPU c's legacy frame interrupt input is
// active at master time now.
func (m *Machine) legacyPulse(c *CPU, now int) bool {
	f := m.frame
	if f == nil || c.ID != 0 || m.intCtl&IntCtlLegacyFrame == 0 {
		return false
	}
	t := now - f.Phase*f.k()
	if t < 0 {
		return false
	}
	return t%f.FrameTicks() < f.PulseT*f.k()
}

// timedWake reports whether a source driven by time will raise an interrupt
// CPU c can accept later (for the deadlock check).
func (m *Machine) timedWake(c *CPU) bool {
	return m.frame != nil && c.ID == 0 && m.intCtl&IntCtlLegacyFrame != 0
}
