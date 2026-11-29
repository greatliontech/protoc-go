# protoc-go — Incremental Workspace Snapshots, Language Intelligence, and Root Facade

Incremental workspace analysis and the module-root facade layer concurrency-safe snapshot queries and pure convenience entry points over `protoc-go`'s syntax, formatting, edition, and compilation tiers.

## Immutable Snapshots and Declaration-Summary Incremental Equivalence

**REQ-workspace-incremental-snapshots** (invariant): Incremental workspace analysis MUST model source state through immutable, concurrency-safe snapshots and file overlays (`open`, `update`, `create`, `delete` over virtual forward-slash paths, with optional pre-materialized `descriptor.Set` dependency graphs when source text is absent and virtual source resolvers/overlays taking precedence), memoizing per-file lossless CST parsing by content digest and isolating cross-file linking behind a trivia-insensitive per-file declaration and import summary so comment, whitespace, and body-local edits do not invalidate unchanged downstream importers, while guaranteeing that compiling any target set after arbitrary sequences of incremental snapshot transitions yields bit-for-bit identical `FileDescriptorProto`s, resolved features, and diagnostics to a cold batch compilation of the resulting file state.

## Protocol-Free Error-Tolerant Language Intelligence

**REQ-workspace-language-intelligence** (behavior): Incremental workspace analysis MUST expose protocol-agnostic Go domain queries over byte offsets and byte-offset `Span`s — cursor token/declaration resolution, go-to-definition, find-references across the workspace snapshot and canonical well-known types, unused-import detection (preserving `import public` and re-exporting imports, and returning none while errors exist), hover models (signature, deprecation, wire tag/type, resolved `FeatureSet`, descriptor, and stripped leading documentation), context-aware completions (visible import paths, scoped message/enum/service types, built-in and custom options, `FeatureSet` fields/values, and next available field numbers), document and workspace symbol trees, semantic token spans/classifications/modifiers, folding ranges, and collision-checked cross-file symbol/package rename edit plans (refusing edits to read-only dependencies, pre-materialized descriptors, or well-known types) — degrading gracefully over syntactically incomplete buffers using error-recovered CSTs and partial symbol scopes.

## Thin, Pure Module-Root Facade

**REQ-workspace-root-facade** (structural): The module root (`package protoc`) MUST expose only pure convenience entry points (`Compile`, `Parse`, `Format`, and `NewWorkspace`) and their dedicated option/result values over caller-supplied virtual sources and byte slices, defining zero grab-bag type-alias re-exports of subpackage types and reading zero ambient filesystem, environment, or global-registry state.
