package z80asm

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/ez80emu"
)

// Completeness of the eZ80 encoder, generated from the eZ80 core's decode
// table (ez80emu/testdata/decode_table.txt): every legal slot (DD/FD and
// DDCB/FDCB slots once for IX and once for IY), in ADL=0 and ADL=1, with no
// suffix and each of .S .L .IS .IL .SIS .LIS .SIL .LIL. For each case:
//   - a suffix the instruction does not take must be refused;
//   - otherwise the canonical mnemonic must assemble to exactly the slot's
//     bytes with operands of the right width (Mmn: 2 or 3 bytes by .IS/.IL,
//     else by ADL),
//   - ez80emu.Mnemonic must decode the bytes back to the same instruction
//     and suffix, and
//   - the eZ80 core must fetch exactly that many instruction-stream bytes
//     when it executes the instruction once.
// The suffix rules expected here come from the UM0077 attribute rows
// (ez80emu/testdata/um0077_rows*.tsv) and Tables 14-20, not from the encoder.

type tableEntry struct {
	page string // main CB ED DD FD DDCB FDCB
	op   byte
	text string
}

var tableLineRe = regexp.MustCompile(`^(main|CB|ED|DD/FD|DDCB/FDCB)\s+([0-9A-F]{2})\s+(.*?)\s*\|`)

func loadDecodeTable(t *testing.T) []tableEntry {
	data, err := os.ReadFile("../ez80emu/testdata/decode_table.txt")
	if err != nil {
		t.Fatal(err)
	}
	swap := strings.NewReplacer("IX", "IY", "IY", "IX")
	var out []tableEntry
	for _, l := range strings.Split(string(data), "\n") {
		m := tableLineRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		v, _ := strconv.ParseUint(m[2], 16, 8)
		op := byte(v)
		switch m[1] {
		case "DD/FD":
			out = append(out, tableEntry{"DD", op, m[3]}, tableEntry{"FD", op, swap.Replace(m[3])})
		case "DDCB/FDCB":
			out = append(out, tableEntry{"DDCB", op, m[3]}, tableEntry{"FDCB", op, swap.Replace(m[3])})
		default:
			out = append(out, tableEntry{m[1], op, m[3]})
		}
	}
	return out
}

// UM0077-derived suffix classes. "none": no suffixed row; "ret": only .L
// rows (RET/RETI/RETN, Tables 18-20); "jp": .SIS/.LIL rows (JP Mmn, Table
// 15); "all": .S/.L or .IS/.IL rows (any full suffix is legal).
type umRowKey struct{ mn, operand string }

func loadUMSuffixRows(t *testing.T) map[umRowKey]map[string]bool {
	rows := map[umRowKey]map[string]bool{}
	for _, path := range []string{"../ez80emu/testdata/um0077_rows.tsv", "../ez80emu/testdata/um0077_rows_manual.tsv"} {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			l := sc.Text()
			if l == "" || strings.HasPrefix(l, "#") {
				continue
			}
			c := strings.Split(l, "\t")
			mn, sfx := c[1], ""
			if i := strings.IndexByte(mn, '.'); i >= 0 {
				mn, sfx = mn[:i], mn[i+1:]
			}
			k := umRowKey{mn, strings.ReplaceAll(c[2], "’", "'")}
			if rows[k] == nil {
				rows[k] = map[string]bool{}
			}
			if sfx != "" {
				rows[k][sfx] = true
			}
		}
		f.Close()
	}
	return rows
}

var umOperandRe = map[string]string{
	"r": `(A|B|C|D|E|H|L)`, "r'": `(A|B|C|D|E|H|L)`, "rr": `(BC|DE|HL)`, "ss": `(BC|DE|HL)`,
	"rxy": `(BC|DE|IX|IY)`, "b": `[0-7]`, "cc": `(NZ|Z|NC|C|PO|PE|P|M)`, "cc'": `(NZ|Z|NC|C)`,
	"n": `(n|[0-9A-F]+h)`, "mn": `Mmn`, "Mmn": `Mmn`, "d": `d`,
}

