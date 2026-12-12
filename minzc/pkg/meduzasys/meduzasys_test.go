package meduzasys

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/meduza"
	"github.com/minz/minzc/pkg/nanz"
)

func parse(t *testing.T, src string) (*hir.Module, error) {
	t.Helper()
	return nanz.ParseWithOpts(src, "prog.nanz", nanz.ParseOpts{BaseDir: ".", StdlibDir: "../../../stdlib"})
}

func build(t *testing.T, src string) *Program {
	t.Helper()
	m, err := parse(t, src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	p, err := Build(m, DefaultOptions())
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return p
}

// run builds the machine, runs it and returns it.
func run(t *testing.T, p *Program, opt meduza.Options, want meduza.Stop) *meduza.Machine {
	t.Helper()
	m, err := p.Machine(opt)
	if err != nil {
		t.Fatalf("machine: %v", err)
	}
	if got := m.Run(50_000_000); got != want {
		for _, c := range m.CPUs {
			t.Logf("cpu%d exited=%v fail=%+v", c.ID, c.Exited(), c.FailStop())
		}
		t.Fatalf("run: %v, want %v", got, want)
	}
	return m
}

func peek(t *testing.T, m *meduza.Machine, p *Program, cpu int, sym string, n int) []byte {
	t.Helper()
	for _, img := range p.Images {
		if img.CPU == cpu {
			a, ok := img.Symbols[sym]
			if !ok {
				t.Fatalf("cpu%d: no symbol %s", cpu, sym)
			}
			return append([]byte(nil), m.CPUs[cpu].RAM[a:a+n]...)
		}
	}
	t.Fatalf("no cpu %d", cpu)
	return nil
}

const scope = `import meduza.chan { * }

struct Sample { t: u16, v: u8 }

fun sensor(out: send Sample) {
    var s: Sample
    for t in 0..1000 {
        s.t = t
        s.v = u8(t & 0xFF)
        out.send(s)
    }
}

fun smooth(inp: recv Sample, out: send u8) {
    var acc: u16 = 0
    for s in inp {
        acc = acc - acc / 8 + u16(s.v)
        out.send(u8(acc / 8))
    }
}

global last_level: u8
global count: u16

fun show(inp: recv u8) {
    for v in inp {
        last_level = v
        count = count + 1
    }
}

system Scope {
    chan raw: Sample
    chan level: u8

    cpu 1: sensor(raw)
    cpu 2: smooth(raw, level)
    cpu 0: show(level)
}
`

func scopeModel() (last byte, count int) {
	var acc uint16
	for t := 0; t < 1000; t++ {
		acc = acc - acc/8 + uint16(byte(t))
		last = byte(acc / 8)
		count++
	}
	return
}

func TestScope(t *testing.T) {
	p := build(t, scope)
	mf := p.Manifest()
	if len(mf.CPUs) != 3 || len(mf.Channels) != 2 || mf.Channels[0].Width != 3 || mf.Channels[1].Width != 1 {
		t.Fatalf("manifest: %+v", mf)
	}
	m := run(t, p, meduza.Options{}, meduza.AllDone)
	last, count := scopeModel()
	if got := peek(t, m, p, 0, "last_level", 1)[0]; got != last {
		t.Errorf("last_level = %d, want %d", got, last)
	}
	if got := peek(t, m, p, 0, "count", 2); int(got[0])|int(got[1])<<8 != count {
		t.Errorf("count = %v, want %d", got, count)
	}
	for _, img := range p.Images {
		t.Logf("cpu%d %-8s %5d bytes, %d funcs (%d dropped), %d clones", img.CPU, img.Stage, len(img.Bin), img.Funcs, img.Dropped, img.Clones)
		if img.CPU != 1 && strings.Contains(img.Asm, "sensor") {
			t.Errorf("cpu%d image contains sensor", img.CPU)
		}
	}
}

// TestWriteAndLoad: the written directory runs through meduza.LoadManifest
// like the program built in memory.
func TestWriteAndLoad(t *testing.T) {
	p := build(t, scope)
	path, err := p.WriteDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, mf, err := meduza.LoadManifest(path, meduza.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if mf.Program != "Scope" || len(mf.Channels) != 2 || mf.Channels[0].Hash != TypeHash(p.Plan.Channels[0].Elem) {
		t.Fatalf("manifest %+v", mf)
	}
	if stop := m.Run(50_000_000); stop != meduza.AllDone {
		t.Fatalf("run: %v", stop)
	}
	last, _ := scopeModel()
	if got := peek(t, m, p, 0, "last_level", 1)[0]; got != last {
		t.Errorf("last_level %d, want %d", got, last)
	}
}
