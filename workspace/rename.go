package workspace

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// TextEdit describes a half-open byte-span replacement inside a single file.
type TextEdit struct {
	Span    span.Span
	NewText string
}

// RenamePlan holds a validated, non-overlapping set of cross-file TextEdits
// keyed by canonical forward-slash virtual file path.
type RenamePlan struct {
	Changes map[string][]TextEdit
}

// RenameTarget describes a validated renameable symbol or package under a cursor
// offset, including the exact byte Span to highlight/replace in an editor and
// the initial Placeholder text.
type RenameTarget struct {
	Kind        TargetKind
	Span        span.Span
	Placeholder string
	PackageName protoreflect.FullName
	Symbol      *SymbolInfo
}

// ApplyEdits applies a sorted non-overlapping slice of TextEdits to src and
// returns a fresh byte slice without mutating src.
func ApplyEdits(src []byte, edits []TextEdit) ([]byte, error) {
	if len(edits) == 0 {
		return slices.Clone(src), nil
	}
	sorted := slices.Clone(edits)
	slices.SortFunc(sorted, func(a, b TextEdit) int {
		if c := cmp.Compare(a.Span.Start, b.Span.Start); c != 0 {
			return c
		}
		return cmp.Compare(a.Span.End, b.Span.End)
	})
	prevEnd := 0
	for _, ed := range sorted {
		if ed.Span.Start < 0 || ed.Span.End < ed.Span.Start || ed.Span.End > len(src) {
			return nil, fmt.Errorf("workspace: edit span %v out of bounds [0, %d]", ed.Span, len(src))
		}
		if ed.Span.Start < prevEnd {
			return nil, fmt.Errorf("workspace: overlapping edits at byte %d", ed.Span.Start)
		}
		prevEnd = ed.Span.End
	}

	var out []byte
	cursor := 0
	for _, ed := range sorted {
		out = append(out, src[cursor:ed.Span.Start]...)
		out = append(out, ed.NewText...)
		cursor = ed.Span.End
	}
	out = append(out, src[cursor:]...)
	return out, nil
}

// ApplyRename applies plan to s and returns the resulting immutable *Snapshot.
func (s *Snapshot) ApplyRename(plan *RenamePlan) (*Snapshot, error) {
	if s == nil || plan == nil || len(plan.Changes) == 0 {
		return s, nil
	}
	paths := make([]string, 0, len(plan.Changes))
	for p := range plan.Changes {
		paths = append(paths, p)
	}
	slices.Sort(paths)

	cur := s
	for _, p := range paths {
		orig, err := cur.ReadFile(p)
		if err != nil {
			return nil, err
		}
		updated, err := ApplyEdits(orig, plan.Changes[p])
		if err != nil {
			return nil, err
		}
		cur, err = cur.Update(p, updated)
		if err != nil {
			return nil, err
		}
	}
	return cur, nil
}

// PrepareRename validates whether the symbol or package at byte offset in path
// can be renamed without modifying read-only dependencies or well-known types,
// returning its replacement Span and initial Placeholder without synthesizing
// probe identifiers or re-compiling edited buffers.
func (s *Snapshot) PrepareRename(path string, offset int) (*RenameTarget, error) {
	loc, err := s.Locate(path, offset)
	if err != nil {
		return nil, err
	}
	switch loc.Kind {
	case TargetPackage:
		if err := s.checkPackageRenameable(path, loc.PackageName, true); err != nil {
			return nil, err
		}
		return &RenameTarget{
			Kind:        TargetPackage,
			Span:        loc.RefSpan,
			Placeholder: string(loc.PackageName),
			PackageName: loc.PackageName,
		}, nil

	case TargetSymbolDecl, TargetSymbolRef:
		if loc.Symbol == nil {
			return nil, &RenameError{
				Path:   path,
				Reason: "unresolved symbol at cursor",
				Err:    ErrRenameTarget,
			}
		}
		if err := s.checkSymbolRenameable(path, loc.Symbol); err != nil {
			return nil, err
		}
		placeholder := loc.Symbol.Name
		if msgFull, _, isGroup := s.resolveGroupDualNames(loc.Symbol); isGroup && msgFull != "" {
			placeholder = string(msgFull.Name())
		}
		return &RenameTarget{
			Kind:        loc.Kind,
			Span:        loc.TokenSpan,
			Placeholder: placeholder,
			Symbol:      loc.Symbol,
		}, nil

	default:
		return nil, &RenameError{
			Path:   path,
			Reason: "cursor is not on a renameable symbol or package",
			Err:    ErrRenameTarget,
		}
	}
}

// CheckRenamePackage verifies that no read-only file or pre-materialized
// descriptor in s declares or references oldPkg.
func (s *Snapshot) CheckRenamePackage(oldPkg protoreflect.FullName) error {
	if s == nil || s.ws == nil || oldPkg == "" {
		return nil
	}
	return s.checkPackageRenameable("", oldPkg, false)
}

// CheckRenameSymbol verifies that fullName is not defined in or referenced by
// any read-only file or pre-materialized descriptor in s.
func (s *Snapshot) CheckRenameSymbol(fullName protoreflect.FullName) error {
	if s == nil || s.ws == nil || fullName == "" {
		return nil
	}
	sym := s.resolveSymbolByFullName(fullName)
	if sym == nil {
		return nil
	}
	return s.checkSymbolRenameable(sym.File, sym)
}

// RenamePackage computes a collision-checked cross-file RenamePlan renaming
// oldPkg to newPkg across s.
func (s *Snapshot) RenamePackage(oldPkg protoreflect.FullName, newPkg string) (*RenamePlan, error) {
	if s == nil || s.ws == nil || oldPkg == "" {
		return nil, &RenameError{
			Target: string(oldPkg),
			Reason: "empty package target",
			Err:    ErrRenameTarget,
		}
	}
	return s.planPackageRename("", oldPkg, newPkg)
}

// RenameSymbol computes a collision-checked cross-file RenamePlan renaming the
// symbol identified by fullName to newName across s.
func (s *Snapshot) RenameSymbol(fullName protoreflect.FullName, newName string) (*RenamePlan, error) {
	if s == nil || s.ws == nil || fullName == "" {
		return nil, &RenameError{
			Target: string(fullName),
			Reason: "empty symbol target",
			Err:    ErrRenameTarget,
		}
	}
	sym := s.resolveSymbolByFullName(fullName)
	if sym == nil {
		return nil, &RenameError{
			Target: string(fullName),
			Reason: fmt.Sprintf("symbol %q not found in workspace", fullName),
			Err:    ErrRenameTarget,
		}
	}
	return s.planSymbolRename(sym.File, sym, newName)
}

func (s *Snapshot) checkPackageRenameable(originPath string, oldPkg protoreflect.FullName, requireEditableDecl bool) error {
	if oldPkg == "" {
		return &RenameError{
			Path:   originPath,
			Reason: "empty package name",
			Err:    ErrRenameTarget,
		}
	}
	includeWKTs := isGoogleProtobufPkg(oldPkg)
	allRes := s.compileAllVisiblePartial(includeWKTs, originPath)
	scanFiles := s.scanFilesForTarget(allRes, includeWKTs)

	sawPkgDecl := false
	for _, fp := range scanFiles {
		if preDF, ok := s.prebuiltDescriptor(fp); ok {
			if preDF.Package() == oldPkg || s.prebuiltDescriptorReferencesPackage(preDF, oldPkg, allRes) {
				return &RenameError{
					Path:   fp,
					Target: string(oldPkg),
					Reason: fmt.Sprintf("cannot modify read-only file %s", fp),
					Err:    ErrReadOnly,
				}
			}
			continue
		}
		t, err := s.Tree(fp)
		if err != nil {
			continue
		}
		var roErr *RenameError
		forEachEffectivePackage(t, func(pkgDecl effectivePackageDecl) {
			if roErr != nil {
				return
			}
			if pkgDecl.hasName && pkgDecl.name == oldPkg {
				sawPkgDecl = true
				if s.IsReadOnly(fp) {
					roErr = &RenameError{
						Path:   fp,
						Target: string(oldPkg),
						Reason: fmt.Sprintf("cannot modify read-only file %s", fp),
						Err:    ErrReadOnly,
					}
				}
			}
		})
		if roErr != nil {
			return roErr
		}
		if s.IsReadOnly(fp) {
			for _, ref := range s.collectFileReferences(fp, t, allRes) {
				if ref.definingPkg == oldPkg &&
					(ref.isLexicalRef || (ref.targetKind != compile.SymbolField && ref.targetKind != compile.SymbolEnumValue)) {
					return &RenameError{
						Path:   fp,
						Target: string(oldPkg),
						Reason: fmt.Sprintf("cannot modify read-only file %s", fp),
						Err:    ErrReadOnly,
					}
				}
			}
		}
	}
	if requireEditableDecl && !sawPkgDecl {
		return &RenameError{
			Path:   originPath,
			Target: string(oldPkg),
			Reason: fmt.Sprintf("package %q has no editable package declaration in workspace", oldPkg),
			Err:    ErrRenameTarget,
		}
	}
	return nil
}

