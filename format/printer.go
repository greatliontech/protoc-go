package format

import (
	"bytes"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
)

// Options configures FormatWithOptions. Its zero value equals DefaultOptions().
type Options struct {
	// File names the virtual file path attached to ParseError diagnostics when
	// formatting syntactically invalid inputs.
	File string
}

// DefaultOptions returns the default zero-configuration formatter options.
func DefaultOptions() Options {
	return Options{}
}

// Format rewrites src into canonical .proto form, or returns a *ParseError
// wrapping ErrParse if src contains lexical or syntax errors.
func Format(src []byte) ([]byte, error) {
	return FormatWithOptions(src, Options{})
}

// FormatWithOptions rewrites src into canonical .proto form using opts.
func FormatWithOptions(src []byte, opts Options) ([]byte, error) {
	tree := syntax.Parse(src, syntax.Options{File: opts.File})
	return FormatTree(tree)
}

// FormatTree rewrites an already-parsed .proto syntax.Tree into canonical form,
// refusing nil, aggregate-only, or error-containing trees with *ParseError.
func FormatTree(tree *syntax.Tree) ([]byte, error) {
	if tree == nil || tree.Root().IsZero() {
		return nil, &ParseError{}
	}
	if tree.IsAggregate() {
		return nil, &ParseError{
			File:      tree.File(),
			LineIndex: tree.LineIndex(),
		}
	}
	if tree.HasErrors() {
		var errs []diag.Diagnostic
		for _, d := range tree.Diagnostics() {
			if d.Severity == diag.SeverityError {
				errs = append(errs, d)
			}
		}
		return nil, &ParseError{
			File:        tree.File(),
			Diagnostics: errs,
			LineIndex:   tree.LineIndex(),
		}
	}
	root := tree.Root()
	if root.Kind() != cst.KindFile || hasErrorOrNonProtoContent(root) {
		return nil, &ParseError{
			File:      tree.File(),
			LineIndex: tree.LineIndex(),
		}
	}

	p := newPrinter(root)
	p.relocate()
	p.extractPreamble()
	p.writeFile()
	return p.out.Bytes(), nil
}

func hasErrorOrNonProtoContent(root cst.Node) bool {
	for ch := range root.ChildNodes() {
		if ch.Kind() == cst.KindMessageField {
			return true
		}
	}
	if containsErrorNode(root) {
		return true
	}
	for tok := range root.Tokens() {
		for tr := range tok.Leading() {
			if tr.Kind() == token.TriviaLineComment && !strings.HasPrefix(tr.Text(), "//") {
				return true
			}
		}
		for tr := range tok.Trailing() {
			if tr.Kind() == token.TriviaLineComment && !strings.HasPrefix(tr.Text(), "//") {
				return true
			}
		}
	}
	return false
}

func containsErrorNode(n cst.Node) bool {
	if n.Kind() == cst.KindError || n.Kind() == cst.KindInvalid {
		return true
	}
	for ch := range n.ChildNodes() {
		if containsErrorNode(ch) {
			return true
		}
	}
	return false
}

type tokKey struct {
	start int
	kind  token.Kind
}

func keyOf(tok cst.Token) tokKey {
	return tokKey{start: tok.Span().Start, kind: tok.Kind()}
}

type comment struct {
	text string
	ws   string
}

type tokInfo struct {
	leading  []comment
	trailing []comment
	ws       string
}

type tokEntry struct {
	key  tokKey
	info tokInfo
}

func cmpTokKey(a, b tokKey) int {
	if a.start != b.start {
		if a.start < b.start {
			return -1
		}
		return 1
	}
	return int(a.kind) - int(b.kind)
}

type wsAccum struct {
	single   string
	buf      strings.Builder
	usingBuf bool
}

func (w *wsAccum) add(s string) {
	if s == "" {
		return
	}
	if !w.usingBuf {
		if w.single == "" {
			w.single = s
			return
		}
		w.buf.Reset()
		w.buf.WriteString(w.single)
		w.buf.WriteString(s)
		w.single = ""
		w.usingBuf = true
		return
	}
	w.buf.WriteString(s)
}

