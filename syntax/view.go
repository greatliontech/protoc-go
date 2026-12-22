package syntax

import (
	"iter"
	"math"
	"strings"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/token"
)

func castNode[T any](n cst.Node, want cst.NodeKind, wrap func(cst.Node) T) (T, bool) {
	if n.Kind() != want {
		var zero T
		return zero, false
	}
	return wrap(n), true
}

func childViews[T any](n cst.Node, want cst.NodeKind, wrap func(cst.Node) T) iter.Seq[T] {
	return func(yield func(T) bool) {
		for ch := range n.ChildNodes() {
			if ch.Kind() == want {
				if !yield(wrap(ch)) {
					return
				}
			}
		}
	}
}

func firstSymbolText(n cst.Node, text string) (cst.Token, bool) {
	for tok := range n.ChildTokens() {
		if tok.Kind() == token.KindSymbol && tok.Text() == text {
			return tok, true
		}
	}
	return cst.Token{}, false
}

func lastSymbolText(n cst.Node, text string) (cst.Token, bool) {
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

func firstIdentText(n cst.Node, text string) (cst.Token, bool) {
	for tok := range n.ChildTokens() {
		if tok.Kind() == token.KindIdent && tok.Text() == text {
			return tok, true
		}
	}
	return cst.Token{}, false
}

// File is a zero-copy typed view over a KindFile root CST node.
type File struct{ raw cst.Node }

// CastFile wraps n as a File view when n.Kind() == cst.KindFile.
func CastFile(n cst.Node) (File, bool) {
	return castNode(n, cst.KindFile, func(x cst.Node) File { return File{x} })
}

// Node returns the underlying CST node.
func (v File) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v File) IsZero() bool { return v.raw.IsZero() }

// Syntax returns the first top-level SyntaxDecl in v, if present.
func (v File) Syntax() (SyntaxDecl, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindSyntaxDecl)
	return SyntaxDecl{ch}, ok
}

// Edition returns the first top-level EditionDecl in v, if present.
func (v File) Edition() (EditionDecl, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindEditionDecl)
	return EditionDecl{ch}, ok
}

// Packages yields all top-level PackageDecl nodes in source order.
func (v File) Packages() iter.Seq[PackageDecl] {
	return childViews(v.raw, cst.KindPackageDecl, func(x cst.Node) PackageDecl { return PackageDecl{x} })
}

// Imports yields all top-level ImportDecl nodes in source order.
func (v File) Imports() iter.Seq[ImportDecl] {
	return childViews(v.raw, cst.KindImportDecl, func(x cst.Node) ImportDecl { return ImportDecl{x} })
}

// Options yields all top-level OptionDecl nodes in source order.
func (v File) Options() iter.Seq[OptionDecl] {
	return childViews(v.raw, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

// Messages yields all top-level MessageDecl nodes in source order.
func (v File) Messages() iter.Seq[MessageDecl] {
	return childViews(v.raw, cst.KindMessageDecl, func(x cst.Node) MessageDecl { return MessageDecl{x} })
}

// Enums yields all top-level EnumDecl nodes in source order.
func (v File) Enums() iter.Seq[EnumDecl] {
	return childViews(v.raw, cst.KindEnumDecl, func(x cst.Node) EnumDecl { return EnumDecl{x} })
}

// Services yields all top-level ServiceDecl nodes in source order.
func (v File) Services() iter.Seq[ServiceDecl] {
	return childViews(v.raw, cst.KindServiceDecl, func(x cst.Node) ServiceDecl { return ServiceDecl{x} })
}

// Extends yields all top-level ExtendDecl nodes in source order.
func (v File) Extends() iter.Seq[ExtendDecl] {
	return childViews(v.raw, cst.KindExtendDecl, func(x cst.Node) ExtendDecl { return ExtendDecl{x} })
}

// MessageFields yields top-level KindMessageField nodes when File was parsed
// via ParseAggregate.
func (v File) MessageFields() iter.Seq[MessageField] {
	return childViews(v.raw, cst.KindMessageField, func(x cst.Node) MessageField { return MessageField{x} })
}

// EmptyDecl is a zero-copy typed view over a bare ';' KindEmptyDecl node.
type EmptyDecl struct{ raw cst.Node }

// CastEmptyDecl wraps n as an EmptyDecl view when n.Kind() == cst.KindEmptyDecl.
func CastEmptyDecl(n cst.Node) (EmptyDecl, bool) {
	return castNode(n, cst.KindEmptyDecl, func(x cst.Node) EmptyDecl { return EmptyDecl{x} })
}

// Node returns the underlying CST node.
func (v EmptyDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v EmptyDecl) IsZero() bool { return v.raw.IsZero() }

// Semicolon returns the ';' token of v, if present.
func (v EmptyDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

// SyntaxDecl is a zero-copy typed view over `syntax = "..." ;`.
type SyntaxDecl struct{ raw cst.Node }

// CastSyntaxDecl wraps n as a SyntaxDecl view when n.Kind() == cst.KindSyntaxDecl.
func CastSyntaxDecl(n cst.Node) (SyntaxDecl, bool) {
	return castNode(n, cst.KindSyntaxDecl, func(x cst.Node) SyntaxDecl { return SyntaxDecl{x} })
}

// Node returns the underlying CST node.
func (v SyntaxDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v SyntaxDecl) IsZero() bool { return v.raw.IsZero() }

// Keyword returns the `syntax` keyword token, if present.
func (v SyntaxDecl) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "syntax") }

// Equals returns the '=' token, if present.
func (v SyntaxDecl) Equals() (cst.Token, bool) { return firstSymbolText(v.raw, "=") }

// Semicolon returns the terminating ';' token, if present.
func (v SyntaxDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

// Value returns the string literal child view of v, if present.
func (v SyntaxDecl) Value() (StringLiteral, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindStringLiteral)
	return StringLiteral{ch}, ok
}

// Unquoted returns the unescaped syntax string value of v, if present.
func (v SyntaxDecl) Unquoted() (string, bool) {
	lit, ok := v.Value()
	if !ok {
		return "", false
	}
	return lit.Unescaped()
}

// EditionDecl is a zero-copy typed view over `edition = "..." ;`.
type EditionDecl struct{ raw cst.Node }

// CastEditionDecl wraps n as an EditionDecl view when n.Kind() == cst.KindEditionDecl.
func CastEditionDecl(n cst.Node) (EditionDecl, bool) {
	return castNode(n, cst.KindEditionDecl, func(x cst.Node) EditionDecl { return EditionDecl{x} })
}

// Node returns the underlying CST node.
func (v EditionDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v EditionDecl) IsZero() bool { return v.raw.IsZero() }

// Keyword returns the `edition` keyword token, if present.
func (v EditionDecl) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "edition") }

// Equals returns the '=' token, if present.
func (v EditionDecl) Equals() (cst.Token, bool) { return firstSymbolText(v.raw, "=") }

// Semicolon returns the terminating ';' token, if present.
func (v EditionDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

// Value returns the string literal child view of v, if present.
func (v EditionDecl) Value() (StringLiteral, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindStringLiteral)
	return StringLiteral{ch}, ok
}

// Unquoted returns the unescaped edition string value of v, if present.
func (v EditionDecl) Unquoted() (string, bool) {
	lit, ok := v.Value()
	if !ok {
		return "", false
	}
	return lit.Unescaped()
}

// PackageDecl is a zero-copy typed view over `package a.b.c ;`.
type PackageDecl struct{ raw cst.Node }

// CastPackageDecl wraps n as a PackageDecl view when n.Kind() == cst.KindPackageDecl.
func CastPackageDecl(n cst.Node) (PackageDecl, bool) {
	return castNode(n, cst.KindPackageDecl, func(x cst.Node) PackageDecl { return PackageDecl{x} })
}

// Node returns the underlying CST node.
func (v PackageDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v PackageDecl) IsZero() bool { return v.raw.IsZero() }

// Keyword returns the `package` keyword token, if present.
func (v PackageDecl) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "package") }

// Semicolon returns the terminating ';' token, if present.
func (v PackageDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

// Name returns the qualified package identifier view, if present.
func (v PackageDecl) Name() (QualifiedIdent, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindQualifiedIdent)
	return QualifiedIdent{ch}, ok
}

// ImportDecl is a zero-copy typed view over `import [public|weak|option] "..." ;`.
type ImportDecl struct{ raw cst.Node }

// CastImportDecl wraps n as an ImportDecl view when n.Kind() == cst.KindImportDecl.
func CastImportDecl(n cst.Node) (ImportDecl, bool) {
	return castNode(n, cst.KindImportDecl, func(x cst.Node) ImportDecl { return ImportDecl{x} })
}

// Node returns the underlying CST node.
func (v ImportDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v ImportDecl) IsZero() bool { return v.raw.IsZero() }

