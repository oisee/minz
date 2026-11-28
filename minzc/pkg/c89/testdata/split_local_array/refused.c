typedef unsigned char u8; typedef unsigned short u16; typedef signed char i8;
volatile u8 VG; u8 TK;
void tick(void) { TK = (u8)(TK + 3u); }
u16 f(u16 a0, u16 a1) {
  u16 v0 = 7;
  u8 v1 = 3;
  u8 v2 = 9;
  u8 k0 = 2;
  u16 la[8];
  la[1] = 5;
  VG = 0;
  while (tick(), k0--) {
  }
  if ((unsigned)(i8)a0 * 1u) {
    la[1] = 0;
    a0 = (u8)(1 ? v2 : 0);
    VG = (u8)v1;
  }
  return (u16)(((short)a1 <= 0 ? v0 : a1) + la[1] + a0);
}
// assert f(1, 2) == 11 via z80