func (w *wsAccum) take() string {
	if w.usingBuf {
		s := w.buf.String()
		w.buf.Reset()
		w.usingBuf = false
		return s
	}
	s := w.single
	w.single = ""
	return s
}

type openerState struct {
	pending  bool
	indented bool
}

type printer struct {
	root         cst.Node
	eof          cst.Token
	tokens       []tokEntry
	tokCursor    int
	preamble     []comment
	out          bytes.Buffer
	level        int
	last         rune
	spaceWanted  bool
	inline       bool
	openers      []openerState
	closingDelta int
	prevIsOpener bool
	hasWritten   bool
	deferIndent  bool
	pending      []comment
}

func newPrinter(root cst.Node) *printer {
	fullLen := root.FullSpan().End
	tokCount := 0
	for range root.Tokens() {
		tokCount++
	}
	tokens := make([]tokEntry, 0, tokCount)
	var eof cst.Token
	carryWS := ""
	ordered := true

	var wsBuf wsAccum
	var trailWS wsAccum

	for tok := range root.Tokens() {
		wsBuf.add(carryWS)

		var leading []comment
		for tr := range tok.Leading() {
			switch tr.Kind() {
			case token.TriviaWhitespace, token.TriviaNewline:
				wsBuf.add(tr.Text())
			case token.TriviaLineComment, token.TriviaBlockComment:
				leading = append(leading, comment{
					text: normalizeCommentCRLF(tr.Text()),
					ws:   wsBuf.take(),
				})
			case token.TriviaBOM, token.TriviaInvalidControl:
				// Strip leading UTF-8 BOM. Invalid control runs already trigger
				// lexical error diagnostics gated by FormatTree.
			}
		}
		tokWS := wsBuf.take()

		var trailing []comment
		for tr := range tok.Trailing() {
			switch tr.Kind() {
			case token.TriviaWhitespace, token.TriviaNewline:
				trailWS.add(tr.Text())
			case token.TriviaLineComment, token.TriviaBlockComment:
				trailing = append(trailing, comment{
					text: normalizeCommentCRLF(tr.Text()),
					ws:   trailWS.take(),
				})
			}
		}
		carryWS = trailWS.take()

		k := keyOf(tok)
		if len(tokens) > 0 && cmpTokKey(tokens[len(tokens)-1].key, k) >= 0 {
			ordered = false
		}
		tokens = append(tokens, tokEntry{
			key: k,
			info: tokInfo{
				leading:  leading,
				trailing: trailing,
				ws:       tokWS,
			},
		})
		if tok.Kind() == token.KindEOF {
			eof = tok
		}
	}
	if !ordered {
		slices.SortFunc(tokens, func(a, b tokEntry) int {
			return cmpTokKey(a.key, b.key)
		})
	}

	p := &printer{
		root:   root,
		eof:    eof,
		tokens: tokens,
	}
	p.out.Grow(fullLen + 64)
	return p
}

func normalizeCommentCRLF(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimRight(s, "\r")
	return strings.ReplaceAll(s, "\r", " ")
}

func newlines(s string) int {
	return strings.Count(s, "\n")
}

func (p *printer) findTokIdx(k tokKey) int {
	n := len(p.tokens)
	if p.tokCursor >= 0 && p.tokCursor < n {
		if p.tokens[p.tokCursor].key == k {
			return p.tokCursor
		}
		if p.tokCursor+1 < n && p.tokens[p.tokCursor+1].key == k {
			p.tokCursor++
			return p.tokCursor
		}
	}
	idx, ok := slices.BinarySearchFunc(p.tokens, k, func(e tokEntry, target tokKey) int {
		return cmpTokKey(e.key, target)
	})
	if !ok {
		return -1
	}
	p.tokCursor = idx
	return idx
}

func (p *printer) info(tok cst.Token) tokInfo {
	if tok.IsZero() {
		return tokInfo{}
	}
	idx := p.findTokIdx(keyOf(tok))
	if idx < 0 {
		return tokInfo{}
	}
	return p.tokens[idx].info
}

func (p *printer) setLeading(tok cst.Token, cs []comment) {
	if idx := p.findTokIdx(keyOf(tok)); idx >= 0 {
		p.tokens[idx].info.leading = cs
	}
}

