package nanz

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
)

// TestSlicesAttributeRewrites checks the rewritten function: name() -> bool,
// a cursor global starting at A, and callers typed with the bool result.
func TestSlicesAttributeRewrites(t *testing.T) {
	src := `global buf: [u8; 40]
fun early() -> bool { return work() }

@slices(5000)
fun work() {
  for i in 3..37 {
    var t: u8 = buf[i]
    buf[i] = t + 1
  }
}
fun main() {
  while !work() { }
  var done: bool = work()
}
`
	m, err := Parse(src, "s.nanz")
	if err != nil {
		t.Fatal(err)
	}
	var work *hir.Func
	for _, f := range m.Funcs {
		if f.Name == "work" {
			work = f
		}
	}
	if work == nil || work.RetTy != mir2.TyBool || work.Budget == nil || work.Budget.Limit != 5000 || work.Budget.Line != 4 {
		t.Fatalf("work: %+v", work)
	}
	sl := work.Budget.Slices
	if sl == nil || sl.Start != 3 || sl.End != 37 || sl.Trips != 34 || sl.K != 34 || sl.Cursor != "work__slice_cursor" {
		t.Fatalf("slices: %+v", sl)
	}
	var cursor *mir2.Global
	for i := range m.Globals {
		if m.Globals[i].Name == sl.Cursor {
			cursor = &m.Globals[i]
		}
	}
	if cursor == nil || cursor.Ty != mir2.TyU8 || len(cursor.Init) != 1 || cursor.Init[0] != 3 {
		t.Fatalf("cursor: %+v", cursor)
	}
	if err := hir.SetSliceK(work, 5); err != nil || sl.K != 5 {
		t.Fatalf("SetSliceK: %v %+v", err, sl)
	}
	if err := hir.SetSliceK(work, 35); err == nil {
		t.Fatal("K above trips accepted")
	}
	dump := m.Dump()
	for _, want := range []string{"fun @work() -> bool", "for __slice_step in 0:u8..5:u8", "return true:bool", "return false:bool", "call @work():bool"} {
		if !strings.Contains(dump, want) {
			t.Fatalf("dump lacks %q:\n%s", want, dump)
		}
	}
	if err := hir.Verify(m); err != nil {
		t.Fatal(err)
	}
	// A u16 loop gets a two-byte cursor.
	m, err = Parse("global big: [u8; 400]\n@slices(9000)\nfun w() { for i in 260..300 { big[i] = 1 } }\n", "s.nanz")
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range m.Globals {
		if g.Name == "w__slice_cursor" && (g.Ty != mir2.TyU16 || len(g.Init) != 2 || g.Init[0] != 4 || g.Init[1] != 1) {
			t.Fatalf("u16 cursor: %+v", g)
		}
	}
}

func TestSlicesAttributeRefusals(t *testing.T) {
	loop := func(body string) string {
		return "global buf: [u8; 40]\nglobal n: u8 = 4\n@slices(5000)\nfun f() {\n  for i in 0..30 {\n" + body + "\n  }\n}\n"
	}
	shape := "s.nanz:3: f: @slices needs a body that is exactly one `for i in A..B` loop"
	cases := []struct{ src, want string }{
		{"@slices(100) fun f(a: u8) { for i in 0..3 { } }\n", "s.nanz:1: f: @slices needs a function with no parameters and no result"},
		{"@slices(100) fun f() -> u8 { for i in 0..3 { } return 1 }\n", "s.nanz:1: f: @slices needs a function with no parameters and no result"},
		{"global buf: [u8; 40]\nglobal n: u8 = 4\n@slices(5000)\nfun f() {\n  var x: u8 = 0\n  for i in 0..3 { buf[i] = x }\n}\n", shape},
		{"global buf: [u8; 40]\nglobal n: u8 = 4\n@slices(5000)\nfun f() {\n  for i in 0..3 { buf[i] = 1 }\n  buf[0] = 2\n}\n", shape},
		{"global buf: [u8; 40]\nglobal n: u8 = 4\n@slices(5000)\nfun f() {\n  while n > 0 { n = n - 1 }\n}\n", shape},
		{"global buf: [u8; 40]\nglobal n: u8 = 4\n@slices(5000)\nfun f() {\n  for i in 0..n { buf[i] = 1 }\n}\n", "s.nanz:3: f: @slices needs constant loop bounds"},
		{"global buf: [u8; 40]\nglobal n: u8 = 4\n@slices(5000)\nfun f() {\n  for i in 7..7 { buf[i] = 1 }\n}\n", "s.nanz:3: f: @slices: loop 7..7 runs no iterations"},
		{loop("if buf[i] == 0 { break }"), "s.nanz:3: f: @slices: the loop body must not break out of the loop"},
		{loop("if buf[i] == 0 { continue }\nbuf[i] = 1"), "s.nanz:3: f: @slices: the loop body must not use continue"},
		{loop("if buf[i] == 0 { return }"), "s.nanz:3: f: @slices: the loop body must not return"},
		{loop("i = i + 1"), "s.nanz:3: f: @slices: the loop body assigns the loop variable i"},
		{loop("var a: [u8; 4]\na[0] = a[0] + buf[i]\nbuf[i] = a[0]"), "s.nanz:3: f: @slices: local a may carry a value from one iteration to the next; make it a global"},
		{"@slices(0) fun f() { for i in 0..3 { } }\n", "s.nanz:1: expected @slices(N) with N a positive integer number of T-states"},
		{"@slices(10) @budget(20) fun f() { for i in 0..3 { } }\n", "s.nanz:1: @slices must be the only attribute of the function"},
	}
	for _, tc := range cases {
		_, err := Parse(tc.src, "s.nanz")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q:\n got %v\nwant %q", tc.src, err, tc.want)
		}
	}
	// A break of a loop nested in the body is not a transfer out of the
	// sliced loop; locals with an initialiser are fresh every iteration.
	ok := loop("var j: u8 = 0\nwhile j < 3 {\n if buf[j] == 9 { break }\n j = j + 1\n}\nvar s: u8 = buf[i]\nbuf[i] = s + j")
	if _, err := Parse(ok, "s.nanz"); err != nil {
		t.Fatalf("nested break: %v", err)
	}
}
