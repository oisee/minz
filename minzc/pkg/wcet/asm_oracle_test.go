package wcet

import (
	"math/rand"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
)

// oracleAsm is hand-written assembly of the kinds mza users write. Pointer
// registers are set by the harness into the buffer at $C000-$DFFF.
const oracleAsm = `
fill256:            ; HL = buffer, A = value
    LD B, 0
.l:
    LD (HL), A
    INC HL
    DJNZ .l
    RET

fill32:
    LD B, 32
.l:
    LD (HL), A
    INC HL
    DJNZ .l
    RET

nested:             ; 8 x 16 with the outer counter saved on the stack
    LD B, 8
.o:
    PUSH BC
    LD B, 16
.i:
    LD (HL), A
    INC L
    DJNZ .i
    POP BC
    INC A
    DJNZ .o
    RET

rows:               ; 4 calls with the counter saved around each
    LD B, 4
.r:
    PUSH BC
    CALL fill32
    POP BC
    DJNZ .r
    RET

lookup:             ; A = table[A & 15]
    AND 15
    LD HL, table
    LD D, 0
    LD E, A
    ADD HL, DE
    LD A, (HL)
    RET

classify:           ; data-dependent branches
    CP 10
    JR C, .small
    ADD A, A
    RET
.small:
    SUB 3
    RET NC
    XOR A
    RET

both:               ; a function calling others
    CALL lookup
    CALL classify
    RET

bump:               ; tail call
    INC A
    JP classify

countdown:          ; DEC r / JR NZ counter
    LD C, 10
.l:
    ADD A, C
    DEC C
    JR NZ, .l
    RET

mul8:               ; A = C * E (low byte), data-dependent body
    XOR A
    LD B, 8
.l:
    SRL E
    JR NC, .s
    ADD A, C
.s:
    SLA C
    DJNZ .l
    RET

copy16:             ; (DE) <- (HL), 16 bytes
    LD B, 16
.l:
    LD A, (HL)
    LD (DE), A
    INC HL
    INC DE
    DJNZ .l
    RET

grid:               ; DJNZ outer around a DEC D inner loop
    LD B, 5
.o:
    LD D, 3
.i:
    INC A
    DEC D
    JR NZ, .i
    DJNZ .o
    RET

frame:              ; two bytes of locals with DEC SP / INC SP
    DEC SP
    DEC SP
    PUSH HL
    EX (SP), HL
    POP HL
    INC SP
    INC SP
    RET

patch_imm:          ; self-modifying immediate, timing unchanged
    LD (.p+1), A
.p:
    LD C, 0
    LD A, C
    RET

pick:               ; shared tail reached from two entries
    OR A
    JR Z, shared
    LD A, 1
    JR shared
pick2:
    LD A, 2
shared:
    ADD A, A
    RET

caller:
    CALL pick
    CALL pick2
    CALL rows
    RET

table:
    DB 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16
`

// unboundedAsm must be refused, each with its reason.
const unboundedAsm = `
sp_data:  ; @func  SP as a data pointer
    LD (.save+1), SP
    LD SP, HL
    LD B, 4
.l:
    POP DE
    DJNZ .l
.save:
    LD SP, 0
    RET
jump:     ; @func
    JP (HL)
pop_ret:  ; @func  return-address popping
    POP HL
    INC HL
    PUSH HL
    RET
forever:  ; @func
    JR forever
`

const (
	oracleReturn = 0xf100
	oracleSP     = 0xf000
)

// oracleTracker measures every call of a function of the report: from the
// callee's first instruction to the instruction after the RET that pops the
// return address its CALL pushed.
type oracleTracker struct {
	entries map[uint16]string
	frames  []oracleFrame
	calls   []MeasuredAsmCall
}

type oracleFrame struct {
	name  string
	start int
	sp    uint16
}

// MeasuredAsmCall is one measured call in the oracle.
type MeasuredAsmCall struct {
	Func string
	T    int
}

func (tr *oracleTracker) step(z *emulator.RemogattoZ80) {
	mem := z.Memory()
	pc, sp := z.GetPC(), z.GetSP()
	op := mem[pc]
	z.Step()
	npc, nsp := z.GetPC(), z.GetSP()
	if (op == 0xcd || op&0xc7 == 0xc4) && nsp == sp-2 && int(mem[nsp])|int(mem[uint16(nsp+1)])<<8 == int(pc)+3 {
		if name, ok := tr.entries[npc]; ok {
			tr.frames = append(tr.frames, oracleFrame{name, z.GetCycles(), nsp})
		}
	}
	for len(tr.frames) > 0 && nsp > tr.frames[len(tr.frames)-1].sp {
		f := tr.frames[len(tr.frames)-1]
		tr.frames = tr.frames[:len(tr.frames)-1]
		tr.calls = append(tr.calls, MeasuredAsmCall{f.name, z.GetCycles() - f.start})
	}
}

