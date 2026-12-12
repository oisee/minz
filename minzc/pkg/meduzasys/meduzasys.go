// Package meduzasys builds a Meduza program from a Nanz module with a
// `system` block (ADR 0060): it checks the block, numbers the channels and
// compiles one image per CPU, each specialised to its stage's channels and
// pruned to what the stage reaches, plus the manifest.
package meduzasys

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/meduza"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/pipeline"
	"github.com/minz/minzc/pkg/z80asm"
)

// Load address and stack of every image (ADR 0060 §6).
const (
	LoadAddr = 0x8000
	StackTop = 0xFF00
)

// Channel is a numbered channel of the program.
type Channel struct {
	N        int
	Name     string
	Elem     mir2.Ty
	Width    int
	From, To int // CPUs; -1 while unbound
	Line     int
	fromLine int
	toLine   int
}

// Placement is one `cpu N: stage(...)` line with its checked bindings.
type Placement struct {
	CPU   int
	Stage *hir.Func
	Chans []int   // per stage parameter: the channel number, or -1
	Args  []int64 // per stage parameter: the constant (when Chans[i] < 0)
	Line  int
}

// Plan is a checked system block.
type Plan struct {
	Name       string
	Channels   []*Channel // by number
	Placements []*Placement
	byName     map[string]*Channel
}

