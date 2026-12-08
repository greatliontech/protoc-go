package workspace

import (
	"cmp"
	"slices"
	"strings"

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
)

// TargetKind classifies the syntactic and semantic entity under a byte offset.
type TargetKind uint8

const (
	TargetNone TargetKind = iota
	TargetImport
	TargetPackage
	TargetSymbolDecl
	TargetSymbolRef
)

// String returns a short identifier for k.
func (k TargetKind) String() string {
	switch k {
	case TargetImport:
		return "import"
	case TargetPackage:
		return "package"
	case TargetSymbolDecl:
		return "symbol_decl"
	case TargetSymbolRef:
		return "symbol_ref"
	default:
		return "none"
	}
}

// Location identifies a declaration or reference span inside a virtual .proto file.
type Location struct {
	File     string
	Span     span.Span
	NameSpan span.Span
}

// UnusedImport identifies an unreferenced import declaration in a single .proto
// file. Span and PathSpan are byte offsets within the queried file.
type UnusedImport struct {
	ImportPath string
	Span       span.Span
	PathSpan   span.Span
}

// SymbolInfo describes a resolved Protocol Buffers declaration in a Snapshot.
type SymbolInfo struct {
	FullName   protoreflect.FullName
	Name       string
	Parent     protoreflect.FullName
	EnumParent protoreflect.FullName
	Kind       compile.SymbolKind
	File       string
	Span       span.Span
	NameSpan   span.Span
	IsWKT      bool
	IsReadOnly bool
}

// CursorTarget describes the token, enclosing scope, and resolved semantic
// target at a byte offset in a .proto file.
type CursorTarget struct {
	File           string
	Offset         int
	TokenSpan      span.Span
	RefSpan        span.Span // full qualified reference or identifier span for rename/highlight
	TokenText      string
	Kind           TargetKind
	ImportPath     string
	PackageName    protoreflect.FullName
	EnclosingScope protoreflect.FullName
	Symbol         *SymbolInfo
}

type cstDeclEntry struct {
	fullName   protoreflect.FullName
	name       string
	parent     protoreflect.FullName
	enumParent protoreflect.FullName
	kind       compile.SymbolKind
	span       span.Span
	nameSpan   span.Span
	node       cst.Node
	deprecated bool
}

type refSegment struct {
	text string
	span span.Span
}

type fileRefOccurrence struct {
	targetFullName protoreflect.FullName
	targetKind     compile.SymbolKind
	definingPkg    protoreflect.FullName
	lexicalPkg     protoreflect.FullName // package of lexical resolution anchor (file pkg or enclosing aggregate msg pkg)
	refSpan        span.Span
	identSpan      span.Span // terminal identifier span
	segs           []refSegment
	hasLeadingDot  bool
	isBracketed    bool
	isLexicalRef   bool // true for TypeRef and (ext)/[ext]/[ExtMsg] C++-scoped references
}

func (r fileRefOccurrence) packageSegmentCount() int {
	if r.definingPkg == "" || len(r.segs) == 0 {
		return 0
	}
	totalComps := fullNameComponentCount(r.targetFullName)
	pkgComps := fullNameComponentCount(r.definingPkg)
	declComps := totalComps - pkgComps
	if declComps < 1 || len(r.segs) <= declComps {
		return 0
	}
	return len(r.segs) - declComps
}

// Locate resolves the token, enclosing scope, and semantic symbol or import
// target at byte offset in path. It operates over both valid and syntactically
// incomplete buffers.
func (s *Snapshot) Locate(path string, offset int) (*CursorTarget, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	if offset < 0 {
		offset = 0
	}
	if offset > len(u.src) {
		offset = len(u.src)
	}

	target := &CursorTarget{
		File:           path,
		Offset:         offset,
		Kind:           TargetNone,
		EnclosingScope: enclosingScopeAtOffset(u.tree, offset),
	}

	tok, hasTok := cursorTokenAt(u.tree.Root(), offset)
	if !hasTok || tok.Kind() == token.KindEOF {
		return target, nil
	}
	target.TokenSpan = tok.Span()
	target.RefSpan = tok.Span()
	target.TokenText = tok.Text()

	// 1. Check `import "..."` string literal.
	for anc := range tokAncestorChain(tok) {
		if anc.Kind() == cst.KindImportDecl {
			impView, _ := syntax.CastImportDecl(anc)
			if pathNode, ok := impView.Path(); ok && containsSpan(pathNode.Node().Span(), tok.Span()) {
				if unq, uOK := impView.UnquotedPath(); uOK {
					target.Kind = TargetImport
					target.ImportPath = unq
					target.RefSpan = pathNode.Node().Span()
					return target, nil
				}
			}
			break
		}
		if anc.Kind() == cst.KindPackageDecl {
			pkgView, _ := syntax.CastPackageDecl(anc)
			if qName, ok := pkgView.Name(); ok && containsSpan(qName.Node().Span(), tok.Span()) {
				target.Kind = TargetPackage
				target.PackageName = protoreflect.FullName(qName.Text())
				target.RefSpan = qName.Node().Span()
				return target, nil
			}
			break
		}
	}

	// 2. Compile closure in resilient partial mode to obtain the SymbolTable and descriptors.
	compRes, _, _ := s.compileFilePartial(path)

	// 3. Check if tok is the declaration name token of a CST declaration in path.
	decls := u.declarations()
	for i := range decls {
		d := &decls[i]
		if d.nameSpan == tok.Span() {
			target.Kind = TargetSymbolDecl
			target.RefSpan = d.nameSpan
			target.Symbol = s.buildSymbolInfo(d.fullName, d.name, d.parent, d.enumParent, d.kind, path, d.span, d.nameSpan)
			return target, nil
		}
	}

	// 4. Otherwise check all resolved symbol/package references in path!
	refs := s.collectFileReferences(path, u.tree, compRes)
	for i := range refs {
		r := &refs[i]
		if !containsSpan(r.refSpan, tok.Span()) {
			continue
		}
		segIdx := matchSegmentAtOffset(r.segs, offset)
		if segIdx < 0 {
			continue
		}
		seg := r.segs[segIdx]
		if segIdx == len(r.segs)-1 {
			if info := s.lookupSymbolInfo(r.targetFullName, r.targetKind, compRes); info != nil {
				target.Kind = TargetSymbolRef
				target.TokenSpan = seg.span
				target.TokenText = seg.text
				target.RefSpan = r.refSpan
				target.Symbol = info
				return target, nil
			}
			continue
		}
		pkgSegs := r.packageSegmentCount()
		if segIdx < pkgSegs {
			target.Kind = TargetPackage
			target.PackageName = r.definingPkg
			target.TokenSpan = seg.span
			target.TokenText = seg.text
			target.RefSpan = span.Span{
				Start: r.segs[0].span.Start,
				End:   r.segs[pkgSegs-1].span.End,
			}
			return target, nil
		}
		prefixFull := stripTrailingComponents(r.targetFullName, len(r.segs)-1-segIdx)
		if info := s.lookupSymbolInfo(prefixFull, compile.SymbolMessage, compRes); info != nil {
			target.Kind = TargetSymbolRef
			target.TokenSpan = seg.span
			target.TokenText = seg.text
			target.RefSpan = seg.span
			target.Symbol = info
			return target, nil
		}
	}

	return target, nil
}

// Definition returns the declaration Location(s) for the import, package, or
// symbol under byte offset in path.
func (s *Snapshot) Definition(path string, offset int) ([]Location, error) {
	loc, err := s.Locate(path, offset)
	if err != nil {
		return nil, err
	}
	switch loc.Kind {
	case TargetImport:
		if !s.Exists(loc.ImportPath) {
			return nil, nil
		}
		t, tErr := s.Tree(loc.ImportPath)
		if tErr != nil {
			return nil, nil
		}
		hdrSpan := fileHeaderSpan(t)
		return []Location{{
			File:     loc.ImportPath,
			Span:     hdrSpan,
			NameSpan: hdrSpan,
		}}, nil

	case TargetPackage:
		var out []Location
		for _, fp := range s.visibleSlice() {
			t, tErr := s.Tree(fp)
			if tErr != nil {
				continue
			}
			for pkgDecl := range t.View().Packages() {
				if q, ok := pkgDecl.Name(); ok && protoreflect.FullName(q.Text()) == loc.PackageName {
					out = append(out, Location{
						File:     fp,
						Span:     pkgDecl.Node().Span(),
						NameSpan: q.Node().Span(),
					})
				}
			}
		}
		sortLocations(out)
		return out, nil

	case TargetSymbolDecl, TargetSymbolRef:
		if loc.Symbol == nil || loc.Symbol.File == "" || !s.Exists(loc.Symbol.File) {
			return nil, nil
		}
		return []Location{{
			File:     loc.Symbol.File,
			Span:     loc.Symbol.Span,
			NameSpan: loc.Symbol.NameSpan,
		}}, nil

	default:
		return nil, nil
	}
}

// References finds all Locations referencing the symbol, package, or imported
// file at byte offset across the Snapshot's visible workspace files, read-only
// dependencies, and canonical well-known types.
func (s *Snapshot) References(path string, offset int, includeDeclaration bool) ([]Location, error) {
	loc, err := s.Locate(path, offset)
	if err != nil {
		return nil, err
	}
	switch loc.Kind {
	case TargetImport:
		return s.referencesToFile(loc.ImportPath, includeDeclaration), nil
	case TargetPackage:
		return s.referencesToPackage(loc.PackageName, includeDeclaration, path), nil
	case TargetSymbolDecl, TargetSymbolRef:
		if loc.Symbol == nil {
			return nil, nil
		}
		includeWKTs := loc.Symbol.IsWKT || (s.ws != nil && s.ws.includeStd && wkt.Contains(path))
		return s.referencesToSymbolInfo(loc.Symbol, includeDeclaration, includeWKTs, path), nil
	default:
		return nil, nil
	}
}

// ReferencesToFile finds all import Locations referencing importPath across the
// Snapshot's visible files (plus importPath's header span when includeDeclaration
// is true).
func (s *Snapshot) ReferencesToFile(importPath string, includeDeclaration bool) ([]Location, error) {
	if err := source.ValidatePath(importPath); err != nil {
		return nil, err
	}
	if s == nil || s.ws == nil {
		return nil, nil
	}
	return s.referencesToFile(importPath, includeDeclaration), nil
}