// umClass finds the UM0077 rows of a decode-table instruction and derives
// its suffix class; ok is false when no row matches.
func umClass(rows map[umRowKey]map[string]bool, text string) (string, bool) {
	mn, ops := text, ""
	if i := strings.IndexByte(text, ' '); i >= 0 {
		mn, ops = text[:i], text[i+1:]
	}
	found, sfx := false, map[string]bool{}
	for k, s := range rows {
		if k.mn != mn {
			continue
		}
		pat := k.operand
		if pat == "—" || pat == "" {
			pat = ""
		}
		var re strings.Builder
		re.WriteString("^")
		for _, tok := range regexp.MustCompile(`[A-Za-z']+|[^A-Za-z']`).FindAllString(pat, -1) {
			if r, ok := umOperandRe[tok]; ok {
				re.WriteString(r)
			} else {
				re.WriteString(regexp.QuoteMeta(tok))
			}
		}
		re.WriteString("$")
		if regexp.MustCompile(re.String()).MatchString(ops) {
			found = true
			for x := range s {
				sfx[x] = true
			}
		}
	}
	if !found {
		return "", false
	}
	switch {
	case len(sfx) == 0:
		return "none", true
	case sfx["SIS"] || sfx["LIL"]:
		if !sfx["S"] && !sfx["IS"] && !sfx["IL"] && !sfx["L"] && mn == "JP" {
			return "jp", true
		}
		return "all", true
	case sfx["L"] && !sfx["S"] && !sfx["IS"] && !sfx["IL"]:
		return "ret", true
	}
	return "all", true
}

func classAllows(class string, full string) bool {
	switch class {
	case "all":
		return true
	case "jp":
		return full == "SIS" || full == "LIL"
	case "ret":
		return full == "LIS" || full == "LIL"
	}
	return false
}

// UM0077 Table 11, written independently of the encoder.
var table11 = map[string][2]string{
	"S": {"SIS", "SIL"}, "L": {"LIS", "LIL"}, "IS": {"SIS", "LIS"}, "IL": {"SIL", "LIL"},
	"SIS": {"SIS", "SIS"}, "LIS": {"LIS", "LIS"}, "SIL": {"SIL", "SIL"}, "LIL": {"LIL", "LIL"},
}
var suffixByte = map[string]byte{"SIS": 0x40, "LIS": 0x49, "SIL": 0x52, "LIL": 0x5B}

type fetchBus struct {
	*ez80emu.FlatBus
	fetches int
}

func (b *fetchBus) MemWait(_ uint32, write, fetch bool) int {
	if fetch && !write {
		b.fetches++
	}
	return 0
}
func (b *fetchBus) PortWait(uint16, bool) int { return 0 }

// instantiate turns a decode-table text into source and the operand bytes
// it must produce (in encoding order: d, n, Mmn, relative d).
func instantiate(text string, wordLen int) (src string, d, n, w []byte, rel bool) {
	mn, ops := text, []string(nil)
	if i := strings.IndexByte(text, ' '); i >= 0 {
		mn, ops = text[:i], strings.Split(text[i+1:], ",")
	}
	word := "$3456"
	wb := []byte{0x56, 0x34}
	if wordLen == 3 {
		word, wb = "$123456", []byte{0x56, 0x34, 0x12}
	}
	var out []string
	for _, o := range ops {
		switch o {
		case "n":
			out, n = append(out, "$5A"), []byte{0x5A}
		case "(n)":
			out, n = append(out, "($5A)"), []byte{0x5A}
		case "Mmn":
			out, w = append(out, word), wb
		case "(Mmn)":
			out, w = append(out, "("+word+")"), wb
		case "d":
			out, rel = append(out, "$+7"), true
		case "(IX+d)", "(IY+d)":
			out, d = append(out, "("+o[1:3]+"-3)"), []byte{0xFD}
		case "IX+d", "IY+d":
			out, d = append(out, o[:2]+"+5"), []byte{0x05}
		default:
			out = append(out, o)
		}
	}
	src = mn
	if len(out) > 0 {
		src += " " + strings.Join(out, ",")
	}
	return
}

