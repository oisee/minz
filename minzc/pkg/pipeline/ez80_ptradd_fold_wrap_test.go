package pipeline

import "testing"

// sym + (i + k) with a 16-bit i + k that wraps must address sym + 0 in ADL:
// the folded form (sym+k) + i read sym+0x10000 (wrong code).
func TestEZ80PtrAddConstantFoldWraps(t *testing.T) {
	src := `global arr: [u8; 4] = [7, 8, 9, 10]
global gi: u16 = 0

fun at1(i: u16) -> u8 {
    return arr[i + 1]
}

fun probe() -> u8 {
    gi = 65535
    return at1(gi)
}

fun probe2() -> u8 {
    gi = 1
    return at1(gi)
}

assert probe() == 7
assert probe2() == 9
`
	runEZ80Native(t, "ptradd_fold_wrap.nanz", src)
}
