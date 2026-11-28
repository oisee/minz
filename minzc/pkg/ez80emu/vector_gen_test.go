package ez80emu

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestGenerateVectors regenerates testdata/vectors.jsonl.gz. It needs the
// reference runner built from refgen/ (cargo build --release) and is skipped
// unless EZ80_REF points at that binary and EZ80_GEN_DIR at a scratch
// directory:
//
//	EZ80_REF=.../ez80-ref EZ80_GEN_DIR=/some/scratch go test ./pkg/ez80emu -run TestGenerateVectors
func TestGenerateVectors(t *testing.T) {
	ref, dir := os.Getenv("EZ80_REF"), os.Getenv("EZ80_GEN_DIR")
	if ref == "" || dir == "" {
		t.Skip("EZ80_REF / EZ80_GEN_DIR not set")
	}
	cases := generateCases()
	casesPath := filepath.Join(dir, "cases.txt")
	outPath := filepath.Join(dir, "ref.jsonl")
	f, err := os.Create(casesPath)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(f)
	for i := range cases {
		fmt.Fprintln(w, refLine(&cases[i]))
	}
	w.Flush()
	f.Close()
	cmd := exec.Command(ref, casesPath, outPath)
	cmd.Stderr = os.Stderr
	cmd.Stdout = nil // the crate prints "Unimplemented opcode" lines on stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("reference runner: %v", err)
	}
	rf, err := os.Open(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rf.Close()
	sc := bufio.NewScanner(rf)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	outs := map[string]vecOut{}
	for sc.Scan() {
		var o vecOut
		if err := json.Unmarshal(sc.Bytes(), &o); err != nil {
			t.Fatalf("ref output: %v: %s", err, sc.Text())
		}
		outs[o.ID] = o
	}
	gzPath := "testdata/vectors.jsonl.gz"
	gf, err := os.Create(gzPath)
	if err != nil {
		t.Fatal(err)
	}
	zw, _ := gzip.NewWriterLevel(gf, gzip.BestCompression)
	enc := json.NewEncoder(zw)
	for i := range cases {
		o, ok := outs[cases[i].ID]
		if !ok {
			t.Fatalf("no reference output for %s", cases[i].ID)
		}
		if err := enc.Encode(vector{In: cases[i], Out: o}); err != nil {
			t.Fatal(err)
		}
	}
	zw.Close()
	gf.Close()
	st, _ := os.Stat(gzPath)
	t.Logf("wrote %d vectors, %d bytes", len(cases), st.Size())
}

func refLine(c *vecIn) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "id=%s adl=%d madl=%d mb=%02x pc=%06x a=%02x f=%02x bc=%06x de=%06x hl=%06x ix=%06x iy=%06x sps=%04x spl=%06x i=%02x r=%02x iff1=%d iff2=%d a2=%02x f2=%02x bc2=%06x de2=%06x hl2=%06x mseed=%08x pseed=%08x steps=%d",
		c.ID, c.ADL, c.MADL, c.MB, c.PC, c.A, c.F, c.BC, c.DE, c.HL, c.IX, c.IY, c.SPS, c.SPL, c.I, c.R, c.IFF1, c.IFF2, c.A2, c.F2, c.BC2, c.DE2, c.HL2, c.MSeed, c.PSeed, max(c.Steps, 1))
	if c.Until != 0 {
		sb.WriteString(" until=1")
	}
	if len(c.Mem) > 0 {
		sb.WriteString(" mem=")
		for i, e := range c.Mem {
			if i > 0 {
				sb.WriteString(";")
			}
			fmt.Fprintf(&sb, "%06x:%s", uint32(e[0].(float64)), e[1].(string))
		}
	}
	return sb.String()
}

var suffixes = []int{0, 0x40, 0x49, 0x52, 0x5B}

func sfxName(s int) string {
	switch s {
	case 0x40:
		return "sis"
	case 0x49:
		return "lis"
	case 0x52:
		return "sil"
	case 0x5B:
		return "lil"
	}
	return "none"
}

// blockRepeat reports ED opcodes that repeat (their random samples get small
// counters and run until the instruction completes).
func blockRepeat(op int) (repeat bool, bcCounter bool) {
	switch op {
	case 0xB0, 0xB8, 0xB1, 0xB9: // LDIR LDDR CPIR CPDR
		return true, true
	case 0x94, 0x9C, 0xB4, 0xBC, 0xC2, 0xCA, 0xC3, 0xCB: // *2R, *RX
		return true, true
	case 0xB2, 0xBA, 0xB3, 0xBB, 0x92, 0x9A, 0x93, 0x9B: // INIR INDR OTIR OTDR *MR
		return true, false
	}
	return false, false
}

