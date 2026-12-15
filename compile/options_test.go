package compile

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

func TestOptionsTwoPassResolutionMergingAndGroupOptions(t *testing.T) {
	t.Parallel()

	// Same-file custom option definition + usage, Proto2 group-typed custom option,
	// disjoint subfield merging, aggregate-then-dotted subfield merging, repeated
	// option concatenation, Oneof -> Field feature inheritance, and lexical extend
	// feature inheritance (never inheriting from extendee!).
	files := map[string][]byte{
		"p2_group_opt.proto": []byte(`syntax = "proto2";
package gopt;
import "google/protobuf/descriptor.proto";

extend google.protobuf.MessageOptions {
  optional group GroupOpt = 50010 {
    optional string tag = 1;
    optional int32 priority = 2;
  }
}

message UsesGroupOpt {
  option (groupopt).tag = "alpha";
  option (groupopt).priority = 9;
}
`),
		"ed2024_merge.proto": []byte(`edition = "2024";
package merge;
import "google/protobuf/descriptor.proto";
import "p2_group_opt.proto";

export message SubConfig {
  int32 a = 1;
  string b = 2;
  bool c = 3;
}

extend google.protobuf.MessageOptions {
  SubConfig cfg = 50020;
  SubConfig cfg2 = 50021;
  repeated int32 nums = 50022;
}

export message TargetExtendee {
  option features.enforce_naming_style = STYLE_LEGACY;
  extensions 100 to 200;
}

export message Container {
  option (cfg).a = 10;
  option (cfg).b = "ten";
  option (cfg2) = { a: 20 };
  option (cfg2).c = true;
  option (nums) = 1;
  option (nums) = 2;

  oneof pick {
    option features.enforce_naming_style = STYLE_LEGACY;
    string InheritedLegacyName = 1;
  }
}

extend TargetExtendee {
  string top_ext = 100;
}
`),
	}

	res, err := Compile([]string{"p2_group_opt.proto", "ed2024_merge.proto"}, Options{
		Resolver:               source.MustNewMap(files),
		IncludeStandardImports: true,
		IncludeImports:         true,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("Compile unexpected error: %v", err)
	}

	edFile, ok := res.Set().FileByPath("ed2024_merge.proto")
	if !ok {
		t.Fatal("missing ed2024_merge.proto in descriptor.Set")
	}
	contMsg := edFile.Messages().ByName("Container")
	if contMsg == nil {
		t.Fatal("missing Container message")
	}
	pickField := contMsg.Fields().ByName("InheritedLegacyName")
	if pickField == nil || edition.EffectiveNamingStyle(pickField.(*descriptor.Field).ResolvedFeatures()) != descriptorpb.FeatureSet_STYLE_LEGACY {
		t.Fatalf("expected oneof member field InheritedLegacyName to inherit enforce_naming_style = STYLE_LEGACY from oneof")
	}

	// Verify top_ext inherited STYLE2024 from ed2024_merge.proto (NOT STYLE_LEGACY from TargetExtendee!).
	topExt := edFile.Extensions().ByName("top_ext")
	if topExt == nil {
		t.Fatal("missing top_ext")
	}
	topExtField, ok := topExt.(*descriptor.Field)
	if !ok {
		t.Fatalf("topExt type = %T, want *descriptor.Field", topExt)
	}
	if got := edition.EffectiveNamingStyle(topExtField.ResolvedFeatures()); got != descriptorpb.FeatureSet_STYLE2024 {
		t.Fatalf("top_ext resolved naming style = %v, want STYLE2024 (lexical file inheritance, not extendee)", got)
	}

	// Assert decoded custom option payloads on UsesGroupOpt and Container!
	hydrateMsgOpts := func(filePath string, msgIdx int) protoreflect.Message {
		t.Helper()
		cf, ok := res.FileByPath(filePath)
		if !ok {
			t.Fatalf("missing CompiledFile %s", filePath)
		}
		wire, err := proto.Marshal(cf.SourceProto().GetMessageType()[msgIdx].GetOptions())
		if err != nil {
			t.Fatalf("Marshal(%s[%d]): %v", filePath, msgIdx, err)
		}
		out := &descriptorpb.MessageOptions{}
		if err := (proto.UnmarshalOptions{Resolver: res.Set().Types()}).Unmarshal(wire, out); err != nil {
			t.Fatalf("Unmarshal(%s[%d]): %v", filePath, msgIdx, err)
		}
		return out.ProtoReflect()
	}

	goptRef := hydrateMsgOpts("p2_group_opt.proto", 1)
	groupExt, err := res.Set().Types().FindExtensionByName("gopt.groupopt")
	if err != nil {
		t.Fatalf("FindExtensionByName(gopt.groupopt): %v", err)
	}
	groupMsg := goptRef.Get(groupExt.TypeDescriptor()).Message()
	if got := groupMsg.Get(groupMsg.Descriptor().Fields().ByName("tag")).String(); got != "alpha" {
		t.Fatalf("(groupopt).tag = %q, want %q", got, "alpha")
	}
	if got := groupMsg.Get(groupMsg.Descriptor().Fields().ByName("priority")).Int(); got != 9 {
		t.Fatalf("(groupopt).priority = %d, want 9", got)
	}

	contRef := hydrateMsgOpts("ed2024_merge.proto", 2)
	cfgExt, err := res.Set().Types().FindExtensionByName("merge.cfg")
	if err != nil {
		t.Fatalf("FindExtensionByName(merge.cfg): %v", err)
	}
	cfgMsg := contRef.Get(cfgExt.TypeDescriptor()).Message()
	if cfgMsg.Get(cfgMsg.Descriptor().Fields().ByName("a")).Int() != 10 ||
		cfgMsg.Get(cfgMsg.Descriptor().Fields().ByName("b")).String() != "ten" {
		t.Fatalf("unexpected (merge.cfg) decoded fields: %v", cfgMsg)
	}

	cfg2Ext, err := res.Set().Types().FindExtensionByName("merge.cfg2")
	if err != nil {
		t.Fatalf("FindExtensionByName(merge.cfg2): %v", err)
	}
	cfg2Msg := contRef.Get(cfg2Ext.TypeDescriptor()).Message()
	if cfg2Msg.Get(cfg2Msg.Descriptor().Fields().ByName("a")).Int() != 20 ||
		!cfg2Msg.Get(cfg2Msg.Descriptor().Fields().ByName("c")).Bool() {
		t.Fatalf("unexpected (merge.cfg2) decoded fields: %v", cfg2Msg)
	}

	numsExt, err := res.Set().Types().FindExtensionByName("merge.nums")
	if err != nil {
		t.Fatalf("FindExtensionByName(merge.nums): %v", err)
	}
	numsList := contRef.Get(numsExt.TypeDescriptor()).List()
	if numsList.Len() != 2 || numsList.Get(0).Int() != 1 || numsList.Get(1).Int() != 2 {
		t.Fatalf("unexpected (merge.nums) list: len=%d", numsList.Len())
	}

	// Verify explicit zero subfield on a proto3-defined custom option message
	// (`option (p3z.q).a = 0;`) stays lossless in raw SourceProto wire bytes!
	p3Res, err := Compile([]string{"p3z.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"p3z.proto": []byte(`syntax = "proto3";
package p3z;
import "google/protobuf/descriptor.proto";
message ZeroSub {
  int32 a = 1;
  string b = 2;
}
extend google.protobuf.MessageOptions {
  ZeroSub q = 50030;
}
message HasExplicitZero {
  option (p3z.q).a = 0;
  option (p3z.q).b = "keep";
}
`),
		}),
		IncludeStandardImports: true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("Compile(p3z.proto) error: %v", err)
	}
	rawUnknown := p3Res.DirectFiles()[0].SourceProto().GetMessageType()[1].GetOptions().ProtoReflect().GetUnknown()
	var wantZeroChunk []byte
	wantZeroChunk = protowire.AppendTag(wantZeroChunk, 50030, protowire.BytesType)
	wantZeroChunk = protowire.AppendBytes(wantZeroChunk, []byte{0x08, 0x00})
	if !bytes.Contains(rawUnknown, wantZeroChunk) {
		t.Fatalf("explicit proto3 zero subfield wire bytes %x missing from MessageOptions unknown fields %x", wantZeroChunk, rawUnknown)
	}
}

func TestOptionsValidationErrorsMatrix(t *testing.T) {
	t.Parallel()

	baseOpt := `syntax = "proto3";
package opt;
import "google/protobuf/descriptor.proto";

enum Color {
  COLOR_UNSPECIFIED = 0;
  COLOR_RED = 1;
}

enum SiblingShade {
  SHADE_UNSPECIFIED = 0;
  SHADE_DARK = 1;
}

message Leaf {
  int32 x = 1;
  int32 y = 2;
}

message Holder {
  int32 i32 = 1;
  uint32 u32 = 2;
  uint64 u64 = 3;
  bool flag = 4;
  float flt = 5;
  double dbl = 6;
  string str = 7;
  Color color = 8;
  Leaf leaf = 9;
  repeated Leaf rep_leaf = 10;
}

extend google.protobuf.MessageOptions {
  Holder h = 50001;
}
`

	cases := []struct {
		name    string
		mainSrc string
		wantSub string
	}{
		{
			name: "duplicate_scalar_option",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).i32 = 1; option (opt.h).i32 = 2; }`,
			wantSub: `Option "(opt.h).i32" was already set.`,
		},
		{
			name: "dotted_then_aggregate_conflict",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).leaf.x = 1; option (opt.h).leaf = { y: 2 }; }`,
			wantSub: `Option "(opt.h).leaf" was already set.`,
		},
		{
			name: "aggregate_then_same_dotted_leaf_conflict",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).leaf = { x: 1 }; option (opt.h).leaf.x = 2; }`,
			wantSub: `Option "(opt.h).leaf.x" was already set.`,
		},
		{
			name: "drill_through_atomic_option",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).i32.sub = 1; }`,
			wantSub: `is an atomic type, not a message`,
		},
		{
			name: "drill_through_repeated_message_option",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).rep_leaf.x = 1; }`,
			wantSub: `is a repeated message. Repeated message options must be initialized using an aggregate value.`,
		},
		{
			name: "negative_zero_rejected_for_uint32",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).u32 = -0; }`,
			wantSub: `Value must be integer, from 0 to`,
		},
		{
			name: "negative_zero_rejected_for_uint64",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).u64 = -0; }`,
			wantSub: `Value must be integer, from 0 to`,
		},
		{
			name: "int32_overflow",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).i32 = 3000000000; }`,
			wantSub: `Value out of range`,
		},
		{
			name: "bool_numeric_rejected_outside_aggregate",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).flag = 1; }`,
			wantSub: `Value must be identifier for boolean option`,
		},
		{
			name: "bool_wrong_ident_rejected",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).flag = True; }`,
			wantSub: `Value must be "true" or "false" for boolean option`,
		},
		{
			name: "float_uppercase_Infinity_rejected_outside_aggregate",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).flt = Infinity; }`,
			wantSub: `Value must be number for float option`,
		},
		{
			name: "enum_sibling_value_hint",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).color = SHADE_DARK; }`,
			wantSub: `This appears to be a value from a sibling type.`,
		},
		{
			name: "message_option_non_aggregate_value",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).leaf = 123; }`,
			wantSub: `is a message. To set the entire message`,
		},
		{
			name: "unknown_option_error",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.does_not_exist) = 1; }`,
			wantSub: `Option "(opt.does_not_exist)" unknown.`,
		},
		{
			name: "proto3_explicit_features_forbidden",
			mainSrc: `syntax = "proto3"; package main;
