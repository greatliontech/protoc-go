# protoc-go

[![CI](https://github.com/greatliontech/protoc-go/actions/workflows/ci.yaml/badge.svg)](https://github.com/greatliontech/protoc-go/actions/workflows/ci.yaml)
[![Go Reference](https://pkg.go.dev/badge/github.com/greatliontech/protoc-go.svg)](https://pkg.go.dev/github.com/greatliontech/protoc-go)

`protoc-go` (`github.com/greatliontech/protoc-go`) is a modular, pure-Go Protocol Buffers compiler, canonical formatter, edition feature resolver, incremental language-intelligence engine, and target-language-neutral code-generator plugin toolbox spanning **Proto2**, **Proto3**, **Edition 2023**, **Edition 2024**, and **Edition 2026**.

## Install

```sh
go get github.com/greatliontech/protoc-go
```

## Core Properties

- **100% Pure Go (`CGO_ENABLED=0`, zero `unsafe`):** Built from small, orthogonal public packages with mechanically enforced acyclic tier boundaries.
- **Zero Global Registry State:** Never reads or mutates `protoregistry.GlobalFiles` or `protoregistry.GlobalTypes`. Every compilation, custom-option evaluation, `google.protobuf.Any` expansion, `MessageSet` codec, and plugin hydration operates over isolated per-compilation or per-snapshot registries.
- **Pure Virtual I/O Seams:** Core lexing, parsing, formatting, edition resolution, descriptor linking, compilation, incremental workspaces, and plugin execution operate strictly over byte slices, `io.Reader` and `io.Writer` streams, and virtual forward-slash `source.Resolver` interfaces. Host filesystem `-I` directory resolution lives in the isolated outer `source/hostfs` adapter with `os.Root` symlink confinement.
- **Lossless Trivia CST & Error-Recovering Parsing:** Concatenating the token and trivia leaves of any parsed syntax tree reproduces the original `.proto` bytes 100% verbatim, and syntax errors recover into partial declarations and spans so formatters, linters, and LSP servers work seamlessly on incomplete in-editor buffers.
- **Differential Reference Conformance:** Verified against a pinned, reproducibly built reference compiler oracle across `FileDescriptorSet` output, `SourceCodeInfo` spans and comments, `option_dependency`, `SymbolVisibility` (`export` and `local`), `RETENTION_SOURCE` stripping, `FeatureSetDefaults`, and `CodeGeneratorRequest` / `CodeGeneratorResponse` insertion points.

---

## Package Architecture

See [docs/architecture.md](docs/architecture.md) for pipeline details and tier diagrams.

| Tier | Package | Responsibility |
| :--- | :--- | :--- |
| **Tier 0** | `span` | Byte-offset `Span`s and `0`-based `\n` / `Tab-8` line-column `LineIndex` conversion (including UTF-8 BOM handling). |
| **Tier 0** | `diag` | Structured lexical, syntax, and semantic `Diagnostic` values, deterministic sorting, and human/machine rendering. |
| **Tier 0** | `token` | Infallible edition-independent `.proto` and textformat-URL lexer, trivia attachment, and numeric/string/bytes literal decoders. |
| **Tier 1** | `cst` | Immutable position-independent Green syntax nodes/tokens with structural sharing, Red navigation cursors, and `SourceCodeInfo` comment attachment. |
| **Tier 1** | `syntax` | Error-recovering `.proto` and `{ ... }` aggregate option parser with zero-copy typed syntax views across `Proto2` through `Edition 2026`. |
| **Tier 1** | `format` | Canonical zero-configuration `.proto` source formatter preserving 100% of comments and semantic descriptors. |
| **Tier 2** | `source` | Pure virtual forward-slash `Resolver` interface, canonical path validation, in-memory map, `io/fs`, chain, and copy-on-write `Overlay` adapters. |
| **Tier 2** | `edition` | `FeatureSetDefaults` compilation and feature inheritance across `Proto2`, `Proto3`, and `Editions 2023–2026`, including custom `FeatureSet` extensions and `SymbolVisibility`. |
| **Tier 2** | `descriptor` | Canonical-pointer `protoreflect.FileDescriptor` graph, `.binpb` `FileDescriptorSet` loader, lossless `ToFileDescriptorProto`, `RETENTION_SOURCE` stripper, and `MessageSet`-capable isolated registries. |
| **Tier 2** | `wkt` | Embedded canonical 20-file `google/protobuf/*.proto` `source.Resolver`, pre-materialized `descriptor.Set`, and `descriptor.FallbackResolver`. |
| **Tier 2** | `compile` | Multi-file closure loading (`public`, `weak`, `option_dependency`), C++ lexical scoping, two-pass custom-option & `Any` evaluation, edition validation, `SourceCodeInfo` synthesis, and resilient `Partial` compilation. |
| **Tier 3** | `workspace` | Concurrency-safe immutable `Snapshot` overlays, content-addressed CST & declaration-summary link-firewall caching, and protocol-free LSP queries (`Locate`, `Definition`, `References`, `Hover`, `Completions`, `DocumentSymbols`, `WorkspaceSymbols`, `SemanticTokens`, `FoldingRanges`, `SelectionRanges`, `Rename`). |
| **Tier 3** | `plugin` | Target-language-neutral `CodeGeneratorRequest` projection & isolated hydration, pure `io.Reader`/`io.Writer` plugin authoring (`Run`, `Execute`, `Response`, `GeneratedFile`), capability gates, and `@@protoc_insertion_point` splicing with `GeneratedCodeInfo` offset shifting. |
| **Tier 3** | `protoc` (root) | Thin, pure convenience entry points (`Compile`, `Parse`, `Format`, `NewWorkspace`) over virtual sources and byte slices. |
| **Tier 3** | `source/hostfs` | Outer host filesystem `-I` include-directory and `<virtual>=<disk>` prefix-mapping `source.Resolver` with `os.Root` symlink confinement and shadowing detection. |

---

## Quick Start

### Compile Virtual `.proto` Schemas

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/greatliontech/protoc-go"
	"github.com/greatliontech/protoc-go/source"
)

func main() {
	opts := protoc.DefaultCompileOptions()
	opts.Resolver = source.MustNewMap(map[string][]byte{
		"acme/v1/order.proto": []byte(`edition = "2026";
package acme.v1;

import "google/protobuf/timestamp.proto";

export message Order {
  string id = 1;
  google.protobuf.Timestamp created_at = 2;
}
`),
	})
	opts.IncludeSourceInfo = true
	opts.RetainSourceOptions = true

	res, err := protoc.Compile(context.Background(), []string{"acme/v1/order.proto"}, opts)
	if err != nil {
		log.Fatal(err)
	}
	file, _ := res.Set().FileByPath("acme/v1/order.proto")
	fmt.Println("compiled message:", file.Messages().ByName("Order").FullName())
}
```

### Host `-I` Include Directories (`source/hostfs`)

```go
resolver, err := hostfs.New("./proto", "./third_party/proto")
if err != nil {
	log.Fatal(err)
}
opts := protoc.DefaultCompileOptions()
opts.Resolver = resolver
res, err := protoc.Compile(ctx, []string{"acme/v1/order.proto"}, opts)
```

### Canonical Formatting & Lossless Parsing

```go
formatted, err := protoc.Format(rawProtoBytes)
tree := protoc.Parse(rawProtoBytes, protoc.ParseOptions{File: "acme/v1/order.proto"})
```

### Incremental Workspace & Language Intelligence (`workspace`)

```go
wsOpts := protoc.DefaultWorkspaceOptions()
wsOpts.Resolver = resolver
wsOpts.Files = []string{"acme/v1/order.proto"}

ws, err := protoc.NewWorkspace(wsOpts)
if err != nil {
	log.Fatal(err)
}
snap, err := ws.Snapshot().Update("acme/v1/order.proto", updatedBufferBytes)
if err != nil {
	log.Fatal(err)
}
hover, err := snap.Hover("acme/v1/order.proto", cursorByteOffset)
```

### Code-Generator Plugin Protocol & Authoring (`plugin`)

```go
err := plugin.Run(ctx, inReader, outWriter, plugin.DefaultRunOptions(),
	func(ctx context.Context, req *plugin.Request, resp *plugin.Response) error {
		for _, f := range req.FilesToGenerate() {
			gf, err := resp.NewGeneratedFile(f.Path() + ".txt")
			if err != nil {
				return err
			}
			gf.P("// Generated from ", f.Path())
		}
		return nil
	},
)
```

---

## Specifications & Verification

Canonical behavioral and structural specifications live in [`docs/specs/`](./docs/specs/):

- [`architecture.md`](./docs/specs/architecture.md) — Tiered DAG, public package confinement, zero ambient I/O, zero global registries, and reference oracle pin/admission rules.
- [`syntax.md`](./docs/specs/syntax.md) — Coordinates, diagnostics, lexing, lossless CST, and error-recovering `.proto` & aggregate parsing.
- [`formatting.md`](./docs/specs/formatting.md) — Idempotent zero-config `.proto` formatting, header normalization, and comment conservation.
- [`editions.md`](./docs/specs/editions.md) — Edition admission, `FeatureSetDefaults`, inheritance, option lifetimes, visibility, proto limits, and naming styles.
- [`compilation.md`](./docs/specs/compilation.md) — Virtual source closures, C++ lexical scoping, descriptor materialization, custom options/`Any`, `RETENTION_SOURCE`, and `SourceCodeInfo`.
- [`workspace.md`](./docs/specs/workspace.md) — Immutable incremental snapshots, declaration-summary firewall, language intelligence, and module-root facade.
- [`plugin.md`](./docs/specs/plugin.md) — Topological `CodeGeneratorRequest` projection, isolated hydration, plugin authoring, capability gates, and insertion-point splicing.

Run the pure-Go race test suite:

```sh
go test -race -count=1 ./...
```

Run the full verification suite (`gofmt`, `go mod tidy -diff`, cross-OS `go vet`, pure-Go `-race` tests, differential reference-oracle suite, and `stipulator` contract verification):

```sh
task check
```

## Contributing & Security

- Contribution guidelines and fuzzing instructions: [CONTRIBUTING.md](CONTRIBUTING.md)
- Private vulnerability reporting: [SECURITY.md](SECURITY.md)
- License: [Apache-2.0](LICENSE)
