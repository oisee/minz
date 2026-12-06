package wcet

// Worst path: the calls and loops on one path that realises a function's
// maximum, so that a report can say where the time goes. The path is
// recorded alongside the longest-path computation (cost.path) and never
// changes a bound.

// PathStep is one step of a function's worst path (FuncCost.WorstPath).
// Exactly one of Call, TailCall and Loop is set.
type PathStep struct {
	// Call names a function called with CALL or a taken CALL cc; T is its
	// maximum, without the CALL instruction itself (whose 17 T belong to the
	// caller).
	Call string `json:"call,omitempty"`
	// TailCall names a function entered by a jump or fall-through; T is its
	// maximum.
	TailCall string `json:"tail_call,omitempty"`
	// Loop is a loop's header label. Its worst iteration (IterMax T-states
	// from the header back to the header, whose own calls and inner loops are
	// listed in Steps) is charged Repeats times, once per back edge taken;
	// the path from the header to the loop's exit continues with the next
	// steps of the enclosing list.
	Loop    string     `json:"loop,omitempty"`
	Repeats int64      `json:"repeats,omitempty"`
	IterMax int64      `json:"iter_max,omitempty"`
	T       int64      `json:"t,omitempty"`
	Steps   []PathStep `json:"steps,omitempty"`
}

// trail is an immutable list of path steps.
type trail struct {
	step *PathStep // Steps unused; body holds a loop iteration's path
	body *trail
	next *trail
}

// concat returns a followed by b, sharing b.
func concat(a, b *trail) *trail {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return &trail{step: a.step, body: a.body, next: concat(a.next, b)}
}

func callTrail(name string, tail bool, t int64) *trail {
	s := &PathStep{Call: name, T: t}
	if tail {
		s = &PathStep{TailCall: name, T: t}
	}
	return &trail{step: s}
}

func loopTrail(label string, repeats, iterMax int64, body, next *trail) *trail {
	return &trail{step: &PathStep{Loop: label, Repeats: repeats, IterMax: iterMax}, body: body, next: next}
}

// steps renders a trail and returns the T-states it attributes to callees:
// each call's maximum, times the repeats of the loops around it.
func (t *trail) steps() ([]PathStep, int64) {
	out := []PathStep{}
	var callees int64
	for ; t != nil; t = t.next {
		s := *t.step
		if s.Loop != "" {
			body, c := t.body.steps()
			if len(body) > 0 {
				s.Steps = body
			}
			callees = sat(callees, times(s.Repeats, c))
		} else {
			callees = sat(callees, s.T)
		}
		out = append(out, s)
	}
	return out, callees
}
