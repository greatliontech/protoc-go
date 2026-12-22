package format_test

import (
	"bytes"
	"slices"
	"testing"

	"github.com/greatliontech/protoc-go/format"
	"github.com/greatliontech/protoc-go/internal/protogen"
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

	// Deterministic inline-comment, dual-trailing, negative-aggregate, and
	// concatenated-string reserved-name transitions complementing FileASTGen.
	edgeInputs := []string{
		"// preamble-banner\n\nedition = \"2024\"; /* dt1 */ // dt2\n\n" +
			"package /* mb1 */ gen // pb:ignore PKG\n.v1; /* dt3 */ // dt4\n" +
			"// esc1 */ tail\nimport public \"a.proto\";\nimport option \"opt_dep.proto\";\n" +
			"option ( /* mb2 */ gen.opt_0) = - /* mb3 */ { k: 1, arr: [1, -2], [// mc1\ngen.ext]: 9, sub < x: \"a\" \"b\" > ; };\n" +
			"export /* mb4 */ message /* mb5 */ Item {\n  ; // lead-semi\n  int32 id = 1 [\n    (// mc2\n    gen.f) = -3,\n    deprecated = false\n  ];\n  reserved old_id, legacy_tag;\n} /* dt5 */ // dt6\nmessage Tail {}\n",
		"syntax = \"proto2\";\nmessage Legacy {\n  ; /* empty-decl */\n  optional MyType u = 1 [default = VAL /* d-note */, deprecated = true];\n  reserved \"old_\" \"id\", 'legacy_tag';\n}\n",
	}
	for i, rawStr := range edgeInputs {
		got, err := format.Format([]byte(rawStr))
		if err != nil {
			t.Fatalf("edge input %d Format error: %v\n%s", i, err, rawStr)
		}
		again, err := format.Format(got)
		if err != nil || !bytes.Equal(again, got) {
			t.Fatalf("edge input %d not idempotent: %v\n%s", i, err, firstDiff(again, got))
		}
		if a, b := extractComments([]byte(rawStr)), extractComments(got); !slices.Equal(a, b) {
			t.Fatalf("edge input %d comments not conserved:\n  in:  %q\n  out: %q", i, a, b)
		}
	}

	astCfg := protogen.DefaultASTConfig()
	astCfg.AllowEmptyPackage = true
	astCfg.AllowStandaloneImports = true
	astCfg.MaxImports = 3
	astCfg.AllowUninterpretedOptions = true
	astCfg.IncludeComments = true
	fileGen := protogen.FileASTGen(astCfg)

	triviaOpts := protogen.DefaultTriviaOptions()
	triviaOpts.AllowBOM = true

	rapid.Check(t, func(rt *rapid.T) {
		gf := fileGen.Draw(rt, "file")
		src := protogen.PerturbTrivia(rt, gf.Source, triviaOpts)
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
