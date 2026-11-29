package workspace

import (
	"bytes"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/source"
	"pgregory.net/rapid"
)

func TestLocateDefinitionAndReferencesAcrossWorkspaceOptionsAggregatesAndWKTs(t *testing.T) {
	t.Parallel()

	commonSrc := []byte(`edition = "2024";
package acme.common;

import "google/protobuf/descriptor.proto";

export enum Tier {
  TIER_ZERO = 0;
  TIER_PRO = 1;
}

export message AccountID {
  string value = 1;
}

export message EndpointOpt {
  Tier min_tier = 1;
}

extend google.protobuf.MethodOptions {
  EndpointOpt endpoint = 50010;
}
`)

	apiSrc := []byte(`edition = "2024";
package acme.api;

import "acme/common.proto";
import "google/protobuf/any.proto";
import "google/protobuf/timestamp.proto";

export message GetUserRequest {
  acme.common.AccountID account_id = 1;
  google.protobuf.Timestamp since = 2;
}

export message GetUserResponse {
  acme.common.AccountID id = 1;
  google.protobuf.Any detail = 2;
}

service UserService {
  rpc GetUser(GetUserRequest) returns (GetUserResponse) {
    option (acme.common.endpoint) = {
      min_tier: TIER_PRO
    };
  }
}
`)

	opts := DefaultOptions()
	opts.Resolver = source.MustNewMap(map[string][]byte{
		"acme/common.proto": commonSrc,
		"acme/api.proto":    apiSrc,
	})
	opts.Files = []string{"acme/common.proto", "acme/api.proto"}
	ws, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()

	// 1. Go-to-Definition on `import "google/protobuf/timestamp.proto"` -> jumps into WKT!
	impOffset := bytes.Index(apiSrc, []byte("google/protobuf/timestamp.proto")) + 5
	impDefs, err := snap.Definition("acme/api.proto", impOffset)
	if err != nil || len(impDefs) != 1 || impDefs[0].File != "google/protobuf/timestamp.proto" {
		t.Fatalf("Definition on WKT import = %v (err=%v)", impDefs, err)
	}

	// 2. Go-to-Definition on `google.protobuf.Timestamp` field type -> jumps to Timestamp message in WKT!
	tsOffset := bytes.Index(apiSrc, []byte("Timestamp")) + 2
	tsDefs, err := snap.Definition("acme/api.proto", tsOffset)
	if err != nil || len(tsDefs) != 1 || tsDefs[0].File != "google/protobuf/timestamp.proto" {
		t.Fatalf("Definition on google.protobuf.Timestamp = %v (err=%v)", tsDefs, err)
	}
	wktSrc, _ := snap.ReadFile("google/protobuf/timestamp.proto")
	if got := string(wktSrc[tsDefs[0].NameSpan.Start:tsDefs[0].NameSpan.End]); got != "Timestamp" {
		t.Fatalf("WKT Timestamp NameSpan text = %q, want Timestamp", got)
	}

	// 3. Find-References on `AccountID` declaration -> finds declaration + both field references in api.proto!
	accDeclOffset := bytes.Index(commonSrc, []byte("AccountID")) + 2
	refsWithDecl, err := snap.References("acme/common.proto", accDeclOffset, true)
	if err != nil || len(refsWithDecl) != 3 {
		t.Fatalf("References(AccountID, includeDecl=true) = %v (len=%d, err=%v), want 3", refsWithDecl, len(refsWithDecl), err)
	}
	refsNoDecl, err := snap.References("acme/common.proto", accDeclOffset, false)
	if err != nil || len(refsNoDecl) != 2 {
		t.Fatalf("References(AccountID, includeDecl=false) = %v (len=%d, err=%v), want 2", refsNoDecl, len(refsNoDecl), err)
	}

	// 4. Locate & Definition inside `{ min_tier: TIER_PRO }` aggregate option!
	tierProOffset := bytes.Index(apiSrc, []byte("TIER_PRO")) + 3
	tierLoc, err := snap.Locate("acme/api.proto", tierProOffset)
	if err != nil || tierLoc.Symbol == nil || tierLoc.Symbol.Kind != compile.SymbolEnumValue || tierLoc.Symbol.FullName != "acme.common.TIER_PRO" {
		t.Fatalf("Locate(TIER_PRO in aggregate) = %+v (sym=%+v, err=%v)", tierLoc, tierLoc.Symbol, err)
	}
	// Clicking package prefix `acme` inside `acme.common.AccountID` resolves to defining package `acme.common`!
	pkgPrefixOffset := bytes.Index(apiSrc, []byte("acme.common.AccountID")) + 1
	pkgLoc, err := snap.Locate("acme/api.proto", pkgPrefixOffset)
	if err != nil || pkgLoc.Kind != TargetPackage || pkgLoc.PackageName != "acme.common" {
		t.Fatalf("Locate(package prefix) = %+v, err=%v", pkgLoc, err)
	}
	pkgDefs, err := snap.Definition("acme/api.proto", pkgPrefixOffset)
	if err != nil || len(pkgDefs) != 1 || pkgDefs[0].File != "acme/common.proto" {
		t.Fatalf("Definition(package prefix) = %v, err=%v", pkgDefs, err)
	}

	// 5. After shifting `acme/common.proto` downward with leading comments (FileSummary unchanged!),
	// Definition from `acme/api.proto` MUST return `AccountID`'s UPDATED byte span in `acme/common.proto`!
	shiftedCommon := append([]byte("// extra line 1\n// extra line 2\n\n"), commonSrc...)
	snapShifted, err := snap.Update("acme/common.proto", shiftedCommon)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	accRefOffset := bytes.Index(apiSrc, []byte("AccountID")) + 3
	shiftedDefs, err := snapShifted.Definition("acme/api.proto", accRefOffset)
	if err != nil || len(shiftedDefs) != 1 {
		t.Fatalf("Definition after comment shift: %v (err=%v)", shiftedDefs, err)
	}
	if got := string(shiftedCommon[shiftedDefs[0].NameSpan.Start:shiftedDefs[0].NameSpan.End]); got != "AccountID" {
		t.Fatalf("shifted NameSpan text = %q, want AccountID", got)
	}

	// 6. Resilient Locate & EnclosingScope on a syntactically broken incomplete buffer!
	brokenSrc := []byte("edition = \"2024\";\npackage acme.api;\nimport \"acme/common.proto\";\nexport message HalfOpen {\n  acme.common.AccountID id = 1;\n  acme.common.\n")
	snapBroken, err := snapShifted.Update("acme/api.proto", brokenSrc)
	if err != nil {
		t.Fatalf("Update(broken): %v", err)
	}
	tailLoc, err := snapBroken.Locate("acme/api.proto", len(brokenSrc)-2)
	if err != nil || tailLoc.EnclosingScope != "acme.api.HalfOpen" {
		t.Fatalf("Locate on broken buffer: EnclosingScope = %q, want acme.api.HalfOpen (err=%v)", tailLoc.EnclosingScope, err)
	}
	brokenRefOff := bytes.Index(brokenSrc, []byte("AccountID")) + 2
	brokenDefs, err := snapBroken.Definition("acme/api.proto", brokenRefOff)
	if err != nil || len(brokenDefs) != 1 || brokenDefs[0].File != "acme/common.proto" {
		t.Fatalf("Definition inside broken buffer failed: %v (err=%v)", brokenDefs, err)
	}
}

