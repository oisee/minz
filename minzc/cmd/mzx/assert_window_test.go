//go:build mzx_headless

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/pipeline"
	"github.com/minz/minzc/pkg/spectrum"
	"github.com/minz/minzc/pkg/z80asm"
)

// windowMachine compiles a Nanz program, loads it at $8000 of a Pentagon
// and points the CPU at main with interrupts off; it returns the machine
// and the image's symbols.
func windowMachine(t *testing.T, src string) (*spectrum.Machine, map[string]uint16) {
	t.Helper()
	h, err := nanz.Parse(src, "window.nanz")
	if err != nil {
		t.Fatal(err)
	}
	s, err := pipeline.CompileHIRSteps(h, pipeline.DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	r, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\n" + s.Assembly)
	if err != nil || len(r.Errors) > 0 {
		t.Fatalf("assemble: %v %v", err, r.Errors)
	}
	m, err := newBankedModel("pentagon", embedded48ROM, embedded48ROM)
	if err != nil {
		t.Fatal(err)
	}
	for i, b := range r.Binary {
		m.Memory.Write(uint16(0x8000+i), b, false)
	}
	syms := map[string]uint16{}
	for k, v := range r.Symbols {
		syms[k] = uint16(v)
	}
	m.CPU.SetPC(syms["main"])
	m.CPU.SetSP(0xFF00)
	m.CPU.SetIFF1(false)
	m.CPU.SetIFF2(false)
	m.CPU.SetIM(1)
	return m, syms
}

// runWindows checks specs over frames and returns the report and its error.
func runWindows(t *testing.T, src string, frames int, specs ...string) (string, error) {
	t.Helper()
	m, syms := windowMachine(t, src)
	var ws []windowSpec
	for _, s := range specs {
		w, err := parseWindowSpec(s)
		if err != nil {
			t.Fatal(err)
		}
		ws = append(ws, w)
	}
	c, err := newWindowChecker(ws, syms)
	if err != nil {
		t.Fatal(err)
	}
	c.install(m)
	for i := 0; i < frames; i++ {
		m.RunFrame()
	}
	var out bytes.Buffer
	err = c.report(&out)
	return out.String(), err
}

func exampleSource(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "examples", "nanz", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestAssertWindowBorderStripes runs the border-stripes example: every
// scanline's OUT comes exactly 224 T after the previous one. The same
// program without @exact, and with 225 T per line, fail the same check.
func TestAssertWindowBorderStripes(t *testing.T) {
	src := exampleSource(t, "exact_border_stripes.nanz")
	out, err := runWindows(t, src, 3, "stripe_out@stripe_out=224..224")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "measured 224..224 T, slack 0 T early / 0 T late") {
		t.Fatalf("report: %s", out)
	}
	plain := strings.NewReplacer("@exact(224) ", "", "@exact\n", "").Replace(src)
	out, err = runWindows(t, plain, 3, "stripe_out@stripe_out=224..224")
	if err == nil || !strings.Contains(out, "FAIL") {
		t.Fatalf("without @exact the check must fail:\n%s", out)
	}
	longer := strings.Replace(src, "@exact(224) for", "@exact(225) for", 1)
	out, err = runWindows(t, longer, 3, "stripe_out@stripe_out=224..224")
	if err == nil || !strings.Contains(out, "measured 225..225 T") {
		t.Fatalf("one T more per line must fail:\n%s", out)
	}
}

// TestAssertWindowAnchorsAndDelay: a marker after a sync point, delay(N)
// between two markers, and a marker that is never reached.
func TestAssertWindowAnchorsAndDelay(t *testing.T) {
	out, err := runWindows(t, exampleSource(t, "exact_delay.nanz"), 2,
		"after@before=1000..1000", "after_odd@after=37..37")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// A window one T too narrow fails.
	out, err = runWindows(t, exampleSource(t, "exact_delay.nanz"), 1, "after@before=1001..1100")
	if err == nil || !strings.Contains(out, "1000 T, outside 1001..1100") {
		t.Fatalf("narrow window must fail:\n%s", out)
	}
	// The exact step lands at one T after the sync point on every frame,
	// whichever path it takes; without @exact it does not.
	src := exampleSource(t, "exact_mark_window.nanz")
	out, err = runWindows(t, src, 8, "write@sync=0..1000")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var lo, hi int
	if _, e := fmtSscanRange(out, &lo, &hi); e != nil || lo != hi {
		t.Fatalf("exact step should land at one T: %s", out)
	}
	plain := strings.Replace(src, "@exact\n", "", 1)
	out, _ = runWindows(t, plain, 8, "write@sync=0..1000")
	if _, e := fmtSscanRange(out, &lo, &hi); e != nil || lo == hi {
		t.Fatalf("without @exact the time should vary: %s", out)
	}
	// Never reached: fails.
	_, err = runWindows(t, "fun main() { loop { @mark(\"a\") } }\nfun never() { @mark(\"b\") }\n", 1, "b@a=0..10")
	if err == nil {
		t.Fatal("an unreached marker must fail")
	}
}

// fmtSscanRange reads "measured LO..HI T" from a report.
func fmtSscanRange(out string, lo, hi *int) (int, error) {
	i := strings.Index(out, "measured ")
	if i < 0 {
		return 0, os.ErrNotExist
	}
	return fmt.Sscanf(out[i:], "measured %d..%d T", lo, hi)
}

func TestParseWindowSpec(t *testing.T) {
	w, err := parseWindowSpec("line@sync=10..20")
	if err != nil || w.Name != "line" || w.Anchor != "sync" || w.Lo != 10 || w.Hi != 20 {
		t.Fatalf("%+v %v", w, err)
	}
	if w, err := parseWindowSpec("x=0..5"); err != nil || w.Anchor != "int" {
		t.Fatalf("%+v %v", w, err)
	}
	for _, bad := range []string{"x", "x=5..1", "x@=1..2", "=1..2"} {
		if _, err := parseWindowSpec(bad); err == nil {
			t.Fatalf("%q: want an error", bad)
		}
	}
	syms := map[string]uint16{"f.mark_a": 0x8000, "g.mark_b": 0x8001, "h.mark_b": 0x8002}
	if a, err := resolveMark(syms, "a"); err != nil || a != 0x8000 {
		t.Fatalf("%v %v", a, err)
	}
	if _, err := resolveMark(syms, "b"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("ambiguous: %v", err)
	}
	if _, err := resolveMark(syms, "c"); err == nil {
		t.Fatal("missing marker must fail")
	}
}

// TestAssertWindowWovenBeeper runs the woven beeper example (@at, stage 2a
// of ADR 0061): both OUTs of every scanline come 112 T apart and every
// scanline takes 224 T; a window one T off fails; the same work without
// @at (and the loop written out by hand) misses the window; and the woven
// background computes the right colour for every line.
func TestAssertWindowWovenBeeper(t *testing.T) {
	src := exampleSource(t, "exact_weave_beeper.nanz")
	out, err := runWindows(t, src, 3, "edge@edge=224..224", "tone@tone=224..224", "edge@tone=112..112")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Count(out, "slack 0 T early / 0 T late") != 3 {
		t.Fatalf("report: %s", out)
	}
	// One T off fails.
	out, err = runWindows(t, src, 2, "edge@tone=113..113")
	if err == nil || !strings.Contains(out, "measured 112..112 T") {
		t.Fatalf("a window one T late must fail:\n%s", out)
	}
	// Without the weaver: same statements in source order.
	plain := regexp.MustCompile(`@(at|after)\([^)]*\) `).ReplaceAllString(src, "")
	plain = strings.Replace(plain, "  for k in 0..6 {\n    h = h + k\n  }\n", "  h = h + 0\n  h = h + 1\n  h = h + 2\n  h = h + 3\n  h = h + 4\n  h = h + 5\n", 1)
	if plain == src || strings.Contains(plain, "for k") {
		t.Fatal("could not derive the unwoven program")
	}
	out, err = runWindows(t, plain, 2, "edge@edge=224..224", "edge@tone=112..112")
	if err == nil || !strings.Contains(out, "edge@tone=112..112: FAIL") {
		t.Fatalf("without @at the tone/edge distance must differ:\n%s", out)
	}
	// The background: at each edge the OUT writes the new colour, one less
	// than the line before (mod 8), and the tone writes the old colour with
	// the beeper bit. Two frames, from the first frame start.
	m, syms := windowMachine(t, src)
	edge, tone := markAddr(t, syms, "edge"), markAddr(t, syms, "tone")
	var edges, tones []byte
	m.SetExecTrap(min(edge, tone), max(edge, tone), func(pc uint16) bool {
		a := byte(m.CPU.AF() >> 8)
		switch pc {
		case edge:
			edges = append(edges, a)
		case tone:
			tones = append(tones, a)
		}
		return false
	})
	for i := 0; i < 3; i++ {
		m.RunFrame()
	}
	if len(edges) < 2*192 || len(tones) != len(edges) {
		t.Fatalf("%d edges, %d tones", len(edges), len(tones))
	}
	colour := byte(1)
	for i := range edges {
		if tones[i] != colour|0x10 {
			t.Fatalf("line %d: tone wrote %#x, want %#x", i, tones[i], colour|0x10)
		}
		colour = (colour + 15) & 7
		if edges[i] != colour {
			t.Fatalf("line %d: edge wrote %#x, want %#x", i, edges[i], colour)
		}
	}
	if frames := m.Memory.Read(syms["frames"]); int(frames) != len(edges)/192 {
		t.Fatalf("frames = %d after %d lines", frames, len(edges))
	}
}

// markAddr finds the address of @mark(name).
func markAddr(t *testing.T, syms map[string]uint16, name string) uint16 {
	t.Helper()
	a, err := resolveMark(syms, name)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// TestAssertWindowWovenCoroutine runs the coroutine example (@background
// and @weave, stage 2b of ADR 0061): both OUTs keep their times on every
// line while the background job runs in the gaps, a window one T off
// fails, and the job's table and checksum are right after the first frame,
// which it spans over many scanlines.
func TestAssertWindowWovenCoroutine(t *testing.T) {
	src := exampleSource(t, "exact_weave_coroutine.nanz")
	out, err := runWindows(t, src, 3, "stripe@stripe=448..448", "beep@stripe=224..224", "beep@beep=448..448")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Count(out, "slack 0 T early / 0 T late") != 3 {
		t.Fatalf("report: %s", out)
	}
	out, err = runWindows(t, src, 2, "beep@stripe=225..225")
	if err == nil || !strings.Contains(out, "measured 224..224 T") {
		t.Fatalf("a window one T late must fail:\n%s", out)
	}
	m, syms := windowMachine(t, src)
	stripe, done := markAddr(t, syms, "stripe"), syms["job__done"]
	if done == 0 {
		t.Fatal("no job__done chunk")
	}
	lines, finishedAt := 0, -1
	m.SetExecTrap(min(stripe, done), max(stripe, done), func(pc uint16) bool {
		switch pc {
		case stripe:
			lines++
		case done:
			if finishedAt < 0 {
				finishedAt = lines
			}
		}
		return false
	})
	m.RunFrame()
	m.RunFrame()
	if finishedAt < 24 || finishedAt > 96 {
		t.Fatalf("the job finished after %d line pairs; want it spread over the frame", finishedAt)
	}
	if v := m.Memory.Read(syms["done"]); v != 1 {
		t.Fatalf("done = %d", v)
	}
	var sum byte
	for i := 0; i < 24; i++ {
		v := byte(i) ^ 0x5A
		if got := m.Memory.Read(syms["tab"] + uint16(i)); got != v {
			t.Fatalf("tab[%d] = %#x, want %#x", i, got, v)
		}
		sum += v
	}
	if got := m.Memory.Read(syms["check"]); got != sum {
		t.Fatalf("check = %#x, want %#x", got, sum)
	}
	t.Logf("the job finished after %d of 96 line pairs", finishedAt)
}
