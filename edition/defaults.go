package edition

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/encoding/protowire"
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
		return nil, &Error{
			Edition: opts.MinimumEdition.ToProto(),
			Message: fmt.Sprintf(
				"Invalid edition range, edition %s is newer than edition %s",
				opts.MinimumEdition.ShortName(),
				opts.MaximumEdition.ShortName(),
			),
			Err: ErrInvalidFeatureDefaults,
		}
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
		return nil, &Error{
			Edition: first.ToProto(),
			Message: fmt.Sprintf("Minimum edition %s is not EDITION_LEGACY", first.ShortName()),
			Err:     ErrInvalidFeatureDefaults,
		}
	}
	if editions[0] > opts.MinimumEdition {
		return nil, &Error{
			Edition: opts.MinimumEdition.ToProto(),
			Message: fmt.Sprintf(
				"Minimum edition %s is earlier than the oldest valid edition %s",
				opts.MinimumEdition.ShortName(),
				editions[0].ShortName(),
			),
			Err: ErrInvalidFeatureDefaults,
		}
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
			return nil, &Error{
				Edition: ed.ToProto(),
				Message: fmt.Sprintf("edition: marshaling fixed_features for %s: %v", ed.ShortName(), err),
				Err:     ErrInvalidFeatureDefaults,
				Cause:   err,
			}
		}
		overWire, err := marshalOpts.Marshal(overDyn)
		if err != nil {
			return nil, &Error{
				Edition: ed.ToProto(),
				Message: fmt.Sprintf("edition: marshaling overridable_features for %s: %v", ed.ShortName(), err),
				Err:     ErrInvalidFeatureDefaults,
				Cause:   err,
			}
		}

		fixedPB := &descriptorpb.FeatureSet{}
		if err := unmarshalOpts.Unmarshal(fixedWire, fixedPB); err != nil {
			return nil, &Error{
				Edition: ed.ToProto(),
				Message: fmt.Sprintf("edition: unmarshaling fixed_features for %s: %v", ed.ShortName(), err),
				Err:     ErrInvalidFeatureDefaults,
				Cause:   err,
			}
		}
		fixedPB, err = mergeFeatureSetsRaw(fixedPB)
		if err != nil {
			return nil, err
		}
		overPB := &descriptorpb.FeatureSet{}
		if err := unmarshalOpts.Unmarshal(overWire, overPB); err != nil {
			return nil, &Error{
				Edition: ed.ToProto(),
				Message: fmt.Sprintf("edition: unmarshaling overridable_features for %s: %v", ed.ShortName(), err),
				Err:     ErrInvalidFeatureDefaults,
				Cause:   err,
			}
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
			return &Error{
				Symbol:  fullName,
				Message: fmt.Sprintf("%s was deprecated before it was introduced.", fullName),
				Err:     ErrInvalidFeatureSupport,
			}
		}
		if support.DeprecationWarning == nil {
			return &Error{
				Symbol:  fullName,
				Message: fmt.Sprintf("%s is deprecated but does not specify a deprecation warning.", fullName),
				Err:     ErrInvalidFeatureSupport,
			}
		}
	} else if support.DeprecationWarning != nil {
		return &Error{
			Symbol:  fullName,
			Message: fmt.Sprintf("%s specifies a deprecation warning but is not marked deprecated in any edition.", fullName),
			Err:     ErrInvalidFeatureSupport,
		}
	}

	if support.EditionRemoved != nil {
		if support.EditionDeprecated != nil && support.GetEditionDeprecated() >= support.GetEditionRemoved() {
			return &Error{
				Symbol:  fullName,
				Message: fmt.Sprintf("%s was deprecated after it was removed.", fullName),
				Err:     ErrInvalidFeatureSupport,
			}
		}
		if support.GetEditionRemoved() < support.GetEditionIntroduced() {
			return &Error{
				Symbol:  fullName,
				Message: fmt.Sprintf("%s was removed before it was introduced.", fullName),
				Err:     ErrInvalidFeatureSupport,
			}
		}
		if support.GetEditionIntroduced() != support.GetEditionRemoved() && support.RemovalError == nil {
			return &Error{
				Symbol:  fullName,
				Message: fmt.Sprintf("%s has been removed but does not specify a removal error.", fullName),
				Err:     ErrInvalidFeatureSupport,
			}
		}
	} else if support.RemovalError != nil {
		return &Error{
			Symbol:  fullName,
			Message: fmt.Sprintf("%s specifies a removal error but is not marked removed in any edition.", fullName),
			Err:     ErrInvalidFeatureSupport,
		}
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
		var edErr *Error
		if errors.As(err, &edErr) {
			edErr.Field = fieldFullName
		}
		return err
	}
	if merged.GetEditionIntroduced() < parent.GetEditionIntroduced() {
		return &Error{
			Symbol:  valName,
			Field:   fieldFullName,
			Message: fmt.Sprintf("value %s was introduced before %s was.", valName, fieldFullName),
			Err:     ErrInvalidFeatureSupport,
		}
	}
	if parent.EditionRemoved != nil && merged.GetEditionRemoved() > parent.GetEditionRemoved() {
		return &Error{
			Symbol:  valName,
			Field:   fieldFullName,
			Message: fmt.Sprintf("value %s was removed after %s was.", valName, fieldFullName),
			Err:     ErrInvalidFeatureSupport,
		}
	}
	if parent.EditionDeprecated != nil && merged.GetEditionDeprecated() > parent.GetEditionDeprecated() {
		return &Error{
			Symbol:  valName,
			Field:   fieldFullName,
			Message: fmt.Sprintf("value %s was deprecated after %s was.", valName, fieldFullName),
			Err:     ErrInvalidFeatureSupport,
		}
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
		var sym string
		if ext != nil {
			sym = string(ext.FullName())
		}
		return &Error{
			Symbol:  sym,
			Message: "Unknown extension of google.protobuf.FeatureSet.",
			Err:     ErrInvalidFeatureSchema,
		}
	}
	extSym := string(ext.FullName())
	if ext.ContainingMessage() == nil || ext.ContainingMessage().FullName() != "google.protobuf.FeatureSet" {
		return &Error{
			Symbol:  extSym,
			Message: fmt.Sprintf("Extension %s is not an extension of google.protobuf.FeatureSet.", ext.FullName()),
			Err:     ErrInvalidFeatureSchema,
		}
	}
	if ext.Number() < 1000 || ext.Number() > 10000 {
		return &Error{
			Symbol:  extSym,
			Message: fmt.Sprintf("\"google.protobuf.FeatureSet\" does not declare %d as an extension number.", ext.Number()),
			Err:     ErrInvalidFeatureSchema,
		}
	}
	if ext.Message() == nil || ext.Kind() != protoreflect.MessageKind {
		return &Error{
			Symbol:  extSym,
			Message: fmt.Sprintf("FeatureSet extension %s is not of message type.  Feature extensions should always use messages to allow for evolution.", ext.FullName()),
			Err:     ErrInvalidFeatureSchema,
		}
	}
	if ext.Cardinality() == protoreflect.Repeated {
		return &Error{
			Symbol:  extSym,
			Message: fmt.Sprintf("Only singular features extensions are supported.  Found repeated extension %s", ext.FullName()),
			Err:     ErrInvalidFeatureSchema,
		}
	}
	msg := ext.Message()
	if msg.Extensions().Len() > 0 || msg.ExtensionRanges().Len() > 0 {
		return &Error{
			Symbol:  extSym,
			Message: fmt.Sprintf("Nested extensions in feature extension %s are not supported.", ext.FullName()),
			Err:     ErrInvalidFeatureSchema,
		}
	}
	return nil
}

