package wcet

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/z80asm"
)

// analyzeAsm assembles hand-written source as mza does and bounds it in
// mza mode.
func analyzeAsm(t *testing.T, asm string) (*Report, *Program, []string) {
	t.Helper()
	r, err := z80asm.NewAssembler().AssembleString("    ORG 0x8000\n" + asm)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Errors) > 0 {
		t.Fatal(r.Errors)
	}
	p, warnings, err := BuildAsm(r, false)
	if err != nil {
		t.Fatal(err)
	}
	return Analyze(p, Facts{}, "z80"), p, warnings
}

func names(r *Report) []string {
	var out []string
	for _, f := range r.Functions {
		out = append(out, f.Name)
	}
	return out
}

func TestAsmEntries(t *testing.T) {
	asm := `
main:
    CALL called
    CALL .local
    RET
.local:
    NOP
    RET
; @func
marked_before:
    INC A
    RET
; a comment line between
; @func  (the directive may share the line with other words)
; ---
marked_far:
    DEC A
    RET
marked_on:   ; @func
    XOR A
    RET
called:
    LD A, 1
    RET
unreached:
    LD A, 2
    RET
    ; @func
    DB 0
data_marked: ; @func
    DB 1, 2
`
	r, _, warnings := analyzeAsm(t, asm)
	got := strings.Join(names(r), " ")
	want := "main main.local marked_before marked_far marked_on called"
	if got != want {
		t.Fatalf("entries %q, want %q", got, want)
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0], "does not mark a label") || !strings.Contains(warnings[1], "data_marked, which labels no instruction") {
		t.Fatalf("warnings %q", warnings)
	}
	expect(t, get(t, r, "main"), 17+17+17+14+10, 17+17+17+14+10, "")
	if f := get(t, r, "main"); f.Address != 0x8000 || f.Size != 7 {
		t.Fatalf("main address/size %+v", f)
	}
	if f := get(t, r, "main.local"); f.Size != 2 {
		t.Fatalf("local size %+v", f)
	}
}

func TestAsmSharedCodeAndTailCalls(t *testing.T) {
	asm := `
main:
    CALL fa
    CALL fb
    RET
fa:
    LD A, 1
    JR shared
fb:
    LD A, 2
shared:              ; not an entry: owned by fa and by fb
    ADD A, A
    RET
c:  ; @func
    INC A
    JP fa            ; tail call
d:  ; @func
    INC A            ; falls through into e: a tail call
e:  ; @func
    RET
`
	r, _, _ := analyzeAsm(t, asm)
	expect(t, get(t, r, "fa"), 7+12+4+10, 7+12+4+10, "")
	expect(t, get(t, r, "fb"), 7+4+10, 7+4+10, "")
	if a, b := get(t, r, "fa"), get(t, r, "fb"); a.Size != 2+2+1+1 || b.Size != 2+1+1 {
		t.Fatalf("sizes a=%d b=%d", a.Size, b.Size)
	}
	c := get(t, r, "c")
	expect(t, c, 4+10+33, 4+10+33, "")
	if len(c.WorstPath) != 1 || c.WorstPath[0].TailCall != "fa" || c.WorstPath[0].T != 33 {
		t.Fatalf("c worst path %+v", c.WorstPath)
	}
	expect(t, get(t, r, "d"), 4+10, 4+10, "")
}

