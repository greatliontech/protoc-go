package workspace

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// DocumentSymbol represents a hierarchical declaration outline node inside a
// single .proto file.
type DocumentSymbol struct {
	Name          string
	Detail        string
	Kind          compile.SymbolKind
	Deprecated    bool
	Span          span.Span
	SelectionSpan span.Span
	Children      []DocumentSymbol
}

// WorkspaceSymbol represents a flat workspace-wide symbol search result.
type WorkspaceSymbol struct {
	Name          string
	FullName      protoreflect.FullName
	ContainerName protoreflect.FullName
	File          string
	Kind          compile.SymbolKind
	Deprecated    bool
	Span          span.Span
	SelectionSpan span.Span
}

// DocumentHighlightKind classifies a single-file highlight occurrence.
type DocumentHighlightKind uint8

const (
	HighlightText DocumentHighlightKind = iota + 1
	HighlightRead
	HighlightWrite
)

// String returns a short identifier for k.
func (k DocumentHighlightKind) String() string {
	switch k {
	case HighlightText:
		return "text"
	case HighlightRead:
		return "read"
	case HighlightWrite:
		return "write"
	default:
		return "unknown"
	}
}

// DocumentHighlight pairs a byte Span in a single .proto file with its read/write role.
type DocumentHighlight struct {
	Span span.Span
	Kind DocumentHighlightKind
}

// SemanticTokenKind classifies a lexical or syntactic token for semantic highlighting.
type SemanticTokenKind uint8

const (
	SemKeyword SemanticTokenKind = iota + 1
	SemModifier
	SemNamespace
	SemType
	SemEnum
	SemEnumMember
	SemService
	SemMethod
	SemProperty
	SemDecorator
	SemString
	SemNumber
	SemComment
)

// String returns the canonical token-kind name for k.
func (k SemanticTokenKind) String() string {
	switch k {
	case SemKeyword:
		return "keyword"
	case SemModifier:
		return "modifier"
	case SemNamespace:
		return "namespace"
	case SemType:
		return "type"
	case SemEnum:
		return "enum"
	case SemEnumMember:
		return "enumMember"
	case SemService:
		return "service"
	case SemMethod:
		return "method"
	case SemProperty:
		return "property"
	case SemDecorator:
		return "decorator"
	case SemString:
		return "string"
	case SemNumber:
		return "number"
	case SemComment:
		return "comment"
	default:
		return "unknown"
	}
}

// SemanticTokenModifiers is a bitmask of semantic attributes on a SemanticToken.
type SemanticTokenModifiers uint8

const (
	SemModDeclaration SemanticTokenModifiers = 1 << iota
	SemModReadOnly
	SemModDeprecated
	SemModDefaultLibrary
)

// SemanticToken pairs a non-empty byte Span with its SemanticTokenKind and modifiers.
type SemanticToken struct {
	Span      span.Span
	Kind      SemanticTokenKind
	Modifiers SemanticTokenModifiers
}

// FoldingKind classifies a foldable source region.
type FoldingKind uint8

const (
	FoldRegion FoldingKind = iota + 1
	FoldImports
	FoldComment
)

// String returns a short identifier for k.
func (k FoldingKind) String() string {
	switch k {
	case FoldRegion:
		return "region"
	case FoldImports:
		return "imports"
	case FoldComment:
		return "comment"
	default:
		return "unknown"
	}
}

// FoldingRange represents a multi-line foldable byte Span in a .proto file.
type FoldingRange struct {
	Span span.Span
	Kind FoldingKind
}

// DocumentSymbols extracts the hierarchical declaration outline for path from
// its error-recovered CST.
func (s *Snapshot) DocumentSymbols(path string) ([]DocumentSymbol, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	return buildDocumentSymbols(u.tree), nil
}

// DocumentSymbolsFromTree extracts the hierarchical declaration outline directly
// from a parsed *syntax.Tree without allocating a Workspace or Snapshot.
func DocumentSymbolsFromTree(tree *syntax.Tree) []DocumentSymbol {
	return buildDocumentSymbols(tree)
}