func validateFeatureMessage(md protoreflect.MessageDescriptor) error {
	msgSym := string(md.FullName())
	if md.Oneofs().Len() > 0 {
		return &Error{
			Symbol:  msgSym,
			Message: fmt.Sprintf("Type %s contains unsupported oneof feature fields.", md.FullName()),
			Err:     ErrInvalidFeatureSchema,
		}
	}
	fields := md.Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		fullName := string(fd.FullName())
		if fd.Cardinality() == protoreflect.Required {
			return &Error{
				Symbol:  msgSym,
				Field:   fullName,
				Message: fmt.Sprintf("Feature field %s is an unsupported required field.", fullName),
				Err:     ErrInvalidFeatureSchema,
			}
		}
		if fd.Cardinality() == protoreflect.Repeated {
			return &Error{
				Symbol:  msgSym,
				Field:   fullName,
				Message: fmt.Sprintf("Feature field %s is an unsupported repeated field.", fullName),
				Err:     ErrInvalidFeatureSchema,
			}
		}
		if fd.Kind() != protoreflect.BoolKind && fd.Kind() != protoreflect.EnumKind {
			return &Error{
				Symbol:  msgSym,
				Field:   fullName,
				Message: fmt.Sprintf("Feature field %s is not an enum or boolean.", fullName),
				Err:     ErrInvalidFeatureSchema,
			}
		}
		fopts, _ := fd.Options().(*descriptorpb.FieldOptions)
		if len(fopts.GetTargets()) == 0 {
			return &Error{
				Symbol:  msgSym,
				Field:   fullName,
				Message: fmt.Sprintf("Feature field %s has no target specified.", fullName),
				Err:     ErrInvalidFeatureSchema,
			}
		}
		if fopts.GetFeatureSupport() == nil {
			return &Error{
				Symbol:  msgSym,
				Field:   fullName,
				Message: fmt.Sprintf("Feature field %s has no feature support specified.", fullName),
				Err:     ErrInvalidFeatureSupport,
			}
		}
		support := fopts.GetFeatureSupport()
		if support.EditionIntroduced == nil {
			return &Error{
				Symbol:  msgSym,
				Field:   fullName,
				Message: fmt.Sprintf("Feature field %s does not specify the edition it was introduced in.", fullName),
				Err:     ErrInvalidFeatureSupport,
			}
		}
		if err := ValidateFeatureSupport(support, fullName); err != nil {
			var edErr *Error
			if errors.As(err, &edErr) {
				edErr.Symbol = msgSym
				edErr.Field = fullName
			}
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
				return &Error{
					Edition: ded.ToProto(),
					Symbol:  msgSym,
					Field:   fullName,
					Message: fmt.Sprintf("Feature field %s has a default specified for edition %s, before it was introduced.", fullName, ded.ShortName()),
					Err:     ErrInvalidFeatureDefaults,
				}
			}
			if support.EditionRemoved != nil && ded > FromProto(support.GetEditionRemoved()) {
				return &Error{
					Edition: ded.ToProto(),
					Symbol:  msgSym,
					Field:   fullName,
					Message: fmt.Sprintf("Feature field %s has a default specified for edition %s, after it was removed.", fullName, ded.ShortName()),
					Err:     ErrInvalidFeatureDefaults,
				}
			}
		}
		if !hasLegacy {
			return &Error{
				Edition: Legacy.ToProto(),
				Symbol:  msgSym,
				Field:   fullName,
				Message: fmt.Sprintf("Feature field %s has no default specified for EDITION_LEGACY, before it was introduced.", fullName),
				Err:     ErrInvalidFeatureDefaults,
			}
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
			return &Error{
				Edition: ed.ToProto(),
				Symbol:  string(md.FullName()),
				Field:   string(fd.FullName()),
				Message: fmt.Sprintf("No valid default found for edition %s in feature field %s", ed.ShortName(), fd.FullName()),
				Err:     ErrInvalidFeatureDefaults,
			}
		}

		rawVal := defs[matchedIdx].GetValue()
		parsedVal, err := parseFeatureDefaultScalar(fd, rawVal)
		if err != nil {
			return &Error{
				Edition: ed.ToProto(),
				Symbol:  string(md.FullName()),
				Field:   string(fd.FullName()),
				Message: fmt.Sprintf("Parsing error in edition_defaults for feature field %s. Could not parse: %s", fd.FullName(), rawVal),
				Err:     ErrInvalidFeatureDefaults,
				Cause:   err,
			}
		}
		target.Set(fd, parsedVal)
	}
	return nil
}

