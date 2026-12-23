package workspace

import (
	"errors"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// refSlotKind classifies the grammatical reference slot being resolved across
// an import closure so cross-kind duplicate declarations rebind strictly to a
// symbol kind accepted by that slot.
type refSlotKind uint8

const (
	refSlotType refSlotKind = iota + 1
	refSlotMessage
	refSlotEnum
	refSlotExtension
)

func slotAcceptsSymbolKind(slot refSlotKind, kind compile.SymbolKind) bool {
	switch slot {
	case refSlotType:
		return kind.IsType()
	case refSlotMessage:
		return kind == compile.SymbolMessage
	case refSlotEnum:
		return kind == compile.SymbolEnum
	case refSlotExtension:
		return kind == compile.SymbolExtension
	default:
		return false
	}
}

func isTopLevelFeaturesOptionName(oname syntax.OptionName) bool {
	for part := range oname.Parts() {
		return !part.IsExtension() && part.Text() == "features"
	}
	return false
}

// isUnauthoredSyntheticDescriptor reports whether d is a compiler-synthesized
// MapEntry message, MapEntry key/value field, or proto3_optional synthetic
// oneof rather than an explicitly authored source declaration. When d belongs
// to a CST-backed *descriptor.File, explicit proto2 `option map_entry = true`
// declarations carry a non-zero CST node and are preserved as authored.
func isUnauthoredSyntheticDescriptor(d protoreflect.Descriptor) bool {
	if d == nil {
		return false
	}
	if od, ok := d.(protoreflect.OneofDescriptor); ok {
		return od.IsSynthetic()
	}
	if df, ok := d.ParentFile().(*descriptor.File); ok && df != nil && !df.Meta().Node.IsZero() {
		switch x := d.(type) {
		case *descriptor.Message:
			return x.IsMapEntry() && x.Meta().Node.IsZero()
		case *descriptor.Field:
			if x.IsExtension() {
				return false
			}
			pm, ok := x.ContainingMessage().(*descriptor.Message)
			return ok && pm != nil && pm.IsMapEntry() && pm.Meta().Node.IsZero() && x.Meta().Node.IsZero()
		default:
			return false
		}
	}
	switch x := d.(type) {
	case protoreflect.MessageDescriptor:
		return x.IsMapEntry()
	case protoreflect.FieldDescriptor:
		return !x.IsExtension() && x.ContainingMessage() != nil && x.ContainingMessage().IsMapEntry()
	default:
		return false
	}
}

func isNonSyntheticDescriptorDeprecated(d protoreflect.Descriptor) bool {
	return d != nil && !isUnauthoredSyntheticDescriptor(d) && isDescriptorDeprecated(d)
}

func isDescriptorDeprecated(d protoreflect.Descriptor) bool {
	if d == nil {
		return false
	}
	switch opts := d.Options().(type) {
	case *descriptorpb.FileOptions:
		return opts.GetDeprecated()
	case *descriptorpb.MessageOptions:
		return opts.GetDeprecated()
	case *descriptorpb.FieldOptions:
		return opts.GetDeprecated()
	case *descriptorpb.EnumOptions:
		return opts.GetDeprecated()
	case *descriptorpb.EnumValueOptions:
		return opts.GetDeprecated()
	case *descriptorpb.ServiceOptions:
		return opts.GetDeprecated()
	case *descriptorpb.MethodOptions:
		return opts.GetDeprecated()
	default:
		return false
	}
}

func isInternalMetadataWKT(path string) bool {
	if path == "google/protobuf/descriptor.proto" || path == "google/protobuf/compiler/plugin.proto" {
		return true
	}
	return strings.HasPrefix(path, "google/protobuf/") && strings.HasSuffix(path, "_features.proto")
}

func treeHasTopLevelFeaturesOption(tree *syntax.Tree) bool {
	if tree == nil || !edition.FromSyntaxMode(tree.Mode()).IsEditions() {
		return false
	}
	for ch := range tree.Root().ChildNodes() {
		if ch.Kind() != cst.KindOptionDecl {
			continue
		}
		od, _ := syntax.CastOptionDecl(ch)
		if oname, ok := od.Name(); ok && isTopLevelFeaturesOptionName(oname) {
			return true
		}
	}
	return false
}

func (s *Snapshot) compiledFeaturesDescriptor(depPath string, depTree *syntax.Tree) *descriptor.File {
	if s == nil || depPath == "" {
		return nil
	}
	checkTree := depTree
	if u, err := s.parsedUnit(depPath); err == nil && u != nil && u.tree != nil {
		checkTree = u.tree
	}
	if !treeHasTopLevelFeaturesOption(checkTree) {
		return nil
	}
	res, _, _ := s.compileInternal([]string{depPath}, CompileOptions{
		IncludeImports: false,
		Partial:        true,
	})
	if res == nil || res.Set() == nil {
		return nil
	}
	fd, _ := res.Set().FileByPath(depPath)
	return fd
}

func (s *Snapshot) isTypeDescriptorVisibleToCaller(callerFile, defFile string, d protoreflect.Descriptor, kind compile.SymbolKind) bool {
	if d == nil {
		return false
	}
	if s != nil {
		if u, err := s.parsedUnit(defFile); err == nil && u != nil && u.tree != nil {
			decls, indices := u.declarationIndices(d.FullName())
			if len(indices) == 0 || decls[indices[0]].kind != kind {
				return false
			}
		}
	}
	if callerFile != "" && defFile != callerFile {
		switch x := d.(type) {
		case *descriptor.Message:
			if x.EffectiveVisibility() == descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
				return false
			}
		case *descriptor.Enum:
			if x.EffectiveVisibility() == descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
				return false
			}
		}
	}
	return true
}

