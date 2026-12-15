package workspace

import (
	"strings"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

const maxAnyOptionUnpackDepth = 64

func (s *Snapshot) prebuiltDescriptorReferencesPackage(
	df *descriptor.File,
	oldPkg protoreflect.FullName,
	allRes *compile.Result,
) bool {
	if df == nil || oldPkg == "" {
		return false
	}
	matched := false
	s.walkPrebuiltDescriptorReferences(df, allRes, func(_ protoreflect.FullName, refPkg protoreflect.FullName, _ string, refKind compile.SymbolKind, _ protoreflect.FullName) bool {
		if refPkg == oldPkg && refKind != compile.SymbolField && refKind != compile.SymbolEnumValue {
			matched = true
			return false
		}
		return true
	})
	return matched
}

type prebuiltClosureScope uint8

const (
	prebuiltScopeRuntime prebuiltClosureScope = iota
	prebuiltScopeOptionExt
	prebuiltScopeSchemaOnly
)

type prebuiltClosureInfo struct {
	files                []protoreflect.FileDescriptor
	runtimeFiles         []protoreflect.FileDescriptor
	byPath               map[string]protoreflect.FileDescriptor
	paths                map[string]bool
	optionExtPaths       map[string]bool
	runtimePaths         map[string]bool
	orderedPaths         []string
	hasMissingRuntimeDep bool
	hasMissingOptionDep  bool
	hasMissingSchemaDep  bool
}

func (s *Snapshot) prebuiltClosureFiles(df *descriptor.File, allRes *compile.Result) prebuiltClosureInfo {
	info := prebuiltClosureInfo{
		byPath:         make(map[string]protoreflect.FileDescriptor),
		paths:          make(map[string]bool),
		optionExtPaths: make(map[string]bool),
		runtimePaths:   make(map[string]bool),
	}
	if df == nil || df.IsPlaceholder() {
		return info
	}
	bestScope := make(map[string]prebuiltClosureScope)

	recordPath := func(p string, mode prebuiltClosureScope) {
		if p == "" {
			return
		}
		if !info.paths[p] {
			info.paths[p] = true
			info.orderedPaths = append(info.orderedPaths, p)
		}
		if mode <= prebuiltScopeOptionExt {
			info.optionExtPaths[p] = true
		}
		if mode == prebuiltScopeRuntime {
			info.runtimePaths[p] = true
		}
	}

	resolveByPath := func(p string) (protoreflect.FileDescriptor, bool) {
		if s.Exists(p) {
			if s.isUnshadowedCanonicalWKT(p) {
				if wf, ok := wkt.Lookup(p); ok {
					return wf, true
				}
			}
			if allRes != nil && allRes.Set() != nil {
				if cf, ok := allRes.Set().FileByPath(p); ok && !cf.IsPlaceholder() {
					return cf, true
				}
			}
			// Never fall back to shadowed Options.Descriptors when p exists in the active snapshot.
			return nil, false
		}
		if pre, ok := s.prebuiltDescriptor(p); ok {
			return pre, true
		}
		if s.isUnshadowedCanonicalWKT(p) {
			if wf, ok := wkt.Lookup(p); ok {
				return wf, true
			}
		}
		return nil, false
	}

	forwardMode := func(parentMode prebuiltClosureScope, isPublic bool) prebuiltClosureScope {
		if isPublic {
			return parentMode
		}
		return prebuiltScopeSchemaOnly
	}

	var visitPath func(p string, mode prebuiltClosureScope)
	traverseDep := func(p string, fd protoreflect.FileDescriptor, mode prebuiltClosureScope) {
		if s.Exists(p) && !s.isUnshadowedCanonicalWKT(p) {
			if u, err := s.parsedUnit(p); err == nil && u != nil && u.tree != nil {
				forEachEffectiveImport(u.tree, func(imp effectiveImportDecl) {
					if !imp.hasPath || imp.unquotedPath == "" || imp.modifier == syntax.ImportOption {
						return
					}
					visitPath(imp.unquotedPath, forwardMode(mode, imp.modifier == syntax.ImportPublic))
				})
			}
		} else if fd != nil && !fd.IsPlaceholder() {
			for i, imps := 0, fd.Imports(); i < imps.Len(); i++ {
				imp := imps.Get(i)
				visitPath(imp.Path(), forwardMode(mode, imp.IsPublic))
			}
		}
		wasRuntime := info.runtimePaths[p]
		recordPath(p, mode)
		if fd != nil && !fd.IsPlaceholder() {
			if info.byPath[p] == nil {
				info.byPath[p] = fd
				info.files = append(info.files, fd)
			}
			if mode == prebuiltScopeRuntime && !wasRuntime {
				info.runtimeFiles = append(info.runtimeFiles, fd)
			}
		}
	}
	visitPath = func(p string, mode prebuiltClosureScope) {
		if p == "" {
			return
		}
		if prev, seen := bestScope[p]; seen && prev <= mode {
			return
		}
		bestScope[p] = mode
		if fd, ok := resolveByPath(p); ok && fd != nil && !fd.IsPlaceholder() {
			traverseDep(p, fd, mode)
			return
		}
		if s.Exists(p) {
			traverseDep(p, nil, mode)
			return
		}
		switch mode {
		case prebuiltScopeRuntime:
			info.hasMissingRuntimeDep = true
		case prebuiltScopeOptionExt:
			info.hasMissingOptionDep = true
		default:
			info.hasMissingSchemaDep = true
		}
	}

	rootPath := df.Path()
	if rootPath != "" {
		bestScope[rootPath] = prebuiltScopeRuntime
	}
	for i, imps := 0, df.Imports(); i < imps.Len(); i++ {
		visitPath(imps.Get(i).Path(), prebuiltScopeRuntime)
	}
	for i, oimps := 0, descriptor.OptionImports(df); i < oimps.Len(); i++ {
		visitPath(oimps.Get(i).Path(), prebuiltScopeOptionExt)
	}
	recordPath(rootPath, prebuiltScopeRuntime)
	if rootPath != "" && info.byPath[rootPath] == nil {
		info.byPath[rootPath] = df
		info.files = append(info.files, df)
		info.runtimeFiles = append(info.runtimeFiles, df)
	}
	return info
}

func (s *Snapshot) closureHasEnumWithValue(clInfo prebuiltClosureInfo, allRes *compile.Result, enumFull protoreflect.FullName, valName protoreflect.Name) bool {
	for _, d := range descriptor.ResolveDescriptorsInFiles(clInfo.files, enumFull) {
		if ed, ok := d.(protoreflect.EnumDescriptor); ok && ed.Values().ByName(valName) != nil {
			return true
		}
	}
	valFull := descriptor.JoinFullName(enumFull.Parent(), string(valName))
	for _, p := range clInfo.orderedPaths {
		if allRes != nil && allRes.Symbols() != nil {
			if sym, ok := allRes.Symbols().LookupEnumValueInFile(p, enumFull, string(valName)); ok && sym.File == p {
				return true
			}
		}
		if s.Exists(p) {
			if u, err := s.parsedUnit(p); err == nil && u != nil {
				if _, ok := u.matchDeclaration(valFull, compile.SymbolEnumValue, enumFull, span.Span{}); ok {
					return true
				}
			}
		}
	}
	return false
}

func (s *Snapshot) prebuiltDescriptorReferencesSymbol(
	df *descriptor.File,
	sym *SymbolInfo,
	msgFull protoreflect.FullName,
	fldFull protoreflect.FullName,
	isGroupDecl bool,
	allRes *compile.Result,
) bool {
	if df == nil || sym == nil {
		return false
	}
	symFull := sym.FullName
	allowScoped := canHaveScopedChildRefs(sym, isGroupDecl)
	clInfo := s.prebuiltClosureFiles(df, allRes)
	matched := false
	s.walkPrebuiltDescriptorReferences(df, allRes, func(refFull protoreflect.FullName, _ protoreflect.FullName, refFile string, refKind compile.SymbolKind, refEnumParent protoreflect.FullName) bool {
		if !refMatchesSymbolFile(sym, refFile) {
			return true
		}
		if isGroupDecl {
			if matchesGroupTarget(msgFull, fldFull, refFull, refKind) ||
				(refKind != compile.SymbolField && refKind != compile.SymbolEnumValue &&
					strings.HasPrefix(string(refFull), string(msgFull)+".")) {
				matched = true
				return false
			}
			return true
		}
		if refFull == symFull {
			if !matchesSymbolTarget(sym, refKind, refEnumParent) {
				return true
			}
			if sym.Kind == compile.SymbolEnumValue && sym.EnumParent != "" && refEnumParent == "" &&
				!s.closureHasEnumWithValue(clInfo, allRes, sym.EnumParent, symFull.Name()) {
				return true
			}
			matched = true
			return false
		}
		if allowScoped && refKind != compile.SymbolField && refKind != compile.SymbolEnumValue &&
			strings.HasPrefix(string(refFull), string(symFull)+".") {
			matched = true
			return false
		}
		return true
	})
	return matched
}

func isSourceRetentionOptionField(fd protoreflect.FieldDescriptor) bool {
	if fd == nil {
		return false
	}
	fopts, ok := fd.Options().(*descriptorpb.FieldOptions)
	return ok && fopts.GetRetention() == descriptorpb.FieldOptions_RETENTION_SOURCE
}

func isSchemaClosureKind(k compile.SymbolKind) bool {
	return k == compile.SymbolField || k == compile.SymbolEnumValue
}

func isOptionClosureAllowed(k compile.SymbolKind) bool {
	return k == compile.SymbolExtension || isSchemaClosureKind(k)
}

// optionSchemaReachability computes, in one unified pass over a prebuilt
// descriptor's import closure, both the set of message containers reachable
// through referenced option fields/extensions (`Any` and `MessageSet`
// payloads included regardless of cross-file Edition 2024 `SymbolVisibility`)
// and the `RETENTION_SOURCE` enum context for untyped `ReferencedSymbols`.
type optionSchemaReachability struct {
	extsByExtendee              map[protoreflect.FullName][]protoreflect.FieldDescriptor
	reachableFieldContainers    map[protoreflect.FullName]bool
	hasReachableAnyOrMessageSet bool
}

func buildOptionSchemaReachability(
	df *descriptor.File,
	clInfo prebuiltClosureInfo,
	refSyms []protoreflect.FullName,
	refSymsSet map[protoreflect.FullName]bool,
	emittedTyped map[protoreflect.FullName]bool,
	hasAnyUnresolvedDep bool,
	refEnums map[protoreflect.FullName]bool,
	hasContextRefs *bool,
) optionSchemaReachability {
	reach := optionSchemaReachability{
		extsByExtendee:           make(map[protoreflect.FullName][]protoreflect.FieldDescriptor),
		reachableFieldContainers: make(map[protoreflect.FullName]bool),
	}
	if df == nil {
		return reach
	}

	for _, fd := range clInfo.files {
		if fd == nil {
			continue
		}
		if clInfo.optionExtPaths[fd.Path()] {
			descriptor.ForEachExtensionInFile(fd, func(xd protoreflect.ExtensionDescriptor) bool {
				if xd != nil && xd.ContainingMessage() != nil {
					extTarget := xd.ContainingMessage().FullName()
					reach.extsByExtendee[extTarget] = append(reach.extsByExtendee[extTarget], xd)
				}
				return true
			})
		}
		if isInternalMetadataWKT(fd.Path()) {
			descriptor.ForEachEnumInFile(fd, func(ed protoreflect.EnumDescriptor) bool {
				refEnums[ed.FullName()] = true
				return true
			})
		}
	}

	isSymReferenced := func(fn protoreflect.FullName) bool {
		return len(refSymsSet) == 0 || refSymsSet[fn] || emittedTyped[fn]
	}

	type visitedContainerKey struct {
		file string
		full protoreflect.FullName
	}
	visitedContainers := make(map[visitedContainerKey]bool)
	var addMsgClosure func(md protoreflect.MessageDescriptor)
	addMsgClosure = func(md protoreflect.MessageDescriptor) {
		if md == nil {
			return
		}
		var mdFile string
		if md.ParentFile() != nil {
			mdFile = md.ParentFile().Path()
		}
		vKey := visitedContainerKey{file: mdFile, full: md.FullName()}
		if visitedContainers[vKey] {
			return
		}
		visitedContainers[vKey] = true
		if !md.IsMapEntry() {
			reach.reachableFieldContainers[md.FullName()] = true
			if md.FullName() == descriptor.AnyFullName || descriptor.IsMessageSetDescriptor(md) {
				reach.hasReachableAnyOrMessageSet = true
			}
		}
		flds := md.Fields()
		for i := range flds.Len() {
			f := flds.Get(i)
			if !isSymReferenced(f.FullName()) {
				continue
			}
			if f.IsMap() && f.MapValue() != nil && f.MapValue().Message() != nil {
				addMsgClosure(f.MapValue().Message())
			} else if f.Message() != nil {
				addMsgClosure(f.Message())
			}
		}
		// Covers both regular message-valued option extensions and MessageSet
		// `[pkg.ExtMsg]` blocks (whose `extend WireSet` descriptor `xd` is always
		// recorded in `ReferencedSymbols` / `emittedTyped`).
		for _, xd := range reach.extsByExtendee[md.FullName()] {
			if xd.Message() != nil && isSymReferenced(xd.FullName()) {
				addMsgClosure(xd.Message())
			}
		}
		// Edition 2024 SymbolVisibility governs field, extend, and RPC type
		// references only — never `[type.googleapis.com/<fqn>]` Any payloads
		// from runtimeFiles.
		if md.FullName() == descriptor.AnyFullName {
			for _, rfd := range clInfo.runtimeFiles {
				descriptor.ForEachMessageInFile(rfd, func(rmd protoreflect.MessageDescriptor) bool {
					if !rmd.IsMapEntry() && isSymReferenced(rmd.FullName()) {
						addMsgClosure(rmd)
					}
					return true
				})
			}
		}
	}

	for _, fd := range clInfo.files {
		if fd == nil {
			continue
		}
		isMetaFile := isInternalMetadataWKT(fd.Path())
		if isMetaFile || fd.Package() == "google.protobuf" {
			descriptor.ForEachMessageInFile(fd, func(md protoreflect.MessageDescriptor) bool {
				if isMetaFile || descriptor.IsDescriptorOptionExtendee(md.FullName()) || md.FullName() == "google.protobuf.FeatureSet" {
					addMsgClosure(md)
				}
				return true
			})
		}
		if clInfo.optionExtPaths[fd.Path()] {
			descriptor.ForEachExtensionInFile(fd, func(xd protoreflect.ExtensionDescriptor) bool {
				if xd != nil && xd.Message() != nil && isSymReferenced(xd.FullName()) {
					addMsgClosure(xd.Message())
				}
				return true
			})
		}
	}

	type enumWalkKey struct {
		fn       protoreflect.FullName
		underSrc bool
	}
	visitedEnumWalk := make(map[enumWalkKey]bool)
	var recordMsgSourceRetentionEnums func(md protoreflect.MessageDescriptor, underSrc bool)
	recordFieldSourceRetentionEnums := func(fld protoreflect.FieldDescriptor, underSrc bool) {
		if fld == nil {
			return
		}
		effSrc := underSrc || isSourceRetentionOptionField(fld)
		if fld.Enum() != nil {
			if effSrc {
				refEnums[fld.Enum().FullName()] = true
			}
			return
		}
		if fld.IsMap() && fld.MapValue() != nil {
			if effSrc && fld.MapValue().Enum() != nil {
				refEnums[fld.MapValue().Enum().FullName()] = true
			}
			if fld.MapValue().Message() != nil {
				recordMsgSourceRetentionEnums(fld.MapValue().Message(), effSrc)
			}
		} else if fld.Message() != nil {
			recordMsgSourceRetentionEnums(fld.Message(), effSrc)
		}
	}
	recordMsgSourceRetentionEnums = func(md protoreflect.MessageDescriptor, underSrc bool) {
		if md == nil {
			return
		}
		key := enumWalkKey{fn: md.FullName(), underSrc: underSrc}
		if visitedEnumWalk[key] {
			return
		}
		visitedEnumWalk[key] = true
		flds := md.Fields()
		for i := range flds.Len() {
			recordFieldSourceRetentionEnums(flds.Get(i), underSrc)
		}
		for _, xd := range reach.extsByExtendee[md.FullName()] {
			recordFieldSourceRetentionEnums(xd, underSrc)
		}
	}

	msgHasReferencedSubfield := func(md protoreflect.MessageDescriptor) bool {
		if md == nil || len(refSymsSet) == 0 {
			return false
		}
		flds := md.Fields()
		for i := range flds.Len() {
			if refSymsSet[flds.Get(i).FullName()] {
				return true
			}
		}
		for _, xd := range reach.extsByExtendee[md.FullName()] {
			if refSymsSet[xd.FullName()] {
				return true
			}
		}
		return false
	}

	if len(refEnums) > 0 {
		*hasContextRefs = true
	}
	for _, fn := range refSyms {
		for _, d := range descriptor.ResolveDescriptorsInFiles(clInfo.files, fn) {
			switch x := d.(type) {
			case protoreflect.EnumDescriptor:
				if x.ParentFile() != nil && !clInfo.runtimePaths[x.ParentFile().Path()] {
					continue
				}
				refEnums[x.FullName()] = true
				*hasContextRefs = true
			case protoreflect.FieldDescriptor:
				if x.IsExtension() {
					if x.ParentFile() != nil && !clInfo.optionExtPaths[x.ParentFile().Path()] {
						continue
					}
				} else {
					if x.ParentFile() != nil && !clInfo.paths[x.ParentFile().Path()] {
						continue
					}
					if x.ContainingMessage() == nil || (!hasAnyUnresolvedDep && !reach.reachableFieldContainers[x.ContainingMessage().FullName()]) {
						continue
					}
				}
				*hasContextRefs = true
				valFD := x
				if x.IsMap() && x.MapValue() != nil {
					valFD = x.MapValue()
				}
				if valFD.Enum() != nil {
					refEnums[valFD.Enum().FullName()] = true
				} else if !msgHasReferencedSubfield(valFD.Message()) {
					recordFieldSourceRetentionEnums(x, isSourceRetentionOptionField(x))
				}
			case protoreflect.MessageDescriptor:
				if x.ParentFile() != nil && !clInfo.runtimePaths[x.ParentFile().Path()] {
					continue
				}
				*hasContextRefs = true
			case protoreflect.EnumValueDescriptor:
			default:
				if d.ParentFile() != nil && !clInfo.runtimePaths[d.ParentFile().Path()] {
					continue
				}
				*hasContextRefs = true
			}
		}
	}
	return reach
}

type prebuiltRefVisitor func(
	refFull protoreflect.FullName,
	refPkg protoreflect.FullName,
	refFile string,
	refKind compile.SymbolKind,
	refEnumParent protoreflect.FullName,
) bool

type prebuiltRefWalker struct {
	s                   *Snapshot
	df                  *descriptor.File
	allRes              *compile.Result
	rawVisit            prebuiltRefVisitor
	callerFile          string
	refSyms             []protoreflect.FullName
	refSymsSet          map[protoreflect.FullName]bool
	clInfo              prebuiltClosureInfo
	hasAnyUnresolvedDep bool

	stopped          bool
	inTypedWalk      bool
	inOptionWalk     bool
	emittedTyped     map[protoreflect.FullName]bool
	dfFieldTypeNames map[protoreflect.FullName]bool
	dfStrictVisTypes map[protoreflect.FullName]bool
	refEnumParents   map[protoreflect.FullName]bool
	hasEnumContext   bool

	builtClosureTypes bool
	closureTypes      *descriptor.Types
	reach             optionSchemaReachability
}

func isReferencablePrebuiltKind(k compile.SymbolKind) bool {
	switch k {
	case compile.SymbolMessage,
		compile.SymbolEnum,
		compile.SymbolField,
		compile.SymbolExtension,
		compile.SymbolEnumValue:
		return true
	default:
		return false
	}
}

func (s *Snapshot) walkPrebuiltDescriptorReferences(
	df *descriptor.File,
	allRes *compile.Result,
	visit prebuiltRefVisitor,
) {
	var callerFile string
	var refSyms []protoreflect.FullName
	if df != nil {
		callerFile = df.Path()
		refSyms = df.ReferencedSymbols()
	}
	refSymsSet := make(map[protoreflect.FullName]bool, len(refSyms))
	for _, fn := range refSyms {
		refSymsSet[fn] = true
	}
	clInfo := s.prebuiltClosureFiles(df, allRes)
	w := prebuiltRefWalker{
		s:                   s,
		df:                  df,
		allRes:              allRes,
		rawVisit:            visit,
		callerFile:          callerFile,
		refSyms:             refSyms,
		refSymsSet:          refSymsSet,
		clInfo:              clInfo,
		hasAnyUnresolvedDep: clInfo.hasMissingRuntimeDep || clInfo.hasMissingOptionDep || clInfo.hasMissingSchemaDep,
		inTypedWalk:         true,
		emittedTyped:        make(map[protoreflect.FullName]bool),
		dfFieldTypeNames:    make(map[protoreflect.FullName]bool),
		dfStrictVisTypes:    make(map[protoreflect.FullName]bool),
		refEnumParents:      make(map[protoreflect.FullName]bool),
	}
	w.run()
}

func (w *prebuiltRefWalker) visit(
	refFull protoreflect.FullName,
	refPkg protoreflect.FullName,
	refFile string,
	refKind compile.SymbolKind,
	refEnumParent protoreflect.FullName,
) bool {
	if w.inTypedWalk && refKind != 0 {
		w.emittedTyped[refFull] = true
	}
	return w.rawVisit(refFull, refPkg, refFile, refKind, refEnumParent)
}

func (w *prebuiltRefWalker) run() {
	if w.df != nil {
		w.walkTypedFile()
	}
	if w.stopped {
		return
	}
	w.inTypedWalk = false
	w.reach = buildOptionSchemaReachability(
		w.df,
		w.clInfo,
		w.refSyms,
		w.refSymsSet,
		w.emittedTyped,
		w.hasAnyUnresolvedDep,
		w.refEnumParents,
		&w.hasEnumContext,
	)
	for _, fn := range w.refSyms {
		if w.emittedTyped[fn] {
			continue
		}
		w.emitFullName(fn, 0)
		if w.stopped {
			return
		}
	}
}

func (w *prebuiltRefWalker) pathInAllowedClosure(p string, k compile.SymbolKind, allowSchemaClosure bool) bool {
	if allowSchemaClosure || isSchemaClosureKind(k) {
		return w.clInfo.paths[p]
	}
	if k == compile.SymbolExtension {
		return w.clInfo.optionExtPaths[p]
	}
	return w.clInfo.runtimePaths[p]
}

func (w *prebuiltRefWalker) allowUnresolvedFallback(k compile.SymbolKind) bool {
	if w.clInfo.hasMissingRuntimeDep {
		return true
	}
	if w.clInfo.hasMissingOptionDep && (k == 0 || isOptionClosureAllowed(k)) {
		return true
	}
	return w.clInfo.hasMissingSchemaDep && (k == 0 || isSchemaClosureKind(k))
}

func (w *prebuiltRefWalker) isFieldContainerReachable(containerFull protoreflect.FullName) bool {
	if w.inTypedWalk || containerFull == "" || w.hasAnyUnresolvedDep {
		return true
	}
	return w.reach.reachableFieldContainers[containerFull]
}

func (w *prebuiltRefWalker) getClosureTypes() *descriptor.Types {
	if !w.builtClosureTypes {
		w.builtClosureTypes = true
		ordered := make([]protoreflect.FileDescriptor, 0, len(w.clInfo.files))
		var rootPath string
		if w.df != nil {
			rootPath = w.df.Path()
			if rootFD := w.clInfo.byPath[rootPath]; rootFD != nil {
				ordered = append(ordered, rootFD)
			}
		}
		for _, fd := range w.clInfo.files {
			if fd != nil && fd.Path() != rootPath && w.clInfo.optionExtPaths[fd.Path()] {
				ordered = append(ordered, fd)
			}
		}
		for _, fd := range w.clInfo.files {
			if fd != nil && fd.Path() != rootPath && !w.clInfo.optionExtPaths[fd.Path()] {
				ordered = append(ordered, fd)
			}
		}
		w.closureTypes, _ = descriptor.NewTypes(ordered...)
	}
	return w.closureTypes
}

func (w *prebuiltRefWalker) acceptsPrebuiltCandidateKind(
	candKind compile.SymbolKind,
	forceKind compile.SymbolKind,
	fn protoreflect.FullName,
) bool {
	if !isReferencablePrebuiltKind(candKind) {
		return false
	}
	if forceKind != 0 {
		return candKind == forceKind
	}
	// An EnumDescriptor (as opposed to an EnumValueDescriptor) can only ever be
	// referenced by a FieldDescriptor or ExtensionDescriptor type slot in w.df;
	// options, extend targets, and RPC signatures never reference enum types.
	if candKind == compile.SymbolEnum && !w.dfFieldTypeNames[fn] {
		return false
	}
	return true
}

func (w *prebuiltRefWalker) visibilityCallerFor(fn protoreflect.FullName) string {
	if w.inOptionWalk || !w.dfStrictVisTypes[fn] || (!w.inTypedWalk && (w.reach.hasReachableAnyOrMessageSet || w.hasAnyUnresolvedDep)) {
		return ""
	}
	return w.callerFile
}

func (w *prebuiltRefWalker) activeFileStillDeclares(
	p string,
	fn protoreflect.FullName,
	wantKind compile.SymbolKind,
	wantEnumParent protoreflect.FullName,
) bool {
	if p == "" || fn == "" || !w.s.Exists(p) {
		return false
	}
	visCaller := w.visibilityCallerFor(fn)
	if visCaller == "" && w.allRes != nil && w.allRes.Symbols() != nil {
		if wantKind == compile.SymbolEnumValue && wantEnumParent != "" {
			if sym, ok := w.allRes.Symbols().LookupEnumValueInFile(p, wantEnumParent, string(fn.Name())); ok && sym.File == p {
				return true
			}
		} else {
			for _, sym := range w.allRes.Symbols().SymbolsAt(fn) {
				if sym.File == p && !sym.IsSynthetic && (wantKind == 0 || sym.Kind == wantKind) && isReferencablePrebuiltKind(sym.Kind) {
					return true
				}
			}
		}
	}
	return w.s.forEachVisibleCSTDeclaration(visCaller, p, fn, wantKind, wantEnumParent, w.allRes, func(entry cstDeclEntry) bool {
		return !isReferencablePrebuiltKind(entry.kind)
	})
}

func (w *prebuiltRefWalker) rebindToActiveClosure(
	d protoreflect.Descriptor,
	allowOptionClosure bool,
) (protoreflect.Descriptor, bool) {
	if d == nil {
		return nil, false
	}
	pf := d.ParentFile()
	if pf == nil {
		return d, true
	}
	p := pf.Path()
	wantKind := descriptorToSymbolKind(d, 0)
	if wantKind == compile.SymbolField {
		containerFull := d.FullName().Parent()
		if fd, isFD := d.(protoreflect.FieldDescriptor); isFD && !fd.IsExtension() && fd.ContainingMessage() != nil {
			containerFull = fd.ContainingMessage().FullName()
		}
		if !w.isFieldContainerReachable(containerFull) {
			return nil, false
		}
	}
	var wantEnumParent protoreflect.FullName
	if ev, ok := d.(protoreflect.EnumValueDescriptor); ok && ev.Parent() != nil {
		wantEnumParent = ev.Parent().FullName()
	}
	inAllowedPath := w.pathInAllowedClosure(p, wantKind, allowOptionClosure)
	var activeFD protoreflect.FileDescriptor
	if inAllowedPath {
		activeFD = w.clInfo.byPath[p]
	}
	if activeFD == nil {
		if inAllowedPath {
			if w.activeFileStillDeclares(p, d.FullName(), wantKind, wantEnumParent) {
				return d, true
			}
			return nil, false
		}
		if !w.clInfo.paths[p] && w.allowUnresolvedFallback(wantKind) {
			if w.s.Exists(p) {
				if w.activeFileStillDeclares(p, d.FullName(), wantKind, wantEnumParent) {
					return d, true
				}
				return nil, false
			}
			if _, isMaterialized := pf.(*descriptor.File); isMaterialized {
				return d, true
			}
			if _, ok := w.s.prebuiltDescriptor(p); ok {
				return d, true
			}
		}
		return nil, false
	}
	if activeFD == pf {
		return d, true
	}
	for _, cand := range descriptor.ResolveDescriptorsInFiles([]protoreflect.FileDescriptor{activeFD}, d.FullName()) {
		if descriptorToSymbolKind(cand, 0) != wantKind {
			continue
		}
		if wantEnumParent != "" {
			ev, ok := cand.(protoreflect.EnumValueDescriptor)
			if !ok || ev.Parent() == nil || ev.Parent().FullName() != wantEnumParent {
				continue
			}
		}
		return cand, true
	}
	if w.activeFileStillDeclares(p, d.FullName(), wantKind, wantEnumParent) {
		return d, true
	}
	return nil, false
}

func (w *prebuiltRefWalker) emitDesc(d protoreflect.Descriptor) bool {
	if w.stopped || d == nil {
		return false
	}
	activeD, ok := w.rebindToActiveClosure(d, false)
	if !ok || activeD == nil {
		return false
	}
	if ed, isED := activeD.(protoreflect.EnumDescriptor); isED {
		w.refEnumParents[ed.FullName()] = true
		w.hasEnumContext = true
	}
	var pkg protoreflect.FullName
	var refFile string
	if pf := activeD.ParentFile(); pf != nil {
		pkg = pf.Package()
		refFile = pf.Path()
		if activeFD := w.clInfo.byPath[refFile]; activeFD != nil {
			pkg = activeFD.Package()
		} else if w.s.Exists(refFile) {
			if activePkg := w.s.definingPackageOfFile(refFile, w.allRes); activePkg != "" {
				pkg = activePkg
			}
		}
	}
	var enumParent protoreflect.FullName
	if ev, ok := activeD.(protoreflect.EnumValueDescriptor); ok && ev.Parent() != nil {
		enumParent = ev.Parent().FullName()
		w.refEnumParents[enumParent] = true
		w.hasEnumContext = true
	}
	if !w.visit(activeD.FullName(), pkg, refFile, descriptorToSymbolKind(activeD, 0), enumParent) {
		w.stopped = true
	}
	return true
}

type emittedPrebuiltRefKey struct {
	file       string
	kind       compile.SymbolKind
	enumParent protoreflect.FullName
}

func (w *prebuiltRefWalker) emitFullName(fn protoreflect.FullName, forceKind compile.SymbolKind) {
	if w.stopped || fn == "" {
		return
	}
	searchFiles := w.clInfo.files
	if forceKind != 0 && !isOptionClosureAllowed(forceKind) {
		searchFiles = w.clInfo.runtimeFiles
	}
	emittedKeys := make(map[emittedPrebuiltRefKey]bool, 2)
	emitted := false
	sawFilteredEnumVal := false
	if matches := descriptor.ResolveDescriptorsInFiles(searchFiles, fn); len(matches) > 0 {
		enumValCount := 0
		for _, d := range matches {
			if _, isEV := d.(protoreflect.EnumValueDescriptor); isEV {
				enumValCount++
			}
		}
		for _, d := range matches {
			dKind := descriptorToSymbolKind(d, 0)
			if !w.acceptsPrebuiltCandidateKind(dKind, forceKind, fn) {
				continue
			}
			var evParent protoreflect.FullName
			if ev, isEV := d.(protoreflect.EnumValueDescriptor); isEV {
				if ev.Parent() != nil {
					evParent = ev.Parent().FullName()
				}
				if forceKind == 0 && (!w.hasAnyUnresolvedDep || w.hasEnumContext || enumValCount > 1) && !w.refEnumParents[evParent] {
					sawFilteredEnumVal = true
					continue
				}
			}
			if w.emitDesc(d) {
				emitted = true
				var dFile string
				if pf := d.ParentFile(); pf != nil {
					dFile = pf.Path()
				}
				emittedKeys[emittedPrebuiltRefKey{file: dFile, kind: dKind, enumParent: evParent}] = true
			}
			if w.stopped {
				return
			}
		}
		if (emitted && forceKind != 0) || (sawFilteredEnumVal && !emitted && forceKind != 0) {
			return
		}
	}

	cstEnumValCount := 0
	if forceKind == 0 {
		for _, p := range w.clInfo.orderedPaths {
			if p == "" || !w.s.Exists(p) {
				continue
			}
			if u, uErr := w.s.parsedUnit(p); uErr == nil && u != nil {
				decls, indices := u.declarationIndices(fn)
				for _, idx := range indices {
					if decls[idx].kind == compile.SymbolEnumValue {
						cstEnumValCount++
					}
				}
			}
		}
	}
	for _, p := range w.clInfo.orderedPaths {
		if p == "" {
			continue
		}
		if forceKind != 0 && !w.pathInAllowedClosure(p, forceKind, false) {
			continue
		}
		visCaller := w.visibilityCallerFor(fn)
		if !emitted && visCaller == "" && w.allRes != nil && w.allRes.Symbols() != nil {
			for _, sym := range w.allRes.Symbols().SymbolsAt(fn) {
				if sym.File != p || sym.IsSynthetic ||
					!w.acceptsPrebuiltCandidateKind(sym.Kind, forceKind, fn) ||
					!w.pathInAllowedClosure(p, sym.Kind, false) {
					continue
				}
				if sym.Kind == compile.SymbolEnumValue && forceKind == 0 &&
					(!w.hasAnyUnresolvedDep || w.hasEnumContext || cstEnumValCount > 1) && !w.refEnumParents[sym.EnumParent] {
					sawFilteredEnumVal = true
					continue
				}
				k := forceKind
				if k == 0 {
					k = sym.Kind
				}
				if k == compile.SymbolField && !w.isFieldContainerReachable(fn.Parent()) {
					continue
				}
				key := emittedPrebuiltRefKey{file: sym.File, kind: k, enumParent: sym.EnumParent}
				if !emittedKeys[key] {
					emittedKeys[key] = true
					emitted = true
					symPkg := w.s.definingPackageOfFile(sym.File, w.allRes)
					if !w.visit(fn, symPkg, sym.File, k, sym.EnumParent) {
						w.stopped = true
						return
					}
					if forceKind != 0 {
						break
					}
				}
			}
		}
		if w.s.Exists(p) {
			w.s.forEachVisibleCSTDeclaration(visCaller, p, fn, forceKind, "", w.allRes, func(entry cstDeclEntry) bool {
				if !w.acceptsPrebuiltCandidateKind(entry.kind, forceKind, fn) || !w.pathInAllowedClosure(p, entry.kind, false) {
					return true
				}
				if entry.kind == compile.SymbolEnumValue && forceKind == 0 &&
					(!w.hasAnyUnresolvedDep || w.hasEnumContext || cstEnumValCount > 1) && !w.refEnumParents[entry.enumParent] {
					sawFilteredEnumVal = true
					return true
				}
				k := forceKind
				if k == 0 {
					k = entry.kind
				}
				if k == compile.SymbolField && !w.isFieldContainerReachable(fn.Parent()) {
					return true
				}
				key := emittedPrebuiltRefKey{file: p, kind: k, enumParent: entry.enumParent}
				if emittedKeys[key] {
					return true
				}
				emittedKeys[key] = true
				emitted = true
				entryPkg := w.s.definingPackageOfFile(p, w.allRes)
				if !w.visit(fn, entryPkg, p, k, entry.enumParent) {
					w.stopped = true
					return false
				}
				return forceKind == 0
			})
			if w.stopped {
				return
			}
		}
		if emitted && forceKind != 0 {
			break
		}
	}
	if emitted || sawFilteredEnumVal {
		return
	}
	w.emitFallbackFullName(fn, forceKind)
}

func (w *prebuiltRefWalker) emitFallbackFullName(fn protoreflect.FullName, forceKind compile.SymbolKind) {
	if forceKind != 0 && !isReferencablePrebuiltKind(forceKind) {
		return
	}
	var pkg protoreflect.FullName
	var refFile string
	kind := forceKind
	var enumParent protoreflect.FullName
	matchedFallback := false
	if w.allRes != nil && w.allRes.Symbols() != nil && w.allowUnresolvedFallback(forceKind) {
		for _, sym := range w.allRes.Symbols().SymbolsAt(fn) {
			if sym.File != "" && !sym.IsSynthetic &&
				w.acceptsPrebuiltCandidateKind(sym.Kind, forceKind, fn) &&
				!w.clInfo.paths[sym.File] && w.allowUnresolvedFallback(sym.Kind) {
				matchedFallback = true
				pkg = w.s.definingPackageOfFile(sym.File, w.allRes)
				refFile = sym.File
				if kind == 0 {
					kind = sym.Kind
				}
				enumParent = sym.EnumParent
				break
			}
		}
	}
	if !matchedFallback {
		if d, ok := w.s.findMatchingFallbackDescriptor(fn, func(d protoreflect.Descriptor) bool {
			dKind := descriptorToSymbolKind(d, 0)
			if !w.acceptsPrebuiltCandidateKind(dKind, forceKind, fn) {
				return false
			}
			if d.ParentFile() != nil {
				dp := d.ParentFile().Path()
				if !w.pathInAllowedClosure(dp, dKind, false) && (w.clInfo.paths[dp] || !w.allowUnresolvedFallback(dKind)) {
					return false
				}
				if dKind == compile.SymbolField && w.clInfo.paths[dp] && !w.isFieldContainerReachable(d.FullName().Parent()) {
					return false
				}
			}
			return true
		}); ok {
			dKind := descriptorToSymbolKind(d, 0)
			matchedFallback = true
			if d.ParentFile() != nil {
				if pkg == "" {
					pkg = d.ParentFile().Package()
				}
				if refFile == "" {
					refFile = d.ParentFile().Path()
				}
			}
			if kind == 0 {
				kind = dKind
			}
			if ev, isEV := d.(protoreflect.EnumValueDescriptor); isEV && ev.Parent() != nil {
				enumParent = ev.Parent().FullName()
			}
		}
	}
	if !matchedFallback && !w.allowUnresolvedFallback(forceKind) {
		return
	}
	if !w.visit(fn, pkg, refFile, kind, enumParent) {
		w.stopped = true
	}
}

func (w *prebuiltRefWalker) emitWireEnumValues(ed protoreflect.EnumDescriptor, num protoreflect.EnumNumber) {
	if w.stopped || ed == nil {
		return
	}
	if activeD, ok := w.rebindToActiveClosure(ed, true); ok && activeD != nil {
		if activeED, isED := activeD.(protoreflect.EnumDescriptor); isED {
			w.refEnumParents[activeED.FullName()] = true
			w.hasEnumContext = true
		}
	}
	vals := ed.Values()
	if len(w.refSymsSet) > 0 {
		for i := 0; i < vals.Len() && !w.stopped; i++ {
			ev := vals.Get(i)
			if ev.Number() == num && w.refSymsSet[ev.FullName()] {
				w.emitDesc(ev)
			}
		}
		return
	}
	for i := 0; i < vals.Len() && !w.stopped; i++ {
		ev := vals.Get(i)
		if ev.Number() == num {
			w.emitDesc(ev)
		}
	}
}

func optionFieldValueSchemaMatches(fd, rawFD protoreflect.FieldDescriptor) bool {
	if fd.Kind() != rawFD.Kind() || fd.IsList() != rawFD.IsList() || fd.IsMap() != rawFD.IsMap() {
		return false
	}
	if fd.IsMap() {
		fdKey, rawKey := fd.MapKey(), rawFD.MapKey()
		fdVal, rawVal := fd.MapValue(), rawFD.MapValue()
		if fdKey == nil || rawKey == nil || fdVal == nil || rawVal == nil ||
			fdKey.Kind() != rawKey.Kind() || fdVal.Kind() != rawVal.Kind() {
			return false
		}
		if fdVal.Kind() == protoreflect.EnumKind {
			return fdVal.Enum() != nil && rawVal.Enum() != nil && fdVal.Enum().FullName() == rawVal.Enum().FullName()
		}
		if fdVal.Message() != nil || rawVal.Message() != nil {
			return fdVal.Message() != nil && rawVal.Message() != nil && fdVal.Message().FullName() == rawVal.Message().FullName()
		}
		return true
	}
	if fd.Kind() == protoreflect.EnumKind {
		return fd.Enum() != nil && rawFD.Enum() != nil && fd.Enum().FullName() == rawFD.Enum().FullName()
	}
	if fd.Message() != nil || rawFD.Message() != nil {
		return fd.Message() != nil && rawFD.Message() != nil && fd.Message().FullName() == rawFD.Message().FullName()
	}
	return true
}

func (w *prebuiltRefWalker) walkOptionsMsg(m protoreflect.Message, depth int) {
	if w.stopped || m == nil || !m.IsValid() || depth > maxAnyOptionUnpackDepth {
		return
	}
	if m.Descriptor().FullName() == descriptor.AnyFullName {
		w.walkAnyOptionPayload(m, depth)
		if w.stopped {
			return
		}
	}
	visitField := func(rawFD protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		return w.visitOptionField(rawFD, v, depth)
	}
	m.Range(visitField)
	if !w.stopped {
		if unk := m.GetUnknown(); len(unk) > 0 {
			if extRes := w.getClosureTypes(); extRes != nil {
				scratch := m.New()
				if uErr := (proto.UnmarshalOptions{AllowPartial: true, Resolver: extRes}).Unmarshal(unk, scratch.Interface()); uErr != nil {
					scratch = m.New()
					descriptor.UnmarshalResilient(unk, scratch.Interface(), extRes)
				}
				scratch.Range(visitField)
			}
		}
	}
}

func (w *prebuiltRefWalker) walkAnyOptionPayload(m protoreflect.Message, depth int) {
	urlFD := m.Descriptor().Fields().ByNumber(1)
	if urlFD == nil || urlFD.Kind() != protoreflect.StringKind || !m.Has(urlFD) {
		return
	}
	rawURL := m.Get(urlFD).String()
	_, typeName, ok := descriptor.ParseStandardAnyTypeURL(rawURL)
	if !ok {
		return
	}
	w.emitFullName(typeName, compile.SymbolMessage)
	if w.stopped || depth >= maxAnyOptionUnpackDepth {
		return
	}
	var payloadMD protoreflect.MessageDescriptor
	for _, d := range descriptor.ResolveDescriptorsInFiles(w.clInfo.runtimeFiles, typeName) {
		if md, ok := d.(protoreflect.MessageDescriptor); ok && !md.IsMapEntry() {
			payloadMD = md
			break
		}
	}
	if payloadMD == nil {
		return
	}
	valFD := m.Descriptor().Fields().ByNumber(2)
	if valFD == nil || valFD.Kind() != protoreflect.BytesKind || !m.Has(valFD) {
		return
	}
	rawBytes := m.Get(valFD).Bytes()
	if len(rawBytes) == 0 {
		return
	}
	dyn := descriptor.NewMessageType(payloadMD).New()
	extRes := w.getClosureTypes()
	if uErr := (proto.UnmarshalOptions{AllowPartial: true, Resolver: extRes}).Unmarshal(rawBytes, dyn.Interface()); uErr != nil {
		dyn = descriptor.NewMessageType(payloadMD).New()
		descriptor.UnmarshalResilient(rawBytes, dyn.Interface(), extRes)
	}
	w.walkOptionsMsg(dyn, depth+1)
}

func (w *prebuiltRefWalker) visitOptionField(
	rawFD protoreflect.FieldDescriptor,
	v protoreflect.Value,
	depth int,
) bool {
	if w.stopped {
		return false
	}
	rebound, ok := w.rebindToActiveClosure(rawFD, false)
	if (!ok || rebound == nil) && rawFD.IsExtension() && rawFD.ContainingMessage() != nil {
		if extRes := w.getClosureTypes(); extRes != nil {
			if xt, err := extRes.FindExtensionByNumber(rawFD.ContainingMessage().FullName(), rawFD.Number()); err == nil && xt != nil {
				rebound, ok = w.rebindToActiveClosure(xt.TypeDescriptor(), false)
			}
		}
	}
	if !ok || rebound == nil {
		return !w.stopped
	}
	fd, ok := rebound.(protoreflect.FieldDescriptor)
	if !ok || fd.IsExtension() != rawFD.IsExtension() || fd.Number() != rawFD.Number() {
		return !w.stopped
	}
	valueSchemaMatches := optionFieldValueSchemaMatches(fd, rawFD)
	// If `rebound` came from tag-only `FindExtensionByNumber` (different extension FullName),
	// require value schema compatibility before attributing the wire tag to `fd`.
	if fd.FullName() != rawFD.FullName() && !valueSchemaMatches {
		return !w.stopped
	}
	w.emitDesc(fd)
	if w.stopped || !valueSchemaMatches {
		return !w.stopped
	}
	if fd.IsMap() {
		valFD := fd.MapValue()
		v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
			if w.stopped {
				return false
			}
			if valFD.Kind() == protoreflect.EnumKind && valFD.Enum() != nil {
				w.emitWireEnumValues(valFD.Enum(), mv.Enum())
			} else if valFD.Message() != nil {
				w.walkOptionsMsg(mv.Message(), depth+1)
			}
			return !w.stopped
		})
		return !w.stopped
	}
	if fd.IsList() {
		lst := v.List()
		for i := 0; i < lst.Len() && !w.stopped; i++ {
			elem := lst.Get(i)
			if fd.Kind() == protoreflect.EnumKind && fd.Enum() != nil {
				w.emitWireEnumValues(fd.Enum(), elem.Enum())
			} else if fd.Message() != nil {
				w.walkOptionsMsg(elem.Message(), depth+1)
			}
		}
		return !w.stopped
	}
	if fd.Kind() == protoreflect.EnumKind && fd.Enum() != nil {
		w.emitWireEnumValues(fd.Enum(), v.Enum())
	} else if fd.Message() != nil {
		if descriptor.IsMessageSetTypeExtension(fd) {
			w.emitDesc(fd.Message())
		}
		w.walkOptionsMsg(v.Message(), depth+1)
	}
	return !w.stopped
}

