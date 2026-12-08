package nextzx

// Per-frame profile: where the CPU T-states of each frame went.
//
// With a Profiler attached (SetProfiler), RunFrame runs a copy of its loop
// that accounts every instruction. Without one, RunFrame is unchanged apart
// from one nil test per frame and one per OUT.
//
// Accounting (all in CPU T-states at the frame's speed):
//
//   - t_total: the frame length (FrameT at the frame start). The columns
//     below always add up to it: an instruction that runs past the frame end
//     is split, its remainder is charged to the next frame.
//   - t_isr: from the interrupt acknowledge (its 13 T in IM 1 at 3.5 MHz,
//     19 T in IM 2) to the end of the RET/RETI/RETN that pops the return
//     address the acknowledge pushed. The acknowledge records SP; a return
//     instruction (RET, a taken RET cc, any ED-prefixed RETN/RETI form) that
//     leaves SP above the recorded value closes that handler and every
//     handler nested inside it, so nested interrupts (EI inside a handler)
//     are counted once. A handler that leaves another way (JP after POP, LD
//     SP) stays open until such a return; T inside a handler counts here
//     even while halted.
//   - t_halt: T of HALT repetitions outside handlers (the first execution of
//     a HALT counts as main time, the following 4 T steps as halt time).
//   - t_main: the rest. Split by tag (below).
//   - int_lost: interrupt pulses that ended untaken (IFF1 = 0 for the whole
//     pulse) or that were replaced by a new pulse before being taken.
//   - int_late: CPU T from the frame start to the acknowledge of the frame
//     (ULA) interrupt, or -1 when it was not taken in this frame.
//   - fbcrc: CRC-32 (IEEE) of the screen shown at the frame end: the 6912
//     bytes of ULA bitmap and attributes of bank 5, or of bank 7 when port
//     $7FFD bit 3 selects the shadow screen. With RenderedCRC, the CRC of the
//     rendered RGBA framebuffer (ScreenW x ScreenH x 4) instead.
//   - tags: a program writes a tag byte to the tag port (DefaultTagPort,
//     settable); main time is charged to the tag in effect when each
//     instruction starts. Tag 0 is current until the first write. Handler
//     time stays in t_isr and halt time in t_halt.
//   - calls: only with AddCall (profile_events.go): per profiled routine,
//     the calls that returned in this frame and their largest t_excl.
//
// Call profiles and marks (AddCall, AddMark, Events, Summary, Finish) are
// described in profile_events.go; they use the handler tracking above.

import (
	"fmt"
	"hash/crc32"
	"io"
	"sort"
	"strconv"
	"strings"
)

// DefaultTagPort is the default tag port: low byte $CF, which no device of
// this model decodes (it is not a $7FFD, AY, ULA or sprite port). A port
// value up to $FF matches on the low address byte only (OUT (n),A and OUT
// (C),r alike); a larger value must match all 16 bits.
const DefaultTagPort = 0xCF

// Profiler collects the per-frame profile. Set the options before
// SetProfiler; read Last after each RunFrame.
type Profiler struct {
	TagPort     uint16 // see DefaultTagPort; 0 means DefaultTagPort
	RenderedCRC bool   // fbcrc over the rendered framebuffer instead of ULA memory

	// Events receives the call and mark records as JSON lines
	// (profile_events.go); nil: aggregates only. Set before the first frame.
	Events io.Writer

	Last FrameProfile // the profile of the last frame run

	cur, next frameAcc
	isrSP     []uint16 // SP after each open acknowledge, innermost last
	tag       byte
	tagSeen   bool
	pulseULA  bool     // the pending pulse is the frame (ULA) interrupt
	isrT      int64    // handler T since the profiler was attached
	ev        *evState // calls and marks; nil when none were added
}

// FrameProfile is one frame's profile (see the package comment above).
type FrameProfile struct {
	Frame   uint64
	TTotal  int
	TISR    int
	THalt   int
	TMain   int
	IntLost int
	IntLate int // -1: the frame interrupt was not taken
	FBCRC   uint32
	Tags    map[byte]int // main T per tag; nil until the program writes a tag
	Calls   []FrameCall  // per profiled routine; nil without AddCall
}

type frameAcc struct {
	isr, halt int
	tags      [256]int
}

// maxISRDepth bounds the open handlers kept; past it the oldest is dropped.
const maxISRDepth = 64

const (
	catMain = iota
	catHalt
	catISR
)

// SetProfiler attaches a profiler (nil detaches it).
func (m *Machine) SetProfiler(p *Profiler) {
	if p != nil && p.TagPort == 0 {
		p.TagPort = DefaultTagPort
	}
	m.prof = p
}

