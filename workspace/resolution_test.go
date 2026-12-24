package workspace

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/syntax"
	"pgregory.net/rapid"
)

func TestSyntheticDescriptorClassificationAndSlotKindRules(t *testing.T) {
	t.Parallel()

	allKinds := []compile.SymbolKind{
		compile.SymbolMessage,
		compile.SymbolEnum,
		compile.SymbolEnumValue,
		compile.SymbolField,
		compile.SymbolExtension,
		compile.SymbolOneof,
		compile.SymbolService,
		compile.SymbolMethod,
		compile.SymbolPackage,
	}
	for _, k := range allKinds {
		if got, want := slotAcceptsSymbolKind(refSlotType, k), k == compile.SymbolMessage || k == compile.SymbolEnum; got != want {
			t.Fatalf("slotAcceptsSymbolKind(refSlotType, %v) = %v, want %v", k, got, want)
		}
		if got, want := slotAcceptsSymbolKind(refSlotMessage, k), k == compile.SymbolMessage; got != want {
			t.Fatalf("slotAcceptsSymbolKind(refSlotMessage, %v) = %v, want %v", k, got, want)
		}
		if got, want := slotAcceptsSymbolKind(refSlotEnum, k), k == compile.SymbolEnum; got != want {
			t.Fatalf("slotAcceptsSymbolKind(refSlotEnum, %v) = %v, want %v", k, got, want)
		}
		if got, want := slotAcceptsSymbolKind(refSlotExtension, k), k == compile.SymbolExtension; got != want {
			t.Fatalf("slotAcceptsSymbolKind(refSlotExtension, %v) = %v, want %v", k, got, want)
		}
		if slotAcceptsSymbolKind(0, k) {
			t.Fatalf("slotAcceptsSymbolKind(0, %v) = true, want false", k)
		}
	}
	if isUnauthoredSyntheticDescriptor(nil) || isNonSyntheticDescriptorDeprecated(nil) {
		t.Fatalf("nil descriptor unexpectedly classified as synthetic or deprecated")
	}

	proto2ExplicitSrc := []byte(`syntax = "proto2";
package acme.v1;

message Holder {
  message ExplicitEntry {
    option map_entry = true;
    option deprecated = true;
    optional string key = 1 [deprecated = true];
    optional int32 value = 2;
  }
  repeated ExplicitEntry explicit_items = 1;
  map<string, int32> synth_items = 2 [deprecated = true];
}
`)
	proto3OptSrc := []byte(`syntax = "proto3";
package acme.v3;

message OptHolder {
  optional int32 opt_val = 1;
  map<string, int32> wire_items = 3;
  oneof real_choice {
    int32 c = 2;
  }
}
`)
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/p2.proto": proto2ExplicitSrc,
			"acme/p3.proto": proto3OptSrc,
		}),
		Files: []string{"acme/p2.proto", "acme/p3.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := ws.Snapshot().Compile([]string{"acme/p2.proto", "acme/p3.proto"}, CompileOptions{
		IncludeImports: true,
		Partial:        true,
	})
	if res == nil {
		t.Fatalf("Compile(Partial): %v", err)
	}

	p2FD, ok := res.Set().FileByPath("acme/p2.proto")
	if !ok {
		t.Fatal("missing acme/p2.proto descriptor")
	}
	holderMD := p2FD.Messages().ByName("Holder")
	explicitEntryMD := holderMD.Messages().ByName("ExplicitEntry")
	synthEntryMD := holderMD.Messages().ByName("SynthItemsEntry")
	synthFieldFD := holderMD.Fields().ByName("synth_items")

	if isUnauthoredSyntheticDescriptor(explicitEntryMD) || !isNonSyntheticDescriptorDeprecated(explicitEntryMD) {
		t.Fatalf("explicit proto2 map_entry message misclassified: synthetic=%v nonSynthDeprecated=%v",
			isUnauthoredSyntheticDescriptor(explicitEntryMD), isNonSyntheticDescriptorDeprecated(explicitEntryMD))
	}
	explicitKeyFD := explicitEntryMD.Fields().ByName("key")
	if isUnauthoredSyntheticDescriptor(explicitKeyFD) || !isNonSyntheticDescriptorDeprecated(explicitKeyFD) {
		t.Fatalf("explicit proto2 map_entry key field misclassified: synthetic=%v nonSynthDeprecated=%v",
			isUnauthoredSyntheticDescriptor(explicitKeyFD), isNonSyntheticDescriptorDeprecated(explicitKeyFD))
	}
	if !isUnauthoredSyntheticDescriptor(synthEntryMD) || isNonSyntheticDescriptorDeprecated(synthEntryMD) {
		t.Fatalf("synthesized MapEntry message misclassified: synthetic=%v nonSynthDeprecated=%v",
			isUnauthoredSyntheticDescriptor(synthEntryMD), isNonSyntheticDescriptorDeprecated(synthEntryMD))
	}
	if !isUnauthoredSyntheticDescriptor(synthEntryMD.Fields().ByName("key")) {
		t.Fatalf("synthesized MapEntry key field must be classified as synthetic")
	}
	if isUnauthoredSyntheticDescriptor(synthFieldFD) || !isNonSyntheticDescriptorDeprecated(synthFieldFD) {
		t.Fatalf("authored map<K,V> field misclassified: synthetic=%v nonSynthDeprecated=%v",
			isUnauthoredSyntheticDescriptor(synthFieldFD), isNonSyntheticDescriptorDeprecated(synthFieldFD))
	}

	p3FD, ok := res.Set().FileByPath("acme/p3.proto")
	if !ok {
		t.Fatal("missing acme/p3.proto descriptor")
	}
	optMD := p3FD.Messages().ByName("OptHolder")
	if !isUnauthoredSyntheticDescriptor(optMD.Oneofs().ByName("_opt_val")) {
		t.Fatalf("proto3_optional synthetic oneof must be classified as synthetic")
	}
	if isUnauthoredSyntheticDescriptor(optMD.Oneofs().ByName("real_choice")) {
		t.Fatalf("authored oneof real_choice must not be classified as synthetic")
	}

	p3Res, err := ws.Snapshot().Compile([]string{"acme/p3.proto"}, CompileOptions{IncludeImports: true})
	if err != nil {
		t.Fatal(err)
	}
	prebuiltSet, err := descriptor.BuildFileDescriptorSet(p3Res.DescriptorSet(), descriptor.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	preP3, ok := prebuiltSet.FileByPath("acme/p3.proto")
	if !ok {
		t.Fatal("missing prebuilt acme/p3.proto")
	}
	preSynthEntry := preP3.Messages().ByName("OptHolder").Messages().ByName("WireItemsEntry")
	if !isUnauthoredSyntheticDescriptor(preSynthEntry) || !isUnauthoredSyntheticDescriptor(preSynthEntry.Fields().ByName("value")) {
		t.Fatalf("prebuilt wire-built MapEntry and value field must be classified as synthetic")
	}
}

