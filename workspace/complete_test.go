package workspace

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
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

	type tagInterval struct {
		lo int32
		hi int32
	}

	mergeDisjointIntervals := func(raw []tagInterval) []tagInterval {
		if len(raw) == 0 {
			return nil
		}
		sorted := slices.Clone(raw)
		slices.SortFunc(sorted, func(a, b tagInterval) int {
			if a.lo != b.lo {
				if a.lo < b.lo {
					return -1
				}
				return 1
			}
			if a.hi < b.hi {
				return -1
			}
			if a.hi > b.hi {
				return 1
			}
			return 0
		})
		out := make([]tagInterval, 0, len(sorted))
		for _, iv := range sorted {
			if len(out) > 0 && iv.lo <= out[len(out)-1].hi+1 {
				if iv.hi > out[len(out)-1].hi {
					out[len(out)-1].hi = iv.hi
				}
				continue
			}
			out = append(out, iv)
		}
		return out
	}

	inIntervals := func(tag int32, ivs []tagInterval) bool {
		for _, iv := range ivs {
			if tag >= iv.lo && tag <= iv.hi {
				return true
			}
		}
		return false
	}

	checkCandidateTag := func(tb fatalCheckTB, reserved []tagInterval, fields []int32, want int32) {
		tb.Helper()
		var body strings.Builder
		body.WriteString("syntax = \"proto3\";\npackage p;\nmessage M {\n")
		for _, iv := range reserved {
			if iv.lo == iv.hi {
				fmt.Fprintf(&body, "  reserved %d;\n", iv.lo)
			} else {
				fmt.Fprintf(&body, "  reserved %d to %d;\n", iv.lo, iv.hi)
			}
		}
		for idx, fnum := range fields {
			fmt.Fprintf(&body, "  int32 f_%d = %d;\n", idx, fnum)
		}
		body.WriteString("  string candidate = ")
		src := []byte(body.String())

		ws, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"m.proto": src}),
			Files:                  []string{"m.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			tb.Fatalf("New: %v", err)
		}
		items, err := ws.Snapshot().Completions("m.proto", len(src))
		if err != nil {
			tb.Fatalf("Completions error: %v", err)
		}
		if len(items) != 1 || items[0].Kind != CompletionFieldNumber {
			tb.Fatalf("expected 1 CompletionFieldNumber item, got %v", items)
		}
		if items[0].InsertText != fmt.Sprintf("%d", want) {
			tb.Fatalf("got next field number %q, want %d\nsrc:\n%s", items[0].InsertText, want, body.String())
		}
	}

	// Deterministic 19000..19999 boundary checks.
	checkCandidateTag(t, []tagInterval{{1, 18999}}, nil, 20000)
	checkCandidateTag(t, []tagInterval{{1, 18998}}, []int32{18999}, 20000)
	checkCandidateTag(t, []tagInterval{{1, 18998}}, []int32{20000}, 18999)
	checkCandidateTag(t, []tagInterval{{1, 18999}, {20000, 20005}}, nil, 20006)

	rangeGen := rapid.OneOf(
		rapid.Custom(func(rt *rapid.T) tagInterval {
			lo := rapid.Int32Range(1, 20).Draw(rt, "low_lo")
			w := rapid.Int32Range(0, 5).Draw(rt, "low_w")
			return tagInterval{lo: lo, hi: lo + w}
		}),
		rapid.Custom(func(rt *rapid.T) tagInterval {
			hi := rapid.Int32Range(18990, 20005).Draw(rt, "span_hi")
			return tagInterval{lo: 1, hi: hi}
		}),
		rapid.Custom(func(rt *rapid.T) tagInterval {
			lo := rapid.Int32Range(18990, 20010).Draw(rt, "high_lo")
			w := rapid.Int32Range(0, 5).Draw(rt, "high_w")
			return tagInterval{lo: lo, hi: lo + w}
		}),
	)
	fieldTagGen := rapid.OneOf(
		rapid.Int32Range(1, 30),
		rapid.Int32Range(18990, 18999),
		rapid.Int32Range(20000, 20015),
	)

	rapid.Check(t, func(rt *rapid.T) {
		rawRanges := rapid.SliceOfN(rangeGen, 0, 5).Draw(rt, "reserved_ranges")
		rawTags := rapid.SliceOfNDistinct(fieldTagGen, 0, 6, rapid.ID[int32]).Draw(rt, "field_tags")

		reserved := mergeDisjointIntervals(rawRanges)
		usedSet := make(map[int32]bool, len(rawTags))
		var fields []int32
		for _, tag := range rawTags {
			if !inIntervals(tag, reserved) {
				usedSet[tag] = true
				fields = append(fields, tag)
			}
		}

		want := int32(1)
		for {
			if want >= 19000 && want <= 19999 {
				want = 20000
				continue
			}
			if usedSet[want] || inIntervals(want, reserved) {
				want++
				continue
			}
			break
		}

		checkCandidateTag(rt, reserved, fields, want)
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

	// Differential invariance check: adding unimported colliding `google.protobuf.*` and custom-extension files
	// must NEVER alter built-in option / feature completions, imported extension subfield completions, or `SemanticTokens`.
	t.Run("UnimportedCollidingSchemasDifferentialInvarianceRapid", func(t *testing.T) {
		filterInClosure := func(items []CompletionItem) []CompletionItem {
			var out []CompletionItem
			for _, it := range items {
				if it.ImportPath == "" && it.Kind != CompletionImportPath {
					out = append(out, it)
				}
			}
			return out
		}

		// 1. Exhaustive deterministic check across the finite 32-cell discrete matrix
		// (includeStd x unimpBeforeApp x impScopeLocal x cursorKind 0..3).
		for _, includeStd := range []bool{false, true} {
			for _, unimpBeforeApp := range []bool{false, true} {
				for _, impScopeLocal := range []bool{false, true} {
					for cursorKind := range 4 {
						if cursorKind == 2 && !includeStd {
							continue
						}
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
							t.Fatal(err)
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
							t.Fatal(err)
						}

						if cursorKind == 3 {
							cleanToks, err1 := wsClean.Snapshot().SemanticTokens("app.proto")
							pollToks, err2 := wsPolluted.Snapshot().SemanticTokens("app.proto")
							if err1 != nil || err2 != nil || !slices.Equal(cleanToks, pollToks) {
								t.Fatalf("SemanticTokens(app.proto) changed when unimported rogue files were added: clean=%+v vs polluted=%+v", cleanToks, pollToks)
							}
							continue
						}

						cleanItems, err1 := wsClean.Snapshot().Completions("app.proto", cursorOff)
						pollItems, err2 := wsPolluted.Snapshot().Completions("app.proto", cursorOff)
						if err1 != nil || err2 != nil {
							t.Fatalf("Completions err: %v / %v", err1, err2)
						}
						cleanInScope := filterInClosure(cleanItems)
						pollInScope := filterInClosure(pollItems)
						if !slices.Equal(cleanInScope, pollInScope) {
							t.Fatalf("in-scope Completions(cursorKind=%d includeStd=%v) polluted by unimported files:\nclean=%+v\npoll=%+v",
								cursorKind, includeStd, cleanInScope, pollInScope)
						}
					}
				}
			}
		}

		// 2. Generated multi-file SchemaDAGGen differential property with generated
		// unimported rogue colliding messages and extensions.
		dagCfg := protogen.DefaultDAGConfig()
		dagCfg.MinFiles = 1
		dagCfg.MaxFiles = 3
		dagCfg.MaxImportsPerFile = 2
		dagGen := protogen.SchemaDAGGen(dagCfg)

		rogueMsgPool := []string{"RogueAlpha", "RogueBeta", "RogueGamma", "RogueDelta", "RogueEpsilon"}

		rapid.Check(t, func(rt *rapid.T) {
			dag := dagGen.Draw(rt, "dag")
			includeStd := rapid.Bool().Draw(rt, "include_std")
			unimpBefore := rapid.Bool().Draw(rt, "unimp_before")
			rogueMsgs := rapid.SliceOfNDistinct(rapid.SampledFrom(rogueMsgPool), 1, 3, rapid.ID[string]).Draw(rt, "rogue_msgs")
			rogueExts := rapid.SliceOfNDistinct(protogen.IdentGen("rogue_ext"), 1, 3, rapid.ID[string]).Draw(rt, "rogue_exts")
			probeFrac := protogen.FracGen().Draw(rt, "probe_frac")

			cleanMap := dag.SourceMap()
			cleanFiles := slices.Clone(dag.EntryPaths)

			var wktRogue strings.Builder
			wktRogue.WriteString("edition = \"2024\";\npackage google.protobuf;\nexport message FieldOptions {\n  bool deprecated = 1 [deprecated = true];\n")
			for idx, extName := range rogueExts {
				fmt.Fprintf(&wktRogue, "  string %s = %d;\n", extName, idx+2)
			}
			wktRogue.WriteString("}\nexport message FeatureSet {\n")
			for idx, extName := range rogueExts {
				fmt.Fprintf(&wktRogue, "  string feat_%s = %d;\n", extName, idx+1)
			}
			wktRogue.WriteString("}\n")

			dep0 := dag.Files[0]
			var pkgRogue strings.Builder
			pkgRogue.WriteString("edition = \"2024\";\npackage " + dep0.Package + ";\n")
			if includeStd {
				pkgRogue.WriteString("import \"google/protobuf/descriptor.proto\";\n")
			}
			for _, dm := range dep0.Messages {
				fmt.Fprintf(&pkgRogue, "export message %s { string rogue_shadow = 1; }\n", dm.Name)
			}
			for _, rm := range rogueMsgs {
				fmt.Fprintf(&pkgRogue, "export message %s { string rogue_val = 1; }\n", rm)
			}
			if includeStd {
				pkgRogue.WriteString("extend google.protobuf.MessageOptions {\n")
				for idx, extName := range rogueExts {
					fmt.Fprintf(&pkgRogue, "  string %s = %d;\n", extName, 50200+idx)
				}
				pkgRogue.WriteString("}\n")
			}

			pollutedMap := dag.SourceMap()
			pollutedMap["rogue/a_wkt.proto"] = []byte(wktRogue.String())
			pollutedMap["rogue/a_pkg.proto"] = []byte(pkgRogue.String())
			roguePaths := []string{"rogue/a_wkt.proto", "rogue/a_pkg.proto"}
			var pollutedFiles []string
			if unimpBefore {
				pollutedFiles = slices.Concat(roguePaths, cleanFiles)
			} else {
				pollutedFiles = slices.Concat(cleanFiles, roguePaths)
			}

			wsClean, err := New(Options{
				Resolver:               source.MustNewMap(cleanMap),
				Files:                  cleanFiles,
				IncludeStandardImports: includeStd,
				AllowUnstable:          true,
			})
			if err != nil {
				rt.Fatalf("New(clean): %v", err)
			}
			wsPolluted, err := New(Options{
				Resolver:               source.MustNewMap(pollutedMap),
				Files:                  pollutedFiles,
				IncludeStandardImports: includeStd,
				AllowUnstable:          true,
			})
			if err != nil {
				rt.Fatalf("New(polluted): %v", err)
			}

			target := dag.Files[len(dag.Files)-1]
			sClean := wsClean.Snapshot()
			sPoll := wsPolluted.Snapshot()

			cleanToks, err1 := sClean.SemanticTokens(target.Path)
			pollToks, err2 := sPoll.SemanticTokens(target.Path)
			if err1 != nil || err2 != nil || !slices.Equal(cleanToks, pollToks) {
				rt.Fatalf("SemanticTokens(%s) polluted by unimported rogue files: clean=%+v vs poll=%+v",
					target.Path, cleanToks, pollToks)
			}

			arbitraryOff := protogen.ScaleFrac(probeFrac, len(target.Source)+1)
			cItems, err1 := sClean.Completions(target.Path, arbitraryOff)
			pItems, err2 := sPoll.Completions(target.Path, arbitraryOff)
			if err1 != nil || err2 != nil {
				rt.Fatalf("Completions(%s, %d) err: %v / %v", target.Path, arbitraryOff, err1, err2)
			}
			if !slices.Equal(filterInClosure(cItems), filterInClosure(pItems)) {
				rt.Fatalf("in-closure Completions(%s, %d) polluted by unimported rogue files:\nclean=%+v\npoll=%+v",
					target.Path, arbitraryOff, filterInClosure(cItems), filterInClosure(pItems))
			}

			// Also probe a draft type/option position inside target's first message body.
			if closeBrace := strings.LastIndex(target.Source, "\n}"); closeBrace >= 0 {
				draftSrc := []byte(target.Source[:closeBrace] + "\n  \n" + target.Source[closeBrace:])
				draftOff := closeBrace + 3
				sCleanDraft, err1 := sClean.Update(target.Path, draftSrc)
				sPollDraft, err2 := sPoll.Update(target.Path, draftSrc)
				if err1 != nil || err2 != nil {
					rt.Fatalf("Update(%s) err: %v / %v", target.Path, err1, err2)
				}
				dcItems, err1 := sCleanDraft.Completions(target.Path, draftOff)
				dpItems, err2 := sPollDraft.Completions(target.Path, draftOff)
				if err1 != nil || err2 != nil {
					rt.Fatalf("draft Completions(%s) err: %v / %v", target.Path, err1, err2)
				}
				if !slices.Equal(filterInClosure(dcItems), filterInClosure(dpItems)) {
					rt.Fatalf("draft in-closure Completions(%s) polluted by unimported rogue files:\nclean=%+v\npoll=%+v",
						target.Path, filterInClosure(dcItems), filterInClosure(dpItems))
				}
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
			rt.Helper()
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

func TestTypeCompletionsLexicalScopingIntermediateSuffixesAndServiceShadowing(t *testing.T) {
	t.Parallel()

	collectTypeLabels := func(items []CompletionItem) []string {
		var out []string
		for _, it := range items {
			if it.Kind == CompletionMessageType || it.Kind == CompletionEnumType {
				out = append(out, it.Label)
			}
		}
		return out
	}

	assertTypeCase := func(
		name string,
		files map[string][]byte,
		fileOrder []string,
		mainPath string,
		cursorAfter string,
		spliceTail string,
		wantPresent []string,
		wantAbsent []string,
	) []CompletionItem {
		t.Helper()
		mainSrc := string(files[mainPath])
		idx := strings.Index(mainSrc, cursorAfter)
		if idx < 0 {
			t.Fatalf("%s: marker %q not found in:\n%s", name, cursorAfter, mainSrc)
		}
		off := idx + len(cursorAfter)
		ws, err := New(Options{
			Resolver:               source.MustNewMap(files),
			Files:                  fileOrder,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("%s: New: %v", name, err)
		}
		snap := ws.Snapshot()
		items, err := snap.Completions(mainPath, off)
		if err != nil {
			t.Fatalf("%s: Completions: %v", name, err)
		}
		labels := collectTypeLabels(items)
		for _, want := range wantPresent {
			count := 0
			for _, lbl := range labels {
				if lbl == want {
					count++
				}
			}
			if count == 0 {
				t.Fatalf("%s: missing expected type completion %q in %v", name, want, labels)
			}
		}
		for _, bad := range wantAbsent {
			if slices.Contains(labels, bad) {
				t.Fatalf("%s: unexpected type completion %q in %v", name, bad, labels)
			}
		}
		if spliceTail != "" {
			for _, it := range items {
				if !slices.Contains(wantPresent, it.Label) {
					continue
				}
				edits := []TextEdit{{Span: it.ReplaceSpan, NewText: it.InsertText + spliceTail}}
				if it.ImportPath != "" {
					impEdit, already, okImp, pErr := snap.PlanImportEdit(mainPath, it.ImportPath)
					if pErr != nil || !okImp || already {
						t.Fatalf("%s: PlanImportEdit(%q) = (%+v, %v, %v, %v)", name, it.ImportPath, impEdit, already, okImp, pErr)
					}
					edits = append(edits, impEdit)
				}
				spliced, aErr := ApplyEdits(files[mainPath], edits)
				if aErr != nil {
					t.Fatalf("%s: ApplyEdits: %v", name, aErr)
				}
				resMap := make(map[string][]byte, len(files))
				for k, v := range files {
					resMap[k] = v
				}
				resMap[mainPath] = spliced
				if _, cErr := compile.Compile([]string{mainPath}, compile.Options{
					Resolver:               source.MustNewMap(resMap),
					IncludeStandardImports: true,
				}); cErr != nil {
					t.Fatalf("%s: spliced %q (import=%q) failed Compile: %v\nspliced:\n%s", name, it.Label, it.ImportPath, cErr, string(spliced))
				}
			}
		}
		return items
	}

	// 1. Intermediate relative suffixes (`Mid.Tar` -> `Mid.Target`, `Outer.Mid.Tar` -> `Outer.Mid.Target`, `v1.Tar` -> `v1.Target`).
	assertTypeCase(
		"intermediate_Mid_dot_Tar",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
package acme;
message Outer {
  message Mid {
    message Target {}
    message Use {
      Mid.Tar
    }
  }
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"Mid.Tar",
		" f = 1;",
		[]string{"Mid.Target"},
		[]string{"Target", "Outer.Mid.Target", "acme.Outer.Mid.Target"},
	)

	assertTypeCase(
		"intermediate_Outer_dot_Mid_dot_Tar",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
package acme;
message Outer {
  message Mid {
    message Target {}
    message Use {
      Outer.Mid.Tar
    }
  }
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"Outer.Mid.Tar",
		" f = 1;",
		[]string{"Outer.Mid.Target"},
		[]string{"Target", "Mid.Target", "acme.Outer.Mid.Target"},
	)

	assertTypeCase(
		"intermediate_pkg_v1_dot_Tar",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
package acme.v1;
message Target {}
message Use {
  v1.Tar
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"v1.Tar",
		" f = 1;",
		[]string{"v1.Target"},
		[]string{"Target", "acme.v1.Target"},
	)

	// 2. Nested message lexical shadowing (`Target` for `acme.Outer.Target` and `acme.Target` for outer `acme.Target`, without duplicate `Target`).
	shadowItems := assertTypeCase(
		"nested_message_shadowing_empty_prefix",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
package acme;
message Target {}
message Outer {
  message Target {}
  
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"  message Target {}\n  ",
		" f = 1;",
		[]string{"Target", "acme.Target"},
		nil,
	)
	targetCount := 0
	for _, it := range shadowItems {
		if it.Label == "Target" {
			targetCount++
		}
	}
	if targetCount != 1 {
		t.Fatalf("expected exactly 1 'Target' completion (inner acme.Outer.Target), got %d in %+v", targetCount, shadowItems)
	}

	assertTypeCase(
		"nested_message_shadowing_root_package_qualifies_to_leading_dot",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
message Target {}
message Outer {
  message Target {}
  Tar
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"  Tar",
		" f = 1;",
		[]string{"Target", ".Target"},
		nil,
	)

	// 3. `LookupTypes` (field & map value skip non-type field `int32 Target = 1`) vs `LookupAll` (`extend` shadowed by `int32 Target = 1`).
	assertTypeCase(
		"field_type_LookupTypes_skips_non_type_field",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto2";
package acme;
message Target {
  extensions 1 to 10;
}
message Outer {
  optional int32 Target = 1;
  optional Tar
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"optional Tar",
		" f = 2;",
		[]string{"Target"},
		[]string{"acme.Target"},
	)

	assertTypeCase(
		"map_value_LookupTypes_skips_non_type_field",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto2";
package acme;
message Target {
  extensions 1 to 10;
}
message Outer {
  optional int32 Target = 1;
  map<string, Tar
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"map<string, Tar",
		"> m = 2;",
		[]string{"Target"},
		[]string{"acme.Target"},
	)

	assertTypeCase(
		"extend_target_LookupAll_shadowed_by_non_type_field",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto2";
package acme;
message Target {
  extensions 1 to 10;
}
message Outer {
  optional int32 Target = 1;
  extend Tar
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"extend Tar",
		" { optional int32 ext_f = 2; }",
		[]string{"acme.Target"},
		[]string{"Target"},
	)

	// 4. Repeated-package self-shadowing (`package acme.acme`) and dotted-prefix negative control (`acme.a` must not leak `beta`).
	assertTypeCase(
		"repeated_pkg_acme_dot_acme_dot_qualifies_to_rooted",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
package acme.acme;
message Target {}
message Use {
  acme.acme.
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"  acme.acme.",
		" f = 1;",
		[]string{".acme.acme.Target"},
		[]string{"acme.acme.Target"},
	)

	assertTypeCase(
		"explicit_leading_dot_prefix_filters_non_matching_siblings",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
package acme.acme;
message Target {}
message Other {}
message Use {
  .acme.acme.Tar
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"  .acme.acme.Tar",
		" f = 1;",
		[]string{".acme.acme.Target"},
		[]string{".acme.acme.Other", ".acme.acme.Use"},
	)

	assertTypeCase(
		"repeated_pkg_acme_dot_a_does_not_leak_unrelated_beta",
		map[string][]byte{
			"main.proto": []byte(`edition = "2024";
package acme.acme;
option features.enforce_naming_style = STYLE_LEGACY;
export message alpha {}
export message beta {}
export message Use {
  acme.a
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"  acme.a",
		" f = 1;",
		[]string{"acme.alpha"},
		[]string{"beta", "acme.beta", "acme.acme.beta", ".acme.acme.beta", "alpha"},
	)

	assertTypeCase(
		"cross_pkg_acme_other_acme_dot_a_does_not_leak_acme_acme_Beta",
		map[string][]byte{
			"alpha.proto": []byte(`edition = "2024";
package acme.alpha;
export message AlphaType {}
`),
			"beta.proto": []byte(`edition = "2024";
package acme.acme;
export message Beta {}
`),
			"gamma.proto": []byte(`edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
export message acme_beta {}
`),
			"main.proto": []byte(`edition = "2024";
package acme.other;
import "alpha.proto";
import "beta.proto";
import "gamma.proto";
export message Use {
  acme.a
}
`),
		},
		[]string{"alpha.proto", "beta.proto", "gamma.proto", "main.proto"},
		"main.proto",
		"  acme.a",
		" f = 1;",
		[]string{".acme.alpha.AlphaType", ".acme.acme_beta"},
		[]string{"acme.alpha.AlphaType", "acme.acme_beta", "Beta", "acme.Beta", "acme.acme.Beta", ".acme.acme.Beta"},
	)

	assertTypeCase(
		"repeated_pkg_nested_Outer_acme_dot_acme_dot_O_qualifies_to_rooted",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
package acme.acme;
message Outer {
  message Target {}
  acme.acme.O
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"  acme.acme.O",
		" f = 1;",
		[]string{".acme.acme.Outer", ".acme.acme.Outer.Target"},
		[]string{"acme.acme.Outer", "acme.acme.Outer.Target", "Outer.Target", "Target"},
	)

	assertTypeCase(
		"nested_Mid_shadowing_Outer_at_Outer_dot_M_qualifies_outward_to_package",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
package app.v1;
message Outer {
  message Mid {
    message Outer {}
    message Target {}
    Outer.M
  }
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"    Outer.M",
		" f = 1;",
		[]string{"app.v1.Outer.Mid", "app.v1.Outer.Mid.Target"},
		[]string{"Outer.Mid", "Outer.Mid.Target", "v1.Outer.Mid.Target", "Mid.Target", "Target"},
	)

	// 5. `service S` method shadowing (`rpc Item(...)` shadows bare `Item` in `rpc Other(<cursor>)` under `serviceScope` + `LookupAll`).
	assertTypeCase(
		"service_rpc_method_shadows_same_named_message_compile_clean",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
package acme;
message Item {}
service S {
  rpc Item(acme.Item) returns (acme.Item);
  rpc Other(
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"rpc Other(",
		") returns (acme.Item);",
		[]string{"acme.Item"},
		[]string{"Item"},
	)

	assertTypeCase(
		"service_rpc_method_with_broken_peer_signature_still_shadows_bare_Item",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
package acme;
message Item {}
service S {
  rpc Item(Item) returns (Item);
  rpc Other(
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"rpc Other(",
		"",
		[]string{"acme.Item"},
		[]string{"Item"},
	)

	// 6. Unimported auto-import shadowing (`willResolveAfterRuntimeImport`) and CST-only nested draft message (`willResolveInScope`).
	assertTypeCase(
		"unimported_auto_import_type_shadowed_by_local_nested_message",
		map[string][]byte{
			"dep.proto": []byte(`edition = "2024";
package acme;
export message Widget {}
`),
			"main.proto": []byte(`edition = "2024";
package acme;
export message Outer {
  export message Widget {}
  Wid
}
`),
		},
		[]string{"dep.proto", "main.proto"},
		"main.proto",
		"  Wid",
		" f = 1;",
		[]string{"Widget", "acme.Widget"},
		nil,
	)

	assertTypeCase(
		"cst_only_incomplete_nested_message_resolves_intermediate_Mid_dot",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
package acme;
message Outer {
  message Mid {
    message DraftTarget
  }
  Mid.Draft
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"Mid.Draft",
		"",
		[]string{"Mid.DraftTarget"},
		[]string{"DraftTarget"},
	)

	// CST-only incomplete outer message shadowed by inner message must qualify outward via `forbidType` in `addCSTDeclsFromFile`.
	cstShadowItems := assertTypeCase(
		"cst_only_incomplete_outer_message_shadowed_by_inner_message",
		map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
package acme;
message DraftWidget
message Outer {
  message DraftWidget {}
  DraftWid
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"  DraftWid",
		"",
		[]string{"DraftWidget", "acme.DraftWidget"},
		nil,
	)
	draftWidgetCount := 0
	for _, it := range cstShadowItems {
		if it.Label == "DraftWidget" {
			draftWidgetCount++
		}
	}
	if draftWidgetCount != 1 {
		t.Fatalf("expected exactly 1 bare DraftWidget completion, got %d in %+v", draftWidgetCount, cstShadowItems)
	}

	// Unimported `ReadOnlyFiles` in `package acme.acme` completed from `package acme` at `acme.acme.`
	// must reject self-shadowed `acme.acme.RoTarget` via `willResolveInScope` and qualify to `.acme.acme.RoTarget`.
	roMainSrc := "edition = \"2024\";\npackage acme;\nexport message Use {\n  acme.acme.\n}\n"
	wsRoSelfShadow, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"ro/dep.proto": []byte("edition = \"2024\";\npackage acme.acme;\nexport message RoTarget {}\n"),
			"main.proto":   []byte(roMainSrc),
		}),
		Files:                  []string{"main.proto"},
		ReadOnlyFiles:          []string{"ro/dep.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	roItems, err := wsRoSelfShadow.Snapshot().Completions("main.proto", strings.Index(roMainSrc, "acme.acme.")+len("acme.acme."))
	if err != nil {
		t.Fatal(err)
	}
	roLabels := collectTypeLabels(roItems)
	if !slices.Contains(roLabels, ".acme.acme.RoTarget") || slices.Contains(roLabels, "acme.acme.RoTarget") {
		t.Fatalf("ReadOnlyFiles self-shadowed completion at acme.acme. = %v, want .acme.acme.RoTarget without acme.acme.RoTarget", roLabels)
	}

	// Root-package message `foo` colliding with unimported `package foo` blocks all candidate forms (`""`, `.foo.`, `foo.`, `CollidingTarget`, `.other`).
	for _, rootProbe := range []string{"  ", "  .foo.", "  foo.", "  Colliding", "  .other."} {
		rootCollideMain := "edition = \"2024\";\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message foo {}\nexport message Use {\n" + rootProbe + "\n}\n"
		wsRootCollide, wErr := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"ro/foo.proto": []byte("edition = \"2024\";\npackage foo;\nexport message CollidingTarget {}\n"),
				"main.proto":   []byte(rootCollideMain),
			}),
			Files:                  []string{"main.proto"},
			ReadOnlyFiles:          []string{"ro/foo.proto"},
			IncludeStandardImports: true,
		})
		if wErr != nil {
			t.Fatal(wErr)
		}
		rcOff := strings.Index(rootCollideMain, "Use {\n"+rootProbe) + len("Use {\n"+rootProbe)
		rcItems, cErr := wsRootCollide.Snapshot().Completions("main.proto", rcOff)
		if cErr != nil {
			t.Fatal(cErr)
		}
		for _, it := range rcItems {
			if strings.Contains(it.Label, "CollidingTarget") {
				t.Fatalf("probe %q leaked unresolvable CollidingTarget: %+v", rootProbe, it)
			}
		}
	}

	// Single-segment root message `foo` colliding with unimported editable `Options.Files` `package foo`.
	for _, rootProbe := range []string{"  ", "  .foo.", "  foo.", "  Colliding"} {
		rootCollideEditable := "edition = \"2024\";\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message foo {}\nexport message Use {\n" + rootProbe + "\n}\n"
		wsEditableRoot, wErr := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dep/foo.proto": []byte("edition = \"2024\";\npackage foo;\nexport message CollidingTarget {}\n"),
				"main.proto":    []byte(rootCollideEditable),
			}),
			Files:                  []string{"dep/foo.proto", "main.proto"},
			IncludeStandardImports: true,
		})
		if wErr != nil {
			t.Fatal(wErr)
		}
		rcOff := strings.Index(rootCollideEditable, "Use {\n"+rootProbe) + len("Use {\n"+rootProbe)
		rcItems, cErr := wsEditableRoot.Snapshot().Completions("main.proto", rcOff)
		if cErr != nil {
			t.Fatal(cErr)
		}
		for _, it := range rcItems {
			if strings.Contains(it.Label, "CollidingTarget") {
				t.Fatalf("editable single-segment probe %q leaked unresolvable CollidingTarget: %+v", rootProbe, it)
			}
		}
	}

	// Multi-segment `package foo` + `export message bar {}` colliding with `package foo.bar` + `export message CollidingTarget {}`
	// (including nested `NestedHolder.CollidingNested` requiring multi-hop ancestor traversal)
	// across both `ReadOnlyFiles` and unimported editable `Options.Files`.
	for _, readOnlyMode := range []bool{true, false} {
		depBytes := []byte("edition = \"2024\";\npackage foo.bar;\nexport message CollidingTarget {}\nexport message NestedHolder {\n  export message CollidingNested {}\n}\n")
		inBarSrc := "edition = \"2024\";\npackage foo;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message bar {\n  Colliding\n}\n"
		var wsFiles, roFiles []string
		if readOnlyMode {
			wsFiles = []string{"main.proto"}
			roFiles = []string{"dep/bar.proto"}
		} else {
			wsFiles = []string{"dep/bar.proto", "main.proto"}
		}
		wsInBar, wErr := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dep/bar.proto": depBytes,
				"main.proto":    []byte(inBarSrc),
			}),
			Files:                  wsFiles,
			ReadOnlyFiles:          roFiles,
			IncludeStandardImports: true,
		})
		if wErr != nil {
			t.Fatal(wErr)
		}
		inBarOff := strings.Index(inBarSrc, "  Colliding") + len("  Colliding")
		inBarItems, cErr := wsInBar.Snapshot().Completions("main.proto", inBarOff)
		if cErr != nil {
			t.Fatal(cErr)
		}
		for _, it := range inBarItems {
			if strings.Contains(it.Label, "Colliding") {
				t.Fatalf("readOnly=%v inside message bar leaked colliding candidate: %+v", readOnlyMode, it)
			}
		}

		for _, useProbe := range []string{"  ", "  .foo.bar.", "  foo.bar.", "  bar.", "  Colliding"} {
			inUseSrc := "edition = \"2024\";\npackage foo;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message bar {}\nexport message Use {\n" + useProbe + "\n}\n"
			wsInUse, uErr := New(Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"dep/bar.proto": depBytes,
					"main.proto":    []byte(inUseSrc),
				}),
				Files:                  wsFiles,
				ReadOnlyFiles:          roFiles,
				IncludeStandardImports: true,
			})
			if uErr != nil {
				t.Fatal(uErr)
			}
			useOff := strings.Index(inUseSrc, "Use {\n"+useProbe) + len("Use {\n"+useProbe)
			useItems, ucErr := wsInUse.Snapshot().Completions("main.proto", useOff)
			if ucErr != nil {
				t.Fatal(ucErr)
			}
			for _, it := range useItems {
				if strings.Contains(it.Label, "Colliding") {
					t.Fatalf("readOnly=%v probe %q leaked colliding candidate: %+v", readOnlyMode, useProbe, it)
				}
			}
		}

		// Paired positive control: when `main.proto` in `package foo` declares non-colliding `export message baz {}`,
		// `bar.CollidingTarget` resolves cleanly from `package foo.bar`.
		okUseSrc := "edition = \"2024\";\npackage foo;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message baz {}\nexport message Use {\n  bar.Colliding\n}\n"
		wsOkUse, okErr := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dep/bar.proto": depBytes,
				"main.proto":    []byte(okUseSrc),
			}),
			Files:                  wsFiles,
			ReadOnlyFiles:          roFiles,
			IncludeStandardImports: true,
		})
		if okErr != nil {
			t.Fatal(okErr)
		}
		okOff := strings.Index(okUseSrc, "  bar.Colliding") + len("  bar.Colliding")
		okItems, okCErr := wsOkUse.Snapshot().Completions("main.proto", okOff)
		if okCErr != nil {
			t.Fatal(okCErr)
		}
		if !slices.Contains(collectTypeLabels(okItems), "bar.CollidingTarget") {
			t.Fatalf("readOnly=%v non-colliding package foo.bar missing bar.CollidingTarget: %+v", readOnlyMode, okItems)
		}
	}

	// End-to-end `>32`-level nested message chain in an imported file:
	// `M0`..`M31` are `SymbolMessage` in `compRes.Symbols()` with `File == "dep.proto"` while `M34` is CST-only
	// beyond the lowering recursion limit, exercising `willResolveInScope` -> `hasConflictingAncestor` -> `canContainSymbolFromFile`.
	var deepDep strings.Builder
	deepDep.WriteString("syntax = \"proto2\";\npackage acme;\nmessage M0 {\n")
	for i := 1; i <= 4; i++ {
		fmt.Fprintf(&deepDep, "optional group M%d = 1 {\n", i)
	}
	for i := 5; i <= 33; i++ {
		fmt.Fprintf(&deepDep, "message M%d {\n", i)
	}
	deepDep.WriteString("message M34 {}\n")
	for range 34 {
		deepDep.WriteString("}\n")
	}
	var wantDeepRel strings.Builder
	var wantDeepFull strings.Builder
	wantDeepFull.WriteString("acme")
	for i := range 35 {
		if i > 0 {
			wantDeepRel.WriteByte('.')
		}
		fmt.Fprintf(&wantDeepRel, "M%d", i)
		fmt.Fprintf(&wantDeepFull, ".M%d", i)
	}
	deepMainSrc := "syntax = \"proto2\";\npackage acme;\nimport \"dep.proto\";\nmessage Use {\n  optional M34\n}\n"
	wsDeep, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep.proto":  []byte(deepDep.String()),
			"main.proto": []byte(deepMainSrc),
		}),
		Files:                  []string{"dep.proto", "main.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapDeep := wsDeep.Snapshot()
	deepCompRes, _, _ := snapDeep.compileFilePartial("main.proto")
	if deepCompRes == nil || deepCompRes.Symbols() == nil {
		t.Fatal("expected non-nil compileFilePartial Symbols for deep chain")
	}
	var m31Full strings.Builder
	m31Full.WriteString("acme")
	for i := range 32 {
		fmt.Fprintf(&m31Full, ".M%d", i)
	}
	if sym31, ok := deepCompRes.Symbols().LookupInFile("dep.proto", protoreflect.FullName(m31Full.String())); !ok || sym31.Kind != compile.SymbolMessage || sym31.File != "dep.proto" {
		t.Fatalf("LookupInFile(dep.proto, M31) = (%+v, %v), want SymbolMessage in dep.proto", sym31, ok)
	}
	if sym34, ok := deepCompRes.Symbols().LookupInFile("dep.proto", protoreflect.FullName(wantDeepFull.String())); ok {
		t.Fatalf("LookupInFile(dep.proto, M34) = (%+v, true), want CST-only false", sym34)
	}
	deepOff := strings.Index(deepMainSrc, "optional M34") + len("optional M34")
	deepItems, err := snapDeep.Completions("main.proto", deepOff)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(collectTypeLabels(deepItems), wantDeepRel.String()) {
		t.Fatalf("Completions(deep M34) = %v, want %q", collectTypeLabels(deepItems), wantDeepRel.String())
	}

	// 7. Direct boundary checks on matchScopedSymbolCandidate, visibleTypeCompletions(nil forbidBare),
	// and completeSpecialTypeContext(hasServiceScope=false).
	if cand, ok := matchScopedSymbolCandidate("", "acme", "", scopedCandidateRelative, nil); ok || cand != "" {
		t.Fatalf("matchScopedSymbolCandidate(empty fullName) = (%q, %v), want (\"\", false)", cand, ok)
	}
	if cand, ok := matchScopedSymbolCandidate("acme.Target", "acme", ".acme", scopedCandidateBracket, nil); ok || cand != "" {
		t.Fatalf("matchScopedSymbolCandidate(leading dot in bracket mode) = (%q, %v), want (\"\", false)", cand, ok)
	}
	if cand, ok := matchScopedSymbolCandidate("acme.Target", "acme", "Tar", scopedCandidateRelative, nil); !ok || cand != "Target" {
		t.Fatalf("matchScopedSymbolCandidate(nil forbid) = (%q, %v), want (\"Target\", true)", cand, ok)
	}

	wsBoundary, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"main.proto": []byte(`syntax = "proto3";
package acme;
message int32 {}
message Item {}
service S {
  rpc Item(acme.Item) returns (acme.Item);
  rpc Other(
}
`),
		}),
		Files:                  []string{"main.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapBoundary := wsBoundary.Snapshot()
	compResBoundary, _, _ := snapBoundary.compileFilePartial("main.proto")
	uBoundary, err := snapBoundary.parsedUnit("main.proto")
	if err != nil {
		t.Fatal(err)
	}
	nilForbidItems := snapBoundary.visibleTypeCompletions(
		"main.proto", uBoundary.tree, "acme", "int", span.Span{}, true, false, compile.LookupTypes, nil, compResBoundary,
	)
	if !slices.ContainsFunc(nilForbidItems, func(it CompletionItem) bool { return it.Label == "int32" }) {
		t.Fatalf("visibleTypeCompletions(forbidBare=nil) should allow message named int32, got %+v", nilForbidItems)
	}
	offOther := strings.Index(string(uBoundary.src), "rpc Other(") + len("rpc Other(")
	ctxNoSvc := analyzeCursorWithPkg(uBoundary.tree, uBoundary.effectivePackage(), offOther)
	ctxNoSvc.blockKind = cst.KindServiceDecl
	ctxNoSvc.hasServiceScope = false
	ctxNoSvc.serviceScope = ""
	noSvcItems, handled := snapBoundary.completeSpecialTypeContext("main.proto", ctxNoSvc, compResBoundary)
	if !handled || !slices.ContainsFunc(noSvcItems, func(it CompletionItem) bool { return it.Label == "Item" }) {
		t.Fatalf("completeSpecialTypeContext(hasServiceScope=false) should resolve in enclosingScope='acme' (allowing bare Item), got (%+v, %v)", noSvcItems, handled)
	}
	for _, tc := range []struct {
		anc, defPkg protoreflect.FullName
		want        bool
	}{
		{"", "", false},
		{"foo", "", false},
		{"foo", "foo", true},
		{"foo", "foo.bar", true},
		{"foo.bar", "foo.bar", true},
		{"foo.bar", "foo", false},
		{"fo", "foo", false},
		{"fo", "foo.bar", false},
	} {
		if got := isDefPackageAncestor(tc.anc, tc.defPkg); got != tc.want {
			t.Fatalf("isDefPackageAncestor(%q, %q) = %v, want %v", tc.anc, tc.defPkg, got, tc.want)
		}
	}
	if !canContainSymbolFromFile(nil, "foo", "foo", "main.proto") {
		t.Fatal("canContainSymbolFromFile(nil, pkg ancestor) = false, want true")
	}
	if !canContainSymbolFromFile(nil, "foo.Bar", "foo", "main.proto") {
		t.Fatal("canContainSymbolFromFile(nil, msg ancestor) = false, want true")
	}
	if !canContainSymbolFromFile(&compile.Symbol{Kind: compile.SymbolPackage}, "foo", "foo.bar", "") {
		t.Fatal("canContainSymbolFromFile(SymbolPackage, pkg ancestor) = false, want true")
	}
	if !canContainSymbolFromFile(&compile.Symbol{Kind: compile.SymbolSubpackage}, "foo", "foo.bar", "") {
		t.Fatal("canContainSymbolFromFile(SymbolSubpackage, pkg ancestor) = false, want true")
	}
	if canContainSymbolFromFile(&compile.Symbol{Kind: compile.SymbolMessage, File: "main.proto"}, "foo", "foo", "main.proto") {
		t.Fatal("canContainSymbolFromFile(SymbolMessage, pkg ancestor even in same file) = true, want false")
	}
	if canContainSymbolFromFile(&compile.Symbol{Kind: compile.SymbolPackage}, "foo.bar", "foo", "main.proto") {
		t.Fatal("canContainSymbolFromFile(SymbolPackage, msg ancestor) = true, want false")
	}
	if canContainSymbolFromFile(&compile.Symbol{Kind: compile.SymbolSubpackage}, "foo.bar", "foo", "main.proto") {
		t.Fatal("canContainSymbolFromFile(SymbolSubpackage, msg ancestor) = true, want false")
	}
	if canContainSymbolFromFile(&compile.Symbol{Kind: compile.SymbolMessage, File: ""}, "Outer", "", "") {
		t.Fatal("canContainSymbolFromFile(SymbolMessage with both files empty) = true, want false")
	}
	if canContainSymbolFromFile(&compile.Symbol{Kind: compile.SymbolMessage, File: "main.proto"}, "foo.Outer", "foo", "other.proto") {
		t.Fatal("canContainSymbolFromFile(SymbolMessage, different defFile) = true, want false")
	}
	if !canContainSymbolFromFile(&compile.Symbol{Kind: compile.SymbolMessage, File: "main.proto"}, "foo.Outer", "foo", "main.proto") {
		t.Fatal("canContainSymbolFromFile(SymbolMessage, same defFile) = false, want true")
	}
	if canContainSymbolFromFile(&compile.Symbol{Kind: compile.SymbolEnum, File: "main.proto"}, "foo.Outer", "foo", "main.proto") {
		t.Fatal("canContainSymbolFromFile(SymbolEnum) = true, want false")
	}

	boundarySyms := compResBoundary.Symbols()
	boundaryRt := map[string]bool{"main.proto": true}
	otherPub := snapBoundary.publicImportClosure("other.proto", "other")
	depFooBarPub := snapBoundary.publicImportClosure("dep.proto", "foo.bar")
	depAcmePub := snapBoundary.publicImportClosure("dep.proto", "acme")
	if got := snapBoundary.classifyCandidateScopeSymbol("acme.Item", "other", "other.Target", compile.SymbolMessage, boundarySyms, "main.proto", boundaryRt, nil, false, otherPub); got != descriptor.ScopeSymbolType {
		t.Fatalf("classifyCandidateScopeSymbol(syms SymbolMessage) = %v, want ScopeSymbolType", got)
	}
	if got := snapBoundary.classifyCandidateScopeSymbol("acme", "other", "other.Target", compile.SymbolMessage, boundarySyms, "main.proto", boundaryRt, nil, false, otherPub); got != descriptor.ScopeSymbolAggregate {
		t.Fatalf("classifyCandidateScopeSymbol(syms SymbolPackage) = %v, want ScopeSymbolAggregate", got)
	}
	if got := snapBoundary.classifyCandidateScopeSymbol("acme.S", "other", "other.Target", compile.SymbolMessage, boundarySyms, "main.proto", boundaryRt, nil, false, otherPub); got != descriptor.ScopeSymbolAggregate {
		t.Fatalf("classifyCandidateScopeSymbol(syms SymbolService) = %v, want ScopeSymbolAggregate", got)
	}
	if got := snapBoundary.classifyCandidateScopeSymbol("acme.S.Item", "other", "other.Target", compile.SymbolMessage, boundarySyms, "main.proto", boundaryRt, nil, false, otherPub); got != descriptor.ScopeSymbolValue {
		t.Fatalf("classifyCandidateScopeSymbol(syms SymbolMethod) = %v, want ScopeSymbolValue", got)
	}
	if got := snapBoundary.classifyCandidateScopeSymbol("foo.bar.Target", "foo.bar", "foo.bar.Target", compile.SymbolMessage, nil, "main.proto", boundaryRt, nil, false, depFooBarPub); got != descriptor.ScopeSymbolType {
		t.Fatalf("classifyCandidateScopeSymbol(symFull SymbolMessage) = %v, want ScopeSymbolType", got)
	}
	if got := snapBoundary.classifyCandidateScopeSymbol("foo.bar.Target", "foo.bar", "foo.bar.Target", compile.SymbolEnum, nil, "main.proto", boundaryRt, nil, false, depFooBarPub); got != descriptor.ScopeSymbolType {
		t.Fatalf("classifyCandidateScopeSymbol(symFull SymbolEnum) = %v, want ScopeSymbolType", got)
	}
	if got := snapBoundary.classifyCandidateScopeSymbol("foo.bar.ext", "foo.bar", "foo.bar.ext", compile.SymbolExtension, nil, "main.proto", boundaryRt, nil, false, depFooBarPub); got != descriptor.ScopeSymbolValue {
		t.Fatalf("classifyCandidateScopeSymbol(symFull SymbolExtension) = %v, want ScopeSymbolValue", got)
	}
	if got := snapBoundary.classifyCandidateScopeSymbol("foo.bar", "foo.bar", "foo.bar.Outer.Target", compile.SymbolMessage, nil, "main.proto", boundaryRt, nil, false, depFooBarPub); got != descriptor.ScopeSymbolAggregate {
		t.Fatalf("classifyCandidateScopeSymbol(defPkg ancestor) = %v, want ScopeSymbolAggregate", got)
	}
	if got := snapBoundary.classifyCandidateScopeSymbol("foo", "foo.bar", "foo.bar.Outer.Target", compile.SymbolMessage, nil, "main.proto", boundaryRt, nil, false, depFooBarPub); got != descriptor.ScopeSymbolAggregate {
		t.Fatalf("classifyCandidateScopeSymbol(defPkg subpackage ancestor) = %v, want ScopeSymbolAggregate", got)
	}
	if got := snapBoundary.classifyCandidateScopeSymbol("foo.bar.Outer", "foo.bar", "foo.bar.Outer.Target", compile.SymbolMessage, nil, "main.proto", boundaryRt, nil, false, depFooBarPub); got != descriptor.ScopeSymbolType {
		t.Fatalf("classifyCandidateScopeSymbol(enclosing message ancestor) = %v, want ScopeSymbolType", got)
	}
	if got := snapBoundary.classifyCandidateScopeSymbol("foo.ba", "foo.bar", "foo.bar.Outer.Target", compile.SymbolMessage, nil, "main.proto", boundaryRt, nil, false, depFooBarPub); got != descriptor.ScopeSymbolNone {
		t.Fatalf("classifyCandidateScopeSymbol(non-dot prefix) = %v, want ScopeSymbolNone", got)
	}
	if snapBoundary.willResolveInScope("dep.proto", "acme", "acme.Target", compile.SymbolMessage, "acme", "", compile.LookupTypes, nil, "main.proto", boundaryRt, boundaryRt, nil, false, depAcmePub) {
		t.Fatal("willResolveInScope(empty rawRef) = true, want false")
	}
	if snapBoundary.willResolveInScope("dep.proto", "acme", "", compile.SymbolMessage, "acme", "Target", compile.LookupTypes, nil, "main.proto", boundaryRt, boundaryRt, nil, false, depAcmePub) {
		t.Fatal("willResolveInScope(empty symFull) = true, want false")
	}
	if !snapBoundary.willResolveInScope("dep.proto", "acme", "acme.Target", compile.SymbolMessage, "acme", "Target", compile.LookupTypes, nil, "main.proto", boundaryRt, boundaryRt, nil, false, depAcmePub) {
		t.Fatal("willResolveInScope(nil compRes valid relative) = false, want true")
	}
	validSym := &compile.Symbol{FullName: "acme.Foo", Kind: compile.SymbolMessage, File: "dep.proto"}
	if !matchesResolvedSymbol(compile.LookupResult{Status: compile.LookupOK, Symbol: validSym}, "acme.Foo", compile.SymbolMessage, "dep.proto") {
		t.Fatal("matchesResolvedSymbol(exact match) = false, want true")
	}
	if matchesResolvedSymbol(compile.LookupResult{Status: compile.LookupNotImported, Symbol: validSym}, "acme.Foo", compile.SymbolMessage, "dep.proto") {
		t.Fatal("matchesResolvedSymbol(Status != LookupOK) = true, want false")
	}
	if matchesResolvedSymbol(compile.LookupResult{Status: compile.LookupOK, Symbol: nil}, "acme.Foo", compile.SymbolMessage, "dep.proto") {
		t.Fatal("matchesResolvedSymbol(nil Symbol) = true, want false")
	}
	if matchesResolvedSymbol(compile.LookupResult{Status: compile.LookupOK, Symbol: validSym}, "acme.Other", compile.SymbolMessage, "dep.proto") {
		t.Fatal("matchesResolvedSymbol(FullName mismatch) = true, want false")
	}
	if matchesResolvedSymbol(compile.LookupResult{Status: compile.LookupOK, Symbol: validSym}, "acme.Foo", compile.SymbolEnum, "dep.proto") {
		t.Fatal("matchesResolvedSymbol(Kind mismatch) = true, want false")
	}
	if matchesResolvedSymbol(compile.LookupResult{Status: compile.LookupOK, Symbol: validSym}, "acme.Foo", compile.SymbolMessage, "other.proto") {
		t.Fatal("matchesResolvedSymbol(File mismatch) = true, want false")
	}
	mapEntrySym := &compile.Symbol{FullName: "acme.Foo", Kind: compile.SymbolMessage, File: "dep.proto", IsMapEntry: true}
	if matchesResolvedSymbol(compile.LookupResult{Status: compile.LookupOK, Symbol: mapEntrySym}, "acme.Foo", compile.SymbolMessage, "dep.proto") {
		t.Fatal("matchesResolvedSymbol(IsMapEntry) = true, want false")
	}
	if isOccupiedByOtherFile(compile.LookupResult{Status: compile.LookupNotFound, Symbol: validSym}, "other.proto") {
		t.Fatal("isOccupiedByOtherFile(Status != LookupOK) = true, want false")
	}
	if isOccupiedByOtherFile(compile.LookupResult{Status: compile.LookupOK, Symbol: nil}, "other.proto") {
		t.Fatal("isOccupiedByOtherFile(nil Symbol) = true, want false")
	}
	if isOccupiedByOtherFile(compile.LookupResult{Status: compile.LookupOK, Symbol: validSym}, "dep.proto") {
		t.Fatal("isOccupiedByOtherFile(same defFile) = true, want false")
	}
	if !isOccupiedByOtherFile(compile.LookupResult{Status: compile.LookupOK, Symbol: validSym}, "other.proto") {
		t.Fatal("isOccupiedByOtherFile(other defFile) = false, want true")
	}
	if !isOccupiedByOtherFile(compile.LookupResult{Status: compile.LookupOK, Symbol: &compile.Symbol{FullName: "acme.Foo", Kind: compile.SymbolMessage}}, "") {
		t.Fatal("isOccupiedByOtherFile(empty defFile and empty Symbol.File) = false, want true")
	}
	_ = syntax.ModeProto3
}

func TestSymmetricPackageMessageCollisionAndAggregateSelfShadowing(t *testing.T) {
	t.Parallel()

	collectTypeLabels := func(items []CompletionItem) []string {
		var out []string
		for _, it := range items {
			if it.Kind == CompletionMessageType || it.Kind == CompletionEnumType {
				out = append(out, it.Label)
			}
		}
		return out
	}

	compileTierSet := func(files map[string][]byte, entry string) *descriptor.Set {
		t.Helper()
		res, err := compile.Compile([]string{entry}, compile.Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    true,
		})
		if err != nil {
			t.Fatalf("compileTierSet(%q): %v", entry, err)
		}
		return res.Set()
	}

	type depTier int
	const (
		tierEditable depTier = iota
		tierEditableCSTOnly
		tierReadOnly
		tierReadOnlyCSTOnly
		tierDescriptorSet
	)
	tierName := func(tr depTier) string {
		switch tr {
		case tierEditable:
			return "editable"
		case tierEditableCSTOnly:
			return "editable_cst_only"
		case tierReadOnly:
			return "readonly"
		case tierReadOnlyCSTOnly:
			return "readonly_cst_only"
		case tierDescriptorSet:
			return "descriptor_set"
		default:
			return "unknown"
		}
	}

	// 1. Symmetric package-vs-enclosing-message collision:
	// main.proto declares `package foo.bar` while unimported dep/msg.proto declares `package foo`
	// with `export message bar { export message CollidingNested {} }`.
	depMsgProto := []byte("edition = \"2024\";\npackage foo;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message bar {\n  export message CollidingNested {}\n}\n")
	// In CST-only mode, `CollidingNested` has no body braces so lowering omits it while CST indexing retains it.
	depMsgCSTProto := []byte("edition = \"2024\";\npackage foo;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message bar {\n  export message CollidingNested\n}\n")
	depMsgDescSet := compileTierSet(map[string][]byte{"dep/msg.proto": depMsgProto}, "dep/msg.proto")

	buildSymmetricWS := func(tr depTier, mainSrc string) (*Workspace, map[string][]byte, *descriptor.Set) {
		t.Helper()
		resFiles := map[string][]byte{"main.proto": []byte(mainSrc)}
		opts := Options{
			Files:                  []string{"main.proto"},
			IncludeStandardImports: true,
		}
		var descSet *descriptor.Set
		switch tr {
		case tierEditable:
			resFiles["dep/msg.proto"] = depMsgProto
			opts.Files = []string{"dep/msg.proto", "main.proto"}
		case tierEditableCSTOnly:
			resFiles["dep/msg.proto"] = depMsgCSTProto
			opts.Files = []string{"dep/msg.proto", "main.proto"}
		case tierReadOnly:
			resFiles["dep/msg.proto"] = depMsgProto
			opts.ReadOnlyFiles = []string{"dep/msg.proto"}
		case tierReadOnlyCSTOnly:
			resFiles["dep/msg.proto"] = depMsgCSTProto
			opts.ReadOnlyFiles = []string{"dep/msg.proto"}
		case tierDescriptorSet:
			descSet = depMsgDescSet
			opts.Descriptors = descSet
		}
		opts.Resolver = source.MustNewMap(resFiles)
		ws, err := New(opts)
		if err != nil {
			t.Fatalf("%s: New: %v", tierName(tr), err)
		}
		return ws, resFiles, descSet
	}

	for _, tr := range []depTier{tierEditable, tierEditableCSTOnly, tierReadOnly, tierReadOnlyCSTOnly, tierDescriptorSet} {
		for _, probe := range []string{"  ", "  .foo.bar.", "  foo.bar.", "  bar.", "  Colliding"} {
			mainCollide := "edition = \"2024\";\npackage foo.bar;\nexport message Use {\n" + probe + "\n}\n"
			ws, _, _ := buildSymmetricWS(tr, mainCollide)
			off := strings.Index(mainCollide, "Use {\n"+probe) + len("Use {\n"+probe)
			items, err := ws.Snapshot().Completions("main.proto", off)
			if err != nil {
				t.Fatalf("%s probe %q: Completions: %v", tierName(tr), probe, err)
			}
			for _, it := range items {
				if strings.Contains(it.Label, "CollidingNested") {
					t.Fatalf("%s probe %q leaked colliding nested type: %+v", tierName(tr), probe, it)
				}
			}
		}

		for _, refText := range []string{"CollidingNested", "bar.CollidingNested", "foo.bar.CollidingNested", ".foo.bar.CollidingNested"} {
			mainSug := "edition = \"2024\";\npackage foo.bar;\nexport message Use {\n  " + refText + " f = 1;\n}\n"
			ws, _, _ := buildSymmetricWS(tr, mainSug)
			off := strings.Index(mainSug, refText) + 1
			imps, err := ws.Snapshot().SuggestedImports("main.proto", off)
			if err != nil {
				t.Fatalf("%s SuggestedImports(%q): %v", tierName(tr), refText, err)
			}
			if len(imps) != 0 {
				t.Fatalf("%s SuggestedImports(%q) = %v, want empty", tierName(tr), refText, imps)
			}
		}

		// Paired positive control: `package foo.baz` shares subpackage `foo` without colliding with `foo.bar`.
		mainOK := "edition = \"2024\";\npackage foo.baz;\nexport message Use {\n  bar.Colliding\n}\n"
		wsOK, resFiles, descSet := buildSymmetricWS(tr, mainOK)
		snapOK := wsOK.Snapshot()
		offOK := strings.Index(mainOK, "bar.Colliding") + len("bar.Colliding")
		okItems, err := snapOK.Completions("main.proto", offOK)
		if err != nil {
			t.Fatalf("%s positive Completions: %v", tierName(tr), err)
		}
		var matchedItem *CompletionItem
		for i := range okItems {
			if okItems[i].Label == "bar.CollidingNested" {
				matchedItem = &okItems[i]
				break
			}
		}
		if matchedItem == nil || matchedItem.ImportPath != "dep/msg.proto" {
			t.Fatalf("%s positive control missing bar.CollidingNested (import dep/msg.proto): %v", tierName(tr), collectTypeLabels(okItems))
		}
		if tr != tierEditableCSTOnly && tr != tierReadOnlyCSTOnly {
			impEdit, already, okImp, pErr := snapOK.PlanImportEdit("main.proto", matchedItem.ImportPath)
			if pErr != nil || !okImp || already {
				t.Fatalf("%s PlanImportEdit: (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
			}
			spliced, aErr := ApplyEdits([]byte(mainOK), []TextEdit{
				{Span: matchedItem.ReplaceSpan, NewText: matchedItem.InsertText + " f = 1;"},
				impEdit,
			})
			if aErr != nil {
				t.Fatalf("%s ApplyEdits: %v", tierName(tr), aErr)
			}
			compileFiles := make(map[string][]byte, len(resFiles))
			for k, v := range resFiles {
				compileFiles[k] = v
			}
			compileFiles["main.proto"] = spliced
			if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            descSet,
				IncludeStandardImports: true,
			}); cErr != nil {
				t.Fatalf("%s positive spliced Compile failed: %v\n%s", tierName(tr), cErr, string(spliced))
			}
		}

		mainSugOK := "edition = \"2024\";\npackage foo.baz;\nexport message Use {\n  bar.CollidingNested f = 1;\n}\n"
		wsSugOK, _, _ := buildSymmetricWS(tr, mainSugOK)
		sugOK, err := wsSugOK.Snapshot().SuggestedImports("main.proto", strings.Index(mainSugOK, "CollidingNested")+2)
		if err != nil {
			t.Fatalf("%s positive SuggestedImports: %v", tierName(tr), err)
		}
		if !slices.Equal(sugOK, []string{"dep/msg.proto"}) {
			t.Fatalf("%s positive SuggestedImports = %v, want [dep/msg.proto]", tierName(tr), sugOK)
		}
	}

	// 2. Aggregate self-shadowing (`package acme` + `export message acme {}`):
	// From `package acme` inside `Use { acme.a }`, unrooted `acme.acme` self-shadows at scope `acme`
	// to `acme.acme.acme`, so Completions must emit `.acme.acme` and SuggestedImports must reject
	// unrooted `acme.acme` while accepting `.acme.acme` and single-segment `acme`.
	depSelfProto := []byte("edition = \"2024\";\npackage acme;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message acme {}\n")
	depSelfCSTProto := []byte("edition = \"2024\";\npackage acme;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message acme\n")
	depSelfDescSet := compileTierSet(map[string][]byte{"dep/acme.proto": depSelfProto}, "dep/acme.proto")

	buildSelfShadowWS := func(tr depTier, mainSrc string) (*Workspace, map[string][]byte, *descriptor.Set) {
		t.Helper()
		resFiles := map[string][]byte{"main.proto": []byte(mainSrc)}
		opts := Options{
			Files:                  []string{"main.proto"},
			IncludeStandardImports: true,
		}
		var descSet *descriptor.Set
		switch tr {
		case tierEditable:
			resFiles["dep/acme.proto"] = depSelfProto
			opts.Files = []string{"dep/acme.proto", "main.proto"}
		case tierEditableCSTOnly:
			resFiles["dep/acme.proto"] = depSelfCSTProto
			opts.Files = []string{"dep/acme.proto", "main.proto"}
		case tierReadOnly:
			resFiles["dep/acme.proto"] = depSelfProto
			opts.ReadOnlyFiles = []string{"dep/acme.proto"}
		case tierReadOnlyCSTOnly:
			resFiles["dep/acme.proto"] = depSelfCSTProto
			opts.ReadOnlyFiles = []string{"dep/acme.proto"}
		case tierDescriptorSet:
			descSet = depSelfDescSet
			opts.Descriptors = descSet
		}
		opts.Resolver = source.MustNewMap(resFiles)
		ws, err := New(opts)
		if err != nil {
			t.Fatalf("%s: New: %v", tierName(tr), err)
		}
		return ws, resFiles, descSet
	}

	for _, tr := range []depTier{tierEditable, tierEditableCSTOnly, tierReadOnly, tierReadOnlyCSTOnly, tierDescriptorSet} {
		dottedMain := "edition = \"2024\";\npackage acme;\nexport message Use {\n  acme.a\n}\n"
		wsDotted, resFiles, descSet := buildSelfShadowWS(tr, dottedMain)
		snapDotted := wsDotted.Snapshot()
		itemsDotted, err := snapDotted.Completions("main.proto", strings.Index(dottedMain, "acme.a")+len("acme.a"))
		if err != nil {
			t.Fatalf("%s self-shadow Completions: %v", tierName(tr), err)
		}
		labelsDotted := collectTypeLabels(itemsDotted)
		if !slices.Contains(labelsDotted, ".acme.acme") || slices.Contains(labelsDotted, "acme.acme") {
			t.Fatalf("%s self-shadow Completions(acme.a) = %v, want .acme.acme without acme.acme", tierName(tr), labelsDotted)
		}
		if tr != tierEditableCSTOnly && tr != tierReadOnlyCSTOnly {
			var rootedItem CompletionItem
			for _, it := range itemsDotted {
				if it.Label == ".acme.acme" {
					rootedItem = it
					break
				}
			}
			impEdit, already, okImp, pErr := snapDotted.PlanImportEdit("main.proto", rootedItem.ImportPath)
			if pErr != nil || !okImp || already {
				t.Fatalf("%s PlanImportEdit: (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
			}
			spliced, aErr := ApplyEdits([]byte(dottedMain), []TextEdit{
				{Span: rootedItem.ReplaceSpan, NewText: rootedItem.InsertText + " f = 1;"},
				impEdit,
			})
			if aErr != nil {
				t.Fatalf("%s ApplyEdits: %v", tierName(tr), aErr)
			}
			compileFiles := make(map[string][]byte, len(resFiles))
			for k, v := range resFiles {
				compileFiles[k] = v
			}
			compileFiles["main.proto"] = spliced
			if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            descSet,
				IncludeStandardImports: true,
			}); cErr != nil {
				t.Fatalf("%s rooted .acme.acme splice failed Compile: %v\n%s", tierName(tr), cErr, string(spliced))
			}

			// Prove unrooted `acme.acme` field type fails compilation when `dep/acme.proto` is imported.
			unrootedBad := []byte("edition = \"2024\";\npackage acme;\nimport \"dep/acme.proto\";\nexport message Use {\n  acme.acme f = 1;\n}\n")
			compileFiles["main.proto"] = unrootedBad
			_, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            descSet,
				IncludeStandardImports: true,
			})
			requireWorkspaceCompileErrorDiag(t, tierName(tr)+" unrooted acme.acme self-shadowing", cErr, compile.CodeSymbolShadowed)
		}

		// Short prefix `ac` resolves single-segment `acme` cleanly to `acme.acme`.
		shortMain := "edition = \"2024\";\npackage acme;\nexport message Use {\n  ac\n}\n"
		wsShort, _, _ := buildSelfShadowWS(tr, shortMain)
		itemsShort, err := wsShort.Snapshot().Completions("main.proto", strings.Index(shortMain, "  ac")+len("  ac"))
		if err != nil {
			t.Fatalf("%s short Completions: %v", tierName(tr), err)
		}
		if !slices.Contains(collectTypeLabels(itemsShort), "acme") {
			t.Fatalf("%s short Completions(ac) = %v, want bare acme", tierName(tr), collectTypeLabels(itemsShort))
		}

		unrootedSugMain := "edition = \"2024\";\npackage acme;\nexport message Use {\n  acme.acme f = 1;\n}\n"
		wsUnrootedSug, _, _ := buildSelfShadowWS(tr, unrootedSugMain)
		impsUnrooted, err := wsUnrootedSug.Snapshot().SuggestedImports("main.proto", strings.Index(unrootedSugMain, "acme.acme")+len("acme."))
		if err != nil {
			t.Fatalf("%s SuggestedImports(unrooted acme.acme): %v", tierName(tr), err)
		}
		if len(impsUnrooted) != 0 {
			t.Fatalf("%s SuggestedImports(unrooted acme.acme) = %v, want empty", tierName(tr), impsUnrooted)
		}

		for _, validRef := range []string{".acme.acme", "acme"} {
			validSugMain := "edition = \"2024\";\npackage acme;\nexport message Use {\n  " + validRef + " f = 1;\n}\n"
			wsValidSug, _, _ := buildSelfShadowWS(tr, validSugMain)
			impsValid, vErr := wsValidSug.Snapshot().SuggestedImports("main.proto", strings.Index(validSugMain, validRef+" f")+len(validRef)-1)
			if vErr != nil {
				t.Fatalf("%s SuggestedImports(%q): %v", tierName(tr), validRef, vErr)
			}
			if !slices.Equal(impsValid, []string{"dep/acme.proto"}) {
				t.Fatalf("%s SuggestedImports(%q) = %v, want [dep/acme.proto]", tierName(tr), validRef, impsValid)
			}
		}
	}

	// 3. ReadOnlyFiles LookupTypes vs LookupAll and package ScopeSymbolAggregate non-type skipping in willResolveInScope.
	roWidgetProto := []byte("syntax = \"proto2\";\npackage acme;\nmessage Widget {\n  extensions 1 to 10;\n  message Sub {}\n}\n")
	fieldVsExtendCases := []struct {
		name       string
		mainSrc    string
		marker     string
		tail       string
		wantLabel  string
		forbidBare bool
	}{
		{
			name:      "field_LookupTypes_skips_local_field_Widget",
			mainSrc:   "syntax = \"proto2\";\npackage acme;\nmessage Outer {\n  optional int32 Widget = 1;\n  optional Wid\n}\n",
			marker:    "optional Wid",
			tail:      " f = 2;",
			wantLabel: "Widget",
		},
		{
			name:      "dotted_field_skips_non_aggregate_local_field_Widget",
			mainSrc:   "syntax = \"proto2\";\npackage acme;\nmessage Outer {\n  optional int32 Widget = 1;\n  optional Widget.S\n}\n",
			marker:    "optional Widget.S",
			tail:      " f = 2;",
			wantLabel: "Widget.Sub",
		},
		{
			name:       "extend_LookupAll_shadowed_by_local_field_Widget",
			mainSrc:    "syntax = \"proto2\";\npackage acme;\nmessage Outer {\n  optional int32 Widget = 1;\n  extend Wid\n}\n",
			marker:     "extend Wid",
			tail:       " { optional int32 ext_f = 1; }",
			wantLabel:  "acme.Widget",
			forbidBare: true,
		},
	}
	for _, tc := range fieldVsExtendCases {
		files := map[string][]byte{
			"ro/widget.proto": roWidgetProto,
			"main.proto":      []byte(tc.mainSrc),
		}
		ws, err := New(Options{
			Resolver:               source.MustNewMap(files),
			Files:                  []string{"main.proto"},
			ReadOnlyFiles:          []string{"ro/widget.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("%s: New: %v", tc.name, err)
		}
		snap := ws.Snapshot()
		items, err := snap.Completions("main.proto", strings.Index(tc.mainSrc, tc.marker)+len(tc.marker))
		if err != nil {
			t.Fatalf("%s: Completions: %v", tc.name, err)
		}
		labels := collectTypeLabels(items)
		if !slices.Contains(labels, tc.wantLabel) {
			t.Fatalf("%s: missing %q in %v", tc.name, tc.wantLabel, labels)
		}
		if tc.forbidBare && slices.Contains(labels, "Widget") {
			t.Fatalf("%s: unexpected bare Widget in %v", tc.name, labels)
		}
		var chosen CompletionItem
		for _, it := range items {
			if it.Label == tc.wantLabel {
				chosen = it
				break
			}
		}
		impEdit, already, okImp, pErr := snap.PlanImportEdit("main.proto", chosen.ImportPath)
		if pErr != nil || !okImp || already {
			t.Fatalf("%s: PlanImportEdit: (%+v, %v, %v, %v)", tc.name, impEdit, already, okImp, pErr)
		}
		spliced, aErr := ApplyEdits([]byte(tc.mainSrc), []TextEdit{
			{Span: chosen.ReplaceSpan, NewText: chosen.InsertText + tc.tail},
			impEdit,
		})
		if aErr != nil {
			t.Fatalf("%s: ApplyEdits: %v", tc.name, aErr)
		}
		files["main.proto"] = spliced
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s: Compile failed: %v\n%s", tc.name, cErr, string(spliced))
		}
	}

	// Imported subpackage `acme.Target` (`ScopeSymbolAggregate`, not a type) must be skipped
	// under `LookupTypes` when resolving bare root-package `Target` from ReadOnlyFiles.
	pkgSkipMain := "edition = \"2024\";\npackage acme.sub;\nimport \"pkg_target.proto\";\nexport message Use {\n  pkg_used_ref u = 1;\n  Tar\n}\n"
	pkgSkipFiles := map[string][]byte{
		"pkg_target.proto": []byte("edition = \"2024\";\npackage acme.Target;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message Holder {}\n"),
		"ro/root.proto":    []byte("edition = \"2024\";\nexport message Target {}\n"),
		"main.proto":       []byte(pkgSkipMain),
	}
	pkgSkipMainClean := "edition = \"2024\";\npackage acme.sub;\nimport \"pkg_target.proto\";\nexport message Use {\n  acme.Target.Holder u = 1;\n  Tar\n}\n"
	pkgSkipFiles["main.proto"] = []byte(pkgSkipMainClean)
	wsPkgSkip, err := New(Options{
		Resolver:               source.MustNewMap(pkgSkipFiles),
		Files:                  []string{"pkg_target.proto", "main.proto"},
		ReadOnlyFiles:          []string{"ro/root.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapPkgSkip := wsPkgSkip.Snapshot()
	itemsPkgSkip, err := snapPkgSkip.Completions("main.proto", strings.Index(pkgSkipMainClean, "  Tar")+len("  Tar"))
	if err != nil {
		t.Fatal(err)
	}
	var bareTarget *CompletionItem
	for i := range itemsPkgSkip {
		if itemsPkgSkip[i].Label == "Target" && itemsPkgSkip[i].ImportPath == "ro/root.proto" {
			bareTarget = &itemsPkgSkip[i]
			break
		}
	}
	if bareTarget == nil {
		t.Fatalf("expected bare Target from ro/root.proto skipping package acme.Target, got %v", collectTypeLabels(itemsPkgSkip))
	}
	impEditPkg, alreadyPkg, okImpPkg, pErr := snapPkgSkip.PlanImportEdit("main.proto", bareTarget.ImportPath)
	if pErr != nil || !okImpPkg || alreadyPkg {
		t.Fatalf("PlanImportEdit(ro/root.proto): (%+v, %v, %v, %v)", impEditPkg, alreadyPkg, okImpPkg, pErr)
	}
	splicedPkg, aErr := ApplyEdits([]byte(pkgSkipMainClean), []TextEdit{
		{Span: bareTarget.ReplaceSpan, NewText: bareTarget.InsertText + " f = 2;"},
		impEditPkg,
	})
	if aErr != nil {
		t.Fatal(aErr)
	}
	pkgSkipFiles["main.proto"] = splicedPkg
	if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
		Resolver:               source.MustNewMap(pkgSkipFiles),
		IncludeStandardImports: true,
	}); cErr != nil {
		t.Fatalf("Compile(bare Target skipping package acme.Target) failed: %v\n%s", cErr, string(splicedPkg))
	}
}

func TestSiblingAggregateSelfShadowingAndCrossKindDuplicateResolution(t *testing.T) {
	t.Parallel()

	collectTypeLabels := func(items []CompletionItem) []string {
		var out []string
		for _, it := range items {
			if it.Kind == CompletionMessageType || it.Kind == CompletionEnumType {
				out = append(out, it.Label)
			}
		}
		return out
	}
	collectOptionLabels := func(items []CompletionItem) []string {
		var out []string
		for _, it := range items {
			if it.Kind == CompletionOption {
				out = append(out, it.Label)
			}
		}
		return out
	}
	compileTierSet := func(files map[string][]byte, entries ...string) *descriptor.Set {
		t.Helper()
		res, err := compile.Compile(entries, compile.Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    true,
		})
		if err != nil {
			t.Fatalf("compileTierSet(%v): %v", entries, err)
		}
		return res.Set()
	}

	type depTier int
	const (
		tierEditable depTier = iota
		tierEditableCSTOnly
		tierReadOnly
		tierReadOnlyCSTOnly
		tierDescriptorSet
	)
	tierName := func(tr depTier) string {
		switch tr {
		case tierEditable:
			return "editable"
		case tierEditableCSTOnly:
			return "editable_cst_only"
		case tierReadOnly:
			return "readonly"
		case tierReadOnlyCSTOnly:
			return "readonly_cst_only"
		case tierDescriptorSet:
			return "descriptor_set"
		default:
			return "unknown"
		}
	}

	// 1. Sibling aggregate self-shadowing inside defFile (`package acme` with sibling
	// `export message acme {}`, `export message Target {}`, and `extend Container { string ext_field = 100; }`).
	// Importing `dep/acme.proto` simultaneously brings `acme.acme` into scope, shadowing
	// unrooted `acme.Target` and `[acme.ext_field]` inside `package acme`.
	containerProto := []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
export message Container {
  extensions 100 to 200;
}
extend google.protobuf.MessageOptions {
  Container box = 50001;
}
`)
	depSiblingProto := []byte(`edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
import "container.proto";
export message acme {}
export message Target {}
service SibSvc {}
extend Container {
  string ext_field = 100;
}
`)
	depSiblingCSTProto := []byte("edition = \"2024\";\npackage acme;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message acme\nexport message Target\n")
	depSiblingDescSet := compileTierSet(map[string][]byte{
		"container.proto": containerProto,
		"dep/acme.proto":  depSiblingProto,
	}, "dep/acme.proto")

	buildSiblingWS := func(tr depTier, mainSrc string) (*Workspace, map[string][]byte, *descriptor.Set) {
		t.Helper()
		resFiles := map[string][]byte{
			"container.proto": containerProto,
			"main.proto":      []byte(mainSrc),
		}
		opts := Options{
			Files:                  []string{"container.proto", "main.proto"},
			IncludeStandardImports: true,
		}
		var descSet *descriptor.Set
		switch tr {
		case tierEditable:
			resFiles["dep/acme.proto"] = depSiblingProto
			opts.Files = []string{"container.proto", "dep/acme.proto", "main.proto"}
		case tierEditableCSTOnly:
			resFiles["dep/acme.proto"] = depSiblingCSTProto
			opts.Files = []string{"container.proto", "dep/acme.proto", "main.proto"}
		case tierReadOnly:
			resFiles["dep/acme.proto"] = depSiblingProto
			opts.ReadOnlyFiles = []string{"dep/acme.proto"}
		case tierReadOnlyCSTOnly:
			resFiles["dep/acme.proto"] = depSiblingCSTProto
			opts.ReadOnlyFiles = []string{"dep/acme.proto"}
		case tierDescriptorSet:
			descSet = depSiblingDescSet
			opts.Descriptors = descSet
		}
		opts.Resolver = source.MustNewMap(resFiles)
		ws, err := New(opts)
		if err != nil {
			t.Fatalf("%s: New: %v", tierName(tr), err)
		}
		return ws, resFiles, descSet
	}

	for _, tr := range []depTier{tierEditable, tierEditableCSTOnly, tierReadOnly, tierReadOnlyCSTOnly, tierDescriptorSet} {
		// Type completion on `acme.T` inside `package acme` must qualify to `.acme.Target`.
		mainType := "edition = \"2024\";\npackage acme;\nexport message Use {\n  acme.T\n}\n"
		wsType, resFiles, descSet := buildSiblingWS(tr, mainType)
		snapType := wsType.Snapshot()

		if tr == tierReadOnly || tr == tierDescriptorSet {
			rt := map[string]bool{"main.proto": true}
			depPub := snapType.publicImportClosure("dep/acme.proto", "acme")
			if got := snapType.classifyCandidateScopeSymbol("acme.acme", "acme", "acme.Target", compile.SymbolMessage, nil, "main.proto", rt, nil, false, depPub); got != descriptor.ScopeSymbolType {
				t.Fatalf("%s classifyCandidateScopeSymbol(sibling message) = %v, want ScopeSymbolType", tierName(tr), got)
			}
			if got := snapType.classifyCandidateScopeSymbol("acme.SibSvc", "acme", "acme.Target", compile.SymbolMessage, nil, "main.proto", rt, nil, false, depPub); got != descriptor.ScopeSymbolAggregate {
				t.Fatalf("%s classifyCandidateScopeSymbol(sibling service) = %v, want ScopeSymbolAggregate", tierName(tr), got)
			}
			if got := snapType.classifyCandidateScopeSymbol("acme.ext_field", "acme", "acme.Target", compile.SymbolMessage, nil, "main.proto", rt, nil, false, depPub); got != descriptor.ScopeSymbolValue {
				t.Fatalf("%s classifyCandidateScopeSymbol(sibling extension) = %v, want ScopeSymbolValue", tierName(tr), got)
			}
			if got := snapType.classifyCandidateScopeSymbol("acme.Unknown", "acme", "acme.Target", compile.SymbolMessage, nil, "main.proto", rt, nil, false, depPub); got != descriptor.ScopeSymbolNone {
				t.Fatalf("%s classifyCandidateScopeSymbol(unknown sibling) = %v, want ScopeSymbolNone", tierName(tr), got)
			}
		}

		itemsType, err := snapType.Completions("main.proto", strings.Index(mainType, "acme.T")+len("acme.T"))
		if err != nil {
			t.Fatalf("%s Completions(acme.T): %v", tierName(tr), err)
		}
		typeLabels := collectTypeLabels(itemsType)
		if !slices.Contains(typeLabels, ".acme.Target") || slices.Contains(typeLabels, "acme.Target") {
			t.Fatalf("%s Completions(acme.T) = %v, want .acme.Target without acme.Target", tierName(tr), typeLabels)
		}

		if tr != tierEditableCSTOnly && tr != tierReadOnlyCSTOnly {
			var rooted CompletionItem
			for _, it := range itemsType {
				if it.Label == ".acme.Target" {
					rooted = it
					break
				}
			}
			if rooted.ImportPath != "dep/acme.proto" {
				t.Fatalf("%s .acme.Target ImportPath = %q, want dep/acme.proto", tierName(tr), rooted.ImportPath)
			}
			impEdit, already, okImp, pErr := snapType.PlanImportEdit("main.proto", rooted.ImportPath)
			if pErr != nil || !okImp || already {
				t.Fatalf("%s PlanImportEdit: (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
			}
			spliced, aErr := ApplyEdits([]byte(mainType), []TextEdit{
				{Span: rooted.ReplaceSpan, NewText: rooted.InsertText + " f = 1;"},
				impEdit,
			})
			if aErr != nil {
				t.Fatalf("%s ApplyEdits: %v", tierName(tr), aErr)
			}
			compileFiles := make(map[string][]byte, len(resFiles))
			for k, v := range resFiles {
				compileFiles[k] = v
			}
			compileFiles["main.proto"] = spliced
			if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            descSet,
				IncludeStandardImports: true,
			}); cErr != nil {
				t.Fatalf("%s spliced .acme.Target failed Compile: %v\n%s", tierName(tr), cErr, string(spliced))
			}

			// Negative control: unrooted `acme.Target f = 1;` fails Compile once `dep/acme.proto` is imported.
			compileFiles["main.proto"] = []byte("edition = \"2024\";\npackage acme;\nimport \"dep/acme.proto\";\nexport message Use {\n  acme.Target f = 1;\n}\n")
			_, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            descSet,
				IncludeStandardImports: true,
			})
			requireWorkspaceCompileErrorDiag(t, tierName(tr)+" unrooted acme.Target sibling self-shadowing", cErr, compile.CodeSymbolShadowed)
		}

		// SuggestedImports must reject shadowed `acme.Target` and accept `.acme.Target` and `Target`.
		badSugMain := "edition = \"2024\";\npackage acme;\nexport message Use {\n  acme.Target f = 1;\n}\n"
		wsBadSug, _, _ := buildSiblingWS(tr, badSugMain)
		badImps, err := wsBadSug.Snapshot().SuggestedImports("main.proto", strings.Index(badSugMain, "Target")+2)
		if err != nil {
			t.Fatalf("%s SuggestedImports(acme.Target): %v", tierName(tr), err)
		}
		if len(badImps) != 0 {
			t.Fatalf("%s SuggestedImports(acme.Target) = %v, want empty", tierName(tr), badImps)
		}

		for _, validRef := range []string{".acme.Target", "Target"} {
			okSugMain := "edition = \"2024\";\npackage acme;\nexport message Use {\n  " + validRef + " f = 1;\n}\n"
			wsOKSug, _, _ := buildSiblingWS(tr, okSugMain)
			okImps, sErr := wsOKSug.Snapshot().SuggestedImports("main.proto", strings.Index(okSugMain, "Target")+2)
			if sErr != nil {
				t.Fatalf("%s SuggestedImports(%q): %v", tierName(tr), validRef, sErr)
			}
			if !slices.Equal(okImps, []string{"dep/acme.proto"}) {
				t.Fatalf("%s SuggestedImports(%q) = %v, want [dep/acme.proto]", tierName(tr), validRef, okImps)
			}
		}

		// Bracketed aggregate extension completion `[` inside `package acme` must emit `[ext_field]`
		// rather than self-shadowed `[acme.ext_field]`.
		if tr != tierEditableCSTOnly && tr != tierReadOnlyCSTOnly {
			mainBrack := "edition = \"2024\";\npackage acme;\nimport \"container.proto\";\nexport message Use {\n  option (box) = { [ };\n}\n"
			wsBrack, bFiles, bDesc := buildSiblingWS(tr, mainBrack)
			snapBrack := wsBrack.Snapshot()
			itemsBrack, bErr := snapBrack.Completions("main.proto", strings.Index(mainBrack, "{ [")+len("{ ["))
			if bErr != nil {
				t.Fatalf("%s bracket Completions: %v", tierName(tr), bErr)
			}
			optLabels := collectOptionLabels(itemsBrack)
			if !slices.Contains(optLabels, "[ext_field]") || slices.Contains(optLabels, "[acme.ext_field]") {
				t.Fatalf("%s bracket Completions = %v, want [ext_field] without [acme.ext_field]", tierName(tr), optLabels)
			}
			var extItem CompletionItem
			for _, it := range itemsBrack {
				if it.Label == "[ext_field]" {
					extItem = it
					break
				}
			}
			impEdit, already, okImp, pErr := snapBrack.PlanImportEdit("main.proto", extItem.ImportPath)
			if pErr != nil || !okImp || already {
				t.Fatalf("%s bracket PlanImportEdit: (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
			}
			splicedExt, aErr := ApplyEdits([]byte(mainBrack), []TextEdit{
				{Span: extItem.ReplaceSpan, NewText: extItem.InsertText + "\"v\""},
				impEdit,
			})
			if aErr != nil {
				t.Fatalf("%s bracket ApplyEdits: %v", tierName(tr), aErr)
			}
			compileFiles := make(map[string][]byte, len(bFiles))
			for k, v := range bFiles {
				compileFiles[k] = v
			}
			compileFiles["main.proto"] = splicedExt
			if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            bDesc,
				IncludeStandardImports: true,
			}); cErr != nil {
				t.Fatalf("%s spliced [ext_field] failed Compile: %v\n%s", tierName(tr), cErr, string(splicedExt))
			}

			// Negative control: `[acme.ext_field]` fails Compile once `dep/acme.proto` is imported.
			compileFiles["main.proto"] = []byte("edition = \"2024\";\npackage acme;\nimport \"container.proto\";\nimport \"dep/acme.proto\";\nexport message Use {\n  option (box) = { [acme.ext_field]: \"v\" };\n}\n")
			_, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            bDesc,
				IncludeStandardImports: true,
			})
			requireWorkspaceCompileErrorDiag(t, tierName(tr)+" [acme.ext_field] sibling self-shadowing", cErr, compile.CodeAggregateInvalid)

			badExtSugMain := "edition = \"2024\";\npackage acme;\nimport \"container.proto\";\nexport message Use {\n  option (box) = { [acme.ext_field]: \"v\" };\n}\n"
			wsBadExtSug, _, _ := buildSiblingWS(tr, badExtSugMain)
			badExtImps, sErr := wsBadExtSug.Snapshot().SuggestedImports("main.proto", strings.Index(badExtSugMain, "ext_field")+2)
			if sErr != nil {
				t.Fatalf("%s SuggestedImports([acme.ext_field]): %v", tierName(tr), sErr)
			}
			if len(badExtImps) != 0 {
				t.Fatalf("%s SuggestedImports([acme.ext_field]) = %v, want empty", tierName(tr), badExtImps)
			}

			okExtSugMain := "edition = \"2024\";\npackage acme;\nimport \"container.proto\";\nexport message Use {\n  option (box) = { [ext_field]: \"v\" };\n}\n"
			wsOKExtSug, _, _ := buildSiblingWS(tr, okExtSugMain)
			okExtImps, sErr := wsOKExtSug.Snapshot().SuggestedImports("main.proto", strings.Index(okExtSugMain, "ext_field")+2)
			if sErr != nil {
				t.Fatalf("%s SuggestedImports([ext_field]): %v", tierName(tr), sErr)
			}
			if !slices.Equal(okExtImps, []string{"dep/acme.proto"}) {
				t.Fatalf("%s SuggestedImports([ext_field]) = %v, want [dep/acme.proto]", tierName(tr), okExtImps)
			}
		}
	}

	// Proto2 group sibling (`package Acme` + `optional group Acme = 100 {}` registers `Acme.Acme` SymbolMessage
	// and `Acme.acme` SymbolExtension) vs separate extension-before-message duplicate (`optional int32 acme = 100`
	// registers `acme.acme` SymbolExtension first).
	proto2Box := []byte("syntax = \"proto2\";\npackage Acme;\nmessage Box {\n  extensions 100 to 200;\n}\n")
	roGroupAcme := []byte("syntax = \"proto2\";\npackage Acme;\nimport \"box.proto\";\nextend Box {\n  optional group Acme = 100 {}\n}\nmessage Target {}\n")
	p2GroupMain := "syntax = \"proto2\";\npackage Acme;\nmessage Use {\n  optional Acme.T\n}\n"

	wsGroupSib, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"box.proto":           proto2Box,
			"ro/group_acme.proto": roGroupAcme,
			"main.proto":          []byte(p2GroupMain),
		}),
		Files:                  []string{"box.proto", "main.proto"},
		ReadOnlyFiles:          []string{"ro/group_acme.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	groupItems, err := wsGroupSib.Snapshot().Completions("main.proto", strings.Index(p2GroupMain, "Acme.T")+len("Acme.T"))
	if err != nil {
		t.Fatal(err)
	}
	groupLabels := collectTypeLabels(groupItems)
	if !slices.Contains(groupLabels, ".Acme.Target") || slices.Contains(groupLabels, "Acme.Target") {
		t.Fatalf("proto2 group sibling Completions(Acme.T) = %v, want .Acme.Target without Acme.Target", groupLabels)
	}
	if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"box.proto":           proto2Box,
			"ro/group_acme.proto": roGroupAcme,
			"main.proto":          []byte("syntax = \"proto2\";\npackage Acme;\nimport \"ro/group_acme.proto\";\nmessage Use {\n  optional .Acme.Target f = 1;\n}\n"),
		}),
		IncludeStandardImports: true,
	}); cErr != nil {
		t.Fatalf("proto2 group sibling .Acme.Target failed Compile: %v", cErr)
	}
	_, p2GroupErr := compile.Compile([]string{"main.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"box.proto":           proto2Box,
			"ro/group_acme.proto": roGroupAcme,
			"main.proto":          []byte("syntax = \"proto2\";\npackage Acme;\nimport \"ro/group_acme.proto\";\nmessage Use {\n  optional Acme.Target f = 1;\n}\n"),
		}),
		IncludeStandardImports: true,
	})
	requireWorkspaceCompileErrorDiag(t, "proto2 group sibling unrooted Acme.Target", p2GroupErr, compile.CodeSymbolShadowed)

	proto2LowerBox := []byte("syntax = \"proto2\";\npackage acme;\nmessage Box {\n  extensions 100 to 200;\n}\n")
	roExtFirst := []byte("syntax = \"proto2\";\npackage acme;\nimport \"box.proto\";\nextend Box {\n  optional int32 acme = 100;\n}\nmessage acme {}\nmessage Target {}\n")
	p2LowerMain := "syntax = \"proto2\";\npackage acme;\nmessage Use {\n  optional acme.T\n}\n"
	wsExtFirst, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"box.proto":          proto2LowerBox,
			"ro/ext_first.proto": roExtFirst,
			"main.proto":         []byte(p2LowerMain),
		}),
		Files:                  []string{"box.proto", "main.proto"},
		ReadOnlyFiles:          []string{"ro/ext_first.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapExtFirst := wsExtFirst.Snapshot()
	if got := snapExtFirst.classifyCandidateScopeSymbol("acme.acme", "acme", "acme.Target", compile.SymbolMessage, nil, "main.proto", map[string]bool{"main.proto": true}, nil, false, snapExtFirst.publicImportClosure("ro/ext_first.proto", "acme")); got != descriptor.ScopeSymbolValue {
		t.Fatalf("classifyCandidateScopeSymbol(separate ext before msg) = %v, want ScopeSymbolValue", got)
	}

	// 2. Cross-kind duplicate (`a_enum.proto` `enum Status { Foo = 0; }` + `b_msg.proto` `message Foo {}`),
	// cross-file `local`-shadowed duplicate (`a_local.proto` `local message LocalFoo {}` + `b_export.proto` `export message LocalFoo {}`),
	// and intra-file duplicate (`enum S { IntraFoo = 0; }` + `message IntraFoo {}`).
	aEnumProto := []byte("edition = \"2024\";\npackage acme;\nexport enum Status {\n  Foo = 0;\n}\n")
	bMsgProto := []byte("edition = \"2024\";\npackage acme;\nexport message Foo {\n  extensions 1 to 10;\n}\nexport message CleanMsg {\n  extensions 1 to 10;\n}\n")
	aLocalProto := []byte("edition = \"2024\";\npackage acme;\nlocal message LocalFoo {\n  extensions 1 to 10;\n}\nexport message CleanFromLocalFile {\n  extensions 1 to 10;\n}\n")
	bExportProto := []byte("edition = \"2024\";\npackage acme;\nexport message LocalFoo {\n  extensions 1 to 10;\n}\nexport message CleanFromExportFile {\n  extensions 1 to 10;\n}\n")
	intraDupProto := []byte("edition = \"2024\";\npackage acme;\nexport enum IntraEnum {\n  IntraFoo = 0;\n}\nexport message IntraFoo {\n  extensions 1 to 10;\n}\nexport message CleanIntraMsg {\n  extensions 1 to 10;\n}\n")

	dupMain := `edition = "2024";
package acme;
import "a_enum.proto";
import "b_msg.proto";
import "a_local.proto";
import "b_export.proto";
import "intra_dup.proto";

service Api {
  rpc CallEnumDup(Fo
  rpc CallLocalDup(LocalFo
  rpc CallIntraDup(IntraFo
  rpc CallClean(Clean
}

extend Fo
`
	wsDup, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a_enum.proto":    aEnumProto,
			"b_msg.proto":     bMsgProto,
			"a_local.proto":   aLocalProto,
			"b_export.proto":  bExportProto,
			"intra_dup.proto": intraDupProto,
			"main.proto":      []byte(dupMain),
		}),
		Files: []string{
			"a_enum.proto", "b_msg.proto", "a_local.proto", "b_export.proto", "intra_dup.proto", "main.proto",
		},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapDup := wsDup.Snapshot()

	for _, tc := range []struct {
		marker    string
		forbidden string
	}{
		{"rpc CallEnumDup(Fo", "Foo"},
		{"rpc CallLocalDup(LocalFo", "LocalFoo"},
		{"rpc CallIntraDup(IntraFo", "IntraFoo"},
		{"extend Fo", "Foo"},
	} {
		off := strings.Index(dupMain, tc.marker) + len(tc.marker)
		items, cErr := snapDup.Completions("main.proto", off)
		if cErr != nil {
			t.Fatalf("Completions(%s): %v", tc.marker, cErr)
		}
		for _, lbl := range collectTypeLabels(items) {
			if lbl == tc.forbidden || strings.HasSuffix(lbl, "."+tc.forbidden) {
				t.Fatalf("Completions(%s) leaked invalid duplicate %q in %v", tc.marker, lbl, collectTypeLabels(items))
			}
		}
	}

	cleanOff := strings.Index(dupMain, "rpc CallClean(Clean") + len("rpc CallClean(Clean")
	cleanItems, err := snapDup.Completions("main.proto", cleanOff)
	if err != nil {
		t.Fatal(err)
	}
	cleanLabels := collectTypeLabels(cleanItems)
	for _, want := range []string{"CleanMsg", "CleanFromLocalFile", "CleanFromExportFile", "CleanIntraMsg"} {
		if !slices.Contains(cleanLabels, want) {
			t.Fatalf("Completions(rpc CallClean) missing %q in %v", want, cleanLabels)
		}
	}

	// Also verify extend LocalFo<cursor> and extend IntraFo<cursor> reject shadowed duplicates,
	// and unimported `intra_dup.proto` rejects `IntraFoo` via `willResolveAfterRuntimeImport`.
	unimpIntraMain := `edition = "2024";
package acme;
import "a_local.proto";
import "b_export.proto";

extend LocalFo

service UnimpApi {
  rpc CallUnimpIntra(IntraFo
  rpc CallUnimpClean(CleanIntra
  rpc SugBad(IntraFoo) returns (CleanIntraMsg);
}
`
	wsUnimpIntra, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a_local.proto":   aLocalProto,
			"b_export.proto":  bExportProto,
			"intra_dup.proto": intraDupProto,
			"main.proto":      []byte(unimpIntraMain),
		}),
		Files:                  []string{"a_local.proto", "b_export.proto", "intra_dup.proto", "main.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapUnimpIntra := wsUnimpIntra.Snapshot()

	extLocalItems, err := snapUnimpIntra.Completions("main.proto", strings.Index(unimpIntraMain, "extend LocalFo")+len("extend LocalFo"))
	if err != nil {
		t.Fatal(err)
	}
	for _, lbl := range collectTypeLabels(extLocalItems) {
		if lbl == "LocalFoo" || strings.HasSuffix(lbl, ".LocalFoo") {
			t.Fatalf("extend LocalFo leaked local-shadowed duplicate %q", lbl)
		}
	}

	unimpIntraItems, err := snapUnimpIntra.Completions("main.proto", strings.Index(unimpIntraMain, "rpc CallUnimpIntra(IntraFo")+len("rpc CallUnimpIntra(IntraFo"))
	if err != nil {
		t.Fatal(err)
	}
	for _, lbl := range collectTypeLabels(unimpIntraItems) {
		if lbl == "IntraFoo" || strings.HasSuffix(lbl, ".IntraFoo") {
			t.Fatalf("unimported intra_dup.proto leaked IntraFoo: %v", collectTypeLabels(unimpIntraItems))
		}
	}

	unimpCleanItems, err := snapUnimpIntra.Completions("main.proto", strings.Index(unimpIntraMain, "rpc CallUnimpClean(CleanIntra")+len("rpc CallUnimpClean(CleanIntra"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(collectTypeLabels(unimpCleanItems), "CleanIntraMsg") {
		t.Fatalf("unimported intra_dup.proto missing CleanIntraMsg: %v", collectTypeLabels(unimpCleanItems))
	}

	badIntraSug, err := snapUnimpIntra.SuggestedImports("main.proto", strings.Index(unimpIntraMain, "SugBad(IntraFoo)")+len("SugBad(In"))
	if err != nil {
		t.Fatal(err)
	}
	if len(badIntraSug) != 0 {
		t.Fatalf("SuggestedImports(unimported IntraFoo) = %v, want empty", badIntraSug)
	}
	okIntraSug, err := snapUnimpIntra.SuggestedImports("main.proto", strings.Index(unimpIntraMain, "returns (CleanIntraMsg)")+len("returns (Clean"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(okIntraSug, []string{"intra_dup.proto"}) {
		t.Fatalf("SuggestedImports(unimported CleanIntraMsg) = %v, want [intra_dup.proto]", okIntraSug)
	}

	// Verify `willResolveCandidate` and `willResolveAfterRuntimeImport` reject intra-file cross-kind
	// collisions (`acme.IntraFoo` registered in `compRes.Symbols()` as `SymbolEnumValue` inside
	// `intra_dup.proto` when queried for `compile.SymbolMessage`).
	dupCompRes, _, _ := snapDup.compileFilePartial("main.proto")
	dupRtDeps := map[string]bool{"main.proto": true, "intra_dup.proto": true}
	if snapDup.willResolveCandidate("intra_dup.proto", "acme", "acme.IntraFoo", compile.SymbolMessage, false, "acme.", "acme", "IntraFoo", compile.LookupAll, dupCompRes, "main.proto", dupRtDeps, nil, false) {
		t.Fatal("willResolveCandidate(intra-file SymbolEnumValue vs SymbolMessage) = true, want false")
	}
	unimpIntraCompRes, _, _ := snapUnimpIntra.compileFilePartial("main.proto")
	if snapUnimpIntra.willResolveAfterRuntimeImport("intra_dup.proto", "acme", "acme.IntraFoo", compile.SymbolMessage, "acme.", "acme", "IntraFoo", compile.LookupAll, unimpIntraCompRes, "main.proto", map[string]bool{"main.proto": true}, nil, false) {
		t.Fatal("willResolveAfterRuntimeImport(intra-file SymbolEnumValue vs SymbolMessage) = true, want false")
	}

	// 3. `collectMatchingRuntimeTypeImports` passes `allowOpt = false` across both descriptor-backed
	// (`Options.Files`) and CST-backed (`ReadOnlyFiles`) candidates, so an inner-scope `import option`
	// extension (`acme.inner.RpcTarget` / `acme.inner.RoRpcTarget`) never shadows `rpc` message types
	// in outer package `acme`.
	optRpcShadow := []byte("edition = \"2024\";\npackage acme.inner;\noption features.enforce_naming_style = STYLE_LEGACY;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions {\n  int32 RpcTarget = 50021;\n  int32 RoRpcTarget = 50022;\n}\n")
	wsRpcTarget := []byte("edition = \"2024\";\npackage acme;\nexport message RpcTarget {}\n")
	roRpcTarget := []byte("edition = \"2024\";\npackage acme;\nexport message RoRpcTarget {}\n")
	rpcOptMain := "edition = \"2024\";\npackage acme.inner;\nimport option \"opt_rpc.proto\";\nservice S {\n  rpc Call(RpcTarget) returns (RoRpcTarget);\n}\n"
	rpcOptFiles := map[string][]byte{
		"opt_rpc.proto":       optRpcShadow,
		"dep/ws_target.proto": wsRpcTarget,
		"ro/ro_target.proto":  roRpcTarget,
		"main.proto":          []byte(rpcOptMain),
	}
	wsRpcOpt, err := New(Options{
		Resolver:               source.MustNewMap(rpcOptFiles),
		Files:                  []string{"dep/ws_target.proto", "main.proto", "opt_rpc.proto"},
		ReadOnlyFiles:          []string{"ro/ro_target.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapRpcOpt := wsRpcOpt.Snapshot()
	wsTargetImps, err := snapRpcOpt.SuggestedImports("main.proto", strings.Index(rpcOptMain, "(RpcTarget)")+3)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(wsTargetImps, []string{"dep/ws_target.proto"}) {
		t.Fatalf("SuggestedImports(RpcTarget with inner optDeps extension) = %v, want [dep/ws_target.proto]", wsTargetImps)
	}
	roTargetImps, err := snapRpcOpt.SuggestedImports("main.proto", strings.Index(rpcOptMain, "(RoRpcTarget)")+3)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(roTargetImps, []string{"ro/ro_target.proto"}) {
		t.Fatalf("SuggestedImports(RoRpcTarget with inner optDeps extension) = %v, want [ro/ro_target.proto]", roTargetImps)
	}
	rpcOptFiles["main.proto"] = []byte("edition = \"2024\";\npackage acme.inner;\nimport \"dep/ws_target.proto\";\nimport \"ro/ro_target.proto\";\nimport option \"opt_rpc.proto\";\nservice S {\n  rpc Call(RpcTarget) returns (RoRpcTarget);\n}\n")
	if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
		Resolver:               source.MustNewMap(rpcOptFiles),
		IncludeStandardImports: true,
	}); cErr != nil {
		t.Fatalf("Compile(RpcTarget + RoRpcTarget with inner optDeps extensions) failed: %v", cErr)
	}
}

func TestPublicImportClosureAndCSTDeclarationKindParity(t *testing.T) {
	t.Parallel()

	type depTier int
	const (
		tierEditable depTier = iota
		tierEditableCSTOnly
		tierReadOnly
		tierReadOnlyCSTOnly
		tierDescriptorSet
	)
	tierName := func(tr depTier) string {
		switch tr {
		case tierEditable:
			return "editable"
		case tierEditableCSTOnly:
			return "editable_cst_only"
		case tierReadOnly:
			return "readonly"
		case tierReadOnlyCSTOnly:
			return "readonly_cst_only"
		case tierDescriptorSet:
			return "descriptor_set"
		default:
			return "unknown"
		}
	}
	isCSTOnlyTier := func(tr depTier) bool {
		return tr == tierEditableCSTOnly || tr == tierReadOnlyCSTOnly
	}
	compileSet := func(files map[string][]byte, partial bool, entries ...string) *descriptor.Set {
		t.Helper()
		res, err := compile.Compile(entries, compile.Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    true,
			Partial:                partial,
		})
		if err != nil && !partial {
			t.Fatalf("compileSet(%v): %v", entries, err)
		}
		if res == nil || res.Set() == nil {
			t.Fatalf("compileSet(%v) returned nil descriptor set (err=%v)", entries, err)
		}
		return res.Set()
	}
	buildTierWS := func(
		tr depTier,
		baseFiles map[string][]byte,
		baseEditable []string,
		depValidFiles map[string][]byte,
		depCSTFiles map[string][]byte,
		descSet *descriptor.Set,
	) (*Workspace, map[string][]byte, *descriptor.Set) {
		t.Helper()
		resFiles := make(map[string][]byte, len(baseFiles)+len(depValidFiles))
		for k, v := range baseFiles {
			resFiles[k] = v
		}
		editable := slices.Clone(baseEditable)
		var ro []string
		var activeDesc *descriptor.Set
		switch tr {
		case tierEditable:
			for k, v := range depValidFiles {
				resFiles[k] = v
				editable = append(editable, k)
			}
		case tierEditableCSTOnly:
			for k, v := range depCSTFiles {
				resFiles[k] = v
				editable = append(editable, k)
			}
		case tierReadOnly:
			for k, v := range depValidFiles {
				resFiles[k] = v
				ro = append(ro, k)
			}
		case tierReadOnlyCSTOnly:
			for k, v := range depCSTFiles {
				resFiles[k] = v
				ro = append(ro, k)
			}
		case tierDescriptorSet:
			activeDesc = descSet
		}
		ws, err := New(Options{
			Resolver:               source.MustNewMap(resFiles),
			Files:                  editable,
			ReadOnlyFiles:          ro,
			Descriptors:            activeDesc,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("%s: New: %v", tierName(tr), err)
		}
		return ws, resFiles, activeDesc
	}
	collectTypeItems := func(items []CompletionItem) []CompletionItem {
		var out []CompletionItem
		for _, it := range items {
			if it.Kind == CompletionMessageType || it.Kind == CompletionEnumType {
				out = append(out, it)
			}
		}
		return out
	}

	// 1. Direct boundary, diamond post-order, private/option/missing edge filtering,
	// cycle termination, and left-to-right sibling precedence in publicImportClosure.
	if got := (*Snapshot)(nil).publicImportClosure("x.proto", "acme"); !slices.Equal(got, []pubClosureFile{{path: "x.proto", pkg: "acme"}}) {
		t.Fatalf("nil Snapshot.publicImportClosure = %+v, want [{x.proto acme}]", got)
	}
	if kind, isMap, ok := (*Snapshot)(nil).lookupNonSymsSymbolInFile("x.proto", "acme.M"); ok || isMap || kind != 0 {
		t.Fatalf("nil Snapshot.lookupNonSymsSymbolInFile = (%v, %v, %v), want (0, false, false)", kind, isMap, ok)
	}

	diamondFiles := map[string][]byte{
		"base.proto":   []byte("edition = \"2024\";\npackage acme.base;\nexport message Base {}\n"),
		"left.proto":   []byte("edition = \"2024\";\npackage acme.left;\nimport public \"base.proto\";\nexport message Left {}\n"),
		"right.proto":  []byte("edition = \"2024\";\npackage acme.right;\nimport public \"base.proto\";\nexport message Right {}\n"),
		"priv.proto":   []byte("edition = \"2024\";\npackage acme.priv;\nexport message Priv {}\n"),
		"opt.proto":    []byte("edition = \"2024\";\npackage acme.opt;\nexport message Opt {}\n"),
		"facade.proto": []byte("edition = \"2024\";\npackage acme;\nimport \"priv.proto\";\nimport option \"opt.proto\";\nimport public \"left.proto\";\nimport public \"right.proto\";\nimport public \"BaseMissing.proto\";\nexport message Facade {}\n"),
		"cyc_a.proto":  []byte("edition = \"2024\";\npackage cyc.a;\nimport public \"cyc_b.proto\";\nexport message A {}\n"),
		"cyc_b.proto":  []byte("edition = \"2024\";\npackage cyc.b;\nimport public \"cyc_a.proto\";\nexport message B {}\n"),
	}
	wsDiamond, err := New(Options{
		Resolver:               source.MustNewMap(diamondFiles),
		Files:                  []string{"cyc_a.proto", "cyc_b.proto"},
		ReadOnlyFiles:          []string{"base.proto", "left.proto", "right.proto", "priv.proto", "opt.proto", "facade.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapDiamond := wsDiamond.Snapshot()
	if got := snapDiamond.publicImportClosure("", "acme"); !slices.Equal(got, []pubClosureFile{{path: "", pkg: "acme"}}) {
		t.Fatalf("empty defFile publicImportClosure = %+v, want [{ acme}]", got)
	}
	if kind, isMap, ok := snapDiamond.lookupNonSymsSymbolInFile("", "acme.M"); ok || isMap || kind != 0 {
		t.Fatalf("empty filePath lookupNonSymsSymbolInFile = (%v, %v, %v), want (0, false, false)", kind, isMap, ok)
	}
	if kind, isMap, ok := snapDiamond.lookupNonSymsSymbolInFile("base.proto", ""); ok || isMap || kind != 0 {
		t.Fatalf("empty fn lookupNonSymsSymbolInFile = (%v, %v, %v), want (0, false, false)", kind, isMap, ok)
	}
	wantDiamond := []pubClosureFile{
		{path: "base.proto", pkg: "acme.base"},
		{path: "left.proto", pkg: "acme.left"},
		{path: "right.proto", pkg: "acme.right"},
		{path: "facade.proto", pkg: "acme"},
	}
	if got := snapDiamond.publicImportClosure("facade.proto", "acme"); !slices.Equal(got, wantDiamond) {
		t.Fatalf("diamond publicImportClosure = %+v, want %+v", got, wantDiamond)
	}
	wantCyc := []pubClosureFile{
		{path: "cyc_b.proto", pkg: "cyc.b"},
		{path: "cyc_a.proto", pkg: "cyc.a"},
	}
	if got := snapDiamond.publicImportClosure("cyc_a.proto", "cyc.a"); !slices.Equal(got, wantCyc) {
		t.Fatalf("cycle publicImportClosure = %+v, want %+v", got, wantCyc)
	}

	// Left-to-right topological sibling order: `pub1.proto` (`SymbolExtension` at `acme.acme`)
	// before `pub2.proto` (`SymbolMessage` at `acme.acme`) keeps `acme.acme` as `ScopeSymbolValue`
	// (allowing unrooted `acme.Target`), whereas `pub2.proto` before `pub1.proto` makes `acme.acme`
	// `ScopeSymbolType` (requiring rooted `.acme.Target`).
	orderBoxProto := []byte("syntax = \"proto2\";\npackage acme;\nmessage Box {\n  extensions 100 to 200;\n}\n")
	orderExtProto := []byte("syntax = \"proto2\";\npackage acme;\nimport \"box.proto\";\nextend Box {\n  optional int32 acme = 100;\n}\n")
	orderMsgProto := []byte("syntax = \"proto2\";\npackage acme;\nmessage acme {}\n")
	orderMainSrc := "syntax = \"proto2\";\npackage acme;\nmessage Use {\n  optional acme.T\n}\n"
	for _, extFirst := range []bool{true, false} {
		var facadeOrderSrc string
		if extFirst {
			facadeOrderSrc = "syntax = \"proto2\";\npackage acme;\nimport public \"pub_ext.proto\";\nimport public \"pub_msg.proto\";\nmessage Target {}\n"
		} else {
			facadeOrderSrc = "syntax = \"proto2\";\npackage acme;\nimport public \"pub_msg.proto\";\nimport public \"pub_ext.proto\";\nmessage Target {}\n"
		}
		wsOrder, wErr := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"box.proto":        orderBoxProto,
				"pub_ext.proto":    orderExtProto,
				"pub_msg.proto":    orderMsgProto,
				"facade_ord.proto": []byte(facadeOrderSrc),
				"main.proto":       []byte(orderMainSrc),
			}),
			Files:                  []string{"box.proto", "main.proto"},
			ReadOnlyFiles:          []string{"pub_ext.proto", "pub_msg.proto", "facade_ord.proto"},
			IncludeStandardImports: true,
		})
		if wErr != nil {
			t.Fatal(wErr)
		}
		ordItems, cErr := wsOrder.Snapshot().Completions("main.proto", strings.Index(orderMainSrc, "acme.T")+len("acme.T"))
		if cErr != nil {
			t.Fatal(cErr)
		}
		var ordLabels []string
		for _, it := range collectTypeItems(ordItems) {
			if it.ImportPath == "facade_ord.proto" {
				ordLabels = append(ordLabels, it.Label)
			}
		}
		wantLbl := ".acme.Target"
		if extFirst {
			wantLbl = "acme.Target"
		}
		if !slices.Equal(ordLabels, []string{wantLbl}) {
			t.Fatalf("extFirst=%v Completions(acme.T) for facade_ord.proto = %v, want [%s]", extFirst, ordLabels, wantLbl)
		}
	}

	// 2. Cross-package `facade.proto` (`package acme` publicly importing `pub.proto` in `package acme.sub`)
	// completed from `main.proto` (`package acme.sub`) across all 5 tiers:
	// `Pay` -> `acme.Payload` (not bare `Payload`), `rpc Call(RPCRo` -> `acme.RPCRoute` (not bare `RPCRoute`),
	// and `SuggestedImports` rejecting bare `rpc Bad(RPCRoute)` while accepting `returns (acme.RPCRoute)`.
	pubSubValid := []byte(`edition = "2024";
package acme.sub;
export message Payload {}
export enum RPCRoute {
  RPC_ROUTE_UNSPECIFIED = 0;
}
`)
	pubSubCST := []byte("edition = \"2024\";\npackage acme.sub;\nexport message Payload\nexport enum RPCRoute {\n  RPC_ROUTE_UNSPECIFIED = 0\n")
	privNonShadowValid := []byte("edition = \"2024\";\npackage acme.sub;\nexport message PrivOnly {}\n")
	facadeCrossValid := []byte(`edition = "2024";
package acme;
import "priv_non_shadow.proto";
import public "pub.proto";
export message Payload {}
export message RPCRoute {}
export message PrivOnly {}
`)
	facadeCrossCST := []byte("edition = \"2024\";\npackage acme;\nimport \"priv_non_shadow.proto\";\nimport public \"pub.proto\";\nexport message Payload\nexport message RPCRoute\nexport message PrivOnly\n")
	facadeCrossDescSet := compileSet(map[string][]byte{
		"priv_non_shadow.proto": privNonShadowValid,
		"pub.proto":             pubSubValid,
		"facade.proto":          facadeCrossValid,
	}, false, "facade.proto")

	for _, tr := range []depTier{tierEditable, tierEditableCSTOnly, tierReadOnly, tierReadOnlyCSTOnly, tierDescriptorSet} {
		// (a) Field type completion at `Pay` inside `package acme.sub`.
		// Also verify private import `priv_non_shadow.proto` inside `facade.proto` does NOT shadow bare `PrivOnly`!
		mainField := "edition = \"2024\";\npackage acme.sub;\nexport message Use {\n  Pay\n  PrivOn\n}\n"
		wsField, resFiles, activeDesc := buildTierWS(
			tr,
			map[string][]byte{"main.proto": []byte(mainField)},
			[]string{"main.proto"},
			map[string][]byte{"priv_non_shadow.proto": privNonShadowValid, "pub.proto": pubSubValid, "facade.proto": facadeCrossValid},
			map[string][]byte{"priv_non_shadow.proto": privNonShadowValid, "pub.proto": pubSubCST, "facade.proto": facadeCrossCST},
			facadeCrossDescSet,
		)
		snapField := wsField.Snapshot()

		payItems, err := snapField.Completions("main.proto", strings.Index(mainField, "  Pay")+len("  Pay"))
		if err != nil {
			t.Fatalf("%s Completions(Pay): %v", tierName(tr), err)
		}
		var facadePay *CompletionItem
		for i := range payItems {
			it := &payItems[i]
			if it.ImportPath == "facade.proto" && (it.Kind == CompletionMessageType || it.Kind == CompletionEnumType) {
				if it.Label == "Payload" {
					t.Fatalf("%s Completions(Pay) emitted shadowed bare Payload for facade.proto: %+v", tierName(tr), *it)
				}
				if it.Label == "acme.Payload" {
					facadePay = it
				}
			}
		}
		if facadePay == nil {
			t.Fatalf("%s Completions(Pay) missing acme.Payload from facade.proto in %+v", tierName(tr), collectTypeItems(payItems))
		}

		privItems, err := snapField.Completions("main.proto", strings.Index(mainField, "  PrivOn")+len("  PrivOn"))
		if err != nil {
			t.Fatalf("%s Completions(PrivOn): %v", tierName(tr), err)
		}
		foundBarePriv := false
		for _, it := range privItems {
			if it.ImportPath == "facade.proto" && it.Label == "PrivOnly" {
				foundBarePriv = true
			}
		}
		if !foundBarePriv {
			t.Fatalf("%s private import inside facade.proto falsely shadowed bare PrivOnly: %+v", tierName(tr), collectTypeItems(privItems))
		}

		if !isCSTOnlyTier(tr) {
			mainFieldSingle := "edition = \"2024\";\npackage acme.sub;\nexport message Use {\n  Pay\n}\n"
			wsSingle, sFiles, sDesc := buildTierWS(
				tr,
				map[string][]byte{"main.proto": []byte(mainFieldSingle)},
				[]string{"main.proto"},
				map[string][]byte{"priv_non_shadow.proto": privNonShadowValid, "pub.proto": pubSubValid, "facade.proto": facadeCrossValid},
				nil,
				facadeCrossDescSet,
			)
			snapSingle := wsSingle.Snapshot()
			sItems, sErr := snapSingle.Completions("main.proto", strings.Index(mainFieldSingle, "  Pay")+len("  Pay"))
			if sErr != nil {
				t.Fatal(sErr)
			}
			var chosen CompletionItem
			for _, it := range sItems {
				if it.ImportPath == "facade.proto" && it.Label == "acme.Payload" {
					chosen = it
					break
				}
			}
			impEdit, already, okImp, pErr := snapSingle.PlanImportEdit("main.proto", chosen.ImportPath)
			if pErr != nil || !okImp || already {
				t.Fatalf("%s PlanImportEdit(facade.proto): (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
			}
			splicedPay, aErr := ApplyEdits([]byte(mainFieldSingle), []TextEdit{
				{Span: chosen.ReplaceSpan, NewText: chosen.InsertText + " p = 1;"},
				impEdit,
			})
			if aErr != nil {
				t.Fatal(aErr)
			}
			compileFiles := make(map[string][]byte, len(sFiles))
			for k, v := range sFiles {
				compileFiles[k] = v
			}
			compileFiles["main.proto"] = splicedPay
			cRes, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            sDesc,
				IncludeStandardImports: true,
			})
			if cErr != nil {
				t.Fatalf("%s spliced acme.Payload failed Compile: %v\n%s", tierName(tr), cErr, string(splicedPay))
			}
			mainDF, ok := cRes.Set().FileByPath("main.proto")
			if !ok {
				t.Fatalf("%s missing compiled main.proto descriptor", tierName(tr))
			}
			gotFieldMsg := mainDF.Messages().ByName("Use").Fields().ByName("p").Message().FullName()
			if gotFieldMsg != "acme.Payload" {
				t.Fatalf("%s field p linked to %q, want acme.Payload", tierName(tr), gotFieldMsg)
			}
		}

		// (b) RPC input type completion `rpc Call(RPCRo` and `SuggestedImports` on `rpc Bad(RPCRoute) returns (acme.RPCRoute)`.
		mainRPC := "edition = \"2024\";\npackage acme.sub;\nservice S {\n  rpc Call(RPCRo\n}\n"
		wsRPC, _, _ := buildTierWS(
			tr,
			map[string][]byte{"main.proto": []byte(mainRPC)},
			[]string{"main.proto"},
			map[string][]byte{"priv_non_shadow.proto": privNonShadowValid, "pub.proto": pubSubValid, "facade.proto": facadeCrossValid},
			map[string][]byte{"priv_non_shadow.proto": privNonShadowValid, "pub.proto": pubSubCST, "facade.proto": facadeCrossCST},
			facadeCrossDescSet,
		)
		snapRPC := wsRPC.Snapshot()
		rpcItems, err := snapRPC.Completions("main.proto", strings.Index(mainRPC, "RPCRo")+len("RPCRo"))
		if err != nil {
			t.Fatalf("%s Completions(rpc Call(RPCRo): %v", tierName(tr), err)
		}
		var rpcChosen *CompletionItem
		for i := range rpcItems {
			it := &rpcItems[i]
			if it.Kind == CompletionMessageType || it.Kind == CompletionEnumType {
				if it.Label == "RPCRoute" {
					t.Fatalf("%s Completions(rpc Call(RPCRo) emitted shadowed bare RPCRoute: %+v", tierName(tr), *it)
				}
				if it.ImportPath == "facade.proto" && it.Label == "acme.RPCRoute" {
					rpcChosen = it
				}
			}
		}
		if rpcChosen == nil {
			t.Fatalf("%s Completions(rpc Call(RPCRo) missing acme.RPCRoute in %+v", tierName(tr), collectTypeItems(rpcItems))
		}

		if !isCSTOnlyTier(tr) {
			impEdit, already, okImp, pErr := snapRPC.PlanImportEdit("main.proto", rpcChosen.ImportPath)
			if pErr != nil || !okImp || already {
				t.Fatalf("%s RPC PlanImportEdit: (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
			}
			splicedRPC, aErr := ApplyEdits([]byte(mainRPC), []TextEdit{
				{Span: rpcChosen.ReplaceSpan, NewText: rpcChosen.InsertText + ") returns (" + rpcChosen.InsertText + ");"},
				impEdit,
			})
			if aErr != nil {
				t.Fatal(aErr)
			}
			compileFiles := make(map[string][]byte, len(resFiles))
			for k, v := range resFiles {
				compileFiles[k] = v
			}
			compileFiles["main.proto"] = splicedRPC
			if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            activeDesc,
				IncludeStandardImports: true,
			}); cErr != nil {
				t.Fatalf("%s spliced acme.RPCRoute failed Compile: %v\n%s", tierName(tr), cErr, string(splicedRPC))
			}

			// Negative control: bare `rpc Bad(RPCRoute)` fails Compile once `facade.proto` is imported.
			compileFiles["main.proto"] = []byte("edition = \"2024\";\npackage acme.sub;\nimport \"facade.proto\";\nservice S {\n  rpc Bad(RPCRoute) returns (acme.RPCRoute);\n}\n")
			_, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            activeDesc,
				IncludeStandardImports: true,
			})
			requireWorkspaceCompileErrorDiag(t, tierName(tr)+" bare rpc Bad(RPCRoute) enum shadowing", cErr, compile.CodeSymbolNotMessage)
		}

		mainSugRPC := "edition = \"2024\";\npackage acme.sub;\nservice S {\n  rpc Bad(RPCRoute) returns (acme.RPCRoute);\n}\n"
		wsSugRPC, _, _ := buildTierWS(
			tr,
			map[string][]byte{"main.proto": []byte(mainSugRPC)},
			[]string{"main.proto"},
			map[string][]byte{"priv_non_shadow.proto": privNonShadowValid, "pub.proto": pubSubValid, "facade.proto": facadeCrossValid},
			map[string][]byte{"priv_non_shadow.proto": privNonShadowValid, "pub.proto": pubSubCST, "facade.proto": facadeCrossCST},
			facadeCrossDescSet,
		)
		snapSugRPC := wsSugRPC.Snapshot()
		badRPCImps, err := snapSugRPC.SuggestedImports("main.proto", strings.Index(mainSugRPC, "Bad(RPCRoute)")+len("Bad(RPC"))
		if err != nil {
			t.Fatal(err)
		}
		if len(badRPCImps) != 0 {
			t.Fatalf("%s SuggestedImports(bare RPCRoute) = %v, want empty", tierName(tr), badRPCImps)
		}
		okRPCImps, err := snapSugRPC.SuggestedImports("main.proto", strings.Index(mainSugRPC, "returns (acme.RPCRoute)")+len("returns (acme.RPC"))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(okRPCImps, []string{"facade.proto"}) {
			t.Fatalf("%s SuggestedImports(acme.RPCRoute) = %v, want [facade.proto]", tierName(tr), okRPCImps)
		}
	}

	// Subpackage `ScopeSymbolAggregate` from `pubClosure`: `pub.proto` in `package acme.sub`,
	// `facade.proto` in root package declaring `export message sub {}`, completed from `main.proto` (`package acme`).
	// Under `LookupTypes` (field), bare `sub` skips package `acme.sub` and resolves to root `sub`.
	// Under `LookupAll` (`rpc`), bare `sub` stops at package `acme.sub`, so `Completions` emits `.sub`.
	rootSubFacade := []byte("edition = \"2024\";\noption features.enforce_naming_style = STYLE_LEGACY;\nimport public \"pub.proto\";\nexport message sub {}\n")
	rootSubDescSet := compileSet(map[string][]byte{
		"pub.proto":         pubSubValid,
		"root_facade.proto": rootSubFacade,
	}, false, "root_facade.proto")
	for _, tr := range []depTier{tierEditable, tierReadOnly, tierDescriptorSet} {
		mainSubProbe := "edition = \"2024\";\npackage acme;\nexport message Use {\n  su\n}\nservice S {\n  rpc Call(su\n  rpc Bad(sub) returns (.sub);\n}\n"
		wsSub, subFiles, subDesc := buildTierWS(
			tr,
			map[string][]byte{"main.proto": []byte(mainSubProbe)},
			[]string{"main.proto"},
			map[string][]byte{"pub.proto": pubSubValid, "root_facade.proto": rootSubFacade},
			nil,
			rootSubDescSet,
		)
		snapSub := wsSub.Snapshot()
		fldSubItems, err := snapSub.Completions("main.proto", strings.Index(mainSubProbe, "  su\n")+len("  su"))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(fldSubItems, func(it CompletionItem) bool { return it.ImportPath == "root_facade.proto" && it.Label == "sub" }) {
			t.Fatalf("%s LookupTypes field completion should skip pubClosure package acme.sub and allow bare sub: %+v", tierName(tr), collectTypeItems(fldSubItems))
		}
		rpcSubItems, err := snapSub.Completions("main.proto", strings.Index(mainSubProbe, "rpc Call(su")+len("rpc Call(su"))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(rpcSubItems, func(it CompletionItem) bool { return it.ImportPath == "root_facade.proto" && it.Label == ".sub" }) ||
			slices.ContainsFunc(rpcSubItems, func(it CompletionItem) bool { return it.ImportPath == "root_facade.proto" && it.Label == "sub" }) {
			t.Fatalf("%s LookupAll RPC completion should qualify root sub as .sub due to pubClosure package acme.sub: %+v", tierName(tr), collectTypeItems(rpcSubItems))
		}
		badSubSug, err := snapSub.SuggestedImports("main.proto", strings.Index(mainSubProbe, "Bad(sub)")+len("Bad(s"))
		if err != nil || len(badSubSug) != 0 {
			t.Fatalf("%s SuggestedImports(rpc Bad(sub)) = (%v, %v), want empty", tierName(tr), badSubSug, err)
		}
		okSubSug, err := snapSub.SuggestedImports("main.proto", strings.Index(mainSubProbe, "returns (.sub)")+len("returns (.s"))
		if err != nil || !slices.Equal(okSubSug, []string{"root_facade.proto"}) {
			t.Fatalf("%s SuggestedImports(returns (.sub)) = (%v, %v), want [root_facade.proto]", tierName(tr), okSubSug, err)
		}
		compileFiles := make(map[string][]byte, len(subFiles))
		for k, v := range subFiles {
			compileFiles[k] = v
		}
		compileFiles["main.proto"] = []byte("edition = \"2024\";\npackage acme;\nimport \"root_facade.proto\";\nexport message Use {\n  sub f = 1;\n}\nservice S {\n  rpc Call(.sub) returns (.sub);\n}\n")
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            subDesc,
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s Compile(field sub + rpc .sub) failed: %v", tierName(tr), cErr)
		}
	}

	// 3. Same-package `import public` aggregate self-shadowing across all 5 tiers:
	// `pub.proto` (`package acme` with `export message acme {}`), `facade.proto` (`package acme`
	// publicly importing `pub.proto` and declaring `export message Target {}`), and `main.proto`
	// (`package acme`) completing `acme.T` -> `.acme.Target` and rejecting unrooted `acme.Target`.
	pubSelfValid := []byte("edition = \"2024\";\npackage acme;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message acme {}\n")
	pubSelfCST := []byte("edition = \"2024\";\npackage acme;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message acme\n")
	facadeSelfValid := []byte("edition = \"2024\";\npackage acme;\nimport public \"pub_self.proto\";\nexport message Target {}\n")
	facadeSelfCST := []byte("edition = \"2024\";\npackage acme;\nimport public \"pub_self.proto\";\nexport message Target\n")
	facadeSelfDescSet := compileSet(map[string][]byte{
		"pub_self.proto":    pubSelfValid,
		"facade_self.proto": facadeSelfValid,
	}, false, "facade_self.proto")

	for _, tr := range []depTier{tierEditable, tierEditableCSTOnly, tierReadOnly, tierReadOnlyCSTOnly, tierDescriptorSet} {
		mainSelf := "edition = \"2024\";\npackage acme;\nexport message Use {\n  acme.T\n}\n"
		wsSelf, resFiles, activeDesc := buildTierWS(
			tr,
			map[string][]byte{"main.proto": []byte(mainSelf)},
			[]string{"main.proto"},
			map[string][]byte{"pub_self.proto": pubSelfValid, "facade_self.proto": facadeSelfValid},
			map[string][]byte{"pub_self.proto": pubSelfCST, "facade_self.proto": facadeSelfCST},
			facadeSelfDescSet,
		)
		snapSelf := wsSelf.Snapshot()
		selfItems, err := snapSelf.Completions("main.proto", strings.Index(mainSelf, "acme.T")+len("acme.T"))
		if err != nil {
			t.Fatalf("%s Completions(acme.T): %v", tierName(tr), err)
		}
		var rootedItem *CompletionItem
		for i := range selfItems {
			it := &selfItems[i]
			if it.Kind == CompletionMessageType || it.Kind == CompletionEnumType {
				if it.Label == "acme.Target" {
					t.Fatalf("%s Completions(acme.T) emitted self-shadowed acme.Target: %+v", tierName(tr), *it)
				}
				if it.ImportPath == "facade_self.proto" && it.Label == ".acme.Target" {
					rootedItem = it
				}
			}
		}
		if rootedItem == nil {
			t.Fatalf("%s Completions(acme.T) missing .acme.Target in %+v", tierName(tr), collectTypeItems(selfItems))
		}

		if !isCSTOnlyTier(tr) {
			impEdit, already, okImp, pErr := snapSelf.PlanImportEdit("main.proto", rootedItem.ImportPath)
			if pErr != nil || !okImp || already {
				t.Fatalf("%s PlanImportEdit(facade_self.proto): (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
			}
			splicedSelf, aErr := ApplyEdits([]byte(mainSelf), []TextEdit{
				{Span: rootedItem.ReplaceSpan, NewText: rootedItem.InsertText + " f = 1;"},
				impEdit,
			})
			if aErr != nil {
				t.Fatal(aErr)
			}
			compileFiles := make(map[string][]byte, len(resFiles))
			for k, v := range resFiles {
				compileFiles[k] = v
			}
			compileFiles["main.proto"] = splicedSelf
			if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            activeDesc,
				IncludeStandardImports: true,
			}); cErr != nil {
				t.Fatalf("%s spliced .acme.Target failed Compile: %v\n%s", tierName(tr), cErr, string(splicedSelf))
			}

			compileFiles["main.proto"] = []byte("edition = \"2024\";\npackage acme;\nimport \"facade_self.proto\";\nexport message Use {\n  acme.Target f = 1;\n}\n")
			_, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            activeDesc,
				IncludeStandardImports: true,
			})
			requireWorkspaceCompileErrorDiag(t, tierName(tr)+" pub_self.proto aggregate self-shadowing", cErr, compile.CodeSymbolShadowed)
		}

		for _, tc := range []struct {
			ref  string
			want []string
		}{
			{"acme.Target", nil},
			{".acme.Target", []string{"facade_self.proto"}},
			{"Target", []string{"facade_self.proto"}},
		} {
			mainSug := "edition = \"2024\";\npackage acme;\nexport message Use {\n  " + tc.ref + " f = 1;\n}\n"
			wsSug, _, _ := buildTierWS(
				tr,
				map[string][]byte{"main.proto": []byte(mainSug)},
				[]string{"main.proto"},
				map[string][]byte{"pub_self.proto": pubSelfValid, "facade_self.proto": facadeSelfValid},
				map[string][]byte{"pub_self.proto": pubSelfCST, "facade_self.proto": facadeSelfCST},
				facadeSelfDescSet,
			)
			gotImps, sErr := wsSug.Snapshot().SuggestedImports("main.proto", strings.Index(mainSug, "Target")+2)
			if sErr != nil {
				t.Fatalf("%s SuggestedImports(%s): %v", tierName(tr), tc.ref, sErr)
			}
			if !slices.Equal(gotImps, tc.want) {
				t.Fatalf("%s SuggestedImports(%s) = %v, want %v", tierName(tr), tc.ref, gotImps, tc.want)
			}
		}
	}

	// Concrete declaration before `isDefPackageAncestor(fn, pf.pkg)` in `classifyCandidateScopeSymbol`:
	// `pub_concrete.proto` (`package acme` with `export message sub {}`) wins as `ScopeSymbolType`
	// over `pub_pkg.proto` (`package acme.sub`).
	wsConcreteBeforePkg, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"pub_concrete.proto": []byte("edition = \"2024\";\npackage acme;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message sub {}\n"),
			"pub_pkg.proto":      []byte("edition = \"2024\";\npackage acme.sub;\nexport message Leaf {}\n"),
			"facade_mix.proto":   []byte("edition = \"2024\";\npackage other;\nimport public \"pub_concrete.proto\";\nimport public \"pub_pkg.proto\";\nexport message Target {}\n"),
			"main.proto":         []byte("edition = \"2024\";\npackage app;\n"),
		}),
		Files:                  []string{"main.proto"},
		ReadOnlyFiles:          []string{"pub_concrete.proto", "pub_pkg.proto", "facade_mix.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapConcrete := wsConcreteBeforePkg.Snapshot()
	mixClosure := snapConcrete.publicImportClosure("facade_mix.proto", "other")
	if got := snapConcrete.classifyCandidateScopeSymbol("acme.sub", "other", "other.Target", compile.SymbolMessage, nil, "main.proto", map[string]bool{"main.proto": true}, nil, false, mixClosure); got != descriptor.ScopeSymbolType {
		t.Fatalf("classifyCandidateScopeSymbol(concrete message vs later package) = %v, want ScopeSymbolType", got)
	}

	// 4. Topological collisions with `pubClosure \ {defFile}` (and intra-file ReadOnlyFiles collisions)
	// across `Options.Files`, `Options.ReadOnlyFiles` (including CST-only drafts), and `Options.Descriptors`.
	collisionCases := []struct {
		name            string
		pubValid        string
		pubCST          string
		facadeValid     string
		facadeCST       string
		mainComp        string
		compMarker      string
		forbidSubstr    string
		wantClean       string
		badSugMain      string
		badSugMarker    string
		wantCompileFail string
	}{
		{
			name:            "direct_sym_declaration_collision",
			pubValid:        "edition = \"2024\";\npackage acme;\nexport enum E {\n  CollideSym = 0;\n}\n",
			pubCST:          "edition = \"2024\";\npackage acme;\nexport enum E {\n  CollideSym = 0\n",
			facadeValid:     "edition = \"2024\";\npackage acme;\nimport public \"pub_col.proto\";\nexport message CollideSym {}\nexport message CleanFacadeSym {}\n",
			facadeCST:       "edition = \"2024\";\npackage acme;\nimport public \"pub_col.proto\";\nexport message CollideSym\nexport message CleanFacadeSym\n",
			mainComp:        "edition = \"2024\";\npackage acme;\nexport message Use {\n  CollideS\n  CleanFacadeS\n}\n",
			compMarker:      "  CollideS",
			forbidSubstr:    "CollideSym",
			wantClean:       "CleanFacadeSym",
			badSugMain:      "edition = \"2024\";\npackage acme;\nexport message Use {\n  CollideSym f = 1;\n}\n",
			badSugMarker:    "CollideSym",
			wantCompileFail: "edition = \"2024\";\npackage acme;\nimport \"facade_col.proto\";\nexport message Use {\n  CollideSym f = 1;\n}\n",
		},
		{
			name:            "direct_sym_package_collision",
			pubValid:        "edition = \"2024\";\npackage acme.PkgSym;\nexport message Leaf {}\n",
			pubCST:          "edition = \"2024\";\npackage acme.PkgSym;\nexport message Leaf\n",
			facadeValid:     "edition = \"2024\";\npackage acme;\nimport public \"pub_col.proto\";\nexport message PkgSym {}\nexport message CleanFacadeSym {}\n",
			facadeCST:       "edition = \"2024\";\npackage acme;\nimport public \"pub_col.proto\";\nexport message PkgSym\nexport message CleanFacadeSym\n",
			mainComp:        "edition = \"2024\";\npackage acme;\nexport message Use {\n  PkgS\n  CleanFacadeS\n}\n",
			compMarker:      "  PkgS",
			forbidSubstr:    "PkgSym",
			wantClean:       "CleanFacadeSym",
			badSugMain:      "edition = \"2024\";\npackage acme;\nexport message Use {\n  PkgSym f = 1;\n}\n",
			badSugMarker:    "PkgSym",
			wantCompileFail: "edition = \"2024\";\npackage acme;\nimport \"facade_col.proto\";\nexport message Use {\n  PkgSym f = 1;\n}\n",
		},
		{
			name:            "def_pkg_ancestor_non_package_collision",
			pubValid:        "edition = \"2024\";\npackage acme;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message sub {}\n",
			pubCST:          "edition = \"2024\";\npackage acme;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message sub\n",
			facadeValid:     "edition = \"2024\";\npackage acme.sub;\nimport public \"pub_col.proto\";\nexport message AncCollide {}\n",
			facadeCST:       "edition = \"2024\";\npackage acme.sub;\nimport public \"pub_col.proto\";\nexport message AncCollide\n",
			mainComp:        "edition = \"2024\";\npackage app;\nexport message Use {\n  AncCol\n}\n",
			compMarker:      "  AncCol",
			forbidSubstr:    "AncCollide",
			badSugMain:      "edition = \"2024\";\npackage app;\nexport message Use {\n  acme.sub.AncCollide f = 1;\n}\n",
			badSugMarker:    "AncCollide",
			wantCompileFail: "edition = \"2024\";\npackage app;\nimport \"facade_col.proto\";\nexport message Use {\n  acme.sub.AncCollide f = 1;\n}\n",
		},
		{
			name:            "enclosing_msg_ancestor_decl_collision",
			pubValid:        "edition = \"2024\";\npackage acme;\nexport message OuterBox {}\n",
			pubCST:          "edition = \"2024\";\npackage acme;\nexport message OuterBox\n",
			facadeValid:     "edition = \"2024\";\npackage acme;\nimport public \"pub_col.proto\";\nexport message OuterBox {\n  export message NestedCollide {}\n}\nexport message CleanFacadeSym {}\n",
			facadeCST:       "edition = \"2024\";\npackage acme;\nimport public \"pub_col.proto\";\nexport message OuterBox {\n  export message NestedCollide\n}\nexport message CleanFacadeSym\n",
			mainComp:        "edition = \"2024\";\npackage acme;\nexport message Use {\n  NestedCol\n  CleanFacadeS\n}\n",
			compMarker:      "  NestedCol",
			forbidSubstr:    "NestedCollide",
			wantClean:       "CleanFacadeSym",
			badSugMain:      "edition = \"2024\";\npackage acme;\nexport message Use {\n  OuterBox.NestedCollide f = 1;\n}\n",
			badSugMarker:    "NestedCollide",
			wantCompileFail: "edition = \"2024\";\npackage acme;\nimport \"facade_col.proto\";\nexport message Use {\n  OuterBox.NestedCollide f = 1;\n}\n",
		},
		{
			name:            "enclosing_msg_ancestor_package_collision",
			pubValid:        "edition = \"2024\";\npackage acme.OuterPkg;\nexport message Leaf {}\n",
			pubCST:          "edition = \"2024\";\npackage acme.OuterPkg;\nexport message Leaf\n",
			facadeValid:     "edition = \"2024\";\npackage acme;\nimport public \"pub_col.proto\";\nexport message OuterPkg {\n  export message NestedCollide {}\n}\nexport message CleanFacadeSym {}\n",
			facadeCST:       "edition = \"2024\";\npackage acme;\nimport public \"pub_col.proto\";\nexport message OuterPkg {\n  export message NestedCollide\n}\nexport message CleanFacadeSym\n",
			mainComp:        "edition = \"2024\";\npackage acme;\nexport message Use {\n  NestedCol\n  CleanFacadeS\n}\n",
			compMarker:      "  NestedCol",
			forbidSubstr:    "NestedCollide",
			wantClean:       "CleanFacadeSym",
			badSugMain:      "edition = \"2024\";\npackage acme;\nexport message Use {\n  OuterPkg.NestedCollide f = 1;\n}\n",
			badSugMarker:    "NestedCollide",
			wantCompileFail: "edition = \"2024\";\npackage acme;\nimport \"facade_col.proto\";\nexport message Use {\n  OuterPkg.NestedCollide f = 1;\n}\n",
		},
	}

	for _, tc := range collisionCases {
		colDescSet := compileSet(map[string][]byte{
			"pub_col.proto":    []byte(tc.pubValid),
			"facade_col.proto": []byte(tc.facadeValid),
		}, true, "facade_col.proto")

		for _, tr := range []depTier{tierEditable, tierEditableCSTOnly, tierReadOnly, tierReadOnlyCSTOnly, tierDescriptorSet} {
			wsCol, colFiles, colDesc := buildTierWS(
				tr,
				map[string][]byte{"main.proto": []byte(tc.mainComp)},
				[]string{"main.proto"},
				map[string][]byte{"pub_col.proto": []byte(tc.pubValid), "facade_col.proto": []byte(tc.facadeValid)},
				map[string][]byte{"pub_col.proto": []byte(tc.pubCST), "facade_col.proto": []byte(tc.facadeCST)},
				colDescSet,
			)
			snapCol := wsCol.Snapshot()
			colItems, err := snapCol.Completions("main.proto", strings.Index(tc.mainComp, tc.compMarker)+len(tc.compMarker))
			if err != nil {
				t.Fatalf("%s/%s Completions: %v", tc.name, tierName(tr), err)
			}
			for _, it := range collectTypeItems(colItems) {
				if it.ImportPath == "facade_col.proto" && strings.Contains(it.Label, tc.forbidSubstr) {
					t.Fatalf("%s/%s Completions leaked colliding %q: %+v", tc.name, tierName(tr), tc.forbidSubstr, it)
				}
			}
			if tc.wantClean != "" {
				cleanOff := strings.Index(tc.mainComp, "  CleanFacadeS") + len("  CleanFacadeS")
				cleanItems, cErr := snapCol.Completions("main.proto", cleanOff)
				if cErr != nil {
					t.Fatal(cErr)
				}
				if !slices.ContainsFunc(cleanItems, func(it CompletionItem) bool {
					return it.ImportPath == "facade_col.proto" && it.Label == tc.wantClean
				}) {
					t.Fatalf("%s/%s missing non-colliding sibling %s in %+v", tc.name, tierName(tr), tc.wantClean, collectTypeItems(cleanItems))
				}
			}

			wsBadSug, _, _ := buildTierWS(
				tr,
				map[string][]byte{"main.proto": []byte(tc.badSugMain)},
				[]string{"main.proto"},
				map[string][]byte{"pub_col.proto": []byte(tc.pubValid), "facade_col.proto": []byte(tc.facadeValid)},
				map[string][]byte{"pub_col.proto": []byte(tc.pubCST), "facade_col.proto": []byte(tc.facadeCST)},
				colDescSet,
			)
			badImps, err := wsBadSug.Snapshot().SuggestedImports("main.proto", strings.Index(tc.badSugMain, tc.badSugMarker)+2)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(badImps, "facade_col.proto") {
				t.Fatalf("%s/%s SuggestedImports(%s) leaked facade_col.proto: %v", tc.name, tierName(tr), tc.badSugMarker, badImps)
			}

			if !isCSTOnlyTier(tr) && tr != tierDescriptorSet {
				compileFiles := make(map[string][]byte, len(colFiles))
				for k, v := range colFiles {
					compileFiles[k] = v
				}
				compileFiles["main.proto"] = []byte(tc.wantCompileFail)
				_, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
					Resolver:               source.MustNewMap(compileFiles),
					Descriptors:            colDesc,
					IncludeStandardImports: true,
				})
				requireWorkspaceCompileErrorDiag(t, tc.name+"/"+tierName(tr), cErr, compile.CodeSymbolDuplicate)
			}
		}
	}

	// Intra-file ReadOnlyFiles cross-kind duplicate at `symFull` and at enclosing ancestor `anc`.
	roIntraProto := []byte(`edition = "2024";
package acme;
export enum E {
  IntraSym = 0;
  IntraOuter = 1;
}
export message IntraSym {}
export message IntraOuter {
  export message NestedInDup {}
}
export message CleanRoIntra {}
`)
	mainRoIntra := "edition = \"2024\";\npackage acme;\nexport message Use {\n  IntraS\n  NestedInD\n  CleanRoIn\n}\n"
	wsRoIntra, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"ro_intra.proto": roIntraProto,
			"main.proto":     []byte(mainRoIntra),
		}),
		Files:                  []string{"main.proto"},
		ReadOnlyFiles:          []string{"ro_intra.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapRoIntra := wsRoIntra.Snapshot()
	for _, marker := range []string{"  IntraS", "  NestedInD"} {
		items, cErr := snapRoIntra.Completions("main.proto", strings.Index(mainRoIntra, marker)+len(marker))
		if cErr != nil {
			t.Fatal(cErr)
		}
		if len(collectTypeItems(items)) != 0 {
			t.Fatalf("ReadOnlyFiles intra-file collision %q leaked %+v", marker, collectTypeItems(items))
		}
	}
	cleanRoItems, err := snapRoIntra.Completions("main.proto", strings.Index(mainRoIntra, "  CleanRoIn")+len("  CleanRoIn"))
	if err != nil || !slices.ContainsFunc(cleanRoItems, func(it CompletionItem) bool { return it.Label == "CleanRoIntra" }) {
		t.Fatalf("ReadOnlyFiles intra-file clean control = (%+v, %v), want CleanRoIntra", collectTypeItems(cleanRoItems), err)
	}

	// Editable `Options.Files` cycle where `a_pub.proto` imports `b_facade.proto` and `b_facade.proto`
	// publicly imports `a_pub.proto`, so `b_facade.proto` lowers before `a_pub.proto` in `s.files`
	// (`t.byFull` holds `b_facade.proto` while `t.allByFull` holds `a_pub.proto`): `preRtDeps`
	// containing `a_pub.proto` must reject `b_facade.proto`'s colliding `CycDup`.
	cycDupMain := "edition = \"2024\";\npackage acme;\nexport message Use {\n  CycD\n}\n"
	wsCycDup, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a_pub.proto":    []byte("edition = \"2024\";\npackage acme;\nimport \"b_facade.proto\";\nexport message CycDup {}\n"),
			"b_facade.proto": []byte("edition = \"2024\";\npackage acme;\nimport public \"a_pub.proto\";\nexport message CycDup {}\n"),
			"main.proto":     []byte(cycDupMain),
		}),
		Files:                  []string{"a_pub.proto", "b_facade.proto", "main.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	cycDupItems, err := wsCycDup.Snapshot().Completions("main.proto", strings.Index(cycDupMain, "  CycD")+len("  CycD"))
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range collectTypeItems(cycDupItems) {
		if it.ImportPath == "b_facade.proto" && strings.Contains(it.Label, "CycDup") {
			t.Fatalf("preRtDeps failed to reject b_facade.proto CycDup collision against a_pub.proto: %+v", it)
		}
	}

	// 5. Proto2 lowercase group (`extend Box { optional group acme = 100 {} }`) and synthetic
	// `MapEntry` (`message b` with `map<string, int32> foo = 1`) parity across `Options.Files`,
	// `Options.ReadOnlyFiles` (including CST-only drafts), and `Options.Descriptors`.
	p2BoxProto := []byte("syntax = \"proto2\";\npackage acme;\nmessage Box {\n  extensions 100 to 200;\n}\n")
	p2PubGroupValid := []byte("syntax = \"proto2\";\npackage acme;\nimport \"box.proto\";\nextend Box {\n  optional group acme = 100 {}\n  optional group CapGroup = 101 {}\n}\n")
	p2PubGroupCST := []byte("syntax = \"proto2\";\npackage acme;\nimport \"box.proto\";\nextend Box {\n  optional group acme = 100 {\n  }\n  optional group CapGroup = 101 {\n  }\n")
	p2FacadeGroupValid := []byte("syntax = \"proto2\";\npackage acme;\nimport public \"pub_group.proto\";\nmessage Target {}\n")
	p2FacadeGroupCST := []byte("syntax = \"proto2\";\npackage acme;\nimport public \"pub_group.proto\";\nmessage Target\n")
	p2GroupDescSet := compileSet(map[string][]byte{
		"box.proto":          p2BoxProto,
		"pub_group.proto":    p2PubGroupValid,
		"facade_group.proto": p2FacadeGroupValid,
	}, true, "facade_group.proto")

	for _, tr := range []depTier{tierEditable, tierEditableCSTOnly, tierReadOnly, tierReadOnlyCSTOnly, tierDescriptorSet} {
		mainP2 := "syntax = \"proto2\";\npackage acme;\nmessage Use {\n  optional acme.T\n}\n"
		wsP2, _, _ := buildTierWS(
			tr,
			map[string][]byte{"box.proto": p2BoxProto, "main.proto": []byte(mainP2)},
			[]string{"box.proto", "main.proto"},
			map[string][]byte{"pub_group.proto": p2PubGroupValid, "facade_group.proto": p2FacadeGroupValid},
			map[string][]byte{"pub_group.proto": p2PubGroupCST, "facade_group.proto": p2FacadeGroupCST},
			p2GroupDescSet,
		)
		snapP2 := wsP2.Snapshot()
		if tr == tierReadOnly || tr == tierReadOnlyCSTOnly || tr == tierDescriptorSet {
			grpClosure := snapP2.publicImportClosure("facade_group.proto", "acme")
			rt := map[string]bool{"main.proto": true}
			if got := snapP2.classifyCandidateScopeSymbol("acme.acme", "acme", "acme.Target", compile.SymbolMessage, nil, "main.proto", rt, nil, false, grpClosure); got != descriptor.ScopeSymbolType {
				t.Fatalf("%s classifyCandidateScopeSymbol(lowercase group acme.acme) = %v, want ScopeSymbolType", tierName(tr), got)
			}
			if got := snapP2.classifyCandidateScopeSymbol("acme.CapGroup", "acme", "acme.Target", compile.SymbolMessage, nil, "main.proto", rt, nil, false, grpClosure); got != descriptor.ScopeSymbolType {
				t.Fatalf("%s classifyCandidateScopeSymbol(capital group acme.CapGroup) = %v, want ScopeSymbolType", tierName(tr), got)
			}
			if tr != tierDescriptorSet {
				if got := snapP2.classifyCandidateScopeSymbol("acme.capgroup", "acme", "acme.Target", compile.SymbolMessage, nil, "main.proto", rt, nil, false, grpClosure); got != descriptor.ScopeSymbolValue {
					t.Fatalf("%s classifyCandidateScopeSymbol(capital group field acme.capgroup) = %v, want ScopeSymbolValue", tierName(tr), got)
				}
			}
		}

		p2Items, err := snapP2.Completions("main.proto", strings.Index(mainP2, "acme.T")+len("acme.T"))
		if err != nil {
			t.Fatalf("%s lowercase group Completions(acme.T): %v", tierName(tr), err)
		}
		var grpLabels []string
		for _, it := range collectTypeItems(p2Items) {
			if it.ImportPath == "facade_group.proto" {
				grpLabels = append(grpLabels, it.Label)
			}
		}
		if !slices.Equal(grpLabels, []string{".acme.Target"}) {
			t.Fatalf("%s lowercase group Completions(acme.T) = %v, want [.acme.Target]", tierName(tr), grpLabels)
		}

		for _, tc := range []struct {
			ref  string
			want []string
		}{
			{"acme.Target", nil},
			{".acme.Target", []string{"facade_group.proto"}},
			{"Target", []string{"facade_group.proto"}},
		} {
			sugSrc := "syntax = \"proto2\";\npackage acme;\nmessage Use {\n  optional " + tc.ref + " f = 1;\n}\n"
			wsSug, _, _ := buildTierWS(
				tr,
				map[string][]byte{"box.proto": p2BoxProto, "main.proto": []byte(sugSrc)},
				[]string{"box.proto", "main.proto"},
				map[string][]byte{"pub_group.proto": p2PubGroupValid, "facade_group.proto": p2FacadeGroupValid},
				map[string][]byte{"pub_group.proto": p2PubGroupCST, "facade_group.proto": p2FacadeGroupCST},
				p2GroupDescSet,
			)
			gotImps, sErr := wsSug.Snapshot().SuggestedImports("main.proto", strings.Index(sugSrc, "Target")+2)
			if sErr != nil {
				t.Fatal(sErr)
			}
			if !slices.Equal(gotImps, tc.want) {
				t.Fatalf("%s lowercase group SuggestedImports(%s) = %v, want %v", tierName(tr), tc.ref, gotImps, tc.want)
			}
		}
	}

	// Synthetic `MapEntry` (`message b` with `map<string, int32> foo = 1`) parity across
	// `Options.Files`, `Options.ReadOnlyFiles` (including CST-only drafts), and `Options.Descriptors`,
	// including MessageSet `SuggestedImports` + `PlanImportEdit` + `compile.Compile`.
	pubMapValid := []byte(`syntax = "proto2";
package a;
import "google/protobuf/descriptor.proto";
message b {
  map<string, int32> foo = 1;
  map<string, int32> foo_bar = 2;
  optional string plain = 3;
  optional group grp = 4 {
    map<string, int32> tag_map = 1;
  }
  message WireSet {
    option message_set_wire_format = true;
    extensions 4 to max;
  }
}
extend google.protobuf.MessageOptions {
  optional b.WireSet mset_opt = 50031;
}
`)
	pubMapCST := []byte(`syntax = "proto2";
package a;
message b {
  map<string, int32> foo = 1;
  map<string, int32> foo_bar = 2;
  optional string plain = 3;
  optional group grp = 4 {
    map<string, int32> tag_map = 1
`)
	facadeMapValid := []byte(`syntax = "proto2";
package a;
import public "pub_map.proto";
message FooEntry {
  extend b.WireSet {
    optional FooEntry ext = 100;
  }
}
`)
	pubMapCleanValid := []byte(`syntax = "proto2";
package a;
import "google/protobuf/descriptor.proto";
message b {
  map<string, int32> foo = 1;
  map<string, int32> foo_bar = 2;
  optional string plain = 3;
  optional group Grp = 4 {
    map<string, int32> tag_map = 1;
  }
  message WireSet {
    option message_set_wire_format = true;
    extensions 4 to max;
  }
}
extend google.protobuf.MessageOptions {
  optional b.WireSet mset_opt = 50031;
}
`)
	facadeMapDescSet := compileSet(map[string][]byte{
		"pub_map.proto":    pubMapCleanValid,
		"facade_map.proto": facadeMapValid,
	}, false, "facade_map.proto")

	// Verify CST-only draft (`pubMapCST`, including lowercase group `grp` containing `tag_map`),
	// `ReadOnlyFiles`, and `Descriptors` classify synthetic MapEntry symbols as `ScopeSymbolType`
	// while classifying non-map `PlainEntry` and unknown `MissingEntry` as `ScopeSymbolNone`.
	for _, tr := range []depTier{tierReadOnly, tierReadOnlyCSTOnly, tierDescriptorSet} {
		depValid := map[string][]byte{"pub_map.proto": pubMapCleanValid, "facade_map.proto": facadeMapValid}
		if tr == tierReadOnly {
			depValid = map[string][]byte{"pub_map.proto": pubMapValid, "facade_map.proto": facadeMapValid}
		}
		wsMapCls, _, _ := buildTierWS(
			tr,
			map[string][]byte{"main.proto": []byte("syntax = \"proto2\";\npackage app;\n")},
			[]string{"main.proto"},
			depValid,
			map[string][]byte{"pub_map.proto": pubMapCST, "facade_map.proto": []byte("syntax = \"proto2\";\npackage a;\nimport public \"pub_map.proto\";\nmessage Target\n")},
			facadeMapDescSet,
		)
		snapMapCls := wsMapCls.Snapshot()
		mapClosure := snapMapCls.publicImportClosure("facade_map.proto", "a")
		rt := map[string]bool{"main.proto": true}
		for _, wantType := range []protoreflect.FullName{"a.b.FooEntry", "a.b.FooBarEntry"} {
			if got := snapMapCls.classifyCandidateScopeSymbol(wantType, "a", "a.Target", compile.SymbolMessage, nil, "main.proto", rt, nil, false, mapClosure); got != descriptor.ScopeSymbolType {
				t.Fatalf("%s classifyCandidateScopeSymbol(%s) = %v, want ScopeSymbolType", tierName(tr), wantType, got)
			}
		}
		grpMapEntry := protoreflect.FullName("a.b.grp.TagMapEntry")
		if tr == tierDescriptorSet {
			grpMapEntry = "a.b.Grp.TagMapEntry"
		}
		if got := snapMapCls.classifyCandidateScopeSymbol(grpMapEntry, "a", "a.Target", compile.SymbolMessage, nil, "main.proto", rt, nil, false, mapClosure); got != descriptor.ScopeSymbolType {
			t.Fatalf("%s classifyCandidateScopeSymbol(%s) = %v, want ScopeSymbolType", tierName(tr), grpMapEntry, got)
		}
		for _, wantNone := range []protoreflect.FullName{"a.b.PlainEntry", "a.b.MissingEntry", "FooEntry"} {
			if got := snapMapCls.classifyCandidateScopeSymbol(wantNone, "a", "a.Target", compile.SymbolMessage, nil, "main.proto", rt, nil, false, mapClosure); got != descriptor.ScopeSymbolNone {
				t.Fatalf("%s classifyCandidateScopeSymbol(%s) = %v, want ScopeSymbolNone", tierName(tr), wantNone, got)
			}
		}
	}

	// End-to-end MessageSet `[FooEntry]` vs `[a.FooEntry]` across `Options.Files`,
	// `Options.ReadOnlyFiles`, and `Options.Descriptors` with `PlanImportEdit` + `compile.Compile`.
	for _, tr := range []depTier{tierEditable, tierReadOnly, tierDescriptorSet} {
		mainBadMapMset := "syntax = \"proto2\";\npackage app;\nmessage Use {\n  option (a.mset_opt) = { [FooEntry]: {} };\n}\n"
		wsBadMap, _, _ := buildTierWS(
			tr,
			map[string][]byte{"main.proto": []byte(mainBadMapMset)},
			[]string{"main.proto"},
			map[string][]byte{"pub_map.proto": pubMapCleanValid, "facade_map.proto": facadeMapValid},
			nil,
			facadeMapDescSet,
		)
		badMapImps, err := wsBadMap.Snapshot().SuggestedImports("main.proto", strings.Index(mainBadMapMset, "FooEntry")+2)
		if err != nil {
			t.Fatal(err)
		}
		if len(badMapImps) != 0 {
			t.Fatalf("%s SuggestedImports(MapEntry-shadowed [FooEntry]) = %v, want empty", tierName(tr), badMapImps)
		}

		mainOKMapMset := "syntax = \"proto2\";\npackage app;\nmessage Use {\n  option (a.mset_opt) = { [a.FooEntry]: {} };\n}\n"
		wsOKMap, mapFiles, mapDesc := buildTierWS(
			tr,
			map[string][]byte{"main.proto": []byte(mainOKMapMset)},
			[]string{"main.proto"},
			map[string][]byte{"pub_map.proto": pubMapCleanValid, "facade_map.proto": facadeMapValid},
			nil,
			facadeMapDescSet,
		)
		snapOKMap := wsOKMap.Snapshot()
		okMapImps, err := snapOKMap.SuggestedImports("main.proto", strings.Index(mainOKMapMset, "FooEntry")+2)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(okMapImps, []string{"facade_map.proto"}) {
			t.Fatalf("%s SuggestedImports([a.FooEntry]) = %v, want [facade_map.proto]", tierName(tr), okMapImps)
		}
		impEdit, already, okImp, pErr := snapOKMap.PlanImportEdit("main.proto", "facade_map.proto")
		if pErr != nil || !okImp || already {
			t.Fatalf("%s PlanImportEdit(facade_map.proto): (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
		}
		splicedMap, aErr := ApplyEdits([]byte(mainOKMapMset), []TextEdit{impEdit})
		if aErr != nil {
			t.Fatal(aErr)
		}
		compileFiles := make(map[string][]byte, len(mapFiles))
		for k, v := range mapFiles {
			compileFiles[k] = v
		}
		compileFiles["main.proto"] = splicedMap
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            mapDesc,
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s spliced [a.FooEntry] failed Compile: %v\n%s", tierName(tr), cErr, string(splicedMap))
		}

		compileFiles["main.proto"] = []byte("syntax = \"proto2\";\npackage app;\nimport \"facade_map.proto\";\nmessage Use {\n  option (a.mset_opt) = { [FooEntry]: {} };\n}\n")
		_, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            mapDesc,
			IncludeStandardImports: true,
		})
		requireWorkspaceCompileErrorDiag(t, tierName(tr)+" synthetic a.b.FooEntry shadowing", cErr, compile.CodeAggregateInvalid)
	}
}