const samplesPerOpcode = 4

// ED opcodes used after a DD/FD prefix (legal, implemented by the reference).
var edAfterIdx = []byte{0x07, 0x0F, 0x17, 0x1F, 0x27, 0x2F, 0x37, 0x3F, 0x02, 0x12, 0x22, 0x32, 0x44, 0x47, 0x57, 0x6E, 0x7D, 0x7E, 0x4C, 0x5C, 0xA0, 0xA8}

func generateCases() []vecIn {
	rng := rand.New(rand.NewPCG(0xE280, 0x2026))
	var cases []vecIn
	pages := []string{"main", "cb", "ed", "dd", "fd", "ddcb", "fdcb"}
	for _, page := range pages {
		for op := 0; op < 256; op++ {
			if page == "main" && (op == 0xCB || op == 0xDD || op == 0xED || op == 0xFD || isSuffix(byte(op))) {
				continue
			}
			if (page == "dd" || page == "fd") && op == 0xCB {
				continue // DD CB d xx is covered by the ddcb/fdcb pages
			}
			for _, adl := range []int{0, 1} {
				for _, sfx := range suffixes {
					for s := 0; s < samplesPerOpcode; s++ {
						c := randomCase(rng, adl)
						c.Page, c.Op, c.Sfx, c.Kind = page, op, sfx, "random"
						c.ID = fmt.Sprintf("%s/%02X/%s/adl%d/%d", page, op, sfxName(sfx), adl, s)
						code := encode(page, op, sfx, byte(rng.IntN(256)))
						if (page == "dd" || page == "fd") && op == 0xED {
							// DD ED xx: the prefix is ignored; follow with an ordinary ED instruction.
							code = append(code, edAfterIdx[rng.IntN(len(edAfterIdx))])
						}
						if page == "ed" {
							if rep, bc := blockRepeat(op); rep {
								c.Until = 1
								c.Steps = 64
								n := uint32(1 + rng.IntN(6))
								if bc {
									c.BC = c.BC&^0xFFFF | n // upper byte random: in .S/Z80 mode only BC[15:0] counts
									if adl == 1 && (sfx == 0 || sfx == 0x49 || sfx == 0x5B) || adl == 0 && (sfx == 0x49 || sfx == 0x5B) {
										c.BC = n
									}
								} else {
									c.BC = c.BC&^0xFF00 | n<<8
								}
							}
						}
						c.Mem = [][2]any{{float64(pcAddr(&c)), fmt.Sprintf("%x", code)}}
						cases = append(cases, c)
					}
				}
			}
		}
	}
	cases = append(cases, directedCases(rng)...)
	return cases
}

func pcAddr(c *vecIn) uint32 {
	if c.ADL != 0 {
		return c.PC & 0xFFFFFF
	}
	return uint32(c.MB)<<16 | c.PC&0xFFFF
}

// encode builds the instruction bytes for a page/opcode with an optional
// suffix. Operand bytes come from the memory fill, except the DDCB
// displacement, which is d.
func encode(page string, op, sfx int, d byte) []byte {
	var b []byte
	if sfx != 0 {
		b = append(b, byte(sfx))
	}
	switch page {
	case "main":
		b = append(b, byte(op))
	case "cb":
		b = append(b, 0xCB, byte(op))
	case "ed":
		b = append(b, 0xED, byte(op))
	case "dd":
		b = append(b, 0xDD, byte(op))
	case "fd":
		b = append(b, 0xFD, byte(op))
	case "ddcb":
		b = append(b, 0xDD, 0xCB, d, byte(op))
	case "fdcb":
		b = append(b, 0xFD, 0xCB, d, byte(op))
	}
	return b
}

func randomCase(rng *rand.Rand, adl int) vecIn {
	r24 := func() uint32 { return rng.Uint32() & 0xFFFFFF }
	c := vecIn{ADL: adl, MADL: rng.IntN(2), MB: rng.IntN(256),
		A: rng.IntN(256), F: rng.IntN(256), BC: r24(), DE: r24(), HL: r24(), IX: r24(), IY: r24(),
		SPS: rng.Uint32() & 0xFFFF, SPL: r24(), I: rng.IntN(256), R: rng.IntN(256),
		A2: rng.IntN(256), F2: rng.IntN(256), BC2: r24(), DE2: r24(), HL2: r24(),
		MSeed: rng.Uint32(), PSeed: rng.Uint32(), Steps: 1}
	iff := rng.IntN(2)
	c.IFF1, c.IFF2 = iff, iff
	if rng.IntN(4) == 0 {
		c.IFF2 = 1 - iff
	}
	if adl == 1 {
		c.PC = r24()
	} else {
		c.PC = rng.Uint32() & 0xFFFF
	}
	return c
}

