package format_test

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/format"
	"pgregory.net/rapid"
)

func loadGoldenPairs(t *testing.T) map[string][2][]byte {
	t.Helper()
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatalf("ReadDir(testdata): %v", err)
	}
	out := make(map[string][2][]byte)
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".proto") {
			continue
		}
		protoPath := filepath.ToSlash(filepath.Join("testdata", ent.Name()))
		goldenPath := strings.TrimSuffix(protoPath, ".proto") + ".golden"
		in, err := os.ReadFile(protoPath)
		if err != nil {
			t.Fatalf("reading %s: %v", protoPath, err)
		}
		want, err := os.ReadFile(goldenPath)
		if err != nil {
			t.Fatalf("reading %s: %v", goldenPath, err)
		}
		// Canonical formatter output always uses LF endings, even on Windows
		// checkouts with core.autocrlf enabled.
		want = bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n"))
		out[protoPath] = [2][]byte{in, want}
	}
	if len(out) < 5 {
		t.Fatalf("expected >= 5 golden pairs, got %d", len(out))
	}
	return out
}

func TestEncodingBOMEmptyAndComments(t *testing.T) {
	t.Parallel()

	if format.DefaultOptions() != (format.Options{}) {
		t.Fatalf("DefaultOptions() must equal zero Options")
	}

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "empty",
			in:   "",
			want: "",
		},
		{
			name: "bom_whitespace_and_bare_semicolons_only",
			in:   "\xEF\xBB\xBF  \r\n ; \t ; \r\n",
			want: "",
		},
		{
			name: "bom_and_only_comment_with_leading_blank_lines",
			in:   "\xEF\xBB\xBF\r\n\r\n// lone comment\r\n\r\n",
			want: "// lone comment\n",
		},
		{
			name: "bare_semicolons_relocate_with_blank_line_gap",
			in:   "// first\n\n;\nmessage A {\n  ; // inner\n}\n; // eof-relocated\n",
			want: "// first\n\nmessage A {\n  // inner\n}\n// eof-relocated\n",
		},
		{
			name: "empty_line_comment_inline_and_own_line",
			in:   "syntax = \"proto3\";\n//\nmessage A //\n{}\n",
			want: "syntax = \"proto3\";\n\n//\nmessage A /* */ {}\n",
		},
		{
			name: "inline_line_comment_containing_block_open_breaks_line",
			in:   "syntax = \"proto3\";\nmessage A ///* nested open\n{}\n",
			want: "syntax = \"proto3\";\n\nmessage A ///* nested open\n{}\n",
		},
		{
			name: "inline_directive_line_comments_preserved",
			in: "edition = \"2024\";\n" +
				"export // pb:ignore MESSAGE_PASCAL_CASE\nmessage bad_msg {\n" +
				"  string bad_Field = 1 // pb:ignore FIELD_LOWER_SNAKE_CASE\n" +
				"    [deprecated = true];\n" +
				"  int32 other = 2 // buf:lint:ignore FIELD_LOWER_SNAKE_CASE\n" +
				"    [deprecated = true];\n" +
				"  int32 plain = 3 // note: keep inline\n" +
				"    [deprecated = true];\n" +
				"  int32 url = 4 // https://example.com\n" +
				"    [deprecated = true];\n" +
				"  int32 ratio = 5 // 1:2\n" +
				"    [deprecated = true];\n" +
				"}\n",
			want: "edition = \"2024\";\n\n" +
				"export // pb:ignore MESSAGE_PASCAL_CASE\n" +
				"message bad_msg {\n" +
				"  string bad_Field = 1 // pb:ignore FIELD_LOWER_SNAKE_CASE\n" +
				"  [deprecated = true];\n" +
				"  int32 other = 2 // buf:lint:ignore FIELD_LOWER_SNAKE_CASE\n" +
				"  [deprecated = true];\n" +
				"  int32 plain = 3 /* note: keep inline */ [deprecated = true];\n" +
				"  int32 url = 4 /* https://example.com */ [deprecated = true];\n" +
				"  int32 ratio = 5 /* 1:2 */ [deprecated = true];\n" +
				"}\n",
		},
		{
			name: "inline_directive_line_comments_inside_options_and_chained",
			in: "syntax = \"proto3\";\n" +
				"option foo = // pb:ignore OPT_RULE\n" +
				"  \"a\"\n" +
				"  \"b\";\n" +
				"message M {\n" +
				"  string opt_key = 1 [deprecated // pb:ignore OPT_KEY\n" +
				"    = true];\n" +
				"  string opt_val = 2 [deprecated = // pb:ignore OPT_VAL\n" +
				"    true];\n" +
				"  string opt_comma = 3 [deprecated = true // pb:ignore OPT_COMMA\n" +
				"    , json_name = \"x\"];\n" +
				"  string opt_ext = 4 [( // pb:ignore OPT_EXT\n" +
				"    acme.opt) = true];\n" +
				"  string y = 5 // pb:ignore A\n" +
				"    // pb:ignore B\n" +
				"    [deprecated = true];\n" +
				"  string mixed1 = 6 // pb:ignore A\n" +
				"    // regular note\n" +
				"    [deprecated = true];\n" +
				"  string mixed2 = 7 // regular note\n" +
				"    // pb:ignore B\n" +
				"    [deprecated = true];\n" +
				"  string z = 8 // pb:ignore:\n" +
				"    [deprecated = true];\n" +
				"}\n",
			want: "syntax = \"proto3\";\n\n" +
				"option foo = // pb:ignore OPT_RULE\n" +
				"  \"a\"\n" +
				"  \"b\";\n\n" +
				"message M {\n" +
				"  string opt_key = 1 [\n" +
				"    deprecated // pb:ignore OPT_KEY\n" +
				"    = true\n" +
				"  ];\n" +
				"  string opt_val = 2 [\n" +
				"    deprecated = // pb:ignore OPT_VAL\n" +
				"    true\n" +
				"  ];\n" +
				"  string opt_comma = 3 [\n" +
				"    deprecated = true // pb:ignore OPT_COMMA\n" +
				"    ,\n" +
				"    json_name = \"x\"\n" +
				"  ];\n" +
				"  string opt_ext = 4 [\n" +
				"    (// pb:ignore OPT_EXT\n" +
				"      acme.opt) = true\n" +
				"  ];\n" +
				"  string y = 5 // pb:ignore A\n" +
				"  // pb:ignore B\n" +
				"  [deprecated = true];\n" +
				"  string mixed1 = 6 // pb:ignore A\n" +
				"  /* regular note */ [deprecated = true];\n" +
				"  string mixed2 = 7 /* regular note */ // pb:ignore B\n" +
				"  [deprecated = true];\n" +
				"  string z = 8 // pb:ignore:\n" +
				"  [deprecated = true];\n" +
				"}\n",
		},
		{
			name: "inline_directive_line_comments_edge_boundaries",
			in: "edition = \"2024\";\n" +
				"export// pb:ignore MESSAGE_PASCAL_CASE\nmessage M {\n" +
				"  string a = 1 /* pre */ // pb:ignore FOO\n" +
				"    [deprecated = true];\n" +
				"  string b = 2 // :leading-colon\n" +
				"    [deprecated = true];\n" +
				"  string c = 3 // pb:\n" +
				"    [deprecated = true];\n" +
				"  string d = 4 // a:b/c\n" +
				"    [deprecated = true];\n" +
				"  string e = 5 // a-1_2:b_3-4:c\n" +
				"    [deprecated = true];\n" +
				"  string f = 6 // a$b:c\n" +
				"    [deprecated = true];\n" +
				"  string g = 7 // a:_b\n" +
				"    [deprecated = true];\n" +
				"  string h = 8 // a:1\n" +
				"    [deprecated = true];\n" +
				"  string i = 9 //pb:ignore NOSPACE\n" +
				"    [deprecated = true];\n" +
				"  string j = 10 //\tpb:ignore\tTAB\r\n" +
				"    [deprecated = true];\n" +
				"  string k = 11 // a:b::c\n" +
				"    [deprecated = true];\n" +
				"  string l = 12 // a:b::\n" +
				"    [deprecated = true];\n" +
				"  string m = 13 // a:b:-c\n" +
				"    [deprecated = true];\n" +
				"  string n = 14 // std::string\n" +
				"    [deprecated = true];\n" +
				"  string o = 15 // a:-b\n" +
				"    [deprecated = true];\n" +
				"  string p = 16 // α:b\n" +
				"    [deprecated = true];\n" +
				"  string q = 17 // a:β\n" +
				"    [deprecated = true];\n" +
				"  string r = 18 // AZ-09:az-09\n" +
				"    [deprecated = true];\n" +
				"  string s = 19 // Z:0\n" +
				"    [deprecated = true];\n" +
				"  string t = 20 // a:9\n" +
				"    [deprecated = true];\n" +
				"  string u = 21 // _a:b\n" +
				"    [deprecated = true];\n" +
				"  string v = 22 // -a:b\n" +
				"    [deprecated = true];\n" +
				"  string w = 23 // pb:ignore\u00A0NBSP\n" +
				"    [deprecated = true];\n" +
				"}\n" +
				"export\n" +
				"// pb:ignore LEAD_IN\n" +
				"// regular lead-in\n" +
				"message LeadIn {}\n",
			want: "edition = \"2024\";\n\n" +
				"export// pb:ignore MESSAGE_PASCAL_CASE\n" +
				"message M {\n" +
				"  string a = 1 /* pre */ // pb:ignore FOO\n" +
				"  [deprecated = true];\n" +
				"  string b = 2 /* :leading-colon */ [deprecated = true];\n" +
				"  string c = 3 /* pb: */ [deprecated = true];\n" +
				"  string d = 4 /* a:b/c */ [deprecated = true];\n" +
				"  string e = 5 // a-1_2:b_3-4:c\n" +
				"  [deprecated = true];\n" +
				"  string f = 6 /* a$b:c */ [deprecated = true];\n" +
				"  string g = 7 // a:_b\n" +
				"  [deprecated = true];\n" +
				"  string h = 8 // a:1\n" +
				"  [deprecated = true];\n" +
				"  string i = 9 //pb:ignore NOSPACE\n" +
				"  [deprecated = true];\n" +
				"  string j = 10 //\tpb:ignore\tTAB\n" +
				"  [deprecated = true];\n" +
				"  string k = 11 /* a:b::c */ [deprecated = true];\n" +
				"  string l = 12 /* a:b:: */ [deprecated = true];\n" +
				"  string m = 13 /* a:b:-c */ [deprecated = true];\n" +
				"  string n = 14 /* std::string */ [deprecated = true];\n" +
				"  string o = 15 /* a:-b */ [deprecated = true];\n" +
				"  string p = 16 /* α:b */ [deprecated = true];\n" +
				"  string q = 17 /* a:β */ [deprecated = true];\n" +
				"  string r = 18 // AZ-09:az-09\n" +
				"  [deprecated = true];\n" +
				"  string s = 19 // Z:0\n" +
				"  [deprecated = true];\n" +
				"  string t = 20 // a:9\n" +
				"  [deprecated = true];\n" +
				"  string u = 21 /* _a:b */ [deprecated = true];\n" +
				"  string v = 22 /* -a:b */ [deprecated = true];\n" +
				"  string w = 23 // pb:ignore\u00A0NBSP\n" +
				"  [deprecated = true];\n" +
				"}\n" +
				"export // pb:ignore LEAD_IN\n" +
				"/* regular lead-in */ message LeadIn {}\n",
		},
		{
			name: "lone_cr_inside_comment_normalized",
			in:   "syntax = \"proto3\";\n// foo\rbar\r\nmessage A {}\n",
			want: "syntax = \"proto3\";\n\n// foo bar\nmessage A {}\n",
		},
		{
			name: "tabs_inside_multiline_block_comment_unindented",
			in:   "syntax = \"proto3\";\n/*\n\t\talpha\n\t\t  beta\n*/\nmessage A {}\n",
			want: "syntax = \"proto3\";\n\n/*\n   alpha\n     beta\n*/\nmessage A {}\n",
		},
		{
			name: "inline_comment_between_dot_segments_idempotent",
			in:   "syntax = \"proto3\";\npackage foo\n/* mid */\n.bar;\n",
			want: "syntax = \"proto3\";\n\npackage foo /* mid */.bar;\n",
		},
		{
			name: "inline_comment_inside_parenthesized_option_idempotent",
			in:   "syntax = \"proto3\";\noption (\n  /* ext */\n  foo.bar\n) = 1;\n",
			want: "syntax = \"proto3\";\n\noption (/* ext */foo.bar) = 1;\n",
		},
		{
			name: "unspaced_trailing_comments_converted_to_midline_block",
			in: "edition = \"2024\";\n" +
				"package// p\nfoo;\n" +
				"option (x) = -/* m */\n{a: 1};\n" +
				"export// vis\nmessage M {}\n" +
				"message// msg\nN {}\n" +
				"service S {\n  rpc Call(M)// ret\n  returns (N);\n}\n",
			want: "edition = \"2024\";\n\n" +
				"package/* p */ foo;\n\n" +
				"option (x) = /* m */ {a: 1};\n\n" +
				"export/* vis */ message M {}\n" +
				"message/* msg */ N {}\n" +
				"service S {\n  rpc Call(M)/* ret */ returns (N);\n}\n",
		},
		{
			name: "trailing_comment_after_line_opening_bracket_or_paren",
			in: "syntax = \"proto3\";\n" +
				"option (x) = {\n  [ /* ext */\n    acme.ext\n  ]: 1\n};\n" +
				"message M {\n  int32 a = 1 [\n    ( /* opt */\n      acme.x\n    ) = 1,\n    deprecated = true\n  ];\n}\n",
			want: "syntax = \"proto3\";\n\n" +
				"option (x) = {\n  [/* ext */acme.ext]: 1\n};\n\n" +
				"message M {\n  int32 a = 1 [\n    (/* opt */acme.x) = 1,\n    deprecated = true\n  ];\n}\n",
		},
		{
			name: "dual_trailing_comments_across_header_and_body_boundaries",
			in: "syntax = \"proto3\"; /* s1 */ // s2\n" +
				"package foo; /* p1 */ // p2\n\n" +
				"import \"a.proto\"; /* i1 */ // i2\n\n" +
				"option java_package = \"com.foo\";\n" +
				"message A {} /* m1 */ // m2\n\n" +
				"message B {}\n",
			want: "syntax = \"proto3\"; /* s1 */\n\n" +
				"// s2\n" +
				"package foo; /* p1 */\n\n" +
				"// p2\n" +
				"import \"a.proto\"; /* i1 */\n\n" +
				"// i2\n\n" +
				"option java_package = \"com.foo\";\n\n" +
				"message A {} /* m1 */\n\n" +
				"// m2\n\n" +
				"message B {}\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := format.Format([]byte(tc.in))
			if err != nil {
				t.Fatalf("Format error: %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("Format mismatch:\n%s", firstDiff(got, []byte(tc.want)))
			}
			again, err := format.Format(got)
			if err != nil {
				t.Fatalf("second Format error: %v", err)
			}
			if !bytes.Equal(again, got) {
				t.Fatalf("not idempotent:\n%s", firstDiff(again, got))
			}
			if a, b := extractComments([]byte(tc.in)), extractComments(got); !slices.Equal(a, b) {
				t.Fatalf("comments not conserved:\n  in:  %q\n  out: %q", a, b)
			}
		})
	}
}

