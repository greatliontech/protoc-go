package edition

import (
	"errors"
	"runtime"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

func TestDefaultFeatureSetDefaultsMatrix(t *testing.T) {
	t.Parallel()

	defs := DefaultFeatureSetDefaults()
	if FromProto(defs.GetMinimumEdition()) != Proto2 || FromProto(defs.GetMaximumEdition()) != Edition2026 {
		t.Fatalf("bounds = [%v, %v], want [PROTO2, 2026]", defs.GetMinimumEdition(), defs.GetMaximumEdition())
	}

	var checkpoints []Edition
	for _, d := range defs.GetDefaults() {
		checkpoints = append(checkpoints, FromProto(d.GetEdition()))
	}
	wantCheckpoints := []Edition{Legacy, Proto3, Edition2023, Edition2024, Edition2026, Unstable}
	if !slices.Equal(checkpoints, wantCheckpoints) {
		t.Fatalf("checkpoints = %v, want %v", checkpoints, wantCheckpoints)
	}

	// Verify exact Edition 2024 vs Edition 2026 split between fixed_features and overridable_features.
	for _, entry := range defs.GetDefaults() {
		switch FromProto(entry.GetEdition()) {
		case Edition2024:
			if entry.GetOverridableFeatures().GetEnforceNamingStyle() != descriptorpb.FeatureSet_STYLE2024 {
				t.Fatalf("2024 overridable enforce_naming_style = %v, want STYLE2024", entry.GetOverridableFeatures().GetEnforceNamingStyle())
			}
			if entry.GetOverridableFeatures().GetDefaultSymbolVisibility() != descriptorpb.FeatureSet_VisibilityFeature_EXPORT_TOP_LEVEL {
				t.Fatalf("2024 overridable default_symbol_visibility = %v, want EXPORT_TOP_LEVEL", entry.GetOverridableFeatures().GetDefaultSymbolVisibility())
			}
			if lim, ok := GetEnforceProtoLimits(entry.GetFixedFeatures()); !ok || lim != LegacyNoExplicitLimits {
				t.Fatalf("2024 fixed enforce_proto_limits = (%v, %v), want (LegacyNoExplicitLimits, true)", lim, ok)
			}
			if _, ok := GetEnforceProtoLimits(entry.GetOverridableFeatures()); ok {
				t.Fatalf("2024 overridable enforce_proto_limits must be unset before Edition 2026")
			}
		case Edition2026:
			if entry.GetOverridableFeatures().GetEnforceNamingStyle() != Style2026 {
				t.Fatalf("2026 overridable enforce_naming_style = %v, want STYLE2026", entry.GetOverridableFeatures().GetEnforceNamingStyle())
			}
			if entry.GetOverridableFeatures().GetDefaultSymbolVisibility() != descriptorpb.FeatureSet_VisibilityFeature_STRICT {
				t.Fatalf("2026 overridable default_symbol_visibility = %v, want STRICT", entry.GetOverridableFeatures().GetDefaultSymbolVisibility())
			}
			if lim, ok := GetEnforceProtoLimits(entry.GetOverridableFeatures()); !ok || lim != ProtoLimits2026 {
				t.Fatalf("2026 overridable enforce_proto_limits = (%v, %v), want (ProtoLimits2026, true)", lim, ok)
			}
			if _, ok := GetEnforceProtoLimits(entry.GetFixedFeatures()); ok {
				t.Fatalf("2026 fixed enforce_proto_limits must be unset once introduced")
			}
			// Verify C# nullable_reference_types (introduced in 2026) moved to overridable_features!
			if v, ok := getExtensionVarintField(entry.GetOverridableFeatures(), ExtNumberCSharp, 1); !ok || v != 0 {
				t.Fatalf("2026 overridable (pb.csharp).nullable_reference_types = (%v, %v), want (0, true)", v, ok)
			}
			// Verify Go api_level (introduced in 2023, changed to API_OPAQUE=3 in 2024) stays API_OPAQUE in 2026!
			if v, ok := getExtensionVarintField(entry.GetOverridableFeatures(), ExtNumberGo, 2); !ok || v != 3 {
				t.Fatalf("2026 overridable (pb.go).api_level = (%v, %v), want (3/API_OPAQUE, true)", v, ok)
			}
		}
	}
}

func TestCustomFeatureSetExtensionAndValidationErrors(t *testing.T) {
	t.Parallel()

	buildCustomExt := func(fdp *descriptorpb.FileDescriptorProto) protoreflect.ExtensionDescriptor {
		t.Helper()
		files := new(protoregistry.Files)
		if err := files.RegisterFile(descriptorpb.File_google_protobuf_descriptor_proto); err != nil {
			t.Fatal(err)
		}
		f, err := protodesc.FileOptions{}.New(fdp, files)
		if err != nil {
			t.Fatalf("protodesc.New error: %v", err)
		}
		return f.Extensions().Get(0)
	}

	// Valid custom extension in 9995..9999 with partial edition_defaults starting at EDITION_LEGACY.
	validExt := buildCustomExt(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/custom_features.proto"),
		Package:    proto.String("acme"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("custom"),
				Number:   proto.Int32(9995),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.CustomFeatures"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
		},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("CustomFeatures"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:   proto.String("strict_mode"),
						Number: proto.Int32(1),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets:   []descriptorpb.FieldOptions_OptionTargetType{descriptorpb.FieldOptions_TARGET_TYPE_FILE},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced: Edition2024.ToProto().Enum(),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("false")},
								{Edition: Edition2026.ToProto().Enum(), Value: proto.String("true")},
							},
						},
					},
				},
			},
		},
	})

	defs, err := CompileDefaults(DefaultCompileOptions(), validExt)
	if err != nil {
		t.Fatalf("CompileDefaults(validExt) error: %v", err)
	}
	res2023, err := NewResolver(Edition2023, defs)
	if err != nil {
		t.Fatalf("NewResolver(2023) error: %v", err)
	}
	if v, ok := getExtensionVarintField(res2023.Baseline(), 9995, 1); !ok || v != 0 {
		t.Fatalf("2023 custom strict_mode = (%d, %v), want (0, true)", v, ok)
	}
	res2026, err := NewResolver(Edition2026, defs)
	if err != nil {
		t.Fatalf("NewResolver(2026) error: %v", err)
	}
	if v, ok := getExtensionVarintField(res2026.Baseline(), 9995, 1); !ok || v != 1 {
		t.Fatalf("2026 custom strict_mode = (%d, %v), want (1, true)", v, ok)
	}

	// Missing EDITION_LEGACY default must fail closed.
	noLegacyExt := buildCustomExt(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/bad_features.proto"),
		Package:    proto.String("acme"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("bad"),
				Number:   proto.Int32(9996),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.BadFeatures"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
		},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("BadFeatures"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:   proto.String("flag"),
						Number: proto.Int32(1),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
						Options: &descriptorpb.FieldOptions{
							Targets: []descriptorpb.FieldOptions_OptionTargetType{descriptorpb.FieldOptions_TARGET_TYPE_FILE},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced: Edition2024.ToProto().Enum(),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Edition2024.ToProto().Enum(), Value: proto.String("true")},
							},
						},
					},
				},
			},
		},
	})
	_, noLegacyErr := CompileDefaults(DefaultCompileOptions(), noLegacyExt)
	if !errors.Is(noLegacyErr, ErrInvalidFeatureDefaults) {
		t.Fatalf("missing EDITION_LEGACY default = %v, want ErrInvalidFeatureDefaults", noLegacyErr)
	}
	var noLegacyEdErr *Error
	if !errors.As(noLegacyErr, &noLegacyEdErr) ||
		noLegacyEdErr.Edition != Legacy.ToProto() ||
		noLegacyEdErr.Symbol != "acme.BadFeatures" ||
		noLegacyEdErr.Field != "acme.BadFeatures.flag" {
		t.Fatalf("missing EDITION_LEGACY structured error = %+v", noLegacyEdErr)
	}

	// ValidateFeatureSupport consistency checks.
	badSupports := []*descriptorpb.FieldOptions_FeatureSupport{
		{
			EditionIntroduced: Edition2024.ToProto().Enum(),
			EditionDeprecated: Edition2023.ToProto().Enum(),
		},
		{
			EditionIntroduced: Edition2023.ToProto().Enum(),
			EditionDeprecated: Edition2024.ToProto().Enum(),
		},
		{
			EditionIntroduced: Edition2023.ToProto().Enum(),
			EditionRemoved:    Edition2026.ToProto().Enum(),
		},
	}
	for i, sup := range badSupports {
		err := ValidateFeatureSupport(sup, "acme.feat")
		if !errors.Is(err, ErrInvalidFeatureSupport) {
			t.Errorf("case %d: ValidateFeatureSupport = %v, want ErrInvalidFeatureSupport", i, err)
		}
		var edErr *Error
		if !errors.As(err, &edErr) || edErr.Symbol != "acme.feat" {
			t.Errorf("case %d: ValidateFeatureSupport structured error = %+v, want Symbol=acme.feat", i, edErr)
		}
	}

	// Reject bare "0x" / "-0x" on EnumKind feature edition_defaults.
	for _, badHex := range []string{"0x", "-0x", "0X", "-0X"} {
		badHexExt := buildCustomExt(&descriptorpb.FileDescriptorProto{
			Name:       proto.String("acme/bad_hex_features.proto"),
			Package:    proto.String("acme"),
			Dependency: []string{"google/protobuf/descriptor.proto"},
			Extension: []*descriptorpb.FieldDescriptorProto{
				{
					Name:     proto.String("hex_feat"),
					Number:   proto.Int32(9997),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
					TypeName: proto.String(".acme.HexFeatures"),
					Extendee: proto.String(".google.protobuf.FeatureSet"),
				},
			},
			EnumType: []*descriptorpb.EnumDescriptorProto{
				{
					Name: proto.String("Mode"),
					Value: []*descriptorpb.EnumValueDescriptorProto{
						{Name: proto.String("MODE_UNKNOWN"), Number: proto.Int32(0)},
						{Name: proto.String("MODE_A"), Number: proto.Int32(1)},
					},
				},
			},
			MessageType: []*descriptorpb.DescriptorProto{
				{
					Name: proto.String("HexFeatures"),
					Field: []*descriptorpb.FieldDescriptorProto{
						{
							Name:     proto.String("mode"),
							Number:   proto.Int32(1),
							Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
							Type:     descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(),
							TypeName: proto.String(".acme.Mode"),
							Options: &descriptorpb.FieldOptions{
								Targets: []descriptorpb.FieldOptions_OptionTargetType{descriptorpb.FieldOptions_TARGET_TYPE_FILE},
								FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
									EditionIntroduced: Edition2023.ToProto().Enum(),
								},
								EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
									{Edition: Legacy.ToProto().Enum(), Value: proto.String(badHex)},
								},
							},
						},
					},
				},
			},
		})
		_, hexErr := CompileDefaults(DefaultCompileOptions(), badHexExt)
		if !errors.Is(hexErr, ErrInvalidFeatureDefaults) {
			t.Errorf("CompileDefaults(enum default %q) = %v, want ErrInvalidFeatureDefaults", badHex, hexErr)
		}
		var hexEdErr *Error
		if !errors.As(hexErr, &hexEdErr) || hexEdErr.Field != "acme.HexFeatures.mode" {
			t.Errorf("CompileDefaults(enum default %q) structured error = %+v", badHex, hexEdErr)
		}
	}
}

