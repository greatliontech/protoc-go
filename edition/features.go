package edition

import (
	"fmt"
	"math"
	"sync"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

// Style2026 is the Edition 2026 value of google.protobuf.FeatureSet.EnforceNamingStyle (3).
const Style2026 = descriptorpb.FeatureSet_EnforceNamingStyle(3)

// EnforceProtoLimits mirrors google.protobuf.FeatureSet.ProtoLimitsFeature.EnforceProtoLimits
// (field 9 on google.protobuf.FeatureSet).
type EnforceProtoLimits int32

const (
	ProtoLimitsUnknown        EnforceProtoLimits = 0
	LegacyNoExplicitLimits    EnforceProtoLimits = 1
	ProtoLimits2026           EnforceProtoLimits = 2
	enforceProtoLimitsFieldNo protowire.Number   = 9
)

// Standard FeatureSet extension field numbers.
const (
	ExtNumberCpp    protowire.Number = 1000
	ExtNumberJava   protowire.Number = 1001
	ExtNumberGo     protowire.Number = 1002
	ExtNumberCSharp protowire.Number = 1004
)

// IsBuiltInFeatureSchemaFile reports whether path is one of the five standard
// google/protobuf/*.proto files whose FeatureSet definitions are compiled into
// DefaultFeatureSetDefaults().
func IsBuiltInFeatureSchemaFile(path string) bool {
	switch path {
	case "google/protobuf/descriptor.proto",
		"google/protobuf/cpp_features.proto",
		"google/protobuf/java_features.proto",
		"google/protobuf/go_features.proto",
		"google/protobuf/c_sharp_features.proto":
		return true
	default:
		return false
	}
}

// CppStringType mirrors pb.CppFeatures.StringType (field 2 on extension 1000).
type CppStringType int32

const (
	CppStringTypeUnknown CppStringType = 0
	CppStringTypeView    CppStringType = 1
	CppStringTypeCord    CppStringType = 2
	CppStringTypeString  CppStringType = 3
)

// GetEnforceProtoLimits reads field 9 (enforce_proto_limits) from fs, reporting
// whether it was explicitly present.
func GetEnforceProtoLimits(fs *descriptorpb.FeatureSet) (EnforceProtoLimits, bool) {
	if fs == nil {
		return ProtoLimitsUnknown, false
	}
	m := fs.ProtoReflect()
	if fd := m.Descriptor().Fields().ByNumber(enforceProtoLimitsFieldNo); fd != nil {
		if !m.Has(fd) {
			return ProtoLimitsUnknown, false
		}
		return EnforceProtoLimits(m.Get(fd).Enum()), true
	}
	raw := m.GetUnknown()
	var found bool
	var last EnforceProtoLimits
	for len(raw) > 0 {
		num, wtyp, tagLen := protowire.ConsumeTag(raw)
		if tagLen < 0 {
			break
		}
		raw = raw[tagLen:]
		if num == enforceProtoLimitsFieldNo && wtyp == protowire.VarintType {
			v, n := protowire.ConsumeVarint(raw)
			if n < 0 {
				break
			}
			raw = raw[n:]
			sv := int64(v)
			if sv < math.MinInt32 || sv > math.MaxInt32 {
				last = EnforceProtoLimits(-1)
			} else {
				last = EnforceProtoLimits(int32(sv))
			}
			found = true
			continue
		}
		valLen := protowire.ConsumeFieldValue(num, wtyp, raw)
		if valLen < 0 {
			break
		}
		raw = raw[valLen:]
	}
	return last, found
}

// SetEnforceProtoLimits sets field 9 (enforce_proto_limits) on fs, replacing any
// prior occurrence while preserving all other fields and extensions.
func SetEnforceProtoLimits(fs *descriptorpb.FeatureSet, v EnforceProtoLimits) {
	if fs == nil {
		return
	}
	m := fs.ProtoReflect()
	if fd := m.Descriptor().Fields().ByNumber(enforceProtoLimitsFieldNo); fd != nil {
		m.Set(fd, protoreflect.ValueOfEnum(protoreflect.EnumNumber(v)))
		return
	}
	filtered := stripUnknownField(m.GetUnknown(), enforceProtoLimitsFieldNo)
	filtered = protowire.AppendTag(filtered, enforceProtoLimitsFieldNo, protowire.VarintType)
	filtered = protowire.AppendVarint(filtered, uint64(int64(int32(v))))
	m.SetUnknown(filtered)
}

// ClearEnforceProtoLimits clears field 9 (enforce_proto_limits) from fs.
func ClearEnforceProtoLimits(fs *descriptorpb.FeatureSet) {
	if fs == nil {
		return
	}
	m := fs.ProtoReflect()
	if fd := m.Descriptor().Fields().ByNumber(enforceProtoLimitsFieldNo); fd != nil {
		m.Clear(fd)
		return
	}
	m.SetUnknown(stripUnknownField(m.GetUnknown(), enforceProtoLimitsFieldNo))
}

func stripUnknownField(raw protoreflect.RawFields, target protowire.Number) protoreflect.RawFields {
	if len(raw) == 0 {
		return nil
	}
	out := make([]byte, 0, len(raw))
	for len(raw) > 0 {
		num, wtyp, tagLen := protowire.ConsumeTag(raw)
		if tagLen < 0 {
			out = append(out, raw...)
			break
		}
		valLen := protowire.ConsumeFieldValue(num, wtyp, raw[tagLen:])
		if valLen < 0 {
			out = append(out, raw...)
			break
		}
		if num != target {
			out = append(out, raw[:tagLen+valLen]...)
		}
		raw = raw[tagLen+valLen:]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// GetCppStringType reads (pb.cpp).string_type (extension 1000, field 2) from fs,
// reporting whether string_type was explicitly present on fs.
func GetCppStringType(fs *descriptorpb.FeatureSet) (CppStringType, bool) {
	val, ok := getExtensionVarintField(fs, ExtNumberCpp, 2)
	if !ok {
		return CppStringTypeUnknown, false
	}
	return CppStringType(int32(val)), true
}

// SetCppStringType sets (pb.cpp).string_type (extension 1000, field 2) on fs,
// preserving any sibling fields on (pb.cpp).
func SetCppStringType(fs *descriptorpb.FeatureSet, v CppStringType) {
	setExtensionVarintField(fs, ExtNumberCpp, 2, uint64(int64(int32(v))))
}

func getExtensionVarintField(fs *descriptorpb.FeatureSet, extNum, fieldNum protowire.Number) (uint64, bool) {
	if fs == nil {
		return 0, false
	}
	m := fs.ProtoReflect()
	var foundKnown bool
	var knownVal uint64
	m.Range(func(fd protoreflect.FieldDescriptor, val protoreflect.Value) bool {
		if !fd.IsExtension() || fd.Number() != extNum {
			return true
		}
		if fd.Kind() != protoreflect.MessageKind || fd.IsList() || fd.IsMap() {
			return true
		}
		sub := val.Message()
		sfd := sub.Descriptor().Fields().ByNumber(fieldNum)
		if sfd != nil && sub.Has(sfd) {
			switch sfd.Kind() {
			case protoreflect.BoolKind:
				if sub.Get(sfd).Bool() {
					knownVal = 1
				}
			case protoreflect.EnumKind:
				knownVal = uint64(int64(int32(sub.Get(sfd).Enum())))
			}
			foundKnown = true
		}
		return false
	})
	if foundKnown {
		return knownVal, true
	}

	raw := m.GetUnknown()
	var found bool
	var out uint64
	for len(raw) > 0 {
		num, wtyp, tagLen := protowire.ConsumeTag(raw)
		if tagLen < 0 {
			break
		}
		raw = raw[tagLen:]
		if num == extNum && wtyp == protowire.BytesType {
			sub, n := protowire.ConsumeBytes(raw)
			if n < 0 {
				break
			}
			raw = raw[n:]
			for len(sub) > 0 {
				snum, swtyp, stagLen := protowire.ConsumeTag(sub)
				if stagLen < 0 {
					break
				}
				sub = sub[stagLen:]
				if snum == fieldNum && swtyp == protowire.VarintType {
					v, vn := protowire.ConsumeVarint(sub)
					if vn < 0 {
						break
					}
					sub = sub[vn:]
					out = v
					found = true
					continue
				}
				svalLen := protowire.ConsumeFieldValue(snum, swtyp, sub)
				if svalLen < 0 {
					break
				}
				sub = sub[svalLen:]
			}
			continue
		}
		valLen := protowire.ConsumeFieldValue(num, wtyp, raw)
		if valLen < 0 {
			break
		}
		raw = raw[valLen:]
	}
	return out, found
}

func setExtensionVarintField(fs *descriptorpb.FeatureSet, extNum, fieldNum protowire.Number, val uint64) {
	if fs == nil {
		return
	}
	m := fs.ProtoReflect()
	var updatedKnown bool
	m.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		if !fd.IsExtension() || fd.Number() != extNum {
			return true
		}
		if fd.Kind() != protoreflect.MessageKind || fd.IsList() || fd.IsMap() {
			return true
		}
		sub := m.Mutable(fd).Message()
		if sfd := sub.Descriptor().Fields().ByNumber(fieldNum); sfd != nil {
			switch sfd.Kind() {
			case protoreflect.BoolKind:
				sub.Set(sfd, protoreflect.ValueOfBool(val != 0))
			case protoreflect.EnumKind:
				sub.Set(sfd, protoreflect.ValueOfEnum(protoreflect.EnumNumber(int32(val))))
			}
			updatedKnown = true
		}
		return false
	})
	if updatedKnown {
		return
	}

	// Merge into unknown wire bytes for extNum cleanly without duplicating tags.
	existing := extractUnknownExtSubfields(m.GetUnknown(), extNum)
	existing.present = true
	existing.set(fieldNum, val)
	filtered := stripUnknownField(m.GetUnknown(), extNum)
	filtered = appendEncodedExtSubmessage(filtered, extNum, existing)
	m.SetUnknown(filtered)
}

// Derived semantic predicates over a resolved FeatureSet.

// IsClosedEnum reports whether resolved resolves enum_type to CLOSED.
func IsClosedEnum(resolved *descriptorpb.FeatureSet) bool {
	return resolved.GetEnumType() == descriptorpb.FeatureSet_CLOSED
}

// IsPackedEncoding reports whether resolved resolves repeated_field_encoding to PACKED.
func IsPackedEncoding(resolved *descriptorpb.FeatureSet) bool {
	return resolved.GetRepeatedFieldEncoding() == descriptorpb.FeatureSet_PACKED
}

// EnforcesUTF8 reports whether resolved resolves utf8_validation to VERIFY.
func EnforcesUTF8(resolved *descriptorpb.FeatureSet) bool {
	return resolved.GetUtf8Validation() == descriptorpb.FeatureSet_VERIFY
}

// IsLegacyRequired reports whether resolved resolves field_presence to LEGACY_REQUIRED.
func IsLegacyRequired(resolved *descriptorpb.FeatureSet) bool {
	return resolved.GetFieldPresence() == descriptorpb.FeatureSet_LEGACY_REQUIRED
}

// HasExplicitPresence reports whether resolved resolves field_presence to EXPLICIT or LEGACY_REQUIRED.
func HasExplicitPresence(resolved *descriptorpb.FeatureSet) bool {
	fp := resolved.GetFieldPresence()
	return fp == descriptorpb.FeatureSet_EXPLICIT || fp == descriptorpb.FeatureSet_LEGACY_REQUIRED
}

// IsDelimitedEncoding reports whether resolved resolves message_encoding to DELIMITED.
func IsDelimitedEncoding(resolved *descriptorpb.FeatureSet) bool {
	return resolved.GetMessageEncoding() == descriptorpb.FeatureSet_DELIMITED
}

// AllowsJSONFormat reports whether resolved resolves json_format to ALLOW.
func AllowsJSONFormat(resolved *descriptorpb.FeatureSet) bool {
	return resolved.GetJsonFormat() == descriptorpb.FeatureSet_ALLOW
}

// EffectiveNamingStyle returns resolved's enforce_naming_style value (including Style2026).
func EffectiveNamingStyle(resolved *descriptorpb.FeatureSet) descriptorpb.FeatureSet_EnforceNamingStyle {
	return resolved.GetEnforceNamingStyle()
}

// EffectiveDefaultVisibility returns resolved's default_symbol_visibility value.
func EffectiveDefaultVisibility(resolved *descriptorpb.FeatureSet) descriptorpb.FeatureSet_VisibilityFeature_DefaultSymbolVisibility {
	return resolved.GetDefaultSymbolVisibility()
}

// EffectiveProtoLimits returns resolved's enforce_proto_limits value.
func EffectiveProtoLimits(resolved *descriptorpb.FeatureSet) EnforceProtoLimits {
	v, _ := GetEnforceProtoLimits(resolved)
	return v
}

type builtInSchema struct {
	files      *protoregistry.Files
	types      *protoregistry.Types
	featureSet protoreflect.MessageDescriptor
	langExts   []protoreflect.ExtensionDescriptor
}

var getBuiltInSchema = sync.OnceValue(func() *builtInSchema {
	descFDP := buildEdition2026DescriptorProto()
	files := new(protoregistry.Files)
	descFile, err := protodesc.FileOptions{}.New(descFDP, files)
	if err != nil {
		panic(fmt.Sprintf("edition: building descriptor.proto schema: %v", err))
	}
	if err := files.RegisterFile(descFile); err != nil {
		panic(fmt.Sprintf("edition: registering descriptor.proto: %v", err))
	}

	types := new(protoregistry.Types)
	langExts := make([]protoreflect.ExtensionDescriptor, 0, 4)
	for _, fdp := range []*descriptorpb.FileDescriptorProto{
		buildCppFeaturesProto(),
		buildJavaFeaturesProto(),
		buildGoFeaturesProto(),
		buildCSharpFeaturesProto(),
	} {
		f, err := protodesc.FileOptions{}.New(fdp, files)
		if err != nil {
			panic(fmt.Sprintf("edition: building %s: %v", fdp.GetName(), err))
		}
		if err := files.RegisterFile(f); err != nil {
			panic(fmt.Sprintf("edition: registering %s: %v", fdp.GetName(), err))
		}
		for i := range f.Extensions().Len() {
			xd := f.Extensions().Get(i)
			langExts = append(langExts, xd)
			if err := types.RegisterExtension(dynamicpb.NewExtensionType(xd)); err != nil {
				panic(fmt.Sprintf("edition: registering extension %s: %v", xd.FullName(), err))
			}
		}
		for i := range f.Messages().Len() {
			md := f.Messages().Get(i)
			if err := types.RegisterMessage(dynamicpb.NewMessageType(md)); err != nil {
				panic(fmt.Sprintf("edition: registering message %s: %v", md.FullName(), err))
			}
		}
	}

	fsDesc := descFile.Messages().ByName("FeatureSet")
	if fsDesc == nil {
		panic("edition: google.protobuf.FeatureSet missing from descriptor schema")
	}
	return &builtInSchema{
		files:      files,
		types:      types,
		featureSet: fsDesc,
		langExts:   langExts,
	}
})

// BuiltInFeatureExtensions returns the four standard reference language feature
// ExtensionDescriptors (pb.cpp, pb.java, pb.go, and pb.csharp) in canonical order.
func BuiltInFeatureExtensions() []protoreflect.ExtensionDescriptor {
	s := getBuiltInSchema()
	out := make([]protoreflect.ExtensionDescriptor, len(s.langExts))
	copy(out, s.langExts)
	return out
}

type readOnlyExtResolver struct {
	inner *protoregistry.Types
}

func (r readOnlyExtResolver) FindExtensionByName(field protoreflect.FullName) (protoreflect.ExtensionType, error) {
	return r.inner.FindExtensionByName(field)
}

func (r readOnlyExtResolver) FindExtensionByNumber(message protoreflect.FullName, field protoreflect.FieldNumber) (protoreflect.ExtensionType, error) {
	return r.inner.FindExtensionByNumber(message, field)
}

// BuiltInExtensionResolver returns an isolated read-only ExtensionTypeResolver
// containing the four standard language feature extensions (pb.cpp, pb.java, pb.go, pb.csharp).
func BuiltInExtensionResolver() protoregistry.ExtensionTypeResolver {
	return readOnlyExtResolver{inner: getBuiltInSchema().types}
}

func buildEdition2026DescriptorProto() *descriptorpb.FileDescriptorProto {
	fdp := protodesc.ToFileDescriptorProto(descriptorpb.File_google_protobuf_descriptor_proto)

	for _, msg := range fdp.MessageType {
		if msg.GetName() != "FeatureSet" {
			continue
		}
		// Ensure EnforceNamingStyle enum includes STYLE2026 = 3.
		for _, en := range msg.EnumType {
			if en.GetName() != "EnforceNamingStyle" {
				continue
			}
			has2026 := false
			for _, v := range en.Value {
				if v.GetNumber() == int32(Style2026) {
					has2026 = true
					break
				}
			}
			if !has2026 {
				en.Value = append(en.Value, &descriptorpb.EnumValueDescriptorProto{
					Name:   proto.String("STYLE2026"),
					Number: proto.Int32(int32(Style2026)),
				})
			}
		}

		// Set exact Edition 2026 edition_defaults on enforce_naming_style (7) and
		// default_symbol_visibility (8), replacing any pre-2026 EDITION_UNSTABLE
		// entries carried by older generated descriptorpb builds.
		hasLimitsField := false
		for _, f := range msg.Field {
			switch f.GetNumber() {
			case 7:
				f.Options.EditionDefaults = []*descriptorpb.FieldOptions_EditionDefault{
					{Edition: Legacy.ToProto().Enum(), Value: proto.String("STYLE_LEGACY")},
					{Edition: Edition2024.ToProto().Enum(), Value: proto.String("STYLE2024")},
					{Edition: Edition2026.ToProto().Enum(), Value: proto.String("STYLE2026")},
				}
			case 8:
				f.Options.EditionDefaults = []*descriptorpb.FieldOptions_EditionDefault{
					{Edition: Legacy.ToProto().Enum(), Value: proto.String("EXPORT_ALL")},
					{Edition: Edition2024.ToProto().Enum(), Value: proto.String("EXPORT_TOP_LEVEL")},
					{Edition: Edition2026.ToProto().Enum(), Value: proto.String("STRICT")},
				}
			case 9:
				hasLimitsField = true
			}
		}

		if !hasLimitsField {
			msg.NestedType = append(msg.NestedType, &descriptorpb.DescriptorProto{
				Name: proto.String("ProtoLimitsFeature"),
				EnumType: []*descriptorpb.EnumDescriptorProto{
					{
						Name: proto.String("EnforceProtoLimits"),
						Value: []*descriptorpb.EnumValueDescriptorProto{
							{Name: proto.String("PROTO_LIMITS_UNKNOWN"), Number: proto.Int32(0)},
							{Name: proto.String("LEGACY_NO_EXPLICIT_LIMITS"), Number: proto.Int32(1)},
							{Name: proto.String("PROTO_LIMITS2026"), Number: proto.Int32(2)},
						},
					},
				},
			})
			msg.Field = append(msg.Field, &descriptorpb.FieldDescriptorProto{
				Name:     proto.String("enforce_proto_limits"),
				Number:   proto.Int32(9),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(),
				TypeName: proto.String(".google.protobuf.FeatureSet.ProtoLimitsFeature.EnforceProtoLimits"),
				Options: &descriptorpb.FieldOptions{
					Retention: descriptorpb.FieldOptions_RETENTION_SOURCE.Enum(),
					Targets: []descriptorpb.FieldOptions_OptionTargetType{
						descriptorpb.FieldOptions_TARGET_TYPE_ENUM,
						descriptorpb.FieldOptions_TARGET_TYPE_MESSAGE,
						descriptorpb.FieldOptions_TARGET_TYPE_FIELD,
						descriptorpb.FieldOptions_TARGET_TYPE_ONEOF,
					},
					FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
						EditionIntroduced: Edition2026.ToProto().Enum(),
					},
					EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
						{Edition: Legacy.ToProto().Enum(), Value: proto.String("LEGACY_NO_EXPLICIT_LIMITS")},
						{Edition: Edition2026.ToProto().Enum(), Value: proto.String("PROTO_LIMITS2026")},
					},
				},
			})
		}
	}
	return fdp
}

