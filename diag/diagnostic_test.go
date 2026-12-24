package diag

import (
	"testing"

	"github.com/greatliontech/protoc-go/span"
	"pgregory.net/rapid"
)

func TestSeverityStringAndCloneIsolation(t *testing.T) {
	t.Parallel()

	if got := SeverityError.String(); got != "error" {
		t.Errorf("SeverityError.String() = %q, want %q", got, "error")
	}
	if got := SeverityWarning.String(); got != "warning" {
		t.Errorf("SeverityWarning.String() = %q, want %q", got, "warning")
	}
	if got := Severity(99).String(); got != "Severity(99)" {
		t.Errorf("Severity(99).String() = %q, want %q", got, "Severity(99)")
	}

	orig := Diagnostic{
		Severity: SeverityError,
		Code:     "lex.unterminated_block_comment",
		File:     "a.proto",
		Span:     span.At(10),
		Message:  "End-of-file inside block comment.",
		Labels: []Label{
			{Span: span.Span{Start: 0, End: 2}, Message: "Comment started here."},
		},
	}
	cloned := orig.Clone()
	cloned.Labels[0].Message = "mutated"
	if orig.Labels[0].Message != "Comment started here." {
		t.Fatalf("Clone aliased Labels slice: orig.Labels[0].Message = %q", orig.Labels[0].Message)
	}
}

func TestDiagnosticFormattingSingleAndCrossFile(t *testing.T) {
	t.Parallel()

	srcA := []byte("/* open\n\tx")
	idxA := span.NewLineIndex(srcA)
	srcB := []byte("syntax = \"proto3\";\nmessage Collision {}\n")
	idxB := span.NewLineIndex(srcB)

	d := Diagnostic{
		Severity: SeverityError,
		Code:     "lex.unterminated_block_comment",
		File:     "dir/a.proto",
		Span:     span.At(len(srcA)),
		Message:  "End-of-file inside block comment.",
		Labels: []Label{
			{Span: span.Span{Start: 0, End: 2}, Message: "Comment started here."},
			{File: "dir/b.proto", Span: span.Span{Start: 0, End: 6}, Message: "Previously declared here."},
		},
	}

	// Single-file Format resolves dir/a.proto via idxA and falls back to raw span on dir/b.proto
	// (even though Span{0,6} lies within idxA's byte bounds).
	gotSingle := d.Format(idxA)
	wantSingle := "dir/a.proto:2:10: error: End-of-file inside block comment.\n" +
		"  dir/a.proto:1:1: note: Comment started here.\n" +
		"  dir/b.proto:[0..6): note: Previously declared here."
	if gotSingle != wantSingle {
		t.Errorf("Format(idxA) =\n%s\nwant:\n%s", gotSingle, wantSingle)
	}

	// FormatWithIndex(nil) formats both primary and secondary labels with raw spans without panicking.
	gotNilLookup := d.FormatWithIndex(nil)
	wantNilLookup := "dir/a.proto:[10..10): error: End-of-file inside block comment.\n" +
		"  dir/a.proto:[0..2): note: Comment started here.\n" +
		"  dir/b.proto:[0..6): note: Previously declared here."
	if gotNilLookup != wantNilLookup {
		t.Errorf("FormatWithIndex(nil) =\n%s\nwant:\n%s", gotNilLookup, wantNilLookup)
	}

	// FormatWithIndex resolves both files.
	gotMulti := d.FormatWithIndex(func(file string) *span.LineIndex {
		switch file {
		case "dir/a.proto":
			return idxA
		case "dir/b.proto":
			return idxB
		default:
			return nil
		}
	})
	wantMulti := "dir/a.proto:2:10: error: End-of-file inside block comment.\n" +
		"  dir/a.proto:1:1: note: Comment started here.\n" +
		"  dir/b.proto:1:1: note: Previously declared here."
	if gotMulti != wantMulti {
		t.Errorf("FormatWithIndex =\n%s\nwant:\n%s", gotMulti, wantMulti)
	}

	// Empty file name + nil LineIndex fallback.
	noFile := Diagnostic{
		Severity: SeverityWarning,
		Code:     "compile.unused_import",
		Span:     span.Span{Start: 3, End: 8},
		Message:  "Import is unused.",
	}
	if got := noFile.Format(nil); got != "[3..8): warning: Import is unused." {
		t.Errorf("Format(nil) empty file = %q", got)
	}
	if got := noFile.Format(idxA); got != "1:4: warning: Import is unused." {
		t.Errorf("Format(idxA) empty file = %q", got)
	}

	// Out-of-bounds Span.Start when idx != nil falls back cleanly to raw span formatting.
	outOfBounds := Diagnostic{
		Severity: SeverityError,
		Code:     "compile.synthetic",
		File:     "dir/a.proto",
		Span:     span.Span{Start: 999, End: 1000},
		Message:  "Out of range.",
	}
	if got := outOfBounds.Format(idxA); got != "dir/a.proto:[999..1000): error: Out of range." {
		t.Errorf("Format(idxA) out-of-bounds = %q", got)
	}
}