func TestEZ80EncoderCompleteness(t *testing.T) {
	entries := loadDecodeTable(t)
	rows := loadUMSuffixRows(t)
	bus := &fetchBus{FlatBus: &ez80emu.FlatBus{}}
	const org = 0x1000
	var accepted, refused, total int
	var noRow []string
	for _, e := range entries {
		class, ok := umClass(rows, e.text)
		if !ok {
			noRow = append(noRow, e.text)
			class = [...]string{"none", "all", "jp", "ret"}[ez80SuffixClass(strings.SplitN(e.text, " ", 2)[0], ez80TestOps(e.text))]
		}
		for _, adl := range []int{0, 1} {
			for _, written := range []string{"", "S", "L", "IS", "IL", "SIS", "LIS", "SIL", "LIL"} {
				total++
				full := ""
				if written != "" {
					full = table11[written][adl]
				}
				long := adl == 1
				if full != "" {
					long = full == "SIL" || full == "LIL"
				}
				wl := 2
				if long {
					wl = 3
				}
				src, d, n, w, rel := instantiate(e.text, wl)
				mnSrc := src
				if written != "" {
					if i := strings.IndexByte(src, ' '); i >= 0 {
						mnSrc = src[:i] + "." + written + src[i:]
					} else {
						mnSrc = src + "." + written
					}
				}
				name := fmt.Sprintf("ADL%d %s", adl, mnSrc)
				r, err := NewAssembler().AssembleString(fmt.Sprintf(".ASSUME ADL=%d\nORG $%X\n%s\n", adl, org, mnSrc))
				legal := full == "" || classAllows(class, full)
				if !legal {
					if err == nil && len(r.Errors) == 0 {
						t.Errorf("%s: accepted (% X), but UM0077 class %q has no %s", name, r.Binary, class, full)
					}
					refused++
					continue
				}
				if err != nil || len(r.Errors) != 0 {
					t.Errorf("%s: %v %v", name, err, r.Errors)
					continue
				}
				var want []byte
				if full != "" {
					want = append(want, suffixByte[full])
				}
				switch e.page {
				case "main":
					want = append(want, e.op)
				case "CB", "ED", "DD", "FD":
					want = append(want, map[string]byte{"CB": 0xCB, "ED": 0xED, "DD": 0xDD, "FD": 0xFD}[e.page], e.op)
				case "DDCB", "FDCB":
					want = append(want, map[string]byte{"DDCB": 0xDD, "FDCB": 0xFD}[e.page], 0xCB, d[0], e.op)
					d = nil
				}
				want = append(append(append(want, d...), n...), w...)
				if rel {
					want = append(want, byte(7-(len(want)+1)))
				}
				if !bytes.Equal(r.Binary, want) {
					t.Errorf("%s: got % X, want % X", name, r.Binary, want)
					continue
				}
				// Round trip through the core's decoder.
				read := func(a uint32) byte {
					if a >= org && int(a-org) < len(want) {
						return want[a-org]
					}
					return 0
				}
				wantMn := e.text
				if full != "" {
					wantMn = "." + full + " " + e.text
				}
				if got := ez80emu.Mnemonic(read, org); got != wantMn {
					t.Errorf("%s: decodes as %q, want %q", name, got, wantMn)
				}
				// The core fetches exactly len(want) instruction bytes.
				bus.Load(org, append(append([]byte{}, want...), 0, 0, 0, 0))
				c := ez80emu.New(bus)
				c.ADL, c.PC, c.BC, c.SPL, c.SPS, c.HL, c.DE = adl == 1, org, 0x0101, 0x8000, 0x8000, 0x4000, 0x5000
				bus.fetches = 0
				c.Step()
				if bus.fetches != len(want) || c.TrapPending {
					t.Errorf("%s: core fetched %d bytes for % X", name, bus.fetches, want)
				}
				accepted++
			}
		}
	}
	t.Logf("%d decode-table instructions (DD/FD, DDCB/FDCB counted for IX and IY) x 2 modes x 9 suffix spellings = %d cases: %d assembled and round-tripped, %d refused as illegal suffixes", len(entries), total, accepted, refused)
	sort.Strings(noRow)
	t.Logf("%d instructions without a transcribed UM0077 attribute row (encoder rule used): %s", len(noRow), strings.Join(noRow, "; "))
	if total != accepted+refused {
		t.Errorf("%d cases failed", total-accepted-refused)
	}
}

func ez80TestOps(text string) []string {
	if i := strings.IndexByte(text, ' '); i >= 0 {
		return strings.Split(text[i+1:], ",")
	}
	return nil
}

// TestEZ80SuffixClassMatchesUM0077 checks the encoder's rule-based suffix
// classes against the UM0077 attribute rows for every instruction that has
// rows.
func TestEZ80SuffixClassMatchesUM0077(t *testing.T) {
	rows := loadUMSuffixRows(t)
	names := [...]string{"none", "all", "jp", "ret"}
	checked := 0
	for _, f := range ez80FormList {
		um, ok := umClass(rows, f.Text)
		if !ok {
			continue
		}
		checked++
		if names[f.Class] != um {
			t.Errorf("%s: encoder class %s, UM0077 rows say %s", f.Text, names[f.Class], um)
		}
	}
	t.Logf("%d of %d forms checked against UM0077 rows; duplicates in the decode table: %v", checked, len(ez80FormList), ez80Dupes)
}
