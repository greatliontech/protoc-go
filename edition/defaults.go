package edition

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

// CompileOptions configures FeatureSetDefaults compilation.
type CompileOptions struct {
	MinimumEdition                 Edition
	MaximumEdition                 Edition
	IncludeBuiltInLanguageFeatures bool
}

// DefaultCompileOptions returns the standard compiler defaults configuration
// ([Proto2, Edition2026] with pb.cpp, pb.java, pb.go, and pb.csharp included).
func DefaultCompileOptions() CompileOptions {
	return CompileOptions{
		MinimumEdition:                 Minimum,
		MaximumEdition:                 Maximum,
		IncludeBuiltInLanguageFeatures: true,
	}
}

var getDefaultFeatureSetDefaults = sync.OnceValue(func() *descriptorpb.FeatureSetDefaults {
	defs, err := CompileDefaults(DefaultCompileOptions())
	if err != nil {
		panic(fmt.Sprintf("edition: compiling built-in FeatureSetDefaults: %v", err))
	}
	return defs
})

// DefaultFeatureSetDefaults returns a fresh clone of the canonical compiled
// FeatureSetDefaults spanning [Proto2, Edition2026] (plus EDITION_UNSTABLE) across
// all 9 core FeatureSet fields and the 4 standard language feature sets
// (pb.cpp, pb.java, pb.go, and pb.csharp).
func DefaultFeatureSetDefaults() *descriptorpb.FeatureSetDefaults {
	return proto.Clone(getDefaultFeatureSetDefaults()).(*descriptorpb.FeatureSetDefaults)
}

// CompileDefaults compiles a FeatureSetDefaults specification over core
// google.protobuf.FeatureSet fields, optional built-in language features, and
// any caller-supplied custom FeatureSet extensions.
func CompileDefaults(
	opts CompileOptions,
	customExtensions ...protoreflect.ExtensionDescriptor,
) (*descriptorpb.FeatureSetDefaults, error) {
	if opts.MinimumEdition > opts.MaximumEdition {
		return nil, fmt.Errorf(
			"Invalid edition range, edition %s is newer than edition %s",
			opts.MinimumEdition.ShortName(),
			opts.MaximumEdition.ShortName(),
		)
	}

	schema := getBuiltInSchema()
	if err := validateFeatureMessage(schema.featureSet); err != nil {
		return nil, err
	}

	var exts []protoreflect.ExtensionDescriptor
	seenExtNums := make(map[protoreflect.FieldNumber]bool)
	if opts.IncludeBuiltInLanguageFeatures {
		for _, ext := range schema.langExts {
			seenExtNums[ext.Number()] = true
			exts = append(exts, ext)
		}
	}
	for _, ext := range customExtensions {
		if err := validateFeatureExtension(ext); err != nil {
			return nil, err
		}
		if err := validateFeatureMessage(ext.Message()); err != nil {
			return nil, err
		}
		if seenExtNums[ext.Number()] {
			// Replace built-in extension if caller supplied an explicit descriptor for the same tag.
			for i, existing := range exts {
				if existing.Number() == ext.Number() {
					exts[i] = ext
					break
				}
			}
			continue
		}
		seenExtNums[ext.Number()] = true
		exts = append(exts, ext)
	}

	edSet := make(map[Edition]struct{})
	collectRelevantEditions(schema.featureSet, opts.MaximumEdition, edSet)
	for _, ext := range exts {
		collectRelevantEditions(ext.Message(), opts.MaximumEdition, edSet)
	}

	editions := make([]Edition, 0, len(edSet))
	for ed := range edSet {
		editions = append(editions, ed)
	}
	slices.Sort(editions)
	if len(editions) == 0 || editions[0] != Legacy {
		first := Unknown
		if len(editions) > 0 {
			first = editions[0]
		}
		return nil, fmt.Errorf("Minimum edition %s is not EDITION_LEGACY", first.ShortName())
	}
	if editions[0] > opts.MinimumEdition {
		return nil, fmt.Errorf(
			"Minimum edition %s is earlier than the oldest valid edition %s",
			opts.MinimumEdition.ShortName(),
			editions[0].ShortName(),
		)
	}

	out := &descriptorpb.FeatureSetDefaults{
		MinimumEdition: opts.MinimumEdition.ToProto().Enum(),
		MaximumEdition: opts.MaximumEdition.ToProto().Enum(),
		Defaults:       make([]*descriptorpb.FeatureSetDefaults_FeatureSetEditionDefault, 0, len(editions)),
	}

	marshalOpts := proto.MarshalOptions{Deterministic: true}
	unmarshalOpts := proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}

	for _, ed := range editions {
		fixedDyn := dynamicpb.NewMessage(schema.featureSet)
		overDyn := dynamicpb.NewMessage(schema.featureSet)
		if err := fillMessageDefaults(ed, fixedDyn, overDyn); err != nil {
			return nil, err
		}
		for _, ext := range exts {
			xtDesc := dynamicpb.NewExtensionType(ext).TypeDescriptor()
			fixedSub := fixedDyn.Mutable(xtDesc).Message()
			overSub := overDyn.Mutable(xtDesc).Message()
			if err := fillMessageDefaults(ed, fixedSub, overSub); err != nil {
				return nil, err
			}
		}

		fixedWire, err := marshalOpts.Marshal(fixedDyn)
		if err != nil {
			return nil, fmt.Errorf("edition: marshaling fixed_features for %s: %w", ed.ShortName(), err)
		}
		overWire, err := marshalOpts.Marshal(overDyn)
		if err != nil {
			return nil, fmt.Errorf("edition: marshaling overridable_features for %s: %w", ed.ShortName(), err)
		}

		fixedPB := &descriptorpb.FeatureSet{}
		if err := unmarshalOpts.Unmarshal(fixedWire, fixedPB); err != nil {
			return nil, fmt.Errorf("edition: unmarshaling fixed_features for %s: %w", ed.ShortName(), err)
		}
		fixedPB, err = mergeFeatureSetsRaw(fixedPB)
		if err != nil {
			return nil, err
		}
		overPB := &descriptorpb.FeatureSet{}
		if err := unmarshalOpts.Unmarshal(overWire, overPB); err != nil {
			return nil, fmt.Errorf("edition: unmarshaling overridable_features for %s: %w", ed.ShortName(), err)
		}
		overPB, err = mergeFeatureSetsRaw(overPB)
		if err != nil {
			return nil, err
		}

		out.Defaults = append(out.Defaults, &descriptorpb.FeatureSetDefaults_FeatureSetEditionDefault{
			Edition:             ed.ToProto().Enum(),
			FixedFeatures:       fixedPB,
			OverridableFeatures: overPB,
		})
	}

	return out, nil
}

