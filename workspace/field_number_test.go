package workspace

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"pgregory.net/rapid"
)

func TestFieldNumberSlotMonotonicityAndAllocationRapid(t *testing.T) {
	t.Parallel()

	nonFieldContinuations := []string{
		"option",
		"option ",
		"option deprecated = ",
		"reserved",
		"reserved ",
		"reserved 2, ",
		"extensions",
		"extensions ",
		"extensions 100 to ",
		"enum",
		"enum ",
		"enum Inner ",
		"message",
		"message ",
		"message Inner ",
		"extend",
		"extend ",
		"extend Outer ",
		"oneof ",
		"oneof choice",
		"oneof choice ",
	}
	trailings := []string{
		"",
		" ",
		"   ",
		"\n  ",
		" \n    ",
	}

	// 1. Exhaustive deterministic matrix across (isEd2024 x nonFieldContinuations/visibility x trailings x closed).
	ed2024Continuations := slices.Concat(
		nonFieldContinuations,
		[]string{"export", "export ", "local", "local "},
	)
	for _, isEd2024 := range []bool{false, true} {
		hdr := "syntax = \"proto2\";\n"
		stmts := nonFieldContinuations
		if isEd2024 {
			hdr = "edition = \"2024\";\n"
			stmts = ed2024Continuations
		}
		for _, stmt := range stmts {
			for _, trail := range trailings {
				for _, closed := range []bool{false, true} {
					var b strings.Builder
					b.WriteString(hdr)
					b.WriteString("message Outer {\n  int32 a = 1;\n  ")
					stmtStart := b.Len()
					b.WriteString(stmt)
					b.WriteString(trail)
					stmtEnd := b.Len()
					if closed {
						b.WriteString("\n}\n")
					}
					src := []byte(b.String())

					// Every cursor offset from stmtStart through stmtEnd (including trailing spaces and continuation newlines)
					// must reject field-number allocation without true/false oscillation.
					for off := stmtStart; off <= stmtEnd; off++ {
						if stmt == "oneof " && off <= stmtStart+len("oneof") {
							// Bare `oneof` keyword prefix (`o`..`oneof`) before trailing space/name is a valid field/oneof snippet slot.
							if got, ok := NextMessageFieldNumberInSource("m.proto", src, off); !ok || got != 2 {
								t.Fatalf("expected (2, true) on bare oneof prefix at off=%d in:\n%s\ngot (%d, %v)", off, string(src), got, ok)
							}
							continue
						}
						if got, ok := NextMessageFieldNumberInSource("m.proto", src, off); ok {
							t.Fatalf("oscillation / false-positive NextMessageFieldNumberInSource=%d at off=%d (stmt=%q trail=%q) in:\n%s",
								got, off, stmt, trail, string(src))
						}
					}
				}
			}
		}
	}

	// 2. Universal rapid property over generated FileASTGen schemas across all supported syntax and edition levels.
	astCfg := protogen.DefaultASTConfig()
	astCfg.MinMessages = 1
	astCfg.MaxMessages = 3
	astCfg.MinFieldsPerMessage = 1
	astCfg.MaxFieldsPerMessage = 5
	astCfg.MaxOneofs = 1
	astCfg.MaxMaps = 1
	astCfg.MaxGroups = 1
	astCfg.MaxNestedMessages = 2
	astCfg.MaxDepth = 2
	astCfg.AllowReserved = true
	astCfg.AllowExtensions = true
	astCfg.IncludeComments = true
	fileGen := protogen.FileASTGen(astCfg)

	isBlockedInSpec := func(tag int32, spec protogen.MessageSpec) bool {
		if tag < 1 || tag > 536870911 || (tag >= 19000 && tag <= 19999) {
			return true
		}
		for _, f := range spec.Fields {
			if f.Number == tag {
				return true
			}
		}
		for _, oo := range spec.Oneofs {
			for _, bf := range oo.Fields {
				if bf.Number == tag {
					return true
				}
			}
		}
		for _, mp := range spec.Maps {
			if mp.Number == tag {
				return true
			}
		}
		for _, gp := range spec.Groups {
			if gp.Number == tag {
				return true
			}
		}
		for _, rr := range spec.ReservedRanges {
			hi := rr.End
			if rr.ToMax {
				hi = 536870911
			}
			if tag >= rr.Start && tag <= hi {
				return true
			}
		}
		for _, er := range spec.ExtensionRanges {
			hi := er.End
			if er.ToMax {
				hi = 536870911
			}
			if tag >= er.Start && tag <= hi {
				return true
			}
		}
		return false
	}

	oracleNextTag := func(spec protogen.MessageSpec) int32 {
		var maxUsed int32
		recordUsed := func(n int32) {
			if n > maxUsed {
				maxUsed = n
			}
		}
		for _, f := range spec.Fields {
			recordUsed(f.Number)
		}
		for _, oo := range spec.Oneofs {
			for _, bf := range oo.Fields {
				recordUsed(bf.Number)
			}
		}
		for _, mp := range spec.Maps {
			recordUsed(mp.Number)
		}
		for _, gp := range spec.Groups {
			recordUsed(gp.Number)
		}
		for cand := int64(maxUsed) + 1; cand <= 536870911; cand++ {
			if cand >= 19000 && cand <= 19999 {
				cand = 19999
				continue
			}
			if !isBlockedInSpec(int32(cand), spec) {
				return int32(cand)
			}
		}
		for cand := int64(1); cand <= int64(maxUsed); cand++ {
			if cand >= 19000 && cand <= 19999 {
				cand = 19999
				continue
			}
			if !isBlockedInSpec(int32(cand), spec) {
				return int32(cand)
			}
		}
		return 0
	}

	rapid.Check(t, func(rt *rapid.T) {
		gf := fileGen.Draw(rt, "file")
		untaggedType := rapid.SampledFrom([]string{"string", "int32", "bool", "bytes"}).Draw(rt, "untagged_type")
		src := []byte(gf.Source)
		tree := syntax.Parse(src, syntax.Options{File: gf.Path})

		specByQual := make(map[string]protogen.MessageSpec)
		var indexSpecs func(prefix string, list []protogen.MessageSpec)
		indexSpecs = func(prefix string, list []protogen.MessageSpec) {
			for _, ms := range list {
				q := prefix + ms.Name
				specByQual[q] = ms
				indexSpecs(q+".", ms.NestedMessages)
			}
		}
		indexSpecs("", gf.Messages)

		var walkCSTMessages func(prefix string, parent cst.Node)
		walkCSTMessages = func(prefix string, parent cst.Node) {
			for ch := range parent.ChildNodes() {
				if ch.Kind() != cst.KindMessageDecl {
					continue
				}
				md, ok := syntax.CastMessageDecl(ch)
				if !ok {
					continue
				}
				nameTok, hasName := md.NameToken()
				if !hasName {
					continue
				}
				qual := prefix + nameTok.Text()
				spec, hasSpec := specByQual[qual]
				if !hasSpec {
					rt.Fatalf("missing MessageSpec for CST MessageDecl %q", qual)
				}
				rb, hasRB := findLastChildSymbol(ch, "}")
				if !hasRB {
					rt.Fatalf("missing '}' on CST MessageDecl %q", qual)
				}

				insAt := rb.Span().Start
				wantTag := oracleNextTag(spec)
				gotTag, okTag := NextMessageFieldNumberInSource(gf.Path, src, insAt)
				if !okTag {
					rt.Fatalf("NextMessageFieldNumberInSource(%q) returned false at off=%d\nsrc:\n%s",
						qual, insAt, gf.Source)
				}
				if isBlockedInSpec(gotTag, spec) || gotTag != wantTag {
					rt.Fatalf("NextMessageFieldNumberInSource(%q) = %d, want %d\nsrc:\n%s",
						qual, gotTag, wantTag, gf.Source)
				}

				// Splice an untagged field into this message and verify SuggestFieldNumberInSource
				// produces a valid non-colliding quick-fix TextEdit that compiles cleanly.
				lbl := ""
				if gf.Syntax == protogen.Proto2 {
					lbl = "optional "
				}
				untaggedLine := fmt.Sprintf("  %s%s draft_qf_field\n", lbl, untaggedType)
				draftSrc := slices.Concat(src[:insAt], []byte("\n"+untaggedLine), src[insAt:])
				draftOff := insAt + 1 + len(untaggedLine) - 1
				sug, okSug := SuggestFieldNumberInSource(gf.Path, draftSrc, draftOff)
				if !okSug || !sug.NeedsQuickFix || sug.Number != wantTag || isBlockedInSpec(sug.Number, spec) {
					rt.Fatalf("SuggestFieldNumberInSource(%q) = (%+v, %v), want Number=%d NeedsQuickFix=true\ndraft:\n%s",
						qual, sug, okSug, wantTag, string(draftSrc))
				}
				patched, aErr := ApplyEdits(draftSrc, []TextEdit{sug.Edit})
				if aErr != nil {
					rt.Fatalf("ApplyEdits(SuggestFieldNumberInSource %q): %v", qual, aErr)
				}
				res, cErr := compile.Compile([]string{gf.Path}, compile.Options{
					Resolver:      source.MustNewMap(map[string][]byte{gf.Path: patched}),
					AllowUnstable: true,
				})
				if cErr != nil || res.HasErrors() {
					rt.Fatalf("patched SuggestFieldNumberInSource(%q) failed compile: err=%v diags=%v\npatched:\n%s",
						qual, cErr, res.Diagnostics(), string(patched))
				}

				walkCSTMessages(qual+".", ch)
			}
		}
		walkCSTMessages("", tree.Root())
	})
}

