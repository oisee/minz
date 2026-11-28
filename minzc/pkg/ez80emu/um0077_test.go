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

// TestUM0077Cycles executes every transcribed UM0077 attribute row (one
// instruction encoding, ADL mode and condition outcome per check) on a
// zero-wait-state bus and compares the measured cycles with the manual's
// "Cycle" column. Rows where UM0077 is internally inconsistent are listed in
// um0077Exceptions with the value we use and why; an exception that stops
// mismatching fails the test, so the list cannot go stale.

type umRow struct {
	line             int
	mn, operand, adl string
	cycles, opcode   string
	setup            string
	source           string
}

func loadUMRows(t *testing.T, path string) []umRow {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var rows []umRow
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := sc.Text()
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		c := strings.Split(l, "\t")
		if len(c) < 6 {
			t.Fatalf("%s: bad row %q", path, l)
		}
		n, _ := strconv.Atoi(c[0])
		r := umRow{line: n, mn: c[1], operand: c[2], adl: c[3], cycles: c[4], opcode: c[5], source: path}
		if len(c) > 6 {
			r.setup = c[6]
		}
		rows = append(rows, r)
	}
	return rows
}

// Representative encodings for the jj / kk placeholders, keyed by the base
// mnemonic (suffix removed) and operand as printed.
var umPlaceholder = map[string]byte{
	"ADC A,r": 0x88, "ADD A,r": 0x80, "SUB A,r": 0x90, "SBC A,r": 0x98,
	"AND A,r": 0xA0, "XOR A,r": 0xA8, "OR A,r": 0xB0, "CP A,r": 0xB8,
	"ADC HL,ss": 0x4A, "SBC HL,rr": 0x42, "ADD HL,rr": 0x09, "ADD IX,rxy": 0x09, "ADD IY,rxy": 0x09,
	"BIT b,(HL)": 0x46, "BIT b,(IX+d)": 0x46, "BIT b,(IY+d)": 0x46, "BIT b,r": 0x40,
	"RES b,(HL)": 0x86, "RES b,(IX+d)": 0x86, "RES b,(IY+d)": 0x86, "RES b,r": 0x80,
	"SET b,(HL)": 0xC6, "SET b,(IX+d)": 0xC6, "SET b,(IY+d)": 0xC6, "SET b,r": 0xC0,
	"CALL cc,Mmn": 0xC4, "CALL cc,mn": 0xC4, "JP cc,Mmn": 0xC2, "JP cc,mn": 0xC2, "JR cc’,d": 0x20, "RET cc": 0xC0,
	"DEC r": 0x05, "INC r": 0x04, "DEC rr": 0x0B, "INC rr": 0x03,
	"IN0 r,(n)": 0x00, "IN r,(BC)": 0x40, "OUT (BC),r": 0x41, "OUT0 (n),r": 0x01, "TST A,r": 0x04,
	"LD (HL),r": 0x70, "LD (IX+d),r": 0x70, "LD (IY+d),r": 0x70,
	"LD IXH,r": 0x60, "LD IXL,r": 0x68, "LD IYH,r": 0x60, "LD IYL,r": 0x68,
	"LD r,(HL)": 0x46, "LD r,(IX+d)": 0x46, "LD r,(IY+d)": 0x46, "LD r,n": 0x06, "LD r,r’": 0x41,
	"LD ss,Mmn": 0x01, "LD ss,mn": 0x01, "LD rr,(mn)": 0x4B, "LD rr,(Mmn)": 0x4B,
	"LEA rr,IX+d": 0x02, "LEA rr,IY+d": 0x03, "POP rr": 0xC1, "PUSH rr": 0xC5,
	"RL r": 0x10, "RLC r": 0x00, "RR r": 0x18, "RRC r": 0x08, "SLA r": 0x20, "SRA r": 0x28, "SRL r": 0x38,
	"RST n": 0xC7,
}

