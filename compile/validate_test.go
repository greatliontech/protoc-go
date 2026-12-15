package compile

import (
	"fmt"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

func TestValidateVisibilityTargetsLifecyclesStylesLimitsAndUnusedImports(t *testing.T) {
	t.Parallel()

	// 1. Direct-input deprecation warning vs transitive-import suppression +
	// unused-import warning vs `import public` / public-forwarding exemptions!
	depWithDeprecated := []byte(`edition = "2024";
package dep;
import "google/protobuf/cpp_features.proto";
option features.(pb.cpp).legacy_closed_enum = true;
export message UsedType { string id = 1; }
`)
	reexport := []byte(`edition = "2024";
package reexp;
import public "dep.proto";
`)
	unusedPlain := []byte(`edition = "2024";
package unused;
export message UnusedMsg { int32 x = 1; }
`)
	mainDirect := []byte(`edition = "2024";
package app;
import "reexp.proto";
import "unused.proto";
import "google/protobuf/java_features.proto";

option features.(pb.java).utf8_validation = VERIFY;

export message AppMsg {
  dep.UsedType u = 1;
}
`)

	res, err := Compile([]string{"main.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep.proto":    depWithDeprecated,
			"reexp.proto":  reexport,
			"unused.proto": unusedPlain,
			"main.proto":   mainDirect,
		}),
		IncludeStandardImports: true,
		IncludeImports:         true,
	})
	if err != nil {
		t.Fatalf("Compile unexpected error: %v", err)
	}
	var sawJavaDepWarn, sawTransitiveCppWarn, sawUnusedWarn, sawReexpUnused bool
	for _, d := range res.Diagnostics() {
		if d.Severity == diag.SeverityWarning && d.Code == CodeFeatureLifecycle {
			if strings.Contains(d.Message, "pb.JavaFeatures.utf8_validation") {
				sawJavaDepWarn = true
			}
			if strings.Contains(d.Message, "pb.CppFeatures.legacy_closed_enum") {
				sawTransitiveCppWarn = true
			}
		}
		if d.Code == CodeImportUnused {
			if strings.Contains(d.Message, "unused.proto") {
				sawUnusedWarn = true
			}
			if strings.Contains(d.Message, "reexp.proto") {
				sawReexpUnused = true
			}
		}
	}
	if !sawJavaDepWarn || sawTransitiveCppWarn || !sawUnusedWarn || sawReexpUnused {
		t.Fatalf("unexpected warning flags: javaDep=%v transitiveCpp=%v unused=%v reexpUnused=%v (diags=%v)",
			sawJavaDepWarn, sawTransitiveCppWarn, sawUnusedWarn, sawReexpUnused, res.Diagnostics())
	}

	// StrictUnusedImports upgrades unused-import warning to hard error!
	if _, strictErr := Compile([]string{"main.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep.proto":    depWithDeprecated,
			"reexp.proto":  reexport,
			"unused.proto": unusedPlain,
			"main.proto":   mainDirect,
		}),
		IncludeStandardImports: true,
		StrictUnusedImports:    true,
	}); strictErr == nil || !strings.Contains(strictErr.Error(), "Import unused.proto is unused.") {
		t.Fatalf("StrictUnusedImports = %v, want unused import error", strictErr)
	}

	// 2. PROTO_LIMITS2026 (> 1500 fields rejected by default in Edition 2026;
	// local message opt-out via LEGACY_NO_EXPLICIT_LIMITS succeeds!).
	var bigFields strings.Builder
	bigFields.WriteString("edition = \"2026\";\npackage lim;\nexport message TooManyFields {\n")
	for i := 1; i <= 1501; i++ {
		fmt.Fprintf(&bigFields, "  int32 f%d = %d;\n", i, i)
	}
	bigFields.WriteString("}\n")
	if _, limErr := Compile([]string{"big.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{"big.proto": []byte(bigFields.String())}),
	}); limErr == nil || !strings.Contains(limErr.Error(), "should not contain more than 1500 fields") {
		t.Fatalf("expected > 1500 fields PROTO_LIMITS2026 error, got %v", limErr)
	}

	optOutSrc := strings.Replace(
		bigFields.String(),
		"export message TooManyFields {\n",
		"export message TooManyFields {\n  option features.enforce_proto_limits = LEGACY_NO_EXPLICIT_LIMITS;\n",
		1,
	)
	if _, optOutErr := Compile([]string{"big.proto"}, Options{
		Resolver:               source.MustNewMap(map[string][]byte{"big.proto": []byte(optOutSrc)}),
		IncludeStandardImports: true,
	}); optOutErr != nil {
		t.Fatalf("PROTO_LIMITS2026 local opt-out failed: %v", optOutErr)
	}
}

