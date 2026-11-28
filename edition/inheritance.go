package edition

import (
	"cmp"
	"fmt"
	"slices"
	"sync"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

// Resolver resolves effective FeatureSet values for a single file Edition
// against a compiled FeatureSetDefaults specification.
type Resolver struct {
	edition  Edition
	baseline *descriptorpb.FeatureSet
}

var getDefaultResolvers = sync.OnceValue(func() map[Edition]*Resolver {
	defs := getDefaultFeatureSetDefaults()
	builtInExtRes := BuiltInExtensionResolver()
	editions := []Edition{
		Proto2,
		Proto3,
		Edition2023,
		Edition2024,
		Edition2026,
		Unstable,
	}
	out := make(map[Edition]*Resolver, len(editions))
	for _, ed := range editions {
		r, err := newResolverWithDefaults(ed, defs)
		if err != nil {
			panic(fmt.Sprintf("edition: building default resolver for %s: %v", ed.ShortName(), err))
		}
		if wire, mErr := (proto.MarshalOptions{AllowPartial: true, Deterministic: true}).Marshal(r.baseline); mErr == nil {
			hydrated := &descriptorpb.FeatureSet{}
			if uErr := (proto.UnmarshalOptions{AllowPartial: true, Resolver: builtInExtRes}).Unmarshal(wire, hydrated); uErr == nil {
				r.baseline = hydrated
			}
		}
		out[ed] = r
	}
	return out
})

// NewDefaultResolver constructs a Resolver for ed using DefaultFeatureSetDefaults().
func NewDefaultResolver(ed Edition) (*Resolver, error) {
	return NewResolver(ed, nil)
}

// NewResolver validates defaults, checks that ed falls within defaults'
// [minimum_edition, maximum_edition] window (or equals Unstable), and extracts
// the baseline FeatureSet for ed.
func NewResolver(ed Edition, defaults *descriptorpb.FeatureSetDefaults) (*Resolver, error) {
	if defaults == nil {
		if cached, ok := getDefaultResolvers()[ed]; ok {
			return cached, nil
		}
		return newResolverWithDefaults(ed, getDefaultFeatureSetDefaults())
	}
	return newResolverWithDefaults(ed, defaults)
}

func newResolverWithDefaults(ed Edition, defaults *descriptorpb.FeatureSetDefaults) (*Resolver, error) {
	minEd := FromProto(defaults.GetMinimumEdition())
	maxEd := FromProto(defaults.GetMaximumEdition())
	if ed < minEd {
		return nil, fmt.Errorf("Edition %s is earlier than the minimum supported edition %s", ed.ShortName(), minEd.ShortName())
	}
	if ed > maxEd && ed != Unstable {
		return nil, fmt.Errorf("Edition %s is later than the maximum supported edition %s", ed.ShortName(), maxEd.ShortName())
	}
	if len(defaults.GetDefaults()) == 0 {
		return nil, fmt.Errorf("No edition defaults specified.")
	}

	prevEd := Unknown
	var matched *descriptorpb.FeatureSetDefaults_FeatureSetEditionDefault
	for _, entry := range defaults.GetDefaults() {
		entryEd := FromProto(entry.GetEdition())
		if entryEd == Unknown {
			return nil, fmt.Errorf("Invalid edition %s specified.", entryEd.ShortName())
		}
		if prevEd != Unknown && entryEd <= prevEd {
			return nil, fmt.Errorf(
				"Feature set defaults are not strictly increasing.  Edition %s is greater than or equal to edition %s.",
				prevEd.ShortName(),
				entryEd.ShortName(),
			)
		}
		mergedEntry, err := mergeFeatureSetsRaw(entry.GetFixedFeatures(), entry.GetOverridableFeatures())
		if err != nil {
			return nil, err
		}
		if err := ValidateMergedFeatures(mergedEntry); err != nil {
			return nil, err
		}
		if entryEd <= ed {
			matched = entry
		}
		prevEd = entryEd
	}
	if matched == nil {
		return nil, fmt.Errorf("No valid default found for edition %s.", ed.ShortName())
	}

	base, err := mergeFeatureSetsRaw(matched.GetFixedFeatures(), matched.GetOverridableFeatures())
	if err != nil {
		return nil, err
	}
	return &Resolver{
		edition:  ed,
		baseline: base,
	}, nil
}

// Edition returns the file edition bound to r.
func (r *Resolver) Edition() Edition {
	if r == nil {
		return Unknown
	}
	return r.edition
}

// Baseline returns a fresh clone of the edition baseline FeatureSet
// (fixed_features merged with overridable_features).
func (r *Resolver) Baseline() *descriptorpb.FeatureSet {
	if r == nil || r.baseline == nil {
		return &descriptorpb.FeatureSet{}
	}
	return proto.Clone(r.baseline).(*descriptorpb.FeatureSet)
}

// Merge computes `edition_defaults(file.edition) ⊕ parent ⊕ child` and validates
// that all nine core FeatureSet enum fields resolve to known non-zero values.
func (r *Resolver) Merge(parent, child *descriptorpb.FeatureSet) (*descriptorpb.FeatureSet, error) {
	if r == nil || r.baseline == nil {
		return nil, fmt.Errorf("edition: nil Resolver")
	}
	if parent == nil && child == nil {
		return proto.Clone(r.baseline).(*descriptorpb.FeatureSet), nil
	}
	merged, err := mergeFeatureSetsRaw(r.baseline, parent, child)
	if err != nil {
		return nil, err
	}
	if err := ValidateMergedFeatures(merged); err != nil {
		return nil, err
	}
	return merged, nil
}

// ValidateMergedFeatures verifies that all nine core enum fields of
// google.protobuf.FeatureSet resolve to known non-UNKNOWN values.
// Zero (*_UNKNOWN / *_UNSPECIFIED) values on extension feature messages remain valid.
func ValidateMergedFeatures(fs *descriptorpb.FeatureSet) error {
	if fs == nil {
		return fmt.Errorf("Feature field `field_presence` must resolve to a known value, found FIELD_PRESENCE_UNKNOWN")
	}
	switch fs.GetFieldPresence() {
	case descriptorpb.FeatureSet_EXPLICIT,
		descriptorpb.FeatureSet_IMPLICIT,
		descriptorpb.FeatureSet_LEGACY_REQUIRED:
	default:
		return fmt.Errorf("Feature field `field_presence` must resolve to a known value, found FIELD_PRESENCE_UNKNOWN")
	}

	switch fs.GetEnumType() {
	case descriptorpb.FeatureSet_OPEN,
		descriptorpb.FeatureSet_CLOSED:
	default:
		return fmt.Errorf("Feature field `enum_type` must resolve to a known value, found ENUM_TYPE_UNKNOWN")
	}

	switch fs.GetRepeatedFieldEncoding() {
	case descriptorpb.FeatureSet_PACKED,
		descriptorpb.FeatureSet_EXPANDED:
	default:
		return fmt.Errorf("Feature field `repeated_field_encoding` must resolve to a known value, found REPEATED_FIELD_ENCODING_UNKNOWN")
	}

	switch fs.GetUtf8Validation() {
	case descriptorpb.FeatureSet_VERIFY,
		descriptorpb.FeatureSet_NONE:
	default:
		return fmt.Errorf("Feature field `utf8_validation` must resolve to a known value, found UTF8_VALIDATION_UNKNOWN")
	}

	switch fs.GetMessageEncoding() {
	case descriptorpb.FeatureSet_LENGTH_PREFIXED,
		descriptorpb.FeatureSet_DELIMITED:
	default:
		return fmt.Errorf("Feature field `message_encoding` must resolve to a known value, found MESSAGE_ENCODING_UNKNOWN")
	}

	switch fs.GetJsonFormat() {
	case descriptorpb.FeatureSet_ALLOW,
		descriptorpb.FeatureSet_LEGACY_BEST_EFFORT:
	default:
		return fmt.Errorf("Feature field `json_format` must resolve to a known value, found JSON_FORMAT_UNKNOWN")
	}

	switch fs.GetEnforceNamingStyle() {
	case descriptorpb.FeatureSet_STYLE2024,
		descriptorpb.FeatureSet_STYLE_LEGACY,
		Style2026:
	default:
		return fmt.Errorf("Feature field `enforce_naming_style` must resolve to a known value, found ENFORCE_NAMING_STYLE_UNKNOWN")
	}

	switch fs.GetDefaultSymbolVisibility() {
	case descriptorpb.FeatureSet_VisibilityFeature_EXPORT_ALL,
		descriptorpb.FeatureSet_VisibilityFeature_EXPORT_TOP_LEVEL,
		descriptorpb.FeatureSet_VisibilityFeature_LOCAL_ALL,
		descriptorpb.FeatureSet_VisibilityFeature_STRICT:
	default:
		return fmt.Errorf("Feature field `default_symbol_visibility` must resolve to a known value, found DEFAULT_SYMBOL_VISIBILITY_UNKNOWN")
	}

	limits, hasLimits := GetEnforceProtoLimits(fs)
	if !hasLimits {
		return fmt.Errorf("Feature field `enforce_proto_limits` must resolve to a known value, found PROTO_LIMITS_UNKNOWN")
	}
	switch limits {
	case LegacyNoExplicitLimits, ProtoLimits2026:
	default:
		return fmt.Errorf("Feature field `enforce_proto_limits` must resolve to a known value, found PROTO_LIMITS_UNKNOWN")
	}

	return nil
}

// SynthesizeFieldFeatures returns the base FeatureSet for fdp at edition ed by
// augmenting a clone of authored with legacy Proto2/Proto3/Edition-2023 feature
// syntheses without mutating authored:
//   - In Proto2, Proto3, and Edition 2023: [ctype = CORD] synthesizes
//     (pb.cpp).string_type = CORD when (pb.cpp).string_type is not explicitly set.
//   - Strictly in Proto2 and Proto3:
//   - LABEL_REQUIRED -> field_presence = LEGACY_REQUIRED
//   - TYPE_GROUP -> message_encoding = DELIMITED
//   - [packed = true] -> repeated_field_encoding = PACKED
//   - Proto3 [packed = false] -> repeated_field_encoding = EXPANDED
func SynthesizeFieldFeatures(
	ed Edition,
	fdp *descriptorpb.FieldDescriptorProto,
	authored *descriptorpb.FeatureSet,
) *descriptorpb.FeatureSet {
	var base *descriptorpb.FeatureSet
	ensureBase := func() *descriptorpb.FeatureSet {
		if base == nil {
			if authored != nil {
				base = proto.Clone(authored).(*descriptorpb.FeatureSet)
			} else {
				base = &descriptorpb.FeatureSet{}
			}
		}
		return base
	}

	if fdp == nil {
		return authored
	}
	fopts := fdp.GetOptions()

	if ed <= Edition2023 && fopts != nil && fopts.Ctype != nil && fopts.GetCtype() == descriptorpb.FieldOptions_CORD {
		if _, hasExplicit := GetCppStringType(authored); !hasExplicit {
			SetCppStringType(ensureBase(), CppStringTypeCord)
		}
	}

	if ed < Edition2023 {
		if fdp.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REQUIRED {
			ensureBase().FieldPresence = descriptorpb.FeatureSet_LEGACY_REQUIRED.Enum()
		}
		if fdp.GetType() == descriptorpb.FieldDescriptorProto_TYPE_GROUP {
			ensureBase().MessageEncoding = descriptorpb.FeatureSet_DELIMITED.Enum()
		}
		if fopts != nil && fopts.Packed != nil {
			if fopts.GetPacked() {
				ensureBase().RepeatedFieldEncoding = descriptorpb.FeatureSet_PACKED.Enum()
			} else if ed == Proto3 {
				ensureBase().RepeatedFieldEncoding = descriptorpb.FeatureSet_EXPANDED.Enum()
			}
		}
	}

	if base == nil {
		return authored
	}
	return base
}

type extSubfield struct {
	num protowire.Number
	val uint64
}

type extSubfields struct {
	present  bool
	fields   []extSubfield
	rawOther []byte
}

func (s *extSubfields) set(num protowire.Number, val uint64) {
	for i := range s.fields {
		if s.fields[i].num == num {
			s.fields[i].val = val
			return
		}
	}
	s.fields = append(s.fields, extSubfield{num: num, val: val})
}

func extractUnknownExtSubfields(raw protoreflect.RawFields, targetExt protowire.Number) extSubfields {
	var res extSubfields
	for len(raw) > 0 {
		num, wtyp, tagLen := protowire.ConsumeTag(raw)
		if tagLen < 0 {
			break
		}
		raw = raw[tagLen:]
		if num == targetExt && wtyp == protowire.BytesType {
			sub, n := protowire.ConsumeBytes(raw)
			if n < 0 {
				break
			}
			raw = raw[n:]
			res.present = true
			mergeWireBytesIntoExtSubfields(&res, sub)
			continue
		}
		valLen := protowire.ConsumeFieldValue(num, wtyp, raw)
		if valLen < 0 {
			break
		}
		raw = raw[valLen:]
	}
	return res
}

func mergeWireBytesIntoExtSubfields(dst *extSubfields, sub []byte) {
	for len(sub) > 0 {
		snum, swtyp, stagLen := protowire.ConsumeTag(sub)
		if stagLen < 0 {
			break
		}
		sub = sub[stagLen:]
		if swtyp == protowire.VarintType {
			v, vn := protowire.ConsumeVarint(sub)
			if vn < 0 {
				break
			}
			sub = sub[vn:]
			dst.set(snum, v)
			continue
		}
		svalLen := protowire.ConsumeFieldValue(snum, swtyp, sub)
		if svalLen < 0 {
			break
		}
		dst.rawOther = protowire.AppendTag(dst.rawOther, snum, swtyp)
		dst.rawOther = append(dst.rawOther, sub[:svalLen]...)
		sub = sub[svalLen:]
	}
}

func appendEncodedExtSubmessage(dst []byte, extNum protowire.Number, sub extSubfields) []byte {
	if !sub.present {
		return dst
	}
	slices.SortFunc(sub.fields, func(a, b extSubfield) int {
		return cmp.Compare(a.num, b.num)
	})
	var payload []byte
	for _, f := range sub.fields {
		payload = protowire.AppendTag(payload, f.num, protowire.VarintType)
		payload = protowire.AppendVarint(payload, f.val)
	}
	payload = append(payload, sub.rawOther...)
	dst = protowire.AppendTag(dst, extNum, protowire.BytesType)
	dst = protowire.AppendBytes(dst, payload)
	return dst
}

func mergeFeatureSetsRaw(layers ...*descriptorpb.FeatureSet) (*descriptorpb.FeatureSet, error) {
	out := &descriptorpb.FeatureSet{}
	var hasLimits bool
	var limitsVal EnforceProtoLimits

	extOrder := make([]protowire.Number, 0, 4)
	extData := make(map[protowire.Number]*extSubfields)
	extKnownDesc := make(map[protowire.Number]protoreflect.FieldDescriptor)
	var otherUnknown []byte

	ensureExt := func(num protowire.Number) *extSubfields {
		if existing, ok := extData[num]; ok {
			existing.present = true
			return existing
		}
		entry := &extSubfields{present: true}
		extData[num] = entry
		extOrder = append(extOrder, num)
		return entry
	}

	for _, layer := range layers {
		if layer == nil {
			continue
		}
		if layer.FieldPresence != nil {
			out.FieldPresence = (*layer.FieldPresence).Enum()
		}
		if layer.EnumType != nil {
			out.EnumType = (*layer.EnumType).Enum()
		}
		if layer.RepeatedFieldEncoding != nil {
			out.RepeatedFieldEncoding = (*layer.RepeatedFieldEncoding).Enum()
		}
		if layer.Utf8Validation != nil {
			out.Utf8Validation = (*layer.Utf8Validation).Enum()
		}
		if layer.MessageEncoding != nil {
			out.MessageEncoding = (*layer.MessageEncoding).Enum()
		}
		if layer.JsonFormat != nil {
			out.JsonFormat = (*layer.JsonFormat).Enum()
		}
		if layer.EnforceNamingStyle != nil {
			out.EnforceNamingStyle = (*layer.EnforceNamingStyle).Enum()
		}
		if layer.DefaultSymbolVisibility != nil {
			out.DefaultSymbolVisibility = (*layer.DefaultSymbolVisibility).Enum()
		}
		if v, ok := GetEnforceProtoLimits(layer); ok {
			hasLimits = true
			limitsVal = v
		}

		m := layer.ProtoReflect()
		// Collect known extensions in deterministic tag order.
		var layerKnown []protoreflect.FieldDescriptor
		m.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
			if fd.IsExtension() {
				layerKnown = append(layerKnown, fd)
			}
			return true
		})
		slices.SortFunc(layerKnown, func(a, b protoreflect.FieldDescriptor) int {
			return cmp.Compare(a.Number(), b.Number())
		})
		for _, fd := range layerKnown {
			entry := ensureExt(fd.Number())
			extKnownDesc[fd.Number()] = fd
			subMsg := m.Get(fd).Message()
			wire, err := proto.MarshalOptions{Deterministic: true}.Marshal(subMsg.Interface())
			if err != nil {
				return nil, fmt.Errorf("edition: marshaling feature extension %s: %w", fd.FullName(), err)
			}
			mergeWireBytesIntoExtSubfields(entry, wire)
		}

		// Collect unknown fields (extension submessages 1000..10000 and any other unknown tags).
		raw := m.GetUnknown()
		for len(raw) > 0 {
			num, wtyp, tagLen := protowire.ConsumeTag(raw)
			if tagLen < 0 {
				otherUnknown = append(otherUnknown, raw...)
				break
			}
			valLen := protowire.ConsumeFieldValue(num, wtyp, raw[tagLen:])
			if valLen < 0 {
				otherUnknown = append(otherUnknown, raw...)
				break
			}
			if num == enforceProtoLimitsFieldNo && wtyp == protowire.VarintType {
				// Handled via GetEnforceProtoLimits above.
				raw = raw[tagLen+valLen:]
				continue
			}
			if num >= 1000 && num <= 10000 && wtyp == protowire.BytesType {
				sub, _ := protowire.ConsumeBytes(raw[tagLen:])
				entry := ensureExt(num)
				mergeWireBytesIntoExtSubfields(entry, sub)
				raw = raw[tagLen+valLen:]
				continue
			}
			otherUnknown = append(otherUnknown, raw[:tagLen+valLen]...)
			raw = raw[tagLen+valLen:]
		}
	}

	if hasLimits {
		SetEnforceProtoLimits(out, limitsVal)
	}

	slices.Sort(extOrder)
	outReflect := out.ProtoReflect()
	unknownOut := append([]byte(nil), outReflect.GetUnknown()...)
	unknownOut = append(unknownOut, otherUnknown...)

	for _, extNum := range extOrder {
		entry := extData[extNum]
		if kd, ok := extKnownDesc[extNum]; ok {
			var payload []byte
			slices.SortFunc(entry.fields, func(a, b extSubfield) int {
				return cmp.Compare(a.num, b.num)
			})
			for _, f := range entry.fields {
				payload = protowire.AppendTag(payload, f.num, protowire.VarintType)
				payload = protowire.AppendVarint(payload, f.val)
			}
			payload = append(payload, entry.rawOther...)
			subMsg := outReflect.Mutable(kd).Message()
			if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(payload, subMsg.Interface()); err != nil {
				return nil, fmt.Errorf("edition: unmarshaling merged feature extension %s: %w", kd.FullName(), err)
			}
			continue
		}
		unknownOut = appendEncodedExtSubmessage(unknownOut, extNum, *entry)
	}

	if len(unknownOut) > 0 {
		outReflect.SetUnknown(unknownOut)
	}
	return out, nil
}
