package token

import (
	"fmt"

	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/span"
)

// Lexical diagnostic codes emitted by Lexer and Lex.
const (
	CodeMalformedBOM             diag.Code = "lex.malformed_bom"
	CodeControlChar              diag.Code = "lex.control_char"
	CodeNonASCII                 diag.Code = "lex.non_ascii"
	CodeUnterminatedString       diag.Code = "lex.unterminated_string"
	CodeMultilineString          diag.Code = "lex.multiline_string"
	CodeInvalidEscape            diag.Code = "lex.invalid_escape"
	CodeInvalidHexEscape         diag.Code = "lex.invalid_hex_escape"
	CodeInvalidUnicodeEscape     diag.Code = "lex.invalid_unicode_escape"
	CodeUnterminatedBlockComment diag.Code = "lex.unterminated_block_comment"
	CodeNestedBlockComment       diag.Code = "lex.nested_block_comment"
	CodeInvalidHexInt            diag.Code = "lex.invalid_hex_int"
	CodeInvalidOctalInt          diag.Code = "lex.invalid_octal_int"
	CodeNonIntHexOrOctal         diag.Code = "lex.non_int_hex_or_octal"
	CodeDuplicateFloatPointOrExp diag.Code = "lex.duplicate_float_point_or_exp"
	CodeMissingExponent          diag.Code = "lex.missing_exponent"
	CodeNumberIdentAdjacent      diag.Code = "lex.number_ident_adjacent"
	CodeIdentDecimalAdjacent     diag.Code = "lex.ident_decimal_adjacent"
)

// Mode selects .proto vs standalone textformat lexical rules.
type Mode uint8

const (
	// ModeProto scans .proto source files: strips an optional UTF-8 BOM at byte
	// offset 0, recognizes '//' and '/* ... */' comments, and treats trailing
	// 'f'/'F' on numbers as a number-identifier adjacency error.
	ModeProto Mode = iota

	// ModeTextFormat scans standalone Protocol Buffers textformat streams: does
	// not strip a leading UTF-8 BOM, recognizes '#' line comments, and accepts
	// trailing 'f'/'F' float suffixes.
	ModeTextFormat
)

// String returns "proto" or "textformat".
func (m Mode) String() string {
	switch m {
	case ModeProto:
		return "proto"
	case ModeTextFormat:
		return "textformat"
	default:
		return fmt.Sprintf("Mode(%d)", uint8(m))
	}
}

// Options configures a Lexer. Its zero value equals DefaultOptions().
type Options struct {
	// File names the source file attached to emitted diagnostics.
	File string

	// Mode selects ModeProto (default) or ModeTextFormat.
	Mode Mode

	// Bag optionally receives lexical diagnostics directly; when nil, Lexer
	// allocates an internal Bag accessible via Lexer.Diagnostics.
	Bag *diag.Bag
}

// DefaultOptions returns the default .proto lexer configuration.
func DefaultOptions() Options {
	return Options{Mode: ModeProto}
}

// Lexer performs total, edition-independent streaming tokenization over a byte
// slice, guaranteeing that concatenating all Leading trivia, Token spans, and
// Trailing trivia through the first KindEOF reproduces src verbatim.
type Lexer struct {
	src          []byte
	file         string
	mode         Mode
	bag          *diag.Bag
	pos          int
	prevKind     Kind
	prevEnd      int
	trivSlab     []Trivia
	pendingStart int
	eofEmitted   bool
}

