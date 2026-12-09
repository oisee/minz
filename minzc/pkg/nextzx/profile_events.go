package nextzx

// Call profile and marks: per-call T-states of chosen routines and the times
// at which execution passes chosen addresses, on top of the per-frame
// profile (profile.go). Records are streamed to an io.Writer as JSON lines
// while the machine runs; aggregates are kept in constant memory per name.
//
// Times: every T value is in CPU T-states as executed (at whatever speed the
// CPU ran, across NextReg $07 changes). t_in/t_out are T within the frame
// (frame_in/frame_out), abs_t is T since the profiler was attached, summed
// over the frames run (monotonic over the run).
//
// Address test: an address is watched when PC reaches it at an instruction
// boundary: not while HALT repeats and not while the DMA holds the bus. One
// bit of a 64K bitset is tested per instruction; nothing else runs unless
// the bit is set or a profiled call is open. With a page qualifier the
// entry or mark only counts when MMU slot ADDR/$2000 holds that 8 KB page.
//
// Calls. A call starts when PC reaches the entry address outside an
// interrupt handler (the handler tracking of profile.go: from the
// acknowledge to the return that pops its address). SP at that moment is
// the entry SP, the word there the return address. A call ends:
//
//   - returned ("ret"): SP = entry SP + 2 and PC equals the word at entry
//     SP (what the return popped: RET, RET cc, RETI/RETN, or POP + JP (HL);
//     a return address the routine changed in place still counts);
//   - abandoned: SP rose more than 2 above the entry SP (JP out after
//     dropping the frame, LD SP); or the return slot was popped (SP above the
//     entry SP without a return) and then a profiled entry is reached at or
//     below the entry SP and the slot no longer holds the return address, or
//     the same entry is reached again at the same SP; or the slot at the
//     entry SP was overwritten while SP sits there and a profiled entry is
//     reached there;
//   - open: still running when Finish is called (the end of the run).
//
// Reaching an open call's entry again at the same SP with the same return
// address and its slot not popped is a loop head inside the routine: it is
// counted as "reentered" and does not open a new call. A deeper SP nests
// (recursion, or another profiled routine called from inside). The stack
// of open calls is capped at MaxCallDepth: past it, Err reports the
// overflow and no further calls are opened.
//
// SP is not examined while a handler is open (a handler may switch stacks).
// An entry reached inside a handler is skipped and counted (skipped_isr); a
// handler is profiled by the per-frame t_isr column. Marks count everywhere
// and say whether they were inside a handler.
//
// Per call: t_incl = abs_t_out - abs_t_in; t_isr = handler T between entry
// and exit (acknowledge included, the per-frame t_isr accounting); t_excl =
// t_incl - t_isr (nested profiled calls are NOT subtracted); t_self = t_excl
// minus the t_excl of every profiled call that nested directly inside it and
// ended (returned or abandoned) before it. Aggregates (count, min, max,
// sum) cover returned calls only; abandoned and open calls are counted.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// EventsFormat is the format of the header line of the events stream.
const EventsFormat = "mzx-next-events/1"

// SummaryFormat is the format field of the summary document.
const SummaryFormat = "mzx-next-profile-summary/1"

// MaxCallDepth bounds the stack of open profiled calls.
const MaxCallDepth = 1024

// eventsBufSize is the buffer of the events writer: it is flushed when full
// and at every frame end.
const eventsBufSize = 64 << 10

// Capture kinds: what a call (at entry) or a mark (at the hit) samples.
const (
	CapNone = iota
	CapA
	CapB
	CapC
	CapD
	CapE
	CapH
	CapL
	CapBC
	CapDE
	CapHL
	CapIX
	CapIY
	CapMem // the byte at Capture.Addr through the current mapping
)

var capNames = []string{"", "A", "B", "C", "D", "E", "H", "L", "BC", "DE", "HL", "IX", "IY"}

// Capture selects the value sampled into a record's val field.
type Capture struct {
	Kind int
	Addr uint16 // CapMem only
}

// Watch is one call entry or mark address.
type Watch struct {
	Name    string
	Addr    uint16
	Page    int // 8 KB page that MMU slot Addr/$2000 must hold; -1: any
	Capture Capture
}

