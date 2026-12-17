# Consolidate closure walkers in `descriptor` and duplicated validation and emission helpers in `compile`

Lands: Defer until triggered by user (user-authorized deferral)

## Context

`anneal check ./descriptor ./compile` identifies five structural-consolidation items across Tier 2 (`descriptor` and `compile`) packages with zero breaking API changes:

1. `descriptor/build.go` (`BuildFileDescriptorSet`, `newSet`, `BuildFile`, `VisibleImportedFiles`) and `descriptor/graph.go` (`TopologicalClosure`) maintain five separate visited-set and worklist import-closure walkers traversing overlapping descriptor dependency structures.
2. `compile/validate.go` (`enumValueToPascalCase`) and `descriptor/graph.go` (`MapEntryName`) duplicate underscore-delimited UpperCamelCase ASCII conversion loops across packages (`compile` already imports `descriptor`), differing only in `enumValueToPascalCase` lowercasing interior `[A-Z]` bytes while `MapEntryName` preserves interior `[A-Z]` bytes and appends `"Entry"`.
3. `compile/link.go` (`compilerState.validateEnumStructure` and `compilerState.validateMessageStructure`) duplicates an interior structural-validation loop.
4. `compile/options.go` (`compilerState.lookupExtensionDescriptorInClosure` and `compilerState.lookupExtensionByNumberInClosure`) duplicates closure-visible extension traversal (~88% AST spine similarity).
5. `compile/sourceinfo.go` (`sourceInfoBuilder.emitMessageReservedDecl` and `sourceInfoBuilder.emitEnumReservedDecl`) duplicates reserved-range and reserved-name `SourceCodeInfo` location emission (~90% AST spine similarity).

## Resolution

1. Unify the descriptor dependency and visibility traversals in `descriptor` onto one canonical closure walker parameterized by edge policy and visitor callback.
2. Deduplicate `enumValueToPascalCase` in `compile/validate.go` onto `descriptor` (either deriving through `descriptor.MapEntryName` after ASCII-lowercasing the enum value name and trimming `"Entry"`, or adding an exported `UpperCamelCase` helper in `descriptor`) while preserving both interior-uppercase contracts.
3. Extract shared helpers in `compile/link.go`, `compile/options.go`, and `compile/sourceinfo.go` for repeated structural-validation loops, closure-visible extension lookup, and reserved-declaration `SourceCodeInfo` emission.
4. Verify `anneal check ./descriptor ./compile` reports zero findings and `go test -race ./descriptor ./compile ./internal/arch` passes.
5. Delete this issue document and its row in `docs/issues/README.md`.
