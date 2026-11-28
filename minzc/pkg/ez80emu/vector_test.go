package ez80emu

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
)

// Golden vectors: testdata/vectors.jsonl.gz holds one JSON object per line,
// {"in": vecIn, "out": vecOut}, where "out" is the state the tomm/ez80 crate
// (pinned revision, see refgen/) reached from "in". TestVectors replays every
// vector against this core. Differences are allowed only when they fall in a
// documented class (disagreements.go / DISAGREEMENTS.md).

// fill must stay identical to fill() in refgen/src/main.rs.
func fill(addr, seed uint32) byte {
	x := (addr&0xFFFFFF)*0x9E3779B1 ^ seed
	x ^= x >> 15
	x *= 0x85EBCA77
	x ^= x >> 13
	return byte(x >> 8)
}

type vecIn struct {
	ID    string   `json:"id"`
	Page  string   `json:"page"` // main cb ed dd fd ddcb fdcb directed
	Op    int      `json:"op"`
	Sfx   int      `json:"sfx"`
	Kind  string   `json:"kind"` // random | directed
	ADL   int      `json:"adl"`
	MADL  int      `json:"madl"`
	MB    int      `json:"mb"`
	PC    uint32   `json:"pc"`
	A     int      `json:"a"`
	F     int      `json:"f"`
	BC    uint32   `json:"bc"`
	DE    uint32   `json:"de"`
	HL    uint32   `json:"hl"`
	IX    uint32   `json:"ix"`
	IY    uint32   `json:"iy"`
	SPS   uint32   `json:"sps"`
	SPL   uint32   `json:"spl"`
	I     int      `json:"i"`
	R     int      `json:"r"`
	IFF1  int      `json:"iff1"`
	IFF2  int      `json:"iff2"`
	A2    int      `json:"a2"`
	F2    int      `json:"f2"`
	BC2   uint32   `json:"bc2"`
	DE2   uint32   `json:"de2"`
	HL2   uint32   `json:"hl2"`
	Mem   [][2]any `json:"mem"` // [addr, "hexbytes"]
	MSeed uint32   `json:"mseed"`
	PSeed uint32   `json:"pseed"`
	Steps int      `json:"steps"`
	Until int      `json:"until"` // 1: step until PC leaves the start address (block repeats)
	Notes string   `json:"notes,omitempty"`
}

type vecOut struct {
	ID     string     `json:"id"`
	A      int        `json:"a"`
	F      int        `json:"f"`
	BC     uint32     `json:"bc"`
	DE     uint32     `json:"de"`
	HL     uint32     `json:"hl"`
	IX     uint32     `json:"ix"`
	IY     uint32     `json:"iy"`
	SPS    uint32     `json:"sps"`
	SPL    uint32     `json:"spl"`
	I      int        `json:"i"`
	R      int        `json:"r"`
	IFF1   int        `json:"iff1"`
	IFF2   int        `json:"iff2"`
	MB     int        `json:"mb"`
	MADL   int        `json:"madl"`
	ADL    int        `json:"adl"`
	PC     uint32     `json:"pc"`
	A2     int        `json:"a2"`
	F2     int        `json:"f2"`
	BC2    uint32     `json:"bc2"`
	DE2    uint32     `json:"de2"`
	HL2    uint32     `json:"hl2"`
	Halted int        `json:"halted"`
	Cycles int64      `json:"cycles"`
	Writes [][2]int64 `json:"writes"`
	Outs   [][2]int64 `json:"outs"`
	Ins    []int64    `json:"ins"`
	Err    string     `json:"err"`
}

type vector struct {
	In  vecIn  `json:"in"`
	Out vecOut `json:"out"`
}

// vecBus is the replay bus: explicit bytes overlaid on fill(addr, mseed).
type vecBus struct {
	mem          map[uint32]byte
	writes       map[uint32]byte
	outs         [][2]int64
	ins          []int64
	mseed, pseed uint32
}

func (b *vecBus) ReadMem(a uint32) byte {
	if v, ok := b.mem[a]; ok {
		return v
	}
	return fill(a, b.mseed)
}
func (b *vecBus) WriteMem(a uint32, v byte) { b.mem[a] = v; b.writes[a] = v }
func (b *vecBus) ReadPort(p uint16) byte {
	b.ins = append(b.ins, int64(p))
	return fill(uint32(p)^0x5a5a00, b.pseed)
}
func (b *vecBus) WritePort(p uint16, v byte) { b.outs = append(b.outs, [2]int64{int64(p), int64(v)}) }