// Keyword returns the `import` keyword token, if present.
func (v ImportDecl) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "import") }

// Semicolon returns the terminating ';' token, if present.
func (v ImportDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

// ModifierToken returns the `public`, `weak`, or `option` modifier token, if present.
func (v ImportDecl) ModifierToken() (cst.Token, bool) {
	seenImport := false
	for tok := range v.raw.ChildTokens() {
		if tok.Kind() != token.KindIdent {
			continue
		}
		if !seenImport && tok.Text() == "import" {
			seenImport = true
			continue
		}
		switch tok.Text() {
		case "public", "weak", "option":
			return tok, true
		}
	}
	return cst.Token{}, false
}

// Modifier returns the parsed ImportModifier of v.
func (v ImportDecl) Modifier() ImportModifier {
	tok, ok := v.ModifierToken()
	if !ok {
		return ImportNone
	}
	switch tok.Text() {
	case "public":
		return ImportPublic
	case "weak":
		return ImportWeak
	case "option":
		return ImportOption
	default:
		return ImportNone
	}
}

// Path returns the string literal path view of v, if present.
func (v ImportDecl) Path() (StringLiteral, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindStringLiteral)
	return StringLiteral{ch}, ok
}

// UnquotedPath returns the unescaped import path string of v, if present.
func (v ImportDecl) UnquotedPath() (string, bool) {
	lit, ok := v.Path()
	if !ok {
		return "", false
	}
	return lit.Unescaped()
}

// OptionDecl is a zero-copy typed view over `option <OptionName> = <Value> ;`.
type OptionDecl struct{ raw cst.Node }

// CastOptionDecl wraps n as an OptionDecl view when n.Kind() == cst.KindOptionDecl.
func CastOptionDecl(n cst.Node) (OptionDecl, bool) {
	return castNode(n, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

// Node returns the underlying CST node.
func (v OptionDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v OptionDecl) IsZero() bool { return v.raw.IsZero() }

// Keyword returns the `option` keyword token, if present.
func (v OptionDecl) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "option") }

// Equals returns the '=' token, if present.
func (v OptionDecl) Equals() (cst.Token, bool) { return firstSymbolText(v.raw, "=") }

// Semicolon returns the terminating ';' token, if present.
func (v OptionDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

// Name returns the OptionName child view of v, if present.
func (v OptionDecl) Name() (OptionName, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindOptionName)
	return OptionName{ch}, ok
}

// ValueElement returns the CST element representing the option's assigned value
// after '=' (excluding any accidental leading '-' before '{' and terminating ';').
func (v OptionDecl) ValueElement() (cst.Element, bool) {
	return findAssignedValueElement(v.raw)
}

func findAssignedValueElement(n cst.Node) (cst.Element, bool) {
	hasMsgLiteralAfterEq := false
	seenEq := false
	for el := range n.Children() {
		if !seenEq {
			if tok, ok := el.AsToken(); ok && tok.Kind() == token.KindSymbol && tok.Text() == "=" {
				seenEq = true
			}
			continue
		}
		if nd, ok := el.AsNode(); ok && nd.Kind() == cst.KindMessageLiteral {
			hasMsgLiteralAfterEq = true
			break
		}
	}

	seenEq = false
	for el := range n.Children() {
		if !seenEq {
			if tok, ok := el.AsToken(); ok && tok.Kind() == token.KindSymbol && tok.Text() == "=" {
				seenEq = true
			}
			continue
		}
		if tok, ok := el.AsToken(); ok {
			if tok.Kind() == token.KindSymbol && (tok.Text() == ";" || tok.Text() == "," || tok.Text() == "]" || (hasMsgLiteralAfterEq && tok.Text() == "-")) {
				continue
			}
			return el, true
		}
		if nd, ok := el.AsNode(); ok && nd.Kind() != cst.KindError {
			return el, true
		}
	}
	return cst.Element{}, false
}

// CompactOptions is a zero-copy typed view over `[ <OptionAssign>, ... ]`.
type CompactOptions struct{ raw cst.Node }

// CastCompactOptions wraps n as a CompactOptions view when n.Kind() == cst.KindCompactOptions.
func CastCompactOptions(n cst.Node) (CompactOptions, bool) {
	return castNode(n, cst.KindCompactOptions, func(x cst.Node) CompactOptions { return CompactOptions{x} })
}

// Node returns the underlying CST node.
func (v CompactOptions) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v CompactOptions) IsZero() bool { return v.raw.IsZero() }

// LBrack returns the opening '[' token, if present.
func (v CompactOptions) LBrack() (cst.Token, bool) { return firstSymbolText(v.raw, "[") }

// RBrack returns the closing ']' token, if present.
func (v CompactOptions) RBrack() (cst.Token, bool) { return lastSymbolText(v.raw, "]") }

// Entries yields all OptionAssign entries inside v in source order.
func (v CompactOptions) Entries() iter.Seq[OptionAssign] {
	return childViews(v.raw, cst.KindOptionAssign, func(x cst.Node) OptionAssign { return OptionAssign{x} })
}

// OptionAssign is a zero-copy typed view over `<OptionName> = <Value>` inside
// CompactOptions.
type OptionAssign struct{ raw cst.Node }

// CastOptionAssign wraps n as an OptionAssign view when n.Kind() == cst.KindOptionAssign.
func CastOptionAssign(n cst.Node) (OptionAssign, bool) {
	return castNode(n, cst.KindOptionAssign, func(x cst.Node) OptionAssign { return OptionAssign{x} })
}

// Node returns the underlying CST node.
func (v OptionAssign) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v OptionAssign) IsZero() bool { return v.raw.IsZero() }

// Equals returns the '=' token, if present.
func (v OptionAssign) Equals() (cst.Token, bool) { return firstSymbolText(v.raw, "=") }

// Name returns the OptionName child view of v, if present.
func (v OptionAssign) Name() (OptionName, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindOptionName)
	return OptionName{ch}, ok
}

// ValueElement returns the CST element representing the assigned option value after '='.
func (v OptionAssign) ValueElement() (cst.Element, bool) {
	return findAssignedValueElement(v.raw)
}

// OptionName is a zero-copy typed view over `<OptionNamePart> { . <OptionNamePart> }`.
type OptionName struct{ raw cst.Node }

// CastOptionName wraps n as an OptionName view when n.Kind() == cst.KindOptionName.
func CastOptionName(n cst.Node) (OptionName, bool) {
	return castNode(n, cst.KindOptionName, func(x cst.Node) OptionName { return OptionName{x} })
}

// Node returns the underlying CST node.
func (v OptionName) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v OptionName) IsZero() bool { return v.raw.IsZero() }

// Parts yields all OptionNamePart segments of v in source order.
func (v OptionName) Parts() iter.Seq[OptionNamePart] {
	return childViews(v.raw, cst.KindOptionNamePart, func(x cst.Node) OptionNamePart { return OptionNamePart{x} })
}

// Canonical formats the option name with whitespace stripped (wrapping
// parenthesized extension segments in `(...)` and joining segments with `.`).
func (v OptionName) Canonical() string {
	var b strings.Builder
	first := true
	for part := range v.Parts() {
		if !first {
			b.WriteByte('.')
		}
		first = false
		if part.IsExtension() {
			b.WriteByte('(')
			b.WriteString(part.Text())
			b.WriteByte(')')
		} else {
			b.WriteString(part.Text())
		}
	}
	return b.String()
}

// OptionNamePart is a zero-copy typed view over `ident` or `( [.] ident { . ident } )`.
type OptionNamePart struct{ raw cst.Node }

// CastOptionNamePart wraps n as an OptionNamePart view when n.Kind() == cst.KindOptionNamePart.
func CastOptionNamePart(n cst.Node) (OptionNamePart, bool) {
	return castNode(n, cst.KindOptionNamePart, func(x cst.Node) OptionNamePart { return OptionNamePart{x} })
}

// Node returns the underlying CST node.
func (v OptionNamePart) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v OptionNamePart) IsZero() bool { return v.raw.IsZero() }

// LParen returns the opening '(' token for an extension segment, if present.
func (v OptionNamePart) LParen() (cst.Token, bool) { return firstSymbolText(v.raw, "(") }

// RParen returns the closing ')' token for an extension segment, if present.
func (v OptionNamePart) RParen() (cst.Token, bool) { return lastSymbolText(v.raw, ")") }

// IsExtension reports whether v is a parenthesized extension option segment.
func (v OptionNamePart) IsExtension() bool {
	_, ok := v.LParen()
	return ok
}

// Qualified returns the inner QualifiedIdent node for parenthesized extension
// parts (`(a.b)` or `(.a.b)`).
func (v OptionNamePart) Qualified() (QualifiedIdent, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindQualifiedIdent)
	return QualifiedIdent{ch}, ok
}

