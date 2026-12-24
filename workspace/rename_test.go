package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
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

	type renameRoundTripScenario struct {
		ws          *Workspace
		allPaths    []string
		hasReadOnly bool
		allowLegacy bool
	}

	dagCfg := protogen.DefaultDAGConfig()
	dagCfg.MinFiles = 1
	dagCfg.MaxFiles = 3
	dagCfg.MaxImportsPerFile = 2
	dagCfg.IncludeComments = true
	dagCfg.AST.IncludeComments = true
	dagGen := protogen.SchemaDAGGen(dagCfg)

	dagScenGen := rapid.Custom(func(rt *rapid.T) renameRoundTripScenario {
		dag := dagGen.Draw(rt, "dag")
		leafReadOnly := rapid.Bool().Draw(rt, "leaf_ro")
		allPaths := slices.Clone(dag.EntryPaths)
		editFiles := slices.Clone(dag.EntryPaths)
		var roFiles []string
		if leafReadOnly && len(editFiles) > 1 {
			last := editFiles[len(editFiles)-1]
			editFiles = editFiles[:len(editFiles)-1]
			roFiles = []string{last}
		}
		ws, err := New(Options{
			Resolver:               source.MustNewMap(dag.SourceMap()),
			Files:                  editFiles,
			ReadOnlyFiles:          roFiles,
			IncludeStandardImports: true,
			AllowUnstable:          true,
		})
		if err != nil {
			rt.Fatalf("New(dag): %v", err)
		}
		return renameRoundTripScenario{
			ws:          ws,
			allPaths:    allPaths,
			hasReadOnly: len(roFiles) > 0,
			allowLegacy: false,
		}
	})

	type renameShadowKind uint8
	const (
		renameShadowNone renameShadowKind = iota
		renameShadowNestedMsg
		renameShadowNestedEnum
		renameShadowTopService
	)
	shadowKindGen := rapid.OneOf(
		rapid.Just(renameShadowNone),
		rapid.Just(renameShadowNestedMsg),
		rapid.Just(renameShadowNestedEnum),
		rapid.Just(renameShadowTopService),
	)

	type renameRefStyle uint8
	const (
		renameRefRelative renameRefStyle = iota
		renameRefPkgQualified
		renameRefFullyQualified
	)
	refStyleGen := rapid.OneOf(
		rapid.Just(renameRefRelative),
		rapid.Just(renameRefPkgQualified),
		rapid.Just(renameRefFullyQualified),
	)

	formatTypeRef := func(fromPkg, targetPkg, sym string, style renameRefStyle) string {
		if style == renameRefFullyQualified {
			return "." + targetPkg + "." + sym
		}
		if fromPkg == targetPkg {
			if style == renameRefRelative {
				return sym
			}
			return targetPkg + "." + sym
		}
		if style == renameRefRelative {
			if strings.HasPrefix(fromPkg, targetPkg+".") {
				return sym
			}
			if dot := strings.IndexByte(targetPkg, '.'); dot > 0 {
				prefix := targetPkg[:dot]
				if fromPkg == prefix || strings.HasPrefix(fromPkg, prefix+".") {
					return targetPkg[dot+1:] + "." + sym
				}
			}
		}
		return targetPkg + "." + sym
	}

	shadowOptionScenGen := rapid.Custom(func(rt *rapid.T) renameRoundTripScenario {
		includeGlobal := rapid.Bool().Draw(rt, "include_global")
		callerReadOnly := rapid.Bool().Draw(rt, "caller_read_only")
		pkgA := rapid.SampledFrom([]string{"acme", "acme.v1", "other"}).Draw(rt, "pkg_a")
		pkgB := rapid.SampledFrom([]string{"acme.v2", "acme.common", "vendor.v1"}).Draw(rt, "pkg_b")
		pkgC := rapid.SampledFrom([]string{"app", "acme", "acme.v1", "acme.sub"}).Draw(rt, "pkg_c")
		shadowKind := shadowKindGen.Draw(rt, "shadow_kind")
		shadowName := rapid.SampledFrom([]string{"beta", "gamma", "other", "common", "v2", "v3", "Global"}).Draw(rt, "shadow_name")
		refStyleA := refStyleGen.Draw(rt, "ref_style_a")
		refStyleB := refStyleGen.Draw(rt, "ref_style_b")
		tagBracketFull := rapid.Bool().Draw(rt, "tag_bracket_full")

		globalSrc := "syntax = \"proto2\";\nmessage Global {\n  optional string gid = 1;\n  message Sub { optional string sid = 1; }\n}\n"
		depASrc := fmt.Sprintf("syntax = \"proto2\";\npackage %s;\nimport \"google/protobuf/descriptor.proto\";\nmessage Account { optional string id = 1; }\nmessage Box { extensions 100 to 200; }\nextend google.protobuf.MessageOptions { optional Box box_opt = 50001; }\n", pkgA)
		depBSrc := fmt.Sprintf("syntax = \"proto2\";\npackage %s;\nimport \"dep_a.proto\";\nmessage Shared { optional string code = 1; }\nextend .%s.Box { optional string tag = 100; }\n", pkgB, pkgA)

		buildCaller := func(withShadow renameShadowKind) string {
			var b strings.Builder
			b.WriteString("syntax = \"proto2\";\npackage " + pkgC + ";\n")
			if includeGlobal {
				b.WriteString("import \"global.proto\";\n")
			}
			b.WriteString("import \"dep_a.proto\";\nimport \"dep_b.proto\";\n")
			if withShadow == renameShadowTopService {
				b.WriteString("service " + shadowName + " {}\n")
			}
			tagRef := pkgB + ".tag"
			if !tagBracketFull && strings.HasPrefix(pkgA, "acme") && strings.HasPrefix(pkgB, "acme.") {
				tagRef = strings.TrimPrefix(pkgB, "acme.") + ".tag"
			}
			optRef := formatTypeRef(pkgC, pkgA, "box_opt", refStyleA)
			b.WriteString("message Holder {\n")
			b.WriteString("  option (" + optRef + ") = { [" + tagRef + "]: \"v\" };\n")
			switch withShadow {
			case renameShadowNestedMsg:
				b.WriteString("  message " + shadowName + " { optional int32 z = 1; }\n")
			case renameShadowNestedEnum:
				b.WriteString("  enum " + shadowName + " { Z_VAL = 0; }\n")
			}
			b.WriteString("  optional " + formatTypeRef(pkgC, pkgA, "Account", refStyleA) + " acc = 1;\n")
			b.WriteString("  optional " + formatTypeRef(pkgC, pkgB, "Shared", refStyleB) + " sh = 2;\n")
			if includeGlobal {
				b.WriteString("  optional Global.Sub gsub = 3;\n")
			}
			b.WriteString("}\n")
			if includeGlobal {
				b.WriteString("service ApiSvc {\n  rpc Call(Global) returns (" + formatTypeRef(pkgC, pkgA, "Account", refStyleA) + ");\n}\n")
			}
			return b.String()
		}

		allPaths := []string{"dep_a.proto", "dep_b.proto", "caller.proto"}
		if includeGlobal {
			allPaths = append([]string{"global.proto"}, allPaths...)
		}
		editFiles := []string{"dep_a.proto", "dep_b.proto"}
		if includeGlobal {
			editFiles = append([]string{"global.proto"}, editFiles...)
		}
		var roFiles []string
		if callerReadOnly {
			roFiles = []string{"caller.proto"}
		} else {
			editFiles = append(editFiles, "caller.proto")
		}

		makeWS := func(cSrc string) *Workspace {
			rt.Helper()
			m := map[string][]byte{
				"dep_a.proto":  []byte(depASrc),
				"dep_b.proto":  []byte(depBSrc),
				"caller.proto": []byte(cSrc),
			}
			if includeGlobal {
				m["global.proto"] = []byte(globalSrc)
			}
			ws, err := New(Options{
				Resolver:               source.MustNewMap(m),
				Files:                  editFiles,
				ReadOnlyFiles:          roFiles,
				IncludeStandardImports: true,
			})
			if err != nil {
				rt.Fatalf("New(shadow): %v", err)
			}
			return ws
		}

		callerSrc := buildCaller(shadowKind)
		ws := makeWS(callerSrc)
		if preRes, err := ws.Snapshot().Compile(allPaths, DefaultCompileOptions()); err != nil || preRes.HasErrors() {
			callerSrc = buildCaller(renameShadowNone)
			ws = makeWS(callerSrc)
		}
		return renameRoundTripScenario{
			ws:          ws,
			allPaths:    allPaths,
			hasReadOnly: callerReadOnly,
			allowLegacy: true,
		}
	})

	scenGen := rapid.OneOf(dagScenGen, shadowOptionScenGen)

	rapid.Check(t, func(rt *rapid.T) {
		scen := scenGen.Draw(rt, "scenario")
		curSnap := scen.ws.Snapshot()

		if preRes, err := curSnap.Compile(scen.allPaths, DefaultCompileOptions()); err != nil || preRes.HasErrors() {
			rt.Fatalf("clean baseline failed to compile: err=%v diags=%v", err, preRes.Diagnostics())
		}

		assertAllowedRenameErr := func(stepT *rapid.T, opDesc string, err error) {
			stepT.Helper()
			if scen.hasReadOnly {
				if !errors.Is(err, ErrReadOnly) && !errors.Is(err, ErrRenameConflict) {
					stepT.Fatalf("unexpected %s error (hasReadOnly=true): %v", opDesc, err)
				}
				return
			}
			if !errors.Is(err, ErrRenameConflict) {
				stepT.Fatalf("unexpected %s error (hasReadOnly=false): %v", opDesc, err)
			}
		}

		applyAndVerifyClean := func(stepT *rapid.T, base *Snapshot, plan *RenamePlan, opDesc string) *Snapshot {
			stepT.Helper()
			for changedPath := range plan.Changes {
				if base.IsReadOnly(changedPath) {
					stepT.Fatalf("%s modified read-only file %s: %+v", opDesc, changedPath, plan.Changes)
				}
			}
			applied, aErr := base.ApplyRename(plan)
			if aErr != nil {
				stepT.Fatalf("ApplyRename(%s) failed: %v", opDesc, aErr)
			}
			postRes, cErr := applied.Compile(scen.allPaths, DefaultCompileOptions())
			if cErr != nil || postRes.HasErrors() {
				var diags any
				if postRes != nil {
					diags = postRes.Diagnostics()
				}
				stepT.Fatalf("post-%s failed to compile: err=%v diags=%v\nchanges=%+v",
					opDesc, cErr, diags, plan.Changes)
			}
			return applied
		}

		protogen.RepeatActions(rt, nil, map[string]func(*rapid.T){
			"rename_symbol": func(stepT *rapid.T) {
				allSyms, sErr := curSnap.WorkspaceSymbols("")
				if sErr != nil {
					stepT.Fatalf("WorkspaceSymbols: %v", sErr)
				}
				editable := make([]WorkspaceSymbol, 0, len(allSyms))
				for _, sym := range allSyms {
					if !curSnap.IsReadOnly(sym.File) && sym.SelectionSpan.Len() > 0 {
						editable = append(editable, sym)
					}
				}
				if len(editable) == 0 {
					stepT.Skip("no editable symbols")
				}

				symFrac := protogen.FracGen().Draw(stepT, "sym_frac")
				newSymFrac := protogen.FracGen().Draw(stepT, "new_sym_frac")
				roundTripBack := rapid.Bool().Draw(stepT, "round_trip_back")

				target := editable[protogen.ScaleFrac(symFrac, len(editable))]

				prep, prepErr := curSnap.PrepareRename(target.File, target.SelectionSpan.Start)
				if prepErr != nil {
					assertAllowedRenameErr(stepT, fmt.Sprintf("PrepareRename(%s)", target.FullName), prepErr)
					return
				}

				origName := prep.Placeholder
				isTitleDecl := len(origName) > 0 && origName[0] >= 'A' && origName[0] <= 'Z' &&
					target.Kind != compile.SymbolEnumValue

				var candidates []string
				switch {
				case target.Kind == compile.SymbolEnumValue:
					candidates = []string{origName, "RENAMED_ALPHA_ITEM", "RENAMED_BETA_CONST", "CUSTOM_ENUM_ENTRY"}
				case isTitleDecl:
					candidates = []string{origName, "RenamedEntityAlpha", "RenamedNodeBeta", "CustomerItem", "Global"}
					if scen.allowLegacy {
						candidates = append(candidates, "other", "beta")
					}
				default:
					candidates = []string{origName, "renamed_field_alpha", "renamed_item_beta", "custom_slot", "other"}
				}
				newSym := candidates[protogen.ScaleFrac(newSymFrac, len(candidates))]

				opDesc := fmt.Sprintf("Rename(%s -> %s)", target.FullName, newSym)
				plan, rErr := curSnap.Rename(target.File, target.SelectionSpan.Start, newSym)
				if rErr != nil {
					assertAllowedRenameErr(stepT, opDesc, rErr)
					return
				}
				nextSnap := applyAndVerifyClean(stepT, curSnap, plan, opDesc)

				if roundTripBack && newSym != origName {
					renamedFull := descriptor.JoinFullName(target.FullName.Parent(), newSym)
					backDesc := fmt.Sprintf("RenameSymbol(%s -> %s)", renamedFull, origName)
					backPlan, bErr := nextSnap.RenameSymbol(renamedFull, origName)
					if bErr != nil {
						assertAllowedRenameErr(stepT, backDesc, bErr)
						curSnap = nextSnap
						return
					}
					curSnap = applyAndVerifyClean(stepT, nextSnap, backPlan, backDesc)
					return
				}
				curSnap = nextSnap
			},

			"rename_package": func(stepT *rapid.T) {
				type editablePkgTarget struct {
					name protoreflect.FullName
					file string
					off  int
				}
				var editablePkgs []editablePkgTarget
				var seenPkgs []protoreflect.FullName
				for _, fp := range curSnap.Files() {
					if curSnap.IsReadOnly(fp) {
						continue
					}
					pkgs, pErr := curSnap.effectivePackages(fp)
					if pErr != nil {
						continue
					}
					for _, pv := range pkgs {
						if pv.HasName && pv.Name != "" && !slices.Contains(seenPkgs, pv.Name) {
							seenPkgs = append(seenPkgs, pv.Name)
							editablePkgs = append(editablePkgs, editablePkgTarget{
								name: pv.Name,
								file: fp,
								off:  pv.NameSpan.Start,
							})
						}
					}
				}
				if len(editablePkgs) == 0 {
					stepT.Skip("no editable packages")
				}

				pkgFrac := protogen.FracGen().Draw(stepT, "pkg_frac")
				newPkgFrac := protogen.FracGen().Draw(stepT, "new_pkg_frac")
				pkgNames := []string{
					"acme.v3", "beta.v1", "gamma.v2", "acme.other", "acme.v1.common", "acme.sub", "moved",
				}
				if scen.allowLegacy {
					pkgNames = append(pkgNames, "acme.Global")
				}
				newPkg := pkgNames[protogen.ScaleFrac(newPkgFrac, len(pkgNames))]
				picked := editablePkgs[protogen.ScaleFrac(pkgFrac, len(editablePkgs))]
				oldPkg := picked.name

				_, prepErr := curSnap.PrepareRename(picked.file, picked.off)
				_, probeErr := curSnap.RenamePackage(oldPkg, "moved_probe_pkg")
				if errors.Is(prepErr, ErrReadOnly) != errors.Is(probeErr, ErrReadOnly) {
					stepT.Fatalf("PrepareRename(%s:%d) ErrReadOnly=%v != RenamePackage(%s -> moved_probe_pkg) ErrReadOnly=%v",
						picked.file, picked.off, prepErr, oldPkg, probeErr)
				}
				if prepErr != nil {
					assertAllowedRenameErr(stepT, fmt.Sprintf("PrepareRename(%s)", oldPkg), prepErr)
				}

				opDesc := fmt.Sprintf("RenamePackage(%s -> %s)", oldPkg, newPkg)
				plan, rErr := curSnap.RenamePackage(oldPkg, newPkg)
				if rErr != nil {
					assertAllowedRenameErr(stepT, opDesc, rErr)
					return
				}
				if prepErr != nil {
					stepT.Fatalf("RenamePackage(%s -> %s) succeeded after PrepareRename failed with %v",
						oldPkg, newPkg, prepErr)
				}
				curSnap = applyAndVerifyClean(stepT, curSnap, plan, opDesc)
			},
		})

		rtSymFrac := protogen.FracGen().Draw(rt, "rt_sym_frac")
		rtPkgFrac := protogen.FracGen().Draw(rt, "rt_pkg_frac")

		readSnapBytes := func(checkT *rapid.T, snap *Snapshot, p string) []byte {
			checkT.Helper()
			b, err := snap.ReadFile(p)
			if err != nil {
				checkT.Fatalf("ReadFile(%s): %v", p, err)
			}
			return b
		}

		origFiles := make(map[string][]byte, len(scen.allPaths))
		for _, p := range scen.allPaths {
			origFiles[p] = readSnapBytes(rt, curSnap, p)
		}
		baseRes, baseErr := curSnap.Compile(scen.allPaths, DefaultCompileOptions())
		if baseErr != nil || baseRes.HasErrors() {
			rt.Fatalf("post-actions baseline failed to compile: err=%v diags=%v", baseErr, baseRes.Diagnostics())
		}
		noSCIOpts := CompileOptions{
			IncludeImports:      true,
			IncludeSourceInfo:   false,
			RetainSourceOptions: true,
		}
		baseNoSCI, baseNoSCIErr := curSnap.Compile(scen.allPaths, noSCIOpts)
		if baseNoSCIErr != nil || baseNoSCI.HasErrors() {
			rt.Fatalf("post-actions no-SCI baseline failed to compile: err=%v", baseNoSCIErr)
		}

		// 1. Mandatory non-vacuous symbol rename + exact byte-for-byte reverse round-trip.
		type symSpanKey struct {
			file string
			sp   span.Span
		}
		type renamableSymCandidate struct {
			sym            WorkspaceSymbol
			prep           *RenameTarget
			isGroup        bool
			uniqueRefSpans int
		}

		allSyms, sErr := curSnap.WorkspaceSymbols("")
		if sErr != nil {
			rt.Fatalf("WorkspaceSymbols: %v", sErr)
		}
		seenDeclSpans := make(map[symSpanKey]bool, len(allSyms))
		var directRefSyms []renamableSymCandidate
		var anyRefSyms []renamableSymCandidate
		var allRenamableSyms []renamableSymCandidate
		for _, sym := range allSyms {
			if curSnap.IsReadOnly(sym.File) || sym.SelectionSpan.Len() == 0 {
				continue
			}
			dk := symSpanKey{file: sym.File, sp: sym.SelectionSpan}
			if seenDeclSpans[dk] {
				continue
			}
			seenDeclSpans[dk] = true

			prep, prepErr := curSnap.PrepareRename(sym.File, sym.SelectionSpan.Start)
			if prepErr != nil {
				assertAllowedRenameErr(rt, fmt.Sprintf("PrepareRename(%s)", sym.FullName), prepErr)
				continue
			}
			refs, refErr := curSnap.References(sym.File, sym.SelectionSpan.Start, false)
			if refErr != nil {
				rt.Fatalf("References(%s): %v", sym.FullName, refErr)
			}
			_, _, isGroup := curSnap.resolveGroupDualNames(prep.Symbol)
			refSpanSet := make(map[symSpanKey]bool, len(refs))
			hasDirectNonGroupRef := false
			for _, loc := range refs {
				rk := symSpanKey{file: loc.File, sp: loc.NameSpan}
				if rk.file != sym.File || rk.sp != prep.Span {
					refSpanSet[rk] = true
				}
				if !isGroup && loc.NameSpan.End == loc.Span.End {
					hasDirectNonGroupRef = true
				}
			}
			cand := renamableSymCandidate{
				sym:            sym,
				prep:           prep,
				isGroup:        isGroup,
				uniqueRefSpans: len(refSpanSet),
			}
			allRenamableSyms = append(allRenamableSyms, cand)
			if len(refSpanSet) > 0 {
				anyRefSyms = append(anyRefSyms, cand)
			}
			if hasDirectNonGroupRef {
				directRefSyms = append(directRefSyms, cand)
			}
		}
		if len(allRenamableSyms) == 0 {
			rt.Fatalf("expected at least one renameable editable symbol")
		}
		symPool := allRenamableSyms
		if len(directRefSyms) > 0 {
			symPool = directRefSyms
		} else if len(anyRefSyms) > 0 {
			symPool = anyRefSyms
		}
		chosenSym := symPool[protogen.ScaleFrac(rtSymFrac, len(symPool))]
		origSymName := chosenSym.prep.Placeholder

		var freshSymName string
		switch {
		case chosenSym.sym.Kind == compile.SymbolEnumValue:
			freshSymName = strings.TrimRight(strings.ToUpper(origSymName), "_") + "_ZZRT"
		case chosenSym.isGroup ||
			chosenSym.sym.Kind == compile.SymbolMessage ||
			chosenSym.sym.Kind == compile.SymbolEnum ||
			chosenSym.sym.Kind == compile.SymbolService ||
			chosenSym.sym.Kind == compile.SymbolMethod:
			cleanOrig := strings.ReplaceAll(origSymName, "_", "")
			freshSymName = "Zzrt" + strings.ToUpper(cleanOrig[:1]) + cleanOrig[1:]
		default:
			freshSymName = strings.TrimRight(strings.ToLower(origSymName), "_") + "_zzrt"
		}

		fwdSymDesc := fmt.Sprintf("mandatory Rename(%s -> %s)", chosenSym.sym.FullName, freshSymName)
		fwdSymPlan, rSymErr := curSnap.Rename(chosenSym.sym.File, chosenSym.sym.SelectionSpan.Start, freshSymName)
		if rSymErr != nil {
			rt.Fatalf("%s failed: %v", fwdSymDesc, rSymErr)
		}
		totalSymEdits := 0
		for _, edits := range fwdSymPlan.Changes {
			totalSymEdits += len(edits)
		}
		if len(fwdSymPlan.Changes) == 0 || totalSymEdits < 1+chosenSym.uniqueRefSpans {
			rt.Fatalf("%s produced %d edits across %d files, want at least %d",
				fwdSymDesc, totalSymEdits, len(fwdSymPlan.Changes), 1+chosenSym.uniqueRefSpans)
		}
		midSymSnap := applyAndVerifyClean(rt, curSnap, fwdSymPlan, fwdSymDesc)
		if midSymRes, mErr := midSymSnap.Compile(scen.allPaths, DefaultCompileOptions()); mErr != nil || len(midSymRes.Diagnostics()) != len(baseRes.Diagnostics()) {
			rt.Fatalf("post-%s diagnostic count mismatch: err=%v got=%v wantCount=%d",
				fwdSymDesc, mErr, midSymRes.Diagnostics(), len(baseRes.Diagnostics()))
		}

		renamedFull := descriptor.JoinFullName(chosenSym.prep.Symbol.Parent, freshSymName)
		backSymDesc := fmt.Sprintf("mandatory reverse RenameSymbol(%s -> %s)", renamedFull, origSymName)
		backSymPlan, bSymErr := midSymSnap.RenameSymbol(renamedFull, origSymName)
		if bSymErr != nil {
			rt.Fatalf("%s failed: %v", backSymDesc, bSymErr)
		}
		if len(backSymPlan.Changes) == 0 {
			rt.Fatalf("%s produced empty plan", backSymDesc)
		}
		restoredSymSnap := applyAndVerifyClean(rt, midSymSnap, backSymPlan, backSymDesc)
		for _, p := range scen.allPaths {
			gotBytes := readSnapBytes(rt, restoredSymSnap, p)
			if !bytes.Equal(gotBytes, origFiles[p]) {
				rt.Fatalf("%s did not restore %s byte-for-byte:\ngot:\n%s\nwant:\n%s",
					backSymDesc, p, gotBytes, origFiles[p])
			}
		}

		// 2. Mandatory non-vacuous package rename + reverse round-trip.
		var renamablePkgs []protoreflect.FullName
		for _, fp := range curSnap.Files() {
			if curSnap.IsReadOnly(fp) {
				continue
			}
			pkgs, pErr := curSnap.effectivePackages(fp)
			if pErr != nil {
				continue
			}
			for _, pv := range pkgs {
				if !pv.HasName || pv.Name == "" || slices.Contains(renamablePkgs, pv.Name) {
					continue
				}
				if _, prepErr := curSnap.PrepareRename(fp, pv.NameSpan.Start); prepErr == nil {
					renamablePkgs = append(renamablePkgs, pv.Name)
				} else {
					assertAllowedRenameErr(rt, fmt.Sprintf("PrepareRename(%s)", pv.Name), prepErr)
				}
			}
		}
		if !scen.hasReadOnly && len(renamablePkgs) == 0 {
			rt.Fatalf("expected at least one renameable package when hasReadOnly=false")
		}
		if len(renamablePkgs) > 0 {
			oldPkg := renamablePkgs[protogen.ScaleFrac(rtPkgFrac, len(renamablePkgs))]
			freshPkg := "zzrt.zz" + strings.ToLower(strings.NewReplacer(".", "", "_", "").Replace(string(oldPkg)))

			runPkgRoundTrip := func(base *Snapshot) *Snapshot {
				rt.Helper()
				fwdDesc := fmt.Sprintf("mandatory RenamePackage(%s -> %s)", oldPkg, freshPkg)
				fwdPlan, fErr := base.RenamePackage(oldPkg, freshPkg)
				if fErr != nil {
					rt.Fatalf("%s failed: %v", fwdDesc, fErr)
				}
				if len(fwdPlan.Changes) == 0 {
					rt.Fatalf("%s produced empty plan", fwdDesc)
				}
				mid := applyAndVerifyClean(rt, base, fwdPlan, fwdDesc)

				backDesc := fmt.Sprintf("mandatory reverse RenamePackage(%s -> %s)", freshPkg, oldPkg)
				backPlan, bErr := mid.RenamePackage(protoreflect.FullName(freshPkg), string(oldPkg))
				if bErr != nil {
					rt.Fatalf("%s failed: %v", backDesc, bErr)
				}
				if len(backPlan.Changes) == 0 {
					rt.Fatalf("%s produced empty plan", backDesc)
				}
				return applyAndVerifyClean(rt, mid, backPlan, backDesc)
			}

			revPkgSnap := runPkgRoundTrip(curSnap)
			revNoSCI, revNoSCIErr := revPkgSnap.Compile(scen.allPaths, noSCIOpts)
			if revNoSCIErr != nil || !proto.Equal(revNoSCI.DescriptorSet(), baseNoSCI.DescriptorSet()) {
				rt.Fatalf("package round-trip %s -> %s -> %s mutated DescriptorSet: err=%v",
					oldPkg, freshPkg, oldPkg, revNoSCIErr)
			}

			trip1Exact := true
			revFiles := make(map[string][]byte, len(scen.allPaths))
			for _, p := range scen.allPaths {
				revFiles[p] = readSnapBytes(rt, revPkgSnap, p)
				if !bytes.Equal(revFiles[p], origFiles[p]) {
					trip1Exact = false
					if !scen.allowLegacy {
						rt.Fatalf("package round-trip %s -> %s -> %s did not restore %s byte-for-byte:\ngot:\n%s\nwant:\n%s",
							oldPkg, freshPkg, oldPkg, p, revFiles[p], origFiles[p])
					}
				}
			}
			if !trip1Exact {
				revPkgSnap2 := runPkgRoundTrip(revPkgSnap)
				for _, p := range scen.allPaths {
					gotBytes := readSnapBytes(rt, revPkgSnap2, p)
					if !bytes.Equal(gotBytes, revFiles[p]) {
						rt.Fatalf("canonicalized package round-trip %s -> %s -> %s did not restore %s byte-for-byte:\ngot:\n%s\nwant:\n%s",
							oldPkg, freshPkg, oldPkg, p, gotBytes, revFiles[p])
					}
				}
			}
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

	// Sibling C++-scoped enum value collision: Rename, PrepareRename, References, and DocumentHighlights
	// on SecondEnum.SHARED_VAL must leave FirstEnum.SHARED_VAL untouched and never trip false ErrReadOnly
	// on an unimported ReadOnlyFiles / prebuilt Descriptors sibling enum in the same package.
	roEnumSrc := []byte("syntax = \"proto2\";\npackage acme.v1;\nenum RoEnum { SHARED_VAL = 1; }\nmessage RoHolder { optional RoEnum r = 1 [default = SHARED_VAL]; }\n")
	roWS, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{"acme/ro.proto": roEnumSrc}),
		Files:    []string{"acme/ro.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	roRes, err := roWS.Snapshot().Compile([]string{"acme/ro.proto"}, CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sibSrc := []byte("syntax = \"proto2\";\npackage acme.v1;\nenum FirstEnum { SHARED_VAL = 1; }\nenum SecondEnum { SHARED_VAL = 7; }\nmessage Holder {\n  optional FirstEnum first = 1 [default = SHARED_VAL];\n  optional SecondEnum second = 2 [default = SHARED_VAL];\n}\n")
	for _, usePrebuilt := range []bool{false, true} {
		opts := Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/ro.proto":  roEnumSrc,
				"acme/sib.proto": sibSrc,
			}),
			Files: []string{"acme/sib.proto"},
		}
		if usePrebuilt {
			opts.Resolver = source.MustNewMap(map[string][]byte{"acme/sib.proto": sibSrc})
			opts.Descriptors = roRes.Set()
		} else {
			opts.ReadOnlyFiles = []string{"acme/ro.proto"}
		}
		wsSib, err := New(opts)
		if err != nil {
			t.Fatal(err)
		}
		snapSib := wsSib.Snapshot()
		secOff := bytes.Index(sibSrc, []byte("SecondEnum { SHARED_VAL")) + len("SecondEnum { ") + 2
		if _, pErr := snapSib.PrepareRename("acme/sib.proto", secOff); pErr != nil {
			t.Fatalf("PrepareRename(SecondEnum.SHARED_VAL, prebuilt=%v) = %v", usePrebuilt, pErr)
		}
		hls, hErr := snapSib.DocumentHighlights("acme/sib.proto", secOff)
		if hErr != nil || len(hls) != 2 {
			t.Fatalf("DocumentHighlights(SecondEnum.SHARED_VAL, prebuilt=%v) = %+v (err=%v), want 2 highlights (decl + second default)", usePrebuilt, hls, hErr)
		}
		sibPlan, rErr := snapSib.Rename("acme/sib.proto", secOff, "SECOND_VAL")
		if rErr != nil {
			t.Fatalf("Rename(SecondEnum.SHARED_VAL -> SECOND_VAL, prebuilt=%v) = %v", usePrebuilt, rErr)
		}
		sibEdited, aErr := ApplyEdits(sibSrc, sibPlan.Changes["acme/sib.proto"])
		if aErr != nil {
			t.Fatal(aErr)
		}
		wantSib := "syntax = \"proto2\";\npackage acme.v1;\nenum FirstEnum { SHARED_VAL = 1; }\nenum SecondEnum { SECOND_VAL = 7; }\nmessage Holder {\n  optional FirstEnum first = 1 [default = SHARED_VAL];\n  optional SecondEnum second = 2 [default = SECOND_VAL];\n}\n"
		if string(sibEdited) != wantSib {
			t.Fatalf("patched sibling enum rename (prebuilt=%v) =\n%s\nwant:\n%s", usePrebuilt, sibEdited, wantSib)
		}
	}

	// Cross-kind collision (`message Foo` vs `enum MyEnum { Foo = 1; }`): renaming `MyEnum.Foo` must not rewrite
	// `optional Foo` or `optional Foo.Nested`, and renaming `message Foo` must not rewrite `[default = Foo]`.
	crossKindSrc := []byte("syntax = \"proto2\";\npackage acme.v1;\nmessage Foo { message Nested {} }\nenum MyEnum { Foo = 1; }\nmessage Holder {\n  optional Foo top = 1;\n  optional Foo.Nested nested = 2;\n  optional MyEnum e = 3 [default = Foo];\n}\n")
	wsCK, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{"acme/ck.proto": crossKindSrc}),
		Files:    []string{"acme/ck.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	snapCK := wsCK.Snapshot()
	evFooOff := bytes.Index(crossKindSrc, []byte("MyEnum { Foo")) + len("MyEnum { ") + 1
	evPlan, err := snapCK.Rename("acme/ck.proto", evFooOff, "BAR_VAL")
	if err != nil {
		t.Fatalf("Rename(MyEnum.Foo -> BAR_VAL): %v", err)
	}
	evPatched, err := ApplyEdits(crossKindSrc, evPlan.Changes["acme/ck.proto"])
	if err != nil {
		t.Fatal(err)
	}
	wantEVPatched := "syntax = \"proto2\";\npackage acme.v1;\nmessage Foo { message Nested {} }\nenum MyEnum { BAR_VAL = 1; }\nmessage Holder {\n  optional Foo top = 1;\n  optional Foo.Nested nested = 2;\n  optional MyEnum e = 3 [default = BAR_VAL];\n}\n"
	if string(evPatched) != wantEVPatched {
		t.Fatalf("patched cross-kind enum value rename =\n%s\nwant:\n%s", evPatched, wantEVPatched)
	}
	msgFooOff := bytes.Index(crossKindSrc, []byte("message Foo")) + len("message ") + 1
	msgPlan, err := snapCK.Rename("acme/ck.proto", msgFooOff, "RenamedFoo")
	if err != nil {
		t.Fatalf("Rename(message Foo -> RenamedFoo): %v", err)
	}
	msgPatched, err := ApplyEdits(crossKindSrc, msgPlan.Changes["acme/ck.proto"])
	if err != nil {
		t.Fatal(err)
	}
	wantMsgPatched := "syntax = \"proto2\";\npackage acme.v1;\nmessage RenamedFoo { message Nested {} }\nenum MyEnum { Foo = 1; }\nmessage Holder {\n  optional RenamedFoo top = 1;\n  optional RenamedFoo.Nested nested = 2;\n  optional MyEnum e = 3 [default = Foo];\n}\n"
	if string(msgPatched) != wantMsgPatched {
		t.Fatalf("patched cross-kind message rename =\n%s\nwant:\n%s", msgPatched, wantMsgPatched)
	}

	// Prebuilt `import option` (`RETENTION_SOURCE`) enum value reference MUST return ErrReadOnly,
	// whereas overlaying `SecondEnum { SHARED_VAL = 7; }` on an imported file where prebuilt only referenced `FirstEnum.SHARED_VAL` must NOT.
	optDefSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nexport enum OptMode { OPT_MODE_UNSPECIFIED = 0; OPT_MODE_FAST = 1; }\nextend google.protobuf.MessageOptions {\n  OptMode mode_opt = 50001 [retention = RETENTION_SOURCE];\n}\nexport enum SibA { SHARED_OPT = 0; }\nexport enum SibB { OTHER_OPT = 0; }\n")
	preConsumerSrc := []byte("edition = \"2024\";\npackage acme.app;\nimport option \"acme/opt.proto\";\nexport message Svc {\n  option (acme.v1.mode_opt) = OPT_MODE_FAST;\n}\n")
	wsPreBuild, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/opt.proto":      optDefSrc,
			"acme/consumer.proto": preConsumerSrc,
		}),
		Files:                  []string{"acme/opt.proto", "acme/consumer.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	preOptRes, err := wsPreBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{IncludeImports: false, RetainSourceOptions: false})
	if err != nil {
		t.Fatal(err)
	}
	var consumerRefs []protoreflect.FullName
	if cf, ok := preOptRes.Set().FileByPath("acme/consumer.proto"); ok {
		consumerRefs = cf.ReferencedSymbols()
	}
	strippedPreSet, err := descriptor.BuildFileDescriptorSet(preOptRes.DescriptorSet(), descriptor.BuildOptions{
		Annotations: map[string]*descriptor.SourceAnnotations{
			"acme/consumer.proto": {ReferencedSymbols: consumerRefs},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	overlaidOptSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nexport enum OptMode { OPT_MODE_UNSPECIFIED = 0; OPT_MODE_FAST = 1; }\nextend google.protobuf.MessageOptions {\n  OptMode mode_opt = 50001 [retention = RETENTION_SOURCE];\n}\nexport enum SibA { SHARED_OPT = 0; }\nexport enum SibB { OTHER_OPT = 0; OPT_MODE_FAST = 2; }\n")
	for _, preSet := range []*descriptor.Set{preOptRes.Set(), strippedPreSet} {
		wsOptCheck, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/opt.proto": overlaidOptSrc}),
			Files:                  []string{"acme/opt.proto"},
			Descriptors:            preSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		snapOptCheck := wsOptCheck.Snapshot()
		optFastOff := bytes.Index(overlaidOptSrc, []byte("OPT_MODE_FAST = 1")) + 2
		if _, err := snapOptCheck.PrepareRename("acme/opt.proto", optFastOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("expected ErrReadOnly for RETENTION_SOURCE `import option` enum value in prebuilt Descriptors, got %v", err)
		}
		sibBFastOff := bytes.Index(overlaidOptSrc, []byte("OPT_MODE_FAST = 2")) + 2
		if _, err := snapOptCheck.PrepareRename("acme/opt.proto", sibBFastOff); err != nil {
			t.Fatalf("unexpected PrepareRename error on overlaid SibB.OPT_MODE_FAST: %v", err)
		}
	}

	// Proto2 group vs unimported ReadOnlyFiles enum value (`Outer.Grp`) and same-file `Grp`/`grp` enum values,
	// plus prebuilt `google.protobuf.Any` `type_url` vs editable `service Foo`.
	grpColSrc := []byte("syntax = \"proto2\";\npackage acme.v1;\nmessage Outer {\n  optional group Grp = 1 { optional int32 x = 1; }\n  enum LocalEnum { Grp = 1; grp = 2; }\n  optional LocalEnum e1 = 2 [default = Grp];\n  optional LocalEnum e2 = 3 [default = grp];\n}\n")
	roGrpEnumSrc := []byte("syntax = \"proto2\";\npackage acme.v1;\nmessage Outer {\n  enum RoEnum { Grp = 1; }\n  optional RoEnum e = 1 [default = Grp];\n}\n")
	wsGrpCol, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/grp_col.proto": grpColSrc,
			"acme/ro_grp.proto":  roGrpEnumSrc,
		}),
		Files:         []string{"acme/grp_col.proto"},
		ReadOnlyFiles: []string{"acme/ro_grp.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	grpColOff := bytes.Index(grpColSrc, []byte("group Grp")) + len("group ") + 1
	grpColPlan, err := wsGrpCol.Snapshot().Rename("acme/grp_col.proto", grpColOff, "RenamedGrp")
	if err != nil {
		t.Fatalf("Rename(group Grp -> RenamedGrp with colliding enum values): %v", err)
	}
	grpColPatched, err := ApplyEdits(grpColSrc, grpColPlan.Changes["acme/grp_col.proto"])
	if err != nil {
		t.Fatal(err)
	}
	wantGrpCol := "syntax = \"proto2\";\npackage acme.v1;\nmessage Outer {\n  optional group RenamedGrp = 1 { optional int32 x = 1; }\n  enum LocalEnum { Grp = 1; grp = 2; }\n  optional LocalEnum e1 = 2 [default = Grp];\n  optional LocalEnum e2 = 3 [default = grp];\n}\n"
	if string(grpColPatched) != wantGrpCol {
		t.Fatalf("patched group rename with colliding enum values =\n%s\nwant:\n%s", grpColPatched, wantGrpCol)
	}

	anyPreSrc := []byte("syntax = \"proto3\";\npackage acme.app;\nimport \"google/protobuf/descriptor.proto\";\nimport \"google/protobuf/any.proto\";\nextend google.protobuf.MessageOptions {\n  google.protobuf.Any payload = 50009;\n}\n")
	anyUseSrc := []byte("syntax = \"proto3\";\npackage acme.app;\nimport \"acme/any_ext.proto\";\nmessage Carrier {\n  option (acme.app.payload) = { type_url: \"type.googleapis.com/acme.app.TargetFoo\" };\n}\n")
	wsAnyBuild, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/any_ext.proto": anyPreSrc,
			"acme/any_use.proto": anyUseSrc,
		}),
		Files:                  []string{"acme/any_ext.proto", "acme/any_use.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	anyPreRes, err := wsAnyBuild.Snapshot().Compile([]string{"acme/any_use.proto"}, CompileOptions{IncludeImports: true})
	if err != nil {
		t.Fatal(err)
	}
	svcFooSrc := []byte("syntax = \"proto3\";\npackage acme.app;\nservice TargetFoo {}\n")
	wsAnySvc, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"acme/svc.proto": svcFooSrc}),
		Files:                  []string{"acme/svc.proto"},
		Descriptors:            anyPreRes.Set(),
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wsAnySvc.Snapshot().PrepareRename("acme/svc.proto", bytes.Index(svcFooSrc, []byte("TargetFoo"))+2); err != nil {
		t.Fatalf("prebuilt Any type_url falsely blocked renaming non-message service TargetFoo: %v", err)
	}
}

