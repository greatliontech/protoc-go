package compile

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"pgregory.net/rapid"
)

func TestAggregatePrototextSemanticsAnyMapsGroupsAndReservedSkip(t *testing.T) {
	t.Parallel()

	files := map[string][]byte{
		"schema.proto": []byte(`syntax = "proto2";
package agg;

import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";

enum OpenMode {
  OPEN_ZERO = 0;
}

enum ClosedMode {
  CLOSED_ONE = 1;
  CLOSED_TWO = 2;
}

message Payload {
  required string id = 1;
  optional int32 count = 2;
}

message AggOpt {
  reserved "dropped_scalar", "dropped_msg", "dropped_list";
  optional bool b1 = 1;
  optional bool b2 = 2;
  optional bool b3 = 3;
  optional double inf_dbl = 4;
  optional ClosedMode cm = 5;
  optional group SubGroup = 6 {
    required string name = 1;
  }
  map<int32, string> labels = 7;
  optional google.protobuf.Any detail = 8;
  oneof pick {
    int32 pick_a = 9;
    string pick_b = 10;
  }
  extensions 100 to 199;
}

extend AggOpt {
  optional string ext_tag = 100;
}

extend google.protobuf.MessageOptions {
  optional AggOpt opt = 50000;
}
`),
		"valid.proto": []byte(`edition = "2024";
package consumer;

import "schema.proto";

export enum OpenStatus {
  OPEN_STATUS_ZERO = 0;
}

export message OpenHolder {
  OpenStatus st = 1;
}

export message ValidTarget {
  option (agg.opt) = {
    dropped_scalar: 999
    dropped_msg { anything: "ignored" }
    dropped_list: [1, 2, 3]
    b1: 1
    b2: True
    b3: f
    inf_dbl: -Infinity
    cm: 2
    SubGroup <
      name: "capitalized-group-accepted"
    >
    labels: [
      { key: 2, value: "two" },
      { key: 1, value: "first" },
      { key: 2, value: "two-overwritten" }
    ]
    [agg.ext_tag]: "resolved-from-AggOpt-scope"
    detail {
      [type.googleapis.com/consumer.OpenHolder] {
        st: 777
      }
    }
    pick_a: 42
  };
  string id = 1;
}
`),
	}

	res, err := Compile([]string{"valid.proto"}, Options{
		Resolver:               source.MustNewMap(files),
		IncludeStandardImports: true,
		IncludeImports:         true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("Compile(valid.proto) unexpected error: %v", err)
	}
	if res.HasErrors() {
		t.Fatalf("unexpected diagnostics: %v", res.Diagnostics())
	}

	// Verify ReferencedSymbols on valid.proto does NOT include unimported schema-internal
	// enum value agg.CLOSED_TWO resolved via AggOpt.cm's EnumDescriptor!
	validCF := res.DirectFiles()[0]
	if slices.Contains(validCF.ReferencedSymbols(), protoreflect.FullName("agg.CLOSED_TWO")) {
		t.Fatalf("ReferencedSymbols leaked schema-subfield enum value agg.CLOSED_TWO: %v", validCF.ReferencedSymbols())
	}

	// Verify raw wire bytes of ValidTarget's MessageOptions serialize map entries in
	// deterministic sorted key order (key=1 before key=2) WITHOUT test-side re-marshaling!
	rawUnknown := validCF.SourceProto().GetMessageType()[1].GetOptions().ProtoReflect().GetUnknown()
	var optPayload []byte
	for rem := rawUnknown; len(rem) > 0; {
		num, wtyp, tlen := protowire.ConsumeTag(rem)
		vlen := protowire.ConsumeFieldValue(num, wtyp, rem[tlen:])
		if num == 50000 && wtyp == protowire.BytesType {
			b, _ := protowire.ConsumeBytes(rem[tlen:])
			optPayload = b
			break
		}
		rem = rem[tlen+vlen:]
	}
	var rawMapKeys []int32
	for rem := optPayload; len(rem) > 0; {
		num, wtyp, tlen := protowire.ConsumeTag(rem)
		vlen := protowire.ConsumeFieldValue(num, wtyp, rem[tlen:])
		if num == 7 && wtyp == protowire.BytesType {
			entryBytes, _ := protowire.ConsumeBytes(rem[tlen:])
			for erem := entryBytes; len(erem) > 0; {
				enum, ewtyp, etlen := protowire.ConsumeTag(erem)
				evlen := protowire.ConsumeFieldValue(enum, ewtyp, erem[etlen:])
				if enum == 1 && ewtyp == protowire.VarintType {
					kv, _ := protowire.ConsumeVarint(erem[etlen:])
					rawMapKeys = append(rawMapKeys, int32(kv))
				}
				erem = erem[etlen+evlen:]
			}
		}
		rem = rem[tlen+vlen:]
	}
	if !slices.Equal(rawMapKeys, []int32{1, 2}) {
		t.Fatalf("raw map wire keys = %v, want deterministic [1 2] with duplicate key overwritten", rawMapKeys)
	}

	// Hydrate MessageOptions via res.Set().Types() and verify every decoded field of (agg.opt)!
	hydratedOpts := &descriptorpb.MessageOptions{}
	optsWire, err := proto.Marshal(validCF.SourceProto().GetMessageType()[1].GetOptions())
	if err != nil {
		t.Fatalf("Marshal(ValidTarget.Options): %v", err)
	}
	if err := (proto.UnmarshalOptions{Resolver: res.Set().Types()}).Unmarshal(optsWire, hydratedOpts); err != nil {
		t.Fatalf("Unmarshal(ValidTarget.Options): %v", err)
	}
	optExt, err := res.Set().Types().FindExtensionByName("agg.opt")
	if err != nil {
		t.Fatalf("FindExtensionByName(agg.opt): %v", err)
	}
	aggMsg := hydratedOpts.ProtoReflect().Get(optExt.TypeDescriptor()).Message()
	aggMD := aggMsg.Descriptor()
	if !aggMsg.Get(aggMD.Fields().ByName("b1")).Bool() ||
		!aggMsg.Get(aggMD.Fields().ByName("b2")).Bool() ||
		aggMsg.Get(aggMD.Fields().ByName("b3")).Bool() {
		t.Fatalf("unexpected boolean fields in (agg.opt): %v", aggMsg)
	}
	if got := aggMsg.Get(aggMD.Fields().ByName("inf_dbl")).Float(); !math.IsInf(got, -1) {
		t.Fatalf("inf_dbl = %v, want -Inf", got)
	}
	if got := aggMsg.Get(aggMD.Fields().ByName("cm")).Enum(); got != 2 {
		t.Fatalf("cm = %d, want 2", got)
	}
	sgMsg := aggMsg.Get(aggMD.Fields().ByName("subgroup")).Message()
	if got := sgMsg.Get(sgMsg.Descriptor().Fields().ByName("name")).String(); got != "capitalized-group-accepted" {
		t.Fatalf("SubGroup.name = %q, want %q", got, "capitalized-group-accepted")
	}
	labelsMap := aggMsg.Get(aggMD.Fields().ByName("labels")).Map()
	if labelsMap.Len() != 2 ||
		labelsMap.Get(protoreflect.ValueOfInt32(1).MapKey()).String() != "first" ||
		labelsMap.Get(protoreflect.ValueOfInt32(2).MapKey()).String() != "two-overwritten" {
		t.Fatalf("unexpected labels map contents: len=%d", labelsMap.Len())
	}
	extTag, err := res.Set().Types().FindExtensionByName("agg.ext_tag")
	if err != nil {
		t.Fatalf("FindExtensionByName(agg.ext_tag): %v", err)
	}
	if got := aggMsg.Get(extTag.TypeDescriptor()).String(); got != "resolved-from-AggOpt-scope" {
		t.Fatalf("[agg.ext_tag] = %q, want %q", got, "resolved-from-AggOpt-scope")
	}
	if got := aggMsg.Get(aggMD.Fields().ByName("pick_a")).Int(); got != 42 {
		t.Fatalf("pick_a = %d, want 42", got)
	}
	detailMsg := aggMsg.Get(aggMD.Fields().ByName("detail")).Message()
	if gotURL := detailMsg.Get(detailMsg.Descriptor().Fields().ByName("type_url")).String(); gotURL != "type.googleapis.com/consumer.OpenHolder" {
		t.Fatalf("detail.type_url = %q", gotURL)
	}
	anyBytes := detailMsg.Get(detailMsg.Descriptor().Fields().ByName("value")).Bytes()
	openHolderType, err := res.Set().Types().FindMessageByName("consumer.OpenHolder")
	if err != nil {
		t.Fatalf("FindMessageByName(consumer.OpenHolder): %v", err)
	}
	holderMsg := dynamicpb.NewMessage(openHolderType.Descriptor())
	if err := (proto.UnmarshalOptions{Resolver: res.Set().Types()}).Unmarshal(anyBytes, holderMsg); err != nil {
		t.Fatalf("Unmarshal(OpenHolder): %v", err)
	}
	if got := holderMsg.Get(holderMsg.Descriptor().Fields().ByName("st")).Enum(); got != 777 {
		t.Fatalf("OpenHolder.st = %d, want 777", got)
	}

	// Also verify dotted subfield assignment on a message with a required field
	// succeeds without triggering whole-message required check!
	dottedFiles := map[string][]byte{
		"schema.proto": files["schema.proto"],
		"dotted.proto": []byte(`syntax = "proto2";
package consumer;
import "schema.proto";
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  optional agg.Payload partial_payload = 50001;
}
message DottedOK {
  option (partial_payload).count = 5;
}
`),
	}
	if _, err := Compile([]string{"dotted.proto"}, Options{
		Resolver:               source.MustNewMap(dottedFiles),
		IncludeStandardImports: true,
	}); err != nil {
		t.Fatalf("dotted subfield on message with uninitialized required sibling should succeed: %v", err)
	}
}

func TestAggregateValidationErrorsAndShiftedSpans(t *testing.T) {
	t.Parallel()

	schema := []byte(`syntax = "proto2";
package agg;
import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";

enum ClosedEnum {
  C_ONE = 1;
}

message ReqPayload {
  required string req_id = 1;
}

message Opt {
  optional int32 single = 1;
  optional double dbl = 2;
  optional ClosedEnum ce = 3;
  optional google.protobuf.Any any_val = 4;
  oneof choice {
    int32 c1 = 5;
    string c2 = 6;
  }
}

extend google.protobuf.MessageOptions {
  optional Opt opt = 50000;
}
`)

	cases := []struct {
		name     string
		body     string
		wantCode diag.Code
		wantLine int
	}{
		{
			name:     "duplicate_singular_field_in_aggregate",
			body:     `single: 1, single: 2`,
			wantCode: CodeAggregateInvalid,
		},
		{
			name:     "duplicate_oneof_members_in_aggregate",
			body:     `c1: 1, c2: "two"`,
			wantCode: CodeAggregateInvalid,
		},
		{
			name:     "hex_int_forbidden_for_double_in_aggregate",
			body:     `dbl: 0x10`,
			wantCode: CodeAggregateInvalid,
		},
		{
			name:     "octal_int_forbidden_for_double_in_aggregate",
			body:     `dbl: 077`,
			wantCode: CodeAggregateInvalid,
		},
		{
			name:     "unknown_numeric_value_for_closed_enum",
			body:     `ce: 99`,
			wantCode: CodeAggregateInvalid,
		},
		{
			name:     "unknown_field_name_rejected",
			body:     `no_such_field: 1`,
			wantCode: CodeAggregateInvalid,
		},
		{
			name:     "singular_field_initialized_with_list_rejected",
			body:     `single: [1, 2]`,
			wantCode: CodeAggregateInvalid,
		},
		{
			name:     "invalid_any_domain_prefix_rejected",
			body:     `any_val: { [example.com/agg.ReqPayload] { req_id: "x" } }`,
			wantCode: CodeAnyTypeNotFound,
		},
		{
			name:     "multi_segment_any_prefix_rejected",
			body:     `any_val: { [type.googleapis.com/sub/agg.ReqPayload] { req_id: "x" } }`,
			wantCode: CodeAnyTypeNotFound,
		},
		{
			name:     "missing_required_field_inside_any_payload_rejected",
			body:     `any_val: { [type.googleapis.com/agg.ReqPayload] {} }`,
			wantCode: CodeRequiredUninitialized,
		},
		{
			name:     "duplicate_any_expansion_rejected",
			body:     `any_val: { [type.googleapis.com/agg.ReqPayload] { req_id: "1" } [type.googleprod.com/agg.ReqPayload] { req_id: "2" } }`,
			wantCode: CodeAggregateInvalid,
		},
		{
			name:     "interior_aggregate_syntax_error_reports_shifted_line",
			body:     "\n    single 123\n  ",
			wantCode: syntax.CodeAggregateSyntax,
			wantLine: 6,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mainSrc := "syntax = \"proto2\";\npackage main;\nimport \"schema.proto\";\nmessage M {\n  option (agg.opt) = {" + tc.body + "};\n}\n"
			_, err := Compile([]string{"main.proto"}, Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"schema.proto": schema,
					"main.proto":   []byte(mainSrc),
				}),
				IncludeStandardImports: true,
			})
			matched := requireCompileErrorDiag(t, err, tc.wantCode, "main.proto")
			if tc.wantLine > 0 {
				lineIdx := span.NewLineIndex([]byte(mainSrc))
				pos, ok := lineIdx.OffsetToPos(matched[0].Span.Start)
				if !ok || pos.Line+1 != tc.wantLine {
					t.Fatalf("diagnostic 1-based start line = %d (ok=%v, span=%v), want %d", pos.Line+1, ok, matched[0].Span, tc.wantLine)
				}
			}
		})
	}

	// Partial mode resilience on unclosed/malformed aggregate option literal.
	partialRes, err := Compile([]string{"broken.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"schema.proto": schema,
			"broken.proto": []byte("syntax = \"proto2\";\npackage main;\nimport \"schema.proto\";\nmessage M {\n  option (agg.opt) = { single 999 ;\n  optional int32 ok = 1;\n}\n"),
		}),
		IncludeStandardImports: true,
		IncludeSourceInfo:      true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile returned error: %v", err)
	}
	if !partialRes.HasErrors() || len(partialRes.DirectFiles()) != 1 {
		t.Fatalf("expected Partial diagnostics and 1 direct file")
	}
}

