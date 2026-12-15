package compile

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/wkt"
)

type canonicalWKTParsed struct {
	src     []byte
	tree    *syntax.Tree
	summary *FileSummary
}

var getCanonicalWKTParsed = sync.OnceValue(func() map[string]canonicalWKTParsed {
	paths := wkt.Paths()
	res := wkt.Resolver()
	out := make(map[string]canonicalWKTParsed, len(paths))
	for _, p := range paths {
		data, err := res.Open(p)
		if err != nil {
			panic(fmt.Sprintf("compile: reading embedded WKT %s: %v", p, err))
		}
		tr := syntax.Parse(data, syntax.Options{File: p})
		out[p] = canonicalWKTParsed{
			src:     data,
			tree:    tr,
			summary: ExtractSummary(tr),
		}
	}
	return out
})

// CanonicalWKT returns the pre-parsed lossless CST and structural FileSummary
// for a canonical embedded well-known type path (for example,
// "google/protobuf/timestamp.proto"), or (nil, nil, false) when path is not a
// canonical embedded well-known type.
func CanonicalWKT(path string) (*syntax.Tree, *FileSummary, bool) {
	cw, ok := getCanonicalWKTParsed()[path]
	if !ok {
		return nil, nil, false
	}
	return cw.tree, cw.summary, true
}

// importEdge records a validated direct import statement in a loadedFile along
// with its source span for cycle and unused-import diagnostics.
type importEdge struct {
	Path     string
	Modifier syntax.ImportModifier
	Span     span.Span
	PathSpan span.Span
}

// loadedFile holds a parsed .proto file, its structural FileSummary, its direct
// dependency lists, and its transitive RuntimeDeps / OptionDeps closures.
type loadedFile struct {
	Path               string
	IsDirectInput      bool
	Src                []byte
	Tree               *syntax.Tree
	Summary            *FileSummary
	DirectImports      []importEdge
	Dependencies       []string
	PublicIndices      []int32
	WeakIndices        []int32
	OptionDependencies []string
	RuntimeDeps        map[string]bool
	OptionDeps         map[string]bool

	// Prebuilt holds a pre-materialized *descriptor.File when Path was resolved
	// from closureOptions.Descriptors without .proto source text.
	Prebuilt *descriptor.File

	loadedFromCanonicalWKT bool
	isCanonicalWKTClosure  bool
	fromCanonicalWKT       bool
}

func (f *loadedFile) publicDependencies() []string {
	if f == nil || len(f.PublicIndices) == 0 {
		return nil
	}
	out := make([]string, 0, len(f.PublicIndices))
	for _, idx := range f.PublicIndices {
		if idx >= 0 && int(idx) < len(f.Dependencies) {
			out = append(out, f.Dependencies[idx])
		}
	}
	return out
}

type closure struct {
	Entries []string
	Order   []*loadedFile
	ByPath  map[string]*loadedFile
}

type closureOptions struct {
	IncludeStandardImports  bool
	RequireSyntaxIdentifier bool
	Trees                   map[string]*syntax.Tree
	Summaries               map[string]*FileSummary
	Descriptors             *descriptor.Set
	Resilient               bool
}

func loadClosure(entries []string, resolver source.Resolver, opts closureOptions) (*closure, []diag.Diagnostic) {
	loader := newClosureLoader(entries, resolver, opts)
	return loader.loadAll(entries)
}

const (
	visitUnvisited uint8 = iota
	visitActive
	visitDone
)

type closureLoader struct {
	resolver    source.Resolver
	effResolver source.Resolver
	opts        closureOptions
	bag         *diag.Bag
	closure     *closure
	state       map[string]uint8
	activeFiles []string
	activeSpans []span.Span
}

func newClosureLoader(entries []string, resolver source.Resolver, opts closureOptions) *closureLoader {
	effResolver := resolver
	if opts.IncludeStandardImports {
		if effResolver == nil {
			effResolver = wkt.Resolver()
		} else {
			effResolver = source.NewChain(effResolver, wkt.Resolver())
		}
	}
	return &closureLoader{
		resolver:    resolver,
		effResolver: effResolver,
		opts:        opts,
		bag:         &diag.Bag{},
		closure: &closure{
			ByPath: make(map[string]*loadedFile, len(entries)*2),
		},
		state: make(map[string]uint8),
	}
}

func (l *closureLoader) loadAll(entries []string) (*closure, []diag.Diagnostic) {
	seenEntry := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !seenEntry[entry] {
			seenEntry[entry] = true
			l.closure.Entries = append(l.closure.Entries, entry)
		}
		l.loadOne(entry, true, "", span.Span{})
	}
	l.finalizeClosures()
	return l.closure, l.bag.Sorted()
}

