package descriptor

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/span"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"pgregory.net/rapid"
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

func TestUpperCamelCaseAndMapEntryName(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in            string
		wantPreserved string
		wantLowered   string
	}{
		{in: "", wantPreserved: "", wantLowered: ""},
		{in: "___", wantPreserved: "", wantLowered: ""},
		{in: "foo_bar", wantPreserved: "FooBar", wantLowered: "FooBar"},
		{in: "_foo__bar_", wantPreserved: "FooBar", wantLowered: "FooBar"},
		{in: "fooBar_BAZ", wantPreserved: "FooBarBAZ", wantLowered: "FoobarBaz"},
		{in: "HTTP_server_v2", wantPreserved: "HTTPServerV2", wantLowered: "HttpServerV2"},
		{in: "user_2fa_code", wantPreserved: "User2faCode", wantLowered: "User2faCode"},
		{in: "v2_API_Key", wantPreserved: "V2APIKey", wantLowered: "V2ApiKey"},
		{in: "café_bar", wantPreserved: "CaféBar", wantLowered: "CaféBar"},
	}
	for _, tc := range cases {
		if got := UpperCamelCase(tc.in, false); got != tc.wantPreserved {
			t.Fatalf("UpperCamelCase(%q, false) = %q, want %q", tc.in, got, tc.wantPreserved)
		}
		if got := UpperCamelCase(tc.in, true); got != tc.wantLowered {
			t.Fatalf("UpperCamelCase(%q, true) = %q, want %q", tc.in, got, tc.wantLowered)
		}
		if gotMap := MapEntryName(tc.in); gotMap != tc.wantPreserved+"Entry" {
			t.Fatalf("MapEntryName(%q) = %q, want %q", tc.in, gotMap, tc.wantPreserved+"Entry")
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.String().Draw(rt, "s")
		preserved := UpperCamelCase(s, false)
		lowered := UpperCamelCase(s, true)
		if strings.ContainsRune(preserved, '_') || strings.ContainsRune(lowered, '_') {
			rt.Fatalf("UpperCamelCase(%q) retained underscore: preserved=%q lowered=%q", s, preserved, lowered)
		}
		if !strings.EqualFold(preserved, lowered) {
			rt.Fatalf("UpperCamelCase(%q) case-fold mismatch: preserved=%q lowered=%q", s, preserved, lowered)
		}
		if gotMap := MapEntryName(s); gotMap != preserved+"Entry" {
			rt.Fatalf("MapEntryName(%q) = %q, want %q", s, gotMap, preserved+"Entry")
		}
		if again := UpperCamelCase(preserved, false); again != preserved {
			rt.Fatalf("UpperCamelCase(%q, false) not idempotent: %q", preserved, again)
		}
		if againLowered := UpperCamelCase(lowered, false); againLowered != lowered {
			rt.Fatalf("UpperCamelCase(%q, false) altered lowered output: %q", lowered, againLowered)
		}
	})
}

type zeroLenNonComparableArrayFD struct {
	protoreflect.FileDescriptor
	_ [0]struct{ _ []int }
}

type zeroLenNonComparableArrayExt struct {
	protoreflect.ExtensionDescriptor
	_ [0]struct{ _ []int }
}

type wrappedExtTypeDesc struct {
	protoreflect.ExtensionDescriptor
}

func (w *wrappedExtTypeDesc) Type() protoreflect.ExtensionType { return nil }
func (w *wrappedExtTypeDesc) Descriptor() protoreflect.ExtensionDescriptor {
	return w.ExtensionDescriptor
}

type placeholderWithDeclsFD struct {
	protoreflect.FileDescriptor
}

func (p placeholderWithDeclsFD) IsPlaceholder() bool { return true }

type unknownSyntaxFD struct {
	protoreflect.FileDescriptor
}

func (u unknownSyntaxFD) Syntax() protoreflect.Syntax             { return protoreflect.Syntax(99) }
func (u unknownSyntaxFD) ParentFile() protoreflect.FileDescriptor { return u }

