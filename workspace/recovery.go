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

func placeIntelSemicolon(shadow []byte, start, end int) bool {
	if start < 0 || end > len(shadow) || start >= end {
		return false
	}
	for j := start; j < end; j++ {
		b := shadow[j]
		if token.IsHorizontalWhitespace(b) {
			shadow[j] = ';'
			return true
		}
		if j+1 < end && b == '/' && shadow[j+1] == '/' {
			shadow[j] = ';'
			for k := j + 1; k < end && shadow[k] != '\n'; k++ {
				if shadow[k] != '\r' {
					shadow[k] = ' '
				}
			}
			return true
		}
		if j+1 < end && b == '/' && shadow[j+1] == '*' {
			for k := j + 2; k+1 < end; k++ {
				if shadow[k] == '*' && shadow[k+1] == '/' {
					shadow[j] = ';'
					for m := j + 1; m <= k+1; m++ {
						if shadow[m] != '\n' && shadow[m] != '\r' {
							shadow[m] = ' '
						}
					}
					return true
				}
			}
			break
		}
		if b == '\n' {
			shadow[j] = ';'
			return true
		}
	}
	return false
}

type swallowedTopLevelStmtMatch struct {
	blankStart    int
	preToks       []cst.Token
	nextStartTok  cst.Token
	canInsertSemi bool
}

func isTerminatedStringToken(tok cst.Token) bool {
	if tok.Kind() != token.KindString {
		return false
	}
	raw := tok.Text()
	if len(raw) < 2 || (raw[0] != '"' && raw[0] != '\'') || raw[len(raw)-1] != raw[0] {
		return false
	}
	backslashes := 0
	for i := len(raw) - 2; i >= 1 && raw[i] == '\\'; i-- {
		backslashes++
	}
	return backslashes%2 == 0
}

func endsWithUnterminatedString(toks []cst.Token) bool {
	if len(toks) == 0 {
		return false
	}
	last := toks[len(toks)-1]
	return last.Kind() == token.KindString && !isTerminatedStringToken(last)
}

func isValidTopLevelNonBlockStmtHead(tail []cst.Token, mode syntax.SyntaxMode) bool {
	if len(tail) < 2 || tail[0].Kind() != token.KindIdent || hasNewlineBetweenAdjacentTokens(tail[0], tail[1]) {
		return false
	}
	switch tail[0].Text() {
	case "option":
		return tail[1].Kind() == token.KindIdent || (tail[1].Kind() == token.KindSymbol && tail[1].Text() == "(")
	case "import":
		idx := 1
		if idx < len(tail) && tail[idx].Kind() == token.KindIdent && isValidImportModifier(tail[idx].Text(), mode) {
			idx++
		}
		return idx < len(tail) && isTerminatedStringToken(tail[idx])
	case "package":
		if tail[1].Kind() != token.KindIdent {
			return false
		}
		if len(tail) == 2 || hasNewlineBetweenAdjacentTokens(tail[1], tail[2]) {
			return true
		}
		return tail[2].Kind() == token.KindSymbol && (tail[2].Text() == "." || tail[2].Text() == ";")
	}
	return false
}