// Check checks the system block of m against the stages' signatures (ADR
// 0060 §5) and numbers the channels: explicit numbers first, then the lowest
// free numbers in declaration order.
func Check(m *hir.Module) (*Plan, error) {
	sys := m.System
	if sys == nil {
		return nil, fmt.Errorf("no system block: a Meduza program declares its channels and CPUs in `system Name { ... }`")
	}
	if f := m.FuncByName("main"); f != nil && f.Body != nil {
		return nil, fmt.Errorf("a program with a system block has no main: the system block is its entry (line %d)", sys.Line)
	}
	pl := &Plan{Name: sys.Name, byName: map[string]*Channel{}}
	used := map[int]*Channel{}
	var all []*Channel
	for _, c := range sys.Chans {
		w, err := hir.ElemSize(c.Elem)
		if err != nil {
			return nil, fmt.Errorf("line %d: chan %s: %v", c.Line, c.Name, err)
		}
		ch := &Channel{N: c.Num, Name: c.Name, Elem: c.Elem, Width: w, From: -1, To: -1, Line: c.Line}
		if c.Num >= 0 {
			if prev := used[c.Num]; prev != nil {
				return nil, fmt.Errorf("line %d: chan %s = %d: channel %d is already %s (line %d)", c.Line, c.Name, c.Num, c.Num, prev.Name, prev.Line)
			}
			used[c.Num] = ch
		}
		all = append(all, ch)
		pl.byName[c.Name] = ch
	}
	next := 0
	for _, ch := range all {
		if ch.N >= 0 {
			continue
		}
		for used[next] != nil {
			next++
		}
		if next > 0xEF {
			return nil, fmt.Errorf("line %d: chan %s: no free channel number ($00-$EF)", ch.Line, ch.Name)
		}
		ch.N = next
		used[next] = ch
	}
	for _, ch := range all {
		pl.Channels = append(pl.Channels, ch)
	}
	sort.Slice(pl.Channels, func(i, j int) bool { return pl.Channels[i].N < pl.Channels[j].N })

	for _, c := range sys.CPUs {
		f := m.FuncByName(c.Stage)
		if f == nil || f.Body == nil || f.IsGen || f.IsExtern {
			return nil, fmt.Errorf("line %d: cpu %d: %s is not a function of this program", c.Line, c.CPU, c.Stage)
		}
		if len(c.Args) != len(f.Params) {
			return nil, fmt.Errorf("line %d: cpu %d: %s takes %d arguments, got %d", c.Line, c.CPU, c.Stage, len(f.Params), len(c.Args))
		}
		p := &Placement{CPU: c.CPU, Stage: f, Line: c.Line, Chans: make([]int, len(f.Params)), Args: make([]int64, len(f.Params))}
		for i, prm := range f.Params {
			a := c.Args[i]
			p.Chans[i] = -1
			if prm.Endpoint == nil {
				if a.Chan != "" {
					return nil, fmt.Errorf("line %d: cpu %d: parameter %s of %s is a %s, not an endpoint; channel %s cannot go there", c.Line, c.CPU, prm.Name, c.Stage, prm.Ty, a.Chan)
				}
				if !constFits(a.Const, prm.Ty) {
					return nil, fmt.Errorf("line %d: cpu %d: %d does not fit parameter %s: %s of %s", c.Line, c.CPU, a.Const, prm.Name, prm.Ty, c.Stage)
				}
				p.Args[i] = a.Const
				continue
			}
			if a.Chan == "" {
				return nil, fmt.Errorf("line %d: cpu %d: parameter %s of %s is a %s endpoint; it needs a channel", c.Line, c.CPU, prm.Name, c.Stage, prm.Endpoint.Dir)
			}
			ch := pl.byName[a.Chan]
			if !hir.SameElem(ch.Elem, prm.Endpoint.Elem) {
				return nil, fmt.Errorf("line %d: cpu %d: channel %s carries %s; parameter %s of %s is %s %s", c.Line, c.CPU, ch.Name, ch.Elem, prm.Name, c.Stage, prm.Endpoint.Dir, prm.Endpoint.Elem)
			}
			if prm.Endpoint.Dir == hir.EndpointSend {
				if ch.From >= 0 {
					return nil, fmt.Errorf("line %d: channel %s already has a sender (cpu %d, line %d); a channel has one sender", c.Line, ch.Name, ch.From, ch.fromLine)
				}
				ch.From, ch.fromLine = c.CPU, c.Line
			} else {
				if ch.To >= 0 {
					return nil, fmt.Errorf("line %d: channel %s already has a receiver (cpu %d, line %d); a channel has one receiver", c.Line, ch.Name, ch.To, ch.toLine)
				}
				ch.To, ch.toLine = c.CPU, c.Line
			}
			if ch.From >= 0 && ch.From == ch.To {
				return nil, fmt.Errorf("line %d: channel %s has both ends on cpu %d; a channel links two CPUs", c.Line, ch.Name, c.CPU)
			}
			p.Chans[i] = ch.N
		}
		pl.Placements = append(pl.Placements, p)
	}
	for _, ch := range pl.Channels {
		switch {
		case ch.From < 0 && ch.To < 0:
			return nil, fmt.Errorf("line %d: channel %s is not used by any stage", ch.Line, ch.Name)
		case ch.From < 0:
			return nil, fmt.Errorf("line %d: channel %s has no sender", ch.Line, ch.Name)
		case ch.To < 0:
			return nil, fmt.Errorf("line %d: channel %s has no receiver", ch.Line, ch.Name)
		}
	}
	sort.Slice(pl.Placements, func(i, j int) bool { return pl.Placements[i].CPU < pl.Placements[j].CPU })
	return pl, nil
}

func constFits(v int64, ty mir2.Ty) bool {
	switch ty {
	case mir2.TyU8, mir2.TyBool:
		return v >= 0 && v <= 0xFF
	case mir2.TyI8:
		return v >= -128 && v <= 127
	case mir2.TyU16:
		return v >= 0 && v <= 0xFFFF
	case mir2.TyI16:
		return v >= -32768 && v <= 32767
	case mir2.TyU32:
		return v >= 0 && v <= 0xFFFFFFFF
	case mir2.TyI32:
		return v >= -1<<31 && v < 1<<31
	}
	return false
}

// Image is one CPU's compiled program.
type Image struct {
	CPU      int
	Stage    string // "" for CPU 0 without a stage
	Bin      []byte
	Asm      string
	Symbols  map[string]int
	Clones   int // specialised copies of functions that take endpoints
	Funcs    int // functions after pruning
	Dropped  int // functions pruned
	Module   *hir.Module
	Channels []int // channels this CPU sends on (closed at the stage end)
}