// NewLexer constructs a streaming Lexer over src.
func NewLexer(src []byte, opts Options) *Lexer {
	bag := opts.Bag
	if bag == nil {
		bag = &diag.Bag{}
	}
	l := &Lexer{
		src:          src,
		file:         opts.File,
		mode:         opts.Mode,
		bag:          bag,
		prevEnd:      -1,
		prevKind:     KindEOF,
		trivSlab:     make([]Trivia, 0, max(len(src)/16+8, 16)),
		pendingStart: -1,
	}
	if l.mode == ModeProto && len(src) > 0 && src[0] == 0xEF {
		if len(src) >= 3 && src[1] == 0xBB && src[2] == 0xBF {
			l.pendingStart = 0
			l.pushTrivia(&l.pendingStart, Trivia{
				Kind: TriviaBOM,
				Span: span.Span{Start: 0, End: 3},
			})
			l.pos = 3
		} else {
			mismatch := 1
			if len(src) >= 2 && src[1] == 0xBB {
				mismatch = 2
			}
			l.pendingStart = 0
			l.pushTrivia(&l.pendingStart, Trivia{
				Kind: TriviaBOM,
				Span: span.Span{Start: 0, End: mismatch},
			})
			l.pos = mismatch
			errEnd := min(mismatch+1, len(src))
			l.emitError(
				span.Span{Start: mismatch, End: errEnd},
				CodeMalformedBOM,
				"Proto file starts with 0xEF but not UTF-8 BOM. Only UTF-8 is accepted for proto file.",
			)
		}
	}
	return l
}

func (l *Lexer) pushTrivia(start *int, tr Trivia) {
	if len(l.trivSlab) == cap(l.trivSlab) {
		active := l.trivSlab[*start:]
		next := make([]Trivia, len(active), max(len(active)*2+32, 128))
		copy(next, active)
		l.trivSlab = next
		*start = 0
	}
	l.trivSlab = append(l.trivSlab, tr)
}

func (l *Lexer) finishTrivia(start int) []Trivia {
	end := len(l.trivSlab)
	if end <= start {
		return nil
	}
	return l.trivSlab[start:end:end]
}

// Lex tokenizes src completely through and including the terminal KindEOF
// token, returning all tokens and recorded lexical diagnostics.
func Lex(src []byte, opts Options) ([]Token, []diag.Diagnostic) {
	l := NewLexer(src, opts)
	// Rough heuristic capacity (~1 token per 6 bytes + EOF).
	tokens := make([]Token, 0, len(src)/6+2)
	for {
		tok := l.Next()
		tokens = append(tokens, tok)
		if tok.Kind == KindEOF {
			break
		}
	}
	return tokens, l.Diagnostics()
}

// Diagnostics returns a defensive copy of all diagnostics recorded so far.
func (l *Lexer) Diagnostics() []diag.Diagnostic {
	return l.bag.Items()
}

// Next advances to and returns the next token in standard (.proto or
// textformat) mode. Once EOF is reached, Next returns KindEOF on every call
// (attaching any trailing file-end trivia to the first KindEOF token only).
func (l *Lexer) Next() Token {
	return l.nextToken(false)
}

// NextURLToken advances to and returns the next token in URL-character mode
// (used inside textformat [...] extension names and google.protobuf.Any type
// URLs), grouping contiguous [A-Za-z0-9_\-.~!$&()*+,;=%/] bytes into
// KindURLChars tokens and emitting single-byte KindSymbol tokens otherwise.
func (l *Lexer) NextURLToken() Token {
	return l.nextToken(true)
}

