package main

// The per-tick logic of the --model next window, kept free of Ebitengine so
// that it builds in both builds and can be tested without a window.

import (
	"fmt"
	"sync"

	"github.com/minz/minzc/pkg/nextzx"
)

const (
	// nextLiveGain scales the mixed TurboSound and beeper output (FrameAudio, each chip
	// already divided by three) to 16-bit PCM. The --wav file instead
	// normalises the whole run to its peak, which a live player cannot know.
	nextLiveGain = 32767.0
	// nextTurboFrames is the number of frames one tick runs while turbo is held.
	nextTurboFrames = 8
	// nextAudioRingFrames bounds the queued audio: older samples are dropped.
	nextAudioRingFrames = 6
)

// nextInput is the control state for one tick.
type nextInput struct {
	pause   bool // toggle pause (pressed this tick)
	step    bool // run one frame while paused (pressed this tick)
	restart bool // rebuild the machine from the command line (pressed this tick)
	turbo   bool // held: run nextTurboFrames frames, without audio
	quit    bool

	// The host mouse: cursor position in Next pixels (320x256 window
	// coordinates) when mouseIn, buttons (bit 0 left, 1 right, 2 middle),
	// wheel steps this tick.
	mouseIn      bool
	mouseX       float64
	mouseY       float64
	mouseButtons byte
	mouseWheel   int
}

// nextLive is a machine run tick by tick, with its audio queued for a player.
type nextLive struct {
	cfg       *nextConfig
	m         *nextzx.Machine
	paused    bool
	turbo     bool
	maxFrames int                     // quit once the machine has run this many frames (0: never)
	audio     *pcmRing                // nil: no audio
	pcm       []byte                  // reused conversion buffer
	onFrame   func(m *nextzx.Machine) // called after every frame (tests)

	mouseHave bool    // mouseX/Y hold the last position inside the window
	mouseX    float64 // last cursor position, Next pixels
	mouseY    float64
	mouseFX   float64 // movement not yet given to the machine (fractions of a count)
	mouseFY   float64
}

func newNextLive(c *nextConfig, audio bool) (*nextLive, error) {
	m, err := newNextMachine(c)
	if err != nil {
		return nil, err
	}
	l := &nextLive{cfg: c, m: m}
	if c.window && c.set["frames"] {
		l.maxFrames = c.frames
	}
	if audio {
		l.audio = newPCMRing(nextzx.SampleRate / 50 * 4 * nextAudioRingFrames)
	}
	return l, nil
}

// restart rebuilds the machine through the shared loader, so files are read
// from disk again. The old machine stays if the rebuild fails.
func (l *nextLive) restart() error {
	m, err := newNextMachine(l.cfg)
	if err != nil {
		return err
	}
	l.m.Close()
	l.m = m
	if l.audio != nil {
		l.audio.reset()
	}
	return nil
}

func (l *nextLive) close() { l.m.Close() }

// frame runs one frame and queues its audio (unless muted).
func (l *nextLive) frame(audio bool) {
	l.m.RunFrame()
	if audio && l.audio != nil {
		fl, fr := l.m.FrameAudio()
		l.pcm = nextzx.AppendPCM16(l.pcm[:0], fl, fr, nextLiveGain)
		l.audio.write(l.pcm)
	}
	if l.onFrame != nil {
		l.onFrame(l.m)
	}
}

// done reports whether the frame limit has been reached.
func (l *nextLive) done() bool {
	return l.maxFrames > 0 && l.m.Frames() >= uint64(l.maxFrames)
}

// tick applies one tick of input: it returns false when the run should end.
func (l *nextLive) tick(in nextInput) (bool, error) {
	if in.quit || l.done() {
		return false, nil
	}
	if in.restart {
		if err := l.restart(); err != nil {
			return true, err
		}
	}
	if in.pause {
		l.paused = !l.paused
	}
	l.feedMouse(in)
	l.turbo = in.turbo && !l.paused
	switch {
	case l.paused:
		if in.step {
			l.frame(true)
		}
	case l.turbo:
		for i := 0; i < nextTurboFrames && !l.done(); i++ {
			l.frame(false)
		}
	default:
		l.frame(true)
	}
	return !l.done(), nil
}

// feedMouse gives the machine the host mouse: one Kempston count per Next
// pixel the cursor moved inside the window, the buttons and the wheel
// (scrolling up turns it by -1 per step, the PS/2 sign: UNVERIFIED).
func (l *nextLive) feedMouse(in nextInput) {
	m := l.m
	m.MouseButtons(in.mouseButtons)
	if in.mouseWheel != 0 {
		m.MouseWheel(-in.mouseWheel)
	}
	if !in.mouseIn {
		l.mouseHave = false
		return
	}
	if l.mouseHave {
		l.mouseFX += in.mouseX - l.mouseX
		l.mouseFY += in.mouseY - l.mouseY
		dx, dy := int(l.mouseFX), int(l.mouseFY)
		l.mouseFX -= float64(dx)
		l.mouseFY -= float64(dy)
		if dx != 0 || dy != 0 {
			m.MouseMove(dx, dy)
		}
	}
	l.mouseHave, l.mouseX, l.mouseY = true, in.mouseX, in.mouseY
}

// title is the window title: frame number, CPU speed, state.
func (l *nextLive) title() string {
	mhz := [...]string{"3.5", "7", "14", "28"}[l.m.Regs[0x07]&3]
	s := fmt.Sprintf("mzx next  frame %d  %s MHz", l.m.Frames(), mhz)
	if l.paused {
		s += "  PAUSED"
	}
	if l.turbo {
		s += "  TURBO"
	}
	return s
}

// pcmRing is a bounded byte queue between the emulator and the audio
// device. When a write does not fit, the oldest bytes are dropped (whole
// stereo samples), so the queue never holds more than its capacity.
type pcmRing struct {
	mu   sync.Mutex
	buf  []byte
	r, n int
}

func newPCMRing(capacity int) *pcmRing { return &pcmRing{buf: make([]byte, capacity&^3)} }

func (q *pcmRing) reset() {
	q.mu.Lock()
	q.r, q.n = 0, 0
	q.mu.Unlock()
}

func (q *pcmRing) write(p []byte) {
	q.mu.Lock()
	defer q.mu.Unlock()
	c := len(q.buf)
	if len(p) > c {
		p = p[len(p)-c:]
	}
	if drop := q.n + len(p) - c; drop > 0 {
		q.r = (q.r + drop) % c
		q.n -= drop
	}
	w := (q.r + q.n) % c
	k := copy(q.buf[w:], p)
	copy(q.buf, p[k:])
	q.n += len(p)
}

// Read gives the queued samples; when none are queued it returns a little
// silence (64 samples) so the player never blocks or spins.
func (q *pcmRing) Read(p []byte) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	want := len(p) &^ 3
	if q.n == 0 {
		s := min(want, 64*4)
		clear(p[:s])
		return s, nil
	}
	n := min(want, q.n)
	c := len(q.buf)
	k := copy(p[:n], q.buf[q.r:min(c, q.r+n)])
	copy(p[k:n], q.buf)
	q.r = (q.r + n) % c
	q.n -= n
	return n, nil
}

// queued returns the number of bytes waiting.
func (q *pcmRing) queued() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.n
}
