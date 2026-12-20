package main

import (
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsNextModel(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"--model", "next", "--run", "a@1"}, true},
		{[]string{"--model=next"}, true},
		{[]string{"-model", "next"}, true},
		{[]string{"--model", "pentagon"}, false},
		{[]string{"--run", "next"}, false},
	} {
		if got := isNextModel(c.args); got != c.want {
			t.Errorf("%v: %v", c.args, got)
		}
	}
}

// --sd serves RST $08 file calls from a host directory; --video selects the timing.
func TestRunNextSD(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("NEXT"), 0o644); err != nil {
		t.Fatal(err)
	}
	prog := []byte{
		0xF3,
		0xDD, 0x21, 0x20, 0x80, 0x06, 0x01, 0xCF, 0x9A, // LD IX,name; LD B,1; F_OPEN
		0xDD, 0x21, 0x00, 0x90, 0x01, 0x04, 0x00, 0xCF, 0x9D, // LD IX,$9000; LD BC,4; F_READ
		0x76,
	}
	img := make([]byte, 0x20)
	copy(img, prog)
	img = append(img, "f.txt\x00"...)
	bin := filepath.Join(dir, "p.bin")
	if err := os.WriteFile(bin, img, 0o644); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	runNext([]string{"--model", "next", "--video", "hdmi50", "--sd", dir, "--run", bin + "@$8000",
		"--frames", "2", "--peek", "$9000:4", "--stats"})
	os.Stdout = old
	w.Close()
	out, _ := io.ReadAll(r)
	if !strings.Contains(string(out), "9000: 4E 45 58 54") {
		t.Fatalf("output: %s", out)
	}
}

// A bare address after @ is hex, as for the other models; a bare page
// number is decimal; an address that does not fit 16 bits is an error.
func TestSplitNextArgBases(t *testing.T) {
	for _, c := range []struct {
		arg  string
		base int
		want int
		bad  bool
	}{
		{"a.bin@8000", 16, 0x8000, false},
		{"a.bin@$8000", 16, 0x8000, false},
		{"a.bin@0x8000", 16, 0x8000, false},
		{"a.bin@32768", 16, 0, true},
		{"a.bin@16", 10, 16, false},
		{"a.bin@$10", 10, 16, false},
		{"a.bin", 16, 0, true},
	} {
		f, n, err := splitNextArg(c.arg, c.base)
		if (err != nil) != c.bad {
			t.Fatalf("%s: err = %v", c.arg, err)
		}
		if !c.bad && (f != "a.bin" || n != c.want) {
			t.Fatalf("%s: got %s, %#x", c.arg, f, n)
		}
	}
}

// --dot starts a dot command with --dot-args; its return ends the run
// early with the result printed; --nrlog writes the program's NextReg
// writes. Two program options are refused.
func TestRunNextDotAndNRLog(t *testing.T) {
	dir := t.TempDir()
	dot := filepath.Join(dir, "hello.dot")
	// LD A,(HL); NEXTREG $4A,A; XOR A; RET
	if err := os.WriteFile(dot, []byte{0x7E, 0xED, 0x92, 0x4A, 0xAF, 0xC9}, 0o644); err != nil {
		t.Fatal(err)
	}
	nrlog := filepath.Join(dir, "nr.txt")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	runNext([]string{"--model", "next", "--dot", dot, "--dot-args", "Zed", "--frames", "50", "--stats", "--nrlog", nrlog})
	os.Stdout = old
	w.Close()
	out, _ := io.ReadAll(r)
	if !strings.Contains(string(out), "dot command returned in frame 0: ok") || !strings.Contains(string(out), "frames 1 ") {
		t.Fatalf("output: %s", out)
	}
	log, err := os.ReadFile(nrlog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), " 4A 5A 2001 nextreg\n") {
		t.Fatalf("nrlog: %s", log)
	}
	c := parseNextArgs([]string{"--model", "next", "--dot", dot, "--nex", dot})
	if _, err := newNextMachine(c); err == nil || !strings.Contains(err.Error(), "only one") {
		t.Fatalf("two programs: %v", err)
	}
}