// ParseWatch reads NAME=ADDR[@PAGE][:CAPTURE]. ADDR is hex ($, 0x, # or
// bare); PAGE is decimal, or hex with $, 0x or #; CAPTURE is one of A B C D
// E H L BC DE HL IX IY (case ignored) or (ADDR) for the byte at a hex
// address.
func ParseWatch(s string) (Watch, error) {
	w := Watch{Page: -1}
	name, rest, ok := strings.Cut(s, "=")
	if !ok || name == "" || rest == "" {
		return w, fmt.Errorf("%q: want NAME=ADDR[@PAGE][:CAPTURE]", s)
	}
	w.Name = name
	if i := strings.IndexByte(rest, ':'); i >= 0 {
		c, err := parseCapture(rest[i+1:])
		if err != nil {
			return w, fmt.Errorf("%q: %v", s, err)
		}
		w.Capture, rest = c, rest[:i]
	}
	if i := strings.IndexByte(rest, '@'); i >= 0 {
		pg, err := parseNum(rest[i+1:], 10)
		if err != nil || pg < 0 || pg >= NumPages && pg != ROMPage {
			return w, fmt.Errorf("%q: page %q: want 0-%d or %d (ROM)", s, rest[i+1:], NumPages-1, ROMPage)
		}
		w.Page, rest = pg, rest[:i]
	}
	a, err := parseNum(rest, 16)
	if err != nil || a < 0 || a > 0xFFFF {
		return w, fmt.Errorf("%q: address %q: want hex $0000-$FFFF", s, rest)
	}
	w.Addr = uint16(a)
	return w, nil
}

func parseCapture(s string) (Capture, error) {
	if strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
		a, err := parseNum(s[1:len(s)-1], 16)
		if err != nil || a < 0 || a > 0xFFFF {
			return Capture{}, fmt.Errorf("capture %q: want (HEX ADDRESS)", s)
		}
		return Capture{Kind: CapMem, Addr: uint16(a)}, nil
	}
	for k, n := range capNames {
		if k > 0 && strings.EqualFold(s, n) {
			return Capture{Kind: k}, nil
		}
	}
	return Capture{}, fmt.Errorf("capture %q: want A, B, C, D, E, H, L, BC, DE, HL, IX, IY or (ADDR)", s)
}

func parseNum(v string, base int) (int, error) {
	if strings.HasPrefix(v, "$") || strings.HasPrefix(v, "0x") || strings.HasPrefix(v, "#") {
		v = strings.TrimLeft(strings.TrimPrefix(v, "0x"), "$#")
		base = 16
	}
	n, err := strconv.ParseInt(v, base, 32)
	return int(n), err
}

// String gives the watch back in ParseWatch syntax.
func (w Watch) String() string {
	s := fmt.Sprintf("%s=$%04X", w.Name, w.Addr)
	if w.Page >= 0 {
		s += fmt.Sprintf("@%d", w.Page)
	}
	switch {
	case w.Capture.Kind == CapMem:
		s += fmt.Sprintf(":($%04X)", w.Capture.Addr)
	case w.Capture.Kind != CapNone:
		s += ":" + capNames[w.Capture.Kind]
	}
	return s
}

// Stat is min/max/sum over returned calls, with the frames of the call
// that gave the maximum.
type Stat struct {
	Min         int64   `json:"min"`
	Max         int64   `json:"max"`
	Sum         int64   `json:"sum"`
	Mean        float64 `json:"mean"` // Sum/count rounded to one decimal; 0 without calls
	MaxFrameIn  uint64  `json:"max_frame_in"`
	MaxFrameOut uint64  `json:"max_frame_out"`
}

func (s *Stat) add(v int64, fin, fout uint64, first bool) {
	if first || v < s.Min {
		s.Min = v
	}
	if first || v > s.Max {
		s.Max, s.MaxFrameIn, s.MaxFrameOut = v, fin, fout
	}
	s.Sum += v
}

// CallStats are the aggregates of one profiled routine.
type CallStats struct {
	Name       string `json:"name"`
	Addr       uint16 `json:"addr"`
	Page       *int   `json:"page,omitempty"`
	Count      int64  `json:"count"` // returned calls
	Abandoned  int64  `json:"abandoned"`
	Open       int64  `json:"open"`
	SkippedISR int64  `json:"skipped_isr"`
	Reentered  int64  `json:"reentered"`
	Excl       Stat   `json:"excl"`
	Incl       Stat   `json:"incl"`
	Self       Stat   `json:"self"`
}

// MarkStats are the aggregates of one mark.
type MarkStats struct {
	Name       string `json:"name"`
	Addr       uint16 `json:"addr"`
	Page       *int   `json:"page,omitempty"`
	Count      int64  `json:"count"`
	InISR      int64  `json:"in_isr"`
	FirstFrame uint64 `json:"first_frame"` // meaningful when Count > 0
	LastFrame  uint64 `json:"last_frame"`
}

