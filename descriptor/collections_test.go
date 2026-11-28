package descriptor

import (
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestCollectionsLookupAndSourceLocations(t *testing.T) {
	t.Parallel()

	fdp := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/col.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("proto2"),
		EnumType: []*descriptorpb.EnumDescriptorProto{
			{
				Name:    proto.String("Status"),
				Options: &descriptorpb.EnumOptions{AllowAlias: proto.Bool(true)},
				Value: []*descriptorpb.EnumValueDescriptorProto{
					{Name: proto.String("FIRST"), Number: proto.Int32(0)},
					{Name: proto.String("ALIAS"), Number: proto.Int32(0)},
				},
				ReservedName: []string{"OLD_VAL"},
				ReservedRange: []*descriptorpb.EnumDescriptorProto_EnumReservedRange{
					{Start: proto.Int32(-5), End: proto.Int32(-1)},
				},
			},
		},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name:         proto.String("Box"),
				ReservedName: []string{"legacy"},
				ReservedRange: []*descriptorpb.DescriptorProto_ReservedRange{
					{Start: proto.Int32(10), End: proto.Int32(20)},
				},
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{
					{Start: proto.Int32(100), End: proto.Int32(200)},
				},
				OneofDecl: []*descriptorpb.OneofDescriptorProto{
					{Name: proto.String("choice")},
				},
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:       proto.String("first_item"),
						Number:     proto.Int32(1),
						Label:      descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:       descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
						JsonName:   proto.String("customItem"),
						OneofIndex: proto.Int32(0),
					},
				},
			},
		},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("box_tag"),
				Number:   proto.Int32(105),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				Extendee: proto.String(".acme.Box"),
			},
		},
		SourceCodeInfo: &descriptorpb.SourceCodeInfo{
			Location: []*descriptorpb.SourceCodeInfo_Location{
				{
					Path:            []int32{4, 0},
					Span:            []int32{5, 0, 12, 1},
					LeadingComments: proto.String(" Box docs\n"),
				},
				{
					Path:            []int32{4, 0},
					Span:            []int32{15, 0, 20},
					LeadingComments: proto.String(" Duplicate path next chain\n"),
				},
				{
					Path:            []int32{7, 0},
					Span:            []int32{20, 0, 20, 30},
					LeadingComments: proto.String(" Extension docs\n"),
				},
			},
		},
	}

	f, err := BuildFile(fdp, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatalf("BuildFile error: %v", err)
	}

	en := f.Enums().ByName("Status")
	if en == nil || f.Enums().ByName("Missing") != nil {
		t.Fatalf("Enums().ByName mismatch")
	}
	// First defined enum value wins on ByNumber(0).
	if got := en.Values().ByNumber(0); got == nil || got.Name() != "FIRST" {
		t.Fatalf("EnumValues.ByNumber(0) = %v, want FIRST", got)
	}
	if !en.ReservedNames().Has("OLD_VAL") || en.ReservedNames().Has("OTHER") {
		t.Fatalf("Enum.ReservedNames().Has mismatch")
	}
	// EnumReservedRange is inclusive on both ends: [-5, -1].
	if !en.ReservedRanges().Has(-5) || !en.ReservedRanges().Has(-1) || en.ReservedRanges().Has(0) {
		t.Fatalf("Enum.ReservedRanges().Has inclusive bound mismatch")
	}

	box := f.Messages().ByName("Box")
	// Message ReservedRange and ExtensionRange are half-open [start, end).
	if !box.ReservedRanges().Has(10) || !box.ReservedRanges().Has(19) || box.ReservedRanges().Has(20) {
		t.Fatalf("Message.ReservedRanges().Has half-open bound mismatch")
	}
	if !box.ExtensionRanges().Has(100) || !box.ExtensionRanges().Has(199) || box.ExtensionRanges().Has(200) {
		t.Fatalf("Message.ExtensionRanges().Has half-open bound mismatch")
	}

	if box.Fields().ByJSONName("customItem") == nil || box.Fields().ByTextName("first_item") == nil || box.Fields().ByNumber(1) == nil {
		t.Fatalf("FieldDescriptors lookup methods failed")
	}
	if box.Oneofs().ByName("choice") == nil || box.Oneofs().ByName("choice").Fields().Len() != 1 {
		t.Fatalf("Oneofs lookup failed")
	}

	loc := f.SourceLocations().ByDescriptor(box)
	if loc.StartLine != 5 || loc.EndLine != 12 || loc.Next != 1 {
		t.Fatalf("SourceLocations.ByDescriptor(Box) = %+v, want line 5..12 with Next=1", loc)
	}
	loc2 := f.SourceLocations().Get(loc.Next)
	if loc2.StartLine != 15 || loc2.EndLine != 15 || loc2.EndColumn != 20 {
		t.Fatalf("3-element span expansion = %+v", loc2)
	}
	if emptyLoc := f.SourceLocations().ByPath(protoreflect.SourcePath{99}); emptyLoc.StartLine != 0 || len(emptyLoc.Path) != 0 {
		t.Fatalf("missing SourceLocation should be zero value, got %+v", emptyLoc)
	}
	types, err := NewTypes(f)
	if err != nil {
		t.Fatalf("NewTypes error: %v", err)
	}
	xt, err := types.FindExtensionByName("acme.box_tag")
	if err != nil {
		t.Fatalf("FindExtensionByName error: %v", err)
	}
	if extLoc := f.SourceLocations().ByDescriptor(xt.TypeDescriptor()); extLoc.LeadingComments != " Extension docs\n" {
		t.Fatalf("SourceLocations.ByDescriptor(ExtensionTypeDescriptor) = %+v, want Extension docs", extLoc)
	}
}