func TestValidateErrorsExhaustiveMatrix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		files   map[string][]byte
		wantSub string
	}{
		{
			name: "messageset_cannot_have_regular_fields",
			files: map[string][]byte{
				"a.proto": []byte(`syntax = "proto2"; message MS { option message_set_wire_format = true; optional int32 x = 1; }`),
			},
			wantSub: "MessageSets cannot have fields, only extensions.",
		},
		{
			name: "messageset_extension_cannot_be_delimited",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2024";
package p;
message MS { option message_set_wire_format = true; extensions 4 to max; }
message Item { int32 x = 1; }
extend MS { Item ext = 10 [features.message_encoding = DELIMITED]; }`),
			},
			wantSub: "Extensions of MessageSets must be optional messages.",
		},
		{
			name: "declaration_unverified_conflict",
			files: map[string][]byte{
				"a.proto": []byte(`syntax = "proto2"; package p;
message M {
  extensions 10 to 20 [
    verification = UNVERIFIED,
    declaration = { number: 10, full_name: ".p.ext", type: "int32" }
  ];
}`),
			},
			wantSub: "Cannot mark the extension range as UNVERIFIED when it has extension(s) declared.",
		},
		{
			name: "declaration_type_mismatch_distinguishes_scalar_vs_message_named_int32",
			files: map[string][]byte{
				"a.proto": []byte(`syntax = "proto2"; package p;
message M {
  extensions 10 to 20 [
    declaration = { number: 10, full_name: ".p.ext", type: ".int32" }
  ];
}
extend M { optional int32 ext = 10; }`),
			},
			wantSub: `expected to be type ".int32", not "int32"`,
		},
		{
			name: "json_name_default_collision_error_in_proto3",
			files: map[string][]byte{
				"a.proto": []byte(`syntax = "proto3"; message M { int32 foo_bar = 1; int32 fooBar = 2; }`),
			},
			wantSub: `conflicts with the default JSON name of field "foo_bar"`,
		},
		{
			name: "json_name_custom_vs_custom_always_error_even_in_proto2",
			files: map[string][]byte{
				"a.proto": []byte(`syntax = "proto2"; message M { optional int32 a = 1 [json_name = "same"]; optional int32 b = 2 [json_name = "same"]; }`),
			},
			wantSub: `The custom JSON name of field "b" ("same") conflicts with the custom JSON name of field "a".`,
		},
		{
			name: "enum_stripped_prefix_collision",
			files: map[string][]byte{
				"a.proto": []byte(`syntax = "proto3"; enum MyEnum { MY_ENUM_ZERO = 0; MY_ENUM_FOO = 1; FOO = 2; }`),
			},
			wantSub: `Enum name FOO has the same name as MY_ENUM_FOO if you ignore case and strip out the enum name prefix`,
		},
		{
			name: "enum_custom_json_integer_mismatch",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2026"; package p;
import "google/protobuf/json_enumvalue_options.proto";
export enum Code { CODE_ZERO = 0; CODE_ONE = 1 [(pb.enumvalue.json).string = "99"]; }`),
			},
			wantSub: `Custom JSON string "99" parses as integer 99, which does not match the enum value's number 1.`,
		},
		{
			name: "implicit_presence_cannot_specify_default_in_editions",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2024"; package p;
option features.field_presence = IMPLICIT;
export message M { int32 x = 1 [default = 5]; }`),
			},
			wantSub: "Implicit presence fields can't specify defaults.",
		},
		{
			name: "implicit_presence_closed_enum_rejected",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2024"; package p;
export enum Closed { option features.enum_type = CLOSED; C_ONE = 1; }
export message M { Closed c = 1 [features.field_presence = IMPLICIT]; }`),
			},
			wantSub: "Implicit presence enum fields must always be open.",
		},
		{
			name: "target_type_field_presence_forbidden_on_message",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2024"; package p;
export message M { option features.field_presence = IMPLICIT; int32 x = 1; }`),
			},
			wantSub: "Option google.protobuf.FeatureSet.field_presence cannot be set on an entity of type `message`.",
		},
		{
			name: "strict_nested_export_enum_without_reserved_1_to_max_rejected",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2026"; package p;
local message BadNs {
  export enum Code { CODE_ZERO = 0; }
  reserved 1 to 100;
}`),
			},
			wantSub: "is a nested enum and cannot be marked `export` with STRICT default_symbol_visibility",
		},
		{
			name: "style2024_digit_after_underscore_rejected",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2024"; package p;
export message M { int32 bad_1 = 1; }`),
			},
			wantSub: "Field name bad_1 contains style violating underscores",
		},
		{
			name: "style2026_descriptor_field_name_rejected",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2026"; package p;
export message M { string descriptor = 1; }`),
			},
			wantSub: "Field name descriptor should not be named descriptor.",
		},
		{
			name: "style2026_suffix_value_collision_with_oneof_rejected",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2026"; package p;
export message M {
  oneof item { string text = 1; }
  int32 item_value = 2;
}`),
			},
			wantSub: "Field name item_value should not end with _value if a field named item exists.",
		},
		{
			name: "lite_runtime_import_from_non_lite_rejected",
			files: map[string][]byte{
				"lite.proto": []byte(`syntax = "proto3"; package l; option optimize_for = LITE_RUNTIME; message L { int32 x = 1; }`),
				"a.proto":    []byte(`syntax = "proto3"; package a; import "lite.proto"; message A { l.L x = 1; }`),
			},
			wantSub: "Files that do not use optimize_for = LITE_RUNTIME cannot import files that use optimize_for = LITE_RUNTIME.",
		},
		{
			name: "ctype_forbidden_in_edition_2024",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2024"; package p; export message M { string s = 1 [ctype = CORD]; }`),
			},
			wantSub: "ctype option is not allowed under edition 2024 and beyond.",
		},
		{
			name: "delimited_suboption_feature_support_lifetime_rejected",
			files: map[string][]byte{
				"opt.proto": []byte(`edition = "2024";
package opt;
import "google/protobuf/descriptor.proto";
option features.message_encoding = DELIMITED;
export message SubOpt {
  string future_flag = 1 [feature_support = { edition_introduced: EDITION_2026 }];
}
extend google.protobuf.MessageOptions {
  SubOpt sub_opt = 50000;
}`),
				"a.proto": []byte(`edition = "2024";
package p;
import "opt.proto";
export message M {
  option (opt.sub_opt).future_flag = "early";
}`),
			},
			wantSub: "opt.SubOpt.future_flag wasn't introduced until edition 2026",
		},
		{
			name: "proto2_group_suboption_feature_support_lifetime_rejected",
			files: map[string][]byte{
				"opt.proto": []byte(`syntax = "proto2";
package opt;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  optional group SubOpt = 50000 {
    optional string future_flag = 1 [feature_support = { edition_introduced: EDITION_2026 }];
  }
}`),
				"a.proto": []byte(`edition = "2024";
package p;
import "opt.proto";
export message M {
  option (opt.subopt).future_flag = "early";
}`),
			},
			wantSub: "opt.SubOpt.future_flag wasn't introduced until edition 2026",
		},
		{
			name: "map_enum_suboption_feature_support_lifetime_rejected",
			files: map[string][]byte{
				"opt.proto": []byte(`edition = "2024";
package opt;
import "google/protobuf/descriptor.proto";
export enum Mode {
  MODE_ZERO = 0;
  MODE_FUTURE = 1 [feature_support = { edition_introduced: EDITION_2026 }];
}
export message MapOpt {
  map<string, Mode> modes = 1;
}
extend google.protobuf.MessageOptions {
  MapOpt map_opt = 50000;
}`),
				"a.proto": []byte(`edition = "2024";
package p;
import "opt.proto";
export message M {
  option (opt.map_opt) = {
    modes: { key: "k", value: MODE_FUTURE }
  };
}`),
			},
			wantSub: "opt.MODE_FUTURE wasn't introduced until edition 2026 and can't be used in edition 2024",
		},
		{
			name: "jstype_on_non_64bit_field_rejected",
			files: map[string][]byte{
				"a.proto": []byte(`syntax = "proto3"; package p; message M { int32 bad = 1 [jstype = JS_STRING]; }`),
			},
			wantSub: "jstype is only allowed on int64, uint64, sint64, fixed64 or sfixed64 fields.",
		},
		{
			name: "enum_custom_json_whitespace_padded_integer_mismatch",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2026";
package p;
import "google/protobuf/json_enumvalue_options.proto";
export enum Code {
  CODE_ZERO = 0;
  CODE_ONE = 1 [(pb.enumvalue.json).string = " 99 "];
}`),
			},
			wantSub: `Custom JSON string " 99 " parses as integer 99, which does not match the enum value's number 1.`,
		},
		{
			name: "enum_custom_json_empty_submessage_collision",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2026";
package p;
import "google/protobuf/json_enumvalue_options.proto";
export enum Code {
  CODE_ZERO = 0 [(pb.enumvalue.json) = {}];
  CODE_ONE = 1 [(pb.enumvalue.json) = {}];
}`),
			},
			wantSub: `Custom JSON string "" conflicts with custom JSON string of "CODE_ZERO".`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Compile([]string{"a.proto"}, Options{
				Resolver:               source.MustNewMap(tc.files),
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

	// Verify STYLE2026 reports BOTH lower_snake_case AND accessor-collision errors on `has_bad_1`!
	_, styleBothErr := Compile([]string{"both.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"both.proto": []byte(`edition = "2026";
package p;
export message M {
  int32 bad_1 = 1;
  bool has_bad_1 = 2;
}`),
		}),
		IncludeStandardImports: true,
	})
	if styleBothErr == nil ||
		!strings.Contains(styleBothErr.Error(), "Field name has_bad_1 contains style violating underscores") ||
		!strings.Contains(styleBothErr.Error(), "Field name has_bad_1 should not begin with has_ if a field named bad_1 exists.") {
		t.Fatalf("expected BOTH STYLE2024 and STYLE2026 diagnostics on has_bad_1, got: %v", styleBothErr)
	}

	// Verify aggregate subfield enum resolution does NOT suppress unused-import error under StrictUnusedImports!
	_, unusedEnumErr := Compile([]string{"main.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"enum_def.proto": []byte(`edition = "2024";
package e;
export enum Tier {
  TIER_ZERO = 0;
  TIER_GOLD = 1;
}`),
			"opt.proto": []byte(`edition = "2024";
package opt;
import "enum_def.proto";
import "google/protobuf/descriptor.proto";
export message MyOpt {
  e.Tier tier = 1;
}
extend google.protobuf.MessageOptions {
  MyOpt my_opt = 50000;
}`),
			"main.proto": []byte(`edition = "2024";
package app;
import "enum_def.proto";
import "opt.proto";
export message M {
  option (opt.my_opt) = { tier: TIER_GOLD };
}`),
		}),
		IncludeStandardImports: true,
		StrictUnusedImports:    true,
	})
	if unusedEnumErr == nil || !strings.Contains(unusedEnumErr.Error(), "Import enum_def.proto is unused.") {
		t.Fatalf("expected unused-import error on enum_def.proto, got: %v", unusedEnumErr)
	}

	// Verify OptionTargetType (`targets`) is enforced ONLY on direct entry files
	// (matching reference CLI behavior) and not on non-entry imported dependencies!
	if _, depTargetErr := Compile([]string{"main.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep.proto": []byte(`edition = "2024";
package dep;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  string field_only_opt = 50000 [targets = TARGET_TYPE_FIELD];
}
export message DepMsg {
  option (dep.field_only_opt) = "tolerated-on-non-entry-import";
}`),
			"main.proto": []byte(`edition = "2024";
