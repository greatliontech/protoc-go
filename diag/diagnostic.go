// Package diag provides immutable structured syntax and semantic diagnostics,
// secondary labeled spans, deterministic ordering, and 1-based Tab-8 human
// formatting with zero Protocol Buffers runtime dependencies.
package diag

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/span"
)

// Severity classifies whether a Diagnostic blocks compilation or reports a
// non-fatal warning.
type Severity uint8

const (
	// SeverityError indicates a syntax or semantic violation.
	SeverityError Severity = iota

	// SeverityWarning indicates a non-fatal advisory (such as a deprecated
	// feature/option or unused import).
	SeverityWarning
)

// String returns "error" or "warning".
func (s Severity) String() string {
	switch s {
	case SeverityError:
		return "error"
	case SeverityWarning:
		return "warning"
	default:
		return fmt.Sprintf("Severity(%d)", uint8(s))
	}
}

// Code is a stable machine-readable diagnostic identifier (for example
// "lex.unterminated_string" or "syntax.expected_semicolon").
type Code string

// Label attaches a secondary explanatory note to a Span (optionally in another
// File during cross-file semantic linking, where an empty File refers to the
// enclosing Diagnostic.File).
type Label struct {
	File    string
	Span    span.Span
	Message string
}

// Diagnostic represents a structured compiler diagnostic.
type Diagnostic struct {
	Severity Severity
	Code     Code
	File     string
	Span     span.Span
	Message  string
	Labels   []Label
}

// Clone returns a deep copy of d with its Labels slice cloned so callers
// cannot mutate shared diagnostic state.
func (d Diagnostic) Clone() Diagnostic {
	d.Labels = slices.Clone(d.Labels)
	return d
}

// Format renders d (and any secondary Labels) using 1-based Tab-8
// line/column coordinates when idx is non-nil and matches d.File.
func (d Diagnostic) Format(idx *span.LineIndex) string {
	return d.FormatWithIndex(func(file string) *span.LineIndex {
		if file == d.File {
			return idx
		}
		return nil
	})
}

// FormatWithIndex renders d and its secondary Labels, resolving each file's
// LineIndex via lookup (which may be nil or return nil when unavailable).
func (d Diagnostic) FormatWithIndex(lookup func(file string) *span.LineIndex) string {
	var b strings.Builder
	var primaryIdx *span.LineIndex
	if lookup != nil {
		primaryIdx = lookup(d.File)
	}
	b.WriteString(formatSpanLocation(d.File, d.Span, primaryIdx))
	b.WriteString(": ")
	b.WriteString(d.Severity.String())
	b.WriteString(": ")
	b.WriteString(d.Message)

	for _, lbl := range d.Labels {
		lblFile := lbl.File
		if lblFile == "" {
			lblFile = d.File
		}
		var lblIdx *span.LineIndex
		if lookup != nil {
			lblIdx = lookup(lblFile)
		}
		b.WriteString("\n  ")
		b.WriteString(formatSpanLocation(lblFile, lbl.Span, lblIdx))
		b.WriteString(": note: ")
		b.WriteString(lbl.Message)
	}
	return b.String()
}

func formatSpanLocation(file string, sp span.Span, idx *span.LineIndex) string {
	if idx != nil {
		if pos, ok := idx.OffsetToPos(sp.Start); ok {
			return span.FormatLocation(file, pos)
		}
	}
	if file == "" {
		return sp.String()
	}
	return file + ":" + sp.String()
}

// Compare defines a deterministic total order over Diagnostic values:
// File, Span.Start, Span.End, Severity (errors before warnings), Code,
// Message, and Labels.
func Compare(a, b Diagnostic) int {
	if c := cmp.Compare(a.File, b.File); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Span.Start, b.Span.Start); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Span.End, b.Span.End); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Severity, b.Severity); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Code, b.Code); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Message, b.Message); c != 0 {
		return c
	}
	return slices.CompareFunc(a.Labels, b.Labels, compareLabel)
}

func compareLabel(a, b Label) int {
	if c := cmp.Compare(a.File, b.File); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Span.Start, b.Span.Start); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Span.End, b.Span.End); c != 0 {
		return c
	}
	return cmp.Compare(a.Message, b.Message)
}
