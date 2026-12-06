package nextzx

import (
	"bytes"
	"math"
	"testing"
)

// ulaNextScene puts a pixel pattern %10000000 with attribute at in the first
// character cell, selects the first ULA palette for writing with ULANext
// on, and sets the colours used by the checks: entry i = colour 9-bit
// i*3+1 for the indices the test reads.
func ulaNextScene(m *Machine, at, format byte, idx ...byte) {
	m.Poke(0x4000, 0x80)
	m.Poke(0x5800, at)
	m.SetNextReg(0x43, 0x01) // ULA first palette, ULANext on
	m.SetNextReg(0x42, format)
	for _, i := range idx {
		m.SetNextReg(0x40, i)
		m.SetNextReg(0x41, ulaNextTestColour(i))
	}
}

func ulaNextTestColour(i byte) byte { return i*7 + 0x25 }

// ULANext (nextreg.txt $42/$43, zxula.vhd "ULAnext"): ink = attr AND
// format at index 0+, paper = attr bits above the format at 128+, border =
// 128 + border colour; no bright.
func TestULANextInkPaperBorder(t *testing.T) {
	m := New()
	idle(m)
	m.out(0xFE, 5)
	// format $0F: ink $A3&$0F = 3, paper $A3>>4 = $0A -> 138, border 133
	ulaNextScene(m, 0xA3, 0x0F, 3, 138, 133)
	m.Render()
	for _, c := range []struct {
		x, y int
		idx  byte
		what string
	}{{32, 32, 3, "ink"}, {33, 32, 138, "paper"}, {0, 0, 133, "border"}} {
		if got, want := fbAt(m, c.x, c.y), rgbOf(rgb8to9(ulaNextTestColour(c.idx))); got != want {
			t.Errorf("%s: %v, want entry %d %v", c.what, got, c.idx, want)
		}
	}
	// format 7 (the reset value): attribute bit 6 is paper, not bright.
	m = New()
	idle(m)
	ulaNextScene(m, 0x45, 0x07, 5, 128+8)
	m.Render()
	if got, want := fbAt(m, 33, 32), rgbOf(rgb8to9(ulaNextTestColour(136))); got != want {
		t.Errorf("format 7 paper: %v, want entry 136 %v", got, want)
	}
	if got, want := fbAt(m, 32, 32), rgbOf(rgb8to9(ulaNextTestColour(5))); got != want {
		t.Errorf("format 7 ink: %v, want entry 5 %v", got, want)
	}
}

// Format $FF: every attribute bit is ink; paper and border are the fallback
// colour $4A. Any other format outside the list keeps ink = attr AND format,
// paper from the fallback colour, border from 128 + border.
func TestULANextFullInkAndOddFormat(t *testing.T) {
	m := New()
	idle(m)
	m.out(0xFE, 2)
	m.SetNextReg(0x4A, 0x1C)
	ulaNextScene(m, 0xC9, 0xFF, 0xC9, 130)
	m.Render()
	fb := rgbOf(rgb8to9(0x1C))
	if got, want := fbAt(m, 32, 32), rgbOf(rgb8to9(ulaNextTestColour(0xC9))); got != want {
		t.Errorf("$FF ink: %v, want %v", got, want)
	}
	if got := fbAt(m, 33, 32); got != fb {
		t.Errorf("$FF paper: %v, want fallback %v", got, fb)
	}
	if got := fbAt(m, 0, 0); got != fb {
		t.Errorf("$FF border: %v, want fallback %v", got, fb)
	}
	m.SetNextReg(0x42, 0x05) // not a solid run of low bits
	m.SetNextReg(0x40, 0xC9&5)
	m.SetNextReg(0x41, ulaNextTestColour(0xC9&5))
	m.Render()
	if got, want := fbAt(m, 32, 32), rgbOf(rgb8to9(ulaNextTestColour(0xC9&5))); got != want {
		t.Errorf("format 5 ink: %v, want %v", got, want)
	}
	if got := fbAt(m, 33, 32); got != fb {
		t.Errorf("format 5 paper: %v, want fallback %v", got, fb)
	}
	if got, want := fbAt(m, 0, 0), rgbOf(rgb8to9(ulaNextTestColour(130))); got != want {
		t.Errorf("format 5 border: %v, want entry 130 %v", got, want)
	}
	// ULANext off again: the classic layout (paper 16 + 1, border 16 + 2).
	m.SetNextReg(0x43, 0)
	m.Render()
	if got, want := fbAt(m, 0, 0), rgbOf(m.Palette(0, 18)); got != want {
		t.Errorf("ULANext off: border %v, want %v", got, want)
	}
}

