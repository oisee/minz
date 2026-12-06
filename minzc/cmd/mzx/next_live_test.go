package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/minz/minzc/pkg/nextzx"
)

// nextLiveTestProgram is a small Z80N program for $8000: it sets ULA palette
// entry 16 (paper/border 0) through NextReg $40/$41, turns on tone A of AY 1
// and AY 2, then loops: border = E, a pixel byte and an attribute byte at
// offset E, AY 1 tone A period = E, AY 2 tone A period = E rotated, E++, and
// a delay of about two thirds of a frame, so the picture and the sound
// change from frame to frame.
func nextLiveTestProgram() []byte {
	p := []byte{
		0xED, 0x91, 0x40, 0x10, // NEXTREG $40,$10
		0xED, 0x91, 0x41, 0xE0, // NEXTREG $41,$E0 (red)
	}
	for _, chip := range []byte{0xFF, 0xFE} { // select AY 1, AY 2 (%1LR111cc)
		p = append(p,
			0x01, 0xFD, 0xFF, 0x3E, chip, 0xED, 0x79, // LD BC,$FFFD; LD A,chip; OUT (C),A
			0x3E, 0x07, 0xED, 0x79, 0x06, 0xBF, 0x3E, 0x3E, 0xED, 0x79, // R7 = $3E: tone A only
			0x06, 0xFF, 0x3E, 0x08, 0xED, 0x79, 0x06, 0xBF, 0x3E, 0x0F, 0xED, 0x79, // R8 = 15
		)
	}
	p = append(p, 0x1E, 0x00) // LD E,0
	loop := 0x8000 + len(p)
	p = append(p,
		0x7B, 0xD3, 0xFE, // LD A,E; OUT ($FE),A
		0x26, 0x40, 0x6B, 0x73, // LD H,$40; LD L,E; LD (HL),E
		0x26, 0x58, 0x73, // LD H,$58; LD (HL),E
		0x01, 0xFD, 0xFF, 0x3E, 0xFF, 0xED, 0x79, // AY 1
		0xAF, 0xED, 0x79, 0x06, 0xBF, 0x7B, 0xED, 0x79, // R0 = E
		0x06, 0xFF, 0x3E, 0xFE, 0xED, 0x79, // AY 2
		0xAF, 0xED, 0x79, 0x06, 0xBF, 0x7B, 0x07, 0xED, 0x79, // R0 = E rotated left
		0x1C,             // INC E
		0x21, 0x08, 0x07, // LD HL,1800
		0x2B, 0x7C, 0xB5, 0x20, 0xFB, // DEC HL; LD A,H; OR L; JR NZ,-5
		0xC3, byte(loop), byte(loop>>8), // JP loop
	)
	return p
}

func writeNextLiveProgram(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "prog.bin")
	if err := os.WriteFile(bin, nextLiveTestProgram(), 0o644); err != nil {
		t.Fatal(err)
	}
	return bin
}

func pngCRC(t *testing.T, path string) uint32 {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	rgba := image.NewRGBA(image.Rect(0, 0, nextzx.ScreenW, nextzx.ScreenH))
	draw.Draw(rgba, rgba.Rect, img, image.Point{}, draw.Src)
	return crc32.ChecksumIEEE(rgba.Pix)
}

