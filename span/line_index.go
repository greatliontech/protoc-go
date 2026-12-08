package span

import (
	"bytes"
	"slices"
)

const tabWidth = 8

type tabStop struct {
	byteOff  int
	colAfter int
}

type tabLine struct {
	line  int
	stops []tabStop
}

// LineIndex maps byte offsets within a .proto source file to and from 0-based
// Protocol Buffers (Line, Column) coordinates.
//
// Only '\n' (0x0A) starts a new line ('\r', '\v', and '\f' remain on the
// current line), and Column counts raw UTF-8 bytes while advancing horizontal
// tabs ('\t', 0x09) to the next multiple of 8 columns (`col += 8 - col%8`,
// advancing line 0 by +3 after a leading 0xEF 0xBB 0xBF UTF-8 BOM).
//
// Every tab-free line (including lines containing multi-byte UTF-8 or a UTF-8
// BOM) requires zero auxiliary byte storage and converts in O(1) subtraction
// after an O(log L) line binary search. Lines containing '\t' record only tab
// stop coordinates for O(log T) conversions, so LineIndex never retains src.
type LineIndex struct {
	srcLen     int
	hasBOM     bool
	lineStarts []int
	tabLines   []tabLine
}

// NewLineIndex constructs an immutable LineIndex over src.
func NewLineIndex(src []byte) *LineIndex {
	hasBOM := len(src) >= 3 && src[0] == 0xEF && src[1] == 0xBB && src[2] == 0xBF

	newlines := bytes.Count(src, []byte{'\n'})
	starts := make([]int, 1, newlines+1)
	starts[0] = 0

	var tabs []tabLine
	if bytes.IndexByte(src, '\t') < 0 {
		pos := 0
		for pos < len(src) {
			rel := bytes.IndexByte(src[pos:], '\n')
			if rel < 0 {
				break
			}
			pos += rel + 1
			starts = append(starts, pos)
		}
	} else {
		lineStart := 0
		lineNum := 0
		for lineStart <= len(src) {
			rel := bytes.IndexByte(src[lineStart:], '\n')
			var lineEnd int
			if rel < 0 {
				lineEnd = len(src)
			} else {
				lineEnd = lineStart + rel
			}
			line := src[lineStart:lineEnd]
			if bytes.IndexByte(line, '\t') >= 0 {
				var lineStops []tabStop
				col := 0
				for i, b := range line {
					if b == '\t' {
						col += tabWidth - (col % tabWidth)
						lineStops = append(lineStops, tabStop{
							byteOff:  i,
							colAfter: col,
						})
					} else {
						col++
					}
				}
				tabs = append(tabs, tabLine{
					line:  lineNum,
					stops: lineStops,
				})
			}
			if rel < 0 {
				break
			}
			lineStart = lineEnd + 1
			lineNum++
			starts = append(starts, lineStart)
		}
	}

	return &LineIndex{
		srcLen:     len(src),
		hasBOM:     hasBOM,
		lineStarts: starts,
		tabLines:   tabs,
	}
}

// SourceLen returns the byte length of the indexed source.
func (idx *LineIndex) SourceLen() int {
	if idx == nil {
		return 0
	}
	return idx.srcLen
}

// HasUTF8BOM reports whether the indexed source begins with the 3-byte UTF-8
// BOM (`0xEF 0xBB 0xBF`) at byte offset 0.
func (idx *LineIndex) HasUTF8BOM() bool {
	if idx == nil {
		return false
	}
	return idx.hasBOM
}

// LineCount returns the number of lines in the indexed source (always >= 1 for
// non-nil indexes, where a trailing '\n' opens an empty final line matching
// 0-based EOF coordinates).
func (idx *LineIndex) LineCount() int {
	if idx == nil {
		return 0
	}
	if len(idx.lineStarts) == 0 {
		return 1
	}
	return len(idx.lineStarts)
}

// LineSpan returns the byte Span [start, end) of 0-based line (excluding any
// terminating '\n'), or (Span{}, false) if line is out of bounds.
func (idx *LineIndex) LineSpan(line int) (Span, bool) {
	if idx == nil || line < 0 {
		return Span{}, false
	}
	if len(idx.lineStarts) == 0 {
		if line == 0 {
			return Span{Start: 0, End: idx.srcLen}, true
		}
		return Span{}, false
	}
	if line >= len(idx.lineStarts) {
		return Span{}, false
	}
	start := idx.lineStarts[line]
	end := idx.srcLen
	if line+1 < len(idx.lineStarts) {
		end = idx.lineStarts[line+1] - 1
	}
	return Span{Start: start, End: end}, true
}

func (idx *LineIndex) lookupLine(offset int) int {
	if len(idx.lineStarts) == 0 {
		return 0
	}
	pos, found := slices.BinarySearch(idx.lineStarts, offset)
	if found {
		return pos
	}
	return pos - 1
}

func (idx *LineIndex) lookupTabLine(line int) ([]tabStop, bool) {
	pos, found := slices.BinarySearchFunc(idx.tabLines, line, func(tl tabLine, target int) int {
		return tl.line - target
	})
	if !found {
		return nil, false
	}
	return idx.tabLines[pos].stops, true
}