func TestIdempotenceAndWhitespacePerturbationProperty(t *testing.T) {
	t.Parallel()

	pairs := loadGoldenPairs(t)
	names := make([]string, 0, len(pairs))
	for name := range pairs {
		names = append(names, name)
	}
	sort.Strings(names)

	rapid.Check(t, func(rt *rapid.T) {
		name := rapid.SampledFrom(names).Draw(rt, "pair")
		in, want := pairs[name][0], pairs[name][1]

		perturbed := perturbWhitespace(rt, string(in))
		if rapid.Bool().Draw(rt, "prepend_bom") && !strings.HasPrefix(perturbed, "\xEF\xBB\xBF") {
			perturbed = "\xEF\xBB\xBF" + perturbed
		}

		got, err := format.FormatWithOptions([]byte(perturbed), format.Options{File: name})
		if err != nil {
			rt.Fatalf("%s perturbed failed to format: %v\ninput:\n%s", name, err, perturbed)
		}
		if !bytes.Equal(got, want) {
			rt.Fatalf("%s perturbed formatted differently from golden:\n%s", name, firstDiff(got, want))
		}
		again, err := format.FormatWithOptions(got, format.Options{File: name})
		if err != nil || !bytes.Equal(again, got) {
			rt.Fatalf("%s not idempotent: %v\n%s", name, err, firstDiff(again, got))
		}
		if a, b := extractComments(in), extractComments(got); !slices.Equal(a, b) {
			rt.Fatalf("%s comments differ:\n  in:  %q\n  out: %q", name, a, b)
		}
		if bytes.ContainsRune(got, '\r') || bytes.HasPrefix(got, []byte("\xEF\xBB\xBF")) {
			rt.Fatalf("%s output retained CR or UTF-8 BOM", name)
		}
		if bytes.Contains(got, []byte("\n\n\n")) {
			rt.Fatalf("%s output contains > 1 consecutive blank line:\n%s", name, got)
		}
	})
}

