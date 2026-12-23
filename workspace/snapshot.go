package workspace

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// Options configures a Workspace and its initial file inventory. Use
// DefaultOptions() for standard defaults (`IncludeStandardImports: true`).
type Options struct {
	// Resolver resolves virtual forward-slash .proto paths for workspace and
	// dependency files.
	Resolver source.Resolver

	// Files lists initial editable workspace .proto paths known in Resolver.
	Files []string

	// ReadOnlyFiles lists additional visible .proto paths from read-only
	// dependencies (available for import completion, auto-import type/option
	// completion, suggested imports, definition, hover, and find-references,
	// and refused by mutating overlays and Rename).
	ReadOnlyFiles []string

	// Descriptors optionally supplies pre-materialized read-only dependency
	// descriptors for imports absent from Resolver (and standard well-known types
	// when IncludeStandardImports is enabled). Source files in Resolver take
	// precedence over Descriptors.
	Descriptors *descriptor.Set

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

	// MaxParseCacheEntries bounds the number of parsed syntax trees retained in
	// the Workspace's LRU parse cache (defaults to 4096 when <= 0).
	MaxParseCacheEntries int

	// MaxLinkCacheEntries bounds the number of structural closure digests retained
	// in the Workspace's LRU link-firewall cache (defaults to 512 when <= 0).
	MaxLinkCacheEntries int
}

const (
	defaultMaxParseCacheEntries = 4096
	defaultMaxLinkCacheEntries  = 512
)

// DefaultOptions returns standard Workspace Options (`IncludeStandardImports: true`).
func DefaultOptions() Options {
	return Options{
		IncludeStandardImports: true,
		MaxParseCacheEntries:   defaultMaxParseCacheEntries,
		MaxLinkCacheEntries:    defaultMaxLinkCacheEntries,
	}
}

// CompileOptions configures a Snapshot.Compile invocation. Use
// DefaultCompileOptions() for standard defaults (`IncludeImports: true`,
// `RetainSourceOptions: true`).
type CompileOptions struct {
	IncludeImports      bool
	IncludeSourceInfo   bool
	RetainSourceOptions bool
	Partial             bool
}

// DefaultCompileOptions returns standard Snapshot.Compile options
// (`IncludeImports: true`, `RetainSourceOptions: true`).
func DefaultCompileOptions() CompileOptions {
	return CompileOptions{
		IncludeImports:      true,
		RetainSourceOptions: true,
	}
}

// CacheStats reports cumulative CST parse-cache and FileSummary link-firewall
// hit/miss counters for a Workspace.
type CacheStats struct {
	ParseHits   uint64
	ParseMisses uint64
	LinkHits    uint64
	LinkMisses  uint64
}

type parseCacheKey struct {
	contentHash   [32]byte
	path          string
	requireSyntax bool
}

type importVisit struct {
	modifier     syntax.ImportModifier
	unquotedPath string
	hasPath      bool
	declSpan     span.Span
	pathSpan     span.Span
}

func isCrossNewlineInvalidImportModifier(mode syntax.SyntaxMode, imp syntax.ImportDecl) bool {
	modTok, hasMod := imp.ModifierToken()
	if !hasMod || isValidImportModifier(modTok.Text(), mode) {
		return false
	}
	kwTok, hasKW := imp.Keyword()
	return hasKW && hasNewlineBetweenAdjacentTokens(kwTok, modTok)
}

func collectImports(tree *syntax.Tree) []importVisit {
	if tree == nil {
		return nil
	}
	mode := tree.Mode()
	var out []importVisit
	for imp := range tree.View().Imports() {
		if isCrossNewlineInvalidImportModifier(mode, imp) {
			continue
		}
		iv := importVisit{
			modifier: imp.Modifier(),
			declSpan: imp.Node().Span(),
		}
		if pn, ok := imp.Path(); ok {
			iv.pathSpan = pn.Node().Span()
			if unq, uOK := pn.Unescaped(); uOK {
				iv.unquotedPath = unq
				iv.hasPath = true
			}
		}
		out = append(out, iv)
	}
	return out
}

func collectPackages(tree *syntax.Tree) ([]compile.PackageVisit, protoreflect.FullName) {
	if tree == nil {
		return nil, ""
	}
	var pkgs []compile.PackageVisit
	var eff protoreflect.FullName
	hasEff := false
	compile.ForEachPackage(tree, func(pv compile.PackageVisit) {
		pkgs = append(pkgs, pv)
		if !hasEff && pv.HasName {
			eff = pv.Name
			hasEff = true
		}
	})
	return pkgs, eff
}

type parsedUnit struct {
	path             string
	src              []byte
	contentHash      [32]byte
	tree             *syntax.Tree
	summary          *compile.FileSummary
	exactKey         bool // true when lexical/header anomalies require exact contentHash in firewall key
	fromCanonicalWKT bool

	headersOnce    sync.Once
	pkg            protoreflect.FullName
	pkgs           []compile.PackageVisit
	imports        []importVisit
	declsOnce      sync.Once
	decls          []cstDeclEntry
	declIndexOnce  sync.Once
	declByFullName map[protoreflect.FullName][]int
}

func (u *parsedUnit) initHeaders() {
	if u == nil {
		return
	}
	u.headersOnce.Do(func() {
		u.pkgs, u.pkg = collectPackages(u.tree)
		u.imports = collectImports(u.tree)
	})
}

func (u *parsedUnit) effectivePackage() protoreflect.FullName {
	if u == nil {
		return ""
	}
	u.initHeaders()
	return u.pkg
}

func (u *parsedUnit) effectivePackages() []compile.PackageVisit {
	if u == nil {
		return nil
	}
	u.initHeaders()
	return u.pkgs
}

func (u *parsedUnit) effectiveImports() []importVisit {
	if u == nil {
		return nil
	}
	u.initHeaders()
	return u.imports
}

func (u *parsedUnit) declarations() []cstDeclEntry {
	if u == nil {
		return nil
	}
	u.declsOnce.Do(func() {
		u.decls = indexCSTDeclarations(u.tree)
	})
	return u.decls
}

func (u *parsedUnit) declarationIndices(fullName protoreflect.FullName) ([]cstDeclEntry, []int) {
	if u == nil {
		return nil, nil
	}
	decls := u.declarations()
	u.declIndexOnce.Do(func() {
		idx := make(map[protoreflect.FullName][]int, len(decls))
		for i, d := range decls {
			idx[d.fullName] = append(idx[d.fullName], i)
		}
		u.declByFullName = idx
	})
	return decls, u.declByFullName[fullName]
}