// Text returns the whitespace-free name_part string (excluding outer '(' and
// ')', while preserving any leading '.' inside parentheses).
func (v OptionNamePart) Text() string {
	if q, ok := v.Qualified(); ok {
		return q.Text()
	}
	if tok, ok := v.raw.FirstChildToken(token.KindIdent); ok {
		return tok.Text()
	}
	return ""
}

// QualifiedIdent is a zero-copy typed view over `[.] ident { . ident }`.
type QualifiedIdent struct{ raw cst.Node }

// CastQualifiedIdent wraps n as a QualifiedIdent view when n.Kind() == cst.KindQualifiedIdent.
func CastQualifiedIdent(n cst.Node) (QualifiedIdent, bool) {
	return castNode(n, cst.KindQualifiedIdent, func(x cst.Node) QualifiedIdent { return QualifiedIdent{x} })
}

// Node returns the underlying CST node.
func (v QualifiedIdent) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v QualifiedIdent) IsZero() bool { return v.raw.IsZero() }

// LeadingDot returns the leading '.' root-qualification token, if present.
func (v QualifiedIdent) LeadingDot() (cst.Token, bool) {
	if v.raw.NumChildren() == 0 {
		return cst.Token{}, false
	}
	tok, ok := v.raw.Child(0).AsToken()
	if ok && tok.Kind() == token.KindSymbol && tok.Text() == "." {
		return tok, true
	}
	return cst.Token{}, false
}

// IsRootQualified reports whether v starts with a leading '.'.
func (v QualifiedIdent) IsRootQualified() bool {
	_, ok := v.LeadingDot()
	return ok
}

// Segments yields the identifier tokens of v in source order.
func (v QualifiedIdent) Segments() iter.Seq[cst.Token] {
	return func(yield func(cst.Token) bool) {
		for tok := range v.raw.ChildTokens() {
			if tok.Kind() == token.KindIdent {
				if !yield(tok) {
					return
				}
			}
		}
	}
}

// Text returns the whitespace-stripped qualified identifier (preserving a
// leading '.' if present).
func (v QualifiedIdent) Text() string {
	var b strings.Builder
	for tok := range v.raw.ChildTokens() {
		if tok.Kind() == token.KindIdent || (tok.Kind() == token.KindSymbol && tok.Text() == ".") {
			b.WriteString(tok.Text())
		}
	}
	return b.String()
}

// StringLiteral is a zero-copy typed view over one or more adjacent KindString
// tokens concatenated per Protocol Buffers lexical rules.
type StringLiteral struct{ raw cst.Node }

// CastStringLiteral wraps n as a StringLiteral view when n.Kind() == cst.KindStringLiteral.
func CastStringLiteral(n cst.Node) (StringLiteral, bool) {
	return castNode(n, cst.KindStringLiteral, func(x cst.Node) StringLiteral { return StringLiteral{x} })
}

// Node returns the underlying CST node.
func (v StringLiteral) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v StringLiteral) IsZero() bool { return v.raw.IsZero() }

// Parts yields the individual KindString tokens comprising v.
func (v StringLiteral) Parts() iter.Seq[cst.Token] {
	return func(yield func(cst.Token) bool) {
		for tok := range v.raw.ChildTokens() {
			if tok.Kind() == token.KindString {
				if !yield(tok) {
					return
				}
			}
		}
	}
}

// IsTerminated reports whether v contains at least one KindString token and
// every KindString token in v is closed by a matching unescaped delimiter.
func (v StringLiteral) IsTerminated() bool {
	hasPart := false
	for tok := range v.Parts() {
		hasPart = true
		if !token.IsTerminatedString([]byte(tok.Text())) {
			return false
		}
	}
	return hasPart
}

// Unescaped decodes and concatenates all KindString tokens in v.
func (v StringLiteral) Unescaped() (string, bool) {
	var buf []byte
	hasPart := false
	for tok := range v.Parts() {
		hasPart = true
		buf = token.AppendUnescapedString(buf, []byte(tok.Text()))
	}
	if !hasPart {
		return "", false
	}
	return string(buf), true
}

// SignedNumber is a zero-copy typed view over `[-](Int | Float | Ident)`.
type SignedNumber struct{ raw cst.Node }

// CastSignedNumber wraps n as a SignedNumber view when n.Kind() == cst.KindSignedNumber.
func CastSignedNumber(n cst.Node) (SignedNumber, bool) {
	return castNode(n, cst.KindSignedNumber, func(x cst.Node) SignedNumber { return SignedNumber{x} })
}

// Node returns the underlying CST node.
func (v SignedNumber) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v SignedNumber) IsZero() bool { return v.raw.IsZero() }

// Minus returns the leading '-' sign token, if present.
func (v SignedNumber) Minus() (cst.Token, bool) { return firstSymbolText(v.raw, "-") }

// Literal returns the numeric or identifier (`inf`/`nan`) literal token of v, if present.
func (v SignedNumber) Literal() (cst.Token, bool) {
	for tok := range v.raw.ChildTokens() {
		if tok.Kind() == token.KindInt || tok.Kind() == token.KindFloat || tok.Kind() == token.KindIdent {
			return tok, true
		}
	}
	return cst.Token{}, false
}

// MessageDecl is a zero-copy typed view over `[export|local] message <Name> { ... }`.
type MessageDecl struct{ raw cst.Node }

// CastMessageDecl wraps n as a MessageDecl view when n.Kind() == cst.KindMessageDecl.
func CastMessageDecl(n cst.Node) (MessageDecl, bool) {
	return castNode(n, cst.KindMessageDecl, func(x cst.Node) MessageDecl { return MessageDecl{x} })
}

// Node returns the underlying CST node.
func (v MessageDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v MessageDecl) IsZero() bool { return v.raw.IsZero() }

// LBrace returns the opening '{' token, if present.
func (v MessageDecl) LBrace() (cst.Token, bool) { return firstSymbolText(v.raw, "{") }

// RBrace returns the closing '}' token, if present.
func (v MessageDecl) RBrace() (cst.Token, bool) { return lastSymbolText(v.raw, "}") }

// VisibilityToken returns the leading `export` or `local` modifier token, if present.
func (v MessageDecl) VisibilityToken() (cst.Token, bool) {
	return leadingVisibilityToken(v.raw, "message")
}

// Visibility returns the parsed VisibilityKind of v.
func (v MessageDecl) Visibility() VisibilityKind {
	tok, ok := v.VisibilityToken()
	if !ok {
		return VisibilityUnset
	}
	if tok.Text() == "export" {
		return VisibilityExport
	}
	return VisibilityLocal
}

// Keyword returns the `message` keyword token, if present.
func (v MessageDecl) Keyword() (cst.Token, bool) {
	return declKeywordAfterVisibility(v.raw, "message")
}

// NameToken returns the message identifier token, if present.
func (v MessageDecl) NameToken() (cst.Token, bool) {
	return declNameAfterKeyword(v.raw, "message")
}

// Fields yields direct regular and map FieldDecl children in source order.
func (v MessageDecl) Fields() iter.Seq[FieldDecl] {
	return childViews(v.raw, cst.KindFieldDecl, func(x cst.Node) FieldDecl { return FieldDecl{x} })
}

// Groups yields direct Proto2 GroupDecl children in source order.
func (v MessageDecl) Groups() iter.Seq[GroupDecl] {
	return childViews(v.raw, cst.KindGroupDecl, func(x cst.Node) GroupDecl { return GroupDecl{x} })
}

// Oneofs yields direct OneofDecl children in source order.
func (v MessageDecl) Oneofs() iter.Seq[OneofDecl] {
	return childViews(v.raw, cst.KindOneofDecl, func(x cst.Node) OneofDecl { return OneofDecl{x} })
}

// Messages yields nested MessageDecl children in source order.
func (v MessageDecl) Messages() iter.Seq[MessageDecl] {
	return childViews(v.raw, cst.KindMessageDecl, func(x cst.Node) MessageDecl { return MessageDecl{x} })
}

// Enums yields nested EnumDecl children in source order.
func (v MessageDecl) Enums() iter.Seq[EnumDecl] {
	return childViews(v.raw, cst.KindEnumDecl, func(x cst.Node) EnumDecl { return EnumDecl{x} })
}

// Extends yields nested ExtendDecl children in source order.
func (v MessageDecl) Extends() iter.Seq[ExtendDecl] {
	return childViews(v.raw, cst.KindExtendDecl, func(x cst.Node) ExtendDecl { return ExtendDecl{x} })
}

// Extensions yields ExtensionsDecl children in source order.
func (v MessageDecl) Extensions() iter.Seq[ExtensionsDecl] {
	return childViews(v.raw, cst.KindExtensionsDecl, func(x cst.Node) ExtensionsDecl { return ExtensionsDecl{x} })
}

// Reserveds yields ReservedDecl children in source order.
func (v MessageDecl) Reserveds() iter.Seq[ReservedDecl] {
	return childViews(v.raw, cst.KindReservedDecl, func(x cst.Node) ReservedDecl { return ReservedDecl{x} })
}

