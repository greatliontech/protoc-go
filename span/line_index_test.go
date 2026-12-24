package span

import (
	"slices"
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
	"pgregory.net/rapid"
)

func TestLineIndexLineBreaksBOMAndTab8Columns(t *testing.T) {
	t.Parallel()

	t.Run("empty source", func(t *testing.T) {
		idx := NewLineIndex(nil)
		if idx.SourceLen() != 0 || idx.HasUTF8BOM() || idx.LineCount() != 1 {
			t.Fatalf("empty index: len=%d bom=%v lines=%d", idx.SourceLen(), idx.HasUTF8BOM(), idx.LineCount())
		}
		if sp, ok := idx.LineSpan(0); !ok || sp != (Span{Start: 0, End: 0}) {
			t.Fatalf("LineSpan(0) = %v, %v", sp, ok)
		}
		if pos, ok := idx.OffsetToPos(0); !ok || pos != (Pos{Line: 0, Column: 0}) {
			t.Fatalf("OffsetToPos(0) = %+v, %v", pos, ok)
		}
		if off, ok := idx.PosToOffset(Pos{Line: 0, Column: 0}); !ok || off != 0 {
			t.Fatalf("PosToOffset((0,0)) = %d, %v", off, ok)
		}
		if _, ok := idx.PosToOffset(Pos{Line: 0, Column: 1}); ok {
			t.Fatalf("PosToOffset((0,1)) unexpectedly succeeded on empty input")
		}
	})

	t.Run("LF is sole line break; CR VT FF stay on same line", func(t *testing.T) {
		src := []byte("a\rb\vc\fd\ne\r\nf")
		idx := NewLineIndex(src)
		if idx.LineCount() != 3 {
			t.Fatalf("LineCount() = %d, want 3", idx.LineCount())
		}
		wantSpans := []Span{
			{Start: 0, End: 7},   // "a\rb\vc\fd"
			{Start: 8, End: 10},  // "e\r"
			{Start: 11, End: 12}, // "f"
		}
		for line, want := range wantSpans {
			got, ok := idx.LineSpan(line)
			if !ok || got != want {
				t.Fatalf("LineSpan(%d) = %v, %v; want %v", line, got, ok, want)
			}
		}
		// '\r' before '\n' on line 1 advances column to 2 at '\n'.
		if pos, ok := idx.OffsetToPos(10); !ok || pos != (Pos{Line: 1, Column: 2}) {
			t.Fatalf("OffsetToPos(10) = %+v, %v; want (1,2)", pos, ok)
		}
	})

	t.Run("leading UTF-8 BOM advances line 0 by +3 with zero auxiliary line copies", func(t *testing.T) {
		src := []byte("\xef\xbb\xbfsyntax = \"proto3\";\n// €𤭢\n")
		idx := NewLineIndex(src)
		if !idx.HasUTF8BOM() {
			t.Fatalf("HasUTF8BOM() = false, want true")
		}
		if pos, ok := idx.OffsetToPos(3); !ok || pos != (Pos{Line: 0, Column: 3}) {
			t.Fatalf("after BOM = %+v, %v; want (0,3)", pos, ok)
		}
		// Neither BOM nor multi-byte UTF-8 without '\t' requires auxiliary tabLines!
		if len(idx.tabLines) != 0 {
			t.Fatalf("tabLines = %+v, want empty on tab-free source", idx.tabLines)
		}

		// Verify near-miss prefixes do NOT report HasUTF8BOM.
		for _, nonBOM := range [][]byte{
			{0xEF, 0xBB},
			[]byte("abc"),
			{0xEF, 0xBB, 'x'},
			{0xEF, 'x', 0xBF},
			{'x', 0xBB, 0xBF},
		} {
			if NewLineIndex(nonBOM).HasUTF8BOM() {
				t.Errorf("HasUTF8BOM(%x) = true, want false", nonBOM)
			}
		}
	})

	t.Run("8-column tab stops and multi-byte UTF-8 byte interactions", func(t *testing.T) {
		// Line 0: "\ta\t0123456\t01234567\tx" -> end col 41
		// Line 1: "\"foo\tbar\"" -> [1, 0, 12]
		// Line 2: "€\t€€€\tx" ('€' is 3 bytes: 0->3, '\t' 3->8, 9 bytes: 8->17, '\t' 17->24, 'x' 24->25)
		src := []byte("\ta\t0123456\t01234567\tx\n\"foo\tbar\"\n€\t€€€\tx")
		idx := NewLineIndex(src)

		line0Span, _ := idx.LineSpan(0)
		if pos, ok := idx.OffsetToPos(line0Span.End); !ok || pos != (Pos{Line: 0, Column: 41}) {
			t.Fatalf("line 0 end = %+v, %v; want (0,41)", pos, ok)
		}
		// Interior tab columns (1..7 inside first 0->8 tab) fail PosToOffset and snap to 0 in ClampPosToOffset.
		for col := 1; col <= 7; col++ {
			if _, ok := idx.PosToOffset(Pos{Line: 0, Column: col}); ok {
				t.Fatalf("PosToOffset inside tab stop col=%d must return false", col)
			}
			if off := idx.ClampPosToOffset(Pos{Line: 0, Column: col}); off != 0 {
				t.Fatalf("ClampPosToOffset inside first tab col=%d = %d, want 0", col, off)
			}
		}
		if off := idx.ClampPosToOffset(Pos{Line: 0, Column: 8}); off != 1 {
			t.Fatalf("ClampPosToOffset at col=8 = %d, want 1", off)
		}

		line1Span, _ := idx.LineSpan(1)
		if rng, ok := idx.SpanToRange(line1Span); !ok || !slices.Equal(rng.SourceCodeInfoSpan(), []int32{1, 0, 12}) {
			t.Fatalf("line 1 Range = %+v, %v; want [1 0 12]", rng, ok)
		}

		line2Span, _ := idx.LineSpan(2)
		if pos, ok := idx.OffsetToPos(line2Span.End); !ok || pos != (Pos{Line: 2, Column: 25}) {
			t.Fatalf("line 2 end = %+v, %v; want (2,25)", pos, ok)
		}
	})

	t.Run("caller buffer mutation isolation and out-of-bounds guards", func(t *testing.T) {
		buf := []byte("first\n\tsecond\n")
		idx := NewLineIndex(buf)
		for i := range buf {
			buf[i] = 'X'
		}
		if pos, ok := idx.OffsetToPos(7); !ok || pos != (Pos{Line: 1, Column: 8}) {
			t.Fatalf("LineIndex aliased caller buffer: got %+v, %v; want (1,8)", pos, ok)
		}

		if _, ok := idx.LineSpan(-1); ok {
			t.Fatalf("LineSpan(-1) must fail")
		}
		if _, ok := idx.LineSpan(idx.LineCount()); ok {
			t.Fatalf("LineSpan(LineCount) must fail")
		}
		if _, ok := idx.OffsetToPos(-1); ok {
			t.Fatalf("OffsetToPos(-1) must fail")
		}
		if _, ok := idx.OffsetToPos(idx.SourceLen() + 1); ok {
			t.Fatalf("OffsetToPos(SourceLen+1) must fail")
		}
		if _, ok := idx.PosToOffset(Pos{Line: -1, Column: 0}); ok {
			t.Fatalf("PosToOffset negative line must fail")
		}
		if _, ok := idx.PosToOffset(Pos{Line: 0, Column: -1}); ok {
			t.Fatalf("PosToOffset negative col must fail")
		}
		if _, ok := idx.PosToOffset(Pos{Line: 99, Column: 0}); ok {
			t.Fatalf("PosToOffset past-EOF line must fail")
		}
		if _, ok := idx.PosToOffset(Pos{Line: 1, Column: 99}); ok {
			t.Fatalf("PosToOffset past-EOL col on tab line must fail")
		}
		if _, ok := idx.SpanToRange(Span{Start: 4, End: 2}); ok {
			t.Fatalf("SpanToRange inverted span must fail")
		}
		if _, ok := idx.SpanToRange(Span{Start: 0, End: idx.SourceLen() + 1}); ok {
			t.Fatalf("SpanToRange past-EOF End must fail")
		}
		if _, ok := idx.RangeToSpan(Range{Start: Pos{Line: -1, Column: 0}, End: Pos{Line: 0, Column: 0}}); ok {
			t.Fatalf("RangeToSpan invalid Start must fail")
		}
		if _, ok := idx.RangeToSpan(Range{Start: Pos{Line: 0, Column: 0}, End: Pos{Line: 99, Column: 0}}); ok {
			t.Fatalf("RangeToSpan invalid End must fail")
		}
		if _, ok := idx.RangeToSpan(Range{Start: Pos{Line: 1, Column: 0}, End: Pos{Line: 0, Column: 0}}); ok {
			t.Fatalf("RangeToSpan inverted range must fail")
		}
		if off := idx.ClampPosToOffset(Pos{Line: -5, Column: 99}); off != 0 {
			t.Fatalf("ClampPosToOffset negative line = %d, want 0", off)
		}
		if off := idx.ClampPosToOffset(Pos{Line: 0, Column: -3}); off != 0 {
			t.Fatalf("ClampPosToOffset negative col = %d, want 0", off)
		}
		if off := idx.ClampPosToOffset(Pos{Line: 1, Column: 999}); off != 13 {
			t.Fatalf("ClampPosToOffset past-EOL tab line = %d, want 13", off)
		}
		if off := idx.ClampPosToOffset(Pos{Line: idx.LineCount(), Column: 0}); off != idx.SourceLen() {
			t.Fatalf("ClampPosToOffset exact LineCount = %d, want %d", off, idx.SourceLen())
		}
		if off := idx.ClampPosToOffset(Pos{Line: 99, Column: 0}); off != idx.SourceLen() {
			t.Fatalf("ClampPosToOffset past-EOF line = %d, want %d", off, idx.SourceLen())
		}
		if sp := idx.ClampRangeToSpan(Range{Start: Pos{Line: 1, Column: 8}, End: Pos{Line: 0, Column: 1}}); sp != (Span{Start: 7, End: 7}) {
			t.Fatalf("ClampRangeToSpan inverted = %v, want [7..7)", sp)
		}
	})
}