func (s *Snapshot) checkSymbolRenameable(originPath string, sym *SymbolInfo) error {
	if sym.IsReadOnly || s.IsReadOnly(sym.File) {
		return &RenameError{
			Path:   sym.File,
			Target: string(sym.FullName),
			Reason: fmt.Sprintf("symbol %s is defined in read-only file %s", sym.FullName, sym.File),
			Err:    ErrReadOnly,
		}
	}
	msgFull, fldFull, isGroupDecl := s.resolveGroupDualNames(sym)
	allRes := s.compileAllVisiblePartial(false, originPath, sym.File)
	scanFiles := s.scanFilesForTarget(allRes, false)
	return s.checkSymbolReadOnlyConsumers(sym, msgFull, fldFull, isGroupDecl, allRes, scanFiles)
}

func (s *Snapshot) checkSymbolReadOnlyConsumers(
	sym *SymbolInfo,
	msgFull, fldFull protoreflect.FullName,
	isGroupDecl bool,
	allRes *compile.Result,
	scanFiles []string,
) error {
	allowScopedChildren := canHaveScopedChildRefs(sym, false)
	for _, fp := range scanFiles {
		if preDF, ok := s.prebuiltDescriptor(fp); ok {
			if s.prebuiltDescriptorReferencesSymbol(preDF, sym, msgFull, fldFull, isGroupDecl, allRes) {
				return &RenameError{
					Path:   fp,
					Target: string(sym.FullName),
					Reason: fmt.Sprintf("reference in read-only file %s cannot be modified", fp),
					Err:    ErrReadOnly,
				}
			}
			continue
		}
		if !s.IsReadOnly(fp) {
			continue
		}
		t, err := s.Tree(fp)
		if err != nil {
			continue
		}
		for _, ref := range s.collectFileReferences(fp, t, allRes) {
			if !refMatchesSymbolFile(sym, ref.definingFile) {
				continue
			}
			matched := false
			if isGroupDecl {
				_, subOK := matchParentMessagePrefixSpan(ref, msgFull)
				matched = matchesGroupTarget(msgFull, fldFull, ref.targetFullName, ref.targetKind) || subOK
			} else {
				var subOK bool
				if allowScopedChildren {
					_, subOK = matchParentMessagePrefixSpan(ref, sym.FullName)
				}
				matched = (ref.targetFullName == sym.FullName && matchesSymbolTarget(sym, ref.targetKind, ref.targetEnumParent)) || subOK
			}
			if matched {
				return &RenameError{
					Path:   fp,
					Target: string(sym.FullName),
					Reason: fmt.Sprintf("reference in read-only file %s cannot be modified", fp),
					Err:    ErrReadOnly,
				}
			}
		}
	}
	return nil
}

// Rename computes a collision-checked cross-file RenamePlan renaming the
// symbol or package at byte offset in path to newName. It refuses edits to
// read-only dependencies and well-known types, enforces lexical and
// sibling-injected enum-value collision rules, and verifies that no existing
// reference becomes broken or shadowed across scopes.
func (s *Snapshot) Rename(path string, offset int, newName string) (*RenamePlan, error) {
	loc, err := s.Locate(path, offset)
	if err != nil {
		return nil, err
	}

	switch loc.Kind {
	case TargetPackage:
		return s.planPackageRename(path, loc.PackageName, newName)
	case TargetSymbolDecl, TargetSymbolRef:
		if loc.Symbol == nil {
			return nil, &RenameError{
				Path:   path,
				Reason: "unresolved symbol at cursor",
				Err:    ErrRenameTarget,
			}
		}
		return s.planSymbolRename(path, loc.Symbol, newName)
	default:
		return nil, &RenameError{
			Path:   path,
			Reason: "cursor is not on a renameable symbol or package",
			Err:    ErrRenameTarget,
		}
	}
}

func kindScopeClass(k compile.SymbolKind) descriptor.ScopeSymbolClass {
	switch {
	case k.IsType():
		return descriptor.ScopeSymbolType
	case k.IsAggregate():
		return descriptor.ScopeSymbolAggregate
	case k != 0:
		return descriptor.ScopeSymbolValue
	default:
		return descriptor.ScopeSymbolNone
	}
}

func scopeClassRank(c descriptor.ScopeSymbolClass) int {
	switch c {
	case descriptor.ScopeSymbolType:
		return 3
	case descriptor.ScopeSymbolAggregate:
		return 2
	case descriptor.ScopeSymbolValue:
		return 1
	default:
		return 0
	}
}

func mergeScopeClass(best, cand descriptor.ScopeSymbolClass) descriptor.ScopeSymbolClass {
	if scopeClassRank(cand) > scopeClassRank(best) {
		return cand
	}
	return best
}

func joinRefSegments(segs []refSegment) string {
	if len(segs) == 0 {
		return ""
	}
	if len(segs) == 1 {
		return segs[0].text
	}
	var b strings.Builder
	for i, sg := range segs {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(sg.text)
	}
	return b.String()
}

type packageRenamePlanner struct {
	s                    *Snapshot
	originPath           string
	oldPkg               protoreflect.FullName
	newPkg               string
	oldPrefix            string
	newPrefix            string
	includeWKTs          bool
	allRes               *compile.Result
	scanFiles            []string
	movingFiles          map[string]bool
	movingPkgNameSpans   map[string][]span.Span
	nonMovingPkgPrefixes map[protoreflect.FullName]string
	changes              map[string][]TextEdit
}

type packageFilePostScope struct {
	planner                *packageRenamePlanner
	filePath               string
	tree                   *syntax.Tree
	built                  bool
	visiblePostPkgPrefixes map[protoreflect.FullName]bool
	visibleRuntimeFiles    []string
	visibleOptionOnlyFiles []string
}

func (s *Snapshot) planPackageRename(originPath string, oldPkg protoreflect.FullName, newPkg string) (*RenamePlan, error) {
	if !isValidPackageName(newPkg) {
		return nil, &RenameError{
			Path:   originPath,
			Target: string(oldPkg),
			Reason: fmt.Sprintf("%q is not a valid package identifier", newPkg),
			Err:    ErrInvalidName,
		}
	}
	if err := s.checkPackageRenameable(originPath, oldPkg, true); err != nil {
		return nil, err
	}
	if string(oldPkg) == newPkg {
		return &RenamePlan{Changes: map[string][]TextEdit{}}, nil
	}

	includeWKTs := isGoogleProtobufPkg(oldPkg) || isGoogleProtobufPkg(protoreflect.FullName(newPkg))
	allRes := s.compileAllVisiblePartial(includeWKTs, originPath)
	p := packageRenamePlanner{
		s:                    s,
		originPath:           originPath,
		oldPkg:               oldPkg,
		newPkg:               newPkg,
		oldPrefix:            string(oldPkg) + ".",
		newPrefix:            newPkg + ".",
		includeWKTs:          includeWKTs,
		allRes:               allRes,
		scanFiles:            s.scanFilesForTarget(allRes, includeWKTs),
		movingFiles:          make(map[string]bool),
		movingPkgNameSpans:   make(map[string][]span.Span),
		nonMovingPkgPrefixes: make(map[protoreflect.FullName]string),
		changes:              make(map[string][]TextEdit),
	}
	return p.run()
}

