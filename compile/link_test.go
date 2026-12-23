package compile

import (
	"errors"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestLowerValidationErrorsMatrix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		src          string
		wantCode     diag.Code
		wantSpanText string
	}{
		{
			name:         "reserved_impl_19000",
			src:          `syntax = "proto3"; message M { int32 x = 19000; }`,
			wantCode:     CodeFieldNumberReservedImpl,
			wantSpanText: "19000",
		},
		{
			name:         "map_enum_key",
			src:          `syntax = "proto3"; enum E { E0 = 0; } message M { map<E, string> m = 1; }`,
			wantCode:     CodeMapKeyInvalid,
			wantSpanText: "E",
		},
		{
			name:         "map_float_key",
			src:          `syntax = "proto3"; message M { map<float, string> m = 1; }`,
			wantCode:     CodeMapKeyInvalid,
			wantSpanText: "float",
		},
		{
			name:         "map_value_nonzero_first_enum",
			src:          `syntax = "proto2"; enum E { ONE = 1; } message M { map<string, E> m = 1; }`,
			wantCode:     CodeMapEnumZero,
			wantSpanText: "E",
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
			wantCode:     CodeMapEntryDirectUse,
			wantSpanText: "ItemsEntry",
		},
		{
			name: "map_entry_collision_with_nested_message",
			src: `syntax = "proto3";
message M {
  message FooEntry {}
  map<string, int32> foo = 1;
}`,
			wantCode: CodeMapEntryConflict,
		},
		{
			name: "map_entry_collision_map_before_nested_message",
			src: `syntax = "proto3";
message M {
  map<string, int32> foo = 1;
  message FooEntry {}
}`,
			wantCode: CodeMapEntryConflict,
		},
		{
			name: "map_entry_collision_map_before_field",
			src: `syntax = "proto3";
message M {
  map<string, int32> foo = 1;
  int32 FooEntry = 2;
}`,
			wantCode: CodeMapEntryConflict,
		},
		{
			name:         "proto3_nonzero_first_enum_value",
			src:          `syntax = "proto3"; enum E { ONE = 1; }`,
			wantCode:     CodeEnumFirstZero,
			wantSpanText: "1",
		},
		{
			name:         "message_reserved_half_open_vs_enum_inclusive",
			src:          `syntax = "proto3"; enum E { E0 = 0; E5 = -5; reserved -10 to -5; }`,
			wantCode:     CodeReservedConflict,
			wantSpanText: "-5",
		},
		{
			name:     "custom_bracketed_json_name_forbidden",
			src:      `syntax = "proto3"; message M { int32 x = 1 [json_name = "[ext]"]; }`,
			wantCode: CodeJSONNameInvalid,
		},
		{
			name: "extension_custom_json_name_forbidden",
			src: `syntax = "proto2";
message M { extensions 10 to 20; }
extend M { optional int32 ext_field = 10 [json_name = "custom"]; }`,
			wantCode: CodeJSONNameInvalid,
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
			wantCode:     CodeSymbolNotMessage,
			wantSpanText: "Foo",
		},
		{
			name: "proto3_non_option_extend_forbidden",
			src: `syntax = "proto3";
import "google/protobuf/descriptor.proto";
message Target {}
extend Target { int32 x = 1; }`,
			wantCode:     CodeProto3Restriction,
			wantSpanText: "Target",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Compile([]string{"test.proto"}, Options{
				Resolver:               source.MustNewMap(map[string][]byte{"test.proto": []byte(tc.src)}),
				IncludeStandardImports: true,
			})
			matched := requireCompileErrorDiag(t, err, tc.wantCode, "test.proto")
			if tc.wantSpanText != "" {
				dg := matched[0]
				if got := tc.src[dg.Span.Start:dg.Span.End]; got != tc.wantSpanText {
					t.Fatalf("diagnostic span text = %q (%v), want %q", got, dg.Span, tc.wantSpanText)
				}
			}
		})
	}

	// Verify 31 nested messages succeed, while a synthetic MapEntry at depth 32 inside M31 fails.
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
	_, d32Err := Compile([]string{"d32.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{"d32.proto": []byte(b32Map.String())}),
	})
	requireCompileErrorDiag(t, d32Err, CodeFieldCountLimit, "d32.proto")

	// Verify error-recovered `2147483647` range and overflowed field tag neither wrap End to negative nor emit bogus secondary <= 0 errors.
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

	// Verify diamond import (`a.proto` imports `shared.proto`, and `shared.proto` is also a later direct entry) enforces 19000..19999 on `shared.proto`.
	_, diaErr := Compile([]string{"a.proto", "shared.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"shared.proto": []byte(`syntax = "proto3"; package s; message Shared { int32 reserved_impl = 19000; }`),
			"a.proto":      []byte(`syntax = "proto3"; package a; import "shared.proto"; message Use { s.Shared x = 1; }`),
		}),
	})
	requireCompileErrorDiag(t, diaErr, CodeFieldNumberReservedImpl, "shared.proto")

	// Verify unresolved user-defined field type with `[default = ...]` does not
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