func (s *Snapshot) directOptionImports(filePath string, tree *syntax.Tree) map[string]bool {
	out := make(map[string]bool)
	var imps []importVisit
	if s != nil {
		if u, err := s.parsedUnit(filePath); err == nil && u != nil && u.tree == tree {
			imps = u.effectiveImports()
		}
	}
	if imps == nil {
		imps = collectImports(tree)
	}
	for _, imp := range imps {
		if imp.modifier == syntax.ImportOption && imp.hasPath && imp.unquotedPath != "" {
			out[imp.unquotedPath] = true
		}
	}
	return out
}

func isCSTCrossFileVisibleWithDesc(n cst.Node, tree *syntax.Tree, fd protoreflect.FileDescriptor) bool {
	if df, ok := fd.(*descriptor.File); ok && df != nil {
		var vis syntax.VisibilityKind
		switch n.Kind() {
		case cst.KindMessageDecl:
			md, _ := syntax.CastMessageDecl(n)
			vis = md.Visibility()
		case cst.KindEnumDecl:
			ed, _ := syntax.CastEnumDecl(n)
			vis = ed.Visibility()
		}
		explicitVis := descriptorpb.SymbolVisibility_VISIBILITY_UNSET
		switch vis {
		case syntax.VisibilityLocal:
			explicitVis = descriptorpb.SymbolVisibility_VISIBILITY_LOCAL
		case syntax.VisibilityExport:
			explicitVis = descriptorpb.SymbolVisibility_VISIBILITY_EXPORT
		}
		p, pOK := n.Parent()
		isNested := pOK && p.Kind() != cst.KindFile
		return edition.EffectiveVisibility(explicitVis, isNested, edition.EffectiveDefaultVisibility(df.ResolvedFeatures())) != descriptorpb.SymbolVisibility_VISIBILITY_LOCAL
	}
	return isCSTCrossFileVisible(n, tree)
}

func (s *Snapshot) isCSTDeclVisibleToCaller(
	callerFile, defFile string,
	d cstDeclEntry,
	tree *syntax.Tree,
	compRes *compile.Result,
) bool {
	if callerFile == "" || defFile == "" || callerFile == defFile {
		return true
	}
	var fd protoreflect.FileDescriptor
	if compRes != nil && compRes.Set() != nil {
		fd, _ = compRes.Set().FileByPath(defFile)
	}
	if fd == nil {
		if preDF, ok := s.prebuiltDescriptor(defFile); ok {
			fd = preDF
		}
	}
	if fd == nil && s != nil {
		fd = s.compiledFeaturesDescriptor(defFile, tree)
	}
	switch d.kind {
	case compile.SymbolMessage, compile.SymbolEnum:
		return isCSTCrossFileVisibleWithDesc(d.node, tree, fd)
	default:
		return true
	}
}