// The window's per-tick stepping runs exactly the frames of the headless
// run: the same framebuffer every frame and the same mixed audio (compared
// through the --wav file the headless run writes).
func TestNextWindowStepMatchesHeadless(t *testing.T) {
	const frames = 40
	bin := writeNextLiveProgram(t)
	out := t.TempDir()
	wav := filepath.Join(out, "a.wav")
	runNext([]string{"--model", "next", "--run", bin + "@$8000", "--frames", fmt.Sprint(frames),
		"--dump-frames", out, "--wav", wav})

	c := parseNextArgs([]string{"--model", "next", "--run", bin + "@$8000"})
	if w, err := c.wantsWindow(true); err != nil || !w {
		t.Fatalf("no headless flag given: window %v, %v", w, err)
	}
	live, err := newNextLive(c, true)
	if err != nil {
		t.Fatal(err)
	}
	defer live.close()
	var crcs []uint32
	var allL, allR []float64
	live.onFrame = func(m *nextzx.Machine) {
		crcs = append(crcs, crc32.ChecksumIEEE(m.Framebuffer()))
		l, r := m.FrameAudio()
		allL = append(allL, l...)
		allR = append(allR, r...)
	}
	buf := make([]byte, 1<<16)
	for i := 0; i < frames; i++ {
		if more, err := live.tick(nextInput{}); !more || err != nil {
			t.Fatalf("tick %d: %v %v", i, more, err)
		}
		// the ring holds exactly this frame, converted at the live gain
		l, r := live.m.FrameAudio()
		want := nextzx.AppendPCM16(nil, l, r, nextLiveGain)
		n, _ := live.audio.Read(buf)
		if !bytes.Equal(buf[:n], want) || live.audio.queued() != 0 {
			t.Fatalf("frame %d: ring gave %d bytes, want %d", i, n, len(want))
		}
	}
	if len(crcs) != frames {
		t.Fatalf("%d frames run", len(crcs))
	}
	distinct := map[uint32]bool{}
	for i, got := range crcs {
		distinct[got] = true
		if want := pngCRC(t, filepath.Join(out, fmt.Sprintf("frame_%05d.png", i))); got != want {
			t.Fatalf("frame %d: window CRC %08X, headless %08X", i, got, want)
		}
	}
	if len(distinct) < frames/2 {
		t.Fatalf("only %d distinct frames: the program does not exercise the comparison", len(distinct))
	}
	wb, err := os.ReadFile(wav)
	if err != nil {
		t.Fatal(err)
	}
	peak := 1e-9
	for i := range allL {
		peak = math.Max(peak, math.Max(math.Abs(allL[i]), math.Abs(allR[i])))
	}
	if peak < 0.01 {
		t.Fatalf("peak %v: the program makes no sound", peak)
	}
	want := nextzx.AppendPCM16(nil, allL, allR, 0.9*32767/peak)
	if len(wb) != 44+len(want) || !bytes.Equal(wb[44:], want) {
		t.Fatalf("audio differs: wav %d bytes, live %d", len(wb)-44, len(want))
	}
	if binary.LittleEndian.Uint32(wb[24:]) != nextzx.SampleRate {
		t.Fatal("wav sample rate")
	}

	// Restart reloads through the shared loader and runs the same frames again.
	if _, err := live.tick(nextInput{restart: true}); err != nil {
		t.Fatal(err)
	}
	if got := crcs[len(crcs)-1]; got != crcs[0] {
		t.Fatalf("after restart: frame 0 CRC %08X, want %08X", got, crcs[0])
	}
}

func TestNextWindowControls(t *testing.T) {
	bin := writeNextLiveProgram(t)
	c := parseNextArgs([]string{"--model", "next", "--run", bin + "@$8000", "--window", "--frames", "20"})
	live, err := newNextLive(c, true)
	if err != nil {
		t.Fatal(err)
	}
	defer live.close()
	tick := func(in nextInput) bool {
		t.Helper()
		more, err := live.tick(in)
		if err != nil {
			t.Fatal(err)
		}
		return more
	}
	tick(nextInput{})
	tick(nextInput{pause: true})
	if live.m.Frames() != 1 || !live.paused {
		t.Fatalf("pause: %d frames", live.m.Frames())
	}
	if s := live.title(); s != "mzx next  frame 1  3.5 MHz  PAUSED" {
		t.Fatalf("title %q", s)
	}
	tick(nextInput{})
	tick(nextInput{step: true})
	if live.m.Frames() != 2 {
		t.Fatalf("step: %d frames", live.m.Frames())
	}
	tick(nextInput{pause: true, turbo: true})
	if live.m.Frames() != 2+nextTurboFrames || live.audio.queued() != 2*nextzx.SampleRate/50*4 {
		t.Fatalf("turbo: %d frames, %d bytes queued (only the two normal frames)", live.m.Frames(), live.audio.queued())
	}
	for tick(nextInput{}) {
	}
	if live.m.Frames() != 20 {
		t.Fatalf("--window --frames 20 stopped after %d frames", live.m.Frames())
	}
	if tick(nextInput{}) || live.m.Frames() != 20 {
		t.Fatal("ran past the frame limit")
	}
	live.maxFrames = 0
	if tick(nextInput{quit: true}) || live.m.Frames() != 20 {
		t.Fatal("quit ran a frame")
	}
}

