package syntax_test

import (
	"bytes"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/syntax"
	"pgregory.net/rapid"
)

func hasCode(diags []diag.Diagnostic, want diag.Code) bool {
	for _, d := range diags {
		if d.Code == want {
			return true
		}
	}
	return false
}

func TestHeaderSyntaxAndEditionRules(t *testing.T) {
	t.Run("empty file defaults to implicit proto2", func(t *testing.T) {
		tr := syntax.Parse(nil, syntax.DefaultOptions())
		if tr.HasErrors() || tr.Mode() != syntax.ModeImplicitProto2 {
			t.Fatalf("mode=%v diags=%v", tr.Mode(), tr.Diagnostics())
		}
	})

	t.Run("require syntax identifier option", func(t *testing.T) {
		tr := syntax.Parse([]byte("message Foo {}"), syntax.Options{RequireSyntaxIdentifier: true})
		if !hasCode(tr.Diagnostics(), syntax.CodeMissingSyntaxHeader) {
			t.Fatalf("expected CodeMissingSyntaxHeader, got %v", tr.Diagnostics())
		}
	})

	t.Run("semicolon before header rejects subsequent syntax", func(t *testing.T) {
		tr := syntax.Parse([]byte(`; syntax = "proto3";`), syntax.DefaultOptions())
		if !hasCode(tr.Diagnostics(), syntax.CodeExpectedTopLevel) {
			t.Fatalf("expected CodeExpectedTopLevel, got %v", tr.Diagnostics())
		}
	})

	t.Run("duplicate syntax or edition rejected", func(t *testing.T) {
		tr := syntax.Parse([]byte(`syntax = "proto3"; edition = "2023";`), syntax.DefaultOptions())
		if !hasCode(tr.Diagnostics(), syntax.CodeExpectedTopLevel) {
			t.Fatalf("expected CodeExpectedTopLevel, got %v", tr.Diagnostics())
		}
	})

	t.Run("syntax = editions is rejected", func(t *testing.T) {
		tr := syntax.Parse([]byte(`syntax = "editions";`), syntax.DefaultOptions())
		if !hasCode(tr.Diagnostics(), syntax.CodeUnrecognizedSyntax) {
			t.Fatalf("expected CodeUnrecognizedSyntax, got %v", tr.Diagnostics())
		}
	})

	t.Run("unknown edition strings rejected while valid editions accepted", func(t *testing.T) {
		for _, bad := range []string{"PROTO2", "PROTO3", "UNKNOWN", "", "2025"} {
			src := []byte(`edition = "` + bad + `";`)
			tr := syntax.Parse(src, syntax.DefaultOptions())
			if !hasCode(tr.Diagnostics(), syntax.CodeUnknownEdition) {
				t.Fatalf("edition %q: expected CodeUnknownEdition, got %v", bad, tr.Diagnostics())
			}
		}
		for _, good := range []string{"2023", "2024", "2026", "LEGACY", "1_TEST_ONLY", "99997_TEST_ONLY", "MAX"} {
			src := []byte(`edition = "` + good + `";`)
			tr := syntax.Parse(src, syntax.DefaultOptions())
			if tr.HasErrors() {
				t.Fatalf("edition %q: unexpected errors %v", good, tr.Diagnostics())
			}
		}
	})
}

func TestImportModifiersAndOrderingAcrossEditions(t *testing.T) {
	t.Run("import option rejected before edition 2024", func(t *testing.T) {
		for _, hdr := range []string{`syntax = "proto2";`, `syntax = "proto3";`, `edition = "2023";`} {
			tr := syntax.Parse([]byte(hdr+` import option "a.proto";`), syntax.DefaultOptions())
			if !hasCode(tr.Diagnostics(), syntax.CodeOptionImportEdition) {
				t.Fatalf("%s: expected CodeOptionImportEdition, got %v", hdr, tr.Diagnostics())
			}
		}
	})

	t.Run("import weak rejected in edition 2024 and 2026", func(t *testing.T) {
		for _, hdr := range []string{`edition = "2024";`, `edition = "2026";`} {
			tr := syntax.Parse([]byte(hdr+` import weak "a.proto";`), syntax.DefaultOptions())
			if !hasCode(tr.Diagnostics(), syntax.CodeWeakImportEdition) {
				t.Fatalf("%s: expected CodeWeakImportEdition, got %v", hdr, tr.Diagnostics())
			}
		}
	})

	t.Run("non-option import after option import rejected", func(t *testing.T) {
		src := []byte(`edition = "2024";
import option "opt.proto";
import "regular.proto";
`)
		tr := syntax.Parse(src, syntax.DefaultOptions())
		if !hasCode(tr.Diagnostics(), syntax.CodeImportOrder) {
			t.Fatalf("expected CodeImportOrder, got %v", tr.Diagnostics())
		}
	})

	t.Run("double modifiers rejected", func(t *testing.T) {
		src := []byte(`edition = "2024"; import public option "a.proto";`)
		tr := syntax.Parse(src, syntax.DefaultOptions())
		if !tr.HasErrors() {
			t.Fatal("expected error on `import public option`")
		}
	})
}

func TestVisibilityLookaheadDisambiguationMatrix(t *testing.T) {
	valid2026 := []string{
		`edition = "2026"; export message export {}`,
		`edition = "2026"; local enum local { local = 0; }`,
		`edition = "2026"; message M { .local local = 1; .export.pkg.Msg x = 2; }`,
		`edition = "2026"; message M { Outer.local local = 1; repeated local rep = 2; map<int32, local> mp = 3; }`,
		`edition = "2026"; message M { int32 export = 1; int32 local = 2; }`,
		`edition = "2026"; message M { oneof local { local local = 1; export export = 2; } }`,
		`edition = "2026"; extend local { local local = 1; }`,
	}
	for _, src := range valid2026 {
		tr := syntax.Parse([]byte(src), syntax.DefaultOptions())
		if tr.HasErrors() {
			t.Fatalf("valid case failed:\n%s\ndiags: %v", src, tr.Diagnostics())
		}
	}

	invalid2026 := []string{
		`edition = "2026"; message M { local local = 1; }`,
		`edition = "2026"; message M { export.pkg.Msg x = 1; }`,
		`edition = "2026"; local service S {}`,
		`edition = "2026"; export service S {}`,
		`edition = "2026"; export extend Foo { int32 x = 1; }`,
		`edition = "2026"; message M { local oneof x { int32 a = 1; } }`,
		`edition = "2026"; local option foo = 1;`,
		`edition = "2026"; export export message M {}`,
	}
	for _, src := range invalid2026 {
		tr := syntax.Parse([]byte(src), syntax.DefaultOptions())
		if !hasCode(tr.Diagnostics(), syntax.CodeInvalidVisibilityTarget) {
			t.Fatalf("expected CodeInvalidVisibilityTarget on:\n%s\ngot: %v", src, tr.Diagnostics())
		}
	}

	// Pre-2024: inside message body, `local` and `export` are valid field types!
	pre2024Valid := []string{
		`syntax = "proto3"; message M { local local = 1; export.pkg.Msg x = 2; }`,
		`edition = "2023"; message M { local local = 1; export.pkg.Msg x = 2; }`,
	}
	for _, src := range pre2024Valid {
		tr := syntax.Parse([]byte(src), syntax.DefaultOptions())
		if tr.HasErrors() {
			t.Fatalf("expected pre-2024 field type valid:\n%s\ndiags: %v", src, tr.Diagnostics())
		}
	}

	// Pre-2024 at top level: `export message M {}` fails ExpectedTopLevel!
	trPre := syntax.Parse([]byte(`edition = "2023"; export message M {}`), syntax.DefaultOptions())
	if !hasCode(trPre.Diagnostics(), syntax.CodeExpectedTopLevel) {
		t.Fatalf("expected CodeExpectedTopLevel, got %v", trPre.Diagnostics())
	}
}

func TestMapTwoTokenLookaheadAndNestingDepth(t *testing.T) {
	// `map x = 1;` and `map<map.Foo, map.Bar> y = 2;` are valid, while
	// `map.Foo z = 3;` fails because `map` without `<` does not consume `.Foo`!
	validMap := `edition = "2023";
message M {
  map x = 1;
  .map.Foo y = 2;
  map<int32, map.Bar> z = 3;
}`
	if tr := syntax.Parse([]byte(validMap), syntax.DefaultOptions()); tr.HasErrors() {
		t.Fatalf("unexpected error on valid map constructs: %v", tr.Diagnostics())
	}

	invalidDottedMap := `edition = "2023"; message M { map.Foo x = 1; }`
	if tr := syntax.Parse([]byte(invalidDottedMap), syntax.DefaultOptions()); !tr.HasErrors() {
		t.Fatal("expected syntax error on `map.Foo x = 1;` without leading dot")
	}

	for _, badMap := range []struct {
		src  string
		code diag.Code
	}{
		{`syntax = "proto3"; message M { repeated map<int32, int32> m = 1; }`, syntax.CodeMapWithLabel},
		{`syntax = "proto3"; message M { oneof o { map<int32, int32> m = 1; } }`, syntax.CodeMapInOneof},
		{`syntax = "proto2"; extend Foo { map<int32, int32> m = 1; }`, syntax.CodeMapExtension},
	} {
		tr := syntax.Parse([]byte(badMap.src), syntax.DefaultOptions())
		if !hasCode(tr.Diagnostics(), badMap.code) {
			t.Fatalf("expected %v on %s, got %v", badMap.code, badMap.src, tr.Diagnostics())
		}
	}

	// Nesting depth: up to 31 message declarations deep (1 top-level + 30 nested)
	// succeeds; the 32nd nested message declaration fails, and 5000-deep input
	// recovers iteratively without stack overflow!
	buildNested := func(totalMessages int) []byte {
		var sb strings.Builder
		sb.WriteString("syntax = \"proto3\";\n")
		for range totalMessages {
			sb.WriteString("message M { ")
		}
		for range totalMessages {
			sb.WriteString("} ")
		}
		return []byte(sb.String())
	}
	if tr31 := syntax.Parse(buildNested(31), syntax.DefaultOptions()); tr31.HasErrors() {
		t.Fatalf("31 message declarations should succeed, got %v", tr31.Diagnostics())
	}
	if tr32 := syntax.Parse(buildNested(32), syntax.DefaultOptions()); !hasCode(tr32.Diagnostics(), syntax.CodeMaxMessageNesting) {
		t.Fatalf("32 message declarations should fail CodeMaxMessageNesting, got %v", tr32.Diagnostics())
	}
	deep5000 := buildNested(5000)
	tr5000 := syntax.Parse(deep5000, syntax.DefaultOptions())
	if !hasCode(tr5000.Diagnostics(), syntax.CodeMaxMessageNesting) || !bytes.Equal(tr5000.Green().Bytes(), deep5000) {
		t.Fatal("5000-deep message nesting recovery or lossless roundtrip failed")
	}

	// Regression: nested `extend` inside `message` must NOT reset
	// msgDepthRemaining (32nd nested message must still fail, and 500-deep
	// `message { extend ... }` must not overflow the stack)!
	buildNestedWithExtend := func(totalMessages int) []byte {
		var sb strings.Builder
		sb.WriteString("edition = \"2024\";\n")
		for range totalMessages {
			sb.WriteString("local message M { extend Foo { int32 x = 1; } ")
		}
		for range totalMessages {
			sb.WriteString("} ")
		}
		return []byte(sb.String())
	}
	if trExt32 := syntax.Parse(buildNestedWithExtend(32), syntax.DefaultOptions()); !hasCode(trExt32.Diagnostics(), syntax.CodeMaxMessageNesting) {
		t.Fatalf("32 nested messages containing extend must fail CodeMaxMessageNesting, got %v", trExt32.Diagnostics())
	}
	deepExt500 := buildNestedWithExtend(500)
	trExt500 := syntax.Parse(deepExt500, syntax.DefaultOptions())
	if !hasCode(trExt500.Diagnostics(), syntax.CodeMaxMessageNesting) || !bytes.Equal(trExt500.Green().Bytes(), deepExt500) {
		t.Fatal("500-deep message+extend nesting recovery or lossless roundtrip failed")
	}
}

