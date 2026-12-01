package frill

import (
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/pipeline"
)

// parseLoopBody used to break on any statement it did not recognise, so a
// loop body starting with "let x = ... in" ended the body early; the matching
// "end" then fell out of sync and the leftover "end 0" tokens were silently
// parsed as a call to an unknown "end" function, emitting JP end (undefined
// label). Regression for the frill/graphics.frl z80 assert failure.
const nestedLoopLetSrc = `
let count_loops (dummy : u8) : u8 =
  let y = 0 in
  while y < 3 do
    let x = 0 in
    while x < 2 do
      do x <- x + 1
    end
    do y <- y + 1
  end
  y

assert count_loops 0 == 3
`

func TestNestedWhileBodyWithLet(t *testing.T) {
	hm, err := Compile(nestedLoopLetSrc, "nested_loop_let.frl")
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	for _, f := range hm.Funcs {
		walkBodyExprs(f.Body, func(e hir.Expr) {
			if call, ok := e.(*hir.CallExpr); ok && call.Fn == "end" {
				t.Errorf("function %s: leftover misparse produced a call to %q", f.Name, call.Fn)
			}
		})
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