func perturbWhitespace(rt *rapid.T, s string) string {
	s = strings.TrimPrefix(s, "\xEF\xBB\xBF")
	type seg struct {
		kind byte
		text string
	}
	var segs []seg
	scanProtoSurface(s, func(kind byte, text string) {
		segs = append(segs, seg{kind: kind, text: text})
	})

	var b strings.Builder
	horiz := rapid.SampledFrom([]string{"", " ", "  ", "\t", " \t "})
	nlChoice := rapid.SampledFrom([]string{"\n", "\r\n"})

	for idx, cur := range segs {
		if cur.kind != 'w' {
			b.WriteString(cur.text)
			continue
		}
		nls := strings.Count(cur.text, "\n")
		if nls > 1 {
			nls = rapid.IntRange(2, 4).Draw(rt, "blank_lines")
		}
		if nls == 0 {
			// Allow shrinking horizontal whitespace to "" after /* ... */ block
			// comments when followed by a non-'/' token (before inline comments,
			// c.ws != "" vs "" is preserved intentionally).
			prevText, nextText := "", ""
			if idx > 0 {
				prevText = segs[idx-1].text
			}
			if idx+1 < len(segs) {
				nextText = segs[idx+1].text
			}
			if strings.HasSuffix(prevText, "*/") && nextText != "" && !strings.HasPrefix(nextText, "/") {
				b.WriteString(horiz.Draw(rt, "horiz_after_block_comment"))
			} else {
				b.WriteString(rapid.SampledFrom([]string{" ", "  ", "\t", " \t "}).Draw(rt, "horiz"))
			}
			continue
		}
		for range nls {
			b.WriteString(horiz.Draw(rt, "ws_before_nl"))
			b.WriteString(nlChoice.Draw(rt, "nl"))
		}
		b.WriteString(horiz.Draw(rt, "ws_after_nl"))
	}
	return b.String()
}