func oracleOffsetToTab8Pos(src []byte, target int) Pos {
	line := 0
	col := 0
	for i := 0; i < target; i++ {
		switch src[i] {
		case '\n':
			line++
			col = 0
		case '\t':
			col += 8 - (col % 8)
		default:
			col++
		}
	}
	return Pos{Line: line, Column: col}
}

func TestLineIndexDifferentialAndRoundTripRapid(t *testing.T) {
	t.Parallel()

	alphabet := [][]byte{
		[]byte("a"),
		[]byte("message "),
		[]byte("\n"),
		[]byte("\r\n"),
		[]byte("\r"),
		[]byte("\t"),
		[]byte("\v"),
		[]byte("\f"),
		[]byte("\xef\xbb\xbf"),
		[]byte("€"),
		[]byte("𤭢"),
		{0x80},
		{0xFF},
		{0x00},
	}

	rapid.Check(t, func(rt *rapid.T) {
		chunks := rapid.SliceOfN(rapid.SampledFrom(alphabet), 0, 24).Draw(rt, "chunks")
		var src []byte
		for _, c := range chunks {
			src = append(src, c...)
		}

		idx := NewLineIndex(src)
		if idx.SourceLen() != len(src) {
			rt.Fatalf("SourceLen = %d, want %d", idx.SourceLen(), len(src))
		}

		for off := 0; off <= len(src); off++ {
			gotPos, ok := idx.OffsetToPos(off)
			if !ok {
				rt.Fatalf("OffsetToPos(%d) failed", off)
			}
			wantPos := oracleOffsetToTab8Pos(src, off)
			if gotPos != wantPos {
				rt.Fatalf("OffsetToPos(%d) = %+v, want %+v (src=%x)", off, gotPos, wantPos, src)
			}

			rtOff, ok := idx.PosToOffset(gotPos)
			if !ok || rtOff != off {
				rt.Fatalf("PosToOffset(%+v) = (%d, %v), want (%d, true)", gotPos, rtOff, ok, off)
			}
			if clamped := idx.ClampPosToOffset(gotPos); clamped != off {
				rt.Fatalf("ClampPosToOffset(%+v) = %d, want %d", gotPos, clamped, off)
			}
		}

		a := protogen.ScaleFrac(protogen.FracGen().Draw(rt, "a_frac"), len(src)+1)
		b := protogen.ScaleFrac(protogen.FracGen().Draw(rt, "b_frac"), len(src)+1)
		sp := Span{Start: min(a, b), End: max(a, b)}
		rng, ok := idx.SpanToRange(sp)
		if !ok {
			rt.Fatalf("SpanToRange(%v) failed", sp)
		}
		rtSpan, ok := idx.RangeToSpan(rng)
		if !ok || rtSpan != sp {
			rt.Fatalf("RangeToSpan(%+v) = (%v, %v), want %v", rng, rtSpan, ok, sp)
		}

		// ClampRangeToSpan always yields a valid Span for arbitrary synthetic ranges.
		lineSpan := idx.LineCount() + 5
		randRange := Range{
			Start: Pos{Line: -2 + protogen.ScaleFrac(protogen.FracGen().Draw(rt, "rl1_frac"), lineSpan), Column: rapid.IntRange(-2, 30).Draw(rt, "rc1")},
			End:   Pos{Line: -2 + protogen.ScaleFrac(protogen.FracGen().Draw(rt, "rl2_frac"), lineSpan), Column: rapid.IntRange(-2, 30).Draw(rt, "rc2")},
		}
		clampedSpan := idx.ClampRangeToSpan(randRange)
		if !clampedSpan.IsValidFor(len(src)) {
			rt.Fatalf("ClampRangeToSpan(%+v) = %v invalid for len=%d", randRange, clampedSpan, len(src))
		}
	})
}

