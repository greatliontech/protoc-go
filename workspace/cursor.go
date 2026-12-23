package workspace

import (
	"slices"
	"strings"
	"sync"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// cursorContainment captures the structural declaration block, lexical symbol
// scopes, and innermost enclosing field-slot message or group declaration at a
// byte offset in a parsed .proto CST.
type cursorContainment struct {
	pkg                protoreflect.FullName
	blockKind          cst.NodeKind
	blockNode          cst.Node
	fieldSlotMsg       cst.Node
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
	stmtToks      []cst.Token
	completedToks []cst.Token
	activeTok     cst.Token
	hasActiveTok  bool
}

func resolveCursorContainment(tree *syntax.Tree, offset int) cursorContainment {
	return resolveCursorContainmentWithPkg(tree, filePackage(tree), offset)
}

func resolveCursorContainmentWithPkg(tree *syntax.Tree, pkg protoreflect.FullName, offset int) cursorContainment {
	var childBuf [32]cst.Node
	var brackBuf [33]childBrackState
	cont, _, _, _ := descendCursorBlock(tree, pkg, offset, childBuf[:0], brackBuf[:0])
	return cont
}

func descendCursorBlock(
	tree *syntax.Tree,
	pkg protoreflect.FullName,
	offset int,
	childScratch []cst.Node,
	brackScratch []childBrackState,
) (cursorContainment, int, []cst.Node, []childBrackState) {
	out := cursorContainment{
		pkg:                pkg,
		blockKind:          cst.KindFile,
		lexicalScope:       pkg,
		parentMessageScope: pkg,
	}
	if tree == nil {
		return out, 0, nil, nil
	}
	root := tree.Root()
	out.blockNode = root
	atLeast2024 := tree.Mode().AtLeastEdition2024()
	li := tree.LineIndex()
	offset = min(max(0, offset), root.FullSpan().End)

	parent := root
	curScope := pkg
	bodyStart := 0
	limitEnd := root.FullSpan().End
	var children []cst.Node
	var inBrack []childBrackState

descend:
	for {
		parentAllowsVis := atLeast2024 && (parent.Kind() == cst.KindMessageDecl || parent.Kind() == cst.KindGroupDecl)
		children = childScratch[:0]
		for ch := range parent.ChildNodes() {
			if ch.Span().Start >= bodyStart {
				children = append(children, ch)
			}
		}
		inBrack = append(brackScratch[:0], childBrackState{})

		for i := 0; i < len(children); i++ {
			ch := children[i]
			fs := ch.FullSpan()
			if offset < fs.Start {
				break
			}
			var prevCh, nextCh cst.Node
			if i > 0 {
				prevCh = children[i-1]
			}
			if i+1 < len(children) {
				nextCh = children[i+1]
			}
			cLimit := interChildBoundEnd(li, ch.Span().End, fs.End, nextCh, limitEnd)
			var nextAfterCh cst.Node
			if i+2 < len(children) {
				nextAfterCh = children[i+2]
			}

			inState := inBrack[i]
			inBrack = append(inBrack, advanceChildBrackState(prevCh, ch, nextCh, inState))

			if isBrackCommaOptionIdentChild(prevCh, ch, inState.compactDepth) {
				if offset <= cLimit {
					out.fieldSlotMsg = cst.Node{}
					break descend
				}
				continue
			}

			if handled, enterErr, reject := checkTwoNodeIllegalBlock(root, li, children, i, limitEnd, parentAllowsVis, offset); handled {
				inBrack = append(inBrack, advanceChildBrackState(ch, children[i+1], nextAfterCh, inBrack[i+1]))
				if enterErr {
					out.blockKind = cst.KindError
					out.blockNode = children[i+1]
					out.fieldSlotMsg = cst.Node{}
					break descend
				}
				if reject {
					out.fieldSlotMsg = cst.Node{}
					break descend
				}
				i++
				continue
			}

			nextDeclStart := -1
			if !nextCh.IsZero() && nextCh.Kind() != cst.KindError &&
				!isBrackCommaOptionIdentChild(ch, nextCh, inBrack[i+1].compactDepth) {
				nextDeclStart = nextCh.Span().Start
			}

			switch ch.Kind() {
			case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindOneofDecl,
				cst.KindExtendDecl, cst.KindEnumDecl, cst.KindServiceDecl, cst.KindMethodDecl:
				if ch.Kind() == cst.KindGroupDecl && hasCompactOptionsContainingOffset(ch, cLimit, nextDeclStart, offset) {
					out.fieldSlotMsg = cst.Node{}
					break descend
				}
				lb, hasLB := findChildSymbol(ch, "{")
				if !hasLB {
					if ch.Kind() == cst.KindGroupDecl {
						continue
					}
					if ch.Kind() == cst.KindOneofDecl &&
						(parent.Kind() == cst.KindMessageDecl || parent.Kind() == cst.KindGroupDecl) {
						if only, ok := nodeSingleToken(ch); ok && only.Kind() == token.KindIdent &&
							only.Text() == "oneof" && offset <= only.Span().End {
							continue
						}
					}
					if ch.Span().Start <= offset && offset <= cLimit {
						out.fieldSlotMsg = cst.Node{}
						break descend
					}
					continue
				}
				chBodyStart := lb.Span().End
				if ch.Span().Start <= offset && offset < chBodyStart {
					if ch.Kind() != cst.KindGroupDecl {
						out.fieldSlotMsg = cst.Node{}
					}
					break descend
				}
				rb, hasRB := findLastChildSymbol(ch, "}")
				chBodyEnd := cLimit
				if hasRB {
					chBodyEnd = rb.Span().Start
				}
				if chBodyStart <= offset && offset <= chBodyEnd {
					out.blockKind = ch.Kind()
					out.blockNode = ch
					switch ch.Kind() {
					case cst.KindMessageDecl, cst.KindGroupDecl:
						nm, _ := blockDeclNameToken(ch)
						nextScope := descriptor.JoinFullName(curScope, nm.Text())
						out.parentMessageScope = curScope
						out.lexicalScope = nextScope
						out.fieldSlotMsg = ch
						curScope = nextScope
					case cst.KindOneofDecl:
					case cst.KindServiceDecl:
						nm, _ := blockDeclNameToken(ch)
						out.serviceScope = descriptor.JoinFullName(pkg, nm.Text())
						out.hasServiceScope = true
						out.fieldSlotMsg = cst.Node{}
					default:
						out.fieldSlotMsg = cst.Node{}
					}
					parent = ch
					bodyStart = chBodyStart
					limitEnd = chBodyEnd
					continue descend
				}
				if hasRB && offset <= rb.Span().End &&
					(ch.Kind() == cst.KindEnumDecl || ch.Kind() == cst.KindExtendDecl) {
					out.fieldSlotMsg = cst.Node{}
					break descend
				}

			case cst.KindOptionDecl, cst.KindReservedDecl, cst.KindExtensionsDecl:
				if semi, hasSemi := findLastChildSymbol(ch, ";"); hasSemi && !nodeHasUnclosedDelimiter(ch) {
					if ch.Span().Start <= offset && offset < semi.Span().End {
						out.fieldSlotMsg = cst.Node{}
						break descend
					}
					continue
				}
				end := ch.Span().End
				if nodeHasUnclosedDelimiter(ch) {
					end = cLimit
				}
				if !(nextDeclStart >= 0 && offset >= nextDeclStart) && ch.Span().Start <= offset && offset <= end {
					out.fieldSlotMsg = cst.Node{}
					break descend
				}

			case cst.KindCompactOptions, cst.KindMessageLiteral:
				end := ch.Span().End
				if nodeHasUnclosedDelimiter(ch) {
					end = cLimit
				}
				if !(nextDeclStart >= 0 && offset >= nextDeclStart) && ch.Span().Start <= offset && offset <= end {
					out.fieldSlotMsg = cst.Node{}
					break descend
				}

			case cst.KindFieldDecl:
				if hasCompactOptionsContainingOffset(ch, cLimit, nextDeclStart, offset) {
					out.fieldSlotMsg = cst.Node{}
					break descend
				}
				if firstTok, ok := ch.FirstToken(); ok && firstTok.Kind() == token.KindIdent &&
					isMisplacedDeclKeyword(firstTok.Text()) {
					next, nOK := nextTokenAfter(root, firstTok)
					hasDot := nOK && next.Span().End <= ch.Span().End && next.Kind() == token.KindSymbol && next.Text() == "."
					if !hasDot && ch.Span().Start <= offset && offset <= ch.Span().End {
						out.fieldSlotMsg = cst.Node{}
						break descend
					}
				}

			case cst.KindEmptyDecl:
				if inState.hasOpen() && fs.Start <= offset && offset < ch.Span().End {
					out.fieldSlotMsg = cst.Node{}
					break descend
				}

			case cst.KindError:
				lb, chBodyEnd, errEnd, hasLB := errBraceBounds(ch, cLimit)
				if hasLB && lb.Span().End <= offset && offset <= chBodyEnd {
					out.blockKind = cst.KindError
					out.blockNode = ch
					out.fieldSlotMsg = cst.Node{}
					break descend
				}
				if errorChildBlocksFieldSlot(root, li, parent, prevCh, ch, hasLB, cLimit, errEnd, nextDeclStart, inState, atLeast2024, offset) {
					out.fieldSlotMsg = cst.Node{}
					break descend
				}
			}
		}
		break
	}

	out.allowsVisibility = atLeast2024 &&
		(out.blockKind == cst.KindFile || out.blockKind == cst.KindMessageDecl || out.blockKind == cst.KindGroupDecl)
	return out, bodyStart, children, inBrack
}

func analyzeCursor(tree *syntax.Tree, offset int) cursorContext {
	return analyzeCursorWithPkg(tree, filePackage(tree), offset)
}

func analyzeCursorWithPkg(tree *syntax.Tree, pkg protoreflect.FullName, offset int) cursorContext {
	if tree != nil {
		offset = min(max(0, offset), tree.Root().FullSpan().End)
	} else if offset < 0 {
		offset = 0
	}
	var childBuf [32]cst.Node
	var brackBuf [33]childBrackState
	cont, bodyStart, children, inBrack := descendCursorBlock(tree, pkg, offset, childBuf[:0], brackBuf[:0])
	stmtToks := collectStatementTokensBeforeOffset(tree, cont, bodyStart, children, inBrack, offset)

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
	pkg := cont.pkg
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

func hasNewlineBetweenAdjacentTokens(first, second cst.Token) bool {
	for tr := range first.Trailing() {
		if tr.Kind() == token.TriviaNewline || strings.IndexByte(tr.Text(), '\n') >= 0 {
			return true
		}
	}
	for tr := range second.Leading() {
		if tr.Kind() == token.TriviaNewline || strings.IndexByte(tr.Text(), '\n') >= 0 {
			return true
		}
	}
	return false
}

func hasNewlineBetweenNodes(prev, cur cst.Node) bool {
	lastPrev, ok1 := prev.LastToken()
	firstCur, ok2 := cur.FirstToken()
	if !ok1 || !ok2 {
		return false
	}
	return hasNewlineBetweenAdjacentTokens(lastPrev, firstCur)
}

type eqKind uint8

const (
	eqNone eqKind = iota
	eqErr
	eqOpt
)

type childBrackState struct {
	compactDepth int
	errDepth     int
	angleDepth   int
	errSawBrace  bool
	errAngle     bool
	afterEq      eqKind
}

func (s childBrackState) total() int {
	return s.compactDepth + s.errDepth
}

func (s childBrackState) hasOpen() bool {
	return s.total() > 0 || s.angleDepth > 0
}

func isCompactOptionsOpenBrack(tok cst.Token) bool {
	p, _ := tok.Parent()
	return p.Kind() == cst.KindCompactOptions
}

func isOptionDeclEq(tok cst.Token) bool {
	p, _ := tok.Parent()
	return p.Kind() == cst.KindOptionDecl || p.Kind() == cst.KindOptionAssign
}

func isInteriorAngleOptionSemi(tok cst.Token) bool {
	errParent, _ := tok.Parent()
	if errParent.Kind() != cst.KindError {
		return false
	}
	optParent, _ := errParent.Parent()
	return optParent.Kind() == cst.KindOptionDecl || optParent.Kind() == cst.KindOptionAssign
}

func interChildBoundEnd(li *span.LineIndex, spanEnd, fsEnd int, nextCh cst.Node, limitEnd int) int {
	if nextCh.IsZero() {
		return limitEnd
	}
	nextPos, _ := li.OffsetToPos(nextCh.Span().Start)
	nextLineSpan, _ := li.LineSpan(nextPos.Line)
	if nextLineSpan.Start > spanEnd {
		return nextLineSpan.Start - 1
	}
	return max(fsEnd, nextCh.FullSpan().Start)
}

func tokenLineEnd(li *span.LineIndex, tok cst.Token) int {
	pos, _ := li.OffsetToPos(tok.Span().Start)
	lsp, _ := li.LineSpan(pos.Line)
	return lsp.End
}

type outerDelimScanner struct {
	braceDepth int
	brackState childBrackState
	parenDepth int
	prevSym    string
	prevTok    cst.Token
}

func newOuterDelimScanner(inState childBrackState) outerDelimScanner {
	return outerDelimScanner{brackState: inState}
}

func (s *outerDelimScanner) brackDepth() int {
	return s.brackState.total()
}

func (s *outerDelimScanner) hasUnclosedOuter() bool {
	return s.braceDepth > 0 || s.brackState.hasOpen()
}

func (s *outerDelimScanner) clampErrBrackAtNewline() {
	if s.braceDepth == 0 && s.brackState.errSawBrace {
		s.brackState.errDepth = 0
		s.brackState.errSawBrace = false
		s.brackState.angleDepth = 0
		s.brackState.errAngle = false
		s.brackState.afterEq = eqNone
	}
}

func (s *outerDelimScanner) advanceNewline(tok cst.Token) {
	if !s.prevTok.IsZero() && hasNewlineBetweenAdjacentTokens(s.prevTok, tok) {
		s.clampErrBrackAtNewline()
	}
}

func (s *outerDelimScanner) step(tok cst.Token) {
	s.advanceNewline(tok)
	s.stepToken(tok)
}

func (s *outerDelimScanner) stepToken(tok cst.Token) {
	s.prevTok = tok
	wasAfterEq := s.brackState.afterEq
	s.brackState.afterEq = eqNone
	if tok.Kind() != token.KindSymbol {
		s.prevSym = ""
		return
	}
	txt := tok.Text()
	switch txt {
	case "{":
		s.braceDepth++
	case "}":
		if s.braceDepth > 0 {
			s.braceDepth--
			if s.braceDepth == 0 {
				s.parenDepth = 0
				if s.brackState.errDepth > 0 || s.brackState.errAngle {
					s.brackState.errSawBrace = true
				}
			}
		}
	default:
		if s.braceDepth == 0 {
			switch txt {
			case "[":
				if s.brackState.angleDepth == 0 {
					if s.brackState.compactDepth > 0 || isCompactOptionsOpenBrack(tok) {
						s.brackState.compactDepth++
					} else {
						s.brackState.errDepth++
						s.brackState.errSawBrace = false
					}
				}
			case "]":
				if s.brackState.angleDepth == 0 {
					if s.brackState.compactDepth > 0 {
						s.brackState.compactDepth--
						if s.brackState.compactDepth == 0 {
							s.parenDepth = 0
						}
					} else if s.brackState.errDepth > 0 {
						s.brackState.errDepth--
						if s.brackState.errDepth == 0 {
							s.brackState.errSawBrace = false
							s.parenDepth = 0
						}
					}
				}
			case "(":
				s.parenDepth++
			case ")":
				if s.parenDepth > 0 {
					s.parenDepth--
				}
			case "=":
				if isOptionDeclEq(tok) {
					s.brackState.afterEq = eqOpt
				} else {
					s.brackState.afterEq = eqErr
				}
			case "<":
				if s.brackState.angleDepth > 0 || wasAfterEq != eqNone {
					if s.brackState.angleDepth == 0 && wasAfterEq == eqErr {
						s.brackState.errAngle = true
					}
					s.brackState.angleDepth++
				}
			case ">":
				if s.brackState.angleDepth > 0 {
					s.brackState.angleDepth--
					if s.brackState.angleDepth == 0 {
						s.brackState.errAngle = false
						if s.brackState.errDepth == 0 {
							s.brackState.errSawBrace = false
						}
						s.parenDepth = 0
					}
				}
			case ";":
				if !(s.brackState.angleDepth > 0 && !s.brackState.errAngle && isInteriorAngleOptionSemi(tok)) {
					s.brackState = childBrackState{}
				}
				s.parenDepth = 0
			}
		}
	}
	s.prevSym = txt
}

func scanNodeOuterDelims(n cst.Node) outerDelimScanner {
	var s outerDelimScanner
	for tok := range n.Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		s.step(tok)
	}
	return s
}

func nodeHasUnclosedDelimiter(n cst.Node) bool {
	s := scanNodeOuterDelims(n)
	return s.hasUnclosedOuter()
}

func nodeHasUnclosedBracketOrParen(n cst.Node) bool {
	s := scanNodeOuterDelims(n)
	return s.brackDepth() > 0 || s.parenDepth > 0
}

func tokensHaveUnclosedBracket(toks []cst.Token) bool {
	var s outerDelimScanner
	for _, tok := range toks {
		s.step(tok)
	}
	return s.hasUnclosedOuter()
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

func canIdentContinueTrailingDotAcrossNewline(
	root cst.Node,
	li *span.LineIndex,
	atLeast2024 bool,
	next cst.Token,
) bool {
	if !isNonQualifiedTailIdent(next.Text(), atLeast2024) {
		return true
	}
	afterNext, hasAfter := nextTokenAfter(root, next)
	if !hasAfter {
		return false
	}
	if afterNext.Kind() == token.KindSymbol {
		switch afterNext.Text() {
		case ".", ")", ">", "{":
			return true
		}
		return false
	}
	if (next.Text() == "export" || next.Text() == "local") &&
		afterNext.Kind() == token.KindIdent &&
		afterNext.Text() != "message" && afterNext.Text() != "enum" {
		nextPos, nOK := li.OffsetToPos(next.Span().Start)
		if afterPos, aOK := li.OffsetToPos(afterNext.Span().Start); nOK && aOK && afterPos.Line == nextPos.Line {
			return true
		}
		if tokAfterIdent, hasAfterIdent := nextTokenAfter(root, afterNext); hasAfterIdent &&
			tokAfterIdent.Kind() == token.KindSymbol && tokAfterIdent.Text() == "=" {
			return true
		}
	}
	return false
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
			if curPos, cOK := li.OffsetToPos(curTok.Span().Start); cOK {
				if nextPos, nOK := li.OffsetToPos(next.Span().Start); nOK && nextPos.Line > curPos.Line &&
					!canIdentContinueTrailingDotAcrossNewline(root, li, atLeast2024, next) {
					break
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

func isNonQualifiedTailIdent(txt string, atLeast2024 bool) bool {
	return isNonFieldStarterKeyword(txt, atLeast2024) || isFieldLabelKeyword(txt) || txt == "map" || syntax.IsScalarTypeName(txt)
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

func isDeclBlockNodeKind(k cst.NodeKind) bool {
	switch k {
	case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindOneofDecl,
		cst.KindEnumDecl, cst.KindServiceDecl, cst.KindExtendDecl, cst.KindMethodDecl:
		return true
	default:
		return false
	}
}

func isBalancedBraceErrorNode(ch cst.Node) bool {
	if ch.Kind() != cst.KindError || scanNodeOuterDelims(ch).braceDepth != 0 {
		return false
	}
	last, ok := ch.LastToken()
	return ok && last.Kind() == token.KindSymbol && last.Text() == "}"
}

func unclosedCompactBrackState(n cst.Node) childBrackState {
	for sub := range n.ChildNodes() {
		if sub.Kind() == cst.KindCompactOptions {
			return scanNodeOuterDelims(sub).brackState
		}
	}
	return childBrackState{}
}

var builtinEnumValueOptionsFields = sync.OnceValue(func() protoreflect.FieldDescriptors {
	d, _ := wkt.DescriptorSet().FindDescriptorByName("google.protobuf.EnumValueOptions")
	return d.(protoreflect.MessageDescriptor).Fields()
})

func isBuiltinEnumValueOptionField(name string) bool {
	return builtinEnumValueOptionsFields().ByName(protoreflect.Name(name)) != nil
}

func isBrackCommaOptionIdentChild(prev, cur cst.Node, compactBrackDepth int) bool {
	if compactBrackDepth <= 0 {
		return false
	}
	lastPrev, _ := prev.LastToken()
	if lastPrev.Text() != "," {
		return false
	}
	if isBareTypeRefFieldDecl(cur) {
		return true
	}
	if ev, ok := syntax.CastEnumValueDecl(cur); ok {
		if _, hasEq := ev.Equals(); !hasEq {
			return true
		}
		if _, hasNum := ev.NumberElement(); hasNum {
			return false
		}
		nm, _ := ev.NameToken()
		return isBuiltinEnumValueOptionField(nm.Text())
	}
	return false
}

func advanceChildBrackState(prevCh, ch, nextCh cst.Node, inState childBrackState) childBrackState {
	if isBrackCommaOptionIdentChild(prevCh, ch, inState.compactDepth) {
		return inState
	}
	switch ch.Kind() {
	case cst.KindFieldDecl, cst.KindGroupDecl, cst.KindExtensionsDecl, cst.KindEnumValueDecl:
		return unclosedCompactBrackState(ch)
	case cst.KindCompactOptions:
		return scanNodeOuterDelims(ch).brackState
	case cst.KindError:
		s := newOuterDelimScanner(inState)
		for tok := range ch.Tokens() {
			if tok.Kind() == token.KindEOF {
				break
			}
			s.step(tok)
		}
		if nextCh.Kind() != cst.KindError || hasNewlineBetweenNodes(ch, nextCh) {
			s.clampErrBrackAtNewline()
		}
		return s.brackState
	default:
		return childBrackState{}
	}
}

func isCompletedChildNode(ch cst.Node) bool {
	if ch.Kind() == cst.KindEmptyDecl {
		return true
	}
	if _, hasSemi := findLastChildSymbol(ch, ";"); hasSemi && !nodeHasUnclosedDelimiter(ch) {
		return true
	}
	if isDeclBlockNodeKind(ch.Kind()) {
		if _, hasLB := findChildSymbol(ch, "{"); hasLB {
			if _, hasRB := findLastChildSymbol(ch, "}"); hasRB {
				return true
			}
		}
	}
	return isBalancedBraceErrorNode(ch)
}

func isCompletedChildBeforeOffset(li *span.LineIndex, ch cst.Node, inState childBrackState, offset int) bool {
	if ch.Kind() == cst.KindEmptyDecl {
		return ch.Span().End <= offset
	}
	if ch.Kind() == cst.KindError {
		s := newOuterDelimScanner(inState)
		for tok := range ch.Tokens() {
			if tok.Kind() == token.KindEOF || tok.Span().End > offset {
				break
			}
			s.step(tok)
			if !s.hasUnclosedOuter() && s.prevSym == ";" {
				return true
			}
		}
		if ch.Span().End > offset || s.braceDepth != 0 || s.brackState.compactDepth != 0 {
			return false
		}
		if isBalancedBraceErrorNode(ch) && !s.hasUnclosedOuter() {
			return true
		}
		if s.brackState.errSawBrace {
			return offset > tokenLineEnd(li, s.prevTok)
		}
		return false
	}
	if semi, hasSemi := findLastChildSymbol(ch, ";"); hasSemi && semi.Span().End <= offset && !nodeHasUnclosedDelimiter(ch) {
		return true
	}
	if isDeclBlockNodeKind(ch.Kind()) {
		if _, hasLB := findChildSymbol(ch, "{"); hasLB {
			if rb, hasRB := findLastChildSymbol(ch, "}"); hasRB && rb.Span().End <= offset {
				return true
			}
		}
	}
	return false
}

func nodeSingleToken(n cst.Node) (cst.Token, bool) {
	var only cst.Token
	count := 0
	for tok := range n.Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		count++
		if count > 1 {
			return cst.Token{}, false
		}
		only = tok
	}
	return only, count == 1
}

func isBareTypeRefFieldDecl(n cst.Node) bool {
	fd, ok := syntax.CastFieldDecl(n)
	if !ok {
		return false
	}
	if _, hasLabel := fd.LabelToken(); hasLabel {
		return false
	}
	if _, hasName := fd.NameToken(); hasName {
		return false
	}
	if _, hasEq := fd.Equals(); hasEq {
		return false
	}
	_, hasTR := fd.TypeRef()
	return hasTR
}

func blockDeclNameToken(n cst.Node) (cst.Token, bool) {
	switch n.Kind() {
	case cst.KindMessageDecl:
		md, _ := syntax.CastMessageDecl(n)
		return md.NameToken()
	case cst.KindGroupDecl:
		gd, _ := syntax.CastGroupDecl(n)
		return gd.NameToken()
	case cst.KindEnumDecl:
		ed, _ := syntax.CastEnumDecl(n)
		return ed.NameToken()
	case cst.KindOneofDecl:
		od, _ := syntax.CastOneofDecl(n)
		return od.NameToken()
	case cst.KindServiceDecl:
		sd, _ := syntax.CastServiceDecl(n)
		return sd.NameToken()
	default:
		return cst.Token{}, false
	}
}

func isUnbracedUnnamedBlockDecl(n cst.Node) bool {
	switch n.Kind() {
	case cst.KindMessageDecl, cst.KindEnumDecl, cst.KindOneofDecl, cst.KindServiceDecl:
		_, hasLB := findChildSymbol(n, "{")
		_, hasName := blockDeclNameToken(n)
		return !hasLB && !hasName
	default:
		return false
	}
}

func scanUnclosedParenOrMapAngle(toks []cst.Token) (unclosedParen, unclosedMapAngle bool) {
	var scan outerDelimScanner
	for i, t := range toks {
		scan.step(t)
		if t.Kind() == token.KindSymbol {
			switch t.Text() {
			case "<":
				if i == 1 && toks[0].Kind() == token.KindIdent && toks[0].Text() == "map" {
					unclosedMapAngle = true
				}
			case ">":
				unclosedMapAngle = false
			}
		}
	}
	return scan.parenDepth > 0, unclosedMapAngle
}

func canChildContinuePrevNode(
	tree *syntax.Tree,
	cont cursorContainment,
	mode syntax.SyntaxMode,
	prev, cur cst.Node,
	inState childBrackState,
) bool {
	if inState.hasOpen() && cur.Kind() == cst.KindError {
		return true
	}
	if isBrackCommaOptionIdentChild(prev, cur, inState.compactDepth) {
		return true
	}
	if isCompletedChildNode(prev) {
		return false
	}
	if !hasNewlineBetweenNodes(prev, cur) {
		return cur.Kind() == cst.KindError
	}

	lastPrev, okPrev := prev.LastToken()
	firstCur, okCur := cur.FirstToken()
	if !okPrev || !okCur {
		return false
	}
	atLeast2024 := mode.AtLeastEdition2024()
	root := tree.Root()
	li := tree.LineIndex()

	if nodeHasUnclosedBracketOrParen(prev) {
		if cur.Kind() == cst.KindError {
			return true
		}
	}

	if isUnbracedUnnamedBlockDecl(prev) && (cur.Kind() == cst.KindError || isBareTypeRefFieldDecl(cur)) {
		if onlyCur, okC := nodeSingleToken(cur); okC && onlyCur.Kind() == token.KindIdent &&
			!isNonQualifiedTailIdent(onlyCur.Text(), atLeast2024) {
			return true
		}
	}

	if lastPrev.Kind() == token.KindSymbol {
		switch lastPrev.Text() {
		case ".":
			if cur.Kind() == cst.KindError || isBareTypeRefFieldDecl(cur) {
				if firstCur.Kind() == token.KindIdent {
					return canIdentContinueTrailingDotAcrossNewline(root, li, atLeast2024, firstCur)
				}
			}
			// Also allow `acme.dep.\n  local|` while user is actively typing `local` or `export`
			// unless followed by `message` or `enum`.
			if firstCur.Kind() == token.KindIdent && (firstCur.Text() == "export" || firstCur.Text() == "local") {
				if cur.Kind() != cst.KindMessageDecl && cur.Kind() != cst.KindEnumDecl {
					return true
				}
			}
			return false

		case "(":
			return cur.Kind() == cst.KindError || isBareTypeRefFieldDecl(cur)

		case ")":
			if prev.Kind() == cst.KindMethodDecl && cur.Kind() == cst.KindError {
				if only, ok := nodeSingleToken(cur); ok && only.Kind() == token.KindIdent && strings.HasPrefix("returns", only.Text()) {
					return true
				}
			}

		case "<":
			if fd, ok := syntax.CastFieldDecl(prev); ok {
				if _, isMap := fd.MapType(); isMap && isBareTypeRefFieldDecl(cur) {
					if only, okOnly := nodeSingleToken(cur); okOnly && only.Kind() == token.KindIdent && isMapKeyScalarOrPrefix(only.Text()) {
						return true
					}
				}
			}

		case ",":
			if fd, ok := syntax.CastFieldDecl(prev); ok {
				if _, isMap := fd.MapType(); isMap {
					return cur.Kind() == cst.KindError || isBareTypeRefFieldDecl(cur)
				}
			}

		case "=":
			if cur.Kind() == cst.KindError &&
				(prev.Kind() == cst.KindFieldDecl || prev.Kind() == cst.KindGroupDecl || prev.Kind() == cst.KindEnumValueDecl) &&
				firstCur.Text() == "-" {
				return true
			}
		}
	}

	if prev.Kind() == cst.KindMethodDecl && lastPrev.Kind() == token.KindIdent && lastPrev.Text() == "stream" {
		return cur.Kind() == cst.KindError || isBareTypeRefFieldDecl(cur)
	}

	if onlyPrev, okOnly := nodeSingleToken(prev); okOnly && onlyPrev.Kind() == token.KindIdent {
		switch onlyPrev.Text() {
		case "export", "local":
			if cont.allowsVisibility && cur.Kind() == cst.KindError {
				if onlyCur, okC := nodeSingleToken(cur); okC && onlyCur.Kind() == token.KindIdent {
					return true
				}
			}
		case "import":
			if prev.Kind() == cst.KindImportDecl && cur.Kind() == cst.KindError {
				if onlyCur, okC := nodeSingleToken(cur); okC && onlyCur.Kind() == token.KindIdent {
					for _, mod := range []string{"public", "weak", "option"} {
						if isValidImportModifier(mod, mode) && strings.HasPrefix(mod, onlyCur.Text()) {
							return true
						}
					}
				}
			}
		case "optional", "repeated", "required":
			if cur.Kind() == cst.KindError &&
				(firstCur.Kind() == token.KindSymbol && firstCur.Text() == ".") {
				return true
			}
		case "extend":
			if prev.Kind() == cst.KindExtendDecl && cur.Kind() == cst.KindError &&
				(firstCur.Kind() == token.KindSymbol && firstCur.Text() == ".") {
				return true
			}
		}
	}
	return false
}

func trimMultiLinePrefix(mode syntax.SyntaxMode, toks []cst.Token) []cst.Token {
	if len(toks) <= 1 {
		return toks
	}
	startIdx := 0
	var scan outerDelimScanner
	for i, tok := range toks {
		scan.advanceNewline(tok)
		if i > 0 && !scan.hasUnclosedOuter() && scan.parenDepth == 0 &&
			hasNewlineBetweenAdjacentTokens(toks[i-1], tok) &&
			!isIncompleteStatementPrefix(mode, toks[startIdx:i]) {
			startIdx = i
			scan = outerDelimScanner{}
		}
		scan.stepToken(tok)
	}
	return toks[startIdx:]
}

func firstChildTokenAtOrAfter(n cst.Node, offset int) (cst.Token, bool) {
	for tok := range n.Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		if tok.Span().Start >= offset {
			return tok, true
		}
	}
	return cst.Token{}, false
}

func collectStatementTokensBeforeOffset(
	tree *syntax.Tree,
	cont cursorContainment,
	bodyStart int,
	children []cst.Node,
	inBrack []childBrackState,
	offset int,
) []cst.Token {
	if tree == nil || cont.blockKind == cst.KindError || cont.blockNode.IsZero() {
		return nil
	}
	k := -1
	for i, ch := range children {
		if ch.Span().Start >= offset {
			break
		}
		k = i
	}
	if k < 0 {
		return nil
	}

	li := tree.LineIndex()
	if isCompletedChildBeforeOffset(li, children[k], inBrack[k], offset) {
		return nil
	}

	mode := tree.Mode()
	startK := k
	for startK > 0 {
		if !canChildContinuePrevNode(tree, cont, mode, children[startK-1], children[startK], inBrack[startK]) {
			break
		}
		startK--
	}

	var tokBuf [64]cst.Token
	toks := tokBuf[:0]
	for idx := startK; idx <= k; idx++ {
		for tok := range children[idx].Tokens() {
			if tok.Kind() == token.KindEOF || tok.Span().Start >= offset {
				break
			}
			if tok.Span().Start >= bodyStart {
				toks = append(toks, tok)
			}
		}
	}
	if len(toks) == 0 {
		return nil
	}

	isInvalidSplitImport := false
	if children[k].Kind() == cst.KindImportDecl {
		if imp, ok := syntax.CastImportDecl(children[k]); ok && isCrossNewlineInvalidImportModifier(mode, imp) {
			isInvalidSplitImport = true
		}
	}

	isCompletedSingle := startK == k && children[k].Kind() != cst.KindError &&
		!isInvalidSplitImport && isCompletedChildNode(children[k])
	if isCompletedSingle {
		return slices.Clone(toks)
	}

	if children[k].Kind() == cst.KindError || isInvalidSplitImport {
		toks = trimMultiLinePrefix(mode, toks)
		if len(toks) == 0 {
			return nil
		}
	}

	lastTok := toks[len(toks)-1]
	if offset > lastTok.Span().End {
		curPos, cOK := li.OffsetToPos(offset)
		lastEndPos, lOK := li.OffsetToPos(max(lastTok.Span().Start, lastTok.Span().End-1))
		if cOK && lOK && curPos.Line > lastEndPos.Line {
			if offset < children[k].Span().End {
				if children[k].Kind() != cst.KindError {
					if nextInChild, hasNext := firstChildTokenAtOrAfter(children[k], offset); hasNext {
						if np, nOK := li.OffsetToPos(nextInChild.Span().Start); nOK && np.Line == curPos.Line &&
							nextInChild.Kind() == token.KindSymbol && nextInChild.Text() == "." {
							return slices.Clone(toks)
						}
					}
				}
				if !tokensHaveUnclosedBracket(toks) && !isIncompleteStatementPrefix(mode, toks) {
					return nil
				}
				return slices.Clone(toks)
			}

			hasNextSiblingOnCurLine := false
			nextSiblingContinues := false
			if k+1 < len(children) {
				if firstNext, okNext := children[k+1].FirstToken(); okNext {
					if np, nOK := li.OffsetToPos(firstNext.Span().Start); nOK && np.Line == curPos.Line {
						hasNextSiblingOnCurLine = true
						nextSiblingContinues = canChildContinuePrevNode(tree, cont, mode, children[k], children[k+1], inBrack[k+1])
					}
				}
			}
			if hasNextSiblingOnCurLine && !nextSiblingContinues {
				return nil
			}
			if !tokensHaveUnclosedBracket(toks) && !nextSiblingContinues {
				if !isIncompleteStatementPrefix(mode, toks) {
					return nil
				}
			}
		}
	}

	return slices.Clone(toks)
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
	openParen, openMapAngle := scanUnclosedParenOrMapAngle(prevStmt)
	if openParen || openMapAngle {
		return true
	}
	firstTxt := prevStmt[0].Text()
	if len(prevStmt) == 1 && prevStmt[0].Kind() == token.KindIdent {
		return isNonFieldStarterKeyword(firstTxt, atLeast2024) || isFieldLabelKeyword(firstTxt)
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

type declKwFlags uint8

const (
	kwNonFieldStarter   declKwFlags = 1 << iota // unconditional non-field declaration starter
	kwVisibilityStarter                         // Edition 2024+ `export` / `local` visibility starter
	kwMisplacedDecl                             // declaration keyword disallowed as bare unlabelled field type
	kwMsgMemberDecl                             // intercepted before field parsing in message or group bodies
	kwOneofMemberDecl                           // intercepted before field parsing in oneof bodies (`option`)
	kwUnbracedBlockHdr                          // introduces a `{ ... }` declaration block when incomplete
	kwTwoNodeBlockStart                         // decl starter that can precede an illegal `{ ... }` KindError
)

func classifyDeclKeyword(kw string) declKwFlags {
	switch kw {
	case "syntax", "edition", "package", "import":
		return kwNonFieldStarter | kwMisplacedDecl
	case "service", "rpc":
		return kwNonFieldStarter | kwMisplacedDecl | kwUnbracedBlockHdr | kwTwoNodeBlockStart
	case "message", "enum", "extend", "oneof":
		return kwNonFieldStarter | kwMisplacedDecl | kwMsgMemberDecl | kwUnbracedBlockHdr | kwTwoNodeBlockStart
	case "reserved", "extensions":
		return kwNonFieldStarter | kwMisplacedDecl | kwMsgMemberDecl | kwTwoNodeBlockStart
	case "option":
		return kwNonFieldStarter | kwMsgMemberDecl | kwOneofMemberDecl | kwTwoNodeBlockStart
	case "export", "local":
		return kwVisibilityStarter | kwUnbracedBlockHdr
	case "group":
		return kwNonFieldStarter
	default:
		return 0
	}
}

func isNonFieldStarterKeyword(kw string, atLeastEdition2024 bool) bool {
	f := classifyDeclKeyword(kw)
	return f&kwNonFieldStarter != 0 || (atLeastEdition2024 && f&kwVisibilityStarter != 0)
}

func isMisplacedDeclKeyword(kw string) bool {
	return classifyDeclKeyword(kw)&kwMisplacedDecl != 0
}

func isBlockInterceptedNonFieldKeyword(blockKind cst.NodeKind, allowsVisibility bool, kw string) bool {
	f := classifyDeclKeyword(kw)
	switch blockKind {
	case cst.KindMessageDecl, cst.KindGroupDecl:
		return f&kwMsgMemberDecl != 0 || (allowsVisibility && f&kwVisibilityStarter != 0)
	case cst.KindOneofDecl:
		return f&kwOneofMemberDecl != 0
	default:
		return false
	}
}

func isNewlineCompletedDecl(ch cst.Node) bool {
	if nodeHasUnclosedDelimiter(ch) {
		return false
	}
	switch ch.Kind() {
	case cst.KindOptionDecl:
		od, _ := syntax.CastOptionDecl(ch)
		_, hasVal := od.ValueElement()
		last, _ := ch.LastToken()
		return (hasVal && last.Text() != "-") || last.Text() == ">"
	case cst.KindReservedDecl:
		last, _ := ch.LastToken()
		txt := last.Text()
		return txt != "reserved" && txt != "," && txt != "to"
	case cst.KindExtensionsDecl:
		last, _ := ch.LastToken()
		txt := last.Text()
		return txt != "extensions" && txt != "," && txt != "to"
	default:
		return false
	}
}

func isNonFieldBlockStart(root, ch, errNode cst.Node, parentAllowsVis bool) bool {
	if fd, ok := syntax.CastFieldDecl(ch); ok {
		if _, hasEq := fd.Equals(); hasEq {
			return false
		}
	}
	if hasNewlineBetweenNodes(ch, errNode) && isNewlineCompletedDecl(ch) {
		return false
	}
	sawVis := false
	for _, n := range [2]cst.Node{ch, errNode} {
		for tok := range n.Tokens() {
			txt := tok.Text()
			if isFieldLabelKeyword(txt) {
				continue
			}
			if txt == "export" || txt == "local" {
				sawVis = true
				continue
			}
			if txt == "{" {
				return !sawVis || parentAllowsVis
			}
			if classifyDeclKeyword(txt)&kwTwoNodeBlockStart == 0 {
				return false
			}
			next, _ := nextTokenAfter(root, tok)
			return next.Text() != "."
		}
	}
	return false
}

// isNegativeGroupTagErrorTail reports whether (prevCh, errCh) is a Proto2
// group declaration ending in `=` followed by a KindError tail beginning with `-`.
func isNegativeGroupTagErrorTail(prevCh, errCh cst.Node) bool {
	if prevCh.Kind() != cst.KindGroupDecl || errCh.Kind() != cst.KindError {
		return false
	}
	lastPrev, okPrev := prevCh.LastToken()
	if !okPrev || lastPrev.Kind() != token.KindSymbol || lastPrev.Text() != "=" {
		return false
	}
	firstErr, okErr := errCh.FirstToken()
	return okErr && firstErr.Kind() == token.KindSymbol && firstErr.Text() == "-"
}

func errNodeHasBraceBeforeSemi(errNode cst.Node) bool {
	for tok := range errNode.Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		if tok.Kind() == token.KindSymbol {
			switch tok.Text() {
			case ";":
				return false
			case "{":
				return true
			}
		}
	}
	return false
}

// resolveFieldSlotMessage returns the innermost enclosing KindMessageDecl or
// KindGroupDecl when ctx sits in a legal field or bare `oneof|` prefix slot of
// that message or group body, and a zero cst.Node otherwise.
func resolveFieldSlotMessage(ctx cursorContext) cst.Node {
	if ctx.tree == nil || ctx.inComment || ctx.fieldSlotMsg.IsZero() ||
		tokensHaveUnclosedBracket(ctx.stmtToks) || isBlockedByStatementKeyword(ctx) {
		return cst.Node{}
	}
	return ctx.fieldSlotMsg
}

func hasCompactOptionsContainingOffset(n cst.Node, cLimit, nextDeclStart, offset int) bool {
	if nextDeclStart >= 0 && offset >= nextDeclStart {
		return false
	}
	for sub := range n.ChildNodes() {
		if sub.Kind() != cst.KindCompactOptions {
			continue
		}
		subEnd := sub.Span().End
		if nodeHasUnclosedDelimiter(sub) {
			subEnd = cLimit
		}
		if sub.Span().Start <= offset && offset <= subEnd {
			return true
		}
	}
	return false
}

func errBraceBounds(errNode cst.Node, defaultEnd int) (lb cst.Token, bodyEnd, closeEnd int, hasLB bool) {
	lb, hasLB = findChildSymbol(errNode, "{")
	if !hasLB {
		return cst.Token{}, defaultEnd, defaultEnd, false
	}
	bodyEnd = defaultEnd
	closeEnd = defaultEnd
	if rb, hasRB := findLastChildSymbol(errNode, "}"); hasRB && scanNodeOuterDelims(errNode).braceDepth == 0 {
		bodyEnd = rb.Span().Start
		closeEnd = rb.Span().End
	}
	return lb, bodyEnd, closeEnd, true
}

// checkTwoNodeIllegalBlock detects illegal two-node error-recovered blocks
// (such as `service Svc { ... }` or `export service\n Svc { ... }` inside a
// message body) with zero trivia cracks.
func checkTwoNodeIllegalBlock(root cst.Node, li *span.LineIndex, children []cst.Node, idx, childBound int, parentAllowsVis bool, offset int) (handled, enterErr, reject bool) {
	if idx+1 >= len(children) || children[idx+1].Kind() != cst.KindError ||
		isCompletedChildNode(children[idx]) || !errNodeHasBraceBeforeSemi(children[idx+1]) ||
		!isNonFieldBlockStart(root, children[idx], children[idx+1], parentAllowsVis) {
		return false, false, false
	}
	errNode := children[idx+1]
	var nextAfter cst.Node
	if idx+2 < len(children) {
		nextAfter = children[idx+2]
	}
	nextLimit := interChildBoundEnd(li, errNode.Span().End, errNode.FullSpan().End, nextAfter, childBound)
	lb, errBodyEnd, errCloseEnd, _ := errBraceBounds(errNode, nextLimit)
	if lb.Span().End <= offset && offset <= errBodyEnd {
		return true, true, true
	}
	if children[idx].Span().Start <= offset && offset <= errCloseEnd {
		return true, false, true
	}
	return true, false, false
}

func errorChildBlocksFieldSlot(
	root cst.Node,
	li *span.LineIndex,
	parent, prevCh, ch cst.Node,
	hasLB bool,
	boundEnd, errEnd, nextDeclStart int,
	inState childBrackState,
	atLeast2024 bool,
	offset int,
) bool {
	if offsetInBracketOrBraceNode(li, ch, inState, boundEnd, nextDeclStart, offset) {
		return true
	}
	if hasLB {
		if isNegativeGroupTagErrorTail(prevCh, ch) {
			return false
		}
		return ch.Span().Start <= offset && offset <= errEnd
	}
	firstTok, ok := ch.FirstToken()
	if !ok || firstTok.Kind() != token.KindIdent {
		return false
	}
	kw := firstTok.Text()
	firstHasDot := false
	if next, nOK := nextTokenAfter(root, firstTok); nOK &&
		next.Span().End <= ch.Span().End && next.Kind() == token.KindSymbol && next.Text() == "." {
		firstHasDot = true
	}
	parentAllowsVis := atLeast2024 && (parent.Kind() == cst.KindMessageDecl || parent.Kind() == cst.KindGroupDecl)
	isNonField := false
	if kw == "oneof" && parent.Kind() != cst.KindOneofDecl {
		isNonField = ch.Span().End > firstTok.Span().End || offset > firstTok.Span().End
	} else if isBlockInterceptedNonFieldKeyword(parent.Kind(), parentAllowsVis, kw) {
		isNonField = true
	} else if isMisplacedDeclKeyword(kw) && !firstHasDot {
		isNonField = true
	}
	if !isNonField {
		return false
	}
	if semi, hasSemi := findLastChildSymbol(ch, ";"); hasSemi {
		return ch.Span().Start <= offset && offset < semi.Span().End
	}
	end := ch.Span().End
	if classifyDeclKeyword(kw)&kwUnbracedBlockHdr != 0 {
		end = boundEnd
	}
	return ch.Span().Start <= offset && offset <= end
}

func isBlockedByStatementKeyword(ctx cursorContext) bool {
	if len(ctx.stmtToks) == 0 || ctx.stmtToks[0].Kind() != token.KindIdent {
		return false
	}
	kw := ctx.stmtToks[0].Text()
	if kw == "oneof" && (ctx.blockKind == cst.KindMessageDecl || ctx.blockKind == cst.KindGroupDecl) {
		return len(ctx.stmtToks) > 1 || ctx.offset > ctx.stmtToks[0].Span().End
	}
	if isBlockInterceptedNonFieldKeyword(ctx.blockKind, ctx.allowsVisibility, kw) {
		return true
	}
	return isMisplacedDeclKeyword(kw) && !stmtFirstIdentFollowedByDot(ctx.tree, ctx.stmtToks)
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

func offsetInBracketOrBraceNode(
	li *span.LineIndex,
	n cst.Node,
	inState childBrackState,
	boundEnd, nextDeclStart, offset int,
) bool {
	s := newOuterDelimScanner(inState)
	outerStart := n.FullSpan().Start
	for tok := range n.Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		prevTok := s.prevTok
		wasOpen := s.hasUnclosedOuter()
		s.advanceNewline(tok)
		if wasOpen && !s.hasUnclosedOuter() {
			if outerStart <= offset && offset <= tokenLineEnd(li, prevTok) {
				return true
			}
			wasOpen = false
		}
		s.stepToken(tok)
		nowOpen := s.hasUnclosedOuter()
		if !wasOpen && nowOpen {
			outerStart = tok.Span().Start
		} else if wasOpen && !nowOpen {
			closeEnd := tok.Span().End
			if s.prevSym == ";" {
				closeEnd = tok.Span().Start
			}
			if outerStart <= offset && offset <= closeEnd {
				return true
			}
		}
	}
	if s.hasUnclosedOuter() {
		if nextDeclStart >= 0 && offset >= nextDeclStart {
			return false
		}
		end := boundEnd
		if s.braceDepth == 0 && s.brackState.compactDepth == 0 && s.brackState.errSawBrace {
			end = min(end, tokenLineEnd(li, s.prevTok))
		}
		if outerStart <= offset && offset <= end {
			return true
		}
	}
	return false
}
