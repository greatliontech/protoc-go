package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"pgregory.net/rapid"
)

func TestKeywordRolesNextMessageFieldNumberAndSuggestedImportsInSpan(t *testing.T) {
	t.Parallel()

	// 0. Every KeywordRole value has a distinct non-unknown String() (and out-of-range falls back to "unknown").
	roles := []KeywordRole{
		KeywordNone,
		KeywordTopLevel,
		KeywordDeclaration,
		KeywordVisibilityDeclaration,
		KeywordMessageMember,
		KeywordEnumMember,
		KeywordServiceMember,
		KeywordMethodMember,
		KeywordImportModifier,
		KeywordStreamModifier,
		KeywordBoolLiteral,
	}
	seenRoleNames := make(map[string]bool, len(roles))
	for _, r := range roles {
		s := r.String()
		if s == "" || s == "unknown" {
			t.Fatalf("KeywordRole(%d).String() = %q", r, s)
		}
		if seenRoleNames[s] {
			t.Fatalf("duplicate KeywordRole.String() = %q", s)
		}
		seenRoleNames[s] = true
	}
	if got := KeywordRole(255).String(); got != "unknown" {
		t.Fatalf("KeywordRole(255).String() = %q, want unknown", got)
	}

	// 1. Verify KeywordRole across all 8 completion grammar contexts + universal invariant:
	//    it.Kind == CompletionKeyword <=> it.KeywordRole != KeywordNone.
	checkContextRole := func(name, src, cursorAfter, wantLabel string, wantRole KeywordRole) {
		t.Helper()
		ws, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"a.proto": []byte(src)}),
			Files:                  []string{"a.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("%s: New: %v", name, err)
		}
		idx := strings.Index(src, cursorAfter)
		if idx < 0 {
			t.Fatalf("%s: missing %q in %q", name, cursorAfter, src)
		}
		off := idx + len(cursorAfter)
		items, err := ws.Snapshot().Completions("a.proto", off)
		if err != nil {
			t.Fatalf("%s: Completions: %v", name, err)
		}
		matched := false
		for _, it := range items {
			if (it.Kind == CompletionKeyword) != (it.KeywordRole != KeywordNone) {
				t.Fatalf("%s: invariant violated on item %+v", name, it)
			}
			if it.Label == wantLabel && it.Kind == CompletionKeyword {
				if it.KeywordRole != wantRole {
					t.Fatalf("%s: item %q KeywordRole = %v, want %v", name, wantLabel, it.KeywordRole, wantRole)
				}
				matched = true
			}
		}
		if !matched {
			t.Fatalf("%s: missing keyword %q (role %v) in %+v", name, wantLabel, wantRole, items)
		}
	}

	checkContextRole("top-level", "ed", "ed", "edition", KeywordTopLevel)
	checkContextRole("top-level export decl", "edition = \"2024\";\nexport me", "export me", "message", KeywordDeclaration)
	checkContextRole("import modifier", "edition = \"2024\";\nimport op", "import op", "option", KeywordImportModifier)
	checkContextRole("message member", "edition = \"2024\";\nmessage M {\n  ma\n}\n", "  ma", "map", KeywordMessageMember)
	checkContextRole("message visibility decl", "edition = \"2024\";\nmessage M {\n  local en\n}\n", "  local en", "enum", KeywordVisibilityDeclaration)
	checkContextRole("enum member", "edition = \"2024\";\nenum E {\n  res\n}\n", "  res", "reserved", KeywordEnumMember)
	checkContextRole("service member", "edition = \"2024\";\nservice S {\n  rp\n}\n", "  rp", "rpc", KeywordServiceMember)
	checkContextRole("method member", "edition = \"2024\";\nmessage Req {}\nservice S {\n  rpc Call(Req) returns (Req) {\n    op\n  }\n}\n", "    op", "option", KeywordMethodMember)
	checkContextRole("stream modifier", "edition = \"2024\";\nmessage Req {}\nservice S {\n  rpc Call(str\n}\n", "rpc Call(str", "stream", KeywordStreamModifier)
	checkContextRole("bool option literal", "edition = \"2024\";\noption deprecated = tr", "deprecated = tr", "true", KeywordBoolLiteral)

	// Verify RPC method `{ ... }` body emits ONLY `option` (never top-level keywords like `package`/`message`/`export`).
	rpcBodyProto := []byte("edition = \"2024\";\nmessage Req {}\nservice S {\n  rpc Call(Req) returns (Req) {\n    \n  }\n}\n")
	wsRPC, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{"rpc.proto": rpcBodyProto}),
		Files:    []string{"rpc.proto"},
	})
	if err != nil {
		t.Fatalf("New(wsRPC): %v", err)
	}
	rpcBodyOff := bytes.Index(rpcBodyProto, []byte("returns (Req) {\n    ")) + len("returns (Req) {\n    ")
	rpcItems, err := wsRPC.Snapshot().Completions("rpc.proto", rpcBodyOff)
	if err != nil {
		t.Fatalf("Completions(rpc body): %v", err)
	}
	if len(rpcItems) != 1 || rpcItems[0].Label != "option" || rpcItems[0].KeywordRole != KeywordMethodMember {
		t.Fatalf("rpc method body completions = %+v, want only option (KeywordMethodMember)", rpcItems)
	}
	rpcBadProto := []byte("edition = \"2024\";\nmessage Req {}\nservice S {\n  rpc Call(Req) returns (Req) {\n    export \n  }\n}\n")
	snapRPCBad, err := wsRPC.Snapshot().Update("rpc.proto", rpcBadProto)
	if err != nil {
		t.Fatalf("Update(rpcBadProto): %v", err)
	}
	rpcBadItems, err := snapRPCBad.Completions("rpc.proto", bytes.Index(rpcBadProto, []byte("export "))+len("export "))
	if err != nil || len(rpcBadItems) != 0 {
		t.Fatalf("rpc method body after 'export ' = (%+v, %v), want empty", rpcBadItems, err)
	}
	// Enum/service/method/top-level post-token (`STATUS_UNSPECIFIED `) and non-ident (`1`) slots must emit zero bogus keywords!
	for _, tc := range []struct {
		name  string
		src   string
		after string
	}{
		{"enum_after_ident_space", "edition = \"2024\";\nexport enum Status {\n  STATUS_UNSPECIFIED \n}\n", "STATUS_UNSPECIFIED "},
		{"enum_after_number", "edition = \"2024\";\nexport enum Status {\n  1\n}\n", "  1"},
		{"service_after_number", "edition = \"2024\";\nservice S {\n  1\n}\n", "  1"},
		{"method_after_number", "edition = \"2024\";\nmessage Req {}\nservice S {\n  rpc Call(Req) returns (Req) {\n    1\n  }\n}\n", "    1"},
		{"toplevel_after_number", "1", "1"},
		{"toplevel_export_after_number", "edition = \"2024\";\nexport 1", "export 1"},
		{"message_after_number", "edition = \"2024\";\nmessage M {\n  1\n}\n", "  1"},
		{"message_export_after_number", "edition = \"2024\";\nmessage M {\n  export 1\n}\n", "  export 1"},
	} {
		wsNeg, nErr := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{"neg.proto": []byte(tc.src)}),
			Files:    []string{"neg.proto"},
		})
		if nErr != nil {
			t.Fatalf("%s: New: %v", tc.name, nErr)
		}
		off := strings.Index(tc.src, tc.after) + len(tc.after)
		gotItems, cErr := wsNeg.Snapshot().Completions("neg.proto", off)
		if cErr != nil || len(gotItems) != 0 {
			t.Fatalf("%s: Completions = (%+v, %v), want empty", tc.name, gotItems, cErr)
		}
	}

	// 2. NextMessageFieldNumber & NextMessageFieldNumberInSource positive + negative controls!
	msgSrc := []byte(`syntax = "proto2";
package acme.v1;

message Outer {
  reserved 2, 4 to 5, 18999;
  extensions 100 to 110;
  optional string a = 1;
  optional int32 c = 3;
  map
  oneof choice {
    
  }
  enum InnerEnum { A = 0;  }
}

service Svc {
  
}
`)
	wsTag, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{"tag.proto": msgSrc}),
		Files:    []string{"tag.proto"},
	})
	if err != nil {
		t.Fatalf("New(tag): %v", err)
	}
	snapTag := wsTag.Snapshot()
	if _, _, badErr := snapTag.NextMessageFieldNumber("../bad.proto", 0); !errors.Is(badErr, source.ErrInvalidPath) {
		t.Fatalf("NextMessageFieldNumber(../bad.proto) err = %v, want source.ErrInvalidPath", badErr)
	}

	mapOff := bytes.Index(msgSrc, []byte("  map")) + len("  map")
	if got, ok, err := snapTag.NextMessageFieldNumber("tag.proto", mapOff); err != nil || !ok || got != 6 {
		t.Fatalf("NextMessageFieldNumber(map keyword) = (%d, %v, %v), want (6, true, nil)", got, ok, err)
	}
	if got, ok := NextMessageFieldNumberInSource("tag.proto", msgSrc, mapOff); !ok || got != 6 {
		t.Fatalf("NextMessageFieldNumberInSource(map keyword) = (%d, %v), want (6, true)", got, ok)
	}

	oneofBodyOff := bytes.Index(msgSrc, []byte("oneof choice {\n    ")) + len("oneof choice {\n    ")
	if got, ok := NextMessageFieldNumberInSource("tag.proto", msgSrc, oneofBodyOff); !ok || got != 6 {
		t.Fatalf("NextMessageFieldNumberInSource(empty oneof body) = (%d, %v), want (6, true)", got, ok)
	}

	// Single-line message with incomplete keyword (`message Inline { int32 a = 1; option }`):
	inlineMsg := []byte("syntax = \"proto3\";\nmessage Inline { int32 a = 1; map }")
	inlineOff := bytes.Index(inlineMsg, []byte("map")) + len("map")
	if got, ok := NextMessageFieldNumberInSource("inline.proto", inlineMsg, inlineOff); !ok || got != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(single-line message) = (%d, %v), want (2, true)", got, ok)
	}

	// Negative controls: single-line nested enum inside message MUST return false (never blank `enum InnerEnum {`)!
	enumOff := bytes.Index(msgSrc, []byte("A = 0; ")) + len("A = 0; ")
	if got, ok := NextMessageFieldNumberInSource("tag.proto", msgSrc, enumOff); ok {
		t.Fatalf("NextMessageFieldNumberInSource(inside single-line nested enum) = (%d, true), want false", got)
	}
	svcOff := bytes.Index(msgSrc, []byte("service Svc {\n  ")) + len("service Svc {\n  ")
	if got, ok := NextMessageFieldNumberInSource("tag.proto", msgSrc, svcOff); ok {
		t.Fatalf("NextMessageFieldNumberInSource(inside service) = (%d, true), want false", got)
	}
	afterCloseMsg := []byte("syntax = \"proto3\";\nmessage Closed { int32 a = 1; } top")
	afterCloseOff := len(afterCloseMsg)
	if got, ok := NextMessageFieldNumberInSource("closed.proto", afterCloseMsg, afterCloseOff); ok {
		t.Fatalf("NextMessageFieldNumberInSource(after closing '}' on same line) = (%d, true), want false", got)
	}

	// Negative controls for non-field statements, compact options, and nested declaration headers inside messages:
	nonFieldMsg := []byte(`syntax = "proto2";
message Outer {
  optional int32 a = 1 [deprecated = true];
  reserved 2;
  extensions 3 to 10;
  option deprecated = true;
  enum Inner {
    ZERO = 0;
  }
  message Sub {
    optional int32 x = 1;
  }
  oneof choice {
    int32 c = 11;
  }
  optional int32 b = 12;
}
`)
	for _, probe := range []string{
		"deprecated = true];",
		"reserved 2;",
		"2;\n  extensions",
		"extensions 3",
		"option deprecated",
		"enum Inner",
		"Inner {",
		"message Sub",
		"Sub {",
		"choice {",
	} {
		off := bytes.Index(nonFieldMsg, []byte(probe))
		if off < 0 {
			t.Fatalf("missing probe %q", probe)
		}
		if got, ok := NextMessageFieldNumberInSource("nonfield.proto", nonFieldMsg, off); ok {
			t.Fatalf("NextMessageFieldNumberInSource(%q) = (%d, true), want false", probe, got)
		}
	}
	// Multiline nested header (`message\n  Sub`) without `{`: `!rejected` must prevent blanking `Sub` on line 3!
	multiHdr := []byte("syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  message\n    Sub\n}\n")
	multiHdrOff := bytes.Index(multiHdr, []byte("Sub")) + len("Sub")
	if got, ok := NextMessageFieldNumberInSource("multihdr.proto", multiHdr, multiHdrOff); ok {
		t.Fatalf("NextMessageFieldNumberInSource(multiline message header) = (%d, true), want false", got)
	}
	// Positive control: Proto2 group header before '{' IS a numbered field of Outer!
	grpSrc := []byte("syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  optional group Grp = \n}\n")
	grpOff := bytes.Index(grpSrc, []byte("Grp = ")) + len("Grp = ")
	if got, ok := NextMessageFieldNumberInSource("grp.proto", grpSrc, grpOff); !ok || got != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(group header) = (%d, %v), want (2, true)", got, ok)
	}

	// Unclosed message / oneof / extend+group at EOF with trailing indentation MUST still resolve next field number!
	for _, tc := range []struct {
		name string
		src  []byte
		want int32
	}{
		{"unclosed_message_indented_eof", []byte("syntax = \"proto3\";\nmessage User {\n  string id = 1;\n  "), 2},
		{"unclosed_empty_message_indented_eof", []byte("syntax = \"proto3\";\nmessage User {\n  "), 1},
		{"unclosed_oneof_indented_eof", []byte("syntax = \"proto3\";\nmessage User {\n  string id = 1;\n  oneof c {\n    "), 2},
		{"unclosed_group_in_extend_indented_eof", []byte("syntax = \"proto2\";\nmessage Foo { extensions 1 to 10; }\nextend Foo {\n  optional group Bar = 1 {\n    optional int32 x = 3;\n    "), 4},
		{"unclosed_message_keyword_stub_eof", []byte("syntax = \"proto3\";\nmessage User {\n  string id = 1;\n  map"), 2},
	} {
		if got, ok := NextMessageFieldNumberInSource("eof.proto", tc.src, len(tc.src)); !ok || got != tc.want {
			t.Fatalf("%s: NextMessageFieldNumberInSource at EOF = (%d, %v), want (%d, true)", tc.name, got, ok, tc.want)
		}
	}
	// Unclosed forbidden blocks (enum, extend, compact options) inside an unclosed message at EOF MUST return false!
	for _, tc := range []struct {
		name string
		src  []byte
	}{
		{"unclosed_enum_at_eof", []byte("syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  enum Inner {\n    ZERO = 0;\n    ")},
		{"unclosed_extend_at_eof", []byte("syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  extend Outer {\n    ")},
		{"unclosed_compact_opts_at_eof", []byte("syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1 [\n    ")},
	} {
		if got, ok := NextMessageFieldNumberInSource("eof_bad.proto", tc.src, len(tc.src)); ok {
			t.Fatalf("%s: NextMessageFieldNumberInSource at EOF = (%d, true), want false", tc.name, got)
		}
	}

	// Edition 2024+ `local ` / `export ` inside a closed message, and skipped `{ ... }` KindError blocks
	// (e.g. illegal `message Sub { ... }` inside `oneof` or `service Svc { ... }` inside `message`) MUST return false!
	edVisMsg := []byte("edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  local \n}\n")
	if got, ok := NextMessageFieldNumberInSource("vis.proto", edVisMsg, bytes.Index(edVisMsg, []byte("local "))+len("local ")); ok {
		t.Fatalf("NextMessageFieldNumberInSource(after 'local ' in message) = (%d, true), want false", got)
	}
	errOneofMsg := []byte("syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  oneof choice {\n    message Sub {\n      int32 x = 5;\n      \n    }\n  }\n}\n")
	for _, probe := range []string{"message Sub", "int32 x = 5;\n      "} {
		off := bytes.Index(errOneofMsg, []byte(probe)) + len(probe)
		if got, ok := NextMessageFieldNumberInSource("errblock.proto", errOneofMsg, off); ok {
			t.Fatalf("NextMessageFieldNumberInSource(illegal block in oneof at %q) = (%d, true), want false", probe, got)
		}
	}
	// Modifier-prefixed illegal blocks (`export enum` in oneof, `export service` in proto3 message, `optional enum`) MUST return false!
	for _, tc := range []struct {
		name  string
		src   string
		after string
	}{
		{"oneof_export_enum", "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  oneof c {\n    export enum Inner {\n      ZERO = 0;\n      \n    }\n  }\n}\n", "ZERO = 0;\n      "},
		{"proto3_export_service_multiline", "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  export service\n    Svc {\n      \n    }\n}\n", "    Svc"},
		{"proto3_export_service_body", "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  export service Svc {\n    \n  }\n}\n", "export service Svc {\n    "},
		{"optional_enum_in_message", "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  optional enum Inner {\n    ZERO = 0;\n    \n  }\n}\n", "ZERO = 0;\n    "},
		{"local_with_semicolon_comment", "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  local /* ; */ \n}\n", "local /* ; */ "},
	} {
		off := strings.Index(tc.src, tc.after) + len(tc.after)
		if got, ok := NextMessageFieldNumberInSource("moderr.proto", []byte(tc.src), off); ok {
			t.Fatalf("%s: NextMessageFieldNumberInSource = (%d, true), want false", tc.name, got)
		}
	}
	// Block comment containing `; local` before a valid field MUST NOT spoof Edition 2024+ `local` rejection,
	// and single-line `export message Inline { int32 a = 1; map }` / `message Inline { int32 a = 1; local }`
	// MUST split statement segments on CST `{` and `;` tokens!
	cmtLocalSrc := []byte("edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  /* note; local fields */ string b\n}\n")
	if got, ok := NextMessageFieldNumberInSource("cmt.proto", cmtLocalSrc, bytes.Index(cmtLocalSrc, []byte("string b"))+len("string b")); !ok || got != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(after /* note; local */ comment) = (%d, %v), want (2, true)", got, ok)
	}
	inlineEdExportMsg := []byte("edition = \"2024\";\nexport message Inline { int32 a = 1; map }")
	if got, ok := NextMessageFieldNumberInSource("inline_ed.proto", inlineEdExportMsg, bytes.Index(inlineEdExportMsg, []byte("map"))+len("map")); !ok || got != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(single-line export message) = (%d, %v), want (2, true)", got, ok)
	}
	inlineEdLocalField := []byte("edition = \"2024\";\nmessage Inline { int32 a = 1; local  }")
	if got, ok := NextMessageFieldNumberInSource("inline_ed_bad.proto", inlineEdLocalField, bytes.Index(inlineEdLocalField, []byte("local "))+len("local ")); ok {
		t.Fatalf("NextMessageFieldNumberInSource(single-line local in message) = (%d, true), want false", got)
	}

	// Rapid property: NextMessageFieldNumberInSource never returns a used, reserved, extension, or 19000..19999 tag.
	type msgTagBand struct {
		lo    int32
		hi    int32
		isExt bool
	}
	bandGen := rapid.Custom(func(rt *rapid.T) msgTagBand {
		lo := rapid.OneOf(
			rapid.Int32Range(1, 25),
			rapid.Int32Range(18990, 20010),
		).Draw(rt, "band_lo")
		width := rapid.OneOf(
			rapid.Int32Range(0, 6),
			rapid.Int32Range(18988, 19002),
		).Draw(rt, "band_width")
		isExt := rapid.Bool().Draw(rt, "is_ext")
		return msgTagBand{lo: lo, hi: lo + width, isExt: isExt}
	})
	tagCandidateGen := rapid.OneOf(
		rapid.Int32Range(1, 30),
		rapid.Int32Range(18990, 18999),
		rapid.Int32Range(20000, 20015),
	)

	rapid.Check(t, func(rt *rapid.T) {
		level := protogen.SyntaxLevelGen().Draw(rt, "syntax")
		rawBands := rapid.SliceOfN(bandGen, 0, 6).Draw(rt, "bands")
		rawTags := rapid.SliceOfNDistinct(tagCandidateGen, 0, 6, rapid.ID[int32]).Draw(rt, "field_tags")
		kw := rapid.SampledFrom([]string{"", "ma", "oneof", "opt", "res"}).Draw(rt, "kw")

		slices.SortFunc(rawBands, func(a, b msgTagBand) int {
			if a.lo != b.lo {
				if a.lo < b.lo {
					return -1
				}
				return 1
			}
			if a.hi < b.hi {
				return -1
			}
			if a.hi > b.hi {
				return 1
			}
			return 0
		})
		var bands []msgTagBand
		for _, bnd := range rawBands {
			if len(bands) > 0 && bnd.lo <= bands[len(bands)-1].hi+1 {
				if bnd.hi > bands[len(bands)-1].hi {
					bands[len(bands)-1].hi = bnd.hi
				}
				bands[len(bands)-1].isExt = bands[len(bands)-1].isExt && bnd.isExt
				continue
			}
			bands = append(bands, bnd)
		}

		inAnyBand := func(tag int32) bool {
			for _, bnd := range bands {
				if tag >= bnd.lo && tag <= bnd.hi {
					return true
				}
			}
			return false
		}

		var body strings.Builder
		body.WriteString(level.HeaderLine() + "\n")
		if level.SupportsVisibility() {
			body.WriteString("export ")
		}
		body.WriteString("message M {\n")
		for _, bnd := range bands {
			canEmitExt := bnd.isExt && level != protogen.Proto3 && (bnd.hi < 19000 || bnd.lo > 19999)
			stmtKw := "reserved"
			if canEmitExt {
				stmtKw = "extensions"
			}
			if bnd.lo == bnd.hi {
				fmt.Fprintf(&body, "  %s %d;\n", stmtKw, bnd.lo)
			} else {
				fmt.Fprintf(&body, "  %s %d to %d;\n", stmtKw, bnd.lo, bnd.hi)
			}
		}

		var maxUsed int32
		usedTags := make(map[int32]bool, len(rawTags))
		fieldPrefix := ""
		if level == protogen.Proto2 {
			fieldPrefix = "optional "
		}
		for idx, ftag := range rawTags {
			if inAnyBand(ftag) {
				continue
			}
			usedTags[ftag] = true
			if ftag > maxUsed {
				maxUsed = ftag
			}
			fmt.Fprintf(&body, "  %sint32 f_%d = %d;\n", fieldPrefix, idx, ftag)
		}
		fmt.Fprintf(&body, "  %s\n}\n", kw)

		want := maxUsed + 1
		for {
			if want >= 19000 && want <= 19999 {
				want = 20000
				continue
			}
			if usedTags[want] || inAnyBand(want) {
				want++
				continue
			}
			break
		}

		protoText := body.String()
		cursor := strings.LastIndex(protoText, "\n}")
		got, ok := NextMessageFieldNumberInSource("m.proto", []byte(protoText), cursor)
		if !ok {
			rt.Fatalf("NextMessageFieldNumberInSource failed on:\n%s", protoText)
		}
		if got < 1 || (got >= 19000 && got <= 19999) || usedTags[got] || inAnyBand(got) || got != want {
			rt.Fatalf("NextMessageFieldNumberInSource = %d, want %d\nsrc:\n%s", got, want, protoText)
		}
	})

	// 3. SuggestedImports & SuggestedImportsInSpan on adjacent `option(ext)`, `[ (ext) ]`, chained `features.(ext)`, and `[type.googleapis.com/...]`.
	extOptsProto := []byte(`edition = "2024";
package remote.v1;
import "google/protobuf/descriptor.proto";

export message Payload {
  string id = 1;
}

extend google.protobuf.MessageOptions {
  string service_tier = 50001;
  google.protobuf.Any payload_any = 50002;
}

extend google.protobuf.FieldOptions {
  int32 field_weight = 50003;
}

extend google.protobuf.FeatureSet {
  int32 custom_feat = 9999;
}
`)
	userProto := []byte(`edition = "2024";
package app.v1;
import "google/protobuf/any.proto";

option features.(remote.v1.custom_feat) = 1;

export message User {
  option(remote.v1.service_tier) = "gold";
  option (remote.v1.payload_any) = {
    [type.googleapis.com/remote.v1.Payload]: { id: "x" }
  };
  string name = 1 [(remote.v1.field_weight) = 5];
  string tight = 2[(remote.v1.field_weight) = 7];
}
`)
	wsImp, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"remote/v1/opts.proto": extOptsProto,
			"app/v1/user.proto":    userProto,
		}),
		Files:                  []string{"app/v1/user.proto"},
		ReadOnlyFiles:          []string{"remote/v1/opts.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(wsImp): %v", err)
	}
	snapImp := wsImp.Snapshot()

	// 3a: Cursor directly on `(` of `option(remote.v1.service_tier)` (no space after `option`!).
	noSpaceParen := bytes.Index(userProto, []byte("option(remote.v1.service_tier)")) + len("option")
	gotNoSpace, err := snapImp.SuggestedImports("app/v1/user.proto", noSpaceParen)
	if err != nil || !slices.Equal(gotNoSpace, []string{"remote/v1/opts.proto"}) {
		t.Fatalf("SuggestedImports(option(ext) at '(') = (%v, %v), want [remote/v1/opts.proto]", gotNoSpace, err)
	}

	// 3b: Cursor at `features` of `features.(remote.v1.custom_feat)` AND span over `features.(remote.v1.custom_feat)`.
	featStart := bytes.Index(userProto, []byte("features.(remote.v1.custom_feat)"))
	featEnd := featStart + len("features.(remote.v1.custom_feat)")
	gotFeatStart, err := snapImp.SuggestedImports("app/v1/user.proto", featStart)
	if err != nil || !slices.Equal(gotFeatStart, []string{"remote/v1/opts.proto"}) {
		t.Fatalf("SuggestedImports(features.(ext) at 'features') = (%v, %v), want [remote/v1/opts.proto]", gotFeatStart, err)
	}
	gotFeatSpan, err := snapImp.SuggestedImportsInSpan("app/v1/user.proto", span.Span{Start: featStart, End: featEnd})
	if err != nil || !slices.Equal(gotFeatSpan, []string{"remote/v1/opts.proto"}) {
		t.Fatalf("SuggestedImportsInSpan(features.(ext)) = (%v, %v), want [remote/v1/opts.proto]", gotFeatSpan, err)
	}

	// 3c: Cursor directly on `[` of `[type.googleapis.com/remote.v1.Payload]` and `[` of `[(remote.v1.field_weight) = 5]`.
	anyBracket := bytes.Index(userProto, []byte("[type.googleapis.com/remote.v1.Payload]"))
	gotAnyBracket, err := snapImp.SuggestedImports("app/v1/user.proto", anyBracket)
	if err != nil || !slices.Equal(gotAnyBracket, []string{"remote/v1/opts.proto"}) {
		t.Fatalf("SuggestedImports([type.googleapis.com/...] at '[') = (%v, %v), want [remote/v1/opts.proto]", gotAnyBracket, err)
	}
	fieldOptBracket := bytes.Index(userProto, []byte("[(remote.v1.field_weight) = 7]"))
	gotFieldOptBracket, err := snapImp.SuggestedImports("app/v1/user.proto", fieldOptBracket)
	if err != nil || !slices.Equal(gotFieldOptBracket, []string{"remote/v1/opts.proto"}) {
		t.Fatalf("SuggestedImports(2[(ext)] at '[') = (%v, %v), want [remote/v1/opts.proto]", gotFieldOptBracket, err)
	}

	// 3d: Sibling compact option (`deprecated = true` or `features = { field_presence: EXPLICIT }`)
	// MUST NOT leak `(remote.v1.field_weight)` on `=`, `true`, or nested `{ field_presence: EXPLICIT }`.
	sibSrc := []byte("edition = \"2024\";\npackage app.v1;\nexport message User {\n  string name = 1 [deprecated = true, features = { field_presence: EXPLICIT }, (remote.v1.field_weight) = 5];\n}\n")
	snapSib, err := snapImp.Update("app/v1/user.proto", sibSrc)
	if err != nil {
		t.Fatalf("snapImp.Update(sibSrc): %v", err)
	}
	for _, probe := range []string{"= true", "true,", "EXPLICIT"} {
		off := bytes.Index(sibSrc, []byte(probe))
		got, sErr := snapSib.SuggestedImports("app/v1/user.proto", off)
		if sErr != nil || len(got) != 0 {
			t.Fatalf("SuggestedImports(sibling standard option at %q) = (%v, %v), want empty", probe, got, sErr)
		}
	}
	sibBracket := bytes.Index(sibSrc, []byte("[deprecated = true"))
	gotSibBracket, err := snapSib.SuggestedImports("app/v1/user.proto", sibBracket)
	if err != nil || !slices.Equal(gotSibBracket, []string{"remote/v1/opts.proto"}) {
		t.Fatalf("SuggestedImports(compact options '[') = (%v, %v), want [remote/v1/opts.proto]", gotSibBracket, err)
	}
}