// ReferencesToPackage finds all Locations referencing pkg across the Snapshot's
// visible files (plus `package` declarations when includeDeclaration is true).
func (s *Snapshot) ReferencesToPackage(pkg protoreflect.FullName, includeDeclaration bool) ([]Location, error) {
	if s == nil || s.ws == nil || pkg == "" {
		return nil, nil
	}
	return s.referencesToPackage(pkg, includeDeclaration), nil
}

// ReferencesToSymbol finds all Locations referencing fullName across the
// Snapshot's visible files (plus its declaration when includeDeclaration is true).
func (s *Snapshot) ReferencesToSymbol(fullName protoreflect.FullName, includeDeclaration bool) ([]Location, error) {
	if s == nil || s.ws == nil || fullName == "" {
		return nil, nil
	}
	sym := s.resolveSymbolByFullName(fullName)
	if sym != nil {
		return s.referencesToSymbolInfo(sym, includeDeclaration, sym.IsWKT), nil
	}
	includeWKTs := isGoogleProtobufPkg(fullName.Parent())
	fake := &SymbolInfo{FullName: fullName, Name: string(fullName.Name()), Parent: fullName.Parent(), IsWKT: includeWKTs}
	return s.referencesToSymbolInfo(fake, false, includeWKTs), nil
}

func (s *Snapshot) resolveSymbolByFullName(fullName protoreflect.FullName) *SymbolInfo {
	if s == nil || s.ws == nil || fullName == "" {
		return nil
	}
	includeWKTs := isGoogleProtobufPkg(fullName.Parent()) || isGoogleProtobufPkg(fullName)
	allRes := s.compileAllVisiblePartial(includeWKTs)
	if info := s.lookupSymbolInfo(fullName, 0, allRes); info != nil {
		return info
	}
	if fd, ok := s.findFallbackExtensionByName(fullName); ok && fd.ParentFile() != nil {
		depFile := fd.ParentFile().Path()
		var declSpan, nameSpan span.Span
		if curDecl, curName, cOK := s.currentDeclSpans(depFile, fullName); cOK {
			declSpan, nameSpan = curDecl, curName
		}
		return s.buildSymbolInfo(fullName, string(fd.Name()), fullName.Parent(), "", compile.SymbolExtension, depFile, declSpan, nameSpan)
	}
	for _, fp := range s.scanFilesForTarget(allRes, includeWKTs) {
		decls, _, err := s.fileDeclarations(fp)
		if err != nil {
			continue
		}
		for _, d := range decls {
			if d.fullName == fullName {
				return s.buildSymbolInfo(d.fullName, d.name, d.parent, d.enumParent, d.kind, fp, d.span, d.nameSpan)
			}
		}
	}
	return nil
}

func (s *Snapshot) referencesToFile(importPath string, includeDeclaration bool) []Location {
	var out []Location
	if includeDeclaration && s.Exists(importPath) {
		if t, tErr := s.Tree(importPath); tErr == nil {
			hs := fileHeaderSpan(t)
			out = append(out, Location{File: importPath, Span: hs, NameSpan: hs})
		}
	}
	for _, fp := range s.visibleSlice() {
		t, tErr := s.Tree(fp)
		if tErr != nil {
			continue
		}
		for impDecl := range t.View().Imports() {
			if unq, ok := impDecl.UnquotedPath(); ok && unq == importPath {
				pSpan := impDecl.Node().Span()
				if pn, pOK := impDecl.Path(); pOK {
					pSpan = pn.Node().Span()
				}
				out = append(out, Location{
					File:     fp,
					Span:     impDecl.Node().Span(),
					NameSpan: pSpan,
				})
			}
		}
	}
	sortLocations(out)
	return dedupLocations(out)
}

func (s *Snapshot) referencesToPackage(pkg protoreflect.FullName, includeDeclaration bool, extraPaths ...string) []Location {
	var out []Location
	includeWKTs := isGoogleProtobufPkg(pkg)
	allRes := s.compileAllVisiblePartial(includeWKTs, extraPaths...)
	for _, fp := range s.scanFilesForTarget(allRes, includeWKTs) {
		t, tErr := s.Tree(fp)
		if tErr != nil {
			continue
		}
		if includeDeclaration {
			for pkgDecl := range t.View().Packages() {
				if q, ok := pkgDecl.Name(); ok && protoreflect.FullName(q.Text()) == pkg {
					out = append(out, Location{
						File:     fp,
						Span:     pkgDecl.Node().Span(),
						NameSpan: q.Node().Span(),
					})
				}
			}
		}
		for _, ref := range s.collectFileReferences(fp, t, allRes) {
			if pkgSp, ok := matchPackagePrefixSpan(ref, pkg); ok {
				out = append(out, Location{
					File:     fp,
					Span:     ref.refSpan,
					NameSpan: pkgSp,
				})
			}
		}
	}
	sortLocations(out)
	return dedupLocations(out)
}

func (s *Snapshot) referencesToSymbolInfo(sym *SymbolInfo, includeDeclaration bool, includeWKTs bool, extraPaths ...string) []Location {
	wantFull := sym.FullName
	msgFull, fldFull, isGroup := s.resolveGroupDualNames(sym)
	var out []Location
	if includeDeclaration && sym.File != "" && s.Exists(sym.File) {
		out = append(out, Location{
			File:     sym.File,
			Span:     sym.Span,
			NameSpan: sym.NameSpan,
		})
	}

	allRes := s.compileAllVisiblePartial(includeWKTs, extraPaths...)
	for _, fp := range s.scanFilesForTarget(allRes, includeWKTs) {
		t, tErr := s.Tree(fp)
		if tErr != nil {
			continue
		}
		for _, ref := range s.collectFileReferences(fp, t, allRes) {
			if isGroup {
				if ref.targetFullName == msgFull || ref.targetFullName == fldFull {
					out = append(out, Location{
						File:     fp,
						Span:     ref.refSpan,
						NameSpan: ref.identSpan,
					})
				} else if subSp, ok := matchParentMessagePrefixSpan(ref, msgFull); ok {
					out = append(out, Location{
						File:     fp,
						Span:     ref.refSpan,
						NameSpan: subSp,
					})
				}
				continue
			}
			if ref.targetFullName == wantFull {
				out = append(out, Location{
					File:     fp,
					Span:     ref.refSpan,
					NameSpan: ref.identSpan,
				})
			} else if subSp, ok := matchParentMessagePrefixSpan(ref, wantFull); ok {
				out = append(out, Location{
					File:     fp,
					Span:     ref.refSpan,
					NameSpan: subSp,
				})
			}
		}
	}
	sortLocations(out)
	return dedupLocations(out)
}

// UnusedImports returns the unreferenced import declarations in path (excluding
// `import public` declarations and imports of files that themselves declare
// `import public`). Span and PathSpan are byte offsets in path. If path or its
// reachable import closure contains compilation errors (ignoring unused-import
// diagnostics under StrictUnusedImports), UnusedImports returns (nil, nil) so
// incomplete buffers never trigger false-positive removals.
func (s *Snapshot) UnusedImports(path string) ([]UnusedImport, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	compRes, _, err := s.compileInternal([]string{path}, CompileOptions{
		IncludeImports:      true,
		RetainSourceOptions: true,
		Partial:             true,
	})
	if err != nil || compRes == nil || compRes.Symbols() == nil {
		return nil, nil
	}
	for _, d := range compRes.Diagnostics() {
		if d.Severity == diag.SeverityError && d.Code != compile.CodeImportUnused {
			return nil, nil
		}
	}
	syms := compRes.Symbols()
	var out []UnusedImport
	for impDecl := range u.tree.View().Imports() {
		if impDecl.Modifier() == syntax.ImportPublic {
			continue
		}
		depPath, ok := impDecl.UnquotedPath()
		if !ok || depPath == "" {
			continue
		}
		if !s.Exists(depPath) {
			if _, ok := s.prebuiltDescriptor(depPath); !ok {
				continue
			}
		}
		if s.fileDeclaresPublicImport(depPath, compRes) {
			continue
		}
		if !syms.IsFileUsed(path, depPath) {
			pathSpan := impDecl.Node().Span()
			if pn, pOK := impDecl.Path(); pOK {
				pathSpan = pn.Node().Span()
			}
			out = append(out, UnusedImport{
				ImportPath: depPath,
				Span:       impDecl.Node().Span(),
				PathSpan:   pathSpan,
			})
		}
	}
	return out, nil
}

func (s *Snapshot) fileDeclaresPublicImport(depPath string, compRes *compile.Result) bool {
	if t, err := s.Tree(depPath); err == nil && t != nil {
		for imp := range t.View().Imports() {
			if imp.Modifier() == syntax.ImportPublic {
				return true
			}
		}
		return false
	}
	if df, ok := s.prebuiltDescriptor(depPath); ok {
		imps := df.Imports()
		for i := range imps.Len() {
			if imps.Get(i).IsPublic {
				return true
			}
		}
		return false
	}
	if compRes != nil && compRes.Set() != nil {
		if fd, err := compRes.Set().FindFileByPath(depPath); err == nil && fd != nil {
			imps := fd.Imports()
			for i := range imps.Len() {
				if imps.Get(i).IsPublic {
					return true
				}
			}
		}
	}
	return false
}

func (s *Snapshot) compileFilePartial(path string) (*compile.Result, map[string]*parsedUnit, error) {
	// Compile active workspace files together with path when path is in workspace,
	// or path alone when path is a standalone WKT/read-only file, so cross-file
	// symbols in the same workspace are available.
	if !s.IsReadOnly(path) && len(s.files) > 0 {
		entries := insertSortedUnique(s.files, path)
		if len(entries) == len(s.files) {
			s.partialOnce.Do(func() {
				s.partialRes, _, s.partialErr = s.compileInternal(s.files, CompileOptions{
					IncludeImports:      true,
					RetainSourceOptions: true,
					Partial:             true,
				})
			})
			return s.partialRes, nil, s.partialErr
		}
		return s.compileInternal(entries, CompileOptions{
			IncludeImports:      true,
			RetainSourceOptions: true,
			Partial:             true,
		})
	}
	return s.compileInternal([]string{path}, CompileOptions{
		IncludeImports:      true,
		RetainSourceOptions: true,
		Partial:             true,
	})
}