func TestLabelsGroupsOneofsReservedEnumsAndOptions(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want diag.Code
	}{
		{"duplicate package", `syntax = "proto3"; package a; package b;`, syntax.CodeDuplicatePackage},
		{"proto2 missing label", `syntax = "proto2"; message M { int32 x = 1; }`, syntax.CodeMissingLabel},
		{"editions optional label", `edition = "2023"; message M { optional int32 x = 1; }`, syntax.CodeUnsupportedLabel},
		{"editions required label", `edition = "2023"; message M { required int32 x = 1; }`, syntax.CodeUnsupportedLabel},
		{"oneof field label", `syntax = "proto3"; message M { oneof o { optional int32 x = 1; } }`, syntax.CodeOneofFieldLabel},
		{"empty oneof", `syntax = "proto3"; message M { oneof o {} }`, syntax.CodeUnexpectedToken},
		{"editions group", `edition = "2023"; message M { group Foo = 1 {} }`, syntax.CodeGroupInEditions},
		{"lowercase group", `syntax = "proto2"; message M { optional group foo = 1 {} }`, syntax.CodeGroupNameCapitalization},
		{"missing group body", `syntax = "proto2"; message M { optional group Foo = 1; }`, syntax.CodeMissingGroupBody},
		{"group default value", `syntax = "proto2"; message M { optional group Foo = 1 [default = 1] {} }`, syntax.CodeInvalidDefault},
		{"duplicate default", `syntax = "proto2"; message M { optional int32 x = 1 [default = 1, default = 2]; }`, syntax.CodeDuplicateDefault},
		{"duplicate json_name", `syntax = "proto3"; message M { int32 x = 1 [json_name = "a", json_name = "b"]; }`, syntax.CodeDuplicateJSONName},
		{"unsigned negative default", `syntax = "proto2"; message M { optional uint32 x = 1 [default = -1]; }`, syntax.CodeInvalidDefault},
		{"default int32 overflow", `syntax = "proto2"; message M { optional int32 x = 1 [default = 2147483648]; }`, syntax.CodeIntegerOutOfRange},
		{"reserved string in editions", `edition = "2023"; message M { reserved "foo"; }`, syntax.CodeReservedStringInEditions},
		{"reserved ident in proto3", `syntax = "proto3"; message M { reserved foo; }`, syntax.CodeReservedIdentPreEditions},
		{"reserved 2147483647", `syntax = "proto2"; message M { reserved 2147483647; }`, syntax.CodeFieldNumberOutOfBounds},
		{"extensions 2147483647", `syntax = "proto2"; message M { extensions 1 to 2147483647; }`, syntax.CodeFieldNumberOutOfBounds},
		{"explicit map_entry", `syntax = "proto3"; message M { option map_entry = true; }`, syntax.CodeExplicitMapEntry},
		{"allow_alias false", `syntax = "proto3"; enum E { option allow_alias = false; A = 0; }`, syntax.CodeAllowAliasFalse},
		{"unused allow_alias true", `syntax = "proto3"; enum E { option allow_alias = true; A = 0; B = 1; }`, syntax.CodeUnusedAllowAlias},
		{"rpc primitive input", `syntax = "proto3"; service S { rpc F(string) returns (.Msg); }`, syntax.CodeUnexpectedToken},
		{"option -ident non-inf", `syntax = "proto3"; option (x) = -foo;`, syntax.CodeUnexpectedToken},
		{"option -string", `syntax = "proto3"; option (x) = -"hi";`, syntax.CodeUnexpectedToken},
		{"unmatched top brace", `syntax = "proto3"; } message M {}`, syntax.CodeUnmatchedBrace},
		{"unstable obsolete sint32", `edition = "UNSTABLE"; message M { sint32 x = 1; }`, syntax.CodeObsoleteUnstableType},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := syntax.Parse([]byte(tc.src), syntax.DefaultOptions())
			if !hasCode(tr.Diagnostics(), tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, tr.Diagnostics())
			}
			if !bytes.Equal(tr.Green().Bytes(), []byte(tc.src)) {
				t.Fatalf("lossless CST roundtrip failed on %q", tc.name)
			}
		})
	}

	// Reserved invalid identifier warning in Proto2/Proto3 does NOT set HasErrors()!
	warnTree := syntax.Parse([]byte(`syntax = "proto3"; message M { reserved "not valid"; }`), syntax.DefaultOptions())
	if warnTree.HasErrors() {
		t.Fatalf("expected warning only, got errors: %v", warnTree.Diagnostics())
	}
	if !hasCode(warnTree.Diagnostics(), syntax.CodeReservedInvalidIdentWarn) {
		t.Fatalf("expected CodeReservedInvalidIdentWarn, got %v", warnTree.Diagnostics())
	}

	// Valid `allow_alias = true` with duplicate enum numbers succeeds!
	aliasOK := syntax.Parse([]byte(`syntax = "proto3"; enum E { option allow_alias = true; A = 0; B = 0; }`), syntax.DefaultOptions())
	if aliasOK.HasErrors() {
		t.Fatalf("unexpected errors on valid allow_alias: %v", aliasOK.Diagnostics())
	}

	// Valid `oneof` with only an `option` statement succeeds at parse time!
	oneofOptOK := syntax.Parse([]byte(`syntax = "proto3"; message M { oneof o { option (x) = 1; } }`), syntax.DefaultOptions())
	if oneofOptOK.HasErrors() {
		t.Fatalf("unexpected parse error on option-only oneof: %v", oneofOptOK.Diagnostics())
	}
}

func TestErrorRecoveryPreservesSurroundingDeclarations(t *testing.T) {
	src := []byte(`edition = "2026";
package demo.v1;

export message Before {
  int32 id = 1;
}

export message Broken {
  int32 bad = ;
  string survived_field = 2;
}

export message After {
  string ok = 1;
}
`)
	tr := syntax.Parse(src, syntax.Options{File: "broken.proto"})
	if !tr.HasErrors() || !tr.HasProtoErrors() {
		t.Fatal("expected syntax error on Broken")
	}
	if !bytes.Equal(tr.Green().Bytes(), src) {
		t.Fatal("lossless CST roundtrip failed")
	}

	var msgNames []string
	for m := range tr.View().Messages() {
		if nm, ok := m.NameToken(); ok {
			msgNames = append(msgNames, nm.Text())
		}
	}
	want := []string{"Before", "Broken", "After"}
	if len(msgNames) != 3 || msgNames[0] != want[0] || msgNames[1] != want[1] || msgNames[2] != want[2] {
		t.Fatalf("recovered message names = %v, want %v", msgNames, want)
	}

	// Regression: top-level `extend` containing a Proto2 `group` with a nested
	// `message` when no top-level `message` precedes it must not hit false
	// CodeMaxMessageNesting!
	extendGroupSrc := []byte(`syntax = "proto2";
extend Foo {
  optional group Bar = 1 {
    message Inner {
      optional int32 x = 1;
    }
  }
}
`)
	if extTr := syntax.Parse(extendGroupSrc, syntax.DefaultOptions()); extTr.HasErrors() {
		t.Fatalf("top-level extend -> group -> message failed: %v", extTr.Diagnostics())
	}

	// Regression: missing ';' on edition header must still activate Edition 2026
	// mode so `export message` in the body does not cascade false errors!
	missingSemiHeader := []byte("edition = \"2026\"\nexport message Clean { int32 x = 1; }\n")
	mTr := syntax.Parse(missingSemiHeader, syntax.DefaultOptions())
	if mTr.Mode() != syntax.ModeEdition2026 {
		t.Fatalf("Mode() = %v, want ModeEdition2026", mTr.Mode())
	}
	if len(mTr.Diagnostics()) != 1 {
		t.Fatalf("expected exactly 1 missing-';' error, got %v", mTr.Diagnostics())
	}

	// Regression: post-brace semantic errors (`allow_alias`, `map_entry`) must
	// NOT cause the caller's recovery loop to swallow the next valid declaration!
	for _, postBraceSrc := range []string{
		"syntax = \"proto3\";\nenum Bad { option allow_alias = false; ZERO = 0; }\nmessage Survived { int32 x = 1; }\n",
		"syntax = \"proto3\";\nenum Bad { option allow_alias = true; ZERO = 0; ONE = 1; }\nmessage Survived { int32 x = 1; }\n",
		"syntax = \"proto3\";\nmessage Bad { option map_entry = true; }\nmessage Survived { int32 x = 1; }\n",
		"syntax = \"proto2\";\nmessage Outer { " + strings.Repeat("optional group G = 1 { ", 130) + strings.Repeat("} ", 130) + "}\nmessage Survived { optional int32 x = 1; }\n",
	} {
		pbTr := syntax.Parse([]byte(postBraceSrc), syntax.DefaultOptions())
		if !pbTr.HasErrors() {
			t.Fatalf("expected error on:\n%s", postBraceSrc)
		}
		foundSurvived := false
		for m := range pbTr.View().Messages() {
			if nm, ok := m.NameToken(); ok && nm.Text() == "Survived" {
				foundSurvived = true
			}
		}
		if !foundSurvived {
			t.Fatalf("message Survived was swallowed after post-brace error in:\n%s", postBraceSrc)
		}
	}

	// Regression: malformed `option` inside `oneof` must synchronize within the
	// `oneof` block rather than desynchronizing enclosing `message` scopes!
	oneofRecSrc := []byte(`syntax = "proto3";
message Outer {
  message Inner {
    oneof choice {
      option (broken = 1;
      string branch = 2;
    }
    int32 inner_field = 3;
  }
  int32 outer_field = 4;
}
message AfterOuter {
  int32 ok = 1;
}
`)
	ooTr := syntax.Parse(oneofRecSrc, syntax.DefaultOptions())
	if hasCode(ooTr.Diagnostics(), syntax.CodeUnmatchedBrace) || hasCode(ooTr.Diagnostics(), syntax.CodeExpectedTopLevel) {
		t.Fatalf("oneof option error leaked out of scope: %v", ooTr.Diagnostics())
	}

	// Regression: incomplete `[default =` before `}` on a user-defined field type
	// must NOT eat the enclosing message's closing `}`!
	incompleteDefSrc := []byte(`syntax = "proto2";
message Broken {
  optional MyEnum e = 1 [default =
}
message AfterDefault {
  optional int32 x = 1;
}
`)
	defTr := syntax.Parse(incompleteDefSrc, syntax.DefaultOptions())
	var afterNames []string
	for m := range defTr.View().Messages() {
		if nm, ok := m.NameToken(); ok {
			afterNames = append(afterNames, nm.Text())
		}
	}
	if len(afterNames) != 2 || afterNames[1] != "AfterDefault" {
		t.Fatalf("incomplete default ate enclosing brace: got messages %v", afterNames)
	}
}

