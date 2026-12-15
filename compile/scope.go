package compile

import (
	"fmt"
	"strings"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	maxPackageLength = 511
	maxPackageDots   = 100
)

// SymbolKind classifies a declaration in the C++ lexical symbol table.
type SymbolKind uint8

const (
	symbolNone SymbolKind = iota
	SymbolPackage
	SymbolSubpackage
	SymbolMessage
	SymbolEnum
	SymbolEnumValue
	SymbolField
	SymbolExtension
	SymbolOneof
	SymbolService
	SymbolMethod
)

// IsType reports whether k is a message or enum type declaration.
func (k SymbolKind) IsType() bool {
	return k == SymbolMessage || k == SymbolEnum
}

// IsPackage reports whether k is a full package or ancestor subpackage.
func (k SymbolKind) IsPackage() bool {
	return k == SymbolPackage || k == SymbolSubpackage
}

// IsAggregate reports whether k can contain nested declarations during compound
// relative symbol lookup (message, enum, package/subpackage, or service).
func (k SymbolKind) IsAggregate() bool {
	return k.IsType() || k.IsPackage() || k == SymbolService
}

func (k SymbolKind) scopeClass() descriptor.ScopeSymbolClass {
	switch {
	case k == symbolNone:
		return descriptor.ScopeSymbolNone
	case k.IsType():
		return descriptor.ScopeSymbolType
	case k.IsAggregate():
		return descriptor.ScopeSymbolAggregate
	default:
		return descriptor.ScopeSymbolValue
	}
}

// Symbol represents a named declaration registered in SymbolTable.
type Symbol struct {
	FullName    protoreflect.FullName
	Name        string
	Parent      protoreflect.FullName
	EnumParent  protoreflect.FullName // non-empty only for SymbolEnumValue
	Kind        SymbolKind
	File        string
	Span        span.Span
	NameSpan    span.Span
	IsMapEntry  bool
	IsSynthetic bool
}

// ResolveMode controls whether single-identifier relative lookup skips
// non-type declarations in enclosing scopes (`LookupTypes`) or stops at the
// first matching symbol of any kind (`LookupAll`).
type ResolveMode uint8

const (
	LookupAll ResolveMode = iota
	LookupTypes
)

// LookupStatus classifies the outcome of a symbol lookup.
type LookupStatus uint8

const (
	LookupOK LookupStatus = iota
	LookupNotFound
	LookupShadowedAggregate
	LookupNotImported
)

// LookupResult describes the outcome of SymbolTable.Resolve.
type LookupResult struct {
	Status       LookupStatus
	Symbol       *Symbol
	ResolvedName protoreflect.FullName
	Unimported   *Symbol
}

type enumValKey struct {
	enumFullName protoreflect.FullName
	valueName    string
}

type fileEnumValKey struct {
	file         string
	enumFullName protoreflect.FullName
	valueName    string
}

type fileRefTracker struct {
	usedFiles   map[string]bool
	usedSymbols []protoreflect.FullName
	seenSymbols map[protoreflect.FullName]bool
}

// SymbolTable is an immutable post-compilation view of full-name and C++
// sibling-injected scope tables, package file sets, and per-file symbol
// reference tracking.
type SymbolTable struct {
	resilient        bool
	byFull           map[protoreflect.FullName]*Symbol
	allByFull        map[protoreflect.FullName][]*Symbol
	pkgSymByFull     map[protoreflect.FullName]*Symbol
	regOrder         []*Symbol
	pkgFiles         map[protoreflect.FullName]map[string]bool
	enumValues       map[enumValKey]*Symbol
	enumValuesByFile map[fileEnumValKey]*Symbol
	refsByFile       map[string]*fileRefTracker
	extTagsByMsg     map[protoreflect.FullName]map[int32]*Symbol
}

func newSymbolTable() *SymbolTable {
	return &SymbolTable{
		byFull:           make(map[protoreflect.FullName]*Symbol),
		allByFull:        make(map[protoreflect.FullName][]*Symbol),
		pkgSymByFull:     make(map[protoreflect.FullName]*Symbol),
		pkgFiles:         make(map[protoreflect.FullName]map[string]bool),
		enumValues:       make(map[enumValKey]*Symbol),
		enumValuesByFile: make(map[fileEnumValKey]*Symbol),
		refsByFile:       make(map[string]*fileRefTracker),
		extTagsByMsg:     make(map[protoreflect.FullName]map[int32]*Symbol),
	}
}

