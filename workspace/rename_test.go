package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"testing"

	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"google.golang.org/protobuf/reflect/protoreflect"
	"pgregory.net/rapid"
)

func TestRenameCrossFileSymbolsPackagesCollisionChecksAndReadOnlyRefusal(t *testing.T) {
	t.Parallel()

	typesSrc := []byte(`edition = "2024";
package acme.v1;

export enum AccountStatus {
  ACCOUNT_STATUS_UNSPECIFIED = 0;
  ACCOUNT_STATUS_ACTIVE = 1;
  reserved ACCOUNT_STATUS_RETIRED;
}

export enum OtherEnum {
  OTHER_ZERO = 0;
  SIBLING_TAKEN = 1;
}

export message Account {
  reserved legacy_name;
  string display_name = 1;
  AccountStatus status = 2;
}

export message Outer {
  export message Inner {
    string v = 1;
  }
}
`)

	serviceSrc := []byte(`edition = "2024";
package acme.api;

import "acme/types.proto";
import "ro/dep.proto";
import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";
import "google/protobuf/timestamp.proto";

extend google.protobuf.MessageOptions {
  google.protobuf.Any sample = 50000;
}

export message Holder {
  option (sample) = {
    [type.googleapis.com/acme.v1.Account] {
      display_name: "demo"
    }
  };
  acme.v1.Account account = 1;
  acme.v1.Outer.Inner inner = 2;
  ro.External ext = 3;
  google.protobuf.Timestamp ts = 4;
}
`)

	// Also add a same-package file testing inner-scope shadowing refusal!
	shadowSamePkgSrc := []byte(`edition = "2024";
package acme.v1;

import "acme/types.proto";

export message Wrapper {
  export message ShadowName {
    int32 y = 1;
  }
  Account target = 1;
}
`)

	roDepSrc := []byte(`syntax = "proto3";
package ro;
message External { string id = 1; }
`)

	opts := DefaultOptions()
	opts.Resolver = source.MustNewMap(map[string][]byte{
		"acme/types.proto":   typesSrc,
		"acme/service.proto": serviceSrc,
		"acme/shadow.proto":  shadowSamePkgSrc,
		"ro/dep.proto":       roDepSrc,
	})
	opts.Files = []string{"acme/types.proto", "acme/service.proto", "acme/shadow.proto"}
	opts.ReadOnlyFiles = []string{"ro/dep.proto"}

	ws, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()

	// 1. Refuse renaming WKT (`google.protobuf.Timestamp`) and read-only dependency (`ro.External`) with ErrReadOnly!
	tsOff := bytes.Index(serviceSrc, []byte("Timestamp")) + 2
	if _, err := snap.Rename("acme/service.proto", tsOff, "MyTimestamp"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly renaming WKT Timestamp, got %v", err)
	}
	roOff := bytes.Index(serviceSrc, []byte("External")) + 2
	if _, err := snap.Rename("acme/service.proto", roOff, "RenamedExt"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly renaming read-only dependency symbol, got %v", err)
	}

	// 2. Refuse invalid identifier (`123bad`) with ErrInvalidName!
	accOff := bytes.Index(typesSrc, []byte("export message Account")) + len("export message ") + 2
	if _, err := snap.Rename("acme/types.proto", accOff, "123bad"); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("expected ErrInvalidName, got %v", err)
	}

	// 3. Refuse C++ sibling-injected enum-value collision (`ACCOUNT_STATUS_ACTIVE` -> `SIBLING_TAKEN` or `Account`)!
	actOff := bytes.Index(typesSrc, []byte("ACCOUNT_STATUS_ACTIVE")) + 3
	if _, err := snap.Rename("acme/types.proto", actOff, "SIBLING_TAKEN"); !errors.Is(err, ErrRenameConflict) {
		t.Fatalf("expected ErrRenameConflict on C++ sibling enum value collision, got %v", err)
	}
	if _, err := snap.Rename("acme/types.proto", actOff, "ACCOUNT_STATUS_RETIRED"); !errors.Is(err, ErrRenameConflict) {
		t.Fatalf("expected ErrRenameConflict on reserved enum value name, got %v", err)
	}

	// 4. Refuse field rename onto `reserved "legacy_name"`!
	dispOff := bytes.Index(typesSrc, []byte("display_name")) + 2
	if _, err := snap.Rename("acme/types.proto", dispOff, "legacy_name"); !errors.Is(err, ErrRenameConflict) {
		t.Fatalf("expected ErrRenameConflict on reserved field name, got %v", err)
	}

	// 5. Refuse inner-scope shadowing (`Account` -> `ShadowName`, which would cause unqualified `Account target = 1;` inside `Wrapper` to bind to `Wrapper.ShadowName`!)!
	if _, err := snap.Rename("acme/types.proto", accOff, "ShadowName"); !errors.Is(err, ErrRenameConflict) {
		t.Fatalf("expected ErrRenameConflict when inner scope shadows renamed symbol, got %v", err)
	}

	// 6. Valid cross-file message rename (`Account` -> `CustomerAccount`), updating declaration,
	// qualified field type, unqualified same-package field type, AND `[type.googleapis.com/acme.v1.Account]` Any type URL!
	plan, err := snap.Rename("acme/types.proto", accOff, "CustomerAccount")
	if err != nil {
		t.Fatalf("Rename(Account -> CustomerAccount) unexpected error: %v", err)
	}
	if len(plan.Changes) != 3 {
		t.Fatalf("expected edits across 3 workspace files, got %d: %v", len(plan.Changes), plan.Changes)
	}
	snapAfterMsg, err := snap.ApplyRename(plan)
	if err != nil {
		t.Fatalf("ApplyRename(CustomerAccount): %v", err)
	}
	if compAfter, cErr := snapAfterMsg.Compile(snapAfterMsg.Files(), DefaultCompileOptions()); cErr != nil || compAfter.HasErrors() {
		t.Fatalf("post-rename workspace failed to compile cleanly: err=%v, diags=%v", cErr, compAfter.Diagnostics())
	}
	updatedService, _ := snapAfterMsg.ReadFile("acme/service.proto")
	if !bytes.Contains(updatedService, []byte("[type.googleapis.com/acme.v1.CustomerAccount]")) {
		t.Fatalf("Any type URL was not updated on rename:\n%s", updatedService)
	}

	// 7. Parent message rename (`Outer` -> `Container`) updates `acme.v1.Outer.Inner` -> `acme.v1.Container.Inner`!
	updatedTypes, _ := snapAfterMsg.ReadFile("acme/types.proto")
	outerOff := bytes.Index(updatedTypes, []byte("export message Outer")) + len("export message ") + 2
	outerPlan, err := snapAfterMsg.Rename("acme/types.proto", outerOff, "Container")
	if err != nil {
		t.Fatalf("Rename(Outer -> Container): %v", err)
	}
	snapAfterOuter, err := snapAfterMsg.ApplyRename(outerPlan)
	if err != nil {
		t.Fatalf("ApplyRename(Container): %v", err)
	}
	if _, cErr := snapAfterOuter.Compile(snapAfterOuter.Files(), DefaultCompileOptions()); cErr != nil {
		t.Fatalf("post-Outer-rename compile failed: %v", cErr)
	}

	// 8. Cross-file package rename (`package acme.v1` -> `package acme.v2`) updates both `acme.v1` files + qualified refs + Any URL in `acme/service.proto`!
	typesV1, _ := snapAfterOuter.ReadFile("acme/types.proto")
	pkgOff := bytes.Index(typesV1, []byte("acme.v1")) + 2
	pkgPlan, err := snapAfterOuter.Rename("acme/types.proto", pkgOff, "acme.v2")
	if err != nil {
		t.Fatalf("Rename(package acme.v1 -> acme.v2): %v", err)
	}
	snapAfterPkg, err := snapAfterOuter.ApplyRename(pkgPlan)
	if err != nil {
		t.Fatalf("ApplyRename(acme.v2): %v", err)
	}
	if compPkg, cErr := snapAfterPkg.Compile(snapAfterPkg.Files(), DefaultCompileOptions()); cErr != nil || compPkg.HasErrors() {
		t.Fatalf("post-package-rename workspace failed to compile: err=%v, diags=%v", cErr, compPkg.Diagnostics())
	}
	afterPkgSvc, _ := snapAfterPkg.ReadFile("acme/service.proto")
	if !bytes.Contains(afterPkgSvc, []byte("[type.googleapis.com/acme.v2.CustomerAccount]")) ||
		!bytes.Contains(afterPkgSvc, []byte("acme.v2.CustomerAccount")) {
		t.Fatalf("package rename did not update Any URL and qualified references in service.proto:\n%s", afterPkgSvc)
	}
}