func buildCppFeaturesProto() *descriptorpb.FileDescriptorProto {
	return &descriptorpb.FileDescriptorProto{
		Name:       proto.String("google/protobuf/cpp_features.proto"),
		Package:    proto.String("pb"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("cpp"),
				Number:   proto.Int32(int32(ExtNumberCpp)),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".pb.CppFeatures"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
		},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("CppFeatures"),
				EnumType: []*descriptorpb.EnumDescriptorProto{
					{
						Name: proto.String("StringType"),
						Value: []*descriptorpb.EnumValueDescriptorProto{
							{Name: proto.String("STRING_TYPE_UNKNOWN"), Number: proto.Int32(0)},
							{Name: proto.String("VIEW"), Number: proto.Int32(1)},
							{Name: proto.String("CORD"), Number: proto.Int32(2)},
							{Name: proto.String("STRING"), Number: proto.Int32(3)},
						},
					},
					{
						Name: proto.String("RepeatedType"),
						Value: []*descriptorpb.EnumValueDescriptorProto{
							{Name: proto.String("REPEATED_TYPE_UNKNOWN"), Number: proto.Int32(0)},
							{Name: proto.String("LEGACY"), Number: proto.Int32(1)},
							{Name: proto.String("PROXY"), Number: proto.Int32(2)},
						},
					},
				},
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:   proto.String("legacy_closed_enum"),
						Number: proto.Int32(1),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_FIELD,
								descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced:  Edition2023.ToProto().Enum(),
								EditionDeprecated:  Edition2023.ToProto().Enum(),
								DeprecationWarning: proto.String("The legacy closed enum behavior in C++ is deprecated and is scheduled to be removed in edition 2025.  See http://protobuf.dev/programming-guides/enum/#cpp for more information"),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("true")},
								{Edition: Proto3.ToProto().Enum(), Value: proto.String("false")},
							},
						},
					},
					{
						Name:     proto.String("string_type"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(),
						TypeName: proto.String(".pb.CppFeatures.StringType"),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_FIELD,
								descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced: Edition2023.ToProto().Enum(),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("STRING")},
								{Edition: Edition2024.ToProto().Enum(), Value: proto.String("VIEW")},
							},
						},
					},
					{
						Name:   proto.String("enum_name_uses_string_view"),
						Number: proto.Int32(3),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_ENUM,
								descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced: Edition2024.ToProto().Enum(),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("false")},
								{Edition: Edition2024.ToProto().Enum(), Value: proto.String("true")},
							},
						},
					},
					{
						Name:     proto.String("repeated_type"),
						Number:   proto.Int32(4),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(),
						TypeName: proto.String(".pb.CppFeatures.RepeatedType"),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_FIELD,
								descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced: Unstable.ToProto().Enum(),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("LEGACY")},
							},
						},
					},
				},
			},
		},
	}
}

