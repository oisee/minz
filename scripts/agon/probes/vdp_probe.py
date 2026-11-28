# Generate the VDP throughput probe (ADL, mza syntax).
# Usage: python3 -I vdpgen.py OUT.asm MODE [MODE...]
# For each screen mode: switch mode, pixel coordinates, then a list of tests.
# Each test: sync (VDP drained), read sysvar time, OUT($40), send REP x buffer via
# RST.LIL 18h (or another sender), sync again, OUT($41) (cycles), print time delta.
import sys, random

out_path = sys.argv[1]
modes = [int(m) for m in sys.argv[2:]]
random.seed(1)

def w16(v):
    v &= 0xffff
    return [v & 0xff, v >> 8]

def plot(k, x, y):
    return [25, k] + w16(x) + w16(y)

def geom(mode):
    return {0: (640, 480), 8: (320, 240), 136: (320, 240), 129: (640, 480)}[mode]

def buffers(mode):
    W, H = geom(mode)
    bufs = {}
    bufs['null'] = [0] * 6000
    # characters: home, then 1000 printable chars (fits 640x480/8x8 and 320x240 = 40x30=1200)
    chars = [30] + [65 + (i % 26) for i in range(1000)]
    bufs['chars'] = chars
    pts = []
    for i in range(1000):
        pts += plot(69, random.randrange(W), random.randrange(H))
    bufs['points'] = pts
    def lines(length):
        b = []
        for i in range(500):
            x = random.randrange(W - length - 1)
            y = random.randrange(H)
            b += plot(4, x, y) + plot(5, x + length, y)
        return b
    bufs['lines20'] = lines(20)
    bufs['lines300'] = lines(300 if W > 320 else 300)
    def tris(size):
        b = []
        for i in range(300):
            x = random.randrange(W - size - 1)
            y = random.randrange(H - size - 1)
            b += plot(4, x, y) + plot(4, x + size, y) + plot(85, x + size // 2, y + size)
        return b
    bufs['tri20'] = tris(20)
    bufs['tri100'] = tris(100)
    # vsync waits: 30 x VDU 23,0,&C3 (swap in double-buffered modes, wait VSYNC otherwise)
    bufs['vsync30'] = [23, 0, 0xC3] * 30
    return bufs

# (name, buffer, repeat, sender)
def tests(mode):
    b = buffers(mode)
    return [
        ('sync_only', None, 0, 'rst18'),
        ('null_rst18', b['null'], 8, 'rst18'),
        ('null_rst10', b['null'], 2, 'rst10'),
        ('null_uart', b['null'], 8, 'uart'),
        ('chars', b['chars'], 4, 'rst18'),
        ('points', b['points'], 4, 'rst18'),
        ('lines20', b['lines20'], 4, 'rst18'),
        ('lines300', b['lines300'], 4, 'rst18'),
        ('tri20', b['tri20'], 4, 'rst18'),
        ('tri100', b['tri100'], 4, 'rst18'),
        ('vsync30', b['vsync30'], 1, 'rst18'),
    ]

o = []
w = o.append
w("    .ASSUME ADL=1")
w("    ORG $040045")
w("start:")
w("    PUSH IX")
w("    PUSH IY")
w("    LD A, $08")
w("    RST.LIL $08          ; mos_sysvars -> IX")
data = []
tid = 0
for mode in modes:
    w("; ===== mode %d" % mode)
    w("    LD HL, mode%d_hdr" % mode)
    w("    CALL puts30")
    w("    LD A, 22")
    w("    RST.LIL $10")
    w("    LD A, %d" % mode)
    w("    RST.LIL $10")
    w("    CALL sync")
    w("    LD HL, pixcoord")
    w("    LD BC, 4")
    w("    XOR A")
    w("    RST.LIL $18")
    w("    CALL sync")
    # report actual mode / size from sysvars
    w("    LD A, 'M'")
    w("    OUT ($30), A")
    w("    LD A, (IX+$27)")
    w("    CALL hex8")
    w("    LD A, (IX+$10)")
    w("    CALL hex8")
    w("    LD A, (IX+$0F)")
    w("    CALL hex8")
    w("    LD A, (IX+$12)")
    w("    CALL hex8")
    w("    LD A, (IX+$11)")
    w("    CALL hex8")
    w("    LD A, 10")
    w("    OUT ($30), A")
    data.append('mode%d_hdr: DB "MODE %d", 10, 0' % (mode, mode))
    for name, buf, rep, sender in tests(mode):
        tid += 1
        lbl = "t%d" % tid
        data.append('%s_name: DB "%s m%d n=%d rep=%d ", 0' % (lbl, name, mode, len(buf) if buf else 0, rep))
        if buf:
            data.append("%s_buf:" % lbl)
            for i in range(0, len(buf), 24):
                data.append("    DB " + ", ".join(str(x) for x in buf[i:i+24]))
            data.append("%s_end:" % lbl)
        w("; test %s" % name)
        w("    LD HL, %s_name" % lbl)
        w("    CALL puts30")
        w("    CALL sync")
        w("    DB $DD, $27, $00      ; LD HL,(IX+0): sysvar_time low 3 bytes (mza cannot encode)")
        w("    LD (t0), HL")
        w("    OUT ($40), A")
        if buf:
            w("    LD B, %d" % rep)
            w("%s_rep:" % lbl)
            w("    PUSH BC")
            w("    LD HL, %s_buf" % lbl)
            w("    LD BC, %s_end - %s_buf" % (lbl, lbl))
            if sender == 'rst18':
                w("    XOR A")
                w("    RST.LIL $18")
            elif sender == 'rst10':
                w("%s_l10:" % lbl)
                w("    LD A, (HL)")
                w("    RST.LIL $10")
                w("    INC HL")
                w("    DEC BC")
                w("    LD A, B")
                w("    OR C")
                w("    JR NZ, %s_l10" % lbl)
            else:  # direct UART0: wait THR empty and CTS, write THR
                w("%s_lu:" % lbl)
                w("%s_wt:" % lbl)
                w("    IN0 A, ($C5)")
                w("    BIT 5, A")
                w("    JR Z, %s_wt" % lbl)
                w("    IN0 A, ($C6)")
                w("    BIT 4, A")
                w("    JR Z, %s_wt" % lbl)
                w("    LD A, (HL)")
                w("    OUT0 ($C0), A")
                w("    INC HL")
                w("    DEC BC")
                w("    LD A, B")
                w("    OR C")
                w("    JR NZ, %s_lu" % lbl)
            w("    POP BC")
            w("    DJNZ %s_rep" % lbl)
        w("    CALL sync")
        w("    OUT ($41), A")
        w("    DB $DD, $27, $00      ; LD HL,(IX+0)")
        w("    LD DE, (t0)")
        w("    OR A")
        w("    SBC HL, DE")
        w("    LD (t0), HL")
        w("    LD A, 'T'")
        w("    OUT ($30), A")
        w("    LD A, (t0+1)")
        w("    CALL hex8")
        w("    LD A, (t0)")
        w("    CALL hex8")
        w("    LD A, 10")
        w("    OUT ($30), A")
w("    LD A, 22")
w("    RST.LIL $10")
w("    LD A, 0")
w("    RST.LIL $10")
w("    POP IY")
w("    POP IX")
w("    XOR A")
w("    OUT ($00), A")
w("    HALT")
w("""
; sync: wait until the VDP has processed everything sent so far.
; Clears the 'mode' bit of vdp_pflags, sends VDU 23,0,&86 (mode info request) and
; waits for the reply, which the VDP sends only after the preceding bytes.
sync:
    RES 4, (IX+4)
    LD A, 23
    RST.LIL $10
    XOR A
    RST.LIL $10
    LD A, $86
    RST.LIL $10
sync_w:
    BIT 4, (IX+4)
    JR Z, sync_w
    RET

puts30:
    LD A, (HL)
    OR A
    RET Z
    OUT ($30), A
    INC HL
    JR puts30

hex8:
    PUSH AF
    RRCA
    RRCA
    RRCA
    RRCA
    CALL hex4
    POP AF
hex4:
    AND $0F
    ADD A, $30
    CP $3A
    JR C, hex4o
    ADD A, 7
hex4o:
    OUT ($30), A
    RET

t0: DL 0
pixcoord: DB 23, 0, $C0, 0
""")
o += data
open(out_path, "w").write("\n".join(o) + "\n")
