package syntax_test

import (
	"bytes"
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
