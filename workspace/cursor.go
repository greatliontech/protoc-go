package workspace

import (
	"bytes"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type blankedPrevStmt struct {
	parentStart   int
	msgOwnerStart int
	parentKind    cst.NodeKind
	span          span.Span
	tokenEnd      int
	blankEnd      int
	sourceTree    *syntax.Tree
	preHeaderToks []cst.Token
}

func (b blankedPrevStmt) containsOffset(off int) bool {
	if off < b.span.Start || off >= b.span.End {
		return false
	}
	return off < b.blankEnd || off <= b.tokenEnd
}

type cursorTreeLayout struct {
	origTree   *syntax.Tree
	structTree *syntax.Tree
	blanked    []blankedPrevStmt
}

func (l cursorTreeLayout) effectiveStructTree() *syntax.Tree {
	if l.structTree != nil {
		return l.structTree
	}
	return l.origTree
}

func (l cursorTreeLayout) treeAtOffset(off int) *syntax.Tree {
	for _, b := range l.blanked {
		if b.sourceTree != nil && b.containsOffset(off) {
			return b.sourceTree
		}
	}
	return l.effectiveStructTree()
}

func (l cursorTreeLayout) maxEndForOffset(off int) int {
	for _, b := range l.blanked {
		if b.sourceTree != nil && b.containsOffset(off) {
			return b.tokenEnd
		}
	}
	st := l.effectiveStructTree()
	if st == nil {
		return 0
	}
	return st.Root().FullSpan().End
}

func (l cursorTreeLayout) blankedClampAtOffset(off int) (span.Span, bool) {
	for _, b := range l.blanked {
		if b.sourceTree != nil && b.containsOffset(off) {
			return span.Span{Start: b.span.Start, End: b.tokenEnd}, true
		}
	}
	return span.Span{}, false
}

func (l cursorTreeLayout) isInBlankedRange(off int) bool {
	for _, b := range l.blanked {
		if b.span.Start <= off && off < b.blankEnd {
			return true
		}
	}
	return false
}

func (l cursorTreeLayout) tokensOverlappingSpan(start, end int) []cst.Token {
	st := l.effectiveStructTree()
	if st == nil || end <= start {
		return nil
	}
	var toks []cst.Token
	for tok := range st.Root().Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		tsp := tok.Span()
		if tsp.Start >= end {
			break
		}
		if tsp.End > start && !l.isInBlankedRange(tsp.Start) {
			toks = append(toks, tok)
		}
	}
	for _, b := range l.blanked {
		if b.sourceTree == nil || b.tokenEnd <= start || b.span.Start >= end {
			continue
		}
		for tok := range b.sourceTree.Root().Tokens() {
			if tok.Kind() == token.KindEOF {
				break
			}
			tsp := tok.Span()
			if tsp.Start >= b.tokenEnd || tsp.Start >= end {
				break
			}
			if tsp.Start >= b.span.Start && tsp.End <= b.tokenEnd && tsp.End > start {
				toks = append(toks, tok)
			}
		}
	}
	if len(l.blanked) > 0 && len(toks) > 1 {
		slices.SortFunc(toks, func(a, b cst.Token) int {
			return a.Span().Start - b.Span().Start
		})
	}
	return toks
}

func findNodeByKindAndStart(root cst.Node, kind cst.NodeKind, start int) (cst.Node, bool) {
	if root.IsZero() {
		return cst.Node{}, false
	}
	if kind == cst.KindFile {
		if root.Kind() == cst.KindFile {
			return root, true
		}
		return cst.Node{}, false
	}
	var found cst.Node
	var ok bool
	var walk func(n cst.Node)
	walk = func(n cst.Node) {
		if ok {
			return
		}
		sp := n.Span()
		if n.Kind() == kind && sp.Start == start {
			found = n
			ok = true
			return
		}
		for ch := range n.ChildNodes() {
			fsp := ch.FullSpan()
			if start < fsp.Start || start > fsp.End {
				continue
			}
			walk(ch)
			if ok {
				return
			}
		}
	}
	walk(root)
	return found, ok
}

type layoutChildNode struct {
	ch     cst.Node
	root   cst.Node
	maxEnd int
}

// forEachChildNodes iterates all CST child nodes of parent in ascending source
// order, seamlessly merging recovered pre-block statements from any blanked
// spans owned by parent alongside parent's structural children.
func (l cursorTreeLayout) forEachChildNodes(parent cst.Node, yield func(ch cst.Node, chRoot cst.Node, maxEnd int)) {
	if parent.IsZero() {
		return
	}
	st := l.effectiveStructTree()
	if st == nil {
		return
	}
	stRoot := st.Root()
	fullEnd := stRoot.FullSpan().End
	if len(l.blanked) == 0 {
		for ch := range parent.ChildNodes() {
			yield(ch, stRoot, fullEnd)
		}
		return
	}
	pKind := parent.Kind()
	pStart := -1
	if pKind != cst.KindFile {
		pStart = parent.Span().Start
	}
	hasMatch := false
	for _, b := range l.blanked {
		if b.sourceTree != nil && b.parentKind == pKind && b.parentStart == pStart {
			hasMatch = true
			break
		}
	}
	if !hasMatch {
		for ch := range parent.ChildNodes() {
			yield(ch, stRoot, fullEnd)
		}
		return
	}

	var merged []layoutChildNode
	for ch := range parent.ChildNodes() {
		if !l.isInBlankedRange(ch.Span().Start) {
			merged = append(merged, layoutChildNode{
				ch:     ch,
				root:   stRoot,
				maxEnd: fullEnd,
			})
		}
	}
	for _, b := range l.blanked {
		if b.sourceTree == nil || b.parentKind != pKind || b.parentStart != pStart {
			continue
		}
		srcRoot := b.sourceTree.Root()
		srcParent, ok := findNodeByKindAndStart(srcRoot, pKind, pStart)
		if !ok {
			continue
		}
		for srcCh := range srcParent.ChildNodes() {
			if srcCh.Kind() == cst.KindError {
				continue
			}
			sp := srcCh.Span()
			if sp.Start < b.span.Start || sp.Start >= b.tokenEnd {
				continue
			}
			switch srcCh.Kind() {
			case cst.KindFieldDecl, cst.KindOptionDecl, cst.KindMethodDecl, cst.KindExtendDecl:
			default:
				if sp.End > b.tokenEnd {
					continue
				}
			}
			merged = append(merged, layoutChildNode{
				ch:     srcCh,
				root:   srcRoot,
				maxEnd: b.tokenEnd,
			})
		}
	}
	slices.SortFunc(merged, func(a, b layoutChildNode) int {
		return a.ch.Span().Start - b.ch.Span().Start
	})
	for _, item := range merged {
		yield(item.ch, item.root, item.maxEnd)
	}
}

// cursorContainment captures the structural declaration block and lexical symbol
// scopes enclosing a byte offset in a parsed .proto CST.
type cursorContainment struct {
	layout             cursorTreeLayout
	blockKind          cst.NodeKind
	blockNode          cst.Node
	lexicalScope       protoreflect.FullName
	parentMessageScope protoreflect.FullName
	serviceScope       protoreflect.FullName
	hasServiceScope    bool
	allowsVisibility   bool
}

// cursorContext unifies CST block/scope containment with statement-level token
// segmentation at a byte offset, separating tokens already completed before the
// cursor (`completedToks`) from an identifier or literal token still being typed
// at/across the cursor (`activeTok`).
type cursorContext struct {
	tree *syntax.Tree
	cursorContainment
	offset        int
	inComment     bool
	tokensBefore  []cst.Token
	stmtToks      []cst.Token
	completedToks []cst.Token
	activeTok     cst.Token
	hasActiveTok  bool
}

func resolveCursorContainmentWithLayout(layout cursorTreeLayout, offset int) cursorContainment {
	pkg := filePackage(layout.origTree)
	out := cursorContainment{
		layout:             layout,
		blockKind:          cst.KindFile,
		lexicalScope:       pkg,
		parentMessageScope: pkg,
	}
	if layout.structTree == nil {
		return out
	}
	root := layout.structTree.Root()
	out.blockNode = root
	offset = min(max(0, offset), root.FullSpan().End)

	var walkChildren func(parent cst.Node, curScope protoreflect.FullName, limitEnd int)
	walkChildren = func(parent cst.Node, curScope protoreflect.FullName, limitEnd int) {
		children := slices.Collect(parent.ChildNodes())
		for i, ch := range children {
			fs := ch.FullSpan()
			if offset < fs.Start {
				continue
			}
			cLimit := limitEnd
			if i+1 < len(children) {
				cLimit = children[i+1].FullSpan().Start
			}

			switch ch.Kind() {
			case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindOneofDecl,
				cst.KindEnumDecl, cst.KindServiceDecl, cst.KindExtendDecl, cst.KindMethodDecl:
				lbrace, hasOpen := findChildSymbol(ch, "{")
				if !hasOpen {
					continue
				}
				rbrace, hasClose := findLastChildSymbol(ch, "}")
				bodyStart := lbrace.Span().End
				bodyEnd := max(fs.End, cLimit)
				if hasClose {
					bodyEnd = rbrace.Span().Start
				}
				if offset < bodyStart || offset > bodyEnd {
					continue
				}

				out.blockKind = ch.Kind()
				out.blockNode = ch
				nextScope := curScope
				switch ch.Kind() {
				case cst.KindMessageDecl:
					md, _ := syntax.CastMessageDecl(ch)
					var name string
					if nm, ok := md.NameToken(); ok {
						name = nm.Text()
					}
					out.parentMessageScope = curScope
					nextScope = joinScope(curScope, name)
					out.lexicalScope = nextScope
				case cst.KindGroupDecl:
					gd, _ := syntax.CastGroupDecl(ch)
					var name string
					if nm, ok := gd.NameToken(); ok {
						name = nm.Text()
					}
					out.parentMessageScope = curScope
					nextScope = joinScope(curScope, name)
					out.lexicalScope = nextScope
				case cst.KindServiceDecl:
					sd, _ := syntax.CastServiceDecl(ch)
					var name string
					if nm, ok := sd.NameToken(); ok {
						name = nm.Text()
					}
					out.serviceScope = joinScope(pkg, name)
					out.hasServiceScope = true
				}
				walkChildren(ch, nextScope, bodyEnd)
				return

			case cst.KindError:
				lbrace, hasOpen := findChildSymbol(ch, "{")
				if !hasOpen {
					continue
				}
				rbrace, hasClose := findLastChildSymbol(ch, "}")
				bodyStart := lbrace.Span().End
				bodyEnd := max(fs.End, cLimit)
				if hasClose && !nodeHasUnclosedDelimiter(ch) {
					bodyEnd = rbrace.Span().Start
				}
				if offset >= bodyStart && offset <= bodyEnd {
					out.blockKind = cst.KindError
					out.blockNode = ch
					return
				}
			}
		}
	}

	walkChildren(root, pkg, root.FullSpan().End)
	out.allowsVisibility = layout.origTree.Mode().AtLeastEdition2024() &&
		(out.blockKind == cst.KindFile || out.blockKind == cst.KindMessageDecl || out.blockKind == cst.KindGroupDecl)
	return out
}

func analyzeCursor(tree *syntax.Tree, offset int) cursorContext {
	return analyzeCursorWithLayout(buildCursorTreeLayout(tree), offset)
}

func analyzeCursorWithLayout(layout cursorTreeLayout, offset int) cursorContext {
	tree := layout.origTree
	if tree != nil {
		offset = min(max(0, offset), tree.Root().FullSpan().End)
	} else if offset < 0 {
		offset = 0
	}
	cont := resolveCursorContainmentWithLayout(layout, offset)
	tokensBefore := collectTokensBeforeOffset(tree, offset)
	stmtToks := trimLeadingBrokenLineTokens(tree, cont.blockKind, sliceCurrentStatementTokens(tokensBefore), offset)

	completedToks := stmtToks
	var activeTok cst.Token
	hasActiveTok := false
	if len(stmtToks) > 0 {
		last := stmtToks[len(stmtToks)-1]
		if offset <= last.Span().End && last.Kind() != token.KindSymbol {
			activeTok = last
			hasActiveTok = true
			completedToks = stmtToks[:len(stmtToks)-1]
		}
	}

	return cursorContext{
		tree:              tree,
		cursorContainment: cont,
		offset:            offset,
		inComment:         isOffsetInComment(tree, offset),
		tokensBefore:      tokensBefore,
		stmtToks:          stmtToks,
		completedToks:     completedToks,
		activeTok:         activeTok,
		hasActiveTok:      hasActiveTok,
	}
}

func commentKindAtOffset(tree *syntax.Tree, offset int) (token.TriviaKind, bool) {
	if tree == nil || offset <= 0 {
		return 0, false
	}
	root := tree.Root()
	checkSeq := func(seq func(yield func(cst.Trivia) bool)) (token.TriviaKind, bool) {
		for tr := range seq {
			sp := tr.Span()
			if offset <= sp.Start {
				continue
			}
			switch tr.Kind() {
			case token.TriviaLineComment:
				if offset <= sp.End {
					return token.TriviaLineComment, true
				}
			case token.TriviaBlockComment:
				txt := tr.Text()
				if len(txt) >= 4 && strings.HasSuffix(txt, "*/") {
					if offset < sp.End {
						return token.TriviaBlockComment, true
					}
				} else if offset <= sp.End {
					return token.TriviaBlockComment, true
				}
			}
		}
		return 0, false
	}
	checkTok := func(tok cst.Token, ok bool) (token.TriviaKind, bool) {
		if !ok {
			return 0, false
		}
		if k, hit := checkSeq(tok.Leading()); hit {
			return k, true
		}
		return checkSeq(tok.Trailing())
	}
	if k, hit := checkTok(root.TokenAtOffset(offset)); hit {
		return k, true
	}
	return checkTok(root.TokenAtOffset(offset - 1))
}

