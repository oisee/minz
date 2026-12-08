# Nanz port I/O: `@in8`, `@out8`, `@in16`, `@out16`

Z80 I/O ports are reached without inline assembly or a call:

```nanz
const KEMPSTON: u8 = 0x1F
const BANK: u16 = 0x7FFD

fun poll(status: u8) -> u8 {
    while (@in8(status) & 1) == 0 { }    // IN A,(n) or IN A,(C)
    return @in8(0xE5)
}

fun page(bank: u8) {
    @out16(BANK, bank)                   // LD BC,0x7FFD / OUT (C),A
}
```

| Intrinsic | Port | Code | Changes |
|---|---|---|---|
| `@in8(port: u8) -> u8` | constant | `IN A,(n)` | A; no flags |
| `@in8(port: u8) -> u8` | variable | `LD C,p / LD B,0 / IN A,(C)` | A, BC; S Z P/V, H = N = 0 |
| `@out8(port: u8, v: u8)` | constant | `OUT (n),A` | A (loaded with v); no flags |
| `@out8(port: u8, v: u8)` | variable | `LD C,p / LD B,0 / OUT (C),A` | A, BC; no flags |
| `@in16(port: u16) -> u8` | any | `LD BC,port / IN A,(C)` | A, BC; S Z P/V, H = N = 0 |
| `@out16(port: u16, v: u8)` | any | `LD BC,port / OUT (C),A` | A, BC; no flags |

- **The high address byte of `@in8`/`@out8` is not defined.** The constant form
  puts A on A15–A8, the variable form B = 0. Use them for devices that decode
  only the low byte (the ULA's `$FE` low bit, Kempston `$1F`). When the device
  decodes the high byte (ZX 128 `$7FFD`, AY `$FFFD`/`$BFFD`, Next `$243B`/`$253B`)
  use `@in16`/`@out16`.
- A constant port is a literal or a `const`; anything else is a variable port.
- `@in8`/`@out8` reject a constant port above 255 and a variable port wider
  than u8 (a `u16` would lose its high byte); the error names `@in16`/`@out16`.
  `as u8` truncates on purpose and is accepted.
- The compiler keeps live values in A and BC, and a comparison held in the
  flags, across the instruction; the "Changes" column is what the instruction
  itself does. Timing comes from the final code (cost report, `pkg/wcet`).
- Port accesses are volatile: never removed, merged, reordered with each other
  or hoisted out of loops, even when the value read is unused (`@in8(p)` on
  its own reads and drops a byte).
- The MIR2 VM runs them through its `Ports` handler (`mir2.PortIO`); without
  one, reads return 0 and writes are dropped. For `@in8`/`@out8` it passes
  the low byte only.
- Only the Z80 targets (`-b z80`, `z80n`, `ez80`) have ports (the eZ80 output
  is the same code; it has been assembled but not yet run on an eZ80 model). The C, QBE, Go,
  LLVM, WASM, ABAP and 6502 backends reject a program that uses them, naming
  the operation.

See also the Nanz book, chapter 10 (`@extern` and register contracts), and `asm z80` blocks
for port sequences the intrinsics do not cover (OTIR/INIR blocks).