func TestOptionImportPreLoweringCollisionsAndTransitivePromotion(t *testing.T) {
	t.Parallel()

	type depTier int
	const (
		tierEditableBeforeOpt depTier = iota
		tierEditableAfterOpt
		tierEditableCSTOnly
		tierReadOnly
		tierReadOnlyCSTOnly
		tierDescriptorSet
	)
	tierName := func(tr depTier) string {
		switch tr {
		case tierEditableBeforeOpt:
			return "editable_before_opt"
		case tierEditableAfterOpt:
			return "editable_after_opt"
		case tierEditableCSTOnly:
			return "editable_cst_only"
		case tierReadOnly:
			return "readonly"
		case tierReadOnlyCSTOnly:
			return "readonly_cst_only"
		case tierDescriptorSet:
			return "descriptor_set"
		default:
			return "unknown"
		}
	}
	isCSTOnlyTier := func(tr depTier) bool {
		return tr == tierEditableCSTOnly || tr == tierReadOnlyCSTOnly
	}
	collectTypeItems := func(items []CompletionItem) []CompletionItem {
		var out []CompletionItem
		for _, it := range items {
			if it.Kind == CompletionMessageType || it.Kind == CompletionEnumType {
				out = append(out, it)
			}
		}
		return out
	}
	compileSet := func(files map[string][]byte, partial bool, entries ...string) *descriptor.Set {
		t.Helper()
		res, err := compile.Compile(entries, compile.Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    true,
			Partial:                partial,
		})
		if err != nil && !partial {
			t.Fatalf("compileSet(%v): %v", entries, err)
		}
		if res == nil || res.Set() == nil {
			t.Fatalf("compileSet(%v) returned nil set (err=%v)", entries, err)
		}
		return res.Set()
	}

	optProto := []byte(`edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
import "google/protobuf/descriptor.proto";
export message OptCollideMsg {}
export enum OptCollideEnum {
  OPT_COLLIDE_VAL = 0;
}
export message OptAncBox {}
extend google.protobuf.MessageOptions {
  int32 marker_opt = 50210;
}
`)
	// Inner-package `import option` message with a distinct full name (`acme.inner.OuterTarget` / `acme.inner.IsolatedOuterTarget`)
	// must NOT shadow `acme.OuterTarget` / `acme.IsolatedOuterTarget` during post-lowering `simRtDeps` lexical lookup.
	optInnerProto := []byte(`edition = "2024";
package acme.inner;
export message OuterTarget {}
export message IsolatedOuterTarget {}
`)

	depValidBody := `edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
export message OptCollideMsg {}
export enum OptCollideEnum {
  DEP_ZERO = 0;
}
export message OPT_COLLIDE_VAL {}
export message OptAncBox {
  export message NestedUnderOptAnc {}
}
export message CleanFromDep {}
export message OuterTarget {}
`
	depCSTBody := `edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
export message OptCollideMsg
export message OPT_COLLIDE_VAL
export message OptAncBox {
  export message NestedUnderOptAnc
}
export message CleanFromDep
export message OuterTarget
`

	for _, tr := range []depTier{tierEditableBeforeOpt, tierEditableAfterOpt, tierEditableCSTOnly, tierReadOnly, tierReadOnlyCSTOnly, tierDescriptorSet} {
		depPath := "a_dep.proto"
		if tr == tierEditableAfterOpt {
			depPath = "z_dep.proto"
		}
		depDesc := compileSet(map[string][]byte{depPath: []byte(depValidBody)}, false, depPath)

		buildWS := func(mainSrc string, extraEditable map[string][]byte) (*Workspace, map[string][]byte, *descriptor.Set) {
			t.Helper()
			resFiles := map[string][]byte{
				"m_opt.proto":       optProto,
				"m_opt_inner.proto": optInnerProto,
				"main.proto":        []byte(mainSrc),
			}
			editable := []string{"m_opt.proto", "m_opt_inner.proto", "main.proto"}
			for k, v := range extraEditable {
				resFiles[k] = v
				editable = append(editable, k)
			}
			var ro []string
			var activeDesc *descriptor.Set
			switch tr {
			case tierEditableBeforeOpt, tierEditableAfterOpt:
				resFiles[depPath] = []byte(depValidBody)
				editable = append(editable, depPath)
			case tierEditableCSTOnly:
				resFiles[depPath] = []byte(depCSTBody)
				editable = append(editable, depPath)
			case tierReadOnly:
				resFiles[depPath] = []byte(depValidBody)
				ro = []string{depPath}
			case tierReadOnlyCSTOnly:
				resFiles[depPath] = []byte(depCSTBody)
				ro = []string{depPath}
			case tierDescriptorSet:
				activeDesc = depDesc
			}
			slices.Sort(editable)
			ws, err := New(Options{
				Resolver:               source.MustNewMap(resFiles),
				Files:                  editable,
				ReadOnlyFiles:          ro,
				Descriptors:            activeDesc,
				IncludeStandardImports: true,
			})
			if err != nil {
				t.Fatalf("%s New: %v", tierName(tr), err)
			}
			return ws, resFiles, activeDesc
		}

		mainComp := `edition = "2024";
package acme.inner;
import option "m_opt.proto";
import option "m_opt_inner.proto";
export message Use {
  OptCollideM
  OptCollideE
  OPT_COLLIDE_V
  NestedUnderOptA
  CleanFromD
  OuterTarg
}
`
		ws, _, _ := buildWS(mainComp, nil)
		snap := ws.Snapshot()
		for _, tc := range []struct {
			marker string
			forbid string
		}{
			{"  OptCollideM", "OptCollideMsg"},
			{"  OptCollideE", "OptCollideEnum"},
			{"  OPT_COLLIDE_V", "OPT_COLLIDE_VAL"},
			{"  NestedUnderOptA", "NestedUnderOptAnc"},
		} {
			items, err := snap.Completions("main.proto", strings.Index(mainComp, tc.marker)+len(tc.marker))
			if err != nil {
				t.Fatalf("%s Completions(%s): %v", tierName(tr), tc.marker, err)
			}
			for _, it := range collectTypeItems(items) {
				if strings.Contains(it.Label, tc.forbid) {
					t.Fatalf("%s Completions(%s) leaked optDeps-colliding %q: %+v", tierName(tr), tc.marker, tc.forbid, it)
				}
			}
		}

		for _, wantMarker := range []struct {
			marker string
			want   string
		}{
			{"  CleanFromD", "CleanFromDep"},
			{"  OuterTarg", "OuterTarget"},
		} {
			items, err := snap.Completions("main.proto", strings.Index(mainComp, wantMarker.marker)+len(wantMarker.marker))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(items, func(it CompletionItem) bool {
				return it.Label == wantMarker.want && it.ImportPath == depPath
			}) {
				t.Fatalf("%s Completions(%s) missing bare %s from %s: %+v", tierName(tr), wantMarker.marker, wantMarker.want, depPath, collectTypeItems(items))
			}
		}

		for _, badRef := range []string{
			"acme.OptCollideMsg",
			"acme.OptCollideEnum",
			"acme.OPT_COLLIDE_VAL",
			"acme.OptAncBox.NestedUnderOptAnc",
		} {
			sugMain := "edition = \"2024\";\npackage acme;\nimport option \"m_opt.proto\";\nexport message Use {\n  " + badRef + " f = 1;\n}\n"
			wsSug, _, _ := buildWS(sugMain, nil)
			imps, err := wsSug.Snapshot().SuggestedImports("main.proto", strings.Index(sugMain, badRef)+len("acme.")+1)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(imps, depPath) {
				t.Fatalf("%s SuggestedImports(%s) leaked %s: %v", tierName(tr), badRef, depPath, imps)
			}
		}

		if !isCSTOnlyTier(tr) {
			// Clean sibling isolated in its own clean dependency compiles cleanly with both option imports,
			// including bare `IsolatedOuterTarget` when `m_opt_inner.proto` declares `acme.inner.IsolatedOuterTarget`.
			cleanDepSrc := []byte("edition = \"2024\";\npackage acme;\nexport message IsolatedOuterTarget {}\n")
			cleanMain := "edition = \"2024\";\npackage acme.inner;\nimport option \"m_opt.proto\";\nimport option \"m_opt_inner.proto\";\nexport message Use {\n  IsolatedOuterTarg\n}\n"
			wsClean, cleanFiles, _ := buildWS(cleanMain, map[string][]byte{"clean_dep.proto": cleanDepSrc})
			snapClean := wsClean.Snapshot()
			cleanOff := strings.Index(cleanMain, "  IsolatedOuterTarg") + len("  IsolatedOuterTarg")
			cleanItems, err := snapClean.Completions("main.proto", cleanOff)
			if err != nil {
				t.Fatal(err)
			}
			var chosen *CompletionItem
			for i := range cleanItems {
				if cleanItems[i].ImportPath == "clean_dep.proto" && cleanItems[i].Label == "IsolatedOuterTarget" {
					chosen = &cleanItems[i]
					break
				}
			}
			if chosen == nil {
				t.Fatalf("%s missing IsolatedOuterTarget from clean_dep.proto: %+v", tierName(tr), collectTypeItems(cleanItems))
			}
			impEdit, already, okImp, pErr := snapClean.PlanImportEdit("main.proto", "clean_dep.proto")
			if pErr != nil || !okImp || already {
				t.Fatalf("%s PlanImportEdit(clean_dep.proto): (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
			}
			spliced, aErr := ApplyEdits([]byte(cleanMain), []TextEdit{
				{Span: chosen.ReplaceSpan, NewText: chosen.InsertText + " f = 1;"},
				impEdit,
			})
			if aErr != nil {
				t.Fatal(aErr)
			}
			compileFiles := make(map[string][]byte, len(cleanFiles))
			for k, v := range cleanFiles {
				compileFiles[k] = v
			}
			compileFiles["main.proto"] = spliced
			if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				IncludeStandardImports: true,
			}); cErr != nil {
				t.Fatalf("%s spliced OuterTarget with m_opt_inner.proto failed Compile: %v\n%s", tierName(tr), cErr, string(spliced))
			}

			// Forced import of the colliding dependency must fail non-partial Compile.
			badForced := "edition = \"2024\";\npackage acme;\nimport option \"m_opt.proto\";\nimport \"" + depPath + "\";\nexport message Use {\n  CleanFromDep f = 1;\n}\n"
			forcedFiles := map[string][]byte{
				"m_opt.proto": optProto,
				"main.proto":  []byte(badForced),
			}
			if tr != tierDescriptorSet {
				forcedFiles[depPath] = []byte(depValidBody)
			}
			var forcedDesc *descriptor.Set
			if tr == tierDescriptorSet {
				forcedDesc = depDesc
			}
			_, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(forcedFiles),
				Descriptors:            forcedDesc,
				IncludeStandardImports: true,
			})
			requireWorkspaceCompileErrorDiag(t, tierName(tr)+" forced import of "+depPath, cErr, compile.CodeSymbolDuplicate)
		}
	}

	// Already-imported CST-only runtime file (`unimported == false` fallback to `willResolveInScope`
	// in `willResolveCandidate`) must also reject declarations colliding with `optDeps \ {defFile}`.
	rtDraftProto := []byte(`edition = "2024";
package acme;
export message OptCollideMsg
export message OptAncBox {
  export message DraftUnderOptAnc
}
export message CleanRtDraft
`)
	rtDraftMain := `edition = "2024";
package acme;
import "rt_draft.proto";
import option "m_opt.proto";
export message Use {
  OptCollideM
  DraftUnderOptA
  CleanRtDra
}
`
	wsRtDraft, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"m_opt.proto":    optProto,
			"rt_draft.proto": rtDraftProto,
			"main.proto":     []byte(rtDraftMain),
		}),
		Files:                  []string{"m_opt.proto", "main.proto", "rt_draft.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapRtDraft := wsRtDraft.Snapshot()
	for _, marker := range []string{"  OptCollideM", "  DraftUnderOptA"} {
		items, cErr := snapRtDraft.Completions("main.proto", strings.Index(rtDraftMain, marker)+len(marker))
		if cErr != nil {
			t.Fatal(cErr)
		}
		if len(collectTypeItems(items)) != 0 {
			t.Fatalf("already-imported CST-only %s leaked optDeps-colliding candidate: %+v", marker, collectTypeItems(items))
		}
	}
	cleanDraftItems, err := snapRtDraft.Completions("main.proto", strings.Index(rtDraftMain, "  CleanRtDra")+len("  CleanRtDra"))
	if err != nil || !slices.ContainsFunc(cleanDraftItems, func(it CompletionItem) bool {
		return it.Label == "CleanRtDraft" && it.ImportPath == ""
	}) {
		t.Fatalf("already-imported CST-only CleanRtDraft = (%+v, %v), want CleanRtDraft without auto-import", collectTypeItems(cleanDraftItems), err)
	}

	// End-to-end `>32`-level nested message in an already-imported runtime file (`unimported == false`,
	// `inSyms == false` fallback to `willResolveInScope` in `willResolveCandidate`) colliding with
	// `package acme; export message sub {}` in `m_opt_deep.proto` (`optDeps \ {defFile}`).
	var deepRtBuf strings.Builder
	var deepLeafFull strings.Builder
	deepRtBuf.WriteString("syntax = \"proto2\";\npackage acme.sub;\nmessage M0 {\n")
	deepLeafFull.WriteString("acme.sub.M0")
	for i := 1; i <= 4; i++ {
		fmt.Fprintf(&deepRtBuf, "optional group M%d = 1 {\n", i)
		fmt.Fprintf(&deepLeafFull, ".M%d", i)
	}
	for i := 5; i <= 33; i++ {
		fmt.Fprintf(&deepRtBuf, "message M%d {\n", i)
		fmt.Fprintf(&deepLeafFull, ".M%d", i)
	}
	deepRtBuf.WriteString("message DeepLeaf34 {}\n")
	for range 34 {
		deepRtBuf.WriteString("}\n")
	}
	deepLeafFull.WriteString(".DeepLeaf34")
	for _, collideSub := range []bool{true, false} {
		optMsgName := "other_sub"
		if collideSub {
			optMsgName = "sub"
		}
		optDeepProto := []byte("edition = \"2024\";\npackage acme;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message " + optMsgName + " {}\n")
		deepOptMain := "edition = \"2024\";\npackage app;\nimport \"rt_deep.proto\";\nimport option \"m_opt_deep.proto\";\nexport message Use {\n  DeepLeaf3\n}\n"
		wsDeepOpt, dErr := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"m_opt_deep.proto": optDeepProto,
				"rt_deep.proto":    []byte(deepRtBuf.String()),
				"main.proto":       []byte(deepOptMain),
			}),
			Files:                  []string{"m_opt_deep.proto", "main.proto", "rt_deep.proto"},
			IncludeStandardImports: true,
		})
		if dErr != nil {
			t.Fatal(dErr)
		}
		snapDeepOpt := wsDeepOpt.Snapshot()
		deepOptCompRes, _, _ := snapDeepOpt.compileFilePartial("main.proto")
		if _, ok := deepOptCompRes.Symbols().LookupInFile("rt_deep.proto", protoreflect.FullName(deepLeafFull.String())); ok {
			t.Fatal("expected rt_deep.proto DeepLeaf34 beyond depth 31 to be absent from Symbols()")
		}
		deepItems, dErr := snapDeepOpt.Completions("main.proto", strings.Index(deepOptMain, "  DeepLeaf3")+len("  DeepLeaf3"))
		if dErr != nil {
			t.Fatal(dErr)
		}
		hasLeaf := slices.ContainsFunc(collectTypeItems(deepItems), func(it CompletionItem) bool {
			return strings.HasSuffix(it.Label, ".DeepLeaf34") && it.ImportPath == ""
		})
		if collideSub && hasLeaf {
			t.Fatalf("deep CST-only imported DeepLeaf34 leaked against optDeps package-vs-message collision: %+v", collectTypeItems(deepItems))
		}
		if !collideSub && !hasLeaf {
			t.Fatalf("deep CST-only imported DeepLeaf34 missing in non-colliding control: %+v", collectTypeItems(deepItems))
		}
	}

	// Positive promotion when `defFile == "opt_trans.proto"` is a transitive `import public`
	// of an `import option "opt_facade.proto"` dependency: `opt_trans.proto` is in `optDeps`
	// (so `optDeps \ {defFile}` must exclude `defFile` from self-colliding in `preRtDeps` and `willResolveInScope`).
	optTransValid := []byte(`edition = "2024";
package acme;
export message PromotedTransMsg {
  export message PromotedNested {}
}
export enum PromotedTransEnum {
  PROMOTED_ZERO = 0;
}
`)
	optTransCST := []byte(`edition = "2024";
package acme;
export message PromotedTransMsg {
  export message PromotedNested
}
`)
	optFacadeValid := []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
