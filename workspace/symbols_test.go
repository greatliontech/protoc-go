package workspace

import (
	"cmp"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"pgregory.net/rapid"
)

func TestDocumentWorkspaceSymbolsSemanticTokensAndFoldingRanges(t *testing.T) {
	t.Parallel()

	src := []byte(`// Line comment 1
// Line comment 2
edition = "2024";
package acme.sym;

import "google/protobuf/any.proto";
import "google/protobuf/timestamp.proto";

/* Multi-line
   block comment */
export enum OrderState {
  ORDER_STATE_UNSPECIFIED = 0;
  ORDER_STATE_PAID = 1;
}

export message Order {
  // Contextual keyword ` + "`message`" + ` used as a field name!
  string message = 1 [
    deprecated = true,
    json_name = "msg"
  ];
  OrderState state = 2;
  oneof target {
    string email = 3;
  }
}

service OrderService {
  rpc Place(Order) returns (stream Order);
}
`)

	opts := DefaultOptions()
	opts.Resolver = source.MustNewMap(map[string][]byte{"acme/order.proto": src})
	opts.Files = []string{"acme/order.proto"}
	ws, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()

	// 1. DocumentSymbols hierarchy (`package`, `OrderState` -> 2 values, `Order` -> fields + `oneof target`, `OrderService` -> `Place`).
	docSyms, err := snap.DocumentSymbols("acme/order.proto")
	if err != nil || len(docSyms) != 4 {
		t.Fatalf("DocumentSymbols len = %d (err=%v), want 4: %v", len(docSyms), err, docSyms)
	}
	if docSyms[1].Kind != compile.SymbolEnum || len(docSyms[1].Children) != 2 {
		t.Fatalf("unexpected OrderState DocumentSymbol: %+v", docSyms[1])
	}
	if docSyms[2].Kind != compile.SymbolMessage || len(docSyms[2].Children) != 3 {
		t.Fatalf("unexpected Order DocumentSymbol: %+v", docSyms[2])
	}

	// 2. WorkspaceSymbols case-insensitive query!
	wsSyms, err := snap.WorkspaceSymbols("order_state_paid")
	if err != nil || len(wsSyms) != 1 || wsSyms[0].FullName != "acme.sym.ORDER_STATE_PAID" || wsSyms[0].ContainerName != "acme.sym.OrderState" {
		t.Fatalf("WorkspaceSymbols(order_state_paid) = %+v (err=%v)", wsSyms, err)
	}
	if !containsFoldPrelowered("Acme.Sym.OrderState", "orderstate", true) ||
		containsFoldPrelowered("Short", "longer_needle", true) ||
		!containsFoldPrelowered("anything", "", true) ||
		!containsFoldPrelowered("Πρωτόκολλο", "πρωτό", false) ||
		!containsFoldPrelowered("Ⱥ", "ⱥ", false) ||
		containsFoldPrelowered("x", "ⱥ", false) {
		t.Fatalf("containsFoldPrelowered ASCII/Unicode boundary check failed")
	}

	// 3. SemanticTokens: contextual keyword `message` on `export message Order` -> SemKeyword,
	// whereas field named `string message = 1` -> SemProperty!
	semToks, err := snap.SemanticTokens("acme/order.proto")
	if err != nil || len(semToks) == 0 {
		t.Fatalf("SemanticTokens empty or err=%v", err)
	}
	sawMsgKeyword := false
	sawMsgProperty := false
	sawExportModifier := false
	sawDeprecatedDecl := false
	sawScalarDefaultLib := false
	sawWKTRefDefaultLib := false
	for _, st := range semToks {
		txt := string(src[st.Span.Start:st.Span.End])
		if txt == "export" && st.Kind == SemModifier {
			sawExportModifier = true
		}
		if txt == "message" && st.Kind == SemKeyword {
			sawMsgKeyword = true
		}
		if txt == "message" && st.Kind == SemProperty {
			sawMsgProperty = true
			if st.Modifiers&(SemModDeclaration|SemModDeprecated) == (SemModDeclaration | SemModDeprecated) {
				sawDeprecatedDecl = true
			}
		}
		if txt == "string" && st.Kind == SemType && st.Modifiers&SemModDefaultLibrary != 0 {
			sawScalarDefaultLib = true
		}
	}
	wktUser := []byte(`syntax = "proto2";
package acme.sym;
import "google/protobuf/timestamp.proto";

message OuterDep {
  option deprecated = true;
  message InnerMsg {}
  optional group CompactGrp = 1 [deprecated = true] {
    optional int32 x = 1;
  }
  optional group BodyGrp = 2 {
    option deprecated = true;
    optional int32 y = 1;
  }
}

message T {
  optional google.protobuf.Timestamp ts = 1;
  optional acme.sym.OuterDep.InnerMsg nested = 2;
}
`)
	snapWKT, _ := snap.Create("acme/wkt_tok.proto", wktUser)
	wktToks, err := snapWKT.SemanticTokens("acme/wkt_tok.proto")
	if err != nil {
		t.Fatalf("SemanticTokens(wkt_tok): %v", err)
	}
	sawGoogleNs := false
	sawProtobufNs := false
	sawOuterDepRefMod := false
	sawCompactGrpDep := false
	sawBodyGrpDep := false
	for _, st := range wktToks {
		txt := string(wktUser[st.Span.Start:st.Span.End])
		switch txt {
		case "Timestamp":
			if st.Kind == SemType && st.Modifiers&(SemModReadOnly|SemModDefaultLibrary) == (SemModReadOnly|SemModDefaultLibrary) {
				sawWKTRefDefaultLib = true
			}
		case "google":
			if st.Kind == SemNamespace {
				sawGoogleNs = true
			}
		case "protobuf":
			if st.Kind == SemNamespace {
				sawProtobufNs = true
			}
		case "OuterDep":
			if st.Modifiers&SemModDeclaration == 0 && st.Kind == SemType && st.Modifiers&SemModDeprecated != 0 {
				sawOuterDepRefMod = true
			}
		case "CompactGrp":
			if st.Modifiers&(SemModDeclaration|SemModDeprecated) == (SemModDeclaration | SemModDeprecated) {
				sawCompactGrpDep = true
			}
		case "BodyGrp":
			if st.Modifiers&(SemModDeclaration|SemModDeprecated) == (SemModDeclaration | SemModDeprecated) {
				sawBodyGrpDep = true
			}
		}
	}
	// Incomplete qualified reference `acme.common.` must classify prefix segments before `.` as SemNamespace!
	incompleteQual := []byte("syntax = \"proto3\";\npackage acme.sym;\nmessage U {\n  acme.common.\n}\n")
	snapIncomp, _ := snap.Create("acme/incomp_qual.proto", incompleteQual)
	incompToks, err := snapIncomp.SemanticTokens("acme/incomp_qual.proto")
	if err != nil {
		t.Fatalf("SemanticTokens(incomp_qual): %v", err)
	}
	sawCommonIncompNs := false
	for _, st := range incompToks {
		if string(incompleteQual[st.Span.Start:st.Span.End]) == "common" && st.Kind == SemNamespace {
			sawCommonIncompNs = true
		}
	}
	if !sawExportModifier || !sawMsgKeyword || !sawMsgProperty || !sawDeprecatedDecl ||
		!sawScalarDefaultLib || !sawWKTRefDefaultLib || !sawGoogleNs || !sawProtobufNs ||
		!sawOuterDepRefMod || !sawCompactGrpDep || !sawBodyGrpDep || !sawCommonIncompNs {
		t.Fatalf("contextual SemanticTokens/Modifiers failed: exportMod=%v msgKw=%v msgProp=%v depDecl=%v scalarDefLib=%v wktDefLib=%v googleNs=%v pbNs=%v outerDepRef=%v compactGrp=%v bodyGrp=%v incompNs=%v",
			sawExportModifier, sawMsgKeyword, sawMsgProperty, sawDeprecatedDecl,
			sawScalarDefaultLib, sawWKTRefDefaultLib, sawGoogleNs, sawProtobufNs,
			sawOuterDepRefMod, sawCompactGrpDep, sawBodyGrpDep, sawCommonIncompNs)
	}

	// 4. FoldingRanges: imports group, multi-line `//` comment run, `/* ... */` block comment, and AST regions!
	folds, err := snap.FoldingRanges("acme/order.proto")
	if err != nil {
		t.Fatalf("FoldingRanges error: %v", err)
	}
	hasFoldKind := func(k FoldingKind) bool {
		return slices.ContainsFunc(folds, func(fr FoldingRange) bool { return fr.Kind == k })
	}
	if !hasFoldKind(FoldImports) || !hasFoldKind(FoldComment) || !hasFoldKind(FoldRegion) {
		t.Fatalf("expected FoldImports, FoldComment, and FoldRegion in %v", folds)
	}
	for _, fr := range folds {
		if fr.Kind.String() == "" {
			t.Fatalf("empty FoldingKind.String() for %v", fr)
		}
	}
	for _, st := range semToks {
		if st.Kind.String() == "" {
			t.Fatalf("empty SemanticTokenKind.String() for %v", st)
		}
	}
}

