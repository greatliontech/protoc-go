package workspace

import (
	"bytes"
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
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

type fatalCheckTB interface {
	Helper()
	Fatalf(string, ...any)
}

func requireWorkspaceCompileErrorDiag(tb fatalCheckTB, label string, err error, wantCode diag.Code) {
	tb.Helper()
	var compErr *compile.Error
	if !errors.As(err, &compErr) {
		tb.Fatalf("%s: expected *compile.Error (%v), got %v", label, wantCode, err)
	}
	if !slices.ContainsFunc(compErr.Diagnostics(), func(d diag.Diagnostic) bool {
		return d.Severity == diag.SeverityError && d.Code == wantCode
	}) {
		tb.Fatalf("%s: missing error diagnostic %v in %+v", label, wantCode, compErr.Diagnostics())
	}
}

func assertLocateProbeInvariants(
	tb fatalCheckTB,
	snap *Snapshot,
	path string,
	srcLen int,
	offset int,
	includeDecl bool,
	requireRoundTrip bool,
) {
	tb.Helper()

	loc, err := snap.Locate(path, offset)
	if err != nil {
		tb.Fatalf("Locate(%s, %d) error: %v", path, offset, err)
	}
	if loc.TokenSpan.Start < 0 || loc.TokenSpan.End < loc.TokenSpan.Start || loc.TokenSpan.End > srcLen {
		tb.Fatalf("Locate(%s, %d) invalid TokenSpan %v for len %d", path, offset, loc.TokenSpan, srcLen)
	}
	if loc.RefSpan.Start < 0 || loc.RefSpan.End < loc.RefSpan.Start || loc.RefSpan.End > srcLen {
		tb.Fatalf("Locate(%s, %d) invalid RefSpan %v for len %d", path, offset, loc.RefSpan, srcLen)
	}

	defs, err := snap.Definition(path, offset)
	if err != nil {
		tb.Fatalf("Definition(%s, %d) error: %v", path, offset, err)
	}
	for _, d := range defs {
		dSrc, rErr := snap.ReadFile(d.File)
		if rErr != nil {
			tb.Fatalf("Definition(%s, %d) target file %s unreadable: %v", path, offset, d.File, rErr)
		}
		if d.Span.Start < 0 || d.NameSpan.Start < d.Span.Start ||
			d.NameSpan.End < d.NameSpan.Start || d.NameSpan.End > d.Span.End ||
			d.Span.End > len(dSrc) {
			tb.Fatalf("Definition(%s, %d) out-of-bounds Location %+v (len=%d)", path, offset, d, len(dSrc))
		}
	}

	refs, err := snap.References(path, offset, includeDecl)
	if err != nil {
		tb.Fatalf("References(%s, %d, %v) error: %v", path, offset, includeDecl, err)
	}
	for i, r := range refs {
		rSrc, rErr := snap.ReadFile(r.File)
		if rErr != nil {
			tb.Fatalf("References(%s, %d) file %s unreadable: %v", path, offset, r.File, rErr)
		}
		if r.Span.Start < 0 || r.NameSpan.Start < r.Span.Start ||
			r.NameSpan.End < r.NameSpan.Start || r.NameSpan.End > r.Span.End ||
			r.Span.End > len(rSrc) {
			tb.Fatalf("References(%s, %d) out-of-bounds Location %+v (len=%d)", path, offset, r, len(rSrc))
		}
		if i > 0 {
			prev := refs[i-1]
			if r.File < prev.File || (r.File == prev.File && r.Span.Start < prev.Span.Start) {
				tb.Fatalf("References(%s, %d) not sorted: %+v before %+v", path, offset, prev, r)
			}
			if r.File == prev.File && loc.Kind != TargetImport && r.NameSpan.Start < prev.NameSpan.End {
				tb.Fatalf("References(%s, %d) overlapping NameSpans in %s: %+v and %+v", path, offset, r.File, prev, r)
			}
		}
	}

	highlights, err := snap.DocumentHighlights(path, offset)
	if err != nil {
		tb.Fatalf("DocumentHighlights(%s, %d) error: %v", path, offset, err)
	}
	for i, h := range highlights {
		if h.Span.Start < 0 || h.Span.End <= h.Span.Start || h.Span.End > srcLen {
			tb.Fatalf("DocumentHighlights(%s, %d)[%d] out-of-bounds %+v (len=%d)", path, offset, i, h, srcLen)
		}
		if h.Kind.String() == "unknown" {
			tb.Fatalf("DocumentHighlights(%s, %d)[%d] unknown kind %v", path, offset, i, h.Kind)
		}
		if i > 0 && h.Span.Start < highlights[i-1].Span.End {
			tb.Fatalf("DocumentHighlights(%s, %d) not sorted/disjoint: %+v before %+v",
				path, offset, highlights[i-1], h)
		}
	}

	if !requireRoundTrip {
		return
	}

	switch loc.Kind {
	case TargetSymbolDecl, TargetSymbolRef:
		if loc.Symbol == nil {
			return
		}
		if len(defs) != 1 {
			tb.Fatalf("clean schema Definition(%s, %d) on %s = %d defs, want 1",
				path, offset, loc.Symbol.FullName, len(defs))
		}
		defLoc, lErr := snap.Locate(defs[0].File, defs[0].NameSpan.Start)
		if lErr != nil {
			tb.Fatalf("Locate(def %s:%d): %v", defs[0].File, defs[0].NameSpan.Start, lErr)
		}
		if defLoc.Kind != TargetSymbolDecl || defLoc.Symbol == nil ||
			defLoc.Symbol.File != defs[0].File || defLoc.Symbol.NameSpan != defs[0].NameSpan {
			tb.Fatalf("Definition round-trip mismatch at %s:%d: got %+v (sym=%+v), want decl at %+v",
				defs[0].File, defs[0].NameSpan, defLoc, defLoc.Symbol, defs[0])
		}
		for _, r := range refs {
			rLoc, rErr := snap.Locate(r.File, r.NameSpan.Start)
			if rErr != nil {
				tb.Fatalf("Locate(ref %s:%d): %v", r.File, r.NameSpan.Start, rErr)
			}
			if (rLoc.Kind != TargetSymbolDecl && rLoc.Kind != TargetSymbolRef) ||
				rLoc.Symbol == nil ||
				rLoc.Symbol.File != defs[0].File ||
				rLoc.Symbol.NameSpan != defs[0].NameSpan {
				tb.Fatalf("Reference %+v did not Locate back to %+v: got kind=%v sym=%+v",
					r, defs[0], rLoc.Kind, rLoc.Symbol)
			}
		}

	case TargetPackage:
		for _, d := range defs {
			dLoc, lErr := snap.Locate(d.File, d.NameSpan.Start)
			if lErr != nil || dLoc.Kind != TargetPackage || dLoc.PackageName != loc.PackageName {
				tb.Fatalf("Package Definition %+v Locate = (%+v, %v), want package %s",
					d, dLoc, lErr, loc.PackageName)
			}
		}
		for _, r := range refs {
			rLoc, rErr := snap.Locate(r.File, r.NameSpan.Start)
			if rErr != nil || rLoc.Kind != TargetPackage || rLoc.PackageName != loc.PackageName {
				tb.Fatalf("Package Reference %+v Locate = (%+v, %v), want package %s",
					r, rLoc, rErr, loc.PackageName)
			}
		}

	case TargetImport:
		for _, r := range refs {
			if r.File == loc.ImportPath {
				continue
			}
			rLoc, rErr := snap.Locate(r.File, r.NameSpan.Start)
			if rErr != nil || rLoc.Kind != TargetImport || rLoc.ImportPath != loc.ImportPath {
				tb.Fatalf("Import Reference %+v Locate = (%+v, %v), want import %s",
					r, rLoc, rErr, loc.ImportPath)
			}
		}
	}
}

func TestLocateArbitraryOffsetsNeverPanicAndPreserveBoundsRapid(t *testing.T) {
	t.Parallel()

	// Deterministic degenerate empty and comment-only boundary sweeps.
	for _, body := range []string{"", "// comment only\n", "/* block */"} {
		ws, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"f.proto": []byte(body)}),
			Files:                  []string{"f.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("New(degenerate): %v", err)
		}
		snap := ws.Snapshot()
		for off := -4; off <= len(body)+4; off++ {
			assertLocateProbeInvariants(t, snap, "f.proto", len(body), off, true, false)
		}
		if unused, uErr := snap.UnusedImports("f.proto"); uErr != nil || len(unused) != 0 {
			t.Fatalf("UnusedImports(degenerate) = (%v, %v), want empty", unused, uErr)
		}
	}

	type locateScenario struct {
		files   map[string][]byte
		entries []string
		clean   bool
	}

	dagCfg := protogen.DefaultDAGConfig()
	dagCfg.MinFiles = 1
	dagCfg.MaxFiles = 3
	dagCfg.MaxImportsPerFile = 2
	dagCfg.AllowOptionImports = true
	dagCfg.IncludeComments = true
	dagCfg.AST.IncludeComments = true
	dagGen := protogen.SchemaDAGGen(dagCfg)

	draftCfg := protogen.DefaultDraftConfig()
	draftCfg.AST.Path = "gen/draft.proto"
	draftCfg.AST.IncludeComments = true
	draftGen := protogen.SpliceDraftFaults(draftCfg)

	cleanScenGen := rapid.Custom(func(rt *rapid.T) locateScenario {
		dag := dagGen.Draw(rt, "clean_dag")
		return locateScenario{
			files:   dag.SourceMap(),
			entries: slices.Clone(dag.EntryPaths),
			clean:   true,
		}
	})
	draftScenGen := rapid.Custom(func(rt *rapid.T) locateScenario {
		dag := dagGen.Draw(rt, "base_dag")
		draft := draftGen.Draw(rt, "draft_file")
		files := dag.SourceMap()
		files["gen/draft.proto"] = []byte(draft.BrokenSource)
		entries := append(slices.Clone(dag.EntryPaths), "gen/draft.proto")
		return locateScenario{
			files:   files,
			entries: entries,
			clean:   false,
		}
	})
	scenGen := rapid.OneOf(cleanScenGen, draftScenGen)

	type locateProbeSpec struct {
		fileFrac    uint16
		offsetMode  int
		offsetFrac  uint16
		includeDecl bool
	}
	probeGen := rapid.Custom(func(rt *rapid.T) locateProbeSpec {
		return locateProbeSpec{
			fileFrac:    protogen.FracGen().Draw(rt, "file_frac"),
			offsetMode:  rapid.SampledFrom([]int{0, -1, -4, 1, 4}).Draw(rt, "offset_mode"),
			offsetFrac:  protogen.FracGen().Draw(rt, "offset_frac"),
			includeDecl: rapid.Bool().Draw(rt, "include_decl"),
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		scen := scenGen.Draw(rt, "scenario")
		probes := rapid.SliceOfN(probeGen, 1, 12).Draw(rt, "probes")
		declFileFrac := protogen.FracGen().Draw(rt, "decl_file_frac")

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
			srcLen := len(scen.files[path])
			unusedImps, uErr := snap.UnusedImports(path)
			if uErr != nil {
				rt.Fatalf("UnusedImports(%s) error: %v", path, uErr)
			}
			for _, ui := range unusedImps {
				if ui.Span.Start < 0 || ui.PathSpan.Start < ui.Span.Start ||
					ui.PathSpan.End < ui.PathSpan.Start || ui.PathSpan.End > ui.Span.End ||
					ui.Span.End > srcLen {
					rt.Fatalf("UnusedImport(%s) %+v out of bounds for len %d", path, ui, srcLen)
				}
			}
		}

		for _, p := range probes {
			path := scen.entries[protogen.ScaleFrac(p.fileFrac, len(scen.entries))]
			srcLen := len(scen.files[path])
			var off int
			switch {
			case p.offsetMode < 0:
				off = p.offsetMode
			case p.offsetMode > 0:
				off = srcLen + p.offsetMode
			default:
				off = protogen.ScaleFrac(p.offsetFrac, srcLen+1)
			}
			assertLocateProbeInvariants(rt, snap, path, srcLen, off, p.includeDecl, scen.clean)
		}

		if scen.clean {
			declPath := scen.entries[protogen.ScaleFrac(declFileFrac, len(scen.entries))]
			declLen := len(scen.files[declPath])
			docSyms, dErr := snap.DocumentSymbols(declPath)
			if dErr != nil {
				rt.Fatalf("DocumentSymbols(%s): %v", declPath, dErr)
			}
			var checkSymTree func(syms []DocumentSymbol)
			checkSymTree = func(syms []DocumentSymbol) {
				rt.Helper()
				for _, ds := range syms {
					assertLocateProbeInvariants(rt, snap, declPath, declLen, ds.SelectionSpan.Start, true, true)
					checkSymTree(ds.Children)
				}
			}
			checkSymTree(docSyms)

			imps, iErr := snap.effectiveImports(declPath)
			if iErr != nil {
				rt.Fatalf("effectiveImports(%s): %v", declPath, iErr)
			}
			for _, imp := range imps {
				if imp.hasPath && imp.pathSpan.Len() > 1 {
					assertLocateProbeInvariants(rt, snap, declPath, declLen, imp.pathSpan.Start+1, true, true)
				}
			}
		}
	})
}