func isGoogleProtobufPkg(pkg protoreflect.FullName) bool {
	return pkg == "google" || pkg == "google.protobuf" || strings.HasPrefix(string(pkg), "google.protobuf.")
}

func (s *Snapshot) scanFilesForTarget(compRes *compile.Result, includeWKTs bool) []string {
	if s == nil || s.ws == nil {
		return nil
	}
	if includeWKTs || !s.ws.includeStd {
		return s.allScanFiles(compRes)
	}
	visible := s.visibleNonWKTSlice()
	if compRes == nil {
		return visible
	}
	for _, cf := range compRes.Files() {
		p := cf.Path()
		if !s.isUnshadowedCanonicalWKT(p) {
			visible = insertSortedUnique(visible, p)
		}
	}
	return visible
}

func (s *Snapshot) compileAllVisiblePartial(includeWKTs bool, extraPaths ...string) *compile.Result {
	var base []string
	if includeWKTs {
		base = s.visibleSlice()
	} else {
		base = s.visibleNonWKTSlice()
	}
	entries := base
	for _, ep := range extraPaths {
		if ep == "" {
			continue
		}
		if _, found := slices.BinarySearch(entries, ep); found {
			continue
		}
		if !s.Exists(ep) {
			if _, ok := s.prebuiltDescriptor(ep); !ok {
				continue
			}
		}
		if s.ws.includeStd && !includeWKTs && s.isUnshadowedCanonicalWKT(ep) {
			continue
		}
		entries = insertSortedUnique(entries, ep)
	}
	if len(entries) == 0 && s.ws.includeStd {
		entries = wkt.Paths()
	}
	if len(entries) == 0 {
		return nil
	}
	if len(entries) == len(base) {
		if !includeWKTs {
			if len(entries) == len(s.files) && len(s.files) > 0 && slices.Equal(entries, s.files) {
				s.partialOnce.Do(func() {
					s.partialRes, _, s.partialErr = s.compileInternal(s.files, CompileOptions{
						IncludeImports:      true,
						RetainSourceOptions: true,
						Partial:             true,
					})
				})
				return s.partialRes
			}
			s.visNoWKTOnce.Do(func() {
				s.visNoWKTRes, _, _ = s.compileInternal(entries, CompileOptions{
					IncludeImports:      true,
					RetainSourceOptions: true,
					Partial:             true,
				})
			})
			return s.visNoWKTRes
		}
		s.visWithWKTOnce.Do(func() {
			s.visWithWKTRes, _, _ = s.compileInternal(entries, CompileOptions{
				IncludeImports:      true,
				RetainSourceOptions: true,
				Partial:             true,
			})
		})
		return s.visWithWKTRes
	}
	res, _, _ := s.compileInternal(entries, CompileOptions{
		IncludeImports:      true,
		RetainSourceOptions: true,
		Partial:             true,
	})
	return res
}

func (s *Snapshot) resolveGroupDualNames(sym *SymbolInfo) (msgFull, fldFull protoreflect.FullName, isGroup bool) {
	if sym == nil || sym.File == "" {
		return "", "", false
	}
	tree, err := s.Tree(sym.File)
	if err != nil {
		if d, ok := s.findFallbackDescriptorByName(sym.FullName); ok && d != nil {
			if fd, isFld := d.(protoreflect.FieldDescriptor); isFld && isProto2GroupField(fd) {
				return fd.Message().FullName(), fd.FullName(), true
			}
			if md, isMsg := d.(protoreflect.MessageDescriptor); isMsg {
				if grpFld, found := findParentGroupField(md); found {
					return md.FullName(), grpFld, true
				}
			}
		}
		return "", "", false
	}
	tok, ok := tree.Root().TokenAtOffset(sym.NameSpan.Start)
	if !ok || tok.Span() != sym.NameSpan {
		return "", "", false
	}
	p, pOK := tok.Parent()
	if !pOK || p.Kind() != cst.KindGroupDecl {
		return "", "", false
	}
	capName := tok.Text()
	if capName == "" {
		return "", "", false
	}
	return joinScope(sym.Parent, capName), joinScope(sym.Parent, strings.ToLower(capName)), true
}

func isProto2GroupField(fd protoreflect.FieldDescriptor) bool {
	return fd != nil &&
		fd.Kind() == protoreflect.GroupKind &&
		fd.Message() != nil &&
		fd.ParentFile() != nil &&
		fd.ParentFile().Syntax() == protoreflect.Proto2 &&
		fd.Message().ParentFile() == fd.ParentFile() &&
		fd.Message().Parent() == fd.Parent() &&
		string(fd.Name()) == strings.ToLower(string(fd.Message().Name()))
}

func findParentGroupField(md protoreflect.MessageDescriptor) (protoreflect.FullName, bool) {
	if md == nil || md.ParentFile() == nil || md.ParentFile().Syntax() != protoreflect.Proto2 {
		return "", false
	}
	checkList := func(flds interface {
		Len() int
		Get(int) protoreflect.FieldDescriptor
	}) (protoreflect.FullName, bool) {
		for i := range flds.Len() {
			fd := flds.Get(i)
			if isProto2GroupField(fd) && fd.Message().FullName() == md.FullName() {
				return fd.FullName(), true
			}
		}
		return "", false
	}
	switch p := md.Parent().(type) {
	case protoreflect.MessageDescriptor:
		if fn, ok := checkList(p.Fields()); ok {
			return fn, true
		}
		if fn, ok := checkList(p.Extensions()); ok {
			return fn, true
		}
	case protoreflect.FileDescriptor:
		if fn, ok := checkList(p.Extensions()); ok {
			return fn, true
		}
	}
	return "", false
}

func (s *Snapshot) buildSymbolInfo(
	fullName protoreflect.FullName,
	name string,
	parent protoreflect.FullName,
	enumParent protoreflect.FullName,
	kind compile.SymbolKind,
	file string,
	declSpan span.Span,
	nameSpan span.Span,
) *SymbolInfo {
	return &SymbolInfo{
		FullName:   fullName,
		Name:       name,
		Parent:     parent,
		EnumParent: enumParent,
		Kind:       kind,
		File:       file,
		Span:       declSpan,
		NameSpan:   nameSpan,
		IsWKT:      s.ws != nil && s.ws.includeStd && wkt.Contains(file),
		IsReadOnly: s.IsReadOnly(file),
	}
}

func (s *Snapshot) lookupSymbolInfo(
	fullName protoreflect.FullName,
	fallbackKind compile.SymbolKind,
	compRes *compile.Result,
) *SymbolInfo {
	if fullName == "" {
		return nil
	}
	if compRes != nil && compRes.Symbols() != nil {
		if sym, ok := compRes.Symbols().LookupByFullName(fullName); ok && !sym.Kind.IsPackage() {
			declSpan, nameSpan := sym.Span, sym.NameSpan
			if curDecl, curName, ok := s.currentDeclSpans(sym.File, sym.FullName); ok {
				declSpan, nameSpan = curDecl, curName
			}
			return s.buildSymbolInfo(sym.FullName, sym.Name, sym.Parent, sym.EnumParent, sym.Kind, sym.File, declSpan, nameSpan)
		}
	}
	// Fallback: search active (non-shadowed) pre-materialized Descriptors and WKT
	// DescriptorSet (e.g. descriptor.proto built-in options or prebuilt .binpb types
	// on broken buffers).
	if desc, ok := s.findFallbackDescriptorByName(fullName); ok {
		depFile := desc.ParentFile().Path()
		kind := descriptorToSymbolKind(desc, fallbackKind)
		var enumParent protoreflect.FullName
		parent := fullName.Parent()
		if ev, ok := desc.(protoreflect.EnumValueDescriptor); ok {
			enumParent = ev.Parent().FullName()
		}
		var declSpan, nameSpan span.Span
		if curDecl, curName, ok := s.currentDeclSpans(depFile, fullName); ok {
			declSpan, nameSpan = curDecl, curName
		}
		return s.buildSymbolInfo(fullName, string(desc.Name()), parent, enumParent, kind, depFile, declSpan, nameSpan)
	}
	return nil
}

func (s *Snapshot) findFallbackDescriptorByName(fullName protoreflect.FullName) (protoreflect.Descriptor, bool) {
	if s == nil || s.ws == nil {
		return nil, false
	}
	if s.ws.descriptors != nil {
		if d, err := s.ws.descriptors.FindDescriptorByName(fullName); err == nil && d != nil && d.ParentFile() != nil {
			if _, ok := s.prebuiltDescriptor(d.ParentFile().Path()); ok {
				return d, true
			}
		}
	}
	if s.ws.includeStd {
		if d, err := wkt.DescriptorSet().FindDescriptorByName(fullName); err == nil && d != nil && d.ParentFile() != nil {
			if s.isUnshadowedCanonicalWKT(d.ParentFile().Path()) {
				return d, true
			}
		}
	}
	return nil, false
}

func (s *Snapshot) findFallbackExtensionByName(fullName protoreflect.FullName) (protoreflect.FieldDescriptor, bool) {
	if s == nil || s.ws == nil {
		return nil, false
	}
	if s.ws.descriptors != nil {
		if xt, err := s.ws.descriptors.Types().FindExtensionByName(fullName); err == nil && xt != nil {
			fd := xt.TypeDescriptor()
			if fd != nil && fd.ParentFile() != nil {
				if _, ok := s.prebuiltDescriptor(fd.ParentFile().Path()); ok {
					return fd, true
				}
			}
		}
	}
	if s.ws.includeStd {
		if xt, err := wkt.DescriptorSet().Types().FindExtensionByName(fullName); err == nil && xt != nil {
			fd := xt.TypeDescriptor()
			if fd != nil && fd.ParentFile() != nil && s.isUnshadowedCanonicalWKT(fd.ParentFile().Path()) {
				return fd, true
			}
		}
	}
	return nil, false
}

