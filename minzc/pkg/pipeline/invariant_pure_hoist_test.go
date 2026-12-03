package pipeline

import (
	"strings"
	"testing"
)

// TestLoopInvariantMultiplyLeavesWaitLoop: in `while tick() < n * 4 {}` the
// bound n*4 is the same on every pass and n is not used otherwise, so it is
// computed once before the loop (HoistInvariantPure). It used to be
// recomputed, with saves around the call, on every pass.
func TestLoopInvariantMultiplyLeavesWaitLoop(t *testing.T) {
	const source = `global clock: u16 = 0

fun tick() -> u16 {
    clock = clock + 1
    return clock
}

fun hold(n: u16) -> u16 {
    while tick() < n * 4 {
    }
    return clock
}

fun hold_then_use(n: u16) -> u16 {
    clock = 0
    while tick() < n * 4 {
    }
    return clock + n
}

fun run() -> u16 {
    clock = 0
    return hold(10)
}

assert run() == 40
assert hold_then_use(3) == 15
`
	asm, stats := compileNanzAssembly(t, source, "invariant_hoist.nanz")
	if stats.Executed != 4 || stats.Passed != 4 {
		t.Fatalf("assert stats = %+v", stats)
	}
	loop := functionText(asm, "hold")
	head := strings.Index(loop, ".hold_loop_head")
	if head < 0 {
		t.Fatalf("no loop in hold:\n%s", loop)
	}
	if strings.Contains(loop[head:], "ADD HL, HL") || !strings.Contains(loop[:head], "ADD HL, HL") {
		t.Errorf("n*4 is not computed before the loop:\n%s", loop)
	}
}

// functionText returns the assembly of one function: from its label to the
// next top-level label.
func functionText(asm, name string) string {
	start := strings.Index(asm, "\n"+name+":\n")
	if start < 0 {
		return ""
	}
	rest := asm[start+1:]
	lines := strings.Split(rest, "\n")
	var out []string
	for k, l := range lines {
		if k > 0 && l != "" && l[0] != ' ' && l[0] != ';' && l[0] != '.' && strings.HasSuffix(l, ":") {
			break
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}