// directedCases are the edge cases random sampling hits rarely: carries out
// of bits 7/15/23, upper-byte contents, stack and PC wrap, block counters
// 0/1/large, mixed-mode control transfers with known mode bytes.
func directedCases(rng *rand.Rand) []vecIn {
	var out []vecIn
	n := 0
	mk := func(adl int, code []byte, setup func(c *vecIn), notes string) {
		c := randomCase(rng, adl)
		c.MADL = 0
		c.Page, c.Kind, c.Notes = "directed", "directed", notes
		if len(code) > 0 {
			c.Op = int(code[0])
		}
		setup(&c)
		c.ID = fmt.Sprintf("directed/%d/adl%d", n, adl)
		n++
		mem := [][2]any{{float64(pcAddr(&c)), fmt.Sprintf("%x", code)}}
		c.Mem = append(mem, c.Mem...)
		out = append(out, c)
	}
	both := []int{0, 1}
	// 24/16-bit add/adc/sbc at the carry boundaries, every suffix.
	vals := []uint32{0x000000, 0x000001, 0x007FFF, 0x008000, 0x00FFFF, 0x010000, 0x7FFFFF, 0x800000, 0xFFFFFF, 0x12FFFF, 0xAB0FFF}
	arith := [][]byte{{0x09}, {0x19}, {0x29}, {0xED, 0x4A}, {0xED, 0x5A}, {0xED, 0x42}, {0xED, 0x52}, {0xED, 0x6A}, {0xED, 0x62}, {0xDD, 0x09}, {0xFD, 0x29}, {0x23}, {0x2B}, {0x03}, {0x1B}, {0xDD, 0x23}, {0xEB}, {0xED, 0x6C}}
	for _, adl := range both {
		for _, sfx := range suffixes {
			for _, a := range arith {
				for i := 0; i < 6; i++ {
					hl, rr := vals[rng.IntN(len(vals))], vals[rng.IntN(len(vals))]
					cy := rng.IntN(2)
					code := a
					if sfx != 0 {
						code = append([]byte{byte(sfx)}, a...)
					}
					mk(adl, code, func(c *vecIn) {
						c.HL, c.BC, c.DE, c.IX, c.IY = hl, rr, rr, hl, hl
						c.F = c.F&^1 | cy
					}, "arith boundary")
				}
			}
		}
	}
	// 8-bit carries at bit 7 / half carries.
	for _, adl := range both {
		for _, op := range []byte{0x80, 0x88, 0x90, 0x98, 0xB8, 0x3C, 0x3D, 0x27, 0xED} {
			for _, a := range []int{0x00, 0x0F, 0x7F, 0x80, 0xFF, 0x99} {
				code := []byte{op}
				if op == 0xED {
					code = []byte{0xED, 0x44}
				}
				aa := a
				mk(adl, code, func(c *vecIn) { c.A = aa; c.BC = c.BC&^0xFF00 | uint32(rng.IntN(256))<<8 }, "8-bit boundary")
			}
		}
	}
	// Stack wrap: PUSH/POP/CALL/RET/RST with SPL/SPS at 0 and at the top.
	stackOps := [][]byte{{0xC5}, {0xC1}, {0xF5}, {0xF1}, {0xDD, 0xE5}, {0xE3}, {0xCD}, {0xC9}, {0xFF}, {0xED, 0x65, 0x10}}
	for _, adl := range both {
		for _, sfx := range suffixes {
			for _, so := range stackOps {
				for _, sp := range []uint32{0, 1, 2, 0xFFFF, 0xFFFFFF} {
					code := so
					if sfx != 0 {
						code = append([]byte{byte(sfx)}, so...)
					}
					spv := sp
					mk(adl, code, func(c *vecIn) { c.SPL = spv & 0xFFFFFF; c.SPS = spv & 0xFFFF }, "stack wrap")
				}
			}
		}
	}
	// PC wrap and memory-operand wrap.
	for _, adl := range both {
		for _, code := range [][]byte{{0x00}, {0x21}, {0x3E}, {0x18}, {0x10}} {
			cc := code
			mk(adl, cc, func(c *vecIn) {
				if adl == 1 {
					c.PC = 0xFFFFFF
				} else {
					c.PC = 0xFFFF
				}
			}, "pc wrap")
		}
		for _, a := range []uint32{0xFFFF, 0xFFFE, 0xFFFFFF, 0xFFFFFE} {
			for _, code := range [][]byte{{0x2A}, {0x22}, {0xED, 0x4B}, {0xED, 0x43}, {0xED, 0x7B}, {0x3A}, {0xDD, 0x2A}} {
				aa := a
				cc := append([]byte{}, code...)
				cc = append(cc, byte(aa), byte(aa>>8), byte(aa>>16))
				mk(adl, cc, func(c *vecIn) {}, "operand wrap")
			}
		}
		// (IX+d) at both displacement limits and IX near 0 / top.
		for _, ix := range []uint32{0, 0x7F, 0xFFFF, 0xFFFFFF, 0x10000} {
			for _, d := range []byte{0x80, 0x7F, 0x00, 0xFF} {
				for _, op := range []byte{0x7E, 0x77, 0x34, 0x27, 0x2F, 0x31, 0x3F} {
					ixv := ix
					mk(adl, []byte{0xDD, op, d}, func(c *vecIn) { c.IX = ixv }, "index displacement")
				}
			}
		}
	}
	// Block instructions with BC = 0, 1 and large (partial runs).
	for _, adl := range both {
		for _, sfx := range suffixes {
			for _, op := range []byte{0xB0, 0xB8, 0xB1, 0xB9, 0xA0, 0xA8, 0xA1, 0xC3, 0x94} {
				for _, bc := range []uint32{0, 1, 2, 0x10000, 0xFFFFFF, 0x010001} {
					code := []byte{0xED, op}
					if sfx != 0 {
						code = append([]byte{byte(sfx)}, code...)
					}
					bcv := bc
					rep, _ := blockRepeat(int(op))
					mk(adl, code, func(c *vecIn) {
						c.BC = bcv
						if rep {
							c.Steps = 3
							if bcv == 1 || bcv == 2 {
								c.Until, c.Steps = 1, 8
							}
						}
					}, "block counter")
				}
			}
		}
	}
	// Mixed-mode control transfer with an explicit mode byte on the stack:
	// RET/RETI/RETN with each suffix, mode byte 02/03, MADL 0/1.
	for _, adl := range both {
		for _, sfx := range suffixes {
			for _, ret := range [][]byte{{0xC9}, {0xED, 0x4D}, {0xED, 0x45}, {0xC8}} {
				for _, mode := range []byte{2, 3} {
					code := ret
					if sfx != 0 {
						code = append([]byte{byte(sfx)}, ret...)
					}
					m := mode
					mk(adl, code, func(c *vecIn) {
						c.F |= 0x40
						c.Mem = append(c.Mem, [2]any{float64(c.SPL), fmt.Sprintf("%02x", m)})
					}, "mode byte")
				}
			}
		}
		// CALL / RST / JP with every suffix and MADL 0/1.
		for _, sfx := range suffixes {
			for _, code0 := range [][]byte{{0xCD}, {0xC4}, {0xCF}, {0xC7}, {0xC3}, {0xE9}, {0xDD, 0xE9}} {
				for madl := 0; madl < 2; madl++ {
					code := code0
					if sfx != 0 {
						code = append([]byte{byte(sfx)}, code0...)
					}
					md := madl
					mk(adl, code, func(c *vecIn) { c.MADL = md; c.F &^= 0x40 }, "mixed control")
				}
			}
		}
		// Double suffix and suffix before prefix.
		for _, code := range [][]byte{{0x40, 0x5B, 0x21}, {0x5B, 0x40, 0x21}, {0x49, 0x49, 0x00}, {0x52, 0xDD, 0x21}, {0x5B, 0xED, 0x07}} {
			cc := code
			mk(adl, cc, func(c *vecIn) {}, "suffix chain")
		}
	}
	// LD MB,A in both modes; LD A,I / LD A,R with IEF1 != IEF2.
	for _, adl := range both {
		for _, code := range [][]byte{{0xED, 0x6D}, {0xED, 0x6E}, {0xED, 0x57}, {0xED, 0x5F}, {0xED, 0x47}, {0xED, 0x4F}} {
			for k := 0; k < 4; k++ {
				cc := code
				kk := k
				mk(adl, cc, func(c *vecIn) { c.IFF1, c.IFF2 = kk&1, kk>>1 }, "control registers")
			}
		}
	}
	return out
}
