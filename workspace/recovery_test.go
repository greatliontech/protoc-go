package workspace

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/syntax"
	"google.golang.org/protobuf/reflect/protoreflect"
	"pgregory.net/rapid"
)

func TestBuildCursorTreeLayoutAndEffectiveHeaders(t *testing.T) {
	t.Parallel()

	src := []byte(`edition = "2024";
import
package acme.recovered;
import public "dep/a.proto";
import option "dep/opt.proto";

export message Outer {
  string incomplete_stub
  export message SwallowedInner {
    int32 id = 1;
  }
}
`)
	tree := syntax.Parse(src, syntax.Options{File: "acme/broken.proto"})
	layout := buildCursorTreeLayout(tree)
	if msgs := slices.Collect(tree.View().Messages()); len(msgs) != 1 || len(slices.Collect(msgs[0].Messages())) != 1 || len(layout.blanked) != 0 {
		t.Fatalf("expected parser to recover Outer.SwallowedInner directly without blanking (blanked=%d)", len(layout.blanked))
	}

	var pkgs []protoreflect.FullName
	forEachEffectivePackage(tree, func(pd effectivePackageDecl) {
		if pd.hasName {
			pkgs = append(pkgs, pd.name)
		}
	})
	if !slices.Equal(pkgs, []protoreflect.FullName{"acme.recovered"}) {
		t.Fatalf("forEachEffectivePackage = %v, want [acme.recovered]", pkgs)
	}

	var imps []string
	forEachEffectiveImport(tree, func(id effectiveImportDecl) {
		if id.hasPath {
			imps = append(imps, fmt.Sprintf("%d:%s", id.modifier, id.unquotedPath))
		}
	})
	wantImps := []string{
		fmt.Sprintf("%d:dep/a.proto", syntax.ImportPublic),
		fmt.Sprintf("%d:dep/opt.proto", syntax.ImportOption),
	}
	if !slices.Equal(imps, wantImps) {
		t.Fatalf("forEachEffectiveImport = %v, want %v", imps, wantImps)
	}

	decls := indexCSTDeclarationsWithLayout(layout)
	var names []protoreflect.FullName
	for _, d := range decls {
		names = append(names, d.fullName)
	}
	for _, want := range []protoreflect.FullName{
		"acme.recovered.Outer",
		"acme.recovered.Outer.SwallowedInner",
		"acme.recovered.Outer.SwallowedInner.id",
	} {
		if !slices.Contains(names, want) {
			t.Fatalf("indexCSTDeclarationsWithLayout(%v) missing recovered %q", names, want)
		}
	}
}