func isCSTCrossFileVisible(n cst.Node, tree *syntax.Tree) bool {
	return !isCSTLocalDecl(n, tree)
}

func isCSTLocalDecl(n cst.Node, tree *syntax.Tree) bool {
	var vis syntax.VisibilityKind
	switch n.Kind() {
	case cst.KindMessageDecl:
		md, _ := syntax.CastMessageDecl(n)
		vis = md.Visibility()
	case cst.KindEnumDecl:
		ed, _ := syntax.CastEnumDecl(n)
		vis = ed.Visibility()
	}
	if vis == syntax.VisibilityLocal {
		return true
	}
	if vis == syntax.VisibilityExport {
		return false
	}
	if tree == nil {
		return false
	}
	ed := edition.FromSyntaxMode(tree.Mode())
	if !ed.IsEditions() {
		return false
	}
	if ed >= edition.Edition2026 {
		return true
	}
	if ed == edition.Edition2024 {
		if p, pOK := n.Parent(); pOK && p.Kind() != cst.KindFile {
			return true
		}
	}
	return false
}

func (s *Snapshot) isCrossFileVisibleExtension(xd protoreflect.FieldDescriptor, definingFile, callerFile string) bool {
	if definingFile == callerFile {
		return true
	}
	if md, ok := xd.Parent().(protoreflect.MessageDescriptor); ok {
		return s.isTypeDescriptorVisibleToCaller(callerFile, definingFile, md, compile.SymbolMessage)
	}
	return true
}

type importGraphNode struct {
	path     string
	unit     *parsedUnit
	prebuilt *descriptor.File
	err      error
}

func (n importGraphNode) forEachImport(fn func(depPath string, mod syntax.ImportModifier)) {
	if n.unit != nil {
		for _, imp := range n.unit.summary.Imports() {
			fn(imp.Path, imp.Modifier)
		}
		return
	}
	if n.prebuilt != nil {
		imps := n.prebuilt.Imports()
		for i := range imps.Len() {
			imp := imps.Get(i)
			mod := syntax.ImportNone
			if imp.IsPublic {
				mod = syntax.ImportPublic
			}
			fn(imp.Path(), mod)
		}
		optImps := n.prebuilt.OptionImports()
		for i := range optImps.Len() {
			fn(optImps.Get(i).Path(), syntax.ImportOption)
		}
	}
}

func (s *Snapshot) resolveImportNode(p string) importGraphNode {
	if err := source.ValidatePath(p); err != nil {
		return importGraphNode{path: p, err: err}
	}
	u, err := s.parsedUnit(p)
	if err == nil {
		return importGraphNode{path: p, unit: u}
	}
	if errors.Is(err, source.ErrNotFound) {
		if df, ok := s.prebuiltDescriptor(p); ok {
			return importGraphNode{path: p, prebuilt: df}
		}
	}
	return importGraphNode{path: p, err: err}
}

func (s *Snapshot) walkImportClosure(
	roots []string,
	followEdge func(parent importGraphNode, depPath string, mod syntax.ImportModifier) bool,
	visit func(node importGraphNode) bool,
) {
	visited := make(map[string]bool)
	stopped := false
	var step func(p string)
	step = func(p string) {
		if stopped || visited[p] {
			return
		}
		visited[p] = true
		node := s.resolveImportNode(p)
		if !visit(node) {
			stopped = true
			return
		}
		node.forEachImport(func(depPath string, mod syntax.ImportModifier) {
			if !stopped && followEdge(node, depPath, mod) {
				step(depPath)
			}
		})
	}
	for _, r := range roots {
		step(r)
	}
}