func TestSemanticTokensAndFoldingRangesUniversalOrderingAndBoundsRapid(t *testing.T) {
	t.Parallel()

	type symbolsScenario struct {
		files   map[string][]byte
		entries []string
	}

	dagCfg := protogen.DefaultDAGConfig()
	dagCfg.MinFiles = 1
	dagCfg.MaxFiles = 3
	dagCfg.MaxImportsPerFile = 2
	dagCfg.AllowOptionImports = true
	dagCfg.IncludeComments = true
	dagCfg.AST.IncludeComments = true
	dagCfg.AST.AllowUninterpretedOptions = true
	dagGen := protogen.SchemaDAGGen(dagCfg)

	draftCfg := protogen.DefaultDraftConfig()
	draftCfg.AST.Path = "gen/draft.proto"
	draftCfg.AST.IncludeComments = true
	draftCfg.AST.AllowUninterpretedOptions = true
	draftGen := protogen.SpliceDraftFaults(draftCfg)

	triviaOpts := protogen.TriviaOptions{
		AllowBOM:                    true,
		AllowCRLF:                   true,
		AllowBlankLineExpansion:     true,
		AllowBlockCommentTightening: true,
	}

	cleanScenGen := rapid.Custom(func(rt *rapid.T) symbolsScenario {
		dag := dagGen.Draw(rt, "clean_dag")
		return symbolsScenario{
			files:   dag.SourceMap(),
			entries: slices.Clone(dag.EntryPaths),
		}
	})
	triviaScenGen := rapid.Custom(func(rt *rapid.T) symbolsScenario {
		dag := dagGen.Draw(rt, "trivia_dag")
		fileFrac := protogen.FracGen().Draw(rt, "trivia_file_frac")
		files := dag.SourceMap()
		target := dag.Files[protogen.ScaleFrac(fileFrac, len(dag.Files))]
		files[target.Path] = []byte(protogen.PerturbTrivia(rt, target.Source, triviaOpts))
		return symbolsScenario{
			files:   files,
			entries: slices.Clone(dag.EntryPaths),
		}
	})
	draftScenGen := rapid.Custom(func(rt *rapid.T) symbolsScenario {
		dag := dagGen.Draw(rt, "base_dag")
		draft := draftGen.Draw(rt, "draft_file")
		files := dag.SourceMap()
		files["gen/draft.proto"] = []byte(draft.BrokenSource)
		return symbolsScenario{
			files:   files,
			entries: append(slices.Clone(dag.EntryPaths), "gen/draft.proto"),
		}
	})
	scenGen := rapid.OneOf(cleanScenGen, triviaScenGen, draftScenGen)

	rapid.Check(t, func(rt *rapid.T) {
		scen := scenGen.Draw(rt, "scenario")
		querySymFrac := protogen.FracGen().Draw(rt, "query_sym_frac")
		flipUpper := rapid.Bool().Draw(rt, "flip_upper")

		ws, err := New(Options{
			Resolver:               source.MustNewMap(scen.files),
			Files:                  scen.entries,
			IncludeStandardImports: true,
			AllowUnstable:          true,
		})
		if err != nil {
			rt.Fatalf("New: %v", err)
		}
		snap := ws.Snapshot()

		for _, path := range scen.entries {
			buf := scen.files[path]
			tree, tErr := snap.Tree(path)
			if tErr != nil {
				rt.Fatalf("Tree(%s): %v", path, tErr)
			}
			li, lErr := snap.LineIndex(path)
			if lErr != nil {
				rt.Fatalf("LineIndex(%s): %v", path, lErr)
			}

			sem, sErr := snap.SemanticTokens(path)
			if sErr != nil {
				rt.Fatalf("SemanticTokens(%s): %v", path, sErr)
			}
			for _, tokSet := range [][]SemanticToken{sem, SemanticTokensFromTree(tree)} {
				prevEnd := 0
				for i, st := range tokSet {
					if st.Span.Start < prevEnd || st.Span.End <= st.Span.Start || st.Span.End > len(buf) {
						rt.Fatalf("SemanticTokens(%s)[%d] invalid/overlapping span %v (prevEnd=%d, len=%d)",
							path, i, st.Span, prevEnd, len(buf))
					}
					if st.Kind.String() == "unknown" {
						rt.Fatalf("SemanticTokens(%s)[%d] unknown kind %v", path, i, st.Kind)
					}
					prevEnd = st.Span.End
				}
			}

			docSyms, dErr := snap.DocumentSymbols(path)
			if dErr != nil {
				rt.Fatalf("DocumentSymbols(%s): %v", path, dErr)
			}
			if !slices.EqualFunc(docSyms, DocumentSymbolsFromTree(tree), equalDocSymbolExact) {
				rt.Fatalf("DocumentSymbols(%s) != DocumentSymbolsFromTree", path)
			}
			var checkDocSymList func(list []DocumentSymbol, parentSpan span.Span)
			checkDocSymList = func(list []DocumentSymbol, parentSpan span.Span) {
				rt.Helper()
				for i, ds := range list {
					if ds.Span.Start < parentSpan.Start || ds.Span.End > parentSpan.End || ds.Span.End < ds.Span.Start {
						rt.Fatalf("DocumentSymbol(%s) %q Span %v outside parent %v",
							path, ds.Name, ds.Span, parentSpan)
					}
					if ds.SelectionSpan.Start < ds.Span.Start ||
						ds.SelectionSpan.End < ds.SelectionSpan.Start ||
						ds.SelectionSpan.End > ds.Span.End {
						rt.Fatalf("DocumentSymbol(%s) %q SelectionSpan %v outside Span %v",
							path, ds.Name, ds.SelectionSpan, ds.Span)
					}
					if i > 0 && ds.Span.Start < list[i-1].Span.Start {
						rt.Fatalf("DocumentSymbols(%s) siblings out of source order: %v before %v",
							path, list[i-1].Span, ds.Span)
					}
					checkDocSymList(ds.Children, ds.Span)
				}
			}
			checkDocSymList(docSyms, span.Span{Start: 0, End: len(buf)})

			folds, fErr := snap.FoldingRanges(path)
			if fErr != nil {
				rt.Fatalf("FoldingRanges(%s): %v", path, fErr)
			}
			if !slices.Equal(folds, FoldingRangesFromTree(tree)) {
				rt.Fatalf("FoldingRanges(%s) != FoldingRangesFromTree", path)
			}
			for i, fr := range folds {
				if fr.Span.Start < 0 || fr.Span.End <= fr.Span.Start || fr.Span.End > len(buf) {
					rt.Fatalf("FoldingRange(%s)[%d] out of bounds: %+v (len=%d)", path, i, fr, len(buf))
				}
				if fr.Kind.String() == "unknown" {
					rt.Fatalf("FoldingRange(%s)[%d] unknown kind %v", path, i, fr.Kind)
				}
				pStart, ok1 := li.OffsetToPos(fr.Span.Start)
				pEnd, ok2 := li.OffsetToPos(fr.Span.End)
				if !ok1 || !ok2 || pEnd.Line <= pStart.Line {
					rt.Fatalf("FoldingRange(%s)[%d] not multi-line: %+v (%v..%v)",
						path, i, fr, pStart, pEnd)
				}
				if i > 0 {
					prev := folds[i-1]
					ord := cmp.Or(
						cmp.Compare(prev.Span.Start, fr.Span.Start),
						cmp.Compare(prev.Span.End, fr.Span.End),
						cmp.Compare(prev.Kind, fr.Kind),
					)
					if ord >= 0 {
						rt.Fatalf("FoldingRanges(%s) not strictly sorted/deduped: %+v before %+v", path, prev, fr)
					}
				}
			}
		}

		allWS, wErr := snap.WorkspaceSymbols("")
		if wErr != nil {
			rt.Fatalf("WorkspaceSymbols(\"\"): %v", wErr)
		}
		for i, wsSym := range allWS {
			fBuf := scen.files[wsSym.File]
			if wsSym.Span.Start < 0 || wsSym.SelectionSpan.Start < wsSym.Span.Start ||
				wsSym.SelectionSpan.End < wsSym.SelectionSpan.Start ||
				wsSym.SelectionSpan.End > wsSym.Span.End ||
				wsSym.Span.End > len(fBuf) {
				rt.Fatalf("WorkspaceSymbols[%d] out-of-bounds %+v (len=%d)", i, wsSym, len(fBuf))
			}
			if i > 0 {
				prev := allWS[i-1]
				ord := cmp.Or(
					cmp.Compare(prev.File, wsSym.File),
					cmp.Compare(prev.Span.Start, wsSym.Span.Start),
					cmp.Compare(prev.FullName, wsSym.FullName),
				)
				if ord > 0 {
					rt.Fatalf("WorkspaceSymbols not sorted: %+v before %+v", prev, wsSym)
				}
			}
		}

		if len(allWS) > 0 {
			target := allWS[protogen.ScaleFrac(querySymFrac, len(allWS))]
			query := target.Name
			if len(query) > 3 {
				query = query[1 : len(query)-1]
			}
			if flipUpper {
				query = strings.ToUpper(query)
			} else {
				query = strings.ToLower(query)
			}
			matched, mErr := snap.WorkspaceSymbols(query)
			if mErr != nil {
				rt.Fatalf("WorkspaceSymbols(%q): %v", query, mErr)
			}
			needleLower := strings.ToLower(query)
			foundTarget := false
			for _, m := range matched {
				if m == target {
					foundTarget = true
				}
				if !strings.Contains(strings.ToLower(m.Name), needleLower) &&
					!strings.Contains(strings.ToLower(string(m.FullName)), needleLower) {
					rt.Fatalf("WorkspaceSymbols(%q) returned non-matching symbol %+v", query, m)
				}
			}
			if !foundTarget {
				rt.Fatalf("WorkspaceSymbols(%q) missed target %+v (got %d results)", query, target, len(matched))
			}
		}
	})
}

