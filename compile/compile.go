package compile

import (
	"slices"
	"sync"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

// Options configures semantic .proto compilation. Use DefaultOptions() for
// standard compiler defaults (`IncludeStandardImports: true`,
// `IncludeImports: true`).
type Options struct {
	// Resolver loads virtual .proto source files by canonical forward-slash path.
	Resolver source.Resolver

	// IncludeStandardImports appends the canonical 20-file embedded
	// google/protobuf/*.proto bundle behind Resolver when true.
	IncludeStandardImports bool

	// IncludeImports includes transitive dependency and option_dependency files
	// in Result.DescriptorSet() in post-order topological order when true; when
	// false, Result.DescriptorSet() contains only the direct entry files (still
	// topologically ordered relative to one another).
	IncludeImports bool

	// IncludeSourceInfo attaches google.protobuf.SourceCodeInfo to emitted
	// FileDescriptorProtos when true.
	IncludeSourceInfo bool

	// RetainSourceOptions preserves RETENTION_SOURCE options on
	// Result.DescriptorSet() when true; when false, Result.DescriptorSet()
	// projects runtime-retention FileDescriptorProtos.
	RetainSourceOptions bool

	// RequireSyntaxIdentifier requires an explicit `syntax` or `edition` header.
	RequireSyntaxIdentifier bool

	// AllowUnstable admits EDITION_UNSTABLE (9999) when true.
	AllowUnstable bool

	// StrictUnusedImports upgrades unused-import warnings on direct entry files
	// to errors when true.
	StrictUnusedImports bool

	// Partial enables resilient partial compilation for incomplete in-editor
	// buffers: Compile returns (*Result, nil) with partial CSTs, FileSummary
	// skeletons, SymbolTable entries, and best-effort descriptors even when
	// lexical, syntax, or semantic error diagnostics are present.
	Partial bool

	// Trees optionally supplies pre-parsed *syntax.Tree instances keyed by
	// canonical virtual path (avoiding re-parsing unchanged files in workspace
	// snapshots).
	Trees map[string]*syntax.Tree

	// Summaries optionally supplies pre-extracted *FileSummary instances keyed
	// by canonical virtual path.
	Summaries map[string]*FileSummary

	// Descriptors optionally supplies pre-materialized *descriptor.File entries
	// resolved when source text is absent from Resolver and standard imports.
	Descriptors *descriptor.Set
}

// DefaultOptions returns the standard compiler Options (`IncludeStandardImports:
// true`, `IncludeImports: true`).
func DefaultOptions() Options {
	return Options{
		IncludeStandardImports: true,
		IncludeImports:         true,
	}
}

// CompiledFile holds the parsed syntax tree, trivia-insensitive FileSummary,
// source- and runtime-retention FileDescriptorProtos, materialized *descriptor.File,
// and referenced symbols for a single compiled .proto file.
type CompiledFile struct {
	path        string
	directInput bool
	tree        *syntax.Tree
	summary     *FileSummary
	sourceFDP   *descriptorpb.FileDescriptorProto
	sourceSCI   *descriptorpb.SourceCodeInfo
	extResolver protoregistry.ExtensionTypeResolver
	runtimeOnce sync.Once
	runtimeFDP  *descriptorpb.FileDescriptorProto
	runtimeSCI  *descriptorpb.SourceCodeInfo
	desc        *descriptor.File
	refs        []protoreflect.FullName
}

// Path returns the canonical virtual forward-slash path of f.
func (f *CompiledFile) Path() string {
	if f == nil {
		return ""
	}
	return f.path
}

// IsDirectInput reports whether f was one of the requested entry files passed
// to Compile.
func (f *CompiledFile) IsDirectInput() bool {
	return f != nil && f.directInput
}

// Tree returns f's lossless parsed *syntax.Tree.
func (f *CompiledFile) Tree() *syntax.Tree {
	if f == nil {
		return nil
	}
	return f.tree
}

// Summary returns f's trivia-insensitive structural *FileSummary.
func (f *CompiledFile) Summary() *FileSummary {
	if f == nil {
		return nil
	}
	return f.summary
}

// SourceProto returns a defensive deep copy of f's source-retention
// FileDescriptorProto.
func (f *CompiledFile) SourceProto() *descriptorpb.FileDescriptorProto {
	if f == nil || f.sourceFDP == nil {
		return nil
	}
	cloned := proto.Clone(f.sourceFDP).(*descriptorpb.FileDescriptorProto)
	cloned.SourceCodeInfo = cloneSourceCodeInfo(f.sourceSCI)
	return cloned
}

// RuntimeProto returns a defensive deep copy of f's runtime-retention
// FileDescriptorProto (with RETENTION_SOURCE options stripped).
func (f *CompiledFile) RuntimeProto() *descriptorpb.FileDescriptorProto {
	if f == nil {
		return nil
	}
	f.runtimeOnce.Do(func() {
		if f.runtimeFDP == nil && f.sourceFDP != nil {
			src := proto.Clone(f.sourceFDP).(*descriptorpb.FileDescriptorProto)
			src.SourceCodeInfo = cloneSourceCodeInfo(f.sourceSCI)
			rt := descriptor.StripSourceRetention(src, f.extResolver)
			if rt != nil {
				f.runtimeSCI = rt.SourceCodeInfo
				rt.SourceCodeInfo = nil
				f.runtimeFDP = rt
			}
		}
	})
	if f.runtimeFDP == nil {
		return nil
	}
	cloned := proto.Clone(f.runtimeFDP).(*descriptorpb.FileDescriptorProto)
	cloned.SourceCodeInfo = cloneSourceCodeInfo(f.runtimeSCI)
	return cloned
}

func cloneSourceCodeInfo(src *descriptorpb.SourceCodeInfo) *descriptorpb.SourceCodeInfo {
	if src == nil {
		return nil
	}
	sr := src.ProtoReflect()
	if len(sr.GetUnknown()) > 0 {
		return proto.Clone(src).(*descriptorpb.SourceCodeInfo)
	}
	hasExt := false
	sr.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		if fd.IsExtension() {
			hasExt = true
			return false
		}
		return true
	})
	if hasExt {
		return proto.Clone(src).(*descriptorpb.SourceCodeInfo)
	}
	srcLocs := src.Location
	if len(srcLocs) == 0 {
		return &descriptorpb.SourceCodeInfo{}
	}
	totalInts := 0
	totalDetached := 0
	totalStrPtrs := 0
	for _, loc := range srcLocs {
		if loc == nil {
			continue
		}
		if len(loc.ProtoReflect().GetUnknown()) > 0 {
			return proto.Clone(src).(*descriptorpb.SourceCodeInfo)
		}
		totalInts += len(loc.Path) + len(loc.Span)
		totalDetached += len(loc.LeadingDetachedComments)
		if loc.LeadingComments != nil {
			totalStrPtrs++
		}
		if loc.TrailingComments != nil {
			totalStrPtrs++
		}
	}

	locs := make([]descriptorpb.SourceCodeInfo_Location, len(srcLocs))
	locPtrs := make([]*descriptorpb.SourceCodeInfo_Location, len(srcLocs))
	var ints []int32
	if totalInts > 0 {
		ints = make([]int32, totalInts)
	}
	var detached []string
	if totalDetached > 0 {
		detached = make([]string, totalDetached)
	}
	var strVals []string
	if totalStrPtrs > 0 {
		strVals = make([]string, totalStrPtrs)
	}

	intOff := 0
	detOff := 0
	strOff := 0
	for i, loc := range srcLocs {
		dst := &locs[i]
		locPtrs[i] = dst
		if loc == nil {
			continue
		}
		if n := len(loc.Path); n > 0 {
			p := ints[intOff : intOff+n : intOff+n]
			copy(p, loc.Path)
			dst.Path = p
			intOff += n
		}
		if n := len(loc.Span); n > 0 {
			sp := ints[intOff : intOff+n : intOff+n]
			copy(sp, loc.Span)
			dst.Span = sp
			intOff += n
		}
		if loc.LeadingComments != nil {
			strVals[strOff] = *loc.LeadingComments
			dst.LeadingComments = &strVals[strOff]
			strOff++
		}
		if loc.TrailingComments != nil {
			strVals[strOff] = *loc.TrailingComments
			dst.TrailingComments = &strVals[strOff]
			strOff++
		}
		if n := len(loc.LeadingDetachedComments); n > 0 {
			d := detached[detOff : detOff+n : detOff+n]
			copy(d, loc.LeadingDetachedComments)
			dst.LeadingDetachedComments = d
			detOff += n
		}
	}
	return &descriptorpb.SourceCodeInfo{Location: locPtrs}
}

