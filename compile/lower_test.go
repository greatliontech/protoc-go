package compile

import (
	"errors"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestLowerGroupsMapsProto3OptionalsJSONNamesAndDefaults(t *testing.T) {
	t.Parallel()

	// 1. Proto2 groups (message + extend + oneof), defaults (hex/octal/float/bytes/enum), and MapEntry lowering.
	p2Src := []byte(`syntax = "proto2";
package demo;

enum Color {
  RED = 1;
  GREEN = 2;
}

enum ZeroColor {
  ZERO = 0;
  ONE = 1;
}

message Holder {
  optional group SearchResult = 1 {
    required string url = 1 [default = "https://example.com"];
    optional int32 score = 2 [default = -0x10];
    optional double ratio = 3 [default = 0.1234567890123456];
    optional bytes raw = 4 [default = "\x00\xffA\n"];
    optional Color color = 5 [default = GREEN];
  }
  oneof choice {
    group InnerChoice = 2 {
      optional bool ok = 1 [default = true];
    }
  }
  map<string, ZeroColor> tags_1a = 3;
  extensions 100 to 200;
  reserved 10 to 20, 50;
  reserved "legacy_name";
}

extend Holder {
  optional group ExtGroup = 100 {
    optional uint32 count = 1 [default = 077];
  }
}
`)
	res, err := Compile([]string{"demo.proto"}, Options{
		Resolver:               source.MustNewMap(map[string][]byte{"demo.proto": p2Src}),
		IncludeStandardImports: true,
		IncludeImports:         false,
	})
	if err != nil {
		t.Fatalf("Compile(demo.proto) error: %v", err)
	}
	cf, ok := res.FileByPath("demo.proto")
	if !ok || cf.Descriptor() == nil {
		t.Fatalf("missing demo.proto CompiledFile/Descriptor")
	}
	fdp := cf.SourceProto()
	if fdp.Syntax != nil {
		t.Fatalf("Proto2 FileDescriptorProto.Syntax = %q, want nil", fdp.GetSyntax())
	}
	holder := fdp.GetMessageType()[0]
	if holder.GetField()[0].GetName() != "searchresult" || holder.GetField()[0].GetType() != descriptorpb.FieldDescriptorProto_TYPE_GROUP || holder.GetField()[0].GetTypeName() != ".demo.Holder.SearchResult" {
		t.Fatalf("group lowering mismatch: %+v", holder.GetField()[0])
	}
	// Check `a_1a` -> `Tags1aEntry` PascalCase digit rule!
	foundEntry := false
	for _, nm := range holder.GetNestedType() {
		if nm.GetName() == "Tags1aEntry" && nm.GetOptions().GetMapEntry() {
			foundEntry = true
		}
	}
	if !foundEntry {
		t.Fatalf("expected synthetic Tags1aEntry nested message on Holder, got %+v", holder.GetNestedType())
	}

	// Check canonicalized defaults on SearchResult.
	sr := holder.GetNestedType()[0]
	if sr.GetField()[1].GetDefaultValue() != "-16" {
		t.Fatalf("hex int32 default = %q, want \"-16\"", sr.GetField()[1].GetDefaultValue())
	}
	if sr.GetField()[2].GetDefaultValue() != "0.12345678901234559" {
		t.Fatalf("double 17-digit fallback default = %q, want \"0.12345678901234559\"", sr.GetField()[2].GetDefaultValue())
	}
	if sr.GetField()[3].GetDefaultValue() != `\000\377A\n` {
		t.Fatalf("bytes C-escaped default = %q, want %q", sr.GetField()[3].GetDefaultValue(), `\000\377A\n`)
	}
	if fdp.GetExtension()[0].GetName() != "extgroup" || fdp.GetMessageType()[1].GetName() != "ExtGroup" {
		t.Fatalf("top-level extend group lowering mismatch")
	}

	// 2. Proto3 synthetic `_<name>` oneof placement AFTER real oneofs + `"X"` collision disambiguation!
	p3Src := []byte(`syntax = "proto3";
package p3;
message Item {
  optional int32 opt_a = 1;
  oneof real_oneof {
    string s = 2;
  }
  optional string opt_b = 3;
  optional int32 _lead = 4;
  optional int32 clash = 5;
  int32 _clash = 6;
  optional int32 oclash = 7;
  oneof _oclash {
    string os = 8;
  }
}
`)
	res3, err := Compile([]string{"p3.proto"}, Options{
		Resolver:               source.MustNewMap(map[string][]byte{"p3.proto": p3Src}),
		IncludeStandardImports: false,
		IncludeImports:         false,
	})
	if err != nil {
		t.Fatalf("Compile(p3.proto) error: %v", err)
	}
	item := res3.DirectFiles()[0].SourceProto().GetMessageType()[0]
	wantOneofs := []string{"real_oneof", "_oclash", "_opt_a", "_opt_b", "X_lead", "X_clash", "X_oclash"}
	if len(item.GetOneofDecl()) != len(wantOneofs) {
		t.Fatalf("proto3_optional synthetic oneof count = %d, want %d (%+v)", len(item.GetOneofDecl()), len(wantOneofs), item.GetOneofDecl())
	}
	for i, want := range wantOneofs {
		if got := item.GetOneofDecl()[i].GetName(); got != want {
			t.Fatalf("OneofDecl[%d] = %q, want %q", i, got, want)
		}
	}
}

func TestLowerValidationErrorsMatrix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		src     string
		wantSub string
	}{
		{
			name:    "reserved_impl_19000",
			src:     `syntax = "proto3"; message M { int32 x = 19000; }`,
			wantSub: "19000 through 19999",
		},
		{
			name:    "map_enum_key",
			src:     `syntax = "proto3"; enum E { E0 = 0; } message M { map<E, string> m = 1; }`,
			wantSub: "Key in map fields cannot be enum types.",
		},
		{
			name:    "map_float_key",
			src:     `syntax = "proto3"; message M { map<float, string> m = 1; }`,
			wantSub: "Key in map fields cannot be float/double, bytes or message types.",
		},
		{
			name:    "map_value_nonzero_first_enum",
			src:     `syntax = "proto2"; enum E { ONE = 1; } message M { map<string, E> m = 1; }`,
			wantSub: "Enum value in map must define 0 as the first value.",
		},
		{
			name: "direct_synthetic_map_entry_use_with_outer_hint",
			src: `syntax = "proto3";
package p;
message ItemsEntry {}
message M {
  map<string, int32> items = 1;
  ItemsEntry bad = 2;
}`,
			wantSub: `Maybe you meant ".p.ItemsEntry"?`,
		},
		{
			name: "map_entry_collision_with_nested_message",
			src: `syntax = "proto3";
message M {
  message FooEntry {}
  map<string, int32> foo = 1;
}`,
			wantSub: "Expanded map entry type FooEntry conflicts with an existing nested message type.",
		},
		{
			name: "map_entry_collision_map_before_nested_message",
			src: `syntax = "proto3";
message M {
  map<string, int32> foo = 1;
  message FooEntry {}
}`,
			wantSub: "Expanded map entry type FooEntry conflicts with an existing nested message type.",
		},
		{
			name: "map_entry_collision_map_before_field",
			src: `syntax = "proto3";
message M {
  map<string, int32> foo = 1;
  int32 FooEntry = 2;
}`,
			wantSub: "Expanded map entry type FooEntry conflicts with an existing field.",
		},
		{
			name:    "proto3_nonzero_first_enum_value",
			src:     `syntax = "proto3"; enum E { ONE = 1; }`,
			wantSub: "The first enum value must be zero for open enums.",
		},
		{
			name:    "message_reserved_half_open_vs_enum_inclusive",
			src:     `syntax = "proto3"; enum E { E0 = 0; E5 = -5; reserved -10 to -5; }`,
			wantSub: `uses reserved number -5`,
		},
		{
			name:    "custom_bracketed_json_name_forbidden",
			src:     `syntax = "proto3"; message M { int32 x = 1 [json_name = "[ext]"]; }`,
			wantSub: "JSON names may not start with '[' and end with ']'",
		},
		{
			name: "extension_custom_json_name_forbidden",
			src: `syntax = "proto2";
message M { extensions 10 to 20; }
extend M { optional int32 ext_field = 10 [json_name = "custom"]; }`,
			wantSub: "option json_name is not allowed on extension fields",
		},
		{
			name: "rpc_method_self_shadowing_unrestricted_lookup",
			src: `syntax = "proto3";
package p;
message Foo {}
message Bar {}
service S {
  rpc Foo(Foo) returns (Bar);
}`,
			wantSub: `"Foo" is not a message type.`,
		},
		{
			name: "proto3_non_option_extend_forbidden",
			src: `syntax = "proto3";
import "google/protobuf/descriptor.proto";
message Target {}
extend Target { int32 x = 1; }`,
			wantSub: "Extensions in proto3 are only allowed for defining options.",
		},
	}

	for _, tc := range cases {
		_, err := Compile([]string{"test.proto"}, Options{
			Resolver:               source.MustNewMap(map[string][]byte{"test.proto": []byte(tc.src)}),
			IncludeStandardImports: true,
		})
		if err == nil {
			t.Errorf("%s: Compile succeeded, want error containing %q", tc.name, tc.wantSub)
			continue
		}
		var compErr *Error
		if !errors.As(err, &compErr) || !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("%s: got error %v, want substring %q", tc.name, err, tc.wantSub)
		}
	}

	// Verify 31 nested messages succeed, while a synthetic MapEntry at depth 32 inside M31 fails!
	var b31 strings.Builder
	b31.WriteString("syntax = \"proto3\";\n")
	for i := 1; i <= 31; i++ {
		b31.WriteString("message M {\n")
	}
	for i := 1; i <= 31; i++ {
		b31.WriteString("}\n")
	}
	if _, err := Compile([]string{"d31.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{"d31.proto": []byte(b31.String())}),
	}); err != nil {
		t.Fatalf("31 nested messages should succeed: %v", err)
	}

	var b32Map strings.Builder
	b32Map.WriteString("syntax = \"proto3\";\n")
	for i := 1; i <= 31; i++ {
		b32Map.WriteString("message M {\n")
	}
	b32Map.WriteString("map<string, int32> too_deep = 1;\n")
	for i := 1; i <= 31; i++ {
		b32Map.WriteString("}\n")
	}
	if _, err := Compile([]string{"d32.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{"d32.proto": []byte(b32Map.String())}),
	}); err == nil || !strings.Contains(err.Error(), "Reached maximum recursion limit for nested messages.") {
		t.Fatalf("MapEntry at depth 32 = %v, want recursion limit error", err)
	}

	// Verify error-recovered `2147483647` range and overflowed field tag neither wrap End to negative nor emit bogus secondary <= 0 errors!
	partOverflow, err := Compile([]string{"ovf.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"ovf.proto": []byte(`syntax = "proto2"; message M { reserved 10 to 2147483647; optional int32 x = 9999999999; }`),
		}),
		Partial: true,
	})
	if err != nil {
		t.Fatalf("Partial overflow compile returned error: %v", err)
	}
	rr := partOverflow.DirectFiles()[0].SourceProto().GetMessageType()[0].GetReservedRange()[0]
	if rr.GetEnd() < 0 {
		t.Fatalf("ReservedRange.End wrapped negative to %d", rr.GetEnd())
	}
	for _, d := range partOverflow.Diagnostics() {
		if d.Code == CodeReservedRangeInvalid || d.Code == CodeFieldNumberRange {
			t.Fatalf("bogus secondary range/number diagnostic on syntax-overflowed literal: %v", d)
		}
	}

	// Verify diamond import (`a.proto` imports `shared.proto`, and `shared.proto` is ALSO a later direct entry) enforces 19000..19999 on `shared.proto`!
	_, diaErr := Compile([]string{"a.proto", "shared.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"shared.proto": []byte(`syntax = "proto3"; package s; message Shared { int32 reserved_impl = 19000; }`),
			"a.proto":      []byte(`syntax = "proto3"; package a; import "shared.proto"; message Use { s.Shared x = 1; }`),
		}),
	})
	if diaErr == nil || !strings.Contains(diaErr.Error(), "19000 through 19999") {
		t.Fatalf("diamond direct entry failed to enforce 19000..19999: %v", diaErr)
	}

	// Verify unresolved user-defined field type with `[default = ...]` does NOT
	// fall through to Proto2's default `TYPE_DOUBLE` (`fdp.Type == nil`).
	unresRes, err := Compile([]string{"unres.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"unres.proto": []byte(`syntax = "proto2"; message M { optional UnknownEnum e = 1 [default = FOO]; optional UnknownMsg m = 2 [default = 42]; }`),
		}),
		Partial: true,
	})
	if err != nil {
		t.Fatalf("Partial unresolved default compile returned error: %v", err)
	}
	for _, d := range unresRes.Diagnostics() {
		if d.Code == CodeDefaultInvalid {
			t.Fatalf("bogus default error emitted on unresolved field type: %v", d)
		}
	}
	unresMsg := unresRes.DirectFiles()[0].SourceProto().GetMessageType()[0]
	if unresMsg.GetField()[0].DefaultValue != nil || unresMsg.GetField()[1].DefaultValue != nil {
		t.Fatalf("unresolved field DefaultValue populated unexpectedly: %v, %v", unresMsg.GetField()[0].DefaultValue, unresMsg.GetField()[1].DefaultValue)
	}

	// Verify proto3 `optional` on `extend` sets `proto3_optional: true`, braced
	// `rpc ... {}` materializes empty `MethodOptions{}`, and schema-only invalid
	// FeatureSet extensions compile as `.proto` schemas without false-positive failure.
	parityRes, err := Compile([]string{"p3_ext.proto", "invalid_feat.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"p3_ext.proto": []byte(`syntax = "proto3";
package p3;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  optional string opt_tag = 50001;
  string plain_tag = 50002;
}
message Msg {}
service Svc {
  rpc Braced(Msg) returns (Msg) {}
  rpc Semi(Msg) returns (Msg);
}
`),
			"invalid_feat.proto": []byte(`syntax = "proto2";
package pbtest;
import "google/protobuf/descriptor.proto";
message BadFeat {
  repeated int32 rep_feat = 1 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FIELD,
    edition_defaults = { edition: EDITION_2023, value: "1" }
  ];
}
extend google.protobuf.FeatureSet {
  optional BadFeat bad_feat = 9996;
}
`),
		}),
		IncludeStandardImports: true,
		RetainSourceOptions:    false,
	})
	if err != nil {
		t.Fatalf("Compile(p3_ext + invalid_feat): %v", err)
	}
	p3CF, _ := parityRes.FileByPath("p3_ext.proto")
	exts := p3CF.SourceProto().GetExtension()
	if !exts[0].GetProto3Optional() || exts[1].Proto3Optional != nil {
		t.Fatalf("proto3 extend optional flags = (%v, %v), want (true, nil)", exts[0].Proto3Optional, exts[1].Proto3Optional)
	}
	for _, fdp := range []*descriptorpb.FileDescriptorProto{p3CF.SourceProto(), p3CF.RuntimeProto()} {
		meths := fdp.GetService()[0].GetMethod()
		if meths[0].Options == nil || meths[1].Options != nil {
			t.Fatalf("MethodOptions presence = (%v, %v), want (non-nil empty, nil)", meths[0].Options, meths[1].Options)
		}
	}
}

func TestInt32RangeIndexWideRangeParity(t *testing.T) {
	t.Parallel()

	// Build a wide range covering [1, 536870911] plus 2000 disjoint ranges and
	// verify exact overlap parity against a brute-force reference oracle.
	items := make([]indexedRange, 0, 2001)
	items = append(items, indexedRange{lo: 1, hi: maxNormalFieldNumber, origIdx: 0})
	for i := int32(1); i <= 2000; i++ {
		lo := i * 10
		items = append(items, indexedRange{lo: lo, hi: lo + 3, origIdx: int(i)})
	}
	idx := buildInt32RangeIndex(append([]indexedRange(nil), items...))

	for _, q := range []struct {
		lo, hi     int32
		maxOrigIdx int
	}{
		{lo: 50, hi: 53, maxOrigIdx: 5},
		{lo: 50, hi: 53, maxOrigIdx: -1},
		{lo: 55, hi: 58, maxOrigIdx: -1},
		{lo: 20000, hi: 20003, maxOrigIdx: 2000},
		{lo: 25000, hi: 25000, maxOrigIdx: -1},
	} {
		got := idx.overlaps(q.lo, q.hi, q.maxOrigIdx)
		var want []indexedRange
		for _, it := range items {
			if it.lo <= q.hi && it.hi >= q.lo && (q.maxOrigIdx < 0 || it.origIdx < q.maxOrigIdx) {
				want = append(want, it)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("overlaps(%+v) len=%d, want %d", q, len(got), len(want))
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("overlaps(%+v)[%d] = %+v, want %+v", q, i, got[i], want[i])
			}
		}
	}
}
