package workspace

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/reflect/protoreflect"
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

	dagCfg := protogen.DefaultDAGConfig()
	dagCfg.MinFiles = 1
	dagCfg.MaxFiles = 3
	dagCfg.MaxImportsPerFile = 2
	dagCfg.AllowOptionImports = true
	dagCfg.IncludeComments = true
	dagCfg.AST.IncludeComments = true
	dagGen := protogen.SchemaDAGGen(dagCfg)

	rapid.Check(t, func(rt *rapid.T) {
		dag := dagGen.Draw(rt, "dag")
		tf := dag.Files[protogen.ScaleFrac(protogen.FracGen().Draw(rt, "target_file_frac"), len(dag.Files))]
		probeFracs := rapid.SliceOfN(protogen.FracGen(), 1, 24).Draw(rt, "offset_fracs")

		ws, err := New(Options{
			Resolver:               source.MustNewMap(dag.SourceMap()),
			Files:                  dag.EntryPaths,
			IncludeStandardImports: true,
			AllowUnstable:          true,
		})
		if err != nil {
			rt.Fatalf("New: %v", err)
		}
		snap := ws.Snapshot()
		srcLen := len(tf.Source)

		checkOffset := func(off int, mustResolve bool, symName string) {
			rt.Helper()
			h, hErr := snap.Hover(tf.Path, off)
			if hErr != nil {
				rt.Fatalf("Hover(%s, %d) returned error: %v", tf.Path, off, hErr)
			}
			if mustResolve && h == nil {
				rt.Fatalf("Hover(%s, %d) returned nil on declaration identifier %q\nsrc:\n%s",
					tf.Path, off, symName, tf.Source)
			}
			if h != nil {
				md := h.Markdown()
				if h.Signature == "" || md == "" || !strings.Contains(md, h.Signature) {
					rt.Fatalf("HoverInfo(%s, %d) missing Signature/Markdown: sig=%q md=%q",
						tf.Path, off, h.Signature, md)
				}
				if h.Span.Start < 0 || h.Span.End < h.Span.Start || h.Span.End > srcLen {
					rt.Fatalf("HoverInfo(%s, %d) invalid Span %v (len=%d)", tf.Path, off, h.Span, srcLen)
				}
			}
		}

		for _, boundOff := range []int{-2, -1, 0, srcLen, srcLen + 1, srcLen + 2} {
			checkOffset(boundOff, false, "")
		}
		for _, frac := range probeFracs {
			checkOffset(protogen.ScaleFrac(frac, srcLen+3), false, "")
		}

		docSyms, err := snap.DocumentSymbols(tf.Path)
		if err != nil {
			rt.Fatalf("DocumentSymbols(%s): %v", tf.Path, err)
		}
		var walkDecls func(syms []DocumentSymbol)
		walkDecls = func(syms []DocumentSymbol) {
			for _, sym := range syms {
				if sym.Kind != compile.SymbolPackage {
					checkOffset(sym.SelectionSpan.Start, true, sym.Name)
				}
				walkDecls(sym.Children)
			}
		}
		walkDecls(docSyms)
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

	// Sibling C++-scoped enum values sharing `FullName` (`acme.hover.SHARED_VAL`) and duplicate mid-edit declarations
	// must match their own `NameSpan` / `EnumParent` rather than picking `indices[0]`.
	enumCollisionSrc := []byte(`syntax = "proto2";
package acme.hover;

enum FirstEnum {
  // Doc for FirstEnum SHARED_VAL.
  SHARED_VAL = 1 [deprecated = true];
}

enum SecondEnum {
  // Doc for SecondEnum SHARED_VAL.
  SHARED_VAL = 7;
}

message Holder {
  optional SecondEnum second = 1 [default = SHARED_VAL];
}

// Doc for first DupMsg.
message DupMsg {
  option deprecated = true;
}

// Doc for second DupMsg.
message DupMsg {}
`)
	wsCol, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{"acme/collision.proto": enumCollisionSrc}),
		Files:    []string{"acme/collision.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	snapCol := wsCol.Snapshot()
	colStr := string(enumCollisionSrc)

	secondDeclOff := strings.Index(colStr, "Doc for SecondEnum SHARED_VAL.\n  SHARED_VAL") + len("Doc for SecondEnum SHARED_VAL.\n  ") + 2
	hSecondDecl, err := snapCol.Hover("acme/collision.proto", secondDeclOff)
	if err != nil || hSecondDecl == nil {
		t.Fatalf("Hover(SecondEnum.SHARED_VAL decl) = (%+v, %v)", hSecondDecl, err)
	}
	if hSecondDecl.Deprecated || !strings.Contains(hSecondDecl.Documentation, "SecondEnum SHARED_VAL") {
		t.Fatalf("Hover(SecondEnum.SHARED_VAL decl) misattributed FirstEnum metadata: %+v", hSecondDecl)
	}
	if evDesc, ok := hSecondDecl.Descriptor.(protoreflect.EnumValueDescriptor); !ok || evDesc.Parent().FullName() != "acme.hover.SecondEnum" || evDesc.Number() != 7 {
		t.Fatalf("Hover(SecondEnum.SHARED_VAL decl) Descriptor = %+v, want SecondEnum SHARED_VAL=7", hSecondDecl.Descriptor)
	}

	defaultRefOff := strings.Index(colStr, "default = SHARED_VAL") + len("default = ") + 2
	hDefaultRef, err := snapCol.Hover("acme/collision.proto", defaultRefOff)
	if err != nil || hDefaultRef == nil {
		t.Fatalf("Hover(default = SHARED_VAL) = (%+v, %v)", hDefaultRef, err)
	}
	if hDefaultRef.Deprecated || !strings.Contains(hDefaultRef.Documentation, "SecondEnum SHARED_VAL") || !strings.Contains(hDefaultRef.Markdown(), "`value=7`") {
		t.Fatalf("Hover(default = SHARED_VAL) misattributed FirstEnum metadata: %+v (md=%s)", hDefaultRef, hDefaultRef.Markdown())
	}
	if evRefDesc, ok := hDefaultRef.Descriptor.(protoreflect.EnumValueDescriptor); !ok || evRefDesc.Parent().FullName() != "acme.hover.SecondEnum" || evRefDesc.Number() != 7 {
		t.Fatalf("Hover(default = SHARED_VAL) Descriptor = %+v, want SecondEnum SHARED_VAL=7", hDefaultRef.Descriptor)
	}
	defLoc, err := snapCol.Definition("acme/collision.proto", defaultRefOff)
	if err != nil || len(defLoc) != 1 || !(defLoc[0].NameSpan.Start <= secondDeclOff && secondDeclOff <= defLoc[0].NameSpan.End) {
		t.Fatalf("Definition(default = SHARED_VAL) = (%+v, %v), want SecondEnum.SHARED_VAL span around %d", defLoc, err, secondDeclOff)
	}

	secondDupMsgOff := strings.Index(colStr, "Doc for second DupMsg.\nmessage DupMsg") + len("Doc for second DupMsg.\nmessage ") + 2
	hSecondDup, err := snapCol.Hover("acme/collision.proto", secondDupMsgOff)
	if err != nil || hSecondDup == nil {
		t.Fatalf("Hover(second DupMsg) = (%+v, %v)", hSecondDup, err)
	}
	if hSecondDup.Deprecated || hSecondDup.Descriptor != nil || !strings.Contains(hSecondDup.Documentation, "second DupMsg") {
		t.Fatalf("Hover(second DupMsg) misattributed first DupMsg metadata: %+v", hSecondDup)
	}

	// Cross-file duplicate declarations (`a.proto` vs `b.proto` at identical NameSpan offsets!) and cross-kind collisions
	// (`enum CrossKind` vs `message CrossKind`) must resolve `b.proto`'s own non-deprecated Descriptor and never leak `a.proto`'s
	// deprecated Descriptor or SemModDeprecated onto `b.proto`.
	crossASrc := []byte("syntax = \"proto3\";\npackage acme.hover;\nmessage CrossDup {\n  option deprecated = true;\n  string a = 1;\n}\nenum CrossKind {\n  option deprecated = true;\n  CK_ZERO = 0;\n}\n")
	crossBSrc := []byte("syntax = \"proto3\";\npackage acme.hover;\nmessage CrossDup { // Doc for B CrossDup.\n  int32 b = 1;\n}\n// Doc for B CrossKind message.\nmessage CrossKind {\n  int32 k = 1;\n}\n")
	wsCross, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/a.proto": crossASrc,
			"acme/b.proto": crossBSrc,
		}),
		Files: []string{"acme/a.proto", "acme/b.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	snapCross := wsCross.Snapshot()
	bStr := string(crossBSrc)
	bDupOff := strings.Index(bStr, "message CrossDup") + len("message ") + 2
	hBDup, err := snapCross.Hover("acme/b.proto", bDupOff)
	if err != nil || hBDup == nil || hBDup.Deprecated || !strings.Contains(hBDup.Documentation, "B CrossDup") {
		t.Fatalf("Hover(cross-file duplicate CrossDup in b.proto) = %+v (err=%v), want Deprecated=false and B doc", hBDup, err)
	}
	if md, ok := hBDup.Descriptor.(protoreflect.MessageDescriptor); !ok || md.ParentFile().Path() != "acme/b.proto" || md.Fields().ByName("b") == nil || md.Fields().ByName("a") != nil {
		t.Fatalf("Hover(cross-file duplicate CrossDup in b.proto) Descriptor = %v, want acme/b.proto MessageDescriptor with field b", hBDup.Descriptor)
	}
	bKindOff := strings.Index(bStr, "message CrossKind") + len("message ") + 2
	hBKind, err := snapCross.Hover("acme/b.proto", bKindOff)
	if err != nil || hBKind == nil || hBKind.Deprecated || !strings.HasPrefix(hBKind.Signature, "message ") {
		t.Fatalf("Hover(cross-kind collision CrossKind in b.proto) = %+v (err=%v), want message signature with Deprecated=false", hBKind, err)
	}
	if md, ok := hBKind.Descriptor.(protoreflect.MessageDescriptor); !ok || md.ParentFile().Path() != "acme/b.proto" || md.Fields().ByName("k") == nil {
		t.Fatalf("Hover(cross-kind collision CrossKind in b.proto) Descriptor = %v, want acme/b.proto MessageDescriptor with field k", hBKind.Descriptor)
	}
	semToks, err := snapCross.SemanticTokens("acme/b.proto")
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range semToks {
		if st.Modifiers&SemModDeprecated != 0 {
			t.Fatalf("SemanticTokens(b.proto) leaked SemModDeprecated from a.proto collision: %+v", st)
		}
	}

	// Prebuilt fallback descriptor (`Options.Descriptors`) must NOT leak onto an unimported editable file's same-FullName declaration
	// when an unrelated compile error occurs in the editable file.
	preRes, err := wsCross.Snapshot().Compile([]string{"acme/a.proto"}, CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	bUnimportedWithErr := []byte("syntax = \"proto3\";\npackage acme.hover;\nimport\n// Doc for isolated B CrossDup.\nmessage CrossDup {\n  int32 b = 1;\n}\n")
	wsPreLeak, err := New(Options{
		Resolver:    source.MustNewMap(map[string][]byte{"acme/b.proto": bUnimportedWithErr}),
		Files:       []string{"acme/b.proto"},
		Descriptors: preRes.Set(),
	})
	if err != nil {
		t.Fatal(err)
	}
	snapPreLeak := wsPreLeak.Snapshot()
	hPreB, err := snapPreLeak.Hover("acme/b.proto", strings.Index(string(bUnimportedWithErr), "message CrossDup")+len("message ")+2)
	if err != nil || hPreB == nil || hPreB.Deprecated {
		t.Fatalf("Hover(unimported b.proto CrossDup with prebuilt Descriptors) leaked prebuilt metadata: %+v (err=%v)", hPreB, err)
	}
	if md, ok := hPreB.Descriptor.(protoreflect.MessageDescriptor); !ok || md.ParentFile().Path() != "acme/b.proto" || md.Fields().ByName("b") == nil || md.Fields().ByName("a") != nil {
		t.Fatalf("Hover(unimported b.proto recovered CrossDup) Descriptor = %v, want acme/b.proto MessageDescriptor with field b", hPreB.Descriptor)
	}
	bUnimportedUnmat := []byte("syntax = \"proto3\";\npackage acme.hover;\nenum CrossDup { Z = 0; }\n// Doc for unmaterialized B CrossDup.\nmessage CrossDup {\n  int32 b = 1;\n}\n")
	snapPreUnmat, err := snapPreLeak.Update("acme/b.proto", bUnimportedUnmat)
	if err != nil {
		t.Fatal(err)
	}
	hPreUnmat, err := snapPreUnmat.Hover("acme/b.proto", strings.Index(string(bUnimportedUnmat), "message CrossDup")+len("message ")+2)
	if err != nil || hPreUnmat == nil || hPreUnmat.Deprecated || hPreUnmat.Descriptor != nil {
		t.Fatalf("Hover(unimported unmaterialized b.proto CrossDup with prebuilt Descriptors) leaked prebuilt metadata: %+v (err=%v)", hPreUnmat, err)
	}

	// `resolveGroupDualNames` on prebuilt `descriptor.NewPartialSet` with cross-file `FullName` collisions
	// must scope strictly to `sym.File` so a proto2 `group Grp` in `a.proto` does NOT misclassify `message Grp`
	// in `b.proto` (where `b.proto` also declares an unrelated deprecated `optional int32 grp = 2`).
	grpCompA, err := compile.Compile([]string{"a.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a.proto": []byte("syntax = \"proto2\";\npackage p;\nmessage M {\n  optional group Grp = 1 {\n    optional int32 a = 1;\n  }\n}\n"),
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	grpCompB, err := compile.Compile([]string{"b.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"b.proto": []byte("syntax = \"proto2\";\npackage p;\nmessage M {\n  message Grp {}\n  optional int32 grp = 2 [deprecated = true];\n}\n"),
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	dfA, _ := grpCompA.Set().FileByPath("a.proto")
	dfB, _ := grpCompB.Set().FileByPath("b.proto")
	partialCollSet, err := descriptor.NewPartialSet(dfA, dfB)
	if err != nil {
		t.Fatal(err)
	}
	useBGrpSrc := []byte("syntax = \"proto2\";\npackage app;\nimport \"b.proto\";\nmessage Use {\n  optional p.M.Grp g = 1;\n}\n")
	wsPartialGrp, err := New(Options{
		Resolver:    source.MustNewMap(map[string][]byte{"use_b.proto": useBGrpSrc}),
		Files:       []string{"use_b.proto"},
		Descriptors: partialCollSet,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapPartialGrp := wsPartialGrp.Snapshot()
	useGrpOff := strings.Index(string(useBGrpSrc), "p.M.Grp") + len("p.M.") + 1
	hUseGrp, err := snapPartialGrp.Hover("use_b.proto", useGrpOff)
	if err != nil || hUseGrp == nil || hUseGrp.Deprecated {
		t.Fatalf("Hover(p.M.Grp in b.proto with colliding group Grp in a.proto) = %+v (err=%v), want Deprecated=false", hUseGrp, err)
	}
	useSemToks, err := snapPartialGrp.SemanticTokens("use_b.proto")
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range useSemToks {
		if st.Modifiers&SemModDeprecated != 0 {
			t.Fatalf("SemanticTokens(use_b.proto) leaked SemModDeprecated from unrelated b.proto field grp via a.proto group collision: %+v", st)
		}
	}

	// Built-in WKT enum option value (`option optimize_for = SPEED;`) colliding with an editable non-enum-value symbol
	// (`message SPEED {}` in `package google.protobuf.FileOptions;`) must still resolve to WKT `OptimizeMode.SPEED`.
	wktColSrc := []byte("syntax = \"proto2\";\npackage google.protobuf.FileOptions;\noption optimize_for = SPEED;\nmessage SPEED {}\n")
	wsWKTCol, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"acme/opt_col.proto": wktColSrc}),
		Files:                  []string{"acme/opt_col.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapWKTCol := wsWKTCol.Snapshot()
	speedOptOff := strings.Index(string(wktColSrc), "optimize_for = SPEED") + len("optimize_for = ") + 2
	hSpeedOpt, err := snapWKTCol.Hover("acme/opt_col.proto", speedOptOff)
	if err != nil || hSpeedOpt == nil || !strings.Contains(hSpeedOpt.Markdown(), "`value=1`") {
		t.Fatalf("Hover(option optimize_for = SPEED with colliding message SPEED) = %+v (err=%v)", hSpeedOpt, err)
	}
	if _, rErr := snapWKTCol.PrepareRename("acme/opt_col.proto", speedOptOff); !errors.Is(rErr, ErrReadOnly) {
		t.Fatalf("PrepareRename on WKT OptimizeMode.SPEED err = %v, want ErrReadOnly despite colliding message SPEED", rErr)
	}

	// Parent message prefix lookup (`.acme.hover.ParentMsg.Child` imported from prebuilt `Descriptors`, while an unimported
	// editable workspace file declares `enum ParentMsg { P0 = 0; }` in `package acme.hover`) must require `sym.Kind == SymbolMessage`.
	preParentSrc := []byte("syntax = \"proto3\";\npackage acme.hover;\nmessage ParentMsg {\n  message Child {}\n}\n")
	wsPreParent, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{"acme/pre_parent.proto": preParentSrc}),
		Files:    []string{"acme/pre_parent.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	preParentRes, err := wsPreParent.Snapshot().Compile([]string{"acme/pre_parent.proto"}, CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	unimportedEnumSrc := []byte("syntax = \"proto3\";\npackage acme.hover;\nenum ParentMsg { P0 = 0; }\n")
	consumerChildSrc := []byte("syntax = \"proto3\";\npackage acme.app;\nimport \"acme/pre_parent.proto\";\nmessage Use {\n  .acme.hover.ParentMsg.Child c = 1;\n}\n")
	wsParentCol, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/unimp_enum.proto": unimportedEnumSrc,
			"acme/use_child.proto":  consumerChildSrc,
		}),
		Files:       []string{"acme/unimp_enum.proto", "acme/use_child.proto"},
		Descriptors: preParentRes.Set(),
	})
	if err != nil {
		t.Fatal(err)
	}
	parentPrefixOff := strings.Index(string(consumerChildSrc), ".acme.hover.ParentMsg.Child") + len(".acme.hover.") + 2
	hParentPrefix, err := wsParentCol.Snapshot().Hover("acme/use_child.proto", parentPrefixOff)
	if err != nil || hParentPrefix == nil || !strings.HasPrefix(hParentPrefix.Signature, "message ") {
		t.Fatalf("Hover(parent message prefix ParentMsg with unimported enum ParentMsg) = %+v (err=%v), want message ParentMsg", hParentPrefix, err)
	}
}

