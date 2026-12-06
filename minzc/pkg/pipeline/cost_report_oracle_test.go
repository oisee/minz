package pipeline

import (
	"fmt"
	"math/rand"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/wcet"
)

const costOracleSource = `global buf: [u8; 16]
global grid: [u8; 8]

fun sum8() -> u8 {
  var s: u8 = 0
  for i in 0..8 { s = s + buf[i] }
  return s
}
fun sum16() -> u16 {
  var s: u16 = 0
  for i in 0..12 { s = s + u16(buf[i]) }
  return s
}
fun clamp(x: u8, lo: u8, hi: u8) -> u8 {
  if x < lo { return lo }
  if x > hi { return hi }
  return x
}
fun abs_diff(a: u8, b: u8) -> u8 {
  if a > b { return a - b }
  return b - a
}
fun count_eq(x: u8) -> u8 {
  var n: u8 = 0
  for i in 0..16 { if buf[i] == x { n = n + 1 } }
  return n
}
fun any_step(x: u8) -> u8 {
  var k: u8 = 0
  for i in 0..10 {
    k = k + 3
    if k == x { return 1 }
  }
  return 0
}
fun nested() -> u16 {
  var s: u16 = 0
  for i in 0..4 { for j in 0..5 { s = s + u16(grid[j]) } }
  return s
}
fun mulsum(a: u8, b: u8) -> u8 { return a * b + clamp(a, 3, 200) }
fun caller(x: u8) -> u8 { return count_eq(x) + sum8() + clamp(x, 10, 20) }
fun deep(x: u8) -> u8 { return caller(x) + any_step(x) + abs_diff(x, 7) }
fun strl(p: ^u8) -> u16 {
  var n: u16 = 0
  while p^ != 0 {
    p = p + 1
    n = n + 1
  }
  return n
}
fun main() { }
`

const costOracleC = `unsigned char buf[16];
unsigned char grid[8];
unsigned char sum8(void){unsigned char s=0;unsigned char i;for(i=0;i<8;i++)s+=buf[i];return s;}
unsigned int wsum(void){unsigned int s=0;unsigned char i;for(i=0;i<12;i++)s+=buf[i];return s;}
unsigned char clampc(unsigned char x,unsigned char lo,unsigned char hi){if(x<lo)return lo;if(x>hi)return hi;return x;}
unsigned char maxof(void){unsigned char m=0;unsigned char i;for(i=0;i<16;i++){if(buf[i]>m)m=buf[i];}return m;}
unsigned char findc(unsigned char x){unsigned char i;for(i=0;i<16;i++){if(buf[i]==x)return i;}return 255;}
unsigned int strl(const unsigned char *p){unsigned int n=0;while(*p++)n++;return n;}
unsigned char twice(unsigned char x){return clampc(x,5,50)+sum8();}
unsigned char grid2(void){unsigned char s=0;unsigned char i,j;for(i=0;i<3;i++)for(j=0;j<8;j++)s+=grid[j]^i;return s;}
`

// costOracleArith uses the inline divide and multiply loops, whose trip
// counts the report proves from the image (counter loops).
const costOracleArith = `fun d8(a: u8, b: u8) -> u8 { return a / b }
fun m8(a: u8, b: u8) -> u8 { return a % b }
fun sd8(a: i8, b: i8) -> i8 { return a / b }
fun sm8(a: i8, b: i8) -> i8 { return a % b }
fun d16(a: u16, b: u16) -> u16 { return a / b }
fun m16(a: u16, b: u16) -> u16 { return a % b }
fun sd16(a: i16, b: i16) -> i16 { return a / b }
fun sm16(a: i16, b: i16) -> i16 { return a % b }
fun mul16(a: u16, b: u16) -> u16 { return a * b }
fun smul16(a: i16, b: i16) -> i16 { return a * b }
fun mulw(a: u16, b: u8) -> u16 { return a * (b as u16) }
fun mulbb(a: u8, b: u8) -> u16 { return (a as u16) * (b as u16) }
fun cdiv(a: u8) -> u8 { return a / 7 + a % 10 }
fun mix(a: u16, b: u8) -> u16 {
  var s: u16 = 0
  for i in 0..4 { s = s + a / (u16(b) + 1) }
  return s % 1000 + a * 3
}
fun step3(x: u16) -> u16 { return x + 3 }
fun pick(x: u16, y: u16) -> u16 {
  if x < y { return y - x }
  return x / 3
}
fun callloop(a: u16) -> u16 {
  var s: u16 = 0
  var i: u8 = 0
  while i < 3 {
    s = s + step3(a)
    i = i + 1
  }
  return s
}
fun callloop2(a: u16, b: u16) -> u16 {
  var s: u16 = 0
  var i: u16 = 0
  while i < 5 {
    s = s + pick(a, b + i)
    i = i + 1
  }
  return s
}
fun main() { }
`

