package token

import (
	"bytes"
	"slices"
	"testing"

	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/span"
	"pgregory.net/rapid"
)

type fatalfTB interface {
	Helper()
	Fatalf(format string, args ...any)
}

// verifyLosslessPartition asserts that tokens end with KindEOF and that all
// Leading trivia, Token spans, and Trailing trivia form a contiguous,
// non-overlapping byte partition of src that concatenates to src verbatim.
func verifyLosslessPartition(t fatalfTB, src []byte, tokens []Token) {
	t.Helper()
	if len(tokens) == 0 {
		t.Fatalf("empty token slice; expected terminal KindEOF")
	}
	if last := tokens[len(tokens)-1]; last.Kind != KindEOF {
		t.Fatalf("final token kind = %s, want eof", last.Kind)
	}

	var rebuilt []byte
	cursor := 0
	for i, tok := range tokens {
		for j, tr := range tok.Leading {
			if tr.Span.Start != cursor || tr.Span.End <= tr.Span.Start || tr.Span.End > len(src) {
				t.Fatalf("token[%d].Leading[%d] (%s) span=%v discontiguous at cursor=%d (len=%d)",
					i, j, tr.Kind, tr.Span, cursor, len(src))
			}
			rebuilt = append(rebuilt, tr.Bytes(src)...)
			cursor = tr.Span.End
		}

		if i == len(tokens)-1 {
			if tok.Span != span.At(len(src)) {
				t.Fatalf("EOF span = %v, want [%d..%d)", tok.Span, len(src), len(src))
			}
			if len(tok.Trailing) != 0 {
				t.Fatalf("EOF token must not carry Trailing trivia: %+v", tok.Trailing)
			}
		} else {
			if tok.Kind == KindEOF {
				t.Fatalf("KindEOF appeared before end at index %d/%d", i, len(tokens))
			}
			if tok.Span.Start != cursor || tok.Span.End <= tok.Span.Start || tok.Span.End > len(src) {
				t.Fatalf("token[%d] (%s) span=%v discontiguous at cursor=%d (len=%d)",
					i, tok.Kind, tok.Span, cursor, len(src))
			}
			rebuilt = append(rebuilt, tok.Bytes(src)...)
			cursor = tok.Span.End
		}

		for j, tr := range tok.Trailing {
			if tr.Span.Start != cursor || tr.Span.End <= tr.Span.Start || tr.Span.End > len(src) {
				t.Fatalf("token[%d].Trailing[%d] (%s) span=%v discontiguous at cursor=%d (len=%d)",
					i, j, tr.Kind, tr.Span, cursor, len(src))
			}
			rebuilt = append(rebuilt, tr.Bytes(src)...)
			cursor = tr.Span.End
		}
	}

	if cursor != len(src) {
		t.Fatalf("partition ended at %d, want %d", cursor, len(src))
	}
	if !bytes.Equal(rebuilt, src) {
		t.Fatalf("reconstructed bytes != src")
	}
}

func TestModeStringAndDefaultOptions(t *testing.T) {
	t.Parallel()

	if ModeProto.String() != "proto" || ModeTextFormat.String() != "textformat" || Mode(9).String() != "Mode(9)" {
		t.Fatalf("Mode.String mismatch: %q %q %q", ModeProto, ModeTextFormat, Mode(9))
	}
	if DefaultOptions() != (Options{Mode: ModeProto}) {
		t.Fatalf("DefaultOptions() = %+v", DefaultOptions())
	}
}