func TestPlanImportEditAndRoundTripRapid(t *testing.T) {
	t.Parallel()

	// Negative controls: empty/invalid/unprintable/quoted importPath and self-import refusal.
	for _, badImp := range []string{
		"",
		"../escape.proto",
		"a/v1/a.proto",
		"foo\"bar.proto",
		"foo'bar.proto",
		"foo\nbar.proto",
		"foo\rbar.proto",
		"foo\tbar.proto",
		"foo\x7fbar.proto",
		"foo/\u00a0bar.proto",
		"foo/\u00adbar.proto",
	} {
		if _, already, ok := PlanImportEditInSource("a/v1/a.proto", []byte("syntax = \"proto3\";\n"), badImp); already || ok {
			t.Fatalf("expected importPath %q refusal, got already=%v ok=%v", badImp, already, ok)
		}
	}

	// Printable UTF-8 importPath round-trips cleanly without Go `\x..` corruption.
	utf8Src := []byte("edition = \"2024\";\npackage a.v1;\n")
	edUTF8, alreadyUTF8, okUTF8 := PlanImportEditInSource("a/v1/a.proto", utf8Src, "café/v1/modèle.proto")
	if alreadyUTF8 || !okUTF8 {
		t.Fatalf("PlanImportEditInSource(printable UTF-8) = (%+v, %v, %v)", edUTF8, alreadyUTF8, okUTF8)
	}
	afterUTF8, err := ApplyEdits(utf8Src, []TextEdit{edUTF8})
	if err != nil {
		t.Fatalf("ApplyEdits(afterUTF8): %v", err)
	}
	if _, already2, ok2 := PlanImportEditInSource("a/v1/a.proto", afterUTF8, "café/v1/modèle.proto"); !already2 || !ok2 {
		t.Fatalf("expected UTF-8 importPath idempotency after edit, got already=%v ok=%v:\n%s", already2, ok2, afterUTF8)
	}

	// Leading UTF-8 BOM at byte 0 MUST remain at byte 0, and bare '\r' inside '//' comments MUST NOT split the comment!
	for _, tc := range []struct {
		name string
		src  []byte
	}{
		{"bom_headerless_proto2", []byte("\xef\xbb\xbfmessage M { optional int32 id = 1; }\n")},
		{"bom_before_import_option", []byte("\xef\xbb\xbfedition = \"2024\";\nimport option \"opt/v1/o.proto\";\n")},
		{"bom_same_line_edition_and_import_option", []byte("\xef\xbb\xbfedition = \"2024\"; import option \"opt/v1/o.proto\";\n")},
		{"bare_cr_in_header_line_comment", []byte("syntax = \"proto3\"; // note\rtail\nmessage M {}\n")},
		{"bare_cr_in_import_line_comment", []byte("syntax = \"proto3\";\nimport \"base.proto\"; // note\rtail\nmessage M {}\n")},
		{"multiline_block_comment_after_header", []byte("syntax = \"proto3\"; /* multi-line\nheader comment */\nmessage M {}\n")},
		{"multiline_block_comment_after_import", []byte("syntax = \"proto3\";\nimport \"base.proto\"; /* multi-line\nimport comment */\nmessage M {}\n")},
	} {
		ed, already, ok := PlanImportEditInSource("a/v1/a.proto", tc.src, "dep/v1/d.proto")
		if already || !ok {
			t.Fatalf("%s: PlanImportEditInSource failed: (%+v, %v, %v)", tc.name, ed, already, ok)
		}
		patched, pErr := ApplyEdits(tc.src, []TextEdit{ed})
		if pErr != nil {
			t.Fatalf("%s: ApplyEdits: %v", tc.name, pErr)
		}
		if bytes.HasPrefix(tc.src, []byte("\xef\xbb\xbf")) && !bytes.HasPrefix(patched, []byte("\xef\xbb\xbf")) {
			t.Fatalf("%s: leading UTF-8 BOM displaced from offset 0:\n%q", tc.name, patched)
		}
		tr := syntax.Parse(patched, syntax.Options{File: "a/v1/a.proto"})
		if len(tr.Diagnostics()) > 0 {
			t.Fatalf("%s: unexpected syntax diagnostics %v:\n%q", tc.name, tr.Diagnostics(), patched)
		}
		foundInserted := false
		for imp := range tr.View().Imports() {
			if unq, uOK := imp.UnquotedPath(); uOK && unq == "dep/v1/d.proto" && imp.Modifier() != syntax.ImportOption {
				foundInserted = true
			}
		}
		if !foundInserted {
			t.Fatalf("%s: inserted import missing or swallowed by comment:\n%s", tc.name, patched)
		}
	}
	// Also test line-0 `import option` directly after BOM (`ls == bomEnd`): BOM must stay at offset 0.
	bomLine0Opt := []byte("\xef\xbb\xbfimport option \"opt/v1/o.proto\";\n")
	if edB0, alB0, okB0 := PlanImportEditInSource("a/v1/a.proto", bomLine0Opt, "dep/v1/d.proto"); alB0 || !okB0 {
		t.Fatalf("bomLine0Opt PlanImportEditInSource = (%+v, %v, %v)", edB0, alB0, okB0)
	} else if patchedB0, errB0 := ApplyEdits(bomLine0Opt, []TextEdit{edB0}); errB0 != nil || !bytes.HasPrefix(patchedB0, []byte("\xef\xbb\xbfimport \"dep/v1/d.proto\";\n")) {
		t.Fatalf("bomLine0Opt ApplyEdits = (%q, %v)", patchedB0, errB0)
	}

	// Already imported via regular or `import public` -> alreadyImported == true, ok == true.
	withReg := []byte("edition = \"2024\";\nimport \"dep/v1/d.proto\";\n")
	if ed, already, ok := PlanImportEditInSource("a/v1/a.proto", withReg, "dep/v1/d.proto"); !already || !ok || ed != (TextEdit{}) {
		t.Fatalf("PlanImportEditInSource(existing regular import) = (%+v, %v, %v)", ed, already, ok)
	}
	withPub := []byte("edition = \"2024\";\nimport public \"dep/v1/d.proto\";\n")
	if ed, already, ok := PlanImportEditInSource("a/v1/a.proto", withPub, "dep/v1/d.proto"); !already || !ok || ed != (TextEdit{}) {
		t.Fatalf("PlanImportEditInSource(existing public import) = (%+v, %v, %v)", ed, already, ok)
	}

	// Snapshot wrapper check (`PlanImportEdit`):
	// - Same path as existing `import option` MUST refuse `(TextEdit{}, false, false)` (avoids `CodeImportDuplicate`).
	// - Distinct regular import path MUST insert before `import option` and compile cleanly!
	onlyOpt := []byte("edition = \"2024\";\npackage a.v1;\n\nimport option \"dep/v1/opt_only.proto\";\n")
	depOpt := []byte("edition = \"2024\";\npackage dep.v1;\n")
	depReg := []byte("edition = \"2024\";\npackage dep.v1;\nexport message Item { string id = 1; }\n")
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a/v1/a.proto":          onlyOpt,
			"dep/v1/opt_only.proto": depOpt,
			"dep/v1/regular.proto":  depReg,
		}),
		Files:         []string{"a/v1/a.proto"},
		ReadOnlyFiles: []string{"dep/v1/opt_only.proto", "dep/v1/regular.proto"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	snap := ws.Snapshot()
	if _, _, _, badErr := snap.PlanImportEdit("../bad.proto", "dep/v1/regular.proto"); !errors.Is(badErr, source.ErrInvalidPath) {
		t.Fatalf("PlanImportEdit(../bad.proto) err = %v, want source.ErrInvalidPath", badErr)
	}
	if edDup, alreadyDup, okDup, dupErr := snap.PlanImportEdit("a/v1/a.proto", "dep/v1/opt_only.proto"); dupErr != nil || alreadyDup || okDup || edDup != (TextEdit{}) {
		t.Fatalf("PlanImportEdit(conflicting import option path) = (%+v, %v, %v, %v), want refusal (zero, false, false, nil)", edDup, alreadyDup, okDup, dupErr)
	}
	edOpt, alreadyOpt, okOpt, err := snap.PlanImportEdit("a/v1/a.proto", "dep/v1/regular.proto")
	if err != nil || alreadyOpt || !okOpt {
		t.Fatalf("PlanImportEdit(distinct regular before import option) = (%+v, %v, %v, %v)", edOpt, alreadyOpt, okOpt, err)
	}
	patchedOpt, err := ApplyEdits(onlyOpt, []TextEdit{edOpt})
	if err != nil {
		t.Fatalf("ApplyEdits(onlyOpt): %v", err)
	}
	regIdx := bytes.Index(patchedOpt, []byte("import \"dep/v1/regular.proto\";"))
	optIdx := bytes.Index(patchedOpt, []byte("import option \"dep/v1/opt_only.proto\";"))
	if regIdx < 0 || optIdx < 0 || regIdx >= optIdx {
		t.Fatalf("expected regular import inserted before import option:\n%s", patchedOpt)
	}
	snap2, err := snap.Update("a/v1/a.proto", patchedOpt)
	if err != nil {
		t.Fatalf("snap.Update(patchedOpt): %v", err)
	}
	compRes, err := snap2.Compile([]string{"a/v1/a.proto"}, CompileOptions{})
	if err != nil {
		t.Fatalf("Compile(patchedOpt): %v", err)
	}
	if compRes.HasErrors() {
		t.Fatalf("unexpected compile errors after PlanImportEdit: %v\n%s", compRes.Diagnostics(), patchedOpt)
	}

	// Rapid property across header combinations, BOMs, trailing comments (including bare '\r'), import option blocks, and LF/CRLF endings!
	type lineAndCommentSpec struct {
		nl  string
		cmt string
	}
	lfCommentGen := rapid.OneOf(
		rapid.Just(""),
		rapid.Just(" // keep comment"),
		rapid.Just(" // keep\rcomment"),
		rapid.Just(" /* inline block */"),
		rapid.Just(" /* multi-line\nblock comment */"),
	)
	crlfCommentGen := rapid.OneOf(
		rapid.Just(""),
		rapid.Just(" // keep comment"),
		rapid.Just(" /* inline block */"),
		rapid.Just(" /* multi-line\r\nblock comment */"),
	)
	lineStyleGen := rapid.OneOf(
		rapid.Custom(func(rt *rapid.T) lineAndCommentSpec {
			return lineAndCommentSpec{
				nl:  "\n",
				cmt: lfCommentGen.Draw(rt, "lf_cmt"),
			}
		}),
		rapid.Custom(func(rt *rapid.T) lineAndCommentSpec {
			return lineAndCommentSpec{
				nl:  "\r\n",
				cmt: crlfCommentGen.Draw(rt, "crlf_cmt"),
			}
		}),
	)

	type headerImportsSpec struct {
		headerLine     string
		omitCommentHdr bool
		isHeaderless   bool
		regImports     []string
		optImports     []string
	}
	regImpPathGen := rapid.Custom(func(rt *rapid.T) string {
		return "existing/" + protogen.IdentGen("reg").Draw(rt, "reg_stem") + ".proto"
	})
	optImpPathGen := rapid.Custom(func(rt *rapid.T) string {
		return "existing/" + protogen.IdentGen("opt").Draw(rt, "opt_stem") + ".proto"
	})
	regImpSliceGen := rapid.SliceOfNDistinct(regImpPathGen, 0, 3, rapid.ID[string])
	optImpSliceGen := rapid.SliceOfNDistinct(optImpPathGen, 0, 3, rapid.ID[string])

	headerImportsGen := rapid.OneOf(
		rapid.Custom(func(rt *rapid.T) headerImportsSpec {
			return headerImportsSpec{
				headerLine: `syntax = "proto3";`,
				regImports: regImpSliceGen.Draw(rt, "reg_imports"),
			}
		}),
		rapid.Custom(func(rt *rapid.T) headerImportsSpec {
			return headerImportsSpec{
				isHeaderless: true,
				regImports:   regImpSliceGen.Draw(rt, "reg_imports"),
			}
		}),
		rapid.Custom(func(rt *rapid.T) headerImportsSpec {
			return headerImportsSpec{
				headerLine: `edition = "2024";`,
				regImports: regImpSliceGen.Draw(rt, "reg_imports"),
				optImports: optImpSliceGen.Draw(rt, "opt_imports"),
			}
		}),
		rapid.Custom(func(rt *rapid.T) headerImportsSpec {
			return headerImportsSpec{
				headerLine:     `/* file lead */ edition = "2024";`,
				omitCommentHdr: true,
				regImports:     regImpSliceGen.Draw(rt, "reg_imports"),
				optImports:     optImpSliceGen.Draw(rt, "opt_imports"),
			}
		}),
	)

	type pkgLineSpec struct {
		present        bool
		inlineDeclTail bool
	}
	pkgSpecGen := rapid.SampledFrom([]pkgLineSpec{
		{},
		{present: true},
		{present: true, inlineDeclTail: true},
	})

	rapid.Check(t, func(rt *rapid.T) {
		lc := lineStyleGen.Draw(rt, "line_style")
		hi := headerImportsGen.Draw(rt, "header_imports")
		pkgSpec := pkgSpecGen.Draw(rt, "pkg_spec")
		hasBOM := rapid.Bool().Draw(rt, "has_bom")
		targetImp := rapid.SampledFrom([]string{"added/v1/new_dep.proto", "café/v1/modèle.proto"}).Draw(rt, "target_imp")

		nl := lc.nl
		cmt := lc.cmt
		var lines []string
		if !hi.isHeaderless {
			if hi.omitCommentHdr {
				lines = append(lines, hi.headerLine)
			} else {
				lines = append(lines, hi.headerLine+cmt)
			}
		}
		if pkgSpec.present {
			pkgLine := "package acme.v1;" + cmt
			if pkgSpec.inlineDeclTail && cmt == "" && len(hi.regImports) == 0 && len(hi.optImports) == 0 {
				pkgLine = "package acme.v1; message InlineAfterPkg {}"
			}
			lines = append(lines, pkgLine)
		}
		for _, regPath := range hi.regImports {
			lines = append(lines, fmt.Sprintf("import %q;%s", regPath, cmt))
		}
		for _, optPath := range hi.optImports {
			lines = append(lines, fmt.Sprintf("import option %q;%s", optPath, cmt))
		}
		fieldDecl := "int32 id = 1;"
		if hi.isHeaderless {
			fieldDecl = "optional int32 id = 1;"
		}
		lines = append(lines, "message Body { "+fieldDecl+" }")
		prefix := ""
		if hasBOM {
			prefix = "\xef\xbb\xbf"
		}
		src := []byte(prefix + strings.Join(lines, nl) + nl)

		edit, already, ok := PlanImportEditInSource("acme/v1/cur.proto", src, targetImp)
		if already || !ok {
			rt.Fatalf("PlanImportEditInSource failed: edit=%+v already=%v ok=%v\nsrc:\n%s", edit, already, ok, src)
		}
		if edit.Span.Start != edit.Span.End || edit.Span.Start < 0 || edit.Span.Start > len(src) {
			rt.Fatalf("expected pure insertion within bounds, got %+v (len=%d)", edit, len(src))
		}

		after, err := ApplyEdits(src, []TextEdit{edit})
		if err != nil {
			rt.Fatalf("ApplyEdits: %v", err)
		}
		if hasBOM && !bytes.HasPrefix(after, []byte("\xef\xbb\xbf")) {
			rt.Fatalf("leading UTF-8 BOM displaced from offset 0:\n%q", after)
		}
		if nl == "\r\n" {
			// Verify no bare LF was introduced when source used CRLF.
			stripped := bytes.ReplaceAll(after, []byte("\r\n"), nil)
			if bytes.Contains(stripped, []byte("\n")) {
				rt.Fatalf("bare LF introduced into CRLF document:\n%q", after)
			}
		}
		if cmt != "" && bytes.Contains(src, []byte(cmt)) && !bytes.Contains(after, []byte(cmt)) {
			rt.Fatalf("inline comment corrupted:\n%q", after)
		}

		tree := syntax.Parse(after, syntax.Options{File: "acme/v1/cur.proto"})
		if len(tree.Diagnostics()) > 0 {
			rt.Fatalf("edited buffer produced syntax diagnostics %v:\n%s", tree.Diagnostics(), after)
		}
		foundNew := false
		sawOptionImport := false
		for imp := range tree.View().Imports() {
			unq, uOK := imp.UnquotedPath()
			if imp.Modifier() == syntax.ImportOption {
				sawOptionImport = true
				continue
			}
			if uOK && unq == targetImp {
				if sawOptionImport {
					rt.Fatalf("regular import %q placed after import option:\n%s", targetImp, after)
				}
				foundNew = true
			}
		}
		if !foundNew {
			rt.Fatalf("inserted import %q not found in parsed imports:\n%s", targetImp, after)
		}

		// Idempotency: planning the same import again must report alreadyImported == true!
		ed2, already2, ok2 := PlanImportEditInSource("acme/v1/cur.proto", after, targetImp)
		if !already2 || !ok2 || ed2 != (TextEdit{}) {
			rt.Fatalf("idempotency violated on second PlanImportEditInSource: (%+v, %v, %v)", ed2, already2, ok2)
		}
	})
}

