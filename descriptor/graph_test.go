package descriptor

import (
	"testing"

	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/span"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

func TestCanonicalPointerIdentityAndDuckTypedMethods(t *testing.T) {
	t.Parallel()

	optFDP := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/opt.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("editions"),
		Edition: edition.Edition2026.ToProto().Enum(),
	}
	mainFDP := &descriptorpb.FileDescriptorProto{
		Name:             proto.String("acme/main.proto"),
		Package:          proto.String("acme"),
		Syntax:           proto.String("editions"),
		Edition:          edition.Edition2026.ToProto().Enum(),
		OptionDependency: []string{"acme/opt.proto"},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name:       proto.String("Item"),
				Visibility: descriptorpb.SymbolVisibility_VISIBILITY_EXPORT.Enum(),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:   proto.String("title"),
						Number: proto.Int32(1),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						Options: &descriptorpb.FieldOptions{
							Lazy: proto.Bool(true),
						},
					},
					{
						Name:     proto.String("child"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".acme.Item"),
						Options: &descriptorpb.FieldOptions{
							Features: &descriptorpb.FeatureSet{
								FieldPresence:   descriptorpb.FeatureSet_LEGACY_REQUIRED.Enum(),
								MessageEncoding: descriptorpb.FeatureSet_DELIMITED.Enum(),
							},
						},
					},
				},
			},
		},
		EnumType: []*descriptorpb.EnumDescriptorProto{
			{
				Name:       proto.String("Kind"),
				Visibility: descriptorpb.SymbolVisibility_VISIBILITY_LOCAL.Enum(),
				Value: []*descriptorpb.EnumValueDescriptorProto{
					{Name: proto.String("KIND_UNSPECIFIED"), Number: proto.Int32(0)},
				},
			},
		},
	}

	ann := &SourceAnnotations{
		FileMeta:          SourceMeta{Span: span.Span{Start: 0, End: 120}},
		ReferencedSymbols: []protoreflect.FullName{"acme.Item"},
	}
	ann.RecordMeta([]int32{4, 0}, SourceMeta{Span: span.Span{Start: 20, End: 80}, NameSpan: span.Span{Start: 28, End: 32}})

	set, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{optFDP},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(opt) error: %v", err)
	}
	mainFile, err := BuildFile(mainFDP, set.ProtoRegistry(), DefaultBuildOptions(), ann)
	if err != nil {
		t.Fatalf("BuildFile(main) error: %v", err)
	}

	// Verify canonical pointer equality across repeated accessor calls (required by dynamicpb == checks).
	m1 := mainFile.Messages().Get(0)
	m2 := mainFile.Messages().ByName("Item")
	if m1 != m2 {
		t.Fatalf("MessageDescriptor pointer identity mismatch: %p != %p", m1, m2)
	}
	f1 := m1.Fields().Get(0)
	f2 := m1.Fields().ByName("title")
	if f1 != f2 {
		t.Fatalf("FieldDescriptor pointer identity mismatch: %p != %p", f1, f2)
	}

	// Verify dynamicpb.NewMessage works seamlessly with our canonical pointers.
	dm := dynamicpb.NewMessage(m1)
	dm.Set(f1, protoreflect.ValueOfString("hello"))
	if dm.Get(f2).String() != "hello" {
		t.Fatalf("dynamicpb Get(f2) = %q, want hello", dm.Get(f2).String())
	}

	// Verify duck-typed interoperability methods used by google.golang.org/protobuf!
	if got := mainFile.Edition(); got != int32(edition.Edition2026) {
		t.Fatalf("Edition() = %d, want %d", got, edition.Edition2026)
	}
	if got := mainFile.OptionImports().Len(); got != 1 || mainFile.OptionImports().Get(0).Path() != "acme/opt.proto" {
		t.Fatalf("OptionImports() = %v", mainFile.OptionImports())
	}
	msgConcrete := m1.(*Message)
	if msgConcrete.Visibility() != int32(descriptorpb.SymbolVisibility_VISIBILITY_EXPORT) {
		t.Fatalf("Message.Visibility() = %d, want EXPORT", msgConcrete.Visibility())
	}
	enumConcrete := mainFile.Enums().Get(0).(*Enum)
	if enumConcrete.Visibility() != int32(descriptorpb.SymbolVisibility_VISIBILITY_LOCAL) {
		t.Fatalf("Enum.Visibility() = %d, want LOCAL", enumConcrete.Visibility())
	}
	fieldConcrete := f1.(*Field)
	if !fieldConcrete.IsLazy() || !fieldConcrete.EnforceUTF8() {
		t.Fatalf("title field IsLazy=%v EnforceUTF8=%v, want (true, true)", fieldConcrete.IsLazy(), fieldConcrete.EnforceUTF8())
	}

	// Edition 2026 LEGACY_REQUIRED + DELIMITED in-memory promotion and ToFileDescriptorProto restoration!
	childField := m1.Fields().ByName("child")
	if childField.Cardinality() != protoreflect.Required || childField.Kind() != protoreflect.GroupKind {
		t.Fatalf("Edition child field Cardinality=%v Kind=%v, want (Required, GroupKind)", childField.Cardinality(), childField.Kind())
	}
	if !m1.RequiredNumbers().Has(2) {
		t.Fatalf("RequiredNumbers missing LEGACY_REQUIRED field 2")
	}

	// Verify protodesc.ToFileDescriptorProto (from google.golang.org/protobuf) works without panicking!
	stdRoundTrip := protodesc.ToFileDescriptorProto(mainFile)
	if stdRoundTrip.GetEdition() != descriptorpb.Edition_EDITION_2026 ||
		len(stdRoundTrip.GetOptionDependency()) != 1 ||
		stdRoundTrip.GetMessageType()[0].GetVisibility() != descriptorpb.SymbolVisibility_VISIBILITY_EXPORT ||
		stdRoundTrip.GetMessageType()[0].GetField()[1].GetLabel() != descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL ||
		stdRoundTrip.GetMessageType()[0].GetField()[1].GetType() != descriptorpb.FieldDescriptorProto_TYPE_MESSAGE {
		t.Fatalf("protodesc.ToFileDescriptorProto interoperability mismatch: %v", stdRoundTrip)
	}

	// Verify O(1) CST SourceMeta and ReferencedSymbols accessors.
	if mainFile.Meta().Span != (span.Span{Start: 0, End: 120}) || msgConcrete.Meta().NameSpan != (span.Span{Start: 28, End: 32}) {
		t.Fatalf("SourceMeta mismatch: file=%v msg=%v", mainFile.Meta(), msgConcrete.Meta())
	}
	if refs := mainFile.ReferencedSymbols(); len(refs) != 1 || refs[0] != "acme.Item" {
		t.Fatalf("ReferencedSymbols = %v, want [acme.Item]", refs)
	}
}