package app;
import "dep.proto";
export message MainMsg {
  dep.DepMsg d = 1;
}`),
		}),
		IncludeStandardImports: true,
	}); depTargetErr != nil {
		t.Fatalf("unexpected targets error on non-entry imported file: %v", depTargetErr)
	}

	// Verify Partial: true post-option validation resilience on incomplete edition buffer.
	partialRes, pErr := Compile([]string{"inc.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"inc.proto": []byte(`edition = "2026";
package p;
export message Bad_Msg {
  UnknownType broken = 1 [jstype = JS_STRING];
  string descriptor = 2;
`),
		}),
		IncludeStandardImports: true,
		Partial:                true,
	})
	if pErr != nil {
		t.Fatalf("Partial Compile returned error: %v", pErr)
	}
	if !partialRes.HasErrors() {
		t.Fatal("expected diagnostics in Partial mode")
	}
	var sawBadMsgStyle, sawDescriptorStyle bool
	for _, d := range partialRes.Diagnostics() {
		if d.Code == CodeNamingStyle && strings.Contains(d.Message, "Bad_Msg") {
			sawBadMsgStyle = true
		}
		if d.Code == CodeNamingStyle && strings.Contains(d.Message, "descriptor") {
			sawDescriptorStyle = true
		}
	}
	if !sawBadMsgStyle || !sawDescriptorStyle {
		t.Fatalf("Partial mode missed STYLE2024/STYLE2026 diagnostics alongside earlier error: %v", partialRes.Diagnostics())
	}
}

func TestValidateStyle2024And2026Rapid(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		nWords := rapid.IntRange(1, 3).Draw(rt, "n_words")
		var snakeWords, titleWords, upperWords []string
		for i := range nWords {
			w := rapid.SampledFrom([]string{"alpha", "beta", "item", "node", "user"}).Draw(rt, fmt.Sprintf("w_%d", i))
			snakeWords = append(snakeWords, w)
			titleWords = append(titleWords, strings.ToUpper(w[:1])+w[1:])
			upperWords = append(upperWords, strings.ToUpper(w))
		}
		fieldName := strings.Join(snakeWords, "_")
		msgName := strings.Join(titleWords, "")
		enumValName := strings.Join(upperWords, "_")
		addAccessorCollision := rapid.Bool().Draw(rt, "collision")

		extraField := ""
		if addAccessorCollision {
			pref := rapid.SampledFrom([]string{"has_", "get_", "set_", "clear_"}).Draw(rt, "pref")
			extraField = fmt.Sprintf("  bool %s%s = 2;\n", pref, fieldName)
		}

		src := fmt.Sprintf("edition = \"2026\";\npackage acme.v1;\nexport enum Kind {\n  %s = 0;\n}\nexport message %s {\n  string %s = 1;\n%s}\n",
			enumValName, msgName, fieldName, extraField)

		_, err := Compile([]string{"s.proto"}, Options{
			Resolver:               source.MustNewMap(map[string][]byte{"s.proto": []byte(src)}),
			IncludeStandardImports: true,
		})
		if addAccessorCollision {
			if err == nil || !strings.Contains(err.Error(), "collisions in generated code") {
				rt.Fatalf("expected STYLE2026 collision error for %s, got: %v", src, err)
			}
		} else if err != nil {
			rt.Fatalf("unexpected STYLE2026 error on valid identifiers:\n%s\nerr: %v", src, err)
		}
	})
}

func TestMapOptionTargetValidationAcrossAllComparableKeyKinds(t *testing.T) {
	t.Parallel()

	optSchema := []byte(`edition = "2024";
package opt;
import "google/protobuf/descriptor.proto";

export message LeafConstraint {
  string field_only = 1 [targets = TARGET_TYPE_FIELD];
}

export message MapSuite {
  map<bool, LeafConstraint> by_bool = 1;
  map<int32, LeafConstraint> by_i32 = 2;
  map<int64, LeafConstraint> by_i64 = 3;
  map<uint32, LeafConstraint> by_u32 = 4;
  map<uint64, LeafConstraint> by_u64 = 5;
  map<string, LeafConstraint> by_str = 6;
}

extend google.protobuf.MessageOptions {
  MapSuite suite = 50010;
}
`)
	appSchema := []byte(`edition = "2024";
package app;
import "opt.proto";

export message BadMsg {
  option (opt.suite) = {
    by_bool: { key: true, value: { field_only: "t" } }
    by_bool: { key: false, value: { field_only: "f" } }
    by_i32: { key: 10, value: { field_only: "10" } }
    by_i32: { key: -5, value: { field_only: "-5" } }
    by_i64: { key: 100, value: { field_only: "100" } }
    by_i64: { key: -200, value: { field_only: "-200" } }
    by_u32: { key: 9, value: { field_only: "9" } }
    by_u32: { key: 1, value: { field_only: "1" } }
    by_u64: { key: 99, value: { field_only: "99" } }
    by_u64: { key: 2, value: { field_only: "2" } }
    by_str: { key: "z", value: { field_only: "z" } }
    by_str: { key: "a", value: { field_only: "a" } }
  };
}
`)
	res, err := Compile([]string{"app.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"opt.proto": optSchema,
			"app.proto": appSchema,
		}),
		IncludeStandardImports: true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile failed: %v", err)
	}
	targetErrors := 0
	for _, d := range res.Diagnostics() {
		if d.Code == CodeOptionTarget {
			targetErrors++
		}
	}
	if targetErrors != 12 {
		t.Fatalf("expected 12 deterministic map-entry CodeOptionTarget diagnostics across bool/int/uint/string keys, got %d (%v)",
			targetErrors, res.Diagnostics())
	}
}

func TestHydrateOptionsToDynamicResilientFallback(t *testing.T) {
	t.Parallel()

	// Directly exercise hydrateOptionsToDynamic's UnmarshalResilient fallback when
	// MessageOptions unknown wire bytes contain a malformed VERIFY UTF-8 extension
	// alongside a valid wrong_target extension.
	res, err := Compile([]string{"schema.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"schema.proto": []byte(`edition = "2023";
package dynres;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  string bad_utf8 = 50001;
  int32 wrong_target = 50002 [targets = TARGET_TYPE_FIELD];
}
message M {}
`),
		}),
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("Compile(schema.proto): %v", err)
	}
	df, _ := res.Set().FileByPath("schema.proto")
	cs := &compilerState{
		msgsDescByFull:   make(map[protoreflect.FullName]protoreflect.MessageDescriptor),
		enumsDescByFull:  make(map[protoreflect.FullName]protoreflect.EnumDescriptor),
		extsDescByFull:   make(map[protoreflect.FullName]protoreflect.ExtensionDescriptor),
		extTypesByFull:   make(map[protoreflect.FullName]protoreflect.ExtensionType),
		extsDescByMsgNum: make(map[protoreflect.FullName]map[protoreflect.FieldNumber]protoreflect.ExtensionDescriptor),
	}
	cs.indexBuiltFileDescriptors(df)

	var unk []byte
	unk = protowire.AppendTag(unk, 50001, protowire.BytesType)
	unk = protowire.AppendBytes(unk, []byte{0xff, 'x'})
	unk = protowire.AppendTag(unk, 50002, protowire.VarintType)
	unk = protowire.AppendVarint(unk, 99)
	mopts := &descriptorpb.MessageOptions{}
	mopts.ProtoReflect().SetUnknown(unk)

	dyn, ok := cs.hydrateOptionsToDynamic(mopts)
	if !ok || dyn == nil {
		t.Fatal("hydrateOptionsToDynamic returned false on malformed sibling wire")
	}
	wtExt := cs.lookupExtensionDescriptor("dynres.wrong_target")
	if wtExt == nil {
		t.Fatal("missing dynres.wrong_target extension descriptor")
	}
	if !dyn.Has(wtExt) || dyn.Get(wtExt).Int() != 99 {
		t.Fatalf("expected wrong_target=99 hydrated onto dynamicpb, got has=%v val=%v", dyn.Has(wtExt), dyn.Get(wtExt))
	}
}
