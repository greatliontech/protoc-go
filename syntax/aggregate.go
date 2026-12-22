package syntax

import (
	"fmt"
	"strings"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/token"
)

// ParseAggregate parses a standalone Protocol Buffers textformat message body
// (such as an `edition_defaults` textproto string, where `#` line comments and
// `1.0f` float suffixes are valid) into a lossless KindFile CST containing
// KindMessageField children.
func ParseAggregate(src []byte, opts Options) *Tree {
	p := newParser(src, opts, token.ModeTextFormat)
	p.b.StartNode(cst.KindFile)

	p.parseAggregateFieldList("", 0)

	for !p.atEOF() {
		p.b.StartNode(cst.KindError)
		for !p.atEOF() {
			p.bump()
		}
		p.b.FinishNode()
	}

	p.b.AddToken(p.cur) // terminal KindEOF
	green := p.b.FinishRoot()
	return &Tree{
		file:        opts.File,
		mode:        ModeImplicitProto2,
		isAggregate: true,
		green:       green,
		root:        cst.NewRoot(green),
		lineIndex:   span.NewLineIndex(src),
		diags:       p.bag.Sorted(),
	}
}

// parseEmbeddedMessageLiteral parses an outer `{ ... }` aggregate option value
// inside a .proto file, guaranteeing strict `{` / `}` brace balance so inner
// textformat syntax errors never corrupt surrounding .proto declarations.
func (p *parser) parseEmbeddedMessageLiteral() bool {
	mMark := p.b.Mark()
	p.bump() // outer "{"

	p.parseAggregateFieldList("}", 1)

	if p.atSymbol("}") {
		p.bump()
		p.b.StartNodeAt(mMark, cst.KindMessageLiteral)
		p.b.FinishNode()
		return true
	}

	// Unclosed outer '{' reached EOF: emit outer .proto syntax error.
	p.errorCurrent(CodeUnterminatedAggregate, "Unexpected end of stream while parsing aggregate value.")
	p.b.StartNodeAt(mMark, cst.KindMessageLiteral)
	p.b.FinishNode()
	return false
}

// parseNestedMessageLiteral parses an interior `{ ... }` or `< ... >` message
// literal inside an aggregate value, respecting outerBraceDepth so an unclosed
// `<` inside `{ < ... };` stops before the outer closing `}` of the .proto
// option block.
func (p *parser) parseNestedMessageLiteral(outerBraceDepth int) bool {
	if p.aggDepth >= maxAggregateDepth {
		p.errorCurrent(
			CodeAggregateRecursionLimit,
			fmt.Sprintf("Message is too deep, the parser exceeded the configured recursion limit of %d.", maxAggregateDepth),
		)
		p.skipBalancedAggregateSubtree(outerBraceDepth)
		return false
	}
	p.aggDepth++
	defer func() { p.aggDepth-- }()

	mMark := p.b.Mark()
	closeSym := "}"
	nextBraceDepth := outerBraceDepth
	if p.atSymbol("<") {
		closeSym = ">"
		p.bump()
	} else {
		p.bump() // "{"
		nextBraceDepth = outerBraceDepth + 1
	}

	p.parseAggregateFieldList(closeSym, nextBraceDepth)

	if p.atSymbol(closeSym) {
		p.bump()
		p.b.StartNodeAt(mMark, cst.KindMessageLiteral)
		p.b.FinishNode()
		return true
	}

	if closeSym == "}" && p.atEOF() && p.lexMode == token.ModeProto {
		// Propagate EOF so outer parseEmbeddedMessageLiteral reports
		// CodeUnterminatedAggregate once.
		p.b.StartNodeAt(mMark, cst.KindMessageLiteral)
		p.b.FinishNode()
		return false
	}

	p.errorCurrent(CodeAggregateSyntax, fmt.Sprintf("Expected %q, found %q.", closeSym, p.curDisplayText()))
	p.b.StartNodeAt(mMark, cst.KindMessageLiteral)
	p.b.FinishNode()
	return false
}