func extractComments(src []byte) []string {
	var out []string
	s := strings.TrimPrefix(string(src), "\xEF\xBB\xBF")
	scanProtoSurface(s, func(kind byte, text string) {
		if kind != 'c' {
			return
		}
		text = strings.ReplaceAll(text, "\r\n", "\n")
		text = strings.TrimRight(text, "\r")
		text = strings.ReplaceAll(text, "\r", " ")
		if after, ok := strings.CutPrefix(text, "//"); ok {
			text = after
		} else {
			text = strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/")
		}
		lines := strings.Split(text, "\n")
		for k := range lines {
			lines[k] = strings.TrimSpace(lines[k])
		}
		out = append(out, strings.TrimSpace(strings.Join(lines, " ")))
	})
	sort.Strings(out)
	return out
}

func scanProtoSurface(s string, visit func(kind byte, text string)) {
	for k := 0; k < len(s); {
		c := s[k]
		switch {
		case c == '"' || c == '\'':
			q, from := c, k
			for k++; k < len(s); k++ {
				if s[k] == '\\' && k+1 < len(s) {
					k++
				} else if s[k] == q || s[k] == '\n' {
					break
				}
			}
			k++
			visit('s', s[from:min(k, len(s))])
		case c == '/' && k+1 < len(s) && s[k+1] == '/':
			from := k
			for k < len(s) && s[k] != '\n' {
				k++
			}
			visit('c', s[from:k])
		case c == '/' && k+1 < len(s) && s[k+1] == '*':
			end := strings.Index(s[k+2:], "*/")
			if end < 0 {
				visit('c', s[k:])
				return
			}
			visit('c', s[k:k+2+end+2])
			k += 2 + end + 2
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			from := k
			for k < len(s) && (s[k] == ' ' || s[k] == '\t' || s[k] == '\n' || s[k] == '\r') {
				k++
			}
			visit('w', s[from:k])
		default:
			from := k
			for k < len(s) && !strings.ContainsRune("\"'/ \t\n\r", rune(s[k])) {
				k++
			}
			if k == from {
				k++
			}
			visit('o', s[from:k])
		}
	}
}