type aggMapEntrySpec struct {
	key      int32
	val      string
	useAngle bool
}

type aggNamedEntrySpec struct {
	key      string
	val      aggNodeSpec
	useAngle bool
}

type aggNodeSpec struct {
	tag      int32
	items    []aggMapEntrySpec
	children []aggNodeSpec
	named    []aggNamedEntrySpec
	useAngle bool
}

func (n aggNodeSpec) format(isRoot bool) string {
	openCh, closeCh := "{", "}"
	if !isRoot && n.useAngle {
		openCh, closeCh = "<", ">"
	}
	var parts []string
	parts = append(parts, fmt.Sprintf("tag: %d", n.tag))
	if len(n.items) > 0 {
		entries := make([]string, 0, len(n.items))
		for _, e := range n.items {
			eo, ec := "{", "}"
			if e.useAngle {
				eo, ec = "<", ">"
			}
			entries = append(entries, fmt.Sprintf("%s key: %d, value: %q %s", eo, e.key, e.val, ec))
		}
		parts = append(parts, "items: ["+strings.Join(entries, ", ")+"]")
	}
	if len(n.children) > 0 {
		chParts := make([]string, 0, len(n.children))
		for _, ch := range n.children {
			chParts = append(chParts, ch.format(false))
		}
		parts = append(parts, "children: ["+strings.Join(chParts, ", ")+"]")
	}
	if len(n.named) > 0 {
		nmParts := make([]string, 0, len(n.named))
		for _, ne := range n.named {
			eo, ec := "{", "}"
			if ne.useAngle {
				eo, ec = "<", ">"
			}
			nmParts = append(nmParts, fmt.Sprintf("%s key: %q, value: %s %s", eo, ne.key, ne.val.format(false), ec))
		}
		parts = append(parts, "named: ["+strings.Join(nmParts, ", ")+"]")
	}
	return openCh + " " + strings.Join(parts, ", ") + " " + closeCh
}