func buildDocumentSymbols(tree *syntax.Tree) []DocumentSymbol {
	if tree == nil {
		return nil
	}
	stack := [][]DocumentSymbol{nil}
	pushFrame := func() {
		stack = append(stack, nil)
	}
	popFrameAndAppend := func(sym DocumentSymbol) {
		children := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		sym.Children = children
		stack[len(stack)-1] = append(stack[len(stack)-1], sym)
	}
	appendLeaf := func(sym DocumentSymbol) {
		stack[len(stack)-1] = append(stack[len(stack)-1], sym)
	}

	compile.WalkFile(tree, &compile.FileVisitor{
		OnPackage: func(pv compile.PackageVisit) {
			if pv.HasName {
				appendLeaf(DocumentSymbol{
					Name:          string(pv.Name),
					Kind:          compile.SymbolPackage,
					Span:          pv.DeclSpan,
					SelectionSpan: clampSelectionSpan(pv.DeclSpan, pv.NameSpan),
				})
			}
		},
		EnterMessage: func(mv compile.MessageVisit) bool {
			if !mv.HasName {
				return false
			}
			pushFrame()
			return true
		},
		LeaveMessage: func(mv compile.MessageVisit) {
			popFrameAndAppend(DocumentSymbol{
				Name:          mv.Name,
				Kind:          compile.SymbolMessage,
				Deprecated:    compile.HasDeprecatedOption(mv.Decl.Node()),
				Span:          mv.Span,
				SelectionSpan: clampSelectionSpan(mv.Span, mv.NameSpan),
			})
		},
		EnterGroup: func(gv compile.GroupVisit) bool {
			if !gv.HasName {
				return false
			}
			pushFrame()
			return true
		},
		LeaveGroup: func(gv compile.GroupVisit) {
			kind := compile.SymbolMessage
			if gv.IsExtension {
				kind = compile.SymbolExtension
			}
			popFrameAndAppend(DocumentSymbol{
				Name:          gv.Name,
				Detail:        "group",
				Kind:          kind,
				Deprecated:    compile.HasDeprecatedOption(gv.Decl.Node()),
				Span:          gv.Span,
				SelectionSpan: clampSelectionSpan(gv.Span, gv.NameSpan),
			})
		},
		EnterOneof: func(ov compile.OneofVisit) bool {
			if !ov.HasName {
				return false
			}
			pushFrame()
			return true
		},
		LeaveOneof: func(ov compile.OneofVisit) {
			popFrameAndAppend(DocumentSymbol{
				Name:          ov.Name,
				Kind:          compile.SymbolOneof,
				Deprecated:    compile.HasDeprecatedOption(ov.Decl.Node()),
				Span:          ov.Span,
				SelectionSpan: clampSelectionSpan(ov.Span, ov.NameSpan),
			})
		},
		EnterEnum: func(ev compile.EnumVisit) bool {
			if !ev.HasName {
				return false
			}
			pushFrame()
			return true
		},
		LeaveEnum: func(ev compile.EnumVisit) {
			popFrameAndAppend(DocumentSymbol{
				Name:          ev.Name,
				Kind:          compile.SymbolEnum,
				Deprecated:    compile.HasDeprecatedOption(ev.Decl.Node()),
				Span:          ev.Span,
				SelectionSpan: clampSelectionSpan(ev.Span, ev.NameSpan),
			})
		},
		EnterService: func(sv compile.ServiceVisit) bool {
			if !sv.HasName {
				return false
			}
			pushFrame()
			return true
		},
		LeaveService: func(sv compile.ServiceVisit) {
			popFrameAndAppend(DocumentSymbol{
				Name:          sv.Name,
				Kind:          compile.SymbolService,
				Deprecated:    compile.HasDeprecatedOption(sv.Decl.Node()),
				Span:          sv.Span,
				SelectionSpan: clampSelectionSpan(sv.Span, sv.NameSpan),
			})
		},
		OnField: func(fv compile.FieldVisit) {
			if !fv.HasName {
				return
			}
			var detail string
			if mt, mOK := fv.Decl.MapType(); mOK {
				var ks, vs string
				if kt, kOK := mt.KeyType(); kOK {
					ks = kt.Text()
				}
				if vt, vOK := mt.ValueType(); vOK {
					vs = vt.Text()
				}
				detail = fmt.Sprintf("map<%s, %s>", ks, vs)
			} else if tr, tOK := fv.Decl.TypeRef(); tOK {
				detail = tr.Text()
			}
			appendLeaf(DocumentSymbol{
				Name:          fv.Name,
				Detail:        detail,
				Kind:          fv.Kind,
				Deprecated:    compile.HasDeprecatedOption(fv.Decl.Node()),
				Span:          fv.Span,
				SelectionSpan: clampSelectionSpan(fv.Span, fv.NameSpan),
			})
		},
		OnEnumValue: func(vv compile.EnumValueVisit) {
			if !vv.HasName {
				return
			}
			var detail string
			if numEl, nOK := vv.Decl.NumberElement(); nOK {
				detail = strings.TrimSpace(elementText(numEl))
			}
			appendLeaf(DocumentSymbol{
				Name:          vv.Name,
				Detail:        detail,
				Kind:          compile.SymbolEnumValue,
				Deprecated:    compile.HasDeprecatedOption(vv.Decl.Node()),
				Span:          vv.Span,
				SelectionSpan: clampSelectionSpan(vv.Span, vv.NameSpan),
			})
		},
		OnMethod: func(mv compile.MethodVisit) {
			if !mv.HasName {
				return
			}
			var inStr, outStr string
			if it, iOK := mv.Decl.Input(); iOK {
				if tr, tOK := it.TypeRef(); tOK {
					inStr = tr.Text()
				}
			}
			if ot, oOK := mv.Decl.Output(); oOK {
				if tr, tOK := ot.TypeRef(); tOK {
					outStr = tr.Text()
				}
			}
			appendLeaf(DocumentSymbol{
				Name:          mv.Name,
				Detail:        fmt.Sprintf("(%s) returns (%s)", inStr, outStr),
				Kind:          compile.SymbolMethod,
				Deprecated:    compile.HasDeprecatedOption(mv.Decl.Node()),
				Span:          mv.Span,
				SelectionSpan: clampSelectionSpan(mv.Span, mv.NameSpan),
			})
		},
	})
	return stack[0]
}

func clampSelectionSpan(outer, sel span.Span) span.Span {
	s := max(sel.Start, outer.Start)
	e := min(max(sel.End, s), outer.End)
	return span.Span{Start: s, End: e}
}

// WorkspaceSymbols searches all active workspace and configured read-only
// dependency files for declarations matching query (case-insensitive substring
// on Name or FullName, or all symbols when query is empty).
func (s *Snapshot) WorkspaceSymbols(query string) ([]WorkspaceSymbol, error) {
	if s == nil || s.ws == nil {
		return nil, nil
	}
	needle := strings.ToLower(strings.TrimSpace(query))
	needleASCII := isASCIIString(needle)
	searchPaths := s.files
	if len(s.ws.readOnlyFiles) > 0 {
		searchPaths = make([]string, 0, len(s.files)+len(s.ws.readOnlyFiles))
		searchPaths = append(searchPaths, s.files...)
		for _, ro := range s.ws.readOnlyFiles {
			searchPaths = insertSortedUnique(searchPaths, ro)
		}
	}

	initCap := max(len(searchPaths)*2, 32)
	if needle == "" {
		initCap = max(len(searchPaths)*6, 32)
	}
	out := make([]WorkspaceSymbol, 0, initCap)
	for _, fp := range searchPaths {
		decls, _, err := s.fileDeclarations(fp)
		if err != nil {
			continue
		}
		for _, d := range decls {
			if needle != "" {
				full := string(d.fullName)
				if !containsFoldPrelowered(full, needle, needleASCII) &&
					(strings.HasSuffix(full, d.name) || !containsFoldPrelowered(d.name, needle, needleASCII)) {
					continue
				}
			}
			container := d.parent
			if d.kind == compile.SymbolEnumValue && d.enumParent != "" {
				container = d.enumParent
			}
			out = append(out, WorkspaceSymbol{
				Name:          d.name,
				FullName:      d.fullName,
				ContainerName: container,
				File:          fp,
				Kind:          d.kind,
				Deprecated:    d.deprecated,
				Span:          d.span,
				SelectionSpan: clampSelectionSpan(d.span, d.nameSpan),
			})
		}
	}

	slices.SortFunc(out, func(a, b WorkspaceSymbol) int {
		if c := cmp.Compare(a.File, b.File); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Span.Start, b.Span.Start); c != 0 {
			return c
		}
		return cmp.Compare(a.FullName, b.FullName)
	})
	return out, nil
}