// EventSummary is the whole-run aggregate (Profiler.Summary).
type EventSummary struct {
	Format          string      `json:"format"`
	Frames          uint64      `json:"frames"` // frames run with the profiler attached
	AbsT            int64       `json:"abs_t"`  // CPU T over those frames
	RecordsWritten  int64       `json:"records_written"`
	RecordsFiltered int64       `json:"records_filtered"` // outside the event frame window
	MaxDepth        int         `json:"max_depth"`
	Error           string      `json:"error,omitempty"`
	Calls           []CallStats `json:"calls"`
	Marks           []MarkStats `json:"marks"`
}

type callDef struct {
	w      Watch
	next   int16 // next definition at the same address, index+1
	quoted []byte
	st     CallStats
	frameN int   // calls returned in the current frame
	frameM int64 // max t_excl of those
}

type markDef struct {
	w      Watch
	next   int16
	quoted []byte
	st     MarkStats
}

type openCall struct {
	def       int
	sp, ret   uint16
	popped    bool
	frameIn   uint64
	tIn       int
	absIn     int64
	isrIn     int64
	childExcl int64
	val       int32 // -1: no capture
}

type evState struct {
	hit            [1024]uint64
	callAt, markAt [65536]int16 // first definition at the address, index+1
	calls          []callDef
	marks          []markDef
	open           []openCall
	topSP          uint16

	w        *bufio.Writer
	started  bool
	buf      []byte
	from, to uint64

	frames   uint64
	absBase  int64
	written  int64
	filtered int64
	maxDepth int
	finished bool
	err      error
}

func (p *Profiler) evs() *evState {
	if p.ev == nil {
		p.ev = &evState{open: make([]openCall, 0, MaxCallDepth), to: math.MaxUint64}
	}
	return p.ev
}

func overlaps(a, b Watch) bool {
	return a.Addr == b.Addr && (a.Page < 0 || b.Page < 0 || a.Page == b.Page)
}

func quoteName(s string) []byte {
	b, _ := json.Marshal(s)
	return b
}

// AddCall profiles the routine entered at w.Addr. Names must be unique among
// calls; two calls may share an address only with different pages.
func (p *Profiler) AddCall(w Watch) error {
	e := p.evs()
	for _, d := range e.calls {
		if d.w.Name == w.Name {
			return fmt.Errorf("call %q given twice", w.Name)
		}
		if overlaps(d.w, w) {
			return fmt.Errorf("calls %q and %q have the same entry", d.w.Name, w.Name)
		}
	}
	if len(e.calls) >= math.MaxInt16 {
		return errors.New("too many calls")
	}
	d := callDef{w: w, next: e.callAt[w.Addr], quoted: quoteName(w.Name)}
	d.st = CallStats{Name: w.Name, Addr: w.Addr, Page: pagePtr(w.Page)}
	e.calls = append(e.calls, d)
	e.callAt[w.Addr] = int16(len(e.calls))
	e.hit[w.Addr>>6] |= 1 << (w.Addr & 63)
	return nil
}

// AddMark records every pass of PC through w.Addr. Names must be unique
// among marks.
func (p *Profiler) AddMark(w Watch) error {
	e := p.evs()
	for _, d := range e.marks {
		if d.w.Name == w.Name {
			return fmt.Errorf("mark %q given twice", w.Name)
		}
		if overlaps(d.w, w) {
			return fmt.Errorf("marks %q and %q have the same address", d.w.Name, w.Name)
		}
	}
	if len(e.marks) >= math.MaxInt16 {
		return errors.New("too many marks")
	}
	d := markDef{w: w, next: e.markAt[w.Addr], quoted: quoteName(w.Name)}
	d.st = MarkStats{Name: w.Name, Addr: w.Addr, Page: pagePtr(w.Page)}
	e.marks = append(e.marks, d)
	e.markAt[w.Addr] = int16(len(e.marks))
	e.hit[w.Addr>>6] |= 1 << (w.Addr & 63)
	return nil
}

func pagePtr(p int) *int {
	if p < 0 {
		return nil
	}
	return &p
}

// SetEventFrames limits the records written to Events to those whose exit
// frame (calls) or hit frame (marks) lies in [from, to]; the aggregates
// still cover every frame.
func (p *Profiler) SetEventFrames(from, to uint64) {
	e := p.evs()
	e.from, e.to = from, to
}

