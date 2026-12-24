package workspace_test

import (
	"testing"

	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/workspace"
)

func FuzzWorkspaceEditorQueries(f *testing.F) {
	f.Add([]byte("edition = \"2024\";\npackage acme;\nexport message Order {\n  string id = 1;\n}\n"), uint16(42))
	f.Add([]byte("syntax = \"proto2\";\nmessage M { optional group G = 1 { optional int32 x = 2; } }\n"), uint16(35))
	f.Add([]byte("syntax = \"proto3\";\n/* a *//* b */\nmessage Incomplete { option ("), uint16(12))

	f.Fuzz(func(t *testing.T, raw []byte, rawOff uint16) {
		if len(raw) > 2048 {
			return
		}
		ws, err := workspace.New(workspace.Options{
			Resolver:               source.MustNewMap(map[string][]byte{"fuzz.proto": raw}),
			Files:                  []string{"fuzz.proto"},
			IncludeStandardImports: false,
		})
		if err != nil {
			t.Fatalf("workspace.New: %v", err)
		}
		snap := ws.Snapshot()
		off := 0
		if len(raw) > 0 {
			off = int(rawOff) % (len(raw) + 1)
		}
		checkSpan := func(label string, sp span.Span) {
			t.Helper()
			if sp.Start < 0 || sp.End < sp.Start || sp.End > len(raw) {
				t.Fatalf("%s out-of-bounds span %v for len=%d", label, sp, len(raw))
			}
		}

		res, err := snap.Compile([]string{"fuzz.proto"}, workspace.CompileOptions{
			IncludeImports:    true,
			IncludeSourceInfo: true,
			Partial:           true,
		})
		if err != nil || res == nil {
			t.Fatalf("Compile(Partial: true) failed: (%v, %v)", res, err)
		}
		for _, d := range res.Diagnostics() {
			if d.File == "fuzz.proto" {
				checkSpan("Compile diagnostic", d.Span)
			}
			for _, lbl := range d.Labels {
				lblFile := lbl.File
				if lblFile == "" {
					lblFile = d.File
				}
				if lblFile == "fuzz.proto" {
					checkSpan("Compile label", lbl.Span)
				}
			}
		}

		loc, err := snap.Locate("fuzz.proto", off)
		if err != nil {
			t.Fatalf("Locate(%d) error: %v", off, err)
		}
		if loc != nil {
			checkSpan("Locate.TokenSpan", loc.TokenSpan)
		}

		hov, err := snap.Hover("fuzz.proto", off)
		if err != nil {
			t.Fatalf("Hover(%d) error: %v", off, err)
		}
		if hov != nil {
			checkSpan("Hover.Span", hov.Span)
			_ = hov.Markdown()
		}

		items, err := snap.Completions("fuzz.proto", off)
		if err != nil {
			t.Fatalf("Completions(%d) error: %v", off, err)
		}
		for _, it := range items {
			checkSpan("Completion.ReplaceSpan", it.ReplaceSpan)
			if (it.Kind == workspace.CompletionKeyword) != (it.KeywordRole != workspace.KeywordNone) {
				t.Fatalf("CompletionKeyword role mismatch: %+v", it)
			}
		}

		if tag, ok, err := snap.NextMessageFieldNumber("fuzz.proto", off); err != nil {
			t.Fatalf("NextMessageFieldNumber(%d) error: %v", off, err)
		} else if ok && (tag < 1 || (tag >= 19000 && tag <= 19999)) {
			t.Fatalf("NextMessageFieldNumber(%d) returned invalid tag %d", off, tag)
		}

		sugSnap, sugOK, sugErr := snap.SuggestFieldNumber("fuzz.proto", off)
		if sugErr != nil {
			t.Fatalf("SuggestFieldNumber(%d) error: %v", off, sugErr)
		}
		sugSrc, sugSrcOK := workspace.SuggestFieldNumberInSource("fuzz.proto", raw, off)
		if sugOK != sugSrcOK || sugSnap != sugSrc {
			t.Fatalf("SuggestFieldNumber parity mismatch at %d: snap=(%+v,%v) src=(%+v,%v)", off, sugSnap, sugOK, sugSrc, sugSrcOK)
		}
		if sugOK {
			if sugSnap.Number < 1 || (sugSnap.Number >= 19000 && sugSnap.Number <= 19999) {
				t.Fatalf("SuggestFieldNumber(%d) returned invalid tag %d", off, sugSnap.Number)
			}
			checkSpan("SuggestFieldNumber.Edit.Span", sugSnap.Edit.Span)
			if _, applyErr := workspace.ApplyEdits(raw, []workspace.TextEdit{sugSnap.Edit}); applyErr != nil {
				t.Fatalf("ApplyEdits(SuggestFieldNumber) failed at %d: %v", off, applyErr)
			}
		}

		if _, err := snap.SuggestedImportsInSpan("fuzz.proto", span.Span{Start: off, End: min(len(raw), off+8)}); err != nil {
			t.Fatalf("SuggestedImportsInSpan(%d) error: %v", off, err)
		}

		if ed, already, ok, err := snap.PlanImportEdit("fuzz.proto", "google/protobuf/timestamp.proto"); err != nil {
			t.Fatalf("PlanImportEdit error: %v", err)
		} else if ok && !already {
			checkSpan("PlanImportEdit.Span", ed.Span)
			if _, applyErr := workspace.ApplyEdits(raw, []workspace.TextEdit{ed}); applyErr != nil {
				t.Fatalf("ApplyEdits(PlanImportEdit) failed: %v", applyErr)
			}
		}

		docSyms, err := snap.DocumentSymbols("fuzz.proto")
		if err != nil {
			t.Fatalf("DocumentSymbols error: %v", err)
		}
		var checkDocSyms func([]workspace.DocumentSymbol)
		checkDocSyms = func(syms []workspace.DocumentSymbol) {
			for _, ds := range syms {
				checkSpan("DocumentSymbol.Span", ds.Span)
				checkSpan("DocumentSymbol.SelectionSpan", ds.SelectionSpan)
				if ds.SelectionSpan.Start < ds.Span.Start || ds.SelectionSpan.End > ds.Span.End {
					t.Fatalf("DocumentSymbol SelectionSpan %v outside Span %v", ds.SelectionSpan, ds.Span)
				}
				checkDocSyms(ds.Children)
			}
		}
		checkDocSyms(docSyms)

		semToks, err := snap.SemanticTokens("fuzz.proto")
		if err != nil {
			t.Fatalf("SemanticTokens error: %v", err)
		}
		prevEnd := 0
		for _, st := range semToks {
			checkSpan("SemanticToken.Span", st.Span)
			if st.Span.Start == st.Span.End || st.Span.Start < prevEnd {
				t.Fatalf("SemanticTokens empty or unordered/overlapping: %v after %d", st.Span, prevEnd)
			}
			prevEnd = st.Span.End
		}

		folds, err := snap.FoldingRanges("fuzz.proto")
		if err != nil {
			t.Fatalf("FoldingRanges error: %v", err)
		}
		for _, fr := range folds {
			checkSpan("FoldingRange.Span", fr.Span)
		}

		ranges, err := snap.SelectionRanges("fuzz.proto", []int{off})
		if err != nil {
			t.Fatalf("SelectionRanges(%d) error: %v", off, err)
		}
		if len(ranges) != 1 || len(ranges[0]) == 0 {
			t.Fatalf("SelectionRanges(%d) returned %v, want non-empty single chain", off, ranges)
		}
		chain := ranges[0]
		for i, sp := range chain {
			checkSpan("SelectionRange", sp)
			if off < sp.Start || off > sp.End {
				t.Fatalf("SelectionRange[%d] %v does not contain offset %d", i, sp, off)
			}
			if i > 0 {
				prev := chain[i-1]
				if sp == prev || sp.Start > prev.Start || sp.End < prev.End {
					t.Fatalf("SelectionRanges not strictly expanding: [%d]=%v -> [%d]=%v", i-1, prev, i, sp)
				}
			}
		}
		if outer := chain[len(chain)-1]; outer.Start != 0 || outer.End != len(raw) {
			t.Fatalf("SelectionRanges outermost span = %v, want [0..%d)", outer, len(raw))
		}

		highlights, err := snap.DocumentHighlights("fuzz.proto", off)
		if err != nil {
			t.Fatalf("DocumentHighlights(%d) error: %v", off, err)
		}
		prevEnd = 0
		for _, hl := range highlights {
			checkSpan("DocumentHighlight.Span", hl.Span)
			if hl.Span.Start < prevEnd {
				t.Fatalf("DocumentHighlights unordered/overlapping: %v after %d", hl.Span, prevEnd)
			}
			prevEnd = hl.Span.End
		}

		if plan, err := snap.Rename("fuzz.proto", off, "RenamedSym"); err == nil && plan != nil {
			if edits := plan.Changes["fuzz.proto"]; len(edits) > 0 {
				if _, applyErr := workspace.ApplyEdits(raw, edits); applyErr != nil {
					t.Fatalf("ApplyEdits failed on Rename plan: %v", applyErr)
				}
			}
		}
	})
}
