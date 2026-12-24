package edition

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"pgregory.net/rapid"
)

type featureShrinkCaptureTB struct {
	name   string
	failed bool
}

func (s *featureShrinkCaptureTB) Helper()               {}
func (s *featureShrinkCaptureTB) Name() string          { return s.name }
func (s *featureShrinkCaptureTB) Logf(string, ...any)   {}
func (s *featureShrinkCaptureTB) Log(...any)            {}
func (s *featureShrinkCaptureTB) Skipf(string, ...any)  {}
func (s *featureShrinkCaptureTB) Skip(...any)           {}
func (s *featureShrinkCaptureTB) SkipNow()              {}
func (s *featureShrinkCaptureTB) Errorf(string, ...any) { s.failed = true }
func (s *featureShrinkCaptureTB) Error(...any)          { s.failed = true }
func (s *featureShrinkCaptureTB) Fatalf(string, ...any) { s.failed = true }
func (s *featureShrinkCaptureTB) Fatal(...any)          { s.failed = true }
func (s *featureShrinkCaptureTB) FailNow()              { s.failed = true }
func (s *featureShrinkCaptureTB) Fail()                 { s.failed = true }
func (s *featureShrinkCaptureTB) Failed() bool          { return s.failed }

func TestPreOrderFeatureInheritanceAndUnknownEnumRejection(t *testing.T) {
	t.Parallel()

	res, err := NewDefaultResolver(Edition2026)
	if err != nil {
		t.Fatalf("NewDefaultResolver(2026) error: %v", err)
	}

	// File overrides field_presence = IMPLICIT, Oneof overrides field_presence = EXPLICIT
	// and utf8_validation = NONE, and Field overrides repeated_field_encoding = EXPANDED.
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

	// Reject *_UNKNOWN (0) on all 9 core FeatureSet enum fields.
	unknownMutations := []struct {
		name   string
		mutate func(*descriptorpb.FeatureSet)
	}{
		{"field_presence", func(f *descriptorpb.FeatureSet) {
			f.FieldPresence = descriptorpb.FeatureSet_FIELD_PRESENCE_UNKNOWN.Enum()
		}},
		{"enum_type", func(f *descriptorpb.FeatureSet) {
			f.EnumType = descriptorpb.FeatureSet_ENUM_TYPE_UNKNOWN.Enum()
		}},
		{"repeated_field_encoding", func(f *descriptorpb.FeatureSet) {
			f.RepeatedFieldEncoding = descriptorpb.FeatureSet_REPEATED_FIELD_ENCODING_UNKNOWN.Enum()
		}},
		{"utf8_validation", func(f *descriptorpb.FeatureSet) {
			f.Utf8Validation = descriptorpb.FeatureSet_UTF8_VALIDATION_UNKNOWN.Enum()
		}},
		{"message_encoding", func(f *descriptorpb.FeatureSet) {
			f.MessageEncoding = descriptorpb.FeatureSet_MESSAGE_ENCODING_UNKNOWN.Enum()
		}},
		{"json_format", func(f *descriptorpb.FeatureSet) {
			f.JsonFormat = descriptorpb.FeatureSet_JSON_FORMAT_UNKNOWN.Enum()
		}},
		{"enforce_naming_style", func(f *descriptorpb.FeatureSet) {
			f.EnforceNamingStyle = descriptorpb.FeatureSet_ENFORCE_NAMING_STYLE_UNKNOWN.Enum()
		}},
		{"default_symbol_visibility", func(f *descriptorpb.FeatureSet) {
			f.DefaultSymbolVisibility = descriptorpb.FeatureSet_VisibilityFeature_DEFAULT_SYMBOL_VISIBILITY_UNKNOWN.Enum()
		}},
		{"enforce_proto_limits", func(f *descriptorpb.FeatureSet) {
			SetEnforceProtoLimits(f, ProtoLimitsUnknown)
		}},
	}
	for _, tc := range unknownMutations {
		badChild := &descriptorpb.FeatureSet{}
		tc.mutate(badChild)
		_, err := res.Merge(fileResolved, badChild)
		if !errors.Is(err, ErrUnknownFeatureValue) {
			t.Errorf("%s: Merge with 0 = %v, want ErrUnknownFeatureValue", tc.name, err)
		}
		var edErr *Error
		if !errors.As(err, &edErr) || edErr.Field != tc.name {
			t.Errorf("%s: structured error = %+v, want Field=%q", tc.name, edErr, tc.name)
		}
	}

	// Extension feature 0 (*_UNKNOWN) remains valid during feature merging.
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

	// Edition 2023 ctype=CORD synthesizes CORD only when (pb.cpp).string_type is unset.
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

func optSampledFrom[T any](vals ...T) *rapid.Generator[*T] {
	choices := make([]*T, len(vals)+1)
	// choices[0] is nil so every field shrinks monotonically toward unset.
	for i := range vals {
		v := vals[i]
		choices[i+1] = &v
	}
	return rapid.SampledFrom(choices)
}

type featureGenHarness struct {
	gen           *rapid.Generator[*descriptorpb.FeatureSet]
	customExtDesc protoreflect.ExtensionDescriptor
	customExtType protoreflect.ExtensionType
	fullExtTypes  *protoregistry.Types
}

func newPartialFeatureSetHarness(t testing.TB) featureGenHarness {
	t.Helper()

	reg := new(protoregistry.Files)
	if err := reg.RegisterFile(descriptorpb.File_google_protobuf_descriptor_proto); err != nil {
		t.Fatalf("RegisterFile(descriptor.proto): %v", err)
	}
	customFD, err := protodesc.FileOptions{}.New(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/assoc_custom_features.proto"),
		Package:    proto.String("acme"),
		Syntax:     proto.String("proto2"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		Extension: []*descriptorpb.FieldDescriptorProto{{
			Name:     proto.String("custom"),
			Number:   proto.Int32(9995),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
			TypeName: proto.String(".acme.CustomFeatures"),
			Extendee: proto.String(".google.protobuf.FeatureSet"),
		}},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("CustomFeatures"),
			EnumType: []*descriptorpb.EnumDescriptorProto{{
				Name: proto.String("Mode"),
				Value: []*descriptorpb.EnumValueDescriptorProto{
					{Name: proto.String("MODE_UNKNOWN"), Number: proto.Int32(0)},
					{Name: proto.String("MODE_LEGACY"), Number: proto.Int32(1)},
					{Name: proto.String("MODE_MODERN"), Number: proto.Int32(2)},
				},
			}},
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
							EditionIntroduced: Edition2023.ToProto().Enum(),
						},
						EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
							{Edition: Legacy.ToProto().Enum(), Value: proto.String("false")},
							{Edition: Edition2026.ToProto().Enum(), Value: proto.String("true")},
						},
					},
				},
				{
					Name:     proto.String("mode"),
					Number:   proto.Int32(2),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(),
					TypeName: proto.String(".acme.CustomFeatures.Mode"),
					Options: &descriptorpb.FieldOptions{
						Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
						Targets:   []descriptorpb.FieldOptions_OptionTargetType{descriptorpb.FieldOptions_TARGET_TYPE_FILE},
						FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
							EditionIntroduced: Edition2024.ToProto().Enum(),
						},
						EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
							{Edition: Legacy.ToProto().Enum(), Value: proto.String("MODE_LEGACY")},
							{Edition: Edition2026.ToProto().Enum(), Value: proto.String("MODE_MODERN")},
						},
					},
				},
			},
		}},
	}, reg)
	if err != nil {
		t.Fatalf("protodesc.New(customFD): %v", err)
	}

	customExtDesc := customFD.Extensions().Get(0)
	customExtType := dynamicpb.NewExtensionType(customExtDesc)

	builtInRes := BuiltInExtensionResolver()
	cppXT, err := builtInRes.FindExtensionByNumber("google.protobuf.FeatureSet", ExtNumberCpp)
	if err != nil {
		t.Fatalf("FindExtensionByNumber(pb.cpp): %v", err)
	}
	javaXT, err := builtInRes.FindExtensionByNumber("google.protobuf.FeatureSet", ExtNumberJava)
	if err != nil {
		t.Fatalf("FindExtensionByNumber(pb.java): %v", err)
	}
	goXT, err := builtInRes.FindExtensionByNumber("google.protobuf.FeatureSet", ExtNumberGo)
	if err != nil {
		t.Fatalf("FindExtensionByNumber(pb.go): %v", err)
	}
	csXT, err := builtInRes.FindExtensionByNumber("google.protobuf.FeatureSet", ExtNumberCSharp)
	if err != nil {
		t.Fatalf("FindExtensionByNumber(pb.csharp): %v", err)
	}

	fullExtTypes := new(protoregistry.Types)
	for _, xt := range []protoreflect.ExtensionType{cppXT, javaXT, goXT, csXT, customExtType} {
		if err := fullExtTypes.RegisterExtension(xt); err != nil {
			t.Fatalf("RegisterExtension(%s): %v", xt.TypeDescriptor().FullName(), err)
		}
	}

	fpGen := optSampledFrom(
		descriptorpb.FeatureSet_EXPLICIT,
		descriptorpb.FeatureSet_IMPLICIT,
		descriptorpb.FeatureSet_LEGACY_REQUIRED,
	)
	etGen := optSampledFrom(
		descriptorpb.FeatureSet_OPEN,
		descriptorpb.FeatureSet_CLOSED,
	)
	rfeGen := optSampledFrom(
		descriptorpb.FeatureSet_PACKED,
		descriptorpb.FeatureSet_EXPANDED,
	)
	utf8Gen := optSampledFrom(
		descriptorpb.FeatureSet_VERIFY,
		descriptorpb.FeatureSet_NONE,
	)
	meGen := optSampledFrom(
		descriptorpb.FeatureSet_LENGTH_PREFIXED,
		descriptorpb.FeatureSet_DELIMITED,
	)
	jfGen := optSampledFrom(
		descriptorpb.FeatureSet_ALLOW,
		descriptorpb.FeatureSet_LEGACY_BEST_EFFORT,
	)
	nsGen := optSampledFrom(
		descriptorpb.FeatureSet_STYLE_LEGACY,
		descriptorpb.FeatureSet_STYLE2024,
		Style2026,
	)
	visGen := optSampledFrom(
		descriptorpb.FeatureSet_VisibilityFeature_EXPORT_ALL,
		descriptorpb.FeatureSet_VisibilityFeature_EXPORT_TOP_LEVEL,
		descriptorpb.FeatureSet_VisibilityFeature_LOCAL_ALL,
		descriptorpb.FeatureSet_VisibilityFeature_STRICT,
	)
	limGen := optSampledFrom(
		LegacyNoExplicitLimits,
		ProtoLimits2026,
	)

	boolOptGen := optSampledFrom(false, true)
	cppStrOptGen := optSampledFrom(
		CppStringTypeUnknown,
		CppStringTypeView,
		CppStringTypeCord,
		CppStringTypeString,
	)
	enum012OptGen := optSampledFrom[int32](0, 1, 2)
	enum0123OptGen := optSampledFrom[int32](0, 1, 2, 3)
	rawBoolOptGen := optSampledFrom[uint64](0, 1)
	rawModeOptGen := optSampledFrom[uint64](0, 1, 2)

	cppFields := cppXT.TypeDescriptor().Message().Fields()
	javaFields := javaXT.TypeDescriptor().Message().Fields()
	goFields := goXT.TypeDescriptor().Message().Fields()
	csFields := csXT.TypeDescriptor().Message().Fields()
	custFields := customExtType.TypeDescriptor().Message().Fields()

	drawCoreOnly := func(rt *rapid.T) *descriptorpb.FeatureSet {
		fp := fpGen.Draw(rt, "field_presence")
		et := etGen.Draw(rt, "enum_type")
		rfe := rfeGen.Draw(rt, "repeated_field_encoding")
		utf8 := utf8Gen.Draw(rt, "utf8_validation")
		me := meGen.Draw(rt, "message_encoding")
		jf := jfGen.Draw(rt, "json_format")
		ns := nsGen.Draw(rt, "enforce_naming_style")
		vis := visGen.Draw(rt, "default_symbol_visibility")
		lim := limGen.Draw(rt, "enforce_proto_limits")

		fs := &descriptorpb.FeatureSet{}
		if fp != nil {
			fs.FieldPresence = (*fp).Enum()
		}
		if et != nil {
			fs.EnumType = (*et).Enum()
		}
		if rfe != nil {
			fs.RepeatedFieldEncoding = (*rfe).Enum()
		}
		if utf8 != nil {
			fs.Utf8Validation = (*utf8).Enum()
		}
		if me != nil {
			fs.MessageEncoding = (*me).Enum()
		}
		if jf != nil {
			fs.JsonFormat = (*jf).Enum()
		}
		if ns != nil {
			fs.EnforceNamingStyle = (*ns).Enum()
		}
		if vis != nil {
			fs.DefaultSymbolVisibility = (*vis).Enum()
		}
		if lim != nil {
			SetEnforceProtoLimits(fs, *lim)
		}
		return fs
	}

	coreOnlyGen := rapid.Custom(drawCoreOnly)

	fullGen := rapid.Custom(func(rt *rapid.T) *descriptorpb.FeatureSet {
		// Draw every core, built-in language, and custom feature field unconditionally
		// with nil at index 0 so shrinking any field never shifts downstream draw slots.
		fs := drawCoreOnly(rt)

		cppClosed := boolOptGen.Draw(rt, "cpp_legacy_closed_enum")
		cppStr := cppStrOptGen.Draw(rt, "cpp_string_type")
		cppView := boolOptGen.Draw(rt, "cpp_enum_name_uses_string_view")

		javaClosed := boolOptGen.Draw(rt, "java_legacy_closed_enum")
		javaUtf8 := enum012OptGen.Draw(rt, "java_utf8_validation")
		javaLarge := boolOptGen.Draw(rt, "java_large_enum")

		goLegacy := boolOptGen.Draw(rt, "go_legacy_unmarshal_json_enum")
		goAPI := enum0123OptGen.Draw(rt, "go_api_level")
		goStrip := enum0123OptGen.Draw(rt, "go_strip_enum_prefix")

		csNullable := boolOptGen.Draw(rt, "csharp_nullable_reference_types")

		custStrict := boolOptGen.Draw(rt, "custom_strict_mode")
		custMode := enum012OptGen.Draw(rt, "custom_mode")

		rawFlag := rawBoolOptGen.Draw(rt, "raw_ext_flag")
		rawMode := rawModeOptGen.Draw(rt, "raw_ext_mode")

		m := fs.ProtoReflect()
		if cppClosed != nil || cppStr != nil || cppView != nil {
			sub := m.Mutable(cppXT.TypeDescriptor()).Message()
			if cppClosed != nil {
				sub.Set(cppFields.ByNumber(1), protoreflect.ValueOfBool(*cppClosed))
			}
			if cppStr != nil {
				sub.Set(cppFields.ByNumber(2), protoreflect.ValueOfEnum(protoreflect.EnumNumber(*cppStr)))
			}
			if cppView != nil {
				sub.Set(cppFields.ByNumber(3), protoreflect.ValueOfBool(*cppView))
			}
		}
		if javaClosed != nil || javaUtf8 != nil || javaLarge != nil {
			sub := m.Mutable(javaXT.TypeDescriptor()).Message()
			if javaClosed != nil {
				sub.Set(javaFields.ByNumber(1), protoreflect.ValueOfBool(*javaClosed))
			}
			if javaUtf8 != nil {
				sub.Set(javaFields.ByNumber(2), protoreflect.ValueOfEnum(protoreflect.EnumNumber(*javaUtf8)))
			}
			if javaLarge != nil {
				sub.Set(javaFields.ByNumber(3), protoreflect.ValueOfBool(*javaLarge))
			}
		}
		if goLegacy != nil || goAPI != nil || goStrip != nil {
			sub := m.Mutable(goXT.TypeDescriptor()).Message()
			if goLegacy != nil {
				sub.Set(goFields.ByNumber(1), protoreflect.ValueOfBool(*goLegacy))
			}
			if goAPI != nil {
				sub.Set(goFields.ByNumber(2), protoreflect.ValueOfEnum(protoreflect.EnumNumber(*goAPI)))
			}
			if goStrip != nil {
				sub.Set(goFields.ByNumber(3), protoreflect.ValueOfEnum(protoreflect.EnumNumber(*goStrip)))
			}
		}
		if csNullable != nil {
			sub := m.Mutable(csXT.TypeDescriptor()).Message()
			sub.Set(csFields.ByNumber(1), protoreflect.ValueOfBool(*csNullable))
		}
		if custStrict != nil || custMode != nil {
			sub := m.Mutable(customExtType.TypeDescriptor()).Message()
			if custStrict != nil {
				sub.Set(custFields.ByNumber(1), protoreflect.ValueOfBool(*custStrict))
			}
			if custMode != nil {
				sub.Set(custFields.ByNumber(2), protoreflect.ValueOfEnum(protoreflect.EnumNumber(*custMode)))
			}
		}
		if rawFlag != nil {
			setExtensionVarintField(fs, 9996, 1, *rawFlag)
		}
		if rawMode != nil {
			setExtensionVarintField(fs, 9996, 2, *rawMode)
		}
		return fs
	})

	emptyGen := rapid.Map(rapid.Just(0), func(int) *descriptorpb.FeatureSet {
		return &descriptorpb.FeatureSet{}
	})
	gen := rapid.OneOf(
		rapid.Just[*descriptorpb.FeatureSet](nil),
		emptyGen,
		coreOnlyGen,
		fullGen,
	)

	return featureGenHarness{
		gen:           gen,
		customExtDesc: customExtDesc,
		customExtType: customExtType,
		fullExtTypes:  fullExtTypes,
	}
}

