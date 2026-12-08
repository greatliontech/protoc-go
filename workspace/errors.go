// Package workspace provides concurrency-safe immutable workspace snapshots,
// content-addressed CST and FileSummary incremental compilation firewalls, and
// protocol-free language-intelligence queries over byte offsets and spans.
package workspace

import "fmt"

type sentinelError string

func (e sentinelError) Error() string { return string(e) }

const (
	// ErrAlreadyExists is returned by Snapshot.Create when the target path
	// already exists in the snapshot.
	ErrAlreadyExists sentinelError = "workspace: file already exists"

	// ErrReadOnly is returned by Snapshot.Rename, Snapshot.Create, or
	// Snapshot.Delete when an operation attempts to modify a read-only
	// dependency or embedded well-known type.
	ErrReadOnly sentinelError = "workspace: target file is read-only"

	// ErrInvalidName is returned by Snapshot.Rename when the replacement
	// identifier or package name is not lexically valid.
	ErrInvalidName sentinelError = "workspace: invalid replacement identifier"

	// ErrRenameTarget is returned by Snapshot.Rename when the cursor does not
	// point at a renameable declaration, reference, or package header.
	ErrRenameTarget sentinelError = "workspace: no renameable symbol at offset"

	// ErrRenameConflict is returned by Snapshot.Rename when renaming would
	// collide with an existing declaration, reserved name, C++ sibling enum
	// value, or inner-scope shadow.
	ErrRenameConflict sentinelError = "workspace: rename causes a symbol collision"
)

// RenameError describes a structured failure while planning a cross-file rename.
type RenameError struct {
	Path   string
	Target string
	Reason string
	Err    error
}

// Error formats e as a human-readable message.
func (e *RenameError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Target != "" && e.Path != "" {
		return fmt.Sprintf("workspace rename %s (%s): %s", e.Target, e.Path, e.Reason)
	}
	if e.Path != "" {
		return fmt.Sprintf("workspace rename (%s): %s", e.Path, e.Reason)
	}
	return fmt.Sprintf("workspace rename: %s", e.Reason)
}

// Unwrap returns the underlying sentinel error (such as ErrReadOnly,
// ErrInvalidName, ErrRenameTarget, or ErrRenameConflict).
func (e *RenameError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
