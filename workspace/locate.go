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
		EnclosingScope: resolveCursorContainmentWithPkg(u.tree, u.effectivePackage(), offset).lexicalScope,
	}

	tok, hasTok := cursorTokenAt(u.tree.Root(), offset)
	if !hasTok || tok.Kind() == token.KindEOF {
		return target, nil
	}
	target.TokenSpan = tok.Span()
	target.RefSpan = tok.Span()
	target.TokenText = tok.Text()

	// 1. Check `import "..."` string literal and `package` declaration name.
	if tok.Kind() == token.KindString {
		for _, imp := range u.effectiveImports() {
			if imp.hasPath && containsSpan(imp.pathSpan, tok.Span()) {
				target.Kind = TargetImport
				target.ImportPath = imp.unquotedPath
				target.RefSpan = imp.pathSpan
				return target, nil
			}
		}
	}
	for _, pkg := range u.effectivePackages() {
		if pkg.HasName && containsSpan(pkg.NameSpan, tok.Span()) {
			target.Kind = TargetPackage
			target.PackageName = pkg.Name
			target.RefSpan = pkg.NameSpan
			return target, nil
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
			if info := s.lookupSymbolInfoInFile(r.definingFile, r.targetFullName, r.targetKind, r.targetEnumParent, compRes); info != nil {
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
		if info := s.lookupSymbolInfoInFile(r.definingFile, prefixFull, compile.SymbolMessage, "", compRes); info != nil {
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
			pkgs, pErr := s.effectivePackages(fp)
			if pErr != nil {
				continue
			}
			for _, pkgDecl := range pkgs {
				if pkgDecl.HasName && pkgDecl.Name == loc.PackageName {
					out = append(out, Location{
						File:     fp,
						Span:     pkgDecl.DeclSpan,
						NameSpan: pkgDecl.NameSpan,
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
	if info := s.lookupSymbolInfo(fullName, 0, "", allRes); info != nil {
		return info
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
		imps, tErr := s.effectiveImports(fp)
		if tErr != nil {
			continue
		}
		for _, impDecl := range imps {
			if impDecl.hasPath && impDecl.unquotedPath == importPath {
				pSpan := impDecl.declSpan
				if impDecl.pathSpan.Len() > 0 {
					pSpan = impDecl.pathSpan
				}
				out = append(out, Location{
					File:     fp,
					Span:     impDecl.declSpan,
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
		u, tErr := s.parsedUnit(fp)
		if tErr != nil {
			continue
		}
		if includeDeclaration {
			for _, pkgDecl := range u.effectivePackages() {
				if pkgDecl.HasName && pkgDecl.Name == pkg {
					out = append(out, Location{
						File:     fp,
						Span:     pkgDecl.DeclSpan,
						NameSpan: pkgDecl.NameSpan,
					})
				}
			}
		}
		for _, ref := range s.collectFileReferences(fp, u.tree, allRes) {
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
			if !refMatchesSymbolFile(sym, ref.definingFile) {
				continue
			}
			if isGroup {
				if matchesGroupTarget(msgFull, fldFull, ref.targetFullName, ref.targetKind) {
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
				if !matchesSymbolTarget(sym, ref.targetKind, ref.targetEnumParent) {
					continue
				}
				out = append(out, Location{
					File:     fp,
					Span:     ref.refSpan,
					NameSpan: ref.identSpan,
				})
			} else if canHaveScopedChildRefs(sym, false) {
				if subSp, ok := matchParentMessagePrefixSpan(ref, wantFull); ok {
					out = append(out, Location{
						File:     fp,
						Span:     ref.refSpan,
						NameSpan: subSp,
					})
				}
			}
		}
	}
	sortLocations(out)
	return dedupLocations(out)
}

func matchesSymbolTarget(sym *SymbolInfo, candKind compile.SymbolKind, candEnumParent protoreflect.FullName) bool {
	if sym == nil {
		return true
	}
	if sym.Kind != 0 && candKind != 0 && sym.Kind != candKind {
		return false
	}
	if sym.Kind == compile.SymbolEnumValue && sym.EnumParent != "" && candEnumParent != "" {
		return candEnumParent == sym.EnumParent
	}
	return true
}

func canHaveScopedChildRefs(sym *SymbolInfo, isGroup bool) bool {
	if isGroup || sym == nil || sym.Kind == 0 {
		return true
	}
	return sym.Kind == compile.SymbolMessage
}

func matchesGroupMsgTarget(msgFull, candFull protoreflect.FullName, candKind compile.SymbolKind) bool {
	return candFull == msgFull && (candKind == 0 || candKind == compile.SymbolMessage)
}

func matchesGroupFldTarget(fldFull, candFull protoreflect.FullName, candKind compile.SymbolKind) bool {
	return candFull == fldFull && (candKind == 0 || candKind == compile.SymbolField || candKind == compile.SymbolExtension)
}

func matchesGroupTarget(msgFull, fldFull, candFull protoreflect.FullName, candKind compile.SymbolKind) bool {
	return matchesGroupMsgTarget(msgFull, candFull, candKind) || matchesGroupFldTarget(fldFull, candFull, candKind)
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
	for _, imp := range u.effectiveImports() {
		if imp.modifier == syntax.ImportPublic || !imp.hasPath || imp.unquotedPath == "" {
			continue
		}
		depPath := imp.unquotedPath
		if !s.Exists(depPath) {
			if _, ok := s.prebuiltDescriptor(depPath); !ok {
				continue
			}
		}
		if s.fileDeclaresPublicImport(depPath, compRes) {
			continue
		}
		if !syms.IsFileUsed(path, depPath) {
			pathSpan := imp.declSpan
			if imp.pathSpan != (span.Span{}) {
				pathSpan = imp.pathSpan
			}
			out = append(out, UnusedImport{
				ImportPath: depPath,
				Span:       imp.declSpan,
				PathSpan:   pathSpan,
			})
		}
	}
	return out, nil
}

func (s *Snapshot) fileDeclaresPublicImport(depPath string, compRes *compile.Result) bool {
	if imps, err := s.effectiveImports(depPath); err == nil {
		for _, imp := range imps {
			if imp.modifier == syntax.ImportPublic {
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
	if pkg == "" {
		return false
	}
	wkts := getCanonicalWKTPkgs()
	if wkts.exactOrPrefix[pkg] {
		return true
	}
	for p := pkg.Parent(); p != ""; p = p.Parent() {
		if wkts.fullPkgs[p] {
			return true
		}
	}
	return false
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
	u, err := s.parsedUnit(sym.File)
	if err != nil || u == nil {
		if sym.Kind != 0 && sym.Kind != compile.SymbolMessage && sym.Kind != compile.SymbolField && sym.Kind != compile.SymbolExtension {
			return "", "", false
		}
		var fileFD protoreflect.FileDescriptor
		if preDF, ok := s.prebuiltDescriptor(sym.File); ok && preDF != nil {
			fileFD = preDF
		} else if s.isUnshadowedCanonicalWKT(sym.File) {
			if wf, ok := wkt.Lookup(sym.File); ok {
				fileFD = wf
			}
		}
		if fileFD != nil {
			for _, d := range descriptor.ResolveDescriptorsInFiles([]protoreflect.FileDescriptor{fileFD}, sym.FullName) {
				if sym.Kind != 0 && descriptorToSymbolKind(d, 0) != sym.Kind {
					continue
				}
				if fd, isFld := d.(protoreflect.FieldDescriptor); isFld && isProto2GroupField(fd) {
					return fd.Message().FullName(), fd.FullName(), true
				}
				if md, isMsg := d.(protoreflect.MessageDescriptor); isMsg {
					if grpFld, found := findParentGroupField(md); found {
						return md.FullName(), grpFld, true
					}
				}
			}
		}
		return "", "", false
	}
	if u.tree == nil {
		return "", "", false
	}
	tok, ok := u.tree.Root().TokenAtOffset(sym.NameSpan.Start)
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
	return descriptor.JoinFullName(sym.Parent, capName), descriptor.JoinFullName(sym.Parent, strings.ToLower(capName)), true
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
	hintEnumParent protoreflect.FullName,
	compRes *compile.Result,
) *SymbolInfo {
	return s.lookupSymbolInfoInFile("", fullName, fallbackKind, hintEnumParent, compRes)
}

func (s *Snapshot) lookupSymbolInfoInFile(
	hintFile string,
	fullName protoreflect.FullName,
	fallbackKind compile.SymbolKind,
	hintEnumParent protoreflect.FullName,
	compRes *compile.Result,
) *SymbolInfo {
	if fullName == "" {
		return nil
	}
	acceptSym := func(sym compile.Symbol) bool {
		if sym.IsSynthetic || sym.Kind.IsPackage() {
			return false
		}
		if hintFile != "" && sym.File != "" && sym.File != hintFile {
			return false
		}
		if fallbackKind != 0 && sym.Kind != fallbackKind {
			return false
		}
		if fallbackKind == compile.SymbolEnumValue && hintEnumParent != "" && sym.EnumParent != hintEnumParent {
			return false
		}
		return true
	}
	buildFromSym := func(sym compile.Symbol) *SymbolInfo {
		declSpan, nameSpan := sym.Span, sym.NameSpan
		if curDecl, curName, cOK := s.currentDeclSpans(sym.File, sym.FullName, sym.Kind, sym.EnumParent, sym.NameSpan); cOK {
			declSpan, nameSpan = curDecl, curName
		}
		return s.buildSymbolInfo(sym.FullName, sym.Name, sym.Parent, sym.EnumParent, sym.Kind, sym.File, declSpan, nameSpan)
	}
	if compRes != nil && compRes.Symbols() != nil {
		if fallbackKind == compile.SymbolEnumValue && hintEnumParent != "" {
			if sym, ok := compRes.Symbols().LookupEnumValueInFile(hintFile, hintEnumParent, string(fullName.Name())); ok && !sym.IsSynthetic {
				return buildFromSym(sym)
			}
		}
		if hintFile != "" {
			if sym, ok := compRes.Symbols().LookupInFile(hintFile, fullName); ok && acceptSym(sym) {
				return buildFromSym(sym)
			}
		}
		if sym, ok := compRes.Symbols().LookupByFullName(fullName); ok && acceptSym(sym) {
			return buildFromSym(sym)
		}
		for _, sym := range compRes.Symbols().SymbolsAt(fullName) {
			if acceptSym(sym) {
				return buildFromSym(sym)
			}
		}
	}
	// Fallback: search active (non-shadowed) pre-materialized Descriptors and WKT
	// DescriptorSet (e.g. descriptor.proto built-in options or prebuilt .binpb types
	// on broken buffers).
	var desc protoreflect.Descriptor
	if hintFile != "" {
		if preDF, ok := s.prebuiltDescriptor(hintFile); ok {
			for _, cand := range descriptor.ResolveDescriptorsInFiles([]protoreflect.FileDescriptor{preDF}, fullName) {
				if isUnauthoredSyntheticDescriptor(cand) {
					continue
				}
				if fallbackKind != 0 && descriptorToSymbolKind(cand, 0) != fallbackKind {
					continue
				}
				if fallbackKind == compile.SymbolEnumValue && hintEnumParent != "" {
					if ev, isEV := cand.(protoreflect.EnumValueDescriptor); !isEV || ev.Parent().FullName() != hintEnumParent {
						continue
					}
				}
				desc = cand
				break
			}
		}
	}
	if desc == nil && fallbackKind == compile.SymbolEnumValue && hintEnumParent != "" {
		if edDesc, ok := s.findMatchingFallbackDescriptor(hintEnumParent, func(d protoreflect.Descriptor) bool {
			_, isEnum := d.(protoreflect.EnumDescriptor)
			return isEnum && d.ParentFile() != nil && (hintFile == "" || d.ParentFile().Path() == hintFile)
		}); ok {
			if ed := edDesc.(protoreflect.EnumDescriptor); ed != nil {
				if ev := ed.Values().ByName(fullName.Name()); ev != nil {
					desc = ev
				}
			}
		}
	}
	if desc == nil {
		if d, ok := s.findMatchingFallbackDescriptor(fullName, func(d protoreflect.Descriptor) bool {
			if isUnauthoredSyntheticDescriptor(d) || d.ParentFile() == nil || (hintFile != "" && d.ParentFile().Path() != hintFile) {
				return false
			}
			if fallbackKind != 0 && descriptorToSymbolKind(d, 0) != fallbackKind {
				return false
			}
			if fallbackKind == compile.SymbolEnumValue && hintEnumParent != "" {
				ev, isEV := d.(protoreflect.EnumValueDescriptor)
				return isEV && ev.Parent().FullName() == hintEnumParent
			}
			return true
		}); ok {
			desc = d
		}
	}
	if desc != nil {
		depFile := desc.ParentFile().Path()
		kind := descriptorToSymbolKind(desc, fallbackKind)
		var enumParent protoreflect.FullName
		parent := fullName.Parent()
		if ev, ok := desc.(protoreflect.EnumValueDescriptor); ok {
			enumParent = ev.Parent().FullName()
		}
		var declSpan, nameSpan span.Span
		if curDecl, curName, ok := s.currentDeclSpans(depFile, fullName, kind, enumParent, span.Span{}); ok {
			declSpan, nameSpan = curDecl, curName
		}
		return s.buildSymbolInfo(fullName, string(desc.Name()), parent, enumParent, kind, depFile, declSpan, nameSpan)
	}
	if hintFile != "" {
		if u, uErr := s.parsedUnit(hintFile); uErr == nil && u != nil {
			if d, ok := u.matchDeclaration(fullName, fallbackKind, hintEnumParent, span.Span{}); ok {
				return s.buildSymbolInfo(d.fullName, d.name, d.parent, d.enumParent, d.kind, hintFile, d.span, d.nameSpan)
			}
		}
	}
	return nil
}

func (s *Snapshot) currentDeclSpans(
	file string,
	fullName protoreflect.FullName,
	kind compile.SymbolKind,
	enumParent protoreflect.FullName,
	hintNameSpan span.Span,
) (span.Span, span.Span, bool) {
	u, err := s.parsedUnit(file)
	if err != nil || u == nil {
		return span.Span{}, span.Span{}, false
	}
	d, ok := u.matchDeclaration(fullName, kind, enumParent, hintNameSpan)
	if !ok {
		return span.Span{}, span.Span{}, false
	}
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
	p, ok := tok.Parent()
	if !ok {
		return func(func(cst.Node) bool) {}
	}
	return p.Ancestors()
}

func containsSpan(outer, inner span.Span) bool {
	return inner.Start >= outer.Start && inner.End <= outer.End
}

func (s *Snapshot) cachedFilePackage(file string) (protoreflect.FullName, bool) {
	if s == nil {
		return "", false
	}
	u, err := s.parsedUnit(file)
	if err != nil || u == nil {
		return "", false
	}
	return u.effectivePackage(), true
}

func filePackage(tree *syntax.Tree) protoreflect.FullName {
	return compile.EffectivePackage(tree)
}

func (s *Snapshot) definingPackageOfFile(file string, compRes *compile.Result) protoreflect.FullName {
	if file == "" {
		return ""
	}
	if pkg, ok := s.cachedFilePackage(file); ok {
		return pkg
	}
	if compRes != nil && compRes.Set() != nil {
		if df, ok := compRes.Set().FileByPath(file); ok {
			return df.Package()
		}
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

func effectiveSyntaxOrEditionSpan(tree *syntax.Tree) (span.Span, bool) {
	if tree == nil {
		return span.Span{}, false
	}
	var declNode cst.Node
	hasValue := false
	if syn, ok := tree.View().Syntax(); ok {
		declNode = syn.Node()
		_, hasValue = syn.Value()
	} else if ed, ok := tree.View().Edition(); ok {
		declNode = ed.Node()
		_, hasValue = ed.Value()
	} else {
		return span.Span{}, false
	}
	if hasValue {
		return declNode.Span(), true
	}
	sp := declNode.Span()
	var prev cst.Token
	hasPrev := false
	for tok := range declNode.Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		if hasPrev && hasNewlineBetweenAdjacentTokens(prev, tok) {
			break
		}
		sp.End = tok.Span().End
		prev = tok
		hasPrev = true
		if tok.Kind() == token.KindSymbol && tok.Text() == ";" {
			break
		}
	}
	return sp, true
}

func fileHeaderSpan(tree *syntax.Tree) span.Span {
	if tree == nil {
		return span.Span{}
	}
	if hdrSp, ok := effectiveSyntaxOrEditionSpan(tree); ok {
		return hdrSp
	}
	var pkgSp span.Span
	foundPkgSp := false
	compile.ForEachPackage(tree, func(pkg compile.PackageVisit) {
		if !foundPkgSp {
			pkgSp = pkg.DeclSpan
			foundPkgSp = true
		}
	})
	if foundPkgSp {
		return pkgSp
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