// ValidateFeatureSupport checks the self-consistency of a FieldOptions.FeatureSupport
// lifecycle annotation on a feature, option, or enum value named fullName.
func ValidateFeatureSupport(support *descriptorpb.FieldOptions_FeatureSupport, fullName string) error {
	if support == nil {
		return nil
	}
	if support.EditionDeprecated != nil {
		if support.GetEditionDeprecated() < support.GetEditionIntroduced() {
			return fmt.Errorf("%s was deprecated before it was introduced.", fullName)
		}
		if support.DeprecationWarning == nil {
			return fmt.Errorf("%s is deprecated but does not specify a deprecation warning.", fullName)
		}
	} else if support.DeprecationWarning != nil {
		return fmt.Errorf("%s specifies a deprecation warning but is not marked deprecated in any edition.", fullName)
	}

	if support.EditionRemoved != nil {
		if support.EditionDeprecated != nil && support.GetEditionDeprecated() >= support.GetEditionRemoved() {
			return fmt.Errorf("%s was deprecated after it was removed.", fullName)
		}
		if support.GetEditionRemoved() < support.GetEditionIntroduced() {
			return fmt.Errorf("%s was removed before it was introduced.", fullName)
		}
		if support.GetEditionIntroduced() != support.GetEditionRemoved() && support.RemovalError == nil {
			return fmt.Errorf("%s has been removed but does not specify a removal error.", fullName)
		}
	} else if support.RemovalError != nil {
		return fmt.Errorf("%s specifies a removal error but is not marked removed in any edition.", fullName)
	}
	return nil
}

// ValidateEnumValueFeatureSupport validates an enum value's feature_support
// annotation against its enclosing enum-typed feature/option field's feature_support.
func ValidateEnumValueFeatureSupport(
	parent *descriptorpb.FieldOptions_FeatureSupport,
	val protoreflect.EnumValueDescriptor,
	fieldFullName string,
) error {
	if parent == nil || val == nil {
		return nil
	}
	vopts, ok := val.Options().(*descriptorpb.EnumValueOptions)
	if !ok || vopts == nil || vopts.FeatureSupport == nil {
		return nil
	}
	merged := proto.Clone(parent).(*descriptorpb.FieldOptions_FeatureSupport)
	proto.Merge(merged, vopts.FeatureSupport)
	valName := string(val.FullName())
	if err := ValidateFeatureSupport(merged, valName); err != nil {
		return err
	}
	if merged.GetEditionIntroduced() < parent.GetEditionIntroduced() {
		return fmt.Errorf("value %s was introduced before %s was.", valName, fieldFullName)
	}
	if parent.EditionRemoved != nil && merged.GetEditionRemoved() > parent.GetEditionRemoved() {
		return fmt.Errorf("value %s was removed after %s was.", valName, fieldFullName)
	}
	if parent.EditionDeprecated != nil && merged.GetEditionDeprecated() > parent.GetEditionDeprecated() {
		return fmt.Errorf("value %s was deprecated after %s was.", valName, fieldFullName)
	}
	return nil
}

