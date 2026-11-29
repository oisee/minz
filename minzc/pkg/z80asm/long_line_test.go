package z80asm

import (
	"strings"
	"testing"
)

// R03: one data line longer than bufio.Scanner's default 64 KB token.
func TestAssembleVeryLongDataLine(t *testing.T) {
	vals := make([]string, 30000)
	for i := range vals {
		vals[i] = "200"
	}
	src := "    ORG $8000\ntab:\n    DB " + strings.Join(vals, ", ") + "\nend:\n    RET\n"
	res, err := NewAssembler().AssembleString(src)
	if err != nil || len(res.Errors) != 0 {
		t.Fatal(err, res.Errors)
	}
	if len(res.Binary) != 30001 || res.Binary[0] != 200 || res.Binary[29999] != 200 || res.Binary[30000] != 0xC9 {
		t.Fatalf("binary %d bytes", len(res.Binary))
	}
}