func (p *printer) setTrailing(tok cst.Token, cs []comment) {
	if idx := p.findTokIdx(keyOf(tok)); idx >= 0 {
		p.tokens[idx].info.trailing = cs
	}
}

func (p *printer) setWS(tok cst.Token, ws string) {
	if idx := p.findTokIdx(keyOf(tok)); idx >= 0 {
		p.tokens[idx].info.ws = ws
	}
}

func (p *printer) moveSeparatorToToken(sep, target cst.Token) {
	if sep.IsZero() || target.IsZero() {
		return
	}
	si := p.info(sep)
	if len(si.leading) == 0 && len(si.trailing) == 0 {
		return
	}
	ti := p.info(target)
	moved := make([]comment, 0, len(si.leading)+len(si.trailing))
	moved = append(moved, si.leading...)
	moved = append(moved, si.trailing...)
	// If sep had no leading comments of its own, any whitespace preceding sep
	// (`si.ws`) now sits directly before sep's first trailing comment.
	if len(si.leading) == 0 && len(moved) > 0 && si.ws != "" && moved[0].ws == "" {
		moved[0].ws = " "
	}
	merged := make([]comment, 0, len(ti.trailing)+len(moved))
	merged = append(merged, ti.trailing...)
	merged = append(merged, moved...)
	p.setTrailing(target, merged)
	p.setLeading(sep, nil)
	p.setTrailing(sep, nil)
}

func (p *printer) moveSeparator(sep cst.Token, targetElem cst.Element) {
	last, ok := targetElem.LastToken()
	if !ok {
		return
	}
	p.moveSeparatorToToken(sep, last)
}

func (p *printer) relocate() {
	p.relocateMinusTokens(p.root)

	var walkScope func(container cst.Node, closer cst.Token)
	walkScope = func(container cst.Node, closer cst.Token) {
		var carried []comment
		carryGap := false

		flushCarried := func(target cst.Token) {
			if len(carried) == 0 && !carryGap {
				return
			}
			if target.IsZero() {
				carried = nil
				carryGap = false
				return
			}
			ti := p.info(target)
			if len(ti.leading) > 0 {
				own := slices.Clone(ti.leading)
				if carryGap && newlines(own[0].ws) <= 1 {
					own[0].ws = "\n\n"
				}
				merged := make([]comment, 0, len(carried)+len(own))
				merged = append(merged, carried...)
				merged = append(merged, own...)
				p.setLeading(target, merged)
			} else {
				if carryGap && newlines(ti.ws) <= 1 {
					p.setWS(target, "\n\n")
				}
				if len(carried) > 0 {
					p.setLeading(target, carried)
				}
			}
			carried = nil
			carryGap = false
		}

		for d := range container.ChildNodes() {
			if ed, ok := syntax.CastEmptyDecl(d); ok {
				if semi, ok := ed.Semicolon(); ok {
					si := p.info(semi)
					for _, c := range si.leading {
						if carryGap && newlines(c.ws) <= 1 {
							c.ws = "\n\n"
						}
						carryGap = false
						carried = append(carried, c)
					}
					if newlines(si.ws) > 1 {
						carryGap = true
					}
					for _, c := range si.trailing {
						if carryGap && newlines(c.ws) <= 1 {
							c.ws = "\n\n"
						}
						carryGap = false
						carried = append(carried, c)
					}
				}
				continue
			}

			if first, ok := d.FirstToken(); ok {
				flushCarried(first)
			}
			if bodyCloser, hasBody := scopeCloser(d); hasBody {
				walkScope(d, bodyCloser)
			}
		}
		flushCarried(closer)
	}

	walkScope(p.root, p.eof)
}