// LookupByFullName returns a value copy of the Symbol registered at fullName
// (without import filtering).
func (t *SymbolTable) LookupByFullName(fullName protoreflect.FullName) (Symbol, bool) {
	if t == nil {
		return Symbol{}, false
	}
	sym := t.byFull[fullName]
	if sym == nil {
		return Symbol{}, false
	}
	return *sym, true
}

// LookupInFile returns a value copy of the first non-package Symbol declared
// at fullName inside file.
func (t *SymbolTable) LookupInFile(file string, fullName protoreflect.FullName) (Symbol, bool) {
	if sym := t.lookupInFilePtr(file, fullName); sym != nil && file != "" {
		return *sym, true
	}
	return Symbol{}, false
}

// SymbolsAt returns value copies of all non-package Symbols registered at
// fullName across all files in registration order.
func (t *SymbolTable) SymbolsAt(fullName protoreflect.FullName) []Symbol {
	if t == nil {
		return nil
	}
	all := t.allByFull[fullName]
	if len(all) == 0 {
		return nil
	}
	out := make([]Symbol, 0, len(all))
	for _, sym := range all {
		if sym != nil && !sym.Kind.IsPackage() {
			out = append(out, *sym)
		}
	}
	return out
}

func (t *SymbolTable) hasVisibleSiblingEnumValue(
	callerFile, edFile string,
	runtimeDeps, optionDeps map[string]bool,
	siblingFull, excludeEnum protoreflect.FullName,
) bool {
	if t == nil {
		return false
	}
	for _, sym := range t.allByFull[siblingFull] {
		if sym == nil || sym.Kind != SymbolEnumValue || sym.EnumParent == excludeEnum {
			continue
		}
		if sym.File == callerFile || runtimeDeps[sym.File] || optionDeps[sym.File] || (edFile != "" && sym.File == edFile) {
			return true
		}
	}
	return false
}

func (t *SymbolTable) lookupInFilePtr(file string, fullName protoreflect.FullName) *Symbol {
	if t == nil {
		return nil
	}
	if file == "" {
		return t.byFull[fullName]
	}
	for _, sym := range t.allByFull[fullName] {
		if sym != nil && sym.File == file && !sym.Kind.IsPackage() {
			return sym
		}
	}
	return nil
}

// LookupEnumValue returns a value copy of the SymbolEnumValue named valueName
// declared inside enumFullName.
func (t *SymbolTable) LookupEnumValue(enumFullName protoreflect.FullName, valueName string) (Symbol, bool) {
	if t == nil {
		return Symbol{}, false
	}
	sym := t.enumValues[enumValKey{enumFullName: enumFullName, valueName: valueName}]
	if sym == nil {
		return Symbol{}, false
	}
	return *sym, true
}

// LookupEnumValueInFile returns a value copy of the SymbolEnumValue named
// valueName declared inside enumFullName in file, falling back to
// LookupEnumValue only when file is empty.
func (t *SymbolTable) LookupEnumValueInFile(file string, enumFullName protoreflect.FullName, valueName string) (Symbol, bool) {
	if sym := t.lookupEnumValueInFilePtr(file, enumFullName, valueName); sym != nil {
		return *sym, true
	}
	return Symbol{}, false
}

func (t *SymbolTable) lookupEnumValueInFilePtr(file string, enumFullName protoreflect.FullName, valueName string) *Symbol {
	if t == nil {
		return nil
	}
	if file != "" {
		return t.enumValuesByFile[fileEnumValKey{file: file, enumFullName: enumFullName, valueName: valueName}]
	}
	return t.enumValues[enumValKey{enumFullName: enumFullName, valueName: valueName}]
}

// AllSymbols returns a fresh map of all registered symbols by value.
func (t *SymbolTable) AllSymbols() map[protoreflect.FullName]Symbol {
	if t == nil {
		return nil
	}
	out := make(map[protoreflect.FullName]Symbol, len(t.byFull))
	for fn, sym := range t.byFull {
		if sym != nil {
			out[fn] = *sym
		}
	}
	return out
}