func countSetFeatureLeaves(fs *descriptorpb.FeatureSet) int {
	if fs == nil {
		return 0
	}
	count := 0
	if fs.FieldPresence != nil {
		count++
	}
	if fs.EnumType != nil {
		count++
	}
	if fs.RepeatedFieldEncoding != nil {
		count++
	}
	if fs.Utf8Validation != nil {
		count++
	}
	if fs.MessageEncoding != nil {
		count++
	}
	if fs.JsonFormat != nil {
		count++
	}
	if fs.EnforceNamingStyle != nil {
		count++
	}
	if fs.DefaultSymbolVisibility != nil {
		count++
	}
	if _, ok := GetEnforceProtoLimits(fs); ok {
		count++
	}
	m := fs.ProtoReflect()
	m.Range(func(fd protoreflect.FieldDescriptor, val protoreflect.Value) bool {
		if fd.IsExtension() && fd.Kind() == protoreflect.MessageKind && !fd.IsList() {
			val.Message().Range(func(protoreflect.FieldDescriptor, protoreflect.Value) bool {
				count++
				return true
			})
		}
		return true
	})
	raw := m.GetUnknown()
	seenRawExts := make(map[protowire.Number]bool)
	for len(raw) > 0 {
		num, wtyp, tagLen := protowire.ConsumeTag(raw)
		if tagLen < 0 {
			break
		}
		valLen := protowire.ConsumeFieldValue(num, wtyp, raw[tagLen:])
		if valLen < 0 {
			break
		}
		if num >= 1000 && num <= 10000 && wtyp == protowire.BytesType && !seenRawExts[num] {
			seenRawExts[num] = true
			sub := extractUnknownExtSubfields(m.GetUnknown(), num)
			count += len(sub.fields)
		}
		raw = raw[tagLen+valLen:]
	}
	return count
}