func TestBOMAndMalformed0xEFHandling(t *testing.T) {
	t.Parallel()

	t.Run("valid UTF-8 BOM at offset 0 in ModeProto", func(t *testing.T) {
		src := []byte("\xef\xbb\xbfedition = \"2026\";\n")
		idx := span.NewLineIndex(src)
		tokens, diags := Lex(src, DefaultOptions())
		verifyLosslessPartition(t, src, tokens)
		if len(diags) != 0 {
			t.Fatalf("unexpected diagnostics: %+v", diags)
		}
		first := tokens[0]
		if !first.IsKeyword(src, "edition") {
			t.Fatalf("tokens[0] = %s %q, want edition", first.Kind, first.Text(src))
		}
		if len(first.Leading) != 1 || first.Leading[0].Kind != TriviaBOM || first.Leading[0].Span != (span.Span{Start: 0, End: 3}) {
			t.Fatalf("Leading BOM trivia = %+v", first.Leading)
		}
		if pos, ok := idx.OffsetToPos(first.Span.Start); !ok || pos != (span.Pos{Line: 0, Column: 3}) {
			t.Fatalf("first token Tab-8 pos = %+v, %v; want (0,3)", pos, ok)
		}
	})

	t.Run("BOM-only file", func(t *testing.T) {
		src := []byte("\xef\xbb\xbf")
		tokens, diags := Lex(src, DefaultOptions())
		verifyLosslessPartition(t, src, tokens)
		if len(diags) != 0 || len(tokens) != 1 || tokens[0].Kind != KindEOF {
			t.Fatalf("BOM-only: tokens=%+v diags=%+v", tokens, diags)
		}
	})

	t.Run("malformed 0xEF prefixes at offset 0", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			src      []byte
			wantCol  int
			wantCode []diag.Code
		}{
			{"lone 0xEF at EOF", []byte{0xEF}, 1, []diag.Code{CodeMalformedBOM}},
			{"0xEF followed by ASCII", []byte("\xefsyntax = \"proto3\";"), 1, []diag.Code{CodeMalformedBOM}},
			{"0xEF 0xBB at EOF", []byte{0xEF, 0xBB}, 2, []diag.Code{CodeMalformedBOM}},
			{"0xEF 0xBB followed by ASCII", []byte("\xef\xbbmessage M {}"), 2, []diag.Code{CodeMalformedBOM}},
			{"0xEF 0xEF emits malformed BOM then non-ASCII", []byte{0xEF, 0xEF}, 1, []diag.Code{CodeMalformedBOM, CodeNonASCII}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				idx := span.NewLineIndex(tc.src)
				tokens, diags := Lex(tc.src, DefaultOptions())
				verifyLosslessPartition(t, tc.src, tokens)
				var gotCodes []diag.Code
				for _, d := range diags {
					gotCodes = append(gotCodes, d.Code)
				}
				if !slices.Equal(gotCodes, tc.wantCode) {
					t.Fatalf("codes = %v, want %v (diags=%+v)", gotCodes, tc.wantCode, diags)
				}
				if diags[0].Message != "Proto file starts with 0xEF but not UTF-8 BOM. Only UTF-8 is accepted for proto file." {
					t.Fatalf("unexpected BOM message: %q", diags[0].Message)
				}
				pos, ok := idx.OffsetToPos(diags[0].Span.Start)
				if !ok || pos != (span.Pos{Line: 0, Column: tc.wantCol}) {
					t.Fatalf("BOM diag pos = %+v, %v; want (0,%d)", pos, ok, tc.wantCol)
				}
			})
		}
	})

	t.Run("BOM after offset 0 and BOM in ModeTextFormat are rejected as non-ASCII", func(t *testing.T) {
		afterSpace := []byte(" \xef\xbb\xbf")
		tokens, diags := Lex(afterSpace, DefaultOptions())
		verifyLosslessPartition(t, afterSpace, tokens)
		if len(diags) != 3 || diags[0].Code != CodeNonASCII || diags[1].Code != CodeNonASCII || diags[2].Code != CodeNonASCII {
			t.Fatalf("BOM after space diags = %+v, want 3 non-ASCII errors", diags)
		}

		tfSrc := []byte("\xef\xbb\xbffoo: 1")
		tfTokens, tfDiags := Lex(tfSrc, Options{Mode: ModeTextFormat})
		verifyLosslessPartition(t, tfSrc, tfTokens)
		if len(tfDiags) != 3 || tfDiags[0].Code != CodeNonASCII {
			t.Fatalf("ModeTextFormat BOM diags = %+v, want 3 non-ASCII errors", tfDiags)
		}
	})
}