func TestFileDefaultSymbolVisibilityAcrossBlankedAndErrorRecoveredOptionsRapid(t *testing.T) {
	t.Parallel()

	extSubSrc := []byte(`edition = "2023";
package ext.v1;
import "google/protobuf/descriptor.proto";
enum FakeVis {
  FAKE_VIS_UNKNOWN = 0;
  EXPORT_ALL = 1;
}
message SubDecoy {
  FakeVis default_symbol_visibility = 1 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    feature_support = { edition_introduced: EDITION_2023 },
    edition_defaults = { edition: EDITION_LEGACY, value: "FAKE_VIS_UNKNOWN" }
  ];
}
extend google.protobuf.FeatureSet {
  SubDecoy ext_sub = 9993;
}
`)

	type priorUtf8Mode uint8
	const (
		priorUtf8None priorUtf8Mode = iota
		priorUtf8Clean
		priorUtf8Swallowed
	)
	priorUtf8Gen := rapid.OneOf(
		rapid.Just(priorUtf8None),
		rapid.Just(priorUtf8Clean),
		rapid.Just(priorUtf8Swallowed),
	)

	type visOptionForm uint8
	const (
		visFormDotted visOptionForm = iota
		visFormAggregate
		visFormAggregateWithAngleDecoy
	)
	visFormGen := rapid.OneOf(
		rapid.Just(visFormDotted),
		rapid.Just(visFormAggregate),
		rapid.Just(visFormAggregateWithAngleDecoy),
	)

	type visOptionSpec struct {
		vis           string
		form          visOptionForm
		swallowBefore bool
	}
	visOptGen := rapid.Custom(func(rt *rapid.T) visOptionSpec {
		return visOptionSpec{
			vis: rapid.SampledFrom([]string{
				"EXPORT_ALL", "EXPORT_TOP_LEVEL", "LOCAL_ALL", "STRICT", "BOGUS_VIS",
			}).Draw(rt, "vis"),
			form:          visFormGen.Draw(rt, "form"),
			swallowBefore: rapid.Bool().Draw(rt, "swallow_before"),
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		ed := rapid.SampledFrom([]string{"2023", "2024", "2026"}).Draw(rt, "ed")
		useReadOnly := rapid.Bool().Draw(rt, "use_read_only")
		emptyDottedBefore := rapid.Bool().Draw(rt, "empty_dotted_before")
		angleBracketInvalidOuterBefore := rapid.Bool().Draw(rt, "angle_invalid_outer_before")
		pass2ParenBeforePass1 := rapid.Bool().Draw(rt, "pass2_paren_before_pass1")
		priorUtf8 := priorUtf8Gen.Draw(rt, "prior_utf8")
		optSpecs := rapid.SliceOfN(visOptGen, 1, 3).Draw(rt, "vis_opts")
		lastOmittedSemi := rapid.Bool().Draw(rt, "last_omit_semi")
		includeInnerDecoy := rapid.Bool().Draw(rt, "include_inner_decoy")

		var depBuf strings.Builder
		depBuf.WriteString(`edition = "` + ed + "\";\npackage dep.v1;\nimport \"google/protobuf/descriptor.proto\";\nimport \"ext/sub.proto\";\n")

		firstVis := ""
		sawFeatures := false
		if emptyDottedBefore {
			depBuf.WriteString("option features.default_symbol_visibility =\n")
		}
		if angleBracketInvalidOuterBefore {
			depBuf.WriteString("option features = < default_symbol_visibility: LOCAL_ALL >;\n")
		}
		if pass2ParenBeforePass1 {
			// Pass-2 parenthesized `(google.protobuf.FileOptions.features)` lexically before Pass-1
			// `option features...` only takes effect if zero valid Pass-1 `features` options exist.
			depBuf.WriteString("option (google.protobuf.FileOptions.features).utf8_validation = NONE;\n")
		}
		switch priorUtf8 {
		case priorUtf8Clean:
			depBuf.WriteString("option features = { utf8_validation: VERIFY };\n")
			sawFeatures = true
		case priorUtf8Swallowed:
			depBuf.WriteString("import\noption features = { utf8_validation: VERIFY };\n")
			sawFeatures = true
		}

		for i, spec := range optSpecs {
			if spec.swallowBefore {
				depBuf.WriteString("import\n")
			}
			switch spec.form {
			case visFormAggregate, visFormAggregateWithAngleDecoy:
				decoyField := ""
				if spec.form == visFormAggregateWithAngleDecoy {
					decoyField = "[ext.v1.ext_sub]: < default_symbol_visibility: EXPORT_ALL >, "
				}
				depBuf.WriteString("option features = { " + decoyField + "default_symbol_visibility: " + spec.vis + " }")
				if !sawFeatures && spec.vis != "BOGUS_VIS" {
					sawFeatures = true
					if firstVis == "" {
						firstVis = spec.vis
					}
				}
			default:
				depBuf.WriteString("option features.default_symbol_visibility = " + spec.vis)
				if spec.vis != "BOGUS_VIS" {
					sawFeatures = true
					if firstVis == "" {
						firstVis = spec.vis
					}
				}
			}
			omitSemi := i == len(optSpecs)-1 && lastOmittedSemi
			if !omitSemi {
				depBuf.WriteByte(';')
			}
			depBuf.WriteByte('\n')
		}
		// Decoy inside message braces (including after a broken line) must never override file-level visibility.
		if includeInnerDecoy {
			decoyVis := "EXPORT_ALL"
			if firstVis == "EXPORT_ALL" {
				decoyVis = "LOCAL_ALL"
			}
			depBuf.WriteString("import\nmessage DecoyCarrier {\n  option features.default_symbol_visibility = " + decoyVis + ";\n}\n")
		}
		depBuf.WriteString("message TopDefault {\n  message NestedDefault {}\n  extend google.protobuf.FieldOptions {\n    string nested_ext = 50011;\n  }\n}\n")
		if ed != "2023" {
			// Shadowed duplicate `export message TopExplicitLocal {}` after `local message TopExplicitLocal {}` must remain local!
			depBuf.WriteString("export message TopExplicitExport {}\nlocal message TopExplicitLocal {}\nexport message TopExplicitLocal {}\n")
		}

		appSrc := []byte("edition = \"2024\";\npackage app.v1;\nimport \"google/protobuf/descriptor.proto\";\nexport message Use {\n  dep.v1.TopDefault f1 = 1;\n  dep.v1.TopDefault.NestedDefault f2 = 2;\n  dep.v1.TopExplicitExport f3 = 3;\n  dep.v1.TopExplicitLocal f4 = 4;\n  string f5 = 5 [(dep.v1.TopDefault.nested_ext) = \"x\"];\n  dep.v1.Top\n  dep.v1.TopDefault.Nested\n}\n")
		wsOpts := Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"ext/sub.proto":    extSubSrc,
				"dep/v1/vis.proto": []byte(depBuf.String()),
				"app/v1/use.proto": appSrc,
			}),
			IncludeStandardImports: true,
		}
		if useReadOnly {
			wsOpts.Files = []string{"app/v1/use.proto"}
			wsOpts.ReadOnlyFiles = []string{"ext/sub.proto", "dep/v1/vis.proto"}
		} else {
			wsOpts.Files = []string{"ext/sub.proto", "dep/v1/vis.proto", "app/v1/use.proto"}
		}
		ws, err := New(wsOpts)
		if err != nil {
			rt.Fatal(err)
		}
		snap := ws.Snapshot()

		wantTopDefault := false
		wantNestedDefault := false
		switch firstVis {
		case "EXPORT_ALL":
			wantTopDefault, wantNestedDefault = true, true
		case "EXPORT_TOP_LEVEL":
			wantTopDefault, wantNestedDefault = true, false
		case "LOCAL_ALL", "STRICT":
			wantTopDefault, wantNestedDefault = false, false
		case "":
			switch ed {
			case "2023":
				wantTopDefault, wantNestedDefault = true, true
			case "2024":
				wantTopDefault, wantNestedDefault = true, false
			default:
				wantTopDefault, wantNestedDefault = false, false
			}
		}

		appStr := string(appSrc)
		checkSuggested := func(needle string, delta int, wantVisible bool) {
			rt.Helper()
			off := strings.Index(appStr, needle) + delta
			got, sErr := snap.SuggestedImports("app/v1/use.proto", off)
			if sErr != nil {
				rt.Fatalf("SuggestedImports(%s): %v", needle, sErr)
			}
			if wantVisible && !slices.Equal(got, []string{"dep/v1/vis.proto"}) {
				rt.Fatalf("SuggestedImports(%s) = %v, want [dep/v1/vis.proto] for dep:\n%s", needle, got, depBuf.String())
			}
			if !wantVisible && len(got) != 0 {
				rt.Fatalf("SuggestedImports(%s) leaked local symbol %v for dep:\n%s", needle, got, depBuf.String())
			}
		}
		checkSuggested("dep.v1.TopDefault f1", len("dep.v1.")+1, wantTopDefault)
		checkSuggested("dep.v1.TopDefault.NestedDefault f2", len("dep.v1.TopDefault.")+1, wantNestedDefault)
		topDefaultMaterialized := !lastOmittedSemi || includeInnerDecoy
		if !wantTopDefault || topDefaultMaterialized {
			checkSuggested("(dep.v1.TopDefault.nested_ext)", len("(dep.v1.TopDefault.")+1, wantTopDefault)
		}
		if ed != "2023" {
			checkSuggested("dep.v1.TopExplicitExport f3", len("dep.v1.")+1, true)
			checkSuggested("dep.v1.TopExplicitLocal f4", len("dep.v1.")+1, false)
		}

		compOff := strings.Index(appStr, "dep.v1.Top\n") + len("dep.v1.Top")
		items, cErr := snap.Completions("app/v1/use.proto", compOff)
		if cErr != nil {
			rt.Fatalf("Completions: %v", cErr)
		}
		hasComp := func(list []CompletionItem, label string) bool {
			for _, it := range list {
				if strings.HasSuffix(it.Label, label) {
					return true
				}
			}
			return false
		}
		if hasComp(items, "TopDefault") != wantTopDefault {
			rt.Fatalf("Completions(TopDefault) present=%v, want %v for dep:\n%s", hasComp(items, "TopDefault"), wantTopDefault, depBuf.String())
		}
		if ed != "2023" {
			if !hasComp(items, "TopExplicitExport") || hasComp(items, "TopExplicitLocal") {
				rt.Fatalf("Completions explicit export/local mismatch for dep:\n%s", depBuf.String())
			}
		}
		nestedOff := strings.Index(appStr, "dep.v1.TopDefault.Nested\n") + len("dep.v1.TopDefault.Nested")
		nestedItems, nErr := snap.Completions("app/v1/use.proto", nestedOff)
		if nErr != nil {
			rt.Fatalf("Completions(Nested): %v", nErr)
		}
		if hasComp(nestedItems, "NestedDefault") != wantNestedDefault {
			rt.Fatalf("Completions(NestedDefault) present=%v, want %v for dep:\n%s", hasComp(nestedItems, "NestedDefault"), wantNestedDefault, depBuf.String())
		}
	})

	// Edition 2026 core features (`STYLE2026`, `enforce_proto_limits: PROTO_LIMITS2026`), unmatched `<` inside `{ ... }`,
	// malformed aggregate `{ ..., 123 }`, incomplete `option features.(pb.go).api_level =\n`, `*_UNKNOWN` core feature zero-sentinel,
	// and field-vs-nested-message `Outer.Sub` collision.
	for _, tc := range []struct {
		name           string
		depSrc         string
		wantTopVisible bool
		readOnly       bool
	}{
		{
			name:           "edition2026_style2026_and_proto_limits2026_aggregate_readonly",
			depSrc:         "edition = \"2026\";\npackage dep.v1;\noption features = {\n  enforce_naming_style: STYLE2026,\n  enforce_proto_limits: PROTO_LIMITS2026,\n  default_symbol_visibility: EXPORT_ALL\n};\nmessage TopDefault {}\n",
			wantTopVisible: true,
			readOnly:       true,
		},
		{
			name:           "unmatched_angle_inside_recovered_braces_does_not_swallow_next_option",
			depSrc:         "edition = \"2024\";\npackage dep.v1;\nimport\noption features = { [dep.v1.ext]: < };\noption features.default_symbol_visibility = LOCAL_ALL;\nmessage TopDefault {}\n",
			wantTopVisible: false,
		},
		{
			name:           "malformed_aggregate_rejected_so_subsequent_export_all_applies",
			depSrc:         "edition = \"2026\";\npackage dep.v1;\noption features = { default_symbol_visibility: LOCAL_ALL, 123 };\noption features.default_symbol_visibility = EXPORT_ALL;\nmessage TopDefault {}\n",
			wantTopVisible: true,
		},
		{
			name:           "incomplete_custom_feature_option_does_not_lock_features_aggregate",
			depSrc:         "edition = \"2024\";\npackage dep.v1;\noption features.(pb.go).api_level =\noption features = { default_symbol_visibility: LOCAL_ALL };\nmessage TopDefault {}\n",
			wantTopVisible: false,
		},
		{
			name:           "unknown_zero_core_feature_invalidates_authored_features_to_edition_baseline",
			depSrc:         "edition = \"2024\";\npackage dep.v1;\noption features.default_symbol_visibility = LOCAL_ALL;\noption features.utf8_validation = UTF8_VALIDATION_UNKNOWN;\nmessage TopDefault {}\n",
			wantTopVisible: true,
		},
		{
			name:           "empty_parens_custom_feature_option_does_not_lock_features_aggregate",
			depSrc:         "edition = \"2024\";\npackage dep.v1;\noption features.() = 1;\noption features = { default_symbol_visibility: LOCAL_ALL };\nmessage TopDefault {}\n",
			wantTopVisible: false,
		},
		{
			name:           "malformed_custom_feature_aggregate_ast_does_not_lock_features_aggregate",
			depSrc:         "edition = \"2024\";\npackage dep.v1;\noption features.(pb.go) = { 123 };\noption features = { default_symbol_visibility: LOCAL_ALL };\nmessage TopDefault {}\n",
			wantTopVisible: false,
		},
		{
			name:           "malformed_custom_feature_aggregate_recovered_does_not_lock_features_aggregate",
			depSrc:         "edition = \"2024\";\npackage dep.v1;\nimport\noption features.(pb.go) = { 123 };\noption features = { default_symbol_visibility: LOCAL_ALL };\nmessage TopDefault {}\n",
			wantTopVisible: false,
		},
		{
			name:           "non_ident_parens_custom_feature_recovered_does_not_lock_features_aggregate",
			depSrc:         "edition = \"2024\";\npackage dep.v1;\nimport\noption features.(123) = 1;\noption features = { default_symbol_visibility: LOCAL_ALL };\nmessage TopDefault {}\n",
			wantTopVisible: false,
		},
		{
			name:           "numeric_enum_value_in_recovered_features_aggregate",
			depSrc:         "edition = \"2024\";\npackage dep.v1;\nimport\noption features = { default_symbol_visibility: 3 };\nmessage TopDefault {}\n",
			wantTopVisible: false,
		},
		{
			name:           "any_url_in_recovered_features_aggregate_rejected_so_subsequent_applies",
			depSrc:         "edition = \"2024\";\npackage dep.v1;\nimport\noption features = { [type.googleapis.com/dep.v1.TopDefault]: {}, default_symbol_visibility: EXPORT_ALL };\noption features = { default_symbol_visibility: 3 };\nmessage TopDefault {}\n",
			wantTopVisible: false,
		},
		{
			name:           "unknown_ext_followed_by_unknown_zero_sentinel_preserves_edition2026_strict",
			depSrc:         "edition = \"2026\";\npackage dep.v1;\noption features = { [dep.v1.unknown_ext]: 1, default_symbol_visibility: EXPORT_ALL };\noption features = { default_symbol_visibility: DEFAULT_SYMBOL_VISIBILITY_UNKNOWN };\nmessage TopDefault {}\n",
			wantTopVisible: false,
		},
	} {
		appProbe := []byte("edition = \"2024\";\npackage app.v1;\nexport message Use {\n  dep.v1.TopDefault f1 = 1;\n}\n")
		wsCaseOpts := Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dep/v1/vis.proto": []byte(tc.depSrc),
				"app/v1/use.proto": appProbe,
			}),
			Files: []string{"dep/v1/vis.proto", "app/v1/use.proto"},
		}
		if tc.readOnly {
			wsCaseOpts.Files = []string{"app/v1/use.proto"}
			wsCaseOpts.ReadOnlyFiles = []string{"dep/v1/vis.proto"}
		}
		wsCase, err := New(wsCaseOpts)
		if err != nil {
			t.Fatal(err)
		}
		gotImp, err := wsCase.Snapshot().SuggestedImports("app/v1/use.proto", strings.Index(string(appProbe), "TopDefault")+2)
		if err != nil {
			t.Fatal(err)
		}
		if tc.wantTopVisible && !slices.Equal(gotImp, []string{"dep/v1/vis.proto"}) {
			t.Fatalf("%s SuggestedImports = %v, want [dep/v1/vis.proto]", tc.name, gotImp)
		}
		if !tc.wantTopVisible && len(gotImp) != 0 {
			t.Fatalf("%s SuggestedImports leaked local TopDefault: %v", tc.name, gotImp)
		}
	}

	fieldVsMsgDep := []byte("edition = \"2024\";\npackage dep.v1;\nexport message Outer {\n  int32 Sub = 1;\n  export message Sub {}\n}\n")
	fieldVsMsgApp := []byte("edition = \"2024\";\npackage app.v1;\nimport \"dep/v1/col.proto\";\nexport message Use {\n  dep.v1.Outer.S\n}\n")
	wsFieldCol, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep/v1/col.proto": fieldVsMsgDep,
			"app/v1/use.proto": fieldVsMsgApp,
		}),
		Files: []string{"dep/v1/col.proto", "app/v1/use.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	colItems, err := wsFieldCol.Snapshot().Completions("app/v1/use.proto", strings.Index(string(fieldVsMsgApp), "Outer.S")+len("Outer.S"))
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range colItems {
		if strings.HasSuffix(it.Label, "Sub") {
			t.Fatalf("expected shadowed `export message Sub` after `int32 Sub = 1;` to be omitted from type completions, got %+v", it)
		}
	}
}

