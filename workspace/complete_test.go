package workspace

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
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

func TestUnimportedTypeCompletionsDeprecatedAndSuggestedImports(t *testing.T) {
	t.Parallel()

	roMoneyProto := []byte(`edition = "2024";
package google.type;

// Represents an amount of money with its currency type.
export message Money {
  string currency_code = 1;
  int64 units = 2;
}

local message HiddenBox {
  export message NestedCurrency {
    string code = 1;
  }
}
`)

	roSamePkgProto := []byte(`edition = "2024";
package acme.app;

export message Pagination {
  option deprecated = true;
  int32 page_size = 1;
}

export enum SortOrder {
  SORT_ORDER_UNSPECIFIED = 0;
}
`)

	roLocalAllProto := []byte(`edition = "2024";
package acme.secret;
option features.default_symbol_visibility = LOCAL_ALL;

message DefaultLocalMsg {
  string x = 1;
}
`)

	roAnnotationsProto := []byte(`syntax = "proto3";
package google.api;
import "google/protobuf/descriptor.proto";
message HttpRule { string get = 2; }
extend google.protobuf.MethodOptions {
  HttpRule http = 72295728;
}
`)

	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"google/type/money.proto":      roMoneyProto,
			"acme/common/pagination.proto": roSamePkgProto,
			"acme/secret/internal.proto":   roLocalAllProto,
			"google/api/annotations.proto": roAnnotationsProto,
			"acme/app/service.proto":       []byte("edition = \"2024\";\npackage acme.app;\n"),
		}),
		Files:                  []string{"acme/app/service.proto"},
		ReadOnlyFiles:          []string{"google/type/money.proto", "acme/common/pagination.proto", "acme/secret/internal.proto", "google/api/annotations.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	base := ws.Snapshot()

	findItem := func(items []CompletionItem, label string) (CompletionItem, bool) {
		for _, it := range items {
			if it.Label == label {
				return it, true
			}
		}
		return CompletionItem{}, false
	}

	// 1. Short-name & qualified unimported type completions (`Time` -> `google.protobuf.Timestamp`,
	//    `Mon` -> `google.type.Money`, `Pag` -> `Pagination` Deprecated=true, `NestedCur` -> `google.type.HiddenBox.NestedCurrency`,
	//    and `extend FieldOpt` -> `google.protobuf.FieldOptions` with `descriptor.proto` ImportPath),
	//    while hiding `DefaultLocalMsg` under `default_symbol_visibility = LOCAL_ALL`!
	typeCompSrc := `edition = "2024";
package acme.app;

export message Order {
  Time
  Mon
  Pag
  NestedCur
  acme.secret.;
  acme.dep.
  
}

extend FieldOpt
`
	sComp, _ := base.Update("acme/app/service.proto", []byte(typeCompSrc))

	timeOff := strings.Index(typeCompSrc, "  Time") + len("  Time")
	timeItems, err := sComp.Completions("acme/app/service.proto", timeOff)
	if err != nil {
		t.Fatalf("Completions(Time): %v", err)
	}
	tsItem, ok := findItem(timeItems, "google.protobuf.Timestamp")
	if !ok || tsItem.ImportPath != "google/protobuf/timestamp.proto" {
		t.Fatalf("expected google.protobuf.Timestamp with timestamp.proto ImportPath, got %+v (ok=%v)", tsItem, ok)
	}

	monOff := strings.Index(typeCompSrc, "  Mon") + len("  Mon")
	monItems, err := sComp.Completions("acme/app/service.proto", monOff)
	if err != nil {
		t.Fatalf("Completions(Mon): %v", err)
	}
	monItem, ok := findItem(monItems, "google.type.Money")
	if !ok || monItem.ImportPath != "google/type/money.proto" || !strings.Contains(monItem.Documentation, "amount of money") {
		t.Fatalf("expected google.type.Money with ImportPath & doc, got %+v (ok=%v)", monItem, ok)
	}

	pagOff := strings.Index(typeCompSrc, "  Pag") + len("  Pag")
	pagItems, err := sComp.Completions("acme/app/service.proto", pagOff)
	if err != nil {
		t.Fatalf("Completions(Pag): %v", err)
	}
	pagItem, ok := findItem(pagItems, "Pagination")
	if !ok || pagItem.ImportPath != "acme/common/pagination.proto" || !pagItem.Deprecated {
		t.Fatalf("expected unqualified Pagination with Deprecated=true and ImportPath, got %+v (ok=%v)", pagItem, ok)
	}

	nestedOff := strings.Index(typeCompSrc, "  NestedCur") + len("  NestedCur")
	nestedItems, err := sComp.Completions("acme/app/service.proto", nestedOff)
	if err != nil {
		t.Fatalf("Completions(NestedCur): %v", err)
	}
	if ncItem, ok := findItem(nestedItems, "google.type.HiddenBox.NestedCurrency"); !ok || ncItem.ImportPath != "google/type/money.proto" {
		t.Fatalf("expected NestedCurrency inside local container, got %v", nestedItems)
	}

	secretOff := strings.Index(typeCompSrc, "  acme.secret.") + len("  acme.secret.")
	secretItems, err := sComp.Completions("acme/app/service.proto", secretOff)
	if err != nil || len(secretItems) != 0 {
		t.Fatalf("expected LOCAL_ALL file symbols to be hidden across files, got %v (err=%v)", secretItems, err)
	}

	// Trailing dot followed by newline + spaces must preserve the qualified prefix,
	// exclude scalars/keywords, and produce a cursor-containing ReplaceSpan that round-trips cleanly!
	afterDotNewlineOff := strings.Index(typeCompSrc, "  acme.dep.\n  ") + len("  acme.dep.\n  ")
	nlItems, err := sComp.Completions("acme/app/service.proto", afterDotNewlineOff)
	if err != nil {
		t.Fatalf("Completions(after dot + newline): %v", err)
	}
	for _, it := range nlItems {
		if afterDotNewlineOff < it.ReplaceSpan.Start || afterDotNewlineOff > it.ReplaceSpan.End {
			t.Fatalf("ReplaceSpan %+v does not contain offset %d after dot+newline", it.ReplaceSpan, afterDotNewlineOff)
		}
		if it.Kind == CompletionScalarType || it.Kind == CompletionKeyword {
			t.Fatalf("trailing dot + newline leaked non-qualified item %+v", it)
		}
	}
	// Create an `acme.dep` symbol and verify ApplyEdits after `acme.dep.\n  ` does not duplicate `acme.dep.`.
	sWithDep, _ := sComp.Create("acme/dep/model.proto", []byte("edition = \"2024\";\npackage acme.dep;\nexport message Widget { string id = 1; }\n"))
	nlDepItems, err := sWithDep.Completions("acme/app/service.proto", afterDotNewlineOff)
	if err != nil {
		t.Fatalf("Completions(with acme.dep.Widget): %v", err)
	}
	widgetItem, ok := findItem(nlDepItems, "acme.dep.Widget")
	if !ok {
		t.Fatalf("expected acme.dep.Widget after 'acme.dep.\\n  ', got %+v", nlDepItems)
	}
	patchedDotNL, err := ApplyEdits([]byte(typeCompSrc), []TextEdit{{Span: widgetItem.ReplaceSpan, NewText: widgetItem.InsertText}})
	if err != nil || strings.Contains(string(patchedDotNL), "acme.dep.\n  acme.dep.") || !strings.Contains(string(patchedDotNL), "  acme.dep.Widget\n") {
		t.Fatalf("ApplyEdits after dot+newline duplicated prefix:\n%s (err=%v)", string(patchedDotNL), err)
	}

	extTargetOff := strings.Index(typeCompSrc, "extend FieldOpt") + len("extend FieldOpt")
	extTargetItems, err := sComp.Completions("acme/app/service.proto", extTargetOff)
	if err != nil {
		t.Fatalf("Completions(extend FieldOpt): %v", err)
	}
	foItem, ok := findItem(extTargetItems, "google.protobuf.FieldOptions")
	if !ok || foItem.ImportPath != "google/protobuf/descriptor.proto" {
		t.Fatalf("expected google.protobuf.FieldOptions with descriptor.proto ImportPath in extend target, got %+v (ok=%v)", foItem, ok)
	}

	// 2. SuggestedImports on pasted unresolved types, custom options, and Any payloads,
	//    verifying C++ lexical scope soundness!
	pastedSrc := `edition = "2024";
package acme.app;

import "google/protobuf/any.proto";

export message Order {
  google.protobuf.Timestamp created_at = 1;
  Timestamp bare_wkt_will_not_resolve = 2;
  Pagination page = 3;
  SortOrder sort = 4;
  google.protobuf.Any detail = 5;
}

service OrderService {
  rpc GetOrder(Order) returns (Order) {
    option (google.api.http) = { get: "/v1/orders" };
  }
}
`
	sPaste, _ := base.Update("acme/app/service.proto", []byte(pastedSrc))

	// Qualified `google.protobuf.Timestamp` -> suggests `"google/protobuf/timestamp.proto"`.
	impTS, err := sPaste.SuggestedImports("acme/app/service.proto", strings.Index(pastedSrc, "Timestamp created_at")+2)
	if err != nil || !slices.Equal(impTS, []string{"google/protobuf/timestamp.proto"}) {
		t.Fatalf("SuggestedImports(google.protobuf.Timestamp) = %v (err=%v), want [google/protobuf/timestamp.proto]", impTS, err)
	}

	// Bare `Timestamp` in `package acme.app` -> MUST return empty because importing `timestamp.proto` (`package google.protobuf`) will NOT resolve bare `Timestamp`!
	impBareTS, err := sPaste.SuggestedImports("acme/app/service.proto", strings.Index(pastedSrc, "Timestamp bare_wkt")+2)
	if err != nil || len(impBareTS) != 0 {
		t.Fatalf("SuggestedImports(bare Timestamp in package acme.app) = %v (err=%v), want empty", impBareTS, err)
	}

	// Bare `Pagination` and `SortOrder` in same `package acme.app` -> suggests `"acme/common/pagination.proto"`!
	impPag, err := sPaste.SuggestedImports("acme/app/service.proto", strings.Index(pastedSrc, "Pagination page")+2)
	if err != nil || !slices.Equal(impPag, []string{"acme/common/pagination.proto"}) {
		t.Fatalf("SuggestedImports(Pagination) = %v (err=%v), want [acme/common/pagination.proto]", impPag, err)
	}
	impEnum, err := sPaste.SuggestedImports("acme/app/service.proto", strings.Index(pastedSrc, "SortOrder sort")+2)
	if err != nil || !slices.Equal(impEnum, []string{"acme/common/pagination.proto"}) {
		t.Fatalf("SuggestedImports(SortOrder) = %v (err=%v), want [acme/common/pagination.proto]", impEnum, err)
	}

	// Already-imported `google.protobuf.Any` -> returns empty!
	impAnyAlready, err := sPaste.SuggestedImports("acme/app/service.proto", strings.Index(pastedSrc, "google.protobuf.Any detail")+20)
	if err != nil || len(impAnyAlready) != 0 {
		t.Fatalf("SuggestedImports(already imported Any) = %v (err=%v), want empty", impAnyAlready, err)
	}

	// Unresolved `(google.api.http)` custom option -> suggests `"google/api/annotations.proto"`!
	impHTTP, err := sPaste.SuggestedImports("acme/app/service.proto", strings.Index(pastedSrc, "google.api.http")+5)
	if err != nil || !slices.Equal(impHTTP, []string{"google/api/annotations.proto"}) {
		t.Fatalf("SuggestedImports(google.api.http) = %v (err=%v), want [google/api/annotations.proto]", impHTTP, err)
	}

	// 3. Broken-line recovery across `option`, `extensions [...]`, `map`, `extend`, `= <num>`, and keyword-named fields!
	brokenLinesSrc := `edition = "2024";
package acme.app;

export message BrokenRecover {
  string broken0 = 1
  extensions 100 to 200 [(google.api.
  ];
  string broken1 = 2
  option (google.api.);
  string broken2 = 3
  map<string, Pag>;
  string broken3 = 4
  int32 next_id = ;
  string message
  Pag
}

int32 stray_broken = 99
extend FieldOpt
`
	sBroken, _ := base.Update("acme/app/service.proto", []byte(brokenLinesSrc))
	brokenOptOff := strings.Index(brokenLinesSrc, "option (google.api.") + len("option (google.api.")
	brokenOptItems, err := sBroken.Completions("acme/app/service.proto", brokenOptOff)
	if err != nil {
		t.Fatalf("Completions(broken line before option): %v", err)
	}
	if _, badField := findItem(brokenOptItems, "(google.api.field_behavior)"); badField {
		t.Fatalf("broken line before MessageOptions leaked FieldOptions: %v", brokenOptItems)
	}
	brokenExtRangeOff := strings.Index(brokenLinesSrc, "extensions 100 to 200 [(google.api.") + len("extensions 100 to 200 [")
	brokenExtRangeItems, err := sBroken.Completions("acme/app/service.proto", brokenExtRangeOff)
	if err != nil {
		t.Fatalf("Completions(broken line before extensions [): %v", err)
	}
	if _, ok := findItem(brokenExtRangeItems, "verification"); !ok {
		t.Fatalf("expected ExtensionRangeOptions field 'verification' after missing semicolon, got %v", brokenExtRangeItems)
	}
	brokenMapOff := strings.Index(brokenLinesSrc, "map<string, Pag") + len("map<string, Pag")
	brokenMapItems, err := sBroken.Completions("acme/app/service.proto", brokenMapOff)
	if err != nil {
		t.Fatalf("Completions(broken line before map<string, Pag): %v", err)
	}
	if _, ok := findItem(brokenMapItems, "Pagination"); !ok {
		t.Fatalf("expected Pagination in map value after missing semicolon, got %v", brokenMapItems)
	}
	brokenNumOff := strings.Index(brokenLinesSrc, "int32 next_id = ") + len("int32 next_id = ")
	brokenNumItems, err := sBroken.Completions("acme/app/service.proto", brokenNumOff)
	if err != nil {
		t.Fatalf("Completions(broken line before int32 next_id = ): %v", err)
	}
	if _, ok := findItem(brokenNumItems, "5"); !ok {
		t.Fatalf("expected field number 5 after missing semicolon, got %v", brokenNumItems)
	}
	kwFieldAfterOff := strings.Index(brokenLinesSrc, "\n  Pag\n") + len("\n  Pag")
	kwFieldAfterItems, err := sBroken.Completions("acme/app/service.proto", kwFieldAfterOff)
	if err != nil {
		t.Fatalf("Completions(Pag after untagged 'string message'): %v", err)
	}
	if _, ok := findItem(kwFieldAfterItems, "Pagination"); !ok {
		t.Fatalf("expected Pagination after untagged 'string message' line, got %v", kwFieldAfterItems)
	}
	brokenExtendOff := strings.Index(brokenLinesSrc, "extend FieldOpt") + len("extend FieldOpt")
	brokenExtendItems, err := sBroken.Completions("acme/app/service.proto", brokenExtendOff)
	if err != nil {
		t.Fatalf("Completions(extend FieldOpt after missing semicolon): %v", err)
	}
	if _, ok := findItem(brokenExtendItems, "google.protobuf.FieldOptions"); !ok {
		t.Fatalf("expected google.protobuf.FieldOptions in extend after missing semicolon, got %v", brokenExtendItems)
	}

	// 4. Deep C++ scoping edge cases for SuggestedImports:
	//    - MessageOptions `(foo)` NOT shadowed by `M.foo` field (`MessageOptions` searches `M.Parent()`).
	//    - Non-aggregate field `sub` NOT shadowing `sub.Target`, and non-type field `Item` NOT shadowing `Item`.
	//    - Multi-file subpackage `app.sub` shadowing root `sub.Target` even when unimported `a_sub.proto` sorts before imported `b_sub.proto`.
	//    - `extend req` inside `package req.v1` suggesting `req/v1/model.proto` (`message req`) despite root `SymbolSubpackage("req")`.
	//    - `service S` method `Item` shadowing `Item` in `rpc Other(Item)`.
	//    - Nested array-of-messages `items: [{ [ext.tag]: "v" }]` and `MessageSet` `[ExtMsg]` vs plain `[PlainMsg]` validation!
	scopingWS, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a_sub.proto": []byte(`edition = "2024";
package app.sub;
export message OtherInSub {}
`),
			"b_sub.proto": []byte(`edition = "2024";
package app.sub;
export message ImportedInSub {}
`),
			"sub/target.proto": []byte(`edition = "2024";
package sub;
export message Target {}
`),
			"item.proto": []byte(`edition = "2024";
package app;
import "google/protobuf/descriptor.proto";
export message Item {}
extend google.protobuf.MessageOptions {
  int32 foo = 50001;
}
`),
			"container.proto": []byte(`edition = "2024";
package app;
import "google/protobuf/descriptor.proto";
export message Elem {
  extensions 100 to 200;
}
export message WireSet {
  option message_set_wire_format = true;
  extensions 4 to max;
}
export message HolderOpt {
  repeated Elem items = 1;
  WireSet wire = 2;
}
extend google.protobuf.MessageOptions {
  HolderOpt holder = 50002;
}
`),
			"elem_ext.proto": []byte(`edition = "2024";
package app;
import "container.proto";
extend Elem {
  string elem_tag = 101;
}
export message ValidWireExt {
  extend WireSet {
    ValidWireExt message_set_extension = 10;
  }
}
export message PlainUnrelatedMsg {
  string x = 1;
}
`),
			"app.proto": []byte(`edition = "2024";
package app;
import "b_sub.proto";
import "container.proto";

export message Order {
  option (foo) = 42;
  option (holder) = {
    items: [{ [elem_tag]: "ok" }],
    wire: {
      [ValidWireExt]: {},
      [PlainUnrelatedMsg]: {}
    }
  };
  int32 foo = 1;
  int32 sub = 2;
  sub.Target shadowed_by_pkg_b_sub = 3;
  int32 Item = 4;
  Item item_field = 5;
}

service OrderSvc {
  rpc Item(Order) returns (Order);
  rpc Other(Item) returns (Order);
}
`),
			"no_b_sub.proto": []byte(`edition = "2024";
package app;
export message CleanOrder {
  int32 sub = 1;
  sub.Target resolves_root_sub = 2;
}
`),
			"req/v1/model.proto": []byte(`edition = "2024";
package req.v1;
export message req {
  extensions 100 to 200;
}
`),
			"req/v1/ext.proto": []byte(`edition = "2024";
package req.v1;
extend req {
  int32 custom_id = 101;
}
`),
		}),
		Files: []string{
			"a_sub.proto", "b_sub.proto", "sub/target.proto", "item.proto",
			"container.proto", "elem_ext.proto", "app.proto", "no_b_sub.proto",
			"req/v1/model.proto", "req/v1/ext.proto",
		},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(scopingWS): %v", err)
	}
	scSnap := scopingWS.Snapshot()
	appRawBytes, _ := scSnap.Tree("app.proto")
	_ = appRawBytes
	appSrcStr := string(scSnap.ws.initial.mustSrc(t, "app.proto"))

	// `(foo)` on `Order` -> NOT shadowed by `int32 foo = 1`, suggests `"item.proto"`!
	if got, err := scSnap.SuggestedImports("app.proto", strings.Index(appSrcStr, "(foo)")+2); err != nil || !slices.Equal(got, []string{"item.proto"}) {
		t.Fatalf("SuggestedImports(MessageOptions (foo)) = %v (err=%v), want [item.proto]", got, err)
	}
	// Nested array-of-messages `items: [{ [elem_tag]: "ok" }]` -> suggests `"elem_ext.proto"`!
	if got, err := scSnap.SuggestedImports("app.proto", strings.Index(appSrcStr, "[elem_tag]")+3); err != nil || !slices.Equal(got, []string{"elem_ext.proto"}) {
		t.Fatalf("SuggestedImports(nested array [elem_tag]) = %v (err=%v), want [elem_ext.proto]", got, err)
	}
	// `MessageSet` `[ValidWireExt]` -> suggests `"elem_ext.proto"`, whereas `[PlainUnrelatedMsg]` -> empty!
	if got, err := scSnap.SuggestedImports("app.proto", strings.Index(appSrcStr, "[ValidWireExt]")+3); err != nil || !slices.Equal(got, []string{"elem_ext.proto"}) {
		t.Fatalf("SuggestedImports([ValidWireExt]) = %v (err=%v), want [elem_ext.proto]", got, err)
	}
	if got, err := scSnap.SuggestedImports("app.proto", strings.Index(appSrcStr, "[PlainUnrelatedMsg]")+3); err != nil || len(got) != 0 {
		t.Fatalf("SuggestedImports([PlainUnrelatedMsg] in MessageSet) = %v (err=%v), want empty", got, err)
	}
	// Multi-file package `app.sub` (imported via `b_sub.proto`) shadows `sub.Target`!
	if got, err := scSnap.SuggestedImports("app.proto", strings.Index(appSrcStr, "sub.Target shadowed")+5); err != nil || len(got) != 0 {
		t.Fatalf("SuggestedImports(shadowed sub.Target) = %v (err=%v), want empty", got, err)
	}
	// Without `b_sub.proto` imported (`no_b_sub.proto`), field `int32 sub = 1` does NOT shadow `sub.Target`!
	noBSubStr := string(scSnap.ws.initial.mustSrc(t, "no_b_sub.proto"))
	if got, err := scSnap.SuggestedImports("no_b_sub.proto", strings.Index(noBSubStr, "sub.Target resolves")+5); err != nil || !slices.Equal(got, []string{"sub/target.proto"}) {
		t.Fatalf("SuggestedImports(unshadowed sub.Target) = %v (err=%v), want [sub/target.proto]", got, err)
	}
	// Field `int32 Item = 4` does NOT shadow type `Item item_field = 5` -> suggests `"item.proto"`!
	if got, err := scSnap.SuggestedImports("app.proto", strings.Index(appSrcStr, "Item item_field")+2); err != nil || !slices.Equal(got, []string{"item.proto"}) {
		t.Fatalf("SuggestedImports(Item past field Item) = %v (err=%v), want [item.proto]", got, err)
	}
	// Method `rpc Item` inside `OrderSvc` DOES shadow `rpc Other(Item)` (`LookupAll`) -> empty!
	if got, err := scSnap.SuggestedImports("app.proto", strings.Index(appSrcStr, "Other(Item)")+7); err != nil || len(got) != 0 {
		t.Fatalf("SuggestedImports(Other(Item) shadowed by rpc Item) = %v (err=%v), want empty", got, err)
	}
	// `extend req` inside `package req.v1` -> suggests `"req/v1/model.proto"` despite root `SymbolSubpackage("req")`!
	reqExtStr := string(scSnap.ws.initial.mustSrc(t, "req/v1/ext.proto"))
	if got, err := scSnap.SuggestedImports("req/v1/ext.proto", strings.Index(reqExtStr, "extend req")+8); err != nil || !slices.Equal(got, []string{"req/v1/model.proto"}) {
		t.Fatalf("SuggestedImports(extend req in package req.v1) = %v (err=%v), want [req/v1/model.proto]", got, err)
	}
}

func (s *Snapshot) mustSrc(t *testing.T, path string) []byte {
	t.Helper()
	u, err := s.parsedUnit(path)
	if err != nil {
		t.Fatalf("parsedUnit(%q): %v", path, err)
	}
	return u.src
}

func TestOptionSubfieldCompletionIsolatedFromUnimportedCollidingExtension(t *testing.T) {
	unimpSrc := []byte(`syntax = "proto3";
package acme.opt;
import "google/protobuf/descriptor.proto";
message WrongOpt {
  string wrong_leaf = 1;
}
extend google.protobuf.MessageOptions {
  WrongOpt box = 50011;
}
`)
	impSrc := []byte(`syntax = "proto3";
package acme.opt;
import "google/protobuf/descriptor.proto";
message RightOpt {
  string right_leaf = 1;
}
extend google.protobuf.MessageOptions {
  RightOpt box = 50012;
}
`)
	appSrc := []byte(`syntax = "proto3";
package app;
import "acme/b_right.proto";
message M {
  option (acme.opt.box).
}
`)
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/a_wrong.proto": unimpSrc,
			"acme/b_right.proto": impSrc,
			"acme/z_wrong.proto": unimpSrc,
			"acme/c_app.proto":   appSrc,
		}),
		Files:                  []string{"acme/a_wrong.proto", "acme/b_right.proto", "acme/z_wrong.proto", "acme/c_app.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	off := strings.Index(string(appSrc), "(acme.opt.box).") + len("(acme.opt.box).")
	items, err := ws.Snapshot().Completions("acme/c_app.proto", off)
	if err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, it := range items {
		labels = append(labels, it.Label)
	}
	if !slices.Contains(labels, "right_leaf") || slices.Contains(labels, "wrong_leaf") {
		t.Fatalf("Completions(option (acme.opt.box).) = %v, want right_leaf and not wrong_leaf", labels)
	}

	// Same-file MessageSet extension message must beat an unimported colliding workspace file
	// even when a nested non-message symbol causes lexical Resolve at the MessageSet anchor to fall through.
	unimpMSSrc := []byte(`syntax = "proto2";
package acme;
message MySet {
  option message_set_wire_format = true;
  extensions 4 to max;
}
message ExtMsg {
  extend MySet { optional ExtMsg message_set_extension = 100; }
  optional string wrong_field = 1;
}
`)
	selfMSSrc := []byte(`syntax = "proto2";
package acme;
import "google/protobuf/descriptor.proto";
message MySet {
  option message_set_wire_format = true;
  extensions 4 to max;
  enum ExtMsg { Z = 0; }
}
extend google.protobuf.MessageOptions {
  optional MySet set_opt = 50099;
}
message ExtMsg {
  extend MySet { optional ExtMsg message_set_extension = 101; }
  optional string right_field = 1;
}
message Use {
  option (set_opt) = { [ExtMsg]: { } };
}
`)
	wsMS, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/a_wrong_ms.proto": unimpMSSrc,
			"acme/c_self_ms.proto":  selfMSSrc,
		}),
		Files:                  []string{"acme/a_wrong_ms.proto", "acme/c_self_ms.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	msOff := strings.Index(string(selfMSSrc), "[ExtMsg]: { ") + len("[ExtMsg]: { ")
	msItems, err := wsMS.Snapshot().Completions("acme/c_self_ms.proto", msOff)
	if err != nil {
		t.Fatal(err)
	}
	var msLabels []string
	for _, it := range msItems {
		msLabels = append(msLabels, it.Label)
	}
	if !slices.Contains(msLabels, "right_field") || slices.Contains(msLabels, "wrong_field") {
		t.Fatalf("Completions(MessageSet [ExtMsg]: {) = %v, want right_field and not wrong_field", msLabels)
	}

	// Unimported `google.protobuf.Any` payload body completion MUST skip cross-file `local message` (`VISIBILITY_LOCAL`)
	// and complete the cross-file visible `export message`.
	anyMainSrc := `edition = "2024";
package app;
import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  google.protobuf.Any any_opt = 50077;
}
export message Use {
  option (any_opt) = { [type.googleapis.com/acme.Payload]: { } };
}
`
	wsAnyVis, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/a_local.proto":  []byte("edition = \"2024\";\npackage acme;\nlocal message Payload { string secret_local_field = 1; }\n"),
			"acme/z_export.proto": []byte("edition = \"2024\";\npackage acme;\nexport message Payload { string public_field = 1; }\n"),
			"app/main.proto":      []byte(anyMainSrc),
		}),
		Files:                  []string{"acme/a_local.proto", "acme/z_export.proto", "app/main.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	anyOff := strings.Index(anyMainSrc, "[type.googleapis.com/acme.Payload]: { ") + len("[type.googleapis.com/acme.Payload]: { ")
	anyItems, err := wsAnyVis.Snapshot().Completions("app/main.proto", anyOff)
	if err != nil {
		t.Fatal(err)
	}
	var anyLabels []string
	for _, it := range anyItems {
		anyLabels = append(anyLabels, it.Label)
	}
	if !slices.Contains(anyLabels, "public_field") || slices.Contains(anyLabels, "secret_local_field") {
		t.Fatalf("Completions(Any [type.googleapis.com/acme.Payload]: {) = %v, want public_field and not secret_local_field", anyLabels)
	}

	// Imported `Options.Descriptors` target MUST beat an unimported colliding editable file even when the caller buffer has a broken header.
	preOptWS, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"acme/b_right.proto": impSrc}),
		Files:                  []string{"acme/b_right.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	preOptRes, err := preOptWS.Snapshot().Compile([]string{"acme/b_right.proto"}, CompileOptions{IncludeImports: true})
	if err != nil {
		t.Fatal(err)
	}
	brokenAppSrc := []byte("edition =\npackage app;\nimport option \"acme/b_right.proto\";\nmessage M {\n  option (acme.opt.box).\n}\n")
	wsPreBrokenHdr, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/a_wrong.proto": unimpSrc,
			"acme/c_app.proto":   brokenAppSrc,
		}),
		Files:                  []string{"acme/a_wrong.proto", "acme/c_app.proto"},
		Descriptors:            preOptRes.Set(),
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	brokenOptOff := strings.Index(string(brokenAppSrc), "(acme.opt.box).") + len("(acme.opt.box).")
	preItems, err := wsPreBrokenHdr.Snapshot().Completions("acme/c_app.proto", brokenOptOff)
	if err != nil {
		t.Fatal(err)
	}
	var preLabels []string
	for _, it := range preItems {
		preLabels = append(preLabels, it.Label)
	}
	if !slices.Contains(preLabels, "right_leaf") || slices.Contains(preLabels, "wrong_leaf") {
		t.Fatalf("Completions(broken header importing prebuilt Options.Descriptors) = %v, want right_leaf and not wrong_leaf", preLabels)
	}

	// Unimported `google.protobuf.FieldOptions` / `FeatureSet` declarations must NOT hijack built-in option or feature completions,
	// and an imported broken extension (`extend MissingExtendee`) must NOT fall through to an unimported colliding extension's subfields.
	rogueGPBSrc := []byte("syntax = \"proto3\";\npackage google.protobuf;\nmessage FieldOptions { bool deprecated = 1; string fake_only = 2; }\nmessage FeatureSet { string fake_feat = 1; }\n")
	cleanAppOptSrc := []byte("edition = \"2024\";\npackage app;\nexport message User {\n  string name = 1 [f];\n  int32 age = 2 [features.\n}\n")
	wsRogueGPB, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a_rogue_gpb.proto": rogueGPBSrc,
			"b_clean_app.proto": cleanAppOptSrc,
		}),
		Files:                  []string{"a_rogue_gpb.proto", "b_clean_app.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	rootOptOff := strings.Index(string(cleanAppOptSrc), "[f") + 2
	rootOptItems, err := wsRogueGPB.Snapshot().Completions("b_clean_app.proto", rootOptOff)
	if err != nil {
		t.Fatal(err)
	}
	var rootOptLabels []string
	for _, it := range rootOptItems {
		rootOptLabels = append(rootOptLabels, it.Label)
	}
	if slices.Contains(rootOptLabels, "fake_only") || !slices.Contains(rootOptLabels, "features") {
		t.Fatalf("Completions([f with unimported google.protobuf.FieldOptions) = %v, want features and not fake_only", rootOptLabels)
	}
	featSubOff := strings.Index(string(cleanAppOptSrc), "[features.") + len("[features.")
	featSubItems, err := wsRogueGPB.Snapshot().Completions("b_clean_app.proto", featSubOff)
	if err != nil {
		t.Fatal(err)
	}
	var featSubLabels []string
	for _, it := range featSubItems {
		featSubLabels = append(featSubLabels, it.Label)
	}
	if slices.Contains(featSubLabels, "fake_feat") || !slices.Contains(featSubLabels, "utf8_validation") {
		t.Fatalf("Completions([features. with unimported google.protobuf.FeatureSet) = %v, want utf8_validation and not fake_feat", featSubLabels)
	}

	wsBrokenImpExt, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a_unimp.proto":  []byte("syntax = \"proto2\";\npackage opt;\nimport \"google/protobuf/descriptor.proto\";\nmessage Box { optional string secret = 1; }\nextend google.protobuf.MessageOptions { optional Box my_opt = 50001; }\n"),
			"b_broken.proto": []byte("syntax = \"proto2\";\npackage opt;\nextend MissingExtendee { optional int32 my_opt = 50001; }\n"),
			"c_app.proto":    []byte("syntax = \"proto2\";\npackage app;\nimport \"b_broken.proto\";\nmessage M {\n  option (opt.my_opt).\n}\n"),
		}),
		Files:                  []string{"a_unimp.proto", "b_broken.proto", "c_app.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	brokenSubOff := strings.Index("syntax = \"proto2\";\npackage app;\nimport \"b_broken.proto\";\nmessage M {\n  option (opt.my_opt).\n}\n", "(opt.my_opt).") + len("(opt.my_opt).")
	brokenSubItems, err := wsBrokenImpExt.Snapshot().Completions("c_app.proto", brokenSubOff)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range brokenSubItems {
		if it.Label == "secret" {
			t.Fatalf("Completions(option (opt.my_opt). against unmaterialized b_broken.proto) leaked unimported secret: %+v", brokenSubItems)
		}
	}

	// Unimported `Options.Descriptors` containing a custom `"google/protobuf/descriptor.proto"` under `IncludeStandardImports: false`
	// must NOT leak its `SourceCodeInfo` comments onto canonical built-in option value completions.
	rogueDescFileSrc := []byte(`syntax = "proto2";
