package workspace

import (
	"bytes"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

func TestHoverSignaturesWireInfoFeaturesDocsAndIncompleteBuffers(t *testing.T) {
	t.Parallel()

	src := []byte(`// Detached file license header.

edition = "2024";
package acme.hover;

import "google/protobuf/timestamp.proto";

// Status tracks lifecycle readiness.
export enum Status {
  // Default unspecified state.
  STATUS_UNSPECIFIED = 0;
  STATUS_ACTIVE = 1; // Trailing inline doc on active!
}

/* Detached block comment above User */

// User represents an account holder.
// Second doc line.
export message User {
  // Primary identifier.
  string id = 1 [features.utf8_validation = NONE, default = "anon"];
  repeated int32 scores = 2;
  Status status = 3;
  google.protobuf.Timestamp updated_at = 4;
}

service Directory {
  // Fetches a single User.
  rpc Lookup(User) returns (stream User);
}
`)

	opts := DefaultOptions()
	opts.Resolver = source.MustNewMap(map[string][]byte{"acme/hover.proto": src})
	opts.Files = []string{"acme/hover.proto"}
	ws, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()

	// 1. Hover on `User` message: checks export modifier, resolved FeatureSet, and stripped 2-line leading doc (excluding detached block comment!).
	userOff := bytes.Index(src, []byte("export message User")) + len("export message ") + 1
	hUser, err := snap.Hover("acme/hover.proto", userOff)
	if err != nil || hUser == nil {
		t.Fatalf("Hover(User) = %v, err=%v", hUser, err)
	}
	if hUser.Signature != "export message acme.hover.User" {
		t.Fatalf("User Signature = %q", hUser.Signature)
	}
	if strings.Contains(hUser.Documentation, "Detached") || !strings.Contains(hUser.Documentation, "User represents an account holder.\nSecond doc line.") {
		t.Fatalf("User Documentation = %q", hUser.Documentation)
	}
	if hUser.Features == nil || hUser.Features.GetFieldPresence() != descriptorpb.FeatureSet_EXPLICIT {
		t.Fatalf("User Features = %v", hUser.Features)
	}
	if md := hUser.Markdown(); !strings.Contains(md, "```protobuf") || !strings.Contains(md, "Features:") {
		t.Fatalf("Markdown() missing expected sections:\n%s", md)
	}

	// 2. Hover on `id` field: wire info (tag, bytes wire type, json, default) + overridden `utf8_validation = NONE`!
	idOff := bytes.Index(src, []byte("string id = 1")) + len("string ") + 1
	hID, err := snap.Hover("acme/hover.proto", idOff)
	if err != nil || hID == nil {
		t.Fatalf("Hover(id) = %v, err=%v", hID, err)
	}
	if !strings.Contains(hID.WireInfo, "tag=1") || !strings.Contains(hID.WireInfo, "wire=bytes") || !strings.Contains(hID.WireInfo, `default=anon`) {
		t.Fatalf("id WireInfo = %q", hID.WireInfo)
	}
	if hID.Features.GetUtf8Validation() != descriptorpb.FeatureSet_NONE {
		t.Fatalf("id Utf8Validation = %v, want NONE", hID.Features.GetUtf8Validation())
	}

	// 3. Hover on `STATUS_ACTIVE`: trailing inline comment fallback + `value=1`!
	actOff := bytes.Index(src, []byte("STATUS_ACTIVE")) + 2
	hAct, err := snap.Hover("acme/hover.proto", actOff)
	if err != nil || hAct == nil {
		t.Fatalf("Hover(STATUS_ACTIVE) = %v, err=%v", hAct, err)
	}
	if hAct.WireInfo != "value=1" || hAct.Documentation != "Trailing inline doc on active!" {
		t.Fatalf("STATUS_ACTIVE hover = %+v", hAct)
	}

	// 4. Hover on WKT reference `google.protobuf.Timestamp` -> extracts documentation from embedded timestamp.proto!
	tsOff := bytes.Index(src, []byte("Timestamp")) + 2
	hTS, err := snap.Hover("acme/hover.proto", tsOff)
	if err != nil || hTS == nil || hTS.FullName != "google.protobuf.Timestamp" || hTS.Documentation == "" {
		t.Fatalf("Hover(Timestamp WKT) = %+v, err=%v", hTS, err)
	}

	// 5. Hover on RPC method `Lookup` -> streaming signature!
	rpcOff := bytes.Index(src, []byte("Lookup")) + 2
	hRPC, err := snap.Hover("acme/hover.proto", rpcOff)
	if err != nil || hRPC == nil || !strings.Contains(hRPC.Signature, "returns (stream acme.hover.User)") {
		t.Fatalf("Hover(Lookup) = %+v, err=%v", hRPC, err)
	}

	// 6. Graceful fallback on an incomplete broken declaration!
	broken := []byte("syntax = \"proto3\";\npackage p;\n// Live hover on unfinished message\nmessage Draft {\n  // Half-typed field\n  string pending\n")
	snapBroken, err := snap.Open("acme/draft.proto", broken)
	if err != nil {
		t.Fatalf("Open(draft): %v", err)
	}
	draftOff := bytes.Index(broken, []byte("Draft")) + 2
	hDraft, err := snapBroken.Hover("acme/draft.proto", draftOff)
	if err != nil || hDraft == nil || !strings.Contains(hDraft.Documentation, "Live hover on unfinished message") {
		t.Fatalf("Hover(Draft on broken buffer) = %+v, err=%v", hDraft, err)
	}

	// 7. Hover on `proto3` `optional` field retains `optional ` prefix despite synthetic oneof!
	p3Opt := []byte("syntax = \"proto3\";\npackage p;\nmessage M {\n  optional string nickname = 1;\n  oneof real_choice {\n    string alt = 2;\n  }\n}\n")
	snapP3, err := snap.Open("acme/p3_opt.proto", p3Opt)
	if err != nil {
		t.Fatalf("Open(p3_opt): %v", err)
	}
	nickOff := bytes.Index(p3Opt, []byte("nickname")) + 2
	hNick, err := snapP3.Hover("acme/p3_opt.proto", nickOff)
	if err != nil || hNick == nil || hNick.Signature != "optional string nickname = 1;" {
		t.Fatalf("Hover(proto3 optional nickname) = %+v, err=%v", hNick, err)
	}
	altOff := bytes.Index(p3Opt, []byte("alt = 2")) + 1
	hAlt, err := snapP3.Hover("acme/p3_opt.proto", altOff)
	if err != nil || hAlt == nil || hAlt.Signature != "string alt = 2;" {
		t.Fatalf("Hover(real oneof alt) = %+v, err=%v", hAlt, err)
	}

	// 8. Hover on `import` literal extracts target file's leading header doc, and
	// hover on a file whose descriptor linking fails falls back to CST symbol kind labels!
	docDep := []byte("// Top-level schema documentation.\nedition = \"2024\";\npackage acme.doc;\nexport message DocMsg {}\n")
	snapDoc, err := snap.Create("acme/doc_dep.proto", docDep)
	if err != nil {
		t.Fatalf("Create(doc_dep): %v", err)
	}
	unlinkedImporter := []byte("edition = \"2024\";\npackage acme.imp;\nimport \"acme/doc_dep.proto\";\nexport message Unlinked {\n  MissingType broken = 1;\n}\n")
	snapImp, err := snapDoc.Create("acme/imp.proto", unlinkedImporter)
	if err != nil {
		t.Fatalf("Create(imp): %v", err)
	}
	impOff := bytes.Index(unlinkedImporter, []byte("acme/doc_dep.proto")) + 4
	hImp, err := snapImp.Hover("acme/imp.proto", impOff)
	if err != nil || hImp == nil || !strings.Contains(hImp.Documentation, "Top-level schema documentation.") {
		t.Fatalf("Hover(import literal) = %+v, err=%v", hImp, err)
	}
	unlinkedMsgOff := bytes.Index(unlinkedImporter, []byte("Unlinked")) + 2
	hUnlinked, err := snapImp.Hover("acme/imp.proto", unlinkedMsgOff)
	if err != nil || hUnlinked == nil || !strings.Contains(hUnlinked.Signature, "message") {
		t.Fatalf("Hover(unlinked message fallback) = %+v, err=%v", hUnlinked, err)
	}

	// 9. Deprecated declarations and imports populate HoverInfo.Deprecated, HoverInfo.Descriptor, and *Deprecated* Markdown.
	depSrc := []byte("syntax = \"proto3\";\npackage acme.dep;\noption deprecated = true;\nmessage LegacyMsg {\n  option deprecated = true;\n  string old_id = 1 [deprecated = true];\n}\n")
	depImporter := []byte("syntax = \"proto3\";\npackage acme.dep;\nimport \"acme/legacy.proto\";\nmessage UseLegacy {\n  LegacyMsg m = 1;\n}\n")
	snapDep1, err := snap.Create("acme/legacy.proto", depSrc)
	if err != nil {
		t.Fatalf("Create(legacy): %v", err)
	}
	snapDep2, err := snapDep1.Create("acme/use_legacy.proto", depImporter)
	if err != nil {
		t.Fatalf("Create(use_legacy): %v", err)
	}
	legImpOff := bytes.Index(depImporter, []byte("acme/legacy.proto")) + 4
	hLegImp, err := snapDep2.Hover("acme/use_legacy.proto", legImpOff)
	if err != nil || hLegImp == nil || !hLegImp.Deprecated || hLegImp.Descriptor == nil || !strings.Contains(hLegImp.Markdown(), "*Deprecated*") {
		t.Fatalf("Hover(deprecated import) = %+v, err=%v", hLegImp, err)
	}
	legRefOff := bytes.Index(depImporter, []byte("LegacyMsg")) + 2
	hLegRef, err := snapDep2.Hover("acme/use_legacy.proto", legRefOff)
	if err != nil || hLegRef == nil || !hLegRef.Deprecated || hLegRef.Descriptor == nil || !strings.Contains(hLegRef.Markdown(), "*Deprecated*") {
		t.Fatalf("Hover(deprecated message ref) = %+v, err=%v", hLegRef, err)
	}
	oldFldOff := bytes.Index(depSrc, []byte("old_id")) + 2
	hOldFld, err := snapDep2.Hover("acme/legacy.proto", oldFldOff)
	if err != nil || hOldFld == nil || !hOldFld.Deprecated || hOldFld.Descriptor == nil || !strings.Contains(hOldFld.Markdown(), "*Deprecated*") {
		t.Fatalf("Hover(deprecated field) = %+v, err=%v", hOldFld, err)
	}

	// 10. proto2 group deprecation via compact `[deprecated = true]` AND body `option deprecated = true;`.
	grpSrc := []byte(`syntax = "proto2";
package acme.grp;

message Holder {
  optional group CompactDep = 1 [deprecated = true] {
    optional int32 a = 1;
  }
  optional group BodyDep = 2 {
    option deprecated = true;
    optional int32 b = 1;
  }
}
`)
	snapGrp, err := snap.Create("acme/grp_dep.proto", grpSrc)
	if err != nil {
		t.Fatalf("Create(grp_dep): %v", err)
	}
	for _, grpName := range []string{"CompactDep", "BodyDep"} {
		off := bytes.Index(grpSrc, []byte(grpName)) + 2
		hg, gErr := snapGrp.Hover("acme/grp_dep.proto", off)
		if gErr != nil || hg == nil || !hg.Deprecated || !strings.Contains(hg.Markdown(), "*Deprecated*") {
			t.Fatalf("Hover(proto2 group %s) = %+v, err=%v (want Deprecated=true)", grpName, hg, gErr)
		}
	}
}

func TestHoverTotalOverArbitraryOffsetsRapid(t *testing.T) {
	t.Parallel()

	src := []byte("edition = \"2026\";\npackage acme.v1;\n// Doc\nexport message Node {\n  string label = 1;\n}\n")
	ws, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"node.proto": src}),
		Files:                  []string{"node.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()

	rapid.Check(t, func(rt *rapid.T) {
		off := rapid.IntRange(-2, len(src)+2).Draw(rt, "off")
		h, err := snap.Hover("node.proto", off)
		if err != nil {
			rt.Fatalf("Hover(%d) returned error: %v", off, err)
		}
		if h != nil {
			if h.Signature == "" || h.Markdown() == "" {
				rt.Fatalf("non-nil HoverInfo(%d) has empty Signature/Markdown: %+v", off, h)
			}
			if h.Span.Start < 0 || h.Span.End > len(src) {
				rt.Fatalf("HoverInfo(%d) invalid Span %v", off, h.Span)
			}
		}
	})
}