// um0077Exceptions: UM0077 rows whose printed cycle count this core does not
// reproduce, keyed "line/ADL[/cond]". Each entry states our value and why.
var um0077Exceptions = map[string]string{
	// LD DE/HL,(IY+d): printed 4/5 while LD BC,(IY+d) and all (IX+d) forms are 5/6;
	// 3 fetched bytes + 2/3 data bytes = 5/6. Known misprint (research notes).
	"10093/adl0": "use 5", "10093/adl1": "use 6", "10094/adl1": "use 6", "10095/adl0": "use 7",
	"10096/adl0": "use 5", "10096/adl1": "use 6", "10097/adl1": "use 6", "10098/adl0": "use 7",
	// LD SP,(Mmn): printed 5/6 while LD BC/DE,(Mmn) are 6/8; 4/5 fetched + 2/3 read.
	"10388/adl0": "use 6", "10389/adl1": "use 8", "10390/adl0": "use 9", "10391/adl1": "use 7",
	// MLT.S/MLT.L SP: printed 6, the same as unsuffixed MLT; every other suffixed
	// row costs one more cycle for the suffix byte. We charge it here too.
	"10822/adl0": "use 7", "10823/adl1": "use 7",
	// RES/SET b,(HL) and (IX/Y+d): printed 3 / 5, the same as BIT, which only reads.
	// A read-modify-write needs at least fetches + read + write (4 / 6); we use the
	// RL (HL) / RL (IX+d) timing (5 / 7: one internal cycle) for all of CB-page RMW.
	"12496/adl0": "use 5", "12496/adl1": "use 5", "12497/adl1": "use 6", "12498/adl0": "use 6",
	"12546/adl0": "use 7", "12546/adl1": "use 7", "12547/adl1": "use 8", "12548/adl0": "use 8",
	"12549/adl0": "use 7", "12549/adl1": "use 7", "12550/adl1": "use 8", "12551/adl0": "use 8",
	"14593/adl0": "use 5", "14593/adl1": "use 5", "14594/adl1": "use 6", "14595/adl0": "use 6",
	"14639/adl0": "use 7", "14639/adl1": "use 7", "14640/adl1": "use 8", "14641/adl0": "use 8",
	"14642/adl0": "use 7", "14642/adl1": "use 7", "14643/adl1": "use 8", "14644/adl0": "use 8",
	// RET.L: printed 6 / 7, one less than RET.L cc taken (8 / 9) minus the condition
	// cycle and than RETI.L / RETN.L (8 / 9); we use 2 internal cycles as those do.
	"12720/adl0": "use 7 (return to Z80) / 8 (to ADL)", "12721/adl1": "use 8 (return to ADL) / 7 (to Z80)",
	// LD IXH/IXL/IYH/IYL,n: printed 2 with opcode "DD, 26" -- the n byte is missing
	// from the opcode column too; DD 26 nn is 3 fetched bytes.
	"9097/adl0": "use 3", "9097/adl1": "use 3", "9098/adl0": "use 3", "9098/adl1": "use 3",
	"9099/adl0": "use 3", "9099/adl1": "use 3", "9100/adl0": "use 3", "9100/adl1": "use 3",
	// LD.IL (Mmn),A in Z80 mode (5B 32 nn mm MM): printed 5; 5 fetched bytes + 1 write.
	// LD.LIL A,(Mmn) in the same mode is printed 6.
	"9582/adl0": "use 6",
}

// Opcode-column misprints corrected before execution (line -> opcode).
var um0077OpcodeFix = map[int]string{
	10862: "ED,44",    // NEG printed "EE, 44"
	8776:  "49,7E",    // LD.L A,(HL) in Z80 mode printed "40, 7E"
	15537: "49,ED,34", // TST.L A,(HL) printed "49, ED, 73"
}

type umCheck struct {
	key     string
	adl     bool
	code    []byte
	want    int
	cond    int // -1: unconditional, 0: condition false, 1: condition true
	count   int // repeat count for block instructions (0 = not a block repeat)
	retMode string
	row     umRow
}

func expandUMRow(t *testing.T, r umRow) []umCheck {
	base := r.mn
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	if fix, ok := um0077OpcodeFix[r.line]; ok {
		r.opcode = fix
	}
	var code []byte
	for _, tok := range strings.Split(r.opcode, ",") {
		switch tok {
		case "nn":
			code = append(code, 0x34)
		case "mm":
			code = append(code, 0x12)
		case "MM":
			code = append(code, 0x06)
		case "dd":
			code = append(code, 0x05)
		case "jj", "kk":
			b, ok := umPlaceholder[base+" "+r.operand]
			if !ok {
				t.Errorf("line %d: no placeholder encoding for %q", r.line, base+" "+r.operand)
				return nil
			}
			code = append(code, b)
		default:
			v, err := strconv.ParseUint(tok, 16, 8)
			if err != nil {
				t.Errorf("line %d: bad opcode token %q", r.line, tok)
				return nil
			}
			code = append(code, byte(v))
		}
	}
	var modes []bool
	switch r.adl {
	case "0":
		modes = []bool{false}
	case "1":
		modes = []bool{true}
	default:
		modes = []bool{false, true}
	}
	retMode := ""
	if strings.HasPrefix(r.setup, "ret=") {
		retMode = r.setup[4:]
	}
	var out []umCheck
	for mi, adl := range modes {
		cyc := r.cycles
		if r.adl == "0/1" && strings.Contains(cyc, "/") {
			cyc = strings.Split(cyc, "/")[mi]
		}
		key := fmt.Sprintf("%d/adl%d", r.line, b2i(adl))
		if retMode != "" {
			key += "/" + retMode
		}
		switch {
		case strings.Contains(cyc, "+") && strings.HasSuffix(cyc, "n"):
			p := strings.Split(strings.TrimSuffix(cyc, "n"), "+")
			b, _ := strconv.Atoi(p[0])
			per, _ := strconv.Atoi(p[1])
			for _, n := range []int{1, 3} {
				out = append(out, umCheck{key: fmt.Sprintf("%s/n%d", key, n), adl: adl, code: code, want: b + per*n, cond: -1, count: n, row: r})
			}
		case strings.Contains(cyc, "/"):
			p := strings.Split(cyc, "/")
			for ci, s := range p {
				w, _ := strconv.Atoi(s)
				out = append(out, umCheck{key: fmt.Sprintf("%s/c%d", key, ci), adl: adl, code: code, want: w, cond: ci, retMode: retMode, row: r})
			}
		default:
			w, err := strconv.Atoi(cyc)
			if err != nil {
				t.Errorf("line %d: bad cycles %q", r.line, cyc)
				continue
			}
			out = append(out, umCheck{key: key, adl: adl, code: code, want: w, cond: -1, retMode: retMode, row: r})
		}
	}
	return out
}