message M { string s = 1 [features.utf8_validation = NONE]; }`,
			wantSub: `Features are only valid under editions.`,
		},
		{
			name: "proto3_file_explicit_features_forbidden",
			mainSrc: `syntax = "proto3"; package main;
option features.utf8_validation = NONE;
message M { string s = 1; }`,
			wantSub: `Features are only valid under editions.`,
		},
		{
			name: "proto2_message_explicit_features_forbidden",
			mainSrc: `syntax = "proto2"; package main;
message M { option features.message_encoding = DELIMITED; optional int32 x = 1; }`,
			wantSub: `Features are only valid under editions.`,
		},
		{
			name: "parenthesized_uninterpreted_option_reserved_rejected",
			mainSrc: `syntax = "proto2"; package main;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  optional int32 uninterpreted_option = 50099;
}
message M { option (uninterpreted_option) = 1; }`,
			wantSub: `Option must not use reserved name "uninterpreted_option".`,
		},
		{
			name: "editions_unknown_core_feature_enum_rejected",
			mainSrc: `edition = "2024"; package main;
option features.field_presence = FIELD_PRESENCE_UNKNOWN;`,
			wantSub: "Feature field `field_presence` must resolve to a known value, found FIELD_PRESENCE_UNKNOWN",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Compile([]string{"main.proto"}, Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"opt.proto":  []byte(baseOpt),
					"main.proto": []byte(tc.mainSrc),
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

	// Verify Partial: true + IncludeSourceInfo: true resilience on broken/reserved options.
	partialRes, err := Compile([]string{"partial.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"partial.proto": []byte(`edition = "2024";
package p;
option uninterpreted_option.sub = 1;
option deprecated = true;
export message Incomplete {
  option (missing_ext) = ;
  string ok_field = 1 [deprecated = true];
}
`),
		}),
		IncludeStandardImports: true,
		IncludeSourceInfo:      true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile returned non-nil error: %v", err)
	}
	if !partialRes.HasErrors() {
		t.Fatal("expected diagnostics in Partial mode")
	}
	if len(partialRes.DirectFiles()) != 1 || partialRes.DirectFiles()[0].Descriptor() == nil {
		t.Fatalf("expected best-effort descriptor materialization in Partial mode")
	}
}

func TestDisjointSubfieldOptionOrderInvarianceRapid(t *testing.T) {
	t.Parallel()

	optSchema := []byte(`syntax = "proto3";