func (u *parsedUnit) matchDeclaration(
	fullName protoreflect.FullName,
	kind compile.SymbolKind,
	enumParent protoreflect.FullName,
	nameSpan span.Span,
) (cstDeclEntry, bool) {
	decls, indices := u.declarationIndices(fullName)
	if len(indices) == 0 {
		return cstDeclEntry{}, false
	}
	if nameSpan != (span.Span{}) {
		for _, idx := range indices {
			d := decls[idx]
			if d.nameSpan == nameSpan &&
				(kind == 0 || d.kind == kind) &&
				(enumParent == "" || d.enumParent == enumParent) {
				return d, true
			}
		}
	}
	if enumParent != "" {
		for _, idx := range indices {
			d := decls[idx]
			if (kind == 0 || d.kind == kind) && d.enumParent == enumParent {
				return d, true
			}
		}
		return cstDeclEntry{}, false
	}
	for _, idx := range indices {
		d := decls[idx]
		if kind == 0 || d.kind == kind {
			return d, true
		}
	}
	return cstDeclEntry{}, false
}

type canonicalWKTPkgSet struct {
	exactOrPrefix map[protoreflect.FullName]bool
	fullPkgs      map[protoreflect.FullName]bool
}

var getCanonicalWKTPkgs = sync.OnceValue(func() canonicalWKTPkgSet {
	s := canonicalWKTPkgSet{
		exactOrPrefix: make(map[protoreflect.FullName]bool),
		fullPkgs:      make(map[protoreflect.FullName]bool),
	}
	for _, df := range wkt.DescriptorSet().Files() {
		pkg := df.Package()
		if pkg == "" {
			continue
		}
		s.fullPkgs[pkg] = true
		for p := pkg; p != ""; p = p.Parent() {
			s.exactOrPrefix[p] = true
		}
	}
	return s
})

var getCanonicalWKTUnits = sync.OnceValue(func() map[string]*parsedUnit {
	paths := wkt.Paths()
	res := wkt.Resolver()
	out := make(map[string]*parsedUnit, len(paths))
	for _, p := range paths {
		data, err := res.Open(p)
		if err != nil {
			panic(fmt.Sprintf("workspace: reading embedded WKT %s: %v", p, err))
		}
		tr, sumSummary, ok := compile.CanonicalWKT(p)
		if !ok {
			panic(fmt.Sprintf("workspace: missing canonical WKT AST for %s", p))
		}
		sum := sha256.Sum256(data)
		out[p] = &parsedUnit{
			path:             p,
			src:              data,
			contentHash:      sum,
			tree:             tr,
			summary:          sumSummary,
			exactKey:         hasFirewallExactTriggers(tr),
			fromCanonicalWKT: true,
		}
	}
	return out
})

var getCanonicalWKTDescriptorDocs = sync.OnceValue(func() map[protoreflect.Descriptor]string {
	out := make(map[protoreflect.Descriptor]string, 768)
	record := func(wf *descriptor.File, d protoreflect.Descriptor) {
		if d == nil {
			return
		}
		if doc := extractSourceLocationDoc(wf.SourceLocations().ByDescriptor(d)); doc != "" {
			out[d] = doc
		}
	}
	recordEnum := func(wf *descriptor.File, ed protoreflect.EnumDescriptor) {
		record(wf, ed)
		vals := ed.Values()
		for i := range vals.Len() {
			record(wf, vals.Get(i))
		}
	}
	for _, wf := range wkt.DescriptorSet().Files() {
		enums := wf.Enums()
		for i := range enums.Len() {
			recordEnum(wf, enums.Get(i))
		}
		exts := wf.Extensions()
		for i := range exts.Len() {
			record(wf, exts.Get(i))
		}
		svcs := wf.Services()
		for i := range svcs.Len() {
			sd := svcs.Get(i)
			record(wf, sd)
			meths := sd.Methods()
			for j := range meths.Len() {
				record(wf, meths.Get(j))
			}
		}
		descriptor.ForEachMessageInFile(wf, func(md protoreflect.MessageDescriptor) bool {
			record(wf, md)
			flds := md.Fields()
			for i := range flds.Len() {
				record(wf, flds.Get(i))
			}
			ofs := md.Oneofs()
			for i := range ofs.Len() {
				record(wf, ofs.Get(i))
			}
			mExts := md.Extensions()
			for i := range mExts.Len() {
				record(wf, mExts.Get(i))
			}
			mEnums := md.Enums()
			for i := range mEnums.Len() {
				recordEnum(wf, mEnums.Get(i))
			}
			return true
		})
	}
	return out
})

type linkedCacheEntry struct {
	res                   *compile.Result
	err                   error
	contentSensitiveFiles map[string][32]byte
}

type parseLRUItem struct {
	key  parseCacheKey
	unit *parsedUnit
}

type linkLRUItem struct {
	digest [32]byte
	bucket []*linkedCacheEntry
}

// Workspace owns immutable base configuration and concurrency-safe memoization
// caches shared across all derived immutable Snapshots.
type Workspace struct {
	baseResolver        source.Resolver
	baseFiles           []string
	readOnlyFiles       []string
	descriptors         *descriptor.Set
	includeStd          bool
	requireSyntax       bool
	allowUnstable       bool
	strictUnusedImports bool

	maxParseEntries int
	parseMu         sync.Mutex
	parseCache      map[parseCacheKey]*list.Element
	parseLRU        *list.List

	maxLinkEntries int
	linkMu         sync.Mutex
	linkCache      map[[32]byte]*list.Element
	linkLRU        *list.List

	parseHits   atomic.Uint64
	parseMisses atomic.Uint64
	linkHits    atomic.Uint64
	linkMisses  atomic.Uint64

	roExtOnce   sync.Once
	roExtPaths  []string
	roExtStatic bool
	roExtFiles  []protoreflect.FileDescriptor
	roUnitsOnce sync.Once
	roUnits     []*parsedUnit

	initial *Snapshot
}

// New constructs a concurrency-safe Workspace from opts.
func New(opts Options) (*Workspace, error) {
	roFiles, err := normalizePathSet(opts.ReadOnlyFiles)
	if err != nil {
		return nil, err
	}
	baseFiles, err := normalizePathSet(opts.Files)
	if err != nil {
		return nil, err
	}
	for _, f := range baseFiles {
		if _, isRO := slices.BinarySearch(roFiles, f); isRO {
			return nil, fmt.Errorf("%w: %s is listed in both Files and ReadOnlyFiles", ErrReadOnly, f)
		}
		if opts.IncludeStandardImports && wkt.Contains(f) {
			return nil, fmt.Errorf("%w: %s is a standard well-known type", ErrReadOnly, f)
		}
	}

	maxParse := opts.MaxParseCacheEntries
	if maxParse <= 0 {
		maxParse = defaultMaxParseCacheEntries
	}
	maxLink := opts.MaxLinkCacheEntries
	if maxLink <= 0 {
		maxLink = defaultMaxLinkCacheEntries
	}

	ws := &Workspace{
		baseResolver:        opts.Resolver,
		baseFiles:           baseFiles,
		readOnlyFiles:       roFiles,
		descriptors:         opts.Descriptors,
		includeStd:          opts.IncludeStandardImports,
		requireSyntax:       opts.RequireSyntaxIdentifier,
		allowUnstable:       opts.AllowUnstable,
		strictUnusedImports: opts.StrictUnusedImports,
		maxParseEntries:     maxParse,
		parseCache:          make(map[parseCacheKey]*list.Element),
		parseLRU:            list.New(),
		maxLinkEntries:      maxLink,
		linkCache:           make(map[[32]byte]*list.Element),
		linkLRU:             list.New(),
	}
	ws.initial = &Snapshot{
		ws:      ws,
		overlay: source.NewOverlay(opts.Resolver),
		files:   baseFiles,
	}
	return ws, nil
}