func TestPureFromTreeOutlineFoldingAndSemanticTokens(t *testing.T) {
	t.Parallel()

	if DocumentSymbolsFromTree(nil) != nil || FoldingRangesFromTree(nil) != nil || SemanticTokensFromTree(nil) != nil {
		t.Fatalf("expected nil slices for nil *syntax.Tree")
	}

	raw := []byte("// line 1\n// line 2\nsyntax = \"proto3\";\npackage acme.v1;\nmessage Box {\n  string id = 1;\n}\n")
	tree := syntax.Parse(raw, syntax.Options{File: "acme/box.proto"})

	ws, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"acme/box.proto": raw}),
		Files:                  []string{"acme/box.proto"},
		IncludeStandardImports: false,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()

	wantSyms, _ := snap.DocumentSymbols("acme/box.proto")
	gotSyms := DocumentSymbolsFromTree(tree)
	if len(gotSyms) != len(wantSyms) || len(gotSyms) != 2 || gotSyms[1].Name != "Box" {
		t.Fatalf("DocumentSymbolsFromTree = %v, want %v", gotSyms, wantSyms)
	}

	wantFolds, _ := snap.FoldingRanges("acme/box.proto")
	gotFolds := FoldingRangesFromTree(tree)
	if !slices.Equal(gotFolds, wantFolds) {
		t.Fatalf("FoldingRangesFromTree = %v, want %v", gotFolds, wantFolds)
	}

	gotSem := SemanticTokensFromTree(tree)
	if len(gotSem) == 0 || gotSem[0].Kind != SemComment {
		t.Fatalf("SemanticTokensFromTree = %v, expected leading SemComment", gotSem)
	}
}

