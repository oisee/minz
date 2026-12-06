package wcet

import (
	"container/heap"
	"sort"
)

// graph is the control-flow graph of one function over instruction
// addresses. Edges to exitPC leave the function (return or tail call).
type graph struct {
	entry int
	nodes []int // address order
	edges map[int][]edge
	preds map[int][]int
	idom  map[int]int
}

func newGraph(entry int, nodes []int, edges map[int][]edge) *graph {
	g := &graph{entry: entry, nodes: nodes, edges: edges, preds: map[int][]int{}}
	for _, pc := range nodes {
		for _, e := range edges[pc] {
			if e.to >= 0 {
				g.preds[e.to] = append(g.preds[e.to], pc)
			}
		}
	}
	g.dominators()
	return g
}

// rpo returns the nodes in reverse postorder from the entry.
func (g *graph) rpo() []int {
	seen := map[int]bool{}
	var post []int
	var visit func(int)
	visit = func(pc int) {
		seen[pc] = true
		for _, e := range g.edges[pc] {
			if e.to >= 0 && !seen[e.to] {
				visit(e.to)
			}
		}
		post = append(post, pc)
	}
	visit(g.entry)
	for i, j := 0, len(post)-1; i < j; i, j = i+1, j-1 {
		post[i], post[j] = post[j], post[i]
	}
	return post
}

// dominators computes immediate dominators (Cooper, Harvey, Kennedy).
func (g *graph) dominators() {
	order := g.rpo()
	num := map[int]int{}
	for i, pc := range order {
		num[pc] = i
	}
	g.idom = map[int]int{g.entry: g.entry}
	intersect := func(a, b int) int {
		for a != b {
			for num[a] > num[b] {
				a = g.idom[a]
			}
			for num[b] > num[a] {
				b = g.idom[b]
			}
		}
		return a
	}
	for changed := true; changed; {
		changed = false
		for _, pc := range order[1:] {
			nd := -1
			for _, p := range g.preds[pc] {
				if _, ok := g.idom[p]; !ok {
					continue
				}
				if nd == -1 {
					nd = p
				} else {
					nd = intersect(p, nd)
				}
			}
			if nd != -1 && g.idom[pc] != nd {
				if old, ok := g.idom[pc]; !ok || old != nd {
					g.idom[pc] = nd
					changed = true
				}
			}
		}
	}
}

func (g *graph) dominates(a, b int) bool {
	for {
		if a == b {
			return true
		}
		up, ok := g.idom[b]
		if !ok || up == b {
			return false
		}
		b = up
	}
}

// reducible reports whether the graph without its back edges (edges to a
// dominator) is acyclic.
func (g *graph) reducible() bool {
	const (
		white = iota
		grey
		black
	)
	color := map[int]int{}
	ok := true
	var visit func(int)
	visit = func(pc int) {
		color[pc] = grey
		for _, e := range g.edges[pc] {
			if e.to < 0 || g.dominates(e.to, pc) {
				continue
			}
			switch color[e.to] {
			case grey:
				ok = false
			case white:
				visit(e.to)
			}
		}
		color[pc] = black
	}
	visit(g.entry)
	return ok
}

// loops returns the natural loops, one per header, innermost first.
func (g *graph) loops() []*loop {
	byHead := map[int]*loop{}
	for _, pc := range g.nodes {
		for _, e := range g.edges[pc] {
			if e.to < 0 || !g.dominates(e.to, pc) {
				continue
			}
			l := byHead[e.to]
			if l == nil {
				l = &loop{head: e.to, members: map[int]bool{e.to: true}}
				byHead[e.to] = l
			}
			stack := []int{pc}
			for len(stack) > 0 {
				x := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if l.members[x] {
					continue
				}
				l.members[x] = true
				stack = append(stack, g.preds[x]...)
			}
		}
	}
	out := make([]*loop, 0, len(byHead))
	for _, l := range byHead {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].members) != len(out[j].members) {
			return len(out[i].members) < len(out[j].members)
		}
		return out[i].head < out[j].head
	})
	return out
}

// walk returns the [min, max] path costs from start to every destination
// of a region: exitPC, backPC (an edge to head, when members is non-nil) and
// any address outside members. Loops other than the region's own are
// replaced by their summaries. skip removes proved-infeasible edges.
func (g *graph) walk(start, head int, members map[int]bool, byHead map[int]*loop, skip func(int, edge) bool) map[int]cost {
	memo := map[int]map[int]cost{}
	var rec func(int) map[int]cost
	rec = func(pc int) map[int]cost {
		if m, ok := memo[pc]; ok {
			return m
		}
		memo[pc] = map[int]cost{} // reducible graphs do not revisit; guard anyway
		var es []edge
		summary := false
		if l := byHead[pc]; l != nil && pc != head {
			summary = true
			for to, c := range l.exits {
				es = append(es, edge{to: to, c: c, callee: -1})
			}
			sort.Slice(es, func(i, j int) bool { return es[i].to < es[j].to })
		} else {
			es = g.edges[pc]
		}
		res := map[int]cost{}
		for _, e := range es {
			if !summary && skip != nil && skip(pc, e) {
				continue
			}
			var tails map[int]cost
			switch {
			case e.to == exitPC:
				tails = map[int]cost{exitPC: {}}
			case members != nil && e.to == head:
				tails = map[int]cost{backPC: {}}
			case members != nil && !members[e.to]:
				tails = map[int]cost{e.to: {}}
			default:
				tails = rec(e.to)
			}
			for d, c := range tails {
				sum := e.c.add(c)
				if old, ok := res[d]; ok {
					res[d] = old.join(sum)
				} else {
					res[d] = sum
				}
			}
		}
		memo[pc] = res
		return res
	}
	return rec(start)
}

// shortest is the minimum path cost from the entry to a return, or 0.
func (g *graph) shortest() int64 {
	dist := map[int]int64{g.entry: 0}
	q := &pq{{g.entry, 0}}
	best := int64(-1)
	for q.Len() > 0 {
		it := heap.Pop(q).(pqItem)
		if d, ok := dist[it.pc]; ok && d < it.d {
			continue
		}
		for _, e := range g.edges[it.pc] {
			if e.c.min == inf {
				continue
			}
			nd := sat(it.d, e.c.min)
			if e.to == exitPC {
				if best < 0 || nd < best {
					best = nd
				}
				continue
			}
			if d, ok := dist[e.to]; !ok || nd < d {
				dist[e.to] = nd
				heap.Push(q, pqItem{e.to, nd})
			}
		}
	}
	if best < 0 {
		return 0
	}
	return best
}

type pqItem struct {
	pc int
	d  int64
}
type pq []pqItem

func (q pq) Len() int            { return len(q) }
func (q pq) Less(i, j int) bool  { return q[i].d < q[j].d }
func (q pq) Swap(i, j int)       { q[i], q[j] = q[j], q[i] }
func (q *pq) Push(x interface{}) { *q = append(*q, x.(pqItem)) }
func (q *pq) Pop() interface{} {
	old := *q
	it := old[len(old)-1]
	*q = old[:len(old)-1]
	return it
}
