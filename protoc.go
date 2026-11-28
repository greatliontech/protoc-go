// Package protoc provides pure convenience entry points for Protocol Buffers
// parsing, canonical formatting, multi-edition semantic compilation, and
// incremental workspace analysis over virtual sources and byte slices.
//
// Each stage of the compiler toolbox is also exposed directly as an orthogonal
// public subpackage (`span`, `diag`, `token`, `cst`, `syntax`, `format`,
// `source`, `source/hostfs`, `edition`, `descriptor`, `wkt`, `compile`,
// `workspace`, and `plugin`) with zero CGO and zero global registry state.
package protoc

import (
	"context"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/format"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/workspace"
)

// CompileOptions configures a pure virtual Compile invocation. Use
// DefaultCompileOptions() for standard compiler defaults
// (`IncludeStandardImports: true`, `IncludeImports: true`).
type CompileOptions struct {
	// Resolver loads virtual .proto source files by canonical forward-slash path.
	Resolver source.Resolver

	// IncludeStandardImports appends the canonical 20-file embedded
	// google/protobuf/*.proto bundle behind Resolver when true.
	IncludeStandardImports bool

	// IncludeImports includes transitive dependency and option_dependency files
	// in Result.DescriptorSet() in post-order topological order when true.
	IncludeImports bool

	// IncludeSourceInfo attaches google.protobuf.SourceCodeInfo to emitted
	// FileDescriptorProtos when true.
	IncludeSourceInfo bool

	// RetainSourceOptions preserves RETENTION_SOURCE options on
	// Result.DescriptorSet() when true.
	RetainSourceOptions bool

	// RequireSyntaxIdentifier requires an explicit `syntax` or `edition` header.
	RequireSyntaxIdentifier bool

	// AllowUnstable admits EDITION_UNSTABLE (9999) when true.
	AllowUnstable bool

	// StrictUnusedImports upgrades unused-import warnings on direct entry files
	// to errors when true.
	StrictUnusedImports bool

	// Partial enables resilient partial compilation for incomplete in-editor
	// buffers, returning (*compile.Result, nil) alongside diagnostics.
	Partial bool
}

// DefaultCompileOptions returns standard CompileOptions
// (`IncludeStandardImports: true`, `IncludeImports: true`).
func DefaultCompileOptions() CompileOptions {
	return CompileOptions{
		IncludeStandardImports: true,
		IncludeImports:         true,
	}
}

// ParseOptions configures a pure lossless Parse invocation. Its zero value
// equals DefaultParseOptions().
type ParseOptions struct {
	// File names the virtual source path attached to emitted diagnostics.
	File string

	// RequireSyntaxIdentifier requires an explicit file-initial `syntax` or
	// `edition` declaration instead of defaulting to implicit Proto2.
	RequireSyntaxIdentifier bool
}

// DefaultParseOptions returns default ParseOptions.
func DefaultParseOptions() ParseOptions {
	return ParseOptions{}
}

// WorkspaceOptions configures an incremental Workspace over virtual .proto
// sources. Use DefaultWorkspaceOptions() for standard defaults
// (`IncludeStandardImports: true`).
type WorkspaceOptions struct {
	// Resolver resolves virtual forward-slash .proto paths for workspace and
	// dependency files.
	Resolver source.Resolver

	// Files lists initial editable workspace .proto paths known in Resolver.
	Files []string

	// ReadOnlyFiles lists additional visible .proto paths from read-only
	// dependencies.
	ReadOnlyFiles []string

	// IncludeStandardImports exposes the canonical 20-file embedded
	// google/protobuf/*.proto bundle as read-only standard imports when true.
	IncludeStandardImports bool

	// RequireSyntaxIdentifier requires an explicit `syntax` or `edition` header.
	RequireSyntaxIdentifier bool

	// AllowUnstable admits EDITION_UNSTABLE (9999) when true.
	AllowUnstable bool

	// StrictUnusedImports upgrades unused-import warnings on direct entry files
	// to errors when true.
	StrictUnusedImports bool
}

// DefaultWorkspaceOptions returns standard WorkspaceOptions
// (`IncludeStandardImports: true`).
func DefaultWorkspaceOptions() WorkspaceOptions {
	return WorkspaceOptions{
		IncludeStandardImports: true,
	}
}

// Compile compiles the reachable transitive closure of entries against
// opts.Resolver into linked FileDescriptorProtos and an isolated *descriptor.Set,
// honoring ctx cancellation before and during virtual source loading.
func Compile(ctx context.Context, entries []string, opts CompileOptions) (*compile.Result, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	resolver := opts.Resolver
	if ctx != nil && resolver != nil {
		resolver = contextResolver{ctx: ctx, inner: resolver}
	}
	res, err := compile.Compile(entries, compile.Options{
		Resolver:                resolver,
		IncludeStandardImports:  opts.IncludeStandardImports,
		IncludeImports:          opts.IncludeImports,
		IncludeSourceInfo:       opts.IncludeSourceInfo,
		RetainSourceOptions:     opts.RetainSourceOptions,
		RequireSyntaxIdentifier: opts.RequireSyntaxIdentifier,
		AllowUnstable:           opts.AllowUnstable,
		StrictUnusedImports:     opts.StrictUnusedImports,
		Partial:                 opts.Partial,
	})
	if ctx != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
	}
	return res, err
}

// Parse parses src into a lossless, error-recovering *syntax.Tree.
func Parse(src []byte, opts ParseOptions) *syntax.Tree {
	return syntax.Parse(src, syntax.Options{
		File:                    opts.File,
		RequireSyntaxIdentifier: opts.RequireSyntaxIdentifier,
	})
}

// Format rewrites src into canonical zero-configuration .proto form, or returns
// a *format.ParseError wrapping format.ErrParse when src has syntax errors.
func Format(src []byte) ([]byte, error) {
	return format.Format(src)
}

// NewWorkspace constructs a concurrency-safe incremental *workspace.Workspace
// over caller-supplied virtual sources.
func NewWorkspace(opts WorkspaceOptions) (*workspace.Workspace, error) {
	return workspace.New(workspace.Options{
		Resolver:                opts.Resolver,
		Files:                   opts.Files,
		ReadOnlyFiles:           opts.ReadOnlyFiles,
		IncludeStandardImports:  opts.IncludeStandardImports,
		RequireSyntaxIdentifier: opts.RequireSyntaxIdentifier,
		AllowUnstable:           opts.AllowUnstable,
		StrictUnusedImports:     opts.StrictUnusedImports,
	})
}

type contextResolver struct {
	ctx   context.Context
	inner source.Resolver
}

func (r contextResolver) Open(path string) ([]byte, error) {
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	return r.inner.Open(path)
}
