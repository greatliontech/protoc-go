// Package format rewrites valid Protocol Buffers source files across Proto2,
// Proto3, Edition 2023, Edition 2024, and Edition 2026 into a single
// zero-configuration canonical form directly from the lossless concrete syntax
// tree, preserving compiled descriptor semantics and 100% of comments.
package format

import (
	"strings"

	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/span"
)

type sentinelError string

func (e sentinelError) Error() string { return string(e) }

// ErrParse is matched via errors.Is when formatting refuses an input containing
// lexical or syntax errors.
const ErrParse sentinelError = "format: input has syntax errors"

// ParseError reports structured syntax diagnostics for an input refused by
// Format, FormatWithOptions, or FormatTree.
type ParseError struct {
	// File is the virtual source path associated with the parsed input.
	File string

	// Diagnostics holds the error-severity diagnostics in deterministic order.
	Diagnostics []diag.Diagnostic

	// LineIndex optionally maps byte offsets in Diagnostics to 1-based Tab-8
	// line and column coordinates when rendering Error().
	LineIndex *span.LineIndex
}

// Error formats every diagnostic using 1-based Tab-8 coordinates when LineIndex
// is available, prefixed by ErrParse when Diagnostics is empty.
func (e *ParseError) Error() string {
	if e == nil {
		return ErrParse.Error()
	}
	if len(e.Diagnostics) == 0 {
		if e.File != "" {
			return e.File + ": " + ErrParse.Error()
		}
		return ErrParse.Error()
	}
	var b strings.Builder
	for i, d := range e.Diagnostics {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(d.Format(e.LineIndex))
	}
	return b.String()
}

// Unwrap returns ErrParse so callers can test errors.Is(err, format.ErrParse).
func (e *ParseError) Unwrap() error {
	return ErrParse
}
