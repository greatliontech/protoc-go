package descriptor

import (
	"slices"
	"testing"

	"github.com/greatliontech/protoc-go/edition"
	"google.golang.org/protobuf/encoding/protowire"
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

func TestHydrateAndStripSourceRetentionResilientToMalformedUTF8Extension(t *testing.T) {
	t.Parallel()

	descProto := protodesc.ToFileDescriptorProto(descriptorpb.File_google_protobuf_descriptor_proto)
	schema := &descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/utf8_opts.proto"),
		Package:    proto.String("acme"),
		Syntax:     proto.String("editions"),
		Edition:    descriptorpb.Edition_EDITION_2023.Enum(),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("bad_utf8"),
				Number:   proto.Int32(50001),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				Extendee: proto.String(".google.protobuf.MessageOptions"),
			},
			{
				Name:     proto.String("bad_utf8_secret"),
				Number:   proto.Int32(50002),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				Extendee: proto.String(".google.protobuf.MessageOptions"),
				Options:  &descriptorpb.FieldOptions{Retention: descriptorpb.FieldOptions_RETENTION_SOURCE.Enum()},
			},
			{
				Name:     proto.String("keep_me"),
				Number:   proto.Int32(50003),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
				Extendee: proto.String(".google.protobuf.MessageOptions"),
			},
			{
				Name:     proto.String("secret_after"),
				Number:   proto.Int32(50004),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				Extendee: proto.String(".google.protobuf.MessageOptions"),
				Options:  &descriptorpb.FieldOptions{Retention: descriptorpb.FieldOptions_RETENTION_SOURCE.Enum()},
			},
		},
	}
	set, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{descProto, schema},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet: %v", err)
	}
	keepExt, err := set.Types().FindExtensionByName("acme.keep_me")
	if err != nil {
		t.Fatal(err)
	}
	secretAfterExt, err := set.Types().FindExtensionByName("acme.secret_after")
	if err != nil {
		t.Fatal(err)
	}

	// Build raw unknown bytes on MessageOptions: tag 50001 (invalid UTF-8 runtime),
	// tag 50002 (invalid UTF-8 RETENTION_SOURCE), tag 50003 (valid int32=42),
	// tag 50004 (valid string RETENTION_SOURCE).
	var rawUnknown []byte
	rawUnknown = protowire.AppendTag(rawUnknown, 50001, protowire.BytesType)
	rawUnknown = protowire.AppendBytes(rawUnknown, []byte{0xff, 'r', 't'})
	rawUnknown = protowire.AppendTag(rawUnknown, 50002, protowire.BytesType)
	rawUnknown = protowire.AppendBytes(rawUnknown, []byte{0xff, 's', 'r', 'c'})
	rawUnknown = protowire.AppendTag(rawUnknown, 50003, protowire.VarintType)
	rawUnknown = protowire.AppendVarint(rawUnknown, 42)
	rawUnknown = protowire.AppendTag(rawUnknown, 50004, protowire.BytesType)
	rawUnknown = protowire.AppendString(rawUnknown, "top-secret")

	makeTarget := func() *descriptorpb.FileDescriptorProto {
		mopts := &descriptorpb.MessageOptions{Deprecated: proto.Bool(true)}
		mopts.ProtoReflect().SetUnknown(slices.Clone(rawUnknown))
		return &descriptorpb.FileDescriptorProto{
			Name: proto.String("acme/target.proto"),
			MessageType: []*descriptorpb.DescriptorProto{{
				Name:    proto.String("M"),
				Options: mopts,
			}},
			SourceCodeInfo: &descriptorpb.SourceCodeInfo{
				Location: []*descriptorpb.SourceCodeInfo_Location{
					{Path: []int32{4, 0, 7, 50002}, Span: []int32{1, 0, 5}},
					{Path: []int32{4, 0, 7, 50003}, Span: []int32{2, 0, 5}},
					{Path: []int32{4, 0, 7, 50004}, Span: []int32{3, 0, 5}},
				},
			},
		}
	}

	// 1. HydrateOptions must NOT wipe Deprecated or trailing options, and MUST hydrate valid siblings.
	hydrated := makeTarget()
	HydrateOptions(hydrated, set.Types())
	hOpts := hydrated.GetMessageType()[0].GetOptions()
	if !hOpts.GetDeprecated() {
		t.Fatal("HydrateOptions wiped Deprecated option")
	}
	if got := proto.GetExtension(hOpts, keepExt); got != int32(42) {
		t.Fatalf("HydrateOptions keep_me = %v, want 42", got)
	}
	if got := proto.GetExtension(hOpts, secretAfterExt); got != "top-secret" {
		t.Fatalf("HydrateOptions secret_after = %v, want top-secret", got)
	}

	// 2. StripSourceRetention must strip BOTH 50002 (invalid UTF-8 RETENTION_SOURCE) and 50004 (valid RETENTION_SOURCE)
	// while retaining 50003 and Deprecated, and pruning 50002/50004 SourceCodeInfo paths!
	stripped := StripSourceRetention(makeTarget(), set.Types())
	sOpts := stripped.GetMessageType()[0].GetOptions()
	if !sOpts.GetDeprecated() {
		t.Fatal("StripSourceRetention dropped Deprecated")
	}
	if got := proto.GetExtension(sOpts, keepExt); got != int32(42) {
		t.Fatalf("StripSourceRetention keep_me = %v, want 42", got)
	}
	if proto.HasExtension(sOpts, secretAfterExt) {
		t.Fatal("StripSourceRetention leaked secret_after")
	}
	// Verify tag 50001 (invalid UTF-8 runtime option) is preserved verbatim in both
	// hydrated and stripped unknown bytes, while RETENTION_SOURCE tags 50002 & 50004 are absent after strip.
	extractUnknownTags := func(m protoreflect.Message) map[protowire.Number][]byte {
		t.Helper()
		out := make(map[protowire.Number][]byte)
		unk := m.GetUnknown()
		for len(unk) > 0 {
			num, wtyp, tn := protowire.ConsumeTag(unk)
			if tn < 0 {
				t.Fatalf("corrupt tag in unknown bytes: %x", unk)
			}
			vn := protowire.ConsumeFieldValue(num, wtyp, unk[tn:])
			if vn < 0 {
				t.Fatalf("corrupt value in unknown bytes: %x", unk)
			}
			out[num] = append(out[num], unk[:tn+vn]...)
			unk = unk[tn+vn:]
		}
		return out
	}
	hUnk := extractUnknownTags(hOpts.ProtoReflect())
	if len(hUnk[50001]) == 0 {
		t.Fatal("HydrateOptions dropped invalid-UTF-8 runtime tag 50001 instead of preserving it")
	}
	sUnk := extractUnknownTags(sOpts.ProtoReflect())
	if len(sUnk[50001]) == 0 {
		t.Fatal("StripSourceRetention dropped invalid-UTF-8 runtime tag 50001")
	}
	if _, leaked := sUnk[50002]; leaked {
		t.Fatal("StripSourceRetention leaked RETENTION_SOURCE tag 50002 in unknown bytes")
	}
	if _, leaked := sUnk[50004]; leaked {
		t.Fatal("StripSourceRetention leaked RETENTION_SOURCE tag 50004 in unknown bytes")
	}
	locs := stripped.GetSourceCodeInfo().GetLocation()
	if len(locs) != 1 || !slices.Equal(locs[0].GetPath(), []int32{4, 0, 7, 50003}) {
		t.Fatalf("SourceCodeInfo after resilient stripping = %v, want only [[4 0 7 50003]]", locs)
	}
}