func TestHoverMarkdownKindScopedFeaturesAndWireDetails(t *testing.T) {
	t.Parallel()

	src := []byte(`edition = "2024";
package acme.hover;

export enum Mode {
  MODE_UNSPECIFIED = 0;
  MODE_FAST = 1;
}

export message Packet {
  string label = 1;
  repeated int32 packed_vals = 2;
  repeated int32 expanded_vals = 3 [features.repeated_field_encoding = EXPANDED];
}

service Relay {
  rpc Send(Packet) returns (Packet);
}
`)
	ws, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"acme/packet.proto": src}),
		Files:                  []string{"acme/packet.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()

	hoverMDAt := func(needle string) string {
		t.Helper()
		idx := bytes.Index(src, []byte(needle))
		if idx < 0 {
			t.Fatalf("missing %q", needle)
		}
		h, hErr := snap.Hover("acme/packet.proto", idx+1)
		if hErr != nil || h == nil {
			t.Fatalf("Hover(%s) = (%v, %v)", needle, h, hErr)
		}
		return h.Markdown()
	}

	// Enum hover shows `enum_type=` and omits field-only `repeated_field_encoding` / `utf8_validation`.
	enumMD := hoverMDAt("Mode {")
	if !strings.Contains(enumMD, "`enum_type=") || strings.Contains(enumMD, "utf8_validation=") || strings.Contains(enumMD, "repeated_field_encoding=") {
		t.Fatalf("unexpected Enum hover Markdown:\n%s", enumMD)
	}

	// Message hover shows `message_encoding=` / `json_format=` and omits `enum_type=` / `utf8_validation=`.
	msgMD := hoverMDAt("Packet {")
	if !strings.Contains(msgMD, "`message_encoding=") || !strings.Contains(msgMD, "`json_format=") || strings.Contains(msgMD, "enum_type=") || strings.Contains(msgMD, "utf8_validation=") {
		t.Fatalf("unexpected Message hover Markdown:\n%s", msgMD)
	}

	// Field hover shows wire tag/kind/cardinality, `packed = true` only when packed, and field features (`field_presence=`).
	packedMD := hoverMDAt("packed_vals = 2")
	if !strings.Contains(packedMD, "tag `2`") || !strings.Contains(packedMD, "`packed = true`") || !strings.Contains(packedMD, "`field_presence=EXPLICIT`") || strings.Contains(packedMD, "enum_type=") {
		t.Fatalf("unexpected packed field hover Markdown:\n%s", packedMD)
	}
	expandedMD := hoverMDAt("expanded_vals = 3")
	if !strings.Contains(expandedMD, "tag `3`") || strings.Contains(expandedMD, "packed = true") || !strings.Contains(expandedMD, "`repeated_field_encoding=EXPANDED`") {
		t.Fatalf("unexpected expanded field hover Markdown:\n%s", expandedMD)
	}

	// EnumValue and Service hovers omit irrelevant FeatureSet summaries while EnumValue preserves `value=1`.
	evMD := hoverMDAt("MODE_FAST = 1")
	if !strings.Contains(evMD, "`value=1`") || strings.Contains(evMD, "Features:") {
		t.Fatalf("unexpected EnumValue hover Markdown:\n%s", evMD)
	}
	svcMD := hoverMDAt("Relay {")
	if strings.Contains(svcMD, "Features:") {
		t.Fatalf("unexpected Service hover Markdown:\n%s", svcMD)
	}
}