func assertNoZeroChildrenInteriorNodes(rt *rapid.T, n cst.Node) {
	for ch := range n.ChildNodes() {
		if ch.NumChildren() == 0 {
			rt.Fatalf("found 0-child interior CST node %v at %v", ch.Kind(), ch.FullSpan())
		}
		assertNoZeroChildrenInteriorNodes(rt, ch)
	}
}

func assertNoEmptyInteriorCSTNodesTB(tb testing.TB, n cst.Node) {
	tb.Helper()
	for ch := range n.ChildNodes() {
		if ch.NumChildren() == 0 {
			tb.Fatalf("found 0-child interior CST node %v at %v", ch.Kind(), ch.FullSpan())
		}
		assertNoEmptyInteriorCSTNodesTB(tb, ch)
	}
}

func TestRapidParseUniversalLosslessAndPanicFree(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		src := rapid.SliceOfN(rapid.Byte(), 0, 300).Draw(rt, "raw_bytes")
		tr := syntax.Parse(src, syntax.Options{File: "fuzz.proto"})
		if !bytes.Equal(tr.Green().Bytes(), src) {
			rt.Fatalf("CST bytes mismatch:\ngot:  %x\nwant: %x", tr.Green().Bytes(), src)
		}
		assertNoZeroChildrenInteriorNodes(rt, tr.Root())
	})
}

func TestRapidGrammarSoupLosslessAndPanicFree(t *testing.T) {
	vocab := []string{
		"syntax", "edition", "package", "import", "public", "weak", "option",
		"export", "local", "message", "enum", "service", "rpc", "returns", "stream",
		"oneof", "extend", "extensions", "reserved", "to", "max", "group", "map",
		"optional", "required", "repeated", "default", "json_name", "allow_alias",
		"int32", "string", "Foo", "bar", `"proto3"`, `"2026"`, `"a.proto"`,
		"0", "1", "-1", "3.14", "inf", "true", "false",
		";", "=", ".", ",", ":", "{", "}", "[", "]", "(", ")", "<", ">", "-", "/",
		"// c\n", "/* b */", " ", "\n",
	}

	seps := []string{"", " ", "\n"}
	rapid.Check(t, func(rt *rapid.T) {
		parts := rapid.SliceOfN(rapid.SampledFrom(vocab), 0, 80).Draw(rt, "tokens")
		var sb strings.Builder
		for i, p := range parts {
			if i > 0 {
				sb.WriteString(rapid.SampledFrom(seps).Draw(rt, "sep"))
			}
			sb.WriteString(p)
		}
		src := []byte(sb.String())
		tr := syntax.Parse(src, syntax.Options{File: "soup.proto"})
		if !bytes.Equal(tr.Green().Bytes(), src) {
			rt.Fatalf("grammar soup CST mismatch:\ngot:  %q\nwant: %q", tr.Green().Bytes(), src)
		}
		assertNoZeroChildrenInteriorNodes(rt, tr.Root())
	})
}

func BenchmarkParse(b *testing.B) {
	src := []byte(`// Canonical service schema for parser benchmarking.
edition = "2024";

package acme.commerce.v1;

import "google/protobuf/timestamp.proto";
import "google/protobuf/duration.proto";

option go_package = "example.com/acme/commerce/v1;commercev1";
option features.field_presence = IMPLICIT;

export enum OrderState {
  ORDER_STATE_UNSPECIFIED = 0;
  ORDER_STATE_PENDING = 1;
  ORDER_STATE_PAID = 2;
  ORDER_STATE_SHIPPED = 3;
}

export message Money {
  string currency_code = 1;
  int64 units = 2;
  int32 nanos = 3;
}

export message LineItem {
  string sku = 1;
  int32 quantity = 2;
  Money unit_price = 3;
  map<string, string> attributes = 4;
}

export message Order {
  reserved 100 to 199;
  string order_id = 1;
  OrderState state = 2;
  repeated LineItem items = 3;
  Money total = 4;
  google.protobuf.Timestamp created_at = 5;
  google.protobuf.Duration ttl = 6;
  oneof fulfillment {
    string shipping_address = 7;
    string pickup_store_id = 8;
  }
}

export message GetOrderRequest {
  string order_id = 1 [features.field_presence = EXPLICIT];
}

service OrderService {
  rpc GetOrder(GetOrderRequest) returns (Order) {
    option idempotency_level = NO_SIDE_EFFECTS;
  }
  rpc WatchOrders(GetOrderRequest) returns (stream Order);
}
`)
	opts := syntax.Options{File: "acme/commerce/v1/order.proto"}
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	for b.Loop() {
		runtime.KeepAlive(syntax.Parse(src, opts))
	}
}

func TestTreeProtoDiagnosticsAndDeclaredImports(t *testing.T) {
	t.Parallel()

	var nilTree *syntax.Tree
	if nilTree.File() != "" ||
		nilTree.Mode() != syntax.ModeImplicitProto2 ||
		nilTree.IsAggregate() ||
		nilTree.Green() != nil ||
		!nilTree.Root().IsZero() ||
		!nilTree.View().IsZero() ||
		nilTree.LineIndex() != nil ||
		nilTree.Diagnostics() != nil ||
		nilTree.HasErrors() ||
		nilTree.HasProtoErrors() ||
		nilTree.ProtoDiagnostics() != nil ||
		nilTree.DeclaredImports() != nil {
		t.Fatal("nil Tree helpers should return zero/nil without panicking")
	}

	src := []byte(`edition = "2024";
package acme.v1;
import "a/one.proto";
import public "b/two.proto";
import option "c/opt.proto";
option (acme.v1.cfg) = { bad: [1, 2,] };
`)
	tree := syntax.Parse(src, syntax.Options{File: "acme/v1/svc.proto"})
	if tree.HasProtoErrors() {
		t.Fatalf("HasProtoErrors() = true on interior aggregate-only error: %v", tree.ProtoDiagnostics())
	}
	if len(tree.ProtoDiagnostics()) != 0 {
		t.Fatalf("ProtoDiagnostics() = %v, want empty when only aggregate syntax error exists", tree.ProtoDiagnostics())
	}
	if !tree.HasErrors() || len(tree.Diagnostics()) == 0 {
		t.Fatal("expected interior aggregate error in Diagnostics()")
	}
	wantImps := []string{"a/one.proto", "b/two.proto", "c/opt.proto"}
	if got := tree.DeclaredImports(); !slices.Equal(got, wantImps) {
		t.Fatalf("DeclaredImports() = %v, want %v", got, wantImps)
	}

	aggTree := syntax.ParseAggregate([]byte(`a: 1`), syntax.DefaultOptions())
	if aggTree.DeclaredImports() != nil {
		t.Fatalf("ParseAggregate DeclaredImports() = %v, want nil", aggTree.DeclaredImports())
	}

	badOuter := syntax.Parse([]byte("syntax = \"proto3\";\nmessage {\n"), syntax.Options{File: "bad.proto"})
	if !badOuter.HasProtoErrors() || len(badOuter.ProtoDiagnostics()) == 0 {
		t.Fatal("expected outer syntax error in ProtoDiagnostics()")
	}
}

func TestMethodOptionBlockRequiresOptionKeyword(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		src  string
	}{
		{
			name: "bogus_ident",
			src:  `syntax = "proto3"; service S { rpc M(Req) returns (Resp) { bogus deprecated = true; } }`,
		},
		{
			name: "numeric_token",
			src:  `syntax = "proto3"; service S { rpc M(Req) returns (Resp) { 123 deprecated = true; } }`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree := syntax.Parse([]byte(tc.src), syntax.Options{File: "bad_rpc.proto"})
			if !tree.HasProtoErrors() {
				t.Fatalf("expected parse error for %s, got zero errors", tc.name)
			}
			for svc := range tree.View().Services() {
				for meth := range svc.Methods() {
					if opts := slices.Collect(meth.Options()); len(opts) != 0 {
						t.Fatalf("unexpected OptionDecl parsed from invalid token in method body: %d", len(opts))
					}
				}
			}
		})
	}
}

func collectMessageNames(f syntax.File) []string {
	var out []string
	for m := range f.Messages() {
		if nm, ok := m.NameToken(); ok {
			out = append(out, nm.Text())
		}
	}
	return out
}

