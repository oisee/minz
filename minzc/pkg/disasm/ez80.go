package disasm

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/ez80emu"
)

// eZ80 disassembly (ADL=0 or ADL=1), driven by the eZ80 core's decode table
// (ez80emu.DecodeTable): the mnemonic of every legal slot is its UM0077
// spelling, so the output reassembles with mza in the same mode. Illegal
// slots (the CPU traps on them) are printed as DB.

var ez80Pages = map[string]*[256]string{
	"main": new([256]string), "CB": new([256]string), "ED": new([256]string),
	"DD/FD": new([256]string), "DDCB/FDCB": new([256]string),
}

var ez80LineRe = regexp.MustCompile(`^(main|CB|ED|DD/FD|DDCB/FDCB)\s+([0-9A-F]{2})\s+(.*?)\s*\|`)

func init() {
	for _, l := range strings.Split(ez80emu.DecodeTable(), "\n") {
		if m := ez80LineRe.FindStringSubmatch(l); m != nil {
			op, _ := strconv.ParseUint(m[2], 16, 8)
			ez80Pages[m[1]][op] = m[3]
		}
	}
}

var ez80SwapIXIY = strings.NewReplacer("IX", "IY", "IY", "IX")

// DisasmEZ80 disassembles one eZ80 instruction at mem[0], located at pc.
// adl is the persistent memory mode. It returns the text (with the full
// suffix, e.g. "LD.LIL HL,$123456"), its size, and for JR/DJNZ/JP/CALL
// with an immediate target the target address (else -1).
func DisasmEZ80(mem []byte, pc uint32, adl bool) (text string, size int, target int) {
	at := func(i int) (byte, bool) {
		if i < len(mem) {
			return mem[i], true
		}
		return 0, false
	}
	db := func(n int) (string, int, int) {
		if n > len(mem) {
			n = len(mem)
		}
		if n < 1 {
			n = 1
		}
		parts := make([]string, n)
		for i := 0; i < n; i++ {
			parts[i] = fmt.Sprintf("$%02X", mem[i])
		}
		return "DB " + strings.Join(parts, ","), n, -1
	}
	if len(mem) == 0 {
		return "", 0, -1
	}
	i := 0
	sfx := ""
	il := adl
	if s, ok := map[byte]string{0x40: "SIS", 0x49: "LIS", 0x52: "SIL", 0x5B: "LIL"}[mem[0]]; ok {
		if b, ok := at(1); !ok || isEZ80Suffix(b) {
			return db(1) // a suffix with nothing (or another suffix) after it
		}
		sfx, il, i = s, mem[0] == 0x52 || mem[0] == 0x5B, 1
	}
	b, _ := at(i)
	var tmpl string
	idxCB := false
	switch b {
	case 0xCB:
		op, ok := at(i + 1)
		if !ok {
			return db(i + 1)
		}
		tmpl, i = ez80Pages["CB"][op], i+2
	case 0xED:
		op, ok := at(i + 1)
		if !ok {
			return db(i + 1)
		}
		tmpl, i = ez80Pages["ED"][op], i+2
	case 0xDD, 0xFD:
		n, ok := at(i + 1)
		if !ok {
			return db(i + 1)
		}
		if n == 0xCB {
			op, ok := at(i + 3)
			if !ok {
				return db(len(mem))
			}
			tmpl, idxCB = ez80Pages["DDCB/FDCB"][op], true
			if tmpl == "" {
				return db(i + 4) // DD CB d op with no eZ80 instruction (undocumented Z80 forms)
			}
		} else {
			tmpl = ez80Pages["DD/FD"][n]
		}
		if tmpl != "" && b == 0xFD {
			tmpl = ez80SwapIXIY.Replace(tmpl)
		}
		i += 2
	default:
		tmpl, i = ez80Pages["main"][b], i+1
	}
	if tmpl == "" {
		return db(i) // TRAP slot (or DD/FD before ED, which the core ignores)
	}
	mn, ops := tmpl, []string(nil)
	if k := strings.IndexByte(tmpl, ' '); k >= 0 {
		mn, ops = tmpl[:k], strings.Split(tmpl[k+1:], ",")
	}
	if sfx != "" {
		mn += "." + sfx
	}
	target = -1
	need := func(n int) bool { return i+n <= len(mem) }
	if idxCB {
		d := int8(mem[i])
		i += 2
		for k, o := range ops {
			if strings.Contains(o, "+d") {
				ops[k] = strings.Replace(o, "+d", dispText(d), 1)
			}
		}
		return mn + " " + strings.Join(ops, ","), i, -1
	}
	// Operand bytes follow in the order d, n, Mmn.
	for k, o := range ops {
		if strings.Contains(o, "+d") {
			if !need(1) {
				return db(len(mem))
			}
			ops[k] = strings.Replace(o, "+d", dispText(int8(mem[i])), 1)
			i++
		}
	}
	for k, o := range ops {
		if o == "n" || o == "(n)" {
			if !need(1) {
				return db(len(mem))
			}
			ops[k] = strings.Replace(o, "n", fmt.Sprintf("$%02X", mem[i]), 1)
			i++
		}
	}
	for k, o := range ops {
		if o == "Mmn" || o == "(Mmn)" {
			w := 2
			if il {
				w = 3
			}
			if !need(w) {
				return db(len(mem))
			}
			v := int(mem[i]) | int(mem[i+1])<<8
			digits := "$%04X"
			if w == 3 {
				v |= int(mem[i+2]) << 16
				digits = "$%06X"
			}
			ops[k] = strings.Replace(o, "Mmn", fmt.Sprintf(digits, v), 1)
			i += w
			if o == "Mmn" && (strings.HasPrefix(mn, "JP") || strings.HasPrefix(mn, "CALL")) {
				target = v
			}
		}
	}
	for k, o := range ops {
		if o == "d" { // JR / DJNZ
			if !need(1) {
				return db(len(mem))
			}
			t := int(pc) + i + 1 + int(int8(mem[i]))
			if adl {
				t &= 0xFFFFFF
			} else {
				t = int(pc)&0xFF0000 | t&0xFFFF
			}
			i++
			target = t
			if adl || t > 0xFFFF {
				ops[k] = fmt.Sprintf("$%06X", t)
			} else {
				ops[k] = fmt.Sprintf("$%04X", t)
			}
		}
	}
	if len(ops) == 0 {
		return mn, i, target
	}
	return mn + " " + strings.Join(ops, ","), i, target
}

func isEZ80Suffix(b byte) bool { return b == 0x40 || b == 0x49 || b == 0x52 || b == 0x5B }

func dispText(d int8) string {
	if d < 0 {
		return fmt.Sprintf("-%d", -int(d))
	}
	return fmt.Sprintf("+%d", d)
}
