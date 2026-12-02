package mir2

import "testing"

func TestDropRedundantZeroTest(t *testing.T) {
	const latch = "    INC HL\n    INC HL\n    DEC IYL\n"
	saved := "    LD B, C    ; preserve live accumulator before CMP\n    LD A, IYL\n    AND A\n" +
		"    ; restore live-out r12 from scratch\n    LD A, B\n    JRS NZ, .f_body\n    RET\n"
	cases := []struct {
		name, latch, text, want string
	}{
		{"save and restore keep the staged A", latch, saved, "    LD A, C\n    JRS NZ, .f_body\n    RET\n"},
		{"saved A", latch, "    LD B, A\n    LD A, IYL\n    OR A\n    LD A, B\n    JR Z, .f_exit\n", "    JR Z, .f_exit\n"},
		{"plain", "    DEC C\n    LD IXL, A\n", "    LD A, C\n    AND A\n    JRS NZ, .f_body\n", "    JRS NZ, .f_body\n"},
		{"inc dec form", "    DEC E\n    PUSH HL\n    POP IX\n", "    INC E\n    DEC E\n    RET Z\n", "    RET Z\n"},
		{"carry read", latch, "    LD A, IYL\n    AND A\n    JR NC, .f_body\n", ""},
		{"flags written after DEC", "    DEC IYL\n    ADD HL, BC\n", "    LD A, IYL\n    AND A\n    JR NZ, .f_body\n", ""},
		{"counter written after DEC", "    DEC C\n    LD BC, (HL)\n", "    LD A, C\n    AND A\n    JR NZ, .f_body\n", ""},
		{"pair step of the counter", "    DEC C\n    INC BC\n", "    LD A, C\n    AND A\n    JR NZ, .f_body\n", ""},
		{"label after DEC", "    DEC C\n.f_join:\n    LD A, B\n", "    LD A, C\n    AND A\n    JR NZ, .f_body\n", ""},
		{"other register stepped", "    DEC B\n", "    LD A, C\n    AND A\n    JR NZ, .f_body\n", ""},
		{"flags swapped", "    DEC C\n    EX AF, AF'\n", "    LD A, C\n    AND A\n    JR NZ, .f_body\n", ""},
		{"not a zero test", latch, "    LD A, IYL\n    CP 3\n    JR NZ, .f_body\n", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, n := dropRedundantZeroTest(c.latch, c.text, 1)
			if c.want == "" {
				if got != c.text || n != 1 {
					t.Fatalf("dropped: %q", got)
				}
				return
			}
			if got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}