const costOracleArithC = `unsigned char d8(unsigned char a,unsigned char b){return a/b;}
unsigned char m8(unsigned char a,unsigned char b){return a%b;}
signed char sd8(signed char a,signed char b){return a/b;}
unsigned int d16(unsigned int a,unsigned int b){return a/b;}
unsigned int m16(unsigned int a,unsigned int b){return a%b;}
int sd16(int a,int b){return a/b;}
int sm16(int a,int b){return a%b;}
unsigned int mul16(unsigned int a,unsigned int b){return a*b;}
int smul16(int a,int b){return a*b;}
unsigned int mulw(unsigned int a,unsigned char b){return a*b;}
`

// costOracleCase lists the functions that must come out bounded: each is
// loop-free or has loops with proved trip counts. strl must be unbounded.
type costOracleCase struct {
	lang    string
	source  string
	bounded []string
}

var costOracleCases = []costOracleCase{
	{"nanz", costOracleSource, []string{"sum8", "sum16", "clamp", "abs_diff", "count_eq", "any_step", "nested", "mulsum", "caller", "deep"}},
	{"c", costOracleC, []string{"sum8", "wsum", "clampc", "maxof", "twice", "grid2"}},
	{"nanz", costOracleArith, []string{"d8", "m8", "sd8", "sm8", "d16", "m16", "sd16", "sm16", "mul16", "smul16", "mulw", "mulbb", "cdiv", "mix", "callloop", "callloop2"}},
	{"c", costOracleArithC, []string{"d8", "m8", "sd8", "d16", "m16", "sd16", "sm16", "mul16", "smul16", "mulw"}},
}

var costHeaderParam = regexp.MustCompile(`(\w+): [^=,)]+ = (A|B|C|D|E|H|L|BC|DE|HL|IX|IY)\b`)

// TestCostReportEmulatorOracle compiles Nanz functions, runs every function
// on the Z80 emulator (no interrupts, uncontended) with many argument sets
// and random global data, measures the T-states from its first instruction
// to its RET, and requires min <= measured <= max for every bounded function
// (min <= measured for unbounded ones).
func TestCostReportEmulatorOracle(t *testing.T) {
	for i, tc := range costOracleCases {
		for _, mode := range []string{"default", "size"} {
			t.Run(fmt.Sprintf("%s%d/%s", tc.lang, i, mode), func(t *testing.T) { runCostOracle(t, tc, mode) })
		}
	}
}