// Options yields body OptionDecl children in source order.
func (v MessageDecl) Options() iter.Seq[OptionDecl] {
	return childViews(v.raw, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

func leadingVisibilityToken(n cst.Node, kw string) (cst.Token, bool) {
	for tok := range n.ChildTokens() {
		if tok.Kind() != token.KindIdent {
			break
		}
		if tok.Text() == "export" || tok.Text() == "local" {
			return tok, true
		}
		if tok.Text() == kw {
			return cst.Token{}, false
		}
		break
	}
	return cst.Token{}, false
}

func declKeywordAfterVisibility(n cst.Node, kw string) (cst.Token, bool) {
	skippedVis := false
	for tok := range n.ChildTokens() {
		if tok.Kind() != token.KindIdent {
			continue
		}
		if !skippedVis && (tok.Text() == "export" || tok.Text() == "local") {
			skippedVis = true
			continue
		}
		if tok.Text() == kw {
			return tok, true
		}
		break
	}
	return cst.Token{}, false
}

func declNameAfterKeyword(n cst.Node, kw string) (cst.Token, bool) {
	skippedVis := false
	seenKw := false
	for tok := range n.ChildTokens() {
		if tok.Kind() == token.KindSymbol && tok.Text() == "{" {
			break
		}
		if tok.Kind() != token.KindIdent {
			continue
		}
		if !seenKw {
			if !skippedVis && (tok.Text() == "export" || tok.Text() == "local") {
				skippedVis = true
				continue
			}
			if tok.Text() == kw {
				seenKw = true
				continue
			}
		}
		return tok, true
	}
	return cst.Token{}, false
}

// FieldDecl is a zero-copy typed view over a regular, oneof, map, or extend
// field declaration.
type FieldDecl struct{ raw cst.Node }

// CastFieldDecl wraps n as a FieldDecl view when n.Kind() == cst.KindFieldDecl.
func CastFieldDecl(n cst.Node) (FieldDecl, bool) {
	return castNode(n, cst.KindFieldDecl, func(x cst.Node) FieldDecl { return FieldDecl{x} })
}

// Node returns the underlying CST node.
func (v FieldDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v FieldDecl) IsZero() bool { return v.raw.IsZero() }

// Equals returns the '=' tag-assignment token, if present.
func (v FieldDecl) Equals() (cst.Token, bool) { return firstSymbolText(v.raw, "=") }

// Semicolon returns the terminating ';' token, if present.
func (v FieldDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

// LabelToken returns the `optional`, `required`, or `repeated` label token, if present.
func (v FieldDecl) LabelToken() (cst.Token, bool) {
	return leadingFieldLabelToken(v.raw)
}

// Label returns the parsed FieldLabel of v.
func (v FieldDecl) Label() FieldLabel {
	return parseFieldLabelToken(v.LabelToken())
}

// MapType returns the MapType child view when v declares a `map<K, V>` field.
func (v FieldDecl) MapType() (MapType, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindMapType)
	return MapType{ch}, ok
}

// TypeRef returns the TypeRef child view when v declares a non-map field.
func (v FieldDecl) TypeRef() (TypeRef, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindTypeRef)
	return TypeRef{ch}, ok
}

// NameToken returns the field name identifier token, if present.
func (v FieldDecl) NameToken() (cst.Token, bool) {
	seenType := false
	for el := range v.raw.Children() {
		if nd, ok := el.AsNode(); ok {
			if nd.Kind() == cst.KindTypeRef || nd.Kind() == cst.KindMapType {
				seenType = true
			}
			continue
		}
		if !seenType {
			continue
		}
		tok, _ := el.AsToken()
		if tok.Kind() == token.KindSymbol && tok.Text() == "=" {
			break
		}
		if tok.Kind() == token.KindIdent {
			return tok, true
		}
	}
	return cst.Token{}, false
}

// TagToken returns the integer field-number token, if present.
func (v FieldDecl) TagToken() (cst.Token, bool) {
	return v.raw.FirstChildToken(token.KindInt)
}

// Options returns the trailing `[...]` CompactOptions view on v, if present.
func (v FieldDecl) Options() (CompactOptions, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindCompactOptions)
	return CompactOptions{ch}, ok
}

func leadingFieldLabelToken(n cst.Node) (cst.Token, bool) {
	if n.NumChildren() == 0 {
		return cst.Token{}, false
	}
	tok, ok := n.Child(0).AsToken()
	if !ok || tok.Kind() != token.KindIdent {
		return cst.Token{}, false
	}
	switch tok.Text() {
	case "optional", "required", "repeated":
		return tok, true
	default:
		return cst.Token{}, false
	}
}

func parseFieldLabelToken(tok cst.Token, ok bool) FieldLabel {
	if !ok {
		return LabelNone
	}
	switch tok.Text() {
	case "optional":
		return LabelOptional
	case "required":
		return LabelRequired
	case "repeated":
		return LabelRepeated
	default:
		return LabelNone
	}
}

// GroupDecl is a zero-copy typed view over `[label] group <Name> = <Tag> [<CompactOptions>] { ... }`.
type GroupDecl struct{ raw cst.Node }

// CastGroupDecl wraps n as a GroupDecl view when n.Kind() == cst.KindGroupDecl.
func CastGroupDecl(n cst.Node) (GroupDecl, bool) {
	return castNode(n, cst.KindGroupDecl, func(x cst.Node) GroupDecl { return GroupDecl{x} })
}

// Node returns the underlying CST node.
func (v GroupDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v GroupDecl) IsZero() bool { return v.raw.IsZero() }

// Equals returns the '=' tag-assignment token, if present.
func (v GroupDecl) Equals() (cst.Token, bool) { return firstSymbolText(v.raw, "=") }

// LBrace returns the opening '{' token of the group body, if present.
func (v GroupDecl) LBrace() (cst.Token, bool) { return firstSymbolText(v.raw, "{") }

// RBrace returns the closing '}' token of the group body, if present.
func (v GroupDecl) RBrace() (cst.Token, bool) { return lastSymbolText(v.raw, "}") }

// LabelToken returns the leading `optional`, `required`, or `repeated` token, if present.
func (v GroupDecl) LabelToken() (cst.Token, bool) { return leadingFieldLabelToken(v.raw) }

// Label returns the parsed FieldLabel of v.
func (v GroupDecl) Label() FieldLabel { return parseFieldLabelToken(v.LabelToken()) }

// Keyword returns the `group` keyword token, if present.
func (v GroupDecl) Keyword() (cst.Token, bool) {
	if tr, ok := v.raw.FirstChildNode(cst.KindTypeRef); ok {
		return tr.FirstChildToken(token.KindIdent)
	}
	return firstIdentText(v.raw, "group")
}

// NameToken returns the group name identifier token, if present.
func (v GroupDecl) NameToken() (cst.Token, bool) {
	seenType := false
	for el := range v.raw.Children() {
		if nd, ok := el.AsNode(); ok && nd.Kind() == cst.KindTypeRef {
			seenType = true
			continue
		}
		if !seenType {
			continue
		}
		tok, ok := el.AsToken()
		if !ok {
			continue
		}
		if tok.Kind() == token.KindSymbol && tok.Text() == "=" {
			break
		}
		if tok.Kind() == token.KindIdent {
			return tok, true
		}
	}
	return cst.Token{}, false
}

// TagToken returns the integer group tag token, if present.
func (v GroupDecl) TagToken() (cst.Token, bool) { return v.raw.FirstChildToken(token.KindInt) }

// Options returns the `[...]` CompactOptions view on the group header, if present.
func (v GroupDecl) Options() (CompactOptions, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindCompactOptions)
	return CompactOptions{ch}, ok
}

// Fields yields direct FieldDecl children inside the group body in source order.
func (v GroupDecl) Fields() iter.Seq[FieldDecl] {
	return childViews(v.raw, cst.KindFieldDecl, func(x cst.Node) FieldDecl { return FieldDecl{x} })
}

// Groups yields nested GroupDecl children inside the group body in source order.
func (v GroupDecl) Groups() iter.Seq[GroupDecl] {
	return childViews(v.raw, cst.KindGroupDecl, func(x cst.Node) GroupDecl { return GroupDecl{x} })
}

// Oneofs yields OneofDecl children inside the group body in source order.
func (v GroupDecl) Oneofs() iter.Seq[OneofDecl] {
	return childViews(v.raw, cst.KindOneofDecl, func(x cst.Node) OneofDecl { return OneofDecl{x} })
}

// Messages yields nested MessageDecl children inside the group body in source order.
func (v GroupDecl) Messages() iter.Seq[MessageDecl] {
	return childViews(v.raw, cst.KindMessageDecl, func(x cst.Node) MessageDecl { return MessageDecl{x} })
}