func TestReservedNameLengthBoundsAndDiagnosticSpans(t *testing.T) {
	t.Parallel()

	name65535 := strings.Repeat("a", 65535)
	name65536 := strings.Repeat("b", 65536)

	// 1. Exact 65535-byte reserved name is accepted without CodeReservedNameInvalid on both message and enum.
	okSrc := "syntax = \"proto3\";\npackage bounds;\n" +
		"message OkMsg {\n  reserved \"lead_m\", \"" + name65535 + "\";\n  int32 id = 1;\n}\n" +
		"enum OkEnum {\n  OK_ZERO = 0;\n  reserved \"lead_e\", \"" + name65535 + "\";\n}\n"
	okRes, err := Compile([]string{"ok_bounds.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{"ok_bounds.proto": []byte(okSrc)}),
	})
	if err != nil {
		t.Fatalf("65535-byte reserved names unexpectedly failed Compile: %v", err)
	}
	for _, dg := range okRes.Diagnostics() {
		if dg.Code == CodeReservedNameInvalid || dg.Code == CodeReservedConflict {
			t.Fatalf("unexpected reserved-name diagnostic on 65535-byte names: %+v", dg)
		}
	}

	// 2. 65536-byte reserved name is rejected with CodeReservedNameInvalid anchored at the offending
	// reserved-name span (not the enclosing message/enum name span or an earlier reserved name).
	for _, tc := range []struct {
		name string
		src  string
		lit  string
	}{
		{
			name: "message_65536_string_reserved",
			src:  "syntax = \"proto3\";\nmessage HostMsg {\n  reserved \"short_ok\", \"" + name65536 + "\";\n}\n",
			lit:  "\"" + name65536 + "\"",
		},
		{
			name: "enum_65536_string_reserved",
			src:  "syntax = \"proto3\";\nenum HostEnum {\n  HE_ZERO = 0;\n  reserved \"short_ok\", \"" + name65536 + "\";\n}\n",
			lit:  "\"" + name65536 + "\"",
		},
		{
			name: "editions_message_65536_ident_reserved",
			src:  "edition = \"2023\";\nmessage EdHostMsg {\n  reserved short_ok, " + name65536 + ";\n}\n",
			lit:  name65536,
		},
		{
			name: "editions_enum_65536_ident_reserved",
			src:  "edition = \"2023\";\nenum EdHostEnum {\n  EHE_ZERO = 0;\n  reserved short_ok, " + name65536 + ";\n}\n",
			lit:  name65536,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, cErr := Compile([]string{"too_long.proto"}, Options{
				Resolver: source.MustNewMap(map[string][]byte{"too_long.proto": []byte(tc.src)}),
			})
			var compErr *Error
			if !errors.As(cErr, &compErr) {
				t.Fatalf("expected *compile.Error for 65536-byte reserved name, got %v", cErr)
			}
			wantStart := strings.Index(tc.src, tc.lit)
			if wantStart < 0 {
				t.Fatalf("missing literal in test source")
			}
			wantSpan := span.Span{Start: wantStart, End: wantStart + len(tc.lit)}

			var matched int
			for _, dg := range compErr.Diagnostics() {
				if dg.Code == CodeReservedNameInvalid && dg.Severity == diag.SeverityError {
					matched++
					if dg.Span != wantSpan {
						t.Fatalf("CodeReservedNameInvalid Span = %v (%q), want offending reserved-name span %v",
							dg.Span, tc.src[dg.Span.Start:dg.Span.End], wantSpan)
					}
				}
			}
			if matched != 1 {
				t.Fatalf("CodeReservedNameInvalid count = %d, want 1 (diags=%v)", matched, compErr.Diagnostics())
			}
		})
	}

	// 3. Duplicate reserved names emit CodeReservedConflict anchored at the second duplicate's span
	// on both message and enum (for both string and Editions identifier reserved names).
	for _, tc := range []struct {
		name string
		src  string
		tok  string
	}{
		{
			name: "message_duplicate_string_reserved",
			src:  "syntax = \"proto3\";\nmessage DupMsg {\n  reserved \"unique_a\", \"dup_slot\", \"dup_slot\";\n}\n",
			tok:  "\"dup_slot\"",
		},
		{
			name: "enum_duplicate_string_reserved",
			src:  "syntax = \"proto3\";\nenum DupEnum {\n  DE_ZERO = 0;\n  reserved \"unique_a\", \"dup_slot\", \"dup_slot\";\n}\n",
			tok:  "\"dup_slot\"",
		},
		{
			name: "editions_message_duplicate_ident_reserved",
			src:  "edition = \"2023\";\nmessage EdDupMsg {\n  reserved unique_a, dup_slot, dup_slot;\n}\n",
			tok:  "dup_slot",
		},
		{
			name: "editions_enum_duplicate_ident_reserved",
			src:  "edition = \"2023\";\nenum EdDupEnum {\n  EDE_ZERO = 0;\n  reserved unique_a, dup_slot, dup_slot;\n}\n",
			tok:  "dup_slot",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, cErr := Compile([]string{"dup_res.proto"}, Options{
				Resolver: source.MustNewMap(map[string][]byte{"dup_res.proto": []byte(tc.src)}),
			})
			var compErr *Error
			if !errors.As(cErr, &compErr) {
				t.Fatalf("expected *compile.Error for duplicate reserved name, got %v", cErr)
			}
			firstIdx := strings.Index(tc.src, tc.tok)
			secondIdx := strings.LastIndex(tc.src, tc.tok)
			if firstIdx < 0 || secondIdx <= firstIdx {
				t.Fatalf("failed to locate distinct duplicate occurrences in %q", tc.src)
			}
			wantSecondSpan := span.Span{Start: secondIdx, End: secondIdx + len(tc.tok)}

			var matched int
			for _, dg := range compErr.Diagnostics() {
				if dg.Code == CodeReservedConflict && dg.Severity == diag.SeverityError {
					matched++
					if dg.Span != wantSecondSpan {
						t.Fatalf("CodeReservedConflict Span = %v (%q), want second duplicate span %v (%q)",
							dg.Span, tc.src[dg.Span.Start:dg.Span.End], wantSecondSpan, tc.tok)
					}
				}
			}
			if matched != 1 {
				t.Fatalf("CodeReservedConflict count = %d, want 1 (diags=%v)", matched, compErr.Diagnostics())
			}
		})
	}

	// 4. Direct guard check when len(spans) < len(names): out-of-range index falls back to fallbackSpan cleanly.
	bag := &diag.Bag{}
	cs := &compilerState{bag: bag}
	low := &loweredFile{lf: &loadedFile{Path: "fallback_span.proto"}}
	fallback := span.Span{Start: 4, End: 11}
	firstSpan := span.Span{Start: 20, End: 25}
	seen := cs.validateReservedNames(low, fallback, []string{"dup", "dup"}, []span.Span{firstSpan})
	if !seen["dup"] {
		t.Fatal("validateReservedNames failed to record seen reserved name")
	}
	diags := bag.Sorted()
	if len(diags) != 1 || diags[0].Code != CodeReservedConflict || diags[0].Span != fallback {
		t.Fatalf("fallback span diagnostic = %+v, want single CodeReservedConflict at %v", diags, fallback)
	}
}
