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
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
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
		name         string
		mainSrc      string
		wantCode     diag.Code
		wantSpanText string
	}{
		{
			name: "duplicate_scalar_option",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).i32 = 1; option (opt.h).i32 = 2; }`,
			wantCode: CodeOptionDuplicate,
		},
		{
			name: "dotted_then_aggregate_conflict",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).leaf.x = 1; option (opt.h).leaf = { y: 2 }; }`,
			wantCode: CodeOptionDuplicate,
		},
		{
			name: "aggregate_then_same_dotted_leaf_conflict",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).leaf = { x: 1 }; option (opt.h).leaf.x = 2; }`,
			wantCode: CodeOptionDuplicate,
		},
		{
			name: "drill_through_atomic_option",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).i32.sub = 1; }`,
			wantCode: CodeOptionType,
		},
		{
			name: "drill_through_repeated_message_option",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).rep_leaf.x = 1; }`,
			wantCode: CodeOptionType,
		},
		{
			name: "negative_zero_rejected_for_uint32",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).u32 = -0; }`,
			wantCode:     CodeOptionType,
			wantSpanText: "-0",
		},
		{
			name: "negative_zero_rejected_for_uint64",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).u64 = -0; }`,
			wantCode:     CodeOptionType,
			wantSpanText: "-0",
		},
		{
			name: "int32_overflow",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).i32 = 3000000000; }`,
			wantCode:     CodeOptionType,
			wantSpanText: "3000000000",
		},
		{
			name: "bool_numeric_rejected_outside_aggregate",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).flag = 1; }`,
			wantCode:     CodeOptionType,
			wantSpanText: "1",
		},
		{
			name: "bool_wrong_ident_rejected",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).flag = True; }`,
			wantCode:     CodeOptionType,
			wantSpanText: "True",
		},
		{
			name: "float_uppercase_Infinity_rejected_outside_aggregate",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).flt = Infinity; }`,
			wantCode:     CodeOptionType,
			wantSpanText: "Infinity",
		},
		{
			name: "enum_sibling_value_hint",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).color = SHADE_DARK; }`,
			wantCode:     CodeOptionType,
			wantSpanText: "SHADE_DARK",
		},
		{
			name: "message_option_non_aggregate_value",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.h).leaf = 123; }`,
			wantCode:     CodeOptionType,
			wantSpanText: "123",
		},
		{
			name: "unknown_option_error",
			mainSrc: `syntax = "proto3"; package main; import "opt.proto";
message M { option (opt.does_not_exist) = 1; }`,
			wantCode:     CodeOptionUnknown,
			wantSpanText: "(opt.does_not_exist)",
		},
		{
			name: "proto3_explicit_features_forbidden",
			mainSrc: `syntax = "proto3"; package main;
message M { string s = 1 [features.utf8_validation = NONE]; }`,
			wantCode: CodeFeatureInvalid,
		},
		{
			name: "proto3_file_explicit_features_forbidden",
			mainSrc: `syntax = "proto3"; package main;
option features.utf8_validation = NONE;
message M { string s = 1; }`,
			wantCode: CodeFeatureInvalid,
		},
		{
			name: "proto2_message_explicit_features_forbidden",
			mainSrc: `syntax = "proto2"; package main;
message M { option features.message_encoding = DELIMITED; optional int32 x = 1; }`,
			wantCode: CodeFeatureInvalid,
		},
		{
			name: "parenthesized_uninterpreted_option_reserved_rejected",
			mainSrc: `syntax = "proto2"; package main;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  optional int32 uninterpreted_option = 50099;
}
message M { option (uninterpreted_option) = 1; }`,
			wantCode: CodeOptionReservedName,
		},
		{
			name: "editions_unknown_core_feature_enum_rejected",
			mainSrc: `edition = "2024"; package main;