// Snapshot returns the initial immutable Snapshot of w.
func (w *Workspace) Snapshot() *Snapshot {
	if w == nil {
		return nil
	}
	return w.initial
}

// Stats returns a snapshot of w's cumulative parse and link-firewall cache counters.
func (w *Workspace) Stats() CacheStats {
	if w == nil {
		return CacheStats{}
	}
	return CacheStats{
		ParseHits:   w.parseHits.Load(),
		ParseMisses: w.parseMisses.Load(),
		LinkHits:    w.linkHits.Load(),
		LinkMisses:  w.linkMisses.Load(),
	}
}

func (w *Workspace) isReadOnlyPath(path string) bool {
	if w == nil {
		return false
	}
	if w.includeStd && wkt.Contains(path) {
		return true
	}
	_, ok := slices.BinarySearch(w.readOnlyFiles, path)
	return ok
}

// readOnlyExtensionFiles lazily discovers configured ReadOnlyFiles that declare
// `extend` blocks. When every transitive import is itself read-only, the linked
// descriptors are cached once on Workspace for O(1) lookup. When a read-only
// extension file transitively imports a non-read-only path, it compiles against
// s (reusing the Workspace link firewall) so edits or creations of editable
// dependencies stay live.
func (s *Snapshot) readOnlyExtensionFiles() []protoreflect.FileDescriptor {
	if s == nil || s.ws == nil || s.ws.baseResolver == nil || len(s.ws.readOnlyFiles) == 0 || s.ws.initial == nil {
		return nil
	}
	w := s.ws
	w.roExtOnce.Do(func() {
		var extPaths []string
		for _, p := range w.readOnlyFiles {
			raw, err := w.baseResolver.Open(p)
			if err != nil || !bytes.Contains(raw, []byte("extend")) {
				continue
			}
			u := w.getOrParse(p, raw)
			if u != nil && treeDeclaresExtend(u.tree) {
				extPaths = append(extPaths, p)
			}
		}
		if len(extPaths) == 0 {
			w.roExtStatic = true
			return
		}
		w.roExtPaths = extPaths

		// Determine whether the transitive import graph of extPaths stays strictly
		// inside read-only files and standard WKTs.
		static := true
		w.initial.walkImportClosure(
			extPaths,
			func(_ importGraphNode, depPath string, _ syntax.ImportModifier) bool {
				return depPath != "" && !(w.includeStd && wkt.Contains(depPath))
			},
			func(node importGraphNode) bool {
				node.forEachImport(func(depPath string, _ syntax.ImportModifier) {
					if static && depPath != "" && !w.isReadOnlyPath(depPath) {
						static = false
					}
				})
				return static
			},
		)
		w.roExtStatic = static
		if static {
			w.roExtFiles = w.initial.compileExtensionFileDescriptors(extPaths)
		}
	})
	if w.roExtStatic {
		return w.roExtFiles
	}
	return s.compileExtensionFileDescriptors(w.roExtPaths)
}

func (s *Snapshot) compileExtensionFileDescriptors(extPaths []string) []protoreflect.FileDescriptor {
	if len(extPaths) == 0 {
		return nil
	}
	res, _, err := s.compileInternal(extPaths, CompileOptions{
		IncludeImports:      true,
		IncludeSourceInfo:   true,
		RetainSourceOptions: true,
		Partial:             true,
	})
	if err != nil || res == nil || res.Set() == nil {
		return nil
	}
	out := make([]protoreflect.FileDescriptor, 0, len(extPaths))
	for _, p := range extPaths {
		if df, ok := res.Set().FileByPath(p); ok && df != nil && !df.IsPlaceholder() {
			out = append(out, df)
		}
	}
	return out
}

// readOnlyUnits lazily parses and caches the declaration indexes of configured
// ReadOnlyFiles so unimported message/enum completions and import suggestions
// remain O(1) after the first lookup without linking unrelated dependency files.
func (w *Workspace) readOnlyUnits() []*parsedUnit {
	if w == nil || w.baseResolver == nil || len(w.readOnlyFiles) == 0 {
		return nil
	}
	w.roUnitsOnce.Do(func() {
		out := make([]*parsedUnit, 0, len(w.readOnlyFiles))
		for _, p := range w.readOnlyFiles {
			raw, err := w.baseResolver.Open(p)
			if err != nil {
				continue
			}
			if u := w.getOrParse(p, raw); u != nil {
				_ = u.declarations()
				out = append(out, u)
			}
		}
		w.roUnits = out
	})
	return w.roUnits
}

func treeDeclaresExtend(tree *syntax.Tree) bool {
	if tree == nil {
		return false
	}
	var walk func(n cst.Node) bool
	walk = func(n cst.Node) bool {
		for ch := range n.ChildNodes() {
			switch ch.Kind() {
			case cst.KindExtendDecl:
				return true
			case cst.KindMessageDecl, cst.KindGroupDecl:
				if walk(ch) {
					return true
				}
			}
		}
		return false
	}
	return walk(tree.Root())
}

func (w *Workspace) getOrParse(path string, src []byte) *parsedUnit {
	sum := sha256.Sum256(src)
	key := parseCacheKey{
		contentHash:   sum,
		path:          path,
		requireSyntax: w.requireSyntax,
	}

	w.parseMu.Lock()
	if elem, ok := w.parseCache[key]; ok {
		w.parseLRU.MoveToFront(elem)
		unit := elem.Value.(*parseLRUItem).unit
		w.parseMu.Unlock()
		w.parseHits.Add(1)
		return unit
	}
	w.parseMu.Unlock()

	cloned := bytes.Clone(src)
	tree := syntax.Parse(cloned, syntax.Options{
		File:                    path,
		RequireSyntaxIdentifier: w.requireSyntax,
	})
	summary := compile.ExtractSummary(tree)
	exact := hasFirewallExactTriggers(tree)
	unit := &parsedUnit{
		path:        path,
		src:         cloned,
		contentHash: sum,
		tree:        tree,
		summary:     summary,
		exactKey:    exact,
	}

	w.parseMu.Lock()
	if elem, ok := w.parseCache[key]; ok {
		w.parseLRU.MoveToFront(elem)
		existing := elem.Value.(*parseLRUItem).unit
		w.parseMu.Unlock()
		w.parseHits.Add(1)
		return existing
	}
	if w.parseLRU.Len() >= w.maxParseEntries {
		if tail := w.parseLRU.Back(); tail != nil {
			evicted := w.parseLRU.Remove(tail).(*parseLRUItem)
			delete(w.parseCache, evicted.key)
		}
	}
	w.parseCache[key] = w.parseLRU.PushFront(&parseLRUItem{key: key, unit: unit})
	w.parseMu.Unlock()
	w.parseMisses.Add(1)
	return unit
}