package p;
import "google/protobuf/descriptor.proto";
message Quad {
  int32 a = 1;
  string b = 2;
  bool c = 3;
  uint32 d = 4;
}
extend google.protobuf.MessageOptions {
  Quad q = 50000;
}
`)

	rapid.Check(t, func(rt *rapid.T) {
		aVal := rapid.IntRange(-500, 500).Draw(rt, "a")
		bVal := rapid.SampledFrom([]string{"alpha", "beta", "gamma"}).Draw(rt, "b")
		cVal := rapid.Bool().Draw(rt, "c")
		dVal := rapid.Uint32Range(0, 1000).Draw(rt, "d")

		lines := []string{
			fmt.Sprintf("  option (p.q).a = %d;", aVal),
			fmt.Sprintf("  option (p.q).b = %q;", bVal),
			fmt.Sprintf("  option (p.q).c = %v;", cVal),
			fmt.Sprintf("  option (p.q).d = %d;", dVal),
		}
		perm := rapid.Permutation(lines).Draw(rt, "perm")

		buildSrc := func(stmts []string) []byte {
			return []byte("syntax = \"proto3\";\npackage main;\nimport \"opt.proto\";\nmessage M {\n" +
				strings.Join(stmts, "\n") + "\n}\n")
		}

		r1, err := Compile([]string{"main.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"opt.proto":  optSchema,
				"main.proto": buildSrc(lines),
			}),
			IncludeStandardImports: true,
			IncludeImports:         false,
		})
		if err != nil {
			rt.Fatalf("canonical order compile failed: %v", err)
		}
		r2, err := Compile([]string{"main.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"opt.proto":  optSchema,
				"main.proto": buildSrc(perm),
			}),
			IncludeStandardImports: true,
			IncludeImports:         false,
		})
		if err != nil {
			rt.Fatalf("permuted order compile failed: %v", err)
		}

		m1 := hydrateWithTypes(rt, r1, r1.Set().Types())
		m2 := hydrateWithTypes(rt, r2, r1.Set().Types())
		if !proto.Equal(m1, m2) {
			rt.Fatalf("permuted disjoint subfield options produced different MessageOptions:\ngot:  %v\nwant: %v", m2, m1)
		}
	})
}

func hydrateWithTypes(rt *rapid.T, r *Result, types *descriptor.Types) proto.Message {
	fdp := r.DirectFiles()[0].SourceProto()
	wire, err := proto.MarshalOptions{Deterministic: true}.Marshal(fdp.GetMessageType()[0].GetOptions())
	if err != nil {
		rt.Fatal(err)
	}
	out := fdp.GetMessageType()[0].GetOptions().ProtoReflect().New().Interface()
	if err := (proto.UnmarshalOptions{Resolver: types}).Unmarshal(wire, out); err != nil {
		rt.Fatal(err)
	}
	return out
}

func TestUninterpretedOptionRejectedWithoutCustomExtensionOptions(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		src  string
	}{
		{
			name: "file_level_unparenthesized_dotted",
			src:  "syntax = \"proto3\";\npackage p;\noption uninterpreted_option.sub = 1;\nmessage M { int32 x = 1; }\n",
		},
		{
			name: "field_level_unparenthesized",
			src:  "syntax = \"proto3\";\npackage p;\nmessage M { int32 x = 1 [uninterpreted_option = 1]; }\n",
		},
		{
			name: "file_level_parenthesized",
			src:  "syntax = \"proto3\";\npackage p;\noption (uninterpreted_option) = 1;\nmessage M { int32 x = 1; }\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, err := Compile([]string{"bad.proto"}, Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"bad.proto": []byte(tc.src),
				}),
				IncludeStandardImports: true,
			})
			if err == nil || res != nil {
				t.Fatalf("expected strict Compile error for %s, got res=%v err=%v", tc.name, res, err)
			}
			var compErr *Error
			if !errors.As(err, &compErr) {
				t.Fatalf("expected *compile.Error, got %T (%v)", err, err)
			}
			found := false
			for _, d := range compErr.Diagnostics() {
				if d.Code == CodeOptionReservedName && d.Severity == diag.SeverityError {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected CodeOptionReservedName error diagnostic, got %v", compErr.Diagnostics())
			}
		})
	}
}

func TestCanonicalWKTDuplicateExtensionWarningOrderParity(t *testing.T) {
	t.Parallel()

	files := source.MustNewMap(map[string][]byte{
		"bad_ext.proto": []byte(`syntax = "proto2";
package conflict;
import "google/protobuf/descriptor.proto";
extend google.protobuf.FeatureSet {
  optional int32 clash = 1001;
}
`),
		"app.proto": []byte(`edition = "2023";
package app;
import "google/protobuf/java_features.proto";
option features.(pb.java).legacy_closed_enum = true;
message M {
  int32 x = 1;
}
`),
	})

	// Order 1: bad_ext.proto precedes java_features.proto in topological order,
	// so the duplicate-extension warning lands on google/protobuf/java_features.proto
	// referencing bad_ext.proto.
	res1, err := Compile([]string{"bad_ext.proto", "app.proto"}, Options{
		Resolver:               files,
		IncludeStandardImports: true,
		IncludeImports:         true,
	})
	if err != nil {
		t.Fatalf("Compile([bad_ext, app]) unexpected error: %v", err)
	}
	found1 := false
	for _, d := range res1.Diagnostics() {
		if d.Code == CodeExtensionDuplicate && d.Severity == diag.SeverityWarning {
			if d.File != "google/protobuf/java_features.proto" {
				t.Fatalf("Order 1 warning File = %q, want google/protobuf/java_features.proto (%v)", d.File, d)
			}
			if len(d.Labels) != 1 || d.Labels[0].File != "bad_ext.proto" {
				t.Fatalf("Order 1 warning Labels = %v, want label in bad_ext.proto", d.Labels)
			}
			found1 = true
		}
	}
	if !found1 {
		t.Fatalf("Order 1 missing CodeExtensionDuplicate warning: %v", res1.Diagnostics())
	}

	// Order 2: app.proto (and therefore java_features.proto) precedes bad_ext.proto
	// in topological order, so the warning lands on bad_ext.proto referencing
	// google/protobuf/java_features.proto.
	res2, err := Compile([]string{"app.proto", "bad_ext.proto"}, Options{
		Resolver:               files,
		IncludeStandardImports: true,
		IncludeImports:         true,
	})
	if err != nil {
		t.Fatalf("Compile([app, bad_ext]) unexpected error: %v", err)
	}
	found2 := false
	for _, d := range res2.Diagnostics() {
		if d.Code == CodeExtensionDuplicate && d.Severity == diag.SeverityWarning {
			if d.File != "bad_ext.proto" {
				t.Fatalf("Order 2 warning File = %q, want bad_ext.proto (%v)", d.File, d)
			}
			if len(d.Labels) != 1 || d.Labels[0].File != "google/protobuf/java_features.proto" {
				t.Fatalf("Order 2 warning Labels = %v, want label in google/protobuf/java_features.proto", d.Labels)
			}
			found2 = true
		}
	}
	if !found2 {
		t.Fatalf("Order 2 missing CodeExtensionDuplicate warning: %v", res2.Diagnostics())
	}
}

func TestInvalidUTF8StringCustomOptionDoesNotLeakRetentionOrBypassValidation(t *testing.T) {
	t.Parallel()

	files := source.MustNewMap(map[string][]byte{
		"bad_utf8.proto": []byte(`edition = "2023";