// Descriptor returns f's canonical-pointer *descriptor.File (may be nil in
// Partial mode when f could not be materialized).
func (f *CompiledFile) Descriptor() *descriptor.File {
	if f == nil {
		return nil
	}
	return f.desc
}

// ReferencedSymbols returns a defensive copy of all distinct non-package symbol
// FullNames resolved from f.
func (f *CompiledFile) ReferencedSymbols() []protoreflect.FullName {
	if f == nil {
		return nil
	}
	return slices.Clone(f.refs)
}

// Result holds the complete output of a Compile invocation.
type Result struct {
	opts      Options
	entries   []string
	files     []*CompiledFile
	direct    []*CompiledFile
	byPath    map[string]*CompiledFile
	syms      *SymbolTable
	set       *descriptor.Set
	diags     []diag.Diagnostic
	hasErrors bool
}

// Entries returns a defensive copy of the caller-supplied entry paths in their
// original invocation order.
func (r *Result) Entries() []string {
	if r == nil {
		return nil
	}
	return slices.Clone(r.entries)
}

// Files returns a fresh slice of all compiled files in the reachable closure in
// deterministic post-order topological dependency order.
func (r *Result) Files() []*CompiledFile {
	if r == nil {
		return nil
	}
	return slices.Clone(r.files)
}

