// Package token provides edition-independent lexical scanning, lossless leading
// and trailing trivia attachment, and numeric/string/bytes literal decoding for
// .proto and Protocol Buffers textformat sources with zero Protocol Buffers
// runtime dependencies.
package token

import (
	"fmt"

	"github.com/greatliontech/protoc-go/span"
)

// Kind classifies a substantive lexical token (or end-of-file).
//
// All Protocol Buffers keywords ("syntax", "edition", "message", "enum",
// "export", "local", "import", "option", "to", "max", "inf", "nan", etc.) are
// contextual and scan as KindIdent.
type Kind uint8

const (
	// KindEOF marks the end of the source slice at Span [len(src), len(src)).
	KindEOF Kind = iota

	// KindIdent is an ASCII identifier matching [A-Za-z_][A-Za-z0-9_]*.
	KindIdent

	// KindInt is an unsigned decimal, octal, or hexadecimal integer literal.
	KindInt

	// KindFloat is an unsigned decimal or scientific-notation floating-point
	// literal (including leading-dot forms like ".5" and textformat "1.0f").
	KindFloat

	// KindString is a single-quoted ('...') or double-quoted ("...") literal
	// (including malformed/unterminated literals recovered at '\n', NUL, or EOF).
	KindString

	// KindSymbol is a single punctuation byte (or a non-ASCII / DEL byte
	// outside strings and comments).
	KindSymbol

	// KindURLChars is a contiguous run of [A-Za-z0-9_\-.~!$&()*+,;=%/] scanned
	// via Lexer.NextURLToken inside textformat [...] extension / Any URL headers.
	KindURLChars
)

// String returns the canonical lowercase name of k.
func (k Kind) String() string {
	switch k {
	case KindEOF:
		return "eof"
	case KindIdent:
		return "ident"
	case KindInt:
		return "int"
	case KindFloat:
		return "float"
	case KindString:
		return "string"
	case KindSymbol:
		return "symbol"
	case KindURLChars:
		return "url-chars"
	default:
		return fmt.Sprintf("Kind(%d)", uint8(k))
	}
}

// TriviaKind classifies non-substantive bytes attached around tokens so that
// concatenating all Trivia and Token spans reproduces the source verbatim.
type TriviaKind uint8

const (
	// TriviaWhitespace is a contiguous run of horizontal ASCII whitespace
	// (' ', '\t', '\v', '\f', '\r').
	TriviaWhitespace TriviaKind = iota

	// TriviaNewline is a single '\n' (0x0A) line-break byte.
	TriviaNewline

	// TriviaLineComment is a '//' (.proto) or '#' (textformat) comment excluding
	// any terminating '\n' (which follows as an explicit TriviaNewline).
	TriviaLineComment

	// TriviaBlockComment is a '/* ... */' (.proto) block comment (including
	// unterminated block comments recovered at NUL or EOF).
	TriviaBlockComment

	// TriviaBOM is a file-initial UTF-8 BOM (0xEF 0xBB 0xBF) or malformed
	// file-initial 0xEF / 0xEF 0xBB prefix in ModeProto.
	TriviaBOM

	// TriviaInvalidControl is a contiguous run of invalid control bytes
	// ({0x00..0x08, 0x0E..0x1F}) encountered outside strings and comments.
	TriviaInvalidControl
)

// String returns the canonical lowercase name of tk.
func (tk TriviaKind) String() string {
	switch tk {
	case TriviaWhitespace:
		return "whitespace"
	case TriviaNewline:
		return "newline"
	case TriviaLineComment:
		return "line-comment"
	case TriviaBlockComment:
		return "block-comment"
	case TriviaBOM:
		return "bom"
	case TriviaInvalidControl:
		return "invalid-control"
	default:
		return fmt.Sprintf("TriviaKind(%d)", uint8(tk))
	}
}

// Trivia represents a contiguous non-token slice of the input buffer.
type Trivia struct {
	Kind TriviaKind
	Span span.Span
}

// Bytes returns the raw bytes of tr in src.
func (tr Trivia) Bytes(src []byte) []byte {
	return tr.Span.Slice(src)
}

// Text returns the raw string slice of tr in src.
func (tr Trivia) Text(src []byte) string {
	return string(tr.Span.Slice(src))
}

// Token represents a lexical token together with its attached Leading trivia
// and same-line end-of-line Trailing trivia.
type Token struct {
	Kind     Kind
	Span     span.Span
	Leading  []Trivia
	Trailing []Trivia
}

// Bytes returns the raw token bytes (excluding Leading and Trailing trivia).
func (t Token) Bytes(src []byte) []byte {
	return t.Span.Slice(src)
}

// Text returns the raw token text (excluding Leading and Trailing trivia).
func (t Token) Text(src []byte) string {
	return string(t.Span.Slice(src))
}

// HasText reports whether t's raw bytes equal want without allocating.
func (t Token) HasText(src []byte, want string) bool {
	return t.Span.Len() == len(want) && string(t.Span.Slice(src)) == want
}

// IsKeyword reports whether t is a KindIdent token whose text equals kw.
func (t Token) IsKeyword(src []byte, kw string) bool {
	return t.Kind == KindIdent && t.HasText(src, kw)
}

// IsSymbol reports whether t is a 1-byte KindSymbol equal to ch.
func (t Token) IsSymbol(src []byte, ch byte) bool {
	return t.Kind == KindSymbol && t.Span.Len() == 1 && src[t.Span.Start] == ch
}

// SymbolByte returns the single byte of a KindSymbol token.
func (t Token) SymbolByte(src []byte) (byte, bool) {
	if t.Kind != KindSymbol || t.Span.Len() != 1 {
		return 0, false
	}
	return src[t.Span.Start], true
}

// FullSpan returns the byte Span enclosing t's Leading trivia, token Span, and
// Trailing trivia.
func (t Token) FullSpan() span.Span {
	start := t.Span.Start
	if len(t.Leading) > 0 {
		start = t.Leading[0].Span.Start
	}
	end := t.Span.End
	if len(t.Trailing) > 0 {
		end = t.Trailing[len(t.Trailing)-1].Span.End
	}
	return span.Span{Start: start, End: end}
}