func hasFirewallExactTriggers(tree *syntax.Tree) bool {
	if len(tree.Diagnostics()) > 0 {
		return true
	}
	pkgCount := 0
	for range tree.View().Packages() {
		pkgCount++
		if pkgCount > 1 {
			return true
		}
	}
	synOrEdCount := 0
	for ch := range tree.Root().ChildNodes() {
		if ch.Kind() == cst.KindSyntaxDecl || ch.Kind() == cst.KindEditionDecl {
			synOrEdCount++
			if synOrEdCount > 1 {
				return true
			}
		}
	}
	for tok := range tree.Root().Tokens() {
		if tok.Kind() == token.KindSymbol && tok.Text() == "#" {
			return true
		}
	}
	return false
}

type fileRefsKey struct {
	path string
	tree *syntax.Tree
	res  *compile.Result
}

// Snapshot is an immutable, concurrency-safe point-in-time view of a Workspace
// paired with copy-on-write file overlays.
type Snapshot struct {
	ws      *Workspace
	overlay *source.Overlay
	files   []string // sorted editable workspace paths active in this snapshot

	unitsMu sync.RWMutex
	units   map[string]*parsedUnit

	refsMu sync.RWMutex
	refs   map[fileRefsKey][]fileRefOccurrence

	fallbackOnce sync.Once
	prebuilts    []*descriptor.File
	fallbacks    []protoreflect.FileDescriptor

	visibleOnce sync.Once
	visible     []string
	visibleNoWK []string

	partialOnce sync.Once
	partialRes  *compile.Result
	partialErr  error

	visNoWKTOnce sync.Once
	visNoWKTRes  *compile.Result

	visWithWKTOnce sync.Once
	visWithWKTRes  *compile.Result
}

// Workspace returns the parent *Workspace owning s's memoization caches.
func (s *Snapshot) Workspace() *Workspace {
	if s == nil {
		return nil
	}
	return s.ws
}

// Files returns a sorted copy of the editable workspace .proto paths active in s.
func (s *Snapshot) Files() []string {
	if s == nil {
		return nil
	}
	return slices.Clone(s.files)
}

// VisibleFiles returns the sorted union of editable workspace files, configured
// read-only dependency files, active pre-materialized dependency descriptors,
// and (when enabled) the 20 canonical well-known types.
func (s *Snapshot) VisibleFiles() []string {
	return slices.Clone(s.visibleSlice())
}

func (s *Snapshot) initVisible() {
	if s == nil || s.ws == nil {
		return
	}
	s.visibleOnce.Do(func() {
		descFiles := s.activePrebuiltDescriptors()
		seen := make(map[string]struct{}, len(s.files)+len(s.ws.readOnlyFiles)+len(descFiles)+20)
		var out []string
		add := func(p string) {
			if _, dup := seen[p]; !dup {
				seen[p] = struct{}{}
				out = append(out, p)
			}
		}
		for _, p := range s.files {
			add(p)
		}
		for _, p := range s.ws.readOnlyFiles {
			add(p)
		}
		for _, df := range descFiles {
			add(df.Path())
		}
		if !s.ws.includeStd {
			slices.Sort(out)
			s.visible = out
			s.visibleNoWK = out
			return
		}
		noWK := slices.Clone(out)
		slices.Sort(noWK)
		s.visibleNoWK = noWK
		for _, p := range wkt.Paths() {
			add(p)
		}
		slices.Sort(out)
		s.visible = out
	})
}

func (s *Snapshot) visibleSlice() []string {
	if s == nil || s.ws == nil {
		return nil
	}
	s.initVisible()
	return s.visible
}

func (s *Snapshot) visibleNonWKTSlice() []string {
	if s == nil || s.ws == nil {
		return nil
	}
	s.initVisible()
	return s.visibleNoWK
}

func (s *Snapshot) isAbsentInOverlay(path string) bool {
	if s.ws.includeStd && wkt.Contains(path) {
		return false
	}
	exists, err := s.overlay.Exists(path)
	return err == nil && !exists
}

func (s *Snapshot) prebuiltDescriptor(path string) (*descriptor.File, bool) {
	if s == nil || s.ws == nil || s.ws.descriptors == nil {
		return nil, false
	}
	if err := source.ValidatePath(path); err != nil {
		return nil, false
	}
	if !s.isAbsentInOverlay(path) {
		return nil, false
	}
	if df, ok := s.ws.descriptors.FileByPath(path); ok && df != nil && !df.IsPlaceholder() {
		return df, true
	}
	fd, err := s.ws.descriptors.FindFileByPath(path)
	if err != nil || fd == nil || fd.IsPlaceholder() {
		return nil, false
	}
	df, ok := fd.(*descriptor.File)
	return df, ok
}

func (s *Snapshot) isUnshadowedCanonicalWKT(path string) bool {
	if s == nil || s.ws == nil || !s.ws.includeStd || !wkt.Contains(path) {
		return false
	}
	if overridden, _ := s.overlay.HasOverride(path); overridden {
		return false
	}
	exists, err := s.overlay.Exists(path)
	return err == nil && !exists
}

func (s *Snapshot) initFallbacks() {
	if s == nil || s.ws == nil {
		return
	}
	s.fallbackOnce.Do(func() {
		if s.ws.descriptors != nil {
			all := s.ws.descriptors.AllFiles()
			pre := make([]*descriptor.File, 0, len(all))
			seenPre := make(map[string]struct{}, len(all))
			for _, fd := range all {
				df, ok := fd.(*descriptor.File)
				if !ok || df == nil || df.IsPlaceholder() {
					continue
				}
				p := df.Path()
				if _, dup := seenPre[p]; dup {
					continue
				}
				if source.ValidatePath(p) != nil || !s.isAbsentInOverlay(p) {
					continue
				}
				seenPre[p] = struct{}{}
				pre = append(pre, df)
			}
			s.prebuilts = pre
		}

		out := make([]protoreflect.FileDescriptor, 0, len(s.prebuilts)+20)
		seen := make(map[string]struct{}, len(s.prebuilts)+20)
		for _, df := range s.prebuilts {
			seen[df.Path()] = struct{}{}
			out = append(out, df)
		}
		if s.ws.includeStd {
			for _, wf := range wkt.DescriptorSet().AllFiles() {
				if wf == nil || wf.IsPlaceholder() {
					continue
				}
				p := wf.Path()
				if _, dup := seen[p]; !dup && s.isUnshadowedCanonicalWKT(p) {
					seen[p] = struct{}{}
					out = append(out, wf)
				}
			}
		}
		s.fallbacks = out
	})
}

