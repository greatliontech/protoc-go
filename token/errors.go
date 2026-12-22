package token

import (
	"errors"
	"fmt"
)

// ErrInvalidEscape is wrapped by *UnescapeError whenever CUnescapeBytes
// rejects a malformed or out-of-range C escape sequence.
var ErrInvalidEscape = errors.New("token: invalid escape sequence")

// UnescapeError describes a C-escape decoding failure at a specific byte
// offset in the escaped input string.
type UnescapeError struct {
	// Offset is the 0-based byte offset of the offending '\' in the input.
	Offset int
	// Reason describes the specific escape failure.
	Reason string
	// Err is the underlying sentinel error (typically ErrInvalidEscape).
	Err error
}

// Error formats the byte offset and reason for the invalid escape sequence.
func (e *UnescapeError) Error() string {
	if e == nil {
		return ""
	}
	reason := e.Reason
	if reason == "" && e.Err != nil {
		reason = e.Err.Error()
	}
	if reason == "" {
		reason = "invalid escape sequence"
	}
	return fmt.Sprintf("token: offset %d: %s", e.Offset, reason)
}

// Unwrap returns the underlying sentinel error so errors.Is matches
// ErrInvalidEscape.
func (e *UnescapeError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func unescapeErr(offset int, reason string) error {
	return &UnescapeError{
		Offset: offset,
		Reason: reason,
		Err:    ErrInvalidEscape,
	}
}
