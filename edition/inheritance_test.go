package edition

import (
	"bytes"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"pgregory.net/rapid"
)

func TestPreOrderFeatureInheritanceAndUnknownEnumRejection(t *testing.T) {
	t.Parallel()

	res, err := NewDefaultResolver(Edition2026)
	if err != nil {
		t.Fatalf("NewDefaultResolver(2026) error: %v", err)
	}

	// File overrides field_presence = IMPLICIT; Oneof overrides field_presence = EXPLICIT
	// and utf8_validation = NONE; Field overrides repeated_field_encoding = EXPANDED.
	fileAuthored := &descriptorpb.FeatureSet{
		FieldPresence: descriptorpb.FeatureSet_IMPLICIT.Enum(),
	}
	fileResolved, err := res.Merge(nil, fileAuthored)
	if err != nil {
		t.Fatalf("file Merge error: %v", err)
	}
	if HasExplicitPresence(fileResolved) {
		t.Fatalf("fileResolved should have IMPLICIT presence")
	}
	if EffectiveProtoLimits(fileResolved) != ProtoLimits2026 {
		t.Fatalf("fileResolved should inherit PROTO_LIMITS2026")
	}

	msgResolved, err := res.Merge(fileResolved, nil)
	if err != nil {
		t.Fatalf("msg Merge error: %v", err)
	}
	oneofAuthored := &descriptorpb.FeatureSet{
		FieldPresence:  descriptorpb.FeatureSet_EXPLICIT.Enum(),
		Utf8Validation: descriptorpb.FeatureSet_NONE.Enum(),
	}
	oneofResolved, err := res.Merge(msgResolved, oneofAuthored)
	if err != nil {
		t.Fatalf("oneof Merge error: %v", err)
	}
	fieldAuthored := &descriptorpb.FeatureSet{
		RepeatedFieldEncoding: descriptorpb.FeatureSet_EXPANDED.Enum(),
	}
	fieldResolved, err := res.Merge(oneofResolved, fieldAuthored)
	if err != nil {
		t.Fatalf("field Merge error: %v", err)
	}
	if !HasExplicitPresence(fieldResolved) || EnforcesUTF8(fieldResolved) || IsPackedEncoding(fieldResolved) {
		t.Fatalf("unexpected fieldResolved inheritance: %v", fieldResolved)
	}

	// Reject *_UNKNOWN (0) on all 9 core FeatureSet enum fields!
	unknownMutations := []struct {
		name   string
		mutate func(*descriptorpb.FeatureSet)
		substr string
	}{
		{"field_presence", func(f *descriptorpb.FeatureSet) {
			f.FieldPresence = descriptorpb.FeatureSet_FIELD_PRESENCE_UNKNOWN.Enum()
		}, "FIELD_PRESENCE_UNKNOWN"},
		{"enum_type", func(f *descriptorpb.FeatureSet) { f.EnumType = descriptorpb.FeatureSet_ENUM_TYPE_UNKNOWN.Enum() }, "ENUM_TYPE_UNKNOWN"},
		{"repeated_field_encoding", func(f *descriptorpb.FeatureSet) {
			f.RepeatedFieldEncoding = descriptorpb.FeatureSet_REPEATED_FIELD_ENCODING_UNKNOWN.Enum()
		}, "REPEATED_FIELD_ENCODING_UNKNOWN"},
		{"utf8_validation", func(f *descriptorpb.FeatureSet) {
			f.Utf8Validation = descriptorpb.FeatureSet_UTF8_VALIDATION_UNKNOWN.Enum()
		}, "UTF8_VALIDATION_UNKNOWN"},
		{"message_encoding", func(f *descriptorpb.FeatureSet) {
			f.MessageEncoding = descriptorpb.FeatureSet_MESSAGE_ENCODING_UNKNOWN.Enum()
		}, "MESSAGE_ENCODING_UNKNOWN"},
		{"json_format", func(f *descriptorpb.FeatureSet) { f.JsonFormat = descriptorpb.FeatureSet_JSON_FORMAT_UNKNOWN.Enum() }, "JSON_FORMAT_UNKNOWN"},
		{"enforce_naming_style", func(f *descriptorpb.FeatureSet) {
			f.EnforceNamingStyle = descriptorpb.FeatureSet_ENFORCE_NAMING_STYLE_UNKNOWN.Enum()
		}, "ENFORCE_NAMING_STYLE_UNKNOWN"},
		{"default_symbol_visibility", func(f *descriptorpb.FeatureSet) {
			f.DefaultSymbolVisibility = descriptorpb.FeatureSet_VisibilityFeature_DEFAULT_SYMBOL_VISIBILITY_UNKNOWN.Enum()
		}, "DEFAULT_SYMBOL_VISIBILITY_UNKNOWN"},
		{"enforce_proto_limits", func(f *descriptorpb.FeatureSet) { SetEnforceProtoLimits(f, ProtoLimitsUnknown) }, "PROTO_LIMITS_UNKNOWN"},
	}
	for _, tc := range unknownMutations {
		badChild := &descriptorpb.FeatureSet{}
		tc.mutate(badChild)
		_, err := res.Merge(fileResolved, badChild)
		if err == nil || !strings.Contains(err.Error(), tc.substr) {
			t.Errorf("%s: Merge with 0 = %v, want error containing %q", tc.name, err, tc.substr)
		}
	}

	// Extension feature 0 (*_UNKNOWN) IS allowed during feature merging!
	extZero := &descriptorpb.FeatureSet{}
	SetCppStringType(extZero, CppStringTypeUnknown)
	mergedExtZero, err := res.Merge(fileResolved, extZero)
	if err != nil {
		t.Fatalf("Merge with extension enum 0 failed: %v", err)
	}
	if got, ok := GetCppStringType(mergedExtZero); !ok || got != CppStringTypeUnknown {
		t.Fatalf("GetCppStringType after override to 0 = (%v, %v), want (0, true)", got, ok)
	}
}