func (s *Snapshot) activePrebuiltDescriptors() []*descriptor.File {
	if s == nil || s.ws == nil || s.ws.descriptors == nil {
		return nil
	}
	s.initFallbacks()
	return s.prebuilts
}

func (s *Snapshot) activeFallbackFileDescriptors() []protoreflect.FileDescriptor {
	if s == nil || s.ws == nil {
		return nil
	}
	s.initFallbacks()
	return s.fallbacks
}

// IsReadOnly reports whether path is a read-only dependency, pre-materialized
// descriptor dependency, or standard well-known type in s.
func (s *Snapshot) IsReadOnly(path string) bool {
	if s == nil || s.ws == nil {
		return false
	}
	if s.ws.isReadOnlyPath(path) {
		return true
	}
	if _, editable := slices.BinarySearch(s.files, path); editable {
		return false
	}
	// Unlisted files resolved from baseResolver that were never opened/registered
	// in s.files are treated as read-only dependencies during Rename unless opened.
	if s.ws.baseResolver != nil {
		if exists, err := s.overlay.Exists(path); err == nil && exists {
			return true
		}
	}
	if _, ok := s.prebuiltDescriptor(path); ok {
		return true
	}
	return false
}

// Resolver returns a pure virtual source.Resolver reflecting s's overlay (plus
// standard well-known types when IncludeStandardImports is enabled).
func (s *Snapshot) Resolver() source.Resolver {
	if s == nil || s.ws == nil {
		return source.NewOverlay(nil)
	}
	if s.ws.includeStd {
		return source.NewChain(s.overlay, wkt.Resolver())
	}
	return s.overlay
}

// Exists reports whether path resolves in s.
func (s *Snapshot) Exists(path string) bool {
	if s == nil || s.ws == nil || source.ValidatePath(path) != nil {
		return false
	}
	s.unitsMu.RLock()
	if s.units != nil {
		if _, ok := s.units[path]; ok {
			s.unitsMu.RUnlock()
			return true
		}
	}
	s.unitsMu.RUnlock()

	exists, err := s.overlay.Exists(path)
	if err != nil {
		return false
	}
	if exists {
		return true
	}
	if s.ws.includeStd && wkt.Contains(path) {
		overridden, deleted := s.overlay.HasOverride(path)
		return !(overridden && deleted)
	}
	return false
}

// ReadFile returns a defensive copy of path's current bytes in s.
func (s *Snapshot) ReadFile(path string) ([]byte, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	if s == nil || s.ws == nil {
		return nil, fmt.Errorf("%w: %s", source.ErrNotFound, path)
	}
	data, err := s.overlay.Open(path)
	if err == nil {
		return data, nil
	}
	if errors.Is(err, source.ErrNotFound) && s.ws.includeStd && wkt.Contains(path) {
		if overridden, deleted := s.overlay.HasOverride(path); overridden && deleted {
			return nil, err
		}
		return wkt.Resolver().Open(path)
	}
	return nil, err
}

func (s *Snapshot) parsedUnit(path string) (*parsedUnit, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	if s == nil || s.ws == nil {
		return nil, fmt.Errorf("%w: %s", source.ErrNotFound, path)
	}

	s.unitsMu.RLock()
	if s.units != nil {
		if cached, ok := s.units[path]; ok {
			s.unitsMu.RUnlock()
			s.ws.parseHits.Add(1)
			return cached, nil
		}
	}
	s.unitsMu.RUnlock()

	var u *parsedUnit
	if s.isUnshadowedCanonicalWKT(path) {
		if wktU, ok := getCanonicalWKTUnits()[path]; ok {
			u = wktU
			s.ws.parseHits.Add(1)
		} else {
			wktData, wErr := wkt.Resolver().Open(path)
			if wErr != nil {
				return nil, wErr
			}
			u = s.ws.getOrParse(path, wktData)
		}
	} else {
		data, err := s.overlay.Open(path)
		if err == nil {
			u = s.ws.getOrParse(path, data)
		} else if errors.Is(err, source.ErrNotFound) && s.ws.includeStd && wkt.Contains(path) {
			if overridden, deleted := s.overlay.HasOverride(path); overridden && deleted {
				return nil, err
			}
			if wktU, ok := getCanonicalWKTUnits()[path]; ok {
				u = wktU
				s.ws.parseHits.Add(1)
			} else {
				wktData, wErr := wkt.Resolver().Open(path)
				if wErr != nil {
					return nil, wErr
				}
				u = s.ws.getOrParse(path, wktData)
			}
		} else {
			return nil, err
		}
	}

	s.unitsMu.Lock()
	if s.units == nil {
		s.units = make(map[string]*parsedUnit, 4)
	}
	if existing, ok := s.units[path]; ok {
		s.unitsMu.Unlock()
		return existing, nil
	}
	s.units[path] = u
	s.unitsMu.Unlock()
	return u, nil
}

// Tree returns the memoized lossless *syntax.Tree for path in s.
func (s *Snapshot) Tree(path string) (*syntax.Tree, error) {
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	return u.tree, nil
}

func (s *Snapshot) effectivePackages(path string) ([]compile.PackageVisit, error) {
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	return u.effectivePackages(), nil
}

func (s *Snapshot) effectiveImports(path string) ([]importVisit, error) {
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	return u.effectiveImports(), nil
}

func (s *Snapshot) fileDeclarations(path string) ([]cstDeclEntry, *syntax.Tree, error) {
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, nil, err
	}
	return u.declarations(), u.tree, nil
}

// Summary returns the memoized trivia-insensitive *compile.FileSummary for path in s.
func (s *Snapshot) Summary(path string) (*compile.FileSummary, error) {
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	return u.summary, nil
}

// LineIndex returns the `\n` / Tab-8 *span.LineIndex for path in s.
func (s *Snapshot) LineIndex(path string) (*span.LineIndex, error) {
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	return u.tree.LineIndex(), nil
}

// Open returns a new Snapshot with path's editor buffer set to content,
// registering path in the active editable workspace file set. It returns
// ErrReadOnly if path is a read-only dependency or standard well-known type.
func (s *Snapshot) Open(path string, content []byte) (*Snapshot, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	if s == nil || s.ws == nil {
		return nil, fmt.Errorf("%w: %s", source.ErrNotFound, path)
	}
	if s.ws.isReadOnlyPath(path) {
		return nil, fmt.Errorf("%w: %s", ErrReadOnly, path)
	}
	nextOverlay, err := s.overlay.WithFile(path, content)
	if err != nil {
		return nil, err
	}
	return &Snapshot{
		ws:      s.ws,
		overlay: nextOverlay,
		files:   insertSortedUnique(s.files, path),
	}, nil
}

