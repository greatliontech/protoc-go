package workspace

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/source"
	"pgregory.net/rapid"
)

func TestCompletionsAcrossImportsTypesOptionsFeaturesNumbersAndBrokenBuffers(t *testing.T) {
	t.Parallel()

	depSrc := []byte(`edition = "2024";
package acme.dep;

import "google/protobuf/descriptor.proto";

export message PublicPayload {
  string id = 1;
}

local message SecretInternal {
  string secret = 1;
}

export enum PublicKind {
  KIND_ZERO = 0;
}

extend google.protobuf.MessageOptions {
  string custom_tag = 50000;
}
`)

	opts := DefaultOptions()
	opts.Resolver = source.MustNewMap(map[string][]byte{
		"acme/dep.proto": depSrc,
		"acme/app.proto": []byte("edition = \"2024\";\npackage acme.app;\n"),
	})
	opts.Files = []string{"acme/dep.proto", "acme/app.proto"}
	ws, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	baseSnap := ws.Snapshot()

	hasLabel := func(items []CompletionItem, want string) bool {
		return slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == want })
	}

	// 1. Import path completion inside unclosed quote (`import "google/protobuf/tim`)!
	sImp, _ := baseSnap.Update("acme/app.proto", []byte("edition = \"2024\";\npackage acme.app;\nimport \"google/protobuf/tim"))
	impItems, err := sImp.Completions("acme/app.proto", len("edition = \"2024\";\npackage acme.app;\nimport \"google/protobuf/tim"))
	if err != nil || !hasLabel(impItems, "google/protobuf/timestamp.proto") {
		t.Fatalf("expected google/protobuf/timestamp.proto in import completions, got %v (err=%v)", impItems, err)
	}

	// 2. Incomplete trailing-dot qualified type inside message body (`  acme.dep.`) — exports PublicPayload & PublicKind, hides local SecretInternal!
	sTypeSrc := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message Req {\n  acme.dep."
	sType, _ := baseSnap.Update("acme/app.proto", []byte(sTypeSrc))
	typeItems, err := sType.Completions("acme/app.proto", len(sTypeSrc))
	if err != nil {
		t.Fatalf("Completions(type): %v", err)
	}
	if !hasLabel(typeItems, "acme.dep.PublicPayload") || !hasLabel(typeItems, "acme.dep.PublicKind") {
		t.Fatalf("expected PublicPayload and PublicKind in %v", typeItems)
	}
	if hasLabel(typeItems, "acme.dep.SecretInternal") {
		t.Fatalf("local message SecretInternal leaked into cross-file completions: %v", typeItems)
	}

	// 3. Map key completion (`map<`) excludes `bytes`/`float`/`double` and allows 12 scalar key types!
	sMapSrc := "edition = \"2024\";\npackage acme.app;\nexport message Req {\n  map<"
	sMap, _ := baseSnap.Update("acme/app.proto", []byte(sMapSrc))
	mapKeyItems, err := sMap.Completions("acme/app.proto", len(sMapSrc))
	if err != nil || !hasLabel(mapKeyItems, "string") || hasLabel(mapKeyItems, "bytes") || hasLabel(mapKeyItems, "double") {
		t.Fatalf("unexpected map key completions: %v (err=%v)", mapKeyItems, err)
	}

	// 4. Built-in & custom MessageOptions completion (`option `) + `features.` & `features.field_presence = ` completion!
	sOptSrc := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message Req {\n  option "
	sOpt, _ := baseSnap.Update("acme/app.proto", []byte(sOptSrc))
	optItems, err := sOpt.Completions("acme/app.proto", len(sOptSrc))
	if err != nil || !hasLabel(optItems, "deprecated") || !hasLabel(optItems, "features") || !hasLabel(optItems, "(dep.custom_tag)") {
		t.Fatalf("expected deprecated, features, and (dep.custom_tag) in %v (err=%v)", optItems, err)
	}

	sFeatSrc := "edition = \"2024\";\npackage acme.app;\nimport \"google/protobuf/go_features.proto\";\noption features."
	sFeat, _ := baseSnap.Update("acme/app.proto", []byte(sFeatSrc))
	featItems, err := sFeat.Completions("acme/app.proto", len(sFeatSrc))
	if err != nil || !hasLabel(featItems, "field_presence") || !hasLabel(featItems, "enforce_proto_limits") || !hasLabel(featItems, "(pb.go)") {
		t.Fatalf("expected core + (pb.go) FeatureSet completions, got %v (err=%v)", featItems, err)
	}

	sFeatValSrc := "edition = \"2024\";\npackage acme.app;\noption features.field_presence = "
	sFeatVal, _ := baseSnap.Update("acme/app.proto", []byte(sFeatValSrc))
	featValItems, err := sFeatVal.Completions("acme/app.proto", len(sFeatValSrc))
	if err != nil || !hasLabel(featValItems, "IMPLICIT") || !hasLabel(featValItems, "EXPLICIT") {
		t.Fatalf("expected FeatureSet enum value completions, got %v (err=%v)", featValItems, err)
	}

	// 5. Next available field number skipping used numbers, reserved ranges, and 19000..19999!
	sNumSrc := "edition = \"2024\";\npackage acme.app;\nexport message Req {\n  reserved 1, 2 to 4;\n  string a = 5;\n  string b = "
	sNum, _ := baseSnap.Update("acme/app.proto", []byte(sNumSrc))
	numItems, err := sNum.Completions("acme/app.proto", len(sNumSrc))
	if err != nil || !hasLabel(numItems, "6") {
		t.Fatalf("expected next available field number 6, got %v (err=%v)", numItems, err)
	}

	// First enum value suggests `0`!
	sEnumNumSrc := "edition = \"2024\";\npackage acme.app;\nexport enum Status {\n  STATUS_UNSPECIFIED = "
	sEnumNum, _ := baseSnap.Update("acme/app.proto", []byte(sEnumNumSrc))
	enumNumItems, err := sEnumNum.Completions("acme/app.proto", len(sEnumNumSrc))
	if err != nil || !hasLabel(enumNumItems, "0") {
		t.Fatalf("expected first enum number 0, got %v (err=%v)", enumNumItems, err)
	}

	// 6. `reserved 1 to max;` in a message completes in O(1) and suppresses CompletionFieldNumber!
	sMaxResSrc := "edition = \"2026\";\npackage acme.app;\nlocal message EnumContainer {\n  reserved 1 to max;\n  int32 x = "
	sMaxRes, _ := baseSnap.Update("acme/app.proto", []byte(sMaxResSrc))
	maxResItems, err := sMaxRes.Completions("acme/app.proto", len(sMaxResSrc))
	if err != nil || len(maxResItems) != 0 {
		t.Fatalf("expected 0 field number completions on reserved 1 to max, got %v (err=%v)", maxResItems, err)
	}

	// Enum near MaxInt32 (`2147483646`) suggests `2147483647`, and fully exhausted enum suppresses suggestion without overflow!
	sMaxEnumSrc := "syntax = \"proto2\";\npackage acme.app;\nenum E {\n  NEAR_MAX = 2147483646;\n  AT_MAX = "
	sMaxEnum, _ := baseSnap.Update("acme/app.proto", []byte(sMaxEnumSrc))
	maxEnumItems, err := sMaxEnum.Completions("acme/app.proto", len(sMaxEnumSrc))
	if err != nil || !hasLabel(maxEnumItems, "2147483647") {
		t.Fatalf("expected 2147483647 enum completion, got %v (err=%v)", maxEnumItems, err)
	}
	sFullEnumSrc := "syntax = \"proto2\";\npackage acme.app;\nenum E {\n  reserved -2147483648 to 2147483646;\n  TOP = 2147483647;\n  NEXT = "
	sFullEnum, _ := baseSnap.Update("acme/app.proto", []byte(sFullEnumSrc))
	fullEnumItems, err := sFullEnum.Completions("acme/app.proto", len(sFullEnumSrc))
	if err != nil || len(fullEnumItems) != 0 {
		t.Fatalf("expected 0 enum completions when full int32 space exhausted, got %v (err=%v)", fullEnumItems, err)
	}

	// 7. Private transitive imports (`acme/dep.proto` privately imports `descriptor.proto`) and
	// `import option` files MUST NOT leak into field/message type completions!
	if hasLabel(typeItems, "google.protobuf.FileDescriptorProto") {
		t.Fatalf("private transitive import leaked FileDescriptorProto into type completions: %v", typeItems)
	}
	sOptDep, _ := baseSnap.Create("acme/opt_only.proto", []byte(`edition = "2024";
package acme.opt;
import "google/protobuf/descriptor.proto";
export message OptPayload { string v = 1; }
extend google.protobuf.MessageOptions {
  OptPayload my_opt = 50099;
}
`))
	sAppOptTypeSrc := "edition = \"2024\";\npackage acme.app;\nimport option \"acme/opt_only.proto\";\nexport message Req {\n  acme.opt."
	sAppOptType, _ := sOptDep.Update("acme/app.proto", []byte(sAppOptTypeSrc))
	optTypeItems, err := sAppOptType.Completions("acme/app.proto", len(sAppOptTypeSrc))
	if err != nil || hasLabel(optTypeItems, "acme.opt.OptPayload") {
		t.Fatalf("import option type leaked into field type completions: %v (err=%v)", optTypeItems, err)
	}
	sAppOptExtSrc := "edition = \"2024\";\npackage acme.app;\nimport option \"acme/opt_only.proto\";\nexport message Req {\n  option "
	sAppOptExt, _ := sOptDep.Update("acme/app.proto", []byte(sAppOptExtSrc))
	optExtItems, err := sAppOptExt.Completions("acme/app.proto", len(sAppOptExtSrc))
	if err != nil || !hasLabel(optExtItems, "(opt.my_opt)") {
		t.Fatalf("expected (opt.my_opt) from import option in custom option completions, got %v (err=%v)", optExtItems, err)
	}

	// 8. Enum body (`option`, `reserved`), Service body (`rpc`, `option`), and `features.(pb.go).` extension subfield completions!
	sEnumBodySrc := "edition = \"2024\";\npackage acme.app;\nexport enum Kind {\n  "
	sEnumBody, _ := baseSnap.Update("acme/app.proto", []byte(sEnumBodySrc))
	enumBodyItems, err := sEnumBody.Completions("acme/app.proto", len(sEnumBodySrc))
	if err != nil || !hasLabel(enumBodyItems, "option") || !hasLabel(enumBodyItems, "reserved") {
		t.Fatalf("expected option and reserved in enum body completions, got %v (err=%v)", enumBodyItems, err)
	}

	sSvcBodySrc := "edition = \"2024\";\npackage acme.app;\nservice Api {\n  "
	sSvcBody, _ := baseSnap.Update("acme/app.proto", []byte(sSvcBodySrc))
	svcBodyItems, err := sSvcBody.Completions("acme/app.proto", len(sSvcBodySrc))
	if err != nil || !hasLabel(svcBodyItems, "rpc") || !hasLabel(svcBodyItems, "option") {
		t.Fatalf("expected rpc and option in service body completions, got %v (err=%v)", svcBodyItems, err)
	}

	sGoFeatSubSrc := "edition = \"2024\";\npackage acme.app;\nimport \"google/protobuf/go_features.proto\";\noption features.(pb.go)."
	sGoFeatSub, _ := baseSnap.Update("acme/app.proto", []byte(sGoFeatSubSrc))
	goFeatSubItems, err := sGoFeatSub.Completions("acme/app.proto", len(sGoFeatSubSrc))
	if err != nil || !hasLabel(goFeatSubItems, "api_level") {
		t.Fatalf("expected api_level in features.(pb.go). completions, got %v (err=%v)", goFeatSubItems, err)
	}
	for _, it := range goFeatSubItems {
		if it.Kind.String() == "" {
			t.Fatalf("empty CompletionKind.String() for %v", it)
		}
	}

	// Unclosed outer message at EOF after nested message `}` preserves `acme.app.Outer` enclosing scope!
	sUnclosedOuterSrc := "edition = \"2024\";\npackage acme.app;\nexport message Outer {\n  export message Inner {}\n  "
	sUnclosedOuter, _ := baseSnap.Update("acme/app.proto", []byte(sUnclosedOuterSrc))
	unclosedOuterItems, err := sUnclosedOuter.Completions("acme/app.proto", len(sUnclosedOuterSrc))
	if err != nil || !hasLabel(unclosedOuterItems, "Inner") {
		t.Fatalf("expected unqualified Inner inside unclosed Outer at EOF, got %v (err=%v)", unclosedOuterItems, err)
	}
}

func TestCompletionsNextFieldNumberSkipsReservedAnd19000Rapid(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		resEnd := rapid.IntRange(1, 8).Draw(rt, "res_end")
		extraUsed := rapid.IntRange(resEnd+1, resEnd+5).Draw(rt, "extra_used")
		test19000 := rapid.Bool().Draw(rt, "test_19000")

		var body strings.Builder
		body.WriteString("syntax = \"proto3\";\npackage p;\nmessage M {\n")
		if test19000 {
			body.WriteString("  reserved 1 to 18999;\n")
		} else {
			fmt.Fprintf(&body, "  reserved 1 to %d;\n  int32 existing = %d;\n", resEnd, extraUsed)
		}
		body.WriteString("  string candidate = ")
		src := []byte(body.String())

		ws, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"m.proto": src}),
			Files:                  []string{"m.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatalf("New: %v", err)
		}
		items, err := ws.Snapshot().Completions("m.proto", len(src))
		if err != nil {
			rt.Fatalf("Completions error: %v", err)
		}
		if len(items) != 1 || items[0].Kind != CompletionFieldNumber {
			rt.Fatalf("expected 1 CompletionFieldNumber item, got %v", items)
		}
		if test19000 {
			if items[0].InsertText != "20000" {
				rt.Fatalf("expected 19000..19999 to be skipped (-> 20000), got %q", items[0].InsertText)
			}
		} else {
			want := resEnd + 1
			if want == extraUsed {
				want++
			}
			if items[0].InsertText != fmt.Sprintf("%d", want) {
				rt.Fatalf("got next field number %q, want %d", items[0].InsertText, want)
			}
		}
	})
}

