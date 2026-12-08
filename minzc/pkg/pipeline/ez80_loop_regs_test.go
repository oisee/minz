package pipeline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/hir"
)

// loopRegsWalk is the gap-map example x1: a leaf loop whose state (pointer,
// i16 accumulator and step, fraction byte and its step, counter) nearly fills
// the register file. It is the shape the data-movement fixes below are
// measured on; main fills col and runs the walk once.
const loopRegsWalk = `global col: [i16; 128]
fun lower_walk(p0: ^i16, n: u8, y0: i16, sh: i16, yf0: u8, sl: u8) -> void {
    var p: ^i16 = p0
    var cnt: u8 = n
    var yh: i16 = y0
    var yl: u8 = yf0
    while cnt != 0 {
        if yh < p^ {
            p^ = yh
        }
        let t: u8 = yl + sl
        yh = yh + sh
        if t < yl {
            yh = yh + 1
        }
        yl = t
        p = p.bytes(2)
        cnt = cnt - 1
    }
}
global g_n: u8 = 100
global g_y: i16 = 200
global g_sh: i16 = -2
global g_sl: u8 = 77
fun main() -> void {
    var i: u8 = 0
    while i < 128 {
        col[i] = 150
        i = i + 1
    }
    lower_walk(&col[10], g_n, g_y, g_sh, 0, g_sl)
}
`

// loopRegsModel is lower_walk on the host.
func loopRegsModel() []int {
	col := make([]int, 128)
	for i := range col {
		col[i] = 150
	}
	yh, yl, sh, sl := 200, 0, -2, 77
	for k := 0; k < 100; k++ {
		if yh < col[10+k] {
			col[10+k] = yh
		}
		t := (yl + sl) & 255
		yh += sh
		if t < yl {
			yh++
		}
		yl = t
	}
	return col
}

func checkLoopRegsWalk(t *testing.T) string {
	t.Helper()
	_, asm, read := runEZ80Bare(t, "loop_regs.nanz", loopRegsWalk)
	want := loopRegsModel()
	for i, w := range want {
		if got := read("col", i); got != w {
			t.Fatalf("col[%d] = %d, want %d\n%s", i, got, w, asmFunctionBody(asm, "lower_walk"))
		}
	}
	return asmFunctionBody(asm, "lower_walk")
}

// A word comparison whose operands are pairs runs genCmp16's SBC HL,rr path,
// which saves every live register its body writes. With A holding the loop
// counter and no byte register free, genCmp used to save A on the stack as
// well (PUSH BC / PUSH AF ... POP BC / LD A,B / POP BC) although SBC HL,rr
// leaves A alone.
func TestEZ80WordCompareKeepsLiveA(t *testing.T) {
	body := checkLoopRegsWalk(t)
	if strings.Contains(body, "PUSH AF") {
		t.Fatalf("word compare still saves A:\n%s", body)
	}
}

// An i16 store through HL is LD (HL),lo / INC HL / LD (HL),hi / DEC HL,
// which leaves HL as it found it. saveWrittenScratch exempted that sequence
// only for u16 stores, so a live i16 pointer in HL was also saved around it.
func TestEZ80WordStoreRestoresHLItself(t *testing.T) {
	body := checkLoopRegsWalk(t)
	lines := strings.Split(body, "\n")
	prev := ""
	for _, l := range lines {
		s := strings.TrimSpace(strings.SplitN(l, ";", 2)[0])
		if s == "" || strings.HasSuffix(s, ":") {
			continue
		}
		if s == "LD (HL), E" && prev == "PUSH HL" {
			t.Fatalf("i16 store still saves HL:\n%s", body)
		}
		prev = s
	}
}

// p = p.bytes(2) is a ptr_add of a constant. It now advances the pointer in
// place with INC rr, as ptr_bump does, instead of LD BC,2 / ADD HL,BC.
func TestEZ80PointerSmallConstStepIsInc(t *testing.T) {
	body := checkLoopRegsWalk(t)
	if strings.Contains(body, "LD BC, 2") || !strings.Contains(body, "INC HL\n    INC HL") {
		t.Fatalf("p.bytes(2) not emitted as INC HL / INC HL:\n%s", body)
	}
}

// The constant of an in-place INC-form ptr_add is read from no home, so the
// dead-constant inventory must say so: otherwise the trial allocation gives
// it BC, which crowds the fraction byte t out of the last free register and
// into a static spill slot written and read on every iteration.
func TestEZ80PointerStepConstantHasNoHome(t *testing.T) {
	body := checkLoopRegsWalk(t)
	if strings.Contains(body, "_spill_") {
		t.Fatalf("lower_walk still spills:\n%s", body)
	}
}

// The dead-constant inventory drops the home of a ptr_add offset 1..3 when the
// allocation puts base and result in one pair, expecting INC rr. When the
// emitter's homes at that point differ (a relocated base), the generic form
// runs and must load the offset as an immediate: it read the dropped home
// instead (C corpus, Z80: chain_length and test_ld_word returned garbage).
func TestPtrAddDeadOffsetConstantLoadedOnZ80(t *testing.T) {
	for file, want := range map[string]int{"dowhile_break.c": 24, "fatfs_lowlevel.c": 33} {
		src, err := os.ReadFile(filepath.Join("..", "..", "..", "examples", "c89", file))
		if err != nil {
			t.Fatal(err)
		}
		h, err := c89.CompileWithOpts(string(src), file, c89.CompileOpts{NoLibc: true})
		if err != nil {
			t.Fatal(err)
		}
		for i := range h.Asserts {
			h.Asserts[i].Via = "z80"
		}
		h.AssertStats = &hir.AssertStats{}
		if _, err := CompileHIRSteps(h, DefaultOptions()); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if h.AssertStats.Executed != want || h.AssertStats.Passed != want {
			t.Fatalf("%s: assert stats %+v, want %d passed", file, *h.AssertStats, want)
		}
	}
}