func aggNodeSpecGen(depth, maxDepth int) *rapid.Generator[aggNodeSpec] {
	entryGen := rapid.Custom(func(rt *rapid.T) aggMapEntrySpec {
		return aggMapEntrySpec{
			key:      rapid.Int32Range(-5, 5).Draw(rt, "key"),
			val:      rapid.SampledFrom([]string{"a", "bb", "ccc", "dddd"}).Draw(rt, "val"),
			useAngle: rapid.Bool().Draw(rt, "entry_angle"),
		}
	})
	if depth >= maxDepth {
		return rapid.Custom(func(rt *rapid.T) aggNodeSpec {
			return aggNodeSpec{
				tag:      rapid.Int32Range(-20, 20).Draw(rt, "leaf_tag"),
				items:    rapid.SliceOfN(entryGen, 1, 5).Draw(rt, "leaf_items"),
				useAngle: rapid.Bool().Draw(rt, "leaf_angle"),
			}
		})
	}
	childGen := rapid.Deferred(func() *rapid.Generator[aggNodeSpec] {
		return aggNodeSpecGen(depth+1, maxDepth)
	})
	namedGen := rapid.Custom(func(rt *rapid.T) aggNamedEntrySpec {
		return aggNamedEntrySpec{
			key:      rapid.SampledFrom([]string{"k1", "k2", "k3", "k4"}).Draw(rt, "named_key"),
			val:      childGen.Draw(rt, "named_val"),
			useAngle: rapid.Bool().Draw(rt, "named_angle"),
		}
	})
	return rapid.Custom(func(rt *rapid.T) aggNodeSpec {
		return aggNodeSpec{
			tag:      rapid.Int32Range(-20, 20).Draw(rt, "tag"),
			items:    rapid.SliceOfN(entryGen, 1, 6).Draw(rt, "items"),
			children: rapid.SliceOfN(childGen, 0, 2).Draw(rt, "children"),
			named:    rapid.SliceOfN(namedGen, 0, 3).Draw(rt, "named"),
			useAngle: rapid.Bool().Draw(rt, "node_angle"),
		}
	})
}