func scopeCloser(n cst.Node) (cst.Token, bool) {
	switch n.Kind() {
	case cst.KindMessageDecl:
		v, _ := syntax.CastMessageDecl(n)
		return v.RBrace()
	case cst.KindGroupDecl:
		v, _ := syntax.CastGroupDecl(n)
		return v.RBrace()
	case cst.KindEnumDecl:
		v, _ := syntax.CastEnumDecl(n)
		return v.RBrace()
	case cst.KindServiceDecl:
		v, _ := syntax.CastServiceDecl(n)
		return v.RBrace()
	case cst.KindOneofDecl:
		v, _ := syntax.CastOneofDecl(n)
		return v.RBrace()
	case cst.KindExtendDecl:
		v, _ := syntax.CastExtendDecl(n)
		return v.RBrace()
	case cst.KindMethodDecl:
		v, _ := syntax.CastMethodDecl(n)
		if _, hasBrace := v.LBrace(); !hasBrace {
			return cst.Token{}, false
		}
		return v.RBrace()
	default:
		return cst.Token{}, false
	}
}

func (p *printer) relocateMinusTokens(n cst.Node) {
	if n.Kind() == cst.KindOptionDecl || n.Kind() == cst.KindOptionAssign {
		var eqTok, minusTok cst.Token
		sawEq := false
		sawMsg := false
		for el := range n.Children() {
			if tok, ok := el.AsToken(); ok {
				if !sawEq && tok.Kind() == token.KindSymbol && tok.Text() == "=" {
					eqTok = tok
					sawEq = true
					continue
				}
				if sawEq && minusTok.IsZero() && tok.Kind() == token.KindSymbol && tok.Text() == "-" {
					minusTok = tok
				}
				continue
			}
			if nd, ok := el.AsNode(); ok && sawEq && nd.Kind() == cst.KindMessageLiteral {
				sawMsg = true
				break
			}
		}
		if sawMsg && !minusTok.IsZero() && !eqTok.IsZero() {
			p.moveSeparatorToToken(minusTok, eqTok)
		}
	}
	for ch := range n.ChildNodes() {
		p.relocateMinusTokens(ch)
	}
}

// extractPreamble detaches any top-of-file comment paragraphs preceding the
// last blank line before the file's first non-empty declaration so header
// hoisting or import sorting never displaces file license/overview comments.
func (p *printer) extractPreamble() {
	var firstDecl cst.Node
	for ch := range p.root.ChildNodes() {
		if ch.Kind() == cst.KindEmptyDecl {
			continue
		}
		firstDecl = ch
		break
	}
	if firstDecl.IsZero() {
		return
	}
	firstTok, ok := firstDecl.FirstToken()
	if !ok {
		return
	}
	ti := p.info(firstTok)
	if len(ti.leading) == 0 {
		return
	}
	if newlines(ti.ws) > 1 {
		pre := slices.Clone(ti.leading)
		pre[0].ws = ""
		p.preamble = pre
		p.setLeading(firstTok, nil)
		p.setWS(firstTok, "\n")
		return
	}
	for j := len(ti.leading) - 1; j >= 1; j-- {
		if newlines(ti.leading[j].ws) > 1 {
			pre := slices.Clone(ti.leading[:j])
			pre[0].ws = ""
			rem := slices.Clone(ti.leading[j:])
			rem[0].ws = "\n"
			p.preamble = pre
			p.setLeading(firstTok, rem)
			return
		}
	}
}

func isOpenerRune(r rune) bool {
	return r == '{' || r == '[' || r == '<' || r == '('
}

func isBodyOpenerText(s string) bool {
	return s == "{" || s == "[" || s == "<"
}

func isCloserText(s string) bool {
	return s == "}" || s == "]" || s == ">" || s == ")"
}

func (p *printer) pushDelimiter(s string) {
	if len(s) != 1 {
		return
	}
	r := rune(s[0])
	if isOpenerRune(r) {
		p.openers = append(p.openers, openerState{pending: true})
		return
	}
	if isCloserText(s) && len(p.openers) > 0 {
		top := p.openers[len(p.openers)-1]
		p.openers = p.openers[:len(p.openers)-1]
		if top.indented {
			p.closingDelta++
		}
	}
}

const indentSpaces = "                                                                "

func (p *printer) text(s string) {
	if p.deferIndent && s != "" {
		p.deferIndent = false
		if s != "\n" {
			p.spaceWanted = false
			p.indent(false)
		}
	}
	if p.spaceWanted {
		p.spaceWanted = false
		first, _ := utf8.DecodeRuneInString(s)
		after, before := "\x00 \t\n", "\n;,"
		if p.inline {
			after, before = "\x00 \t\n<[{(", "\n;,)]}>"
		}
		if !strings.ContainsRune(after, p.last) && !strings.ContainsRune(before, first) {
			p.out.WriteByte(' ')
		}
	}
	if s == "" {
		return
	}
	p.last, _ = utf8.DecodeLastRuneInString(s)
	p.hasWritten = true
	p.out.WriteString(s)
}

