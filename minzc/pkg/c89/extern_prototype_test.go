package c89_test

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/pipeline"
)

// A file-scope function declaration without a body (a prototype) used to be
// dropped entirely, so calls to it assembled to a CALL with no definition —
// e.g. the canvas_* VM hosts in the objc examples failed to assemble under
// the z80 asserts ("unknown instruction or invalid operands: CALL").
// Prototypes must be registered as extern functions, and a call's result type
// must follow the declared prototype (the parse falls back to the C89
// implicit-int rule for calls it does not link to their declaration).
const externPrototypeSrc = `
void canvas_host(int x, int color);

int caller(int v) {
    canvas_host(v, 3);
    return v * 2;
}

// assert caller(21) == 42 via z80
`

func TestExternPrototypeRegistered(t *testing.T) {
	hm, err := c89.Compile(externPrototypeSrc, "extern_proto.c")
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	var proto *hir.Func
	for _, f := range hm.Funcs {
		if f.Name == "canvas_host" {
			proto = f
			break
		}
	}
	if proto == nil {
		t.Fatal("prototype canvas_host was not registered as an extern function")
	}
	if !proto.IsExtern {
		t.Errorf("canvas_host: IsExtern = false")
	}
	if proto.RetTy != mir2.TyVoid {
		t.Errorf("canvas_host: RetTy = %v, want void", proto.RetTy)
	}
}

func TestExternPrototypeZ80Assert(t *testing.T) {
	hm, err := c89.Compile(externPrototypeSrc, "extern_proto.c")
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	opts := pipeline.DefaultOptions()
	opts.AssertMode = "none"
	steps, err := pipeline.CompileHIRSteps(hm, opts)
	if err != nil {
		t.Fatalf("compile steps: %v", err)
	}
	asm := steps.Assembly
	idx := strings.Index(asm, "canvas_host:")
	if idx < 0 {
		t.Fatalf("assembly missing canvas_host stub:\n%s", asm)
	}
	tail := asm[idx:]
	if !strings.Contains(tail[:min(len(tail), 120)], "RET") {
		t.Errorf("canvas_host stub must RET instead of falling through:\n%s", tail[:min(len(tail), 120)])
	}
	if err := pipeline.RunAssertsZ80(hm, steps.MIR2Module, steps.Allocation, steps.Assembly); err != nil {
		t.Errorf("z80: %v", err)
	}
}