func (p *parser) parseAggregateFieldList(closeSym string, outerBraceDepth int) {
	for !p.atEOF() {
		if closeSym != "" && p.atSymbol(closeSym) {
			return
		}
		// Never eat the enclosing .proto option's closing '}' when recovering an
		// unclosed '<...>' block!
		if outerBraceDepth > 0 && p.atSymbol("}") && closeSym != "}" {
			return
		}

		before := p.tokenCount
		if !p.parseMessageField(closeSym, outerBraceDepth) {
			if p.tokenCount == before || !(p.cur.Kind == token.KindIdent || p.atSymbol("[")) {
				p.recoverAggregateField(closeSym, outerBraceDepth, before)
			}
		} else if p.tokenCount == before {
			p.recoverAggregateField(closeSym, outerBraceDepth, before)
		}
	}
}

func (p *parser) recoverAggregateField(closeSym string, outerBraceDepth int, before int) {
	if p.atEOF() {
		return
	}
	if closeSym != "" && p.atSymbol(closeSym) {
		return
	}
	if outerBraceDepth > 0 && p.atSymbol("}") {
		return
	}
	cp := p.b.Mark()
	skipped := 0
	for !p.atEOF() {
		if closeSym != "" && p.atSymbol(closeSym) {
			break
		}
		if outerBraceDepth > 0 && p.atSymbol("}") {
			break
		}
		if p.atSymbol("{") {
			p.skipBalancedBracesInAggregate()
			skipped++
			break
		}
		if p.atSymbol(",") || p.atSymbol(";") {
			p.bump()
			skipped++
			break
		}
		// If we already skipped tokens and see a fresh field starter (`ident` or `[`),
		// stop so the next field can parse cleanly.
		if skipped > 0 && (p.cur.Kind == token.KindIdent || p.atSymbol("[")) {
			break
		}
		p.bump()
		skipped++
	}
	if skipped == 0 && p.tokenCount == before && !p.atEOF() {
		if !(outerBraceDepth > 0 && p.atSymbol("}")) && !(closeSym != "" && p.atSymbol(closeSym)) {
			p.bump()
			skipped++
		}
	}
	if skipped > 0 {
		p.b.StartNodeAt(cp, cst.KindError)
		p.b.FinishNode()
	}
}

func (p *parser) skipBalancedBracesInAggregate() {
	depth := 1
	p.bump() // "{"
	for !p.atEOF() && depth > 0 {
		if p.atSymbol("{") {
			depth++
		} else if p.atSymbol("}") {
			depth--
		}
		p.bump()
	}
}

func (p *parser) skipBalancedAggregateSubtree(outerBraceDepth int) {
	cp := p.b.Mark()
	if p.atSymbol("{") {
		p.skipBalancedBracesInAggregate()
	} else if p.atSymbol("<") || p.atSymbol("[") {
		open := p.curText()
		closeTok := ">"
		if open == "[" {
			closeTok = "]"
		}
		depth := 1
		braceDepth := 0
		p.bump()
		for !p.atEOF() && depth > 0 {
			if outerBraceDepth > 0 && braceDepth == 0 && p.atSymbol("}") {
				break
			}
			if p.atSymbol("{") {
				braceDepth++
			} else if p.atSymbol("}") && braceDepth > 0 {
				braceDepth--
			} else if p.atSymbol(open) {
				depth++
			} else if p.atSymbol(closeTok) {
				depth--
			}
			p.bump()
		}
	} else if !p.atEOF() {
		p.bump()
	}
	p.b.StartNodeAt(cp, cst.KindError)
	p.b.FinishNode()
}