func TestTargetKeyedReferencesAndFallbackAggregateShadowing(t *testing.T) {
	t.Parallel()

	// Prebuilt descriptor in package `rootsub` defining `rootsub.Target`, while
	// broken CST file in `package acme;` declares local `message rootsub {}`
	// (without `Target`). Non-backtracking first-segment lookup must commit to
	// `acme.rootsub` and MUST NOT falsely resolve `rootsub.Target` from `.binpb`!
	prebuiltSet, err := descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:    proto.String("ext/root.proto"),
			Syntax:  proto.String("proto3"),
			Package: proto.String("rootsub"),
			MessageType: []*descriptorpb.DescriptorProto{{
				Name: proto.String("Target"),
			}},
		}},
	}, descriptor.DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet: %v", err)
	}

	depSrc := []byte("syntax = \"proto3\";\npackage acme;\nmessage Shared { string id = 1; }\n")
	useSrc := []byte(`syntax = "proto3";
package acme;
import "acme/dep.proto";
import "ext/root.proto";

message rootsub {}

message Holder {
  acme.Shared ok_ref = 1;
  root.sub_syntax_err = ;
  rootsub.Target shadowed_ref = 2;
}
`)
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/dep.proto": depSrc,
			"acme/use.proto": useSrc,
		}),
		Files:                  []string{"acme/dep.proto", "acme/use.proto"},
		Descriptors:            prebuiltSet,
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()

	// 1. Target-keyed ReferencesToFile, ReferencesToPackage, ReferencesToSymbol!
	fileRefs, err := snap.ReferencesToFile("acme/dep.proto", true)
	if err != nil || len(fileRefs) != 2 {
		t.Fatalf("ReferencesToFile = (%v, %v), want 2 locations (header + import)", fileRefs, err)
	}
	pkgRefs, err := snap.ReferencesToPackage("acme", true)
	if err != nil || len(pkgRefs) != 3 {
		t.Fatalf("ReferencesToPackage(acme) = (%v, %v), want 3 locations (2 package decls + acme.Shared)", pkgRefs, err)
	}
	symRefs, err := snap.ReferencesToSymbol("acme.Shared", true)
	if err != nil || len(symRefs) != 2 {
		t.Fatalf("ReferencesToSymbol(acme.Shared) = (%v, %v), want 2 locations (decl + ref)", symRefs, err)
	}

	// 2. Shadowed `rootsub.Target` inside `acme` (where `acme.rootsub` is a local message)
	// must NOT resolve to `ext/root.proto`'s `rootsub.Target`!
	shadowOff := bytes.Index(useSrc, []byte("Target shadowed_ref")) + 2
	defs, err := snap.Definition("acme/use.proto", shadowOff)
	if err != nil {
		t.Fatalf("Definition(shadowed_ref): %v", err)
	}
	if len(defs) != 0 {
		t.Fatalf("shadowed first-segment aggregate falsely backtracked to prebuilt root descriptor: %v", defs)
	}
	prebuiltRefs, err := snap.ReferencesToSymbol("rootsub.Target", false)
	if err != nil || len(prebuiltRefs) != 0 {
		t.Fatalf("ReferencesToSymbol(rootsub.Target) matched shadowed reference: (%v, %v)", prebuiltRefs, err)
	}

	// 3. Edition 2024 `import option`-only messages MUST NOT act as aggregate shadowers
	// on broken buffers! `acme/opt_msg.proto` (imported via `import option`) declares
	// `export message pb {}` alongside syntax errors while `acme/ed_use.proto` references
	// `features.(pb.go).api_level`. `syms.Resolve` skips `acme.pb` and resolves root `pb.go`.
	validSrc := []byte("edition = \"2024\";\npackage acme;\nmessage Valid {}\n")
	optMsgSrc := []byte("edition = \"2024\";\npackage acme;\nexport message pb {}\nbroken_syntax = ;\n")
	edUseSrc := []byte("edition = \"2024\";\npackage acme;\nimport \"google/protobuf/go_features.proto\";\nimport option \"acme/opt_msg.proto\";\nmessage Item {\n  option features.(pb.go).api_level = API_OPAQUE;\n  broken_syntax = ;\n}\n")
	edWS, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/valid.proto":   validSrc,
			"acme/opt_msg.proto": optMsgSrc,
			"acme/ed_use.proto":  edUseSrc,
		}),
		Files:                  []string{"acme/valid.proto", "acme/opt_msg.proto", "acme/ed_use.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(edWS): %v", err)
	}
	edSnap := edWS.Snapshot()
	pbPkgRefs, err := edSnap.ReferencesToPackage("pb", false)
	if err != nil || len(pbPkgRefs) != 1 || pbPkgRefs[0].File != "acme/ed_use.proto" {
		t.Fatalf("ReferencesToPackage(pb with import-option message) = (%v, %v), want 1 ref in acme/ed_use.proto", pbPkgRefs, err)
	}

	// 4. Prebuilt `.binpb` Proto2 `group` dual names unify both capitalized type references
	// and lowercase option-literal field keys in `ReferencesToSymbol`!
	grpSet, err := descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:    proto.String("prebuilt/grp.proto"),
			Syntax:  proto.String("proto2"),
			Package: proto.String("prebuilt"),
			MessageType: []*descriptorpb.DescriptorProto{{
				Name: proto.String("Container"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:     proto.String("mygroup"),
					Number:   proto.Int32(1),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_GROUP.Enum(),
					TypeName: proto.String(".prebuilt.Container.MyGroup"),
				}},
				NestedType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("MyGroup"),
					Field: []*descriptorpb.FieldDescriptorProto{{
						Name:   proto.String("val"),
						Number: proto.Int32(2),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
					}},
				}},
			}},
		}},
	}, descriptor.DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(grpSet): %v", err)
	}
	grpUseSrc := []byte(`syntax = "proto2";
package caller;
import "google/protobuf/descriptor.proto";
import "prebuilt/grp.proto";

extend google.protobuf.MessageOptions {
  optional prebuilt.Container holder = 50077;
}

message Consumer {
  option (caller.holder) = { mygroup: { val: 7 } };
  optional prebuilt.Container.MyGroup direct = 1;
}
`)
	grpWS, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"caller/use.proto": grpUseSrc}),
		Files:                  []string{"caller/use.proto"},
		Descriptors:            grpSet,
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(grpWS): %v", err)
	}
	grpSnap := grpWS.Snapshot()
	grpRefs, err := grpSnap.ReferencesToSymbol("prebuilt.Container.MyGroup", false)
	if err != nil || len(grpRefs) != 2 {
		t.Fatalf("ReferencesToSymbol(prebuilt group MyGroup) = (%v, %v), want 2 unified refs (mygroup key + MyGroup type)", grpRefs, err)
	}

	// 5. Edition 2023 prebuilt `.binpb` `DELIMITED` message fields (`TYPE_GROUP` on wire, `Syntax() == Editions`)
	// MUST NOT be conflated with Proto2 `group` dual names!
	edDelimOpts := &descriptorpb.FieldOptions{
		Features: &descriptorpb.FeatureSet{
			MessageEncoding: descriptorpb.FeatureSet_DELIMITED.Enum(),
		},
	}
	edDelimSet, err := descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:    proto.String("prebuilt/delim.proto"),
			Syntax:  proto.String("editions"),
			Edition: descriptorpb.Edition_EDITION_2023.Enum(),
			Package: proto.String("prebuilt"),
			MessageType: []*descriptorpb.DescriptorProto{{
				Name: proto.String("Holder"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:     proto.String("item"),
					Number:   proto.Int32(1),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_GROUP.Enum(),
					TypeName: proto.String(".prebuilt.Holder.Item"),
					Options:  edDelimOpts,
				}},
				NestedType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("Item"),
					Field: []*descriptorpb.FieldDescriptorProto{{
						Name:   proto.String("id"),
						Number: proto.Int32(1),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
					}},
				}},
			}},
		}},
	}, descriptor.DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(edDelimSet): %v", err)
	}
	delimUseSrc := []byte(`edition = "2023";
package caller;
import "google/protobuf/descriptor.proto";
import "prebuilt/delim.proto";

extend google.protobuf.MessageOptions {
  prebuilt.Holder holder = 50078;
}

message Consumer {
  option (caller.holder) = { item: { id: 9 } };
  prebuilt.Holder.Item direct = 1;
}
`)
	delimWS, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"caller/delim_use.proto": delimUseSrc}),
		Files:                  []string{"caller/delim_use.proto"},
		Descriptors:            edDelimSet,
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(delimWS): %v", err)
	}
	delimSnap := delimWS.Snapshot()
	itemFldRefs, err := delimSnap.ReferencesToSymbol("prebuilt.Holder.item", false)
	if err != nil || len(itemFldRefs) != 1 {
		t.Fatalf("ReferencesToSymbol(Edition 2023 DELIMITED field item) = (%v, %v), want 1 ref (field key only, not Item type)", itemFldRefs, err)
	}
	itemMsgRefs, err := delimSnap.ReferencesToSymbol("prebuilt.Holder.Item", false)
	if err != nil || len(itemMsgRefs) != 1 {
		t.Fatalf("ReferencesToSymbol(Edition 2023 nested message Item) = (%v, %v), want 1 ref (Item type only, not item field)", itemMsgRefs, err)
	}

	// Non-ErrNotFound I/O errors from baseResolver (including nested Overlay) on WKT paths
	// must NOT be masked by Exists or Tree, and must NOT poison unimported editable files!
	ioBoom := errors.New("simulated disk failure")
	failingOverlay := source.NewOverlay(source.ResolverFunc(func(p string) ([]byte, error) {
		if p == "acme/app.proto" {
			return []byte("syntax = \"proto3\";\npackage acme.app;\nmessage Widget { int32 id = 1; }\nmessage Box { Widget w = 1; }\n"), nil
		}
		if p == "google/protobuf/duration.proto" {
			// Unlisted and unimported WKT-path file must NOT be compiled as a direct entry.
			return []byte("syntax = \"proto3\";\npackage acme.app;\nmessage Gadget {}\n"), nil
		}
		if p == "google/protobuf/timestamp.proto" {
			return nil, ioBoom
		}
		return nil, source.ErrNotFound
	}))
	failWS, err := New(Options{
		Resolver:               failingOverlay,
		Files:                  []string{"acme/app.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(failWS): %v", err)
	}
	failSnap := failWS.Snapshot()
	if failSnap.Exists("google/protobuf/timestamp.proto") {
		t.Fatalf("Exists(timestamp.proto) = true when baseResolver returned I/O error, want false")
	}
	if _, err := failSnap.Tree("google/protobuf/timestamp.proto"); !errors.Is(err, ioBoom) {
		t.Fatalf("Tree(timestamp.proto) = %v, want %v", err, ioBoom)
	}
	if appRefs, err := failSnap.ReferencesToSymbol("acme.app.Widget", true); err != nil || len(appRefs) != 2 {
		t.Fatalf("ReferencesToSymbol(Widget) with unimported failing WKT = (%v, %v), want 2 refs", appRefs, err)
	}
	if _, err := failSnap.RenameSymbol("acme.app.Widget", "Gadget"); err != nil {
		t.Fatalf("RenameSymbol(Widget) with unimported failing WKT failed: %v", err)
	}

	// User-shadowed WKT in ReadOnlyFiles must remain visible to ReferencesToSymbol and guard RenameSymbol!
	shadowBaseSrc := []byte("syntax = \"proto3\";\npackage acme.core;\nmessage Core { string id = 1; }\n")
	shadowWKTSrc := []byte("syntax = \"proto3\";\npackage custom.shadow;\nimport \"acme/core.proto\";\nmessage ShadowTimestamp { acme.core.Core c = 1; }\n")
	shadowWS, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/core.proto":                 shadowBaseSrc,
			"google/protobuf/timestamp.proto": shadowWKTSrc,
		}),
		Files:                  []string{"acme/core.proto"},
		ReadOnlyFiles:          []string{"google/protobuf/timestamp.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(shadowWS): %v", err)
	}
	shadowSnap := shadowWS.Snapshot()
	if shadowRefs, err := shadowSnap.ReferencesToSymbol("custom.shadow.ShadowTimestamp", true); err != nil || len(shadowRefs) != 1 {
		t.Fatalf("ReferencesToSymbol(ShadowTimestamp) = (%v, %v), want 1 declaration in shadowed WKT", shadowRefs, err)
	}
	if _, err := shadowSnap.RenameSymbol("acme.core.Core", "RenamedCore"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("RenameSymbol referenced by read-only shadowed WKT = %v, want ErrReadOnly", err)
	}
}