func isOffsetInComment(tree *syntax.Tree, offset int) bool {
	_, ok := commentKindAtOffset(tree, offset)
	return ok
}

// optionLookupScopeAndAnchor returns the innermost searched scope (`scope`) and
// compiler `Resolve` anchor (`anchor`, whose trailing `.segment` is stripped by
// `ResolveScopedName`) for an option of type `optionsMsgFull` inside `cont`.
func optionLookupScopeAndAnchor(
	cont cursorContainment,
	optionsMsgFull protoreflect.FullName,
) (scope protoreflect.FullName, anchor protoreflect.FullName) {
	pkg := filePackage(cont.layout.origTree)
	switch optionsMsgFull {
	case "google.protobuf.FileOptions", "google.protobuf.ServiceOptions":
		return pkg, scopeAnchorFor(pkg, "")
	case "google.protobuf.MessageOptions", "google.protobuf.ExtensionRangeOptions":
		return cont.parentMessageScope, scopeAnchorFor(cont.parentMessageScope, "")
	case "google.protobuf.MethodOptions":
		if cont.hasServiceScope {
			return cont.serviceScope, scopeAnchorFor(cont.serviceScope, "")
		}
		return pkg, scopeAnchorFor(pkg, "")
	default:
		return cont.lexicalScope, scopeAnchorFor(cont.lexicalScope, "")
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

// nextTokenAfter returns the immediately following non-EOF CST token after tok
// in root, skipping any trailing trivia on tok and leading trivia on the next
// token via tok.FullSpan().End.
func nextTokenAfter(root cst.Node, tok cst.Token) (cst.Token, bool) {
	if root.IsZero() || tok.Kind() == token.KindEOF {
		return cst.Token{}, false
	}
	next, ok := root.TokenAtOffset(tok.FullSpan().End)
	if !ok || next.Kind() == token.KindEOF || next.FullSpan().Start < tok.FullSpan().End {
		return cst.Token{}, false
	}
	return next, true
}

// parseSingleIdentPrefixSlot parses a slot that accepts at most one identifier
// prefix not yet terminated by trailing whitespace (such as a declaration or
// member keyword slot).
func parseSingleIdentPrefixSlot(tree *syntax.Tree, toks []cst.Token, offset int) (string, span.Span, bool) {
	if len(toks) == 0 {
		repEnd := offset
		if tree != nil {
			if tokAt, ok := tree.Root().TokenAtOffset(offset); ok && tokAt.Kind() == token.KindIdent && tokAt.Span().Start == offset {
				repEnd = tokAt.Span().End
			}
		}
		return "", span.Span{Start: offset, End: repEnd}, true
	}
	if len(toks) != 1 || toks[0].Kind() != token.KindIdent || offset > toks[0].Span().End {
		return "", span.Span{}, false
	}
	sp := toks[0].Span()
	return toks[0].Text()[:offset-sp.Start], sp, true
}

// parseQualifiedPrefixSlot parses a slot expecting a single identifier or
// dotted `[.]ident{.ident}[.]` prefix (such as an option path step or enum/bool
// option value). It rejects non-identifier/non-dot tokens, broken dot chains,
// and identifier chains already terminated by whitespace.
func parseQualifiedPrefixSlot(tree *syntax.Tree, toks []cst.Token, offset int) (string, span.Span, bool) {
	return parseQualifiedPrefixSlotWithFollowers(tree, toks, offset, false)
}

func parseQualifiedPrefixSlotWithFollowers(
	tree *syntax.Tree,
	toks []cst.Token,
	offset int,
	allowBeforeCloseParen bool,
) (string, span.Span, bool) {
	if len(toks) == 0 {
		repEnd := offset
		if tree != nil {
			if tokAt, ok := tree.Root().TokenAtOffset(offset); ok && tokAt.Kind() == token.KindIdent && tokAt.Span().Start == offset {
				repEnd = tokAt.Span().End
			}
		}
		return "", span.Span{Start: offset, End: repEnd}, true
	}

	expectIdent := true
	for i, t := range toks {
		if i == 0 && t.Kind() == token.KindSymbol && t.Text() == "." {
			continue
		}
		if expectIdent {
			if t.Kind() != token.KindIdent {
				return "", span.Span{}, false
			}
			expectIdent = false
		} else {
			if t.Kind() != token.KindSymbol || t.Text() != "." {
				return "", span.Span{}, false
			}
			expectIdent = true
		}
	}

	last := toks[len(toks)-1]
	isTrailingDot := last.Kind() == token.KindSymbol && last.Text() == "."
	if !isTrailingDot && offset > last.Span().End {
		continued := false
		if tree != nil {
			if next, ok := nextTokenAfter(tree.Root(), last); ok &&
				next.Kind() == token.KindSymbol && offset <= next.Span().Start &&
				(next.Text() == "." || (allowBeforeCloseParen && next.Text() == ")")) {
				continued = true
			}
		}
		if !continued {
			return "", span.Span{}, false
		}
	}

	var b strings.Builder
	for _, t := range toks {
		sp := t.Span()
		if sp.End <= offset {
			b.WriteString(t.Text())
		} else if sp.Start < offset {
			b.WriteString(t.Text()[:offset-sp.Start])
		}
	}
	return b.String(), span.Span{Start: toks[0].Span().Start, End: max(last.Span().End, offset)}, true
}

// parseTypeRefPrefixSlot parses a type-reference slot (`[.]ident{.ident}[.]`),
// extending ReplaceSpan.End across any trailing `.` and identifier segments of
// the active qualified type reference so mid-chain completions (`de|p.v1.Msg`,
// `dep.|v1.Msg`, `.|dep.v1.Msg`) replace the full type reference without
// swallowing a separate declaration on a subsequent line (`acme.dep.\n  string next = 1;`).
func parseTypeRefPrefixSlot(tree *syntax.Tree, toks []cst.Token, offset int) (string, span.Span, bool) {
	prefix, repSpan, ok := parseQualifiedPrefixSlot(tree, toks, offset)
	if !ok || tree == nil {
		return prefix, repSpan, ok
	}

	root := tree.Root()
	var curTok cst.Token
	expectIdent := false
	if len(toks) == 0 {
		tokAt, okAt := root.TokenAtOffset(offset)
		if !okAt || tokAt.Kind() == token.KindEOF || tokAt.Span().Start != offset {
			return prefix, repSpan, true
		}
		switch {
		case tokAt.Kind() == token.KindSymbol && tokAt.Text() == ".":
			curTok = tokAt
			repSpan.End = max(repSpan.End, tokAt.Span().End)
			expectIdent = true
		case tokAt.Kind() == token.KindIdent:
			curTok = tokAt
			repSpan.End = max(repSpan.End, tokAt.Span().End)
			expectIdent = false
		default:
			return prefix, repSpan, true
		}
	} else {
		curTok = toks[len(toks)-1]
		expectIdent = curTok.Kind() == token.KindSymbol && curTok.Text() == "."
	}

	li := tree.LineIndex()
	atLeast2024 := tree.Mode().AtLeastEdition2024()
	for {
		next, hasNext := nextTokenAfter(root, curTok)
		if !hasNext {
			break
		}
		if expectIdent {
			if next.Kind() != token.KindIdent {
				break
			}
			// Do not swallow a new statement on a later line after an incomplete trailing
			// dot (`acme.dep.\n  string next = 1;`) when `next` is a scalar/declaration
			// keyword, unless it continues a qualified type or delimiter (`app.v1.\n  local val = 2;`,
			// `extend app.v1.\n  local {`, `rpc Call(app.v1.\n  local)`).
			if curPos, cOK := li.OffsetToPos(curTok.Span().Start); cOK {
				if nextPos, nOK := li.OffsetToPos(next.Span().Start); nOK && nextPos.Line > curPos.Line &&
					isNonQualifiedTailIdent(next.Text(), atLeast2024) {
					afterNext, hasAfter := nextTokenAfter(root, next)
					allowAfterDot := false
					if hasAfter && afterNext.Kind() == token.KindSymbol {
						switch afterNext.Text() {
						case ".", ")", ">", "{":
							allowAfterDot = true
						}
					} else if hasAfter && (next.Text() == "export" || next.Text() == "local") &&
						afterNext.Kind() == token.KindIdent &&
						afterNext.Text() != "message" && afterNext.Text() != "enum" {
						if afterPos, aOK := li.OffsetToPos(afterNext.Span().Start); aOK && afterPos.Line == nextPos.Line {
							allowAfterDot = true
						} else if tokAfterIdent, hasAfterIdent := nextTokenAfter(root, afterNext); hasAfterIdent &&
							tokAfterIdent.Kind() == token.KindSymbol && tokAfterIdent.Text() == "=" {
							allowAfterDot = true
						}
					}
					if !allowAfterDot {
						break
					}
				}
			}
			curTok = next
			repSpan.End = max(repSpan.End, next.Span().End)
			expectIdent = false
			continue
		}
		if next.Kind() == token.KindSymbol && next.Text() == "." {
			curTok = next
			repSpan.End = max(repSpan.End, next.Span().End)
			expectIdent = true
			continue
		}
		break
	}
	return prefix, repSpan, true
}

func isScalarTypeName(txt string) bool {
	switch txt {
	case "double", "float", "int32", "int64", "uint32", "uint64",
		"sint32", "sint64", "fixed32", "fixed64", "sfixed32", "sfixed64",
		"bool", "string", "bytes":
		return true
	}
	return false
}

func isMapKeyScalarTypeName(txt string) bool {
	switch txt {
	case "int32", "int64", "uint32", "uint64",
		"sint32", "sint64", "fixed32", "fixed64", "sfixed32", "sfixed64",
		"bool", "string":
		return true
	}
	return false
}

func isMapKeyScalarOrPrefix(txt string) bool {
	if txt == "" {
		return false
	}
	for _, k := range mapKeyScalarTypeNames() {
		if strings.HasPrefix(k, txt) {
			return true
		}
	}
	return false
}

func isFieldLabelKeyword(txt string) bool {
	return txt == "optional" || txt == "repeated" || txt == "required"
}

func isTopLevelStarterKeyword(txt string, atLeast2024 bool) bool {
	switch txt {
	case "syntax", "edition", "import", "package", "option",
		"message", "enum", "service", "extend":
		return true
	case "export", "local":
		return atLeast2024
	}
	return false
}

func isNonQualifiedTailIdent(txt string, atLeast2024 bool) bool {
	return isNonFieldStarterKeyword(txt, atLeast2024) || isFieldLabelKeyword(txt) || txt == "map" || isScalarTypeName(txt)
}

func collectTokensBeforeOffset(tree *syntax.Tree, offset int) []cst.Token {
	if tree == nil {
		return nil
	}
	var out []cst.Token
	for tok := range tree.Root().Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		if tok.Span().Start >= offset {
			break
		}
		out = append(out, tok)
	}
	return out
}

func sliceCurrentStatementTokens(before []cst.Token) []cst.Token {
	brackDepth := 0
	braceDepth := 0
	for i := len(before) - 1; i >= 0; i-- {
		t := before[i]
		if t.Kind() != token.KindSymbol {
			continue
		}
		switch t.Text() {
		case "]":
			brackDepth++
		case "[":
			if brackDepth > 0 {
				brackDepth--
			}
		case "}":
			if brackDepth > 0 {
				braceDepth++
			} else if openIdx := findMatchingAggregateOpenBrace(before, i); openIdx >= 0 {
				i = openIdx
			} else {
				return before[i+1:]
			}
		case "{":
			if brackDepth > 0 && braceDepth > 0 {
				braceDepth--
			} else if brackDepth == 0 {
				return before[i+1:]
			}
		case ";":
			if brackDepth == 0 && braceDepth == 0 {
				return before[i+1:]
			}
		}
	}
	return before
}

func blockAllowsFields(k cst.NodeKind) bool {
	switch k {
	case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindOneofDecl, cst.KindExtendDecl:
		return true
	}
	return false
}

func isValidImportModifier(txt string, mode syntax.SyntaxMode) bool {
	switch txt {
	case "public":
		return true
	case "weak":
		return !mode.AtLeastEdition2024()
	case "option":
		return mode.AtLeastEdition2024()
	}
	return false
}

// trimLeadingBrokenLineTokens drops tokens from an earlier unterminated line
// (missing `;`) outside `[...]` and `{...}` containers whenever concatenating
// the new line onto the accumulated prefix does not form a valid prefix of a
// single Protocol Buffers statement in blockKind.
func trimLeadingBrokenLineTokens(tree *syntax.Tree, blockKind cst.NodeKind, stmtToks []cst.Token, offset int) []cst.Token {
	if tree == nil || len(stmtToks) == 0 {
		return stmtToks
	}
	li := tree.LineIndex()
	curPos, ok := li.OffsetToPos(offset)
	if !ok {
		return stmtToks
	}
	mode := tree.Mode()

	startIdx := 0
	brackDepth := 0
	braceDepth := 0

	updateContainerDepth := func(tok cst.Token) {
		if tok.Kind() != token.KindSymbol {
			return
		}
		switch tok.Text() {
		case "[":
			if braceDepth == 0 {
				brackDepth++
			}
		case "]":
			if braceDepth == 0 && brackDepth > 0 {
				brackDepth--
			}
		case "{":
			if brackDepth == 0 {
				braceDepth++
			}
		case "}":
			if brackDepth == 0 && braceDepth > 0 {
				braceDepth--
			}
		}
	}

	prevEndPos, pOK := li.OffsetToPos(max(stmtToks[0].Span().Start, stmtToks[0].Span().End-1))
	prevEndLine := 0
	if pOK {
		prevEndLine = prevEndPos.Line
	}
	updateContainerDepth(stmtToks[0])

	for i := 1; i < len(stmtToks); i++ {
		tok := stmtToks[i]
		tp, tOK := li.OffsetToPos(tok.Span().Start)
		tokLine := prevEndLine
		if tOK {
			tokLine = tp.Line
		}
		if tokLine > prevEndLine && brackDepth == 0 && braceDepth == 0 {
			lineToks, la := collectLineTokensFromTree(tree, tok)
			if !canContinueSingleStatementAcrossNewline(blockKind, mode, stmtToks[startIdx:i], lineToks, la) {
				startIdx = i
			}
		}
		ep, eOK := li.OffsetToPos(max(tok.Span().Start, tok.Span().End-1))
		if eOK {
			prevEndLine = ep.Line
		} else {
			prevEndLine = tokLine
		}
		updateContainerDepth(tok)
	}

	if curPos.Line > prevEndLine && brackDepth == 0 && braceDepth == 0 {
		prevStmt := stmtToks[startIdx:]
		nextTok, hasNext := nextTokenAfter(tree.Root(), stmtToks[len(stmtToks)-1])
		if !hasNext {
			if !isIncompleteStatementPrefix(mode, prevStmt) {
				return nil
			}
			return prevStmt
		}
		if nextTok.Kind() == token.KindSymbol && (nextTok.Text() == "}" || nextTok.Text() == ";") {
			if !isIncompleteStatementPrefix(mode, prevStmt) {
				return nil
			}
			return prevStmt
		}
		if np, nOK := li.OffsetToPos(nextTok.Span().Start); nOK && np.Line > curPos.Line {
			if !isIncompleteStatementPrefix(mode, prevStmt) {
				return nil
			}
			return prevStmt
		}
		lineToks, la := collectLineTokensFromTree(tree, nextTok)
		if !canContinueSingleStatementAcrossNewline(blockKind, mode, prevStmt, lineToks, la) {
			return nil
		}
	}
	return stmtToks[startIdx:]
}

type lineLookahead struct {
	termSym       string
	afterTok      cst.Token
	hasAfter      bool
	afterAfterTok cst.Token
	hasAfterAfter bool
}

func collectLineTokensFromTree(tree *syntax.Tree, firstTok cst.Token) ([]cst.Token, lineLookahead) {
	var out []cst.Token
	cur := firstTok
	for {
		if cur.Kind() == token.KindSymbol {
			switch cur.Text() {
			case ";", "{", "}", "[":
				return out, lineLookahead{termSym: cur.Text()}
			}
		}
		out = append(out, cur)
		next, ok := nextTokenAfter(tree.Root(), cur)
		if !ok {
			return out, lineLookahead{}
		}
		if hasNewlineBetweenAdjacentTokens(cur, next) {
			after2, ok2 := nextTokenAfter(tree.Root(), next)
			return out, lineLookahead{
				afterTok:      next,
				hasAfter:      true,
				afterAfterTok: after2,
				hasAfterAfter: ok2,
			}
		}
		cur = next
	}
}

func collectLineTokensFromSlice(tail []cst.Token) ([]cst.Token, lineLookahead) {
	var out []cst.Token
	for i, cur := range tail {
		if i > 0 && hasNewlineBetweenAdjacentTokens(tail[i-1], cur) {
			la := lineLookahead{
				afterTok: cur,
				hasAfter: true,
			}
			if i+1 < len(tail) {
				la.afterAfterTok = tail[i+1]
				la.hasAfterAfter = true
			}
			return out, la
		}
		if cur.Kind() == token.KindSymbol {
			switch cur.Text() {
			case ";", "{", "}", "[":
				return out, lineLookahead{termSym: cur.Text()}
			}
		}
		out = append(out, cur)
	}
	return out, lineLookahead{}
}

func isIncompleteStatementPrefix(mode syntax.SyntaxMode, prevStmt []cst.Token) bool {
	if len(prevStmt) == 0 {
		return false
	}
	atLeast2024 := mode.AtLeastEdition2024()
	last := prevStmt[len(prevStmt)-1]
	if last.Kind() == token.KindSymbol {
		switch last.Text() {
		case "=", "-", ".", ",", "(", "[":
			return true
		case "<":
			return len(prevStmt) == 2 && prevStmt[0].Kind() == token.KindIdent && prevStmt[0].Text() == "map"
		}
	}
	openParens := 0
	openMapAngle := false
	for i, t := range prevStmt {
		if t.Kind() == token.KindSymbol {
			switch t.Text() {
			case "(":
				openParens++
			case ")":
				if openParens > 0 {
					openParens--
				}
			case "<":
				if i == 1 && prevStmt[0].Kind() == token.KindIdent && prevStmt[0].Text() == "map" {
					openMapAngle = true
				}
			case ">":
				openMapAngle = false
			}
		}
	}
	if openParens > 0 || openMapAngle {
		return true
	}
	firstTxt := prevStmt[0].Text()
	if len(prevStmt) == 1 && prevStmt[0].Kind() == token.KindIdent {
		switch firstTxt {
		case "syntax", "edition", "package", "import", "option",
			"optional", "repeated", "required",
			"message", "enum", "service", "oneof", "extend",
			"extensions", "reserved", "rpc", "group":
			return true
		case "export", "local":
			return atLeast2024
		}
		return false
	}
	if last.Kind() != token.KindIdent {
		return false
	}
	switch last.Text() {
	case "public", "weak", "option":
		return firstTxt == "import" && len(prevStmt) == 2 && isValidImportModifier(last.Text(), mode)
	case "message", "enum":
		return atLeast2024 && len(prevStmt) == 2 && (firstTxt == "export" || firstTxt == "local")
	case "group":
		return len(prevStmt) == 2 && isFieldLabelKeyword(firstTxt)
	case "returns", "stream":
		return firstTxt == "rpc"
	case "to":
		return firstTxt == "reserved" || firstTxt == "extensions"
	}
	return false
}

func stripClosedBracketSpans(raw []cst.Token, splitIdx int) ([]cst.Token, int, bool, bool) {
	var out []cst.Token
	adjSplit := splitIdx
	hadCompact := false
	afterCompact := false
	for i := 0; i < len(raw); i++ {
		t := raw[i]
		if t.Kind() == token.KindSymbol && t.Text() == "[" {
			hadCompact = true
			depth := 1
			j := i + 1
			for j < len(raw) && depth > 0 {
				if raw[j].Kind() == token.KindSymbol {
					if raw[j].Text() == "[" {
						depth++
					} else if raw[j].Text() == "]" {
						depth--
					}
				}
				j++
			}
			removed := j - i
			if i < splitIdx {
				if j <= splitIdx {
					adjSplit -= removed
				} else {
					adjSplit = len(out)
				}
			}
			i = j - 1
			continue
		}
		if hadCompact {
			afterCompact = true
		}
		out = append(out, t)
	}
	return out, adjSplit, hadCompact, afterCompact
}

func canContinueSingleStatementAcrossNewline(
	blockKind cst.NodeKind,
	mode syntax.SyntaxMode,
	prevStmt []cst.Token,
	nextLine []cst.Token,
	la lineLookahead,
) bool {
	if len(prevStmt) == 0 {
		return false
	}
	if len(nextLine) == 0 && (la.termSym == "" || la.termSym == "}") {
		return false
	}
	if len(nextLine) >= 1 && nextLine[0].Kind() == token.KindIdent && nextLine[0].Text() == "map" {
		if len(nextLine) >= 2 && nextLine[1].Kind() == token.KindSymbol && nextLine[1].Text() == "<" {
			return false
		}
		if len(nextLine) == 1 && la.termSym == "" && la.hasAfter && la.afterTok.Kind() == token.KindSymbol && la.afterTok.Text() == "<" {
			return false
		}
	}

	combined := make([]cst.Token, 0, len(prevStmt)+len(nextLine))
	combined = append(combined, prevStmt...)
	splitIdx := len(combined)
	combined = append(combined, nextLine...)

	toks, adjSplit, hadCompact, afterCompact := stripClosedBracketSpans(combined, splitIdx)
	if afterCompact || len(toks) == 0 {
		return false
	}
	if hadCompact && la.termSym == "[" {
		return false
	}
	return isValidSingleStatementPrefix(blockKind, mode, toks, adjSplit, hadCompact, la)
}

func tokenFollowedBySymbol(toks []cst.Token, idx int, la lineLookahead, sym string) bool {
	if idx+1 < len(toks) {
		return toks[idx+1].Kind() == token.KindSymbol && toks[idx+1].Text() == sym
	}
	if la.termSym != "" {
		return la.termSym == sym
	}
	return la.hasAfter && la.afterTok.Kind() == token.KindSymbol && la.afterTok.Text() == sym
}

func isValidSingleStatementPrefix(
	blockKind cst.NodeKind,
	mode syntax.SyntaxMode,
	toks []cst.Token,
	splitIdx int,
	hadCompact bool,
	la lineLookahead,
) bool {
	termSym := la.termSym
	atLeast2024 := mode.AtLeastEdition2024()
	forbidVis := atLeast2024 && (blockKind == cst.KindFile || blockKind == cst.KindMessageDecl || blockKind == cst.KindGroupDecl)
	first := toks[0]
	if first.Kind() == token.KindSymbol {
		if first.Text() == "." && blockAllowsFields(blockKind) {
			return isValidFieldOrMapOrGroupPrefix(blockKind, forbidVis, toks, splitIdx, hadCompact, la)
		}
		return false
	}
	if first.Kind() != token.KindIdent {
		return false
	}

	switch first.Text() {
	case "syntax", "edition":
		if blockKind == cst.KindFile {
			if hadCompact || (termSym != "" && termSym != ";") || len(toks) > 3 {
				return false
			}
			if len(toks) >= 2 && (toks[1].Kind() != token.KindSymbol || toks[1].Text() != "=") {
				return false
			}
			if len(toks) == 3 && toks[2].Kind() != token.KindString {
				return false
			}
			if termSym == ";" && len(toks) < 3 {
				return false
			}
			return true
		}

	case "package":
		if blockKind == cst.KindFile {
			if hadCompact || (termSym != "" && termSym != ";") || len(toks) < 2 {
				return false
			}
			for i := 1; i < len(toks); i++ {
				if i%2 == 1 {
					if toks[i].Kind() != token.KindIdent {
						return false
					}
					if i >= splitIdx && isTopLevelStarterKeyword(toks[i].Text(), atLeast2024) {
						if !tokenFollowedBySymbol(toks, i, la, ".") {
							return false
						}
					}
				} else if toks[i].Kind() != token.KindSymbol || toks[i].Text() != "." {
					return false
				}
			}
			if termSym == ";" && len(toks)%2 == 1 {
				return false
			}
			return true
		}

	case "import":
		if blockKind == cst.KindFile {
			if hadCompact || (termSym != "" && termSym != ";") || len(toks) < 2 {
				return false
			}
			i := 1
			if toks[i].Kind() == token.KindIdent && isValidImportModifier(toks[i].Text(), mode) {
				i++
				if i >= len(toks) {
					return termSym == ""
				}
			}
			for ; i < len(toks); i++ {
				if toks[i].Kind() != token.KindString {
					return false
				}
			}
			return true
		}

	case "option":
		if blockKind != cst.KindExtendDecl {
			if hadCompact {
				return false
			}
			return isValidOptionStatementPrefix(forbidVis, toks, splitIdx, la)
		}

	case "reserved":
		if blockKind == cst.KindMessageDecl || blockKind == cst.KindGroupDecl || blockKind == cst.KindEnumDecl {
			if hadCompact || (termSym != "" && termSym != ";") {
				return false
			}
			return isValidReservedPrefix(mode, toks[1:], max(0, splitIdx-1), termSym)
		}

	case "extensions":
		if blockKind == cst.KindMessageDecl || blockKind == cst.KindGroupDecl {
			if termSym != "" && termSym != ";" && termSym != "[" {
				return false
			}
			return isValidExtensionsPrefix(toks[1:], termSym)
		}

	case "service":
		if blockKind == cst.KindFile {
			if hadCompact || (termSym != "" && termSym != "{") || len(toks) != 2 {
				return false
			}
			return toks[1].Kind() == token.KindIdent &&
				!(1 >= splitIdx && isNonQualifiedTailIdent(toks[1].Text(), atLeast2024) && !tokenFollowedBySymbol(toks, 1, la, "{"))
		}

	case "message", "enum":
		if blockKind == cst.KindFile || blockKind == cst.KindMessageDecl || blockKind == cst.KindGroupDecl {
			if hadCompact || (termSym != "" && termSym != "{") || len(toks) != 2 {
				return false
			}
			return toks[1].Kind() == token.KindIdent &&
				!(1 >= splitIdx && isNonQualifiedTailIdent(toks[1].Text(), atLeast2024) && !tokenFollowedBySymbol(toks, 1, la, "{"))
		}

	case "oneof":
		if blockKind == cst.KindMessageDecl || blockKind == cst.KindGroupDecl {
			if hadCompact || (termSym != "" && termSym != "{") || len(toks) != 2 {
				return false
			}
			return toks[1].Kind() == token.KindIdent &&
				!(1 >= splitIdx && isNonQualifiedTailIdent(toks[1].Text(), atLeast2024) && !tokenFollowedBySymbol(toks, 1, la, "{"))
		}

	case "export", "local":
		if forbidVis {
			if hadCompact || (termSym != "" && termSym != "{") || len(toks) > 3 {
				return false
			}
			if len(toks) >= 2 && (toks[1].Kind() != token.KindIdent || (toks[1].Text() != "message" && toks[1].Text() != "enum")) {
				return false
			}
			if len(toks) == 3 {
				if toks[2].Kind() != token.KindIdent ||
					(2 >= splitIdx && isNonQualifiedTailIdent(toks[2].Text(), atLeast2024) && !tokenFollowedBySymbol(toks, 2, la, "{")) {
					return false
				}
			} else if termSym == "{" {
				return false
			}
			return true
		}

	case "extend":
		if blockKind == cst.KindFile || blockKind == cst.KindMessageDecl || blockKind == cst.KindGroupDecl {
			if hadCompact || (termSym != "" && termSym != "{") || len(toks) < 2 {
				return false
			}
			_, ok := consumeQualTypeTokens(toks, 1, splitIdx, forbidVis, false, false, "{", la)
			if !ok {
				return false
			}
			if termSym == "{" && toks[len(toks)-1].Kind() == token.KindSymbol && toks[len(toks)-1].Text() == "." {
				return false
			}
			return true
		}

	case "rpc":
		if blockKind == cst.KindServiceDecl {
			if hadCompact || (termSym != "" && termSym != "{" && termSym != ";") {
				return false
			}
			return isValidRPCPrefix(forbidVis, toks, splitIdx, la)
		}
	}

	if blockKind == cst.KindEnumDecl {
		if termSym != "" && termSym != ";" && termSym != "[" {
			return false
		}
		if len(toks) > 4 {
			return false
		}
		if len(toks) >= 2 && (toks[1].Kind() != token.KindSymbol || toks[1].Text() != "=") {
			return false
		}
		if len(toks) == 2 {
			return termSym == ""
		}
		i := 2
		if toks[i].Kind() == token.KindSymbol && toks[i].Text() == "-" {
			i++
			if i >= len(toks) {
				return termSym == ""
			}
		}
		if toks[i].Kind() != token.KindInt {
			return false
		}
		return i+1 == len(toks)
	}

	if blockAllowsFields(blockKind) {
		return isValidFieldOrMapOrGroupPrefix(blockKind, forbidVis, toks, splitIdx, hadCompact, la)
	}
	return false
}

func isAllowedQualTypeIdent(
	toks []cst.Token,
	idx int,
	afterDot bool,
	allowVisType bool,
	forbidVis bool,
	endDelim string,
	la lineLookahead,
) bool {
	txt := toks[idx].Text()
	if !isNonQualifiedTailIdent(txt, forbidVis) {
		return true
	}
	if tokenFollowedBySymbol(toks, idx, la, ".") {
		return true
	}
	if endDelim != "" && tokenFollowedBySymbol(toks, idx, la, endDelim) {
		return true
	}
	if (afterDot || endDelim != "" || allowVisType) && (txt == "export" || txt == "local") {
		if idx+1 < len(toks) && toks[idx+1].Kind() == token.KindIdent &&
			toks[idx+1].Text() != "message" && toks[idx+1].Text() != "enum" {
			return true
		}
		if idx+1 == len(toks) && la.termSym == "" && la.hasAfter &&
			la.afterTok.Kind() == token.KindIdent &&
			la.afterTok.Text() != "message" && la.afterTok.Text() != "enum" &&
			la.hasAfterAfter && la.afterAfterTok.Kind() == token.KindSymbol && la.afterAfterTok.Text() == "=" {
			return true
		}
	}
	return false
}

func consumeQualTypeTokens(
	toks []cst.Token,
	start, splitIdx int,
	forbidVis, allowVisType, stopAtNonType bool,
	endDelim string,
	la lineLookahead,
) (int, bool) {
	i := start
	if i >= len(toks) {
		return i, true
	}
	hasLeadingDot := false
	if toks[i].Kind() == token.KindSymbol && toks[i].Text() == "." {
		hasLeadingDot = true
		i++
		if i >= len(toks) {
			return i, true
		}
	}
	if toks[i].Kind() != token.KindIdent {
		return i, false
	}
	if !hasLeadingDot {
		if !isAllowedQualTypeIdent(toks, i, false, allowVisType, forbidVis, endDelim, la) {
			return i, false
		}
	} else if (i == splitIdx || i == splitIdx+1) &&
		!isAllowedQualTypeIdent(toks, i, true, false, forbidVis, endDelim, la) {
		return i, false
	}
	i++
	for i < len(toks) && toks[i].Kind() == token.KindSymbol && toks[i].Text() == "." {
		i++
		if i >= len(toks) {
			return i, true
		}
		if toks[i].Kind() != token.KindIdent {
			return i, false
		}
		if (i == splitIdx || i == splitIdx+1) &&
			!isAllowedQualTypeIdent(toks, i, true, false, forbidVis, endDelim, la) {
			return i, false
		}
		i++
	}
	if !stopAtNonType && i != len(toks) {
		return i, false
	}
	return i, true
}

func isValidOptionStatementPrefix(
	forbidVis bool,
	toks []cst.Token,
	splitIdx int,
	la lineLookahead,
) bool {
	termSym := la.termSym
	i := 1
	if i >= len(toks) {
		return termSym == ""
	}
	for {
		if toks[i].Kind() == token.KindSymbol && toks[i].Text() == "(" {
			i++
			if i >= len(toks) {
				return termSym == ""
			}
			nextIdx, ok := consumeQualTypeTokens(toks, i, splitIdx, forbidVis, false, true, ")", la)
			if !ok {
				return false
			}
			i = nextIdx
			if i >= len(toks) {
				return termSym == ""
			}
			if toks[i].Kind() != token.KindSymbol || toks[i].Text() != ")" {
				return false
			}
			i++
		} else if toks[i].Kind() == token.KindIdent {
			if i >= splitIdx && isNonQualifiedTailIdent(toks[i].Text(), forbidVis) {
				if !tokenFollowedBySymbol(toks, i, la, ".") &&
					!tokenFollowedBySymbol(toks, i, la, "=") {
					return false
				}
			}
			i++
		} else {
			return false
		}

		if i >= len(toks) {
			return termSym == ""
		}
		if toks[i].Kind() == token.KindSymbol && toks[i].Text() == "." {
			i++
			if i >= len(toks) {
				return termSym == ""
			}
			continue
		}
		break
	}

	if toks[i].Kind() != token.KindSymbol || toks[i].Text() != "=" {
		return false
	}
	i++
	if i >= len(toks) {
		return termSym == "" || termSym == "{"
	}

	switch toks[i].Kind() {
	case token.KindString:
		for ; i < len(toks); i++ {
			if toks[i].Kind() != token.KindString {
				return false
			}
		}
		return termSym == "" || termSym == ";"
	case token.KindInt, token.KindFloat:
		return i+1 == len(toks) && (termSym == "" || termSym == ";")
	case token.KindIdent:
		if isNonQualifiedTailIdent(toks[i].Text(), forbidVis) {
			return false
		}
		return i+1 == len(toks) && (termSym == "" || termSym == ";")
	case token.KindSymbol:
		if toks[i].Text() != "-" {
			return false
		}
		i++
		if i >= len(toks) {
			return termSym == ""
		}
		if i+1 != len(toks) {
			return false
		}
		if toks[i].Kind() == token.KindInt || toks[i].Kind() == token.KindFloat ||
			(toks[i].Kind() == token.KindIdent && (toks[i].Text() == "inf" || toks[i].Text() == "nan")) {
			return termSym == "" || termSym == ";"
		}
		return false
	}
	return false
}

func isValidReservedPrefix(mode syntax.SyntaxMode, toks []cst.Token, splitIdx int, termSym string) bool {
	if len(toks) == 0 {
		return termSym == ""
	}
	atLeast2024 := mode.AtLeastEdition2024()
	if toks[0].Kind() == token.KindString {
		if mode.IsEdition() {
			return false
		}
		prevComma := true
		for _, t := range toks {
			if t.Kind() == token.KindString {
				prevComma = false
				continue
			}
			if t.Kind() == token.KindSymbol && t.Text() == "," && !prevComma {
				prevComma = true
				continue
			}
			return false
		}
		return !(termSym == ";" && prevComma)
	}
	if toks[0].Kind() == token.KindIdent {
		if !mode.IsEdition() {
			return false
		}
		for i, t := range toks {
			if i%2 == 0 {
				if t.Kind() != token.KindIdent || (i >= splitIdx && isNonQualifiedTailIdent(t.Text(), atLeast2024)) {
					return false
				}
			} else if t.Kind() != token.KindSymbol || t.Text() != "," {
				return false
			}
		}
		return !(termSym == ";" && len(toks)%2 == 0)
	}
	return isValidRangeListPrefix(toks, true, termSym)
}

func isValidExtensionsPrefix(toks []cst.Token, termSym string) bool {
	return isValidRangeListPrefix(toks, false, termSym)
}

func isValidRangeListPrefix(toks []cst.Token, allowSigned bool, termSym string) bool {
	if len(toks) == 0 {
		return termSym == ""
	}
	i := 0
	for {
		if allowSigned && toks[i].Kind() == token.KindSymbol && toks[i].Text() == "-" {
			i++
			if i >= len(toks) {
				return termSym == ""
			}
		}
		if toks[i].Kind() != token.KindInt {
			return false
		}
		i++
		if i >= len(toks) {
			return true
		}
		if toks[i].Kind() == token.KindIdent && toks[i].Text() == "to" {
			i++
			if i >= len(toks) {
				return termSym == ""
			}
			if toks[i].Kind() == token.KindIdent && toks[i].Text() == "max" {
				i++
			} else {
				if allowSigned && toks[i].Kind() == token.KindSymbol && toks[i].Text() == "-" {
					i++
					if i >= len(toks) {
						return termSym == ""
					}
				}
				if toks[i].Kind() != token.KindInt {
					return false
				}
				i++
			}
			if i >= len(toks) {
				return true
			}
		}
		if toks[i].Kind() != token.KindSymbol || toks[i].Text() != "," {
			return false
		}
		i++
		if i >= len(toks) {
			return termSym == ""
		}
	}
}

func isValidRPCPrefix(
	forbidVis bool,
	toks []cst.Token,
	splitIdx int,
	la lineLookahead,
) bool {
	termSym := la.termSym
	if len(toks) < 2 {
		return termSym == ""
	}
	if toks[1].Kind() != token.KindIdent ||
		(1 >= splitIdx && isNonQualifiedTailIdent(toks[1].Text(), forbidVis) &&
			!tokenFollowedBySymbol(toks, 1, la, "(")) {
		return false
	}
	consumeParam := func(idx int) (int, bool, bool) {
		if idx >= len(toks) {
			return idx, false, termSym == ""
		}
		if toks[idx].Kind() != token.KindSymbol || toks[idx].Text() != "(" {
			return idx, false, false
		}
		idx++
		if idx >= len(toks) {
			return idx, false, termSym == ""
		}
		if toks[idx].Kind() == token.KindIdent && toks[idx].Text() == "stream" {
			if !tokenFollowedBySymbol(toks, idx, la, ".") &&
				!tokenFollowedBySymbol(toks, idx, la, ")") {
				idx++
				if idx >= len(toks) {
					return idx, false, termSym == ""
				}
			}
		}
		endIdx, ok := consumeQualTypeTokens(toks, idx, splitIdx, forbidVis, false, true, ")", la)
		if !ok {
			return idx, false, false
		}
		idx = endIdx
		if idx >= len(toks) {
			return idx, false, termSym == ""
		}
		if toks[idx].Kind() != token.KindSymbol || toks[idx].Text() != ")" {
			return idx, false, false
		}
		return idx + 1, true, true
	}

	i, doneIn, okIn := consumeParam(2)
	if !okIn || !doneIn {
		return okIn
	}
	if i >= len(toks) {
		return termSym == ""
	}
	if toks[i].Kind() != token.KindIdent || toks[i].Text() != "returns" {
		return false
	}
	i++
	if i >= len(toks) {
		return termSym == ""
	}
	i, doneOut, okOut := consumeParam(i)
	if !okOut || !doneOut {
		return okOut
	}
	return i == len(toks)
}

func isValidFieldOrMapOrGroupPrefix(
	blockKind cst.NodeKind,
	forbidVis bool,
	toks []cst.Token,
	splitIdx int,
	hadCompact bool,
	la lineLookahead,
) bool {
	termSym := la.termSym
	var i int
	if toks[0].Kind() == token.KindIdent && toks[0].Text() == "map" &&
		len(toks) >= 2 && toks[1].Kind() == token.KindSymbol && toks[1].Text() == "<" {
		if blockKind != cst.KindMessageDecl && blockKind != cst.KindGroupDecl {
			return false
		}
		if termSym == "{" {
			return false
		}
		if len(toks) == 2 {
			return termSym == "" && !hadCompact
		}
		if toks[2].Kind() != token.KindIdent {
			return false
		}
		if len(toks) == 3 && 2 >= splitIdx && !tokenFollowedBySymbol(toks, 2, la, ",") {
			if !isMapKeyScalarOrPrefix(toks[2].Text()) {
				return false
			}
			return termSym == "" && !hadCompact
		}
		if !isMapKeyScalarTypeName(toks[2].Text()) {
			return false
		}
		if len(toks) == 3 {
			return termSym == "" && !hadCompact
		}
		if toks[3].Kind() != token.KindSymbol || toks[3].Text() != "," {
			return false
		}
		if len(toks) == 4 {
			return termSym == "" && !hadCompact
		}
		i = 4
		if toks[i].Kind() == token.KindIdent && isScalarTypeName(toks[i].Text()) {
			i++
		} else {
			nextIdx, ok := consumeQualTypeTokens(toks, i, splitIdx, forbidVis, false, true, ">", la)
			if !ok {
				return false
			}
			i = nextIdx
			if toks[i-1].Kind() == token.KindSymbol && toks[i-1].Text() == "." && i < len(toks) {
				return false
			}
		}
		if i >= len(toks) {
			return termSym == "" && !hadCompact
		}
		if toks[i].Kind() != token.KindSymbol || toks[i].Text() != ">" {
			return false
		}
		i++
	} else {
		hadLabel := false
		if toks[i].Kind() == token.KindIdent && isFieldLabelKeyword(toks[i].Text()) {
			if blockKind == cst.KindOneofDecl {
				return false
			}
			hadLabel = true
			i++
			if i >= len(toks) {
				return termSym == "" && !hadCompact
			}
		}

		if toks[i].Kind() == token.KindIdent && toks[i].Text() == "group" {
			if (!hadLabel && blockKind != cst.KindOneofDecl) || termSym == ";" {
				return false
			}
			i++
			if i >= len(toks) {
				return termSym == "" && !hadCompact
			}
			if toks[i].Kind() != token.KindIdent ||
				(i >= splitIdx && (!isASCIIUpperIdentStart(toks[i].Text()) || isNonQualifiedTailIdent(toks[i].Text(), forbidVis)) &&
					!tokenFollowedBySymbol(toks, i, la, "=")) {
				return false
			}
			i++
			if i >= len(toks) {
				return termSym == "" && !hadCompact
			}
			if toks[i].Kind() != token.KindSymbol || toks[i].Text() != "=" {
				return false
			}
			i++
			if i >= len(toks) {
				return termSym == "" && !hadCompact
			}
			if toks[i].Kind() != token.KindInt {
				return false
			}
			return i+1 == len(toks)
		}

		if termSym == "{" {
			return false
		}
		if toks[i].Kind() == token.KindIdent && (isScalarTypeName(toks[i].Text()) || toks[i].Text() == "map") {
			if tokenFollowedBySymbol(toks, i, la, ".") {
				return false
			}
			i++
		} else {
			nextIdx, ok := consumeQualTypeTokens(toks, i, splitIdx, forbidVis, hadLabel, true, "", la)
			if !ok {
				return false
			}
			i = nextIdx
			if toks[i-1].Kind() == token.KindSymbol && toks[i-1].Text() == "." && i < len(toks) {
				return false
			}
		}
	}

	if i >= len(toks) {
		return termSym == "" && !hadCompact
	}
	if toks[i].Kind() != token.KindIdent {
		return false
	}
	if i == splitIdx {
		if !tokenFollowedBySymbol(toks, i, la, "=") {
			return false
		}
	}
	i++
	if i >= len(toks) {
		return !hadCompact && (termSym == "" || termSym == ";")
	}
	if toks[i].Kind() != token.KindSymbol || toks[i].Text() != "=" {
		return false
	}
	i++
	if i >= len(toks) {
		return termSym == "" && !hadCompact
	}
	if toks[i].Kind() != token.KindInt {
		return false
	}
	return i+1 == len(toks)
}

// findMatchingAggregateOpenBrace checks whether before[closeIdx] (`}`) closes an
// option aggregate `{ ... }` value preceded by `=`, returning the index of `{`
// when it does and -1 when `}` closes a declaration block (`message`, `enum`, etc.).
func findMatchingAggregateOpenBrace(before []cst.Token, closeIdx int) int {
	depth := 1
	for j := closeIdx - 1; j >= 0; j-- {
		if before[j].Kind() != token.KindSymbol {
			continue
		}
		switch before[j].Text() {
		case "}":
			depth++
		case "{":
			depth--
			if depth == 0 {
				if j > 0 && before[j-1].Kind() == token.KindSymbol && before[j-1].Text() == "=" {
					return j
				}
				return -1
			}
		}
	}
	return -1
}

// resolveFieldSlotMessage returns the innermost enclosing KindMessageDecl or
// KindGroupDecl when ctx sits in a legal field or bare `oneof|` prefix slot of
// that message/group body, and a zero cst.Node otherwise.
func resolveFieldSlotMessage(ctx cursorContext) cst.Node {
	if ctx.tree == nil || ctx.layout.structTree == nil || ctx.inComment {
		return cst.Node{}
	}
	offset := ctx.offset
	mode := ctx.tree.Mode()
	atLeast2024 := mode.AtLeastEdition2024()
	var best cst.Node

	checkUnterminatedNode := func(parent, ch cst.Node, cLimit int) (handled, isNonField bool) {
		prevToks, okPrev := isUnterminatedPreErrorNode(ch)
		if !okPrev {
			return false, false
		}
		parentAllowsVis := atLeast2024 && (parent.Kind() == cst.KindMessageDecl || parent.Kind() == cst.KindGroupDecl)
		return true, offsetIsNonFieldInErrorTokens(
			prevToks,
			max(ch.FullSpan().End, cLimit),
			offset,
			parentAllowsVis,
			parent.Kind() == cst.KindOneofDecl,
			mode,
		)
	}

	var walk func(parent cst.Node, childBound int)
	walk = func(parent cst.Node, childBound int) {
		children := slices.Collect(parent.ChildNodes())
		for i := 0; i < len(children); i++ {
			ch := children[i]
			cLimit := childBound
			if i+1 < len(children) {
				cLimit = children[i+1].FullSpan().Start
			}

			// Handle illegal two-node error-recovered blocks (such as `service Svc   { ... }`
			// or `export service\n Svc { ... }` inside a message body) with zero trivia cracks.
			if i+1 < len(children) && children[i+1].Kind() == cst.KindError && isNonFieldBlockStart(ch) {
				errNode := children[i+1]
				if errNodeHasBlockBraceHeader(errNode) {
					nextLimit := childBound
					if i+2 < len(children) {
						nextLimit = children[i+2].FullSpan().Start
					}
					errCloseEnd := max(errNode.FullSpan().End, nextLimit)
					if errRB, hasErrRB := findLastChildSymbol(errNode, "}"); hasErrRB && !nodeHasUnclosedDelimiter(errNode) {
						errCloseEnd = errRB.Span().End
					}
					if ch.Span().Start <= offset && offset <= errCloseEnd {
						best = cst.Node{}
						return
					}
					i++
					continue
				}
			}

			// Coalesce an unterminated statement node immediately preceding a `cst.KindError`
			// sibling (e.g. `repeated string\n reserved 2 to 4;` where the parser consumed
			// `reserved` as the field name into `ch` and left `2 to 4;` in `children[i+1]`).
			if i+1 < len(children) && children[i+1].Kind() == cst.KindError {
				if prevToks, okPrev := isUnterminatedPreErrorNode(ch); okPrev {
					parentAllowsVis := atLeast2024 && (parent.Kind() == cst.KindMessageDecl || parent.Kind() == cst.KindGroupDecl)
					errToks := slices.Clone(prevToks)
					errFullEnd := ch.FullSpan().End
					for i+1 < len(children) && children[i+1].Kind() == cst.KindError {
						i++
						for tok := range children[i].Tokens() {
							if tok.Kind() == token.KindEOF {
								break
							}
							errToks = append(errToks, tok)
						}
						errFullEnd = children[i].FullSpan().End
						cLimit = childBound
						if i+1 < len(children) {
							cLimit = children[i+1].FullSpan().Start
						}
						if !tokensHaveUnclosedDelimiter(errToks) {
							break
						}
					}
					if offsetIsNonFieldInErrorTokens(
						errToks,
						max(errFullEnd, cLimit),
						offset,
						parentAllowsVis,
						parent.Kind() == cst.KindOneofDecl,
						mode,
					) {
						best = cst.Node{}
						return
					}
					continue
				}
			}

			switch ch.Kind() {
			case cst.KindMessageDecl, cst.KindGroupDecl:
				if ch.Kind() == cst.KindGroupDecl {
					for sub := range ch.ChildNodes() {
						if sub.Kind() != cst.KindCompactOptions {
							continue
						}
						subEnd := sub.Span().End
						if nodeHasUnclosedDelimiter(sub) {
							subEnd = max(sub.FullSpan().End, cLimit)
						}
						if sub.Span().Start <= offset && offset <= subEnd {
							best = cst.Node{}
							return
						}
					}
				}
				lb, hasLB := findChildSymbol(ch, "{")
				if !hasLB {
					if ch.Kind() == cst.KindMessageDecl {
						if handled, nonField := checkUnterminatedNode(parent, ch, cLimit); handled {
							if nonField {
								best = cst.Node{}
								return
							}
							continue
						}
						end := max(ch.FullSpan().End, cLimit)
						if ch.Span().Start <= offset && offset <= end {
							best = cst.Node{}
							return
						}
					}
					continue
				}
				bodyStart := lb.Span().End
				if ch.Span().Start <= offset && offset < bodyStart {
					if ch.Kind() == cst.KindMessageDecl {
						best = cst.Node{}
					}
					return
				}
				bodyEnd := max(ch.FullSpan().End, cLimit)
				if rb, hasRB := findLastChildSymbol(ch, "}"); hasRB {
					bodyEnd = rb.Span().Start
				}
				if bodyStart <= offset && offset <= bodyEnd {
					best = ch
					walk(ch, bodyEnd)
					return
				}

			case cst.KindOneofDecl:
				lb, hasLB := findChildSymbol(ch, "{")
				if !hasLB {
					if handled, nonField := checkUnterminatedNode(parent, ch, cLimit); handled {
						if nonField {
							best = cst.Node{}
							return
						}
						continue
					}
					end := max(ch.FullSpan().End, cLimit)
					if ch.Span().Start <= offset && offset <= end {
						best = cst.Node{}
						return
					}
					continue
				}
				bodyStart := lb.Span().End
				if ch.Span().Start <= offset && offset < bodyStart {
					best = cst.Node{}
					return
				}
				bodyEnd := max(ch.FullSpan().End, cLimit)
				if rb, hasRB := findLastChildSymbol(ch, "}"); hasRB {
					bodyEnd = rb.Span().Start
				}
				if bodyStart <= offset && offset <= bodyEnd {
					walk(ch, bodyEnd)
					return
				}

			case cst.KindExtendDecl:
				lb, hasLB := findChildSymbol(ch, "{")
				if !hasLB {
					if handled, nonField := checkUnterminatedNode(parent, ch, cLimit); handled {
						if nonField {
							best = cst.Node{}
							return
						}
						continue
					}
					end := max(ch.FullSpan().End, cLimit)
					if ch.Span().Start <= offset && offset <= end {
						best = cst.Node{}
						return
					}
					continue
				}
				bodyStart := lb.Span().End
				if ch.Span().Start <= offset && offset < bodyStart {
					best = cst.Node{}
					return
				}
				bodyEnd := max(ch.FullSpan().End, cLimit)
				if rb, hasRB := findLastChildSymbol(ch, "}"); hasRB {
					bodyEnd = rb.Span().Start
				}
				if bodyStart <= offset && offset <= bodyEnd {
					best = cst.Node{}
					walk(ch, bodyEnd)
					return
				}

			case cst.KindEnumDecl, cst.KindServiceDecl, cst.KindMethodDecl:
				_, hasLB := findChildSymbol(ch, "{")
				_, hasSemi := findLastChildSymbol(ch, ";")
				if !hasLB && !hasSemi {
					if handled, nonField := checkUnterminatedNode(parent, ch, cLimit); handled {
						if nonField {
							best = cst.Node{}
							return
						}
						continue
					}
				}
				end := max(ch.FullSpan().End, cLimit)
				if hasLB {
					if rb, hasRB := findLastChildSymbol(ch, "}"); hasRB {
						end = rb.Span().End
					}
				}
				if ch.Span().Start <= offset && offset <= end {
					best = cst.Node{}
					return
				}

			case cst.KindOptionDecl, cst.KindReservedDecl, cst.KindExtensionsDecl:
				semi, hasSemi := findLastChildSymbol(ch, ";")
				if hasSemi && !nodeHasUnclosedDelimiter(ch) {
					if ch.Span().Start <= offset && offset < semi.Span().End {
						best = cst.Node{}
						return
					}
					continue
				}
				if handled, nonField := checkUnterminatedNode(parent, ch, cLimit); handled {
					if nonField {
						best = cst.Node{}
						return
					}
					continue
				}
				end := ch.Span().End
				if nodeHasUnclosedDelimiter(ch) {
					end = max(ch.FullSpan().End, cLimit)
				}
				if ch.Span().Start <= offset && offset <= end {
					best = cst.Node{}
					return
				}

			case cst.KindCompactOptions, cst.KindMessageLiteral:
				end := ch.Span().End
				if nodeHasUnclosedDelimiter(ch) {
					end = max(ch.FullSpan().End, cLimit)
				}
				if ch.Span().Start <= offset && offset <= end {
					best = cst.Node{}
					return
				}

			case cst.KindFieldDecl:
				if handled, nonField := checkUnterminatedNode(parent, ch, cLimit); handled {
					if nonField {
						best = cst.Node{}
						return
					}
					continue
				}
				for sub := range ch.ChildNodes() {
					if sub.Kind() != cst.KindCompactOptions {
						continue
					}
					subEnd := sub.Span().End
					if nodeHasUnclosedDelimiter(sub) {
						subEnd = max(sub.FullSpan().End, cLimit)
					}
					if sub.Span().Start <= offset && offset <= subEnd {
						best = cst.Node{}
						return
					}
				}

			case cst.KindError:
				parentAllowsVis := atLeast2024 && (parent.Kind() == cst.KindMessageDecl || parent.Kind() == cst.KindGroupDecl)
				var errToks []cst.Token
				appendErrToks := func(n cst.Node) {
					for tok := range n.Tokens() {
						if tok.Kind() == token.KindEOF {
							break
						}
						errToks = append(errToks, tok)
					}
				}
				appendErrToks(ch)
				errFullEnd := ch.FullSpan().End
				for i+1 < len(children) && children[i+1].Kind() == cst.KindError && tokensHaveUnclosedDelimiter(errToks) {
					i++
					appendErrToks(children[i])
					errFullEnd = children[i].FullSpan().End
					cLimit = childBound
					if i+1 < len(children) {
						cLimit = children[i+1].FullSpan().Start
					}
				}
				if offsetIsNonFieldInErrorTokens(
					errToks,
					max(errFullEnd, cLimit),
					offset,
					parentAllowsVis,
					parent.Kind() == cst.KindOneofDecl,
					mode,
				) {
					best = cst.Node{}
					return
				}
			}
		}
	}

	root := ctx.layout.structTree.Root()
	walk(root, root.FullSpan().End)
	if best.IsZero() {
		return cst.Node{}
	}

	bestStart := best.Span().Start
	for _, b := range ctx.layout.blanked {
		if b.msgOwnerStart == bestStart && offset >= b.span.Start && offset < b.span.End {
			bAllowsVis := atLeast2024 && (b.parentKind == cst.KindMessageDecl || b.parentKind == cst.KindGroupDecl)
			if offsetIsNonFieldInErrorTokens(
				b.preHeaderToks,
				b.span.End,
				offset,
				bAllowsVis,
				b.parentKind == cst.KindOneofDecl,
				mode,
			) {
				return cst.Node{}
			}
		}
	}

	if len(ctx.stmtToks) > 0 && ctx.stmtToks[0].Kind() == token.KindIdent {
		kw := ctx.stmtToks[0].Text()
		if kw == "oneof" && (ctx.blockKind == cst.KindMessageDecl || ctx.blockKind == cst.KindGroupDecl) {
			if len(ctx.stmtToks) > 1 || offset > ctx.stmtToks[0].Span().End {
				return cst.Node{}
			}
		} else if isBlockInterceptedNonFieldKeyword(ctx.blockKind, ctx.allowsVisibility, kw) {
			return cst.Node{}
		} else if isMisplacedDeclKeyword(kw) && !stmtFirstIdentFollowedByDot(ctx.tree, ctx.stmtToks) {
			return cst.Node{}
		}
	}
	return best
}

func isBlockInterceptedNonFieldKeyword(blockKind cst.NodeKind, allowsVisibility bool, kw string) bool {
	switch blockKind {
	case cst.KindMessageDecl, cst.KindGroupDecl:
		switch kw {
		case "message", "enum", "oneof", "reserved", "extensions", "extend", "option":
			return true
		case "export", "local":
			return allowsVisibility
		}
	case cst.KindOneofDecl:
		return kw == "option"
	}
	return false
}

func isMisplacedDeclKeyword(kw string) bool {
	switch kw {
	case "service", "rpc", "syntax", "edition", "package", "import",
		"message", "enum", "oneof", "reserved", "extensions", "extend":
		return true
	}
	return false
}

func stmtFirstIdentFollowedByDot(tree *syntax.Tree, stmtToks []cst.Token) bool {
	if len(stmtToks) >= 2 {
		return stmtToks[1].Kind() == token.KindSymbol && stmtToks[1].Text() == "."
	}
	if len(stmtToks) == 1 && tree != nil {
		next, ok := nextTokenAfter(tree.Root(), stmtToks[0])
		return ok && next.Kind() == token.KindSymbol && next.Text() == "."
	}
	return false
}

func offsetInBracketOrBraceTokens(toks []cst.Token, boundEnd, offset int) bool {
	brackDepth := 0
	brackStart := -1
	braceDepth := 0
	braceStart := -1
	for _, tok := range toks {
		if tok.Kind() != token.KindSymbol {
			continue
		}
		sp := tok.Span()
		switch tok.Text() {
		case "[":
			if braceDepth == 0 {
				if brackDepth == 0 {
					brackStart = sp.Start
				}
				brackDepth++
			}
		case "]":
			if braceDepth == 0 && brackDepth > 0 {
				brackDepth--
				if brackDepth == 0 && brackStart <= offset && offset <= sp.End {
					return true
				}
			}
		case "{":
			if brackDepth == 0 {
				if braceDepth == 0 {
					braceStart = sp.Start
				}
				braceDepth++
			}
		case "}":
			if brackDepth == 0 && braceDepth > 0 {
				braceDepth--
				if braceDepth == 0 && braceStart <= offset && offset <= sp.End {
					return true
				}
			}
		}
	}
	if brackDepth > 0 && brackStart <= offset && offset <= boundEnd {
		return true
	}
	if braceDepth > 0 && braceStart <= offset && offset <= boundEnd {
		return true
	}
	return false
}

func isRecoverablePreErrorStmtKind(k cst.NodeKind) bool {
	switch k {
	case cst.KindSyntaxDecl, cst.KindEditionDecl,
		cst.KindImportDecl, cst.KindPackageDecl, cst.KindOptionDecl,
		cst.KindFieldDecl, cst.KindGroupDecl, cst.KindReservedDecl, cst.KindExtensionsDecl,
		cst.KindEnumValueDecl, cst.KindMethodDecl,
		cst.KindMessageDecl, cst.KindEnumDecl, cst.KindServiceDecl,
		cst.KindExtendDecl, cst.KindOneofDecl, cst.KindError:
		return true
	}
	return false
}

func isUnterminatedPreErrorNode(n cst.Node) ([]cst.Token, bool) {
	if n.IsZero() || !isRecoverablePreErrorStmtKind(n.Kind()) || nodeHasUnclosedDelimiter(n) {
		return nil, false
	}
	for ctok := range n.ChildTokens() {
		if ctok.Kind() == token.KindSymbol {
			switch ctok.Text() {
			case ";", "{", "}":
				return nil, false
			}
		}
	}
	var toks []cst.Token
	for tok := range n.Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		toks = append(toks, tok)
	}
	if len(toks) == 0 {
		return nil, false
	}
	if (n.Kind() == cst.KindSyntaxDecl || n.Kind() == cst.KindEditionDecl) &&
		toks[len(toks)-1].Kind() == token.KindString {
		// Preserve header declarations that already parsed their mode string literal
		// (e.g. `edition = "2024"` missing `;`), so `structTree.Mode()` remains intact.
		return nil, false
	}
	return toks, true
}

