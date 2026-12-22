package protogen_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/token"
	"pgregory.net/rapid"
)

type shrinkCaptureTB struct {
	name   string
	failed bool
}

func (s *shrinkCaptureTB) Helper()               {}
func (s *shrinkCaptureTB) Name() string          { return s.name }
func (s *shrinkCaptureTB) Logf(string, ...any)   {}
func (s *shrinkCaptureTB) Log(...any)            {}
func (s *shrinkCaptureTB) Skipf(string, ...any)  {}
func (s *shrinkCaptureTB) Skip(...any)           {}
func (s *shrinkCaptureTB) SkipNow()              {}
func (s *shrinkCaptureTB) Errorf(string, ...any) { s.failed = true }
func (s *shrinkCaptureTB) Error(...any)          { s.failed = true }
func (s *shrinkCaptureTB) Fatalf(string, ...any) { s.failed = true }
func (s *shrinkCaptureTB) Fatal(...any)          { s.failed = true }
func (s *shrinkCaptureTB) FailNow()              { s.failed = true }
func (s *shrinkCaptureTB) Fail()                 { s.failed = true }
func (s *shrinkCaptureTB) Failed() bool          { return s.failed }

func nonTriviaTokens(src string) []string {
	toks, diags := token.Lex([]byte(src), token.DefaultOptions())
	if len(diags) > 0 {
		return nil
	}
	out := make([]string, 0, len(toks))
	raw := []byte(src)
	for _, tk := range toks {
		if tk.Kind == token.KindEOF {
			break
		}
		out = append(out, string(tk.Bytes(raw)))
	}
	return out
}