// The host cursor moves the Kempston mouse one count per Next pixel inside
// the window (fractions carried over, Y counting up), and the buttons and
// wheel follow the input; leaving the window drops the reference point.
func TestNextWindowMouse(t *testing.T) {
	bin := writeNextLiveProgram(t)
	live, err := newNextLive(parseNextArgs([]string{"--model", "next", "--run", bin + "@$8000"}), false)
	if err != nil {
		t.Fatal(err)
	}
	defer live.close()
	at := func(x, y float64) nextInput { return nextInput{mouseIn: true, mouseX: x, mouseY: y} }
	live.tick(at(100, 100))
	live.tick(at(110.5, 90))
	if x, y := live.m.ReadPort(0xFBDF), live.m.ReadPort(0xFFDF); x != 10 || y != 10 {
		t.Fatalf("after (+10.5, -10): x %d y %d, want 10, 10", x, y)
	}
	live.tick(at(111, 90)) // the half count left over completes one
	if x := live.m.ReadPort(0xFBDF); x != 11 {
		t.Fatalf("carried fraction: x %d, want 11", x)
	}
	live.tick(nextInput{mouseButtons: 1, mouseWheel: 1}) // outside the picture
	if b := live.m.ReadPort(0xFADF); b != 0xFD {
		t.Fatalf("left button, wheel up: %02X, want FD", b)
	}
	live.tick(at(0, 0)) // a new reference point: no jump
	if x := live.m.ReadPort(0xFBDF); x != 11 {
		t.Fatalf("re-entry moved the mouse: x %d", x)
	}
}

// The audio queue never holds more than its capacity: the oldest samples go.
func TestPCMRingBounded(t *testing.T) {
	q := newPCMRing(16)
	for i := 0; i < 5; i++ {
		q.write([]byte{byte(i), byte(i), byte(i), byte(i), byte(i + 10), byte(i + 10), byte(i + 10), byte(i + 10)})
	}
	if q.queued() != 16 {
		t.Fatalf("queued %d", q.queued())
	}
	buf := make([]byte, 64)
	n, _ := q.Read(buf)
	want := []byte{3, 3, 3, 3, 13, 13, 13, 13, 4, 4, 4, 4, 14, 14, 14, 14}
	if !bytes.Equal(buf[:n], want) {
		t.Fatalf("got % X", buf[:n])
	}
	if n, _ := q.Read(buf); n != 64 || !bytes.Equal(buf[:n], make([]byte, 64)) {
		t.Fatalf("empty queue: %d bytes", n)
	}
}

func TestNextWindowSelection(t *testing.T) {
	for _, c := range []struct {
		args          []string
		build, window bool
		err           bool
	}{
		{[]string{"--run", "a@1"}, true, true, false},
		{[]string{"--run", "a@1", "--no-audio", "--scale", "2", "--speed", "3"}, true, true, false},
		{[]string{"--run", "a@1"}, false, false, false},
		{[]string{"--run", "a@1", "--frames", "5"}, true, false, false},
		{[]string{"--run", "a@1", "--headless"}, true, false, false},
		{[]string{"--run", "a@1", "--every", "2"}, true, false, false},
		{[]string{"--run", "a@1", "--stats"}, true, false, false},
		{[]string{"--run", "a@1", "--mouse-click", "3"}, true, false, false},
		{[]string{"--run", "a@1", "--window", "--frames", "5"}, true, true, false},
		{[]string{"--run", "a@1", "--window", "--wav", "x.wav"}, true, false, true},
		{[]string{"--run", "a@1", "--window", "--headless"}, true, false, true},
		{[]string{"--run", "a@1", "--window"}, false, false, true},
		{[]string{"--run", "a@1", "--scale", "0"}, true, false, true},
	} {
		w, err := parseNextArgs(append([]string{"--model", "next"}, c.args...)).wantsWindow(c.build)
		if w != c.window || (err != nil) != c.err {
			t.Errorf("%v (window build %v): window %v, err %v", c.args, c.build, w, err)
		}
	}
}