// Program is a built Meduza program.
type Program struct {
	Plan   *Plan
	Images []*Image // by CPU
}

// Options for Build.
type Options struct {
	Pipeline pipeline.Options
}

// DefaultOptions compiles every image with the pipeline defaults.
func DefaultOptions() Options { return Options{Pipeline: pipeline.DefaultOptions()} }

// Build checks the system block of m and compiles every image.
func Build(m *hir.Module, opt Options) (*Program, error) {
	plan, err := Check(m)
	if err != nil {
		return nil, err
	}
	prog := &Program{Plan: plan}
	cpus := map[int]*Placement{0: nil}
	for _, p := range plan.Placements {
		cpus[p.CPU] = p
	}
	var order []int
	for c := range cpus {
		order = append(order, c)
	}
	sort.Ints(order)
	for _, c := range order {
		img, err := buildImage(m, plan, c, cpus[c], opt)
		if err != nil {
			return nil, fmt.Errorf("cpu %d: %w", c, err)
		}
		prog.Images = append(prog.Images, img)
	}
	return prog, nil
}

// Manifest returns the program's manifest; images are named
// Name.cpuN.bin.
func (p *Program) Manifest() *meduza.Manifest {
	mf := &meduza.Manifest{Version: meduza.ManifestVersion, Program: p.Plan.Name}
	for _, img := range p.Images {
		mf.CPUs = append(mf.CPUs, meduza.ManifestCPU{CPU: img.CPU, Stage: img.Stage, Image: p.ImageName(img.CPU), Load: LoadAddr, Entry: LoadAddr})
	}
	for _, ch := range p.Plan.Channels {
		mf.Channels = append(mf.Channels, meduza.ManifestChannel{N: ch.N, Name: ch.Name, From: ch.From, To: ch.To, Width: ch.Width, Type: ch.Elem.String(), Hash: TypeHash(ch.Elem)})
	}
	return mf
}

// WriteDir writes every image (Name.cpuN.bin, its assembly .a80 and its
// labels .sym, "name 0xADDR" per line) and Name.meduza.json into dir, and
// returns the manifest's path.
func (p *Program) WriteDir(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for _, img := range p.Images {
		base := filepath.Join(dir, strings.TrimSuffix(p.ImageName(img.CPU), ".bin"))
		names := make([]string, 0, len(img.Symbols))
		for n := range img.Symbols {
			names = append(names, n)
		}
		sort.Strings(names)
		var sym strings.Builder
		for _, n := range names {
			fmt.Fprintf(&sym, "%s 0x%04X\n", n, img.Symbols[n])
		}
		for ext, data := range map[string][]byte{".bin": img.Bin, ".a80": []byte(img.Asm), ".sym": []byte(sym.String())} {
			if err := os.WriteFile(base+ext, data, 0o644); err != nil {
				return "", err
			}
		}
	}
	data, err := json.MarshalIndent(p.Manifest(), "", "  ")
	if err != nil {
		return "", err
	}
	mf := filepath.Join(dir, p.Plan.Name+".meduza.json")
	return mf, os.WriteFile(mf, append(data, '\n'), 0o644)
}

// ImageName is the file name of a CPU's image.
func (p *Program) ImageName(cpu int) string { return fmt.Sprintf("%s.cpu%d.bin", p.Plan.Name, cpu) }

// Machine builds an emulated machine running the program.
func (p *Program) Machine(opt meduza.Options) (*meduza.Machine, error) {
	images := map[int][]byte{}
	for _, img := range p.Images {
		images[img.CPU] = img.Bin
	}
	return p.Manifest().Machine(images, opt)
}

// TypeHash is the manifest hash of an element type (ADR 0060 decision 9).
func TypeHash(ty mir2.Ty) string {
	sum := sha256.Sum256([]byte(hir.ElemCanon(ty)))
	return fmt.Sprintf("%x", sum[:8])
}

// ── one image ────────────────────────────────────────────────────────────────

type builder struct {
	m      *hir.Module
	plan   *Plan
	funcs  map[string]*hir.Func
	made   map[string]string
	clones int
	lib    map[string]string // chan.nanz function → its name in the module
}

