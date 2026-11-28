typedef unsigned char u8; typedef unsigned short u16;
u16 T;
void f(u8 k) { T = (u16)(T * 3u + k); }
u8 fv(u8 k, u8 v) { T = (u16)(T * 3u + k); return v; }
u16 use2(u16 a, u16 b) { return (u16)(a * 10u + b); }
u16 c_stmt(void) { T = 0; f(1), f(2), f(3); return T; }
u16 c_init(u8 n) { T = 0; { u16 x = (f(1), f(2), n); return (u16)(x * 1000u + T); } }
u16 c_arg(u8 n) { T = 0; return (u16)(use2((f(1), n), 3) + T * 100u); }
u16 c_if(u8 n) { T = 0; if ((f(1), n)) return (u16)(100u + T); return T; }
u16 c_while(u8 n) { u16 c = 0; T = 0; while ((f(1), n--)) c++; return (u16)(c * 1000u + (T & 255u)); }
u16 c_do(u8 n) { u16 c = 0; T = 0; do { c++; } while ((f(2), --n)); return (u16)(c * 1000u + (T & 255u)); }
u16 c_for(u8 n) { u8 i; u16 c = 0; T = 0; for (f(1), i = 0; (f(2), i < n); f(3), i++) c++; return (u16)(c * 1000u + (T & 255u)); }
u16 c_return(u8 n) { T = 0; return (f(1), f(2), (u16)(n + T)); }
u8 A[4] = {10, 20, 30, 40};
u16 c_index(u8 n) { T = 0; return (u16)(A[(f(1), n)] + T); }
u16 c_tern(u8 n) { T = 0; return (u16)((n ? (f(1), 5u) : (f(2), 7u)) + T * 10u); }
u16 c_and(u8 n) { T = 0; return (u16)((n && (f(1), n > 1)) * 100u + T); }
u16 c_or(u8 n) { T = 0; return (u16)((n || (f(1), 1)) * 100u + T); }
u16 c_sizeof(void) { T = 0; return (u16)(sizeof((f(1), T)) * 100u + T); }
u16 c_void(void) { T = 0; (void)f(4); (void)fv(5, 1); return T; }
u16 c_tern_stmt(u8 n) { T = 0; n ? f(1) : f(2); n ? (void)fv(3, 0) : f(4); return T; }
u16 c_and_stmt(u8 n) { T = 0; n && fv(1, 1); n || fv(2, 1); return T; }
u16 c_ptr(void) { u8 b[3]; u8 *p = b; b[0] = 1; b[1] = 2; b[2] = 3; *p++; *p++; return (u16)(*p); }
u16 c_postfix(u8 n) { u8 i = n, j = n; i++, j--; return (u16)(i * 256u + j); }
u16 c_nested(u8 n) { u16 x; T = 0; x = ((f(1), f(2)), (f(3), n)); return (u16)(x * 1000u + T); }
u16 c_postleft(u8 n) { u8 i = n; u16 x = (i++, i); return x; }
u16 c_callleft(u8 n) { T = 0; return (u16)((fv(1, n), fv(2, n + 1)) * 1000u + T); }
u16 c_switch(u8 n) { T = 0; switch ((f(1), n)) { case 2: return (u16)(200u + T); default: return T; } }
u16 c_cont(u8 n) { u8 i; u16 c = 0; T = 0; for (i = 0; i < n; f(1), i++) { if (i == 1) continue; c++; } return (u16)(c * 1000u + (T & 255u)); }
// assert c_switch(2) == 201 via z80
// assert c_switch(5) == 1 via z80
// assert c_cont(3) == 2013 via z80
// assert c_stmt() == 18 via z80
// assert c_init(7) == 7005 via z80
// assert c_arg(4) == 143 via z80
// assert c_if(1) == 101 via z80
// assert c_if(0) == 1 via z80
// assert c_while(3) == 3040 via z80
// assert c_while(0) == 1 via z80
// assert c_do(3) == 3026 via z80
// assert c_for(2) == 2003 via z80
// assert c_return(9) == 14 via z80
// assert c_index(2) == 31 via z80
// assert c_tern(1) == 15 via z80
// assert c_tern(0) == 27 via z80
// assert c_and(2) == 101 via z80
// assert c_and(1) == 1 via z80
// assert c_and(0) == 0 via z80
// assert c_or(0) == 101 via z80
// assert c_or(3) == 100 via z80
// assert c_sizeof() == 200 via z80
// assert c_void() == 17 via z80
// assert c_tern_stmt(1) == 6 via z80
// assert c_tern_stmt(0) == 10 via z80
// assert c_and_stmt(1) == 1 via z80
// assert c_and_stmt(0) == 2 via z80
// assert c_ptr() == 3 via z80
// assert c_postfix(5) == 1540 via z80
// assert c_nested(4) == 4018 via z80
// assert c_postleft(5) == 6 via z80
// assert c_callleft(3) == 4005 via z80
