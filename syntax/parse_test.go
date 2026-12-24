package syntax_test

import (
	"bytes"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/internal/protogen"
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
	rt.Helper()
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
	type soupAtom struct {
		tok string
		sep string
	}
	atomGen := rapid.Custom(func(rt *rapid.T) soupAtom {
		return soupAtom{
			tok: rapid.SampledFrom(vocab).Draw(rt, "tok"),
			sep: rapid.SampledFrom(seps).Draw(rt, "sep"),
		}
	})
	soupGen := rapid.SliceOfN(atomGen, 0, 80)
	rapid.Check(t, func(rt *rapid.T) {
		atoms := soupGen.Draw(rt, "atoms")
		var sb strings.Builder
		for i, a := range atoms {
			if i > 0 {
				sb.WriteString(a.sep)
			}
			sb.WriteString(a.tok)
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
		{
			name: "leading_dot_fields_in_message_oneof_extend_and_rpc_after_unterminated_prefixes",
			src: `syntax = "proto3";
package a
.dep.v1.Payload bad_pkg_tail = 1;
message Outer {
  option (dep.v1.msg_opt_holder)
  .dep.v1.Payload y_opt_closed = 1;
  option (dep.v1
  .dep.v1.Payload y_opt_open = 2;
  option (.dep.v1
  .dep.v1.Payload y_opt_rooted_open = 3;
  option deprecated
  .dep.v1.Payload y_opt_bare = 4;
  option (dep.v1.msg_opt_holder).sub
  .dep.v1.Payload y_opt_sub = 5;
  option (dep.v1.msg_opt_holder)
  .= 1;
  int32 compact_closed = 6 [(dep.v1.field_opt)
  .dep.v1.Payload y_compact_closed = 7;
  int32 compact_open = 8 [(dep.v1
  .dep.v1.Payload y_compact_open = 9;
  map<string, dep.v1
  .dep.v1.Payload y_map_val = 10;
  map<dep.v1
  .dep.v1.Payload y_map_key = 11;
  extend .dep.v1
  .dep.v1.Payload y_extend = 12;
  dep.v1.Payload
  int32 y_after_type_stub = 13;
  oneof choice {
    option (dep.v1.oneof_opt)
    .dep.v1.Payload oo_closed = 14;
    option (dep.v1
    .dep.v1.Payload oo_open = 15;
    option (dep.v1.oneof_opt)
    .dep.v1.Payload oo_neg = -16;
    option (dep.v1.oneof_opt)
    .dep.v1.Payload oo_bare
  }
}
service Svc {
  rpc Draft(dep.v1
  .bad_rpc;
  rpc Live(.a
    .Req) returns (.a
    .Resp);
}
`,
			check: func(t *testing.T, tr *syntax.Tree) {
				pkgs := slices.Collect(tr.View().Packages())
				if len(pkgs) != 1 {
					t.Fatalf("packages = %d, want 1", len(pkgs))
				}
				if pkgName, ok := pkgs[0].Name(); !ok || pkgName.Text() != "a" {
					t.Fatalf("package name = %q (ok=%v), want \"a\"", pkgName.Text(), ok)
				}

				msgs := slices.Collect(tr.View().Messages())
				if len(msgs) != 1 {
					t.Fatalf("messages = %d, want 1", len(msgs))
				}
				outer := msgs[0]

				opts := slices.Collect(outer.Options())
				if len(opts) != 6 {
					t.Fatalf("message options = %d, want 6", len(opts))
				}
				wantOptNames := []string{
					"(dep.v1.msg_opt_holder)",
					"(dep.v1)",
					"(.dep.v1)",
					"deprecated",
					"(dep.v1.msg_opt_holder).sub",
					"(dep.v1.msg_opt_holder)",
				}
				for i, wantName := range wantOptNames {
					var gotName string
					if nm, ok := opts[i].Name(); ok {
						gotName = nm.Canonical()
					} else if partNode, okPart := opts[i].Node().FirstChildNode(cst.KindOptionNamePart); okPart {
						part, _ := syntax.CastOptionNamePart(partNode)
						gotName = "(" + part.Text() + ")"
					}
					if gotName != wantName {
						t.Fatalf("opts[%d] name = %q, want %q", i, gotName, wantName)
					}
					if lastTok, okTok := opts[i].Node().LastToken(); okTok && lastTok.Text() == "." {
						t.Fatalf("opts[%d] OptionDecl swallowed trailing dot token: %q", i, lastTok.Text())
					}
				}

				msgExts := slices.Collect(outer.Extends())
				if len(msgExts) != 1 {
					t.Fatalf("message extends = %d, want 1", len(msgExts))
				}
				if extTgt, ok := msgExts[0].Extendee(); !ok || extTgt.Text() != ".dep.v1" {
					t.Fatalf("message extend target = %q (ok=%v), want \".dep.v1\"", extTgt.Text(), ok)
				}

				fieldsByName := make(map[string]syntax.FieldDecl)
				var unnamedStubTypes []string
				var mapValStubTypes, mapKeyStubTypes []string
				for fd := range outer.Fields() {
					if mt, isMap := fd.MapType(); isMap {
						if vt, ok := mt.ValueType(); ok {
							mapValStubTypes = append(mapValStubTypes, vt.Text())
						} else if kt, ok := mt.KeyType(); ok {
							mapKeyStubTypes = append(mapKeyStubTypes, kt.Text())
						}
						continue
					}
					if nm, ok := fd.NameToken(); ok {
						fieldsByName[nm.Text()] = fd
					} else if typ, ok := fd.TypeRef(); ok {
						unnamedStubTypes = append(unnamedStubTypes, typ.Text())
					}
				}
				if !slices.Equal(mapValStubTypes, []string{"dep.v1"}) {
					t.Fatalf("map value stub types = %v, want [dep.v1]", mapValStubTypes)
				}
				if !slices.Equal(mapKeyStubTypes, []string{"dep.v1"}) {
					t.Fatalf("map key stub types = %v, want [dep.v1]", mapKeyStubTypes)
				}
				if !slices.Equal(unnamedStubTypes, []string{"dep.v1.Payload"}) {
					t.Fatalf("unnamed field stub types = %v, want [dep.v1.Payload]", unnamedStubTypes)
				}

				for _, want := range []struct {
					name string
					typ  string
					tag  string
				}{
					{"y_opt_closed", ".dep.v1.Payload", "1"},
					{"y_opt_open", ".dep.v1.Payload", "2"},
					{"y_opt_rooted_open", ".dep.v1.Payload", "3"},
					{"y_opt_bare", ".dep.v1.Payload", "4"},
					{"y_opt_sub", ".dep.v1.Payload", "5"},
					{"y_compact_closed", ".dep.v1.Payload", "7"},
					{"y_compact_open", ".dep.v1.Payload", "9"},
					{"y_map_val", ".dep.v1.Payload", "10"},
					{"y_map_key", ".dep.v1.Payload", "11"},
					{"y_extend", ".dep.v1.Payload", "12"},
					{"y_after_type_stub", "int32", "13"},
				} {
					fd, ok := fieldsByName[want.name]
					if !ok || fd.Node().Kind() != cst.KindFieldDecl {
						t.Fatalf("missing message KindFieldDecl %q (have %v)", want.name, collectFieldNames(outer))
					}
					if typ, ok := fd.TypeRef(); !ok || typ.Text() != want.typ {
						t.Fatalf("%s type = %q (ok=%v), want %q", want.name, typ.Text(), ok, want.typ)
					}
					if tok, ok := fd.TagToken(); !ok || tok.Text() != want.tag {
						t.Fatalf("%s tag = %q (ok=%v), want %q", want.name, tok.Text(), ok, want.tag)
					}
				}

				oneofs := slices.Collect(outer.Oneofs())
				if len(oneofs) != 1 {
					t.Fatalf("oneofs = %d, want 1", len(oneofs))
				}
				oneofFields := make(map[string]syntax.FieldDecl)
				for fd := range oneofs[0].Fields() {
					if fd.Node().Kind() != cst.KindFieldDecl {
						t.Fatalf("oneof child kind = %v, want KindFieldDecl", fd.Node().Kind())
					}
					if nm, ok := fd.NameToken(); ok {
						oneofFields[nm.Text()] = fd
					}
				}
				for _, ooName := range []string{"oo_closed", "oo_open", "oo_neg", "oo_bare"} {
					fd, ok := oneofFields[ooName]
					if !ok {
						t.Fatalf("missing oneof KindFieldDecl %q (have %v)", ooName, oneofFields)
					}
					if typ, ok := fd.TypeRef(); !ok || typ.Text() != ".dep.v1.Payload" {
						t.Fatalf("oneof %s type = %q (ok=%v), want .dep.v1.Payload", ooName, typ.Text(), ok)
					}
				}
				if tok, ok := oneofFields["oo_closed"].TagToken(); !ok || tok.Text() != "14" {
					t.Fatalf("oo_closed tag = %q (ok=%v), want 14", tok.Text(), ok)
				}
				if tok, ok := oneofFields["oo_open"].TagToken(); !ok || tok.Text() != "15" {
					t.Fatalf("oo_open tag = %q (ok=%v), want 15", tok.Text(), ok)
				}

				svcs := slices.Collect(tr.View().Services())
				if len(svcs) != 1 {
					t.Fatalf("services = %d, want 1", len(svcs))
				}
				methods := slices.Collect(svcs[0].Methods())
				if len(methods) != 2 {
					t.Fatalf("methods = %d, want 2", len(methods))
				}
				if in0, ok := methods[0].Input(); !ok {
					t.Fatal("missing Draft input MethodType")
				} else if tr0, ok := in0.TypeRef(); !ok || tr0.Text() != "dep.v1" {
					t.Fatalf("Draft input type = %q (ok=%v), want \"dep.v1\"", tr0.Text(), ok)
				}
				if in1, ok := methods[1].Input(); !ok {
					t.Fatal("missing Live input MethodType")
				} else if tr1, ok := in1.TypeRef(); !ok || tr1.Text() != ".a.Req" {
					t.Fatalf("Live input type = %q (ok=%v), want \".a.Req\"", tr1.Text(), ok)
				}
				if out1, ok := methods[1].Output(); !ok {
					t.Fatal("missing Live output MethodType")
				} else if trOut1, ok := out1.TypeRef(); !ok || trOut1.Text() != ".a.Resp" {
					t.Fatalf("Live output type = %q (ok=%v), want \".a.Resp\"", trOut1.Text(), ok)
				}
			},
		},
		{
			name: "package_same_line_dotted_segments_preserved_before_trailing_garbage",
			src:  "syntax = \"proto3\";\npackage a.b extra_tok;\nmessage M { int32 id = 1; }\n",
			check: func(t *testing.T, tr *syntax.Tree) {
				pkgs := slices.Collect(tr.View().Packages())
				if len(pkgs) != 1 {
					t.Fatalf("packages = %d, want 1", len(pkgs))
				}
				if nm, ok := pkgs[0].Name(); !ok || nm.Text() != "a.b" {
					t.Fatalf("package name = %q (ok=%v), want \"a.b\"", nm.Text(), ok)
				}
				if !slices.Equal(collectMessageNames(tr.View()), []string{"M"}) {
					t.Fatalf("messages = %v, want [M]", collectMessageNames(tr.View()))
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
		{
			name: "leading_dot_multiline_package_option_extend_map_field_and_rpc_continuations",
			src: `syntax = "proto2";
package a
.b;
option (a
.b)
.c = 1;
option (.a
.b)
.(c
.d) = "ok";
message B {
  extensions 100 to 110;
  map<string, .a
  .B> m = 1;
  repeated .a
  .B f = 2 [(a
  .b)
  .c = 1];
  oneof pick {
    .a
    .B oo_item = 3;
  }
}
extend .a
.B {
  optional int32 ext_x = 100;
}
service Svc {
  rpc Call(.a
  .B) returns (.a
  .B);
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

	draftCfg := protogen.DefaultDraftConfig()
	draftGen := protogen.SpliceDraftFaults(draftCfg)

	rapid.Check(t, func(rt *rapid.T) {
		draft := draftGen.Draw(rt, "draft")
		cleanSrc := []byte(draft.CleanSource)
		brokenSrc := []byte(draft.BrokenSource)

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

		// Every valid import, top-level message, nested message, field, oneof
		// branch, enum value, and service RPC from cleanTree must survive intact
		// in brokenTree.
		for _, wantImp := range cleanTree.DeclaredImports() {
			if !slices.Contains(brokenTree.DeclaredImports(), wantImp) {
				rt.Fatalf("missing import %q in %v\n%s", wantImp, brokenTree.DeclaredImports(), brokenSrc)
			}
		}

		brokenMsgs := make(map[string]syntax.MessageDecl)
		for bm := range brokenTree.View().Messages() {
			if nm, ok := bm.NameToken(); ok {
				brokenMsgs[nm.Text()] = bm
			}
		}
		for cm := range cleanTree.View().Messages() {
			nm, ok := cm.NameToken()
			if !ok {
				continue
			}
			bm, found := brokenMsgs[nm.Text()]
			if !found {
				rt.Fatalf("missing top-level message %q in broken tree\n%s", nm.Text(), brokenSrc)
			}
			gotFields := collectFieldNames(bm)
			for _, wf := range collectFieldNames(cm) {
				if !slices.Contains(gotFields, wf) {
					rt.Fatalf("message %s fields = %v, missing %q\n%s", nm.Text(), gotFields, wf, brokenSrc)
				}
			}
			gotNested := collectNestedMessageNames(bm)
			for _, wn := range collectNestedMessageNames(cm) {
				if !slices.Contains(gotNested, wn) {
					rt.Fatalf("message %s nested messages = %v, missing %q\n%s", nm.Text(), gotNested, wn, brokenSrc)
				}
			}
			var gotOneofBranches []string
			for boo := range bm.Oneofs() {
				for bfd := range boo.Fields() {
					if fn, ok := bfd.NameToken(); ok {
						gotOneofBranches = append(gotOneofBranches, fn.Text())
					}
				}
			}
			for coo := range cm.Oneofs() {
				for cfd := range coo.Fields() {
					if fn, ok := cfd.NameToken(); ok && !slices.Contains(gotOneofBranches, fn.Text()) {
						rt.Fatalf("message %s oneof branches = %v, missing %q\n%s", nm.Text(), gotOneofBranches, fn.Text(), brokenSrc)
					}
				}
			}
		}

		brokenEnums := make(map[string][]string)
		for ben := range brokenTree.View().Enums() {
			if nm, ok := ben.NameToken(); ok {
				var vals []string
				for bev := range ben.Values() {
					if vn, ok := bev.NameToken(); ok {
						vals = append(vals, vn.Text())
					}
				}
				brokenEnums[nm.Text()] = vals
			}
		}
		for cen := range cleanTree.View().Enums() {
			nm, ok := cen.NameToken()
			if !ok {
				continue
			}
			gotVals, found := brokenEnums[nm.Text()]
			if !found {
				rt.Fatalf("missing top-level enum %q in broken tree\n%s", nm.Text(), brokenSrc)
			}
			for cev := range cen.Values() {
				if vn, ok := cev.NameToken(); ok && !slices.Contains(gotVals, vn.Text()) {
					rt.Fatalf("enum %s values = %v, missing %q\n%s", nm.Text(), gotVals, vn.Text(), brokenSrc)
				}
			}
		}

		brokenSvcs := make(map[string][]string)
		for bsvc := range brokenTree.View().Services() {
			if nm, ok := bsvc.NameToken(); ok {
				var methods []string
				for bm := range bsvc.Methods() {
					if mn, ok := bm.NameToken(); ok {
						methods = append(methods, mn.Text())
					}
				}
				brokenSvcs[nm.Text()] = methods
			}
		}
		for csvc := range cleanTree.View().Services() {
			nm, ok := csvc.NameToken()
			if !ok {
				continue
			}
			gotMethods, found := brokenSvcs[nm.Text()]
			if !found {
				rt.Fatalf("missing service %q in broken tree\n%s", nm.Text(), brokenSrc)
			}
			for cmeth := range csvc.Methods() {
				if mn, ok := cmeth.NameToken(); ok && !slices.Contains(gotMethods, mn.Text()) {
					rt.Fatalf("service %s methods = %v, missing %q\n%s", nm.Text(), gotMethods, mn.Text(), brokenSrc)
				}
			}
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

		leadingDotRaw := []byte("syntax = \"proto3\";\noption a" + strings.Repeat("\n.a", chainSegments) + " = 1;\n")
		leadingDotTree := syntax.Parse(leadingDotRaw, syntax.Options{File: "leading_dot_opt_chain.proto"})
		if leadingDotTree.HasErrors() || len(leadingDotTree.Diagnostics()) != 0 {
			t.Fatalf("unexpected leading-dot option diagnostics: %v", leadingDotTree.Diagnostics())
		}
		if !bytes.Equal(leadingDotTree.Green().Bytes(), leadingDotRaw) {
			t.Fatalf("lossless byte roundtrip mismatch on leading-dot option")
		}
		assertNoEmptyInteriorCSTNodesTB(t, leadingDotTree.Root())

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

func TestAngleAggregateOptionColonFieldRecovery(t *testing.T) {
	t.Parallel()

	t.Run("file_and_message_option_angle_colon_fields_do_not_split", func(t *testing.T) {
		raw := []byte(
			"edition = \"2024\";\n" +
				"package acme.v1;\n" +
				"option (foo) = <\n" +
				"  string: \"hello\"\n" +
				"  option: 1\n" +
				"  reserved: 1\n" +
				">;\n" +
				"export message M {\n" +
				"  int32 a = 1;\n" +
				"  option (bar) = <\n" +
				"    string: \"hello\"\n" +
				"    option: 1\n" +
				"    reserved: 1\n" +
				"    enum: 1\n" +
				"  >;\n" +
				"  int32 b = 2;\n" +
				"}\n",
		)
		tr := syntax.Parse(raw, syntax.Options{File: "angle_opt.proto"})
		if !tr.HasProtoErrors() {
			t.Fatal("expected HasProtoErrors() == true on top-level angle option value")
		}
		if !bytes.Equal(tr.Green().Bytes(), raw) {
			t.Fatal("lossless byte roundtrip mismatch")
		}
		assertNoEmptyInteriorCSTNodesTB(t, tr.Root())

		fileOpts := slices.Collect(tr.View().Options())
		if len(fileOpts) != 1 {
			t.Fatalf("file options = %d, want 1", len(fileOpts))
		}
		msgs := slices.Collect(tr.View().Messages())
		if len(msgs) != 1 {
			t.Fatalf("messages = %d, want 1", len(msgs))
		}
		if got := collectFieldNames(msgs[0]); !slices.Equal(got, []string{"a", "b"}) {
			t.Fatalf("M fields = %v, want [a b]", got)
		}
		if got := len(slices.Collect(msgs[0].Options())); got != 1 {
			t.Fatalf("M options = %d, want 1", got)
		}
		if got := len(slices.Collect(msgs[0].Reserveds())); got != 0 {
			t.Fatalf("M reserved = %d, want 0", got)
		}
		if got := len(slices.Collect(msgs[0].Enums())); got != 0 {
			t.Fatalf("M enums = %d, want 0", got)
		}
	})

	t.Run("compact_options_angle_colon_fields_do_not_escape", func(t *testing.T) {
		raw := []byte(
			"edition = \"2024\";\n" +
				"export message M {\n" +
				"  int32 a = 1 [(foo) = <\n" +
				"    string: \"hello\"\n" +
				"    option: 1\n" +
				"    message: \"x\"\n" +
				"    reserved: 1\n" +
				"    enum: 1\n" +
				"  >];\n" +
				"  int32 b = 2;\n" +
				"}\n",
		)
		tr := syntax.Parse(raw, syntax.Options{File: "compact_angle_opt.proto"})
		if !tr.HasProtoErrors() {
			t.Fatal("expected HasProtoErrors() == true on compact angle option value")
		}
		if !bytes.Equal(tr.Green().Bytes(), raw) {
			t.Fatal("lossless byte roundtrip mismatch")
		}
		assertNoEmptyInteriorCSTNodesTB(t, tr.Root())

		msgs := slices.Collect(tr.View().Messages())
		if len(msgs) != 1 {
			t.Fatalf("messages = %d, want 1", len(msgs))
		}
		if got := collectFieldNames(msgs[0]); !slices.Equal(got, []string{"a", "b"}) {
			t.Fatalf("M fields = %v, want [a b]", got)
		}
		fields := slices.Collect(msgs[0].Fields())
		co, hasCO := fields[0].Options()
		if !hasCO {
			t.Fatal("field 'a' missing CompactOptions")
		}
		if _, hasRB := co.RBrack(); !hasRB {
			t.Fatal("field 'a' CompactOptions prematurely escaped before closing ']'")
		}
		if got := len(slices.Collect(msgs[0].Options())); got != 0 {
			t.Fatalf("M options = %d, want 0", got)
		}
		if got := len(slices.Collect(msgs[0].Messages())); got != 0 {
			t.Fatalf("M nested messages = %d, want 0", got)
		}
		if got := len(slices.Collect(msgs[0].Reserveds())); got != 0 {
			t.Fatalf("M reserved = %d, want 0", got)
		}
		if got := len(slices.Collect(msgs[0].Enums())); got != 0 {
			t.Fatalf("M enums = %d, want 0", got)
		}
	})

	t.Run("enum_service_method_oneof_extend_colon_fields_do_not_split", func(t *testing.T) {
		raw := []byte(
			"syntax = \"proto2\";\n" +
				"enum E {\n" +
				"  ZERO = 0 [(foo) = <\n" +
				"    option: 1\n" +
				"    reserved: 1\n" +
				"  >];\n" +
				"  option (eopt) = <\n" +
				"    option: 1\n" +
				"    reserved: 1\n" +
				"  >;\n" +
				"  ONE = 1;\n" +
				"}\n" +
				"message Target { extensions 1 to 100; }\n" +
				"message Holder {\n" +
				"  oneof u {\n" +
				"    option (uopt) = <\n" +
				"      option: 1\n" +
				"      string: \"x\"\n" +
				"    >;\n" +
				"    int32 pick = 1 [(fopt) = <\n" +
				"      option: 1\n" +
				"    >];\n" +
				"  }\n" +
				"}\n" +
				"extend Target {\n" +
				"  optional int32 ext_a = 10 [(fopt) = <\n" +
				"    optional: 1\n" +
				"    repeated: 2\n" +
				"  >];\n" +
				"  optional int32 ext_b = 11;\n" +
				"}\n" +
				"service S {\n" +
				"  option (sopt) = <\n" +
				"    rpc: 1\n" +
				"    option: 2\n" +
				"  >;\n" +
				"  rpc Call(Target) returns (Target) {\n" +
				"    option (mopt) = <\n" +
				"      option: 1\n" +
				"    >;\n" +
				"  }\n" +
				"}\n",
		)
		tr := syntax.Parse(raw, syntax.Options{File: "all_scopes_angle.proto"})
		if !tr.HasProtoErrors() {
			t.Fatal("expected HasProtoErrors() == true")
		}
		if !bytes.Equal(tr.Green().Bytes(), raw) {
			t.Fatal("lossless byte roundtrip mismatch")
		}
		assertNoEmptyInteriorCSTNodesTB(t, tr.Root())

		enums := slices.Collect(tr.View().Enums())
		if len(enums) != 1 || len(slices.Collect(enums[0].Options())) != 1 || len(slices.Collect(enums[0].Reserveds())) != 0 || len(slices.Collect(enums[0].Values())) != 2 {
			t.Fatalf("unexpected enum recovery counts: opts=%d reserved=%d vals=%d",
				len(slices.Collect(enums[0].Options())), len(slices.Collect(enums[0].Reserveds())), len(slices.Collect(enums[0].Values())))
		}
		svcs := slices.Collect(tr.View().Services())
		if len(svcs) != 1 || len(slices.Collect(svcs[0].Options())) != 1 || len(slices.Collect(svcs[0].Methods())) != 1 {
			t.Fatalf("unexpected service recovery counts: opts=%d methods=%d",
				len(slices.Collect(svcs[0].Options())), len(slices.Collect(svcs[0].Methods())))
		}
		methods := slices.Collect(svcs[0].Methods())
		if got := len(slices.Collect(methods[0].Options())); got != 1 {
			t.Fatalf("method options = %d, want 1", got)
		}
		exts := slices.Collect(tr.View().Extends())
		if len(exts) != 1 || len(slices.Collect(exts[0].Fields())) != 2 {
			t.Fatalf("extend fields = %d, want 2", len(slices.Collect(exts[0].Fields())))
		}
	})

	t.Run("real_next_declaration_without_colon_still_recovers", func(t *testing.T) {
		raw := []byte(
			"edition = \"2024\";\n" +
				"export message M {\n" +
				"  option (foo) = <\n" +
				"  int32 a = 1 [\n" +
				"    (bar) = <\n" +
				"  int32 b = 2;\n" +
				"}\n",
		)
		tr := syntax.Parse(raw, syntax.Options{File: "escape_angle.proto"})
		if !bytes.Equal(tr.Green().Bytes(), raw) {
			t.Fatal("lossless byte roundtrip mismatch")
		}
		msgs := slices.Collect(tr.View().Messages())
		if len(msgs) != 1 || !slices.Equal(collectFieldNames(msgs[0]), []string{"a", "b"}) {
			t.Fatalf("M fields = %v, want [a b]", collectFieldNames(msgs[0]))
		}
	})

	t.Run("nested_brace_one_token_stubs_and_textformat_lookalikes_stay_in_single_option_node", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			src           string
			wantFileOpts  int
			wantMsgOpts   int
			wantMsgFields []string
			wantEnumOpts  int
			wantEnumVals  int
			wantSvcOpts   int
			wantMethods   int
			wantMethOpts  int
		}{
			{
				name: "all_scopes_brace_then_stub_before_close_angle",
				src: "edition = \"2024\";\n" +
					"package acme.v1;\n" +
					"option (file_box) = <\n  sub: { count: 1; inner: > }\n  message\n>;\n" +
					"export message M {\n" +
					"  int32 a = 1;\n" +
					"  option (msg_box) = <\n    sub: { count: 1 }\n    mes\n  >;\n" +
					"  oneof u {\n" +
					"    option (oneof_box) = <\n      sub: { count: 1 }\n      option\n    >;\n" +
					"    int32 pick = 2;\n" +
					"  }\n" +
					"}\n" +
					"export enum E {\n" +
					"  ZERO = 0;\n" +
					"  option (enum_box) = <\n    sub: { count: 1 }\n    res\n  >;\n" +
					"}\n" +
					"service Svc {\n" +
					"  option (svc_box) = <\n    sub: { count: 1 }\n    rpc\n  >;\n" +
					"  rpc Call(M) returns (M) {\n" +
					"    option (meth_box) = <\n      sub: { count: 1 }\n      option\n    >;\n" +
					"  }\n" +
					"}\n",
				wantFileOpts:  1,
				wantMsgOpts:   1,
				wantMsgFields: []string{"a"},
				wantEnumOpts:  1,
				wantEnumVals:  1,
				wantSvcOpts:   1,
				wantMethods:   1,
				wantMethOpts:  1,
			},
			{
				name: "brace_then_stub_then_colon_field_and_nested_angles_and_lookalikes",
				src: "edition = \"2024\";\n" +
					"option (top_box) = <\n  stray_brace: }\n  message\n  count: 2\n  export\n  message: \"hi\"\n  import public: 1\n  extend Target: 1\n  foo bar\n  .leading.dot x = 1\n>;\n" +
					"export message M {\n" +
					"  int32 a = 1;\n" +
					"  option (msg_box) = <\n" +
					"    sub: { count: 1 }\n" +
					"    mes\n" +
					"    count: 2\n" +
					"    message\n" +
					"    sub { count: 1 }\n" +
					"    inner: <\n" +
					"      sub: { count: 1 }\n" +
					"      mes\n" +
					"    >\n" +
					"    map < count: 1 >\n" +
					"    optional\n" +
					"    count: 3\n" +
					"    export\n" +
					"    message: \"hi\"\n" +
					"    local\n" +
					"    enum: \"lo\"\n" +
					"    export message: \"inline\"\n" +
					"    reserved foo: 1\n" +
					"    optional group: 1\n" +
					"    option foo: 1\n" +
					"    message Sub: 1\n" +
					"    extensions: 10\n" +
					"    [ext.key]: 1\n" +
					"    a.b\n" +
					"    c\n" +
					"    string b\n" +
					"  >;\n" +
					"  int32 after = 2;\n" +
					"}\n",
				wantFileOpts:  1,
				wantMsgOpts:   1,
				wantMsgFields: []string{"a", "after"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw := []byte(tc.src)
				tr := syntax.Parse(raw, syntax.Options{File: "angle_unified.proto"})
				if !tr.HasProtoErrors() {
					t.Fatal("expected HasProtoErrors() == true")
				}
				if !bytes.Equal(tr.Green().Bytes(), raw) {
					t.Fatal("lossless byte roundtrip mismatch")
				}
				assertNoEmptyInteriorCSTNodesTB(t, tr.Root())

				v := tr.View()
				fileOpts := slices.Collect(v.Options())
				if len(fileOpts) != tc.wantFileOpts {
					t.Fatalf("file options = %d, want %d", len(fileOpts), tc.wantFileOpts)
				}
				for _, fo := range fileOpts {
					if _, hasVal := fo.ValueElement(); hasVal {
						t.Fatal("recovered angle OptionDecl unexpectedly exposed non-empty ValueElement")
					}
					if _, hasSemi := fo.Semicolon(); !hasSemi {
						t.Fatal("closed angle OptionDecl missing Semicolon token")
					}
				}
				msgs := slices.Collect(v.Messages())
				if len(msgs) != 1 {
					t.Fatalf("messages = %d, want 1", len(msgs))
				}
				if got := len(slices.Collect(msgs[0].Options())); got != tc.wantMsgOpts {
					t.Fatalf("M options = %d, want %d", got, tc.wantMsgOpts)
				}
				if got := collectFieldNames(msgs[0]); !slices.Equal(got, tc.wantMsgFields) {
					t.Fatalf("M fields = %v, want %v", got, tc.wantMsgFields)
				}
				if len(slices.Collect(msgs[0].Messages())) != 0 || len(slices.Collect(msgs[0].Enums())) != 0 || len(slices.Collect(msgs[0].Reserveds())) != 0 {
					t.Fatalf("unexpected inner decls in M: msgs=%d enums=%d res=%d",
						len(slices.Collect(msgs[0].Messages())), len(slices.Collect(msgs[0].Enums())), len(slices.Collect(msgs[0].Reserveds())))
				}
				enums := slices.Collect(v.Enums())
				if tc.wantEnumOpts > 0 {
					if len(enums) != 1 || len(slices.Collect(enums[0].Options())) != tc.wantEnumOpts || len(slices.Collect(enums[0].Values())) != tc.wantEnumVals {
						t.Fatalf("enum E mismatch: len=%d opts=%d vals=%d",
							len(enums), len(slices.Collect(enums[0].Options())), len(slices.Collect(enums[0].Values())))
					}
					if len(slices.Collect(enums[0].Reserveds())) != 0 {
						t.Fatalf("enum E unexpected reserved count = %d", len(slices.Collect(enums[0].Reserveds())))
					}
				}
				svcs := slices.Collect(v.Services())
				if tc.wantSvcOpts > 0 {
					if len(svcs) != 1 || len(slices.Collect(svcs[0].Options())) != tc.wantSvcOpts {
						t.Fatalf("service Svc options mismatch")
					}
					meths := slices.Collect(svcs[0].Methods())
					if len(meths) != tc.wantMethods || len(slices.Collect(meths[0].Options())) != tc.wantMethOpts {
						t.Fatalf("method Call options mismatch")
					}
				}
			})
		}
	})

	t.Run("visibility_and_label_colon_guards_and_option_meta_suppression", func(t *testing.T) {
		visColonRaw := []byte("edition = \"2024\";\nexport\n  message: \"hi\";\nlocal\n  enum: \"lo\";\nexport message Ok {\n  export\n    message: \"in_msg\";\n  local\n    enum: \"in_msg\";\n  int32 x = 1;\n}\n")
		trVis := syntax.Parse(visColonRaw, syntax.Options{File: "vis_colon.proto"})
		if !bytes.Equal(trVis.Green().Bytes(), visColonRaw) {
			t.Fatal("lossless roundtrip mismatch on vis_colon.proto")
		}
		msgs := slices.Collect(trVis.View().Messages())
		if len(msgs) != 1 || !slices.Equal(collectFieldNames(msgs[0]), []string{"x"}) {
			t.Fatalf("vis_colon messages = %d fields = %v, want 1 message [x]", len(msgs), collectFieldNames(msgs[0]))
		}
		if len(slices.Collect(trVis.View().Enums())) != 0 || len(slices.Collect(msgs[0].Messages())) != 0 || len(slices.Collect(msgs[0].Enums())) != 0 {
			t.Fatal("export/local before `message:` or `enum:` unexpectedly parsed a message or enum declaration")
		}
		visDiagCount := 0
		for _, d := range trVis.Diagnostics() {
			if d.Code == syntax.CodeInvalidVisibilityTarget {
				visDiagCount++
			}
		}
		if visDiagCount != 4 {
			t.Fatalf("CodeInvalidVisibilityTarget count = %d, want 4 (diags=%v)", visDiagCount, trVis.Diagnostics())
		}

		lblColonRaw := []byte("syntax = \"proto2\";\nmessage pkg { message Foo {} }\nmessage M {\n  optional\n    count: 2;\n  optional\n    .pkg.Foo ok = 2;\n}\n")
		trLbl := syntax.Parse(lblColonRaw, syntax.Options{File: "lbl_colon.proto"})
		if !bytes.Equal(trLbl.Green().Bytes(), lblColonRaw) {
			t.Fatal("lossless roundtrip mismatch on lbl_colon.proto")
		}
		lblFields := slices.Collect(slices.Collect(trLbl.View().Messages())[1].Fields())
		if len(lblFields) != 2 {
			t.Fatalf("lbl_colon fields = %d, want 2", len(lblFields))
		}
		if _, hasTR := lblFields[0].TypeRef(); hasTR {
			t.Fatal("`optional\\n  count: 2` unexpectedly consumed `count` as a TypeRef")
		}
		if nm, ok := lblFields[1].NameToken(); !ok || nm.Text() != "ok" {
			t.Fatalf("second field name = %v, want ok", nm)
		}

		metaRaw := []byte("syntax = \"proto3\";\nmessage M {\n  option map_entry = < a: 1 >;\n  option neg = - < a: 1 >;\n  option semi_recover = < sub: { count: 1 } /*\n*/ ;\n}\nenum E {\n  ZERO = 0;\n  option allow_alias = < a: 1 >;\n}\n")
		trMeta := syntax.Parse(metaRaw, syntax.Options{File: "meta_angle.proto"})
		for _, d := range trMeta.Diagnostics() {
			if d.Code == syntax.CodeExplicitMapEntry || d.Code == syntax.CodeAllowAliasFalse || d.Code == syntax.CodeUnusedAllowAlias {
				t.Fatalf("unexpected semantic option diagnostic on angle-error value: %v", d)
			}
		}
		mOpts := slices.Collect(slices.Collect(trMeta.View().Messages())[0].Options())
		if len(mOpts) != 3 {
			t.Fatalf("M options = %d, want 3", len(mOpts))
		}
		if _, hasSemi := mOpts[1].Semicolon(); hasSemi {
			t.Fatal("`option neg = - < a: 1 >;` unexpectedly consumed `< a: 1 >;` into OptionDecl")
		}
		if _, hasSemi := mOpts[2].Semicolon(); !hasSemi {
			t.Fatal("`option semi_recover = < sub: { count: 1 } /*\\n*/ ;` missing Semicolon on OptionDecl")
		}

		rbraceStopRaw := []byte("edition = \"2024\";\nexport message M {\n  option (o) = <\n    count: 1\n}\nexport message After {}\n")
		trRB := syntax.Parse(rbraceStopRaw, syntax.Options{File: "rbrace_stop.proto"})
		rbMsgs := slices.Collect(trRB.View().Messages())
		if len(rbMsgs) != 2 {
			t.Fatalf("rbrace_stop messages = %d, want 2", len(rbMsgs))
		}
		if _, hasRB := rbMsgs[0].RBrace(); !hasRB {
			t.Fatal("unclosed angle option inside message M swallowed enclosing `}`")
		}
		for _, d := range trRB.Diagnostics() {
			if d.Code == syntax.CodeMissingBrace {
				t.Fatalf("unexpected CodeMissingBrace when unclosed angle option precedes `}`: %v", d)
			}
		}
	})

	t.Run("unclosed_angle_escapes_across_every_scope_starter", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			src   string
			check func(t *testing.T, tr *syntax.Tree)
		}{
			{
				name: "file_escape_syntax_and_edition",
				src:  "option (a) = <\nsyntax = \"proto3\";\noption (b) = <\nedition = \"2024\";\n",
				check: func(t *testing.T, tr *syntax.Tree) {
					opts := slices.Collect(tr.View().Options())
					if len(opts) != 2 {
						t.Fatalf("options = %d, want 2", len(opts))
					}
					if strings.Contains(string(opts[0].Node().Green().Bytes()), "syntax") ||
						strings.Contains(string(opts[1].Node().Green().Bytes()), "edition") {
						t.Fatalf("unclosed file option failed to escape before syntax/edition: %q / %q",
							opts[0].Node().Green().Bytes(), opts[1].Node().Green().Bytes())
					}
				},
			},
			{
				name: "file_escape_edition_package_imports_options_blocks",
				src: "edition = \"2024\";\n" +
					"option (b) = <\npackage acme.v1;\n" +
					"option (c) = <\nimport \"a.proto\";\n" +
					"option (d) = <\nimport public \"b.proto\";\n" +
					"option (e) = <\nimport weak \"c.proto\";\n" +
					"option (f) = <\nimport option \"d.proto\";\n" +
					"option (g) = <\noption deprecated = true;\n" +
					"option (h) = <\noption features.field_presence = EXPLICIT;\n" +
					"option (i) = <\noption (ext) = 1;\n" +
					"option (j) = <\nmessage PlainMsg {}\n" +
					"option (k) = <\nenum PlainEnum { Z = 0; }\n" +
					"option (l) = <\nservice PlainSvc {}\n" +
					"option (m) = <\nextend PlainMsg { int32 ext_f = 1; }\n" +
					"option (n) = <\nexport message ExpMsg {}\n" +
					"option (o) = <\nlocal enum LocEnum { LZ = 0; }\n",
				check: func(t *testing.T, tr *syntax.Tree) {
					v := tr.View()
					if got := len(slices.Collect(v.Packages())); got != 1 {
						t.Fatalf("packages = %d, want 1", got)
					}
					if got := len(slices.Collect(v.Imports())); got != 4 {
						t.Fatalf("imports = %d, want 4", got)
					}
					if got := len(slices.Collect(v.Messages())); got != 2 {
						t.Fatalf("messages = %d, want 2", got)
					}
					if got := len(slices.Collect(v.Enums())); got != 2 {
						t.Fatalf("enums = %d, want 2", got)
					}
					if got := len(slices.Collect(v.Services())); got != 1 {
						t.Fatalf("services = %d, want 1", got)
					}
					if got := len(slices.Collect(v.Extends())); got != 1 {
						t.Fatalf("extends = %d, want 1", got)
					}
					if got := len(slices.Collect(v.Options())); got != 17 {
						t.Fatalf("file options = %d, want 17", got)
					}
				},
			},
			{
				name: "message_oneof_extend_enum_service_method_escapes",
				src: "syntax = \"proto2\";\n" +
					"message map {}\n" +
					"message Outer {\n" +
					"  option (o1) = <\n  message Sub { optional int32 x = 1; }\n" +
					"  option (o2) = <\n  enum SubE { EZ = 0; }\n" +
					"  option (o3) = <\n  oneof u {\n" +
					"    option (uo1) = <\n    option (uo2) = 1;\n" +
					"    option (uo3) = <\n    .Sub lead_u = 10;\n" +
					"    option (uo4) = <\n    int32 plain_u = 11;\n" +
					"  }\n" +
					"  option (o4) = <\n  reserved 50 to 55;\n" +
					"  option (o5) = <\n  reserved \"old_str\";\n" +
					"  option (o6) = <\n  extensions 100 to 199;\n" +
					"  option (o7) = <\n  extend Outer {\n" +
					"    optional int32 ex1 = 100 [(fo) = <\n    optional int32 ex2 = 101 [(fo2) = <\n    repeated int32 ex3 = 102 [(fo3) = <\n    required int32 ex4 = 103 [(fo4) = <\n    optional group ExG = 104 { optional int32 g = 1; }\n" +
					"    int32 ex5 = 105 [(fo5) = <\n    .Outer.Sub ex6 = 106;\n" +
					"  }\n" +
					"  option (o8) = <\n  optional int32 f_opt = 1;\n" +
					"  option (o9) = <\n  repeated int32 f_rep = 2;\n" +
					"  option (o10) = <\n  required int32 f_req = 3;\n" +
					"  option (o11) = <\n  optional group Grp = 4 { optional int32 gf = 1; }\n" +
					"  option (o12) = <\n  map<string, int32> mp = 5;\n" +
					"  option (o13) = <\n  map user_map = 6;\n" +
					"  option (o14) = <\n  .Outer.Sub lead_f = 7;\n" +
					"  option (o15) = <\n  Outer.Sub\n    multiline_f = 8;\n" +
					"  option (o16) = <\n  string untagged_semi;\n" +
					"  option (o17) = <\n  string untagged_rbrace }\n" +
					"enum E {\n" +
					"  ZERO = 0;\n" +
					"  option (eo1) = <\n  reserved -5 to -1;\n" +
					"  option (eo2) = <\n  reserved 10;\n" +
					"  option (eo3) = <\n  reserved \"OLD_E\";\n" +
					"  option (eo4) = <\n  option (eo5) = 1;\n" +
					"  option (eo6) = <\n  ONE = 1;\n" +
					"}\n" +
					"service S {\n" +
					"  option (so1) = <\n  option (so2) = 1;\n" +
					"  option (so3) = <\n  rpc Call(Outer) returns (Outer) {\n" +
					"    option (mo1) = <\n      rpc NotEscapingInMethod\n" +
					"    option (mo2) = 1;\n" +
					"  }\n" +
					"}\n",
				check: func(t *testing.T, tr *syntax.Tree) {
					v := tr.View()
					msgs := slices.Collect(v.Messages())
					if len(msgs) != 2 {
						t.Fatalf("messages = %d, want 2", len(msgs))
					}
					outer := msgs[1]
					if got := collectFieldNames(outer); !slices.Equal(got, []string{"f_opt", "f_rep", "f_req", "mp", "user_map", "lead_f", "multiline_f", "untagged_semi", "untagged_rbrace"}) {
						t.Fatalf("Outer fields = %v", got)
					}
					if len(slices.Collect(outer.Groups())) != 1 || len(slices.Collect(outer.Messages())) != 1 || len(slices.Collect(outer.Enums())) != 1 || len(slices.Collect(outer.Oneofs())) != 1 || len(slices.Collect(outer.Reserveds())) != 2 || len(slices.Collect(outer.Extensions())) != 1 || len(slices.Collect(outer.Extends())) != 1 {
						t.Fatal("Outer member counts mismatch")
					}
					u := slices.Collect(outer.Oneofs())[0]
					if len(slices.Collect(u.Fields())) != 2 || len(slices.Collect(u.Options())) != 4 {
						t.Fatalf("oneof u fields=%d opts=%d, want 2 and 4", len(slices.Collect(u.Fields())), len(slices.Collect(u.Options())))
					}
					ext := slices.Collect(outer.Extends())[0]
					if len(slices.Collect(ext.Fields())) != 6 || len(slices.Collect(ext.Groups())) != 1 {
						t.Fatalf("extend Outer fields=%d groups=%d, want 6 and 1", len(slices.Collect(ext.Fields())), len(slices.Collect(ext.Groups())))
					}
					e := slices.Collect(v.Enums())[0]
					if len(slices.Collect(e.Values())) != 2 || len(slices.Collect(e.Reserveds())) != 3 || len(slices.Collect(e.Options())) != 6 {
						t.Fatalf("enum E vals=%d res=%d opts=%d", len(slices.Collect(e.Values())), len(slices.Collect(e.Reserveds())), len(slices.Collect(e.Options())))
					}
					s := slices.Collect(v.Services())[0]
					if len(slices.Collect(s.Options())) != 3 || len(slices.Collect(s.Methods())) != 1 {
						t.Fatalf("service S opts=%d methods=%d", len(slices.Collect(s.Options())), len(slices.Collect(s.Methods())))
					}
					m := slices.Collect(s.Methods())[0]
					if len(slices.Collect(m.Options())) != 2 {
						t.Fatalf("method Call opts = %d, want 2", len(slices.Collect(m.Options())))
					}
				},
			},
			{
				name: "edition_2024_message_visibility_and_ident_reserved_and_eof_untagged_field_escapes",
				src: "edition = \"2024\";\n" +
					"export enum E {\n" +
					"  ZERO = 0;\n" +
					"  option (eo) = <\n  reserved OLD_A, OLD_B;\n" +
					"}\n" +
					"export message M {\n" +
					"  option (o1) = <\n  export message ExpSub {}\n" +
					"  option (o2) = <\n  local enum LocSub { Z = 0; }\n" +
					"  option (o3) = <\n  reserved old_a, old_b;\n" +
					"  option (o4) = <\n  option (o5) = 1;\n" +
					"  option (o6) = <\n  string eof_untagged",
				check: func(t *testing.T, tr *syntax.Tree) {
					v := tr.View()
					e := slices.Collect(v.Enums())[0]
					if len(slices.Collect(e.Reserveds())) != 1 {
						t.Fatalf("Edition 2024 enum reserveds = %d, want 1", len(slices.Collect(e.Reserveds())))
					}
					m := slices.Collect(v.Messages())[0]
					if len(slices.Collect(m.Messages())) != 1 || len(slices.Collect(m.Enums())) != 1 || len(slices.Collect(m.Reserveds())) != 1 {
						t.Fatalf("Edition 2024 M nested decls mismatch")
					}
					if !slices.Equal(collectFieldNames(m), []string{"eof_untagged"}) {
						t.Fatalf("Edition 2024 M fields = %v, want [eof_untagged]", collectFieldNames(m))
					}
				},
			},
			{
				name: "semicolon_separators_inside_angle_options_and_trailing_semicolon_escapes",
				src: "edition = \"2024\";\n" +
					"option (file_brace_semi) = < count: 1; } count: 2 >;\n" +
					"option (file_pkg_colon) = <\n  a: 1;\n  package: \"acme\"\n>;\n" +
					"option (file_esc_semi) = <\n  count: 1;\nexport message M {\n" +
					"  option (closed_semi) = <\n    count: 1;\n    option: 2;\n    reserved: 3;\n    reserved items: 2;\n    enum: 4;\n    mes\n  >;\n" +
					"  option (msg_same_line_semi) = < count: 1; a b; c: 2 >;\n" +
					"  option (nested_semi) = < inner: < count: 1; items: 2 > >;\n" +
					"  int32 a = 1 [(foo) = < count: 1; option: 2 >];\n" +
					"  option (esc_before_field) = <\n    count: 1;\n  int32 b = 2;\n" +
					"  option (esc_before_ident_res) = <\n    count: 1;\n  reserved old_a;\n" +
					"  option (esc_before_local_enum) = <\n    count: 1;\n  local enum LocE { LZ = 0; }\n" +
					"  string id = 3 [(foo) = < count: 1 ];\n" +
					"}\n" +
					"export message UnclosedWithSemi {\n" +
					"  option (foo) = <\n    count: 1;\n    items: 2\n  \n" +
					"}\n" +
					"option (eof_semi) = < count: 1;",
				check: func(t *testing.T, tr *syntax.Tree) {
					v := tr.View()
					fileOpts := slices.Collect(v.Options())
					if len(fileOpts) != 4 {
						t.Fatalf("file options = %d, want 4", len(fileOpts))
					}
					for idx, fo := range fileOpts {
						if _, hasSemi := fo.Semicolon(); !hasSemi {
							t.Fatalf("file option %d (%q) missing terminating semicolon", idx, fo.Node().Green().Bytes())
						}
					}
					if !bytes.Contains(fileOpts[1].Node().Green().Bytes(), []byte("package: \"acme\"")) {
						t.Fatalf("file_pkg_colon truncated before package: %q", fileOpts[1].Node().Green().Bytes())
					}
					if hasCode(tr.Diagnostics(), syntax.CodeUnmatchedBrace) {
						t.Fatalf("unexpected CodeUnmatchedBrace diagnostic: %v", tr.Diagnostics())
					}
					msgs := slices.Collect(v.Messages())
					if len(msgs) != 2 {
						t.Fatalf("messages = %d, want 2", len(msgs))
					}
					m := msgs[0]
					mOpts := slices.Collect(m.Options())
					if len(mOpts) != 6 {
						t.Fatalf("M options = %d, want 6", len(mOpts))
					}
					for idx, mo := range mOpts {
						if _, hasSemi := mo.Semicolon(); !hasSemi {
							t.Fatalf("M option %d (%q) missing terminating semicolon", idx, mo.Node().Green().Bytes())
						}
					}
					if len(slices.Collect(m.Reserveds())) != 1 || len(slices.Collect(m.Enums())) != 1 {
						t.Fatalf("M reserveds=%d enums=%d, want 1 and 1", len(slices.Collect(m.Reserveds())), len(slices.Collect(m.Enums())))
					}
					if !bytes.Contains(mOpts[0].Node().Green().Bytes(), []byte("mes")) {
						t.Fatalf("closed_semi truncated before mes: %q", mOpts[0].Node().Green().Bytes())
					}
					if !bytes.Contains(mOpts[1].Node().Green().Bytes(), []byte("c: 2")) {
						t.Fatalf("msg_same_line_semi truncated before c: 2: %q", mOpts[1].Node().Green().Bytes())
					}
					if got := collectFieldNames(m); !slices.Equal(got, []string{"a", "b", "id"}) {
						t.Fatalf("M fields = %v, want [a b id]", got)
					}
					mFields := slices.Collect(m.Fields())
					if _, hasSemi := mFields[0].Semicolon(); !hasSemi {
						t.Fatal("field a missing semicolon")
					}
					if bytes.Contains(mFields[2].Node().Green().Bytes(), []byte(";")) {
						t.Fatalf("field id unexpectedly swallowed statement-synchronizing semicolon into CompactOptions: %q", mFields[2].Node().Green().Bytes())
					}
					if _, hasRB := m.RBrace(); !hasRB {
						t.Fatal("message M missing RBrace")
					}
					u := msgs[1]
					uOpts := slices.Collect(u.Options())
					if len(uOpts) != 1 {
						t.Fatalf("UnclosedWithSemi options = %d, want 1", len(uOpts))
					}
					if _, hasSemi := uOpts[0].Semicolon(); hasSemi {
						t.Fatalf("UnclosedWithSemi unexpectedly attached interior semicolon as OptionDecl terminator: %q", uOpts[0].Node().Green().Bytes())
					}
					if !bytes.Contains(uOpts[0].Node().Green().Bytes(), []byte("items: 2")) {
						t.Fatalf("UnclosedWithSemi truncated before items: 2: %q", uOpts[0].Node().Green().Bytes())
					}
				},
			},
			{
				name: "semicolon_newline_escapes_across_every_scope_starter",
				src: "syntax = \"proto2\";\n" +
					"option (f1) = < a: 1;\npackage acme.v1;\n" +
					"option (f2) = < a: 1;\nimport \"a.proto\";\n" +
					"option (f3) = < a: 1;\nimport public \"b.proto\";\n" +
					"option (f4) = < a: 1;\noption deprecated = true;\n" +
					"option (f5) = < a: 1;\nmessage map {}\n" +
					"option (f6) = < a: 1;\nextend map {}\n" +
					"message Outer {\n" +
					"  option (m1) = < a: 1;\n  message Sub { optional int32 x = 1; }\n" +
					"  option (m2) = < a: 1;\n  enum SubE { EZ = 0; }\n" +
					"  option (m3) = < a: 1;\n  oneof u {\n" +
					"    option (uo1) = < a: 1;\n    option (uo2) = 1;\n" +
					"    option (uo3) = < a: 1;\n    .acme.v1.Outer.Sub lead_u = 10;\n" +
					"    option (uo4) = < a: 1;\n    int32 plain_u = 11;\n" +
					"  }\n" +
					"  option (m4) = < a: 1;\n  reserved 50 to 55;\n" +
					"  option (m5) = < a: 1;\n  extensions 100 to 199;\n" +
					"  option (m6) = < a: 1;\n  extend Outer {\n" +
					"    optional int32 ex1 = 100 [(fo1) = < a: 1;\n    optional int32 ex2 = 101;\n" +
					"    int32 ex3 = 102 [(fo2) = < a: 1;\n    .acme.v1.Outer.Sub ex4 = 103;\n" +
					"  }\n" +
					"  option (m7) = < a: 1;\n  optional int32 f_opt = 1;\n" +
					"  option (m8) = < a: 1;\n  repeated int32 f_rep = 2;\n" +
					"  option (m9) = < a: 1;\n  required int32 f_req = 3;\n" +
					"  option (m10) = < a: 1;\n  map<string, int32> mp = 4;\n" +
					"  option (m11) = < a: 1;\n  .acme.v1.Outer.Sub lead_f = 5;\n" +
					"}\n" +
					"enum E {\n" +
					"  ZERO = 0;\n" +
					"  option (eo1) = < a: 1;\n  reserved -5 to -1;\n" +
					"  option (eo2) = < a: 1;\n  option (eo3) = 1;\n" +
					"  option (eo4) = < a: 1;\n  ONE = 1;\n" +
					"}\n" +
					"service S {\n" +
					"  option (so_rpc_colon) = <\n    a: 1;\n    rpc: \"Call\"\n  >;\n" +
					"  option (so1) = < a: 1;\n  option (so2) = 1;\n" +
					"  option (so3) = < a: 1;\n  rpc Call(Outer) returns (Outer) {\n" +
					"    option (mo1) = < a: 1;\n    option (mo2) = 1;\n" +
					"  }\n" +
					"}\n",
				check: func(t *testing.T, tr *syntax.Tree) {
					v := tr.View()
					for idx, fo := range slices.Collect(v.Options()) {
						if _, hasSemi := fo.Semicolon(); !hasSemi {
							t.Fatalf("file option %d (%q) missing terminating semicolon", idx, fo.Node().Green().Bytes())
						}
					}
					msgs := slices.Collect(v.Messages())
					if len(msgs) != 2 {
						t.Fatalf("messages = %d, want 2", len(msgs))
					}
					outer := msgs[1]
					for idx, mo := range slices.Collect(outer.Options()) {
						if _, hasSemi := mo.Semicolon(); !hasSemi {
							t.Fatalf("Outer option %d (%q) missing terminating semicolon", idx, mo.Node().Green().Bytes())
						}
					}
					if got := collectFieldNames(outer); !slices.Equal(got, []string{"f_opt", "f_rep", "f_req", "mp", "lead_f"}) {
						t.Fatalf("Outer fields = %v", got)
					}
					e := slices.Collect(v.Enums())[0]
					if len(slices.Collect(e.Values())) != 2 || len(slices.Collect(e.Reserveds())) != 1 {
						t.Fatalf("enum E vals=%d res=%d", len(slices.Collect(e.Values())), len(slices.Collect(e.Reserveds())))
					}
					for idx, eo := range slices.Collect(e.Options()) {
						if _, hasSemi := eo.Semicolon(); !hasSemi {
							t.Fatalf("enum option %d (%q) missing terminating semicolon", idx, eo.Node().Green().Bytes())
						}
					}
					s := slices.Collect(v.Services())[0]
					if len(slices.Collect(s.Methods())) != 1 {
						t.Fatalf("service S methods = %d, want 1", len(slices.Collect(s.Methods())))
					}
					sOpts := slices.Collect(s.Options())
					if len(sOpts) != 4 || !bytes.Contains(sOpts[0].Node().Green().Bytes(), []byte("rpc: \"Call\"")) {
						t.Fatalf("service S options = %d (%q), want 4 with rpc: \"Call\"", len(sOpts), sOpts[0].Node().Green().Bytes())
					}
					for idx, so := range sOpts {
						if _, hasSemi := so.Semicolon(); !hasSemi {
							t.Fatalf("service option %d (%q) missing terminating semicolon", idx, so.Node().Green().Bytes())
						}
					}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw := []byte(tc.src)
				tr := syntax.Parse(raw, syntax.Options{File: "escape_matrix.proto"})
				if !bytes.Equal(tr.Green().Bytes(), raw) {
					t.Fatal("lossless byte roundtrip mismatch")
				}
				assertNoEmptyInteriorCSTNodesTB(t, tr.Root())
				tc.check(t, tr)
			})
		}
	})
}