func TestNilFileReceiverAndUnwrapHelpers(t *testing.T) {
	t.Parallel()

	var nilFile *File
	if nilFile.ParentFile() != nil ||
		nilFile.Parent() != nil ||
		nilFile.Index() != 0 ||
		nilFile.Syntax() != 0 ||
		nilFile.Name() != "" ||
		nilFile.FullName() != "" ||
		nilFile.IsPlaceholder() ||
		nilFile.Options() == nil ||
		nilFile.Path() != "" ||
		nilFile.Package() != "" ||
		nilFile.Imports().Len() != 0 ||
		nilFile.OptionImports().Len() != 0 ||
		nilFile.Enums().Len() != 0 ||
		nilFile.Messages().Len() != 0 ||
		nilFile.Extensions().Len() != 0 ||
		nilFile.Services().Len() != 0 ||
		nilFile.SourceLocations().Len() != 0 ||
		nilFile.Edition() != int32(descriptorpb.Edition_EDITION_UNKNOWN) ||
		nilFile.EditionValue() != edition.Unknown ||
		nilFile.ResolvedFeatures() != nil ||
		nilFile.ToSourceProto() != nil ||
		nilFile.ToRuntimeProto() != nil ||
		(nilFile.Meta() != SourceMeta{}) ||
		nilFile.ReferencedSymbols() != nil ||
		nilFile.Pass2OnlyFeaturesPaths() != nil ||
		nilFile.String() != "FileDescriptor()" {
		t.Fatal("nil *File receiver returned unexpected value")
	}

	realFile, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/real.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("proto2"),
		EnumType: []*descriptorpb.EnumDescriptorProto{{
			Name:  proto.String("TopEnum"),
			Value: []*descriptorpb.EnumValueDescriptorProto{{Name: proto.String("TOP_ZERO"), Number: proto.Int32(0)}},
		}},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name:           proto.String("Outer"),
			ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(100), End: proto.Int32(200)}},
			NestedType: []*descriptorpb.DescriptorProto{{
				Name: proto.String("Inner"),
				EnumType: []*descriptorpb.EnumDescriptorProto{{
					Name:  proto.String("InnerEnum"),
					Value: []*descriptorpb.EnumValueDescriptorProto{{Name: proto.String("INNER_ZERO"), Number: proto.Int32(0)}},
				}},
				Extension: []*descriptorpb.FieldDescriptorProto{{
					Name:     proto.String("inner_ext"),
					Number:   proto.Int32(101),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
					Extendee: proto.String(".acme.Outer"),
				}},
			}},
		}},
		Extension: []*descriptorpb.FieldDescriptorProto{{
			Name:     proto.String("top_ext"),
			Number:   proto.Int32(100),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
			Extendee: proto.String(".acme.Outer"),
		}},
		Service: []*descriptorpb.ServiceDescriptorProto{{
			Name: proto.String("Api"),
			Method: []*descriptorpb.MethodDescriptorProto{{
				Name:       proto.String("Ping"),
				InputType:  proto.String(".acme.Outer"),
				OutputType: proto.String(".acme.Outer"),
			}},
		}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatalf("BuildFile(real.proto) error: %v", err)
	}

	otherFile, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/other.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("proto2"),
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatalf("BuildFile(other.proto) error: %v", err)
	}

	// unwrapFileDescriptor and unwrapResolvedFileDescriptor coverage.
	if unwrapFileDescriptor(nil) != nil ||
		unwrapFileDescriptor(nilFile) != nil ||
		unwrapFileDescriptor(protoreflect.FileImport{FileDescriptor: protoreflect.FileImport{FileDescriptor: nilFile}}) != nil {
		t.Fatal("unwrapFileDescriptor failed to collapse nil / typed-nil")
	}
	nestedImp := protoreflect.FileImport{FileDescriptor: protoreflect.FileImport{FileDescriptor: realFile}}
	if unwrapFileDescriptor(nestedImp) != realFile {
		t.Fatal("unwrapFileDescriptor failed to unwrap nested FileImport")
	}
	if unwrapResolvedFileDescriptor(nestedImp, "") != nil ||
		unwrapResolvedFileDescriptor(nilFile, "acme/real.proto") != nil ||
		unwrapResolvedFileDescriptor(&File{path: "acme/real.proto", isPlaceholder: true}, "acme/real.proto") != nil ||
		unwrapResolvedFileDescriptor(nestedImp, "acme/wrong.proto") != nil ||
		unwrapResolvedFileDescriptor(nestedImp, "acme/real.proto") != realFile {
		t.Fatal("unwrapResolvedFileDescriptor mismatch")
	}

	// isComparableValue and sameFileDescriptor coverage (including Go's [0]struct{ _ []int } and [1]any{[]int{1}} edge cases).
	if !isComparableValue(reflect.Value{}) ||
		!isComparableValue(reflect.ValueOf(realFile)) ||
		!isComparableValue(reflect.ValueOf([2]int{1, 2})) ||
		!isComparableValue(reflect.ValueOf([1]any{42})) ||
		isComparableValue(reflect.ValueOf([]int{1})) ||
		isComparableValue(reflect.ValueOf([1][]int{{1}})) ||
		isComparableValue(reflect.ValueOf([1]any{[]int{1}})) ||
		isComparableValue(reflect.ValueOf([0]struct{ _ []int }{})) ||
		isComparableValue(reflect.ValueOf(zeroLenNonComparableArrayFD{FileDescriptor: realFile})) {
		t.Fatal("isComparableValue classification mismatch")
	}
	var ifaceVal any = zeroLenNonComparableArrayFD{FileDescriptor: realFile}
	if isComparableValue(reflect.ValueOf(&ifaceVal).Elem()) {
		t.Fatal("isComparableValue(interface holding [0]struct{ _ []int }) = true, want false")
	}
	if !sameFileDescriptor(realFile, nestedImp) ||
		sameFileDescriptor(realFile, otherFile) ||
		sameFileDescriptor(zeroLenNonComparableArrayFD{FileDescriptor: realFile}, zeroLenNonComparableArrayFD{FileDescriptor: realFile}) {
		t.Fatal("sameFileDescriptor mismatch")
	}

	// SameExtensionDescriptor and (*Types).registerExtension fast-path coverage.
	topExt := realFile.Extensions().ByName("top_ext")
	innerExt := realFile.Messages().ByName("Outer").Messages().ByName("Inner").Extensions().ByName("inner_ext")
	var nilField *Field
	if !SameExtensionDescriptor(nil, nilField) ||
		!SameExtensionDescriptor(nilField, nil) ||
		!SameExtensionDescriptor(&wrappedExtTypeDesc{ExtensionDescriptor: nilField}, nil) ||
		SameExtensionDescriptor(topExt, nil) ||
		SameExtensionDescriptor(topExt, nilField) ||
		SameExtensionDescriptor(topExt, innerExt) ||
		!SameExtensionDescriptor(topExt, &wrappedExtTypeDesc{ExtensionDescriptor: &wrappedExtTypeDesc{ExtensionDescriptor: topExt}}) ||
		SameExtensionDescriptor(zeroLenNonComparableArrayExt{ExtensionDescriptor: topExt}, zeroLenNonComparableArrayExt{ExtensionDescriptor: topExt}) {
		t.Fatal("SameExtensionDescriptor mismatch")
	}
	types, err := NewTypes(realFile, realFile)
	if err != nil {
		t.Fatalf("NewTypes duplicate file registration error: %v", err)
	}
	if xt, findErr := types.FindExtensionByNumber("acme.Outer", 101); findErr != nil || !SameExtensionDescriptor(xt.TypeDescriptor(), innerExt) {
		t.Fatalf("FindExtensionByNumber(acme.Outer, 101) = (%v, %v)", xt, findErr)
	}

	// Graph walkers and lookup helpers on nil, wrapped FileImport, and placeholder descriptors.
	if OptionImports(nil).Len() != 0 || OptionImports(nilFile).Len() != 0 || ToFileDescriptorProto(nil) != nil || ToFileDescriptorProto(nilFile) != nil {
		t.Fatal("nil OptionImports or ToFileDescriptorProto returned non-empty")
	}
	if ToFileDescriptorProto(nestedImp).GetName() != "acme/real.proto" {
		t.Fatal("ToFileDescriptorProto failed to unwrap FileImport")
	}
	if FindMessageInFile(nilFile, "acme.Outer") != nil || FindEnumInFile(nilFile, "acme.TopEnum") != nil {
		t.Fatal("Find*InFile on nil *File returned non-nil")
	}
	if FindMessageInFile(nestedImp, "acme.Outer.Inner") == nil ||
		FindEnumInFile(nestedImp, "acme.Outer.Inner.InnerEnum") == nil ||
		FindMessageInFile(nestedImp, "acme.Missing") != nil ||
		FindEnumInFile(nestedImp, "acme.MissingEnum") != nil {
		t.Fatal("Find*InFile on wrapped FileImport mismatch")
	}

	var msgCount, enumCount, extCount int
	ForEachMessageInFile(nilFile, func(protoreflect.MessageDescriptor) bool { msgCount++; return true })
	ForEachEnumInFile(nilFile, func(protoreflect.EnumDescriptor) bool { enumCount++; return true })
	ForEachExtensionInFile(nilFile, func(protoreflect.ExtensionDescriptor) bool { extCount++; return true })
	if msgCount != 0 || enumCount != 0 || extCount != 0 {
		t.Fatal("ForEach*InFile visited nil *File")
	}
	ForEachMessageInFile(nestedImp, func(protoreflect.MessageDescriptor) bool { msgCount++; return false })
	ForEachEnumInFile(nestedImp, func(protoreflect.EnumDescriptor) bool { enumCount++; return false })
	ForEachExtensionInFile(nestedImp, func(protoreflect.ExtensionDescriptor) bool { extCount++; return false })
	if msgCount != 1 || enumCount != 1 || extCount != 1 {
		t.Fatalf("ForEach*InFile early-stop counts = (%d, %d, %d), want (1, 1, 1)", msgCount, enumCount, extCount)
	}

	// ResolveDescriptorsInFiles skips nil and placeholder files (even if carrying declarations)
	// and preserves file and declaration order across partial-set duplicate full names.
	secondReal, err := BuildFile(realFile.ToSourceProto(), nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	candidateFiles := []protoreflect.FileDescriptor{
		nil,
		nilFile,
		placeholderWithDeclsFD{FileDescriptor: realFile},
		otherFile,
		nestedImp,
		secondReal,
	}
	if ResolveDescriptorsInFiles(candidateFiles, "") != nil || ResolveDescriptorsInFiles(nil, "acme.Outer") != nil {
		t.Fatal("ResolveDescriptorsInFiles empty input returned non-nil")
	}
	for _, wantName := range []protoreflect.FullName{
		"acme.TopEnum",
		"acme.TOP_ZERO",
		"acme.Outer",
		"acme.Outer.Inner",
		"acme.Outer.Inner.InnerEnum",
		"acme.Outer.Inner.INNER_ZERO",
		"acme.Outer.Inner.inner_ext",
		"acme.top_ext",
		"acme.Api",
		"acme.Api.Ping",
	} {
		matches := ResolveDescriptorsInFiles(candidateFiles, wantName)
		if len(matches) != 2 || matches[0].ParentFile() != realFile || matches[1].ParentFile() != secondReal {
			t.Fatalf("ResolveDescriptorsInFiles(%q) = %v, want [realFile, secondReal]", wantName, matches)
		}
	}

	// EditionOf and ResolveStandardFeatureSet on nil and unknown-syntax descriptors.
	if EditionOf(nil) != edition.Unknown || EditionOf(nilFile) != edition.Unknown || EditionOf(unknownSyntaxFD{FileDescriptor: otherFile}) != edition.Unknown {
		t.Fatal("EditionOf unknown cases failed")
	}
	fsUnknown, edUnknown, err := ResolveStandardFeatureSet(unknownSyntaxFD{FileDescriptor: otherFile})
	if err != nil || edUnknown != edition.Unknown || fsUnknown == nil {
		t.Fatalf("ResolveStandardFeatureSet(unknown syntax) = (%v, %v, %v)", fsUnknown, edUnknown, err)
	}
}

