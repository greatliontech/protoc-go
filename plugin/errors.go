// Package plugin provides target-language-neutral Protocol Buffers code-generator
// plugin request projection, isolated descriptor hydration, output authoring,
// capability enforcement, and insertion-point splicing over pure virtual streams
// and byte slices.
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
}

// Error formats e with any non-empty plugin, file, and insertion-point context.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	prefix := "plugin"
	if e.Plugin != "" {
		prefix = e.Plugin
	}
	reason := e.Reason
	if reason == "" && e.Err != nil {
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

// Unwrap returns the underlying sentinel or wrapped error.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