func (w *prebuiltRefWalker) inspectOpts(opts protoreflect.ProtoMessage) {
	if w.stopped || opts == nil {
		return
	}
	prev := w.inOptionWalk
	w.inOptionWalk = true
	w.walkOptionsMsg(opts.ProtoReflect(), 0)
	w.inOptionWalk = prev
}

func (w *prebuiltRefWalker) inspectField(fld protoreflect.FieldDescriptor) {
	if w.stopped {
		return
	}
	if fld.IsExtension() {
		if fld.ContainingMessage() != nil {
			w.dfStrictVisTypes[fld.ContainingMessage().FullName()] = true
		}
		w.emitDesc(fld.ContainingMessage())
	}
	if fld.Message() != nil {
		w.dfFieldTypeNames[fld.Message().FullName()] = true
		if !fld.Message().IsMapEntry() {
			w.dfStrictVisTypes[fld.Message().FullName()] = true
		}
	}
	if fld.Enum() != nil {
		w.dfFieldTypeNames[fld.Enum().FullName()] = true
		w.dfStrictVisTypes[fld.Enum().FullName()] = true
	}
	w.emitDesc(fld.Message())
	if w.emitDesc(fld.Enum()) && fld.HasDefault() && fld.Kind() == protoreflect.EnumKind {
		w.emitDesc(fld.DefaultEnumValue())
	}
	w.inspectOpts(fld.Options())
}