func TestPrebuiltDescriptorsVsReadOnlyFilesRenameDifferentialRapid(t *testing.T) {
	t.Parallel()

	type prebuiltConsumerSpec struct {
		label                     string
		allowBrandNewEnumOverlay  bool
		requiresRuntimeImport     bool
		forcesRuntimeRetention    bool
		forbidsLegacyCrossKindDup bool
		forbidsOmitRefAnnotations bool
		render                    func(legacyPrefix string) (body string, topTail string)
	}

	consumerSpecGen := rapid.OneOf(
		rapid.Custom(func(rt *rapid.T) prebuiltConsumerSpec {
			brandNew := rapid.Bool().Draw(rt, "brand_new_enum_overlay")
			return prebuiltConsumerSpec{
				label:                    "mode_opt_fast",
				allowBrandNewEnumOverlay: brandNew,
				render: func(string) (string, string) {
					return "  option (acme.v1.mode_opt) = OPT_MODE_FAST;\n", ""
				},
			}
		}),
		rapid.Just(prebuiltConsumerSpec{
			label: "legacy_opt_fast",
			render: func(string) (string, string) {
				return "  option (acme.v1.legacy_opt) = LEGACY_FAST;\n", ""
			},
		}),
		rapid.Just(prebuiltConsumerSpec{
			label: "legacy_opt_shared",
			render: func(string) (string, string) {
				return "  option (acme.v1.legacy_opt) = SHARED_VAL;\n", ""
			},
		}),
		rapid.Just(prebuiltConsumerSpec{
			label:                     "runtime_legacy_fields",
			requiresRuntimeImport:     true,
			forbidsLegacyCrossKindDup: true,
			render: func(legacyPrefix string) (string, string) {
				return "  " + legacyPrefix + "LegacyMode f = 1 [default = SHARED_VAL];\n  " + legacyPrefix + "LegacyMsg m = 2;\n", ""
			},
		}),
		rapid.OneOf(
			rapid.Custom(func(rt *rapid.T) prebuiltConsumerSpec {
				dualRPC := rapid.Bool().Draw(rt, "dual_rpc_and_any")
				return prebuiltConsumerSpec{
					label:                 "any_legacy_msg",
					requiresRuntimeImport: true,
					render: func(legacyPrefix string) (string, string) {
						body := "  option (acme.v1.any_opt) = { [type.googleapis.com/" + legacyPrefix + "LegacyMsg]: { id: \"x\" } };\n"
						tail := ""
						if dualRPC {
							tail = "service ConsumerApi {\n  rpc Call(" + legacyPrefix + "LegacyMsg) returns (" + legacyPrefix + "LegacyMsg);\n}\n"
						}
						return body, tail
					},
				}
			}),
			rapid.Just(prebuiltConsumerSpec{
				label:                 "any_nested_payload",
				requiresRuntimeImport: true,
				render: func(legacyPrefix string) (string, string) {
					return "  option (acme.v1.any_opt) = { [type.googleapis.com/" + legacyPrefix + "LegacyOuter.NestedPayload]: { nested_id: \"x\", nested_mode: LEGACY_FAST } };\n", ""
				},
			}),
			rapid.Just(prebuiltConsumerSpec{
				label:                 "any_local_payload",
				requiresRuntimeImport: true,
				render: func(legacyPrefix string) (string, string) {
					return "  option (acme.v1.any_opt) = { [type.googleapis.com/" + legacyPrefix + "LocalPayload]: { local_id: \"x\", local_mode: LEGACY_FAST } };\n", ""
				},
			}),
			rapid.Just(prebuiltConsumerSpec{
				label:                 "wireset_nested_payload",
				requiresRuntimeImport: true,
				render: func(legacyPrefix string) (string, string) {
					return "  option (acme.v1.wireset_opt) = { [" + legacyPrefix + "LegacyOuter.NestedPayload]: { nested_id: \"x\", nested_mode: LEGACY_FAST } };\n", ""
				},
			}),
			rapid.Just(prebuiltConsumerSpec{
				label:                 "wireset_local_payload",
				requiresRuntimeImport: true,
				render: func(legacyPrefix string) (string, string) {
					return "  option (acme.v1.wireset_opt) = { [" + legacyPrefix + "LocalPayload]: { local_id: \"x\", local_mode: LEGACY_FAST } };\n", ""
				},
			}),
		),
		rapid.OneOf(
			rapid.Just(prebuiltConsumerSpec{
				label: "holder_dotted_top",
				render: func(string) (string, string) {
					return "  option (acme.v1.holder_opt).field_a = SHARED_FAST;\n", ""
				},
			}),
			rapid.Just(prebuiltConsumerSpec{
				label: "holder_dotted_nested",
				render: func(string) (string, string) {
					return "  option (acme.v1.holder_opt).nested_sub.nested_enum_a = SHARED_FAST;\n", ""
				},
			}),
		),
		rapid.OneOf(
			rapid.Just(prebuiltConsumerSpec{
				label: "holder_agg_top",
				render: func(string) (string, string) {
					return "  option (acme.v1.holder_opt) = { field_a: SHARED_FAST };\n", ""
				},
			}),
			rapid.Just(prebuiltConsumerSpec{
				label: "holder_agg_nested",
				render: func(string) (string, string) {
					return "  option (acme.v1.holder_opt) = { nested_sub: { nested_enum_a: SHARED_FAST, nested_tag: \"t\" } };\n", ""
				},
			}),
		),
		rapid.Just(prebuiltConsumerSpec{
			label:                     "alias_opt_secondary",
			forbidsOmitRefAnnotations: true,
			render: func(string) (string, string) {
				return "  option (acme.v1.alias_opt) = ALIAS_SECONDARY;\n", ""
			},
		}),
		rapid.Just(prebuiltConsumerSpec{
			label:                  "runtime_extend_and_rpc",
			requiresRuntimeImport:  true,
			forcesRuntimeRetention: true,
			render: func(legacyPrefix string) (string, string) {
				return "", "extend " + legacyPrefix + "LegacyMsg {\n  int32 ext_on_legacy = 101;\n}\nservice ConsumerApi {\n  rpc Call(" + legacyPrefix + "LegacyMsg) returns (" + legacyPrefix + "LegacyMsg);\n}\n"
			},
		}),
		rapid.Just(prebuiltConsumerSpec{
			label: "holder_sub_ext",
			render: func(string) (string, string) {
				return "  option (acme.v1.holder_opt) = { [acme.v1.sub_ext]: \"v\" };\n", ""
			},
		}),
		rapid.Just(prebuiltConsumerSpec{
			label: "str_opt",
			render: func(string) (string, string) {
				return "  option (acme.v1.str_opt) = \"ok\";\n", ""
			},
		}),
	)

	type legacyImportDriftMode uint8
	const (
		legacyDriftKeepPublic legacyImportDriftMode = iota
		legacyDriftPrivate
		legacyDriftOption
		legacyDriftDrop
	)
	type legacyShadowMode uint8
	const (
		legacyShadowNone legacyShadowMode = iota
		legacyShadowCrossFileEnum
		legacyShadowCrossFileService
	)
	type legacyDriftSpec struct {
		mode   legacyImportDriftMode
		shadow legacyShadowMode
	}
	legacyDriftGen := rapid.OneOf(
		rapid.Custom(func(rt *rapid.T) legacyDriftSpec {
			sh := rapid.OneOf(
				rapid.Just(legacyShadowNone),
				rapid.Just(legacyShadowCrossFileEnum),
				rapid.Just(legacyShadowCrossFileService),
			).Draw(rt, "legacy_shadow")
			return legacyDriftSpec{mode: legacyDriftKeepPublic, shadow: sh}
		}),
		rapid.Just(legacyDriftSpec{mode: legacyDriftPrivate}),
		rapid.Just(legacyDriftSpec{mode: legacyDriftOption}),
		rapid.Just(legacyDriftSpec{mode: legacyDriftDrop}),
	)

	type legacyBrokenKind uint8
	const (
		legacyBrokenNone legacyBrokenKind = iota
		legacyBrokenSwallowLegacyMsg
		legacyBrokenSwallowLegacyOuter
		legacyBrokenSwallowLocalPayload
		legacyBrokenCrossKindDupEnum
	)
	legacyBrokenGen := rapid.OneOf(
		rapid.Just(legacyBrokenNone),
		rapid.Just(legacyBrokenSwallowLegacyMsg),
		rapid.Just(legacyBrokenSwallowLegacyOuter),
		rapid.Just(legacyBrokenSwallowLocalPayload),
		rapid.Just(legacyBrokenCrossKindDupEnum),
	)

	type prebuiltPackagingSpec struct {
		stripSourceProtos     bool
		omitRefAnnotationsRaw bool
		wireRoundTrip         bool
		omitPlaceholderOptDep bool
	}
	packagingGen := rapid.OneOf(
		rapid.Just(prebuiltPackagingSpec{}),
		rapid.Just(prebuiltPackagingSpec{stripSourceProtos: true}),
		rapid.Just(prebuiltPackagingSpec{stripSourceProtos: true, omitRefAnnotationsRaw: true}),
		rapid.Custom(func(rt *rapid.T) prebuiltPackagingSpec {
			return prebuiltPackagingSpec{
				stripSourceProtos:     true,
				omitRefAnnotationsRaw: true,
				wireRoundTrip:         true,
				omitPlaceholderOptDep: rapid.Bool().Draw(rt, "omit_placeholder_opt_dep"),
			}
		}),
	)

	rapid.Check(t, func(rt *rapid.T) {
		consumerSpec := consumerSpecGen.Draw(rt, "consumer_spec")
		retentionSourceRaw := rapid.Bool().Draw(rt, "retention_source")
		useOptionImportRaw := rapid.Bool().Draw(rt, "use_option_import")
		driftSpec := legacyDriftGen.Draw(rt, "legacy_drift")
		separateLegacyPkg := rapid.Bool().Draw(rt, "separate_legacy_pkg")
		brokenRaw := legacyBrokenGen.Draw(rt, "legacy_broken")
		overlayAddsCollidingSib := rapid.Bool().Draw(rt, "overlay_adds_colliding_sib")
		includeImportsRaw := rapid.Bool().Draw(rt, "include_imports_in_preset")
		pkgSpec := packagingGen.Draw(rt, "packaging")
		optDupEnumAboveExtRaw := rapid.Bool().Draw(rt, "opt_dup_enum_above_ext")
		probeFracs := rapid.SliceOfN(protogen.FracGen(), 1, 4).Draw(rt, "probe_fracs")

		retentionSource := retentionSourceRaw && !consumerSpec.forcesRuntimeRetention
		useOptionImport := useOptionImportRaw && !consumerSpec.requiresRuntimeImport
		legacyBroken := brokenRaw
		if legacyBroken == legacyBrokenCrossKindDupEnum && consumerSpec.forbidsLegacyCrossKindDup {
			legacyBroken = legacyBrokenNone
		}
		overlayReplacesWithBrandNewEnum := consumerSpec.allowBrandNewEnumOverlay && retentionSource
		includeImportsInPreSet := includeImportsRaw || pkgSpec.wireRoundTrip
		stripSourceProtos := pkgSpec.stripSourceProtos
		wireRoundTrip := pkgSpec.wireRoundTrip && stripSourceProtos && includeImportsInPreSet
		omitRefAnnotations := stripSourceProtos && !retentionSource && !consumerSpec.forbidsOmitRefAnnotations &&
			(wireRoundTrip || pkgSpec.omitRefAnnotationsRaw)
		optDupEnumAboveExt := optDupEnumAboveExtRaw && !overlayReplacesWithBrandNewEnum && !omitRefAnnotations

		crossFileEnumShadowsLegacy := driftSpec.mode == legacyDriftKeepPublic &&
			driftSpec.shadow == legacyShadowCrossFileEnum &&
			!consumerSpec.forbidsLegacyCrossKindDup
		serviceShadowLegacy := driftSpec.mode == legacyDriftKeepPublic &&
			driftSpec.shadow == legacyShadowCrossFileService

		retAttr := ""
		if retentionSource {
			retAttr = " [retention = RETENTION_SOURCE]"
		}
		legacyPkg := "acme.v1"
		legacyPrefix := "acme.v1."
		if separateLegacyPkg {
			legacyPkg = "acme.legacy"
			legacyPrefix = "acme.legacy."
		}

		privTagSrc := []byte(`edition = "2024";
package acme.priv;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  int32 priv_clash_opt = 50001;
}
`)
		midPrivSrc := []byte(`edition = "2024";
package acme.mid;
import "acme/priv_tag.proto";
export message MidCarrier {}
`)
		unimpCollideSrc := []byte(`edition = "2024";
package ` + legacyPkg + `;
import "google/protobuf/descriptor.proto";
export enum UnimpMode {
  UNIMP_ZERO = 0;
  OPT_MODE_FAST = 1;
}
export message LegacyMsg {
  string other = 1;
}
export message Payload {
  string secret_field = 1;
}
extend google.protobuf.MessageOptions {
  UnimpMode mode_opt = 50001;
}
`)

		legacyVisibilityPayloads := `export message WireSet {
  option message_set_wire_format = true;
  extensions 4 to max;
}
export message LegacyOuter {
  message NestedPayload {
    string nested_id = 1;
    LegacyMode nested_mode = 2;
    extend WireSet {
      NestedPayload nested_wire_ext = 1000001;
    }
  }
}
local message LocalPayload {
  string local_id = 1;
  LegacyMode local_mode = 2;
  extend WireSet {
    LocalPayload local_wire_ext = 1000002;
  }
}
`

		initLegacySrc := []byte(`edition = "2024";
package ` + legacyPkg + `;
export enum LegacyMode {
  LEGACY_ZERO = 0;
  LEGACY_FAST = 1;
  SHARED_VAL = 2;
}
export message LegacyMsg {
  string id = 1;
  extensions 100 to 200;
}
` + legacyVisibilityPayloads)

		shadowLegacySrc := []byte("edition = \"2024\";\npackage " + legacyPkg + ";\nexport enum LegacyMsg {\n  SHADOW_ZERO = 0;\n}\n")
		if serviceShadowLegacy {
			shadowLegacySrc = []byte("edition = \"2024\";\npackage " + legacyPkg + ";\nservice LegacyMsg {}\n")
		}
		var activeLegacyBuf bytes.Buffer
		activeLegacyBuf.WriteString("edition = \"2024\";\npackage " + legacyPkg + ";\n")
		if crossFileEnumShadowsLegacy || serviceShadowLegacy {
			activeLegacyBuf.WriteString("import public \"acme/a_shadow_legacy.proto\";\n")
		}
		activeLegacyBuf.WriteString("export enum LegacyMode {\n  LEGACY_ZERO = 0;\n  LEGACY_FAST = 1;\n  SHARED_VAL = 2;\n}\nexport enum SecondEnum {\n  SECOND_ZERO = 0;\n  SHARED_VAL = 2;\n}\n")
		switch legacyBroken {
		case legacyBrokenSwallowLegacyOuter:
			activeLegacyBuf.WriteString("export message LegacyMsg {\n  string id = 1;\n  extensions 100 to 200;\n}\nexport message WireSet {\n  option message_set_wire_format = true;\n  extensions 4 to max;\n}\nimport\nexport message LegacyOuter {\n  message NestedPayload {\n    string nested_id = 1;\n    LegacyMode nested_mode = 2;\n    extend WireSet {\n      NestedPayload nested_wire_ext = 1000001;\n    }\n  }\n}\nlocal message LocalPayload {\n  string local_id = 1;\n  LegacyMode local_mode = 2;\n  extend WireSet {\n    LocalPayload local_wire_ext = 1000002;\n  }\n}\n")
		case legacyBrokenSwallowLocalPayload:
			activeLegacyBuf.WriteString("export message LegacyMsg {\n  string id = 1;\n  extensions 100 to 200;\n}\nexport message WireSet {\n  option message_set_wire_format = true;\n  extensions 4 to max;\n}\nexport message LegacyOuter {\n  message NestedPayload {\n    string nested_id = 1;\n    LegacyMode nested_mode = 2;\n    extend WireSet {\n      NestedPayload nested_wire_ext = 1000001;\n    }\n  }\n}\nimport\nlocal message LocalPayload {\n  string local_id = 1;\n  LegacyMode local_mode = 2;\n  extend WireSet {\n    LocalPayload local_wire_ext = 1000002;\n  }\n}\n")
		case legacyBrokenSwallowLegacyMsg:
			activeLegacyBuf.WriteString("import\nexport message LegacyMsg {\n  string id = 1;\n  extensions 100 to 200;\n}\n" + legacyVisibilityPayloads)
		case legacyBrokenCrossKindDupEnum:
			activeLegacyBuf.WriteString("export enum LegacyMsg {\n  DUP_KIND_ZERO = 0;\n}\nexport message LegacyMsg {\n  string id = 1;\n  extensions 100 to 200;\n}\n" + legacyVisibilityPayloads)
		default:
			activeLegacyBuf.WriteString("export message LegacyMsg {\n  string id = 1;\n  extensions 100 to 200;\n}\n" + legacyVisibilityPayloads)
		}
		activeLegacySrc := activeLegacyBuf.Bytes()

		initOptSrc := []byte(`edition = "2024";
package acme.v1;
import "google/protobuf/descriptor.proto";
import "google/protobuf/any.proto";
import public "acme/legacy.proto";
export enum OptMode {
  OPT_MODE_UNSPECIFIED = 0;
  OPT_MODE_FAST = 1;
}
export enum SubMode {
  SUB_ZERO = 0;
  SUB_FAST = 1;
}
export message Payload {
  string secret_field = 1;
  SubMode sub_mode = 2;
}
export enum EnumA {
  A_ZERO = 0;
  SHARED_FAST = 1;
}
export enum EnumB {
  B_ZERO = 0;
}
export message HolderOuter {
  message NestedSub {
    EnumA nested_enum_a = 1;
    string nested_tag = 2;
  }
}
export message OptHolder {
  EnumA field_a = 1;
  EnumB field_b = 2;
  HolderOuter.NestedSub nested_sub = 3;
  extensions 100 to 200;
}
export enum AliasEnum {
  option allow_alias = true;
  ALIAS_ZERO = 0;
  ALIAS_PRIMARY = 1;
  ALIAS_SECONDARY = 1;
}
extend OptHolder {
  string sub_ext = 101` + retAttr + `;
}
extend google.protobuf.MessageOptions {
  OptMode mode_opt = 50001` + retAttr + `;
  ` + legacyPrefix + `LegacyMode legacy_opt = 50002` + retAttr + `;
  google.protobuf.Any any_opt = 50003` + retAttr + `;
  OptHolder holder_opt = 50004` + retAttr + `;
  AliasEnum alias_opt = 50005` + retAttr + `;
  string str_opt = 50006` + retAttr + `;
  ` + legacyPrefix + `WireSet wireset_opt = 50007` + retAttr + `;
}
`)

		impMod := ""
		if useOptionImport {
			impMod = "option "
		}
		consumerBody, consumerTopTail := consumerSpec.render(legacyPrefix)
		consumerSrc := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/mid.proto\";\nimport " + impMod + "\"acme/opt.proto\";\nexport message Svc {\n" + consumerBody + "  acme.mid.MidCarrier mc = 99;\n}\n" + consumerTopTail)

		wsBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/priv_tag.proto": privTagSrc,
				"acme/mid.proto":      midPrivSrc,
				"acme/legacy.proto":   initLegacySrc,
				"acme/opt.proto":      initOptSrc,
				"acme/consumer.proto": consumerSrc,
			}),
			Files:                  []string{"acme/priv_tag.proto", "acme/mid.proto", "acme/legacy.proto", "acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatal(err)
		}
		preRes, err := wsBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{
			IncludeImports:      includeImportsInPreSet,
			RetainSourceOptions: !retentionSource,
		})
		if err != nil {
			rt.Fatal(err)
		}
		preSet := preRes.Set()
		if stripSourceProtos {
			var ann map[string]*descriptor.SourceAnnotations
			if !omitRefAnnotations {
				ann = make(map[string]*descriptor.SourceAnnotations)
				if cf, ok := preRes.Set().FileByPath("acme/consumer.proto"); ok {
					ann["acme/consumer.proto"] = &descriptor.SourceAnnotations{ReferencedSymbols: cf.ReferencedSymbols()}
				}
			}
			bopts := descriptor.BuildOptions{Annotations: ann}
			if !includeImportsInPreSet {
				fullRes, fErr := wsBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{
					IncludeImports:      true,
					RetainSourceOptions: !retentionSource,
				})
				if fErr != nil {
					rt.Fatal(fErr)
				}
				bopts.Fallback = fullRes.Set()
			}
			targetFDS := preRes.DescriptorSet()
			if wireRoundTrip {
				filtered := &descriptorpb.FileDescriptorSet{}
				omitOptDep := useOptionImport && retentionSource && pkgSpec.omitPlaceholderOptDep
				for _, fdp := range targetFDS.GetFile() {
					if omitOptDep && (fdp.GetName() == "acme/opt.proto" || fdp.GetName() == "acme/legacy.proto") {
						continue
					}
					filtered.File = append(filtered.File, fdp)
				}
				rawBytes, mErr := proto.Marshal(filtered)
				if mErr != nil {
					rt.Fatal(mErr)
				}
				unmarshaled := &descriptorpb.FileDescriptorSet{}
				if uErr := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(rawBytes, unmarshaled); uErr != nil {
					rt.Fatal(uErr)
				}
				targetFDS = unmarshaled
			}
			preSet, err = descriptor.BuildFileDescriptorSet(targetFDS, bopts)
			if err != nil {
				rt.Fatal(err)
			}
		}

		var activeOptBuf bytes.Buffer
		if overlayReplacesWithBrandNewEnum {
			activeOptBuf.WriteString("edition = \"2024\";\npackage acme.v1;\nexport enum BrandNewEnum {\n  ZERO = 0;\n  OPT_MODE_FAST = 1;\n}\n")
		} else {
			activeOptBuf.WriteString("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nimport \"google/protobuf/any.proto\";\n")
			switch driftSpec.mode {
			case legacyDriftKeepPublic:
				activeOptBuf.WriteString("import public \"acme/legacy.proto\";\n")
			case legacyDriftPrivate:
				activeOptBuf.WriteString("import \"acme/legacy.proto\";\n")
			case legacyDriftOption:
				activeOptBuf.WriteString("import option \"acme/legacy.proto\";\n")
			}
			activeOptBuf.WriteString("export enum OptMode {\n  OPT_MODE_UNSPECIFIED = 0;\n  OPT_MODE_FAST = 1;\n}\n")
			activeOptBuf.WriteString("export enum SubMode {\n  SUB_ZERO = 0;\n  SUB_FAST = 1;\n}\n")
			activeOptBuf.WriteString("export message Payload {\n  string secret_field = 1;\n  SubMode sub_mode = 2;\n}\n")
			activeOptBuf.WriteString("export enum EnumA {\n  A_ZERO = 0;\n  SHARED_FAST = 1;\n}\n")
			activeOptBuf.WriteString("export enum EnumB {\n  B_ZERO = 0;\n  SHARED_FAST = 2;\n}\n")
			activeOptBuf.WriteString("export message HolderOuter {\n  message NestedSub {\n    EnumA nested_enum_a = 1;\n    string nested_tag = 2;\n  }\n}\n")
			activeOptBuf.WriteString("export message OptHolder {\n  EnumA field_a = 1;\n  EnumB field_b = 2;\n  HolderOuter.NestedSub nested_sub = 3;\n  extensions 100 to 200;\n}\n")
			activeOptBuf.WriteString("export enum AliasEnum {\n  option allow_alias = true;\n  ALIAS_ZERO = 0;\n  ALIAS_PRIMARY = 1;\n  ALIAS_SECONDARY = 1;\n}\n")
			if overlayAddsCollidingSib {
				activeOptBuf.WriteString("export enum SibB {\n  OTHER_OPT = 0;\n  OPT_MODE_FAST = 2;\n  LEGACY_FAST = 3;\n}\n")
			}
			if optDupEnumAboveExt {
				activeOptBuf.WriteString("export enum str_opt {\n  DUP_STR_ZERO = 0;\n}\nexport enum sub_ext {\n  DUP_SUB_ZERO = 0;\n}\n")
			}
			hasRuntimeLegacyInOpt := driftSpec.mode == legacyDriftKeepPublic || driftSpec.mode == legacyDriftPrivate
			if hasRuntimeLegacyInOpt {
				activeOptBuf.WriteString("export message UnusedOptMsg {\n  " + legacyPrefix + "LegacyMsg unused_item = 1;\n}\nextend google.protobuf.FieldOptions {\n  " + legacyPrefix + "LegacyMsg unused_fld_opt = 50099;\n}\n")
			}
			activeOptBuf.WriteString("extend OptHolder {\n  string sub_ext = 101" + retAttr + ";\n}\n")
			activeOptBuf.WriteString("extend google.protobuf.MessageOptions {\n  OptMode mode_opt = 50001" + retAttr + ";\n")
			if hasRuntimeLegacyInOpt {
				activeOptBuf.WriteString("  " + legacyPrefix + "LegacyMode legacy_opt = 50002" + retAttr + ";\n")
				activeOptBuf.WriteString("  " + legacyPrefix + "WireSet wireset_opt = 50007" + retAttr + ";\n")
			}
			activeOptBuf.WriteString("  google.protobuf.Any any_opt = 50003" + retAttr + ";\n  OptHolder holder_opt = 50004" + retAttr + ";\n  AliasEnum alias_opt = 50005" + retAttr + ";\n  string str_opt = 50006" + retAttr + ";\n}\n")
		}
		activeOptSrc := activeOptBuf.Bytes()

		editList := []string{"acme/priv_tag.proto", "acme/mid.proto", "acme/legacy.proto", "acme/opt.proto", "acme/unimp_collide.proto"}
		roMap := map[string][]byte{
			"acme/priv_tag.proto":      privTagSrc,
			"acme/mid.proto":           midPrivSrc,
			"acme/legacy.proto":        activeLegacySrc,
			"acme/opt.proto":           activeOptSrc,
			"acme/unimp_collide.proto": unimpCollideSrc,
			"acme/consumer.proto":      consumerSrc,
		}
		preMap := map[string][]byte{
			"acme/priv_tag.proto":      privTagSrc,
			"acme/mid.proto":           midPrivSrc,
			"acme/legacy.proto":        activeLegacySrc,
			"acme/opt.proto":           activeOptSrc,
			"acme/unimp_collide.proto": unimpCollideSrc,
		}
		if crossFileEnumShadowsLegacy || serviceShadowLegacy {
			editList = append([]string{"acme/a_shadow_legacy.proto"}, editList...)
			roMap["acme/a_shadow_legacy.proto"] = shadowLegacySrc
			preMap["acme/a_shadow_legacy.proto"] = shadowLegacySrc
		}
		wsRO, err := New(Options{
			Resolver:               source.MustNewMap(roMap),
			Files:                  editList,
			ReadOnlyFiles:          []string{"acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatal(err)
		}
		wsPre, err := New(Options{
			Resolver:               source.MustNewMap(preMap),
			Files:                  editList,
			Descriptors:            preSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatal(err)
		}
		snapRO := wsRO.Snapshot()
		snapPre := wsPre.Snapshot()

		type probeTarget struct {
			name    string
			file    string
			src     []byte
			needle  string
			delta   int
			newName string
		}
		probes := []probeTarget{
			{"package acme.v1", "acme/opt.proto", activeOptSrc, "package acme.v1", len("package acme."), "acme.v2"},
			{"LegacyMode.LEGACY_FAST", "acme/legacy.proto", activeLegacySrc, "LEGACY_FAST = 1", 2, "RENAMED_LEGACY_FAST"},
			{"LegacyMode.SHARED_VAL", "acme/legacy.proto", activeLegacySrc, "SHARED_VAL = 2;\n}\nexport enum SecondEnum", 2, "RENAMED_SHARED_1"},
			{"SecondEnum.SHARED_VAL", "acme/legacy.proto", activeLegacySrc, "SECOND_ZERO = 0;\n  SHARED_VAL = 2", len("SECOND_ZERO = 0;\n  ") + 2, "RENAMED_SHARED_2"},
			{"LegacyMsg", "acme/legacy.proto", activeLegacySrc, "export message LegacyMsg", len("export message ") + 2, "RenamedLegacyMsg"},
			{"LegacyMsg.id", "acme/legacy.proto", activeLegacySrc, "string id = 1", len("string ") + 1, "renamed_id"},
			{"LegacyOuter", "acme/legacy.proto", activeLegacySrc, "export message LegacyOuter", len("export message ") + 2, "RenamedLegacyOuter"},
			{"NestedPayload", "acme/legacy.proto", activeLegacySrc, "message NestedPayload", len("message ") + 2, "RenamedNestedPayload"},
			{"NestedPayload.nested_id", "acme/legacy.proto", activeLegacySrc, "string nested_id = 1", len("string ") + 2, "renamed_nested_id"},
			{"LocalPayload", "acme/legacy.proto", activeLegacySrc, "local message LocalPayload", len("local message ") + 2, "RenamedLocalPayload"},
			{"LocalPayload.local_id", "acme/legacy.proto", activeLegacySrc, "string local_id = 1", len("string ") + 2, "renamed_local_id"},
			{"priv_tag.priv_clash_opt", "acme/priv_tag.proto", privTagSrc, "priv_clash_opt", 2, "renamed_priv_clash"},
			{"unimp.LegacyMsg", "acme/unimp_collide.proto", unimpCollideSrc, "export message LegacyMsg", len("export message ") + 2, "RenamedUnimpLegacyMsg"},
			{"unimp.Payload", "acme/unimp_collide.proto", unimpCollideSrc, "export message Payload", len("export message ") + 2, "RenamedUnimpPayload"},
			{"unimp.mode_opt", "acme/unimp_collide.proto", unimpCollideSrc, "mode_opt = 50001", 2, "renamed_unimp_mode_opt"},
		}
		if crossFileEnumShadowsLegacy {
			probes = append(probes,
				probeTarget{"shadow enum LegacyMsg", "acme/a_shadow_legacy.proto", shadowLegacySrc, "export enum LegacyMsg", len("export enum ") + 2, "RenamedShadowLegacyEnum"},
			)
		}
		if serviceShadowLegacy {
			probes = append(probes,
				probeTarget{"shadow service LegacyMsg", "acme/a_shadow_legacy.proto", shadowLegacySrc, "service LegacyMsg", len("service ") + 2, "RenamedShadowLegacyService"},
			)
		}
		if legacyBroken == legacyBrokenCrossKindDupEnum {
			probes = append(probes,
				probeTarget{"enum LegacyMsg", "acme/legacy.proto", activeLegacySrc, "export enum LegacyMsg", len("export enum ") + 2, "RenamedLegacyEnum"},
			)
		}
		if separateLegacyPkg {
			probes = append(probes,
				probeTarget{"package acme.legacy", "acme/legacy.proto", activeLegacySrc, "package acme.legacy", len("package acme."), "acme.legacy2"},
			)
		}
		if overlayReplacesWithBrandNewEnum {
			probes = append(probes,
				probeTarget{"BrandNewEnum.OPT_MODE_FAST", "acme/opt.proto", activeOptSrc, "OPT_MODE_FAST = 1", 2, "RENAMED_BRAND_NEW_FAST"},
			)
		} else {
			probes = append(probes,
				probeTarget{"OptMode", "acme/opt.proto", activeOptSrc, "OptMode {", 2, "RenamedOptMode"},
				probeTarget{"OptMode.OPT_MODE_FAST", "acme/opt.proto", activeOptSrc, "OPT_MODE_FAST = 1", 2, "RENAMED_OPT_FAST"},
				probeTarget{"OptMode.mode_opt", "acme/opt.proto", activeOptSrc, "mode_opt = 50001", 2, "renamed_mode_opt"},
				probeTarget{"str_opt", "acme/opt.proto", activeOptSrc, "str_opt = 50006", 2, "renamed_str_opt"},
				probeTarget{"OptHolder.sub_ext", "acme/opt.proto", activeOptSrc, "sub_ext = 101", 2, "renamed_sub_ext"},
				probeTarget{"Payload.secret_field", "acme/opt.proto", activeOptSrc, "secret_field = 1", 2, "renamed_secret_field"},
				probeTarget{"SubMode", "acme/opt.proto", activeOptSrc, "SubMode {", 2, "RenamedSubMode"},
				probeTarget{"SubMode.SUB_FAST", "acme/opt.proto", activeOptSrc, "SUB_FAST = 1", 2, "RENAMED_SUB_FAST"},
				probeTarget{"EnumA", "acme/opt.proto", activeOptSrc, "EnumA {", 2, "RenamedEnumA"},
				probeTarget{"EnumA.SHARED_FAST", "acme/opt.proto", activeOptSrc, "SHARED_FAST = 1", 2, "RENAMED_A_FAST"},
				probeTarget{"EnumB", "acme/opt.proto", activeOptSrc, "EnumB {", 2, "RenamedEnumB"},
				probeTarget{"EnumB.SHARED_FAST", "acme/opt.proto", activeOptSrc, "SHARED_FAST = 2", 2, "RENAMED_B_FAST"},
				probeTarget{"HolderOuter.NestedSub", "acme/opt.proto", activeOptSrc, "message NestedSub", len("message ") + 2, "RenamedNestedSub"},
				probeTarget{"NestedSub.nested_enum_a", "acme/opt.proto", activeOptSrc, "nested_enum_a = 1", 2, "renamed_nested_enum_a"},
				probeTarget{"NestedSub.nested_tag", "acme/opt.proto", activeOptSrc, "nested_tag = 2", 2, "renamed_nested_tag"},
				probeTarget{"OptHolder", "acme/opt.proto", activeOptSrc, "OptHolder {", 2, "RenamedOptHolder"},
				probeTarget{"OptHolder.field_a", "acme/opt.proto", activeOptSrc, "field_a = 1", 2, "renamed_field_a"},
				probeTarget{"OptHolder.field_b", "acme/opt.proto", activeOptSrc, "field_b = 2", 2, "renamed_field_b"},
				probeTarget{"OptHolder.nested_sub", "acme/opt.proto", activeOptSrc, "nested_sub = 3", 2, "renamed_nested_sub"},
				probeTarget{"AliasEnum", "acme/opt.proto", activeOptSrc, "AliasEnum {", 2, "RenamedAliasEnum"},
				probeTarget{"AliasEnum.ALIAS_PRIMARY", "acme/opt.proto", activeOptSrc, "ALIAS_PRIMARY = 1", 2, "RENAMED_ALIAS_PRIMARY"},
				probeTarget{"AliasEnum.ALIAS_SECONDARY", "acme/opt.proto", activeOptSrc, "ALIAS_SECONDARY = 1", 2, "RENAMED_ALIAS_SECONDARY"},
			)
			if optDupEnumAboveExt {
				probes = append(probes,
					probeTarget{"enum str_opt", "acme/opt.proto", activeOptSrc, "export enum str_opt", len("export enum ") + 2, "RenamedStrOptEnum"},
					probeTarget{"enum sub_ext", "acme/opt.proto", activeOptSrc, "export enum sub_ext", len("export enum ") + 2, "RenamedSubExtEnum"},
				)
			}
			if overlayAddsCollidingSib {
				probes = append(probes,
					probeTarget{"SibB.OPT_MODE_FAST", "acme/opt.proto", activeOptSrc, "OPT_MODE_FAST = 2", 2, "RENAMED_SIB_OPT"},
					probeTarget{"SibB.LEGACY_FAST", "acme/opt.proto", activeOptSrc, "LEGACY_FAST = 3", 2, "RENAMED_SIB_LEGACY"},
				)
			}
		}

		seenProbeIdx := make(map[int]bool, len(probeFracs))
		for _, pf := range probeFracs {
			pIdx := protogen.ScaleFrac(pf, len(probes))
			if seenProbeIdx[pIdx] {
				continue
			}
			seenProbeIdx[pIdx] = true
			pr := probes[pIdx]
			idx := bytes.Index(pr.src, []byte(pr.needle))
			if idx < 0 {
				rt.Fatalf("probe needle %q not found", pr.needle)
			}
			off := idx + pr.delta
			roPrep, roPrepErr := snapRO.PrepareRename(pr.file, off)
			prePrep, prePrepErr := snapPre.PrepareRename(pr.file, off)
			if errors.Is(roPrepErr, ErrReadOnly) != errors.Is(prePrepErr, ErrReadOnly) {
				rt.Fatalf("%s PrepareRename ErrReadOnly mismatch (consumer=%s retSrc=%v optImp=%v drift=%d sepPkg=%v broken=%d addSib=%v incImp=%v strip=%v wire=%v): RO=%v vs Pre=%v",
					pr.name, consumerSpec.label, retentionSource, useOptionImport, driftSpec.mode, separateLegacyPkg, legacyBroken, overlayAddsCollidingSib, includeImportsInPreSet, stripSourceProtos, wireRoundTrip, roPrepErr, prePrepErr)
			}
			selfName := pr.newName
			if roPrep != nil && roPrep.Placeholder != "" {
				selfName = roPrep.Placeholder
			} else if prePrep != nil && prePrep.Placeholder != "" {
				selfName = prePrep.Placeholder
			} else if loc, lErr := snapRO.Locate(pr.file, off); lErr == nil && loc != nil {
				if loc.Symbol != nil {
					selfName = loc.Symbol.Name
				} else if loc.PackageName != "" {
					selfName = string(loc.PackageName)
				}
			}
			_, roSelfErr := snapRO.Rename(pr.file, off, selfName)
			_, preSelfErr := snapPre.Rename(pr.file, off, selfName)
			if errors.Is(roSelfErr, ErrReadOnly) != errors.Is(roPrepErr, ErrReadOnly) ||
				errors.Is(preSelfErr, ErrReadOnly) != errors.Is(prePrepErr, ErrReadOnly) {
				rt.Fatalf("%s self-Rename(%q) ErrReadOnly mismatch vs PrepareRename: roPrep=%v roSelf=%v prePrep=%v preSelf=%v",
					pr.name, selfName, roPrepErr, roSelfErr, prePrepErr, preSelfErr)
			}
			_, roRenErr := snapRO.Rename(pr.file, off, pr.newName)
			_, preRenErr := snapPre.Rename(pr.file, off, pr.newName)
			if errors.Is(roRenErr, ErrReadOnly) != errors.Is(preRenErr, ErrReadOnly) {
				rt.Fatalf("%s Rename ErrReadOnly mismatch (consumer=%s retSrc=%v optImp=%v drift=%d sepPkg=%v broken=%d addSib=%v incImp=%v strip=%v wire=%v): RO=%v vs Pre=%v",
					pr.name, consumerSpec.label, retentionSource, useOptionImport, driftSpec.mode, separateLegacyPkg, legacyBroken, overlayAddsCollidingSib, includeImportsInPreSet, stripSourceProtos, wireRoundTrip, roRenErr, preRenErr)
			}
		}
	})
}