func TestLineIndexZeroValueNilAndDenseTabLine(t *testing.T) {
	t.Parallel()

	// Zero-value &LineIndex{} behaves consistently as a 1-line empty index.
	var zero LineIndex
	if zero.SourceLen() != 0 || zero.HasUTF8BOM() || zero.LineCount() != 1 {
		t.Fatalf("zero LineIndex: len=%d bom=%v lines=%d", zero.SourceLen(), zero.HasUTF8BOM(), zero.LineCount())
	}
	if sp, ok := zero.LineSpan(0); !ok || sp != (Span{Start: 0, End: 0}) {
		t.Fatalf("zero LineSpan(0) = (%v, %v)", sp, ok)
	}
	if pos, ok := zero.OffsetToPos(0); !ok || pos != (Pos{Line: 0, Column: 0}) {
		t.Fatalf("zero OffsetToPos(0) = (%+v, %v)", pos, ok)
	}
	if off, ok := zero.PosToOffset(Pos{Line: 0, Column: 0}); !ok || off != 0 {
		t.Fatalf("zero PosToOffset((0,0)) = (%d, %v)", off, ok)
	}
	if _, ok := zero.OffsetToPos(1); ok {
		t.Fatal("zero OffsetToPos(1) unexpectedly succeeded")
	}

	// Nil *LineIndex returns safe zero values without panicking.
	var nilIdx *LineIndex
	if nilIdx.SourceLen() != 0 || nilIdx.HasUTF8BOM() || nilIdx.LineCount() != 0 {
		t.Fatal("nil LineIndex metadata mismatch")
	}
	if _, ok := nilIdx.OffsetToPos(0); ok {
		t.Fatal("nil OffsetToPos(0) succeeded")
	}
	if _, ok := nilIdx.PosToOffset(Pos{}); ok {
		t.Fatal("nil PosToOffset succeeded")
	}
	if off := nilIdx.ClampPosToOffset(Pos{Line: 1, Column: 5}); off != 0 {
		t.Fatalf("nil ClampPosToOffset = %d, want 0", off)
	}

	// Dense single line with thousands of tabs verifies O(log T) binary search
	// matches the byte-by-byte reference oracle at every position.
	var dense []byte
	for i := range 2000 {
		dense = append(dense, '\t')
		for range i % 9 {
			dense = append(dense, 'x')
		}
	}
	idx := NewLineIndex(dense)
	col := 0
	for off := 0; off <= len(dense); off++ {
		got, ok := idx.OffsetToPos(off)
		if !ok || got.Line != 0 || got.Column != col {
			t.Fatalf("dense OffsetToPos(%d) = (%+v, %v), want (0,%d)", off, got, ok, col)
		}
		rtOff, ok := idx.PosToOffset(got)
		if !ok || rtOff != off {
			t.Fatalf("dense PosToOffset(%+v) = (%d, %v), want (%d, true)", got, rtOff, ok, off)
		}
		if off < len(dense) {
			if dense[off] == '\t' {
				col += tabWidth - (col % tabWidth)
			} else {
				col++
			}
		}
	}
}