func (l *Lexer) nextToken(urlMode bool) Token {
	if l.eofEmitted {
		return Token{Kind: KindEOF, Span: span.At(len(l.src))}
	}

	leading := l.scanLeadingTrivia()
	if l.pos >= len(l.src) {
		l.eofEmitted = true
		return Token{
			Kind:    KindEOF,
			Span:    span.At(len(l.src)),
			Leading: leading,
		}
	}

	tokStart := l.pos
	var kind Kind

	if urlMode {
		if l.canScanURLChar(l.pos) {
			l.pos++
			for l.pos < len(l.src) && l.canScanURLChar(l.pos) {
				l.pos++
			}
			kind = KindURLChars
		} else {
			l.consumeSymbol()
			kind = KindSymbol
		}
	} else {
		b := l.src[l.pos]
		switch {
		case isIdentStart(b):
			l.pos++
			for l.pos < len(l.src) && isIdentContinue(l.src[l.pos]) {
				l.pos++
			}
			kind = KindIdent

		case b == '0':
			l.pos++
			kind = l.consumeNumber(true, false)

		case b == '.':
			l.pos++
			if l.pos < len(l.src) && isDecimalDigit(l.src[l.pos]) {
				l.pos++
				if l.prevKind == KindIdent && l.prevEnd == tokStart {
					l.emitError(
						span.Span{Start: tokStart, End: tokStart + 1},
						CodeIdentDecimalAdjacent,
						"Need space between identifier and decimal point.",
					)
				}
				kind = l.consumeNumber(false, true)
			} else {
				kind = KindSymbol
			}

		case isDecimalDigit(b):
			l.pos++
			kind = l.consumeNumber(false, false)

		case b == '"' || b == '\'':
			l.pos++
			l.consumeString(b)
			kind = KindString

		default:
			l.consumeSymbol()
			kind = KindSymbol
		}
	}

	tokEnd := l.pos
	l.prevKind = kind
	l.prevEnd = tokEnd
	trailing := l.scanTrailingTrivia()

	return Token{
		Kind:     kind,
		Span:     span.Span{Start: tokStart, End: tokEnd},
		Leading:  leading,
		Trailing: trailing,
	}
}

func (l *Lexer) scanLeadingTrivia() []Trivia {
	start := len(l.trivSlab)
	if l.pendingStart >= 0 {
		start = l.pendingStart
		l.pendingStart = -1
	}

	for l.pos < len(l.src) {
		b := l.src[l.pos]
		switch {
		case isHorizontalWhitespace(b):
			s := l.pos
			l.pos++
			for l.pos < len(l.src) && isHorizontalWhitespace(l.src[l.pos]) {
				l.pos++
			}
			l.pushTrivia(&start, Trivia{Kind: TriviaWhitespace, Span: span.Span{Start: s, End: l.pos}})

		case b == '\n':
			s := l.pos
			l.pos++
			l.pushTrivia(&start, Trivia{Kind: TriviaNewline, Span: span.Span{Start: s, End: l.pos}})

		case isInvalidControl(b):
			s := l.pos
			l.pos++
			for l.pos < len(l.src) && isInvalidControl(l.src[l.pos]) {
				l.pos++
			}
			sp := span.Span{Start: s, End: l.pos}
			l.emitError(sp, CodeControlChar, "Invalid control characters encountered in text.")
			l.pushTrivia(&start, Trivia{Kind: TriviaInvalidControl, Span: sp})

		case l.mode == ModeProto && b == '/' && l.pos+1 < len(l.src) && l.src[l.pos+1] == '/':
			l.pushTrivia(&start, l.consumeLineComment(2))

		case l.mode == ModeProto && b == '/' && l.pos+1 < len(l.src) && l.src[l.pos+1] == '*':
			s := l.pos
			l.pos += 2
			l.pushTrivia(&start, l.consumeBlockComment(s))

		case l.mode == ModeTextFormat && b == '#':
			l.pushTrivia(&start, l.consumeLineComment(1))

		default:
			return l.finishTrivia(start)
		}
	}
	return l.finishTrivia(start)
}

func (l *Lexer) scanTrailingTrivia() []Trivia {
	start := len(l.trivSlab)
	for {
		if l.pos >= len(l.src) {
			return l.finishTrivia(start)
		}
		b := l.src[l.pos]
		switch {
		case b == '\n':
			s := l.pos
			l.pos++
			l.pushTrivia(&start, Trivia{Kind: TriviaNewline, Span: span.Span{Start: s, End: l.pos}})
			return l.finishTrivia(start)

		case isHorizontalWhitespace(b):
			s := l.pos
			l.pos++
			for l.pos < len(l.src) && isHorizontalWhitespace(l.src[l.pos]) {
				l.pos++
			}
			l.pushTrivia(&start, Trivia{Kind: TriviaWhitespace, Span: span.Span{Start: s, End: l.pos}})

		case l.mode == ModeProto && b == '/' && l.pos+1 < len(l.src) && l.src[l.pos+1] == '/':
			l.pushTrivia(&start, l.consumeLineComment(2))

		case l.mode == ModeProto && b == '/' && l.pos+1 < len(l.src) && l.src[l.pos+1] == '*':
			s := l.pos
			l.pos += 2
			l.pushTrivia(&start, l.consumeBlockComment(s))

		case l.mode == ModeTextFormat && b == '#':
			l.pushTrivia(&start, l.consumeLineComment(1))

		default:
			// Another token (or invalid control run) appears before '\n': leave
			// scanned trivia buffered for the next token's Leading slice.
			if len(l.trivSlab) > start {
				l.pendingStart = start
			}
			return nil
		}
	}
}