// Update returns a new Snapshot updating an existing editable workspace file's
// content. It returns source.ErrNotFound if path does not currently exist in s,
// or ErrReadOnly if path is read-only.
func (s *Snapshot) Update(path string, content []byte) (*Snapshot, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	if s == nil || s.ws == nil {
		return nil, fmt.Errorf("%w: %s", source.ErrNotFound, path)
	}
	if s.ws.isReadOnlyPath(path) || s.IsReadOnly(path) {
		return nil, fmt.Errorf("%w: %s", ErrReadOnly, path)
	}
	if !s.Exists(path) {
		return nil, fmt.Errorf("%w: %s", source.ErrNotFound, path)
	}
	nextOverlay, err := s.overlay.WithFile(path, content)
	if err != nil {
		return nil, err
	}
	return &Snapshot{
		ws:      s.ws,
		overlay: nextOverlay,
		files:   insertSortedUnique(s.files, path),
	}, nil
}

// Create returns a new Snapshot creating a new editable workspace file at path.
// It returns ErrAlreadyExists if path already exists in s, or ErrReadOnly if
// path is reserved as read-only.
func (s *Snapshot) Create(path string, content []byte) (*Snapshot, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	if s == nil || s.ws == nil {
		return nil, fmt.Errorf("%w: %s", source.ErrNotFound, path)
	}
	if s.ws.isReadOnlyPath(path) {
		return nil, fmt.Errorf("%w: %s", ErrReadOnly, path)
	}
	if s.Exists(path) {
		return nil, fmt.Errorf("%w: %s", ErrAlreadyExists, path)
	}
	nextOverlay, err := s.overlay.WithFile(path, content)
	if err != nil {
		return nil, err
	}
	return &Snapshot{
		ws:      s.ws,
		overlay: nextOverlay,
		files:   insertSortedUnique(s.files, path),
	}, nil
}

// Delete returns a new Snapshot masking path with a deletion tombstone and
// removing it from the active workspace file set. It returns source.ErrNotFound
// if path does not exist in s, or ErrReadOnly if path is read-only.
func (s *Snapshot) Delete(path string) (*Snapshot, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	if s == nil || s.ws == nil {
		return nil, fmt.Errorf("%w: %s", source.ErrNotFound, path)
	}
	if s.ws.isReadOnlyPath(path) || s.IsReadOnly(path) {
		return nil, fmt.Errorf("%w: %s", ErrReadOnly, path)
	}
	if !s.Exists(path) {
		return nil, fmt.Errorf("%w: %s", source.ErrNotFound, path)
	}
	nextOverlay, err := s.overlay.WithDeleted(path)
	if err != nil {
		return nil, err
	}
	return &Snapshot{
		ws:      s.ws,
		overlay: nextOverlay,
		files:   removeSorted(s.files, path),
	}, nil
}

// Close removes any in-memory overlay override or deletion tombstone on path,
// reverting path to the Workspace's base Resolver and initial Files state.
func (s *Snapshot) Close(path string) (*Snapshot, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	if s == nil || s.ws == nil {
		return nil, fmt.Errorf("%w: %s", source.ErrNotFound, path)
	}
	nextOverlay, err := s.overlay.WithoutOverride(path)
	if err != nil {
		return nil, err
	}
	nextFiles := removeSorted(s.files, path)
	if _, inBase := slices.BinarySearch(s.ws.baseFiles, path); inBase {
		nextFiles = insertSortedUnique(nextFiles, path)
	}
	return &Snapshot{
		ws:      s.ws,
		overlay: nextOverlay,
		files:   nextFiles,
	}, nil
}

func (s *Snapshot) allScanFiles(compRes *compile.Result) []string {
	visible := s.visibleSlice()
	if compRes == nil {
		return visible
	}
	for _, cf := range compRes.Files() {
		visible = insertSortedUnique(visible, cf.Path())
	}
	return visible
}

// CompileResult holds the output of a Snapshot.Compile invocation, pairing
// firewall-memoized descriptors and diagnostics with the snapshot's exact
// current CSTs and FileSummaries.
type CompileResult struct {
	snap            *Snapshot
	entries         []string
	opts            CompileOptions
	raw             *compile.Result
	units           map[string]*parsedUnit
	hasShiftedTrees bool
	hasShiftedSCI   bool

	sciOnce  sync.Once
	freshRaw *compile.Result
}

func newCompileResult(
	snap *Snapshot,
	entries []string,
	opts CompileOptions,
	raw *compile.Result,
	units map[string]*parsedUnit,
) *CompileResult {
	shiftedTrees := false
	if raw != nil {
		for _, cf := range raw.Files() {
			if u, ok := units[cf.Path()]; ok && cf.Tree() != u.tree {
				shiftedTrees = true
				break
			}
		}
	}
	return &CompileResult{
		snap:            snap,
		entries:         slices.Clone(entries),
		opts:            opts,
		raw:             raw,
		units:           units,
		hasShiftedTrees: shiftedTrees,
		hasShiftedSCI:   opts.IncludeSourceInfo && shiftedTrees,
	}
}

func (r *CompileResult) refreshRaw() *compile.Result {
	if r == nil || r.raw == nil {
		return nil
	}
	if r.snap == nil || r.snap.ws == nil {
		return r.raw
	}
	r.sciOnce.Do(func() {
		trees := make(map[string]*syntax.Tree, len(r.units))
		summaries := make(map[string]*compile.FileSummary, len(r.units))
		for p, u := range r.units {
			if !u.fromCanonicalWKT || slices.Contains(r.entries, p) {
				trees[p] = u.tree
				summaries[p] = u.summary
			}
		}
		fresh, _ := compile.Compile(r.entries, compile.Options{
			Resolver:                r.snap.overlay,
			Descriptors:             r.snap.ws.descriptors,
			IncludeStandardImports:  r.snap.ws.includeStd,
			IncludeImports:          r.opts.IncludeImports,
			IncludeSourceInfo:       r.opts.IncludeSourceInfo,
			RetainSourceOptions:     r.opts.RetainSourceOptions,
			RequireSyntaxIdentifier: r.snap.ws.requireSyntax,
			AllowUnstable:           r.snap.ws.allowUnstable,
			StrictUnusedImports:     r.snap.ws.strictUnusedImports,
			Partial:                 r.opts.Partial,
			Trees:                   trees,
			Summaries:               summaries,
		})
		if fresh != nil {
			r.freshRaw = fresh
		} else {
			r.freshRaw = r.raw
		}
	})
	return r.freshRaw
}