func TestFieldNumberIncompleteStatementsAndTriviaGaps(t *testing.T) {
	t.Parallel()

	// 1. Complete progression across `oneof` typing:
	//    `o|`..`oneof|` -> true; `oneof |`..`oneof choice |{` -> false; `oneof choice { | }` -> true!
	oneofProg := []struct {
		line string
		want bool
	}{
		{"o", true},
		{"oneo", true},
		{"oneof", true},
		{"oneof ", false},
		{"oneof c", false},
		{"oneof choice", false},
		{"oneof choice ", false},
	}
	for _, tc := range oneofProg {
		src := fmt.Sprintf("syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  %s\n}\n", tc.line)
		off := strings.Index(src, "  "+tc.line) + len("  "+tc.line)
		got, ok := NextMessageFieldNumberInSource("oneof.proto", []byte(src), off)
		if ok != tc.want || (ok && got != 2) {
			t.Fatalf("line %q: NextMessageFieldNumberInSource = (%d, %v), want (2, %v)", tc.line, got, ok, tc.want)
		}
	}

	// 2. Paired `KindFieldDecl` + `KindError` leading-trivia gaps (`service Svc | {}`, `export service\n  |  Svc {}`, `map\n  enum Inner { | }`).
	for _, tc := range []struct {
		name      string
		src       string
		spanStart string
		spanEnd   string
	}{
		{
			name:      "service_in_message_with_space_before_brace",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  service Svc   {\n    \n  }\n}\n",
			spanStart: "service Svc",
			spanEnd:   "  }\n}",
		},
		{
			name:      "proto3_export_service_multiline_trivia_gap",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  export service\n      Svc   {\n    \n  }\n}\n",
			spanStart: "export service",
			spanEnd:   "  }\n}",
		},
		{
			name:      "incomplete_stub_before_nested_enum_block",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  map\n  enum Inner {\n    ZERO = 0;\n    \n  }\n}\n",
			spanStart: "enum Inner",
			spanEnd:   "  }\n}",
		},
	} {
		startOff := strings.Index(tc.src, tc.spanStart)
		endOff := strings.Index(tc.src, tc.spanEnd) + 3 // right through `}` of inner block
		if startOff < 0 || endOff <= startOff {
			t.Fatalf("%s: bad bounds (%d..%d)", tc.name, startOff, endOff)
		}
		for off := startOff; off <= endOff; off++ {
			if got, ok := NextMessageFieldNumberInSource("gap.proto", []byte(tc.src), off); ok {
				t.Fatalf("%s: false-positive tag %d at off=%d (%q)", tc.name, got, off, tc.src[max(0, off-6):min(len(tc.src), off+6)])
			}
		}
	}

	// 3. Pre-2024 user-defined `message local {}` field declarations (`local my_field`) MUST succeed in both
	//    `NextMessageFieldNumberInSource` and `SuggestFieldNumberInSource`, while Edition 2024 rejects `local`!
	for _, hdr := range []string{"syntax = \"proto3\";\n", "edition = \"2023\";\n"} {
		src := []byte(hdr + "message local {}\nmessage Outer {\n  int32 a = 1;\n  local my_field\n}\n")
		off := strings.Index(string(src), "local my_field") + len("local my_field")
		if next, ok := NextMessageFieldNumberInSource("pre2024.proto", src, off); !ok || next != 2 {
			t.Fatalf("%s NextMessageFieldNumberInSource(local my_field) = (%d, %v), want (2, true)", hdr, next, ok)
		}
		if sug, ok := SuggestFieldNumberInSource("pre2024.proto", src, off); !ok || sug.Number != 2 || !sug.NeedsQuickFix {
			t.Fatalf("%s SuggestFieldNumberInSource(local my_field) = (%+v, %v), want Number=2 NeedsQuickFix=true", hdr, sug, ok)
		}
	}
	ed2024Local := []byte("edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  local my_field\n}\n")
	edOff := strings.Index(string(ed2024Local), "local my_field") + len("local my_field")
	if next, ok := NextMessageFieldNumberInSource("ed2024.proto", ed2024Local, edOff); ok {
		t.Fatalf("edition 2024 NextMessageFieldNumberInSource(local my_field) = (%d, true), want false", next)
	}
	if sug, ok := SuggestFieldNumberInSource("ed2024.proto", ed2024Local, edOff); ok {
		t.Fatalf("edition 2024 SuggestFieldNumberInSource(local my_field) = (%+v, true), want false", sug)
	}

	// 4. Valid multi-line tagged fields (`string b\n  = 1;`), Proto2 untagged `group` stubs vs `oneof` groups,
	//    and line/block comment isolation (`// ...` and `/* ... */`).
	multiLineTagged := []byte("syntax = \"proto3\";\nmessage M {\n  string b\n    = 1;\n}\n")
	mlOff := strings.Index(string(multiLineTagged), "string b") + 3
	if sug, ok := SuggestFieldNumberInSource("ml.proto", multiLineTagged, mlOff); !ok || sug.NeedsQuickFix || sug.Number != 2 {
		t.Fatalf("multi-line valid field SuggestFieldNumberInSource = (%+v, %v), want Number=2 NeedsQuickFix=false", sug, ok)
	}

	untaggedGroupStub := []byte("syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group MyGroup\n}\n")
	grpStubOff := strings.Index(string(untaggedGroupStub), "MyGroup") + 3
	if sug, ok := SuggestFieldNumberInSource("grpstub.proto", untaggedGroupStub, grpStubOff); ok {
		t.Fatalf("untagged group stub must not suggest semicolon field edit, got %+v", sug)
	}

	afterBlockCommentField := []byte("syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  /* multi-line\n     note */ string x\n}\n")
	afterBCOff := strings.Index(string(afterBlockCommentField), "string x") + len("string x")
	if sug, ok := SuggestFieldNumberInSource("bc_after.proto", afterBlockCommentField, afterBCOff); !ok || !sug.NeedsQuickFix || sug.Number != 2 {
		t.Fatalf("field after closing block comment SuggestFieldNumberInSource = (%+v, %v), want Number=2 NeedsQuickFix=true", sug, ok)
	}

	commentedSrc := []byte("syntax = \"proto3\";\nmessage M {\n  int32 a = 1; // string inline_cmt\n  /*\n    string block_cmt\n  */\n  /* unclosed_eof")
	for _, marker := range []string{"string inline_cmt", "string block_cmt", "unclosed_eof"} {
		off := strings.Index(string(commentedSrc), marker) + 3
		if tag, ok := NextMessageFieldNumberInSource("cmt.proto", commentedSrc, off); ok {
			t.Fatalf("NextMessageFieldNumberInSource inside comment %q = (%d, true), want false", marker, tag)
		}
		if sug, ok := SuggestFieldNumberInSource("cmt.proto", commentedSrc, off); ok {
			t.Fatalf("SuggestFieldNumberInSource inside comment %q = (%+v, true), want false", marker, sug)
		}
	}

	// 5. Same-line multi-statement isolation vs single-statement EOL cursor.
	sameLineTrailingUntagged := []byte("syntax = \"proto3\";\nmessage M {\n  string a = 1; string b\n}\n")
	offAfterUntaggedB := strings.Index(string(sameLineTrailingUntagged), "string b") + len("string b")
	sugAfterB, ok := SuggestFieldNumberInSource("sameline1.proto", sameLineTrailingUntagged, offAfterUntaggedB)
	if !ok || !sugAfterB.NeedsQuickFix || sugAfterB.Number != 2 {
		t.Fatalf("same-line trailing untagged SuggestFieldNumberInSource = (%+v, %v), want Number=2 NeedsQuickFix=true", sugAfterB, ok)
	}
	patchedSameLine1, err := ApplyEdits(sameLineTrailingUntagged, []TextEdit{sugAfterB.Edit})
	if err != nil || !strings.Contains(string(patchedSameLine1), "string a = 1; string b = 2;") {
		t.Fatalf("same-line trailing untagged ApplyEdits = %q (err=%v)", string(patchedSameLine1), err)
	}

	sameLineLeadingUntagged := []byte("syntax = \"proto3\";\nmessage M {\n  string b; string a = 1;\n}\n")
	offLeadingB := strings.Index(string(sameLineLeadingUntagged), "string b") + len("string b")
	sugLeadingB, ok := SuggestFieldNumberInSource("sameline2.proto", sameLineLeadingUntagged, offLeadingB)
	if !ok || !sugLeadingB.NeedsQuickFix || sugLeadingB.Number != 2 {
		t.Fatalf("same-line leading untagged SuggestFieldNumberInSource = (%+v, %v), want Number=2 NeedsQuickFix=true", sugLeadingB, ok)
	}
	patchedSameLine2, err := ApplyEdits(sameLineLeadingUntagged, []TextEdit{sugLeadingB.Edit})
	if err != nil || !strings.Contains(string(patchedSameLine2), "string b = 2; string a = 1;") {
		t.Fatalf("same-line leading untagged ApplyEdits = %q (err=%v)", string(patchedSameLine2), err)
	}

	singleStmtEOL := []byte("syntax = \"proto3\";\nmessage M {\n  string a = 1;\n}\n")
	offEOL := strings.Index(string(singleStmtEOL), "string a = 1;") + len("string a = 1;")
	sugEOL, ok := SuggestFieldNumberInSource("eol.proto", singleStmtEOL, offEOL)
	if !ok || sugEOL.NeedsQuickFix || sugEOL.Number != 2 {
		t.Fatalf("single-statement EOL SuggestFieldNumberInSource = (%+v, %v), want Number=2 NeedsQuickFix=false", sugEOL, ok)
	}

	// 6. EOL cursor right after `;` on untagged fields (`string b;|` and `string b = ;|`),
	//    and recovered stub before `oneof` (`string\n  oneof choice { int32 x = 2; string y }`) tag preservation!
	for _, untaggedEOLSrc := range []string{
		"syntax = \"proto3\";\nmessage M {\n  string a = 1;\n  string b;\n}\n",
		"syntax = \"proto3\";\nmessage M {\n  string a = 1;\n  string b = ;\n}\n",
	} {
		eolOff := strings.Index(untaggedEOLSrc, ";\n}") + 1
		sug, ok := SuggestFieldNumberInSource("untagged_eol.proto", []byte(untaggedEOLSrc), eolOff)
		if !ok || !sug.NeedsQuickFix || sug.Number != 2 {
			t.Fatalf("EOL untagged SuggestFieldNumberInSource on %q = (%+v, %v), want Number=2 NeedsQuickFix=true", untaggedEOLSrc, sug, ok)
		}
		patched, err := ApplyEdits([]byte(untaggedEOLSrc), []TextEdit{sug.Edit})
		if err != nil || !strings.Contains(string(patched), "  string b = 2;\n}") {
			t.Fatalf("EOL untagged ApplyEdits = %q (err=%v)", string(patched), err)
		}
	}

	recOneofTagsSrc := []byte("edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  string\n  oneof choice {\n    int32 x = 2;\n    string y\n  }\n}\n")
	stubOff := strings.Index(string(recOneofTagsSrc), "  string\n") + len("  string")
	if next, ok := NextMessageFieldNumberInSource("rec_oneof.proto", recOneofTagsSrc, stubOff); !ok || next != 3 {
		t.Fatalf("NextMessageFieldNumberInSource(stub above oneof with tag 2) = (%d, %v), want (3, true)", next, ok)
	}
	yOff := strings.Index(string(recOneofTagsSrc), "string y") + len("string y")
	sugY, ok := SuggestFieldNumberInSource("rec_oneof.proto", recOneofTagsSrc, yOff)
	if !ok || !sugY.NeedsQuickFix || sugY.Number != 3 {
		t.Fatalf("SuggestFieldNumberInSource(string y inside recovered oneof) = (%+v, %v), want Number=3 NeedsQuickFix=true", sugY, ok)
	}
	xOff := strings.Index(string(recOneofTagsSrc), "int32 x = 2;") + 6
	sugX, ok := SuggestFieldNumberInSource("rec_oneof.proto", recOneofTagsSrc, xOff)
	if !ok || sugX.NeedsQuickFix || sugX.Number != 3 {
		t.Fatalf("SuggestFieldNumberInSource(valid int32 x = 2 inside recovered oneof) = (%+v, %v), want Number=3 NeedsQuickFix=false", sugX, ok)
	}

	// 7. Multi-token untagged field stubs before `oneof` + untagged field line BEFORE a tagged field inside recovered `oneof`.
	multiStubRecOneof := []byte("edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  repeated string\n  oneof choice {\n    string y\n    int32 x = 2;\n  }\n}\n")
	repStubOff := strings.Index(string(multiStubRecOneof), "repeated string") + len("repeated string")
	if next, ok := NextMessageFieldNumberInSource("multi_rec.proto", multiStubRecOneof, repStubOff); !ok || next != 3 {
		t.Fatalf("NextMessageFieldNumberInSource(repeated string stub above oneof) = (%d, %v), want (3, true)", next, ok)
	}
	yBeforeXOff := strings.Index(string(multiStubRecOneof), "string y") + len("string y")
	sugYBeforeX, ok := SuggestFieldNumberInSource("multi_rec.proto", multiStubRecOneof, yBeforeXOff)
	if !ok || !sugYBeforeX.NeedsQuickFix || sugYBeforeX.Number != 3 {
		t.Fatalf("SuggestFieldNumberInSource(string y before int32 x = 2 inside recovered oneof) = (%+v, %v), want Number=3 NeedsQuickFix=true", sugYBeforeX, ok)
	}
	xAfterYOff := strings.Index(string(multiStubRecOneof), "int32 x = 2;") + 6
	sugXAfterY, ok := SuggestFieldNumberInSource("multi_rec.proto", multiStubRecOneof, xAfterYOff)
	if !ok || sugXAfterY.NeedsQuickFix || sugXAfterY.Number != 3 {
		t.Fatalf("SuggestFieldNumberInSource(int32 x = 2 after untagged string y inside recovered oneof) = (%+v, %v), want Number=3 NeedsQuickFix=false", sugXAfterY, ok)
	}

	proto2GroupAccounting := []byte("syntax = \"proto2\";\nmessage Outer {\n  optional group Alpha = 1 {\n    optional int32 inner = 99;\n  }\n  oneof choice {\n    group Beta = 2 {\n      optional int32 sub = 88;\n    }\n  }\n  optional int32 dup_grp = 1;\n  optional int32 next_f\n}\n")
	grpNextOff := strings.Index(string(proto2GroupAccounting), "optional int32 next_f") + len("optional int32 next_f")
	if next, ok := NextMessageFieldNumberInSource("grp_acct.proto", proto2GroupAccounting, grpNextOff); !ok || next != 3 {
		t.Fatalf("NextMessageFieldNumberInSource(after proto2 groups 1 and 2) = (%d, %v), want (3, true)", next, ok)
	}
	grpDupOff := strings.Index(string(proto2GroupAccounting), "dup_grp = 1") + len("dup_grp = 1")
	if sugDup, ok := SuggestFieldNumberInSource("grp_acct.proto", proto2GroupAccounting, grpDupOff); !ok || !sugDup.NeedsQuickFix || sugDup.Number != 3 {
		t.Fatalf("SuggestFieldNumberInSource(dup_grp = 1 colliding with group Alpha = 1) = (%+v, %v), want Number=3 NeedsQuickFix=true", sugDup, ok)
	}
	alphaHdrOff := strings.Index(string(proto2GroupAccounting), "group Alpha = 1") + len("group Alpha = ")
	if sugAlpha, ok := SuggestFieldNumberInSource("grp_acct.proto", proto2GroupAccounting, alphaHdrOff); !ok || !sugAlpha.NeedsQuickFix || sugAlpha.Number != 3 {
		t.Fatalf("SuggestFieldNumberInSource(braced group Alpha = 1 colliding with dup_grp = 1) = (%+v, %v), want Number=3 NeedsQuickFix=true", sugAlpha, ok)
	}
	betaHdrOff := strings.Index(string(proto2GroupAccounting), "group Beta = 2") + len("group Beta = ")
	if sugBeta, ok := SuggestFieldNumberInSource("grp_acct.proto", proto2GroupAccounting, betaHdrOff); !ok || sugBeta.NeedsQuickFix || sugBeta.Number != 3 {
		t.Fatalf("SuggestFieldNumberInSource(valid braced oneof group Beta = 2) = (%+v, %v), want Number=3 NeedsQuickFix=false", sugBeta, ok)
	}
	nestedMsgHdrSrc := []byte("syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  message Inner {\n    optional int32 inner = 99;\n  }\n}\n")
	nestedMsgHdrOff := strings.Index(string(nestedMsgHdrSrc), "message Inner") + len("message Inner")
	if sugMsgHdr, ok := SuggestFieldNumberInSource("msg_hdr.proto", nestedMsgHdrSrc, nestedMsgHdrOff); ok {
		t.Fatalf("SuggestFieldNumberInSource(braced message Inner header) falsely matched: %+v", sugMsgHdr)
	}
	if nextMsgHdr, ok := NextMessageFieldNumberInSource("msg_hdr.proto", nestedMsgHdrSrc, nestedMsgHdrOff); ok {
		t.Fatalf("NextMessageFieldNumberInSource(braced message Inner header) falsely matched: %d", nextMsgHdr)
	}
	reservedToMaxSrc := []byte("syntax = \"proto3\";\nmessage Exhausted {\n  int32 a = 1;\n  reserved 2 to max;\n  int32 b\n}\n")
	if next, ok := NextMessageFieldNumberInSource("res_max.proto", reservedToMaxSrc, strings.Index(string(reservedToMaxSrc), "int32 b")+7); ok {
		t.Fatalf("NextMessageFieldNumberInSource(exhausted via reserved 2 to max) = (%d, true), want false", next)
	}

	// 8. Compact options `[...]` (closed, unclosed, and nested `[(opt) = { ... }]` split across two `KindError`s)
	//    and non-field statements swallowed into `cst.KindError` after an unterminated line.
	for _, tc := range []struct {
		name        string
		src         string
		hdrProbe    string
		wantNext    int32
		rejectStart string
		rejectEnd   string
	}{
		{
			name:        "swallowed_multiline_closed_compact_options",
			src:         "syntax = \"proto3\";\nmessage M {\n  string broken\n  int32 id = 1 [\n    foo bar\n  ];\n}\n",
			hdrProbe:    "int32 id",
			wantNext:    2,
			rejectStart: "[\n",
			rejectEnd:   "];",
		},
		{
			name:        "swallowed_multiline_unclosed_compact_options",
			src:         "syntax = \"proto3\";\nmessage M {\n  string broken\n  int32 id = 1 [\n    foo bar\n}\n",
			hdrProbe:    "int32 id",
			wantNext:    2,
			rejectStart: "[\n",
			rejectEnd:   "\n}",
		},
		{
			name:        "swallowed_aggregate_inside_compact_options_split_kinderror",
			src:         "syntax = \"proto3\";\nmessage M {\n  string broken\n  int32 id = 1 [(opt) = {\n    title: \"hi\"\n  }  ];\n}\n",
			hdrProbe:    "int32 id",
			wantNext:    2,
			rejectStart: "[(opt)",
			rejectEnd:   "];",
		},
		{
			name:        "swallowed_field_then_reserved_and_illegal_service",
			src:         "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  string broken\n  int32 x = 6\n  reserved 2 to 5;\n  service Svc   {\n    \n  }\n}\n",
			hdrProbe:    "int32 x",
			wantNext:    7,
			rejectStart: "reserved 2 to 5;",
			rejectEnd:   "  }\n}",
		},
		{
			name:        "swallowed_multiline_multipart_option_with_newline_before_paren",
			src:         "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  string broken\n  int32 x = 2\n  option features.\n    (pb.go).api_level = API_OPAQUE;\n}\n",
			hdrProbe:    "int32 x",
			wantNext:    3,
			rejectStart: "option features.",
			rejectEnd:   "API_OPAQUE;",
		},
	} {
		raw := []byte(tc.src)
		hdrOff := strings.Index(tc.src, tc.hdrProbe) + len(tc.hdrProbe)
		if next, ok := NextMessageFieldNumberInSource("err_co.proto", raw, hdrOff); !ok || next != tc.wantNext {
			t.Fatalf("%s header NextMessageFieldNumberInSource = (%d, %v), want (%d, true)", tc.name, next, ok, tc.wantNext)
		}
		if sug, ok := SuggestFieldNumberInSource("err_co.proto", raw, hdrOff); !ok || sug.NeedsQuickFix || sug.Number != tc.wantNext {
			t.Fatalf("%s header SuggestFieldNumberInSource = (%+v, %v), want Number=%d NeedsQuickFix=false", tc.name, sug, ok, tc.wantNext)
		}

		rStart := strings.Index(tc.src, tc.rejectStart)
		rEnd := strings.Index(tc.src, tc.rejectEnd) + 1
		if tc.rejectEnd == "  }\n}" {
			rEnd = strings.Index(tc.src, tc.rejectEnd) + 3
		} else if strings.HasSuffix(tc.rejectEnd, ";") && len(tc.rejectEnd) > 2 {
			rEnd = strings.Index(tc.src, tc.rejectEnd) + len(tc.rejectEnd) - 1
		}
		if rStart < 0 || rEnd <= rStart {
			t.Fatalf("%s bad reject range %d..%d", tc.name, rStart, rEnd)
		}
		for off := rStart; off <= rEnd; off++ {
			if tc.name == "swallowed_field_then_reserved_and_illegal_service" {
				semiAfterRes := strings.Index(tc.src, "reserved 2 to 5;") + len("reserved 2 to 5;")
				svcStart := strings.Index(tc.src, "service Svc")
				if off >= semiAfterRes && off < svcStart {
					continue
				}
			}
			if got, ok := NextMessageFieldNumberInSource("err_co.proto", raw, off); ok {
				t.Fatalf("%s false-positive NextMessageFieldNumberInSource=%d at off=%d (%q)",
					tc.name, got, off, tc.src[max(0, off-6):min(len(tc.src), off+6)])
			}
			if sug, ok := SuggestFieldNumberInSource("err_co.proto", raw, off); ok {
				t.Fatalf("%s false-positive SuggestFieldNumberInSource=%+v at off=%d (%q)",
					tc.name, sug, off, tc.src[max(0, off-6):min(len(tc.src), off+6)])
			}
		}
	}

	// 9. Negative field tags (`= -1;`, `= -1 [...]`, groups, recovered oneof, dangling `= -`, and same-line multi-statement).
	for _, tc := range []struct {
		name        string
		src         string
		probe       string
		wantNext    int32
		wantPatched string
	}{
		{
			name:        "plain_negative_tag",
			src:         "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x = -1;\n}\n",
			probe:       "int32 x = -1",
			wantNext:    2,
			wantPatched: "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x = 2;\n}\n",
		},
		{
			name:        "negative_tag_with_compact_options",
			src:         "syntax = \"proto3\";\nmessage M {\n  int32 a = 3;\n  int32 x = -1 [deprecated = true];\n}\n",
			probe:       "int32 x = -1",
			wantNext:    4,
			wantPatched: "syntax = \"proto3\";\nmessage M {\n  int32 a = 3;\n  int32 x = 4 [deprecated = true];\n}\n",
		},
		{
			name:        "negative_group_tag_on_minus",
			src:         "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp = -4 {\n    optional int32 inner = 1;\n  }\n}\n",
			probe:       "= -4",
			wantNext:    2,
			wantPatched: "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp = 2 {\n    optional int32 inner = 1;\n  }\n}\n",
		},
		{
			name:        "negative_group_tag_on_digits",
			src:         "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp = -4 {\n    optional int32 inner = 1;\n  }\n}\n",
			probe:       " -4",
			wantNext:    2,
			wantPatched: "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp = 2 {\n    optional int32 inner = 1;\n  }\n}\n",
		},
		{
			name:        "negative_group_tag_with_compact_options",
			src:         "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp = -4 [deprecated = true] {\n    optional int32 inner = 1;\n  }\n}\n",
			probe:       "= -4",
			wantNext:    2,
			wantPatched: "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp = 2 [deprecated = true] {\n    optional int32 inner = 1;\n  }\n}\n",
		},
		{
			name:        "recovered_oneof_negative_tag_does_not_claim_positive_1",
			src:         "syntax = \"proto3\";\nmessage M {\n  string stub\n  oneof u {\n    string s = -1;\n  }\n}\n",
			probe:       "string s = -1",
			wantNext:    1,
			wantPatched: "syntax = \"proto3\";\nmessage M {\n  string stub\n  oneof u {\n    string s = 1;\n  }\n}\n",
		},
		{
			name:        "recovered_oneof_negative_tag_with_sibling_positive_tag",
			src:         "syntax = \"proto3\";\nmessage M {\n  string stub\n  oneof u {\n    string s = -1;\n    int32 b = 2;\n  }\n}\n",
			probe:       "string s = -1",
			wantNext:    3,
			wantPatched: "syntax = \"proto3\";\nmessage M {\n  string stub\n  oneof u {\n    string s = 3;\n    int32 b = 2;\n  }\n}\n",
		},
		{
			name:        "dangling_minus_without_digits",
			src:         "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x = -\n}\n",
			probe:       "int32 x = -",
			wantNext:    2,
			wantPatched: "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x = 2;\n}\n",
		},
		{
			name:        "same_line_valid_then_negative",
			src:         "syntax = \"proto3\";\nmessage M {\n  int32 a = 1; int32 b = -5;\n}\n",
			probe:       "int32 b = -5",
			wantNext:    2,
			wantPatched: "syntax = \"proto3\";\nmessage M {\n  int32 a = 1; int32 b = 2;\n}\n",
		},
		{
			name:        "multiline_equals_newline_negative_tag",
			src:         "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x =\n    -1;\n}\n",
			probe:       "int32 x =",
			wantNext:    2,
			wantPatched: "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x =\n    2;\n}\n",
		},
		{
			name:        "multiline_name_newline_equals_negative_tag_with_compact_opts",
			src:         "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x\n    = -1\n    [deprecated = true];\n}\n",
			probe:       "= -1",
			wantNext:    2,
			wantPatched: "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x\n    = 2\n    [deprecated = true];\n}\n",
		},
		{
			name:        "multiline_proto2_group_equals_newline_negative_tag_on_header",
			src:         "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp =\n    -4 {\n    optional int32 inner = 1;\n  }\n}\n",
			probe:       "group Grp =",
			wantNext:    2,
			wantPatched: "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp =\n    2 {\n    optional int32 inner = 1;\n  }\n}\n",
		},
		{
			name:        "multiline_proto2_group_equals_newline_negative_tag_on_minus",
			src:         "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp =\n    -4 {\n    optional int32 inner = 1;\n  }\n}\n",
			probe:       "  -4",
			wantNext:    2,
			wantPatched: "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp =\n    2 {\n    optional int32 inner = 1;\n  }\n}\n",
		},
		{
			name:        "multiline_proto2_group_equals_newline_negative_tag_on_digits",
			src:         "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp =\n    -4 {\n    optional int32 inner = 1;\n  }\n}\n",
			probe:       " -4",
			wantNext:    2,
			wantPatched: "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp =\n    2 {\n    optional int32 inner = 1;\n  }\n}\n",
		},
		{
			name:        "dangling_minus_before_next_line_valid_field",
			src:         "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x = -\n  int32 y = 2;\n}\n",
			probe:       "int32 x = -",
			wantNext:    3,
			wantPatched: "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x = 3;\n  int32 y = 2;\n}\n",
		},
		{
			name:        "multiline_dangling_minus_cursor_on_header_line",
			src:         "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x =\n    -\n}\n",
			probe:       "int32 x =",
			wantNext:    2,
			wantPatched: "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x = 2;\n}\n",
		},
		{
			name:        "multiline_dangling_minus_cursor_on_minus_line",
			src:         "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x =\n    -\n}\n",
			probe:       "  -",
			wantNext:    2,
			wantPatched: "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x = 2;\n}\n",
		},
		{
			name:        "multiline_dangling_equals_minus_semi_cursor_on_second_line",
			src:         "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x\n    = -;\n}\n",
			probe:       "= -;",
			wantNext:    2,
			wantPatched: "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  int32 x = 2;\n}\n",
		},
	} {
		raw := []byte(tc.src)
		off := strings.Index(tc.src, tc.probe) + 2
		sug, ok := SuggestFieldNumberInSource("neg.proto", raw, off)
		if !ok || !sug.NeedsQuickFix || sug.Number != tc.wantNext {
			t.Fatalf("%s SuggestFieldNumberInSource = (%+v, %v), want Number=%d NeedsQuickFix=true", tc.name, sug, ok, tc.wantNext)
		}
		patched, pErr := ApplyEdits(raw, []TextEdit{sug.Edit})
		if pErr != nil || string(patched) != tc.wantPatched {
			t.Fatalf("%s patched =\n%s (err=%v)\nwant:\n%s", tc.name, patched, pErr, tc.wantPatched)
		}
	}
	sameLineNeg := []byte("syntax = \"proto3\";\nmessage M {\n  int32 a = 1; int32 b = -5;\n}\n")
	if sugValidA, okA := SuggestFieldNumberInSource("neg.proto", sameLineNeg, strings.Index(string(sameLineNeg), "int32 a = 1")+4); !okA || sugValidA.NeedsQuickFix {
		t.Fatalf("same-line valid `int32 a = 1` before `int32 b = -5` falsely marked NeedsQuickFix: (%+v, %v)", sugValidA, okA)
	}
	negWithOpt := []byte("syntax = \"proto3\";\nmessage M {\n  int32 a = 3;\n  int32 x = -1 [deprecated = true];\n}\n")
	if sugInOpt, okOpt := SuggestFieldNumberInSource("neg.proto", negWithOpt, strings.Index(string(negWithOpt), "deprecated")+2); okOpt {
		t.Fatalf("cursor inside compact option `[deprecated = true]` on negative-tagged field falsely matched field slot: %+v", sugInOpt)
	}
	negGroupWithOptAndBody := "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp = -4 [deprecated = true] {\n    optional int32 inner = 1;\n  }\n}\n"
	negGroupRaw := []byte(negGroupWithOptAndBody)
	negGroupAfter4Off := strings.Index(negGroupWithOptAndBody, "-4") + len("-4")
	if sugEnd, okEnd := SuggestFieldNumberInSource("neg.proto", negGroupRaw, negGroupAfter4Off); !okEnd || !sugEnd.NeedsQuickFix || sugEnd.Number != 2 {
		t.Fatalf("SuggestFieldNumberInSource(`-4|`) = (%+v, %v), want Number=2 NeedsQuickFix=true", sugEnd, okEnd)
	}
	for _, nonSlotOff := range []int{
		strings.Index(negGroupWithOptAndBody, "[deprecated"),
		strings.Index(negGroupWithOptAndBody, "deprecated") + 3,
		strings.Index(negGroupWithOptAndBody, "[deprecated = true]") + len("[deprecated = true]"),
		strings.LastIndex(negGroupWithOptAndBody, "{"),
		strings.Index(negGroupWithOptAndBody, "optional int32 inner") + 5,
		strings.Index(negGroupWithOptAndBody, "  }\n}") + len("  }"),
	} {
		if sugBad, okBad := SuggestFieldNumberInSource("neg.proto", negGroupRaw, nonSlotOff); okBad {
			t.Fatalf("SuggestFieldNumberInSource(non-slot off=%d on negative-tagged group) falsely matched: %+v", nonSlotOff, sugBad)
		}
		if nextBad, okNextBad := NextMessageFieldNumberInSource("neg.proto", negGroupRaw, nonSlotOff); okNextBad {
			t.Fatalf("NextMessageFieldNumberInSource(non-slot off=%d on negative-tagged group) falsely matched: %d", nonSlotOff, nextBad)
		}
	}
}

