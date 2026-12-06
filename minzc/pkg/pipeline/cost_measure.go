package pipeline

import (
	"fmt"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/wcet"
)

// MeasuredCall is one executed call of a function of the image: the
// T-states from the callee's first instruction up to and including the RET
// that pops the return address its CALL pushed. This is the span the cost
// report bounds (docs/Cost_Report.md); the CALL itself is not included.
type MeasuredCall struct {
	Func string
	T    int64
	// Irregular is set when the frame did not end with a RET (the return
	// address was popped or SP was reloaded); T is then not comparable.
	Irregular bool
}

// MeasureCalls runs fn(args) once on the product assembly s.Assembly, the
// text the cost report analyses, called exactly as a Z80 assertion calls it
// (same bootstrap, same argument locations), with interrupts disabled, and
// returns every call made with CALL or CALL cc to a function the report
// names, including the outer call, innermost first. Calls entered by a jump
// or fall-through (tail calls) are measured only as part of their caller.
func MeasureCalls(s Steps, report *wcet.Report, fn string, args []int64, maxSteps int) ([]MeasuredCall, error) {
	if s.MIR2Module == nil || s.Assembly == "" {
		return nil, fmt.Errorf("measure: no Z80 product")
	}
	var mf *mir2.Func
	for _, f := range s.MIR2Module.Funcs {
		if f.Name == fn {
			mf = f
		}
	}
	if mf == nil {
		return nil, fmt.Errorf("measure: function %q not found in MIR2", fn)
	}
	z := newTargetEmulator(s.target())
	boot := buildAssertBootstrap(assertLoadAddr, hir.Assert{FuncName: fn, Args: args}, mf, s.Allocation)
	res, err := assemblerFor(z).AssembleString(boot + "\n" + s.Assembly)
	if err != nil {
		return nil, fmt.Errorf("measure: assemble: %w", err)
	}
	if len(res.Errors) > 0 {
		return nil, fmt.Errorf("measure: assemble: %v", res.Errors[0])
	}
	entries := map[uint16]string{}
	for _, f := range report.Functions {
		if pc, ok := res.Symbols[f.Name]; ok {
			entries[uint16(pc)] = f.Name
		}
	}
	if err := z.LoadMemory(assertLoadAddr, res.Binary); err != nil {
		return nil, fmt.Errorf("measure: load: %w", err)
	}
	z.SetPC(assertLoadAddr)
	tr := NewCallTracker(entries)
	for steps := 0; !z.IsHalted(); steps++ {
		if steps > maxSteps {
			return tr.Calls, fmt.Errorf("measure: %s did not return within %d instructions", fn, maxSteps)
		}
		tr.Step(z)
	}
	if name := tr.Open(); name != "" {
		return tr.Calls, fmt.Errorf("measure: halted inside %s", name)
	}
	return tr.Calls, nil
}

// CallTracker measures calls while its user steps the emulator: a frame
// opens when a CALL or taken CALL cc lands on one of the entries (at the
// callee's first instruction) and closes when SP rises above the pushed
// return address, normally at the callee's RET.
type CallTracker struct {
	entries map[uint16]string
	stack   []trackedFrame
	// Calls holds the closed frames, innermost first.
	Calls []MeasuredCall
}

type trackedFrame struct {
	name  string
	start int
	sp    uint16
}

// NewCallTracker tracks calls to the given entry addresses.
func NewCallTracker(entries map[uint16]string) *CallTracker {
	return &CallTracker{entries: entries}
}

// Enter opens a frame for a call the tracker did not see, such as an entry
// reached with a synthetic return address: sp is SP at the callee's first
// instruction (pointing at the return address), start the cycle count then.
func (t *CallTracker) Enter(name string, start int, sp uint16) {
	t.stack = append(t.stack, trackedFrame{name, start, sp})
}

// Open returns the innermost frame still open, or "".
func (t *CallTracker) Open() string {
	if len(t.stack) == 0 {
		return ""
	}
	return t.stack[len(t.stack)-1].name
}

// Step executes one instruction and updates the frames.
func (t *CallTracker) Step(z *emulator.RemogattoZ80) {
	mem := z.Memory()
	pc, sp := z.GetPC(), z.GetSP()
	op := mem[pc]
	z.Step()
	npc, nsp := z.GetPC(), z.GetSP()
	if isCallOpcode(op) && nsp == sp-2 && int(mem[nsp])|int(mem[uint16(nsp+1)])<<8 == int(pc)+3 {
		if name, ok := t.entries[npc]; ok {
			t.stack = append(t.stack, trackedFrame{name, z.GetCycles(), nsp})
		}
	}
	for len(t.stack) > 0 && nsp > t.stack[len(t.stack)-1].sp {
		f := t.stack[len(t.stack)-1]
		t.stack = t.stack[:len(t.stack)-1]
		t.Calls = append(t.Calls, MeasuredCall{Func: f.name, T: int64(z.GetCycles() - f.start), Irregular: !isReturnAt(mem, pc, op)})
	}
}

func isCallOpcode(op byte) bool {
	return op == 0xCD || op&0xC7 == 0xC4
}

// isReturnAt reports whether the instruction at pc (first byte op) is RET,
// RET cc, RETN or RETI.
func isReturnAt(mem []byte, pc uint16, op byte) bool {
	if op == 0xC9 || op&0xC7 == 0xC0 {
		return true
	}
	if op == 0xED {
		next := mem[uint16(pc+1)]
		return next&0xC7 == 0x45
	}
	return false
}