func (p *packageRenamePlanner) run() (*RenamePlan, error) {
	p.collectPackageTopology()
	if err := p.checkCollisions(); err != nil {
		return nil, err
	}
	for _, fp := range p.scanFiles {
		if err := p.planFileEdits(fp); err != nil {
			return nil, err
		}
	}
	plan, err := normalizeRenamePlan(p.originPath, string(p.oldPkg), p.changes)
	if err != nil {
		return nil, err
	}
	if err := p.s.verifyPostRenameSoundness(
		p.originPath,
		string(p.oldPkg),
		renameSoundnessTarget{nameSpans: p.movingPkgNameSpans},
		p.includeWKTs,
		p.scanFiles,
		p.allRes,
		plan,
		p.remapTarget,
		p.remapEnumParent,
	); err != nil {
		return nil, err
	}
	return plan, nil
}

func (p *packageRenamePlanner) recordNonMovingPkg(fp string, pkg protoreflect.FullName) {
	for cur := pkg; cur != ""; cur = cur.Parent() {
		if _, exists := p.nonMovingPkgPrefixes[cur]; !exists {
			p.nonMovingPkgPrefixes[cur] = fp
		}
	}
}

func (p *packageRenamePlanner) collectPackageTopology() {
	for _, fp := range p.scanFiles {
		if preDF, ok := p.s.prebuiltDescriptor(fp); ok {
			if preDF.Package() != p.oldPkg {
				p.recordNonMovingPkg(fp, preDF.Package())
			}
			continue
		}
		if p.s.isUnshadowedCanonicalWKT(fp) {
			if wf, ok := wkt.Lookup(fp); ok && wf.Package() != p.oldPkg {
				p.recordNonMovingPkg(fp, wf.Package())
			}
			continue
		}
		t, err := p.s.Tree(fp)
		if err != nil {
			continue
		}
		filePkg := filePackage(t)
		if filePkg == p.oldPkg {
			p.movingFiles[fp] = true
		} else if filePkg != "" {
			p.recordNonMovingPkg(fp, filePkg)
		}
	}
}

// checkCollisions verifies upfront whether newPkg (or any prefix) collides with
// a non-moving symbol, or whether any moving declaration `oldPkg.<X> -> newPkg.<X>`
// collides with an existing non-moving symbol or package prefix.
func (p *packageRenamePlanner) checkCollisions() error {
	var prefix string
	for i, seg := range strings.Split(p.newPkg, ".") {
		if i == 0 {
			prefix = seg
		} else {
			prefix += "." + seg
		}
		prefFN := protoreflect.FullName(prefix)
		if p.allRes != nil && p.allRes.Symbols() != nil {
			for _, existing := range p.allRes.Symbols().SymbolsAt(prefFN) {
				if !p.movingFiles[existing.File] {
					return &RenameError{
						Path:   p.originPath,
						Target: string(p.oldPkg),
						Reason: fmt.Sprintf("package prefix %q collides with %s in %s", prefix, existing.FullName, existing.File),
						Err:    ErrRenameConflict,
					}
				}
			}
		}
		if d, ok := p.s.findMatchingFallbackDescriptor(prefFN, func(d protoreflect.Descriptor) bool {
			return d.ParentFile() != nil && !p.movingFiles[d.ParentFile().Path()]
		}); ok {
			return &RenameError{
				Path:   p.originPath,
				Target: string(p.oldPkg),
				Reason: fmt.Sprintf("package prefix %q collides with %s in %s", prefix, d.FullName(), d.ParentFile().Path()),
				Err:    ErrRenameConflict,
			}
		}
	}

	for fp := range p.movingFiles {
		u, uErr := p.s.parsedUnit(fp)
		if uErr != nil || u == nil {
			continue
		}
		for _, decl := range u.declarations() {
			if !strings.HasPrefix(string(decl.fullName), p.oldPrefix) {
				continue
			}
			movedFN := protoreflect.FullName(p.newPrefix + strings.TrimPrefix(string(decl.fullName), p.oldPrefix))
			if pkgOwner, exists := p.nonMovingPkgPrefixes[movedFN]; exists {
				return &RenameError{
					Path:   fp,
					Target: string(p.oldPkg),
					Reason: fmt.Sprintf("renamed symbol %q collides with package prefix in %s", movedFN, pkgOwner),
					Err:    ErrRenameConflict,
				}
			}
			if p.allRes != nil && p.allRes.Symbols() != nil {
				for _, existing := range p.allRes.Symbols().SymbolsAt(movedFN) {
					if !p.movingFiles[existing.File] {
						return &RenameError{
							Path:   fp,
							Target: string(p.oldPkg),
							Reason: fmt.Sprintf("renamed symbol %q collides with %s in %s", movedFN, existing.FullName, existing.File),
							Err:    ErrRenameConflict,
						}
					}
				}
			}
			if d, ok := p.s.findMatchingFallbackDescriptor(movedFN, func(d protoreflect.Descriptor) bool {
				return d.ParentFile() != nil && !p.movingFiles[d.ParentFile().Path()]
			}); ok {
				return &RenameError{
					Path:   fp,
					Target: string(p.oldPkg),
					Reason: fmt.Sprintf("renamed symbol %q collides with %s in %s", movedFN, d.FullName(), d.ParentFile().Path()),
					Err:    ErrRenameConflict,
				}
			}
		}
	}
	return nil
}

func (p *packageRenamePlanner) addEdit(fp string, sp span.Span, text string) error {
	if p.s.IsReadOnly(fp) {
		return &RenameError{
			Path:   fp,
			Target: string(p.oldPkg),
			Reason: fmt.Sprintf("cannot modify read-only file %s", fp),
			Err:    ErrReadOnly,
		}
	}
	p.changes[fp] = append(p.changes[fp], TextEdit{Span: sp, NewText: text})
	return nil
}

func (p *packageRenamePlanner) remapTarget(ref fileRefOccurrence) protoreflect.FullName {
	if ref.definingPkg == p.oldPkg && strings.HasPrefix(string(ref.targetFullName), p.oldPrefix) {
		return protoreflect.FullName(p.newPrefix + strings.TrimPrefix(string(ref.targetFullName), p.oldPrefix))
	}
	return ref.targetFullName
}

func (p *packageRenamePlanner) remapEnumParent(ref fileRefOccurrence) protoreflect.FullName {
	ep := ref.targetEnumParent
	if ep != "" && ref.definingPkg == p.oldPkg && strings.HasPrefix(string(ep), p.oldPrefix) {
		return protoreflect.FullName(p.newPrefix + strings.TrimPrefix(string(ep), p.oldPrefix))
	}
	return ep
}

func (ps *packageFilePostScope) ensureBuilt() {
	if ps.built {
		return
	}
	ps.built = true
	ps.visiblePostPkgPrefixes = make(map[protoreflect.FullName]bool)
	p := ps.planner
	rtDeps, optDeps := computeCSTImportClosures(ps.filePath, ps.tree, p.s)
	addVisPkg := func(visFP string) {
		if visFP == "" {
			return
		}
		origP := p.s.definingPackageOfFile(visFP, p.allRes)
		postP := origP
		if origP == p.oldPkg {
			postP = protoreflect.FullName(p.newPkg)
		}
		for cur := postP; cur != ""; cur = cur.Parent() {
			ps.visiblePostPkgPrefixes[cur] = true
		}
	}
	seenRT := make(map[string]bool, len(rtDeps)+1)
	for _, visFP := range append([]string{ps.filePath}, slices.Sorted(maps.Keys(rtDeps))...) {
		if visFP == "" || seenRT[visFP] {
			continue
		}
		seenRT[visFP] = true
		ps.visibleRuntimeFiles = append(ps.visibleRuntimeFiles, visFP)
		addVisPkg(visFP)
	}
	for _, visFP := range slices.Sorted(maps.Keys(optDeps)) {
		if visFP != "" && !seenRT[visFP] {
			ps.visibleOptionOnlyFiles = append(ps.visibleOptionOnlyFiles, visFP)
			addVisPkg(visFP)
		}
	}
}