func TestFieldNumberUnclosedCompactOptionsRecovery(t *testing.T) {
	t.Parallel()

	depSrc := []byte(`edition = "2024";
package acme.dep;

import "google/protobuf/descriptor.proto";

export message OptBox {
  int32 count = 1;
  OptBox sub = 2;
}

extend google.protobuf.FieldOptions {
  string audit_tag = 50001;
  OptBox box = 50002;
}
`)
	appSrc := []byte(`edition = "2024";
package acme.app;

import "acme/dep.proto";

export message Order {
  string id = 1 [(
  int32 next_field = 0;
  string after_next = 0;
}
`)
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/dep.proto": depSrc,
			"acme/app.proto": appSrc,
		}),
		Files:                  []string{"acme/dep.proto", "acme/app.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap := ws.Snapshot()

	// 1. Positive controls: custom option completion at `[(`, field-number suggestion and completion
	//    on the subsequent `int32 next_field = 0;` line, and symbol visibility of `next_field`.
	optOff := strings.Index(string(appSrc), "[(") + 2
	optItems, err := snap.Completions("acme/app.proto", optOff)
	if err != nil {
		t.Fatalf("Completions at `[(`: %v", err)
	}
	hasAuditTag := false
	for _, it := range optItems {
		if strings.Contains(it.Label, "audit_tag") {
			hasAuditTag = true
			break
		}
	}
	if !hasAuditTag {
		t.Fatalf("expected custom option audit_tag at `[(`, got %+v", optItems)
	}
	for off := strings.Index(string(appSrc), "[("); off <= optOff; off++ {
		if tag, ok, err := snap.NextMessageFieldNumber("acme/app.proto", off); err != nil || ok {
			t.Fatalf("NextMessageFieldNumber inside unclosed `[(` at off=%d = (%d, %v, %v), want false", off, tag, ok, err)
		}
		if sug, ok, err := snap.SuggestFieldNumber("acme/app.proto", off); err != nil || ok {
			t.Fatalf("SuggestFieldNumber inside unclosed `[(` at off=%d = (%+v, %v, %v), want false", off, sug, ok, err)
		}
	}

	numOff := strings.Index(string(appSrc), "next_field = 0") + len("next_field = ")
	sug, ok, err := snap.SuggestFieldNumber("acme/app.proto", numOff)
	if err != nil || !ok || !sug.NeedsQuickFix || sug.Number != 2 {
		t.Fatalf("SuggestFieldNumber on `int32 next_field = 0;` below `string id = 1 [(` = (%+v, %v, %v), want Number=2 NeedsQuickFix=true", sug, ok, err)
	}
	numComp, err := snap.Completions("acme/app.proto", numOff)
	if err != nil || len(numComp) != 1 || numComp[0].Label != "2" {
		t.Fatalf("Completions on `int32 next_field = |0;` below `string id = 1 [(` = (%+v, %v), want [2]", numComp, err)
	}
	syms, err := snap.WorkspaceSymbols("next_field")
	if err != nil || len(syms) != 1 || syms[0].Name != "next_field" {
		t.Fatalf("WorkspaceSymbols(next_field) below unclosed `[(` = (%+v, %v), want next_field", syms, err)
	}

	// 2. Positive controls: tag accounting across valid fields, oneof blocks, reserved ranges
	//    (including inverted `reserved 5 to 2;` ignored cleanly), error-run stubs, and enum values.
	cleanAccountingSrc := []byte(`edition = "2024";
export message M {
  string id = 1 [(
  int32 kept = 2;
  string second = 7 [
    deprecated = true
  reserved 3 to 5;
  reserved 12 to 10;
  string third = 8 [(
  oneof choice {
    int32 in_oneof = 6;
    string target
  }
}
`)
	targetOff := strings.Index(string(cleanAccountingSrc), "string target") + len("string target")
	sugTarget, ok := SuggestFieldNumberInSource("acct.proto", cleanAccountingSrc, targetOff)
	if !ok || !sugTarget.NeedsQuickFix || sugTarget.Number != 9 {
		t.Fatalf("SuggestFieldNumberInSource(target) preserving tags 1,2,3..5,6,7,8 across unclosed `[` = (%+v, %v), want Number=9", sugTarget, ok)
	}
	invRangeSrc := []byte("syntax = \"proto3\";\nmessage M {\n  reserved 5 to 2;\n  reserved 1 to 1;\n  string f\n}\n")
	if tagInv, okInv := NextMessageFieldNumberInSource("inv.proto", invRangeSrc, strings.Index(string(invRangeSrc), "string f")+4); !okInv || tagInv != 2 {
		t.Fatalf("NextMessageFieldNumberInSource with inverted `reserved 5 to 2;` = (%d, %v), want (2, true)", tagInv, okInv)
	}

	inErrorRunSrc := []byte(`syntax = "proto3";
message M {
  string broken_stub
  string id = 1 [(
  int32 next_field = 0;
}
`)
	errRunNumOff := strings.Index(string(inErrorRunSrc), "= 0") + 2
	if sugErrRun, ok := SuggestFieldNumberInSource("err_run.proto", inErrorRunSrc, errRunNumOff); !ok || !sugErrRun.NeedsQuickFix || sugErrRun.Number != 2 {
		t.Fatalf("SuggestFieldNumberInSource below `string broken_stub` + `string id = 1 [(` = (%+v, %v), want Number=2", sugErrRun, ok)
	}

	enumUnclosedSrc := "syntax = \"proto3\";\nenum Status {\n  ZERO = 0 [(\n  FIRST = 1;\n  NEXT = \n}\n"
	wsEnum, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{"e.proto": []byte(enumUnclosedSrc)}),
		Files:    []string{"e.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	enumNextOff := strings.Index(enumUnclosedSrc, "NEXT = ") + len("NEXT = ")
	enumItems, err := wsEnum.Snapshot().Completions("e.proto", enumNextOff)
	if err != nil || len(enumItems) != 1 || enumItems[0].Label != "2" {
		t.Fatalf("enum Completions(NEXT = |) preserving `FIRST = 1;` below `ZERO = 0 [(` = (%+v, %v), want [2]", enumItems, err)
	}

	// 3. Negative controls: multi-line unclosed compact option assignments, multi-line `(ext) =`
	//    continuations (including contextual keyword extension names), and multi-line `{ ... }`
	//    (including nested `< ... >` and `[...]`) aggregate option bodies MUST remain non-field slots.
	for _, neg := range []struct {
		name  string
		src   string
		probe string
	}{
		{
			name:  "multiline_builtin_option_inside_unclosed_bracket",
			src:   "edition = \"2024\";\nexport message M {\n  string id = 1 [\n    deprecated = true\n}\n",
			probe: "deprecated = true",
		},
		{
			name:  "multiline_extension_close_paren_inside_unclosed_bracket",
			src:   "edition = \"2024\";\nexport message M {\n  string id = 1 [(\n    acme.dep.audit_tag) = \"v\"\n}\n",
			probe: "acme.dep.audit_tag) = \"v\"",
		},
		{
			name:  "multiline_keyword_extension_close_paren_inside_unclosed_bracket",
			src:   "edition = \"2024\";\npackage acme.app;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.FieldOptions {\n  string message = 50001;\n}\nexport message M {\n  string id = 1 [(\n    message) = \"v\"\n}\n",
			probe: "message) = \"v\"",
		},
		{
			name:  "multiline_aggregate_body_inside_unclosed_bracket",
			src:   "edition = \"2024\";\nexport message M {\n  string id = 1 [(acme.dep.box) = {\n    count: 1\n  }\n}\n",
			probe: "count: 1",
		},
		{
			name:  "edition_defaults_aggregate_before_recovered_field",
			src:   "edition = \"2024\";\nexport message M {\n  string id = 1 [\n    edition_defaults = {\n      edition: EDITION_2023,\n      value: \"foo\"\n    }\n  int32 next_field = 0;\n}\n",
			probe: "edition_defaults = {\n      edition: EDITION_2023,\n      value: \"foo\"\n    }",
		},
		{
			name:  "edition_defaults_aggregate_after_broken_stub",
			src:   "edition = \"2024\";\nexport message M {\n  string broken_stub\n  string id = 1 [\n    edition_defaults = {\n      edition: EDITION_2023,\n      value: \"foo\"\n    }\n}\n",
			probe: "edition_defaults = {\n      edition: EDITION_2023,\n      value: \"foo\"\n    }",
		},
		{
			name:  "nested_colonless_angle_aggregate_with_keyword_fields",
			src:   "edition = \"2024\";\nexport message M {\n  string id = 1 [(acme.dep.box) = {\n    sub <\n      count: 1\n    >\n    edition: EDITION_2023\n  }\n}\n",
			probe: "sub <\n      count: 1\n    >\n    edition: EDITION_2023",
		},
		{
			name:  "nested_list_of_angle_aggregates_inside_unclosed_bracket",
			src:   "edition = \"2024\";\nexport message M {\n  string id = 1 [(acme.dep.box) = {\n    items: [\n      <\n        option: 1\n      >\n    ]\n  }\n}\n",
			probe: "<\n        option: 1\n      >",
		},
	} {
		start := strings.Index(neg.src, neg.probe)
		end := start + len(neg.probe)
		for off := start; off <= end; off++ {
			if tag, ok := NextMessageFieldNumberInSource("neg.proto", []byte(neg.src), off); ok {
				t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d at off=%d", neg.name, tag, off)
			}
			if sug, ok := SuggestFieldNumberInSource("neg.proto", []byte(neg.src), off); ok {
				t.Fatalf("%s: false-positive SuggestFieldNumberInSource=%+v at off=%d", neg.name, sug, off)
			}
		}
	}

	// Verify multi-line `(message) = "v"` resolves `(message)` as the custom extension reference!
	kwExtSrc := []byte("edition = \"2024\";\npackage acme.app;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.FieldOptions {\n  string message = 50001;\n}\nexport message M {\n  string id = 1 [(\n    message) = \"v\"\n}\n")
	wsKw, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"kw.proto": kwExtSrc}),
		Files:                  []string{"kw.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	kwRefOff := strings.Index(string(kwExtSrc), "message) = \"v\"") + 2
	kwLoc, err := wsKw.Snapshot().Locate("kw.proto", kwRefOff)
	if err != nil || kwLoc.Symbol == nil || kwLoc.Symbol.FullName != "acme.app.message" {
		t.Fatalf("Locate on multiline `(message) = \"v\"` = (%+v, %v), want acme.app.message", kwLoc, err)
	}

	// Unclosed `<` inside a closed `{ ... }` aggregate resets when `}` closes so the next field recovers!
	unclosedAngleInBraceSrc := []byte("edition = \"2024\";\nexport message M {\n  string id = 1 [(acme.dep.box) = {\n    sub: <\n      count: 1\n  }\n  int32 next_field = 0;\n}\n")
	afterBraceNumOff := strings.Index(string(unclosedAngleInBraceSrc), "= 0") + 2
	if sugAfterBrace, ok := SuggestFieldNumberInSource("brace_angle.proto", unclosedAngleInBraceSrc, afterBraceNumOff); !ok || !sugAfterBrace.NeedsQuickFix || sugAfterBrace.Number != 2 {
		t.Fatalf("SuggestFieldNumberInSource after `{ sub: < ... }` = (%+v, %v), want Number=2 NeedsQuickFix=true", sugAfterBrace, ok)
	}

	// 4. Preservation of `Deprecated: true`, custom option references, cross-file `Rename`,
	//    and `Proto2` group recovery + `SuggestedImports` before an unclosed `[` newline break.
	preserveOptsSrc := []byte(`edition = "2024";
package acme.app;

import "acme/dep.proto";

export message Order {
  string id = 1 [deprecated = true, (acme.dep.audit_tag) = "v"
  int32 next_field = 2;
}
`)
	wsPres, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/dep.proto": depSrc,
			"acme/app.proto": preserveOptsSrc,
		}),
		Files:                  []string{"acme/dep.proto", "acme/app.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapPres := wsPres.Snapshot()
	presSyms, err := snapPres.WorkspaceSymbols("id")
	if err != nil {
		t.Fatal(err)
	}
	foundDeprecatedID := false
	for _, s := range presSyms {
		if s.FullName == "acme.app.Order.id" {
			foundDeprecatedID = s.Deprecated
		}
	}
	if !foundDeprecatedID {
		t.Fatalf("expected Order.id to preserve Deprecated=true before unclosed `[` break, got %+v", presSyms)
	}
	auditRefOff := strings.Index(string(preserveOptsSrc), "audit_tag") + 2
	auditRefs, err := snapPres.References("acme/app.proto", auditRefOff, true)
	if err != nil || len(auditRefs) != 2 {
		t.Fatalf("References((acme.dep.audit_tag)) before unclosed `[` break = (%+v, %v), want 2 locations (decl + use)", auditRefs, err)
	}
	renPlan, err := snapPres.Rename("acme/app.proto", auditRefOff, "renamed_audit_tag")
	if err != nil || len(renPlan.Changes["acme/app.proto"]) != 1 || len(renPlan.Changes["acme/dep.proto"]) != 1 {
		t.Fatalf("Rename(audit_tag) across unclosed `[` break = (%+v, %v), want edits in both dep.proto and app.proto", renPlan, err)
	}

	proto2GroupSrc := []byte(`syntax = "proto2";
package acme.p2;

message M {
  optional group Grp = 1 [
    deprecated = true,
    (acme.dep.audit_tag) = "v"
  optional int32 next_field = 2;
}
`)
	wsP2, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/dep.proto": depSrc,
			"acme/p2.proto":  proto2GroupSrc,
		}),
		Files:                  []string{"acme/dep.proto", "acme/p2.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapP2 := wsP2.Snapshot()
	grpSyms, err := snapP2.WorkspaceSymbols("Grp")
	if err != nil || len(grpSyms) == 0 {
		t.Fatalf("WorkspaceSymbols(Grp) on Proto2 group with unclosed `[` = (%+v, %v), want Grp", grpSyms, err)
	}
	for _, probeOff := range []int{
		strings.Index(string(proto2GroupSrc), "["),
		strings.Index(string(proto2GroupSrc), "audit_tag") + 2,
	} {
		sugImps, err := snapP2.SuggestedImports("acme/p2.proto", probeOff)
		if err != nil || len(sugImps) != 1 || sugImps[0] != "acme/dep.proto" {
			t.Fatalf("SuggestedImports(off=%d) on group unclosed `[` option `(acme.dep.audit_tag)` = (%+v, %v), want [acme/dep.proto]", probeOff, sugImps, err)
		}
	}

	// Spilled error tokens after missing comma on Proto2 group unclosed `[` must remain non-field slots.
	spilledGroupSrc := []byte("syntax = \"proto2\";\npackage acme.p2;\nmessage M {\n  optional group Grp = 1 [\n    deprecated = true\n    (acme.dep.audit_tag) = \"v\"\n  optional int32 next_field = 2;\n}\n")
	spilledStart := strings.Index(string(spilledGroupSrc), "(acme.dep.audit_tag)")
	spilledEnd := spilledStart + len("(acme.dep.audit_tag) = \"v\"")
	wsSpilledP2, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/dep.proto": depSrc,
			"acme/p2.proto":  spilledGroupSrc,
		}),
		Files:                  []string{"acme/dep.proto", "acme/p2.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wsSpilledP2.Snapshot().SuggestedImportsInSpan("acme/p2.proto", span.Span{Start: spilledStart, End: spilledEnd}); err != nil {
		t.Fatalf("SuggestedImportsInSpan(spilled group option): %v", err)
	}
	for off := spilledStart; off <= spilledEnd; off++ {
		if tag, ok := NextMessageFieldNumberInSource("acme/p2.proto", spilledGroupSrc, off); ok {
			t.Fatalf("false-positive NextMessageFieldNumberInSource=%d inside spilled group option at off=%d", tag, off)
		}
	}

	// 5. Multi-error chained body (`string a = 1 [deprecated = true` + `int32 b = 2` + `export message Sub {}`),
	//    nested `{ ... }` and `< ... >` inside `{ ... }` option aggregates (both field-slot suppression and post-`}, (` completion),
	//    3-line `(\n message\n) = "v"` keyword extensions, and relative dotted field stubs (`acme.dep.OptBox box = 0;`).
	multiErrChainSrc := []byte("edition = \"2024\";\npackage acme.app;\nexport message M {\n  string a = 1 [deprecated = true\n  int32 b = 2\n  export message Sub {\n    int32 x = 3;\n  }\n}\n")
	wsChain, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{"acme/chain.proto": multiErrChainSrc}),
		Files:    []string{"acme/chain.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	chainSyms, err := wsChain.Snapshot().WorkspaceSymbols("")
	if err != nil {
		t.Fatal(err)
	}
	var chainNames []string
	for _, s := range chainSyms {
		chainNames = append(chainNames, string(s.FullName))
	}
	for _, wantFull := range []string{"acme.app.M.a", "acme.app.M.b", "acme.app.M.Sub", "acme.app.M.Sub.x"} {
		if !strings.Contains(strings.Join(chainNames, ","), wantFull) {
			t.Fatalf("multi-error chain WorkspaceSymbols=%v missing %q", chainNames, wantFull)
		}
	}

	braceWrappingAngleSrc := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = {\n    sub: <\n      count: 1\n    >\n    message {\n      count: 2\n    }\n  },\n  (\n}\n")
	msgInAggStart := strings.Index(string(braceWrappingAngleSrc), "message {\n")
	msgInAggEnd := msgInAggStart + len("message {\n      count: 2\n    }")
	for off := msgInAggStart; off <= msgInAggEnd; off++ {
		if tag, ok := NextMessageFieldNumberInSource("brace_agg.proto", braceWrappingAngleSrc, off); ok {
			t.Fatalf("false-positive NextMessageFieldNumberInSource=%d inside `{ sub: <> message {} }` at off=%d", tag, off)
		}
	}
	wsAggComp, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/dep.proto": depSrc,
			"acme/app.proto": braceWrappingAngleSrc,
		}),
		Files:                  []string{"acme/dep.proto", "acme/app.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	afterAggCommaParenOff := strings.LastIndex(string(braceWrappingAngleSrc), "(") + 1
	afterAggItems, err := wsAggComp.Snapshot().Completions("acme/app.proto", afterAggCommaParenOff)
	if err != nil {
		t.Fatal(err)
	}
	hasAfterAggAudit := false
	for _, it := range afterAggItems {
		if strings.Contains(it.Label, "audit_tag") {
			hasAfterAggAudit = true
			break
		}
	}
	if !hasAfterAggAudit {
		t.Fatalf("expected custom option audit_tag after `[(box) = { sub: <> }, (|`, got %+v", afterAggItems)
	}

	threeLineKwExtSrc := []byte("edition = \"2024\";\npackage acme.app;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.FieldOptions {\n  string message = 50001;\n}\nexport message M {\n  string id = 1 [(\n    message\n  ) = \"v\"\n}\n")
	wsThreeLineKw, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"kw3.proto": threeLineKwExtSrc}),
		Files:                  []string{"kw3.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	kw3Off := strings.Index(string(threeLineKwExtSrc), "message\n") + 2
	kw3Loc, err := wsThreeLineKw.Snapshot().Locate("kw3.proto", kw3Off)
	if err != nil || kw3Loc.Symbol == nil || kw3Loc.Symbol.FullName != "acme.app.message" {
		t.Fatalf("Locate on 3-line `(\\n message\\n) = \"v\"` = (%+v, %v), want acme.app.message", kw3Loc, err)
	}

	relQualStubSrc := []byte("edition = \"2024\";\npackage acme.app;\nexport message M {\n  string id = 1 [(\n  acme.dep.OptBox box = 0;\n}\n")
	relQualOff := strings.Index(string(relQualStubSrc), "= 0") + 2
	if sugRel, ok := SuggestFieldNumberInSource("rel_qual.proto", relQualStubSrc, relQualOff); !ok || !sugRel.NeedsQuickFix || sugRel.Number != 2 {
		t.Fatalf("SuggestFieldNumberInSource(`acme.dep.OptBox box = 0;` below `[( `) = (%+v, %v), want Number=2 NeedsQuickFix=true", sugRel, ok)
	}

	// 6. Spilled unclosed `[` after missing comma (single & multi-KindError siblings),
	//    same-line / blank-line recovery after recovered child blocks (`export message Sub { ... }`),
	//    standalone balanced `option (ext) = { sub < ... > };` after broken stub,
	//    incomplete & chained unclosed-`[` enum values (`NEXT = |` and `FIRST = 1 [(`),
	//    and 3-line `(\n extend.bar\n) = "v"` keyword extension names.
	for _, spilledNeg := range []struct {
		name  string
		src   string
		probe string
	}{
		{
			name:  "spilled_missing_comma_foo_eq_bar_inside_unclosed_bracket",
			src:   "edition = \"2024\";\nexport message M {\n  string id = 1 [\n    deprecated = true\n    foo = bar\n}\n",
			probe: "deprecated = true\n    foo = bar",
		},
		{
			name:  "spilled_missing_comma_second_option_inside_unclosed_bracket",
			src:   "edition = \"2024\";\nexport message M {\n  string id = 1 [\n    deprecated = true\n    debug_redact = true\n}\n",
			probe: "deprecated = true\n    debug_redact = true",
		},
		{
			name:  "standalone_balanced_brace_aggregate_with_nested_angle_after_stub",
			src:   "edition = \"2024\";\nexport message M {\n  string broken_stub\n  option (acme.dep.box) = {\n    sub <\n      count: 1\n    >\n    \n  };\n}\n",
			probe: "sub <\n      count: 1\n    >\n    \n  }",
		},
	} {
		sOff := strings.Index(spilledNeg.src, spilledNeg.probe)
		eOff := sOff + len(spilledNeg.probe)
		for off := sOff; off <= eOff; off++ {
			if tag, ok := NextMessageFieldNumberInSource("spilled_neg.proto", []byte(spilledNeg.src), off); ok {
				t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d at off=%d", spilledNeg.name, tag, off)
			}
			if sug, ok := SuggestFieldNumberInSource("spilled_neg.proto", []byte(spilledNeg.src), off); ok {
				t.Fatalf("%s: false-positive SuggestFieldNumberInSource=%+v at off=%d", spilledNeg.name, sug, off)
			}
		}
	}

	multiKindErrorSpillSrc := []byte("edition = \"2024\";\npackage acme.app;\nexport message M {\n  string id = 1 [\n    deprecated = true\n    edition_defaults = {\n      edition: EDITION_2023,\n      value: \"foo\"\n    },\n    debug_redact = true\n  int32 next_field = 2;\n}\n")
	wsMultiSpill, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{"acme/spill.proto": multiKindErrorSpillSrc}),
		Files:    []string{"acme/spill.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	spillSyms, err := wsMultiSpill.Snapshot().WorkspaceSymbols("next_field")
	if err != nil || len(spillSyms) != 1 || spillSyms[0].FullName != "acme.app.M.next_field" {
		t.Fatalf("multi-KindError spilled unclosed `[` WorkspaceSymbols(next_field) = (%+v, %v), want acme.app.M.next_field", spillSyms, err)
	}
	spillInsideOff := strings.Index(string(multiKindErrorSpillSrc), "debug_redact") + 2
	if tag, ok := NextMessageFieldNumberInSource("acme/spill.proto", multiKindErrorSpillSrc, spillInsideOff); ok {
		t.Fatalf("false-positive NextMessageFieldNumberInSource=%d on `debug_redact = true` in second KindError", tag)
	}

	sameLineAfterSubSrc := []byte("edition = \"2024\";\npackage acme.app;\nexport message M {\n  string id = 1 [(\n  export message Sub { int32 a = 1; } int32 next_field = 0;\n}\n")
	sameLineZeroOff := strings.Index(string(sameLineAfterSubSrc), "= 0;") + 2
	if sugSameLine, ok := SuggestFieldNumberInSource("sameline_sub.proto", sameLineAfterSubSrc, sameLineZeroOff); !ok || !sugSameLine.NeedsQuickFix || sugSameLine.Number != 2 {
		t.Fatalf("SuggestFieldNumberInSource on same-line `int32 next_field = 0;` after recovered `Sub` = (%+v, %v), want Number=2", sugSameLine, ok)
	}

	blankBelowSubSrc := []byte("edition = \"2024\";\npackage acme.app;\nexport message M {\n  string id = 1 [(\n  export message Sub {\n    string s = 1 [(\n  }\n  \n}\n")
	blankInMOff := strings.LastIndex(string(blankBelowSubSrc), "  \n}") + 2
	if tag, ok := NextMessageFieldNumberInSource("blank_below_sub.proto", blankBelowSubSrc, blankInMOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource on blank line in M below recovered Sub = (%d, %v), want (2, true)", tag, ok)
	}

	directEnumNextSrc := "syntax = \"proto3\";\nenum Status {\n  ZERO = 0 [(\n  NEXT = \n}\n"
	wsDirectEnum, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{"de.proto": []byte(directEnumNextSrc)}),
		Files:    []string{"de.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	directEnumItems, err := wsDirectEnum.Snapshot().Completions("de.proto", strings.Index(directEnumNextSrc, "NEXT = ")+len("NEXT = "))
	if err != nil || len(directEnumItems) != 1 || directEnumItems[0].Label != "1" {
		t.Fatalf("Completions(NEXT = |) directly below `ZERO = 0 [(` = (%+v, %v), want [1]", directEnumItems, err)
	}

	chainedEnumSrc := "syntax = \"proto3\";\npackage acme.e;\nenum Status {\n  ZERO = 0 [(\n  FIRST = 1 [(\n  NEXT = 2;\n}\n"
	wsChainedEnum, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{"ce.proto": []byte(chainedEnumSrc)}),
		Files:    []string{"ce.proto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ceSyms, err := wsChainedEnum.Snapshot().WorkspaceSymbols("")
	if err != nil {
		t.Fatal(err)
	}
	var ceNames []string
	for _, s := range ceSyms {
		ceNames = append(ceNames, s.Name)
	}
	for _, wantEV := range []string{"ZERO", "FIRST", "NEXT"} {
		if !strings.Contains(strings.Join(ceNames, ","), wantEV) {
			t.Fatalf("chained unclosed `[` enum WorkspaceSymbols=%v missing %q", ceNames, wantEV)
		}
	}

	extendKwExtSrc := []byte("edition = \"2024\";\npackage acme.app;\nimport \"google/protobuf/descriptor.proto\";\nexport message extend {\n  extend google.protobuf.FieldOptions {\n    string bar = 50002;\n  }\n}\nexport message M {\n  string id = 1 [(\n    extend.bar\n  ) = \"v\"\n}\n")
	wsExtendKw, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"extkw.proto": extendKwExtSrc}),
		Files:                  []string{"extkw.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	extBarOff := strings.Index(string(extendKwExtSrc), ".bar") + 2
	extBarLoc, err := wsExtendKw.Snapshot().Locate("extkw.proto", extBarOff)
	if err != nil || extBarLoc.Symbol == nil || extBarLoc.Symbol.FullName != "acme.app.extend.bar" {
		t.Fatalf("Locate on 3-line `(\\n extend.bar\\n) = \"v\"` = (%+v, %v), want acme.app.extend.bar", extBarLoc, err)
	}
}

