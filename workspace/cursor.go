package workspace

import (
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/reflect/protoreflect"
)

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
					nextScope = descriptor.JoinFullName(curScope, name)
					out.lexicalScope = nextScope
				case cst.KindGroupDecl:
					gd, _ := syntax.CastGroupDecl(ch)
					var name string
					if nm, ok := gd.NameToken(); ok {
						name = nm.Text()
					}
					out.parentMessageScope = curScope
					nextScope = descriptor.JoinFullName(curScope, name)
					out.lexicalScope = nextScope
				case cst.KindServiceDecl:
					sd, _ := syntax.CastServiceDecl(ch)
					var name string
					if nm, ok := sd.NameToken(); ok {
						name = nm.Text()
					}
					out.serviceScope = descriptor.JoinFullName(pkg, name)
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
		return pkg, descriptor.ScopeAnchor(pkg, "")
	case "google.protobuf.MessageOptions", "google.protobuf.ExtensionRangeOptions":
		return cont.parentMessageScope, descriptor.ScopeAnchor(cont.parentMessageScope, "")
	case "google.protobuf.MethodOptions":
		if cont.hasServiceScope {
			return cont.serviceScope, descriptor.ScopeAnchor(cont.serviceScope, "")
		}
		return pkg, descriptor.ScopeAnchor(pkg, "")
	default:
		return cont.lexicalScope, descriptor.ScopeAnchor(cont.lexicalScope, "")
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