import public "opt_trans.proto";
extend google.protobuf.MessageOptions {
  string facade_tag = 50211;
}
`)
	optFacadeDesc := compileSet(map[string][]byte{
		"opt_trans.proto":  optTransValid,
		"opt_facade.proto": optFacadeValid,
	}, false, "opt_facade.proto")

	for _, tr := range []depTier{tierEditableBeforeOpt, tierReadOnly, tierReadOnlyCSTOnly, tierDescriptorSet} {
		buildTransWS := func(mainSrc string) (*Workspace, map[string][]byte, *descriptor.Set) {
			t.Helper()
			resFiles := map[string][]byte{"main.proto": []byte(mainSrc)}
			editable := []string{"main.proto"}
			var ro []string
			var activeDesc *descriptor.Set
			switch tr {
			case tierEditableBeforeOpt:
				resFiles["opt_trans.proto"] = optTransValid
				resFiles["opt_facade.proto"] = optFacadeValid
				editable = []string{"main.proto", "opt_facade.proto", "opt_trans.proto"}
			case tierReadOnly:
				resFiles["opt_trans.proto"] = optTransValid
				resFiles["opt_facade.proto"] = optFacadeValid
				ro = []string{"opt_facade.proto", "opt_trans.proto"}
			case tierReadOnlyCSTOnly:
				resFiles["opt_trans.proto"] = optTransCST
				resFiles["opt_facade.proto"] = optFacadeValid
				ro = []string{"opt_facade.proto", "opt_trans.proto"}
			case tierDescriptorSet:
				activeDesc = optFacadeDesc
			}
			ws, wErr := New(Options{
				Resolver:               source.MustNewMap(resFiles),
				Files:                  editable,
				ReadOnlyFiles:          ro,
				Descriptors:            activeDesc,
				IncludeStandardImports: true,
			})
			if wErr != nil {
				t.Fatalf("%s New: %v", tierName(tr), wErr)
			}
			return ws, resFiles, activeDesc
		}

		mainPromote := `edition = "2024";
