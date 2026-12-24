package compile

import (
	"fmt"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/internal/protogen"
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
	_, strictErr := Compile([]string{"main.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep.proto":    depWithDeprecated,
			"reexp.proto":  reexport,
			"unused.proto": unusedPlain,
			"main.proto":   mainDirect,
		}),
		IncludeStandardImports: true,
		StrictUnusedImports:    true,
	})
	strictMatched := requireCompileErrorDiag(t, strictErr, CodeImportUnused, "main.proto")
	if !strings.Contains(string(mainDirect[strictMatched[0].Span.Start:strictMatched[0].Span.End]), "unused.proto") {
		t.Fatalf("CodeImportUnused span = %v (%q), want unused.proto import",
			strictMatched[0].Span, mainDirect[strictMatched[0].Span.Start:strictMatched[0].Span.End])
	}

	// 2. PROTO_LIMITS2026 (> 1500 fields rejected by default in Edition 2026,
	// local message opt-out via LEGACY_NO_EXPLICIT_LIMITS succeeds!).
	var bigFields strings.Builder
	bigFields.WriteString("edition = \"2026\";\npackage lim;\nexport message TooManyFields {\n")
	for i := 1; i <= 1501; i++ {
		fmt.Fprintf(&bigFields, "  int32 f%d = %d;\n", i, i)
	}
	bigFields.WriteString("}\n")
	_, limErr := Compile([]string{"big.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{"big.proto": []byte(bigFields.String())}),
	})
	requireCompileErrorDiag(t, limErr, CodeProtoLimits, "big.proto")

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
		name         string
		files        map[string][]byte
		wantCode     diag.Code
		wantSpanText string
	}{
		{
			name: "messageset_cannot_have_regular_fields",
			files: map[string][]byte{
				"a.proto": []byte(`syntax = "proto2"; message MS { option message_set_wire_format = true; optional int32 x = 1; }`),
			},
			wantCode:     CodeMessageSetInvalid,
			wantSpanText: "x",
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
			wantCode:     CodeMessageSetInvalid,
			wantSpanText: "Item",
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
			wantCode: CodeExtensionDeclInvalid,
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
			wantCode: CodeExtensionDeclInvalid,
		},
		{
			name: "json_name_default_collision_error_in_proto3",
			files: map[string][]byte{
				"a.proto": []byte(`syntax = "proto3"; message M { int32 foo_bar = 1; int32 fooBar = 2; }`),
			},
			wantCode:     CodeJSONNameConflict,
			wantSpanText: "fooBar",
		},
		{
			name: "json_name_custom_vs_custom_always_error_even_in_proto2",
			files: map[string][]byte{
				"a.proto": []byte(`syntax = "proto2"; message M { optional int32 a = 1 [json_name = "same"]; optional int32 b = 2 [json_name = "same"]; }`),
			},
			wantCode:     CodeJSONNameConflict,
			wantSpanText: "b",
		},
		{
			name: "enum_stripped_prefix_collision",
			files: map[string][]byte{
				"a.proto": []byte(`syntax = "proto3"; enum MyEnum { MY_ENUM_ZERO = 0; MY_ENUM_FOO = 1; FOO = 2; }`),
			},
			wantCode:     CodeEnumPrefixConflict,
			wantSpanText: "FOO",
		},
		{
			name: "enum_stripped_prefix_mixed_case_collision",
			files: map[string][]byte{
				"a.proto": []byte(`syntax = "proto3"; enum MyEnum { MY_ENUM_ZERO = 0; MY_ENUM_FOO_BAR = 1; Foo_Bar = 2; }`),
			},
			wantCode:     CodeEnumPrefixConflict,
			wantSpanText: "Foo_Bar",
		},
		{
			name: "enum_custom_json_integer_mismatch",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2026"; package p;
import "google/protobuf/json_enumvalue_options.proto";
export enum Code { CODE_ZERO = 0; CODE_ONE = 1 [(pb.enumvalue.json).string = "99"]; }`),
			},
			wantCode:     CodeEnumJSONConflict,
			wantSpanText: "CODE_ONE",
		},
		{
			name: "implicit_presence_cannot_specify_default_in_editions",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2024"; package p;
option features.field_presence = IMPLICIT;
export message M { int32 x = 1 [default = 5]; }`),
			},
			wantCode: CodeDefaultInvalid,
		},
		{
			name: "implicit_presence_closed_enum_rejected",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2024"; package p;
export enum Closed { option features.enum_type = CLOSED; C_ONE = 1; }
export message M { Closed c = 1 [features.field_presence = IMPLICIT]; }`),
			},
			wantCode:     CodeEnumClosedImplicit,
			wantSpanText: "Closed",
		},
		{
			name: "target_type_field_presence_forbidden_on_message",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2024"; package p;
export message M { option features.field_presence = IMPLICIT; int32 x = 1; }`),
			},
			wantCode: CodeOptionTarget,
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
			wantCode:     CodeStrictVisibility,
			wantSpanText: "Code",
		},
		{
			name: "style2024_digit_after_underscore_rejected",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2024"; package p;
export message M { int32 bad_1 = 1; }`),
			},
			wantCode:     CodeNamingStyle,
			wantSpanText: "bad_1",
		},
		{
			name: "style2026_descriptor_field_name_rejected",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2026"; package p;
export message M { string descriptor = 1; }`),
			},
			wantCode:     CodeNamingStyle,
			wantSpanText: "descriptor",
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
			wantCode:     CodeNamingStyle,
			wantSpanText: "item_value",
		},
		{
			name: "lite_runtime_import_from_non_lite_rejected",
			files: map[string][]byte{
				"lite.proto": []byte(`syntax = "proto3"; package l; option optimize_for = LITE_RUNTIME; message L { int32 x = 1; }`),
				"a.proto":    []byte(`syntax = "proto3"; package a; import "lite.proto"; message A { l.L x = 1; }`),
			},
			wantCode: CodeLiteImport,
		},
		{
			name: "ctype_forbidden_in_edition_2024",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2024"; package p; export message M { string s = 1 [ctype = CORD]; }`),
			},
			wantCode:     CodeFeatureInvalid,
			wantSpanText: "s",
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
			wantCode: CodeFeatureLifecycle,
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
			wantCode: CodeFeatureLifecycle,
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
			wantCode: CodeFeatureLifecycle,
		},
		{
			name: "jstype_on_non_64bit_field_rejected",
			files: map[string][]byte{
				"a.proto": []byte(`syntax = "proto3"; package p; message M { int32 bad = 1 [jstype = JS_STRING]; }`),
			},
			wantCode:     CodeOptionType,
			wantSpanText: "int32",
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
			wantCode:     CodeEnumJSONConflict,
			wantSpanText: "CODE_ONE",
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
			wantCode:     CodeEnumJSONConflict,
			wantSpanText: "CODE_ONE",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Compile([]string{"a.proto"}, Options{
				Resolver:               source.MustNewMap(tc.files),
				IncludeStandardImports: true,
			})
			matched := requireCompileErrorDiag(t, err, tc.wantCode, "a.proto")
			if tc.wantSpanText != "" {
				dg := matched[0]
				src := string(tc.files["a.proto"])
				if got := src[dg.Span.Start:dg.Span.End]; got != tc.wantSpanText {
					t.Fatalf("diagnostic span text = %q (%v), want %q", got, dg.Span, tc.wantSpanText)
				}
			}
		})
	}

	// Verify STYLE2026 reports BOTH lower_snake_case AND accessor-collision errors on `has_bad_1`!
	bothSrc := `edition = "2026";
package p;
export message M {
  int32 bad_1 = 1;
  bool has_bad_1 = 2;
}`
	_, styleBothErr := Compile([]string{"both.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"both.proto": []byte(bothSrc),
		}),
		IncludeStandardImports: true,
	})
	styleMatched := requireCompileErrorDiag(t, styleBothErr, CodeNamingStyle, "both.proto")
	var bad1Count, hasBad1Count, hasBad1WithLabel int
	for _, dg := range styleMatched {
		switch bothSrc[dg.Span.Start:dg.Span.End] {
		case "bad_1":
			bad1Count++
		case "has_bad_1":
			hasBad1Count++
			if len(dg.Labels) > 0 {
				hasBad1WithLabel++
			}
		}
	}
	if bad1Count != 1 || hasBad1Count != 2 || hasBad1WithLabel != 1 {
		t.Fatalf("expected 1 bad_1 and 2 has_bad_1 (1 with sibling label) CodeNamingStyle diagnostics, got bad1=%d hasBad1=%d labeled=%d (%+v)",
			bad1Count, hasBad1Count, hasBad1WithLabel, styleMatched)
	}

	// Verify aggregate subfield enum resolution does NOT suppress unused-import error under StrictUnusedImports!
	unusedMainSrc := `edition = "2024";
package app;
import "enum_def.proto";
import "opt.proto";
export message M {
  option (opt.my_opt) = { tier: TIER_GOLD };
}`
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
			"main.proto": []byte(unusedMainSrc),
		}),
		IncludeStandardImports: true,
		StrictUnusedImports:    true,
	})
	unusedMatched := requireCompileErrorDiag(t, unusedEnumErr, CodeImportUnused, "main.proto")
	if !strings.Contains(unusedMainSrc[unusedMatched[0].Span.Start:unusedMatched[0].Span.End], "enum_def.proto") {
		t.Fatalf("CodeImportUnused span = %q, want enum_def.proto", unusedMainSrc[unusedMatched[0].Span.Start:unusedMatched[0].Span.End])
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

type styleFaultKind uint8

const (
	styleFaultNone styleFaultKind = iota
	styleFaultAccessorPrefix
	styleFaultValueSuffix
	styleFaultDescriptorName
	styleFaultCasing2024
)

type styleFaultPlan struct {
	kind       styleFaultKind
	prefix     string
	targetFrac uint16
	casingBad  string
}

func TestValidateStyle2024And2026Rapid(t *testing.T) {
	t.Parallel()

	wordGen := rapid.SampledFrom([]string{"alpha", "beta", "gamma", "item", "node", "user", "route", "token"})
	wordsSliceGen := rapid.SliceOfN(wordGen, 1, 3)
	faultGen := rapid.OneOf(
		rapid.Just(styleFaultPlan{kind: styleFaultNone}),
		rapid.Custom(func(rt *rapid.T) styleFaultPlan {
			return styleFaultPlan{
				kind:       styleFaultAccessorPrefix,
				prefix:     rapid.SampledFrom([]string{"has_", "get_", "set_", "clear_"}).Draw(rt, "acc_prefix"),
				targetFrac: protogen.FracGen().Draw(rt, "target_frac"),
			}
		}),
		rapid.Custom(func(rt *rapid.T) styleFaultPlan {
			return styleFaultPlan{
				kind:       styleFaultValueSuffix,
				targetFrac: protogen.FracGen().Draw(rt, "val_target_frac"),
			}
		}),
		rapid.Just(styleFaultPlan{kind: styleFaultDescriptorName}),
		rapid.Custom(func(rt *rapid.T) styleFaultPlan {
			return styleFaultPlan{
				kind:      styleFaultCasing2024,
				casingBad: rapid.SampledFrom([]string{"bad_1", "camelField", "_leading", "trailing_"}).Draw(rt, "bad_name"),
			}
		}),
	)

	rapid.Check(t, func(rt *rapid.T) {
		msgWords := wordsSliceGen.Draw(rt, "msg_words")
		enumValLists := rapid.SliceOfN(wordsSliceGen, 1, 3).Draw(rt, "enum_vals")
		fieldWordLists := rapid.SliceOfN(wordsSliceGen, 1, 4).Draw(rt, "fields")
		oneofWordLists := rapid.SliceOfN(wordsSliceGen, 0, 2).Draw(rt, "oneofs")

		var titleParts []string
		for _, w := range msgWords {
			titleParts = append(titleParts, strings.ToUpper(w[:1])+w[1:])
		}
		msgName := strings.Join(titleParts, "")

		seenEnumVals := make(map[string]bool, len(enumValLists))
		var enumLines []string
		for idx, wl := range enumValLists {
			var up []string
			for _, w := range wl {
				up = append(up, strings.ToUpper(w))
			}
			base := "KIND_" + strings.Join(up, "_")
			evName := base
			for sfx := 'A'; seenEnumVals[evName]; sfx++ {
				evName = fmt.Sprintf("%s_%c", base, sfx)
			}
			seenEnumVals[evName] = true
			enumLines = append(enumLines, fmt.Sprintf("  %s = %d;", evName, idx))
		}

		seenMembers := make(map[string]bool, len(fieldWordLists)+len(oneofWordLists)+2)
		makeUniqueMember := func(prefix string, wl []string) string {
			base := prefix + strings.Join(wl, "_")
			cand := base
			for sfx := 'a'; seenMembers[cand]; sfx++ {
				cand = fmt.Sprintf("%s_%c", base, sfx)
			}
			seenMembers[cand] = true
			return cand
		}

		var siblingTargets []string
		var bodyLines []string
		tag := 1
		for _, wl := range fieldWordLists {
			fn := makeUniqueMember("fld_", wl)
			siblingTargets = append(siblingTargets, fn)
			bodyLines = append(bodyLines, fmt.Sprintf("  string %s = %d;", fn, tag))
			tag++
		}
		for _, wl := range oneofWordLists {
			on := makeUniqueMember("pick_", wl)
			siblingTargets = append(siblingTargets, on)
			bn := makeUniqueMember("branch_", wl)
			bodyLines = append(bodyLines, fmt.Sprintf("  oneof %s {\n    int32 %s = %d;\n  }", on, bn, tag))
			tag++
		}

		fault := faultGen.Draw(rt, "fault")

		var wantSpanText string
		var wantSiblingLabel bool
		switch fault.kind {
		case styleFaultAccessorPrefix:
			target := siblingTargets[protogen.ScaleFrac(fault.targetFrac, len(siblingTargets))]
			wantSpanText = fault.prefix + target
			wantSiblingLabel = true
			bodyLines = append(bodyLines, fmt.Sprintf("  bool %s = %d;", wantSpanText, tag))
		case styleFaultValueSuffix:
			target := siblingTargets[protogen.ScaleFrac(fault.targetFrac, len(siblingTargets))]
			wantSpanText = target + "_value"
			wantSiblingLabel = true
			bodyLines = append(bodyLines, fmt.Sprintf("  int32 %s = %d;", wantSpanText, tag))
		case styleFaultDescriptorName:
			wantSpanText = "descriptor"
			bodyLines = append(bodyLines, fmt.Sprintf("  string %s = %d;", wantSpanText, tag))
		case styleFaultCasing2024:
			wantSpanText = fault.casingBad
			bodyLines = append(bodyLines, fmt.Sprintf("  int32 %s = %d;", wantSpanText, tag))
		}

		src := fmt.Sprintf(
			"edition = \"2026\";\npackage acme.v1;\nexport enum Kind {\n%s\n}\nexport message %s {\n%s\n}\n",
			strings.Join(enumLines, "\n"),
			msgName,
			strings.Join(bodyLines, "\n"),
		)

		_, err := Compile([]string{"s.proto"}, Options{
			Resolver:               source.MustNewMap(map[string][]byte{"s.proto": []byte(src)}),
			IncludeStandardImports: true,
		})
		if fault.kind == styleFaultNone {
			if err != nil {
				rt.Fatalf("unexpected STYLE2026 error on valid identifiers:\n%s\nerr: %v", src, err)
			}
			return
		}
		matched := requireCompileErrorDiag(rt, err, CodeNamingStyle, "s.proto")
		found := false
		for _, dg := range matched {
			if src[dg.Span.Start:dg.Span.End] == wantSpanText {
				found = true
				if wantSiblingLabel && len(dg.Labels) == 0 {
					rt.Fatalf("expected conflicting sibling label on %+v\n%s", dg, src)
				}
			}
		}
		if !found {
			rt.Fatalf("missing CodeNamingStyle at %q in %+v\n%s", wantSpanText, matched, src)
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

	// Directly exercise hydrateOptionsToDynamicForFile's UnmarshalResilient fallback when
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

	dyn, ok := cs.hydrateOptionsToDynamicForFile(nil, mopts)
	if !ok || dyn == nil {
		t.Fatal("hydrateOptionsToDynamicForFile(nil, mopts) returned false on malformed sibling wire")
	}
	wtExt := cs.lookupExtensionDescriptor("dynres.wrong_target")
	if wtExt == nil {
		t.Fatal("missing dynres.wrong_target extension descriptor")
	}
	if !dyn.Has(wtExt) || dyn.Get(wtExt).Int() != 99 {
		t.Fatalf("expected wrong_target=99 hydrated onto dynamicpb, got has=%v val=%v", dyn.Has(wtExt), dyn.Get(wtExt))
	}
}
