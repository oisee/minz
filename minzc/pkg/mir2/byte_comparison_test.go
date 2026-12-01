package mir2

import "testing"

// byteComparison is genCmp's width test: an unsigned compare (no SrcTy) is a
// byte compare only when both stored values are bytes. A u16 constant 255 is
// one; 256 is not (CP would take its low byte, 0).
func TestByteComparisonOperandWidths(t *testing.T) {
	info := map[Reg]RegInfo{1: {Ty: TyU8}, 2: {Ty: TyU16}, 3: {Ty: TyU16}, 4: {Ty: TyU16}, 5: {Ty: TyU8}, 6: {Ty: TyI16}}
	consts := map[Reg]int64{3: 255, 4: 256, 5: -1, 6: -1}
	for _, tc := range []struct {
		lhs, rhs Reg
		srcTy    Ty
		want     bool
	}{
		{1, 1, nil, true},
		{1, 2, nil, false},   // u8 vs u16 register
		{1, 3, nil, true},    // u16 constant 255
		{4, 1, nil, false},   // u16 constant 256 on the left
		{1, 4, nil, false},   // and on the right
		{1, 5, nil, true},    // u8 constant -1 is stored as 255
		{1, 6, nil, false},   // i16 constant -1 is stored as 65535
		{1, 4, TyI8, true},   // SrcTy is the comparison width
		{1, 1, TyI16, false}, // likewise
	} {
		inst := &Inst{Op: OpCmp, Dst: 9, Src: [2]Reg{tc.lhs, tc.rhs}, Ty: TyBool, SrcTy: tc.srcTy, Cond: CmpUlt}
		if got := byteComparison(inst, info, consts, regWidth); got != tc.want {
			t.Errorf("cmp r%d, r%d (SrcTy %v): byte=%t, want %t", tc.lhs, tc.rhs, tc.srcTy, got, tc.want)
		}
	}
}
