package frill

import (
	"testing"

	"github.com/minz/minzc/pkg/pipeline"
)

// The Z80 assert bootstrap used to load string-literal arguments as the raw
// placeholder value 0 instead of the interned string label, so the asserted
// function received a pointer to address 0. The mir2 runner resolves the same
// symbols via vm.ResolveSymbol, which is why only the z80 verdicts were wrong.
// Regression for the frill/expr_eval.frl and frill/stress_test.frl failures
// (`eval "5" == 5` got 0, `char_at 0 0 == 65` got 0).
const stringArgAssertSrc = `
let first_byte (s : u16) : u8 = peek s

assert first_byte "A" == 65
`

func TestZ80AssertResolvesStringArgs(t *testing.T) {
	hm, err := Compile(stringArgAssertSrc, "string_arg.frl")
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	opts := pipeline.DefaultOptions()
	opts.AssertMode = "none"
	steps, err := pipeline.CompileHIRSteps(hm, opts)
	if err != nil {
		t.Fatalf("compile steps: %v", err)
	}
	if err := pipeline.RunAssertsMIR2(hm, steps.MIR2Module); err != nil {
		t.Errorf("mir2: %v", err)
	}
	if err := pipeline.RunAssertsZ80(hm, steps.MIR2Module, steps.Allocation, steps.Assembly); err != nil {
		t.Errorf("z80: %v", err)
	}
}
