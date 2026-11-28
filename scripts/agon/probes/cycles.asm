; (c) cycle-count probe: each case runs body*k inside a 256-iteration DJNZ loop
; between OUT ($40) and OUT ($41) with interrupts off. Generated; cases are listed
; in scripts/agon/selftest.sh together with the UM0077 cycle counts.
; mza cannot encode LD rr,(IX+d), LD (IX+d),rr and LD rr,(HL); those cases use DB.
    .ASSUME ADL=1
    ORG $040045
start:
    PUSH IX
    LD IX, $050000
    LD HL, $050020
    LD DE, $000102
; case bracket
    LD HL, nm0
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    OUT ($41), A
    EI
; case djnz_only
    LD HL, nm1
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp1:
    DJNZ lp1
    OUT ($41), A
    EI
; case nop
    LD HL, nm2
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp2:
    NOP
    NOP
    NOP
    NOP
    NOP
    NOP
    NOP
    NOP
    DJNZ lp2
    OUT ($41), A
    EI
; case ld_a_b
    LD HL, nm3
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp3:
    LD A, B
    LD A, B
    LD A, B
    LD A, B
    LD A, B
    LD A, B
    LD A, B
    LD A, B
    DJNZ lp3
    OUT ($41), A
    EI
; case ld_a_hl
    LD HL, nm4
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp4:
    LD A, (HL)
    LD A, (HL)
    LD A, (HL)
    LD A, (HL)
    LD A, (HL)
    LD A, (HL)
    LD A, (HL)
    LD A, (HL)
    DJNZ lp4
    OUT ($41), A
    EI
; case ld_hl_a
    LD HL, nm5
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp5:
    LD (HL), A
    LD (HL), A
    LD (HL), A
    LD (HL), A
    LD (HL), A
    LD (HL), A
    LD (HL), A
    LD (HL), A
    DJNZ lp5
    OUT ($41), A
    EI
; case ld_a_n
    LD HL, nm6
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp6:
    LD A, 5
    LD A, 5
    LD A, 5
    LD A, 5
    LD A, 5
    LD A, 5
    LD A, 5
    LD A, 5
    DJNZ lp6
    OUT ($41), A
    EI
; case ld_hl_nn
    LD HL, nm7
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp7:
    LD HL, $050000
    LD HL, $050000
    LD HL, $050000
    LD HL, $050000
    LD HL, $050000
    LD HL, $050000
    LD HL, $050000
    LD HL, $050000
    DJNZ lp7
    OUT ($41), A
    EI
; case ld_hl_mnn
    LD HL, nm8
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp8:
    LD HL, ($050000)
    LD HL, ($050000)
    LD HL, ($050000)
    LD HL, ($050000)
    LD HL, ($050000)
    LD HL, ($050000)
    LD HL, ($050000)
    LD HL, ($050000)
    DJNZ lp8
    OUT ($41), A
    EI
; case ld_mnn_hl
    LD HL, nm9
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp9:
    LD ($050010), HL
    LD ($050010), HL
    LD ($050010), HL
    LD ($050010), HL
    LD ($050010), HL
    LD ($050010), HL
    LD ($050010), HL
    LD ($050010), HL
    DJNZ lp9
    OUT ($41), A
    EI
; case ld_a_mnn
    LD HL, nm10
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp10:
    LD A, ($050000)
    LD A, ($050000)
    LD A, ($050000)
    LD A, ($050000)
    LD A, ($050000)
    LD A, ($050000)
    LD A, ($050000)
    LD A, ($050000)
    DJNZ lp10
    OUT ($41), A
    EI
; case ld_a_ix
    LD HL, nm11
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp11:
    LD A, (IX+3)
    LD A, (IX+3)
    LD A, (IX+3)
    LD A, (IX+3)
    LD A, (IX+3)
    LD A, (IX+3)
    LD A, (IX+3)
    LD A, (IX+3)
    DJNZ lp11
    OUT ($41), A
    EI
; case ld_hl_ix_db
    LD HL, nm12
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp12:
    DB $DD, $27, $03
    DB $DD, $27, $03
    DB $DD, $27, $03
    DB $DD, $27, $03
    DB $DD, $27, $03
    DB $DD, $27, $03
    DB $DD, $27, $03
    DB $DD, $27, $03
    DJNZ lp12
    OUT ($41), A
    EI
; case ld_ix_hl_db
    LD HL, nm13
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp13:
    DB $DD, $2F, $06
    DB $DD, $2F, $06
    DB $DD, $2F, $06
    DB $DD, $2F, $06
    DB $DD, $2F, $06
    DB $DD, $2F, $06
    DB $DD, $2F, $06
    DB $DD, $2F, $06
    DJNZ lp13
    OUT ($41), A
    EI
; case ld_hl_mhl_db
    LD HL, nm14
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp14:
    DB $ED, $27
    DB $ED, $27
    DB $ED, $27
    DB $ED, $27
    DB $ED, $27
    DB $ED, $27
    DB $ED, $27
    DB $ED, $27
    DJNZ lp14
    OUT ($41), A
    EI
; case inc_hl
    LD HL, nm15
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp15:
    INC HL
    INC HL
    INC HL
    INC HL
    INC HL
    INC HL
    INC HL
    INC HL
    DJNZ lp15
    OUT ($41), A
    EI
; case add_hl_de
    LD HL, nm16
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp16:
    ADD HL, DE
    ADD HL, DE
    ADD HL, DE
    ADD HL, DE
    ADD HL, DE
    ADD HL, DE
    ADD HL, DE
    ADD HL, DE
    DJNZ lp16
    OUT ($41), A
    EI
