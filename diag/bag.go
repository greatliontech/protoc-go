package diag

import (
	"fmt"
	"slices"

	"github.com/greatliontech/protoc-go/span"
)

// Bag collects diagnostics in emission order without aborting on the first
// error. The zero value of Bag is ready for use.
type Bag struct {
	items  []Diagnostic
	errors int
}

// Add appends a defensive copy of d to b.
func (b *Bag) Add(d Diagnostic) {
	if d.Severity == SeverityError {
		b.errors++
	}
	b.items = append(b.items, d.Clone())
}

// AddAll appends defensive copies of every diagnostic in ds to b.
func (b *Bag) AddAll(ds ...Diagnostic) {
	for _, d := range ds {
		b.Add(d)
	}
}

// Errorf appends a formatted SeverityError diagnostic to b.
func (b *Bag) Errorf(file string, sp span.Span, code Code, format string, args ...any) {
	b.Add(Diagnostic{
		Severity: SeverityError,
		Code:     code,
		File:     file,
		Span:     sp,
		Message:  fmt.Sprintf(format, args...),
	})
}

// Warnf appends a formatted SeverityWarning diagnostic to b.
func (b *Bag) Warnf(file string, sp span.Span, code Code, format string, args ...any) {
	b.Add(Diagnostic{
		Severity: SeverityWarning,
		Code:     code,
		File:     file,
		Span:     sp,
		Message:  fmt.Sprintf(format, args...),
	})
}

// Len returns the total number of diagnostics recorded in b.
func (b *Bag) Len() int {
	if b == nil {
		return 0
	}
	return len(b.items)
}

// HasErrors reports whether b contains at least one SeverityError diagnostic.
func (b *Bag) HasErrors() bool {
	return b != nil && b.errors > 0
}

// ErrorCount returns the number of SeverityError diagnostics in b.
func (b *Bag) ErrorCount() int {
	if b == nil {
		return 0
	}
	return b.errors
}

// WarningCount returns the number of SeverityWarning diagnostics in b.
func (b *Bag) WarningCount() int {
	if b == nil {
		return 0
	}
	var count int
	for _, d := range b.items {
		if d.Severity == SeverityWarning {
			count++
		}
	}
	return count
}

// Items returns a defensive copy of all diagnostics in emission order.
func (b *Bag) Items() []Diagnostic {
	if b == nil || len(b.items) == 0 {
		return nil
	}
	out := make([]Diagnostic, len(b.items))
	for i, d := range b.items {
		out[i] = d.Clone()
	}
	return out
}

// Sorted returns a defensive copy of all diagnostics stably sorted by Compare.
func (b *Bag) Sorted() []Diagnostic {
	out := b.Items()
	slices.SortStableFunc(out, Compare)
	return out
}