func TestVisibilityCompilerOracleRapid(t *testing.T) {
	t.Parallel()

	extFeatSrc := []byte(`edition = "2024";
package ext.v1;
import "google/protobuf/descriptor.proto";
export message ExtFeat {
  int32 flag = 1 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    feature_support = { edition_introduced: EDITION_2023 },
    edition_defaults = { edition: EDITION_LEGACY, value: "0" }
  ];
}
extend google.protobuf.FeatureSet {
  ExtFeat ext_feat = 9991;
}
`)

	shadowGoogleSrc := []byte(`edition = "2024";
package dep.v1;
export message google {}
`)

	type descImportMode uint8
	const (
		descImportNone descImportMode = iota
		descImportRegular
		descImportRegularWithExtend
		descImportOption
	)
	descImportGen := rapid.OneOf(
		rapid.Just(descImportNone),
		rapid.Just(descImportRegular),
		rapid.Just(descImportRegularWithExtend),
		rapid.Just(descImportOption),
	)

	type googleShadowMode uint8
	const (
		googleShadowNone googleShadowMode = iota
		googleShadowLocalMsg
		googleShadowSubPkgFeatureSet
		googleShadowImportedMsg
	)
	googleShadowGen := rapid.OneOf(
		rapid.Just(googleShadowNone),
		rapid.Just(googleShadowLocalMsg),
		rapid.Just(googleShadowSubPkgFeatureSet),
		rapid.Just(googleShadowImportedMsg),
	)

	visTokGen := rapid.SampledFrom([]string{
		"EXPORT_ALL", "EXPORT_TOP_LEVEL", "LOCAL_ALL", "STRICT",
		"DEFAULT_SYMBOL_VISIBILITY_UNKNOWN", "BOGUS_VIS",
		"0", "1", "2", "3", "4", "99", "-1", "0x1", "0x3",
	})
	utf8TokGen := rapid.SampledFrom([]string{
		"VERIFY", "NONE", "UTF8_VALIDATION_UNKNOWN", "0", "2", "3",
	})

	type stmtRenderFn func(depPkg string) string
	stmtBodyGen := rapid.OneOf(
		rapid.Custom(func(rt *rapid.T) stmtRenderFn {
			v := visTokGen.Draw(rt, "vis_tok")
			return func(string) string {
				return "option features = { default_symbol_visibility: " + v + " }"
			}
		}),
		rapid.Custom(func(rt *rapid.T) stmtRenderFn {
			v := visTokGen.Draw(rt, "vis_tok")
			return func(string) string {
				return "option features.default_symbol_visibility = " + v
			}
		}),
		rapid.Custom(func(rt *rapid.T) stmtRenderFn {
			v := visTokGen.Draw(rt, "vis_tok")
			return func(string) string {
				return "option features = { [dep.v1.unknown_ext]: 1, default_symbol_visibility: " + v + " }"
			}
		}),
		rapid.Custom(func(rt *rapid.T) stmtRenderFn {
			v := visTokGen.Draw(rt, "vis_tok")
			return func(depPkg string) string {
				return "option features = { [type.googleapis.com/" + depPkg + ".TopDefault]: {}, default_symbol_visibility: " + v + " }"
			}
		}),
		rapid.Just(stmtRenderFn(func(string) string {
			return "option features.(dep.v1.unknown_ext) = 1"
		})),
		rapid.Just(stmtRenderFn(func(string) string {
			return "option features.(ext.v1.ext_feat).flag = 1"
		})),
		rapid.Custom(func(rt *rapid.T) stmtRenderFn {
			v := visTokGen.Draw(rt, "vis_tok")
			return func(string) string {
				return "option features = { [ext.v1.ext_feat]: { flag: 1 }, default_symbol_visibility: " + v + " }"
			}
		}),
		rapid.Just(stmtRenderFn(func(depPkg string) string {
			return "option features.(" + depPkg + ".same_file_feat) = 1"
		})),
		rapid.Custom(func(rt *rapid.T) stmtRenderFn {
			u := utf8TokGen.Draw(rt, "utf8_tok")
			v := visTokGen.Draw(rt, "vis_tok")
			return func(string) string {
				return "option features = { utf8_validation: " + u + ", default_symbol_visibility: " + v + " }"
			}
		}),
		rapid.Just(stmtRenderFn(func(string) string {
			return "option features.utf8_validation = UTF8_VALIDATION_UNKNOWN"
		})),
		rapid.Custom(func(rt *rapid.T) stmtRenderFn {
			v := visTokGen.Draw(rt, "vis_tok")
			return func(string) string {
				return "option (google.protobuf.FileOptions.features).default_symbol_visibility = " + v
			}
		}),
		rapid.Custom(func(rt *rapid.T) stmtRenderFn {
			v := visTokGen.Draw(rt, "vis_tok")
			return func(string) string {
				return "option features.(google.protobuf.FeatureSet.default_symbol_visibility) = " + v
			}
		}),
		rapid.Custom(func(rt *rapid.T) stmtRenderFn {
			v := visTokGen.Draw(rt, "vis_tok")
			return func(string) string {
				return "option features.(FeatureSet.default_symbol_visibility) = " + v
			}
		}),
	)

	type recoverWrapSpec struct {
		prefix string
		term   string
	}
	recoverGen := rapid.OneOf(
		rapid.Just(recoverWrapSpec{prefix: "", term: ";"}),
		rapid.Just(recoverWrapSpec{prefix: "import\n", term: ";"}),
		rapid.Just(recoverWrapSpec{prefix: "option features.(pb.go).api_level =\n", term: ";"}),
		rapid.Just(recoverWrapSpec{prefix: "", term: ""}),
		rapid.Just(recoverWrapSpec{prefix: "import \"typing_incomplete\n", term: ";"}),
		rapid.Just(recoverWrapSpec{prefix: "option go_package = \"esc\\\"\n", term: ";"}),
	)

	type oracleStmtSpec struct {
		render  stmtRenderFn
		recover recoverWrapSpec
	}
	stmtGen := rapid.Custom(func(rt *rapid.T) oracleStmtSpec {
		return oracleStmtSpec{
			render:  stmtBodyGen.Draw(rt, "stmt_body"),
			recover: recoverGen.Draw(rt, "stmt_recover"),
		}
	})

	type trailingFaultMode uint8
	const (
		trailingFaultNone trailingFaultMode = iota
		trailingFaultTypingMsg
		trailingFaultSwallowedDecoy
		trailingFaultStrayNumber
		trailingFaultIncompleteFeaturesDot
	)
	trailingFaultGen := rapid.OneOf(
		rapid.Just(trailingFaultNone),
		rapid.Just(trailingFaultTypingMsg),
		rapid.Just(trailingFaultSwallowedDecoy),
		rapid.Just(trailingFaultStrayNumber),
		rapid.Just(trailingFaultIncompleteFeaturesDot),
	)

	rapid.Check(t, func(rt *rapid.T) {
		ed := rapid.SampledFrom([]string{
			"2023", "2024", "2026",
			"MAX", "99997_TEST_ONLY", "1_TEST_ONLY", "LEGACY", "UNSTABLE", "202",
		}).Draw(rt, "ed")
		atLeast2024Syntax := ed == "2024" || ed == "2026" || ed == "UNSTABLE" || ed == "99997_TEST_ONLY" || ed == "MAX"
		useReadOnly := rapid.Bool().Draw(rt, "use_read_only")
		descImp := descImportGen.Draw(rt, "desc_import")
		shadowKind := googleShadowGen.Draw(rt, "google_shadow")
		importExtFeat := rapid.Bool().Draw(rt, "import_ext_feat")
		stmts := rapid.SliceOfN(stmtGen, 1, 3).Draw(rt, "stmts")
		trailingErr := trailingFaultGen.Draw(rt, "trailing_fault")

		depPkg := "dep.v1"
		if shadowKind == googleShadowSubPkgFeatureSet {
			depPkg = "google.protobuf.sub"
		}

		var cleanBuf, dirtyBuf strings.Builder
		writeBoth := func(s string) {
			cleanBuf.WriteString(s)
			dirtyBuf.WriteString(s)
		}
		writeBoth(`edition = "` + ed + "\";\npackage " + depPkg + ";\n")
		switch descImp {
		case descImportRegular, descImportRegularWithExtend:
			writeBoth("import \"google/protobuf/descriptor.proto\";\n")
		case descImportOption:
			if atLeast2024Syntax {
				writeBoth("import option \"google/protobuf/descriptor.proto\";\n")
			}
		}
		if importExtFeat {
			writeBoth("import \"ext/feat.proto\";\n")
		}
		if shadowKind == googleShadowImportedMsg && depPkg == "dep.v1" {
			writeBoth("import \"shadow/google.proto\";\n")
		}
		if descImp == descImportRegularWithExtend {
			writeBoth("extend google.protobuf.MessageOptions { string dep_marker = 50901; }\n")
			writeBoth("extend google.protobuf.FeatureSet { int32 same_file_feat = 9992 [retention = RETENTION_RUNTIME, targets = TARGET_TYPE_FILE, feature_support = { edition_introduced: EDITION_2023 }, edition_defaults = { edition: EDITION_LEGACY, value: \"0\" }]; }\n")
		}
		switch shadowKind {
		case googleShadowLocalMsg:
			if !atLeast2024Syntax {
				writeBoth("message google {}\n")
			} else {
				writeBoth("export message google {}\n")
			}
		case googleShadowSubPkgFeatureSet:
			if !atLeast2024Syntax {
				writeBoth("message FeatureSet {}\n")
			} else {
				writeBoth("export message FeatureSet {}\n")
			}
		}

		for _, st := range stmts {
			stmtCore := st.render(depPkg)
			cleanBuf.WriteString(stmtCore + ";\n")
			dirtyBuf.WriteString(st.recover.prefix + stmtCore + st.recover.term + "\n")
		}

		if trailingErr == trailingFaultStrayNumber {
			if strings.HasSuffix(dirtyBuf.String(), ";\n") {
				for _, buf := range []*strings.Builder{&cleanBuf, &dirtyBuf} {
					s := strings.TrimRight(buf.String(), "\n")
					buf.Reset()
					buf.WriteString(s + "123;\n")
				}
			} else {
				writeBoth("123;\n")
			}
		}

		writeBoth("message TopDefault {\n  message NestedDefault {}\n}\n")
		if atLeast2024Syntax {
			writeBoth("export message ClashMsgFirst {}\nlocal enum ClashMsgFirst { CLASH_M_ZERO = 0; }\n")
			writeBoth("local enum ClashEnumFirst { CLASH_E_ZERO = 0; }\nexport message ClashEnumFirst {}\n")
		}
		hasDecoyCarrier := trailingErr == trailingFaultSwallowedDecoy
		switch trailingErr {
		case trailingFaultTypingMsg:
			writeBoth("message TypingNow\n")
		case trailingFaultSwallowedDecoy:
			dirtyBuf.WriteString("import\nmessage DecoyCarrier {\n  option features.message_encoding = DELIMITED;\n}\n")
			cleanBuf.WriteString("message DecoyCarrier {\n  option features.message_encoding = DELIMITED;\n}\n")
		case trailingFaultIncompleteFeaturesDot:
			writeBoth("option features.\n")
		}
		cleanOracleSrc := []byte(cleanBuf.String())
		depSrc := []byte(dirtyBuf.String())

		// Compiler ground truth in an isolated per-trial Workspace: check whether referencing TopDefault or NestedDefault from another file triggers CodeSymbolVisibility.
		oracleProbe := []byte("edition = \"2024\";\npackage oracle.v1;\nimport \"dep/v1/vis.proto\";\nexport message Probe {\n  ." + depPkg + ".TopDefault f_top = 1;\n  ." + depPkg + ".TopDefault.NestedDefault f_nested = 2;\n}\n")
		oracleWS, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"ext/feat.proto":      extFeatSrc,
				"shadow/google.proto": shadowGoogleSrc,
				"dep/v1/vis.proto":    cleanOracleSrc,
				"oracle/probe.proto":  oracleProbe,
			}),
			Files:                  []string{"ext/feat.proto", "shadow/google.proto", "dep/v1/vis.proto", "oracle/probe.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatal(err)
		}
		oracleRes, err := oracleWS.Snapshot().Compile([]string{"oracle/probe.proto"}, CompileOptions{Partial: true})
		if oracleRes == nil {
			rt.Fatalf("Compile oracle returned nil result: %v", err)
		}
		wantTopVisible := true
		wantNestedVisible := true
		for _, dg := range oracleRes.Diagnostics() {
			if dg.File == "oracle/probe.proto" && dg.Code == compile.CodeSymbolVisibility {
				if strings.Contains(dg.Message, "NestedDefault") {
					wantNestedVisible = false
				} else if strings.Contains(dg.Message, "TopDefault") {
					wantTopVisible = false
				}
			}
		}

		for _, callerImportsDep := range []bool{false, true} {
			var appBuf strings.Builder
			appBuf.WriteString("edition = \"2024\";\npackage app.v1;\nimport \"google/protobuf/descriptor.proto\";\nimport \"google/protobuf/any.proto\";\n")
			if callerImportsDep {
				appBuf.WriteString("import \"dep/v1/vis.proto\";\n")
			}
			appBuf.WriteString("extend google.protobuf.MessageOptions { google.protobuf.Any any_opt = 50902; }\n")
			appBuf.WriteString("export message Use {\n")
			if !callerImportsDep {
				appBuf.WriteString("  " + depPkg + ".TopDefault f_sug_top = 1;\n")
				appBuf.WriteString("  " + depPkg + ".TopDefault.NestedDefault f_sug_nested = 2;\n")
				if hasDecoyCarrier {
					appBuf.WriteString("  " + depPkg + ".DecoyCarrier f_sug_decoy = 3;\n")
				}
			}
			appBuf.WriteString("  option (app.v1.any_opt) = { [type.googleapis.com/" + depPkg + ".Top\n")
			appBuf.WriteString("  };\n")
			if hasDecoyCarrier {
				appBuf.WriteString("  option (app.v1.any_opt) = { [type.googleapis.com/" + depPkg + ".Decoy\n")
				appBuf.WriteString("  };\n")
			}
			appBuf.WriteString("  " + depPkg + ".Top\n")
			appBuf.WriteString("  " + depPkg + ".TopDefault.Nested\n")
			if hasDecoyCarrier {
				appBuf.WriteString("  " + depPkg + ".Decoy\n")
			}
			if atLeast2024Syntax {
				appBuf.WriteString("  " + depPkg + ".Clash\n")
			}
			appBuf.WriteString("}\n")
			appSrc := []byte(appBuf.String())
			appStr := string(appSrc)

			wsOpts := Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"ext/feat.proto":      extFeatSrc,
					"shadow/google.proto": shadowGoogleSrc,
					"dep/v1/vis.proto":    depSrc,
					"app/v1/use.proto":    appSrc,
				}),
				IncludeStandardImports: true,
			}
			if useReadOnly {
				wsOpts.Files = []string{"app/v1/use.proto"}
				wsOpts.ReadOnlyFiles = []string{"ext/feat.proto", "shadow/google.proto", "dep/v1/vis.proto"}
			} else {
				wsOpts.Files = []string{"ext/feat.proto", "shadow/google.proto", "dep/v1/vis.proto", "app/v1/use.proto"}
			}
			ws, wErr := New(wsOpts)
			if wErr != nil {
				rt.Fatal(wErr)
			}
			snap := ws.Snapshot()

			if !callerImportsDep {
				topSugOff := strings.Index(appStr, depPkg+".TopDefault f_sug_top") + len(depPkg+".") + 2
				gotTopSug, err := snap.SuggestedImports("app/v1/use.proto", topSugOff)
				if err != nil {
					rt.Fatal(err)
				}
				if (len(gotTopSug) > 0) != wantTopVisible {
					rt.Fatalf("SuggestedImports(TopDefault) = %v, wantVisible=%v for dep:\n%s", gotTopSug, wantTopVisible, depSrc)
				}
				nestSugOff := strings.Index(appStr, depPkg+".TopDefault.NestedDefault f_sug_nested") + len(depPkg+".TopDefault.") + 2
				gotNestSug, err := snap.SuggestedImports("app/v1/use.proto", nestSugOff)
				if err != nil {
					rt.Fatal(err)
				}
				if (len(gotNestSug) > 0) != wantNestedVisible {
					rt.Fatalf("SuggestedImports(NestedDefault) = %v, wantVisible=%v for dep:\n%s", gotNestSug, wantNestedVisible, depSrc)
				}
				if hasDecoyCarrier {
					decoySugOff := strings.Index(appStr, depPkg+".DecoyCarrier f_sug_decoy") + len(depPkg+".") + 2
					gotDecoySug, err := snap.SuggestedImports("app/v1/use.proto", decoySugOff)
					if err != nil {
						rt.Fatal(err)
					}
					if (len(gotDecoySug) > 0) != wantTopVisible {
						rt.Fatalf("SuggestedImports(DecoyCarrier) = %v, wantVisible=%v for dep:\n%s", gotDecoySug, wantTopVisible, depSrc)
					}
				}
			}

			hasLabelSuffix := func(list []CompletionItem, suffix string) bool {
				for _, it := range list {
					if strings.HasSuffix(it.Label, suffix) {
						return true
					}
				}
				return false
			}

			topCompOff := strings.Index(appStr, "  "+depPkg+".Top\n") + len("  "+depPkg+".Top")
			topItems, err := snap.Completions("app/v1/use.proto", topCompOff)
			if err != nil {
				rt.Fatal(err)
			}
			if hasLabelSuffix(topItems, "TopDefault") != wantTopVisible {
				rt.Fatalf("Completions(TopDefault, imported=%v, ro=%v) = %v, want %v for dep:\n%s",
					callerImportsDep, useReadOnly, hasLabelSuffix(topItems, "TopDefault"), wantTopVisible, depSrc)
			}

			nestCompOff := strings.Index(appStr, "  "+depPkg+".TopDefault.Nested\n") + len("  "+depPkg+".TopDefault.Nested")
			nestItems, err := snap.Completions("app/v1/use.proto", nestCompOff)
			if err != nil {
				rt.Fatal(err)
			}
			if hasLabelSuffix(nestItems, "NestedDefault") != wantNestedVisible {
				rt.Fatalf("Completions(NestedDefault, imported=%v, ro=%v) = %v, want %v for dep:\n%s",
					callerImportsDep, useReadOnly, hasLabelSuffix(nestItems, "NestedDefault"), wantNestedVisible, depSrc)
			}

			anyCompOff := strings.Index(appStr, "[type.googleapis.com/"+depPkg+".Top\n") + len("[type.googleapis.com/"+depPkg+".Top")
			anyItems, err := snap.Completions("app/v1/use.proto", anyCompOff)
			if err != nil {
				rt.Fatal(err)
			}
			if hasLabelSuffix(anyItems, "TopDefault]") != wantTopVisible {
				rt.Fatalf("Any Completions(TopDefault, imported=%v, ro=%v) = %v, want %v for dep:\n%s",
					callerImportsDep, useReadOnly, hasLabelSuffix(anyItems, "TopDefault]"), wantTopVisible, depSrc)
			}

			if hasDecoyCarrier {
				decoyCompOff := strings.Index(appStr, "  "+depPkg+".Decoy\n") + len("  "+depPkg+".Decoy")
				decoyItems, err := snap.Completions("app/v1/use.proto", decoyCompOff)
				if err != nil {
					rt.Fatal(err)
				}
				if hasLabelSuffix(decoyItems, "DecoyCarrier") != wantTopVisible {
					rt.Fatalf("Completions(DecoyCarrier, imported=%v, ro=%v) = %v, want %v for dep:\n%s",
						callerImportsDep, useReadOnly, hasLabelSuffix(decoyItems, "DecoyCarrier"), wantTopVisible, depSrc)
				}

				anyDecoyOff := strings.Index(appStr, "[type.googleapis.com/"+depPkg+".Decoy\n") + len("[type.googleapis.com/"+depPkg+".Decoy")
				anyDecoyItems, err := snap.Completions("app/v1/use.proto", anyDecoyOff)
				if err != nil {
					rt.Fatal(err)
				}
				if hasLabelSuffix(anyDecoyItems, "DecoyCarrier]") != wantTopVisible {
					rt.Fatalf("Any Completions(DecoyCarrier, imported=%v, ro=%v) = %v, want %v for dep:\n%s",
						callerImportsDep, useReadOnly, hasLabelSuffix(anyDecoyItems, "DecoyCarrier]"), wantTopVisible, depSrc)
				}
			}

			if atLeast2024Syntax {
				clashOff := strings.Index(appStr, "  "+depPkg+".Clash\n") + len("  "+depPkg+".Clash")
				clashItems, err := snap.Completions("app/v1/use.proto", clashOff)
				if err != nil {
					rt.Fatal(err)
				}
				if !hasLabelSuffix(clashItems, "ClashMsgFirst") || hasLabelSuffix(clashItems, "ClashEnumFirst") {
					rt.Fatalf("cross-kind duplicate visibility mismatch (imported=%v, ro=%v): items=%+v for dep:\n%s",
						callerImportsDep, useReadOnly, clashItems, depSrc)
				}
			}
		}
	})
}

