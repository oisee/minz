package pipeline

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/nanz"
)

// An addressless @extern is provided by the host at runtime; product output
// keeps it an undefined label (label-audit reports it) and must not grow a
// silent stub. Only the assert sandbox may define it, so a forced-z80 assert
// that calls through the extern executes defined code instead of wandering
// through memory after the call. Regression for the examples/nanz/
// canvas_house.nanz and examples/objc/plasma.m z80 assert failures, without
// changing product output (compile_sweep regression found in review).
const assertSandboxStubSrc = `
@extern fun host_nop() -> u16

fun twice() -> u16 {
    return host_nop() * 2
}

assert twice() == 0 via z80
`

func TestAssertSandboxStubsUndefinedExtern(t *testing.T) {
	hm, err := nanz.Parse(assertSandboxStubSrc, "sandbox_stub.nanz")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	steps, err := CompileHIRSteps(hm, Options{AssertMode: "none"})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	// Product output: the extern stays a bare, undefined label.
	if strings.Count(steps.Assembly, "host_nop:") != 1 {
		t.Fatalf("product assembly must reference host_nop exactly once as a bare label:\n%s", steps.Assembly)
	}
	if tail := steps.Assembly[strings.Index(steps.Assembly, "host_nop:"):]; strings.Contains(tail[:min(len(tail), 120)], "RET") {
		t.Errorf("product assembly must not define a stub body for the extern:\n%s", tail[:min(len(tail), 120)])
	}
	// Sandbox execution: the assert passes against the appended stub.
	if err := RunAssertsZ80(hm, steps.MIR2Module, steps.Allocation, steps.Assembly); err != nil {
		t.Errorf("z80 sandbox assert: %v", err)
	}
}

// The eZ80 assert program gets the same accommodation: an addressless @extern
// keeps a bare label in the product body, so an assert that calls through it
// must not fall through the label into unrelated code until the cycle limit
// (examples/nanz/canvas_house.nanz sandbox, "no return after 400000000 cycles").
func TestEZ80AssertSandboxStubsUndefinedExtern(t *testing.T) {
	hm, err := nanz.Parse(assertSandboxStubSrc, "sandbox_stub.nanz")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	opt := DefaultOptions()
	opt.Backend = "ez80"
	opt.AssertMode = "none"
	steps, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	// Product output: the extern stays a bare, undefined label.
	if strings.Count(steps.EZ80Body(), "host_nop:") != 1 {
		t.Fatalf("product eZ80 body must reference host_nop exactly once as a bare label:\n%s", steps.EZ80Body())
	}
	if err := RunAssertsEZ80(hm, steps.MIR2Module, steps.Allocation, steps.EZ80Body()); err != nil {
		t.Errorf("eZ80 sandbox assert: %v", err)
	}
}

// A data label defined with its body on the same line ("tag: DS 2, 0") is an
// existing definition: appending a stub for it made the self-parser corpus
// programs fail to assemble ("label 'node_tag' already defined") once the eZ80
// assert path started running the stub pass.
func TestAssertSandboxStubsDataLabelWithSameLineBody(t *testing.T) {
	asm := "f:\n    XOR A\n    RET\n\ncount: DS 2, 0\n    DJNZ count\n"
	out := withAssertSandboxStubs(asm, map[string]*mir2.Func{})
	if out != asm {
		t.Fatalf("same-line data label must be left alone, got:\n%s", out)
	}
}

// "name EQU expr" (a function alias, e.g. examples/nanz/self_lanz_parser.nanz
// "node_tag EQU peek") defines the symbol: appending a stub label made the
// program fail to assemble with "label 'node_tag' already defined".
func TestAssertSandboxStubsEQUAliasNotStubbed(t *testing.T) {
	asm := "peek:\n    XOR A\n    RET\n\nnode_tag EQU peek\n    CALL node_tag\n"
	out := withAssertSandboxStubs(asm, map[string]*mir2.Func{})
	if out != asm {
		t.Fatalf("EQU alias must not gain a stub label, got:\n%s", out)
	}
}