func TestResolveFieldEditionDefaultAllScalarKindsAndCustomFeatureValue(t *testing.T) {
	t.Parallel()

	descFD, err := protodesc.NewFile(protodesc.ToFileDescriptorProto((*descriptorpb.FileDescriptorProto)(nil).ProtoReflect().Descriptor().ParentFile()), nil)
	if err != nil {
		t.Fatalf("protodesc.NewFile(descriptor.proto): %v", err)
	}
	var reg protoregistry.Files
	if err := reg.RegisterFile(descFD); err != nil {
		t.Fatalf("RegisterFile: %v", err)
	}

	customFDP := &descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/scalar_features.proto"),
		Package:    proto.String("acme"),
		Syntax:     proto.String("editions"),
		Edition:    Edition2024.ToProto().Enum(),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("sf"),
				Number:   proto.Int32(9998),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.ScalarFeatures"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
		},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("ScalarFeatures"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:   proto.String("label"),
						Number: proto.Int32(1),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						Options: &descriptorpb.FieldOptions{
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("legacy")},
								{Edition: Edition2024.ToProto().Enum(), Value: proto.String(`"quoted\nval"`)},
							},
						},
					},
					{
						Name:   proto.String("raw_bytes"),
						Number: proto.Int32(2),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_BYTES.Enum(),
						Options: &descriptorpb.FieldOptions{
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String(`\001\002`)},
							},
						},
					},
					{
						Name:   proto.String("ratio"),
						Number: proto.Int32(3),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_DOUBLE.Enum(),
						Options: &descriptorpb.FieldOptions{
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("-2.5")},
							},
						},
					},
					{
						Name:   proto.String("limit_u64"),
						Number: proto.Int32(4),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_UINT64.Enum(),
						Options: &descriptorpb.FieldOptions{
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("0x10")},
							},
						},
					},
				},
			},
			{
				Name: proto.String("Carrier"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:   proto.String("x"),
						Number: proto.Int32(1),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
					},
				},
			},
		},
	}
	customFD, err := protodesc.NewFile(customFDP, &reg)
	if err != nil {
		t.Fatalf("protodesc.NewFile(custom): %v", err)
	}
	extDesc := customFD.Extensions().ByName("sf")
	sfMsg := customFD.Messages().ByName("ScalarFeatures")

	strVal, ok, err := ResolveFieldEditionDefault(sfMsg.Fields().ByName("label"), Edition2024)
	if err != nil || !ok || strVal.String() != `"quoted\nval"` {
		t.Fatalf("ResolveFieldEditionDefault(string) = (%v, %v, %v)", strVal, ok, err)
	}
	bVal, ok, err := ResolveFieldEditionDefault(sfMsg.Fields().ByName("raw_bytes"), Edition2024)
	if err != nil || !ok || !slices.Equal(bVal.Bytes(), []byte(`\001\002`)) {
		t.Fatalf("ResolveFieldEditionDefault(bytes) = (%v, %v, %v)", bVal, ok, err)
	}
	dVal, ok, err := ResolveFieldEditionDefault(sfMsg.Fields().ByName("ratio"), Edition2024)
	if err != nil || !ok || dVal.Float() != -2.5 {
		t.Fatalf("ResolveFieldEditionDefault(double) = (%v, %v, %v)", dVal, ok, err)
	}
	uVal, ok, err := ResolveFieldEditionDefault(sfMsg.Fields().ByName("limit_u64"), Edition2024)
	if err != nil || !ok || uVal.Uint() != 16 {
		t.Fatalf("ResolveFieldEditionDefault(uint64) = (%v, %v, %v)", uVal, ok, err)
	}

	carrierField := customFD.Messages().ByName("Carrier").Fields().ByName("x")
	resolvedLabel, hasVal, err := ResolveCustomFeatureValue(carrierField, Edition2024, extDesc, sfMsg.Fields().ByName("label"))
	if err != nil || !hasVal || resolvedLabel.String() != `"quoted\nval"` {
		t.Fatalf("ResolveCustomFeatureValue = (%v, %v, %v)", resolvedLabel, hasVal, err)
	}

	// Verify:
	// 1. Non-synthetic `oneof` feature overrides inherit onto member fields (`FeatureParent`).
	// 2. Passing an `extDesc` from an independent descriptor registry does NOT panic when
	//    `Options.Features` holds a distinct `dynamicpb` `ExtensionType` for the same tag.
	// 3. Go-syntax integer/float literals (`1_000`, `0b10`, `0x1p2`) are rejected in `edition_defaults`.
	extTypeA := dynamicpb.NewExtensionType(extDesc)
	oneofFS := &descriptorpb.FeatureSet{}
	subA := dynamicpb.NewMessage(extDesc.Message())
	subA.Set(sfMsg.Fields().ByName("label"), protoreflect.ValueOfString("from-oneof"))
	oneofFS.ProtoReflect().Set(extTypeA.TypeDescriptor(), protoreflect.ValueOfMessage(subA))

	oneofInhFDP := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("test/oneof_inh.proto"),
		Syntax:  proto.String("editions"),
		Edition: Edition2024.ToProto().Enum(),
		Package: proto.String("test"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("Box"),
			OneofDecl: []*descriptorpb.OneofDescriptorProto{{
				Name:    proto.String("choice"),
				Options: &descriptorpb.OneofOptions{Features: oneofFS},
			}},
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:       proto.String("branch"),
				Number:     proto.Int32(1),
				Label:      descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:       descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				OneofIndex: proto.Int32(0),
			}},
		}},
	}
	oneofInhFD, err := protodesc.NewFile(oneofInhFDP, &reg)
	if err != nil {
		t.Fatalf("protodesc.NewFile(oneof_inh): %v", err)
	}
	var regB protoregistry.Files
	_ = regB.RegisterFile(descriptorpb.File_google_protobuf_descriptor_proto)
	customFDB, err := protodesc.NewFile(customFDP, &regB)
	if err != nil {
		t.Fatalf("protodesc.NewFile(customFDB): %v", err)
	}
	extDescB := dynamicpb.NewExtensionType(customFDB.Extensions().ByName("sf")).TypeDescriptor()
	sfLabelB := customFDB.Messages().ByName("ScalarFeatures").Fields().ByName("label")

	branchFld := oneofInhFD.Messages().ByName("Box").Fields().ByName("branch")
	inhVal, inhOK, err := ResolveCustomFeatureValue(branchFld, Edition2024, extDescB, sfLabelB)
	if err != nil || !inhOK || inhVal.String() != "from-oneof" {
		t.Fatalf("ResolveCustomFeatureValue(oneof inheritance + cross-registry ext) = (%v, %v, %v), want from-oneof", inhVal, inhOK, err)
	}

	for _, bad := range []struct {
		typ descriptorpb.FieldDescriptorProto_Type
		val string
	}{
		{descriptorpb.FieldDescriptorProto_TYPE_INT32, "1_000"},
		{descriptorpb.FieldDescriptorProto_TYPE_INT64, "0b1010"},
		{descriptorpb.FieldDescriptorProto_TYPE_UINT32, "0o77"},
		{descriptorpb.FieldDescriptorProto_TYPE_FLOAT, "1_0.5"},
		{descriptorpb.FieldDescriptorProto_TYPE_DOUBLE, "0x1p2"},
	} {
		badFDP := &descriptorpb.FileDescriptorProto{
			Name:    proto.String("test/bad_def.proto"),
			Syntax:  proto.String("proto2"),
			Package: proto.String("test"),
			MessageType: []*descriptorpb.DescriptorProto{{
				Name: proto.String("BadDef"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:   proto.String("f"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:   bad.typ.Enum(),
					Options: &descriptorpb.FieldOptions{
						EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
							{Edition: Legacy.ToProto().Enum(), Value: proto.String(bad.val)},
						},
					},
				}},
			}},
		}
		badFD, bErr := protodesc.NewFile(badFDP, &reg)
		if bErr != nil {
			t.Fatalf("protodesc.NewFile(bad %q): %v", bad.val, bErr)
		}
		_, _, dErr := ResolveFieldEditionDefault(badFD.Messages().Get(0).Fields().Get(0), Edition2024)
		if !errors.Is(dErr, ErrInvalidFeatureDefaults) {
			t.Fatalf("expected ErrInvalidFeatureDefaults for Go-syntax literal %q (%v), got %v", bad.val, bad.typ, dErr)
		}
		var dEdErr *Error
		if !errors.As(dErr, &dEdErr) || dEdErr.Edition != Edition2024.ToProto() || dEdErr.Field != "test.BadDef.f" {
			t.Fatalf("structured error for %q = %+v", bad.val, dEdErr)
		}
	}
}

