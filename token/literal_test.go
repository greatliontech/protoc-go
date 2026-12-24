package token

import (
	"bytes"
	"errors"
	"math"
	"testing"

	"pgregory.net/rapid"
)

func TestIsIdentAndIntBase(t *testing.T) {
	t.Parallel()

	for _, valid := range []string{"a", "z", "A", "Z", "_", "__proto", "Foo_Bar_09azAZ"} {
		if !IsIdent(valid) {
			t.Errorf("IsIdent(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"", "0abc", "9z", "@foo", "[foo", "`foo", "{foo", "a@", "a[", "a`", "a{", "a/", "a:", "foo.bar", "foo-bar", "foo bar", "€"} {
		if IsIdent(invalid) {
			t.Errorf("IsIdent(%q) = true, want false", invalid)
		}
	}

	if IntBase("0") != 10 || IntBase("42") != 10 || IntBase("00") != 8 || IntBase("0755") != 8 || IntBase("0x1") != 16 || IntBase("0XFF") != 16 {
		t.Fatalf("IntBase mismatch")
	}
}

func TestParseUintLiteralBoundaries(t *testing.T) {
	t.Parallel()

	validCases := []struct {
		raw  string
		max  uint64
		want uint64
	}{
		{"0", math.MaxUint64, 0},
		{"00", math.MaxUint64, 0},
		{"0x", math.MaxUint64, 0},
		{"0X", math.MaxUint64, 0},
		{"0x0", math.MaxUint64, 0},
		{"0X00", math.MaxUint64, 0},
		{"2147483647", math.MaxInt32, 2147483647},
		{"0x80000000", 1 << 31, 0x80000000},
		{"0777", math.MaxUint32, 0o777},
		{"18446744073709551615", math.MaxUint64, math.MaxUint64},
		{"0xffffffffffffffff", math.MaxUint64, math.MaxUint64},
		{"0XFFFFFFFFFFFFFFFF", math.MaxUint64, math.MaxUint64},
		{"01777777777777777777777", math.MaxUint64, math.MaxUint64},
		{"18446744073709551614", math.MaxUint64, math.MaxUint64 - 1},
		{"0", 0, 0},
	}
	for _, tc := range validCases {
		got, ok := ParseUintLiteral(tc.raw, tc.max)
		if !ok || got != tc.want {
			t.Errorf("ParseUintLiteral(%q, %d) = (%d, %v), want (%d, true)", tc.raw, tc.max, got, ok, tc.want)
		}
	}

	invalidCases := []struct {
		raw string
		max uint64
	}{
		{"", math.MaxUint64},
		{"-1", math.MaxUint64},
		{"+1", math.MaxUint64},
		{"1", 0},
		{"08", math.MaxUint64},
		{"0541823", math.MaxUint64},
		{"0x@", math.MaxUint64},
		{"0xG", math.MaxUint64},
		{"0x`", math.MaxUint64},
		{"0xg", math.MaxUint64},
		{"2147483648", math.MaxInt32},
		{"18446744073709551616", math.MaxUint64},
		{"0x10000000000000000", math.MaxUint64},
		{"02000000000000000000000", math.MaxUint64},
		{"1_000", math.MaxUint64},
	}
	for _, tc := range invalidCases {
		if got, ok := ParseUintLiteral(tc.raw, tc.max); ok {
			t.Errorf("ParseUintLiteral(%q, %d) = (%d, true), want false", tc.raw, tc.max, got)
		}
	}
}

func TestParseFloatLiteralAndNarrowFloat32(t *testing.T) {
	t.Parallel()

	validFloats := []struct {
		raw  string
		want float64
	}{
		{"0", 0},
		{"0.", 0},
		{"0.0", 0},
		{".5", 0.5},
		{"1.25", 1.25},
		{"1e3", 1000},
		{"1E+3", 1000},
		{"1.5e-2", 0.015},
		{"2.5f", 2.5},
		{"7F", 7},
		{"0f", 0},
		{"1e", 1},
		{"1.5e+", 1.5},
		{"1.5e-", 1.5},
		{"1ef", 1},
		{"1e500", math.Inf(1)}, // Overflow -> +Inf without error
		{"1e-500", 0},          // Underflow -> 0.0 without error
	}
	for _, tc := range validFloats {
		got, ok := ParseFloatLiteral(tc.raw)
		if !ok || got != tc.want {
			t.Errorf("ParseFloatLiteral(%q) = (%v, %v), want (%v, true)", tc.raw, got, ok, tc.want)
		}
	}

	for _, bad := range []string{
		"", ".", "f", "e", "E", "+", "-", "e+", "e-", "1+", "1-", ".e2",
		"-1.0", "+1.0", "1_0.5", "0x1.fp3",
		"inf", "Infinity", "nan", "NaN",
		"1.2.3", "1e2e3", "1e2e", "1e2e+", "1e2e-", "1e2ef", "1e2e+f", "1e+e", "1e+2+3",
	} {
		if got, ok := ParseFloatLiteral(bad); ok {
			t.Errorf("ParseFloatLiteral(%q) = (%v, true), want false", bad, got)
		}
	}

	// NarrowFloat32 exact clamping boundary (3.4028235677973366e+38).
	if got := NarrowFloat32(float64(math.MaxFloat32)); got != math.MaxFloat32 {
		t.Errorf("NarrowFloat32(MaxFloat32) = %v, want MaxFloat32", got)
	}
	if got := NarrowFloat32(-float64(math.MaxFloat32)); got != -math.MaxFloat32 {
		t.Errorf("NarrowFloat32(-MaxFloat32) = %v, want -MaxFloat32", got)
	}
	if got := NarrowFloat32(maxFloat32Clamp); got != math.MaxFloat32 {
		t.Errorf("NarrowFloat32(maxFloat32Clamp) = %v, want MaxFloat32", got)
	}
	if got := NarrowFloat32(-maxFloat32Clamp); got != -math.MaxFloat32 {
		t.Errorf("NarrowFloat32(-maxFloat32Clamp) = %v, want -MaxFloat32", got)
	}
	aboveClamp := math.Nextafter(maxFloat32Clamp, math.Inf(1))
	if got := NarrowFloat32(aboveClamp); !math.IsInf(float64(got), 1) {
		t.Errorf("NarrowFloat32(Nextafter(clamp, +Inf)) = %v, want +Inf", got)
	}
	if got := NarrowFloat32(-aboveClamp); !math.IsInf(float64(got), -1) {
		t.Errorf("NarrowFloat32(-Nextafter(clamp, +Inf)) = %v, want -Inf", got)
	}
	if got := NarrowFloat32(math.NaN()); !math.IsNaN(float64(got)) {
		t.Errorf("NarrowFloat32(NaN) = %v, want NaN", got)
	}
	if got := NarrowFloat32(1.5); got != 1.5 {
		t.Errorf("NarrowFloat32(1.5) = %v, want 1.5", got)
	}
}

func TestUnescapeStringConcatStringsAndSurrogates(t *testing.T) {
	t.Parallel()

	if UnescapeString(nil) != nil || UnescapeString([]byte("unquoted")) != nil {
		t.Fatalf("UnescapeString must return nil on empty/unquoted input")
	}
	if got := AppendUnescapedString([]byte("keep"), nil); string(got) != "keep" {
		t.Fatalf("AppendUnescapedString(keep, nil) = %q, want keep", got)
	}
	if got := AppendUnescapedString([]byte("keep"), []byte("unquoted")); string(got) != "keep" {
		t.Fatalf("AppendUnescapedString(keep, unquoted) = %q, want keep", got)
	}

	cases := []struct {
		name string
		raw  string
		want []byte
	}{
		{"empty double", `""`, []byte{}},
		{"empty single", `''`, []byte{}},
		{"single-quoted payload", `'abc'`, []byte("abc")},
		{"simple escapes", `"\a\b\f\n\r\t\v\\\?\'\"\/"`, []byte{'\a', '\b', '\f', '\n', '\r', '\t', '\v', '\\', '?', '\'', '"', '?'}},
		{"octal 1, 2, 3 digits at EOF and modulo 256", `"\7"`, []byte{7}},
		{"octal 2 digits at EOF", `"\77"`, []byte{0o77}},
		{"octal greedy 1-3 and modulo 256", `"\0\739\377\400\777"`, []byte{0x00, 0o73, '9', 0xFF, 0x00, 0xFF}},
		{"hex 1-2 digits max", `"\x1g\x123\XAf"`, []byte{0x01, 'g', 0x12, '3', 0xAF}},
		{"unterminated \\x at EOF", `"\x`, []byte{0x00}},
		{"unterminated \\x1 at EOF", `"\x1`, []byte{0x01}},
		{"BMP unicode", `"\u0041\u20ac"`, []byte("A€")},
		{"UTF-8 width boundaries", `"\u007f\u0080\u07ff\u0800\uffff\U00010000"`, []byte("\x7f\u0080\u07ff\u0800\uffff\U00010000")},
		{"surrogate range boundaries: d7ff, min pair d800+dc00, max pair dbff+dfff, e000", `"\ud7ff\ud800\udc00\udbff\udfff\ue000"`, append(append(append([]byte("\ud7ff"), []byte("\U00010000")...), []byte("\U0010ffff")...), []byte("\ue000")...)},
		{"two trail surrogates dc00+dc00 not combined", `"\udc00\udc00"`, []byte{0xED, 0xB0, 0x80, 0xED, 0xB0, 0x80}},
		{"two head surrogates d800+dbff not combined", `"\ud800\udbff"`, []byte{0xED, 0xA0, 0x80, 0xED, 0xAF, 0xBF}},
		{"head + head + trail combines second pair only", `"\ud800\ud800\udc00"`, []byte{0xED, 0xA0, 0x80, 0xF0, 0x90, 0x80, 0x80}},
		{"head + e000 not combined", `"\ud800\ue000"`, append([]byte{0xED, 0xA0, 0x80}, []byte("\ue000")...)},
		{"lone max trail surrogate dfff CESU-8", `"\udfff"`, []byte{0xED, 0xBF, 0xBF}},
		{"UTF-16 surrogate pair via \\u+\\u", `"\ud852\udf62"`, []byte("𤭢")},
		{"UTF-16 surrogate via \\U0000D852+\\uDF62", `"\U0000d852\udf62"`, []byte("𤭢")},
		{"head surrogate + uppercase \\U0000DF62 NOT combined", `"\ud852\U0000df62"`, []byte{0xED, 0xA1, 0x92, 0xED, 0xBD, 0xA2}},
		{"lone head surrogate CESU-8", `"\ud852"`, []byte{0xED, 0xA1, 0x92}},
		{"lone trail surrogate CESU-8", `"\udf62"`, []byte{0xED, 0xBD, 0xA2}},
		{"head surrogate followed by non-trail \\u0041", `"\ud852\u0041"`, []byte{0xED, 0xA1, 0x92, 'A'}},
		{"\\U0010ffff max scalar", `"\U0010ffff"`, []byte{0xF4, 0x8F, 0xBF, 0xBF}},
		{"\\U00110000..001FFFFF literal lowercase preservation", `"\U00110000\U001ABCDE\U001fffff"`, []byte(`\U00110000\U001abcde\U001fffff`)},
		{"malformed short \\u preserves closing quote exclusion", `"\u12"`, []byte("u12")},
		{"unterminated string with escaped quote", `"\"`, []byte{'"'}},
		{"unterminated string with trailing backslash", `"abc\`, []byte(`abc\`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := UnescapeString([]byte(tc.raw))
			if !bytes.Equal(got, tc.want) {
				t.Errorf("UnescapeString(%s) = %x (%q), want %x (%q)", tc.raw, got, got, tc.want, tc.want)
			}
		})
	}

	// ConcatStrings across mixed quotes, comments, and newlines.
	concatSrc := []byte(`"hello " /* mid */ 'world' + "\x21"`)
	toks, diags := Lex(concatSrc, DefaultOptions())
	if len(diags) != 0 {
		t.Fatalf("diags = %+v", diags)
	}
	joined := ConcatStrings(concatSrc, []Token{toks[0], toks[1], toks[3]})
	if string(joined) != "hello world!" {
		t.Fatalf("ConcatStrings = %q, want %q", joined, "hello world!")
	}
}

func TestIsTerminatedString(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  []byte
		want bool
	}{
		{"nil", nil, false},
		{"empty", []byte{}, false},
		{"single_double_quote", []byte(`"`), false},
		{"single_single_quote", []byte(`'`), false},
		{"empty_double_quoted", []byte(`""`), true},
		{"empty_single_quoted", []byte(`''`), true},
		{"terminated_double", []byte(`"hello"`), true},
		{"terminated_single", []byte(`'hello'`), true},
		{"mismatched_double_to_single", []byte(`"hello'`), false},
		{"mismatched_single_to_double", []byte(`'hello"`), false},
		{"escaped_trailing_backslash_double", []byte(`"abc\\"`), true},
		{"escaped_trailing_backslash_single", []byte(`'abc\\'`), true},
		{"three_backslashes_unterminated", []byte(`"abc\\\"`), false},
		{"three_backslashes_plus_closing_quote_terminated", []byte(`"abc\\\""`), true},
		{"four_backslashes_terminated", []byte(`"abc\\\\"`), true},
		{"unterminated_escaped_double_quote", []byte(`"esc\"`), false},
		{"unterminated_escaped_single_quote", []byte(`'esc\'`), false},
		{"unterminated_trailing_backslash", []byte(`"abc\`), false},
		{"unterminated_plain", []byte(`"typing_incomplete`), false},
		{"unterminated_single_plain", []byte(`'typing_incomplete`), false},
		{"escaped_inner_quote_terminated", []byte(`"a\"b"`), true},
		{"non_string_ident", []byte(`message`), false},
		{"non_string_int", []byte(`12345`), false},
		{"non_string_matching_first_last", []byte(`aba`), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsTerminatedString(tc.raw); got != tc.want {
				t.Fatalf("IsTerminatedString(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}

	// Differential check against Lexer string diagnostics over escaped/unterminated runs.
	t.Run("rapid_differential", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			quote := rapid.SampledFrom([]byte{'"', '\''}).Draw(rt, "quote")
			body := rapid.SliceOfN(rapid.SampledFrom([]byte{'a', 'b', '\\'}), 0, 12).Draw(rt, "body")
			closeWithQuote := rapid.Bool().Draw(rt, "close_quote")

			var raw []byte
			raw = append(raw, quote)
			raw = append(raw, body...)
			if closeWithQuote {
				raw = append(raw, quote)
			}
			toks, diags := Lex(raw, DefaultOptions())
			if len(toks) != 2 || toks[0].Kind != KindString || toks[1].Kind != KindEOF {
				return
			}
			hasUnterm := false
			for _, d := range diags {
				if d.Code == CodeUnterminatedString || d.Code == CodeMultilineString {
					hasUnterm = true
				}
			}
			got := IsTerminatedString(toks[0].Bytes(raw))
			if got == hasUnterm {
				rt.Fatalf("raw=%q IsTerminatedString=%v but hasUnterm=%v (diags=%+v)", raw, got, hasUnterm, diags)
			}
		})
	})
}

func TestCEscapeAndCUnescapeBytes(t *testing.T) {
	t.Parallel()

	raw := []byte{0x00, '\n', '\r', '\t', '"', '\'', '\\', 'A', '~', 0x7F, 0x80, 0xFF}
	escaped := CEscapeBytes(raw)
	wantEscaped := `\000\n\r\t\"\'\\A~\177\200\377`
	if escaped != wantEscaped {
		t.Fatalf("CEscapeBytes = %q, want %q", escaped, wantEscaped)
	}
	roundTrip, err := CUnescapeBytes(escaped)
	if err != nil || !bytes.Equal(roundTrip, raw) {
		t.Fatalf("CUnescapeBytes(%q) = (%x, %v), want %x", escaped, roundTrip, err, raw)
	}

	// Additional valid CUnescapeBytes forms (\a, \b, \f, \v, \?, 1-2 digit octal, \x, \u, \U).
	extra, err := CUnescapeBytes(`\a\b\f\v\?\7\77\7a\77a\x00ab\u00e9\U00024b62`)
	if err != nil || !bytes.Equal(extra, append([]byte{'\a', '\b', '\f', '\v', '?', 7, 0o77, 7, 'a', 0o77, 'a', 0xAB}, []byte("é𤭢")...)) {
		t.Fatalf("CUnescapeBytes extra = (%x, %v)", extra, err)
	}
	if oneOct, err := CUnescapeBytes(`\7`); err != nil || !bytes.Equal(oneOct, []byte{7}) {
		t.Fatalf("CUnescapeBytes(\\7) = (%x, %v)", oneOct, err)
	}
	if twoOct, err := CUnescapeBytes(`\77`); err != nil || !bytes.Equal(twoOct, []byte{0o77}) {
		t.Fatalf("CUnescapeBytes(\\77) = (%x, %v)", twoOct, err)
	}

	// Additional valid boundary escapes (\377, \xff, \U0010ffff).
	maxBounds, err := CUnescapeBytes(`\377\xff\U0010ffff`)
	if err != nil || !bytes.Equal(maxBounds, append([]byte{0xFF, 0xFF}, []byte("\U0010ffff")...)) {
		t.Fatalf("CUnescapeBytes maxBounds = (%x, %v)", maxBounds, err)
	}

	// Error cases in CUnescapeBytes (unlike .proto string literals, >0xff octal/hex and surrogates fail!).
	for _, tc := range []struct {
		in         string
		wantOffset int
	}{
		{`\`, 0},
		{`\400`, 0},
		{`ab\400`, 2},
		{`\x`, 0},
		{`\xz`, 0},
		{`z\x100`, 1},
		{`\u12`, 0},
		{`p\u123z`, 1},
		{`pq\ud800`, 2},
		{`\U1234`, 0},
		{`a\U00110000`, 1},
		{`abc\U0000dfff`, 3},
		{`\n\q`, 2},
	} {
		_, err := CUnescapeBytes(tc.in)
		if !errors.Is(err, ErrInvalidEscape) {
			t.Errorf("CUnescapeBytes(%q) err = %v, want errors.Is(_, ErrInvalidEscape)", tc.in, err)
			continue
		}
		var ue *UnescapeError
		if !errors.As(err, &ue) {
			t.Errorf("CUnescapeBytes(%q) err = %T, want *UnescapeError", tc.in, err)
			continue
		}
		if ue.Offset != tc.wantOffset {
			t.Errorf("CUnescapeBytes(%q) Offset = %d, want %d", tc.in, ue.Offset, tc.wantOffset)
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		b := rapid.SliceOf(rapid.Byte()).Draw(rt, "bytes")
		esc := CEscapeBytes(b)
		for i := 0; i < len(esc); i++ {
			if esc[i] < 0x20 || esc[i] > 0x7E {
				rt.Fatalf("CEscapeBytes emitted non-printable ASCII byte 0x%02x in %q", esc[i], esc)
			}
		}
		dec, err := CUnescapeBytes(esc)
		if err != nil {
			rt.Fatalf("CUnescapeBytes(CEscapeBytes(%x)) error: %v", b, err)
		}
		if !bytes.Equal(dec, b) {
			rt.Fatalf("round-trip mismatch: got %x, want %x", dec, b)
		}
		// Also verify UnescapeString('"' + CEscapeBytes(b) + '"') round-trips every arbitrary []byte!
		quoted := make([]byte, 0, len(esc)+2)
		quoted = append(quoted, '"')
		quoted = append(quoted, esc...)
		quoted = append(quoted, '"')
		strDec := UnescapeString(quoted)
		if !bytes.Equal(strDec, b) {
			rt.Fatalf("UnescapeString round-trip mismatch: got %x, want %x", strDec, b)
		}
	})
}