func isASCIIString(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func containsFoldPrelowered(s, needleLower string, needleASCII bool) bool {
	if needleLower == "" {
		return true
	}
	if needleASCII {
		if len(s) < len(needleLower) {
			return false
		}
		n := len(needleLower)
		first := needleLower[0]
		limit := len(s) - n
		for i := 0; i <= limit; i++ {
			c := s[i]
			if c >= 0x80 {
				return strings.Contains(strings.ToLower(s), needleLower)
			}
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != first {
				continue
			}
			match := true
			for j := 1; j < n; j++ {
				sc := s[i+j]
				if sc >= 0x80 {
					return strings.Contains(strings.ToLower(s), needleLower)
				}
				if sc >= 'A' && sc <= 'Z' {
					sc += 'a' - 'A'
				}
				if sc != needleLower[j] {
					match = false
					break
				}
			}
			if match {
				return true
			}
		}
		for i := limit + 1; i < len(s); i++ {
			if s[i] >= 0x80 {
				return strings.Contains(strings.ToLower(s), needleLower)
			}
		}
		return false
	}
	return strings.Contains(strings.ToLower(s), needleLower)
}

// SemanticTokens classifies comments, contextual keywords, modifiers, types,
// declarations, options, strings, and numbers in path into strictly ordered,
// non-overlapping byte-offset SemanticTokens.
func (s *Snapshot) SemanticTokens(path string) ([]SemanticToken, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	compRes, _, _ := s.compileFilePartial(path)
	return buildSemanticTokens(path, u.tree, u.effectivePackages(), u.declarations(), s, compRes), nil
}

// SemanticTokensFromTree classifies comments, contextual keywords, modifiers,
// declarations, options, strings, and numbers directly from a parsed *syntax.Tree
// without allocating a Workspace or Snapshot.
func SemanticTokensFromTree(tree *syntax.Tree) []SemanticToken {
	if tree == nil {
		return nil
	}
	pkgs, _ := collectPackages(tree)
	return buildSemanticTokens(tree.File(), tree, pkgs, indexCSTDeclarations(tree), nil, nil)
}

func buildSemanticTokens(
	filePath string,
	tree *syntax.Tree,
	pkgs []compile.PackageVisit,
	decls []cstDeclEntry,
	s *Snapshot,
	compRes *compile.Result,
) []SemanticToken {
	if tree == nil {
		return nil
	}

	type classifiedSpan struct {
		kind SemanticTokenKind
		mods SemanticTokenModifiers
	}
	var fileBaseMods SemanticTokenModifiers
	if s != nil {
		if s.IsReadOnly(filePath) {
			fileBaseMods |= SemModReadOnly
		}
		if s.isUnshadowedCanonicalWKT(filePath) {
			fileBaseMods |= SemModDefaultLibrary
		}
	}

	// Pre-index declaration name spans and resolved reference spans for O(1) lookup!
	bySpan := make(map[span.Span]classifiedSpan, len(decls)*2+4)
	for _, pkgDecl := range pkgs {
		for _, isp := range pkgDecl.SegmentSpans {
			bySpan[isp] = classifiedSpan{
				kind: SemNamespace,
				mods: SemModDeclaration | fileBaseMods,
			}
		}
	}
	for _, d := range decls {
		mods := SemModDeclaration | fileBaseMods
		if prev, exists := bySpan[d.nameSpan]; exists {
			mods |= prev.mods
		}
		if d.deprecated || (s != nil &&
			!s.isShadowedDuplicateDecl(filePath, d.fullName, d.kind, d.enumParent, d.nameSpan) &&
			isNonSyntheticDescriptorDeprecated(s.findReflectDescriptor(filePath, d.fullName, d.enumParent, d.kind, compRes))) {
			mods |= SemModDeprecated
		}
		bySpan[d.nameSpan] = classifiedSpan{
			kind: symbolKindToSemantic(d.kind),
			mods: mods,
		}
	}
	if compRes != nil && s != nil {
		symbolMods := func(defFile string, full protoreflect.FullName, kind compile.SymbolKind, hintEnumParent protoreflect.FullName) SemanticTokenModifiers {
			var mods SemanticTokenModifiers
			enumParent := hintEnumParent
			info := s.lookupSymbolInfoInFile(defFile, full, kind, hintEnumParent, compRes)
			if info != nil {
				if info.EnumParent != "" {
					enumParent = info.EnumParent
				}
				if info.IsReadOnly {
					mods |= SemModReadOnly
				}
				if info.IsWKT {
					mods |= SemModDefaultLibrary
				}
			}
			if s.isSymbolOrGroupDeprecated(defFile, info, full, enumParent, kind, compRes) {
				mods |= SemModDeprecated
			}
			return mods
		}
		for _, r := range s.collectFileReferences(filePath, tree, compRes) {
			if r.identSpan.Len() > 0 {
				var kind SemanticTokenKind
				if r.targetKind == compile.SymbolField && isOptionReferenceSpan(tree, r.identSpan) {
					kind = SemDecorator
				} else if r.targetKind == compile.SymbolExtension {
					kind = SemDecorator
				} else {
					kind = symbolKindToSemantic(r.targetKind)
				}
				bySpan[r.identSpan] = classifiedSpan{
					kind: kind,
					mods: symbolMods(r.definingFile, r.targetFullName, r.targetKind, r.targetEnumParent),
				}
			}
			if !r.isBracketed && len(r.segs) > 1 {
				pkgSegs := r.packageSegmentCount()
				for segIdx := 0; segIdx < len(r.segs)-1; segIdx++ {
					seg := r.segs[segIdx]
					if seg.span.Len() <= 0 {
						continue
					}
					if segIdx < pkgSegs {
						bySpan[seg.span] = classifiedSpan{kind: SemNamespace}
						continue
					}
					prefixFull := stripTrailingComponents(r.targetFullName, len(r.segs)-1-segIdx)
					bySpan[seg.span] = classifiedSpan{
						kind: SemType,
						mods: symbolMods(r.definingFile, prefixFull, compile.SymbolMessage, ""),
					}
				}
			}
		}
	}

	out := make([]SemanticToken, 0, max(len(decls)*8, 32))
	appendTok := func(sp span.Span, kind SemanticTokenKind, mods SemanticTokenModifiers) {
		if sp.End <= sp.Start || kind == 0 {
			return
		}
		if len(out) > 0 && sp.Start < out[len(out)-1].Span.End {
			return
		}
		out = append(out, SemanticToken{Span: sp, Kind: kind, Modifiers: mods})
	}

	appendTrivia := func(tr cst.Trivia) {
		switch tr.Kind() {
		case token.TriviaLineComment, token.TriviaBlockComment:
			appendTok(tr.Span(), SemComment, 0)
		}
	}

	for tok := range tree.Root().Tokens() {
		for tr := range tok.Leading() {
			appendTrivia(tr)
		}
		if tok.Kind() != token.KindEOF {
			if cs, ok := bySpan[tok.Span()]; ok {
				appendTok(tok.Span(), cs.kind, cs.mods)
			} else if kind, mods := classifyContextualToken(tok, tree.Mode()); kind != 0 {
				appendTok(tok.Span(), kind, mods)
			}
		}
		for tr := range tok.Trailing() {
			appendTrivia(tr)
		}
	}
	return out
}

func symbolKindToSemantic(k compile.SymbolKind) SemanticTokenKind {
	switch k {
	case compile.SymbolMessage:
		return SemType
	case compile.SymbolEnum:
		return SemEnum
	case compile.SymbolEnumValue:
		return SemEnumMember
	case compile.SymbolService:
		return SemService
	case compile.SymbolMethod:
		return SemMethod
	case compile.SymbolField, compile.SymbolOneof:
		return SemProperty
	case compile.SymbolExtension:
		return SemDecorator
	case compile.SymbolPackage, compile.SymbolSubpackage:
		return SemNamespace
	default:
		return SemType
	}
}

func isOptionReferenceSpan(tree *syntax.Tree, sp span.Span) bool {
	tok, ok := tree.Root().TokenAtOffset(sp.Start)
	if !ok {
		return false
	}
	for anc := range tokAncestorChain(tok) {
		if anc.Kind() == cst.KindOptionName {
			return true
		}
	}
	return false
}

func classifyContextualToken(tok cst.Token, mode syntax.SyntaxMode) (SemanticTokenKind, SemanticTokenModifiers) {
	switch tok.Kind() {
	case token.KindString:
		return SemString, 0
	case token.KindInt, token.KindFloat:
		return SemNumber, 0
	case token.KindIdent:
		parent, hasParent := tok.Parent()
		if !hasParent {
			return 0, 0
		}
		txt := tok.Text()
		switch parent.Kind() {
		case cst.KindSyntaxDecl:
			if txt == "syntax" && isFirstIdentOfNode(parent, tok) {
				return SemKeyword, 0
			}
			return classifyStolenTopLevelIdent(txt, mode.AtLeastEdition2024())
		case cst.KindEditionDecl:
			if txt == "edition" && isFirstIdentOfNode(parent, tok) {
				return SemKeyword, 0
			}
			return classifyStolenTopLevelIdent(txt, mode.AtLeastEdition2024())
		case cst.KindPackageDecl:
			if txt == "package" && isFirstIdentOfNode(parent, tok) {
				return SemKeyword, 0
			}
			return classifyStolenTopLevelIdent(txt, mode.AtLeastEdition2024())
		case cst.KindQualifiedIdent:
			if gp, ok := parent.Parent(); ok {
				switch gp.Kind() {
				case cst.KindPackageDecl:
					return classifyStolenTopLevelIdent(txt, mode.AtLeastEdition2024())
				case cst.KindOptionNamePart:
					if !hasFollowingDotInNode(parent, tok) {
						return SemDecorator, 0
					}
					return SemNamespace, 0
				case cst.KindTypeRef:
					if !hasFollowingDotInNode(parent, tok) {
						return SemType, 0
					}
					return SemNamespace, 0
				}
			}
			return SemNamespace, 0
		case cst.KindImportDecl:
			switch txt {
			case "import":
				if isFirstIdentOfNode(parent, tok) {
					return SemKeyword, 0
				}
			case "public", "weak", "option":
				return SemModifier, 0
			}
		case cst.KindOptionDecl:
			if txt == "option" && isFirstIdentOfNode(parent, tok) {
				return SemKeyword, 0
			}
			if txt == "true" || txt == "false" {
				return SemKeyword, 0
			}
		case cst.KindOptionAssign:
			if txt == "true" || txt == "false" {
				return SemKeyword, 0
			}
		case cst.KindOptionNamePart:
			return SemDecorator, 0
		case cst.KindMessageDecl:
			switch txt {
			case "export", "local":
				if isVisibilityToken(parent, tok) {
					return SemModifier, 0
				}
			case "message":
				if isDeclKeywordToken(parent, tok, "message") {
					return SemKeyword, 0
				}
			}
		case cst.KindEnumDecl:
			switch txt {
			case "export", "local":
				if isVisibilityToken(parent, tok) {
					return SemModifier, 0
				}
			case "enum":
				if isDeclKeywordToken(parent, tok, "enum") {
					return SemKeyword, 0
				}
			}
		case cst.KindServiceDecl:
			if txt == "service" && isFirstIdentOfNode(parent, tok) {
				return SemKeyword, 0
			}
		case cst.KindExtendDecl:
			if txt == "extend" && isFirstIdentOfNode(parent, tok) {
				return SemKeyword, 0
			}
		case cst.KindOneofDecl:
			if txt == "oneof" && isFirstIdentOfNode(parent, tok) {
				return SemKeyword, 0
			}
		case cst.KindMethodDecl:
			switch txt {
			case "rpc":
				if isFirstIdentOfNode(parent, tok) {
					return SemKeyword, 0
				}
			case "returns":
				return SemKeyword, 0
			}
		case cst.KindMethodType:
			if txt == "stream" && isFirstIdentOfNode(parent, tok) {
				return SemModifier, 0
			}
		case cst.KindFieldDecl:
			switch txt {
			case "optional", "repeated", "required":
				if isFirstIdentOfNode(parent, tok) && (txt != "required" || !mode.IsEdition()) {
					return SemModifier, 0
				}
			}
		case cst.KindGroupDecl:
			switch txt {
			case "optional", "repeated", "required":
				if isFirstIdentOfNode(parent, tok) {
					return SemModifier, 0
				}
			case "group":
				return SemKeyword, 0
			}
		case cst.KindMapType:
			if txt == "map" && isFirstIdentOfNode(parent, tok) {
				return SemKeyword, 0
			}
		case cst.KindTypeRef:
			if tr, ok := syntax.CastTypeRef(parent); ok {
				if _, isScalar := tr.Scalar(mode); isScalar {
					return SemType, SemModDefaultLibrary
				}
			}
			return SemType, 0
		case cst.KindReservedDecl:
			if txt == "reserved" && isFirstIdentOfNode(parent, tok) {
				return SemKeyword, 0
			}
			return SemProperty, 0
		case cst.KindExtensionsDecl:
			if txt == "extensions" && isFirstIdentOfNode(parent, tok) {
				return SemKeyword, 0
			}
		case cst.KindReservedRange, cst.KindExtensionRange:
			if txt == "to" || txt == "max" {
				return SemKeyword, 0
			}
		case cst.KindMessageFieldName:
			return SemProperty, 0
		}
	}
	return 0, 0
}

func isFirstIdentOfNode(parent cst.Node, target cst.Token) bool {
	for tok := range parent.ChildTokens() {
		if tok.Kind() == token.KindIdent {
			return tok.Span() == target.Span()
		}
	}
	return false
}

func classifyStolenTopLevelIdent(txt string, atLeast2024 bool) (SemanticTokenKind, SemanticTokenModifiers) {
	switch txt {
	case "syntax", "edition", "import", "package", "option",
		"message", "enum", "service", "extend":
		return SemKeyword, 0
	case "export", "local":
		if atLeast2024 {
			return SemModifier, 0
		}
	}
	return 0, 0
}

func hasFollowingDotInNode(parent cst.Node, target cst.Token) bool {
	seenTarget := false
	for tok := range parent.ChildTokens() {
		if !seenTarget {
			if tok.Span() == target.Span() {
				seenTarget = true
			}
			continue
		}
		if tok.Kind() == token.KindSymbol && tok.Text() == "." {
			return true
		}
		return false
	}
	return false
}

func isVisibilityToken(parent cst.Node, target cst.Token) bool {
	var first cst.Token
	seenFirst := false
	for tok := range parent.ChildTokens() {
		if tok.Kind() != token.KindIdent {
			continue
		}
		if !seenFirst {
			first = tok
			seenFirst = true
			continue
		}
		return first.Span() == target.Span() &&
			(tok.Text() == "message" || tok.Text() == "enum")
	}
	return false
}

func isDeclKeywordToken(parent cst.Node, target cst.Token, kw string) bool {
	for tok := range parent.ChildTokens() {
		if tok.Kind() == token.KindIdent {
			if tok.Text() == "export" || tok.Text() == "local" {
				continue
			}
			return tok.Text() == kw && tok.Span() == target.Span()
		}
	}
	return false
}

// FoldingRanges computes multi-line foldable byte Spans in path covering import
// blocks, multi-line comment groups, declaration bodies, and option blocks.
func (s *Snapshot) FoldingRanges(path string) ([]FoldingRange, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	return buildFoldingRanges(u.tree, u.effectiveImports()), nil
}

// FoldingRangesFromTree computes multi-line foldable byte Spans directly from a
// parsed *syntax.Tree without allocating a Workspace or Snapshot.
func FoldingRangesFromTree(tree *syntax.Tree) []FoldingRange {
	if tree == nil {
		return nil
	}
	return buildFoldingRanges(tree, collectImports(tree))
}

func buildFoldingRanges(tree *syntax.Tree, imports []importVisit) []FoldingRange {
	if tree == nil {
		return nil
	}
	root := tree.Root()
	li := tree.LineIndex()
	isMultiLine := func(sp span.Span) bool {
		if sp.End <= sp.Start {
			return false
		}
		pStart, ok1 := li.OffsetToPos(sp.Start)
		pEnd, ok2 := li.OffsetToPos(sp.End)
		return ok1 && ok2 && pEnd.Line > pStart.Line
	}

	var out []FoldingRange

	// 1. Contiguous import group folding (>= 2 adjacent imports at file root).
	var impStart, impEnd int
	impCount := 0
	flushImports := func() {
		if impCount >= 2 {
			sp := span.Span{Start: impStart, End: impEnd}
			if isMultiLine(sp) {
				out = append(out, FoldingRange{Span: sp, Kind: FoldImports})
			}
		}
		impCount = 0
	}
	onlyEmptyBetween := func(endPrev, startNext int) bool {
		cur, ok := root.TokenAtOffset(endPrev)
		for ok && cur.Kind() != token.KindEOF && cur.Span().Start < startNext {
			if cur.Span().End > endPrev {
				if cur.Kind() != token.KindSymbol || cur.Text() != ";" {
					return false
				}
			}
			cur, ok = nextTokenAfter(root, cur)
		}
		return true
	}
	for _, imp := range imports {
		sp := imp.declSpan
		if impCount > 0 && !onlyEmptyBetween(impEnd, sp.Start) {
			flushImports()
		}
		if impCount == 0 {
			impStart = sp.Start
		}
		impEnd = sp.End
		impCount++
	}
	flushImports()

	// 2. Multi-line `{...}` / `<...>` / `[...]` AST regions.
	var walkRegions func(n cst.Node)
	walkRegions = func(n cst.Node) {
		switch n.Kind() {
		case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindOneofDecl,
			cst.KindEnumDecl, cst.KindServiceDecl, cst.KindExtendDecl,
			cst.KindMethodDecl, cst.KindMessageLiteral, cst.KindCompactOptions:
			sp := n.Span()
			if isMultiLine(sp) {
				out = append(out, FoldingRange{Span: sp, Kind: FoldRegion})
			}
		}
		for ch := range n.ChildNodes() {
			walkRegions(ch)
		}
	}
	walkRegions(root)

	// 3. Multi-line block comments and contiguous >= 2-line `//` comment runs.
	for tok := range tree.Root().Tokens() {
		collectTriviaFolds(tok.LeadingSlice(), isMultiLine, &out)
		collectTriviaFolds(tok.TrailingSlice(), isMultiLine, &out)
	}

	slices.SortFunc(out, func(a, b FoldingRange) int {
		if c := cmp.Compare(a.Span.Start, b.Span.Start); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Span.End, b.Span.End); c != 0 {
			return c
		}
		return cmp.Compare(a.Kind, b.Kind)
	})
	return slices.Compact(out)
}

