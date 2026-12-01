package nanz

import (
	"testing"
)

// "ez80 = N" gives an assert a target-aware expectation (hir.Assert.
// ExpectedEZ80): facts that differ under the eZ80 ADL 24-bit pointer ABI,
// such as sizeof(ptr) == 3 there and 2 on the Z80, or a pointer stored
// through a 16-bit cell truncating. Every runner but the eZ80 ones keeps
// using Expected.
func TestParseAssertEZ80Override(t *testing.T) {
	src := `
fun f() -> u8 { return 2 }
fun g() -> u8 { return 1 }
assert f() == 2 ez80 = 3
assert g() == 1 via mir2 ez80 = 0
`
	hm, err := Parse(src, "ez80_expect.nanz")
	if err != nil {
		t.Fatal(err)
	}
	if len(hm.Asserts) != 2 {
		t.Fatalf("asserts: %+v", hm.Asserts)
	}
	a := hm.Asserts[0]
	if a.Expected != 2 || a.ExpectedEZ80 == nil || *a.ExpectedEZ80 != 3 {
		t.Fatalf("first assert: expected %d, ez80 %+v", a.Expected, a.ExpectedEZ80)
	}
	b := hm.Asserts[1]
	if b.Via != "mir2" || b.Expected != 1 || b.ExpectedEZ80 == nil || *b.ExpectedEZ80 != 0 {
		t.Fatalf("second assert: via %q, expected %d, ez80 %+v", b.Via, b.Expected, b.ExpectedEZ80)
	}

	// Without the clause the override is nil and nothing changes.
	hm2, err := Parse("fun f() -> u8 { return 2 }\nassert f() == 2 via mir2\n", "plain.nanz")
	if err != nil {
		t.Fatal(err)
	}
	if hm2.Asserts[0].ExpectedEZ80 != nil {
		t.Fatalf("plain assert grew an override: %+v", hm2.Asserts[0])
	}

	// A truncated clause is an error, not a silently dropped assert.
	if _, err := Parse("fun f() -> u8 { return 2 }\nassert f() == 2 ez80\n", "bad.nanz"); err == nil {
		t.Fatal("ez80 without '=' must be a parse error")
	}
}