option features.field_presence = FIELD_PRESENCE_UNKNOWN;`,
			wantCode: CodeFeatureInvalid,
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
			matched := requireCompileErrorDiag(t, err, tc.wantCode, "main.proto")
			if tc.wantSpanText != "" {
				dg := matched[0]
				if got := tc.mainSrc[dg.Span.Start:dg.Span.End]; got != tc.wantSpanText {
					t.Fatalf("diagnostic span text = %q (%v), want %q", got, dg.Span, tc.wantSpanText)
				}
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

type disjointSubfieldValue struct {
	protoType string
	isLeafMsg bool
	litA      string
	litB      string
	orderKeyA int
	orderKeyB int
}

type disjointSubfieldPlan struct {
	stem string
	val  disjointSubfieldValue
}

func disjointSubfieldPlanGen() *rapid.Generator[disjointSubfieldPlan] {
	valGen := rapid.OneOf(
		rapid.Custom(func(rt *rapid.T) disjointSubfieldValue {
			return disjointSubfieldValue{
				protoType: "int32",
				litA:      fmt.Sprintf("%d", rapid.Int32Range(-500, 500).Draw(rt, "i32")),
				orderKeyA: rapid.IntRange(-32, 32).Draw(rt, "ord_i32"),
			}
		}),
		rapid.Custom(func(rt *rapid.T) disjointSubfieldValue {
			return disjointSubfieldValue{
				protoType: "string",
				litA:      fmt.Sprintf("%q", rapid.SampledFrom([]string{"alpha", "beta", "gamma", ""}).Draw(rt, "str")),
				orderKeyA: rapid.IntRange(-32, 32).Draw(rt, "ord_str"),
			}
		}),
		rapid.Custom(func(rt *rapid.T) disjointSubfieldValue {
			return disjointSubfieldValue{
				protoType: "bool",
				litA:      fmt.Sprintf("%v", rapid.Bool().Draw(rt, "bool")),
				orderKeyA: rapid.IntRange(-32, 32).Draw(rt, "ord_bool"),
			}
		}),
		rapid.Custom(func(rt *rapid.T) disjointSubfieldValue {
			return disjointSubfieldValue{
				protoType: "uint32",
				litA:      fmt.Sprintf("%d", rapid.Uint32Range(0, 1000).Draw(rt, "u32")),
				orderKeyA: rapid.IntRange(-32, 32).Draw(rt, "ord_u32"),
			}
		}),
		rapid.Custom(func(rt *rapid.T) disjointSubfieldValue {
			return disjointSubfieldValue{
				protoType: "LeafBox",
				isLeafMsg: true,
				litA:      fmt.Sprintf("%d", rapid.Int32Range(-100, 100).Draw(rt, "leaf_x")),
				litB:      fmt.Sprintf("%q", rapid.SampledFrom([]string{"v1", "v2", "v3"}).Draw(rt, "leaf_y")),
				orderKeyA: rapid.IntRange(-32, 32).Draw(rt, "ord_lx"),
				orderKeyB: rapid.IntRange(-32, 32).Draw(rt, "ord_ly"),
			}
		}),
	)
	return rapid.Custom(func(rt *rapid.T) disjointSubfieldPlan {
		return disjointSubfieldPlan{
			stem: protogen.IdentGen("sf").Draw(rt, "stem"),
			val:  valGen.Draw(rt, "val"),
		}
	})
}

func TestDisjointSubfieldOptionOrderInvarianceRapid(t *testing.T) {
	t.Parallel()

	subfieldsGen := rapid.SliceOfN(disjointSubfieldPlanGen(), 2, 7)

	rapid.Check(t, func(rt *rapid.T) {
		level := protogen.SyntaxLevelGen().Draw(rt, "syntax")
		pkg := protogen.QualifiedNameGen().Draw(rt, "pkg")
		plans := subfieldsGen.Draw(rt, "subfields")

		visKw := ""
		if level.SupportsVisibility() {
			visKw = "export "
		}
		fldPrefix := ""
		if level == protogen.Proto2 {
			fldPrefix = "optional "
		}

		type orderedStmt struct {
			text     string
			orderKey int
			origIdx  int
		}

		var schemaFields []string
		var canonStmts []string
		var sortable []orderedStmt
		for idx, pl := range plans {
			// Alphabetic ordinal prefix (`a`..`z`) avoids STYLE2024 underscore-before-digit violations.
			fName := fmt.Sprintf("slot_%c_%s", 'a'+idx, pl.stem)
			schemaFields = append(schemaFields, fmt.Sprintf("  %s%s %s = %d;", fldPrefix, pl.val.protoType, fName, idx+1))
			if pl.val.isLeafMsg {
				s1 := fmt.Sprintf("  option (.%s.custom_holder).%s.val_x = %s;", pkg, fName, pl.val.litA)
				s2 := fmt.Sprintf("  option (.%s.custom_holder).%s.val_y = %s;", pkg, fName, pl.val.litB)
				sortable = append(sortable,
					orderedStmt{text: s1, orderKey: pl.val.orderKeyA, origIdx: len(canonStmts)},
					orderedStmt{text: s2, orderKey: pl.val.orderKeyB, origIdx: len(canonStmts) + 1},
				)
				canonStmts = append(canonStmts, s1, s2)
			} else {
				s1 := fmt.Sprintf("  option (.%s.custom_holder).%s = %s;", pkg, fName, pl.val.litA)
				sortable = append(sortable, orderedStmt{text: s1, orderKey: pl.val.orderKeyA, origIdx: len(canonStmts)})
				canonStmts = append(canonStmts, s1)
			}
		}

		slices.SortFunc(sortable, func(a, b orderedStmt) int {
			if a.orderKey != b.orderKey {
				return a.orderKey - b.orderKey
			}
			// Reverse tie-break ensures even at shrunk orderKey == 0 the order differs from canonStmts.
			return b.origIdx - a.origIdx
		})
		permStmts := make([]string, len(sortable))
		for i, st := range sortable {
			permStmts[i] = st.text
		}

		optSchema := []byte(fmt.Sprintf(
			"%s\npackage %s;\nimport \"google/protobuf/descriptor.proto\";\n%smessage LeafBox {\n  %sint32 val_x = 1;\n  %sstring val_y = 2;\n}\n%smessage DynamicOpt {\n%s\n}\nextend google.protobuf.MessageOptions {\n  %sDynamicOpt custom_holder = 50000;\n}\n",
			level.HeaderLine(),
			pkg,
			visKw,
			fldPrefix,
			fldPrefix,
			visKw,
			strings.Join(schemaFields, "\n"),
			fldPrefix,
		))

		buildSrc := func(stmts []string) []byte {
			return []byte(fmt.Sprintf(
				"%s\npackage app.v1;\nimport \"opt.proto\";\n%smessage Target {\n%s\n  %sint32 payload = 1;\n}\n",
				level.HeaderLine(),
				visKw,
				strings.Join(stmts, "\n"),
				fldPrefix,
			))
		}

		r1, err := Compile([]string{"main.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"opt.proto":  optSchema,
				"main.proto": buildSrc(canonStmts),
			}),
			IncludeStandardImports: true,
			IncludeImports:         false,
		})
		if err != nil {
			rt.Fatalf("canonical order compile failed: %v\nopt:\n%s\nmain:\n%s", err, optSchema, buildSrc(canonStmts))
		}
		r2, err := Compile([]string{"main.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"opt.proto":  optSchema,
				"main.proto": buildSrc(permStmts),
			}),
			IncludeStandardImports: true,
			IncludeImports:         false,
		})
		if err != nil {
			rt.Fatalf("permuted order compile failed: %v\nmain:\n%s", err, buildSrc(permStmts))
		}

		m1 := hydrateWithTypes(rt, r1, r1.Set().Types())
		m2 := hydrateWithTypes(rt, r2, r1.Set().Types())
		if !proto.Equal(m1, m2) {
			rt.Fatalf("permuted disjoint subfield options produced different MessageOptions:\ngot:  %v\nwant: %v", m2, m1)
		}
	})
}

func hydrateWithTypes(rt *rapid.T, r *Result, types *descriptor.Types) proto.Message {
	rt.Helper()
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
			var compErr *Error
			if !errors.As(err, &compErr) || res != nil {
				t.Fatalf("expected strict *compile.Error and nil res for %s, got res=%v err=%T (%v)", tc.name, res, err, err)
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
	var compErr *Error
	if !errors.As(err, &compErr) {
		t.Fatalf("expected *compile.Error on invalid UTF-8 string option, got %T (%v)", err, err)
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

func TestOptionNameParenthesizationAndContainerFaults(t *testing.T) {
	t.Parallel()

	itemOptDep := []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
export message Item {
  export message Nested { int32 z = 1; }
  string s = 1;
  extend google.protobuf.MessageOptions {
    Item rel_ext = 50088;
  }
}
`)

	cases := []struct {
		name       string
		src        string
		extraFiles map[string][]byte
		wantCode   diag.Code
	}{
		{
			name: "wrong_container_parenthesized_regular_field_at_message_options_root",
			src: `syntax = "proto3";
package acme;
message Other { int32 bar = 1; }
message Use { option (Other.bar) = 1; }
`,
			wantCode: CodeOptionType,
		},
		{
			name: "enclosing_message_field_referenced_as_option_inside_nested_message",
			src: `syntax = "proto3";
package acme;
message Outer {
  string tag = 1;
  message Inner { option (tag) = "hi"; }
}
`,
			wantCode: CodeOptionType,
		},
		{
			name: "wrong_container_parenthesized_regular_field_on_custom_option_submessage",
			src: `syntax = "proto3";
package acme;
import "google/protobuf/descriptor.proto";
message Sub { int32 a = 1; }
message Wrong { int32 b = 1; }
extend google.protobuf.MessageOptions { Sub cfg = 50001; }
message Use { option (cfg).(Wrong.b) = 1; }
`,
			wantCode: CodeOptionType,
		},
		{
			name: "same_file_file_options_extension_under_features",
			src: `edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
extend google.protobuf.FileOptions { int32 not_a_feature = 50009; }
option features.(not_a_feature) = 1;
`,
			wantCode: CodeOptionType,
		},
		{
			name: "wrong_container_regular_field_under_features",
			src: `edition = "2023";
package acme;
message Wrong { int32 f = 1; }
option features.(Wrong.f) = 1;
`,
			wantCode: CodeOptionType,
		},
		{
			name: "same_file_featureset_extension_under_pass1_features",
			src: `edition = "2024";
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
`,
			wantCode: CodeFeatureSameFile,
		},
		{
			name: "duplicate_parenthesized_java_package",
			src: `edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.java_package) = "com.a";
option (google.protobuf.FileOptions.java_package) = "com.b";
`,
			wantCode: CodeOptionDuplicate,
		},
		{
			name: "duplicate_parenthesized_features_field_presence",
			src: `edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).field_presence = IMPLICIT;
option (google.protobuf.FileOptions.features).field_presence = EXPLICIT;
`,
			wantCode: CodeOptionDuplicate,
		},
		{
			name: "duplicate_parenthesized_field_deprecated",
			src: `edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
message M { int32 x = 1 [(google.protobuf.FieldOptions.deprecated) = false, (google.protobuf.FieldOptions.deprecated) = true]; }
`,
			wantCode: CodeOptionDuplicate,
		},
		{
			name: "unparenthesized_reserved_uninterpreted_option",
			src: `syntax = "proto3";
package acme;
option uninterpreted_option = {};
`,
			wantCode: CodeOptionReservedName,
		},
		{
			name: "pass2_featureset_lifetime_violation_in_proto3",
			src: `syntax = "proto3";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).field_presence = IMPLICIT;
`,
			wantCode: CodeFeatureLifecycle,
		},
		{
			name: "option_only_message_container_rejected_as_runtime_type",
			src: `edition = "2024";
package acme;
import option "item_opt.proto";
export message Use {
  Item.Nested leaked = 1;
}
`,
			extraFiles: map[string][]byte{"item_opt.proto": itemOptDep},
			wantCode:   CodeSymbolNotImported,
		},
		{
			name: "option_only_message_container_rejected_as_unprefixed_aggregate",
			src: `edition = "2024";
package acme;
import option "item_opt.proto";
export message Use {
  option (Item.rel_ext).s = "no";
}
`,
			extraFiles: map[string][]byte{"item_opt.proto": itemOptDep},
			wantCode:   CodeOptionUnknown,
		},
	}

	for _, nonExt := range []string{"acme", "acme.Msg", "acme.En", "acme.EN_ZERO", "acme.Svc"} {
		cases = append(cases, struct {
			name       string
			src        string
			extraFiles map[string][]byte
			wantCode   diag.Code
		}{
			name: "non_extension_symbol_in_parens_" + strings.ReplaceAll(nonExt, ".", "_"),
			src: fmt.Sprintf(`syntax = "proto3";
package acme;
message Msg { int32 x = 1; }
enum En { EN_ZERO = 0; }
service Svc { rpc Call(Msg) returns (Msg); }
option (%s) = 1;
`, nonExt),
			wantCode: CodeOptionUnknown,
		})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := map[string][]byte{"fault.proto": []byte(tc.src)}
			for k, v := range tc.extraFiles {
				files[k] = v
			}
			_, err := Compile([]string{"fault.proto"}, Options{
				Resolver:               source.MustNewMap(files),
				IncludeStandardImports: true,
			})
			var compErr *Error
			if !errors.As(err, &compErr) {
				t.Fatalf("expected *compile.Error (%v), got %v", tc.wantCode, err)
			}
			requireCompileErrorDiag(t, err, tc.wantCode, "fault.proto")
			if tc.wantCode == CodeOptionType {
				for _, dg := range compErr.Diagnostics() {
					if dg.Code == CodeFeatureSameFile {
						t.Fatalf("emitted spurious CodeFeatureSameFile before container check: %+v", compErr.Diagnostics())
					}
				}
			}
		})
	}
}