func runCostOracle(t *testing.T, tc costOracleCase, mode string) {
	var h *hir.Module
	var err error
	if tc.lang == "c" {
		h, err = c89.CompileWithOpts(tc.source, "cost_oracle.c", c89.CompileOpts{NoLibc: true})
	} else {
		h, err = nanz.Parse(tc.source, "cost_oracle.nanz")
	}
	if err != nil {
		t.Fatal(err)
	}
	s, err := CompileHIRSteps(h, Options{ContractOpt: true, UseGrace: true, OptSize: mode == "size"})
	if err != nil {
		t.Fatal(err)
	}
	report, err := CostReport(s)
	if err != nil {
		t.Fatal(err)
	}
	assembled, err := newZ80Assembler(false).AssembleString("ORG 0x8000\n" + s.Assembly)
	if err != nil || len(assembled.Errors) > 0 {
		t.Fatal(err, assembled.Errors)
	}
	for _, name := range tc.bounded {
		f, ok := report.Function(name)
		if !ok || !f.Bounded() {
			t.Fatalf("%s: want bounded, got %+v\n%s", name, f, s.Assembly)
		}
	}
	if strl, ok := report.Function("strl"); ok && (strl.Bounded() || len(strl.Reasons) == 0 || !strings.Contains(strl.Reasons[0], "trip count not proved")) {
		t.Fatalf("strl: want unbounded loop, got %+v", strl)
	}
	global := func(name string) int {
		if pc, ok := assembled.Symbols[name]; ok {
			return pc
		}
		return assembled.Symbols["v_"+name]
	}
	bufAt, gridAt := global("buf"), global("grid")
	if (bufAt == 0 || gridAt == 0) && strings.Contains(tc.source, "buf") {
		t.Fatal("globals not found")
	}
	params := map[string][][2]string{}
	for _, line := range strings.Split(s.Assembly, "\n") {
		if !strings.HasPrefix(line, "; fun ") {
			continue
		}
		name, rest, _ := strings.Cut(strings.TrimPrefix(line, "; fun "), "(")
		sig, _, _ := strings.Cut(rest, ")")
		var ps [][2]string
		for _, m := range costHeaderParam.FindAllStringSubmatch(sig, -1) {
			ps = append(ps, [2]string{m[1], m[2]})
		}
		if strings.TrimSpace(sig) != "" && len(ps) != strings.Count(sig, ":") {
			t.Fatalf("%s: unsupported parameter locations %q", name, sig)
		}
		params[name] = ps
	}
	rng := rand.New(rand.NewSource(7))
	calls, boundedCalls := 0, 0
	for _, f := range report.Functions {
		if f.Name == "main" || strings.HasPrefix(f.Name, "__") {
			continue
		}
		entry := assembled.Symbols[f.Name]
		lo, hi := 1<<62, 0
		for run := 0; run < 200; run++ {
			z := emulator.NewRemogattoZ80()
			mem := z.Memory()
			copy(mem[0x8000:], assembled.Binary)
			for i := 0; i < 16 && bufAt != 0; i++ {
				mem[bufAt+i] = byte(rng.Intn(8))
				if run%3 == 0 {
					mem[bufAt+i] = byte(rng.Intn(256))
				}
			}
			for i := 0; i < 8 && gridAt != 0; i++ {
				mem[gridAt+i] = byte(rng.Intn(256))
			}
			n := rng.Intn(24)
			if run%10 == 0 {
				n = 0
			}
			for i := 0; i < n; i++ {
				mem[0xa000+i] = byte(1 + rng.Intn(255))
			}
			mem[0xa000+n] = 0
			mem[0xeffe], mem[0xefff] = 0x00, 0xf1
			r := emulator.Registers{A: byte(rng.Intn(256)), F: byte(rng.Intn(256)), BC: uint16(rng.Intn(65536)), DE: uint16(rng.Intn(65536)), HL: uint16(rng.Intn(65536)), IX: uint16(rng.Intn(65536)), IY: uint16(rng.Intn(65536)), PC: uint16(entry), SP: 0xeffe}
			z.SetRegisters(r)
			for _, p := range params[f.Name] {
				v := rng.Intn(256)
				wide := len(p[1]) == 2
				switch run % 5 {
				case 0:
					v = []int{0, 1, 3, 7, 10, 20, 0x7f, 0x80, 200, 255}[rng.Intn(10)]
				case 1:
					v = rng.Intn(32)
				case 2:
					if wide { // operand edges of the 16-bit divide and multiply
						v = []int{0, 1, 255, 256, 0x7fff, 0x8000, 0x8001, 0xfffe, 0xffff}[rng.Intn(9)]
					}
				case 3:
					if wide {
						v = rng.Intn(65536)
					}
				}
				if p[0] == "p" {
					v = 0xa000
				}
				r := z.GetRegisters()
				switch p[1] {
				case "BC":
					r.BC = uint16(v)
				case "DE":
					r.DE = uint16(v)
				case "HL":
					r.HL = uint16(v)
				case "IX":
					r.IX = uint16(v)
				case "IY":
					r.IY = uint16(v)
				default:
					z.SetRegisters(r)
					if err := z.SetRegister8(p[1], byte(v)); err != nil {
						t.Fatal(err)
					}
					continue
				}
				z.SetRegisters(r)
			}
			start := z.GetCycles()
			for steps := 0; z.GetPC() != 0xf100; steps++ {
				if steps > 200000 {
					t.Fatalf("%s: no return", f.Name)
				}
				z.Step()
			}
			got := z.GetCycles() - start
			lo, hi = min(lo, got), max(hi, got)
			calls++
			if f.Bounded() {
				boundedCalls++
			}
			if int64(got) < f.Min || f.Max != nil && int64(got) > *f.Max {
				t.Fatalf("%s: measured %d T outside [%d, %s]\n%s", f.Name, got, f.Min, maxText(f), s.Assembly)
			}
		}
		t.Logf("%-9s model [%d, %s] observed [%d, %d] %v", f.Name, f.Min, maxText(f), lo, hi, f.Reasons)
	}
	t.Logf("%s/%s: %d calls, %d of bounded functions, all within bounds", tc.lang, mode, calls, boundedCalls)
}

func maxText(f wcet.FuncCost) string {
	if f.Max == nil {
		return "?"
	}
	return strconv.FormatInt(*f.Max, 10)
}

// TestCostReportRefusesEZ80 checks that eZ80 products are refused plainly
// rather than costed with Z80 timings, and that the report leaves the
// assembly untouched.
func TestCostReportRefusesEZ80(t *testing.T) {
	src := "fun add(a: u8, b: u8) -> u8 { return a + b }\nfun main() { }\n"
	h, err := nanz.Parse(src, "ez80.nanz")
	if err != nil {
		t.Fatal(err)
	}
	s, err := CompileHIRSteps(h, Options{Backend: "ez80", AssertMode: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CostReport(s); err == nil || !strings.Contains(err.Error(), "not supported yet") {
		t.Fatalf("ez80: want refusal, got %v", err)
	}
	h, err = nanz.Parse(src, "z80.nanz")
	if err != nil {
		t.Fatal(err)
	}
	s, err = CompileHIRSteps(h, Options{ContractOpt: true, UseGrace: true})
	if err != nil {
		t.Fatal(err)
	}
	before := s.Assembly
	r, err := CostReport(s)
	if err != nil {
		t.Fatal(err)
	}
	if s.Assembly != before || r.Version != 1 || r.Target != "z80" || r.Model != "cpu-uncontended" {
		t.Fatalf("report %+v", r)
	}
	add, ok := r.Function("add")
	if !ok || !add.Bounded() {
		t.Fatalf("add: %+v", add)
	}
	annotated := wcet.Annotate(s.Assembly, r)
	if !strings.Contains(annotated, "\n"+add.Comment()+"\n") || strings.Count(annotated, "\n")-strings.Count(s.Assembly, "\n") != len(r.Functions) {
		t.Fatalf("annotation:\n%s", annotated)
	}
}
