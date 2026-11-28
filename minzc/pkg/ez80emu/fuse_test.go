package ez80emu

import (
	"bufio"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestFUSEZ80Mode runs the FUSE Z80 test set (pkg/emulator/testdata) on this
// core in Z80 mode (ADL=0, MBASE=0) and classifies every test that differs.
// FUSE checks Z80 behaviour the eZ80 does not share (undocumented flags,
// undocumented opcodes, T-states), so differences are expected; the test
// fails only on a difference outside the documented categories (FUSE section
// of DISAGREEMENTS.md). T-states are not compared at all.

type fuseCase struct {
	name                 string
	af, bc, de, hl       uint16
	af2, bc2, de2, hl2   uint16
	ix, iy, sp, pc       uint16
	i, r, iff1, iff2, im byte
	halted               bool
	events               int
	mem                  map[uint16]byte
}

func parseFuse(t *testing.T, path string, expected bool) []fuseCase {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	var lines []string
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	h16 := func(s string) uint16 { v, _ := strconv.ParseUint(s, 16, 16); return uint16(v) }
	h8 := func(s string) byte { v, _ := strconv.ParseUint(s, 16, 8); return byte(v) }
	var out []fuseCase
	for i := 0; i < len(lines); {
		name := strings.TrimSpace(lines[i])
		if name == "" {
			i++
			continue
		}
		i++
		if expected { // skip bus-event lines
			for i < len(lines) && len(lines[i]) > 0 && (lines[i][0] == ' ' || lines[i][0] == '\t') {
				i++
			}
		}
		c := fuseCase{name: name, mem: map[uint16]byte{}}
		r := strings.Fields(lines[i])
		i++
		c.af, c.bc, c.de, c.hl = h16(r[0]), h16(r[1]), h16(r[2]), h16(r[3])
		c.af2, c.bc2, c.de2, c.hl2 = h16(r[4]), h16(r[5]), h16(r[6]), h16(r[7])
		c.ix, c.iy, c.sp, c.pc = h16(r[8]), h16(r[9]), h16(r[10]), h16(r[11])
		s := strings.Fields(lines[i])
		i++
		c.i, c.r, c.iff1, c.iff2, c.im = h8(s[0]), h8(s[1]), h8(s[2]), h8(s[3]), h8(s[4])
		c.halted = s[5] != "0"
		c.events, _ = strconv.Atoi(s[6])
		for i < len(lines) {
			l := strings.TrimSpace(lines[i])
			i++
			if l == "" {
				break
			}
			fs := strings.Fields(l)
			if fs[0] == "-1" {
				if !expected {
					break
				}
				continue
			}
			a := h16(fs[0])
			for _, b := range fs[1:] {
				if b == "-1" {
					break
				}
				c.mem[a] = h8(b)
				a++
			}
		}
		out = append(out, c)
	}
	return out
}

type fuseBus struct{ mem [1 << 24]byte }

func (b *fuseBus) ReadMem(a uint32) byte     { return b.mem[a&0xFFFFFF] }
func (b *fuseBus) WriteMem(a uint32, v byte) { b.mem[a&0xFFFFFF] = v }
func (b *fuseBus) ReadPort(p uint16) byte    { return byte(p >> 8) } // FUSE convention
func (b *fuseBus) WritePort(uint16, byte)    {}

func TestFUSEZ80Mode(t *testing.T) {
	ins := parseFuse(t, "../emulator/testdata/fuse_tests.in", false)
	exps := parseFuse(t, "../emulator/testdata/fuse_tests.expected", true)
	want := map[string]*fuseCase{}
	for i := range exps {
		want[exps[i].name] = &exps[i]
	}
	counts := map[string]int{}
	examples := map[string][]string{}
	pass := 0
	var unexplained []string
	bus := &fuseBus{}
	for _, in := range ins {
		exp, ok := want[in.name]
		if !ok {
			continue
		}
		clear(bus.mem[:0x10000])
		for a, v := range in.mem {
			bus.mem[a] = v
		}
		c := &CPU{}
		c.SetBus(bus)
		c.Reset()
		c.A, c.F = byte(in.af>>8), byte(in.af)
		c.BC, c.DE, c.HL = uint32(in.bc), uint32(in.de), uint32(in.hl)
		c.A_, c.F_ = byte(in.af2>>8), byte(in.af2)
		c.BC_, c.DE_, c.HL_ = uint32(in.bc2), uint32(in.de2), uint32(in.hl2)
		c.IX, c.IY, c.SPS, c.PC = uint32(in.ix), uint32(in.iy), in.sp, uint32(in.pc)
		c.I, c.R = uint16(in.i), in.r
		c.IEF1, c.IEF2, c.IM, c.Halted = in.iff1 != 0, in.iff2 != 0, in.im, in.halted
		trapped := false
		c.OnTrap = func(*CPU, uint32) bool { trapped = true; return true }
		// FUSE runs until a T-state count; we run until PC reaches the
		// expected value (at least one step, at most 300).
		for n := 0; n < 300; n++ {
			c.Step()
			if trapped || uint16(c.PC) == exp.pc || c.Halted && exp.halted {
				break
			}
		}
		d := fuseDiff(c, bus, exp)
		if len(d) == 0 {
			pass++
			continue
		}
		cat := fuseCategory(in.name, d, trapped)
		if cat == "" {
			unexplained = append(unexplained, fmt.Sprintf("%s %v", in.name, d))
			continue
		}
		counts[cat]++
		if len(examples[cat]) < 12 {
			examples[cat] = append(examples[cat], in.name)
		}
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	total := pass
	for _, k := range keys {
		total += counts[k]
		fmt.Fprintf(&sb, "  %-24s %4d  e.g. %s\n", k, counts[k], strings.Join(examples[k], " "))
	}
	t.Logf("FUSE in Z80 mode: %d tests, %d identical (T-states not compared)\n%s", total+len(unexplained), pass, sb.String())
	if len(unexplained) > 0 {
		t.Errorf("%d FUSE tests differ outside the documented categories:\n%s", len(unexplained), strings.Join(unexplained, "\n"))
	}
}

func fuseDiff(c *CPU, bus *fuseBus, e *fuseCase) []string {
	var d []string
	chk := func(n string, a, b uint32) {
		if a != b {
			d = append(d, n)
		}
	}
	chk("A", uint32(c.A), uint32(e.af>>8))
	if c.F&0xD7 != byte(e.af)&0xD7 {
		d = append(d, "F")
	} else if c.F != byte(e.af) {
		d = append(d, "F35")
	}
	chk("BC", c.BC&0xFFFF, uint32(e.bc))
	chk("DE", c.DE&0xFFFF, uint32(e.de))
	chk("HL", c.HL&0xFFFF, uint32(e.hl))
	chk("AF'", uint32(c.A_)<<8|uint32(c.F_), uint32(e.af2))
	chk("BC'", c.BC_&0xFFFF, uint32(e.bc2))
	chk("DE'", c.DE_&0xFFFF, uint32(e.de2))
	chk("HL'", c.HL_&0xFFFF, uint32(e.hl2))
	chk("IX", c.IX&0xFFFF, uint32(e.ix))
	chk("IY", c.IY&0xFFFF, uint32(e.iy))
	chk("SP", uint32(c.SPS), uint32(e.sp))
	chk("PC", c.PC&0xFFFF, uint32(e.pc))
	chk("I", uint32(c.I&0xFF), uint32(e.i))
	chk("R", uint32(c.R), uint32(e.r))
	chk("IFF1", uint32(bo(c.IEF1)), uint32(e.iff1))
	chk("IFF2", uint32(bo(c.IEF2)), uint32(e.iff2))
	chk("IM", uint32(c.IM), uint32(e.im))
	if c.Halted != e.halted {
		d = append(d, "halted")
	}
	for a, v := range e.mem {
		if bus.mem[a] != v {
			d = append(d, "mem")
			break
		}
	}
	return d
}

// fuseCategory explains a FUSE difference. Names are FUSE test names (the
// opcode bytes in hex, optional _n variant).
func fuseCategory(name string, d []string, trapped bool) string {
	op := strings.SplitN(name, "_", 2)[0]
	only := func(fs ...string) bool {
		for _, x := range d {
			ok := false
			for _, f := range fs {
				if x == f {
					ok = true
				}
			}
			if !ok {
				return false
			}
		}
		return true
	}
	has := func(p ...string) bool {
		for _, s := range p {
			if strings.HasPrefix(op, s) {
				return true
			}
		}
		return false
	}
	switch {
	case trapped && has("cb3"):
		return "trap-sll" // CB 30-37
	case trapped && (has("ddcb", "fdcb")):
		return "trap-ddcb-reg-copy-or-sll" // DDCB d xx with z != 6, and SLL
	case trapped && has("dd", "fd"):
		return "trap-dd-fd-no-index-form" // Z80 ignores the prefix; eZ80 traps
	case trapped && has("ed"):
		return "trap-ed-undocumented" // Z80 NEG/RETN/IM mirrors, IN F,(C), OUT (C),0, ED 63/6B
	case trapped:
		return "trap-other"
	case has("40", "49", "52", "5b"):
		return "suffix-not-ld-r-r" // LD B,B/C,C/D,D/E,E are the eZ80 suffix bytes
	case only("F35"):
		return "flags-bits-3-5"
	case has("ed4c", "ed5c", "ed6c", "ed7c", "ed54", "ed55", "ed64", "ed65", "ed66", "ed6d", "ed6e", "ed74", "ed76", "ed7d", "ed7e",
		"ed00", "ed01", "ed02", "ed03", "ed04", "ed07", "ed08", "ed09", "ed0c", "ed0f", "ed1", "ed2", "ed3",
		"ed82", "ed83", "ed84", "ed8a", "ed8b", "ed8c", "ed92", "ed93", "ed94", "ed9a", "ed9b", "ed9c", "eda4", "edac", "edb4", "edbc",
		"edc2", "edc3", "edc7", "edca", "edcb", "edd7"):
		return "ed-reassigned-on-ez80" // Z80 NOP/mirror slots that are eZ80 instructions
	case has("eda2", "edaa", "edb2", "edba", "eda3", "edab", "edb3", "edbb") && only("F", "F35"):
		return "block-io-flags" // UM0077: only Z and N change
	case op == "76" && only("PC"):
		return "halt-pc" // FUSE keeps PC on the HALT opcode; we leave it after HALT
	}
	return ""
}
