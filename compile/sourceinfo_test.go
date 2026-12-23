package compile

import (
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

func TestSourceCodeInfoDegenerateRootsBOMTabsQuirksAndRetentionPruning(t *testing.T) {
	t.Parallel()

	// 1. Degenerate 0-token root span rules (`""`, `"// hi"`, `"// hi\n"`).
	zeroTokenCases := []struct {
		name     string
		src      string
		wantSpan []int32
	}{
		{"empty", "", []int32{0, 0, 0}},
		{"single_line_comment_no_nl", "// hi", []int32{0, 5, 0}},
		{"single_line_comment_with_nl", "// hi\n", []int32{1, 0, 0, 0}},
	}
	for _, tc := range zeroTokenCases {
		res, err := Compile([]string{"empty.proto"}, Options{
			Resolver:          source.MustNewMap(map[string][]byte{"empty.proto": []byte(tc.src)}),
			IncludeSourceInfo: true,
		})
		if err != nil {
			t.Fatalf("%s: Compile error: %v", tc.name, err)
		}
		locs := res.DirectFiles()[0].SourceProto().GetSourceCodeInfo().GetLocation()
		if len(locs) != 1 || len(locs[0].GetPath()) != 0 || !slices.Equal(locs[0].GetSpan(), tc.wantSpan) {
			t.Fatalf("%s: root location = %v, want single root span %v", tc.name, locs, tc.wantSpan)
		}
	}

	// 2. UTF-8 BOM (+3 col on line 0), Tab-8 columns, Edition [12] header,
	// export/local starting at `message`/`enum` with zero visibility paths,
	// bare `;` detached comment survival, json_name duplicate [..., 10] pair,
	// single negative enum `reserved -5;` end-minus quirk, Stage-2 repeated
	// option occurrence indices, and RETENTION_SOURCE path pruning!
	files := map[string][]byte{
		"opt.proto": []byte(`edition = "2024";
package opt;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  repeated string rep_doc = 50001;
  string src_only = 50002 [retention = RETENTION_SOURCE];
}
`),
		"bom.proto": []byte("\xef\xbb\xbfedition = \"2024\";\n" +
			"package demo;\n" +
			"import option \"opt.proto\";\n\n" +
			"// Detached across bare semicolon!\n\n;\n" +
			"// Leading M comment\n" +
			"\texport message M {\n" +
			"  option (opt.rep_doc) = \"first\";\n" +
			"  option (opt.rep_doc) = \"second\";\n" +
			"  string f = 1 [json_name = \"customF\"];\n" +
			"}\n\n" +
			"export message StrippedOptsMsg {\n" +
			"  option (opt.src_only) = \"ephemeral\";\n" +
			"  int32 id = 1;\n" +
			"}\n\n" +
			"local enum NegEnum {\n" +
			"  option features.enum_type = CLOSED;\n" +
			"  NEG_ONE = 1;\n" +
			"  reserved -5;\n" +
			"}\n"),
	}

	resSrc, err := Compile([]string{"bom.proto"}, Options{
		Resolver:               source.MustNewMap(files),
		IncludeStandardImports: true,
		IncludeImports:         false,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("Compile(RetainSourceOptions=true) error: %v", err)
	}
	srcSCI := resSrc.DescriptorSet().GetFile()[0].GetSourceCodeInfo()

	findLocs := func(sci *descriptorpb.SourceCodeInfo, wantPath ...int32) []*descriptorpb.SourceCodeInfo_Location {
		var hits []*descriptorpb.SourceCodeInfo_Location
		for _, loc := range sci.GetLocation() {
			if slices.Equal(loc.GetPath(), wantPath) {
				hits = append(hits, loc)
			}
		}
		return hits
	}

	// Header `edition = "2024";` after 3-byte UTF-8 BOM starts at line 0, col 3 (`[0, 3, 20]`) under path `[12]`.
	hdrLocs := findLocs(srcSCI, 12)
	if len(hdrLocs) != 1 || !slices.Equal(hdrLocs[0].GetSpan(), []int32{0, 3, 20}) {
		t.Fatalf("BOM header [12] = %v, want [0 3 20]", hdrLocs)
	}

	// `import option "opt.proto";` recorded under `[15, 0]`.
	if optImpLocs := findLocs(srcSCI, 15, 0); len(optImpLocs) != 1 {
		t.Fatalf("expected [15, 0] location for import option, got %v", optImpLocs)
	}

	// `\texport message M` advances tab to col 8, consumes `export ` (7 cols), so `M` starts at `message` (col 15)!
	mLocs := findLocs(srcSCI, 4, 0)
	if len(mLocs) != 1 || mLocs[0].GetSpan()[1] != 15 {
		t.Fatalf("message M span = %v, want start_col 15 (at `message` after `\\texport `)", mLocs)
	}
	if len(mLocs[0].GetLeadingDetachedComments()) != 1 || mLocs[0].GetLeadingComments() != " Leading M comment\n" {
		t.Fatalf("bare `;` detached comment preservation failed: detached=%q leading=%q",
			mLocs[0].GetLeadingDetachedComments(), mLocs[0].GetLeadingComments())
	}
	// Visibility path `[4, 0, 11]` is NEVER emitted.
	if visLocs := findLocs(srcSCI, 4, 0, 11); len(visLocs) != 0 {
		t.Fatalf("unexpected visibility location [4, 0, 11]: %v", visLocs)
	}

	// Stage-2 repeated option occurrence indices `[4, 0, 7, 50001, 0]` and `[4, 0, 7, 50001, 1]`,
	// with zero leftover `[..., 999, ...]` UninterpretedOption locations!
	if len(findLocs(srcSCI, 4, 0, 7, 50001, 0)) != 1 || len(findLocs(srcSCI, 4, 0, 7, 50001, 1)) != 1 {
		t.Fatalf("missing Stage-2 repeated option indices [4,0,7,50001,0..1]")
	}
	for _, loc := range srcSCI.GetLocation() {
		if slices.Contains(loc.GetPath(), 999) {
			t.Fatalf("unrewritten Stage-1 UninterpretedOption path 999 survived: %v", loc)
		}
	}

	// Duplicate `json_name` `[4, 0, 2, 0, 10]` pair!
	if jsonLocs := findLocs(srcSCI, 4, 0, 2, 0, 10); len(jsonLocs) != 2 {
		t.Fatalf("json_name locations = %d, want 2", len(jsonLocs))
	}

	// Single negative enum `reserved -5;`: `start` (`[5, 0, 4, 0, 1]`) spans `-5` (2 cols),
	// whereas `end` (`[5, 0, 4, 0, 2]`) spans ONLY `-` (1 col wide)!
	resStart := findLocs(srcSCI, 5, 0, 4, 0, 1)
	resEnd := findLocs(srcSCI, 5, 0, 4, 0, 2)
	if len(resStart) != 1 || len(resEnd) != 1 {
		t.Fatalf("missing enum reserved start/end locations: %v / %v", resStart, resEnd)
	}
	if resStart[0].GetSpan()[2]-resStart[0].GetSpan()[1] != 2 || resEnd[0].GetSpan()[2]-resEnd[0].GetSpan()[1] != 1 {
		t.Fatalf("enum `reserved -5;` span widths: start=%v end=%v, want 2 and 1", resStart[0].GetSpan(), resEnd[0].GetSpan())
	}

	// Runtime retention (`RetainSourceOptions: false`) strips `StrippedOptsMsg`'s
	// sole RETENTION_SOURCE option AND prunes BOTH `[4, 1, 7, 50002]` AND emptied `[4, 1, 7]`!
	if len(findLocs(srcSCI, 4, 1, 7)) == 0 || len(findLocs(srcSCI, 4, 1, 7, 50002)) == 0 {
		t.Fatalf("expected source-retention [4, 1, 7] and [4, 1, 7, 50002] before stripping")
	}
	resRun, err := Compile([]string{"bom.proto"}, Options{
		Resolver:               source.MustNewMap(files),
		IncludeStandardImports: true,
		IncludeImports:         false,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    false,
	})
	if err != nil {
		t.Fatalf("Compile(RetainSourceOptions=false) error: %v", err)
	}
	runSCI := resRun.DescriptorSet().GetFile()[0].GetSourceCodeInfo()
	if len(findLocs(runSCI, 4, 1, 7)) != 0 || len(findLocs(runSCI, 4, 1, 7, 50002)) != 0 {
		t.Fatalf("expected runtime-retention stripping to prune [4, 1, 7] and [4, 1, 7, 50002], got %v", runSCI.GetLocation())
	}

	// Verify Partial: true + IncludeSourceInfo: true keeps Stage-1 and Stage-2
	// option indices synchronized when `option uninterpreted_option.foo = 1;` precedes `option deprecated = true;`!
	partialRes, pErr := Compile([]string{"sync.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"sync.proto": []byte("syntax = \"proto3\";\npackage p;\noption uninterpreted_option.foo = 1;\noption deprecated = true;\nmessage M { int32 x = 1; }\n"),
		}),
		IncludeStandardImports: true,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
		Partial:                true,
	})
	if pErr != nil {
		t.Fatalf("Partial Compile error: %v", pErr)
	}
	if !partialRes.HasErrors() {
		t.Fatalf("expected CodeOptionReservedName error diagnostic in Partial mode, got %v", partialRes.Diagnostics())
	}
	syncSCI := partialRes.DescriptorSet().GetFile()[0].GetSourceCodeInfo()
	hasDepPath := false
	for _, loc := range syncSCI.GetLocation() {
		if slices.Equal(loc.GetPath(), []int32{8, 23}) {
			hasDepPath = true
		}
	}
	if !hasDepPath {
		t.Fatalf("expected option deprecated = true to rewrite to [8, 23] despite preceding uninterpreted_option.foo: %v", syncSCI.GetLocation())
	}
}

