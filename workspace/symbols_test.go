package workspace

import (
	"fmt"
	"runtime"
	"slices"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/source"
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

	rapid.Check(t, func(rt *rapid.T) {
		nMsgs := rapid.IntRange(0, 3).Draw(rt, "n_msgs")
		incomplete := rapid.Bool().Draw(rt, "incomplete")

		var buf []byte
		buf = append(buf, "// top line 1\n// top line 2\nedition = \"2024\";\npackage acme.r;\n"...)
		for i := range nMsgs {
			buf = append(buf, fmt.Sprintf("export message M%d {\n  string message = 1;\n  int32 count = 2;\n}\n", i)...)
		}
		if incomplete {
			buf = append(buf, "export message Broken {\n  string unfinished\n"...)
		}

		ws, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"r.proto": buf}),
			Files:                  []string{"r.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatalf("New: %v", err)
		}
		snap := ws.Snapshot()

		sem, err := snap.SemanticTokens("r.proto")
		if err != nil {
			rt.Fatalf("SemanticTokens: %v", err)
		}
		prevEnd := 0
		for i, st := range sem {
			if st.Span.Start < prevEnd || st.Span.End <= st.Span.Start || st.Span.End > len(buf) {
				rt.Fatalf("SemanticTokens[%d] invalid/overlapping span %v (prevEnd=%d, len=%d)", i, st.Span, prevEnd, len(buf))
			}
			prevEnd = st.Span.End
		}

		docSyms, err := snap.DocumentSymbols("r.proto")
		if err != nil {
			rt.Fatalf("DocumentSymbols: %v", err)
		}
		var checkDocSym func(ds DocumentSymbol)
		checkDocSym = func(ds DocumentSymbol) {
			if ds.SelectionSpan.Start < ds.Span.Start || ds.SelectionSpan.End > ds.Span.End || ds.Span.End > len(buf) {
				rt.Fatalf("DocumentSymbol %q SelectionSpan %v outside Span %v", ds.Name, ds.SelectionSpan, ds.Span)
			}
			for _, ch := range ds.Children {
				checkDocSym(ch)
			}
		}
		for _, ds := range docSyms {
			checkDocSym(ds)
		}

		folds, err := snap.FoldingRanges("r.proto")
		if err != nil {
			rt.Fatalf("FoldingRanges: %v", err)
		}
		for i, fr := range folds {
			if fr.Span.Start < 0 || fr.Span.End <= fr.Span.Start || fr.Span.End > len(buf) {
				rt.Fatalf("FoldingRange[%d] out of bounds: %v", i, fr)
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