func buildImage(src *hir.Module, plan *Plan, cpu int, pl *Placement, opt Options) (*Image, error) {
	m := hir.CloneModule(src)
	m.System, m.Asserts, m.Sandboxes = nil, nil, nil
	b := &builder{m: m, plan: plan, funcs: map[string]*hir.Func{}, made: map[string]string{}, lib: map[string]string{}}
	for _, f := range m.Funcs {
		b.funcs[f.Name] = f
	}
	img := &Image{CPU: cpu}
	stub := &hir.Func{Name: "main", RetTy: mir2.TyVoid, Body: &hir.Block{}}
	if pl != nil {
		img.Stage = pl.Stage.Name
		if err := b.needLib("md_sleep_init", "md_exit", "md_close"); err != nil {
			return nil, err
		}
		stub.Body.Body = append(stub.Body.Body, &hir.ExprStmt{Expr: b.call("md_sleep_init", mir2.TyVoid)})
		stage := b.funcs[pl.Stage.Name]
		name, err := b.instance(stage, pl.Chans)
		if err != nil {
			return nil, err
		}
		var args []hir.Expr
		for i, prm := range stage.Params {
			if pl.Chans[i] < 0 {
				args = append(args, &hir.IntLitExpr{Val: pl.Args[i], Ty: prm.Ty})
			}
		}
		ret := stage.RetTy
		if ret == nil {
			ret = mir2.TyVoid
		}
		stub.Body.Body = append(stub.Body.Body, &hir.ExprStmt{Expr: &hir.CallExpr{Fn: name, Args: args, Ty: ret}})
		// The stage end closes the outputs it has not closed (§3).
		for i, prm := range stage.Params {
			if prm.Endpoint != nil && prm.Endpoint.Dir == hir.EndpointSend {
				n := pl.Chans[i]
				img.Channels = append(img.Channels, n)
				flag := b.closedFlag(n)
				stub.Body.Body = append(stub.Body.Body, &hir.IfStmt{
					Cond: &hir.BinExpr{Op: "==", L: &hir.VarRefExpr{Name: flag, Ty: mir2.TyU8}, R: u8(0), Ty: mir2.TyBool},
					Then: hir.Blk(&hir.ExprStmt{Expr: b.call("md_close", mir2.TyU8, u8(int64(n)))}),
				})
			}
		}
	} else if err := b.needLib("md_exit"); err != nil {
		// CPU 0 without a stage still needs md_exit; a program that does
		// not import meduza.chan has no channels to speak of either.
		return nil, err
	}
	stub.Body.Body = append(stub.Body.Body, &hir.ExprStmt{Expr: b.call("md_exit", mir2.TyVoid)})
	m.Funcs = append(m.Funcs, stub)
	b.funcs[stub.Name] = stub

	if err := b.lower(); err != nil {
		return nil, err
	}
	before := len(m.Funcs)
	prune(m, "main")
	img.Dropped = before - len(m.Funcs)
	img.Funcs, img.Clones, img.Module = len(m.Funcs), b.clones, m

	st, err := pipeline.CompileHIRSteps(m, opt.Pipeline)
	if err != nil {
		return nil, fmt.Errorf("compile: %w", err)
	}
	img.Asm = st.Assembly
	res, err := z80asm.NewAssembler().AssembleString(fmt.Sprintf("ORG 0x%04X\n  LD SP, 0x%04X\n  CALL main\n  DI\n  HALT\n", LoadAddr, StackTop) + st.Assembly)
	if err == nil && len(res.Errors) > 0 {
		err = res.Errors[0]
	}
	if err != nil {
		return nil, fmt.Errorf("assemble: %w", err)
	}
	img.Bin, img.Symbols = res.Binary, res.Symbols
	return img, nil
}

func u8(v int64) *hir.IntLitExpr { return &hir.IntLitExpr{Val: v, Ty: mir2.TyU8} }