// computeCSTImportClosures computes separate transitive runtime and option
// import closures from CST import declarations, propagating only `import public`
// transitively and keeping `import option` strictly isolated in optDeps.
func computeCSTImportClosures(filePath string, tree *syntax.Tree, s *Snapshot) (rtDeps, optDeps map[string]bool) {
	rtDeps = map[string]bool{filePath: true}
	optDeps = make(map[string]bool)
	if tree == nil || s == nil {
		return rtDeps, optDeps
	}

	var imps []importVisit
	if u, err := s.parsedUnit(filePath); err == nil && u != nil && u.tree == tree {
		imps = u.effectiveImports()
	} else {
		imps = collectImports(tree)
	}

	var rtRoots, optRoots []string
	for _, imp := range imps {
		if !imp.hasPath {
			continue
		}
		if imp.modifier == syntax.ImportOption {
			optRoots = append(optRoots, imp.unquotedPath)
		} else {
			rtRoots = append(rtRoots, imp.unquotedPath)
		}
	}

	addPublicClosure := func(dst map[string]bool, roots []string) {
		s.walkImportClosure(
			roots,
			func(_ importGraphNode, _ string, mod syntax.ImportModifier) bool {
				return mod == syntax.ImportPublic
			},
			func(node importGraphNode) bool {
				if node.unit != nil || node.prebuilt != nil {
					dst[node.path] = true
				}
				return true
			},
		)
	}

	addPublicClosure(rtDeps, rtRoots)
	addPublicClosure(optDeps, optRoots)
	return rtDeps, optDeps
}

func sortedImportedClosurePaths(selfPath string, rtDeps, optDeps map[string]bool) []string {
	var importedOrder []string
	for p := range rtDeps {
		if p != "" && p != selfPath {
			importedOrder = append(importedOrder, p)
		}
	}
	for p := range optDeps {
		if p != "" && p != selfPath && !rtDeps[p] {
			importedOrder = append(importedOrder, p)
		}
	}
	slices.Sort(importedOrder)
	return importedOrder
}

func (s *Snapshot) forEachVisibleCSTDeclaration(
	callerFile, defFile string,
	fullName protoreflect.FullName,
	wantKind compile.SymbolKind,
	wantEnumParent protoreflect.FullName,
	compRes *compile.Result,
	fn func(cstDeclEntry) bool,
) bool {
	if s == nil || defFile == "" || fullName == "" {
		return false
	}
	u, err := s.parsedUnit(defFile)
	if err != nil || u == nil {
		return false
	}
	decls, indices := u.declarationIndices(fullName)
	matched := false
	for _, idx := range indices {
		d := decls[idx]
		if wantKind != 0 && d.kind != wantKind {
			continue
		}
		if wantEnumParent != "" && d.enumParent != wantEnumParent {
			continue
		}
		if callerFile != "" && !s.isCSTDeclVisibleToCaller(callerFile, defFile, d, u.tree, compRes) {
			continue
		}
		matched = true
		if fn == nil || !fn(d) {
			return true
		}
	}
	return matched
}

func (s *Snapshot) fileDeclaresVisibleKind(
	callerFile, defFile string,
	fullName protoreflect.FullName,
	wantKind compile.SymbolKind,
	compRes *compile.Result,
) bool {
	return s.forEachVisibleCSTDeclaration(callerFile, defFile, fullName, wantKind, "", compRes, nil)
}

func (s *Snapshot) fileHasVisibleKind(
	callerFile, defFile string,
	candFull protoreflect.FullName,
	wantKind compile.SymbolKind,
	enforceVisibility bool,
	compRes *compile.Result,
) bool {
	if s == nil || defFile == "" || candFull == "" || wantKind == 0 {
		return false
	}
	visCaller := ""
	if enforceVisibility {
		visCaller = callerFile
	}
	if s.Exists(defFile) {
		return s.fileDeclaresVisibleKind(visCaller, defFile, candFull, wantKind, compRes)
	}
	fd := s.importedFileDescriptorForCompletion(defFile, compRes)
	if fd == nil {
		return false
	}
	switch wantKind {
	case compile.SymbolMessage:
		md := descriptor.FindMessageInFile(fd, candFull)
		return md != nil && !md.IsMapEntry() && (!enforceVisibility || s.isTypeDescriptorVisibleToCaller(callerFile, defFile, md, compile.SymbolMessage))
	case compile.SymbolEnum:
		ed := descriptor.FindEnumInFile(fd, candFull)
		return ed != nil && (!enforceVisibility || s.isTypeDescriptorVisibleToCaller(callerFile, defFile, ed, compile.SymbolEnum))
	case compile.SymbolExtension:
		return descriptor.FindExtensionInFile(fd, candFull) != nil
	default:
		return false
	}
}