// TestAsmEmulatorOracle runs every function of hand-written assembly on the
// emulator (interrupts off) with random registers and memory and requires
// min <= measured <= max for every call of every function, nested calls
// included.
func TestAsmEmulatorOracle(t *testing.T) {
	// Without directives the entries are the program entry and the CALL
	// targets.
	r, _, _ := analyzeAsm(t, oracleAsm)
	if got, auto := strings.Join(names(r), " "), "fill256 fill32 rows lookup classify pick pick2"; got != auto {
		t.Fatalf("automatic entries %q, want %q", got, auto)
	}
	// Marking the others makes every routine a function.
	want := "fill256 fill32 nested rows lookup classify both bump countdown mul8 copy16 grid frame patch_imm pick pick2 caller"
	marked := oracleAsm
	for _, name := range strings.Fields(want) {
		marked = strings.Replace(marked, "\n"+name+":", "\n"+name+": ; @func", 1)
	}
	r, p, warnings := analyzeAsm(t, marked)
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	if got := strings.Join(names(r), " "); got != want {
		t.Fatalf("functions %q, want %q", got, want)
	}
	entries := map[uint16]string{}
	for _, f := range r.Functions {
		if !f.Bounded() {
			t.Errorf("%s: unbounded: %v", f.Name, f.Reasons)
		}
		entries[uint16(f.Address)] = f.Name
	}
	rng := rand.New(rand.NewSource(57))
	measured := map[string]int{}
	seen := map[string][2]int{}
	for _, f := range r.Functions {
		for run := 0; run < 200; run++ {
			z := emulator.NewRemogattoZ80()
			mem := z.Memory()
			for i := range mem {
				mem[i] = byte(rng.Intn(256))
			}
			copy(mem[:], p.Binary[:0xc000]) // code at $8000, the rest of the image is zero
			mem[oracleSP], mem[oracleSP+1] = oracleReturn&0xff, oracleReturn>>8
			z.SetRegisters(emulator.Registers{
				A: byte(rng.Intn(256)), F: byte(rng.Intn(256)),
				BC: uint16(rng.Intn(0x10000)),
				DE: uint16(0xd000 + rng.Intn(0x0e00)),
				HL: uint16(0xc000 + rng.Intn(0x0e00)),
				IX: uint16(rng.Intn(0x10000)), IY: uint16(rng.Intn(0x10000)),
				SP: oracleSP, PC: uint16(f.Address),
			})
			if run%2 == 1 { // small values reach the other arms
				setReg8(t, z, "A", byte(rng.Intn(16)))
			}
			tr := &oracleTracker{entries: entries}
			tr.frames = append(tr.frames, oracleFrame{f.Name, z.GetCycles(), oracleSP})
			for steps := 0; z.GetPC() != oracleReturn; steps++ {
				if steps > 1_000_000 {
					t.Fatalf("%s: no return", f.Name)
				}
				tr.step(z)
			}
			if len(tr.frames) != 0 || z.GetSP() != oracleSP+2 {
				t.Fatalf("%s: irregular return (frames %v, SP %04X)", f.Name, tr.frames, z.GetSP())
			}
			for _, c := range tr.calls {
				fc := get(t, r, c.Func)
				if int64(c.T) < fc.Min || fc.Max == nil || int64(c.T) > *fc.Max {
					t.Fatalf("%s: measured %d T outside [%d, %v] (run %d of %s)", c.Func, c.T, fc.Min, fc.Max, run, f.Name)
				}
				measured[c.Func]++
				s, ok := seen[c.Func]
				if !ok {
					s = [2]int{c.T, c.T}
				}
				seen[c.Func] = [2]int{min(s[0], c.T), max(s[1], c.T)}
			}
		}
	}
	for _, f := range r.Functions {
		if measured[f.Name] == 0 {
			t.Errorf("%s: never measured", f.Name)
		}
		t.Logf("%-10s bound %d..%d measured %v over %d calls", f.Name, f.Min, *f.Max, seen[f.Name], measured[f.Name])
	}
	// Exact loops are exact.
	for _, name := range []string{"fill256", "fill32", "nested", "rows", "countdown", "copy16", "grid", "frame", "patch_imm", "lookup"} {
		fc := get(t, r, name)
		if fc.Min != *fc.Max || seen[name] != [2]int{int(fc.Min), int(fc.Min)} {
			t.Errorf("%s: want exact %d..%d, measured %v", name, fc.Min, *fc.Max, seen[name])
		}
	}

	u, _, _ := analyzeAsm(t, unboundedAsm)
	expect(t, get(t, u, "sp_data"), 0, -1, "stack pointer written at sp_data+4")
	expect(t, get(t, u, "jump"), 4, -1, "indirect jump at jump")
	expect(t, get(t, u, "pop_ret"), 0, -1, "return address popped at pop_ret")
	expect(t, get(t, u, "forever"), 0, -1, "no path returns")
}