func collectErrorBlockHeaderTokens(prevNode, errNode cst.Node) ([]cst.Token, int, bool) {
	if errNode.Kind() != cst.KindError {
		return nil, 0, false
	}
	errLB, hasErrLB := findChildSymbol(errNode, "{")
	if !hasErrLB {
		return nil, 0, false
	}
	var hdr []cst.Token
	blankStart := -1
	if prevToks, okPrev := isUnterminatedPreErrorNode(prevNode); okPrev {
		hdr = append(hdr, prevToks...)
		blankStart = prevToks[0].Span().Start
	}
	for tok := range errNode.Tokens() {
		if tok.Kind() == token.KindEOF || tok.Span().Start >= errLB.Span().Start {
			break
		}
		if tok.Kind() == token.KindSymbol && (tok.Text() == ";" || tok.Text() == "}") {
			return nil, 0, false
		}
		if blankStart < 0 {
			blankStart = tok.Span().Start
		}
		hdr = append(hdr, tok)
	}
	if len(hdr) == 0 || blankStart < 0 {
		return nil, 0, false
	}
	return hdr, blankStart, true
}

func hasBalancedDelimiters(toks []cst.Token) bool {
	parenDepth := 0
	brackDepth := 0
	braceDepth := 0
	for _, tok := range toks {
		if tok.Kind() != token.KindSymbol {
			continue
		}
		switch tok.Text() {
		case "(":
			parenDepth++
		case ")":
			if parenDepth == 0 {
				return false
			}
			parenDepth--
		case "[":
			brackDepth++
		case "]":
			if brackDepth == 0 {
				return false
			}
			brackDepth--
		case "{":
			braceDepth++
		case "}":
			if braceDepth == 0 {
				return false
			}
			braceDepth--
		}
	}
	return parenDepth == 0 && brackDepth == 0 && braceDepth == 0
}