func TestNULControlDELAndNonASCIIByContext(t *testing.T) {
	t.Parallel()

	t.Run("contiguous control run in general text", func(t *testing.T) {
		src := []byte("message\x00\x01\x08\x0e\x1fFoo {}")
		tokens, diags := Lex(src, DefaultOptions())
		verifyLosslessPartition(t, src, tokens)
		if len(diags) != 1 || diags[0].Code != CodeControlChar || diags[0].Message != "Invalid control characters encountered in text." {
			t.Fatalf("diags = %+v", diags)
		}
		if tokens[0].Text(src) != "message" || tokens[1].Text(src) != "Foo" {
			t.Fatalf("tokens = %q, %q", tokens[0].Text(src), tokens[1].Text(src))
		}
	})

	t.Run("embedded NUL inside string terminates string before NUL", func(t *testing.T) {
		src := []byte("\"abc\x00def\"")
		tokens, diags := Lex(src, DefaultOptions())
		verifyLosslessPartition(t, src, tokens)
		// Expect: 1) unterminated string ("abc), 2) invalid control (\x00), 3) unterminated string (")!
		wantCodes := []diag.Code{CodeUnterminatedString, CodeControlChar, CodeUnterminatedString}
		var gotCodes []diag.Code
		for _, d := range diags {
			gotCodes = append(gotCodes, d.Code)
		}
		if !slices.Equal(gotCodes, wantCodes) {
			t.Fatalf("codes = %v, want %v (diags=%+v)", gotCodes, wantCodes, diags)
		}
		if tokens[0].Kind != KindString || tokens[0].Text(src) != "\"abc" {
			t.Fatalf("tokens[0] = %s %q, want string \"\\\"abc\"", tokens[0].Kind, tokens[0].Text(src))
		}
		if tokens[1].Kind != KindIdent || tokens[1].Text(src) != "def" {
			t.Fatalf("tokens[1] = %s %q, want ident \"def\"", tokens[1].Kind, tokens[1].Text(src))
		}
	})

	t.Run("embedded NUL inside line comment terminates comment and lexes remainder of line", func(t *testing.T) {
		src := []byte("// hidden\x00message Live {}\n")
		tokens, diags := Lex(src, DefaultOptions())
		verifyLosslessPartition(t, src, tokens)
		if len(diags) != 1 || diags[0].Code != CodeControlChar {
			t.Fatalf("diags = %+v, want single CodeControlChar", diags)
		}
		if !tokens[0].IsKeyword(src, "message") || tokens[1].Text(src) != "Live" {
			t.Fatalf("expected live tokens after NUL in // comment, got %s %q", tokens[0].Kind, tokens[0].Text(src))
		}
	})

	t.Run("embedded NUL inside block comment emits unterminated block comment + label + control error", func(t *testing.T) {
		src := []byte("/* open\x00live */")
		tokens, diags := Lex(src, DefaultOptions())
		verifyLosslessPartition(t, src, tokens)
		wantCodes := []diag.Code{CodeUnterminatedBlockComment, CodeControlChar}
		var gotCodes []diag.Code
		for _, d := range diags {
			gotCodes = append(gotCodes, d.Code)
		}
		if !slices.Equal(gotCodes, wantCodes) {
			t.Fatalf("codes = %v, want %v", gotCodes, wantCodes)
		}
		if len(diags[0].Labels) != 1 || diags[0].Labels[0].Message != "Comment started here." || diags[0].Labels[0].Span != (span.Span{Start: 0, End: 2}) {
			t.Fatalf("missing opening /* label: %+v", diags[0].Labels)
		}
		if tokens[0].Text(src) != "live" || !tokens[1].IsSymbol(src, '*') || !tokens[2].IsSymbol(src, '/') {
			t.Fatalf("unexpected recovery tokens after NUL in /*: %+v", tokens)
		}
	})

	t.Run("DEL 0x7F has zero lexical error while >= 0x80 diagnoses each byte outside strings/comments", func(t *testing.T) {
		src := []byte("\x7f€") // 0x7F + 0xE2 0x82 0xAC
		tokens, diags := Lex(src, DefaultOptions())
		verifyLosslessPartition(t, src, tokens)
		if len(tokens) != 5 { // 4 symbols + EOF
			t.Fatalf("len(tokens) = %d, want 5", len(tokens))
		}
		if tokens[0].Kind != KindSymbol || tokens[0].Text(src) != "\x7f" {
			t.Fatalf("DEL token = %s %x", tokens[0].Kind, tokens[0].Bytes(src))
		}
		if len(diags) != 3 {
			t.Fatalf("diags = %+v, want 3 non-ASCII diagnostics for €", diags)
		}
		wantMsgs := []string{
			"Interpreting non ascii codepoint 226.",
			"Interpreting non ascii codepoint 130.",
			"Interpreting non ascii codepoint 172.",
		}
		for i, want := range wantMsgs {
			if diags[i].Message != want {
				t.Errorf("diags[%d].Message = %q, want %q", i, diags[i].Message, want)
			}
		}

		// Control bytes (0x01..0x1F except \n in strings), DEL, valid UTF-8, and invalid UTF-8 are accepted raw inside strings and comments!
		allowedRaw := []byte("// \x01\x7f€\xff\n/* \x02\x7f𤭢\xfe */\n\"\x03\r\x7f€\xff\"\n")
		rawToks, rawDiags := Lex(allowedRaw, DefaultOptions())
		verifyLosslessPartition(t, allowedRaw, rawToks)
		if len(rawDiags) != 0 {
			t.Fatalf("unexpected diagnostics inside comments/strings: %+v", rawDiags)
		}
	})
}