func (s *Snapshot) findVisibleKindInClosure(
	callerFile, preferred string,
	candFull protoreflect.FullName,
	wantKind compile.SymbolKind,
	rtDeps, optDeps map[string]bool,
	allowOptionClosure bool,
	compRes *compile.Result,
) (string, bool) {
	return s.findKindInClosure(callerFile, preferred, candFull, wantKind, rtDeps, optDeps, allowOptionClosure, true, compRes)
}

func (s *Snapshot) findKindInClosure(
	callerFile, preferred string,
	candFull protoreflect.FullName,
	wantKind compile.SymbolKind,
	rtDeps, optDeps map[string]bool,
	allowOptionClosure bool,
	enforceVisibility bool,
	compRes *compile.Result,
) (string, bool) {
	if s == nil || candFull == "" || wantKind == 0 {
		return "", false
	}
	inClosure := func(p string) bool {
		if p == "" {
			return false
		}
		return p == callerFile || rtDeps[p] || (allowOptionClosure && optDeps[p])
	}
	if inClosure(preferred) && s.fileHasVisibleKind(callerFile, preferred, candFull, wantKind, enforceVisibility, compRes) {
		return preferred, true
	}
	if callerFile != "" && callerFile != preferred && s.fileHasVisibleKind(callerFile, callerFile, candFull, wantKind, enforceVisibility, compRes) {
		return callerFile, true
	}
	var closurePaths []string
	if allowOptionClosure {
		closurePaths = sortedImportedClosurePaths(callerFile, rtDeps, optDeps)
	} else {
		closurePaths = sortedImportedClosurePaths(callerFile, rtDeps, nil)
	}
	for _, p := range closurePaths {
		if p != preferred && s.fileHasVisibleKind(callerFile, p, candFull, wantKind, enforceVisibility, compRes) {
			return p, true
		}
	}
	return "", false
}

func (s *Snapshot) findVisibleTypeInClosure(
	callerFile, preferred string,
	candFull protoreflect.FullName,
	rtDeps map[string]bool,
	compRes *compile.Result,
) (compile.SymbolKind, string, bool) {
	if s == nil || candFull == "" {
		return 0, "", false
	}
	fileFirstVisibleType := func(p string) (compile.SymbolKind, bool) {
		if p == "" {
			return 0, false
		}
		if s.Exists(p) {
			var found compile.SymbolKind
			s.forEachVisibleCSTDeclaration(callerFile, p, candFull, 0, "", compRes, func(d cstDeclEntry) bool {
				if slotAcceptsSymbolKind(refSlotType, d.kind) {
					found = d.kind
					return false
				}
				return true
			})
			return found, found != 0
		}
		fd := s.importedFileDescriptorForCompletion(p, compRes)
		if fd == nil {
			return 0, false
		}
		if md := descriptor.FindMessageInFile(fd, candFull); md != nil && !md.IsMapEntry() &&
			s.isTypeDescriptorVisibleToCaller(callerFile, p, md, compile.SymbolMessage) {
			return compile.SymbolMessage, true
		}
		if ed := descriptor.FindEnumInFile(fd, candFull); ed != nil &&
			s.isTypeDescriptorVisibleToCaller(callerFile, p, ed, compile.SymbolEnum) {
			return compile.SymbolEnum, true
		}
		return 0, false
	}
	if preferred != "" && (preferred == callerFile || rtDeps[preferred]) {
		if k, ok := fileFirstVisibleType(preferred); ok {
			return k, preferred, true
		}
	}
	if callerFile != "" && callerFile != preferred {
		if k, ok := fileFirstVisibleType(callerFile); ok {
			return k, callerFile, true
		}
	}
	for _, p := range sortedImportedClosurePaths(callerFile, rtDeps, nil) {
		if p != preferred {
			if k, ok := fileFirstVisibleType(p); ok {
				return k, p, true
			}
		}
	}
	return 0, "", false
}