func TestPrebuiltDescriptorsRenameParityRegressions(t *testing.T) {
	baseOptSrc := []byte(`edition = "2024";
package acme.v1;

import "google/protobuf/descriptor.proto";
import "google/protobuf/any.proto";

export enum OptMode {
  OPT_MODE_UNSPECIFIED = 0;
  OPT_MODE_FAST = 1;
}

export enum SubMode {
  SUB_ZERO = 0;
  SUB_FAST = 1;
}

export message Payload {
  string secret_field = 1;
  SubMode sub_mode = 2;
}

export enum EnumA {
  A_ZERO = 0;
  SHARED_FAST = 1;
}

export enum EnumB {
  B_ZERO = 0;
}

export message OptHolder {
  EnumA field_a = 1;
  EnumB field_b = 2;
}

extend google.protobuf.MessageOptions {
  OptMode mode_opt = 50001;
  google.protobuf.Any any_opt = 50003;
  OptHolder holder_opt = 50004;
}
`)
	activeOptWithCollidingEnumB := bytes.Replace(baseOptSrc, []byte("export enum EnumB {\n  B_ZERO = 0;\n}"), []byte("export enum EnumB {\n  B_ZERO = 0;\n  SHARED_FAST = 2;\n}"), 1)

	t.Run("any_payload_fields_and_runtime_message_option_subfields", func(t *testing.T) {
		consumerSrc := []byte(`edition = "2024";
package consumer.v1;

import "acme/opt.proto";

export message Item {
  option (acme.v1.any_opt) = {
    [type.googleapis.com/acme.v1.Payload]: {
      secret_field: "hi"
      sub_mode: SUB_FAST
    }
  };
  option (acme.v1.holder_opt).field_a = SHARED_FAST;
  string id = 1;
}
`)
		wsBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/opt.proto":      baseOptSrc,
				"acme/consumer.proto": consumerSrc,
			}),
			Files:                  []string{"acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		fullRes, err := wsBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{
			IncludeImports:      true,
			RetainSourceOptions: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		onlyRes, err := wsBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{
			IncludeImports:      false,
			RetainSourceOptions: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		// Strip SourceAnnotations for Any wire-unpack verification.
		strippedSet, err := descriptor.BuildFileDescriptorSet(onlyRes.DescriptorSet(), descriptor.BuildOptions{
			Fallback: fullRes.Set(),
		})
		if err != nil {
			t.Fatal(err)
		}

		wsStripped, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/opt.proto": activeOptWithCollidingEnumB}),
			Files:                  []string{"acme/opt.proto"},
			Descriptors:            strippedSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		snapStripped := wsStripped.Snapshot()

		// 1. Any payload field `Payload.secret_field` and enum value `SubMode.SUB_FAST` MUST refuse with ErrReadOnly.
		secOff := bytes.Index(activeOptWithCollidingEnumB, []byte("secret_field = 1")) + 2
		if _, err := snapStripped.PrepareRename("acme/opt.proto", secOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(Payload.secret_field) = %v, want ErrReadOnly", err)
		}
		subOff := bytes.Index(activeOptWithCollidingEnumB, []byte("SUB_FAST = 1")) + 2
		if _, err := snapStripped.PrepareRename("acme/opt.proto", subOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(SubMode.SUB_FAST) = %v, want ErrReadOnly", err)
		}

		// 2. With ReferencedSymbols retained on `onlyRes.Set()`, populated `EnumA.SHARED_FAST`
		// MUST refuse with ErrReadOnly, while unset sibling `EnumB.SHARED_FAST` MUST succeed.
		wsAnnotated, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/opt.proto": activeOptWithCollidingEnumB}),
			Files:                  []string{"acme/opt.proto"},
			Descriptors:            onlyRes.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		snapAnnotated := wsAnnotated.Snapshot()
		enumAOff := bytes.Index(activeOptWithCollidingEnumB, []byte("SHARED_FAST = 1")) + 2
		if _, err := snapAnnotated.PrepareRename("acme/opt.proto", enumAOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(EnumA.SHARED_FAST) = %v, want ErrReadOnly", err)
		}
		enumBOff := bytes.Index(activeOptWithCollidingEnumB, []byte("SHARED_FAST = 2")) + 2
		if _, err := snapAnnotated.PrepareRename("acme/opt.proto", enumBOff); err != nil {
			t.Fatalf("PrepareRename(EnumB.SHARED_FAST) = %v, want nil (unreferenced runtime subfield enum)", err)
		}
	})

	t.Run("deleted_option_schema_replaced_by_unrelated_enum_sharing_value_name", func(t *testing.T) {
		consumerSrc := []byte(`edition = "2024";
package consumer.v1;

import option "acme/opt.proto";

export message Item {
  option (acme.v1.mode_opt) = OPT_MODE_FAST;
  string id = 1;
}
`)
		wsBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/opt.proto":      baseOptSrc,
				"acme/consumer.proto": consumerSrc,
			}),
			Files:                  []string{"acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		preRes, err := wsBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{
			IncludeImports:      false,
			RetainSourceOptions: false,
		})
		if err != nil {
			t.Fatal(err)
		}

		replacedOptSrc := []byte(`edition = "2024";
package acme.v1;

export enum BrandNewEnum {
  ZERO = 0;
  OPT_MODE_FAST = 1;
}
`)
		wsPre, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/opt.proto": replacedOptSrc}),
			Files:                  []string{"acme/opt.proto"},
			Descriptors:            preRes.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		off := bytes.Index(replacedOptSrc, []byte("OPT_MODE_FAST = 1")) + 2
		if _, err := wsPre.Snapshot().PrepareRename("acme/opt.proto", off); err != nil {
			t.Fatalf("PrepareRename(BrandNewEnum.OPT_MODE_FAST) = %v, want nil (unrelated enum after deleting option schema)", err)
		}
	})

	t.Run("source_retention_subfields_and_allow_alias_enums", func(t *testing.T) {
		srcRetOpt := []byte(`edition = "2024";
package acme.v1;

import "google/protobuf/descriptor.proto";

export enum EnumA {
  A_ZERO = 0;
  SHARED_FAST = 1;
}

export enum EnumB {
  B_ZERO = 0;
}

export message OptHolder {
  EnumA field_a = 1;
  EnumB field_b = 2;
}

export enum AliasEnum {
  option allow_alias = true;
  ALIAS_ZERO = 0;
  ALIAS_PRIMARY = 1;
  ALIAS_SECONDARY = 1;
}

extend google.protobuf.MessageOptions {
  OptHolder holder_opt = 50004 [retention = RETENTION_SOURCE];
  AliasEnum alias_opt = 50005;
}
`)
		activeSrcRetOpt := bytes.Replace(srcRetOpt, []byte("export enum EnumB {\n  B_ZERO = 0;\n}"), []byte("export enum EnumB {\n  B_ZERO = 0;\n  SHARED_FAST = 2;\n}"), 1)
		for _, agg := range []bool{false, true} {
			optStmt := "  option (acme.v1.holder_opt).field_a = SHARED_FAST;\n"
			if agg {
				optStmt = "  option (acme.v1.holder_opt) = { field_a: SHARED_FAST };\n"
			}
			consumerSrc := []byte("edition = \"2024\";\npackage consumer.v1;\nimport \"acme/opt.proto\";\nexport message Item {\n" + optStmt + "  option (acme.v1.alias_opt) = ALIAS_SECONDARY;\n}\n")
			wsBuild, err := New(Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"acme/opt.proto":      srcRetOpt,
					"acme/consumer.proto": consumerSrc,
				}),
				Files:                  []string{"acme/opt.proto", "acme/consumer.proto"},
				IncludeStandardImports: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			preRes, err := wsBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{
				IncludeImports:      true,
				RetainSourceOptions: false,
			})
			if err != nil {
				t.Fatal(err)
			}
			var consumerRefs []protoreflect.FullName
			if cf, ok := preRes.Set().FileByPath("acme/consumer.proto"); ok {
				consumerRefs = cf.ReferencedSymbols()
			}
			strippedPreSet, err := descriptor.BuildFileDescriptorSet(preRes.DescriptorSet(), descriptor.BuildOptions{
				Annotations: map[string]*descriptor.SourceAnnotations{
					"acme/consumer.proto": {ReferencedSymbols: consumerRefs},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, preSet := range []*descriptor.Set{preRes.Set(), strippedPreSet} {
				wsPre, err := New(Options{
					Resolver:               source.MustNewMap(map[string][]byte{"acme/opt.proto": activeSrcRetOpt}),
					Files:                  []string{"acme/opt.proto"},
					Descriptors:            preSet,
					IncludeStandardImports: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				snap := wsPre.Snapshot()

				fldAOff := bytes.Index(activeSrcRetOpt, []byte("field_a = 1")) + 2
				if _, err := snap.PrepareRename("acme/opt.proto", fldAOff); !errors.Is(err, ErrReadOnly) {
					t.Fatalf("agg=%v PrepareRename(OptHolder.field_a) = %v, want ErrReadOnly", agg, err)
				}
				fldBOff := bytes.Index(activeSrcRetOpt, []byte("field_b = 2")) + 2
				if _, err := snap.PrepareRename("acme/opt.proto", fldBOff); err != nil {
					t.Fatalf("agg=%v PrepareRename(OptHolder.field_b) = %v, want nil", agg, err)
				}
				enumAOff := bytes.Index(activeSrcRetOpt, []byte("SHARED_FAST = 1")) + 2
				if _, err := snap.PrepareRename("acme/opt.proto", enumAOff); !errors.Is(err, ErrReadOnly) {
					t.Fatalf("agg=%v PrepareRename(EnumA.SHARED_FAST) = %v, want ErrReadOnly", agg, err)
				}
				enumBOff := bytes.Index(activeSrcRetOpt, []byte("SHARED_FAST = 2")) + 2
				if _, err := snap.PrepareRename("acme/opt.proto", enumBOff); err != nil {
					t.Fatalf("agg=%v PrepareRename(EnumB.SHARED_FAST) = %v, want nil", agg, err)
				}
				aliasPrimOff := bytes.Index(activeSrcRetOpt, []byte("ALIAS_PRIMARY = 1")) + 2
				if _, err := snap.PrepareRename("acme/opt.proto", aliasPrimOff); err != nil {
					t.Fatalf("agg=%v PrepareRename(AliasEnum.ALIAS_PRIMARY) = %v, want nil", agg, err)
				}
				aliasSecOff := bytes.Index(activeSrcRetOpt, []byte("ALIAS_SECONDARY = 1")) + 2
				if _, err := snap.PrepareRename("acme/opt.proto", aliasSecOff); !errors.Is(err, ErrReadOnly) {
					t.Fatalf("agg=%v PrepareRename(AliasEnum.ALIAS_SECONDARY) = %v, want ErrReadOnly", agg, err)
				}
				// Unmentioned option value schema types (OptHolder, EnumA, AliasEnum) MUST succeed (matching ReadOnlyFiles).
				for _, unmentionedType := range []string{"OptHolder {", "EnumA {", "AliasEnum {"} {
					tOff := bytes.Index(activeSrcRetOpt, []byte(unmentionedType)) + 2
					if _, err := snap.PrepareRename("acme/opt.proto", tOff); err != nil {
						t.Fatalf("agg=%v PrepareRename(%s) = %v, want nil (unmentioned option value schema type)", agg, unmentionedType, err)
					}
				}
			}
		}
	})

	t.Run("non_protobuf_any_type_url_and_wkt_clash_references", func(t *testing.T) {
		rawAnyConsumer := []byte(`edition = "2024";
package consumer.v1;

import "acme/opt.proto";

export message Item {
  option (acme.v1.any_opt) = {
    type_url: "https://example.com/acme.v1.Payload"
    value: "\x0a\x02hi\x10\x01"
  };
}
`)
		wsBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/opt.proto":      baseOptSrc,
				"acme/consumer.proto": rawAnyConsumer,
			}),
			Files:                  []string{"acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		preRes, err := wsBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{IncludeImports: true})
		if err != nil {
			t.Fatal(err)
		}
		wsPre, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/opt.proto": baseOptSrc}),
			Files:                  []string{"acme/opt.proto"},
			Descriptors:            preRes.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		payloadOff := bytes.Index(baseOptSrc, []byte("Payload {")) + 2
		if _, err := wsPre.Snapshot().PrepareRename("acme/opt.proto", payloadOff); err != nil {
			t.Fatalf("PrepareRename(Payload) with non-Protobuf Any type_url = %v, want nil", err)
		}
		secOff := bytes.Index(baseOptSrc, []byte("secret_field = 1")) + 2
		if _, err := wsPre.Snapshot().PrepareRename("acme/opt.proto", secOff); err != nil {
			t.Fatalf("PrepareRename(Payload.secret_field) with non-Protobuf Any type_url = %v, want nil", err)
		}

		// Direct-entry WKT via Snapshot.References (`compileAllVisiblePartial(true)`) with colliding `package google; message protobuf {}`:
		goodWKT := []byte("syntax = \"proto3\";\npackage app;\nimport \"google/protobuf/timestamp.proto\";\nmessage Event { google.protobuf.Timestamp at = 1; }\n")
		wsWKT, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_wkt_clash.proto": []byte("syntax = \"proto3\";\npackage google;\nmessage protobuf {}\n"),
				"b_wkt_good.proto":  goodWKT,
			}),
			Files:                  []string{"a_wkt_clash.proto", "b_wkt_good.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		tsOff := bytes.Index(goodWKT, []byte("Timestamp at")) + 2
		refs, err := wsWKT.Snapshot().References("b_wkt_good.proto", tsOff, true)
		if err != nil || len(refs) < 2 {
			t.Fatalf("References(google.protobuf.Timestamp) under colliding sibling = (%+v, %v), want >= 2 locations", refs, err)
		}

		// Proto2 group option subfield `(acme.v1.direct_grp_opt).sub_field` must NOT block renaming `Grp` (matching ReadOnlyFiles):
		grpOptSrc := []byte(`syntax = "proto2";
package acme.v1;

import "google/protobuf/descriptor.proto";

message Holder {
  optional group Grp = 1 {
    optional string sub_field = 1;
  }
}

extend google.protobuf.MessageOptions {
  optional Holder.Grp direct_grp_opt = 50002;
}
`)
		grpConsumerSrc := []byte(`syntax = "proto2";
package consumer.v1;

import "acme/opt.proto";

message Svc {
  option (acme.v1.direct_grp_opt).sub_field = "hello";
}
`)
		wsGrpBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/opt.proto":      grpOptSrc,
				"acme/consumer.proto": grpConsumerSrc,
			}),
			Files:                  []string{"acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		grpPreRes, err := wsGrpBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{IncludeImports: true})
		if err != nil {
			t.Fatal(err)
		}
		wsGrpPre, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/opt.proto": grpOptSrc}),
			Files:                  []string{"acme/opt.proto"},
			Descriptors:            grpPreRes.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		grpDeclOff := bytes.Index(grpOptSrc, []byte("Grp = 1")) + 1
		if _, err := wsGrpPre.Snapshot().PrepareRename("acme/opt.proto", grpDeclOff); err != nil {
			t.Fatalf("PrepareRename(group Grp) with option subfield consumer = %v, want nil", err)
		}

		// `map<string, EnumA>` inside `RETENTION_SOURCE` message option must protect `EnumA.SHARED_FAST` without blocking `EnumB.SHARED_FAST`:
		mapRetOptSrc := []byte(`edition = "2024";
package acme.v1;

import "google/protobuf/descriptor.proto";

export enum EnumA {
  A_ZERO = 0;
  SHARED_FAST = 1;
}

export enum EnumB {
  B_ZERO = 0;
}

export message OptHolder {
  map<string, EnumA> map_a = 1;
  EnumB field_b = 2;
}

extend google.protobuf.MessageOptions {
  OptHolder holder_opt = 50004 [retention = RETENTION_SOURCE];
}
`)
		mapRetConsumerSrc := []byte(`edition = "2024";
package consumer.v1;

import "acme/opt.proto";

export message Item {
  option (acme.v1.holder_opt) = {
    map_a: { key: "k", value: SHARED_FAST }
  };
}
`)
		wsMapBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/opt.proto":      mapRetOptSrc,
				"acme/consumer.proto": mapRetConsumerSrc,
			}),
			Files:                  []string{"acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		mapPreRes, err := wsMapBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{
			IncludeImports:      true,
			RetainSourceOptions: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		var mapConsumerRefs []protoreflect.FullName
		if cf, ok := mapPreRes.Set().FileByPath("acme/consumer.proto"); ok {
			mapConsumerRefs = cf.ReferencedSymbols()
		}
		strippedMapPreSet, err := descriptor.BuildFileDescriptorSet(mapPreRes.DescriptorSet(), descriptor.BuildOptions{
			Annotations: map[string]*descriptor.SourceAnnotations{
				"acme/consumer.proto": {ReferencedSymbols: mapConsumerRefs},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		activeMapRetOpt := bytes.Replace(mapRetOptSrc, []byte("export enum EnumB {\n  B_ZERO = 0;\n}"), []byte("export enum EnumB {\n  B_ZERO = 0;\n  SHARED_FAST = 2;\n}"), 1)
		for _, preSet := range []*descriptor.Set{mapPreRes.Set(), strippedMapPreSet} {
			wsMapPre, err := New(Options{
				Resolver:               source.MustNewMap(map[string][]byte{"acme/opt.proto": activeMapRetOpt}),
				Files:                  []string{"acme/opt.proto"},
				Descriptors:            preSet,
				IncludeStandardImports: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := wsMapPre.Snapshot().PrepareRename("acme/opt.proto", bytes.Index(activeMapRetOpt, []byte("SHARED_FAST = 1"))+2); !errors.Is(err, ErrReadOnly) {
				t.Fatalf("PrepareRename(EnumA.SHARED_FAST) via RETENTION_SOURCE map<string, EnumA> = %v, want ErrReadOnly", err)
			}
			if _, err := wsMapPre.Snapshot().PrepareRename("acme/opt.proto", bytes.Index(activeMapRetOpt, []byte("SHARED_FAST = 2"))+2); err != nil {
				t.Fatalf("PrepareRename(EnumB.SHARED_FAST) via RETENTION_SOURCE map<string, EnumA> = %v, want nil", err)
			}
		}

		// Single-file `.binpb` consumer (`IncludeImports: false, RetainSourceOptions: false`, no SourceAnnotations)
		// using `import option "acme/opt.proto"` with `RETENTION_RUNTIME` custom options leaves extension wire bytes
		// unhydrated in `*Options.ProtoReflect().GetUnknown()`, which must still block renaming referenced option symbols.
		rtOptSchemaSrc := []byte(`edition = "2024";
package acme.v1;

import "google/protobuf/descriptor.proto";

export enum OptMode {
  OPT_MODE_UNSPECIFIED = 0;
  OPT_MODE_FAST = 1;
}

export message OptHolder {
  OptMode mode = 1;
}

extend google.protobuf.MessageOptions {
  OptHolder holder_opt = 50004;
}
`)
		rtOptConsumerSrc := []byte(`edition = "2024";
package acme.app;

import option "acme/opt.proto";

export message Svc {
  option (acme.v1.holder_opt).mode = OPT_MODE_FAST;
}
`)
		wsRtOptBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/opt.proto":      rtOptSchemaSrc,
				"acme/consumer.proto": rtOptConsumerSrc,
			}),
			Files:                  []string{"acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		rtOptPreRes, err := wsRtOptBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{
			IncludeImports:      false,
			RetainSourceOptions: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		rawBinpbBytes, err := proto.Marshal(rtOptPreRes.DescriptorSet())
		if err != nil {
			t.Fatal(err)
		}
		var rawBinpbFDS descriptorpb.FileDescriptorSet
		if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(rawBinpbBytes, &rawBinpbFDS); err != nil {
			t.Fatal(err)
		}
		rawBinpbPreSet, err := descriptor.BuildFileDescriptorSet(&rawBinpbFDS, descriptor.BuildOptions{})
		if err != nil {
			t.Fatal(err)
		}
		wsRawBinpbPre, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/opt.proto": rtOptSchemaSrc}),
			Files:                  []string{"acme/opt.proto"},
			Descriptors:            rawBinpbPreSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, needle := range []string{"package acme.v1", "holder_opt = 50004", "mode = 1", "OPT_MODE_FAST = 1"} {
			off := bytes.Index(rtOptSchemaSrc, []byte(needle))
			if needle == "package acme.v1" {
				off += len("package acme.")
			} else {
				off += 2
			}
			if _, err := wsRawBinpbPre.Snapshot().PrepareRename("acme/opt.proto", off); !errors.Is(err, ErrReadOnly) {
				t.Fatalf("PrepareRename(%s) against unhydrated `import option` .binpb consumer = %v, want ErrReadOnly", needle, err)
			}
		}

		// Cross-file duplicate FullName in unimported workspace buffers (both z_new sorting after and a_new sorting before):
		// - Renaming the unimported duplicate away to a fresh name must SUCCEED (no false ErrReadOnly, no edits to consumer of b_opt.proto).
		// - Renaming the imported b_opt.proto symbol must return ErrReadOnly under both Descriptors and ReadOnlyFiles (and edit editable consumers).
		bOptFooSrc := []byte("edition = \"2024\";\npackage acme.v1;\nexport message Foo { int32 x = 1; }\n")
		unimpFooSrc := []byte("edition = \"2024\";\npackage acme.v1;\nexport message Foo {}\n")
		roFooConsumerSrc := []byte("edition = \"2024\";\npackage consumer.v1;\nimport \"acme/b_opt.proto\";\nexport message Use { acme.v1.Foo f = 1; }\n")
		editFooConsumerSrc := []byte("edition = \"2024\";\npackage edit.v1;\nimport \"acme/b_opt.proto\";\nexport message EditUse { acme.v1.Foo ef = 1; }\n")
		wsFooPreBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/b_opt.proto":    bOptFooSrc,
				"acme/consumer.proto": roFooConsumerSrc,
			}),
			Files:                  []string{"acme/b_opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		fooPreRes, err := wsFooPreBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{IncludeImports: false})
		if err != nil {
			t.Fatal(err)
		}
		for _, unimpPath := range []string{"acme/a_new.proto", "acme/z_new.proto"} {
			for _, usePrebuilt := range []bool{false, true} {
				filesMap := map[string][]byte{
					unimpPath:             unimpFooSrc,
					"acme/b_opt.proto":    bOptFooSrc,
					"acme/edit_use.proto": editFooConsumerSrc,
				}
				opts := Options{
					Files:                  []string{unimpPath, "acme/b_opt.proto", "acme/edit_use.proto"},
					IncludeStandardImports: true,
				}
				if usePrebuilt {
					opts.Descriptors = fooPreRes.Set()
				} else {
					filesMap["acme/consumer.proto"] = roFooConsumerSrc
					opts.ReadOnlyFiles = []string{"acme/consumer.proto"}
				}
				opts.Resolver = source.MustNewMap(filesMap)
				wsDup, err := New(opts)
				if err != nil {
					t.Fatal(err)
				}
				snapDup := wsDup.Snapshot()
				unimpFooOff := bytes.Index(unimpFooSrc, []byte("Foo")) + 1
				if _, err := snapDup.PrepareRename(unimpPath, unimpFooOff); err != nil {
					t.Fatalf("PrepareRename(unimported %s Foo, prebuilt=%v) = %v, want nil", unimpPath, usePrebuilt, err)
				}
				planUnimp, err := snapDup.Rename(unimpPath, unimpFooOff, "Bar")
				if err != nil {
					t.Fatalf("Rename(unimported %s Foo->Bar, prebuilt=%v) = %v, want nil", unimpPath, usePrebuilt, err)
				}
				if len(planUnimp.Changes["acme/edit_use.proto"]) != 0 {
					t.Fatalf("Rename(unimported %s Foo->Bar) falsely edited importer of b_opt.proto: %+v", unimpPath, planUnimp.Changes)
				}

				bFooOff := bytes.Index(bOptFooSrc, []byte("Foo")) + 1
				if _, err := snapDup.PrepareRename("acme/b_opt.proto", bFooOff); !errors.Is(err, ErrReadOnly) {
					t.Fatalf("PrepareRename(imported b_opt.proto Foo next to %s, prebuilt=%v) = %v, want ErrReadOnly", unimpPath, usePrebuilt, err)
				}
				if _, err := snapDup.Rename("acme/b_opt.proto", bFooOff, "Bar"); !errors.Is(err, ErrReadOnly) {
					t.Fatalf("Rename(imported b_opt.proto Foo->Bar next to %s, prebuilt=%v) = %v, want ErrReadOnly", unimpPath, usePrebuilt, err)
				}
			}

			// Without read-only consumer, renaming imported b_opt.proto Foo->Bar must edit acme/edit_use.proto even when a_new sorts earlier!
			wsEditOnly, err := New(Options{
				Resolver: source.MustNewMap(map[string][]byte{
					unimpPath:             unimpFooSrc,
					"acme/b_opt.proto":    bOptFooSrc,
					"acme/edit_use.proto": editFooConsumerSrc,
				}),
				Files:                  []string{unimpPath, "acme/b_opt.proto", "acme/edit_use.proto"},
				IncludeStandardImports: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			planImp, err := wsEditOnly.Snapshot().Rename("acme/b_opt.proto", bytes.Index(bOptFooSrc, []byte("Foo"))+1, "Bar")
			if err != nil {
				t.Fatalf("Rename(b_opt.proto Foo->Bar next to %s) = %v, want nil", unimpPath, err)
			}
			if len(planImp.Changes["acme/edit_use.proto"]) != 1 || len(planImp.Changes[unimpPath]) != 0 {
				t.Fatalf("Rename(b_opt.proto Foo->Bar next to %s) wrong Changes: %+v", unimpPath, planImp.Changes)
			}
		}

		// WKT References next to an unimported direct symbol collision (`package google.protobuf; message Timestamp {}`):
		bWKTGoodSrc := []byte("syntax = \"proto3\";\npackage app;\nimport \"google/protobuf/timestamp.proto\";\nmessage Event { google.protobuf.Timestamp at = 1; }\n")
		wsWKTSymClash, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_wkt_sym_clash.proto": []byte("syntax = \"proto3\";\npackage google.protobuf;\nmessage Timestamp { string fake = 1; }\n"),
				"b_wkt_good.proto":      bWKTGoodSrc,
			}),
			Files:                  []string{"a_wkt_sym_clash.proto", "b_wkt_good.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		wktSymRefs, err := wsWKTSymClash.Snapshot().References("b_wkt_good.proto", bytes.Index(bWKTGoodSrc, []byte("Timestamp"))+2, true)
		if err != nil || len(wktSymRefs) != 2 {
			t.Fatalf("References(Timestamp) with unimported google.protobuf.Timestamp clash = (%+v, %v), want 2 locations", wktSymRefs, err)
		}

		// Package PrepareRename parity between ReadOnlyFiles and Descriptors when read-only consumer only references option subfields / enum values:
		pkgOptOnlySrc := []byte("edition = \"2024\";\npackage acme.v1;\nexport enum OptMode { OPT_MODE_ZERO = 0; OPT_MODE_FAST = 1; }\nexport message OptHolder { OptMode mode = 1; }\n")
		pkgExtOnlySrc := []byte("edition = \"2024\";\npackage ext.v1;\nimport \"acme/opt.proto\";\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { acme.v1.OptHolder holder_opt = 50004; }\n")
		pkgConsumerSubOnly := []byte("edition = \"2024\";\npackage app.v1;\nimport \"acme/ext.proto\";\nimport \"acme/opt.proto\";\nexport message Svc { option (ext.v1.holder_opt).mode = OPT_MODE_FAST; }\n")
		wsPkgSubRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/opt.proto":      pkgOptOnlySrc,
				"acme/ext.proto":      pkgExtOnlySrc,
				"acme/consumer.proto": pkgConsumerSubOnly,
			}),
			Files:                  []string{"acme/opt.proto", "acme/ext.proto"},
			ReadOnlyFiles:          []string{"acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		pkgOff := bytes.Index(pkgOptOnlySrc, []byte("acme.v1")) + 2
		if _, err := wsPkgSubRO.Snapshot().PrepareRename("acme/opt.proto", pkgOff); err != nil {
			t.Fatalf("PrepareRename(package acme.v1) with option-subfield/enum-value-only ReadOnlyFiles consumer = %v, want nil", err)
		}
		if _, err := wsPkgSubRO.Snapshot().Rename("acme/opt.proto", pkgOff, "acme.v2"); err != nil {
			t.Fatalf("Rename(package acme.v1->acme.v2) with option-subfield/enum-value-only ReadOnlyFiles consumer = %v, want nil", err)
		}
	})

	t.Run("RenamePackageReadOnlyConsumerAndCompensatingCollisionAndWKTScope", func(t *testing.T) {
		// 1. Read-only file with invalid proto2 enum default `[default = RED]` against `"b.proto"` (`enum Color { BLUE = 0; }`)
		// must NOT block PrepareRename/Rename on `"a.proto"`'s `enum Color { RED = 0; }`.
		aEnumSrc := []byte("syntax = \"proto2\";\npackage acme;\nenum Color { RED = 0; }\n")
		bEnumSrc := []byte("syntax = \"proto2\";\npackage acme;\nenum Color { BLUE = 0; }\n")
		roBadDef := []byte("syntax = \"proto2\";\npackage app;\nimport \"acme/b.proto\";\nmessage M { optional acme.Color c = 1 [default = RED]; }\n")
		wsEnumDef, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/a.proto":  aEnumSrc,
				"acme/b.proto":  bEnumSrc,
				"acme/ro.proto": roBadDef,
			}),
			Files:         []string{"acme/a.proto", "acme/b.proto"},
			ReadOnlyFiles: []string{"acme/ro.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		redOff := bytes.Index(aEnumSrc, []byte("RED")) + 1
		if _, err := wsEnumDef.Snapshot().PrepareRename("acme/a.proto", redOff); err != nil {
			t.Fatalf("PrepareRename(a.proto RED) falsely blocked by invalid [default = RED] in ro.proto importing b.proto: %v", err)
		}

		// 2. RenamePackage("acme", "acme.v1") when ReadOnlyFiles `ro_sub.proto` (`package acme.v1;`) references `RootBox` unqualified from `package acme`
		// MUST refuse with ErrReadOnly (matching CheckRenamePackage, PrepareRename, and Options.Descriptors).
		rootPkgSrc := []byte("syntax = \"proto3\";\npackage acme;\nmessage RootBox {}\n")
		roSubPkgSrc := []byte("syntax = \"proto3\";\npackage acme.v1;\nimport \"acme/root.proto\";\nmessage Sub { RootBox b = 1; }\n")
		wsPkgRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/root.proto":   rootPkgSrc,
				"acme/ro_sub.proto": roSubPkgSrc,
			}),
			Files:         []string{"acme/root.proto"},
			ReadOnlyFiles: []string{"acme/ro_sub.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsPkgRO.Snapshot().RenamePackage("acme", "acme.v1"); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("RenamePackage(acme -> acme.v1) with referencing ReadOnlyFiles ro_sub.proto = %v, want ErrReadOnly", err)
		}

		// 3. RenamePackage("alpha", "beta") where moving `a.proto` (`package alpha; message sub {} message Shared {}`)
		// simultaneously resolves a pre-existing `alpha.sub` package-vs-symbol duplicate (-1 error) while creating a new
		// `beta.Shared` duplicate (+1 error) MUST refuse with ErrRenameConflict.
		wsCompCol, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"0_sub.proto":  []byte("syntax = \"proto3\";\npackage alpha.sub;\nmessage Leaf {}\n"),
				"0_beta.proto": []byte("syntax = \"proto3\";\npackage beta;\nmessage Shared { int32 id = 1; }\n"),
				"a_move.proto": []byte("syntax = \"proto3\";\npackage alpha;\nmessage sub {}\nmessage Shared { string name = 1; }\n"),
			}),
			Files: []string{"0_sub.proto", "0_beta.proto", "a_move.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsCompCol.Snapshot().RenamePackage("alpha", "beta"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenamePackage(alpha -> beta) with compensating error count and colliding beta.Shared = %v, want ErrRenameConflict", err)
		}

		// 4. Renaming a user symbol inside `package google.protobuf;` onto a canonical WKT symbol (`Timestamp`)
		// when `IncludeStandardImports: true` (even without importing `timestamp.proto`) MUST refuse with ErrRenameConflict.
		wktPkgUserSrc := []byte("syntax = \"proto3\";\npackage google.protobuf;\nmessage MyCustom {}\n")
		wsWKTRename, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"custom_wkt_pkg.proto": wktPkgUserSrc}),
			Files:                  []string{"custom_wkt_pkg.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		myCustomOff := bytes.Index(wktPkgUserSrc, []byte("MyCustom")) + 2
		if _, err := wsWKTRename.Snapshot().Rename("custom_wkt_pkg.proto", myCustomOff, "Timestamp"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(google.protobuf.MyCustom -> Timestamp) with IncludeStandardImports = %v, want ErrRenameConflict", err)
		}

		// 5. Renaming a user symbol inside `package google.protobuf.Value;` onto `"kind"` under `IncludeStandardImports: true`
		// MUST scan canonical WKTs (`google/protobuf/struct.proto` `oneof kind`, which is not indexed by `protoregistry.Files.FindDescriptorByName`)
		// and refuse with ErrRenameConflict.
		wktOneofColSrc := []byte("syntax = \"proto3\";\npackage google.protobuf.Value;\nmessage MyField {}\n")
		wsWKTOneof, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"custom_wkt_oneof.proto": wktOneofColSrc}),
			Files:                  []string{"custom_wkt_oneof.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		oneofColOff := bytes.Index(wktOneofColSrc, []byte("MyField")) + 2
		if _, err := wsWKTOneof.Snapshot().Rename("custom_wkt_oneof.proto", oneofColOff, "kind"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(google.protobuf.Value.MyField -> kind) colliding with WKT struct.proto oneof kind = %v, want ErrRenameConflict", err)
		}

		// 6. Canonical WKT `package pb` / `pb.file` / `pb.enumvalue` read-only and package-prefix collision protection:
		wsMyPB, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"my_pb.proto": []byte("syntax = \"proto3\";\npackage pb;\nmessage Foo {}\n")}),
			Files:                  []string{"my_pb.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := wsMyPB.Snapshot().CheckRenamePackage("pb"); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("CheckRenamePackage(pb) with IncludeStandardImports = %v, want ErrReadOnly", err)
		}
		if _, err := wsMyPB.Snapshot().RenamePackage("pb", "pb.v2"); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("RenamePackage(pb -> pb.v2) with IncludeStandardImports = %v, want ErrReadOnly", err)
		}
		if pbRefs, err := wsMyPB.Snapshot().ReferencesToSymbol("pb.GoFeatures", true); err != nil || len(pbRefs) == 0 {
			t.Fatalf("ReferencesToSymbol(pb.GoFeatures, true) = (%+v, %v), want WKT declaration", pbRefs, err)
		}

		wsToPB, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"foo_file.proto": []byte("syntax = \"proto3\";\npackage foo;\nmessage file {}\n")}),
			Files:                  []string{"foo_file.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsToPB.Snapshot().RenamePackage("foo", "pb"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenamePackage(foo -> pb) colliding with WKT package pb.file = %v, want ErrRenameConflict", err)
		}

		// 7. Renaming a symbol onto a canonical WKT package prefix (`google.protobuf`, `google.protobuf.compiler`)
		// or onto an existing workspace package under compensating `-1/+1` error counts MUST refuse with ErrRenameConflict.
		googlePkgSrc := []byte("syntax = \"proto3\";\npackage google;\nmessage Foo {}\n")
		googleProtobufPkgSrc := []byte("syntax = \"proto3\";\npackage google.protobuf;\nmessage Bar {}\n")
		wsWKTPkgPrefix, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"g_root.proto": googlePkgSrc,
				"gp_sub.proto": googleProtobufPkgSrc,
			}),
			Files:                  []string{"g_root.proto", "gp_sub.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsWKTPkgPrefix.Snapshot().Rename("g_root.proto", bytes.Index(googlePkgSrc, []byte("Foo"))+1, "protobuf"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(google.Foo -> protobuf) colliding with WKT package google.protobuf = %v, want ErrRenameConflict", err)
		}
		if _, err := wsWKTPkgPrefix.Snapshot().Rename("gp_sub.proto", bytes.Index(googleProtobufPkgSrc, []byte("Bar"))+1, "compiler"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(google.protobuf.Bar -> compiler) colliding with WKT package google.protobuf.compiler = %v, want ErrRenameConflict", err)
		}

		sub1MoveSrc := []byte("syntax = \"proto3\";\npackage p;\nmessage sub1 {}\n")
		wsSymPkgComp, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"0_s1.proto": []byte("syntax = \"proto3\";\npackage p.sub1;\nmessage L1 {}\n"),
				"1_s2.proto": []byte("syntax = \"proto3\";\npackage p.sub2;\nmessage L2 {}\n"),
				"a.proto":    sub1MoveSrc,
			}),
			Files: []string{"0_s1.proto", "1_s2.proto", "a.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsSymPkgComp.Snapshot().Rename("a.proto", bytes.Index(sub1MoveSrc, []byte("sub1"))+1, "sub2"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(p.sub1 -> sub2) onto existing package p.sub2 with compensating error count = %v, want ErrRenameConflict", err)
		}

		// 8. Prebuilt consumer referencing an editable RETENTION_SOURCE extension (via ReferencedSymbols) that is
		// temporarily unmaterialized (unresolved extendee) MUST still block Rename with ErrReadOnly even when an
		// earlier unimported prebuilt file wins FindDescriptorByName on the colliding symbol name.
		preBuildWS, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/edit.proto":         []byte("syntax = \"proto2\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { optional int32 my_ext = 50055 [retention = RETENTION_SOURCE]; }\n"),
				"acme/pre_consumer.proto": []byte("syntax = \"proto2\";\npackage app;\nimport \"acme/edit.proto\";\nmessage Box { option (acme.my_ext) = 7; }\n"),
				"other/unimp_pre.proto":   []byte("syntax = \"proto2\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.FieldOptions { optional int32 my_ext = 50056; }\n"),
			}),
			Files:                  []string{"other/unimp_pre.proto", "acme/edit.proto", "acme/pre_consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		preSetRes, err := preBuildWS.Snapshot().Compile([]string{"other/unimp_pre.proto", "acme/pre_consumer.proto"}, CompileOptions{
			IncludeImports:      true,
			RetainSourceOptions: false,
			Partial:             true,
		})
		if err != nil {
			t.Fatal(err)
		}
		brokenEditSrc := []byte("syntax = \"proto2\";\npackage acme;\nextend MissingExtendee { optional int32 my_ext = 50055; }\n")
		wsPreBrokenEdit, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/edit.proto": brokenEditSrc}),
			Files:                  []string{"acme/edit.proto"},
			Descriptors:            preSetRes.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		myExtOff := bytes.Index(brokenEditSrc, []byte("my_ext")) + 2
		if _, err := wsPreBrokenEdit.Snapshot().PrepareRename("acme/edit.proto", myExtOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(broken acme/edit.proto my_ext referenced by pre_consumer.proto next to unimp_pre.proto) = %v, want ErrReadOnly", err)
		}

		// 9. Wire-marshaled `.binpb` `Options.Descriptors` (where `ReferencedSymbols()` is empty) referencing a runtime-retained
		// extension in an editable file whose extension is temporarily unmaterialized (`extend MissingExtendee`) MUST still
		// refuse `PrepareRename` and `Rename` with `ErrReadOnly`.
		binpbBuildWS, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/edit.proto":         []byte("syntax = \"proto2\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { optional int32 my_ext = 50055; }\n"),
				"acme/pre_consumer.proto": []byte("syntax = \"proto2\";\npackage app;\nimport \"acme/edit.proto\";\nmessage Box { option (acme.my_ext) = 7; }\n"),
			}),
			Files:                  []string{"acme/edit.proto", "acme/pre_consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		binpbCompRes, err := binpbBuildWS.Snapshot().Compile([]string{"acme/pre_consumer.proto"}, CompileOptions{
			IncludeImports:      true,
			RetainSourceOptions: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		rawBinpb, err := proto.Marshal(binpbCompRes.DescriptorSet())
		if err != nil {
			t.Fatal(err)
		}
		wireFDS := &descriptorpb.FileDescriptorSet{}
		if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(rawBinpb, wireFDS); err != nil {
			t.Fatal(err)
		}
		binpbSet, err := descriptor.BuildFileDescriptorSet(wireFDS, descriptor.DefaultBuildOptions())
		if err != nil {
			t.Fatal(err)
		}
		wsBinpbBrokenEdit, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/edit.proto": brokenEditSrc}),
			Files:                  []string{"acme/edit.proto"},
			Descriptors:            binpbSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsBinpbBrokenEdit.Snapshot().PrepareRename("acme/edit.proto", myExtOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(broken acme/edit.proto my_ext referenced by wire .binpb pre_consumer.proto) = %v, want ErrReadOnly", err)
		}
		if _, err := wsBinpbBrokenEdit.Snapshot().Rename("acme/edit.proto", myExtOff, "my_ext_v2"); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("Rename(broken acme/edit.proto my_ext referenced by wire .binpb pre_consumer.proto) = %v, want ErrReadOnly", err)
		}

		// 10. Unimported `google.protobuf.FieldOptions` and unimported broken-extension subfields must NEVER hijack
		// built-in `[deprecated = true]` or imported `(opt.my_opt).secret` across `Definition` or `Rename`.
		rogueFOSrc := []byte("syntax = \"proto3\";\npackage google.protobuf;\nmessage FieldOptions {\n  bool deprecated = 1;\n}\n")
		cleanDepAppSrc := []byte("syntax = \"proto3\";\npackage app;\nmessage Sub {}\nmessage User {\n  Sub sub = 1 [deprecated = true];\n}\n")
		for _, includeStd := range []bool{false, true} {
			wsRogueFO, err := New(Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"a_rogue.proto": rogueFOSrc,
					"b_app.proto":   cleanDepAppSrc,
				}),
				Files:                  []string{"a_rogue.proto", "b_app.proto"},
				IncludeStandardImports: includeStd,
			})
			if err != nil {
				t.Fatal(err)
			}
			rogueDepOff := bytes.Index(rogueFOSrc, []byte("deprecated")) + 2
			newField := "lazy"
			if includeStd {
				newField = "custom_dep_flag"
			}
			roguePlan, err := wsRogueFO.Snapshot().Rename("a_rogue.proto", rogueDepOff, newField)
			if err != nil {
				t.Fatalf("Rename(a_rogue.proto FieldOptions.deprecated -> %s, includeStd=%v) = %v", newField, includeStd, err)
			}
			if len(roguePlan.Changes["b_app.proto"]) != 0 {
				t.Fatalf("Rename(unimported a_rogue.proto FieldOptions.deprecated, includeStd=%v) corrupted b_app.proto: %+v", includeStd, roguePlan.Changes)
			}
			if includeStd {
				appDepDefs, err := wsRogueFO.Snapshot().Definition("b_app.proto", bytes.Index(cleanDepAppSrc, []byte("deprecated"))+2)
				if err != nil || len(appDepDefs) != 1 || appDepDefs[0].File != "google/protobuf/descriptor.proto" {
					t.Fatalf("Definition(b_app.proto [deprecated = true]) = (%+v, %v), want google/protobuf/descriptor.proto", appDepDefs, err)
				}
			}
		}

		unimpOptBoxSrc := []byte("syntax = \"proto2\";\npackage opt;\nimport \"google/protobuf/descriptor.proto\";\nmessage Box { optional string secret = 1; }\nextend google.protobuf.MessageOptions { optional Box my_opt = 50001; }\n")
		brokenOptSrc := []byte("syntax = \"proto2\";\npackage opt;\nextend MissingExtendee { optional int32 my_opt = 50001; }\n")
		consumerBrokenOptSrc := []byte("syntax = \"proto2\";\npackage app;\nimport \"b_broken.proto\";\nmessage M { option (opt.my_opt).secret = \"x\"; }\n")
		wsBrokenOptSub, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_unimp.proto":  unimpOptBoxSrc,
				"b_broken.proto": brokenOptSrc,
				"c_app.proto":    consumerBrokenOptSrc,
			}),
			Files:                  []string{"a_unimp.proto", "b_broken.proto", "c_app.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		secretPlan, err := wsBrokenOptSub.Snapshot().Rename("a_unimp.proto", bytes.Index(unimpOptBoxSrc, []byte("secret"))+2, "renamed_secret")
		if err != nil {
			t.Fatalf("Rename(a_unimp.proto Box.secret) = %v", err)
		}
		if len(secretPlan.Changes["c_app.proto"]) != 0 {
			t.Fatalf("Rename(unimported a_unimp.proto Box.secret) corrupted c_app.proto: %+v", secretPlan.Changes)
		}

		// 11. Runtime `.binpb` with omitted placeholder `option_dependency` must NOT falsely block renaming an unimported message,
		// while `.binpb` Any `type_url` referencing a message inside a swallowed block or after a cross-kind duplicate MUST refuse with ErrReadOnly.
		anyPreWS, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/dep.proto":         []byte("edition = \"2024\";\npackage acme;\nexport message Payload { string id = 1; }\n"),
				"pre/stripped_opt.proto": []byte("edition = \"2024\";\npackage pre;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { string note = 50088 [retention = RETENTION_SOURCE]; }\n"),
				"pre/consumer.proto": []byte(`edition = "2024";
package pre;
import "acme/dep.proto";
import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";
import option "pre/stripped_opt.proto";
extend google.protobuf.MessageOptions {
  google.protobuf.Any payload_opt = 50089;
}
export message Use {
  option (note) = "stripped";
  option (payload_opt) = { [type.googleapis.com/acme.Payload]: { id: "v1" } };
}
`),
			}),
			Files:                  []string{"acme/dep.proto", "pre/stripped_opt.proto", "pre/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		anyPreComp, err := anyPreWS.Snapshot().Compile([]string{"pre/consumer.proto"}, CompileOptions{
			IncludeImports:      true,
			RetainSourceOptions: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		// Omit `pre/stripped_opt.proto` from wire FDS so `BuildFileDescriptorSet` materializes it as a placeholder OptionImport!
		fullFDS := anyPreComp.DescriptorSet()
		trimmedFDS := &descriptorpb.FileDescriptorSet{}
		for _, fdp := range fullFDS.GetFile() {
			if fdp.GetName() != "pre/stripped_opt.proto" {
				trimmedFDS.File = append(trimmedFDS.File, fdp)
			}
		}
		rawTrimmed, err := proto.Marshal(trimmedFDS)
		if err != nil {
			t.Fatal(err)
		}
		wireTrimmed := &descriptorpb.FileDescriptorSet{}
		if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(rawTrimmed, wireTrimmed); err != nil {
			t.Fatal(err)
		}
		anyPreSet, err := descriptor.BuildFileDescriptorSet(wireTrimmed, descriptor.DefaultBuildOptions())
		if err != nil {
			t.Fatal(err)
		}

		unimpPayloadSrc := []byte("edition = \"2024\";\npackage acme;\nexport message Payload { string other = 1; }\n")
		wsPlaceholderNoLeak, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/dep.proto":        []byte("edition = \"2024\";\npackage acme;\nexport message Replacement {}\n"),
				"unrelated/unimp.proto": unimpPayloadSrc,
			}),
			Files:                  []string{"acme/dep.proto", "unrelated/unimp.proto"},
			Descriptors:            anyPreSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsPlaceholderNoLeak.Snapshot().PrepareRename("unrelated/unimp.proto", bytes.Index(unimpPayloadSrc, []byte("Payload"))+2); err != nil {
			t.Fatalf("PrepareRename(unimported Payload when prebuilt consumer has placeholder option_dependency) = %v, want nil", err)
		}

		for _, brokenDepCase := range []string{
			"syntax = \"proto3\";\npackage acme;\nimport\nmessage Payload {\n  string id = 1;\n}\n",
			"syntax = \"proto3\";\npackage acme;\nmessage Broken {\n  string x =\n}\nmessage Payload {\n  string id = 1;\n}\n",
			"syntax = \"proto3\";\npackage acme;\nenum Payload { Z = 0; }\nmessage Payload {\n  string id = 1;\n}\n",
		} {
			wsSwallowedDep, err := New(Options{
				Resolver:               source.MustNewMap(map[string][]byte{"acme/dep.proto": []byte(brokenDepCase)}),
				Files:                  []string{"acme/dep.proto"},
				Descriptors:            anyPreSet,
				IncludeStandardImports: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			msgPayloadOff := bytes.Index([]byte(brokenDepCase), []byte("message Payload")) + len("message ") + 2
			if _, err := wsSwallowedDep.Snapshot().PrepareRename("acme/dep.proto", msgPayloadOff); !errors.Is(err, ErrReadOnly) {
				t.Fatalf("PrepareRename(acme/dep.proto message Payload under %q) = %v, want ErrReadOnly", brokenDepCase, err)
			}
		}

		// 12. ReadOnlyFiles buffer with a lexical parenthesized SymbolField reference in `oldPkg`
		// MUST refuse `CheckRenamePackage` and `PrepareRename` with `ErrReadOnly`, whereas an invalid
		// non-extension `option (acme.v1.ACTIVE)` in `ReadOnlyFiles` must NOT falsely bind `acme.v1`.
		editLexFldPkgSrc := []byte("syntax = \"proto2\";\npackage acme.v1;\nmessage Cfg { optional int32 val = 1; }\nenum Status { ACTIVE = 1; }\n")
		otherExtSrc := []byte("syntax = \"proto2\";\npackage other;\nimport \"google/protobuf/descriptor.proto\";\nimport \"acme/edit.proto\";\nextend google.protobuf.MessageOptions { optional acme.v1.Cfg cfg = 50001; }\n")
		roLexFldRefSrc := []byte("syntax = \"proto2\";\npackage app;\nimport \"acme/edit.proto\";\nimport \"other/ext.proto\";\nmessage Use { option (other.cfg).(acme.v1.Cfg.val) = 1; }\n")
		wsLexFldRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/edit.proto": editLexFldPkgSrc,
				"other/ext.proto": otherExtSrc,
				"app/ro.proto":    roLexFldRefSrc,
			}),
			Files:                  []string{"acme/edit.proto", "other/ext.proto"},
			ReadOnlyFiles:          []string{"app/ro.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := wsLexFldRO.Snapshot().CheckRenamePackage("acme.v1"); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("CheckRenamePackage(acme.v1) with lexical parenthesized field reference in ReadOnlyFiles = %v, want ErrReadOnly", err)
		}
		if _, err := wsLexFldRO.Snapshot().PrepareRename("acme/edit.proto", bytes.Index(editLexFldPkgSrc, []byte("acme.v1"))+2); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(package acme.v1) with lexical parenthesized field reference in ReadOnlyFiles = %v, want ErrReadOnly", err)
		}

		roInvalidEnumOptSrc := []byte("syntax = \"proto2\";\npackage app;\nimport \"acme/edit.proto\";\nmessage Bad { option (acme.v1.ACTIVE) = 1; }\n")
		wsInvalidEnumOptRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/edit.proto": editLexFldPkgSrc,
				"app/ro.proto":    roInvalidEnumOptSrc,
			}),
			Files:         []string{"acme/edit.proto"},
			ReadOnlyFiles: []string{"app/ro.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := wsInvalidEnumOptRO.Snapshot().CheckRenamePackage("acme.v1"); err != nil {
			t.Fatalf("CheckRenamePackage(acme.v1) with invalid option (acme.v1.ACTIVE) in ReadOnlyFiles = %v, want nil", err)
		}

		// 13. `Options.Descriptors` transitively containing `"google/protobuf/descriptor.proto"` under `IncludeStandardImports: true`
		// must NOT break built-in option resolution in files omitting `import "google/protobuf/descriptor.proto"`, and `option features.(ext)...`
		// chains must resolve and rename even when `"google/protobuf/descriptor.proto"` is shadowed or `IncludeStandardImports: false`.
		preOptBuildWS, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"pre/opt.proto": []byte("edition = \"2024\";\npackage pre;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { string tag = 50001; }\n"),
			}),
			Files:                  []string{"pre/opt.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		preOptComp, err := preOptBuildWS.Snapshot().Compile([]string{"pre/opt.proto"}, CompileOptions{IncludeImports: true})
		if err != nil {
			t.Fatal(err)
		}
		myFeatSrc := []byte("edition = \"2024\";\npackage acme.feat;\nimport \"google/protobuf/descriptor.proto\";\nexport message CustomFeat { bool fast_path = 1; }\nextend google.protobuf.FeatureSet { CustomFeat custom = 9991; }\n")
		appWithPreSrc := []byte("edition = \"2024\";\npackage app;\nimport \"my_feat.proto\";\noption features.field_presence = IMPLICIT;\noption features.(acme.feat.custom).fast_path = true;\nexport message User {\n  string name = 1 [deprecated = true];\n}\n")
		wsWithPreAndStd, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"my_feat.proto": myFeatSrc,
				"app.proto":     appWithPreSrc,
			}),
			Files:                  []string{"my_feat.proto", "app.proto"},
			Descriptors:            preOptComp.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		depDefs, err := wsWithPreAndStd.Snapshot().Definition("app.proto", bytes.Index(appWithPreSrc, []byte("deprecated"))+2)
		if err != nil || len(depDefs) != 1 || depDefs[0].File != "google/protobuf/descriptor.proto" {
			t.Fatalf("Definition(app.proto [deprecated = true] with Options.Descriptors) = (%+v, %v), want google/protobuf/descriptor.proto", depDefs, err)
		}
		fpDefs, err := wsWithPreAndStd.Snapshot().Definition("app.proto", bytes.Index(appWithPreSrc, []byte("fast_path"))+2)
		if err != nil || len(fpDefs) != 1 || fpDefs[0].File != "my_feat.proto" {
			t.Fatalf("Definition(app.proto features.(acme.feat.custom).fast_path) = (%+v, %v), want my_feat.proto", fpDefs, err)
		}

		stubDescSrc := []byte("edition = \"2024\";\npackage google.protobuf;\nexport message FeatureSet { extensions 1 to max; }\n")
		wsShadowedFeat, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"google/protobuf/descriptor.proto": stubDescSrc,
				"my_feat.proto":                    myFeatSrc,
				"app.proto":                        []byte("edition = \"2024\";\npackage app;\nimport \"my_feat.proto\";\noption features.(acme.feat.custom).fast_path = true;\n"),
			}),
			Files:                  []string{"google/protobuf/descriptor.proto", "my_feat.proto", "app.proto"},
			IncludeStandardImports: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		fpPlan, err := wsShadowedFeat.Snapshot().Rename("my_feat.proto", bytes.Index(myFeatSrc, []byte("fast_path"))+2, "turbo_path")
		if err != nil || len(fpPlan.Changes["app.proto"]) != 1 {
			t.Fatalf("Rename(fast_path -> turbo_path under IncludeStandardImports:false) = (%+v, %v), want 1 edit in app.proto", fpPlan, err)
		}

		// 14. Prebuilt `Options.Descriptors` consumer with `import option` (`option_dependency` only) must NOT treat
		// `Any` `type_url` `SymbolMessage` targets as runtime-visible in the option-only dependency (matching `ReadOnlyFiles`).
		optOnlyPayloadSrc := []byte("edition = \"2024\";\npackage acme;\nexport message Payload { string other = 1; }\n")
		rtOrigPayloadSrc := []byte("edition = \"2024\";\npackage acme;\nexport message Payload { string id = 1; }\n")
		preOptAnyConsumerSrc := []byte(`edition = "2024";
package pre;
import "acme/rt.proto";
import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";
import option "acme/opt.proto";
extend google.protobuf.MessageOptions {
  google.protobuf.Any payload_opt = 50089;
}
export message Use {
  option (payload_opt) = { [type.googleapis.com/acme.Payload]: { id: "1" } };
}
`)
		wsBuildOptAny, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/rt.proto":      rtOrigPayloadSrc,
				"acme/opt.proto":     []byte("edition = \"2024\";\npackage acme;\nexport message OptUnused {}\n"),
				"pre/consumer.proto": preOptAnyConsumerSrc,
			}),
			Files:                  []string{"acme/rt.proto", "acme/opt.proto", "pre/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		optAnyComp, err := wsBuildOptAny.Snapshot().Compile([]string{"pre/consumer.proto"}, CompileOptions{IncludeImports: true})
		if err != nil {
			t.Fatal(err)
		}
		wsOptOnlyAny, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/rt.proto":  []byte("edition = \"2024\";\npackage acme.moved;\nexport message Replacement {}\n"),
				"acme/opt.proto": optOnlyPayloadSrc,
			}),
			Files:                  []string{"acme/rt.proto", "acme/opt.proto"},
			Descriptors:            optAnyComp.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsOptOnlyAny.Snapshot().Rename("acme/opt.proto", bytes.Index(optOnlyPayloadSrc, []byte("Payload"))+2, "PayloadV2"); err != nil {
			t.Fatalf("Rename(option_dependency-only acme/opt.proto Payload) = %v, want nil", err)
		}
		if _, err := wsOptOnlyAny.Snapshot().RenamePackage("acme", "acme.v2"); err != nil {
			t.Fatalf("RenamePackage(option_dependency-only acme -> acme.v2) = %v, want nil", err)
		}

		// 15. Wire `.binpb` consumer with custom option tag in unknown bytes must still block renaming `b_edit.proto`'s extension
		// even when another file `a_other.proto` in the closure declares a colliding extension `FullName` on a different extendee/tag.
		bEditExtSrc := []byte("syntax = \"proto2\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { optional int32 my_ext = 50002; }\n")
		wsBuildCollWire, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/a_other.proto": []byte("syntax = \"proto2\";\npackage acme;\nmessage Unused {}\n"),
				"acme/b_edit.proto":  bEditExtSrc,
				"pre/consumer.proto": []byte("syntax = \"proto2\";\npackage pre;\nimport \"acme/a_other.proto\";\nimport \"acme/b_edit.proto\";\nmessage Use { option (acme.my_ext) = 42; }\n"),
			}),
			Files:                  []string{"acme/a_other.proto", "acme/b_edit.proto", "pre/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		collComp, err := wsBuildCollWire.Snapshot().Compile([]string{"pre/consumer.proto"}, CompileOptions{IncludeImports: true})
		if err != nil {
			t.Fatal(err)
		}
		rawCollBytes, err := proto.Marshal(collComp.DescriptorSet())
		if err != nil {
			t.Fatal(err)
		}
		wireCollFDS := &descriptorpb.FileDescriptorSet{}
		if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(rawCollBytes, wireCollFDS); err != nil {
			t.Fatal(err)
		}
		wireCollSet, err := descriptor.BuildFileDescriptorSet(wireCollFDS, descriptor.DefaultBuildOptions())
		if err != nil {
			t.Fatal(err)
		}
		wsCollWireEdit, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/a_other.proto": []byte("syntax = \"proto2\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.FieldOptions { optional int32 my_ext = 50001; }\n"),
				"acme/b_edit.proto":  bEditExtSrc,
			}),
			Files:                  []string{"acme/a_other.proto", "acme/b_edit.proto"},
			Descriptors:            wireCollSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsCollWireEdit.Snapshot().PrepareRename("acme/b_edit.proto", bytes.Index(bEditExtSrc, []byte("my_ext"))+2); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(b_edit.proto my_ext with colliding a_other.proto my_ext and wire .binpb consumer) = %v, want ErrReadOnly", err)
		}

		// 16. `RenamePackage` preserving a shared parent package prefix (`acme.v1` -> `acme.v3`) must NOT rewrite
		// unaffected partial relative references (`[v2.tag]`) in `ReadOnlyFiles`, while moving outside `acme.*` MUST refuse with `ErrReadOnly`.
		wsPartialRelPkgRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/box.proto":    []byte("syntax = \"proto2\";\npackage acme.v1;\nmessage Box { extensions 100 to 200; }\n"),
				"other/ext.proto":   []byte("syntax = \"proto2\";\npackage other;\nimport \"acme/box.proto\";\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { optional acme.v1.Box box_opt = 50001; }\n"),
				"acme/v2_ext.proto": []byte("syntax = \"proto2\";\npackage acme.v2;\nimport \"acme/box.proto\";\nextend acme.v1.Box { optional string tag = 100; }\n"),
				"app/ro.proto":      []byte("syntax = \"proto2\";\npackage app;\nimport \"other/ext.proto\";\nimport \"acme/v2_ext.proto\";\nmessage M { option (other.box_opt) = { [v2.tag]: \"hi\" }; }\n"),
			}),
			Files:                  []string{"acme/box.proto", "other/ext.proto", "acme/v2_ext.proto"},
			ReadOnlyFiles:          []string{"app/ro.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsPartialRelPkgRO.Snapshot().RenamePackage("acme.v1", "acme.v3"); err != nil {
			t.Fatalf("RenamePackage(acme.v1 -> acme.v3) with unaffected [v2.tag] in ReadOnlyFiles = %v, want nil", err)
		}
		if _, err := wsPartialRelPkgRO.Snapshot().RenamePackage("acme.v1", "moved.v3"); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("RenamePackage(acme.v1 -> moved.v3) breaking [v2.tag] in ReadOnlyFiles = %v, want ErrReadOnly", err)
		}

		// 17. Downgrading `import public "acme/legacy.proto"` in `"acme/opt.proto"` to private `import "acme/legacy.proto"`
		// must remove `"acme/legacy.proto"` from a prebuilt consumer's `RuntimeDeps` and `OptionDeps` (matching `ReadOnlyFiles`).
		legacyPubSrc := []byte("edition = \"2024\";\npackage acme.legacy;\nimport \"google/protobuf/descriptor.proto\";\nexport message LegacyMsg { string id = 1; }\nextend google.protobuf.MessageOptions { int32 my_ext = 50091; }\n")
		wsBuildDowngrade, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto": legacyPubSrc,
				"acme/opt.proto":    []byte("edition = \"2024\";\npackage acme.opt;\nimport public \"acme/legacy.proto\";\nexport message Facade {}\n"),
				"pre/use.proto":     []byte("edition = \"2024\";\npackage pre;\nimport \"acme/opt.proto\";\nimport \"google/protobuf/any.proto\";\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { google.protobuf.Any any_opt = 50092; }\nexport message Consumer {\n  option (acme.legacy.my_ext) = 7;\n  option (any_opt) = { [type.googleapis.com/acme.legacy.LegacyMsg]: { id: \"v\" } };\n}\n"),
			}),
			Files:                  []string{"acme/legacy.proto", "acme/opt.proto", "pre/use.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		downgradeComp, err := wsBuildDowngrade.Snapshot().Compile([]string{"pre/use.proto"}, CompileOptions{IncludeImports: true})
		if err != nil {
			t.Fatal(err)
		}
		wsDowngradedPriv, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto": legacyPubSrc,
				"acme/opt.proto":    []byte("edition = \"2024\";\npackage acme.opt;\nimport \"acme/legacy.proto\";\nexport message Facade {}\n"),
			}),
			Files:                  []string{"acme/legacy.proto", "acme/opt.proto"},
			Descriptors:            downgradeComp.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsDowngradedPriv.Snapshot().PrepareRename("acme/legacy.proto", bytes.Index(legacyPubSrc, []byte("LegacyMsg"))+2); err != nil {
			t.Fatalf("PrepareRename(private transitive LegacyMsg) = %v, want nil", err)
		}
		if _, err := wsDowngradedPriv.Snapshot().PrepareRename("acme/legacy.proto", bytes.Index(legacyPubSrc, []byte("my_ext"))+2); err != nil {
			t.Fatalf("PrepareRename(private transitive my_ext) = %v, want nil", err)
		}
		if _, err := wsDowngradedPriv.Snapshot().RenamePackage("acme.legacy", "acme.legacy2"); err != nil {
			t.Fatalf("RenamePackage(private transitive acme.legacy -> acme.legacy2) = %v, want nil", err)
		}

		// 18. `RenamePackage` must preserve relative partial qualification (`[v2.tag]` -> `[v3.tag]`, `v1.Account` -> `v2.Account`)
		// when shared prefixes remain intact, and emit leading `.` on non-bracketed full-package expansions when lexical scope shadows the root segment.
		wsBracketShadowEdit, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/box.proto":    []byte("syntax = \"proto2\";\npackage acme.v1;\nmessage acme {}\nmessage Box { extensions 100 to 200; }\n"),
				"other/ext.proto":   []byte("syntax = \"proto2\";\npackage other;\nimport \"acme/box.proto\";\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { optional acme.v1.Box box_opt = 50001; }\n"),
				"acme/v2_ext.proto": []byte("syntax = \"proto2\";\npackage acme.v2;\nimport \"acme/box.proto\";\nextend acme.v1.Box { optional string tag = 100; }\n"),
				"app/edit.proto":    []byte("syntax = \"proto2\";\npackage app;\nimport \"acme/box.proto\";\nimport \"other/ext.proto\";\nimport \"acme/v2_ext.proto\";\nmessage M { option (other.box_opt) = { [v2.tag]: \"hi\" }; }\n"),
			}),
			Files:                  []string{"acme/box.proto", "other/ext.proto", "acme/v2_ext.proto", "app/edit.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		brPlan, err := wsBracketShadowEdit.Snapshot().RenamePackage("acme.v2", "acme.v3")
		if err != nil {
			t.Fatalf("RenamePackage(acme.v2 -> acme.v3) with [v2.tag] inside Box with acme.v1.acme in scope = %v, want nil", err)
		}
		if edits := brPlan.Changes["app/edit.proto"]; len(edits) != 1 || edits[0].NewText != "v3" {
			t.Fatalf("RenamePackage(acme.v2 -> acme.v3) app/edit.proto edits = %+v, want single NewText=\"v3\"", edits)
		}

		wsRootShadowType, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a.proto": []byte("syntax = \"proto3\";\npackage acme.v1;\nmessage acme { string x = 1; }\nmessage beta { string x = 1; }\nmessage Account { string id = 1; }\nmessage Holder { v1.Account acc = 1; }\n"),
			}),
			Files: []string{"a.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		relTypePlan, err := wsRootShadowType.Snapshot().RenamePackage("acme.v1", "acme.v2")
		if err != nil {
			t.Fatalf("RenamePackage(acme.v1 -> acme.v2) with message acme in scope = %v, want nil", err)
		}
		if edits := relTypePlan.Changes["a.proto"]; len(edits) != 2 || edits[1].NewText != "v2" {
			t.Fatalf("RenamePackage(acme.v1 -> acme.v2) a.proto edits = %+v, want relative NewText=\"v2\"", edits)
		}
		rootTypePlan, err := wsRootShadowType.Snapshot().RenamePackage("acme.v1", "beta.v1")
		if err != nil {
			t.Fatalf("RenamePackage(acme.v1 -> beta.v1) with message beta in scope = %v, want nil", err)
		}
		if edits := rootTypePlan.Changes["a.proto"]; len(edits) != 2 || edits[1].NewText != ".beta.v1" {
			t.Fatalf("RenamePackage(acme.v1 -> beta.v1) a.proto edits = %+v, want rooted NewText=\".beta.v1\"", edits)
		}

		wsScopeMoveShadow, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a.proto": []byte("syntax = \"proto3\";\npackage beta.v1;\nmessage Account { string id = 1; }\n"),
				"b.proto": []byte("syntax = \"proto3\";\npackage beta.v2;\nimport \"a.proto\";\nmessage beta { string x = 1; }\nmessage Use { v1.Account acc = 1; }\n"),
			}),
			Files: []string{"a.proto", "b.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsScopeMoveShadow.Snapshot().RenamePackage("beta.v2", "gamma.v2"); err != nil {
			t.Fatalf("RenamePackage(beta.v2 -> gamma.v2) qualifying v1.Account under message beta shadow = %v, want nil", err)
		}

		// 19. Duplicate secondary `package` declarations must not overwrite a file's first-wins effective package
		// or falsely classify non-moving files as `movingFiles`.
		wsDupPkgColl, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_first.proto":  []byte("syntax = \"proto3\";\npackage beta.sub;\npackage decoy;\n"),
				"b_other.proto":  []byte("syntax = \"proto3\";\npackage alpha.sub;\n"),
				"z_moving.proto": []byte("syntax = \"proto3\";\npackage alpha;\nmessage sub {}\n"),
			}),
			Files: []string{"a_first.proto", "b_other.proto", "z_moving.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsDupPkgColl.Snapshot().RenamePackage("alpha", "beta"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenamePackage(alpha -> beta) colliding with first-wins package beta.sub = %v, want ErrRenameConflict", err)
		}

		// 20. Enum and Service declarations act as C++ scope aggregates during post-rename shadowing checks,
		// and non-moving lexical references shadowed by `newPkg` (full-package unrooted, partial shared-prefix,
		// packageless global, and non-moving caller importing a moving dependency) must be re-qualified or root-escaped.
		wsEnumSvcShadow, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dep.proto":    []byte("syntax = \"proto3\";\npackage acme.v1;\nmessage Account {}\n"),
				"caller.proto": []byte("syntax = \"proto3\";\npackage app;\nimport \"dep.proto\";\nservice gamma {}\nmessage Outer {\n  enum beta { BETA_ZERO = 0; }\n  acme.v1.Account acc = 1;\n}\nmessage Top { acme.v1.Account top_acc = 1; }\n"),
			}),
			Files: []string{"dep.proto", "caller.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsEnumSvcShadow.Snapshot().RenamePackage("acme.v1", "beta.v1"); err != nil {
			t.Fatalf("RenamePackage(acme.v1 -> beta.v1) with enum beta shadow = %v, want nil", err)
		}
		if _, err := wsEnumSvcShadow.Snapshot().RenamePackage("acme.v1", "gamma.v1"); err != nil {
			t.Fatalf("RenamePackage(acme.v1 -> gamma.v1) with service gamma shadow = %v, want nil", err)
		}

		// (a) Moving file with already full-package unrooted ref (`other.Shared`).
		wsNonMovingFullShadow, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"other.proto": []byte("syntax = \"proto3\";\npackage other;\nmessage Shared {}\n"),
				"app.proto":   []byte("syntax = \"proto3\";\npackage acme;\nimport \"other.proto\";\nmessage User { other.Shared s = 1; }\n"),
			}),
			Files: []string{"other.proto", "app.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsNonMovingFullShadow.Snapshot().RenamePackage("acme", "acme.other"); err != nil {
			t.Fatalf("RenamePackage(acme -> acme.other) with other.Shared = %v, want nil", err)
		}

		// (b) Moving file with partial relative ref where both oldPkg and newPkg share `"acme"`.
		wsNonMovingPartialShadow, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"common.proto": []byte("syntax = \"proto3\";\npackage acme.common;\nmessage Shared {}\n"),
				"app.proto":    []byte("syntax = \"proto3\";\npackage acme.v1;\nimport \"common.proto\";\nmessage User { common.Shared s = 1; }\n"),
			}),
			Files: []string{"common.proto", "app.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsNonMovingPartialShadow.Snapshot().RenamePackage("acme.v1", "acme.v1.common"); err != nil {
			t.Fatalf("RenamePackage(acme.v1 -> acme.v1.common) with common.Shared = %v, want nil", err)
		}

		// (c) Moving file referencing packageless target (`Global.Sub` and `rpc Call(Global) returns (Global)`).
		wsPackagelessShadow, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"global.proto": []byte("syntax = \"proto3\";\nmessage Global { message Sub {} }\n"),
				"app.proto":    []byte("syntax = \"proto3\";\npackage acme;\nimport \"global.proto\";\nmessage User { Global.Sub s = 1; }\nservice Svc { rpc Call(Global) returns (Global); }\n"),
			}),
			Files: []string{"global.proto", "app.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsPackagelessShadow.Snapshot().RenamePackage("acme", "acme.Global"); err != nil {
			t.Fatalf("RenamePackage(acme -> acme.Global) with packageless Global/Global.Sub = %v, want nil", err)
		}

		// (d) Non-moving caller importing a moving dependency (`dep_old -> acme.other` shadowing `other.Shared` in `package acme.sub`).
		wsNonMovingCallerEdit, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"other.proto":  []byte("syntax = \"proto3\";\npackage other;\nmessage Shared {}\n"),
				"dep.proto":    []byte("syntax = \"proto3\";\npackage dep_old;\nmessage Dep {}\n"),
				"caller.proto": []byte("syntax = \"proto3\";\npackage acme.sub;\nimport \"other.proto\";\nimport \"dep.proto\";\nmessage User { other.Shared s = 1; dep_old.Dep d = 2; }\n"),
			}),
			Files: []string{"other.proto", "dep.proto", "caller.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsNonMovingCallerEdit.Snapshot().RenamePackage("dep_old", "acme.other"); err != nil {
			t.Fatalf("RenamePackage(dep_old -> acme.other) with editable non-moving caller.proto = %v, want nil", err)
		}
		wsNonMovingCallerRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"other.proto":  []byte("syntax = \"proto3\";\npackage other;\nmessage Shared {}\n"),
				"dep.proto":    []byte("syntax = \"proto3\";\npackage dep_old;\nmessage Dep {}\n"),
				"caller.proto": []byte("syntax = \"proto3\";\npackage acme.sub;\nimport \"other.proto\";\nimport \"dep.proto\";\nmessage User { other.Shared s = 1; }\n"),
			}),
			Files:         []string{"other.proto", "dep.proto"},
			ReadOnlyFiles: []string{"caller.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsNonMovingCallerRO.Snapshot().RenamePackage("dep_old", "acme.other"); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("RenamePackage(dep_old -> acme.other) breaking read-only caller.proto = %v, want ErrReadOnly", err)
		}

		// 21. `prebuiltScopeSchemaOnly` extensions must NOT hijack `(extendee, field_number)` resolution over
		// `optionExtPaths` (`RuntimeDeps ∪ OptionDeps`) when unmarshaling unknown wire option bytes in `walkPrebuiltDescriptorReferences`.
		privExtSrc := []byte("edition = \"2024\";\npackage acme.priv;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { string secret_tag = 50001; }\n")
		midPrivSrc := []byte("edition = \"2024\";\npackage acme.mid;\nimport \"priv_ext.proto\";\nexport message MidMsg {}\n")
		realExtSrc := []byte("edition = \"2024\";\npackage acme.real;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { string public_tag = 50001; }\n")
		wsBuildPrivTagHijack, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"priv_ext.proto": privExtSrc,
				"mid.proto":      midPrivSrc,
				"real_ext.proto": realExtSrc,
				"consumer.proto": []byte("edition = \"2024\";\npackage acme.app;\nimport \"mid.proto\";\nimport option \"real_ext.proto\";\nexport message AppMsg { option (acme.real.public_tag) = \"v\"; acme.mid.MidMsg m = 1; }\n"),
			}),
			Files:                  []string{"priv_ext.proto", "mid.proto", "real_ext.proto", "consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		privHijackComp, err := wsBuildPrivTagHijack.Snapshot().Compile([]string{"consumer.proto"}, CompileOptions{IncludeImports: true})
		if err != nil {
			t.Fatal(err)
		}
		rawHijackFDS := &descriptorpb.FileDescriptorSet{}
		for _, fdp := range privHijackComp.DescriptorSet().GetFile() {
			if fdp.GetName() != "real_ext.proto" {
				rawHijackFDS.File = append(rawHijackFDS.File, fdp)
			}
		}
		rawHijackBytes, err := proto.Marshal(rawHijackFDS)
		if err != nil {
			t.Fatal(err)
		}
		wireHijackFDS := &descriptorpb.FileDescriptorSet{}
		if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(rawHijackBytes, wireHijackFDS); err != nil {
			t.Fatal(err)
		}
		wireHijackSet, err := descriptor.BuildFileDescriptorSet(wireHijackFDS, descriptor.DefaultBuildOptions())
		if err != nil {
			t.Fatal(err)
		}
		wsPrivTagHijack, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"priv_ext.proto": privExtSrc,
				"mid.proto":      midPrivSrc,
				"real_ext.proto": realExtSrc,
			}),
			Files:                  []string{"priv_ext.proto", "mid.proto", "real_ext.proto"},
			Descriptors:            wireHijackSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsPrivTagHijack.Snapshot().PrepareRename("real_ext.proto", bytes.Index(realExtSrc, []byte("public_tag"))+2); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(real_ext.proto public_tag) with private transitive #50001 = %v, want ErrReadOnly", err)
		}

		// Also verify `Any` option payload unpacking (`walkOptionsMsg` line 2303) prioritizes `optionExtPaths` over `prebuiltScopeSchemaOnly`.
		anyBoxSrc := []byte("syntax = \"proto2\";\npackage acme.box;\nmessage Box { extensions 100 to 200; }\n")
		anyPrivExtSrc := []byte("syntax = \"proto2\";\npackage acme.priv;\nimport \"box.proto\";\nextend acme.box.Box { optional string secret_tag = 150; }\n")
		anyMidSrc := []byte("syntax = \"proto2\";\npackage acme.mid;\nimport \"priv_ext.proto\";\nmessage MidMsg {}\n")
		anyRealExtSrc := []byte("syntax = \"proto2\";\npackage acme.real;\nimport \"box.proto\";\nextend acme.box.Box { optional string public_tag = 150; }\n")
		wsBuildAnyTagHijack, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"box.proto":      anyBoxSrc,
				"priv_ext.proto": anyPrivExtSrc,
				"mid.proto":      anyMidSrc,
				"real_ext.proto": anyRealExtSrc,
				"consumer.proto": []byte("edition = \"2024\";\npackage acme.app;\nimport \"box.proto\";\nimport \"mid.proto\";\nimport \"google/protobuf/any.proto\";\nimport \"google/protobuf/descriptor.proto\";\nimport option \"real_ext.proto\";\nextend google.protobuf.MessageOptions { google.protobuf.Any any_opt = 50077; }\nexport message AppMsg {\n  option (any_opt) = { [type.googleapis.com/acme.box.Box]: { [acme.real.public_tag]: \"v\" } };\n  acme.mid.MidMsg m = 1;\n}\n"),
			}),
			Files:                  []string{"box.proto", "priv_ext.proto", "mid.proto", "real_ext.proto", "consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		anyHijackComp, err := wsBuildAnyTagHijack.Snapshot().Compile([]string{"consumer.proto"}, CompileOptions{IncludeImports: true})
		if err != nil {
			t.Fatal(err)
		}
		wsAnyTagHijack, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"box.proto":      anyBoxSrc,
				"priv_ext.proto": anyPrivExtSrc,
				"mid.proto":      anyMidSrc,
				"real_ext.proto": anyRealExtSrc,
			}),
			Files:                  []string{"box.proto", "priv_ext.proto", "mid.proto", "real_ext.proto"},
			Descriptors:            anyHijackComp.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsAnyTagHijack.Snapshot().PrepareRename("real_ext.proto", bytes.Index(anyRealExtSrc, []byte("public_tag"))+2); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(real_ext.proto public_tag inside Any payload) with private transitive #150 = %v, want ErrReadOnly", err)
		}

		// 22. Enum field `[default = VAL]` in a prebuilt consumer must NOT block renaming `VAL` when the intermediate
		// dependency downgraded `import public` of the enum's file to a private `import` (matching `ReadOnlyFiles`).
		defEnumSrc := []byte("edition = \"2024\";\npackage acme.v1;\nexport enum LegacyMode { LEGACY_ZERO = 0; SHARED_VAL = 1; }\n")
		wsBuildDefDrift, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto":   defEnumSrc,
				"acme/opt.proto":      []byte("edition = \"2024\";\npackage acme.v1;\nimport public \"acme/legacy.proto\";\nexport message Facade {}\n"),
				"acme/consumer.proto": []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/opt.proto\";\nexport message Svc { acme.v1.LegacyMode f = 1 [default = SHARED_VAL]; }\n"),
			}),
			Files:                  []string{"acme/legacy.proto", "acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defDriftComp, err := wsBuildDefDrift.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{IncludeImports: false})
		if err != nil {
			t.Fatal(err)
		}
		wsDefDrift, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto": defEnumSrc,
				"acme/opt.proto":    []byte("edition = \"2024\";\npackage acme.v1;\nimport \"acme/legacy.proto\";\nexport message Facade {}\n"),
			}),
			Files:                  []string{"acme/legacy.proto", "acme/opt.proto"},
			Descriptors:            defDriftComp.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsDefDrift.Snapshot().PrepareRename("acme/legacy.proto", bytes.Index(defEnumSrc, []byte("SHARED_VAL"))+2); err != nil {
			t.Fatalf("PrepareRename(private transitive enum default SHARED_VAL) = %v, want nil", err)
		}

		// 23. Swallowed declaration (`import\nexport message LegacyMsg`) must remain visible in language-intelligence
		// partial symbol tables so ReadOnlyFiles blocks renaming `LegacyMsg` (matching prebuilt Descriptors) and editable
		// cross-file Rename updates downstream references instead of corrupting them.
		swallowedLegacySrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport\nexport message LegacyMsg { string id = 1; }\n")
		swallowedOptSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport public \"acme/legacy.proto\";\nexport message Facade {}\n")
		swallowedConsumerSrc := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/opt.proto\";\nexport message Svc { acme.v1.LegacyMsg m = 1; }\n")
		wsSwallowedRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto":   swallowedLegacySrc,
				"acme/opt.proto":      swallowedOptSrc,
				"acme/consumer.proto": swallowedConsumerSrc,
			}),
			Files:                  []string{"acme/legacy.proto", "acme/opt.proto"},
			ReadOnlyFiles:          []string{"acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		swallowedOff := bytes.Index(swallowedLegacySrc, []byte("LegacyMsg")) + 2
		if _, err := wsSwallowedRO.Snapshot().PrepareRename("acme/legacy.proto", swallowedOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(swallowed LegacyMsg with ReadOnlyFiles consumer) = %v, want ErrReadOnly", err)
		}
		wsSwallowedEdit, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto":   swallowedLegacySrc,
				"acme/opt.proto":      swallowedOptSrc,
				"acme/consumer.proto": swallowedConsumerSrc,
			}),
			Files:                  []string{"acme/legacy.proto", "acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		swallowedPlan, err := wsSwallowedEdit.Snapshot().Rename("acme/legacy.proto", swallowedOff, "RenamedLegacyMsg")
		if err != nil {
			t.Fatalf("Rename(swallowed LegacyMsg across editable consumer) = %v, want nil", err)
		}
		if len(swallowedPlan.Changes["acme/consumer.proto"]) == 0 {
			t.Fatalf("Rename(swallowed LegacyMsg) failed to update acme/consumer.proto: %+v", swallowedPlan.Changes)
		}

		// 24. Cross-kind duplicate declaration (`export enum LegacyMsg` before `export message LegacyMsg` or `local message LegacyMsg`)
		// referenced by an `[type.googleapis.com/...]` Any option literal in `ReadOnlyFiles` MUST refuse renaming the message with
		// `ErrReadOnly` (matching prebuilt `Descriptors`, since cross-file `SymbolVisibility` does not restrict `Any` payloads) while
		// leaving `export enum LegacyMsg` renameable; by contrast, a `ReadOnlyFiles` RPC/field type reference enforces cross-file
		// `SymbolVisibility` so `local message LegacyMsg` after `export enum LegacyMsg` remains renameable there.
		anyOptConsumerSrc := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/opt.proto\";\nimport \"google/protobuf/any.proto\";\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { google.protobuf.Any any_opt = 50099; }\nexport message Svc {\n  option (any_opt) = { [type.googleapis.com/acme.v1.LegacyMsg]: { id: \"x\" } };\n}\n")
		dupKindExportLegacy := []byte("edition = \"2024\";\npackage acme.v1;\nexport enum LegacyMsg { DUP_ZERO = 0; }\nexport message LegacyMsg { string id = 1; }\n")
		wsDupKindAnyRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto":   dupKindExportLegacy,
				"acme/opt.proto":      swallowedOptSrc,
				"acme/consumer.proto": anyOptConsumerSrc,
			}),
			Files:                  []string{"acme/legacy.proto", "acme/opt.proto"},
			ReadOnlyFiles:          []string{"acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		firstDupEnumOff := bytes.Index(dupKindExportLegacy, []byte("export enum LegacyMsg")) + len("export enum ") + 2
		secondExportMsgOff := bytes.Index(dupKindExportLegacy, []byte("export message LegacyMsg")) + len("export message ") + 2
		if _, err := wsDupKindAnyRO.Snapshot().PrepareRename("acme/legacy.proto", firstDupEnumOff); err != nil {
			t.Fatalf("PrepareRename(export enum LegacyMsg before export message LegacyMsg with ReadOnlyFiles Any consumer) = %v, want nil", err)
		}
		if _, err := wsDupKindAnyRO.Snapshot().PrepareRename("acme/legacy.proto", secondExportMsgOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(export message LegacyMsg after enum LegacyMsg with ReadOnlyFiles Any consumer) = %v, want ErrReadOnly", err)
		}
		dupKindLocalLegacy := []byte("edition = \"2024\";\npackage acme.v1;\nexport enum LegacyMsg { DUP_ZERO = 0; }\nlocal message LegacyMsg { string id = 1; }\n")
		wsDupKindLocalAnyRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto":   dupKindLocalLegacy,
				"acme/opt.proto":      swallowedOptSrc,
				"acme/consumer.proto": anyOptConsumerSrc,
			}),
			Files:                  []string{"acme/legacy.proto", "acme/opt.proto"},
			ReadOnlyFiles:          []string{"acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		secondLocalMsgOff := bytes.Index(dupKindLocalLegacy, []byte("local message LegacyMsg")) + len("local message ") + 2
		if _, err := wsDupKindLocalAnyRO.Snapshot().PrepareRename("acme/legacy.proto", secondLocalMsgOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(local message LegacyMsg after enum LegacyMsg with ReadOnlyFiles Any consumer) = %v, want ErrReadOnly", err)
		}
		rpcTypeConsumerSrc := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/opt.proto\";\nservice Api { rpc Call(acme.v1.LegacyMsg) returns (acme.v1.LegacyMsg); }\n")
		wsDupKindLocalRPCRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto":   dupKindLocalLegacy,
				"acme/opt.proto":      swallowedOptSrc,
				"acme/consumer.proto": rpcTypeConsumerSrc,
			}),
			Files:                  []string{"acme/legacy.proto", "acme/opt.proto"},
			ReadOnlyFiles:          []string{"acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsDupKindLocalRPCRO.Snapshot().PrepareRename("acme/legacy.proto", secondLocalMsgOff); err != nil {
			t.Fatalf("PrepareRename(local message LegacyMsg after enum LegacyMsg with ReadOnlyFiles RPC consumer) = %v, want nil", err)
		}

		// 25. Identity self-rename (`Rename` / `RenameSymbol` with `newName == oldName`) and
		// conflicting rename (`ErrReadOnly` precedence over `ErrRenameConflict`) on messages and
		// Proto2 groups referenced by `ReadOnlyFiles` or `Options.Descriptors` MUST return `ErrReadOnly`.
		grpDefSrc := []byte("syntax = \"proto2\";\npackage acme.v1;\nmessage Existing {}\nmessage Account {\n  optional group Item = 1 { optional int32 x = 1; }\n  optional int32 Other = 2;\n}\n")
		grpROConsumerSrc := []byte("syntax = \"proto2\";\npackage vendor;\nimport \"acme/def.proto\";\nmessage Holder {\n  optional acme.v1.Account acc = 1;\n  optional acme.v1.Account.Item it = 2;\n}\n")
		wsGrpRO, err := New(Options{
			Resolver:      source.MustNewMap(map[string][]byte{"acme/def.proto": grpDefSrc, "vendor/ro.proto": grpROConsumerSrc}),
			Files:         []string{"acme/def.proto"},
			ReadOnlyFiles: []string{"vendor/ro.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		grpPreComp, err := wsGrpRO.Snapshot().Compile([]string{"vendor/ro.proto"}, CompileOptions{IncludeImports: true})
		if err != nil {
			t.Fatal(err)
		}
		wsGrpPre, err := New(Options{
			Resolver:    source.MustNewMap(map[string][]byte{"acme/def.proto": grpDefSrc}),
			Files:       []string{"acme/def.proto"},
			Descriptors: grpPreComp.Set(),
		})
		if err != nil {
			t.Fatal(err)
		}
		accOff := bytes.Index(grpDefSrc, []byte("Account")) + 2
		itemOff := bytes.Index(grpDefSrc, []byte("Item")) + 2
		for label, snap := range map[string]*Snapshot{"ReadOnlyFiles": wsGrpRO.Snapshot(), "Descriptors": wsGrpPre.Snapshot()} {
			for _, tc := range []struct {
				desc string
				err  error
			}{
				{"Rename(Account -> Account)", func() error { _, e := snap.Rename("acme/def.proto", accOff, "Account"); return e }()},
				{"RenameSymbol(Account -> Account)", func() error { _, e := snap.RenameSymbol("acme.v1.Account", "Account"); return e }()},
				{"Rename(Account -> Existing)", func() error { _, e := snap.Rename("acme/def.proto", accOff, "Existing"); return e }()},
				{"Rename(group Item -> Item)", func() error { _, e := snap.Rename("acme/def.proto", itemOff, "Item"); return e }()},
				{"RenameSymbol(group Item -> Item)", func() error { _, e := snap.RenameSymbol("acme.v1.Account.Item", "Item"); return e }()},
				{"Rename(group Item -> Other)", func() error { _, e := snap.Rename("acme/def.proto", itemOff, "Other"); return e }()},
			} {
				if !errors.Is(tc.err, ErrReadOnly) {
					t.Fatalf("%s %s = %v, want ErrReadOnly", label, tc.desc, tc.err)
				}
			}
		}

		// 26. Semantically invalid `option features = { [nonexistent.ext]: 1 default_symbol_visibility: EXPORT_ALL }`
		// under Edition 2026 (`STRICT` default) must use compiler-resolved `FeatureSet` visibility on cross-kind
		// duplicate CST fallbacks (`isCSTDeclVisibleToCaller`), and cross-kind duplicate declarations on `extend`,
		// `rpc`, `(ext)`, and `[ext]` slots must bind strictly to the matching `SymbolMessage` / `SymbolExtension`
		// declaration rather than silently rewriting onto the shadowing `enum`.
		ed26InvalidFeatLegacy := []byte("edition = \"2026\";\npackage acme.v1;\noption features = {\n  [nonexistent.ext]: 1\n  default_symbol_visibility: EXPORT_ALL\n};\nexport enum LegacyMsg { DUP_ZERO = 0; }\nmessage LegacyMsg { string id = 1; }\n")
		ed26PreFieldConsumer := []byte("edition = \"2026\";\npackage acme.app;\nimport \"acme/legacy.proto\";\nexport message Svc { acme.v1.LegacyMsg m = 1; }\n")
		ed26ValidLegacy := []byte("edition = \"2026\";\npackage acme.v1;\nexport message LegacyMsg { string id = 1; }\n")
		wsEd26Build, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto":   ed26ValidLegacy,
				"acme/consumer.proto": ed26PreFieldConsumer,
			}),
			Files:                  []string{"acme/legacy.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		ed26PreComp, err := wsEd26Build.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{IncludeImports: true})
		if err != nil {
			t.Fatal(err)
		}
		ed26LocalMsgOff := bytes.Index(ed26InvalidFeatLegacy, []byte("message LegacyMsg")) + len("message ") + 2
		wsEd26Pre, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/legacy.proto": ed26InvalidFeatLegacy}),
			Files:                  []string{"acme/legacy.proto"},
			Descriptors:            ed26PreComp.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsEd26Pre.Snapshot().PrepareRename("acme/legacy.proto", ed26LocalMsgOff); err != nil {
			t.Fatalf("PrepareRename(Edition 2026 STRICT local message LegacyMsg under invalid features option + Descriptors) = %v, want nil", err)
		}
		wsEd26FieldRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto":   ed26InvalidFeatLegacy,
				"acme/consumer.proto": ed26PreFieldConsumer,
			}),
			Files:                  []string{"acme/legacy.proto"},
			ReadOnlyFiles:          []string{"acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsEd26FieldRO.Snapshot().PrepareRename("acme/legacy.proto", ed26LocalMsgOff); err != nil {
			t.Fatalf("PrepareRename(Edition 2026 STRICT local message LegacyMsg under invalid features option + ReadOnlyFiles field) = %v, want nil", err)
		}
		wsEd26FieldEdit, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto":   ed26InvalidFeatLegacy,
				"acme/consumer.proto": ed26PreFieldConsumer,
			}),
			Files:                  []string{"acme/legacy.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		ed26LocalPlan, err := wsEd26FieldEdit.Snapshot().Rename("acme/legacy.proto", ed26LocalMsgOff, "LocalLegacyMsgV2")
		if err != nil {
			t.Fatalf("Rename(Edition 2026 STRICT local message LegacyMsg) = %v, want nil", err)
		}
		if len(ed26LocalPlan.Changes["acme/consumer.proto"]) != 0 {
			t.Fatalf("Rename(Edition 2026 STRICT local message LegacyMsg) leaked edits into acme/consumer.proto: %+v", ed26LocalPlan.Changes)
		}

		// Editable cross-kind duplicate declarations on `extend`, `rpc`, `(ext)`, and `[ext]`:
		// renaming the shadowing `export enum` MUST NOT touch `extend`/`rpc`/`(ext)`/`[ext]` references,
		// while renaming the target `export message` or `extend` field MUST rewrite them!
		dupSlotsDefSrc := []byte(`edition = "2024";
package acme.v1;
import "google/protobuf/descriptor.proto";
export enum LegacyMsg { DUP_ZERO = 0; }
export message LegacyMsg {
  string id = 1;
  extensions 100 to 200;
}
export message Holder {
  extensions 100 to 200;
}
export enum mode_opt { MODE_ZERO = 0; }
export enum sub_ext { SUB_ZERO = 0; }
extend Holder {
  string sub_ext = 101;
}
extend google.protobuf.MessageOptions {
  string mode_opt = 50001;
  Holder holder_opt = 50002;
}
`)
		dupSlotsConsumerSrc := []byte(`edition = "2024";
package acme.app;
import "acme/def.proto";
extend acme.v1.LegacyMsg {
  int32 ext_fld = 101;
}
service Api {
  rpc Call(acme.v1.LegacyMsg) returns (acme.v1.LegacyMsg);
}
export message Use {
  option (acme.v1.mode_opt) = "ok";
  option (acme.v1.holder_opt) = { [acme.v1.sub_ext]: "v" };
}
`)
		wsDupSlots, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/def.proto":      dupSlotsDefSrc,
				"acme/consumer.proto": dupSlotsConsumerSrc,
			}),
			Files:                  []string{"acme/def.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		snapDupSlots := wsDupSlots.Snapshot()
		for _, enumNeedle := range []struct {
			needle  string
			newName string
		}{
			{"export enum LegacyMsg", "LegacyEnum"},
			{"export enum mode_opt", "ModeOptEnum"},
			{"export enum sub_ext", "SubExtEnum"},
		} {
			off := bytes.Index(dupSlotsDefSrc, []byte(enumNeedle.needle)) + len("export enum ") + 1
			plan, rErr := snapDupSlots.Rename("acme/def.proto", off, enumNeedle.newName)
			if rErr != nil {
				t.Fatalf("Rename(%s -> %s) = %v, want nil", enumNeedle.needle, enumNeedle.newName, rErr)
			}
			if len(plan.Changes["acme/consumer.proto"]) != 0 {
				t.Fatalf("Rename(%s -> %s) corrupted acme/consumer.proto: %+v", enumNeedle.needle, enumNeedle.newName, plan.Changes)
			}
		}
		for _, targetNeedle := range []struct {
			needle    string
			delta     int
			newName   string
			wantEdits int
		}{
			{"export message LegacyMsg", len("export message ") + 2, "RenamedLegacyMsg", 3},
			{"string mode_opt = 50001", len("string ") + 2, "renamed_mode_opt", 1},
			{"string sub_ext = 101", len("string ") + 2, "renamed_sub_ext", 1},
		} {
			off := bytes.Index(dupSlotsDefSrc, []byte(targetNeedle.needle)) + targetNeedle.delta
			plan, rErr := snapDupSlots.Rename("acme/def.proto", off, targetNeedle.newName)
			if rErr != nil {
				t.Fatalf("Rename(%s -> %s) = %v, want nil", targetNeedle.needle, targetNeedle.newName, rErr)
			}
			if got := len(plan.Changes["acme/consumer.proto"]); got != targetNeedle.wantEdits {
				t.Fatalf("Rename(%s -> %s) edits in acme/consumer.proto = %d (%+v), want %d", targetNeedle.needle, targetNeedle.newName, got, plan.Changes["acme/consumer.proto"], targetNeedle.wantEdits)
			}
		}

		// 27. Multiple CST declarations in an active dependency (`export enum` + `local message` before `export message`,
		// and `export enum str_opt` before `extend { string str_opt }`) must scan all matching CST indices
		// (`forEachVisibleCSTDeclaration`), resolve same-file extensions shadowed by unimported cross-kind siblings,
		// and avoid re-emitting untyped `ReferencedSymbols` already resolved during the typed descriptor walk (`emittedTyped`).
		localBeforeExportActive := []byte("edition = \"2024\";\npackage acme.v1;\nexport enum LegacyMsg { DUP_Z = 0; }\nlocal message LegacyMsg { string hidden = 1; }\nexport message LegacyMsg { string id = 1; }\n")
		rpcLegacyConsumer := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/legacy.proto\";\nservice Api { rpc Call(acme.v1.LegacyMsg) returns (acme.v1.LegacyMsg); }\n")
		wsRPCBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto":   []byte("edition = \"2024\";\npackage acme.v1;\nexport message LegacyMsg { string id = 1; }\n"),
				"acme/consumer.proto": rpcLegacyConsumer,
			}),
			Files:                  []string{"acme/legacy.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		rpcPreComp, err := wsRPCBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{IncludeImports: true})
		if err != nil {
			t.Fatal(err)
		}
		wsLocalBeforeExportPre, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/legacy.proto": localBeforeExportActive}),
			Files:                  []string{"acme/legacy.proto"},
			Descriptors:            rpcPreComp.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		exportMsgOff := bytes.Index(localBeforeExportActive, []byte("export message LegacyMsg")) + len("export message ") + 2
		if _, err := wsLocalBeforeExportPre.Snapshot().PrepareRename("acme/legacy.proto", exportMsgOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(export message LegacyMsg after local message LegacyMsg + Descriptors) = %v, want ErrReadOnly", err)
		}
		wsLocalBeforeExportRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto":   localBeforeExportActive,
				"acme/consumer.proto": rpcLegacyConsumer,
			}),
			Files:                  []string{"acme/legacy.proto"},
			ReadOnlyFiles:          []string{"acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsLocalBeforeExportRO.Snapshot().PrepareRename("acme/legacy.proto", exportMsgOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(export message LegacyMsg after local message LegacyMsg + ReadOnlyFiles) = %v, want ErrReadOnly", err)
		}

		cleanExtOptSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions {\n  string rt_opt = 50001;\n  string src_opt = 50002 [retention = RETENTION_SOURCE];\n}\n")
		dupEnumBeforeExtSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nexport enum rt_opt { RT_Z = 0; }\nexport enum src_opt { SRC_Z = 0; }\nextend google.protobuf.MessageOptions {\n  string rt_opt = 50001;\n  string src_opt = 50002 [retention = RETENTION_SOURCE];\n}\n")
		optImpSrcConsumer := []byte("edition = \"2024\";\npackage acme.app;\nimport option \"acme/opt.proto\";\nexport message Svc {\n  option (acme.v1.src_opt) = \"ok\";\n}\n")
		rtImpBothConsumer := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/opt.proto\";\nexport message Svc {\n  option (acme.v1.rt_opt) = \"rt\";\n  option (acme.v1.src_opt) = \"src\";\n}\n")

		buildStrippedConsumerSet := func(cSrc []byte) *descriptor.Set {
			t.Helper()
			wsB, bErr := New(Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"acme/opt.proto":      cleanExtOptSrc,
					"acme/consumer.proto": cSrc,
				}),
				Files:                  []string{"acme/opt.proto", "acme/consumer.proto"},
				IncludeStandardImports: true,
			})
			if bErr != nil {
				t.Fatal(bErr)
			}
			cRes, bErr := wsB.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{
				IncludeImports:      true,
				RetainSourceOptions: false,
			})
			if bErr != nil {
				t.Fatal(bErr)
			}
			ann := make(map[string]*descriptor.SourceAnnotations)
			if cf, ok := cRes.Set().FileByPath("acme/consumer.proto"); ok {
				ann["acme/consumer.proto"] = &descriptor.SourceAnnotations{ReferencedSymbols: cf.ReferencedSymbols()}
			}
			ds, bErr := descriptor.BuildFileDescriptorSet(cRes.DescriptorSet(), descriptor.BuildOptions{Annotations: ann})
			if bErr != nil {
				t.Fatal(bErr)
			}
			return ds
		}

		wsOptImpPre, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/opt.proto": dupEnumBeforeExtSrc}),
			Files:                  []string{"acme/opt.proto"},
			Descriptors:            buildStrippedConsumerSet(optImpSrcConsumer),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		dupSrcEnumOff := bytes.Index(dupEnumBeforeExtSrc, []byte("export enum src_opt")) + len("export enum ") + 2
		dupSrcExtOff := bytes.Index(dupEnumBeforeExtSrc, []byte("string src_opt")) + len("string ") + 2
		dupRtEnumOff := bytes.Index(dupEnumBeforeExtSrc, []byte("export enum rt_opt")) + len("export enum ") + 2
		dupRtExtOff := bytes.Index(dupEnumBeforeExtSrc, []byte("string rt_opt")) + len("string ") + 2
		dupPkgOff := bytes.Index(dupEnumBeforeExtSrc, []byte("acme.v1")) + 2
		if _, err := wsOptImpPre.Snapshot().PrepareRename("acme/opt.proto", dupSrcEnumOff); err != nil {
			t.Fatalf("PrepareRename(export enum src_opt under import option + stripped RETENTION_SOURCE) = %v, want nil", err)
		}
		if _, err := wsOptImpPre.Snapshot().PrepareRename("acme/opt.proto", dupSrcExtOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(extend src_opt under import option + stripped RETENTION_SOURCE) = %v, want ErrReadOnly", err)
		}
		if _, err := wsOptImpPre.Snapshot().PrepareRename("acme/opt.proto", dupPkgOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(package acme.v1 under import option + stripped RETENTION_SOURCE) = %v, want ErrReadOnly", err)
		}

		wsRtBothPre, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/opt.proto": dupEnumBeforeExtSrc}),
			Files:                  []string{"acme/opt.proto"},
			Descriptors:            buildStrippedConsumerSet(rtImpBothConsumer),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		// Neither `export enum rt_opt` nor `export enum src_opt` is referenced as a field type in `consumer.proto`,
		// so neither enum is blocked by `ErrReadOnly`, while `extend rt_opt` and `extend src_opt` BOTH fail closed with `ErrReadOnly`.
		if _, err := wsRtBothPre.Snapshot().PrepareRename("acme/opt.proto", dupRtEnumOff); err != nil {
			t.Fatalf("PrepareRename(export enum rt_opt under runtime-retained option + emittedTyped) = %v, want nil", err)
		}
		if _, err := wsRtBothPre.Snapshot().PrepareRename("acme/opt.proto", dupSrcEnumOff); err != nil {
			t.Fatalf("PrepareRename(export enum src_opt under runtime import + stripped RETENTION_SOURCE) = %v, want nil", err)
		}
		if _, err := wsRtBothPre.Snapshot().PrepareRename("acme/opt.proto", dupRtExtOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(extend rt_opt under runtime-retained option) = %v, want ErrReadOnly", err)
		}
		if _, err := wsRtBothPre.Snapshot().PrepareRename("acme/opt.proto", dupSrcExtOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(extend src_opt under runtime import + stripped RETENTION_SOURCE) = %v, want ErrReadOnly", err)
		}

		rtEnumShadowSrc := []byte("edition = \"2024\";\npackage acme.v1;\nexport enum cross_ext { CROSS_Z = 0; }\n")
		optExtDupSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nexport enum cross_ext { CROSS_DUP_Z = 0; }\nextend google.protobuf.MessageOptions {\n  string cross_ext = 50099;\n}\n")
		crossUseSrc := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/a_rt_enum.proto\";\nimport option \"acme/b_opt_ext.proto\";\nexport message CrossUse {\n  option (acme.v1.cross_ext) = \"ok\";\n}\n")
		wsCrossShadow, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/a_rt_enum.proto": rtEnumShadowSrc,
				"acme/b_opt_ext.proto": optExtDupSrc,
				"acme/c_use.proto":     crossUseSrc,
			}),
			Files:                  []string{"acme/a_rt_enum.proto", "acme/b_opt_ext.proto", "acme/c_use.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		crossExtDeclOff := bytes.Index(optExtDupSrc, []byte("string cross_ext")) + len("string ") + 2
		crossExtPlan, err := wsCrossShadow.Snapshot().Rename("acme/b_opt_ext.proto", crossExtDeclOff, "renamed_cross_ext")
		if err != nil {
			t.Fatalf("Rename(cross-file cross_ext shadowed by runtime-imported enum) = %v, want nil", err)
		}
		if got := len(crossExtPlan.Changes["acme/c_use.proto"]); got != 1 {
			t.Fatalf("Rename(cross-file cross_ext) edits in acme/c_use.proto = %d (%+v), want 1", got, crossExtPlan.Changes)
		}
		if len(crossExtPlan.Changes["acme/a_rt_enum.proto"]) != 0 {
			t.Fatalf("Rename(cross-file cross_ext) touched acme/a_rt_enum.proto: %+v", crossExtPlan.Changes)
		}

		// 28. Self-file extension shadowed by an imported enum (`findVisibleKindInClosure` checking `callerFile`),
		// cross-file `enum` shadowing `message` across `extend`, `rpc`, and `Any` `type_url` payload fields,
		// and Edition 2026 nested `extend` inside a `STRICT`/`VISIBILITY_LOCAL` namespace `message Opts`.
		aSelfShadowSrc := []byte("edition = \"2024\";\npackage acme.v1;\nexport enum my_opt { MY_OPT_Z = 0; }\n")
		selfOptSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nimport \"acme/a_rt.proto\";\nextend google.protobuf.MessageOptions {\n  string my_opt = 50001;\n}\nexport message SelfM {\n  option (my_opt) = \"ok\";\n}\n")
		wsSelfImportedShadow, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/a_rt.proto": aSelfShadowSrc,
				"acme/self.proto": selfOptSrc,
			}),
			Files:                  []string{"acme/a_rt.proto", "acme/self.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		selfMyOptOff := bytes.Index(selfOptSrc, []byte("string my_opt")) + len("string ") + 2
		selfMyOptPlan, err := wsSelfImportedShadow.Snapshot().Rename("acme/self.proto", selfMyOptOff, "renamed_my_opt")
		if err != nil {
			t.Fatalf("Rename(self.proto my_opt shadowed by imported enum) = %v, want nil", err)
		}
		if got := len(selfMyOptPlan.Changes["acme/self.proto"]); got != 2 {
			t.Fatalf("Rename(self.proto my_opt) edits in acme/self.proto = %d (%+v), want 2", got, selfMyOptPlan.Changes)
		}
		if len(selfMyOptPlan.Changes["acme/a_rt.proto"]) != 0 {
			t.Fatalf("Rename(self.proto my_opt) touched acme/a_rt.proto: %+v", selfMyOptPlan.Changes)
		}

		crossEnumASrc := []byte("edition = \"2024\";\npackage acme.v1;\nexport enum LegacyMsg { Z = 0; }\n")
		crossMsgBSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport public \"acme/a.proto\";\nexport message LegacyMsg {\n  string id = 1;\n  extensions 100 to 200;\n}\n")
		crossOptHolderSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nimport \"google/protobuf/any.proto\";\nextend google.protobuf.MessageOptions {\n  google.protobuf.Any any_opt = 50003;\n}\n")
		crossAllConsumerSrc := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/b.proto\";\nimport \"acme/opt.proto\";\nextend acme.v1.LegacyMsg {\n  int32 x = 101;\n}\nservice Api {\n  rpc Call(acme.v1.LegacyMsg) returns (acme.v1.LegacyMsg);\n}\nexport message Svc {\n  option (acme.v1.any_opt) = { [type.googleapis.com/acme.v1.LegacyMsg]: { id: \"x\" } };\n}\n")
		wsCrossMsgEdit, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/a.proto":        crossEnumASrc,
				"acme/b.proto":        crossMsgBSrc,
				"acme/opt.proto":      crossOptHolderSrc,
				"acme/consumer.proto": crossAllConsumerSrc,
			}),
			Files:                  []string{"acme/a.proto", "acme/b.proto", "acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		aEnumOff := bytes.Index(crossEnumASrc, []byte("export enum LegacyMsg")) + len("export enum ") + 2
		aEnumPlan, err := wsCrossMsgEdit.Snapshot().Rename("acme/a.proto", aEnumOff, "LegacyEnumOnly")
		if err != nil {
			t.Fatalf("Rename(acme/a.proto enum LegacyMsg) = %v, want nil", err)
		}
		if len(aEnumPlan.Changes["acme/consumer.proto"]) != 0 {
			t.Fatalf("Rename(acme/a.proto enum LegacyMsg) corrupted acme/consumer.proto: %+v", aEnumPlan.Changes)
		}
		bMsgOff := bytes.Index(crossMsgBSrc, []byte("export message LegacyMsg")) + len("export message ") + 2
		bMsgPlan, err := wsCrossMsgEdit.Snapshot().Rename("acme/b.proto", bMsgOff, "RenamedCrossMsg")
		if err != nil {
			t.Fatalf("Rename(acme/b.proto message LegacyMsg) = %v, want nil", err)
		}
		if got := len(bMsgPlan.Changes["acme/consumer.proto"]); got != 4 {
			t.Fatalf("Rename(acme/b.proto message LegacyMsg) edits in acme/consumer.proto = %d (%+v), want 4", got, bMsgPlan.Changes["acme/consumer.proto"])
		}
		bIdOff := bytes.Index(crossMsgBSrc, []byte("string id = 1")) + len("string ") + 1
		bIdPlan, err := wsCrossMsgEdit.Snapshot().Rename("acme/b.proto", bIdOff, "renamed_id")
		if err != nil {
			t.Fatalf("Rename(acme/b.proto LegacyMsg.id) = %v, want nil", err)
		}
		if got := len(bIdPlan.Changes["acme/consumer.proto"]); got != 1 {
			t.Fatalf("Rename(acme/b.proto LegacyMsg.id) edits in acme/consumer.proto = %d (%+v), want 1", got, bIdPlan.Changes["acme/consumer.proto"])
		}

		ed26CleanNestedExtOpt := []byte("edition = \"2026\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nmessage Opts {\n  reserved 1 to max;\n  extend google.protobuf.MessageOptions {\n    string rt_opt = 50001;\n    string src_opt = 50002 [retention = RETENTION_SOURCE];\n  }\n}\n")
		ed26DupNestedExtOpt := []byte("edition = \"2026\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nmessage Opts {\n  reserved 1 to max;\n  export enum rt_opt { Z = 0; }\n  export enum src_opt { Z2 = 0; }\n  extend google.protobuf.MessageOptions {\n    string rt_opt = 50001;\n    string src_opt = 50002 [retention = RETENTION_SOURCE];\n  }\n}\n")
		ed26NestedExtConsumer := []byte("edition = \"2026\";\npackage acme.app;\nimport option \"acme/opt.proto\";\nexport message Svc {\n  option (acme.v1.Opts.rt_opt) = \"rt\";\n  option (acme.v1.Opts.src_opt) = \"src\";\n}\n")
		wsEd26NestedBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/opt.proto":      ed26CleanNestedExtOpt,
				"acme/consumer.proto": ed26NestedExtConsumer,
			}),
			Files:                  []string{"acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		ed26NestedComp, err := wsEd26NestedBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{
			IncludeImports:      true,
			RetainSourceOptions: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		ed26NestedAnn := make(map[string]*descriptor.SourceAnnotations)
		if cf, ok := ed26NestedComp.Set().FileByPath("acme/consumer.proto"); ok {
			ed26NestedAnn["acme/consumer.proto"] = &descriptor.SourceAnnotations{ReferencedSymbols: cf.ReferencedSymbols()}
		}
		ed26NestedPreSet, err := descriptor.BuildFileDescriptorSet(ed26NestedComp.DescriptorSet(), descriptor.BuildOptions{Annotations: ed26NestedAnn})
		if err != nil {
			t.Fatal(err)
		}
		wsEd26NestedPre, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/opt.proto": ed26DupNestedExtOpt}),
			Files:                  []string{"acme/opt.proto"},
			Descriptors:            ed26NestedPreSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		wsEd26NestedRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/opt.proto":      ed26DupNestedExtOpt,
				"acme/consumer.proto": ed26NestedExtConsumer,
			}),
			Files:                  []string{"acme/opt.proto"},
			ReadOnlyFiles:          []string{"acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		ed26RtExtOff := bytes.Index(ed26DupNestedExtOpt, []byte("string rt_opt")) + len("string ") + 2
		ed26SrcExtOff := bytes.Index(ed26DupNestedExtOpt, []byte("string src_opt")) + len("string ") + 2
		ed26RtEnumOff := bytes.Index(ed26DupNestedExtOpt, []byte("export enum rt_opt")) + len("export enum ") + 2
		for label, snap := range map[string]*Snapshot{"Descriptors": wsEd26NestedPre.Snapshot(), "ReadOnlyFiles": wsEd26NestedRO.Snapshot()} {
			if _, err := snap.PrepareRename("acme/opt.proto", ed26RtExtOff); !errors.Is(err, ErrReadOnly) {
				t.Fatalf("%s PrepareRename(Edition 2026 local Opts.rt_opt) = %v, want ErrReadOnly", label, err)
			}
			if _, err := snap.PrepareRename("acme/opt.proto", ed26SrcExtOff); !errors.Is(err, ErrReadOnly) {
				t.Fatalf("%s PrepareRename(Edition 2026 local Opts.src_opt) = %v, want ErrReadOnly", label, err)
			}
			if _, err := snap.PrepareRename("acme/opt.proto", ed26RtEnumOff); err != nil {
				t.Fatalf("%s PrepareRename(Edition 2026 enum Opts.rt_opt) = %v, want nil", label, err)
			}
		}

		// Any payload subfield (`LegacyMsg.id`) when `opt.proto` downgrades `import public "acme/legacy.proto"`
		// to private `import "acme/legacy.proto"` (`LegacyMsg` no longer in `runtimePaths` or option-schema graph).
		driftLegacySrc := []byte("edition = \"2024\";\npackage acme.v1;\nexport enum LegacyMode { Z = 0; }\nexport message LegacyMsg { string id = 1; }\n")
		driftOptPubSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nimport \"google/protobuf/any.proto\";\nimport public \"acme/legacy.proto\";\nexport message OptInternal { bool active = 1; LegacyMsg item = 2; }\nextend google.protobuf.MessageOptions {\n  LegacyMode legacy_opt = 50002;\n  google.protobuf.Any any_opt = 50003;\n  OptInternal used_holder_opt = 50004;\n}\n")
		driftOptPrivSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nimport \"google/protobuf/any.proto\";\nimport \"acme/legacy.proto\";\nexport message OptInternal { bool active = 1; LegacyMsg item = 2; }\nextend google.protobuf.MessageOptions {\n  LegacyMode legacy_opt = 50002;\n  google.protobuf.Any any_opt = 50003;\n  OptInternal used_holder_opt = 50004;\n}\n")
		driftAnyConsumer := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/opt.proto\";\nexport message Svc {\n  option (acme.v1.used_holder_opt) = { active: true };\n  option (acme.v1.any_opt) = { [type.googleapis.com/acme.v1.LegacyMsg]: { id: \"x\" } };\n}\n")
		wsDriftBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto":   driftLegacySrc,
				"acme/opt.proto":      driftOptPubSrc,
				"acme/consumer.proto": driftAnyConsumer,
			}),
			Files:                  []string{"acme/legacy.proto", "acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		driftPreComp, err := wsDriftBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{IncludeImports: false, RetainSourceOptions: true})
		if err != nil {
			t.Fatal(err)
		}
		wsDriftPre, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto": driftLegacySrc,
				"acme/opt.proto":    driftOptPrivSrc,
			}),
			Files:                  []string{"acme/legacy.proto", "acme/opt.proto"},
			Descriptors:            driftPreComp.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		driftIdOff := bytes.Index(driftLegacySrc, []byte("string id = 1")) + len("string ") + 1
		if _, err := wsDriftPre.Snapshot().PrepareRename("acme/legacy.proto", driftIdOff); err != nil {
			t.Fatalf("PrepareRename(Any payload field LegacyMsg.id after import public -> private downgrade) = %v, want nil", err)
		}

		// 29. Synthetic MapEntry (`ScoresEntry`, `.key`, `.value`) and Proto3 synthetic `oneof` (`_opt_a`)
		// isolation across aggregate option references, `RenameSymbol`, and upfront collision checks;
		// unreferenced runtime/extension option-schema containers, cross-file duplicate container `FullName`s,
		// and changed option message types (`OldMsg` -> `NewMsg`); plus `[default = ENUM_VAL]` field-name
		// scope-anchor isolation and non-type (`service`) shadow rebinding on field `TypeRef`s.
		mapOptDefSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nexport message OptHolder {\n  map<string, int32> scores = 1;\n}\nextend google.protobuf.MessageOptions {\n  OptHolder holder_opt = 50004;\n}\n")
		mapOptUseSrc := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/opt.proto\";\nexport message Svc {\n  option (acme.v1.holder_opt) = { scores: { key: \"alpha\" value: 42 } };\n}\n")
		p3OptSrc := []byte("syntax = \"proto3\";\npackage acme.p3;\nmessage Item {\n  optional int32 opt_a = 1;\n  map<string, int32> scores = 2;\n}\n")
		wsMapAndP3, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/opt.proto": mapOptDefSrc,
				"acme/use.proto": mapOptUseSrc,
				"acme/p3.proto":  p3OptSrc,
			}),
			Files:                  []string{"acme/opt.proto", "acme/use.proto", "acme/p3.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		snapMapP3 := wsMapAndP3.Snapshot()
		scoresOff := bytes.Index(mapOptDefSrc, []byte("scores = 1")) + 2
		scoresPlan, err := snapMapP3.Rename("acme/opt.proto", scoresOff, "ratings")
		if err != nil {
			t.Fatalf("Rename(map option field scores -> ratings) = %v, want nil", err)
		}
		if got := len(scoresPlan.Changes["acme/use.proto"]); got != 1 {
			t.Fatalf("Rename(scores -> ratings) edits in acme/use.proto = %d (%+v), want 1", got, scoresPlan.Changes)
		}
		keyInLitOff := bytes.Index(mapOptUseSrc, []byte("key: \"alpha\"")) + 1
		if _, err := snapMapP3.PrepareRename("acme/use.proto", keyInLitOff); !errors.Is(err, ErrRenameTarget) {
			t.Fatalf("PrepareRename(synthetic map-entry key inside aggregate option) = %v, want ErrRenameTarget", err)
		} else {
			var rErr *RenameError
			if !errors.As(err, &rErr) || rErr.Path != "acme/use.proto" {
				t.Fatalf("PrepareRename(synthetic map-entry key) = %T (%+v), want *RenameError{Path: \"acme/use.proto\"}", err, rErr)
			}
		}
		for _, synSym := range []struct {
			fullName protoreflect.FullName
			newName  string
		}{
			{"acme.v1.OptHolder.ScoresEntry", "OtherEntry"},
			{"acme.v1.OptHolder.ScoresEntry.key", "bytes"},
			{"acme.v1.OptHolder.ScoresEntry.value", "int64"},
			{"acme.p3.Item._opt_a", "other_oneof"},
		} {
			if _, sErr := snapMapP3.RenameSymbol(synSym.fullName, synSym.newName); !errors.Is(sErr, ErrRenameTarget) {
				t.Fatalf("RenameSymbol(synthetic %s -> %s) = %v, want ErrRenameTarget", synSym.fullName, synSym.newName, sErr)
			} else {
				var rErr *RenameError
				if !errors.As(sErr, &rErr) || rErr.Target != string(synSym.fullName) {
					t.Fatalf("RenameSymbol(synthetic %s -> %s) = %T (%+v), want *RenameError{Target: %q}",
						synSym.fullName, synSym.newName, sErr, rErr, synSym.fullName)
				}
			}
		}
		if _, err := snapMapP3.RenameSymbol("acme.p3.Item.scores", "ScoresEntry"); err != nil {
			t.Fatalf("RenameSymbol(proto3 map field scores -> ScoresEntry) = %v, want nil", err)
		}
		if _, err := snapMapP3.RenameSymbol("acme.p3.Item.opt_a", "_opt_a"); err != nil {
			t.Fatalf("RenameSymbol(proto3 optional opt_a -> _opt_a) = %v, want nil", err)
		}

		// Option-schema container reachability and changed option message types:
		// (a) Unreferenced `OptInternal { LegacyMsg item = 1; }` and `unused_opt` after `import public` -> private `import`.
		driftOptWithUnref := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nimport \"google/protobuf/any.proto\";\nimport \"acme/legacy.proto\";\nexport message OptInternal { bool active = 1; LegacyMsg item = 2; }\nextend google.protobuf.FieldOptions { LegacyMsg unused_opt = 50009; }\nextend google.protobuf.MessageOptions {\n  LegacyMode legacy_opt = 50002;\n  google.protobuf.Any any_opt = 50003;\n  OptInternal used_holder_opt = 50004;\n}\n")
		wsDriftUnrefPre, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/legacy.proto": driftLegacySrc,
				"acme/opt.proto":    driftOptWithUnref,
			}),
			Files:                  []string{"acme/legacy.proto", "acme/opt.proto"},
			Descriptors:            driftPreComp.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsDriftUnrefPre.Snapshot().PrepareRename("acme/legacy.proto", driftIdOff); err != nil {
			t.Fatalf("PrepareRename(LegacyMsg.id with unreferenced OptInternal/unused_opt after private import downgrade) = %v, want nil", err)
		}

		// (b) Cross-file duplicate `acme.v1.Box` (`a_empty_box.proto` without `SecretSub`, `opt.proto` with `SecretSub sub = 1`).
		subSecretSrc := []byte("edition = \"2024\";\npackage acme.v1;\nexport message SecretSub { string leaf = 1; }\n")
		emptyBoxASrc := []byte("edition = \"2024\";\npackage acme.v1;\nexport message Box {}\n")
		boxOptCleanSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nimport \"acme/sub.proto\";\nexport message Box { SecretSub sub = 1; }\nextend google.protobuf.MessageOptions { Box box_opt = 50001 [retention = RETENTION_SOURCE]; }\n")
		boxConsumerSrc := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/a_box.proto\";\nimport option \"acme/opt.proto\";\nexport message Svc { option (acme.v1.box_opt) = { sub: { leaf: \"v\" } }; }\n")
		wsBoxBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/sub.proto":      subSecretSrc,
				"acme/a_box.proto":    []byte("edition = \"2024\";\npackage acme.other;\nexport message Dummy {}\n"),
				"acme/opt.proto":      boxOptCleanSrc,
				"acme/consumer.proto": boxConsumerSrc,
			}),
			Files:                  []string{"acme/sub.proto", "acme/a_box.proto", "acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		boxComp, err := wsBoxBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{IncludeImports: true, RetainSourceOptions: false})
		if err != nil {
			t.Fatal(err)
		}
		boxAnn := make(map[string]*descriptor.SourceAnnotations)
		if cf, ok := boxComp.Set().FileByPath("acme/consumer.proto"); ok {
			boxAnn["acme/consumer.proto"] = &descriptor.SourceAnnotations{ReferencedSymbols: cf.ReferencedSymbols()}
		}
		boxPreSet, err := descriptor.BuildFileDescriptorSet(boxComp.DescriptorSet(), descriptor.BuildOptions{Annotations: boxAnn})
		if err != nil {
			t.Fatal(err)
		}
		wsBoxDupPre, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/sub.proto":   subSecretSrc,
				"acme/a_box.proto": emptyBoxASrc,
				"acme/opt.proto":   boxOptCleanSrc,
			}),
			Files:                  []string{"acme/sub.proto", "acme/a_box.proto", "acme/opt.proto"},
			Descriptors:            boxPreSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		leafOff := bytes.Index(subSecretSrc, []byte("string leaf = 1")) + len("string ") + 2
		if _, err := wsBoxDupPre.Snapshot().PrepareRename("acme/sub.proto", leafOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(SecretSub.leaf under cross-file duplicate Box) = %v, want ErrReadOnly", err)
		}

		// (c) Changed option extension message type (`OldMsg my_opt = 50001` -> `NewMsg my_opt = 50001`).
		oldNewOptInit := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nexport message OldMsg { string id = 1; }\nexport message NewMsg { string title = 1; }\nextend google.protobuf.MessageOptions { OldMsg my_opt = 50001; }\n")
		oldNewOptEdited := []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nexport message OldMsg { string id = 1; }\nexport message NewMsg { string title = 1; }\nextend google.protobuf.MessageOptions { NewMsg my_opt = 50001; }\n")
		oldNewConsumer := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/opt.proto\";\nexport message Svc { option (acme.v1.my_opt) = { id: \"x\" }; }\n")
		wsOldNewBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/opt.proto":      oldNewOptInit,
				"acme/consumer.proto": oldNewConsumer,
			}),
			Files:                  []string{"acme/opt.proto", "acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		oldNewComp, err := wsOldNewBuild.Snapshot().Compile([]string{"acme/consumer.proto"}, CompileOptions{IncludeImports: true, RetainSourceOptions: true})
		if err != nil {
			t.Fatal(err)
		}
		wsOldNewPre, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/opt.proto": oldNewOptEdited}),
			Files:                  []string{"acme/opt.proto"},
			Descriptors:            oldNewComp.Set(),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		wsOldNewRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/opt.proto":      oldNewOptEdited,
				"acme/consumer.proto": oldNewConsumer,
			}),
			Files:                  []string{"acme/opt.proto"},
			ReadOnlyFiles:          []string{"acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		oldMsgIdOff := bytes.Index(oldNewOptEdited, []byte("string id = 1")) + len("string ") + 1
		myOptOff := bytes.Index(oldNewOptEdited, []byte("my_opt = 50001")) + 2
		for label, snap := range map[string]*Snapshot{"Descriptors": wsOldNewPre.Snapshot(), "ReadOnlyFiles": wsOldNewRO.Snapshot()} {
			if _, err := snap.PrepareRename("acme/opt.proto", myOptOff); !errors.Is(err, ErrReadOnly) {
				t.Fatalf("%s PrepareRename(my_opt after OldMsg->NewMsg change) = %v, want ErrReadOnly", label, err)
			}
			if _, err := snap.PrepareRename("acme/opt.proto", oldMsgIdOff); err != nil {
				t.Fatalf("%s PrepareRename(OldMsg.id after OldMsg->NewMsg change) = %v, want nil", label, err)
			}
		}

		// Default enum-value field-type lookup when a sibling message shares the field's name (`message my_field { enum Status { ... } }`).
		defDepSrc := []byte("syntax = \"proto2\";\npackage pkg;\nenum Status { OUTER_A = 0; OUTER_B = 1; }\nmessage my_field { enum Status { INNER_A = 0; } }\n")
		defAppSrc := []byte("syntax = \"proto2\";\npackage pkg;\nimport \"dep.proto\";\nmessage Target { extensions 1 to 10; }\nextend Target { optional Status my_field = 1 [default = OUTER_B]; }\n")
		wsDefAnchor, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dep.proto": defDepSrc,
				"app.proto": defAppSrc,
			}),
			Files:                  []string{"dep.proto", "app.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		outerBOff := bytes.Index(defDepSrc, []byte("OUTER_B = 1")) + 2
		defPlan, err := wsDefAnchor.Snapshot().Rename("dep.proto", outerBOff, "RENAMED_OUTER_B")
		if err != nil {
			t.Fatalf("Rename(OUTER_B under colliding message my_field) = %v, want nil", err)
		}
		if got := len(defPlan.Changes["app.proto"]); got != 1 {
			t.Fatalf("Rename(OUTER_B) edits in app.proto = %d (%+v), want 1", got, defPlan.Changes)
		}

		// Non-type `service LegacyMsg {}` shadowing `export message LegacyMsg {}` on a field `TypeRef`.
		svcShadowASrc := []byte("edition = \"2024\";\npackage acme.v1;\nservice LegacyMsg {}\n")
		svcShadowLegSrc := []byte("edition = \"2024\";\npackage acme.v1;\nimport public \"acme/a.proto\";\nexport message LegacyMsg { string id = 1; }\n")
		wsSvcShadowRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/a.proto":        svcShadowASrc,
				"acme/legacy.proto":   svcShadowLegSrc,
				"acme/consumer.proto": ed26PreFieldConsumer,
			}),
			Files:                  []string{"acme/a.proto", "acme/legacy.proto"},
			ReadOnlyFiles:          []string{"acme/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		svcOff := bytes.Index(svcShadowASrc, []byte("service LegacyMsg")) + len("service ") + 2
		legMsgOff := bytes.Index(svcShadowLegSrc, []byte("export message LegacyMsg")) + len("export message ") + 2
		if _, err := wsSvcShadowRO.Snapshot().PrepareRename("acme/a.proto", svcOff); err != nil {
			t.Fatalf("PrepareRename(shadowing service LegacyMsg + ReadOnlyFiles field) = %v, want nil", err)
		}
		if _, err := wsSvcShadowRO.Snapshot().PrepareRename("acme/legacy.proto", legMsgOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(export message LegacyMsg under shadowing service + ReadOnlyFiles field) = %v, want ErrReadOnly", err)
		}
	})
}

