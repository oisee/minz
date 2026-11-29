//go:build ignore

// ez80_asserts measures what `mz -b ez80` produces today: for each source it
// compiles with the same options the mz CLI uses for `-b ez80`, assembles the
// result for the Agon target, and runs every `assert f(args) == v` in
// fab-agon-emulator through scripts/agon/run.sh.
//
// Build from minzc/ (like research/c89-benchmark/measure.go):
//
//	cd minzc && go build -o OUT/ez80_asserts ../scripts/agon/ez80_asserts.go
//	OUT/ez80_asserts [-run ../scripts/agon/run.sh] [-keep DIR] FILE...
//
// One JSON object per source file goes to stdout.
//
// Harness: the compiled assembly is kept intact except for its leading
// `.ASSUME ADL=1` / `ORG $040045` lines; a driver is placed in front of it. The
// driver copies the program image to a save area once, and before each
// top-level assert (and before the first assert of each sandbox) copies it back,
// so every top-level assert sees fresh globals as on the Z80 assert path. Per
// assert it sets SP, loads the arguments exactly where the Z80 assert bootstrap
// does (allocation location; spill slots by byte), CALLs the function, stores
// A/HL/DE/BC/HL'/DE'/BC'/IX/IY (24-bit stores) and prints them as hex on debug
// port 0x30. The verdict is computed here from the low 16 bits of each pair,
// i.e. with the Z80 reading of the same registers (the code is Z80 code). A
// crash or hang loses the remaining asserts of that image; they are retried in
// a fresh image that starts after the assert that crashed.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/asmutil"
	"github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/pipeline"
)

const (
	saveArea  = 0x090000 // copy of the program image (image must stay below this)
	stackTop  = 0x0AFF00 // SP for every assert
	maxImages = 64       // bound on crash/hang retries per file
)

type assertCase struct {
	A       hir.Assert
	Sandbox string // "" for top-level
	First   bool   // first assert of its sandbox (image restored before it)
}

type caseResult struct {
	Line    int    `json:"line"`
	Source  string `json:"source"`
	Sandbox string `json:"sandbox,omitempty"`
	Status  string `json:"status"` // pass, fail, crash, not-runnable
	Detail  string `json:"detail,omitempty"`
	Z80     string `json:"z80,omitempty"` // reference verdict on the Z80 path: pass, fail, error, n/a
}

type fileResult struct {
	File        string       `json:"file"`
	Compile     string       `json:"compile"` // ok | error
	CompileErr  string       `json:"compile_error,omitempty"`
	AsmWrapped  string       `json:"assemble_as_emitted"` // ok | error | -
	AsmWrapErr  string       `json:"assemble_as_emitted_error,omitempty"`
	AsmHarness  string       `json:"assemble_harness"` // ok | error | -
	AsmHarnErr  string       `json:"assemble_harness_error,omitempty"`
	Asserts     int          `json:"asserts"`
	Pass        int          `json:"pass"`
	Fail        int          `json:"fail"`
	Crash       int          `json:"crash"`
	NotRunnable int          `json:"not_runnable"`
	Images      int          `json:"images"`
	Cases       []caseResult `json:"cases,omitempty"`
}

var (
	runScript = flag.String("run", "../scripts/agon/run.sh", "path to scripts/agon/run.sh")
	keepDir   = flag.String("keep", "", "directory for generated harness .asm/.bin and transcripts")
	timeout   = flag.Int("timeout", 8, "per-image emulator timeout in seconds")
	z80Ref    = flag.Bool("z80ref", true, "also run each top-level assert on the production Z80 path (pipeline.RunZ80Cycles) for reference")
)

func main() {
	flag.Parse()
	enc := json.NewEncoder(os.Stdout)
	for _, path := range flag.Args() {
		r := runFile(path)
		_ = enc.Encode(r)
	}
}

func stdlibFor(source string) string {
	abs, _ := filepath.Abs(source)
	for dir := filepath.Dir(abs); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		c := filepath.Join(dir, "stdlib")
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			return c
		}
	}
	return ""
}