func (l *Lexer) consumeLineComment(prefixLen int) Trivia {
	start := l.pos
	l.pos += prefixLen
	for l.pos < len(l.src) && l.src[l.pos] != '\n' && l.src[l.pos] != 0x00 {
		l.pos++
	}
	return Trivia{
		Kind: TriviaLineComment,
		Span: span.Span{Start: start, End: l.pos},
	}
}

func (l *Lexer) consumeBlockComment(start int) Trivia {
	for {
		for l.pos < len(l.src) {
			b := l.src[l.pos]
			if b == 0x00 || b == '*' || b == '/' || b == '\n' {
				break
			}
			l.pos++
		}
		if l.pos >= len(l.src) || l.src[l.pos] == 0x00 {
			l.bag.Add(diag.Diagnostic{
				Severity: diag.SeverityError,
				Code:     CodeUnterminatedBlockComment,
				File:     l.file,
				Span:     span.At(l.pos),
				Message:  "End-of-file inside block comment.",
				Labels: []diag.Label{
					{
						Span:    span.Span{Start: start, End: start + 2},
						Message: "Comment started here.",
					},
				},
			})
			break
		}
		switch l.src[l.pos] {
		case '\n':
			l.pos++
			for l.pos < len(l.src) && isHorizontalWhitespace(l.src[l.pos]) {
				l.pos++
			}
			if l.pos < len(l.src) && l.src[l.pos] == '*' {
				l.pos++
				if l.pos < len(l.src) && l.src[l.pos] == '/' {
					l.pos++
					return Trivia{Kind: TriviaBlockComment, Span: span.Span{Start: start, End: l.pos}}
				}
			}
		case '*':
			l.pos++
			if l.pos < len(l.src) && l.src[l.pos] == '/' {
				l.pos++
				return Trivia{Kind: TriviaBlockComment, Span: span.Span{Start: start, End: l.pos}}
			}
		case '/':
			l.pos++
			if l.pos < len(l.src) && l.src[l.pos] == '*' {
				// Report at '*' without consuming '*' so "/*/*/" still closes at "*/".
				l.emitError(
					span.Span{Start: l.pos, End: l.pos + 1},
					CodeNestedBlockComment,
					"\"/*\" inside block comment.  Block comments cannot be nested.",
				)
			}
		}
	}
	return Trivia{
		Kind: TriviaBlockComment,
		Span: span.Span{Start: start, End: l.pos},
	}
}