// Profiler returns the attached profiler or nil.
func (m *Machine) Profiler() *Profiler { return m.prof }

func (p *Profiler) tagMatch(a uint16) bool {
	if p.TagPort <= 0xFF {
		return a&0xFF == p.TagPort
	}
	return a == p.TagPort
}

func (p *Profiler) setTag(v byte) { p.tag, p.tagSeen = v, true }

// add charges CPU T-states [t0, t1) of the current frame (length frameT).
func (p *Profiler) add(cat int, tag byte, t0, t1, frameT int) {
	if cat == catISR {
		p.isrT += int64(t1 - t0)
	}
	if t1 > frameT {
		p.next.charge(cat, tag, t1-max(t0, frameT))
		t1 = frameT
	}
	if t1 > t0 {
		p.cur.charge(cat, tag, t1-t0)
	}
}

func (a *frameAcc) charge(cat int, tag byte, n int) {
	switch cat {
	case catISR:
		a.isr += n
	case catHalt:
		a.halt += n
	default:
		a.tags[tag] += n
	}
}

// isReturn reports whether the instruction at pc is RET, RET cc or an
// ED-prefixed RETN/RETI form.
func (m *Machine) isReturn(pc uint16) bool {
	op := m.read(pc)
	switch {
	case op == 0xC9, op&0xC7 == 0xC0:
		return true
	case op == 0xED:
		return m.read(pc+1)&0xC7 == 0x45
	}
	return false
}

// runFrameProfiled is RunFrame with the accounting.
func (m *Machine) runFrameProfiled() {
	c, p := m.CPU, m.prof
	frameT := m.frameT
	p.cur, p.next = p.next, frameAcc{}
	f := FrameProfile{Frame: m.frames, TTotal: frameT, IntLate: -1}

	if p.ev != nil {
		p.evFrameStart()
	}
	leftover := m.intPending
	m.beginFrame()
	if m.Regs[0x22]&4 == 0 {
		p.pulseULA = true
		if leftover {
			f.IntLost++
		}
	}
	for c.Tstates < frameT {
		pending, lineDone, pulses := m.intPending, m.lineIntDone, m.im2.pulses
		m.catchUp(c.Tstates / m.frameSpd)
		if m.lineIntDone && !lineDone || m.im2.pulses != pulses { // the line interrupt or a CTC was raised
			if pending && m.intPending {
				f.IntLost++
			}
			p.pulseULA = m.im2.pulses != pulses && m.im2.pulseDev == im2ULA
		}
		if m.intPending || m.im2Waiting() {
			t0, pulse := c.Tstates, m.intPending
			hw := m.im2Waiting()
			if m.takeInterrupt() {
				p.add(catISR, 0, t0, c.Tstates, frameT)
				if len(p.isrSP) == maxISRDepth { // a handler that never returns
					p.isrSP = append(p.isrSP[:0], p.isrSP[1:]...)
				}
				p.isrSP = append(p.isrSP, c.SP())
				ula := p.pulseULA
				if hw { // hardware IM2: the vector says which device
					ula = m.im2.lastAck == im2ULA
				}
				if ula && f.IntLate < 0 {
					f.IntLate = t0
				}
			} else if pulse && !m.intPending {
				f.IntLost++
			}
		}
		if m.Trace != nil {
			m.Trace(c.PC())
		}
		if p.ev != nil {
			p.evStep(m)
		}
		t0, tag, cat, ret := c.Tstates, p.tag, catMain, false
		switch {
		case len(p.isrSP) > 0:
			cat = catISR
			ret = !c.Halted && m.isReturn(c.PC())
		case c.Halted:
			cat = catHalt
		}
		m.step()
		p.add(cat, tag, t0, c.Tstates, frameT)
		if ret {
			sp := c.SP()
			for n := len(p.isrSP); n > 0 && int16(sp-p.isrSP[n-1]) > 0; n-- {
				p.isrSP = p.isrSP[:n-1]
			}
		}
	}
	m.finishFrame()
	c.Tstates -= frameT
	m.intEnd -= frameT
	m.frameT, m.frameSpd = m.FrameT(), m.Speed()
	m.sound(frameT)
	m.frames++
	if p.ev != nil {
		p.evFrameEnd(&f, frameT)
	}

	f.TISR, f.THalt = p.cur.isr, p.cur.halt
	for tag, n := range p.cur.tags {
		f.TMain += n
		if n != 0 && p.tagSeen {
			if f.Tags == nil {
				f.Tags = map[byte]int{}
			}
			f.Tags[byte(tag)] = n
		}
	}
	if p.tagSeen && f.Tags == nil {
		f.Tags = map[byte]int{}
	}
	if p.RenderedCRC {
		f.FBCRC = crc32.ChecksumIEEE(m.fb)
	} else {
		f.FBCRC = crc32.ChecksumIEEE(m.ULAScreen())
	}
	p.Last = f
}

