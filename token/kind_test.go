package token

import (
	"bytes"
	"testing"

	"github.com/greatliontech/protoc-go/span"
)

func TestKindAndTriviaKindStrings(t *testing.T) {
	t.Parallel()

	kindCases := []struct {
		kind Kind
		want string
	}{
		{KindEOF, "eof"},
		{KindIdent, "ident"},
		{KindInt, "int"},
		{KindFloat, "float"},
		{KindString, "string"},
		{KindSymbol, "symbol"},
		{KindURLChars, "url-chars"},
		{Kind(99), "Kind(99)"},
	}
	for _, tc := range kindCases {
		if got := tc.kind.String(); got != tc.want {
			t.Errorf("Kind(%d).String() = %q, want %q", uint8(tc.kind), got, tc.want)
		}
	}

	triviaCases := []struct {
		kind TriviaKind
		want string
	}{
		{TriviaWhitespace, "whitespace"},
		{TriviaNewline, "newline"},
		{TriviaLineComment, "line-comment"},
		{TriviaBlockComment, "block-comment"},
		{TriviaBOM, "bom"},
		{TriviaInvalidControl, "invalid-control"},
		{TriviaKind(88), "TriviaKind(88)"},
	}
	for _, tc := range triviaCases {
		if got := tc.kind.String(); got != tc.want {
			t.Errorf("TriviaKind(%d).String() = %q, want %q", uint8(tc.kind), got, tc.want)
		}
	}
}

func TestTokenAndTriviaAccessors(t *testing.T) {
	t.Parallel()

	src := []byte("  export ; // end\n")
	lead := Trivia{Kind: TriviaWhitespace, Span: span.Span{Start: 0, End: 2}}
	kw := Token{
		Kind:    KindIdent,
		Span:    span.Span{Start: 2, End: 8},
		Leading: []Trivia{lead},
	}
	if !bytes.Equal(lead.Bytes(src), []byte("  ")) || lead.Text(src) != "  " {
		t.Fatalf("Trivia Bytes/Text mismatch: %q", lead.Text(src))
	}
	if !bytes.Equal(kw.Bytes(src), []byte("export")) || kw.Text(src) != "export" {
		t.Fatalf("Token Bytes/Text mismatch: %q", kw.Text(src))
	}
	if !kw.HasText(src, "export") || kw.HasText(src, "import") || kw.HasText(src, "local") || kw.HasText(src, "exp") {
		t.Fatalf("HasText mismatch")
	}
	if !kw.IsKeyword(src, "export") || kw.IsKeyword(src, "message") {
		t.Fatalf("IsKeyword mismatch")
	}
	if kw.IsSymbol(src, 'e') || kw.IsSymbol(src, ';') {
		t.Fatalf("ident token must not report IsSymbol")
	}
	singleIdent := Token{Kind: KindIdent, Span: span.Span{Start: 2, End: 3}}
	if singleIdent.IsSymbol(src, 'e') {
		t.Fatalf("1-byte ident must not report IsSymbol")
	}
	twoByteSym := Token{Kind: KindSymbol, Span: span.Span{Start: 2, End: 4}}
	if twoByteSym.IsSymbol(src, 'e') {
		t.Fatalf("2-byte symbol must not report 1-byte IsSymbol")
	}
	if b, ok := twoByteSym.SymbolByte(src); ok || b != 0 {
		t.Fatalf("2-byte symbol SymbolByte = (%d, %v), want (0, false)", b, ok)
	}
	if b, ok := singleIdent.SymbolByte(src); ok || b != 0 {
		t.Fatalf("1-byte ident SymbolByte = (%d, %v), want (0, false)", b, ok)
	}
	if got := kw.FullSpan(); got != (span.Span{Start: 0, End: 8}) {
		t.Fatalf("kw.FullSpan() = %v, want [0..8)", got)
	}

	semi := Token{
		Kind:    KindSymbol,
		Span:    span.Span{Start: 9, End: 10},
		Leading: []Trivia{{Kind: TriviaWhitespace, Span: span.Span{Start: 8, End: 9}}},
		Trailing: []Trivia{
			{Kind: TriviaWhitespace, Span: span.Span{Start: 10, End: 11}},
			{Kind: TriviaLineComment, Span: span.Span{Start: 11, End: 17}},
			{Kind: TriviaNewline, Span: span.Span{Start: 17, End: 18}},
		},
	}
	if !semi.IsSymbol(src, ';') || semi.IsSymbol(src, ':') {
		t.Fatalf("semi.IsSymbol mismatch")
	}
	if b, ok := semi.SymbolByte(src); !ok || b != ';' {
		t.Fatalf("semi.SymbolByte = (%q, %v), want (';', true)", b, ok)
	}
	if semi.IsKeyword(src, ";") {
		t.Fatalf("symbol token must not report IsKeyword")
	}
	if got := semi.FullSpan(); got != (span.Span{Start: 8, End: 18}) {
		t.Fatalf("semi.FullSpan() = %v, want [8..18)", got)
	}

	eof := Token{
		Kind:    KindEOF,
		Span:    span.At(len(src)),
		Leading: []Trivia{{Kind: TriviaWhitespace, Span: span.Span{Start: 16, End: len(src)}}},
	}
	if got := eof.FullSpan(); got != (span.Span{Start: 16, End: len(src)}) {
		t.Fatalf("eof.FullSpan() = %v, want [16..%d)", got, len(src))
	}
}
