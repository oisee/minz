; Bare ROM image for agon-cli-emulator --mos: no MOS at all.
; eZ80 resets in Z80 mode (ADL=0) at $000000; JP.LIL switches to ADL.
    .ASSUME ADL=0
    ORG $000000
    DI
    JP.LIL adl_start
    .ASSUME ADL=1
adl_start:
    LD SP, $0B0000
    LD HL, msg
pr: LD A, (HL)
    OR A
    JR Z, prd
    OUT ($30), A
    INC HL
    JR pr
prd:
    ; same loop timed in flash (ROM) and in external RAM
    OUT ($40), A
    CALL loop256
    OUT ($41), A
    LD HL, loop256
    LD DE, $040000
    LD BC, loop_end - loop256
    LDIR
    OUT ($40), A
    CALL $040000
    OUT ($42), A
    XOR A
    OUT ($00), A
    HALT
loop256:
    LD B, 0
l1: NOP
    NOP
    NOP
    NOP
    DJNZ l1
    RET
loop_end:
msg: DB "BARE-OK", 10, 0
