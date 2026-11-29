package disasm

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/z80asm"
)

func ez80Assemble(adl int, org int, src string) ([]byte, error) {
	r, err := z80asm.NewAssembler().AssembleString(fmt.Sprintf(".ASSUME ADL=%d\nORG $%X\n%s\n", adl, org, src))
	if err != nil {
		return nil, err
	}
	if len(r.Errors) > 0 {
		return nil, fmt.Errorf("%v", r.Errors)
	}
	return r.Binary, nil
}

// TestEZ80DisasmRoundTrip: every decode-table slot (IX and IY), ADL=0/1,
// every suffix spelling mza accepts for it: assemble -> DisasmEZ80 (size must
// be the whole instruction) -> reassemble the text -> same bytes.
func TestEZ80DisasmRoundTrip(t *testing.T) {
	const org = 0x1000
	cases := 0
	for _, page := range []string{"main", "CB", "ED", "DD/FD", "DDCB/FDCB"} {
		for op, tmpl := range ez80Pages[page] {
			if tmpl == "" {
				continue
			}
			texts := []string{tmpl}
			if strings.Contains(page, "DD") {
				texts = append(texts, ez80SwapIXIY.Replace(tmpl))
			}
			for _, text := range texts {
				mn, ops := text, []string(nil)
				if k := strings.IndexByte(text, ' '); k >= 0 {
					mn, ops = text[:k], strings.Split(text[k+1:], ",")
				}
				for _, adl := range []int{0, 1} {
					for _, sfx := range []string{"", ".S", ".L", ".IS", ".IL", ".SIS", ".LIS", ".SIL", ".LIL"} {
						var src []string
						for _, o := range ops {
							o = strings.Replace(o, "+d", "-7", 1)
							switch o {
							case "n", "(n)":
								o = strings.Replace(o, "n", "$A5", 1)
							case "Mmn", "(Mmn)":
								o = strings.Replace(o, "Mmn", "$2345", 1)
							case "d":
								o = "$-20"
							}
							src = append(src, o)
						}
						line := mn + sfx + " " + strings.Join(src, ",")
						bin, err := ez80Assemble(adl, org, line)
						if err != nil {
							continue // suffix not legal for this instruction (checked in pkg/z80asm)
						}
						got, size, _ := DisasmEZ80(append(bin, 0, 0, 0, 0), org, adl == 1)
						if size != len(bin) {
							t.Errorf("%s/%02X ADL%d %s: size %d, want %d (%q)", page, op, adl, line, size, len(bin), got)
							continue
						}
						again, err := ez80Assemble(adl, org, got)
						if err != nil || !bytes.Equal(again, bin) {
							t.Errorf("ADL%d %s -> % X -> %q -> % X %v", adl, line, bin, got, again, err)
						}
						cases++
					}
				}
			}
		}
	}
	t.Logf("%d instruction/mode/suffix cases round-tripped", cases)
	if cases < 7000 {
		t.Fatalf("only %d cases", cases)
	}
}

func TestEZ80DisasmIllegal(t *testing.T) {
	for _, tc := range []struct {
		mem  []byte
		want string
		size int
	}{
		{[]byte{0xCB, 0x30}, "DB $CB,$30", 2},
		{[]byte{0xED, 0x70}, "DB $ED,$70", 2},
		{[]byte{0x40, 0x40, 0x00}, "DB $40", 1},
		{[]byte{0xDD, 0xCB, 0x05, 0x00}, "DB $DD,$CB,$05,$00", 4},
	} {
		got, size, _ := DisasmEZ80(tc.mem, 0, true)
		if got != tc.want || size != tc.size {
			t.Errorf("% X: %q/%d, want %q/%d", tc.mem, got, size, tc.want, tc.size)
		}
	}
}