func (p *parser) parseMessageField(closeSym string, outerBraceDepth int) bool {
	fMark := p.b.Mark()
	isAnyURL, ok := p.parseMessageFieldName(outerBraceDepth)
	if !ok {
		return false
	}

	hasColon := false
	if p.atSymbol(":") {
		hasColon = true
		p.bump()
	}

	if isAnyURL {
		// Expanded google.protobuf.Any `[domain/pkg.Type]` requires a `{ ... }`
		// or `< ... >` message literal (with optional ':').
		if !p.atSymbol("{") && !p.atSymbol("<") {
			p.errorCurrent(
				CodeAggregateSyntax,
				fmt.Sprintf("Expected \"{\" or \"<\", found %q.", p.curDisplayText()),
			)
			p.b.StartNodeAt(fMark, cst.KindMessageField)
			p.b.FinishNode()
			return false
		}
		valOK := p.parseNestedMessageLiteral(outerBraceDepth)
		if p.atSymbol(",") || p.atSymbol(";") {
			p.bump()
		}
		p.b.StartNodeAt(fMark, cst.KindMessageField)
		p.b.FinishNode()
		return valOK
	}

	if !hasColon {
		// Without ':', ONLY `{ ... }`, `< ... >`, or message-list `[{ ... }]`
		// (including empty `[]`) is syntactically valid!
		if !p.atSymbol("{") && !p.atSymbol("<") && !p.atSymbol("[") {
			p.errorCurrent(
				CodeAggregateSyntax,
				fmt.Sprintf("Expected \":\", found %q.", p.curDisplayText()),
			)
			p.b.StartNodeAt(fMark, cst.KindMessageField)
			p.b.FinishNode()
			return false
		}
	}

	valOK := p.parseAggregateValue(hasColon, outerBraceDepth)
	if p.atSymbol(",") || p.atSymbol(";") {
		p.bump()
	}
	_ = closeSym
	p.b.StartNodeAt(fMark, cst.KindMessageField)
	p.b.FinishNode()
	return valOK
}

// parseMessageFieldName parses `ident` or `[ ... ]` (scanning the bracketed
// body in URL-character mode so domains, slashes, percent-escapes, and numeric
// domain segments like `sub.1.com` are tokenized identically to textformat).
func (p *parser) parseMessageFieldName(outerBraceDepth int) (isAnyURL bool, ok bool) {
	if p.cur.Kind == token.KindIdent {
		nMark := p.b.Mark()
		p.bump()
		p.b.StartNodeAt(nMark, cst.KindMessageFieldName)
		p.b.FinishNode()
		return false, true
	}

	if p.atSymbol("[") {
		nMark := p.b.Mark()
		openSpan := p.cur.Span
		// Because lookahead past '[' is never buffered inside aggregate fields,
		// p.peekQueue is guaranteed empty and p.lex is positioned immediately
		// after '[' (and its trailing trivia).
		if len(p.peekQueue) != 0 {
			panic("syntax: non-empty lookahead queue before URL token scan")
		}
		p.addCurToken()
		p.cur = p.lex.NextURLToken()

		var sb strings.Builder
		for p.cur.Kind == token.KindURLChars {
			gt := p.addCurToken()
			sb.WriteString(gt.Text())
			p.cur = p.lex.NextURLToken()
		}

		if !p.atSymbol("]") {
			p.errorCurrent(CodeAggregateSyntax, fmt.Sprintf("Expected \"]\", found %q.", p.curDisplayText()))
			// Recover up to ']' (without eating an enclosing '}' at outerBraceDepth),
			// wrapping skipped tokens in KindError and switching back to standard mode.
			errMark := p.b.Mark()
			for !p.atEOF() && !p.atSymbol("]") && !(outerBraceDepth > 0 && p.atSymbol("}")) {
				p.addCurToken()
				p.cur = p.lex.NextURLToken()
			}
			p.finishNonEmpty(errMark, cst.KindError)
			if p.atSymbol("]") {
				p.addCurToken()
				p.cur = p.lex.Next()
			} else if p.atEOF() {
				// Keep cur at EOF.
			} else {
				// Stopped at '}': cur is already a 1-byte KindSymbol("}"), which
				// has identical representation in URL and standard modes!
			}
			p.b.StartNodeAt(nMark, cst.KindMessageFieldName)
			p.b.FinishNode()
			return false, false
		}

		closeSpan := p.cur.Span
		// Consume ']' and resume standard token scanning for the token after ']'.
		p.addCurToken()
		p.cur = p.lex.Next()

		p.b.StartNodeAt(nMark, cst.KindMessageFieldName)
		p.b.FinishNode()

		rawURL := sb.String()
		fullSpan := span.Span{Start: openSpan.Start, End: closeSpan.End}
		hasSlash, valid := p.validateBracketedFieldName(fullSpan, rawURL)
		return hasSlash, valid
	}

	p.errorCurrent(CodeAggregateSyntax, fmt.Sprintf("Expected identifier, got: %s", p.curDisplayText()))
	return false, false
}

