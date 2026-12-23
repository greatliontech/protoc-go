package plugin

import "fmt"

type sentinelError string

func (e sentinelError) Error() string { return string(e) }

const (
	// ErrInvalidRequest indicates a nil or malformed CodeGeneratorRequest.
	ErrInvalidRequest sentinelError = "plugin: invalid CodeGeneratorRequest"

	// ErrInvalidResponse indicates a nil or structurally invalid CodeGeneratorResponse.
	ErrInvalidResponse sentinelError = "plugin: invalid CodeGeneratorResponse"

	// ErrUnsupportedFeature indicates that generated targets require a capability
	// flag (such as FEATURE_PROTO3_OPTIONAL or FEATURE_SUPPORTS_EDITIONS) not
	// advertised in CodeGeneratorResponse.supported_features.
	ErrUnsupportedFeature sentinelError = "plugin: unsupported feature"

	// ErrUnsupportedEdition indicates that a generated Editions target falls
	// outside the plugin's advertised [minimum_edition, maximum_edition] range.
	ErrUnsupportedEdition sentinelError = "plugin: unsupported edition"

	// ErrDuplicateFile indicates that a CodeGeneratorResponse attempted to open
	// and write the same non-insertion output file more than once.
	ErrDuplicateFile sentinelError = "plugin: duplicate generated file"

	// ErrInsertionTarget indicates an insertion chunk targeting an output file
	// that has not been created yet.
	ErrInsertionTarget sentinelError = "plugin: insertion target file does not exist"

	// ErrInsertionPoint indicates that the requested @@protoc_insertion_point(NAME)
	// marker does not appear in the target output file.
	ErrInsertionPoint sentinelError = "plugin: insertion point not found"

	// ErrGeneratorFailure indicates that CodeGeneratorResponse.error reported a
	// generator-level failure.
	ErrGeneratorFailure sentinelError = "plugin: code generator reported error"
)

// Error describes a structured plugin protocol, capability, or insertion error.
type Error struct {
	Plugin         string
	File           string
	InsertionPoint string
	Reason         string
	Err            error
	Cause          error
}

// Error formats e with any non-empty plugin, file, insertion-point, reason, and
// underlying cause context.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	prefix := "plugin"
	if e.Plugin != "" {
		prefix = e.Plugin
	}
	var reason string
	switch {
	case e.Reason != "" && e.Cause != nil:
		reason = e.Reason + ": " + e.Cause.Error()
	case e.Reason != "":
		reason = e.Reason
	case e.Cause != nil:
		reason = e.Cause.Error()
	case e.Err != nil:
		reason = e.Err.Error()
	}
	if e.File != "" && e.InsertionPoint != "" {
		if reason != "" {
			return fmt.Sprintf("%s: %s (insertion_point %q): %s", prefix, e.File, e.InsertionPoint, reason)
		}
		return fmt.Sprintf("%s: %s (insertion_point %q)", prefix, e.File, e.InsertionPoint)
	}
	if e.File != "" {
		if reason != "" {
			return fmt.Sprintf("%s: %s: %s", prefix, e.File, reason)
		}
		return fmt.Sprintf("%s: %s", prefix, e.File)
	}
	if reason != "" {
		return fmt.Sprintf("%s: %s", prefix, reason)
	}
	return prefix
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
