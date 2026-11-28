typedef unsigned char u8; typedef unsigned short u16; typedef signed char i8; typedef short i16;
u16 t1(i8 a0, u8 a1) {
  u8 v1;
  u16 k0;
  u16 k1;
  u16 s = 0;
  v1 = (u8)(255 & (u8)(u16)a0);
  k0 = 3;
  do {
    a1 = (u8)(230 - (u8)k0);
  } while (--k0);
  if ((i16)a1 > 200) return (u16)((unsigned)(u16)a1 * (unsigned)(u16)a1);
  a0 = (i8)a1;
  switch ((unsigned)v1 & (unsigned)v1) {
  case 255:
    for (k1 = 2; k1 < 7; k1++) {
      switch ((unsigned)a0 & (unsigned)a0) {
      case 0:
        s++;
        break;
      }
    }
  }
  return s;
}
// assert t1(-1, 0) == 52441 via z80