func (s *Snapshot) resolveExtensionSlotRef(
	filePath string,
	rtDeps, optDeps map[string]bool,
	rawName string,
	anchor protoreflect.FullName,
	compRes *compile.Result,
) (fullName protoreflect.FullName, kind compile.SymbolKind, defFile string, ok bool) {
	if compRes == nil || compRes.Symbols() == nil || rawName == "" {
		return "", 0, "", false
	}
	res := compRes.Symbols().Resolve(filePath, rtDeps, optDeps, rawName, anchor, compile.LookupAll, true)
	if res.Status == compile.LookupOK && res.Symbol != nil {
		k := res.Symbol.Kind
		def := res.Symbol.File
		if !slotAcceptsSymbolKind(refSlotExtension, k) {
			if extFile, found := s.findVisibleKindInClosure(filePath, def, res.Symbol.FullName, compile.SymbolExtension, rtDeps, optDeps, true, compRes); found {
				k = compile.SymbolExtension
				def = extFile
			}
		}
		return res.Symbol.FullName, k, def, true
	}
	if res.Status == compile.LookupNotImported {
		candFull := res.ResolvedName
		if candFull == "" && res.Unimported != nil {
			candFull = res.Unimported.FullName
		}
		var preferred string
		if res.Unimported != nil {
			preferred = res.Unimported.File
		}
		if candFull != "" {
			if extFile, found := s.findVisibleKindInClosure(filePath, preferred, candFull, compile.SymbolExtension, rtDeps, optDeps, true, compRes); found {
				return candFull, compile.SymbolExtension, extFile, true
			}
		}
	}
	return "", 0, "", false
}

func (s *Snapshot) findMatchingFallbackDescriptor(
	fullName protoreflect.FullName,
	accept func(protoreflect.Descriptor) bool,
) (protoreflect.Descriptor, bool) {
	if s == nil || s.ws == nil {
		return nil, false
	}
	okDesc := func(d protoreflect.Descriptor) bool {
		return d != nil && (accept == nil || accept(d))
	}
	if s.ws.descriptors != nil {
		if d, err := s.ws.descriptors.FindDescriptorByName(fullName); err == nil && d != nil && d.ParentFile() != nil {
			if _, ok := s.prebuiltDescriptor(d.ParentFile().Path()); ok && okDesc(d) {
				return d, true
			}
		}
		for _, df := range s.activePrebuiltDescriptors() {
			for _, cand := range descriptor.ResolveDescriptorsInFiles([]protoreflect.FileDescriptor{df}, fullName) {
				if okDesc(cand) {
					return cand, true
				}
			}
		}
	}
	if s.ws.includeStd {
		if d, err := wkt.DescriptorSet().FindDescriptorByName(fullName); err == nil && d != nil && d.ParentFile() != nil {
			if s.isUnshadowedCanonicalWKT(d.ParentFile().Path()) && okDesc(d) {
				return d, true
			}
		}
	}
	return nil, false
}

func (s *Snapshot) findMatchingFallbackExtension(
	fullName protoreflect.FullName,
	accept func(protoreflect.FieldDescriptor) bool,
) (protoreflect.FieldDescriptor, bool) {
	if s == nil || s.ws == nil {
		return nil, false
	}
	okExt := func(fd protoreflect.FieldDescriptor) bool {
		return fd != nil && fd.ParentFile() != nil && (accept == nil || accept(fd))
	}
	if s.ws.descriptors != nil {
		if xt, err := s.ws.descriptors.Types().FindExtensionByName(fullName); err == nil && xt != nil {
			fd := xt.TypeDescriptor()
			if fd != nil && fd.ParentFile() != nil {
				if _, ok := s.prebuiltDescriptor(fd.ParentFile().Path()); ok && okExt(fd) {
					return fd, true
				}
			}
		}
		for _, df := range s.activePrebuiltDescriptors() {
			if xd := descriptor.FindExtensionInFile(df, fullName); xd != nil && okExt(xd) {
				return xd, true
			}
		}
	}
	if s.ws.includeStd {
		if xt, err := wkt.DescriptorSet().Types().FindExtensionByName(fullName); err == nil && xt != nil {
			fd := xt.TypeDescriptor()
			if fd != nil && fd.ParentFile() != nil && s.isUnshadowedCanonicalWKT(fd.ParentFile().Path()) && okExt(fd) {
				return fd, true
			}
		}
	}
	return nil, false
}