func buildJavaFeaturesProto() *descriptorpb.FileDescriptorProto {
	return &descriptorpb.FileDescriptorProto{
		Name:       proto.String("google/protobuf/java_features.proto"),
		Package:    proto.String("pb"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("java"),
				Number:   proto.Int32(int32(ExtNumberJava)),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".pb.JavaFeatures"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
		},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("JavaFeatures"),
				EnumType: []*descriptorpb.EnumDescriptorProto{
					{
						Name: proto.String("Utf8Validation"),
						Value: []*descriptorpb.EnumValueDescriptorProto{
							{Name: proto.String("UTF8_VALIDATION_UNKNOWN"), Number: proto.Int32(0)},
							{Name: proto.String("DEFAULT"), Number: proto.Int32(1)},
							{Name: proto.String("VERIFY"), Number: proto.Int32(2)},
						},
					},
				},
				NestedType: []*descriptorpb.DescriptorProto{
					{
						Name: proto.String("NestInFileClassFeature"),
						ReservedRange: []*descriptorpb.DescriptorProto_ReservedRange{
							{Start: proto.Int32(1), End: proto.Int32(536870912)},
						},
						EnumType: []*descriptorpb.EnumDescriptorProto{
							{
								Name: proto.String("NestInFileClass"),
								Value: []*descriptorpb.EnumValueDescriptorProto{
									{Name: proto.String("NEST_IN_FILE_CLASS_UNKNOWN"), Number: proto.Int32(0)},
									{Name: proto.String("NO"), Number: proto.Int32(1)},
									{Name: proto.String("YES"), Number: proto.Int32(2)},
									{
										Name:   proto.String("LEGACY"),
										Number: proto.Int32(3),
										Options: &descriptorpb.EnumValueOptions{
											FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
												EditionIntroduced: Edition2024.ToProto().Enum(),
												EditionRemoved:    Edition2024.ToProto().Enum(),
											},
										},
									},
								},
							},
						},
					},
				},
				ReservedRange: []*descriptorpb.DescriptorProto_ReservedRange{
					{Start: proto.Int32(6), End: proto.Int32(7)},
				},
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:   proto.String("legacy_closed_enum"),
						Number: proto.Int32(1),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_FIELD,
								descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced:  Edition2023.ToProto().Enum(),
								EditionDeprecated:  Edition2023.ToProto().Enum(),
								DeprecationWarning: proto.String("The legacy closed enum behavior in Java is deprecated and is scheduled to be removed in edition 2025.  See http://protobuf.dev/programming-guides/enum/#java for more information."),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("true")},
								{Edition: Proto3.ToProto().Enum(), Value: proto.String("false")},
							},
						},
					},
					{
						Name:     proto.String("utf8_validation"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(),
						TypeName: proto.String(".pb.JavaFeatures.Utf8Validation"),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_FIELD,
								descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced:  Edition2023.ToProto().Enum(),
								EditionDeprecated:  Edition2024.ToProto().Enum(),
								DeprecationWarning: proto.String("The Java-specific utf8 validation feature is deprecated and is scheduled to be removed in edition 2025.  Utf8 validation behavior should use the global cross-language utf8_validation feature."),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("DEFAULT")},
							},
						},
					},
					{
						Name:   proto.String("large_enum"),
						Number: proto.Int32(3),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_ENUM,
								descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced: Edition2024.ToProto().Enum(),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("false")},
							},
						},
					},
					{
						Name:   proto.String("use_old_outer_classname_default"),
						Number: proto.Int32(4),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced: Edition2024.ToProto().Enum(),
								EditionRemoved:    Edition2024.ToProto().Enum(),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("true")},
								{Edition: Edition2024.ToProto().Enum(), Value: proto.String("false")},
							},
						},
					},
					{
						Name:     proto.String("nest_in_file_class"),
						Number:   proto.Int32(5),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(),
						TypeName: proto.String(".pb.JavaFeatures.NestInFileClassFeature.NestInFileClass"),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_MESSAGE,
								descriptorpb.FieldOptions_TARGET_TYPE_ENUM,
								descriptorpb.FieldOptions_TARGET_TYPE_SERVICE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced: Edition2024.ToProto().Enum(),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("LEGACY")},
								{Edition: Edition2024.ToProto().Enum(), Value: proto.String("NO")},
							},
						},
					},
				},
			},
		},
	}
}

