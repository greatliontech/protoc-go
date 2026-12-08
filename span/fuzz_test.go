package span_test

import (
	"testing"

	"github.com/greatliontech/protoc-go/span"
)

func FuzzLineIndexRoundTrip(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte("\xef\xbb\xbfhello\tworld\nsecond\tline\r\n"))
	f.Add([]byte("\n\n\t\t\n"))
	f.Add([]byte("line1\nline2"))

	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > 4096 {
			return
		}
		li := span.NewLineIndex(src)
		if li.SourceLen() != len(src) {
			t.Fatalf("SourceLen() = %d, want %d", li.SourceLen(), len(src))
		}

		// Reference naive line/column tracker for exact differential verification.
		hasBOM := len(src) >= 3 && src[0] == 0xEF && src[1] == 0xBB && src[2] == 0xBF
		if li.HasUTF8BOM() != hasBOM {
			t.Fatalf("HasUTF8BOM() = %v, want %v", li.HasUTF8BOM(), hasBOM)
		}
		refLine, refCol := 0, 0
		for off := 0; off <= len(src); off++ {
			pos, ok := li.OffsetToPos(off)
			if !ok {
				t.Fatalf("OffsetToPos(%d) = false", off)
			}
			if pos.Line != refLine || pos.Column != refCol {
				t.Fatalf("OffsetToPos(%d) = (%d,%d), want (%d,%d)", off, pos.Line, pos.Column, refLine, refCol)
			}
			backOff, backOK := li.PosToOffset(pos)
			if !backOK || backOff != off {
				t.Fatalf("PosToOffset(%v) = (%d,%v), want (%d,true)", pos, backOff, backOK, off)
			}
			if clamped := li.ClampPosToOffset(pos); clamped != off {
				t.Fatalf("ClampPosToOffset(%v) = %d, want %d", pos, clamped, off)
			}
			if off < len(src) {
				switch src[off] {
				case '\n':
					refLine++
					refCol = 0
				case '\t':
					nextCol := refCol + (8 - (refCol % 8))
					for midCol := refCol + 1; midCol < nextCol; midCol++ {
						midPos := span.Pos{Line: refLine, Column: midCol}
						if _, ok := li.PosToOffset(midPos); ok {
							t.Fatalf("PosToOffset(%v) inside tab expansion unexpectedly succeeded", midPos)
						}
						if got := li.ClampPosToOffset(midPos); got != off {
							t.Fatalf("ClampPosToOffset(%v) = %d, want tab byte offset %d", midPos, got, off)
						}
					}
					refCol = nextCol
				default:
					refCol++
				}
			}
		}
		if li.LineCount() != refLine+1 {
			t.Fatalf("LineCount() = %d, want %d", li.LineCount(), refLine+1)
		}
		if _, ok := li.OffsetToPos(-1); ok {
			t.Fatalf("OffsetToPos(-1) unexpectedly succeeded")
		}
		if _, ok := li.OffsetToPos(len(src) + 1); ok {
			t.Fatalf("OffsetToPos(len+1) unexpectedly succeeded")
		}
	})
}