func BenchmarkSnapshotLocateAndReferences(b *testing.B) {
	commonSrc := []byte(`edition = "2024";
package acme.common;

import "google/protobuf/descriptor.proto";

export message AccountID {
  string value = 1;
}

extend google.protobuf.MessageOptions {
  AccountID default_owner = 50001;
}
`)
	svcSrc := []byte(`edition = "2024";
package acme.service;

import "acme/common.proto";
import "google/protobuf/timestamp.proto";

export message GetAccountRequest {
  option (acme.common.default_owner) = { value: "root" };
  acme.common.AccountID id = 1;
  google.protobuf.Timestamp at = 2;
}

export message GetAccountResponse {
  acme.common.AccountID id = 1;
}

service AccountService {
  rpc GetAccount(GetAccountRequest) returns (GetAccountResponse);
}
`)
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/common.proto":  commonSrc,
			"acme/service.proto": svcSrc,
		}),
		Files:                  []string{"acme/common.proto", "acme/service.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		b.Fatal(err)
	}
	snap := ws.Snapshot()
	refOff := bytes.Index(svcSrc, []byte("AccountID")) + 2
	if _, err := snap.Locate("acme/service.proto", refOff); err != nil {
		b.Fatal(err)
	}
	if _, err := snap.ReferencesToSymbol("acme.common.AccountID", true); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	for b.Loop() {
		loc, err := snap.Locate("acme/service.proto", refOff)
		if err != nil {
			b.Fatal(err)
		}
		refs, err := snap.ReferencesToSymbol("acme.common.AccountID", true)
		if err != nil {
			b.Fatal(err)
		}
		runtime.KeepAlive(loc)
		runtime.KeepAlive(refs)
	}
}
