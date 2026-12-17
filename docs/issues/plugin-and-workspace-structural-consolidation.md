# Consolidate request builders in `plugin` and closure and field-number traversals in `workspace`

Lands: Defer until triggered by user (user-authorized deferral)

## Context

`anneal check ./plugin ./workspace` identifies four internal structural-consolidation items across Tier 3 (`plugin` and `workspace`) packages with zero exported API changes:

1. `plugin/request.go` (`BuildRequest` and `BuildRequestFromSet`) maintains two parallel visited-set closure walkers and two near-clone interior `FilesToGenerate` target-path validation and deduplication loops (~92% AST spine similarity).
2. `workspace/resolution.go` (`computeCSTImportClosures`) and `workspace/snapshot.go` (`Snapshot.readOnlyExtensionFiles` and `Snapshot.compileInternalWithMode`) maintain three separate visited-set and worklist import-closure walkers over snapshot file graphs.
3. `workspace/field_number.go` (`collectMessageFieldNumberState` and `nextAvailableEnumValueNumber`) duplicates `cst.KindReservedDecl` reserved-range interval collection loops (~97% AST spine similarity).

## Resolution

1. Factor `BuildRequest` and `BuildRequestFromSet` in `plugin/request.go` onto one shared target-validation, closure, and `CodeGeneratorRequest` assembly kernel.
2. Unify the snapshot import-closure traversals across `workspace/resolution.go` and `workspace/snapshot.go` onto one canonical graph walker, and extract one shared reserved-range interval collector in `workspace/field_number.go`.
3. Verify `anneal check ./plugin ./workspace` and `anneal check ./...` report zero findings and `go test -race ./...` passes.
4. Delete this issue document and its row in `docs/issues/README.md`.