type optionParenLeafSpec struct {
	stem      string
	val       int32
	pSubMode  int
	pLeafMode int
}

type optionParenValidPlan struct {
	level        protogen.SyntaxLevel
	pkg          string
	leaves       []optionParenLeafSpec
	pJava        int
	pAllowAlias  int
	pMsgDep      int
	pFldDep      int
	pFeat        int
	pMapFeat     int
	pRelExtLead  int
	pRelSubLead  int
	useRelOptDep bool
}

type optionParenFaultPlan struct {
	files    map[string][]byte
	wantCode diag.Code
}

type optionParenCase struct {
	isFault bool
	valid   optionParenValidPlan
	fault   optionParenFaultPlan
}

func formatOptionNamePart(pkg, container, field string, mode int) string {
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

func nonSelfShadowingPkgGen() *rapid.Generator[string] {
	segGen := rapid.SampledFrom([]string{"acme", "core", "api", "service", "model", "v1", "v2"})
	return rapid.Custom(func(rt *rapid.T) string {
		segs := rapid.SliceOfNDistinct(segGen, 1, 3, rapid.ID[string]).Draw(rt, "pkg_segs")
		return strings.Join(segs, ".")
	})
}

func validOptionParenCaseGen() *rapid.Generator[optionParenCase] {
	mode02 := rapid.SampledFrom([]int{0, 1, 2})
	mode03 := rapid.SampledFrom([]int{0, 1, 2, 3})
	mode12 := rapid.SampledFrom([]int{1, 2})
	pkgGen := nonSelfShadowingPkgGen()

	leafGen := rapid.Custom(func(rt *rapid.T) optionParenLeafSpec {
		return optionParenLeafSpec{
			stem:      protogen.IdentGen("lf").Draw(rt, "leaf_stem"),
			val:       rapid.Int32Range(-200, 200).Draw(rt, "leaf_val"),
			pSubMode:  mode03.Draw(rt, "p_sub"),
			pLeafMode: mode03.Draw(rt, "p_leaf"),
		}
	})

	return rapid.Custom(func(rt *rapid.T) optionParenCase {
		return optionParenCase{
			valid: optionParenValidPlan{
				level:        protogen.SyntaxLevelGen().Draw(rt, "syntax"),
				pkg:          pkgGen.Draw(rt, "pkg"),
				leaves:       rapid.SliceOfN(leafGen, 1, 4).Draw(rt, "leaves"),
				pJava:        mode02.Draw(rt, "pJava"),
				pAllowAlias:  mode02.Draw(rt, "pAllowAlias"),
				pMsgDep:      mode02.Draw(rt, "pMsgDep"),
				pFldDep:      mode02.Draw(rt, "pFldDep"),
				pFeat:        mode02.Draw(rt, "pFeat"),
				pMapFeat:     mode02.Draw(rt, "pMapFeat"),
				pRelExtLead:  mode12.Draw(rt, "pRelExtLead"),
				pRelSubLead:  mode12.Draw(rt, "pRelSubLead"),
				useRelOptDep: rapid.Bool().Draw(rt, "useRelOptDep"),
			},
		}
	})
}

func faultyOptionParenCaseGen() *rapid.Generator[optionParenCase] {
	pkgGen := nonSelfShadowingPkgGen()

	wrongContainerGen := rapid.Custom(func(rt *rapid.T) optionParenCase {
		level := protogen.SyntaxLevelGen().Draw(rt, "syntax")
		pkg := pkgGen.Draw(rt, "pkg")
		fld := protogen.IdentGen("bar").Draw(rt, "fld")
		vis := ""
		if level.SupportsVisibility() {
			vis = "export "
		}
		lbl := ""
		if level == protogen.Proto2 {
			lbl = "optional "
		}
		src := fmt.Sprintf(
			"%s\npackage %s;\nimport \"google/protobuf/descriptor.proto\";\n%smessage Sub {\n  %sint32 ok = 1;\n}\n%smessage Wrong {\n  %sint32 %s = 1;\n}\nextend google.protobuf.MessageOptions {\n  %sSub cfg = 50001;\n}\n%smessage Use {\n  option (%s.cfg).(%s.Wrong.%s) = 1;\n}\n",
			level.HeaderLine(), pkg, vis, lbl, vis, lbl, fld, lbl, vis, pkg, pkg, fld,
		)
		return optionParenCase{
			isFault: true,
			fault: optionParenFaultPlan{
				files:    map[string][]byte{"fault.proto": []byte(src)},
				wantCode: CodeOptionType,
			},
		}
	})

	dupSubfieldGen := rapid.Custom(func(rt *rapid.T) optionParenCase {
		level := protogen.SyntaxLevelGen().Draw(rt, "syntax")
		pkg := pkgGen.Draw(rt, "pkg")
		subfields := rapid.SliceOfN(protogen.IdentGen("dup"), 1, 3).Draw(rt, "dup_subfields")
		pMode1 := rapid.SampledFrom([]int{0, 1, 2, 3}).Draw(rt, "p1")
		pMode2 := rapid.SampledFrom([]int{0, 1, 2, 3}).Draw(rt, "p2")
		vis := ""
		if level.SupportsVisibility() {
			vis = "export "
		}
		lbl := ""
		if level == protogen.Proto2 {
			lbl = "optional "
		}
		var decls []string
		for idx, sf := range subfields {
			decls = append(decls, fmt.Sprintf("  %sint32 slot_%c_%s = %d;", lbl, 'a'+idx, sf, idx+1))
		}
		targetName := fmt.Sprintf("slot_a_%s", subfields[0])
		opt1 := formatOptionNamePart(pkg, "Holder", targetName, pMode1)
		opt2 := formatOptionNamePart(pkg, "Holder", targetName, pMode2)
		src := fmt.Sprintf(
			"%s\npackage %s;\nimport \"google/protobuf/descriptor.proto\";\n%smessage Holder {\n%s\n}\nextend google.protobuf.MessageOptions {\n  %sHolder cfg = 50002;\n}\n%smessage Use {\n  option (%s.cfg).%s = 1;\n  option (%s.cfg).%s = 2;\n}\n",
			level.HeaderLine(), pkg, vis, strings.Join(decls, "\n"), lbl, vis, pkg, opt1, pkg, opt2,
		)
		return optionParenCase{
			isFault: true,
			fault: optionParenFaultPlan{
				files:    map[string][]byte{"fault.proto": []byte(src)},
				wantCode: CodeOptionDuplicate,
			},
		}
	})

	nonExtSymbolGen := rapid.Custom(func(rt *rapid.T) optionParenCase {
		level := protogen.SyntaxLevelGen().Draw(rt, "syntax")
		pkg := pkgGen.Draw(rt, "pkg")
		which := rapid.SampledFrom([]int{0, 1, 2, 3}).Draw(rt, "non_ext_kind")
		vis := ""
		if level.SupportsVisibility() {
			vis = "export "
		}
		lbl := ""
		if level == protogen.Proto2 {
			lbl = "optional "
		}
		targets := []string{pkg, pkg + ".MsgAlpha", pkg + ".KindAlpha", pkg + ".KIND_ALPHA_ZERO"}
		src := fmt.Sprintf(
			"%s\npackage %s;\n%smessage MsgAlpha {\n  %sint32 id = 1;\n}\n%senum KindAlpha {\n  KIND_ALPHA_ZERO = 0;\n}\noption (%s) = 1;\n",
			level.HeaderLine(), pkg, vis, lbl, vis, targets[which],
		)
		return optionParenCase{
			isFault: true,
			fault: optionParenFaultPlan{
				files:    map[string][]byte{"fault.proto": []byte(src)},
				wantCode: CodeOptionUnknown,
			},
		}
	})

	optDepLeakGen := rapid.Custom(func(rt *rapid.T) optionParenCase {
		edLevel := rapid.SampledFrom([]protogen.SyntaxLevel{protogen.Edition2024, protogen.Edition2026}).Draw(rt, "ed24_plus")
		pkg := pkgGen.Draw(rt, "pkg")
		fld := protogen.IdentGen("sec").Draw(rt, "fld")
		leakType := rapid.Bool().Draw(rt, "leak_type")
		depSrc := fmt.Sprintf(
			"%s\npackage %s;\nimport \"google/protobuf/descriptor.proto\";\nexport message OptOnly {\n  string %s = 1;\n  extend google.protobuf.MessageOptions {\n    OptOnly rel_ext = 50088;\n  }\n}\n",
			edLevel.HeaderLine(), pkg, fld,
		)
		var appSrc string
		wantCode := CodeOptionUnknown
		if leakType {
			appSrc = fmt.Sprintf("%s\npackage %s;\nimport option \"item_opt.proto\";\nexport message Use {\n  OptOnly leaked = 1;\n}\n", edLevel.HeaderLine(), pkg)
			wantCode = CodeSymbolNotImported
		} else {
			appSrc = fmt.Sprintf("%s\npackage %s;\nimport option \"item_opt.proto\";\nexport message Use {\n  option (OptOnly.rel_ext).%s = \"no\";\n}\n", edLevel.HeaderLine(), pkg, fld)
		}
		return optionParenCase{
			isFault: true,
			fault: optionParenFaultPlan{
				files: map[string][]byte{
					"item_opt.proto": []byte(depSrc),
					"fault.proto":    []byte(appSrc),
				},
				wantCode: wantCode,
			},
		}
	})

	return rapid.OneOf(wrongContainerGen, dupSubfieldGen, nonExtSymbolGen, optDepLeakGen)
}

func TestOptionNameParenthesizationAndContainerDifferentialRapid(t *testing.T) {
	t.Parallel()

	caseGen := rapid.OneOf(validOptionParenCaseGen(), faultyOptionParenCaseGen())

	rapid.Check(t, func(rt *rapid.T) {
		tc := caseGen.Draw(rt, "case")
		if tc.isFault {
			_, err := Compile([]string{"fault.proto"}, Options{
				Resolver:               source.MustNewMap(tc.fault.files),
				IncludeStandardImports: true,
			})
			requireCompileErrorDiag(rt, err, tc.fault.wantCode, "fault.proto")
			return
		}

		vp := tc.valid
		level := vp.level
		pkg := vp.pkg
		visKw := ""
		if level.SupportsVisibility() {
			visKw = "export "
		}
		optLabel := ""
		if level == protogen.Proto2 {
			optLabel = "optional "
		}
		useRelOptDep := vp.useRelOptDep && level.SupportsOptionImport()

		optDepFiles := map[string][]byte{}
		if useRelOptDep {
			optDepFiles["item_opt.proto"] = []byte(fmt.Sprintf(`%s
package %s;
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
`, level.HeaderLine(), pkg))
		}

		buildApp := func(canonical bool) []byte {
			m := func(v int) int {
				if canonical {
					return 0
				}
				return v
			}
			var b strings.Builder
			b.WriteString(level.HeaderLine() + "\npackage " + pkg + ";\n")
			b.WriteString("import \"google/protobuf/descriptor.proto\";\n")
			if useRelOptDep {
				b.WriteString("import option \"item_opt.proto\";\n")
			}
			b.WriteString(visKw + "message Leaf {\n  " + optLabel + "int32 val = 1;\n}\n")
			b.WriteString(visKw + "message Sub {\n")
			for idx, lf := range vp.leaves {
				fmt.Fprintf(&b, "  %sLeaf slot_%c_%s = %d;\n", optLabel, 'a'+idx, lf.stem, idx+1)
			}
			b.WriteString("}\n")
			b.WriteString("extend google.protobuf.MessageOptions {\n  " + optLabel + "Sub cfg = 50001;\n}\n")
			b.WriteString(fmt.Sprintf("option %s = \"com.acme.gen\";\n",
				formatOptionNamePart("google.protobuf", "FileOptions", "java_package", m(vp.pJava))))
			if level.IsEditions() {
				b.WriteString(fmt.Sprintf("option features.%s = IMPLICIT;\n",
					formatOptionNamePart("google.protobuf", "FeatureSet", "field_presence", m(vp.pFeat))))
			}
			if level == protogen.Proto2 {
				b.WriteString("message WireSet {\n")
				b.WriteString("  option message_set_wire_format = true;\n")
				b.WriteString("  extensions 4 to max;\n}\n")
				b.WriteString("extend WireSet {\n  optional Sub ws_ext = 1000000000;\n}\n")
			}
			b.WriteString(visKw + "enum Status {\n")
			b.WriteString(fmt.Sprintf("  option %s = true;\n",
				formatOptionNamePart("google.protobuf", "EnumOptions", "allow_alias", m(vp.pAllowAlias))))
			b.WriteString("  STATUS_ZERO = 0;\n  STATUS_ALIAS = 0;\n}\n")
			b.WriteString(visKw + "message Item {\n")
			b.WriteString(fmt.Sprintf("  option %s = true;\n",
				formatOptionNamePart("google.protobuf", "MessageOptions", "deprecated", m(vp.pMsgDep))))
			for idx, lf := range vp.leaves {
				slotName := fmt.Sprintf("slot_%c_%s", 'a'+idx, lf.stem)
				b.WriteString(fmt.Sprintf("  option (%s.cfg).%s.%s = %d;\n",
					pkg,
					formatOptionNamePart(pkg, "Sub", slotName, m(lf.pSubMode)),
					formatOptionNamePart(pkg, "Leaf", "val", m(lf.pLeafMode)),
					lf.val,
				))
			}
			if useRelOptDep {
				if canonical {
					fmt.Fprintf(&b, "  option (%s.RelHolder.rel_ext).s = \"ok\";\n", pkg)
					fmt.Fprintf(&b, "  option (%s.RelWrap.wrap_ext) = { [%s.RelHolder.rel_agg]: { s: \"agg\" } };\n", pkg, pkg)
				} else {
					b.WriteString(fmt.Sprintf("  option %s.%s = \"ok\";\n",
						formatOptionNamePart(pkg, "RelHolder", "rel_ext", vp.pRelExtLead),
						formatOptionNamePart(pkg, "RelHolder", "s", vp.pRelSubLead)))
					b.WriteString(fmt.Sprintf("  option %s = { [%s.RelHolder.rel_agg]: { s: \"agg\" } };\n",
						formatOptionNamePart(pkg, "RelWrap", "wrap_ext", vp.pRelExtLead), pkg))
				}
			}
			b.WriteString(fmt.Sprintf("  %sint32 id = 1 [%s = true];\n",
				optLabel, formatOptionNamePart("google.protobuf", "FieldOptions", "deprecated", m(vp.pFldDep))))
			if level.IsEditions() {
				b.WriteString(fmt.Sprintf("  map<string, string> kv = 2 [features.%s = NONE];\n",
					formatOptionNamePart("google.protobuf", "FeatureSet", "utf8_validation", m(vp.pMapFeat))))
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

		canonSrc := buildApp(true)
		canonRes, err := Compile([]string{"app.proto"}, Options{
			Resolver:               source.MustNewMap(makeMap(canonSrc)),
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatalf("canonical Compile failed: %v\nsource:\n%s", err, canonSrc)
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
		if level.IsEditions() {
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
		var msCompErr *Error
		if !errors.As(err, &msCompErr) || !slices.ContainsFunc(msCompErr.Diagnostics(), func(d diag.Diagnostic) bool {
			return d.Code == CodeExtensionNumberOutBounds
		}) {
			t.Fatalf("expected CodeExtensionNumberOutBounds when message_set_wire_format is parenthesized, got %v", err)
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
		var ed24CompErr *Error
		if !errors.As(err, &ed24CompErr) || !slices.ContainsFunc(ed24CompErr.Diagnostics(), func(d diag.Diagnostic) bool {
			return d.Code == CodeNamingStyle
		}) {
			t.Fatalf("expected CodeNamingStyle when FileOptions.features is parenthesized in Pass 2, got %v", err)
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

func TestSchemaExtResolverWKTShadowingAndNilFileFallback(t *testing.T) {
	t.Parallel()

	resolver := source.MustNewMap(map[string][]byte{
		// Shadow google/protobuf/go_features.proto with a non-canonical schema omitting pb.go (tag 1002).
		"google/protobuf/go_features.proto": []byte(`edition = "2023";
package pb;
message CustomGoShadow {
  int32 custom_flag = 1;
}
`),
		"shadowed_app.proto": []byte(`edition = "2023";
package app;
import "google/protobuf/go_features.proto";
message ShadowedUser {
  pb.CustomGoShadow shadow = 1;
}
`),
		"unshadowed_app.proto": []byte(`edition = "2023";
package app;
import "google/protobuf/cpp_features.proto";
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  string custom_label = 50077;
}
message UnshadowedUser {
  option (app.custom_label) = "hello";
  int32 id = 1;
}
`),
	})

	entries := []string{"shadowed_app.proto", "unshadowed_app.proto"}
	closure, loadDiags := loadClosure(entries, resolver, closureOptions{
		IncludeStandardImports: true,
	})
	cs := newCompilerState(closure, lowerConfig{
		includeStd: true,
	}, loadDiags)
	cs.lowerAndLinkAll()
	cs.evaluateOptionsAndValidateAll()
	for _, dg := range cs.bag.Sorted() {
		if dg.Severity == diag.SeverityError {
			t.Fatalf("unexpected compile diagnostic: %v", dg)
		}
	}

	shadowedLow := cs.filesByPath["shadowed_app.proto"]
	unshadowedLow := cs.filesByPath["unshadowed_app.proto"]
	if shadowedLow == nil || unshadowedLow == nil {
		t.Fatalf("missing lowered files: shadowed=%v unshadowed=%v", shadowedLow, unshadowedLow)
	}

	// Verify WKT-shadowing predicate across shadowed, canonical-imported, unimported, nil, and empty-path inputs.
	if !cs.isWKTShadowedInClosure(shadowedLow, "google/protobuf/go_features.proto") {
		t.Fatal("expected go_features.proto to be detected as shadowed in shadowed_app.proto closure")
	}
	if cs.isWKTShadowedInClosure(shadowedLow, "google/protobuf/cpp_features.proto") {
		t.Fatal("did not expect cpp_features.proto to be shadowed in shadowed_app.proto closure")
	}
	if cs.isWKTShadowedInClosure(unshadowedLow, "google/protobuf/go_features.proto") {
		t.Fatal("did not expect go_features.proto to be shadowed in unshadowed_app.proto closure")
	}
	if cs.isWKTShadowedInClosure(unshadowedLow, "google/protobuf/cpp_features.proto") {
		t.Fatal("canonical cpp_features.proto import must not be reported as shadowed")
	}
	if cs.isWKTShadowedInClosure(nil, "google/protobuf/go_features.proto") ||
		cs.isWKTShadowedInClosure(&loweredFile{}, "google/protobuf/go_features.proto") ||
		cs.isWKTShadowedInClosure(shadowedLow, "") {
		t.Fatal("nil loweredFile or empty wktPath must not report WKT shadowing")
	}

	canonGoXT, err := wkt.Types().FindExtensionByName("pb.go")
	if err != nil {
		t.Fatalf("wkt.Types().FindExtensionByName(pb.go): %v", err)
	}
	goExtNum := canonGoXT.TypeDescriptor().Number()

	// Build a FeatureSet carrying raw unknown wire bytes for canonical pb.go (tag 1002).
	var goSubWire []byte
	goSubWire = protowire.AppendTag(goSubWire, 1, protowire.VarintType)
	goSubWire = protowire.AppendVarint(goSubWire, 1)
	var goFSWire []byte
	goFSWire = protowire.AppendTag(goFSWire, goExtNum, protowire.BytesType)
	goFSWire = protowire.AppendBytes(goFSWire, goSubWire)
	rawGoFS := &descriptorpb.FeatureSet{}
	if err := (proto.UnmarshalOptions{Resolver: (*protoregistry.Types)(nil)}).Unmarshal(goFSWire, rawGoFS); err != nil {
		t.Fatalf("Unmarshal rawGoFS: %v", err)
	}

	// 1. Shadowed closure must NOT fall through to wkt.Types() for pb.go by name, number, or option hydration.
	shadowedRes := cs.extResolverForFile(shadowedLow)
	if xt, err := shadowedRes.FindExtensionByName("pb.go"); !errors.Is(err, protoregistry.NotFound) || xt != nil {
		t.Fatalf("shadowed FindExtensionByName(pb.go) = (%v, %v), want (nil, NotFound)", xt, err)
	}
	if xt, err := shadowedRes.FindExtensionByNumber("google.protobuf.FeatureSet", goExtNum); !errors.Is(err, protoregistry.NotFound) || xt != nil {
		t.Fatalf("shadowed FindExtensionByNumber(FeatureSet, %d) = (%v, %v), want (nil, NotFound)", goExtNum, xt, err)
	}
	// Non-shadowed canonical WKT extension (pb.cpp = 1000) remains resolvable for shadowedLow.
	if xt, err := shadowedRes.FindExtensionByName("pb.cpp"); err != nil || xt == nil || xt.TypeDescriptor().FullName() != "pb.cpp" {
		t.Fatalf("shadowed FindExtensionByName(pb.cpp) = (%v, %v), want pb.cpp", xt, err)
	}
	if xt, err := shadowedRes.FindExtensionByNumber("google.protobuf.FeatureSet", 1000); err != nil || xt == nil || xt.TypeDescriptor().FullName() != "pb.cpp" {
		t.Fatalf("shadowed FindExtensionByNumber(FeatureSet, 1000) = (%v, %v), want pb.cpp", xt, err)
	}
	// Non-existent extension on shadowedLow returns NotFound immediately.
	if xt, err := shadowedRes.FindExtensionByName("app.no_such_ext"); !errors.Is(err, protoregistry.NotFound) || xt != nil {
		t.Fatalf("shadowed FindExtensionByName(unknown) = (%v, %v), want (nil, NotFound)", xt, err)
	}
	if xt, err := shadowedRes.FindExtensionByNumber("google.protobuf.FeatureSet", 59999); !errors.Is(err, protoregistry.NotFound) || xt != nil {
		t.Fatalf("shadowed FindExtensionByNumber(unknown) = (%v, %v), want (nil, NotFound)", xt, err)
	}

	shadowedDyn, ok := cs.hydrateOptionsToDynamicForFile(shadowedLow, rawGoFS)
	if !ok {
		t.Fatal("hydrateOptionsToDynamicForFile(shadowedLow, rawGoFS) returned ok=false")
	}
	if shadowedDyn.Has(canonGoXT.TypeDescriptor()) || len(shadowedDyn.GetUnknown()) == 0 {
		t.Fatalf("shadowed option hydration leaked canonical pb.go extension: has=%v unknown=%x",
			shadowedDyn.Has(canonGoXT.TypeDescriptor()), shadowedDyn.GetUnknown())
	}

	// Paired control: unshadowed closure resolves pb.go by name, number, and option hydration.
	unshadowedRes := cs.extResolverForFile(unshadowedLow)
	if xt, err := unshadowedRes.FindExtensionByName("pb.go"); err != nil || xt == nil || xt.TypeDescriptor().FullName() != "pb.go" {
		t.Fatalf("unshadowed FindExtensionByName(pb.go) = (%v, %v), want pb.go", xt, err)
	}
	if xt, err := unshadowedRes.FindExtensionByNumber("google.protobuf.FeatureSet", goExtNum); err != nil || xt == nil || xt.TypeDescriptor().FullName() != "pb.go" {
		t.Fatalf("unshadowed FindExtensionByNumber(FeatureSet, %d) = (%v, %v), want pb.go", goExtNum, xt, err)
	}
	unshadowedDyn, ok := cs.hydrateOptionsToDynamicForFile(unshadowedLow, rawGoFS)
	if !ok {
		t.Fatal("hydrateOptionsToDynamicForFile(unshadowedLow, rawGoFS) returned ok=false")
	}
	if !unshadowedDyn.Has(canonGoXT.TypeDescriptor()) || len(unshadowedDyn.GetUnknown()) != 0 {
		t.Fatalf("unshadowed option hydration failed to decode pb.go: has=%v unknown=%x",
			unshadowedDyn.Has(canonGoXT.TypeDescriptor()), unshadowedDyn.GetUnknown())
	}

	// 2. extResolverForFile(nil) resolves schema extensions via lookupExtensionDescriptorInClosure's
	// and lookupExtensionByNumberInClosure's low == nil fallback closures, and falls back to wkt.Types().
	nilFileRes := cs.extResolverForFile(nil)
	xtByName, err := nilFileRes.FindExtensionByName("app.custom_label")
	if err != nil || xtByName == nil || xtByName.TypeDescriptor().FullName() != "app.custom_label" || xtByName.TypeDescriptor().Number() != 50077 {
		t.Fatalf("nil-file FindExtensionByName(app.custom_label) = (%v, %v)", xtByName, err)
	}
	xtByNum, err := nilFileRes.FindExtensionByNumber("google.protobuf.MessageOptions", 50077)
	if err != nil || xtByNum == nil || xtByNum.TypeDescriptor().FullName() != "app.custom_label" {
		t.Fatalf("nil-file FindExtensionByNumber(MessageOptions, 50077) = (%v, %v)", xtByNum, err)
	}

	// Hydrating MessageOptions with low == nil (via hydrateOptionsToDynamicForFile) resolves the schema extension.
	msgOpts := unshadowedLow.fdp.GetMessageType()[0].GetOptions()
	nilHydrated, ok := cs.hydrateOptionsToDynamicForFile(nil, msgOpts)
	if !ok || nilHydrated.Get(xtByName.TypeDescriptor()).String() != "hello" {
		t.Fatalf("hydrateOptionsToDynamicForFile(nil, msgOpts) = (ok=%v, val=%v), want \"hello\"", ok, nilHydrated)
	}

	// Seed extTypesByFull with dynamicpb.NewExtensionType(xd) (distinct concrete ExtensionType
	// from descriptor.NewExtensionType) and verify exact pointer/interface identity got == seededXT
	// across FindExtensionByName and FindExtensionByNumber for both r.low != nil and r.low == nil.
	customLabelXD := cs.lookupExtensionDescriptorInClosure(unshadowedLow, "app.custom_label")
	if customLabelXD == nil {
		t.Fatal("missing app.custom_label ExtensionDescriptor in unshadowedLow closure")
	}
	seededXT := dynamicpb.NewExtensionType(customLabelXD)
	cs.extTypesByFull["app.custom_label"] = seededXT
	for _, resolverCase := range []struct {
		name string
		res  protoregistry.ExtensionTypeResolver
	}{
		{name: "with_file", res: unshadowedRes},
		{name: "nil_file", res: nilFileRes},
	} {
		gotByName, err := resolverCase.res.FindExtensionByName("app.custom_label")
		if err != nil || gotByName != seededXT {
			t.Fatalf("%s FindExtensionByName(seededXT) = (%#v, %v), want exact seededXT %#v", resolverCase.name, gotByName, err, seededXT)
		}
		gotByNum, err := resolverCase.res.FindExtensionByNumber("google.protobuf.MessageOptions", 50077)
		if err != nil || gotByNum != seededXT {
			t.Fatalf("%s FindExtensionByNumber(seededXT) = (%#v, %v), want exact seededXT %#v", resolverCase.name, gotByNum, err, seededXT)
		}
	}

	// Paired mismatched-descriptor negative control and cache-eviction fallback.
	cs.extTypesByFull["app.custom_label"] = canonGoXT
	if xt, err := unshadowedRes.FindExtensionByName("app.custom_label"); err != nil || xt == nil || xt == canonGoXT || xt.TypeDescriptor().FullName() != "app.custom_label" {
		t.Fatalf("unshadowed FindExtensionByName with colliding cache entry = (%v, %v)", xt, err)
	}
	if xt, err := unshadowedRes.FindExtensionByNumber("google.protobuf.MessageOptions", 50077); err != nil || xt == nil || xt == canonGoXT || xt.TypeDescriptor().FullName() != "app.custom_label" {
		t.Fatalf("unshadowed FindExtensionByNumber with colliding cache entry = (%v, %v)", xt, err)
	}
	if xt, err := nilFileRes.FindExtensionByNumber("google.protobuf.MessageOptions", 50077); err != nil || xt == nil || xt == canonGoXT || xt.TypeDescriptor().FullName() != "app.custom_label" {
		t.Fatalf("nil-file FindExtensionByNumber with colliding cache entry = (%v, %v)", xt, err)
	}
	delete(cs.extTypesByFull, "app.custom_label")
	if xt, err := nilFileRes.FindExtensionByName("app.custom_label"); err != nil || xt == nil || xt == seededXT || xt.TypeDescriptor().FullName() != "app.custom_label" {
		t.Fatalf("nil-file FindExtensionByName after cache eviction = (%v, %v)", xt, err)
	}
	delete(cs.extTypesByFull, "app.custom_label")
	if xt, err := nilFileRes.FindExtensionByNumber("google.protobuf.MessageOptions", 50077); err != nil || xt == nil || xt == seededXT || xt.TypeDescriptor().FullName() != "app.custom_label" {
		t.Fatalf("nil-file FindExtensionByNumber after cache eviction = (%v, %v)", xt, err)
	}

	// Verify wkt.Types() fallback when r.low == nil, r.low.lf == nil, or r.cs == nil.
	for _, fallbackRes := range []protoregistry.ExtensionTypeResolver{
		nilFileRes,
		cs.extResolverForFile(&loweredFile{}),
		schemaExtResolver{},
	} {
		if xt, err := fallbackRes.FindExtensionByName("pb.go"); err != nil || xt == nil || xt.TypeDescriptor().FullName() != "pb.go" {
			t.Fatalf("fallback FindExtensionByName(pb.go) = (%v, %v)", xt, err)
		}
		if xt, err := fallbackRes.FindExtensionByNumber("google.protobuf.FeatureSet", goExtNum); err != nil || xt == nil || xt.TypeDescriptor().FullName() != "pb.go" {
			t.Fatalf("fallback FindExtensionByNumber(FeatureSet, %d) = (%v, %v)", goExtNum, xt, err)
		}
		if xt, err := fallbackRes.FindExtensionByName("no.such.ext"); !errors.Is(err, protoregistry.NotFound) || xt != nil {
			t.Fatalf("fallback FindExtensionByName(unknown) = (%v, %v), want NotFound", xt, err)
		}
		if xt, err := fallbackRes.FindExtensionByNumber("google.protobuf.FeatureSet", 59999); !errors.Is(err, protoregistry.NotFound) || xt != nil {
			t.Fatalf("fallback FindExtensionByNumber(unknown) = (%v, %v), want NotFound", xt, err)
		}
	}
}

func TestCompileExcessiveMessageNestingDoesNotPanicWhenDescriptorBuildReturnsNil(t *testing.T) {
	t.Parallel()

	var b strings.Builder
	b.WriteString("syntax = \"proto3\";\npackage acme;\n")
	const depth = 135
	for range depth {
		b.WriteString("message M { ")
	}
	b.WriteString("int32 x = 1;")
	for range depth {
		b.WriteString(" }")
	}
	b.WriteByte('\n')

	resMap := source.MustNewMap(map[string][]byte{"deep.proto": []byte(b.String())})
	for _, partial := range []bool{false, true} {
		res, err := Compile([]string{"deep.proto"}, Options{
			Resolver: resMap,
			Partial:  partial,
		})
		if !partial {
			var deepCompErr *Error
			if !errors.As(err, &deepCompErr) || !slices.ContainsFunc(deepCompErr.Diagnostics(), func(d diag.Diagnostic) bool {
				return d.Code == syntax.CodeMaxMessageNesting
			}) {
				t.Fatalf("Compile(deep.proto, Partial=false) err = %v, want syntax.CodeMaxMessageNesting", err)
			}
		}
		if partial && (err != nil || res == nil) {
			t.Fatalf("Compile(deep.proto, Partial=true) = (%v, %v), want partial Result without panic", res, err)
		}
	}
}