func hasBalancedBracketsAndBraces(toks []cst.Token) bool {
	brackDepth := 0
	braceDepth := 0
	for _, tok := range toks {
		if tok.Kind() != token.KindSymbol {
			continue
		}
		switch tok.Text() {
		case "[":
			brackDepth++
		case "]":
			if brackDepth == 0 {
				return false
			}
			brackDepth--
		case "{":
			braceDepth++
		case "}":
			if braceDepth == 0 {
				return false
			}
			braceDepth--
		}
	}
	return brackDepth == 0 && braceDepth == 0
}

func swallowedLegalChildBlockStart(
	parentKind cst.NodeKind,
	prevNode, errNode cst.Node,
	mode syntax.SyntaxMode,
) (int, cst.Token, []cst.Token, bool) {
	switch parentKind {
	case cst.KindFile, cst.KindMessageDecl, cst.KindGroupDecl, cst.KindServiceDecl, cst.KindOneofDecl, cst.KindExtendDecl:
	default:
		return 0, cst.Token{}, nil, false
	}
	hdr, blankStart, ok := collectErrorBlockHeaderTokens(prevNode, errNode)
	if !ok || len(hdr) < 2 {
		return 0, cst.Token{}, nil, false
	}
	for k := 1; k < len(hdr); k++ {
		if !hasNewlineBetweenAdjacentTokens(hdr[k-1], hdr[k]) || !hasBalancedBracketsAndBraces(hdr[:k]) {
			continue
		}
		if isValidChildBlockHeader(parentKind, hdr[k:], mode) {
			return blankStart, hdr[k], slices.Clone(hdr[:k]), true
		}
	}
	return 0, cst.Token{}, nil, false
}