func (p *parser) validateBracketedFieldName(sp span.Span, text string) (hasSlash bool, ok bool) {
	lastSlash := strings.LastIndexByte(text, '/')
	var urlPrefix, fullTypeName string
	if lastSlash < 0 {
		fullTypeName = text
	} else {
		hasSlash = true
		urlPrefix = text[:lastSlash+1]
		fullTypeName = text[lastSlash+1:]
		if urlPrefix == "/" {
			p.errorAt(sp, CodeAggregateInvalidTypeURL, "Type URL prefix is empty")
			return true, false
		}
		if urlPrefix[0] == '/' {
			p.errorAt(sp, CodeAggregateInvalidTypeURL, "Type URL starts with \"/\"")
			return true, false
		}
		for i := 0; i < len(urlPrefix); i++ {
			if urlPrefix[i] == '%' {
				if i+2 >= len(urlPrefix) || !isASCIIHex(urlPrefix[i+1]) || !isASCIIHex(urlPrefix[i+2]) {
					end := min(i+3, len(urlPrefix))
					p.errorAt(
						sp,
						CodeAggregateInvalidTypeURL,
						fmt.Sprintf("Invalid percent encode, got: %q", urlPrefix[i:end]),
					)
					return true, false
				}
			}
		}
	}

	for seg := range strings.SplitSeq(fullTypeName, ".") {
		if !token.IsIdent(seg) {
			p.errorAt(
				sp,
				CodeAggregateInvalidTypeURL,
				fmt.Sprintf("Invalid identifier in type name, got: %q", seg),
			)
			return hasSlash, false
		}
	}
	return hasSlash, true
}

