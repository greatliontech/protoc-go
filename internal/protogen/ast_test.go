package protogen_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/format"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/syntax"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

func TestSyntaxLevelPropertiesAndNilDAG(t *testing.T) {
	t.Parallel()

	if (*protogen.GeneratedDAG)(nil).SourceMap() != nil {
		t.Fatalf("nil GeneratedDAG.SourceMap() != nil")
	}
	if protogen.SyntaxUnspecified.String() != "proto3" {
		t.Fatalf("SyntaxUnspecified.String() = %q, want proto3", protogen.SyntaxUnspecified.String())
	}
	if protogen.SyntaxUnspecified.DescriptorEdition() != descriptorpb.Edition_EDITION_PROTO3 {
		t.Fatalf("SyntaxUnspecified.DescriptorEdition() = %v", protogen.SyntaxUnspecified.DescriptorEdition())
	}

	levels := []struct {
		level      protogen.SyntaxLevel
		wantStr    string
		wantHeader string
		isEd       bool
		vis        bool
		optImp     bool
		weakImp    bool
		strictVis  bool
		wantDescEd descriptorpb.Edition
	}{
		{protogen.Proto2, "proto2", `syntax = "proto2";`, false, false, false, true, false, descriptorpb.Edition_EDITION_PROTO2},
		{protogen.Proto3, "proto3", `syntax = "proto3";`, false, false, false, true, false, descriptorpb.Edition_EDITION_PROTO3},
		{protogen.Edition2023, "2023", `edition = "2023";`, true, false, false, true, false, descriptorpb.Edition_EDITION_2023},
		{protogen.Edition2024, "2024", `edition = "2024";`, true, true, true, false, false, descriptorpb.Edition_EDITION_2024},
		{protogen.Edition2026, "2026", `edition = "2026";`, true, true, true, false, true, descriptorpb.Edition(1002)},
	}
	for _, tc := range levels {
		if tc.level.String() != tc.wantStr || tc.level.HeaderLine() != tc.wantHeader {
			t.Fatalf("%v String/HeaderLine = (%q, %q)", tc.level, tc.level.String(), tc.level.HeaderLine())
		}
		if tc.level.IsEditions() != tc.isEd ||
			tc.level.SupportsVisibility() != tc.vis ||
			tc.level.SupportsOptionImport() != tc.optImp ||
			tc.level.SupportsWeakImport() != tc.weakImp ||
			tc.level.IsStrictVisibilityDefault() != tc.strictVis ||
			tc.level.DescriptorEdition() != tc.wantDescEd {
			t.Fatalf("capability mismatch for %v", tc.level)
		}
	}

	supportedEditions := map[descriptorpb.Edition]bool{
		descriptorpb.Edition_EDITION_PROTO2: true,
		descriptorpb.Edition_EDITION_PROTO3: true,
		descriptorpb.Edition_EDITION_2023:   true,
		descriptorpb.Edition_EDITION_2024:   true,
		descriptorpb.Edition(1002):          true,
	}
	edGen := protogen.EditionGen()
	seenEditions := make(map[descriptorpb.Edition]bool, len(supportedEditions))
	for seed := 1; seed <= 32; seed++ {
		ed := edGen.Example(seed)
		if !supportedEditions[ed] {
			t.Fatalf("EditionGen().Example(%d) emitted unsupported edition %v", seed, ed)
		}
		seenEditions[ed] = true
	}
	for ed := range supportedEditions {
		if !seenEditions[ed] {
			t.Fatalf("EditionGen() deterministic seeds 1..32 never emitted %v", ed)
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		ed := edGen.Draw(rt, "edition")
		if !supportedEditions[ed] {
			rt.Fatalf("EditionGen() emitted unsupported edition %v", ed)
		}
	})
}