func verifyAggNodeWire(rt *rapid.T, raw []byte, spec aggNodeSpec) {
	rt.Helper()
	var gotTag int32
	var gotKeys []int32
	gotMap := make(map[int32]string)
	var gotChildren [][]byte
	var gotNamedKeys []string
	gotNamed := make(map[string][]byte)

	for rem := raw; len(rem) > 0; {
		num, wtyp, tlen := protowire.ConsumeTag(rem)
		vlen := protowire.ConsumeFieldValue(num, wtyp, rem[tlen:])
		switch {
		case num == 1 && wtyp == protowire.VarintType:
			v, _ := protowire.ConsumeVarint(rem[tlen:])
			gotTag = int32(v)
		case num == 2 && wtyp == protowire.BytesType:
			eb, _ := protowire.ConsumeBytes(rem[tlen:])
			var ek int32
			var ev string
			for erem := eb; len(erem) > 0; {
				enum, ewtyp, etlen := protowire.ConsumeTag(erem)
				evlen := protowire.ConsumeFieldValue(enum, ewtyp, erem[etlen:])
				if enum == 1 && ewtyp == protowire.VarintType {
					kv, _ := protowire.ConsumeVarint(erem[etlen:])
					ek = int32(kv)
				} else if enum == 2 && ewtyp == protowire.BytesType {
					sb, _ := protowire.ConsumeBytes(erem[etlen:])
					ev = string(sb)
				}
				erem = erem[etlen+evlen:]
			}
			gotKeys = append(gotKeys, ek)
			gotMap[ek] = ev
		case num == 3 && wtyp == protowire.BytesType:
			cb, _ := protowire.ConsumeBytes(rem[tlen:])
			gotChildren = append(gotChildren, cb)
		case num == 4 && wtyp == protowire.BytesType:
			eb, _ := protowire.ConsumeBytes(rem[tlen:])
			var nk string
			var nv []byte
			for erem := eb; len(erem) > 0; {
				enum, ewtyp, etlen := protowire.ConsumeTag(erem)
				evlen := protowire.ConsumeFieldValue(enum, ewtyp, erem[etlen:])
				if enum == 1 && ewtyp == protowire.BytesType {
					sb, _ := protowire.ConsumeBytes(erem[etlen:])
					nk = string(sb)
				} else if enum == 2 && ewtyp == protowire.BytesType {
					vb, _ := protowire.ConsumeBytes(erem[etlen:])
					nv = vb
				}
				erem = erem[etlen+evlen:]
			}
			gotNamedKeys = append(gotNamedKeys, nk)
			gotNamed[nk] = nv
		}
		rem = rem[tlen+vlen:]
	}

	if gotTag != spec.tag {
		rt.Fatalf("gotTag = %d, want %d", gotTag, spec.tag)
	}

	wantItems := make(map[int32]string, len(spec.items))
	for _, e := range spec.items {
		wantItems[e.key] = e.val
	}
	if !slices.IsSorted(gotKeys) || len(gotKeys) != len(wantItems) {
		rt.Fatalf("gotKeys = %v, want strictly sorted unique keys matching %v", gotKeys, wantItems)
	}
	for k, wantV := range wantItems {
		if gotMap[k] != wantV {
			rt.Fatalf("items[%d] = %q, want last-entry-wins %q", k, gotMap[k], wantV)
		}
	}

	if len(gotChildren) != len(spec.children) {
		rt.Fatalf("children len = %d, want %d", len(gotChildren), len(spec.children))
	}
	for i, chSpec := range spec.children {
		verifyAggNodeWire(rt, gotChildren[i], chSpec)
	}

	wantNamed := make(map[string]aggNodeSpec, len(spec.named))
	for _, ne := range spec.named {
		wantNamed[ne.key] = ne.val
	}
	if !slices.IsSorted(gotNamedKeys) || len(gotNamedKeys) != len(wantNamed) {
		rt.Fatalf("gotNamedKeys = %v, want strictly sorted unique keys matching %d entries", gotNamedKeys, len(wantNamed))
	}
	for k, wantSpec := range wantNamed {
		verifyAggNodeWire(rt, gotNamed[k], wantSpec)
	}
}