func (r *CompileResult) effectiveRaw() *compile.Result {
	if r == nil || r.raw == nil {
		return nil
	}
	if !r.hasShiftedSCI {
		return r.raw
	}
	return r.refreshRaw()
}

func (r *CompileResult) effectiveTreeRaw() *compile.Result {
	if r == nil || r.raw == nil {
		return nil
	}
	if !r.hasShiftedTrees {
		return r.raw
	}
	return r.refreshRaw()
}

// DescriptorSet returns a fresh FileDescriptorSet honoring CompileOptions.
// compileInternal records every file included in DescriptorSet inside
// contentSensitiveFiles whenever IncludeSourceInfo is enabled, so r.raw is
// always synchronized without triggering a cold recompile on shifted imports.
func (r *CompileResult) DescriptorSet() *descriptorpb.FileDescriptorSet {
	if r == nil || r.raw == nil {
		return &descriptorpb.FileDescriptorSet{}
	}
	return r.raw.DescriptorSet()
}

// SourceProto returns a defensive copy of path's source-retention
// FileDescriptorProto in r, or nil if path is not in r.
func (r *CompileResult) SourceProto(path string) *descriptorpb.FileDescriptorProto {
	raw := r.effectiveRaw()
	if raw == nil {
		return nil
	}
	cf, ok := raw.FileByPath(path)
	if !ok {
		return nil
	}
	return cf.SourceProto()
}

// RuntimeProto returns a defensive copy of path's runtime-retention
// FileDescriptorProto in r, or nil if path is not in r.
func (r *CompileResult) RuntimeProto(path string) *descriptorpb.FileDescriptorProto {
	raw := r.effectiveRaw()
	if raw == nil {
		return nil
	}
	cf, ok := raw.FileByPath(path)
	if !ok {
		return nil
	}
	return cf.RuntimeProto()
}

// Set returns the isolated *descriptor.Set materialized by compilation,
// synchronized to the snapshot's current syntax trees.
func (r *CompileResult) Set() *descriptor.Set {
	raw := r.effectiveTreeRaw()
	if raw == nil {
		return nil
	}
	return raw.Set()
}

// FileDescriptor looks up path's *descriptor.File in r, synchronized to the
// snapshot's current syntax trees.
func (r *CompileResult) FileDescriptor(path string) (*descriptor.File, bool) {
	raw := r.effectiveTreeRaw()
	if raw == nil || raw.Set() == nil {
		return nil, false
	}
	return raw.Set().FileByPath(path)
}

// Tree returns the snapshot's current lossless *syntax.Tree for path.
func (r *CompileResult) Tree(path string) (*syntax.Tree, bool) {
	if r == nil {
		return nil, false
	}
	if u, ok := r.units[path]; ok {
		return u.tree, true
	}
	if r.raw != nil {
		if cf, ok := r.raw.FileByPath(path); ok && cf.Tree() != nil {
			return cf.Tree(), true
		}
	}
	return nil, false
}

// Summary returns the snapshot's current *compile.FileSummary for path.
func (r *CompileResult) Summary(path string) (*compile.FileSummary, bool) {
	if r == nil {
		return nil, false
	}
	if u, ok := r.units[path]; ok {
		return u.summary, true
	}
	if r.raw != nil {
		if cf, ok := r.raw.FileByPath(path); ok && cf.Summary() != nil {
			return cf.Summary(), true
		}
	}
	return nil, false
}

// Symbols returns the compilation-local *compile.SymbolTable synchronized to
// the snapshot's current syntax trees.
func (r *CompileResult) Symbols() *compile.SymbolTable {
	raw := r.effectiveTreeRaw()
	if raw == nil {
		return nil
	}
	return raw.Symbols()
}

// Diagnostics returns a defensive copy of all diagnostics in deterministic
// source order.
func (r *CompileResult) Diagnostics() []diag.Diagnostic {
	if r == nil || r.raw == nil {
		return nil
	}
	return r.raw.Diagnostics()
}

// HasErrors reports whether r contains any error-severity diagnostic.
func (r *CompileResult) HasErrors() bool {
	return r != nil && r.raw != nil && r.raw.HasErrors()
}

// Compile compiles entries and their reachable import closure against s,
// reusing content-addressed CSTs and serving unchanged downstream compilations
// from the trivia-insensitive FileSummary firewall cache whenever valid.
func (s *Snapshot) Compile(entries []string, opts CompileOptions) (*CompileResult, error) {
	if s == nil || s.ws == nil {
		return nil, fmt.Errorf("%w: nil snapshot", source.ErrNotFound)
	}
	raw, units, err := s.compileInternal(entries, opts)
	if err != nil {
		if raw != nil {
			return newCompileResult(s, entries, opts, raw, units), err
		}
		return nil, err
	}
	return newCompileResult(s, entries, opts, raw, units), nil
}

// Diagnostics compiles path and its reachable closure in resilient partial mode
// and returns all diagnostics belonging to path in deterministic source order.
func (s *Snapshot) Diagnostics(path string) ([]diag.Diagnostic, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	if !s.Exists(path) {
		return nil, fmt.Errorf("%w: %s", source.ErrNotFound, path)
	}
	res, _, err := s.compileInternal([]string{path}, CompileOptions{
		IncludeImports:      true,
		RetainSourceOptions: true,
		Partial:             true,
	})
	if err != nil {
		return nil, err
	}
	var out []diag.Diagnostic
	for _, d := range res.Diagnostics() {
		if d.File == path {
			out = append(out, d)
		}
	}
	return out, nil
}

// WorkspaceDiagnostics compiles all active editable workspace files in
// resilient partial mode and returns diagnostics grouped by canonical file path.
func (s *Snapshot) WorkspaceDiagnostics() (map[string][]diag.Diagnostic, error) {
	if s == nil || s.ws == nil {
		return nil, nil
	}
	out := make(map[string][]diag.Diagnostic, len(s.files))
	if len(s.files) == 0 {
		return out, nil
	}
	res, _, err := s.compileInternal(s.files, CompileOptions{
		IncludeImports:      true,
		RetainSourceOptions: true,
		Partial:             true,
	})
	if err != nil {
		return nil, err
	}
	for _, p := range s.files {
		out[p] = nil
	}
	for _, d := range res.Diagnostics() {
		out[d.File] = append(out[d.File], d)
	}
	return out, nil
}