func TestIdentAndQualifiedNameGenerators(t *testing.T) {
	t.Parallel()

	forbiddenPrefixes := []string{
		"has_",
		"clear_",
		"get_",
		"set_",
		"mutable_",
		"add_",
		"release_",
	}
	explicitPrefixMatrix := []struct {
		raw        string
		wantPrefix string
	}{
		{"", ""},
		{"___", ""},
		{"az", "az_"},
		{"AZ", "az_"},
		{"09", "p09_"},
		{"a09", "a09_"},
		{"item", "item_"},
		{"My_1_Prefix!", "my1prefix_"},
		{"has", "p_has_"},
		{"Has_", "p_has_"},
		{"clear", "p_clear_"},
		{"CLEAR!", "p_clear_"},
		{"get", "p_get_"},
		{"_Get_", "p_get_"},
		{"set", "p_set_"},
		{"SET", "p_set_"},
		{"mutable", "p_mutable_"},
		{"Mutable", "p_mutable_"},
		{"add", "p_add_"},
		{"ADD", "p_add_"},
		{"release", "p_release_"},
		{"Release_", "p_release_"},
	}

	// Exhaustively verify every explicit prefix regime deterministically and compile
	// all resulting Edition 2026 field identifiers in one message.
	var detFields strings.Builder
	detSeen := make(map[string]bool, len(explicitPrefixMatrix)*2)
	detTag := 1
	for _, tc := range explicitPrefixMatrix {
		for _, seed := range []int{1, 2} {
			val := protogen.IdentGen(tc.raw).Example(seed)
			if tc.wantPrefix != "" && !strings.HasPrefix(val, tc.wantPrefix) {
				t.Fatalf("IdentGen(%q).Example(%d) = %q, want prefix %q", tc.raw, seed, val, tc.wantPrefix)
			}
			for _, bad := range forbiddenPrefixes {
				if strings.HasPrefix(val, bad) {
					t.Fatalf("IdentGen(%q).Example(%d) = %q starts with forbidden accessor prefix %q", tc.raw, seed, val, bad)
				}
			}
			if !detSeen[val] {
				detSeen[val] = true
				fmt.Fprintf(&detFields, "  string %s = %d;\n", val, detTag)
				detTag++
			}
		}
	}
	detSrc := "edition = \"2026\";\npackage acme.v1;\nexport message DetCheck {\n" + detFields.String() + "}\n"
	detResolver, err := source.NewMap(map[string][]byte{"det_id.proto": []byte(detSrc)})
	if err != nil {
		t.Fatalf("source.NewMap: %v", err)
	}
	if detRes, err := compile.Compile([]string{"det_id.proto"}, compile.Options{Resolver: detResolver}); err != nil || len(detRes.Diagnostics()) != 0 {
		t.Fatalf("deterministic explicit prefix matrix failed Edition 2026 compile: err=%v diags=%v\n%s", err, detRes.Diagnostics(), detSrc)
	}

	explicitPrefixGen := rapid.Custom(func(rt *rapid.T) struct {
		raw        string
		wantPrefix string
		val        string
	} {
		tc := rapid.SampledFrom(explicitPrefixMatrix).Draw(rt, "explicit_case")
		val := protogen.IdentGen(tc.raw).Draw(rt, "explicit_val")
		return struct {
			raw        string
			wantPrefix string
			val        string
		}{
			raw:        tc.raw,
			wantPrefix: tc.wantPrefix,
			val:        val,
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		id := protogen.IdentGen("").Draw(rt, "id")
		arbRaw := rapid.StringN(0, 12, 12).Draw(rt, "arb_prefix")
		arbPrefixed := protogen.IdentGen(arbRaw).Draw(rt, "arb_prefixed")
		expDraw := explicitPrefixGen.Draw(rt, "explicit_draw")
		pkg := protogen.QualifiedNameGen().Draw(rt, "pkg")
		if id == "" || arbPrefixed == "" || expDraw.val == "" || pkg == "" {
			rt.Fatalf("empty identifier generated: id=%q arb=%q exp=%q pkg=%q", id, arbPrefixed, expDraw.val, pkg)
		}
		if expDraw.wantPrefix != "" && !strings.HasPrefix(expDraw.val, expDraw.wantPrefix) {
			rt.Fatalf("IdentGen(%q) = %q, want prefix %q", expDraw.raw, expDraw.val, expDraw.wantPrefix)
		}
		for _, bad := range forbiddenPrefixes {
			if strings.HasPrefix(id, bad) || strings.HasPrefix(arbPrefixed, bad) || strings.HasPrefix(expDraw.val, bad) {
				rt.Fatalf("IdentGen emitted forbidden accessor prefix %q: id=%q arb=%q (raw=%q) exp=%q",
					bad, id, arbPrefixed, arbRaw, expDraw.val)
			}
		}

		var fields strings.Builder
		tag := 1
		seenNames := map[string]bool{
			id:      true,
			"alpha": true,
		}
		fmt.Fprintf(&fields, "  int32 %s = %d;\n", id, tag)
		tag++
		if id != "alpha" {
			fmt.Fprintf(&fields, "  int32 alpha = %d;\n", tag)
			tag++
		}
		for _, cand := range []string{arbPrefixed, expDraw.val} {
			if !seenNames[cand] {
				seenNames[cand] = true
				fmt.Fprintf(&fields, "  string %s = %d;\n", cand, tag)
				tag++
			}
		}

		src := "edition = \"2026\";\npackage " + pkg + ";\nexport message Check {\n" + fields.String() + "}\n"
		resolver, err := source.NewMap(map[string][]byte{"id.proto": []byte(src)})
		if err != nil {
			rt.Fatalf("source.NewMap: %v", err)
		}
		res, err := compile.Compile([]string{"id.proto"}, compile.Options{
			Resolver: resolver,
		})
		if err != nil || len(res.Diagnostics()) != 0 {
			rt.Fatalf("generated identifiers failed Edition 2026 compile: err=%v diags=%v\n%s", err, res.Diagnostics(), src)
		}
	})
}

func TestNextFieldTagAndNextTagBandSkipReservedBand(t *testing.T) {
	t.Parallel()

	tagCases := []struct {
		cur  int32
		step int32
		want int32
	}{
		{0, 1, 1},
		{10, 5, 15},
		{10, 0, 11},
		{10, -3, 11},
		{18998, 1, 18999},
		{18999, 1, 20000},
		{18997, 5, 20000},
		{19000, 1, 20000},
		{19998, 1, 20000},
		{19999, 1, 20000},
		{20000, 1, 20001},
	}
	for _, tc := range tagCases {
		if got := protogen.NextFieldTag(tc.cur, tc.step); got != tc.want {
			t.Fatalf("NextFieldTag(%d, %d) = %d, want %d", tc.cur, tc.step, got, tc.want)
		}
	}

	bandCases := []struct {
		floor int32
		width int32
		want  int32
	}{
		{500, 10, 500},
		{18989, 10, 18989},
		{18990, 10, 20000},
		{18995, 10, 20000},
		{18999, -5, 18999},
		{19000, -5, 20000},
		{19999, 0, 20000},
		{19999, 10, 20000},
		{20000, 10, 20000},
		{20500, 10, 20500},
	}
	for _, tc := range bandCases {
		if got := protogen.NextTagBand(tc.floor, tc.width); got != tc.want {
			t.Fatalf("NextTagBand(%d, %d) = %d, want %d", tc.floor, tc.width, got, tc.want)
		}
	}
}

func TestLargeMessagesAndDiamondPublicImportDAGCompileCleanly(t *testing.T) {
	t.Chdir(t.TempDir())

	type fatalTB interface {
		Helper()
		Fatalf(string, ...any)
	}

	t.Run("large_messages_exceeding_word_pools_and_monotonic_tag_bands", func(t *testing.T) {
		largeCfg := protogen.DefaultASTConfig()
		largeCfg.MinMessages = 10
		largeCfg.MaxMessages = 10
		largeCfg.MinFieldsPerMessage = 22
		largeCfg.MaxFieldsPerMessage = 24
		largeCfg.MaxOneofs = 2
		largeCfg.MaxMaps = 2
		largeCfg.MaxGroups = 2
		largeCfg.MaxEnums = 2
		largeCfg.MaxNestedEnums = 0
		largeCfg.MaxNestedMessages = 0
		largeCfg.MaxDepth = 0
		largeCfg.MaxServices = 1
		largeCfg.MaxMethodsPerService = 9
		largeCfg.AllowExtensions = true
		largeCfg.AllowReserved = true
		largeCfg.AllowOptions = true
		gen := protogen.FileASTGen(largeCfg)

		checkLargeFile := func(tb fatalTB, gf *protogen.GeneratedFile) {
			tb.Helper()
			if len(gf.Messages) != 10 {
				tb.Fatalf("message count = %d, want 10", len(gf.Messages))
			}
			for _, m := range gf.Messages {
				if len(m.Fields) < 22 || len(m.Fields) > 24 {
					tb.Fatalf("message %s field count = %d, want 22..24", m.Name, len(m.Fields))
				}
			}
			resolver, err := source.NewMap(map[string][]byte{gf.Path: []byte(gf.Source)})
			if err != nil {
				tb.Fatalf("source.NewMap: %v", err)
			}
			res, err := compile.Compile([]string{gf.Path}, compile.Options{
				Resolver: resolver,
			})
			if err != nil || len(res.Diagnostics()) != 0 {
				tb.Fatalf("large FileASTGen (%s) failed compile.Compile: err=%v diags=%v\n%s",
					gf.Syntax, err, res.Diagnostics(), gf.Source)
			}
		}

		// Deterministic seed check plus full rapid property sweep.
		checkLargeFile(t, gen.Example(1))
		rapid.Check(t, func(rt *rapid.T) {
			checkLargeFile(rt, gen.Draw(rt, "large_file"))
		})

		// Exercise shrinking all 28 fields of a single Edition 2026 message onto
		// identical base stems ("alpha") so multi-letter bijective ordinals
		// ("aa", "ab") and >= 3 stem collisions compile cleanly.
		shrinkCfg := protogen.ASTConfig{
			Path:                "shrunk_large.proto",
			Syntax:              protogen.Edition2026,
			MinMessages:         1,
			MaxMessages:         1,
			MinFieldsPerMessage: 28,
			MaxFieldsPerMessage: 28,
		}
		shrinkGen := protogen.FileASTGen(shrinkCfg)

		var shrunkLarge *protogen.GeneratedFile
		capTB := &shrinkCaptureTB{name: "TestLargeFileShrink"}
		rapid.Check(capTB, func(rt *rapid.T) {
			shrunkLarge = shrinkGen.Draw(rt, "shrunk_large")
			rt.Fatalf("shrink to minimal multi-ordinal stems")
		})
		if !capTB.Failed() || shrunkLarge == nil {
			t.Fatalf("expected deliberate shrink failure")
		}
		if shrunkLarge.Messages[0].Fields[0].Name != "field_alpha" {
			t.Fatalf("first shrunk field = %q, want field_alpha", shrunkLarge.Messages[0].Fields[0].Name)
		}
		if shrunkLarge.Messages[0].Fields[26].Name != "field_alpha_aa" {
			t.Fatalf("27th shrunk field = %q, want field_alpha_aa", shrunkLarge.Messages[0].Fields[26].Name)
		}
		resolver, err := source.NewMap(map[string][]byte{shrunkLarge.Path: []byte(shrunkLarge.Source)})
		if err != nil {
			t.Fatalf("source.NewMap: %v", err)
		}
		res, err := compile.Compile([]string{shrunkLarge.Path}, compile.Options{
			Resolver: resolver,
		})
		if err != nil || len(res.Diagnostics()) != 0 {
			t.Fatalf("shrunk large Edition 2026 file failed compile.Compile: err=%v diags=%v\n%s",
				err, res.Diagnostics(), shrunkLarge.Source)
		}

		// Exercise shrinking 28 message names onto identical "Alpha" stems so
		// TitleCase disambiguation ("MsgAlpha", "MsgAlphaB".."MsgAlphaZ",
		// "MsgAlphaAa", "MsgAlphaAb") compiles cleanly under Edition 2026.
		titleShrinkGen := protogen.FileASTGen(protogen.ASTConfig{
			Path:        "shrunk_titles.proto",
			Syntax:      protogen.Edition2026,
			MinMessages: 28,
			MaxMessages: 28,
		})
		var shrunkTitles *protogen.GeneratedFile
		titleCapTB := &shrinkCaptureTB{name: "TestLargeTitleShrink"}
		rapid.Check(titleCapTB, func(rt *rapid.T) {
			shrunkTitles = titleShrinkGen.Draw(rt, "shrunk_titles")
			rt.Fatalf("shrink to minimal multi-ordinal title stems")
		})
		if !titleCapTB.Failed() || shrunkTitles == nil {
			t.Fatalf("expected deliberate title shrink failure")
		}
		if shrunkTitles.Messages[0].Name != "MsgAlpha" || shrunkTitles.Messages[26].Name != "MsgAlphaAa" {
			t.Fatalf("shrunk title names = (%q, %q), want (MsgAlpha, MsgAlphaAa)",
				shrunkTitles.Messages[0].Name, shrunkTitles.Messages[26].Name)
		}
		titleResMap, err := source.NewMap(map[string][]byte{shrunkTitles.Path: []byte(shrunkTitles.Source)})
		if err != nil {
			t.Fatalf("source.NewMap: %v", err)
		}
		titleRes, err := compile.Compile([]string{shrunkTitles.Path}, compile.Options{Resolver: titleResMap})
		if err != nil || len(titleRes.Diagnostics()) != 0 {
			t.Fatalf("shrunk 28-message Edition 2026 file failed compile.Compile: err=%v diags=%v",
				err, titleRes.Diagnostics())
		}
	})

	t.Run("twelve_file_diamond_public_import_dag", func(t *testing.T) {
		dagCfg := protogen.DefaultDAGConfig()
		dagCfg.MinFiles = 12
		dagCfg.MaxFiles = 12
		dagCfg.MaxImportsPerFile = 4
		dagCfg.AST = protogen.ASTConfig{
			MinMessages:         1,
			MaxMessages:         1,
			MinFieldsPerMessage: 1,
			MaxFieldsPerMessage: 2,
			MaxEnums:            2,
			AllowReserved:       true,
		}
		dagGen := protogen.SchemaDAGGen(dagCfg)

		checkDAG := func(tb fatalTB, dag *protogen.GeneratedDAG, wantFiles int) {
			tb.Helper()
			if len(dag.Files) != wantFiles {
				tb.Fatalf("file count = %d, want %d", len(dag.Files), wantFiles)
			}
			resolver, err := source.NewMap(dag.SourceMap())
			if err != nil {
				tb.Fatalf("source.NewMap: %v", err)
			}
			res, err := compile.Compile(dag.EntryPaths, compile.Options{
				Resolver:       resolver,
				IncludeImports: true,
			})
			if err != nil || len(res.Diagnostics()) != 0 {
				var dump strings.Builder
				for _, f := range dag.Files {
					dump.WriteString("=== " + f.Path + " ===\n" + f.Source)
				}
				tb.Fatalf("%d-file SchemaDAGGen failed compile.Compile: err=%v diags=%v\n%s",
					wantFiles, err, res.Diagnostics(), dump.String())
			}
		}

		hasTransitivePublicRef := func(dag *protogen.GeneratedDAG) bool {
			for _, f := range dag.Files {
				directPkgs := make(map[string]bool, len(f.Imports))
				for _, imp := range f.Imports {
					if dep := dag.ByPath[imp.Path]; dep != nil {
						directPkgs["."+dep.Package+"."] = true
					}
				}
				for _, fld := range f.Messages[0].Fields {
					if !strings.HasPrefix(fld.Name, "xref_") {
						continue
					}
					isDirect := false
					for pfx := range directPkgs {
						if strings.HasPrefix(fld.TypeName, pfx) {
							isDirect = true
							break
						}
					}
					if !isDirect {
						return true
					}
				}
			}
			return false
		}

		// Deterministic witness verification for transitive `import public` forwarding.
		foundTransitiveWitness := false
		for seed := 1; seed <= 32; seed++ {
			dag := dagGen.Example(seed)
			checkDAG(t, dag, 12)
			if hasTransitivePublicRef(dag) {
				foundTransitiveWitness = true
				break
			}
		}
		if !foundTransitiveWitness {
			t.Fatalf("deterministic 12-file SchemaDAGGen seeds 1..32 did not produce transitive import public type forwarding")
		}

		// Universal compilation property over arbitrary 12-file DAG draws.
		rapid.Check(t, func(rt *rapid.T) {
			dag := dagGen.Draw(rt, "diamond_dag")
			checkDAG(rt, dag, 12)
		})

		// Dense 16-file Edition 2026 diamond DAG exercising >= 19 cross-file
		// references (exceeding the 18-word identWords pool) and transitive
		// `import public` diamond fan-in.
		denseCfg := dagCfg
		denseCfg.Syntax = protogen.Edition2026
		denseCfg.MinFiles = 16
		denseCfg.MaxFiles = 16
		denseCfg.MaxImportsPerFile = 14
		denseGen := protogen.SchemaDAGGen(denseCfg)

		hasOverPoolXrefs := func(dag *protogen.GeneratedDAG) bool {
			for _, f := range dag.Files {
				xrefs := 0
				for _, fld := range f.Messages[0].Fields {
					if strings.HasPrefix(fld.Name, "xref_") {
						xrefs++
					}
				}
				if xrefs >= 19 {
					return true
				}
			}
			return false
		}

		// Deterministic witness verification for >= 19 cross-file references.
		foundDenseWitness := false
		for seed := 1; seed <= 32; seed++ {
			dag := denseGen.Example(seed)
			checkDAG(t, dag, 16)
			if hasOverPoolXrefs(dag) {
				foundDenseWitness = true
				break
			}
		}
		if !foundDenseWitness {
			t.Fatalf("deterministic dense 16-file Edition 2026 DAG seeds 1..32 did not produce >= 19 cross-file reference fields")
		}

		// Universal compilation property over arbitrary 16-file dense DAG draws.
		rapid.Check(t, func(rt *rapid.T) {
			dag := denseGen.Draw(rt, "dense_dag")
			checkDAG(rt, dag, 16)
		})
	})
}

func TestFileASTGenParsesFormatsAndCompilesAcrossAllEditions(t *testing.T) {
	t.Parallel()

	type fatalTB interface {
		Helper()
		Fatalf(string, ...any)
	}

	cfg := protogen.DefaultASTConfig()
	cfg.IncludeComments = true
	cfg.AllowEmptyPackage = true
	gen := protogen.FileASTGen(cfg)

	checkFileParsesFormatsAndCompiles := func(tb fatalTB, gf *protogen.GeneratedFile) {
		tb.Helper()
		raw := []byte(gf.Source)
		tr := syntax.Parse(raw, syntax.Options{File: gf.Path})
		if tr.HasErrors() {
			tb.Fatalf("FileASTGen produced syntax errors: %v\n%s", tr.Diagnostics(), gf.Source)
		}

		formatted, err := format.FormatWithOptions(raw, format.Options{File: gf.Path})
		if err != nil {
			tb.Fatalf("Format failed on FileASTGen output: %v\n%s", err, gf.Source)
		}

		resolver, err := source.NewMap(map[string][]byte{gf.Path: formatted})
		if err != nil {
			tb.Fatalf("source.NewMap: %v", err)
		}
		res, err := compile.Compile([]string{gf.Path}, compile.Options{
			Resolver:          resolver,
			IncludeSourceInfo: true,
		})
		if err != nil {
			tb.Fatalf("compile.Compile failed on FileASTGen output (%s): %v\n%s", gf.Syntax, err, formatted)
		}
		for _, d := range res.Diagnostics() {
			tb.Fatalf("unexpected diagnostic compiling FileASTGen output: %v\n%s", d, formatted)
		}
	}

	// Deterministic witness verification across all 9 enum/message reserved,
	// alias, and extension AST regimes using fixed deterministic seeds.
	var (
		detEnumPosRes  bool
		detEnumNegRes  bool
		detEnumResName bool
		detEnumAlias   bool
		detMsgBoundRes bool
		detMsgToMaxRes bool
		detMsgResName  bool
		detMsgExtOnly  bool
		detMsgNestExt  bool
	)
	for seed := 1; seed <= 64; seed++ {
		gf := gen.Example(seed)
		beforeMask := [9]bool{
			detEnumPosRes, detEnumNegRes, detEnumResName, detEnumAlias,
			detMsgBoundRes, detMsgToMaxRes, detMsgResName, detMsgExtOnly, detMsgNestExt,
		}
		for _, en := range gf.Enums {
			if en.AllowAlias {
				detEnumAlias = true
			}
			if len(en.ReservedNames) > 0 {
				detEnumResName = true
			}
			for _, rr := range en.ReservedRanges {
				if rr.Start < 0 {
					detEnumNegRes = true
				} else {
					detEnumPosRes = true
				}
			}
		}
		for _, m := range gf.Messages {
			if len(m.ReservedNames) > 0 {
				detMsgResName = true
			}
			for _, rr := range m.ReservedRanges {
				if rr.ToMax {
					detMsgToMaxRes = true
				} else {
					detMsgBoundRes = true
				}
			}
			if len(m.ExtensionRanges) > 0 {
				if len(m.NestedExtends) > 0 {
					detMsgNestExt = true
				} else {
					detMsgExtOnly = true
				}
			}
		}
		afterMask := [9]bool{
			detEnumPosRes, detEnumNegRes, detEnumResName, detEnumAlias,
			detMsgBoundRes, detMsgToMaxRes, detMsgResName, detMsgExtOnly, detMsgNestExt,
		}
		if afterMask != beforeMask {
			checkFileParsesFormatsAndCompiles(t, gf)
		}
		if detEnumPosRes && detEnumNegRes && detEnumResName && detEnumAlias &&
			detMsgBoundRes && detMsgToMaxRes && detMsgResName && detMsgExtOnly && detMsgNestExt {
			break
		}
	}
	if !detEnumPosRes || !detEnumNegRes || !detEnumResName || !detEnumAlias ||
		!detMsgBoundRes || !detMsgToMaxRes || !detMsgResName || !detMsgExtOnly || !detMsgNestExt {
		t.Fatalf("deterministic AST feature witnesses incomplete: enum(pos=%v neg=%v name=%v alias=%v) msg(bound=%v max=%v name=%v ext=%v nestExt=%v)",
			detEnumPosRes, detEnumNegRes, detEnumResName, detEnumAlias,
			detMsgBoundRes, detMsgToMaxRes, detMsgResName, detMsgExtOnly, detMsgNestExt)
	}

	rapid.Check(t, func(rt *rapid.T) {
		gf := gen.Draw(rt, "file")
		checkFileParsesFormatsAndCompiles(rt, gf)
	})

	disabledCfg := protogen.DefaultASTConfig()
	disabledCfg.AllowReserved = false
	disabledCfg.AllowExtensions = false
	disabledCfg.AllowOptions = false
	disabledGen := protogen.FileASTGen(disabledCfg)
	rapid.Check(t, func(rt *rapid.T) {
		gf := disabledGen.Draw(rt, "disabled_file")
		if len(gf.Extends) != 0 {
			rt.Fatalf("AllowExtensions=false emitted top-level extends: %+v", gf.Extends)
		}
		for _, en := range gf.Enums {
			if en.AllowAlias || len(en.ReservedRanges) != 0 || len(en.ReservedNames) != 0 {
				rt.Fatalf("disabled flags violated on enum: %+v", en)
			}
		}
		for _, m := range gf.Messages {
			if len(m.ReservedRanges) != 0 || len(m.ReservedNames) != 0 ||
				len(m.ExtensionRanges) != 0 || len(m.NestedExtends) != 0 {
				rt.Fatalf("disabled flags violated on message: %+v", m)
			}
		}
	})

	// Also verify Tier 1 standalone-imports + uninterpreted aggregate custom options mode.
	tier1Cfg := protogen.DefaultASTConfig()
	tier1Cfg.AllowStandaloneImports = true
	tier1Cfg.MaxImports = 3
	tier1Cfg.AllowUninterpretedOptions = true
	tier1Cfg.IncludeComments = true
	tier1Gen := protogen.FileASTGen(tier1Cfg)

	rapid.Check(t, func(rt *rapid.T) {
		gf := tier1Gen.Draw(rt, "tier1_file")
		tr := syntax.Parse([]byte(gf.Source), syntax.Options{File: gf.Path})
		if tr.HasErrors() {
			rt.Fatalf("tier1 FileASTGen produced syntax errors: %v\n%s", tr.Diagnostics(), gf.Source)
		}
		if _, err := format.Format([]byte(gf.Source)); err != nil {
			rt.Fatalf("tier1 FileASTGen failed Format: %v\n%s", err, gf.Source)
		}
	})
}

func TestSchemaDAGGenCompilesMultiFileClosuresAcrossEditions(t *testing.T) {
	t.Parallel()

	cfg := protogen.DefaultDAGConfig()
	cfg.MinFiles = 1
	cfg.MaxFiles = 4
	cfg.AllowOptionImports = true
	cfg.IncludeComments = true
	gen := protogen.SchemaDAGGen(cfg)

	rapid.Check(t, func(rt *rapid.T) {
		dag := gen.Draw(rt, "dag")
		if len(dag.Files) == 0 || len(dag.EntryPaths) != len(dag.Files) {
			rt.Fatalf("invalid GeneratedDAG lengths: files=%d entries=%d", len(dag.Files), len(dag.EntryPaths))
		}
		resolver, err := source.NewMap(dag.SourceMap())
		if err != nil {
			rt.Fatalf("source.NewMap: %v", err)
		}
		res, err := compile.Compile(dag.EntryPaths, compile.Options{
			Resolver:          resolver,
			IncludeImports:    true,
			IncludeSourceInfo: true,
		})
		if err != nil {
			var dump string
			for _, f := range dag.Files {
				dump += "=== " + f.Path + " ===\n" + f.Source
			}
			rt.Fatalf("SchemaDAGGen failed compile.Compile: %v\n%s", err, dump)
		}
		if len(res.Set().Files()) != len(dag.Files) {
			rt.Fatalf("compiled file count = %d, want %d", len(res.Set().Files()), len(dag.Files))
		}
	})
}

func TestSpliceDraftFaultsInjectsRecoverableSyntaxErrors(t *testing.T) {
	t.Parallel()

	gen := protogen.SpliceDraftFaults(protogen.DefaultDraftConfig())
	rapid.Check(t, func(rt *rapid.T) {
		df := gen.Draw(rt, "draft")
		if len(df.Faults) == 0 {
			rt.Fatalf("expected >= 1 injected fault")
		}
		cleanTree := syntax.Parse([]byte(df.CleanSource), syntax.Options{File: "clean.proto"})
		if cleanTree.HasErrors() {
			rt.Fatalf("CleanSource has syntax errors: %v\n%s", cleanTree.Diagnostics(), df.CleanSource)
		}
		brokenTree := syntax.Parse([]byte(df.BrokenSource), syntax.Options{File: "broken.proto"})
		if !brokenTree.HasProtoErrors() {
			rt.Fatalf("BrokenSource produced zero syntax errors:\n%s", df.BrokenSource)
		}
		for _, flt := range df.Faults {
			end := flt.ByteOffset + len(flt.Snippet)
			if flt.ByteOffset < 0 || end > len(df.BrokenSource) || df.BrokenSource[flt.ByteOffset:end] != flt.Snippet {
				rt.Fatalf("fault offset %d..%d does not match snippet %q in BrokenSource", flt.ByteOffset, end, flt.Snippet)
			}
		}
	})
}

func TestASTAndDAGGeneratorsShrinkToMinimalCounterexamples(t *testing.T) {
	t.Chdir(t.TempDir())

	t.Run("FileASTGen_shrinks_to_minimal_single_message_proto3", func(t *testing.T) {
		cfg := protogen.DefaultASTConfig()
		cfg.MinMessages = 1
		cfg.MaxMessages = 3
		gen := protogen.FileASTGen(cfg)

		var shrunk *protogen.GeneratedFile
		capTB := &shrinkCaptureTB{name: "TestFileASTShrink"}
		rapid.Check(capTB, func(rt *rapid.T) {
			gf := gen.Draw(rt, "file")
			if len(gf.Messages) >= 2 {
				shrunk = gf
				rt.Fatalf("trigger shrink on >= 2 messages")
			}
		})
		if !capTB.Failed() || shrunk == nil {
			t.Fatalf("expected deliberate failure to be found")
		}
		if len(shrunk.Messages) != 2 {
			t.Fatalf("shrunk message count = %d, want minimal 2", len(shrunk.Messages))
		}
		if shrunk.Syntax != protogen.Proto3 {
			t.Fatalf("shrunk syntax = %s, want minimal proto3", shrunk.Syntax)
		}
		if shrunk.Package != "alpha" {
			t.Fatalf("shrunk default package = %q, want minimal alpha", shrunk.Package)
		}
		if len(shrunk.Enums) != 0 || len(shrunk.Services) != 0 || len(shrunk.Extends) != 0 {
			t.Fatalf("shrunk file retained extraneous decls: enums=%d svcs=%d extends=%d",
				len(shrunk.Enums), len(shrunk.Services), len(shrunk.Extends))
		}
		for i, m := range shrunk.Messages {
			if len(m.Fields) != 1 || len(m.Oneofs) != 0 || len(m.Maps) != 0 || len(m.NestedMessages) != 0 || len(m.NestedEnums) != 0 {
				t.Fatalf("shrunk message %d not minimal: %+v", i, m)
			}
		}
	})

	t.Run("AllowEmptyPackage_shrinks_monotonically_to_empty_package", func(t *testing.T) {
		cfg := protogen.DefaultASTConfig()
		cfg.AllowEmptyPackage = true
		gen := protogen.FileASTGen(cfg)

		var shrunk *protogen.GeneratedFile
		startedFromNonEmpty := false
		capTB := &shrinkCaptureTB{name: "TestEmptyPkgShrink"}
		rapid.Check(capTB, func(rt *rapid.T) {
			gf := gen.Draw(rt, "file")
			if !startedFromNonEmpty && gf.Package == "" {
				return
			}
			startedFromNonEmpty = true
			shrunk = gf
			rt.Fatalf("shrink non-empty package down to empty")
		})
		if !capTB.Failed() || shrunk == nil {
			t.Fatalf("expected deliberate shrink failure")
		}
		if shrunk.Package != "" {
			t.Fatalf("shrunk Package = %q, want empty string", shrunk.Package)
		}
	})

	t.Run("Edition2026_extendable_message_shrinks_top_extends_to_empty_and_single_field", func(t *testing.T) {
		cfg := protogen.DefaultASTConfig()
		cfg.Syntax = protogen.Edition2026
		cfg.AllowExtensions = true
		gen := protogen.FileASTGen(cfg)

		var shrunkNoTopExt *protogen.GeneratedFile
		capNoExt := &shrinkCaptureTB{name: "TestEdition2026NoTopExtShrink"}
		rapid.Check(capNoExt, func(rt *rapid.T) {
			gf := gen.Draw(rt, "file")
			if len(gf.Messages) > 0 && len(gf.Messages[0].ExtensionRanges) > 0 {
				shrunkNoTopExt = gf
				rt.Fatalf("trigger shrink on extendable Edition 2026 message")
			}
		})
		if !capNoExt.Failed() || shrunkNoTopExt == nil {
			t.Fatalf("expected extendable Edition 2026 message failure")
		}
		if len(shrunkNoTopExt.Extends) != 0 {
			t.Fatalf("shrunk extendable file retained %d top-level extends, want 0", len(shrunkNoTopExt.Extends))
		}

		var shrunkOneTopExt *protogen.GeneratedFile
		capOneExt := &shrinkCaptureTB{name: "TestEdition2026OneTopExtShrink"}
		rapid.Check(capOneExt, func(rt *rapid.T) {
			gf := gen.Draw(rt, "file")
			if len(gf.Extends) > 0 {
				shrunkOneTopExt = gf
				rt.Fatalf("trigger shrink on top-level extend")
			}
		})
		if !capOneExt.Failed() || shrunkOneTopExt == nil {
			t.Fatalf("expected top-level extend failure")
		}
		if len(shrunkOneTopExt.Extends) != 1 || len(shrunkOneTopExt.Extends[0].Fields) != 1 {
			t.Fatalf("shrunk top-level extend = %+v, want 1 extend with 1 field", shrunkOneTopExt.Extends)
		}
	})

	t.Run("SchemaDAGGen_shrinks_to_two_files_one_import", func(t *testing.T) {
		cfg := protogen.DefaultDAGConfig()
		cfg.MinFiles = 1
		cfg.MaxFiles = 5
		gen := protogen.SchemaDAGGen(cfg)

		var shrunk *protogen.GeneratedDAG
		capTB := &shrinkCaptureTB{name: "TestDAGShrink"}
		rapid.Check(capTB, func(rt *rapid.T) {
			dag := gen.Draw(rt, "dag")
			for _, f := range dag.Files {
				if len(f.Imports) > 0 {
					shrunk = dag
					rt.Fatalf("trigger shrink on cross-file import")
				}
			}
		})
		if !capTB.Failed() || shrunk == nil {
			t.Fatalf("expected deliberate cross-file import failure")
		}
		if len(shrunk.Files) != 2 || len(shrunk.Files[1].Imports) != 1 {
			t.Fatalf("shrunk DAG files=%d imports=%v, want 2 files with 1 import",
				len(shrunk.Files), shrunk.Files)
		}
	})

	t.Run("EditionGen_shrinks_to_EDITION_PROTO2", func(t *testing.T) {
		edGen := protogen.EditionGen()
		var shrunk descriptorpb.Edition
		startedFromNonProto2 := false
		capTB := &shrinkCaptureTB{name: "TestEditionGenShrink"}
		rapid.Check(capTB, func(rt *rapid.T) {
			ed := edGen.Draw(rt, "edition")
			if !startedFromNonProto2 && ed == descriptorpb.Edition_EDITION_PROTO2 {
				return
			}
			startedFromNonProto2 = true
			shrunk = ed
			rt.Fatalf("shrink edition to minimum")
		})
		if !capTB.Failed() {
			t.Fatalf("expected deliberate EditionGen failure")
		}
		if shrunk != descriptorpb.Edition_EDITION_PROTO2 {
			t.Fatalf("shrunk edition = %v, want EDITION_PROTO2", shrunk)
		}
	})

	t.Run("enum_alias_and_negative_reserved_range_shrink_to_minimal_enum", func(t *testing.T) {
		cfg := protogen.DefaultASTConfig()
		cfg.MaxEnums = 2
		gen := protogen.FileASTGen(cfg)

		var shrunk *protogen.GeneratedFile
		startedRich := false
		capTB := &shrinkCaptureTB{name: "TestEnumModeShrink"}
		rapid.Check(capTB, func(rt *rapid.T) {
			gf := gen.Draw(rt, "file")
			if !startedRich {
				rich := false
				for _, en := range gf.Enums {
					if en.AllowAlias && len(en.ReservedRanges) > 0 && en.ReservedRanges[0].Start < 0 {
						rich = true
						break
					}
				}
				if !rich {
					return
				}
				startedRich = true
			}
			if len(gf.Enums) > 0 {
				shrunk = gf
				rt.Fatalf("shrink enum to minimal form")
			}
		})
		if !capTB.Failed() || shrunk == nil {
			t.Fatalf("expected rich enum counterexample to be found")
		}
		if len(shrunk.Enums) != 1 {
			t.Fatalf("shrunk enum count = %d, want 1", len(shrunk.Enums))
		}
		en := shrunk.Enums[0]
		if en.AllowAlias || len(en.Values) != 1 || len(en.ReservedRanges) != 0 || len(en.ReservedNames) != 0 {
			t.Fatalf("shrunk enum retained non-minimal features: %+v", en)
		}
	})

	t.Run("message_reserved_to_max_and_nested_extend_shrink_to_minimal_message", func(t *testing.T) {
		cfg := protogen.DefaultASTConfig()
		cfg.Syntax = protogen.Edition2024
		cfg.MinMessages = 1
		cfg.MaxMessages = 2
		gen := protogen.FileASTGen(cfg)

		var shrunkFromToMax *protogen.GeneratedFile
		startedToMax := false
		capToMax := &shrinkCaptureTB{name: "TestMsgToMaxShrink"}
		rapid.Check(capToMax, func(rt *rapid.T) {
			gf := gen.Draw(rt, "file")
			if !startedToMax {
				hasToMax := false
				for _, m := range gf.Messages {
					for _, rr := range m.ReservedRanges {
						if rr.ToMax {
							hasToMax = true
						}
					}
				}
				if !hasToMax {
					return
				}
				startedToMax = true
			}
			shrunkFromToMax = gf
			rt.Fatalf("shrink message from reserved to max")
		})
		if !capToMax.Failed() || shrunkFromToMax == nil {
			t.Fatalf("expected reserved-to-max counterexample to be found")
		}
		m0 := shrunkFromToMax.Messages[0]
		if len(shrunkFromToMax.Messages) != 1 || len(m0.ReservedRanges) != 0 || len(m0.ReservedNames) != 0 ||
			len(m0.ExtensionRanges) != 0 || len(m0.NestedExtends) != 0 {
			t.Fatalf("shrunk message from to-max not minimal: %+v", m0)
		}

		var shrunkFromNestedExt *protogen.GeneratedFile
		startedNestedExt := false
		capNestedExt := &shrinkCaptureTB{name: "TestMsgNestedExtShrink"}
		rapid.Check(capNestedExt, func(rt *rapid.T) {
			gf := gen.Draw(rt, "file")
			if !startedNestedExt {
				if len(gf.Messages[0].NestedExtends) == 0 {
					return
				}
				startedNestedExt = true
			}
			shrunkFromNestedExt = gf
			rt.Fatalf("shrink message from nested extend")
		})
		if !capNestedExt.Failed() || shrunkFromNestedExt == nil {
			t.Fatalf("expected nested-extend counterexample to be found")
		}
		m1 := shrunkFromNestedExt.Messages[0]
		if len(shrunkFromNestedExt.Messages) != 1 || len(m1.ReservedRanges) != 0 || len(m1.ReservedNames) != 0 ||
			len(m1.ExtensionRanges) != 0 || len(m1.NestedExtends) != 0 {
			t.Fatalf("shrunk message from nested extend not minimal: %+v", m1)
		}
	})

	t.Run("SpliceDraftFaults_shrinks_multiple_faults_to_single_minimal_fault", func(t *testing.T) {
		cfg := protogen.DefaultDraftConfig()
		cfg.MinFaults = 1
		cfg.MaxFaults = 4
		gen := protogen.SpliceDraftFaults(cfg)

		var shrunk *protogen.DraftFile
		startedMulti := false
		capTB := &shrinkCaptureTB{name: "TestSpliceDraftFaultsShrink"}
		rapid.Check(capTB, func(rt *rapid.T) {
			df := gen.Draw(rt, "draft")
			if !startedMulti && len(df.Faults) < 2 {
				return
			}
			startedMulti = true
			shrunk = df
			rt.Fatalf("shrink multi-fault draft down to 1 minimal injected fault")
		})
		if !capTB.Failed() || shrunk == nil {
			t.Fatalf("expected multi-fault SpliceDraftFaults counterexample to be found")
		}
		if len(shrunk.Faults) != 1 {
			t.Fatalf("shrunk Faults count = %d, want minimal 1", len(shrunk.Faults))
		}
		if shrunk.Clean.Syntax != protogen.Proto3 || len(shrunk.Clean.Messages) != 1 ||
			len(shrunk.Clean.Enums) != 0 || len(shrunk.Clean.Services) != 0 {
			t.Fatalf("shrunk clean file underlying DraftFile not minimal: %+v", shrunk.Clean)
		}
	})
}