func TestSourceCodeInfoSpanBoundsAndMonotonicityRapid(t *testing.T) {
	t.Parallel()

	dagCfg := protogen.DefaultDAGConfig()
	dagCfg.IncludeComments = true
	dagCfg.AllowOptionImports = true
	dagGen := protogen.SchemaDAGGen(dagCfg)

	triviaOpts := protogen.DefaultTriviaOptions()
	triviaOpts.AllowBOM = true

	rapid.Check(t, func(rt *rapid.T) {
		dag := dagGen.Draw(rt, "dag")
		retainOptions := rapid.Bool().Draw(rt, "retain_options")
		files := dag.SourceMap()
		sinkPath := dag.EntryPaths[len(dag.EntryPaths)-1]
		files[sinkPath] = []byte(protogen.PerturbTrivia(rt, string(files[sinkPath]), triviaOpts))

		res, err := Compile(dag.EntryPaths, Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
			IncludeImports:         false,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    retainOptions,
		})
		if err != nil {
			rt.Fatalf("Compile failed: %v", err)
		}
		if len(res.DescriptorSet().GetFile()) != len(dag.EntryPaths) {
			rt.Fatalf("emitted file count = %d, want %d", len(res.DescriptorSet().GetFile()), len(dag.EntryPaths))
		}
		for _, fdp := range res.DescriptorSet().GetFile() {
			rawSrc := string(files[fdp.GetName()])
			lineCount := strings.Count(rawSrc, "\n") + 1
			sci := fdp.GetSourceCodeInfo()
			if len(sci.GetLocation()) == 0 {
				rt.Fatalf("%s: expected non-empty SourceCodeInfo", fdp.GetName())
			}
			sawAttachedComment := false
			for idx, loc := range sci.GetLocation() {
				sp := loc.GetSpan()
				if len(sp) != 3 && len(sp) != 4 {
					rt.Fatalf("%s loc[%d] invalid span len %d: %v", fdp.GetName(), idx, len(sp), sp)
				}
				for _, v := range sp {
					if v < 0 {
						rt.Fatalf("%s loc[%d] negative span coordinate: %v", fdp.GetName(), idx, sp)
					}
				}
				if int(sp[0]) >= lineCount {
					rt.Fatalf("%s loc[%d] start_line %d >= lineCount %d", fdp.GetName(), idx, sp[0], lineCount)
				}
				if len(sp) == 3 && sp[2] < sp[1] {
					rt.Fatalf("%s loc[%d] end_col < start_col on single-line span: %v", fdp.GetName(), idx, sp)
				}
				if len(sp) == 4 && (sp[2] < sp[0] || int(sp[2]) >= lineCount) {
					rt.Fatalf("%s loc[%d] invalid multi-line span (lineCount=%d): %v", fdp.GetName(), idx, lineCount, sp)
				}
				if slices.Contains(loc.GetPath(), 999) {
					rt.Fatalf("%s loc[%d] unrewritten path 999 survived: %v", fdp.GetName(), idx, loc.GetPath())
				}
				if loc.LeadingComments != nil || loc.TrailingComments != nil || len(loc.GetLeadingDetachedComments()) > 0 {
					sawAttachedComment = true
				}
			}
			if len(protogen.ExtractComments(rawSrc)) > 0 && !sawAttachedComment {
				rt.Fatalf("%s had source comments %v but zero attached SourceCodeInfo comments\n%s",
					fdp.GetName(), protogen.ExtractComments(rawSrc), rawSrc)
			}
		}
	})
}