func (l *Lexer) consumeString(quote byte) {
	for l.pos < len(l.src) {
		b := l.src[l.pos]
		switch b {
		case 0x00:
			l.emitError(span.At(l.pos), CodeUnterminatedString, "Unexpected end of string.")
			return

		case '\n':
			l.emitError(span.At(l.pos), CodeMultilineString, "Multiline strings are not allowed. Did you miss a \"?.")
			return

		case '\\':
			escStart := l.pos
			l.pos++
			if l.pos >= len(l.src) || l.src[l.pos] == 0x00 {
				l.emitError(span.Span{Start: escStart, End: l.pos}, CodeInvalidEscape, "Invalid escape sequence in string literal.")
				l.emitError(span.At(l.pos), CodeUnterminatedString, "Unexpected end of string.")
				return
			}
			eb := l.src[l.pos]
			switch {
			case isSimpleEscape(eb):
				l.pos++

			case isOctalDigit(eb):
				// Additional 1–2 octal digits are plain ASCII digits and will
				// be consumed cleanly by the outer string loop.
				l.pos++

			case eb == 'x' || eb == 'X':
				l.pos++
				if l.pos < len(l.src) && isHexDigit(l.src[l.pos]) {
					l.pos++
				} else {
					l.emitError(span.Span{Start: escStart, End: l.pos}, CodeInvalidHexEscape, "Expected hex digits for escape sequence.")
				}

			case eb == 'u':
				l.pos++
				if !l.tryConsumeHexDigits(4) {
					l.emitError(span.Span{Start: escStart, End: l.pos}, CodeInvalidUnicodeEscape, "Expected four hex digits for \\u escape sequence.")
				}

			case eb == 'U':
				l.pos++
				if !l.tryConsumeUpperUHex() {
					l.emitError(span.Span{Start: escStart, End: l.pos}, CodeInvalidUnicodeEscape, "Expected eight hex digits up to 10ffff for \\U escape sequence")
				}

			default:
				// Do not consume '\n' or quote if invalid escape is e.g. "\\\n".
				if eb != '\n' {
					l.pos++
				}
				l.emitError(span.Span{Start: escStart, End: l.pos}, CodeInvalidEscape, "Invalid escape sequence in string literal.")
			}

		default:
			l.pos++
			if b == quote {
				return
			}
		}
	}
	l.emitError(span.At(l.pos), CodeUnterminatedString, "Unexpected end of string.")
}

func (l *Lexer) tryConsumeHexDigits(n int) bool {
	for range n {
		if l.pos >= len(l.src) || !isHexDigit(l.src[l.pos]) {
			return false
		}
		l.pos++
	}
	return true
}

func (l *Lexer) tryConsumeUpperUHex() bool {
	if !l.tryConsumeByte('0') || !l.tryConsumeByte('0') {
		return false
	}
	if !l.tryConsumeByte('0') && !l.tryConsumeByte('1') {
		return false
	}
	return l.tryConsumeHexDigits(5)
}

func (l *Lexer) tryConsumeByte(want byte) bool {
	if l.pos < len(l.src) && l.src[l.pos] == want {
		l.pos++
		return true
	}
	return false
}

func (l *Lexer) consumeNumber(startedWithZero, startedWithDot bool) Kind {
	isFloat := false

	switch {
	case startedWithZero && (l.tryConsumeByte('x') || l.tryConsumeByte('X')):
		if l.pos < len(l.src) && isHexDigit(l.src[l.pos]) {
			for l.pos < len(l.src) && isHexDigit(l.src[l.pos]) {
				l.pos++
			}
		} else {
			l.emitError(span.At(l.pos), CodeInvalidHexInt, "\"0x\" must be followed by hex digits.")
		}

	case startedWithZero && l.pos < len(l.src) && isDecimalDigit(l.src[l.pos]):
		for l.pos < len(l.src) && isOctalDigit(l.src[l.pos]) {
			l.pos++
		}
		if l.pos < len(l.src) && isDecimalDigit(l.src[l.pos]) {
			errStart := l.pos
			for l.pos < len(l.src) && isDecimalDigit(l.src[l.pos]) {
				l.pos++
			}
			l.emitError(span.Span{Start: errStart, End: l.pos}, CodeInvalidOctalInt, "Numbers starting with leading zero must be in octal.")
		}

	default:
		if startedWithDot {
			isFloat = true
			for l.pos < len(l.src) && isDecimalDigit(l.src[l.pos]) {
				l.pos++
			}
		} else {
			for l.pos < len(l.src) && isDecimalDigit(l.src[l.pos]) {
				l.pos++
			}
			if l.tryConsumeByte('.') {
				isFloat = true
				for l.pos < len(l.src) && isDecimalDigit(l.src[l.pos]) {
					l.pos++
				}
			}
		}

		if l.tryConsumeByte('e') || l.tryConsumeByte('E') {
			isFloat = true
			if !l.tryConsumeByte('-') {
				l.tryConsumeByte('+')
			}
			if l.pos < len(l.src) && isDecimalDigit(l.src[l.pos]) {
				for l.pos < len(l.src) && isDecimalDigit(l.src[l.pos]) {
					l.pos++
				}
			} else {
				l.emitError(span.At(l.pos), CodeMissingExponent, "\"e\" must be followed by exponent.")
			}
		}

		if l.mode == ModeTextFormat && (l.tryConsumeByte('f') || l.tryConsumeByte('F')) {
			isFloat = true
		}
	}

	if l.pos < len(l.src) {
		switch {
		case isIdentStart(l.src[l.pos]):
			l.emitError(span.At(l.pos), CodeNumberIdentAdjacent, "Need space between number and identifier.")
		case l.src[l.pos] == '.':
			dotSpan := span.Span{Start: l.pos, End: l.pos + 1}
			if isFloat {
				l.emitError(dotSpan, CodeDuplicateFloatPointOrExp, "Already saw decimal point or exponent; can't have another one.")
			} else {
				l.emitError(dotSpan, CodeNonIntHexOrOctal, "Hex and octal numbers must be integers.")
			}
		}
	}

	if isFloat {
		return KindFloat
	}
	return KindInt
}