// Err reports a write error of the events stream or a call stack overflow.
func (p *Profiler) Err() error {
	if p.ev == nil {
		return nil
	}
	return p.ev.err
}

// OpenCalls is the number of profiled calls currently open.
func (p *Profiler) OpenCalls() int {
	if p.ev == nil {
		return 0
	}
	return len(p.ev.open)
}

// Finish closes the calls still open as "open" records and flushes the
// events stream. Later frames are not profiled for calls and marks.
func (p *Profiler) Finish(m *Machine) error {
	e := p.ev
	if e == nil || e.finished {
		return p.Err()
	}
	for len(e.open) > 0 {
		p.closeCall(m, "open")
	}
	e.finished = true
	e.flush()
	return e.err
}

// Summary returns the aggregates so far (copies).
func (p *Profiler) Summary() EventSummary {
	s := EventSummary{Format: SummaryFormat, Calls: []CallStats{}, Marks: []MarkStats{}}
	e := p.ev
	if e == nil {
		return s
	}
	s.Frames, s.AbsT, s.MaxDepth = e.frames, e.absBase, e.maxDepth
	s.RecordsWritten, s.RecordsFiltered = e.written, e.filtered
	if e.err != nil {
		s.Error = e.err.Error()
	}
	for _, d := range e.calls {
		st := d.st
		for _, x := range []*Stat{&st.Excl, &st.Incl, &st.Self} {
			if st.Count > 0 {
				x.Mean = math.Round(float64(x.Sum)/float64(st.Count)*10) / 10
			}
		}
		s.Calls = append(s.Calls, st)
	}
	for _, d := range e.marks {
		s.Marks = append(s.Marks, d.st)
	}
	return s
}