func (ps *packageFilePostScope) classify(cand protoreflect.FullName, allowOptionExt bool) descriptor.ScopeSymbolClass {
	ps.ensureBuilt()
	p := ps.planner
	best := descriptor.ScopeSymbolNone
	if ps.visiblePostPkgPrefixes[cand] {
		best = descriptor.ScopeSymbolAggregate
	}
	checkFile := func(visFP string, optionOnly bool) {
		origFN := cand
		if p.movingFiles[visFP] {
			if !strings.HasPrefix(string(cand), p.newPrefix) {
				return
			}
			origFN = protoreflect.FullName(p.oldPrefix + strings.TrimPrefix(string(cand), p.newPrefix))
		} else if strings.HasPrefix(string(cand), p.oldPrefix) && p.s.definingPackageOfFile(visFP, p.allRes) == p.oldPkg {
			return
		}
		acceptKind := func(k compile.SymbolKind) bool {
			if optionOnly {
				return k == compile.SymbolExtension || k == compile.SymbolField
			}
			return k != 0
		}
		if p.allRes != nil && p.allRes.Symbols() != nil {
			for _, sym := range p.allRes.Symbols().SymbolsAt(origFN) {
				if sym.File == visFP && !sym.IsMapEntry && acceptKind(sym.Kind) {
					best = mergeScopeClass(best, kindScopeClass(sym.Kind))
				}
			}
		}
		if p.s.Exists(visFP) && !p.s.isUnshadowedCanonicalWKT(visFP) {
			if u, uErr := p.s.parsedUnit(visFP); uErr == nil && u != nil {
				for _, d := range u.declarations() {
					if d.fullName == origFN && acceptKind(d.kind) {
						best = mergeScopeClass(best, kindScopeClass(d.kind))
					}
				}
			}
			return
		}
		if fd := p.s.importedFileDescriptorForCompletion(visFP, p.allRes); fd != nil {
			for _, d := range descriptor.ResolveDescriptorsInFiles([]protoreflect.FileDescriptor{fd}, origFN) {
				if md, isMsg := d.(protoreflect.MessageDescriptor); isMsg && md.IsMapEntry() {
					continue
				}
				dk := descriptorToSymbolKind(d, 0)
				if acceptKind(dk) {
					best = mergeScopeClass(best, kindScopeClass(dk))
				}
			}
		}
	}
	for _, visFP := range ps.visibleRuntimeFiles {
		checkFile(visFP, false)
		if best == descriptor.ScopeSymbolType {
			return best
		}
	}
	if allowOptionExt && best == descriptor.ScopeSymbolNone {
		for _, visFP := range ps.visibleOptionOnlyFiles {
			checkFile(visFP, true)
			if best != descriptor.ScopeSymbolNone {
				break
			}
		}
	}
	return best
}

func (ps *packageFilePostScope) resolveScoped(raw string, postAnchor string, ref fileRefOccurrence) protoreflect.FullName {
	cand, _, _ := descriptor.ResolveScopedName(raw, protoreflect.FullName(postAnchor), ref.lookupTypesOnly, func(fn protoreflect.FullName) descriptor.ScopeSymbolClass {
		return ps.classify(fn, ref.allowOptionExt)
	})
	return cand
}

func (ps *packageFilePostScope) formatFullPkgForDecl(
	ref fileRefOccurrence,
	postAnchor string,
	fullPkg string,
	declRest string,
	wantFull protoreflect.FullName,
) string {
	if !ref.isBracketed && !ref.hasLeadingDot {
		candText := fullPkg
		if declRest != "" {
			candText = fullPkg + "." + declRest
		}
		if ps.resolveScoped(candText, postAnchor, ref) != wantFull {
			return "." + fullPkg
		}
	}
	return fullPkg
}

