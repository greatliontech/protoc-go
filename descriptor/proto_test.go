package descriptor

import (
	"testing"

	"github.com/greatliontech/protoc-go/edition"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestToFileDescriptorProtoLosslessPreservation(t *testing.T) {
	t.Parallel()

	// Verify DefaultJSONName preserves leading uppercase when not preceded by '_'.
	jsonCases := map[string]string{
		"foo_bar":  "fooBar",
		"_foo_bar": "FooBar",
		"FooBar":   "FooBar",
		"AB":       "AB",
		"_a__b_":   "AB",
		"foo_1bar": "foo1bar",
	}
	for in, want := range jsonCases {
		if got := DefaultJSONName(in); got != want {
			t.Errorf("DefaultJSONName(%q) = %q, want %q", in, got, want)
		}
	}

	// Verify weak_dependency, public_dependency, option_dependency, edition, visibility,
	// proto3_optional, and Proto2 syntax omission!
	weakDep := &descriptorpb.FileDescriptorProto{Name: proto.String("dep/weak.proto")}
	pubDep := &descriptorpb.FileDescriptorProto{Name: proto.String("dep/pub.proto")}
	optDep := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("dep/opt.proto"),
		Syntax:  proto.String("editions"),
		Edition: edition.Edition2024.ToProto().Enum(),
	}

	p2Main := &descriptorpb.FileDescriptorProto{
		Name:             proto.String("app/p2.proto"),
		Package:          proto.String("app"),
		Syntax:           proto.String("proto2"), // explicit in input, must be omitted on linked output!
		Dependency:       []string{"dep/pub.proto", "dep/weak.proto"},
		PublicDependency: []int32{0},
		WeakDependency:   []int32{1},
	}

	ed2026Main := &descriptorpb.FileDescriptorProto{
		Name:             proto.String("app/ed2026.proto"),
		Package:          proto.String("app"),
		Syntax:           proto.String("editions"),
		Edition:          edition.Edition2026.ToProto().Enum(),
		Dependency:       []string{"dep/pub.proto"},
		OptionDependency: []string{"dep/opt.proto"},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name:       proto.String("Exported"),
				Visibility: descriptorpb.SymbolVisibility_VISIBILITY_EXPORT.Enum(),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("req_delim"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".app.Exported"),
						JsonName: proto.String("reqDelim"),
						Options: &descriptorpb.FieldOptions{
							Features: &descriptorpb.FeatureSet{
								FieldPresence:   descriptorpb.FeatureSet_LEGACY_REQUIRED.Enum(),
								MessageEncoding: descriptorpb.FeatureSet_DELIMITED.Enum(),
							},
						},
					},
				},
			},
			{
				Name: proto.String("ImplicitLocal"), // VISIBILITY_UNSET must stay unset on wire!
			},
		},
	}

	set, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{weakDep, pubDep, optDep, p2Main, ed2026Main},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet error: %v", err)
	}

	p2File, _ := set.FileByPath("app/p2.proto")
	p2Out := p2File.ToSourceProto()
	if p2Out.Syntax != nil {
		t.Fatalf("Proto2 ToFileDescriptorProto emitted syntax=%q, want omitted nil", p2Out.GetSyntax())
	}
	if len(p2Out.GetWeakDependency()) != 1 || p2Out.GetWeakDependency()[0] != 1 {
		t.Fatalf("WeakDependency lost in ToFileDescriptorProto: %v", p2Out.GetWeakDependency())
	}
	if len(p2Out.GetPublicDependency()) != 1 || p2Out.GetPublicDependency()[0] != 0 {
		t.Fatalf("PublicDependency lost in ToFileDescriptorProto: %v", p2Out.GetPublicDependency())
	}

	edFile, _ := set.FileByPath("app/ed2026.proto")
	edOut := edFile.ToSourceProto()
	if !proto.Equal(edOut, ed2026Main) {
		t.Fatalf("Edition 2026 ToFileDescriptorProto round-trip mismatch:\ngot:  %v\nwant: %v", edOut, ed2026Main)
	}

	// Verify 6->9 / 15->17 float/double formatting, -0 -> 0 canonicalization,
	// empty SourceCodeInfo{} preservation, and 0-element Location.span preservation!
	if got := FormatDefaultValue(protoreflect.ValueOfFloat32(0.1234567), nil, protoreflect.FloatKind); got != "0.123456702" {
		t.Fatalf("FormatDefaultValue(float32(0.1234567)) = %q, want %q", got, "0.123456702")
	}
	if got := FormatDefaultValue(protoreflect.ValueOfFloat32(0.2), nil, protoreflect.FloatKind); got != "0.2" {
		t.Fatalf("FormatDefaultValue(float32(0.2)) = %q, want %q", got, "0.2")
	}
	if got := FormatDefaultValue(protoreflect.ValueOfFloat64(0.1234567890123456), nil, protoreflect.DoubleKind); got != "0.12345678901234559" {
		t.Fatalf("FormatDefaultValue(float64(0.1234567890123456)) = %q, want %q", got, "0.12345678901234559")
	}

	sciEmpty := &descriptorpb.FileDescriptorProto{
		Name:           proto.String("sci_empty.proto"),
		SourceCodeInfo: &descriptorpb.SourceCodeInfo{},
	}
	sciEmptyFile, err := BuildFile(sciEmpty, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if sciEmptyFile.ToSourceProto().SourceCodeInfo == nil {
		t.Fatalf("empty SourceCodeInfo{} dropped on round-trip")
	}

	sciZeroSpan := &descriptorpb.FileDescriptorProto{
		Name: proto.String("sci_zerospan.proto"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("NumDefaults"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("neg_zero"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(), DefaultValue: proto.String("-0")},
					{Name: proto.String("hex_val"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(), DefaultValue: proto.String("0x10")},
					{Name: proto.String("neg_fzero"), Number: proto.Int32(3), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_DOUBLE.Enum(), DefaultValue: proto.String("-0.0")},
				},
			},
		},
		SourceCodeInfo: &descriptorpb.SourceCodeInfo{
			Location: []*descriptorpb.SourceCodeInfo_Location{
				{Path: []int32{4, 0}, LeadingComments: proto.String(" spanless comment\n")},
			},
		},
	}
	zf, err := BuildFile(sciZeroSpan, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	zOut := zf.ToSourceProto()
	if len(zOut.GetSourceCodeInfo().GetLocation()[0].GetSpan()) != 0 {
		t.Fatalf("0-element Location.span fabricated non-empty span: %v", zOut.GetSourceCodeInfo().GetLocation()[0].GetSpan())
	}
	zFields := zOut.GetMessageType()[0].GetField()
	if zFields[0].GetDefaultValue() != "0" || zFields[1].GetDefaultValue() != "16" || zFields[2].GetDefaultValue() != "-0" {
		t.Fatalf("default canonicalization mismatch: %q, %q, %q", zFields[0].GetDefaultValue(), zFields[1].GetDefaultValue(), zFields[2].GetDefaultValue())
	}
}
