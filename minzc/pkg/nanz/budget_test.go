package nanz

import (
	"strings"
	"testing"
)

func TestBudgetAttributeParses(t *testing.T) {
	m, err := Parse("global g: u8 = 0\n\n@budget(1200)\nfun f() -> u8 { return g }\nfun h() -> u8 { return f() }\n", "b.nanz")
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, f := range m.Funcs {
		switch f.Name {
		case "f":
			found = true
			if f.Budget == nil || f.Budget.Limit != 1200 || f.Budget.Line != 3 || f.Budget.File != "b.nanz" || f.Budget.Pos() != "b.nanz:3" {
				t.Fatalf("budget: %+v", f.Budget)
			}
		default:
			if f.Budget != nil {
				t.Fatalf("%s: unexpected budget", f.Name)
			}
		}
	}
	if !found {
		t.Fatal("f not parsed")
	}
	if _, err := Parse("@budget(0x40)\nfun f() { }\n", "b.nanz"); err != nil {
		t.Fatalf("hex budget: %v", err)
	}
}

func TestBudgetAttributeRefusals(t *testing.T) {
	cases := []struct{ src, want string }{
		{"@budget fun f() { }\n", "b.nanz:1: expected @budget(N) with N a positive integer number of T-states"},
		{"@budget(0)\nfun f() { }\n", "b.nanz:1: expected @budget(N) with N a positive integer number of T-states"},
		{"@budget(n)\nfun f() { }\n", "b.nanz:1: expected @budget(N) with N a positive integer number of T-states"},
		{"@budget(10\nfun f() { }\n", "b.nanz:1: expected @budget(N) with N a positive integer number of T-states"},
		{"\n@budget(10)\nglobal g: u8\n", "b.nanz:2: @budget must be followed by a function declaration (fun ...)"},
		{"@budget(10) @budget(20)\nfun f() { }\n", "b.nanz:1: @budget must be the only attribute of the function"},
		{"@budget(10) @extern fun f() -> u8\n", "b.nanz:1: @budget must be the only attribute of the function"},
		{"@budget(10)\nfun f() -> u8\n", "b.nanz:1: @budget needs a function with a body"},
	}
	for _, tc := range cases {
		_, err := Parse(tc.src, "b.nanz")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got %v, want %q", tc.src, err, tc.want)
		}
	}
}
