# Consolidate pass-through character predicates in `token` and declaration body loops in `syntax`

Lands: Defer until triggered by user (user-authorized deferral)

## Context

`anneal check ./token ./syntax` identifies two internal consolidation items across Tier 0 (`token`) and Tier 1 (`syntax`) packages with zero exported API impact:

1. `token/lexer.go` (`isHorizontalWhitespace`, `isIdentStart`, `isIdentContinue`) and `token/literal.go` (`hexValue`) retain four unexported single-statement pass-through wrappers forwarding directly to `IsHorizontalWhitespace`, `IsIdentStart`, `IsIdentContinue`, and `digitValue`.
2. `syntax/parse.go` (`parser.parseOneofDecl` and `parser.parseExtendDecl`) duplicates the braced declaration-body dispatch, recovery, and child-attachment spine (~83% AST spine similarity).

## Resolution

1. Delete `isHorizontalWhitespace`, `isIdentStart`, `isIdentContinue`, and `hexValue` in `token`, calling `IsHorizontalWhitespace`, `IsIdentStart`, `IsIdentContinue`, and `digitValue` directly across all internal lexer and literal call sites.
2. Extract a shared parameterized braced-body parser helper in `syntax/parse.go` unifying `parseOneofDecl` and `parseExtendDecl` while preserving exact CST trivia attachment and error-recovery diagnostics.
3. Verify `anneal check ./token ./syntax` reports zero findings and `go test -race ./token ./syntax ./internal/arch` passes.
4. Delete this issue document and its row in `docs/issues/README.md`.