func TestAsmStackRefusals(t *testing.T) {
	asm := `
sp_data:  ; @func  SP as a data pointer
    DI
    LD (.save+1), SP
    LD SP, HL
    LD B, 4
.l:
    POP DE
    DJNZ .l
.save:
    LD SP, 0
    EI
    RET
skip_data: ; @func  skips an inline byte after the CALL
    POP HL
    INC HL
    PUSH HL
    RET
push_ret: ; @func  PUSH addr / RET as a jump
    LD HL, skip_data
    PUSH HL
    RET
ex_ret:   ; @func  exchanges the return address
    EX (SP), HL
    RET
ex_own:   ; @func  exchanges a slot of its own: fine
    PUSH HL
    EX (SP), HL
    POP HL
    RET
unbalanced: ; @func
    PUSH BC
    RET
join:     ; @func  paths arrive with different depths
    OR A
    JR Z, .x
    PUSH HL
.x:
    POP HL
    RET
loop_push: ; @func  a loop that pushes on every iteration
    LD B, 3
.l:
    PUSH HL
    DJNZ .l
    RET
tail_unbalanced: ; @func
    PUSH HL
    JP ex_own
frame:    ; @func  DEC SP / INC SP frames are tracked
    DEC SP
    DEC SP
    INC SP
    INC SP
    RET
inc_ret:  ; @func
    INC SP
    INC SP
    RET
inline:   ; @func  data after the CALL: the analysis stops there
    LD A, 1
    CALL skip_data
    DB 0
    RET
user:     ; @func  calls a function that breaks discipline
    LD A, 1
    CALL push_ret
    RET
rec1:     ; @func  recursion through a function that breaks discipline
    LD A, 1
    CALL rec2
    RET
rec2:
    OR A
    JR Z, .b
    CALL rec1
    RET
.b:
    POP HL
    RET
`
	r, _, _ := analyzeAsm(t, asm)
	expect(t, get(t, r, "sp_data"), 0, -1, "stack pointer written at sp_data+5")
	expect(t, get(t, r, "skip_data"), 0, -1, "return address popped at skip_data")
	expect(t, get(t, r, "push_ret"), 0, -1, "return with unbalanced stack at push_ret+4 (2 bytes pushed)")
	expect(t, get(t, r, "ex_ret"), 0, -1, "return address exchanged at ex_ret")
	expect(t, get(t, r, "ex_own"), 11+19+10+10, 11+19+10+10, "")
	expect(t, get(t, r, "unbalanced"), 0, -1, "return with unbalanced stack at unbalanced+1")
	expect(t, get(t, r, "join"), 0, -1, "stack depth differs at .x")
	expect(t, get(t, r, "loop_push"), 0, -1, "stack depth differs at .l")
	expect(t, get(t, r, "tail_unbalanced"), 0, -1, "tail call with unbalanced stack at tail_unbalanced+1")
	expect(t, get(t, r, "frame"), 6*4+10, 6*4+10, "")
	expect(t, get(t, r, "inc_ret"), 0, -1, "return address popped at inc_ret")
	expect(t, get(t, r, "inline"), 7+17, -1, "call at inline+2 is the last instruction of the function")
	// The broken callee makes the caller unbounded with no minimum either:
	// the CALL is not known to return.
	expect(t, get(t, r, "user"), 0, -1, "call push_ret: no bound")
	expect(t, get(t, r, "rec1"), 0, -1, "recursion through [rec1 rec2]")
	expect(t, get(t, r, "rec2"), 0, -1, "return address popped at .b")
}

func TestAsmWaitForeverAndIndirect(t *testing.T) {
	asm := `
wait:  ; @func
    JR wait
spin:  ; @func
    LD A, 1
.s:
    JR .s
jump:  ; @func
    JP (HL)
`
	r, _, _ := analyzeAsm(t, asm)
	expect(t, get(t, r, "wait"), 0, -1, "no path returns")
	expect(t, get(t, r, "spin"), 0, -1, "loop at .s: trip count not proved")
	expect(t, get(t, r, "jump"), 4, -1, "indirect jump at jump")
}

func TestAsmPatchedCounter(t *testing.T) {
	asm := `
patched:  ; @func  the counter's immediate is patched: no proof
    LD (.c+1), A
.c:
    LD B, 5
.l:
    DJNZ .l
    RET
imm:      ; @func  patching an immediate that is not a counter is fine
    LD (.p+1), A
.p:
    LD C, 0
    RET
opcode:   ; @func  patching an opcode refuses
    LD (.o), A
.o:
    NOP
    RET
`
	r, _, _ := analyzeAsm(t, asm)
	expect(t, get(t, r, "patched"), 13+7+8+10, -1, "loop at .l: trip count not proved")
	expect(t, get(t, r, "imm"), 13+7+10, 13+7+10, "")
	expect(t, get(t, r, "opcode"), 0, -1, "opcode patched: opcode stores into the instruction at .o")
}

