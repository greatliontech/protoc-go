# protoc-go

[![CI](https://github.com/greatliontech/protoc-go/actions/workflows/ci.yaml/badge.svg)](https://github.com/greatliontech/protoc-go/actions/workflows/ci.yaml)
[![Go Reference](https://pkg.go.dev/badge/github.com/greatliontech/protoc-go.svg)](https://pkg.go.dev/github.com/greatliontech/protoc-go)

`protoc-go` is a pure-Go Protocol Buffers compiler, formatter, editor intelligence engine, and code-generator plugin SDK supporting **Proto2**, **Proto3**, **Edition 2023**, **Edition 2024**, and **Edition 2026**.

## Highlights

- **Pure Go with zero CGO:** Compiles cleanly everywhere Go runs with `CGO_ENABLED=0` and no external `protoc` binary required.
- **Full Protobuf Editions support:** Compiles Proto2, Proto3, and Editions 2023 through 2026, including feature inheritance, custom feature extensions, `option` imports, and `export` / `local` symbol visibility.
- **Isolated registries:** Never reads or mutates `protoregistry.GlobalFiles` or `protoregistry.GlobalTypes`, so multiple independent or conflicting schemas can compile concurrently in the same process.
- **Virtual or disk sources:** Load `.proto` files from in-memory maps, `io/fs.FS`, layered overlays, or `-I` host directories, with all 20 standard `google/protobuf/*.proto` imports built in.
- **Built for tooling and editors:** Includes a zero-configuration `.proto` formatter, a lossless error-recovering parser, an incremental workspace for LSP features, and a complete `CodeGeneratorRequest` / `CodeGeneratorResponse` plugin toolkit.

## Install

```sh
go get github.com/greatliontech/protoc-go
```

## Quick Start

### Compile from Disk (`source/hostfs`)

Use `source/hostfs` when loading `.proto` schemas from `-I` include directories on disk:

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/greatliontech/protoc-go"
	"github.com/greatliontech/protoc-go/source/hostfs"
)

func main() {
	resolver, err := hostfs.New("./proto", "./third_party/proto")
	if err != nil {
		log.Fatal(err)
	}

	opts := protoc.DefaultCompileOptions()
	opts.Resolver = resolver
	opts.IncludeSourceInfo = true

	res, err := protoc.Compile(context.Background(), []string{"acme/v1/order.proto"}, opts)
	if err != nil {
		log.Fatal(err)
	}

	fd, _ := res.Set().FileByPath("acme/v1/order.proto")
	fmt.Println("compiled:", fd.Messages().ByName("Order").FullName())
}
```

`res.Set()` provides linked `protoreflect` descriptors along with isolated `ProtoRegistry()` and `Types()` resolvers ready for `protojson`, `prototext`, and `dynamicpb`, while `res.DescriptorSet()` emits a `google.protobuf.FileDescriptorSet`.

### Compile In-Memory Schemas (`source`)

Use `source.MustNewMap` (or `source.NewFS`) when compiling `.proto` definitions from memory, archives, or embedded filesystems without touching disk:

```go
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

res, err := protoc.Compile(ctx, []string{"acme/v1/order.proto"}, opts)
```

### Format and Parse `.proto` Files

Format `.proto` source bytes canonically while preserving comments, or parse incomplete files into a lossless syntax tree with structured diagnostics:

```go
formatted, err := protoc.Format(rawProtoBytes)

tree := protoc.Parse(rawProtoBytes, protoc.ParseOptions{
	File: "acme/v1/order.proto",
})
for _, d := range tree.Diagnostics() {
	fmt.Println(d.Format(tree.LineIndex()))
}
```

### Editor Workspace and Language Intelligence (`workspace`)

`workspace.Workspace` maintains immutable copy-on-write snapshots across open editor buffers and powers hover, completion, go-to-definition, find-references, diagnostics, and scope-aware renames:

```go
wsOpts := protoc.DefaultWorkspaceOptions()
wsOpts.Resolver = resolver
wsOpts.Files = []string{"acme/v1/order.proto"}

ws, err := protoc.NewWorkspace(wsOpts)
if err != nil {
	log.Fatal(err)
}

snap, err := ws.Snapshot().Update("acme/v1/order.proto", unsavedBufferBytes)
if err != nil {
	log.Fatal(err)
}

diags, err := snap.Diagnostics("acme/v1/order.proto")
hover, err := snap.Hover("acme/v1/order.proto", cursorByteOffset)
items, err := snap.Completions("acme/v1/order.proto", cursorByteOffset)
```

### Write or Host Codegen Plugins (`plugin`)

Use `plugin.Run` to author a `protoc-gen-*` plugin over `io.Reader` and `io.Writer` streams, or `plugin.BuildRequest` and `plugin.ApplyResponse` to host plugins directly from compiled results:

```go
err := plugin.Run(ctx, os.Stdin, os.Stdout, plugin.DefaultRunOptions(),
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

## Packages

Import the root `protoc` package for common tasks, or use the focused subpackages directly when building custom tooling:

| Area | Package | Purpose |
| :--- | :--- | :--- |
| **Facade** | `protoc` (root) | High-level entry points (`Compile`, `Parse`, `Format`, `NewWorkspace`). |
| **Compilation & Descriptors** | `compile` | Transitive closure loading, lexical scoping, option evaluation, and resilient `Partial` compilation. |
| | `descriptor` | Linked `protoreflect` descriptor graphs, `FileDescriptorSet` materialization, `RETENTION_SOURCE` stripping, and isolated type registries. |
| | `edition` | `FeatureSetDefaults` compilation and feature resolution from Proto2 through Edition 2026. |
| | `wkt` | Embedded standard `google/protobuf/*.proto` sources and prebuilt descriptors. |
| | `diag`, `span` | Structured diagnostics, byte-offset spans, and line/column coordinate conversion. |
| **Sources** | `source` | Virtual forward-slash `Resolver` interface plus in-memory map, `io/fs`, chain, and overlay adapters. |
| | `source/hostfs` | Host filesystem `-I` directory and `<virtual>=<disk>` prefix resolver with symlink confinement. |
| **Syntax & Formatting** | `format` | Zero-configuration `.proto` source formatter preserving all comments. |
| | `syntax`, `cst`, `token` | Error-recovering `.proto` and aggregate option parser, lossless concrete syntax trees, and lexer. |
| **Editor Intelligence** | `workspace` | Concurrency-safe incremental snapshots and protocol-free LSP queries (`Hover`, `Completions`, `Definition`, `References`, `Rename`, and more). |
| **Codegen Plugins** | `plugin` | `CodeGeneratorRequest` construction, isolated plugin hydration, `GeneratedFile` authoring, and insertion-point splicing. |

## Documentation and Contributing

- Compiler design, package layering, incremental workspace internals, and formal specifications: [docs/architecture.md](docs/architecture.md)
- Development workflow, test suites, and fuzzing: [CONTRIBUTING.md](CONTRIBUTING.md)
- Private vulnerability reporting: [SECURITY.md](SECURITY.md)
- License: [Apache-2.0](LICENSE)