// Enums yields nested EnumDecl children inside the group body in source order.
func (v GroupDecl) Enums() iter.Seq[EnumDecl] {
	return childViews(v.raw, cst.KindEnumDecl, func(x cst.Node) EnumDecl { return EnumDecl{x} })
}

// Extends yields nested ExtendDecl children inside the group body in source order.
func (v GroupDecl) Extends() iter.Seq[ExtendDecl] {
	return childViews(v.raw, cst.KindExtendDecl, func(x cst.Node) ExtendDecl { return ExtendDecl{x} })
}

// Extensions yields ExtensionsDecl children inside the group body in source order.
func (v GroupDecl) Extensions() iter.Seq[ExtensionsDecl] {
	return childViews(v.raw, cst.KindExtensionsDecl, func(x cst.Node) ExtensionsDecl { return ExtensionsDecl{x} })
}

// Reserveds yields ReservedDecl children inside the group body in source order.
func (v GroupDecl) Reserveds() iter.Seq[ReservedDecl] {
	return childViews(v.raw, cst.KindReservedDecl, func(x cst.Node) ReservedDecl { return ReservedDecl{x} })
}

// BodyOptions yields OptionDecl statements inside the group body in source order.
func (v GroupDecl) BodyOptions() iter.Seq[OptionDecl] {
	return childViews(v.raw, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

// MapType is a zero-copy typed view over `map < <TypeRef> , <TypeRef> >`.
type MapType struct{ raw cst.Node }

// CastMapType wraps n as a MapType view when n.Kind() == cst.KindMapType.
func CastMapType(n cst.Node) (MapType, bool) {
	return castNode(n, cst.KindMapType, func(x cst.Node) MapType { return MapType{x} })
}

// Node returns the underlying CST node.
func (v MapType) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v MapType) IsZero() bool { return v.raw.IsZero() }

// Keyword returns the `map` keyword token, if present.
func (v MapType) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "map") }

// LAngle returns the opening '<' token, if present.
func (v MapType) LAngle() (cst.Token, bool) { return firstSymbolText(v.raw, "<") }

// Comma returns the ',' separator token, if present.
func (v MapType) Comma() (cst.Token, bool) { return firstSymbolText(v.raw, ",") }

// RAngle returns the closing '>' token, if present.
func (v MapType) RAngle() (cst.Token, bool) { return lastSymbolText(v.raw, ">") }

// KeyType returns the map key TypeRef view, if present.
func (v MapType) KeyType() (TypeRef, bool) {
	for ch := range v.raw.ChildNodes() {
		if ch.Kind() == cst.KindTypeRef {
			return TypeRef{ch}, true
		}
	}
	return TypeRef{}, false
}

// ValueType returns the map value TypeRef view, if present.
func (v MapType) ValueType() (TypeRef, bool) {
	seenFirst := false
	for ch := range v.raw.ChildNodes() {
		if ch.Kind() == cst.KindTypeRef {
			if !seenFirst {
				seenFirst = true
				continue
			}
			return TypeRef{ch}, true
		}
	}
	return TypeRef{}, false
}

// TypeRef is a zero-copy typed view over a scalar keyword or user-defined
// `[.]ident{.ident}` type reference.
type TypeRef struct{ raw cst.Node }

// CastTypeRef wraps n as a TypeRef view when n.Kind() == cst.KindTypeRef.
func CastTypeRef(n cst.Node) (TypeRef, bool) {
	return castNode(n, cst.KindTypeRef, func(x cst.Node) TypeRef { return TypeRef{x} })
}

// Node returns the underlying CST node.
func (v TypeRef) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v TypeRef) IsZero() bool { return v.raw.IsZero() }

// Qualified returns the inner QualifiedIdent view when v is a user-defined type reference.
func (v TypeRef) Qualified() (QualifiedIdent, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindQualifiedIdent)
	return QualifiedIdent{ch}, ok
}

// SingleToken returns the direct identifier token when v is a single-token scalar type.
func (v TypeRef) SingleToken() (cst.Token, bool) {
	return v.raw.FirstChildToken(token.KindIdent)
}

// Scalar classifies v as a built-in ScalarType under mode, if applicable.
func (v TypeRef) Scalar(mode SyntaxMode) (ScalarType, bool) {
	if _, ok := v.Qualified(); ok {
		return ScalarNone, false
	}
	tok, ok := v.SingleToken()
	if !ok {
		return ScalarNone, false
	}
	sc, _, found := LookupScalarForMode(tok.Text(), mode)
	return sc, found
}

// Text returns the whitespace-free type reference string.
func (v TypeRef) Text() string {
	if q, ok := v.Qualified(); ok {
		return q.Text()
	}
	if tok, ok := v.SingleToken(); ok {
		return tok.Text()
	}
	return ""
}

// OneofDecl is a zero-copy typed view over `oneof <Name> { ... }`.
type OneofDecl struct{ raw cst.Node }

// CastOneofDecl wraps n as a OneofDecl view when n.Kind() == cst.KindOneofDecl.
func CastOneofDecl(n cst.Node) (OneofDecl, bool) {
	return castNode(n, cst.KindOneofDecl, func(x cst.Node) OneofDecl { return OneofDecl{x} })
}

// Node returns the underlying CST node.
func (v OneofDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v OneofDecl) IsZero() bool { return v.raw.IsZero() }

// Keyword returns the `oneof` keyword token, if present.
func (v OneofDecl) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "oneof") }

// NameToken returns the oneof name identifier token, if present.
func (v OneofDecl) NameToken() (cst.Token, bool) { return declNameAfterKeyword(v.raw, "oneof") }

// LBrace returns the opening '{' token, if present.
func (v OneofDecl) LBrace() (cst.Token, bool) { return firstSymbolText(v.raw, "{") }

// RBrace returns the closing '}' token, if present.
func (v OneofDecl) RBrace() (cst.Token, bool) { return lastSymbolText(v.raw, "}") }

// Fields yields FieldDecl members of v in source order.
func (v OneofDecl) Fields() iter.Seq[FieldDecl] {
	return childViews(v.raw, cst.KindFieldDecl, func(x cst.Node) FieldDecl { return FieldDecl{x} })
}

// Groups yields GroupDecl members of v in source order.
func (v OneofDecl) Groups() iter.Seq[GroupDecl] {
	return childViews(v.raw, cst.KindGroupDecl, func(x cst.Node) GroupDecl { return GroupDecl{x} })
}

// Options yields OptionDecl statements inside v in source order.
func (v OneofDecl) Options() iter.Seq[OptionDecl] {
	return childViews(v.raw, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

// ExtensionsDecl is a zero-copy typed view over `extensions <ExtensionRange>, ... [<CompactOptions>] ;`.
type ExtensionsDecl struct{ raw cst.Node }

// CastExtensionsDecl wraps n as an ExtensionsDecl view when n.Kind() == cst.KindExtensionsDecl.
func CastExtensionsDecl(n cst.Node) (ExtensionsDecl, bool) {
	return castNode(n, cst.KindExtensionsDecl, func(x cst.Node) ExtensionsDecl { return ExtensionsDecl{x} })
}

// Node returns the underlying CST node.
func (v ExtensionsDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v ExtensionsDecl) IsZero() bool { return v.raw.IsZero() }

// Keyword returns the `extensions` keyword token, if present.
func (v ExtensionsDecl) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "extensions") }

// Semicolon returns the terminating ';' token, if present.
func (v ExtensionsDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

// Ranges yields the ExtensionRange entries of v in source order.
func (v ExtensionsDecl) Ranges() iter.Seq[ExtensionRange] {
	return childViews(v.raw, cst.KindExtensionRange, func(x cst.Node) ExtensionRange { return ExtensionRange{x} })
}

// Options returns the trailing `[...]` CompactOptions view on v, if present.
func (v ExtensionsDecl) Options() (CompactOptions, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindCompactOptions)
	return CompactOptions{ch}, ok
}

// ExtensionRange is a zero-copy typed view over `<Int> [ to (<Int> | max) ]`.
type ExtensionRange struct{ raw cst.Node }

// CastExtensionRange wraps n as an ExtensionRange view when n.Kind() == cst.KindExtensionRange.
func CastExtensionRange(n cst.Node) (ExtensionRange, bool) {
	return castNode(n, cst.KindExtensionRange, func(x cst.Node) ExtensionRange { return ExtensionRange{x} })
}

// Node returns the underlying CST node.
func (v ExtensionRange) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v ExtensionRange) IsZero() bool { return v.raw.IsZero() }

// StartToken returns the starting integer token of v, if present.
func (v ExtensionRange) StartToken() (cst.Token, bool) { return v.raw.FirstChildToken(token.KindInt) }

// ToKeyword returns the `to` keyword token of v, if present.
func (v ExtensionRange) ToKeyword() (cst.Token, bool) { return firstIdentText(v.raw, "to") }