package acme.v1;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  string bad_utf8 = 50001;
  int32 wrong_target = 50002 [targets = TARGET_TYPE_FIELD];
  string secret = 50003 [retention = RETENTION_SOURCE];
}
message M {
  option (bad_utf8) = "\xff";
  option (wrong_target) = 1;
  option (secret) = "do-not-ship";
}
`),
	})

	// Strict mode must reject invalid UTF-8 on Edition 2023 VERIFY string option.
	_, err := Compile([]string{"bad_utf8.proto"}, Options{
		Resolver:               files,
		IncludeStandardImports: true,
	})
	if err == nil {
		t.Fatal("expected strict Compile to fail on invalid UTF-8 string option")
	}
	var compErr *Error
	if !errors.As(err, &compErr) {
		t.Fatalf("expected *compile.Error, got %T (%v)", err, err)
	}
	var sawUTF8 bool
	for _, d := range compErr.Diagnostics() {
		if d.Code == CodeOptionType && strings.Contains(d.Message, "invalid UTF-8") {
			sawUTF8 = true
		}
	}
	if !sawUTF8 {
		t.Fatalf("expected invalid UTF-8 CodeOptionType diagnostic, got %v", compErr.Diagnostics())
	}

	// Partial mode must retain RETENTION_SOURCE secret in SourceProto and strip it from RuntimeProto!
	partRes, err := Compile([]string{"bad_utf8.proto"}, Options{
		Resolver:               files,
		IncludeStandardImports: true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile error: %v", err)
	}
	srcWire, err := proto.Marshal(partRes.DirectFiles()[0].SourceProto())
	if err != nil {
		t.Fatalf("Marshal SourceProto: %v", err)
	}
	if !strings.Contains(string(srcWire), "do-not-ship") {
		t.Fatalf("expected RETENTION_SOURCE option to be present in SourceProto before stripping")
	}
	rtWire, err := proto.Marshal(partRes.DirectFiles()[0].RuntimeProto())
	if err != nil {
		t.Fatalf("Marshal RuntimeProto: %v", err)
	}
	if strings.Contains(string(rtWire), "do-not-ship") {
		t.Fatalf("RETENTION_SOURCE option leaked into RuntimeProto wire bytes")
	}

	// Non-UTF-8 string option under utf8_validation = NONE must NOT blind sibling target validation!
	noneTargetFiles := source.MustNewMap(map[string][]byte{
		"none_target.proto": []byte(`edition = "2023";
package acme.nt;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  string raw_str = 50001 [features.utf8_validation = NONE];
  int32 wrong_target = 50002 [targets = TARGET_TYPE_FIELD];
}
message M {
  option (raw_str) = "\xff";
  option (wrong_target) = 1;
}
`),
	})
	_, ntErr := Compile([]string{"none_target.proto"}, Options{
		Resolver:               noneTargetFiles,
		IncludeStandardImports: true,
	})
	var ntCompErr *Error
	if !errors.As(ntErr, &ntCompErr) {
		t.Fatalf("expected *compile.Error on wrong_target alongside raw_str, got %v", ntErr)
	}
	var sawTarget bool
	for _, d := range ntCompErr.Diagnostics() {
		if d.Code == CodeOptionTarget {
			sawTarget = true
		}
	}
	if !sawTarget {
		t.Fatalf("expected CodeOptionTarget alongside utf8_validation=NONE option, got %v", ntCompErr.Diagnostics())
	}

	// Proto2 and Edition 2023 with utf8_validation = NONE allow non-UTF-8 string options.
	allowedFiles := source.MustNewMap(map[string][]byte{
		"p2.proto": []byte(`syntax = "proto2";
package acme.p2;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  optional string raw_str = 50001;
}
message M {
  option (raw_str) = "\xff";
}
`),
		"ed_none.proto": []byte(`edition = "2023";
package acme.ed;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  string raw_str = 50001 [features.utf8_validation = NONE];
}
message M {
  option (raw_str) = "\xff";
}
`),
	})
	for _, path := range []string{"p2.proto", "ed_none.proto"} {
		if _, err := Compile([]string{path}, Options{
			Resolver:               allowedFiles,
			IncludeStandardImports: true,
		}); err != nil {
			t.Fatalf("Compile(%s) unexpectedly failed for non-verified UTF-8 string option: %v", path, err)
		}
	}
}

func TestOptionDuplicateDetectionWithAggregatesDottedPathsAndBytesPayload(t *testing.T) {
	t.Parallel()

	// Disjoint dotted path after aggregate + raw wire bytes inside a bytes field must succeed.
	okFiles := source.MustNewMap(map[string][]byte{
		"ok.proto": []byte(`syntax = "proto3";
package acme;
import "google/protobuf/descriptor.proto";
message Sub {
  bytes raw = 1;
  int32 b = 2;
}
extend google.protobuf.MessageOptions {
  Sub cfg = 50001;
}
message M {
  option (cfg) = { raw: "\x10\x01" };
  option (cfg).b = 2;
}
`),
	})
	if _, err := Compile([]string{"ok.proto"}, Options{
		Resolver:               okFiles,
		IncludeStandardImports: true,
	}); err != nil {
		t.Fatalf("Compile(ok.proto) unexpected error: %v", err)
	}

	// Setting a subfield already populated inside a preceding aggregate must be rejected as duplicate.
	dupFiles := source.MustNewMap(map[string][]byte{
		"dup.proto": []byte(`syntax = "proto3";
