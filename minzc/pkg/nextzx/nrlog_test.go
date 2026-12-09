package nextzx

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
)

type nrLine struct {
	frame, line, t int
	reg, val, pc   string
	src            string
}

func parseNRLog(t *testing.T, s string) []nrLine {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	if len(lines) == 0 || lines[0] != "# frame line t reg val pc src" {
		t.Fatalf("no header: %q", s)
	}
	var out []nrLine
	for _, l := range lines[1:] {
		f := strings.Fields(l)
		if len(f) != 7 {
			t.Fatalf("line %q: %d fields", l, len(f))
		}
		n := func(s string) int {
			v, err := strconv.Atoi(s)
			if err != nil {
				t.Fatalf("line %q: %v", l, err)
			}
			return v
		}
		out = append(out, nrLine{n(f[0]), n(f[1]), n(f[2]), f[3], f[4], f[5], f[6]})
	}
	return out
}

// The port pair $243B/$253B and both NEXTREG forms are logged with the
// address of the writing instruction; line is what $1E/$1F read at t.
func TestNRLogPortAndNextReg(t *testing.T) {
	m := New()
	m.Load(0x8000, []byte{
		0xF3,             // 8000 DI
		0x01, 0x3B, 0x24, // 8001 LD BC,$243B
		0x3E, 0x40, // 8004 LD A,$40
		0xED, 0x79, // 8006 OUT (C),A
		0x04,       // 8008 INC B
		0x3E, 0x55, // 8009 LD A,$55
		0xED, 0x79, // 800B OUT (C),A
		0xED, 0x91, 0x41, 0x12, // 800D NEXTREG $41,$12
		0x3E, 0x07, // 8011 LD A,7
		0xED, 0x92, 0x14, // 8013 NEXTREG $14,A
		0x18, 0xFE, // 8016 JR $
	})
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	var buf bytes.Buffer
	m.LogNextRegs(&buf, 0, ^uint64(0))
	m.RunFrame()
	if err := m.FlushNextRegLog(); err != nil {
		t.Fatal(err)
	}
	got := parseNRLog(t, buf.String())
	want := []nrLine{
		{reg: "40", val: "55", pc: "800B", src: "port"},
		{reg: "41", val: "12", pc: "800D", src: "nextreg"},
		{reg: "14", val: "07", pc: "8013", src: "nextreg"},
	}
	if len(got) != len(want) {
		t.Fatalf("%d lines, want %d:\n%s", len(got), len(want), buf.String())
	}
	prev := -1
	for i, g := range got {
		w := want[i]
		if g.frame != 0 || g.reg != w.reg || g.val != w.val || g.pc != w.pc || g.src != w.src {
			t.Errorf("line %d: %+v, want %+v", i, g, w)
		}
		if g.t < prev || g.t > 200 || g.line != m.cuLine(g.t) {
			t.Errorf("line %d: t %d (previous %d), line %d (want %d)", i, g.t, prev, g.line, m.cuLine(g.t))
		}
		prev = g.t
	}
	if m.Regs[0x40] != 0x55 || m.Regs[0x14] != 7 {
		t.Error("logged writes not carried out")
	}
}

// Copper MOVEs are logged with their raster time, line and instruction
// index; --nrlog-frames keeps only the frames asked for.
func TestNRLogCopperAndFrameFilter(t *testing.T) {
	m := New()
	idle(m)
	copperProg(m,
		wait(10, 0),
		move(0x4A, 0x1C),
		wait(511, 0))
	m.SetNextReg(0x62, 0xC0) // mode 11: once per frame
	var buf bytes.Buffer
	m.LogNextRegs(&buf, 1, 2)
	for i := 0; i < 4; i++ {
		m.RunFrame()
	}
	if err := m.FlushNextRegLog(); err != nil {
		t.Fatal(err)
	}
	got := parseNRLog(t, buf.String())
	if len(got) != 2 {
		t.Fatalf("%d lines, want frames 1 and 2:\n%s", len(got), buf.String())
	}
	for i, g := range got {
		if g.frame != i+1 || g.reg != "4A" || g.val != "1C" || g.pc != "0001" || g.src != "copper" ||
			g.line != 10 || g.t != m.copperLineT(10, 0) {
			t.Errorf("line %d: %+v, want frame %d line 10 t %d copper MOVE 1", i, g, i+1, m.copperLineT(10, 0))
		}
	}
	m.LogNextRegs(nil, 0, 0)
	m.RunFrame() // logging off: no panic, nothing written
	if strings.Count(buf.String(), "\n") != 3 {
		t.Fatal("written after LogNextRegs(nil)")
	}
}