func (s *Snapshot) currentDeclSpans(file string, fullName protoreflect.FullName) (span.Span, span.Span, bool) {
	u, err := s.parsedUnit(file)
	if err != nil || u == nil {
		return span.Span{}, span.Span{}, false
	}
	decls, indices := u.declarationIndices(fullName)
	if len(indices) == 0 {
		return span.Span{}, span.Span{}, false
	}
	d := decls[indices[0]]
	return d.span, d.nameSpan, true
}

func descriptorToSymbolKind(d protoreflect.Descriptor, fallback compile.SymbolKind) compile.SymbolKind {
	switch x := d.(type) {
	case protoreflect.MessageDescriptor:
		return compile.SymbolMessage
	case protoreflect.EnumDescriptor:
		return compile.SymbolEnum
	case protoreflect.EnumValueDescriptor:
		return compile.SymbolEnumValue
	case protoreflect.ServiceDescriptor:
		return compile.SymbolService
	case protoreflect.MethodDescriptor:
		return compile.SymbolMethod
	case protoreflect.OneofDescriptor:
		return compile.SymbolOneof
	case protoreflect.FieldDescriptor:
		if x.IsExtension() {
			return compile.SymbolExtension
		}
		return compile.SymbolField
	default:
		return fallback
	}
}

func cursorTokenAt(root cst.Node, offset int) (cst.Token, bool) {
	tok, ok := root.TokenAtOffset(offset)
	if !ok {
		return cst.Token{}, false
	}
	sp := tok.Span()
	if tok.Kind() != token.KindEOF && offset >= sp.Start && offset < sp.End {
		if isWordOrStringToken(tok) || offset == 0 {
			return tok, true
		}
		// If offset sits at the very start of a punctuation token (e.g. `;`, `,`,
		// `.`, `(`, `)`, `[`, `]`, `{`, `}`, `=`, `:`, `>`) right after an
		// identifier or string literal, prefer the preceding word/string token!
		if offset == sp.Start {
			if prev, pOK := root.TokenAtOffset(offset - 1); pOK && prev.Span().End == offset && isWordOrStringToken(prev) {
				return prev, true
			}
		}
		return tok, true
	}
	// Cursor is in leading/trailing trivia or at EOF: only attach if offset sits
	// immediately at the right boundary of a non-EOF token (never inside comments,
	// blank lines, or indentation).
	if offset > 0 {
		if prev, pOK := root.TokenAtOffset(offset - 1); pOK && prev.Span().End == offset && prev.Kind() != token.KindEOF {
			return prev, true
		}
	}
	return cst.Token{}, false
}

func isWordOrStringToken(tok cst.Token) bool {
	switch tok.Kind() {
	case token.KindIdent, token.KindURLChars, token.KindString, token.KindInt, token.KindFloat:
		return true
	default:
		return false
	}
}

func tokAncestorChain(tok cst.Token) func(yield func(cst.Node) bool) {
	return func(yield func(cst.Node) bool) {
		p, ok := tok.Parent()
		if !ok {
			return
		}
		if !yield(p) {
			return
		}
		for anc := range p.Ancestors() {
			if !yield(anc) {
				return
			}
		}
	}
}

func containsSpan(outer, inner span.Span) bool {
	return inner.Start >= outer.Start && inner.End <= outer.End
}

func filePackage(tree *syntax.Tree) protoreflect.FullName {
	if tree == nil {
		return ""
	}
	for pkg := range tree.View().Packages() {
		if q, ok := pkg.Name(); ok {
			return protoreflect.FullName(q.Text())
		}
	}
	return ""
}

func joinScope(parent protoreflect.FullName, name string) protoreflect.FullName {
	if name == "" {
		return parent
	}
	if parent == "" {
		return protoreflect.FullName(name)
	}
	return parent.Append(protoreflect.Name(name))
}

func enclosingScopeAtOffset(tree *syntax.Tree, offset int) protoreflect.FullName {
	pkg := filePackage(tree)
	if tree == nil {
		return pkg
	}
	root := tree.Root()

	var walkChildren func(parent cst.Node, scope protoreflect.FullName, limitEnd int) (protoreflect.FullName, bool)
	var walkMsg func(n cst.Node, scope protoreflect.FullName, limitEnd int) (protoreflect.FullName, bool)

	walkChildren = func(parent cst.Node, scope protoreflect.FullName, limitEnd int) (protoreflect.FullName, bool) {
		children := slices.Collect(parent.ChildNodes())
		for i, ch := range children {
			cLimit := limitEnd
			if i+1 < len(children) {
				cLimit = children[i+1].FullSpan().Start
			}
			switch ch.Kind() {
			case cst.KindMessageDecl, cst.KindGroupDecl:
				if sub, ok := walkMsg(ch, scope, cLimit); ok {
					return sub, true
				}
			case cst.KindExtendDecl, cst.KindOneofDecl:
				rbrace, hasR := findLastChildSymbol(ch, "}")
				subLimit := cLimit
				if hasR {
					subLimit = rbrace.Span().Start
				}
				subChildren := slices.Collect(ch.ChildNodes())
				for j, xch := range subChildren {
					if xch.Kind() == cst.KindGroupDecl {
						gLimit := subLimit
						if j+1 < len(subChildren) {
							gLimit = subChildren[j+1].FullSpan().Start
						}
						if sub, ok := walkMsg(xch, scope, gLimit); ok {
							return sub, true
						}
					}
				}
			}
		}
		return "", false
	}

	walkMsg = func(n cst.Node, scope protoreflect.FullName, limitEnd int) (protoreflect.FullName, bool) {
		fs := n.FullSpan()
		if offset < fs.Start {
			return "", false
		}
		var name string
		switch n.Kind() {
		case cst.KindMessageDecl:
			md, _ := syntax.CastMessageDecl(n)
			if nm, ok := md.NameToken(); ok {
				name = nm.Text()
			}
		case cst.KindGroupDecl:
			gd, _ := syntax.CastGroupDecl(n)
			if nm, ok := gd.NameToken(); ok {
				name = nm.Text()
			}
		default:
			return "", false
		}
		lbrace, hasBrace := findChildSymbol(n, "{")
		rbrace, hasRBrace := findLastChildSymbol(n, "}")
		effectiveEnd := fs.End
		if hasBrace && !hasRBrace {
			effectiveEnd = max(effectiveEnd, limitEnd)
		}
		if offset > effectiveEnd {
			return "", false
		}
		// Only enter the body scope once offset is past `{`!
		if !hasBrace || offset <= lbrace.Span().Start {
			return scope, true
		}
		if hasRBrace && offset > rbrace.Span().Start {
			return scope, true
		}
		inner := joinScope(scope, name)
		childBound := effectiveEnd
		if hasRBrace {
			childBound = rbrace.Span().Start
		}
		if sub, ok := walkChildren(n, inner, childBound); ok {
			return sub, true
		}
		return inner, true
	}

	if sub, ok := walkChildren(root, pkg, root.FullSpan().End); ok {
		return sub
	}
	return pkg
}

func enclosingServiceScopeAtOffset(tree *syntax.Tree, offset int) (protoreflect.FullName, bool) {
	if tree == nil {
		return "", false
	}
	pkg := filePackage(tree)
	root := tree.Root()
	children := slices.Collect(root.ChildNodes())
	for i, ch := range children {
		if ch.Kind() != cst.KindServiceDecl {
			continue
		}
		sd, _ := syntax.CastServiceDecl(ch)
		var name string
		if nm, ok := sd.NameToken(); ok {
			name = nm.Text()
		}
		lbrace, hasOpen := findChildSymbol(ch, "{")
		if !hasOpen || offset < lbrace.Span().End {
			continue
		}
		limitEnd := root.FullSpan().End
		if i+1 < len(children) {
			limitEnd = children[i+1].FullSpan().Start
		}
		end := max(ch.FullSpan().End, limitEnd)
		if rbrace, hasClose := findLastChildSymbol(ch, "}"); hasClose {
			end = rbrace.Span().Start
		}
		if offset <= end {
			return joinScope(pkg, name), true
		}
	}
	return "", false
}

// optionLookupScopeAndAnchor returns the innermost searched scope (`scope`) and
// compiler `Resolve` anchor (`anchor`, whose trailing `.segment` is stripped by
// `ResolveScopedName`) for an option of type `optionsMsgFull` at `offset`.
func optionLookupScopeAndAnchor(
	tree *syntax.Tree,
	optionsMsgFull protoreflect.FullName,
	offset int,
) (scope protoreflect.FullName, anchor protoreflect.FullName) {
	pkg := filePackage(tree)
	switch optionsMsgFull {
	case "google.protobuf.FileOptions":
		return pkg, scopeAnchorFor(pkg, "")
	case "google.protobuf.MessageOptions", "google.protobuf.ExtensionRangeOptions":
		_, bn := enclosingBlockAtOffset(tree, offset)
		for !bn.IsZero() && bn.Kind() != cst.KindMessageDecl && bn.Kind() != cst.KindGroupDecl {
			bn, _ = bn.Parent()
		}
		if !bn.IsZero() {
			parentScope := enclosingScopeAtOffset(tree, bn.Span().Start)
			return parentScope, scopeAnchorFor(parentScope, "")
		}
		return pkg, scopeAnchorFor(pkg, "")
	case "google.protobuf.ServiceOptions":
		return pkg, scopeAnchorFor(pkg, "")
	case "google.protobuf.MethodOptions":
		if svcFull, ok := enclosingServiceScopeAtOffset(tree, offset); ok {
			return svcFull, scopeAnchorFor(svcFull, "")
		}
		return pkg, scopeAnchorFor(pkg, "")
	default:
		// FieldOptions, OneofOptions, EnumOptions, EnumValueOptions:
		// enclosingScopeAtOffset already returns the enclosing message (or pkg).
		enc := enclosingScopeAtOffset(tree, offset)
		return enc, scopeAnchorFor(enc, "")
	}
}

func findChildSymbol(n cst.Node, text string) (cst.Token, bool) {
	for tok := range n.ChildTokens() {
		if tok.Kind() == token.KindSymbol && tok.Text() == text {
			return tok, true
		}
	}
	return cst.Token{}, false
}