package acme;
import "google/protobuf/descriptor.proto";
message Sub {
  int32 a = 1;
  int32 b = 2;
}
extend google.protobuf.MessageOptions {
  Sub cfg = 50001;
}
message M {
  option (cfg) = { a: 1 };
  option (cfg).a = 2;
}
`),
	})
	_, err := Compile([]string{"dup.proto"}, Options{
		Resolver:               dupFiles,
		IncludeStandardImports: true,
	})
	var compErr *Error
	if !errors.As(err, &compErr) {
		t.Fatalf("expected *compile.Error on duplicate aggregate+dotted option, got %v", err)
	}
	foundDup := false
	for _, d := range compErr.Diagnostics() {
		if d.Code == CodeOptionDuplicate {
			foundDup = true
		}
	}
	if !foundDup {
		t.Fatalf("expected CodeOptionDuplicate, got %v", compErr.Diagnostics())
	}
}

func TestOptionNameParenthesizationAndContainerDifferentialRapid(t *testing.T) {
	t.Parallel()

	formatPart := func(pkg, container, field string, mode int) string {
		switch mode {
		case 1:
			return fmt.Sprintf("(%s.%s.%s)", pkg, container, field)
		case 2:
			return fmt.Sprintf("(.%s.%s.%s)", pkg, container, field)
		case 3:
			return fmt.Sprintf("(%s.%s)", container, field)
		default:
			return field
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		isFault := rapid.Bool().Draw(rt, "isFault")
		edIdx := rapid.IntRange(0, 3).Draw(rt, "edIdx")
		headers := []string{
			`syntax = "proto2";`,
			`syntax = "proto3";`,
			`edition = "2023";`,
			`edition = "2024";`,
		}
		hdr := headers[edIdx]
		optLabel := ""
		if edIdx == 0 {
			optLabel = "optional "
		}

		if !isFault {
			// Positive differential equivalence: compare canonical unparenthesized regular
			// option fields against randomly parenthesized `(FullIdent)` / `(.FullIdent)` /
			// `(RelIdent)` regular option fields across FileOptions, FeatureSet, EnumOptions,
			// MessageOptions, FieldOptions, and nested custom-extension submessages.
			pJava := rapid.IntRange(0, 2).Draw(rt, "pJava")
			pAllowAlias := rapid.IntRange(0, 2).Draw(rt, "pAllowAlias")
			pMsgDep := rapid.IntRange(0, 2).Draw(rt, "pMsgDep")
			pFldDep := rapid.IntRange(0, 2).Draw(rt, "pFldDep")
			pSubMsg := rapid.IntRange(0, 3).Draw(rt, "pSubMsg")
			pLeaf := rapid.IntRange(0, 3).Draw(rt, "pLeaf")
			pFeat := rapid.IntRange(0, 2).Draw(rt, "pFeat")
			pMapFeat := rapid.IntRange(0, 2).Draw(rt, "pMapFeat")
			pRelExtLeadDot := rapid.IntRange(1, 2).Draw(rt, "pRelExtLeadDot")
			pRelSubLeadDot := rapid.IntRange(1, 2).Draw(rt, "pRelSubLeadDot")
			useRelOptDep := edIdx == 3 && rapid.Bool().Draw(rt, "useRelOptDep")

			optDepFiles := map[string][]byte{}
			if useRelOptDep {
				optDepFiles["item_opt.proto"] = []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
export message RelWrap {
  extensions 100 to 200;
  extend google.protobuf.MessageOptions {
    RelWrap wrap_ext = 50057;
  }
}
export message RelHolder {
  string s = 1;
  extend google.protobuf.MessageOptions {
    RelHolder rel_ext = 50055;
  }
  extend RelWrap {
    RelHolder rel_agg = 101;
  }
}
`)
			}

			buildApp := func(canonical bool) []byte {
				m := func(v int) int {
					if canonical {
						return 0
					}
					return v
				}
				var b strings.Builder
				b.WriteString(hdr + "\npackage acme;\n")
				b.WriteString("import \"google/protobuf/descriptor.proto\";\n")
				if useRelOptDep {
					b.WriteString("import option \"item_opt.proto\";\n")
				}
				b.WriteString("message Leaf {\n  " + optLabel + "int32 val = 1;\n}\n")
				b.WriteString("message Sub {\n  " + optLabel + "Leaf inner = 1;\n  " + optLabel + "string tag = 2;\n}\n")
				b.WriteString("extend google.protobuf.MessageOptions {\n  " + optLabel + "Sub cfg = 50001;\n}\n")
				b.WriteString(fmt.Sprintf("option %s = \"com.acme.gen\";\n",
					formatPart("google.protobuf", "FileOptions", "java_package", m(pJava))))
				if edIdx >= 2 {
					b.WriteString(fmt.Sprintf("option features.%s = IMPLICIT;\n",
						formatPart("google.protobuf", "FeatureSet", "field_presence", m(pFeat))))
				}
				if edIdx == 0 {
					b.WriteString("message WireSet {\n")
					b.WriteString("  option message_set_wire_format = true;\n")
					b.WriteString("  extensions 4 to max;\n}\n")
					b.WriteString("extend WireSet {\n  optional Sub ws_ext = 1000000000;\n}\n")
				}
				b.WriteString("enum Status {\n")
				b.WriteString(fmt.Sprintf("  option %s = true;\n",
					formatPart("google.protobuf", "EnumOptions", "allow_alias", m(pAllowAlias))))
				b.WriteString("  STATUS_ZERO = 0;\n  STATUS_ALIAS = 0;\n}\n")
				b.WriteString("message Item {\n")
				b.WriteString(fmt.Sprintf("  option %s = true;\n",
					formatPart("google.protobuf", "MessageOptions", "deprecated", m(pMsgDep))))
				b.WriteString(fmt.Sprintf("  option (acme.cfg).%s.%s = 42;\n",
					formatPart("acme", "Sub", "inner", m(pSubMsg)),
					formatPart("acme", "Leaf", "val", m(pLeaf))))
				if useRelOptDep {
					if canonical {
						b.WriteString("  option (acme.RelHolder.rel_ext).s = \"ok\";\n")
						b.WriteString("  option (acme.RelWrap.wrap_ext) = { [acme.RelHolder.rel_agg]: { s: \"agg\" } };\n")
					} else {
						b.WriteString(fmt.Sprintf("  option %s.%s = \"ok\";\n",
							formatPart("acme", "RelHolder", "rel_ext", pRelExtLeadDot),
							formatPart("acme", "RelHolder", "s", pRelSubLeadDot)))
						b.WriteString(fmt.Sprintf("  option %s = { [acme.RelHolder.rel_agg]: { s: \"agg\" } };\n",
							formatPart("acme", "RelWrap", "wrap_ext", pRelExtLeadDot)))
					}
				}
				b.WriteString(fmt.Sprintf("  %sint32 id = 1 [%s = true];\n",
					optLabel, formatPart("google.protobuf", "FieldOptions", "deprecated", m(pFldDep))))
				if edIdx >= 2 {
					b.WriteString(fmt.Sprintf("  map<string, string> kv = 2 [features.%s = NONE];\n",
						formatPart("google.protobuf", "FeatureSet", "utf8_validation", m(pMapFeat))))
				}
				b.WriteString("}\n")
				return []byte(b.String())
			}

			makeMap := func(appBytes []byte) map[string][]byte {
				m := map[string][]byte{"app.proto": appBytes}
				for k, v := range optDepFiles {
					m[k] = v
				}
				return m
			}

			canonRes, err := Compile([]string{"app.proto"}, Options{
				Resolver:               source.MustNewMap(makeMap(buildApp(true))),
				IncludeStandardImports: true,
			})
			if err != nil {
				rt.Fatalf("canonical Compile failed: %v", err)
			}
			parenSrc := buildApp(false)
			parenRes, err := Compile([]string{"app.proto"}, Options{
				Resolver:               source.MustNewMap(makeMap(parenSrc)),
				IncludeStandardImports: true,
			})
			if err != nil {
				rt.Fatalf("parenthesized regular-field Compile failed: %v\nsource:\n%s", err, parenSrc)
			}
			gotFDP := parenRes.DirectFiles()[0].SourceProto()
			wantFDP := canonRes.DirectFiles()[0].SourceProto()
			gotFDP.SourceCodeInfo = nil
			wantFDP.SourceCodeInfo = nil
			if !proto.Equal(gotFDP, wantFDP) {
				rt.Fatalf("FileDescriptorProto mismatch:\ngot:  %v\nwant: %v\nsource:\n%s", gotFDP, wantFDP, parenSrc)
			}
			gotDF := parenRes.DirectFiles()[0].Descriptor()
			wantDF := canonRes.DirectFiles()[0].Descriptor()
			if !proto.Equal(gotDF.ResolvedFeatures(), wantDF.ResolvedFeatures()) {
				rt.Fatalf("ResolvedFeatures mismatch:\ngot:  %v\nwant: %v", gotDF.ResolvedFeatures(), wantDF.ResolvedFeatures())
			}
			if edIdx >= 2 {
				gotKV := gotDF.Messages().ByName("Item").Fields().ByName("kv")
				wantKV := wantDF.Messages().ByName("Item").Fields().ByName("kv")
				for _, partName := range []protoreflect.Name{"key", "value"} {
					gf := gotKV.Message().Fields().ByName(partName).(*descriptor.Field).ResolvedFeatures()
					wf := wantKV.Message().Fields().ByName(partName).(*descriptor.Field).ResolvedFeatures()
					if !proto.Equal(gf, wf) {
						rt.Fatalf("MapEntry.%s ResolvedFeatures mismatch:\ngot:  %v\nwant: %v", partName, gf, wf)
					}
				}
			}
			return
		}

		// Paired negative controls: wrong-container fields/extensions, same-file features
		// (dotted, parenthesized-root, and aggregate), cross-pass duplicates, reserved
		// uninterpreted_option, and non-field/non-extension symbols in (...).
		faultKind := rapid.IntRange(0, 10).Draw(rt, "faultKind")
		var src string
		var wantCode diag.Code
		switch faultKind {
		case 0:
			// Wrong-container parenthesized regular field at MessageOptions root.
			src = `syntax = "proto3";
package acme;
message Other { int32 bar = 1; }
message Use { option (Other.bar) = 1; }
`
			wantCode = CodeOptionType
		case 1:
			// Enclosing message field referenced as option inside nested message.
			src = `syntax = "proto3";
package acme;
message Outer {
  string tag = 1;
  message Inner { option (tag) = "hi"; }
}
`
			wantCode = CodeOptionType
		case 2:
			// Wrong-container parenthesized regular field on custom option submessage.
			src = `syntax = "proto3";
package acme;
import "google/protobuf/descriptor.proto";
message Sub { int32 a = 1; }
message Wrong { int32 b = 1; }
extend google.protobuf.MessageOptions { Sub cfg = 50001; }
message Use { option (cfg).(Wrong.b) = 1; }
`
			wantCode = CodeOptionType
		case 3:
			// Same-file extension of FileOptions (NOT FeatureSet) used under `features.(...)`:
			// must report CodeOptionType, NOT CodeFeatureSameFile.
			src = `edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
extend google.protobuf.FileOptions { int32 not_a_feature = 50009; }
option features.(not_a_feature) = 1;
`
			wantCode = CodeOptionType
		case 4:
			// Wrong-container regular field under `features.(...)`: must report CodeOptionType,
			// NOT CodeFeatureSameFile.
			src = `edition = "2023";
package acme;
message Wrong { int32 f = 1; }
option features.(Wrong.f) = 1;
`
			wantCode = CodeOptionType
		case 5:
			// Genuine same-file FeatureSet extension under Pass-1 unparenthesized `features.(...)`.
			src = `edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
message MyFeat {
  bool flag = 1 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    feature_support = { edition_introduced: EDITION_2024 },
    edition_defaults = { edition: EDITION_LEGACY, value: "false" }
  ];
}
extend google.protobuf.FeatureSet { MyFeat mf = 9991; }
option features.(acme.mf).flag = true;
`
			wantCode = CodeFeatureSameFile
		case 6:
			// Intra-pass duplicate singular option (both Pass 1 or both Pass 2).
			dupSpell := rapid.SampledFrom([]string{
				"option (google.protobuf.FileOptions.java_package) = \"com.a\";\noption (google.protobuf.FileOptions.java_package) = \"com.b\";",
				"option (google.protobuf.FileOptions.features).field_presence = IMPLICIT;\noption (google.protobuf.FileOptions.features).field_presence = EXPLICIT;",
				"message M { int32 x = 1 [(google.protobuf.FieldOptions.deprecated) = false, (google.protobuf.FieldOptions.deprecated) = true]; }",
			}).Draw(rt, "dupSpell")
			src = fmt.Sprintf(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
%s
`, dupSpell)
			wantCode = CodeOptionDuplicate
		case 7:
			// Unparenthesized reserved `uninterpreted_option` or Pass-2 FeatureSet lifetime violation.
			if rapid.Bool().Draw(rt, "reservedOrLifetime") {
				src = `syntax = "proto3";
package acme;
option uninterpreted_option = {};
`
				wantCode = CodeOptionReservedName
			} else {
				src = `syntax = "proto3";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).field_presence = IMPLICIT;
`
				wantCode = CodeFeatureLifecycle
			}
		case 8, 9:
			// Option-only message container is never visible as an unprefixed first-segment aggregate
			// or runtime type reference.
			extraFiles := map[string][]byte{
				"item_opt.proto": []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
export message Item {
  export message Nested { int32 z = 1; }
  string s = 1;
  extend google.protobuf.MessageOptions {
    Item rel_ext = 50088;
  }
}
`),
			}
			if faultKind == 8 {
				src = `edition = "2024";
package acme;
import option "item_opt.proto";
export message Use {
  Item.Nested leaked = 1;
}
`
				wantCode = CodeSymbolNotImported
			} else {
				src = `edition = "2024";
package acme;
import option "item_opt.proto";
export message Use {
  option (Item.rel_ext).s = "no";
}
`
				wantCode = CodeOptionUnknown
			}
			extraFiles["fault.proto"] = []byte(src)
			_, err := Compile([]string{"fault.proto"}, Options{
				Resolver:               source.MustNewMap(extraFiles),
				IncludeStandardImports: true,
			})
			var compErr *Error
			if !errors.As(err, &compErr) {
				rt.Fatalf("faultKind=%d expected *compile.Error (%v), got %v", faultKind, wantCode, err)
			}
			hasWant := false
			for _, d := range compErr.Diagnostics() {
				if d.Severity == diag.SeverityError && d.Code == wantCode {
					hasWant = true
				}
			}
			if !hasWant {
				rt.Fatalf("faultKind=%d diagnostics = %v, want %v", faultKind, compErr.Diagnostics(), wantCode)
			}
			return
		default:
			// Non-field/non-extension symbols (package, message, enum, enum value, service) in `(...)`.
			nonExt := rapid.SampledFrom([]string{"acme", "acme.Msg", "acme.En", "acme.EN_ZERO", "acme.Svc"}).Draw(rt, "nonExt")
			src = fmt.Sprintf(`syntax = "proto3";
package acme;
message Msg { int32 x = 1; }
enum En { EN_ZERO = 0; }
service Svc { rpc Call(Msg) returns (Msg); }
option (%s) = 1;
`, nonExt)
			wantCode = CodeOptionUnknown
		}

		_, err := Compile([]string{"fault.proto"}, Options{
			Resolver:               source.MustNewMap(map[string][]byte{"fault.proto": []byte(src)}),
			IncludeStandardImports: true,
		})
		var compErr *Error
		if !errors.As(err, &compErr) {
			rt.Fatalf("faultKind=%d expected *compile.Error (%v), got %v\nsource:\n%s", faultKind, wantCode, err, src)
		}
		hasWant := false
		for _, d := range compErr.Diagnostics() {
			if d.Severity == diag.SeverityError && d.Code == wantCode {
				hasWant = true
			}
			if wantCode == CodeOptionType && d.Code == CodeFeatureSameFile {
				rt.Fatalf("faultKind=%d emitted spurious CodeFeatureSameFile before container check: %v", faultKind, compErr.Diagnostics())
			}
		}
		if !hasWant {
			rt.Fatalf("faultKind=%d diagnostics = %v, want error code %v\nsource:\n%s", faultKind, compErr.Diagnostics(), wantCode, src)
		}
	})
}