func collectTriviaFolds(slice []cst.Trivia, isMultiLine func(span.Span) bool, out *[]FoldingRange) {
	runStart := -1
	runEnd := -1
	runLines := 0
	newlinesSinceLineComment := 0

	flushLineRun := func() {
		if runLines >= 2 && runStart >= 0 && runEnd > runStart {
			sp := span.Span{Start: runStart, End: runEnd}
			if isMultiLine(sp) {
				*out = append(*out, FoldingRange{Span: sp, Kind: FoldComment})
			}
		}
		runStart = -1
		runEnd = -1
		runLines = 0
		newlinesSinceLineComment = 0
	}

	for _, tr := range slice {
		switch tr.Kind() {
		case token.TriviaWhitespace:
			// Keep active line-comment run alive across indentation spaces/tabs.
		case token.TriviaNewline:
			if runLines > 0 {
				newlinesSinceLineComment++
				if newlinesSinceLineComment >= 2 {
					flushLineRun()
				}
			}
		case token.TriviaLineComment:
			sp := tr.Span()
			// Trim trailing `\n` inside TriviaLineComment so the fold ends on the comment's last line!
			raw := tr.Text()
			trimmedEnd := sp.End
			if strings.HasSuffix(raw, "\n") {
				trimmedEnd--
				if strings.HasSuffix(raw, "\r\n") && trimmedEnd > sp.Start {
					trimmedEnd--
				}
			}
			if runLines == 0 {
				runStart = sp.Start
			}
			runEnd = trimmedEnd
			runLines++
			if strings.HasSuffix(raw, "\n") {
				newlinesSinceLineComment = 1
			} else {
				newlinesSinceLineComment = 0
			}
		case token.TriviaBlockComment:
			flushLineRun()
			sp := tr.Span()
			if isMultiLine(sp) {
				*out = append(*out, FoldingRange{Span: sp, Kind: FoldComment})
			}
		}
	}
	flushLineRun()
}