func (p *packageRenamePlanner) planFileEdits(fp string) error {
	t, err := p.s.Tree(fp)
	if err != nil {
		return nil
	}
	var editErr error
	forEachEffectivePackage(t, func(pkgDecl effectivePackageDecl) {
		if editErr != nil {
			return
		}
		if pkgDecl.hasName && pkgDecl.name == p.oldPkg {
			p.movingPkgNameSpans[fp] = append(p.movingPkgNameSpans[fp], pkgDecl.nameSpan)
			editErr = p.addEdit(fp, pkgDecl.nameSpan, p.newPkg)
		}
	})
	if editErr != nil {
		return editErr
	}

	ps := packageFilePostScope{
		planner:  p,
		filePath: fp,
		tree:     t,
	}
	oldPkgComps := fullNameComponentCount(p.oldPkg)
	for _, ref := range p.s.collectFileReferences(fp, t, p.allRes) {
		scopeOrigPkg := ref.lexicalPkg
		scopeMovesPkg := scopeOrigPkg == p.oldPkg
		scopePostPkg := scopeOrigPkg
		postAnchor := string(ref.lexicalAnchor)
		if scopeMovesPkg {
			scopePostPkg = protoreflect.FullName(p.newPkg)
			if ref.lexicalAnchor == p.oldPkg {
				postAnchor = p.newPkg
			} else if strings.HasPrefix(string(ref.lexicalAnchor), p.oldPrefix) {
				postAnchor = p.newPrefix + strings.TrimPrefix(string(ref.lexicalAnchor), p.oldPrefix)
			}
		}
		wantFull := p.remapTarget(ref)

		if ref.definingPkg == p.oldPkg {
			if pkgSp, ok := matchPackagePrefixSpan(ref, p.oldPkg); ok {
				pkgSegs := ref.packageSegmentCount()
				declRest := joinRefSegments(ref.segs[pkgSegs:])
				if !ref.hasLeadingDot && pkgSegs > 0 && pkgSegs < oldPkgComps {
					sharedPrefix := stripTrailingComponents(p.oldPkg, pkgSegs)
					if sharedPrefix != "" &&
						strings.HasPrefix(p.newPkg, string(sharedPrefix)+".") &&
						(scopePostPkg == sharedPrefix || strings.HasPrefix(string(scopePostPkg), string(sharedPrefix)+".")) {
						relNewPkg := strings.TrimPrefix(p.newPkg, string(sharedPrefix)+".")
						if ps.resolveScoped(relNewPkg+"."+declRest, postAnchor, ref) == wantFull {
							if err := p.addEdit(fp, pkgSp, relNewPkg); err != nil {
								return err
							}
							continue
						}
					}
				}
				if err := p.addEdit(fp, pkgSp, ps.formatFullPkgForDecl(ref, postAnchor, p.newPkg, declRest, wantFull)); err != nil {
					return err
				}
				continue
			}
		}

		if ref.isLexicalRef && !ref.hasLeadingDot && len(ref.segs) > 0 {
			writtenRaw := joinRefSegments(ref.segs)
			if ps.resolveScoped(writtenRaw, postAnchor, ref) != wantFull {
				targetPkg := string(ref.definingPkg)
				if ref.definingPkg == p.oldPkg {
					targetPkg = p.newPkg
				}
				if targetPkg == "" {
					if !ref.isBracketed {
						insSpan := span.Span{Start: ref.segs[0].span.Start, End: ref.segs[0].span.Start}
						if err := p.addEdit(fp, insSpan, "."); err != nil {
							return err
						}
					}
				} else {
					pkgSegs := ref.packageSegmentCount()
					declRest := joinRefSegments(ref.segs[pkgSegs:])
					qual := ps.formatFullPkgForDecl(ref, postAnchor, targetPkg, declRest, wantFull)
					if pkgSegs > 0 {
						partSpan := span.Span{
							Start: ref.segs[0].span.Start,
							End:   ref.segs[pkgSegs-1].span.End,
						}
						if err := p.addEdit(fp, partSpan, qual); err != nil {
							return err
						}
					} else {
						insSpan := span.Span{Start: ref.segs[0].span.Start, End: ref.segs[0].span.Start}
						if err := p.addEdit(fp, insSpan, qual+"."); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	return nil
}

func isForbiddenTypeDeclName(name string) bool {
	switch name {
	// Built-in scalar and compound field type names
	case "bool", "bytes", "double", "fixed32", "fixed64",
		"float", "int32", "int64", "sfixed32", "sfixed64",
		"sint32", "sint64", "string", "uint32", "uint64",
		"group", "map",
		// Protocol Buffers statement, declaration, modifier, and literal keywords
		"syntax", "edition", "import", "weak", "public",
		"package", "option", "inf", "nan", "true", "false",
		"max", "to", "message", "enum", "service",
		"rpc", "returns", "stream", "oneof",
		"extensions", "extend", "reserved",
		"optional", "repeated", "required",
		"export", "local":
		return true
	default:
		return false
	}
}

type symbolRenamePlanner struct {
	s                   *Snapshot
	originPath          string
	sym                 *SymbolInfo
	newName             string
	defDecls            []cstDeclEntry
	defLayout           cursorTreeLayout
	msgFull             protoreflect.FullName
	fldFull             protoreflect.FullName
	isGroupDecl         bool
	allRes              *compile.Result
	scanFiles           []string
	existingPkgPrefixes map[protoreflect.FullName]string
	newFullName         protoreflect.FullName
	newGroupMsgFull     protoreflect.FullName
	newGroupFldFull     protoreflect.FullName
	allowScopedChildren bool
	changes             map[string][]TextEdit
}

func (s *Snapshot) planSymbolRename(originPath string, sym *SymbolInfo, newName string) (*RenamePlan, error) {
	if sym.IsReadOnly || s.IsReadOnly(sym.File) {
		return nil, &RenameError{
			Path:   sym.File,
			Target: string(sym.FullName),
			Reason: fmt.Sprintf("symbol %s is defined in read-only file %s", sym.FullName, sym.File),
			Err:    ErrReadOnly,
		}
	}
	if !token.IsIdent(newName) {
		return nil, &RenameError{
			Path:   originPath,
			Target: string(sym.FullName),
			Reason: fmt.Sprintf("%q is not a valid identifier", newName),
			Err:    ErrInvalidName,
		}
	}
	if (sym.Kind == compile.SymbolMessage || sym.Kind == compile.SymbolEnum || sym.Kind == compile.SymbolService) &&
		isForbiddenTypeDeclName(newName) {
		return nil, &RenameError{
			Path:   originPath,
			Target: string(sym.FullName),
			Reason: fmt.Sprintf("%q is a reserved Protocol Buffers type or keyword", newName),
			Err:    ErrInvalidName,
		}
	}

	defUnit, err := s.parsedUnit(sym.File)
	if err != nil {
		return nil, err
	}
	msgFull, fldFull, isGroupDecl := s.resolveGroupDualNames(sym)
	if isGroupDecl && (newName[0] < 'A' || newName[0] > 'Z') {
		return nil, &RenameError{
			Path:   sym.File,
			Target: string(sym.FullName),
			Reason: fmt.Sprintf("group name %q must start with an ASCII capital letter", newName),
			Err:    ErrInvalidName,
		}
	}

	allRes := s.compileAllVisiblePartial(false, originPath, sym.File)
	scanFiles := s.scanFilesForTarget(allRes, false)
	if err := s.checkSymbolReadOnlyConsumers(sym, msgFull, fldFull, isGroupDecl, allRes, scanFiles); err != nil {
		return nil, err
	}
	if isGroupDecl {
		if string(msgFull.Name()) == newName {
			return &RenamePlan{Changes: map[string][]TextEdit{}}, nil
		}
	} else if sym.Name == newName {
		return &RenamePlan{Changes: map[string][]TextEdit{}}, nil
	}

	p := symbolRenamePlanner{
		s:                   s,
		originPath:          originPath,
		sym:                 sym,
		newName:             newName,
		defDecls:            defUnit.declarations(),
		defLayout:           defUnit.cursorLayout(),
		msgFull:             msgFull,
		fldFull:             fldFull,
		isGroupDecl:         isGroupDecl,
		allRes:              allRes,
		scanFiles:           scanFiles,
		existingPkgPrefixes: make(map[protoreflect.FullName]string),
		newFullName:         descriptor.JoinFullName(sym.Parent, newName),
		newGroupMsgFull:     descriptor.JoinFullName(sym.Parent, newName),
		newGroupFldFull:     descriptor.JoinFullName(sym.Parent, strings.ToLower(newName)),
		allowScopedChildren: canHaveScopedChildRefs(sym, false),
		changes:             make(map[string][]TextEdit),
	}
	return p.run()
}

func (p *symbolRenamePlanner) run() (*RenamePlan, error) {
	p.collectExistingPackages()
	if err := p.checkCollisions(); err != nil {
		return nil, err
	}
	if conflictReason := checkCSTEnclosingReservedAndSiblings(
		p.defLayout,
		p.defDecls,
		p.sym,
		p.newName,
		p.isGroupDecl,
	); conflictReason != "" {
		return nil, &RenameError{
			Path:   p.sym.File,
			Target: string(p.sym.FullName),
			Reason: conflictReason,
			Err:    ErrRenameConflict,
		}
	}
	if err := p.collectEdits(); err != nil {
		return nil, err
	}
	plan, err := normalizeRenamePlan(p.originPath, string(p.sym.FullName), p.changes)
	if err != nil {
		return nil, err
	}
	var symSpans map[string][]span.Span
	if p.sym.File != "" && p.sym.NameSpan != (span.Span{}) {
		symSpans = map[string][]span.Span{p.sym.File: {p.sym.NameSpan}}
	}
	if err := p.s.verifyPostRenameSoundness(
		p.sym.File,
		string(p.sym.FullName),
		renameSoundnessTarget{nameSpans: symSpans},
		false,
		p.scanFiles,
		p.allRes,
		plan,
		p.remapTarget,
		p.remapEnumParent,
	); err != nil {
		return nil, err
	}
	return plan, nil
}

func (p *symbolRenamePlanner) recordExistingPkg(fp string, pkg protoreflect.FullName) {
	for cur := pkg; cur != ""; cur = cur.Parent() {
		if _, exists := p.existingPkgPrefixes[cur]; !exists {
			p.existingPkgPrefixes[cur] = fp
		}
	}
}

func (p *symbolRenamePlanner) collectExistingPackages() {
	for _, fp := range p.scanFiles {
		if preDF, ok := p.s.prebuiltDescriptor(fp); ok {
			p.recordExistingPkg(fp, preDF.Package())
			continue
		}
		if p.s.isUnshadowedCanonicalWKT(fp) {
			if wf, ok := wkt.Lookup(fp); ok {
				p.recordExistingPkg(fp, wf.Package())
			}
			continue
		}
		if t, tErr := p.s.Tree(fp); tErr == nil {
			if pkg := filePackage(t); pkg != "" {
				p.recordExistingPkg(fp, pkg)
			}
		}
	}
	if p.s.ws != nil && p.s.ws.includeStd {
		for _, df := range wkt.DescriptorSet().Files() {
			if p.s.isUnshadowedCanonicalWKT(df.Path()) {
				p.recordExistingPkg(df.Path(), df.Package())
			}
		}
	}
}

func (p *symbolRenamePlanner) checkCollisions() error {
	if p.isGroupDecl {
		for _, checkFull := range []protoreflect.FullName{p.newGroupMsgFull, p.newGroupFldFull} {
			if err := p.checkTargetCollision(checkFull); err != nil {
				return err
			}
		}
		return nil
	}
	return p.checkTargetCollision(p.newFullName)
}

func (p *symbolRenamePlanner) checkTargetCollision(checkFull protoreflect.FullName) error {
	if pkgOwner, exists := p.existingPkgPrefixes[checkFull]; exists {
		return &RenameError{
			Path:   p.sym.File,
			Target: string(p.sym.FullName),
			Reason: fmt.Sprintf("%q collides with package prefix in %s", checkFull, pkgOwner),
			Err:    ErrRenameConflict,
		}
	}
	if p.allRes != nil && p.allRes.Symbols() != nil {
		for _, existing := range p.allRes.Symbols().SymbolsAt(checkFull) {
			// Lowering disambiguates synthetic proto3_optional oneofs (`_<name>` -> `X_<name>`)
			// around Field and OneofDecl names only, never around nested Message, Enum,
			// EnumValue, Extension, or Group names.
			if existing.IsSynthetic && existing.Kind == compile.SymbolOneof &&
				!p.isGroupDecl && (p.sym.Kind == compile.SymbolField || p.sym.Kind == compile.SymbolOneof) {
				continue
			}
			if existing.IsSynthetic && existing.IsMapEntry && !p.isGroupDecl &&
				p.sym.Kind == compile.SymbolField && existing.File == p.sym.File && existing.NameSpan == p.sym.NameSpan {
				continue
			}
			if p.isGroupDecl {
				if existing.File == p.sym.File && (existing.FullName == p.msgFull || existing.FullName == p.fldFull) {
					continue
				}
				return &RenameError{
					Path:   p.sym.File,
					Target: string(p.sym.FullName),
					Reason: fmt.Sprintf("group %q collides with %q in %s", p.newName, existing.FullName, existing.File),
					Err:    ErrRenameConflict,
				}
			}
			if existing.File == p.sym.File && existing.FullName == p.sym.FullName {
				continue
			}
			return &RenameError{
				Path:   p.sym.File,
				Target: string(p.sym.FullName),
				Reason: fmt.Sprintf("%q already exists in scope (%s)", checkFull, existing.File),
				Err:    ErrRenameConflict,
			}
		}
	}
	if d, ok := p.s.findMatchingFallbackDescriptor(checkFull, func(d protoreflect.Descriptor) bool {
		return !isUnauthoredSyntheticDescriptor(d) && d.ParentFile() != nil && d.ParentFile().Path() != p.sym.File
	}); ok {
		return &RenameError{
			Path:   p.sym.File,
			Target: string(p.sym.FullName),
			Reason: fmt.Sprintf("%q already exists in scope (%s)", checkFull, d.ParentFile().Path()),
			Err:    ErrRenameConflict,
		}
	}
	return nil
}

func (p *symbolRenamePlanner) addEdit(fp string, sp span.Span, text string) error {
	if p.s.IsReadOnly(fp) {
		return &RenameError{
			Path:   fp,
			Target: string(p.sym.FullName),
			Reason: fmt.Sprintf("reference in read-only file %s cannot be modified", fp),
			Err:    ErrReadOnly,
		}
	}
	p.changes[fp] = append(p.changes[fp], TextEdit{Span: sp, NewText: text})
	return nil
}

func (p *symbolRenamePlanner) collectEdits() error {
	if err := p.addEdit(p.sym.File, p.sym.NameSpan, p.newName); err != nil {
		return err
	}
	for _, fp := range p.scanFiles {
		if _, ok := p.s.prebuiltDescriptor(fp); ok || p.s.IsReadOnly(fp) {
			continue
		}
		t, tErr := p.s.Tree(fp)
		if tErr != nil {
			continue
		}
		for _, ref := range p.s.collectFileReferences(fp, t, p.allRes) {
			if !refMatchesSymbolFile(p.sym, ref.definingFile) {
				continue
			}
			if p.isGroupDecl {
				if matchesGroupMsgTarget(p.msgFull, ref.targetFullName, ref.targetKind) {
					if err := p.addEdit(fp, ref.identSpan, p.newName); err != nil {
						return err
					}
				} else if matchesGroupFldTarget(p.fldFull, ref.targetFullName, ref.targetKind) {
					repText := strings.ToLower(p.newName)
					if !ref.isBracketed && len(ref.segs) == 1 && ref.segs[0].text == string(p.msgFull.Name()) {
						repText = p.newName
					}
					if err := p.addEdit(fp, ref.identSpan, repText); err != nil {
						return err
					}
				} else if subSp, ok := matchParentMessagePrefixSpan(ref, p.msgFull); ok {
					if err := p.addEdit(fp, subSp, p.newName); err != nil {
						return err
					}
				}
				continue
			}

			if ref.targetFullName == p.sym.FullName && matchesSymbolTarget(p.sym, ref.targetKind, ref.targetEnumParent) {
				if err := p.addEdit(fp, ref.identSpan, p.newName); err != nil {
					return err
				}
			} else if p.allowScopedChildren {
				if subSp, ok := matchParentMessagePrefixSpan(ref, p.sym.FullName); ok {
					if err := p.addEdit(fp, subSp, p.newName); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func (p *symbolRenamePlanner) remapTarget(ref fileRefOccurrence) protoreflect.FullName {
	fn := ref.targetFullName
	if !refMatchesSymbolFile(p.sym, ref.definingFile) {
		return fn
	}
	if p.isGroupDecl {
		if matchesGroupMsgTarget(p.msgFull, fn, ref.targetKind) {
			return p.newGroupMsgFull
		}
		if matchesGroupFldTarget(p.fldFull, fn, ref.targetKind) {
			return p.newGroupFldFull
		}
		msgPref := string(p.msgFull) + "."
		if strings.HasPrefix(string(fn), msgPref) {
			return protoreflect.FullName(string(p.newGroupMsgFull) + "." + strings.TrimPrefix(string(fn), msgPref))
		}
		return fn
	}
	if fn == p.sym.FullName && matchesSymbolTarget(p.sym, ref.targetKind, ref.targetEnumParent) {
		return p.newFullName
	}
	if p.allowScopedChildren {
		symPref := string(p.sym.FullName) + "."
		if strings.HasPrefix(string(fn), symPref) {
			return protoreflect.FullName(string(p.newFullName) + "." + strings.TrimPrefix(string(fn), symPref))
		}
	}
	return fn
}

func (p *symbolRenamePlanner) remapEnumParent(ref fileRefOccurrence) protoreflect.FullName {
	ep := ref.targetEnumParent
	if ep == "" || !refMatchesSymbolFile(p.sym, ref.definingFile) {
		return ep
	}
	if p.isGroupDecl {
		if ep == p.msgFull {
			return p.newGroupMsgFull
		}
		msgPref := string(p.msgFull) + "."
		if strings.HasPrefix(string(ep), msgPref) {
			return protoreflect.FullName(string(p.newGroupMsgFull) + "." + strings.TrimPrefix(string(ep), msgPref))
		}
		return ep
	}
	if (p.sym.Kind == 0 || p.sym.Kind == compile.SymbolEnum) && ep == p.sym.FullName {
		return p.newFullName
	}
	if p.allowScopedChildren {
		symPref := string(p.sym.FullName) + "."
		if strings.HasPrefix(string(ep), symPref) {
			return protoreflect.FullName(string(p.newFullName) + "." + strings.TrimPrefix(string(ep), symPref))
		}
	}
	return ep
}

func canonicalSoundnessDiagCode(c diag.Code) diag.Code {
	switch c {
	case compile.CodeSymbolUndefined,
		compile.CodeSymbolShadowed,
		compile.CodeSymbolNotImported,
		compile.CodeSymbolNotType,
		compile.CodeSymbolNotMessage:
		return compile.CodeSymbolUndefined
	case compile.CodeOptionUnknown,
		compile.CodeOptionType:
		return compile.CodeOptionUnknown
	default:
		return c
	}
}

type spanDiagKey struct {
	file string
	code diag.Code
	span span.Span
}

type renameSoundnessTarget struct {
	nameSpans map[string][]span.Span
}

func adjustTargetNameSpans(orig map[string][]span.Span, changes map[string][]TextEdit) map[string][]span.Span {
	if len(orig) == 0 {
		return nil
	}
	out := make(map[string][]span.Span, len(orig))
	for fp, spans := range orig {
		edits := changes[fp]
		adj := make([]span.Span, len(spans))
		for i, sp := range spans {
			adj[i] = adjustSpanAfterEdits(sp, edits)
		}
		out[fp] = adj
	}
	return out
}

func postDiagTouchesRenamedTarget(d diag.Diagnostic, postTarget renameSoundnessTarget) bool {
	checkPrimarySpan := true
	switch d.Code {
	case compile.CodeSymbolDuplicate,
		compile.CodeSymbolEnumSibling,
		compile.CodeReservedConflict,
		compile.CodeEnumPrefixConflict,
		compile.CodeNamingStyle,
		compile.CodePackageInvalid:
	case compile.CodeJSONNameConflict,
		compile.CodeEnumJSONConflict,
		compile.CodeMapEntryConflict:
		// Primary span on MapEntry conflicts may be the enclosing message container,
		// and primary span on custom-option JSON conflicts may belong to an authored
		// `[json_name = "..."]` / `[(pb.enumvalue.json).string]` option rather than
		// the declaration's identifier name; participating identifier declarations
		// are recorded exclusively in d.Labels.
		checkPrimarySpan = false
	default:
		return false
	}
	if checkPrimarySpan && slices.Contains(postTarget.nameSpans[d.File], d.Span) {
		return true
	}
	for _, lbl := range d.Labels {
		if slices.Contains(postTarget.nameSpans[lbl.File], lbl.Span) {
			return true
		}
	}
	return false
}

func (s *Snapshot) verifyPostRenameSoundness(
	originPath string,
	targetLabel string,
	target renameSoundnessTarget,
	includeWKTs bool,
	scanFiles []string,
	preRes *compile.Result,
	plan *RenamePlan,
	remap func(fileRefOccurrence) protoreflect.FullName,
	remapEnumParent func(fileRefOccurrence) protoreflect.FullName,
) error {
	candSnap, err := s.ApplyRename(plan)
	if err != nil {
		return err
	}
	postRes := candSnap.compileAllVisiblePartial(includeWKTs, originPath)
	if postRes == nil {
		return nil
	}

	// 1. Reject any post-rename name/conflict/style diagnostic directly touching
	// the renamed target's post-edit span (or conflict-pair label), as well as
	// any newly introduced error diagnostic under span-adjusted multiset matching.
	postTarget := renameSoundnessTarget{
		nameSpans: adjustTargetNameSpans(target.nameSpans, plan.Changes),
	}
	preErrCounts := make(map[spanDiagKey]int)
	if preRes != nil {
		for _, d := range preRes.Diagnostics() {
			if d.Severity != diag.SeverityError {
				continue
			}
			preErrCounts[spanDiagKey{
				file: d.File,
				code: canonicalSoundnessDiagCode(d.Code),
				span: adjustSpanAfterEdits(d.Span, plan.Changes[d.File]),
			}]++
		}
	}
	postErrCounts := make(map[spanDiagKey]int)
	for _, d := range postRes.Diagnostics() {
		if d.Severity != diag.SeverityError {
			continue
		}
		if postDiagTouchesRenamedTarget(d, postTarget) {
			return &RenameError{
				Path:   originPath,
				Target: targetLabel,
				Reason: d.Message,
				Err:    ErrRenameConflict,
			}
		}
		k := spanDiagKey{
			file: d.File,
			code: canonicalSoundnessDiagCode(d.Code),
			span: d.Span,
		}
		postErrCounts[k]++
		if postErrCounts[k] > preErrCounts[k] {
			return &RenameError{
				Path:   originPath,
				Target: targetLabel,
				Reason: d.Message,
				Err:    ErrRenameConflict,
			}
		}
	}

	// 2. Verify every pre-existing resolved reference in every scanned file still
	// resolves and preserves its exact intended target symbol (preventing both
	// inner-scope shadowing of renamed symbols and inner-to-outer hijacking of
	// unrelated outer references).
	for _, fp := range scanFiles {
		preTree, preErr := s.Tree(fp)
		if preErr != nil {
			continue
		}
		preRefs := s.collectFileReferences(fp, preTree, preRes)
		if len(preRefs) == 0 {
			continue
		}
		postTree, postErr := candSnap.Tree(fp)
		if postErr != nil {
			continue
		}
		postRefs := candSnap.collectFileReferences(fp, postTree, postRes)
		postByIdentStart := make(map[int]fileRefOccurrence, len(postRefs))
		for _, pr := range postRefs {
			postByIdentStart[pr.identSpan.Start] = pr
		}

		fileEdits := plan.Changes[fp]
		for _, preRef := range preRefs {
			wantFull := remap(preRef)
			postIdentStart := adjustOffsetAfterEdits(preRef.identSpan.Start, fileEdits)
			postRef, ok := postByIdentStart[postIdentStart]
			if !ok {
				return &RenameError{
					Path:   fp,
					Target: targetLabel,
					Reason: fmt.Sprintf("rename broke reference to %q in %s", preRef.targetFullName, fp),
					Err:    ErrRenameConflict,
				}
			}
			if postRef.targetFullName != wantFull {
				return &RenameError{
					Path:   fp,
					Target: targetLabel,
					Reason: fmt.Sprintf("rename rebinds reference in %s from %q to %q", fp, wantFull, postRef.targetFullName),
					Err:    ErrRenameConflict,
				}
			}
			if preRef.definingFile != "" && postRef.definingFile != "" && postRef.definingFile != preRef.definingFile {
				return &RenameError{
					Path:   fp,
					Target: targetLabel,
					Reason: fmt.Sprintf("rename rebinds reference %q in %s from %s to %s", wantFull, fp, preRef.definingFile, postRef.definingFile),
					Err:    ErrRenameConflict,
				}
			}
			if preRef.targetKind != 0 && postRef.targetKind != 0 && postRef.targetKind != preRef.targetKind {
				return &RenameError{
					Path:   fp,
					Target: targetLabel,
					Reason: fmt.Sprintf("rename changes reference target kind for %q in %s", wantFull, fp),
					Err:    ErrRenameConflict,
				}
			}
			if remapEnumParent != nil && preRef.targetEnumParent != "" && postRef.targetEnumParent != "" {
				if wantEP := remapEnumParent(preRef); wantEP != "" && postRef.targetEnumParent != wantEP {
					return &RenameError{
						Path:   fp,
						Target: targetLabel,
						Reason: fmt.Sprintf("rename rebinds enum value reference in %s from %q to %q", fp, wantEP, postRef.targetEnumParent),
						Err:    ErrRenameConflict,
					}
				}
			}
		}
	}

	return nil
}

func checkCSTEnclosingReservedAndSiblings(
	layout cursorTreeLayout,
	decls []cstDeclEntry,
	sym *SymbolInfo,
	newName string,
	isGroupDecl bool,
) string {
	isSameDecl := func(d cstDeclEntry) bool {
		if sym.NameSpan != (span.Span{}) {
			return d.nameSpan == sym.NameSpan
		}
		return d.fullName == sym.FullName && (sym.Kind == 0 || d.kind == sym.Kind)
	}
	candidates := []string{newName}
	if isGroupDecl && strings.ToLower(newName) != newName {
		candidates = append(candidates, strings.ToLower(newName))
	}
	for _, d := range decls {
		if isSameDecl(d) {
			continue
		}
		for _, cand := range candidates {
			if d.fullName == descriptor.JoinFullName(sym.Parent, cand) {
				return fmt.Sprintf("%q is already declared in %q", cand, sym.Parent)
			}
		}
	}

	tree := layout.treeAtOffset(sym.NameSpan.Start)
	if tree == nil {
		return ""
	}
	structRoot := layout.effectiveStructTree().Root()

	// Check reserved field/enum-value names on the enclosing Message or Enum node.
	tok, ok := tree.Root().TokenAtOffset(sym.NameSpan.Start)
	if !ok {
		return ""
	}
	checkName := newName
	if isGroupDecl {
		checkName = strings.ToLower(newName)
	}
	for anc := range tokAncestorChain(tok) {
		switch anc.Kind() {
		case cst.KindMessageDecl, cst.KindGroupDecl:
			if sym.Kind == compile.SymbolField || sym.Kind == compile.SymbolOneof || isGroupDecl {
				targetAnc := anc
				if sAnc, sOK := findNodeByKindAndStart(structRoot, anc.Kind(), anc.Span().Start); sOK {
					targetAnc = sAnc
				}
				if hasReservedNameInBody(targetAnc, layout, tree.Mode(), checkName) {
					return fmt.Sprintf("field name %q is reserved in %q", checkName, sym.Parent)
				}
				return ""
			}
		case cst.KindEnumDecl:
			if sym.Kind == compile.SymbolEnumValue {
				targetAnc := anc
				if sAnc, sOK := findNodeByKindAndStart(structRoot, anc.Kind(), anc.Span().Start); sOK {
					targetAnc = sAnc
				}
				if hasReservedNameInBody(targetAnc, layout, tree.Mode(), checkName) {
					return fmt.Sprintf("enum value name %q is reserved in %q", checkName, sym.EnumParent)
				}
				return ""
			}
		}
	}
	return ""
}

func hasReservedNameInBody(anc cst.Node, layout cursorTreeLayout, mode syntax.SyntaxMode, name string) bool {
	found := false
	scanErrorTokens := func(errToks []cst.Token) {
		if found || len(errToks) == 0 {
			return
		}
		forEachRecoveredErrorStatements(errToks, errToks[len(errToks)-1].Span().End, anc.Kind(), mode, func(stmt []cst.Token, _ int, _, hasBraceBlock bool) {
			if found || hasBraceBlock || len(stmt) < 2 || stmt[0].Kind() != token.KindIdent || stmt[0].Text() != "reserved" {
				return
			}
			if mode.IsEdition() {
				if stmt[1].Kind() != token.KindIdent {
					return
				}
				for _, t := range stmt[1:] {
					if t.Kind() == token.KindIdent && t.Text() == name {
						found = true
						return
					}
				}
				return
			}
			if stmt[1].Kind() != token.KindString {
				return
			}
			var cur []byte
			hasStr := false
			flushStr := func() bool {
				if hasStr && string(cur) == name {
					found = true
					return true
				}
				cur = cur[:0]
				hasStr = false
				return false
			}
			for _, t := range stmt[1:] {
				switch {
				case t.Kind() == token.KindString:
					cur = token.AppendUnescapedString(cur, []byte(t.Text()))
					hasStr = true
				case t.Kind() == token.KindSymbol && t.Text() == ",":
					if flushStr() {
						return
					}
				default:
					flushStr()
					return
				}
			}
			flushStr()
		})
	}
	walkBodyNodesAndErrorRuns(anc, func(ch cst.Node) {
		if found || ch.Kind() != cst.KindReservedDecl {
			return
		}
		rd, _ := syntax.CastReservedDecl(ch)
		if hasReservedName(rd, name) {
			found = true
		}
	}, scanErrorTokens)
	layout.forEachChildNodes(anc, func(ch cst.Node, _ cst.Node, chMaxEnd int) {
		if found || ch.Kind() != cst.KindReservedDecl || ch.Span().End > chMaxEnd {
			return
		}
		rd, _ := syntax.CastReservedDecl(ch)
		if hasReservedName(rd, name) {
			found = true
		}
	})
	ancStart := anc.Span().Start
	for _, b := range layout.blanked {
		if found {
			break
		}
		if b.parentStart == ancStart {
			scanErrorTokens(b.preHeaderToks)
		}
	}
	return found
}

func hasReservedName(rd syntax.ReservedDecl, name string) bool {
	for sl := range rd.StringNames() {
		if unq, ok := sl.Unescaped(); ok && unq == name {
			return true
		}
	}
	for id := range rd.IdentNames() {
		if id.Text() == name {
			return true
		}
	}
	return false
}

func isValidPackageName(pkg string) bool {
	if pkg == "" || len(pkg) > 511 || strings.Count(pkg, ".") > 100 {
		return false
	}
	for _, seg := range strings.Split(pkg, ".") {
		if !token.IsIdent(seg) {
			return false
		}
	}
	return true
}

func normalizeRenamePlan(originPath, targetLabel string, raw map[string][]TextEdit) (*RenamePlan, error) {
	clean := make(map[string][]TextEdit, len(raw))
	for fp, edits := range raw {
		if len(edits) == 0 {
			continue
		}
		slices.SortFunc(edits, func(a, b TextEdit) int {
			if c := cmp.Compare(a.Span.Start, b.Span.Start); c != 0 {
				return c
			}
			return cmp.Compare(a.Span.End, b.Span.End)
		})
		var dedup []TextEdit
		for _, ed := range edits {
			if len(dedup) > 0 {
				prev := dedup[len(dedup)-1]
				if ed.Span == prev.Span && ed.NewText == prev.NewText {
					continue
				}
				if ed.Span.Start < prev.Span.End {
					return nil, &RenameError{
						Path:   fp,
						Target: targetLabel,
						Reason: fmt.Sprintf("conflicting overlapping edits at %v and %v", prev.Span, ed.Span),
						Err:    ErrRenameConflict,
					}
				}
			}
			dedup = append(dedup, ed)
		}
		if len(dedup) > 0 {
			clean[fp] = dedup
		}
	}
	_ = originPath
	return &RenamePlan{Changes: clean}, nil
}

func adjustOffsetAfterEdits(origOffset int, edits []TextEdit) int {
	delta := 0
	for _, ed := range edits {
		if ed.Span.End <= origOffset {
			delta += len(ed.NewText) - ed.Span.Len()
		} else if ed.Span.Start <= origOffset {
			return ed.Span.Start + delta
		} else {
			break
		}
	}
	return origOffset + delta
}

func adjustSpanAfterEdits(sp span.Span, edits []TextEdit) span.Span {
	if len(edits) == 0 {
		return sp
	}
	if sp.Start == sp.End {
		off := adjustOffsetAfterEdits(sp.Start, edits)
		return span.Span{Start: off, End: off}
	}
	newStart := sp.Start
	newEnd := sp.End
	startDelta := 0
	endDelta := 0
	startPinned := false
	endPinned := false
	for _, ed := range edits {
		d := len(ed.NewText) - ed.Span.Len()
		// Strictly before sp.Start (excluding zero-length insertions at sp.Start,
		// which sit at the leading edge of [sp.Start, sp.End) and extend the span).
		if ed.Span.End < sp.Start || (ed.Span.End == sp.Start && ed.Span.Start < ed.Span.End) {
			startDelta += d
			endDelta += d
			continue
		}
		if ed.Span.Start >= sp.End {
			break
		}
		if ed.Span.Start >= sp.Start && ed.Span.End <= sp.End {
			endDelta += d
			continue
		}
		// Boundary-straddling edit.
		if ed.Span.Start < sp.Start && ed.Span.End > sp.Start {
			newStart = ed.Span.Start + startDelta
			startPinned = true
		}
		if ed.Span.End > sp.End {
			newEnd = ed.Span.Start + endDelta + len(ed.NewText)
			endPinned = true
			break
		}
		endDelta += d
	}
	if !startPinned {
		newStart = sp.Start + startDelta
	}
	if !endPinned {
		newEnd = sp.End + endDelta
	}
	if newEnd < newStart {
		newEnd = newStart
	}
	return span.Span{Start: newStart, End: newEnd}
}
