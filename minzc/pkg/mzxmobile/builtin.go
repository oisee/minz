package mzxmobile

// The built-in test program, hand-assembled, so a host shows a picture and
// plays sound with no file at all. It runs with interrupts off (no ROM is
// needed) at BuiltinOrigin with SP = $BFFE:
//
//	8000 F3          DI
//	8001 31 FE BF    LD SP,$BFFE
//	8004 21 00 40    LD HL,$4000
//	8007 75     f1:  LD (HL),L        ; bitmap byte = low address byte: stripes
//	8008 23          INC HL
//	8009 7C          LD A,H
//	800A FE 58       CP $58
//	800C 20 F9       JR NZ,f1
//	800E 7D     f2:  LD A,L           ; attribute = low address byte & $7F
//	800F E6 7F       AND $7F
//	8011 77          LD (HL),A
//	8012 23          INC HL
//	8013 7C          LD A,H
//	8014 FE 5B       CP $5B
//	8016 20 F6       JR NZ,f2
//	8018 21 00 00    LD HL,0
//	801B 1E 00       LD E,0
//	801D 23     m:   INC HL           ; pass counter
//	801E 7B          LD A,E
//	801F EE 10       XOR $10          ; toggle the beeper (EAR, bit 4)
//	8021 5F          LD E,A
//	8022 7C          LD A,H
//	8023 E6 07       AND 7            ; border = counter bits 8-10
//	8025 B3          OR E
//	8026 D3 FE       OUT ($FE),A
//	8028 06 40       LD B,$40
//	802A 10 FE  d:   DJNZ d
//	802C AF          XOR A
//	802D DB FE       IN A,($FE)       ; all half-rows
//	802F 32 00 90    LD ($9000),A     ; BuiltinKeyAddr
//	8032 18 E9       JR m
//
// One pass of the loop is 941 T-states, so at 3.5 MHz the beeper plays a
// square wave of about 1.86 kHz and the border steps through the eight
// colours every 241 K T-states (about 3.4 frames).

// BuiltinOrigin is where the built-in program is loaded and started.
const BuiltinOrigin = 0x8000

// BuiltinKeyAddr is where the built-in program stores the port $FE key read
// (all half-rows; bit = 0 when a key in that column is pressed).
const BuiltinKeyAddr = 0x9000

var builtinProgram = []byte{
	0xF3,
	0x31, 0xFE, 0xBF,
	0x21, 0x00, 0x40,
	0x75, 0x23, 0x7C, 0xFE, 0x58, 0x20, 0xF9,
	0x7D, 0xE6, 0x7F, 0x77, 0x23, 0x7C, 0xFE, 0x5B, 0x20, 0xF6,
	0x21, 0x00, 0x00,
	0x1E, 0x00,
	0x23, 0x7B, 0xEE, 0x10, 0x5F, 0x7C, 0xE6, 0x07, 0xB3, 0xD3, 0xFE,
	0x06, 0x40, 0x10, 0xFE,
	0xAF, 0xDB, 0xFE, 0x32, 0x00, 0x90,
	0x18, 0xE9,
}