func (s *Snapshot) compileInternal(
	entries []string,
	opts CompileOptions,
) (*compile.Result, map[string]*parsedUnit, error) {
	units := make(map[string]*parsedUnit, len(entries)*2)
	trees := make(map[string]*syntax.Tree, len(entries)*2)
	summaries := make(map[string]*compile.FileSummary, len(entries)*2)

	h := sha256.New()
	writeBool := func(v bool) {
		if v {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
	}
	writeStr := func(str string) {
		var lenBuf [4]byte
		binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(str)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(str))
	}

	writeBool(s.ws.includeStd)
	writeBool(s.ws.requireSyntax)
	writeBool(s.ws.allowUnstable)
	writeBool(s.ws.strictUnusedImports)
	writeBool(opts.IncludeImports)
	writeBool(opts.IncludeSourceInfo)
	writeBool(opts.RetainSourceOptions)
	writeBool(opts.Partial)

	var countBuf [4]byte
	binary.LittleEndian.PutUint32(countBuf[:], uint32(len(entries)))
	_, _ = h.Write(countBuf[:])
	for _, e := range entries {
		writeStr(e)
	}

	s.walkImportClosure(
		entries,
		func(parent importGraphNode, _ string, _ syntax.ImportModifier) bool {
			return parent.unit != nil || parent.prebuilt != nil
		},
		func(node importGraphNode) bool {
			p := node.path
			if err := source.ValidatePath(p); err != nil {
				_, _ = h.Write([]byte{0xEE})
				writeStr(p)
				return true
			}
			if node.unit != nil {
				u := node.unit
				units[p] = u
				if !u.fromCanonicalWKT || slices.Contains(entries, p) {
					trees[p] = u.tree
					summaries[p] = u.summary
				}
				_, _ = h.Write([]byte{0x01})
				writeStr(p)
				fp := u.summary.Fingerprint()
				_, _ = h.Write(fp[:])
				if u.exactKey {
					_, _ = h.Write([]byte{0x02})
					_, _ = h.Write(u.contentHash[:])
				} else {
					_, _ = h.Write([]byte{0x00})
				}
				return true
			}
			if node.prebuilt != nil {
				_, _ = h.Write([]byte{0x03})
				writeStr(p)
				return true
			}
			_, _ = h.Write([]byte{0xFF})
			writeStr(p)
			if node.err != nil {
				writeStr(node.err.Error())
			}
			return true
		},
	)

	var closureDigest [32]byte
	copy(closureDigest[:], h.Sum(nil))

	matchesContentSensitive := func(cand *linkedCacheEntry) bool {
		for fp, wantHash := range cand.contentSensitiveFiles {
			u, ok := units[fp]
			if !ok {
				var err error
				u, err = s.parsedUnit(fp)
				if err != nil {
					return false
				}
			}
			if u.contentHash != wantHash {
				return false
			}
		}
		return true
	}

	s.ws.linkMu.Lock()
	var bucketSnapshot []*linkedCacheEntry
	if elem, ok := s.ws.linkCache[closureDigest]; ok {
		s.ws.linkLRU.MoveToFront(elem)
		bucketSnapshot = elem.Value.(*linkLRUItem).bucket
	}
	s.ws.linkMu.Unlock()
	for _, cand := range bucketSnapshot {
		if matchesContentSensitive(cand) {
			s.ws.linkHits.Add(1)
			return cand.res, units, cand.err
		}
	}

	res, err := compile.Compile(entries, compile.Options{
		Resolver:                s.overlay,
		Descriptors:             s.ws.descriptors,
		IncludeStandardImports:  s.ws.includeStd,
		IncludeImports:          opts.IncludeImports,
		IncludeSourceInfo:       opts.IncludeSourceInfo,
		RetainSourceOptions:     opts.RetainSourceOptions,
		RequireSyntaxIdentifier: s.ws.requireSyntax,
		AllowUnstable:           s.ws.allowUnstable,
		StrictUnusedImports:     s.ws.strictUnusedImports,
		Partial:                 opts.Partial,
		Trees:                   trees,
		Summaries:               summaries,
	})

	sensitive := make(map[string][32]byte)
	recordSensitive := func(fp string) {
		if fp == "" {
			return
		}
		if u, ok := units[fp]; ok {
			sensitive[fp] = u.contentHash
		} else if u2, uErr := s.parsedUnit(fp); uErr == nil {
			sensitive[fp] = u2.contentHash
		}
	}

	if res != nil {
		for _, d := range res.Diagnostics() {
			recordSensitive(d.File)
			for _, lbl := range d.Labels {
				recordSensitive(lbl.File)
			}
		}
		if opts.IncludeSourceInfo {
			if opts.IncludeImports {
				for _, cf := range res.Files() {
					recordSensitive(cf.Path())
				}
			} else {
				for _, cf := range res.DirectFiles() {
					recordSensitive(cf.Path())
				}
			}
		}
	}
	var compErr *compile.Error
	if errors.As(err, &compErr) {
		for _, d := range compErr.Diagnostics() {
			recordSensitive(d.File)
			for _, lbl := range d.Labels {
				recordSensitive(lbl.File)
			}
		}
	}

	entry := &linkedCacheEntry{
		res:                   res,
		err:                   err,
		contentSensitiveFiles: sensitive,
	}

	s.ws.linkMu.Lock()
	if elem, ok := s.ws.linkCache[closureDigest]; ok {
		s.ws.linkLRU.MoveToFront(elem)
		item := elem.Value.(*linkLRUItem)
		curBucket := item.bucket
		// Cap bucket size to 8 recent content-shifted variants per structural digest.
		if len(curBucket) >= 8 {
			curBucket = slices.Clone(curBucket[len(curBucket)-7:])
		}
		item.bucket = append(curBucket, entry)
	} else {
		if s.ws.linkLRU.Len() >= s.ws.maxLinkEntries {
			if tail := s.ws.linkLRU.Back(); tail != nil {
				evicted := s.ws.linkLRU.Remove(tail).(*linkLRUItem)
				delete(s.ws.linkCache, evicted.digest)
			}
		}
		s.ws.linkCache[closureDigest] = s.ws.linkLRU.PushFront(&linkLRUItem{
			digest: closureDigest,
			bucket: []*linkedCacheEntry{entry},
		})
	}
	s.ws.linkMu.Unlock()
	s.ws.linkMisses.Add(1)

	return res, units, err
}

func normalizePathSet(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if err := source.ValidatePath(p); err != nil {
			return nil, err
		}
		if _, dup := seen[p]; !dup {
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out, nil
}

func insertSortedUnique(sorted []string, item string) []string {
	idx, found := slices.BinarySearch(sorted, item)
	if found {
		return sorted
	}
	out := make([]string, 0, len(sorted)+1)
	out = append(out, sorted[:idx]...)
	out = append(out, item)
	out = append(out, sorted[idx:]...)
	return out
}

func removeSorted(sorted []string, item string) []string {
	idx, found := slices.BinarySearch(sorted, item)
	if !found {
		return sorted
	}
	out := make([]string, 0, len(sorted)-1)
	out = append(out, sorted[:idx]...)
	out = append(out, sorted[idx+1:]...)
	return out
}