func (w *prebuiltRefWalker) inspectEnum(ed protoreflect.EnumDescriptor) {
	if w.stopped {
		return
	}
	w.inspectOpts(ed.Options())
	vals := ed.Values()
	for i := 0; i < vals.Len() && !w.stopped; i++ {
		w.inspectOpts(vals.Get(i).Options())
	}
}

func (w *prebuiltRefWalker) walkTypedFile() {
	w.inspectOpts(w.df.Options())
	enums := w.df.Enums()
	for i := 0; i < enums.Len() && !w.stopped; i++ {
		w.inspectEnum(enums.Get(i))
	}
	descriptor.ForEachMessageInFile(w.df, func(md protoreflect.MessageDescriptor) bool {
		if w.stopped {
			return false
		}
		w.inspectOpts(md.Options())
		for i := 0; i < md.ExtensionRanges().Len() && !w.stopped; i++ {
			w.inspectOpts(md.ExtensionRangeOptions(i))
		}
		oneofs := md.Oneofs()
		for i := 0; i < oneofs.Len() && !w.stopped; i++ {
			w.inspectOpts(oneofs.Get(i).Options())
		}
		flds := md.Fields()
		for i := 0; i < flds.Len() && !w.stopped; i++ {
			w.inspectField(flds.Get(i))
		}
		exts := md.Extensions()
		for i := 0; i < exts.Len() && !w.stopped; i++ {
			w.inspectField(exts.Get(i))
		}
		mEnums := md.Enums()
		for i := 0; i < mEnums.Len() && !w.stopped; i++ {
			w.inspectEnum(mEnums.Get(i))
		}
		return !w.stopped
	})
	exts := w.df.Extensions()
	for i := 0; i < exts.Len() && !w.stopped; i++ {
		w.inspectField(exts.Get(i))
	}
	svcs := w.df.Services()
	for i := 0; i < svcs.Len() && !w.stopped; i++ {
		sd := svcs.Get(i)
		w.inspectOpts(sd.Options())
		meths := sd.Methods()
		for j := 0; j < meths.Len() && !w.stopped; j++ {
			m := meths.Get(j)
			if m.Input() != nil {
				w.dfStrictVisTypes[m.Input().FullName()] = true
			}
			if m.Output() != nil {
				w.dfStrictVisTypes[m.Output().FullName()] = true
			}
			w.emitDesc(m.Input())
			w.emitDesc(m.Output())
			w.inspectOpts(m.Options())
		}
	}
}