func TestParenthesizedCustomOptionsProtoIntBoundsAndSuggestFieldNumber(t *testing.T) {
	t.Parallel()

	optSrc := []byte(`syntax = "proto3";
package opt.v1;
import "google/protobuf/descriptor.proto";
extend google.protobuf.FieldOptions {
  string trace_id = 50001;
}
`)
	appSrc := []byte(`syntax = "proto3";
package app.v1;
import "opt/trace.proto";
message Order {
  string id = 1 [(opt.v1.trace_id) = "v1"];
}
`)
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"opt/trace.proto": optSrc,
			"app/order.proto": appSrc,
		}),
		Files:                  []string{"opt/trace.proto", "app/order.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()

	// 1. Cursor immediately after `(` in `[(|opt.v1.trace_id)` returns `(opt.v1.trace_id)`
	// whose ReplaceSpan covers the entire `(opt.v1.trace_id)` parenthesized segment!
	afterOpenParen := strings.Index(string(appSrc), "(opt.v1.trace_id)") + 1
	items, err := snap.Completions("app/order.proto", afterOpenParen)
	if err != nil {
		t.Fatalf("Completions([(opt.v1.trace_id)): %v", err)
	}
	var traceItem, depItem *CompletionItem
	for i := range items {
		switch items[i].Label {
		case "(opt.v1.trace_id)":
			traceItem = &items[i]
		case "deprecated":
			depItem = &items[i]
		}
	}
	if traceItem == nil || depItem == nil {
		t.Fatalf("expected both (opt.v1.trace_id) and built-in deprecated at cursor right after '(', got %v", items)
	}
	updated, err := ApplyEdits(appSrc, []TextEdit{{Span: traceItem.ReplaceSpan, NewText: traceItem.InsertText}})
	if err != nil || string(updated) != string(appSrc) {
		t.Fatalf("applying parenthesized option completion corrupted source:\ngot:  %s\nwant: %s (err=%v)", string(updated), string(appSrc), err)
	}
	updatedDep, err := ApplyEdits(appSrc, []TextEdit{{Span: depItem.ReplaceSpan, NewText: depItem.InsertText}})
	if err != nil || !strings.Contains(string(updatedDep), `[deprecated = "v1"]`) {
		t.Fatalf("applying built-in option completion over parenthesized span failed:\ngot: %s (err=%v)", string(updatedDep), err)
	}

	// 1b. Unclosed `[(` followed by a newline or space-separated field declaration MUST NOT clobber subsequent tokens!
	for _, unclosedCase := range []struct {
		name string
		src  string
		want string
	}{
		{
			name: "newline_after_open_paren",
			src:  "syntax = \"proto3\";\npackage app.v1;\nimport \"opt/trace.proto\";\nmessage Order {\n  string id = 1 [(\n  string name = 2;\n}\n",
			want: "syntax = \"proto3\";\npackage app.v1;\nimport \"opt/trace.proto\";\nmessage Order {\n  string id = 1 [(opt.v1.trace_id)\n  string name = 2;\n}\n",
		},
		{
			name: "space_after_open_paren",
			src:  "syntax = \"proto3\";\npackage app.v1;\nimport \"opt/trace.proto\";\nmessage Order { string id = 1 [( string name = 2; }\n",
			want: "syntax = \"proto3\";\npackage app.v1;\nimport \"opt/trace.proto\";\nmessage Order { string id = 1 [(opt.v1.trace_id) string name = 2; }\n",
		},
	} {
		sUnclosed, _ := snap.Update("app/order.proto", []byte(unclosedCase.src))
		curOff := strings.Index(unclosedCase.src, "[(") + 2
		uItems, uErr := sUnclosed.Completions("app/order.proto", curOff)
		if uErr != nil {
			t.Fatalf("%s: Completions: %v", unclosedCase.name, uErr)
		}
		var chosen *CompletionItem
		for i := range uItems {
			if uItems[i].Label == "(opt.v1.trace_id)" {
				chosen = &uItems[i]
				break
			}
		}
		if chosen == nil {
			t.Fatalf("%s: missing (opt.v1.trace_id) completion in %v", unclosedCase.name, uItems)
		}
		gotSrc, aErr := ApplyEdits([]byte(unclosedCase.src), []TextEdit{{Span: chosen.ReplaceSpan, NewText: chosen.InsertText}})
		if aErr != nil || string(gotSrc) != unclosedCase.want {
			t.Fatalf("%s: ApplyEdits got:\n%s\nwant:\n%s (err=%v)", unclosedCase.name, string(gotSrc), unclosedCase.want, aErr)
		}
	}

	// 2. Signed/unsigned int32 overflow in `reserved` must NOT wrap into a low valid Protobuf int32!
	// Note `4294967297` == `(1<<32) + 1` (wraps to `1` if truncated) and `-4294967296` == `-(1<<32)` (wraps to `0` if truncated in enum reserved)!
	badResSrc := []byte("syntax = \"proto3\";\npackage app.v1;\nmessage BadRes {\n  reserved 4294967297;\n  string a = ")
	sBadRes, _ := snap.Update("app/order.proto", badResSrc)
	badResItems, err := sBadRes.Completions("app/order.proto", len(badResSrc))
	if err != nil || len(badResItems) != 1 || badResItems[0].InsertText != "1" {
		t.Fatalf("expected overflow message reserved literal to be ignored without int32 wraparound (want 1), got %v (err=%v)", badResItems, err)
	}
	badEnumSrc := []byte("syntax = \"proto3\";\npackage app.v1;\nenum BadEnum {\n  reserved -4294967296;\n  FIRST = ")
	sBadEnum, _ := snap.Update("app/order.proto", badEnumSrc)
	badEnumItems, err := sBadEnum.Completions("app/order.proto", len(badEnumSrc))
	if err != nil || len(badEnumItems) != 1 || badEnumItems[0].InsertText != "0" {
		t.Fatalf("expected signed negative int32 overflow in enum reserved to be ignored without wrapping to 0, got %v (err=%v)", badEnumItems, err)
	}

	// 3. SuggestFieldNumber / SuggestFieldNumberInSource across untagged, `= 0`, reserved, group, and valid fields!
	untaggedSrc := []byte("syntax = \"proto3\";\npackage app.v1;\nmessage M {\n  reserved 3;\n  string a = 2;\n  string b // trailing comment\n}\n")
	bOff := strings.Index(string(untaggedSrc), "string b") + 4
	sug, ok := SuggestFieldNumberInSource("m.proto", untaggedSrc, bOff)
	if !ok || sug.Number != 4 || !sug.NeedsQuickFix {
		t.Fatalf("SuggestFieldNumberInSource(untagged) = (%+v, %v), want Number=4 NeedsQuickFix=true", sug, ok)
	}
	patchedUntagged, err := ApplyEdits(untaggedSrc, []TextEdit{sug.Edit})
	if err != nil || !strings.Contains(string(patchedUntagged), "  string b = 4; // trailing comment\n") {
		t.Fatalf("SuggestFieldNumberInSource(untagged) edit result:\n%s (err=%v)", string(patchedUntagged), err)
	}

	grpSrc := []byte(`syntax = "proto2";
package app.v1;
message Outer {
  optional group Inner = 1 {
    optional int32 x = 2;
    optional string pending = 0;
  }
}
`)
	sGrp, _ := snap.Update("app/order.proto", grpSrc)
	pendOff := strings.Index(string(grpSrc), "pending = 0") + 2
	grpSug, ok, err := sGrp.SuggestFieldNumber("app/order.proto", pendOff)
	if err != nil || !ok || grpSug.Number != 3 || !grpSug.NeedsQuickFix {
		t.Fatalf("SuggestFieldNumber(group pending = 0) = (%+v, %v, %v), want Number=3 NeedsQuickFix=true", grpSug, ok, err)
	}
	validOff := strings.Index(string(grpSrc), "x = 2") + 1
	validSug, ok, err := sGrp.SuggestFieldNumber("app/order.proto", validOff)
	if err != nil || !ok || validSug.Number != 3 || validSug.NeedsQuickFix {
		t.Fatalf("SuggestFieldNumber(valid x = 2) = (%+v, %v, %v), want Number=3 NeedsQuickFix=false", validSug, ok, err)
	}

	// 4. SuggestFieldNumberInSource must NOT suggest outer message tags inside nested `extend`,
	// multi-line option message literals, or multi-line compact options, and MUST handle trailing
	// whitespace at EOF of an unclosed message!
	nestedExtendSrc := []byte("syntax = \"proto2\";\nmessage Outer {\n  optional int32 id = 1;\n  extend Other {\n    optional string ext_field\n  }\n}\n")
	if badSug, badOK := SuggestFieldNumberInSource("ext.proto", nestedExtendSrc, strings.Index(string(nestedExtendSrc), "ext_field")+3); badOK {
		t.Fatalf("SuggestFieldNumberInSource falsely suggested outer tag inside nested extend: %+v", badSug)
	}
	optLitSrc := []byte("syntax = \"proto3\";\nmessage Outer {\n  int32 id = 1;\n  option (my_opt) = {\n    foo bar\n  };\n}\n")
	if badSug, badOK := SuggestFieldNumberInSource("opt.proto", optLitSrc, strings.Index(string(optLitSrc), "foo bar")+4); badOK {
		t.Fatalf("SuggestFieldNumberInSource falsely suggested tag inside option message literal: %+v", badSug)
	}
	compactOptSrc := []byte("syntax = \"proto3\";\nmessage Outer {\n  int32 id = 1 [\n    foo bar\n  ];\n}\n")
	if badSug, badOK := SuggestFieldNumberInSource("copt.proto", compactOptSrc, strings.Index(string(compactOptSrc), "foo bar")+4); badOK {
		t.Fatalf("SuggestFieldNumberInSource falsely suggested tag inside compact options: %+v", badSug)
	}
	grpOptLitSrc := []byte("syntax = \"proto2\";\nmessage Outer {\n  optional int32 id = 1;\n  optional group MyGroup = 2 [(my_opt) = {\n    foo bar\n  }] {\n    optional int32 x = 1;\n  }\n}\n")
	if badSug, badOK := SuggestFieldNumberInSource("gopt1.proto", grpOptLitSrc, strings.Index(string(grpOptLitSrc), "foo bar")+4); badOK {
		t.Fatalf("SuggestFieldNumberInSource falsely suggested outer tag inside group option literal: %+v", badSug)
	}
	grpBrokenOptSrc := []byte("syntax = \"proto2\";\nmessage Outer {\n  optional int32 id = 1;\n  optional group MyGroup = 2 [\n    foo bar\n  ] {\n    optional int32 x = 1;\n  }\n}\n")
	if badSug, badOK := SuggestFieldNumberInSource("gopt2.proto", grpBrokenOptSrc, strings.Index(string(grpBrokenOptSrc), "foo bar")+4); badOK {
		t.Fatalf("SuggestFieldNumberInSource falsely suggested outer tag inside broken group compact options: %+v", badSug)
	}
	unclosedMsgEOF := []byte("syntax = \"proto3\";\nmessage Unclosed {\n  int32 a = 1;\n  string b ")
	eofSug, eofOK := SuggestFieldNumberInSource("unclosed.proto", unclosedMsgEOF, len(unclosedMsgEOF))
	if !eofOK || eofSug.Number != 2 || !eofSug.NeedsQuickFix {
		t.Fatalf("SuggestFieldNumberInSource(unclosed message trailing space) = (%+v, %v), want Number=2 NeedsQuickFix=true", eofSug, eofOK)
	}
}

