package descriptor

import (
	"slices"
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

func TestOptionsDefensiveCloningClosureFeatureSetAndScopedName(t *testing.T) {
	t.Parallel()

	depFDP := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/dep.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("editions"),
		Edition: edition.Edition2024.ToProto().Enum(),
	}
	optDepFDP := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/opt.proto"),
		Package: proto.String("acme.opt"),
		Syntax:  proto.String("editions"),
		Edition: edition.Edition2024.ToProto().Enum(),
	}
	topFDP := &descriptorpb.FileDescriptorProto{
		Name:             proto.String("acme/top.proto"),
		Package:          proto.String("acme"),
		Syntax:           proto.String("editions"),
		Edition:          edition.Edition2024.ToProto().Enum(),
		Dependency:       []string{"acme/dep.proto"},
		OptionDependency: []string{"acme/opt.proto"},
		Options:          &descriptorpb.FileOptions{Deprecated: proto.Bool(false), JavaPackage: proto.String("com.acme")},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name:    proto.String("Item"),
				Options: &descriptorpb.MessageOptions{Deprecated: proto.Bool(false)},
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{
					{
						Start:   proto.Int32(100),
						End:     proto.Int32(200),
						Options: &descriptorpb.ExtensionRangeOptions{Verification: descriptorpb.ExtensionRangeOptions_UNVERIFIED.Enum()},
					},
				},
				OneofDecl: []*descriptorpb.OneofDescriptorProto{
					{Name: proto.String("pick"), Options: &descriptorpb.OneofOptions{}},
				},
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:       proto.String("id"),
						Number:     proto.Int32(1),
						Label:      descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:       descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						OneofIndex: proto.Int32(0),
						Options:    &descriptorpb.FieldOptions{Deprecated: proto.Bool(false)},
					},
				},
			},
		},
		EnumType: []*descriptorpb.EnumDescriptorProto{
			{
				Name:    proto.String("Kind"),
				Options: &descriptorpb.EnumOptions{Deprecated: proto.Bool(false)},
				Value: []*descriptorpb.EnumValueDescriptorProto{
					{
						Name:    proto.String("KIND_UNSPECIFIED"),
						Number:  proto.Int32(0),
						Options: &descriptorpb.EnumValueOptions{Deprecated: proto.Bool(false)},
					},
				},
			},
		},
		Service: []*descriptorpb.ServiceDescriptorProto{
			{
				Name:    proto.String("Svc"),
				Options: &descriptorpb.ServiceOptions{Deprecated: proto.Bool(false)},
				Method: []*descriptorpb.MethodDescriptorProto{
					{
						Name:       proto.String("Run"),
						InputType:  proto.String(".acme.Item"),
						OutputType: proto.String(".acme.Item"),
						Options:    &descriptorpb.MethodOptions{Deprecated: proto.Bool(false)},
					},
				},
			},
		},
	}

	set, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{depFDP, optDepFDP, topFDP},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet: %v", err)
	}
	f, _ := set.FileByPath("acme/top.proto")
	msg := f.Messages().Get(0).(*Message)
	fld := msg.Fields().Get(0).(*Field)
	oo := msg.Oneofs().Get(0).(*Oneof)
	en := f.Enums().Get(0).(*Enum)
	ev := en.Values().Get(0).(*EnumValue)
	svc := f.Services().Get(0).(*Service)
	meth := svc.Methods().Get(0).(*Method)

	// 1. Mutating returned Options() or ExtensionRangeOptions(0) must never mutate descriptor state!
	f.Options().(*descriptorpb.FileOptions).Deprecated = proto.Bool(true)
	if f.Options().(*descriptorpb.FileOptions).GetDeprecated() {
		t.Fatalf("File.Options() leaked mutable pointer")
	}
	msg.Options().(*descriptorpb.MessageOptions).Deprecated = proto.Bool(true)
	if msg.Options().(*descriptorpb.MessageOptions).GetDeprecated() {
		t.Fatalf("Message.Options() leaked mutable pointer")
	}
	msg.ExtensionRangeOptions(0).(*descriptorpb.ExtensionRangeOptions).Verification = descriptorpb.ExtensionRangeOptions_DECLARATION.Enum()
	if msg.ExtensionRangeOptions(0).(*descriptorpb.ExtensionRangeOptions).GetVerification() != descriptorpb.ExtensionRangeOptions_UNVERIFIED {
		t.Fatalf("Message.ExtensionRangeOptions(0) leaked mutable pointer")
	}
	fld.Options().(*descriptorpb.FieldOptions).Deprecated = proto.Bool(true)
	if fld.Options().(*descriptorpb.FieldOptions).GetDeprecated() {
		t.Fatalf("Field.Options() leaked mutable pointer")
	}
	if oo.Options() == oo.Options() {
		t.Fatalf("Oneof.Options() returned identical pointer across calls")
	}
	en.Options().(*descriptorpb.EnumOptions).Deprecated = proto.Bool(true)
	if en.Options().(*descriptorpb.EnumOptions).GetDeprecated() {
		t.Fatalf("Enum.Options() leaked mutable pointer")
	}
	ev.Options().(*descriptorpb.EnumValueOptions).Deprecated = proto.Bool(true)
	if ev.Options().(*descriptorpb.EnumValueOptions).GetDeprecated() {
		t.Fatalf("EnumValue.Options() leaked mutable pointer")
	}
	svc.Options().(*descriptorpb.ServiceOptions).Deprecated = proto.Bool(true)
	if svc.Options().(*descriptorpb.ServiceOptions).GetDeprecated() {
		t.Fatalf("Service.Options() leaked mutable pointer")
	}
	meth.Options().(*descriptorpb.MethodOptions).Deprecated = proto.Bool(true)
	if meth.Options().(*descriptorpb.MethodOptions).GetDeprecated() {
		t.Fatalf("Method.Options() leaked mutable pointer")
	}

	// 2. OptionImports & TopologicalClosure!
	if optImps := OptionImports(f); optImps.Len() != 1 || optImps.Get(0).Path() != "acme/opt.proto" {
		t.Fatalf("OptionImports(f) = %d, want [acme/opt.proto]", optImps.Len())
	}
	closure := TopologicalClosure([]protoreflect.FileDescriptor{f}, nil)
	var paths []string
	for _, fd := range closure {
		paths = append(paths, fd.Path())
	}
	wantClosure := []string{"acme/dep.proto", "acme/opt.proto", "acme/top.proto"}
	if !slices.Equal(paths, wantClosure) {
		t.Fatalf("TopologicalClosure = %v, want %v", paths, wantClosure)
	}

	// 3. ResolveStandardFeatureSet works on both protoc-go *File and standard protodesc FileDescriptor!
	fs1, ed1, err := ResolveStandardFeatureSet(fld)
	if err != nil || ed1 != edition.Edition2024 || fs1.GetFieldPresence() != descriptorpb.FeatureSet_EXPLICIT {
		t.Fatalf("ResolveStandardFeatureSet(fld) = (%v, %v, %v)", fs1, ed1, err)
	}
	stdFile, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("std/p3.proto"),
		Syntax:  proto.String("proto3"),
		Package: proto.String("std"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("M"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:    proto.String("nums"),
				Number:  proto.Int32(1),
				Label:   descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
				Type:    descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
				Options: &descriptorpb.FieldOptions{Packed: proto.Bool(false)},
			}},
		}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	fs2, ed2, err := ResolveStandardFeatureSet(stdFile)
	if err != nil || ed2 != edition.Proto3 || fs2.GetFieldPresence() != descriptorpb.FeatureSet_IMPLICIT {
		t.Fatalf("ResolveStandardFeatureSet(protodesc proto3) = (%v, %v, %v)", fs2, ed2, err)
	}
	fsUnpacked, _, err := ResolveStandardFeatureSet(stdFile.Messages().ByName("M").Fields().ByName("nums"))
	if err != nil || fsUnpacked.GetRepeatedFieldEncoding() != descriptorpb.FeatureSet_EXPANDED {
		t.Fatalf("ResolveStandardFeatureSet(proto3 packed=false) = (%v, %v), want EXPANDED", fsUnpacked, err)
	}

	stdP2, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("std/p2.proto"),
		Syntax:  proto.String("proto2"),
		Package: proto.String("std"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("Legacy"),
			Field: []*descriptorpb.FieldDescriptorProto{
				{
					Name:   proto.String("req_id"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_REQUIRED.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
				},
				{
					Name:     proto.String("item"),
					Number:   proto.Int32(2),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_GROUP.Enum(),
					TypeName: proto.String(".std.Legacy.Item"),
				},
			},
			NestedType: []*descriptorpb.DescriptorProto{{Name: proto.String("Item")}},
		}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	fsReq, _, err := ResolveStandardFeatureSet(stdP2.Messages().ByName("Legacy").Fields().ByName("req_id"))
	if err != nil || fsReq.GetFieldPresence() != descriptorpb.FeatureSet_LEGACY_REQUIRED {
		t.Fatalf("ResolveStandardFeatureSet(proto2 required) = (%v, %v), want LEGACY_REQUIRED", fsReq, err)
	}
	fsGrp, _, err := ResolveStandardFeatureSet(stdP2.Messages().ByName("Legacy").Fields().ByName("item"))
	if err != nil || fsGrp.GetMessageEncoding() != descriptorpb.FeatureSet_DELIMITED {
		t.Fatalf("ResolveStandardFeatureSet(proto2 group) = (%v, %v), want DELIMITED", fsGrp, err)
	}

	stdEdOneof, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("std/ed_oneof.proto"),
		Syntax:  proto.String("editions"),
		Edition: edition.Edition2024.ToProto().Enum(),
		Package: proto.String("std"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("Carrier"),
			OneofDecl: []*descriptorpb.OneofDescriptorProto{{
				Name: proto.String("pick"),
				Options: &descriptorpb.OneofOptions{
					Features: &descriptorpb.FeatureSet{
						Utf8Validation: descriptorpb.FeatureSet_NONE.Enum(),
					},
				},
			}},
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:       proto.String("raw_str"),
				Number:     proto.Int32(1),
				Label:      descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:       descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				OneofIndex: proto.Int32(0),
			}},
		}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	fsOneofFld, _, err := ResolveStandardFeatureSet(stdEdOneof.Messages().ByName("Carrier").Fields().ByName("raw_str"))
	if err != nil || fsOneofFld.GetUtf8Validation() != descriptorpb.FeatureSet_NONE {
		t.Fatalf("ResolveStandardFeatureSet(editions oneof inheritance) = (%v, %v), want NONE", fsOneofFld, err)
	}

	// 4. ResolveScopedName enforces non-backtracking first-segment aggregate shadowing!
	table := map[protoreflect.FullName]ScopeSymbolClass{
		"pkg.Outer.Foo": ScopeSymbolType,      // shadows root `Foo.Bar`
		"Foo":           ScopeSymbolAggregate, // root package `Foo`
		"Foo.Bar":       ScopeSymbolType,
		"pkg.Outer.val": ScopeSymbolValue, // non-type field `val`
		"pkg.val":       ScopeSymbolType,  // enclosing message `pkg.val`
	}
	cand, matched, committed := ResolveScopedName("Foo.Bar", "pkg.Outer.field", true, func(fn protoreflect.FullName) ScopeSymbolClass {
		return table[fn]
	})
	if cand != "pkg.Outer.Foo.Bar" || !matched || !committed {
		t.Fatalf("ResolveScopedName(shadowed aggregate) = (%q, %v, %v), want (\"pkg.Outer.Foo.Bar\", true, true)", cand, matched, committed)
	}
	candType, matchedType, committedType := ResolveScopedName("val", "pkg.Outer.field", true, func(fn protoreflect.FullName) ScopeSymbolClass {
		return table[fn]
	})
	if candType != "pkg.val" || !matchedType || committedType {
		t.Fatalf("ResolveScopedName(typeOnly skips field) = (%q, %v, %v), want (\"pkg.val\", true, false)", candType, matchedType, committedType)
	}

	// 5. MapEntryName, JoinFullName, ScopeAnchor, FirstScopeFromAnchor, and IsDescriptorOptionExtendee.
	if got := MapEntryName("user_scores_v2"); got != "UserScoresV2Entry" {
		t.Fatalf("MapEntryName(user_scores_v2) = %q, want UserScoresV2Entry", got)
	}
	if JoinFullName("", "Foo") != "Foo" || JoinFullName("acme.v1", "") != "acme.v1" || JoinFullName("acme.v1", "Foo") != "acme.v1.Foo" {
		t.Fatal("JoinFullName mismatch")
	}
	if a := ScopeAnchor("acme.v1", ""); a != "acme.v1." || FirstScopeFromAnchor(a) != "acme.v1" {
		t.Fatalf("ScopeAnchor(acme.v1, \"\") = %q (first=%q), want acme.v1. / acme.v1", a, FirstScopeFromAnchor(a))
	}
	if a := ScopeAnchor("", ""); a != "" || FirstScopeFromAnchor(a) != "" {
		t.Fatalf("ScopeAnchor(\"\", \"\") = %q (first=%q), want empty", a, FirstScopeFromAnchor(a))
	}
	if a := ScopeAnchor("acme.v1", "Msg"); a != "acme.v1.Msg" || FirstScopeFromAnchor(a) != "acme.v1" {
		t.Fatalf("ScopeAnchor(acme.v1, Msg) = %q (first=%q), want acme.v1.Msg / acme.v1", a, FirstScopeFromAnchor(a))
	}
	if !IsDescriptorOptionExtendee("google.protobuf.MessageOptions") || IsDescriptorOptionExtendee("google.protobuf.FeatureSet") {
		t.Fatal("IsDescriptorOptionExtendee mismatch")
	}
	if fld, ok := MatchStandardOptionField("google.protobuf.FileOptions", "acme", "features", false); !ok || fld != "features" {
		t.Fatalf("MatchStandardOptionField(unparenthesized) = (%q, %v)", fld, ok)
	}
	if fld, ok := MatchStandardOptionField("google.protobuf.FileOptions", "acme", ".google.protobuf.FileOptions.features", true); !ok || fld != "features" {
		t.Fatalf("MatchStandardOptionField(leading-dot parenthesized) = (%q, %v)", fld, ok)
	}
	if fld, ok := MatchStandardOptionField("google.protobuf.FileOptions", "google.protobuf", "FileOptions.features", true); !ok || fld != "features" {
		t.Fatalf("MatchStandardOptionField(same-package parenthesized) = (%q, %v)", fld, ok)
	}
	if fld, ok := MatchStandardOptionField("google.protobuf.FileOptions", "google", "protobuf.FileOptions.features", true); !ok || fld != "features" {
		t.Fatalf("MatchStandardOptionField(ancestor package google) = (%q, %v)", fld, ok)
	}
	if fld, ok := MatchStandardOptionField("google.protobuf.FileOptions", "google.protobuf.sub", "FileOptions.features", true); !ok || fld != "features" {
		t.Fatalf("MatchStandardOptionField(descendant package short) = (%q, %v)", fld, ok)
	}
	if fld, ok := MatchStandardOptionField("google.protobuf.FileOptions", "google.protobuf.sub", "protobuf.FileOptions.features", true); !ok || fld != "features" {
		t.Fatalf("MatchStandardOptionField(descendant package mid) = (%q, %v)", fld, ok)
	}
	if _, ok := MatchStandardOptionField("google.protobuf.FileOptions", "google", "FileOptions.features", true); ok {
		t.Fatal("MatchStandardOptionField unexpectedly matched FileOptions in package google without protobuf prefix")
	}
	if _, ok := MatchStandardOptionField("google.protobuf.FileOptions", "acme", "FileOptions.features", true); ok {
		t.Fatal("MatchStandardOptionField unexpectedly matched unqualified FileOptions outside google.protobuf")
	}
	for _, shadowedPkg := range []protoreflect.FullName{"foo.google", "google.google"} {
		if _, ok := MatchStandardOptionField("google.protobuf.FeatureSet", shadowedPkg, "google.protobuf.FeatureSet.default_symbol_visibility", true); ok {
			t.Fatalf("MatchStandardOptionField backtracked past shadowed aggregate package %q", shadowedPkg)
		}
		if fld, ok := MatchStandardOptionField("google.protobuf.FeatureSet", shadowedPkg, ".google.protobuf.FeatureSet.default_symbol_visibility", true); !ok || fld != "default_symbol_visibility" {
			t.Fatalf("MatchStandardOptionField rooted in %q = (%q, %v)", shadowedPkg, fld, ok)
		}
	}
	if _, ok := MatchStandardOptionField("google.protobuf.FeatureSet", "google.acme.protobuf", "protobuf.FeatureSet.default_symbol_visibility", true); ok {
		t.Fatal("MatchStandardOptionField backtracked past shadowed aggregate package google.acme.protobuf")
	}
	for _, nonIdent := range []string{"", "a.b", "123", "features "} {
		if _, ok := MatchStandardOptionField("google.protobuf.FileOptions", "acme", nonIdent, false); ok {
			t.Fatalf("MatchStandardOptionField(!isExtension) unexpectedly accepted non-ident %q", nonIdent)
		}
	}
}
