package c89_test

import (
	"os"
	"testing"

	c89 "github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/pipeline"
)

// C99 6.5.17: every left operand of a comma is evaluated, in order, for its
// side effects. The lowering used to keep only assignment left operands, so
// calls such as `while ((tick(), n--))` never ran. The fixture covers every
// expression position (statement, initializer, argument, if/while/do/for/
// switch condition, for init/step with continue, return, index, ternary arm,
// short-circuit operand, sizeof) and discarded-value statements.
func TestCommaOperatorLeftOperandEffectsVMZ80(t *testing.T) {
	const path = "testdata/comma_effects/comma.c"
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, backend := range []string{"mir2", "z80"} {
		for _, size := range []bool{false, true} {
			h, err := c89.Compile(string(src), path)
			if err != nil {
				t.Fatal(err)
			}
			if len(h.Asserts) != 32 {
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
