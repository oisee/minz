package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeBin(t *testing.T, code []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "prog.bin")
	if err := os.WriteFile(p, code, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDebugPorts(t *testing.T) {
	prog := []byte{
		0x3E, 'H', 0xD3, 0x30, // LD A,'H' / OUT (30h),A
		0x3E, 'i', 0xD3, 0x30, // LD A,'i' / OUT (30h),A
		0xD3, 0x40, // OUT (40h),A: reset the cycle counter
		0x00, 0x00, // NOP / NOP
		0xD3, 0x41, // OUT (41h),A: print the cycles since OUT (40h)
		0x3E, 0x07, 0xD3, 0x00, // LD A,7 / OUT (00h),A
	}
	var out, errb bytes.Buffer
	code := run([]string{writeBin(t, prog)}, &out, &errb)
	if code != 7 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	// 2 NOPs + the 2 fetches and the I/O cycle of OUT (41h),A.
	want := "HiDebug OUT(0x41): 5 CPU cycles elapsed since last OUT(0x40)\nEmulator shutdown triggered by writing 0x7 IO 0x0\n"
	if out.String() != want {
		t.Fatalf("stdout %q, want %q", out.String(), want)
	}
}

func TestZ80ModeOrigin(t *testing.T) {
	// Z80 mode at {MBASE=05h, 0100h}: JP.LIL to ADL code at 050200h, which
	// exits with MBASE.
	full := make([]byte, 0x204)
	copy(full[0x100:], []byte{0x5B, 0xC3, 0x00, 0x02, 0x05}) // JP.LIL 050200h
	copy(full[0x200:], []byte{0xED, 0x6E, 0xD3, 0x00})       // LD A,MB / OUT (00h),A
	var out, errb bytes.Buffer
	code := run([]string{"-org", "050000", "-entry", "0100", "-adl=false", "-mbase", "5", "-max-cycles", "1000", writeBin(t, full)}, &out, &errb)
	if code != 5 {
		t.Fatalf("exit %d (want MBASE 5), stderr %q", code, errb.String())
	}
}

func TestTrapAndLimits(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{writeBin(t, []byte{0xED, 0x77})}, &out, &errb); code != 4 || !strings.Contains(errb.String(), "illegal instruction at 040000") {
		t.Fatalf("trap: exit %d, stderr %q", code, errb.String())
	}
	errb.Reset()
	if code := run([]string{"-max-cycles", "100", writeBin(t, []byte{0x18, 0xFE})}, &out, &errb); code != 2 {
		t.Fatalf("limit: exit %d, stderr %q", code, errb.String())
	}
	errb.Reset()
	if code := run([]string{writeBin(t, []byte{0xF3, 0x76})}, &out, &errb); code != 3 {
		t.Fatalf("halt: exit %d, stderr %q", code, errb.String())
	}
}