func parse(path string) (*hir.Module, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	abs, _ := filepath.Abs(path)
	stdlib := stdlibFor(path)
	switch filepath.Ext(path) {
	case ".nanz", ".minz":
		return nanz.ParseWithOpts(string(src), path, nanz.ParseOpts{BaseDir: filepath.Dir(abs), StdlibDir: stdlib})
	case ".c":
		copts := c89.CompileOpts{BaseDir: filepath.Dir(abs), IncludePaths: []string{filepath.Dir(abs)}}
		copts.Resolver = nanz.CSourceResolver(abs, nanz.ParseOpts{StdlibDir: stdlib})
		return c89.CompileWithOpts(string(src), abs, copts)
	}
	return nil, fmt.Errorf("unsupported extension %s", filepath.Ext(path))
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

func runFile(path string) fileResult {
	r := fileResult{File: path, AsmWrapped: "-", AsmHarness: "-"}
	hm, err := parse(path)
	if err != nil {
		r.Compile, r.CompileErr = "error", firstLine(err.Error())
		return r
	}
	var cases []assertCase
	for _, a := range hm.Asserts {
		cases = append(cases, assertCase{A: a})
	}
	for _, sb := range hm.Sandboxes {
		for i, a := range sb.Asserts {
			cases = append(cases, assertCase{A: a, Sandbox: sb.Name, First: i == 0})
		}
	}
	r.Asserts = len(cases)
	// Same options as cmd/minzc for `-b ez80 --asserts-force none` (target flag
	// default is zxspectrum; -b ez80 does not change it).
	for i := range hm.Asserts {
		hm.Asserts[i].Via = ""
	}
	hm.Target = hir.TargetFromString("zxspectrum")
	opts := pipeline.Options{ContractOpt: true, UseGrace: true, Backend: "ez80", AssertMode: "none"}
	steps, err := pipeline.CompileHIRSteps(hm, opts)
	if err != nil {
		r.Compile, r.CompileErr = "error", firstLine(err.Error())
		for _, c := range cases {
			r.Cases = append(r.Cases, caseResult{Line: c.A.Line, Source: c.A.Source, Sandbox: c.Sandbox, Status: "not-runnable", Detail: "compile error"})
		}
		r.NotRunnable = len(cases)
		return r
	}
	r.Compile = "ok"
	if _, errs := pipeline.Assemble(steps.Assembly, "agon"); len(errs) > 0 {
		r.AsmWrapped, r.AsmWrapErr = "error", firstLine(errs[0].Error())
	} else {
		r.AsmWrapped = "ok"
	}
	if len(cases) == 0 {
		return r
	}
	funcs := map[string]*mir2.Func{}
	for _, f := range steps.MIR2Module.Funcs {
		funcs[f.Name] = f
	}
	hfuncs := map[string]*hir.Func{}
	for _, f := range hm.Funcs {
		hfuncs[f.Name] = f
	}
	results := make([]caseResult, len(cases))
	runnable := make([]bool, len(cases))
	for i, c := range cases {
		results[i] = caseResult{Line: c.A.Line, Source: strings.TrimSpace(c.A.Source), Sandbox: c.Sandbox}
		if why := notRunnable(c.A, funcs[c.A.FuncName], steps.Allocation); why != "" {
			results[i].Status, results[i].Detail = "not-runnable", why
			continue
		}
		runnable[i] = true
	}
	body := stripHeader(steps.Assembly)
	start := 0
	for start < len(cases) && r.Images < maxImages {
		var idx []int
		for i := start; i < len(cases); i++ {
			if runnable[i] {
				idx = append(idx, i)
			}
		}
		if len(idx) == 0 {
			break
		}
		src := buildHarness(cases, idx, funcs, steps.Allocation) + body + "\n__h_img_end:\n"
		bin, errs := pipeline.Assemble(src, "agon")
		r.Images++
		tag := fmt.Sprintf("%s.img%d", strings.ReplaceAll(strings.TrimPrefix(path, "../examples/"), "/", "__"), r.Images)
		if *keepDir != "" {
			_ = os.MkdirAll(*keepDir, 0o755)
			_ = os.WriteFile(filepath.Join(*keepDir, tag+".asm"), []byte(src), 0o644)
		}
		if len(errs) > 0 {
			r.AsmHarness, r.AsmHarnErr = "error", firstLine(errs[0].Error())
			for _, i := range idx {
				results[i].Status, results[i].Detail = "not-runnable", "harness assembly error"
			}
			break
		}
		r.AsmHarness = "ok"
		out, end := runImage(bin, tag)
		seen := parseDumps(out)
		last := -1
		for _, i := range idx {
			d, ok := seen[i]
			if !ok {
				continue
			}
			if d == nil { // started, no dump: crashed or hung inside this call
				results[i].Status, results[i].Detail = "crash", end
				last = i
				break
			}
			ok2, detail := verdict(cases[i].A, funcs[cases[i].A.FuncName], hfuncs, d)
			if ok2 {
				results[i].Status, results[i].Detail = "pass", detail
			} else {
				results[i].Status, results[i].Detail = "fail", detail
			}
			last = i
		}
		if last == idx[len(idx)-1] {
			break
		}
		if last < 0 {
			// Nothing started: the driver itself never reached the first call.
			for _, i := range idx {
				results[i].Status, results[i].Detail = "crash", "no output before first call: "+end
			}
			break
		}
		start = last + 1
	}
	for i := range results {
		if results[i].Status == "" {
			results[i].Status, results[i].Detail = "crash", "retry budget exhausted"
		}
		switch results[i].Status {
		case "pass":
			r.Pass++
		case "fail":
			r.Fail++
		case "crash":
			r.Crash++
		default:
			r.NotRunnable++
		}
	}
	if *z80Ref {
		z80Reference(path, cases, results)
	}
	r.Cases = results
	return r
}

// z80Reference compiles the same source for the Z80 backend and runs every
// top-level assert through pipeline.RunZ80Cycles (the production assert
// bootstrap on a fresh emulator). Sandbox asserts share state and are marked n/a.
func z80Reference(path string, cases []assertCase, results []caseResult) {
	hm, err := parse(path)
	if err != nil {
		return
	}
	hm.Target = hir.TargetFromString("zxspectrum")
	steps, err := pipeline.CompileHIRSteps(hm, pipeline.Options{ContractOpt: true, UseGrace: true, AssertMode: "none"})
	if err != nil {
		for i := range results {
			results[i].Z80 = "error"
		}
		return
	}
	funcs := map[string]*mir2.Func{}
	for _, f := range steps.MIR2Module.Funcs {
		funcs[f.Name] = f
	}
	hfuncs := map[string]*hir.Func{}
	for _, f := range hm.Funcs {
		hfuncs[f.Name] = f
	}
	for i, c := range cases {
		if c.Sandbox != "" || len(c.A.StringArgs) > 0 || len(c.A.ExpectedMulti) > 0 {
			results[i].Z80 = "n/a"
			continue
		}
		mf := funcs[c.A.FuncName]
		if mf == nil {
			results[i].Z80 = "error"
			continue
		}
		_, got, err := pipeline.RunZ80Cycles(hm, steps.MIR2Module, steps.Allocation, steps.Assembly, c.A.FuncName, c.A.Args)
		if err != nil {
			results[i].Z80 = "error"
			continue
		}
		var ty mir2.Ty = mir2.TyU8
		if len(mf.Contract.Returns) > 0 {
			ty = mf.Contract.Returns[0].Ty
		} else if hf := hfuncs[c.A.FuncName]; hf != nil && hf.RetTy != mir2.TyVoid {
			ty = hf.RetTy
		}
		if hir.AssertValueMatches(got, c.A.Expected, ty) {
			results[i].Z80 = "pass"
		} else {
			results[i].Z80 = "fail"
		}
	}
}

func notRunnable(a hir.Assert, mf *mir2.Func, ar *mir2.AllocResult) string {
	if mf == nil {
		return "function not in MIR2"
	}
	if len(a.StringArgs) > 0 {
		return "string argument"
	}
	if len(a.Args) > len(mf.Contract.Params) {
		return "more args than params"
	}
	for i := range a.Args {
		p := mf.Contract.Params[i]
		loc := paramLoc(p, ar)
		if loc.Kind == mir2.LocMem {
			continue
		}
		if loc.Name == "" {
			return fmt.Sprintf("param %d has no register", i)
		}
	}
	rets := mf.Contract.Returns
	if len(a.ExpectedMulti) > len(rets) {
		return "fewer returns than expected values"
	}
	for _, ret := range rets {
		loc := mir2.ReturnLocation(ret.Class, ret.Ty)
		switch loc {
		case "A", "B", "C", "D", "E", "H", "L", "HL", "DE", "BC", "IX", "IY":
		default:
			return "return location " + loc
		}
	}
	return ""
}

// paramLoc mirrors pipeline.assertParamLocation.
func paramLoc(p mir2.Param, ar *mir2.AllocResult) mir2.PhysLoc {
	if ar != nil {
		if loc, ok := ar.Locs[p.Reg]; ok {
			return loc
		}
	}
	name := ""
	switch p.Class {
	case mir2.ClassAcc:
		name = "A"
	case mir2.ClassGeneral, mir2.ClassCounter:
		name = "B"
	case mir2.ClassRegC:
		name = "C"
	case mir2.ClassRegD:
		name = "D"
	case mir2.ClassRegE:
		name = "E"
	case mir2.ClassRegH:
		name = "H"
	case mir2.ClassRegL:
		name = "L"
	case mir2.ClassPointer:
		name = "HL"
	case mir2.ClassIndex:
		name = "DE"
	case mir2.ClassPair:
		name = "BC"
	}
	return mir2.PhysLoc{Kind: mir2.LocReg, Name: name}
}

// stripHeader removes the pipeline's ADL wrapper: `.ASSUME ADL=1`, `ORG $040045`
// and the `__agon_entry` block (PUSH IY / CALL main / POP IY / LD HL,0 / RET),
// which references main even in sources that have none.
func stripHeader(asm string) string {
	var b strings.Builder
	dropped := 0
	inEntry := false
	for _, line := range strings.Split(asm, "\n") {
		t := strings.TrimSpace(line)
		if dropped < 2 && (t == ".ASSUME ADL=1" || t == "ORG $040045") {
			dropped++
			continue
		}
		if t == "__agon_entry:" {
			inEntry = true
			continue
		}
		if inEntry {
			if t == "RET" {
				inEntry = false
			}
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func mask(v int64, bits int) uint64 {
	if bits <= 0 || bits >= 64 {
		return uint64(v)
	}
	return uint64(v) & (1<<uint(bits) - 1)
}

func buildHarness(cases []assertCase, idx []int, funcs map[string]*mir2.Func, ar *mir2.AllocResult) string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	w("    .ASSUME ADL=1")
	w("    ORG $040045")
	w("__h_start:")
	w("    DI")
	w("    LD HL, __h_img_start")
	w("    LD DE, $%06X", saveArea)
	w("    LD BC, __h_img_end - __h_img_start")
	w("    LDIR")
	for _, i := range idx {
		c := cases[i]
		a := c.A
		mf := funcs[a.FuncName]
		w("; assert #%d line %d: %s", i, a.Line, strings.TrimSpace(a.Source))
		if c.Sandbox == "" || c.First {
			w("    LD HL, $%06X", saveArea)
			w("    LD DE, __h_img_start")
			w("    LD BC, __h_img_end - __h_img_start")
			w("    LDIR")
		}
		w("    LD SP, $%06X", stackTop)
		w("    LD HL, %d", i)
		w("    CALL __h_start_mark")
		args := append([]int64(nil), a.Args...)
		top := int64(stackTop)
		for _, slot := range mf.Contract.StructReturnBuffers {
			top -= int64(max(1, mir2.ByteWidth(slot.Ty)))
			args = append(args, top)
		}
		if len(mf.Contract.StructReturnBuffers) > 0 {
			w("    LD SP, $%06X", top)
		}
		for k, v := range args {
			if k >= len(mf.Contract.Params) {
				break
			}
			p := mf.Contract.Params[k]
			loc := paramLoc(p, ar)
			if loc.Kind != mir2.LocMem {
				continue
			}
			label := mir2.Z80SpillLabel(mf.Name, p.Reg)
			for by := range mir2.NativeSpillWidth(p.Ty) {
				suffix := ""
				if by > 0 {
					suffix = fmt.Sprintf("+%d", by)
				}
				w("    LD A, %d", (uint64(v)>>(8*by))&0xff)
				w("    LD (%s%s), A", label, suffix)
			}
		}
		for k, v := range args {
			if k >= len(mf.Contract.Params) {
				break
			}
			p := mf.Contract.Params[k]
			loc := paramLoc(p, ar)
			if loc.Kind == mir2.LocMem || loc.Name == "" {
				continue
			}
			bits := 16
			switch loc.Name {
			case "A", "B", "C", "D", "E", "H", "L", "IXH", "IXL", "IYH", "IYL":
				bits = 8
			}
			// Z80 bootstrap writes `LD rr, n`; in ADL the 24-bit immediate is the
			// 16-bit value zero-extended (a pointer value stays below $010000).
			w("    LD %s, %d", loc.Name, mask(v, bits))
		}
		w("    CALL %s", asmutil.SanitizeZ80Label(a.FuncName))
		w("    CALL __h_dump")
	}
	w("    LD A, 0")
	w("    OUT ($00), A")
	w("    HALT")
	// __h_start_mark: print "S<hex HL>\n"
	w("__h_start_mark:")
	w("    LD A, 'S'")
	w("    OUT ($30), A")
	w("    LD (__h_tmp), HL")
	w("    LD A, (__h_tmp+1)")
	w("    CALL __h_hex8")
	w("    LD A, (__h_tmp)")
	w("    CALL __h_hex8")
	w("    LD A, 10")
	w("    OUT ($30), A")
	w("    RET")
	// __h_dump: save registers then print "R" + 25 bytes hex + "\n"
	w("__h_dump:")
	w("    LD (__h_regs+0), A")
	w("    LD (__h_regs+1), HL")
	w("    LD (__h_regs+4), DE")
	w("    LD (__h_regs+7), BC")
	w("    LD (__h_regs+19), IX")
	w("    LD (__h_regs+22), IY")
	w("    EXX")
	w("    LD (__h_regs+10), HL")
	w("    LD (__h_regs+13), DE")
	w("    LD (__h_regs+16), BC")
	w("    EXX")
	w("    LD A, 'R'")
	w("    OUT ($30), A")
	w("    LD HL, __h_regs")
	w("    LD B, 25")
	w("__h_dump_l:")
	w("    LD A, (HL)")
	w("    CALL __h_hex8")
	w("    INC HL")
	w("    DJNZ __h_dump_l")
	w("    LD A, 10")
	w("    OUT ($30), A")
	w("    RET")
	w("__h_hex8:")
	w("    PUSH AF")
	w("    RRCA")
	w("    RRCA")
	w("    RRCA")
	w("    RRCA")
	w("    CALL __h_hex4")
	w("    POP AF")
	w("__h_hex4:")
	w("    AND $0F")
	w("    ADD A, $30")
	w("    CP $3A")
	w("    JR C, __h_hex4o")
	w("    ADD A, 7")
	w("__h_hex4o:")
	w("    OUT ($30), A")
	w("    RET")
	w("__h_tmp:")
	w("    DL 0")
	w("__h_regs:")
	w("    DS 25, 0")
	w("__h_img_start:")
	return b.String()
}

func runImage(bin []byte, tag string) (string, string) {
	dir := *keepDir
	if dir == "" {
		d, err := os.MkdirTemp("", "ez80a")
		if err != nil {
			return "", "tempdir: " + err.Error()
		}
		defer os.RemoveAll(d)
		dir = d
	}
	binPath := filepath.Join(dir, tag+".bin")
	if err := os.WriteFile(binPath, bin, 0o644); err != nil {
		return "", err.Error()
	}
	cmd := exec.Command("bash", *runScript, binPath, "--timeout", strconv.Itoa(*timeout))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	_ = cmd.Run()
	if *keepDir != "" {
		_ = os.WriteFile(filepath.Join(dir, tag+".out"), append(stdout.Bytes(), stderr.Bytes()...), 0o644)
	}
	end := strings.TrimSpace(stderr.String())
	if i := strings.LastIndex(end, "agon-run:"); i >= 0 {
		end = end[i:]
	}
	return stdout.String(), end
}

var dumpRe = regexp.MustCompile(`R([0-9A-F]{50})$`)
var startRe = regexp.MustCompile(`S([0-9A-F]{4})$`)

// parseDumps maps assert index -> register dump (nil if started but no dump).
func parseDumps(out string) map[int][]byte {
	seen := map[int][]byte{}
	cur := -1
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if m := startRe.FindStringSubmatch(line); m != nil {
			v, _ := strconv.ParseInt(m[1], 16, 32)
			cur = int(v)
			seen[cur] = nil
			continue
		}
		if m := dumpRe.FindStringSubmatch(line); m != nil && cur >= 0 {
			raw := make([]byte, 25)
			for k := 0; k < 25; k++ {
				v, _ := strconv.ParseUint(m[1][2*k:2*k+2], 16, 8)
				raw[k] = byte(v)
			}
			seen[cur] = raw
			cur = -1
		}
	}
	return seen
}

func u24(d []byte, off int) uint64 {
	return uint64(d[off]) | uint64(d[off+1])<<8 | uint64(d[off+2])<<16
}

func readReturn(d []byte, ret mir2.Return) (int64, uint64, bool) {
	loc := mir2.ReturnLocation(ret.Class, ret.Ty)
	offs := map[string]int{"HL": 1, "DE": 4, "BC": 7, "IX": 19, "IY": 22}
	shadow := map[string]int{"HL": 10, "DE": 13, "BC": 16}
	var v, upper uint64
	switch loc {
	case "A":
		v = uint64(d[0])
	case "B":
		v = uint64(d[8])
	case "C":
		v = uint64(d[7])
	case "D":
		v = uint64(d[5])
	case "E":
		v = uint64(d[4])
	case "H":
		v = uint64(d[2])
	case "L":
		v = uint64(d[1])
	default:
		o, ok := offs[loc]
		if !ok {
			return 0, 0, false
		}
		full := u24(d, o)
		v = full & 0xffff
		upper = full >> 16
		if ret.Ty.Width() > 16 {
			so, ok := shadow[loc]
			if !ok {
				return 0, 0, false
			}
			v |= (u24(d, so) & 0xffff) << 16
		}
	}
	if ret.Ty.Width() == 24 {
		v &= 0xffffff
	}
	return int64(v), upper, true
}

func verdict(a hir.Assert, mf *mir2.Func, hfuncs map[string]*hir.Func, d []byte) (bool, string) {
	if len(a.ExpectedMulti) > 0 {
		for i, want := range a.ExpectedMulti {
			ret := mf.Contract.Returns[i]
			got, up, ok := readReturn(d, ret)
			if !ok {
				return false, "unreadable return"
			}
			if !hir.AssertValueMatches(got, want, ret.Ty) {
				return false, fmt.Sprintf("return[%d] got %s want %d (upper byte %02X)", i, hir.FormatAssertValue(got, ret.Ty), want, up)
			}
		}
		return true, ""
	}
	ret := mir2.Return{Ty: mir2.TyU8, Class: mir2.ClassAcc}
	if len(mf.Contract.Returns) > 0 {
		ret = mf.Contract.Returns[0]
	} else if hf := hfuncs[a.FuncName]; hf != nil && hf.RetTy != mir2.TyVoid {
		ret.Ty = hf.RetTy
		if hf.RetTy.Width() > 8 {
			ret.Class = mir2.ClassPointer
		}
	}
	got, up, ok := readReturn(d, ret)
	if !ok {
		return false, "unreadable return"
	}
	if !hir.AssertValueMatches(got, a.Expected, ret.Ty) {
		return false, fmt.Sprintf("got %s want %d (upper byte %02X)", hir.FormatAssertValue(got, ret.Ty), a.Expected, up)
	}
	if up != 0 {
		// Low 16 bits correct; the 24-bit register's upper byte is not zero.
		return true, fmt.Sprintf("upper byte %02X", up)
	}
	return true, ""
}