func (idx *LineIndex) offsetToPosUnchecked(offset int) Pos {
	line := idx.lookupLine(offset)
	lineSpan, _ := idx.LineSpan(line)
	rel := offset - lineSpan.Start

	stops, hasTab := idx.lookupTabLine(line)
	if !hasTab {
		return Pos{Line: line, Column: rel}
	}

	// Find the first tab stop with byteOff >= rel so the preceding stop (if any)
	// is the last tab strictly before rel.
	k, _ := slices.BinarySearchFunc(stops, rel, func(s tabStop, target int) int {
		return s.byteOff - target
	})
	if k == 0 {
		return Pos{Line: line, Column: rel}
	}
	prev := stops[k-1]
	col := prev.colAfter + (rel - (prev.byteOff + 1))
	return Pos{Line: line, Column: col}
}

// OffsetToPos converts a byte offset in [0, SourceLen()] into a 0-based
// Tab-8 Pos, returning (Pos{}, false) if idx is nil or offset is out of range.
func (idx *LineIndex) OffsetToPos(offset int) (Pos, bool) {
	if idx == nil || offset < 0 || offset > idx.srcLen {
		return Pos{}, false
	}
	return idx.offsetToPosUnchecked(offset), true
}

// SpanToRange converts s into a 0-based Tab-8 Range, returning (Range{}, false)
// if idx is nil or !s.IsValidFor(SourceLen()).
func (idx *LineIndex) SpanToRange(s Span) (Range, bool) {
	if idx == nil || !s.IsValidFor(idx.srcLen) {
		return Range{}, false
	}
	return Range{
		Start: idx.offsetToPosUnchecked(s.Start),
		End:   idx.offsetToPosUnchecked(s.End),
	}, true
}

// PosToOffset converts an exact 0-based Tab-8 Pos into a byte offset in
// [0, SourceLen()]. It returns (0, false) if idx is nil, pos.Line or pos.Column
// is negative, pos.Line >= LineCount(), pos.Column exceeds the end of the line
// (before '\n'), or pos.Column lands strictly inside a multi-column '\t' stop.
func (idx *LineIndex) PosToOffset(pos Pos) (int, bool) {
	if idx == nil || pos.Line < 0 || pos.Column < 0 {
		return 0, false
	}
	lineSpan, ok := idx.LineSpan(pos.Line)
	if !ok {
		return 0, false
	}

	stops, hasTab := idx.lookupTabLine(pos.Line)
	if !hasTab {
		if pos.Column > lineSpan.Len() {
			return 0, false
		}
		return lineSpan.Start + pos.Column, true
	}

	// Find the first tab stop whose post-tab column strictly exceeds pos.Column.
	k, _ := slices.BinarySearchFunc(stops, pos.Column, func(s tabStop, target int) int {
		if s.colAfter <= target {
			return -1
		}
		return 1
	})
	prevByte, prevCol := 0, 0
	if k > 0 {
		prevByte = stops[k-1].byteOff + 1
		prevCol = stops[k-1].colAfter
	}
	if k < len(stops) {
		tabStartCol := prevCol + (stops[k].byteOff - prevByte)
		if pos.Column > tabStartCol {
			return 0, false
		}
		return lineSpan.Start + prevByte + (pos.Column - prevCol), true
	}
	rel := prevByte + (pos.Column - prevCol)
	if rel > lineSpan.Len() {
		return 0, false
	}
	return lineSpan.Start + rel, true
}

// RangeToSpan converts an exact 0-based Tab-8 Range into a byte Span,
// returning (Span{}, false) if either endpoint fails PosToOffset or if End
// precedes Start.
func (idx *LineIndex) RangeToSpan(r Range) (Span, bool) {
	start, ok := idx.PosToOffset(r.Start)
	if !ok {
		return Span{}, false
	}
	end, ok := idx.PosToOffset(r.End)
	if !ok || end < start {
		return Span{}, false
	}
	return Span{Start: start, End: end}, true
}

// ClampPosToOffset converts pos into a valid byte offset in [0, SourceLen()]:
// negative lines clamp to 0, lines >= LineCount() clamp to SourceLen(),
// negative columns clamp to line start, past-end-of-line columns clamp to line
// end (before '\n'), and interior tab-stop columns snap to the '\t' byte.
func (idx *LineIndex) ClampPosToOffset(pos Pos) int {
	if idx == nil || pos.Line < 0 {
		return 0
	}
	if pos.Line >= idx.LineCount() {
		return idx.srcLen
	}
	lineSpan, _ := idx.LineSpan(pos.Line)
	if pos.Column <= 0 {
		return lineSpan.Start
	}

	stops, hasTab := idx.lookupTabLine(pos.Line)
	if !hasTab {
		return lineSpan.Start + min(pos.Column, lineSpan.Len())
	}

	k, _ := slices.BinarySearchFunc(stops, pos.Column, func(s tabStop, target int) int {
		if s.colAfter <= target {
			return -1
		}
		return 1
	})
	prevByte, prevCol := 0, 0
	if k > 0 {
		prevByte = stops[k-1].byteOff + 1
		prevCol = stops[k-1].colAfter
	}
	if k < len(stops) {
		tabStartCol := prevCol + (stops[k].byteOff - prevByte)
		if pos.Column > tabStartCol {
			return lineSpan.Start + stops[k].byteOff
		}
		return lineSpan.Start + prevByte + (pos.Column - prevCol)
	}
	rel := prevByte + (pos.Column - prevCol)
	return lineSpan.Start + min(rel, lineSpan.Len())
}

// ClampRangeToSpan converts r into a valid non-inverted byte Span via
// ClampPosToOffset, clamping End to Start if End precedes Start.
func (idx *LineIndex) ClampRangeToSpan(r Range) Span {
	start := idx.ClampPosToOffset(r.Start)
	end := idx.ClampPosToOffset(r.End)
	if end < start {
		end = start
	}
	return Span{Start: start, End: end}
}