func canonicalFeatureSetBytes(rt *rapid.T, fs *descriptorpb.FeatureSet, extRes protoregistry.ExtensionTypeResolver) []byte {
	rt.Helper()
	wire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(fs)
	if err != nil {
		rt.Fatalf("Marshal(FeatureSet): %v", err)
	}
	if extRes == nil {
		return wire
	}
	norm := &descriptorpb.FeatureSet{}
	if err := (proto.UnmarshalOptions{Resolver: extRes}).Unmarshal(wire, norm); err != nil {
		rt.Fatalf("Unmarshal(FeatureSet): %v", err)
	}
	normWire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(norm)
	if err != nil {
		rt.Fatalf("Marshal(normalized FeatureSet): %v", err)
	}
	return normWire
}

func TestFeatureInheritanceAssociativityRapid(t *testing.T) {
	t.Parallel()

	h := newPartialFeatureSetHarness(t)
	customDefs, err := CompileDefaults(DefaultCompileOptions(), h.customExtDesc)
	if err != nil {
		t.Fatalf("CompileDefaults(customExtDesc): %v", err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		ed := FromProto(protogen.EditionGen().Draw(rt, "edition"))
		useCustomDefs := rapid.Bool().Draw(rt, "use_custom_defs")
		a := h.gen.Draw(rt, "A")
		b := h.gen.Draw(rt, "B")
		c := h.gen.Draw(rt, "C")

		aOrig := canonicalFeatureSetBytes(rt, a, nil)
		bOrig := canonicalFeatureSetBytes(rt, b, nil)
		cOrig := canonicalFeatureSetBytes(rt, c, nil)

		// 1. Universal 3-operand partial FeatureSet associativity: (A ⊕ B) ⊕ C == A ⊕ (B ⊕ C) == A ⊕ B ⊕ C.
		ab, err := mergeFeatureSetsRaw(a, b)
		if err != nil {
			rt.Fatalf("mergeFeatureSetsRaw(A, B): %v", err)
		}
		lhs, err := mergeFeatureSetsRaw(ab, c)
		if err != nil {
			rt.Fatalf("mergeFeatureSetsRaw(A⊕B, C): %v", err)
		}
		bc, err := mergeFeatureSetsRaw(b, c)
		if err != nil {
			rt.Fatalf("mergeFeatureSetsRaw(B, C): %v", err)
		}
		rhs, err := mergeFeatureSetsRaw(a, bc)
		if err != nil {
			rt.Fatalf("mergeFeatureSetsRaw(A, B⊕C): %v", err)
		}
		flat, err := mergeFeatureSetsRaw(a, b, c)
		if err != nil {
			rt.Fatalf("mergeFeatureSetsRaw(A, B, C): %v", err)
		}

		wLHS := canonicalFeatureSetBytes(rt, lhs, nil)
		wRHS := canonicalFeatureSetBytes(rt, rhs, nil)
		wFlat := canonicalFeatureSetBytes(rt, flat, nil)
		if !bytes.Equal(wLHS, wRHS) {
			rt.Fatalf("partial FeatureSet associativity violated:\n(A⊕B)⊕C = %x\nA⊕(B⊕C) = %x", wLHS, wRHS)
		}
		if !bytes.Equal(wLHS, wFlat) {
			rt.Fatalf("partial FeatureSet 3-way merge mismatch:\n(A⊕B)⊕C = %x\nA⊕B⊕C   = %x", wLHS, wFlat)
		}

		// 2. Universal left and right empty-override identity: ∅ ⊕ A == A == A ⊕ ∅.
		emptyFS := &descriptorpb.FeatureSet{}
		for _, idCase := range []struct {
			name string
			left *descriptorpb.FeatureSet
			rght *descriptorpb.FeatureSet
		}{
			{"nil_left", nil, a},
			{"empty_left", emptyFS, a},
			{"nil_right", a, nil},
			{"empty_right", a, emptyFS},
		} {
			gotID, idErr := mergeFeatureSetsRaw(idCase.left, idCase.rght)
			if idErr != nil {
				rt.Fatalf("%s error: %v", idCase.name, idErr)
			}
			wID := canonicalFeatureSetBytes(rt, gotID, nil)
			if !bytes.Equal(wID, aOrig) {
				rt.Fatalf("%s identity violated:\ngot  = %x\nwant = %x", idCase.name, wID, aOrig)
			}
		}

		// 3. Exported Resolver.Merge associativity, left/right empty-override identity, and immutability.
		var res *Resolver
		if useCustomDefs {
			res, err = NewResolver(ed, customDefs)
		} else {
			res, err = NewDefaultResolver(ed)
		}
		if err != nil {
			rt.Fatalf("NewResolver(%v): %v", ed, err)
		}

		resA, err := res.Merge(nil, a)
		if err != nil {
			rt.Fatalf("res.Merge(nil, A): %v", err)
		}
		resDirectAB, err := res.Merge(a, b)
		if err != nil {
			rt.Fatalf("res.Merge(A, B): %v", err)
		}
		resAB, err := res.Merge(resA, b)
		if err != nil {
			rt.Fatalf("res.Merge(resA, B): %v", err)
		}
		if !bytes.Equal(
			canonicalFeatureSetBytes(rt, resDirectAB, h.fullExtTypes),
			canonicalFeatureSetBytes(rt, resAB, h.fullExtTypes),
		) {
			rt.Fatalf("Resolver.Merge(A, B) != Resolver.Merge(Resolver.Merge(nil, A), B)")
		}
		resABC, err := res.Merge(resAB, c)
		if err != nil {
			rt.Fatalf("res.Merge(resAB, C): %v", err)
		}
		resA_BC, err := res.Merge(resA, bc)
		if err != nil {
			rt.Fatalf("res.Merge(resA, B⊕C): %v", err)
		}
		res_ABC, err := res.Merge(nil, lhs)
		if err != nil {
			rt.Fatalf("res.Merge(nil, (A⊕B)⊕C): %v", err)
		}

		wResABC := canonicalFeatureSetBytes(rt, resABC, h.fullExtTypes)
		wResA_BC := canonicalFeatureSetBytes(rt, resA_BC, h.fullExtTypes)
		wRes_ABC := canonicalFeatureSetBytes(rt, res_ABC, h.fullExtTypes)
		if !bytes.Equal(wResABC, wResA_BC) {
			rt.Fatalf("Resolver.Merge associativity ((B0⊕A)⊕B)⊕C != (B0⊕A)⊕(B⊕C):\ngot  = %x\nwant = %x", wResABC, wResA_BC)
		}
		if !bytes.Equal(wResABC, wRes_ABC) {
			rt.Fatalf("Resolver.Merge associativity ((B0⊕A)⊕B)⊕C != B0⊕((A⊕B)⊕C):\ngot  = %x\nwant = %x", wResABC, wRes_ABC)
		}

		// Right empty-override identity on resolved FeatureSet: res.Merge(resABC, ∅) == resABC.
		rightNil, err := res.Merge(resABC, nil)
		if err != nil {
			rt.Fatalf("res.Merge(resABC, nil): %v", err)
		}
		rightEmpty, err := res.Merge(resABC, emptyFS)
		if err != nil {
			rt.Fatalf("res.Merge(resABC, empty): %v", err)
		}
		if !bytes.Equal(canonicalFeatureSetBytes(rt, rightNil, h.fullExtTypes), wResABC) ||
			!bytes.Equal(canonicalFeatureSetBytes(rt, rightEmpty, h.fullExtTypes), wResABC) {
			rt.Fatalf("Resolver.Merge right empty-override identity violated")
		}

		// Left baseline identity: res.Merge(res.Baseline(), A) == res.Merge(nil, A).
		leftBase, err := res.Merge(res.Baseline(), a)
		if err != nil {
			rt.Fatalf("res.Merge(Baseline, A): %v", err)
		}
		if !bytes.Equal(canonicalFeatureSetBytes(rt, leftBase, h.fullExtTypes), canonicalFeatureSetBytes(rt, resA, h.fullExtTypes)) {
			rt.Fatalf("Resolver.Merge left baseline identity violated")
		}

		// Operands A, B, and C must never be mutated in-place.
		if !bytes.Equal(canonicalFeatureSetBytes(rt, a, nil), aOrig) ||
			!bytes.Equal(canonicalFeatureSetBytes(rt, b, nil), bOrig) ||
			!bytes.Equal(canonicalFeatureSetBytes(rt, c, nil), cOrig) {
			rt.Fatalf("FeatureSet merge mutated caller operand")
		}
	})

	// Verify Merge(nil, nil) equals Baseline() and returns an isolated clone.
	res2026, err := NewDefaultResolver(Edition2026)
	if err != nil {
		t.Fatal(err)
	}
	wantBase2026 := res2026.Baseline()
	gotNilNil, err := res2026.Merge(nil, nil)
	if err != nil {
		t.Fatalf("Merge(nil, nil) error: %v", err)
	}
	if !proto.Equal(gotNilNil, wantBase2026) {
		t.Fatalf("Merge(nil, nil) = %v, want equal to Baseline() %v", gotNilNil, wantBase2026)
	}
	gotNilNil.FieldPresence = descriptorpb.FeatureSet_LEGACY_REQUIRED.Enum()
	SetCppStringType(gotNilNil, CppStringTypeCord)
	gotNilNilAfterMut, err := res2026.Merge(nil, nil)
	if err != nil {
		t.Fatalf("second Merge(nil, nil) error: %v", err)
	}
	if !proto.Equal(gotNilNilAfterMut, wantBase2026) {
		t.Fatalf("Merge(nil, nil) leaked caller mutation into Resolver baseline: got %v, want %v", gotNilNilAfterMut, wantBase2026)
	}

	// Verify non-varint subfields inside an ad-hoc FeatureSet extension survive Resolver.Merge.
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
	// for built-in tag 1002 and an extra custom extension with unsorted unknown varints.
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

	// Non-message FeatureSet extension must return ErrInvalidFeatureSchema in Merge and be safely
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
	_, scalarMergeErr := res2026.Merge(badFS, childCore)
	if !errors.Is(scalarMergeErr, ErrInvalidFeatureSchema) {
		t.Fatalf("expected Merge to reject scalar FeatureSet extension with ErrInvalidFeatureSchema: %v", scalarMergeErr)
	}
	var scalarEdErr *Error
	if !errors.As(scalarMergeErr, &scalarEdErr) || scalarEdErr.Symbol != "badfeat.cpp_scalar" {
		t.Fatalf("structured error on scalar FeatureSet extension = %+v", scalarEdErr)
	}
	if _, ok := GetCppStringType(badFS); ok {
		t.Fatal("expected GetCppStringType to ignore non-message extension and return ok=false")
	}
	SetCppStringType(badFS, CppStringTypeView)
}