// DirectFiles returns a fresh slice of the direct entry files in topological
// order.
func (r *Result) DirectFiles() []*CompiledFile {
	if r == nil {
		return nil
	}
	return slices.Clone(r.direct)
}

// FileByPath looks up a CompiledFile in r by canonical virtual path.
func (r *Result) FileByPath(path string) (*CompiledFile, bool) {
	if r == nil {
		return nil, false
	}
	cf, ok := r.byPath[path]
	return cf, ok
}

// Symbols returns the compilation-local *SymbolTable.
func (r *Result) Symbols() *SymbolTable {
	if r == nil {
		return nil
	}
	return r.syms
}

// Set returns the materialized *descriptor.Set with isolated protoregistry.Files
// and MessageSet-capable *descriptor.Types registries.
func (r *Result) Set() *descriptor.Set {
	if r == nil {
		return nil
	}
	return r.set
}

// DescriptorSet constructs a fresh FileDescriptorSet honoring
// Options.IncludeImports and Options.RetainSourceOptions.
func (r *Result) DescriptorSet() *descriptorpb.FileDescriptorSet {
	if r == nil {
		return &descriptorpb.FileDescriptorSet{}
	}
	srcList := r.files
	if !r.opts.IncludeImports {
		srcList = r.direct
	}
	out := &descriptorpb.FileDescriptorSet{
		File: make([]*descriptorpb.FileDescriptorProto, 0, len(srcList)),
	}
	for _, cf := range srcList {
		if r.opts.RetainSourceOptions {
			if p := cf.SourceProto(); p != nil {
				out.File = append(out.File, p)
			}
		} else {
			if p := cf.RuntimeProto(); p != nil {
				out.File = append(out.File, p)
			}
		}
	}
	return out
}

// Diagnostics returns a defensive copy of all lexical, syntax, and semantic
// diagnostics sorted in deterministic source order.
func (r *Result) Diagnostics() []diag.Diagnostic {
	if r == nil {
		return nil
	}
	out := make([]diag.Diagnostic, len(r.diags))
	for i, d := range r.diags {
		out[i] = d.Clone()
	}
	return out
}

// HasErrors reports whether r contains any error-severity diagnostic.
func (r *Result) HasErrors() bool {
	return r != nil && r.hasErrors
}