func (p *printer) line(s string) {
	if strings.TrimSpace(s) != "" {
		p.indent(false)
		p.text(s)
	} else {
		p.deferIndent = false
		if p.last == 0 {
			return
		}
	}
	p.text("\n")

	if p.closingDelta > 0 {
		p.level = max(0, p.level-p.closingDelta)
		p.closingDelta = 0
	}
	hasPending := false
	topPendingIdx := -1
	for i := range p.openers {
		if p.openers[i].pending {
			p.openers[i].pending = false
			hasPending = true
			topPendingIdx = i
		}
	}
	if hasPending {
		p.openers[topPendingIdx].indented = true
		p.level++
	}
}

func (p *printer) space() {
	p.spaceWanted = true
}

func (p *printer) indent(isCloser bool) {
	p.deferIndent = false
	if p.last != '\n' {
		return
	}
	lvl := p.level - p.closingDelta
	if isCloser && len(p.openers) > 0 && p.openers[len(p.openers)-1].indented {
		lvl--
	}
	if lvl <= 0 {
		return
	}
	if n := lvl * 2; n <= len(indentSpaces) {
		p.text(indentSpaces[:n])
		return
	}
	p.text(strings.Repeat("  ", lvl))
}

func (p *printer) hasLeadingOrPending(tok cst.Token) bool {
	return len(p.pending) > 0 || len(p.info(tok).leading) > 0
}

// blankLineOpens reports whether a blank line precedes tok's effective first
// leading comment (accounting for deferred pending comments) or tok itself.
func (p *printer) blankLineOpens(tok cst.Token) bool {
	if len(p.pending) > 0 {
		return newlines(p.pending[0].ws) > 1
	}
	ti := p.info(tok)
	if len(ti.leading) > 0 {
		return newlines(ti.leading[0].ws) > 1
	}
	return newlines(ti.ws) > 1
}

func (p *printer) ensureBlankLineBefore(tok cst.Token) {
	if p.hasWritten && !p.blankLineOpens(tok) {
		p.line("")
	}
}

func (p *printer) takeLeadingWithPending(ti tokInfo) []comment {
	if len(p.pending) == 0 {
		return ti.leading
	}
	pend := p.pending
	p.pending = nil
	if len(ti.leading) == 0 {
		return pend
	}
	merged := make([]comment, 0, len(pend)+len(ti.leading))
	merged = append(merged, pend...)
	merged = append(merged, ti.leading...)
	return merged
}

func (p *printer) nodeHasComments(n cst.Node) bool {
	for tok := range n.Tokens() {
		ti := p.info(tok)
		if len(ti.leading) > 0 || len(ti.trailing) > 0 {
			return true
		}
	}
	return false
}

func (p *printer) hasInteriorComments(n cst.Node) bool {
	hasPrev := false
	prevHasTrailing := false
	for tok := range n.Tokens() {
		if tok.Kind() == token.KindEOF {
			continue
		}
		ti := p.info(tok)
		if hasPrev && (prevHasTrailing || len(ti.leading) > 0) {
			return true
		}
		hasPrev = true
		prevHasTrailing = len(ti.trailing) > 0
	}
	return false
}

func (p *printer) emitToken(tok cst.Token, displayOverride string, trackDelim bool) {
	s := tok.Text()
	if displayOverride != "" {
		s = displayOverride
	}
	if trackDelim && tok.Kind() == token.KindSymbol {
		p.pushDelimiter(s)
	}
	p.text(s)
}

func (p *printer) setPrevToken(tok cst.Token, displayOverride string, trackDelim bool) {
	if !trackDelim {
		p.prevIsOpener = false
		return
	}
	s := tok.Text()
	if displayOverride != "" {
		s = displayOverride
	}
	p.prevIsOpener = tok.Kind() == token.KindSymbol && isBodyOpenerText(s)
}