func isProto2GroupBlockHeader(tail []cst.Token, requireLabel bool) bool {
	idx := 0
	if idx < len(tail) && tail[idx].Kind() == token.KindIdent &&
		(tail[idx].Text() == "optional" || tail[idx].Text() == "repeated" || tail[idx].Text() == "required") {
		idx++
	} else if requireLabel {
		return false
	}
	if idx+4 > len(tail) ||
		tail[idx].Kind() != token.KindIdent || tail[idx].Text() != "group" ||
		tail[idx+1].Kind() != token.KindIdent ||
		tail[idx+2].Kind() != token.KindSymbol || tail[idx+2].Text() != "=" ||
		tail[idx+3].Kind() != token.KindInt {
		return false
	}
	rem := tail[idx+4:]
	if len(rem) == 0 {
		return true
	}
	return rem[0].Kind() == token.KindSymbol && rem[0].Text() == "[" &&
		rem[len(rem)-1].Kind() == token.KindSymbol && rem[len(rem)-1].Text() == "]" &&
		hasBalancedDelimiters(rem)
}

func isValidChildBlockHeader(parentKind cst.NodeKind, tail []cst.Token, mode syntax.SyntaxMode) bool {
	if len(tail) < 2 || tail[0].Kind() != token.KindIdent {
		return false
	}
	atLeast2024 := mode.AtLeastEdition2024()
	isProto2 := mode.IsProto2()
	inFileOrMsg := parentKind == cst.KindFile || parentKind == cst.KindMessageDecl || parentKind == cst.KindGroupDecl
	inMsg := parentKind == cst.KindMessageDecl || parentKind == cst.KindGroupDecl

	switch tail[0].Text() {
	case "oneof":
		return inMsg && len(tail) == 2 && tail[1].Kind() == token.KindIdent
	case "message", "enum":
		return inFileOrMsg && len(tail) == 2 && tail[1].Kind() == token.KindIdent
	case "export", "local":
		return atLeast2024 && inFileOrMsg && len(tail) == 3 &&
			tail[1].Kind() == token.KindIdent && (tail[1].Text() == "message" || tail[1].Text() == "enum") &&
			tail[2].Kind() == token.KindIdent
	case "service":
		return parentKind == cst.KindFile && len(tail) == 2 && tail[1].Kind() == token.KindIdent
	case "extend":
		if !inFileOrMsg {
			return false
		}
		idx := 1
		if tail[idx].Kind() == token.KindSymbol && tail[idx].Text() == "." {
			idx++
		}
		if idx >= len(tail) || tail[idx].Kind() != token.KindIdent {
			return false
		}
		idx++
		for idx < len(tail) {
			if idx+1 >= len(tail) || tail[idx].Kind() != token.KindSymbol || tail[idx].Text() != "." || tail[idx+1].Kind() != token.KindIdent {
				return false
			}
			idx += 2
		}
		return true
	case "rpc":
		return parentKind == cst.KindServiceDecl && len(tail) >= 8 &&
			tail[1].Kind() == token.KindIdent &&
			tail[2].Kind() == token.KindSymbol && tail[2].Text() == "(" &&
			tail[len(tail)-1].Kind() == token.KindSymbol && tail[len(tail)-1].Text() == ")" &&
			hasBalancedDelimiters(tail[2:])
	case "optional", "repeated", "required":
		return isProto2 && (inMsg || parentKind == cst.KindExtendDecl) && isProto2GroupBlockHeader(tail, true)
	case "group":
		return isProto2 && parentKind == cst.KindOneofDecl && isProto2GroupBlockHeader(tail, false)
	}
	return false
}

