package workspace

import (
	"fmt"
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