func TestPlanImportEditUnsemicolonedPackageCrossNewlineIsolation(t *testing.T) {
	t.Parallel()

	barePkgBeforeMsg := []byte("syntax = \"proto3\";\npackage\nmessage Foo {\n  int32 a = 1;\n}\n")
	ed, already, ok := PlanImportEditInSource("app/main.proto", barePkgBeforeMsg, "dep/v1/types.proto")
	if already || !ok {
		t.Fatalf("PlanImportEditInSource(bare package\\nmessage Foo) = (%+v, %v, %v), want ok=true", ed, already, ok)
	}
	patchedBare, err := ApplyEdits(barePkgBeforeMsg, []TextEdit{ed})
	if err != nil {
		t.Fatalf("ApplyEdits: %v", err)
	}
	if !bytes.Contains(patchedBare, []byte("\nmessage Foo {\n")) ||
		!bytes.Contains(patchedBare, []byte("package\n\nimport \"dep/v1/types.proto\";\n")) {
		t.Fatalf("expected import inserted cleanly after bare `package` without splitting `message Foo`, got:\n%s", patchedBare)
	}

	pkgDotBeforeImport := []byte("edition = \"2024\";\npackage app.\nimport \"existing.proto\";\nexport message Foo {}\n")
	if edDup, alreadyDup, okDup := PlanImportEditInSource("app/main.proto", pkgDotBeforeImport, "existing.proto"); !alreadyDup || !okDup || edDup != (TextEdit{}) {
		t.Fatalf("PlanImportEditInSource(already imported after `package app.`) = (%+v, %v, %v), want ({}, true, true)", edDup, alreadyDup, okDup)
	}
	edNew, alreadyNew, okNew := PlanImportEditInSource("app/main.proto", pkgDotBeforeImport, "dep/v1/new.proto")
	if alreadyNew || !okNew {
		t.Fatalf("PlanImportEditInSource(new import after `package app.\\nimport`) = (%+v, %v, %v), want ok=true", edNew, alreadyNew, okNew)
	}
	patchedDot, err := ApplyEdits(pkgDotBeforeImport, []TextEdit{edNew})
	if err != nil {
		t.Fatalf("ApplyEdits: %v", err)
	}
	wantDot := "edition = \"2024\";\npackage app.\nimport \"existing.proto\";\nimport \"dep/v1/new.proto\";\nexport message Foo {}\n"
	if string(patchedDot) != wantDot {
		t.Fatalf("patched `package app.\\nimport` =\n%s\nwant:\n%s", patchedDot, wantDot)
	}

	pkgDotBeforeOptImport := []byte("edition = \"2024\";\npackage app.\nimport option \"opt_only.proto\";\nexport message Foo {}\n")
	if _, _, okConflict := PlanImportEditInSource("app/main.proto", pkgDotBeforeOptImport, "opt_only.proto"); okConflict {
		t.Fatalf("expected conflicting `import option` after `package app.` to be refused")
	}
	edBeforeOpt, alreadyBeforeOpt, okBeforeOpt := PlanImportEditInSource("app/main.proto", pkgDotBeforeOptImport, "dep/v1/reg.proto")
	if alreadyBeforeOpt || !okBeforeOpt {
		t.Fatalf("PlanImportEditInSource(regular import before swallowed `import option`) = (%+v, %v, %v), want ok=true", edBeforeOpt, alreadyBeforeOpt, okBeforeOpt)
	}
	patchedBeforeOpt, err := ApplyEdits(pkgDotBeforeOptImport, []TextEdit{edBeforeOpt})
	if err != nil {
		t.Fatalf("ApplyEdits: %v", err)
	}
	wantBeforeOpt := "edition = \"2024\";\npackage app.\nimport \"dep/v1/reg.proto\";\nimport option \"opt_only.proto\";\nexport message Foo {}\n"
	if string(patchedBeforeOpt) != wantBeforeOpt {
		t.Fatalf("patched regular import before swallowed `import option` =\n%s\nwant:\n%s", patchedBeforeOpt, wantBeforeOpt)
	}

	edEqBeforeMsg := []byte("edition =\nmessage Foo {\n  optional int32 a = 1;\n}\n")
	edLitLess, alreadyLitLess, okLitLess := PlanImportEditInSource("app/main.proto", edEqBeforeMsg, "dep/v1/types.proto")
	if alreadyLitLess || !okLitLess {
		t.Fatalf("PlanImportEditInSource(`edition =\\nmessage Foo`) = (%+v, %v, %v), want ok=true", edLitLess, alreadyLitLess, okLitLess)
	}
	patchedLitLess, err := ApplyEdits(edEqBeforeMsg, []TextEdit{edLitLess})
	if err != nil {
		t.Fatalf("ApplyEdits: %v", err)
	}
	if !bytes.Contains(patchedLitLess, []byte("\nmessage Foo {\n")) ||
		!bytes.Contains(patchedLitLess, []byte("edition =\n\nimport \"dep/v1/types.proto\";\n")) {
		t.Fatalf("expected import inserted cleanly after `edition =` without splitting `message Foo {`, got:\n%s", patchedLitLess)
	}

	edEqBeforeImp := []byte("edition =\nimport \"existing.proto\";\nmessage Foo {}\n")
	if edDup2, alreadyDup2, okDup2 := PlanImportEditInSource("app/main.proto", edEqBeforeImp, "existing.proto"); !alreadyDup2 || !okDup2 || edDup2 != (TextEdit{}) {
		t.Fatalf("PlanImportEditInSource(`edition =\\nimport \"existing.proto\";`) = (%+v, %v, %v), want ({}, true, true)", edDup2, alreadyDup2, okDup2)
	}

	// `import option` / `import weak` / `import public` inside error-recovered header runs
	// (`edition =` -> ModeImplicitProto2, or Edition 2024 `package app.` before `import weak`).
	for _, tc := range []struct {
		name           string
		src            string
		conflictOrDup  string
		wantAlready    bool
		wantOKExisting bool
		insertPath     string
		wantPatched    string
	}{
		{
			name:           "incomplete_edition_import_option",
			src:            "edition =\nimport option \"opt_only.proto\";\nmessage Foo {}\n",
			conflictOrDup:  "opt_only.proto",
			wantAlready:    false,
			wantOKExisting: false,
			insertPath:     "dep/v1/reg.proto",
			wantPatched:    "edition =\nimport \"dep/v1/reg.proto\";\nimport option \"opt_only.proto\";\nmessage Foo {}\n",
		},
		{
			name:           "incomplete_edition_import_option_multiline_path",
			src:            "edition =\nimport option\n  \"opt_only.proto\";\nmessage Foo {}\n",
			conflictOrDup:  "opt_only.proto",
			wantAlready:    false,
			wantOKExisting: false,
			insertPath:     "dep/v1/reg.proto",
			wantPatched:    "edition =\nimport \"dep/v1/reg.proto\";\nimport option\n  \"opt_only.proto\";\nmessage Foo {}\n",
		},
		{
			name:           "edition2024_broken_pkg_import_weak",
			src:            "edition = \"2024\";\npackage app.\nimport weak \"legacy.proto\";\nexport message Foo {}\n",
			conflictOrDup:  "legacy.proto",
			wantAlready:    true,
			wantOKExisting: true,
			insertPath:     "dep/v1/new.proto",
			wantPatched:    "edition = \"2024\";\npackage app.\nimport weak \"legacy.proto\";\nimport \"dep/v1/new.proto\";\nexport message Foo {}\n",
		},
	} {
		_, gotAlready, gotOK := PlanImportEditInSource("app/main.proto", []byte(tc.src), tc.conflictOrDup)
		if gotAlready != tc.wantAlready || gotOK != tc.wantOKExisting {
			t.Fatalf("%s existing %q = (already=%v, ok=%v), want (%v, %v)", tc.name, tc.conflictOrDup, gotAlready, gotOK, tc.wantAlready, tc.wantOKExisting)
		}
		insEd, insAlready, insOK := PlanImportEditInSource("app/main.proto", []byte(tc.src), tc.insertPath)
		if insAlready || !insOK {
			t.Fatalf("%s insert %q = (%+v, %v, %v), want ok=true", tc.name, tc.insertPath, insEd, insAlready, insOK)
		}
		patched, pErr := ApplyEdits([]byte(tc.src), []TextEdit{insEd})
		if pErr != nil || string(patched) != tc.wantPatched {
			t.Fatalf("%s patched =\n%s (err=%v)\nwant:\n%s", tc.name, patched, pErr, tc.wantPatched)
		}
	}

	// Negative control: `import\noption foo = "bar.proto";` in proto3 must NOT treat `"bar.proto"` as an imported path,
	// and `import\noption ` in proto3 must segment `option ` as a new file-option statement rather than an import modifier.
	proto3BrokenImpBeforeOpt := []byte("syntax = \"proto3\";\npackage app\nimport\noption foo = \"bar.proto\";\nmessage Foo {}\n")
	if _, alreadyBar, okBar := PlanImportEditInSource("app/main.proto", proto3BrokenImpBeforeOpt, "bar.proto"); alreadyBar || !okBar {
		t.Fatalf("proto3 `import\\noption foo = \"bar.proto\";` falsely treated option value as import: already=%v ok=%v", alreadyBar, okBar)
	}
	proto3ImpNewlineOptCursor := []byte("syntax = \"proto3\";\nimport\noption \n")
	wsOptCur, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"app/main.proto": proto3ImpNewlineOptCursor}),
		Files:                  []string{"app/main.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	optItems, err := wsOptCur.Snapshot().Completions("app/main.proto", strings.Index(string(proto3ImpNewlineOptCursor), "option ")+len("option "))
	if err != nil {
		t.Fatal(err)
	}
	foundJavaPkg := false
	for _, it := range optItems {
		if it.Label == "java_package" {
			foundJavaPkg = true
			break
		}
	}
	if !foundJavaPkg {
		t.Fatalf("expected `import\\noption ` in proto3 to complete top-level file options (`java_package`), got %+v", optItems)
	}

	// Same-line `import option\n  ` under incomplete `edition =\n` must stay attached and complete visible import paths.
	edIncompleteImpOpt := []byte("edition =\nimport option\n  \nmessage Foo {}\n")
	wsImpOptCur, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"app/main.proto": edIncompleteImpOpt,
			"dep/opt.proto":  []byte("edition = \"2024\";\npackage dep;\n"),
		}),
		Files: []string{"app/main.proto", "dep/opt.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	impPathItems, err := wsImpOptCur.Snapshot().Completions("app/main.proto", strings.Index(string(edIncompleteImpOpt), "import option\n  ")+len("import option\n  "))
	if err != nil {
		t.Fatal(err)
	}
	foundDepOpt := false
	for _, it := range impPathItems {
		if strings.Contains(it.Label, "dep/opt.proto") {
			foundDepOpt = true
			break
		}
	}
	if !foundDepOpt {
		t.Fatalf("expected `edition =\\nimport option\\n  ` to complete import paths (`dep/opt.proto`), got %+v", impPathItems)
	}

	// Leading `\v` / `\f` horizontal whitespace before `import option` must be accepted
	// by `canInsertAtLineStartBeforeToken` (via `token.IsHorizontalWhitespace`) so regular
	// imports insert cleanly at line start before `import option` rather than splitting
	// the leading horizontal whitespace onto a trailing blank line.
	for _, wsPrefix := range []string{"\v", "\f", "\v\f"} {
		vtImpOptSrc := []byte("edition = \"2024\";\n" + wsPrefix + "import option \"dep/opt.proto\";\nexport message Foo {}\n")
		wantLS := strings.Index(string(vtImpOptSrc), wsPrefix+"import option")
		edVT, alreadyVT, okVT := PlanImportEditInSource("app/main.proto", vtImpOptSrc, "dep/rt.proto")
		if !okVT || alreadyVT {
			t.Fatalf("PlanImportEditInSource(%q+import option) = (%+v, %v, %v), want ok=true already=false", wsPrefix, edVT, alreadyVT, okVT)
		}
		if edVT.Span != (span.Span{Start: wantLS, End: wantLS}) || edVT.NewText != "import \"dep/rt.proto\";\n" {
			t.Fatalf("PlanImportEditInSource(%q+import option) = (%+v), want Span={%d,%d} NewText=%q", wsPrefix, edVT, wantLS, wantLS, "import \"dep/rt.proto\";\n")
		}
		appliedVT, aErr := ApplyEdits(vtImpOptSrc, []TextEdit{edVT})
		if aErr != nil {
			t.Fatal(aErr)
		}
		wantApplied := "edition = \"2024\";\nimport \"dep/rt.proto\";\n" + wsPrefix + "import option \"dep/opt.proto\";\nexport message Foo {}\n"
		if string(appliedVT) != wantApplied {
			t.Fatalf("ApplyEdits(%q+import option) =\n%q\nwant:\n%q", wsPrefix, string(appliedVT), wantApplied)
		}
		if tr := syntax.Parse(appliedVT, syntax.Options{File: "app/main.proto"}); tr.HasErrors() {
			t.Fatalf("PlanImportEditInSource(%q+import option) produced invalid syntax:\n%s\ndiags=%v", wsPrefix, appliedVT, tr.Diagnostics())
		}
	}
}
