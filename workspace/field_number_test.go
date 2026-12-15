package workspace

import (
	"fmt"
	"strings"
	"testing"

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

	rapid.Check(t, func(rt *rapid.T) {
		isEd2024 := rapid.Bool().Draw(rt, "is_ed2024")
		hdr := "syntax = \"proto2\";\n"
		if isEd2024 {
			hdr = "edition = \"2024\";\n"
		}
		stmt := rapid.SampledFrom(nonFieldContinuations).Draw(rt, "stmt")
		if isEd2024 && rapid.Bool().Draw(rt, "vis_stmt") {
			stmt = rapid.SampledFrom([]string{"export", "export ", "local", "local "}).Draw(rt, "vis")
		}
		trail := rapid.SampledFrom(trailings).Draw(rt, "trail")
		closed := rapid.Bool().Draw(rt, "closed")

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
					rt.Fatalf("expected (2, true) on bare oneof prefix at off=%d in:\n%s\ngot (%d, %v)", off, string(src), got, ok)
				}
				continue
			}
			if got, ok := NextMessageFieldNumberInSource("m.proto", src, off); ok {
				rt.Fatalf("oscillation / false-positive NextMessageFieldNumberInSource=%d at off=%d (stmt=%q trail=%q) in:\n%s",
					got, off, stmt, trail, string(src))
			}
		}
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
			name:        "negative_group_tag",
			src:         "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp = -4 {\n    optional int32 inner = 1;\n  }\n}\n",
			probe:       "group Grp = -4",
			wantNext:    2,
			wantPatched: "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp = 2 {\n    optional int32 inner = 1;\n  }\n}\n",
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
			name:        "multiline_proto2_group_equals_newline_negative_tag",
			src:         "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp =\n    -4 {\n    optional int32 inner = 1;\n  }\n}\n",
			probe:       "group Grp =",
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
}