func (p *printer) openToken(tok cst.Token, ignoreBlank bool) {
	p.openTokenWithMode(tok, "", false, ignoreBlank, true)
}

func (p *printer) openScalarToken(tok cst.Token, compact, ignoreBlank bool) {
	p.openTokenWithMode(tok, "", compact, ignoreBlank, false)
}

func (p *printer) openTokenMaybeCompact(tok cst.Token, displayOverride string, compact, ignoreBlank bool) {
	p.openTokenWithMode(tok, displayOverride, compact, ignoreBlank, true)
}

func (p *printer) openTokenWithMode(tok cst.Token, displayOverride string, compact, ignoreBlank, trackDelim bool) {
	defer p.setPrevToken(tok, displayOverride, trackDelim)

	ti := p.info(tok)
	leading := p.takeLeadingWithPending(ti)
	blank := newlines(ti.ws) > 1
	tight := compact || p.prevIsOpener
	if ignoreBlank {
		blank = false
	}
	if len(leading) > 0 {
		p.ownLinesMaybeCompact(leading, compact)
		if !compact && blank {
			p.line("")
		}
	} else if !tight && blank {
		p.line("")
	}
	s := tok.Text()
	if displayOverride != "" {
		s = displayOverride
	}
	p.indent(trackDelim && tok.Kind() == token.KindSymbol && isCloserText(s))
	p.emitToken(tok, displayOverride, trackDelim)
	p.inlineComments(ti.trailing)
}

func (p *printer) withinToken(tok cst.Token) {
	p.withinTokenWithText(tok, "")
}

func (p *printer) withinTokenWithText(tok cst.Token, displayOverride string) {
	prevInline := p.inline
	p.inline = true
	defer func() { p.inline = prevInline }()
	defer p.setPrevToken(tok, displayOverride, true)

	ti := p.info(tok)
	wantSpace := p.spaceWanted
	p.spaceWanted = false
	p.leadIn(ti)
	if wantSpace {
		p.space()
	}
	p.emitToken(tok, displayOverride, true)
	p.inlineComments(ti.trailing)
}

func (p *printer) withinScalarToken(tok cst.Token) {
	prevInline := p.inline
	defer func() { p.inline = prevInline }()
	defer p.setPrevToken(tok, "", false)

	ti := p.info(tok)
	wantSpace := p.spaceWanted
	p.spaceWanted = false
	p.leadIn(ti)
	p.inline = false
	if wantSpace {
		p.space()
	}
	p.emitToken(tok, "", false)
	p.inlineComments(ti.trailing)
}

func (p *printer) leadIn(ti tokInfo) {
	if len(ti.leading) > 0 {
		p.inlineComments(ti.leading)
	}
}

func (p *printer) closeToken(tok cst.Token, displayOverride string, tight bool) {
	p.closerToken(tok, displayOverride, tight, true)
}

func (p *printer) closeInlineToken(tok cst.Token, displayOverride string, tight bool) {
	p.closerToken(tok, displayOverride, tight, false)
}

func (p *printer) closerToken(tok cst.Token, displayOverride string, tight, ends bool) {
	defer p.setPrevToken(tok, displayOverride, true)

	ti := p.info(tok)
	s := tok.Text()
	if displayOverride != "" {
		s = displayOverride
	}
	if tight {
		wantSpace := p.spaceWanted
		p.spaceWanted = false
		p.leadIn(ti)
		if wantSpace {
			p.space()
		}
	} else {
		leading := p.takeLeadingWithPending(ti)
		p.ownLines(leading)
		p.indent(tok.Kind() == token.KindSymbol && isCloserText(s))
	}
	p.emitToken(tok, displayOverride, true)
	if ends {
		p.endComments(ti.trailing)
	} else {
		p.inlineComments(ti.trailing)
	}
}

func (p *printer) entryScalarToken(tok cst.Token, compact bool) {
	defer p.setPrevToken(tok, "", false)

	ti := p.info(tok)
	leading := p.takeLeadingWithPending(ti)
	blank := newlines(ti.ws) > 1
	tight := compact || p.prevIsOpener
	if len(leading) > 0 {
		p.ownLinesMaybeCompact(leading, compact)
		if !compact && blank {
			p.line("")
		}
	} else if !tight && blank {
		p.line("")
	}
	p.indent(false)
	p.emitToken(tok, "", false)
	p.endComments(ti.trailing)
}

