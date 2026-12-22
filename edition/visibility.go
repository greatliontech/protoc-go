package edition

import (
	"fmt"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

const maxRegularFieldEnd = 536870912

// EffectiveVisibility computes the effective SymbolVisibility of a message or
// enum declaration given its explicitly authored visibility modifier (or
// VISIBILITY_UNSET), whether it is nested inside a message, and the enclosing
// file's resolved default_symbol_visibility feature.
func EffectiveVisibility(
	explicit descriptorpb.SymbolVisibility,
	isNested bool,
	defaultVis descriptorpb.FeatureSet_VisibilityFeature_DefaultSymbolVisibility,
) descriptorpb.SymbolVisibility {
	if explicit != descriptorpb.SymbolVisibility_VISIBILITY_UNSET {
		return explicit
	}
	switch defaultVis {
	case descriptorpb.FeatureSet_VisibilityFeature_EXPORT_ALL:
		return descriptorpb.SymbolVisibility_VISIBILITY_EXPORT
	case descriptorpb.FeatureSet_VisibilityFeature_EXPORT_TOP_LEVEL:
		if isNested {
			return descriptorpb.SymbolVisibility_VISIBILITY_LOCAL
		}
		return descriptorpb.SymbolVisibility_VISIBILITY_EXPORT
	case descriptorpb.FeatureSet_VisibilityFeature_LOCAL_ALL,
		descriptorpb.FeatureSet_VisibilityFeature_STRICT:
		return descriptorpb.SymbolVisibility_VISIBILITY_LOCAL
	default:
		return descriptorpb.SymbolVisibility_VISIBILITY_EXPORT
	}
}

// IsEnumNamespaceMessage reports whether a message qualifies for the STRICT
// enum-namespace container exception:
//  1. It is a top-level message (not nested inside another message),
//  2. Its effective visibility is VISIBILITY_LOCAL,
//  3. It is not a MessageSet message, and
//  4. Its sole reserved_range is `1 to max` (start == 1, exclusive end == 536870912).
func IsEnumNamespaceMessage(
	isTopLevel bool,
	effectiveVis descriptorpb.SymbolVisibility,
	isMessageSet bool,
	reservedRanges []*descriptorpb.DescriptorProto_ReservedRange,
) bool {
	if !isTopLevel || isMessageSet {
		return false
	}
	if effectiveVis != descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
		return false
	}
	if len(reservedRanges) != 1 {
		return false
	}
	r := reservedRanges[0]
	return r.GetStart() == 1 && r.GetEnd() == maxRegularFieldEnd
}

// CheckStrictNestedMessageExport validates that a nested message does not carry
// an explicit `export` modifier when default_symbol_visibility resolves to STRICT.
func CheckStrictNestedMessageExport(
	fullName protoreflect.FullName,
	isNested bool,
	explicit descriptorpb.SymbolVisibility,
	defaultVis descriptorpb.FeatureSet_VisibilityFeature_DefaultSymbolVisibility,
) error {
	if !isNested || defaultVis != descriptorpb.FeatureSet_VisibilityFeature_STRICT {
		return nil
	}
	if explicit == descriptorpb.SymbolVisibility_VISIBILITY_EXPORT {
		return &Error{
			Symbol:  string(fullName),
			Message: fmt.Sprintf("%q is a nested message and cannot be `export` with STRICT default_symbol_visibility. It must be moved to top-level, ideally in its own file in order to be `export`.", string(fullName)),
			Err:     ErrStrictVisibility,
		}
	}
	return nil
}

// CheckStrictNestedEnumExport validates that a nested enum marked `export` under
// STRICT default_symbol_visibility resides inside a qualifying enum-namespace message.
func CheckStrictNestedEnumExport(
	enumFullName protoreflect.FullName,
	parentName protoreflect.Name,
	isNested bool,
	explicit descriptorpb.SymbolVisibility,
	defaultVis descriptorpb.FeatureSet_VisibilityFeature_DefaultSymbolVisibility,
	parentIsEnumNamespace bool,
) error {
	if !isNested || defaultVis != descriptorpb.FeatureSet_VisibilityFeature_STRICT {
		return nil
	}
	if explicit != descriptorpb.SymbolVisibility_VISIBILITY_EXPORT || parentIsEnumNamespace {
		return nil
	}
	return &Error{
		Symbol: string(enumFullName),
		Message: fmt.Sprintf(
			"%q is a nested enum and cannot be marked `export` with STRICT default_symbol_visibility. It must be moved to top-level, ideally in its own file in order to be `export`. For C++ namespacing of enums in a messages use: `local message %s { export enum %s {...} reserved 1 to max; }`",
			string(enumFullName),
			string(parentName),
			string(enumFullName),
		),
		Err: ErrStrictVisibility,
	}
}

// VisibilityUsage identifies how a cross-file type reference is used when
// formatting visibility diagnostics.
type VisibilityUsage int

const (
	VisibilityUsageType VisibilityUsage = iota
	VisibilityUsageExtendTarget
)

// CheckCrossFileVisibility verifies that target symbol fullName defined in
// definingFile is accessible from referencingFile.
func CheckCrossFileVisibility(
	fullName protoreflect.FullName,
	definingFile string,
	referencingFile string,
	explicit descriptorpb.SymbolVisibility,
	effective descriptorpb.SymbolVisibility,
	defaultVis descriptorpb.FeatureSet_VisibilityFeature_DefaultSymbolVisibility,
	usage VisibilityUsage,
) error {
	if definingFile == referencingFile || effective == descriptorpb.SymbolVisibility_VISIBILITY_EXPORT {
		return nil
	}
	var usageText string
	if usage == VisibilityUsageExtendTarget {
		usageText = "target of extend "
	}
	var reason string
	if explicit == descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
		reason = "It is explicitly marked 'local'"
	} else {
		reason = fmt.Sprintf("It defaulted to local from file-level 'option features.default_symbol_visibility = '%s';", defaultVis.String())
	}
	return &Error{
		Symbol: string(fullName),
		Message: fmt.Sprintf(
			"Symbol %q, defined in %q %sis not visible from %q. %s and cannot be accessed outside its own file",
			string(fullName),
			definingFile,
			usageText,
			referencingFile,
			reason,
		),
		Err: ErrCrossFileVisibility,
	}
}