func BenchmarkSnapshotCompletionsCustomOptionsAndFieldNumbers(b *testing.B) {
	depSrc := []byte(`edition = "2024";
package acme.dep;

import "google/protobuf/descriptor.proto";

extend google.protobuf.FieldOptions {
  string audit_tag = 50001;
  int32 priority = 50002;
}
`)
	appSrc := []byte(`edition = "2024";
package acme.app;

import "acme/dep.proto";

export message Order {
  string id = 1 [(
  int32 next_field = 0;
}
`)
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/dep.proto": depSrc,
			"acme/app.proto": appSrc,
		}),
		Files:                  []string{"acme/dep.proto", "acme/app.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		b.Fatal(err)
	}
	snap := ws.Snapshot()
	optOff := strings.Index(string(appSrc), "[(") + 2
	numOff := strings.Index(string(appSrc), "= 0") + 2
	if _, err := snap.Completions("acme/app.proto", optOff); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	for b.Loop() {
		items, err := snap.Completions("acme/app.proto", optOff)
		if err != nil {
			b.Fatal(err)
		}
		sug, ok, err := snap.SuggestFieldNumber("acme/app.proto", numOff)
		if err != nil || !ok {
			b.Fatal(err)
		}
		runtime.KeepAlive(items)
		runtime.KeepAlive(sug)
	}
}