func (l *closureLoader) loadOne(filePath string, isDirect bool, callerFile string, callerSpan span.Span) (*loadedFile, bool) {
	if !l.validateFilePath(filePath, callerFile, callerSpan) {
		return nil, false
	}

	switch l.state[filePath] {
	case visitDone:
		lf := l.closure.ByPath[filePath]
		if lf == nil {
			return nil, false
		}
		if isDirect {
			lf.IsDirectInput = true
		}
		return lf, true
	case visitActive:
		l.reportImportCycle(filePath, callerFile, callerSpan)
		return nil, false
	}

	src, tree, summary, loadedCanonWKT, openErr := l.resolveSourceTree(filePath)
	if openErr != nil {
		if errors.Is(openErr, source.ErrNotFound) {
			if prebuilt, ok := lookupPrebuiltFile(l.opts.Descriptors, filePath); ok {
				return l.adoptPrebuiltFile(filePath, isDirect, prebuilt)
			}
		}
		l.reportImportNotFound(filePath, callerFile, callerSpan, openErr)
		return nil, false
	}

	lf, depEdges, optEdges := l.buildSourceLoadedFile(filePath, isDirect, src, tree, summary, loadedCanonWKT)
	return l.finishFileTraversal(lf, depEdges, optEdges)
}

func (l *closureLoader) validateFilePath(filePath, callerFile string, callerSpan span.Span) bool {
	target := callerFile
	if target == "" {
		target = filePath
	}
	if strings.IndexByte(filePath, 0) >= 0 {
		l.bag.Add(diag.Diagnostic{
			Severity: diag.SeverityError,
			Code:     CodeImportPath,
			File:     target,
			Span:     callerSpan,
			Message:  fmt.Sprintf("Invalid file path %q: embedded NUL byte.", filePath),
		})
		return false
	}
	if err := source.ValidatePath(filePath); err != nil {
		l.bag.Add(diag.Diagnostic{
			Severity: diag.SeverityError,
			Code:     CodeImportPath,
			File:     target,
			Span:     callerSpan,
			Message:  err.Error(),
		})
		return false
	}
	return true
}

func (l *closureLoader) reportImportCycle(filePath, callerFile string, callerSpan span.Span) {
	idx := slices.Index(l.activeFiles, filePath)
	chain := append(slices.Clone(l.activeFiles[idx:]), filePath)
	diagFile := callerFile
	diagSpan := callerSpan
	if idx >= 0 && idx < len(l.activeSpans) {
		diagFile = l.activeFiles[idx]
		diagSpan = l.activeSpans[idx]
	}
	l.bag.Add(diag.Diagnostic{
		Severity: diag.SeverityError,
		Code:     CodeImportCycle,
		File:     diagFile,
		Span:     diagSpan,
		Message:  fmt.Sprintf("File recursively imports itself: %s", strings.Join(chain, " -> ")),
	})
}

func (l *closureLoader) reportImportNotFound(filePath, callerFile string, callerSpan span.Span, openErr error) {
	target := callerFile
	if target == "" {
		target = filePath
	}
	msg := fmt.Sprintf("File not found: %s", filePath)
	if !errors.Is(openErr, source.ErrNotFound) {
		msg = fmt.Sprintf("Reading %s: %v", filePath, openErr)
	}
	l.bag.Add(diag.Diagnostic{
		Severity: diag.SeverityError,
		Code:     CodeImportNotFound,
		File:     target,
		Span:     callerSpan,
		Message:  msg,
	})
}

func (l *closureLoader) canResolvePath(p string) bool {
	if l.opts.Trees != nil && l.opts.Trees[p] != nil {
		return true
	}
	if l.effResolver != nil {
		if _, rErr := l.effResolver.Open(p); rErr == nil {
			return true
		}
	}
	_, ok := lookupPrebuiltFile(l.opts.Descriptors, p)
	return ok
}