type swallowedBlockMatch struct {
	parentStart   int
	msgOwnerStart int
	parentKind    cst.NodeKind
	blankStart    int
	preHeaderToks []cst.Token
	blkStartTok   cst.Token
}

func findSwallowedLegalBlocks(root cst.Node, mode syntax.SyntaxMode) []swallowedBlockMatch {
	var out []swallowedBlockMatch
	isProto2 := mode.IsProto2()
	var walk func(parent cst.Node, enclosingMsgStart int)
	walk = func(parent cst.Node, enclosingMsgStart int) {
		pKind := parent.Kind()
		pStart := -1
		curMsgStart := enclosingMsgStart
		if pKind != cst.KindFile {
			pStart = parent.Span().Start
		}
		if pKind == cst.KindMessageDecl || pKind == cst.KindGroupDecl {
			curMsgStart = pStart
		} else if pKind != cst.KindOneofDecl {
			curMsgStart = -1
		}
		children := slices.Collect(parent.ChildNodes())
		for i, ch := range children {
			if ch.Kind() == cst.KindError {
				var prev cst.Node
				if i > 0 {
					if _, okPrev := isUnterminatedPreErrorNode(children[i-1]); okPrev {
						prev = children[i-1]
					}
				}
				if bStart, blkTok, preToks, ok := swallowedLegalChildBlockStart(pKind, prev, ch, mode); ok {
					out = append(out, swallowedBlockMatch{
						parentStart:   pStart,
						msgOwnerStart: curMsgStart,
						parentKind:    pKind,
						blankStart:    bStart,
						preHeaderToks: preToks,
						blkStartTok:   blkTok,
					})
					continue
				}
			}
			switch ch.Kind() {
			case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindServiceDecl:
				walk(ch, curMsgStart)
			case cst.KindOneofDecl, cst.KindExtendDecl:
				if isProto2 {
					walk(ch, curMsgStart)
				}
			}
		}
	}
	walk(root, -1)
	return out
}

