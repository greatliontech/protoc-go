package format_test

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/format"
	"pgregory.net/rapid"
)

func TestCompactOptionsArraysAndMessageLiterals(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "single_vs_commented_compact_option",
			in: `syntax = "proto3";
message M {
  int32 a = 1 [(x) = 1];
  int32 b = 2 [ /* force-multiline */ (x) = 1 ];
  int32 trailing_c = 3 [
    (x) = 1 // trailing-on-single-opt
  ];
  int32 c = 4 [(x) = {}];
  int32 d = 5 [(x) = {k: 1}];
}
`,
			want: `syntax = "proto3";

message M {
  int32 a = 1 [(x) = 1];
  int32 b = 2 [
    /* force-multiline */
    (x) = 1
  ];
  int32 trailing_c = 3 [
    (x) = 1 // trailing-on-single-opt
  ];
  int32 c = 4 [(x) = {}];
  int32 d = 5 [(x) = {k: 1}];
}
`,
		},
		{
			name: "unresolved_user_type_symbol_defaults_preserve_tokens_and_indent",
			in: `syntax = "proto2";
message M {
  optional MyEnum a = 1 [default = - /* keep */];
  optional MyEnum a2 = 6 [
    default = - /* keep2 */
  ];
  optional MyEnum b = 2 [default = (];
  optional MyEnum b2 = 7 [
    default = (
    // pb:ignore SYM_DEF_PAREN
    , deprecated = true
  ];
  optional MyEnum b3 = 8 [
    default = [
    // pb:ignore SYM_DEF_BRACK
    , deprecated = true
  ];
  optional MyEnum b4 = 9 [
    default = <
    // pb:ignore SYM_DEF_ANGLE
    , deprecated = true
  ];
  optional MyEnum c = 3 [default = )];
  optional MyEnum d = 4 [default = >];
  optional int32 clean_indent = 5;
}
message After {}
`,
			want: `syntax = "proto2";

message M {
  optional MyEnum a = 1 [
    default = -
    /* keep */
  ];
  optional MyEnum a2 = 6 [
    default = - /* keep2 */
  ];
  optional MyEnum b = 2 [default = (];
  optional MyEnum b2 = 7 [
    default = (// pb:ignore SYM_DEF_PAREN
    ,
    deprecated = true
  ];
  optional MyEnum b3 = 8 [
    default = [// pb:ignore SYM_DEF_BRACK
    ,
    deprecated = true
  ];
  optional MyEnum b4 = 9 [
    default = <// pb:ignore SYM_DEF_ANGLE
    ,
    deprecated = true
  ];
  optional MyEnum c = 3 [default = )];
  optional MyEnum d = 4 [default = >];
  optional int32 clean_indent = 5;
}
message After {}
`,
		},
		{
			name: "array_blank_lines_and_trailing_comments_in_elements",
			in: `syntax = "proto3";
option (arr) = {
  nums: [
    -1,

    -2 // end-neg
  ],
  objs: [
    {a: 1},

    {b: 2} // end-obj
  ],
  single_compound: [ "p1" "p2" ],
  empty_arr: []
};
`,
			want: `syntax = "proto3";

option (arr) = {
  nums: [
    -1,

    -2 // end-neg
  ]
  objs: [
    {a: 1},

    {b: 2} // end-obj
  ]
  single_compound: [
    "p1"
    "p2"
  ]
  empty_arr: []
};
`,
		},
		{
			name: "angle_brackets_missing_colons_and_separator_comments",
			in: `syntax = "proto2";
option (m) = {
  sub <
    k: 1 /* before-semi */ ; // after-semi
    w: 2
  > ; // outer-semi
};
`,
			want: `syntax = "proto2";

option (m) = {
  sub: {
    k: 1 /* before-semi */
    // after-semi
    w: 2
  } // outer-semi
};
`,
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
				t.Fatalf("mismatch:\n%s", firstDiff(got, []byte(tc.want)))
			}
			again, err := format.Format(got)
			if err != nil || !bytes.Equal(again, got) {
				t.Fatalf("not idempotent: %v\n%s", err, firstDiff(again, got))
			}
			if a, b := extractComments([]byte(tc.in)), extractComments(got); !slices.Equal(a, b) {
				t.Fatalf("comments differ:\n  in:  %q\n  out: %q", a, b)
			}
		})
	}
}

func TestGeneratedProtoIdempotenceAndCommentConservation(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		src := drawSyntheticProtoFile(rt)
		got, err := format.Format([]byte(src))
		if err != nil {
			rt.Fatalf("Format failed on generated valid .proto: %v\nsrc:\n%s", err, src)
		}
		again, err := format.Format(got)
		if err != nil {
			rt.Fatalf("second Format failed: %v\ngot:\n%s", err, got)
		}
		if !bytes.Equal(again, got) {
			rt.Fatalf("Format not idempotent:\n%s\ninitial src:\n%s", firstDiff(again, got), src)
		}
		if a, b := extractComments([]byte(src)), extractComments(got); !slices.Equal(a, b) {
			rt.Fatalf("comments not conserved:\n  in:  %q\n  out: %q\nsrc:\n%s", a, b, src)
		}
	})
}