func TestVisibleImportedFilesAndTopologicalClosurePolicies(t *testing.T) {
	t.Parallel()

	if TopologicalClosure(nil, nil) != nil || VisibleImportedFiles(nil, nil) != nil {
		t.Fatal("expected nil on empty inputs")
	}

	// Build a graph exercising private vs public vs option_dependency visibility:
	// top -> (priv_mid -public-> pub_behind_direct, -private-> priv_two -public-> pub_behind_priv_hop),
	//        (pub_mid -public-> pub_leaf, -private-> priv_behind_pub, -option-> opt_behind_pub),
	//        (opt_direct -public-> pub_behind_opt)
	fds := &descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{Name: proto.String("pub_behind_direct.proto")},
			{Name: proto.String("pub_behind_priv_hop.proto")},
			{
				Name:             proto.String("priv_two.proto"),
				Dependency:       []string{"pub_behind_priv_hop.proto"},
				PublicDependency: []int32{0},
			},
			{
				Name:             proto.String("priv_mid.proto"),
				Dependency:       []string{"pub_behind_direct.proto", "priv_two.proto"},
				PublicDependency: []int32{0},
			},
			{Name: proto.String("pub_leaf.proto")},
			{Name: proto.String("priv_behind_pub.proto")},
			{
				Name:    proto.String("opt_behind_pub.proto"),
				Syntax:  proto.String("editions"),
				Edition: descriptorpb.Edition_EDITION_2024.Enum(),
			},
			{
				Name:             proto.String("pub_mid.proto"),
				Syntax:           proto.String("editions"),
				Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
				Dependency:       []string{"pub_leaf.proto", "priv_behind_pub.proto"},
				PublicDependency: []int32{0},
				OptionDependency: []string{"opt_behind_pub.proto"},
			},
			{Name: proto.String("pub_behind_opt.proto")},
			{
				Name:             proto.String("opt_direct.proto"),
				Syntax:           proto.String("editions"),
				Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
				Dependency:       []string{"pub_behind_opt.proto"},
				PublicDependency: []int32{0},
			},
			{
				Name:             proto.String("top.proto"),
				Syntax:           proto.String("editions"),
				Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
				Dependency:       []string{"priv_mid.proto", "pub_mid.proto"},
				OptionDependency: []string{"opt_direct.proto", "missing_opt.proto"},
			},
		},
	}
	set, err := BuildFileDescriptorSet(fds, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet: %v", err)
	}
	topFile, _ := set.FileByPath("top.proto")

	var regImps []protoreflect.FileImport
	for i, imps := 0, topFile.Imports(); i < imps.Len(); i++ {
		regImps = append(regImps, imps.Get(i))
	}
	var optImps []protoreflect.FileImport
	for i, oimps := 0, topFile.OptionImports(); i < oimps.Len(); i++ {
		optImps = append(optImps, oimps.Get(i))
	}
	// Add blank-path, nil, and duplicate imports plus placeholder lookup edge cases.
	regImps = append(regImps,
		protoreflect.FileImport{},
		protoreflect.FileImport{FileDescriptor: &File{path: ""}},
		protoreflect.FileImport{FileDescriptor: &File{path: "wrong_path.proto", isPlaceholder: true}},
		protoreflect.FileImport{FileDescriptor: &File{path: "still_placeholder.proto", isPlaceholder: true}},
		regImps[0],
	)
	badLookup := func(path string) (protoreflect.FileDescriptor, bool) {
		switch path {
		case "wrong_path.proto":
			f, _ := set.FileByPath("pub_leaf.proto")
			return f, true
		case "still_placeholder.proto":
			return &File{path: "still_placeholder.proto", isPlaceholder: true}, true
		default:
			return nil, false
		}
	}

	vis := visibleImportedFiles(regImps, optImps, badLookup)
	visPublicAPI := VisibleImportedFiles(regImps, optImps)
	if !slices.Equal(vis, visPublicAPI) {
		t.Fatalf("visibleImportedFiles(%v) != VisibleImportedFiles(%v)", vis, visPublicAPI)
	}
	var visPaths []string
	for _, fd := range vis {
		visPaths = append(visPaths, fd.Path())
	}
	// Direct imports (priv_mid, pub_mid, opt_direct) and their public regular transitive imports
	// (pub_behind_direct, pub_leaf, pub_behind_opt) are visible, whereas priv_two,
	// pub_behind_priv_hop, priv_behind_pub, opt_behind_pub, and rejected placeholders are NOT visible.
	wantVis := []string{
		"priv_mid.proto",
		"pub_behind_direct.proto",
		"pub_mid.proto",
		"pub_leaf.proto",
		"opt_direct.proto",
		"pub_behind_opt.proto",
	}
	if !slices.Equal(visPaths, wantVis) {
		t.Fatalf("VisibleImportedFiles = %v, want %v", visPaths, wantVis)
	}

	// TopologicalClosure with placeholder entry resolved via lookup, non-placeholder
	// override precedence, and ok=false rejection even when lookup returns non-nil.
	pubLeafOverride, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("pub_leaf.proto"),
		Package: proto.String("override"),
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ignoredPubBehindDirect, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("pub_behind_direct.proto"),
		Package: proto.String("ignored_false"),
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	overrideLookup := func(path string) (protoreflect.FileDescriptor, bool) {
		switch path {
		case "wrong_path.proto":
			return topFile, true
		case "pub_leaf.proto":
			return pubLeafOverride, true
		case "pub_behind_direct.proto":
			return ignoredPubBehindDirect, false
		default:
			return set.FileByPath(path)
		}
	}
	closure := TopologicalClosure([]protoreflect.FileDescriptor{
		nil,
		&File{path: ""},
		&File{path: "wrong_path.proto", isPlaceholder: true},
		&File{path: "top.proto", isPlaceholder: true},
	}, overrideLookup)
	if len(closure) != len(fds.File) || closure[len(closure)-1] != topFile {
		t.Fatalf("TopologicalClosure len = %d (last=%v), want %d ending with top.proto", len(closure), closure[len(closure)-1], len(fds.File))
	}
	origPubBehindDirect, _ := set.FileByPath("pub_behind_direct.proto")
	if !slices.Contains(closure, protoreflect.FileDescriptor(pubLeafOverride)) ||
		!slices.Contains(closure, protoreflect.FileDescriptor(origPubBehindDirect)) ||
		slices.Contains(closure, protoreflect.FileDescriptor(ignoredPubBehindDirect)) {
		t.Fatalf("TopologicalClosure lookup override / ok=false policy mismatch: %v", closure)
	}
	visOverridden := visibleImportedFiles(regImps, optImps, overrideLookup)
	if !slices.Contains(visOverridden, protoreflect.FileDescriptor(pubLeafOverride)) ||
		!slices.Contains(visOverridden, protoreflect.FileDescriptor(origPubBehindDirect)) ||
		slices.Contains(visOverridden, protoreflect.FileDescriptor(ignoredPubBehindDirect)) {
		t.Fatalf("visibleImportedFiles lookup override / ok=false policy mismatch: %v", visOverridden)
	}

	cycA := &File{path: "cyc_a.proto"}
	cycB := &File{path: "cyc_b.proto"}
	cycA.imports = fileImports{items: []protoreflect.FileImport{{FileDescriptor: cycB, IsPublic: true}}}
	cycB.imports = fileImports{items: []protoreflect.FileImport{{FileDescriptor: cycA, IsPublic: true}}}
	if gotCyc := TopologicalClosure([]protoreflect.FileDescriptor{cycA}, nil); len(gotCyc) != 2 {
		t.Fatalf("TopologicalClosure on 2-cycle returned %d files, want 2", len(gotCyc))
	}
	if gotVisCyc := VisibleImportedFiles([]protoreflect.FileImport{{FileDescriptor: cycA, IsPublic: true}}, nil); len(gotVisCyc) != 2 {
		t.Fatalf("VisibleImportedFiles on public 2-cycle returned %d files, want 2", len(gotVisCyc))
	}
}