func TestLegacyFieldFeatureSynthesis(t *testing.T) {
	t.Parallel()

	// Proto2 required + group + packed=true + ctype=CORD
	p2Req := &descriptorpb.FieldDescriptorProto{
		Label: descriptorpb.FieldDescriptorProto_LABEL_REQUIRED.Enum(),
		Type:  descriptorpb.FieldDescriptorProto_TYPE_GROUP.Enum(),
		Options: &descriptorpb.FieldOptions{
			Packed: proto.Bool(true),
			Ctype:  descriptorpb.FieldOptions_CORD.Enum(),
		},
	}
	authored := &descriptorpb.FeatureSet{}
	syn := SynthesizeFieldFeatures(Proto2, p2Req, authored)
	if proto.Size(authored) != 0 {
		t.Fatalf("SynthesizeFieldFeatures mutated caller's authored FeatureSet")
	}
	if !IsLegacyRequired(syn) || !IsDelimitedEncoding(syn) || !IsPackedEncoding(syn) {
		t.Fatalf("Proto2 synthesis incomplete: %v", syn)
	}
	if got, ok := GetCppStringType(syn); !ok || got != CppStringTypeCord {
		t.Fatalf("Proto2 ctype=CORD synthesis = (%v, %v), want (CORD, true)", got, ok)
	}

	// Proto3 packed=false synthesizes EXPANDED.
	p3Unpacked := &descriptorpb.FieldDescriptorProto{
		Label:   descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
		Type:    descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
		Options: &descriptorpb.FieldOptions{Packed: proto.Bool(false)},
	}
	p3Syn := SynthesizeFieldFeatures(Proto3, p3Unpacked, nil)
	if p3Syn.GetRepeatedFieldEncoding() != descriptorpb.FeatureSet_EXPANDED {
		t.Fatalf("Proto3 [packed=false] synthesis = %v, want EXPANDED", p3Syn.GetRepeatedFieldEncoding())
	}

	// Edition 2023 ctype=CORD synthesizes CORD only when (pb.cpp).string_type is unset!
	e2023Explicit := &descriptorpb.FeatureSet{}
	SetCppStringType(e2023Explicit, CppStringTypeView)
	e2023CordField := &descriptorpb.FieldDescriptorProto{
		Options: &descriptorpb.FieldOptions{Ctype: descriptorpb.FieldOptions_CORD.Enum()},
	}
	e2023Kept := SynthesizeFieldFeatures(Edition2023, e2023CordField, e2023Explicit)
	if got, _ := GetCppStringType(e2023Kept); got != CppStringTypeView {
		t.Fatalf("Edition 2023 explicit (pb.cpp).string_type=VIEW overwritten by ctype=CORD: got %v", got)
	}
	e2023Synth := SynthesizeFieldFeatures(Edition2023, e2023CordField, nil)
	if got, _ := GetCppStringType(e2023Synth); got != CppStringTypeCord {
		t.Fatalf("Edition 2023 ctype=CORD did not synthesize CORD: got %v", got)
	}
}

