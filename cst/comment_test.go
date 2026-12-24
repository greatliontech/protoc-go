package cst_test

import (
	"slices"
	"testing"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/token"
)

func lexRedTokens(t *testing.T, src string) []cst.Token {
	t.Helper()
	raw := []byte(src)
	toks, _ := token.Lex(raw, token.DefaultOptions())
	b := cst.NewBuilder(raw)
	b.StartNode(cst.KindFile)
	for _, tk := range toks {
		b.AddToken(tk)
	}
	root := cst.NewRoot(b.FinishRoot())
	var out []cst.Token
	for rt := range root.Tokens() {
		out = append(out, rt)
	}
	return out
}

func TestStripLineAndBlockComments(t *testing.T) {
	lineCases := []struct {
		raw   string
		hasNL bool
		want  string
	}{
		{"// foo", true, " foo\n"},
		{"//foo", true, "foo\n"},
		{"//", true, "\n"},
		{"// foo", false, " foo"},
		{"# bar", true, " bar\n"},
		{"# bar", false, " bar"},
		{"plain", false, "plain"},
	}
	for _, tc := range lineCases {
		got := cst.StripLineComment(tc.raw, tc.hasNL)
		if got != tc.want {
			t.Fatalf("StripLineComment(%q, %v) = %q, want %q", tc.raw, tc.hasNL, got, tc.want)
		}
	}

	blockCases := []struct {
		raw  string
		want string
	}{
		{"/**/", ""},
		{"/* foo */", " foo "},
		{"/* a\n * b\n */", " a\n b\n"},
		{"/* a\n * b */", " a\n b "},
		{"/* a\n   ** b\n\t*c\n */", " a\n* b\nc\n"},
		{"/* a\n\r\t * b\n\t */", " a\n b\n"},
		{"/* unterminated\n * line2", " unterminated\n line2"},
	}
	for _, tc := range blockCases {
		got := cst.StripBlockComment(tc.raw)
		if got != tc.want {
			t.Fatalf("StripBlockComment(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestHarvestBetweenEdgeCases(t *testing.T) {
	t.Run("same line single block comment detaches", func(t *testing.T) {
		// int32 a = 1; /* c */ int32 b = 2;
		toks := lexRedTokens(t, "int32 a = 1; /* c */ int32 b = 2;")
		// toks[4] is ';', toks[5] is 'int32'
		trail, det, lead := cst.HarvestBetween(toks[4], toks[5])
		if trail != "" || lead != "" || !slices.Equal(det, []string{" c "}) {
			t.Fatalf("got trail=%q det=%q lead=%q", trail, det, lead)
		}
	})

	t.Run("same line multiline block comment ending on next token line detaches", func(t *testing.T) {
		toks := lexRedTokens(t, "int32 a = 1; /* multi\n * line */ int32 b = 2;")
		trail, det, lead := cst.HarvestBetween(toks[4], toks[5])
		if trail != "" || lead != "" || !slices.Equal(det, []string{" multi\n line "}) {
			t.Fatalf("got trail=%q det=%q lead=%q", trail, det, lead)
		}
	})

	t.Run("same line TWO block comments split into trailing and leading", func(t *testing.T) {
		toks := lexRedTokens(t, "int32 a = 1; /* c1 */ /* c2 */ int32 b = 2;")
		trail, det, lead := cst.HarvestBetween(toks[4], toks[5])
		if trail != " c1 " || len(det) != 0 || lead != " c2 " {
			t.Fatalf("got trail=%q det=%q lead=%q", trail, det, lead)
		}
	})

	t.Run("same line THREE block comments keep trailing/leading and middle detached", func(t *testing.T) {
		toks := lexRedTokens(t, "int32 a = 1; /* c1 */ /* c2 */ /* c3 */ int32 b = 2;")
		trail, det, lead := cst.HarvestBetween(toks[4], toks[5])
		if trail != " c1 " || !slices.Equal(det, []string{" c2 "}) || lead != " c3 " {
			t.Fatalf("got trail=%q det=%q lead=%q", trail, det, lead)
		}
	})

	t.Run("empty block comment still counts as 1 comment", func(t *testing.T) {
		toks := lexRedTokens(t, "int32 a = 1; /**/ /* c2 */ int32 b = 2;")
		trail, det, lead := cst.HarvestBetween(toks[4], toks[5])
		if trail != "" || len(det) != 0 || lead != " c2 " {
			t.Fatalf("got trail=%q det=%q lead=%q", trail, det, lead)
		}
	})

	t.Run("next-line comment followed by blank line attaches to prev_trailing", func(t *testing.T) {
		src := "int32 a = 1;\n// next line trailing\n\n// leading b\nint32 b = 2;\n"
		toks := lexRedTokens(t, src)
		trail, det, lead := cst.HarvestBetween(toks[4], toks[5])
		if trail != " next line trailing\n" || len(det) != 0 || lead != " leading b\n" {
			t.Fatalf("got trail=%q det=%q lead=%q", trail, det, lead)
		}
	})

	t.Run("scope closer flushes comment before rbrace instead of nextLeading", func(t *testing.T) {
		src := "message M {\n  // inside empty block\n}\n"
		toks := lexRedTokens(t, src)
		// toks[2] is '{', toks[3] is '}'
		trail, det, lead := cst.HarvestBetween(toks[2], toks[3])
		if trail != " inside empty block\n" || len(det) != 0 || lead != "" {
			t.Fatalf("got trail=%q det=%q lead=%q", trail, det, lead)
		}
	})

	t.Run("line comment at EOF without trailing newline", func(t *testing.T) {
		toks := lexRedTokens(t, "syntax = \"proto3\"; // eof no nl")
		// toks[3] is ';', toks[4] is KindEOF
		trail, det, lead := cst.HarvestBetween(toks[3], toks[4])
		if trail != " eof no nl" || len(det) != 0 || lead != "" {
			t.Fatalf("got trail=%q det=%q lead=%q", trail, det, lead)
		}
	})
}

func TestCommentTrackerLifecycle(t *testing.T) {
	src := "\xef\xbb\xbf" + // UTF-8 BOM
		"// file detached 1\n\n" +
		"// syntax leading\n" +
		"syntax = \"proto3\"; // syntax trailing\n\n" +
		"// detached before semi\n\n" +
		"// dropped semi leading\n" +
		"; // dropped semi trailing\n\n" +
		"// detached after semi\n\n" +
		"// msg leading\n" +
		"message Foo { // msg trailing\n" +
		"  // field leading\n" +
		"  int32 x = 1; // field trailing\n\n" +
		"  // orphaned before close brace\n" +
		"} // dropped close brace trailing\n\n" +
		"// detached after msg\n\n" +
		"// msg2 leading\n" +
		"message Bar {}\n"

	toks := lexRedTokens(t, src)
	findSemiOrBrace := func(from int, text string) int {
		t.Helper()
		for i := from; i < len(toks); i++ {
			if toks[i].Text() == text {
				return i
			}
		}
		t.Fatalf("token %q not found from %d", text, from)
		return -1
	}

	ct := cst.NewCommentTracker(toks[0])

	// 1. syntax = "proto3";
	synSemi := findSemiOrBrace(0, ";")
	synCom := ct.OnDeclarationEnd(toks[synSemi], toks[synSemi+1])
	if synCom.IsEmpty() {
		t.Fatal("expected non-empty syntax comments")
	}
	if !slices.Equal(synCom.LeadingDetached, []string{" file detached 1\n"}) ||
		synCom.Leading != " syntax leading\n" ||
		synCom.Trailing != " syntax trailing\n" {
		t.Fatalf("synCom = %+v", synCom)
	}

	// 2. bare ';' empty statement preserves prior detached & appends new detached,
	// while dropping semi's own leading & trailing comments!
	emptySemi := findSemiOrBrace(synSemi+1, ";")
	ct.OnEmptySemicolon(toks[emptySemi], toks[emptySemi+1])

	// 3. message Foo {
	fooLBrace := findSemiOrBrace(emptySemi+1, "{")
	fooCom := ct.OnDeclarationEnd(toks[fooLBrace], toks[fooLBrace+1])
	wantFooDet := []string{" detached before semi\n", " detached after semi\n"}
	if !slices.Equal(fooCom.LeadingDetached, wantFooDet) ||
		fooCom.Leading != " msg leading\n" ||
		fooCom.Trailing != " msg trailing\n" {
		t.Fatalf("fooCom = %+v", fooCom)
	}

	// 4. int32 x = 1;
	fieldSemi := findSemiOrBrace(fooLBrace+1, ";")
	fieldCom := ct.OnDeclarationEnd(toks[fieldSemi], toks[fieldSemi+1])
	if len(fieldCom.LeadingDetached) != 0 ||
		fieldCom.Leading != " field leading\n" ||
		fieldCom.Trailing != " field trailing\n" {
		t.Fatalf("fieldCom = %+v", fieldCom)
	}

	// 5. '}' of message Foo drops orphaned interior comments and '}' trailing comment.
	fooRBrace := findSemiOrBrace(fieldSemi+1, "}")
	ct.OnCloseBrace(toks[fooRBrace], toks[fooRBrace+1])

	// 6. message Bar {}
	barLBrace := findSemiOrBrace(fooRBrace+1, "{")
	barCom := ct.OnDeclarationEnd(toks[barLBrace], toks[barLBrace+1])
	if !slices.Equal(barCom.LeadingDetached, []string{" detached after msg\n"}) ||
		barCom.Leading != " msg2 leading\n" ||
		barCom.Trailing != "" {
		t.Fatalf("barCom = %+v", barCom)
	}
	if !(cst.AttachedComments{}).IsEmpty() {
		t.Fatal("zero AttachedComments should report IsEmpty() == true")
	}
}
