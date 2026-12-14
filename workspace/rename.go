package workspace

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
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
				if ref.definingPkg == oldPkg {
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
	for _, fp := range s.scanFilesForTarget(allRes, false) {
		if preDF, ok := s.prebuiltDescriptor(fp); ok {
			if s.prebuiltDescriptorReferencesSymbol(preDF, sym.FullName, msgFull, fldFull, isGroupDecl) {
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
			matched := false
			if isGroupDecl {
				_, subOK := matchParentMessagePrefixSpan(ref, msgFull)
				matched = ref.targetFullName == msgFull || ref.targetFullName == fldFull || subOK
			} else {
				_, subOK := matchParentMessagePrefixSpan(ref, sym.FullName)
				matched = ref.targetFullName == sym.FullName || subOK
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
// read-only dependencies and well-known types, enforces C++ lexical and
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

func (s *Snapshot) planPackageRename(originPath string, oldPkg protoreflect.FullName, newPkg string) (*RenamePlan, error) {
	if !isValidPackageName(newPkg) {
		return nil, &RenameError{
			Path:   originPath,
			Target: string(oldPkg),
			Reason: fmt.Sprintf("%q is not a valid package identifier", newPkg),
			Err:    ErrInvalidName,
		}
	}

	includeWKTs := isGoogleProtobufPkg(oldPkg) || isGoogleProtobufPkg(protoreflect.FullName(newPkg))
	allRes := s.compileAllVisiblePartial(includeWKTs, originPath)
	scanFiles := s.scanFilesForTarget(allRes, includeWKTs)

	sawPkgDecl := false
	for _, fp := range scanFiles {
		if preDF, ok := s.prebuiltDescriptor(fp); ok {
			if preDF.Package() == oldPkg || s.prebuiltDescriptorReferencesPackage(preDF, oldPkg, allRes) {
				return nil, &RenameError{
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
			return nil, roErr
		}
	}
	if !sawPkgDecl {
		return nil, &RenameError{
			Path:   originPath,
			Target: string(oldPkg),
			Reason: fmt.Sprintf("package %q has no editable package declaration in workspace", oldPkg),
			Err:    ErrRenameTarget,
		}
	}

	if string(oldPkg) == newPkg {
		return &RenamePlan{Changes: map[string][]TextEdit{}}, nil
	}

	// Check upfront if newPkg collides with an existing non-package symbol!
	if allRes != nil && allRes.Symbols() != nil {
		var prefix string
		for i, seg := range strings.Split(newPkg, ".") {
			if i == 0 {
				prefix = seg
			} else {
				prefix += "." + seg
			}
			if existing, ok := allRes.Symbols().LookupByFullName(protoreflect.FullName(prefix)); ok && !existing.Kind.IsPackage() {
				return nil, &RenameError{
					Path:   originPath,
					Target: string(oldPkg),
					Reason: fmt.Sprintf("package prefix %q collides with %s in %s", prefix, existing.FullName, existing.File),
					Err:    ErrRenameConflict,
				}
			}
		}
	}

	changes := make(map[string][]TextEdit)
	addEdit := func(fp string, sp span.Span, text string) error {
		if s.IsReadOnly(fp) {
			return &RenameError{
				Path:   fp,
				Target: string(oldPkg),
				Reason: fmt.Sprintf("cannot modify read-only file %s", fp),
				Err:    ErrReadOnly,
			}
		}
		changes[fp] = append(changes[fp], TextEdit{Span: sp, NewText: text})
		return nil
	}

	for _, fp := range scanFiles {
		t, err := s.Tree(fp)
		if err != nil {
			continue
		}
		var editErr error
		forEachEffectivePackage(t, func(pkgDecl effectivePackageDecl) {
			if editErr != nil {
				return
			}
			if pkgDecl.hasName && pkgDecl.name == oldPkg {
				editErr = addEdit(fp, pkgDecl.nameSpan, newPkg)
			}
		})
		if editErr != nil {
			return nil, editErr
		}

		for _, ref := range s.collectFileReferences(fp, t, allRes) {
			scopeOrigPkg := ref.lexicalPkg
			scopeMovesPkg := scopeOrigPkg == oldPkg
			scopePostPkg := scopeOrigPkg
			if scopeMovesPkg {
				scopePostPkg = protoreflect.FullName(newPkg)
			}

			if ref.definingPkg == oldPkg {
				if pkgSp, ok := matchPackagePrefixSpan(ref, oldPkg); ok {
					if err := addEdit(fp, pkgSp, newPkg); err != nil {
						return nil, err
					}
				} else if !scopeMovesPkg && ref.isLexicalRef && !ref.hasLeadingDot && len(ref.segs) > 0 &&
					strings.HasPrefix(string(scopeOrigPkg), string(oldPkg)+".") &&
					string(scopePostPkg) != newPkg &&
					!strings.HasPrefix(string(scopePostPkg), newPkg+".") {
					// Child-package scope (e.g. `package acme.v1.sub;` referencing `Account`
					// or `[tag]` from `acme.v1`) needs explicit qualification when `acme.v1`
					// moves outside `acme.v1.*`.
					insSpan := span.Span{Start: ref.segs[0].span.Start, End: ref.segs[0].span.Start}
					if err := addEdit(fp, insSpan, newPkg+"."); err != nil {
						return nil, err
					}
				}
				continue
			}

			// If the reference's lexical anchor package moved from `oldPkg` to `newPkg` while
			// `ref.definingPkg` stayed put, qualify any partial or unqualified relative reference
			// that previously relied on `oldPkg` sharing a prefix with `ref.definingPkg`.
			if scopeMovesPkg && ref.isLexicalRef && !ref.hasLeadingDot && ref.definingPkg != "" && len(ref.segs) > 0 {
				pkgSegs := ref.packageSegmentCount()
				defPkgSegs := fullNameComponentCount(ref.definingPkg)
				if pkgSegs > 0 && pkgSegs < defPkgSegs {
					partSpan := span.Span{
						Start: ref.segs[0].span.Start,
						End:   ref.segs[pkgSegs-1].span.End,
					}
					if err := addEdit(fp, partSpan, string(ref.definingPkg)); err != nil {
						return nil, err
					}
				} else if pkgSegs == 0 &&
					strings.HasPrefix(string(oldPkg), string(ref.definingPkg)+".") &&
					newPkg != string(ref.definingPkg) &&
					!strings.HasPrefix(newPkg, string(ref.definingPkg)+".") {
					insSpan := span.Span{Start: ref.segs[0].span.Start, End: ref.segs[0].span.Start}
					if err := addEdit(fp, insSpan, string(ref.definingPkg)+"."); err != nil {
						return nil, err
					}
				}
			}
		}
	}

	plan, err := normalizeRenamePlan(originPath, string(oldPkg), changes)
	if err != nil {
		return nil, err
	}

	oldPrefix := string(oldPkg) + "."
	remap := func(ref fileRefOccurrence) protoreflect.FullName {
		if ref.definingPkg == oldPkg && strings.HasPrefix(string(ref.targetFullName), oldPrefix) {
			return protoreflect.FullName(newPkg + "." + strings.TrimPrefix(string(ref.targetFullName), oldPrefix))
		}
		return ref.targetFullName
	}
	if err := s.verifyPostRenameSoundness(originPath, string(oldPkg), includeWKTs, scanFiles, allRes, plan, remap); err != nil {
		return nil, err
	}
	return plan, nil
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
	defDecls := defUnit.declarations()
	defLayout := defUnit.cursorLayout()
	msgFull, fldFull, isGroupDecl := s.resolveGroupDualNames(sym)
	if isGroupDecl {
		if newName[0] < 'A' || newName[0] > 'Z' {
			return nil, &RenameError{
				Path:   sym.File,
				Target: string(sym.FullName),
				Reason: fmt.Sprintf("group name %q must start with an ASCII capital letter", newName),
				Err:    ErrInvalidName,
			}
		}
		if string(msgFull.Name()) == newName {
			return &RenamePlan{Changes: map[string][]TextEdit{}}, nil
		}
	} else if sym.Name == newName {
		return &RenamePlan{Changes: map[string][]TextEdit{}}, nil
	}

	allRes := s.compileAllVisiblePartial(false, originPath, sym.File)
	scanFiles := s.scanFilesForTarget(allRes, false)

	newFullName := joinScope(sym.Parent, newName)
	newGroupMsgFull := joinScope(sym.Parent, newName)
	newGroupFldFull := joinScope(sym.Parent, strings.ToLower(newName))

	// 1. Direct C++ same-scope & sibling-injected enum-value collision check!
	if allRes != nil && allRes.Symbols() != nil {
		if isGroupDecl {
			for _, checkFull := range []protoreflect.FullName{newGroupMsgFull, newGroupFldFull} {
				if existing, ok := allRes.Symbols().LookupByFullName(checkFull); ok &&
					existing.FullName != msgFull && existing.FullName != fldFull {
					return nil, &RenameError{
						Path:   sym.File,
						Target: string(sym.FullName),
						Reason: fmt.Sprintf("group %q collides with %q in %s", newName, existing.FullName, existing.File),
						Err:    ErrRenameConflict,
					}
				}
			}
		} else if existing, ok := allRes.Symbols().LookupByFullName(newFullName); ok && existing.FullName != sym.FullName {
			return nil, &RenameError{
				Path:   sym.File,
				Target: string(sym.FullName),
				Reason: fmt.Sprintf("%q already exists in scope (%s)", newFullName, existing.File),
				Err:    ErrRenameConflict,
			}
		}
	}

	// 2. Check CST-level siblings & reserved names on the enclosing Message or Enum
	// (covers both valid files and incomplete buffers!).
	if conflictReason := checkCSTEnclosingReservedAndSiblings(defLayout, defDecls, sym, newName, isGroupDecl); conflictReason != "" {
		return nil, &RenameError{
			Path:   sym.File,
			Target: string(sym.FullName),
			Reason: conflictReason,
			Err:    ErrRenameConflict,
		}
	}

	// 3. Gather declaration and reference edits across all scanned files!
	changes := make(map[string][]TextEdit)
	addEdit := func(fp string, sp span.Span, text string) error {
		if s.IsReadOnly(fp) {
			return &RenameError{
				Path:   fp,
				Target: string(sym.FullName),
				Reason: fmt.Sprintf("reference in read-only file %s cannot be modified", fp),
				Err:    ErrReadOnly,
			}
		}
		changes[fp] = append(changes[fp], TextEdit{Span: sp, NewText: text})
		return nil
	}

	if err := addEdit(sym.File, sym.NameSpan, newName); err != nil {
		return nil, err
	}

	for _, fp := range scanFiles {
		if preDF, ok := s.prebuiltDescriptor(fp); ok {
			if s.prebuiltDescriptorReferencesSymbol(preDF, sym.FullName, msgFull, fldFull, isGroupDecl) {
				return nil, &RenameError{
					Path:   fp,
					Target: string(sym.FullName),
					Reason: fmt.Sprintf("reference in read-only file %s cannot be modified", fp),
					Err:    ErrReadOnly,
				}
			}
			continue
		}
		t, tErr := s.Tree(fp)
		if tErr != nil {
			continue
		}
		for _, ref := range s.collectFileReferences(fp, t, allRes) {
			if isGroupDecl {
				if ref.targetFullName == msgFull {
					if err := addEdit(fp, ref.identSpan, newName); err != nil {
						return nil, err
					}
				} else if ref.targetFullName == fldFull {
					repText := strings.ToLower(newName)
					if !ref.isBracketed && len(ref.segs) == 1 && ref.segs[0].text == string(msgFull.Name()) {
						repText = newName
					}
					if err := addEdit(fp, ref.identSpan, repText); err != nil {
						return nil, err
					}
				} else if subSp, ok := matchParentMessagePrefixSpan(ref, msgFull); ok {
					if err := addEdit(fp, subSp, newName); err != nil {
						return nil, err
					}
				}
				continue
			}

			if ref.targetFullName == sym.FullName {
				if err := addEdit(fp, ref.identSpan, newName); err != nil {
					return nil, err
				}
			} else if subSp, ok := matchParentMessagePrefixSpan(ref, sym.FullName); ok {
				if err := addEdit(fp, subSp, newName); err != nil {
					return nil, err
				}
			}
		}
	}

	plan, err := normalizeRenamePlan(originPath, string(sym.FullName), changes)
	if err != nil {
		return nil, err
	}

	remap := func(ref fileRefOccurrence) protoreflect.FullName {
		fn := ref.targetFullName
		if isGroupDecl {
			if fn == msgFull {
				return newGroupMsgFull
			}
			if fn == fldFull {
				return newGroupFldFull
			}
			msgPref := string(msgFull) + "."
			if strings.HasPrefix(string(fn), msgPref) {
				return protoreflect.FullName(string(newGroupMsgFull) + "." + strings.TrimPrefix(string(fn), msgPref))
			}
			return fn
		}
		if fn == sym.FullName {
			return newFullName
		}
		symPref := string(sym.FullName) + "."
		if strings.HasPrefix(string(fn), symPref) {
			return protoreflect.FullName(string(newFullName) + "." + strings.TrimPrefix(string(fn), symPref))
		}
		return fn
	}

	if err := s.verifyPostRenameSoundness(sym.File, string(sym.FullName), false, scanFiles, allRes, plan, remap); err != nil {
		return nil, err
	}
	return plan, nil
}

func (s *Snapshot) verifyPostRenameSoundness(
	originPath string,
	targetLabel string,
	includeWKTs bool,
	scanFiles []string,
	preRes *compile.Result,
	plan *RenamePlan,
	remap func(fileRefOccurrence) protoreflect.FullName,
) error {
	candSnap, err := s.ApplyRename(plan)
	if err != nil {
		return err
	}
	postRes := candSnap.compileAllVisiblePartial(includeWKTs, originPath)
	if postRes == nil {
		return nil
	}

	// 1. Reject any newly introduced error diagnostic (duplicates, enum siblings,
	// reserved names, map-entry/json_name/enum-prefix conflicts, shadowing, broken refs).
	type fileDiagKey struct {
		file string
		code diag.Code
	}
	preErrCounts := make(map[fileDiagKey]int)
	if preRes != nil {
		for _, d := range preRes.Diagnostics() {
			if d.Severity == diag.SeverityError {
				preErrCounts[fileDiagKey{file: d.File, code: d.Code}]++
			}
		}
	}
	postErrCounts := make(map[fileDiagKey]int)
	for _, d := range postRes.Diagnostics() {
		if d.Severity != diag.SeverityError {
			continue
		}
		k := fileDiagKey{file: d.File, code: d.Code}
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
	// inner-scope shadowing of renamed symbols AND inner-to-outer hijacking of
	// unrelated outer references!).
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
		}
	}

	return nil
}

func checkCSTEnclosingReservedAndSiblings(layout cursorTreeLayout, decls []cstDeclEntry, sym *SymbolInfo, newName string, isGroupDecl bool) string {
	candidates := []string{newName}
	if isGroupDecl && strings.ToLower(newName) != newName {
		candidates = append(candidates, strings.ToLower(newName))
	}
	for _, d := range decls {
		for _, cand := range candidates {
			if d.fullName == joinScope(sym.Parent, cand) && d.nameSpan != sym.NameSpan {
				return fmt.Sprintf("%q is already declared in %q", cand, sym.Parent)
			}
		}
	}

	tree := layout.treeAtOffset(sym.NameSpan.Start)
	if tree == nil {
		return ""
	}
	structRoot := layout.effectiveStructTree().Root()

	// Check reserved field/enum-value names on the enclosing Message or Enum node!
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

func (s *Snapshot) prebuiltDescriptorReferencesPackage(
	df *descriptor.File,
	oldPkg protoreflect.FullName,
	allRes *compile.Result,
) bool {
	if df == nil || oldPkg == "" {
		return false
	}
	matched := false
	s.walkPrebuiltDescriptorReferences(df, allRes, func(_ protoreflect.FullName, refPkg protoreflect.FullName) bool {
		if refPkg == oldPkg {
			matched = true
			return false
		}
		return true
	})
	return matched
}

func (s *Snapshot) prebuiltDescriptorReferencesSymbol(
	df *descriptor.File,
	symFull protoreflect.FullName,
	msgFull protoreflect.FullName,
	fldFull protoreflect.FullName,
	isGroupDecl bool,
) bool {
	if df == nil {
		return false
	}
	matched := false
	s.walkPrebuiltDescriptorReferences(df, nil, func(refFull protoreflect.FullName, _ protoreflect.FullName) bool {
		if isGroupDecl {
			if refFull == msgFull || refFull == fldFull || strings.HasPrefix(string(refFull), string(msgFull)+".") {
				matched = true
				return false
			}
			return true
		}
		if refFull == symFull || strings.HasPrefix(string(refFull), string(symFull)+".") {
			matched = true
			return false
		}
		return true
	})
	return matched
}

func (s *Snapshot) walkPrebuiltDescriptorReferences(
	df *descriptor.File,
	allRes *compile.Result,
	visit func(refFull protoreflect.FullName, refPkg protoreflect.FullName) bool,
) {
	stopped := false
	emitDesc := func(d protoreflect.Descriptor) {
		if stopped || d == nil {
			return
		}
		var pkg protoreflect.FullName
		if pf := d.ParentFile(); pf != nil {
			if _, isMaterialized := pf.(*descriptor.File); !isMaterialized {
				p := pf.Path()
				if _, ok := s.prebuiltDescriptor(p); !ok && !s.Exists(p) {
					return
				}
			}
			pkg = pf.Package()
		}
		if !visit(d.FullName(), pkg) {
			stopped = true
		}
	}
	emitFullName := func(fn protoreflect.FullName) {
		if stopped || fn == "" {
			return
		}
		var pkg protoreflect.FullName
		if allRes != nil && allRes.Symbols() != nil {
			if sym, ok := allRes.Symbols().LookupByFullName(fn); ok && sym.File != "" {
				pkg = s.definingPackageOfFile(sym.File, allRes)
			}
		}
		if pkg == "" {
			if d, ok := s.findFallbackDescriptorByName(fn); ok && d.ParentFile() != nil {
				pkg = d.ParentFile().Package()
			}
		}
		if !visit(fn, pkg) {
			stopped = true
		}
	}

	for _, fn := range df.ReferencedSymbols() {
		emitFullName(fn)
		if stopped {
			return
		}
	}

	var walkOptionsMsg func(m protoreflect.Message)
	walkOptionsMsg = func(m protoreflect.Message) {
		if stopped || m == nil || !m.IsValid() {
			return
		}
		if m.Descriptor().FullName() == "google.protobuf.Any" {
			if urlFD := m.Descriptor().Fields().ByNumber(1); urlFD != nil && urlFD.Kind() == protoreflect.StringKind && m.Has(urlFD) {
				rawURL := m.Get(urlFD).String()
				if slash := strings.LastIndexByte(rawURL, '/'); slash >= 0 && slash+1 < len(rawURL) {
					emitFullName(protoreflect.FullName(strings.TrimPrefix(rawURL[slash+1:], ".")))
				}
			}
		}
		m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
			if stopped {
				return false
			}
			emitDesc(fd)
			if stopped {
				return false
			}
			if fd.IsMap() {
				valFD := fd.MapValue()
				v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
					if stopped {
						return false
					}
					if valFD.Kind() == protoreflect.EnumKind && valFD.Enum() != nil {
						emitDesc(valFD.Enum())
						if ev := valFD.Enum().Values().ByNumber(mv.Enum()); ev != nil {
							emitDesc(ev)
						}
					} else if valFD.Message() != nil {
						emitDesc(valFD.Message())
						walkOptionsMsg(mv.Message())
					}
					return !stopped
				})
				return !stopped
			}
			if fd.IsList() {
				lst := v.List()
				for i := 0; i < lst.Len() && !stopped; i++ {
					elem := lst.Get(i)
					if fd.Kind() == protoreflect.EnumKind && fd.Enum() != nil {
						emitDesc(fd.Enum())
						if ev := fd.Enum().Values().ByNumber(elem.Enum()); ev != nil {
							emitDesc(ev)
						}
					} else if fd.Message() != nil {
						emitDesc(fd.Message())
						walkOptionsMsg(elem.Message())
					}
				}
				return !stopped
			}
			if fd.Kind() == protoreflect.EnumKind && fd.Enum() != nil {
				emitDesc(fd.Enum())
				if ev := fd.Enum().Values().ByNumber(v.Enum()); ev != nil {
					emitDesc(ev)
				}
			} else if fd.Message() != nil {
				emitDesc(fd.Message())
				walkOptionsMsg(v.Message())
			}
			return !stopped
		})
	}
	inspectOpts := func(opts protoreflect.ProtoMessage) {
		if stopped || opts == nil {
			return
		}
		walkOptionsMsg(opts.ProtoReflect())
	}

	inspectOpts(df.Options())
	inspectField := func(fld protoreflect.FieldDescriptor) {
		if stopped {
			return
		}
		if fld.IsExtension() {
			emitDesc(fld.ContainingMessage())
		}
		emitDesc(fld.Message())
		emitDesc(fld.Enum())
		if fld.HasDefault() && fld.Kind() == protoreflect.EnumKind {
			emitDesc(fld.DefaultEnumValue())
		}
		inspectOpts(fld.Options())
	}
	inspectEnum := func(ed protoreflect.EnumDescriptor) {
		if stopped {
			return
		}
		inspectOpts(ed.Options())
		vals := ed.Values()
		for i := 0; i < vals.Len() && !stopped; i++ {
			inspectOpts(vals.Get(i).Options())
		}
	}
	var inspectMsg func(md protoreflect.MessageDescriptor)
	inspectMsg = func(md protoreflect.MessageDescriptor) {
		if stopped {
			return
		}
		inspectOpts(md.Options())
		for i := 0; i < md.ExtensionRanges().Len() && !stopped; i++ {
			inspectOpts(md.ExtensionRangeOptions(i))
		}
		oneofs := md.Oneofs()
		for i := 0; i < oneofs.Len() && !stopped; i++ {
			inspectOpts(oneofs.Get(i).Options())
		}
		flds := md.Fields()
		for i := 0; i < flds.Len() && !stopped; i++ {
			inspectField(flds.Get(i))
		}
		exts := md.Extensions()
		for i := 0; i < exts.Len() && !stopped; i++ {
			inspectField(exts.Get(i))
		}
		enums := md.Enums()
		for i := 0; i < enums.Len() && !stopped; i++ {
			inspectEnum(enums.Get(i))
		}
		nested := md.Messages()
		for i := 0; i < nested.Len() && !stopped; i++ {
			inspectMsg(nested.Get(i))
		}
	}

	enums := df.Enums()
	for i := 0; i < enums.Len() && !stopped; i++ {
		inspectEnum(enums.Get(i))
	}
	msgs := df.Messages()
	for i := 0; i < msgs.Len() && !stopped; i++ {
		inspectMsg(msgs.Get(i))
	}
	exts := df.Extensions()
	for i := 0; i < exts.Len() && !stopped; i++ {
		inspectField(exts.Get(i))
	}
	svcs := df.Services()
	for i := 0; i < svcs.Len() && !stopped; i++ {
		sd := svcs.Get(i)
		inspectOpts(sd.Options())
		meths := sd.Methods()
		for j := 0; j < meths.Len() && !stopped; j++ {
			m := meths.Get(j)
			emitDesc(m.Input())
			emitDesc(m.Output())
			inspectOpts(m.Options())
		}
	}
}
