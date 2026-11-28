package nanz_test

import (
	"os"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/pipeline"
)

// Global, const and local-array-literal initializers used to keep only bare
// literals: `global w: u16 = 3 + 4` read 0, `[1, 2 + 1, 4]` became
// [1, 4, 0] and `global p: ^u16 = &G0` emitted `DW 0`. The fixture's values
// must now be exactly the run-time values of the same expressions (some
// asserts compare against a `let` of the same expression), on VM and Z80.
func TestStaticInitializerValuesVMZ80(t *testing.T) {
	const path = "testdata/global_init/values.nanz"
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, backend := range []string{"mir2", "z80"} {
		for _, size := range []bool{false, true} {
			h, err := nanz.Parse(string(src), path)
			if err != nil {
				t.Fatal(err)
			}
			if len(h.Asserts) != 33 {
				t.Fatalf("asserts: %d", len(h.Asserts))
			}
			for i := range h.Asserts {
				h.Asserts[i].Via = backend
			}
			o := pipeline.Options{ContractOpt: true, UseGrace: true, AssertMode: backend, OptSize: size}
			if _, err := pipeline.CompileHIRSteps(h, o); err != nil {
				t.Fatalf("%s size=%v: %v", backend, size, err)
			}
		}
	}
}

// An initializer that cannot be evaluated exactly at compile time is an
// error naming file:line:col, never silent zero data.
func TestStaticInitializerRejections(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{"global a: u8 = 1\nglobal b: u8 = a + 1\n", "x.nanz:2:16: global initializer: a is a mutable global"},
		{"fun f() -> u8 { return 1 }\nglobal b: u8 = f() + 1\n", "x.nanz:2:16: global initializer: not a constant expression"},
		{"global b: [u8; 2] = [1, 2, 3]\n", "x.nanz:1:28: global initializer: more than 2 elements"},
		{"global G: u16 = 0\nglobal b: u8 = &G\n", "x.nanz:2:16: global initializer: address of G needs a 16-bit slot"},
		{"global b: u16 = 1 << 8\n", "x.nanz:1:17: global initializer: shift count 8 is out of range"},
		{"global b: u8 = 1 / 0\n", "x.nanz:1:16: global initializer: cannot evaluate constant expression"},
		{"global b: u16 = [1, 2]\n", "x.nanz:1:17: global initializer: array initializer [...] for non-array type"},
		{"global b: [u8; 2] = 5\n", "x.nanz:1:21: global initializer: [2]u8 requires an array initializer"},
		{"const c: u8 = 2\nglobal d: u8 = 1\nconst e: u8 = c + d\n", "x.nanz:3:15: const initializer: d is a mutable global"},
		{"fun h(n: u8) -> u8 { let a: [u8; 2] = [n, 2]\n return a[0] }\n", "x.nanz:1:40: local array literal (static storage, elements must be constants): n is not a constant"},
	} {
		_, err := nanz.Parse(c.src, "x.nanz")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: got %v, want %q", c.src, err, c.want)
		}
	}
}
