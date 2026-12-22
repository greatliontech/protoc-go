# Architecture

`protoc-go` is organized as an acyclic four-tier Go package graph separating pure syntax, virtual descriptor compilation, incremental editor analysis, and host filesystem adapters.

## Core Design Principles

- **Pure Go with zero CGO and zero `unsafe`:** All packages compile cleanly with `CGO_ENABLED=0` across Linux, macOS, Windows, and FreeBSD.
- **Strict acyclic package tiers:** Dependency direction is mechanically enforced by `internal/arch`. Lower tiers never import higher tiers, and core compiler packages never touch OS I/O or global runtime state.
- **Zero global registry state:** Every compilation, descriptor projection, custom-option evaluation, `google.protobuf.Any` expansion, `MessageSet` codec, and plugin hydration operates over explicit per-compilation or per-snapshot registries rather than `protoregistry.GlobalFiles` or `protoregistry.GlobalTypes`.
- **Pure virtual source seams:** Core packages read `.proto` bytes exclusively through forward-slash `source.Resolver` interfaces. Host filesystem `-I` directory lookup and `<virtual>=<disk>` prefix mapping live strictly in the outer `source/hostfs` adapter with `os.Root` symlink confinement.
- **Lossless trivia CST and error recovery:** Lexing and parsing preserve 100% of original bytes (including comments and whitespace) and recover from syntax errors into partial declarations and span-accurate diagnostics.

## Tiered Package Layout

| Tier | Package | Responsibility |
| :--- | :--- | :--- |
| **Tier 0** | `span` | Byte-offset `Span` values and `0`-based `\n` / `Tab-8` `LineIndex` conversion (including UTF-8 BOM handling). |
| **Tier 0** | `diag` | Structured lexical, syntax, and semantic `Diagnostic` values, secondary labeled spans, deterministic sorting, and human formatting. |
| **Tier 0** | `token` | Infallible edition-independent `.proto` and textformat-URL lexer, trivia attachment, and numeric, string, and bytes literal decoders. |
| **Tier 1** | `cst` | Immutable position-independent Green syntax nodes and tokens with structural sharing, Red navigation cursors, and `SourceCodeInfo` comment attachment. |
| **Tier 1** | `syntax` | Error-recovering `.proto` and `{ ... }` aggregate option parser with zero-copy typed syntax views across Proto2 through Edition 2026. |
| **Tier 1** | `format` | Canonical zero-configuration `.proto` source formatter preserving 100% of comments and semantic descriptors. |
| **Tier 2** | `source` | Pure virtual forward-slash `Resolver` interface, canonical path validation, in-memory map, `io/fs`, chain, and copy-on-write `Overlay` adapters. |
| **Tier 2** | `edition` | `FeatureSetDefaults` compilation and feature inheritance across Proto2, Proto3, and Editions 2023 through 2026, including custom `FeatureSet` extensions and `SymbolVisibility`. |
| **Tier 2** | `descriptor` | Canonical-pointer `protoreflect.FileDescriptor` graph, `FileDescriptorSet` materialization (`BuildFileDescriptorSet`), lossless `ToFileDescriptorProto`, `RETENTION_SOURCE` stripper, and `MessageSet`-capable isolated registries. |
| **Tier 2** | `wkt` | Embedded canonical 20-file `google/protobuf/*.proto` `source.Resolver`, pre-materialized `descriptor.Set`, and `descriptor.FallbackResolver`. |
| **Tier 2** | `compile` | Multi-file closure loading (`public`, `weak`, `option_dependency`), C++ lexical scoping, two-pass custom-option and `Any` evaluation, edition validation, `SourceCodeInfo` synthesis, and resilient `Partial` compilation. |
| **Tier 3** | `workspace` | Concurrency-safe immutable `Snapshot` overlays, content-addressed CST and declaration-summary link-firewall caching, and protocol-free LSP queries. |
| **Tier 3** | `plugin` | Target-language-neutral `CodeGeneratorRequest` projection and isolated hydration, pure `io.Reader` / `io.Writer` plugin authoring, capability gates, and `@@protoc_insertion_point` splicing with `GeneratedCodeInfo` offset shifting. |
| **Tier 3** | `protoc` (root) | Thin, pure convenience entry points (`Compile`, `Parse`, `Format`, `NewWorkspace`) over virtual sources and byte slices. |
| **Tier 3** | `source/hostfs` | Outer host filesystem `-I` include-directory and `<virtual>=<disk>` prefix-mapping `source.Resolver` with `os.Root` symlink confinement and shadowing detection. |
| **Internal** | `internal/arch` | Mechanical tier-DAG, registry-isolation, ambient-I/O, and file-pairing proofs. |
| **Internal** | `internal/protogen` | Shared test-only composable `rapid` property-testing generators for `.proto` trivia, ASTs, multi-file DAGs, descriptor multigraphs, and state machines. |
| **Internal** | `internal/testoracle` | Pinned differential reference compiler provisioning and admission harness. |