func TestHoverAndSemanticTokensAfterTriviaEditAndCrossFileCollision(t *testing.T) {
	t.Run("TriviaEditLinkCacheHitPreservesDescriptorHoverAndSemanticTokens", func(t *testing.T) {
		origSrc := "edition = \"2024\";\npackage acme.trivia;\n\nimport \"google/protobuf/descriptor.proto\";\n\noption deprecated = true;\n\nexport message Item {\n  string name = 1;\n}\n"
		useSrc := "edition = \"2024\";\npackage acme.trivia;\n\nimport \"acme/item.proto\";\n\nexport message Holder {\n  Item item = 1;\n}\n"
		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/item.proto":   []byte(origSrc),
				"acme/holder.proto": []byte(useSrc),
			}),
			Files:                  []string{"acme/item.proto", "acme/holder.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		snap1 := ws.Snapshot()
		// Prime linkCache on snap1 before applying a trivia-only header comment edit.
		if h1, err := snap1.Hover("acme/item.proto", strings.Index(origSrc, "name = 1")+1); err != nil || h1 == nil || h1.Descriptor == nil {
			t.Fatalf("initial Hover(name) = %+v (err=%v), want non-nil Descriptor", h1, err)
		}

		editedSrc := "// leading trivia comment shifting all declaration spans\n" + origSrc
		snap2, err := snap1.Update("acme/item.proto", []byte(editedSrc))
		if err != nil {
			t.Fatal(err)
		}

		nameOff := strings.Index(editedSrc, "name = 1") + 1
		hField, err := snap2.Hover("acme/item.proto", nameOff)
		if err != nil || hField == nil {
			t.Fatalf("post-trivia Hover(name) = %+v, err=%v", hField, err)
		}
		if hField.Descriptor == nil || hField.WireInfo == "" || hField.Features == nil {
			t.Fatalf("post-trivia Hover(name) lost descriptor metadata: Descriptor=%v WireInfo=%q Features=%v Signature=%q",
				hField.Descriptor, hField.WireInfo, hField.Features, hField.Signature)
		}

		msgDeclOff := strings.Index(editedSrc, "Item {") + 1
		hMsgDecl, err := snap2.Hover("acme/item.proto", msgDeclOff)
		if err != nil || hMsgDecl == nil || hMsgDecl.Descriptor == nil || hMsgDecl.Features == nil {
			t.Fatalf("post-trivia Hover(Item decl) lost descriptor metadata: %+v (err=%v)", hMsgDecl, err)
		}

		refOff := strings.Index(useSrc, "Item item") + 1
		hRef, err := snap2.Hover("acme/holder.proto", refOff)
		if err != nil || hRef == nil || hRef.Descriptor == nil || hRef.Features == nil {
			t.Fatalf("post-trivia Hover(Item ref in holder.proto) lost descriptor metadata: %+v (err=%v)", hRef, err)
		}
	})

	t.Run("UnimportedCrossFileCollisionPreservesDescriptorAndDeprecation", func(t *testing.T) {
		unimpSrc := "syntax = \"proto3\";\npackage acme.col;\nmessage Foo {\n  string wrong = 1;\n}\n"
		defSrc := "syntax = \"proto3\";\npackage acme.col;\nmessage Foo {\n  option deprecated = true;\n  int32 right = 2;\n}\n"
		useSrc := "syntax = \"proto3\";\npackage acme.app;\nimport \"acme/b_def.proto\";\nmessage Bar {\n  acme.col.Foo f = 1;\n}\n"
		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/a_unimp.proto": []byte(unimpSrc),
				"acme/b_def.proto":   []byte(defSrc),
				"acme/c_use.proto":   []byte(useSrc),
			}),
			Files: []string{"acme/a_unimp.proto", "acme/b_def.proto", "acme/c_use.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		snap := ws.Snapshot()

		// Prime partial multi-file state, then verify Hover and SemanticTokens on both b_def.proto and c_use.proto.
		declFooOff := strings.Index(defSrc, "Foo {") + 1
		hDecl, err := snap.Hover("acme/b_def.proto", declFooOff)
		if err != nil || hDecl == nil || hDecl.Descriptor == nil || !hDecl.Deprecated {
			t.Fatalf("Hover(b_def.proto Foo) = %+v (err=%v), want non-nil Descriptor and Deprecated=true", hDecl, err)
		}
		if md, ok := hDecl.Descriptor.(protoreflect.MessageDescriptor); !ok || md.Fields().ByName("right") == nil {
			t.Fatalf("Hover(b_def.proto Foo) resolved wrong MessageDescriptor: %v", hDecl.Descriptor)
		}

		refFooOff := strings.Index(useSrc, "Foo f") + 1
		hRef, err := snap.Hover("acme/c_use.proto", refFooOff)
		if err != nil || hRef == nil || hRef.Descriptor == nil || !hRef.Deprecated {
			t.Fatalf("Hover(c_use.proto Foo ref) = %+v (err=%v), want b_def.proto Descriptor and Deprecated=true", hRef, err)
		}

		toks, err := snap.SemanticTokens("acme/c_use.proto")
		if err != nil {
			t.Fatal(err)
		}
		wantFooStart := strings.Index(useSrc, "Foo f")
		foundFooTok := false
		for _, tok := range toks {
			if tok.Span.Start == wantFooStart {
				foundFooTok = true
				if tok.Modifiers&SemModDeprecated == 0 {
					t.Fatalf("SemanticTokens(c_use.proto Foo ref) modifiers = %v, want SemModDeprecated", tok.Modifiers)
				}
			}
		}
		if !foundFooTok {
			t.Fatalf("SemanticTokens(c_use.proto) missing token at Foo ref offset %d", wantFooStart)
		}
	})

	t.Run("ExplicitDuplicateMessageShadowedByMapEntryDoesNotBindSyntheticMapDescriptors", func(t *testing.T) {
		mapDupSrc := "syntax = \"proto3\";\npackage p;\nmessage Holder {\n  map<string, int32> items = 1;\n  message ItemsEntry {\n    bytes key = 99;\n  }\n}\n"
		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"a.proto": []byte(mapDupSrc)}),
			Files:    []string{"a.proto"},
		})
		if err != nil {
			t.Fatal(err)
		}
		snap := ws.Snapshot()
		hEntry, err := snap.Hover("a.proto", strings.Index(mapDupSrc, "ItemsEntry")+2)
		if err != nil || hEntry == nil || hEntry.Descriptor != nil {
			t.Fatalf("Hover(shadowed ItemsEntry) = %+v (err=%v), want Descriptor=nil", hEntry, err)
		}
		hKey, err := snap.Hover("a.proto", strings.Index(mapDupSrc, "key = 99")+1)
		if err != nil || hKey == nil || hKey.Descriptor != nil || !strings.Contains(hKey.Signature, "bytes key = 99") {
			t.Fatalf("Hover(shadowed ItemsEntry.key) = %+v (err=%v), want Descriptor=nil and Signature containing 'bytes key = 99'", hKey, err)
		}
	})

	t.Run("IncludeStandardImportsFalseSemanticTokensIsolatedFromUnimportedFieldOptionsDeprecated", func(t *testing.T) {
		rogueSrc := "syntax = \"proto3\";\npackage google.protobuf;\nmessage FieldOptions {\n  bool deprecated = 1 [deprecated = true];\n}\n"
		appSrc := "syntax = \"proto3\";\npackage app;\nmessage User {\n  string name = 1 [deprecated = true];\n}\n"
		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_rogue.proto": []byte(rogueSrc),
				"b_app.proto":   []byte(appSrc),
			}),
			Files:                  []string{"a_rogue.proto", "b_app.proto"},
			IncludeStandardImports: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		toks, err := ws.Snapshot().SemanticTokens("b_app.proto")
		if err != nil {
			t.Fatal(err)
		}
		depKeyStart := strings.Index(appSrc, "[deprecated") + 1
		for _, tok := range toks {
			if tok.Span.Start == depKeyStart && tok.Modifiers&SemModDeprecated != 0 {
				t.Fatalf("SemanticTokens(b_app.proto) leaked unimported a_rogue.proto SemModDeprecated onto [deprecated = true]: %+v", tok)
			}
		}
	})
}
