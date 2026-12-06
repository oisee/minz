package pipeline

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/nanz"
)

// The back-edge shuffle of a DJNZ loop is hoisted above the DJNZ when that
// costs no more than the trampoline's JRS on every pass. With a constant
// counter the comparison uses all n passes, not just one, so a five-pass
// scan with a two-byte shuffle keeps a plain DJNZ to its body.
func TestDJNZHoistUsesConstantTrips(t *testing.T) {
	const source = `
global KEYTAB: [u8; 40] = [
    0, 90, 88, 67, 86, 65, 83, 68, 70, 71,
    81, 87, 69, 82, 84, 49, 50, 51, 52, 53,
    48, 57, 56, 55, 54, 80, 79, 73, 85, 89,
    13, 76, 75, 74, 72, 32, 0, 77, 78, 66
]
fun in_fe(@z80_a high: u8) -> u8 {
    asm z80 (in high) (ret A) (clob A, F) { IN A, (0xFE) }
}
fun scan() -> u8 {
    var addr: u8 = 0xFE
    var idx: u8 = 0
    var row: u8 = 0
    while row < 8 {
        let bits: u8 = in_fe(addr)
        var b: u8 = 0
        var mask: u8 = 1
        while b < 5 {
            if (bits & mask) == 0 {
                if KEYTAB[idx] != 0 {
                    return KEYTAB[idx]
                }
            }
            idx = idx + 1
            mask = mask << 1
            b = b + 1
        }
        addr = (addr << 1) | 1
        row = row + 1
    }
    return 0
}
`
	h, err := nanz.Parse(source, "scan.nanz")
	if err != nil {
		t.Fatal(err)
	}
	s, err := CompileHIRSteps(h, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.Assembly, "DJNZ .scan_count_body") {
		t.Fatalf("no plain DJNZ to the scan body:\n%s", s.Assembly)
	}
	if strings.Contains(s.Assembly, "scan_djnz_taken") {
		t.Fatalf("scan loop uses a DJNZ trampoline:\n%s", s.Assembly)
	}
}
