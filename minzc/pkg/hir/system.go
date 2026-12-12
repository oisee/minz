package hir

import (
	"fmt"
	"strings"

	"github.com/minz/minzc/pkg/mir2"
)

// Typed channels and the `system` block (ADR 0060).

// EndpointDir is the direction of a channel endpoint parameter.
type EndpointDir uint8

const (
	EndpointSend EndpointDir = 1 // `send T`: this stage sends elements
	EndpointRecv EndpointDir = 2 // `recv T`: this stage receives elements
)

func (d EndpointDir) String() string {
	if d == EndpointSend {
		return "send"
	}
	return "recv"
}

// Endpoint describes a `send T` / `recv T` parameter.
type Endpoint struct {
	Dir  EndpointDir
	Elem mir2.Ty
}

// Calls the Nanz frontend emits for endpoint operations. Per-CPU
// specialisation (pkg/meduzasys) turns them into chan.nanz calls once the
// channel numbers are constants. Arguments: the endpoint, then
//
//	EpSend:    the element value
//	EpRecv:    a pointer to the element, the element size
//	EpTryRecv: a pointer to the element, the element size
//	EpClose:   nothing
//	EpFail:    an MD_* result (fail-stop of the CPU; the endpoint is absent)
const (
	EpSend    = "__md_ep_send"
	EpRecv    = "__md_ep_recv"
	EpTryRecv = "__md_ep_try_recv"
	EpClose   = "__md_ep_close"
	EpFail    = "__md_ep_fail"
)

// System is a `system Name { chan ...; cpu N: stage(...) }` block.
type System struct {
	Name  string
	Line  int
	Chans []SystemChan
	CPUs  []SystemCPU
}

// SystemChan declares one channel.
type SystemChan struct {
	Name string
	Elem mir2.Ty
	Num  int // fixed number (`= n`), or -1: assigned by the compiler
	Line int
}

// SystemCPU places one stage on one CPU.
type SystemCPU struct {
	CPU   int
	Stage string
	Args  []SystemArg
	Line  int
}

// SystemArg is a channel name or a compile-time constant.
type SystemArg struct {
	Chan  string // non-empty: a channel of the block
	Const int64
}

// ElemSize returns the wire size of a channel element type, or an error that
// names why the type is not one: an element is a scalar (u8, i8, bool, u16,
// i16, u32, i32) or a struct of scalars, structs and fixed arrays of them, 1-255
// bytes (chan.nanz refuses a length of 0, the hardware's 256; ADR 0060 log), packed (no padding), little endian. A bare array is refused: wrap it
// in a struct (ADR 0060 decision log).
func ElemSize(ty mir2.Ty) (int, error) {
	if _, bare := ty.(*mir2.ArrayTy); bare {
		return 0, fmt.Errorf("a bare array is not a channel element type; wrap it in a struct")
	}
	n, err := elemSize(ty)
	if err != nil {
		return 0, err
	}
	if n < 1 || n > 255 {
		return 0, fmt.Errorf("channel element %s is %d bytes; an element is 1-255 bytes", ty, n)
	}
	return n, nil
}

func elemSize(ty mir2.Ty) (int, error) {
	switch ty {
	case mir2.TyU8, mir2.TyI8, mir2.TyBool:
		return 1, nil
	case mir2.TyU16, mir2.TyI16:
		return 2, nil
	case mir2.TyU32, mir2.TyI32:
		return 4, nil
	}
	switch t := ty.(type) {
	case *mir2.ArrayTy:
		n, err := elemSize(t.Elem)
		if err != nil {
			return 0, err
		}
		return n * t.Len, nil
	case *mir2.StructTy:
		if t.IsUnion || len(t.FieldOffsets) > 0 || t.StorageBytes > 0 {
			return 0, fmt.Errorf("struct %s has a non-packed layout; a channel element is packed", t.Name)
		}
		total := 0
		for _, f := range t.Fields {
			n, err := elemSize(f.Ty)
			if err != nil {
				return 0, fmt.Errorf("field %s.%s: %w", t.Name, f.Name, err)
			}
			total += n
		}
		return total, nil
	}
	return 0, fmt.Errorf("%s is not a channel element type (scalars and structs of them; no pointers: a pointer means nothing on another CPU)", ty)
}

// ElemCanon is the canonical, versioned description of an element type that
// the manifest hash covers: scalar kinds with signedness, array lengths,
// struct and field names, field order.
func ElemCanon(ty mir2.Ty) string {
	var b strings.Builder
	b.WriteString("v1;")
	elemCanon(&b, ty)
	return b.String()
}

func elemCanon(b *strings.Builder, ty mir2.Ty) {
	switch t := ty.(type) {
	case *mir2.ArrayTy:
		fmt.Fprintf(b, "[%d]", t.Len)
		elemCanon(b, t.Elem)
	case *mir2.StructTy:
		fmt.Fprintf(b, "struct %s{", t.Name)
		for i, f := range t.Fields {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(f.Name)
			b.WriteByte(':')
			elemCanon(b, f.Ty)
		}
		b.WriteByte('}')
	default:
		b.WriteString(ty.String())
	}
}

// SameElem reports whether two element types are the same type: structs by
// identity of their declaration (name and layout), everything else
// structurally (aliases are resolved before this point).
func SameElem(a, b mir2.Ty) bool {
	if a == b {
		return true
	}
	return ElemCanon(a) == ElemCanon(b)
}
