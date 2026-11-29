package pipeline

import (
	"fmt"
	"strings"
	"testing"
)

// TestEZ80LoopAwareAllocation runs loop shapes whose allocation the W39 cost
// terms change (frequency weights, copy-affinity edges, call-crossing costs
// from the callees' proven writes) on the eZ80 emulator with poisoned
// registers, in both profiles: nested and multi-latch loops (continue), a
// loop around calls of functions that do and do not write the loop's
// registers, a recursive callee, and the byte CRC/popcount kernels.
func TestEZ80LoopAwareAllocation(t *testing.T) {
	src := `unsigned char vals[16] = {1, 200, 3, 77, 128, 255, 0, 9, 17, 66, 129, 5, 250, 33, 64, 2};
unsigned char crc8(unsigned char n) {
    unsigned char crc = 0, i, bit;
    for (i = 0; i < n; i++) {
        crc ^= vals[i];
        for (bit = 0; bit < 8; bit++) {
            if (crc & 128) crc = (crc << 1) ^ 7;
            else crc = crc << 1;
        }
    }
    return crc;
}
unsigned short popcount(unsigned char n) {
    unsigned char i, bit, v;
    unsigned short count = 0;
    for (i = 0; i < n; i++) {
        v = vals[i];
        for (bit = 0; bit < 8; bit++) { count += v & 1; v = v >> 1; }
    }
    return count;
}
unsigned short skips(unsigned short n) {
    unsigned short i, j, s = 0;
    for (i = 0; i < n; i++) {
        if ((i & 3) == 1) continue;
        for (j = 0; j < i; j++) {
            if (j == 5) continue;
            s += i ^ j;
        }
    }
    return s;
}
unsigned short g;
unsigned short touch(unsigned short x) { g += x; return x + 1; }
unsigned short heavy(unsigned short x, unsigned short y) {
    unsigned short k, r = 0;
    for (k = 0; k < y; k++) r += (x ^ k) + (r >> 3);
    return r;
}
unsigned short fact(unsigned short n) { return n < 2 ? 1 : n * fact(n - 1); }
unsigned short calls(unsigned short n) {
    unsigned short i, a = 3, b = 5, c = 7;
    for (i = 0; i < n; i++) {
        a += touch(i);
        b ^= heavy(a, 3);
        c += fact(i & 3) + a;
    }
    return a + b + c + g;
}
`
	vals := []int{1, 200, 3, 77, 128, 255, 0, 9, 17, 66, 129, 5, 250, 33, 64, 2}
	var b strings.Builder
	b.WriteString(src)
	for _, n := range []int{0, 1, 5, 16} {
		crc := 0
		count := 0
		for i := 0; i < n; i++ {
			crc ^= vals[i]
			for bit := 0; bit < 8; bit++ {
				if crc&128 != 0 {
					crc = (crc<<1 ^ 7) & 0xFF
				} else {
					crc = crc << 1 & 0xFF
				}
			}
			for v := vals[i]; v != 0; v >>= 1 {
				count += v & 1
			}
		}
		fmt.Fprintf(&b, "// assert crc8(%d) == %d\n// assert popcount(%d) == %d\n", n, crc, n, count)
	}
	for _, n := range []int{0, 2, 9, 40} {
		s := 0
		for i := 0; i < n; i++ {
			if i&3 == 1 {
				continue
			}
			for j := 0; j < i; j++ {
				if j != 5 {
					s += i ^ j
				}
			}
		}
		fmt.Fprintf(&b, "// assert skips(%d) == %d\n", n, s&0xFFFF)
	}
	fact := func(n int) int {
		r := 1
		for k := 2; k <= n; k++ {
			r *= k
		}
		return r
	}
	// calls() is asserted once: g starts at 0 and only calls() changes it.
	{
		n, g, a, bb, c := 11, 0, 3, 5, 7
		for i := 0; i < n; i++ {
			g = (g + i) & 0xFFFF
			a = (a + i + 1) & 0xFFFF
			bb ^= heavyRef(a, 3)
			c = (c + fact(i&3) + a) & 0xFFFF
		}
		fmt.Fprintf(&b, "// assert calls(%d) == %d\n", n, (a+bb+c+g)&0xFFFF)
	}
	b.WriteString("// assert fact(7) == 5040\n// assert heavy(1000, 9) == " + fmt.Sprint(heavyRef(1000, 9)) + "\n")
	runEZ80Native(t, "loop_aware_alloc.c", b.String())
}

func heavyRef(x, y int) int {
	r := 0
	for k := 0; k < y; k++ {
		r = (r + (x ^ k) + (r >> 3)) & 0xFFFF
	}
	return r
}