func buildGoFeaturesProto() *descriptorpb.FileDescriptorProto {
	return &descriptorpb.FileDescriptorProto{
		Name:       proto.String("google/protobuf/go_features.proto"),
		Package:    proto.String("pb"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("go"),
				Number:   proto.Int32(int32(ExtNumberGo)),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".pb.GoFeatures"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
		},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("GoFeatures"),
				EnumType: []*descriptorpb.EnumDescriptorProto{
					{
						Name: proto.String("APILevel"),
						Value: []*descriptorpb.EnumValueDescriptorProto{
							{Name: proto.String("API_LEVEL_UNSPECIFIED"), Number: proto.Int32(0)},
							{Name: proto.String("API_OPEN"), Number: proto.Int32(1)},
							{Name: proto.String("API_HYBRID"), Number: proto.Int32(2)},
							{Name: proto.String("API_OPAQUE"), Number: proto.Int32(3)},
						},
					},
					{
						Name: proto.String("StripEnumPrefix"),
						Value: []*descriptorpb.EnumValueDescriptorProto{
							{Name: proto.String("STRIP_ENUM_PREFIX_UNSPECIFIED"), Number: proto.Int32(0)},
							{Name: proto.String("STRIP_ENUM_PREFIX_KEEP"), Number: proto.Int32(1)},
							{Name: proto.String("STRIP_ENUM_PREFIX_GENERATE_BOTH"), Number: proto.Int32(2)},
							{Name: proto.String("STRIP_ENUM_PREFIX_STRIP"), Number: proto.Int32(3)},
						},
					},
				},
				NestedType: []*descriptorpb.DescriptorProto{
					{
						Name: proto.String("OptimizeModeFeature"),
						EnumType: []*descriptorpb.EnumDescriptorProto{
							{
								Name: proto.String("OptimizeMode"),
								Value: []*descriptorpb.EnumValueDescriptorProto{
									{Name: proto.String("OPTIMIZE_MODE_UNSPECIFIED"), Number: proto.Int32(0)},
									{Name: proto.String("SPEED"), Number: proto.Int32(1)},
									{Name: proto.String("CODE_SIZE"), Number: proto.Int32(2)},
								},
							},
						},
					},
				},
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:   proto.String("legacy_unmarshal_json_enum"),
						Number: proto.Int32(1),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_ENUM,
								descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced:  Edition2023.ToProto().Enum(),
								EditionDeprecated:  Edition2023.ToProto().Enum(),
								DeprecationWarning: proto.String("The legacy UnmarshalJSON API is deprecated and will be removed in a future edition."),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("true")},
								{Edition: Proto3.ToProto().Enum(), Value: proto.String("false")},
							},
						},
					},
					{
						Name:     proto.String("api_level"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(),
						TypeName: proto.String(".pb.GoFeatures.APILevel"),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_MESSAGE,
								descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced: Edition2023.ToProto().Enum(),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("API_LEVEL_UNSPECIFIED")},
								{Edition: Edition2024.ToProto().Enum(), Value: proto.String("API_OPAQUE")},
							},
						},
					},
					{
						Name:     proto.String("strip_enum_prefix"),
						Number:   proto.Int32(3),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(),
						TypeName: proto.String(".pb.GoFeatures.StripEnumPrefix"),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_ENUM,
								descriptorpb.FieldOptions_TARGET_TYPE_ENUM_ENTRY,
								descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced: Edition2024.ToProto().Enum(),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("STRIP_ENUM_PREFIX_KEEP")},
							},
						},
					},
					{
						Name:     proto.String("optimize_mode"),
						Number:   proto.Int32(4),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(),
						TypeName: proto.String(".pb.GoFeatures.OptimizeModeFeature.OptimizeMode"),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_MESSAGE,
								descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced: Edition2024.ToProto().Enum(),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("OPTIMIZE_MODE_UNSPECIFIED")},
							},
						},
					},
				},
			},
		},
	}
}

func buildCSharpFeaturesProto() *descriptorpb.FileDescriptorProto {
	return &descriptorpb.FileDescriptorProto{
		Name:       proto.String("google/protobuf/c_sharp_features.proto"),
		Package:    proto.String("pb"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("csharp"),
				Number:   proto.Int32(int32(ExtNumberCSharp)),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".pb.CSharpFeatures"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
		},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("CSharpFeatures"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:   proto.String("nullable_reference_types"),
						Number: proto.Int32(1),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
						Options: &descriptorpb.FieldOptions{
							Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
							Targets: []descriptorpb.FieldOptions_OptionTargetType{
								descriptorpb.FieldOptions_TARGET_TYPE_FIELD,
								descriptorpb.FieldOptions_TARGET_TYPE_MESSAGE,
								descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							},
							FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
								EditionIntroduced: Edition2026.ToProto().Enum(),
							},
							EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
								{Edition: Legacy.ToProto().Enum(), Value: proto.String("false")},
							},
						},
					},
				},
			},
		},
	}
}