func TestDocumentHighlightsSelectionRangesAndDeprecatedSymbols(t *testing.T) {
	t.Parallel()

	src := []byte(`// Header comment
syntax = "proto2";
package acme.hl;

import "google/protobuf/descriptor.proto";

extend google.protobuf.MessageOptions {
  optional string tag_opt = 50001;
}

enum LegacyState {
  option deprecated = true;
  LEGACY_UNSPECIFIED = 0;
  LEGACY_OLD = 1 [deprecated = true];
}

message Item {
  option (tag_opt) = "primary";
  optional string id = 1 [deprecated = true];
  optional LegacyState state = 2;
  optional Item parent = 3;
}

service ItemService {
  option deprecated = true;
  rpc GetItem(Item) returns (acme.hl.Item) {
    option deprecated = true;
  }
}
`)

	ws, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"acme/hl.proto": src}),
		Files:                  []string{"acme/hl.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()

	// 1. DocumentSymbols & WorkspaceSymbols surface `Deprecated: true` accurately!
	docSyms, err := snap.DocumentSymbols("acme/hl.proto")
	if err != nil {
		t.Fatalf("DocumentSymbols: %v", err)
	}
	var sawDepEnum, sawDepEnumVal, sawDepField, sawDepSvc, sawDepMethod bool
	for _, ds := range docSyms {
		switch ds.Name {
		case "LegacyState":
			sawDepEnum = ds.Deprecated
			for _, ch := range ds.Children {
				if ch.Name == "LEGACY_OLD" && ch.Deprecated {
					sawDepEnumVal = true
				}
				if ch.Name == "LEGACY_UNSPECIFIED" && ch.Deprecated {
					t.Fatalf("LEGACY_UNSPECIFIED unexpectedly marked Deprecated")
				}
			}
		case "Item":
			if ds.Deprecated {
				t.Fatalf("Item unexpectedly marked Deprecated")
			}
			for _, ch := range ds.Children {
				if ch.Name == "id" && ch.Deprecated {
					sawDepField = true
				}
			}
		case "ItemService":
			sawDepSvc = ds.Deprecated
			for _, ch := range ds.Children {
				if ch.Name == "GetItem" && ch.Deprecated {
					sawDepMethod = true
				}
			}
		}
	}
	if !sawDepEnum || !sawDepEnumVal || !sawDepField || !sawDepSvc || !sawDepMethod {
		t.Fatalf("DocumentSymbols Deprecated flags missing: enum=%v ev=%v fld=%v svc=%v meth=%v",
			sawDepEnum, sawDepEnumVal, sawDepField, sawDepSvc, sawDepMethod)
	}

	wsSyms, err := snap.WorkspaceSymbols("legacy")
	if err != nil {
		t.Fatalf("WorkspaceSymbols: %v", err)
	}
	wsDep := make(map[string]bool)
	for _, s := range wsSyms {
		wsDep[s.Name] = s.Deprecated
	}
	if !wsDep["LegacyState"] || !wsDep["LEGACY_OLD"] || wsDep["LEGACY_UNSPECIFIED"] {
		t.Fatalf("WorkspaceSymbols Deprecated mismatch: %v", wsDep)
	}

	// 2. DocumentHighlights: declaration `Item` (Write) + 3 references (`optional Item parent`, `GetItem(Item)`, `returns (acme.hl.Item)`) (Read)!
	itemDeclOff := bytesIndex(src, "message Item") + len("message ")
	itemHLs, err := snap.DocumentHighlights("acme/hl.proto", itemDeclOff)
	if err != nil {
		t.Fatalf("DocumentHighlights(Item): %v", err)
	}
	if len(itemHLs) != 4 {
		t.Fatalf("DocumentHighlights(Item) len = %d, want 4: %v", len(itemHLs), itemHLs)
	}
	writeCount, readCount := 0, 0
	for _, h := range itemHLs {
		if h.Kind.String() == "" || h.Kind.String() == "unknown" {
			t.Fatalf("unexpected DocumentHighlightKind.String() for %v", h)
		}
		if string(src[h.Span.Start:h.Span.End]) != "Item" {
			t.Fatalf("highlighted span text = %q, want \"Item\"", string(src[h.Span.Start:h.Span.End]))
		}
		switch h.Kind {
		case HighlightWrite:
			writeCount++
		case HighlightRead:
			readCount++
		}
	}
	if writeCount != 1 || readCount != 3 {
		t.Fatalf("DocumentHighlights(Item) write=%d read=%d, want 1 write and 3 reads", writeCount, readCount)
	}

	// Highlighting `tag_opt` marks both its declaration and `option (tag_opt) = ...` assignment as HighlightWrite!
	tagOff := bytesIndex(src, "tag_opt = 50001") + 2
	tagHLs, err := snap.DocumentHighlights("acme/hl.proto", tagOff)
	if err != nil || len(tagHLs) != 2 || tagHLs[0].Kind != HighlightWrite || tagHLs[1].Kind != HighlightWrite {
		t.Fatalf("DocumentHighlights(tag_opt) = %v (err=%v), want 2 HighlightWrite occurrences", tagHLs, err)
	}

	// Highlighting `package acme.hl` highlights both the declaration (`HighlightWrite`) and `acme.hl` prefix in `acme.hl.Item` (`HighlightRead`)!
	pkgOff := bytesIndex(src, "acme.hl;") + 2
	pkgHLs, err := snap.DocumentHighlights("acme/hl.proto", pkgOff)
	if err != nil || len(pkgHLs) != 2 || pkgHLs[0].Kind != HighlightWrite || pkgHLs[1].Kind != HighlightRead {
		t.Fatalf("DocumentHighlights(package acme.hl) = %v (err=%v)", pkgHLs, err)
	}

	// 3. SelectionRanges inside `"primary"`, inside `Item` field `parent`, and inside `// Header comment`!
	strOff := bytesIndex(src, `"primary"`) + 3
	fldOff := bytesIndex(src, "parent = 3") + 2
	cmtOff := bytesIndex(src, "Header") + 2
	ranges, err := snap.SelectionRanges("acme/hl.proto", []int{strOff, fldOff, cmtOff})
	if err != nil || len(ranges) != 3 {
		t.Fatalf("SelectionRanges = %v (err=%v)", ranges, err)
	}
	// First range of `"primary"` is unquoted `primary`, second is `"primary"`!
	if len(ranges[0]) < 4 || string(src[ranges[0][0].Start:ranges[0][0].End]) != "primary" || string(src[ranges[0][1].Start:ranges[0][1].End]) != `"primary"` {
		t.Fatalf("unexpected string SelectionRanges chain: %v", ranges[0])
	}
	tree, _ := snap.Tree("acme/hl.proto")
	fromTree := SelectionRangesFromTree(tree, []int{strOff, fldOff, cmtOff})
	for i := range ranges {
		if !slices.Equal(ranges[i], fromTree[i]) {
			t.Fatalf("SelectionRangesFromTree[%d] = %v, want %v", i, fromTree[i], ranges[i])
		}
	}

	// 4. SelectionRanges inside nested comments and blank-line whitespace preserve enclosing block chains!
	nestedTriviaSrc := []byte("edition = \"2024\";\npackage acme.hl;\nexport message Outer {\n  export message Inner {\n    // inner comment\n    \n    string id = 1;\n  }\n}\n")
	nestedTree := syntax.Parse(nestedTriviaSrc, syntax.Options{File: "nested.proto"})
	innerCmtOff := bytesIndex(nestedTriviaSrc, "inner comment") + 3
	blankLineOff := bytesIndex(nestedTriviaSrc, "\n    \n    string") + 3
	triviaRanges := SelectionRangesFromTree(nestedTree, []int{innerCmtOff, blankLineOff})
	if len(triviaRanges[0]) < 6 {
		t.Fatalf("expected comment inside Inner to expand through comment -> Inner body -> Inner -> Outer body -> Outer -> file, got %d levels: %v", len(triviaRanges[0]), triviaRanges[0])
	}
	if len(triviaRanges[1]) < 5 {
		t.Fatalf("expected blank line inside Inner to expand through Inner body -> Inner -> Outer body -> Outer -> file, got %d levels: %v", len(triviaRanges[1]), triviaRanges[1])
	}
}