func TestLocateReferencesBracketedURLsAggregateCommentsTriviaAndImports(t *testing.T) {
	t.Parallel()

	commonSrc := []byte(`edition = "2024";
package acme.common;

import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";

export enum Tier {
  TIER_ZERO = 0;
  TIER_PRO = 1;
}

export message Outer {
  export message Inner {
    string id = 1;
  }
  extend EndpointOpt {
    Tier nested_ext = 50021;
  }
}

export message EndpointOpt {
  extensions 50000 to max;
  Tier min_tier = 1;
  repeated Tier tiers = 2;
  google.protobuf.Any payload = 3;
}

extend google.protobuf.MessageOptions {
  EndpointOpt endpoint = 50010;
}
`)

	appSrc := []byte(`edition = "2024";
package acme.app;

import "acme/common.proto";

// Comment line with fake reference acme.common.Outer.Inner and TIER_PRO!
export message Call {
  // Comment directly above field type reference!
  acme.common.Outer.Inner direct_field = 1;
  option (acme.common.endpoint) = {
    // min_tier: TIER_PRO
    /* tiers: [TIER_PRO] { */
    min_tier: TIER_ZERO
    tiers: [TIER_ZERO, TIER_PRO]
    [acme.common.Outer.nested_ext]: TIER_PRO
    payload: {
      [type.googleapis.com/acme.common.Outer.Inner]: {
        id: "ok"
      }
    }
  };
}
`)

	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/common.proto": commonSrc,
			"acme/app.proto":    appSrc,
		}),
		Files:                  []string{"acme/common.proto", "acme/app.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()

	// 1. Offsets inside comments and blank lines MUST return TargetNone with empty TokenText/TokenSpan
	// (even when the comment immediately precedes a field type reference `acme.common.Outer.Inner`!).
	commentOff := bytes.Index(appSrc, []byte("Comment line")) + 4
	if loc, err := snap.Locate("acme/app.proto", commentOff); err != nil || loc.Kind != TargetNone || loc.TokenText != "" {
		t.Fatalf("Locate inside comment = %+v (err=%v), want TargetNone with empty TokenText", loc, err)
	}
	fieldCommentOff := bytes.Index(appSrc, []byte("Comment directly above")) + 5
	if loc, err := snap.Locate("acme/app.proto", fieldCommentOff); err != nil || loc.Kind != TargetNone || loc.TokenText != "" {
		t.Fatalf("Locate inside comment before field type = %+v (err=%v), want TargetNone", loc, err)
	}
	blankOff := bytes.Index(appSrc, []byte("\n\n// Comment line")) + 1
	if loc, err := snap.Locate("acme/app.proto", blankOff); err != nil || loc.Kind != TargetNone || loc.TokenText != "" {
		t.Fatalf("Locate on blank line = %+v (err=%v), want TargetNone", loc, err)
	}

	// 2. Locate/Definition/Hover on `[type.googleapis.com/acme.common.Outer.Inner]`
	// (terminal `Inner` right before `]`, parent `Outer`, and package `acme`).
	anyURLPos := bytes.Index(appSrc, []byte("[type.googleapis.com/acme.common.Outer.Inner]"))
	closeBrackOff := anyURLPos + len("[type.googleapis.com/acme.common.Outer.Inner")
	innerLoc, err := snap.Locate("acme/app.proto", closeBrackOff)
	if err != nil || innerLoc.Kind != TargetSymbolRef || innerLoc.Symbol == nil || innerLoc.Symbol.FullName != "acme.common.Outer.Inner" {
		t.Fatalf("Locate at end of Any URL = %+v (sym=%+v, err=%v)", innerLoc, innerLoc.Symbol, err)
	}
	outerInAnyOff := anyURLPos + len("[type.googleapis.com/acme.common.") + 2
	outerLoc, err := snap.Locate("acme/app.proto", outerInAnyOff)
	if err != nil || outerLoc.Kind != TargetSymbolRef || outerLoc.Symbol == nil || outerLoc.Symbol.FullName != "acme.common.Outer" {
		t.Fatalf("Locate parent message Outer in Any URL = %+v (sym=%+v, err=%v)", outerLoc, outerLoc.Symbol, err)
	}
	pkgInAnyOff := anyURLPos + len("[type.googleapis.com/") + 2
	pkgInAnyLoc, err := snap.Locate("acme/app.proto", pkgInAnyOff)
	if err != nil || pkgInAnyLoc.Kind != TargetPackage || pkgInAnyLoc.PackageName != "acme.common" {
		t.Fatalf("Locate package in Any URL = %+v (err=%v)", pkgInAnyLoc, err)
	}

	// 3. Locate on bracketed extension `[acme.common.Outer.nested_ext]`!
	extBrackPos := bytes.Index(appSrc, []byte("[acme.common.Outer.nested_ext]"))
	extLoc, err := snap.Locate("acme/app.proto", extBrackPos+len("[acme.common.Outer.")+3)
	if err != nil || extLoc.Kind != TargetSymbolRef || extLoc.Symbol == nil || extLoc.Symbol.FullName != "acme.common.Outer.nested_ext" {
		t.Fatalf("Locate bracketed extension = %+v (sym=%+v, err=%v)", extLoc, extLoc.Symbol, err)
	}

	// 4. References on `TIER_PRO`: MUST find ONLY the 2 real references (array element + extension value),
	// NEVER matching `// min_tier: TIER_PRO` or `/* tiers: [TIER_PRO] { */` inside comments!
	tierProDeclOff := bytes.Index(commonSrc, []byte("TIER_PRO")) + 2
	tierRefs, err := snap.References("acme/common.proto", tierProDeclOff, false)
	if err != nil || len(tierRefs) != 2 {
		t.Fatalf("References(TIER_PRO, includeDecl=false) = %v (len=%d, err=%v), want 2", tierRefs, len(tierRefs), err)
	}

	// 5. Incomplete unclosed `{ ...` aggregate still resolves interior references!
	unclosedApp := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/common.proto\";\nexport message Draft {\n  option (acme.common.endpoint) = {\n    min_tier: TIER_PRO\n")
	snapUnclosed, _ := snap.Update("acme/app.proto", unclosedApp)
	unclosedOff := bytes.LastIndex(unclosedApp, []byte("TIER_PRO")) + 2
	unclosedLoc, err := snapUnclosed.Locate("acme/app.proto", unclosedOff)
	if err != nil || unclosedLoc.Symbol == nil || unclosedLoc.Symbol.FullName != "acme.common.TIER_PRO" {
		t.Fatalf("Locate inside unclosed aggregate failed: %+v (sym=%+v, err=%v)", unclosedLoc, unclosedLoc.Symbol, err)
	}

	// 6. Intra-WKT unqualified `Any` reference inside `google/protobuf/type.proto` is included in References(Any)!
	anySrc, _ := snap.ReadFile("google/protobuf/any.proto")
	anyDeclOff := bytes.Index(anySrc, []byte("message Any")) + len("message ") + 1
	anyRefs, err := snap.References("google/protobuf/any.proto", anyDeclOff, false)
	if err != nil {
		t.Fatalf("References(google.protobuf.Any): %v", err)
	}
	sawTypeProto := false
	for _, r := range anyRefs {
		if r.File == "google/protobuf/type.proto" {
			sawTypeProto = true
			break
		}
	}
	if !sawTypeProto {
		t.Fatalf("expected intra-WKT unqualified Any reference in google/protobuf/type.proto, got %v", anyRefs)
	}

	// Unimported WKTs (`struct.proto` Value and `descriptor.proto` `[default = SPEED]`)
	// still find intra-WKT references when workspace Files is non-empty!
	structSrc, _ := snap.ReadFile("google/protobuf/struct.proto")
	valDeclOff := bytes.Index(structSrc, []byte("message Value")) + len("message ") + 1
	valRefs, err := snap.References("google/protobuf/struct.proto", valDeclOff, false)
	if err != nil || len(valRefs) < 2 {
		t.Fatalf("References(google.protobuf.Value, includeDecl=false) = %v (len=%d, err=%v), want >= 2", valRefs, len(valRefs), err)
	}
	descSrc, _ := snap.ReadFile("google/protobuf/descriptor.proto")
	speedDeclOff := bytes.Index(descSrc, []byte("SPEED = 1")) + 2
	speedRefs, err := snap.References("google/protobuf/descriptor.proto", speedDeclOff, false)
	if err != nil || len(speedRefs) == 0 {
		t.Fatalf("References(OptimizeMode.SPEED, includeDecl=false) = %v (err=%v), want [default = SPEED] hit", speedRefs, err)
	}

	// 7. References on parent `package acme` MUST NOT falsely match child `package acme.common` references!
	rootPkgSrc := []byte("edition = \"2024\";\npackage acme;\nexport message Root {}\n")
	snapWithRootPkg, _ := snap.Create("acme/root.proto", rootPkgSrc)
	useBothSrc := []byte("edition = \"2024\";\npackage other;\nimport \"acme/root.proto\";\nimport \"acme/common.proto\";\nexport message Both {\n  acme.Root r = 1;\n  acme.common.AccountID a = 2;\n}\n")
	snapWithBoth, _ := snapWithRootPkg.Create("other/both.proto", useBothSrc)
	rootPkgOff := bytes.Index(rootPkgSrc, []byte("package acme;")) + len("package ") + 1
	acmeRefs, err := snapWithBoth.References("acme/root.proto", rootPkgOff, false)
	if err != nil || len(acmeRefs) != 1 || acmeRefs[0].File != "other/both.proto" {
		t.Fatalf("References(package acme, includeDecl=false) = %v (len=%d, err=%v), want 1 (only acme.Root)",
			acmeRefs, len(acmeRefs), err)
	}

	// 8. TargetKind.String() and WKT feature extension option locate (`features.(pb.go).api_level`).
	for _, tk := range []TargetKind{TargetNone, TargetImport, TargetPackage, TargetSymbolDecl, TargetSymbolRef} {
		if tk.String() == "" {
			t.Fatalf("empty TargetKind.String() for %d", tk)
		}
	}
	goFeatUse := []byte("edition = \"2024\";\npackage acme.gofeat;\nimport \"google/protobuf/go_features.proto\";\noption features.(pb.go).api_level = API_OPAQUE;\n")
	snapGoFeat, _ := snap.Create("acme/gofeat.proto", goFeatUse)
	goExtOff := bytes.Index(goFeatUse, []byte("pb.go")) + 3
	goExtLoc, err := snapGoFeat.Locate("acme/gofeat.proto", goExtOff)
	if err != nil || goExtLoc.Symbol == nil || goExtLoc.Symbol.FullName != "pb.go" {
		t.Fatalf("Locate(pb.go feature extension) = %+v (sym=%+v, err=%v)", goExtLoc, goExtLoc.Symbol, err)
	}

	// 9. UnusedImports: detects unused runtime & `import option` imports while preserving
	// used imports, `import public`, imports of files with `import public`, and suppressing on compile errors!
	pubTarget := []byte("edition = \"2024\";\npackage acme.pub;\nexport message Leaf {}\n")
	pubFacade := []byte("edition = \"2024\";\npackage acme.pub;\nimport public \"acme/leaf.proto\";\n")
	optUsed := []byte("edition = \"2024\";\npackage acme.opt;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.FieldOptions { string tag = 50091; }\n")
	optUnused := []byte("edition = \"2024\";\npackage acme.opt;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.FieldOptions { string unused_tag = 50092; }\n")
	consumer := []byte(`edition = "2024";
package acme.use;

import "acme/facade.proto";
import "google/protobuf/duration.proto";
import public "google/protobuf/timestamp.proto";
import option "acme/opt_used.proto";
import option "acme/opt_unused.proto";

export message Item {
  string id = 1 [(acme.opt.tag) = "x"];
}
`)
	snapU := snap
	for p, b := range map[string][]byte{
		"acme/leaf.proto":       pubTarget,
		"acme/facade.proto":     pubFacade,
		"acme/opt_used.proto":   optUsed,
		"acme/opt_unused.proto": optUnused,
		"acme/consumer.proto":   consumer,
	} {
		var cErr error
		snapU, cErr = snapU.Create(p, b)
		if cErr != nil {
			t.Fatalf("Create(%s): %v", p, cErr)
		}
	}
	unused, err := snapU.UnusedImports("acme/consumer.proto")
	if err != nil {
		t.Fatalf("UnusedImports: %v", err)
	}
	var unusedFiles []string
	for _, u := range unused {
		unusedFiles = append(unusedFiles, u.ImportPath)
		if u.Span.Start < 0 || u.PathSpan.Start < u.Span.Start || u.PathSpan.End > u.Span.End || u.Span.End > len(consumer) {
			t.Fatalf("UnusedImport %+v spans out of bounds in consumer.proto", u)
		}
		stmtTxt := string(consumer[u.Span.Start:u.Span.End])
		litTxt := string(consumer[u.PathSpan.Start:u.PathSpan.End])
		if !strings.HasPrefix(stmtTxt, "import ") || !strings.HasSuffix(stmtTxt, ";") || litTxt != `"`+u.ImportPath+`"` {
			t.Fatalf("UnusedImport %+v sliced stmt=%q lit=%q in consumer.proto", u, stmtTxt, litTxt)
		}
	}
	if len(unusedFiles) != 2 || unusedFiles[0] != "google/protobuf/duration.proto" || unusedFiles[1] != "acme/opt_unused.proto" {
		t.Fatalf("UnusedImports = %v, want [google/protobuf/duration.proto acme/opt_unused.proto]", unusedFiles)
	}

	// Unrelated broken sibling file in s.files MUST NOT suppress UnusedImports on healthy acme/consumer.proto!
	snapUnrelatedBroken, err := snapU.Create("acme/unrelated_broken.proto", []byte("syntax = \"proto3\";\nmessage Broken { MissingType x = 1; }\n"))
	if err != nil {
		t.Fatalf("Create(unrelated_broken): %v", err)
	}
	if sibUnused, err := snapUnrelatedBroken.UnusedImports("acme/consumer.proto"); err != nil || len(sibUnused) != 2 {
		t.Fatalf("UnusedImports with broken unrelated sibling = %v (err=%v), want 2", sibUnused, err)
	}

	// StrictUnusedImports: true MUST NOT self-suppress UnusedImports via CodeImportUnused!
	strictWS, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/strict.proto": []byte("syntax = \"proto3\";\npackage acme.s;\nimport \"google/protobuf/duration.proto\";\nmessage S {}\n"),
		}),
		Files:                  []string{"acme/strict.proto"},
		IncludeStandardImports: true,
		StrictUnusedImports:    true,
	})
	if err != nil {
		t.Fatalf("New(StrictUnusedImports): %v", err)
	}
	if strictUnused, err := strictWS.Snapshot().UnusedImports("acme/strict.proto"); err != nil || len(strictUnused) != 1 || strictUnused[0].ImportPath != "google/protobuf/duration.proto" {
		t.Fatalf("UnusedImports under StrictUnusedImports = %v (err=%v), want [google/protobuf/duration.proto]", strictUnused, err)
	}

	snapBrokenConsumer, _ := snapU.Update("acme/consumer.proto", append(consumer, []byte("export message Bad { Missing m = 1; }\n")...))
	if brokenUnused, err := snapBrokenConsumer.UnusedImports("acme/consumer.proto"); err != nil || len(brokenUnused) != 0 {
		t.Fatalf("UnusedImports on broken file = %v (err=%v), want empty", brokenUnused, err)
	}
}