func TestScanSurfaceLosslessAndEdgeCases(t *testing.T) {
	t.Parallel()

	if got := protogen.ScanSurface(""); got != nil {
		t.Fatalf("ScanSurface(empty) = %v, want nil", got)
	}

	sample := "\xEF\xBB\xBF// header */ line\n" +
		`syntax = "proto3";` + "\r\n" +
		`option (a/b) = 'esc\'quote';` + "\n" +
		"/* multi\n * block */ message M { int32 x = 1; /* unclosed"
	segs := protogen.ScanSurface(sample)
	if len(segs) == 0 || segs[0].Kind != protogen.SegmentBOM {
		t.Fatalf("expected leading SegmentBOM, got %+v", segs)
	}
	var rebuilt strings.Builder
	for _, seg := range segs {
		rebuilt.WriteString(seg.Text)
	}
	if rebuilt.String() != sample {
		t.Fatalf("ScanSurface not lossless:\ngot:  %q\nwant: %q", rebuilt.String(), sample)
	}

	// Trailing backslash before newline in an unterminated string must not swallow the next line.
	untermSlash := "\"abc\\\n// real comment\n"
	comments := protogen.ExtractComments(untermSlash)
	if !slices.Equal(comments, []string{"real comment"}) {
		t.Fatalf("ExtractComments(%q) = %q, want [\"real comment\"]", untermSlash, comments)
	}

	// Verify exact lexer parity on embedded NUL bytes and vertical-tab / form-feed horizontal whitespace.
	parityCases := []struct {
		name         string
		src          string
		wantSegments []protogen.Segment
		wantComments []string
	}{
		{
			name: "block_comment_terminated_at_nul",
			src:  "/* \x00 */ *bar",
			wantSegments: []protogen.Segment{
				{Kind: protogen.SegmentComment, Text: "/* "},
				{Kind: protogen.SegmentOther, Text: "\x00"},
				{Kind: protogen.SegmentWhitespace, Text: " "},
				{Kind: protogen.SegmentOther, Text: "*/"},
				{Kind: protogen.SegmentWhitespace, Text: " "},
				{Kind: protogen.SegmentOther, Text: "*bar"},
			},
			wantComments: []string{""},
		},
		{
			name: "empty_block_comment_followed_by_token",
			src:  "/**/ *bar",
			wantSegments: []protogen.Segment{
				{Kind: protogen.SegmentComment, Text: "/**/"},
				{Kind: protogen.SegmentWhitespace, Text: " "},
				{Kind: protogen.SegmentOther, Text: "*bar"},
			},
			wantComments: []string{""},
		},
		{
			name: "block_comment_immediate_nul_at_offset_zero",
			src:  "/*\x00*/",
			wantSegments: []protogen.Segment{
				{Kind: protogen.SegmentComment, Text: "/*"},
				{Kind: protogen.SegmentOther, Text: "\x00*/"},
			},
			wantComments: []string{""},
		},
		{
			name: "string_backslash_does_not_escape_nul",
			src:  "\"a\\\x00b\"",
			wantSegments: []protogen.Segment{
				{Kind: protogen.SegmentString, Text: "\"a\\"},
				{Kind: protogen.SegmentOther, Text: "\x00b"},
				{Kind: protogen.SegmentString, Text: "\""},
			},
			wantComments: nil,
		},
		{
			name: "string_terminated_at_raw_nul",
			src:  "\"a\x00b\"",
			wantSegments: []protogen.Segment{
				{Kind: protogen.SegmentString, Text: "\"a"},
				{Kind: protogen.SegmentOther, Text: "\x00b"},
				{Kind: protogen.SegmentString, Text: "\""},
			},
			wantComments: nil,
		},
		{
			name: "line_comment_terminated_at_nul",
			src:  "// c\x00tail",
			wantSegments: []protogen.Segment{
				{Kind: protogen.SegmentComment, Text: "// c"},
				{Kind: protogen.SegmentOther, Text: "\x00tail"},
			},
			wantComments: []string{"c"},
		},
		{
			name: "form_feed_and_vertical_tab_horizontal_whitespace",
			src:  "syntax\f=\v\"proto3\";\n",
			wantSegments: []protogen.Segment{
				{Kind: protogen.SegmentOther, Text: "syntax"},
				{Kind: protogen.SegmentWhitespace, Text: "\f"},
				{Kind: protogen.SegmentOther, Text: "="},
				{Kind: protogen.SegmentWhitespace, Text: "\v"},
				{Kind: protogen.SegmentString, Text: "\"proto3\""},
				{Kind: protogen.SegmentOther, Text: ";"},
				{Kind: protogen.SegmentWhitespace, Text: "\n"},
			},
			wantComments: nil,
		},
	}
	for _, tc := range parityCases {
		gotSegs := protogen.ScanSurface(tc.src)
		if !slices.Equal(gotSegs, tc.wantSegments) {
			t.Fatalf("%s: ScanSurface(%q) =\n%+v\nwant:\n%+v", tc.name, tc.src, gotSegs, tc.wantSegments)
		}
		gotComments := protogen.ExtractComments(tc.src)
		if !slices.Equal(gotComments, tc.wantComments) {
			t.Fatalf("%s: ExtractComments(%q) = %q, want %q", tc.name, tc.src, gotComments, tc.wantComments)
		}
	}

	// PerturbTrivia on "/* \x00 */ *bar" with block-comment tightening enabled must
	// never treat "*/" after NUL as a block-comment closer or merge "*/" into "*bar".
	baseNulToks, baseNulDiags := token.Lex([]byte("/* \x00 */ *bar"), token.DefaultOptions())
	var wantNulTexts []string
	for _, tk := range baseNulToks {
		if tk.Kind != token.KindEOF {
			wantNulTexts = append(wantNulTexts, string(tk.Bytes([]byte("/* \x00 */ *bar"))))
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		perturbed := protogen.PerturbTrivia(rt, "/* \x00 */ *bar", protogen.DefaultTriviaOptions())
		if strings.Contains(perturbed, "*/*bar") {
			rt.Fatalf("PerturbTrivia tightened non-comment */ before *bar: %q", perturbed)
		}
		pToks, pDiags := token.Lex([]byte(perturbed), token.DefaultOptions())
		var gotNulTexts []string
		for _, tk := range pToks {
			if tk.Kind != token.KindEOF {
				gotNulTexts = append(gotNulTexts, string(tk.Bytes([]byte(perturbed))))
			}
		}
		if !slices.Equal(gotNulTexts, wantNulTexts) || len(pDiags) != len(baseNulDiags) {
			rt.Fatalf("PerturbTrivia altered lex stream on NUL block comment: toks=%q (want %q) diags=%d (want %d) perturbed=%q",
				gotNulTexts, wantNulTexts, len(pDiags), len(baseNulDiags), perturbed)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		raw := rapid.SliceOfN(rapid.Byte(), 0, 128).Draw(rt, "raw")
		src := string(raw)
		parts := protogen.ScanSurface(src)
		var b strings.Builder
		for i, p := range parts {
			if p.Text == "" {
				rt.Fatalf("empty segment at %d: %+v", i, p)
			}
			if i > 0 && parts[i-1].Kind == protogen.SegmentOther && p.Kind == protogen.SegmentOther {
				rt.Fatalf("uncoalesced adjacent SegmentOther runs at %d", i)
			}
			b.WriteString(p.Text)
		}
		if b.String() != src {
			rt.Fatalf("lossless surface mismatch")
		}
	})
}

func TestCommentAndWhitespaceGenerators(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		h := protogen.HorizWSGen().Draw(rt, "horiz")
		if h == "" || strings.Trim(h, " \t") != "" {
			rt.Fatalf("HorizWSGen() = %q, want non-empty horizontal spaces/tabs", h)
		}
		ws := protogen.WhitespaceGen().Draw(rt, "ws")
		if strings.Trim(ws, " \t\r\n") != "" {
			rt.Fatalf("WhitespaceGen() = %q, want pure ASCII whitespace", ws)
		}
		c := protogen.CommentGen().Draw(rt, "comment")
		extracted := protogen.ExtractComments(c)
		if len(extracted) != 1 || extracted[0] == "" {
			rt.Fatalf("CommentGen() = %q produced extracted comments %q", c, extracted)
		}
	})
}

