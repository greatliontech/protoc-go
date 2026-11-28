package edition

import (
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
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
	if _, err := CompileDefaults(DefaultCompileOptions(), noLegacyExt); err == nil || !strings.Contains(err.Error(), "EDITION_LEGACY") {
		t.Fatalf("missing EDITION_LEGACY default = %v, want EDITION_LEGACY error", err)
	}

	// ValidateFeatureSupport consistency checks.
	badSupports := []struct {
		support *descriptorpb.FieldOptions_FeatureSupport
		substr  string
	}{
		{
			support: &descriptorpb.FieldOptions_FeatureSupport{
				EditionIntroduced: Edition2024.ToProto().Enum(),
				EditionDeprecated: Edition2023.ToProto().Enum(),
			},
			substr: "deprecated before it was introduced",
		},
		{
			support: &descriptorpb.FieldOptions_FeatureSupport{
				EditionIntroduced: Edition2023.ToProto().Enum(),
				EditionDeprecated: Edition2024.ToProto().Enum(),
			},
			substr: "does not specify a deprecation warning",
		},
		{
			support: &descriptorpb.FieldOptions_FeatureSupport{
				EditionIntroduced: Edition2023.ToProto().Enum(),
				EditionRemoved:    Edition2026.ToProto().Enum(),
			},
			substr: "does not specify a removal error",
		},
	}
	for _, tc := range badSupports {
		err := ValidateFeatureSupport(tc.support, "acme.feat")
		if err == nil || !strings.Contains(err.Error(), tc.substr) {
			t.Errorf("ValidateFeatureSupport = %v, want substring %q", err, tc.substr)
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
		if _, err := CompileDefaults(DefaultCompileOptions(), badHexExt); err == nil {
			t.Errorf("CompileDefaults(enum default %q) succeeded, want error", badHex)
		}
	}
}