func (p *printer) endToken(tok cst.Token) {
	p.endTokenWithText(tok, "")
}

func (p *printer) endTokenWithText(tok cst.Token, displayOverride string) {
	defer p.setPrevToken(tok, displayOverride, true)

	ti := p.info(tok)
	wantSpace := p.spaceWanted
	p.spaceWanted = false
	p.leadIn(ti)
	if wantSpace {
		p.space()
	}
	p.emitToken(tok, displayOverride, true)
	p.endComments(ti.trailing)
}

func (p *printer) endScalarToken(tok cst.Token) {
	prevInline := p.inline
	defer func() { p.inline = prevInline }()
	defer p.setPrevToken(tok, "", false)

	ti := p.info(tok)
	wantSpace := p.spaceWanted
	p.spaceWanted = false
	p.leadIn(ti)
	p.inline = false
	if wantSpace {
		p.space()
	}
	p.emitToken(tok, "", false)
	p.endComments(ti.trailing)
}

func (p *printer) openerLine(tok cst.Token, displayOverride string) {
	defer p.setPrevToken(tok, displayOverride, true)

	ti := p.info(tok)
	wantSpace := p.spaceWanted
	p.spaceWanted = false
	p.leadIn(ti)
	if wantSpace {
		p.space()
	}
	p.emitToken(tok, displayOverride, true)
	if len(ti.trailing) > 0 {
		p.endComments(ti.trailing)
	} else {
		p.line("")
	}
}

func (p *printer) openerOwnLine(tok cst.Token, displayOverride string) {
	defer p.setPrevToken(tok, displayOverride, true)

	ti := p.info(tok)
	leading := p.takeLeadingWithPending(ti)
	blank := newlines(ti.ws) > 1
	tight := p.prevIsOpener
	if len(leading) > 0 {
		p.ownLines(leading)
		if blank {
			p.line("")
		}
	} else if !tight && blank {
		p.line("")
	}
	p.indent(false)
	p.emitToken(tok, displayOverride, true)
	if len(ti.trailing) > 0 {
		p.endComments(ti.trailing)
	} else {
		p.line("")
	}
}

func (p *printer) ownLines(cs []comment) {
	p.ownLinesMaybeCompact(cs, false)
}

func (p *printer) ownLinesMaybeCompact(cs []comment, compact bool) {
	tight := compact || p.prevIsOpener
	for _, c := range cs {
		if !compact && !tight && newlines(c.ws) > 1 {
			p.line("")
		}
		tight = false
		p.writeCommentBlock(c.text)
		p.text("\n")
	}
}

func (p *printer) inlineComments(cs []comment) {
	if len(cs) == 0 {
		return
	}
	prevInline := p.inline
	p.inline = true
	defer func() { p.inline = prevInline }()
	for k, c := range cs {
		if k > 0 || c.ws != "" || p.last == ';' || p.last == '}' {
			p.space()
		}
		text := c.text
		if strings.HasPrefix(text, "//") {
			body := strings.TrimSpace(strings.TrimPrefix(text, "//"))
			if strings.Contains(body, "*/") || strings.Contains(body, "/*") || isDirectiveLineComment(body) {
				p.text(strings.TrimSpace(text))
				p.line("")
				p.deferIndent = true
				continue
			}
			if body == "" {
				text = "/* */"
			} else {
				text = "/* " + body + " */"
			}
		} else {
			lines := strings.Split(text, "\n")
			for j := range lines {
				lines[j] = strings.TrimSpace(lines[j])
			}
			text = strings.Join(lines, " ")
		}
		p.text(text)
	}
}

func (p *printer) endComments(cs []comment) {
	prevInline := p.inline
	p.inline = false
	defer func() { p.inline = prevInline }()

	if len(cs) > 0 {
		p.space()
		p.writeCommentBlock(cs[0].text)
	}
	p.line("")
	if len(cs) > 1 {
		p.pending = append(p.pending, cs[1:]...)
	}
}