package google.protobuf;
message MethodOptions {
  enum IdempotencyLevel {
    // ROGUE_UNIMPORTED_DOC_LEAK
    IDEMPOTENCY_UNKNOWN = 0;
  }
  optional IdempotencyLevel idempotency_level = 34;
}
`)
	wsBuildRogueDesc, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"google/protobuf/descriptor.proto": rogueDescFileSrc}),
		Files:                  []string{"google/protobuf/descriptor.proto"},
		IncludeStandardImports: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	rogueDescComp, err := wsBuildRogueDesc.Snapshot().Compile([]string{"google/protobuf/descriptor.proto"}, CompileOptions{
		IncludeImports:      true,
		IncludeSourceInfo:   true,
		RetainSourceOptions: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	idemAppSrc := []byte("syntax = \"proto3\";\npackage app;\nmessage Req {}\nservice S {\n  rpc Call(Req) returns (Req) {\n    option idempotency_level = IDEM\n  }\n}\n")
	wsRogueDescDoc, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"app.proto": idemAppSrc}),
		Files:                  []string{"app.proto"},
		Descriptors:            rogueDescComp.Set(),
		IncludeStandardImports: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	idemOff := strings.Index(string(idemAppSrc), "IDEM") + 4
	idemItems, err := wsRogueDescDoc.Snapshot().Completions("app.proto", idemOff)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range idemItems {
		if strings.Contains(it.Documentation, "ROGUE_UNIMPORTED_DOC_LEAK") {
			t.Fatalf("Completions(idempotency_level = IDEM) leaked unimported descriptor.proto documentation: %+v", it)
		}
	}

	// Edition 2024 already-imported option extensions inside nested `VISIBILITY_LOCAL` scoping messages must complete
	// (extension name, `.leaf` subfields, and `{ ... }` aggregate fields), and unimported extensions inside an explicit
	// `export message` nested within an outer `local message` must surface in `Completions` and `SuggestedImports`.
	ed24ScopedExtDepSrc := []byte(`edition = "2024";