func BenchmarkResolveEditionDefaultsAndCustomFeatures(b *testing.B) {
	schema := getBuiltInSchema()
	var goExt protoreflect.ExtensionDescriptor
	for _, ext := range schema.langExts {
		if ext.FullName() == "pb.go" {
			goExt = ext
			break
		}
	}
	if goExt == nil || goExt.Message().Fields().Len() == 0 {
		b.Fatal("missing pb.go feature extension")
	}
	goField := goExt.Message().Fields().Get(0)

	sampleFDP := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/sample.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("editions"),
		Edition: Edition2024.ToProto().Enum(),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("Order"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:   proto.String("id"),
				Number: proto.Int32(1),
				Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:   descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
			}},
		}},
	}
	sampleFD, err := protodesc.NewFile(sampleFDP, schema.files)
	if err != nil {
		b.Fatal(err)
	}
	fldDesc := sampleFD.Messages().Get(0).Fields().Get(0)
	res, err := NewDefaultResolver(Edition2024)
	if err != nil {
		b.Fatal(err)
	}
	fileFS := res.Baseline()
	childOverride := &descriptorpb.FeatureSet{
		FieldPresence: descriptorpb.FeatureSet_IMPLICIT.Enum(),
	}

	b.ReportAllocs()
	for b.Loop() {
		v1, ok1, err := ResolveFieldEditionDefault(goField, Edition2024)
		if err != nil || !ok1 {
			b.Fatal(err)
		}
		v2, ok2, err := ResolveCustomFeatureValue(fldDesc, Edition2024, goExt, goField)
		if err != nil || !ok2 {
			b.Fatal(err)
		}
		childFS, err := res.Merge(fileFS, childOverride)
		if err != nil {
			b.Fatal(err)
		}
		runtime.KeepAlive(v1)
		runtime.KeepAlive(v2)
		runtime.KeepAlive(childFS)
	}
}