func materializeRawMultigraphDescriptors(g *protogen.GeneratedMultigraph) map[string]*File {
	files := make(map[string]*File, len(g.Nodes))
	for _, nd := range g.Nodes {
		files[nd.Path] = &File{
			path:   nd.Path,
			pkg:    protoreflect.FullName(nd.Package),
			syntax: protoreflect.Proto3,
		}
	}
	for _, nd := range g.Nodes {
		f := files[nd.Path]
		fdp := nd.Proto
		pubSet := make(map[int]bool, len(fdp.PublicDependency))
		for _, idx := range fdp.PublicDependency {
			pubSet[int(idx)] = true
		}
		weakSet := make(map[int]bool, len(fdp.WeakDependency))
		for _, idx := range fdp.WeakDependency {
			weakSet[int(idx)] = true
		}
		regItems := make([]protoreflect.FileImport, len(fdp.Dependency))
		for i, depPath := range fdp.Dependency {
			var target protoreflect.FileDescriptor
			if depFile, ok := files[depPath]; ok {
				target = depFile
			} else {
				target = &File{path: depPath, isPlaceholder: true}
			}
			regItems[i] = protoreflect.FileImport{
				FileDescriptor: target,
				IsPublic:       pubSet[i],
				IsWeak:         weakSet[i],
			}
		}
		f.imports = fileImports{items: regItems}

		optItems := make([]protoreflect.FileImport, len(fdp.OptionDependency))
		for i, optPath := range fdp.OptionDependency {
			var target protoreflect.FileDescriptor
			if optFile, ok := files[optPath]; ok {
				target = optFile
			} else {
				target = &File{path: optPath, isPlaceholder: true}
			}
			optItems[i] = protoreflect.FileImport{FileDescriptor: target}
		}
		f.optionImports = fileImports{items: optItems}
	}
	return files
}