func TestSelectionRangesUniversalContainmentAndStrictExpansionRapid(t *testing.T) {
	t.Parallel()

	astCfg := protogen.DefaultASTConfig()
	astCfg.Path = "sel.proto"
	astCfg.AllowUninterpretedOptions = true
	astCfg.IncludeComments = true
	fileGen := protogen.FileASTGen(astCfg)

	draftCfg := protogen.DefaultDraftConfig()
	draftCfg.AST = astCfg
	draftGen := protogen.SpliceDraftFaults(draftCfg)

	triviaOpts := protogen.TriviaOptions{
		AllowBOM:                    true,
		AllowCRLF:                   true,
		AllowBlankLineExpansion:     true,
		AllowBlockCommentTightening: true,
	}

	srcGen := rapid.OneOf(
		rapid.Custom(func(rt *rapid.T) []byte {
			return []byte(fileGen.Draw(rt, "clean_ast").Source)
		}),
		rapid.Custom(func(rt *rapid.T) []byte {
			gf := fileGen.Draw(rt, "trivia_ast")
			return []byte(protogen.PerturbTrivia(rt, gf.Source, triviaOpts))
		}),
		rapid.Custom(func(rt *rapid.T) []byte {
			return []byte(draftGen.Draw(rt, "draft_ast").BrokenSource)
		}),
	)

	type selProbeSpec struct {
		mode int
		frac uint16
	}
	probeGen := rapid.Custom(func(rt *rapid.T) selProbeSpec {
		return selProbeSpec{
			mode: rapid.SampledFrom([]int{0, -2, -1, 1, 2}).Draw(rt, "mode"),
			frac: protogen.FracGen().Draw(rt, "frac"),
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		buf := srcGen.Draw(rt, "src")
		probeSpecs := rapid.SliceOfN(probeGen, 1, 32).Draw(rt, "probes")

		tree := syntax.Parse(buf, syntax.Options{File: "sel.proto"})
		docSyms := DocumentSymbolsFromTree(tree)
		var declSpans []span.Span
		var collectDeclSpans func(list []DocumentSymbol)
		collectDeclSpans = func(list []DocumentSymbol) {
			for _, ds := range list {
				if ds.Kind != compile.SymbolPackage &&
					ds.SelectionSpan.Len() > 0 &&
					(ds.SelectionSpan.Start > 0 || ds.SelectionSpan.End < len(buf)) {
					declSpans = append(declSpans, ds.SelectionSpan)
				}
				collectDeclSpans(ds.Children)
			}
		}
		collectDeclSpans(docSyms)

		offsets := make([]int, 0, len(probeSpecs)+len(declSpans)+6)
		offsets = append(offsets, -2, -1, 0, len(buf), len(buf)+1, len(buf)+2)
		for _, p := range probeSpecs {
			switch {
			case p.mode < 0:
				offsets = append(offsets, p.mode)
			case p.mode > 0:
				offsets = append(offsets, len(buf)+p.mode)
			default:
				offsets = append(offsets, protogen.ScaleFrac(p.frac, len(buf)+1))
			}
		}
		declBaseIdx := len(offsets)
		for _, dsp := range declSpans {
			offsets = append(offsets, dsp.Start)
		}

		ws, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"sel.proto": buf}),
			Files:                  []string{"sel.proto"},
			IncludeStandardImports: false,
		})
		if err != nil {
			rt.Fatalf("New: %v", err)
		}
		snap := ws.Snapshot()
		fromSnap, sErr := snap.SelectionRanges("sel.proto", offsets)
		if sErr != nil {
			rt.Fatalf("SelectionRanges: %v", sErr)
		}

		all := SelectionRangesFromTree(tree, offsets)
		if len(all) != len(offsets) || len(fromSnap) != len(offsets) {
			rt.Fatalf("SelectionRanges len=(%d, %d), want %d", len(fromSnap), len(all), len(offsets))
		}
		for idx, rawOff := range offsets {
			chain := all[idx]
			if !slices.Equal(chain, fromSnap[idx]) {
				rt.Fatalf("SelectionRanges != SelectionRangesFromTree at off=%d: %v vs %v",
					rawOff, fromSnap[idx], chain)
			}
			if len(chain) == 0 {
				rt.Fatalf("empty selection chain at off=%d", rawOff)
			}
			clampedOff := min(max(0, rawOff), len(buf))
			for j, sp := range chain {
				if sp.Start < 0 || sp.End < sp.Start || sp.End > len(buf) {
					rt.Fatalf("out-of-bounds span %v at off=%d idx=%d", sp, rawOff, j)
				}
				if clampedOff < sp.Start || clampedOff > sp.End {
					rt.Fatalf("span %v does not contain clamped off=%d (raw=%d) at idx=%d",
						sp, clampedOff, rawOff, j)
				}
				if j > 0 {
					prev := chain[j-1]
					if sp == prev || sp.Start > prev.Start || sp.End < prev.End {
						rt.Fatalf("non-expanding selection chain at off=%d: prev=%v cur=%v", rawOff, prev, sp)
					}
				}
			}
			last := chain[len(chain)-1]
			if last.Start != 0 || last.End != len(buf) {
				rt.Fatalf("outermost selection span = %v, want {0, %d}", last, len(buf))
			}
		}
		for i, dsp := range declSpans {
			chain := all[declBaseIdx+i]
			if len(chain) < 2 || chain[0] != dsp {
				rt.Fatalf("declaration selection chain at %v = %v, want innermost %v and len >= 2",
					dsp, chain, dsp)
			}
		}
	})
}

