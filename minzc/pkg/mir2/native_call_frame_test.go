package mir2

import (
	"strings"
	"testing"
)

func TestNativeCallSnapshotOptionalEmission(t *testing.T) {
	emit := func(capture bool) (string, []NativeCallFrameSnapshot) {
		var b strings.Builder
		records := []NativeCallFrameSnapshot{}
		g := &z80cg{sb: &b, fn: &Func{Name: "f", Blocks: []*Block{{Label: "entry"}}}}
		if capture {
			g.nativeCallFrameSink = &records
		}
		// A byte result in A for C with BC saved after AF (pushed later,
		// popped earlier). With AF pushed first the result would simply be
		// written after POP BC (TestPickupByteResultAfterItsPairPop); here
		// POP AF comes first and would overwrite it, so the stack-image
		// fallback, whose snapshot this test captures, is required.
		g.pickupCallResults([]parallelCopy{{srcName: "A", dstName: "C", ty: TyU8}}, []string{"BC", "DE", "HL", "AF"}, false)
		return b.String(), records
	}
	plain, _ := emit(false)
	captured, records := emit(true)
	if len(records) != 1 || len(records[0].Instructions) != 19 {
		t.Fatal("missing fallback snapshot")
	}
	if e := CheckNativeCallFrameMarkers(captured, records); e != nil {
		t.Fatal(e)
	}
	lines := strings.Split(captured, "\n")
	for j, l := range lines {
		lines[j] = strings.SplitN(l, " ; @minz-call-frame:", 2)[0]
	}
	if strings.Join(lines, "\n") != plain {
		t.Fatal("optional capture changed instruction text")
	}
	for _, s := range []string{strings.Replace(captured, "@minz-call-frame:", "@lost:", 1), captured + "; @minz-call-frame:orphan\n", captured + "; @minz-call-frame:" + records[0].Instructions[0].ID + "\n"} {
		if e := CheckNativeCallFrameMarkers(s, records); e == nil {
			t.Fatal("lost/duplicate/orphan accepted")
		}
	}
}

// TestPickupByteResultAfterItsPairPop: a byte result in A whose destination
// lies in a saved pair pushed after AF is written right after that pair is
// popped; only POP AF writes A, and it comes off the stack later. This used
// to go through the IX stack-image frame (19 instructions).
func TestPickupByteResultAfterItsPairPop(t *testing.T) {
	var b strings.Builder
	g := &z80cg{sb: &b, fn: &Func{Name: "f", Blocks: []*Block{{Label: "entry"}}}}
	g.pickupCallResults([]parallelCopy{{srcName: "A", dstName: "C", ty: TyU8}}, []string{"AF", "BC", "DE", "HL"}, false)
	want := "    POP HL\n    POP DE\n    POP BC\n    LD C, A\n    POP AF\n"
	if b.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", b.String(), want)
	}
}