// IsValidFeatureExtension reports whether ext satisfies the schema invariants
// required to participate in FeatureSetDefaults compilation (extending
// google.protobuf.FeatureSet with singular bool/enum fields carrying targets,
// feature_support, and EDITION_LEGACY defaults).
func IsValidFeatureExtension(ext protoreflect.ExtensionDescriptor) bool {
	if err := validateFeatureExtension(ext); err != nil {
		return false
	}
	return validateFeatureMessage(ext.Message()) == nil
}

func validateFeatureExtension(ext protoreflect.ExtensionDescriptor) error {
	if ext == nil || !ext.IsExtension() {
		return fmt.Errorf("Unknown extension of google.protobuf.FeatureSet.")
	}
	if ext.ContainingMessage() == nil || ext.ContainingMessage().FullName() != "google.protobuf.FeatureSet" {
		return fmt.Errorf("Extension %s is not an extension of google.protobuf.FeatureSet.", ext.FullName())
	}
	if ext.Number() < 1000 || ext.Number() > 10000 {
		return fmt.Errorf("\"google.protobuf.FeatureSet\" does not declare %d as an extension number.", ext.Number())
	}
	if ext.Message() == nil || ext.Kind() != protoreflect.MessageKind {
		return fmt.Errorf("FeatureSet extension %s is not of message type.  Feature extensions should always use messages to allow for evolution.", ext.FullName())
	}
	if ext.Cardinality() == protoreflect.Repeated {
		return fmt.Errorf("Only singular features extensions are supported.  Found repeated extension %s", ext.FullName())
	}
	msg := ext.Message()
	if msg.Extensions().Len() > 0 || msg.ExtensionRanges().Len() > 0 {
		return fmt.Errorf("Nested extensions in feature extension %s are not supported.", ext.FullName())
	}
	return nil
}

func validateFeatureMessage(md protoreflect.MessageDescriptor) error {
	if md.Oneofs().Len() > 0 {
		return fmt.Errorf("Type %s contains unsupported oneof feature fields.", md.FullName())
	}
	fields := md.Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		fullName := string(fd.FullName())
		if fd.Cardinality() == protoreflect.Required {
			return fmt.Errorf("Feature field %s is an unsupported required field.", fullName)
		}
		if fd.Cardinality() == protoreflect.Repeated {
			return fmt.Errorf("Feature field %s is an unsupported repeated field.", fullName)
		}
		if fd.Kind() != protoreflect.BoolKind && fd.Kind() != protoreflect.EnumKind {
			return fmt.Errorf("Feature field %s is not an enum or boolean.", fullName)
		}
		fopts, _ := fd.Options().(*descriptorpb.FieldOptions)
		if len(fopts.GetTargets()) == 0 {
			return fmt.Errorf("Feature field %s has no target specified.", fullName)
		}
		if fopts.GetFeatureSupport() == nil {
			return fmt.Errorf("Feature field %s has no feature support specified.", fullName)
		}
		support := fopts.GetFeatureSupport()
		if support.EditionIntroduced == nil {
			return fmt.Errorf("Feature field %s does not specify the edition it was introduced in.", fullName)
		}
		if err := ValidateFeatureSupport(support, fullName); err != nil {
			return err
		}
		if fd.Kind() == protoreflect.EnumKind && fd.Enum() != nil {
			vals := fd.Enum().Values()
			for j := range vals.Len() {
				if err := ValidateEnumValueFeatureSupport(support, vals.Get(j), fullName); err != nil {
					return err
				}
			}
		}

		hasLegacy := false
		for _, d := range fopts.GetEditionDefaults() {
			ded := FromProto(d.GetEdition())
			if ded == Legacy {
				hasLegacy = true
			}
			if ded < Edition2023 {
				continue
			}
			if ded < FromProto(support.GetEditionIntroduced()) {
				return fmt.Errorf("Feature field %s has a default specified for edition %s, before it was introduced.", fullName, ded.ShortName())
			}
			if support.EditionRemoved != nil && ded > FromProto(support.GetEditionRemoved()) {
				return fmt.Errorf("Feature field %s has a default specified for edition %s, after it was removed.", fullName, ded.ShortName())
			}
		}
		if !hasLegacy {
			return fmt.Errorf("Feature field %s has no default specified for EDITION_LEGACY, before it was introduced.", fullName)
		}
	}
	return nil
}

