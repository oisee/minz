typedef unsigned char u8; typedef unsigned short u16; typedef signed char i8; typedef short i16;
u16 w(u16 x) { return (u16)(x * 2u + 1u); }
u16 s(i16 x) { return (u16)(x * 5); }
u16 add_a(i8 a0, u8 a1, u8 sel) {
  u16 k0 = 3;
  do { a1 = (u8)(a1 + 1u); } while (--k0);
  a1 = (u8)(a1 - 3u);
  if (sel) return (u16)((u16)a1 + (u16)a1);
  a0 = (i8)a1;
  { u16 k1; u16 acc = 0; for (k1 = 0; k1 < 2; k1++) acc = (u16)(acc + (u16)(i16)((i16)a0 + 3)); return acc; }
}
u16 add_b(u8 a1) { i8 a0 = (i8)a1; return (u16)((u16)((u16)a1 + (u16)a1) * 3u + (u16)(i16)((i16)a0 + 3)); }
u16 sub_a(i8 a0, u8 a1, u8 sel) {
  u16 k0 = 3;
  do { a1 = (u8)(a1 + 1u); } while (--k0);
  a1 = (u8)(a1 - 3u);
  if (sel) return (u16)((u16)a1 - 7u);
  a0 = (i8)a1;
  { u16 k1; u16 acc = 0; for (k1 = 0; k1 < 2; k1++) acc = (u16)(acc + (u16)(i16)((i16)a0 - 5)); return acc; }
}
u16 sub_b(u8 a1) { i8 a0 = (i8)a1; return (u16)((u16)((u16)a1 - 7u) * 3u + (u16)(i16)((i16)a0 - 5)); }
u16 mul_a(i8 a0, u8 a1, u8 sel) {
  u16 k0 = 3;
  do { a1 = (u8)(a1 + 1u); } while (--k0);
  a1 = (u8)(a1 - 3u);
  if (sel) return (u16)((unsigned)(u16)a1 * (unsigned)(u16)a1);
  a0 = (i8)a1;
  { u16 k1; u16 acc = 0; for (k1 = 0; k1 < 2; k1++) acc = (u16)(acc + (u16)(i16)((i16)a0 * 3)); return acc; }
}
u16 mul_b(u8 a1) { i8 a0 = (i8)a1; return (u16)((u16)((unsigned)(u16)a1 * (unsigned)(u16)a1) * 3u + (u16)(i16)((i16)a0 * 3)); }
u16 cmp_a(i8 a0, u8 a1, u8 sel) {
  u16 k0 = 3;
  do { a1 = (u8)(a1 + 1u); } while (--k0);
  a1 = (u8)(a1 - 3u);
  if (sel) return (u16)((u16)a1 > 200u);
  a0 = (i8)a1;
  { u16 k1; u16 acc = 0; for (k1 = 0; k1 < 2; k1++) acc = (u16)(acc + (u16)((i16)a0 < 0)); return acc; }
}
u16 cmp_b(u8 a1) { i8 a0 = (i8)a1; return (u16)((u16)((u16)a1 > 200u) * 3u + (u16)((i16)a0 < 0)); }
u16 shl_a(i8 a0, u8 a1, u8 sel) {
  u16 k0 = 3;
  do { a1 = (u8)(a1 + 1u); } while (--k0);
  a1 = (u8)(a1 - 3u);
  if (sel) return (u16)((u16)a1 << 3);
  a0 = (i8)a1;
  { u16 k1; u16 acc = 0; for (k1 = 0; k1 < 2; k1++) acc = (u16)(acc + (u16)(i16)((i16)a0 >> 2)); return acc; }
}
u16 shl_b(u8 a1) { i8 a0 = (i8)a1; return (u16)((u16)((u16)a1 << 3) * 3u + (u16)(i16)((i16)a0 >> 2)); }
u16 shr_a(i8 a0, u8 a1, u8 sel) {
  u16 k0 = 3;
  do { a1 = (u8)(a1 + 1u); } while (--k0);
  a1 = (u8)(a1 - 3u);
  if (sel) return (u16)((u16)a1 >> 3);
  a0 = (i8)a1;
  { u16 k1; u16 acc = 0; for (k1 = 0; k1 < 2; k1++) acc = (u16)(acc + (u16)(i16)((i16)a0 >> 1)); return acc; }
}
u16 shr_b(u8 a1) { i8 a0 = (i8)a1; return (u16)((u16)((u16)a1 >> 3) * 3u + (u16)(i16)((i16)a0 >> 1)); }
u16 div_a(i8 a0, u8 a1, u8 sel) {
  u16 k0 = 3;
  do { a1 = (u8)(a1 + 1u); } while (--k0);
  a1 = (u8)(a1 - 3u);
  if (sel) return (u16)((u16)a1 / 3u);
  a0 = (i8)a1;
  { u16 k1; u16 acc = 0; for (k1 = 0; k1 < 2; k1++) acc = (u16)(acc + (u16)(i16)((i16)a0 / 3)); return acc; }
}
u16 div_b(u8 a1) { i8 a0 = (i8)a1; return (u16)((u16)((u16)a1 / 3u) * 3u + (u16)(i16)((i16)a0 / 3)); }
u16 mod_a(i8 a0, u8 a1, u8 sel) {
  u16 k0 = 3;
  do { a1 = (u8)(a1 + 1u); } while (--k0);
  a1 = (u8)(a1 - 3u);
  if (sel) return (u16)((u16)a1 % 7u);
  a0 = (i8)a1;
  { u16 k1; u16 acc = 0; for (k1 = 0; k1 < 2; k1++) acc = (u16)(acc + (u16)(i16)((i16)a0 % 7)); return acc; }
}
u16 mod_b(u8 a1) { i8 a0 = (i8)a1; return (u16)((u16)((u16)a1 % 7u) * 3u + (u16)(i16)((i16)a0 % 7)); }
u16 arg_a(i8 a0, u8 a1, u8 sel) {
  u16 k0 = 3;
  do { a1 = (u8)(a1 + 1u); } while (--k0);
  a1 = (u8)(a1 - 3u);
  if (sel) return w(a1);
  a0 = (i8)a1;
  { u16 k1; u16 acc = 0; for (k1 = 0; k1 < 2; k1++) acc = (u16)(acc + s(a0)); return acc; }
}
u16 arg_b(u8 a1) { i8 a0 = (i8)a1; return (u16)(w(a1) * 3u + s(a0)); }
// assert add_a(0, 128, 1) == 256 via z80
// assert add_a(0, 128, 0) == 65286 via z80
// assert add_b(128) == 643 via z80
// assert add_a(0, 129, 1) == 258 via z80
// assert add_a(0, 129, 0) == 65288 via z80
// assert add_b(129) == 650 via z80
// assert add_a(0, 200, 1) == 400 via z80
// assert add_a(0, 200, 0) == 65430 via z80
// assert add_b(200) == 1147 via z80
// assert add_a(0, 201, 1) == 402 via z80
// assert add_a(0, 201, 0) == 65432 via z80
// assert add_b(201) == 1154 via z80
// assert add_a(0, 254, 1) == 508 via z80
// assert add_a(0, 254, 0) == 2 via z80
// assert add_b(254) == 1525 via z80
// assert add_a(0, 255, 1) == 510 via z80
// assert add_a(0, 255, 0) == 4 via z80
// assert add_b(255) == 1532 via z80
// assert add_a(0, 5, 1) == 10 via z80
// assert add_a(0, 5, 0) == 16 via z80
// assert add_b(5) == 38 via z80
// assert sub_a(0, 128, 1) == 121 via z80
// assert sub_a(0, 128, 0) == 65270 via z80
// assert sub_b(128) == 230 via z80
// assert sub_a(0, 129, 1) == 122 via z80
// assert sub_a(0, 129, 0) == 65272 via z80
// assert sub_b(129) == 234 via z80
// assert sub_a(0, 200, 1) == 193 via z80
// assert sub_a(0, 200, 0) == 65414 via z80
// assert sub_b(200) == 518 via z80
// assert sub_a(0, 201, 1) == 194 via z80
// assert sub_a(0, 201, 0) == 65416 via z80
// assert sub_b(201) == 522 via z80
// assert sub_a(0, 254, 1) == 247 via z80
// assert sub_a(0, 254, 0) == 65522 via z80
// assert sub_b(254) == 734 via z80
// assert sub_a(0, 255, 1) == 248 via z80
// assert sub_a(0, 255, 0) == 65524 via z80
// assert sub_b(255) == 738 via z80
// assert sub_a(0, 5, 1) == 65534 via z80
// assert sub_a(0, 5, 0) == 0 via z80
// assert sub_b(5) == 65530 via z80
// assert mul_a(0, 128, 1) == 16384 via z80
// assert mul_a(0, 128, 0) == 64768 via z80
// assert mul_b(128) == 48768 via z80
// assert mul_a(0, 129, 1) == 16641 via z80
// assert mul_a(0, 129, 0) == 64774 via z80
// assert mul_b(129) == 49542 via z80
// assert mul_a(0, 200, 1) == 40000 via z80
// assert mul_a(0, 200, 0) == 65200 via z80
// assert mul_b(200) == 54296 via z80
// assert mul_a(0, 201, 1) == 40401 via z80
// assert mul_a(0, 201, 0) == 65206 via z80
// assert mul_b(201) == 55502 via z80
// assert mul_a(0, 254, 1) == 64516 via z80
// assert mul_a(0, 254, 0) == 65524 via z80
// assert mul_b(254) == 62470 via z80
// assert mul_a(0, 255, 1) == 65025 via z80
// assert mul_a(0, 255, 0) == 65530 via z80
// assert mul_b(255) == 64000 via z80
// assert mul_a(0, 5, 1) == 25 via z80
// assert mul_a(0, 5, 0) == 30 via z80
// assert mul_b(5) == 90 via z80
// assert cmp_a(0, 128, 1) == 0 via z80
// assert cmp_a(0, 128, 0) == 2 via z80
// assert cmp_b(128) == 1 via z80
// assert cmp_a(0, 129, 1) == 0 via z80
// assert cmp_a(0, 129, 0) == 2 via z80
// assert cmp_b(129) == 1 via z80
// assert cmp_a(0, 200, 1) == 0 via z80
// assert cmp_a(0, 200, 0) == 2 via z80
// assert cmp_b(200) == 1 via z80
// assert cmp_a(0, 201, 1) == 1 via z80
// assert cmp_a(0, 201, 0) == 2 via z80
// assert cmp_b(201) == 4 via z80
// assert cmp_a(0, 254, 1) == 1 via z80
// assert cmp_a(0, 254, 0) == 2 via z80
// assert cmp_b(254) == 4 via z80
// assert cmp_a(0, 255, 1) == 1 via z80
// assert cmp_a(0, 255, 0) == 2 via z80
// assert cmp_b(255) == 4 via z80
// assert cmp_a(0, 5, 1) == 0 via z80
// assert cmp_a(0, 5, 0) == 0 via z80
// assert cmp_b(5) == 0 via z80
// assert shl_a(0, 128, 1) == 1024 via z80
// assert shl_a(0, 128, 0) == 65472 via z80
// assert shl_b(128) == 3040 via z80
// assert shl_a(0, 129, 1) == 1032 via z80
// assert shl_a(0, 129, 0) == 65472 via z80
// assert shl_b(129) == 3064 via z80
// assert shl_a(0, 200, 1) == 1600 via z80
// assert shl_a(0, 200, 0) == 65508 via z80
// assert shl_b(200) == 4786 via z80
// assert shl_a(0, 201, 1) == 1608 via z80
// assert shl_a(0, 201, 0) == 65508 via z80
// assert shl_b(201) == 4810 via z80
// assert shl_a(0, 254, 1) == 2032 via z80
// assert shl_a(0, 254, 0) == 65534 via z80
// assert shl_b(254) == 6095 via z80
// assert shl_a(0, 255, 1) == 2040 via z80
// assert shl_a(0, 255, 0) == 65534 via z80
// assert shl_b(255) == 6119 via z80
// assert shl_a(0, 5, 1) == 40 via z80
// assert shl_a(0, 5, 0) == 2 via z80
// assert shl_b(5) == 121 via z80
// assert shr_a(0, 128, 1) == 16 via z80
// assert shr_a(0, 128, 0) == 65408 via z80
// assert shr_b(128) == 65520 via z80
// assert shr_a(0, 129, 1) == 16 via z80
// assert shr_a(0, 129, 0) == 65408 via z80
// assert shr_b(129) == 65520 via z80
// assert shr_a(0, 200, 1) == 25 via z80
// assert shr_a(0, 200, 0) == 65480 via z80
// assert shr_b(200) == 47 via z80
// assert shr_a(0, 201, 1) == 25 via z80
// assert shr_a(0, 201, 0) == 65480 via z80
// assert shr_b(201) == 47 via z80
// assert shr_a(0, 254, 1) == 31 via z80
// assert shr_a(0, 254, 0) == 65534 via z80
// assert shr_b(254) == 92 via z80
// assert shr_a(0, 255, 1) == 31 via z80
// assert shr_a(0, 255, 0) == 65534 via z80
// assert shr_b(255) == 92 via z80
// assert shr_a(0, 5, 1) == 0 via z80
// assert shr_a(0, 5, 0) == 4 via z80
// assert shr_b(5) == 2 via z80
// assert div_a(0, 128, 1) == 42 via z80
// assert div_a(0, 128, 0) == 65452 via z80
// assert div_b(128) == 84 via z80
// assert div_a(0, 129, 1) == 43 via z80
// assert div_a(0, 129, 0) == 65452 via z80
// assert div_b(129) == 87 via z80
// assert div_a(0, 200, 1) == 66 via z80
// assert div_a(0, 200, 0) == 65500 via z80
// assert div_b(200) == 180 via z80
// assert div_a(0, 201, 1) == 67 via z80
// assert div_a(0, 201, 0) == 65500 via z80
// assert div_b(201) == 183 via z80
// assert div_a(0, 254, 1) == 84 via z80
// assert div_a(0, 254, 0) == 0 via z80
// assert div_b(254) == 252 via z80
// assert div_a(0, 255, 1) == 85 via z80
// assert div_a(0, 255, 0) == 0 via z80
// assert div_b(255) == 255 via z80
// assert div_a(0, 5, 1) == 1 via z80
// assert div_a(0, 5, 0) == 2 via z80
// assert div_b(5) == 4 via z80
// assert mod_a(0, 128, 1) == 2 via z80
// assert mod_a(0, 128, 0) == 65532 via z80
// assert mod_b(128) == 4 via z80
// assert mod_a(0, 129, 1) == 3 via z80
// assert mod_a(0, 129, 0) == 65534 via z80
// assert mod_b(129) == 8 via z80
// assert mod_a(0, 200, 1) == 4 via z80
// assert mod_a(0, 200, 0) == 0 via z80
// assert mod_b(200) == 12 via z80
// assert mod_a(0, 201, 1) == 5 via z80
// assert mod_a(0, 201, 0) == 65524 via z80
// assert mod_b(201) == 9 via z80
// assert mod_a(0, 254, 1) == 2 via z80
// assert mod_a(0, 254, 0) == 65532 via z80
// assert mod_b(254) == 4 via z80
// assert mod_a(0, 255, 1) == 3 via z80
// assert mod_a(0, 255, 0) == 65534 via z80
// assert mod_b(255) == 8 via z80
// assert mod_a(0, 5, 1) == 5 via z80
// assert mod_a(0, 5, 0) == 10 via z80
// assert mod_b(5) == 20 via z80
// assert arg_a(0, 128, 1) == 257 via z80
// assert arg_a(0, 128, 0) == 64256 via z80
// assert arg_b(128) == 131 via z80
// assert arg_a(0, 129, 1) == 259 via z80
// assert arg_a(0, 129, 0) == 64266 via z80
// assert arg_b(129) == 142 via z80
// assert arg_a(0, 200, 1) == 401 via z80
// assert arg_a(0, 200, 0) == 64976 via z80
// assert arg_b(200) == 923 via z80
// assert arg_a(0, 201, 1) == 403 via z80
// assert arg_a(0, 201, 0) == 64986 via z80
// assert arg_b(201) == 934 via z80
// assert arg_a(0, 254, 1) == 509 via z80
// assert arg_a(0, 254, 0) == 65516 via z80
// assert arg_b(254) == 1517 via z80
// assert arg_a(0, 255, 1) == 511 via z80
// assert arg_a(0, 255, 0) == 65526 via z80
// assert arg_b(255) == 1528 via z80
// assert arg_a(0, 5, 1) == 11 via z80
// assert arg_a(0, 5, 0) == 50 via z80
// assert arg_b(5) == 58 via z80