func isCompleteUnsemicolonedTopLevelDecl(pre []cst.Token, mode syntax.SyntaxMode) bool {
	if len(pre) < 2 || pre[0].Kind() != token.KindIdent || !hasBalancedDelimiters(pre) {
		return false
	}
	atLeast2024 := mode.AtLeastEdition2024()
	switch pre[0].Text() {
	case "package":
		for i := 1; i < len(pre); i++ {
			if i%2 == 1 {
				if pre[i].Kind() != token.KindIdent {
					return false
				}
				if hasNewlineBetweenAdjacentTokens(pre[i-1], pre[i]) &&
					isTopLevelStarterKeyword(pre[i].Text(), atLeast2024) &&
					i == len(pre)-1 {
					return false
				}
			} else if pre[i].Kind() != token.KindSymbol || pre[i].Text() != "." {
				return false
			}
		}
		return true
	case "import":
		idx := 1
		if idx < len(pre) && pre[idx].Kind() == token.KindIdent && isValidImportModifier(pre[idx].Text(), mode) {
			idx++
		}
		if idx >= len(pre) {
			return false
		}
		for ; idx < len(pre); idx++ {
			if !isTerminatedStringToken(pre[idx]) {
				return false
			}
		}
		return true
	case "option":
		if len(pre) < 4 {
			return false
		}
		eqIdx := -1
		pDepth, bDepth, cDepth := 0, 0, 0
		for i := 1; i < len(pre); i++ {
			if pre[i].Kind() != token.KindSymbol {
				continue
			}
			switch pre[i].Text() {
			case "(":
				pDepth++
			case ")":
				pDepth--
			case "[":
				bDepth++
			case "]":
				bDepth--
			case "{":
				cDepth++
			case "}":
				cDepth--
			case "=":
				if pDepth == 0 && bDepth == 0 && cDepth == 0 && eqIdx < 0 {
					eqIdx = i
				}
			}
		}
		if eqIdx < 2 || eqIdx >= len(pre)-1 {
			return false
		}
		val := pre[eqIdx+1:]
		if len(val) == 1 {
			switch val[0].Kind() {
			case token.KindInt, token.KindFloat:
				return true
			case token.KindString:
				return isTerminatedStringToken(val[0])
			case token.KindIdent:
				if hasNewlineBetweenAdjacentTokens(pre[eqIdx], val[0]) &&
					isTopLevelStarterKeyword(val[0].Text(), atLeast2024) {
					return false
				}
				return true
			}
			return false
		}
		if len(val) == 2 && val[0].Kind() == token.KindSymbol && val[0].Text() == "-" {
			return val[1].Kind() == token.KindInt || val[1].Kind() == token.KindFloat ||
				(val[1].Kind() == token.KindIdent && (val[1].Text() == "inf" || val[1].Text() == "nan"))
		}
		if val[0].Kind() == token.KindSymbol && val[0].Text() == "{" &&
			val[len(val)-1].Kind() == token.KindSymbol && val[len(val)-1].Text() == "}" {
			return true
		}
		for _, vt := range val {
			if !isTerminatedStringToken(vt) {
				return false
			}
		}
		return true
	}
	return false
}

func findSwallowedTopLevelStmts(root cst.Node, mode syntax.SyntaxMode) []swallowedTopLevelStmtMatch {
	if root.IsZero() || root.Kind() != cst.KindFile {
		return nil
	}
	var out []swallowedTopLevelStmtMatch
	children := slices.Collect(root.ChildNodes())
	for i, ch := range children {
		if ch.Kind() != cst.KindError {
			continue
		}
		var hdr []cst.Token
		var prevToks []cst.Token
		blankStart := -1
		if i > 0 {
			if pToks, okPrev := isUnterminatedPreErrorNode(children[i-1]); okPrev {
				prevToks = pToks
				hdr = append(hdr, pToks...)
				blankStart = pToks[0].Span().Start
			}
		}
		for tok := range ch.Tokens() {
			if tok.Kind() == token.KindEOF {
				break
			}
			if blankStart < 0 {
				blankStart = tok.Span().Start
			}
			hdr = append(hdr, tok)
		}
		if len(hdr) < 3 || blankStart < 0 {
			continue
		}
		// If `children[i-1]` is already a complete unsemicoloned top-level declaration
		// followed by a newline and `errNode`, insert `;` right after `children[i-1]`
		// first so any subsequent broken prefix inside `errNode` never blanks `children[i-1]`.
		nPrev := len(prevToks)
		if nPrev > 0 && nPrev < len(hdr) &&
			hasNewlineBetweenAdjacentTokens(hdr[nPrev-1], hdr[nPrev]) &&
			isCompleteUnsemicolonedTopLevelDecl(prevToks, mode) {
			out = append(out, swallowedTopLevelStmtMatch{
				blankStart:    blankStart,
				preToks:       slices.Clone(prevToks),
				nextStartTok:  hdr[nPrev],
				canInsertSemi: true,
			})
			continue
		}
		for k := 1; k < len(hdr); k++ {
			if !hasNewlineBetweenAdjacentTokens(hdr[k-1], hdr[k]) || !hasBalancedBracketsAndBraces(hdr[:k]) {
				continue
			}
			if isValidTopLevelNonBlockStmtHead(hdr[k:], mode) {
				pre := slices.Clone(hdr[:k])
				out = append(out, swallowedTopLevelStmtMatch{
					blankStart:    blankStart,
					preToks:       pre,
					nextStartTok:  hdr[k],
					canInsertSemi: isCompleteUnsemicolonedTopLevelDecl(pre, mode),
				})
				break
			}
		}
	}
	return out
}

