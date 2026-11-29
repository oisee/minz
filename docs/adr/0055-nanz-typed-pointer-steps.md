# ADR 0055: Nanz typed pointers name the unit of a step

## Status

Accepted and implemented. Date: 2026-11-29. Owner's decision ("variant A");
variant C is deferred for review after experience with A.

## Context

For a Nanz pointer `p: ^T`, `p[i]` scales `i` by `sizeof(T)`, but `p + n`
added `n` **bytes**. The language book said `p[3]` is "equivalent to
`(p+3)^`", which holds only when `T` is one byte. Nothing in the source showed
which unit a step used, and no diagnostic was given. The behaviour was the
same on `-b z80`, `-b ez80` and the MIR2 VM, so it was the language rule, not
a backend defect. The eZ80 scene port hit it (finding S01): an `^i16` walk
written `hp = hp + 1` read misaligned words without a warning.

## Decision

1. Byte pointees (`^u8`, `^i8`, `^bool`, untyped `ptr`): bare `p + n`,
   `n + p` and `p - n` keep their meaning (n bytes).
2. Any wider pointee (`^u16`, `^i16`, wider integers, structs, arrays,
   pointers): bare `p + n`, `n + p` and `p - n` are a compile error at the
   operator's position:

   ```
   file.nanz:L:C: pointer arithmetic on ^i16 is ambiguous: write p.step(n)
   for n elements, p.bytes(n) for n bytes, or index p[n]
   ```

   Nanz has no `+=` / `-=`, so these forms do not exist to refuse.
3. Four built-in pointer methods, valid on every pointer type, written in the
   existing method-call style and compiled inline to the add they stand for:
   `p.next()` (one element on), `p.prev()` (one element back), `p.step(n)`
   (`n` elements, signed or unsigned) and `p.bytes(n)` (`n` bytes; the result
   keeps the type `^T`). They return the new pointer; there are no mutating
   variants.
4. Pointer difference `q - p` is unchanged: a byte count, typed as the
   pointer.
5. The rule lives in the Nanz parser (`minzc/pkg/nanz/pointer_step.go`).
   Shared HIR and the other frontends are untouched. C keeps C pointer
   arithmetic: its frontend scales.

### Lowering

Each method produces the single `hir.BinExpr` `+` typed as the pointer, the
node `p + n` produced before. On Z80 it is a 16-bit add. On eZ80 ADL it takes
the typed pointer-add path (`lowerADLPointerArith`: a `ptr_add` with an
explicit offset sign, checked by `VerifyADLPointers`). For `step`, a literal
count is folded to a byte literal. A run-time count is widened to 16 bits
with its own signedness (an `i8` stays negative, a `u8` cannot wrap at 256)
and multiplied by the element size. `p.bytes(n)` is exactly the old `p + n`,
so rewriting a site to `.bytes` gives byte-identical output.

### Name precedence

A pointer receiver always selects the built-in. A function named `next`,
`prev`, `step` or `bytes` whose first parameter is a pointer is refused at its
declaration (this includes `fun T.next(self: ^T)` and every `impl` method of
those names, whose `self` is a pointer). Functions of those names on
non-pointer first parameters stay ordinary UFCS targets. On a non-pointer,
`x.bytes(2)` with no such function is the usual "unknown method" error.

### Known limits

`^Struct` pointers keep `TyPtr` as their HIR type. The frontend knows their
pointee only for variables and parameters (`varPtrElem`) and for the result
of a pointer method applied to such a variable. A struct pointer the frontend
cannot see as a struct, such as a struct field of pointer type or a global
`^Struct`, is still treated as a byte pointer: it is neither refused nor
scaled. That is the same blind spot field access already has.

## Census (before the change)

The refusal was first run in a census mode (a temporary environment switch,
since removed) over:

- all 1453 tracked `.nanz` / `.minz` files, including examples/, stdlib/,
  tests, research/, reports/ and the self-hosting sources;
- 2015 `nanz`/`minz` code blocks in tracked Markdown;
- 2142 Go string literals containing `fun ` or `global ` (1071 of them parse
  as Nanz);
- the `pkg/nanz`, `pkg/hir`, `pkg/ez80`, `pkg/pipeline` and `cmd/minzc` test
  suites (-short).

There were 7 sites in 5 places. All of them meant bytes, and each is a
deliberate whole-element byte step. No site was a latent element bug.

| Site | Code | Meaning | Rewritten to |
|---|---|---|---|
| `minzc/pkg/nanz/testdata/global_init/values.nanz:30` (2 sites: `+`, `-`) | `&A + 8 - 1` on `^u16` | bytes (asserted `== 7` bytes) | `(&A).bytes(8 - 1)` |
| `minzc/pkg/nanz/testdata/global_init/values.nanz:33` | `&A + 6` on `^u16` | bytes = element 3 | `(&A).bytes(6)` |
| `minzc/pkg/pipeline/bit_store_pointer_home_e2e_test.go:95` | `p = p + u16(i)` on `^u16` | bytes (only `i = 0` asserted) | `p.bytes(u16(i))` |
| `minzc/pkg/pipeline/generator_fusion_test.go:468` | `src=src+2` on `^u16` | one element | `src.next()` |
| `minzc/pkg/pipeline/typed_pointer_source_test.go:19` | `p + u16(2)` on `^u16` | one element, written in bytes | `p.bytes(u16(2))` |
| `minzc/pkg/pipeline/typed_pointer_source_test.go:24` | `p + 2` on `^u16` | one element | `p.next()` |

Every rewrite compiles to byte-identical Z80 and eZ80 output. The example
corpus sweep (`scripts/compile_sweep.py`, 859 files) shows 0 changes.

## Alternatives considered

- **(B) `p + n` means elements, as in C.** Rejected. Existing code that writes
  `p + i*2` on a `^u16` would silently change meaning (it would step 2·i
  elements), and so would every byte-offset walk written for the old rule.
  The census found no such site in the tree, but out-of-tree code (the eZ80
  scene port works around S01 with `hp = hp + 2`) would break without any
  diagnostic.
- **(C) Typed pointers as step-only cursors.** No `.bytes`; byte moves only
  through a cast to `^u8`. Deferred: the owner wants to revisit it after
  living with A. A keeps a visible, local escape (`.bytes`) for layouts that
  are byte-addressed by nature, such as headers and packed records.
- **Status quo plus a warning.** Rejected because the trap is silent today,
  and warnings in this compiler are easy to miss in assert-driven workflows.

## References

- S01 repro: `agon-ref/nordic-port/ez80scene/compiler-findings/s01_typed_pointer_add_is_bytewise.nanz`
- ADR 0054 (eZ80 ADL target mode; typed pointer adds).
- Tests: `minzc/pkg/pipeline/typed_pointer_step_test.go`.