## Compilation Pipeline

1. **Lexing and lossless parsing (`token`, `cst`, `syntax`):** Input bytes become a token stream with attached leading and trailing trivia, assembled into an immutable position-independent Green CST wrapped by on-demand Red navigation cursors.
2. **Closure loading and summaries (`source`, `compile`):** Starting from entry virtual paths, `compile` resolves transitive `import`, `import public`, `import weak`, and `import option` closures in topological order, optionally appending the embedded `wkt` bundle. Trivia-insensitive `FileSummary` extraction captures every declaration shape needed for incremental invalidation.
3. **Scoping, editions, and lowering (`edition`, `compile`):** Symbols are indexed under C++ non-backtracking lexical scoping rules. Edition features inherit pre-order from file defaults down to declarations, legacy Proto2 and Proto3 constructs synthesize matching effective features, and synthetic map entries, groups, and `json_name` defaults are lowered.
4. **Two-stage option evaluation and materialization (`descriptor`, `compile`):** Custom options, aggregate textformat literals, and `google.protobuf.Any` payloads evaluate against isolated registries built from the compiled closure. `SourceCodeInfo` spans and comments are synthesized from the lossless CST, and `descriptor.StripSourceRetention` produces runtime descriptors without mutating source-retained descriptors.

## Incremental Workspace Firewall (`workspace`)

`workspace.Workspace` exposes concurrency-safe immutable `Snapshot` values backed by copy-on-write overlays:

- **Content-addressed CST cache:** Editing a single file re-parses only changed buffers while sharing unchanged parsed trees across snapshots.
- **Declaration-summary link firewall:** Editing comments, formatting, or trivia inside a file leaves its `FileSummary` unchanged, allowing `Snapshot` queries to reuse previously linked semantic results while shifting `SourceCodeInfo` and diagnostic spans.
- **Protocol-free language intelligence:** `Locate`, `Definition`, `References`, `Hover`, `Completions`, `DocumentSymbols`, `WorkspaceSymbols`, `SemanticTokens`, `FoldingRanges`, `DocumentHighlights`, `SelectionRanges`, `UnusedImports`, `SuggestedImports`, `SuggestFieldNumber`, `NextMessageFieldNumber`, `PlanImportEdit`, and `Rename` operate purely over virtual paths and byte offsets without coupling to any transport or JSON-RPC schema.

## Domain Specifications

Authoritative behavioral and wire contracts live under `docs/specs/`:

- [`specs/architecture.md`](specs/architecture.md): Tiered DAG, public package confinement, zero ambient I/O, zero global registries, and reference oracle pin and admission rules.
- [`specs/syntax.md`](specs/syntax.md): Coordinates, diagnostics, lexing, lossless CST, and error-recovering `.proto` and aggregate parsing.
- [`specs/formatting.md`](specs/formatting.md): Idempotent zero-config `.proto` formatting, header normalization, and comment conservation.
- [`specs/editions.md`](specs/editions.md): Edition admission, `FeatureSetDefaults`, inheritance, option lifetimes, visibility, proto limits, and naming styles.
- [`specs/compilation.md`](specs/compilation.md): Virtual source closures, C++ lexical scoping, descriptor materialization, custom options and `Any`, `RETENTION_SOURCE`, and `SourceCodeInfo`.
- [`specs/workspace.md`](specs/workspace.md): Immutable incremental snapshots, declaration-summary firewall, language intelligence, and module-root facade.
- [`specs/plugin.md`](specs/plugin.md): Topological `CodeGeneratorRequest` projection, isolated hydration, plugin authoring, capability gates, and insertion-point splicing.

## Verification Strategy

- **Mechanical architecture proofs (`internal/arch`):** Unit tests parse repository ASTs to verify tier DAG boundaries, absence of `protoregistry.GlobalFiles` or `protoregistry.GlobalTypes` access, ambient OS I/O confinement, and 1:1 file-to-test pairing.
- **Unit, property, and fuzz suites:** Core packages pair deterministic boundary matrices with `rapid` property tests backed by shared shrink-monotonic generators in `internal/protogen`, and standalone default-build `fuzz_test.go` targets cover untrusted parser, codec, wire, path, and editor inputs.
- **Differential conformance (`//go:build protocgo_oracle`):** Opt-in `oracle_test.go` suites compare emitted `FileDescriptorSet`, `SourceCodeInfo`, edition inheritance, `RETENTION_SOURCE` stripping, and plugin insertion-point output against a reproducibly built pinned reference compiler managed by `internal/testoracle`.
- **Specification bindings (`.stipulator/`):** Authoritative behavioral contracts in `docs/specs/` are bound to their implementing symbols and witnessing tests via `.stipulator/`.
