package diag

import (
	"slices"
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/span"
	"pgregory.net/rapid"
)

func TestBagNilZeroValueIsolationAndCounts(t *testing.T) {
	t.Parallel()

	var nilBag *Bag
	if nilBag.Len() != 0 || nilBag.HasErrors() || nilBag.ErrorCount() != 0 || nilBag.WarningCount() != 0 {
		t.Fatalf("nil Bag returned non-zero state")
	}
	if nilBag.Items() != nil || nilBag.Sorted() != nil {
		t.Fatalf("nil Bag must return nil slices")
	}

	var b Bag
	if b.Len() != 0 || b.HasErrors() || b.Items() != nil || b.Sorted() != nil {
		t.Fatalf("empty Bag returned non-empty state")
	}

	labels := []Label{{Span: span.Span{Start: 1, End: 2}, Message: "orig"}}
	b.Add(Diagnostic{
		Severity: SeverityWarning,
		Code:     "w1",
		File:     "b.proto",
		Span:     span.Span{Start: 10, End: 12},
		Message:  "warn 1",
		Labels:   labels,
	})
	// Mutate caller's labels slice after Add.
	labels[0].Message = "caller-mutated"

	if b.HasErrors() || b.ErrorCount() != 0 || b.WarningCount() != 1 || b.Len() != 1 {
		t.Fatalf("after warning: len=%d err=%d warn=%d hasErr=%v", b.Len(), b.ErrorCount(), b.WarningCount(), b.HasErrors())
	}

	b.Errorf("a.proto", span.Span{Start: 4, End: 5}, "e1", "bad %s", "tok")
	if !b.HasErrors() || b.ErrorCount() != 1 || b.WarningCount() != 1 {
		t.Fatalf("after 1st error: err=%d warn=%d hasErr=%v", b.ErrorCount(), b.WarningCount(), b.HasErrors())
	}
	b.Warnf("a.proto", span.Span{Start: 1, End: 3}, "w2", "heads %d", 2)
	b.AddAll(Diagnostic{
		Severity: SeverityError,
		Code:     "e2",
		File:     "a.proto",
		Span:     span.Span{Start: 4, End: 5},
		Message:  "earlier lexically",
	})

	if !b.HasErrors() || b.ErrorCount() != 2 || b.WarningCount() != 2 || b.Len() != 4 {
		t.Fatalf("counts mismatch: len=%d err=%d warn=%d hasErr=%v", b.Len(), b.ErrorCount(), b.WarningCount(), b.HasErrors())
	}

	items := b.Items()
	if items[0].Labels[0].Message != "orig" {
		t.Fatalf("Bag aliased caller Labels on Add: %q", items[0].Labels[0].Message)
	}
	// Mutate returned slice and nested Labels. Bag must remain untouched.
	items[0].Message = "mutated"
	items[0].Labels[0].Message = "mutated-label"
	fresh := b.Items()
	if fresh[0].Message != "warn 1" || fresh[0].Labels[0].Message != "orig" {
		t.Fatalf("Bag.Items leaked internal state: %+v", fresh[0])
	}

	sorted := b.Sorted()
	wantCodes := []Code{"w2", "e1", "e2", "w1"}
	gotCodes := []Code{sorted[0].Code, sorted[1].Code, sorted[2].Code, sorted[3].Code}
	if !slices.Equal(gotCodes, wantCodes) {
		t.Fatalf("Sorted codes = %v, want %v", gotCodes, wantCodes)
	}
}

func TestBagSortedPermutationInvarianceRapid(t *testing.T) {
	t.Parallel()

	type rankedDiagnostic struct {
		diag Diagnostic
		rank uint16
	}
	entryGen := rapid.Custom(func(rt *rapid.T) rankedDiagnostic {
		return rankedDiagnostic{
			diag: diagnosticGen().Draw(rt, "diag"),
			rank: protogen.FracGen().Draw(rt, "rank"),
		}
	})
	entriesGen := rapid.SliceOfN(entryGen, 0, 16)
	rapid.Check(t, func(rt *rapid.T) {
		entries := entriesGen.Draw(rt, "diags")
		ds := make([]Diagnostic, len(entries))
		for i, e := range entries {
			ds[i] = e.diag
		}

		var b1 Bag
		b1.AddAll(ds...)
		s1 := b1.Sorted()

		shuffled := slices.Clone(entries)
		slices.SortStableFunc(shuffled, func(a, b rankedDiagnostic) int {
			return int(a.rank) - int(b.rank)
		})
		perm := make([]Diagnostic, len(shuffled))
		for i, e := range shuffled {
			perm[i] = e.diag
		}
		var b2 Bag
		b2.AddAll(perm...)
		s2 := b2.Sorted()

		if len(s1) != len(s2) {
			rt.Fatalf("length mismatch %d vs %d", len(s1), len(s2))
		}
		for i := range s1 {
			if Compare(s1[i], s2[i]) != 0 {
				rt.Fatalf("permutation changed sorted output at %d: %+v vs %+v", i, s1[i], s2[i])
			}
			if i > 0 && Compare(s1[i-1], s1[i]) > 0 {
				rt.Fatalf("not sorted at %d: %+v > %+v", i, s1[i-1], s1[i])
			}
		}
	})
}