func TestRenameEdgeCasesShadowHijackPackagesGroupsReservedAndCollisions(t *testing.T) {
	t.Parallel()

	// 1. Inner-to-outer hijack refusal (`Wrapper.Helper` -> `Account` when `Wrapper` references outer `Account`)
	// + MapEntry / json_name / reserved range `1 to max` (`to` / `max` allowed as field names)!
	hijackSrc := []byte(`edition = "2024";
package acme.v1;

export message Account {
  string id = 1;
}

export message Wrapper {
  reserved 100 to max;
  export message Helper {
    int32 x = 1;
  }
  export message ItemsEntry {
    int32 k = 1;
  }
  Account target = 1;
  string foo_bar = 2;
  string other_field = 3;
  map<string, int32> old_map = 4;
}
`)
	ws1, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"h.proto": hijackSrc}),
		Files:                  []string{"h.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s1 := ws1.Snapshot()

	helperOff := bytes.Index(hijackSrc, []byte("Helper")) + 2
	if _, err := s1.Rename("h.proto", helperOff, "Account"); !errors.Is(err, ErrRenameConflict) {
		t.Fatalf("expected ErrRenameConflict when inner rename hijacks outer reference, got %v", err)
	}
	otherFldOff := bytes.Index(hijackSrc, []byte("other_field")) + 2
	if _, err := s1.Rename("h.proto", otherFldOff, "fooBar"); !errors.Is(err, ErrRenameConflict) {
		t.Fatalf("expected ErrRenameConflict on camelCase json_name collision, got %v", err)
	}
	oldMapOff := bytes.Index(hijackSrc, []byte("old_map")) + 2
	if _, err := s1.Rename("h.proto", oldMapOff, "items"); !errors.Is(err, ErrRenameConflict) {
		t.Fatalf("expected ErrRenameConflict on synthetic ItemsEntry collision, got %v", err)
	}
	// `reserved 100 to max;` must NOT treat contextual keywords `to` or `max` as reserved field names!
	for _, okName := range []string{"to", "max"} {
		plan, rErr := s1.Rename("h.proto", otherFldOff, okName)
		if rErr != nil {
			t.Fatalf("Rename(other_field -> %q) falsely rejected by reserved range: %v", okName, rErr)
		}
		applied, aErr := s1.ApplyRename(plan)
		if aErr != nil {
			t.Fatalf("ApplyRename(%q): %v", okName, aErr)
		}
		if res, cErr := applied.Compile([]string{"h.proto"}, DefaultCompileOptions()); cErr != nil || res.HasErrors() {
			t.Fatalf("Compile after renaming field to %q failed: err=%v, diags=%v", okName, cErr, res.Diagnostics())
		}
	}

	// 2. Sibling/child packages (`package acme` vs `package acme.v1`) and relative cross-package `v1.Sub`!
	rootPkgSrc := []byte("edition = \"2024\";\npackage acme;\nimport \"sub.proto\";\nexport message Root {\n  v1.Sub rel_sub = 1;\n}\n")
	subPkgSrc := []byte("edition = \"2024\";\npackage acme.v1;\nexport message Sub {\n  string s = 1;\n}\n")
	appPkgSrc := []byte("edition = \"2024\";\npackage app;\nimport \"root.proto\";\nimport \"sub.proto\";\nexport message Use {\n  acme.Root r = 1;\n  acme.v1.Sub s = 2;\n}\n")
	wsPkg, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"root.proto": rootPkgSrc,
			"sub.proto":  subPkgSrc,
			"app.proto":  appPkgSrc,
		}),
		Files:                  []string{"root.proto", "sub.proto", "app.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(wsPkg): %v", err)
	}
	sPkg := wsPkg.Snapshot()
	acmePkgOff := bytes.Index(rootPkgSrc, []byte("package acme;")) + len("package ") + 1
	acmePlan, err := sPkg.Rename("root.proto", acmePkgOff, "beta")
	if err != nil {
		t.Fatalf("Rename(package acme -> beta): %v", err)
	}
	sPkgAfter, err := sPkg.ApplyRename(acmePlan)
	if err != nil {
		t.Fatalf("ApplyRename(beta): %v", err)
	}
	if res, cErr := sPkgAfter.Compile(sPkgAfter.Files(), DefaultCompileOptions()); cErr != nil || res.HasErrors() {
		t.Fatalf("post-rename(acme -> beta) failed to compile: err=%v, diags=%v", cErr, res.Diagnostics())
	}
	appAfterBytes, _ := sPkgAfter.ReadFile("app.proto")
	if !bytes.Contains(appAfterBytes, []byte("beta.Root r = 1;")) || !bytes.Contains(appAfterBytes, []byte("acme.v1.Sub s = 2;")) {
		t.Fatalf("renaming package acme corrupted acme.v1.Sub:\n%s", appAfterBytes)
	}
	// Moving child package `acme.v1` -> `gamma.v2` when `child.proto` references unqualified
	// ancestor type `Root` (defined in `package beta;`, or here `package acme;`) AND bracketed `[tag]`!
	ancWorkspaceFiles := map[string][]byte{
		"parent.proto": []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
export message Shared {
  extensions 50000 to max;
  string v = 1;
}
`),
		"child.proto": []byte(`edition = "2024";
package acme.v1;
import "parent.proto";
import "google/protobuf/descriptor.proto";
export message Child {
  Shared s = 1;
}
export message ChildOpt {
  extensions 50000 to max;
}
extend Shared {
  string child_tag = 50001;
}
extend google.protobuf.MessageOptions {
  Shared shared_opt = 50002;
  ChildOpt child_opt = 50003;
}
`),
		"grandchild.proto": []byte(`edition = "2024";
package acme.v1.sub;
import "parent.proto";
import "child.proto";
extend acme.v1.ChildOpt {
  string sub_tag = 50010;
}
`),
		"consumer.proto": []byte(`edition = "2024";
package consumer;
import "parent.proto";
import "child.proto";
import "grandchild.proto";
export message Use {
  option (acme.v1.shared_opt) = {
    [acme.v1.child_tag]: "x"
  };
}
`),
		"anc_ext.proto": []byte(`edition = "2024";
package acme;
import "child.proto";
extend acme.v1.ChildOpt {
  string anc_tag = 50011;
}
`),
		"consumer_anc_brack.proto": []byte(`edition = "2024";
package consumer;
import "child.proto";
import "anc_ext.proto";
export message UseAncBrack {
  option (acme.v1.child_opt) = {
    [anc_tag]: "from_ancestor_pkg"
  };
}
`),
		"sub_opt_def.proto": []byte(`edition = "2024";
package acme.v1.sub;
import "child.proto";
import "google/protobuf/descriptor.proto";
export message SubOpt {
  extensions 50000 to max;
}
extend google.protobuf.MessageOptions {
  SubOpt sub_opt = 50020;
}
`),
		"ext_in_v1.proto": []byte(`edition = "2024";
package acme.v1;
import "sub_opt_def.proto";
extend acme.v1.sub.SubOpt {
  string v1_tag_on_sub = 50021;
}
`),
		"consumer_sub_brack.proto": []byte(`edition = "2024";
package consumer;
import "sub_opt_def.proto";
import "ext_in_v1.proto";
export message UseSubBrack {
  option (acme.v1.sub.sub_opt) = {
    [v1_tag_on_sub]: "from_parent_v1"
  };
}
`),
	}
	var ancFileList []string
	for k := range ancWorkspaceFiles {
		ancFileList = append(ancFileList, k)
	}
	wsAnc, err := New(Options{
		Resolver:               source.MustNewMap(ancWorkspaceFiles),
		Files:                  ancFileList,
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(wsAnc): %v", err)
	}
	sAnc := wsAnc.Snapshot()
	if preAncRes, preErr := sAnc.Compile(sAnc.Files(), DefaultCompileOptions()); preErr != nil || preAncRes.HasErrors() {
		t.Fatalf("pre-rename wsAnc failed to compile: err=%v, diags=%v", preErr, preAncRes.Diagnostics())
	}
	childPkgOff := bytes.Index(ancWorkspaceFiles["child.proto"], []byte("package acme.v1;")) + len("package ") + 2
	v1ToGammaPlan, err := sAnc.Rename("child.proto", childPkgOff, "gamma.v2")
	if err != nil {
		t.Fatalf("Rename(package acme.v1 -> gamma.v2) failed: %v", err)
	}
	sAncAfter, err := sAnc.ApplyRename(v1ToGammaPlan)
	if err != nil {
		t.Fatalf("ApplyRename(gamma.v2): %v", err)
	}
	if postAncRes, postErr := sAncAfter.Compile(sAncAfter.Files(), DefaultCompileOptions()); postErr != nil || postAncRes.HasErrors() {
		t.Fatalf("post-rename(acme.v1 -> gamma.v2) failed to compile: err=%v, diags=%v", postErr, postAncRes.Diagnostics())
	}
	if gotChild := mustReadBytes(t, sAncAfter, "child.proto"); !bytes.Contains(gotChild, []byte("acme.Shared s = 1;")) {
		t.Fatalf("expected unqualified Shared in child.proto to be qualified as acme.Shared:\n%s", gotChild)
	}
	if gotAncBrack := mustReadBytes(t, sAncAfter, "consumer_anc_brack.proto"); !bytes.Contains(gotAncBrack, []byte("[acme.anc_tag]")) {
		t.Fatalf("expected [anc_tag] on moved ChildOpt to be qualified as [acme.anc_tag]:\n%s", gotAncBrack)
	}
	if gotSubBrack := mustReadBytes(t, sAncAfter, "consumer_sub_brack.proto"); !bytes.Contains(gotSubBrack, []byte("[gamma.v2.v1_tag_on_sub]")) {
		t.Fatalf("expected [v1_tag_on_sub] on SubOpt to be qualified as [gamma.v2.v1_tag_on_sub]:\n%s", gotSubBrack)
	}

	// 3. Proto2 `group` dual-symbol & extension-group rename (`MyGroup` + `mygroup` + `ExtGroup` + `(extgroup)`)!
	grpSrc := []byte(`syntax = "proto2";
package p2;
import "google/protobuf/descriptor.proto";

message Holder {
  optional group MyGroup = 1 {
    optional string label = 1;
  }
  optional MyGroup other = 2;
}

extend google.protobuf.MessageOptions {
  optional group ExtGroup = 50050 {
    optional string tag = 1;
  }
  optional Holder holder_opt = 50051;
}

message Annotated {
  // tag: "untouched"
  option (extgroup) = {
    // tag: "inside_comment"
    tag: "live"
  };
  option (holder_opt) = {
    MyGroup: { label: "cap_text_name" }
  };
}
`)
	wsGrp, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"grp.proto": grpSrc}),
		Files:                  []string{"grp.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(wsGrp): %v", err)
	}
	sGrp := wsGrp.Snapshot()

	myGrpOff := bytes.Index(grpSrc, []byte("group MyGroup")) + len("group ") + 2
	grpPlan, err := sGrp.Rename("grp.proto", myGrpOff, "RenamedGroup")
	if err != nil {
		t.Fatalf("Rename(MyGroup -> RenamedGroup): %v", err)
	}
	sGrp1, _ := sGrp.ApplyRename(grpPlan)
	extGrpOff := bytes.Index(mustReadBytes(t, sGrp1, "grp.proto"), []byte("group ExtGroup")) + len("group ") + 2
	extPlan, err := sGrp1.Rename("grp.proto", extGrpOff, "CustomExtGroup")
	if err != nil {
		t.Fatalf("Rename(ExtGroup -> CustomExtGroup): %v", err)
	}
	sGrp2, _ := sGrp1.ApplyRename(extPlan)
	// Also rename `tag` inside `CustomExtGroup` and verify `// tag: "inside_comment"` is untouched!
	grp2Bytes := mustReadBytes(t, sGrp2, "grp.proto")
	tagOff := bytes.Index(grp2Bytes, []byte("optional string tag")) + len("optional string ") + 1
	tagPlan, err := sGrp2.Rename("grp.proto", tagOff, "note")
	if err != nil {
		t.Fatalf("Rename(tag -> note): %v", err)
	}
	sGrp3, _ := sGrp2.ApplyRename(tagPlan)
	if res, cErr := sGrp3.Compile([]string{"grp.proto"}, DefaultCompileOptions()); cErr != nil || res.HasErrors() {
		t.Fatalf("Compile after group & aggregate field renames failed: err=%v, diags=%v", cErr, res.Diagnostics())
	}
	grp3Bytes := mustReadBytes(t, sGrp3, "grp.proto")
	if !bytes.Contains(grp3Bytes, []byte("option (customextgroup)")) ||
		!bytes.Contains(grp3Bytes, []byte("RenamedGroup: { label: \"cap_text_name\" }")) ||
		!bytes.Contains(grp3Bytes, []byte(`// tag: "inside_comment"`)) ||
		!bytes.Contains(grp3Bytes, []byte(`note: "live"`)) {
		t.Fatalf("unexpected group/comment rename output:\n%s", grp3Bytes)
	}

	// 4. Distinct overlapping edits in normalizeRenamePlan fail closed with ErrRenameConflict!
	if _, err := normalizeRenamePlan("grp.proto", "X", map[string][]TextEdit{
		"grp.proto": {
			{Span: span.Span{Start: 0, End: 4}, NewText: "A"},
			{Span: span.Span{Start: 2, End: 6}, NewText: "B"},
		},
	}); !errors.Is(err, ErrRenameConflict) {
		t.Fatalf("expected ErrRenameConflict on overlapping edits, got %v", err)
	}

	// 5. Unreferenced type/service declarations must refuse scalar type names and language keywords with ErrInvalidName
	// (tested under syntax = "proto3" where naming-style capitalization lints are inactive)!
	unreferencedSrc := []byte(`syntax = "proto3";
package acme.kw;

message UnusedMsg { int32 x = 1; }
enum UnusedEnum { UNUSED_ZERO = 0; }
service UnusedSvc {}
`)
	wsUnused, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"unused.proto": unreferencedSrc}),
		Files:                  []string{"unused.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(wsUnused): %v", err)
	}
	sUnused := wsUnused.Snapshot()
	unusedMsgOff := bytes.Index(unreferencedSrc, []byte("UnusedMsg")) + 2
	unusedEnumOff := bytes.Index(unreferencedSrc, []byte("UnusedEnum")) + 2
	unusedSvcOff := bytes.Index(unreferencedSrc, []byte("UnusedSvc")) + 2
	for _, badType := range []string{"int32", "string", "map", "group", "message", "syntax", "stream", "export", "local"} {
		if _, err := sUnused.Rename("unused.proto", unusedMsgOff, badType); !errors.Is(err, ErrInvalidName) {
			t.Fatalf("Rename(UnusedMsg -> %q) = %v, want ErrInvalidName", badType, err)
		}
		if _, err := sUnused.Rename("unused.proto", unusedEnumOff, badType); !errors.Is(err, ErrInvalidName) {
			t.Fatalf("Rename(UnusedEnum -> %q) = %v, want ErrInvalidName", badType, err)
		}
		if _, err := sUnused.Rename("unused.proto", unusedSvcOff, badType); !errors.Is(err, ErrInvalidName) {
			t.Fatalf("Rename(UnusedSvc -> %q) = %v, want ErrInvalidName", badType, err)
		}
	}
}