func (t *SymbolTable) registerPackage(file string, pkg string, sp span.Span, bag *diag.Bag) bool {
	if t == nil {
		return false
	}
	if pkg == "" {
		return true
	}
	ok := true
	if len(pkg) > maxPackageLength {
		bag.Add(diag.Diagnostic{
			Severity: diag.SeverityError,
			Code:     CodePackageInvalid,
			File:     file,
			Span:     sp,
			Message:  "Package name is too long. Exceeds 511chars.",
		})
		ok = false
	}
	if strings.Count(pkg, ".") > maxPackageDots {
		bag.Add(diag.Diagnostic{
			Severity: diag.SeverityError,
			Code:     CodePackageInvalid,
			File:     file,
			Span:     sp,
			Message:  "Exceeds Maximum Package Depth of 100",
		})
		ok = false
	}

	parts := strings.Split(pkg, ".")
	for _, part := range parts {
		if !token.IsIdent(part) {
			bag.Add(diag.Diagnostic{
				Severity: diag.SeverityError,
				Code:     CodePackageInvalid,
				File:     file,
				Span:     sp,
				Message:  fmt.Sprintf("Invalid package identifier segment %q in %q.", part, pkg),
			})
			return false
		}
	}

	var prefix string
	for i, part := range parts {
		if i == 0 {
			prefix = part
		} else {
			prefix = prefix + "." + part
		}
		fn := protoreflect.FullName(prefix)
		kind := SymbolSubpackage
		if i == len(parts)-1 {
			kind = SymbolPackage
		}
		if existing := t.byFull[fn]; existing != nil {
			if !existing.Kind.IsPackage() {
				bag.Add(diag.Diagnostic{
					Severity: diag.SeverityError,
					Code:     CodeSymbolDuplicate,
					File:     file,
					Span:     sp,
					Message:  fmt.Sprintf("%q is already defined (as something other than a package) in file %q.", fn, existing.File),
					Labels: []diag.Label{
						{File: existing.File, Span: existing.NameSpan, Message: "previous definition here"},
					},
				})
				ok = false
			} else if kind == SymbolPackage {
				existing.Kind = SymbolPackage
			}
		} else {
			pkgSym := &Symbol{
				FullName: fn,
				Name:     part,
				Parent:   fn.Parent(),
				Kind:     kind,
				File:     file,
				Span:     sp,
				NameSpan: sp,
			}
			t.byFull[fn] = pkgSym
			t.pkgSymByFull[fn] = pkgSym
		}
		if ps := t.pkgSymByFull[fn]; ps == nil {
			t.pkgSymByFull[fn] = &Symbol{
				FullName: fn,
				Name:     part,
				Parent:   fn.Parent(),
				Kind:     kind,
				File:     file,
				Span:     sp,
				NameSpan: sp,
			}
		} else if kind == SymbolPackage {
			ps.Kind = SymbolPackage
		}
		files := t.pkgFiles[fn]
		if files == nil {
			files = make(map[string]bool)
			t.pkgFiles[fn] = files
		}
		files[file] = true
	}
	return ok
}

func (t *SymbolTable) register(sym *Symbol, bag *diag.Bag) bool {
	if t == nil || sym == nil || sym.Name == "" {
		return false
	}
	dupInSameEnum := false
	if sym.Kind == SymbolEnumValue && sym.EnumParent != "" {
		if sym.File != "" {
			fKey := fileEnumValKey{file: sym.File, enumFullName: sym.EnumParent, valueName: sym.Name}
			if _, exists := t.enumValuesByFile[fKey]; exists {
				dupInSameEnum = true
			} else {
				t.enumValuesByFile[fKey] = sym
			}
		}
		key := enumValKey{enumFullName: sym.EnumParent, valueName: sym.Name}
		if prev, exists := t.enumValues[key]; exists {
			if prev.File == sym.File {
				dupInSameEnum = true
			}
		} else {
			t.enumValues[key] = sym
		}
	}

	recordPerFile := func() {
		if sym.File == "" {
			return
		}
		for _, prev := range t.allByFull[sym.FullName] {
			if prev != nil && prev.File == sym.File {
				if prev.Kind != SymbolEnumValue || sym.Kind != SymbolEnumValue {
					return
				}
			}
		}
		t.allByFull[sym.FullName] = append(t.allByFull[sym.FullName], sym)
	}

	if existing := t.byFull[sym.FullName]; existing != nil {
		var msg string
		if existing.Kind.IsPackage() {
			msg = fmt.Sprintf("%q is already defined (as a package) in file %q.", sym.FullName, existing.File)
		} else if existing.File == sym.File {
			if sym.Parent == "" {
				msg = fmt.Sprintf("%q is already defined.", sym.Name)
			} else {
				msg = fmt.Sprintf("%q is already defined in %q.", sym.Name, sym.Parent)
			}
		} else {
			msg = fmt.Sprintf("%q is already defined in file %q.", sym.FullName, existing.File)
		}
		bag.Add(diag.Diagnostic{
			Severity: diag.SeverityError,
			Code:     CodeSymbolDuplicate,
			File:     sym.File,
			Span:     sym.NameSpan,
			Message:  msg,
			Labels: []diag.Label{
				{File: existing.File, Span: existing.NameSpan, Message: "previous definition here"},
			},
		})
		if sym.Kind == SymbolEnumValue && !dupInSameEnum && sym.EnumParent != "" {
			bag.Add(diag.Diagnostic{
				Severity: diag.SeverityError,
				Code:     CodeSymbolEnumSibling,
				File:     sym.File,
				Span:     sym.NameSpan,
				Message: fmt.Sprintf(
					"Note that enum values use C++ scoping rules, meaning that enum values are siblings of their type, not children of it.  Therefore, %q must be unique within %q, not just within %q.",
					sym.Name, sym.Parent, sym.EnumParent,
				),
			})
		}
		if existing.File != sym.File {
			recordPerFile()
		}
		return false
	}

	t.byFull[sym.FullName] = sym
	recordPerFile()
	t.regOrder = append(t.regOrder, sym)
	return true
}