func isASCIIHex(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func (p *parser) parseAggregateValue(hasColon bool, outerBraceDepth int) bool {
	switch {
	case p.atSymbol("{") || p.atSymbol("<"):
		return p.parseNestedMessageLiteral(outerBraceDepth)

	case p.atSymbol("["):
		return p.parseArrayLiteral(hasColon, outerBraceDepth)

	case p.cur.Kind == token.KindString:
		sMark := p.b.Mark()
		for p.cur.Kind == token.KindString {
			gt := p.bump()
			if !token.IsTerminatedString([]byte(gt.Text())) {
				break
			}
		}
		p.b.StartNodeAt(sMark, cst.KindStringLiteral)
		p.b.FinishNode()
		return true

	case p.atSymbol("-"):
		vMark := p.b.Mark()
		p.bump() // "-"
		switch p.cur.Kind {
		case token.KindInt, token.KindFloat:
			p.bump()
			p.b.StartNodeAt(vMark, cst.KindSignedNumber)
			p.b.FinishNode()
			return true
		case token.KindIdent:
			identTok := p.cur
			txt := strings.ToLower(p.curText())
			p.bump()
			p.b.StartNodeAt(vMark, cst.KindSignedNumber)
			p.b.FinishNode()
			if txt != "inf" && txt != "infinity" && txt != "nan" {
				p.errorAt(identTok.Span, CodeAggregateSyntax, fmt.Sprintf("Invalid float number: %s", p.b.Slice(identTok.Span)))
				return false
			}
			return true
		default:
			p.b.StartNodeAt(vMark, cst.KindSignedNumber)
			p.b.FinishNode()
			p.errorCurrent(CodeAggregateSyntax, fmt.Sprintf("Expected number after '-', got: %s", p.curDisplayText()))
			return false
		}

	case p.cur.Kind == token.KindInt || p.cur.Kind == token.KindFloat || p.cur.Kind == token.KindIdent:
		p.bump()
		return true

	default:
		p.errorCurrent(CodeAggregateSyntax, fmt.Sprintf("Expected field value, got: %s", p.curDisplayText()))
		return false
	}
}

func (p *parser) parseArrayLiteral(hasColon bool, outerBraceDepth int) bool {
	if p.aggDepth >= maxAggregateDepth {
		p.errorCurrent(
			CodeAggregateRecursionLimit,
			fmt.Sprintf("Message is too deep, the parser exceeded the configured recursion limit of %d.", maxAggregateDepth),
		)
		p.skipBalancedAggregateSubtree(outerBraceDepth)
		return false
	}
	p.aggDepth++
	defer func() { p.aggDepth-- }()

	aMark := p.b.Mark()
	openSpan := p.cur.Span
	p.bump() // "["

	if p.atSymbol("]") {
		p.bump()
		p.b.StartNodeAt(aMark, cst.KindArrayLiteral)
		p.b.FinishNode()
		return true
	}

	colonErrReported := false
	for {
		if !hasColon && !p.atSymbol("{") && !p.atSymbol("<") {
			if !colonErrReported {
				p.errorAt(openSpan, CodeAggregateSyntax, "Expected \":\", found \"[\".")
				colonErrReported = true
			}
		}
		if !p.parseAggregateValue(true, outerBraceDepth) {
			p.recoverArrayRemainder(aMark, outerBraceDepth)
			return false
		}
		if p.atSymbol("]") {
			p.bump()
			p.b.StartNodeAt(aMark, cst.KindArrayLiteral)
			p.b.FinishNode()
			return !colonErrReported
		}
		if !p.atSymbol(",") {
			p.errorCurrent(CodeAggregateSyntax, fmt.Sprintf("Expected \",\" or \"]\", found %q.", p.curDisplayText()))
			p.recoverArrayRemainder(aMark, outerBraceDepth)
			return false
		}
		p.bump() // ","
		if p.atSymbol("]") {
			// Trailing comma `[1, 2,]` is forbidden in textformat!
			p.errorCurrent(CodeAggregateSyntax, "Expected value after \",\", found \"]\".")
			p.bump()
			p.b.StartNodeAt(aMark, cst.KindArrayLiteral)
			p.b.FinishNode()
			return false
		}
	}
}

func (p *parser) recoverArrayRemainder(aMark cst.Checkpoint, outerBraceDepth int) {
	errMark := p.b.Mark()
	depth := 1
	braceDepth := 0
	for !p.atEOF() && depth > 0 {
		if outerBraceDepth > 0 && braceDepth == 0 && p.atSymbol("}") {
			break
		}
		if p.atSymbol("{") {
			braceDepth++
		} else if p.atSymbol("}") && braceDepth > 0 {
			braceDepth--
		} else if p.atSymbol("[") {
			depth++
		} else if p.atSymbol("]") {
			depth--
			if depth == 0 {
				p.finishNonEmpty(errMark, cst.KindError)
				p.bump() // outer "]"
				p.b.StartNodeAt(aMark, cst.KindArrayLiteral)
				p.b.FinishNode()
				return
			}
		}
		p.bump()
	}
	p.finishNonEmpty(errMark, cst.KindError)
	p.b.StartNodeAt(aMark, cst.KindArrayLiteral)
	p.b.FinishNode()
}

func (p *parser) curDisplayText() string {
	if p.atEOF() {
		return "EOF"
	}
	return p.curText()
}