func parseFeatureDefaultScalar(fd protoreflect.FieldDescriptor, raw string) (protoreflect.Value, error) {
	fieldName := string(fd.FullName())
	s := strings.TrimSpace(raw)
	if s == "" {
		return protoreflect.Value{}, &Error{
			Field:   fieldName,
			Message: "empty value",
			Err:     ErrInvalidFeatureDefaults,
		}
	}
	switch fd.Kind() {
	case protoreflect.BoolKind:
		switch s {
		case "true", "True", "t", "1":
			return protoreflect.ValueOfBool(true), nil
		case "false", "False", "f", "0":
			return protoreflect.ValueOfBool(false), nil
		default:
			return protoreflect.Value{}, &Error{
				Field:   fieldName,
				Message: fmt.Sprintf("invalid bool %q", raw),
				Err:     ErrInvalidFeatureDefaults,
			}
		}
	case protoreflect.EnumKind:
		ed := fd.Enum()
		if token.IsIdent(s) {
			if ev := ed.Values().ByName(protoreflect.Name(s)); ev != nil {
				return protoreflect.ValueOfEnum(ev.Number()), nil
			}
		}
		if n, err := parseProtoSignedInt(s, 32); err == nil {
			num := protoreflect.EnumNumber(n)
			if !ed.IsClosed() || ed.Values().ByNumber(num) != nil {
				return protoreflect.ValueOfEnum(num), nil
			}
		}
		return protoreflect.Value{}, &Error{
			Field:   fieldName,
			Message: fmt.Sprintf("invalid enum %q", raw),
			Err:     ErrInvalidFeatureDefaults,
		}
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		n, err := parseProtoSignedInt(s, 32)
		if err != nil {
			return protoreflect.Value{}, err
		}
		return protoreflect.ValueOfInt32(int32(n)), nil
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		n, err := parseProtoSignedInt(s, 64)
		if err != nil {
			return protoreflect.Value{}, err
		}
		return protoreflect.ValueOfInt64(n), nil
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		n, err := parseProtoUnsignedInt(s, math.MaxUint32)
		if err != nil {
			return protoreflect.Value{}, err
		}
		return protoreflect.ValueOfUint32(uint32(n)), nil
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		n, err := parseProtoUnsignedInt(s, math.MaxUint64)
		if err != nil {
			return protoreflect.Value{}, err
		}
		return protoreflect.ValueOfUint64(n), nil
	case protoreflect.FloatKind:
		switch strings.ToLower(s) {
		case "inf", "+inf", "infinity", "+infinity":
			return protoreflect.ValueOfFloat32(float32(math.Inf(1))), nil
		case "-inf", "-infinity":
			return protoreflect.ValueOfFloat32(float32(math.Inf(-1))), nil
		case "nan":
			return protoreflect.ValueOfFloat32(float32(math.NaN())), nil
		}
		if strings.ContainsAny(s, "_pP") {
			return protoreflect.Value{}, &Error{
				Field:   fieldName,
				Message: fmt.Sprintf("invalid float %q", raw),
				Err:     ErrInvalidFeatureDefaults,
			}
		}
		n, err := strconv.ParseFloat(s, 32)
		if err != nil {
			return protoreflect.Value{}, &Error{
				Field:   fieldName,
				Message: fmt.Sprint(err),
				Err:     ErrInvalidFeatureDefaults,
				Cause:   err,
			}
		}
		return protoreflect.ValueOfFloat32(float32(n)), nil
	case protoreflect.DoubleKind:
		switch strings.ToLower(s) {
		case "inf", "+inf", "infinity", "+infinity":
			return protoreflect.ValueOfFloat64(math.Inf(1)), nil
		case "-inf", "-infinity":
			return protoreflect.ValueOfFloat64(math.Inf(-1)), nil
		case "nan":
			return protoreflect.ValueOfFloat64(math.NaN()), nil
		}
		if strings.ContainsAny(s, "_pP") {
			return protoreflect.Value{}, &Error{
				Field:   fieldName,
				Message: fmt.Sprintf("invalid double %q", raw),
				Err:     ErrInvalidFeatureDefaults,
			}
		}
		n, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return protoreflect.Value{}, &Error{
				Field:   fieldName,
				Message: fmt.Sprint(err),
				Err:     ErrInvalidFeatureDefaults,
				Cause:   err,
			}
		}
		return protoreflect.ValueOfFloat64(n), nil
	case protoreflect.StringKind:
		return protoreflect.ValueOfString(raw), nil
	case protoreflect.BytesKind:
		return protoreflect.ValueOfBytes([]byte(raw)), nil
	default:
		return protoreflect.Value{}, &Error{
			Field:   fieldName,
			Message: fmt.Sprintf("unsupported kind %v", fd.Kind()),
			Err:     ErrInvalidFeatureDefaults,
		}
	}
}