func isMapKeyScalarOrPrefix(txt string) bool {
	if txt == "" {
		return false
	}
	for _, k := range syntax.MapKeyScalarTypeNames() {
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
	return isNonFieldStarterKeyword(txt, atLeast2024) || isFieldLabelKeyword(txt) || txt == "map" || syntax.IsScalarTypeName(txt)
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

func isAnyImportModifier(txt string) bool {
	return txt == "public" || txt == "weak" || txt == "option"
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
		return firstTxt == "import" && len(prevStmt) == 2 &&
			(isValidImportModifier(last.Text(), mode) ||
				(!hasNewlineBetweenAdjacentTokens(prevStmt[0], prevStmt[1]) && isAnyImportModifier(last.Text())))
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
			if toks[i].Kind() == token.KindIdent &&
				(isValidImportModifier(toks[i].Text(), mode) || (i < splitIdx && isAnyImportModifier(toks[i].Text()))) {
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
		if !syntax.IsMapKeyScalarTypeName(toks[2].Text()) {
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
		if toks[i].Kind() == token.KindIdent && syntax.IsScalarTypeName(toks[i].Text()) {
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
			if toks[i].Kind() == token.KindSymbol && toks[i].Text() == "-" {
				i++
				if i >= len(toks) {
					return termSym == "" && !hadCompact
				}
			}
			if toks[i].Kind() != token.KindInt {
				return false
			}
			return i+1 == len(toks)
		}

		if termSym == "{" {
			return false
		}
		if toks[i].Kind() == token.KindIdent && (syntax.IsScalarTypeName(toks[i].Text()) || toks[i].Text() == "map") {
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
		return !hadCompact && (termSym == "" || termSym == ";")
	}
	if toks[i].Kind() == token.KindSymbol && toks[i].Text() == "-" {
		i++
		if i >= len(toks) {
			return !hadCompact && (termSym == "" || termSym == ";")
		}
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

type fieldSlotResolver struct {
	ctx         cursorContext
	offset      int
	mode        syntax.SyntaxMode
	atLeast2024 bool
	best        cst.Node
}

// resolveFieldSlotMessage returns the innermost enclosing KindMessageDecl or
// KindGroupDecl when ctx sits in a legal field or bare `oneof|` prefix slot of
// that message/group body, and a zero cst.Node otherwise.
func resolveFieldSlotMessage(ctx cursorContext) cst.Node {
	if ctx.tree == nil || ctx.layout.structTree == nil || ctx.inComment {
		return cst.Node{}
	}
	mode := ctx.tree.Mode()
	r := fieldSlotResolver{
		ctx:         ctx,
		offset:      ctx.offset,
		mode:        mode,
		atLeast2024: mode.AtLeastEdition2024(),
	}
	root := ctx.layout.structTree.Root()
	r.walk(root, root.FullSpan().End)
	if r.best.IsZero() || r.isBlockedByBlankedSpan() || r.isBlockedByStatementKeyword() {
		return cst.Node{}
	}
	return r.best
}

func (r *fieldSlotResolver) parentAllowsVisibility(parent cst.Node) bool {
	return r.atLeast2024 && (parent.Kind() == cst.KindMessageDecl || parent.Kind() == cst.KindGroupDecl)
}

func (r *fieldSlotResolver) checkUnterminatedNode(parent, ch cst.Node, cLimit int) (handled, isNonField bool) {
	prevToks, okPrev := isUnterminatedPreErrorNode(ch)
	if !okPrev {
		return false, false
	}
	return true, offsetIsNonFieldInErrorTokens(
		prevToks,
		max(ch.FullSpan().End, cLimit),
		r.offset,
		r.parentAllowsVisibility(parent),
		parent.Kind() == cst.KindOneofDecl,
		r.mode,
	)
}

func (r *fieldSlotResolver) hasCompactOptionsContainingOffset(n cst.Node, cLimit int) bool {
	for sub := range n.ChildNodes() {
		if sub.Kind() != cst.KindCompactOptions {
			continue
		}
		subEnd := sub.Span().End
		if nodeHasUnclosedDelimiter(sub) {
			subEnd = max(sub.FullSpan().End, cLimit)
		}
		if sub.Span().Start <= r.offset && r.offset <= subEnd {
			return true
		}
	}
	return false
}

// checkTwoNodeIllegalBlock detects illegal two-node error-recovered blocks
// (such as `service Svc { ... }` or `export service\n Svc { ... }` inside a
// message body) with zero trivia cracks.
func (r *fieldSlotResolver) checkTwoNodeIllegalBlock(children []cst.Node, idx, childBound int) (handled, reject bool) {
	if idx+1 >= len(children) || children[idx+1].Kind() != cst.KindError || !isNonFieldBlockStart(children[idx]) {
		return false, false
	}
	errNode := children[idx+1]
	if !errNodeHasBlockBraceHeader(errNode) {
		return false, false
	}
	nextLimit := childBound
	if idx+2 < len(children) {
		nextLimit = children[idx+2].FullSpan().Start
	}
	errCloseEnd := max(errNode.FullSpan().End, nextLimit)
	if errRB, hasErrRB := findLastChildSymbol(errNode, "}"); hasErrRB && !nodeHasUnclosedDelimiter(errNode) {
		errCloseEnd = errRB.Span().End
	}
	if children[idx].Span().Start <= r.offset && r.offset <= errCloseEnd {
		return true, true
	}
	return true, false
}

// checkCoalescedPreErrorRun coalesces an unterminated statement node immediately
// preceding a `cst.KindError` sibling (such as `repeated string\n reserved 2 to 4;`
// where the parser consumed `reserved` as the field name into `children[idx]`
// and left `2 to 4;` in `children[idx+1]`).
func (r *fieldSlotResolver) checkCoalescedPreErrorRun(
	parent cst.Node,
	children []cst.Node,
	idx, childBound int,
) (newIdx int, handled, reject bool) {
	if idx+1 >= len(children) || children[idx+1].Kind() != cst.KindError {
		return idx, false, false
	}
	ch := children[idx]
	prevToks, okPrev := isUnterminatedPreErrorNode(ch)
	if !okPrev {
		return idx, false, false
	}
	errToks := slices.Clone(prevToks)
	errFullEnd := ch.FullSpan().End
	cLimit := childBound
	for idx+1 < len(children) && children[idx+1].Kind() == cst.KindError {
		idx++
		for tok := range children[idx].Tokens() {
			if tok.Kind() == token.KindEOF {
				break
			}
			errToks = append(errToks, tok)
		}
		errFullEnd = children[idx].FullSpan().End
		cLimit = childBound
		if idx+1 < len(children) {
			cLimit = children[idx+1].FullSpan().Start
		}
		if !tokensHaveUnclosedDelimiter(errToks) {
			break
		}
	}
	nonField := offsetIsNonFieldInErrorTokens(
		errToks,
		max(errFullEnd, cLimit),
		r.offset,
		r.parentAllowsVisibility(parent),
		parent.Kind() == cst.KindOneofDecl,
		r.mode,
	)
	return idx, true, nonField
}

func (r *fieldSlotResolver) visitMessageOrGroup(parent, ch cst.Node, cLimit int) (stop bool) {
	if ch.Kind() == cst.KindGroupDecl && r.hasCompactOptionsContainingOffset(ch, cLimit) {
		r.best = cst.Node{}
		return true
	}
	lb, hasLB := findChildSymbol(ch, "{")
	if !hasLB {
		if ch.Kind() == cst.KindMessageDecl {
			if handled, nonField := r.checkUnterminatedNode(parent, ch, cLimit); handled {
				if nonField {
					r.best = cst.Node{}
					return true
				}
				return false
			}
			end := max(ch.FullSpan().End, cLimit)
			if ch.Span().Start <= r.offset && r.offset <= end {
				r.best = cst.Node{}
				return true
			}
		}
		return false
	}
	bodyStart := lb.Span().End
	if ch.Span().Start <= r.offset && r.offset < bodyStart {
		if ch.Kind() == cst.KindMessageDecl {
			r.best = cst.Node{}
		}
		return true
	}
	bodyEnd := max(ch.FullSpan().End, cLimit)
	if rb, hasRB := findLastChildSymbol(ch, "}"); hasRB {
		bodyEnd = rb.Span().Start
	}
	if bodyStart <= r.offset && r.offset <= bodyEnd {
		r.best = ch
		r.walk(ch, bodyEnd)
		return true
	}
	return false
}

func (r *fieldSlotResolver) visitOneofOrExtend(parent, ch cst.Node, cLimit int, clearBestOnBody bool) (stop bool) {
	lb, hasLB := findChildSymbol(ch, "{")
	if !hasLB {
		if handled, nonField := r.checkUnterminatedNode(parent, ch, cLimit); handled {
			if nonField {
				r.best = cst.Node{}
				return true
			}
			return false
		}
		end := max(ch.FullSpan().End, cLimit)
		if ch.Span().Start <= r.offset && r.offset <= end {
			r.best = cst.Node{}
			return true
		}
		return false
	}
	bodyStart := lb.Span().End
	if ch.Span().Start <= r.offset && r.offset < bodyStart {
		r.best = cst.Node{}
		return true
	}
	bodyEnd := max(ch.FullSpan().End, cLimit)
	if rb, hasRB := findLastChildSymbol(ch, "}"); hasRB {
		bodyEnd = rb.Span().Start
	}
	if bodyStart <= r.offset && r.offset <= bodyEnd {
		if clearBestOnBody {
			r.best = cst.Node{}
		}
		r.walk(ch, bodyEnd)
		return true
	}
	return false
}

func (r *fieldSlotResolver) visitErrorRun(parent cst.Node, children []cst.Node, idx, childBound, cLimit int) (newIdx int, reject bool) {
	var errToks []cst.Token
	appendErrToks := func(n cst.Node) {
		for tok := range n.Tokens() {
			if tok.Kind() == token.KindEOF {
				break
			}
			errToks = append(errToks, tok)
		}
	}
	appendErrToks(children[idx])
	errFullEnd := children[idx].FullSpan().End
	for idx+1 < len(children) && children[idx+1].Kind() == cst.KindError && tokensHaveUnclosedDelimiter(errToks) {
		idx++
		appendErrToks(children[idx])
		errFullEnd = children[idx].FullSpan().End
		cLimit = childBound
		if idx+1 < len(children) {
			cLimit = children[idx+1].FullSpan().Start
		}
	}
	nonField := offsetIsNonFieldInErrorTokens(
		errToks,
		max(errFullEnd, cLimit),
		r.offset,
		r.parentAllowsVisibility(parent),
		parent.Kind() == cst.KindOneofDecl,
		r.mode,
	)
	return idx, nonField
}

func (r *fieldSlotResolver) walk(parent cst.Node, childBound int) {
	children := slices.Collect(parent.ChildNodes())
	for i := 0; i < len(children); i++ {
		ch := children[i]
		cLimit := childBound
		if i+1 < len(children) {
			cLimit = children[i+1].FullSpan().Start
		}

		if handled, reject := r.checkTwoNodeIllegalBlock(children, i, childBound); handled {
			if reject {
				r.best = cst.Node{}
				return
			}
			i++
			continue
		}

		if nextIdx, handled, reject := r.checkCoalescedPreErrorRun(parent, children, i, childBound); handled {
			if reject {
				r.best = cst.Node{}
				return
			}
			i = nextIdx
			continue
		}

		switch ch.Kind() {
		case cst.KindMessageDecl, cst.KindGroupDecl:
			if r.visitMessageOrGroup(parent, ch, cLimit) {
				return
			}

		case cst.KindOneofDecl:
			if r.visitOneofOrExtend(parent, ch, cLimit, false) {
				return
			}

		case cst.KindExtendDecl:
			if r.visitOneofOrExtend(parent, ch, cLimit, true) {
				return
			}

		case cst.KindEnumDecl, cst.KindServiceDecl, cst.KindMethodDecl:
			_, hasLB := findChildSymbol(ch, "{")
			_, hasSemi := findLastChildSymbol(ch, ";")
			if !hasLB && !hasSemi {
				if handled, nonField := r.checkUnterminatedNode(parent, ch, cLimit); handled {
					if nonField {
						r.best = cst.Node{}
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
			if ch.Span().Start <= r.offset && r.offset <= end {
				r.best = cst.Node{}
				return
			}

		case cst.KindOptionDecl, cst.KindReservedDecl, cst.KindExtensionsDecl:
			semi, hasSemi := findLastChildSymbol(ch, ";")
			if hasSemi && !nodeHasUnclosedDelimiter(ch) {
				if ch.Span().Start <= r.offset && r.offset < semi.Span().End {
					r.best = cst.Node{}
					return
				}
				continue
			}
			if handled, nonField := r.checkUnterminatedNode(parent, ch, cLimit); handled {
				if nonField {
					r.best = cst.Node{}
					return
				}
				continue
			}
			end := ch.Span().End
			if nodeHasUnclosedDelimiter(ch) {
				end = max(ch.FullSpan().End, cLimit)
			}
			if ch.Span().Start <= r.offset && r.offset <= end {
				r.best = cst.Node{}
				return
			}

		case cst.KindCompactOptions, cst.KindMessageLiteral:
			end := ch.Span().End
			if nodeHasUnclosedDelimiter(ch) {
				end = max(ch.FullSpan().End, cLimit)
			}
			if ch.Span().Start <= r.offset && r.offset <= end {
				r.best = cst.Node{}
				return
			}

		case cst.KindFieldDecl:
			if handled, nonField := r.checkUnterminatedNode(parent, ch, cLimit); handled {
				if nonField {
					r.best = cst.Node{}
					return
				}
				continue
			}
			if r.hasCompactOptionsContainingOffset(ch, cLimit) {
				r.best = cst.Node{}
				return
			}

		case cst.KindError:
			nextIdx, reject := r.visitErrorRun(parent, children, i, childBound, cLimit)
			i = nextIdx
			if reject {
				r.best = cst.Node{}
				return
			}
		}
	}
}

func (r *fieldSlotResolver) isBlockedByBlankedSpan() bool {
	bestStart := r.best.Span().Start
	for _, b := range r.ctx.layout.blanked {
		if b.msgOwnerStart == bestStart && r.offset >= b.span.Start && r.offset < b.span.End {
			bAllowsVis := r.atLeast2024 && (b.parentKind == cst.KindMessageDecl || b.parentKind == cst.KindGroupDecl)
			if offsetIsNonFieldInErrorTokens(
				b.preHeaderToks,
				b.span.End,
				r.offset,
				bAllowsVis,
				b.parentKind == cst.KindOneofDecl,
				r.mode,
			) {
				return true
			}
		}
	}
	return false
}

func (r *fieldSlotResolver) isBlockedByStatementKeyword() bool {
	if len(r.ctx.stmtToks) == 0 || r.ctx.stmtToks[0].Kind() != token.KindIdent {
		return false
	}
	kw := r.ctx.stmtToks[0].Text()
	if kw == "oneof" && (r.ctx.blockKind == cst.KindMessageDecl || r.ctx.blockKind == cst.KindGroupDecl) {
		return len(r.ctx.stmtToks) > 1 || r.offset > r.ctx.stmtToks[0].Span().End
	}
	if isBlockInterceptedNonFieldKeyword(r.ctx.blockKind, r.ctx.allowsVisibility, kw) {
		return true
	}
	return isMisplacedDeclKeyword(kw) && !stmtFirstIdentFollowedByDot(r.ctx.tree, r.ctx.stmtToks)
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
