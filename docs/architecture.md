# Architecture

`protoc-go` is a pure-Go Protocol Buffers compiler, canonical formatter, edition feature resolver, incremental language-intelligence engine, and target-language-neutral plugin toolbox supporting Proto2, Proto3, Edition 2023, Edition 2024, and Edition 2026.

## Core Design Principles

- **Pure Go with zero CGO and zero `unsafe`:** All packages compile cleanly with `CGO_ENABLED=0` across Linux, macOS, Windows, and FreeBSD.
- **Strict acyclic package tiers:** Dependency direction is mechanically enforced by `internal/arch`. Lower tiers never import higher tiers, and core compiler packages never touch OS I/O or global runtime state.
- **Zero global registry touch:** Every compilation, descriptor projection, custom-option evaluation, `google.protobuf.Any` expansion, `MessageSet` codec, and plugin hydration operates over explicit per-compilation or per-snapshot registries rather than `protoregistry.GlobalFiles` or `protoregistry.GlobalTypes`.
- **Pure virtual source seams:** Core packages read `.proto` bytes exclusively through forward-slash `source.Resolver` interfaces. Host filesystem `-I` directory lookup and `<virtual>=<disk>` prefix mapping live strictly in the outer `source/hostfs` adapter with `os.Root` symlink confinement.
- **Lossless trivia CST and error recovery:** Lexing and parsing preserve 100% of original bytes (including comments and whitespace) and recover from syntax errors into partial declarations and span-accurate diagnostics.

## Tiered Package Layout

```text
Tier 0 (zero protobuf runtime deps)
  span      byte-offset Spans and 0-based \n / Tab-8 LineIndex coordinates
  diag      structured immutable Diagnostics, labels, ordering, human rendering
  token     infallible .proto/textformat lexer, trivia attachment, literal decoders

Tier 1 (lossless syntax & formatting)
  cst       Green/Red concrete syntax trees, structural sharing, SourceCodeInfo comments
  syntax    error-recovering .proto and aggregate option parser with zero-copy views
  format    zero-configuration canonical formatter conserving 100% of comments

Tier 2 (virtual sources, editions, descriptors, semantics)
  source      virtual forward-slash Resolver, path validation, map/io.FS/chain/overlay
  edition     FeatureSetDefaults compilation, inheritance, Proto2/Proto3 synthesis, visibility
  descriptor  canonical-pointer protoreflect graphs, RETENTION_SOURCE stripping, isolated registries
  wkt         embedded canonical 20-file google/protobuf/*.proto resolver and descriptor set
  compile     closure loading, C++ scoping, lowering, two-stage option/Any eval, SourceCodeInfo

Tier 3 (outer facades, incremental editor engine, plugins, host I/O)
  workspace      immutable Snapshot overlays, CST/summary link firewall, protocol-free LSP queries
  plugin         CodeGeneratorRequest projection, isolated hydration, plugin authoring, insertion points
  protoc (root)  pure convenience facade (Compile, Parse, Format, NewWorkspace)
  source/hostfs  isolated host filesystem -I / prefix-mapping adapter with os.Root confinement

Internal (non-public verification infrastructure)
  internal/arch        mechanical DAG, registry-isolation, ambient-I/O, and file-pairing proofs
  internal/testoracle  pinned differential reference compiler provisioning and admission harness
```

## Compilation Pipeline

1. **Lexing and lossless parsing (`token`, `cst`, `syntax`):** Input bytes become a token stream with attached leading and trailing trivia, assembled into an immutable position-independent Green CST wrapped by on-demand Red navigation cursors.
2. **Closure loading and summaries (`source`, `compile`):** Starting from entry virtual paths, `compile` resolves transitive `import`, `import public`, `import weak`, and `import option` closures in topological order, optionally appending the embedded `wkt` bundle. Trivia-insensitive `FileSummary` extraction captures every declaration shape needed for incremental invalidation.
3. **Scoping, editions, and lowering (`edition`, `compile`):** Symbols are indexed under C++ non-backtracking lexical scoping rules. Edition features inherit pre-order from file defaults down to declarations, legacy Proto2/Proto3 constructs synthesize matching effective features, and synthetic map entries, groups, and `json_name` defaults are lowered.
4. **Two-stage option evaluation and materialization (`descriptor`, `compile`):** Custom options, aggregate textformat literals, and `google.protobuf.Any` payloads evaluate against isolated registries built from the compiled closure. `SourceCodeInfo` spans and comments are synthesized from the lossless CST, and `descriptor.StripSourceRetention` produces runtime descriptors without mutating source-retained descriptors.

## Incremental Workspace Firewall (`workspace`)

`workspace.Workspace` exposes concurrency-safe immutable `Snapshot` values backed by copy-on-write overlays:

- **Content-addressed CST cache:** Editing a single file re-parses only changed buffers while sharing unchanged parsed trees across snapshots.
- **Declaration-summary link firewall:** Editing comments, formatting, or trivia inside a file leaves its `FileSummary` unchanged, allowing `Snapshot` queries to reuse previously linked semantic results while shifting `SourceCodeInfo` and diagnostic spans.
- **Protocol-free language intelligence:** `Locate`, `Definition`, `References`, `Hover`, `Completions`, `DocumentSymbols`, `WorkspaceSymbols`, `SemanticTokens`, `FoldingRanges`, `DocumentHighlights`, `SelectionRanges`, `UnusedImports`, `SuggestedImports`, and `Rename` operate purely over virtual paths and byte offsets without coupling to any transport or JSON-RPC schema.

## Verification Strategy

- **Mechanical architecture proofs (`internal/arch`):** Unit tests parse repository ASTs to verify tier DAG boundaries, absence of `protoregistry.GlobalFiles` or `protoregistry.GlobalTypes` access, ambient OS I/O confinement, and 1:1 file-to-test pairing.
- **Unit, property, and fuzz suites:** Core packages pair deterministic boundary matrices with `rapid` property tests, and standalone default-build `fuzz_test.go` targets cover untrusted parser, codec, wire, path, and editor inputs.
- **Differential conformance (`//go:build protocgo_oracle`):** Opt-in `oracle_test.go` suites compare emitted `FileDescriptorSet`, `SourceCodeInfo`, edition inheritance, `RETENTION_SOURCE` stripping, and plugin insertion-point output against a reproducibly built pinned reference compiler managed by `internal/testoracle`.
- **Specification bindings (`.stipulator/`):** Authoritative behavioral contracts in `docs/specs/` are bound to their implementing symbols and witnessing tests via `.stipulator/`.