func TestPerturbTriviaPreservesTokensAndComments(t *testing.T) {
	t.Parallel()

	const base = "\xEF\xBB\xBF// top comment\n\n" +
		`edition = "2024";` + "\n" +
		"package acme.v1;\n\n" +
		"/* lead */ export message Item /* before-slash */ // line\n" +
		"{\n" +
		"  /* block-before-ident */ string name = 1;\n" +
		"  int32 count = 2;\n" +
		"}\n"

	wantTokens := nonTriviaTokens(base)
	wantComments := protogen.ExtractComments(base)
	if len(wantTokens) == 0 {
		t.Fatalf("base tokens unexpectedly empty")
	}

	for _, opts := range []protogen.TriviaOptions{
		{},
		protogen.DefaultTriviaOptions(),
		{
			AllowBOM:                    true,
			AllowCRLF:                   true,
			AllowBlankLineExpansion:     true,
			AllowBlockCommentTightening: true,
		},
	} {
		rapid.Check(t, func(rt *rapid.T) {
			perturbed := protogen.PerturbTrivia(rt, base, opts)
			if !opts.AllowBOM && strings.HasPrefix(perturbed, "\xEF\xBB\xBF") {
				rt.Fatalf("PerturbTrivia emitted BOM when AllowBOM=false")
			}
			if !opts.AllowCRLF && strings.Contains(perturbed, "\r") {
				rt.Fatalf("PerturbTrivia emitted CR when AllowCRLF=false")
			}
			if strings.Contains(perturbed, "*//") {
				rt.Fatalf("PerturbTrivia collapsed space between closing block comment and following comment:\n%s", perturbed)
			}
			gotTokens := nonTriviaTokens(perturbed)
			if !slices.Equal(gotTokens, wantTokens) {
				rt.Fatalf("token stream changed after PerturbTrivia:\ngot:  %q\nwant: %q\nsrc:\n%s", gotTokens, wantTokens, perturbed)
			}
			gotComments := protogen.ExtractComments(perturbed)
			if !slices.Equal(gotComments, wantComments) {
				rt.Fatalf("comments changed after PerturbTrivia:\ngot:  %q\nwant: %q", gotComments, wantComments)
			}
		})
	}

	// No-whitespace input path.
	rapid.Check(t, func(rt *rapid.T) {
		opts := protogen.DefaultTriviaOptions()
		opts.AllowBOM = true
		got := protogen.PerturbTrivia(rt, "message{}", opts)
		if strings.TrimPrefix(got, "\xEF\xBB\xBF") != "message{}" {
			rt.Fatalf("unexpected no-whitespace PerturbTrivia result: %q", got)
		}
	})
}