func (t *SymbolTable) registerExtensionNumber(extendeeFullName protoreflect.FullName, num int32, sym *Symbol) *Symbol {
	if t == nil {
		return nil
	}
	byNum := t.extTagsByMsg[extendeeFullName]
	if byNum == nil {
		byNum = make(map[int32]*Symbol)
		t.extTagsByMsg[extendeeFullName] = byNum
	}
	if prev := byNum[num]; prev != nil {
		return prev
	}
	byNum[num] = sym
	return nil
}

func (t *SymbolTable) recordReference(fromFile string, sym *Symbol) {
	if t == nil || sym == nil || sym.Kind.IsPackage() || fromFile == "" {
		return
	}
	tr := t.trackerFor(fromFile)
	if sym.File != "" {
		tr.usedFiles[sym.File] = true
	}
	if sym.FullName != "" && !tr.seenSymbols[sym.FullName] {
		tr.seenSymbols[sym.FullName] = true
		tr.usedSymbols = append(tr.usedSymbols, sym.FullName)
	}
}

func (t *SymbolTable) recordSymbolOnly(fromFile string, fn protoreflect.FullName) {
	if t == nil || fromFile == "" || fn == "" {
		return
	}
	tr := t.trackerFor(fromFile)
	if !tr.seenSymbols[fn] {
		tr.seenSymbols[fn] = true
		tr.usedSymbols = append(tr.usedSymbols, fn)
	}
}

func (t *SymbolTable) recordFileUsed(fromFile, depFile string) {
	if t == nil || fromFile == "" || depFile == "" {
		return
	}
	t.trackerFor(fromFile).usedFiles[depFile] = true
}

// IsFileUsed reports whether fromFile referenced any symbol in depFile.
func (t *SymbolTable) IsFileUsed(fromFile, depFile string) bool {
	if t == nil {
		return false
	}
	tr := t.refsByFile[fromFile]
	return tr != nil && tr.usedFiles[depFile]
}

// ReferencedSymbols returns all distinct non-package symbol FullNames resolved
// from fromFile in resolution order.
func (t *SymbolTable) ReferencedSymbols(fromFile string) []protoreflect.FullName {
	if t == nil {
		return nil
	}
	tr := t.refsByFile[fromFile]
	if tr == nil {
		return nil
	}
	out := make([]protoreflect.FullName, len(tr.usedSymbols))
	copy(out, tr.usedSymbols)
	return out
}

func (t *SymbolTable) trackerFor(file string) *fileRefTracker {
	tr := t.refsByFile[file]
	if tr == nil {
		tr = &fileRefTracker{
			usedFiles:   make(map[string]bool),
			seenSymbols: make(map[protoreflect.FullName]bool),
		}
		t.refsByFile[file] = tr
	}
	return tr
}

func (t *SymbolTable) lookup(
	fromFile string,
	rtDeps map[string]bool,
	optDeps map[string]bool,
	name string,
	relativeTo protoreflect.FullName,
	mode ResolveMode,
	allowOptionExt bool,
) LookupResult {
	return t.lookupInternal(fromFile, rtDeps, optDeps, name, relativeTo, mode, allowOptionExt, true)
}

// Resolve performs non-backtracking C++ lexical scope resolution and
// import-closure gating without recording file or symbol references on t,
// returning defensive copies of matched Symbol records so concurrent read-only
// queries over shared compilation results are race- and mutation-safe:
//   - Symbols in fromFile or rtDeps are always accessible.
//   - Symbols in optDeps (and not rtDeps) are accessible iff allowOptionExt is
//     true and the symbol is a field/extension declaration (or is a package
//     namespace defined by fromFile, rtDeps, or optDeps).
func (t *SymbolTable) Resolve(
	fromFile string,
	rtDeps map[string]bool,
	optDeps map[string]bool,
	name string,
	relativeTo protoreflect.FullName,
	mode ResolveMode,
	allowOptionExt bool,
) LookupResult {
	res := t.lookupInternal(fromFile, rtDeps, optDeps, name, relativeTo, mode, allowOptionExt, false)
	if res.Symbol != nil {
		cp := *res.Symbol
		res.Symbol = &cp
	}
	if res.Unimported != nil {
		cp := *res.Unimported
		res.Unimported = &cp
	}
	return res
}