func (l *closureLoader) resolveSourceTree(filePath string) (src []byte, tree *syntax.Tree, summary *FileSummary, loadedCanonWKT bool, openErr error) {
	var shadowedData []byte
	var shadowedErr error
	haveShadowedProbe := false
	if l.opts.Trees != nil {
		tree = l.opts.Trees[filePath]
	}
	if l.opts.IncludeStandardImports && wkt.Contains(filePath) {
		if cw, ok := getCanonicalWKTParsed()[filePath]; ok && (tree == nil || tree == cw.tree) {
			notShadowed := l.resolver == nil
			if !notShadowed {
				data, rErr := l.resolver.Open(filePath)
				if errors.Is(rErr, source.ErrNotFound) {
					notShadowed = true
				} else {
					haveShadowedProbe = true
					shadowedData = data
					shadowedErr = rErr
					tree = nil
				}
			}
			if notShadowed {
				src = cw.src
				tree = cw.tree
				summary = cw.summary
				loadedCanonWKT = true
			}
		}
	}

	if tree == nil {
		if haveShadowedProbe {
			if shadowedErr == nil {
				src = shadowedData
				tree = syntax.Parse(src, syntax.Options{
					File:                    filePath,
					RequireSyntaxIdentifier: l.opts.RequireSyntaxIdentifier,
				})
			} else {
				openErr = shadowedErr
			}
		} else if l.effResolver == nil {
			openErr = source.ErrNotFound
		} else {
			var data []byte
			data, openErr = l.effResolver.Open(filePath)
			if openErr == nil {
				src = data
				tree = syntax.Parse(src, syntax.Options{
					File:                    filePath,
					RequireSyntaxIdentifier: l.opts.RequireSyntaxIdentifier,
				})
			}
		}
	} else if !loadedCanonWKT {
		src = tree.Green().Bytes()
	}
	return src, tree, summary, loadedCanonWKT, openErr
}

func (l *closureLoader) adoptPrebuiltFile(filePath string, isDirect bool, prebuilt *descriptor.File) (*loadedFile, bool) {
	lf := &loadedFile{
		Path:             filePath,
		IsDirectInput:    isDirect,
		RuntimeDeps:      make(map[string]bool),
		OptionDeps:       make(map[string]bool),
		Prebuilt:         prebuilt,
		fromCanonicalWKT: true,
	}
	var depEdges []importEdge
	var optEdges []importEdge
	imps := prebuilt.Imports()
	for i := range imps.Len() {
		imp := imps.Get(i)
		var mod syntax.ImportModifier
		if imp.IsPublic {
			mod = syntax.ImportPublic
			lf.PublicIndices = append(lf.PublicIndices, int32(i))
		} else if imp.IsWeak {
			mod = syntax.ImportWeak
			lf.WeakIndices = append(lf.WeakIndices, int32(i))
		}
		lf.Dependencies = append(lf.Dependencies, imp.Path())
		edge := importEdge{Path: imp.Path(), Modifier: mod}
		lf.DirectImports = append(lf.DirectImports, edge)
		depEdges = append(depEdges, edge)
	}
	optImps := prebuilt.OptionImports()
	for i := range optImps.Len() {
		oimp := optImps.Get(i)
		lf.OptionDependencies = append(lf.OptionDependencies, oimp.Path())
		edge := importEdge{Path: oimp.Path(), Modifier: syntax.ImportOption}
		lf.DirectImports = append(lf.DirectImports, edge)
		if !oimp.IsPlaceholder() || l.canResolvePath(oimp.Path()) {
			optEdges = append(optEdges, edge)
		}
	}
	return l.finishFileTraversal(lf, depEdges, optEdges)
}

func (l *closureLoader) buildSourceLoadedFile(
	filePath string,
	isDirect bool,
	src []byte,
	tree *syntax.Tree,
	summary *FileSummary,
	loadedCanonWKT bool,
) (*loadedFile, []importEdge, []importEdge) {
	// Collect outer .proto lexical/syntax diagnostics (excluding interior
	// `{ ... }` aggregate syntax errors, which Stage-2 option evaluation
	// reports only after verifying the option name).
	for _, d := range tree.Diagnostics() {
		if !syntax.IsAggregateCode(d.Code) {
			l.bag.Add(d)
		}
	}

	if summary == nil && l.opts.Summaries != nil {
		summary = l.opts.Summaries[filePath]
	}
	if summary == nil {
		summary = ExtractSummary(tree)
	}

	lf := &loadedFile{
		Path:                   filePath,
		IsDirectInput:          isDirect,
		Src:                    src,
		Tree:                   tree,
		Summary:                summary,
		RuntimeDeps:            make(map[string]bool),
		OptionDeps:             make(map[string]bool),
		loadedFromCanonicalWKT: loadedCanonWKT,
	}

	seenDirect := make(map[string]bool)
	var depEdges []importEdge
	var optEdges []importEdge
	for impDecl := range tree.View().Imports() {
		impPath, ok := impDecl.UnquotedPath()
		if !ok {
			continue
		}
		impSpan := impDecl.Node().Span()
		pathSpan := impSpan
		if pl, pOK := impDecl.Path(); pOK {
			pathSpan = pl.Node().Span()
		}
		mod := impDecl.Modifier()
		if seenDirect[impPath] {
			l.bag.Add(diag.Diagnostic{
				Severity: diag.SeverityError,
				Code:     CodeImportDuplicate,
				File:     filePath,
				Span:     pathSpan,
				Message:  fmt.Sprintf("Import %q was listed twice.", impPath),
			})
			continue
		}
		seenDirect[impPath] = true

		edge := importEdge{
			Path:     impPath,
			Modifier: mod,
			Span:     impSpan,
			PathSpan: pathSpan,
		}
		lf.DirectImports = append(lf.DirectImports, edge)
		if mod == syntax.ImportOption {
			lf.OptionDependencies = append(lf.OptionDependencies, impPath)
			optEdges = append(optEdges, edge)
		} else {
			depIdx := int32(len(lf.Dependencies))
			lf.Dependencies = append(lf.Dependencies, impPath)
			switch mod {
			case syntax.ImportPublic:
				lf.PublicIndices = append(lf.PublicIndices, depIdx)
			case syntax.ImportWeak:
				lf.WeakIndices = append(lf.WeakIndices, depIdx)
			}
			depEdges = append(depEdges, edge)
		}
	}
	return lf, depEdges, optEdges
}

