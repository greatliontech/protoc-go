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

// ImportEdge records a validated direct import statement in a LoadedFile along
// with its source span for cycle and unused-import diagnostics.
type ImportEdge struct {
	Path     string
	Modifier syntax.ImportModifier
	Span     span.Span
	PathSpan span.Span
}

// LoadedFile holds a parsed .proto file, its structural FileSummary, its direct
// dependency lists, and its transitive RuntimeDeps / OptionDeps closures.
type LoadedFile struct {
	Path               string
	IsDirectInput      bool
	Src                []byte
	Tree               *syntax.Tree
	Summary            *FileSummary
	DirectImports      []ImportEdge
	Dependencies       []string
	PublicIndices      []int32
	WeakIndices        []int32
	OptionDependencies []string
	RuntimeDeps        map[string]bool
	OptionDeps         map[string]bool

	// Prebuilt holds a pre-materialized *descriptor.File when Path was resolved
	// from ClosureOptions.Descriptors without .proto source text.
	Prebuilt *descriptor.File

	loadedFromCanonicalWKT bool
	fromCanonicalWKT       bool
}

// PublicDependencies returns the subset of f.Dependencies declared with `import public`.
func (f *LoadedFile) PublicDependencies() []string {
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

// Closure holds the reachable import graph loaded for a set of entry .proto
// files in deterministic post-order topological dependency order.
type Closure struct {
	Entries []string
	Order   []*LoadedFile
	ByPath  map[string]*LoadedFile
}

// ClosureOptions configures LoadClosure.
type ClosureOptions struct {
	// IncludeStandardImports appends the canonical 20-file embedded
	// google/protobuf/*.proto bundle as a fallback source.Resolver.
	IncludeStandardImports bool

	// RequireSyntaxIdentifier requires an explicit `syntax` or `edition` header.
	RequireSyntaxIdentifier bool

	// Trees optionally supplies pre-parsed *syntax.Tree instances keyed by
	// canonical virtual path (used by incremental workspace snapshots to avoid
	// re-parsing unchanged files).
	Trees map[string]*syntax.Tree

	// Summaries optionally supplies pre-extracted *FileSummary instances keyed by
	// canonical virtual path.
	Summaries map[string]*FileSummary

	// Descriptors optionally supplies pre-materialized *descriptor.File entries
	// resolved when source text is absent from resolver and standard imports.
	Descriptors *descriptor.Set

	// Resilient continues loading sibling imports and entry files when an import
	// is missing or cyclic instead of aborting the importing file immediately.
	Resilient bool
}

// LoadClosure parses and loads only the reachable transitive dependency closure
// of entries from resolver, detecting duplicate direct imports and import
// cycles deterministically, ordering files in post-order topological dependency
// order, and computing separate RuntimeDeps and OptionDeps closures.
func LoadClosure(entries []string, resolver source.Resolver, opts ClosureOptions) (*Closure, []diag.Diagnostic) {
	effResolver := resolver
	if opts.IncludeStandardImports {
		if effResolver == nil {
			effResolver = wkt.Resolver()
		} else {
			effResolver = source.NewChain(effResolver, wkt.Resolver())
		}
	}

	bag := &diag.Bag{}
	c := &Closure{
		ByPath: make(map[string]*LoadedFile, len(entries)*2),
	}

	const (
		stateUnvisited uint8 = iota
		stateVisiting
		stateDone
	)
	state := make(map[string]uint8)
	var activeFiles []string
	var activeSpans []span.Span

	var loadOne func(filePath string, isDirect bool, callerFile string, callerSpan span.Span) (*LoadedFile, bool)
	loadOne = func(filePath string, isDirect bool, callerFile string, callerSpan span.Span) (*LoadedFile, bool) {
		if strings.IndexByte(filePath, 0) >= 0 {
			target := callerFile
			if target == "" {
				target = filePath
			}
			bag.Add(diag.Diagnostic{
				Severity: diag.SeverityError,
				Code:     CodeImportPath,
				File:     target,
				Span:     callerSpan,
				Message:  fmt.Sprintf("Invalid file path %q: embedded NUL byte.", filePath),
			})
			return nil, false
		}
		if err := source.ValidatePath(filePath); err != nil {
			target := callerFile
			if target == "" {
				target = filePath
			}
			bag.Add(diag.Diagnostic{
				Severity: diag.SeverityError,
				Code:     CodeImportPath,
				File:     target,
				Span:     callerSpan,
				Message:  err.Error(),
			})
			return nil, false
		}

		switch state[filePath] {
		case stateDone:
			lf := c.ByPath[filePath]
			if lf == nil {
				return nil, false
			}
			if isDirect {
				lf.IsDirectInput = true
			}
			return lf, true
		case stateVisiting:
			idx := slices.Index(activeFiles, filePath)
			chain := append(slices.Clone(activeFiles[idx:]), filePath)
			diagFile := callerFile
			diagSpan := callerSpan
			if idx >= 0 && idx < len(activeSpans) {
				diagFile = activeFiles[idx]
				diagSpan = activeSpans[idx]
			}
			bag.Add(diag.Diagnostic{
				Severity: diag.SeverityError,
				Code:     CodeImportCycle,
				File:     diagFile,
				Span:     diagSpan,
				Message:  fmt.Sprintf("File recursively imports itself: %s", strings.Join(chain, " -> ")),
			})
			return nil, false
		}

		var tree *syntax.Tree
		var src []byte
		var summary *FileSummary
		loadedCanonWKT := false
		if opts.Trees != nil {
			tree = opts.Trees[filePath]
		}
		if opts.IncludeStandardImports && wkt.Contains(filePath) {
			if cw, ok := getCanonicalWKTParsed()[filePath]; ok && (tree == nil || tree == cw.tree) {
				notShadowed := resolver == nil
				if !notShadowed {
					if _, rErr := resolver.Open(filePath); errors.Is(rErr, source.ErrNotFound) {
						notShadowed = true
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
		canResolve := func(p string) bool {
			if opts.Trees != nil && opts.Trees[p] != nil {
				return true
			}
			if effResolver != nil {
				if _, rErr := effResolver.Open(p); rErr == nil {
					return true
				}
			}
			_, ok := lookupPrebuiltFile(opts.Descriptors, p)
			return ok
		}

		if tree == nil {
			var openErr error
			if effResolver == nil {
				openErr = source.ErrNotFound
			} else {
				var data []byte
				data, openErr = effResolver.Open(filePath)
				if openErr == nil {
					src = data
					tree = syntax.Parse(src, syntax.Options{
						File:                    filePath,
						RequireSyntaxIdentifier: opts.RequireSyntaxIdentifier,
					})
				}
			}
			if openErr != nil {
				if errors.Is(openErr, source.ErrNotFound) {
					if prebuilt, ok := lookupPrebuiltFile(opts.Descriptors, filePath); ok {
						lf := &LoadedFile{
							Path:             filePath,
							IsDirectInput:    isDirect,
							RuntimeDeps:      make(map[string]bool),
							OptionDeps:       make(map[string]bool),
							Prebuilt:         prebuilt,
							fromCanonicalWKT: true,
						}
						var depEdges []ImportEdge
						var optEdges []ImportEdge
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
							edge := ImportEdge{Path: imp.Path(), Modifier: mod}
							lf.DirectImports = append(lf.DirectImports, edge)
							depEdges = append(depEdges, edge)
						}
						optImps := prebuilt.OptionImports()
						for i := range optImps.Len() {
							oimp := optImps.Get(i)
							lf.OptionDependencies = append(lf.OptionDependencies, oimp.Path())
							edge := ImportEdge{Path: oimp.Path(), Modifier: syntax.ImportOption}
							lf.DirectImports = append(lf.DirectImports, edge)
							if !oimp.IsPlaceholder() || canResolve(oimp.Path()) {
								optEdges = append(optEdges, edge)
							}
						}

						state[filePath] = stateVisiting
						activeFiles = append(activeFiles, filePath)
						aborted := false
						for _, edge := range depEdges {
							activeSpans = append(activeSpans, edge.Span)
							_, depOK := loadOne(edge.Path, false, filePath, edge.PathSpan)
							activeSpans = activeSpans[:len(activeSpans)-1]
							if !depOK && !opts.Resilient {
								aborted = true
							}
						}
						for _, edge := range optEdges {
							activeSpans = append(activeSpans, edge.Span)
							_, depOK := loadOne(edge.Path, false, filePath, edge.PathSpan)
							activeSpans = activeSpans[:len(activeSpans)-1]
							if !depOK && !opts.Resilient {
								aborted = true
							}
						}
						activeFiles = activeFiles[:len(activeFiles)-1]
						state[filePath] = stateDone
						if aborted && !opts.Resilient {
							return nil, false
						}
						c.ByPath[filePath] = lf
						c.Order = append(c.Order, lf)
						return lf, true
					}
				}
				target := callerFile
				if target == "" {
					target = filePath
				}
				msg := fmt.Sprintf("File not found: %s", filePath)
				if !errors.Is(openErr, source.ErrNotFound) {
					msg = fmt.Sprintf("Reading %s: %v", filePath, openErr)
				}
				bag.Add(diag.Diagnostic{
					Severity: diag.SeverityError,
					Code:     CodeImportNotFound,
					File:     target,
					Span:     callerSpan,
					Message:  msg,
				})
				return nil, false
			}
		} else if !loadedCanonWKT {
			src = tree.Green().Bytes()
		}

		// Collect outer .proto lexical/syntax diagnostics (excluding interior
		// `{ ... }` aggregate syntax errors, which Stage-2 option evaluation
		// reports only after verifying the option name).
		for _, d := range tree.Diagnostics() {
			if !syntax.IsAggregateCode(d.Code) {
				bag.Add(d)
			}
		}

		if summary == nil && opts.Summaries != nil {
			summary = opts.Summaries[filePath]
		}
		if summary == nil {
			summary = ExtractSummary(tree)
		}

		lf := &LoadedFile{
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
		var depEdges []ImportEdge
		var optEdges []ImportEdge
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
				bag.Add(diag.Diagnostic{
					Severity: diag.SeverityError,
					Code:     CodeImportDuplicate,
					File:     filePath,
					Span:     pathSpan,
					Message:  fmt.Sprintf("Import %q was listed twice.", impPath),
				})
				continue
			}
			seenDirect[impPath] = true

			edge := ImportEdge{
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

		state[filePath] = stateVisiting
		activeFiles = append(activeFiles, filePath)

		aborted := false
		for _, edge := range depEdges {
			activeSpans = append(activeSpans, edge.Span)
			_, depOK := loadOne(edge.Path, false, filePath, edge.PathSpan)
			activeSpans = activeSpans[:len(activeSpans)-1]
			if !depOK && !opts.Resilient {
				aborted = true
			}
		}
		for _, edge := range optEdges {
			activeSpans = append(activeSpans, edge.Span)
			_, depOK := loadOne(edge.Path, false, filePath, edge.PathSpan)
			activeSpans = activeSpans[:len(activeSpans)-1]
			if !depOK && !opts.Resilient {
				aborted = true
			}
		}

		activeFiles = activeFiles[:len(activeFiles)-1]
		state[filePath] = stateDone
		if aborted && !opts.Resilient {
			return nil, false
		}

		c.ByPath[filePath] = lf
		c.Order = append(c.Order, lf)
		return lf, true
	}

	seenEntry := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !seenEntry[entry] {
			seenEntry[entry] = true
			c.Entries = append(c.Entries, entry)
		}
		loadOne(entry, true, "", span.Span{})
	}

	// Compute separate transitive public_dependency closures for RuntimeDeps and OptionDeps.
	for _, lf := range c.Order {
		computeDependencyClosures(lf, c.ByPath)
		if lf.loadedFromCanonicalWKT && !lf.IsDirectInput {
			allCanon := true
			for _, dep := range lf.Dependencies {
				if d := c.ByPath[dep]; d == nil || !d.fromCanonicalWKT {
					allCanon = false
					break
				}
			}
			if allCanon {
				for _, odep := range lf.OptionDependencies {
					if d := c.ByPath[odep]; d == nil || !d.fromCanonicalWKT {
						allCanon = false
						break
					}
				}
			}
			lf.fromCanonicalWKT = allCanon
		}
	}

	return c, bag.Sorted()
}

func computeDependencyClosures(lf *LoadedFile, byPath map[string]*LoadedFile) {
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
		for _, pub := range dep.PublicDependencies() {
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
		for _, pub := range dep.PublicDependencies() {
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