func TestRenameVisibilityPayloadsReachabilitySyntheticOneofMapEntryAndSoundness(t *testing.T) {
	t.Parallel()

	t.Run("prebuilt_source_retention_visibility_local_any_and_messageset_payloads", func(t *testing.T) {
		p1Src := []byte(`edition = "2024";
package p1;

import "google/protobuf/descriptor.proto";
import "google/protobuf/any.proto";

export enum PayloadKind {
  PAYLOAD_ZERO = 0;
  PAYLOAD_NESTED = 1;
  PAYLOAD_LOCAL = 2;
  PAYLOAD_MSET = 3;
}

export message WireSet {
  option message_set_wire_format = true;
  extensions 4 to max;
}

export message LegacyOuter {
  message NestedPayload {
    string nested_field = 1;
    PayloadKind nested_kind = 2;
  }
}

local message LocalAnyPayload {
  string local_field = 1;
  PayloadKind local_kind = 2;
}

local message LocalMSetPayload {
  string mset_field = 1;
  PayloadKind mset_kind = 2;
  extend WireSet {
    LocalMSetPayload mset_ext = 1000010;
  }
}

extend google.protobuf.MessageOptions {
  google.protobuf.Any src_any_a = 50011 [retention = RETENTION_SOURCE];
  google.protobuf.Any src_any_b = 50012 [retention = RETENTION_SOURCE];
  WireSet src_wireset = 50013 [retention = RETENTION_SOURCE];
}
`)
		consumerSrc := []byte(`edition = "2024";
package app.v1;

import "p1/payloads.proto";

export message Consumer {
  option (p1.src_any_a) = {
    [type.googleapis.com/p1.LegacyOuter.NestedPayload]: {
      nested_field: "n"
      nested_kind: PAYLOAD_NESTED
    }
  };
  option (p1.src_any_b) = {
    [type.googleapis.com/p1.LocalAnyPayload]: {
      local_field: "l"
      local_kind: PAYLOAD_LOCAL
    }
  };
  option (p1.src_wireset) = {
    [p1.LocalMSetPayload]: {
      mset_field: "m"
      mset_kind: PAYLOAD_MSET
    }
  };
}
`)
		wsBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"p1/payloads.proto": p1Src,
				"app/use.proto":     consumerSrc,
			}),
			Files:                  []string{"p1/payloads.proto", "app/use.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		compRes, err := wsBuild.Snapshot().Compile([]string{"app/use.proto"}, CompileOptions{
			IncludeImports:      true,
			RetainSourceOptions: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		cf, ok := compRes.Set().FileByPath("app/use.proto")
		if !ok {
			t.Fatal("missing app/use.proto")
		}
		strippedSet, err := descriptor.BuildFileDescriptorSet(compRes.DescriptorSet(), descriptor.BuildOptions{
			Annotations: map[string]*descriptor.SourceAnnotations{
				"app/use.proto": {ReferencedSymbols: cf.ReferencedSymbols()},
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		wsPre, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"p1/payloads.proto": p1Src}),
			Files:                  []string{"p1/payloads.proto"},
			Descriptors:            strippedSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		wsRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"p1/payloads.proto": p1Src,
				"app/use.proto":     consumerSrc,
			}),
			Files:                  []string{"p1/payloads.proto"},
			ReadOnlyFiles:          []string{"app/use.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		snapPre := wsPre.Snapshot()
		snapRO := wsRO.Snapshot()

		for _, tc := range []struct {
			name    string
			needle  string
			delta   int
			newName string
		}{
			{"package p1", "package p1;", len("package ") + 1, "p2"},
			{"LegacyOuter", "export message LegacyOuter", len("export message ") + 2, "RenamedOuter"},
			{"NestedPayload", "message NestedPayload", len("message ") + 2, "RenamedNestedPayload"},
			{"NestedPayload.nested_field", "string nested_field = 1", len("string ") + 2, "renamed_nested_field"},
			{"PAYLOAD_NESTED", "PAYLOAD_NESTED = 1", 2, "RENAMED_PAYLOAD_NESTED"},
			{"LocalAnyPayload", "local message LocalAnyPayload", len("local message ") + 2, "RenamedLocalAnyPayload"},
			{"LocalAnyPayload.local_field", "string local_field = 1", len("string ") + 2, "renamed_local_field"},
			{"PAYLOAD_LOCAL", "PAYLOAD_LOCAL = 2", 2, "RENAMED_PAYLOAD_LOCAL"},
			{"LocalMSetPayload", "local message LocalMSetPayload", len("local message ") + 2, "RenamedLocalMSetPayload"},
			{"LocalMSetPayload.mset_field", "string mset_field = 1", len("string ") + 2, "renamed_mset_field"},
			{"PAYLOAD_MSET", "PAYLOAD_MSET = 3", 2, "RENAMED_PAYLOAD_MSET"},
		} {
			off := bytes.Index(p1Src, []byte(tc.needle)) + tc.delta
			_, prePrepErr := snapPre.PrepareRename("p1/payloads.proto", off)
			_, roPrepErr := snapRO.PrepareRename("p1/payloads.proto", off)
			if !errors.Is(prePrepErr, ErrReadOnly) || !errors.Is(roPrepErr, ErrReadOnly) {
				t.Fatalf("%s PrepareRename: Pre=%v RO=%v, want both ErrReadOnly", tc.name, prePrepErr, roPrepErr)
			}
			_, preRenErr := snapPre.Rename("p1/payloads.proto", off, tc.newName)
			_, roRenErr := snapRO.Rename("p1/payloads.proto", off, tc.newName)
			if !errors.Is(preRenErr, ErrReadOnly) || !errors.Is(roRenErr, ErrReadOnly) {
				t.Fatalf("%s Rename: Pre=%v RO=%v, want both ErrReadOnly", tc.name, preRenErr, roRenErr)
			}
		}

		// Cross-file enum/service shadows and swallowed CST blocks (`import\n`) on
		// stripped RETENTION_SOURCE Any payloads must never falsely block the enum or
		// service while still blocking the real message and swallowed NestedPayload.
		shadowEnumAndSvcSrc := []byte("edition = \"2024\";\npackage p1;\nexport enum LocalAnyPayload { SHADOW_Z = 0; }\nservice LegacyOuter {}\n")
		brokenP1Src := bytes.Replace(
			p1Src,
			[]byte("export message LegacyOuter {"),
			[]byte("import public \"p1/shadow.proto\";\nimport\nexport message LegacyOuter {"),
			1,
		)
		wsShadowPre, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"p1/shadow.proto":   shadowEnumAndSvcSrc,
				"p1/payloads.proto": brokenP1Src,
			}),
			Files:                  []string{"p1/shadow.proto", "p1/payloads.proto"},
			Descriptors:            strippedSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		wsShadowRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"p1/shadow.proto":   shadowEnumAndSvcSrc,
				"p1/payloads.proto": brokenP1Src,
				"app/use.proto":     consumerSrc,
			}),
			Files:                  []string{"p1/shadow.proto", "p1/payloads.proto"},
			ReadOnlyFiles:          []string{"app/use.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		shadowEnumOff := bytes.Index(shadowEnumAndSvcSrc, []byte("export enum LocalAnyPayload")) + len("export enum ") + 2
		shadowSvcOff := bytes.Index(shadowEnumAndSvcSrc, []byte("service LegacyOuter")) + len("service ") + 2
		for _, tc := range []struct {
			name string
			off  int
		}{
			{"shadow enum LocalAnyPayload", shadowEnumOff},
			{"shadow service LegacyOuter", shadowSvcOff},
		} {
			if _, err := wsShadowPre.Snapshot().PrepareRename("p1/shadow.proto", tc.off); err != nil {
				t.Fatalf("%s Pre PrepareRename = %v, want nil", tc.name, err)
			}
			if _, err := wsShadowRO.Snapshot().PrepareRename("p1/shadow.proto", tc.off); err != nil {
				t.Fatalf("%s RO PrepareRename = %v, want nil", tc.name, err)
			}
		}
		brokenNestedOff := bytes.Index(brokenP1Src, []byte("message NestedPayload")) + len("message ") + 2
		if _, err := wsShadowPre.Snapshot().PrepareRename("p1/payloads.proto", brokenNestedOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("swallowed NestedPayload Pre PrepareRename = %v, want ErrReadOnly", err)
		}
		if _, err := wsShadowRO.Snapshot().PrepareRename("p1/payloads.proto", brokenNestedOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("swallowed NestedPayload RO PrepareRename = %v, want ErrReadOnly", err)
		}
	})

	t.Run("prebuilt_source_retention_extension_colliding_with_unreferenced_runtime_field_fullname", func(t *testing.T) {
		initRuntimeSrc := []byte(`edition = "2024";
package pkg;

export message Placeholder {}
`)
		optSrc := []byte(`edition = "2024";
package pkg;

import "google/protobuf/descriptor.proto";

export enum E1 {
  E1_ZERO = 0;
  TAG_ACTIVE = 1;
}

export message M {
  extend google.protobuf.MessageOptions {
    E1 tag = 50001 [retention = RETENTION_SOURCE];
  }
}
`)
		consumerSrc := []byte(`edition = "2024";
package consumer;

import "pkg/a_runtime.proto";
import "pkg/b_opt.proto";

export message Item {
  option (pkg.M.tag) = TAG_ACTIVE;
  pkg.Placeholder ph = 1;
}
`)
		wsBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"pkg/a_runtime.proto":    initRuntimeSrc,
				"pkg/b_opt.proto":        optSrc,
				"consumer/service.proto": consumerSrc,
			}),
			Files:                  []string{"pkg/a_runtime.proto", "pkg/b_opt.proto", "consumer/service.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		compRes, err := wsBuild.Snapshot().Compile([]string{"consumer/service.proto"}, CompileOptions{
			IncludeImports:      true,
			RetainSourceOptions: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		cf, ok := compRes.Set().FileByPath("consumer/service.proto")
		if !ok {
			t.Fatal("missing consumer/service.proto")
		}
		strippedSet, err := descriptor.BuildFileDescriptorSet(compRes.DescriptorSet(), descriptor.BuildOptions{
			Annotations: map[string]*descriptor.SourceAnnotations{
				"consumer/service.proto": {ReferencedSymbols: cf.ReferencedSymbols()},
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		// Subcase A: Both `pkg/a_runtime.proto` (`message M { E2 tag = 1; }`) and `pkg/b_opt.proto`
		// (`message M { extend MessageOptions { E1 tag = 50001 [retention = RETENTION_SOURCE]; } }`)
		// are in `consumer/service.proto`'s runtime closure.
		activeRuntimeSrc := []byte(`edition = "2024";
package pkg;

export message Placeholder {}

export enum E2 {
  E2_ZERO = 0;
  TAG_ACTIVE = 1;
}

export message M {
  E2 tag = 1;
}
`)
		wsPreBoth, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"pkg/a_runtime.proto": activeRuntimeSrc,
				"pkg/b_opt.proto":     optSrc,
			}),
			Files:                  []string{"pkg/a_runtime.proto", "pkg/b_opt.proto"},
			Descriptors:            strippedSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		snapBoth := wsPreBoth.Snapshot()

		e1ValOff := bytes.Index(optSrc, []byte("TAG_ACTIVE = 1")) + 2
		if _, err := snapBoth.PrepareRename("pkg/b_opt.proto", e1ValOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("PrepareRename(E1.TAG_ACTIVE) = %v, want ErrReadOnly", err)
		}
		e2EnumOff := bytes.Index(activeRuntimeSrc, []byte("export enum E2")) + len("export enum ") + 1
		if _, err := snapBoth.Rename("pkg/a_runtime.proto", e2EnumOff, "RenamedE2"); err != nil {
			t.Fatalf("Rename(E2 -> RenamedE2) falsely blocked: %v", err)
		}
		e2ValOff := bytes.Index(activeRuntimeSrc, []byte("TAG_ACTIVE = 1")) + 2
		if _, err := snapBoth.PrepareRename("pkg/a_runtime.proto", e2ValOff); err != nil {
			t.Fatalf("PrepareRename(E2.TAG_ACTIVE) falsely blocked by pkg.M.tag non-extension collision: %v", err)
		}

		// Subcase B: Clean single-file active workspace where `pkg/b_opt.proto` replaced the
		// `RETENTION_SOURCE` extension `pkg.M.tag` with an unreferenced runtime `message M { E2 tag = 1; }`.
		cleanReplacedOptSrc := []byte(`edition = "2024";
package pkg;

export enum E2 {
  E2_ZERO = 0;
  TAG_ACTIVE = 1;
}

export message M {
  E2 tag = 1;
}
`)
		wsPreClean, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"pkg/a_runtime.proto": initRuntimeSrc,
				"pkg/b_opt.proto":     cleanReplacedOptSrc,
			}),
			Files:                  []string{"pkg/a_runtime.proto", "pkg/b_opt.proto"},
			Descriptors:            strippedSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		snapClean := wsPreClean.Snapshot()
		cleanE2ValOff := bytes.Index(cleanReplacedOptSrc, []byte("TAG_ACTIVE = 1")) + 2
		if _, err := snapClean.Rename("pkg/b_opt.proto", cleanE2ValOff, "RENAMED_E2_TAG_ACTIVE"); err != nil {
			t.Fatalf("Rename(E2.TAG_ACTIVE in clean replaced schema) falsely blocked: %v", err)
		}
		cleanFieldOff := bytes.Index(cleanReplacedOptSrc, []byte("E2 tag = 1")) + len("E2 ") + 1
		if _, err := snapClean.Rename("pkg/b_opt.proto", cleanFieldOff, "renamed_field_tag"); err != nil {
			t.Fatalf("Rename(M.tag field in clean replaced schema) falsely blocked: %v", err)
		}
	})

	t.Run("proto3_synthetic_oneof_blocks_message_enum_and_allows_field_disambiguation", func(t *testing.T) {
		p3Src := []byte(`syntax = "proto3";
package acme.p3;

message Box {
  optional int32 opt_a = 1;
  int32 bar = 2;
  message Foo {}
  enum Status {
    STATUS_ZERO = 0;
    STATUS_ONE = 1;
  }
}
`)
		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/p3.proto": p3Src}),
			Files:    []string{"acme/p3.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		snap := ws.Snapshot()

		if _, err := snap.RenameSymbol("acme.p3.Box.Foo", "_opt_a"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenameSymbol(message Foo -> _opt_a) = %v, want ErrRenameConflict", err)
		}
		if _, err := snap.RenameSymbol("acme.p3.Box.Status", "_opt_a"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenameSymbol(enum Status -> _opt_a) = %v, want ErrRenameConflict", err)
		}
		if _, err := snap.RenameSymbol("acme.p3.Box.STATUS_ONE", "_opt_a"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenameSymbol(enum value STATUS_ONE -> _opt_a) = %v, want ErrRenameConflict", err)
		}

		plan, err := snap.RenameSymbol("acme.p3.Box.bar", "_opt_a")
		if err != nil {
			t.Fatalf("RenameSymbol(field bar -> _opt_a) = %v, want nil (compiler disambiguates synthetic oneof to X__opt_a)", err)
		}
		after, err := snap.ApplyRename(plan)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := after.Compile([]string{"acme/p3.proto"}, CompileOptions{}); err != nil {
			t.Fatalf("post-rename compile of field _opt_a failed: %v", err)
		}

		// Incomplete tagless enum value (`STATUS_ONE;` without `= 1`, so lowering does not register it
		// in `postRes`) MUST still be blocked from renaming to `_opt_a` by `checkTargetCollision`.
		incompleteEnumValSrc := []byte(`syntax = "proto3";
package acme.p3;

message Box {
  optional int32 opt_a = 1;
  enum Status {
    STATUS_ZERO = 0;
    STATUS_ONE;
  }
}
`)
		wsInc, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/p3_inc.proto": incompleteEnumValSrc}),
			Files:    []string{"acme/p3_inc.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		incValOff := bytes.Index(incompleteEnumValSrc, []byte("STATUS_ONE")) + 2
		if _, err := wsInc.Snapshot().Rename("acme/p3_inc.proto", incValOff, "_opt_a"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(tagless STATUS_ONE -> _opt_a) = %v, want ErrRenameConflict", err)
		}
	})

	t.Run("synthesized_map_entry_collision_in_valid_and_broken_buffers", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  []byte
		}{
			{
				name: "valid_buffer",
				src: []byte(`syntax = "proto3";
package acme.mp;

message Container {
  map<string, int32> items = 1;
  message FooEntry {}
  message Bar {}
}
`),
			},
			{
				name: "tagless_map_field_without_synthesized_symbols",
				src: []byte(`syntax = "proto3";
package acme.mp;

message Container {
  map<string, int32> items;
  message FooEntry {}
  message Bar {}
}
`),
			},
		} {
			ws, err := New(Options{
				Resolver: source.MustNewMap(map[string][]byte{"acme/map.proto": tc.src}),
				Files:    []string{"acme/map.proto"},
			})
			if err != nil {
				t.Fatal(err)
			}
			snap := ws.Snapshot()

			itemsOff := bytes.Index(tc.src, []byte("items")) + 2
			if _, err := snap.Rename("acme/map.proto", itemsOff, "foo"); !errors.Is(err, ErrRenameConflict) {
				t.Fatalf("%s: Rename(map items -> foo with sibling FooEntry) = %v, want ErrRenameConflict", tc.name, err)
			}

			barOff := bytes.Index(tc.src, []byte("message Bar")) + len("message ") + 1
			if _, err := snap.Rename("acme/map.proto", barOff, "ItemsEntry"); !errors.Is(err, ErrRenameConflict) {
				t.Fatalf("%s: Rename(message Bar -> ItemsEntry with sibling map items) = %v, want ErrRenameConflict", tc.name, err)
			}
		}
	})

	t.Run("error_count_cancellation_traps_and_preserving_unrelated_tag_conflict", func(t *testing.T) {
		// (a) Pre-existing duplicate messages `message Dup {} message Dup {}` with proto3 `optional int32 opt_a = 1;`
		// and `message Other {}`: renaming the second `Dup` to `_opt_a` or `Other` MUST fail with ErrRenameConflict.
		dupMsgSrc := []byte(`syntax = "proto3";
package acme.trap;

message Outer {
  optional int32 opt_a = 1;
  message Other {}
  message Dup {}
  message Dup {}
}
`)
		wsDupMsg, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/dup_msg.proto": dupMsgSrc}),
			Files:    []string{"acme/dup_msg.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		secondDupMsgOff := bytes.LastIndex(dupMsgSrc, []byte("message Dup")) + len("message ") + 1
		if _, err := wsDupMsg.Snapshot().Rename("acme/dup_msg.proto", secondDupMsgOff, "_opt_a"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(second message Dup -> _opt_a) = %v, want ErrRenameConflict", err)
		}
		if _, err := wsDupMsg.Snapshot().Rename("acme/dup_msg.proto", secondDupMsgOff, "Other"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(second message Dup -> Other) = %v, want ErrRenameConflict", err)
		}

		// (b) Pre-existing duplicate fields `string dup = 1; int32 dup = 2; string baz_qux = 3;`:
		// renaming `dup` (#1 or #2) to `bazQux` introduces a `json_name` conflict and MUST be rejected.
		dupJsonSrc := []byte(`syntax = "proto3";
package acme.trap;

message Holder {
  string dup = 1;
  int32 dup = 2;
  string baz_qux = 3;
}
`)
		wsDupJson, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/dup_json.proto": dupJsonSrc}),
			Files:    []string{"acme/dup_json.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		firstDupFldOff := bytes.Index(dupJsonSrc, []byte("string dup = 1")) + len("string ") + 1
		secondDupFldOff := bytes.Index(dupJsonSrc, []byte("int32 dup = 2")) + len("int32 ") + 1
		if _, err := wsDupJson.Snapshot().Rename("acme/dup_json.proto", firstDupFldOff, "bazQux"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(first dup -> bazQux json_name conflict) = %v, want ErrRenameConflict", err)
		}
		if _, err := wsDupJson.Snapshot().Rename("acme/dup_json.proto", secondDupFldOff, "bazQux"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(second dup -> bazQux json_name conflict) = %v, want ErrRenameConflict", err)
		}

		// (c) Pre-existing `int32 dup = 1; int32 dup = 1;` (both duplicate name AND duplicate tag 1):
		// renaming the second `dup` to `valid_name` MUST succeed without being blocked by the pre-existing tag conflict!
		dupNameAndTagSrc := []byte(`syntax = "proto3";
package acme.trap;

message BothDup {
  int32 dup = 1;
  int32 dup = 1;
}
`)
		wsBoth, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/both.proto": dupNameAndTagSrc}),
			Files:    []string{"acme/both.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		secondBothOff := bytes.LastIndex(dupNameAndTagSrc, []byte("int32 dup = 1")) + len("int32 ") + 1
		plan, err := wsBoth.Snapshot().Rename("acme/both.proto", secondBothOff, "valid_name")
		if err != nil {
			t.Fatalf("Rename(second dup -> valid_name with pre-existing duplicate tag 1) = %v, want nil", err)
		}
		afterBoth, err := wsBoth.Snapshot().ApplyRename(plan)
		if err != nil {
			t.Fatal(err)
		}
		gotSrc, err := afterBoth.ReadFile("acme/both.proto")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(gotSrc, []byte("int32 dup = 1;\n  int32 valid_name = 1;")) {
			t.Fatalf("ApplyRename(second dup -> valid_name) unexpected source:\n%s", gotSrc)
		}

		// (d) Same-code / same-span conflict replacement: field `fooBar = 3` (declared AFTER
		// both `foo_bar = 1` and `baz_qux = 2`) already has `CodeJSONNameConflict` anchored on
		// `fooBar`'s own `nameSpan`; renaming `fooBar` -> `bazQux` produces `CodeJSONNameConflict`
		// at the exact adjusted `nameSpan` and MUST fail with `ErrRenameConflict`, while
		// `fooBar` -> `clean_field` succeeds.
		sameCodeJsonSrc := []byte(`syntax = "proto3";
package acme.trap;

message SameCodeJson {
  string foo_bar = 1;
  string baz_qux = 2;
  string fooBar = 3;
}
`)
		wsSameJson, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/same_json.proto": sameCodeJsonSrc}),
			Files:    []string{"acme/same_json.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		fooBarOff := bytes.Index(sameCodeJsonSrc, []byte("fooBar = 3")) + 2
		if _, err := wsSameJson.Snapshot().Rename("acme/same_json.proto", fooBarOff, "bazQux"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(fooBar -> bazQux same-code json_name conflict) = %v, want ErrRenameConflict", err)
		}
		if _, err := wsSameJson.Snapshot().Rename("acme/same_json.proto", fooBarOff, "clean_field"); err != nil {
			t.Fatalf("Rename(fooBar -> clean_field resolving json_name conflict) = %v, want nil", err)
		}

		// (e) Edition 2024 package naming-style conflict on moving package declarations:
		// renaming `package BAD_PKG;` -> `"ALSO_BAD"` MUST fail with `ErrRenameConflict`,
		// while renaming `package BAD_PKG;` -> `"good_pkg"` succeeds even when an unrelated
		// declaration in the same file has its own `CodeNamingStyle` error.
		badPkgSrc := []byte(`edition = "2024";
package BAD_PKG;

export message bad_msg {
  string id = 1;
}
`)
		wsBadPkg, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/bad_pkg.proto": badPkgSrc}),
			Files:    []string{"acme/bad_pkg.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		badPkgOff := bytes.Index(badPkgSrc, []byte("BAD_PKG")) + 2
		if _, err := wsBadPkg.Snapshot().RenamePackage("BAD_PKG", "ALSO_BAD"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenamePackage(BAD_PKG -> ALSO_BAD) = %v, want ErrRenameConflict", err)
		}
		if _, err := wsBadPkg.Snapshot().Rename("acme/bad_pkg.proto", badPkgOff, "ALSO_BAD"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(package BAD_PKG -> ALSO_BAD) = %v, want ErrRenameConflict", err)
		}
		if _, err := wsBadPkg.Snapshot().RenamePackage("BAD_PKG", "good_pkg"); err != nil {
			t.Fatalf("RenamePackage(BAD_PKG -> good_pkg) = %v, want nil", err)
		}

		// (f) Order-independent pairwise conflicts when the renamed declaration PRECEDES the
		// colliding sibling or is the enclosing `enum`:
		//   1. `map<string, int32> foo_bar = 1;` preceding `message/field/enum/oneof FooBarEntry`:
		//      renaming `foo_bar` -> `fooBar` (still synthesizing `FooBarEntry`) MUST fail, while
		//      `foo_bar` -> `clean_map` succeeds.
		for _, sibDecl := range []string{
			"message FooBarEntry {}",
			"int32 FooBarEntry = 2;",
			"enum FooBarEntry { Z = 0; }",
			"oneof FooBarEntry { int32 x = 2; }",
			"enum E { FooBarEntry = 0; }",
		} {
			mapFirstSrc := []byte("syntax = \"proto3\";\npackage acme.trap;\nmessage M {\n  map<string, int32> foo_bar = 1;\n  " + sibDecl + "\n}\n")
			wsMapFirst, mErr := New(Options{
				Resolver: source.MustNewMap(map[string][]byte{"acme/map_first.proto": mapFirstSrc}),
				Files:    []string{"acme/map_first.proto"},
			})
			if mErr != nil {
				t.Fatal(mErr)
			}
			if _, rErr := wsMapFirst.Snapshot().RenameSymbol("acme.trap.M.foo_bar", "fooBar"); !errors.Is(rErr, ErrRenameConflict) {
				t.Fatalf("RenameSymbol(map foo_bar -> fooBar before %q) = %v, want ErrRenameConflict", sibDecl, rErr)
			}
			if _, rErr := wsMapFirst.Snapshot().RenameSymbol("acme.trap.M.foo_bar", "clean_map"); rErr != nil {
				t.Fatalf("RenameSymbol(map foo_bar -> clean_map before %q) = %v, want nil", sibDecl, rErr)
			}
		}

		//   2. Earlier `json_name` field `foo_bar = 1` preceding `fooBar = 2`: renaming
		//      `foo_bar` -> `foo__bar` MUST fail, while `foo_bar` -> `clean_field` succeeds.
		jsonFirstSrc := []byte(`syntax = "proto3";
package acme.trap;

message JsonFirst {
  string foo_bar = 1;
  string fooBar = 2;
}
`)
		wsJsonFirst, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/json_first.proto": jsonFirstSrc}),
			Files:    []string{"acme/json_first.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsJsonFirst.Snapshot().RenameSymbol("acme.trap.JsonFirst.foo_bar", "foo__bar"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenameSymbol(earlier foo_bar -> foo__bar) = %v, want ErrRenameConflict", err)
		}
		if _, err := wsJsonFirst.Snapshot().RenameSymbol("acme.trap.JsonFirst.foo_bar", "clean_field"); err != nil {
			t.Fatalf("RenameSymbol(earlier foo_bar -> clean_field) = %v, want nil", err)
		}

		//   3. Enum stripped-prefix collisions: renaming enclosing `enum Foo` -> `Bar` when
		//      `FOO_VAL`, `BAR_VAL`, `VAL` exist MUST fail, and renaming earlier `FOO_VAL` -> `FOO__VAL`
		//      MUST fail; whereas an unrelated case-only collision `ALPHA = 1; alpha = 2;` inside
		//      `enum CaseDup` MUST still allow renaming `CaseDup` -> `CleanEnum`.
		enumPrefixSrc := []byte(`syntax = "proto3";
package acme.trap;

enum Foo {
  ZERO = 0;
  FOO_VAL = 1;
  BAR_VAL = 2;
  VAL = 3;
}
`)
		wsEnumPref, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/enum_pref.proto": enumPrefixSrc}),
			Files:    []string{"acme/enum_pref.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsEnumPref.Snapshot().RenameSymbol("acme.trap.Foo", "Bar"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenameSymbol(enum Foo -> Bar shifting stripped-prefix collision) = %v, want ErrRenameConflict", err)
		}
		if _, err := wsEnumPref.Snapshot().RenameSymbol("acme.trap.FOO_VAL", "FOO__VAL"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenameSymbol(earlier FOO_VAL -> FOO__VAL) = %v, want ErrRenameConflict", err)
		}
		if _, err := wsEnumPref.Snapshot().RenameSymbol("acme.trap.Foo", "CleanEnum"); err != nil {
			t.Fatalf("RenameSymbol(enum Foo -> CleanEnum resolving stripped-prefix collision) = %v, want nil", err)
		}

		enumUnrelatedCaseSrc := []byte(`syntax = "proto3";
package acme.trap;

enum CaseDup {
  CASE_ZERO = 0;
  ALPHA = 1;
  alpha = 2;
}
`)
		wsEnumUnrel, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/enum_case.proto": enumUnrelatedCaseSrc}),
			Files:    []string{"acme/enum_case.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsEnumUnrel.Snapshot().RenameSymbol("acme.trap.CaseDup", "CleanEnum"); err != nil {
			t.Fatalf("RenameSymbol(enum CaseDup -> CleanEnum with unrelated ALPHA/alpha collision) = %v, want nil", err)
		}

		// (g) Unscoped `CodeMapEntryConflict` isolation across distinct messages in the same file,
		// 3-way collision fixes independent of declaration order, `enum FooBar -> Foo_Bar` stripped-prefix
		// preservation, `Partial: true` STYLE2024/STYLE2026 enforcement & unmasking invariance, and
		// dual RPC + stripped `RETENTION_SOURCE` `Any` payload parity on `local message`.
		unscopedMapSrc := []byte(`syntax = "proto3";
package acme.trap;

message Broken {
  map<string, int32> foo_bar = 1;
  message FooBarEntry {}
}

message Clean {
  int32 x = 1;
}
`)
		wsUnscopedMap, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/unscoped_map.proto": unscopedMapSrc}),
			Files:    []string{"acme/unscoped_map.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			sym     protoreflect.FullName
			newName string
		}{
			{"acme.trap.Clean.x", "foo_bar"},
			{"acme.trap.Clean.x", "fooBar"},
			{"acme.trap.Clean", "FooBarEntry"},
		} {
			if _, err := wsUnscopedMap.Snapshot().RenameSymbol(tc.sym, tc.newName); err != nil {
				t.Fatalf("RenameSymbol(%s -> %s) falsely blocked by Broken's MapEntry conflict: %v", tc.sym, tc.newName, err)
			}
		}

		// 3-way `json_name` and `CodeEnumPrefixConflict` collision fixes independent of declaration order,
		// plus `enum FooBar -> Foo_Bar` rejection.
		threeWayJsonSrc := []byte(`syntax = "proto3";
package acme.trap;

message ThreeJson {
  string foo_bar = 1;
  string foo__bar = 2;
  string fooBar = 3;
}
`)
		wsThreeJson, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/three_json.proto": threeWayJsonSrc}),
			Files:    []string{"acme/three_json.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, fld := range []protoreflect.FullName{
			"acme.trap.ThreeJson.foo_bar",
			"acme.trap.ThreeJson.foo__bar",
			"acme.trap.ThreeJson.fooBar",
		} {
			if _, err := wsThreeJson.Snapshot().RenameSymbol(fld, "clean_field"); err != nil {
				t.Fatalf("3-way json_name RenameSymbol(%s -> clean_field) = %v, want nil", fld, err)
			}
		}

		threeWayEnumSrc := []byte(`syntax = "proto3";
package acme.trap;

enum FooBar {
  ZERO = 0;
  FOO_BAR_VAL = 1;
  FOO__BAR_VAL = 2;
  VAL = 3;
}
`)
		wsThreeEnum, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/three_enum.proto": threeWayEnumSrc}),
			Files:    []string{"acme/three_enum.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsThreeEnum.Snapshot().RenameSymbol("acme.trap.FOO_BAR_VAL", "CLEAN_VAL"); err != nil {
			t.Fatalf("3-way enum-prefix RenameSymbol(FOO_BAR_VAL -> CLEAN_VAL) = %v, want nil", err)
		}

		twoWayEnumPrefixSrc := []byte(`syntax = "proto3";
package acme.trap;

enum FooBar {
  ZERO = 0;
  FOO_BAR_VAL = 1;
  VAL = 2;
}
`)
		wsTwoEnumPref, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/two_enum.proto": twoWayEnumPrefixSrc}),
			Files:    []string{"acme/two_enum.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsTwoEnumPref.Snapshot().RenameSymbol("acme.trap.FooBar", "Foo_Bar"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenameSymbol(enum FooBar -> Foo_Bar keeping stripped-prefix conflict) = %v, want ErrRenameConflict", err)
		}
		if _, err := wsTwoEnumPref.Snapshot().RenameSymbol("acme.trap.FooBar", "CleanEnum"); err != nil {
			t.Fatalf("RenameSymbol(enum FooBar -> CleanEnum) = %v, want nil", err)
		}

		// `Partial: true` STYLE2024 / STYLE2026 enforcement on broken files & unmasking invariance.
		brokenStyle26Src := []byte(`edition = "2026";
package good_pkg;

export message Broken {
  UnknownType missing = 1;
}

export message Target {
  string has_baz = 1;
  string foo = 2;
  string bar = 3;
  string has_alpha_value = 4;
  string has_alpha = 5;
}
`)
		wsBrokenStyle, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/broken_style.proto": brokenStyle26Src}),
			Files:    []string{"acme/broken_style.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsBrokenStyle.Snapshot().RenamePackage("good_pkg", "BAD_PKG"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenamePackage(good_pkg -> BAD_PKG on broken Edition 2026 file) = %v, want ErrRenameConflict", err)
		}
		for _, tc := range []struct {
			sym     protoreflect.FullName
			newName string
		}{
			{"good_pkg.Target", "bad_snake_msg"},
			{"good_pkg.Target.bar", "BAD_UPPER"},
			{"good_pkg.Target.bar", "descriptor"},
			{"good_pkg.Target.bar", "has_foo"},
			{"good_pkg.Target.bar", "foo_value"},
			{"good_pkg.Target.bar", "baz"},
			{"good_pkg.Target.has_alpha", "alpha_value"},
		} {
			if _, err := wsBrokenStyle.Snapshot().RenameSymbol(tc.sym, tc.newName); !errors.Is(err, ErrRenameConflict) {
				t.Fatalf("RenameSymbol(%s -> %s on broken Edition 2026 file) = %v, want ErrRenameConflict", tc.sym, tc.newName, err)
			}
		}

		unmaskStyleSrc := []byte(`edition = "2024";
package acme.v1;

export message bad_unrelated_msg {
  string id = 1;
}

export message GoodMsg {
  string dup = 1;
  int32 dup = 2;
}
`)
		wsUnmask, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/unmask.proto": unmaskStyleSrc}),
			Files:    []string{"acme/unmask.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		unmaskSecondDupOff := bytes.Index(unmaskStyleSrc, []byte("int32 dup = 2")) + len("int32 ") + 1
		if _, err := wsUnmask.Snapshot().Rename("acme/unmask.proto", unmaskSecondDupOff, "clean_field"); err != nil {
			t.Fatalf("Rename(resolving dup with pre-existing bad_unrelated_msg) = %v, want nil", err)
		}

		// Dual RPC + stripped `RETENTION_SOURCE` `Any` payload when dependency has
		// `export enum DualType` followed by `local message DualType`.
		cleanDualDepSrc := []byte(`edition = "2024";
package p1;

import "google/protobuf/descriptor.proto";
import "google/protobuf/any.proto";

export message DualType {
  string f = 1;
}

extend google.protobuf.MessageOptions {
  google.protobuf.Any src_any = 50001 [retention = RETENTION_SOURCE];
}
`)
		dualConsumerSrc := []byte(`edition = "2024";
package app;

import "p1/dep.proto";

service Api {
  rpc Call(p1.DualType) returns (p1.DualType);
}

export message Consumer {
  option (p1.src_any) = {
    [type.googleapis.com/p1.DualType]: { f: "hello" }
  };
}
`)
		wsDualBuild, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"p1/dep.proto":       cleanDualDepSrc,
				"app/consumer.proto": dualConsumerSrc,
			}),
			Files:                  []string{"p1/dep.proto", "app/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		dualCompRes, err := wsDualBuild.Snapshot().Compile([]string{"app/consumer.proto"}, CompileOptions{
			IncludeImports:      true,
			RetainSourceOptions: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		dualCF, _ := dualCompRes.Set().FileByPath("app/consumer.proto")
		dualStrippedSet, err := descriptor.BuildFileDescriptorSet(dualCompRes.DescriptorSet(), descriptor.BuildOptions{
			Annotations: map[string]*descriptor.SourceAnnotations{
				"app/consumer.proto": {ReferencedSymbols: dualCF.ReferencedSymbols()},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		editedDualDepSrc := []byte(`edition = "2024";
package p1;

import "google/protobuf/descriptor.proto";
import "google/protobuf/any.proto";

export enum DualType {
  Z = 0;
}

local message DualType {
  string f = 1;
}

extend google.protobuf.MessageOptions {
  google.protobuf.Any src_any = 50001 [retention = RETENTION_SOURCE];
}
`)
		wsDualPre, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"p1/dep.proto": editedDualDepSrc}),
			Files:                  []string{"p1/dep.proto"},
			Descriptors:            dualStrippedSet,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		wsDualRO, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"p1/dep.proto":       editedDualDepSrc,
				"app/consumer.proto": dualConsumerSrc,
			}),
			Files:                  []string{"p1/dep.proto"},
			ReadOnlyFiles:          []string{"app/consumer.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		dualEnumOff := bytes.Index(editedDualDepSrc, []byte("export enum DualType")) + len("export enum ") + 2
		dualLocalMsgOff := bytes.Index(editedDualDepSrc, []byte("local message DualType")) + len("local message ") + 2
		if _, err := wsDualPre.Snapshot().PrepareRename("p1/dep.proto", dualEnumOff); err != nil {
			t.Fatalf("dual RPC+Any Pre PrepareRename(export enum DualType) = %v, want nil", err)
		}
		if _, err := wsDualRO.Snapshot().PrepareRename("p1/dep.proto", dualEnumOff); err != nil {
			t.Fatalf("dual RPC+Any RO PrepareRename(export enum DualType) = %v, want nil", err)
		}
		if _, err := wsDualPre.Snapshot().PrepareRename("p1/dep.proto", dualLocalMsgOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("dual RPC+Any Pre PrepareRename(local message DualType) = %v, want ErrReadOnly", err)
		}
		if _, err := wsDualRO.Snapshot().PrepareRename("p1/dep.proto", dualLocalMsgOff); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("dual RPC+Any RO PrepareRename(local message DualType) = %v, want ErrReadOnly", err)
		}

		// (h) Dual STYLE2026 prefix+suffix (`has_alpha_value` with `alpha_value` + `bar -> has_alpha`),
		// nested/multi-conflict `detectMapConflicts` unmasking invariance (`Outer` + `Inner` and
		// `message FooEntry` + `map foo` + `int32 FooEntry`), custom-option JSON identifier rename
		// preservation (`[json_name = "bar"]` and `allow_alias` / `(pb.enumvalue.json).string`), and
		// tagless incomplete enum value `hasValidNum` isolation (`reserved 0; FOO = ;` and `FOO = ; bar = ;`).
		dualStyle26Src := []byte(`edition = "2026";
package good_pkg;

export message Target {
  string alpha_value = 1;
  string has_alpha_value = 2;
  string bar = 3;
}
`)
		wsDualStyle, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/dual_style26.proto": dualStyle26Src}),
			Files:    []string{"acme/dual_style26.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsDualStyle.Snapshot().RenameSymbol("good_pkg.Target.bar", "has_alpha"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenameSymbol(bar -> has_alpha creating dual _value STYLE2026 collision) = %v, want ErrRenameConflict", err)
		}

		nestedMapUnmaskSrc := []byte(`syntax = "proto3";
package acme.trap;

message Outer {
  message FooEntry {}
  map<string, int32> foo = 1;
  int32 BarEntry = 2;
  map<string, int32> bar = 3;
  message Inner {
    message BazEntry {}
    map<string, int32> baz = 1;
  }
}
`)
		wsNestedMap, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/nested_map.proto": nestedMapUnmaskSrc}),
			Files:    []string{"acme/nested_map.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsNestedMap.Snapshot().RenameSymbol("acme.trap.Outer.foo", "clean_foo"); err != nil {
			t.Fatalf("RenameSymbol(Outer.foo -> clean_foo with untouched Inner/sibling map conflicts) = %v, want nil", err)
		}

		msgMapFieldTripleSrc := []byte(`syntax = "proto3";
package acme.trap;

message Outer {
  message FooEntry {}
  map<string, int32> foo = 1;
  int32 FooEntry = 2;
}
`)
		wsTripleMap, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/triple_map.proto": msgMapFieldTripleSrc}),
			Files:    []string{"acme/triple_map.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		tripleMsgOff := bytes.Index(msgMapFieldTripleSrc, []byte("message FooEntry")) + len("message ") + 2
		if _, err := wsTripleMap.Snapshot().Rename("acme/triple_map.proto", tripleMsgOff, "CleanMsg"); err != nil {
			t.Fatalf("Rename(message FooEntry -> CleanMsg with map foo + int32 FooEntry) = %v, want nil", err)
		}

		multiMapFieldSrc := []byte(`syntax = "proto3";
package acme.trap;

message Outer {
  map<string, int32> foo_bar = 1;
  map<string, int32> fooBar = 2;
  int32 FooBarEntry = 3;
}
`)
		wsMultiMap, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/multi_map.proto": multiMapFieldSrc}),
			Files:    []string{"acme/multi_map.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsMultiMap.Snapshot().RenameSymbol("acme.trap.Outer.fooBar", "clean_map"); err != nil {
			t.Fatalf("RenameSymbol(Outer.fooBar -> clean_map with remaining foo_bar + FooBarEntry) = %v, want nil", err)
		}

		customJsonDupSrc := []byte(`syntax = "proto3";
package acme.trap;

message M {
  string bar = 1;
  int32 dup = 2;
  string dup = 3 [json_name = "bar"];
}
`)
		wsCustomJson, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/custom_json.proto": customJsonDupSrc}),
			Files:    []string{"acme/custom_json.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		customJsonDupOff := bytes.Index(customJsonDupSrc, []byte("string dup = 3")) + len("string ") + 1
		if _, err := wsCustomJson.Snapshot().Rename("acme/custom_json.proto", customJsonDupOff, "valid_name"); err != nil {
			t.Fatalf("Rename(dup with custom [json_name = \"bar\"] -> valid_name) = %v, want nil", err)
		}

		customJsonRevSrc := []byte(`syntax = "proto3";
package acme.trap;

message M {
  string dup = 1 [json_name = "bar"];
  int32 dup = 2;
  string bar = 3;
  string clean = 4;
}
`)
		wsCustomJsonRev, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/custom_json_rev.proto": customJsonRevSrc}),
			Files:    []string{"acme/custom_json_rev.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		customJsonRevOff := bytes.Index(customJsonRevSrc, []byte("string dup = 1")) + len("string ") + 1
		if _, err := wsCustomJsonRev.Snapshot().Rename("acme/custom_json_rev.proto", customJsonRevOff, "valid_name"); err != nil {
			t.Fatalf("Rename(first dup with custom [json_name = \"bar\"] -> valid_name) = %v, want nil", err)
		}
		if _, err := wsCustomJsonRev.Snapshot().RenameSymbol("acme.trap.M.clean", "bar"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenameSymbol(clean -> bar colliding with custom json_name) = %v, want ErrRenameConflict", err)
		}

		enumAliasMismatchSrc := []byte(`edition = "2026";
package acme.trap;
import "google/protobuf/json_enumvalue_options.proto";

export enum AliasE {
  option allow_alias = true;
  PRIMARY = 0 [(pb.enumvalue.json).string = "P"];
  ALIAS = 0;
}

export enum DupJsonE {
  BAR = 0;
  DUP = 1;
  DUP = 2 [(pb.enumvalue.json).string = "BAR"];
}
`)
		wsEnumJson, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/enum_json.proto": enumAliasMismatchSrc}),
			Files:                  []string{"acme/enum_json.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsEnumJson.Snapshot().RenameSymbol("acme.trap.PRIMARY", "CLEAN_PRIMARY"); err != nil {
			t.Fatalf("RenameSymbol(PRIMARY -> CLEAN_PRIMARY under allow_alias JSON mismatch) = %v, want nil", err)
		}
		if _, err := wsEnumJson.Snapshot().RenameSymbol("acme.trap.ALIAS", "CLEAN_ALIAS"); err != nil {
			t.Fatalf("RenameSymbol(ALIAS -> CLEAN_ALIAS under allow_alias JSON mismatch) = %v, want nil", err)
		}
		enumDupCustomOff := bytes.Index(enumAliasMismatchSrc, []byte("DUP = 2")) + 1
		if _, err := wsEnumJson.Snapshot().Rename("acme/enum_json.proto", enumDupCustomOff, "VALID_VAL"); err != nil {
			t.Fatalf("Rename(DUP = 2 with custom JSON \"BAR\" -> VALID_VAL) = %v, want nil", err)
		}
		enumDupPlainOff := bytes.Index(enumAliasMismatchSrc, []byte("DUP = 1")) + 1
		if _, err := wsEnumJson.Snapshot().Rename("acme/enum_json.proto", enumDupPlainOff, "BAR"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(DUP = 1 -> BAR colliding with BAR) = %v, want ErrRenameConflict", err)
		}

		aliasOwnerSrc := []byte(`edition = "2026";
package acme.aliasowner;
import "google/protobuf/json_enumvalue_options.proto";

export enum AliasOwnerE {
  option allow_alias = true;
  FIRST = 0 [(pb.enumvalue.json).string = "BAR"];
  CLEAN = 0 [(pb.enumvalue.json).string = "BAR"];
  OTHER = 1 [(pb.enumvalue.json).string = "BAR"];
}
`)
		wsAliasOwner, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"acme/alias_owner.proto": aliasOwnerSrc}),
			Files:                  []string{"acme/alias_owner.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsAliasOwner.Snapshot().RenameSymbol("acme.aliasowner.CLEAN", "BAR"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenameSymbol(CLEAN -> BAR joining existing custom JSON conflict with OTHER) = %v, want ErrRenameConflict", err)
		}

		incEnumResZeroSrc := []byte(`syntax = "proto2";
package acme.trap;

enum E {
  reserved 0;
  FOO = ;
}
`)
		wsIncResZero, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/inc_res0.proto": incEnumResZeroSrc}),
			Files:    []string{"acme/inc_res0.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsIncResZero.Snapshot().RenameSymbol("acme.trap.FOO", "BAR"); err != nil {
			t.Fatalf("RenameSymbol(tagless FOO -> BAR under reserved 0) = %v, want nil", err)
		}

		incEnumPrefSrc := []byte(`syntax = "proto3";
package acme.trap;

enum E {
  FOO = ;
  bar = ;
}
`)
		wsIncPref, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"acme/inc_pref.proto": incEnumPrefSrc}),
			Files:    []string{"acme/inc_pref.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wsIncPref.Snapshot().RenameSymbol("acme.trap.bar", "foo"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("RenameSymbol(tagless bar -> foo colliding with FOO) = %v, want ErrRenameConflict", err)
		}
	})
}

