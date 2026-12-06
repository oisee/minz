package wcet

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/z80asm"
)

func checkSP(t *testing.T, asm string) *SPReport {
	t.Helper()
	r, err := z80asm.NewAssembler().AssembleString("    ORG 0x8000\n" + asm)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Errors) > 0 {
		t.Fatal(r.Errors)
	}
	p, _, err := BuildAsm(r, false)
	if err != nil {
		t.Fatal(err)
	}
	return CheckSPData(r, p, "t.a80", "z80")
}

// spKinds renders the findings as "kind/severity[/tolerated]" in report order.
func spKinds(r *SPReport) string {
	var out []string
	for _, f := range r.Findings {
		s := f.Kind + "/" + f.Severity
		if f.Tolerated {
			s += "/tolerated"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func spGaveUp(r *SPReport) string {
	var out []string
	for _, g := range r.Summary.GaveUp {
		out = append(out, g.Kind)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

const spTable = `
save: DW 0
table: DW 1, 2, 3, 4
buffer: DS 8
buffer_end:
`

func TestSPDataCheck(t *testing.T) {
	cases := []struct {
		name   string
		asm    string
		kinds  string // findings, "" for none
		gaveUp string
		check  func(t *testing.T, r *SPReport)
	}{
		{
			name: "classic window with interrupts on",
			asm: `
main:
    EI
    LD (save), SP
    LD SP, table
    POP HL
    POP DE
    LD SP, (save)
    RET
`,
			kinds: "interrupt-in-window/error",
			check: func(t *testing.T, r *SPReport) {
				f := r.Findings[0]
				if f.StackOps != "pops" || f.OpenedBy.Text != "LD SP, table" || f.OpenedHow != "save" || f.Start.Text != "POP HL" || f.End.Text != "LD SP, (save)" || len(f.Ranges) != 1 {
					t.Errorf("finding %+v", f)
				}
				if len(f.Interrupts) != 1 || !strings.HasPrefix(f.Interrupts[0], "EI at line 4") || len(f.Entries) != 1 || f.Entries[0] != "main" {
					t.Errorf("interrupts %q entries %q", f.Interrupts, f.Entries)
				}
				if !r.Failed(false) {
					t.Error("not failed")
				}
			},
		},
		{
			name: "window inside DI..EI",
			asm: `
main:
    DI
    LD (save), SP
    LD SP, table
    POP HL
    POP DE
    LD SP, (save)
    EI
    RET
`,
		},
		{
			name: "interrupt state unknown at entry",
			asm: `
main:
    LD (save), SP
    LD SP, table
    POP HL
    LD SP, (save)
    RET
`,
			kinds: "interrupt-in-window/warning",
			check: func(t *testing.T, r *SPReport) {
				if r.Failed(false) || !r.Failed(true) {
					t.Error("warning must fail only when strict")
				}
			},
		},
		{
			name: "EI one instruction too early",
			asm: `
main:
    DI
    LD (save), SP
    LD SP, table
    POP HL
    EI
    NOP
    LD SP, (save)
    RET
`,
			kinds: "ei-in-window/error",
			check: func(t *testing.T, r *SPReport) {
				f := r.Findings[0]
				// The interrupt can come after NOP, before the restore.
				if f.Start.Text != "LD SP, (save)" || f.End.Text != "LD SP, (save)" {
					t.Errorf("range %+v..%+v", f.Start, f.End)
				}
			},
		},
		{
			name: "EI directly before the restore",
			asm: `
main:
    DI
    LD (save), SP
    LD SP, table
    POP HL
    EI
    LD SP, (save)
    RET
`,
		},
		{
			name: "EI then RET while SP is data",
			asm: `
main:
    DI
    LD (save), SP
    LD SP, table
    POP HL
    EI
    RET
`,
			kinds: "ret-in-window/note",
		},
		{
			name: "self-modified restore",
			asm: `
main:
    DI
    LD (restore+1), SP
    LD SP, table
    POP HL
    POP DE
restore:
    LD SP, 0
    EI
    RET
`,
		},
		{
			name: "self-modified restore, interrupts on",
			asm: `
main:
    EI
    LD (restore+1), SP
    LD SP, table
    POP HL
restore:
    LD SP, 0
    RET
`,
			kinds: "interrupt-in-window/error",
		},
		{
			name: "restore missing on one branch",
			asm: `
main:
    DI
    LD (save), SP
    LD SP, table
    POP HL
    LD A, H
    OR A
    JR Z, skip
    LD SP, (save)
skip:
    EI
    NOP
    RET
`,
			kinds: "ei-in-window/error ret-in-window/note",
		},
		{
			name: "loop inside the window",
			asm: `
main:
    DI
    LD (save), SP
    LD SP, table
    LD B, 2
loop:
    POP HL
    LD (HL), A
    DJNZ loop
    LD SP, (save)
    EI
    RET
`,
		},
		{
			name: "loop inside the window, entry declared enabled",
			asm: `
main:  ; @sp entry ei
    LD (save), SP
    LD SP, table
    LD B, 2
loop:
    POP HL
    LD (HL), A
    DJNZ loop
    LD SP, (save)
    RET
`,
			kinds: "interrupt-in-window/error",
			check: func(t *testing.T, r *SPReport) {
				f := r.Findings[0]
				if len(f.Ranges) != 1 || f.Start.Text != "LD B, 2" || f.End.Text != "LD SP, (save)" {
					t.Errorf("finding %+v", f)
				}
				if !strings.Contains(f.Interrupts[0], "annotated") {
					t.Errorf("interrupts %q", f.Interrupts)
				}
			},
		},
		{
			name: "call to a routine that enables interrupts, before the window",
			asm: `
main:
    DI
    CALL enable
    LD (save), SP
    LD SP, table
    POP HL
    LD SP, (save)
    RET
enable:
    EI
    RET
`,
			kinds: "interrupt-in-window/error",
			check: func(t *testing.T, r *SPReport) {
				if got := r.Findings[0].Interrupts; len(got) != 1 || !strings.HasPrefix(got[0], "EI at line 12") {
					t.Errorf("interrupts %q", got)
				}
			},
		},
		{
			name: "call inside the window to a routine that enables interrupts",
			asm: `
main:
    DI
    LD (save), SP
    LD SP, table
    POP HL
    CALL enable
    POP DE
    LD SP, (save)
    RET
enable:
    EI
    RET
`,
			kinds: "call-in-window/warning interrupt-in-window/error",
		},
		{
			name: "routine called only with interrupts off",
			asm: `
main:
    DI
    CALL walk
    EI
    RET
walk:
    LD (save), SP
    LD SP, table
    POP HL
    LD SP, (save)
    RET
`,
			check: func(t *testing.T, r *SPReport) {
				found := false
				for _, e := range r.Summary.Entrypoints {
					if e.Name == "walk" {
						found = true
						if e.Interrupts != "off" || e.Source != "callers" {
							t.Errorf("walk entry %+v", e)
						}
					}
				}
				if !found {
					t.Error("walk not analysed")
				}
			},
		},
		{
			name: "entry declared disabled",
			asm: `
; @sp entry di
main:
    LD (save), SP
    LD SP, table
    POP HL
    LD SP, (save)
    RET
`,
		},
		{
			name: "tolerated window with a guard",
			asm: `
main:
    EI
    LD (save), SP
    LD SP, table  ; @sp tolerate guard=4 the handler switches to its own stack
    POP HL
    LD SP, (save)
    RET
`,
			kinds: "interrupt-in-window/error/tolerated",
			check: func(t *testing.T, r *SPReport) {
				f := r.Findings[0]
				if f.GuardBytes != 4 || f.TolerateReason != "the handler switches to its own stack" || r.Failed(true) || r.Summary.Tolerated != 1 {
					t.Errorf("finding %+v", f)
				}
			},
		},
		{
			name: "tolerated range",
			asm: `
main:
    EI
    ; @sp tolerate begin overwritten bytes are dead
    LD (save), SP
    LD SP, table
    POP HL
    LD SP, (save)
    ; @sp tolerate end
    RET
`,
			kinds: "interrupt-in-window/error/tolerated",
		},
		{
			name: "explicit range annotation",
			asm: `
main:
    EI
    LD HL, table
    LD SP, HL
    ; @sp data
    POP DE
    POP BC
    LD SP, 0xFF00
    ; @sp stack
    RET
`,
			kinds: "interrupt-in-window/error",
			check: func(t *testing.T, r *SPReport) {
				f := r.Findings[0]
				if f.OpenedHow != "annotation" || f.OpenedBy.Text != "POP DE" || f.End.Text != "LD SP, 0xFF00" {
					t.Errorf("finding %+v", f)
				}
			},
		},
		{
			name: "stack setup at program start",
			asm: `
main:
    DI
    LD SP, 0xFF00
    EI
    CALL work
    LD HL, 0xFE00
    LD SP, HL
    CALL work
    JR main
work:
    PUSH HL
    POP HL
    RET
`,
		},
		{
			name: "interrupt handler on its own stack",
			asm: `
main:
    EI
    RET
; @sp isr
isr:
    LD (isr_save), SP
    LD SP, isr_stack
    PUSH AF
    PUSH HL
    POP HL
    POP AF
    LD SP, (isr_save)
    EI
    RETI
isr_save: DW 0
    DS 16
isr_stack:
`,
		},
		{
			name: "stack frame through IX and HL",
			asm: `
main:
    EI
    PUSH IX
    LD IX, 0
    ADD IX, SP
    LD HL, -4
    ADD HL, SP
    LD SP, HL
    LD (IX-1), A
    LD SP, IX
    POP IX
    RET
`,
		},
		{
			name: "register save in IX, re-pointed several times",
			asm: `
main:
    EI
    LD IX, 0
    ADD IX, SP
    LD SP, table
    POP HL
    LD SP, buffer
    POP DE
    LD HL, buffer
    LD DE, 2
    ADD HL, DE
    LD SP, HL
    POP BC
    LD SP, IX
    RET
`,
			kinds: "interrupt-in-window/error",
			check: func(t *testing.T, r *SPReport) {
				f := r.Findings[0]
				if len(f.Ranges) != 1 || f.OpenedBy.Text != "LD SP, table" || f.End.Text != "LD SP, IX" {
					t.Errorf("finding %+v", f)
				}
			},
		},
		{
			name: "register save in HL via EX DE,HL",
			asm: `
main:
    DI
    LD HL, 0
    ADD HL, SP
    EX DE, HL
    LD SP, table
    POP BC
    EX DE, HL
    LD SP, HL
    EI
    RET
`,
		},
		{
			name: "register holding the save is clobbered",
			asm: `
main:
    DI
    LD HL, 0
    ADD HL, SP
    LD SP, table
    POP HL
    LD SP, HL
    EI
    NOP
    RET
`,
			kinds:  "ei-in-window/error ret-in-window/note",
			gaveUp: "save-register-clobbered",
		},
		{
			name: "push writes into a buffer",
			asm: `
main:
    EI
    LD (save), SP
    LD SP, buffer_end
    PUSH HL
    PUSH HL
    LD SP, (save)
    RET
`,
			kinds: "interrupt-in-window/error",
			check: func(t *testing.T, r *SPReport) {
				if r.Findings[0].StackOps != "pushes" {
					t.Errorf("stack ops %q", r.Findings[0].StackOps)
				}
			},
		},
		{
			name: "restore on a shared exit path",
			asm: `
pa:  ; @func
    DI
    LD (save), SP
    LD SP, table
    POP HL
    JP done
pb:  ; @func
    DI
    LD (save), SP
    LD SP, buffer
    PUSH HL
    JP done
done:
    LD SP, (save)
    EI
    RET
`,
		},
		{
			name: "shared exit enables too early",
			asm: `
pa:  ; @func
    DI
    LD (save), SP
    LD SP, table
    POP HL
    JP done
done:
    EI
    NOP
    LD SP, (save)
    RET
`,
			kinds: "ei-in-window/error",
		},
		{
			name: "save made by a called routine",
			asm: `
main:
    EI
    CALL keep
    LD SP, table
    POP HL
    LD SP, (save)
    RET
keep:
    LD (save), SP
    RET
`,
			kinds: "interrupt-in-window/error",
		},
		{
			name: "unknown indirect jump",
			asm: `
main:
    LD HL, main
    JP (HL)
`,
			gaveUp: "indirect-jump",
		},
		{
			name: "DI / HALT stops the path",
			asm: `
main:
    DI
    HALT
`,
		},
		{
			name: "HALT with interrupts enabled continues",
			asm: `
main:
    EI
    HALT
`,
			gaveUp: "leaves-code",
		},
		{
			name: "INC SP inside the window",
			asm: `
main:
    DI
    LD (save), SP
    LD SP, table
    INC SP
    POP HL
    LD SP, (save)
    EI
    RET
`,
			gaveUp: "sp-adjust-in-window",
		},
		{
			name: "malformed annotations",
			asm: `
main:   ; @sp entry maybe
    NOP ; @sp-data
    NOP ; @sp tolerate guard=1 too small
    NOP ; @sp tolerat x
    NOP ; @sp
    NOP ; @sp tolerate stray, no window here
    ; @sp tolerate end
    RET
; @sp data
`,
			kinds: "annotation/error annotation/error annotation/error annotation/error annotation/error annotation/error annotation/error annotation/error",
			check: func(t *testing.T, r *SPReport) {
				if !r.Failed(false) {
					t.Error("annotation errors must fail")
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := checkSP(t, tc.asm+spTable)
			if got := spKinds(r); got != tc.kinds {
				data, _ := json.MarshalIndent(r.Findings, "", " ")
				t.Fatalf("findings %q, want %q\n%s", got, tc.kinds, data)
			}
			if got := spGaveUp(r); got != tc.gaveUp {
				t.Fatalf("gave up %q, want %q (%+v)", got, tc.gaveUp, r.Summary.GaveUp)
			}
			if tc.check != nil {
				tc.check(t, r)
			}
		})
	}
}

// TestSPDataStable checks that the report does not depend on map order.
func TestSPDataStable(t *testing.T) {
	asm := `
first:  ; @func
    EI
    LD (save), SP
    LD SP, table
    POP HL
    CALL second
    LD SP, (save)
    RET
second:
    LD HL, second
    JP (HL)
` + spTable
	first, _ := json.Marshal(checkSP(t, asm))
	for i := 0; i < 20; i++ {
		again, _ := json.Marshal(checkSP(t, asm))
		if string(again) != string(first) {
			t.Fatalf("run %d differs:\n%s\n%s", i, first, again)
		}
	}
	if !strings.Contains(string(first), fmt.Sprintf(`"version":%d`, SPReportVersion)) {
		t.Fatal(string(first))
	}
}

// TestSPDataCostCorpus runs the check over the hand-written routines of the
// cost-report tests: the oracle routines keep a stack, the refused set has
// one SP-as-data routine (interrupt state unknown) and one computed jump.
func TestSPDataCostCorpus(t *testing.T) {
	r := checkSP(t, oracleAsm)
	if len(r.Findings) != 0 || len(r.Summary.GaveUp) != 0 || r.Summary.Windows != 0 {
		t.Fatalf("oracle routines: %s %+v", spKinds(r), r.Summary.GaveUp)
	}
	u := checkSP(t, unboundedAsm)
	if got := spKinds(u); got != "interrupt-in-window/warning" || u.Findings[0].Entries[0] != "sp_data" || spGaveUp(u) != "indirect-jump" {
		t.Fatalf("refused routines: %s, gave up %s", got, spGaveUp(u))
	}
}