// EndToken returns the ending integer or `max` token after `to`, if present.
func (v ExtensionRange) EndToken() (cst.Token, bool) {
	seenTo := false
	for tok := range v.raw.ChildTokens() {
		if !seenTo {
			if tok.Kind() == token.KindIdent && tok.Text() == "to" {
				seenTo = true
			}
			continue
		}
		if tok.Kind() == token.KindInt || (tok.Kind() == token.KindIdent && tok.Text() == "max") {
			return tok, true
		}
	}
	return cst.Token{}, false
}

// IsMax reports whether the range upper bound is `max`.
func (v ExtensionRange) IsMax() bool {
	end, ok := v.EndToken()
	return ok && end.Kind() == token.KindIdent && end.Text() == "max"
}

// ReservedDecl is a zero-copy typed view over `reserved ... ;` in messages and
// enums.
type ReservedDecl struct{ raw cst.Node }

// CastReservedDecl wraps n as a ReservedDecl view when n.Kind() == cst.KindReservedDecl.
func CastReservedDecl(n cst.Node) (ReservedDecl, bool) {
	return castNode(n, cst.KindReservedDecl, func(x cst.Node) ReservedDecl { return ReservedDecl{x} })
}

// Node returns the underlying CST node.
func (v ReservedDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v ReservedDecl) IsZero() bool { return v.raw.IsZero() }

// Keyword returns the `reserved` keyword token, if present.
func (v ReservedDecl) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "reserved") }

// Semicolon returns the terminating ';' token, if present.
func (v ReservedDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

// Ranges yields numeric ReservedRange entries in source order.
func (v ReservedDecl) Ranges() iter.Seq[ReservedRange] {
	return childViews(v.raw, cst.KindReservedRange, func(x cst.Node) ReservedRange { return ReservedRange{x} })
}

// StringNames yields quoted-string reserved field/value names in source order.
func (v ReservedDecl) StringNames() iter.Seq[StringLiteral] {
	return childViews(v.raw, cst.KindStringLiteral, func(x cst.Node) StringLiteral { return StringLiteral{x} })
}

// IdentNames yields bare-identifier reserved field/value names in source order.
func (v ReservedDecl) IdentNames() iter.Seq[cst.Token] {
	return func(yield func(cst.Token) bool) {
		skippedKw := false
		for tok := range v.raw.ChildTokens() {
			if tok.Kind() != token.KindIdent {
				continue
			}
			if !skippedKw && tok.Text() == "reserved" {
				skippedKw = true
				continue
			}
			if !yield(tok) {
				return
			}
		}
	}
}

// ReservedRange is a zero-copy typed view over `[-]<Int> [ to ([-]<Int> | max) ]`.
type ReservedRange struct{ raw cst.Node }

// CastReservedRange wraps n as a ReservedRange view when n.Kind() == cst.KindReservedRange.
func CastReservedRange(n cst.Node) (ReservedRange, bool) {
	return castNode(n, cst.KindReservedRange, func(x cst.Node) ReservedRange { return ReservedRange{x} })
}

// Node returns the underlying CST node.
func (v ReservedRange) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v ReservedRange) IsZero() bool { return v.raw.IsZero() }

// ToKeyword returns the `to` keyword token of v, if present.
func (v ReservedRange) ToKeyword() (cst.Token, bool) { return firstIdentText(v.raw, "to") }

// StartElement returns the starting integer or SignedNumber element of v, if present.
func (v ReservedRange) StartElement() (cst.Element, bool) {
	for el := range v.raw.Children() {
		if tok, ok := el.AsToken(); ok {
			if tok.Kind() == token.KindIdent && tok.Text() == "to" {
				break
			}
			if tok.Kind() == token.KindInt {
				return el, true
			}
		}
		if nd, ok := el.AsNode(); ok && nd.Kind() == cst.KindSignedNumber {
			return el, true
		}
	}
	return cst.Element{}, false
}

// EndElement returns the ending integer, SignedNumber, or `max` element after `to`, if present.
func (v ReservedRange) EndElement() (cst.Element, bool) {
	seenTo := false
	for el := range v.raw.Children() {
		if !seenTo {
			if tok, ok := el.AsToken(); ok && tok.Kind() == token.KindIdent && tok.Text() == "to" {
				seenTo = true
			}
			continue
		}
		if tok, ok := el.AsToken(); ok {
			if tok.Kind() == token.KindInt || (tok.Kind() == token.KindIdent && tok.Text() == "max") {
				return el, true
			}
		}
		if nd, ok := el.AsNode(); ok && nd.Kind() == cst.KindSignedNumber {
			return el, true
		}
	}
	return cst.Element{}, false
}

// IsMax reports whether the range upper bound is `max`.
func (v ReservedRange) IsMax() bool {
	el, ok := v.EndElement()
	if !ok {
		return false
	}
	tok, ok := el.AsToken()
	return ok && tok.Kind() == token.KindIdent && tok.Text() == "max"
}

// ExtendDecl is a zero-copy typed view over `extend <TypeRef> { ... }`.
type ExtendDecl struct{ raw cst.Node }

// CastExtendDecl wraps n as an ExtendDecl view when n.Kind() == cst.KindExtendDecl.
func CastExtendDecl(n cst.Node) (ExtendDecl, bool) {
	return castNode(n, cst.KindExtendDecl, func(x cst.Node) ExtendDecl { return ExtendDecl{x} })
}

// Node returns the underlying CST node.
func (v ExtendDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v ExtendDecl) IsZero() bool { return v.raw.IsZero() }

// Keyword returns the `extend` keyword token, if present.
func (v ExtendDecl) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "extend") }

// LBrace returns the opening '{' token, if present.
func (v ExtendDecl) LBrace() (cst.Token, bool) { return firstSymbolText(v.raw, "{") }

// RBrace returns the closing '}' token, if present.
func (v ExtendDecl) RBrace() (cst.Token, bool) { return lastSymbolText(v.raw, "}") }

// Extendee returns the target message TypeRef view of v, if present.
func (v ExtendDecl) Extendee() (TypeRef, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindTypeRef)
	return TypeRef{ch}, ok
}

// Fields yields extension FieldDecl children of v in source order.
func (v ExtendDecl) Fields() iter.Seq[FieldDecl] {
	return childViews(v.raw, cst.KindFieldDecl, func(x cst.Node) FieldDecl { return FieldDecl{x} })
}

// Groups yields extension GroupDecl children of v in source order.
func (v ExtendDecl) Groups() iter.Seq[GroupDecl] {
	return childViews(v.raw, cst.KindGroupDecl, func(x cst.Node) GroupDecl { return GroupDecl{x} })
}

// EnumDecl is a zero-copy typed view over `[export|local] enum <Name> { ... }`.
type EnumDecl struct{ raw cst.Node }

// CastEnumDecl wraps n as an EnumDecl view when n.Kind() == cst.KindEnumDecl.
func CastEnumDecl(n cst.Node) (EnumDecl, bool) {
	return castNode(n, cst.KindEnumDecl, func(x cst.Node) EnumDecl { return EnumDecl{x} })
}

// Node returns the underlying CST node.
func (v EnumDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v EnumDecl) IsZero() bool { return v.raw.IsZero() }

// VisibilityToken returns the leading `export` or `local` modifier token, if present.
func (v EnumDecl) VisibilityToken() (cst.Token, bool) { return leadingVisibilityToken(v.raw, "enum") }

// Keyword returns the `enum` keyword token, if present.
func (v EnumDecl) Keyword() (cst.Token, bool) { return declKeywordAfterVisibility(v.raw, "enum") }

// NameToken returns the enum name identifier token, if present.
func (v EnumDecl) NameToken() (cst.Token, bool) { return declNameAfterKeyword(v.raw, "enum") }

// LBrace returns the opening '{' token, if present.
func (v EnumDecl) LBrace() (cst.Token, bool) { return firstSymbolText(v.raw, "{") }

// RBrace returns the closing '}' token, if present.
func (v EnumDecl) RBrace() (cst.Token, bool) { return lastSymbolText(v.raw, "}") }

// Visibility returns the parsed VisibilityKind of v.
func (v EnumDecl) Visibility() VisibilityKind {
	tok, ok := v.VisibilityToken()
	if !ok {
		return VisibilityUnset
	}
	if tok.Text() == "export" {
		return VisibilityExport
	}
	return VisibilityLocal
}

// Values yields EnumValueDecl children of v in source order.
func (v EnumDecl) Values() iter.Seq[EnumValueDecl] {
	return childViews(v.raw, cst.KindEnumValueDecl, func(x cst.Node) EnumValueDecl { return EnumValueDecl{x} })
}

// Reserveds yields ReservedDecl children of v in source order.
func (v EnumDecl) Reserveds() iter.Seq[ReservedDecl] {
	return childViews(v.raw, cst.KindReservedDecl, func(x cst.Node) ReservedDecl { return ReservedDecl{x} })
}