func (s *Snapshot) hasShadowingFile(path string) bool {
	if s == nil || s.ws == nil || path == "" {
		return false
	}
	if s.isUnshadowedCanonicalWKT(path) {
		return false
	}
	if s.Exists(path) {
		return true
	}
	_, ok := s.prebuiltDescriptor(path)
	return ok
}

func (s *Snapshot) lookupOptionsMessageDescriptorForFile(
	filePath string,
	tree *syntax.Tree,
	msgFull protoreflect.FullName,
	compRes *compile.Result,
) protoreflect.MessageDescriptor {
	rtDeps, optDeps := computeCSTImportClosures(filePath, tree, s)
	return s.lookupOptionsMessageDescriptorInClosure(filePath, rtDeps, optDeps, msgFull, true, compRes)
}

func (s *Snapshot) lookupOptionsMessageDescriptorInClosure(
	filePath string,
	rtDeps, optDeps map[string]bool,
	msgFull protoreflect.FullName,
	allowShadowedWKT bool,
	compRes *compile.Result,
) protoreflect.MessageDescriptor {
	if msgFull == "" {
		return nil
	}
	if filePath != "" {
		if md := s.findMessageDescriptorInFile(filePath, msgFull, compRes); md != nil {
			return md
		}
	}
	for _, p := range sortedImportedClosurePaths(filePath, rtDeps, optDeps) {
		if md := s.findMessageDescriptorInFile(p, msgFull, compRes); md != nil {
			return md
		}
	}
	if d, err := wkt.DescriptorSet().FindDescriptorByName(msgFull); err == nil && d != nil {
		if md, ok := d.(protoreflect.MessageDescriptor); ok {
			if allowShadowedWKT || md.ParentFile() == nil || !s.hasShadowingFile(md.ParentFile().Path()) {
				return md
			}
		}
	}
	return nil
}

func (s *Snapshot) findMessageDescriptorInFile(defFile string, fullName protoreflect.FullName, compRes *compile.Result) protoreflect.MessageDescriptor {
	if defFile == "" || fullName == "" {
		return nil
	}
	fd := s.importedFileDescriptorForCompletion(defFile, compRes)
	if fd == nil {
		return nil
	}
	if md := descriptor.FindMessageInFile(fd, fullName); md != nil && !md.IsMapEntry() {
		return md
	}
	return nil
}

func (s *Snapshot) findExtensionFieldDescriptorInFile(defFile string, fullName protoreflect.FullName, compRes *compile.Result) protoreflect.FieldDescriptor {
	if defFile == "" || fullName == "" {
		return nil
	}
	fd := s.importedFileDescriptorForCompletion(defFile, compRes)
	if fd == nil {
		return nil
	}
	return descriptor.FindExtensionInFile(fd, fullName)
}

func (s *Snapshot) importedFileDescriptorForCompletion(p string, compRes *compile.Result) protoreflect.FileDescriptor {
	if p == "" {
		return nil
	}
	if compRes != nil && compRes.Set() != nil {
		if df, ok := compRes.Set().FileByPath(p); ok && df != nil && !df.IsPlaceholder() {
			return df
		}
	}
	if preDF, ok := s.prebuiltDescriptor(p); ok {
		return preDF
	}
	if s.isUnshadowedCanonicalWKT(p) {
		if wf, ok := wkt.Lookup(p); ok {
			return wf
		}
	}
	if s.IsReadOnly(p) && s.Exists(p) {
		if roRes, _, err := s.compileFilePartial(p); err == nil && roRes != nil && roRes.Set() != nil {
			if roDF, ok := roRes.Set().FileByPath(p); ok && roDF != nil && !roDF.IsPlaceholder() {
				return roDF
			}
		}
	}
	return nil
}

func (s *Snapshot) findVisibleMessageDescriptor(
	defFile string,
	callerFile string,
	rtDeps, optDeps map[string]bool,
	fullName protoreflect.FullName,
	compRes *compile.Result,
) protoreflect.MessageDescriptor {
	return s.findMessageDescriptorInClosure(defFile, callerFile, rtDeps, optDeps, fullName, true, compRes)
}