func collectNestedMessageNames(m syntax.MessageDecl) []string {
	var out []string
	for sub := range m.Messages() {
		if nm, ok := sub.NameToken(); ok {
			out = append(out, nm.Text())
		}
	}
	return out
}

func collectFieldNames(m syntax.MessageDecl) []string {
	var out []string
	for fd := range m.Fields() {
		if nm, ok := fd.NameToken(); ok {
			out = append(out, nm.Text())
		}
	}
	return out
}

func TestNewlineSynchronizationPositiveRecoveryMatrix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		src   string
		check func(t *testing.T, tr *syntax.Tree)
	}{
		{
			name: "file_edition_incomplete_preserves_implicit_proto2_and_package",
			src:  "edition =\npackage acme.v1;\nmessage M {\n  optional int32 x = 1;\n}\n",
			check: func(t *testing.T, tr *syntax.Tree) {
				if tr.Mode() != syntax.ModeImplicitProto2 {
					t.Fatalf("Mode() = %v, want ModeImplicitProto2", tr.Mode())
				}
				pkgs := slices.Collect(tr.View().Packages())
				if len(pkgs) != 1 {
					t.Fatalf("packages = %d, want 1", len(pkgs))
				}
				if nm, ok := pkgs[0].Name(); !ok || nm.Text() != "acme.v1" {
					t.Fatalf("package name = %q", nm.Text())
				}
				if !slices.Equal(collectMessageNames(tr.View()), []string{"M"}) {
					t.Fatalf("messages = %v", collectMessageNames(tr.View()))
				}
			},
		},
		{
			name: "file_syntax_incomplete_recovers_package",
			src:  "syntax =\npackage acme.v1;\n",
			check: func(t *testing.T, tr *syntax.Tree) {
				pkgs := slices.Collect(tr.View().Packages())
				if len(pkgs) != 1 {
					t.Fatalf("packages = %d, want 1", len(pkgs))
				}
			},
		},
		{
			name: "file_missing_semicolons_on_package_import_option",
			src:  "edition = \"2024\"\npackage acme.v1\nimport \"a.proto\"\noption go_package = \"acmev1\"\nexport message Foo {\n  int32 id = 1;\n}\n",
			check: func(t *testing.T, tr *syntax.Tree) {
				if len(slices.Collect(tr.View().Packages())) != 1 {
					t.Fatal("missing PackageDecl")
				}
				if !slices.Equal(tr.DeclaredImports(), []string{"a.proto"}) {
					t.Fatalf("imports = %v", tr.DeclaredImports())
				}
				if len(slices.Collect(tr.View().Options())) != 1 {
					t.Fatal("missing OptionDecl")
				}
				if !slices.Equal(collectMessageNames(tr.View()), []string{"Foo"}) {
					t.Fatalf("messages = %v", collectMessageNames(tr.View()))
				}
			},
		},
		{
			name: "file_import_newline_package",
			src:  "edition = \"2024\";\nimport\npackage acme.v1;\n",
			check: func(t *testing.T, tr *syntax.Tree) {
				if len(slices.Collect(tr.View().Imports())) != 1 {
					t.Fatal("expected partial ImportDecl")
				}
				pkgs := slices.Collect(tr.View().Packages())
				if len(pkgs) != 1 {
					t.Fatalf("packages = %d, want 1", len(pkgs))
				}
				if nm, ok := pkgs[0].Name(); !ok || nm.Text() != "acme.v1" {
					t.Fatalf("package name = %q", nm.Text())
				}
			},
		},
		{
			name: "file_import_newline_option_decl",
			src:  "edition = \"2024\";\nimport\noption go_package = \"x\";\n",
			check: func(t *testing.T, tr *syntax.Tree) {
				imps := slices.Collect(tr.View().Imports())
				if len(imps) != 1 || imps[0].Modifier() != syntax.ImportNone {
					t.Fatalf("imports = %d mod=%v, want 1 ImportNone", len(imps), imps[0].Modifier())
				}
				opts := slices.Collect(tr.View().Options())
				if len(opts) != 1 {
					t.Fatalf("options = %d, want 1", len(opts))
				}
				nm, _ := opts[0].Name()
				if nm.Canonical() != "go_package" {
					t.Fatalf("option name = %q, want go_package", nm.Canonical())
				}
			},
		},
		{
			name: "file_import_option_same_line_newline_message",
			src:  "edition = \"2024\";\nimport option\n  \nmessage Foo {}\n",
			check: func(t *testing.T, tr *syntax.Tree) {
				imps := slices.Collect(tr.View().Imports())
				if len(imps) != 1 || imps[0].Modifier() != syntax.ImportOption {
					t.Fatalf("import modifier = %v, want ImportOption", imps[0].Modifier())
				}
				if !slices.Equal(collectMessageNames(tr.View()), []string{"Foo"}) {
					t.Fatalf("messages = %v, want [Foo]", collectMessageNames(tr.View()))
				}
			},
		},
		{
			name: "file_package_dot_newline_import",
			src:  "syntax = \"proto3\";\npackage a.\nimport \"ok.proto\";\n",
			check: func(t *testing.T, tr *syntax.Tree) {
				pkgs := slices.Collect(tr.View().Packages())
				if len(pkgs) != 1 {
					t.Fatalf("packages = %d, want 1", len(pkgs))
				}
				if !slices.Equal(tr.DeclaredImports(), []string{"ok.proto"}) {
					t.Fatalf("imports = %v, want [ok.proto]", tr.DeclaredImports())
				}
			},
		},
		{
			name: "file_extend_dot_newline_export_message",
			src:  "edition = \"2024\";\nextend a.\nexport message Foo {\n  int32 id = 1;\n}\n",
			check: func(t *testing.T, tr *syntax.Tree) {
				if len(slices.Collect(tr.View().Extends())) != 1 {
					t.Fatal("expected partial ExtendDecl")
				}
				msgs := slices.Collect(tr.View().Messages())
				if len(msgs) != 1 || msgs[0].Visibility() != syntax.VisibilityExport {
					t.Fatalf("messages = %d, want 1 export message", len(msgs))
				}
			},
		},
		{
			name: "file_unterminated_strings_before_import_and_next_line_string",
			src:  "syntax = \"proto3\";\noption java_package = \"typing_incomplete\n\"orphan_next_line\";\nimport \"ok.proto\";\noption go_package = \"esc\\\"\nimport \"ok2.proto\";\n",
			check: func(t *testing.T, tr *syntax.Tree) {
				if !slices.Equal(tr.DeclaredImports(), []string{"ok.proto", "ok2.proto"}) {
					t.Fatalf("imports = %v, want [ok.proto ok2.proto]", tr.DeclaredImports())
				}
				opts := slices.Collect(tr.View().Options())
				if len(opts) != 2 {
					t.Fatalf("options = %d, want 2", len(opts))
				}
				val0, ok := opts[0].ValueElement()
				if !ok {
					t.Fatal("missing first option ValueElement")
				}
				nd0, _ := val0.AsNode()
				sl0, ok := syntax.CastStringLiteral(nd0)
				if !ok {
					t.Fatal("expected StringLiteral on first option")
				}
				if u0, _ := sl0.Unescaped(); u0 != "typing_incomplete" {
					t.Fatalf("unterminated option string concatenated next line: got %q, want \"typing_incomplete\"", u0)
				}
			},
		},
		{
			name: "missing_semicolon_at_newline_preserves_map_entry_and_allow_alias_semantics",
			src:  "syntax = \"proto3\";\nmessage MapLike {\n  option map_entry = true\n  int32 key = 1;\n}\nenum AliasEnum {\n  option allow_alias = true;\n  FIRST = 0\n  SECOND = 0;\n}\n",
			check: func(t *testing.T, tr *syntax.Tree) {
				if !hasCode(tr.Diagnostics(), syntax.CodeExplicitMapEntry) {
					t.Fatalf("expected CodeExplicitMapEntry on unsemicoloned map_entry option, got %v", tr.Diagnostics())
				}
				if hasCode(tr.Diagnostics(), syntax.CodeUnusedAllowAlias) {
					t.Fatalf("unexpected CodeUnusedAllowAlias when FIRST = 0 lacked semicolon before SECOND = 0: %v", tr.Diagnostics())
				}
			},
		},
		{
			name: "message_field_stubs_before_export_message_and_oneof",
			src: `edition = "2024";
export message Outer {
  string draft
  export message SubA {
    int32 a = 1;
  }
  string draft2
  oneof choice_a {
    int32 c1 = 2;
  }
  repeated
  oneof choice_b {
    string c2 = 3;
  }
  dep.v1.
  export message SubB {
    int32 b = 1;
  }
  map<string,
  message SubC {
    int32 c = 1;
  }
}
`,
			check: func(t *testing.T, tr *syntax.Tree) {
				msgs := slices.Collect(tr.View().Messages())
				if len(msgs) != 1 {
					t.Fatalf("top messages = %d, want 1", len(msgs))
				}
				outer := msgs[0]
				if got := collectNestedMessageNames(outer); !slices.Equal(got, []string{"SubA", "SubB", "SubC"}) {
					t.Fatalf("nested messages = %v, want [SubA SubB SubC]", got)
				}
				oneofs := slices.Collect(outer.Oneofs())
				if len(oneofs) != 2 {
					t.Fatalf("oneofs = %d, want 2", len(oneofs))
				}
			},
		},
		{
			name: "message_compact_options_unclosed_paren_before_field_and_export_message",
			src: `edition = "2024";
export message Outer {
  int32 x = 1 [(
  int32 y = 2 [deprecated = true];
  int32 z = 3 [(a.
  export message Sub {
    int32 id = 1;
  }
}
`,
			check: func(t *testing.T, tr *syntax.Tree) {
				outer := slices.Collect(tr.View().Messages())[0]
				if got := collectFieldNames(outer); !slices.Equal(got, []string{"x", "y", "z"}) {
					t.Fatalf("fields = %v, want [x y z]", got)
				}
				fields := slices.Collect(outer.Fields())
				coY, ok := fields[1].Options()
				if !ok {
					t.Fatal("expected CompactOptions on field y")
				}
				entriesY := slices.Collect(coY.Entries())
				if len(entriesY) != 1 {
					t.Fatalf("field y option entries = %d, want 1", len(entriesY))
				}
				if got := collectNestedMessageNames(outer); !slices.Equal(got, []string{"Sub"}) {
					t.Fatalf("nested messages = %v, want [Sub]", got)
				}
			},
		},
		{
			name: "message_multiline_malformed_compact_options_stay_inside_brackets",
			src: `syntax = "proto3";
message Outer {
  int32 closed_bad = 1 [
    foo bar
  ];
  int32 after_closed = 2;
  int32 unclosed_bad = 3 [
    baz qux
}
`,
			check: func(t *testing.T, tr *syntax.Tree) {
				outer := slices.Collect(tr.View().Messages())[0]
				if got := collectFieldNames(outer); !slices.Equal(got, []string{"closed_bad", "after_closed", "unclosed_bad"}) {
					t.Fatalf("fields = %v, want [closed_bad after_closed unclosed_bad] without leaking foo/baz as fields", got)
				}
				fields := slices.Collect(outer.Fields())
				co0, ok := fields[0].Options()
				if !ok {
					t.Fatal("expected CompactOptions on closed_bad")
				}
				if _, hasRBrack := co0.RBrack(); !hasRBrack {
					t.Fatal("expected closing ']' attached to closed_bad CompactOptions")
				}
			},
		},
		{
			name: "message_reserved_option_and_extensions_stubs",
			src: `edition = "2024";
export message Outer {
  reserved
  string a = 1;
  reserved old_name,
  string b = 2;
  extensions 10 to
  int32 c = 3;
  option
  int32 d = 4;
  option deprecated =
  int32 e = 5;
}
`,
			check: func(t *testing.T, tr *syntax.Tree) {
				outer := slices.Collect(tr.View().Messages())[0]
				if got := collectFieldNames(outer); !slices.Equal(got, []string{"a", "b", "c", "d", "e"}) {
					t.Fatalf("fields = %v, want [a b c d e]", got)
				}
			},
		},
		{
			name: "proto2_default_value_incomplete_before_sibling_fields",
			src: `syntax = "proto2";
message Outer {
  optional MyEnum e = 1 [default =
  optional int32 y = 2;
  optional bool flag = 3 [default =
  optional string z = 4;
  reserved
  optional int32 w = 5;
}
`,
			check: func(t *testing.T, tr *syntax.Tree) {
				outer := slices.Collect(tr.View().Messages())[0]
				if got := collectFieldNames(outer); !slices.Equal(got, []string{"e", "y", "flag", "z", "w"}) {
					t.Fatalf("fields = %v, want [e y flag z w]", got)
				}
			},
		},
		{
			name: "oneof_and_extend_member_recovery_and_strict_braced_nesting",
			src: `edition = "2024";
export message Outer {
  oneof pick {
    string draft
    int32 bad_oo = 9 [(
    int32 ok_a = 1;
    export enum IllegalInner {
      ZERO = 0;
    }
    string ok_b = 2;
  }
}
extend Outer {
  string ext_draft
  int32 bad_ext = 99 [(
  int32 ext_ok = 100;
}
`,
			check: func(t *testing.T, tr *syntax.Tree) {
				outer := slices.Collect(tr.View().Messages())[0]
				oneofs := slices.Collect(outer.Oneofs())
				if len(oneofs) != 1 {
					t.Fatalf("oneofs = %d, want 1", len(oneofs))
				}
				var oneofFields []string
				for fd := range oneofs[0].Fields() {
					if nm, ok := fd.NameToken(); ok {
						oneofFields = append(oneofFields, nm.Text())
					}
				}
				if !slices.Contains(oneofFields, "ok_a") || !slices.Contains(oneofFields, "ok_b") {
					t.Fatalf("oneof fields = %v, want ok_a and ok_b", oneofFields)
				}
				exts := slices.Collect(tr.View().Extends())
				if len(exts) != 1 {
					t.Fatalf("extends = %d, want 1", len(exts))
				}
				var extFields []string
				for fd := range exts[0].Fields() {
					if nm, ok := fd.NameToken(); ok {
						extFields = append(extFields, nm.Text())
					}
				}
				if !slices.Contains(extFields, "ext_ok") {
					t.Fatalf("extend fields = %v, want ext_ok", extFields)
				}
			},
		},
		{
			name: "enum_unclosed_bracket_reserved_and_option_stubs",
			src: `edition = "2024";
export enum Status {
  ZERO = 0 [
  ONE = 1;
  TWO = 2 [
  NEG = -1 [deprecated = true];
  reserved
  THREE = 3;
  option deprecated =
  FOUR = 4;
  FIVE = 5
  SIX = 6;
}
`,
			check: func(t *testing.T, tr *syntax.Tree) {
				enums := slices.Collect(tr.View().Enums())
				if len(enums) != 1 {
					t.Fatalf("enums = %d, want 1", len(enums))
				}
				var vals []string
				for ev := range enums[0].Values() {
					if nm, ok := ev.NameToken(); ok {
						vals = append(vals, nm.Text())
					}
				}
				want := []string{"ZERO", "ONE", "TWO", "NEG", "THREE", "FOUR", "FIVE", "SIX"}
				if !slices.Equal(vals, want) {
					t.Fatalf("enum values = %v, want %v", vals, want)
				}
			},
		},
		{
			name: "service_and_method_incomplete_rpc_and_options",
			src: `syntax = "proto3";
service Api {
  rpc
  rpc First(A) returns (B);
  rpc Draft(
  rpc Second(A) returns (B);
  rpc DraftStream(stream
  rpc Third(A) returns (B)
  option (svc_opt) =
  rpc Fourth(A) returns (B) {
    option idempotency_level =
    option deprecated = true;
  }
}
`,
			check: func(t *testing.T, tr *syntax.Tree) {
				svcs := slices.Collect(tr.View().Services())
				if len(svcs) != 1 {
					t.Fatalf("services = %d, want 1", len(svcs))
				}
				var names []string
				var fourthOpts int
				for m := range svcs[0].Methods() {
					if nm, ok := m.NameToken(); ok {
						names = append(names, nm.Text())
						if nm.Text() == "Fourth" {
							fourthOpts = len(slices.Collect(m.Options()))
						}
					}
				}
				for _, want := range []string{"First", "Second", "Third", "Fourth"} {
					if !slices.Contains(names, want) {
						t.Fatalf("recovered methods = %v, missing %q", names, want)
					}
				}
				if fourthOpts != 2 {
					t.Fatalf("Fourth method options = %d, want 2 (1 partial + 1 complete)", fourthOpts)
				}
			},
		},
		{
			name: "deeply_qualified_sibling_field_after_unclosed_compact_option_paren",
			src: `syntax = "proto3";
message Outer {
  int32 broken = 1 [(
  .a.b.c.d.e.f.Msg survived = 2;
  int32 broken_deep = 3 [(
  .p1.p2.p3.p4.p5.p6.p7.p8.p9.p10.Msg deep_survived = 4 [
    (acme.v1.opt) = {
      [type.googleapis.com/acme.v1.Ext] { id: 7 }
    }
  ];
}
`,
			check: func(t *testing.T, tr *syntax.Tree) {
				outer := slices.Collect(tr.View().Messages())[0]
				fields := slices.Collect(outer.Fields())
				if len(fields) != 4 {
					t.Fatalf("fields = %d (%v), want 4", len(fields), collectFieldNames(outer))
				}
				if got := collectFieldNames(outer); !slices.Equal(got, []string{"broken", "survived", "broken_deep", "deep_survived"}) {
					t.Fatalf("field names = %v, want [broken survived broken_deep deep_survived]", got)
				}
				if tok, ok := fields[1].TagToken(); !ok || tok.Text() != "2" {
					t.Fatalf("survived tag = (%q, %v), want (\"2\", true)", tok.Text(), ok)
				}
				if tr1, ok := fields[1].TypeRef(); !ok || tr1.Text() != ".a.b.c.d.e.f.Msg" {
					t.Fatalf("survived type = %q, want .a.b.c.d.e.f.Msg", tr1.Text())
				}
				if tok, ok := fields[3].TagToken(); !ok || tok.Text() != "4" {
					t.Fatalf("deep_survived tag = (%q, %v), want (\"4\", true)", tok.Text(), ok)
				}
				if tr3, ok := fields[3].TypeRef(); !ok || tr3.Text() != ".p1.p2.p3.p4.p5.p6.p7.p8.p9.p10.Msg" {
					t.Fatalf("deep_survived type = %q, want .p1.p2.p3.p4.p5.p6.p7.p8.p9.p10.Msg", tr3.Text())
				}
			},
		},
		{
			name: "qualified_and_rooted_fields_after_broken_option_extend_and_map_prefixes",
			src: `syntax = "proto3";
message Outer {
  int32 x1 = 1 [(
  dep.v1.Payload y1 = 2;
  int32 x2 = 3 [(
  .dep.v1.Payload y2 = 4;
  int32 x3 = 5 [
  dep.v1.Payload y3 = 6;
  int32 x4 = 7 [
  .dep.v1.Payload y4 = 8;
  option
  dep.v1.Payload y5 = 10;
  option
  .dep.v1.Payload y6 = 12;
  option (
  dep.v1.Payload y7 = 14;
  option (
  .dep.v1.Payload y8 = 16;
  extend
  dep.v1.Payload y9 = 18;
  extend
  .dep.v1.Payload y10 = 20;
  extend a.
  dep.v1.Payload y11 = 22;
  extend a.
  .dep.v1.Payload y12 = 24;
  map<string,
  dep.v1.Payload y13 = 26;
  map<string,
  .dep.v1.Payload y14 = 28;
}
`,
			check: func(t *testing.T, tr *syntax.Tree) {
				outer := slices.Collect(tr.View().Messages())[0]
				fieldsByName := make(map[string]syntax.FieldDecl)
				for fd := range outer.Fields() {
					if nm, ok := fd.NameToken(); ok {
						fieldsByName[nm.Text()] = fd
					}
				}
				wantRecovered := []struct {
					name    string
					wantTyp string
					wantTag string
				}{
					{"y1", "dep.v1.Payload", "2"},
					{"y2", ".dep.v1.Payload", "4"},
					{"y3", "dep.v1.Payload", "6"},
					{"y4", ".dep.v1.Payload", "8"},
					{"y5", "dep.v1.Payload", "10"},
					{"y6", ".dep.v1.Payload", "12"},
					{"y7", "dep.v1.Payload", "14"},
					{"y8", ".dep.v1.Payload", "16"},
					{"y9", "dep.v1.Payload", "18"},
					{"y10", ".dep.v1.Payload", "20"},
					{"y11", "dep.v1.Payload", "22"},
					{"y12", ".dep.v1.Payload", "24"},
					{"y13", "dep.v1.Payload", "26"},
					{"y14", ".dep.v1.Payload", "28"},
				}
				for _, w := range wantRecovered {
					fd, ok := fieldsByName[w.name]
					if !ok {
						t.Fatalf("missing recovered FieldDecl %q (have %v)", w.name, collectFieldNames(outer))
					}
					typ, ok := fd.TypeRef()
					if !ok || typ.Text() != w.wantTyp {
						t.Fatalf("%s type = %q (ok=%v), want %q", w.name, typ.Text(), ok, w.wantTyp)
					}
					tagTok, ok := fd.TagToken()
					if !ok || tagTok.Text() != w.wantTag {
						t.Fatalf("%s tag = %q (ok=%v), want %q", w.name, tagTok.Text(), ok, w.wantTag)
					}
				}
			},
		},
		{
			name: "rooted_extend_preserved_after_broken_compact_option_and_package_dot",
			src: `syntax = "proto2";
package a.
extend .Target {
  optional int32 top_ext_field = 10;
}
message Outer {
  optional int32 x = 1 [bad
  extend .Target {
    optional int32 msg_ext_field = 11;
  }
}
`,
			check: func(t *testing.T, tr *syntax.Tree) {
				if len(slices.Collect(tr.View().Packages())) != 1 {
					t.Fatalf("packages = %d, want 1", len(slices.Collect(tr.View().Packages())))
				}
				topExts := slices.Collect(tr.View().Extends())
				if len(topExts) != 1 {
					t.Fatalf("top extends = %d, want 1", len(topExts))
				}
				if tgt, ok := topExts[0].Extendee(); !ok || tgt.Text() != ".Target" {
					t.Fatalf("top extend target = %q (ok=%v), want .Target", tgt.Text(), ok)
				}
				topExtFields := slices.Collect(topExts[0].Fields())
				if len(topExtFields) != 1 {
					t.Fatalf("top extend fields = %d, want 1", len(topExtFields))
				}
				if nm, ok := topExtFields[0].NameToken(); !ok || nm.Text() != "top_ext_field" {
					t.Fatalf("top extend field = %q, want top_ext_field", nm.Text())
				}

				msgs := slices.Collect(tr.View().Messages())
				if len(msgs) != 1 {
					t.Fatalf("messages = %d, want 1", len(msgs))
				}
				msgExts := slices.Collect(msgs[0].Extends())
				if len(msgExts) != 1 {
					t.Fatalf("message extends = %d, want 1", len(msgExts))
				}
				if tgt, ok := msgExts[0].Extendee(); !ok || tgt.Text() != ".Target" {
					t.Fatalf("message extend target = %q (ok=%v), want .Target", tgt.Text(), ok)
				}
				msgExtFields := slices.Collect(msgExts[0].Fields())
				if len(msgExtFields) != 1 {
					t.Fatalf("message extend fields = %d, want 1", len(msgExtFields))
				}
				if nm, ok := msgExtFields[0].NameToken(); !ok || nm.Text() != "msg_ext_field" {
					t.Fatalf("message extend field = %q, want msg_ext_field", nm.Text())
				}
			},
		},
		{
			name: "labeled_rooted_field_preserved_after_unclosed_compact_options",
			src: `syntax = "proto2";
message Outer {
  optional int32 x1 = 1 [(
  optional .pkg.Msg y1 = 2;
  optional int32 x2 = 3 [bad
  optional .pkg.Msg y2 = 4;
  optional int32 x3 = 5 [bad
  optional .a.b.c.d.e.f.Msg y3 = 6;
  repeated
  map<string, int32> survived_map = 30;
  optional
  option deprecated = true;
  optional
  option.Sub draft_f =
  message AfterDraft {
    optional int32 ok = 1;
  }
}
extend .Target {
  optional int32 e1 = 10 [(
  repeated .pkg.Msg e2 = 11;
  optional int32 e3 = 12 [bad
  optional .pkg.Msg e4 = 13;
}
`,
			check: func(t *testing.T, tr *syntax.Tree) {
				if hasCode(tr.Diagnostics(), syntax.CodeMapWithLabel) {
					t.Fatalf("unexpected CodeMapWithLabel when 'repeated' was on previous broken line: %v", tr.Diagnostics())
				}
				outer := slices.Collect(tr.View().Messages())[0]
				if got := collectFieldNames(outer); !slices.Equal(got, []string{"x1", "y1", "x2", "y2", "x3", "y3", "survived_map", "draft_f"}) {
					t.Fatalf("message fields = %v, want [x1 y1 x2 y2 x3 y3 survived_map draft_f]", got)
				}
				for fd := range outer.Fields() {
					nm, ok := fd.NameToken()
					if !ok {
						continue
					}
					switch nm.Text() {
					case "y1", "y2":
						typ, ok := fd.TypeRef()
						if !ok || typ.Text() != ".pkg.Msg" {
							t.Fatalf("%s type = %q, want .pkg.Msg", nm.Text(), typ.Text())
						}
					case "y3":
						typ, ok := fd.TypeRef()
						if !ok || typ.Text() != ".a.b.c.d.e.f.Msg" {
							t.Fatalf("y3 type = %q, want .a.b.c.d.e.f.Msg", typ.Text())
						}
					case "survived_map":
						if _, ok := fd.MapType(); !ok || fd.Label() != syntax.LabelNone {
							t.Fatalf("survived_map should be unlabeled MapType, label=%v", fd.Label())
						}
					}
				}
				if len(slices.Collect(outer.Options())) != 1 {
					t.Fatalf("outer message OptionDecls = %d, want 1 (option deprecated = true)", len(slices.Collect(outer.Options())))
				}
				if !slices.Equal(collectNestedMessageNames(outer), []string{"AfterDraft"}) {
					t.Fatalf("nested messages = %v, want [AfterDraft]", collectNestedMessageNames(outer))
				}
				exts := slices.Collect(tr.View().Extends())
				if len(exts) != 1 {
					t.Fatalf("extends = %d, want 1", len(exts))
				}
				var extNames []string
				for fd := range exts[0].Fields() {
					if nm, ok := fd.NameToken(); ok {
						extNames = append(extNames, nm.Text())
					}
				}
				if !slices.Equal(extNames, []string{"e1", "e2", "e3", "e4"}) {
					t.Fatalf("extend fields = %v, want [e1 e2 e3 e4]", extNames)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := []byte(tc.src)
			tr := syntax.Parse(raw, syntax.Options{File: tc.name + ".proto"})
			if !tr.HasProtoErrors() {
				t.Fatalf("expected HasProtoErrors() == true on broken input:\n%s", tc.src)
			}
			if !bytes.Equal(tr.Green().Bytes(), raw) {
				t.Fatalf("lossless byte roundtrip mismatch on %s", tc.name)
			}
			assertNoEmptyInteriorCSTNodesTB(t, tr.Root())
			tc.check(t, tr)
		})
	}
}