func (l *closureLoader) finishFileTraversal(lf *loadedFile, depEdges, optEdges []importEdge) (*loadedFile, bool) {
	filePath := lf.Path
	l.state[filePath] = visitActive
	l.activeFiles = append(l.activeFiles, filePath)

	aborted := false
	for _, edge := range depEdges {
		l.activeSpans = append(l.activeSpans, edge.Span)
		_, depOK := l.loadOne(edge.Path, false, filePath, edge.PathSpan)
		l.activeSpans = l.activeSpans[:len(l.activeSpans)-1]
		if !depOK && !l.opts.Resilient {
			aborted = true
		}
	}
	for _, edge := range optEdges {
		l.activeSpans = append(l.activeSpans, edge.Span)
		_, depOK := l.loadOne(edge.Path, false, filePath, edge.PathSpan)
		l.activeSpans = l.activeSpans[:len(l.activeSpans)-1]
		if !depOK && !l.opts.Resilient {
			aborted = true
		}
	}

	l.activeFiles = l.activeFiles[:len(l.activeFiles)-1]
	l.state[filePath] = visitDone
	if aborted && !l.opts.Resilient {
		return nil, false
	}

	l.closure.ByPath[filePath] = lf
	l.closure.Order = append(l.closure.Order, lf)
	return lf, true
}

func (l *closureLoader) finalizeClosures() {
	// Compute separate transitive public_dependency closures for RuntimeDeps and OptionDeps.
	for _, lf := range l.closure.Order {
		computeDependencyClosures(lf, l.closure.ByPath)
		if lf.loadedFromCanonicalWKT {
			allCanon := true
			for _, dep := range lf.Dependencies {
				if d := l.closure.ByPath[dep]; d == nil || !d.isCanonicalWKTClosure {
					allCanon = false
					break
				}
			}
			if allCanon {
				for _, odep := range lf.OptionDependencies {
					if d := l.closure.ByPath[odep]; d == nil || !d.isCanonicalWKTClosure {
						allCanon = false
						break
					}
				}
			}
			lf.isCanonicalWKTClosure = allCanon
			lf.fromCanonicalWKT = allCanon && !lf.IsDirectInput
		}
	}
}

func computeDependencyClosures(lf *loadedFile, byPath map[string]*loadedFile) {
	var addRuntime func(p string)
	addRuntime = func(p string) {
		if lf.RuntimeDeps[p] {
			return
		}
		dep := byPath[p]
		if dep == nil {
			return
		}
		lf.RuntimeDeps[p] = true
		for _, pub := range dep.publicDependencies() {
			addRuntime(pub)
		}
	}
	for _, depPath := range lf.Dependencies {
		addRuntime(depPath)
	}

	var addOption func(p string)
	addOption = func(p string) {
		if lf.OptionDeps[p] {
			return
		}
		dep := byPath[p]
		if dep == nil {
			return
		}
		lf.OptionDeps[p] = true
		for _, pub := range dep.publicDependencies() {
			addOption(pub)
		}
	}
	for _, odepPath := range lf.OptionDependencies {
		addOption(odepPath)
	}
}

func lookupPrebuiltFile(set *descriptor.Set, path string) (*descriptor.File, bool) {
	if set == nil {
		return nil, false
	}
	if df, ok := set.FileByPath(path); ok && df != nil && !df.IsPlaceholder() {
		return df, true
	}
	fd, err := set.FindFileByPath(path)
	if err != nil || fd == nil || fd.IsPlaceholder() {
		return nil, false
	}
	df, ok := fd.(*descriptor.File)
	return df, ok
}