func TestFeatureInheritanceShrinksToSingleField(t *testing.T) {
	t.Chdir(t.TempDir())

	h := newPartialFeatureSetHarness(t)
	custXTDesc := h.customExtType.TypeDescriptor()
	modeFD := custXTDesc.Message().Fields().ByName("mode")

	var shrunkFS *descriptorpb.FeatureSet
	capTB := &featureShrinkCaptureTB{name: "TestFeatureSetShrink"}

	rapid.Check(capTB, func(rt *rapid.T) {
		fs := h.gen.Draw(rt, "fs")
		shrunkFS = fs

		if fs != nil {
			m := fs.ProtoReflect()
			if m.Has(custXTDesc) {
				sub := m.Get(custXTDesc).Message()
				if sub.Has(modeFD) && sub.Get(modeFD).Enum() == 2 {
					rt.Fatalf("deliberate failure when custom.mode == MODE_MODERN")
				}
			}
		}
	})

	if !capTB.Failed() {
		t.Fatalf("expected deliberate custom.mode failure")
	}
	if got := countSetFeatureLeaves(shrunkFS); got != 1 {
		t.Fatalf("shrunk FeatureSet retained %d set fields, want minimal 1-field FeatureSet: %v", got, shrunkFS)
	}

	t.Run("multi_field_reachability_shrinks_to_five_leaves", func(t *testing.T) {
		var shrunkMulti *descriptorpb.FeatureSet
		capMulti := &featureShrinkCaptureTB{name: "TestFeatureSetMultiLeafShrink"}
		rapid.Check(capMulti, func(rt *rapid.T) {
			fs := h.gen.Draw(rt, "fs")
			if countSetFeatureLeaves(fs) >= 5 {
				shrunkMulti = fs
				rt.Fatalf("deliberate failure when >= 5 feature leaves are set")
			}
		})
		if !capMulti.Failed() || shrunkMulti == nil {
			t.Fatalf("expected FeatureSet generator to reach >= 5 set leaves")
		}
		if got := countSetFeatureLeaves(shrunkMulti); got != 5 {
			t.Fatalf("shrunk multi-leaf FeatureSet has %d leaves, want exact boundary 5", got)
		}
	})
}