// DocumentHighlights returns sorted, non-overlapping single-file highlight
// occurrences (declarations as HighlightWrite, option/aggregate field-key
// assignments as HighlightWrite, and type/package/import/enum-value uses as
// HighlightRead) for the symbol, package, or import under byte offset in path.
func (s *Snapshot) DocumentHighlights(path string, offset int) ([]DocumentHighlight, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	loc, err := s.Locate(path, offset)
	if err != nil {
		return nil, err
	}

	var raw []DocumentHighlight
	switch loc.Kind {
	case TargetImport:
		for _, impDecl := range u.effectiveImports() {
			if impDecl.hasPath && impDecl.unquotedPath == loc.ImportPath {
				pSpan := impDecl.declSpan
				if impDecl.pathSpan.Len() > 0 {
					pSpan = impDecl.pathSpan
				}
				if pSpan.Len() > 0 {
					raw = append(raw, DocumentHighlight{Span: pSpan, Kind: HighlightRead})
				}
			}
		}

	case TargetPackage:
		for _, pkgDecl := range u.effectivePackages() {
			if pkgDecl.HasName && pkgDecl.Name == loc.PackageName && pkgDecl.NameSpan.Len() > 0 {
				raw = append(raw, DocumentHighlight{Span: pkgDecl.NameSpan, Kind: HighlightWrite})
			}
		}
		compRes, _, _ := s.compileFilePartial(path)
		for _, ref := range s.collectFileReferences(path, u.tree, compRes) {
			if pkgSp, ok := matchPackagePrefixSpan(ref, loc.PackageName); ok && pkgSp.Len() > 0 {
				raw = append(raw, DocumentHighlight{Span: pkgSp, Kind: HighlightRead})
			}
		}

	case TargetSymbolDecl, TargetSymbolRef:
		if loc.Symbol == nil {
			return nil, nil
		}
		sym := loc.Symbol
		wantFull := sym.FullName
		msgFull, fldFull, isGroup := s.resolveGroupDualNames(sym)

		if sym.File == path && sym.NameSpan.Len() > 0 {
			raw = append(raw, DocumentHighlight{Span: sym.NameSpan, Kind: HighlightWrite})
		} else {
			for _, d := range u.declarations() {
				matchedDecl := false
				if isGroup {
					matchedDecl = matchesGroupTarget(msgFull, fldFull, d.fullName, d.kind)
				} else {
					matchedDecl = d.fullName == wantFull && matchesSymbolTarget(sym, d.kind, d.enumParent)
				}
				if matchedDecl && d.nameSpan.Len() > 0 {
					raw = append(raw, DocumentHighlight{Span: d.nameSpan, Kind: HighlightWrite})
				}
			}
		}

		compRes, _, _ := s.compileFilePartial(path)
		for _, ref := range s.collectFileReferences(path, u.tree, compRes) {
			if !refMatchesSymbolFile(sym, ref.definingFile) {
				continue
			}
			matchedDirect := false
			if isGroup {
				matchedDirect = matchesGroupTarget(msgFull, fldFull, ref.targetFullName, ref.targetKind)
			} else {
				matchedDirect = ref.targetFullName == wantFull && matchesSymbolTarget(sym, ref.targetKind, ref.targetEnumParent)
			}
			if matchedDirect && ref.identSpan.Len() > 0 {
				kind := HighlightRead
				if (ref.targetKind == compile.SymbolField || ref.targetKind == compile.SymbolExtension) &&
					isOptionOrAggregateFieldAssignment(u.tree, ref.identSpan) {
					kind = HighlightWrite
				}
				raw = append(raw, DocumentHighlight{Span: ref.identSpan, Kind: kind})
				continue
			}
			if canHaveScopedChildRefs(sym, isGroup) {
				prefixTarget := wantFull
				if isGroup {
					prefixTarget = msgFull
				}
				if subSp, ok := matchParentMessagePrefixSpan(ref, prefixTarget); ok && subSp.Len() > 0 {
					raw = append(raw, DocumentHighlight{Span: subSp, Kind: HighlightRead})
				}
			}
		}

	default:
		return nil, nil
	}

	if len(raw) == 0 {
		return nil, nil
	}
	slices.SortFunc(raw, func(a, b DocumentHighlight) int {
		if c := cmp.Compare(a.Span.Start, b.Span.Start); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Span.End, b.Span.End); c != 0 {
			return c
		}
		// Prefer HighlightWrite over HighlightRead on identical spans.
		return cmp.Compare(b.Kind, a.Kind)
	})
	out := make([]DocumentHighlight, 0, len(raw))
	for _, h := range raw {
		if len(out) > 0 && out[len(out)-1].Span == h.Span {
			continue
		}
		out = append(out, h)
	}
	return out, nil
}

