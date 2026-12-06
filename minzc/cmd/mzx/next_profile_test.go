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
