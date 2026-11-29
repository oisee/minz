; (a) print a string via RST.LIL 10h, return to MOS with HL=0
    .ASSUME ADL=1
    ORG $040045
start:
    LD HL, msg
loop:
    LD A, (HL)
    OR A
    JR Z, done
    RST.LIL $10
    INC HL
    JR loop
done:
    LD HL, 0
    RET
msg:
    DB "HELLO-ADL", 13, 10, 0