func TestCleanTopLevelFeaturesWithTrailingSyntaxErrorPreservesDescriptorVisibility(t *testing.T) {
	depSrc := []byte(`edition = "2026";
package dep.v1;

option features = {
  [nonexistent.ext]: 1
  default_symbol_visibility: EXPORT_ALL
};

message TopDefault {
  string id = 1;
}

export message TypingNow
`)
	appSrc := []byte(`edition = "2026";
package app.v1;

import "dep/v1/types.proto";

export message Use {
  dep.v1.Top
}
`)
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep/v1/types.proto": depSrc,
			"app/v1/use.proto":   appSrc,
		}),
		Files:                  []string{"dep/v1/types.proto", "app/v1/use.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	off := strings.Index(string(appSrc), "dep.v1.Top") + len("dep.v1.Top")
	items, err := ws.Snapshot().Completions("app/v1/use.proto", off)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if strings.HasSuffix(it.Label, "TopDefault") {
			t.Fatalf("Completions leaked VISIBILITY_LOCAL TopDefault when clean option features was rejected by compiler and file had trailing syntax error: %+v", items)
		}
	}

	depNestedErrSrc := append(slices.Clone(depSrc), []byte("\nimport\nmessage DecoyCarrier {\n  option features.message_encoding = DELIMITED;\n}\n")...)
	appDecoySrc := []byte(`edition = "2026";
package app.v1;

import "dep/v1/types.proto";

export message Use {
  dep.v1.Top
  dep.v1.Decoy
}
`)
	wsNested, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep/v1/types.proto": depNestedErrSrc,
			"app/v1/use.proto":   appDecoySrc,
		}),
		Files:                  []string{"dep/v1/types.proto", "app/v1/use.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	nestedTopOff := strings.Index(string(appDecoySrc), "dep.v1.Top") + len("dep.v1.Top")
	nestedItems, err := wsNested.Snapshot().Completions("app/v1/use.proto", nestedTopOff)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range nestedItems {
		if strings.HasSuffix(it.Label, "TopDefault") {
			t.Fatalf("Completions leaked VISIBILITY_LOCAL TopDefault when braced error run contained nested option features: %+v", nestedItems)
		}
	}
	nestedDecoyOff := strings.Index(string(appDecoySrc), "dep.v1.Decoy") + len("dep.v1.Decoy")
	decoyItems, err := wsNested.Snapshot().Completions("app/v1/use.proto", nestedDecoyOff)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range decoyItems {
		if strings.HasSuffix(it.Label, "DecoyCarrier") {
			t.Fatalf("Completions leaked swallowed VISIBILITY_LOCAL DecoyCarrier via CST fallback: %+v", decoyItems)
		}
	}

	depAdjErrSrc := []byte(`edition = "2026";
package dep.v1;

option features = {
  [nonexistent.ext]: 1
  default_symbol_visibility: EXPORT_ALL
};123

message TopDefault {
  string id = 1;
}
`)
	wsAdj, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep/v1/types.proto": depAdjErrSrc,
			"app/v1/use.proto":   appSrc,
		}),
		Files:                  []string{"dep/v1/types.proto", "app/v1/use.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	adjItems, err := wsAdj.Snapshot().Completions("app/v1/use.proto", off)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range adjItems {
		if strings.HasSuffix(it.Label, "TopDefault") {
			t.Fatalf("Completions leaked VISIBILITY_LOCAL TopDefault when adjacent syntax error touched OptionDecl semicolon boundary: %+v", adjItems)
		}
	}

	for idx, stubDepSrc := range [][]byte{
		[]byte("edition = \"2026\";\npackage dep.v1;\noption features = { [nonexistent.ext]: 1, default_symbol_visibility: EXPORT_ALL };\nmessage TopDefault { string id = 1; }\noption features.\n"),
		[]byte("edition = \"2024\";\npackage dep.v1;\noption features.(dep.v1.unknown_ext) = 1;\noption features = { default_symbol_visibility: LOCAL_ALL };\nmessage TopDefault { string id = 1; }\noption features.\n"),
	} {
		wsStub, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dep/v1/types.proto": stubDepSrc,
				"app/v1/use.proto":   appSrc,
			}),
			Files:                  []string{"dep/v1/types.proto", "app/v1/use.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		stubItems, err := wsStub.Snapshot().Completions("app/v1/use.proto", off)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range stubItems {
			if strings.HasSuffix(it.Label, "TopDefault") {
				t.Fatalf("case %d: Completions leaked VISIBILITY_LOCAL TopDefault with trailing `option features.` stub: %+v", idx, stubItems)
			}
		}
	}

	clashSrc := []byte("edition = \"2026\";\npackage dep;\nexport message v1 {}\n")
	depPkgClashSrc := []byte(`edition = "2026";
package dep.v1;

import "dep/clash.proto";

option features = {
  [nonexistent.ext]: 1
  default_symbol_visibility: EXPORT_ALL
};

message TopDefault {
  string id = 1;
}

export message TopExport {
  string id = 1;
}
`)
	wsClash, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep/clash.proto":    clashSrc,
			"dep/v1/types.proto": depPkgClashSrc,
			"app/v1/use.proto":   appSrc,
		}),
		Files:                  []string{"dep/clash.proto", "dep/v1/types.proto", "app/v1/use.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	clashItems, err := wsClash.Snapshot().Completions("app/v1/use.proto", off)
	if err != nil {
		t.Fatal(err)
	}
	sawTopExport := false
	for _, it := range clashItems {
		if strings.HasSuffix(it.Label, "TopDefault") {
			t.Fatalf("Completions leaked VISIBILITY_LOCAL TopDefault when partial descriptor package was renamed: %+v", clashItems)
		}
		if it.Label == "dep.v1.TopExport" {
			sawTopExport = true
		}
	}
	if !sawTopExport {
		t.Fatalf("Completions missed dep.v1.TopExport when partial descriptor package collided: %+v", clashItems)
	}

	optsSrc := []byte(`edition = "2024";
package dep.v1;

import "google/protobuf/descriptor.proto";

export enum Mode {
  M0 = 0;
  M1 = 1;
}

export message Opt {
  Mode mode = 1;
  string tag = 2;
}

extend google.protobuf.MessageOptions {
  Opt my_opt = 50001;
}

// Doc on TopExport.
export message TopExport {
  int32 id = 1 [deprecated = true];
}
`)
	useFullSrc := []byte(`edition = "2024";
package app.v1;

import "dep/v1/opts.proto";
import "google/protobuf/descriptor.proto";
import "google/protobuf/any.proto";

extend google.protobuf.MessageOptions {
  google.protobuf.Any any_opt = 50009;
}

export message Use {
  option (dep.v1.my_opt).mode = M1;
  option (app.v1.any_opt) = {
    [type.googleapis.com/dep.v1.Opt]: {
      tag: "ok"
    }
  };
  dep.v1.TopExport item = 1;
}
`)
	wsCleanBuild, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep/v1/opts.proto": optsSrc,
			"app/pre_use.proto": useFullSrc,
		}),
		Files:                  []string{"dep/v1/opts.proto", "app/pre_use.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	preFullRes, err := wsCleanBuild.Snapshot().Compile([]string{"app/pre_use.proto"}, CompileOptions{IncludeImports: true})
	if err != nil {
		t.Fatal(err)
	}
	preOnlyRes, err := wsCleanBuild.Snapshot().Compile([]string{"app/pre_use.proto"}, CompileOptions{IncludeImports: false})
	if err != nil {
		t.Fatal(err)
	}
	strippedPreSet, err := descriptor.BuildFileDescriptorSet(preOnlyRes.DescriptorSet(), descriptor.BuildOptions{
		Fallback: preFullRes.Set(),
	})
	if err != nil {
		t.Fatal(err)
	}

	optsWithClashImport := bytes.Replace(optsSrc, []byte("package dep.v1;\n"), []byte("package dep.v1;\nimport \"dep/clash.proto\";\n"), 1)
	wsParity, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep/clash.proto":   clashSrc,
			"dep/v1/opts.proto": optsWithClashImport,
			"app/use.proto":     useFullSrc,
		}),
		Files:                  []string{"dep/clash.proto", "dep/v1/opts.proto", "app/use.proto"},
		Descriptors:            strippedPreSet,
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapP := wsParity.Snapshot()

	hovOff := bytes.Index(useFullSrc, []byte("TopExport item")) + 2
	hov, err := snapP.Hover("app/use.proto", hovOff)
	if err != nil || hov == nil || hov.Descriptor == nil {
		t.Fatalf("Hover(TopExport) = (%+v, %v), want non-nil Descriptor", hov, err)
	}
	if strings.Contains(hov.Markdown(), "v1_0") || !strings.Contains(hov.Documentation, "Doc on TopExport.") {
		t.Fatalf("Hover(TopExport) leaked synthetic package or lost docs: md=%s doc=%q", hov.Markdown(), hov.Documentation)
	}

	semToks, err := snapP.SemanticTokens("dep/v1/opts.proto")
	if err != nil {
		t.Fatal(err)
	}
	idSpanStart := bytes.Index(optsWithClashImport, []byte("id = 1"))
	sawDeprecatedID := false
	for _, st := range semToks {
		if st.Span.Start == idSpanStart && st.Modifiers&SemModDeprecated != 0 {
			sawDeprecatedID = true
			break
		}
	}
	if !sawDeprecatedID {
		t.Fatalf("SemanticTokens missed SemModDeprecated on TopExport.id under package collision")
	}

	subCompOff := bytes.Index(useFullSrc, []byte(".mode = M1")) + 1
	subComp, err := snapP.Completions("app/use.proto", subCompOff)
	if err != nil {
		t.Fatal(err)
	}
	sawModeSubfield := false
	for _, it := range subComp {
		if it.Label == "mode" {
			sawModeSubfield = true
		}
	}
	if !sawModeSubfield {
		t.Fatalf("Completions((dep.v1.my_opt).|) missed subfield 'mode': %+v", subComp)
	}

	anyFieldOff := bytes.Index(useFullSrc, []byte("tag: \"ok\"")) + 1
	anyComp, err := snapP.Completions("app/use.proto", anyFieldOff)
	if err != nil {
		t.Fatal(err)
	}
	sawTagAny := false
	for _, it := range anyComp {
		if it.Label == "tag" {
			sawTagAny = true
		}
	}
	if !sawTagAny {
		t.Fatalf("Completions([type.googleapis.com/dep.v1.Opt]: { | }) missed 'tag': %+v", anyComp)
	}

	m1RefOff := bytes.Index(useFullSrc, []byte("M1;")) + 1
	defs, err := snapP.Definition("app/use.proto", m1RefOff)
	if err != nil || len(defs) != 1 || defs[0].File != "dep/v1/opts.proto" {
		t.Fatalf("Definition(M1) = (%+v, %v), want dep/v1/opts.proto", defs, err)
	}

	topDeclOff := bytes.Index(optsWithClashImport, []byte("TopExport {")) + 2
	if _, err := snapP.PrepareRename("dep/v1/opts.proto", topDeclOff); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("PrepareRename(TopExport) against stripped prebuilt consumer = %v, want ErrReadOnly", err)
	}
}