func TestContextualKeywordsNumbersAdjacencyAndStrings(t *testing.T) {
	t.Parallel()

	t.Run("all keywords lex as KindIdent", func(t *testing.T) {
		src := []byte("syntax edition package import public weak option export local message enum oneof map reserved extensions extend group service rpc returns stream to max inf infinity nan true false _ __x")
		tokens, diags := Lex(src, DefaultOptions())
		verifyLosslessPartition(t, src, tokens)
		if len(diags) != 0 {
			t.Fatalf("diags = %+v", diags)
		}
		for i := 0; i < len(tokens)-1; i++ {
			if tokens[i].Kind != KindIdent {
				t.Errorf("token[%d] %q kind = %s, want ident", i, tokens[i].Text(src), tokens[i].Kind)
			}
		}
	})

	t.Run("adjacency errors: 123foo, 1.0f in proto vs textformat, and a.1 vs a .1", func(t *testing.T) {
		cases := []struct {
			name      string
			mode      Mode
			src       string
			wantKinds []Kind
			wantCodes []diag.Code
		}{
			{"123foo", ModeProto, "123foo", []Kind{KindInt, KindIdent, KindEOF}, []diag.Code{CodeNumberIdentAdjacent}},
			{"0x123z", ModeProto, "0x123z", []Kind{KindInt, KindIdent, KindEOF}, []diag.Code{CodeNumberIdentAdjacent}},
			{"1.0f in proto", ModeProto, "1.0f", []Kind{KindFloat, KindIdent, KindEOF}, []diag.Code{CodeNumberIdentAdjacent}},
			{"1.0f in textformat", ModeTextFormat, "1.0f", []Kind{KindFloat, KindEOF}, nil},
			{"0f in textformat", ModeTextFormat, "0f", []Kind{KindFloat, KindEOF}, nil},
			{"7F in textformat", ModeTextFormat, "7F", []Kind{KindFloat, KindEOF}, nil},
			{"a.1 adjacent", ModeProto, "a.1", []Kind{KindIdent, KindFloat, KindEOF}, []diag.Code{CodeIdentDecimalAdjacent}},
			{"a .1 separated by space", ModeProto, "a .1", []Kind{KindIdent, KindFloat, KindEOF}, nil},
			{"a/**/ .1 separated by comment", ModeProto, "a/**/.1", []Kind{KindIdent, KindFloat, KindEOF}, nil},
			{"a\\n.1 separated by newline", ModeProto, "a\n.1", []Kind{KindIdent, KindFloat, KindEOF}, nil},
			{".e3 is dot + ident", ModeProto, ".e3", []Kind{KindSymbol, KindIdent, KindEOF}, nil},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				b := []byte(tc.src)
				toks, diags := Lex(b, Options{Mode: tc.mode})
				verifyLosslessPartition(t, b, toks)
				var gotKinds []Kind
				for _, tok := range toks {
					gotKinds = append(gotKinds, tok.Kind)
				}
				if !slices.Equal(gotKinds, tc.wantKinds) {
					t.Fatalf("kinds = %v, want %v", gotKinds, tc.wantKinds)
				}
				var gotCodes []diag.Code
				for _, d := range diags {
					gotCodes = append(gotCodes, d.Code)
				}
				if !slices.Equal(gotCodes, tc.wantCodes) {
					t.Fatalf("codes = %v, want %v (diags=%+v)", gotCodes, tc.wantCodes, diags)
				}
			})
		}
	})

	t.Run("numeric and float error diagnostics", func(t *testing.T) {
		cases := []struct {
			src       string
			wantKinds []Kind
			wantCodes []diag.Code
		}{
			{"0x ", []Kind{KindInt, KindEOF}, []diag.Code{CodeInvalidHexInt}},
			{"0xg", []Kind{KindInt, KindIdent, KindEOF}, []diag.Code{CodeInvalidHexInt, CodeNumberIdentAdjacent}},
			{"0x.5", []Kind{KindInt, KindFloat, KindEOF}, []diag.Code{CodeInvalidHexInt, CodeNonIntHexOrOctal}},
			{"0541823", []Kind{KindInt, KindEOF}, []diag.Code{CodeInvalidOctalInt}},
			{"00.5", []Kind{KindInt, KindFloat, KindEOF}, []diag.Code{CodeNonIntHexOrOctal}},
			{"0x12.3", []Kind{KindInt, KindFloat, KindEOF}, []diag.Code{CodeNonIntHexOrOctal}},
			{"0.5", []Kind{KindFloat, KindEOF}, nil},
			{"0.", []Kind{KindFloat, KindEOF}, nil},
			{"0e5", []Kind{KindFloat, KindEOF}, nil},
			{"00e5", []Kind{KindInt, KindIdent, KindEOF}, []diag.Code{CodeNumberIdentAdjacent}},
			{"1e", []Kind{KindFloat, KindEOF}, []diag.Code{CodeMissingExponent}},
			{"1e.5", []Kind{KindFloat, KindFloat, KindEOF}, []diag.Code{CodeMissingExponent, CodeDuplicateFloatPointOrExp}},
			{"1.5e-", []Kind{KindFloat, KindEOF}, []diag.Code{CodeMissingExponent}},
			{"1.2.3", []Kind{KindFloat, KindFloat, KindEOF}, []diag.Code{CodeDuplicateFloatPointOrExp}},
			{"1e2.3", []Kind{KindFloat, KindFloat, KindEOF}, []diag.Code{CodeDuplicateFloatPointOrExp}},
		}
		for _, tc := range cases {
			t.Run(tc.src, func(t *testing.T) {
				b := []byte(tc.src)
				toks, diags := Lex(b, DefaultOptions())
				verifyLosslessPartition(t, b, toks)
				var gotKinds []Kind
				for _, tok := range toks {
					gotKinds = append(gotKinds, tok.Kind)
				}
				if !slices.Equal(gotKinds, tc.wantKinds) {
					t.Fatalf("kinds = %v, want %v", gotKinds, tc.wantKinds)
				}
				var gotCodes []diag.Code
				for _, d := range diags {
					gotCodes = append(gotCodes, d.Code)
				}
				if !slices.Equal(gotCodes, tc.wantCodes) {
					t.Fatalf("codes = %v, want %v (diags=%+v)", gotCodes, tc.wantCodes, diags)
				}
			})
		}
	})

	t.Run("string escape diagnostics and block comment nesting", func(t *testing.T) {
		cases := []struct {
			name      string
			src       string
			wantCodes []diag.Code
		}{
			{"valid escapes", `"\a\b\f\n\r\t\v\\\?\'\"\0\777\x1\Xaf\u0041\ud852\udf62\U0010ffff\U00110000"`, nil},
			{"single quoted", `'hello "world" \'ok\''`, nil},
			{"multiline string", "'line1\nline2'", []diag.Code{CodeMultilineString, CodeUnterminatedString}},
			{"backslash before newline", "\"\\\n\"", []diag.Code{CodeInvalidEscape, CodeMultilineString, CodeUnterminatedString}},
			{"trailing backslash at EOF", `"abc\`, []diag.Code{CodeInvalidEscape, CodeUnterminatedString}},
			{"missing hex escape digits", `"\xz"`, []diag.Code{CodeInvalidHexEscape}},
			{"truncated \\x before newline", "\"\\x\n\"", []diag.Code{CodeInvalidHexEscape, CodeMultilineString, CodeUnterminatedString}},
			{"truncated \\x before NUL", "\"\\x\x00\"", []diag.Code{CodeInvalidHexEscape, CodeUnterminatedString, CodeControlChar, CodeUnterminatedString}},
			{"short \\u does not eat closing quote", `"\u12" message`, []diag.Code{CodeInvalidUnicodeEscape}},
			{"truncated \\u before newline", "\"\\u12\n\"", []diag.Code{CodeInvalidUnicodeEscape, CodeMultilineString, CodeUnterminatedString}},
			{"truncated \\u before NUL", "\"\\u12\x00\"", []diag.Code{CodeInvalidUnicodeEscape, CodeUnterminatedString, CodeControlChar, CodeUnterminatedString}},
			{"truncated \\U before newline", "\"\\U00\n\"", []diag.Code{CodeInvalidUnicodeEscape, CodeMultilineString, CodeUnterminatedString}},
			{"out-of-range \\U >= 0x200000", `"\U00200000"`, []diag.Code{CodeInvalidUnicodeEscape}},
			{"invalid \\/ escape", `"\/"`, []diag.Code{CodeInvalidEscape}},
			{"nested /* inside block comment", "/*/*/ message", []diag.Code{CodeNestedBlockComment}},
			{"nested /* after newline", "/*\n /* */ message", []diag.Code{CodeNestedBlockComment}},
			{"nested /* after newline star", "/*\n * /* */ message", []diag.Code{CodeNestedBlockComment}},
			{"triple star block comment", "/***/ message", nil},
			{"nested before close /**/", "/*/**/ message", []diag.Code{CodeNestedBlockComment}},
			{"multiline **/ close", "/*\n **/ message", nil},
			{"multiline closing */ after star", "/*\n * body\n */ message", nil},
			{"NUL after newline star in block comment", "/*\n *\x00", []diag.Code{CodeUnterminatedBlockComment, CodeControlChar}},
			{"unterminated /* at EOF", "/* open", []diag.Code{CodeUnterminatedBlockComment}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				b := []byte(tc.src)
				toks, diags := Lex(b, DefaultOptions())
				verifyLosslessPartition(t, b, toks)
				var gotCodes []diag.Code
				for _, d := range diags {
					gotCodes = append(gotCodes, d.Code)
				}
				if !slices.Equal(gotCodes, tc.wantCodes) {
					t.Fatalf("codes = %v, want %v (diags=%+v)", gotCodes, tc.wantCodes, diags)
				}
			})
		}

		// Verify nested "/*/*/" reports at 0:3 and still lexes "message" cleanly!
		nestedSrc := []byte("/*/*/ message")
		idx := span.NewLineIndex(nestedSrc)
		nestedToks, nestedDiags := Lex(nestedSrc, DefaultOptions())
		if pos, _ := idx.OffsetToPos(nestedDiags[0].Span.Start); pos != (span.Pos{Line: 0, Column: 3}) {
			t.Fatalf("nested /* pos = %+v, want (0,3)", pos)
		}
		if !nestedToks[0].IsKeyword(nestedSrc, "message") {
			t.Fatalf("expected 'message' after /*/*/, got %+v", nestedToks[0])
		}
	})
}

func TestNextURLTokenAndRepeatedEOF(t *testing.T) {
	t.Parallel()

	// Exercise all 15 non-alphanumeric URL punctuation characters (-. ~ ! $ & ( ) * + , ; = % /)
	// plus '#' leading/trailing textformat comments and '/' symbol in ModeTextFormat.
	src := []byte("# lead\n[  # comment\n  type.googleapis.com/a-b_0.~!$&()*+,;=%/MyMsg:@ ] { a: / } # trail\n# eof")
	var bag diag.Bag
	l := NewLexer(src, Options{File: "opt.textproto", Mode: ModeTextFormat, Bag: &bag})

	var tokens []Token
	tOpen := l.Next()
	tokens = append(tokens, tOpen)
	if !tOpen.IsSymbol(src, '[') {
		t.Fatalf("tOpen = %s %q, want '['", tOpen.Kind, tOpen.Text(src))
	}

	tURL := l.NextURLToken()
	tokens = append(tokens, tURL)
	if tURL.Kind != KindURLChars || tURL.Text(src) != "type.googleapis.com/a-b_0.~!$&()*+,;=%/MyMsg" {
		t.Fatalf("tURL = %s %q", tURL.Kind, tURL.Text(src))
	}

	tColon := l.NextURLToken()
	tokens = append(tokens, tColon)
	if !tColon.IsSymbol(src, ':') {
		t.Fatalf("tColon = %s %q, want ':'", tColon.Kind, tColon.Text(src))
	}

	tAt := l.NextURLToken()
	tokens = append(tokens, tAt)
	if !tAt.IsSymbol(src, '@') {
		t.Fatalf("tAt = %s %q, want '@'", tAt.Kind, tAt.Text(src))
	}

	tClose := l.NextURLToken()
	tokens = append(tokens, tClose)
	if !tClose.IsSymbol(src, ']') {
		t.Fatalf("tClose = %s %q, want ']'", tClose.Kind, tClose.Text(src))
	}

	for {
		tok := l.Next()
		tokens = append(tokens, tok)
		if tok.Kind == KindEOF {
			break
		}
	}
	verifyLosslessPartition(t, src, tokens)
	if bag.Len() != 0 || len(l.Diagnostics()) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", bag.Items())
	}

	// Verify standalone '/' at EOF in ModeProto (not '//' or '/*') and '.1' at offset 0.
	for _, snippet := range []string{"/", "x /", ".1", "\v\f\r "} {
		sb := []byte(snippet)
		stoks, sdiags := Lex(sb, DefaultOptions())
		verifyLosslessPartition(t, sb, stoks)
		if len(sdiags) != 0 {
			t.Fatalf("snippet %q emitted diagnostics: %+v", snippet, sdiags)
		}
	}

	// Subsequent Next() calls after KindEOF return empty EOF tokens without duplicating Leading trivia.
	eofSrc := []byte("   // trailing file comment")
	l2 := NewLexer(eofSrc, DefaultOptions())
	eof1 := l2.Next()
	eof2 := l2.Next()
	if eof1.Kind != KindEOF || len(eof1.Leading) != 2 {
		t.Fatalf("first EOF = %+v", eof1)
	}
	if eof2.Kind != KindEOF || len(eof2.Leading) != 0 || len(eof2.Trailing) != 0 {
		t.Fatalf("second EOF duplicated trivia: %+v", eof2)
	}
}

func TestLexerLosslessByteConservationRapid(t *testing.T) {
	t.Parallel()

	t.Run("arbitrary raw bytes", func(t *testing.T) {
		rapid.Check(t, func(t *rapid.T) {
			src := rapid.SliceOfBytesMatching(".*").Draw(t, "src")
			mode := Mode(rapid.IntRange(0, 1).Draw(t, "mode"))
			tokens, _ := Lex(src, Options{File: "fuzz.proto", Mode: mode})
			verifyLosslessPartition(t, src, tokens)
		})
	})

	t.Run("structured adversarial token and trivia soup including URL mode switches", func(t *testing.T) {
		fragments := [][]byte{
			[]byte("\xef\xbb\xbf"),
			{0xEF},
			{0xEF, 0xBB},
			{0x00},
			{0x01, 0x1F},
			{0x7F},
			[]byte("€"),
			[]byte(" "),
			[]byte("\t"),
			[]byte("\r\n"),
			[]byte("\n"),
			[]byte("// line comment"),
			[]byte("# hash comment"),
			[]byte("/* block */"),
			[]byte("/*\n * multi\n */"),
			[]byte("/*/*/"),
			[]byte("/* unterminated"),
			[]byte("message"),
			[]byte("export"),
			[]byte("a.1"),
			[]byte("123foo"),
			[]byte("0x1aF"),
			[]byte("0x"),
			[]byte("0755"),
			[]byte("089"),
			[]byte("00.5"),
			[]byte("1.25e-3"),
			[]byte("1e"),
			[]byte("2.5f"),
			[]byte(`"str\n\777\xaf\ud852\udf62"`),
			[]byte(`'unterminated`),
			[]byte("\"\\\n"),
			[]byte("[type.googleapis.com/pkg.Msg]"),
			[]byte(";"),
			[]byte("/"),
		}

		rapid.Check(t, func(t *rapid.T) {
			parts := rapid.SliceOfN(rapid.SampledFrom(fragments), 0, 30).Draw(t, "parts")
			var src []byte
			for _, p := range parts {
				src = append(src, p...)
			}
			mode := Mode(rapid.IntRange(0, 1).Draw(t, "mode"))
			l := NewLexer(src, Options{File: "soup.proto", Mode: mode})
			var tokens []Token
			inBracket := false
			for {
				var tok Token
				if inBracket {
					tok = l.NextURLToken()
					if tok.IsSymbol(src, ']') || tok.Kind == KindEOF {
						inBracket = false
					}
				} else {
					tok = l.Next()
					if tok.IsSymbol(src, '[') {
						inBracket = true
					}
				}
				tokens = append(tokens, tok)
				if tok.Kind == KindEOF {
					break
				}
			}
			verifyLosslessPartition(t, src, tokens)
		})
	})
}