func mustReadBytes(t *testing.T, s *Snapshot, path string) []byte {
	t.Helper()
	b, err := s.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	return b
}

func TestRenameRoundTripPreservesCleanCompilationRapid(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		origMsg := rapid.SampledFrom([]string{"Alpha", "Beta", "Item", "Record"}).Draw(rt, "orig")
		newMsg := rapid.SampledFrom([]string{"RenamedAlpha", "UpdatedItem", "CustomerRecord", "Alpha"}).Draw(rt, "new")

		defSrc := fmt.Sprintf("edition = \"2024\";\npackage acme.r;\nexport message %s {\n  string id = 1;\n}\n", origMsg)
		useSrc := fmt.Sprintf("edition = \"2024\";\npackage acme.u;\nimport \"def.proto\";\nexport message Holder {\n  acme.r.%s item = 1;\n}\n", origMsg)

		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"def.proto": []byte(defSrc),
				"use.proto": []byte(useSrc),
			}),
			Files:                  []string{"def.proto", "use.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatalf("New: %v", err)
		}
		snap := ws.Snapshot()
		declOff := bytes.Index([]byte(defSrc), []byte("message "+origMsg)) + len("message ") + 1

		plan, err := snap.Rename("def.proto", declOff, newMsg)
		if err != nil {
			rt.Fatalf("Rename(%s -> %s) failed: %v", origMsg, newMsg, err)
		}
		applied, err := snap.ApplyRename(plan)
		if err != nil {
			rt.Fatalf("ApplyRename failed: %v", err)
		}
		res, err := applied.Compile([]string{"def.proto", "use.proto"}, DefaultCompileOptions())
		if err != nil || res.HasErrors() {
			rt.Fatalf("renamed workspace failed to compile: err=%v, diags=%v", err, res.Diagnostics())
		}
		defFD, ok := res.FileDescriptor("def.proto")
		if !ok || defFD.Messages().ByName(protoreflect.Name(newMsg)) == nil {
			rt.Fatalf("expected renamed message %s in def.proto", newMsg)
		}
	})
}