func TestUnmarshalResilientAndStripSourceRetentionComplexContainers(t *testing.T) {
	t.Parallel()

	descProto := protodesc.ToFileDescriptorProto(descriptorpb.File_google_protobuf_descriptor_proto)
	schema := &descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/complex_opts.proto"),
		Package:    proto.String("acme"),
		Syntax:     proto.String("editions"),
		Edition:    descriptorpb.Edition_EDITION_2023.Enum(),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("Entry"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("bad_utf8"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
					{Name: proto.String("secret"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(), Options: &descriptorpb.FieldOptions{Retention: descriptorpb.FieldOptions_RETENTION_SOURCE.Enum()}},
					{Name: proto.String("ok"), Number: proto.Int32(3), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum()},
				},
			},
			{
				Name: proto.String("MapWrap"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("items"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".acme.MapWrap.ItemsEntry")},
				},
				NestedType: []*descriptorpb.DescriptorProto{{
					Name:    proto.String("ItemsEntry"),
					Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
					Field: []*descriptorpb.FieldDescriptorProto{
						{Name: proto.String("key"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
						{Name: proto.String("value"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".acme.Entry")},
					},
				}},
			},
			{
				Name:           proto.String("MSOpt"),
				Options:        &descriptorpb.MessageOptions{MessageSetWireFormat: proto.Bool(true)},
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(4), End: proto.Int32(10000)}},
			},
			{
				Name: proto.String("ImpSub"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:    proto.String("x"),
						Number:  proto.Int32(1),
						Label:   descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:    descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
						Options: &descriptorpb.FieldOptions{Features: &descriptorpb.FeatureSet{FieldPresence: descriptorpb.FeatureSet_IMPLICIT.Enum()}},
					},
				},
			},
			{
				Name: proto.String("SplitParent"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("bad_utf8"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
					{Name: proto.String("sub"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".acme.ImpSub")},
				},
			},
		},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("map_wrap"),
				Number:   proto.Int32(50010),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.MapWrap"),
				Extendee: proto.String(".google.protobuf.MessageOptions"),
			},
			{
				Name:     proto.String("ms_item"),
				Number:   proto.Int32(100),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.Entry"),
				Extendee: proto.String(".acme.MSOpt"),
			},
			{
				Name:     proto.String("delim_entry"),
				Number:   proto.Int32(50011),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_GROUP.Enum(),
				TypeName: proto.String(".acme.Entry"),
				Extendee: proto.String(".google.protobuf.MessageOptions"),
			},
			{
				Name:     proto.String("bad_str_ext"),
				Number:   proto.Int32(50012),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				Extendee: proto.String(".google.protobuf.MessageOptions"),
			},
			{
				Name:     proto.String("entry_ext"),
				Number:   proto.Int32(50013),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.Entry"),
				Extendee: proto.String(".google.protobuf.MessageOptions"),
			},
			{
				Name:     proto.String("ms_opt"),
				Number:   proto.Int32(50014),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.MSOpt"),
				Extendee: proto.String(".google.protobuf.MessageOptions"),
			},
		},
	}
	set, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{descProto, schema},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet: %v", err)
	}
	types := set.Types()

	var entryWire []byte
	entryWire = protowire.AppendTag(entryWire, 1, protowire.BytesType)
	entryWire = protowire.AppendBytes(entryWire, []byte{0xff, 'b', 'a', 'd'})
	entryWire = protowire.AppendTag(entryWire, 2, protowire.BytesType)
	entryWire = protowire.AppendString(entryWire, "map-secret-val")
	entryWire = protowire.AppendTag(entryWire, 3, protowire.VarintType)
	entryWire = protowire.AppendVarint(entryWire, 77)

	// 1. Map with valid key + malformed UTF-8 value + RETENTION_SOURCE sibling, AND a second
	// map entry with an invalid-UTF-8 map KEY + RETENTION_SOURCE value.
	var goodKeyEntry []byte
	goodKeyEntry = protowire.AppendTag(goodKeyEntry, 1, protowire.BytesType)
	goodKeyEntry = protowire.AppendString(goodKeyEntry, "k1")
	goodKeyEntry = protowire.AppendTag(goodKeyEntry, 2, protowire.BytesType)
	goodKeyEntry = protowire.AppendBytes(goodKeyEntry, entryWire)

	var badKeyEntry []byte
	badKeyEntry = protowire.AppendTag(badKeyEntry, 1, protowire.BytesType)
	badKeyEntry = protowire.AppendBytes(badKeyEntry, []byte{0xff, 'k'})
	badKeyEntry = protowire.AppendTag(badKeyEntry, 2, protowire.BytesType)
	badKeyEntry = protowire.AppendBytes(badKeyEntry, entryWire)

	var mapWrapWire []byte
	mapWrapWire = protowire.AppendTag(mapWrapWire, 1, protowire.BytesType)
	mapWrapWire = protowire.AppendBytes(mapWrapWire, goodKeyEntry)
	mapWrapWire = protowire.AppendTag(mapWrapWire, 1, protowire.BytesType)
	mapWrapWire = protowire.AppendBytes(mapWrapWire, badKeyEntry)

	var moptsWire []byte
	moptsWire = protowire.AppendTag(moptsWire, 50010, protowire.BytesType)
	moptsWire = protowire.AppendBytes(moptsWire, mapWrapWire)

	mapOpts := &descriptorpb.MessageOptions{}
	mapOpts.ProtoReflect().SetUnknown(moptsWire)
	mapFDP := &descriptorpb.FileDescriptorProto{
		Name:        proto.String("acme/use_map_resilient.proto"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("M"), Options: mapOpts}},
	}
	HydrateOptions(mapFDP, types)
	mwExt, _ := types.FindExtensionByName("acme.map_wrap")
	mwMsg := mapFDP.GetMessageType()[0].GetOptions().ProtoReflect().Get(mwExt.TypeDescriptor()).Message()
	itemsMap := mwMsg.Get(mwMsg.Descriptor().Fields().ByName("items")).Map()
	k1Val := itemsMap.Get(protoreflect.ValueOfString("k1").MapKey()).Message()
	if got := k1Val.Get(k1Val.Descriptor().Fields().ByName("ok")).Int(); got != 77 {
		t.Fatalf("map entry k1 ok = %d, want 77", got)
	}
	strippedMapFDP := StripSourceRetention(mapFDP, types)
	strippedMapBytes, err := proto.Marshal(strippedMapFDP)
	if err != nil {
		t.Fatalf("Marshal strippedMapFDP: %v", err)
	}
	if slices.Contains(strippedMapBytes, 'm') && stringContains(strippedMapBytes, "map-secret-val") {
		t.Fatal("StripSourceRetention leaked map-secret-val from valid-key or bad-key map entry")
	}

	// 2. MessageSet with known extension carrying invalid UTF-8 + RETENTION_SOURCE + ok=77,
	// plus an unknown MessageSet item (typeID=999). Must hydrate ok=77, keep unknown item
	// marshalable, and strip RETENTION_SOURCE.
	msMT, err := types.FindMessageByName("acme.MSOpt")
	if err != nil {
		t.Fatal(err)
	}
	msItemExt, err := types.FindExtensionByName("acme.ms_item")
	if err != nil {
		t.Fatal(err)
	}
	msWire := appendMessageSetItem(nil, 100, entryWire)
	msWire = appendMessageSetItem(msWire, 999, []byte{0x08, 0x05})
	msMsg := msMT.New()
	UnmarshalResilient(msWire, msMsg.Interface(), types)
	gotItem := msMsg.Get(msItemExt.TypeDescriptor()).Message()
	if got := gotItem.Get(gotItem.Descriptor().Fields().ByName("ok")).Int(); got != 77 {
		t.Fatalf("MessageSet item ok = %d, want 77", got)
	}
	if _, err := proto.Marshal(msMsg.Interface()); err != nil {
		t.Fatalf("Marshal MessageSet after UnmarshalResilient failed (corrupt unknown Item group): %v", err)
	}

	// 3. DELIMITED (GroupKind) extension containing invalid UTF-8 + ok=77 must hydrate ok=77.
	delimExt, _ := types.FindExtensionByName("acme.delim_entry")
	var delimWire []byte
	delimWire = protowire.AppendTag(delimWire, 50011, protowire.StartGroupType)
	delimWire = append(delimWire, entryWire...)
	delimWire = protowire.AppendTag(delimWire, 50011, protowire.EndGroupType)
	delimOpts := &descriptorpb.MessageOptions{}
	UnmarshalResilient(delimWire, delimOpts, types)
	gotDelim := delimOpts.ProtoReflect().Get(delimExt.TypeDescriptor()).Message()
	if got := gotDelim.Get(gotDelim.Descriptor().Fields().ByName("ok")).Int(); got != 77 {
		t.Fatalf("DELIMITED group ok = %d, want 77", got)
	}

	// 4. Already-hydrated invalid-UTF-8 extension + unknown message extension AND unknown
	// MessageSet extension containing RETENTION_SOURCE subfields: StripSourceRetention must
	// strip both nested secrets even when outer Marshal fails.
	badStrExt, _ := types.FindExtensionByName("acme.bad_str_ext")
	preOpts := &descriptorpb.MessageOptions{}
	preOpts.ProtoReflect().Set(badStrExt.TypeDescriptor(), protoreflect.ValueOfString("\xffbad"))
	var unkEntryExt []byte
	unkEntryExt = protowire.AppendTag(unkEntryExt, 50013, protowire.BytesType)
	unkEntryExt = protowire.AppendBytes(unkEntryExt, entryWire)
	unkEntryExt = protowire.AppendTag(unkEntryExt, 50014, protowire.BytesType)
	unkEntryExt = protowire.AppendBytes(unkEntryExt, appendMessageSetItem(nil, 100, entryWire))
	preOpts.ProtoReflect().SetUnknown(unkEntryExt)
	preFDP := &descriptorpb.FileDescriptorProto{
		Name:        proto.String("acme/pre_bad_str.proto"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("M"), Options: preOpts}},
	}
	strippedPre := StripSourceRetention(preFDP, types)
	if stringContains(strippedPre.GetMessageType()[0].GetOptions().ProtoReflect().GetUnknown(), "map-secret-val") {
		t.Fatal("StripSourceRetention leaked RETENTION_SOURCE subfield from unknown message or MessageSet extension")
	}

	// 5. Split submessage chunks overwriting implicit-presence int32 from 5 back to 0 alongside malformed sibling.
	splitMT, err := types.FindMessageByName("acme.SplitParent")
	if err != nil {
		t.Fatal(err)
	}
	var sub1, sub2, splitWire []byte
	sub1 = protowire.AppendTag(sub1, 1, protowire.VarintType)
	sub1 = protowire.AppendVarint(sub1, 5)
	sub2 = protowire.AppendTag(sub2, 1, protowire.VarintType)
	sub2 = protowire.AppendVarint(sub2, 0)
	splitWire = protowire.AppendTag(splitWire, 1, protowire.BytesType)
	splitWire = protowire.AppendBytes(splitWire, []byte{0xff})
	splitWire = protowire.AppendTag(splitWire, 2, protowire.BytesType)
	splitWire = protowire.AppendBytes(splitWire, sub1)
	splitWire = protowire.AppendTag(splitWire, 2, protowire.BytesType)
	splitWire = protowire.AppendBytes(splitWire, sub2)
	splitMsg := splitMT.New()
	UnmarshalResilient(splitWire, splitMsg.Interface(), types)
	gotSub := splitMsg.Get(splitMT.Descriptor().Fields().ByName("sub")).Message()
	if got := gotSub.Get(gotSub.Descriptor().Fields().ByName("x")).Int(); got != 0 {
		t.Fatalf("split implicit-presence zero overwrite gave x = %d, want 0", got)
	}
}

func stringContains(b []byte, sub string) bool {
	return len(sub) == 0 || len(b) >= len(sub) && indexBytes(b, []byte(sub)) >= 0
}

func indexBytes(haystack, needle []byte) int {
	for i := 0; i <= len(haystack)-len(needle); i++ {
		if slices.Equal(haystack[i:i+len(needle)], needle) {
			return i
		}
	}
	return -1
}