func TestUnclosedCompactOptionsContinuationsVsDeclarations(t *testing.T) {
	t.Parallel()

	optContinuations := []string{
		"deprecated = true",
		"json_name = \"id\"",
		"edition_defaults = {\n      edition: EDITION_2023,\n      value: \"x\"\n    }",
		"(acme.dep.audit_tag) = \"v\"",
		"(\n      acme.dep.message) = \"v\"",
		"(acme.dep.box) = {\n      option: 1,\n      message: \"ok\"\n    }",
		"(acme.dep.box) = {\n      sub <\n        edition: 1\n      >\n    }",
	}
	outerFollowDecls := []string{
		"int32 next_field = 0;",
		"repeated string items = 0;",
		"map<string, int32> counts = 0;",
		".acme.dep.Box boxed = 0;",
	}

	for _, optCont := range optContinuations {
		for _, followDecl := range outerFollowDecls {
			for _, withErrorStub := range []bool{false, true} {
				var b strings.Builder
				b.WriteString("edition = \"2024\";\npackage acme.app;\nexport message M {\n")
				if withErrorStub {
					b.WriteString("  string broken_stub\n")
				}
				b.WriteString("  string id = 1 [\n    ")
				optStart := b.Len() - 5 // `[`
				b.WriteString(optCont)
				optEnd := b.Len()
				b.WriteString("\n  ")
				b.WriteString(followDecl)
				b.WriteString("\n}\n")
				src := []byte(b.String())

				for off := optStart; off <= optEnd; off++ {
					if tag, ok := NextMessageFieldNumberInSource("prop.proto", src, off); ok {
						t.Fatalf("false-positive NextMessageFieldNumberInSource=%d at off=%d inside unclosed `[`:\n%s", tag, off, string(src))
					}
					if sug, ok := SuggestFieldNumberInSource("prop.proto", src, off); ok {
						t.Fatalf("false-positive SuggestFieldNumberInSource=%+v at off=%d inside unclosed `[`:\n%s", sug, off, string(src))
					}
				}
				zeroOff := strings.LastIndex(string(src), "= 0;") + 2
				sug, ok := SuggestFieldNumberInSource("prop.proto", src, zeroOff)
				if !ok || !sug.NeedsQuickFix || sug.Number != 2 {
					t.Fatalf("SuggestFieldNumberInSource on %q after %q (stub=%v) = (%+v, %v), want Number=2 NeedsQuickFix=true in:\n%s",
						followDecl, optCont, withErrorStub, sug, ok, string(src))
				}
			}
		}
	}
}