func parseProtoSignedInt(s string, bits int) (int64, error) {
	neg := strings.HasPrefix(s, "-")
	digits := s
	if neg {
		digits = s[1:]
	}
	var maxMag uint64
	if bits == 32 {
		if neg {
			maxMag = -math.MinInt32
		} else {
			maxMag = math.MaxInt32
		}
	} else {
		if neg {
			maxMag = 1 << 63
		} else {
			maxMag = math.MaxInt64
		}
	}
	if digits == "" || digits == "0x" || digits == "0X" {
		return 0, &Error{
			Message: fmt.Sprintf("invalid integer %q", s),
			Err:     ErrInvalidFeatureDefaults,
		}
	}
	mag, ok := token.ParseUintLiteral(digits, maxMag)
	if !ok {
		return 0, &Error{
			Message: fmt.Sprintf("invalid integer %q", s),
			Err:     ErrInvalidFeatureDefaults,
		}
	}
	if neg {
		if mag == 1<<63 {
			return math.MinInt64, nil
		}
		return -int64(mag), nil
	}
	return int64(mag), nil
}

func parseProtoUnsignedInt(s string, maxVal uint64) (uint64, error) {
	if s == "" || s == "0x" || s == "0X" {
		return 0, &Error{
			Message: fmt.Sprintf("invalid unsigned integer %q", s),
			Err:     ErrInvalidFeatureDefaults,
		}
	}
	v, ok := token.ParseUintLiteral(s, maxVal)
	if !ok {
		return 0, &Error{
			Message: fmt.Sprintf("invalid unsigned integer %q", s),
			Err:     ErrInvalidFeatureDefaults,
		}
	}
	return v, nil
}