func TestMultigraphTopologicalClosureAndVisibilityOracleRapid(t *testing.T) {
	t.Parallel()

	t.Run("acyclic_postorder_and_visibility", func(t *testing.T) {
		t.Parallel()
		acyclicGen := protogen.MultigraphGen(protogen.MultigraphConfig{
			MinNodes:           1,
			MaxNodes:           7,
			MaxEdges:           14,
			AllowCycles:        false,
			AllowParallelEdges: true,
			AllowPublic:        true,
			AllowWeak:          true,
			AllowOption:        true,
		})

		rapid.Check(t, func(rt *rapid.T) {
			g := acyclicGen.Draw(rt, "graph")
			entryFracs := rapid.SliceOfN(protogen.FracGen(), 0, 6).Draw(rt, "entries")
			oracle := protogen.ComputeMultigraphOracle(g)

			set, err := BuildFileDescriptorSet(g.FileDescriptorSet(false), DefaultBuildOptions())
			if err != nil {
				rt.Fatalf("BuildFileDescriptorSet on acyclic multigraph failed: %v", err)
			}

			entryPaths := make([]string, 0, len(entryFracs))
			directEntries := make([]protoreflect.FileDescriptor, 0, len(entryFracs))
			placeholderEntries := make([]protoreflect.FileDescriptor, 0, len(entryFracs))
			for _, frac := range entryFracs {
				nd := g.Nodes[protogen.ScaleFrac(frac, len(g.Nodes))]
				p := nd.Path
				entryPaths = append(entryPaths, p)
				f, ok := set.FileByPath(p)
				if !ok {
					rt.Fatalf("missing file %q in set", p)
				}
				directEntries = append(directEntries, f)
				placeholderEntries = append(placeholderEntries, protoreflect.FileImport{
					FileDescriptor: &File{path: p, isPlaceholder: true},
				})
			}

			gotDirect := TopologicalClosure(directEntries, nil)
			directPaths := make([]string, len(gotDirect))
			for i, fd := range gotDirect {
				directPaths[i] = fd.Path()
			}
			if err := oracle.ValidatePostOrder(entryPaths, directPaths); err != nil {
				rt.Fatalf("TopologicalClosure(direct) post-order violation: %v", err)
			}

			gotViaLookup := TopologicalClosure(placeholderEntries, func(path string) (protoreflect.FileDescriptor, bool) {
				return set.FileByPath(path)
			})
			lookupPaths := make([]string, len(gotViaLookup))
			for i, fd := range gotViaLookup {
				lookupPaths[i] = fd.Path()
			}
			if !slices.Equal(lookupPaths, directPaths) {
				rt.Fatalf("TopologicalClosure(placeholder lookup) = %v, want %v", lookupPaths, directPaths)
			}

			for _, nd := range g.Nodes {
				f, _ := set.FileByPath(nd.Path)
				regImps := make([]protoreflect.FileImport, 0, f.Imports().Len())
				for i := 0; i < f.Imports().Len(); i++ {
					regImps = append(regImps, f.Imports().Get(i))
				}
				optImps := make([]protoreflect.FileImport, 0, f.OptionImports().Len())
				for i := 0; i < f.OptionImports().Len(); i++ {
					optImps = append(optImps, f.OptionImports().Get(i))
				}
				vis := VisibleImportedFiles(regImps, optImps)
				gotVis := make([]string, len(vis))
				seenVis := make(map[string]bool, len(vis))
				for i, vfd := range vis {
					if seenVis[vfd.Path()] {
						rt.Fatalf("%s: duplicate path %q in VisibleImportedFiles", nd.Path, vfd.Path())
					}
					seenVis[vfd.Path()] = true
					gotVis[i] = vfd.Path()
				}
				slices.Sort(gotVis)
				wantVis := oracle.VisibleImports(nd.Path)
				if !slices.Equal(gotVis, wantVis) {
					rt.Fatalf("%s: VisibleImportedFiles = %v, want %v", nd.Path, gotVis, wantVis)
				}
			}
		})
	})

	t.Run("cyclic_and_unresolved_termination", func(t *testing.T) {
		t.Parallel()
		cyclicGen := protogen.MultigraphGen(protogen.MultigraphConfig{
			MinNodes:           1,
			MaxNodes:           7,
			MaxEdges:           14,
			AllowCycles:        true,
			AllowParallelEdges: true,
			AllowPublic:        true,
			AllowWeak:          true,
			AllowOption:        true,
			AllowUnresolved:    true,
			MaxUnresolved:      3,
		})

		rapid.Check(t, func(rt *rapid.T) {
			g := cyclicGen.Draw(rt, "graph")
			entryFracs := rapid.SliceOfN(protogen.FracGen(), 1, 6).Draw(rt, "entries")
			oracle := protogen.ComputeMultigraphOracle(g)
			files := materializeRawMultigraphDescriptors(g)

			entryPaths := make([]string, 0, len(entryFracs))
			entries := make([]protoreflect.FileDescriptor, 0, len(entryFracs))
			for _, frac := range entryFracs {
				nd := g.Nodes[protogen.ScaleFrac(frac, len(g.Nodes))]
				p := nd.Path
				entryPaths = append(entryPaths, p)
				entries = append(entries, files[p])
			}

			closure := TopologicalClosure(entries, nil)
			seen := make(map[string]bool, len(closure))
			gotClosure := make([]string, len(closure))
			for i, fd := range closure {
				if fd.IsPlaceholder() {
					rt.Fatalf("TopologicalClosure emitted placeholder %q", fd.Path())
				}
				if seen[fd.Path()] {
					rt.Fatalf("TopologicalClosure emitted duplicate %q", fd.Path())
				}
				seen[fd.Path()] = true
				gotClosure[i] = fd.Path()
			}
			if !oracle.HasCycle {
				if err := oracle.ValidatePostOrder(entryPaths, gotClosure); err != nil {
					rt.Fatalf("acyclic instance post-order violation: %v", err)
				}
			} else {
				slices.Sort(gotClosure)
				wantReach := oracle.ReachableClosure(entryPaths)
				if !slices.Equal(gotClosure, wantReach) {
					rt.Fatalf("cyclic TopologicalClosure set = %v, want %v", gotClosure, wantReach)
				}
			}

			for _, nd := range g.Nodes {
				f := files[nd.Path]
				regImps := make([]protoreflect.FileImport, 0, f.Imports().Len())
				for i := 0; i < f.Imports().Len(); i++ {
					regImps = append(regImps, f.Imports().Get(i))
				}
				optImps := make([]protoreflect.FileImport, 0, f.OptionImports().Len())
				for i := 0; i < f.OptionImports().Len(); i++ {
					optImps = append(optImps, f.OptionImports().Get(i))
				}
				vis := VisibleImportedFiles(regImps, optImps)
				seenVis := make(map[string]bool, len(vis))
				gotVis := make([]string, len(vis))
				for i, vfd := range vis {
					if vfd.IsPlaceholder() {
						rt.Fatalf("%s: VisibleImportedFiles emitted placeholder %q", nd.Path, vfd.Path())
					}
					if seenVis[vfd.Path()] {
						rt.Fatalf("%s: VisibleImportedFiles emitted duplicate %q", nd.Path, vfd.Path())
					}
					seenVis[vfd.Path()] = true
					gotVis[i] = vfd.Path()
				}
				slices.Sort(gotVis)
				wantVis := oracle.VisibleImports(nd.Path)
				if !slices.Equal(gotVis, wantVis) {
					rt.Fatalf("%s: VisibleImportedFiles = %v, want %v", nd.Path, gotVis, wantVis)
				}
			}
		})
	})
}