func firstDiff(got, want []byte) string {
	gl, wl := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
	for k := 0; k < len(gl) || k < len(wl); k++ {
		var g, w string
		if k < len(gl) {
			g = gl[k]
		}
		if k < len(wl) {
			w = wl[k]
		}
		if g != w {
			from := max(k-2, 0)
			return "line " + strconv.Itoa(k+1) + ":\n  got:  " +
				strings.Join(gl[from:min(k+3, len(gl))], "\n        ") +
				"\n  want: " +
				strings.Join(wl[from:min(k+3, len(wl))], "\n        ")
		}
	}
	return "byte lengths differ"
}

func BenchmarkFormat(b *testing.B) {
	src := []byte(`// Header doc comment
edition =   "2024" ;
package   acme.commerce.v1 ;

import "google/protobuf/timestamp.proto";
import "google/protobuf/any.proto";

option go_package = "example.com/acme/commerce/v1;commercev1";

export enum Status {
  STATUS_UNSPECIFIED = 0; // default
  STATUS_ACTIVE      = 1; // active
}

// Order record with nested items and options.
export message Order {
  string   order_id = 1 [ features.field_presence = EXPLICIT ];
  Status   status   = 2;
  repeated string tags = 3;
  map<string, int64> counters = 4;
  google.protobuf.Timestamp updated_at = 5;
  google.protobuf.Any details = 6;
}

service OrderService {
  rpc Fetch(Order) returns (Order) { option idempotency_level = NO_SIDE_EFFECTS; }
}
`)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	for b.Loop() {
		out, err := format.Format(src)
		if err != nil {
			b.Fatal(err)
		}
		runtime.KeepAlive(out)
	}
}

