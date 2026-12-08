// Package source defines pure virtual forward-slash source resolution seams and
// in-memory/io-fs adapters for Protocol Buffers compilation and workspaces.
package source

import "fmt"

type sentinelError string

func (e sentinelError) Error() string { return string(e) }

const (
	// ErrNotFound indicates that a canonical virtual import path does not exist
	// in a Resolver.
	ErrNotFound sentinelError = "source: file not found"

	// ErrInvalidPath indicates that a virtual import path violates canonical
	// forward-slash path rules.
	ErrInvalidPath sentinelError = "source: invalid canonical path"
)

// PathError describes why a virtual import path was rejected as non-canonical.
type PathError struct {
	Path   string
	Reason string
}

// Error formats the invalid path diagnostic.
func (e *PathError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("source: invalid path %q: %s", e.Path, e.Reason)
}

// Unwrap returns ErrInvalidPath so errors.Is(err, ErrInvalidPath) succeeds.
func (e *PathError) Unwrap() error {
	return ErrInvalidPath
}