func isOptionOrAggregateFieldAssignment(tree *syntax.Tree, sp span.Span) bool {
	if tree == nil {
		return false
	}
	tok, ok := tree.Root().TokenAtOffset(sp.Start)
	if !ok {
		return false
	}
	for anc := range tokAncestorChain(tok) {
		switch anc.Kind() {
		case cst.KindOptionName, cst.KindMessageFieldName:
			return true
		}
	}
	return false
}

// SelectionRanges computes strictly expanding inner-to-outer byte-offset
// selection chains in path, aligned 1:1 with offsets.
func (s *Snapshot) SelectionRanges(path string, offsets []int) ([][]span.Span, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	return SelectionRangesFromTree(u.tree, offsets), nil
}

// SelectionRangesFromTree computes strictly expanding inner-to-outer byte-offset
// selection chains directly from a parsed *syntax.Tree without allocating a
// Workspace or Snapshot.
func SelectionRangesFromTree(tree *syntax.Tree, offsets []int) [][]span.Span {
	if tree == nil {
		return nil
	}
	out := make([][]span.Span, len(offsets))
	root := tree.Root()
	rootFull := root.FullSpan()
	for i, rawOff := range offsets {
		out[i] = buildSelectionChain(root, rootFull, rawOff)
	}
	return out
}