func TestSwallowedBlockRecoveryDifferentialRapid(t *testing.T) {
	t.Parallel()

	depProto := []byte(`syntax = "proto2";
package dep.v1;
import "google/protobuf/descriptor.proto";
message Payload {
  optional string id = 1;
}
message Holder {
  optional string title = 1;
}
extend google.protobuf.MessageOptions {
  optional Holder msg_opt_holder = 50003;
}
`)

	topBrokenChoices := []string{
		"import \"dep/opts.proto\"",
		"import \"typing_incomplete",
		"option java_multiple_files = true",
		"option java_package =",
		"option java_package = \"typing_incomplete",
		"option java_package = \"esc\\\"",
		"package app.",
		"extend app.v1.",
		"package",
	}
	msgBrokenChoices := []string{
		"string draft",
		"repeated string",
		"dep.v1.",
		"int32 broken =",
		"reserved \"typing_incomplete",
		"option deprecated = true",
		"option deprecated =",
		"option deprecated = \"typing_incomplete",
		"option deprecated = \"esc\\\"",
		"string draft\n  /* multi-line\n     doc */",
		"int32 tagged = 90 [(f_opt) = {\n    id: \"1\"\n  }] ",
	}
	svcBrokenChoices := []string{
		"option deprecated = true",
		"option deprecated =",
		"option deprecated = \"typing_incomplete",
		"option deprecated = \"esc\\\"",
		"rpc Draft(dep.v1.Payload) returns (dep.v1.Payload)",
		"rpc Draft( // draft note",
		"rpc Draft(dep.v1.Payload",
	}
	enumBrokenChoices := []string{
		"",
		"BROKEN =",
		"BROKEN",
		"option deprecated =",
	}

	rapid.Check(t, func(rt *rapid.T) {
		isEd2024 := rapid.Bool().Draw(rt, "is_ed2024")
		hdr := "syntax = \"proto3\";\n"
		vis := ""
		if isEd2024 {
			hdr = "edition = \"2024\";\n"
			if rapid.Bool().Draw(rt, "multiline_vis") {
				vis = "export\n  "
			} else {
				vis = "export "
			}
		}
		topStub := rapid.SampledFrom(topBrokenChoices).Draw(rt, "top_stub")
		pkgHdr := "package app.v1;\n"
		if topStub == "package app." {
			pkgHdr = ""
		}
		msgStub1 := rapid.SampledFrom(msgBrokenChoices).Draw(rt, "msg_stub1")
		msgStub2 := rapid.SampledFrom(msgBrokenChoices).Draw(rt, "msg_stub2")
		svcStub := rapid.SampledFrom(svcBrokenChoices).Draw(rt, "svc_stub")
		enumStub := rapid.SampledFrom(enumBrokenChoices).Draw(rt, "enum_stub")
		includeSwallowedReserved := rapid.Bool().Draw(rt, "swallowed_reserved")
		includeRootedAfterStub := rapid.Bool().Draw(rt, "rooted_after_stub")
		includeMultiLineMapAfterStub := rapid.Bool().Draw(rt, "multiline_map_after_stub")

		cleanStubPreservingOffsets := func(s string) string {
			if s == "package app." {
				return "package app;"
			}
			if strings.HasPrefix(s, "int32 tagged = 90 ") && strings.HasSuffix(s, " ") {
				return s[:len(s)-1] + ";"
			}
			b := []byte(s)
			for i, ch := range b {
				if ch != '\n' {
					b[i] = ' '
				}
			}
			return string(b)
		}

		extraOuterLines := ""
		if includeSwallowedReserved {
			extraOuterLines += "  reserved 2 to 4;\n"
			if isEd2024 {
				extraOuterLines += "  reserved swallowed_res;\n"
			} else {
				extraOuterLines += "  reserved \"swallowed_\" \"res\";\n"
			}
		}
		if includeRootedAfterStub {
			extraOuterLines += "  .dep.v1.Payload rooted_after = 5;\n"
		}
		if includeMultiLineMapAfterStub {
			extraOuterLines += "  map<string,\n    dep.v1\n    .Payload> ml_map = 6;\n"
		}

		topSepChoices := []string{"\n", "/*\n*/", "\v/*\n*/", "\f\n", "//c\n"}
		if strings.Contains(topStub, "\"typing_incomplete") || strings.HasSuffix(topStub, "\\\"") {
			topSepChoices = []string{"\n", "\n/*\n*/", "\n//c\n"}
		}
		topSep := rapid.SampledFrom(topSepChoices).Draw(rt, "top_sep")
		cleanSep := topSep
		{
			sb := []byte(cleanSep)
			for i, ch := range sb {
				if ch != '\n' {
					sb[i] = ' '
				}
			}
			cleanSep = string(sb)
		}

		buildSrc := func(clean bool) string {
			tLine := topStub
			sep := topSep
			m1 := msgStub1
			m2 := msgStub2
			s1 := svcStub
			e1 := enumStub
			if clean {
				tLine = cleanStubPreservingOffsets(topStub)
				sep = cleanSep
				m1 = cleanStubPreservingOffsets(msgStub1)
				m2 = cleanStubPreservingOffsets(msgStub2)
				s1 = cleanStubPreservingOffsets(svcStub)
				e1 = cleanStubPreservingOffsets(enumStub)
			}
			return fmt.Sprintf(`%s%simport "dep/opts.proto";
%s%s%smessage Outer {
  int32 a = 1;
  %s
%s  %smessage Inner {
    option (dep.v1.msg_opt_holder) = { tit };
    google.protobuf.Timestamp sub_a = 1;
    int32 sub_b = 2;
    string sub_c = 
    %smessage Leaf {
      int32 leaf_a = 1;
    }
  }
  %s
  oneof outer_choice {
    string oc = 
  }
  enum Status {
    %s
    STATUS_ZERO = 0;
    reserved 1 to 2;
    STATUS_NEXT = 
  }
  int32 rename_probe = 98;
}

service Api {
  %s
  rpc Call(dep.v1.Payload) returns (dep.v1.Payload) {
    
  }
}
`, hdr, pkgHdr, tLine, sep, vis, m1, extraOuterLines, vis, vis, m2, e1, s1)
		}

		brokenSrc := []byte(buildSrc(false))
		cleanSrc := []byte(buildSrc(true))
		if len(brokenSrc) != len(cleanSrc) {
			rt.Fatalf("length mismatch %d vs %d", len(brokenSrc), len(cleanSrc))
		}

		mkSnap := func(src []byte) *Snapshot {
			ws, err := New(Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"dep/opts.proto": depProto,
					"app/main.proto": src,
				}),
				Files:                  []string{"app/main.proto"},
				ReadOnlyFiles:          []string{"dep/opts.proto"},
				IncludeStandardImports: true,
			})
			if err != nil {
				rt.Fatalf("New: %v", err)
			}
			return ws.Snapshot()
		}

		sBroken := mkSnap(brokenSrc)
		sClean := mkSnap(cleanSrc)

		probes := []int{
			strings.Index(string(cleanSrc), "{ tit }") + len("{ tit"),
			strings.Index(string(cleanSrc), "string sub_c = ") + len("string sub_c = "),
			strings.Index(string(cleanSrc), "string oc = ") + len("string oc = "),
			strings.Index(string(cleanSrc), "STATUS_NEXT = ") + len("STATUS_NEXT = "),
			strings.Index(string(cleanSrc), "rpc Call(dep.v1.Payload) returns (dep.v1.Payload) {\n    ") + len("rpc Call(dep.v1.Payload) returns (dep.v1.Payload) {\n    "),
		}
		for _, off := range probes {
			locB, errB := sBroken.Locate("app/main.proto", off)
			locC, errC := sClean.Locate("app/main.proto", off)
			if errB != nil || errC != nil || locB.EnclosingScope != locC.EnclosingScope {
				rt.Fatalf("Locate(%d) EnclosingScope broken=%q (%v) vs clean=%q (%v)\nbroken:\n%s",
					off, locB.EnclosingScope, errB, locC.EnclosingScope, errC, string(brokenSrc))
			}

			itemsB, errB := sBroken.Completions("app/main.proto", off)
			itemsC, errC := sClean.Completions("app/main.proto", off)
			if errB != nil || errC != nil || len(itemsB) != len(itemsC) {
				rt.Fatalf("Completions(%d) count broken=%d (%v) vs clean=%d (%v)\nbrokenItems=%+v\ncleanItems=%+v\nbroken:\n%s",
					off, len(itemsB), errB, len(itemsC), errC, itemsB, itemsC, string(brokenSrc))
			}
			for i := range itemsC {
				if itemsB[i].Label != itemsC[i].Label || itemsB[i].Kind != itemsC[i].Kind ||
					itemsB[i].KeywordRole != itemsC[i].KeywordRole || itemsB[i].ReplaceSpan != itemsC[i].ReplaceSpan {
					rt.Fatalf("Completions(%d)[%d] broken=%+v vs clean=%+v", off, i, itemsB[i], itemsC[i])
				}
			}

			tagB, okB, _ := sBroken.NextMessageFieldNumber("app/main.proto", off)
			tagC, okC, _ := sClean.NextMessageFieldNumber("app/main.proto", off)
			if okB != okC || tagB != tagC {
				rt.Fatalf("NextMessageFieldNumber(%d) broken=(%d,%v) vs clean=(%d,%v)", off, tagB, okB, tagC, okC)
			}
		}

		tsProbeOff := strings.Index(string(cleanSrc), "google.protobuf.Timestamp") + len("google.protobuf.Time")
		sugImpB, sErrB := sBroken.SuggestedImports("app/main.proto", tsProbeOff)
		sugImpC, sErrC := sClean.SuggestedImports("app/main.proto", tsProbeOff)
		if sErrB != nil || sErrC != nil || !slices.Equal(sugImpB, sugImpC) || !slices.Equal(sugImpC, []string{"google/protobuf/timestamp.proto"}) {
			rt.Fatalf("SuggestedImports(%d) broken=(%+v,%v) vs clean=(%+v,%v)", tsProbeOff, sugImpB, sErrB, sugImpC, sErrC)
		}

		hovNeedles := []struct {
			needle string
			delta  int
		}{
			{"sub_b = 2", 2},
			{"leaf_a = 1", 2},
			{"rpc Call", len("rpc Ca")},
		}
		if enumStub == "" {
			hovNeedles = append(hovNeedles, struct {
				needle string
				delta  int
			}{"STATUS_ZERO = 0", 2})
		}
		for _, hovNeedle := range hovNeedles {
			hOff := strings.Index(string(cleanSrc), hovNeedle.needle) + hovNeedle.delta
			hovB, hErrB := sBroken.Hover("app/main.proto", hOff)
			hovC, hErrC := sClean.Hover("app/main.proto", hOff)
			if hErrB != nil || hErrC != nil || hovB == nil || hovC == nil ||
				hovB.Descriptor == nil || hovC.Descriptor == nil ||
				hovB.Descriptor.FullName() != hovC.Descriptor.FullName() {
				rt.Fatalf("Hover(%q) broken=(%+v,%v) vs clean=(%+v,%v)\nbroken:\n%s",
					hovNeedle.needle, hovB, hErrB, hovC, hErrC, string(brokenSrc))
			}
		}

		if includeSwallowedReserved {
			renOff := strings.Index(string(cleanSrc), "rename_probe = 98") + 2
			_, errRenB := sBroken.Rename("app/main.proto", renOff, "swallowed_res")
			_, errRenC := sClean.Rename("app/main.proto", renOff, "swallowed_res")
			if (errRenB == nil) != (errRenC == nil) || errRenB == nil {
				rt.Fatalf("Rename(rename_probe -> swallowed_res) brokenErr=%v vs cleanErr=%v\nbroken:\n%s",
					errRenB, errRenC, string(brokenSrc))
			}
		}

		// Universal laminar AST invariants across DocumentSymbols, FoldingRanges, and SelectionRanges
		// on `sBroken`: blanked pre-block statements must NEVER leak spans, phantom folds, or
		// stolen selection ancestors past their own line/token bounds into recovered blocks.
		docSymsB, dErr := sBroken.DocumentSymbols("app/main.proto")
		if dErr != nil {
			rt.Fatalf("DocumentSymbols: %v", dErr)
		}
		var checkSymHierarchy func(syms []DocumentSymbol)
		checkSymHierarchy = func(syms []DocumentSymbol) {
			for i, sym := range syms {
				if sym.Span.Start < 0 || sym.Span.End > len(brokenSrc) || sym.Span.End < sym.Span.Start ||
					sym.SelectionSpan.Start < sym.Span.Start || sym.SelectionSpan.End > sym.Span.End ||
					sym.SelectionSpan.End < sym.SelectionSpan.Start {
					rt.Fatalf("invalid DocumentSymbol span %+v\nbroken:\n%s", sym, string(brokenSrc))
				}
				if i > 0 && syms[i-1].Span.End > sym.Span.Start {
					rt.Fatalf("overlapping sibling DocumentSymbols %+v vs %+v\nbroken:\n%s", syms[i-1], sym, string(brokenSrc))
				}
				checkSymHierarchy(sym.Children)
			}
		}
		checkSymHierarchy(docSymsB)

		foldsB, fErr := sBroken.FoldingRanges("app/main.proto")
		if fErr != nil {
			rt.Fatalf("FoldingRanges: %v", fErr)
		}

		type stubWindow struct {
			text  string
			start int
		}
		topPos := strings.Index(string(brokenSrc), topStub+"\n"+vis+"message Outer")
		m2Pos := strings.Index(string(brokenSrc), "  "+msgStub2+"\n  oneof outer_choice") + 2
		s1Pos := strings.Index(string(brokenSrc), "  "+svcStub+"\n  rpc Call") + 2
		windows := []stubWindow{
			{text: topStub, start: topPos},
			{text: msgStub2, start: m2Pos},
			{text: svcStub, start: s1Pos},
		}
		if extraOuterLines == "" {
			m1Pos := strings.Index(string(brokenSrc), "  "+msgStub1+"\n  "+vis+"message Inner") + 2
			windows = append(windows, stubWindow{text: msgStub1, start: m1Pos})
		}
		for _, w := range windows {
			if w.start < 0 || len(w.text) == 0 {
				continue
			}
			wEnd := w.start + len(w.text)
			if !strings.Contains(w.text, "\n") {
				for _, fr := range foldsB {
					if fr.Kind == FoldRegion && fr.Span.Start >= w.start && fr.Span.Start < wEnd {
						rt.Fatalf("phantom FoldRegion %+v inside single-line blanked stub %q ([%d..%d))\nbroken:\n%s",
							fr, w.text, w.start, wEnd, string(brokenSrc))
					}
				}
			}
			probeOffs := []int{w.start, w.start + len(w.text)/2, wEnd}
			sels, selErr := sBroken.SelectionRanges("app/main.proto", probeOffs)
			if selErr != nil || len(sels) != len(probeOffs) {
				rt.Fatalf("SelectionRanges(%v): (%+v, %v)", probeOffs, sels, selErr)
			}
			for pi, chain := range sels {
				off := probeOffs[pi]
				for ci, sp := range chain {
					if sp.Start < 0 || sp.End > len(brokenSrc) || off < sp.Start || off > sp.End {
						rt.Fatalf("invalid SelectionRange[%d]=%+v at off=%d", ci, sp, off)
					}
					if ci > 0 && (sp.Start > chain[ci-1].Start || sp.End < chain[ci-1].End || sp == chain[ci-1]) {
						rt.Fatalf("non-expanding SelectionRange[%d]=%+v after %+v", ci, sp, chain[ci-1])
					}
					if sp.Start >= w.start && sp.End > wEnd && !(w.start == 0 && sp.End == len(brokenSrc)) {
						rt.Fatalf("SelectionRange %+v at off=%d leaked past stub %q ([%d..%d)) into recovered block\nbroken:\n%s",
							sp, off, w.text, w.start, wEnd, string(brokenSrc))
					}
				}
			}
		}
	})
}
