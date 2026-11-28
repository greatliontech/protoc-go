package descriptor

import (
	"slices"
	"testing"

	"github.com/greatliontech/protoc-go/edition"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestStripSourceRetentionRulesAndPathPruning(t *testing.T) {
	t.Parallel()

	// Build descriptor.proto + a custom option schema defining:
	// - top-level RETENTION_SOURCE option (50001) on MessageOptions -> empties MessageOptions -> MessageOptions itself pruned!
	// - custom submessage option (50002) whose inner field is RETENTION_SOURCE -> submessage becomes empty {} -> NOT pruned!
	// - FeatureSet with enforce_proto_limits (9) & enforce_naming_style (7) -> FeatureSet becomes empty {} -> NOT pruned!
	descProto := protodesc.ToFileDescriptorProto(descriptorpb.File_google_protobuf_descriptor_proto)
	optSchema := &descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/opts.proto"),
		Package:    proto.String("acme"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("NestedOpt"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:    proto.String("secret"),
						Number:  proto.Int32(1),
						Label:   descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:    descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						Options: &descriptorpb.FieldOptions{Retention: descriptorpb.FieldOptions_RETENTION_SOURCE.Enum()},
					},
				},
			},
		},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("src_note"),
				Number:   proto.Int32(50001),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				Extendee: proto.String(".google.protobuf.MessageOptions"),
				Options:  &descriptorpb.FieldOptions{Retention: descriptorpb.FieldOptions_RETENTION_SOURCE.Enum()},
			},
			{
				Name:     proto.String("nested_opt"),
				Number:   proto.Int32(50002),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.NestedOpt"),
				Extendee: proto.String(".google.protobuf.FieldOptions"),
				Options:  &descriptorpb.FieldOptions{Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum()},
			},
		},
	}

	schemaSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{descProto, optSchema},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(schema) error: %v", err)
	}

	srcNoteExt, err := schemaSet.Types().FindExtensionByName("acme.src_note")
	if err != nil {
		t.Fatal(err)
	}
	nestedOptExt, err := schemaSet.Types().FindExtensionByName("acme.nested_opt")
	if err != nil {
		t.Fatal(err)
	}

	msgOpts := &descriptorpb.MessageOptions{}
	msgOpts.ProtoReflect().Set(srcNoteExt.TypeDescriptor(), srcNoteExt.ValueOf("internal-only"))

	fldOpts := &descriptorpb.FieldOptions{}
	nestedVal := nestedOptExt.New().Message()
	nestedVal.Set(nestedVal.Descriptor().Fields().ByName("secret"), protoreflect.ValueOfString("hidden"))
	fldOpts.ProtoReflect().Set(nestedOptExt.TypeDescriptor(), nestedOptExt.ValueOf(nestedVal))

	fileFeat := &descriptorpb.FeatureSet{
		EnforceNamingStyle:      edition.Style2026.Enum(),
		DefaultSymbolVisibility: descriptorpb.FeatureSet_VisibilityFeature_STRICT.Enum(),
	}
	edition.SetEnforceProtoLimits(fileFeat, edition.LegacyNoExplicitLimits)

	targetFDP := &descriptorpb.FileDescriptorProto{
		Name:             proto.String("acme/target.proto"),
		Package:          proto.String("acme"),
		Syntax:           proto.String("editions"),
		Edition:          edition.Edition2026.ToProto().Enum(),
		OptionDependency: []string{"acme/opts.proto"},
		Options: &descriptorpb.FileOptions{
			Features: fileFeat,
		},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name:    proto.String("OnlySourceOpts"),
				Options: msgOpts,
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:    proto.String("x"),
						Number:  proto.Int32(1),
						Label:   descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:    descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
						Options: fldOpts,
					},
				},
			},
		},
		SourceCodeInfo: &descriptorpb.SourceCodeInfo{
			Location: []*descriptorpb.SourceCodeInfo_Location{
				{Path: []int32{4, 0}, Span: []int32{1, 0, 5, 1}},
				{Path: []int32{8, 50, 7}, Span: []int32{2, 0, 20}},                // FileOptions.features.enforce_naming_style -> stripped!
				{Path: []int32{8, 50, 9}, Span: []int32{3, 0, 20}},                // FileOptions.features.enforce_proto_limits -> stripped!
				{Path: []int32{4, 0, 7, 50001}, Span: []int32{4, 0, 20}},          // MessageOptions.(src_note) -> stripped!
				{Path: []int32{4, 0, 2, 0, 8, 50002}, Span: []int32{5, 0, 20}},    // FieldOptions.(nested_opt) -> KEPT!
				{Path: []int32{4, 0, 2, 0, 8, 50002, 1}, Span: []int32{5, 5, 15}}, // FieldOptions.(nested_opt).secret -> stripped!
			},
		},
	}

	stripped := StripSourceRetention(targetFDP, schemaSet.Types())

	// 1. MessageOptions became 0 bytes -> cleared completely on OnlySourceOpts!
	if stripped.GetMessageType()[0].Options != nil {
		t.Fatalf("expected emptied MessageOptions to be pruned, got %v", stripped.GetMessageType()[0].Options)
	}

	// 2. FileOptions.features became empty {} -> FeatureSet is NOT an *Options message, so FileOptions.features {} stays present!
	if stripped.GetOptions() == nil || stripped.GetOptions().Features == nil {
		t.Fatalf("expected empty FileOptions.features {} to remain present, got %v", stripped.GetOptions())
	}
	if _, hasLimits := edition.GetEnforceProtoLimits(stripped.GetOptions().GetFeatures()); hasLimits {
		t.Fatalf("enforce_proto_limits (tag 9) was not stripped from FeatureSet")
	}
	if stripped.GetOptions().GetFeatures().EnforceNamingStyle != nil || stripped.GetOptions().GetFeatures().DefaultSymbolVisibility != nil {
		t.Fatalf("RETENTION_SOURCE core features were not stripped: %v", stripped.GetOptions().GetFeatures())
	}

	// 3. FieldOptions.(nested_opt) became empty {} -> custom submessage stays present (0-byte message), keeping FieldOptions non-empty!
	gotFieldOpts := stripped.GetMessageType()[0].GetField()[0].GetOptions()
	if gotFieldOpts == nil || !gotFieldOpts.ProtoReflect().Has(nestedOptExt.TypeDescriptor()) {
		t.Fatalf("expected emptied custom submessage (nested_opt) {} to remain present")
	}
	subAfter := gotFieldOpts.ProtoReflect().Get(nestedOptExt.TypeDescriptor()).Message()
	if subAfter.Has(subAfter.Descriptor().Fields().ByName("secret")) {
		t.Fatalf("secret field inside NestedOpt was not stripped")
	}

	// 4. SourceCodeInfo kept only [4, 0] and [4, 0, 2, 0, 8, 50002]!
	locs := stripped.GetSourceCodeInfo().GetLocation()
	if len(locs) != 2 || !slices.Equal(locs[0].GetPath(), []int32{4, 0}) || !slices.Equal(locs[1].GetPath(), []int32{4, 0, 2, 0, 8, 50002}) {
		t.Fatalf("unexpected surviving SourceCodeInfo paths: %v", locs)
	}

	// 5. Map custom option with message values: stripping RETENTION_SOURCE field 1 inside
	// MapEntry 0 ([..., map_tag, 0, 2, 1]) must NOT delete MapEntry 1's locations ([..., map_tag, 1, 2, 2])!
	mapOptSchema := &descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/map_opts.proto"),
		Package:    proto.String("acme"),
		Syntax:     proto.String("proto3"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("EntryVal"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("secret"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(), Options: &descriptorpb.FieldOptions{Retention: descriptorpb.FieldOptions_RETENTION_SOURCE.Enum()}},
					{Name: proto.String("pub"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
				},
			},
			{
				Name: proto.String("MapHolder"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("entries"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".acme.MapHolder.EntriesEntry")},
				},
				NestedType: []*descriptorpb.DescriptorProto{
					{
						Name:    proto.String("EntriesEntry"),
						Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
						Field: []*descriptorpb.FieldDescriptorProto{
							{Name: proto.String("key"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
							{Name: proto.String("value"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".acme.EntryVal")},
						},
					},
				},
			},
		},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("map_holder"),
				Number:   proto.Int32(50010),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.MapHolder"),
				Extendee: proto.String(".google.protobuf.FileOptions"),
			},
		},
	}
	mapSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{descProto, mapOptSchema},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatal(err)
	}
	mhExt, err := mapSet.Types().FindExtensionByName("acme.map_holder")
	if err != nil {
		t.Fatal(err)
	}
	mhMsg := mhExt.New().Message()
	entriesFD := mhMsg.Descriptor().Fields().ByName("entries")
	mp := mhMsg.Mutable(entriesFD).Map()
	ev0 := mp.Mutable(protoreflect.ValueOfString("a").MapKey()).Message()
	ev0.Set(ev0.Descriptor().Fields().ByName("secret"), protoreflect.ValueOfString("s0"))
	ev1 := mp.Mutable(protoreflect.ValueOfString("b").MapKey()).Message()
	ev1.Set(ev1.Descriptor().Fields().ByName("pub"), protoreflect.ValueOfString("p1"))

	fOpts := &descriptorpb.FileOptions{}
	fOpts.ProtoReflect().Set(mhExt.TypeDescriptor(), mhExt.ValueOf(mhMsg))
	mapTarget := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/use_map.proto"),
		Options: fOpts,
		SourceCodeInfo: &descriptorpb.SourceCodeInfo{
			Location: []*descriptorpb.SourceCodeInfo_Location{
				{Path: []int32{8, 50010, 1, 0, 2, 1}, Span: []int32{1, 0, 5}}, // entry "a" value.secret -> stripped!
				{Path: []int32{8, 50010, 1, 1, 2, 2}, Span: []int32{2, 0, 5}}, // entry "b" value.pub -> MUST SURVIVE!
			},
		},
	}
	strippedMap := StripSourceRetention(mapTarget, mapSet.Types())
	mapLocs := strippedMap.GetSourceCodeInfo().GetLocation()
	if len(mapLocs) != 1 || !slices.Equal(mapLocs[0].GetPath(), []int32{8, 50010, 1, 1, 2, 2}) {
		t.Fatalf("map SourceCodeInfo paths after stripping = %v, want [[8 50010 1 1 2 2]]", mapLocs)
	}

	// Verify HydrateOptions resolves raw unknown extension bytes across *Options in place
	// and tolerates sparse nil slice elements without panicking.
	HydrateOptions(nil, schemaSet.Types())
	HydrateOptions(&descriptorpb.FileDescriptorProto{
		EnumType:    []*descriptorpb.EnumDescriptorProto{nil, {Value: []*descriptorpb.EnumValueDescriptorProto{nil}}},
		Extension:   []*descriptorpb.FieldDescriptorProto{nil},
		MessageType: []*descriptorpb.DescriptorProto{nil, {Field: []*descriptorpb.FieldDescriptorProto{nil}, Extension: []*descriptorpb.FieldDescriptorProto{nil}, OneofDecl: []*descriptorpb.OneofDescriptorProto{nil}, ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{nil}, EnumType: []*descriptorpb.EnumDescriptorProto{nil}, NestedType: []*descriptorpb.DescriptorProto{nil}}},
		Service:     []*descriptorpb.ServiceDescriptorProto{nil, {Method: []*descriptorpb.MethodDescriptorProto{nil}}},
	}, schemaSet.Types())
	wireTarget, err := proto.Marshal(targetFDP)
	if err != nil {
		t.Fatal(err)
	}
	unhydrated := &descriptorpb.FileDescriptorProto{}
	emptyTypes := &Types{}
	if err := (proto.UnmarshalOptions{Resolver: emptyTypes}).Unmarshal(wireTarget, unhydrated); err != nil {
		t.Fatal(err)
	}
	if len(unhydrated.GetMessageType()[0].GetOptions().ProtoReflect().GetUnknown()) == 0 {
		t.Fatalf("expected unhydrated MessageOptions to carry unknown extension bytes")
	}
	HydrateOptions(unhydrated, schemaSet.Types())
	if got := proto.GetExtension(unhydrated.GetMessageType()[0].GetOptions(), srcNoteExt); got != "internal-only" {
		t.Fatalf("HydrateOptions MessageOptions.(acme.src_note) = %v, want \"internal-only\"", got)
	}
	if len(unhydrated.GetMessageType()[0].GetField()[0].GetOptions().ProtoReflect().GetUnknown()) != 0 {
		t.Fatalf("expected FieldOptions unknown extension bytes to be hydrated")
	}
}
