# Architecture Decision Records

This directory contains Architecture Decision Records (ADRs) for the MinZ project.

## What is an ADR?

An Architecture Decision Record captures an important architectural decision made along with its context and consequences.

## ADR Format

We use a lightweight format inspired by Michael Nygard's template:

- **Title**: ADR-NNNN: Short descriptive title
- **Status**: Draft | Proposed | Accepted | Deprecated | Superseded
- **Context**: What is the issue we're seeing that motivates this decision?
- **Decision**: What is the change that we're proposing/doing?
- **Consequences**: What becomes easier or harder because of this change?

## Index

| ADR | Title | Status | Date |
|-----|-------|--------|------|
| [ADR-0001](0001-use-adrs.md) | Use Architecture Decision Records | Accepted | 2025-08-10 |
| [ADR-0002](0002-cli-standardization-with-cobra.md) | Standardize CLI Options with Cobra | Accepted | 2025-08-10 |
| [ADR-0003](0003-platform-independent-compilation.md) | Platform-Independent Compilation for Z80 Systems | Accepted | 2025-08-09 |
| [ADR-0004](0004-character-literals-in-assembly.md) | Character Literals in Assembly | Accepted | 2025-08-09 |
| [ADR-0005](0005-future-consideration-monorepo-structure.md) | Future Consideration - Monorepo Structure | Draft | 2025-08-10 |
| [ADR-0006](0006-ez80-adl-address-widening.md) | eZ80 ADL Address Widening Strategy | Accepted | 2026-02-14 |
| [ADR-0007](0007-platform-specific-newline-handling.md) | Platform-Specific Newline Handling | Accepted | 2026-02-14 |
| [ADR-0042](0042-let-vs-var-binding-mutability.md) | Let vs Var Binding Mutability | Proposed | 2026-04-02 |
| [ADR-0048](0048-nanz-stackless-generators.md) | Nanz stackless generators and caller owned state | Draft | 2026-10-18 |
| [ADR-0049](0049-nanz-iteration-protocol.md) | Nanz concrete iteration protocol and typed interfaces | Draft | 2026-10-18 |
| [ADR-0050](0050-nanz-generator-fusion.md) | Nanz demand preserving generator fusion | Draft | 2026-10-18 |
| [ADR-0051](0051-region-handles-and-banked-arenas.md) | Region handles and banked arenas | Accepted direction / experimental | 2026-10-26 |
| [ADR-0052](0052-autosiril-demand-driven-pipeline.md) | Autosiril demand driven bounded pipeline | Accepted direction / experimental | 2026-10-26 |
| [ADR-0055](0055-nanz-typed-pointer-steps.md) | Nanz typed pointers name the unit of a step | Accepted | 2026-11-29 |
| [ADR-0056](0056-target-descriptions-z80-z80n-ez80.md) | Target descriptions: Z80, Z80N and eZ80 as three targets of one pipeline | Proposed | 2026-11-30 |
| [ADR-0057](0057-sound-function-cost-bounds.md) | Sound per-function T-state bounds on the final image (stage 1) | Proposed | 2026-12-06 |
| [ADR-0058](0058-budgets-and-sliced-loops.md) | Checked time budgets and sliced loops (stage 2) | Proposed | 2026-12-06 |

## Creating a New ADR

1. Copy the template: `cp template.md NNNN-title-of-decision.md`
2. Fill in the details
3. Submit for review via PR
4. Update this index when accepted

## Tooling

For managing ADRs at scale, consider:
- [adr-tools](https://github.com/npryce/adr-tools)
- [log4brains](https://github.com/thomvaill/log4brains)