func TestValidMultilineNegativeControls(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		src  string
	}{
		{
			name: "proto2_multiline_fields_defaults_extensions_reserved_and_rpc",
			src: `syntax
  =
  "proto2"
  ;
package
  a
  .b;
import
  public
  "a.proto";
import
  weak
  "b.proto";
message
  M
{
  extensions
    1
    to
    max;
  reserved
    "foo",
    "bar";
  repeated
    string
    x
    =
    1
    [
      (a
        .b)
        .c =
        true,
      default =
        "ok"
    ];
  optional
    MyEnum
    e
    =
    2
    [
      default =
        ENUM_ZERO
    ];
  optional
    bool
    flag
    =
    3
    [
      default =
        true
    ];
  optional
    double
    inf_val
    =
    4
    [
      default =
        inf
    ];
  optional
    string
    oneof
    = 5;
  map<string,
    dep.v1.
    Payload>
    m = 6;
}
service
  Svc
{
  rpc
    Call
    (stream
      pkg.
      Req)
    returns
    (Resp);
}
`,
		},
		{
			name: "proto3_multiline_package_trailing_dot_and_aggregates",
			src: `syntax = "proto3";
package a.
  b;
import
  "dep.proto";
option
  (acme.v1.cfg)
  =
  {
    title:
      "part1 "
      'part2'
    [acme.v1.ext]:
      42
  };
message
  Box
{
  string
    oneof
    = 1;
  map<
    int32,
    .a.
    b.
    Box
  >
    items = 2 [
      (agg) = -{
        [acme.v1.ext]: 7
      }
    ];
}
`,
		},
		{
			name: "edition_2023_multiline_ident_reserved_and_extend",
			src: `edition = "2023";
package
  acme.
  v1;
message
  Target
{
  extensions
    10
    to
    100;
  reserved
    foo,
    bar;
  string
    oneof
    = 1;
}
extend
  .acme.
  v1.
  Target
{
  repeated
    string
    tags
    = 10;
}
`,
		},
		{
			name: "edition_2024_multiline_import_option_and_visibility",
			src: `edition = "2024";
package a
  .b;
import
  public
  "pub.proto";
import
  option
  "opt.proto";
export
  message
  M
{
  reserved
    foo,
    bar;
  repeated
    string
    x
    =
    1
    [
      (a
        .b)
        .c =
        true
    ];
  map<string,
    dep.v1.
    Payload>
    m = 2;
}
local
  enum
  E
{
  reserved
    -5
    to
    -1,
    10
    to
    max;
  ZERO
    =
    0;
}
`,
		},
		{
			name: "edition_2026_multiline_contextual_local_type_and_rpc",
			src: `edition = "2026";
package acme.
  v2;
import
  option
  "opt.proto";
local
  message
  local
{
  int32 id = 1;
}
export
  message
  Envelope
{
  repeated
    local
    items = 1;
  .acme.
    v2.
    local
    single = 2;
}
service
  Gateway
{
  rpc
    Call
    (stream
      acme.
      v2.
      Envelope)
    returns
    (Envelope);
}
`,
		},
		{
			name: "proto2_and_edition_2026_multiline_labeled_contextual_keyword_qualified_types",
			src: `syntax = "proto2";
message Holder {
  repeated
    local.Sub items = 1;
  optional
    option.Sub f = 2;
  repeated
    message.Sub f2 = 3;
  optional
    .pkg.Sub f3 = 4;
  repeated
    map map_msg = 5;
  optional
    option opt_msg = 6;
}
`,
		},
		{
			name: "edition_2026_multiline_repeated_local_option_and_message_qualified_types",
			src: `edition = "2026";
local message local {
  export message Sub {
    int32 id = 1;
  }
}
export message Holder {
  repeated
    local.Sub items = 1;
  repeated
    option.Sub opts = 2;
  repeated
    message.Sub msgs = 3;
}
`,
		},
		{
			name: "proto3_multiline_dotted_scalar_and_option_named_message_types",
			src: `syntax = "proto3";
package acme;
message string { int32 v = 1; }
message option { int32 v = 1; }
message Holder {
  .acme.
    string a = 1;
  acme.
    option b = 2;
  .
    string c = 3;
}
`,
		},
		{
			name: "edition_2023_multiline_dotted_label_keyword_package_segment_and_multipart_options",
			src: `edition = "2023";
package acme.optional;
option
  features.
  (pb.go).
  api_level = API_OPAQUE;
option (
  .acme.
  optional.
  file_ext
) = 1;
message Item {
  int32 id = 1;
}
message Holder {
  .acme.
    optional
    .Item x = 1 [
      a.
        b.
        c = 1
    ];
}
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := []byte(tc.src)
			tr := syntax.Parse(raw, syntax.Options{File: tc.name + ".proto"})
			if tr.HasErrors() || len(tr.Diagnostics()) != 0 {
				t.Fatalf("expected 0 diagnostics on valid multi-line .proto, got:\n%v\nsrc:\n%s", tr.Diagnostics(), tc.src)
			}
			if !bytes.Equal(tr.Green().Bytes(), raw) {
				t.Fatalf("lossless byte roundtrip mismatch on %s", tc.name)
			}
			assertNoEmptyInteriorCSTNodesTB(t, tr.Root())
		})
	}
}

func TestRapidDifferentialDraftInjectionPreservesDeclarations(t *testing.T) {
	t.Parallel()

	type modeSpec struct {
		hdr       string
		vis       string
		optLabel  string
		resNames  string
		allowOptI bool
	}
	modes := []modeSpec{
		{hdr: `syntax = "proto2";`, vis: "", optLabel: "optional ", resNames: `reserved "r_one", "r_two";`},
		{hdr: `syntax = "proto3";`, vis: "", optLabel: "", resNames: `reserved "r_one", "r_two";`},
		{hdr: `edition = "2023";`, vis: "", optLabel: "", resNames: `reserved r_one, r_two;`},
		{hdr: `edition = "2024";`, vis: "export ", optLabel: "", resNames: `reserved r_one, r_two;`, allowOptI: true},
		{hdr: `edition = "2026";`, vis: "export ", optLabel: "", resNames: `reserved r_one, r_two;`, allowOptI: true},
	}

	topDrafts := []string{
		"import",
		"import \"unterminated",
		"package",
		"package broken.",
		"option",
		"option java_package =",
		"option java_package = \"esc\\\"",
		"extend broken.",
		"message",
		"enum",
		"service",
	}
	msgDrafts := []string{
		"string draft_field",
		"repeated",
		"dep.v1.",
		"map<string,",
		"int32 bad_opt = 99 [(",
		"reserved",
		"option",
		"option deprecated =",
		"oneof",
	}
	oneofDrafts := []string{
		"string oneof_draft",
		"int32 oneof_eq =",
		"option (bad_oneof =",
	}
	enumDrafts := []string{
		"DRAFT_VAL",
		"DRAFT_EQ =",
		"DRAFT_OPT = 99 [",
		"reserved",
		"option deprecated =",
	}
	svcDrafts := []string{
		"rpc",
		"rpc Draft(",
		"rpc DraftStream(stream",
		"option (svc_draft) =",
	}

	rapid.Check(t, func(rt *rapid.T) {
		ms := rapid.SampledFrom(modes).Draw(rt, "mode")
		impCount := rapid.IntRange(1, 3).Draw(rt, "imp_count")
		msgCount := rapid.IntRange(1, 3).Draw(rt, "msg_count")
		injectTop := rapid.Bool().Draw(rt, "inject_top")
		injectMsg := rapid.Bool().Draw(rt, "inject_msg")
		injectOneof := rapid.Bool().Draw(rt, "inject_oneof")
		injectEnum := rapid.Bool().Draw(rt, "inject_enum")
		injectSvc := rapid.Bool().Draw(rt, "inject_svc")
		if !injectTop && !injectMsg && !injectOneof && !injectEnum && !injectSvc {
			injectMsg = true
		}

		topDraft := rapid.SampledFrom(topDrafts).Draw(rt, "top_draft")
		msgDraft := rapid.SampledFrom(msgDrafts).Draw(rt, "msg_draft")
		oneofDraft := rapid.SampledFrom(oneofDrafts).Draw(rt, "oneof_draft")
		enumDraft := rapid.SampledFrom(enumDrafts).Draw(rt, "enum_draft")
		svcDraft := rapid.SampledFrom(svcDrafts).Draw(rt, "svc_draft")

		buildFile := func(withDrafts bool) []byte {
			var sb strings.Builder
			sb.WriteString(ms.hdr + "\n")
			sb.WriteString("package acme.gen.v1;\n")
			for i := range impCount {
				if ms.allowOptI && i == impCount-1 && impCount > 1 {
					fmt.Fprintf(&sb, "import option \"dep_%d.proto\";\n", i)
				} else {
					fmt.Fprintf(&sb, "import \"dep_%d.proto\";\n", i)
				}
			}
			if withDrafts && injectTop {
				sb.WriteString(topDraft + "\n")
			}
			for i := range msgCount {
				fmt.Fprintf(&sb, "%smessage Msg%d {\n", ms.vis, i)
				fmt.Fprintf(&sb, "  %sint32 f_a = 1;\n", ms.optLabel)
				if withDrafts && injectMsg && i == 0 {
					sb.WriteString("  " + msgDraft + "\n")
				}
				sb.WriteString("  " + ms.resNames + "\n")
				fmt.Fprintf(&sb, "  %sstring f_b = 2;\n", ms.optLabel)
				fmt.Fprintf(&sb, "  %smessage Nested%d {\n    %sint32 id = 1;\n  }\n", ms.vis, i, ms.optLabel)
				sb.WriteString("  oneof pick {\n")
				if withDrafts && injectOneof && i == 0 {
					sb.WriteString("    " + oneofDraft + "\n")
				}
				sb.WriteString("    string branch_a = 3;\n")
				sb.WriteString("  }\n")
				sb.WriteString("}\n")
			}
			fmt.Fprintf(&sb, "%senum Kind {\n", ms.vis)
			sb.WriteString("  KIND_ZERO = 0;\n")
			if withDrafts && injectEnum {
				sb.WriteString("  " + enumDraft + "\n")
			}
			sb.WriteString("  KIND_ONE = 1;\n")
			sb.WriteString("}\n")

			sb.WriteString("service GenService {\n")
			if withDrafts && injectSvc {
				sb.WriteString("  " + svcDraft + "\n")
			}
			sb.WriteString("  rpc Execute(Msg0) returns (Msg0);\n")
			sb.WriteString("}\n")
			return []byte(sb.String())
		}

		cleanSrc := buildFile(false)
		brokenSrc := buildFile(true)

		cleanTree := syntax.Parse(cleanSrc, syntax.Options{File: "clean.proto"})
		if cleanTree.HasErrors() {
			rt.Fatalf("clean generated .proto failed to parse: %v\n%s", cleanTree.Diagnostics(), cleanSrc)
		}
		brokenTree := syntax.Parse(brokenSrc, syntax.Options{File: "broken.proto"})
		if !brokenTree.HasProtoErrors() {
			rt.Fatalf("broken generated .proto emitted zero outer errors:\n%s", brokenSrc)
		}
		if !bytes.Equal(brokenTree.Green().Bytes(), brokenSrc) {
			rt.Fatalf("lossless CST mismatch on broken generated .proto")
		}
		assertNoZeroChildrenInteriorNodes(rt, brokenTree.Root())

		// Every valid import, message, nested message, oneof, enum value, and RPC
		// from cleanTree must survive intact in brokenTree.
		for _, wantImp := range cleanTree.DeclaredImports() {
			if !slices.Contains(brokenTree.DeclaredImports(), wantImp) {
				rt.Fatalf("missing import %q in %v\n%s", wantImp, brokenTree.DeclaredImports(), brokenSrc)
			}
		}
		wantMsgs := collectMessageNames(cleanTree.View())
		gotMsgs := collectMessageNames(brokenTree.View())
		for _, wm := range wantMsgs {
			if !slices.Contains(gotMsgs, wm) {
				rt.Fatalf("missing top-level message %q in %v\n%s", wm, gotMsgs, brokenSrc)
			}
		}
		for m := range brokenTree.View().Messages() {
			nm, ok := m.NameToken()
			if !ok || !strings.HasPrefix(nm.Text(), "Msg") {
				continue
			}
			flds := collectFieldNames(m)
			if !slices.Contains(flds, "f_a") || !slices.Contains(flds, "f_b") {
				rt.Fatalf("message %s fields = %v, missing f_a or f_b\n%s", nm.Text(), flds, brokenSrc)
			}
			if len(collectNestedMessageNames(m)) == 0 {
				rt.Fatalf("message %s lost nested message\n%s", nm.Text(), brokenSrc)
			}
			oneofs := slices.Collect(m.Oneofs())
			if len(oneofs) == 0 {
				rt.Fatalf("message %s lost oneof\n%s", nm.Text(), brokenSrc)
			}
			var ooFields []string
			for fd := range oneofs[len(oneofs)-1].Fields() {
				if fn, ok := fd.NameToken(); ok {
					ooFields = append(ooFields, fn.Text())
				}
			}
			if !slices.Contains(ooFields, "branch_a") {
				rt.Fatalf("message %s oneof fields = %v, missing branch_a\n%s", nm.Text(), ooFields, brokenSrc)
			}
		}

		var enumVals []string
		for en := range brokenTree.View().Enums() {
			if nm, ok := en.NameToken(); ok && nm.Text() == "Kind" {
				for ev := range en.Values() {
					if vn, ok := ev.NameToken(); ok {
						enumVals = append(enumVals, vn.Text())
					}
				}
			}
		}
		if !slices.Contains(enumVals, "KIND_ZERO") || !slices.Contains(enumVals, "KIND_ONE") {
			rt.Fatalf("enum Kind values = %v, missing KIND_ZERO or KIND_ONE\n%s", enumVals, brokenSrc)
		}

		var rpcNames []string
		for svc := range brokenTree.View().Services() {
			if nm, ok := svc.NameToken(); ok && nm.Text() == "GenService" {
				for meth := range svc.Methods() {
					if mn, ok := meth.NameToken(); ok {
						rpcNames = append(rpcNames, mn.Text())
					}
				}
			}
		}
		if !slices.Contains(rpcNames, "Execute") {
			rt.Fatalf("service GenService methods = %v, missing Execute\n%s", rpcNames, brokenSrc)
		}
	})
}

func TestMultilineDottedChainLookaheadLinearScaling(t *testing.T) {
	const chainSegments = 5000

	t.Run("valid_multiline_package", func(t *testing.T) {
		raw := []byte("syntax = \"proto3\";\npackage\n" + strings.Repeat("a.\n", chainSegments) + "z;\n")
		tr := syntax.Parse(raw, syntax.Options{File: "pkg_chain.proto"})
		if tr.HasErrors() || len(tr.Diagnostics()) != 0 {
			t.Fatalf("unexpected diagnostics: %v", tr.Diagnostics())
		}
		if !bytes.Equal(tr.Green().Bytes(), raw) {
			t.Fatalf("lossless byte roundtrip mismatch")
		}
		assertNoEmptyInteriorCSTNodesTB(t, tr.Root())
		pkgs := slices.Collect(tr.View().Packages())
		if len(pkgs) != 1 {
			t.Fatalf("packages = %d, want 1", len(pkgs))
		}
		q, ok := pkgs[0].Name()
		if !ok {
			t.Fatalf("missing package QualifiedIdent")
		}
		if got := len(slices.Collect(q.Segments())); got != chainSegments+1 {
			t.Fatalf("package segments = %d, want %d", got, chainSegments+1)
		}
	})

	t.Run("valid_multiline_typeref", func(t *testing.T) {
		raw := []byte("syntax = \"proto3\";\nmessage M {\n  ." + strings.Repeat("a.\n", chainSegments) + "T x = 1;\n}\n")
		tr := syntax.Parse(raw, syntax.Options{File: "typeref_chain.proto"})
		if tr.HasErrors() || len(tr.Diagnostics()) != 0 {
			t.Fatalf("unexpected diagnostics: %v", tr.Diagnostics())
		}
		if !bytes.Equal(tr.Green().Bytes(), raw) {
			t.Fatalf("lossless byte roundtrip mismatch")
		}
		assertNoEmptyInteriorCSTNodesTB(t, tr.Root())
		msgs := slices.Collect(tr.View().Messages())
		if len(msgs) != 1 {
			t.Fatalf("messages = %d, want 1", len(msgs))
		}
		fields := slices.Collect(msgs[0].Fields())
		if len(fields) != 1 {
			t.Fatalf("fields = %d, want 1", len(fields))
		}
		trView, ok := fields[0].TypeRef()
		if !ok {
			t.Fatalf("missing field TypeRef")
		}
		q, ok := trView.Qualified()
		if !ok || !q.IsRootQualified() {
			t.Fatalf("expected root-qualified TypeRef")
		}
		if got := len(slices.Collect(q.Segments())); got != chainSegments+1 {
			t.Fatalf("typeref segments = %d, want %d", got, chainSegments+1)
		}
	})

	t.Run("valid_multiline_parenthesized_option_name", func(t *testing.T) {
		raw := []byte("syntax = \"proto3\";\noption (\n" + strings.Repeat("a.\n", chainSegments) + "z) = 1;\n")
		tr := syntax.Parse(raw, syntax.Options{File: "paren_opt_chain.proto"})
		if tr.HasErrors() || len(tr.Diagnostics()) != 0 {
			t.Fatalf("unexpected diagnostics: %v", tr.Diagnostics())
		}
		if !bytes.Equal(tr.Green().Bytes(), raw) {
			t.Fatalf("lossless byte roundtrip mismatch")
		}
		assertNoEmptyInteriorCSTNodesTB(t, tr.Root())
		opts := slices.Collect(tr.View().Options())
		if len(opts) != 1 {
			t.Fatalf("options = %d, want 1", len(opts))
		}
		optName, ok := opts[0].Name()
		if !ok {
			t.Fatalf("missing OptionName")
		}
		if got := len(slices.Collect(optName.Parts())); got != 1 {
			t.Fatalf("option parts = %d, want 1", got)
		}
	})

	t.Run("valid_multiline_bare_and_mixed_multipart_option_name", func(t *testing.T) {
		raw := []byte("syntax = \"proto3\";\noption\n" + strings.Repeat("a.\n", chainSegments) + "z = 1;\n")
		tr := syntax.Parse(raw, syntax.Options{File: "bare_opt_chain.proto"})
		if tr.HasErrors() || len(tr.Diagnostics()) != 0 {
			t.Fatalf("unexpected diagnostics: %v", tr.Diagnostics())
		}
		if !bytes.Equal(tr.Green().Bytes(), raw) {
			t.Fatalf("lossless byte roundtrip mismatch")
		}
		assertNoEmptyInteriorCSTNodesTB(t, tr.Root())
		opts := slices.Collect(tr.View().Options())
		if len(opts) != 1 {
			t.Fatalf("options = %d, want 1", len(opts))
		}
		optName, ok := opts[0].Name()
		if !ok {
			t.Fatalf("missing OptionName")
		}
		if got := len(slices.Collect(optName.Parts())); got != chainSegments+1 {
			t.Fatalf("option parts = %d, want %d", got, chainSegments+1)
		}

		mixedRaw := []byte(
			"syntax = \"proto3\";\noption\na.\n(\n" +
				strings.Repeat("b.\n", chainSegments/2) +
				"y).\n" +
				strings.Repeat("c.\n", chainSegments/2) +
				"(\nd.\ne).\nf = 1;\n",
		)
		mixedTree := syntax.Parse(mixedRaw, syntax.Options{File: "mixed_opt_chain.proto"})
		if mixedTree.HasErrors() || len(mixedTree.Diagnostics()) != 0 {
			t.Fatalf("unexpected mixed option diagnostics: %v", mixedTree.Diagnostics())
		}
		if !bytes.Equal(mixedTree.Green().Bytes(), mixedRaw) {
			t.Fatalf("lossless byte roundtrip mismatch on mixed option")
		}
		assertNoEmptyInteriorCSTNodesTB(t, mixedTree.Root())
	})

	t.Run("malformed_multiline_dotted_chain_inside_message", func(t *testing.T) {
		raw := []byte(
			"syntax = \"proto3\";\nmessage M {\n" +
				strings.Repeat("a.\n", chainSegments) +
				"}\nmessage Survived { int32 ok = 1; }\n",
		)
		tr := syntax.Parse(raw, syntax.Options{File: "malformed_chain.proto"})
		if !tr.HasProtoErrors() {
			t.Fatalf("expected HasProtoErrors() == true")
		}
		if !bytes.Equal(tr.Green().Bytes(), raw) {
			t.Fatalf("lossless byte roundtrip mismatch")
		}
		assertNoEmptyInteriorCSTNodesTB(t, tr.Root())
		if got := collectMessageNames(tr.View()); !slices.Equal(got, []string{"M", "Survived"}) {
			t.Fatalf("messages = %v, want [M Survived]", got)
		}
		msgs := slices.Collect(tr.View().Messages())
		if got := collectFieldNames(msgs[1]); !slices.Equal(got, []string{"ok"}) {
			t.Fatalf("Survived fields = %v, want [ok]", got)
		}
	})

	t.Run("sliding_window_recover_compact_options_zero_peek_heap_growth", func(t *testing.T) {
		raw := []byte(
			"syntax = \"proto3\";\nmessage M {\n  int32 x = 1 [\n" +
				strings.Repeat("    a\n", 2000) +
				"  ];\n}\n",
		)
		tr := syntax.Parse(raw, syntax.Options{File: "sliding_compact.proto"})
		if !tr.HasProtoErrors() {
			t.Fatalf("expected HasProtoErrors() == true")
		}
		if !bytes.Equal(tr.Green().Bytes(), raw) {
			t.Fatalf("lossless byte roundtrip mismatch")
		}
		assertNoEmptyInteriorCSTNodesTB(t, tr.Root())

		spillThenSlide := []byte(
			"syntax = \"proto3\";\nmessage M {\n  int32 x = 1 [\n    bad\n    " +
				strings.Repeat("p.", 20) + "q\n" +
				strings.Repeat("    a // comment\n", 2000) +
				"  ];\n  int32 survived = 2;\n}\n",
		)
		trSpill := syntax.Parse(spillThenSlide, syntax.Options{File: "spill_then_slide.proto"})
		if !trSpill.HasProtoErrors() {
			t.Fatalf("expected HasProtoErrors() == true on spill_then_slide")
		}
		if !bytes.Equal(trSpill.Green().Bytes(), spillThenSlide) {
			t.Fatalf("lossless byte roundtrip mismatch on spill_then_slide")
		}
		assertNoEmptyInteriorCSTNodesTB(t, trSpill.Root())
		msgs := slices.Collect(trSpill.View().Messages())
		if len(msgs) != 1 || !slices.Equal(collectFieldNames(msgs[0]), []string{"x", "survived"}) {
			t.Fatalf("fields = %v, want [x survived]", collectFieldNames(msgs[0]))
		}

		// Without in-place peekScratch compaction (and half-scratch heap release),
		// 2000 lines of 2-token sliding lookahead erode slice capacity every 3 tokens
		// and perform >650 heap allocations instead of staying inside peekScratch (<100).
		opts := syntax.Options{File: "sliding_allocs.proto"}
		slidingAllocs := testing.AllocsPerRun(5, func() {
			runtime.KeepAlive(syntax.Parse(raw, opts))
		})
		if slidingAllocs >= 150 {
			t.Fatalf("sliding-window Parse allocs = %.1f, want < 150 (peekScratch compaction regression)", slidingAllocs)
		}
		spillSlideAllocs := testing.AllocsPerRun(5, func() {
			runtime.KeepAlive(syntax.Parse(spillThenSlide, opts))
		})
		if spillSlideAllocs >= 150 {
			t.Fatalf("spill-then-slide Parse allocs = %.1f, want < 150 (heap-to-peekScratch compaction regression)", spillSlideAllocs)
		}
	})
}