func TestPrepareRenameTargetKeyedRenameAndProbeCollisionImmunity(t *testing.T) {
	t.Parallel()

	// Declare `PbPrepareRenameProbe` in the exact same scope as `Account` and a
	// proto2 `group MyGroup = 2`: PrepareRename must succeed cleanly without
	// colliding against any synthetic probe identifier!
	defSrc := []byte(`syntax = "proto2";
package acme.v1;

message PbPrepareRenameProbe {}

message Account {
  optional string id = 1;
  optional group MyGroup = 2 {
    optional int32 code = 1;
  }
}
`)
	useSrc := []byte(`syntax = "proto2";
package acme.v2;
import "acme/def.proto";

message Holder {
  optional acme.v1.Account acc = 1;
}
`)
	roSrc := []byte(`syntax = "proto2";
package vendor.ro;
message ReadOnlyMsg {}
`)

	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/def.proto":  defSrc,
			"acme/use.proto":  useSrc,
			"vendor/ro.proto": roSrc,
		}),
		Files:                  []string{"acme/def.proto", "acme/use.proto"},
		ReadOnlyFiles:          []string{"vendor/ro.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()

	accRefOff := bytes.Index(useSrc, []byte("Account acc")) + 2
	prepAcc, err := snap.PrepareRename("acme/use.proto", accRefOff)
	if err != nil {
		t.Fatalf("PrepareRename(Account): %v", err)
	}
	if prepAcc.Placeholder != "Account" || string(useSrc[prepAcc.Span.Start:prepAcc.Span.End]) != "Account" {
		t.Fatalf("PrepareRename(Account) = %+v", prepAcc)
	}

	grpOff := bytes.Index(defSrc, []byte("MyGroup = 2")) + 2
	prepGrp, err := snap.PrepareRename("acme/def.proto", grpOff)
	if err != nil || prepGrp.Placeholder != "MyGroup" {
		t.Fatalf("PrepareRename(MyGroup) = (%+v, %v), want Placeholder=\"MyGroup\"", prepGrp, err)
	}

	pkgOff := bytes.Index(defSrc, []byte("acme.v1")) + 2
	prepPkg, err := snap.PrepareRename("acme/def.proto", pkgOff)
	if err != nil || prepPkg.Placeholder != "acme.v1" || prepPkg.Kind != TargetPackage {
		t.Fatalf("PrepareRename(package acme.v1) = (%+v, %v)", prepPkg, err)
	}

	// Read-only symbol and package preflight checks must return ErrReadOnly!
	roOff := bytes.Index(roSrc, []byte("ReadOnlyMsg")) + 2
	if _, err := snap.PrepareRename("vendor/ro.proto", roOff); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("PrepareRename(read-only symbol) = %v, want ErrReadOnly", err)
	}
	if err := snap.CheckRenameSymbol("vendor.ro.ReadOnlyMsg"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("CheckRenameSymbol(read-only) = %v, want ErrReadOnly", err)
	}
	if err := snap.CheckRenamePackage("vendor.ro"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("CheckRenamePackage(read-only) = %v, want ErrReadOnly", err)
	}
	if err := snap.CheckRenameSymbol("acme.v1.Account"); err != nil {
		t.Fatalf("CheckRenameSymbol(editable) = %v, want nil", err)
	}
	if err := snap.CheckRenamePackage("acme.v1"); err != nil {
		t.Fatalf("CheckRenamePackage(editable) = %v, want nil", err)
	}

	// Target-keyed RenameSymbol and RenamePackage!
	symPlan, err := snap.RenameSymbol("acme.v1.Account", "CustomerAccount")
	if err != nil {
		t.Fatalf("RenameSymbol(acme.v1.Account): %v", err)
	}
	snap2, err := snap.ApplyRename(symPlan)
	if err != nil {
		t.Fatalf("ApplyRename(symPlan): %v", err)
	}
	pkgPlan, err := snap2.RenamePackage("acme.v1", "acme.core.v1")
	if err != nil {
		t.Fatalf("RenamePackage(acme.v1): %v", err)
	}
	snap3, err := snap2.ApplyRename(pkgPlan)
	if err != nil {
		t.Fatalf("ApplyRename(pkgPlan): %v", err)
	}
	res, err := snap3.Compile([]string{"acme/def.proto", "acme/use.proto"}, DefaultCompileOptions())
	if err != nil || res.HasErrors() {
		t.Fatalf("Compile after RenameSymbol+RenamePackage failed: err=%v, diags=%v", err, res.Diagnostics())
	}
}