func TestSwallowedTopLevelFeaturesInReadOnlyAndMultiFaultRecovery(t *testing.T) {
	t.Parallel()

	appProbe := []byte("edition = \"2024\";\npackage app.v1;\nexport message Use {\n  dep.v1.TopDefault f1 = 1;\n}\n")
	refOff := strings.Index(string(appProbe), "TopDefault") + 2

	for _, tc := range []struct {
		name           string
		depSrc         string
		wantTopVisible bool
	}{
		{
			name:           "readonly_no_extend_swallowed_export_all_in_edition2026",
			depSrc:         "edition = \"2026\";\npackage dep.v1;\nimport\noption features = { default_symbol_visibility: EXPORT_ALL };\nmessage TopDefault {}\n",
			wantTopVisible: true,
		},
		{
			name:           "readonly_unsemicoloned_export_all_before_broken_import_and_local_all",
			depSrc:         "edition = \"2026\";\npackage dep.v1;\noption features = { default_symbol_visibility: EXPORT_ALL }\nimport\noption features = { default_symbol_visibility: LOCAL_ALL };\nmessage TopDefault {}\n",
			wantTopVisible: true,
		},
		{
			name:           "readonly_unimported_descriptor_proto_paren_features_rejected",
			depSrc:         "edition = \"2026\";\npackage dep.v1;\nimport\noption features.(google.protobuf.FeatureSet.default_symbol_visibility) = EXPORT_ALL;\nmessage TopDefault {}\n",
			wantTopVisible: false,
		},
		{
			name:           "readonly_type_shadowed_google_paren_features_rejected",
			depSrc:         "edition = \"2026\";\npackage dep.v1;\nimport \"google/protobuf/descriptor.proto\";\nexport message google {}\nimport\noption features.(google.protobuf.FeatureSet.default_symbol_visibility) = EXPORT_ALL;\nmessage TopDefault {}\n",
			wantTopVisible: false,
		},
		{
			name:           "readonly_unterminated_import_string_before_export_all",
			depSrc:         "edition = \"2026\";\npackage dep.v1;\nimport \"typing_incomplete\noption features.default_symbol_visibility = EXPORT_ALL;\nmessage TopDefault {}\n",
			wantTopVisible: true,
		},
		{
			name:           "readonly_unterminated_escaped_quote_option_before_export_all",
			depSrc:         "edition = \"2026\";\npackage dep.v1;\noption go_package = \"esc\\\"\noption features.default_symbol_visibility = EXPORT_ALL;\nmessage TopDefault {}\n",
			wantTopVisible: true,
		},
		{
			name:           "readonly_mid_edit_unknown_edition_202_applies_local_all",
			depSrc:         "edition = \"202\";\npackage dep.v1;\noption features.default_symbol_visibility = LOCAL_ALL;\nmessage TopDefault {}\n",
			wantTopVisible: false,
		},
		{
			name:           "readonly_edition_max_without_features_clamps_to_proto2_export_all",
			depSrc:         "edition = \"MAX\";\npackage dep.v1;\nmessage TopDefault {}\n",
			wantTopVisible: true,
		},
		{
			name:           "readonly_edition_max_with_local_all_features_still_clamps_to_proto2_export_all",
			depSrc:         "edition = \"MAX\";\npackage dep.v1;\noption features.default_symbol_visibility = LOCAL_ALL;\nmessage TopDefault {}\n",
			wantTopVisible: true,
		},
		{
			name:           "readonly_edition_99997_without_features_clamps_to_edition2026_local",
			depSrc:         "edition = \"99997_TEST_ONLY\";\npackage dep.v1;\nmessage TopDefault {}\n",
			wantTopVisible: false,
		},
		{
			name:           "readonly_edition_99997_with_export_all_features_exported",
			depSrc:         "edition = \"99997_TEST_ONLY\";\npackage dep.v1;\noption features.default_symbol_visibility = EXPORT_ALL;\nmessage TopDefault {}\n",
			wantTopVisible: true,
		},
	} {
		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dep/v1/vis.proto": []byte(tc.depSrc),
				"app/v1/use.proto": appProbe,
			}),
			Files:                  []string{"app/v1/use.proto"},
			ReadOnlyFiles:          []string{"dep/v1/vis.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("%s: New: %v", tc.name, err)
		}
		got, err := ws.Snapshot().SuggestedImports("app/v1/use.proto", refOff)
		if err != nil {
			t.Fatalf("%s: SuggestedImports: %v", tc.name, err)
		}
		if (len(got) > 0) != tc.wantTopVisible {
			t.Fatalf("%s: SuggestedImports = %v, wantTopVisible=%v", tc.name, got, tc.wantTopVisible)
		}
	}

	// Block-level unterminated string before a nested message / service RPC must not fuse the
	// following block header into the string literal during syntax.Parse CST recovery.
	blkSrc := []byte(`syntax = "proto3";
package app.v1;
message Req {}
message Resp {}
message Outer {
  reserved "typing_incomplete
  message Inner {
    string target_field = 1;
  }
}
service Svc {
  option deprecated = "esc\"
  rpc Call(Req) returns (Resp) {}
}
`)
	wsBlk, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{"app/main.proto": blkSrc}),
		Files:    []string{"app/main.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	snapBlk := wsBlk.Snapshot()
	for _, needle := range []string{"target_field = 1", "Call(Req)"} {
		off := strings.Index(string(blkSrc), needle) + 2
		hov, hErr := snapBlk.Hover("app/main.proto", off)
		if hErr != nil || hov == nil || hov.Descriptor == nil {
			t.Fatalf("Hover(%q) after block-level unterminated string = (%+v, %v), want non-nil Descriptor", needle, hov, hErr)
		}
	}

	// Trailing-dot `package app.` before a block declaration must preserve `package app` in syntax.Parse CST recovery.
	pkgDotSrc := []byte("syntax = \"proto3\";\npackage app.\nmessage Outer {\n  int32 sub_b = 2;\n}\n")
	wsPkgDot, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{"app/dot.proto": pkgDotSrc}),
		Files:    []string{"app/dot.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	hovDot, err := wsPkgDot.Snapshot().Hover("app/dot.proto", strings.Index(string(pkgDotSrc), "sub_b = 2")+2)
	if err != nil || hovDot == nil || hovDot.Descriptor == nil || hovDot.Descriptor.FullName() != "app.Outer.sub_b" {
		t.Fatalf("Hover(sub_b) after trailing-dot package app. = (%+v, %v), want Descriptor app.Outer.sub_b", hovDot, err)
	}

	maxFeatTree := syntax.Parse([]byte("edition = \"MAX\";\noption features.default_symbol_visibility = LOCAL_ALL;\n"), syntax.Options{File: "dep/max.proto"})
	if treeHasTopLevelFeaturesOption(maxFeatTree) {
		t.Fatal("treeHasTopLevelFeaturesOption(edition = \"MAX\") = true, want false so non-Editions sentinel skips redundant feature compilation")
	}

	// Unified snapshot import-closure walker boundaries: cycles, invalid paths, early-stop abort,
	// prebuilt public + option imports, and standalone nil/detached CST closures.
	rtNil, optNil := computeCSTImportClosures("solo.proto", nil, nil)
	if !rtNil["solo.proto"] || len(rtNil) != 1 || len(optNil) != 0 {
		t.Fatalf("computeCSTImportClosures(nil) = (%v, %v), want ({solo.proto:true}, {})", rtNil, optNil)
	}
	wsCycle, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a.proto":     []byte("edition = \"2024\";\nimport public \"b.proto\";\nimport option \"o1.proto\";\n"),
			"b.proto":     []byte("edition = \"2024\";\nimport public \"a.proto\";\nimport \"priv.proto\";\nimport \"../bad.proto\";\n"),
			"priv.proto":  []byte("edition = \"2024\";\n"),
			"o1.proto":    []byte("edition = \"2024\";\nimport public \"o2.proto\";\nimport \"opriv.proto\";\n"),
			"o2.proto":    []byte("edition = \"2024\";\nimport public \"o1.proto\";\n"),
			"opriv.proto": []byte("edition = \"2024\";\n"),
		}),
		Files: []string{"a.proto", "b.proto", "priv.proto", "o1.proto", "o2.proto", "opriv.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	snapCycle := wsCycle.Snapshot()
	aTree, err := snapCycle.Tree("a.proto")
	if err != nil {
		t.Fatal(err)
	}
	rtC, optC := computeCSTImportClosures("a.proto", aTree, snapCycle)
	if !rtC["a.proto"] || !rtC["b.proto"] || rtC["priv.proto"] || rtC["../bad.proto"] {
		t.Fatalf("runtime closure = %v, want {a.proto, b.proto}", rtC)
	}
	if !optC["o1.proto"] || !optC["o2.proto"] || optC["opriv.proto"] {
		t.Fatalf("option closure = %v, want {o1.proto, o2.proto}", optC)
	}
	visitedCount := 0
	snapCycle.walkImportClosure(
		[]string{"a.proto", "b.proto"},
		func(_ importGraphNode, _ string, _ syntax.ImportModifier) bool { return true },
		func(_ importGraphNode) bool {
			visitedCount++
			return false
		},
	)
	if visitedCount != 1 {
		t.Fatalf("walkImportClosure early abort visited %d nodes, want 1", visitedCount)
	}

	preComp, err := compile.Compile([]string{"pre_leaf.proto", "pre_opt.proto", "pre_mid.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"pre_leaf.proto": []byte("edition = \"2024\";\n"),
			"pre_opt.proto":  []byte("edition = \"2024\";\n"),
			"pre_mid.proto":  []byte("edition = \"2024\";\nimport public \"pre_leaf.proto\";\nimport option \"pre_opt.proto\";\n"),
		}),
	})
	if err != nil {
		t.Fatalf("compile prebuilt graph: %v", err)
	}
	wsPre, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"main.proto": []byte("edition = \"2024\";\nimport \"pre_mid.proto\";\n"),
		}),
		Files:       []string{"main.proto"},
		Descriptors: preComp.Set(),
	})
	if err != nil {
		t.Fatalf("New(wsPre): %v", err)
	}
	snapPre := wsPre.Snapshot()
	mainTree, err := snapPre.Tree("main.proto")
	if err != nil {
		t.Fatal(err)
	}
	rtPre, optPre := computeCSTImportClosures("main.proto", mainTree, snapPre)
	if !rtPre["main.proto"] || !rtPre["pre_mid.proto"] || !rtPre["pre_leaf.proto"] || rtPre["pre_opt.proto"] || len(optPre) != 0 {
		t.Fatalf("prebuilt computeCSTImportClosures = (%v, %v), want ({main, pre_mid, pre_leaf}, {})", rtPre, optPre)
	}
	sawPreOptEdge := false
	snapPre.walkImportClosure(
		[]string{"pre_mid.proto"},
		func(_ importGraphNode, depPath string, mod syntax.ImportModifier) bool {
			if depPath == "pre_opt.proto" && mod == syntax.ImportOption {
				sawPreOptEdge = true
			}
			return true
		},
		func(_ importGraphNode) bool { return true },
	)
	if !sawPreOptEdge {
		t.Fatal("prebuilt walkImportClosure did not surface OptionImports edge pre_opt.proto")
	}
}
