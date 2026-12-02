package syntax_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/syntax"
	"pgregory.net/rapid"
)

func TestParseAggregateValidAndStandaloneTextFormat(t *testing.T) {
	src := []byte(`# leading textformat comment
scalar_int: -42
float_f: 1.5f
neg_inf: -Infinity
concat_str: "hello " 'world'
sub_no_colon {
  angle < a: 1; b: 2, >
  msg_list [{ x: 1 }, < x: 2 >]
  empty_msg_list []
}
scalar_list: [1, 2, 3]
[acme.ext.field]: "ext_val"
[sub-1.googleapis.com/a%20b/acme.v1.Payload] {
  nested_id: 99
}
`)
	tr := syntax.ParseAggregate(src, syntax.Options{File: "defaults.textproto"})
	if tr.HasErrors() {
		t.Fatalf("unexpected aggregate errors: %v", tr.Diagnostics())
	}
	if !bytes.Equal(tr.Green().Bytes(), src) {
		t.Fatal("ParseAggregate lossless roundtrip failed")
	}

	var count int
	for range tr.View().MessageFields() {
		count++
	}
	if count != 8 {
		t.Fatalf("top-level MessageFields = %d, want 8", count)
	}
}

func TestAggregateDiagnosticsAndOuterProtoIsolation(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want diag.Code
	}{
		{"scalar missing colon", `a 1`, syntax.CodeAggregateSyntax},
		{"scalar list missing colon", `nums [1, 2]`, syntax.CodeAggregateSyntax},
		{"trailing comma in list", `nums: [1, 2,]`, syntax.CodeAggregateSyntax},
		{"semicolon in list", `nums: [1; 2]`, syntax.CodeAggregateSyntax},
		{"mismatched angle brace", `sub: < a: 1 }`, syntax.CodeAggregateSyntax},
		{"bare semicolon in message", `a: 1;; b: 2`, syntax.CodeAggregateSyntax},
		{"invalid negative ident", `x: -foo`, syntax.CodeAggregateSyntax},
		{"rejected -inff", `x: -inff`, syntax.CodeAggregateSyntax},
		{"rejected -infinityf", `x: -infinityf`, syntax.CodeAggregateSyntax},
		{"rejected -nanf", `x: -nanf`, syntax.CodeAggregateSyntax},
		{"empty type url prefix", `[/acme.Msg] {}`, syntax.CodeAggregateInvalidTypeURL},
		{"leading slash type url", `[/domain/acme.Msg] {}`, syntax.CodeAggregateInvalidTypeURL},
		{"bad percent encode", `[type.googleapis.com/%2G/acme.Msg] {}`, syntax.CodeAggregateInvalidTypeURL},
		{"leading dot in ext bracket", `[.acme.ext]: 1`, syntax.CodeAggregateInvalidTypeURL},
		{"any url with scalar value", `[type.googleapis.com/acme.Msg]: 123`, syntax.CodeAggregateSyntax},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := syntax.ParseAggregate([]byte(tc.src), syntax.DefaultOptions())
			if !hasCode(tr.Diagnostics(), tc.want) {
				t.Fatalf("expected %v on %q, got %v", tc.want, tc.src, tr.Diagnostics())
			}
			if !bytes.Equal(tr.Green().Bytes(), []byte(tc.src)) {
				t.Fatalf("lossless roundtrip failed on %q", tc.src)
			}
		})
	}

	// Unclosed `<` inside an embedded .proto `{ ... }` option MUST NOT eat the
	// option's closing `}` or corrupt `message After {}`! And HasProtoErrors()
	// must be false while HasErrors() is true!
	protoSrc := []byte(`syntax = "proto3";
option (broken_agg) = {
  inner: < unclosed: 1
};
message After {
  int32 ok = 1;
}
`)
	protoTree := syntax.Parse(protoSrc, syntax.DefaultOptions())
	if !protoTree.HasErrors() {
		t.Fatal("expected interior aggregate error")
	}
	if protoTree.HasProtoErrors() {
		t.Fatalf("expected HasProtoErrors() == false for interior aggregate error, got %v", protoTree.Diagnostics())
	}
	if !bytes.Equal(protoTree.Green().Bytes(), protoSrc) {
		t.Fatal("lossless roundtrip failed on embedded unclosed `<`")
	}
	msgs := 0
	for m := range protoTree.View().Messages() {
		nm, _ := m.NameToken()
		if nm.Text() != "After" {
			t.Fatalf("unexpected message %q", nm.Text())
		}
		msgs++
	}
	if msgs != 1 {
		t.Fatalf("expected message After to remain intact, got %d messages", msgs)
	}

	// Unclosed outer `{` hitting EOF IS a .proto outer error (`HasProtoErrors() == true`)!
	untermSrc := []byte(`syntax = "proto3"; option (x) = { a: 1 `)
	untermTree := syntax.Parse(untermSrc, syntax.DefaultOptions())
	if !untermTree.HasProtoErrors() || !hasCode(untermTree.Diagnostics(), syntax.CodeUnterminatedAggregate) {
		t.Fatalf("expected CodeUnterminatedAggregate proto error, got %v", untermTree.Diagnostics())
	}

	// Regression: `.proto` block & line comments immediately adjacent to URL
	// characters inside `[ ... ]` must be scanned as trivia comments rather than
	// `KindURLChars` (so valid `[acme.v1.ext/* c */]` succeeds and `}` inside a
	// `//` comment never closes the outer `{ ... }` option prematurely)!
	commentInBracketSrc := []byte(`syntax = "proto3";
option (my_opt) = {
  [acme.v1.ext/* inline block */]: 1
  [type.googleapis.com/acme.v1.Msg// line comment with } brace
  ] {
    id: 42
  }
};
message AfterBracketComments {
  int32 ok = 1;
}
`)
	cbTree := syntax.Parse(commentInBracketSrc, syntax.DefaultOptions())
	if cbTree.HasErrors() {
		t.Fatalf("unexpected error on comments inside [...] field names: %v", cbTree.Diagnostics())
	}
	if !bytes.Equal(cbTree.Green().Bytes(), commentInBracketSrc) {
		t.Fatal("lossless roundtrip failed on bracket comments")
	}

	// Regression: standalone ParseAggregate recovers nested `{ [unclosed: 1 \n}`
	// without eating subsequent top-level fields, and reports unclosed `{` at EOF.
	nestedRec := syntax.ParseAggregate([]byte("sub { [unclosed: 1\n}\nafter: 2\n"), syntax.DefaultOptions())
	var topFieldNames []string
	for mf := range nestedRec.View().MessageFields() {
		if nm, ok := mf.Name(); ok {
			if id, ok := nm.IdentToken(); ok {
				topFieldNames = append(topFieldNames, id.Text())
			}
		}
	}
	if len(topFieldNames) != 2 || topFieldNames[0] != "sub" || topFieldNames[1] != "after" {
		t.Fatalf("standalone ParseAggregate nested recovery = %v, want [sub after]", topFieldNames)
	}
	unclosedStandalone := syntax.ParseAggregate([]byte("sub { a: 1"), syntax.DefaultOptions())
	if !hasCode(unclosedStandalone.Diagnostics(), syntax.CodeAggregateSyntax) {
		t.Fatalf("expected CodeAggregateSyntax on unclosed standalone brace, got %v", unclosedStandalone.Diagnostics())
	}

	// Incomplete field missing ':' must preserve the immediately following valid field node.
	partialRecovery := syntax.ParseAggregate([]byte("dangling_ident\ncovering < fields: \"id\" >\n"), syntax.DefaultOptions())
	foundCovering := false
	for ch := range partialRecovery.Root().ChildNodes() {
		if mf, ok := syntax.CastMessageField(ch); ok {
			if nm, nOK := mf.Name(); nOK {
				if id, iOK := nm.IdentToken(); iOK && id.Text() == "covering" {
					foundCovering = true
				}
			}
		}
	}
	if !foundCovering {
		t.Fatalf("expected 'covering < ... >' field node to survive recovery after incomplete bare identifier")
	}

	// Recursion limit guard on >100 nested aggregates.
	var deep strings.Builder
	for range 105 {
		deep.WriteString("a { ")
	}
	for range 105 {
		deep.WriteString("} ")
	}
	deepTree := syntax.ParseAggregate([]byte(deep.String()), syntax.DefaultOptions())
	if !hasCode(deepTree.Diagnostics(), syntax.CodeAggregateRecursionLimit) {
		t.Fatalf("expected CodeAggregateRecursionLimit, got %v", deepTree.Diagnostics())
	}
	if !bytes.Equal(deepTree.Green().Bytes(), []byte(deep.String())) {
		t.Fatal("lossless roundtrip failed on deep aggregate")
	}
}

func TestRapidParseAggregateUniversalLossless(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		src := rapid.SliceOfN(rapid.Byte(), 0, 256).Draw(rt, "raw")
		tr := syntax.ParseAggregate(src, syntax.Options{File: "agg.textproto"})
		if !tr.IsAggregate() {
			rt.Fatal("ParseAggregate must mark Tree.IsAggregate() == true")
		}
		if !bytes.Equal(tr.Green().Bytes(), src) {
			rt.Fatalf("ParseAggregate bytes mismatch:\ngot:  %x\nwant: %x", tr.Green().Bytes(), src)
		}
		assertNoZeroChildrenInteriorNodes(rt, tr.Root())
	})
}
