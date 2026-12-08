package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/nextzx"
)

// --profile writes one JSON line per frame and a summary to stderr; --snap N
// writes the snapshot directory after frame N.
func TestRunNextProfileAndSnap(t *testing.T) {
	dir := t.TempDir()
	prog := []byte{
		0xED, 0x91, 0x50, 0x00, // NEXTREG $50,0: RAM page 0 at $0000 (the handler, --load-page)
		0xED, 0x56, 0xFB, // IM 1; EI
		0x3E, 0x07, 0xD3, 0x9F, // LD A,7; OUT ($9F),A: tag 7 (--profile-tag-port $9F)
		0x76, 0x18, 0xFD, // HALT; JR $-1
	}
	handler := append(make([]byte, 0x38), 0xF5, 0xF1, 0xFB, 0xC9) // PUSH AF; POP AF; EI; RET
	bin, hnd := filepath.Join(dir, "p.bin"), filepath.Join(dir, "h.bin")
	if err := os.WriteFile(bin, prog, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hnd, handler, 0o644); err != nil {
		t.Fatal(err)
	}
	prof, snap := filepath.Join(dir, "prof.jsonl"), filepath.Join(dir, "snap")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	runNext([]string{"--model", "next", "--load-page", hnd + "@0", "--run", bin + "@$8000", "--frames", "4",
		"--profile", prof, "--profile-tag-port", "$9F", "--snap", "2", "--snap-dir", snap})
	os.Stderr = old
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	stderr, _ := io.ReadAll(r)

	f, err := os.Open(prof)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }() // read-only
	var rows []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var row map[string]any
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			t.Fatalf("%s: %v", sc.Text(), err)
		}
		rows = append(rows, row)
	}
	if len(rows) != 4 {
		t.Fatalf("%d lines", len(rows))
	}
	// frame 1 onwards: handler 48 T, JR + HALT 16 T (tag 7), the rest halted;
	// the interrupt is taken at the end of the HALT step that crosses the frame
	// start (under 4 T late)
	last := rows[3]
	if late, _ := last["int_late"].(float64); last["t_isr"] != 48.0 || last["t_main"] != 16.0 || last["t_halt"] != 70908.0-64 || late < 0 || late >= 4 {
		t.Fatalf("frame 3: %v", last)
	}
	if tags, _ := last["tags"].(map[string]any); len(tags) != 1 || tags["7"] != 16.0 {
		t.Fatalf("tags: %v", last["tags"])
	}
	for _, col := range []string{"t_total", "t_isr", "t_halt", "t_main", "int_lost", "int_late", "tag 7"} {
		if !strings.Contains(string(stderr), col) {
			t.Fatalf("summary has no %s:\n%s", col, stderr)
		}
	}
	s, err := nextzx.ReadSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	if s.State.Frames != 3 || s.State.MMU[0] != 0 || s.State.CPU.IM != 1 || !s.State.CPU.Halted || s.RAM[0x38] != 0xF5 {
		t.Fatalf("snapshot %+v", s.State)
	}
}

// captureStderr runs f with os.Stderr redirected and returns what it wrote.
func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan []byte)
	go func() { b, _ := io.ReadAll(r); done <- b }()
	f()
	os.Stderr = old
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return string(<-done)
}