func BenchmarkSnapshotPrepareAndRenameSymbol(b *testing.B) {
	defSrc := []byte(`edition = "2024";
package acme.v1;

import "google/protobuf/descriptor.proto";

export message Account {
  string id = 1;
}

extend google.protobuf.MessageOptions {
  Account owner = 50001;
}
`)
	useSrc := []byte(`edition = "2024";
package consumer.v1;

import "acme/def.proto";

export message Order {
  option (acme.v1.owner) = { id: "a1" };
  acme.v1.Account buyer = 1;
  repeated acme.v1.Account watchers = 2;
}
`)
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/def.proto": defSrc,
			"acme/use.proto": useSrc,
		}),
		Files:                  []string{"acme/def.proto", "acme/use.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		b.Fatal(err)
	}
	snap := ws.Snapshot()
	off := bytes.Index(useSrc, []byte("Account")) + 2
	if _, err := snap.PrepareRename("acme/use.proto", off); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	for b.Loop() {
		prep, err := snap.PrepareRename("acme/use.proto", off)
		if err != nil {
			b.Fatal(err)
		}
		plan, err := snap.RenameSymbol("acme.v1.Account", "CustomerAccount")
		if err != nil {
			b.Fatal(err)
		}
		runtime.KeepAlive(prep)
		runtime.KeepAlive(plan)
	}
}