func labelGen() *rapid.Generator[Label] {
	files := []string{"", "a.proto", "b.proto"}
	msgs := []string{"m1", "m2"}
	return rapid.Custom(func(rt *rapid.T) Label {
		return Label{
			File: rapid.SampledFrom(files).Draw(rt, "file"),
			Span: span.Span{
				Start: rapid.IntRange(0, 5).Draw(rt, "start"),
				End:   rapid.IntRange(0, 5).Draw(rt, "end"),
			},
			Message: rapid.SampledFrom(msgs).Draw(rt, "msg"),
		}
	})
}

func diagnosticGen() *rapid.Generator[Diagnostic] {
	files := []string{"", "a.proto", "b.proto"}
	codes := []Code{"c1", "c2", "c3"}
	msgs := []string{"m1", "m2"}
	sevs := []Severity{SeverityError, SeverityWarning}
	lblGen := labelGen()
	return rapid.Custom(func(rt *rapid.T) Diagnostic {
		labels := rapid.SliceOfN(lblGen, 0, 2).Draw(rt, "labels")
		if len(labels) == 0 {
			labels = nil
		}
		return Diagnostic{
			Severity: rapid.SampledFrom(sevs).Draw(rt, "sev"),
			Code:     rapid.SampledFrom(codes).Draw(rt, "code"),
			File:     rapid.SampledFrom(files).Draw(rt, "file"),
			Span: span.Span{
				Start: rapid.IntRange(0, 8).Draw(rt, "start"),
				End:   rapid.IntRange(0, 8).Draw(rt, "end"),
			},
			Message: rapid.SampledFrom(msgs).Draw(rt, "msg"),
			Labels:  labels,
		}
	})
}

func TestCompareTotalOrderRapid(t *testing.T) {
	t.Parallel()

	// Verify explicit tie-break precedence at each level.
	base := Diagnostic{
		Severity: SeverityError,
		Code:     "a",
		File:     "a.proto",
		Span:     span.Span{Start: 1, End: 2},
		Message:  "msg",
	}
	higher := []Diagnostic{
		{Severity: SeverityError, Code: "a", File: "b.proto", Span: span.Span{Start: 0, End: 0}, Message: "a"},
		{Severity: SeverityError, Code: "a", File: "a.proto", Span: span.Span{Start: 2, End: 2}, Message: "a"},
		{Severity: SeverityError, Code: "a", File: "a.proto", Span: span.Span{Start: 1, End: 3}, Message: "a"},
		{Severity: SeverityWarning, Code: "a", File: "a.proto", Span: span.Span{Start: 1, End: 2}, Message: "a"},
		{Severity: SeverityError, Code: "b", File: "a.proto", Span: span.Span{Start: 1, End: 2}, Message: "a"},
		{Severity: SeverityError, Code: "a", File: "a.proto", Span: span.Span{Start: 1, End: 2}, Message: "z"},
		{Severity: SeverityError, Code: "a", File: "a.proto", Span: span.Span{Start: 1, End: 2}, Message: "msg", Labels: []Label{{Message: "note"}}},
	}
	for i, hi := range higher {
		if got := Compare(base, hi); got >= 0 {
			t.Errorf("case %d: Compare(base, hi) = %d, want < 0", i, got)
		}
		if got := Compare(hi, base); got <= 0 {
			t.Errorf("case %d: Compare(hi, base) = %d, want > 0", i, got)
		}
	}

	// Verify explicit tie-break precedence across every Label field.
	withLabel := func(l Label) Diagnostic {
		d := base
		d.Labels = []Label{l}
		return d
	}
	baseLbl := withLabel(Label{File: "a.proto", Span: span.Span{Start: 1, End: 2}, Message: "m"})
	higherLbls := []Diagnostic{
		withLabel(Label{File: "b.proto", Span: span.Span{Start: 0, End: 0}, Message: "a"}),
		withLabel(Label{File: "a.proto", Span: span.Span{Start: 2, End: 2}, Message: "a"}),
		withLabel(Label{File: "a.proto", Span: span.Span{Start: 1, End: 3}, Message: "a"}),
		withLabel(Label{File: "a.proto", Span: span.Span{Start: 1, End: 2}, Message: "z"}),
	}
	for i, hi := range higherLbls {
		if got := Compare(baseLbl, hi); got >= 0 {
			t.Errorf("label case %d: Compare(baseLbl, hi) = %d, want < 0", i, got)
		}
		if got := Compare(hi, baseLbl); got <= 0 {
			t.Errorf("label case %d: Compare(hi, baseLbl) = %d, want > 0", i, got)
		}
	}

	gen := diagnosticGen()
	rapid.Check(t, func(rt *rapid.T) {
		a := gen.Draw(rt, "a")
		b := gen.Draw(rt, "b")
		c := gen.Draw(rt, "c")

		if Compare(a, a) != 0 {
			rt.Fatalf("irreflexive Compare(a, a) != 0")
		}
		ab := Compare(a, b)
		ba := Compare(b, a)
		if (ab < 0 && ba <= 0) || (ab > 0 && ba >= 0) || (ab == 0 && ba != 0) {
			rt.Fatalf("antisymmetry violated: Compare(a,b)=%d Compare(b,a)=%d", ab, ba)
		}
		bc := Compare(b, c)
		ac := Compare(a, c)
		if ab <= 0 && bc <= 0 && ac > 0 {
			rt.Fatalf("transitivity violated: ab=%d bc=%d ac=%d", ab, bc, ac)
		}
	})
}