func TestULANextIndexTable(t *testing.T) {
	for _, c := range []struct {
		at, format byte
		ink        bool
		idx        byte
		bgnd       bool
	}{
		{0xFF, 0x01, false, 0xFF, false}, // 128 + $7F
		{0xFF, 0x01, true, 0x01, false},
		{0xFF, 0x7F, false, 0x81, false},
		{0x80, 0x3F, false, 0x82, false},
		{0x5A, 0xFF, true, 0x5A, false},
		{0x5A, 0xFF, false, 0, true},
		{0x5A, 0x00, false, 0, true},
		{0x5A, 0x00, true, 0x00, false},
	} {
		idx, bg := ulaNextIndex(c.at, c.format, c.ink)
		if idx != c.idx && !c.bgnd || bg != c.bgnd {
			t.Errorf("attr %02X format %02X ink %v: %02X %v, want %02X %v", c.at, c.format, c.ink, idx, bg, c.idx, c.bgnd)
		}
	}
}

// A beeper edge lands on the sample that covers its T-state: an EAR write at
// the middle of the frame leaves the first half silent and the second half
// at the EAR level (minus the slow DC filter).
func TestBeeperEdgePosition(t *testing.T) {
	m := New()
	ft := m.FrameT()
	n := SampleRate / 50
	m.CPU.Tstates = ft / 2
	m.out(0x00FE, 0x10)
	l, r := make([]float64, n), make([]float64, n)
	m.beeperMix(l, r, ft)
	half := n / 2 // ft/2 is exactly the start of sample n/2 (ft = 70908, n = 882)
	for i := 0; i < half; i++ {
		if l[i] != 0 || r[i] != 0 {
			t.Fatalf("sample %d before the edge: %v %v", i, l[i], r[i])
		}
	}
	if math.Abs(l[half]-beepEarLevel) > 1e-12 || l[half] != r[half] {
		t.Fatalf("first sample after the edge %v/%v, want %v on both channels", l[half], r[half], beepEarLevel)
	}
	// then the 20 Hz high-pass filter decays it by beepHP per sample
	if want := beepEarLevel * math.Pow(beepHP, float64(n-1-half)); math.Abs(l[n-1]-want) > 1e-9 {
		t.Fatalf("last sample %v, want %v", l[n-1], want)
	}
	// An edge part-way through a sample gives the mean level over it.
	m = New()
	m.CPU.Tstates = ft/2 + 40 // half of a sample of about 80.4 T
	m.out(0x00FE, 0x10)
	clear(l)
	clear(r)
	m.beeperMix(l, r, ft)
	if want := beepEarLevel * (float64(ft)/float64(n) - 40) / (float64(ft) / float64(n)); math.Abs(l[half]-want) > 1e-12 {
		t.Fatalf("partial sample %v, want %v", l[half], want)
	}
	// MIC alone is a quarter of EAR.
	m = New()
	m.out(0x00FE, 0x08)
	clear(l)
	clear(r)
	m.beeperMix(l, r, ft)
	if math.Abs(l[0]-beepMicLevel) > 1e-12 {
		t.Fatalf("MIC level %v, want %v", l[0], beepMicLevel)
	}
}

// beepProgram toggles EAR every 200 T for count edges (a square wave of
// about 8.75 kHz at 3.5 MHz), then idles. Border writes keep bit 4 = 0 when
// ear is false.
func beepProgram(ear bool) []byte {
	x := byte(0x10)
	if !ear {
		x = 0x07 // border colours only
	}
	return []byte{
		0xF3,       // DI
		0xAF,       // XOR A
		0x0E, 0x64, // LD C,100
		// loop:
		0xEE, x, // XOR x
		0xD3, 0xFE, // OUT ($FE),A
		0x06, 0x0D, // LD B,13
		0x10, 0xFE, // DJNZ $ (13*13-5 = 164 T)
		0x0D,       // DEC C
		0x20, 0xF5, // JR NZ,loop
		0x18, 0xFE, // JR $
	}
}

