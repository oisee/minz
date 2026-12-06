package mir2

import "sort"

// DJNZConstantTrips returns, per DJNZ loop body label, the number of body
// executions when every entry into the loop passes the same constant
// counter. DJNZ decrements B and repeats while it is non-zero, so a counter
// N runs the body N times (256 for N = 0) and its back edge at most N-1
// times; an early exit only shortens that. The loop is the body block plus
// every block that reaches the DJNZ latch without passing the body; the
// latch must decrement the body's own counter parameter, and the only
// in-loop edge into the body must be the DJNZ back edge.
func DJNZConstantTrips(f *Func) map[string]int64 {
	out := map[string]int64{}
	consts := map[Reg]int64{}
	preds := map[string][]*Block{}
	for _, b := range f.Blocks {
		for _, in := range b.Insts {
			if in.Op == OpConst {
				consts[in.Dst] = in.Imm
			}
		}
		if b.Term == nil {
			continue
		}
		seen := map[string]bool{}
		for _, s := range b.Term.Successors() {
			if !seen[s] {
				seen[s] = true
				preds[s] = append(preds[s], b)
			}
		}
	}
	labels := make([]string, 0)
	latches := map[string][]*Block{}
	for _, b := range f.Blocks {
		if t, ok := b.Term.(*TermDJNZ); ok {
			if _, seen := latches[t.Body]; !seen {
				labels = append(labels, t.Body)
			}
			latches[t.Body] = append(latches[t.Body], b)
		}
	}
	sort.Strings(labels)
	for _, label := range labels {
		if len(latches[label]) != 1 {
			continue
		}
		latch := latches[label][0]
		t := latch.Term.(*TermDJNZ)
		body := f.BlockByLabel(label)
		if body == nil || len(body.Params) == 0 || body.Params[0].Dst != t.Counter || t.Exit == label {
			continue
		}
		members := map[string]bool{label: true}
		stack := []*Block{latch}
		for len(stack) > 0 {
			b := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if members[b.Label] {
				continue
			}
			members[b.Label] = true
			stack = append(stack, preds[b.Label]...)
		}
		trips, ok := int64(-1), true
		for _, p := range preds[label] {
			if p == latch {
				continue
			}
			if members[p.Label] {
				ok = false
				break
			}
			p.Term.ForEachEdge(func(target string, args []Reg, offset int) {
				if target != label {
					return
				}
				if offset != 0 || len(args) == 0 {
					ok = false
					return
				}
				v, known := consts[args[0]]
				if !known {
					ok = false
					return
				}
				n := v & 0xff
				if n == 0 {
					n = 256
				}
				if trips >= 0 && trips != n {
					ok = false
				}
				trips = n
			})
			if !ok {
				break
			}
		}
		if ok && trips > 0 {
			out[label] = trips
		}
	}
	return out
}
