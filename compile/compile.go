package compile

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/wkt"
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
		FeatureDefaults: cs.currentFeatureDefaults(),
		AllowUnstable:   opts.AllowUnstable,
		Annotations:     anns,
		Fallback:        cs.buildFallbackResolver(),
	}

	var descSet *descriptor.Set
	if !hasErrors {
		canReuseBuilt := len(cs.customFeatureExts) == 0
		var exactFiles []*descriptor.File
		if canReuseBuilt {
			exactFiles = make([]*descriptor.File, 0, len(cs.filesOrder))
			for _, low := range cs.filesOrder {
				df := cs.builtFiles[low.lf.Path]
				if !low.builtExact || df == nil {
					canReuseBuilt = false
					break
				}
				exactFiles = append(exactFiles, df)
			}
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
		descSet = buildPartialDescriptorSet(cs.filesOrder, cs.builtFiles, len(cs.customFeatureExts) == 0, buildOpts)
	}

	var extResolver protoregistry.ExtensionTypeResolver
	if descSet != nil {
		extResolver = descSet.Types()
	} else {
		extResolver = cs.snapshotExtResolver()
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
			extResolver: extResolver,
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

type wktExtNumEntry struct {
	extendee protoreflect.FullName
	num      int32
	sym      *Symbol
	tagSpan  span.Span
}

type canonicalWKTFileEntry struct {
	low     *loweredFile
	bodyFDP *descriptorpb.FileDescriptorProto
	sci     *descriptorpb.SourceCodeInfo
	df      *descriptor.File
	symbols []*Symbol
	extNums []wktExtNumEntry
}

type canonicalWKTBundle struct {
	byPath map[string]*canonicalWKTFileEntry
}

var (
	getCanonicalWKTWithSCI = sync.OnceValue(func() *canonicalWKTBundle {
		return buildCanonicalWKTBundle(true)
	})
	getCanonicalWKTNoSCI = sync.OnceValue(func() *canonicalWKTBundle {
		return buildCanonicalWKTBundle(false)
	})
)

func buildCanonicalWKTBundle(includeSCI bool) *canonicalWKTBundle {
	paths := wkt.Paths()
	canonParsed := getCanonicalWKTParsed()
	trees := make(map[string]*syntax.Tree, len(paths))
	summaries := make(map[string]*FileSummary, len(paths))
	for p, cw := range canonParsed {
		trees[p] = cw.tree
		summaries[p] = cw.summary
	}
	closure, loadDiags := loadClosure(paths, wkt.Resolver(), closureOptions{
		Trees:     trees,
		Summaries: summaries,
	})
	cs := newCompilerState(closure, lowerConfig{
		includeSourceInfo: includeSCI,
	}, loadDiags)
	cs.lowerAllBootstrap()
	cs.evaluateOptionsAndValidateAll()
	if errs := cs.bag.Sorted(); len(errs) > 0 {
		panic(fmt.Sprintf("compile: canonical WKT bootstrap produced diagnostics: %v", errs))
	}

	byPath := make(map[string]*canonicalWKTFileEntry, len(paths))
	for _, low := range cs.filesOrder {
		df := cs.builtFiles[low.lf.Path]
		if df == nil {
			panic(fmt.Sprintf("compile: canonical WKT bootstrap missing descriptor for %s", low.lf.Path))
		}
		var bodyFDP *descriptorpb.FileDescriptorProto
		var sci *descriptorpb.SourceCodeInfo
		if low.fdp != nil {
			sci = low.fdp.SourceCodeInfo
			bodyFDP = proto.Clone(low.fdp).(*descriptorpb.FileDescriptorProto)
			bodyFDP.SourceCodeInfo = nil
		}
		entry := &canonicalWKTFileEntry{
			low:     low,
			bodyFDP: bodyFDP,
			sci:     sci,
			df:      df,
		}
		for _, lf := range low.extensions {
			num := lf.proto.GetNumber()
			if lf.hasValidTag && num > 0 && lf.extendeeMsg != nil {
				if extSym := cs.syms.lookupByFullNamePtr(lf.fullName); extSym != nil {
					entry.extNums = append(entry.extNums, wktExtNumEntry{
						extendee: lf.extendeeMsg.fullName,
						num:      num,
						sym:      extSym,
						tagSpan:  lf.tagSpan,
					})
				}
			}
		}
		byPath[low.lf.Path] = entry
	}
	for _, sym := range cs.syms.regOrder {
		if entry := byPath[sym.File]; entry != nil {
			entry.symbols = append(entry.symbols, sym)
		}
	}
	return &canonicalWKTBundle{byPath: byPath}
}

func (cs *compilerState) canonicalWKTBundle() *canonicalWKTBundle {
	if cs.cfg.includeSourceInfo {
		return getCanonicalWKTWithSCI()
	}
	return getCanonicalWKTNoSCI()
}

func (cs *compilerState) adoptCanonicalWKTFile(lf *loadedFile) *loweredFile {
	entry := cs.canonicalWKTBundle().byPath[lf.Path]
	if entry == nil {
		return cs.lowerOneFile(lf)
	}
	wktLow := entry.low
	if wktLow.pkg != "" {
		cs.syms.registerPackage(lf.Path, string(wktLow.pkg), wktLow.pkgSpan, cs.bag)
	}
	for _, sym := range entry.symbols {
		cs.syms.register(sym, cs.bag)
	}
	for _, lm := range wktLow.allMessages {
		cs.msgsByFull[lm.fullName] = lm
	}
	for _, le := range wktLow.allEnums {
		cs.enumsByFull[le.fullName] = le
	}
	cs.indexBuiltFileDescriptors(entry.df)
	_ = cs.schemaProtoReg.RegisterFile(entry.df)
	cs.builtFiles[lf.Path] = entry.df

	annCopy := wktLow.ann.Clone()
	return &loweredFile{
		lf:               lf,
		ed:               wktLow.ed,
		pkg:              wktLow.pkg,
		pkgSpan:          wktLow.pkgSpan,
		fdp:              wktLow.fdp,
		ann:              annCopy,
		enums:            wktLow.enums,
		messages:         wktLow.messages,
		allMessages:      wktLow.allMessages,
		allEnums:         wktLow.allEnums,
		allFields:        wktLow.allFields,
		extensions:       wktLow.extensions,
		services:         wktLow.services,
		resolvedFeatures: wktLow.resolvedFeatures,
		fromCanonicalWKT: true,
		builtExact:       true,
		wktExtNums:       entry.extNums,
	}
}

func (cs *compilerState) adoptPrebuiltDescriptorFile(lf *loadedFile) *loweredFile {
	df := lf.Prebuilt
	fdp := df.ToSourceProto()
	hadSCI := fdp != nil && fdp.SourceCodeInfo != nil
	if !cs.cfg.includeSourceInfo && fdp != nil {
		fdp.SourceCodeInfo = nil
	}

	low := &loweredFile{
		lf:               lf,
		ed:               df.EditionValue(),
		pkg:              df.Package(),
		fdp:              fdp,
		ann:              &descriptor.SourceAnnotations{ReferencedSymbols: df.ReferencedSymbols()},
		resolvedFeatures: df.ResolvedFeatures(),
		fromCanonicalWKT: true,
		prebuiltHadSCI:   hadSCI,
	}
	if low.ed != edition.Unknown {
		if err := edition.CheckSupported(low.ed, edition.AdmissionOptions{AllowUnstable: cs.cfg.allowUnstable}); err != nil {
			cs.addError(low, span.Span{}, CodeEditionUnsupported, err.Error())
		}
	}
	if low.pkg != "" {
		if !cs.syms.registerPackage(lf.Path, string(low.pkg), span.Span{}, cs.bag) {
			low.hadError = true
		}
	}

	parentScope := func(d protoreflect.Descriptor) protoreflect.FullName {
		if p := d.Parent(); p != nil {
			if _, isFile := p.(protoreflect.FileDescriptor); !isFile {
				return p.FullName()
			}
		}
		return df.Package()
	}

	adoptEnum := func(ed protoreflect.EnumDescriptor, enumProto *descriptorpb.EnumDescriptorProto, containingMsg *loweredMessage) *loweredEnum {
		scope := parentScope(ed)
		enumRegOK := cs.syms.register(&Symbol{
			FullName: ed.FullName(),
			Name:     string(ed.Name()),
			Parent:   scope,
			Kind:     SymbolEnum,
			File:     lf.Path,
		}, cs.bag)
		if !enumRegOK {
			low.hadError = true
		}

		var effVis descriptorpb.SymbolVisibility
		var resFeats *descriptorpb.FeatureSet
		if ce, ok := ed.(*descriptor.Enum); ok {
			effVis = ce.EffectiveVisibility()
			resFeats = ce.ResolvedFeatures()
		}
		le := &loweredEnum{
			file:             low,
			proto:            enumProto,
			fullName:         ed.FullName(),
			containingMsg:    containingMsg,
			effectiveVis:     effVis,
			resolvedFeatures: resFeats,
		}
		vals := ed.Values()
		valProtos := enumProto.GetValue()
		for i := range vals.Len() {
			ev := vals.Get(i)
			var vp *descriptorpb.EnumValueDescriptorProto
			if i < len(valProtos) {
				vp = valProtos[i]
			}
			le.values = append(le.values, &loweredEnumValue{
				proto:    vp,
				fullName: ev.FullName(),
			})
			if !cs.syms.register(&Symbol{
				FullName:   ev.FullName(),
				Name:       string(ev.Name()),
				Parent:     scope,
				EnumParent: ed.FullName(),
				Kind:       SymbolEnumValue,
				File:       lf.Path,
			}, cs.bag) {
				low.hadError = true
			}
		}
		if enumRegOK {
			cs.enumsByFull[ed.FullName()] = le
		}
		low.allEnums = append(low.allEnums, le)
		return le
	}

	adoptExtension := func(xd protoreflect.ExtensionDescriptor, extProto *descriptorpb.FieldDescriptorProto, containingMsg *loweredMessage) *loweredField {
		scope := parentScope(xd)
		if !cs.syms.register(&Symbol{
			FullName: xd.FullName(),
			Name:     string(xd.Name()),
			Parent:   scope,
			Kind:     SymbolExtension,
			File:     lf.Path,
		}, cs.bag) {
			low.hadError = true
		}
		var resFeats *descriptorpb.FeatureSet
		if cf, ok := xd.(*descriptor.Field); ok {
			resFeats = cf.ResolvedFeatures()
		}
		extLF := &loweredField{
			proto:            extProto,
			fullName:         xd.FullName(),
			containingMsg:    containingMsg,
			isExtension:      true,
			isGroup:          xd.Kind() == protoreflect.GroupKind,
			hasValidTag:      extProto.GetNumber() > 0,
			resolvedFeatures: resFeats,
		}
		low.allFields = append(low.allFields, extLF)
		low.extensions = append(low.extensions, extLF)
		return extLF
	}

	var adoptMsg func(md protoreflect.MessageDescriptor, msgProto *descriptorpb.DescriptorProto, parentMsg *loweredMessage) *loweredMessage
	adoptMsg = func(md protoreflect.MessageDescriptor, msgProto *descriptorpb.DescriptorProto, parentMsg *loweredMessage) *loweredMessage {
		scope := parentScope(md)
		msgRegOK := cs.syms.register(&Symbol{
			FullName:   md.FullName(),
			Name:       string(md.Name()),
			Parent:     scope,
			Kind:       SymbolMessage,
			File:       lf.Path,
			IsMapEntry: md.IsMapEntry(),
		}, cs.bag)
		if !msgRegOK {
			low.hadError = true
		}

		var effVis descriptorpb.SymbolVisibility
		var resFeats *descriptorpb.FeatureSet
		var isMsgSet bool
		if cm, ok := md.(*descriptor.Message); ok {
			effVis = cm.EffectiveVisibility()
			resFeats = cm.ResolvedFeatures()
			isMsgSet = cm.IsMessageSet()
		}
		lm := &loweredMessage{
			file:             low,
			proto:            msgProto,
			fullName:         md.FullName(),
			parentMsg:        parentMsg,
			isSyntheticMap:   md.IsMapEntry(),
			isMessageSetHint: isMsgSet,
			effectiveVis:     effVis,
			resolvedFeatures: resFeats,
		}
		for _, xr := range msgProto.GetExtensionRange() {
			lm.extRanges = append(lm.extRanges, &loweredExtRange{
				proto:       xr,
				validSyntax: true,
			})
		}
		if msgRegOK {
			cs.msgsByFull[md.FullName()] = lm
		}
		low.allMessages = append(low.allMessages, lm)

		oneofs := md.Oneofs()
		for i := range oneofs.Len() {
			oo := oneofs.Get(i)
			if !oo.IsSynthetic() {
				lm.realOneofCount++
			}
			if !cs.syms.register(&Symbol{
				FullName: oo.FullName(),
				Name:     string(oo.Name()),
				Parent:   md.FullName(),
				Kind:     SymbolOneof,
				File:     lf.Path,
			}, cs.bag) {
				low.hadError = true
			}
		}

		enums := md.Enums()
		enumProtos := msgProto.GetEnumType()
		for i := range enums.Len() {
			var ep *descriptorpb.EnumDescriptorProto
			if i < len(enumProtos) {
				ep = enumProtos[i]
			}
			lm.nestedEnums = append(lm.nestedEnums, adoptEnum(enums.Get(i), ep, lm))
		}

		nested := md.Messages()
		nestedProtos := msgProto.GetNestedType()
		for i := range nested.Len() {
			var np *descriptorpb.DescriptorProto
			if i < len(nestedProtos) {
				np = nestedProtos[i]
			}
			lm.nestedMsgs = append(lm.nestedMsgs, adoptMsg(nested.Get(i), np, lm))
		}

		fields := md.Fields()
		fieldProtos := msgProto.GetField()
		for i := range fields.Len() {
			fd := fields.Get(i)
			var fp *descriptorpb.FieldDescriptorProto
			if i < len(fieldProtos) {
				fp = fieldProtos[i]
			}
			if !cs.syms.register(&Symbol{
				FullName: fd.FullName(),
				Name:     string(fd.Name()),
				Parent:   md.FullName(),
				Kind:     SymbolField,
				File:     lf.Path,
			}, cs.bag) {
				low.hadError = true
			}
			var fldFeats *descriptorpb.FeatureSet
			if cf, ok := fd.(*descriptor.Field); ok {
				fldFeats = cf.ResolvedFeatures()
			}
			fldLF := &loweredField{
				proto:            fp,
				fullName:         fd.FullName(),
				containingMsg:    lm,
				isGroup:          fd.Kind() == protoreflect.GroupKind,
				isMap:            fd.IsMap(),
				isMapEntryPart:   md.IsMapEntry(),
				hasValidTag:      fp.GetNumber() > 0,
				resolvedFeatures: fldFeats,
			}
			lm.fields = append(lm.fields, fldLF)
			low.allFields = append(low.allFields, fldLF)
		}

		exts := md.Extensions()
		extProtos := msgProto.GetExtension()
		for i := range exts.Len() {
			var xp *descriptorpb.FieldDescriptorProto
			if i < len(extProtos) {
				xp = extProtos[i]
			}
			adoptExtension(exts.Get(i), xp, lm)
		}
		return lm
	}

	topEnums := df.Enums()
	topEnumProtos := fdp.GetEnumType()
	for i := range topEnums.Len() {
		var ep *descriptorpb.EnumDescriptorProto
		if i < len(topEnumProtos) {
			ep = topEnumProtos[i]
		}
		low.enums = append(low.enums, adoptEnum(topEnums.Get(i), ep, nil))
	}

	topMsgs := df.Messages()
	topMsgProtos := fdp.GetMessageType()
	for i := range topMsgs.Len() {
		var mp *descriptorpb.DescriptorProto
		if i < len(topMsgProtos) {
			mp = topMsgProtos[i]
		}
		low.messages = append(low.messages, adoptMsg(topMsgs.Get(i), mp, nil))
	}

	topExts := df.Extensions()
	topExtProtos := fdp.GetExtension()
	for i := range topExts.Len() {
		var xp *descriptorpb.FieldDescriptorProto
		if i < len(topExtProtos) {
			xp = topExtProtos[i]
		}
		adoptExtension(topExts.Get(i), xp, nil)
	}

	svcs := df.Services()
	svcProtos := fdp.GetService()
	for i := range svcs.Len() {
		sd := svcs.Get(i)
		var sp *descriptorpb.ServiceDescriptorProto
		if i < len(svcProtos) {
			sp = svcProtos[i]
		}
		if !cs.syms.register(&Symbol{
			FullName: sd.FullName(),
			Name:     string(sd.Name()),
			Parent:   low.pkg,
			Kind:     SymbolService,
			File:     lf.Path,
		}, cs.bag) {
			low.hadError = true
		}
		ls := &loweredService{
			file:     low,
			proto:    sp,
			fullName: sd.FullName(),
		}
		meths := sd.Methods()
		methProtos := sp.GetMethod()
		for j := range meths.Len() {
			mtd := meths.Get(j)
			var mp *descriptorpb.MethodDescriptorProto
			if j < len(methProtos) {
				mp = methProtos[j]
			}
			if !cs.syms.register(&Symbol{
				FullName: mtd.FullName(),
				Name:     string(mtd.Name()),
				Parent:   sd.FullName(),
				Kind:     SymbolMethod,
				File:     lf.Path,
			}, cs.bag) {
				low.hadError = true
			}
			ls.methods = append(ls.methods, &loweredMethod{
				proto:    mp,
				fullName: mtd.FullName(),
			})
		}
		low.services = append(low.services, ls)
	}

	for _, fld := range low.allFields {
		if tn := strings.TrimPrefix(fld.proto.GetTypeName(), "."); tn != "" {
			fn := protoreflect.FullName(tn)
			fld.resolvedMsg = cs.msgsByFull[fn]
			fld.resolvedEnum = cs.enumsByFull[fn]
		}
		if fld.isExtension {
			if extName := strings.TrimPrefix(fld.proto.GetExtendee(), "."); extName != "" {
				extFN := protoreflect.FullName(extName)
				fld.extendeeMsg = cs.msgsByFull[extFN]
				if fld.hasValidTag {
					if sym := cs.syms.lookupByFullNamePtr(fld.fullName); sym != nil && sym.File == lf.Path {
						low.wktExtNums = append(low.wktExtNums, wktExtNumEntry{
							extendee: extFN,
							num:      fld.proto.GetNumber(),
							sym:      sym,
						})
					}
				}
			}
		}
	}

	return low
}

func importsMatchBuilt(df *descriptor.File, built map[string]*descriptor.File) bool {
	if df == nil {
		return false
	}
	imps := df.Imports()
	for i := range imps.Len() {
		imp := imps.Get(i)
		if b, ok := built[imp.Path()]; !ok || b != imp.FileDescriptor {
			return false
		}
	}
	optImps := df.OptionImports()
	for i := range optImps.Len() {
		oimp := optImps.Get(i)
		if oimp.IsPlaceholder() {
			if built[oimp.Path()] != nil {
				return false
			}
		} else if b, ok := built[oimp.Path()]; !ok || b != oimp.FileDescriptor {
			return false
		}
	}
	return true
}

func lookupFallbackFile(fb descriptor.FallbackResolver, path string) (protoreflect.FileDescriptor, bool) {
	if fb == nil {
		return nil, false
	}
	fd, err := fb.FindFileByPath(path)
	if err != nil || fd == nil || fd.IsPlaceholder() {
		return nil, false
	}
	return fd, true
}

// buildPartialDescriptorSet incrementally materializes each file in topological
// order so healthy dependencies and siblings always build cleanly, and even
// partially broken files materialize best-effort *descriptor.File instances.
func buildPartialDescriptorSet(
	filesOrder []*loweredFile,
	alreadyBuilt map[string]*descriptor.File,
	canReuseExact bool,
	buildOpts descriptor.BuildOptions,
) *descriptor.Set {
	protoReg := new(protoregistry.Files)
	builtByPath := make(map[string]*descriptor.File, len(filesOrder))
	builtList := make([]*descriptor.File, 0, len(filesOrder))

	for _, low := range filesOrder {
		if canReuseExact && (low.fromCanonicalWKT || low.builtExact) && !low.hadError && alreadyBuilt[low.lf.Path] != nil {
			df := alreadyBuilt[low.lf.Path]
			if importsMatchBuilt(df, builtByPath) {
				if err := protoReg.RegisterFile(df); err == nil {
					builtByPath[low.lf.Path] = df
					builtList = append(builtList, df)
					continue
				}
			}
		}
		canTryExact := !low.hadError
		if canTryExact {
			for _, dep := range low.fdp.GetDependency() {
				if _, ok := builtByPath[dep]; !ok {
					if _, fbOK := lookupFallbackFile(buildOpts.Fallback, dep); !fbOK {
						canTryExact = false
						break
					}
				}
			}
		}

		var builtFile *descriptor.File
		if canTryExact {
			if df, err := descriptor.BuildFile(proto.Clone(low.fdp).(*descriptorpb.FileDescriptorProto), protoReg, buildOpts, low.ann); err == nil {
				builtFile = df
			}
		}
		if builtFile == nil {
			sanitized := sanitizePartialFileProto(low.fdp, builtByPath, buildOpts.Fallback)
			if df, err := descriptor.BuildFile(sanitized, protoReg, buildOpts, low.ann); err == nil {
				builtFile = df
			}
		}
		if builtFile != nil {
			if err := protoReg.RegisterFile(builtFile); err == nil {
				builtByPath[low.lf.Path] = builtFile
				builtList = append(builtList, builtFile)
			}
		}
	}

	set, err := descriptor.NewSet(builtList...)
	if err != nil {
		return nil
	}
	return set
}

func sanitizePartialFileProto(
	orig *descriptorpb.FileDescriptorProto,
	builtByPath map[string]*descriptor.File,
	fallback descriptor.FallbackResolver,
) *descriptorpb.FileDescriptorProto {
	fdp := proto.Clone(orig).(*descriptorpb.FileDescriptorProto)

	hasDep := func(p string) bool {
		if _, ok := builtByPath[p]; ok {
			return true
		}
		_, ok := lookupFallbackFile(fallback, p)
		return ok
	}

	// 1. Filter unbuilt dependencies while remapping public/weak indices.
	pubOld := make(map[int32]bool, len(fdp.GetPublicDependency()))
	for _, idx := range fdp.GetPublicDependency() {
		pubOld[idx] = true
	}
	weakOld := make(map[int32]bool, len(fdp.GetWeakDependency()))
	for _, idx := range fdp.GetWeakDependency() {
		weakOld[idx] = true
	}
	var newDeps []string
	var newPub, newWeak []int32
	for i, dep := range fdp.GetDependency() {
		if hasDep(dep) {
			newIdx := int32(len(newDeps))
			newDeps = append(newDeps, dep)
			if pubOld[int32(i)] {
				newPub = append(newPub, newIdx)
			}
			if weakOld[int32(i)] {
				newWeak = append(newWeak, newIdx)
			}
		}
	}
	fdp.Dependency = newDeps
	fdp.PublicDependency = newPub
	fdp.WeakDependency = newWeak

	var newOptDeps []string
	droppedOptDep := false
	for _, odep := range fdp.GetOptionDependency() {
		if hasDep(odep) {
			newOptDeps = append(newOptDeps, odep)
		} else {
			droppedOptDep = true
		}
	}
	fdp.OptionDependency = newOptDeps
	if droppedOptDep && fdp.Options != nil {
		fdp.Options.UninterpretedOption = nil
	}

	// Collect visible runtime types from direct dependencies + transitive public imports.
	outerKnownTypes := make(map[protoreflect.FullName]bool)
	outerKnownMsgs := make(map[protoreflect.FullName]bool)
	knownMessageSets := make(map[protoreflect.FullName]bool)
	seenVisDep := make(map[string]bool)
	var indexVisFile func(fd protoreflect.FileDescriptor)
	indexVisFile = func(fd protoreflect.FileDescriptor) {
		if fd == nil || fd.IsPlaceholder() || seenVisDep[fd.Path()] {
			return
		}
		seenVisDep[fd.Path()] = true
		var walkMsg func(md protoreflect.MessageDescriptor)
		walkMsg = func(md protoreflect.MessageDescriptor) {
			outerKnownTypes[md.FullName()] = true
			outerKnownMsgs[md.FullName()] = true
			if opts, ok := md.Options().(*descriptorpb.MessageOptions); ok && opts.GetMessageSetWireFormat() {
				knownMessageSets[md.FullName()] = true
			}
			for i, enums := 0, md.Enums(); i < enums.Len(); i++ {
				outerKnownTypes[enums.Get(i).FullName()] = true
			}
			for i, nested := 0, md.Messages(); i < nested.Len(); i++ {
				walkMsg(nested.Get(i))
			}
		}
		for i, enums := 0, fd.Enums(); i < enums.Len(); i++ {
			outerKnownTypes[enums.Get(i).FullName()] = true
		}
		for i, msgs := 0, fd.Messages(); i < msgs.Len(); i++ {
			walkMsg(msgs.Get(i))
		}
		for i, imps := 0, fd.Imports(); i < imps.Len(); i++ {
			if imps.Get(i).IsPublic {
				indexVisFile(imps.Get(i).FileDescriptor)
			}
		}
	}
	for _, dep := range newDeps {
		if df, ok := builtByPath[dep]; ok {
			indexVisFile(df)
		} else if fbFD, ok := lookupFallbackFile(fallback, dep); ok {
			indexVisFile(fbFD)
		}
	}

	// Prune unnamed incomplete declarations and collect local types declared in this file.
	localTypes := make(map[protoreflect.FullName]bool)
	localMsgs := make(map[protoreflect.FullName]bool)
	pkg := protoreflect.FullName(fdp.GetPackage())

	sanitizeEnumList := func(enums []*descriptorpb.EnumDescriptorProto, scope protoreflect.FullName) []*descriptorpb.EnumDescriptorProto {
		var kept []*descriptorpb.EnumDescriptorProto
		for _, edp := range enums {
			if edp.GetName() == "" {
				continue
			}
			var vals []*descriptorpb.EnumValueDescriptorProto
			for _, v := range edp.GetValue() {
				if v.GetName() != "" {
					vals = append(vals, v)
				}
			}
			if len(vals) == 0 {
				vals = []*descriptorpb.EnumValueDescriptorProto{
					{Name: proto.String("UNKNOWN_" + edp.GetName()), Number: proto.Int32(0)},
				}
			}
			edp.Value = vals
			localTypes[joinFullName(scope, edp.GetName())] = true
			kept = append(kept, edp)
		}
		return kept
	}
	fdp.EnumType = sanitizeEnumList(fdp.GetEnumType(), pkg)

	var collectMsg func(msgs []*descriptorpb.DescriptorProto, scope protoreflect.FullName) []*descriptorpb.DescriptorProto
	collectMsg = func(msgs []*descriptorpb.DescriptorProto, scope protoreflect.FullName) []*descriptorpb.DescriptorProto {
		var kept []*descriptorpb.DescriptorProto
		for _, mdp := range msgs {
			if mdp.GetName() == "" {
				continue
			}
			fn := joinFullName(scope, mdp.GetName())
			localTypes[fn] = true
			localMsgs[fn] = true
			if mdp.GetOptions().GetMessageSetWireFormat() {
				knownMessageSets[fn] = true
			}
			mdp.EnumType = sanitizeEnumList(mdp.GetEnumType(), fn)
			mdp.NestedType = collectMsg(mdp.GetNestedType(), fn)
			kept = append(kept, mdp)
		}
		return kept
	}
	fdp.MessageType = collectMsg(fdp.GetMessageType(), pkg)

	isKnownType := func(raw string) bool {
		if !strings.HasPrefix(raw, ".") {
			return false
		}
		fn := protoreflect.FullName(raw[1:])
		return localTypes[fn] || outerKnownTypes[fn]
	}
	isKnownMsg := func(raw string) bool {
		if !strings.HasPrefix(raw, ".") {
			return false
		}
		fn := protoreflect.FullName(raw[1:])
		return localMsgs[fn] || outerKnownMsgs[fn]
	}
	isMessageSetExtendee := func(raw string) bool {
		if !strings.HasPrefix(raw, ".") {
			return false
		}
		return knownMessageSets[protoreflect.FullName(raw[1:])]
	}

	nextSynNum := maxNormalFieldNumber
	allocSynNum := func(used map[int32]bool) int32 {
		for nextSynNum > 0 && used[nextSynNum] {
			nextSynNum--
		}
		n := nextSynNum
		if n <= 0 {
			n = 1
		} else {
			nextSynNum--
		}
		used[n] = true
		return n
	}
	sanitizeField := func(fld *descriptorpb.FieldDescriptorProto, maxValidNum int32, used map[int32]bool) {
		num := fld.GetNumber()
		if num <= 0 || num > maxValidNum {
			fld.Number = proto.Int32(allocSynNum(used))
		} else if used != nil {
			used[num] = true
		}
		if fld.Type == nil || fld.GetType() == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE || fld.GetType() == descriptorpb.FieldDescriptorProto_TYPE_GROUP || fld.GetType() == descriptorpb.FieldDescriptorProto_TYPE_ENUM {
			if !isKnownType(fld.GetTypeName()) {
				fld.Type = descriptorpb.FieldDescriptorProto_TYPE_BYTES.Enum()
				fld.TypeName = nil
				fld.DefaultValue = nil
			}
		}
	}

	extUsedNums := make(map[string]map[int32]bool)
	recordExtNums := func(exts []*descriptorpb.FieldDescriptorProto) {
		for _, ext := range exts {
			if ext.GetName() == "" || !isKnownMsg(ext.GetExtendee()) {
				continue
			}
			maxNum := maxNormalFieldNumber
			if isMessageSetExtendee(ext.GetExtendee()) {
				maxNum = maxMessageSetExclusive - 1
			}
			if n := ext.GetNumber(); n > 0 && n <= maxNum {
				used := extUsedNums[ext.GetExtendee()]
				if used == nil {
					used = make(map[int32]bool)
					extUsedNums[ext.GetExtendee()] = used
				}
				used[n] = true
			}
		}
	}
	var prescanExts func(msgs []*descriptorpb.DescriptorProto, scope protoreflect.FullName)
	prescanExts = func(msgs []*descriptorpb.DescriptorProto, scope protoreflect.FullName) {
		for _, mdp := range msgs {
			fn := joinFullName(scope, mdp.GetName())
			dotFN := "." + string(fn)
			for _, fld := range mdp.GetField() {
				if n := fld.GetNumber(); n > 0 && n <= maxNormalFieldNumber {
					used := extUsedNums[dotFN]
					if used == nil {
						used = make(map[int32]bool)
						extUsedNums[dotFN] = used
					}
					used[n] = true
				}
			}
			recordExtNums(mdp.GetExtension())
			prescanExts(mdp.GetNestedType(), fn)
		}
	}
	prescanExts(fdp.GetMessageType(), pkg)
	recordExtNums(fdp.GetExtension())

	sanitizeExtensions := func(exts []*descriptorpb.FieldDescriptorProto) []*descriptorpb.FieldDescriptorProto {
		var kept []*descriptorpb.FieldDescriptorProto
		for _, ext := range exts {
			if ext.GetName() == "" || !isKnownMsg(ext.GetExtendee()) {
				continue
			}
			maxNum := maxNormalFieldNumber
			if isMessageSetExtendee(ext.GetExtendee()) {
				maxNum = maxMessageSetExclusive - 1
			}
			used := extUsedNums[ext.GetExtendee()]
			if used == nil {
				used = make(map[int32]bool)
				extUsedNums[ext.GetExtendee()] = used
			}
			sanitizeField(ext, maxNum, used)
			kept = append(kept, ext)
		}
		return kept
	}

	var sanitizeMsg func(mdp *descriptorpb.DescriptorProto)
	sanitizeMsg = func(mdp *descriptorpb.DescriptorProto) {
		usedNums := make(map[int32]bool, len(mdp.GetField()))
		for _, fld := range mdp.GetField() {
			if fld.GetName() == "" {
				continue
			}
			if n := fld.GetNumber(); n > 0 && n <= maxNormalFieldNumber {
				usedNums[n] = true
			}
		}
		var keptFields []*descriptorpb.FieldDescriptorProto
		for _, fld := range mdp.GetField() {
			if fld.GetName() == "" {
				continue
			}
			if fld.OneofIndex != nil {
				oidx := int(fld.GetOneofIndex())
				if oidx < 0 || oidx >= len(mdp.GetOneofDecl()) || mdp.GetOneofDecl()[oidx].GetName() == "" {
					fld.OneofIndex = nil
				}
			}
			sanitizeField(fld, maxNormalFieldNumber, usedNums)
			keptFields = append(keptFields, fld)
		}
		mdp.Field = keptFields
		mdp.Extension = sanitizeExtensions(mdp.GetExtension())
		for _, nmdp := range mdp.GetNestedType() {
			sanitizeMsg(nmdp)
		}
	}
	for _, mdp := range fdp.GetMessageType() {
		sanitizeMsg(mdp)
	}
	fdp.Extension = sanitizeExtensions(fdp.GetExtension())

	var keptSvcs []*descriptorpb.ServiceDescriptorProto
	for _, sdp := range fdp.GetService() {
		if sdp.GetName() == "" {
			continue
		}
		var kept []*descriptorpb.MethodDescriptorProto
		for _, m := range sdp.GetMethod() {
			if m.GetName() != "" && isKnownMsg(m.GetInputType()) && isKnownMsg(m.GetOutputType()) {
				kept = append(kept, m)
			}
		}
		sdp.Method = kept
		keptSvcs = append(keptSvcs, sdp)
	}
	fdp.Service = keptSvcs

	return fdp
}