package acme;
import option "opt_facade.proto";
export message Use {
  option (facade_tag) = "ok";
  PromotedNested
}
`
		wsProm, promFiles, promDesc := buildTransWS(mainPromote)
		snapProm := wsProm.Snapshot()
		promOff := strings.Index(mainPromote, "  PromotedNested") + len("  PromotedNested")
		promItems, err := snapProm.Completions("main.proto", promOff)
		if err != nil {
			t.Fatal(err)
		}
		var chosenProm *CompletionItem
		for i := range promItems {
			if promItems[i].Label == "PromotedTransMsg.PromotedNested" && promItems[i].ImportPath == "opt_trans.proto" {
				chosenProm = &promItems[i]
				break
			}
		}
		if chosenProm == nil {
			t.Fatalf("%s transitive optDeps promotion missing PromotedTransMsg.PromotedNested (import opt_trans.proto): %+v", tierName(tr), collectTypeItems(promItems))
		}

		if !isCSTOnlyTier(tr) {
			impEdit, already, okImp, pErr := snapProm.PlanImportEdit("main.proto", "opt_trans.proto")
			if pErr != nil || !okImp || already {
				t.Fatalf("%s PlanImportEdit(opt_trans.proto): (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
			}
			spliced, aErr := ApplyEdits([]byte(mainPromote), []TextEdit{
				{Span: chosenProm.ReplaceSpan, NewText: chosenProm.InsertText + " f = 1;"},
				impEdit,
			})
			if aErr != nil {
				t.Fatal(aErr)
			}
			compileFiles := make(map[string][]byte, len(promFiles))
			for k, v := range promFiles {
				compileFiles[k] = v
			}
			compileFiles["main.proto"] = spliced
			if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            promDesc,
				IncludeStandardImports: true,
			}); cErr != nil {
				t.Fatalf("%s promoted opt_trans.proto failed Compile: %v\n%s", tierName(tr), cErr, string(spliced))
			}

			sugSrc := "edition = \"2024\";\npackage acme;\nimport option \"opt_facade.proto\";\nexport message Use {\n  PromotedTransMsg f = 1;\n  PromotedTransEnum e = 2;\n}\n"
			wsSug, _, _ := buildTransWS(sugSrc)
			for _, marker := range []string{"PromotedTransMsg", "PromotedTransEnum"} {
				imps, sErr := wsSug.Snapshot().SuggestedImports("main.proto", strings.Index(sugSrc, marker)+2)
				if sErr != nil || !slices.Equal(imps, []string{"opt_trans.proto"}) {
					t.Fatalf("%s SuggestedImports(%s) = (%v, %v), want [opt_trans.proto]", tierName(tr), marker, imps, sErr)
				}
			}
		}
	}

	// When transitive `a_trans.proto` (via `import option "opt_facade.proto"`) lowers BEFORE
	// `z_other_opt.proto` (`import option "z_other_opt.proto"`), `preRtDeps` must exclude `defFile`
	// (`a_trans.proto`) so `z_other_opt.proto`'s duplicate `TransCollideWithOtherOpt` in `allByFull`
	// is exposed and rejected while `TransCleanSibling` is still promoted.
	wsTransVsOtherOpt, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a_trans.proto":     []byte("edition = \"2024\";\npackage acme;\nexport message TransCollideWithOtherOpt {}\nexport message TransCleanSibling {}\n"),
			"opt_facade.proto":  []byte("edition = \"2024\";\npackage acme;\nimport public \"a_trans.proto\";\n"),
			"z_other_opt.proto": []byte("edition = \"2024\";\npackage acme;\nexport message TransCollideWithOtherOpt {}\n"),
			"main.proto":        []byte("edition = \"2024\";\npackage acme;\nimport option \"opt_facade.proto\";\nimport option \"z_other_opt.proto\";\nexport message Use {\n  TransCollideWithOtherO\n  TransCleanSib\n}\n"),
		}),
		Files:                  []string{"a_trans.proto", "main.proto", "opt_facade.proto", "z_other_opt.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapTransVsOther := wsTransVsOtherOpt.Snapshot()
	transMainSrc := "edition = \"2024\";\npackage acme;\nimport option \"opt_facade.proto\";\nimport option \"z_other_opt.proto\";\nexport message Use {\n  TransCollideWithOtherO\n  TransCleanSib\n}\n"
	colTransItems, err := snapTransVsOther.Completions("main.proto", strings.Index(transMainSrc, "  TransCollideWithOtherO")+len("  TransCollideWithOtherO"))
	if err != nil {
		t.Fatal(err)
	}
	if len(collectTypeItems(colTransItems)) != 0 {
		t.Fatalf("a_trans.proto colliding with z_other_opt.proto leaked %+v", collectTypeItems(colTransItems))
	}
	cleanTransItems, err := snapTransVsOther.Completions("main.proto", strings.Index(transMainSrc, "  TransCleanSib")+len("  TransCleanSib"))
	if err != nil || !slices.ContainsFunc(collectTypeItems(cleanTransItems), func(it CompletionItem) bool {
		return it.Label == "TransCleanSibling" && it.ImportPath == "a_trans.proto"
	}) {
		t.Fatalf("a_trans.proto clean sibling promotion = (%+v, %v), want TransCleanSibling from a_trans.proto", collectTypeItems(cleanTransItems), err)
	}
}

func TestSyntheticMapEntryAndSourceOrderCollisionParity(t *testing.T) {
	t.Parallel()

	collectTypeItems := func(items []CompletionItem) []CompletionItem {
		var out []CompletionItem
		for _, it := range items {
			if it.Kind == CompletionMessageType || it.Kind == CompletionEnumType {
				out = append(out, it)
			}
		}
		return out
	}

	// 1. `map<string, int32> foo = 1; export message FooEntry {}` (rejected)
	// vs `export message FooEntry {}; map<string, int32> foo = 1;` (accepted)
	// vs `optional int32 foo = 1; map<string, int32> foo = 2; export message FooEntry {}` (accepted because duplicate `foo` does not synthesize `FooEntry`).
	mapFirstValid := []byte(`edition = "2024";
