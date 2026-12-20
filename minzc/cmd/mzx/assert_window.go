package main

// Timing windows (--assert-window, docs/Exact_Time.md): check that each
// execution of a marked point of the program happens inside a window of
// T-states measured from an anchor, and report the slack.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/spectrum"
)

// windowSpec is one --assert-window NAME[@ANCHOR]=LO..HI.
type windowSpec struct {
	Name, Anchor string // Anchor: "int" (the frame interrupt), a marker, or Name itself
	Lo, Hi       int64
	addr, anchor uint16
}

var windowSyntax = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.]*)(?:@([A-Za-z_][A-Za-z0-9_.]*))?=(-?\d+)\.\.(-?\d+)$`)

// parseWindowSpec parses NAME[@ANCHOR]=LO..HI.
func parseWindowSpec(s string) (windowSpec, error) {
	m := windowSyntax.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return windowSpec{}, fmt.Errorf("--assert-window %q: expected NAME[@ANCHOR]=LO..HI (T-states; ANCHOR is int, a marker, or NAME for the period)", s)
	}
	lo, _ := strconv.ParseInt(m[3], 10, 64)
	hi, _ := strconv.ParseInt(m[4], 10, 64)
	if lo > hi {
		return windowSpec{}, fmt.Errorf("--assert-window %q: LO is above HI", s)
	}
	anchor := m[2]
	if anchor == "" {
		anchor = "int"
	}
	return windowSpec{Name: m[1], Anchor: anchor, Lo: lo, Hi: hi}, nil
}

var symbolLine = regexp.MustCompile(`^\s*(\S+)\s*=\s*\$([0-9A-Fa-f]+)`)

// loadSymbols reads an mza symbol file ("name = $XXXX (d)" lines).
func loadSymbols(path string) (map[string]uint16, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]uint16{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		m := symbolLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		v, err := strconv.ParseUint(m[2], 16, 32)
		if err != nil || v > 0xffff {
			continue
		}
		out[m[1]] = uint16(v)
	}
	return out, sc.Err()
}

// resolveMark finds the address of a marker: a symbol named exactly so, or
// the label @mark("name") leaves (".mark_name", scoped by its function).
func resolveMark(syms map[string]uint16, name string) (uint16, error) {
	if v, ok := syms[name]; ok {
		return v, nil
	}
	var found []string
	for s := range syms {
		if strings.EqualFold(s, "mark_"+name) || strings.HasSuffix(strings.ToLower(s), ".mark_"+strings.ToLower(name)) {
			found = append(found, s)
		}
	}
	sort.Strings(found)
	switch len(found) {
	case 0:
		return 0, fmt.Errorf("--assert-window: no marker %q in the symbols (expected @mark(%q) or a label of that name)", name, name)
	case 1:
		return syms[found[0]], nil
	}
	addr := syms[found[0]]
	for _, s := range found[1:] {
		if syms[s] != addr {
			return 0, fmt.Errorf("--assert-window: marker %q is ambiguous: %s", name, strings.Join(found, ", "))
		}
	}
	return addr, nil
}

// windowResult accumulates the hits of one window.
type windowResult struct {
	spec      windowSpec
	checked   int
	min, max  int64
	failures  []string
	bad       int
	lastFrame uint64 // frame of the previous hit, for the period
	prev      int64  // T of the previous anchor hit; -1 none
}

// windowChecker watches the marked addresses through the machine's
// execution trap.
type windowChecker struct {
	m       *spectrum.Machine
	results []*windowResult
	byAddr  map[uint16][]*windowResult
	anchors map[uint16][]*windowResult
}

func newWindowChecker(specs []windowSpec, syms map[string]uint16) (*windowChecker, error) {
	c := &windowChecker{byAddr: map[uint16][]*windowResult{}, anchors: map[uint16][]*windowResult{}}
	for _, s := range specs {
		addr, err := resolveMark(syms, s.Name)
		if err != nil {
			return nil, err
		}
		s.addr = addr
		r := &windowResult{spec: s, prev: -1}
		switch s.Anchor {
		case "int", s.Name:
		default:
			a, err := resolveMark(syms, s.Anchor)
			if err != nil {
				return nil, err
			}
			s.anchor = a
			r.spec = s
			c.anchors[a] = append(c.anchors[a], r)
		}
		c.results = append(c.results, r)
		c.byAddr[addr] = append(c.byAddr[addr], r)
	}
	return c, nil
}

// install hooks the checker into m. It uses the machine's execution trap,
// which TR-DOS emulation also uses.
func (c *windowChecker) install(m *spectrum.Machine) {
	c.m = m
	lo, hi := uint16(0xffff), uint16(0)
	for a := range c.byAddr {
		lo, hi = min(lo, a), max(hi, a)
	}
	for a := range c.anchors {
		lo, hi = min(lo, a), max(hi, a)
	}
	m.SetExecTrap(lo, hi, func(pc uint16) bool {
		c.hit(pc, int64(m.CPU.Tstates()), m.AbsoluteTStates(), m.FrameCount())
		return false // the instruction runs as usual
	})
}

// hit records an execution of pc at frame T t (absolute abs) in frame.
func (c *windowChecker) hit(pc uint16, t, abs int64, frame uint64) {
	// Measure before moving anchors, so that NAME@NAME sees the previous hit.
	for _, r := range c.byAddr[pc] {
		var delta int64
		switch r.spec.Anchor {
		case "int":
			delta = t
		case r.spec.Name:
			if r.prev < 0 || r.lastFrame != frame {
				r.prev, r.lastFrame = abs, frame
				continue
			}
			delta = abs - r.prev
			r.prev = abs
		default:
			if r.prev < 0 {
				continue
			}
			delta = abs - r.prev
		}
		r.record(delta, frame, t)
	}
	for _, r := range c.anchors[pc] {
		r.prev = abs
	}
}

func (r *windowResult) record(delta int64, frame uint64, t int64) {
	if r.checked == 0 || delta < r.min {
		r.min = delta
	}
	if r.checked == 0 || delta > r.max {
		r.max = delta
	}
	r.checked++
	if delta < r.spec.Lo || delta > r.spec.Hi {
		r.bad++
		if len(r.failures) < 5 {
			r.failures = append(r.failures, fmt.Sprintf("frame %d, T %d: %d T, outside %d..%d", frame, t, delta, r.spec.Lo, r.spec.Hi))
		}
	}
}

// report prints one line per window and returns an error when a window was
// missed or never checked.
func (c *windowChecker) report(w io.Writer) error {
	failed := 0
	for _, r := range c.results {
		s := r.spec
		label := fmt.Sprintf("%s@%s=%d..%d", s.Name, s.Anchor, s.Lo, s.Hi)
		switch {
		case r.checked == 0:
			fmt.Fprintf(w, "timing %s: FAIL: never checked (marker at $%04X not reached after its anchor)\n", label, s.addr)
			failed++
		case len(r.failures) > 0:
			fmt.Fprintf(w, "timing %s: FAIL: %d of %d checks outside the window, measured %d..%d T\n", label, r.bad, r.checked, r.min, r.max)
			for _, f := range r.failures {
				fmt.Fprintf(w, "  %s\n", f)
			}
			failed++
		default:
			fmt.Fprintf(w, "timing %s: ok: %d checks, measured %d..%d T, slack %d T early / %d T late\n", label, r.checked, r.min, r.max, r.min-s.Lo, s.Hi-r.max)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d timing windows failed", failed, len(c.results))
	}
	return nil
}