// Options yields OptionDecl statements inside v in source order.
func (v EnumDecl) Options() iter.Seq[OptionDecl] {
	return childViews(v.raw, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

// EnumValueDecl is a zero-copy typed view over `<Name> = [-]<Int> [<CompactOptions>] ;`.
type EnumValueDecl struct{ raw cst.Node }

// CastEnumValueDecl wraps n as an EnumValueDecl view when n.Kind() == cst.KindEnumValueDecl.
func CastEnumValueDecl(n cst.Node) (EnumValueDecl, bool) {
	return castNode(n, cst.KindEnumValueDecl, func(x cst.Node) EnumValueDecl { return EnumValueDecl{x} })
}

// Node returns the underlying CST node.
func (v EnumValueDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v EnumValueDecl) IsZero() bool { return v.raw.IsZero() }

// NameToken returns the enum value identifier token, if present.
func (v EnumValueDecl) NameToken() (cst.Token, bool) { return v.raw.FirstChildToken(token.KindIdent) }

// Equals returns the '=' token, if present.
func (v EnumValueDecl) Equals() (cst.Token, bool) { return firstSymbolText(v.raw, "=") }

// Semicolon returns the terminating ';' token, if present.
func (v EnumValueDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

// NumberElement returns the integer or SignedNumber element after '=', if present.
func (v EnumValueDecl) NumberElement() (cst.Element, bool) {
	return findAssignedValueElement(v.raw)
}

// Options returns the trailing `[...]` CompactOptions view on v, if present.
func (v EnumValueDecl) Options() (CompactOptions, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindCompactOptions)
	return CompactOptions{ch}, ok
}

// ServiceDecl is a zero-copy typed view over `service <Name> { ... }`.
type ServiceDecl struct{ raw cst.Node }

// CastServiceDecl wraps n as a ServiceDecl view when n.Kind() == cst.KindServiceDecl.
func CastServiceDecl(n cst.Node) (ServiceDecl, bool) {
	return castNode(n, cst.KindServiceDecl, func(x cst.Node) ServiceDecl { return ServiceDecl{x} })
}

// Node returns the underlying CST node.
func (v ServiceDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v ServiceDecl) IsZero() bool { return v.raw.IsZero() }

// Keyword returns the `service` keyword token, if present.
func (v ServiceDecl) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "service") }

// NameToken returns the service identifier token, if present.
func (v ServiceDecl) NameToken() (cst.Token, bool) { return declNameAfterKeyword(v.raw, "service") }

// LBrace returns the opening '{' token, if present.
func (v ServiceDecl) LBrace() (cst.Token, bool) { return firstSymbolText(v.raw, "{") }

// RBrace returns the closing '}' token, if present.
func (v ServiceDecl) RBrace() (cst.Token, bool) { return lastSymbolText(v.raw, "}") }

// Methods yields MethodDecl children of v in source order.
func (v ServiceDecl) Methods() iter.Seq[MethodDecl] {
	return childViews(v.raw, cst.KindMethodDecl, func(x cst.Node) MethodDecl { return MethodDecl{x} })
}

// Options yields OptionDecl statements inside v in source order.
func (v ServiceDecl) Options() iter.Seq[OptionDecl] {
	return childViews(v.raw, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

// MethodDecl is a zero-copy typed view over `rpc <Name> <MethodType> returns <MethodType> ( ; | { ... } )`.
type MethodDecl struct{ raw cst.Node }

// CastMethodDecl wraps n as a MethodDecl view when n.Kind() == cst.KindMethodDecl.
func CastMethodDecl(n cst.Node) (MethodDecl, bool) {
	return castNode(n, cst.KindMethodDecl, func(x cst.Node) MethodDecl { return MethodDecl{x} })
}

// Node returns the underlying CST node.
func (v MethodDecl) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v MethodDecl) IsZero() bool { return v.raw.IsZero() }

// Keyword returns the `rpc` keyword token, if present.
func (v MethodDecl) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "rpc") }

// ReturnsKeyword returns the `returns` keyword token, if present.
func (v MethodDecl) ReturnsKeyword() (cst.Token, bool) {
	seenInput := false
	for el := range v.raw.Children() {
		if nd, ok := el.AsNode(); ok && nd.Kind() == cst.KindMethodType {
			seenInput = true
			continue
		}
		if !seenInput {
			continue
		}
		if tok, ok := el.AsToken(); ok && tok.Kind() == token.KindIdent && tok.Text() == "returns" {
			return tok, true
		}
	}
	return cst.Token{}, false
}

// LBrace returns the opening '{' token of an option block, if present.
func (v MethodDecl) LBrace() (cst.Token, bool) { return firstSymbolText(v.raw, "{") }

// RBrace returns the closing '}' token of an option block, if present.
func (v MethodDecl) RBrace() (cst.Token, bool) { return lastSymbolText(v.raw, "}") }

// Semicolon returns the terminating ';' token when v has no body block, if present.
func (v MethodDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

// Options yields OptionDecl statements inside v's body block in source order.
func (v MethodDecl) Options() iter.Seq[OptionDecl] {
	return childViews(v.raw, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

// NameToken returns the RPC method identifier token, if present.
func (v MethodDecl) NameToken() (cst.Token, bool) {
	seenRPC := false
	for el := range v.raw.Children() {
		if nd, ok := el.AsNode(); ok && nd.Kind() == cst.KindMethodType {
			break
		}
		tok, ok := el.AsToken()
		if !ok || tok.Kind() != token.KindIdent {
			continue
		}
		if !seenRPC && tok.Text() == "rpc" {
			seenRPC = true
			continue
		}
		return tok, true
	}
	return cst.Token{}, false
}

// Input returns the request MethodType view, if present.
func (v MethodDecl) Input() (MethodType, bool) {
	for ch := range v.raw.ChildNodes() {
		if ch.Kind() == cst.KindMethodType {
			return MethodType{ch}, true
		}
	}
	return MethodType{}, false
}

// Output returns the response MethodType view, if present.
func (v MethodDecl) Output() (MethodType, bool) {
	seenFirst := false
	for ch := range v.raw.ChildNodes() {
		if ch.Kind() == cst.KindMethodType {
			if !seenFirst {
				seenFirst = true
				continue
			}
			return MethodType{ch}, true
		}
	}
	return MethodType{}, false
}

// MethodType is a zero-copy typed view over `( [stream] <TypeRef> )`.
type MethodType struct{ raw cst.Node }

// CastMethodType wraps n as a MethodType view when n.Kind() == cst.KindMethodType.
func CastMethodType(n cst.Node) (MethodType, bool) {
	return castNode(n, cst.KindMethodType, func(x cst.Node) MethodType { return MethodType{x} })
}

// Node returns the underlying CST node.
func (v MethodType) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v MethodType) IsZero() bool { return v.raw.IsZero() }

// LParen returns the opening '(' token, if present.
func (v MethodType) LParen() (cst.Token, bool) { return firstSymbolText(v.raw, "(") }

// RParen returns the closing ')' token, if present.
func (v MethodType) RParen() (cst.Token, bool) { return lastSymbolText(v.raw, ")") }

// StreamKeyword returns the `stream` keyword token, if present.
func (v MethodType) StreamKeyword() (cst.Token, bool) { return firstIdentText(v.raw, "stream") }

// IsStreaming reports whether v specifies `stream`.
func (v MethodType) IsStreaming() bool {
	_, ok := v.StreamKeyword()
	return ok
}

// TypeRef returns the message TypeRef view inside v, if present.
func (v MethodType) TypeRef() (TypeRef, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindTypeRef)
	return TypeRef{ch}, ok
}

// MessageLiteral is a zero-copy typed view over `{ ... }` or `< ... >`
// aggregate option values.
type MessageLiteral struct{ raw cst.Node }

// CastMessageLiteral wraps n as a MessageLiteral view when n.Kind() == cst.KindMessageLiteral.
func CastMessageLiteral(n cst.Node) (MessageLiteral, bool) {
	return castNode(n, cst.KindMessageLiteral, func(x cst.Node) MessageLiteral { return MessageLiteral{x} })
}

// Node returns the underlying CST node.
func (v MessageLiteral) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v MessageLiteral) IsZero() bool { return v.raw.IsZero() }

// OpenDelimiter returns the opening '{' or '<' token, if present.
func (v MessageLiteral) OpenDelimiter() (cst.Token, bool) {
	for tok := range v.raw.ChildTokens() {
		if tok.Kind() == token.KindSymbol && (tok.Text() == "{" || tok.Text() == "<") {
			return tok, true
		}
	}
	return cst.Token{}, false
}