func drawSyntheticProtoFile(rt *rapid.T) string {
	var b strings.Builder
	commentIdx := 0
	nextLineOrBlockComment := func() string {
		commentIdx++
		switch rapid.IntRange(0, 2).Draw(rt, "comment_kind") {
		case 0:
			return fmt.Sprintf("// c%d\n", commentIdx)
		case 1:
			return fmt.Sprintf("/* b%d */ ", commentIdx)
		default:
			return fmt.Sprintf("// esc%d */ tail\n", commentIdx)
		}
	}
	nextInlineTransition := func() string {
		if !rapid.Bool().Draw(rt, "mid_comment") {
			return " "
		}
		commentIdx++
		switch rapid.IntRange(0, 5).Draw(rt, "mid_kind") {
		case 0:
			return fmt.Sprintf("// mc%d\n", commentIdx)
		case 1:
			return fmt.Sprintf(" // mc%d\n", commentIdx)
		case 2:
			return fmt.Sprintf("/* mb%d */\n", commentIdx)
		case 3:
			return fmt.Sprintf(" /* mb%d */ ", commentIdx)
		case 4:
			return fmt.Sprintf("// pb:ignore D%d\n", commentIdx)
		default:
			return fmt.Sprintf(" // pb:ignore D%d\n", commentIdx)
		}
	}
	maybeDualTrailing := func() string {
		if !rapid.Bool().Draw(rt, "dual_trailing") {
			return "\n"
		}
		commentIdx += 2
		sep := "\n"
		if rapid.Bool().Draw(rt, "dual_blank_after") {
			sep = "\n\n"
		}
		return fmt.Sprintf(" /* dt%d */ // dt%d%s", commentIdx-1, commentIdx, sep)
	}

	if rapid.Bool().Draw(rt, "has_preamble") {
		b.WriteString("// preamble-banner\n\n")
	}

	edition := rapid.SampledFrom([]string{"proto2", "proto3", "2023", "2024", "2026"}).Draw(rt, "mode")
	isEditions := edition == "2023" || edition == "2024" || edition == "2026"
	is2024Plus := edition == "2024" || edition == "2026"

	if isEditions {
		b.WriteString(fmt.Sprintf("edition = %q;%s", edition, maybeDualTrailing()))
	} else {
		b.WriteString(fmt.Sprintf("syntax = %q;%s", edition, maybeDualTrailing()))
	}
	if rapid.Bool().Draw(rt, "has_pkg") {
		b.WriteString("package" + nextInlineTransition() + "gen" + nextInlineTransition() + ".v1;" + maybeDualTrailing())
	}

	impCount := rapid.IntRange(0, 3).Draw(rt, "imp_count")
	for i := range impCount {
		if rapid.Bool().Draw(rt, "imp_comment") {
			b.WriteString(nextLineOrBlockComment())
		}
		p := rapid.SampledFrom([]string{"a.proto", "b.proto", "c.proto"}).Draw(rt, fmt.Sprintf("imp_%d", i))
		mod := rapid.SampledFrom([]string{"", "public "}).Draw(rt, fmt.Sprintf("imp_mod_%d", i))
		b.WriteString(fmt.Sprintf("import %s%q;%s", mod, p, maybeDualTrailing()))
	}
	if is2024Plus && rapid.Bool().Draw(rt, "has_opt_imp") {
		b.WriteString("import option \"opt_dep.proto\";" + maybeDualTrailing())
	}

	optCount := rapid.IntRange(0, 2).Draw(rt, "file_opts")
	for i := range optCount {
		if rapid.Bool().Draw(rt, fmt.Sprintf("opt_c_%d", i)) {
			b.WriteString(nextLineOrBlockComment())
		}
		minusPrefix := ""
		if rapid.Bool().Draw(rt, fmt.Sprintf("opt_minus_%d", i)) {
			minusPrefix = "-" + nextInlineTransition()
		}
		openBrack := "[" + nextInlineTransition()
		b.WriteString(fmt.Sprintf(
			"option ("+nextInlineTransition()+"gen.opt_%d) = %s{ k: %d, arr: [1, -2], %sgen.ext]: 9, sub < x: \"a\" \"b\" > ; };%s",
			i, minusPrefix, i+1, openBrack, maybeDualTrailing(),
		))
	}

	vis := ""
	if is2024Plus {
		visChoice := rapid.SampledFrom([]string{"", "export", "local"}).Draw(rt, "msg_vis")
		if visChoice != "" {
			vis = visChoice + nextInlineTransition()
		}
	}
	b.WriteString(fmt.Sprintf("%smessage%sItem {\n", vis, nextInlineTransition()))
	if rapid.Bool().Draw(rt, "leading_empty_semi") {
		b.WriteString("  ; " + nextLineOrBlockComment())
	}
	lbl := ""
	if edition == "proto2" {
		lbl = rapid.SampledFrom([]string{"optional ", "required ", "repeated "}).Draw(rt, "f_lbl")
	} else if rapid.Bool().Draw(rt, "rep_lbl") {
		lbl = "repeated "
	}
	b.WriteString(fmt.Sprintf("  %sint32 id = 1 [\n    ("+nextInlineTransition()+"gen.f) = %d,\n    deprecated = false\n  ];\n", lbl, rapid.IntRange(-10, 10).Draw(rt, "f_opt")))
	if edition == "proto2" && rapid.Bool().Draw(rt, "sym_default") {
		symDef := rapid.SampledFrom([]string{"-", "(", ")", "[", "<", ">", "VAL"}).Draw(rt, "sym_def_tok")
		if rapid.Bool().Draw(rt, "sym_default_multi") {
			b.WriteString(fmt.Sprintf("  optional MyType u = 2 [default = %s%s, deprecated = true];\n", symDef, nextInlineTransition()))
		} else {
			b.WriteString(fmt.Sprintf("  optional MyType u = 2 [default = %s];\n", symDef))
		}
	}
	if isEditions {
		b.WriteString("  reserved old_id, legacy_tag;\n")
	} else {
		b.WriteString("  reserved \"old_\" \"id\", 'legacy_tag';\n")
	}
	b.WriteString("}" + maybeDualTrailing())
	b.WriteString("message Tail {}\n")
	return b.String()
}