func (l *Lexer) consumeSymbol() {
	b := l.src[l.pos]
	sp := span.Span{Start: l.pos, End: l.pos + 1}
	l.pos++
	if b >= 0x80 {
		l.emitError(sp, CodeNonASCII, fmt.Sprintf("Interpreting non ascii codepoint %d.", b))
	}
}

func (l *Lexer) emitError(sp span.Span, code diag.Code, msg string) {
	l.bag.Add(diag.Diagnostic{
		Severity: diag.SeverityError,
		Code:     code,
		File:     l.file,
		Span:     sp,
		Message:  msg,
	})
}

// IsHorizontalWhitespace reports whether b is a Protocol Buffers horizontal
// whitespace byte (' ', '\t', '\v', '\f', or '\r').
func IsHorizontalWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\v' || b == '\f' || b == '\r'
}

func isHorizontalWhitespace(b byte) bool {
	return IsHorizontalWhitespace(b)
}

func isInvalidControl(b byte) bool {
	// 0x00..0x1F except '\t'(0x09), '\n'(0x0A), '\v'(0x0B), '\f'(0x0C), '\r'(0x0D).
	return b < 0x20 && (b < 0x09 || b > 0x0D)
}

// IsIdentStart reports whether b can start an ASCII Protocol Buffers identifier
// ([A-Za-z_]).
func IsIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentStart(b byte) bool {
	return IsIdentStart(b)
}

// IsIdentContinue reports whether b can continue an ASCII Protocol Buffers
// identifier ([A-Za-z0-9_]).
func IsIdentContinue(b byte) bool {
	return IsIdentStart(b) || isDecimalDigit(b)
}

func isIdentContinue(b byte) bool {
	return IsIdentContinue(b)
}

func isDecimalDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isOctalDigit(b byte) bool {
	return b >= '0' && b <= '7'
}

func isHexDigit(b byte) bool {
	return isDecimalDigit(b) || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isSimpleEscape(b byte) bool {
	switch b {
	case 'a', 'b', 'f', 'n', 'r', 't', 'v', '\\', '?', '\'', '"':
		return true
	default:
		return false
	}
}

func (l *Lexer) canScanURLChar(pos int) bool {
	b := l.src[pos]
	if !isURLChar(b) {
		return false
	}
	if l.mode == ModeProto && b == '/' && pos+1 < len(l.src) && (l.src[pos+1] == '/' || l.src[pos+1] == '*') {
		return false
	}
	return true
}

func isURLChar(b byte) bool {
	if isIdentContinue(b) {
		return true
	}
	switch b {
	case '-', '.', '~', '!', '$', '&', '(', ')', '*', '+', ',', ';', '=', '%', '/':
		return true
	default:
		return false
	}
}