func placeTopLevelOrBlockSemicolon(shadow []byte, pre []cst.Token, nextStart int) bool {
	if len(pre) == 0 || endsWithUnterminatedString(pre) {
		return false
	}
	return placeIntelSemicolon(shadow, pre[len(pre)-1].Span().End, nextStart)
}

func buildIntelTree(layout cursorTreeLayout, requireSyntax bool) *syntax.Tree {
	tree := layout.origTree
	if tree == nil {
		return nil
	}
	matches := findSwallowedLegalBlocks(tree.Root(), tree.Mode())
	topMatches := findSwallowedTopLevelStmts(tree.Root(), tree.Mode())
	if len(matches) == 0 && len(topMatches) == 0 {
		return tree
	}
	var buf bytes.Buffer
	buf.Grow(tree.Root().FullSpan().End)
	tree.Green().WriteTo(&buf)
	shadow := buf.Bytes()

	curTree := tree
	triedSemi := make(map[int]bool, len(matches)+len(topMatches))
	for range 36 {
		if len(matches) == 0 && len(topMatches) == 0 {
			break
		}
		changed := false
		curMode := curTree.Mode()
		handledStart := make(map[int]bool, len(topMatches)+len(matches))
		for _, tm := range topMatches {
			bStart := tm.blankStart
			nextStart := tm.nextStartTok.Span().Start
			blankEnd := max(bStart, min(nextStart, tm.nextStartTok.FullSpan().Start))
			if bStart < 0 || blankEnd <= bStart || nextStart > len(shadow) || handledStart[bStart] {
				continue
			}
			handledStart[bStart] = true
			if tm.canInsertSemi && !triedSemi[bStart] && len(tm.preToks) > 0 {
				triedSemi[bStart] = true
				if placeTopLevelOrBlockSemicolon(shadow, tm.preToks, nextStart) {
					changed = true
					continue
				}
			}
			for j := bStart; j < blankEnd; j++ {
				if shadow[j] != '\n' {
					shadow[j] = ' '
					changed = true
				}
			}
		}
		for _, m := range matches {
			bStart := m.blankStart
			blkStart := m.blkStartTok.Span().Start
			blankEnd := max(bStart, min(blkStart, m.blkStartTok.FullSpan().Start))
			if bStart < 0 || blankEnd <= bStart || blkStart > len(shadow) || handledStart[bStart] {
				continue
			}
			handledStart[bStart] = true
			canSemi := len(m.preHeaderToks) > 0 && hasBalancedDelimiters(m.preHeaderToks)
			if canSemi && m.parentKind == cst.KindFile {
				canSemi = isCompleteUnsemicolonedTopLevelDecl(m.preHeaderToks, curMode)
			}
			if canSemi && !triedSemi[bStart] {
				triedSemi[bStart] = true
				if placeTopLevelOrBlockSemicolon(shadow, m.preHeaderToks, blkStart) {
					changed = true
					continue
				}
			}
			for j := bStart; j < blankEnd; j++ {
				if shadow[j] != '\n' {
					shadow[j] = ' '
					changed = true
				}
			}
		}
		if !changed {
			break
		}
		curTree = syntax.Parse(shadow, syntax.Options{
			File:                    tree.File(),
			RequireSyntaxIdentifier: requireSyntax,
		})
		matches = findSwallowedLegalBlocks(curTree.Root(), curTree.Mode())
		topMatches = findSwallowedTopLevelStmts(curTree.Root(), curTree.Mode())
	}
	return curTree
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
			if idx < len(stmt) && stmt[idx].Kind() == token.KindIdent && isAnyImportModifier(stmt[idx].Text()) {
				if !isValidImportModifier(stmt[idx].Text(), mode) && hasNewlineBetweenAdjacentTokens(stmt[0], stmt[idx]) {
					return
				}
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
// literal-less recovered `syntax`/`edition` node into a single recovered token
// run so cross-newline stolen tokens are split back cleanly.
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