func buildCursorTreeLayout(tree *syntax.Tree) cursorTreeLayout {
	if tree == nil {
		return cursorTreeLayout{}
	}
	mode := tree.Mode()
	matches := findSwallowedLegalBlocks(tree.Root(), mode)
	if len(matches) == 0 {
		return cursorTreeLayout{origTree: tree, structTree: tree}
	}

	var buf bytes.Buffer
	buf.Grow(tree.Root().FullSpan().End)
	tree.Green().WriteTo(&buf)
	shadow := buf.Bytes()

	curTree := tree
	var blanked []blankedPrevStmt
	for range 36 {
		if len(matches) == 0 {
			break
		}
		changed := false
		for _, m := range matches {
			bStart := m.blankStart
			blkStart := m.blkStartTok.Span().Start
			blankEnd := max(bStart, min(blkStart, m.blkStartTok.FullSpan().Start))
			if bStart < 0 || blankEnd <= bStart || blkStart > len(shadow) {
				continue
			}
			for j := bStart; j < blankEnd; j++ {
				if shadow[j] != '\n' {
					shadow[j] = ' '
					changed = true
				}
			}
			tokenEnd := bStart
			if nPre := len(m.preHeaderToks); nPre > 0 {
				tokenEnd = max(bStart, min(blankEnd, m.preHeaderToks[nPre-1].Span().End))
			}
			blanked = append(blanked, blankedPrevStmt{
				parentStart:   m.parentStart,
				msgOwnerStart: m.msgOwnerStart,
				parentKind:    m.parentKind,
				span:          span.Span{Start: bStart, End: blkStart},
				tokenEnd:      tokenEnd,
				blankEnd:      blankEnd,
				sourceTree:    curTree,
				preHeaderToks: m.preHeaderToks,
			})
		}
		if !changed {
			break
		}
		curTree = syntax.Parse(shadow, syntax.Options{File: tree.File()})
		matches = findSwallowedLegalBlocks(curTree.Root(), curTree.Mode())
	}
	return cursorTreeLayout{
		origTree:   tree,
		structTree: curTree,
		blanked:    blanked,
	}
}

func hasNewlineBetweenAdjacentTokens(first, second cst.Token) bool {
	checkSeq := func(seq func(yield func(cst.Trivia) bool)) bool {
		for tr := range seq {
			if tr.Kind() == token.TriviaNewline {
				return true
			}
			if tr.Kind() == token.TriviaBlockComment && strings.Contains(tr.Text(), "\n") {
				return true
			}
		}
		return false
	}
	return checkSeq(first.Trailing()) || checkSeq(second.Leading())
}

func hasNewlineBeforeTokenInNode(node cst.Node, target cst.Token) bool {
	var prev cst.Token
	hasPrev := false
	for tok := range node.Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		if tok.Span() == target.Span() {
			return hasPrev && hasNewlineBetweenAdjacentTokens(prev, tok)
		}
		prev = tok
		hasPrev = true
	}
	return false
}

func validBlockOrMethodDeclNameToken(
	walkRoot cst.Node,
	node cst.Node,
	nm cst.Token,
	ok bool,
	expectSym string,
	atLeast2024 bool,
) (cst.Token, bool) {
	if !ok || nm.Text() == "" {
		return cst.Token{}, false
	}
	if _, hasSym := findChildSymbol(node, expectSym); hasSym {
		return nm, true
	}
	if hasNewlineBeforeTokenInNode(node, nm) {
		if isNonQualifiedTailIdent(nm.Text(), atLeast2024) {
			return cst.Token{}, false
		}
		if next, hasNext := nextTokenAfter(walkRoot, nm); hasNext &&
			!hasNewlineBetweenAdjacentTokens(nm, next) &&
			!(next.Kind() == token.KindSymbol && (next.Text() == expectSym || next.Text() == "}")) {
			return cst.Token{}, false
		}
	}
	return nm, true
}

func isASCIIUpperIdentStart(s string) bool {
	return len(s) > 0 && s[0] >= 'A' && s[0] <= 'Z'
}

func validGroupDeclNameToken(walkRoot cst.Node, gd syntax.GroupDecl, atLeast2024 bool) (cst.Token, bool) {
	nm, ok := gd.NameToken()
	if !ok || nm.Text() == "" {
		return cst.Token{}, false
	}
	if _, hasLB := findChildSymbol(gd.Node(), "{"); hasLB {
		return nm, true
	}
	if _, hasEq := gd.Equals(); hasEq {
		return nm, true
	}
	if hasNewlineBeforeTokenInNode(gd.Node(), nm) {
		if !isASCIIUpperIdentStart(nm.Text()) || isNonQualifiedTailIdent(nm.Text(), atLeast2024) {
			return cst.Token{}, false
		}
		if next, hasNext := nextTokenAfter(walkRoot, nm); hasNext &&
			!hasNewlineBetweenAdjacentTokens(nm, next) &&
			!(next.Kind() == token.KindSymbol && (next.Text() == "=" || next.Text() == "{" || next.Text() == "}")) {
			return cst.Token{}, false
		}
	}
	return nm, true
}

func validFieldDeclNameToken(fd syntax.FieldDecl) (cst.Token, bool) {
	nm, ok := fd.NameToken()
	if !ok || nm.Text() == "" {
		return cst.Token{}, false
	}
	if _, hasEq := fd.Equals(); hasEq {
		return nm, true
	}
	if _, hasSemi := fd.Semicolon(); hasSemi {
		return nm, true
	}
	if hasNewlineBeforeTokenInNode(fd.Node(), nm) {
		return cst.Token{}, false
	}
	return nm, true
}

func validFieldDeclNameTokenInBound(fd syntax.FieldDecl, maxEnd int) (cst.Token, bool) {
	nm, ok := validFieldDeclNameToken(fd)
	if !ok || nm.Span().End > maxEnd {
		return cst.Token{}, false
	}
	return nm, true
}

func clampSpanEnd(sp span.Span, maxEnd int) span.Span {
	if sp.End > maxEnd {
		sp.End = max(sp.Start, maxEnd)
	}
	return sp
}

type effectivePackageDecl struct {
	name       protoreflect.FullName
	hasName    bool
	declSpan   span.Span
	nameSpan   span.Span
	identSpans []span.Span
}

func extractEffectivePackageFromTokens(
	root cst.Node,
	toks []cst.Token,
	declEnd int,
	hasSemi bool,
	atLeast2024 bool,
) (effectivePackageDecl, bool) {
	if len(toks) == 0 || toks[0].Kind() != token.KindIdent || toks[0].Text() != "package" {
		return effectivePackageDecl{}, false
	}
	nameToks := toks[1:]
	if len(nameToks) > 0 && nameToks[len(nameToks)-1].Kind() == token.KindSymbol && nameToks[len(nameToks)-1].Text() == ";" {
		nameToks = nameToks[:len(nameToks)-1]
	}
	truncated := false
	if !hasSemi && len(nameToks) > 0 {
		nextAfterAll, hasNextAfterAll := nextTokenAfter(root, nameToks[len(nameToks)-1])
		prev := toks[0]
		for i := 0; i < len(nameToks); i++ {
			cur := nameToks[i]
			if hasNewlineBetweenAdjacentTokens(prev, cur) {
				lineEnd := i + 1
				for lineEnd < len(nameToks) && !hasNewlineBetweenAdjacentTokens(nameToks[lineEnd-1], nameToks[lineEnd]) {
					lineEnd++
				}
				if lineEnd == len(nameToks) && hasNextAfterAll &&
					!hasNewlineBetweenAdjacentTokens(nameToks[len(nameToks)-1], nextAfterAll) &&
					!(nextAfterAll.Kind() == token.KindSymbol && nextAfterAll.Text() == ";") {
					nameToks = nameToks[:i]
					truncated = true
					break
				}
				splitHere := false
				for j := i; j < lineEnd; j++ {
					if nameToks[j].Kind() == token.KindIdent && isTopLevelStarterKeyword(nameToks[j].Text(), atLeast2024) {
						followedByDot := (j+1 < len(nameToks) && nameToks[j+1].Kind() == token.KindSymbol && nameToks[j+1].Text() == ".") ||
							(j+1 == len(nameToks) && hasNextAfterAll && nextAfterAll.Kind() == token.KindSymbol && nextAfterAll.Text() == ".")
						if !followedByDot {
							splitHere = true
							break
						}
					}
				}
				if splitHere {
					nameToks = nameToks[:i]
					truncated = true
					break
				}
			}
			prev = cur
		}
	}

	effEnd := declEnd
	if truncated || !hasSemi {
		if len(nameToks) > 0 {
			effEnd = nameToks[len(nameToks)-1].Span().End
		} else {
			effEnd = toks[0].Span().End
		}
	}
	declSp := span.Span{Start: toks[0].Span().Start, End: effEnd}

	cleanToks := nameToks
	for len(cleanToks) > 0 && cleanToks[len(cleanToks)-1].Kind() == token.KindSymbol && cleanToks[len(cleanToks)-1].Text() == "." {
		cleanToks = cleanToks[:len(cleanToks)-1]
	}
	var b strings.Builder
	var identSpans []span.Span
	validStart := -1
	validEnd := -1
	for _, t := range cleanToks {
		if t.Kind() == token.KindIdent {
			if validStart < 0 {
				validStart = t.Span().Start
			}
			validEnd = t.Span().End
			b.WriteString(t.Text())
			identSpans = append(identSpans, t.Span())
		} else if t.Kind() == token.KindSymbol && t.Text() == "." && validStart >= 0 {
			validEnd = t.Span().End
			b.WriteString(".")
		} else {
			break
		}
	}
	if b.Len() == 0 || validStart < 0 {
		return effectivePackageDecl{declSpan: declSp}, true
	}
	pkgStr := strings.TrimRight(b.String(), ".")
	if len(identSpans) > 0 {
		validEnd = identSpans[len(identSpans)-1].End
	}
	return effectivePackageDecl{
		name:       protoreflect.FullName(pkgStr),
		hasName:    pkgStr != "",
		declSpan:   declSp,
		nameSpan:   span.Span{Start: validStart, End: validEnd},
		identSpans: identSpans,
	}, true
}

func forEachEffectivePackage(tree *syntax.Tree, yield func(effectivePackageDecl)) {
	if tree == nil {
		return
	}
	root := tree.Root()
	mode := tree.Mode()
	atLeast2024 := mode.AtLeastEdition2024()
	walkBodyNodesAndErrorRuns(root, func(ch cst.Node) {
		if ch.Kind() != cst.KindPackageDecl {
			return
		}
		var toks []cst.Token
		for tok := range ch.Tokens() {
			if tok.Kind() == token.KindEOF {
				break
			}
			toks = append(toks, tok)
		}
		_, hasSemi := findLastChildSymbol(ch, ";")
		if info, ok := extractEffectivePackageFromTokens(root, toks, ch.Span().End, hasSemi, atLeast2024); ok {
			yield(info)
		}
	}, func(errToks []cst.Token) {
		if len(errToks) == 0 {
			return
		}
		forEachRecoveredErrorStatements(errToks, errToks[len(errToks)-1].Span().End, cst.KindFile, mode, func(stmt []cst.Token, declEnd int, hasSemi, hasBraceBlock bool) {
			if hasBraceBlock || len(stmt) == 0 || stmt[0].Kind() != token.KindIdent || stmt[0].Text() != "package" {
				return
			}
			if info, ok := extractEffectivePackageFromTokens(root, stmt, declEnd, hasSemi, atLeast2024); ok {
				yield(info)
			}
		})
	})
}

type effectiveImportDecl struct {
	modifier     syntax.ImportModifier
	unquotedPath string
	hasPath      bool
	declSpan     span.Span
	pathSpan     span.Span
}