// --profile-call / --profile-mark stream records to --profile-events, write
// the aggregates to --profile-summary and stderr; --profile-frames limits
// the records; the --profile lines are unchanged by marks and gain only
// "calls" with calls.
func TestRunNextCallProfile(t *testing.T) {
	dir := t.TempDir()
	prog := []byte{
		0xF3, 0x06, 0x00, // DI; LD B,0
		0xCD, 0x00, 0x90, // loop: CALL f
		0x18, 0xFB, // JR loop
	}
	prog = append(prog, make([]byte, 0x1000-len(prog))...)
	prog = append(prog, 0x04, 0xC9) // f ($9000): INC B; RET
	bin := filepath.Join(dir, "p.bin")
	if err := os.WriteFile(bin, prog, 0o644); err != nil {
		t.Fatal(err)
	}
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	base := []string{"--model", "next", "--run", bin + "@8000", "--frames", "3"}
	plain, marked, called := filepath.Join(dir, "a.jsonl"), filepath.Join(dir, "b.jsonl"), filepath.Join(dir, "c.jsonl")
	captureStderr(t, func() { runNext(append(base, "--profile", plain)) })
	captureStderr(t, func() { runNext(append(base, "--profile", marked, "--profile-mark", "m=8003")) })
	ev, sum := filepath.Join(dir, "ev.jsonl"), filepath.Join(dir, "sum.json")
	stderr := captureStderr(t, func() {
		runNext(append(base, "--profile", called, "--profile-call", "f=$9000:B", "--profile-mark", "m=8003",
			"--profile-events", ev, "--profile-summary", sum, "--profile-frames", "1-1"))
	})
	if read(plain) != read(marked) {
		t.Fatalf("marks changed the per-frame lines:\n%s\n%s", read(plain), read(marked))
	}
	pl, cl := strings.Split(read(plain), "\n"), strings.Split(read(called), "\n")
	for i := range pl {
		if pl[i] == "" {
			continue
		}
		if !strings.HasPrefix(cl[i], strings.TrimSuffix(pl[i], "}")+`,"calls":{"f":{"n":`) {
			t.Fatalf("line %d:\n%s\n%s", i, pl[i], cl[i])
		}
	}
	var s nextzx.EventSummary
	if err := json.Unmarshal([]byte(read(sum)), &s); err != nil {
		t.Fatal(err)
	}
	c, mk := s.Calls[0], s.Marks[0]
	// each loop iteration: CALL 17 + INC B 4 + RET 10 + JR 12
	if s.Format != nextzx.SummaryFormat || c.Name != "f" || c.Excl.Min != 14 || c.Excl.Max != 14 || c.Count < 3*70908/43-2 ||
		mk.Count != c.Count+c.Open || mk.FirstFrame != 0 || mk.LastFrame != 2 || s.Frames != 3 {
		t.Fatalf("summary %+v", s)
	}
	n := 0
	for i, l := range strings.Split(strings.TrimSpace(read(ev)), "\n") {
		var r map[string]any
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			continue // header
		}
		n++
		if f, _ := r["frame_out"].(float64); r["type"] == "call" && f != 1 {
			t.Fatalf("record outside the window: %s", l)
		}
		if f, _ := r["frame"].(float64); r["type"] == "mark" && f != 1 {
			t.Fatalf("record outside the window: %s", l)
		}
		if _, ok := r["val"]; ok != (r["type"] == "call") {
			t.Fatalf("val: %s", l)
		}
	}
	if n == 0 || int64(n) != s.RecordsWritten || s.RecordsFiltered == 0 {
		t.Fatalf("%d records, summary %+v", n, s)
	}
	for _, w := range []string{"call profile: 3 frames", "call f", "mark m", "filtered"} {
		if !strings.Contains(stderr, w) {
			t.Fatalf("stderr has no %q:\n%s", w, stderr)
		}
	}
}

func TestParseFrameRange(t *testing.T) {
	for s, w := range map[string][2]uint64{"3-7": {3, 7}, "5-": {5, 1<<64 - 1}, "-9": {0, 9}, "4": {4, 4}} {
		a, b, err := parseFrameRange("--profile-frames", s)
		if err != nil || a != w[0] || b != w[1] {
			t.Fatalf("%q: %d %d %v", s, a, b, err)
		}
	}
	for _, s := range []string{"", "-", "x", "9-3", "1-2-3"} {
		if _, _, err := parseFrameRange("--profile-frames", s); err == nil {
			t.Fatalf("%q accepted", s)
		}
	}
}