func TestTwoPassOptionSemanticsAndImportOptionContainerParity(t *testing.T) {
	t.Parallel()

	t.Run("cross_pass_overwrite_pass2_wins_in_both_orders", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			body string
			want string
		}{
			{
				name: "unparen_then_paren",
				body: "option java_package = \"com.acme.first\";\noption (google.protobuf.FileOptions.java_package) = \"com.acme.second\";",
				want: "com.acme.second",
			},
			{
				name: "paren_then_unparen",
				body: "option (google.protobuf.FileOptions.java_package) = \"com.acme.pass2\";\noption java_package = \"com.acme.pass1\";",
				want: "com.acme.pass2",
			},
		} {
			res, err := Compile([]string{"main.proto"}, Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"main.proto": []byte("edition = \"2023\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\n" + tc.body + "\n"),
				}),
				IncludeStandardImports: true,
			})
			if err != nil {
				t.Fatalf("%s: unexpected error: %v", tc.name, err)
			}
			if got := res.DirectFiles()[0].SourceProto().GetOptions().GetJavaPackage(); got != tc.want {
				t.Fatalf("%s: java_package = %q, want %q", tc.name, got, tc.want)
			}
		}
	})

	t.Run("paren_uninterpreted_option_and_same_file_feature_pass2_and_aggregate_accepted", func(t *testing.T) {
		t.Parallel()
		res, err := Compile([]string{"main.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"main.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
extend google.protobuf.FeatureSet {
  int32 my_feat = 9998 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    feature_support = { edition_introduced: EDITION_2023 },
    edition_defaults = { edition: EDITION_2023, value: "0" }
  ];
  int32 my_feat2 = 9999 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    feature_support = { edition_introduced: EDITION_2023 },
    edition_defaults = { edition: EDITION_2023, value: "0" }
  ];
}
option (google.protobuf.FileOptions.uninterpreted_option) = {};
option (google.protobuf.FileOptions.features).(my_feat) = 1;
option features = { [acme.my_feat2]: 2 };
`),
			}),
			IncludeStandardImports: true,
			RetainSourceOptions:    true,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if n := len(res.DirectFiles()[0].SourceProto().GetOptions().GetUninterpretedOption()); n != 1 {
			t.Fatalf("uninterpreted_option len = %d, want 1", n)
		}
		// Because Pass 1 set `option features = { [acme.my_feat2]: 2 }`, Pass-1 features
		// snapshot must be restored over Pass-2 `(FileOptions.features).(my_feat) = 1`.
		rawFeats, err := proto.Marshal(res.DirectFiles()[0].SourceProto().GetOptions().GetFeatures())
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(rawFeats, []byte{0xf0, 0xce, 0x04}) { // tag 9998 varint
			t.Fatalf("Pass-2 feature tag 9998 persisted over Pass-1 features snapshot: %x", rawFeats)
		}
	})

	t.Run("pass1_features_snapshot_restored_over_pass2_for_wire_target_and_visibility_while_checking_lifetimes", func(t *testing.T) {
		t.Parallel()
		// 1. Default retention + SourceCodeInfo: Pass-1 SOURCE feature + Pass-2 RUNTIME feature
		// restores Pass-1 features (leaving empty `features {}` after stripping SOURCE feature,
		// while retaining SourceCodeInfo path `[8, 50, 4]`) and keeps `res.Set()` visibility
		// at `VISIBILITY_EXPORT` (no split-brain vs `Compile`).
		visRes, err := Compile([]string{"vis.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"vis.proto": []byte(`edition = "2024";
package acme;
import option "google/protobuf/descriptor.proto";
option features.default_symbol_visibility = EXPORT_ALL;
option (google.protobuf.FileOptions.features).default_symbol_visibility = LOCAL_ALL;
option (google.protobuf.FileOptions.features).utf8_validation = NONE;
message Outer {
  message Nested {}
}
`),
			}),
			IncludeStandardImports: true,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    false,
		})
		if err != nil {
			t.Fatalf("vis.proto Compile failed: %v", err)
		}
		rtFeats := visRes.DescriptorSet().GetFile()[0].GetOptions().GetFeatures()
		if rtFeats == nil || rtFeats.Utf8Validation != nil || rtFeats.DefaultSymbolVisibility != nil {
			t.Fatalf("runtime FileOptions.Features = %v, want empty non-nil FeatureSet", rtFeats)
		}
		hasPath8504 := false
		for _, loc := range visRes.DescriptorSet().GetFile()[0].GetSourceCodeInfo().GetLocation() {
			if slices.Equal(loc.GetPath(), []int32{8, 50, 4}) {
				hasPath8504 = true
			}
		}
		if !hasPath8504 {
			t.Fatalf("missing SourceCodeInfo path [8, 50, 4] after Pass-1 features restore")
		}
		visDF := visRes.DirectFiles()[0].Descriptor()
		outerMD := visDF.Messages().ByName("Outer").(*descriptor.Message)
		nestedMD := outerMD.Messages().ByName("Nested").(*descriptor.Message)
		if outerMD.EffectiveVisibility() != descriptorpb.SymbolVisibility_VISIBILITY_EXPORT ||
			nestedMD.EffectiveVisibility() != descriptorpb.SymbolVisibility_VISIBILITY_EXPORT {
			t.Fatalf("EffectiveVisibility = (%v, %v), want VISIBILITY_EXPORT on both Outer and Nested",
				outerMD.EffectiveVisibility(), nestedMD.EffectiveVisibility())
		}

		// 2. Pass-2-only `FileOptions.features` (when Pass 1 did NOT touch `features`) is preserved
		// on wire descriptors while `res.Set()` / `CompiledFile.Descriptor()` resolves strictly Pass-1 features!
		p2OnlyRes, err := Compile([]string{"p2.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"p2.proto": []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).utf8_validation = NONE;
option (google.protobuf.FileOptions.features).default_symbol_visibility = LOCAL_ALL;
message Top {
  message Sub {}
  Sub sub = 1 [(google.protobuf.FieldOptions.features).message_encoding = DELIMITED, (google.protobuf.FieldOptions.features).field_presence = LEGACY_REQUIRED];
  enum E {
    option (google.protobuf.EnumOptions.features).enum_type = CLOSED;
    E_ZERO = 0;
  }
}
`),
			}),
			IncludeStandardImports: true,
			IncludeSourceInfo:      true,
		})
		if err != nil {
			t.Fatalf("p2.proto Compile failed: %v", err)
		}
		if got := p2OnlyRes.DescriptorSet().GetFile()[0].GetOptions().GetFeatures().GetUtf8Validation(); got != descriptorpb.FeatureSet_NONE {
			t.Fatalf("Pass-2-only utf8_validation = %v, want NONE", got)
		}
		p2DF := p2OnlyRes.DirectFiles()[0].Descriptor()
		topMD := p2DF.Messages().ByName("Top").(*descriptor.Message)
		if topMD.EffectiveVisibility() != descriptorpb.SymbolVisibility_VISIBILITY_EXPORT {
			t.Fatalf("Pass-2-only LOCAL_ALL mutated Top.EffectiveVisibility() = %v, want VISIBILITY_EXPORT", topMD.EffectiveVisibility())
		}
		subFD := topMD.Fields().ByName("sub")
		if subFD.Kind() != protoreflect.MessageKind || subFD.Cardinality() != protoreflect.Optional {
			t.Fatalf("Pass-2-only field features mutated sub = (%v, %v), want (MessageKind, Optional)", subFD.Kind(), subFD.Cardinality())
		}
		if topMD.Enums().ByName("E").IsClosed() {
			t.Fatal("Pass-2-only CLOSED mutated Enum.IsClosed() = true, want false")
		}
		// Prebuilt consumer using `Descriptors: p2OnlyRes.Set()` (even with IncludeSourceInfo: false forcing rebuild!)
		// must agree with source compilation that `acme.Top` is VISIBILITY_EXPORT on both `Compile` and `res.Set()`!
		usePreRes, err := Compile([]string{"use_pre.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"use_pre.proto": []byte("edition = \"2024\";\npackage other;\nimport \"p2.proto\";\nexport message Use { acme.Top t = 1; }\n"),
			}),
			Descriptors:            p2OnlyRes.Set(),
			IncludeStandardImports: true,
			IncludeImports:         true,
			IncludeSourceInfo:      false,
		})
		if err != nil {
			t.Fatalf("prebuilt compile against Pass-2-only LOCAL_ALL failed: %v", err)
		}
		rebuiltP2DF, _ := usePreRes.Set().FileByPath("p2.proto")
		if rebuiltP2DF == nil || rebuiltP2DF.Messages().ByName("Top").(*descriptor.Message).EffectiveVisibility() != descriptorpb.SymbolVisibility_VISIBILITY_EXPORT {
			t.Fatalf("rebuilt prebuilt p2.proto mutated Top.EffectiveVisibility(): %v", rebuiltP2DF)
		}

		// 2b. Pass-2-only `FIELD_PRESENCE_UNKNOWN`, `default` + Pass-2 `IMPLICIT`, and `proto3` Pass-2 `features = {}`
		// must all succeed in strict `Compile` (matching reference compiler) without failing `descriptor.BuildFile`!
		for _, okCase := range []struct {
			name string
			src  string
		}{
			{
				name: "pass2_unknown_feature_sentinel",
				src: `edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).field_presence = FIELD_PRESENCE_UNKNOWN;
export message M { string s = 1; }
`,
			},
			{
				name: "default_with_pass2_implicit_presence",
				src: `edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
message M {
  int32 x = 1 [default = 42, (google.protobuf.FieldOptions.features).field_presence = IMPLICIT];
}
`,
			},
			{
				name: "proto3_pass2_empty_features",
				src: `syntax = "proto3";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features) = {};
message M { int32 x = 1; }
`,
			},
		} {
			r, cErr := Compile([]string{"ok.proto"}, Options{
				Resolver:               source.MustNewMap(map[string][]byte{"ok.proto": []byte(okCase.src)}),
				IncludeStandardImports: true,
			})
			if cErr != nil || r == nil || r.DirectFiles()[0].Descriptor() == nil {
				t.Fatalf("%s: strict Compile failed: err=%v res=%v", okCase.name, cErr, r)
			}
		}

		// 3. `CodeOptionTarget` is suppressed on Pass-2 `FieldOptions.features` when Pass-1 `features` was set.
		if _, err := Compile([]string{"tgt.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"tgt.proto": []byte(`edition = "2024";
package acme;
import option "google/protobuf/descriptor.proto";
export message M1 {
  string a = 1 [
    features.field_presence = EXPLICIT,
    (google.protobuf.FieldOptions.features).default_symbol_visibility = LOCAL_ALL
  ];
}
`),
			}),
			IncludeStandardImports: true,
		}); err != nil {
			t.Fatalf("expected restored Pass-1 field features to suppress Pass-2 target error, got %v", err)
		}

		// 4. `CodeFeatureLifecycle` STILL rejects Pass-2 future-edition features even when Pass-1 `features` was set.
		_, lifeErr := Compile([]string{"life.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"life.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
option features.field_presence = EXPLICIT;
option (google.protobuf.FileOptions.features).enforce_naming_style = STYLE2024;
`),
			}),
			IncludeStandardImports: true,
		})
		var compErr *Error
		if !errors.As(lifeErr, &compErr) {
			t.Fatalf("expected CodeFeatureLifecycle error when Pass-2 sets 2024 feature in 2023 alongside Pass-1 features, got %v", lifeErr)
		}
		hasLifecycle := false
		for _, d := range compErr.Diagnostics() {
			if d.Code == CodeFeatureLifecycle && d.Severity == diag.SeverityError {
				hasLifecycle = true
			}
		}
		if !hasLifecycle {
			t.Fatalf("expected CodeFeatureLifecycle diagnostic, got %v", compErr.Diagnostics())
		}
	})

	t.Run("paren_message_set_wire_format_and_paren_map_features", func(t *testing.T) {
		t.Parallel()
		// 1. Parenthesized message_set_wire_format does NOT expand `max` past 2^29-1.
		_, err := Compile([]string{"ms.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"ms.proto": []byte(`syntax = "proto2";
package acme;
import "google/protobuf/descriptor.proto";
message WireSet {
  option (google.protobuf.MessageOptions.message_set_wire_format) = true;
  extensions 4 to max;
}
extend WireSet { optional WireSet ext = 1000000000; }
`),
			}),
			IncludeStandardImports: true,
		})
		if err == nil {
			t.Fatal("expected tag 1000000000 to be rejected when message_set_wire_format is parenthesized")
		}

		// 2. Parenthesized (FieldOptions.features) on map field is NOT cloned onto KvEntry.key/value.
		mapRes, err := Compile([]string{"map.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"map.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
message M {
  map<string, string> kv = 1 [(google.protobuf.FieldOptions.features).utf8_validation = NONE];
}
`),
			}),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("map compile failed: %v", err)
		}
		entryProto := mapRes.DirectFiles()[0].SourceProto().GetMessageType()[0].GetNestedType()[0]
		for _, f := range entryProto.GetField() {
			if f.GetOptions() != nil {
				t.Fatalf("MapEntry.%s unexpectedly cloned parenthesized FieldOptions.features: %v", f.GetName(), f.GetOptions())
			}
		}
	})

	t.Run("pass2_features_lifetime_checked_without_re_resolving_semantics", func(t *testing.T) {
		t.Parallel()
		// Edition 2024 semantic naming check stays STYLE2024 when FileOptions.features is parenthesized.
		_, err := Compile([]string{"ed24.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"ed24.proto": []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).enforce_naming_style = STYLE_LEGACY;
export message bad_lower {}
`),
			}),
			IncludeStandardImports: true,
		})
		if err == nil {
			t.Fatal("expected STYLE2024 naming error when FileOptions.features is parenthesized in Pass 2")
		}
	})

	t.Run("import_option_container_non_shadowing_and_package_qualification", func(t *testing.T) {
		t.Parallel()
		files := map[string][]byte{
			"item_opt.proto": []byte(`edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
import "google/protobuf/descriptor.proto";
export message outer { string decoy = 1; }
export message RelHolder {
  string s = 1;
  extend google.protobuf.MessageOptions { RelHolder rel_ext = 50055; }
}
`),
			"outer_rt.proto": []byte(`edition = "2024";
package outer;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions { int32 ok_ext = 50056; }
`),
			"main.proto": []byte(`edition = "2024";
package acme;
import "outer_rt.proto";
import option "item_opt.proto";
export message Item {
  option (acme.RelHolder.rel_ext).(acme.RelHolder.s) = "ok";
  option (outer.ok_ext) = 7;
}
`),
		}
		if _, err := Compile([]string{"main.proto"}, Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
		}); err != nil {
			t.Fatalf("expected non-shadowing import-option container compile to succeed, got %v", err)
		}
	})
}