func TestInlineBlockDelimCommentBeforeCompoundStringNoTrailingSpacesAndIdempotent(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		src  string
	}{
		{
			name: "top-level option compound string after line comment containing block opener",
			src: `syntax = "proto3";
option foo = // /* comment
  "a"
  "b";
`,
		},
		{
			name: "nested message option compound string after line comment containing block closer",
			src: `syntax = "proto3";
message M {
  option bar = // */ comment
    "alpha"
    "beta";
}
`,
		},
		{
			name: "field compact option and message literal compound strings after inline block-delim comment",
			src: `syntax = "proto2";
message M {
  optional string x = 1 [default = // /* keep
    "one"
    "two"];
  option (ext) = {
    s: // /* keep2
      "three"
      "four"
  };
}
`,
		},
		{
			name: "consecutive inline block-delim comments before scalar value",
			src: `syntax = "proto3";
message M {
  option foo = // /* first
    // */ second
    "single";
}
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out1, err := format.Format([]byte(tc.src))
			if err != nil {
				t.Fatalf("Format pass 1 failed: %v", err)
			}
			for i, line := range strings.Split(string(out1), "\n") {
				if strings.TrimRight(line, " \t") != line {
					t.Fatalf("line %d has trailing whitespace %q in:\n%s", i+1, line, string(out1))
				}
			}
			if strings.Contains(string(out1), "\n\n  \"") || strings.Contains(string(out1), "\n\n    \"") {
				t.Fatalf("unexpected blank line before compound string in:\n%s", string(out1))
			}
			out2, err := format.Format(out1)
			if err != nil {
				t.Fatalf("Format pass 2 failed: %v", err)
			}
			if !bytes.Equal(out1, out2) {
				t.Fatalf("not idempotent:\npass 1:\n%s\npass 2:\n%s", string(out1), string(out2))
			}
		})
	}
}