package acme;
export message Box {
  map<string, int32> foo = 1;
  export message FooEntry {
    export message ChildInShadowedEntry {}
  }
  export message CleanSibling {}
}
`)
	mapFirstCST := []byte(`edition = "2024";
package acme;
export message Box {
  map<string, int32> foo = 1;
  export message FooEntry {
    export message ChildInShadowedEntry
  }
  export message CleanSibling
`)
	authoredFirstValid := []byte(`edition = "2024";
package acme;
export message Box {
  export message FooEntry {
    export message ChildInAuthoredEntry {}
  }
  map<string, int32> foo = 1;
}
`)
	authoredFirstCST := []byte(`edition = "2024";
package acme;
export message Box {
  export message FooEntry {
    export message ChildInAuthoredEntry
  }
  map<string, int32> foo = 1;
`)
	dupFieldNoMapValid := []byte(`edition = "2024";
package acme;
export message Box {
  int32 foo = 1;
  map<string, int32> foo = 2;
  export message FooEntry {}
}
`)
	dupFieldNoMapCST := []byte(`edition = "2024";
package acme;
export message Box {
  int32 foo = 1;
  map<string, int32> foo = 2;
  export message FooEntry
`)

	for _, mode := range []struct {
		name     string
		readOnly bool
		cstOnly  bool
		imported bool
	}{
		{"editable_imported", false, false, true},
		{"editable_unimported", false, false, false},
		{"editable_cst_imported", false, true, true},
		{"editable_cst_unimported", false, true, false},
		{"readonly_imported", true, false, true},
		{"readonly_unimported", true, false, false},
		{"readonly_cst_unimported", true, true, false},
	} {
		mapFirstBytes := mapFirstValid
		authoredFirstBytes := authoredFirstValid
		dupFieldBytes := dupFieldNoMapValid
		if mode.cstOnly {
			mapFirstBytes = mapFirstCST
			authoredFirstBytes = authoredFirstCST
			dupFieldBytes = dupFieldNoMapCST
		}

		checkOrderCase := func(depName string, depSrc []byte, wantAccepted bool, hasChild bool) {
			t.Helper()
			impLine := ""
			if mode.imported {
				impLine = "import \"" + depName + "\";\n"
			}
			mainSrc := "edition = \"2024\";\npackage acme;\n" + impLine + "export message Use {\n  Box.FooE\n  Box.FooEntry.ChildIn\n  Box.CleanS\n}\n"
			files := map[string][]byte{
				depName:      depSrc,
				"main.proto": []byte(mainSrc),
			}
			editable := []string{"main.proto"}
			var ro []string
			if mode.readOnly {
				ro = []string{depName}
			} else {
				editable = []string{depName, "main.proto"}
			}
			ws, err := New(Options{
				Resolver:               source.MustNewMap(files),
				Files:                  editable,
				ReadOnlyFiles:          ro,
				IncludeStandardImports: true,
			})
			if err != nil {
				t.Fatalf("%s/%s New: %v", mode.name, depName, err)
			}
			snap := ws.Snapshot()
			fooItems, err := snap.Completions("main.proto", strings.Index(mainSrc, "  Box.FooE")+len("  Box.FooE"))
			if err != nil {
				t.Fatal(err)
			}
			gotFoo := slices.ContainsFunc(collectTypeItems(fooItems), func(it CompletionItem) bool {
				return it.Label == "Box.FooEntry"
			})
			if gotFoo != wantAccepted {
				t.Fatalf("%s/%s Completions(Box.FooE) has Box.FooEntry = %v, want %v (items=%+v)", mode.name, depName, gotFoo, wantAccepted, collectTypeItems(fooItems))
			}

			if hasChild {
				childItems, cErr := snap.Completions("main.proto", strings.Index(mainSrc, "  Box.FooEntry.ChildIn")+len("  Box.FooEntry.ChildIn"))
				if cErr != nil {
					t.Fatal(cErr)
				}
				gotChild := len(collectTypeItems(childItems)) > 0
				if gotChild != wantAccepted {
					t.Fatalf("%s/%s Completions(Box.FooEntry.ChildIn) = %+v, wantAccepted=%v", mode.name, depName, collectTypeItems(childItems), wantAccepted)
				}
			}

			if !wantAccepted {
				cleanItems, clErr := snap.Completions("main.proto", strings.Index(mainSrc, "  Box.CleanS")+len("  Box.CleanS"))
				if clErr != nil || !slices.ContainsFunc(collectTypeItems(cleanItems), func(it CompletionItem) bool {
					return it.Label == "Box.CleanSibling"
				}) {
					t.Fatalf("%s/%s missing Box.CleanSibling: (%+v, %v)", mode.name, depName, collectTypeItems(cleanItems), clErr)
				}
			}

			if !mode.imported {
				sugSrc := "edition = \"2024\";\npackage acme;\nexport message Use {\n  Box.FooEntry f = 1;\n}\n"
				wsSug, sErr := New(Options{
					Resolver: source.MustNewMap(map[string][]byte{
						depName:      depSrc,
						"main.proto": []byte(sugSrc),
					}),
					Files:                  editable,
					ReadOnlyFiles:          ro,
					IncludeStandardImports: true,
				})
				if sErr != nil {
					t.Fatal(sErr)
				}
				imps, sErr := wsSug.Snapshot().SuggestedImports("main.proto", strings.Index(sugSrc, "FooEntry")+2)
				if sErr != nil {
					t.Fatal(sErr)
				}
				var wantImps []string
				if wantAccepted {
					wantImps = []string{depName}
				}
				if !slices.Equal(imps, wantImps) {
					t.Fatalf("%s/%s SuggestedImports(Box.FooEntry) = %v, want %v", mode.name, depName, imps, wantImps)
				}
			}
		}

		checkOrderCase("map_first.proto", mapFirstBytes, false, true)
		checkOrderCase("authored_first.proto", authoredFirstBytes, true, true)
		checkOrderCase("dup_field.proto", dupFieldBytes, true, false)
	}

	// Verify non-partial Compile indeed fails when referencing `Box.FooEntry` on `map_first.proto`.
	_, mapFirstErr := compile.Compile([]string{"main.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"map_first.proto": mapFirstValid,
			"main.proto":      []byte("edition = \"2024\";\npackage acme;\nimport \"map_first.proto\";\nexport message Use {\n  Box.FooEntry f = 1;\n}\n"),
		}),
		IncludeStandardImports: true,
	})
	requireWorkspaceCompileErrorDiag(t, "Box.FooEntry after map<string, int32> foo = 1", mapFirstErr, compile.CodeMapEntryDirectUse)

	// 2. Direct `lookupNonSymsSymbolInFile`, `classifyCandidateScopeSymbol`, and `LookupTypes`
	// shadowing parity for:
	//   - `map<string, int32> foo = 1; optional int32 FooEntry = 2;` (`SymbolMessage`, `isMap = true`, `ScopeSymbolType` shadows outer `FooEntry` under `LookupTypes`)
	//   - `optional int32 FooEntry = 1; map<string, int32> foo = 2;` (`SymbolField`, `isMap = false`, `ScopeSymbolValue` skipped under `LookupTypes`)
	//   - `optional int32 foo = 1; map<string, int32> foo = 2;` (`FooEntry` NOT synthesized: `(0, false, false)`, `ScopeSymbolNone`)
	//   - `Descriptors` synthetic `MapEntry` (`SymbolMessage`, `isMap = true`, `ok = true`)
	//   - `ReadOnlyFiles` intra-file `enum E { IntraSym = 0; } export message IntraSym {}` rejection in `willResolveInScope` / `SuggestedImports`.
	mapThenFieldProto := []byte("syntax = \"proto2\";\npackage a;\nmessage b {\n  map<string, int32> foo = 1;\n  optional int32 FooEntry = 2;\n}\n")
	fieldThenMapProto := []byte("syntax = \"proto2\";\npackage a;\nmessage b {\n  optional int32 FooEntry = 1;\n  map<string, int32> foo = 2;\n}\n")
	dupFieldOnlyProto := []byte("syntax = \"proto2\";\npackage a;\nmessage b {\n  optional int32 foo = 1;\n  map<string, int32> foo = 2;\n}\n")
	roIntraDupProto := []byte("edition = \"2024\";\npackage acme;\nexport enum E {\n  IntraSym = 0;\n}\nexport message IntraSym {}\nexport message CleanSym {}\n")
	cleanMapForDesc := []byte("syntax = \"proto2\";\npackage a;\nmessage b {\n  map<string, int32> clean_map = 1;\n}\n")
	cleanMapDescRes, err := compile.Compile([]string{"desc_map.proto"}, compile.Options{
		Resolver:               source.MustNewMap(map[string][]byte{"desc_map.proto": cleanMapForDesc}),
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	wsParity, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"map_then_field.proto": mapThenFieldProto,
			"field_then_map.proto": fieldThenMapProto,
			"dup_field_only.proto": dupFieldOnlyProto,
			"ro_intra_dup.proto":   roIntraDupProto,
			"main.proto":           []byte("edition = \"2024\";\npackage acme;\nexport message Use {\n  IntraSym f = 1;\n  CleanSym g = 2;\n}\n"),
		}),
		Files:                  []string{"main.proto"},
		ReadOnlyFiles:          []string{"dup_field_only.proto", "field_then_map.proto", "map_then_field.proto", "ro_intra_dup.proto"},
		Descriptors:            cleanMapDescRes.Set(),
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapParity := wsParity.Snapshot()

	if kind, isMap, ok := snapParity.lookupNonSymsSymbolInFile("map_then_field.proto", "a.b.FooEntry"); !ok || !isMap || kind != compile.SymbolMessage {
		t.Fatalf("lookupNonSymsSymbolInFile(map_then_field) = (%v, %v, %v), want (SymbolMessage, true, true)", kind, isMap, ok)
	}

	// Two distinct map fields (`foo_bar` before `FooBarEntry` and `fooBar` after `FooBarEntry`)
	// both synthesize `FooBarEntry`: the earliest valid map field (`foo_bar`) must win (`isMap == true`).
	twoMapsSandwich := []byte("edition = \"2024\";\npackage acme;\nexport message Box {\n  map<string, int32> foo_bar = 1;\n  export message FooBarEntry {}\n  map<string, int32> fooBar = 2;\n}\n")
	wsSandwich, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"sandwich.proto": twoMapsSandwich}),
		ReadOnlyFiles:          []string{"sandwich.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if kind, isMap, ok := wsSandwich.Snapshot().lookupNonSymsSymbolInFile("sandwich.proto", "acme.Box.FooBarEntry"); !ok || !isMap || kind != compile.SymbolMessage {
		t.Fatalf("lookupNonSymsSymbolInFile(twoMapsSandwich) = (%v, %v, %v), want (SymbolMessage, true, true)", kind, isMap, ok)
	}
	if got := snapParity.classifyCandidateScopeSymbol("a.b.FooEntry", "a", "a.Target", compile.SymbolMessage, nil, "main.proto", map[string]bool{"main.proto": true}, nil, false, snapParity.publicImportClosure("map_then_field.proto", "a")); got != descriptor.ScopeSymbolType {
		t.Fatalf("classifyCandidateScopeSymbol(map_then_field) = %v, want ScopeSymbolType", got)
	}

	if kind, isMap, ok := snapParity.lookupNonSymsSymbolInFile("field_then_map.proto", "a.b.FooEntry"); !ok || isMap || kind != compile.SymbolField {
		t.Fatalf("lookupNonSymsSymbolInFile(field_then_map) = (%v, %v, %v), want (SymbolField, false, true)", kind, isMap, ok)
	}
	if got := snapParity.classifyCandidateScopeSymbol("a.b.FooEntry", "a", "a.Target", compile.SymbolMessage, nil, "main.proto", map[string]bool{"main.proto": true}, nil, false, snapParity.publicImportClosure("field_then_map.proto", "a")); got != descriptor.ScopeSymbolValue {
		t.Fatalf("classifyCandidateScopeSymbol(field_then_map) = %v, want ScopeSymbolValue", got)
	}

	if kind, isMap, ok := snapParity.lookupNonSymsSymbolInFile("dup_field_only.proto", "a.b.FooEntry"); ok || isMap || kind != 0 {
		t.Fatalf("lookupNonSymsSymbolInFile(dup_field_only) = (%v, %v, %v), want (0, false, false)", kind, isMap, ok)
	}
	if got := snapParity.classifyCandidateScopeSymbol("a.b.FooEntry", "a", "a.Target", compile.SymbolMessage, nil, "main.proto", map[string]bool{"main.proto": true}, nil, false, snapParity.publicImportClosure("dup_field_only.proto", "a")); got != descriptor.ScopeSymbolNone {
		t.Fatalf("classifyCandidateScopeSymbol(dup_field_only) = %v, want ScopeSymbolNone", got)
	}

	if kind, isMap, ok := snapParity.lookupNonSymsSymbolInFile("desc_map.proto", "a.b.CleanMapEntry"); !ok || !isMap || kind != compile.SymbolMessage {
		t.Fatalf("lookupNonSymsSymbolInFile(desc_map CleanMapEntry) = (%v, %v, %v), want (SymbolMessage, true, true)", kind, isMap, ok)
	}
	if kind, isMap, ok := snapParity.lookupNonSymsSymbolInFile("desc_map.proto", "a.b"); !ok || isMap || kind != compile.SymbolMessage {
		t.Fatalf("lookupNonSymsSymbolInFile(desc_map a.b) = (%v, %v, %v), want (SymbolMessage, false, true)", kind, isMap, ok)
	}

	// End-to-end `LookupTypes` inside `message b`:
	// - When `map<string, int32> foo = 1; optional int32 FooEntry = 2;`, synthetic `b.FooEntry`
	//   is `ScopeSymbolType` and shadows outer `a.FooEntry` (qualifying unimported `outer.proto` to `a.FooEntry`).
	// - When `optional int32 foo = 1; map<string, int32> foo = 2;`, `b.FooEntry` is NOT synthesized
	//   so bare `FooEntry` resolves cleanly to outer `a.FooEntry`.
	outerFooEntryProto := []byte("syntax = \"proto2\";\npackage a;\nmessage FooEntry {}\n")
	shadowCaller := "syntax = \"proto2\";\npackage a;\nmessage b {\n  map<string, int32> foo = 1;\n  optional int32 FooEntry = 2;\n  optional FooEnt\n}\n"
	wsShadowType, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"outer.proto": outerFooEntryProto,
			"main.proto":  []byte(shadowCaller),
		}),
		Files:                  []string{"main.proto"},
		ReadOnlyFiles:          []string{"outer.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	shadowItems, err := wsShadowType.Snapshot().Completions("main.proto", strings.Index(shadowCaller, "optional FooEnt")+len("optional FooEnt"))
	if err != nil {
		t.Fatal(err)
	}
	var shadowLabels []string
	for _, it := range collectTypeItems(shadowItems) {
		shadowLabels = append(shadowLabels, it.Label)
	}
	if !slices.Equal(shadowLabels, []string{"a.FooEntry"}) {
		t.Fatalf("map-before-field FooEntry shadowing labels = %v, want [a.FooEntry]", shadowLabels)
	}

	noSynthCaller := "syntax = \"proto2\";\npackage a;\nmessage b {\n  optional int32 foo = 1;\n  map<string, int32> foo = 2;\n  optional FooEnt\n}\n"
	wsNoSynth, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"outer.proto": outerFooEntryProto,
			"main.proto":  []byte(noSynthCaller),
		}),
		Files:                  []string{"main.proto"},
		ReadOnlyFiles:          []string{"outer.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	noSynthItems, err := wsNoSynth.Snapshot().Completions("main.proto", strings.Index(noSynthCaller, "optional FooEnt")+len("optional FooEnt"))
	if err != nil {
		t.Fatal(err)
	}
	var noSynthLabels []string
	for _, it := range collectTypeItems(noSynthItems) {
		noSynthLabels = append(noSynthLabels, it.Label)
	}
	if !slices.Equal(noSynthLabels, []string{"FooEntry"}) {
		t.Fatalf("duplicate-field non-synthesized FooEntry labels = %v, want [FooEntry]", noSynthLabels)
	}

	// `ReadOnlyFiles` intra-file `enum E { IntraSym = 0; } export message IntraSym {}` rejection
	// across `SuggestedImports` and direct `willResolveAfterRuntimeImport` / `willResolveInScope`.
	parityCompRes, _, _ := snapParity.compileFilePartial("main.proto")
	if snapParity.willResolveAfterRuntimeImport("ro_intra_dup.proto", "acme", "acme.IntraSym", compile.SymbolMessage, "acme.", "acme", "IntraSym", compile.LookupTypes, parityCompRes, "main.proto", map[string]bool{"main.proto": true}, nil, false) {
		t.Fatal("ReadOnlyFiles willResolveAfterRuntimeImport(intra-file SymbolEnumValue vs SymbolMessage) = true, want false")
	}
	badRoIntraImps, err := snapParity.SuggestedImports("main.proto", strings.Index("edition = \"2024\";\npackage acme;\nexport message Use {\n  IntraSym f = 1;\n", "IntraSym")+2)
	if err != nil || len(badRoIntraImps) != 0 {
		t.Fatalf("ReadOnlyFiles SuggestedImports(IntraSym) = (%v, %v), want empty", badRoIntraImps, err)
	}
	okRoCleanImps, err := snapParity.SuggestedImports("main.proto", strings.Index("edition = \"2024\";\npackage acme;\nexport message Use {\n  IntraSym f = 1;\n  CleanSym g = 2;\n", "CleanSym")+2)
	if err != nil || !slices.Equal(okRoCleanImps, []string{"ro_intra_dup.proto"}) {
		t.Fatalf("ReadOnlyFiles SuggestedImports(CleanSym) = (%v, %v), want [ro_intra_dup.proto]", okRoCleanImps, err)
	}
}

func TestSuggestedImportsOuterSyntheticMapEntryAndLocalMasking(t *testing.T) {
	t.Parallel()

	type depTier int
	const (
		tierEditable depTier = iota
		tierReadOnly
		tierDescriptorSet
	)
	tierName := func(tr depTier) string {
		switch tr {
		case tierEditable:
			return "files"
		case tierReadOnly:
			return "readonly"
		case tierDescriptorSet:
			return "descriptors"
		default:
			return "unknown"
		}
	}
	compileDescSet := func(files map[string][]byte, entries ...string) *descriptor.Set {
		t.Helper()
		res, err := compile.Compile(entries, compile.Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    true,
		})
		if err != nil {
			t.Fatalf("compileDescSet(%v): %v", entries, err)
		}
		if len(res.Diagnostics()) != 0 {
			t.Fatalf("compileDescSet(%v) diagnostics = %v, want empty", entries, res.Diagnostics())
		}
		return res.Set()
	}
	buildTierWorkspace := func(
		tr depTier,
		mainSrc string,
		baseFiles map[string][]byte,
		tierDeps map[string][]byte,
		descSet *descriptor.Set,
	) (*Workspace, map[string][]byte, *descriptor.Set) {
		t.Helper()
		resFiles := make(map[string][]byte, len(baseFiles)+len(tierDeps)+1)
		editable := make([]string, 0, len(baseFiles)+len(tierDeps)+1)
		for p, b := range baseFiles {
			resFiles[p] = b
			editable = append(editable, p)
		}
		resFiles["main.proto"] = []byte(mainSrc)
		editable = append(editable, "main.proto")

		depNames := make([]string, 0, len(tierDeps))
		for p := range tierDeps {
			depNames = append(depNames, p)
		}
		slices.Sort(depNames)

		var ro []string
		var activeDesc *descriptor.Set
		switch tr {
		case tierEditable:
			for _, p := range depNames {
				resFiles[p] = tierDeps[p]
				editable = append(editable, p)
			}
		case tierReadOnly:
			for _, p := range depNames {
				resFiles[p] = tierDeps[p]
				ro = append(ro, p)
			}
		case tierDescriptorSet:
			activeDesc = descSet
		}
		slices.Sort(editable)
		ws, err := New(Options{
			Resolver:               source.MustNewMap(resFiles),
			Files:                  editable,
			ReadOnlyFiles:          ro,
			Descriptors:            activeDesc,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("%s New: %v", tierName(tr), err)
		}
		return ws, resFiles, activeDesc
	}

	// 1. Outer imported synthetic MapEntry in package outer masking inner unimported authored
	// Box.FooEntry in package outer.inner across Files, ReadOnlyFiles, and Descriptors.
	outerMapProto := []byte("syntax = \"proto3\";\npackage outer;\nmessage Box {\n  map<string, int32> foo = 1;\n}\n")
	outerAuthoredProto := []byte("syntax = \"proto3\";\npackage outer;\nmessage Box {\n  message FooEntry {\n    string label = 1;\n  }\n}\n")
	innerBoxProto := []byte("syntax = \"proto3\";\npackage outer.inner;\nmessage Box {\n  message FooEntry {\n    string label = 1;\n  }\n}\n")

	mapBothDesc := compileDescSet(map[string][]byte{
		"outer_map.proto": outerMapProto,
		"inner_box.proto": innerBoxProto,
	}, "outer_map.proto", "inner_box.proto")
	mapOuterOnlyDesc := compileDescSet(map[string][]byte{
		"outer_map.proto": outerMapProto,
	}, "outer_map.proto")
	authoredBothDesc := compileDescSet(map[string][]byte{
		"outer_authored.proto": outerAuthoredProto,
		"inner_box.proto":      innerBoxProto,
	}, "outer_authored.proto", "inner_box.proto")

	mainMapSrc := "syntax = \"proto3\";\npackage outer.inner;\nimport \"outer_map.proto\";\nmessage Use {\n  Box.FooEntry f = 1;\n  outer.Box outer_box = 2;\n}\n"
	boxRefStart := strings.Index(mainMapSrc, "Box.FooEntry")
	boxRefEnd := boxRefStart + len("Box.FooEntry")
	fooEntryOff := strings.Index(mainMapSrc, "FooEntry") + 2

	for _, tr := range []depTier{tierEditable, tierReadOnly, tierDescriptorSet} {
		wsMap, mapFiles, mapDesc := buildTierWorkspace(
			tr,
			mainMapSrc,
			nil,
			map[string][]byte{
				"outer_map.proto": outerMapProto,
				"inner_box.proto": innerBoxProto,
			},
			mapBothDesc,
		)
		snapMap := wsMap.Snapshot()
		mapCompRes, _, _ := snapMap.compileFilePartial("main.proto")
		if snapMap.fileHasVisibleKind("main.proto", "outer_map.proto", "outer.Box.FooEntry", compile.SymbolMessage, true, mapCompRes) {
			t.Fatalf("%s fileHasVisibleKind(outer.Box.FooEntry) = true, want false for synthetic MapEntry", tierName(tr))
		}
		if !snapMap.fileHasVisibleKind("main.proto", "outer_map.proto", "outer.Box", compile.SymbolMessage, true, mapCompRes) {
			t.Fatalf("%s fileHasVisibleKind(outer.Box) = false, want true", tierName(tr))
		}
		for _, off := range []int{boxRefStart + 1, fooEntryOff} {
			got, err := snapMap.SuggestedImports("main.proto", off)
			if err != nil || !slices.Equal(got, []string{"inner_box.proto"}) {
				t.Fatalf("%s SuggestedImports(Box.FooEntry @%d) = (%v, %v), want [inner_box.proto]", tierName(tr), off, got, err)
			}
		}
		for _, sp := range []span.Span{
			{Start: boxRefStart, End: boxRefEnd},
			{Start: 0, End: len(mainMapSrc)},
		} {
			gotSpan, err := snapMap.SuggestedImportsInSpan("main.proto", sp)
			if err != nil || !slices.Equal(gotSpan, []string{"inner_box.proto"}) {
				t.Fatalf("%s SuggestedImportsInSpan(%v) = (%v, %v), want [inner_box.proto]", tierName(tr), sp, gotSpan, err)
			}
		}

		impEdit, already, okImp, pErr := snapMap.PlanImportEdit("main.proto", "inner_box.proto")
		if pErr != nil || !okImp || already {
			t.Fatalf("%s PlanImportEdit(inner_box.proto) = (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
		}
		splicedMap, aErr := ApplyEdits([]byte(mainMapSrc), []TextEdit{impEdit})
		if aErr != nil {
			t.Fatalf("%s ApplyEdits: %v", tierName(tr), aErr)
		}
		compileMap := make(map[string][]byte, len(mapFiles))
		for k, v := range mapFiles {
			compileMap[k] = v
		}
		compileMap["main.proto"] = splicedMap
		cRes, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileMap),
			Descriptors:            mapDesc,
			IncludeStandardImports: true,
		})
		if cErr != nil || len(cRes.Diagnostics()) != 0 {
			t.Fatalf("%s spliced Box.FooEntry Compile = (err=%v, diags=%v)\n%s", tierName(tr), cErr, cRes.Diagnostics(), string(splicedMap))
		}

		// Paired control when no unimported inner file exists.
		wsNoInner, _, _ := buildTierWorkspace(
			tr,
			mainMapSrc,
			nil,
			map[string][]byte{"outer_map.proto": outerMapProto},
			mapOuterOnlyDesc,
		)
		snapNoInner := wsNoInner.Snapshot()
		if got, err := snapNoInner.SuggestedImports("main.proto", fooEntryOff); err != nil || got != nil {
			t.Fatalf("%s no-inner SuggestedImports(Box.FooEntry) = (%v, %v), want nil", tierName(tr), got, err)
		}
		if gotSpan, err := snapNoInner.SuggestedImportsInSpan("main.proto", span.Span{Start: boxRefStart, End: boxRefEnd}); err != nil || gotSpan != nil {
			t.Fatalf("%s no-inner SuggestedImportsInSpan(Box.FooEntry) = (%v, %v), want nil", tierName(tr), gotSpan, err)
		}

		// Paired control when outer Box.FooEntry is an authored message rather than a synthetic MapEntry.
		mainAuthoredSrc := "syntax = \"proto3\";\npackage outer.inner;\nimport \"outer_authored.proto\";\nmessage Use {\n  Box.FooEntry f = 1;\n}\n"
		wsAuthored, _, _ := buildTierWorkspace(
			tr,
			mainAuthoredSrc,
			nil,
			map[string][]byte{
				"outer_authored.proto": outerAuthoredProto,
				"inner_box.proto":      innerBoxProto,
			},
			authoredBothDesc,
		)
		snapAuthored := wsAuthored.Snapshot()
		authoredFooOff := strings.Index(mainAuthoredSrc, "FooEntry") + 2
		if got, err := snapAuthored.SuggestedImports("main.proto", authoredFooOff); err != nil || got != nil {
			t.Fatalf("%s outer-authored SuggestedImports(Box.FooEntry) = (%v, %v), want nil", tierName(tr), got, err)
		}
		authoredSpan := span.Span{
			Start: strings.Index(mainAuthoredSrc, "Box.FooEntry"),
			End:   strings.Index(mainAuthoredSrc, "Box.FooEntry") + len("Box.FooEntry"),
		}
		if gotSpan, err := snapAuthored.SuggestedImportsInSpan("main.proto", authoredSpan); err != nil || gotSpan != nil {
			t.Fatalf("%s outer-authored SuggestedImportsInSpan(Box.FooEntry) = (%v, %v), want nil", tierName(tr), gotSpan, err)
		}
	}

	// Source-backed outer file where a map field precedes a duplicate authored FooEntry declaration:
	// the symbol table registers IsMapEntry = true while CST declarations still record FooEntry.
	outerDupMapProto := []byte("syntax = \"proto3\";\npackage outer;\nmessage Box {\n  map<string, int32> foo = 1;\n  message FooEntry {}\n}\n")
	mainDupMapSrc := "syntax = \"proto3\";\npackage outer.inner;\nimport \"outer_dup_map.proto\";\nmessage Use {\n  Box.FooEntry f = 1;\n}\n"
	dupFooOff := strings.Index(mainDupMapSrc, "FooEntry") + 2
	dupSpan := span.Span{
		Start: strings.Index(mainDupMapSrc, "Box.FooEntry"),
		End:   strings.Index(mainDupMapSrc, "Box.FooEntry") + len("Box.FooEntry"),
	}
	for _, tr := range []depTier{tierEditable, tierReadOnly} {
		wsDup, _, _ := buildTierWorkspace(
			tr,
			mainDupMapSrc,
			nil,
			map[string][]byte{
				"outer_dup_map.proto": outerDupMapProto,
				"inner_box.proto":     innerBoxProto,
			},
			nil,
		)
		snapDup := wsDup.Snapshot()
		if got, err := snapDup.SuggestedImports("main.proto", dupFooOff); err != nil || !slices.Equal(got, []string{"inner_box.proto"}) {
			t.Fatalf("%s dup-map SuggestedImports(Box.FooEntry) = (%v, %v), want [inner_box.proto]", tierName(tr), got, err)
		}
		if gotSpan, err := snapDup.SuggestedImportsInSpan("main.proto", dupSpan); err != nil || !slices.Equal(gotSpan, []string{"inner_box.proto"}) {
			t.Fatalf("%s dup-map SuggestedImportsInSpan(Box.FooEntry) = (%v, %v), want [inner_box.proto]", tierName(tr), gotSpan, err)
		}
	}

	// 2. Outer imported Edition 2024 local declarations in package outer masking inner unimported
	// export declarations in package outer.inner across TypeRef and relative MessageSet slots.
	wireHostProto := []byte(`edition = "2024";
package outer.inner;

import "google/protobuf/descriptor.proto";

export message WireSet {
  option message_set_wire_format = true;
  extensions 4 to max;
}

extend google.protobuf.MessageOptions {
  WireSet wire_opt = 50310;
}
`)
	outerLocalProto := []byte(`edition = "2024";
package outer;

import "wire_host.proto";

export message PublicHeader {
  string id = 1;
}

local message Secret {
  string hidden = 1;
}

local enum SecretEnum {
  SECRET_ENUM_UNSPECIFIED = 0;
}

local message SecretExt {
  string hidden = 1;
  extend outer.inner.WireSet {
    SecretExt ext = 100;
  }
}

export message VisibleOuter {
  string ok = 1;
}

export enum VisibleEnum {
  VISIBLE_ENUM_UNSPECIFIED = 0;
}

export message VisibleExt {
  string ok = 1;
  extend outer.inner.WireSet {
    VisibleExt ext = 102;
  }
}

local message NonWireMsg {
  string hidden = 1;
}

export enum ExtendTarget {
  EXTEND_TARGET_UNSPECIFIED = 0;
}
`)
	innerPubProto := []byte(`edition = "2024";
package outer.inner;

import "wire_host.proto";

export message Secret {
  string value = 1;
}

export enum SecretEnum {
  SECRET_ENUM_UNSPECIFIED = 0;
}

export message SecretExt {
  string tag = 1;
  extend WireSet {
    SecretExt ext = 101;
  }
}

export message NonWireMsg {
  string tag = 1;
  extend WireSet {
    NonWireMsg ext = 104;
  }
}

export message VisibleOuter {
  string inner_ok = 1;
}

export enum VisibleEnum {
  VISIBLE_ENUM_UNSPECIFIED = 0;
}

export message VisibleExt {
  string inner_ok = 1;
  extend WireSet {
    VisibleExt ext = 103;
  }
}

export message ExtendTarget {
  extensions 100 to 200;
}
`)

	localBothDesc := compileDescSet(map[string][]byte{
		"wire_host.proto":   wireHostProto,
		"outer_local.proto": outerLocalProto,
		"inner_pub.proto":   innerPubProto,
	}, "wire_host.proto", "outer_local.proto", "inner_pub.proto")
	localOuterOnlyDesc := compileDescSet(map[string][]byte{
		"wire_host.proto":   wireHostProto,
		"outer_local.proto": outerLocalProto,
	}, "wire_host.proto", "outer_local.proto")

	mainLocalSrc := `edition = "2024";
package outer.inner;

import "outer_local.proto";
import "wire_host.proto";

export message Use {
  option (wire_opt) = {
    [SecretExt]: { hidden: "ok" }
    [NonWireMsg]: { tag: "ok" }
  };
  outer.PublicHeader header = 1;
  Secret s = 2;
  SecretEnum e = 3;
  VisibleOuter v = 4;
  VisibleEnum ve = 5;
}

export message UseVisibleExt {
  option (wire_opt) = {
    [VisibleExt]: { ok: "ok" }
  };
}

extend ExtendTarget {
  int32 ext_field = 150;
}
`
	secretFieldStart := strings.Index(mainLocalSrc, "Secret s = 2")
	secretFieldSpan := span.Span{Start: secretFieldStart, End: secretFieldStart + len("Secret")}
	secretEnumStart := strings.Index(mainLocalSrc, "SecretEnum e = 3")
	secretEnumSpan := span.Span{Start: secretEnumStart, End: secretEnumStart + len("SecretEnum")}
	secretExtBrackStart := strings.Index(mainLocalSrc, "[SecretExt]")
	secretExtSpan := span.Span{Start: secretExtBrackStart, End: secretExtBrackStart + len("[SecretExt]")}
	nonWireBrackStart := strings.Index(mainLocalSrc, "[NonWireMsg]")
	nonWireSpan := span.Span{Start: nonWireBrackStart, End: nonWireBrackStart + len("[NonWireMsg]")}
	extendTargetStart := strings.Index(mainLocalSrc, "ExtendTarget")
	extendTargetSpan := span.Span{Start: extendTargetStart, End: extendTargetStart + len("ExtendTarget")}

	visOuterStart := strings.Index(mainLocalSrc, "VisibleOuter v = 4")
	visOuterSpan := span.Span{Start: visOuterStart, End: visOuterStart + len("VisibleOuter")}
	visEnumStart := strings.Index(mainLocalSrc, "VisibleEnum ve = 5")
	visEnumSpan := span.Span{Start: visEnumStart, End: visEnumStart + len("VisibleEnum")}
	visExtBrackStart := strings.Index(mainLocalSrc, "[VisibleExt]")
	visExtSpan := span.Span{Start: visExtBrackStart, End: visExtBrackStart + len("[VisibleExt]")}

	for _, tr := range []depTier{tierEditable, tierReadOnly, tierDescriptorSet} {
		wsLocal, localFiles, localDesc := buildTierWorkspace(
			tr,
			mainLocalSrc,
			map[string][]byte{"wire_host.proto": wireHostProto},
			map[string][]byte{
				"outer_local.proto": outerLocalProto,
				"inner_pub.proto":   innerPubProto,
			},
			localBothDesc,
		)
		snapLocal := wsLocal.Snapshot()

		for _, probe := range []struct {
			name string
			off  int
			sp   span.Span
		}{
			{"Secret", secretFieldStart + 2, secretFieldSpan},
			{"SecretEnum", secretEnumStart + 2, secretEnumSpan},
			{"[NonWireMsg] leading bracket", nonWireBrackStart, nonWireSpan},
			{"[NonWireMsg] ident", nonWireBrackStart + 3, nonWireSpan},
			{"extend ExtendTarget", extendTargetStart + 2, extendTargetSpan},
		} {
			got, err := snapLocal.SuggestedImports("main.proto", probe.off)
			if err != nil || !slices.Equal(got, []string{"inner_pub.proto"}) {
				t.Fatalf("%s SuggestedImports(%s) = (%v, %v), want [inner_pub.proto]", tierName(tr), probe.name, got, err)
			}
			gotSpan, err := snapLocal.SuggestedImportsInSpan("main.proto", probe.sp)
			if err != nil || !slices.Equal(gotSpan, []string{"inner_pub.proto"}) {
				t.Fatalf("%s SuggestedImportsInSpan(%s) = (%v, %v), want [inner_pub.proto]", tierName(tr), probe.name, gotSpan, err)
			}
		}
		if gotAll, err := snapLocal.SuggestedImportsInSpan("main.proto", span.Span{Start: 0, End: len(mainLocalSrc)}); err != nil || !slices.Equal(gotAll, []string{"inner_pub.proto"}) {
			t.Fatalf("%s SuggestedImportsInSpan(full) = (%v, %v), want [inner_pub.proto]", tierName(tr), gotAll, err)
		}

		// Exported outer declarations AND already-imported local MessageSet extensions
		// (Edition 2024 VISIBILITY_LOCAL applies strictly to TypeRef, not aggregate literals)
		// already satisfy references without suggesting inner_pub.proto.
		for _, visProbe := range []struct {
			name string
			off  int
			sp   span.Span
		}{
			{"VisibleOuter", visOuterStart + 2, visOuterSpan},
			{"VisibleEnum", visEnumStart + 2, visEnumSpan},
			{"[VisibleExt] leading bracket", visExtBrackStart, visExtSpan},
			{"[VisibleExt] ident", visExtBrackStart + 3, visExtSpan},
			{"[SecretExt] leading bracket", secretExtBrackStart, secretExtSpan},
			{"[SecretExt] ident", secretExtBrackStart + 3, secretExtSpan},
		} {
			if got, err := snapLocal.SuggestedImports("main.proto", visProbe.off); err != nil || got != nil {
				t.Fatalf("%s SuggestedImports(%s) = (%v, %v), want nil", tierName(tr), visProbe.name, got, err)
			}
			if gotSpan, err := snapLocal.SuggestedImportsInSpan("main.proto", visProbe.sp); err != nil || gotSpan != nil {
				t.Fatalf("%s SuggestedImportsInSpan(%s) = (%v, %v), want nil", tierName(tr), visProbe.name, gotSpan, err)
			}
		}

		// Also verify a standalone valid buffer using only imported local [SecretExt]: { hidden: "ok" }
		// compiles with 0 diagnostics and returns nil from SuggestedImportsInSpan.
		validLocalWireSrc := `edition = "2024";
package outer.inner;

import "outer_local.proto";
import "wire_host.proto";

export message ValidUse {
  option (wire_opt) = {
    [SecretExt]: { hidden: "ok" }
  };
}
`
		wsValidWire, validBaseFiles, validBaseDesc := buildTierWorkspace(
			tr,
			validLocalWireSrc,
			map[string][]byte{"wire_host.proto": wireHostProto},
			map[string][]byte{
				"outer_local.proto": outerLocalProto,
				"inner_pub.proto":   innerPubProto,
			},
			localBothDesc,
		)
		snapValidWire := wsValidWire.Snapshot()
		if gotValid, err := snapValidWire.SuggestedImportsInSpan("main.proto", span.Span{Start: 0, End: len(validLocalWireSrc)}); err != nil || gotValid != nil {
			t.Fatalf("%s valid local MessageSet SuggestedImportsInSpan = (%v, %v), want nil", tierName(tr), gotValid, err)
		}
		validCompileFiles := make(map[string][]byte, len(validBaseFiles))
		for k, v := range validBaseFiles {
			validCompileFiles[k] = v
		}
		validCompileFiles["main.proto"] = []byte(validLocalWireSrc)
		validRes, validErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(validCompileFiles),
			Descriptors:            validBaseDesc,
			IncludeStandardImports: true,
		})
		if validErr != nil || len(validRes.Diagnostics()) != 0 {
			t.Fatalf("%s valid local MessageSet Compile = (%v, %v)", tierName(tr), validErr, validRes.Diagnostics())
		}

		// PlanImportEdit + ApplyEdits + compile.Compile yields 0 diagnostics once inner_pub.proto is imported.
		mainCompileSrc := `edition = "2024";
package outer.inner;

import "outer_local.proto";
import "wire_host.proto";

export message Use {
  option (wire_opt) = {
    [NonWireMsg]: { tag: "ok" }
  };
  outer.PublicHeader header = 1;
  Secret s = 2;
  SecretEnum e = 3;
}
`
		wsCompile, compileBaseFiles, compileBaseDesc := buildTierWorkspace(
			tr,
			mainCompileSrc,
			map[string][]byte{"wire_host.proto": wireHostProto},
			map[string][]byte{
				"outer_local.proto": outerLocalProto,
				"inner_pub.proto":   innerPubProto,
			},
			localBothDesc,
		)
		snapCompile := wsCompile.Snapshot()
		impEdit, already, okImp, pErr := snapCompile.PlanImportEdit("main.proto", "inner_pub.proto")
		if pErr != nil || !okImp || already {
			t.Fatalf("%s PlanImportEdit(inner_pub.proto) = (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
		}
		splicedLocal, aErr := ApplyEdits([]byte(mainCompileSrc), []TextEdit{impEdit})
		if aErr != nil {
			t.Fatalf("%s ApplyEdits(inner_pub.proto): %v", tierName(tr), aErr)
		}
		compileLocal := make(map[string][]byte, len(compileBaseFiles))
		for k, v := range compileBaseFiles {
			compileLocal[k] = v
		}
		compileLocal["main.proto"] = splicedLocal
		cRes, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileLocal),
			Descriptors:            compileBaseDesc,
			IncludeStandardImports: true,
		})
		if cErr != nil || len(cRes.Diagnostics()) != 0 {
			t.Fatalf("%s spliced Secret + [SecretExt] Compile = (err=%v, diags=%v)\n%s", tierName(tr), cErr, cRes.Diagnostics(), string(splicedLocal))
		}
		_ = localFiles
		_ = localDesc

		// Paired control when no unimported inner_pub.proto exists.
		wsNoInnerLocal, _, _ := buildTierWorkspace(
			tr,
			mainCompileSrc,
			map[string][]byte{"wire_host.proto": wireHostProto},
			map[string][]byte{"outer_local.proto": outerLocalProto},
			localOuterOnlyDesc,
		)
		snapNoInnerLocal := wsNoInnerLocal.Snapshot()
		for _, off := range []int{
			strings.Index(mainCompileSrc, "Secret s = 2") + 2,
			strings.Index(mainCompileSrc, "SecretEnum e = 3") + 2,
			strings.Index(mainCompileSrc, "[NonWireMsg]"),
			strings.Index(mainCompileSrc, "[NonWireMsg]") + 3,
		} {
			if got, err := snapNoInnerLocal.SuggestedImports("main.proto", off); err != nil || got != nil {
				t.Fatalf("%s no-inner SuggestedImports(@%d) = (%v, %v), want nil", tierName(tr), off, got, err)
			}
		}
		if gotSpan, err := snapNoInnerLocal.SuggestedImportsInSpan("main.proto", span.Span{Start: 0, End: len(mainCompileSrc)}); err != nil || gotSpan != nil {
			t.Fatalf("%s no-inner SuggestedImportsInSpan(full) = (%v, %v), want nil", tierName(tr), gotSpan, err)
		}
	}
}