func TestAggregateMapLastEntryWinsAndDeterministicWireRapid(t *testing.T) {
	t.Parallel()

	mapOptSchema := []byte(`syntax = "proto3";
package mopt;
import "google/protobuf/descriptor.proto";
message AggNode {
  int32 tag = 1;
  map<int32, string> items = 2;
  repeated AggNode children = 3;
  map<string, AggNode> named = 4;
}
extend google.protobuf.MessageOptions {
  AggNode box = 50000;
}
`)

	rootGen := aggNodeSpecGen(0, 2)

	rapid.Check(t, func(rt *rapid.T) {
		rootSpec := rootGen.Draw(rt, "root_agg")
		mainSrc := fmt.Sprintf(
			"syntax = \"proto3\";\npackage app;\nimport \"mopt.proto\";\nmessage M {\n  option (mopt.box) = %s;\n}\n",
			rootSpec.format(true),
		)
		res, err := Compile([]string{"main.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"mopt.proto": mapOptSchema,
				"main.proto": []byte(mainSrc),
			}),
			IncludeStandardImports: true,
			RetainSourceOptions:    true,
		})
		if err != nil {
			rt.Fatalf("Compile failed: %v\n%s", err, mainSrc)
		}

		// Inspect raw unknown wire bytes directly without re-marshaling to prove
		// deterministic sorted key emission and last-entry-wins deduplication at all depths.
		rawUnknown := res.DirectFiles()[0].SourceProto().GetMessageType()[0].GetOptions().ProtoReflect().GetUnknown()
		var boxBytes []byte
		for rem := rawUnknown; len(rem) > 0; {
			num, wtyp, tlen := protowire.ConsumeTag(rem)
			vlen := protowire.ConsumeFieldValue(num, wtyp, rem[tlen:])
			if num == 50000 && wtyp == protowire.BytesType {
				boxBytes, _ = protowire.ConsumeBytes(rem[tlen:])
				break
			}
			rem = rem[tlen+vlen:]
		}
		verifyAggNodeWire(rt, boxBytes, rootSpec)
	})
}