func TestRenameGroupDeclAfterTriviaShiftNoFalseSelfCollision(t *testing.T) {
	t.Parallel()

	origSrc := []byte(`syntax = "proto2";
package acme.grp;

message Outer {
  optional group Item = 1 {
    optional string name = 2;
  }
  optional string sibling = 3;
}
`)
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/grp.proto": origSrc,
		}),
		Files:                  []string{"acme/grp.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Warm the exact partial linkCache entry used by planSymbolRename so the
	// shifted snapshot hits linkCache with stale pre-shift Symbol.NameSpans!
	origOff := bytes.Index(origSrc, []byte("Item = 1")) + 1
	if _, err := ws.Snapshot().References("acme/grp.proto", origOff, true); err != nil {
		t.Fatalf("initial References: %v", err)
	}

	// Prepend a trivia comment so every declaration NameSpan shifts while hitting linkCache.
	shiftedSrc := append([]byte("// shifted trivia header\n\n"), origSrc...)
	sShifted, err := ws.Snapshot().Update("acme/grp.proto", shiftedSrc)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	grpOff := bytes.Index(shiftedSrc, []byte("Item = 1")) + 1
	hitsBefore := ws.Stats().LinkHits

	// Case-only rename `Item` -> `ITEM` keeps the lowercased field name `item`
	// (`newGroupFldFull == fldFull`), exercising the self-collision check against
	// cached pre-shift NameSpans.
	plan, err := sShifted.Rename("acme/grp.proto", grpOff, "ITEM")
	if err != nil {
		t.Fatalf("Rename group after trivia shift failed: %v", err)
	}
	if ws.Stats().LinkHits <= hitsBefore {
		t.Fatalf("expected Rename after trivia shift to hit partial linkCache (hitsBefore=%d, now=%d)", hitsBefore, ws.Stats().LinkHits)
	}
	edited, err := ApplyEdits(shiftedSrc, plan.Changes["acme/grp.proto"])
	if err != nil {
		t.Fatalf("ApplyEdits: %v", err)
	}
	if !bytes.Contains(edited, []byte("optional group ITEM = 1")) {
		t.Fatalf("unexpected edited group source:\n%s", string(edited))
	}

	// Renaming to collide with an unrelated sibling field must still return ErrRenameConflict.
	if _, err := sShifted.Rename("acme/grp.proto", grpOff, "Sibling"); !errors.Is(err, ErrRenameConflict) {
		t.Fatalf("expected ErrRenameConflict when group collides with sibling field, got %v", err)
	}
}
