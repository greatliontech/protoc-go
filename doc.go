// Package protoc provides pure convenience entry points for Protocol Buffers
// parsing, canonical formatting, multi-edition semantic compilation, and
// incremental workspace analysis over virtual sources and byte slices.
//
// Each stage of the compiler toolbox is also exposed directly as an orthogonal
// public subpackage (span, diag, token, cst, syntax, format, source,
// source/hostfs, edition, descriptor, wkt, compile, workspace, and plugin) with
// zero CGO, zero unsafe, and zero global registry state.
//
// Core entry points:
//
//   - [Compile] compiles virtual .proto closures across Proto2, Proto3, and
//     Editions 2023 through 2026 into linked descriptors and SourceCodeInfo.
//   - [Parse] builds a lossless, error-recovering concrete syntax tree.
//   - [Format] rewrites valid .proto sources into zero-configuration canonical form.
//   - [NewWorkspace] creates a concurrency-safe incremental workspace snapshot
//     engine for editor and language-server queries.
package protoc