// --keys: FRAME:KEY[+KEY][/HOLD]; matrix and extended keys, hold window.
func TestParseNextKeys(t *testing.T) {
	evs, err := parseNextKeys([]string{"10:cs+5", "20:DOWN/2", "30:SS+ENTER+EDIT"})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 3 || evs[0].from != 10 || evs[0].to != 10+nextKeyDefaultHold || len(evs[0].matrix) != 2 ||
		evs[1].to != 22 || evs[1].ext == 0 || len(evs[2].matrix) != 2 || evs[2].ext == 0 {
		t.Fatalf("parsed %+v", evs)
	}
	for _, bad := range []string{"x:A", "10", "10:", "10:WHAT", "-1:A", "10:A/0"} {
		if _, err := parseNextKeys([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// --sdcard boots the card's system: it excludes the program loaders and
// --sd, and its companion flags need it.
func TestNextSDCardFlagConflicts(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "card.img")
	if err := os.WriteFile(img, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--sdcard", img, "--nex", "x.nex"},
		{"--sdcard", img, "--sd", dir},
		{"--sdcard", img, "--rom", "x.rom"},
		{"--sdcard-write", "--run", "x@8000"},
		{"--next-rom", "x.rom", "--run", "x@8000"},
		{"--sdcard", img}, // no FAT volume on the card
	} {
		_, err := newNextMachine(parseNextArgs(append([]string{"--model", "next"}, args...)))
		if err == nil {
			t.Errorf("%v: accepted", args)
		}
	}
}

// --wide saves 640x256 screenshots: an 80-column text tilemap shows both
// half-pixels of each pair; without --wide the PNG stays 320x256.
func TestRunNextWideScreenshot(t *testing.T) {
	dir := t.TempDir()
	prog := []byte{
		0xF3,
		0xED, 0x91, 0x6B, 0xC8, // NEXTREG $6B,$C8: tilemap on, 80x32, text mode
		0x21, 0x00, 0x4C, 0x06, 0x08, // LD HL,$4C00; LD B,8
		0x36, 0xAA, 0x23, 0x10, 0xFB, // loop: LD (HL),$AA; INC HL; DJNZ loop (glyph 0 = %10101010)
		0x18, 0xFE,
	}
	bin := filepath.Join(dir, "p.bin")
	if err := os.WriteFile(bin, prog, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, wide := range []bool{false, true} {
		shot := filepath.Join(dir, "shot.png")
		args := []string{"--model", "next", "--run", bin + "@$8000", "--frames", "2", "--screenshot", shot}
		if wide {
			args = append(args, "--wide")
		}
		runNext(args)
		f, err := os.Open(shot)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		w := 320
		if wide {
			w = 640
		}
		if img.Bounds().Dx() != w || img.Bounds().Dy() != 256 {
			t.Fatalf("wide %v: bounds %v", wide, img.Bounds())
		}
		l, r := img.At(0, 50), img.At(1, 50)
		if wide && l == r {
			t.Fatalf("wide: half-pixels 0 and 1 are both %v", l)
		}
		if !wide && l != r { // tile pixels 0 and 2: both set
			t.Fatalf("320: pixels 0 and 1 differ: %v %v", l, r)
		}
	}
}

// --cpu-wait28 turns the earlier one-wait-per-read 28 MHz model back on;
// without it the machine runs 28 MHz code at nominal speed.
func TestNextCPUWait28Flag(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "p.bin")
	if err := os.WriteFile(bin, []byte{0x76}, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		want bool
	}{{nil, false}, {[]string{"--cpu-wait28"}, true}} {
		args := append([]string{"--model", "next", "--run", bin + "@8000"}, c.args...)
		m, err := newNextMachine(parseNextArgs(args))
		if err != nil {
			t.Fatal(err)
		}
		if m.CPUReadWait28 != c.want {
			t.Errorf("%v: CPUReadWait28 = %v, want %v", c.args, m.CPUReadWait28, c.want)
		}
		m.Close()
	}
}

// Timex hi-res (port $FF = %110): the --wide screenshot shows the 512-pixel
// bitmap at full width, in the port $FF colour (bits 5-3 = 0: black ink on
// bright white paper, which also colours the border); without --wide the
// left pixel of each pair.
func TestRunNextTimexHiResScreenshot(t *testing.T) {
	dir := t.TempDir()
	prog := []byte{
		0xF3,
		0x3E, 0x06, 0xD3, 0xFF, // LD A,6; OUT ($FF),A: hi-res, ink 0
		0x21, 0x00, 0x40, 0x11, 0x01, 0x40, 0x01, 0xFF, 0x17, // LD HL,$4000; LD DE,$4001; LD BC,$17FF
		0x36, 0xAA, 0xED, 0xB0, // LD (HL),$AA; LDIR: first bitmap %10101010, second bitmap 0
		0x18, 0xFE,
	}
	bin := filepath.Join(dir, "p.bin")
	if err := os.WriteFile(bin, prog, 0o644); err != nil {
		t.Fatal(err)
	}
	black, white := [3]uint32{0, 0, 0}, [3]uint32{0xFFFF, 0xFFFF, 0xFFFF}
	for _, wide := range []bool{false, true} {
		shot := filepath.Join(dir, "shot.png")
		args := []string{"--model", "next", "--run", bin + "@$8000", "--frames", "2", "--screenshot", shot}
		if wide {
			args = append(args, "--wide")
		}
		runNext(args)
		f, err := os.Open(shot)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(f)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		rgb := func(x, y int) [3]uint32 {
			r, g, b, _ := img.At(x, y).RGBA()
			return [3]uint32{r, g, b}
		}
		if got := rgb(0, 0); got != white {
			t.Errorf("wide %v: border %v, want bright white", wide, got)
		}
		// screen pixel 0 of row 0: window x 32 (wide 64), y 32
		x0, want1 := 32, black // 320: pixels 0 and 1 are half-pixels 0 and 2, both ink
		if wide {
			x0, want1 = 64, white // wide: half-pixel 1 is paper
		}
		if got := rgb(x0, 32); got != black {
			t.Errorf("wide %v: first pixel %v, want ink", wide, got)
		}
		if got := rgb(x0+1, 32); got != want1 {
			t.Errorf("wide %v: second pixel %v, want %v", wide, got, want1)
		}
		// the second bitmap (half-pixels 8-15 of each column) is paper
		x8 := 32 + 4
		if wide {
			x8 = 64 + 8
		}
		if got := rgb(x8, 32); got != white {
			t.Errorf("wide %v: second bitmap pixel %v, want paper", wide, got)
		}
	}
}