func findLastChildSymbol(n cst.Node, text string) (cst.Token, bool) {
	var last cst.Token
	found := false
	for tok := range n.ChildTokens() {
		if tok.Kind() == token.KindSymbol && tok.Text() == text {
			last = tok
			found = true
		}
	}
	return last, found
}

// indexCSTDeclarations extracts all named declarations in tree in pre-order
// with exact CST spans, even on syntactically incomplete buffers.
func indexCSTDeclarations(tree *syntax.Tree) []cstDeclEntry {
	if tree == nil {
		return nil
	}
	pkg := filePackage(tree)
	var out []cstDeclEntry

	var walkEnum func(ed syntax.EnumDecl, scope protoreflect.FullName)
	walkEnum = func(ed syntax.EnumDecl, scope protoreflect.FullName) {
		nm, ok := ed.NameToken()
		if !ok || nm.Text() == "" {
			return
		}
		enumFull := joinScope(scope, nm.Text())
		out = append(out, cstDeclEntry{
			fullName: enumFull,
			name:     nm.Text(),
			parent:   scope,
			kind:     compile.SymbolEnum,
			span:     ed.Node().Span(),
			nameSpan: nm.Span(),
			node:     ed.Node(),
		})
		for ch := range ed.Node().ChildNodes() {
			if ch.Kind() == cst.KindEnumValueDecl {
				ev, _ := syntax.CastEnumValueDecl(ch)
				if vnm, vOK := ev.NameToken(); vOK && vnm.Text() != "" {
					// C++ sibling scoping: enum value's FullName lives in `scope`!
					valFull := joinScope(scope, vnm.Text())
					out = append(out, cstDeclEntry{
						fullName:   valFull,
						name:       vnm.Text(),
						parent:     scope,
						enumParent: enumFull,
						kind:       compile.SymbolEnumValue,
						span:       ev.Node().Span(),
						nameSpan:   vnm.Span(),
						node:       ev.Node(),
					})
				}
			}
		}
	}

	var walkExtend func(xd syntax.ExtendDecl, lexicalScope protoreflect.FullName)
	var walkMsgBody func(body cst.Node, msgFull protoreflect.FullName)

	walkGroup := func(gd syntax.GroupDecl, lexicalScope protoreflect.FullName, isExt bool) {
		nm, ok := gd.NameToken()
		if !ok || nm.Text() == "" {
			return
		}
		groupName := nm.Text()
		fldName := strings.ToLower(groupName)
		fldFull := joinScope(lexicalScope, fldName)
		fldKind := compile.SymbolField
		if isExt {
			fldKind = compile.SymbolExtension
		}
		out = append(out, cstDeclEntry{
			fullName: fldFull,
			name:     fldName,
			parent:   lexicalScope,
			kind:     fldKind,
			span:     gd.Node().Span(),
			nameSpan: nm.Span(),
			node:     gd.Node(),
		})
		msgFull := joinScope(lexicalScope, groupName)
		out = append(out, cstDeclEntry{
			fullName: msgFull,
			name:     groupName,
			parent:   lexicalScope,
			kind:     compile.SymbolMessage,
			span:     gd.Node().Span(),
			nameSpan: nm.Span(),
			node:     gd.Node(),
		})
		walkMsgBody(gd.Node(), msgFull)
	}

	walkExtend = func(xd syntax.ExtendDecl, lexicalScope protoreflect.FullName) {
		for ch := range xd.Node().ChildNodes() {
			switch ch.Kind() {
			case cst.KindFieldDecl:
				fd, _ := syntax.CastFieldDecl(ch)
				if nm, ok := fd.NameToken(); ok && nm.Text() != "" {
					out = append(out, cstDeclEntry{
						fullName: joinScope(lexicalScope, nm.Text()),
						name:     nm.Text(),
						parent:   lexicalScope,
						kind:     compile.SymbolExtension,
						span:     fd.Node().Span(),
						nameSpan: nm.Span(),
						node:     fd.Node(),
					})
				}
			case cst.KindGroupDecl:
				gd, _ := syntax.CastGroupDecl(ch)
				walkGroup(gd, lexicalScope, true)
			}
		}
	}

	walkMsgBody = func(body cst.Node, msgFull protoreflect.FullName) {
		for ch := range body.ChildNodes() {
			switch ch.Kind() {
			case cst.KindFieldDecl:
				fd, _ := syntax.CastFieldDecl(ch)
				if nm, ok := fd.NameToken(); ok && nm.Text() != "" {
					out = append(out, cstDeclEntry{
						fullName: joinScope(msgFull, nm.Text()),
						name:     nm.Text(),
						parent:   msgFull,
						kind:     compile.SymbolField,
						span:     fd.Node().Span(),
						nameSpan: nm.Span(),
						node:     fd.Node(),
					})
				}
			case cst.KindGroupDecl:
				gd, _ := syntax.CastGroupDecl(ch)
				walkGroup(gd, msgFull, false)
			case cst.KindOneofDecl:
				od, _ := syntax.CastOneofDecl(ch)
				if nm, ok := od.NameToken(); ok && nm.Text() != "" {
					out = append(out, cstDeclEntry{
						fullName: joinScope(msgFull, nm.Text()),
						name:     nm.Text(),
						parent:   msgFull,
						kind:     compile.SymbolOneof,
						span:     od.Node().Span(),
						nameSpan: nm.Span(),
						node:     od.Node(),
					})
				}
				for och := range od.Node().ChildNodes() {
					switch och.Kind() {
					case cst.KindFieldDecl:
						fd, _ := syntax.CastFieldDecl(och)
						if nm, ok := fd.NameToken(); ok && nm.Text() != "" {
							out = append(out, cstDeclEntry{
								fullName: joinScope(msgFull, nm.Text()),
								name:     nm.Text(),
								parent:   msgFull,
								kind:     compile.SymbolField,
								span:     fd.Node().Span(),
								nameSpan: nm.Span(),
								node:     fd.Node(),
							})
						}
					case cst.KindGroupDecl:
						gd, _ := syntax.CastGroupDecl(och)
						walkGroup(gd, msgFull, false)
					}
				}
			case cst.KindMessageDecl:
				nmd, _ := syntax.CastMessageDecl(ch)
				if nm, ok := nmd.NameToken(); ok && nm.Text() != "" {
					nestedFull := joinScope(msgFull, nm.Text())
					out = append(out, cstDeclEntry{
						fullName: nestedFull,
						name:     nm.Text(),
						parent:   msgFull,
						kind:     compile.SymbolMessage,
						span:     nmd.Node().Span(),
						nameSpan: nm.Span(),
						node:     nmd.Node(),
					})
					walkMsgBody(nmd.Node(), nestedFull)
				}
			case cst.KindEnumDecl:
				ned, _ := syntax.CastEnumDecl(ch)
				walkEnum(ned, msgFull)
			case cst.KindExtendDecl:
				xd, _ := syntax.CastExtendDecl(ch)
				walkExtend(xd, msgFull)
			}
		}
	}

	for ch := range tree.Root().ChildNodes() {
		switch ch.Kind() {
		case cst.KindMessageDecl:
			md, _ := syntax.CastMessageDecl(ch)
			if nm, ok := md.NameToken(); ok && nm.Text() != "" {
				msgFull := joinScope(pkg, nm.Text())
				out = append(out, cstDeclEntry{
					fullName: msgFull,
					name:     nm.Text(),
					parent:   pkg,
					kind:     compile.SymbolMessage,
					span:     md.Node().Span(),
					nameSpan: nm.Span(),
					node:     md.Node(),
				})
				walkMsgBody(md.Node(), msgFull)
			}
		case cst.KindEnumDecl:
			ed, _ := syntax.CastEnumDecl(ch)
			walkEnum(ed, pkg)
		case cst.KindExtendDecl:
			xd, _ := syntax.CastExtendDecl(ch)
			walkExtend(xd, pkg)
		case cst.KindServiceDecl:
			sd, _ := syntax.CastServiceDecl(ch)
			if nm, ok := sd.NameToken(); ok && nm.Text() != "" {
				svcFull := joinScope(pkg, nm.Text())
				out = append(out, cstDeclEntry{
					fullName: svcFull,
					name:     nm.Text(),
					parent:   pkg,
					kind:     compile.SymbolService,
					span:     sd.Node().Span(),
					nameSpan: nm.Span(),
					node:     sd.Node(),
				})
				for sch := range sd.Node().ChildNodes() {
					if sch.Kind() == cst.KindMethodDecl {
						meth, _ := syntax.CastMethodDecl(sch)
						if mnm, mOK := meth.NameToken(); mOK && mnm.Text() != "" {
							out = append(out, cstDeclEntry{
								fullName: joinScope(svcFull, mnm.Text()),
								name:     mnm.Text(),
								parent:   svcFull,
								kind:     compile.SymbolMethod,
								span:     meth.Node().Span(),
								nameSpan: mnm.Span(),
								node:     meth.Node(),
							})
						}
					}
				}
			}
		}
	}
	for i := range out {
		out[i].deprecated = isCSTDeclDeprecated(out[i].node)
	}
	return out
}

// collectFileReferences walks tree and resolves all type, extendee, RPC,
// custom/built-in option, default enum-value, and Any/[ext] aggregate
// references in filePath against compRes.
func (s *Snapshot) collectFileReferences(
	filePath string,
	tree *syntax.Tree,
	compRes *compile.Result,
) []fileRefOccurrence {
	if tree == nil || compRes == nil || compRes.Symbols() == nil {
		return nil
	}
	key := fileRefsKey{path: filePath, tree: tree, res: compRes}
	if s != nil {
		s.refsMu.RLock()
		if s.refs != nil {
			if cached, ok := s.refs[key]; ok {
				s.refsMu.RUnlock()
				return cached
			}
		}
		s.refsMu.RUnlock()
	}
	computed := s.computeFileReferences(filePath, tree, compRes)
	if s != nil {
		s.refsMu.Lock()
		if s.refs == nil {
			s.refs = make(map[fileRefsKey][]fileRefOccurrence, 4)
		}
		if existing, ok := s.refs[key]; ok {
			s.refsMu.Unlock()
			return existing
		}
		s.refs[key] = computed
		s.refsMu.Unlock()
	}
	return computed
}