func TestBeeperSquareWaveAndSilence(t *testing.T) {
	m := New()
	m.Load(0x8000, beepProgram(true))
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	m.KeepAudio(true)
	m.RunFrame()
	if got := m.BeeperEdges(); got != 100 {
		t.Fatalf("beeper edges %d, want 100", got)
	}
	l, r := m.FrameAudio()
	cross, peak := 0, 0.0
	for i := 1; i < len(l); i++ {
		if (l[i-1] < 0) != (l[i] < 0) {
			cross++
		}
		peak = math.Max(peak, math.Abs(l[i]))
		if l[i] != r[i] {
			t.Fatalf("sample %d: L %v R %v, want the beeper centred", i, l[i], r[i])
		}
	}
	// 100 edges of 200 T over about 20000 T: some 100 sign changes.
	if cross < 80 || cross > 110 || peak < 0.3*beepEarLevel || peak > beepEarLevel {
		t.Fatalf("square wave: %d sign changes, peak %v", cross, peak)
	}
	var wav bytes.Buffer
	if err := m.WriteWAV(&wav, 0.9); err != nil {
		t.Fatal(err)
	}
	if bytes.Count(wav.Bytes()[44:], []byte{0, 0, 0, 0}) == len(l) {
		t.Fatal("WAV is silent")
	}

	// The same program writing border colours only: output identical to a
	// machine that never writes port $FE.
	a, b := New(), New()
	a.Load(0x8000, beepProgram(false))
	b.Load(0x8000, []byte{0xF3, 0x18, 0xFE})
	for _, x := range []*Machine{a, b} {
		x.CPU.SetPC(0x8000)
		x.CPU.SetSP(0xBFF0)
		x.SetNextReg(0x40, 0) // keep the two runs alike apart from the program
		x.RunFrame()
		x.RunFrame()
	}
	al, ar := a.FrameAudio()
	bl, br := b.FrameAudio()
	for i := range al {
		if al[i] != bl[i] || ar[i] != br[i] {
			t.Fatalf("sample %d differs without EAR/MIC writes: %v %v / %v %v", i, al[i], ar[i], bl[i], br[i])
		}
	}
	if a.BeeperEdges() != 0 {
		t.Fatalf("border-only writes counted %d beeper edges", a.BeeperEdges())
	}
}

// NextReg $06 bit 6 with the internal speaker enabled ($08 bit 4, hard reset
// 1) sends the beeper to the internal speaker only: nothing in the mix.
func TestBeeperExclusiveSpeaker(t *testing.T) {
	m := New()
	m.SetNextReg(0x06, 0x40)
	m.out(0xFE, 0x10)
	if m.BeeperEdges() != 0 {
		t.Fatal("exclusive speaker mode: beeper in the mix")
	}
	m.SetNextReg(0x08, 0x00) // internal speaker off: exc_i = 0 again
	m.out(0xFE, 0x00)
	m.out(0xFE, 0x10)
	if m.BeeperEdges() != 1 {
		t.Fatalf("speaker disabled: %d edges, want 1", m.BeeperEdges())
	}
}

// An edge written after the frame end (an instruction that ran past it)
// takes effect at the start of the next frame.
func TestBeeperEdgePastFrameEnd(t *testing.T) {
	m := New()
	ft := m.FrameT()
	n := SampleRate / 50
	m.CPU.Tstates = ft + 10
	m.out(0xFE, 0x10)
	l, r := make([]float64, n), make([]float64, n)
	m.beeperMix(l, r, ft)
	for i := range l {
		if l[i] != 0 {
			t.Fatalf("frame 1 sample %d = %v, want silence", i, l[i])
		}
	}
	m.beeperMix(l, r, ft)
	if l[0] <= 0 || l[0] >= beepEarLevel {
		t.Fatalf("frame 2 sample 0 = %v, want the edge 10 T into it", l[0])
	}
}