// ULAScreen returns the 6912 bytes of ULA bitmap and attributes being shown:
// bank 5 (page 10), or bank 7 (page 14) when port $7FFD bit 3 selects the
// shadow screen. The slice aliases RAM.
func (m *Machine) ULAScreen() []byte {
	if m.p7ffd&8 != 0 {
		return m.pages[14][:6912]
	}
	return m.pages[10][:6912]
}

// AppendJSON appends the profile as one JSON object (no newline). Keys:
// frame, t_total, t_isr, t_halt, t_main, int_lost, int_late, fbcrc (8 hex
// digits as a string), and tags (an object from decimal tag to main T, only
// once the program has written a tag).
func (f *FrameProfile) AppendJSON(b []byte) []byte {
	b = fmt.Appendf(b, `{"frame":%d,"t_total":%d,"t_isr":%d,"t_halt":%d,"t_main":%d,"int_lost":%d,"int_late":%d,"fbcrc":"%08x"`,
		f.Frame, f.TTotal, f.TISR, f.THalt, f.TMain, f.IntLost, f.IntLate, f.FBCRC)
	if f.Tags != nil {
		b = append(b, `,"tags":{`...)
		for i, t := range sortedTags(f.Tags) {
			if i > 0 {
				b = append(b, ',')
			}
			b = fmt.Appendf(b, `"%d":%d`, t, f.Tags[t])
		}
		b = append(b, '}')
	}
	if f.Calls != nil {
		b = append(b, `,"calls":{`...)
		for i, c := range f.Calls {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(b, quoteName(c.Name)...)
			b = fmt.Appendf(b, `:{"n":%d,"max_excl":%d}`, c.N, c.MaxExcl)
		}
		b = append(b, '}')
	}
	return append(b, '}')
}

func sortedTags(m map[byte]int) []byte {
	ts := make([]byte, 0, len(m))
	for t := range m {
		ts = append(ts, t)
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i] < ts[j] })
	return ts
}

// ProfileSummary accumulates the maximum and mean of each column.
type ProfileSummary struct {
	n                       int
	sum, max                [5]int // t_total, t_isr, t_halt, t_main, int_lost
	lateN, lateSum, lateMax int
	tagSum, tagMax          map[byte]int
}

// Add adds one frame.
func (s *ProfileSummary) Add(f FrameProfile) {
	s.n++
	for i, v := range [5]int{f.TTotal, f.TISR, f.THalt, f.TMain, f.IntLost} {
		s.sum[i] += v
		s.max[i] = max(s.max[i], v)
	}
	if f.IntLate >= 0 {
		s.lateN++
		s.lateSum += f.IntLate
		s.lateMax = max(s.lateMax, f.IntLate)
	}
	for t, v := range f.Tags {
		if s.tagSum == nil {
			s.tagSum, s.tagMax = map[byte]int{}, map[byte]int{}
		}
		s.tagSum[t] += v
		s.tagMax[t] = max(s.tagMax[t], v)
	}
}

// Write prints the summary: one line per column with max and mean. It
// returns the first write error.
func (s *ProfileSummary) Write(w io.Writer) error {
	var lines []string
	lines = append(lines, fmt.Sprintf("profile: %d frames\n", s.n))
	if s.n > 0 {
		mean := func(sum, n int) string { return strconv.FormatFloat(float64(sum)/float64(n), 'f', 1, 64) }
		for i, name := range []string{"t_total", "t_isr", "t_halt", "t_main", "int_lost"} {
			lines = append(lines, fmt.Sprintf("  %-9s max %8d  mean %10s\n", name, s.max[i], mean(s.sum[i], s.n)))
		}
		if s.lateN > 0 {
			lines = append(lines, fmt.Sprintf("  %-9s max %8d  mean %10s  (%d frames with the frame interrupt taken)\n", "int_late", s.lateMax, mean(s.lateSum, s.lateN), s.lateN))
		} else {
			lines = append(lines, fmt.Sprintf("  %-9s the frame interrupt was never taken\n", "int_late"))
		}
		for _, t := range sortedTags(s.tagSum) {
			lines = append(lines, fmt.Sprintf("  tag %-5d max %8d  mean %10s\n", t, s.tagMax[t], mean(s.tagSum[t], s.n)))
		}
	}
	_, err := io.WriteString(w, strings.Join(lines, ""))
	return err
}