// isDirectiveLineComment reports whether the trimmed body of a // comment
// starts with a tool-directive token of two or more colon-separated segments
// (such as "pb:ignore", "buf:lint:ignore", "protolint:disable", or a malformed
// single-trailing-colon variant "pb:ignore:"): segment 0 matches
// [A-Za-z][A-Za-z0-9_-]*, each subsequent segment matches
// [A-Za-z0-9_][A-Za-z0-9_-]*, and at most one trailing ':' is allowed.
// Converting such comments into /* ... */ block comments breaks line-comment
// directive parsers, so the printer preserves them as // comments.
func isDirectiveLineComment(body string) bool {
	if body == "" {
		return false
	}
	tok := body
	if i := strings.IndexFunc(body, unicode.IsSpace); i >= 0 {
		tok = body[:i]
	}
	tok = strings.TrimSuffix(tok, ":")
	segIdx := 0
	for {
		colon := strings.IndexByte(tok, ':')
		seg := tok
		if colon >= 0 {
			seg = tok[:colon]
		}
		if len(seg) == 0 {
			return false
		}
		if segIdx == 0 {
			if !isASCIIAlpha(seg[0]) {
				return false
			}
		} else if !isASCIIAlphaNum(seg[0]) && seg[0] != '_' {
			return false
		}
		for i := 1; i < len(seg); i++ {
			if !isDirectiveIdentByte(seg[i]) {
				return false
			}
		}
		segIdx++
		if colon < 0 {
			break
		}
		tok = tok[colon+1:]
	}
	return segIdx >= 2
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isASCIIAlphaNum(b byte) bool {
	return isASCIIAlpha(b) || (b >= '0' && b <= '9')
}

func isDirectiveIdentByte(b byte) bool {
	return isASCIIAlphaNum(b) || b == '_' || b == '-'
}

func (p *printer) writeCommentBlock(text string) {
	if !strings.HasPrefix(text, "/*") || newlines(text) == 0 {
		p.indent(false)
		p.text(strings.TrimSpace(text))
		return
	}
	lines := strings.Split(text, "\n")
	least := -1
	prefix := ""
	for j := 1; j < len(lines); j++ {
		if n, ok := commentIndentation(lines[j]); ok && (least == -1 || n < least) {
			least = n
		}
		if j > 1 && prefix == "" {
			continue
		}
		l := strings.TrimSpace(lines[j])
		if l == "*/" {
			continue
		}
		var lp string
		if l != "" {
			r, width := utf8.DecodeRuneInString(l)
			if r != utf8.RuneError && !unicode.IsLetter(r) && !unicode.IsNumber(r) {
				lp = l[:width]
			}
		}
		if j == 1 {
			prefix = lp
		} else if lp != prefix {
			prefix = ""
		}
	}
	if least < 0 {
		least = 0
	}
	for j, l := range lines {
		trimmed := strings.TrimSpace(l)
		if trimmed == "" || trimmed == "*/" || prefix != "" {
			l = trimmed
		} else {
			l = strings.TrimRightFunc(unindentColumns(l, least), unicode.IsSpace)
		}
		if j > 0 && l != "*/" {
			if prefix == "" {
				l = "   " + l
			} else {
				l = " " + l
			}
		}
		if l == "*/" && prefix == "*" {
			l = " " + l
		}
		if j != len(lines)-1 {
			p.line(l)
		} else {
			p.indent(false)
			p.text(l)
		}
	}
}

func commentIndentation(s string) (int, bool) {
	if strings.TrimSpace(s) == "*/" {
		return 0, false
	}
	n := 0
	for _, r := range s {
		switch r {
		case ' ':
			n++
		case '\t':
			n += 8 - n%8
		default:
			return n, true
		}
	}
	return 0, false
}

func unindentColumns(s string, n int) string {
	col := 0
	for k, r := range s {
		if col == n {
			return s[k:]
		}
		if col > n {
			return strings.Repeat(" ", col-n) + s[k:]
		}
		switch r {
		case ' ':
			col++
		case '\t':
			col += 8 - col%8
		default:
			return s[k:]
		}
	}
	return ""
}