func (t *SymbolTable) lookupInternal(
	fromFile string,
	rtDeps map[string]bool,
	optDeps map[string]bool,
	name string,
	relativeTo protoreflect.FullName,
	mode ResolveMode,
	allowOptionExt bool,
	record bool,
) LookupResult {
	if t == nil || name == "" {
		return LookupResult{Status: LookupNotFound}
	}

	// Symbols from `import option`-only dependencies (`optDeps \ rtDeps`) are
	// visible only as package namespaces or leaf option field/extension symbols,
	// never as first-segment `SymbolMessage` aggregate containers: relative
	// references to extensions nested in an `import option` message require
	// package qualification outside the root package, and `import option`
	// messages never shadow outer or root packages.
	isVisible := func(fn protoreflect.FullName, sym *Symbol) bool {
		if sym == nil {
			return false
		}
		if sym.Kind.IsPackage() {
			files := t.pkgFiles[fn]
			if files[fromFile] {
				return true
			}
			for f := range files {
				if rtDeps[f] || optDeps[f] {
					return true
				}
			}
			return false
		}
		if sym.File == fromFile || rtDeps[sym.File] {
			return true
		}
		return allowOptionExt && optDeps[sym.File] && (sym.Kind == SymbolExtension || sym.Kind == SymbolField)
	}

	var firstUnimported *Symbol
	probe := func(fn protoreflect.FullName) (visible *Symbol, unimp *Symbol) {
		sym := t.byFull[fn]
		if sym != nil && isVisible(fn, sym) {
			return sym, nil
		}
		if t.resilient {
			for _, alt := range t.allByFull[fn] {
				if alt != nil && isVisible(fn, alt) {
					return alt, nil
				}
			}
			if ps := t.pkgSymByFull[fn]; ps != nil && isVisible(fn, ps) {
				return ps, nil
			}
		}
		if sym == nil && t.resilient {
			if alts := t.allByFull[fn]; len(alts) > 0 {
				sym = alts[0]
			} else if ps := t.pkgSymByFull[fn]; ps != nil {
				sym = ps
			}
		}
		if sym == nil {
			return nil, nil
		}
		if firstUnimported == nil {
			firstUnimported = sym
		}
		return nil, sym
	}

	finishRoot := func(fn protoreflect.FullName) LookupResult {
		if sym, unimp := probe(fn); sym != nil {
			if record {
				t.recordReference(fromFile, sym)
			}
			return LookupResult{
				Status:       LookupOK,
				Symbol:       sym,
				ResolvedName: fn,
			}
		} else if unimp != nil {
			return LookupResult{
				Status:       LookupNotImported,
				ResolvedName: fn,
				Unimported:   unimp,
			}
		}
		if firstUnimported != nil {
			return LookupResult{
				Status:       LookupNotImported,
				ResolvedName: fn,
				Unimported:   firstUnimported,
			}
		}
		return LookupResult{Status: LookupNotFound}
	}

	var matchedSym *Symbol
	cand, matchedInScope, committedAggregate := descriptor.ResolveScopedName(name, relativeTo, mode == LookupTypes, func(fn protoreflect.FullName) descriptor.ScopeSymbolClass {
		sym, _ := probe(fn)
		if sym == nil {
			return descriptor.ScopeSymbolNone
		}
		matchedSym = sym
		return sym.Kind.scopeClass()
	})
	if !matchedInScope {
		return finishRoot(cand)
	}
	if committedAggregate {
		if fullSym, fullUnimp := probe(cand); fullSym != nil {
			if record {
				t.recordReference(fromFile, fullSym)
			}
			return LookupResult{
				Status:       LookupOK,
				Symbol:       fullSym,
				ResolvedName: cand,
			}
		} else if fullUnimp != nil {
			return LookupResult{
				Status:       LookupNotImported,
				ResolvedName: cand,
				Unimported:   fullUnimp,
			}
		}
		return LookupResult{
			Status:       LookupShadowedAggregate,
			ResolvedName: cand,
		}
	}
	if record {
		t.recordReference(fromFile, matchedSym)
	}
	return LookupResult{
		Status:       LookupOK,
		Symbol:       matchedSym,
		ResolvedName: cand,
	}
}