func (s *Snapshot) computeFileReferences(
	filePath string,
	tree *syntax.Tree,
	compRes *compile.Result,
) []fileRefOccurrence {
	syms := compRes.Symbols()
	pkg := filePackage(tree)
	mode := tree.Mode()
	rtDeps, optDeps := computeCSTImportClosures(filePath, tree, s)

	var out []fileRefOccurrence

	recordTypeRef := func(tr syntax.TypeRef, anchor protoreflect.FullName, lookupMode compile.ResolveMode) {
		if _, isScalar := tr.Scalar(mode); isScalar {
			return
		}
		raw := tr.Text()
		if raw == "" {
			return
		}
		res := syms.Resolve(filePath, rtDeps, optDeps, raw, anchor, lookupMode, false)
		if res.Status != compile.LookupOK || res.Symbol == nil {
			return
		}
		out = append(out, newNodeRefOccurrence(
			tr.Node(),
			res.Symbol.FullName,
			res.Symbol.Kind,
			s.definingPackageOfFile(res.Symbol.File, compRes),
			pkg,
			false,
			true,
		))
	}

	recordOptionRefs := func(
		oname syntax.OptionName,
		valEl cst.Element,
		hasVal bool,
		optionsMsgFull protoreflect.FullName,
		anchor protoreflect.FullName,
		fieldForDefault *syntax.FieldDecl,
	) {
		canon := oname.Canonical()
		if fieldForDefault != nil && canon == "default" && hasVal {
			if tok, ok := valEl.AsToken(); ok && tok.Kind() == token.KindIdent {
				if tr, tOK := fieldForDefault.TypeRef(); tOK {
					if _, isSc := tr.Scalar(mode); !isSc {
						fAnchor := scopeAnchorFor(anchor, "")
						tRes := syms.Resolve(filePath, rtDeps, optDeps, tr.Text(), fAnchor, compile.LookupTypes, false)
						if tRes.Status == compile.LookupOK && tRes.Symbol != nil && tRes.Symbol.Kind == compile.SymbolEnum {
							if evSym, ok := syms.LookupEnumValue(tRes.Symbol.FullName, tok.Text()); ok {
								out = append(out, newTokenRefOccurrence(
									tok,
									evSym.FullName,
									compile.SymbolEnumValue,
									s.definingPackageOfFile(evSym.File, compRes),
								))
							}
						}
					}
				}
			}
			return
		}
		if fieldForDefault != nil && canon == "json_name" {
			return
		}

		curMsg := s.findMessageDescriptor(optionsMsgFull, compRes)
		var leafFD protoreflect.FieldDescriptor
		for part := range oname.Parts() {
			rawPart := part.Text()
			if rawPart == "" {
				break
			}
			if part.IsExtension() {
				res := syms.Resolve(filePath, rtDeps, optDeps, rawPart, anchor, compile.LookupAll, true)
				var extFD protoreflect.FieldDescriptor
				innerNode := part.Node()
				if q, ok := part.Qualified(); ok {
					innerNode = q.Node()
				}
				if res.Status == compile.LookupOK && res.Symbol != nil {
					out = append(out, newNodeRefOccurrence(
						innerNode,
						res.Symbol.FullName,
						res.Symbol.Kind,
						s.definingPackageOfFile(res.Symbol.File, compRes),
						pkg,
						false,
						true,
					))
					extFD = s.findExtensionFieldDescriptor(res.Symbol.FullName, compRes)
				}
				leafFD = extFD
				if extFD != nil && (extFD.Kind() == protoreflect.MessageKind || extFD.Kind() == protoreflect.GroupKind) {
					curMsg = extFD.Message()
				} else {
					curMsg = nil
				}
			} else {
				if curMsg == nil {
					leafFD = nil
					break
				}
				fd := curMsg.Fields().ByName(protoreflect.Name(rawPart))
				if fd == nil {
					leafFD = nil
					break
				}
				out = append(out, newNodeRefOccurrence(
					part.Node(),
					fd.FullName(),
					compile.SymbolField,
					fd.ParentFile().Package(),
					"",
					false,
					false,
				))
				leafFD = fd
				if fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind {
					curMsg = fd.Message()
				} else {
					curMsg = nil
				}
			}
		}

		if !hasVal || leafFD == nil {
			return
		}
		if leafFD.Kind() == protoreflect.EnumKind && leafFD.Enum() != nil {
			if tok, ok := valEl.AsToken(); ok && tok.Kind() == token.KindIdent {
				if ev := leafFD.Enum().Values().ByName(protoreflect.Name(tok.Text())); ev != nil {
					out = append(out, newTokenRefOccurrence(
						tok,
						ev.FullName(),
						compile.SymbolEnumValue,
						ev.ParentFile().Package(),
					))
				}
			}
		} else if (leafFD.Kind() == protoreflect.MessageKind || leafFD.Kind() == protoreflect.GroupKind) && leafFD.Message() != nil {
			if nd, ok := valEl.AsNode(); ok && nd.Kind() == cst.KindMessageLiteral {
				ml, _ := syntax.CastMessageLiteral(nd)
				s.collectAggregateRefs(filePath, rtDeps, optDeps, ml, leafFD.Message(), compRes, &out)
			}
		}
	}

	walkCompactOpts := func(copts syntax.CompactOptions, optionsMsgFull protoreflect.FullName, anchor protoreflect.FullName, fld *syntax.FieldDecl) {
		for entry := range copts.Entries() {
			oname, ok := entry.Name()
			if !ok {
				continue
			}
			valEl, hasVal := entry.ValueElement()
			recordOptionRefs(oname, valEl, hasVal, optionsMsgFull, anchor, fld)
		}
	}

	var walkEnum func(ed syntax.EnumDecl, scope protoreflect.FullName)
	walkEnum = func(ed syntax.EnumDecl, scope protoreflect.FullName) {
		var name string
		if nm, ok := ed.NameToken(); ok {
			name = nm.Text()
		}
		enumAnchor := scopeAnchorFor(scope, name)
		for ch := range ed.Node().ChildNodes() {
			switch ch.Kind() {
			case cst.KindOptionDecl:
				od, _ := syntax.CastOptionDecl(ch)
				if oname, ok := od.Name(); ok {
					valEl, hasVal := od.ValueElement()
					recordOptionRefs(oname, valEl, hasVal, "google.protobuf.EnumOptions", enumAnchor, nil)
				}
			case cst.KindEnumValueDecl:
				ev, _ := syntax.CastEnumValueDecl(ch)
				var vName string
				if vnm, ok := ev.NameToken(); ok {
					vName = vnm.Text()
				}
				vAnchor := scopeAnchorFor(scope, vName)
				if copts, ok := ev.Options(); ok {
					walkCompactOpts(copts, "google.protobuf.EnumValueOptions", vAnchor, nil)
				}
			}
		}
	}

	var walkMsgBody func(body cst.Node, parentScope protoreflect.FullName, mName string)
	walkField := func(fd syntax.FieldDecl, lexicalScope protoreflect.FullName) {
		var fName string
		if nm, ok := fd.NameToken(); ok {
			fName = nm.Text()
		}
		fAnchor := scopeAnchorFor(lexicalScope, fName)
		if mt, isMap := fd.MapType(); isMap {
			if kt, ok := mt.KeyType(); ok {
				recordTypeRef(kt, fAnchor, compile.LookupTypes)
			}
			if vt, ok := mt.ValueType(); ok {
				recordTypeRef(vt, fAnchor, compile.LookupTypes)
			}
		} else if tr, ok := fd.TypeRef(); ok {
			recordTypeRef(tr, fAnchor, compile.LookupTypes)
		}
		if copts, ok := fd.Options(); ok {
			fdCopy := fd
			walkCompactOpts(copts, "google.protobuf.FieldOptions", fAnchor, &fdCopy)
		}
	}

	walkExtend := func(xd syntax.ExtendDecl, lexicalScope protoreflect.FullName) {
		extAnchor := scopeAnchorFor(lexicalScope, "")
		if tr, ok := xd.Extendee(); ok {
			recordTypeRef(tr, extAnchor, compile.LookupAll)
		}
		for ch := range xd.Node().ChildNodes() {
			switch ch.Kind() {
			case cst.KindFieldDecl:
				fd, _ := syntax.CastFieldDecl(ch)
				walkField(fd, lexicalScope)
			case cst.KindGroupDecl:
				gd, _ := syntax.CastGroupDecl(ch)
				var gName string
				if nm, ok := gd.NameToken(); ok {
					gName = nm.Text()
				}
				gAnchor := scopeAnchorFor(lexicalScope, strings.ToLower(gName))
				if copts, ok := gd.Options(); ok {
					walkCompactOpts(copts, "google.protobuf.FieldOptions", gAnchor, nil)
				}
				walkMsgBody(gd.Node(), lexicalScope, gName)
			}
		}
	}

	walkMsgBody = func(body cst.Node, parentScope protoreflect.FullName, mName string) {
		msgFull := joinScope(parentScope, mName)
		msgAnchor := scopeAnchorFor(parentScope, mName)
		for ch := range body.ChildNodes() {
			switch ch.Kind() {
			case cst.KindOptionDecl:
				od, _ := syntax.CastOptionDecl(ch)
				if oname, ok := od.Name(); ok {
					valEl, hasVal := od.ValueElement()
					recordOptionRefs(oname, valEl, hasVal, "google.protobuf.MessageOptions", msgAnchor, nil)
				}
			case cst.KindFieldDecl:
				fd, _ := syntax.CastFieldDecl(ch)
				walkField(fd, msgFull)
			case cst.KindGroupDecl:
				gd, _ := syntax.CastGroupDecl(ch)
				var gName string
				if nm, ok := gd.NameToken(); ok {
					gName = nm.Text()
				}
				gAnchor := scopeAnchorFor(msgFull, strings.ToLower(gName))
				if copts, ok := gd.Options(); ok {
					walkCompactOpts(copts, "google.protobuf.FieldOptions", gAnchor, nil)
				}
				walkMsgBody(gd.Node(), msgFull, gName)
			case cst.KindOneofDecl:
				od, _ := syntax.CastOneofDecl(ch)
				var oName string
				if nm, ok := od.NameToken(); ok {
					oName = nm.Text()
				}
				oAnchor := scopeAnchorFor(msgFull, oName)
				for och := range od.Node().ChildNodes() {
					switch och.Kind() {
					case cst.KindOptionDecl:
						opt, _ := syntax.CastOptionDecl(och)
						if oname, ok := opt.Name(); ok {
							valEl, hasVal := opt.ValueElement()
							recordOptionRefs(oname, valEl, hasVal, "google.protobuf.OneofOptions", oAnchor, nil)
						}
					case cst.KindFieldDecl:
						fd, _ := syntax.CastFieldDecl(och)
						walkField(fd, msgFull)
					case cst.KindGroupDecl:
						gd, _ := syntax.CastGroupDecl(och)
						var gName string
						if nm, ok := gd.NameToken(); ok {
							gName = nm.Text()
						}
						gAnchor := scopeAnchorFor(msgFull, strings.ToLower(gName))
						if copts, ok := gd.Options(); ok {
							walkCompactOpts(copts, "google.protobuf.FieldOptions", gAnchor, nil)
						}
						walkMsgBody(gd.Node(), msgFull, gName)
					}
				}
			case cst.KindExtensionsDecl:
				xd, _ := syntax.CastExtensionsDecl(ch)
				if copts, ok := xd.Options(); ok {
					walkCompactOpts(copts, "google.protobuf.ExtensionRangeOptions", msgAnchor, nil)
				}
			case cst.KindMessageDecl:
				nmd, _ := syntax.CastMessageDecl(ch)
				var nName string
				if nm, ok := nmd.NameToken(); ok {
					nName = nm.Text()
				}
				walkMsgBody(nmd.Node(), msgFull, nName)
			case cst.KindEnumDecl:
				ned, _ := syntax.CastEnumDecl(ch)
				walkEnum(ned, msgFull)
			case cst.KindExtendDecl:
				xd, _ := syntax.CastExtendDecl(ch)
				walkExtend(xd, msgFull)
			}
		}
	}

	fileAnchor := scopeAnchorFor(pkg, "")
	for ch := range tree.Root().ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(ch)
			if oname, ok := od.Name(); ok {
				valEl, hasVal := od.ValueElement()
				recordOptionRefs(oname, valEl, hasVal, "google.protobuf.FileOptions", fileAnchor, nil)
			}
		case cst.KindMessageDecl:
			md, _ := syntax.CastMessageDecl(ch)
			var mName string
			if nm, ok := md.NameToken(); ok {
				mName = nm.Text()
			}
			walkMsgBody(md.Node(), pkg, mName)
		case cst.KindEnumDecl:
			ed, _ := syntax.CastEnumDecl(ch)
			walkEnum(ed, pkg)
		case cst.KindExtendDecl:
			xd, _ := syntax.CastExtendDecl(ch)
			walkExtend(xd, pkg)
		case cst.KindServiceDecl:
			sd, _ := syntax.CastServiceDecl(ch)
			var sName string
			if nm, ok := sd.NameToken(); ok {
				sName = nm.Text()
			}
			svcFull := joinScope(pkg, sName)
			svcAnchor := scopeAnchorFor(pkg, sName)
			for sch := range sd.Node().ChildNodes() {
				switch sch.Kind() {
				case cst.KindOptionDecl:
					od, _ := syntax.CastOptionDecl(sch)
					if oname, ok := od.Name(); ok {
						valEl, hasVal := od.ValueElement()
						recordOptionRefs(oname, valEl, hasVal, "google.protobuf.ServiceOptions", svcAnchor, nil)
					}
				case cst.KindMethodDecl:
					meth, _ := syntax.CastMethodDecl(sch)
					var mName string
					if nm, ok := meth.NameToken(); ok {
						mName = nm.Text()
					}
					mAnchor := scopeAnchorFor(svcFull, mName)
					if inT, ok := meth.Input(); ok {
						if tr, tOK := inT.TypeRef(); tOK {
							recordTypeRef(tr, mAnchor, compile.LookupAll)
						}
					}
					if outT, ok := meth.Output(); ok {
						if tr, tOK := outT.TypeRef(); tOK {
							recordTypeRef(tr, mAnchor, compile.LookupAll)
						}
					}
					for opt := range meth.Options() {
						if oname, ok := opt.Name(); ok {
							valEl, hasVal := opt.ValueElement()
							recordOptionRefs(oname, valEl, hasVal, "google.protobuf.MethodOptions", mAnchor, nil)
						}
					}
				}
			}
		}
	}

	return out
}