func TestFeatureInheritanceAssociativityRapid(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		ed := rapid.SampledFrom([]Edition{Proto2, Proto3, Edition2023, Edition2024, Edition2026}).Draw(rt, "edition")
		res, err := NewDefaultResolver(ed)
		if err != nil {
			rt.Fatal(err)
		}
		drawOverride := func(label string) *descriptorpb.FeatureSet {
			fs := &descriptorpb.FeatureSet{}
			if rapid.Bool().Draw(rt, label+"_fp") {
				fs.FieldPresence = rapid.SampledFrom([]descriptorpb.FeatureSet_FieldPresence{
					descriptorpb.FeatureSet_EXPLICIT,
					descriptorpb.FeatureSet_IMPLICIT,
					descriptorpb.FeatureSet_LEGACY_REQUIRED,
				}).Draw(rt, label+"_fpv").Enum()
			}
			if rapid.Bool().Draw(rt, label+"_lim") {
				SetEnforceProtoLimits(fs, rapid.SampledFrom([]EnforceProtoLimits{
					LegacyNoExplicitLimits,
					ProtoLimits2026,
				}).Draw(rt, label+"_limv"))
			}
			if rapid.Bool().Draw(rt, label+"_cpp") {
				SetCppStringType(fs, rapid.SampledFrom([]CppStringType{
					CppStringTypeView,
					CppStringTypeCord,
					CppStringTypeString,
				}).Draw(rt, label+"_cppv"))
			}
			return fs
		}

		fileAuth := drawOverride("file")
		msgAuth := drawOverride("msg")
		fieldAuth := drawOverride("field")

		fileRes, err := res.Merge(nil, fileAuth)
		if err != nil {
			rt.Fatal(err)
		}
		msgRes, err := res.Merge(fileRes, msgAuth)
		if err != nil {
			rt.Fatal(err)
		}
		fieldRes, err := res.Merge(msgRes, fieldAuth)
		if err != nil {
			rt.Fatal(err)
		}

		// Re-merging fieldRes with an empty child must be idempotent and wire-size stable!
		idempotentRes, err := res.Merge(fieldRes, nil)
		if err != nil {
			rt.Fatal(err)
		}
		w1, err := proto.MarshalOptions{Deterministic: true}.Marshal(fieldRes)
		if err != nil {
			rt.Fatal(err)
		}
		w2, err := proto.MarshalOptions{Deterministic: true}.Marshal(idempotentRes)
		if err != nil {
			rt.Fatal(err)
		}
		if string(w1) != string(w2) {
			rt.Fatalf("Merge idempotence wire mismatch: len %d vs %d", len(w1), len(w2))
		}
	})

	// Verify non-varint subfields inside an ad-hoc FeatureSet extension survive Resolver.Merge!
	res2026, err := NewDefaultResolver(Edition2026)
	if err != nil {
		t.Fatal(err)
	}
	adHoc := &descriptorpb.FeatureSet{}
	// Tag 9995 (BytesType): payload has string field 1 = "abc" (0x0a 0x03 'a' 'b' 'c').
	adHoc.ProtoReflect().SetUnknown([]byte{0xda, 0xf0, 0x04, 0x05, 0x0a, 0x03, 'a', 'b', 'c'})
	mergedAdHoc, err := res2026.Merge(nil, adHoc)
	if err != nil {
		t.Fatalf("Merge(adHoc) error: %v", err)
	}
	if !strings.Contains(string(mergedAdHoc.ProtoReflect().GetUnknown()), "abc") {
		t.Fatalf("ad-hoc non-varint subfield inside FeatureSet extension was dropped during Merge")
	}
	if res2026.Edition() != Edition2026 {
		t.Fatalf("res2026.Edition() = %v, want %v", res2026.Edition(), Edition2026)
	}

	// Verify Merge handles a parent FeatureSet populated with a distinct ExtensionType
	// for built-in tag 1002 AND an extra custom extension with unsorted unknown varints!
	reg := new(protoregistry.Files)
	_ = reg.RegisterFile(descriptorpb.File_google_protobuf_descriptor_proto)
	altGoFD, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("alt_go_features.proto"),
		Package:    proto.String("pb"),
		Syntax:     proto.String("proto2"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("AltGoFeatures"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:   proto.String("legacy_unmarshal_json_enum"),
				Number: proto.Int32(1),
				Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
			}},
		}},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("go"),
				Number:   proto.Int32(1002),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".pb.AltGoFeatures"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
			{
				Name:     proto.String("custom_feat"),
				Number:   proto.Int32(5000),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".pb.AltGoFeatures"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
		},
	}, reg)
	if err != nil {
		t.Fatalf("NewFile(altGoFD): %v", err)
	}
	altGoExt := dynamicpb.NewExtensionType(altGoFD.Extensions().Get(0))
	altGoMsg := dynamicpb.NewMessage(altGoFD.Messages().Get(0))
	altGoMsg.Set(altGoFD.Messages().Get(0).Fields().Get(0), protoreflect.ValueOfBool(false))
	parentAlt := res2026.Baseline()
	parentAlt.ProtoReflect().Set(altGoExt.TypeDescriptor(), protoreflect.ValueOfMessage(altGoMsg))
	childCore := &descriptorpb.FeatureSet{FieldPresence: descriptorpb.FeatureSet_IMPLICIT.Enum()}
	gotAlt, err := res2026.Merge(parentAlt, childCore)
	if err != nil {
		t.Fatalf("Merge(parentAlt, childCore) panicked or failed: %v", err)
	}
	wantAlt, err := mergeFeatureSetsRaw(res2026.baseline, parentAlt, childCore)
	if err != nil {
		t.Fatalf("mergeFeatureSetsRaw(parentAlt): %v", err)
	}
	wGot, _ := proto.MarshalOptions{Deterministic: true}.Marshal(gotAlt)
	wWant, _ := proto.MarshalOptions{Deterministic: true}.Marshal(wantAlt)
	if !bytes.Equal(wGot, wWant) {
		t.Fatalf("Merge(parentAlt) wire mismatch vs mergeFeatureSetsRaw: got %x, want %x", wGot, wWant)
	}

	customExt := dynamicpb.NewExtensionType(altGoFD.Extensions().Get(1))
	customMsg := dynamicpb.NewMessage(altGoFD.Messages().Get(0))
	// Out-of-order unknown varint subfields inside custom extension (tag 3 = 1 then tag 2 = 1).
	customMsg.SetUnknown([]byte{0x18, 0x01, 0x10, 0x01})
	parentExtra := res2026.Baseline()
	parentExtra.ProtoReflect().Set(customExt.TypeDescriptor(), protoreflect.ValueOfMessage(customMsg))
	gotExtra, err := res2026.Merge(parentExtra, childCore)
	if err != nil {
		t.Fatalf("Merge(parentExtra, childCore): %v", err)
	}
	wantExtra, err := mergeFeatureSetsRaw(res2026.baseline, parentExtra, childCore)
	if err != nil {
		t.Fatalf("mergeFeatureSetsRaw(parentExtra): %v", err)
	}
	wGotExtra, _ := proto.MarshalOptions{Deterministic: true}.Marshal(gotExtra)
	wWantExtra, _ := proto.MarshalOptions{Deterministic: true}.Marshal(wantExtra)
	if !bytes.Equal(wGotExtra, wWantExtra) {
		t.Fatalf("Merge(parentExtra) wire mismatch vs mergeFeatureSetsRaw: got %x, want %x", wGotExtra, wWantExtra)
	}

	// Non-message FeatureSet extension must return an error in Merge and be safely
	// ignored in GetCppStringType / SetCppStringType rather than panicking.
	badFeatFD, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("bad_feat.proto"),
		Package:    proto.String("badfeat"),
		Syntax:     proto.String("proto2"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		Extension: []*descriptorpb.FieldDescriptorProto{{
			Name:     proto.String("cpp_scalar"),
			Number:   proto.Int32(int32(ExtNumberCpp)),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
			Extendee: proto.String(".google.protobuf.FeatureSet"),
		}},
	}, reg)
	if err != nil {
		t.Fatalf("NewFile(badFeatFD): %v", err)
	}
	scalarFeatExt := dynamicpb.NewExtensionType(badFeatFD.Extensions().Get(0))
	badFS := &descriptorpb.FeatureSet{}
	badFS.ProtoReflect().Set(scalarFeatExt.TypeDescriptor(), protoreflect.ValueOfInt32(1))
	if _, err := res2026.Merge(badFS, childCore); err == nil {
		t.Fatal("expected Merge to reject scalar FeatureSet extension without panicking")
	}
	if _, ok := GetCppStringType(badFS); ok {
		t.Fatal("expected GetCppStringType to ignore non-message extension and return ok=false")
	}
	SetCppStringType(badFS, CppStringTypeView)
}