func bytesIndex(b []byte, sub string) int {
	for i := 0; i+len(sub) <= len(b); i++ {
		if string(b[i:i+len(sub)]) == sub {
			return i
		}
	}
	return -1
}

func BenchmarkWorkspaceSymbolsAndSemanticTokens(b *testing.B) {
	files := make(map[string][]byte, 16)
	paths := make([]string, 0, 16)
	for i := range 16 {
		p := fmt.Sprintf("acme/v1/svc_%02d.proto", i)
		paths = append(paths, p)
		files[p] = []byte(fmt.Sprintf(`edition = "2024";
package acme.v1;

export enum Status%02d {
  STATUS_%02d_UNSPECIFIED = 0;
  STATUS_%02d_ACTIVE = 1;
}

export message Record%02d {
  string id = 1;
  Status%02d status = 2;
  int64 updated_unix = 3;
}

service Service%02d {
  rpc Get(Record%02d) returns (Record%02d);
}
`, i, i, i, i, i, i, i, i))
	}
	ws, err := New(Options{
		Resolver:               source.MustNewMap(files),
		Files:                  paths,
		IncludeStandardImports: true,
	})
	if err != nil {
		b.Fatal(err)
	}
	snap := ws.Snapshot()
	// Warm initial parse & partial link caches to measure steady-state editor query latency.
	if _, err := snap.WorkspaceSymbols("record"); err != nil {
		b.Fatal(err)
	}
	if _, err := snap.SemanticTokens(paths[0]); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	for b.Loop() {
		syms, err := snap.WorkspaceSymbols("record1")
		if err != nil {
			b.Fatal(err)
		}
		toks, err := snap.SemanticTokens(paths[0])
		if err != nil {
			b.Fatal(err)
		}
		runtime.KeepAlive(syms)
		runtime.KeepAlive(toks)
	}
}