func TestSuggestFieldNumberUntaggedFieldSameLineVsCrossNewlineSemicolon(t *testing.T) {
	t.Parallel()

	// Same-line `string foo;` swallows `;` into the replacement span so applying the edit yields `string foo = 1;`.
	sameLineSrc := "edition = \"2024\";\npackage acme.app;\nexport message M {\n  string foo;\n}\n"
	sameFooEnd := strings.Index(sameLineSrc, "foo;") + len("foo")
	sameSemiEnd := sameFooEnd + 1
	sugSame, ok := SuggestFieldNumberInSource("same.proto", []byte(sameLineSrc), sameFooEnd)
	if !ok || !sugSame.NeedsQuickFix || sugSame.Number != 1 {
		t.Fatalf("SuggestFieldNumberInSource(same-line `string foo|;`) = (%+v, %v), want Number=1 NeedsQuickFix=true", sugSame, ok)
	}
	if sugSame.Edit.Span != (span.Span{Start: sameFooEnd, End: sameSemiEnd}) || sugSame.Edit.NewText != " = 1;" {
		t.Fatalf("same-line edit = %+v, want Span=[%d,%d] NewText=%q", sugSame.Edit, sameFooEnd, sameSemiEnd, " = 1;")
	}

	// Cross-newline `string foo\n  ;` must NOT swallow the next line's separate KindEmptyDecl `;`.
	crossLineSrc := "edition = \"2024\";\npackage acme.app;\nexport message M {\n  string foo\n  ;\n}\n"
	crossFooEnd := strings.Index(crossLineSrc, "foo\n") + len("foo")
	crossSemiOff := strings.Index(crossLineSrc, "  ;") + 2
	sugCross, ok := SuggestFieldNumberInSource("cross.proto", []byte(crossLineSrc), crossFooEnd)
	if !ok || !sugCross.NeedsQuickFix || sugCross.Number != 1 {
		t.Fatalf("SuggestFieldNumberInSource(cross-newline `string foo|\\n  ;`) = (%+v, %v), want Number=1 NeedsQuickFix=true", sugCross, ok)
	}
	if sugCross.Edit.Span != (span.Span{Start: crossFooEnd, End: crossFooEnd}) || sugCross.Edit.NewText != " = 1;" {
		t.Fatalf("cross-newline edit = %+v, want Span=[%d,%d] NewText=%q", sugCross.Edit, crossFooEnd, crossFooEnd, " = 1;")
	}
	spliced := crossLineSrc[:sugCross.Edit.Span.Start] + sugCross.Edit.NewText + crossLineSrc[sugCross.Edit.Span.End:]
	if !strings.Contains(spliced, "  string foo = 1;\n  ;\n") {
		t.Fatalf("spliced cross-newline edit deleted next line's KindEmptyDecl:\n%s", spliced)
	}
	if sugOnEmptyDecl, okEmpty := SuggestFieldNumberInSource("cross.proto", []byte(crossLineSrc), crossSemiOff); okEmpty {
		t.Fatalf("false-positive SuggestFieldNumberInSource=%+v on next line's standalone `;`", sugOnEmptyDecl)
	}
}