func (s *Snapshot) collectAggregateRefs(
	filePath string,
	rtDeps map[string]bool,
	optDeps map[string]bool,
	ml syntax.MessageLiteral,
	md protoreflect.MessageDescriptor,
	compRes *compile.Result,
	out *[]fileRefOccurrence,
) {
	syms := compRes.Symbols()

	var walkFields func(curML syntax.MessageLiteral, curMD protoreflect.MessageDescriptor)
	walkMsgValue := func(valEl cst.Element, subMD protoreflect.MessageDescriptor) {
		if subMD == nil {
			return
		}
		nd, ok := valEl.AsNode()
		if !ok {
			return
		}
		switch nd.Kind() {
		case cst.KindMessageLiteral:
			subML, _ := syntax.CastMessageLiteral(nd)
			walkFields(subML, subMD)
		case cst.KindArrayLiteral:
			ll, _ := syntax.CastArrayLiteral(nd)
			for elem := range ll.Elements() {
				if end, eOK := elem.AsNode(); eOK && end.Kind() == cst.KindMessageLiteral {
					subML, _ := syntax.CastMessageLiteral(end)
					walkFields(subML, subMD)
				}
			}
		}
	}

	walkFieldValue := func(valEl cst.Element, fd protoreflect.FieldDescriptor) {
		if fd == nil {
			return
		}
		if fd.Kind() == protoreflect.EnumKind && fd.Enum() != nil {
			ed := fd.Enum()
			recordEnumTok := func(tok cst.Token) {
				if tok.Kind() != token.KindIdent {
					return
				}
				if ev := ed.Values().ByName(protoreflect.Name(tok.Text())); ev != nil {
					*out = append(*out, newTokenRefOccurrence(
						tok,
						ev.FullName(),
						compile.SymbolEnumValue,
						ev.ParentFile().Package(),
					))
				}
			}
			if tok, tOK := valEl.AsToken(); tOK {
				recordEnumTok(tok)
			} else if nd, nOK := valEl.AsNode(); nOK && nd.Kind() == cst.KindArrayLiteral {
				ll, _ := syntax.CastArrayLiteral(nd)
				for elem := range ll.Elements() {
					if tok, tOK := elem.AsToken(); tOK {
						recordEnumTok(tok)
					}
				}
			}
		} else if (fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind) && fd.Message() != nil {
			walkMsgValue(valEl, fd.Message())
		}
	}

	walkFields = func(curML syntax.MessageLiteral, curMD protoreflect.MessageDescriptor) {
		if curMD == nil {
			return
		}
		anchor := curMD.FullName()
		for mf := range curML.Fields() {
			fname, hasName := mf.Name()
			if !hasName {
				continue
			}
			valEl, hasVal := mf.ValueElement()
			if fname.IsBracketed() {
				urlPrefix, fullType := fname.SplitBracketed()
				if urlPrefix != "" {
					if curMD.FullName() != "google.protobuf.Any" ||
						(urlPrefix != "type.googleapis.com/" && urlPrefix != "type.googleprod.com/") {
						continue
					}
					cleanType := strings.TrimPrefix(fullType, ".")
					if cleanType == "" {
						continue
					}
					res := syms.Resolve(filePath, rtDeps, optDeps, "."+cleanType, "", compile.LookupAll, false)
					if res.Status == compile.LookupOK && res.Symbol != nil && res.Symbol.Kind == compile.SymbolMessage {
						*out = append(*out, newNodeRefOccurrence(
							fname.Node(),
							res.Symbol.FullName,
							compile.SymbolMessage,
							s.definingPackageOfFile(res.Symbol.File, compRes),
							"",
							true,
							false,
						))
						if hasVal {
							walkMsgValue(valEl, s.findMessageDescriptor(res.Symbol.FullName, compRes))
						}
					}
					continue
				}

				enclosingLexPkg := curMD.ParentFile().Package()
				res := syms.Resolve(filePath, rtDeps, optDeps, fullType, anchor, compile.LookupAll, true)
				if res.Status == compile.LookupOK && res.Symbol != nil {
					if res.Symbol.Kind == compile.SymbolExtension || res.Symbol.Kind == compile.SymbolField {
						*out = append(*out, newNodeRefOccurrence(
							fname.Node(),
							res.Symbol.FullName,
							res.Symbol.Kind,
							s.definingPackageOfFile(res.Symbol.File, compRes),
							enclosingLexPkg,
							true,
							true,
						))
						if hasVal {
							walkFieldValue(valEl, s.findExtensionFieldDescriptor(res.Symbol.FullName, compRes))
						}
					} else if res.Symbol.Kind == compile.SymbolMessage && descriptor.IsMessageSetDescriptor(curMD) {
						msgMD := s.findMessageDescriptor(res.Symbol.FullName, compRes)
						if isMessageSetExtensionMessage(msgMD, curMD.FullName()) {
							*out = append(*out, newNodeRefOccurrence(
								fname.Node(),
								res.Symbol.FullName,
								compile.SymbolMessage,
								s.definingPackageOfFile(res.Symbol.File, compRes),
								enclosingLexPkg,
								true,
								true,
							))
							if hasVal {
								walkMsgValue(valEl, msgMD)
							}
						}
					}
				}
				continue
			}

			idTok, hasId := fname.IdentToken()
			if !hasId {
				continue
			}
			rawName := idTok.Text()
			fd := curMD.Fields().ByName(protoreflect.Name(rawName))
			if fd == nil {
				fd = curMD.Fields().ByTextName(rawName)
			}
			if fd == nil {
				continue
			}
			*out = append(*out, newTokenRefOccurrence(
				idTok,
				fd.FullName(),
				compile.SymbolField,
				fd.ParentFile().Package(),
			))
			if hasVal {
				walkFieldValue(valEl, fd)
			}
		}
	}

	walkFields(ml, md)
}

