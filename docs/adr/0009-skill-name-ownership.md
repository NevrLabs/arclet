# ADR 0009: The skill module owns skill names

**Status:** accepted after [independent design review](t3-thread://v2/6799043e-270b-42b7-b647-a0d093fbe319/thread:delegated-task:command%3Amcp%3Ab33137d4-e065-4aa7-8536-5256f3ebd810%3Adelegate-task%3Aarclet-architecture-skill-name-design-v1). Production baseline: `d30e5806c62b8f93a1f8f621f3db06a567e0d70c`.

## Context

A skill name identifies the same case-sensitive slot in [catalog and CLI](../../cmd/arclet/skill.go), [selection, admission and replay](../../internal/engine/skill.go), and [inert definition validation](../../internal/engine/definitions.go). Those callers currently rely on unrelated transport-ID and schedule-name predicates. The [import scanner](../../internal/importer/definitions.go) applies the same character and length rules in two stages because it must classify the entry before deciding whether length warrants refusal. [Issued DDL](../../internal/engine/migrations/0009_skill_selection.sql) also enforces the stored name constraint.

## Decision

Use one engine `ValidateSkillName` rule: one to 64 ASCII bytes drawn from `A–Z`, `a–z`, `0–9`, `_`, `-`, with no normalization. Distinguish an allowed-character overlength name from an invalid name so the importer can preserve its current sequence: skip invalid-character entries; inspect remaining entries without following symlinks; refuse a symlink, skip a non-directory, then refuse an oversized directory. A directory enumeration cannot produce an empty name. Keep case-alias checks, file/body rules, mode checks and caller-specific refusal text unchanged. CLI/HTTP and ACP retain the `skill:` wire envelope and `off`/`inherit` alternatives; storage retains snapshot and digest rules. Migrate every skill-name use, not unrelated session, schedule, model or MCP identifiers. Production edits are limited to `cmd/arclet/skill.go`, `internal/engine/skill.go`, `internal/engine/definitions.go`, and `internal/importer/definitions.go`. Keep `validID` in `cmd/arclet/main.go`, `validScheduleName` in `internal/engine/schedule.go`, and their non-skill callers unchanged. No schema or historical fixture changes.

## Alternatives

- Leave predicates as-is: future changes to schedules or HTTP IDs can silently change what skill pins mean.
- Share one generic identifier package: spelling is currently the same, but the concepts and reasons they may evolve are different.
- Use one Boolean in the importer: treating every invalid name as a skip would change a path or size refusal into a partial import.

## Verification

Pin name acceptance at the existing skill selection, catalog and definition entry points. Pin importer outcomes for invalid-character, oversized directory, oversized symlink and oversized non-directory names before migrating. Keep the existing persisted-pin/retry tests and run the full gate. Do not add an AST check for call syntax. Verify removal of the old skill-name dependencies in independent implementation review, and use the caller tests and issued SQL constraint test to detect behavioral drift. Keep the historical A9s2 model-picker, D2 definitions-import and D3s skill-catalog runners on their original inputs; bind fresh runners separately if replay is needed.