func collectRelevantEditions(md protoreflect.MessageDescriptor, maximum Edition, dst map[Edition]struct{}) {
	maybeAdd := func(ed Edition) {
		if ed <= maximum || ed == Unstable {
			dst[ed] = struct{}{}
		}
	}
	fields := md.Fields()
	for i := range fields.Len() {
		fopts, _ := fields.Get(i).Options().(*descriptorpb.FieldOptions)
		if fopts == nil {
			continue
		}
		if fs := fopts.GetFeatureSupport(); fs != nil {
			maybeAdd(FromProto(fs.GetEditionIntroduced()))
			if fs.EditionRemoved != nil {
				maybeAdd(FromProto(fs.GetEditionRemoved()))
			}
		}
		for _, def := range fopts.GetEditionDefaults() {
			maybeAdd(FromProto(def.GetEdition()))
		}
	}
}

func fillMessageDefaults(ed Edition, fixed, overridable protoreflect.Message) error {
	md := fixed.Descriptor()
	fields := md.Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		fopts, _ := fd.Options().(*descriptorpb.FieldOptions)
		target := overridable
		if support := fopts.GetFeatureSupport(); support != nil {
			if (support.EditionIntroduced != nil && ed < FromProto(support.GetEditionIntroduced())) ||
				(support.EditionRemoved != nil && ed >= FromProto(support.GetEditionRemoved())) {
				target = fixed
			}
		}
		target.Clear(fd)

		defs := slices.Clone(fopts.GetEditionDefaults())
		slices.SortStableFunc(defs, func(a, b *descriptorpb.FieldOptions_EditionDefault) int {
			return cmp.Compare(a.GetEdition(), b.GetEdition())
		})

		matchedIdx := -1
		for idx, d := range defs {
			if FromProto(d.GetEdition()) <= ed {
				matchedIdx = idx
			} else {
				break
			}
		}
		if matchedIdx < 0 {
			return fmt.Errorf("No valid default found for edition %s in feature field %s", ed.ShortName(), fd.FullName())
		}

		rawVal := defs[matchedIdx].GetValue()
		parsedVal, err := parseFeatureDefaultScalar(fd, rawVal)
		if err != nil {
			return fmt.Errorf("Parsing error in edition_defaults for feature field %s. Could not parse: %s", fd.FullName(), rawVal)
		}
		target.Set(fd, parsedVal)
	}
	return nil
}

func parseFeatureDefaultScalar(fd protoreflect.FieldDescriptor, raw string) (protoreflect.Value, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return protoreflect.Value{}, fmt.Errorf("empty value")
	}
	switch fd.Kind() {
	case protoreflect.BoolKind:
		switch s {
		case "true", "True", "t", "1":
			return protoreflect.ValueOfBool(true), nil
		case "false", "False", "f", "0":
			return protoreflect.ValueOfBool(false), nil
		default:
			return protoreflect.Value{}, fmt.Errorf("invalid bool %q", raw)
		}
	case protoreflect.EnumKind:
		ed := fd.Enum()
		if token.IsIdent(s) {
			if ev := ed.Values().ByName(protoreflect.Name(s)); ev != nil {
				return protoreflect.ValueOfEnum(ev.Number()), nil
			}
		}
		neg := strings.HasPrefix(s, "-")
		digits := s
		if neg {
			digits = s[1:]
		}
		var maxMag uint64 = math.MaxInt32
		if neg {
			maxMag = -math.MinInt32
		}
		if digits != "" && digits != "0x" && digits != "0X" {
			if mag, ok := token.ParseUintLiteral(digits, maxMag); ok {
				var signed int64
				if neg {
					signed = -int64(mag)
				} else {
					signed = int64(mag)
				}
				num := protoreflect.EnumNumber(signed)
				if !ed.IsClosed() || ed.Values().ByNumber(num) != nil {
					return protoreflect.ValueOfEnum(num), nil
				}
			}
		}
		return protoreflect.Value{}, fmt.Errorf("invalid enum %q", raw)
	default:
		return protoreflect.Value{}, fmt.Errorf("unsupported kind %v", fd.Kind())
	}
}