// runUMCheck executes one encoding on a fresh CPU and returns its cycles.
func runUMCheck(ch umCheck) int {
	bus := &FlatBus{}
	c := New(bus)
	c.ADL = ch.adl
	c.MBASE = 0x04
	if ch.adl {
		c.PC = 0x041000
	} else {
		c.PC = 0x1000
	}
	bus.Load(c.PCAddr(), ch.code)
	c.A, c.F = 0xFF, 0
	c.BC, c.DE, c.HL = 0x000003, 0x002000, 0x003000
	if ch.adl {
		c.DE, c.HL = 0x052000, 0x053000
	}
	c.IX, c.IY = c.HL, c.HL+0x100
	c.SPS, c.SPL = 0x8000, 0x078000
	// Mode byte and return addresses on both stacks (suffixed returns).
	mode := byte(2)
	if ch.retMode == "adl" || ch.retMode == "" && ch.adl {
		mode = 3
	}
	bus.Load(c.SPL, []byte{mode, 0x00, 0x20, 0x04, 0x00})
	bus.Load(0x048000, []byte{0x00, 0x20})
	// Condition: every conditional row uses NZ (or DJNZ / B).
	isDJNZ := ch.row.mn == "DJNZ"
	switch ch.cond {
	case 0:
		c.F = fZ
		if isDJNZ {
			c.BC = 0x000100
		}
	case 1:
		c.F = 0
		if isDJNZ {
			c.BC = 0x000200
		}
	}
	if ch.count > 0 {
		if strings.Contains(ch.row.mn, "2R") || strings.Contains(ch.row.mn, "RX") || strings.HasPrefix(ch.row.mn, "LD") || strings.HasPrefix(ch.row.mn, "CP") {
			c.BC = uint32(ch.count) // BC counter
		} else {
			c.BC = uint32(ch.count)<<8 | 0x10 // B counter, C = port low byte
		}
	}
	start := c.PC
	c.Step()
	if ch.count > 0 {
		for i := 0; i < 100 && c.PC == start; i++ {
			c.Step()
		}
	}
	return int(c.Cycles)
}

func TestUM0077Cycles(t *testing.T) {
	rows := loadUMRows(t, "testdata/um0077_rows.tsv")
	rows = append(rows, loadUMRows(t, "testdata/um0077_rows_manual.tsv")...)
	var checks []umCheck
	for _, r := range rows {
		checks = append(checks, expandUMRow(t, r)...)
	}
	matched, excepted := 0, 0
	seen := map[string]bool{}
	var bad []string
	for _, ch := range checks {
		got := runUMCheck(ch)
		exc, isExc := um0077Exceptions[ch.key]
		if got == ch.want {
			matched++
			if isExc {
				bad = append(bad, fmt.Sprintf("%s %s %s: listed as exception (%s) but now matches %d", ch.key, ch.row.mn, ch.row.operand, exc, got))
			}
			continue
		}
		if isExc {
			excepted++
			seen[ch.key] = true
			continue
		}
		bad = append(bad, fmt.Sprintf("%s %-8s %-12s %X: UM0077 %d, core %d", ch.key, ch.row.mn, ch.row.operand, ch.code, ch.want, got))
	}
	for k := range um0077Exceptions {
		found := false
		for _, ch := range checks {
			if ch.key == k {
				found = true
			}
		}
		if !found {
			bad = append(bad, "exception key "+k+" matches no check")
		}
	}
	sort.Strings(bad)
	t.Logf("UM0077 rows: %d, checks: %d, matching: %d, documented exceptions: %d", len(rows), len(checks), matched, excepted)
	if len(bad) > 0 {
		t.Errorf("%d cycle mismatches:\n%s", len(bad), strings.Join(bad, "\n"))
	}
}