// FeatureParent returns the immediate lexical feature-inheritance parent of d:
// for a non-extension FieldDescriptor belonging to a non-synthetic oneof, its
// ContainingOneof(), otherwise d.Parent().
func FeatureParent(d protoreflect.Descriptor) protoreflect.Descriptor {
	if d == nil {
		return nil
	}
	if fld, ok := d.(protoreflect.FieldDescriptor); ok && !fld.IsExtension() {
		if oo := fld.ContainingOneof(); oo != nil && !oo.IsSynthetic() {
			return oo
		}
	}
	return d.Parent()
}

// ResolveFieldEditionDefault selects the highest FieldOptions.edition_defaults
// entry on fd with edition <= ed and parses its scalar/enum default value.
// When fd declares no edition_defaults entry <= ed, ResolveFieldEditionDefault
// returns (protoreflect.Value{}, false, nil).
func ResolveFieldEditionDefault(fd protoreflect.FieldDescriptor, ed Edition) (protoreflect.Value, bool, error) {
	if fd == nil {
		return protoreflect.Value{}, false, nil
	}
	fo, ok := fd.Options().(*descriptorpb.FieldOptions)
	if !ok || fo == nil {
		return protoreflect.Value{}, false, nil
	}
	edProto := ed.ToProto()
	var best *descriptorpb.FieldOptions_EditionDefault
	for _, def := range fo.GetEditionDefaults() {
		if def.GetEdition() <= edProto && (best == nil || def.GetEdition() >= best.GetEdition()) {
			best = def
		}
	}
	if best == nil {
		return protoreflect.Value{}, false, nil
	}
	v, err := parseFeatureDefaultScalar(fd, best.GetValue())
	if err != nil {
		var sym string
		if cm := fd.ContainingMessage(); cm != nil {
			sym = string(cm.FullName())
		}
		return protoreflect.Value{}, true, &Error{
			Edition: ed.ToProto(),
			Symbol:  sym,
			Field:   string(fd.FullName()),
			Message: fmt.Sprintf("edition_defaults for %s: %v", fd.FullName(), err),
			Err:     ErrInvalidFeatureDefaults,
			Cause:   err,
		}
	}
	return v, true, nil
}