// needLib finds chan.nanz functions in the module (imported names are
// mangled, e.g. meduza__chan__md_send).
func (b *builder) needLib(names ...string) error {
	for _, n := range names {
		if _, ok := b.lib[n]; ok {
			continue
		}
		found := ""
		if _, ok := b.funcs["meduza__chan__"+n]; ok {
			b.lib[n] = "meduza__chan__" + n
			continue
		}
		for name := range b.funcs {
			if name == n || strings.HasSuffix(name, "__"+n) {
				if found == "" || len(name) < len(found) {
					found = name
				}
			}
		}
		if found == "" {
			return fmt.Errorf("%s not found: a program with typed channels imports meduza.chan { * }", n)
		}
		b.lib[n] = found
	}
	return nil
}

func (b *builder) call(lib string, ty mir2.Ty, args ...hir.Expr) *hir.CallExpr {
	return &hir.CallExpr{Fn: b.lib[lib], Args: args, Ty: ty}
}

func (b *builder) closedFlag(n int) string {
	name := fmt.Sprintf("__md_closed_%d", n)
	for _, g := range b.m.Globals {
		if g.Name == name {
			return name
		}
	}
	b.m.Globals = append(b.m.Globals, mir2.Global{Name: name, Ty: mir2.TyU8, Init: []byte{0}, Producer: "meduzasys"})
	return name
}

// instance returns the name of f specialised to the given channels (one per
// parameter; -1 for a parameter that is not an endpoint): the endpoint
// parameters are erased and every use becomes the constant channel number;
// calls that pass endpoints on are specialised in turn.
func (b *builder) instance(f *hir.Func, chans []int) (string, error) {
	hasEp := false
	var key []string
	for i, prm := range f.Params {
		if prm.Endpoint != nil {
			hasEp = true
			if chans[i] < 0 {
				return "", fmt.Errorf("%s: endpoint %s is not bound to a constant channel", f.Name, prm.Name)
			}
			key = append(key, fmt.Sprint(chans[i]))
		}
	}
	if !hasEp {
		return f.Name, nil
	}
	name := "__md_" + f.Name + "__ch" + strings.Join(key, "_")
	if _, ok := b.made[name]; ok {
		return name, nil
	}
	b.made[name] = name
	nf := hir.CloneModule(&hir.Module{Funcs: []*hir.Func{f}}).Funcs[0]
	nf.Name = name
	subst := map[string]int{}
	var params []hir.Param
	for i, prm := range nf.Params {
		if prm.Endpoint != nil {
			subst[prm.Name] = chans[i]
		} else {
			params = append(params, prm)
		}
	}
	nf.Params = params
	rewriteExprs(nf.Body, func(e hir.Expr) hir.Expr {
		if vr, ok := e.(*hir.VarRefExpr); ok {
			if n, ok := subst[vr.Name]; ok {
				return u8(int64(n))
			}
		}
		return e
	})
	b.m.Funcs = append(b.m.Funcs, nf)
	b.funcs[name] = nf
	b.clones++
	var err error
	walk(nf.Body, func(n any) bool {
		c, ok := n.(*hir.CallExpr)
		if !ok || err != nil {
			return true
		}
		g := b.funcs[c.Fn]
		if g == nil || g.Body == nil {
			return true
		}
		gChans := make([]int, len(g.Params))
		var args []hir.Expr
		passes := false
		for i, prm := range g.Params {
			gChans[i] = -1
			if prm.Endpoint == nil {
				if i < len(c.Args) {
					args = append(args, c.Args[i])
				}
				continue
			}
			passes = true
			if i >= len(c.Args) {
				err = fmt.Errorf("%s: %s is called with %d arguments, it takes %d", f.Name, g.Name, len(c.Args), len(g.Params))
				return false
			}
			lit, isLit := c.Args[i].(*hir.IntLitExpr)
			if !isLit {
				err = fmt.Errorf("%s: argument %d of %s is not a channel", f.Name, i+1, g.Name)
				return false
			}
			gChans[i] = int(lit.Val)
		}
		if !passes {
			return true
		}
		gName, e := b.instance(g, gChans)
		if e != nil {
			err = e
			return false
		}
		c.Fn, c.Args = gName, args
		return true
	})
	return name, err
}