func loadVectors(t testing.TB, path string) []vector {
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open vectors: %v", err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	var out []vector
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var v vector
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			t.Fatalf("vector json: %v", err)
		}
		out = append(out, v)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func memBytes(in *vecIn) map[uint32]byte {
	m := map[uint32]byte{}
	for _, e := range in.Mem {
		base := uint32(e[0].(float64))
		hex := e[1].(string)
		for i := 0; i+1 < len(hex); i += 2 {
			var b byte
			fmt.Sscanf(hex[i:i+2], "%02x", &b)
			m[(base+uint32(i/2))&0xFFFFFF] = b
		}
	}
	return m
}

// runVector executes one vector on this core and returns the state in the
// reference's output shape, plus whether the core trapped.
func runVector(in *vecIn) (vecOut, bool) {
	bus := &vecBus{mem: memBytes(in), writes: map[uint32]byte{}, mseed: in.MSeed, pseed: in.PSeed}
	c := &CPU{}
	c.SetBus(bus)
	c.Reset()
	c.ADL, c.MADL = in.ADL != 0, in.MADL != 0
	c.MBASE = byte(in.MB)
	c.PC = in.PC & 0xFFFFFF
	if !c.ADL {
		c.PC &= 0xFFFF
	}
	c.A, c.F = byte(in.A), byte(in.F)
	c.BC, c.DE, c.HL, c.IX, c.IY = in.BC, in.DE, in.HL, in.IX, in.IY
	c.SPS, c.SPL = uint16(in.SPS), in.SPL
	c.I, c.R = uint16(in.I), byte(in.R)
	c.IEF1, c.IEF2 = in.IFF1 != 0, in.IFF2 != 0
	c.A_, c.F_ = byte(in.A2), byte(in.F2)
	c.BC_, c.DE_, c.HL_ = in.BC2, in.DE2, in.HL2
	trapped := false
	c.OnTrap = func(*CPU, uint32) bool { trapped = true; return false }
	steps := in.Steps
	if steps == 0 {
		steps = 1
	}
	if in.Until != 0 {
		start := c.PC
		for i := 0; i < steps; i++ {
			c.Step()
			if c.PC != start || c.Halted {
				break
			}
		}
	} else {
		for i := 0; i < steps; i++ {
			c.Step()
		}
	}
	o := vecOut{ID: in.ID, A: int(c.A), F: int(c.F), BC: c.BC, DE: c.DE, HL: c.HL, IX: c.IX, IY: c.IY,
		SPS: uint32(c.SPS), SPL: c.SPL, I: int(c.I & 0xFF), R: int(c.R), IFF1: b2i(c.IEF1), IFF2: b2i(c.IEF2),
		MB: int(c.MBASE), MADL: b2i(c.MADL), ADL: b2i(c.ADL), PC: c.PC, A2: int(c.A_), F2: int(c.F_),
		BC2: c.BC_, DE2: c.DE_, HL2: c.HL_, Halted: b2i(c.Halted), Cycles: int64(c.Cycles),
		Outs: bus.outs, Ins: bus.ins}
	keys := make([]uint32, 0, len(bus.writes))
	for k := range bus.writes {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, k := range keys {
		o.Writes = append(o.Writes, [2]int64{int64(k), int64(bus.writes[k])})
	}
	return o, trapped
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// diffFields lists the fields that differ between our result and the
// reference, after the two global masks (F bits 3/5, R) described in
// DISAGREEMENTS.md.
func diffFields(ours, ref *vecOut) []string {
	var d []string
	chk := func(name string, a, b any) {
		if fmt.Sprint(a) != fmt.Sprint(b) {
			d = append(d, name)
		}
	}
	chk("A", ours.A, ref.A)
	// F: bits 3 and 5 masked (class F35, DISAGREEMENTS.md D1).
	chk("F", ours.F&0xD7, ref.F&0xD7)
	chk("BC", ours.BC, ref.BC)
	chk("DE", ours.DE, ref.DE)
	chk("HL", ours.HL, ref.HL)
	chk("IX", ours.IX, ref.IX)
	chk("IY", ours.IY, ref.IY)
	chk("SPS", ours.SPS, ref.SPS)
	chk("SPL", ours.SPL, ref.SPL)
	chk("I", ours.I, ref.I)
	// R: masked (DISAGREEMENTS.md D2).
	chk("IFF1", ours.IFF1, ref.IFF1)
	chk("IFF2", ours.IFF2, ref.IFF2)
	chk("MB", ours.MB, ref.MB)
	chk("MADL", ours.MADL, ref.MADL)
	chk("ADL", ours.ADL, ref.ADL)
	pcMask := uint32(0xFFFFFF)
	if ours.ADL == 0 && ref.ADL == 0 {
		pcMask = 0xFFFF // PC[23:16] is not architectural in Z80 mode
	}
	chk("PC", ours.PC&pcMask, ref.PC&pcMask)
	chk("A2", ours.A2, ref.A2)
	chk("F2", ours.F2, ref.F2)
	chk("BC2", ours.BC2, ref.BC2)
	chk("DE2", ours.DE2, ref.DE2)
	chk("HL2", ours.HL2, ref.HL2)
	chk("halted", ours.Halted, ref.Halted)
	chk("cycles", ours.Cycles, ref.Cycles)
	chk("writes", ours.Writes, ref.Writes)
	chk("outs", ours.Outs, ref.Outs)
	chk("ins", ours.Ins, ref.Ins)
	return d
}

func TestVectors(t *testing.T) {
	vecs := loadVectors(t, "testdata/vectors.jsonl.gz")
	if len(vecs) == 0 {
		t.Fatal("no vectors")
	}
	counts := map[string]int{}
	exact, masked := 0, 0
	maskF35, maskR, maskPCU := 0, 0, 0
	type pst struct{ total, exact, trap, classed int }
	perPage := map[string]*pst{}
	var unexplained []string
	for i := range vecs {
		v := &vecs[i]
		ours, trapped := runVector(&v.In)
		d := diffFields(&ours, &v.Out)
		if v.Out.Err != "" {
			d = append(d, "referr")
		}
		ps := perPage[v.In.Page]
		if ps == nil {
			ps = &pst{}
			perPage[v.In.Page] = ps
		}
		ps.total++
		if trapped {
			ps.trap++
		}
		// Count how often each global mask hides a difference (D1, D2, PC[23:16]).
		if (ours.F^v.Out.F)&0x28 != 0 {
			maskF35++
		}
		if ours.R != v.Out.R {
			maskR++
		}
		if ours.ADL == 0 && v.Out.ADL == 0 && ours.PC&0xFFFF == v.Out.PC&0xFFFF && ours.PC != v.Out.PC {
			maskPCU++
		}
		if len(d) == 0 {
			exact++
			ps.exact++
			continue
		}
		if !trapped {
			ps.classed++
		}
		cls := classify(&v.In, &ours, &v.Out, trapped, d)
		if cls == "" {
			if len(unexplained) < 40 {
				unexplained = append(unexplained, fmt.Sprintf("%s: %v\n    ours %+v\n    ref  %+v", v.In.ID, d, brief(&ours), brief(&v.Out)))
			}
			counts["UNEXPLAINED"]++
			continue
		}
		masked++
		counts[cls]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&sb, "  %-28s %d\n", k, counts[k])
	}
	pages := make([]string, 0, len(perPage))
	for k := range perPage {
		pages = append(pages, k)
	}
	sort.Strings(pages)
	for _, k := range pages {
		p := perPage[k]
		fmt.Fprintf(&sb, "  page %-9s %5d vectors: %5d exact, %5d trap (illegal slot), %4d other difference\n", k, p.total, p.exact, p.trap, p.classed)
	}
	t.Logf("vectors: %d total, %d exact, %d in documented classes\n%s"+
		"global masks: F bits 3/5 differ in %d vectors, R in %d, PC[23:16] in Z80 mode in %d (reference keeps MBASE there)",
		len(vecs), exact, masked, sb.String(), maskF35, maskR, maskPCU)
	if len(unexplained) > 0 {
		t.Errorf("%d vectors differ outside documented classes; first ones:\n%s", counts["UNEXPLAINED"], strings.Join(unexplained, "\n"))
	}
}

func brief(o *vecOut) string {
	return fmt.Sprintf("A=%02X F=%02X BC=%06X DE=%06X HL=%06X IX=%06X IY=%06X SPS=%04X SPL=%06X I=%02X MB=%02X ADL=%d MADL=%d PC=%06X IFF=%d%d H=%d cyc=%d W=%v O=%v In=%v alt=%02X%02X/%06X/%06X/%06X err=%q",
		o.A, o.F, o.BC, o.DE, o.HL, o.IX, o.IY, o.SPS, o.SPL, o.I, o.MB, o.ADL, o.MADL, o.PC, o.IFF1, o.IFF2, o.Halted, o.Cycles, o.Writes, o.Outs, o.Ins, o.A2, o.F2, o.BC2, o.DE2, o.HL2, o.Err)
}