func TestResolvedFeaturesDefensiveCloneAndBoundsSafety(t *testing.T) {
	t.Parallel()

	fdp := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/features.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("editions"),
		Edition: edition.Edition2024.ToProto().Enum(),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("Envelope"),
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{
					{Start: proto.Int32(100), End: proto.Int32(200)},
				},
				OneofDecl: []*descriptorpb.OneofDescriptorProto{
					{Name: proto.String("choice")},
				},
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:       proto.String("id"),
						Number:     proto.Int32(1),
						Label:      descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:       descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						OneofIndex: proto.Int32(0),
					},
				},
			},
		},
		EnumType: []*descriptorpb.EnumDescriptorProto{
			{
				Name: proto.String("State"),
				Value: []*descriptorpb.EnumValueDescriptorProto{
					{Name: proto.String("STATE_UNSPECIFIED"), Number: proto.Int32(0)},
				},
			},
		},
		Service: []*descriptorpb.ServiceDescriptorProto{
			{
				Name: proto.String("Api"),
				Method: []*descriptorpb.MethodDescriptorProto{
					{
						Name:       proto.String("Call"),
						InputType:  proto.String(".acme.Envelope"),
						OutputType: proto.String(".acme.Envelope"),
					},
				},
			},
		},
	}

	set, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{fdp},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet error: %v", err)
	}
	f, _ := set.FileByPath("acme/features.proto")
	msg := f.Messages().Get(0).(*Message)
	fld := msg.Fields().Get(0).(*Field)
	oo := msg.Oneofs().Get(0).(*Oneof)
	en := f.Enums().Get(0).(*Enum)
	ev := en.Values().Get(0).(*EnumValue)
	svc := f.Services().Get(0).(*Service)
	meth := svc.Methods().Get(0).(*Method)

	// Mutating any returned *descriptorpb.FeatureSet must never mutate descriptor state.
	accessors := []func() *descriptorpb.FeatureSet{
		f.ResolvedFeatures,
		msg.ResolvedFeatures,
		func() *descriptorpb.FeatureSet { return msg.ExtensionRangeResolvedFeatures(0) },
		fld.ResolvedFeatures,
		oo.ResolvedFeatures,
		en.ResolvedFeatures,
		ev.ResolvedFeatures,
		svc.ResolvedFeatures,
		meth.ResolvedFeatures,
	}
	for idx, get := range accessors {
		first := get()
		if first == nil {
			t.Fatalf("accessor[%d] returned nil FeatureSet", idx)
		}
		origPresence := first.GetFieldPresence()
		first.FieldPresence = descriptorpb.FeatureSet_LEGACY_REQUIRED.Enum()
		second := get()
		if second.GetFieldPresence() != origPresence {
			t.Fatalf("accessor[%d] leaked mutable FeatureSet pointer: got %v, want %v", idx, second.GetFieldPresence(), origPresence)
		}
	}

	// Out-of-bounds and nil-receiver checks must return nil / zero values without panicking.
	if got := msg.ExtensionRangeResolvedFeatures(-1); got != nil {
		t.Fatalf("ExtensionRangeResolvedFeatures(-1) = %v, want nil", got)
	}
	if got := msg.ExtensionRangeResolvedFeatures(1); got != nil {
		t.Fatalf("ExtensionRangeResolvedFeatures(1) = %v, want nil", got)
	}
	var nilMsg *Message
	if nilMsg.ResolvedFeatures() != nil || nilMsg.ExtensionRangeResolvedFeatures(0) != nil || (nilMsg.ExtensionRangeMeta(0) != SourceMeta{}) {
		t.Fatalf("nil Message feature/meta accessors returned non-zero values")
	}
	if (*File)(nil).ResolvedFeatures() != nil ||
		(*Field)(nil).ResolvedFeatures() != nil ||
		(*Oneof)(nil).ResolvedFeatures() != nil ||
		(*Enum)(nil).ResolvedFeatures() != nil ||
		(*EnumValue)(nil).ResolvedFeatures() != nil ||
		(*Service)(nil).ResolvedFeatures() != nil ||
		(*Method)(nil).ResolvedFeatures() != nil {
		t.Fatalf("nil descriptor ResolvedFeatures returned non-nil")
	}
	if (*Set)(nil).AllFiles() != nil || len(set.AllFiles()) != 1 {
		t.Fatalf("Set.AllFiles() mismatch: nil=%v, len=%d", (*Set)(nil).AllFiles(), len(set.AllFiles()))
	}
}