func TestLocateArbitraryOffsetsNeverPanicAndPreserveBoundsRapid(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		body := rapid.SampledFrom([]string{
			"syntax = \"proto3\";\npackage p;\nmessage A { int32 x = 1; }\nmessage B { A a = 1; }\n",
			"edition = \"2024\";\npackage p.q;\nexport enum E { E_Z = 0; }\nexport message M {\n  E e = 1;\n  unterminated_line.",
			"",
			"// comment only\n",
		}).Draw(rt, "src")

		ws, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"f.proto": []byte(body)}),
			Files:                  []string{"f.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatalf("New: %v", err)
		}
		snap := ws.Snapshot()
		offset := rapid.IntRange(-4, len(body)+4).Draw(rt, "offset")

		loc, err := snap.Locate("f.proto", offset)
		if err != nil {
			rt.Fatalf("Locate(%d) error: %v", offset, err)
		}
		if loc.TokenSpan.Start < 0 || loc.TokenSpan.End > len(body) || loc.TokenSpan.End < loc.TokenSpan.Start {
			rt.Fatalf("invalid TokenSpan %v for len %d", loc.TokenSpan, len(body))
		}
		defs, err := snap.Definition("f.proto", offset)
		if err != nil {
			rt.Fatalf("Definition(%d) error: %v", offset, err)
		}
		for _, d := range defs {
			if d.NameSpan.Start < d.Span.Start || d.NameSpan.End > d.Span.End {
				rt.Fatalf("Definition NameSpan %v outside Span %v", d.NameSpan, d.Span)
			}
		}
		refs, err := snap.References("f.proto", offset, strings.Contains(body, "message"))
		if err != nil {
			rt.Fatalf("References(%d) error: %v", offset, err)
		}
		for i := 1; i < len(refs); i++ {
			if refs[i-1].File == refs[i].File && refs[i].Span.Start < refs[i-1].Span.Start {
				rt.Fatalf("References not sorted: %v before %v", refs[i-1], refs[i])
			}
		}
		unusedImps, err := snap.UnusedImports("f.proto")
		if err != nil {
			rt.Fatalf("UnusedImports error: %v", err)
		}
		for _, ui := range unusedImps {
			if ui.Span.Start < 0 || ui.PathSpan.Start < ui.Span.Start || ui.PathSpan.End > ui.Span.End || ui.Span.End > len(body) {
				rt.Fatalf("UnusedImport %+v out of bounds for len %d", ui, len(body))
			}
		}
	})
}
