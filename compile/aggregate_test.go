package compile

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/source"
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
	if err := proto.Unmarshal(anyBytes, holderMsg); err != nil {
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
		name    string
		body    string
		wantSub string
	}{
		{
			name:    "duplicate_singular_field_in_aggregate",
			body:    `single: 1, single: 2`,
			wantSub: `Non-repeated field "single" is specified multiple times.`,
		},
		{
			name:    "duplicate_oneof_members_in_aggregate",
			body:    `c1: 1, c2: "two"`,
			wantSub: `another member of oneof "choice"`,
		},
		{
			name:    "hex_int_forbidden_for_double_in_aggregate",
			body:    `dbl: 0x10`,
			wantSub: `Invalid double value for field "dbl".`,
		},
		{
			name:    "octal_int_forbidden_for_double_in_aggregate",
			body:    `dbl: 077`,
			wantSub: `Invalid double value for field "dbl".`,
		},
		{
			name:    "unknown_numeric_value_for_closed_enum",
			body:    `ce: 99`,
			wantSub: `Unknown enumeration value of 99 for closed field "ce".`,
		},
		{
			name:    "unknown_field_name_rejected",
			body:    `no_such_field: 1`,
			wantSub: `has no field named "no_such_field"`,
		},
		{
			name:    "singular_field_initialized_with_list_rejected",
			body:    `single: [1, 2]`,
			wantSub: `cannot be initialized with a list`,
		},
		{
			name:    "invalid_any_domain_prefix_rejected",
			body:    `any_val: { [example.com/agg.ReqPayload] { req_id: "x" } }`,
			wantSub: `Could not find type "example.com/agg.ReqPayload" stored in google.protobuf.Any.`,
		},
		{
			name:    "multi_segment_any_prefix_rejected",
			body:    `any_val: { [type.googleapis.com/sub/agg.ReqPayload] { req_id: "x" } }`,
			wantSub: `Could not find type "type.googleapis.com/sub/agg.ReqPayload" stored in google.protobuf.Any.`,
		},
		{
			name:    "missing_required_field_inside_any_payload_rejected",
			body:    `any_val: { [type.googleapis.com/agg.ReqPayload] {} }`,
			wantSub: `Message missing required fields: req_id`,
		},
		{
			name:    "duplicate_any_expansion_rejected",
			body:    `any_val: { [type.googleapis.com/agg.ReqPayload] { req_id: "1" } [type.googleprod.com/agg.ReqPayload] { req_id: "2" } }`,
			wantSub: `google.protobuf.Any value is specified multiple times.`,
		},
		{
			name:    "interior_aggregate_syntax_error_reports_shifted_line",
			body:    "\n    single 123\n  ",
			wantSub: `main.proto:6:`,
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
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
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

func TestAggregateMapLastEntryWinsAndDeterministicWireRapid(t *testing.T) {
	t.Parallel()

	mapOptSchema := []byte(`syntax = "proto3";
package mopt;
import "google/protobuf/descriptor.proto";
message MapBox {
  map<int32, string> items = 1;
}
extend google.protobuf.MessageOptions {
  MapBox box = 50000;
}
`)

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(rt, "n")
		expected := make(map[int32]string, n)
		var entries []string
		for i := range n {
			k := int32(rapid.IntRange(-5, 5).Draw(rt, fmt.Sprintf("k_%d", i)))
			v := rapid.SampledFrom([]string{"a", "bb", "ccc", "dddd"}).Draw(rt, fmt.Sprintf("v_%d", i))
			expected[k] = v
			entries = append(entries, fmt.Sprintf("{ key: %d, value: %q }", k, v))
		}

		mainSrc := fmt.Sprintf(
			"syntax = \"proto3\";\npackage app;\nimport \"mopt.proto\";\nmessage M {\n  option (mopt.box) = { items: [%s] };\n}\n",
			strings.Join(entries, ", "),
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
			rt.Fatalf("Compile failed: %v", err)
		}

		// Inspect raw unknown wire bytes directly without re-marshaling to prove
		// deterministic sorted key emission and last-entry-wins deduplication!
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

		var gotKeys []int32
		gotMap := make(map[int32]string)
		for rem := boxBytes; len(rem) > 0; {
			num, wtyp, tlen := protowire.ConsumeTag(rem)
			vlen := protowire.ConsumeFieldValue(num, wtyp, rem[tlen:])
			if num == 1 && wtyp == protowire.BytesType {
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
			}
			rem = rem[tlen+vlen:]
		}

		if !slices.IsSorted(gotKeys) || len(gotKeys) != len(expected) {
			rt.Fatalf("gotKeys = %v, want strictly sorted unique keys matching %v", gotKeys, expected)
		}
		for k, wantV := range expected {
			if gotMap[k] != wantV {
				rt.Fatalf("map[%d] = %q, want last-entry-wins %q", k, gotMap[k], wantV)
			}
		}
	})
}