// lower turns the endpoint operations of the reachable functions into
// chan.nanz calls (ADR 0060 §2-§3).
func (b *builder) lower() error {
	var err error
	sendHelpers := map[int]string{}
	closeHelpers := map[int]string{}
	chanOf := func(c *hir.CallExpr) (*Channel, bool) {
		lit, ok := c.Args[0].(*hir.IntLitExpr)
		if !ok {
			return nil, false
		}
		for _, ch := range b.plan.Channels {
			if ch.N == int(lit.Val) {
				return ch, true
			}
		}
		return nil, false
	}
	funcs := append([]*hir.Func(nil), b.m.Funcs...)
	for _, f := range funcs {
		if f.Body == nil || hasEndpoints(f) {
			continue // unspecialised: unreachable, pruned below
		}
		walk(f.Body, func(n any) bool {
			c, ok := n.(*hir.CallExpr)
			if !ok || err != nil || !strings.HasPrefix(c.Fn, "__md_ep_") {
				return true
			}
			if c.Fn == hir.EpFail {
				if err = b.needLib("md_fail"); err == nil {
					c.Fn = b.lib["md_fail"]
				}
				return true
			}
			ch, ok := chanOf(c)
			if !ok {
				err = fmt.Errorf("%s: %s on a channel that is not a constant (internal: specialisation missed it)", f.Name, c.Fn)
				return false
			}
			switch c.Fn {
			case hir.EpRecv, hir.EpTryRecv:
				lib := "md_recv"
				if c.Fn == hir.EpTryRecv {
					lib = "md_try_recv"
				}
				if err = b.needLib(lib); err == nil {
					c.Fn = b.lib[lib]
				}
			case hir.EpSend:
				// An element in a variable is sent from where it is; any
				// other value goes through a helper that has its address.
				if vr, ok := c.Args[1].(*hir.VarRefExpr); ok && !isParam(f, vr.Name) {
					if err = b.needLib("md_send"); err != nil {
						return false
					}
					c.Fn, c.Args = b.lib["md_send"], []hir.Expr{c.Args[0], &hir.AddrOfExpr{Sym: vr.Name, Ty: addrTy(ch.Elem)}, u8(int64(ch.Width & 0xFF))}
					return true
				}
				name, e := b.sendHelper(ch, sendHelpers)
				if e != nil {
					err = e
					return false
				}
				c.Fn, c.Args = name, c.Args[1:]
			case hir.EpClose:
				name, e := b.closeHelper(ch, closeHelpers)
				if e != nil {
					err = e
					return false
				}
				c.Fn, c.Args = name, nil
			}
			return true
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func isParam(f *hir.Func, name string) bool {
	for _, prm := range f.Params {
		if prm.Name == name {
			return true
		}
	}
	return false
}

// addrTy is the type of &v for an element v (a struct's address is the
// untyped pointer, as the parser gives it).
func addrTy(elem mir2.Ty) mir2.Ty {
	if _, st := elem.(*mir2.StructTy); st {
		return mir2.TyPtr
	}
	return mir2.PointerTo(elem)
}

func hasEndpoints(f *hir.Func) bool {
	for _, prm := range f.Params {
		if prm.Endpoint != nil {
			return true
		}
	}
	return false
}

// sendHelper: fun __md_send_N(v: T) -> u8 { return md_send(N, &v, size) }
// (a scalar is copied into a local first: its address is needed).
func (b *builder) sendHelper(ch *Channel, made map[int]string) (string, error) {
	if name, ok := made[ch.N]; ok {
		return name, nil
	}
	if err := b.needLib("md_send"); err != nil {
		return "", err
	}
	name := fmt.Sprintf("__md_send_%d", ch.N)
	ptr := addrTy(ch.Elem)
	var body []hir.Stmt
	sym := "v"
	if _, st := ch.Elem.(*mir2.StructTy); !st {
		sym = "t"
		body = append(body, &hir.VarDeclStmt{Name: "t", Ty: ch.Elem, Init: &hir.VarRefExpr{Name: "v", Ty: ch.Elem}})
	}
	body = append(body, &hir.ReturnStmt{Val: b.call("md_send", mir2.TyU8, u8(int64(ch.N)), &hir.AddrOfExpr{Sym: sym, Ty: ptr}, u8(int64(ch.Width&0xFF)))})
	f := &hir.Func{Name: name, Params: []hir.Param{{Name: "v", Ty: ch.Elem}}, RetTy: mir2.TyU8, Body: &hir.Block{Body: body}}
	b.m.Funcs = append(b.m.Funcs, f)
	b.funcs[name] = f
	made[ch.N] = name
	return name, nil
}

// closeHelper: fun __md_close_N() -> u8 { __md_closed_N = 1; return md_close(N) }
func (b *builder) closeHelper(ch *Channel, made map[int]string) (string, error) {
	if name, ok := made[ch.N]; ok {
		return name, nil
	}
	if err := b.needLib("md_close"); err != nil {
		return "", err
	}
	name := fmt.Sprintf("__md_close_%d", ch.N)
	flag := b.closedFlag(ch.N)
	f := &hir.Func{Name: name, RetTy: mir2.TyU8, Body: hir.Blk(
		&hir.AssignStmt{Target: &hir.VarRefExpr{Name: flag, Ty: mir2.TyU8}, Val: u8(1)},
		&hir.ReturnStmt{Val: b.call("md_close", mir2.TyU8, u8(int64(ch.N)))},
	)}
	b.m.Funcs = append(b.m.Funcs, f)
	b.funcs[name] = f
	made[ch.N] = name
	return name, nil
}

// ── reachability ─────────────────────────────────────────────────────────────

// prune keeps the functions and globals reachable from root. Every string in
// a reachable function's HIR that names a function or global counts as a use
// (calls, references, addresses, generator names), and so does every
// identifier in its @asm text (ADR 0060 decision 10); a reachable global's
// relocations and vtable entries are uses too.
func prune(m *hir.Module, root string) {
	funcs := map[string][]*hir.Func{}
	for _, f := range m.Funcs {
		funcs[f.Name] = append(funcs[f.Name], f)
	}
	globals := map[string]*mir2.Global{}
	for i := range m.Globals {
		globals[m.Globals[i].Name] = &m.Globals[i]
	}
	live := map[string]bool{}
	var queue []string
	mark := func(name string) {
		if live[name] {
			return
		}
		if _, f := funcs[name]; f {
			live[name] = true
			queue = append(queue, name)
		} else if _, g := globals[name]; g {
			live[name] = true
			queue = append(queue, name)
		}
	}
	// A string that names a global keeps it (a local of the same name in
	// one scope does not hide the global in another); one that names a
	// function keeps it unless the function binds that name itself.
	markRef := func(name string, locals map[string]bool) {
		if _, g := globals[name]; g || !locals[name] {
			mark(name)
		}
	}
	mark(root)
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if g := globals[name]; g != nil {
			for _, r := range g.Relocs {
				mark(r.Symbol)
			}
			for _, s := range g.VtableSyms {
				mark(s)
			}
			continue
		}
		for _, f := range funcs[name] {
			if f.Body == nil {
				continue
			}
			locals := localNames(f)
			walk(f.Body, func(n any) bool {
				switch x := n.(type) {
				case *hir.CallExpr:
					mark(x.Fn)
				case *hir.AddrOfExpr:
					mark(x.Sym)
				case *hir.AsmStmt:
					for _, id := range asmIdents(x.Code) {
						mark(id)
					}
				}
				v := reflect.ValueOf(n)
				if v.Kind() == reflect.Pointer {
					v = v.Elem()
				}
				if v.Kind() != reflect.Struct {
					return true
				}
				for i := 0; i < v.NumField(); i++ {
					switch fv := v.Field(i); fv.Kind() {
					case reflect.String:
						markRef(fv.String(), locals)
					case reflect.Slice:
						if fv.Type().Elem().Kind() == reflect.String {
							for j := 0; j < fv.Len(); j++ {
								markRef(fv.Index(j).String(), locals)
							}
						}
					}
				}
				return true
			})
		}
	}
	var keep []*hir.Func
	for _, f := range m.Funcs {
		// A function that still takes endpoints was not specialised: every
		// call to it was redirected to a clone, so it is never reached.
		if live[f.Name] && !hasEndpoints(f) {
			keep = append(keep, f)
		}
	}
	m.Funcs = keep
	var gs []mir2.Global
	for _, g := range m.Globals {
		if live[g.Name] {
			gs = append(gs, g)
		}
	}
	m.Globals = gs
}

// localNames are the names f binds itself (parameters, locals, loop
// variables): a string equal to one of them is not a reference to a global
// or function of that name (calls and addresses are checked apart).
func localNames(f *hir.Func) map[string]bool {
	out := map[string]bool{}
	for _, p := range f.Params {
		out[p.Name] = true
	}
	for _, p := range f.Captures {
		out[p.Name] = true
	}
	walk(f.Body, func(n any) bool {
		switch x := n.(type) {
		case *hir.VarDeclStmt:
			out[x.Name] = true
		case *hir.ForRangeStmt:
			out[x.Var] = true
		case *hir.ForEachStmt:
			out[x.Var] = true
		case *hir.GenForStmt:
			out[x.Var] = true
		case *hir.TupleLetStmt:
			for _, n := range x.Names {
				out[n] = true
			}
		}
		return true
	})
	return out
}

func asmIdents(code string) []string {
	return strings.FieldsFunc(code, func(r rune) bool {
		return !(r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	})
}

// ── HIR walking ──────────────────────────────────────────────────────────────

var (
	exprType = reflect.TypeOf((*hir.Expr)(nil)).Elem()
	stmtType = reflect.TypeOf((*hir.Stmt)(nil)).Elem()
	tyType   = reflect.TypeOf((*mir2.Ty)(nil)).Elem()
)

func skipTy(v reflect.Value) bool {
	return v.Type().Implements(tyType) && !v.Type().Implements(exprType) && !v.Type().Implements(stmtType)
}

// walk visits every HIR statement and expression under root, parents first;
// visit returns false to skip a node's children.
func walk(root any, visit func(any) bool) {
	var w func(v reflect.Value)
	w = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		if (v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer) && v.IsNil() {
			return
		}
		if skipTy(v) {
			return
		}
		switch v.Kind() {
		case reflect.Interface:
			w(v.Elem())
		case reflect.Pointer:
			if v.Type().Implements(exprType) || v.Type().Implements(stmtType) {
				if !visit(v.Interface()) {
					return
				}
			}
			if v.Elem().Kind() == reflect.Struct {
				w(v.Elem())
			}
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if v.Type().Field(i).IsExported() {
					w(v.Field(i))
				}
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < v.Len(); i++ {
				w(v.Index(i))
			}
		}
	}
	w(reflect.ValueOf(root))
}

// rewriteExprs replaces expressions under root: fn returns its argument to
// keep it (and descend) or a new expression to put in its place.
func rewriteExprs(root any, fn func(hir.Expr) hir.Expr) {
	var w func(v reflect.Value)
	w = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		if (v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer) && v.IsNil() {
			return
		}
		if skipTy(v) {
			return
		}
		switch v.Kind() {
		case reflect.Interface:
			if v.Type() == exprType && v.CanSet() {
				e := v.Interface().(hir.Expr)
				if r := fn(e); r != e {
					v.Set(reflect.ValueOf(r))
					return
				}
			}
			w(v.Elem())
		case reflect.Pointer:
			if v.Elem().Kind() == reflect.Struct {
				w(v.Elem())
			}
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if v.Type().Field(i).IsExported() {
					w(v.Field(i))
				}
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < v.Len(); i++ {
				w(v.Index(i))
			}
		}
	}
	w(reflect.ValueOf(root))
}
