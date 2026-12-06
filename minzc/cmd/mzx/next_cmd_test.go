package main

import (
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
