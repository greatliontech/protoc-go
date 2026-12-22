package edition

import (
	"errors"
	"fmt"

	"google.golang.org/protobuf/types/descriptorpb"
)

// Domain sentinel errors matched via errors.Is across edition admission,
// FeatureSetDefaults compilation, FeatureSet inheritance, and symbol visibility.
var (
	// ErrUnrecognizedSyntax indicates an unrecognized syntax header literal or
	// FileDescriptorProto.syntax value.
	ErrUnrecognizedSyntax = errors.New("edition: unrecognized syntax")

	// ErrUnknownEdition indicates an unknown edition identifier in an edition header.
	ErrUnknownEdition = errors.New("edition: unknown edition")

	// ErrUnsupportedEdition indicates an edition outside the supported admission window.
	ErrUnsupportedEdition = errors.New("edition: unsupported edition")

	// ErrInvalidFeatureDefaults indicates a malformed, out-of-order, missing, or
	// unparseable FeatureSetDefaults or edition_defaults specification.
	ErrInvalidFeatureDefaults = errors.New("edition: invalid feature defaults")

	// ErrInvalidFeatureSchema indicates a FeatureSet message or extension
	// violating structural schema rules.
	ErrInvalidFeatureSchema = errors.New("edition: invalid feature schema")

	// ErrInvalidFeatureSupport indicates a missing or inconsistent
	// FieldOptions.FeatureSupport lifecycle annotation.
	ErrInvalidFeatureSupport = errors.New("edition: invalid feature support")

	// ErrUnknownFeatureValue indicates a core FeatureSet field resolving to an
	// unknown or zero enum value.
	ErrUnknownFeatureValue = errors.New("edition: unknown feature value")

	// ErrStrictVisibility indicates an explicit nested export forbidden under
	// STRICT default_symbol_visibility.
	ErrStrictVisibility = errors.New("edition: strict visibility violation")

	// ErrCrossFileVisibility indicates a cross-file reference to a file-local symbol.
	ErrCrossFileVisibility = errors.New("edition: cross-file visibility violation")
)

// Error describes a structured failure during edition parsing, admission,
// feature-default compilation, feature inheritance, or visibility checking.
type Error struct {
	// Edition is the relevant descriptorpb.Edition when known at the failure site.
	Edition descriptorpb.Edition
	// Symbol is the full name of the offending message, enum, enum value, or
	// extension declaration when known.
	Symbol string
	// Field is the offending feature or option field name when known.
	Field string
	// Message holds the verbatim diagnostic text preserved for compiler parity.
	Message string
	// Err is the domain sentinel classifying this failure.
	Err error
	// Cause is any underlying wire, reflection, or scalar-parse error.
	Cause error
}

// Error returns e.Message verbatim when non-empty, falling back to e.Err or
// e.Cause when Message is omitted.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return ""
}

// Unwrap returns the non-nil domain sentinel and underlying cause so errors.Is
// and errors.As traverse both chains.
func (e *Error) Unwrap() []error {
	if e == nil {
		return nil
	}
	switch {
	case e.Err != nil && e.Cause != nil:
		return []error{e.Err, e.Cause}
	case e.Err != nil:
		return []error{e.Err}
	case e.Cause != nil:
		return []error{e.Cause}
	default:
		return nil
	}
}

func unknownFeatureValueError(field, unknownName string) error {
	return &Error{
		Field:   field,
		Message: fmt.Sprintf("Feature field `%s` must resolve to a known value, found %s", field, unknownName),
		Err:     ErrUnknownFeatureValue,
	}
}