func TestDirtyWorkspaceSlotPollutionAndConflictRepairRenameRapid(t *testing.T) {
	t.Parallel()

	type dirtyFaultKind uint8
	const (
		dirtyPollutePkgOpt dirtyFaultKind = iota
		dirtyPolluteTypeOpt
		dirtyPolluteWrongFieldOpt
		dirtyTruncatedMap
		dirtyTruncatedOpt
		dirtyCrossKindHolder
		dirtyRepairableDup
	)
	allFaults := []dirtyFaultKind{
		dirtyPollutePkgOpt,
		dirtyPolluteTypeOpt,
		dirtyPolluteWrongFieldOpt,
		dirtyTruncatedMap,
		dirtyTruncatedOpt,
		dirtyCrossKindHolder,
		dirtyRepairableDup,
	}
	faultSetGen := rapid.SliceOfNDistinct(
		rapid.SampledFrom(allFaults),
		1,
		len(allFaults),
		rapid.ID[dirtyFaultKind],
	)
	triviaOpts := protogen.DefaultTriviaOptions()

	baseDepSrc := `syntax = "proto3";
package dep.v1;
import "google/protobuf/descriptor.proto";

message Cfg {
  int32 val = 1;
}

extend google.protobuf.MessageOptions {
  Cfg cfg = 50001;
}

message DepMsg {
  int32 id = 1;
}
`
	depSrcGen := rapid.OneOf(
		rapid.Just(baseDepSrc),
		rapid.Custom(func(rt *rapid.T) string {
			return protogen.PerturbTrivia(rt, baseDepSrc, triviaOpts)
		}),
	)

	rapid.Check(t, func(rt *rapid.T) {
		roDirty := rapid.Bool().Draw(rt, "ro_dirty")
		faultList := faultSetGen.Draw(rt, "dirty_faults")
		depSrc := depSrcGen.Draw(rt, "dep_src")

		hasFault := func(k dirtyFaultKind) bool {
			return slices.Contains(faultList, k)
		}
		pollutePkgOpt := hasFault(dirtyPollutePkgOpt)
		polluteTypeOpt := hasFault(dirtyPolluteTypeOpt)
		polluteWrongFieldOpt := hasFault(dirtyPolluteWrongFieldOpt)
		injectTruncatedMap := hasFault(dirtyTruncatedMap)
		injectTruncatedOpt := hasFault(dirtyTruncatedOpt)
		injectCrossKindHolder := hasFault(dirtyCrossKindHolder)
		injectRepairableDup := hasFault(dirtyRepairableDup)
		var app strings.Builder
		app.WriteString(`syntax = "proto3";
package app.v1;
import "google/protobuf/descriptor.proto";
import "dep/v1/dep.proto";
option (google.protobuf.FileOptions.java_package) = "com.app.v1";
`)
		if pollutePkgOpt {
			app.WriteString("option (dep.v1) = 1;\n")
		}
		if polluteTypeOpt && !roDirty {
			app.WriteString("option (CleanMsg) = 1;\n")
			app.WriteString("option (CleanEnum) = 1;\n")
			app.WriteString("option (CleanSvc) = 1;\n")
			app.WriteString("extend CleanEnum { int32 bad_ext = 100; }\n")
		}
		if polluteWrongFieldOpt && !roDirty {
			app.WriteString("option (OtherMsg.clean_fld) = 1;\n")
		}

		app.WriteString(`
message CleanMsg {
  option (dep.v1.cfg).(dep.v1.Cfg.val) = 7;
  dep.v1.DepMsg dep_ref = 1;
  oneof clean_oneof {
    string branch_a = 2;
  }
`)
		if injectTruncatedMap {
			app.WriteString("  map<string, int32>;\n")
		}
		if polluteTypeOpt && !roDirty {
			app.WriteString("  CleanSvc bad_type_fld = 99;\n")
		}
		if injectTruncatedOpt {
			app.WriteString("  optional int32;\n")
		}
		if injectRepairableDup {
			app.WriteString("  string taken_json = 10;\n  int32 dup_fld = 11;\n  string dup_fld = 12 [json_name = \"taken_json\"];\n")
		}
		app.WriteString("}\n\n")

		app.WriteString(`message OtherMsg {
  int32 clean_fld = 1;
  option (dep.v1.cfg) = {
`)
		if polluteWrongFieldOpt && !roDirty {
			app.WriteString("    [OtherMsg.clean_fld]: 1\n")
		} else {
			app.WriteString("    val: 3\n")
		}
		app.WriteString(`  };
}

enum CleanEnum {
  CLEAN_ZERO = 0;
  CLEAN_ONE = 1;
}

service CleanSvc {
  rpc Call(CleanMsg) returns (OtherMsg);
}
`)
		if injectCrossKindHolder {
			app.WriteString(`
message Holder {
  string x = 1;
  extend google.protobuf.MessageOptions {
    string x = 50002;
  }
}

message HolderUse {
  option (Holder.x) = "hello";
}
`)
		}

		filesMap := map[string][]byte{
			"dep/v1/dep.proto": []byte(depSrc),
			"app/v1/app.proto": []byte(app.String()),
		}
		entryFiles := []string{"dep/v1/dep.proto", "app/v1/app.proto"}
		var roFiles []string
		if roDirty && (pollutePkgOpt || polluteTypeOpt || polluteWrongFieldOpt) {
			var ro strings.Builder
			ro.WriteString(`syntax = "proto3";
package ro.v1;
import "google/protobuf/descriptor.proto";
import "app/v1/app.proto";
import "dep/v1/dep.proto";
message RoCfg { int32 v = 1; }
extend google.protobuf.MessageOptions { RoCfg ro_cfg = 50099; }
`)
			if pollutePkgOpt {
				ro.WriteString("option (dep.v1) = 1;\n")
			}
			if polluteTypeOpt {
				ro.WriteString("option (app.v1.CleanMsg) = 1;\noption (app.v1.CleanEnum) = 1;\noption (app.v1.CleanSvc) = 1;\n")
			}
			if polluteWrongFieldOpt {
				ro.WriteString("option (app.v1.OtherMsg.clean_fld) = 1;\nmessage RoM { option (ro.v1.ro_cfg) = { [app.v1.OtherMsg.clean_fld]: 1 }; }\n")
			}
			filesMap["ro/v1/ro.proto"] = []byte(ro.String())
			roFiles = []string{"ro/v1/ro.proto"}
		}

		ws, err := New(Options{
			Resolver:               source.MustNewMap(filesMap),
			Files:                  entryFiles,
			ReadOnlyFiles:          roFiles,
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatalf("workspace.New failed: %v", err)
		}
		snap := ws.Snapshot()

		// 1. SemanticTokens must remain monotonic/non-overlapping and never panic.
		toks, err := snap.SemanticTokens("app/v1/app.proto")
		if err != nil {
			rt.Fatalf("SemanticTokens failed: %v", err)
		}
		prevOff := 0
		for _, st := range toks {
			if st.Span.Start < prevOff || st.Span.End < st.Span.Start {
				rt.Fatalf("non-monotonic SemanticToken %+v after %d", st, prevOff)
			}
			prevOff = st.Span.End
		}

		// 2. References on CleanMsg, CleanEnum, CleanSvc, and OtherMsg.clean_fld must
		// NEVER bind invalid `(CleanMsg)` / `(OtherMsg.clean_fld)` / `[OtherMsg.clean_fld]` slots.
		appBytes := filesMap["app/v1/app.proto"]
		declChecks := []struct {
			symName protoreflect.FullName
			needle  string
			offAdd  int
		}{
			{"app.v1.CleanMsg", "message CleanMsg", len("message ")},
			{"app.v1.CleanEnum", "enum CleanEnum", len("enum ")},
			{"app.v1.CleanSvc", "service CleanSvc", len("service ")},
			{"app.v1.OtherMsg.clean_fld", "int32 clean_fld = 1", len("int32 ")},
		}
		for _, dc := range declChecks {
			declOff := bytes.Index(appBytes, []byte(dc.needle)) + dc.offAdd
			locs, rErr := snap.References("app/v1/app.proto", declOff, false)
			if rErr != nil {
				rt.Fatalf("References(%s) failed: %v", dc.symName, rErr)
			}
			for _, loc := range locs {
				if loc.File == "ro/v1/ro.proto" {
					rt.Fatalf("invalid option/bracket slot in ro.proto bound to %s: %+v", dc.symName, loc)
				}
				if loc.File == "app/v1/app.proto" && loc.Span.Start > 0 {
					prevByte := appBytes[loc.Span.Start-1]
					if (prevByte == '(' || prevByte == '[') && dc.symName != "app.v1.CleanMsg" {
						rt.Fatalf("invalid option/bracket slot in app.proto bound to %s: %+v", dc.symName, loc)
					}
					if prevByte == '(' && dc.symName == "app.v1.CleanMsg" {
						// Valid RPC `Call(CleanMsg)` has `Call` immediately before `(`, whereas `option (CleanMsg)` has whitespace.
						if loc.Span.Start >= 2 && (appBytes[loc.Span.Start-2] == ' ' || appBytes[loc.Span.Start-2] == '\t') {
							rt.Fatalf("invalid `option (CleanMsg)` bound to CleanMsg: %+v", loc)
						}
					}
				}
			}
		}

		// 3. Cross-kind `Holder.x` field vs extension rebinding.
		if injectCrossKindHolder {
			fldOff := bytes.Index(appBytes, []byte("string x = 1")) + len("string ")
			planFld, fErr := snap.Rename("app/v1/app.proto", fldOff, "x_field")
			if fErr != nil {
				rt.Fatalf("Rename(Holder.x regular field -> x_field) failed: %v", fErr)
			}
			afterFld, _ := snap.ApplyRename(planFld)
			afterFldSrc, _ := afterFld.ReadFile("app/v1/app.proto")
			if !bytes.Contains(afterFldSrc, []byte(`option (Holder.x) = "hello";`)) {
				rt.Fatalf("renaming regular field Holder.x corrupted extension use `option (Holder.x)`:\n%s", afterFldSrc)
			}

			extOff := bytes.Index(appBytes, []byte("string x = 50002")) + len("string ")
			planExt, eErr := snap.Rename("app/v1/app.proto", extOff, "x_ext")
			if eErr != nil {
				rt.Fatalf("Rename(Holder.x extension -> x_ext) failed: %v", eErr)
			}
			afterExt, _ := snap.ApplyRename(planExt)
			afterExtSrc, _ := afterExt.ReadFile("app/v1/app.proto")
			if !bytes.Contains(afterExtSrc, []byte(`option (Holder.x_ext) = "hello";`)) {
				rt.Fatalf("renaming extension Holder.x missed `option (Holder.x)`:\n%s", afterExtSrc)
			}
		}

		// 4. Dirty-neighbor immunity: RenamePackage, Rename CleanMsg -> Entry,
		// Rename clean_oneof -> _, Rename OtherMsg.clean_fld -> clean_fld2,
		// and parenthesized regular option field `(dep.v1.Cfg.val)` renames must all succeed!
		pkgPlan, err := snap.RenamePackage("dep.v1", "dep.v2")
		if err != nil {
			rt.Fatalf("RenamePackage(dep.v1 -> dep.v2) failed under dirty neighbors: %v\napp:\n%s", err, appBytes)
		}
		afterPkg, _ := snap.ApplyRename(pkgPlan)
		afterPkgSrc, _ := afterPkg.ReadFile("app/v1/app.proto")
		if !bytes.Contains(afterPkgSrc, []byte("option (dep.v2.cfg).(dep.v2.Cfg.val) = 7;")) {
			rt.Fatalf("RenamePackage did not rewrite parenthesized regular option field `(dep.v1.Cfg.val)`:\n%s", afterPkgSrc)
		}
		if _, err := snap.RenameSymbol("dep.v1.Cfg.val", "val2"); err != nil {
			rt.Fatalf("RenameSymbol(dep.v1.Cfg.val -> val2) failed: %v", err)
		}
		if _, err := snap.RenameSymbol("app.v1.CleanMsg", "Entry"); err != nil {
			rt.Fatalf("RenameSymbol(CleanMsg -> Entry) failed under dirty neighbors: %v\napp:\n%s", err, appBytes)
		}
		if _, err := snap.RenameSymbol("app.v1.CleanMsg.clean_oneof", "_"); err != nil {
			rt.Fatalf("RenameSymbol(clean_oneof -> _) failed under dirty neighbors: %v\napp:\n%s", err, appBytes)
		}
		if _, err := snap.RenameSymbol("app.v1.OtherMsg.clean_fld", "clean_fld2"); err != nil {
			rt.Fatalf("RenameSymbol(OtherMsg.clean_fld -> clean_fld2) failed under dirty neighbors: %v", err)
		}
		if _, err := snap.RenameSymbol("app.v1.CleanEnum", "CleanEnum2"); err != nil {
			rt.Fatalf("RenameSymbol(CleanEnum -> CleanEnum2) failed under dirty neighbors: %v", err)
		}
		if _, err := snap.RenameSymbol("app.v1.CleanSvc", "CleanSvc2"); err != nil {
			rt.Fatalf("RenameSymbol(CleanSvc -> CleanSvc2) failed under dirty neighbors: %v", err)
		}

		// 5. Conflict-repair rename & paired negative control.
		if injectRepairableDup {
			dupOff := bytes.Index(appBytes, []byte("string dup_fld = 12")) + len("string ") + 1
			if _, err := snap.Rename("app/v1/app.proto", dupOff, "repaired_fld"); err != nil {
				rt.Fatalf("conflict-repair Rename(dup_fld -> repaired_fld) failed: %v", err)
			}
			if _, err := snap.RenameSymbol("app.v1.CleanMsg.dep_ref", "taken_json"); !errors.Is(err, ErrRenameConflict) {
				rt.Fatalf("negative control RenameSymbol(dep_ref -> taken_json) = %v, want ErrRenameConflict", err)
			}
		}
		if _, err := snap.RenameSymbol("app.v1.CleanMsg", "OtherMsg"); !errors.Is(err, ErrRenameConflict) {
			rt.Fatalf("negative control RenameSymbol(CleanMsg -> OtherMsg) = %v, want ErrRenameConflict", err)
		}
	})
}

func TestApplyEditsInvalidEditBoundaries(t *testing.T) {
	t.Parallel()

	src := []byte("abcdef")
	for _, tc := range []struct {
		name  string
		edits []TextEdit
	}{
		{
			name:  "negative_start",
			edits: []TextEdit{{Span: span.Span{Start: -1, End: 0}, NewText: "x"}},
		},
		{
			name:  "end_before_start",
			edits: []TextEdit{{Span: span.Span{Start: 3, End: 2}, NewText: "x"}},
		},
		{
			name:  "end_past_len",
			edits: []TextEdit{{Span: span.Span{Start: 2, End: len(src) + 1}, NewText: "x"}},
		},
		{
			name:  "zero_len_past_len",
			edits: []TextEdit{{Span: span.Span{Start: len(src) + 1, End: len(src) + 1}, NewText: "x"}},
		},
		{
			name: "overlapping_spans",
			edits: []TextEdit{
				{Span: span.Span{Start: 1, End: 4}, NewText: "X"},
				{Span: span.Span{Start: 3, End: 5}, NewText: "Y"},
			},
		},
		{
			name: "insertion_inside_replacement",
			edits: []TextEdit{
				{Span: span.Span{Start: 1, End: 4}, NewText: "X"},
				{Span: span.Span{Start: 2, End: 2}, NewText: "Y"},
			},
		},
		{
			name: "duplicate_non_empty_span",
			edits: []TextEdit{
				{Span: span.Span{Start: 2, End: 4}, NewText: "X"},
				{Span: span.Span{Start: 2, End: 4}, NewText: "Y"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ApplyEdits(src, tc.edits)
			if !errors.Is(err, ErrInvalidEdit) {
				t.Fatalf("ApplyEdits(%+v) = (%q, %v), want errors.Is(err, ErrInvalidEdit)", tc.edits, got, err)
			}
		})
	}

	origCopy := append([]byte(nil), src...)
	emptyOut, err := ApplyEdits(src, nil)
	if err != nil || string(emptyOut) != "abcdef" {
		t.Fatalf("ApplyEdits(nil) = (%q, %v), want (\"abcdef\", nil)", emptyOut, err)
	}
	emptyOut[0] = 'Z'
	if !bytes.Equal(src, origCopy) {
		t.Fatalf("ApplyEdits(nil) aliased input src: %q", src)
	}

	validEdits := []TextEdit{
		{Span: span.Span{Start: 6, End: 6}, NewText: "!"},
		{Span: span.Span{Start: 2, End: 4}, NewText: "CD"},
		{Span: span.Span{Start: 2, End: 2}, NewText: "("},
		{Span: span.Span{Start: 0, End: 0}, NewText: "^"},
		{Span: span.Span{Start: 4, End: 6}, NewText: "EF"},
	}
	patched, err := ApplyEdits(src, validEdits)
	if err != nil || string(patched) != "^ab(CDEF!" {
		t.Fatalf("ApplyEdits(valid touching boundaries) = (%q, %v), want (\"^ab(CDEF!\", nil)", patched, err)
	}
}
