package syntax

import (
	"iter"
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

func CastFile(n cst.Node) (File, bool) {
	return castNode(n, cst.KindFile, func(x cst.Node) File { return File{x} })
}
func (v File) Node() cst.Node { return v.raw }
func (v File) IsZero() bool   { return v.raw.IsZero() }

func (v File) Syntax() (SyntaxDecl, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindSyntaxDecl)
	return SyntaxDecl{ch}, ok
}

func (v File) Edition() (EditionDecl, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindEditionDecl)
	return EditionDecl{ch}, ok
}

func (v File) Packages() iter.Seq[PackageDecl] {
	return childViews(v.raw, cst.KindPackageDecl, func(x cst.Node) PackageDecl { return PackageDecl{x} })
}

func (v File) Imports() iter.Seq[ImportDecl] {
	return childViews(v.raw, cst.KindImportDecl, func(x cst.Node) ImportDecl { return ImportDecl{x} })
}

func (v File) Options() iter.Seq[OptionDecl] {
	return childViews(v.raw, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

func (v File) Messages() iter.Seq[MessageDecl] {
	return childViews(v.raw, cst.KindMessageDecl, func(x cst.Node) MessageDecl { return MessageDecl{x} })
}

func (v File) Enums() iter.Seq[EnumDecl] {
	return childViews(v.raw, cst.KindEnumDecl, func(x cst.Node) EnumDecl { return EnumDecl{x} })
}

func (v File) Services() iter.Seq[ServiceDecl] {
	return childViews(v.raw, cst.KindServiceDecl, func(x cst.Node) ServiceDecl { return ServiceDecl{x} })
}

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

func CastEmptyDecl(n cst.Node) (EmptyDecl, bool) {
	return castNode(n, cst.KindEmptyDecl, func(x cst.Node) EmptyDecl { return EmptyDecl{x} })
}
func (v EmptyDecl) Node() cst.Node               { return v.raw }
func (v EmptyDecl) IsZero() bool                 { return v.raw.IsZero() }
func (v EmptyDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

// SyntaxDecl is a zero-copy typed view over `syntax = "..." ;`.
type SyntaxDecl struct{ raw cst.Node }

func CastSyntaxDecl(n cst.Node) (SyntaxDecl, bool) {
	return castNode(n, cst.KindSyntaxDecl, func(x cst.Node) SyntaxDecl { return SyntaxDecl{x} })
}
func (v SyntaxDecl) Node() cst.Node               { return v.raw }
func (v SyntaxDecl) IsZero() bool                 { return v.raw.IsZero() }
func (v SyntaxDecl) Keyword() (cst.Token, bool)   { return firstIdentText(v.raw, "syntax") }
func (v SyntaxDecl) Equals() (cst.Token, bool)    { return firstSymbolText(v.raw, "=") }
func (v SyntaxDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

func (v SyntaxDecl) Value() (StringLiteral, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindStringLiteral)
	return StringLiteral{ch}, ok
}

func (v SyntaxDecl) Unquoted() (string, bool) {
	lit, ok := v.Value()
	if !ok {
		return "", false
	}
	return lit.Unescaped()
}

// EditionDecl is a zero-copy typed view over `edition = "..." ;`.
type EditionDecl struct{ raw cst.Node }

func CastEditionDecl(n cst.Node) (EditionDecl, bool) {
	return castNode(n, cst.KindEditionDecl, func(x cst.Node) EditionDecl { return EditionDecl{x} })
}
func (v EditionDecl) Node() cst.Node               { return v.raw }
func (v EditionDecl) IsZero() bool                 { return v.raw.IsZero() }
func (v EditionDecl) Keyword() (cst.Token, bool)   { return firstIdentText(v.raw, "edition") }
func (v EditionDecl) Equals() (cst.Token, bool)    { return firstSymbolText(v.raw, "=") }
func (v EditionDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

func (v EditionDecl) Value() (StringLiteral, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindStringLiteral)
	return StringLiteral{ch}, ok
}

func (v EditionDecl) Unquoted() (string, bool) {
	lit, ok := v.Value()
	if !ok {
		return "", false
	}
	return lit.Unescaped()
}

// PackageDecl is a zero-copy typed view over `package a.b.c ;`.
type PackageDecl struct{ raw cst.Node }

func CastPackageDecl(n cst.Node) (PackageDecl, bool) {
	return castNode(n, cst.KindPackageDecl, func(x cst.Node) PackageDecl { return PackageDecl{x} })
}
func (v PackageDecl) Node() cst.Node               { return v.raw }
func (v PackageDecl) IsZero() bool                 { return v.raw.IsZero() }
func (v PackageDecl) Keyword() (cst.Token, bool)   { return firstIdentText(v.raw, "package") }
func (v PackageDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

func (v PackageDecl) Name() (QualifiedIdent, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindQualifiedIdent)
	return QualifiedIdent{ch}, ok
}

// ImportDecl is a zero-copy typed view over `import [public|weak|option] "..." ;`.
type ImportDecl struct{ raw cst.Node }

func CastImportDecl(n cst.Node) (ImportDecl, bool) {
	return castNode(n, cst.KindImportDecl, func(x cst.Node) ImportDecl { return ImportDecl{x} })
}
func (v ImportDecl) Node() cst.Node               { return v.raw }
func (v ImportDecl) IsZero() bool                 { return v.raw.IsZero() }
func (v ImportDecl) Keyword() (cst.Token, bool)   { return firstIdentText(v.raw, "import") }
func (v ImportDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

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

func (v ImportDecl) Path() (StringLiteral, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindStringLiteral)
	return StringLiteral{ch}, ok
}

func (v ImportDecl) UnquotedPath() (string, bool) {
	lit, ok := v.Path()
	if !ok {
		return "", false
	}
	return lit.Unescaped()
}

// OptionDecl is a zero-copy typed view over `option <OptionName> = <Value> ;`.
type OptionDecl struct{ raw cst.Node }

func CastOptionDecl(n cst.Node) (OptionDecl, bool) {
	return castNode(n, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}
func (v OptionDecl) Node() cst.Node               { return v.raw }
func (v OptionDecl) IsZero() bool                 { return v.raw.IsZero() }
func (v OptionDecl) Keyword() (cst.Token, bool)   { return firstIdentText(v.raw, "option") }
func (v OptionDecl) Equals() (cst.Token, bool)    { return firstSymbolText(v.raw, "=") }
func (v OptionDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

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

func CastCompactOptions(n cst.Node) (CompactOptions, bool) {
	return castNode(n, cst.KindCompactOptions, func(x cst.Node) CompactOptions { return CompactOptions{x} })
}
func (v CompactOptions) Node() cst.Node            { return v.raw }
func (v CompactOptions) IsZero() bool              { return v.raw.IsZero() }
func (v CompactOptions) LBrack() (cst.Token, bool) { return firstSymbolText(v.raw, "[") }
func (v CompactOptions) RBrack() (cst.Token, bool) { return lastSymbolText(v.raw, "]") }

func (v CompactOptions) Entries() iter.Seq[OptionAssign] {
	return childViews(v.raw, cst.KindOptionAssign, func(x cst.Node) OptionAssign { return OptionAssign{x} })
}

// OptionAssign is a zero-copy typed view over `<OptionName> = <Value>` inside
// CompactOptions.
type OptionAssign struct{ raw cst.Node }

func CastOptionAssign(n cst.Node) (OptionAssign, bool) {
	return castNode(n, cst.KindOptionAssign, func(x cst.Node) OptionAssign { return OptionAssign{x} })
}
func (v OptionAssign) Node() cst.Node            { return v.raw }
func (v OptionAssign) IsZero() bool              { return v.raw.IsZero() }
func (v OptionAssign) Equals() (cst.Token, bool) { return firstSymbolText(v.raw, "=") }

func (v OptionAssign) Name() (OptionName, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindOptionName)
	return OptionName{ch}, ok
}

func (v OptionAssign) ValueElement() (cst.Element, bool) {
	return findAssignedValueElement(v.raw)
}

// OptionName is a zero-copy typed view over `<OptionNamePart> { . <OptionNamePart> }`.
type OptionName struct{ raw cst.Node }

func CastOptionName(n cst.Node) (OptionName, bool) {
	return castNode(n, cst.KindOptionName, func(x cst.Node) OptionName { return OptionName{x} })
}
func (v OptionName) Node() cst.Node { return v.raw }
func (v OptionName) IsZero() bool   { return v.raw.IsZero() }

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

func CastOptionNamePart(n cst.Node) (OptionNamePart, bool) {
	return castNode(n, cst.KindOptionNamePart, func(x cst.Node) OptionNamePart { return OptionNamePart{x} })
}
func (v OptionNamePart) Node() cst.Node            { return v.raw }
func (v OptionNamePart) IsZero() bool              { return v.raw.IsZero() }
func (v OptionNamePart) LParen() (cst.Token, bool) { return firstSymbolText(v.raw, "(") }
func (v OptionNamePart) RParen() (cst.Token, bool) { return lastSymbolText(v.raw, ")") }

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

func CastQualifiedIdent(n cst.Node) (QualifiedIdent, bool) {
	return castNode(n, cst.KindQualifiedIdent, func(x cst.Node) QualifiedIdent { return QualifiedIdent{x} })
}
func (v QualifiedIdent) Node() cst.Node { return v.raw }
func (v QualifiedIdent) IsZero() bool   { return v.raw.IsZero() }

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

func (v QualifiedIdent) IsRootQualified() bool {
	_, ok := v.LeadingDot()
	return ok
}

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

func CastStringLiteral(n cst.Node) (StringLiteral, bool) {
	return castNode(n, cst.KindStringLiteral, func(x cst.Node) StringLiteral { return StringLiteral{x} })
}
func (v StringLiteral) Node() cst.Node { return v.raw }
func (v StringLiteral) IsZero() bool   { return v.raw.IsZero() }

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

func CastSignedNumber(n cst.Node) (SignedNumber, bool) {
	return castNode(n, cst.KindSignedNumber, func(x cst.Node) SignedNumber { return SignedNumber{x} })
}
func (v SignedNumber) Node() cst.Node           { return v.raw }
func (v SignedNumber) IsZero() bool             { return v.raw.IsZero() }
func (v SignedNumber) Minus() (cst.Token, bool) { return firstSymbolText(v.raw, "-") }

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

func CastMessageDecl(n cst.Node) (MessageDecl, bool) {
	return castNode(n, cst.KindMessageDecl, func(x cst.Node) MessageDecl { return MessageDecl{x} })
}
func (v MessageDecl) Node() cst.Node            { return v.raw }
func (v MessageDecl) IsZero() bool              { return v.raw.IsZero() }
func (v MessageDecl) LBrace() (cst.Token, bool) { return firstSymbolText(v.raw, "{") }
func (v MessageDecl) RBrace() (cst.Token, bool) { return lastSymbolText(v.raw, "}") }

func (v MessageDecl) VisibilityToken() (cst.Token, bool) {
	return leadingVisibilityToken(v.raw, "message")
}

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

func (v MessageDecl) Keyword() (cst.Token, bool) {
	return declKeywordAfterVisibility(v.raw, "message")
}

func (v MessageDecl) NameToken() (cst.Token, bool) {
	return declNameAfterKeyword(v.raw, "message")
}

func (v MessageDecl) Fields() iter.Seq[FieldDecl] {
	return childViews(v.raw, cst.KindFieldDecl, func(x cst.Node) FieldDecl { return FieldDecl{x} })
}

func (v MessageDecl) Groups() iter.Seq[GroupDecl] {
	return childViews(v.raw, cst.KindGroupDecl, func(x cst.Node) GroupDecl { return GroupDecl{x} })
}

func (v MessageDecl) Oneofs() iter.Seq[OneofDecl] {
	return childViews(v.raw, cst.KindOneofDecl, func(x cst.Node) OneofDecl { return OneofDecl{x} })
}

func (v MessageDecl) Messages() iter.Seq[MessageDecl] {
	return childViews(v.raw, cst.KindMessageDecl, func(x cst.Node) MessageDecl { return MessageDecl{x} })
}

func (v MessageDecl) Enums() iter.Seq[EnumDecl] {
	return childViews(v.raw, cst.KindEnumDecl, func(x cst.Node) EnumDecl { return EnumDecl{x} })
}

func (v MessageDecl) Extends() iter.Seq[ExtendDecl] {
	return childViews(v.raw, cst.KindExtendDecl, func(x cst.Node) ExtendDecl { return ExtendDecl{x} })
}

func (v MessageDecl) Extensions() iter.Seq[ExtensionsDecl] {
	return childViews(v.raw, cst.KindExtensionsDecl, func(x cst.Node) ExtensionsDecl { return ExtensionsDecl{x} })
}

func (v MessageDecl) Reserveds() iter.Seq[ReservedDecl] {
	return childViews(v.raw, cst.KindReservedDecl, func(x cst.Node) ReservedDecl { return ReservedDecl{x} })
}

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

func CastFieldDecl(n cst.Node) (FieldDecl, bool) {
	return castNode(n, cst.KindFieldDecl, func(x cst.Node) FieldDecl { return FieldDecl{x} })
}
func (v FieldDecl) Node() cst.Node               { return v.raw }
func (v FieldDecl) IsZero() bool                 { return v.raw.IsZero() }
func (v FieldDecl) Equals() (cst.Token, bool)    { return firstSymbolText(v.raw, "=") }
func (v FieldDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

func (v FieldDecl) LabelToken() (cst.Token, bool) {
	return leadingFieldLabelToken(v.raw)
}

func (v FieldDecl) Label() FieldLabel {
	return parseFieldLabelToken(v.LabelToken())
}

func (v FieldDecl) MapType() (MapType, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindMapType)
	return MapType{ch}, ok
}

func (v FieldDecl) TypeRef() (TypeRef, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindTypeRef)
	return TypeRef{ch}, ok
}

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

func (v FieldDecl) TagToken() (cst.Token, bool) {
	return v.raw.FirstChildToken(token.KindInt)
}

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

func CastGroupDecl(n cst.Node) (GroupDecl, bool) {
	return castNode(n, cst.KindGroupDecl, func(x cst.Node) GroupDecl { return GroupDecl{x} })
}
func (v GroupDecl) Node() cst.Node            { return v.raw }
func (v GroupDecl) IsZero() bool              { return v.raw.IsZero() }
func (v GroupDecl) Equals() (cst.Token, bool) { return firstSymbolText(v.raw, "=") }
func (v GroupDecl) LBrace() (cst.Token, bool) { return firstSymbolText(v.raw, "{") }
func (v GroupDecl) RBrace() (cst.Token, bool) { return lastSymbolText(v.raw, "}") }

func (v GroupDecl) LabelToken() (cst.Token, bool) { return leadingFieldLabelToken(v.raw) }
func (v GroupDecl) Label() FieldLabel             { return parseFieldLabelToken(v.LabelToken()) }

func (v GroupDecl) Keyword() (cst.Token, bool) {
	if tr, ok := v.raw.FirstChildNode(cst.KindTypeRef); ok {
		return tr.FirstChildToken(token.KindIdent)
	}
	return firstIdentText(v.raw, "group")
}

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

func (v GroupDecl) TagToken() (cst.Token, bool) { return v.raw.FirstChildToken(token.KindInt) }

func (v GroupDecl) Options() (CompactOptions, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindCompactOptions)
	return CompactOptions{ch}, ok
}

func (v GroupDecl) Fields() iter.Seq[FieldDecl] {
	return childViews(v.raw, cst.KindFieldDecl, func(x cst.Node) FieldDecl { return FieldDecl{x} })
}

func (v GroupDecl) Groups() iter.Seq[GroupDecl] {
	return childViews(v.raw, cst.KindGroupDecl, func(x cst.Node) GroupDecl { return GroupDecl{x} })
}

func (v GroupDecl) Oneofs() iter.Seq[OneofDecl] {
	return childViews(v.raw, cst.KindOneofDecl, func(x cst.Node) OneofDecl { return OneofDecl{x} })
}

func (v GroupDecl) Messages() iter.Seq[MessageDecl] {
	return childViews(v.raw, cst.KindMessageDecl, func(x cst.Node) MessageDecl { return MessageDecl{x} })
}

func (v GroupDecl) Enums() iter.Seq[EnumDecl] {
	return childViews(v.raw, cst.KindEnumDecl, func(x cst.Node) EnumDecl { return EnumDecl{x} })
}

func (v GroupDecl) Extends() iter.Seq[ExtendDecl] {
	return childViews(v.raw, cst.KindExtendDecl, func(x cst.Node) ExtendDecl { return ExtendDecl{x} })
}

func (v GroupDecl) Extensions() iter.Seq[ExtensionsDecl] {
	return childViews(v.raw, cst.KindExtensionsDecl, func(x cst.Node) ExtensionsDecl { return ExtensionsDecl{x} })
}

func (v GroupDecl) Reserveds() iter.Seq[ReservedDecl] {
	return childViews(v.raw, cst.KindReservedDecl, func(x cst.Node) ReservedDecl { return ReservedDecl{x} })
}

func (v GroupDecl) BodyOptions() iter.Seq[OptionDecl] {
	return childViews(v.raw, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

// MapType is a zero-copy typed view over `map < <TypeRef> , <TypeRef> >`.
type MapType struct{ raw cst.Node }

func CastMapType(n cst.Node) (MapType, bool) {
	return castNode(n, cst.KindMapType, func(x cst.Node) MapType { return MapType{x} })
}
func (v MapType) Node() cst.Node             { return v.raw }
func (v MapType) IsZero() bool               { return v.raw.IsZero() }
func (v MapType) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "map") }
func (v MapType) LAngle() (cst.Token, bool)  { return firstSymbolText(v.raw, "<") }
func (v MapType) Comma() (cst.Token, bool)   { return firstSymbolText(v.raw, ",") }
func (v MapType) RAngle() (cst.Token, bool)  { return lastSymbolText(v.raw, ">") }

func (v MapType) KeyType() (TypeRef, bool) {
	for ch := range v.raw.ChildNodes() {
		if ch.Kind() == cst.KindTypeRef {
			return TypeRef{ch}, true
		}
	}
	return TypeRef{}, false
}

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

func CastTypeRef(n cst.Node) (TypeRef, bool) {
	return castNode(n, cst.KindTypeRef, func(x cst.Node) TypeRef { return TypeRef{x} })
}
func (v TypeRef) Node() cst.Node { return v.raw }
func (v TypeRef) IsZero() bool   { return v.raw.IsZero() }

func (v TypeRef) Qualified() (QualifiedIdent, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindQualifiedIdent)
	return QualifiedIdent{ch}, ok
}

func (v TypeRef) SingleToken() (cst.Token, bool) {
	return v.raw.FirstChildToken(token.KindIdent)
}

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

func CastOneofDecl(n cst.Node) (OneofDecl, bool) {
	return castNode(n, cst.KindOneofDecl, func(x cst.Node) OneofDecl { return OneofDecl{x} })
}
func (v OneofDecl) Node() cst.Node               { return v.raw }
func (v OneofDecl) IsZero() bool                 { return v.raw.IsZero() }
func (v OneofDecl) Keyword() (cst.Token, bool)   { return firstIdentText(v.raw, "oneof") }
func (v OneofDecl) NameToken() (cst.Token, bool) { return declNameAfterKeyword(v.raw, "oneof") }
func (v OneofDecl) LBrace() (cst.Token, bool)    { return firstSymbolText(v.raw, "{") }
func (v OneofDecl) RBrace() (cst.Token, bool)    { return lastSymbolText(v.raw, "}") }

func (v OneofDecl) Fields() iter.Seq[FieldDecl] {
	return childViews(v.raw, cst.KindFieldDecl, func(x cst.Node) FieldDecl { return FieldDecl{x} })
}

func (v OneofDecl) Groups() iter.Seq[GroupDecl] {
	return childViews(v.raw, cst.KindGroupDecl, func(x cst.Node) GroupDecl { return GroupDecl{x} })
}

func (v OneofDecl) Options() iter.Seq[OptionDecl] {
	return childViews(v.raw, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

// ExtensionsDecl is a zero-copy typed view over `extensions <ExtensionRange>, ... [<CompactOptions>] ;`.
type ExtensionsDecl struct{ raw cst.Node }

func CastExtensionsDecl(n cst.Node) (ExtensionsDecl, bool) {
	return castNode(n, cst.KindExtensionsDecl, func(x cst.Node) ExtensionsDecl { return ExtensionsDecl{x} })
}
func (v ExtensionsDecl) Node() cst.Node               { return v.raw }
func (v ExtensionsDecl) IsZero() bool                 { return v.raw.IsZero() }
func (v ExtensionsDecl) Keyword() (cst.Token, bool)   { return firstIdentText(v.raw, "extensions") }
func (v ExtensionsDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

func (v ExtensionsDecl) Ranges() iter.Seq[ExtensionRange] {
	return childViews(v.raw, cst.KindExtensionRange, func(x cst.Node) ExtensionRange { return ExtensionRange{x} })
}

func (v ExtensionsDecl) Options() (CompactOptions, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindCompactOptions)
	return CompactOptions{ch}, ok
}

// ExtensionRange is a zero-copy typed view over `<Int> [ to (<Int> | max) ]`.
type ExtensionRange struct{ raw cst.Node }

func CastExtensionRange(n cst.Node) (ExtensionRange, bool) {
	return castNode(n, cst.KindExtensionRange, func(x cst.Node) ExtensionRange { return ExtensionRange{x} })
}
func (v ExtensionRange) Node() cst.Node                { return v.raw }
func (v ExtensionRange) IsZero() bool                  { return v.raw.IsZero() }
func (v ExtensionRange) StartToken() (cst.Token, bool) { return v.raw.FirstChildToken(token.KindInt) }
func (v ExtensionRange) ToKeyword() (cst.Token, bool)  { return firstIdentText(v.raw, "to") }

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

func (v ExtensionRange) IsMax() bool {
	end, ok := v.EndToken()
	return ok && end.Kind() == token.KindIdent && end.Text() == "max"
}

// ReservedDecl is a zero-copy typed view over `reserved ... ;` in messages and
// enums.
type ReservedDecl struct{ raw cst.Node }

func CastReservedDecl(n cst.Node) (ReservedDecl, bool) {
	return castNode(n, cst.KindReservedDecl, func(x cst.Node) ReservedDecl { return ReservedDecl{x} })
}
func (v ReservedDecl) Node() cst.Node               { return v.raw }
func (v ReservedDecl) IsZero() bool                 { return v.raw.IsZero() }
func (v ReservedDecl) Keyword() (cst.Token, bool)   { return firstIdentText(v.raw, "reserved") }
func (v ReservedDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

func (v ReservedDecl) Ranges() iter.Seq[ReservedRange] {
	return childViews(v.raw, cst.KindReservedRange, func(x cst.Node) ReservedRange { return ReservedRange{x} })
}

func (v ReservedDecl) StringNames() iter.Seq[StringLiteral] {
	return childViews(v.raw, cst.KindStringLiteral, func(x cst.Node) StringLiteral { return StringLiteral{x} })
}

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

func CastReservedRange(n cst.Node) (ReservedRange, bool) {
	return castNode(n, cst.KindReservedRange, func(x cst.Node) ReservedRange { return ReservedRange{x} })
}
func (v ReservedRange) Node() cst.Node               { return v.raw }
func (v ReservedRange) IsZero() bool                 { return v.raw.IsZero() }
func (v ReservedRange) ToKeyword() (cst.Token, bool) { return firstIdentText(v.raw, "to") }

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

func CastExtendDecl(n cst.Node) (ExtendDecl, bool) {
	return castNode(n, cst.KindExtendDecl, func(x cst.Node) ExtendDecl { return ExtendDecl{x} })
}
func (v ExtendDecl) Node() cst.Node             { return v.raw }
func (v ExtendDecl) IsZero() bool               { return v.raw.IsZero() }
func (v ExtendDecl) Keyword() (cst.Token, bool) { return firstIdentText(v.raw, "extend") }
func (v ExtendDecl) LBrace() (cst.Token, bool)  { return firstSymbolText(v.raw, "{") }
func (v ExtendDecl) RBrace() (cst.Token, bool)  { return lastSymbolText(v.raw, "}") }

func (v ExtendDecl) Extendee() (TypeRef, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindTypeRef)
	return TypeRef{ch}, ok
}

func (v ExtendDecl) Fields() iter.Seq[FieldDecl] {
	return childViews(v.raw, cst.KindFieldDecl, func(x cst.Node) FieldDecl { return FieldDecl{x} })
}

func (v ExtendDecl) Groups() iter.Seq[GroupDecl] {
	return childViews(v.raw, cst.KindGroupDecl, func(x cst.Node) GroupDecl { return GroupDecl{x} })
}

// EnumDecl is a zero-copy typed view over `[export|local] enum <Name> { ... }`.
type EnumDecl struct{ raw cst.Node }

func CastEnumDecl(n cst.Node) (EnumDecl, bool) {
	return castNode(n, cst.KindEnumDecl, func(x cst.Node) EnumDecl { return EnumDecl{x} })
}
func (v EnumDecl) Node() cst.Node                     { return v.raw }
func (v EnumDecl) IsZero() bool                       { return v.raw.IsZero() }
func (v EnumDecl) VisibilityToken() (cst.Token, bool) { return leadingVisibilityToken(v.raw, "enum") }
func (v EnumDecl) Keyword() (cst.Token, bool)         { return declKeywordAfterVisibility(v.raw, "enum") }
func (v EnumDecl) NameToken() (cst.Token, bool)       { return declNameAfterKeyword(v.raw, "enum") }
func (v EnumDecl) LBrace() (cst.Token, bool)          { return firstSymbolText(v.raw, "{") }
func (v EnumDecl) RBrace() (cst.Token, bool)          { return lastSymbolText(v.raw, "}") }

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

func (v EnumDecl) Values() iter.Seq[EnumValueDecl] {
	return childViews(v.raw, cst.KindEnumValueDecl, func(x cst.Node) EnumValueDecl { return EnumValueDecl{x} })
}

func (v EnumDecl) Reserveds() iter.Seq[ReservedDecl] {
	return childViews(v.raw, cst.KindReservedDecl, func(x cst.Node) ReservedDecl { return ReservedDecl{x} })
}

func (v EnumDecl) Options() iter.Seq[OptionDecl] {
	return childViews(v.raw, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

// EnumValueDecl is a zero-copy typed view over `<Name> = [-]<Int> [<CompactOptions>] ;`.
type EnumValueDecl struct{ raw cst.Node }

func CastEnumValueDecl(n cst.Node) (EnumValueDecl, bool) {
	return castNode(n, cst.KindEnumValueDecl, func(x cst.Node) EnumValueDecl { return EnumValueDecl{x} })
}
func (v EnumValueDecl) Node() cst.Node               { return v.raw }
func (v EnumValueDecl) IsZero() bool                 { return v.raw.IsZero() }
func (v EnumValueDecl) NameToken() (cst.Token, bool) { return v.raw.FirstChildToken(token.KindIdent) }
func (v EnumValueDecl) Equals() (cst.Token, bool)    { return firstSymbolText(v.raw, "=") }
func (v EnumValueDecl) Semicolon() (cst.Token, bool) { return firstSymbolText(v.raw, ";") }

func (v EnumValueDecl) NumberElement() (cst.Element, bool) {
	return findAssignedValueElement(v.raw)
}

func (v EnumValueDecl) Options() (CompactOptions, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindCompactOptions)
	return CompactOptions{ch}, ok
}

// ServiceDecl is a zero-copy typed view over `service <Name> { ... }`.
type ServiceDecl struct{ raw cst.Node }

func CastServiceDecl(n cst.Node) (ServiceDecl, bool) {
	return castNode(n, cst.KindServiceDecl, func(x cst.Node) ServiceDecl { return ServiceDecl{x} })
}
func (v ServiceDecl) Node() cst.Node               { return v.raw }
func (v ServiceDecl) IsZero() bool                 { return v.raw.IsZero() }
func (v ServiceDecl) Keyword() (cst.Token, bool)   { return firstIdentText(v.raw, "service") }
func (v ServiceDecl) NameToken() (cst.Token, bool) { return declNameAfterKeyword(v.raw, "service") }
func (v ServiceDecl) LBrace() (cst.Token, bool)    { return firstSymbolText(v.raw, "{") }
func (v ServiceDecl) RBrace() (cst.Token, bool)    { return lastSymbolText(v.raw, "}") }

func (v ServiceDecl) Methods() iter.Seq[MethodDecl] {
	return childViews(v.raw, cst.KindMethodDecl, func(x cst.Node) MethodDecl { return MethodDecl{x} })
}

func (v ServiceDecl) Options() iter.Seq[OptionDecl] {
	return childViews(v.raw, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

// MethodDecl is a zero-copy typed view over `rpc <Name> <MethodType> returns <MethodType> ( ; | { ... } )`.
type MethodDecl struct{ raw cst.Node }

func CastMethodDecl(n cst.Node) (MethodDecl, bool) {
	return castNode(n, cst.KindMethodDecl, func(x cst.Node) MethodDecl { return MethodDecl{x} })
}
func (v MethodDecl) Node() cst.Node                    { return v.raw }
func (v MethodDecl) IsZero() bool                      { return v.raw.IsZero() }
func (v MethodDecl) Keyword() (cst.Token, bool)        { return firstIdentText(v.raw, "rpc") }
func (v MethodDecl) ReturnsKeyword() (cst.Token, bool) { return firstIdentText(v.raw, "returns") }
func (v MethodDecl) LBrace() (cst.Token, bool)         { return firstSymbolText(v.raw, "{") }
func (v MethodDecl) RBrace() (cst.Token, bool)         { return lastSymbolText(v.raw, "}") }
func (v MethodDecl) Semicolon() (cst.Token, bool)      { return firstSymbolText(v.raw, ";") }

func (v MethodDecl) Options() iter.Seq[OptionDecl] {
	return childViews(v.raw, cst.KindOptionDecl, func(x cst.Node) OptionDecl { return OptionDecl{x} })
}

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

func (v MethodDecl) Input() (MethodType, bool) {
	for ch := range v.raw.ChildNodes() {
		if ch.Kind() == cst.KindMethodType {
			return MethodType{ch}, true
		}
	}
	return MethodType{}, false
}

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

func CastMethodType(n cst.Node) (MethodType, bool) {
	return castNode(n, cst.KindMethodType, func(x cst.Node) MethodType { return MethodType{x} })
}
func (v MethodType) Node() cst.Node                   { return v.raw }
func (v MethodType) IsZero() bool                     { return v.raw.IsZero() }
func (v MethodType) LParen() (cst.Token, bool)        { return firstSymbolText(v.raw, "(") }
func (v MethodType) RParen() (cst.Token, bool)        { return lastSymbolText(v.raw, ")") }
func (v MethodType) StreamKeyword() (cst.Token, bool) { return firstIdentText(v.raw, "stream") }

func (v MethodType) IsStreaming() bool {
	_, ok := v.StreamKeyword()
	return ok
}

func (v MethodType) TypeRef() (TypeRef, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindTypeRef)
	return TypeRef{ch}, ok
}

// MessageLiteral is a zero-copy typed view over `{ ... }` or `< ... >`
// aggregate option values.
type MessageLiteral struct{ raw cst.Node }

func CastMessageLiteral(n cst.Node) (MessageLiteral, bool) {
	return castNode(n, cst.KindMessageLiteral, func(x cst.Node) MessageLiteral { return MessageLiteral{x} })
}
func (v MessageLiteral) Node() cst.Node { return v.raw }
func (v MessageLiteral) IsZero() bool   { return v.raw.IsZero() }

func (v MessageLiteral) OpenDelimiter() (cst.Token, bool) {
	for tok := range v.raw.ChildTokens() {
		if tok.Kind() == token.KindSymbol && (tok.Text() == "{" || tok.Text() == "<") {
			return tok, true
		}
	}
	return cst.Token{}, false
}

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

func (v MessageLiteral) IsAngleBracketed() bool {
	open, ok := v.OpenDelimiter()
	return ok && open.Text() == "<"
}

func (v MessageLiteral) Fields() iter.Seq[MessageField] {
	return childViews(v.raw, cst.KindMessageField, func(x cst.Node) MessageField { return MessageField{x} })
}

// MessageField is a zero-copy typed view over `<MessageFieldName> [:] <Value> [,|;]`.
type MessageField struct{ raw cst.Node }

func CastMessageField(n cst.Node) (MessageField, bool) {
	return castNode(n, cst.KindMessageField, func(x cst.Node) MessageField { return MessageField{x} })
}
func (v MessageField) Node() cst.Node           { return v.raw }
func (v MessageField) IsZero() bool             { return v.raw.IsZero() }
func (v MessageField) Colon() (cst.Token, bool) { return firstSymbolText(v.raw, ":") }

func (v MessageField) Name() (MessageFieldName, bool) {
	ch, ok := v.raw.FirstChildNode(cst.KindMessageFieldName)
	return MessageFieldName{ch}, ok
}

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

func CastMessageFieldName(n cst.Node) (MessageFieldName, bool) {
	return castNode(n, cst.KindMessageFieldName, func(x cst.Node) MessageFieldName { return MessageFieldName{x} })
}
func (v MessageFieldName) Node() cst.Node            { return v.raw }
func (v MessageFieldName) IsZero() bool              { return v.raw.IsZero() }
func (v MessageFieldName) LBrack() (cst.Token, bool) { return firstSymbolText(v.raw, "[") }
func (v MessageFieldName) RBrack() (cst.Token, bool) { return lastSymbolText(v.raw, "]") }
func (v MessageFieldName) IdentToken() (cst.Token, bool) {
	return v.raw.FirstChildToken(token.KindIdent)
}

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

func CastArrayLiteral(n cst.Node) (ArrayLiteral, bool) {
	return castNode(n, cst.KindArrayLiteral, func(x cst.Node) ArrayLiteral { return ArrayLiteral{x} })
}
func (v ArrayLiteral) Node() cst.Node            { return v.raw }
func (v ArrayLiteral) IsZero() bool              { return v.raw.IsZero() }
func (v ArrayLiteral) LBrack() (cst.Token, bool) { return firstSymbolText(v.raw, "[") }
func (v ArrayLiteral) RBrack() (cst.Token, bool) { return lastSymbolText(v.raw, "]") }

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

func CastErrorNode(n cst.Node) (ErrorNode, bool) {
	return castNode(n, cst.KindError, func(x cst.Node) ErrorNode { return ErrorNode{x} })
}
func (v ErrorNode) Node() cst.Node { return v.raw }
func (v ErrorNode) IsZero() bool   { return v.raw.IsZero() }