func (s *Snapshot) definingPackageOfFile(file string, compRes *compile.Result) protoreflect.FullName {
	if file == "" {
		return ""
	}
	if compRes != nil && compRes.Set() != nil {
		if df, ok := compRes.Set().FileByPath(file); ok {
			return df.Package()
		}
	}
	if t, err := s.Tree(file); err == nil {
		return filePackage(t)
	}
	if df, ok := s.prebuiltDescriptor(file); ok {
		return df.Package()
	}
	if s.ws != nil && s.ws.includeStd {
		if wf, ok := wkt.Lookup(file); ok {
			return wf.Package()
		}
	}
	return ""
}

func (s *Snapshot) findMessageDescriptor(fullName protoreflect.FullName, compRes *compile.Result) protoreflect.MessageDescriptor {
	if compRes != nil && compRes.Set() != nil {
		if d, err := compRes.Set().FindDescriptorByName(fullName); err == nil {
			if md, ok := d.(protoreflect.MessageDescriptor); ok {
				return md
			}
		}
	}
	if d, ok := s.findFallbackDescriptorByName(fullName); ok {
		if md, isMsg := d.(protoreflect.MessageDescriptor); isMsg {
			return md
		}
	}
	return nil
}

func (s *Snapshot) findExtensionFieldDescriptor(fullName protoreflect.FullName, compRes *compile.Result) protoreflect.FieldDescriptor {
	if compRes != nil && compRes.Set() != nil {
		if xt, err := compRes.Set().Types().FindExtensionByName(fullName); err == nil && xt != nil {
			return xt.TypeDescriptor()
		}
	}
	if fd, ok := s.findFallbackExtensionByName(fullName); ok {
		return fd
	}
	return nil
}

// computeCSTImportClosures computes separate transitive runtime and option
// import closures from CST import declarations, propagating only `import public`
// transitively and keeping `import option` strictly isolated in optDeps.
func computeCSTImportClosures(filePath string, tree *syntax.Tree, s *Snapshot) (rtDeps, optDeps map[string]bool) {
	rtDeps = map[string]bool{filePath: true}
	optDeps = make(map[string]bool)
	if tree == nil {
		return rtDeps, optDeps
	}

	var addRuntime func(p string)
	addRuntime = func(p string) {
		if p == "" || rtDeps[p] {
			return
		}
		if t, err := s.Tree(p); err == nil {
			rtDeps[p] = true
			for imp := range t.View().Imports() {
				if imp.Modifier() == syntax.ImportPublic {
					if pub, ok := imp.UnquotedPath(); ok {
						addRuntime(pub)
					}
				}
			}
			return
		}
		if df, ok := s.prebuiltDescriptor(p); ok {
			rtDeps[p] = true
			imps := df.Imports()
			for i := range imps.Len() {
				imp := imps.Get(i)
				if imp.IsPublic {
					addRuntime(imp.Path())
				}
			}
		}
	}

	var addOption func(p string)
	addOption = func(p string) {
		if p == "" || optDeps[p] {
			return
		}
		if t, err := s.Tree(p); err == nil {
			optDeps[p] = true
			for imp := range t.View().Imports() {
				if imp.Modifier() == syntax.ImportPublic {
					if pub, ok := imp.UnquotedPath(); ok {
						addOption(pub)
					}
				}
			}
			return
		}
		if df, ok := s.prebuiltDescriptor(p); ok {
			optDeps[p] = true
			imps := df.Imports()
			for i := range imps.Len() {
				imp := imps.Get(i)
				if imp.IsPublic {
					addOption(imp.Path())
				}
			}
		}
	}

	for imp := range tree.View().Imports() {
		target, ok := imp.UnquotedPath()
		if !ok || target == "" {
			continue
		}
		if imp.Modifier() == syntax.ImportOption {
			addOption(target)
		} else {
			addRuntime(target)
		}
	}
	return rtDeps, optDeps
}

func scopeAnchorFor(scope protoreflect.FullName, elem string) protoreflect.FullName {
	if elem == "" {
		if scope == "" {
			return ""
		}
		return scope + "."
	}
	if scope == "" {
		return protoreflect.FullName(elem)
	}
	return scope.Append(protoreflect.Name(elem))
}

func newTokenRefOccurrence(
	tok cst.Token,
	targetFull protoreflect.FullName,
	targetKind compile.SymbolKind,
	definingPkg protoreflect.FullName,
) fileRefOccurrence {
	sp := tok.Span()
	return fileRefOccurrence{
		targetFullName: targetFull,
		targetKind:     targetKind,
		definingPkg:    definingPkg,
		refSpan:        sp,
		identSpan:      sp,
		segs:           []refSegment{{text: tok.Text(), span: sp}},
	}
}

func newNodeRefOccurrence(
	n cst.Node,
	targetFull protoreflect.FullName,
	targetKind compile.SymbolKind,
	definingPkg protoreflect.FullName,
	lexicalPkg protoreflect.FullName,
	isBracketed bool,
	isLexicalRef bool,
) fileRefOccurrence {
	segs, hasLeadingDot := extractNodeRefSegments(n, isBracketed)
	idSpan := n.Span()
	if len(segs) > 0 {
		idSpan = segs[len(segs)-1].span
	}
	return fileRefOccurrence{
		targetFullName: targetFull,
		targetKind:     targetKind,
		definingPkg:    definingPkg,
		lexicalPkg:     lexicalPkg,
		refSpan:        n.Span(),
		identSpan:      idSpan,
		segs:           segs,
		hasLeadingDot:  hasLeadingDot,
		isBracketed:    isBracketed,
		isLexicalRef:   isLexicalRef,
	}
}

func extractNodeRefSegments(n cst.Node, isBracketed bool) ([]refSegment, bool) {
	if !isBracketed {
		var segs []refSegment
		hasLeadingDot := false
		for tok := range n.Tokens() {
			if tok.Kind() == token.KindEOF {
				continue
			}
			if len(segs) == 0 && tok.Kind() == token.KindSymbol && tok.Text() == "." {
				hasLeadingDot = true
				continue
			}
			if tok.Kind() == token.KindIdent {
				segs = append(segs, refSegment{text: tok.Text(), span: tok.Span()})
			}
		}
		return segs, hasLeadingDot
	}

	type byteAt struct {
		b   byte
		off int
	}
	var chars []byteAt
	for tok := range n.ChildTokens() {
		if tok.Kind() != token.KindURLChars {
			continue
		}
		base := tok.Span().Start
		txt := tok.Text()
		for i := range len(txt) {
			chars = append(chars, byteAt{b: txt[i], off: base + i})
		}
	}
	if len(chars) == 0 {
		return nil, false
	}
	startIdx := 0
	for i := len(chars) - 1; i >= 0; i-- {
		if chars[i].b == '/' {
			startIdx = i + 1
			break
		}
	}
	hasLeadingDot := false
	if startIdx < len(chars) && chars[startIdx].b == '.' {
		hasLeadingDot = true
		startIdx++
	}
	var segs []refSegment
	for i := startIdx; i < len(chars); {
		if chars[i].b == '.' {
			i++
			continue
		}
		runStart := i
		var sb strings.Builder
		for i < len(chars) && chars[i].b != '.' {
			sb.WriteByte(chars[i].b)
			i++
		}
		segs = append(segs, refSegment{
			text: sb.String(),
			span: span.Span{
				Start: chars[runStart].off,
				End:   chars[i-1].off + 1,
			},
		})
	}
	return segs, hasLeadingDot
}

func matchSegmentAtOffset(segs []refSegment, offset int) int {
	for i, seg := range segs {
		if offset >= seg.span.Start && offset < seg.span.End {
			return i
		}
	}
	for i, seg := range segs {
		if offset == seg.span.End {
			return i
		}
	}
	return -1
}

func fullNameComponentCount(fn protoreflect.FullName) int {
	if fn == "" {
		return 0
	}
	return strings.Count(string(fn), ".") + 1
}

func stripTrailingComponents(fn protoreflect.FullName, count int) protoreflect.FullName {
	cur := fn
	for range count {
		cur = cur.Parent()
	}
	return cur
}

func matchPackagePrefixSpan(ref fileRefOccurrence, pkgName protoreflect.FullName) (span.Span, bool) {
	if pkgName == "" || ref.definingPkg != pkgName {
		return span.Span{}, false
	}
	pkgSegs := ref.packageSegmentCount()
	if pkgSegs <= 0 {
		return span.Span{}, false
	}
	return span.Span{
		Start: ref.segs[0].span.Start,
		End:   ref.segs[pkgSegs-1].span.End,
	}, true
}

func matchParentMessagePrefixSpan(ref fileRefOccurrence, parentMsg protoreflect.FullName) (span.Span, bool) {
	if parentMsg == "" || len(ref.segs) < 2 || !strings.HasPrefix(string(ref.targetFullName), string(parentMsg)+".") {
		return span.Span{}, false
	}
	totalComps := fullNameComponentCount(ref.targetFullName)
	parentComps := fullNameComponentCount(parentMsg)
	trailingAfterParent := totalComps - parentComps
	idx := len(ref.segs) - 1 - trailingAfterParent
	if idx >= 0 && idx < len(ref.segs)-1 && ref.segs[idx].text == string(parentMsg.Name()) {
		return ref.segs[idx].span, true
	}
	return span.Span{}, false
}

func fileHeaderSpan(tree *syntax.Tree) span.Span {
	if tree == nil {
		return span.Span{}
	}
	fv := tree.View()
	if syn, ok := fv.Syntax(); ok {
		return syn.Node().Span()
	}
	if ed, ok := fv.Edition(); ok {
		return ed.Node().Span()
	}
	for pkg := range fv.Packages() {
		return pkg.Node().Span()
	}
	return span.Span{}
}

func sortLocations(locs []Location) {
	slices.SortFunc(locs, func(a, b Location) int {
		if c := cmp.Compare(a.File, b.File); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Span.Start, b.Span.Start); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Span.End, b.Span.End); c != 0 {
			return c
		}
		return cmp.Compare(a.NameSpan.Start, b.NameSpan.Start)
	})
}

func dedupLocations(locs []Location) []Location {
	return slices.Compact(locs)
}