func (s *Snapshot) findMessageDescriptorInClosure(
	defFile string,
	callerFile string,
	rtDeps, optDeps map[string]bool,
	fullName protoreflect.FullName,
	enforceVisibility bool,
	compRes *compile.Result,
) protoreflect.MessageDescriptor {
	acceptMsg := func(md protoreflect.MessageDescriptor, p string, imported bool) bool {
		if md == nil || md.IsMapEntry() {
			return false
		}
		if (enforceVisibility || !imported) && callerFile != "" && p != "" && p != callerFile {
			if imported && s.Exists(p) {
				return s.fileDeclaresVisibleKind(callerFile, p, fullName, compile.SymbolMessage, compRes)
			}
			return s.isTypeDescriptorVisibleToCaller(callerFile, p, md, compile.SymbolMessage)
		}
		return true
	}
	findInFD := func(fd protoreflect.FileDescriptor, p string, imported bool) protoreflect.MessageDescriptor {
		if fd == nil {
			return nil
		}
		if md := descriptor.FindMessageInFile(fd, fullName); md != nil && acceptMsg(md, p, imported) {
			return md
		}
		return nil
	}

	if defFile != "" {
		return findInFD(s.importedFileDescriptorForCompletion(defFile, compRes), defFile, defFile == callerFile || rtDeps[defFile] || optDeps[defFile])
	}
	if callerFile != "" {
		if md := findInFD(s.importedFileDescriptorForCompletion(callerFile, compRes), callerFile, true); md != nil {
			return md
		}
	}
	for _, p := range sortedImportedClosurePaths(callerFile, rtDeps, optDeps) {
		if md := findInFD(s.importedFileDescriptorForCompletion(p, compRes), p, true); md != nil {
			return md
		}
	}

	// Unimported candidates: enforce cross-file visibility and !IsMapEntry on every candidate.
	if compRes != nil && compRes.Set() != nil {
		for _, df := range compRes.Set().Files() {
			p := df.Path()
			if p == callerFile || rtDeps[p] || optDeps[p] {
				continue
			}
			if md := findInFD(df, p, false); md != nil {
				return md
			}
		}
	}
	if d, ok := s.findMatchingFallbackDescriptor(fullName, func(d protoreflect.Descriptor) bool {
		md, isMsg := d.(protoreflect.MessageDescriptor)
		if !isMsg || d.ParentFile() == nil {
			return false
		}
		p := d.ParentFile().Path()
		return p != callerFile && !rtDeps[p] && !optDeps[p] && acceptMsg(md, p, false)
	}); ok {
		return d.(protoreflect.MessageDescriptor)
	}
	if s.ws == nil {
		return nil
	}
	for _, roFD := range s.readOnlyExtensionFiles() {
		if md := findInFD(roFD, roFD.Path(), false); md != nil {
			return md
		}
	}
	for _, roU := range s.ws.readOnlyUnits() {
		if !s.Exists(roU.path) {
			continue
		}
		for _, d := range roU.declarations() {
			if d.kind == compile.SymbolMessage && d.fullName == fullName {
				if roRes, _, err := s.compileFilePartial(roU.path); err == nil && roRes != nil && roRes.Set() != nil {
					if roDF, ok := roRes.Set().FileByPath(roU.path); ok {
						if md := findInFD(roDF, roU.path, false); md != nil {
							return md
						}
					}
				}
				break
			}
		}
	}
	return nil
}

func findMessageSetExtension(md protoreflect.MessageDescriptor, targetSet protoreflect.FullName) (protoreflect.FieldDescriptor, bool) {
	if md == nil || targetSet == "" {
		return nil, false
	}
	exts := md.Extensions()
	for i := range exts.Len() {
		xd := exts.Get(i)
		if xd.ContainingMessage() != nil &&
			xd.ContainingMessage().FullName() == targetSet &&
			xd.Kind() == protoreflect.MessageKind &&
			xd.Cardinality() == protoreflect.Optional &&
			xd.Message() != nil &&
			xd.Message().FullName() == md.FullName() {
			return xd, true
		}
	}
	return nil, false
}

func isMessageSetExtensionMessage(md protoreflect.MessageDescriptor, targetSet protoreflect.FullName) bool {
	_, ok := findMessageSetExtension(md, targetSet)
	return ok
}