func TestTwoNodeIllegalBlocksAndQualifiedOrPre2024FieldControls(t *testing.T) {
	t.Parallel()

	// 1. Two-node illegal blocks across same-line `oneof { ... }`, multiline leading-indentation trivia cracks
	//    before `{` / `123 {` (`message`, `enum`, `extend`, `oneof`), and modifier-prefixed illegal blocks
	//    (`optional`, `repeated`, `required`, `export`, `local`) must suppress both NextMessageFieldNumberInSource
	//    and SuggestFieldNumberInSource across every byte from declaration start through closing `}`.
	for _, tc := range []struct {
		name      string
		src       string
		spanStart string
		spanEnd   string
	}{
		{
			name:      "same_line_unnamed_oneof_brace",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  oneof { int32 x = 2; }\n}\n",
			spanStart: "oneof {",
			spanEnd:   "2; }",
		},
		{
			name:      "multiline_unnamed_message_brace_trivia_crack",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  message\n    {\n    int32 x = 2;\n  }\n}\n",
			spanStart: "message\n",
			spanEnd:   "  }\n}",
		},
		{
			name:      "multiline_unnamed_message_int_brace_trivia_crack",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  message\n    123 { int32 x = 2; }\n}\n",
			spanStart: "message\n",
			spanEnd:   "2; }",
		},
		{
			name:      "multiline_unnamed_enum_brace_trivia_crack",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  enum\n    {\n    ZERO = 0;\n  }\n}\n",
			spanStart: "enum\n",
			spanEnd:   "  }\n}",
		},
		{
			name:      "multiline_unnamed_enum_int_brace_trivia_crack",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  enum\n    123 { ZERO = 0; }\n}\n",
			spanStart: "enum\n",
			spanEnd:   "0; }",
		},
		{
			name:      "multiline_unnamed_extend_brace_trivia_crack",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  extend\n    {\n    optional int32 x = 2;\n  }\n}\n",
			spanStart: "extend\n",
			spanEnd:   "  }\n}",
		},
		{
			name:      "multiline_unnamed_extend_int_brace_trivia_crack",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  extend\n    123 { optional int32 x = 2; }\n}\n",
			spanStart: "extend\n",
			spanEnd:   "2; }",
		},
		{
			name:      "multiline_unnamed_oneof_brace_trivia_crack",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  oneof\n    {\n    int32 x = 2;\n  }\n}\n",
			spanStart: "oneof\n",
			spanEnd:   "  }\n}",
		},
		{
			name:      "multiline_unnamed_oneof_int_brace_trivia_crack",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  oneof\n    123 { int32 x = 2; }\n}\n",
			spanStart: "oneof\n",
			spanEnd:   "2; }",
		},
		{
			name:      "optional_enum_header_and_pre_brace_gap",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  optional enum Inner   {\n    ZERO = 0;\n  }\n}\n",
			spanStart: "optional enum",
			spanEnd:   "  }\n}",
		},
		{
			name:      "optional_message_header_and_pre_brace_gap",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  optional message Sub   {\n    optional int32 x = 2;\n  }\n}\n",
			spanStart: "optional message",
			spanEnd:   "  }\n}",
		},
		{
			name:      "optional_service_header_and_pre_brace_gap",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  optional service Svc   {\n    rpc Call(Outer) returns (Outer);\n  }\n}\n",
			spanStart: "optional service",
			spanEnd:   "  }\n}",
		},
		{
			name:      "optional_newline_unnamed_service_header_and_gap",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  optional\n    service {\n    rpc Call(Outer) returns (Outer);\n  }\n}\n",
			spanStart: "optional\n",
			spanEnd:   "  }\n}",
		},
		{
			name:      "repeated_oneof_header_and_pre_brace_gap",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  repeated oneof u   {\n    int32 x = 2;\n  }\n}\n",
			spanStart: "repeated oneof",
			spanEnd:   "  }\n}",
		},
		{
			name:      "required_extend_header_and_pre_brace_gap",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  required extend Outer   {\n    optional int32 x = 2;\n  }\n}\n",
			spanStart: "required extend",
			spanEnd:   "  }\n}",
		},
		{
			name:      "ed2024_export_same_line_service_gap",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  export   service   Svc   {\n  }\n}\n",
			spanStart: "export   service",
			spanEnd:   "  }\n}",
		},
		{
			name:      "ed2024_export_newline_unnamed_service_gap",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  export\n    service {\n  }\n}\n",
			spanStart: "export\n",
			spanEnd:   "  }\n}",
		},
		{
			name:      "proto3_local_service_multiline_gap",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  local service\n    Svc {\n  }\n}\n",
			spanStart: "local service",
			spanEnd:   "  }\n}",
		},
		{
			name:      "ed2024_export_bare_brace_multiline_gap",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  export\n    {\n    int32 x = 2;\n  }\n}\n",
			spanStart: "export\n",
			spanEnd:   "  }\n}",
		},
		{
			name:      "ed2024_local_bare_brace_multiline_gap",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  local\n    {\n    int32 x = 2;\n  }\n}\n",
			spanStart: "local\n",
			spanEnd:   "  }\n}",
		},
		{
			name:      "ed2024_group_export_bare_brace_multiline_gap",
			src:       "edition = \"2024\";\nexport message Outer {\n  group Grp = 1 {\n    int32 a = 1;\n    export\n      {\n      int32 x = 2;\n    }\n  }\n}\n",
			spanStart: "export\n",
			spanEnd:   "    }\n  }",
		},
		{
			name:      "proto2_optional_bare_brace_multiline_gap",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  optional\n    {\n    optional int32 x = 2;\n  }\n}\n",
			spanStart: "optional\n",
			spanEnd:   "  }\n}",
		},
		{
			name:      "proto2_oneof_double_optional_bare_brace_multiline_gap",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  oneof u {\n    optional\n      optional {\n      optional int32 x = 2;\n    }\n  }\n}\n",
			spanStart: "optional\n",
			spanEnd:   "    }\n  }",
		},
		{
			name:      "proto3_oneof_double_optional_bare_brace_multiline_gap",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  oneof u {\n    optional\n      optional {\n      optional int32 x = 2;\n    }\n  }\n}\n",
			spanStart: "optional\n",
			spanEnd:   "    }\n  }",
		},
		{
			name:      "ed2024_export_same_line_optional_bare_brace_gap",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  export   optional   {\n    int32 x = 2;\n  }\n}\n",
			spanStart: "export   optional",
			spanEnd:   "  }\n}",
		},
		{
			name:      "proto2_oneof_repeated_newline_required_bare_brace_gap",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  oneof u {\n    repeated\n      required {\n      optional int32 x = 2;\n    }\n  }\n}\n",
			spanStart: "repeated\n",
			spanEnd:   "    }\n  }",
		},
		{
			name:      "unfinished_option_kw_newline_brace",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  option\n\n    { int32 x = 2; }\n}\n",
			spanStart: "option\n",
			spanEnd:   "2; }",
		},
		{
			name:      "unfinished_option_name_newline_brace",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  option (foo)\n\n    { int32 x = 2; }\n}\n",
			spanStart: "option (foo)",
			spanEnd:   "2; }",
		},
		{
			name:      "unfinished_option_eq_newline_brace",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  option (foo) =\n\n    { int32 x = 2; }\n}\n",
			spanStart: "option (foo) =",
			spanEnd:   "2; }",
		},
		{
			name:      "unfinished_option_minus_newline_str_brace",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  option (foo) = -\n\n    \"str\" { int32 x = 2; }\n}\n",
			spanStart: "option (foo) = -",
			spanEnd:   "2; }",
		},
		{
			name:      "same_line_option_value_then_brace",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  option deprecated = true   { int32 x = 2; }\n}\n",
			spanStart: "option deprecated",
			spanEnd:   "2; }",
		},
		{
			name:      "unfinished_reserved_kw_newline_brace",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  reserved\n\n    { int32 x = 2; }\n}\n",
			spanStart: "reserved\n",
			spanEnd:   "2; }",
		},
		{
			name:      "unfinished_reserved_comma_newline_brace",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  reserved 1,\n\n    { int32 x = 2; }\n}\n",
			spanStart: "reserved 1,",
			spanEnd:   "2; }",
		},
		{
			name:      "unfinished_reserved_to_newline_brace",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  reserved 1 to\n\n    { int32 x = 2; }\n}\n",
			spanStart: "reserved 1 to",
			spanEnd:   "2; }",
		},
		{
			name:      "same_line_reserved_then_brace",
			src:       "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  reserved 5   { int32 x = 2; }\n}\n",
			spanStart: "reserved 5",
			spanEnd:   "2; }",
		},
		{
			name:      "unfinished_extensions_kw_newline_brace",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  extensions\n\n    { optional int32 x = 2; }\n}\n",
			spanStart: "extensions\n",
			spanEnd:   "2; }",
		},
		{
			name:      "unfinished_extensions_comma_newline_brace",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  extensions 10,\n\n    { optional int32 x = 2; }\n}\n",
			spanStart: "extensions 10,",
			spanEnd:   "2; }",
		},
		{
			name:      "unfinished_extensions_to_newline_brace",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  extensions 10 to\n\n    { optional int32 x = 2; }\n}\n",
			spanStart: "extensions 10 to",
			spanEnd:   "2; }",
		},
		{
			name:      "same_line_extensions_then_brace",
			src:       "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  extensions 10 to 20   { optional int32 x = 2; }\n}\n",
			spanStart: "extensions 10 to 20",
			spanEnd:   "2; }",
		},
	} {
		startOff := strings.Index(tc.src, tc.spanStart)
		endIdx := strings.Index(tc.src, tc.spanEnd)
		if startOff < 0 || endIdx < 0 {
			t.Fatalf("%s: missing span anchors", tc.name)
		}
		endOff := endIdx + strings.IndexByte(tc.src[endIdx:], '}') + 1
		trIllegal := syntax.Parse([]byte(tc.src), syntax.Options{File: "illegal_blk.proto"})
		for off := startOff; off <= endOff; off++ {
			if !resolveCursorContainment(trIllegal, off).fieldSlotMsg.IsZero() {
				t.Fatalf("%s: non-zero resolveCursorContainment.fieldSlotMsg at off=%d (%q)",
					tc.name, off, tc.src[max(0, off-6):min(len(tc.src), off+6)])
			}
			if got, ok := NextMessageFieldNumberInSource("illegal_blk.proto", []byte(tc.src), off); ok {
				t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d at off=%d (%q)",
					tc.name, got, off, tc.src[max(0, off-6):min(len(tc.src), off+6)])
			}
			if sug, ok := SuggestFieldNumberInSource("illegal_blk.proto", []byte(tc.src), off); ok {
				t.Fatalf("%s: false-positive SuggestFieldNumberInSource=%+v at off=%d (%q)",
					tc.name, sug, off, tc.src[max(0, off-6):min(len(tc.src), off+6)])
			}
		}
	}

	// 2. Paired negative controls: Proto3 (and Edition 2024+ `oneof`) `local my_field\n  { bad }`,
	//    `export my_field\n  { bad }`, and qualified `service.Sub my_field\n  { bad }` /
	//    `optional enum.Sub my_field\n  { bad }` must allow both NextMessageFieldNumberInSource and
	//    SuggestFieldNumberInSource on `my_field|`.
	for _, tc := range []struct {
		name string
		src  string
	}{
		{
			name: "proto3_local_my_field_before_err_brace",
			src:  "syntax = \"proto3\";\nmessage local {}\nmessage Outer {\n  int32 a = 1;\n  local my_field\n  { bad }\n}\n",
		},
		{
			name: "proto3_export_my_field_before_err_brace",
			src:  "syntax = \"proto3\";\nmessage export {}\nmessage Outer {\n  int32 a = 1;\n  export my_field\n  { bad }\n}\n",
		},
		{
			name: "ed2024_oneof_local_my_field_before_err_brace",
			src:  "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  oneof u {\n    local my_field\n    { bad }\n  }\n}\n",
		},
		{
			name: "proto3_qualified_service_sub_my_field_before_err_brace",
			src:  "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  service.Sub my_field\n  { bad }\n}\n",
		},
		{
			name: "ed2024_qualified_service_sub_my_field_before_err_brace",
			src:  "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  service.Sub my_field\n  { bad }\n}\n",
		},
		{
			name: "proto2_optional_qualified_enum_sub_my_field_before_err_brace",
			src:  "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  optional enum.Sub my_field\n  { bad }\n}\n",
		},
	} {
		off := strings.Index(tc.src, "my_field") + len("my_field")
		if next, ok := NextMessageFieldNumberInSource("ctrl.proto", []byte(tc.src), off); !ok || next != 2 {
			t.Fatalf("%s: NextMessageFieldNumberInSource(my_field|) = (%d, %v), want (2, true)", tc.name, next, ok)
		}
		sug, ok := SuggestFieldNumberInSource("ctrl.proto", []byte(tc.src), off)
		if !ok || !sug.NeedsQuickFix || sug.Number != 2 || sug.Edit.NewText != " = 2;" {
			t.Fatalf("%s: SuggestFieldNumberInSource(my_field|) = (%+v, %v), want Number=2 NeedsQuickFix=true NewText=' = 2;'",
				tc.name, sug, ok)
		}
		badOff := strings.Index(tc.src, "{ bad }") + 2
		if nextBad, okBad := NextMessageFieldNumberInSource("ctrl.proto", []byte(tc.src), badOff); okBad {
			t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d inside `{ bad }`", tc.name, nextBad)
		}
		if sugBad, okBad := SuggestFieldNumberInSource("ctrl.proto", []byte(tc.src), badOff); okBad {
			t.Fatalf("%s: false-positive SuggestFieldNumberInSource=%+v inside `{ bad }`", tc.name, sugBad)
		}
	}

	// Bare pre-2024 / Edition 2024+ `oneof` type `local\n  { bad }` without field name keeps `local|`
	// in the field slot for NextMessageFieldNumberInSource, as does `optional\n  service.Sub\n  { bad }` at `optional|`.
	for _, tc := range []struct {
		name   string
		src    string
		anchor string
	}{
		{
			name:   "proto3_bare_local_type_before_err_brace",
			src:    "syntax = \"proto3\";\nmessage local {}\nmessage Outer {\n  int32 a = 1;\n  local\n  { bad }\n}\n",
			anchor: "  local\n",
		},
		{
			name:   "ed2024_oneof_bare_local_type_before_err_brace",
			src:    "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  oneof u {\n    local\n    { bad }\n  }\n}\n",
			anchor: "    local\n",
		},
		{
			name:   "proto2_optional_newline_qualified_service_sub_before_err_brace",
			src:    "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  optional\n    service.Sub\n    { bad }\n}\n",
			anchor: "  optional\n",
		},
		{
			name:   "proto2_optional_newline_int_err_brace",
			src:    "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  optional\n    123 { bad }\n}\n",
			anchor: "  optional\n",
		},
		{
			name:   "proto3_oneof_optional_newline_local_err_brace",
			src:    "syntax = \"proto3\";\nmessage local {}\nmessage Outer {\n  int32 a = 1;\n  oneof u {\n    optional\n      local { bad }\n  }\n}\n",
			anchor: "    optional\n",
		},
		{
			name:   "proto3_oneof_optional_newline_export_err_brace",
			src:    "syntax = \"proto3\";\nmessage export {}\nmessage Outer {\n  int32 a = 1;\n  oneof u {\n    optional\n      export { bad }\n  }\n}\n",
			anchor: "    optional\n",
		},
	} {
		off := strings.Index(tc.src, tc.anchor) + len(tc.anchor) - 1
		if next, ok := NextMessageFieldNumberInSource("bare_ctrl.proto", []byte(tc.src), off); !ok || next != 2 {
			t.Fatalf("%s: NextMessageFieldNumberInSource(%q) = (%d, %v), want (2, true)", tc.name, tc.anchor, next, ok)
		}
	}

	// 3. Blank line between a semicolon-omitted completed declaration (`option`, `reserved`,
	//    `extensions`, or a field declaration with `=` whose user-defined type is a keyword like
	//    `message`) and a later `123 { bad }` error node must NOT fuse across the blank line.
	for _, tc := range []struct {
		name      string
		src       string
		wantNext  int32
		checkDecl string
	}{
		{
			name:      "field_with_message_type_and_eq_before_blank_and_err_brace",
			src:       "syntax = \"proto2\";\nmessage message {}\nmessage Outer {\n  optional message m = 1\n  \n  123 { bad }\n}\n",
			wantNext:  2,
			checkDecl: "optional message",
		},
		{
			name:     "option_bool_no_semi_before_blank_and_err_brace",
			src:      "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  option deprecated = true\n  \n  123 { bad }\n}\n",
			wantNext: 2,
		},
		{
			name:     "option_negative_num_no_semi_before_blank_and_err_brace",
			src:      "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  option (foo) = -1\n  \n  123 { bad }\n}\n",
			wantNext: 2,
		},
		{
			name:     "option_msg_literal_no_semi_before_blank_and_err_brace",
			src:      "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  option (foo) = { count: 1 }\n  \n  123 { bad }\n}\n",
			wantNext: 2,
		},
		{
			name:     "option_closed_angle_no_semi_before_blank_and_err_brace",
			src:      "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  option (foo) = < count: 1 >\n  \n  123 { bad }\n}\n",
			wantNext: 2,
		},
		{
			name:     "reserved_range_no_semi_before_blank_and_err_brace",
			src:      "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  reserved 2 to 5\n  \n  123 { bad }\n}\n",
			wantNext: 6,
		},
		{
			name:     "reserved_ident_no_semi_before_blank_and_err_brace",
			src:      "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  reserved old_field\n  \n  123 { bad }\n}\n",
			wantNext: 2,
		},
		{
			name:     "extensions_range_no_semi_before_blank_and_err_brace",
			src:      "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  extensions 10 to 20\n  \n  123 { bad }\n}\n",
			wantNext: 2,
		},
		{
			name:     "extensions_compact_opts_no_semi_before_blank_and_err_brace",
			src:      "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  extensions 10 to max [verification = UNVERIFIED]\n  \n  123 { bad }\n}\n",
			wantNext: 2,
		},
	} {
		blankOff := strings.Index(tc.src, "\n  \n  123") + len("\n  ")
		if next, ok := NextMessageFieldNumberInSource("blank_ctrl.proto", []byte(tc.src), blankOff); !ok || next != tc.wantNext {
			t.Fatalf("%s: NextMessageFieldNumberInSource(blank line) = (%d, %v), want (%d, true)", tc.name, next, ok, tc.wantNext)
		}
		if tc.checkDecl != "" {
			declOff := strings.Index(tc.src, tc.checkDecl) + len("optional ")
			if next, ok := NextMessageFieldNumberInSource("blank_ctrl.proto", []byte(tc.src), declOff); !ok || next != tc.wantNext {
				t.Fatalf("%s: NextMessageFieldNumberInSource(field decl) = (%d, %v), want (%d, true)", tc.name, next, ok, tc.wantNext)
			}
		}
		errOff := strings.Index(tc.src, "123 { bad }") + 2
		if next, ok := NextMessageFieldNumberInSource("blank_ctrl.proto", []byte(tc.src), errOff); ok {
			t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d on `123 { bad }`", tc.name, next)
		}
	}

	// 4. Nested `extend Target { ... }|` inside `message` or `group`, plus angle-bracket options with
	//    keyword-named fields (`string:`, `option:`), comma-free `{ count: 1 }\n  items: 2`, and trailing `mes\n}`,
	//    must suppress NextMessageFieldNumberInSource and SuggestFieldNumberInSource through their closing token.
	for _, tc := range []struct {
		name      string
		src       string
		spanStart string
		spanEnd   string
		wantAfter int32
	}{
		{
			name:      "nested_extend_closing_brace_inside_message",
			src:       "syntax = \"proto2\";\nmessage Target { extensions 100 to 199; }\nmessage Outer {\n  optional int32 a = 1;\n  extend Target { optional int32 ext = 100; }\n  \n}\n",
			spanStart: "extend Target",
			spanEnd:   "100; }",
			wantAfter: 2,
		},
		{
			name:      "nested_extend_closing_brace_inside_group",
			src:       "syntax = \"proto2\";\nmessage Target { extensions 100 to 199; }\nmessage Outer {\n  optional group G = 1 {\n    optional int32 a = 4;\n    extend Target { optional int32 ext = 100; }\n    \n  }\n}\n",
			spanStart: "extend Target",
			spanEnd:   "100; }",
			wantAfter: 5,
		},
		{
			name:      "angle_option_with_keyword_colon_fields",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  option (foo) = <\n    string: \"hello\"\n    option: 1\n    message: \"x\"\n    reserved: 1\n  >\n  \n}\n",
			spanStart: "option (foo)",
			spanEnd:   "  >",
			wantAfter: 2,
		},
		{
			name:      "angle_option_nested_brace_without_comma_then_items",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  option (foo) = <\n    sub: { count: 1 }\n    items: 2\n  >\n  \n}\n",
			spanStart: "option (foo)",
			spanEnd:   "  >",
			wantAfter: 2,
		},
		{
			name:      "angle_option_nested_brace_then_mes_stub_and_close_semi",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  option (foo) = <\n    sub: { count: 1 }\n    mes\n  >;\n  \n}\n",
			spanStart: "option (foo)",
			spanEnd:   "  >;",
			wantAfter: 2,
		},
		{
			name:      "angle_option_nested_brace_then_mes_and_count_and_lookalikes",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  option (foo) = <\n    sub: { count: 1 }\n    mes\n    count: 2\n    map < count: 1 >\n    optional\n    count: 3\n    export\n    message: \"hi\"\n  >;\n  \n}\n",
			spanStart: "option (foo)",
			spanEnd:   "  >;",
			wantAfter: 2,
		},
		{
			name:      "angle_option_semicolon_separators_with_keywords_and_mes_stub",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  option (foo) = <\n    count: 1;\n    option: 2;\n    reserved: 3;\n    enum: 4;\n    mes\n  >;\n  \n}\n",
			spanStart: "option (foo)",
			spanEnd:   "  >;",
			wantAfter: 2,
		},
		{
			name:      "angle_option_nested_with_semicolon_separators",
			src:       "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  option (foo) = < inner: < count: 1; items: 2 > >;\n  \n}\n",
			spanStart: "option (foo)",
			spanEnd:   "> >;",
			wantAfter: 2,
		},
	} {
		startOff := strings.Index(tc.src, tc.spanStart)
		rawEnd := strings.Index(tc.src, tc.spanEnd) + len(tc.spanEnd)
		endOff := rawEnd
		if strings.HasSuffix(tc.spanEnd, ";") {
			endOff--
		}
		for off := startOff; off <= endOff; off++ {
			if next, ok := NextMessageFieldNumberInSource("ext_angle.proto", []byte(tc.src), off); ok {
				t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d at off=%d (%q)",
					tc.name, next, off, tc.src[max(0, off-6):min(len(tc.src), off+4)])
			}
			if sug, ok := SuggestFieldNumberInSource("ext_angle.proto", []byte(tc.src), off); ok {
				t.Fatalf("%s: false-positive SuggestFieldNumberInSource=%+v at off=%d", tc.name, sug, off)
			}
		}
		afterBlank := rawEnd + len("\n  ")
		if next, ok := NextMessageFieldNumberInSource("ext_angle.proto", []byte(tc.src), afterBlank); !ok || next != tc.wantAfter {
			t.Fatalf("%s: NextMessageFieldNumberInSource(after block) = (%d, %v), want (%d, true)", tc.name, next, ok, tc.wantAfter)
		}
	}

	// Unclosed `option (foo) = <` with semicolon field separators suppresses field numbers through its trailing blank line.
	unclosedSemiAngleSrc := "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  option (foo) = <\n    count: 1;\n    items: 2\n    \n}\n"
	unclosedSemiStart := strings.Index(unclosedSemiAngleSrc, "option (foo)")
	unclosedSemiEnd := strings.Index(unclosedSemiAngleSrc, "\n}\n")
	for off := unclosedSemiStart; off <= unclosedSemiEnd; off++ {
		if next, ok := NextMessageFieldNumberInSource("unclosed_semi_angle.proto", []byte(unclosedSemiAngleSrc), off); ok {
			t.Fatalf("unclosed angle with semicolon: false-positive NextMessageFieldNumberInSource=%d at off=%d", next, off)
		}
		if sug, ok := SuggestFieldNumberInSource("unclosed_semi_angle.proto", []byte(unclosedSemiAngleSrc), off); ok {
			t.Fatalf("unclosed angle with semicolon: false-positive SuggestFieldNumberInSource=%+v at off=%d", sug, off)
		}
	}

	// 5. Blank lines (`"    |\n"`, `"\n"`) and 0 blank lines (`""`) above `int32 b = 2` under incomplete
	//    headers and unclosed `<` / `[` options suppress NextMessageFieldNumberInSource on any blank line
	//    while preserving the next tag on every column of `b`'s line (including column 0, indented and unindented).
	for _, hdr := range []string{
		"  export service Svc",
		"  export service Svc { }",
		"  message Sub",
		"  enum E",
		"  oneof u",
		"  extend Outer",
		"  option (foo) = <\n    sub: { count: 1 }",
		"  option (foo) = <\n    count: 1;\n    items: 2",
		"  option (foo) = <\n    count: 1;",
		"  string id = 1 [",
		"  string id = 4 [\n    (foo) = 1,\n    json_",
	} {
		wantTag := int32(3)
		if strings.Contains(hdr, "= 4") {
			wantTag = 5
		}
		isClosedBeforeBlank := hdr == "  export service Svc { }" || hdr == "  option (foo) = <\n    count: 1;"
		for _, blankLine := range []string{"", "    \n", "\n"} {
			for _, bIndent := range []string{"  ", ""} {
				bLine := bIndent + "int32 b = 2;"
				src := fmt.Sprintf("edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n%s\n%s%s\n}\n", hdr, blankLine, bLine)
				bLineStart := strings.Index(src, bLine+"\n}\n")
				if len(blankLine) > 0 {
					blankOff := bLineStart - 1
					if isClosedBeforeBlank {
						if next, ok := NextMessageFieldNumberInSource("blank_above_b.proto", []byte(src), blankOff); !ok || next != wantTag {
							t.Fatalf("NextMessageFieldNumberInSource(blank=%q after closed %q) = (%d, %v), want (%d, true)",
								blankLine, hdr, next, ok, wantTag)
						}
					} else {
						if next, ok := NextMessageFieldNumberInSource("blank_above_b.proto", []byte(src), blankOff); ok {
							t.Fatalf("false-positive NextMessageFieldNumberInSource=%d on blank=%q under %q", next, blankLine, hdr)
						}
					}
				}
				for col := 0; col <= len(bIndent); col++ {
					bOff := bLineStart + col
					if next, ok := NextMessageFieldNumberInSource("blank_above_b.proto", []byte(src), bOff); !ok || next != wantTag {
						t.Fatalf("NextMessageFieldNumberInSource(blank=%q, indent=%q, col=%d after %q) = (%d, %v), want (%d, true)",
							blankLine, bIndent, col, hdr, next, ok, wantTag)
					}
				}
			}
		}
	}
}
