// Package span provides half-open byte-offset spans, 0-based Protocol Buffers
// line/column coordinates, and compact line indexing (\n-only line breaks with
// 8-column tab-expanded UTF-8 byte columns matching SourceCodeInfo and CLI
// diagnostics) with zero Protocol Buffers runtime dependencies.
package span

import (
	"fmt"
	"math"
)

// Span represents a half-open byte-offset interval [Start, End) within a
// single source file.
type Span struct {
	Start int
	End   int
}

// At returns the empty Span [offset, offset) at byte offset.
func At(offset int) Span {
	return Span{Start: offset, End: offset}
}

// Len returns End - Start (0 when End <= Start, saturating at math.MaxInt on
// synthetic negative-Start overflow).
func (s Span) Len() int {
	if s.End <= s.Start {
		return 0
	}
	diff := uint(s.End) - uint(s.Start)
	if diff > uint(math.MaxInt) {
		return math.MaxInt
	}
	return int(diff)
}

// IsEmpty reports whether s covers zero bytes (End <= Start).
func (s Span) IsEmpty() bool {
	return s.End <= s.Start
}

// IsValidFor reports whether 0 <= Start <= End <= srcLen.
func (s Span) IsValidFor(srcLen int) bool {
	return s.Start >= 0 && s.Start <= s.End && s.End <= srcLen
}

// ContainsOffset reports whether offset lies within [Start, End).
func (s Span) ContainsOffset(offset int) bool {
	return offset >= s.Start && offset < s.End
}

// ContainsSpan reports whether other is a valid non-inverted interval lying
// entirely within [Start, End].
func (s Span) ContainsSpan(other Span) bool {
	return s.Start <= other.Start && other.Start <= other.End && other.End <= s.End
}

// Cover returns the smallest Span enclosing both s and other.
func (s Span) Cover(other Span) Span {
	return Span{
		Start: min(s.Start, other.Start),
		End:   max(s.End, other.End),
	}
}

// Slice returns src[s.Start:s.End]. It panics if !s.IsValidFor(len(src)).
func (s Span) Slice(src []byte) []byte {
	return src[s.Start:s.End]
}

// String formats s as "[Start..End)".
func (s Span) String() string {
	return fmt.Sprintf("[%d..%d)", s.Start, s.End)
}

// Pos represents a 0-based Protocol Buffers (Line, Column) coordinate where
// '\n' is the sole line break and Column counts raw UTF-8 bytes with 8-column
// horizontal tab stops (`col += 8 - col%8`).
type Pos struct {
	Line   int
	Column int
}

// Display formats p as 1-based "line:column" for human-facing diagnostics.
func (p Pos) Display() string {
	return fmt.Sprintf("%d:%d", p.Line+1, p.Column+1)
}

// FormatLocation formats file and p as "file:line:column" (or "line:column"
// when file is empty) using 1-based display numbers.
func FormatLocation(file string, p Pos) string {
	if file == "" {
		return p.Display()
	}
	return fmt.Sprintf("%s:%d:%d", file, p.Line+1, p.Column+1)
}

// Range represents a half-open 0-based [Start, End) coordinate span.
type Range struct {
	Start Pos
	End   Pos
}

// SourceCodeInfoSpan returns the 3-element `[startLine, startCol, endCol]`
// (when Start.Line == End.Line) or 4-element `[startLine, startCol, endLine, endCol]`
// encoding used by `google.protobuf.SourceCodeInfo.Location.span`.
func (r Range) SourceCodeInfoSpan() []int32 {
	if r.Start.Line == r.End.Line {
		return []int32{
			int32(r.Start.Line),
			int32(r.Start.Column),
			int32(r.End.Column),
		}
	}
	return []int32{
		int32(r.Start.Line),
		int32(r.Start.Column),
		int32(r.End.Line),
		int32(r.End.Column),
	}
}
