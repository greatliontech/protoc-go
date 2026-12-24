package span

import (
	"math"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestSpanOperationsAndBoundaries(t *testing.T) {
	t.Parallel()

	if got := At(7); got != (Span{Start: 7, End: 7}) || !got.IsEmpty() || got.Len() != 0 {
		t.Fatalf("At(7) = %+v, empty=%v, len=%d", got, got.IsEmpty(), got.Len())
	}

	inverted := Span{Start: 5, End: 3}
	if !inverted.IsEmpty() || inverted.Len() != 0 || inverted.IsValidFor(10) {
		t.Fatalf("inverted span %+v: empty=%v len=%d valid=%v", inverted, inverted.IsEmpty(), inverted.Len(), inverted.IsValidFor(10))
	}
	if inverted.ContainsOffset(3) || inverted.ContainsOffset(4) || inverted.ContainsOffset(5) {
		t.Fatalf("inverted span %+v must not contain any offset", inverted)
	}
	if inverted.ContainsSpan(Span{Start: 4, End: 4}) {
		t.Fatalf("inverted span %+v must not contain empty span", inverted)
	}

	// Extreme negative synthetic Start saturates at math.MaxInt rather than wrapping negative.
	extreme := Span{Start: math.MinInt, End: 1}
	if extreme.IsEmpty() || extreme.Len() != math.MaxInt {
		t.Fatalf("extreme Span Len() = %d, want MaxInt", extreme.Len())
	}

	s := Span{Start: 2, End: 6}
	if s.IsEmpty() || s.Len() != 4 || s.String() != "[2..6)" {
		t.Fatalf("Span{2,6}: empty=%v len=%d str=%q", s.IsEmpty(), s.Len(), s.String())
	}
	for _, tc := range []struct {
		srcLen int
		want   bool
	}{
		{5, false},
		{6, true},
		{7, true},
	} {
		if got := s.IsValidFor(tc.srcLen); got != tc.want {
			t.Errorf("%v.IsValidFor(%d) = %v, want %v", s, tc.srcLen, got, tc.want)
		}
	}
	if (Span{Start: -1, End: 2}).IsValidFor(5) {
		t.Fatalf("negative Start must be invalid")
	}

	for off := 0; off <= 7; off++ {
		want := off >= 2 && off < 6
		if got := s.ContainsOffset(off); got != want {
			t.Errorf("%v.ContainsOffset(%d) = %v, want %v", s, off, got, want)
		}
	}

	subCases := []struct {
		other Span
		want  bool
	}{
		{Span{Start: 2, End: 6}, true},
		{Span{Start: 2, End: 2}, true},
		{Span{Start: 6, End: 6}, true},
		{Span{Start: 3, End: 5}, true},
		{Span{Start: 1, End: 5}, false},
		{Span{Start: 3, End: 7}, false},
		{Span{Start: 5, End: 3}, false},
	}
	for _, tc := range subCases {
		if got := s.ContainsSpan(tc.other); got != tc.want {
			t.Errorf("%v.ContainsSpan(%v) = %v, want %v", s, tc.other, got, tc.want)
		}
	}

	if got := (Span{Start: 4, End: 8}).Cover(Span{Start: 1, End: 5}); got != (Span{Start: 1, End: 8}) {
		t.Errorf("Cover = %v, want [1..8)", got)
	}

	src := []byte("01234567")
	if got := string(s.Slice(src)); got != "2345" {
		t.Errorf("Slice = %q, want %q", got, "2345")
	}
}

func TestPosDisplayFormatLocationAndSourceCodeInfoSpan(t *testing.T) {
	t.Parallel()

	p := Pos{Line: 0, Column: 3}
	if got := p.Display(); got != "1:4" {
		t.Errorf("Display() = %q, want %q", got, "1:4")
	}
	if got := FormatLocation("", p); got != "1:4" {
		t.Errorf("FormatLocation empty file = %q, want %q", got, "1:4")
	}
	if got := FormatLocation("dir/foo.proto", p); got != "dir/foo.proto:1:4" {
		t.Errorf("FormatLocation with file = %q, want %q", got, "dir/foo.proto:1:4")
	}

	sameLine := Range{Start: Pos{Line: 2, Column: 4}, End: Pos{Line: 2, Column: 9}}
	if got := sameLine.SourceCodeInfoSpan(); !slices.Equal(got, []int32{2, 4, 9}) {
		t.Errorf("same-line SourceCodeInfoSpan = %v, want [2 4 9]", got)
	}

	multiLine := Range{Start: Pos{Line: 2, Column: 4}, End: Pos{Line: 5, Column: 1}}
	if got := multiLine.SourceCodeInfoSpan(); !slices.Equal(got, []int32{2, 4, 5, 1}) {
		t.Errorf("multi-line SourceCodeInfoSpan = %v, want [2 4 5 1]", got)
	}
}

func TestSpanAlgebraRapidProperties(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		a := Span{
			Start: rapid.IntRange(-20, 40).Draw(rt, "a.Start"),
			End:   rapid.IntRange(-20, 40).Draw(rt, "a.End"),
		}
		b := Span{
			Start: rapid.IntRange(-20, 40).Draw(rt, "b.Start"),
			End:   rapid.IntRange(-20, 40).Draw(rt, "b.End"),
		}

		if a.IsEmpty() != (a.Len() == 0) {
			rt.Fatalf("IsEmpty/Len mismatch on %v", a)
		}

		c1 := a.Cover(b)
		c2 := b.Cover(a)
		if c1 != c2 {
			rt.Fatalf("Cover non-commutative: %v vs %v", c1, c2)
		}
		if a.Start <= a.End && b.Start <= b.End {
			if !c1.ContainsSpan(a) || !c1.ContainsSpan(b) {
				rt.Fatalf("Cover %v does not contain %v and %v", c1, a, b)
			}
		}
	})
}