func TestSelectionRangesCommentBoundaryLookup(t *testing.T) {
	t.Parallel()

	src := []byte("/*first*//*second*/\nsyntax = \"proto3\";\nmessage M {} // tail\n")
	ws, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"a.proto": src}),
		Files:                  []string{"a.proto"},
		IncludeStandardImports: false,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()

	boundaryOff := len("/*first*/")
	tailEndOff := len(src) - 1 // right before final '\n', end of "// tail"

	ranges, err := snap.SelectionRanges("a.proto", []int{0, 4, boundaryOff, tailEndOff})
	if err != nil {
		t.Fatalf("SelectionRanges: %v", err)
	}
	if len(ranges) != 4 {
		t.Fatalf("len(ranges) = %d, want 4", len(ranges))
	}
	// Offset 0: start of /*first*/ -> full comment span [0, 9).
	if got := ranges[0][0]; got.Start != 0 || got.End != len("/*first*/") {
		t.Fatalf("offset 0 innermost span = %+v, want [0, %d)", got, len("/*first*/"))
	}
	// Offset 4: interior of /*first*/ -> inner text [2, 7) then full [0, 9).
	if got := ranges[1][0]; got.Start != 2 || got.End != len("/*first") {
		t.Fatalf("offset 4 innermost span = %+v, want [2, %d)", got, len("/*first"))
	}
	// Exact boundary between /*first*/ and /*second*/ picks /*first*/ consistently.
	if got := ranges[2][0]; got.Start != 0 || got.End != len("/*first*/") {
		t.Fatalf("boundary offset innermost span = %+v, want [0, %d)", got, len("/*first*/"))
	}
	// End of trailing comment "// tail" resolves to comment inner/full span.
	tailStart := len("/*first*//*second*/\nsyntax = \"proto3\";\nmessage M {} ")
	if got := ranges[3][0]; got.Start != tailStart+2 || got.End != tailEndOff {
		t.Fatalf("tail end innermost span = %+v, want [%d, %d)", got, tailStart+2, tailEndOff)
	}
}