func forEachEffectiveImport(tree *syntax.Tree, yield func(effectiveImportDecl)) {
	if tree == nil {
		return
	}
	root := tree.Root()
	mode := tree.Mode()
	walkBodyNodesAndErrorRuns(root, func(ch cst.Node) {
		if ch.Kind() != cst.KindImportDecl {
			return
		}
		imp, _ := syntax.CastImportDecl(ch)
		if modTok, hasMod := imp.ModifierToken(); hasMod && !isValidImportModifier(modTok.Text(), mode) && hasNewlineBeforeTokenInNode(ch, modTok) {
			return
		}
		unq, hasUnq := imp.UnquotedPath()
		var pathSp span.Span
		if pn, ok := imp.Path(); ok {
			pathSp = pn.Node().Span()
		}
		yield(effectiveImportDecl{
			modifier:     imp.Modifier(),
			unquotedPath: unq,
			hasPath:      hasUnq,
			declSpan:     ch.Span(),
			pathSpan:     pathSp,
		})
	}, func(errToks []cst.Token) {
		if len(errToks) == 0 {
			return
		}
		forEachRecoveredErrorStatements(errToks, errToks[len(errToks)-1].Span().End, cst.KindFile, mode, func(stmt []cst.Token, declEnd int, _, hasBraceBlock bool) {
			if hasBraceBlock || len(stmt) == 0 || stmt[0].Kind() != token.KindIdent || stmt[0].Text() != "import" {
				return
			}
			mod := syntax.ImportNone
			idx := 1
			if idx < len(stmt) && stmt[idx].Kind() == token.KindIdent && isValidImportModifier(stmt[idx].Text(), mode) {
				switch stmt[idx].Text() {
				case "public":
					mod = syntax.ImportPublic
				case "weak":
					mod = syntax.ImportWeak
				case "option":
					mod = syntax.ImportOption
				}
				idx++
			}
			var buf []byte
			hasPath := false
			var pathSp span.Span
			if idx < len(stmt) {
				allStr := true
				for k := idx; k < len(stmt); k++ {
					if stmt[k].Kind() != token.KindString {
						allStr = false
						break
					}
					buf = token.AppendUnescapedString(buf, []byte(stmt[k].Text()))
				}
				if allStr {
					hasPath = true
					pathSp = span.Span{Start: stmt[idx].Span().Start, End: stmt[len(stmt)-1].Span().End}
				}
			}
			yield(effectiveImportDecl{
				modifier:     mod,
				unquotedPath: string(buf),
				hasPath:      hasPath,
				declSpan:     span.Span{Start: stmt[0].Span().Start, End: declEnd},
				pathSpan:     pathSp,
			})
		})
	})
}

func isNonFieldBlockStart(n cst.Node) bool {
	var toks []cst.Token
	for tok := range n.Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		toks = append(toks, tok)
	}
	return isNonFieldBlockStartTokens(toks)
}

func isNonFieldBlockStartTokens(toks []cst.Token) bool {
	for _, tok := range toks {
		if tok.Kind() != token.KindIdent {
			return false
		}
		switch tok.Text() {
		case "export", "local", "optional", "repeated", "required":
			continue
		case "message", "enum", "service", "extend", "rpc", "oneof":
			return true
		default:
			return false
		}
	}
	return false
}

func tokensHaveUnclosedDelimiter(toks []cst.Token) bool {
	openBraces := 0
	openBrackets := 0
	for _, tok := range toks {
		if tok.Kind() != token.KindSymbol {
			continue
		}
		switch tok.Text() {
		case "{":
			openBraces++
		case "}":
			if openBraces > 0 {
				openBraces--
			}
		case "[":
			openBrackets++
		case "]":
			if openBrackets > 0 {
				openBrackets--
			}
		}
	}
	return openBraces > 0 || openBrackets > 0
}

func forEachRecoveredErrorStatements(
	bodyToks []cst.Token,
	boundEnd int,
	blockKind cst.NodeKind,
	mode syntax.SyntaxMode,
	yield func(stmt []cst.Token, declEnd int, hasSemi, hasBraceBlock bool),
) {
	if len(bodyToks) == 0 {
		return
	}
	var stmt []cst.Token
	var pendingBlockHdr []cst.Token
	braceDepth := 0
	brackDepth := 0
	flushPlain := func(declEnd int, hasSemi bool) {
		if len(stmt) > 0 {
			yield(stmt, declEnd, hasSemi, false)
		}
		stmt = stmt[:0]
	}

	for idx := 0; idx < len(bodyToks); idx++ {
		tok := bodyToks[idx]
		sp := tok.Span()
		if braceDepth == 0 && brackDepth == 0 && len(stmt) > 0 &&
			idx > 0 && hasNewlineBetweenAdjacentTokens(bodyToks[idx-1], tok) {
			lineToks, la := collectLineTokensFromSlice(bodyToks[idx:])
			if !canContinueSingleStatementAcrossNewline(blockKind, mode, stmt, lineToks, la) {
				flushPlain(stmt[len(stmt)-1].Span().End, false)
			}
		}
		if tok.Kind() == token.KindSymbol {
			switch tok.Text() {
			case "[":
				if braceDepth == 0 {
					brackDepth++
				}
			case "]":
				if braceDepth == 0 && brackDepth > 0 {
					brackDepth--
				}
			case "{":
				if brackDepth == 0 {
					if braceDepth == 0 {
						if len(stmt) > 0 {
							pendingBlockHdr = slices.Clone(stmt)
							stmt = stmt[:0]
						} else {
							pendingBlockHdr = []cst.Token{tok}
						}
					}
					braceDepth++
					continue
				}
			case "}":
				if brackDepth == 0 && braceDepth > 0 {
					braceDepth--
					if braceDepth == 0 && len(pendingBlockHdr) > 0 {
						endOff := sp.End
						hasSemi := false
						if idx+1 < len(bodyToks) && bodyToks[idx+1].Kind() == token.KindSymbol && bodyToks[idx+1].Text() == ";" {
							idx++
							endOff = bodyToks[idx].Span().End
							hasSemi = true
						}
						yield(pendingBlockHdr, endOff, hasSemi, true)
						pendingBlockHdr = nil
					}
					continue
				}
			case ";":
				if braceDepth == 0 && brackDepth == 0 {
					flushPlain(sp.End, true)
					continue
				}
			}
		}
		if braceDepth == 0 {
			stmt = append(stmt, tok)
		}
	}
	if braceDepth > 0 && len(pendingBlockHdr) > 0 {
		endOff := max(boundEnd, bodyToks[len(bodyToks)-1].Span().End)
		yield(pendingBlockHdr, endOff, false, true)
	}
	if len(stmt) > 0 {
		endOff := stmt[len(stmt)-1].Span().End
		if brackDepth > 0 {
			endOff = max(endOff, boundEnd)
		}
		flushPlain(endOff, false)
	}
}

func errNodeHasBlockBraceHeader(errNode cst.Node) bool {
	for tok := range errNode.Tokens() {
		if tok.Kind() == token.KindEOF {
			return false
		}
		if tok.Kind() == token.KindSymbol {
			if tok.Text() == "." {
				continue
			}
			return tok.Text() == "{"
		}
		if tok.Kind() != token.KindIdent {
			return false
		}
	}
	return false
}

func isBrokenHeaderSyntaxOrEditionNode(n cst.Node) ([]cst.Token, bool) {
	if n.IsZero() || (n.Kind() != cst.KindSyntaxDecl && n.Kind() != cst.KindEditionDecl) {
		return nil, false
	}
	var toks []cst.Token
	for tok := range n.Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		toks = append(toks, tok)
	}
	if len(toks) >= 3 &&
		toks[1].Kind() == token.KindSymbol && toks[1].Text() == "=" &&
		toks[2].Kind() == token.KindString {
		return nil, false
	}
	if len(toks) == 0 {
		return nil, false
	}
	return toks, true
}

func effectiveSyntaxOrEditionSpan(tree *syntax.Tree) (span.Span, bool) {
	if tree == nil {
		return span.Span{}, false
	}
	mode := tree.Mode()
	for ch := range tree.Root().ChildNodes() {
		if ch.Kind() != cst.KindSyntaxDecl && ch.Kind() != cst.KindEditionDecl {
			continue
		}
		toks, isBroken := isBrokenHeaderSyntaxOrEditionNode(ch)
		if !isBroken {
			return ch.Span(), true
		}
		var hdrSpan span.Span
		found := false
		forEachRecoveredErrorStatements(toks, toks[len(toks)-1].Span().End, cst.KindFile, mode, func(stmt []cst.Token, declEnd int, _, _ bool) {
			if !found && len(stmt) > 0 && stmt[0].Kind() == token.KindIdent &&
				(stmt[0].Text() == "syntax" || stmt[0].Text() == "edition") {
				hdrSpan = span.Span{Start: stmt[0].Span().Start, End: declEnd}
				found = true
			}
		})
		if found {
			return hdrSpan, true
		}
		return ch.Span(), true
	}
	return span.Span{}, false
}

// walkBodyNodesAndErrorRuns iterates parent's children, coalescing any
// unterminated statement node immediately followed by `cst.KindError` (plus any
// trailing `cst.KindError` continuations with unclosed delimiters) or any
// literal-less `finishRecoveredDecl` `syntax`/`edition` node into a single
// recovered token run so cross-newline stolen tokens are split back cleanly.
func walkBodyNodesAndErrorRuns(
	parent cst.Node,
	onNode func(ch cst.Node),
	onErrorRun func(errToks []cst.Token),
) {
	children := slices.Collect(parent.ChildNodes())
	appendNodeToks := func(dst []cst.Token, n cst.Node) []cst.Token {
		for tok := range n.Tokens() {
			if tok.Kind() == token.KindEOF {
				break
			}
			dst = append(dst, tok)
		}
		return dst
	}
	for i := 0; i < len(children); i++ {
		ch := children[i]
		if ch.Kind() == cst.KindError {
			var errToks []cst.Token
			errToks = appendNodeToks(errToks, ch)
			for i+1 < len(children) && children[i+1].Kind() == cst.KindError && tokensHaveUnclosedDelimiter(errToks) {
				i++
				errToks = appendNodeToks(errToks, children[i])
			}
			onErrorRun(errToks)
			continue
		}
		if i+1 < len(children) && children[i+1].Kind() == cst.KindError {
			if prevToks, okPrev := isUnterminatedPreErrorNode(ch); okPrev {
				errToks := slices.Clone(prevToks)
				for i+1 < len(children) && children[i+1].Kind() == cst.KindError {
					i++
					errToks = appendNodeToks(errToks, children[i])
					if !tokensHaveUnclosedDelimiter(errToks) {
						break
					}
				}
				onErrorRun(errToks)
				continue
			}
		}
		if brokenHdrToks, okBroken := isBrokenHeaderSyntaxOrEditionNode(ch); okBroken {
			errToks := slices.Clone(brokenHdrToks)
			for i+1 < len(children) && children[i+1].Kind() == cst.KindError && tokensHaveUnclosedDelimiter(errToks) {
				i++
				errToks = appendNodeToks(errToks, children[i])
			}
			onErrorRun(errToks)
			continue
		}
		onNode(ch)
	}
}

func offsetIsNonFieldInErrorTokens(
	toks []cst.Token,
	boundEnd int,
	offset int,
	allowsVisibility bool,
	isOneofParent bool,
	mode syntax.SyntaxMode,
) bool {
	if offsetInBracketOrBraceTokens(toks, boundEnd, offset) {
		return true
	}
	type recStmt struct {
		stmt          []cst.Token
		declEnd       int
		hasSemi       bool
		hasBraceBlock bool
	}
	parentKind := cst.KindMessageDecl
	if isOneofParent {
		parentKind = cst.KindOneofDecl
	}
	var stmts []recStmt
	forEachRecoveredErrorStatements(toks, boundEnd, parentKind, mode, func(stmt []cst.Token, declEnd int, hasSemi, hasBraceBlock bool) {
		if len(stmt) > 0 {
			stmts = append(stmts, recStmt{
				stmt:          slices.Clone(stmt),
				declEnd:       declEnd,
				hasSemi:       hasSemi,
				hasBraceBlock: hasBraceBlock,
			})
		}
	})
	for idx, rs := range stmts {
		stmt := rs.stmt
		isNonField := false
		isUnbracedBlockHdr := false
		firstHasDot := len(stmt) >= 2 && stmt[1].Kind() == token.KindSymbol && stmt[1].Text() == "."
		if rs.hasBraceBlock && isNonFieldBlockStartTokens(stmt) {
			isNonField = true
		} else if stmt[0].Kind() == token.KindIdent {
			kw := stmt[0].Text()
			if kw == "oneof" && !isOneofParent {
				isNonField = len(stmt) > 1 || rs.hasBraceBlock || offset > stmt[0].Span().End
				isUnbracedBlockHdr = isNonField && !rs.hasSemi && !rs.hasBraceBlock
			} else if isBlockInterceptedNonFieldKeyword(parentKind, allowsVisibility, kw) {
				isNonField = true
				switch kw {
				case "message", "enum", "extend", "export", "local":
					isUnbracedBlockHdr = !rs.hasSemi && !rs.hasBraceBlock
				}
			} else if isMisplacedDeclKeyword(kw) && !firstHasDot {
				isNonField = true
				switch kw {
				case "message", "enum", "service", "extend", "rpc", "oneof":
					isUnbracedBlockHdr = !rs.hasSemi && !rs.hasBraceBlock
				}
			}
		}
		if !isNonField {
			continue
		}
		startOff := stmt[0].Span().Start
		endOff := rs.declEnd
		if isUnbracedBlockHdr {
			if idx+1 < len(stmts) {
				if startOff <= offset && offset < stmts[idx+1].stmt[0].Span().Start {
					return true
				}
				continue
			}
			endOff = max(endOff, boundEnd)
		}
		if rs.hasSemi {
			if startOff <= offset && offset < endOff {
				return true
			}
		} else if startOff <= offset && offset <= endOff {
			return true
		}
	}
	return false
}

func nodeHasUnclosedDelimiter(n cst.Node) bool {
	openBraces := 0
	openBrackets := 0
	for tok := range n.Tokens() {
		if tok.Kind() != token.KindSymbol {
			continue
		}
		switch tok.Text() {
		case "{":
			openBraces++
		case "}":
			if openBraces > 0 {
				openBraces--
			}
		case "[":
			openBrackets++
		case "]":
			if openBrackets > 0 {
				openBrackets--
			}
		}
	}
	return openBraces > 0 || openBrackets > 0
}