func TestNextURLTokenStopsAtProtoCommentsInModeProto(t *testing.T) {
	t.Parallel()

	src := []byte("[acme.v1.ext/* block */ // line }\n]")
	l := NewLexer(src, Options{Mode: ModeProto})

	tokOpen := l.Next()
	if !tokOpen.IsSymbol(src, '[') {
		t.Fatalf("tokOpen = %+v", tokOpen)
	}
	tokURL := l.NextURLToken()
	if tokURL.Kind != KindURLChars || tokURL.Text(src) != "acme.v1.ext" {
		t.Fatalf("tokURL = %v %q, want KindURLChars %q", tokURL.Kind, tokURL.Text(src), "acme.v1.ext")
	}
	if len(tokURL.Trailing) < 2 {
		t.Fatalf("expected inline block + line comments in trailing trivia, got %+v", tokURL.Trailing)
	}
	tokClose := l.NextURLToken()
	if !tokClose.IsSymbol(src, ']') {
		t.Fatalf("tokClose = %v %q, want ']'", tokClose.Kind, tokClose.Text(src))
	}
	tokEOF := l.Next()
	verifyLosslessPartition(t, src, []Token{tokOpen, tokURL, tokClose, tokEOF})

	// In ModeTextFormat, `//` and `/*` are NOT comments, so `[acme.com//path/*v1*/Msg]` stays one KindURLChars token.
	tfSrc := []byte("[acme.com//path/*v1*/Msg]")
	tfLex := NewLexer(tfSrc, Options{Mode: ModeTextFormat})
	_ = tfLex.Next() // '['
	tfURL := tfLex.NextURLToken()
	if tfURL.Kind != KindURLChars || tfURL.Text(tfSrc) != "acme.com//path/*v1*/Msg" {
		t.Fatalf("ModeTextFormat tfURL = %v %q", tfURL.Kind, tfURL.Text(tfSrc))
	}
}