// Compile compiles the reachable transitive closure of entries against
// opts.Resolver into linked FileDescriptorProtos and an isolated *descriptor.Set.
// In strict mode (`opts.Partial == false`), Compile returns a *Error whenever
// any error-severity diagnostic occurs; in Partial mode (`opts.Partial == true`),
// Compile returns (*Result, nil) alongside r.Diagnostics() for live editor use.
func Compile(entries []string, opts Options) (*Result, error) {
	closure, loadDiags := loadClosure(entries, opts.Resolver, closureOptions{
		IncludeStandardImports:  opts.IncludeStandardImports,
		RequireSyntaxIdentifier: opts.RequireSyntaxIdentifier,
		Trees:                   opts.Trees,
		Summaries:               opts.Summaries,
		Descriptors:             opts.Descriptors,
		Resilient:               opts.Partial,
	})

	cs := newCompilerState(closure, lowerConfig{
		includeStd:          opts.IncludeStandardImports,
		includeSourceInfo:   opts.IncludeSourceInfo,
		strictUnusedImports: opts.StrictUnusedImports,
		allowUnstable:       opts.AllowUnstable,
		resilient:           opts.Partial,
		descriptors:         opts.Descriptors,
	}, loadDiags)
	cs.lowerAndLinkAll()
	cs.evaluateOptionsAndValidateAll()

	diags := cs.bag.Sorted()
	hasErrors := false
	for _, d := range diags {
		if d.Severity == diag.SeverityError {
			hasErrors = true
			break
		}
	}

	lineIndices := make(map[string]*span.LineIndex, len(closure.Order))
	for _, lf := range closure.Order {
		if lf.Tree != nil {
			lineIndices[lf.Path] = lf.Tree.LineIndex()
		}
	}

	if hasErrors && !opts.Partial {
		return nil, NewError(diags, lineIndices)
	}

	anns := make(map[string]*descriptor.SourceAnnotations, len(cs.filesOrder))
	for _, low := range cs.filesOrder {
		if !low.fromCanonicalWKT {
			low.ann.ReferencedSymbols = cs.syms.ReferencedSymbols(low.lf.Path)
		}
		anns[low.lf.Path] = low.ann
	}

	buildOpts := descriptor.BuildOptions{
		AllowUnstable: opts.AllowUnstable,
		Annotations:   anns,
		Fallback:      cs.buildFallbackResolver(),
	}

	var descSet *descriptor.Set
	if !hasErrors {
		canReuseBuilt := true
		exactFiles := make([]*descriptor.File, 0, len(cs.filesOrder))
		for _, low := range cs.filesOrder {
			df := cs.builtFiles[low.lf.Path]
			if !low.builtExact || df == nil {
				canReuseBuilt = false
				break
			}
			exactFiles = append(exactFiles, df)
		}
		var built *descriptor.Set
		var buildErr error
		if canReuseBuilt {
			built, buildErr = descriptor.NewSet(exactFiles...)
		} else {
			rawSet := &descriptorpb.FileDescriptorSet{
				File: make([]*descriptorpb.FileDescriptorProto, 0, len(cs.filesOrder)),
			}
			for _, low := range cs.filesOrder {
				rawSet.File = append(rawSet.File, proto.Clone(low.fdp).(*descriptorpb.FileDescriptorProto))
			}
			built, buildErr = descriptor.BuildFileDescriptorSet(rawSet, buildOpts)
		}
		if buildErr != nil {
			errDiag := diag.Diagnostic{
				Severity: diag.SeverityError,
				Code:     CodeSymbolUndefined,
				Message:  buildErr.Error(),
			}
			diags = append(diags, errDiag)
			slices.SortFunc(diags, diag.Compare)
			if !opts.Partial {
				return nil, NewError(diags, lineIndices)
			}
			hasErrors = true
		} else {
			descSet = built
		}
	}

	if descSet == nil && opts.Partial {
		descSet = buildPartialDescriptorSet(cs.filesOrder, cs.builtFiles, true, buildOpts, cs.syms)
	}

	res := &Result{
		opts:      opts,
		entries:   slices.Clone(entries),
		files:     make([]*CompiledFile, 0, len(cs.filesOrder)),
		byPath:    make(map[string]*CompiledFile, len(cs.filesOrder)),
		syms:      cs.syms,
		set:       descSet,
		diags:     diags,
		hasErrors: hasErrors,
	}

	for _, low := range cs.filesOrder {
		var df *descriptor.File
		if descSet != nil {
			df, _ = descSet.FileByPath(low.lf.Path)
		}
		refs := low.ann.ReferencedSymbols
		if !low.fromCanonicalWKT {
			refs = cs.syms.ReferencedSymbols(low.lf.Path)
		}
		var srcBody *descriptorpb.FileDescriptorProto
		var srcSCI *descriptorpb.SourceCodeInfo
		if low.fromCanonicalWKT && low.lf.Prebuilt == nil {
			if entry := cs.canonicalWKTBundle().byPath[low.lf.Path]; entry != nil {
				srcBody = entry.bodyFDP
				srcSCI = entry.sci
			}
		}
		if srcBody == nil && low.fdp != nil {
			srcSCI = low.fdp.SourceCodeInfo
			low.fdp.SourceCodeInfo = nil
			srcBody = low.fdp
		}
		cf := &CompiledFile{
			path:        low.lf.Path,
			directInput: low.lf.IsDirectInput,
			tree:        low.lf.Tree,
			summary:     low.lf.Summary,
			sourceFDP:   srcBody,
			sourceSCI:   srcSCI,
			extResolver: cs.snapshotExtResolverForFile(low, descSet),
			desc:        df,
			refs:        refs,
		}
		res.files = append(res.files, cf)
		if cf.directInput {
			res.direct = append(res.direct, cf)
		}
		res.byPath[cf.path] = cf
	}

	return res, nil
}