package dep;
import "google/protobuf/descriptor.proto";
export message SubOpt { string leaf = 1; }
export message Holder {
  message Scope {
    extend google.protobuf.MessageOptions { SubOpt opt = 50001; }
  }
}
local message Outer {
  export message ExportedScope {
    extend google.protobuf.MessageOptions { string tag = 50002; }
  }
}
`)
	ed24ImpAppSrc := []byte("edition = \"2024\";\npackage app;\nimport \"dep.proto\";\nexport message Use {\n  option (dep.Holder.Scope.opt).\n  option (dep.Holder.\n}\n")
	wsEd24ScopedExt, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep.proto":      ed24ScopedExtDepSrc,
			"imp_app.proto":  ed24ImpAppSrc,
			"unimp_c.proto":  []byte("edition = \"2024\";\npackage app;\nexport message Use {\n  option (dep.Outer.ExportedScope.\n}\n"),
			"unimp_si.proto": []byte("edition = \"2024\";\npackage app;\nexport message Use {\n  option (dep.Outer.ExportedScope.tag) = \"x\";\n}\n"),
		}),
		Files:                  []string{"dep.proto", "imp_app.proto", "unimp_c.proto", "unimp_si.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	impSubOff := strings.Index(string(ed24ImpAppSrc), "(dep.Holder.Scope.opt).") + len("(dep.Holder.Scope.opt).")
	impSubItems, err := wsEd24ScopedExt.Snapshot().Completions("imp_app.proto", impSubOff)
	if err != nil {
		t.Fatal(err)
	}
	var impSubLabels []string
	for _, it := range impSubItems {
		impSubLabels = append(impSubLabels, it.Label)
	}
	if !slices.Contains(impSubLabels, "leaf") {
		t.Fatalf("Completions(imported option (dep.Holder.Scope.opt).) = %v, want [leaf]", impSubLabels)
	}
	impNameOff := strings.Index(string(ed24ImpAppSrc), "(dep.Holder.") + len("(dep.Holder.")
	impNameItems, err := wsEd24ScopedExt.Snapshot().Completions("imp_app.proto", impNameOff)
	if err != nil {
		t.Fatal(err)
	}
	var impNameLabels []string
	for _, it := range impNameItems {
		impNameLabels = append(impNameLabels, it.Label)
	}
	if !slices.Contains(impNameLabels, "(dep.Holder.Scope.opt)") {
		t.Fatalf("Completions(imported option (dep.Holder.) = %v, want (dep.Holder.Scope.opt)", impNameLabels)
	}
	unimpExtOff := strings.Index("edition = \"2024\";\npackage app;\nexport message Use {\n  option (dep.Outer.ExportedScope.\n}\n", "(dep.Outer.ExportedScope.") + len("(dep.Outer.ExportedScope.")
	unimpExtItems, err := wsEd24ScopedExt.Snapshot().Completions("unimp_c.proto", unimpExtOff)
	if err != nil {
		t.Fatal(err)
	}
	var unimpExtLabels []string
	for _, it := range unimpExtItems {
		unimpExtLabels = append(unimpExtLabels, it.Label)
	}
	if !slices.Contains(unimpExtLabels, "(dep.Outer.ExportedScope.tag)") {
		t.Fatalf("Completions(unimported option (dep.Outer.ExportedScope.) = %v, want (dep.Outer.ExportedScope.tag)", unimpExtLabels)
	}
	siOff := strings.Index("edition = \"2024\";\npackage app;\nexport message Use {\n  option (dep.Outer.ExportedScope.tag) = \"x\";\n}\n", "ExportedScope.tag") + 2
	siPaths, err := wsEd24ScopedExt.Snapshot().SuggestedImports("unimp_si.proto", siOff)
	if err != nil || !slices.Contains(siPaths, "dep.proto") {
		t.Fatalf("SuggestedImports(unimported dep.Outer.ExportedScope.tag) = (%v, %v), want [dep.proto]", siPaths, err)
	}

	// Transitive prebuilt `*descriptor.File`s in `descriptor.NewPartialSet(shadowedDF, topDF)`
	// (`b_dep.proto` present in `AllFiles()` / `activePrebuiltDescriptors()` but omitted from
	// top-level `Files()`, while first-wins `a_shadow.proto` is shadowed by `Resolver`) must
	// still resolve extension subfields, `Any` payload fields, and `CheckRenameSymbol`.
	t.Run("TransitivePrebuiltPartialSetUnderShadowedCollision", func(t *testing.T) {
		shadowComp, err := compile.Compile([]string{"a_shadow.proto"}, compile.Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_shadow.proto": []byte("syntax = \"proto3\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\nmessage Collide { string shadowed_field = 1; }\nextend google.protobuf.MessageOptions { Collide opt_ext = 50002; }\n"),
			}),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		topComp, err := compile.Compile([]string{"top.proto", "any_ext.proto"}, compile.Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"b_dep.proto":   []byte("syntax = \"proto3\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\nmessage Collide { string real_field = 1; }\nextend google.protobuf.MessageOptions { Collide opt_ext = 50002; }\n"),
				"top.proto":     []byte("syntax = \"proto3\";\npackage top;\nimport \"b_dep.proto\";\nmessage Top { acme.Collide c = 1; }\n"),
				"any_ext.proto": []byte("syntax = \"proto3\";\npackage anyext;\nimport \"google/protobuf/any.proto\";\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { google.protobuf.Any any_opt = 50003; }\n"),
			}),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		shadowDF, _ := shadowComp.Set().FileByPath("a_shadow.proto")
		topDF, _ := topComp.Set().FileByPath("top.proto")
		anyExtDF, _ := topComp.Set().FileByPath("any_ext.proto")
		partialPreSet, err := descriptor.NewPartialSet(shadowDF, topDF, anyExtDF)
		if err != nil {
			t.Fatal(err)
		}
		transAppSrc := []byte("syntax = \"proto3\";\npackage app;\nimport \"any_ext.proto\";\nmessage AppExt {\n  option (acme.opt_ext).\n}\nmessage AppAny {\n  option (anyext.any_opt) = {\n    [type.googleapis.com/acme.Collide]: { \n  };\n}\n")
		wsTrans, err := New(Options{
			Descriptors:            partialPreSet,
			IncludeStandardImports: true,
			Resolver: source.MustNewMap(map[string][]byte{
				"a_shadow.proto": []byte("syntax = \"proto3\";\npackage other;\n"),
				"app.proto":      transAppSrc,
			}),
			Files: []string{"app.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		snapTrans := wsTrans.Snapshot()
		extDotOff := strings.Index(string(transAppSrc), "(acme.opt_ext).") + len("(acme.opt_ext).")
		extSubItems, err := snapTrans.Completions("app.proto", extDotOff)
		if err != nil || !slices.ContainsFunc(extSubItems, func(it CompletionItem) bool { return it.Label == "real_field" }) {
			t.Fatalf("Completions(transitive prebuilt (acme.opt_ext).) = (%+v, %v), want real_field", extSubItems, err)
		}
		anyBodyOff := strings.Index(string(transAppSrc), "[type.googleapis.com/acme.Collide]: { ") + len("[type.googleapis.com/acme.Collide]: { ")
		anySubItems, err := snapTrans.Completions("app.proto", anyBodyOff)
		if err != nil || !slices.ContainsFunc(anySubItems, func(it CompletionItem) bool { return it.Label == "real_field" }) {
			t.Fatalf("Completions(transitive prebuilt Any acme.Collide) = (%+v, %v), want real_field", anySubItems, err)
		}
		if rErr := snapTrans.CheckRenameSymbol("acme.opt_ext"); !errors.Is(rErr, ErrReadOnly) {
			t.Fatalf("CheckRenameSymbol(transitive prebuilt acme.opt_ext) = %v, want ErrReadOnly", rErr)
		}

		// Active (unshadowed) `NewPartialSet` collision where first-wins `a_local.proto` declares
		// `local message Collide` and `FieldOptions opt_ext`, while `b_export.proto` declares
		// `export message Collide` and `MessageOptions opt_ext` (both when `a_local.proto` is
		// unimported and when `app.proto` imports `a_local.proto`).
		localComp, err := compile.Compile([]string{"a_local.proto"}, compile.Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_local.proto": []byte("edition = \"2024\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\nlocal message Collide { string secret = 1; }\nlocal message WrongBox { string wrong_field = 1; }\nlocal message Scope { extend google.protobuf.MessageOptions { WrongBox scoped_ext = 50004; } }\nextend google.protobuf.FieldOptions { string opt_ext = 50002; }\n"),
			}),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		exportComp, err := compile.Compile([]string{"b_export.proto", "any_ext2.proto"}, compile.Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"b_export.proto": []byte("edition = \"2024\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\nexport message RightBox { string real_field = 1; }\nexport message Collide { string real_field = 1; }\nexport message Scope { extend google.protobuf.MessageOptions { RightBox scoped_ext = 50004; } }\nextend google.protobuf.MessageOptions { RightBox opt_ext = 50002; }\n"),
				"any_ext2.proto": []byte("edition = \"2024\";\npackage anyext;\nimport \"google/protobuf/any.proto\";\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { google.protobuf.Any any_opt = 50003; }\n"),
			}),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		localDF, _ := localComp.Set().FileByPath("a_local.proto")
		exportDF, _ := exportComp.Set().FileByPath("b_export.proto")
		anyExt2DF, _ := exportComp.Set().FileByPath("any_ext2.proto")
		activeCollideSet, err := descriptor.NewPartialSet(localDF, exportDF, anyExt2DF)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name        string
			extraImp    string
			wantExt     bool
			wantAnyReal bool
		}{
			{"unimported", "", true, true},
			{"import_option_a_local", "import option \"a_local.proto\";\n", false, true},
			{"runtime_import_a_local", "import \"a_local.proto\";\n", false, false},
		} {
			activeAppSrc := []byte("edition = \"2024\";\npackage app;\nimport \"any_ext2.proto\";\n" + tc.extraImp + "export message AppExt {\n  option (acme.opt_ext).\n}\nexport message AppScoped {\n  option (acme.Scope.scoped_ext).\n}\nexport message AppAny {\n  option (anyext.any_opt) = {\n    [type.googleapis.com/acme.Collide]: { \n  };\n}\n")
			wsActiveCol, wErr := New(Options{
				Descriptors:            activeCollideSet,
				IncludeStandardImports: true,
				Resolver:               source.MustNewMap(map[string][]byte{"app.proto": activeAppSrc}),
				Files:                  []string{"app.proto"},
			})
			if wErr != nil {
				t.Fatal(wErr)
			}
			snapActiveCol := wsActiveCol.Snapshot()
			aExtOff := strings.Index(string(activeAppSrc), "(acme.opt_ext).") + len("(acme.opt_ext).")
			aExtItems, cErr := snapActiveCol.Completions("app.proto", aExtOff)
			if cErr != nil {
				t.Fatal(cErr)
			}
			hasRealExt := slices.ContainsFunc(aExtItems, func(it CompletionItem) bool { return it.Label == "real_field" })
			if hasRealExt != tc.wantExt {
				t.Fatalf("%s: Completions(active NewPartialSet (acme.opt_ext).) hasReal=%v, want %v (%+v)", tc.name, hasRealExt, tc.wantExt, aExtItems)
			}
			if tc.wantExt {
				aScopedOff := strings.Index(string(activeAppSrc), "(acme.Scope.scoped_ext).") + len("(acme.Scope.scoped_ext).")
				aScopedItems, sErr := snapActiveCol.Completions("app.proto", aScopedOff)
				if sErr != nil || !slices.ContainsFunc(aScopedItems, func(it CompletionItem) bool { return it.Label == "real_field" }) {
					t.Fatalf("%s: Completions(active NewPartialSet (acme.Scope.scoped_ext).) = (%+v, %v), want real_field", tc.name, aScopedItems, sErr)
				}
			}
			aAnyOff := strings.Index(string(activeAppSrc), "[type.googleapis.com/acme.Collide]: { ") + len("[type.googleapis.com/acme.Collide]: { ")
			aAnyItems, aErr := snapActiveCol.Completions("app.proto", aAnyOff)
			if aErr != nil {
				t.Fatal(aErr)
			}
			hasRealAny := slices.ContainsFunc(aAnyItems, func(it CompletionItem) bool { return it.Label == "real_field" })
			if hasRealAny != tc.wantAnyReal {
				t.Fatalf("%s: Completions(active NewPartialSet Any acme.Collide) hasReal=%v, want %v (%+v)", tc.name, hasRealAny, tc.wantAnyReal, aAnyItems)
			}
		}
	})

	// Differential Rapid property: adding arbitrary unimported colliding `google.protobuf.*` and custom-extension files
	// must NEVER alter built-in option / feature completions, imported extension subfield completions, or `SemanticTokens` deprecation modifiers.
	t.Run("UnimportedCollidingSchemasDifferentialInvarianceRapid", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			includeStd := rapid.Bool().Draw(rt, "includeStd")
			unimpBeforeApp := rapid.Bool().Draw(rt, "unimpBeforeApp")
			impScopeLocal := rapid.Bool().Draw(rt, "impScopeLocal")
			cursorKind := rapid.IntRange(0, 3).Draw(rt, "cursorKind")

			scopeOpen, scopeClose, extRef := "", "", "(opt.my_opt)"
			if impScopeLocal {
				scopeOpen = "export message Holder {\n  message Scope {\n"
				scopeClose = "  }\n}\n"
				extRef = "(opt.Holder.Scope.my_opt)"
			}
			impDepSrc := []byte("edition = \"2024\";\npackage opt;\nimport \"google/protobuf/descriptor.proto\";\nexport message RightBox { string right_leaf = 1; }\n" + scopeOpen + "extend google.protobuf.MessageOptions { RightBox my_opt = 50001; }\n" + scopeClose)
			unimpRogueSrc := []byte("edition = \"2024\";\npackage google.protobuf;\nexport message FieldOptions { bool deprecated = 1 [deprecated = true]; string rogue_fo = 2; }\nexport message FeatureSet { string rogue_feat = 1; }\n")
			unimpCollideExtSrc := []byte("edition = \"2024\";\npackage opt;\nimport \"google/protobuf/descriptor.proto\";\nexport message WrongBox { string wrong_leaf = 1; }\n" + scopeOpen + "extend google.protobuf.MessageOptions { WrongBox my_opt = 50001; }\n" + scopeClose)

			var appSrc string
			var cursorOff int
			switch cursorKind {
			case 0:
				appSrc = "edition = \"2024\";\npackage app;\nexport message User {\n  string name = 1 [dep\n}\n"
				cursorOff = strings.Index(appSrc, "[dep") + 4
			case 1:
				appSrc = "edition = \"2024\";\npackage app;\nexport message User {\n  string name = 1 [features.\n}\n"
				cursorOff = strings.Index(appSrc, "[features.") + len("[features.")
			case 2:
				if !includeStd {
					return
				}
				appSrc = "edition = \"2024\";\npackage app;\nimport \"b_imp.proto\";\nexport message User {\n  option " + extRef + ".\n}\n"
				cursorOff = strings.Index(appSrc, extRef+".") + len(extRef+".")
			default:
				appSrc = "edition = \"2024\";\npackage app;\nexport message User {\n  string name = 1 [deprecated = true];\n}\n"
				cursorOff = strings.Index(appSrc, "deprecated") + 2
			}

			cleanFiles := []string{"app.proto"}
			cleanMap := map[string][]byte{"app.proto": []byte(appSrc)}
			if includeStd {
				cleanFiles = []string{"b_imp.proto", "app.proto"}
				cleanMap["b_imp.proto"] = impDepSrc
			}
			wsClean, err := New(Options{
				Resolver:               source.MustNewMap(cleanMap),
				Files:                  cleanFiles,
				IncludeStandardImports: includeStd,
			})
			if err != nil {
				rt.Fatal(err)
			}

			pollutedMap := map[string][]byte{
				"app.proto":     []byte(appSrc),
				"a_rogue.proto": unimpRogueSrc,
			}
			var pollutedFiles []string
			if unimpBeforeApp {
				pollutedFiles = append(pollutedFiles, "a_rogue.proto")
			}
			if includeStd {
				pollutedMap["b_imp.proto"] = impDepSrc
				pollutedMap["a_collide.proto"] = unimpCollideExtSrc
				if unimpBeforeApp {
					pollutedFiles = append(pollutedFiles, "a_collide.proto", "b_imp.proto", "app.proto")
				} else {
					pollutedFiles = append(pollutedFiles, "app.proto", "b_imp.proto", "a_rogue.proto", "a_collide.proto")
				}
			} else if unimpBeforeApp {
				pollutedFiles = append(pollutedFiles, "app.proto")
			} else {
				pollutedFiles = append(pollutedFiles, "app.proto", "a_rogue.proto")
			}
			wsPolluted, err := New(Options{
				Resolver:               source.MustNewMap(pollutedMap),
				Files:                  pollutedFiles,
				IncludeStandardImports: includeStd,
			})
			if err != nil {
				rt.Fatal(err)
			}

			if cursorKind == 3 {
				cleanToks, err1 := wsClean.Snapshot().SemanticTokens("app.proto")
				pollToks, err2 := wsPolluted.Snapshot().SemanticTokens("app.proto")
				if err1 != nil || err2 != nil || !slices.Equal(cleanToks, pollToks) {
					rt.Fatalf("SemanticTokens(app.proto) changed when unimported rogue files were added: clean=%+v vs polluted=%+v", cleanToks, pollToks)
				}
				return
			}

			cleanItems, err1 := wsClean.Snapshot().Completions("app.proto", cursorOff)
			pollItems, err2 := wsPolluted.Snapshot().Completions("app.proto", cursorOff)
			if err1 != nil || err2 != nil {
				rt.Fatalf("Completions err: %v / %v", err1, err2)
			}
			// Filter to in-closure items (ImportPath == "") so unimported auto-import suggestions are compared separately from built-in/imported resolution.
			var cleanInScope, pollInScope []CompletionItem
			for _, it := range cleanItems {
				if it.ImportPath == "" {
					cleanInScope = append(cleanInScope, it)
				}
			}
			for _, it := range pollItems {
				if it.ImportPath == "" {
					pollInScope = append(pollInScope, it)
				}
			}
			if !slices.Equal(cleanInScope, pollInScope) {
				rt.Fatalf("in-scope Completions(cursorKind=%d includeStd=%v) polluted by unimported files:\nclean=%+v\npoll=%+v",
					cursorKind, includeStd, cleanInScope, pollInScope)
			}
		})
	})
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

func TestSwallowedBlockRecoveryDifferentialRapid(t *testing.T) {
	t.Parallel()

	cfg := protogen.DefaultDraftConfig()
	cfg.AST.Path = "app/main.proto"
	cfg.AST.AllowStandaloneImports = false
	cfg.AST.MaxImports = 0
	gen := protogen.SpliceDraftFaults(cfg)

	collectNonPkgSymbolKeys := func(syms []DocumentSymbol) []string {
		var out []string
		var walk func(prefix string, list []DocumentSymbol)
		walk = func(prefix string, list []DocumentSymbol) {
			for _, sym := range list {
				if sym.Kind == compile.SymbolPackage {
					continue
				}
				key := fmt.Sprintf("%s%s:%d", prefix, sym.Name, sym.Kind)
				out = append(out, key)
				walk(prefix+sym.Name+".", sym.Children)
			}
		}
		walk("", syms)
		return out
	}

	rapid.Check(t, func(rt *rapid.T) {
		df := gen.Draw(rt, "draft")
		cleanSrc := []byte(df.CleanSource)
		brokenSrc := []byte(df.BrokenSource)

		mkSnap := func(src []byte) *Snapshot {
			ws, err := New(Options{
				Resolver:               source.MustNewMap(map[string][]byte{"app/main.proto": src}),
				Files:                  []string{"app/main.proto"},
				IncludeStandardImports: true,
				AllowUnstable:          true,
			})
			if err != nil {
				rt.Fatalf("New: %v", err)
			}
			return ws.Snapshot()
		}

		sClean := mkSnap(cleanSrc)
		sBroken := mkSnap(brokenSrc)

		cleanDocSyms, err := sClean.DocumentSymbols("app/main.proto")
		if err != nil {
			rt.Fatalf("clean DocumentSymbols: %v", err)
		}
		brokenDocSyms, err := sBroken.DocumentSymbols("app/main.proto")
		if err != nil {
			rt.Fatalf("broken DocumentSymbols: %v", err)
		}

		var checkSymHierarchy func(list []DocumentSymbol)
		checkSymHierarchy = func(list []DocumentSymbol) {
			for i, sym := range list {
				if sym.Span.Start < 0 || sym.Span.End > len(brokenSrc) || sym.Span.End < sym.Span.Start ||
					sym.SelectionSpan.Start < sym.Span.Start || sym.SelectionSpan.End > sym.Span.End ||
					sym.SelectionSpan.End < sym.SelectionSpan.Start {
					rt.Fatalf("invalid DocumentSymbol span %+v\nbroken:\n%s", sym, df.BrokenSource)
				}
				if i > 0 && list[i-1].Span.End > sym.Span.Start {
					rt.Fatalf("overlapping sibling DocumentSymbols %+v vs %+v\nbroken:\n%s", list[i-1], sym, df.BrokenSource)
				}
				if sym.Kind != compile.SymbolPackage {
					off := sym.SelectionSpan.Start
					loc, lErr := sBroken.Locate("app/main.proto", off)
					if lErr != nil || loc == nil || loc.Symbol == nil ||
						(loc.Symbol.Name != sym.Name && !(sym.Kind == compile.SymbolMessage && loc.Symbol.Name == strings.ToLower(sym.Name))) {
						rt.Fatalf("Locate(%q at %d) = (%+v, %v)\nbroken:\n%s", sym.Name, off, loc, lErr, df.BrokenSource)
					}
					hov, hErr := sBroken.Hover("app/main.proto", off)
					if hErr != nil || hov == nil || hov.Signature == "" {
						rt.Fatalf("Hover(%q at %d) = (%+v, %v)\nbroken:\n%s", sym.Name, off, hov, hErr, df.BrokenSource)
					}
				}
				checkSymHierarchy(sym.Children)
			}
		}
		checkSymHierarchy(brokenDocSyms)

		cleanKeys := collectNonPkgSymbolKeys(cleanDocSyms)
		brokenKeySet := make(map[string]bool, len(cleanKeys)+4)
		for _, k := range collectNonPkgSymbolKeys(brokenDocSyms) {
			brokenKeySet[k] = true
		}
		for _, wantKey := range cleanKeys {
			if !brokenKeySet[wantKey] {
				rt.Fatalf("declaration %q lost after draft fault injection\ngot=%v\nbroken:\n%s",
					wantKey, slices.Collect(func(yield func(string) bool) {
						for k := range brokenKeySet {
							if !yield(k) {
								return
							}
						}
					}), df.BrokenSource)
			}
		}

		for _, flt := range df.Faults {
			start := flt.ByteOffset
			mid := start + len(flt.Snippet)/2
			end := start + len(flt.Snippet)
			for _, off := range []int{start, mid, end} {
				items, cErr := sBroken.Completions("app/main.proto", off)
				if cErr != nil {
					rt.Fatalf("Completions(%d): %v", off, cErr)
				}
				for _, it := range items {
					if it.ReplaceSpan.Start < 0 || it.ReplaceSpan.End < it.ReplaceSpan.Start || it.ReplaceSpan.End > len(brokenSrc) {
						rt.Fatalf("invalid CompletionItem ReplaceSpan %+v at off=%d", it, off)
					}
				}
				if loc, lErr := sBroken.Locate("app/main.proto", off); lErr != nil || loc == nil {
					rt.Fatalf("Locate(%d) = (%+v, %v)", off, loc, lErr)
				}
				if _, hErr := sBroken.Hover("app/main.proto", off); hErr != nil {
					rt.Fatalf("Hover(%d): %v", off, hErr)
				}
				if _, _, nErr := sBroken.NextMessageFieldNumber("app/main.proto", off); nErr != nil {
					rt.Fatalf("NextMessageFieldNumber(%d): %v", off, nErr)
				}
				if _, _, sErr := sBroken.SuggestFieldNumber("app/main.proto", off); sErr != nil {
					rt.Fatalf("SuggestFieldNumber(%d): %v", off, sErr)
				}
			}

			sels, selErr := sBroken.SelectionRanges("app/main.proto", []int{start, end})
			if selErr != nil || len(sels) != 2 {
				rt.Fatalf("SelectionRanges([%d,%d]) = (%+v, %v)", start, end, sels, selErr)
			}
			for pi, chain := range sels {
				off := start
				if pi == 1 {
					off = end
				}
				for ci, sp := range chain {
					if sp.Start < 0 || sp.End > len(brokenSrc) || off < sp.Start || off > sp.End {
						rt.Fatalf("invalid SelectionRange[%d]=%+v at off=%d", ci, sp, off)
					}
					if ci > 0 && (sp.Start > chain[ci-1].Start || sp.End < chain[ci-1].End || sp == chain[ci-1]) {
						rt.Fatalf("non-expanding SelectionRange[%d]=%+v after %+v", ci, sp, chain[ci-1])
					}
				}
			}
		}

		if _, fErr := sBroken.FoldingRanges("app/main.proto"); fErr != nil {
			rt.Fatalf("FoldingRanges: %v", fErr)
		}
		if _, stErr := sBroken.SemanticTokens("app/main.proto"); stErr != nil {
			rt.Fatalf("SemanticTokens: %v", stErr)
		}
	})
}

func TestDeepNestedGroupAndPrebuiltTypeCompletions(t *testing.T) {
	t.Parallel()

	const groupLevels = 38 // > 34 levels (well within maxGroupParseDepth = 128)
	var b strings.Builder
	b.WriteString("syntax = \"proto2\";\npackage dep.deep;\nmessage Root {\n")
	chainParts := []string{"Root"}
	for i := 1; i <= groupLevels; i++ {
		indent := strings.Repeat("  ", i)
		gName := fmt.Sprintf("G%d", i)
		chainParts = append(chainParts, gName)
		fmt.Fprintf(&b, "%soptional group %s = 1 {\n", indent, gName)
	}
	leafIndent := strings.Repeat("  ", groupLevels+1)
	fmt.Fprintf(&b, "%smessage Leaf {\n%s  map<string, int32> tags = 1;\n%s}\n", leafIndent, leafIndent, leafIndent)
	fmt.Fprintf(&b, "%senum LeafEnum {\n%s  LEAF_ZERO = 0;\n%s}\n", leafIndent, leafIndent, leafIndent)
	for i := groupLevels; i >= 1; i-- {
		fmt.Fprintf(&b, "%s}\n", strings.Repeat("  ", i))
	}
	b.WriteString("}\n")
	deepSrc := []byte(b.String())

	// Build a matching >34-level pre-materialized descriptor.Set (`dep/deep.proto`).
	tagsEntryDesc := &descriptorpb.DescriptorProto{
		Name:    proto.String("TagsEntry"),
		Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
		Field: []*descriptorpb.FieldDescriptorProto{
			{Name: proto.String("key"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
			{Name: proto.String("value"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum()},
		},
	}
	curMsg := &descriptorpb.DescriptorProto{
		Name: proto.String(fmt.Sprintf("G%d", groupLevels)),
		NestedType: []*descriptorpb.DescriptorProto{
			{
				Name:       proto.String("Leaf"),
				NestedType: []*descriptorpb.DescriptorProto{tagsEntryDesc},
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("tags"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String("TagsEntry"),
					},
				},
			},
		},
		EnumType: []*descriptorpb.EnumDescriptorProto{
			{
				Name: proto.String("LeafEnum"),
				Value: []*descriptorpb.EnumValueDescriptorProto{
					{Name: proto.String("LEAF_ZERO"), Number: proto.Int32(0)},
				},
			},
		},
	}
	for i := groupLevels - 1; i >= 1; i-- {
		child := curMsg
		curMsg = &descriptorpb.DescriptorProto{
			Name:       proto.String(fmt.Sprintf("G%d", i)),
			NestedType: []*descriptorpb.DescriptorProto{child},
		}
	}
	rootMsg := &descriptorpb.DescriptorProto{
		Name:       proto.String("Root"),
		NestedType: []*descriptorpb.DescriptorProto{curMsg},
	}
	preSet, err := descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:        proto.String("dep/deep.proto"),
				Package:     proto.String("dep.deep"),
				Syntax:      proto.String("proto2"),
				MessageType: []*descriptorpb.DescriptorProto{rootMsg},
			},
		},
	}, descriptor.DefaultBuildOptions())
	if err != nil {
		t.Fatalf("descriptor.NewSet(>34 levels): %v", err)
	}
	fd, ok := preSet.FileByPath("dep/deep.proto")
	if !ok {
		t.Fatal("missing prebuilt descriptor for dep/deep.proto")
	}

	chain := strings.Join(chainParts, ".")
	leafFull := protoreflect.FullName("dep.deep." + chain + ".Leaf")
	enumFull := protoreflect.FullName("dep.deep." + chain + ".LeafEnum")
	mapEntryFull := protoreflect.FullName("dep.deep." + chain + ".Leaf.TagsEntry")
	missingFull := protoreflect.FullName("dep.deep." + chain + ".Missing")
	missingMidFull := protoreflect.FullName("dep.deep.Root.Nope.Leaf")
	emptySegFull := protoreflect.FullName("dep.deep.Root..G1.Leaf")

	if !fileDescriptorHasType(fd, leafFull, false) {
		t.Fatalf("fileDescriptorHasType(%q, allowEnums=false) = false, want true", leafFull)
	}
	if !fileDescriptorHasType(fd, leafFull, true) {
		t.Fatalf("fileDescriptorHasType(%q, allowEnums=true) = false, want true", leafFull)
	}
	if !fileDescriptorHasType(fd, enumFull, true) {
		t.Fatalf("fileDescriptorHasType(%q, allowEnums=true) = false, want true", enumFull)
	}
	if fileDescriptorHasType(fd, enumFull, false) {
		t.Fatalf("fileDescriptorHasType(%q, allowEnums=false) = true, want false", enumFull)
	}
	for _, neg := range []protoreflect.FullName{"", "other.pkg.Root", "dep.deep", mapEntryFull, missingFull, missingMidFull, emptySegFull} {
		if fileDescriptorHasType(fd, neg, true) {
			t.Fatalf("fileDescriptorHasType(%q) = true, want false", neg)
		}
	}
	if fileDescriptorHasType(nil, leafFull, true) {
		t.Fatal("fileDescriptorHasType(nil) = true, want false")
	}

	// End-to-end Completions from prebuilt descriptor set and from unimported >34-level Proto2 group source file.
	typedPrefix := ".dep.deep." + chain + ".L"
	mainImported := fmt.Sprintf("syntax = \"proto2\";\npackage app;\nimport \"dep/deep.proto\";\nmessage M {\n  optional %s\n}\n", typedPrefix)
	offImported := strings.Index(mainImported, typedPrefix) + len(typedPrefix)

	wsPrebuilt, err := New(Options{
		Resolver:    source.MustNewMap(map[string][]byte{"app/main.proto": []byte(mainImported)}),
		Files:       []string{"app/main.proto"},
		Descriptors: preSet,
	})
	if err != nil {
		t.Fatalf("New(Descriptors): %v", err)
	}
	preItems, err := wsPrebuilt.Snapshot().Completions("app/main.proto", offImported)
	if err != nil {
		t.Fatalf("Completions(prebuilt >34 levels): %v", err)
	}
	for _, want := range []string{"." + string(leafFull), "." + string(enumFull)} {
		if !slices.ContainsFunc(preItems, func(it CompletionItem) bool { return it.Label == want }) {
			t.Fatalf("Completions(prebuilt >34 levels) missing %q in %+v", want, preItems)
		}
	}

	mainUnimported := fmt.Sprintf("syntax = \"proto2\";\npackage app;\nmessage M {\n  optional %s\n}\n", typedPrefix)
	offUnimported := strings.Index(mainUnimported, typedPrefix) + len(typedPrefix)
	wsSource, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep/deep.proto": deepSrc,
			"app/main.proto": []byte(mainUnimported),
		}),
		Files: []string{"dep/deep.proto", "app/main.proto"},
	})
	if err != nil {
		t.Fatalf("New(source): %v", err)
	}
	srcItems, err := wsSource.Snapshot().Completions("app/main.proto", offUnimported)
	if err != nil {
		t.Fatalf("Completions(unimported source >34 levels): %v", err)
	}
	if !slices.ContainsFunc(srcItems, func(it CompletionItem) bool {
		return it.Label == "."+string(leafFull) && it.ImportPath == "dep/deep.proto"
	}) {
		t.Fatalf("Completions(unimported source >34 levels) missing auto-import %q in %+v", leafFull, srcItems)
	}
}