func TestAsmSavedCounter(t *testing.T) {
	cases := []struct {
		name, asm string
		min, max  int64 // max < 0: refused
	}{
		{"push pop around inner djnz", `
f:  ; @func
    LD B, 3
.o:
    PUSH BC
    LD B, 2
.i:
    DJNZ .i
    POP BC
    DJNZ .o
    RET
`, 7 + 2*(11+7+13+8+10+13) + (11 + 7 + 13 + 8 + 10 + 8) + 10, 7 + 2*(11+7+13+8+10+13) + (11 + 7 + 13 + 8 + 10 + 8) + 10},
		{"push pop around a call", `
f:  ; @func
    LD B, 2
.o:
    PUSH BC
    CALL g
    POP BC
    DJNZ .o
    RET
g:
    LD B, 9
    RET
`, 7 + (11 + 17 + 17 + 10 + 13) + (11 + 17 + 17 + 10 + 8) + 10, 7 + (11 + 17 + 17 + 10 + 13) + (11 + 17 + 17 + 10 + 8) + 10},
		{"dec c latch, saved in AF? no: in BC", `
f:  ; @func
    LD C, 2
.o:
    PUSH BC
    LD C, 7
    POP BC
    DEC C
    JR NZ, .o
    RET
`, 7 + (11 + 7 + 10 + 4 + 12) + (11 + 7 + 10 + 4 + 7) + 10, 7 + (11 + 7 + 10 + 4 + 12) + (11 + 7 + 10 + 4 + 7) + 10},
		{"popped into another pair", `
f:  ; @func
    LD B, 2
.o:
    PUSH BC
    LD B, 7
    POP DE
    DJNZ .o
    RET
`, -1, -1},
		{"popped from the wrong slot", `
f:  ; @func
    LD B, 2
.o:
    PUSH BC
    PUSH HL
    POP BC
    POP HL
    DJNZ .o
    RET
`, -1, -1},
		{"slot rewritten by EX (SP),HL", `
f:  ; @func
    LD B, 2
.o:
    PUSH BC
    EX (SP), HL
    POP BC
    DJNZ .o
    RET
`, -1, -1},
		{"pushed after the counter changed", `
f:  ; @func
    LD B, 2
.o:
    LD B, 9
    PUSH BC
    POP BC
    DJNZ .o
    RET
`, -1, -1},
		{"restored on one path only", `
f:  ; @func
    LD B, 2
.o:
    PUSH BC
    LD B, 7
    OR A
    JR Z, .z
    POP BC
    JR .n
.z:
    POP HL
.n:
    DJNZ .o
    RET
`, -1, -1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, _, _ := analyzeAsm(t, c.asm)
			f := get(t, r, "f")
			if c.max < 0 {
				expect(t, f, f.Min, -1, "trip count not proved")
				return
			}
			expect(t, f, c.min, c.max, "")
		})
	}
}

func TestAsmWorstPath(t *testing.T) {
	asm := `
f:  ; @func
    LD B, 4
.l:
    BIT 0, A
    JR Z, .s
    PUSH BC
    CALL fg
    POP BC
.s:
    RRCA
    DJNZ .l
    CALL fh
    RET
fg:
    NOP
    RET
fh:
    LD B, 2
.w:
    DJNZ .w
    RET
`
	r, _, _ := analyzeAsm(t, asm)
	f := get(t, r, "f")
	iter := int64(8 + 7 + 11 + 17 + 14 + 10 + 4 + 13)
	exit := int64(8 + 7 + 11 + 17 + 14 + 10 + 4 + 8)
	h := int64(7 + 13 + 8 + 10)
	want := 7 + 3*iter + exit + 17 + h + 10
	expect(t, f, f.Min, want, "")
	data, _ := json.Marshal(f.WorstPath)
	wantPath := `[{"loop":".l","repeats":3,"iter_max":84,"steps":[{"call":"fg","t":14}]},{"call":"fg","t":14},{"call":"fh","t":38}]`
	if string(data) != wantPath {
		t.Fatalf("worst path %s\nwant       %s", data, wantPath)
	}
	if f.SelfMax == nil || *f.SelfMax != want-4*14-h {
		t.Fatalf("self_max %v, want %d", f.SelfMax, want-4*14-h)
	}
}