; case sbc_hl_de
    LD HL, nm17
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp17:
    SBC HL, DE
    SBC HL, DE
    SBC HL, DE
    SBC HL, DE
    SBC HL, DE
    SBC HL, DE
    SBC HL, DE
    SBC HL, DE
    DJNZ lp17
    OUT ($41), A
    EI
; case ex_de_hl
    LD HL, nm18
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp18:
    EX DE, HL
    EX DE, HL
    EX DE, HL
    EX DE, HL
    EX DE, HL
    EX DE, HL
    EX DE, HL
    EX DE, HL
    DJNZ lp18
    OUT ($41), A
    EI
; case push_pop
    LD HL, nm19
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp19:
    PUSH HL
    POP HL
    PUSH HL
    POP HL
    PUSH HL
    POP HL
    PUSH HL
    POP HL
    DJNZ lp19
    OUT ($41), A
    EI
; case mlt_de
    LD HL, nm20
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp20:
    MLT DE
    MLT DE
    MLT DE
    MLT DE
    MLT DE
    MLT DE
    MLT DE
    MLT DE
    DJNZ lp20
    OUT ($41), A
    EI
; case lea_hl_ix
    LD HL, nm21
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp21:
    LEA HL, IX+1
    LEA HL, IX+1
    LEA HL, IX+1
    LEA HL, IX+1
    LEA HL, IX+1
    LEA HL, IX+1
    LEA HL, IX+1
    LEA HL, IX+1
    DJNZ lp21
    OUT ($41), A
    EI
; case jr_taken
    LD HL, nm22
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp22:
    JR $+2
    JR $+2
    JR $+2
    JR $+2
    JR $+2
    JR $+2
    JR $+2
    JR $+2
    DJNZ lp22
    OUT ($41), A
    EI
; case jp_taken
    LD HL, nm23
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp23:
    JP $+4
    JP $+4
    JP $+4
    JP $+4
    JP $+4
    JP $+4
    JP $+4
    JP $+4
    DJNZ lp23
    OUT ($41), A
    EI
; case call_ret
    LD HL, nm24
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp24:
    CALL sub_ret
    CALL sub_ret
    CALL sub_ret
    CALL sub_ret
    DJNZ lp24
    OUT ($41), A
    EI
; case add_a_hl
    LD HL, nm25
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp25:
    ADD A, (HL)
    ADD A, (HL)
    ADD A, (HL)
    ADD A, (HL)
    ADD A, (HL)
    ADD A, (HL)
    ADD A, (HL)
    ADD A, (HL)
    DJNZ lp25
    OUT ($41), A
    EI
; case inc_mhl
    LD HL, nm26
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp26:
    INC (HL)
    INC (HL)
    INC (HL)
    INC (HL)
    INC (HL)
    INC (HL)
    INC (HL)
    INC (HL)
    DJNZ lp26
    OUT ($41), A
    EI
; case ld_a_b_sis
    LD HL, nm27
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp27:
    LD.SIS HL, 0
    LD.SIS HL, 0
    LD.SIS HL, 0
    LD.SIS HL, 0
    LD.SIS HL, 0
    LD.SIS HL, 0
    LD.SIS HL, 0
    LD.SIS HL, 0
    DJNZ lp27
    OUT ($41), A
    EI
; case rlc_b
    LD HL, nm28
    CALL puts30
    LD HL, $050020
    DI
    OUT ($40), A
    LD B, 0
lp28:
    RLC D
    RLC D
    RLC D
    RLC D
    RLC D
    RLC D
    RLC D
    RLC D
    DJNZ lp28
    OUT ($41), A
    EI
    POP IX
    XOR A
    OUT ($00), A
    HALT
sub_ret:
    RET
puts30:
    LD A, (HL)
    OR A
    RET Z
    OUT ($30), A
    INC HL
    JR puts30
nm0: DB "bracket k=0 ", 0
nm1: DB "djnz_only k=1 ", 0
nm2: DB "nop k=8 ", 0
nm3: DB "ld_a_b k=8 ", 0
nm4: DB "ld_a_hl k=8 ", 0
nm5: DB "ld_hl_a k=8 ", 0
nm6: DB "ld_a_n k=8 ", 0
nm7: DB "ld_hl_nn k=8 ", 0
nm8: DB "ld_hl_mnn k=8 ", 0
nm9: DB "ld_mnn_hl k=8 ", 0
nm10: DB "ld_a_mnn k=8 ", 0
nm11: DB "ld_a_ix k=8 ", 0
nm12: DB "ld_hl_ix_db k=8 ", 0
nm13: DB "ld_ix_hl_db k=8 ", 0
nm14: DB "ld_hl_mhl_db k=8 ", 0
nm15: DB "inc_hl k=8 ", 0
nm16: DB "add_hl_de k=8 ", 0
nm17: DB "sbc_hl_de k=8 ", 0
nm18: DB "ex_de_hl k=8 ", 0
nm19: DB "push_pop k=4 ", 0
nm20: DB "mlt_de k=8 ", 0
nm21: DB "lea_hl_ix k=8 ", 0
nm22: DB "jr_taken k=8 ", 0
nm23: DB "jp_taken k=8 ", 0
nm24: DB "call_ret k=4 ", 0
nm25: DB "add_a_hl k=8 ", 0
nm26: DB "inc_mhl k=8 ", 0
nm27: DB "ld_a_b_sis k=8 ", 0
nm28: DB "rlc_b k=8 ", 0