func buildSelectionChain(root cst.Node, rootFull span.Span, rawOff int) []span.Span {
	off := min(max(0, rawOff), rootFull.End)
	var cands []span.Span
	walkedAncestors := false

	if commentInner, commentFull, inComment := findCommentSelectionSpans(root, off); inComment {
		cands = append(cands, commentInner, commentFull)
	} else if tok, ok := cursorTokenAt(root, off); ok && tok.Kind() != token.KindEOF {
		tsp := tok.Span()
		switch tok.Kind() {
		case token.KindString:
			raw := tok.Text()
			inS, inE := tsp.Start, tsp.End
			if len(raw) > 0 && (raw[0] == '"' || raw[0] == '\'') {
				inS++
			}
			if len(raw) >= 2 && (raw[len(raw)-1] == '"' || raw[len(raw)-1] == '\'') {
				inE--
			}
			if inS < inE && inS <= off && off <= inE {
				cands = append(cands, span.Span{Start: inS, End: inE})
			}
		case token.KindURLChars:
			if segSp, segOK := urlSegmentSpanAt(tok, off); segOK {
				cands = append(cands, segSp)
			}
		}
		if tsp.Start <= off && off <= tsp.End {
			cands = append(cands, tsp)
		}
		for anc := range tokAncestorChain(tok) {
			if bodySp, bOK := delimitedInteriorSpan(anc); bOK && bodySp.Start <= off && off <= bodySp.End {
				cands = append(cands, bodySp)
			}
			asp := anc.Span()
			if asp.Start <= off && off <= asp.End {
				cands = append(cands, asp)
			}
		}
		walkedAncestors = true
	}

	if !walkedAncestors {
		triviaTok, ok := root.TokenAtOffset(off)
		if !ok && off > 0 {
			triviaTok, ok = root.TokenAtOffset(off - 1)
		}
		if ok {
			for anc := range tokAncestorChain(triviaTok) {
				if bodySp, bOK := delimitedInteriorSpan(anc); bOK && bodySp.Start <= off && off <= bodySp.End {
					cands = append(cands, bodySp)
				}
				asp := anc.Span()
				if asp.Start <= off && off <= asp.End {
					cands = append(cands, asp)
				}
			}
		}
	}
	cands = append(cands, rootFull)

	var chain []span.Span
	for _, sp := range cands {
		if sp.Start < 0 || sp.End > rootFull.End || sp.End < sp.Start {
			continue
		}
		if off < sp.Start || off > sp.End {
			continue
		}
		if len(chain) == 0 {
			chain = append(chain, sp)
			continue
		}
		prev := chain[len(chain)-1]
		if sp == prev {
			continue
		}
		if sp.Start <= prev.Start && sp.End >= prev.End {
			chain = append(chain, sp)
		}
	}
	if len(chain) == 0 {
		chain = []span.Span{{Start: off, End: off}}
		if rootFull != chain[0] {
			chain = append(chain, rootFull)
		}
	}
	return chain
}