func TestSegmentIsBlockCommentAndAdjacentTokenBoundaries(t *testing.T) {
	t.Parallel()

	segCases := []struct {
		name string
		seg  protogen.Segment
		want bool
	}{
		{"closed_empty_block", protogen.Segment{Kind: protogen.SegmentComment, Text: "/**/"}, true},
		{"closed_block_with_body", protogen.Segment{Kind: protogen.SegmentComment, Text: "/* note */"}, true},
		{"closed_block_containing_nul", protogen.Segment{Kind: protogen.SegmentComment, Text: "/* \x00 */"}, false},
		{"overlapping_three_byte_unclosed", protogen.Segment{Kind: protogen.SegmentComment, Text: "/*/"}, false},
		{"unclosed_block_comment", protogen.Segment{Kind: protogen.SegmentComment, Text: "/* unclosed"}, false},
		{"line_comment_ending_with_block_closer", protogen.Segment{Kind: protogen.SegmentComment, Text: "// note */"}, false},
		{"non_comment_with_block_delimiters", protogen.Segment{Kind: protogen.SegmentOther, Text: "/*x*/"}, false},
		{"non_comment_star_slash", protogen.Segment{Kind: protogen.SegmentOther, Text: "foo*/"}, false},
		{"string_with_block_delimiters", protogen.Segment{Kind: protogen.SegmentString, Text: `"/*x*/"`}, false},
	}
	for _, tc := range segCases {
		if got := tc.seg.IsBlockComment(); got != tc.want {
			t.Fatalf("%s: (%+v).IsBlockComment() = %v, want %v", tc.name, tc.seg, got, tc.want)
		}
	}

	boundaryInputs := []string{
		"foo*/ *bar",
		"*/ *",
		"foo*/ *bar */",
		"/ /",
		"/ *",
		"- -",
		"- 5",
		". 5",
		"foo .5",
		"123 foo",
		"0 x1",
		`"str*/" *bar`,
		"/**/ *bar",
		"/* real */ *bar",
		"/* real */ / bar",
		"/* real */ // trailing\nbar",
		"syntax\f=\v\"proto3\";\n",
	}

	for _, src := range boundaryInputs {
		wantTokens := nonTriviaTokens(src)
		if len(wantTokens) == 0 {
			t.Fatalf("expected valid baseline tokens for %q", src)
		}
		wantComments := protogen.ExtractComments(src)

		opts := protogen.DefaultTriviaOptions()
		opts.AllowBlockCommentTightening = true
		sawTightRealBlock := false

		rapid.Check(t, func(rt *rapid.T) {
			perturbed := protogen.PerturbTrivia(rt, src, opts)
			if src == "/* real */ *bar" && strings.Contains(perturbed, "/* real */*bar") {
				sawTightRealBlock = true
			}
			if strings.Contains(perturbed, "*//") {
				rt.Fatalf("PerturbTrivia collapsed space before slash on %q -> %q", src, perturbed)
			}
			gotTokens := nonTriviaTokens(perturbed)
			if !slices.Equal(gotTokens, wantTokens) {
				rt.Fatalf("token stream corrupted for %q:\ngot:  %q\nwant: %q\nperturbed: %q", src, gotTokens, wantTokens, perturbed)
			}
			gotComments := protogen.ExtractComments(perturbed)
			if !slices.Equal(gotComments, wantComments) {
				rt.Fatalf("comments corrupted for %q:\ngot:  %q\nwant: %q\nperturbed: %q", src, gotComments, wantComments, perturbed)
			}
		})

		if src == "/* real */ *bar" && !sawTightRealBlock {
			t.Fatalf("expected AllowBlockCommentTightening to tighten real block comment before *bar")
		}
	}
}

func TestPerturbTriviaShrinksToMinimalCanonicalWhitespace(t *testing.T) {
	t.Chdir(t.TempDir())

	const src = "  syntax   =  \"proto3\" ;\r\n\r\n\r\nmessage   Item  {\t int32   id = 1 ; }\t "
	var last string
	capTB := &shrinkCaptureTB{name: "TestPerturbTriviaShrink"}
	opts := protogen.DefaultTriviaOptions()
	opts.AllowBOM = true

	rapid.Check(capTB, func(rt *rapid.T) {
		last = protogen.PerturbTrivia(rt, src, opts)
		// Deliberately fail whenever message Item is present (always true) so rapid
		// shrinks PerturbTrivia all the way to its minimal trivia representation.
		if strings.Contains(last, "Item") {
			rt.Fatalf("shrink target hit")
		}
	})
	if !capTB.Failed() {
		t.Fatalf("expected deliberate property failure")
	}
	const wantShrunk = "syntax = \"proto3\" ;\n\nmessage Item { int32 id = 1 ; }"
	if last != wantShrunk {
		t.Fatalf("PerturbTrivia shrunk to:\n%q\nwant:\n%q", last, wantShrunk)
	}
}