// CloseDelimiter returns the closing '}' or '>' token, if present.
func (v MessageLiteral) CloseDelimiter() (cst.Token, bool) {
	var last cst.Token
	found := false
	for tok := range v.raw.ChildTokens() {
		if tok.Kind() == token.KindSymbol && (tok.Text() == "}" || tok.Text() == ">") {
			last = tok
			found = true
		}
	}
	return last, found
}

// IsAngleBracketed reports whether v uses `< ... >` delimiters.
func (v MessageLiteral) IsAngleBracketed() bool {
	open, ok := v.OpenDelimiter()
	return ok && open.Text() == "<"
}

// Fields yields MessageField entries inside v in source order.
func (v MessageLiteral) Fields() iter.Seq[MessageField] {
	return childViews(v.raw, cst.KindMessageField, func(x cst.Node) MessageField { return MessageField{x} })
}

// MessageField is a zero-copy typed view over `<MessageFieldName> [:] <Value> [,|;]`.
type MessageField struct{ raw cst.Node }

// CastMessageField wraps n as a MessageField view when n.Kind() == cst.KindMessageField.
func CastMessageField(n cst.Node) (MessageField, bool) {
	return castNode(n, cst.KindMessageField, func(x cst.Node) MessageField { return MessageField{x} })
}

// Node returns the underlying CST node.
func (v MessageField) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v MessageField) IsZero() bool { return v.raw.IsZero() }

// Colon returns the optional ':' separator token, if present.
func (v MessageField) Colon() (cst.Token, bool) { return firstSymbolText(v.raw, ":") }

// Name returns the MessageFieldName child view of v, if present.
func (v MessageField) Name() (MessageFieldName, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindMessageFieldName)
	return MessageFieldName{ch}, ok
}

// ValueElement returns the assigned field value CST element, if present.
func (v MessageField) ValueElement() (cst.Element, bool) {
	seenName := false
	for el := range v.raw.Children() {
		if nd, ok := el.AsNode(); ok {
			if !seenName && nd.Kind() == cst.KindMessageFieldName {
				seenName = true
				continue
			}
			if nd.Kind() != cst.KindError {
				return el, true
			}
			continue
		}
		if !seenName {
			continue
		}
		tok, _ := el.AsToken()
		if tok.Kind() == token.KindSymbol && (tok.Text() == ":" || tok.Text() == "," || tok.Text() == ";") {
			continue
		}
		return el, true
	}
	return cst.Element{}, false
}

// Separator returns the trailing ',' or ';' separator token, if present.
func (v MessageField) Separator() (cst.Token, bool) {
	for tok := range v.raw.ChildTokens() {
		if tok.Kind() == token.KindSymbol && (tok.Text() == "," || tok.Text() == ";") {
			return tok, true
		}
	}
	return cst.Token{}, false
}

// MessageFieldName is a zero-copy typed view over `ident` or `[ ... ]` inside a
// textformat MessageLiteral.
type MessageFieldName struct{ raw cst.Node }

// CastMessageFieldName wraps n as a MessageFieldName view when n.Kind() == cst.KindMessageFieldName.
func CastMessageFieldName(n cst.Node) (MessageFieldName, bool) {
	return castNode(n, cst.KindMessageFieldName, func(x cst.Node) MessageFieldName { return MessageFieldName{x} })
}

// Node returns the underlying CST node.
func (v MessageFieldName) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v MessageFieldName) IsZero() bool { return v.raw.IsZero() }

// LBrack returns the opening '[' token for bracketed extension/Any names, if present.
func (v MessageFieldName) LBrack() (cst.Token, bool) { return firstSymbolText(v.raw, "[") }

// RBrack returns the closing ']' token for bracketed extension/Any names, if present.
func (v MessageFieldName) RBrack() (cst.Token, bool) { return lastSymbolText(v.raw, "]") }

// IdentToken returns the bare field identifier token when v is not bracketed.
func (v MessageFieldName) IdentToken() (cst.Token, bool) {
	return v.raw.FirstChildToken(token.KindIdent)
}

// IsBracketed reports whether v uses `[ ... ]` extension or Any type-URL syntax.
func (v MessageFieldName) IsBracketed() bool {
	_, ok := v.LBrack()
	return ok
}

// BracketedText returns the concatenated KindURLChars text inside `[ ... ]`.
func (v MessageFieldName) BracketedText() string {
	var b strings.Builder
	for tok := range v.raw.ChildTokens() {
		if tok.Kind() == token.KindURLChars {
			b.WriteString(tok.Text())
		}
	}
	return b.String()
}

// SplitBracketed splits `[ ... ]` at the last '/' into (urlPrefix, fullTypeName),
// where urlPrefix includes the trailing '/' (or is "" when no '/' is present).
func (v MessageFieldName) SplitBracketed() (urlPrefix string, fullTypeName string) {
	text := v.BracketedText()
	slash := strings.LastIndexByte(text, '/')
	if slash < 0 {
		return "", text
	}
	return text[:slash+1], text[slash+1:]
}

// ArrayLiteral is a zero-copy typed view over `[ <Value>, ... ]` inside a
// textformat MessageLiteral.
type ArrayLiteral struct{ raw cst.Node }

// CastArrayLiteral wraps n as an ArrayLiteral view when n.Kind() == cst.KindArrayLiteral.
func CastArrayLiteral(n cst.Node) (ArrayLiteral, bool) {
	return castNode(n, cst.KindArrayLiteral, func(x cst.Node) ArrayLiteral { return ArrayLiteral{x} })
}

// Node returns the underlying CST node.
func (v ArrayLiteral) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v ArrayLiteral) IsZero() bool { return v.raw.IsZero() }

// LBrack returns the opening '[' token, if present.
func (v ArrayLiteral) LBrack() (cst.Token, bool) { return firstSymbolText(v.raw, "[") }

// RBrack returns the closing ']' token, if present.
func (v ArrayLiteral) RBrack() (cst.Token, bool) { return lastSymbolText(v.raw, "]") }

// Elements yields value elements inside v (excluding '[', ']', ',', and recovered error nodes).
func (v ArrayLiteral) Elements() iter.Seq[cst.Element] {
	return func(yield func(cst.Element) bool) {
		for el := range v.raw.Children() {
			if tok, ok := el.AsToken(); ok {
				if tok.Kind() == token.KindSymbol && (tok.Text() == "[" || tok.Text() == "]" || tok.Text() == ",") {
					continue
				}
				if !yield(el) {
					return
				}
				continue
			}
			if nd, ok := el.AsNode(); ok && nd.Kind() != cst.KindError {
				if !yield(el) {
					return
				}
			}
		}
	}
}

// ErrorNode is a zero-copy typed view over a recovered KindError CST node.
type ErrorNode struct{ raw cst.Node }

// CastErrorNode wraps n as an ErrorNode view when n.Kind() == cst.KindError.
func CastErrorNode(n cst.Node) (ErrorNode, bool) {
	return castNode(n, cst.KindError, func(x cst.Node) ErrorNode { return ErrorNode{x} })
}

// Node returns the underlying CST node.
func (v ErrorNode) Node() cst.Node { return v.raw }

// IsZero reports whether v is the zero view.
func (v ErrorNode) IsZero() bool { return v.raw.IsZero() }

// ParseSignedInt32Element parses a CST integer token or SignedNumber element
// into a signed 32-bit integer (`[-2147483648, 2147483647]`), returning false
// on non-integer elements, incomplete hex prefixes (`0x`/`0X`), or overflow.
func ParseSignedInt32Element(el cst.Element) (int32, bool) {
	v, ok := ParseSignedInt64Element(el)
	if !ok || v < math.MinInt32 || v > math.MaxInt32 {
		return 0, false
	}
	return int32(v), true
}

// ParseSignedInt64Element parses a CST integer token or SignedNumber element
// into a signed 64-bit integer (`[-9223372036854775808, 9223372036854775807]`),
// returning false on non-integer elements, incomplete hex prefixes (`0x`/`0X`),
// or overflow.
func ParseSignedInt64Element(el cst.Element) (int64, bool) {
	neg := false
	var tok cst.Token
	if t, ok := el.AsToken(); ok {
		tok = t
	} else if nd, nOK := el.AsNode(); nOK {
		sn, sOK := CastSignedNumber(nd)
		if !sOK {
			return 0, false
		}
		_, neg = sn.Minus()
		var lOK bool
		tok, lOK = sn.Literal()
		if !lOK {
			return 0, false
		}
	} else {
		return 0, false
	}
	if tok.Kind() != token.KindInt {
		return 0, false
	}
	raw := tok.Text()
	if raw == "" || raw == "0x" || raw == "0X" {
		return 0, false
	}
	var maxMag uint64 = math.MaxInt64
	if neg {
		maxMag = 1 << 63
	}
	u, ok := token.ParseUintLiteral(raw, maxMag)
	if !ok {
		return 0, false
	}
	if neg {
		if u == 1<<63 {
			return math.MinInt64, true
		}
		return -int64(u), true
	}
	return int64(u), true
}
