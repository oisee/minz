typedef unsigned char u8; typedef unsigned short u16; typedef signed char i8; typedef short i16;
struct S { u8 a; u16 b; i8 c; };
u8 ga[8]; u16 gw[8]; i16 gi[8]; struct S gs[4]; u16 G0; u16 G1; i16 GS0; volatile u8 VG; u16 *pg = &G0; u8 TK;
void init(void) { u8 k; for (k = 0; k < 8; k++) { ga[k] = (u8)(k * 37u + 5u); gw[k] = (u16)(k * 4099u + 3u); gi[k] = (i16)(k * 9000u + 11u); } for (k = 0; k < 4; k++) { gs[k].a = (u8)(k + 1u); gs[k].b = (u16)(k * 300u); gs[k].c = (i8)(k * 50u); } G0 = 1234; G1 = 60000u; GS0 = (i16)(-5); VG = 0; TK = 0; pg = &G0; }
void tick(void) { TK = (u8)(TK + 3u); G1 = (u16)(G1 + TK); }
u8 bump(u8 x) { TK = (u8)(TK + 1u); G0 = (u16)(G0 + x); return (u8)(x & 1u); }
u8 h0(u16 a0, u16 a1, i16 a2) {
  u16 l0 = (u16)a2;
  u8 l1 = (u8)((u8)((u8)a2 >> 3) - (u8)l0);
  l1 = (u8)(!(u8)(l1 | 1));
  l1 = l1;
  return (u8)((u8)((unsigned)(u8)a0 * (unsigned)127) - (u8)(125 ^ l1));
}
u16 t0(u8 a0, u16 a1) {
  u16 v0;
  u8 v1;
  u8 v2;
  u8 k0;
  u8 *pt0; u16 *qt0; struct S *spt0; u16 lat0[8];
  init();
  { u8 k_t0; for (k_t0 = 0; k_t0 < 8; k_t0++) lat0[k_t0] = (u16)(k_t0 * 1000u + 7u); }
  pt0 = ga; qt0 = gw; spt0 = gs; (void)pt0; (void)qt0; (void)spt0;
  v0 = (u16)((unsigned)(u16)((u16)GS0 >= a1) | (unsigned)(u16)((unsigned)2 << 15));
  v1 = (u8)((u8)gs[((v0) & 7) & 3].a >> ((u8)(255 + (u8)ga[(u16)((u16)a1 & 7u)]) & 7));
  v2 = (u8)(~(u8)(v1 >> 6));
  ga[(u8)((u8)v2 % 8)] = (u8)(0u - (unsigned)(u8)v0);
  VG = (u8)(u8)(i8)gi[(a1) & 7];
  VG = (u8)(VG + 1);
  a0 = (u8)((unsigned)a0 + VG);
  k0 = 4;
  while ((tick(), k0--)) {
    v1 = (u8)((unsigned)v1 + (unsigned)(u8)G0);
  }
  if ((i8)((unsigned)(i8)a0 * (unsigned)1)) {
    lat0[1] = (u16)((u16)a0 + (u16)((unsigned)(u16)gi[(a1) & 7] ^ (unsigned)a1));
    a0 = (u8)((unsigned)a0 + (unsigned)(u8)(!(65535u >= (u16)GS0) ? v2 : (u8)(a0 - 127)));
    VG = (u8)v1;
    VG = (u8)(VG + 1);
    a1 = (u16)((unsigned)a1 + VG);
    a1 = (u16)((u16)h0((u16)((u16)*pg == (u16)gw[(a0) & 7]), (u16)((unsigned)(u16)a0 * (unsigned)(u16)v2), (i16)(a1 >= (u16)gi[3])) + (u16)((u16)v2 / (u16)(a0 | 1)));
  } else {
    a1 = (u16)((unsigned)v0 * (unsigned)65534u);
    VG = (u8)(u8)gs[((u16)((u16)a0 & 7u)) & 3].b;
    VG = (u8)(VG + 1);
    v0 = (u16)((unsigned)v0 + VG);
  }
  a1 &= (u16)((u16)((unsigned)a1 & (unsigned)21849) == 2);
  return (u16)((unsigned)(u16)(v0 + v0) * (unsigned)(u16)((i16)a1 <= (i16)(-31134) ? v0 : a1));
}
u16 t1(i16 a0, u16 a1, u8 a2) {
  i16 v0;
  i16 v1;
  u16 v2;
  u8 k0;
  u8 k1;
  u8 k2;
  u8 k3;
  u16 k4;
  u8 k5;
  u8 k6;
  u8 *pt1; u16 *qt1; struct S *spt1; u16 lat1[8];
  init();
  { u8 k_t1; for (k_t1 = 0; k_t1 < 8; k_t1++) lat1[k_t1] = (u16)(k_t1 * 1000u + 7u); }
  pt1 = ga; qt1 = gw; spt1 = gs; (void)pt1; (void)qt1; (void)spt1;
  v0 = (i16)((unsigned)(i16)((unsigned)(i16)gw[(a0) & 7] << (h0((u16)a0, (u16)((u16)a0 ^ 42345u), (i16)(-12560)) & 15)) - (unsigned)(i16)((i16)gi[(a1) & 7] <= (i16)(-20481)));
  v1 = (i16)gs[((a0) & 7) & 3].a;
  v2 = (u16)ga[5];
  ga[(u16)((u16)a2 & 7u)] = a2;
  k1 = 7; k0 = 0;
  while (k0 < k1) {
    k2 = (u8)(((u8)((unsigned)127 - (unsigned)(u8)gs[(1) & 3].c) & 3) + 1);
    do {
      lat1[(a0) & 7] = (u16)(0u - (unsigned)(u16)((u16)gi[(v1) & 7] % (u16)(2 | 1u)));
      a0 = (i16)((unsigned)a0 | (unsigned)(i16)(!(i16)(-32767-1)));
      lat1[(u8)((u8)v2 % 8)] = (u16)((unsigned)a1 * (unsigned)65534u);
      a2 = (u8)((u8)((u16)gs[(3) & 3].b > 8) >> ((u8)((unsigned)(u8)gw[(u16)((u16)v2 & 7u)] * (unsigned)246) & 7));
      v2 = (u16)(13 & (u16)gs[((u16)((u16)a1 & 7u)) & 3].a);
      VG = (u8)(u8)(h0((u16)(u16)G1, (u16)(a1 <= 5816), (i16)(0u - (unsigned)(i16)h0((u16)((u16)a2 == v2 ? (u16)gs[((u16)((u16)v0 & 7u)) & 3].c : 2), (u16)((u16)*pg >> (74 & 15)), (i16)gi[(u16)((u16)k2 & 7u)]))) & h0((u16)(u8)gs[((u8)((u8)v0 % 8)) & 3].b, (u16)(v2 > 7), (i16)(i8)a1));
      VG = (u8)(VG + 1);
      v0 = (i16)((unsigned)v0 + VG);
    } while (--k2);
    if (a2 < a2) k1--;
    k0++;
  }
  pt1 = ga; qt1 = &gw[0];
  for (k3 = 0; k3 < 1; k3++) { *qt1 = (u16)(*qt1 + *pt1++); qt1--; }
  k4 = 4;
  while ((tick(), k4--)) {
    v0 = (i16)((u16)ga[(u16)((u16)a1 & 7u)] != (u16)v0 ? (i16)*pg : (i16)((i16)ga[(u16)((u16)k4 & 7u)] / (i16)(-((a2 & 63) + 2))));
    pt1 = ga; qt1 = &gw[3];
    for (k5 = 0; k5 < 4; k5++) { *qt1 = (u16)(*qt1 + *pt1++); qt1--; }
    if (((u8)ga[1] < 9) && (6 >= k4)) {
      if (!(a2 < 1)) break;
      v0 = (i16)((unsigned)(i16)v2 - (unsigned)(i16)((i16)*pg >> 7));
      switch ((u16)(a1 & 7)) {
      case 5:
        a0 = (i16)(-1);
        break;
      case 0:
        pt1 = &ga[4];
        for (k6 = 0; k6 < 4; k6++) { *pt1 = (u8)(*pt1 + (u8)((unsigned)(u8)v0 * (unsigned)(u8)gw[(u16)((u16)k4 & 7u)])); pt1++; }
        break;
      case 1:
        if (((i8)v2 != (i8)(-1)) || ((i16)VG > v0)) goto out;
        break;
      default:
        v1 = (i16)(127 == (u16)gw[(u8)((u8)a1 % 8)]);
        ga[(u16)((u16)v1 & 7u)] = a2;
        break;
      case 3:
        ga[5] = 128;
        if ((i8)gi[(u16)((u16)v0 & 7u)] != (i8)v2) break;
      }
      v2 -= (u16)((u16)ga[(u8)((u8)a0 % 8)] - (u16)gi[(u16)((u16)a2 & 7u)]);
    } else {
      VG = (u8)(u8)(138 > a2 ? (u8)gw[(u16)((u16)k4 & 7u)] : (u8)a1);
      VG = (u8)(VG + 1);
      a0 = (i16)((unsigned)a0 + VG);
      ga[(a1) & 7] = (u8)((u8)((unsigned)a2 * (unsigned)0) / (u8)((u8)((unsigned)a2 * (unsigned)a2) | 1));
    }
  }
out:
  return (u16)30;
}
volatile u16 AV[37] = {254u, 14931u, 1u, 50284u, 127u, 24531u, 2u, 127u, 140u, 128u, 254u, 5074u, 139u, 256u, 126u, 33237u, 65534u, 127u, 127u, 2633u, 127u, 248u, 127u, 255u, 37u, 65534u, 256u, 255u, 1u, 0u, 84u, 65535u, 33985u, 255u, 27339u, 1923u, 21u};
u16 run(void) {
  u16 h = 0;
  h = (u16)(h * 31u + (u16)t0(AV[0], AV[1]));
  h = (u16)(h * 31u + (u16)t0(AV[2], AV[3]));
  h = (u16)(h * 31u + (u16)t0(AV[4], AV[5]));
  h = (u16)(h * 31u + (u16)t0(AV[6], AV[7]));
  h = (u16)(h * 31u + (u16)t0(AV[8], AV[9]));
  h = (u16)(h * 31u + (u16)t0(AV[10], AV[11]));
  h = (u16)(h * 31u + (u16)t0(AV[12], AV[13]));
  h = (u16)(h * 31u + (u16)t0(AV[14], AV[15]));
  h = (u16)(h * 31u + (u16)t1(AV[16], AV[17], AV[18]));
  h = (u16)(h * 31u + (u16)t1(AV[19], AV[20], AV[21]));
  h = (u16)(h * 31u + (u16)t1(AV[22], AV[23], AV[24]));
  h = (u16)(h * 31u + (u16)t1(AV[25], AV[26], AV[27]));
  h = (u16)(h * 31u + (u16)t1(AV[28], AV[29], AV[30]));
  h = (u16)(h * 31u + (u16)t1(AV[31], AV[32], AV[33]));
  h = (u16)(h * 31u + (u16)t1(AV[34], AV[35], AV[36]));
  return h;
}
// assert run() == 11486 via z80