// WriteJSON writes the summary as one indented JSON document.
func (s *EventSummary) WriteJSON(w io.Writer) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// WriteText prints the summary for people.
func (s *EventSummary) WriteText(w io.Writer) error {
	var b strings.Builder
	fmt.Fprintf(&b, "call profile: %d frames, %d T, %d records written, %d filtered, max depth %d\n",
		s.Frames, s.AbsT, s.RecordsWritten, s.RecordsFiltered, s.MaxDepth)
	if s.Error != "" {
		fmt.Fprintf(&b, "  ERROR: %s\n", s.Error)
	}
	for _, c := range s.Calls {
		fmt.Fprintf(&b, "  call %-12s $%04X  %d returned, %d abandoned, %d open, %d skipped in handlers, %d re-entered\n",
			c.Name, c.Addr, c.Count, c.Abandoned, c.Open, c.SkippedISR, c.Reentered)
		if c.Count > 0 {
			for _, r := range []struct {
				n string
				s Stat
			}{{"excl", c.Excl}, {"incl", c.Incl}, {"self", c.Self}} {
				fmt.Fprintf(&b, "    %-4s min %8d  mean %10.1f  max %8d (frames %d-%d)\n", r.n, r.s.Min, r.s.Mean, r.s.Max, r.s.MaxFrameIn, r.s.MaxFrameOut)
			}
		}
	}
	for _, m := range s.Marks {
		fmt.Fprintf(&b, "  mark %-12s $%04X  %d hits (%d in handlers)", m.Name, m.Addr, m.Count, m.InISR)
		if m.Count > 0 {
			fmt.Fprintf(&b, ", frames %d-%d", m.FirstFrame, m.LastFrame)
		}
		b.WriteByte('\n')
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// ---- running ----

// evFrameStart is called at the start of each profiled frame.
func (p *Profiler) evFrameStart() {
	e := p.ev
	if e.started {
		return
	}
	e.started = true
	if p.Events != nil {
		e.w = bufio.NewWriterSize(p.Events, eventsBufSize)
		e.buf = append(e.buf[:0], `{"type":"header","format":"`+EventsFormat+`","t_unit":"cpu"}`+"\n"...)
		e.write()
	}
}

// evFrameEnd closes the frame's accounting: absolute T, the per-frame call
// maxima, the flush.
func (p *Profiler) evFrameEnd(f *FrameProfile, frameT int) {
	e := p.ev
	e.absBase += int64(frameT)
	e.frames++
	if len(e.calls) > 0 {
		f.Calls = make([]FrameCall, len(e.calls))
		for i := range e.calls {
			d := &e.calls[i]
			f.Calls[i] = FrameCall{Name: d.w.Name, N: d.frameN, MaxExcl: d.frameM}
			d.frameN, d.frameM = 0, 0
		}
	}
	e.flush()
}

func (e *evState) flush() {
	if e.w != nil && e.err == nil {
		if err := e.w.Flush(); err != nil {
			e.err = fmt.Errorf("events: %w", err)
		}
	}
}

func (e *evState) write() {
	if e.w != nil && e.err == nil {
		if _, err := e.w.Write(e.buf); err != nil {
			e.err = fmt.Errorf("events: %w", err)
		}
	}
}

func (e *evState) want(frame uint64) bool {
	if e.w == nil {
		return false
	}
	if frame < e.from || frame > e.to {
		e.filtered++
		return false
	}
	e.written++
	return true
}

func (m *Machine) word(a uint16) uint16 { return uint16(m.read(a)) | uint16(m.read(a+1))<<8 }

func (m *Machine) capture(c Capture) int32 {
	r := m.CPU
	switch c.Kind {
	case CapA:
		return int32(r.A)
	case CapB:
		return int32(r.B)
	case CapC:
		return int32(r.C)
	case CapD:
		return int32(r.D)
	case CapE:
		return int32(r.E)
	case CapH:
		return int32(r.H)
	case CapL:
		return int32(r.L)
	case CapBC:
		return int32(r.BC())
	case CapDE:
		return int32(r.DE())
	case CapHL:
		return int32(r.HL())
	case CapIX:
		return int32(r.IX())
	case CapIY:
		return int32(r.IY())
	case CapMem:
		return int32(m.read(c.Addr))
	}
	return -1
}

func (p *Profiler) absNow(m *Machine) int64 { return p.ev.absBase + int64(m.CPU.Tstates) }

// evStep runs before each instruction of a profiled frame (after a possible
// interrupt acknowledge).
func (p *Profiler) evStep(m *Machine) {
	e, c := p.ev, m.CPU
	if e.finished {
		return
	}
	if len(e.open) > 0 && len(p.isrSP) == 0 && int16(c.SP()-e.topSP) > 0 {
		p.spRose(m)
	}
	if pc := c.PC(); e.hit[pc>>6]&(1<<(pc&63)) != 0 && !c.Halted && !m.dmaBusy() {
		p.hitPC(m, pc)
	}
}

func (e *evState) setTop() {
	if n := len(e.open); n > 0 {
		e.topSP = e.open[n-1].sp
	}
}

// spRose: SP is above the innermost open call's entry SP.
func (p *Profiler) spRose(m *Machine) {
	e, c := p.ev, m.CPU
	sp, pc := c.SP(), c.PC()
	for len(e.open) > 0 {
		o := &e.open[len(e.open)-1]
		d := int16(sp - o.sp)
		switch {
		case d <= 0:
			e.setTop()
			return
		case d == 2 && pc == m.word(o.sp):
			p.closeCall(m, "ret")
		case d > 2:
			p.closeCall(m, "abandoned")
		default:
			o.popped = true
			e.setTop()
			return
		}
	}
}

func pageOK(m *Machine, w *Watch) bool { return w.Page < 0 || int(m.slot[w.Addr>>13]) == w.Page }

func (p *Profiler) hitPC(m *Machine, pc uint16) {
	e := p.ev
	inISR := len(p.isrSP) > 0
	for i := e.markAt[pc]; i != 0; i = e.marks[i-1].next {
		d := &e.marks[i-1]
		if !pageOK(m, &d.w) {
			continue
		}
		f := m.frames
		if d.st.Count == 0 {
			d.st.FirstFrame = f
		}
		d.st.Count++
		d.st.LastFrame = f
		if inISR {
			d.st.InISR++
		}
		if e.want(f) {
			b := append(e.buf[:0], `{"type":"mark","name":`...)
			b = append(b, d.quoted...)
			b = appendKV(b, "frame", int64(f))
			b = appendKV(b, "t", int64(m.CPU.Tstates))
			b = appendKV(b, "abs_t", p.absNow(m))
			b = append(b, `,"isr":`...)
			b = strconv.AppendBool(b, inISR)
			if d.w.Capture.Kind != CapNone {
				b = appendKV(b, "val", int64(m.capture(d.w.Capture)))
			}
			e.buf = append(b, "}\n"...)
			e.write()
		}
	}
	for i := e.callAt[pc]; i != 0; i = e.calls[i-1].next {
		d := &e.calls[i-1]
		if !pageOK(m, &d.w) {
			continue
		}
		if inISR {
			d.st.SkippedISR++
			continue
		}
		p.enter(m, int(i-1))
	}
}

// enter opens a call of definition di at the current PC and SP.
func (p *Profiler) enter(m *Machine, di int) {
	e, c := p.ev, m.CPU
	sp := c.SP()
	for len(e.open) > 0 {
		o := &e.open[len(e.open)-1]
		d := int16(sp - o.sp)
		if !o.popped {
			if d == 0 && m.word(sp) != o.ret {
				p.closeCall(m, "abandoned") // its return slot was overwritten
				continue
			}
			break
		}
		if d > 0 {
			break
		}
		if o.def == di && d == 0 {
			p.closeCall(m, "abandoned") // called again after dropping its frame
			continue
		}
		if m.word(o.sp) == o.ret {
			o.popped = false // the return address was pushed back
			break
		}
		p.closeCall(m, "abandoned")
	}
	if n := len(e.open); n > 0 {
		o := &e.open[n-1]
		if o.def == di && o.sp == sp && !o.popped {
			e.calls[di].st.Reentered++ // a loop head inside the routine
			return
		}
	}
	if len(e.open) == MaxCallDepth {
		if e.err == nil {
			e.err = fmt.Errorf("call profile: more than %d nested calls open at %s (PC $%04X, SP $%04X, frame %d); a routine that never returns and is not detected as abandoned?",
				MaxCallDepth, e.calls[di].w.Name, c.PC(), sp, m.frames)
		}
		e.finished = true
		return
	}
	val := int32(-1)
	if cp := e.calls[di].w.Capture; cp.Kind != CapNone {
		val = m.capture(cp)
	}
	e.open = append(e.open, openCall{def: di, sp: sp, ret: m.word(sp), frameIn: m.frames, tIn: c.Tstates,
		absIn: p.absNow(m), isrIn: p.isrT, val: val})
	e.maxDepth = max(e.maxDepth, len(e.open))
	e.topSP = sp
}

// closeCall ends the innermost open call with the given status.
func (p *Profiler) closeCall(m *Machine, status string) {
	e := p.ev
	o := e.open[len(e.open)-1]
	e.open = e.open[:len(e.open)-1]
	d := &e.calls[o.def]
	f, t, abs := m.frames, m.CPU.Tstates, p.absNow(m)
	incl := abs - o.absIn
	isr := p.isrT - o.isrIn
	excl := incl - isr
	self := excl - o.childExcl
	if n := len(e.open); n > 0 {
		e.open[n-1].childExcl += excl
	}
	e.setTop()
	switch status {
	case "ret":
		first := d.st.Count == 0
		d.st.Count++
		d.st.Excl.add(excl, o.frameIn, f, first)
		d.st.Incl.add(incl, o.frameIn, f, first)
		d.st.Self.add(self, o.frameIn, f, first)
		d.frameN++
		d.frameM = max(d.frameM, excl)
	case "abandoned":
		d.st.Abandoned++
	default:
		d.st.Open++
	}
	if !e.want(f) {
		return
	}
	b := append(e.buf[:0], `{"type":"call","name":`...)
	b = append(b, d.quoted...)
	b = append(b, `,"status":"`...)
	b = append(b, status...)
	b = append(b, '"')
	b = appendKV(b, "depth", int64(len(e.open)))
	b = appendKV(b, "frame_in", int64(o.frameIn))
	b = appendKV(b, "t_in", int64(o.tIn))
	b = appendKV(b, "frame_out", int64(f))
	b = appendKV(b, "t_out", int64(t))
	b = appendKV(b, "abs_t_in", o.absIn)
	b = appendKV(b, "abs_t_out", abs)
	b = appendKV(b, "t_incl", incl)
	b = appendKV(b, "t_isr", isr)
	b = appendKV(b, "t_excl", excl)
	b = appendKV(b, "t_self", self)
	if o.val >= 0 {
		b = appendKV(b, "val", int64(o.val))
	}
	e.buf = append(b, "}\n"...)
	e.write()
}

func appendKV(b []byte, k string, v int64) []byte {
	b = append(b, ',', '"')
	b = append(b, k...)
	b = append(b, '"', ':')
	return strconv.AppendInt(b, v, 10)
}

// FrameCall is one profiled routine's returned calls in one frame (by exit
// frame): their number and the largest t_excl.
type FrameCall struct {
	Name    string
	N       int
	MaxExcl int64
}