func findCommentSelectionSpans(root cst.Node, off int) (inner, full span.Span, ok bool) {
	checkTrivia := func(tr cst.Trivia) (span.Span, span.Span, bool) {
		sp := tr.Span()
		if off < sp.Start || off > sp.End {
			return span.Span{}, span.Span{}, false
		}
		switch tr.Kind() {
		case token.TriviaLineComment:
			raw := tr.Text()
			trimEnd := sp.End
			if strings.HasSuffix(raw, "\n") {
				trimEnd--
				if strings.HasSuffix(raw, "\r\n") && trimEnd > sp.Start {
					trimEnd--
				}
			}
			if off > trimEnd {
				return span.Span{}, span.Span{}, false
			}
			inStart := min(sp.Start+2, trimEnd)
			if inStart < trimEnd && inStart <= off && off <= trimEnd {
				return span.Span{Start: inStart, End: trimEnd}, span.Span{Start: sp.Start, End: trimEnd}, true
			}
			return span.Span{Start: sp.Start, End: trimEnd}, span.Span{Start: sp.Start, End: trimEnd}, true
		case token.TriviaBlockComment:
			raw := tr.Text()
			inStart := sp.Start
			inEnd := sp.End
			if strings.HasPrefix(raw, "/*") {
				inStart += 2
			}
			if strings.HasSuffix(raw, "*/") && inEnd-2 >= inStart {
				inEnd -= 2
			}
			if inStart < inEnd && inStart <= off && off <= inEnd {
				return span.Span{Start: inStart, End: inEnd}, sp, true
			}
			return sp, sp, true
		}
		return span.Span{}, span.Span{}, false
	}
	checkToken := func(tok cst.Token) (span.Span, span.Span, bool) {
		for tr := range tok.Leading() {
			if inSp, fSp, found := checkTrivia(tr); found {
				return inSp, fSp, true
			}
		}
		for tr := range tok.Trailing() {
			if inSp, fSp, found := checkTrivia(tr); found {
				return inSp, fSp, true
			}
		}
		return span.Span{}, span.Span{}, false
	}
	var prevTok cst.Token
	hasPrevTok := false
	if off > 0 {
		if tok, ok := root.TokenAtOffset(off - 1); ok {
			prevTok = tok
			hasPrevTok = true
			if inSp, fSp, found := checkToken(tok); found {
				return inSp, fSp, true
			}
		}
	}
	if tok, ok := root.TokenAtOffset(off); ok && (!hasPrevTok || tok != prevTok) {
		if inSp, fSp, found := checkToken(tok); found {
			return inSp, fSp, true
		}
	}
	return span.Span{}, span.Span{}, false
}

func urlSegmentSpanAt(tok cst.Token, off int) (span.Span, bool) {
	sp := tok.Span()
	if off < sp.Start || off > sp.End {
		return span.Span{}, false
	}
	txt := tok.Text()
	rel := off - sp.Start
	isSep := func(b byte) bool { return b == '.' || b == '/' }
	start := rel
	for start > 0 && !isSep(txt[start-1]) {
		start--
	}
	end := rel
	for end < len(txt) && !isSep(txt[end]) {
		end++
	}
	if start >= end {
		return span.Span{}, false
	}
	return span.Span{Start: sp.Start + start, End: sp.Start + end}, true
}

func delimitedInteriorSpan(n cst.Node) (span.Span, bool) {
	checkPair := func(openSym, closeSym string) (span.Span, bool) {
		lb, hasLB := findChildSymbol(n, openSym)
		rb, hasRB := findLastChildSymbol(n, closeSym)
		if !hasLB || !hasRB || rb.Span().Start <= lb.Span().End {
			return span.Span{}, false
		}
		return span.Span{Start: lb.Span().End, End: rb.Span().Start}, true
	}
	switch n.Kind() {
	case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindOneofDecl,
		cst.KindEnumDecl, cst.KindServiceDecl, cst.KindExtendDecl, cst.KindMethodDecl:
		return checkPair("{", "}")
	case cst.KindMessageLiteral:
		if sp, ok := checkPair("{", "}"); ok {
			return sp, true
		}
		return checkPair("<", ">")
	case cst.KindCompactOptions, cst.KindArrayLiteral, cst.KindMessageFieldName:
		return checkPair("[", "]")
	case cst.KindMethodType, cst.KindOptionNamePart:
		return checkPair("(", ")")
	case cst.KindMapType:
		return checkPair("<", ">")
	}
	return span.Span{}, false
}
