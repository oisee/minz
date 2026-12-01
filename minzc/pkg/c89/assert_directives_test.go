package c89

import (
	"strings"
	"testing"
)

func TestAssertTrailingCommentAndMalformed(t *testing.T) {
	for _, suffix := range []string{"", " via z80 // explanation", " via mir2 // explanation"} {
		m, err := Compile("unsigned char f(void) { return 42; }\n// assert f() == 42"+suffix, "test.c")
		if err != nil {
			t.Fatal(err)
		}
		if len(m.Asserts) != 1 || m.Asserts[0].Line != 2 || m.Asserts[0].Expected != 42 {
			t.Fatalf("asserts: %+v", m.Asserts)
		}
	}
	for _, directive := range []string{"// assert", "// assert f(nope) == 42", "// assert f() = 42", "// assert f() == 42 via typo", "// assert f() == 999999999999999999999"} {
		_, err := Compile("unsigned char f(void) { return 42; }\n"+directive, "test.c")
		if err == nil || !strings.Contains(err.Error(), "malformed") {
			t.Fatalf("%s: %v", directive, err)
		}
	}
}

// "ez80 = N" gives an assert a target-aware expectation: sizeof(ptr) is 2 on
// the Z80 and 3 under the eZ80 ADL pointer ABI (ADR 0054 §2). Every runner
// but the eZ80 ones keeps using Expected.
func TestAssertEZ80Override(t *testing.T) {
	three := int64(3)
	zero := int64(0)
	for _, tc := range []struct {
		directive string
		want      *int64
	}{
		{"// assert f() == 42", nil},
		{"// assert f() == 42 ez80 = 3", &three},
		{"// assert f() == 42 ez80 = 0x3", &three},
		{"// assert f() == 42 via mir2 ez80 = 3", &three},
		{"// assert f() == 42 ez80 = 0 // explanation", &zero},
	} {
		m, err := Compile("unsigned char f(void) { return 42; }\n"+tc.directive, "test.c")
		if err != nil {
			t.Fatalf("%s: %v", tc.directive, err)
		}
		a := m.Asserts[0]
		if a.Expected != 42 {
			t.Fatalf("%s: Expected %+v", tc.directive, a.Expected)
		}
		switch {
		case tc.want == nil && a.ExpectedEZ80 != nil:
			t.Fatalf("%s: ExpectedEZ80 %d, want none", tc.directive, *a.ExpectedEZ80)
		case tc.want != nil && (a.ExpectedEZ80 == nil || *a.ExpectedEZ80 != *tc.want):
			t.Fatalf("%s: ExpectedEZ80 %+v, want %d", tc.directive, a.ExpectedEZ80, *tc.want)
		}
	}
	// A malformed override must not parse as a plain assert.
	for _, directive := range []string{"// assert f() == 42 ez80 = typo", "// assert f() == 42 ez80"} {
		_, err := Compile("unsigned char f(void) { return 42; }\n"+directive, "test.c")
		if err == nil || !strings.Contains(err.Error(), "malformed") {
			t.Fatalf("%s: %v, want malformed", directive, err)
		}
	}
}