// ResolveCustomFeatureValue resolves the effective value of subfield sf on
// FeatureSet extension extDesc for descriptor elem at file edition ed:
//  1. Explicit `features.(ext)` override on elem (in Editions files, across
//     typed extensions, dynamic extensions, and unknown wire fields).
//  2. Legacy `[ctype = CORD]` -> `(pb.cpp).string_type = CORD` synthesis on
//     fields in Proto2, Proto3, and Edition 2023.
//  3. Outward lexical parent chain (`FeatureParent`) in Editions files.
//  4. Highest `edition_defaults` entry `<= ed` on sf (`hasValue == false` when
//     neither an explicit override nor an `edition_defaults <= ed` entry exists).
func ResolveCustomFeatureValue(
	elem protoreflect.Descriptor,
	ed Edition,
	extDesc protoreflect.ExtensionDescriptor,
	sf protoreflect.FieldDescriptor,
) (protoreflect.Value, bool, error) {
	if extDesc == nil || sf == nil {
		return protoreflect.Value{}, false, nil
	}
	isEditions := elem != nil && elem.ParentFile() != nil && elem.ParentFile().Syntax() == protoreflect.Editions
	if isEditions {
		if expVal, ok := extractExplicitCustomFeatureOn(elem, extDesc, sf); ok {
			return expVal, true, nil
		}
	}
	if fld, isField := elem.(protoreflect.FieldDescriptor); isField &&
		ed <= Edition2023 &&
		extDesc.FullName() == "pb.cpp" &&
		sf.Name() == "string_type" &&
		sf.Kind() == protoreflect.EnumKind {
		if fopts, ok := fld.Options().(*descriptorpb.FieldOptions); ok &&
			fopts != nil && fopts.Ctype != nil && fopts.GetCtype() == descriptorpb.FieldOptions_CORD {
			if ev := sf.Enum().Values().ByName("CORD"); ev != nil {
				return protoreflect.ValueOfEnum(ev.Number()), true, nil
			}
		}
	}
	if isEditions && elem != nil {
		for cur := FeatureParent(elem); cur != nil; cur = FeatureParent(cur) {
			if expVal, ok := extractExplicitCustomFeatureOn(cur, extDesc, sf); ok {
				return expVal, true, nil
			}
		}
	}
	defVal, hasDef, err := ResolveFieldEditionDefault(sf, ed)
	if err != nil {
		return protoreflect.Value{}, false, err
	}
	if hasDef {
		return defVal, true, nil
	}
	return protoreflect.Value{}, false, nil
}

func extractExplicitCustomFeatureOn(
	cur protoreflect.Descriptor,
	extDesc protoreflect.ExtensionDescriptor,
	sf protoreflect.FieldDescriptor,
) (protoreflect.Value, bool) {
	if cur == nil {
		return protoreflect.Value{}, false
	}
	opts := cur.Options()
	if opts == nil {
		return protoreflect.Value{}, false
	}
	om := opts.ProtoReflect()
	featField := om.Descriptor().Fields().ByName("features")
	if featField == nil || !om.Has(featField) {
		return protoreflect.Value{}, false
	}
	fm := om.Get(featField).Message()
	var matchedMsg protoreflect.Message
	fm.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if fd.IsExtension() && fd.Number() == extDesc.Number() && fd.Kind() == protoreflect.MessageKind && !fd.IsList() {
			matchedMsg = v.Message()
			return false
		}
		return true
	})
	if matchedMsg != nil {
		if tf := matchedMsg.Descriptor().Fields().ByNumber(sf.Number()); tf != nil && matchedMsg.Has(tf) {
			return matchedMsg.Get(tf), true
		}
		return protoreflect.Value{}, false
	}
	raw := fm.GetUnknown()
	var mergedSub []byte
	for len(raw) > 0 {
		num, wtyp, tagLen := protowire.ConsumeTag(raw)
		if tagLen < 0 {
			break
		}
		raw = raw[tagLen:]
		if num == extDesc.Number() && wtyp == protowire.BytesType {
			sub, n := protowire.ConsumeBytes(raw)
			if n < 0 {
				break
			}
			mergedSub = append(mergedSub, sub...)
			raw = raw[n:]
			continue
		}
		valLen := protowire.ConsumeFieldValue(num, wtyp, raw)
		if valLen < 0 {
			break
		}
		raw = raw[valLen:]
	}
	if len(mergedSub) > 0 {
		dynExt := dynamicpb.NewMessage(extDesc.Message())
		if err := (proto.UnmarshalOptions{AllowPartial: true, Resolver: new(protoregistry.Types)}).Unmarshal(mergedSub, dynExt); err == nil {
			if tf := dynExt.Descriptor().Fields().ByNumber(sf.Number()); tf != nil && dynExt.Has(tf) {
				return dynExt.Get(tf), true
			}
		}
	}
	return protoreflect.Value{}, false
}
