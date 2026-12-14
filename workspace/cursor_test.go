package workspace

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/proto"
	"pgregory.net/rapid"
)

func TestCursorContainmentSlotsAndVisibilityRapid(t *testing.T) {
	t.Parallel()

	headers := []string{
		"",
		"syntax = \"proto2\";\n",
		"syntax = \"proto3\";\n",
		"edition = \"2023\";\n",
		"edition = \"2024\";\n",
		"edition = \"2026\";\n",
	}
	pkgs := []string{
		"",
		"package acme.v1;\n",
	}
	stubs := []string{
		"",
		"option",
		"option ",
		"option deprecated ",
		"option 1",
		"import",
		"import ",
		"import public ",
		"import xyz",
		"import 1",
		"extend",
		"extend ",
		"extend Target ",
		"extend 1",
		"export",
		"export ",
		"local",
		"local ",
		"local fld",
		"map<",
		"map<string ",
		"map<1",
		"rpc Call(stream",
		"rpc Call(stream ",
		"rpc Call(Target ",
		"rpc Call(1",
		"repeated string\n  oneof choice {\n    string y\n    int32 x = 2;\n  }",
		"optional\n  oneof choice {\n    int32 x = 2;\n  }",
		"Target.\n  oneof choice {\n    int32 x = 2;\n  }",
		"optional\n  message Nested {\n    int32 x = 2;\n  }",
		"repeated string\n  export message Nested {\n    int32 x = 2;\n  }",
	}

	rapid.Check(t, func(rt *rapid.T) {
		hdr := rapid.SampledFrom(headers).Draw(rt, "hdr")
		pkg := rapid.SampledFrom(pkgs).Draw(rt, "pkg")
		container := rapid.IntRange(0, 7).Draw(rt, "container")
		unclosed := rapid.Bool().Draw(rt, "unclosed")
		stub := rapid.SampledFrom(stubs).Draw(rt, "stub")

		var b strings.Builder
		b.WriteString(hdr)
		b.WriteString(pkg)
		b.WriteString("message Target {\n  optional int32 id = 1;\n}\n")

		closeTail := "}\n"
		if unclosed {
			closeTail = ""
		}

		var stubIdx int
		switch container {
		case 0: // top-level file
			stubIdx = b.Len()
			b.WriteString(stub)
			b.WriteByte('\n')
		case 1: // message body
			b.WriteString("message Box {\n  ")
			stubIdx = b.Len()
			b.WriteString(stub)
			b.WriteByte('\n')
			b.WriteString(closeTail)
		case 2: // proto2 group body
			b.WriteString("message Box {\n  optional group Grp = 1 {\n    ")
			stubIdx = b.Len()
			b.WriteString(stub)
			b.WriteByte('\n')
			if !unclosed {
				b.WriteString("  }\n}\n")
			}
		case 3: // oneof body
			b.WriteString("message Box {\n  oneof choice {\n    ")
			stubIdx = b.Len()
			b.WriteString(stub)
			b.WriteByte('\n')
			if !unclosed {
				b.WriteString("  }\n}\n")
			}
		case 4: // extend body
			b.WriteString("extend Target {\n  ")
			stubIdx = b.Len()
			b.WriteString(stub)
			b.WriteByte('\n')
			b.WriteString(closeTail)
		case 5: // enum body
			b.WriteString("enum Kind {\n  KIND_ZERO = 0;\n  ")
			stubIdx = b.Len()
			b.WriteString(stub)
			b.WriteByte('\n')
			b.WriteString(closeTail)
		case 6: // service body
			b.WriteString("service Api {\n  ")
			stubIdx = b.Len()
			b.WriteString(stub)
			b.WriteByte('\n')
			b.WriteString(closeTail)
		case 7: // rpc method body
			b.WriteString("service Api {\n  rpc Ping(Target) returns (Target) {\n    ")
			stubIdx = b.Len()
			b.WriteString(stub)
			b.WriteByte('\n')
			if !unclosed {
				b.WriteString("  }\n}\n")
			}
		}

		src := []byte(b.String())
		tree := syntax.Parse(src, syntax.Options{File: "rapid.proto"})
		ws, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"rapid.proto": src, "other.proto": []byte("syntax = \"proto3\";\npackage acme.v1;\nmessage Remote {}\n")}),
			Files:                  []string{"rapid.proto", "other.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatalf("New: %v", err)
		}
		snap := ws.Snapshot()

		// Check cursorContext invariants across a dense sample plus every offset in the stub window.
		var offsets []int
		for off := max(0, stubIdx-2); off <= min(len(src), stubIdx+len(stub)+2); off++ {
			offsets = append(offsets, off)
		}
		for range 8 {
			offsets = append(offsets, rapid.IntRange(0, len(src)).Draw(rt, "extra_off"))
		}

		// Compute independent ground-truth containment for any `{ ... }` block inside `stub`.
		atLeast2024 := hdr == "edition = \"2024\";\n" || hdr == "edition = \"2026\";\n"
		hasStubBrace := strings.Contains(stub, "{")
		stubLBrace := -1
		stubRBrace := -1
		if hasStubBrace {
			stubLBrace = stubIdx + strings.Index(stub, "{") + 1
			stubRBrace = stubIdx + strings.LastIndex(stub, "}")
		}
		expectedContainerKind := [8]cst.NodeKind{
			cst.KindFile,
			cst.KindMessageDecl,
			cst.KindGroupDecl,
			cst.KindOneofDecl,
			cst.KindExtendDecl,
			cst.KindEnumDecl,
			cst.KindServiceDecl,
			cst.KindMethodDecl,
		}[container]
		baseScope := ""
		if pkg != "" {
			baseScope = "acme.v1"
		}
		if container == 1 || container == 3 {
			if baseScope != "" {
				baseScope += ".Box"
			} else {
				baseScope = "Box"
			}
		} else if container == 2 {
			if baseScope != "" {
				baseScope += ".Box.Grp"
			} else {
				baseScope = "Box.Grp"
			}
		}

		for _, off := range offsets {
			ctx := analyzeCursor(tree, off)
			for _, ct := range ctx.completedToks {
				if ct.Kind() == token.KindSymbol {
					if ct.Span().End > off {
						rt.Fatalf("completed symbol token %q (%+v) ends past off=%d", ct.Text(), ct.Span(), off)
					}
				} else if ct.Span().End >= off {
					rt.Fatalf("completed non-symbol token %q (%+v) not strictly before off=%d", ct.Text(), ct.Span(), off)
				}
			}
			if ctx.hasActiveTok {
				if !(ctx.activeTok.Span().Start < off && off <= ctx.activeTok.Span().End) {
					rt.Fatalf("activeTok %q (%+v) does not straddle/end at off=%d", ctx.activeTok.Text(), ctx.activeTok.Span(), off)
				}
				if len(ctx.stmtToks) != len(ctx.completedToks)+1 {
					rt.Fatalf("len(stmtToks)=%d != len(completedToks)+1=%d", len(ctx.stmtToks), len(ctx.completedToks)+1)
				}
			} else if len(ctx.stmtToks) != len(ctx.completedToks) {
				rt.Fatalf("len(stmtToks)=%d != len(completedToks)=%d", len(ctx.stmtToks), len(ctx.completedToks))
			}

			// Independent (non-tautological) containment, lexicalScope, and allowsVisibility verification!
			if hasStubBrace && off >= stubLBrace && off <= stubRBrace {
				wantStubKind := cst.KindError
				wantStubScope := baseScope
				switch {
				case strings.Contains(stub, "oneof choice"):
					if container == 1 || container == 2 {
						wantStubKind = cst.KindOneofDecl
					}
				case strings.Contains(stub, "export message Nested"):
					if atLeast2024 && (container == 0 || container == 1 || container == 2) {
						wantStubKind = cst.KindMessageDecl
						if wantStubScope != "" {
							wantStubScope += ".Nested"
						} else {
							wantStubScope = "Nested"
						}
					}
				case strings.Contains(stub, "message Nested"):
					if container == 0 || container == 1 || container == 2 {
						wantStubKind = cst.KindMessageDecl
						if wantStubScope != "" {
							wantStubScope += ".Nested"
						} else {
							wantStubScope = "Nested"
						}
					}
				}
				if ctx.blockKind != wantStubKind {
					rt.Fatalf("inside stub block (%q in container=%d hdr=%q) at off=%d: blockKind=%v, want %v\nsrc:\n%s",
						stub, container, hdr, off, ctx.blockKind, wantStubKind, string(src))
				}
				if string(ctx.lexicalScope) != wantStubScope {
					rt.Fatalf("inside stub block (%q in container=%d hdr=%q) at off=%d: lexicalScope=%q, want %q",
						stub, container, hdr, off, ctx.lexicalScope, wantStubScope)
				}
				wantStubVis := atLeast2024 && (wantStubKind == cst.KindFile || wantStubKind == cst.KindMessageDecl || wantStubKind == cst.KindGroupDecl)
				if ctx.allowsVisibility != wantStubVis {
					rt.Fatalf("allowsVisibility=%v, want %v", ctx.allowsVisibility, wantStubVis)
				}
			} else if off >= stubIdx && off <= stubIdx+len(stub) && !hasStubBrace {
				if ctx.blockKind != expectedContainerKind {
					rt.Fatalf("in container=%d stub=%q at off=%d: blockKind=%v, want %v",
						container, stub, off, ctx.blockKind, expectedContainerKind)
				}
				wantBaseVis := atLeast2024 && (expectedContainerKind == cst.KindFile || expectedContainerKind == cst.KindMessageDecl || expectedContainerKind == cst.KindGroupDecl)
				if ctx.allowsVisibility != wantBaseVis {
					rt.Fatalf("allowsVisibility=%v, want %v", ctx.allowsVisibility, wantBaseVis)
				}
			}

			items, cErr := snap.Completions("rapid.proto", off)
			if cErr != nil {
				rt.Fatalf("Completions(%d): %v", off, cErr)
			}
			if ctx.blockKind == cst.KindError && len(items) != 0 {
				rt.Fatalf("Completions inside illegal cst.KindError block must be empty at off=%d, got %+v\nsrc:\n%s",
					off, items, string(src))
			}
			for _, it := range items {
				if it.ReplaceSpan.Start < 0 || it.ReplaceSpan.End < it.ReplaceSpan.Start || it.ReplaceSpan.End > len(src) {
					rt.Fatalf("invalid ReplaceSpan %+v at off=%d (len=%d)", it.ReplaceSpan, off, len(src))
				}
				if off < it.ReplaceSpan.Start || off > it.ReplaceSpan.End {
					rt.Fatalf("ReplaceSpan %+v does not contain off=%d for item %+v", it.ReplaceSpan, off, it)
				}
				if (it.Kind == CompletionKeyword) != (it.KeywordRole != KeywordNone) {
					rt.Fatalf("KeywordRole invariant violated on %+v at off=%d", it, off)
				}
				if ctx.hasActiveTok && ctx.activeTok.Kind() == token.KindIdent &&
					(it.ReplaceSpan.Start > ctx.activeTok.Span().Start || it.ReplaceSpan.End < ctx.activeTok.Span().End) {
					rt.Fatalf("active-ident truncated ReplaceSpan %+v on active ident %q (%+v) at off=%d for item %+v\nsrc:\n%s",
						it.ReplaceSpan, ctx.activeTok.Text(), ctx.activeTok.Span(), off, it, string(src))
				}
				if !ctx.allowsVisibility && (it.KeywordRole == KeywordVisibilityDeclaration || it.KeywordRole == KeywordDeclaration) {
					rt.Fatalf("visibility declaration role %v leaked when allowsVisibility=false (mode=%v block=%v) at off=%d",
						it.KeywordRole, tree.Mode(), ctx.blockKind, off)
				}
				if !ctx.allowsVisibility && it.Kind == CompletionKeyword && (it.Label == "export" || it.Label == "local") {
					rt.Fatalf("visibility keyword %q leaked when allowsVisibility=false (mode=%v block=%v) at off=%d",
						it.Label, tree.Mode(), ctx.blockKind, off)
				}
			}
		}
	})
}

func TestCompletionsMidKeywordPostArgumentVisibilityAndCompactOptionIsolation(t *testing.T) {
	t.Parallel()

	depProto := []byte(`edition = "2024";
package remote.v1;
import "google/protobuf/descriptor.proto";

export message Payload {
  string id = 1;
}

extend google.protobuf.FieldOptions {
  int32 field_weight = 50003;
}
`)

	newSnap := func(appSrc string) *Snapshot {
		t.Helper()
		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"remote/v1/opts.proto": depProto,
				"app.proto":            []byte(appSrc),
			}),
			Files:                  []string{"app.proto"},
			ReadOnlyFiles:          []string{"remote/v1/opts.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return ws.Snapshot()
	}

	hasLabel := func(items []CompletionItem, label string) (CompletionItem, bool) {
		for _, it := range items {
			if it.Label == label {
				return it, true
			}
		}
		return CompletionItem{}, false
	}

	// 1. Mid-keyword and right-edge cursors before trailing whitespace (`op|tion`, `option|`, `im|port`, `import|`, `ex|tend`, `extend|`, `rpc Call(str|eam`, `rpc Call(stream|`).
	for _, kw := range []string{"option", "import", "extend"} {
		src := "edition = \"2024\";\n" + kw + "\n"
		snap := newSnap(src)
		base := strings.Index(src, "\n"+kw+"\n") + 1
		for _, off := range []int{base + 2, base + len(kw)} {
			items, err := snap.Completions("app.proto", off)
			if err != nil {
				t.Fatalf("top-level %s at off=%d: %v", kw, off, err)
			}
			it, ok := hasLabel(items, kw)
			if !ok || it.Kind != CompletionKeyword || it.KeywordRole != KeywordTopLevel {
				t.Fatalf("top-level %s at off=%d: expected KeywordTopLevel %q, got %+v", kw, off, kw, items)
			}
			if it.ReplaceSpan != (span.Span{Start: base, End: base + len(kw)}) {
				t.Fatalf("top-level %s at off=%d: ReplaceSpan=%+v, want [%d,%d)", kw, off, it.ReplaceSpan, base, base+len(kw))
			}
			for _, other := range items {
				if other.Kind != CompletionKeyword {
					t.Fatalf("top-level %s at off=%d: leaked non-keyword completion %+v before trailing whitespace", kw, off, other)
				}
			}
		}
	}
	for _, kw := range []string{"option", "extend"} {
		src := "edition = \"2024\";\nmessage Box {\n  " + kw + "\n}\n"
		snap := newSnap(src)
		base := strings.Index(src, "  "+kw+"\n") + 2
		for _, off := range []int{base + 2, base + len(kw)} {
			items, err := snap.Completions("app.proto", off)
			if err != nil {
				t.Fatalf("message %s at off=%d: %v", kw, off, err)
			}
			it, ok := hasLabel(items, kw)
			if !ok || it.Kind != CompletionKeyword || it.KeywordRole != KeywordMessageMember {
				t.Fatalf("message %s at off=%d: expected KeywordMessageMember %q, got %+v", kw, off, kw, items)
			}
			if it.ReplaceSpan != (span.Span{Start: base, End: base + len(kw)}) {
				t.Fatalf("message %s at off=%d: ReplaceSpan=%+v, want [%d,%d)", kw, off, it.ReplaceSpan, base, base+len(kw))
			}
			for _, other := range items {
				if other.ReplaceSpan != (span.Span{Start: base, End: base + len(kw)}) {
					t.Fatalf("message %s at off=%d: item %+v ReplaceSpan=%+v != [%d,%d)", kw, off, other, other.ReplaceSpan, base, base+len(kw))
				}
			}
		}
	}
	{
		src := "edition = \"2024\";\nmessage stream_req {}\nservice S {\n  rpc Call(stream\n}\n"
		snap := newSnap(src)
		// `rpc Call(str|eam` and `rpc Call(stream|` keep `stream` in the active prefix slot (matching both `stream` modifier and `stream_req` message with full-token ReplaceSpan).
		rpcStreamStart := strings.Index(src, "rpc Call(stream") + len("rpc Call(")
		for _, off := range []int{rpcStreamStart + 3, rpcStreamStart + len("stream")} {
			items, err := snap.Completions("app.proto", off)
			if err != nil {
				t.Fatalf("rpc stream at off=%d: %v", off, err)
			}
			stIt, okMod := hasLabel(items, "stream")
			msgIt, okMsg := hasLabel(items, "stream_req")
			wantSpan := span.Span{Start: rpcStreamStart, End: rpcStreamStart + len("stream")}
			if !okMod || stIt.KeywordRole != KeywordStreamModifier || stIt.ReplaceSpan != wantSpan {
				t.Fatalf("rpc stream modifier at off=%d = %+v (ok=%v), want ReplaceSpan=%+v", off, stIt, okMod, wantSpan)
			}
			if !okMsg || msgIt.Kind != CompletionMessageType || msgIt.ReplaceSpan != wantSpan {
				t.Fatalf("rpc stream_req type at off=%d = %+v (ok=%v), want ReplaceSpan=%+v", off, msgIt, okMsg, wantSpan)
			}
		}
	}

	// 2. Post-argument / invalid token rejection across `import`, `extend`, `option`, `map`, and `rpc`.
	for _, tc := range []struct {
		name  string
		src   string
		after string
	}{
		{"import_int", "syntax = \"proto3\";\nimport 1", "import 1"},
		{"import_invalid_ident", "syntax = \"proto3\";\nimport xyz", "import xyz"},
		{"import_invalid_ident_space", "syntax = \"proto3\";\nimport xyz ", "import xyz "},
		{"import_after_closed_quote", "syntax = \"proto3\";\nimport \"remote/v1/opts.proto\" ", "import \"remote/v1/opts.proto\" "},
		{"extend_after_target_space", "syntax = \"proto3\";\nmessage Foo {}\nextend Foo ", "extend Foo "},
		{"extend_after_int", "syntax = \"proto3\";\nextend 1", "extend 1"},
		{"rpc_after_req_space", "syntax = \"proto3\";\nmessage Req {}\nservice S {\n  rpc Call(Req \n}\n", "rpc Call(Req "},
		{"rpc_after_stream_req_space", "syntax = \"proto3\";\nmessage Req {}\nservice S {\n  rpc Call(stream Req \n}\n", "rpc Call(stream Req "},
		{"rpc_after_int", "syntax = \"proto3\";\nservice S {\n  rpc Call(1\n}\n", "rpc Call(1"},
		{"map_key_after_space", "syntax = \"proto3\";\nmessage M {\n  map<string \n}\n", "map<string "},
		{"map_key_after_int", "syntax = \"proto3\";\nmessage M {\n  map<1\n}\n", "map<1"},
		{"option_name_after_space", "syntax = \"proto3\";\noption deprecated ", "option deprecated "},
		{"option_name_after_int", "syntax = \"proto3\";\noption 1", "option 1"},
		{"option_paren_after_int", "syntax = \"proto3\";\noption (1", "option (1"},
		{"option_value_after_int", "syntax = \"proto3\";\noption deprecated = 1", "option deprecated = 1"},
		{"option_value_after_bool_space", "syntax = \"proto3\";\noption deprecated = true ", "option deprecated = true "},
	} {
		snap := newSnap(tc.src)
		off := strings.Index(tc.src, tc.after) + len(tc.after)
		items, err := snap.Completions("app.proto", off)
		if err != nil || len(items) != 0 {
			t.Fatalf("%s: Completions = (%+v, %v), want empty", tc.name, items, err)
		}
	}

	// 3. Edition 2024+ visibility gating (`export`/`local` allowed ONLY in Edition 2024+ `KindFile`/`KindMessageDecl`/`KindGroupDecl`).
	for _, hdr := range []string{"syntax = \"proto2\";\n", "syntax = \"proto3\";\n", "edition = \"2023\";\n"} {
		// Pre-2024 user-defined `message local {}`: `loc|` offers `local` as a message type (not keyword),
		// and `local |` / `local m|` is past type position (zero completions, never `KeywordVisibilityDeclaration`).
		preSrc := fmt.Sprintf("%smessage local {}\nmessage Box {\n  loc\n}\n", hdr)
		snapPre := newSnap(preSrc)
		locOff := strings.Index(preSrc, "  loc") + len("  loc")
		locItems, err := snapPre.Completions("app.proto", locOff)
		if err != nil {
			t.Fatalf("%s locItems: %v", hdr, err)
		}
		if it, ok := hasLabel(locItems, "local"); !ok || it.Kind != CompletionMessageType {
			t.Fatalf("%s expected CompletionMessageType 'local', got %+v", hdr, locItems)
		}
		for _, it := range locItems {
			if it.Kind == CompletionKeyword && (it.Label == "local" || it.Label == "export") {
				t.Fatalf("%s leaked visibility keyword %+v", hdr, it)
			}
		}

		pastSrc := fmt.Sprintf("%smessage local {}\nmessage Box {\n  local \n}\n", hdr)
		snapPast := newSnap(pastSrc)
		pastItems, err := snapPast.Completions("app.proto", strings.Index(pastSrc, "  local ")+len("  local "))
		if err != nil || len(pastItems) != 0 {
			t.Fatalf("%s after 'local ': got (%+v, %v), want empty", hdr, pastItems, err)
		}

		topItems, err := snapPast.Completions("app.proto", len(hdr))
		if err != nil {
			t.Fatalf("%s top-level: %v", hdr, err)
		}
		for _, it := range topItems {
			if it.Label == "export" || it.Label == "local" {
				t.Fatalf("%s top-level leaked visibility keyword %+v", hdr, it)
			}
		}
	}

	// Edition 2024 `oneof` and `extend` bodies MUST NOT offer `export`/`local` or `KeywordVisibilityDeclaration`.
	edIllegalVisSrc := "edition = \"2024\";\nmessage Target {\n  extensions 1 to 10;\n  oneof c {\n    \n  }\n  oneof c2 {\n    local \n  }\n}\nextend Target {\n  \n}\nextend Target {\n  export \n}\n"
	snapEdVis := newSnap(edIllegalVisSrc)
	for _, blankMarker := range []string{"oneof c {\n    ", "extend Target {\n  "} {
		off := strings.Index(edIllegalVisSrc, blankMarker) + len(blankMarker)
		items, err := snapEdVis.Completions("app.proto", off)
		if err != nil {
			t.Fatalf("%s: %v", blankMarker, err)
		}
		for _, it := range items {
			if it.Kind == CompletionKeyword && (it.Label == "export" || it.Label == "local") {
				t.Fatalf("%s leaked visibility keyword %+v", blankMarker, it)
			}
		}
	}
	for _, afterVis := range []string{"    local ", "  export "} {
		off := strings.Index(edIllegalVisSrc, afterVis) + len(afterVis)
		items, err := snapEdVis.Completions("app.proto", off)
		if err != nil || len(items) != 0 {
			t.Fatalf("after %q in oneof/extend: got (%+v, %v), want empty", afterVis, items, err)
		}
	}

	// 4. `SuggestedImports` / `SuggestedImportsInSpan` on `,` and `]` inside `KindCompactOptions` must NOT leak sibling custom options!
	compactSrc := "edition = \"2024\";\npackage app.v1;\nexport message User {\n  string name = 1 [deprecated = true, (remote.v1.field_weight) = 5 ];\n  string other = 2 [(remote.v1.field_weight) = 5, deprecated = true];\n}\n"
	snapCompact := newSnap(compactSrc)
	openBrackOff := strings.Index(compactSrc, "[deprecated")
	commaOff := strings.Index(compactSrc, ", (remote")
	spacedCloseBrackOff := strings.Index(compactSrc, " ];") + 1
	secondCloseBrackOff := strings.Index(compactSrc, "true];") + len("true")

	if got, err := snapCompact.SuggestedImports("app.proto", openBrackOff); err != nil || !slices.Equal(got, []string{"remote/v1/opts.proto"}) {
		t.Fatalf("SuggestedImports at '[' = (%v, %v), want [remote/v1/opts.proto]", got, err)
	}
	for _, punctOff := range []int{commaOff, commaOff + 1, spacedCloseBrackOff, spacedCloseBrackOff + 1, secondCloseBrackOff, secondCloseBrackOff + 1} {
		if got, err := snapCompact.SuggestedImports("app.proto", punctOff); err != nil || len(got) != 0 {
			t.Fatalf("SuggestedImports at compact-options punctuation off=%d = (%v, %v), want empty", punctOff, got, err)
		}
	}
	if got, err := snapCompact.SuggestedImportsInSpan("app.proto", span.Span{
		Start: strings.Index(compactSrc, "deprecated = true,"),
		End:   commaOff + 1, // overlaps `deprecated = true,` including `,`
	}); err != nil || len(got) != 0 {
		t.Fatalf("SuggestedImportsInSpan overlapping 'deprecated = true,' leaked sibling import: (%v, %v)", got, err)
	}

	// 5. Trailing dot + whitespace (`remote.v1. |`, `rpc Call(remote.v1. |`), spaced parenthesized custom options (`[( remote.v1.field_we|ight ) = 5]`),
	//    and block-grammar guards (`import`, `option`, `[`, `extend`, `map<`, `rpc`, `= <num>` in invalid enclosing blocks).
	{
		dotSpaceSrc := "edition = \"2024\";\npackage app.v1;\nexport message Box {\n  remote.v1. \n  string w = 1 [( remote.v1.field_weight ) = 5];\n}\nservice S {\n  rpc Call(remote.v1. \n}\n"
		snapDot := newSnap(dotSpaceSrc)

		msgDotOff := strings.Index(dotSpaceSrc, "remote.v1. ") + len("remote.v1. ")
		msgDotItems, err := snapDot.Completions("app.proto", msgDotOff)
		if err != nil {
			t.Fatalf("msgDotItems: %v", err)
		}
		payIt, ok := hasLabel(msgDotItems, "remote.v1.Payload")
		if !ok {
			t.Fatalf("expected remote.v1.Payload after 'remote.v1. ', got %+v", msgDotItems)
		}
		for _, it := range msgDotItems {
			if it.Kind == CompletionScalarType || it.Kind == CompletionKeyword {
				t.Fatalf("trailing 'remote.v1. ' leaked scalar/keyword %+v", it)
			}
		}
		patchedMsgDot, err := ApplyEdits([]byte(dotSpaceSrc), []TextEdit{{Span: payIt.ReplaceSpan, NewText: payIt.InsertText}})
		if err != nil || strings.Contains(string(patchedMsgDot), "remote.v1. remote.v1.") || !strings.Contains(string(patchedMsgDot), "  remote.v1.Payload\n") {
			t.Fatalf("ApplyEdits on 'remote.v1. ' corrupted source:\n%s (err=%v)", string(patchedMsgDot), err)
		}

		rpcDotOff := strings.Index(dotSpaceSrc, "rpc Call(remote.v1. ") + len("rpc Call(remote.v1. ")
		rpcDotItems, err := snapDot.Completions("app.proto", rpcDotOff)
		if err != nil {
			t.Fatalf("rpcDotItems: %v", err)
		}
		if _, leakedStream := hasLabel(rpcDotItems, "stream"); leakedStream {
			t.Fatalf("rpc Call(remote.v1.  leaked stream modifier: %+v", rpcDotItems)
		}
		if _, ok := hasLabel(rpcDotItems, "remote.v1.Payload"); !ok {
			t.Fatalf("expected remote.v1.Payload in rpc Call(remote.v1. , got %+v", rpcDotItems)
		}

		// Mid-identifier inside spaced parenthesized custom option `[( remote.v1.field_we|ight ) = 5]` must replace through `)`!
		midExtOff := strings.Index(dotSpaceSrc, "field_weight") + 8
		extItems, err := snapDot.Completions("app.proto", midExtOff)
		if err != nil {
			t.Fatalf("spaced paren option completions: %v", err)
		}
		fwIt, ok := hasLabel(extItems, "(remote.v1.field_weight)")
		if !ok {
			t.Fatalf("expected (remote.v1.field_weight) at mid-ident inside spaced parens, got %+v", extItems)
		}
		patchedExt, err := ApplyEdits([]byte(dotSpaceSrc), []TextEdit{{Span: fwIt.ReplaceSpan, NewText: fwIt.InsertText}})
		if err != nil || !strings.Contains(string(patchedExt), "string w = 1 [(remote.v1.field_weight) = 5];") {
			t.Fatalf("spaced parenthesized option ApplyEdits corrupted source:\n%s (err=%v)", string(patchedExt), err)
		}

		// Also verify mid-identifier inside UNCLOSED spaced parenthesized option (`[( remote.v1.field_we|ight\n}`) replaces full identifier without leaving trailing `ight`!
		unclosedSpacedSrc := "edition = \"2024\";\npackage app.v1;\nexport message Box {\n  string w = 1 [( remote.v1.field_weight\n}\n"
		snapUnclosedSpaced := newSnap(unclosedSpacedSrc)
		midUnclosedOff := strings.Index(unclosedSpacedSrc, "field_weight") + 8
		unclosedExtItems, err := snapUnclosedSpaced.Completions("app.proto", midUnclosedOff)
		if err != nil {
			t.Fatalf("unclosed spaced paren completions: %v", err)
		}
		ufwIt, ok := hasLabel(unclosedExtItems, "(remote.v1.field_weight)")
		if !ok {
			t.Fatalf("expected (remote.v1.field_weight) in unclosed spaced parens, got %+v", unclosedExtItems)
		}
		patchedUnclosedExt, err := ApplyEdits([]byte(unclosedSpacedSrc), []TextEdit{{Span: ufwIt.ReplaceSpan, NewText: ufwIt.InsertText}})
		if err != nil || !strings.Contains(string(patchedUnclosedExt), "string w = 1 [(remote.v1.field_weight)\n}") {
			t.Fatalf("unclosed spaced parenthesized option ApplyEdits truncated active ident:\n%s (err=%v)", string(patchedUnclosedExt), err)
		}
	}

	// Block-kind & statement-head grammatical isolation negative controls.
	for _, tc := range []struct {
		name  string
		src   string
		after string
	}{
		{"import_in_message_as_type", "syntax = \"proto3\";\nmessage import {}\nmessage Box {\n  import \n}\n", "  import "},
		{"import_in_message_modifier_slot", "syntax = \"proto3\";\nmessage import {}\nmessage Box {\n  import op\n}\n", "  import op"},
		{"import_in_enum_as_value", "syntax = \"proto3\";\nenum E {\n  import \n}\n", "  import "},
		{"option_in_extend_as_type", "syntax = \"proto2\";\nmessage T { extensions 1 to 10; }\nmessage option {}\nextend T {\n  optional option \n}\n", "  optional option "},
		{"bare_option_in_extend", "syntax = \"proto2\";\nmessage T { extensions 1 to 10; }\nmessage option {}\nextend T {\n  option \n}\n", "  option "},
		{"stray_open_bracket_at_file", "syntax = \"proto3\";\n[", "["},
		{"stray_open_bracket_in_option_rhs", "syntax = \"proto3\";\nmessage M {\n  option (x) = [\n}\n", "option (x) = ["},
		{"stray_open_bracket_in_reserved", "syntax = \"proto3\";\nmessage M {\n  reserved 1 [\n}\n", "reserved 1 ["},
		{"stray_open_bracket_in_enum_reserved", "syntax = \"proto3\";\nenum E {\n  reserved 1 [\n}\n", "reserved 1 ["},
		{"extend_in_enum_as_value", "syntax = \"proto3\";\nenum E {\n  ZERO = 0;\n  extend \n}\n", "  extend "},
		{"extend_in_oneof_as_type", "syntax = \"proto3\";\nmessage extend {}\nmessage M {\n  oneof c {\n    extend \n  }\n}\n", "    extend "},
		{"map_in_oneof", "syntax = \"proto3\";\nmessage M {\n  oneof c {\n    map<\n  }\n}\n", "    map<"},
		{"map_in_extend", "syntax = \"proto2\";\nmessage T { extensions 1 to 10; }\nextend T {\n  map<\n}\n", "  map<"},
		{"rpc_in_message", "syntax = \"proto3\";\nmessage M {\n  rpc Call(\n}\n", "  rpc Call("},
		{"enum_reserved_eq", "syntax = \"proto3\";\nenum E {\n  reserved = \n}\n", "  reserved = "},
		{"enum_two_idents_eq", "syntax = \"proto3\";\nenum E {\n  A B = \n}\n", "  A B = "},
		{"enum_number_eq", "syntax = \"proto3\";\nenum E {\n  1 = \n}\n", "  1 = "},
		{"msg_reserved_eq", "syntax = \"proto3\";\nmessage M {\n  reserved 1 = \n}\n", "  reserved 1 = "},
		{"msg_extensions_eq", "syntax = \"proto2\";\nmessage M {\n  extensions 1 = \n}\n", "  extensions 1 = "},
		{"msg_nested_message_eq", "syntax = \"proto3\";\nmessage M {\n  message Foo = \n}\n", "  message Foo = "},
		{"msg_export_message_eq", "edition = \"2024\";\nexport message M {\n  export message = \n}\n", "  export message = "},
	} {
		snap := newSnap(tc.src)
		off := strings.Index(tc.src, tc.after) + len(tc.after)
		items, err := snap.Completions("app.proto", off)
		if err != nil || len(items) != 0 {
			t.Fatalf("%s: Completions = (%+v, %v), want empty", tc.name, items, err)
		}
	}

	// 6. Comment-interior suppression (`// ...` and `/* ... */`), Proto2 `oneof` group tag completion,
	//    spaced parenthesized option completion before first identifier & across spaced dots,
	//    incomplete closed bracketed Any key (`[type.googleapis.com/|]: {}`) single-colon preservation,
	//    and `KindError` / missing-comma isolation inside message and array aggregate literals.
	{
		cmtSrc := "edition = \"2024\";\nmessage Box {\n  // option \n  /* map< */\n}\n// import "
		snapCmt := newSnap(cmtSrc)
		for _, marker := range []string{"// option ", "/* map< ", "// import "} {
			off := strings.Index(cmtSrc, marker) + len(marker)
			items, err := snapCmt.Completions("app.proto", off)
			if err != nil || len(items) != 0 {
				t.Fatalf("Completions inside comment %q = (%+v, %v), want empty", marker, items, err)
			}
		}

		oneofGrpSrc := "syntax = \"proto2\";\nmessage Box {\n  optional int32 a = 1;\n  oneof choice {\n    group SubGroup = \n  }\n}\n"
		snapOneofGrp := newSnap(oneofGrpSrc)
		grpEqOff := strings.Index(oneofGrpSrc, "SubGroup = ") + len("SubGroup = ")
		grpItems, err := snapOneofGrp.Completions("app.proto", grpEqOff)
		if err != nil {
			t.Fatalf("oneof group tag completions: %v", err)
		}
		if it, ok := hasLabel(grpItems, "2"); !ok || it.Kind != CompletionFieldNumber {
			t.Fatalf("expected next field number 2 for Proto2 oneof group, got %+v", grpItems)
		}
		grpKwOff := strings.Index(oneofGrpSrc, "group SubGroup") + 3
		grpKwItems, err := snapOneofGrp.Completions("app.proto", grpKwOff)
		if err != nil {
			t.Fatalf("oneof group keyword completions: %v", err)
		}
		if gIt, ok := hasLabel(grpKwItems, "group"); !ok || gIt.Kind != CompletionKeyword || gIt.KeywordRole != KeywordMessageMember {
			t.Fatalf("expected Proto2 oneof 'group' keyword completion, got %+v", grpKwItems)
		}

		// Closed spaced parenthesized option at `[(| remote...` and `option ( rem|ote . v1 . field_weight ) = 5;`!
		spacedClosedParenSrc := "edition = \"2024\";\npackage app.v1;\nexport message Box {\n  string w = 1 [( remote.v1.field_weight ) = 5];\n  string z = 2 [( rem . v1 . field_weight ) = 5];\n}\n"
		snapSpacedParen := newSnap(spacedClosedParenSrc)
		atOpenOff := strings.Index(spacedClosedParenSrc, "[( remote") + 2
		atOpenItems, err := snapSpacedParen.Completions("app.proto", atOpenOff)
		if err != nil {
			t.Fatalf("Completions at '[(| remote': %v", err)
		}
		fwOpenIt, ok := hasLabel(atOpenItems, "(remote.v1.field_weight)")
		if !ok {
			t.Fatalf("missing (remote.v1.field_weight) at '[(| remote': %+v", atOpenItems)
		}
		patchedOpen, err := ApplyEdits([]byte(spacedClosedParenSrc), []TextEdit{{Span: fwOpenIt.ReplaceSpan, NewText: fwOpenIt.InsertText}})
		if err != nil || !strings.Contains(string(patchedOpen), "string w = 1 [(remote.v1.field_weight) = 5];") {
			t.Fatalf("ApplyEdits at '[(| remote' corrupted source:\n%s (err=%v)", string(patchedOpen), err)
		}

		spacedDotsOff := strings.Index(spacedClosedParenSrc, "rem . v1") + 3
		spacedDotsItems, err := snapSpacedParen.Completions("app.proto", spacedDotsOff)
		if err != nil {
			t.Fatalf("Completions at 'rem| . v1': %v", err)
		}
		fwDotsIt, ok := hasLabel(spacedDotsItems, "(remote.v1.field_weight)")
		if !ok {
			t.Fatalf("missing (remote.v1.field_weight) at 'rem| . v1': %+v", spacedDotsItems)
		}
		patchedDots, err := ApplyEdits([]byte(spacedClosedParenSrc), []TextEdit{{Span: fwDotsIt.ReplaceSpan, NewText: fwDotsIt.InsertText}})
		if err != nil || !strings.Contains(string(patchedDots), "string z = 2 [(remote.v1.field_weight) = 5];") {
			t.Fatalf("ApplyEdits on spaced dots corrupted source:\n%s (err=%v)", string(patchedDots), err)
		}

		atCloseOff := strings.Index(spacedClosedParenSrc, ") = 5];")
		atCloseItems, err := snapSpacedParen.Completions("app.proto", atCloseOff)
		if err != nil {
			t.Fatalf("Completions at 'field_weight |)': %v", err)
		}
		fwCloseIt, ok := hasLabel(atCloseItems, "(remote.v1.field_weight)")
		if !ok {
			t.Fatalf("missing (remote.v1.field_weight) at 'field_weight |)': %+v", atCloseItems)
		}
		patchedClose, err := ApplyEdits([]byte(spacedClosedParenSrc), []TextEdit{{Span: fwCloseIt.ReplaceSpan, NewText: fwCloseIt.InsertText}})
		if err != nil || !strings.Contains(string(patchedClose), "string w = 1 [(remote.v1.field_weight) = 5];") {
			t.Fatalf("ApplyEdits at 'field_weight |)' corrupted source:\n%s (err=%v)", string(patchedClose), err)
		}

		// Aggregate message & array error-recovery controls (`[type.googleapis.com/|]: { id }` and `[VAL1 |]` / `[VAL1 VAL|2]`).
		aggErrProto := []byte(`edition = "2024";
package remote.v1;
import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";

export enum Mode {
  MODE_UNSPECIFIED = 0;
  MODE_FAST = 1;
  MODE_SAFE = 2;
}

export message Holder {
  google.protobuf.Any payload = 1;
  repeated Mode modes = 2;
  extensions 100 to 110;
}

extend Holder {
  string ext_tag = 101;
}

extend google.protobuf.MessageOptions {
  Holder holder = 50010;
}
`)
		aggAppSrc := `edition = "2024";
package app.v1;
import "remote/v1/agg.proto";

export message Box {
  option (remote.v1.holder) = {
    payload: { [type.googleapis.com/]: { id } },
    modes: [MODE_FAST MODE_SAFE]
  };
}
`
		wsAgg, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"remote/v1/opts.proto": depProto,
				"remote/v1/agg.proto":  aggErrProto,
				"app.proto":            []byte(aggAppSrc),
			}),
			Files:                  []string{"app.proto"},
			ReadOnlyFiles:          []string{"remote/v1/opts.proto", "remote/v1/agg.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("New(wsAgg): %v", err)
		}
		snapAgg := wsAgg.Snapshot()

		// Completing `[type.googleapis.com/|]: { id }` MUST NOT append a second `:`!
		anySlashOff := strings.Index(aggAppSrc, "[type.googleapis.com/]") + len("[type.googleapis.com/")
		anyItems, err := snapAgg.Completions("app.proto", anySlashOff)
		if err != nil {
			t.Fatalf("Completions([type.googleapis.com/|]): %v", err)
		}
		anyPay, ok := hasLabel(anyItems, "[type.googleapis.com/remote.v1.Payload]")
		if !ok {
			t.Fatalf("expected [type.googleapis.com/remote.v1.Payload], got %+v", anyItems)
		}
		patchedAny, err := ApplyEdits([]byte(aggAppSrc), []TextEdit{{Span: anyPay.ReplaceSpan, NewText: anyPay.InsertText}})
		if err != nil || strings.Contains(string(patchedAny), "]: :") || !strings.Contains(string(patchedAny), "[type.googleapis.com/remote.v1.Payload]: { id }") {
			t.Fatalf("ApplyEdits on '[type.googleapis.com/|]:' emitted duplicate colon:\n%s (err=%v)", string(patchedAny), err)
		}

		// Cursor mid-identifier inside `: { i|d }` (`KindError` subtree) and inside missing-comma array `[MODE_FAST MODE_S|AFE]` / `[MODE_FAST |MODE_SAFE]` MUST return empty (zero mid-ident truncation)!
		errIdOff := strings.Index(aggAppSrc, "{ id }") + 3
		if got, err := snapAgg.Completions("app.proto", errIdOff); err != nil || len(got) != 0 {
			t.Fatalf("Completions inside aggregate KindError '{ i|d }' = (%+v, %v), want empty", got, err)
		}
		arrNoCommaSpaceOff := strings.Index(aggAppSrc, "MODE_FAST ") + len("MODE_FAST ")
		if got, err := snapAgg.Completions("app.proto", arrNoCommaSpaceOff); err != nil || len(got) != 0 {
			t.Fatalf("Completions in array without comma '[MODE_FAST |' = (%+v, %v), want empty", got, err)
		}
		arrNoCommaIdentOff := strings.Index(aggAppSrc, "MODE_SAFE") + 5
		if got, err := snapAgg.Completions("app.proto", arrNoCommaIdentOff); err != nil || len(got) != 0 {
			t.Fatalf("Completions on second array ident without comma '[MODE_FAST MODE_|SAFE]' = (%+v, %v), want empty", got, err)
		}

		// Also verify trailing space before `]` after a single element without comma (`modes: [MODE_FAST |]`) returns empty!
		singleElemArrSrc := strings.Replace(aggAppSrc, "[MODE_FAST MODE_SAFE]", "[MODE_FAST ]", 1)
		snapSingleArr, err := snapAgg.Update("app.proto", []byte(singleElemArrSrc))
		if err != nil {
			t.Fatalf("Update(singleElemArrSrc): %v", err)
		}
		trailingSpaceArrOff := strings.Index(singleElemArrSrc, "[MODE_FAST ]") + len("[MODE_FAST ")
		if got, err := snapSingleArr.Completions("app.proto", trailingSpaceArrOff); err != nil || len(got) != 0 {
			t.Fatalf("Completions in '[MODE_FAST |]' without comma = (%+v, %v), want empty", got, err)
		}

		// Multi-line / trailing-trivia CST controls (`tok.FullSpan().End > tok.Span().End`):
		//   (a) Closed multi-line parenthesized option with `//` comment + newline after `dep`
		//   (b) Closed bracketed Any key with `//` comment + newline between `]` and `:`
		//   (c) Closed bracketed extension key with `//` comment + newline before `.v1`
		//   (d) Multi-line field `<Type>\n  <FieldName> = <cursor>` number & compact-option completion!
		multiLineTriviaSrc := `edition = "2024";
package app.v1;
import "remote/v1/opts.proto";
import "remote/v1/agg.proto";

export message Box {
  option (remote // trailing comment on ident
    .v1.holder) = {
    payload: { [type.googleapis.com/] // trailing comment on ]
      : { id } },
    [remote // trailing comment in bracket key
      .v1.ext_tag]: "x"
  };
  string a = 1;
  remote.v1.Payload
    item = 
}
`
		snapML, err := snapAgg.Update("app.proto", []byte(multiLineTriviaSrc))
		if err != nil {
			t.Fatalf("Update(multiLineTriviaSrc): %v", err)
		}

		mlParenOff := strings.Index(multiLineTriviaSrc, "(remote") + 4
		mlParenItems, err := snapML.Completions("app.proto", mlParenOff)
		if err != nil {
			t.Fatalf("Completions(multi-line paren): %v", err)
		}
		mlHolderIt, ok := hasLabel(mlParenItems, "(remote.v1.holder)")
		if !ok {
			t.Fatalf("expected (remote.v1.holder) on multi-line paren, got %+v", mlParenItems)
		}
		patchedMLParen, err := ApplyEdits([]byte(multiLineTriviaSrc), []TextEdit{{Span: mlHolderIt.ReplaceSpan, NewText: mlHolderIt.InsertText}})
		if err != nil || strings.Contains(string(patchedMLParen), ".v1.holder)\n") || !strings.Contains(string(patchedMLParen), "option (remote.v1.holder) = {") {
			t.Fatalf("multi-line paren ApplyEdits left trailing lines:\n%s (err=%v)", string(patchedMLParen), err)
		}

		mlAnyOff := strings.Index(multiLineTriviaSrc, "[type.googleapis.com/]") + len("[type.googleapis.com/")
		mlAnyItems, err := snapML.Completions("app.proto", mlAnyOff)
		if err != nil {
			t.Fatalf("Completions(multi-line Any ] // cmt \\n :): %v", err)
		}
		mlAnyPay, ok := hasLabel(mlAnyItems, "[type.googleapis.com/remote.v1.Payload]")
		if !ok || strings.HasSuffix(mlAnyPay.InsertText, ": ") {
			t.Fatalf("multi-line Any key before trailing-comment colon emitted duplicate colon: %+v (ok=%v)", mlAnyPay, ok)
		}

		mlBrackJoinOff := strings.Index(multiLineTriviaSrc, "[remote") + 4
		mlBrackItems, err := snapML.Completions("app.proto", mlBrackJoinOff)
		if err != nil {
			t.Fatalf("Completions(multi-line bracket joiner): %v", err)
		}
		mlExtIt, ok := hasLabel(mlBrackItems, "[remote.v1.ext_tag]")
		if !ok || strings.HasSuffix(mlExtIt.InsertText, ": ") {
			t.Fatalf("expected [remote.v1.ext_tag] without ': ' on closed multi-line bracket key, got %+v (ok=%v)", mlExtIt, ok)
		}
		patchedMLBrack, err := ApplyEdits([]byte(multiLineTriviaSrc), []TextEdit{{Span: mlExtIt.ReplaceSpan, NewText: mlExtIt.InsertText}})
		if err != nil || !strings.Contains(string(patchedMLBrack), "[remote.v1.ext_tag]: \"x\"") {
			t.Fatalf("multi-line bracket key ApplyEdits corrupted source:\n%s (err=%v)", string(patchedMLBrack), err)
		}

		mlFieldEqOff := strings.Index(multiLineTriviaSrc, "item = ") + len("item = ")
		mlFieldEqItems, err := snapML.Completions("app.proto", mlFieldEqOff)
		if err != nil {
			t.Fatalf("Completions(multi-line field '<Type>\\n item = '): %v", err)
		}
		if tagIt, ok := hasLabel(mlFieldEqItems, "2"); !ok || tagIt.Kind != CompletionFieldNumber {
			t.Fatalf("expected field number 2 on multi-line '<Type>\\n item = ', got %+v", mlFieldEqItems)
		}

		// 7. Mid-chain TypeRef ReplaceSpan coverage across field, leading-dot field, map<K, V>, extend, and rpc,
		//    plus preservation of a following line's field declaration after an incomplete `remote.v1.\n  string keep = 2;`,
		//    recoveredStubBeforeOneof (`string\n  oneof choice { ... }`) keyword isolation, and negative enum value completions (`V = |-12;`, `V = -|12;`, `V = -1|2;`).
		midTypeSrc := `syntax = "proto2";
package app.v1;
import "remote/v1/opts.proto";

message Target {
  extensions 100 to 110;
  optional remote.v1.Payload field_val = 1;
  optional .remote.v1.Payload rooted_val = 2;
  map // comment before angle
    <string, remote   .v1.Payload> map_val = 3;
  repeated remote.v1
    .Payload split_dot_val = 4;
}

extend remote.v1.Payload {
  // empty
}

service Svc {
  rpc Call(remote.v1.Payload) returns (.remote.v1.Payload);
}
`
		wsMidType, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"remote/v1/opts.proto": depProto,
				"app.proto":            []byte(midTypeSrc),
			}),
			Files:         []string{"app.proto"},
			ReadOnlyFiles: []string{"remote/v1/opts.proto"},
		})
		if err != nil {
			t.Fatalf("New(wsMidType): %v", err)
		}
		snapMidType := wsMidType.Snapshot()
		for _, probe := range []struct {
			name      string
			needle    string
			delta     int
			wantLabel string
		}{
			{"field_left_edge", "remote.v1.Payload field_val", 0, "remote.v1.Payload"},
			{"field_first_seg_mid", "remote.v1.Payload field_val", 2, "remote.v1.Payload"},
			{"field_first_seg_end", "remote.v1.Payload field_val", 6, "remote.v1.Payload"},
			{"field_after_first_dot", "remote.v1.Payload field_val", 7, "remote.v1.Payload"},
			{"field_second_seg_mid", "remote.v1.Payload field_val", 8, "remote.v1.Payload"},
			{"field_after_second_dot", "remote.v1.Payload field_val", 10, "remote.v1.Payload"},
			{"rooted_after_leading_dot", ".remote.v1.Payload rooted_val", 1, ".remote.v1.Payload"},
			{"rooted_mid_first_seg", ".remote.v1.Payload rooted_val", 3, ".remote.v1.Payload"},
			{"map_val_mid_first_seg", "remote   .v1.Payload> map_val", 3, "remote.v1.Payload"},
			{"map_val_space_before_dot", "remote   .v1.Payload> map_val", len("remote   "), "remote.v1.Payload"},
			{"map_key_left_edge", "<string, remote   .v1.Payload>", 1, "string"},
			{"map_key_mid", "<string, remote   .v1.Payload>", 4, "string"},
			{"split_line_before_leading_dot", "\n    .Payload split_dot_val", len("\n    "), "remote.v1.Payload"},
			{"extend_mid_first_seg", "extend remote.v1.Payload", len("extend rem"), "remote.v1.Payload"},
			{"rpc_in_mid_first_seg", "Call(remote.v1.Payload)", len("Call(rem"), "remote.v1.Payload"},
			{"rpc_out_after_leading_dot", "returns (.remote.v1.Payload)", len("returns (."), ".remote.v1.Payload"},
		} {
			off := strings.Index(midTypeSrc, probe.needle) + probe.delta
			items, cErr := snapMidType.Completions("app.proto", off)
			if cErr != nil {
				t.Fatalf("%s: Completions: %v", probe.name, cErr)
			}
			it, ok := hasLabel(items, probe.wantLabel)
			if !ok {
				t.Fatalf("%s: missing %q in %+v", probe.name, probe.wantLabel, items)
			}
			patched, aErr := ApplyEdits([]byte(midTypeSrc), []TextEdit{{Span: it.ReplaceSpan, NewText: it.InsertText}})
			wantPatched := midTypeSrc
			if strings.HasPrefix(probe.name, "map_val_") {
				wantPatched = strings.Replace(midTypeSrc, "remote   .v1.Payload", "remote.v1.Payload", 1)
			} else if probe.name == "split_line_before_leading_dot" {
				wantPatched = strings.Replace(midTypeSrc, "repeated remote.v1\n    .Payload", "repeated remote.v1.Payload", 1)
			}
			if aErr != nil || string(patched) != wantPatched {
				t.Fatalf("%s: ApplyEdits changed source!\ngot:\n%s\nwant:\n%s\n(err=%v)", probe.name, string(patched), wantPatched, aErr)
			}
		}

		// Incomplete `remote.v1.\n  string keep = 2;` must NOT swallow `string keep = 2;` on the next line!
		brokenDotNextLine := "edition = \"2024\";\npackage app.v1;\nimport \"remote/v1/opts.proto\";\nexport message Box {\n  remote.v1.\n  string keep = 2;\n}\n"
		snapBrokenDot, err := snapMidType.Update("app.proto", []byte(brokenDotNextLine))
		if err != nil {
			t.Fatalf("Update(brokenDotNextLine): %v", err)
		}
		bDotOff := strings.Index(brokenDotNextLine, "remote.v1.") + len("remote.v1.")
		bDotItems, err := snapBrokenDot.Completions("app.proto", bDotOff)
		if err != nil {
			t.Fatalf("Completions(brokenDotNextLine): %v", err)
		}
		bPayIt, ok := hasLabel(bDotItems, "remote.v1.Payload")
		if !ok {
			t.Fatalf("expected remote.v1.Payload after 'remote.v1.', got %+v", bDotItems)
		}
		patchedBDot, err := ApplyEdits([]byte(brokenDotNextLine), []TextEdit{{Span: bPayIt.ReplaceSpan, NewText: bPayIt.InsertText}})
		if err != nil || !strings.Contains(string(patchedBDot), "  remote.v1.Payload\n  string keep = 2;") {
			t.Fatalf("broken trailing dot swallowed next line's 'string keep = 2;':\n%s (err=%v)", string(patchedBDot), err)
		}

		// `string\n  oneof choice { ... }` recovered oneof body must only offer oneof-valid keywords (`option`, never `export`/`local`/`map`/`repeated`)!
		recOneofCompSrc := "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  string\n  oneof choice {\n    \n  }\n}\n"
		snapRecOneof, err := snapMidType.Update("app.proto", []byte(recOneofCompSrc))
		if err != nil {
			t.Fatalf("Update(recOneofCompSrc): %v", err)
		}
		recOneofOff := strings.Index(recOneofCompSrc, "oneof choice {\n    ") + len("oneof choice {\n    ")
		recOneofItems, err := snapRecOneof.Completions("app.proto", recOneofOff)
		if err != nil {
			t.Fatalf("Completions(recovered oneof body): %v", err)
		}
		for _, it := range recOneofItems {
			if it.Kind == CompletionKeyword && it.Label != "option" {
				t.Fatalf("illegal keyword %+v leaked inside recovered oneof body", it)
			}
		}

		// Negative enum value number completion (`V = |-12;`, `V = -|12;`, `V = -1|2;`, `V = -214748364|8;`).
		negEnumSrc := "syntax = \"proto2\";\nenum E {\n  reserved 0 to max;\n  V = -2147483640;\n}\n"
		snapNegEnum, err := snapMidType.Update("app.proto", []byte(negEnumSrc))
		if err != nil {
			t.Fatalf("Update(negEnumSrc): %v", err)
		}
		for _, delta := range []int{0, 1, 4} {
			off := strings.Index(negEnumSrc, "-2147483640") + delta
			items, nErr := snapNegEnum.Completions("app.proto", off)
			if nErr != nil {
				t.Fatalf("Completions(negEnum delta=%d): %v", delta, nErr)
			}
			numIt, ok := hasLabel(items, "-2147483639")
			if !ok || numIt.Kind != CompletionFieldNumber {
				t.Fatalf("delta=%d: expected -2147483639 enum value completion, got %+v", delta, items)
			}
			patchedNeg, aErr := ApplyEdits([]byte(negEnumSrc), []TextEdit{{Span: numIt.ReplaceSpan, NewText: numIt.InsertText}})
			if aErr != nil || !strings.Contains(string(patchedNeg), "V = -2147483639;") {
				t.Fatalf("delta=%d: negative enum ApplyEdits corrupted buffer:\n%s (err=%v)", delta, string(patchedNeg), aErr)
			}
		}
	}
}

func TestValidProtoMetamorphicTriviaAndApplyEditsRoundTripRapid(t *testing.T) {
	t.Parallel()

	depOptsProto := []byte(`edition = "2024";
package dep.v1;

import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";

export enum Tier {
  TIER_UNSPECIFIED = 0;
  TIER_FAST = 1;
  TIER_SAFE = 2;
}

export message Payload {
  string id = 1;
}

export message SubOpt {
  string label = 1;
  bool enabled = 2;
  extensions 100 to 110;
}

extend SubOpt {
  string sub_tag = 101;
}

export message HolderOpt {
  string title = 1;
  repeated Tier tiers = 2;
  SubOpt sub = 3;
  google.protobuf.Any detail = 4;
  extensions 100 to 110;
}

extend HolderOpt {
  string holder_note = 101;
}

extend google.protobuf.FileOptions {
  string file_badge = 50001;
}

extend google.protobuf.MessageOptions {
  HolderOpt msg_holder = 50002;
}

extend google.protobuf.FieldOptions {
  Tier field_tier = 50003;
  SubOpt field_sub = 50004;
}

extend google.protobuf.MethodOptions {
  string rpc_route = 50005;
}
`)

	extraProto := []byte(`edition = "2024";
package extra.v1;

import "google/protobuf/descriptor.proto";

export message ExtraItem {
  string code = 1;
}

extend google.protobuf.MessageOptions {
  string extra_msg_note = 50091;
}
`)

	legacyCrossProto := []byte(`syntax = "proto2";
package leg.v1;

message export {
  optional string e = 1;
}
`)

	legacyLocalProto := []byte(`syntax = "proto2";
package app.v1;

import "google/protobuf/descriptor.proto";

message local {
  optional string v = 1;
  extensions 100 to 110;
  message Sub {
    optional string sub_v = 1;
  }
}

message map {
  message Sub {
    optional string m = 1;
  }
}

message stream {
  optional string s = 1;
}

extend google.protobuf.FileOptions {
  optional string option = 50092;
}
`)

	googleRpcStatusProto := []byte(`syntax = "proto3";
package google.rpc;

message Status {
  int32 code = 1;
}
`)

	serviceEpProto := []byte(`edition = "2024";
package service.v1;

export message Endpoint {
  string host = 1;
}
`)

	msgPkgItemProto := []byte(`syntax = "proto3";
package message.v1;

message Item {
  string k = 1;
}
`)

	groupPkgTeamProto := []byte(`edition = "2024";
package group.v1;

export message Team {
  string t = 1;
}
`)

	templates := []struct {
		name      string
		msgAnchor string
		wantNext  int32
		src       string
	}{
		{
			name:      "proto2_full",
			msgAnchor: "oneof pick",
			wantNext:  9,
			src: `syntax = "proto2";
package app.v1;

import "dep/opts.proto";
import "google/protobuf/any.proto";

option (dep.v1.file_badge) = "v2";
option deprecated = false;

message Account {
  option (dep.v1.msg_holder) = {
    title: "acct",
    tiers: [TIER_FAST, TIER_SAFE],
    sub: {
      label: "s",
      enabled: true,
      [dep.v1.sub_tag]: "ok"
    },
    detail: {
      [type.googleapis.com/dep.v1.Payload]: {
        id: "p1"
      }
    },
    [dep.v1.holder_note]: "note"
  };
  reserved 8, 12 to 15;
  extensions 100 to 120;
  optional string name = 1 [(dep.v1.field_tier) = TIER_FAST, (dep.v1.field_sub).enabled = true, deprecated = false];
  repeated dep.v1.Payload items = 2;
  map<string, dep.v1.Tier> tier_by_key = 3;
  optional group Audit = 4 {
    optional int32 rev = 1;
  }
  oneof pick {
    string alias = 5;
    group PickGroup = 6 {
      optional string tag = 1;
    }
  }
  optional .dep.v1.Payload rooted_item = 7;
}

extend Account {
  optional string ext_label = 101;
}

enum State {
  STATE_ZERO = 0;
  STATE_NEG = -1;
  STATE_POS = 2 [deprecated = true];
}

enum NegEnum {
  NEG_ZERO = 0;
  reserved 1 to max;
  NEG_A = -2147483648;
  NEG_B = -29;
}

service AccountService {
  rpc Watch(stream Account) returns (dep.v1.Payload) {
    option (dep.v1.rpc_route) = "/v1/watch";
  }
}
`,
		},
		{
			name:      "proto3_full",
			msgAnchor: "oneof route",
			wantNext:  6,
			src: `syntax = "proto3";
package app.v1;

import "dep/opts.proto";
import "google/protobuf/any.proto";

option (dep.v1.file_badge) = "v3";

message Event {
  option (dep.v1.msg_holder) = {
    title: "ev",
    tiers: [TIER_SAFE],
    detail: {
      [type.googleapis.com/dep.v1.Payload]: {
        id: "ev1"
      }
    },
    [dep.v1.holder_note]: "p3"
  };
  reserved 10 to 12;
  reserved "old_" "concat_name";
  string event_id = 1 [(dep.v1.field_tier) = TIER_FAST, json_name = "eventId"];
  optional int64 seq = 2;
  repeated dep.v1.Payload records = 3;
  map<string, dep.v1.Payload> by_key = 4;
  oneof route {
    string topic = 5;
  }
}

enum EventKind {
  EVENT_KIND_UNSPECIFIED = 0;
  EVENT_KIND_CREATED = 1;
}

enum NegEnum {
  NEG_ZERO = 0;
  reserved 1 to max;
  NEG_A = -2147483648;
  NEG_B = -29;
}

service EventService {
  rpc Publish(Event) returns (dep.v1.Payload) {
    option (dep.v1.rpc_route) = "/v1/publish";
  }
}
`,
		},
		{
			name:      "edition2023_full",
			msgAnchor: "dep.v1.Payload body",
			wantNext:  4,
			src: `edition = "2023";
package app.v1;

import "dep/opts.proto";

option features.field_presence = IMPLICIT;
option (dep.v1.file_badge) = "ed2023";

message Invoice {
  option (dep.v1.msg_holder) = {
    title: "inv",
    [dep.v1.holder_note]: "2023"
  };
  string invoice_id = 1 [(dep.v1.field_tier) = TIER_SAFE, features.field_presence = EXPLICIT];
  repeated int32 amounts = 2 [features.repeated_field_encoding = EXPANDED];
  dep.v1.Payload body = 3;
}

enum NegEnum {
  NEG_ZERO = 0;
  reserved 1 to max;
  NEG_A = -2147483648;
  NEG_B = -29;
}
`,
		},
		{
			name:      "edition2024_full",
			msgAnchor: "oneof target",
			wantNext:  16,
			src: `edition = "2024";
package app.v1;

import "google/protobuf/any.proto";
import "dep/opts.proto";
import "dep/legacy_local.proto";
import "dep/legacy_cross.proto";

option features.field_presence = EXPLICIT;
option (dep.v1.file_badge) = "ed2024";
option (option) = "legacy_ext";

export message Order {
  option (dep.v1.msg_holder) = {
    tiers: [TIER_SAFE],
    sub: { enabled: true[dep.v1.sub_tag]: "ok" },
    detail: {
      [type.googleapis.com/dep.v1.Payload]: {
        id: "ord1"
      }
    },
    [dep.v1.holder_note]: "ed"
  };
  reserved 4 to 6;
  string order_id = 1 [(dep.v1.field_tier) = TIER_SAFE];
  dep.v1.Payload payload = 2;
  map<int32, dep.v1.Payload> by_num = 3;
  local enum InternalKind {
    INTERNAL_KIND_UNSPECIFIED = 0;
    INTERNAL_KIND_ACTIVE = 1;
  }
  InternalKind kind = 7;
  app.v1.local legacy_loc = 10;
  map<string, local> loc_map = 11;
  leg.v1.export cross_exp = 12;
  app.v1.local.Sub loc_sub = 13;
  app.v1.map.Sub map_sub = 14;
  repeated local rep_loc = 15;
  oneof target {
    string uri = 8;
    dep.v1.Tier tier = 9;
  }
}

extend local {
  int32 ext_loc = 101;
}

service OrderService {
  rpc Fetch(Order) returns (stream dep.v1.Payload) {
    option (dep.v1.rpc_route) = "/v1/fetch";
  }
  rpc CallLocal(local) returns (leg.v1.export);
  rpc CallStream(app.v1.stream) returns (stream stream);
}

export enum NegEnum {
  NEG_ZERO = 0;
  reserved 1 to max;
  NEG_A = -2147483648;
  NEG_B = -29;
}
`,
		},
		{
			name:      "google_rpc_and_keyword_pkgs_full",
			msgAnchor: "oneof route",
			wantNext:  5,
			src: `edition = "2024";
package google;

import "dep/opts.proto";
import "google/rpc/status.proto";
import "service/ep.proto";
import "msgpkg/item.proto";
import "grppkg/team.proto";

export message Response {
  rpc.Status err_status = 1 [(dep.v1.field_tier) = TIER_SAFE];
  service.v1.Endpoint ep = 2 [(dep.v1.field_tier) = TIER_FAST];
  .group.v1.Team team = 3;
  oneof route {
    message.v1.Item msg_item = 4 [(dep.v1.field_tier) = TIER_SAFE];
  }
}

export enum NegEnum {
  NEG_ZERO = 0;
  reserved 1 to max;
  NEG_A = -2147483648;
  NEG_B = -29;
}
`,
		},
	}

	triviaChoices := []string{
		" ",
		"   ",
		"\t",
		"\n  ",
		"\r\n  ",
		" /* option string fake = 1; */ ",
		" /* multi\n  message Fake { int32 x = 1; }\n*/ ",
		" // line comment option map<string, int32> fake = 2;\n  ",
		" // crlf comment extend Foo\r\n  ",
	}

	type liveTok struct {
		kind token.Kind
		text string
		sp   span.Span
	}

	needsSpaceBetween := func(prevKind token.Kind, prevText string, nextKind token.Kind, nextText string) bool {
		isWordLike := func(k token.Kind) bool {
			return k == token.KindIdent || k == token.KindInt || k == token.KindFloat || k == token.KindURLChars
		}
		if isWordLike(prevKind) && isWordLike(nextKind) {
			return true
		}
		if (prevKind == token.KindInt || prevKind == token.KindFloat) && nextText == "." {
			return true
		}
		if prevText == "." && (nextKind == token.KindInt || nextKind == token.KindFloat) {
			return true
		}
		if prevText == "/" && (nextText == "/" || nextText == "*") {
			return true
		}
		return false
	}

	assertCleanCompile := func(rt *rapid.T, ws *Workspace, snap *Snapshot, label string, src []byte) {
		sTest, err := snap.Update("app/main.proto", src)
		if err != nil {
			rt.Fatalf("%s: Update: %v", label, err)
		}
		res, err := sTest.Compile([]string{"app/main.proto"}, CompileOptions{})
		if err != nil {
			rt.Fatalf("%s: Compile error: %v\nsrc:\n%s", label, err, string(src))
		}
		if res.HasErrors() {
			rt.Fatalf("%s: unexpected compile diagnostics: %+v\nsrc:\n%s", label, res.Diagnostics(), string(src))
		}
	}

	readOnlyDeps := []string{
		"dep/opts.proto",
		"dep/extra.proto",
		"dep/legacy_local.proto",
		"dep/legacy_cross.proto",
		"google/rpc/status.proto",
		"service/ep.proto",
		"msgpkg/item.proto",
		"grppkg/team.proto",
	}
	origSnaps := make(map[string]*Snapshot, len(templates))
	for _, tmpl := range templates {
		wsOrig, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dep/opts.proto":          depOptsProto,
				"dep/extra.proto":         extraProto,
				"dep/legacy_local.proto":  legacyLocalProto,
				"dep/legacy_cross.proto":  legacyCrossProto,
				"google/rpc/status.proto": googleRpcStatusProto,
				"service/ep.proto":        serviceEpProto,
				"msgpkg/item.proto":       msgPkgItemProto,
				"grppkg/team.proto":       groupPkgTeamProto,
				"app/main.proto":          []byte(tmpl.src),
			}),
			Files:                  []string{"app/main.proto"},
			ReadOnlyFiles:          readOnlyDeps,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("New(orig %s): %v", tmpl.name, err)
		}
		origSnaps[tmpl.name] = wsOrig.Snapshot()
	}

	rapid.Check(t, func(rt *rapid.T) {
		tmpl := rapid.SampledFrom(templates).Draw(rt, "tmpl")

		// Lex the template and inject arbitrary legal trivia (spaces, CRLF/LF newlines, inline/multiline block & line comments).
		lx := token.NewLexer([]byte(tmpl.src), token.DefaultOptions())
		var origToks []liveTok
		for {
			tk := lx.Next()
			if tk.Kind == token.KindEOF {
				break
			}
			origToks = append(origToks, liveTok{
				kind: tk.Kind,
				text: tmpl.src[tk.Span.Start:tk.Span.End],
				sp:   tk.Span,
			})
		}

		var buf strings.Builder
		var mutToks []liveTok
		var commentInteriorSpans []span.Span

		appendTrivia := func(tr string) {
			base := buf.Len()
			buf.WriteString(tr)
			if idx := strings.Index(tr, "/*"); idx >= 0 {
				endIdx := strings.Index(tr[idx+2:], "*/")
				if endIdx >= 0 {
					cStart := base + idx + 1
					cEnd := base + idx + 2 + endIdx + 1 // strictly before final '/'
					if cEnd > cStart {
						commentInteriorSpans = append(commentInteriorSpans, span.Span{Start: cStart, End: cEnd})
					}
				}
			} else if idx := strings.Index(tr, "//"); idx >= 0 {
				nlIdx := strings.IndexByte(tr[idx:], '\n')
				cStart := base + idx + 1
				cEnd := base + len(tr)
				if nlIdx >= 0 {
					cEnd = base + idx + nlIdx
				}
				if cEnd >= cStart {
					commentInteriorSpans = append(commentInteriorSpans, span.Span{Start: cStart, End: cEnd})
				}
			}
		}

		// Notice `[type.googleapis.com/dep.v1.Payload]` uses `/` in `syntax/aggregate.go` (`parseMessageFieldName` lexes URL domain tokens;
		// protobuf textformat allows whitespace around `[` and `]`, while `type.googleapis.com/dep.v1.Payload` inside `[...]` is a type URL).
		inTypeURL := false
		for i, tk := range origToks {
			if i > 0 {
				prev := origToks[i-1]
				if prev.text == "[" && i+2 < len(origToks) && origToks[i].text == "type" {
					inTypeURL = true
				}
				if tk.text == "]" {
					inTypeURL = false
				}
				// Keep `type.googleapis.com/dep.v1.Payload` contiguous when `inTypeURL` (protoc textformat type URL token rule),
				// while freely mutating trivia everywhere else (including immediately after `[` and before `]`, inside `( ... )`, across `= 1;`, etc.)!
				keepContiguousURL := inTypeURL && prev.text != "["
				if !keepContiguousURL {
					if rapid.IntRange(0, 3).Draw(rt, "inject") == 0 {
						appendTrivia(rapid.SampledFrom(triviaChoices).Draw(rt, "triv"))
					} else if needsSpaceBetween(prev.kind, prev.text, tk.kind, tk.text) || origToks[i].sp.Start > prev.sp.End {
						buf.WriteByte(' ')
					}
				}
			}
			start := buf.Len()
			buf.WriteString(tk.text)
			mutToks = append(mutToks, liveTok{
				kind: tk.kind,
				text: tk.text,
				sp:   span.Span{Start: start, End: buf.Len()},
			})
		}
		if rapid.Bool().Draw(rt, "eof_comment") {
			appendTrivia("\n// trailing eof comment option message = 1;")
		} else {
			buf.WriteByte('\n')
		}

		mutSrc := []byte(buf.String())
		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dep/opts.proto":          depOptsProto,
				"dep/extra.proto":         extraProto,
				"dep/legacy_local.proto":  legacyLocalProto,
				"dep/legacy_cross.proto":  legacyCrossProto,
				"google/rpc/status.proto": googleRpcStatusProto,
				"service/ep.proto":        serviceEpProto,
				"msgpkg/item.proto":       msgPkgItemProto,
				"grppkg/team.proto":       groupPkgTeamProto,
				"app/main.proto":          mutSrc,
			}),
			Files:                  []string{"app/main.proto"},
			ReadOnlyFiles:          readOnlyDeps,
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatalf("New: %v", err)
		}
		snap := ws.Snapshot()

		// Oracle 1: Trivia-injected source must compile cleanly with zero errors.
		assertCleanCompile(rt, ws, snap, "baseline_trivia_mutated", mutSrc)

		// Oracle 2: Every offset strictly inside any comment MUST suppress Completions, NextMessageFieldNumber, and SuggestFieldNumber.
		for _, csp := range commentInteriorSpans {
			probe := rapid.IntRange(csp.Start, csp.End).Draw(rt, "cmt_off")
			if items, err := snap.Completions("app/main.proto", probe); err != nil || len(items) != 0 {
				rt.Fatalf("Completions inside comment at %d (%+v) = (%+v, %v), want empty\nsrc:\n%s",
					probe, csp, items, err, string(mutSrc))
			}
			if tag, ok, err := snap.NextMessageFieldNumber("app/main.proto", probe); err != nil || ok {
				rt.Fatalf("NextMessageFieldNumber inside comment at %d (%+v) = (%d, %v, %v), want false",
					probe, csp, tag, ok, err)
			}
			if sug, ok, err := snap.SuggestFieldNumber("app/main.proto", probe); err != nil || ok {
				rt.Fatalf("SuggestFieldNumber inside comment at %d (%+v) = (%+v, %v, %v), want false",
					probe, csp, sug, ok, err)
			}
		}

		// Oracle 3: SuggestFieldNumber on any non-comment offset of a valid file MUST NEVER report NeedsQuickFix=true,
		// and applying its renumbering edit MUST compile with zero errors!
		for range 10 {
			off := rapid.IntRange(0, len(mutSrc)).Draw(rt, "sug_off")
			sug, ok, err := snap.SuggestFieldNumber("app/main.proto", off)
			if err != nil {
				rt.Fatalf("SuggestFieldNumber(%d): %v", off, err)
			}
			if !ok {
				continue
			}
			if sug.NeedsQuickFix {
				rt.Fatalf("SuggestFieldNumber(%d) reported NeedsQuickFix=true (%+v) on already-valid file:\n%s",
					off, sug, string(mutSrc))
			}
			patched, err := ApplyEdits(mutSrc, []TextEdit{sug.Edit})
			if err != nil {
				rt.Fatalf("ApplyEdits(SuggestFieldNumber %+v): %v", sug, err)
			}
			assertCleanCompile(rt, ws, snap, fmt.Sprintf("suggest_field_number_off_%d", off), patched)
		}

		// Oracle 4: Non-circular CST-ground-truth Completions & ApplyEdits -> Compile round-trip:
		//   - ReplaceSpan bounds & full active-ident coverage
		//   - Derive the ground-truth expected candidate directly from the enclosing CST node at `tk`
		//     (`KindTypeRef`, `KindOptionNamePart`, `KindMessageFieldName`, `KindImportDecl` string),
		//     asserting that the ground-truth candidate IS emitted and that `ApplyEdits` using its
		//     `ReplaceSpan` compiles with zero errors (catching any mid-chain or boundary truncation)!
		tree := syntax.Parse(mutSrc, syntax.Options{File: "app/main.proto"})
		for range 20 {
			tk := mutToks[rapid.IntRange(0, len(mutToks)-1).Draw(rt, "tok_idx")]
			probeOff := rapid.IntRange(tk.sp.Start, tk.sp.End).Draw(rt, "in_tok_off")
			items, err := snap.Completions("app/main.proto", probeOff)
			if err != nil {
				rt.Fatalf("Completions(%d): %v", probeOff, err)
			}
			ctx := analyzeCursor(tree, probeOff)
			for _, it := range items {
				if it.ReplaceSpan.Start < 0 || it.ReplaceSpan.End < it.ReplaceSpan.Start || it.ReplaceSpan.End > len(mutSrc) ||
					probeOff < it.ReplaceSpan.Start || probeOff > it.ReplaceSpan.End {
					rt.Fatalf("invalid ReplaceSpan %+v at off=%d", it.ReplaceSpan, probeOff)
				}
				if (it.Kind == CompletionKeyword) != (it.KeywordRole != KeywordNone) {
					rt.Fatalf("KeywordRole invariant violated on %+v", it)
				}
				if ctx.hasActiveTok && ctx.activeTok.Kind() == token.KindIdent &&
					(it.ReplaceSpan.Start > ctx.activeTok.Span().Start || it.ReplaceSpan.End < ctx.activeTok.Span().End) {
					rt.Fatalf("truncated active-ident ReplaceSpan %+v for activeTok=%q (%+v) at off=%d item=%+v\nsrc:\n%s",
						it.ReplaceSpan, ctx.activeTok.Text(), ctx.activeTok.Span(), probeOff, it, string(mutSrc))
				}
			}

			if cstTok, hasCSTTok := cursorTokenAt(tree.Root(), probeOff); hasCSTTok {
				cstKind := cstTok.Kind()
				cstText := cstTok.Text()
				cstSpan := cstTok.Span()
				verifyGroundTruthRoundTrip := func(slotKind string, pred func(CompletionItem) bool) {
					idx := slices.IndexFunc(items, func(it CompletionItem) bool {
						return it.ImportPath == "" && pred(it)
					})
					if idx < 0 {
						rt.Fatalf("%s at off=%d (tok=%q %+v): missing ground-truth candidate in %+v\nsrc:\n%s",
							slotKind, probeOff, cstText, cstSpan, items, string(mutSrc))
					}
					chosen := items[idx]
					patched, aErr := ApplyEdits(mutSrc, []TextEdit{{Span: chosen.ReplaceSpan, NewText: chosen.InsertText}})
					if aErr != nil {
						rt.Fatalf("%s ApplyEdits(%+v) error: %v", slotKind, chosen, aErr)
					}
					assertCleanCompile(rt, ws, snap, fmt.Sprintf("%s_%s_at_%d", slotKind, chosen.Label, probeOff), patched)
				}

				for anc := range tokAncestorChain(cstTok) {
					switch anc.Kind() {
					case cst.KindTypeRef:
						trView, _ := syntax.CastTypeRef(anc)
						wantType := trView.Text()
						verifyGroundTruthRoundTrip("TypeRef", func(it CompletionItem) bool {
							return it.InsertText == wantType || "."+it.InsertText == wantType
						})
					case cst.KindOptionNamePart:
						part, _ := syntax.CastOptionNamePart(anc)
						if part.IsExtension() {
							lp, hasLP := part.LParen()
							rp, hasRP := part.RParen()
							if hasLP && hasRP && probeOff >= lp.Span().Start && probeOff <= rp.Span().Start {
								wantParen := "(" + part.Text() + ")"
								verifyGroundTruthRoundTrip("OptionExtPart", func(it CompletionItem) bool {
									return it.Label == wantParen
								})
							}
						} else if cstKind == token.KindIdent {
							wantStep := part.Text()
							verifyGroundTruthRoundTrip("OptionStepPart", func(it CompletionItem) bool {
								return it.Label == wantStep
							})
						}
					case cst.KindMessageFieldName:
						fn, _ := syntax.CastMessageFieldName(anc)
						if fn.IsBracketed() {
							lb, hasLB := fn.LBrack()
							rb, hasRB := fn.RBrack()
							if hasLB && hasRB && probeOff >= lb.Span().Start && probeOff <= rb.Span().Start {
								var inner strings.Builder
								for t := range fn.Node().Tokens() {
									if t.Kind() == token.KindEOF {
										break
									}
									if t.Span().End <= lb.Span().End || t.Span().Start >= rb.Span().Start {
										continue
									}
									inner.WriteString(t.Text())
								}
								wantBrack := "[" + inner.String() + "]"
								verifyGroundTruthRoundTrip("BracketFieldName", func(it CompletionItem) bool {
									return it.Label == wantBrack
								})
							}
						} else if idTok, hasID := fn.IdentToken(); hasID && cstKind == token.KindIdent {
							wantKey := idTok.Text()
							verifyGroundTruthRoundTrip("MessageFieldName", func(it CompletionItem) bool {
								return it.Label == wantKey
							})
						}
					case cst.KindImportDecl:
						if cstKind == token.KindString && probeOff > cstSpan.Start && probeOff < cstSpan.End {
							wantImp := strings.Trim(cstText, "\"")
							verifyGroundTruthRoundTrip("ImportPath", func(it CompletionItem) bool {
								return it.Kind == CompletionImportPath && it.Label == wantImp
							})
						}
					}
				}
			}

			// Also round-trip any exact single-token enum/bool value or non-brace keyword candidate matching `tk.text`.
			for _, it := range items {
				if it.ImportPath == "" && it.Label == tk.text &&
					(it.Kind == CompletionEnumValue || it.KeywordRole == KeywordBoolLiteral || it.KeywordRole == KeywordStreamModifier) {
					patched, aErr := ApplyEdits(mutSrc, []TextEdit{{Span: it.ReplaceSpan, NewText: it.InsertText}})
					if aErr != nil {
						rt.Fatalf("ApplyEdits(%+v) error: %v", it, aErr)
					}
					assertCleanCompile(rt, ws, snap, fmt.Sprintf("value_or_kw_%s_at_%d", it.Label, probeOff), patched)
				}
			}

			// Oracle 5: Truncated prefix at `probeOff` (`mutSrc[:probeOff]`) never panics or violates ReplaceSpan bounds.
			truncSrc := mutSrc[:probeOff]
			sTrunc, uErr := snap.Update("app/main.proto", truncSrc)
			if uErr != nil {
				rt.Fatalf("Update(trunc): %v", uErr)
			}
			tItems, cErr := sTrunc.Completions("app/main.proto", len(truncSrc))
			if cErr != nil {
				rt.Fatalf("Completions(trunc %d): %v", probeOff, cErr)
			}
			for _, it := range tItems {
				if it.ReplaceSpan.Start < 0 || it.ReplaceSpan.End < it.ReplaceSpan.Start || it.ReplaceSpan.End > len(truncSrc) ||
					len(truncSrc) < it.ReplaceSpan.Start || len(truncSrc) > it.ReplaceSpan.End {
					rt.Fatalf("trunc invalid ReplaceSpan %+v at len=%d", it.ReplaceSpan, len(truncSrc))
				}
			}
		}

		// Oracle 4b: Whole-node non-comment span sweep (including whitespace & newline gaps between tokens)
		// across KindTypeRef, KindOptionNamePart, KindMessageFieldName, and KindSignedNumber (`NEG_B = -29;`).
		isInsideMutatedComment := func(off int) bool {
			for _, csp := range commentInteriorSpans {
				if csp.Start <= off && off <= csp.End {
					return true
				}
			}
			return false
		}
		type nodeSpanOracle struct {
			kind  string
			sp    span.Span
			match func(CompletionItem) bool
		}
		var spanOracles []nodeSpanOracle
		var collectSpanOracles func(n cst.Node)
		collectSpanOracles = func(n cst.Node) {
			switch n.Kind() {
			case cst.KindTypeRef:
				trView, _ := syntax.CastTypeRef(n)
				wantType := trView.Text()
				if wantType != "group" {
					spanOracles = append(spanOracles, nodeSpanOracle{
						kind: "TypeRefGap",
						sp:   n.Span(),
						match: func(it CompletionItem) bool {
							return it.InsertText == wantType || "."+it.InsertText == wantType
						},
					})
				}
			case cst.KindOptionNamePart:
				part, _ := syntax.CastOptionNamePart(n)
				if part.IsExtension() {
					lp, hasLP := part.LParen()
					rp, hasRP := part.RParen()
					if hasLP && hasRP {
						pStart := lp.Span().Start
						if cTok, cOK := cursorTokenAt(tree.Root(), pStart); !cOK || cTok.Span() != lp.Span() {
							pStart = lp.Span().End
						}
						wantParen := "(" + part.Text() + ")"
						spanOracles = append(spanOracles, nodeSpanOracle{
							kind: "OptionExtGap",
							sp:   span.Span{Start: pStart, End: rp.Span().Start},
							match: func(it CompletionItem) bool {
								return it.Label == wantParen
							},
						})
					}
				}
			case cst.KindMessageFieldName:
				fn, _ := syntax.CastMessageFieldName(n)
				if fn.IsBracketed() {
					lb, hasLB := fn.LBrack()
					rb, hasRB := fn.RBrack()
					if hasLB && hasRB {
						bStart := lb.Span().Start
						if cTok, cOK := cursorTokenAt(tree.Root(), bStart); !cOK || cTok.Span() != lb.Span() {
							bStart = lb.Span().End
						}
						var inner strings.Builder
						for t := range fn.Node().Tokens() {
							if t.Kind() == token.KindEOF {
								break
							}
							if t.Span().End <= lb.Span().End || t.Span().Start >= rb.Span().Start {
								continue
							}
							inner.WriteString(t.Text())
						}
						wantBrack := "[" + inner.String() + "]"
						spanOracles = append(spanOracles, nodeSpanOracle{
							kind: "BracketFieldGap",
							sp:   span.Span{Start: bStart, End: rb.Span().Start},
							match: func(it CompletionItem) bool {
								return it.Label == wantBrack
							},
						})
					}
				}
			case cst.KindSignedNumber:
				sn, _ := syntax.CastSignedNumber(n)
				minus, hasMinus := sn.Minus()
				lit, hasLit := sn.Literal()
				if hasMinus && hasLit && lit.Text() == "29" {
					spanOracles = append(spanOracles, nodeSpanOracle{
						kind: "NegEnumGap",
						sp:   span.Span{Start: minus.Span().Start, End: lit.Span().Start + 1},
						match: func(it CompletionItem) bool {
							return it.Kind == CompletionFieldNumber && it.Label == "-2147483647"
						},
					})
				}
			}
			for ch := range n.ChildNodes() {
				collectSpanOracles(ch)
			}
		}
		collectSpanOracles(tree.Root())
		for _, so := range spanOracles {
			gapOff := rapid.IntRange(so.sp.Start, so.sp.End).Draw(rt, "gap_off")
			if isInsideMutatedComment(gapOff) {
				continue
			}
			gItems, gErr := snap.Completions("app/main.proto", gapOff)
			if gErr != nil {
				rt.Fatalf("%s Completions(%d): %v", so.kind, gapOff, gErr)
			}
			gIdx := slices.IndexFunc(gItems, func(it CompletionItem) bool {
				return it.ImportPath == "" && so.match(it)
			})
			if gIdx < 0 {
				rt.Fatalf("%s at off=%d (%+v): missing ground-truth candidate in %+v\nsrc:\n%s",
					so.kind, gapOff, so.sp, gItems, string(mutSrc))
			}
			chosen := gItems[gIdx]
			patched, aErr := ApplyEdits(mutSrc, []TextEdit{{Span: chosen.ReplaceSpan, NewText: chosen.InsertText}})
			if aErr != nil {
				rt.Fatalf("%s ApplyEdits(%+v): %v", so.kind, chosen, aErr)
			}
			assertCleanCompile(rt, ws, snap, fmt.Sprintf("%s_%s_at_%d", so.kind, chosen.Label, gapOff), patched)
		}

		// Oracle 6: Metamorphic `Locate` & `Hover` invariance across `origToks[k] <-> mutToks[k]`,
		// plus `NextMessageFieldNumber` invariance inside the primary top-level message body!
		snapOrig := origSnaps[tmpl.name]
		for range 10 {
			k := rapid.IntRange(0, len(origToks)-1).Draw(rt, "meta_idx")
			if origToks[k].kind != token.KindIdent {
				continue
			}
			origLoc, err := snapOrig.Locate("app/main.proto", origToks[k].sp.Start)
			if err != nil {
				rt.Fatalf("orig Locate(%d): %v", origToks[k].sp.Start, err)
			}
			mutLoc, err := snap.Locate("app/main.proto", mutToks[k].sp.Start)
			if err != nil {
				rt.Fatalf("mut Locate(%d): %v", mutToks[k].sp.Start, err)
			}
			if origLoc.Kind != mutLoc.Kind || origLoc.EnclosingScope != mutLoc.EnclosingScope {
				rt.Fatalf("Locate metamorphic drift on %q: orig=(%v, %s) mut=(%v, %s)",
					origToks[k].text, origLoc.Kind, origLoc.EnclosingScope, mutLoc.Kind, mutLoc.EnclosingScope)
			}
			if (origLoc.Symbol == nil) != (mutLoc.Symbol == nil) ||
				(origLoc.Symbol != nil && (origLoc.Symbol.FullName != mutLoc.Symbol.FullName || origLoc.Symbol.Kind != mutLoc.Symbol.Kind || origLoc.Symbol.File != mutLoc.Symbol.File)) {
				rt.Fatalf("Locate Symbol metamorphic drift on %q: orig=%+v mut=%+v", origToks[k].text, origLoc.Symbol, mutLoc.Symbol)
			}

			origHov, err := snapOrig.Hover("app/main.proto", origToks[k].sp.Start)
			if err != nil {
				rt.Fatalf("orig Hover(%d): %v", origToks[k].sp.Start, err)
			}
			mutHov, err := snap.Hover("app/main.proto", mutToks[k].sp.Start)
			if err != nil {
				rt.Fatalf("mut Hover(%d): %v", mutToks[k].sp.Start, err)
			}
			if (origHov == nil) != (mutHov == nil) {
				rt.Fatalf("Hover nil drift on %q: orig=%+v mut=%+v", origToks[k].text, origHov, mutHov)
			}
			if origHov != nil {
				origFeatMD := formatHoverFeaturesMarkdown(origHov.Features, origHov.Kind, origHov.Descriptor)
				mutFeatMD := formatHoverFeaturesMarkdown(mutHov.Features, mutHov.Kind, mutHov.Descriptor)
				if origHov.FullName != mutHov.FullName || origHov.Kind != mutHov.Kind ||
					origHov.Signature != mutHov.Signature || origHov.WireInfo != mutHov.WireInfo ||
					!proto.Equal(origHov.Features, mutHov.Features) || origFeatMD != mutFeatMD {
					rt.Fatalf("Hover metadata drift on %q:\norig=%+v\nmut=%+v", origToks[k].text, origHov, mutHov)
				}
				if md := mutHov.Markdown(); md == "" || !strings.Contains(md, mutHov.Signature) {
					rt.Fatalf("Hover Markdown missing signature %q: %q", mutHov.Signature, md)
				}
			}
		}

		// Oracle 7: Unimported completion + PlanImportEdit AND SuggestedImports + PlanImportEdit round-trip -> Compile!
		for _, ch := range slices.Collect(tree.Root().ChildNodes()) {
			if ch.Kind() != cst.KindMessageDecl {
				continue
			}
			rb, hasRB := findLastChildSymbol(ch, "}")
			if !hasRB {
				continue
			}
			insAt := rb.Span().Start
			nextTag, okTag, tErr := snap.NextMessageFieldNumber("app/main.proto", insAt)
			if tErr != nil || !okTag || nextTag != tmpl.wantNext {
				rt.Fatalf("NextMessageFieldNumber at message close = (%d, %v, %v), want (%d, true, nil)",
					nextTag, okTag, tErr, tmpl.wantNext)
			}

			// 7a. Unimported custom option completion `(extra.v1.extra_msg` + PlanImportEdit -> Compile!
			stubOpt := "  option (extra.v1.extra_msg"
			optBuf := slices.Concat(mutSrc[:insAt], []byte("\n"+stubOpt+" = \"ok\";\n"), mutSrc[insAt:])
			optCursor := insAt + 1 + len(stubOpt)
			sOpt, err := snap.Update("app/main.proto", optBuf)
			if err != nil {
				rt.Fatalf("Update(optBuf): %v", err)
			}
			optItems, err := sOpt.Completions("app/main.proto", optCursor)
			if err != nil {
				rt.Fatalf("Completions(optBuf): %v", err)
			}
			extraOptIdx := slices.IndexFunc(optItems, func(it CompletionItem) bool { return it.Label == "(extra.v1.extra_msg_note)" })
			if extraOptIdx < 0 || optItems[extraOptIdx].ImportPath != "dep/extra.proto" {
				rt.Fatalf("missing unimported (extra.v1.extra_msg_note) completion: %+v", optItems)
			}
			extraOptItem := optItems[extraOptIdx]
			impEdit, already, okImp, err := sOpt.PlanImportEdit("app/main.proto", extraOptItem.ImportPath)
			if err != nil || !okImp || already {
				rt.Fatalf("PlanImportEdit(%q) = (%+v, %v, %v, %v)", extraOptItem.ImportPath, impEdit, already, okImp, err)
			}
			patchedOpt, err := ApplyEdits(optBuf, []TextEdit{
				impEdit,
				{Span: extraOptItem.ReplaceSpan, NewText: extraOptItem.InsertText},
			})
			if err != nil {
				rt.Fatalf("ApplyEdits(unimported option + import): %v", err)
			}
			assertCleanCompile(rt, ws, snap, "unimported_option_plus_plan_import_edit", patchedOpt)

			// 7b. SuggestedImports at leading `(` on unimported `(extra.v1.extra_msg_note) = "ok";` + PlanImportEdit -> Compile!
			fullUnimpOpt := "\n  option (extra.v1.extra_msg_note) = \"ok\";\n"
			unimpBuf := slices.Concat(mutSrc[:insAt], []byte(fullUnimpOpt), mutSrc[insAt:])
			openParenOff := insAt + strings.Index(fullUnimpOpt, "(")
			sUnimp, err := snap.Update("app/main.proto", unimpBuf)
			if err != nil {
				rt.Fatalf("Update(unimpBuf): %v", err)
			}
			sugImps, err := sUnimp.SuggestedImports("app/main.proto", openParenOff)
			if err != nil || !slices.Contains(sugImps, "dep/extra.proto") {
				rt.Fatalf("SuggestedImports at '(' = (%v, %v), want dep/extra.proto", sugImps, err)
			}
			impEdit2, already2, okImp2, err := sUnimp.PlanImportEdit("app/main.proto", "dep/extra.proto")
			if err != nil || !okImp2 || already2 {
				rt.Fatalf("PlanImportEdit(SuggestedImports) = (%+v, %v, %v, %v)", impEdit2, already2, okImp2, err)
			}
			patchedSuggested, err := ApplyEdits(unimpBuf, []TextEdit{impEdit2})
			if err != nil {
				rt.Fatalf("ApplyEdits(SuggestedImports): %v", err)
			}
			assertCleanCompile(rt, ws, snap, "suggested_imports_plus_plan_import_edit", patchedSuggested)
			break
		}
	})
}

func TestRecoveredMultiTokenOneofLeftEdgeBracketsNegEnumAndEdition2024OneofVisibilityTypes(t *testing.T) {
	t.Parallel()

	depProto := []byte(`syntax = "proto2";
package dep.v1;
import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";

enum Tier {
  TIER_FAST = 1;
  TIER_SAFE = 2;
}

message Payload {
  optional string id = 1;
}

message SubOpt {
  optional string label = 1;
  optional bool enabled = 2;
  optional int32 count = 3;
  extensions 100 to 199;
}

extend SubOpt {
  optional string sub_note = 101;
}

message Holder {
  optional string title = 1;
  optional SubOpt sub = 2;
  repeated Tier tiers = 3;
  optional google.protobuf.Any detail = 4;
  extensions 100 to 199;
}

extend Holder {
  optional string holder_note = 101;
}

extend google.protobuf.FileOptions {
  optional string file_badge = 50001;
  optional Holder msg_holder = 50002;
}

extend google.protobuf.MessageOptions {
  optional Holder msg_opt_holder = 50003;
}

extend google.protobuf.FieldOptions {
  optional string field_note = 50011;
}
`)

	legacyLocalTypesProto := []byte(`syntax = "proto3";
package app.v1;

// In Proto3, ` + "`local`" + ` and ` + "`export`" + ` are valid message names that can be referenced
// as field types inside Edition 2024 ` + "`oneof`" + ` and ` + "`extend`" + ` blocks per REQ-syntax-grammar-and-recovery.
message local {
  string v = 1;
}

message export {
  string v = 1;
}
`)

	newSnap := func(mainSrc string) (*Workspace, *Snapshot) {
		t.Helper()
		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dep/opts.proto":         depProto,
				"app/legacy_types.proto": legacyLocalTypesProto,
				"app/main.proto":         []byte(mainSrc),
			}),
			Files:                  []string{"app/main.proto"},
			ReadOnlyFiles:          []string{"dep/opts.proto", "app/legacy_types.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return ws, ws.Snapshot()
	}

	// 1. Multi-token field stubs above `oneof choice { ... }` preserve oneof containment, disallow message-only keywords, and reserve inner tags.
	for _, stub := range []string{
		"repeated string",
		"optional",
		"dep.v1.Payload",
		".dep.v1.Payload",
		"dep.v1.",
		"map<string, int32>",
		"map<string",
		"string unfinished_name",
	} {
		src := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message Outer {\n  int32 a = 1;\n  %s\n  oneof choice {\n    string untagged_first\n    int32 x = 2;\n    string y = \n  }\n}\n", stub)
		_, snap := newSnap(src)

		stubEnd := strings.Index(src, stub) + len(stub)
		if next, ok, err := snap.NextMessageFieldNumber("app/main.proto", stubEnd); err != nil || !ok || next != 3 {
			t.Fatalf("stub %q NextMessageFieldNumber(stubEnd) = (%d, %v, %v), want (3, true, nil)", stub, next, ok, err)
		}

		oneofBodyOff := strings.Index(src, "oneof choice {\n") + len("oneof choice {\n  ")
		bodyItems, err := snap.Completions("app/main.proto", oneofBodyOff)
		if err != nil {
			t.Fatalf("stub %q Completions(oneofBody): %v", stub, err)
		}
		for _, forbidden := range []string{"repeated", "optional", "required", "map", "oneof", "message", "enum", "reserved", "extensions", "extend", "export", "local"} {
			if slices.ContainsFunc(bodyItems, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == forbidden }) {
				t.Fatalf("stub %q leaked message-only keyword %q into recovered oneof body: %+v", stub, forbidden, bodyItems)
			}
		}

		yEqOff := strings.Index(src, "string y = ") + len("string y = ")
		tagItems, err := snap.Completions("app/main.proto", yEqOff)
		if err != nil || len(tagItems) != 1 || tagItems[0].Label != "3" {
			t.Fatalf("stub %q Completions(string y = |) = (%+v, %v), want field number 3", stub, tagItems, err)
		}

		untaggedOff := strings.Index(src, "string untagged_first") + len("string untagged_first")
		sug, ok, err := snap.SuggestFieldNumber("app/main.proto", untaggedOff)
		if err != nil || !ok || !sug.NeedsQuickFix || sug.Number != 3 {
			t.Fatalf("stub %q SuggestFieldNumber(untagged_first) = (%+v, %v, %v), want Number=3 NeedsQuickFix=true", stub, sug, ok, err)
		}
	}

	// 2. Left-edge `(` on options and left-edge / spaced `[` on bracketed aggregate keys replace the full delimiter span cleanly.
	leftEdgeParenSrc := "syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_badge) = \"v2\";\nmessage M {\n  string id = 1 [(dep.v1.field_note) = \"n\"];\n}\n"
	wsParen, snapParen := newSnap(leftEdgeParenSrc)
	for _, needle := range []string{"(dep.v1.file_badge)", "(dep.v1.field_note)"} {
		lpOff := strings.Index(leftEdgeParenSrc, needle)
		items, err := snapParen.Completions("app/main.proto", lpOff)
		if err != nil {
			t.Fatalf("Completions(%s at '('): %v", needle, err)
		}
		idx := slices.IndexFunc(items, func(it CompletionItem) bool { return it.Label == needle })
		if idx < 0 {
			t.Fatalf("missing %s at left edge '(': %+v", needle, items)
		}
		patched, err := ApplyEdits([]byte(leftEdgeParenSrc), []TextEdit{{Span: items[idx].ReplaceSpan, NewText: items[idx].InsertText}})
		if err != nil || string(patched) != leftEdgeParenSrc {
			t.Fatalf("left-edge '(' ApplyEdits(%s) = %q (err=%v), want exact round-trip", needle, string(patched), err)
		}
		sPatched, _ := snapParen.Update("app/main.proto", patched)
		if res, err := sPatched.Compile([]string{"app/main.proto"}, CompileOptions{}); err != nil || res.HasErrors() {
			t.Fatalf("left-edge '(' Compile(%s): err=%v diags=%+v", needle, err, res.Diagnostics())
		}
		_ = wsParen
	}

	for _, tc := range []struct {
		name       string
		src        string
		cursor     int
		pick       string
		wantSubstr string
	}{
		{
			name:       "closed_bracket_with_colon_left_edge",
			src:        "syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder) = { [dep.v1.holder_note]: \"hi\" };\n",
			cursor:     strings.Index("syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder) = { [dep.v1.holder_note]: \"hi\" };\n", "[dep.v1.holder_note]"),
			pick:       "[dep.v1.holder_note]",
			wantSubstr: "{ [dep.v1.holder_note]: \"hi\" };",
		},
		{
			name:       "closed_bracket_without_colon_left_edge",
			src:        "syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder) = { [dep.v1.holder_note] };\n",
			cursor:     strings.Index("syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder) = { [dep.v1.holder_note] };\n", "[dep.v1.holder_note]"),
			pick:       "[dep.v1.holder_note]",
			wantSubstr: "{ [dep.v1.holder_note]:  };",
		},
		{
			name:       "unclosed_spaced_bracket_after_open",
			src:        "syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder) = { [ dep.v1.holder_note\n",
			cursor:     strings.Index("syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder) = { [ dep.v1.holder_note\n", "[ ") + 1,
			pick:       "[dep.v1.holder_note]",
			wantSubstr: "{ [dep.v1.holder_note]: \n",
		},
		{
			name:       "unclosed_bracket_before_existing_colon",
			src:        "syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder) = { [dep.v1.holder_note: \"hi\" };\n",
			cursor:     strings.Index("syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder) = { [dep.v1.holder_note: \"hi\" };\n", "[dep.v1.holder_note"),
			pick:       "[dep.v1.holder_note]",
			wantSubstr: "{ [dep.v1.holder_note]: \"hi\" };",
		},
	} {
		_, snap := newSnap(tc.src)
		items, err := snap.Completions("app/main.proto", tc.cursor)
		if err != nil {
			t.Fatalf("%s Completions: %v", tc.name, err)
		}
		idx := slices.IndexFunc(items, func(it CompletionItem) bool { return it.Label == tc.pick })
		if idx < 0 {
			t.Fatalf("%s missing %q in %+v", tc.name, tc.pick, items)
		}
		patched, err := ApplyEdits([]byte(tc.src), []TextEdit{{Span: items[idx].ReplaceSpan, NewText: items[idx].InsertText}})
		if err != nil || !strings.Contains(string(patched), tc.wantSubstr) {
			t.Fatalf("%s ApplyEdits = %q (err=%v), want substring %q", tc.name, string(patched), err, tc.wantSubstr)
		}
	}

	// 3. Multi-line and spaced negative enum completions (`V = -\n  12;`, `V = - |12;`, `V = - |`, and next-line ident guard).
	multiNegEnum := "syntax = \"proto2\";\nenum E {\n  reserved 0 to max;\n  A = -2147483648;\n  V = - // neg comment\n    12;\n}\n"
	_, snapNeg := newSnap(multiNegEnum)
	for _, off := range []int{
		strings.Index(multiNegEnum, "- //"),
		strings.Index(multiNegEnum, "- //") + 1,
		strings.Index(multiNegEnum, "12;"),
	} {
		items, err := snapNeg.Completions("app/main.proto", off)
		if err != nil || len(items) != 1 || items[0].Label != "-11" {
			t.Fatalf("multi-line neg enum Completions(%d) = (%+v, %v), want -11", off, items, err)
		}
		patched, err := ApplyEdits([]byte(multiNegEnum), []TextEdit{{Span: items[0].ReplaceSpan, NewText: items[0].InsertText}})
		if err != nil || !strings.Contains(string(patched), "  V = -11;\n}") {
			t.Fatalf("multi-line neg enum ApplyEdits(%d) = %q (err=%v)", off, string(patched), err)
		}
	}

	incompleteSpacedNeg := "syntax = \"proto2\";\nenum E {\n  reserved 0 to max;\n  A = -2147483648;\n  V = - \n}\n"
	_, snapIncNeg := newSnap(incompleteSpacedNeg)
	spacedOff := strings.Index(incompleteSpacedNeg, "V = - ") + len("V = - ")
	incItems, err := snapIncNeg.Completions("app/main.proto", spacedOff)
	if err != nil || len(incItems) != 1 || incItems[0].Label != "-2147483647" {
		t.Fatalf("incomplete spaced neg enum Completions = (%+v, %v), want -2147483647", incItems, err)
	}
	patchedIncNeg, err := ApplyEdits([]byte(incompleteSpacedNeg), []TextEdit{{Span: incItems[0].ReplaceSpan, NewText: incItems[0].InsertText}})
	if err != nil || !strings.Contains(string(patchedIncNeg), "  V = -2147483647\n}") {
		t.Fatalf("incomplete spaced neg enum ApplyEdits = %q (err=%v)", string(patchedIncNeg), err)
	}

	nextLineIdentNeg := "syntax = \"proto2\";\nenum E {\n  reserved 0 to max;\n  V = -\n  NEXT_VAL = -1;\n}\n"
	_, snapNextIdent := newSnap(nextLineIdentNeg)
	atNextIdent := strings.Index(nextLineIdentNeg, "NEXT_VAL")
	if items, err := snapNextIdent.Completions("app/main.proto", atNextIdent); err != nil ||
		slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionFieldNumber }) {
		t.Fatalf("neg enum before next-line NEXT_VAL must not glue a field/enum number onto NEXT_VAL, got (%+v, %v)", items, err)
	}

	// 4. Edition 2024 `local`/`export` field type identifiers inside `oneof` and `extend` (REQ-syntax-grammar-and-recovery).
	ed2024OneofExtendSrc := `edition = "2024";
package app.v1;
import "app/legacy_types.proto";

export message Target {
  int32 id = 1;
  extensions 100 to 199;
}

export message Box {
  int32 id = 1;
  oneof pick {
    local local_val = 2;
    export message = 3;
  }
}

extend Target {
  local ext_local = 100;
}
`
	_, snapEd := newSnap(ed2024OneofExtendSrc)
	resEd, err := snapEd.Compile([]string{"app/main.proto"}, CompileOptions{})
	if err != nil || resEd.HasErrors() {
		t.Fatalf("Edition 2024 local/export field types inside oneof/extend must compile cleanly per REQ-syntax-grammar-and-recovery: err=%v diags=%+v", err, resEd.Diagnostics())
	}

	// 5. Swallowed non-`oneof` blocks (`export message`, `enum`, `rpc`, top-level `import`/`package` missing `;`)
	//    + illegal `{ ... }` blocks (`service` in `message`, `oneof` in `oneof`/`service`).
	nestedMsgSwallowed := `edition = "2024";
package app.v1;
export message Outer {
  int32 a = 1;
  string draft
  export message Inner {
    int32 sub_a = 1;
    int32 sub_b = 2;
    string sub_c = 
  }
}
`
	_, snapNested := newSnap(nestedMsgSwallowed)
	subCOff := strings.Index(nestedMsgSwallowed, "string sub_c = ") + len("string sub_c = ")
	locNested, err := snapNested.Locate("app/main.proto", subCOff)
	if err != nil || locNested.EnclosingScope != "app.v1.Outer.Inner" {
		t.Fatalf("Locate inside swallowed export message Inner = (%+v, %v), want scope app.v1.Outer.Inner", locNested, err)
	}
	subCItems, err := snapNested.Completions("app/main.proto", subCOff)
	if err != nil || len(subCItems) != 1 || subCItems[0].Label != "3" {
		t.Fatalf("Completions(string sub_c = |) inside swallowed Inner = (%+v, %v), want 3", subCItems, err)
	}
	if nextInner, ok, err := snapNested.NextMessageFieldNumber("app/main.proto", subCOff); err != nil || !ok || nextInner != 3 {
		t.Fatalf("NextMessageFieldNumber inside swallowed Inner = (%d, %v, %v), want (3, true, nil)", nextInner, ok, err)
	}
	draftOff := strings.Index(nestedMsgSwallowed, "string draft") + len("string draft")
	if nextOuter, ok, err := snapNested.NextMessageFieldNumber("app/main.proto", draftOff); err != nil || !ok || nextOuter != 2 {
		t.Fatalf("NextMessageFieldNumber on Outer draft stub = (%d, %v, %v), want (2, true, nil)", nextOuter, ok, err)
	}

	taggedNoSemiBeforeInner := `edition = "2024";
package app.v1;
export message Outer {
  string a = 1
  export message Inner {
    int32 sub = 1;
  }
  string b = 
}
`
	_, snapTaggedNoSemi := newSnap(taggedNoSemiBeforeInner)
	bEqOff := strings.Index(taggedNoSemiBeforeInner, "string b = ") + len("string b = ")
	bItems, err := snapTaggedNoSemi.Completions("app/main.proto", bEqOff)
	if err != nil || len(bItems) != 1 || bItems[0].Label != "2" {
		t.Fatalf("Completions(string b = |) after tagged-without-semi `string a = 1` = (%+v, %v), want 2", bItems, err)
	}

	swallowedEnumSrc := "syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  string draft\n  enum Inner {\n    ZERO = 0;\n    NEXT = \n  }\n}\n"
	_, snapSwEnum := newSnap(swallowedEnumSrc)
	nextEnumOff := strings.Index(swallowedEnumSrc, "NEXT = ") + len("NEXT = ")
	enumValItems, err := snapSwEnum.Completions("app/main.proto", nextEnumOff)
	if err != nil || len(enumValItems) != 1 || enumValItems[0].Label != "1" {
		t.Fatalf("Completions(NEXT = |) inside swallowed enum = (%+v, %v), want 1", enumValItems, err)
	}

	swallowedRPCSrc := "syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\nservice Api {\n  option deprecated = true\n  rpc Call(dep.v1.Payload) returns (dep.v1.Payload) {\n    \n  }\n}\n"
	_, snapSwRPC := newSnap(swallowedRPCSrc)
	rpcBodyOff := strings.Index(swallowedRPCSrc, "{\n    \n") + len("{\n    ")
	rpcBodyItems, err := snapSwRPC.Completions("app/main.proto", rpcBodyOff)
	if err != nil || len(rpcBodyItems) != 1 || rpcBodyItems[0].Label != "option" || rpcBodyItems[0].KeywordRole != KeywordMethodMember {
		t.Fatalf("Completions inside swallowed rpc body = (%+v, %v), want single KeywordMethodMember 'option'", rpcBodyItems, err)
	}

	swallowedTopMsgSrc := "edition = \"2024\";\npackage app.v1\nimport \"dep/opts.proto\"\nexport message Foo {\n  int32 a = 1;\n  \n}\n"
	_, snapSwTop := newSnap(swallowedTopMsgSrc)
	fooBodyOff := strings.Index(swallowedTopMsgSrc, "int32 a = 1;\n  ") + len("int32 a = 1;\n  ")
	if nextFoo, ok, err := snapSwTop.NextMessageFieldNumber("app/main.proto", fooBodyOff); err != nil || !ok || nextFoo != 2 {
		t.Fatalf("NextMessageFieldNumber inside Foo after unterminated package/import = (%d, %v, %v), want (2, true, nil)", nextFoo, ok, err)
	}
	if locFoo, err := snapSwTop.Locate("app/main.proto", fooBodyOff); err != nil || locFoo.EnclosingScope != "app.v1.Foo" {
		t.Fatalf("Locate inside Foo after unterminated package = (%+v, %v), want app.v1.Foo", locFoo, err)
	}

	singleErrNodeTopSrc := "edition = \"2024\";\nmessage Target {\n  int32 id = 1;\n}\nrepeated string\nexport message SingleErrRecovered {\n  int32 a = 1;\n  \n}\n"
	_, snapSingleErr := newSnap(singleErrNodeTopSrc)
	singleErrOff := strings.Index(singleErrNodeTopSrc, "int32 a = 1;\n  ") + len("int32 a = 1;\n  ")
	if nextSE, ok, err := snapSingleErr.NextMessageFieldNumber("app/main.proto", singleErrOff); err != nil || !ok || nextSE != 2 {
		t.Fatalf("NextMessageFieldNumber inside single-KindError recovered top-level message = (%d, %v, %v), want (2, true, nil)", nextSE, ok, err)
	}

	for _, illegalSrc := range []string{
		"syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  oneof outer_choice {\n    string untagged\n    oneof illegal_nested {\n      \n    }\n  }\n}\n",
		"edition = \"2024\";\nservice S {\n  option deprecated = true\n  oneof illegal_in_svc {\n    \n  }\n}\n",
		"syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  service IllegalSvc {\n    \n  }\n}\n",
	} {
		_, snapIll := newSnap(illegalSrc)
		illTree := syntax.Parse([]byte(illegalSrc), syntax.Options{File: "app/main.proto"})
		if layout := buildCursorTreeLayout(illTree); layout.structTree != illTree || len(layout.blanked) != 0 {
			t.Fatalf("illegal child block must take zero-reparse fast path in %q", illegalSrc)
		}
		illOff := strings.Index(illegalSrc, "    \n") + 2
		if items, err := snapIll.Completions("app/main.proto", illOff); err != nil || len(items) != 0 {
			t.Fatalf("Completions inside illegal block in %q = (%+v, %v), want empty", illegalSrc, items, err)
		}
		if tag, ok, err := snapIll.NextMessageFieldNumber("app/main.proto", illOff); err != nil || ok {
			t.Fatalf("NextMessageFieldNumber inside illegal block in %q = (%d, %v, %v), want false", illegalSrc, tag, ok, err)
		}
	}

	// 6. Unclosed `[` before `,` or `;` in URL lexing mode must never swallow the separator or sibling field.
	for _, tc := range []struct {
		name       string
		src        string
		cursorAt   string
		cursorAdd  int
		wantSubstr string
	}{
		{
			name:       "unclosed_bracket_prefix_before_comma_no_space",
			src:        "syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder) = { [dep.v1.holder_,title: \"acct\" };\n",
			cursorAt:   "[dep.v1.holder_",
			cursorAdd:  len("[dep.v1.holder_"),
			wantSubstr: "{ [dep.v1.holder_note]: ,title: \"acct\" };",
		},
		{
			name:       "unclosed_bracket_prefix_before_comma_space",
			src:        "syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder) = { [dep.v1.holder_, title: \"acct\" };\n",
			cursorAt:   "[dep.v1.holder_",
			cursorAdd:  len("[dep.v1.holder_"),
			wantSubstr: "{ [dep.v1.holder_note]: , title: \"acct\" };",
		},
		{
			name:       "bare_open_bracket_before_comma",
			src:        "syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder) = { [, title: \"acct\" };\n",
			cursorAt:   "[,",
			cursorAdd:  1,
			wantSubstr: "{ [dep.v1.holder_note]: , title: \"acct\" };",
		},
		{
			name:       "bare_open_bracket_before_semicolon",
			src:        "syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder) = { [;\n",
			cursorAt:   "[;",
			cursorAdd:  1,
			wantSubstr: "{ [dep.v1.holder_note]: ;\n",
		},
	} {
		_, snap := newSnap(tc.src)
		cur := strings.Index(tc.src, tc.cursorAt) + tc.cursorAdd
		items, err := snap.Completions("app/main.proto", cur)
		if err != nil {
			t.Fatalf("%s Completions: %v", tc.name, err)
		}
		idx := slices.IndexFunc(items, func(it CompletionItem) bool { return it.Label == "[dep.v1.holder_note]" })
		if idx < 0 {
			t.Fatalf("%s missing [dep.v1.holder_note] in %+v", tc.name, items)
		}
		patched, err := ApplyEdits([]byte(tc.src), []TextEdit{{Span: items[idx].ReplaceSpan, NewText: items[idx].InsertText}})
		if err != nil || !strings.Contains(string(patched), tc.wantSubstr) {
			t.Fatalf("%s ApplyEdits = %q (err=%v), want substring %q", tc.name, string(patched), err, tc.wantSubstr)
		}
	}

	// 7. Abandoned trailing `=` and `-` lines split cleanly before new declarations on subsequent lines.
	abandonedMinusEnum := "syntax = \"proto2\";\nenum E {\n  reserved 0 to max;\n  A = -2147483648;\n  V = -\n  NEXT_VAL = \n}\n"
	_, snapAbMinus := newSnap(abandonedMinusEnum)
	nextValEqOff := strings.Index(abandonedMinusEnum, "NEXT_VAL = ") + len("NEXT_VAL = ")
	abMinusItems, err := snapAbMinus.Completions("app/main.proto", nextValEqOff)
	if err != nil || len(abMinusItems) != 1 || abMinusItems[0].Label != "-2147483647" {
		t.Fatalf("Completions(NEXT_VAL = |) after abandoned `V = -` = (%+v, %v), want -2147483647", abMinusItems, err)
	}

	abandonedMinusKw := "syntax = \"proto2\";\nenum E {\n  A = 0;\n  V = -\n  res\n}\n"
	_, snapAbKw := newSnap(abandonedMinusKw)
	resOff := strings.Index(abandonedMinusKw, "res") + len("res")
	resItems, err := snapAbKw.Completions("app/main.proto", resOff)
	if err != nil || !slices.ContainsFunc(resItems, func(it CompletionItem) bool { return it.Label == "reserved" && it.KeywordRole == KeywordEnumMember }) {
		t.Fatalf("Completions(res|) after abandoned `V = -` = (%+v, %v), want reserved", resItems, err)
	}

	abandonedEqMsg := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  int32 broken =\n  string next_id = \n}\n"
	_, snapAbEq := newSnap(abandonedEqMsg)
	nextIdEqOff := strings.Index(abandonedEqMsg, "string next_id = ") + len("string next_id = ")
	abEqItems, err := snapAbEq.Completions("app/main.proto", nextIdEqOff)
	if err != nil || len(abEqItems) != 1 || abEqItems[0].Label != "2" {
		t.Fatalf("Completions(string next_id = |) after abandoned `int32 broken =` = (%+v, %v), want 2", abEqItems, err)
	}

	abandonedEqType := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  int32 broken =\n  dep.v1.Pay\n}\n"
	_, snapAbType := newSnap(abandonedEqType)
	payOff := strings.Index(abandonedEqType, "dep.v1.Pay") + len("dep.v1.Pay")
	payItems, err := snapAbType.Completions("app/main.proto", payOff)
	if err != nil || !slices.ContainsFunc(payItems, func(it CompletionItem) bool { return it.Label == "dep.v1.Payload" }) {
		t.Fatalf("Completions(dep.v1.Pay|) after abandoned `int32 broken =` = (%+v, %v), want dep.v1.Payload", payItems, err)
	}

	// 8. Multi-line block comments ending on a swallowed block's header line, aggregate options missing `;`,
	//    Proto2 `group` stubs & swallowed `group` child blocks, `edition =\nmessage Foo`, multi-line blanked
	//    tags/compact-options, full CST lookahead after `option ... =\n` and `V = -\n`, and `< [unclosed >` outer re-entry.
	mlCommentBeforeInner := "syntax = \"proto3\";\npackage app.v1;\nmessage Outer {\n  int32 a = 1;\n  string draft\n  /* doc line 1\n     doc line 2 */ message Inner {\n    int32 sub_a = 1;\n    string sub_b = \n  }\n}\n"
	_, snapMLCmt := newSnap(mlCommentBeforeInner)
	mlSubBOff := strings.Index(mlCommentBeforeInner, "string sub_b = ") + len("string sub_b = ")
	if loc, err := snapMLCmt.Locate("app/main.proto", mlSubBOff); err != nil || loc.EnclosingScope != "app.v1.Outer.Inner" {
		t.Fatalf("Locate after multi-line comment before swallowed Inner = (%+v, %v), want app.v1.Outer.Inner", loc, err)
	}
	if items, err := snapMLCmt.Completions("app/main.proto", mlSubBOff); err != nil || len(items) != 1 || items[0].Label != "2" {
		t.Fatalf("Completions(string sub_b = |) after multi-line comment before Inner = (%+v, %v), want 2", items, err)
	}

	aggNoSemiBeforeInner := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message Outer {\n  option (dep.v1.msg_opt_holder) = {\n    title: \"bar\"\n  }\n  export message Inner {\n    int32 sub_a = 1;\n    string sub_b = \n  }\n}\n"
	_, snapAggNoSemi := newSnap(aggNoSemiBeforeInner)
	aggSubBOff := strings.Index(aggNoSemiBeforeInner, "string sub_b = ") + len("string sub_b = ")
	if loc, err := snapAggNoSemi.Locate("app/main.proto", aggSubBOff); err != nil || loc.EnclosingScope != "app.v1.Outer.Inner" {
		t.Fatalf("Locate after aggregate-without-semi before Inner = (%+v, %v), want app.v1.Outer.Inner", loc, err)
	}
	if items, err := snapAggNoSemi.Completions("app/main.proto", aggSubBOff); err != nil || len(items) != 1 || items[0].Label != "2" {
		t.Fatalf("Completions after aggregate-without-semi before Inner = (%+v, %v), want 2", items, err)
	}

	proto2GroupSwallowed := "syntax = \"proto2\";\npackage app.v1;\nmessage Outer {\n  optional int32 a = 1;\n  optional group Draft\n  optional group MyGroup = 2 {\n    optional int32 sub_a = 1;\n    optional string sub_b = \n  }\n  optional string after_grp = \n}\n"
	_, snapGrpSw := newSnap(proto2GroupSwallowed)
	grpSubBOff := strings.Index(proto2GroupSwallowed, "optional string sub_b = ") + len("optional string sub_b = ")
	if loc, err := snapGrpSw.Locate("app/main.proto", grpSubBOff); err != nil || loc.EnclosingScope != "app.v1.Outer.MyGroup" {
		t.Fatalf("Locate inside swallowed Proto2 group = (%+v, %v), want app.v1.Outer.MyGroup", loc, err)
	}
	if items, err := snapGrpSw.Completions("app/main.proto", grpSubBOff); err != nil || len(items) != 1 || items[0].Label != "2" {
		t.Fatalf("Completions inside swallowed Proto2 group = (%+v, %v), want 2", items, err)
	}
	afterGrpOff := strings.Index(proto2GroupSwallowed, "optional string after_grp = ") + len("optional string after_grp = ")
	if items, err := snapGrpSw.Completions("app/main.proto", afterGrpOff); err != nil || len(items) != 1 || items[0].Label != "3" {
		t.Fatalf("Completions in Outer after swallowed Proto2 group (= 2) = (%+v, %v), want 3", items, err)
	}

	brokenHeaderBeforeMsg := "edition =\nmessage Foo {\n  optional int32 a = 1;\n  optional string b = \n}\n"
	_, snapBrokenHdr := newSnap(brokenHeaderBeforeMsg)
	hdrBOff := strings.Index(brokenHeaderBeforeMsg, "optional string b = ") + len("optional string b = ")
	if nextTag, ok, err := snapBrokenHdr.NextMessageFieldNumber("app/main.proto", hdrBOff); err != nil || !ok || nextTag != 2 {
		t.Fatalf("NextMessageFieldNumber after broken `edition =` header = (%d, %v, %v), want (2, true, nil)", nextTag, ok, err)
	}

	twoBrokenWithTagInErr := "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  int32 broken =\n  int32 b = 2\n  oneof choice {\n    string c = \n  }\n}\n"
	_, snapTwoBroken := newSnap(twoBrokenWithTagInErr)
	cEqOff := strings.Index(twoBrokenWithTagInErr, "string c = ") + len("string c = ")
	if items, err := snapTwoBroken.Completions("app/main.proto", cEqOff); err != nil || len(items) != 1 || items[0].Label != "3" {
		t.Fatalf("Completions(string c = |) preserving blanked errNode tag `b = 2` = (%+v, %v), want 3", items, err)
	}
	bLineOff := strings.Index(twoBrokenWithTagInErr, "int32 b = 2") + 6
	if sugB, ok, err := snapTwoBroken.SuggestFieldNumber("app/main.proto", bLineOff); err != nil || !ok || sugB.NeedsQuickFix || sugB.Number != 3 {
		t.Fatalf("SuggestFieldNumber on blanked `int32 b = 2` = (%+v, %v, %v), want Number=3 NeedsQuickFix=false", sugB, ok, err)
	}

	singleErrCompactOpt := "syntax = \"proto3\";\nmessage Outer {\n  = 99\n  int32 a = 1 [\n    \n  ]\n  oneof choice {\n    int32 x = 2;\n    string c = \n  }\n}\n"
	_, snapSingleCO := newSnap(singleErrCompactOpt)
	inCompactOff := strings.Index(singleErrCompactOpt, "[\n    ") + len("[\n  ")
	if tag, ok, err := snapSingleCO.NextMessageFieldNumber("app/main.proto", inCompactOff); err != nil || ok {
		t.Fatalf("NextMessageFieldNumber inside blanked compact options `[ | ]` must be false, got (%d, %v, %v)", tag, ok, err)
	}
	cAfterSingleCO := strings.Index(singleErrCompactOpt, "string c = ") + len("string c = ")
	if items, err := snapSingleCO.Completions("app/main.proto", cAfterSingleCO); err != nil || len(items) != 1 || items[0].Label != "3" {
		t.Fatalf("Completions(string c = |) preserving single-KindError `int32 a = 1 [...]` tag = (%+v, %v), want 3", items, err)
	}

	byte0MsgSrc := "message ZeroAt0 {\n  optional int32 a = 1;\n  optional string b =\n  oneof choice {\n    optional string c = \n  }\n}\n"
	_, snapByte0 := newSnap(byte0MsgSrc)
	byte0COff := strings.Index(byte0MsgSrc, "optional string c = ") + len("optional string c = ")
	if next0, ok, err := snapByte0.NextMessageFieldNumber("app/main.proto", byte0COff); err != nil || !ok || next0 != 2 {
		t.Fatalf("NextMessageFieldNumber in byte-0 message = (%d, %v, %v), want (2, true, nil)", next0, ok, err)
	}

	optEqBeforeDecl := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_opt_holder) =\n  dep.v1.Payload item = 2;\n}\n"
	_, snapOptEq := newSnap(optEqBeforeDecl)
	for _, probe := range []int{
		strings.Index(optEqBeforeDecl, "dep.v1.Payload item"),
		strings.Index(optEqBeforeDecl, "dep.v1.Payload item") + 2,
	} {
		items, err := snapOptEq.Completions("app/main.proto", probe)
		if err != nil || !slices.ContainsFunc(items, func(it CompletionItem) bool { return it.InsertText == "dep.v1.Payload" }) {
			t.Fatalf("Completions(%d) on `dep.v1.Payload item = 2;` after abandoned `option (...) =` = (%+v, %v), want dep.v1.Payload", probe, items, err)
		}
	}

	minusBeforeInfMember := "syntax = \"proto2\";\nenum E {\n  ZERO = 0;\n  V = -\n  inf = 2;\n}\n"
	_, snapInfMem := newSnap(minusBeforeInfMember)
	infMidOff := strings.Index(minusBeforeInfMember, "inf = 2;") + 2
	infItems, err := snapInfMem.Completions("app/main.proto", infMidOff)
	if err != nil || slices.ContainsFunc(infItems, func(it CompletionItem) bool { return it.Kind == CompletionFieldNumber }) {
		t.Fatalf("Completions(in|f = 2;) after `V = -` must split before `inf = 2;`, got (%+v, %v)", infItems, err)
	}

	angleUnclosedBrackOuterField := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder) = {\n  sub: <\n    [dep.v1.sub_\n  >\n  tiers: \n};\n"
	_, snapAngleReentry := newSnap(angleUnclosedBrackOuterField)
	tiersValOff := strings.Index(angleUnclosedBrackOuterField, "tiers: ") + len("tiers: ")
	tiersItems, err := snapAngleReentry.Completions("app/main.proto", tiersValOff)
	if err != nil || !slices.ContainsFunc(tiersItems, func(it CompletionItem) bool { return it.Label == "TIER_FAST" }) ||
		slices.ContainsFunc(tiersItems, func(it CompletionItem) bool { return it.Label == "label" }) {
		t.Fatalf("Completions(tiers: |) after `sub: < [dep.v1.sub_ >` = (%+v, %v), want TIER_FAST without SubOpt 'label'", tiersItems, err)
	}

	// 9. Swallowed `reserved`/`extensions` ranges and `enum` values inside `cst.KindError` and `preHeaderToks`,
	//    rooted `.pkg.Type` lines after missing `;`, and user-defined `to`/`returns` field types vs valid continuations.
	swallowedReservedMsg := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  string draft\n  reserved 2 to 5;\n  string next_f = \n}\n"
	_, snapSwRes := newSnap(swallowedReservedMsg)
	swResOff := strings.Index(swallowedReservedMsg, "string next_f = ") + len("string next_f = ")
	if items, err := snapSwRes.Completions("app/main.proto", swResOff); err != nil || len(items) != 1 || items[0].Label != "6" {
		t.Fatalf("Completions after swallowed `reserved 2 to 5;` = (%+v, %v), want 6", items, err)
	}
	if tag, ok, err := snapSwRes.NextMessageFieldNumber("app/main.proto", swResOff); err != nil || !ok || tag != 6 {
		t.Fatalf("NextMessageFieldNumber after swallowed `reserved 2 to 5;` = (%d, %v, %v), want (6, true, nil)", tag, ok, err)
	}

	swallowedExtProto2 := "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional string draft =\n  extensions 2 to 5;\n  optional string next_f = \n}\n"
	_, snapSwExt := newSnap(swallowedExtProto2)
	swExtOff := strings.Index(swallowedExtProto2, "optional string next_f = ") + len("optional string next_f = ")
	if items, err := snapSwExt.Completions("app/main.proto", swExtOff); err != nil || len(items) != 1 || items[0].Label != "6" {
		t.Fatalf("Completions after swallowed `extensions 2 to 5;` = (%+v, %v), want 6", items, err)
	}

	preHdrReservedBeforeOneof := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  int32 broken =\n  reserved 2\n    to 5\n  oneof choice {\n    string c = \n  }\n}\n"
	_, snapPreRes := newSnap(preHdrReservedBeforeOneof)
	preResOff := strings.Index(preHdrReservedBeforeOneof, "string c = ") + len("string c = ")
	if items, err := snapPreRes.Completions("app/main.proto", preResOff); err != nil || len(items) != 1 || items[0].Label != "6" {
		t.Fatalf("Completions after blanked multi-line `reserved 2\\n to 5` before oneof = (%+v, %v), want 6", items, err)
	}

	swallowedEnumValAndRes := "syntax = \"proto3\";\nenum Status {\n  FIRST =\n  SECOND = 0;\n  BROKEN =\n  reserved 1 to 3;\n  BARE_BROKEN\n  NEXT = \n}\n"
	_, snapSwEnumValRes := newSnap(swallowedEnumValAndRes)
	swEnumOff := strings.Index(swallowedEnumValAndRes, "NEXT = ") + len("NEXT = ")
	if items, err := snapSwEnumValRes.Completions("app/main.proto", swEnumOff); err != nil || len(items) != 1 || items[0].Label != "4" {
		t.Fatalf("Completions in enum after swallowed `SECOND = 0;` and `reserved 1 to 3;` = (%+v, %v), want 4", items, err)
	}

	rootedAfterMissingSemi := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1\n  .dep.v1.Payload item = \n}\n"
	_, snapRootedField := newSnap(rootedAfterMissingSemi)
	rootedEqOff := strings.Index(rootedAfterMissingSemi, ".dep.v1.Payload item = ") + len(".dep.v1.Payload item = ")
	if items, err := snapRootedField.Completions("app/main.proto", rootedEqOff); err != nil || len(items) != 1 || items[0].Label != "2" {
		t.Fatalf("Completions(.dep.v1.Payload item = |) after `int32 a = 1` = (%+v, %v), want 2", items, err)
	}

	rootedTypeAfterOption := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  option (dep.v1.msg_opt_holder) = { title: \"x\" }\n  .dep.v1.Pay\n}\n"
	_, snapRootedType := newSnap(rootedTypeAfterOption)
	rootedPayOff := strings.Index(rootedTypeAfterOption, ".dep.v1.Pay") + len(".dep.v1.Pay")
	if items, err := snapRootedType.Completions("app/main.proto", rootedPayOff); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == ".dep.v1.Payload" }) {
		t.Fatalf("Completions(.dep.v1.Pay|) after option missing `;` = (%+v, %v), want .dep.v1.Payload", items, err)
	}

	rootedTaggedInBlanked := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  string draft\n  .dep.v1.Payload b = 2\n  oneof choice {\n    string c = \n  }\n}\n"
	_, snapRootedBlank := newSnap(rootedTaggedInBlanked)
	rootedBlankOff := strings.Index(rootedTaggedInBlanked, "string c = ") + len("string c = ")
	if items, err := snapRootedBlank.Completions("app/main.proto", rootedBlankOff); err != nil || len(items) != 1 || items[0].Label != "3" {
		t.Fatalf("Completions preserving blanked `.dep.v1.Payload b = 2` = (%+v, %v), want 3", items, err)
	}

	toAndReturnsTypes := "syntax = \"proto3\";\nmessage to {}\nmessage returns {}\nmessage Envelope {\n  string from = 1\n  to recipient = \n  returns reply = \n}\n"
	_, snapToRet := newSnap(toAndReturnsTypes)
	toEqOff := strings.Index(toAndReturnsTypes, "to recipient = ") + len("to recipient = ")
	if items, err := snapToRet.Completions("app/main.proto", toEqOff); err != nil || len(items) != 1 || items[0].Label != "2" {
		t.Fatalf("Completions(to recipient = |) after `string from = 1` = (%+v, %v), want 2", items, err)
	}

	validDotAndKwContinuations := "syntax = \"proto2\";\npackage app\n  .v1;\nimport \"dep/opts.proto\";\nmessage Cont {\n  option (dep.v1.msg_opt_holder)\n    .title = \"ok\";\n  repeated dep.v1\n    .Payload items = \n}\nservice Svc {\n  rpc Call(dep.v1.Payload)\n    returns (\n      dep.v1.Pay\n    );\n}\n"
	_, snapValidCont := newSnap(validDotAndKwContinuations)
	contItemsOff := strings.Index(validDotAndKwContinuations, ".Payload items = ") + len(".Payload items = ")
	if items, err := snapValidCont.Completions("app/main.proto", contItemsOff); err != nil || len(items) != 1 || items[0].Label != "1" {
		t.Fatalf("Completions(repeated dep.v1\\n .Payload items = |) = (%+v, %v), want 1", items, err)
	}
	rpcRetPayOff := strings.Index(validDotAndKwContinuations, "dep.v1.Pay\n") + len("dep.v1.Pay")
	if items, err := snapValidCont.Completions("app/main.proto", rpcRetPayOff); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == "dep.v1.Payload" }) {
		t.Fatalf("Completions inside multi-line `returns ( dep.v1.Pay| )` = (%+v, %v), want dep.v1.Payload", items, err)
	}

	// 10. Multi-line `map<K, V>` fields inside recovered error runs and multi-line multipart `option` names with `.\n (ext)`.
	swallowedMultiLineMaps := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  string broken\n  map<string,\n    int32> m1 = 2;\n  string broken2\n  map<string, dep.v1\n    .Payload> m2 = 3;\n  string broken3\n  map<string,\n    .dep.v1.Payload> m3 = 4;\n  map<string,\n  reserved 5 to 6;\n  dep.v1.\n  map<string,\n    int32> m4 = 7;\n  string next_f = \n}\n"
	_, snapSwMaps := newSnap(swallowedMultiLineMaps)
	nextAfterMapsOff := strings.Index(swallowedMultiLineMaps, "string next_f = ") + len("string next_f = ")
	if items, err := snapSwMaps.Completions("app/main.proto", nextAfterMapsOff); err != nil || len(items) != 1 || items[0].Label != "8" {
		t.Fatalf("Completions after swallowed multi-line map fields + broken map before reserved = (%+v, %v), want 8", items, err)
	}
	m2LineOff := strings.Index(swallowedMultiLineMaps, ".Payload> m2 = 3;") + 4
	if sugM2, ok, err := snapSwMaps.SuggestFieldNumber("app/main.proto", m2LineOff); err != nil || !ok || sugM2.NeedsQuickFix || sugM2.Number != 8 {
		t.Fatalf("SuggestFieldNumber on swallowed `map<string, dep.v1\\n .Payload> m2 = 3;` = (%+v, %v, %v), want Number=8 NeedsQuickFix=false", sugM2, ok, err)
	}

	multiLineMultipartOpt := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.msg_holder).sub.\n  (dep.v1.sub_n"
	_, snapMLOptExt := newSnap(multiLineMultipartOpt)
	mlOptEndOff := len(multiLineMultipartOpt)
	mlOptItems, err := snapMLOptExt.Completions("app/main.proto", mlOptEndOff)
	if err != nil || !slices.ContainsFunc(mlOptItems, func(it CompletionItem) bool { return strings.Contains(it.Label, "sub_note") }) {
		t.Fatalf("Completions on `option (dep.v1.msg_holder).sub.\\n  (dep.v1.sub_n|` = (%+v, %v), want sub_note", mlOptItems, err)
	}

	multiLineGoFeatures := "edition = \"2024\";\npackage app.v1;\nimport \"google/protobuf/go_features.proto\";\noption features.\n  (pb.go)."
	_, snapMLOptAfterParen := newSnap(multiLineGoFeatures)
	mlAfterParenItems, err := snapMLOptAfterParen.Completions("app/main.proto", len(multiLineGoFeatures))
	if err != nil || !slices.ContainsFunc(mlAfterParenItems, func(it CompletionItem) bool { return it.Label == "api_level" }) {
		t.Fatalf("Completions on `option features.\\n  (pb.go).|` = (%+v, %v), want api_level", mlAfterParenItems, err)
	}
	inParenOff := strings.Index(multiLineGoFeatures, "(pb.go)") + 1
	inParenItems, err := snapMLOptAfterParen.Completions("app/main.proto", inParenOff)
	if err != nil || !slices.ContainsFunc(inParenItems, func(it CompletionItem) bool { return strings.Contains(it.Label, "pb.go") }) {
		t.Fatalf("Completions on `option features.\\n  (|pb.go).` = (%+v, %v), want pb.go", inParenItems, err)
	}

	// 11. Unclosed `map<` / `map<K,` / `option (` and unfinished trailing/leading `.` stubs split cleanly before subsequent statements.
	unclosedMapBeforeOpt := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  map<string,\n  option \n}\n"
	_, snapMapOpt := newSnap(unclosedMapBeforeOpt)
	optLineStart := strings.Index(unclosedMapBeforeOpt, "option ")
	optLineEnd := optLineStart + len("option ")
	if items, err := snapMapOpt.Completions("app/main.proto", optLineEnd); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == "deprecated" }) {
		t.Fatalf("Completions(`map<string,\\n  option |`) = (%+v, %v), want deprecated", items, err)
	}
	for off := optLineStart; off <= optLineEnd; off++ {
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(unclosedMapBeforeOpt), off); ok {
			t.Fatalf("NextMessageFieldNumberInSource(`map<string,\\n  option `) at off=%d = (%d, true), want false", off, tag)
		}
	}

	for _, tc := range []struct {
		name     string
		stub     string
		wantNext string
	}{
		{"unclosed_map_comma_before_field_eq", "map<string,", "2"},
		{"unclosed_map_angle_before_field_eq", "map<", "2"},
		{"unclosed_option_paren_before_field_eq", "option (", "2"},
		{"unfinished_option_dot_before_field_eq", "option features.", "2"},
	} {
		src := fmt.Sprintf("edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  %s\n  int32 next_id = \n}\n", tc.stub)
		_, s := newSnap(src)
		eqOff := strings.Index(src, "int32 next_id = ") + len("int32 next_id = ")
		items, err := s.Completions("app/main.proto", eqOff)
		if err != nil || len(items) != 1 || items[0].Label != tc.wantNext {
			t.Fatalf("%s Completions(int32 next_id = |) = (%+v, %v), want %s", tc.name, items, err, tc.wantNext)
		}
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), eqOff); !ok || fmt.Sprint(tag) != tc.wantNext {
			t.Fatalf("%s NextMessageFieldNumberInSource = (%d, %v), want (%s, true)", tc.name, tag, ok, tc.wantNext)
		}
	}

	for _, stub := range []string{"map<string,", "map<", "option ("} {
		src := fmt.Sprintf("edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  %s\n  int32 x = 2;\n  string next_f = \n}\n", stub)
		_, s := newSnap(src)
		nextOff := strings.Index(src, "string next_f = ") + len("string next_f = ")
		if items, err := s.Completions("app/main.proto", nextOff); err != nil || len(items) != 1 || items[0].Label != "3" {
			t.Fatalf("stub %q before `int32 x = 2;` Completions(string next_f = |) = (%+v, %v), want 3", stub, items, err)
		}
		xOff := strings.Index(src, "int32 x = 2;") + 4
		if sug, ok := SuggestFieldNumberInSource("app/main.proto", []byte(src), xOff); !ok || sug.NeedsQuickFix || sug.Number != 3 {
			t.Fatalf("stub %q SuggestFieldNumberInSource(int32 x = 2;) = (%+v, %v), want Number=3 NeedsQuickFix=false", stub, sug, ok)
		}
	}

	unclosedOptParenBeforeOneof := "edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  option (\n  oneof choice {\n    string c = \n  }\n}\n"
	_, snapParenOneof := newSnap(unclosedOptParenBeforeOneof)
	cOffParen := strings.Index(unclosedOptParenBeforeOneof, "string c = ") + len("string c = ")
	if items, err := snapParenOneof.Completions("app/main.proto", cOffParen); err != nil || len(items) != 1 || items[0].Label != "2" {
		t.Fatalf("Completions(string c = |) inside oneof after `option (` = (%+v, %v), want 2", items, err)
	}

	optDotBeforeReserved := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  option features.\n  reserved 2 to 5;\n  string next_f = \n}\n"
	_, snapOptDotRes := newSnap(optDotBeforeReserved)
	if items, err := snapOptDotRes.Completions("app/main.proto", strings.Index(optDotBeforeReserved, "string next_f = ")+len("string next_f = ")); err != nil || len(items) != 1 || items[0].Label != "6" {
		t.Fatalf("Completions after `option features.\\n  reserved 2 to 5;` = (%+v, %v), want 6", items, err)
	}

	optLeadDotBeforeField := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option features\n  .dep.v1.Payload next_f = \n}\n"
	_, snapOptLeadDot := newSnap(optLeadDotBeforeField)
	leadDotEq := strings.Index(optLeadDotBeforeField, ".dep.v1.Payload next_f = ") + len(".dep.v1.Payload next_f = ")
	if items, err := snapOptLeadDot.Completions("app/main.proto", leadDotEq); err != nil || len(items) != 1 || items[0].Label != "2" {
		t.Fatalf("Completions(`option features\\n  .dep.v1.Payload next_f = |`) = (%+v, %v), want 2", items, err)
	}

	optLeadDotUntagged := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  option features\n  .dep.v1.Payload next_f\n}\n"
	untaggedNextFOff := strings.Index(optLeadDotUntagged, ".dep.v1.Payload next_f") + len(".dep.v1.Payload next_f")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(optLeadDotUntagged), untaggedNextFOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(`option features\\n  .dep.v1.Payload next_f|`) = (%d, %v), want (2, true)", tag, ok)
	}

	unclosedMapBeforeUntaggedField := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  map<string,\n  re_type untagged_x\n}\n"
	untaggedMapFollowOff := strings.Index(unclosedMapBeforeUntaggedField, "re_type untagged_x") + len("re_type untagged_x")
	if sug, ok := SuggestFieldNumberInSource("app/main.proto", []byte(unclosedMapBeforeUntaggedField), untaggedMapFollowOff); !ok || !sug.NeedsQuickFix || sug.Number != 2 {
		t.Fatalf("SuggestFieldNumberInSource(`map<string,\\n  re_type untagged_x|`) = (%+v, %v), want Number=2 NeedsQuickFix=true", sug, ok)
	}
	_, snapUnclosedMap := newSnap(unclosedMapBeforeUntaggedField)
	rePrefixOff := strings.Index(unclosedMapBeforeUntaggedField, "re_type") + 2
	if reItems, err := snapUnclosedMap.Completions("app/main.proto", rePrefixOff); err != nil ||
		!slices.ContainsFunc(reItems, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "repeated" }) {
		t.Fatalf("Completions(`map<string,\\n  re|_type untagged_x`) = (%+v, %v), want message-body keyword 'repeated'", reItems, err)
	}

	threeLineFieldCompactOpt := "syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\nmessage M {\n  string\n    event_id /* multi\n    note */ = 1 [(dep.v1.field_note) = \"n\"];\n}\n"
	_, snapThreeLine := newSnap(threeLineFieldCompactOpt)
	dotInCompactOff := strings.Index(threeLineFieldCompactOpt, ".field_note") + 1
	if items, err := snapThreeLine.Completions("app/main.proto", dotInCompactOff); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return strings.Contains(it.Label, "field_note") }) {
		t.Fatalf("Completions on 3-line field compact option `(dep.v1.|field_note)` = (%+v, %v), want field_note", items, err)
	}

	pkgDotBeforeImport := "edition = \"2024\";\npackage app.\nimport "
	_, snapPkgImp := newSnap(pkgDotBeforeImport)
	if items, err := snapPkgImp.Completions("app/main.proto", len(pkgDotBeforeImport)); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionImportPath }) {
		t.Fatalf("Completions(`package app.\\nimport |`) = (%+v, %v), want import path candidates", items, err)
	}

	remoteDotBeforeLabeledField := "syntax = \"proto2\";\nmessage Box {\n  optional int32 a = 1;\n  remote.v1.\n  optional string keep = 2;\n  optional int32 next_f = \n}\n"
	_, snapRemLabeled := newSnap(remoteDotBeforeLabeledField)
	if items, err := snapRemLabeled.Completions("app/main.proto", strings.Index(remoteDotBeforeLabeledField, "optional int32 next_f = ")+len("optional int32 next_f = ")); err != nil || len(items) != 1 || items[0].Label != "3" {
		t.Fatalf("Completions after `remote.v1.\\n  optional string keep = 2;` = (%+v, %v), want 3", items, err)
	}

	// 12. Invalid outer `= <...>` option value splits across newline and `;`, unified `map<K, V>` cross-newline tail,
	//     mode-gated `import` modifiers & `reserved` strings/identifiers, and unbraced block starters before field lines.
	invalidOuterAngleOpt := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_opt_holder) = <\n  int32 b = 2;\n  string c = \n}\n"
	_, snapBadAngle := newSnap(invalidOuterAngleOpt)
	badAngleCOff := strings.Index(invalidOuterAngleOpt, "string c = ") + len("string c = ")
	if items, err := snapBadAngle.Completions("app/main.proto", badAngleCOff); err != nil || len(items) != 1 || items[0].Label != "3" {
		t.Fatalf("Completions after invalid outer `option (...) = <\\n  int32 b = 2;` = (%+v, %v), want 3", items, err)
	}
	invalidOuterAngleUntagged := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  option (my_opt) = <\n  string b\n}\n"
	badAngleBOff := strings.Index(invalidOuterAngleUntagged, "string b") + len("string b")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(invalidOuterAngleUntagged), badAngleBOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(`option (my_opt) = <\\n  string b|`) = (%d, %v), want (2, true)", tag, ok)
	}

	closedMapBeforeType := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  map<string, int32>\n  Pay\n}\n"
	_, snapClosedMapPay := newSnap(closedMapBeforeType)
	mapPayOff := strings.Index(closedMapBeforeType, "Pay") + len("Pay")
	if items, err := snapClosedMapPay.Completions("app/main.proto", mapPayOff); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == "dep.v1.Payload" }) {
		t.Fatalf("Completions(`map<string, int32>\\n  Pay|`) = (%+v, %v), want dep.v1.Payload", items, err)
	}
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(closedMapBeforeType), mapPayOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(`map<string, int32>\\n  Pay|`) = (%d, %v), want (2, true)", tag, ok)
	}

	openMapAngleBeforeType := "syntax = \"proto2\";\npackage app.v1;\nimport \"dep/opts.proto\";\nmessage M {\n  optional int32 a = 1;\n  map<\n  Pay\n}\n"
	_, snapOpenMapPay := newSnap(openMapAngleBeforeType)
	openMapPayOff := strings.Index(openMapAngleBeforeType, "Pay") + len("Pay")
	if items, err := snapOpenMapPay.Completions("app/main.proto", openMapPayOff); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == "dep.v1.Payload" }) {
		t.Fatalf("Completions(`map<\\n  Pay|`) = (%+v, %v), want dep.v1.Payload", items, err)
	}
	openMapAngleValidKeyPrefix := "edition = \"2024\";\nexport message M {\n  map<\n    str\n}\n"
	_, snapOpenMapStr := newSnap(openMapAngleValidKeyPrefix)
	if items, err := snapOpenMapStr.Completions("app/main.proto", strings.Index(openMapAngleValidKeyPrefix, "str")+len("str")); err != nil ||
		len(items) != 1 || items[0].Label != "string" {
		t.Fatalf("Completions(`map<\\n  str|`) = (%+v, %v), want [string]", items, err)
	}

	closedMapBeforeKw := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  map<string, int32>\n  rep\n}\n"
	_, snapClosedMapKw := newSnap(closedMapBeforeKw)
	mapRepOff := strings.Index(closedMapBeforeKw, "rep") + len("rep")
	if items, err := snapClosedMapKw.Completions("app/main.proto", mapRepOff); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "repeated" }) {
		t.Fatalf("Completions(`map<string, int32>\\n  rep|`) = (%+v, %v), want repeated", items, err)
	}

	closedMapValidMultiLineName := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  map<string, int32>\n    message = 2;\n  string next = \n}\n"
	_, snapClosedMapValid := newSnap(closedMapValidMultiLineName)
	if items, err := snapClosedMapValid.Completions("app/main.proto", strings.Index(closedMapValidMultiLineName, "string next = ")+len("string next = ")); err != nil || len(items) != 1 || items[0].Label != "3" {
		t.Fatalf("Completions after valid `map<string, int32>\\n message = 2;` = (%+v, %v), want 3", items, err)
	}

	proto3ImportBeforeOption := "syntax = \"proto3\";\nimport\noption "
	_, snapP3ImpOpt := newSnap(proto3ImportBeforeOption)
	if items, err := snapP3ImpOpt.Completions("app/main.proto", len(proto3ImportBeforeOption)); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == "java_package" }) ||
		slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionImportPath }) {
		t.Fatalf("Completions(`syntax = \"proto3\";\\nimport\\noption |`) = (%+v, %v), want FileOptions without import paths", items, err)
	}

	proto3ImportMods := "syntax = \"proto3\";\nimport "
	_, snapP3Mods := newSnap(proto3ImportMods)
	p3ModItems, err := snapP3Mods.Completions("app/main.proto", len(proto3ImportMods))
	if err != nil ||
		!slices.ContainsFunc(p3ModItems, func(it CompletionItem) bool { return it.KeywordRole == KeywordImportModifier && it.Label == "public" }) ||
		!slices.ContainsFunc(p3ModItems, func(it CompletionItem) bool { return it.KeywordRole == KeywordImportModifier && it.Label == "weak" }) ||
		slices.ContainsFunc(p3ModItems, func(it CompletionItem) bool { return it.KeywordRole == KeywordImportModifier && it.Label == "option" }) {
		t.Fatalf("proto3 `import |` modifiers = (%+v, %v), want public+weak without option", p3ModItems, err)
	}

	ed2024ImportMods := "edition = \"2024\";\nimport "
	_, snapEdMods := newSnap(ed2024ImportMods)
	edModItems, err := snapEdMods.Completions("app/main.proto", len(ed2024ImportMods))
	if err != nil ||
		!slices.ContainsFunc(edModItems, func(it CompletionItem) bool { return it.KeywordRole == KeywordImportModifier && it.Label == "public" }) ||
		!slices.ContainsFunc(edModItems, func(it CompletionItem) bool { return it.KeywordRole == KeywordImportModifier && it.Label == "option" }) ||
		slices.ContainsFunc(edModItems, func(it CompletionItem) bool { return it.KeywordRole == KeywordImportModifier && it.Label == "weak" }) {
		t.Fatalf("edition 2024 `import |` modifiers = (%+v, %v), want public+option without weak", edModItems, err)
	}

	proto3ReservedBeforeIdent := "syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\nmessage M {\n  int32 a = 1;\n  reserved\n  Pay\n}\n"
	_, snapP3ResPay := newSnap(proto3ReservedBeforeIdent)
	p3ResPayOff := strings.Index(proto3ReservedBeforeIdent, "Pay") + len("Pay")
	if items, err := snapP3ResPay.Completions("app/main.proto", p3ResPayOff); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == "dep.v1.Payload" }) {
		t.Fatalf("proto3 Completions(`reserved\\n  Pay|`) = (%+v, %v), want dep.v1.Payload", items, err)
	}
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(proto3ReservedBeforeIdent), p3ResPayOff); !ok || tag != 2 {
		t.Fatalf("proto3 NextMessageFieldNumberInSource(`reserved\\n  Pay|`) = (%d, %v), want (2, true)", tag, ok)
	}

	ed2024ReservedBeforeStr := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  reserved\n  \"foo\"\n  int32 next_f = \n}\n"
	_, snapEdResStr := newSnap(ed2024ReservedBeforeStr)
	if items, err := snapEdResStr.Completions("app/main.proto", strings.Index(ed2024ReservedBeforeStr, "int32 next_f = ")+len("int32 next_f = ")); err != nil || len(items) != 1 || items[0].Label != "2" {
		t.Fatalf("edition 2024 Completions after `reserved\\n \"foo\"` = (%+v, %v), want 2", items, err)
	}
	edResStrOff := strings.Index(ed2024ReservedBeforeStr, "\"foo\"") + len("\"foo\"")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(ed2024ReservedBeforeStr), edResStrOff); !ok || tag != 2 {
		t.Fatalf("edition 2024 NextMessageFieldNumberInSource(`reserved\\n  \"foo\"|`) = (%d, %v), want (2, true)", tag, ok)
	}
	p3ReservedWithStr := "syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  reserved\n  \"foo\"\n}\n"
	p3ResStrOff := strings.Index(p3ReservedWithStr, "\"foo\"") + len("\"foo\"")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(p3ReservedWithStr), p3ResStrOff); ok {
		t.Fatalf("proto3 NextMessageFieldNumberInSource(`reserved\\n  \"foo\"|`) = (%d, true), want false", tag)
	}

	proto2MsgBeforeOptional := "syntax = \"proto2\";\npackage app.v1;\nimport \"dep/opts.proto\";\nmessage Outer {\n  optional int32 a = 1;\n  message\n  optional \n}\n"
	_, snapP2MsgOpt := newSnap(proto2MsgBeforeOptional)
	p2OptOff := strings.Index(proto2MsgBeforeOptional, "optional \n") + len("optional ")
	if items, err := snapP2MsgOpt.Completions("app/main.proto", p2OptOff); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == "dep.v1.Payload" }) {
		t.Fatalf("proto2 Completions(`message\\n  optional |`) = (%+v, %v), want dep.v1.Payload", items, err)
	}
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(proto2MsgBeforeOptional), p2OptOff); !ok || tag != 2 {
		t.Fatalf("proto2 NextMessageFieldNumberInSource(`message\\n  optional |`) = (%d, %v), want (2, true)", tag, ok)
	}
	msgKwOff := strings.Index(proto2MsgBeforeOptional, "  message\n") + len("  message")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(proto2MsgBeforeOptional), msgKwOff); ok {
		t.Fatalf("proto2 NextMessageFieldNumberInSource(`message|\\n  optional `) = (%d, true), want false", tag)
	}

	for _, blkStarter := range []string{"message", "export message", "enum", "local enum", "oneof", "extend"} {
		src := fmt.Sprintf("edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  %s\n  string\n}\n", blkStarter)
		_, s := newSnap(src)
		strOff := strings.Index(src, "  string\n") + len("  string")
		if items, err := s.Completions("app/main.proto", strOff); err != nil ||
			!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == "string" }) {
			t.Fatalf("Completions(`%s\\n  string|`) = (%+v, %v), want string", blkStarter, items, err)
		}
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), strOff); !ok || tag != 2 {
			t.Fatalf("NextMessageFieldNumberInSource(`%s\\n  string|`) = (%d, %v), want (2, true)", blkStarter, tag, ok)
		}
	}

	proto2MsgBeforeGroup := "syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  message\n  optional group G = 2 {\n    optional int32 x = 1;\n  }\n}\n"
	grpStartOff := strings.Index(proto2MsgBeforeGroup, "optional group G")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(proto2MsgBeforeGroup), grpStartOff); !ok || tag != 3 {
		t.Fatalf("NextMessageFieldNumberInSource at byte 0 of recovered `|optional group G = 2` = (%d, %v), want (3, true)", tag, ok)
	}

	proto2MsgBeforeRootedField := "syntax = \"proto2\";\npackage app.v1;\nimport \"dep/opts.proto\";\nmessage M {\n  optional int32 a = 1;\n  message\n  .dep.v1.Payload rooted = 2;\n  optional string tail_f = \n}\n"
	rootedDotOff := strings.Index(proto2MsgBeforeRootedField, ".dep.v1.Payload")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(proto2MsgBeforeRootedField), rootedDotOff); !ok || tag != 3 {
		t.Fatalf("NextMessageFieldNumberInSource(`message\\n  |.dep.v1.Payload rooted = 2;`) = (%d, %v), want (3, true)", tag, ok)
	}

	proto2MsgBeforeReserved := "syntax = \"proto2\";\npackage app.v1;\nmessage M {\n  optional int32 a = 1;\n  message\n  reserved 2 to 5;\n}\n"
	_, snapMsgRes := newSnap(proto2MsgBeforeReserved)
	resPrefixOff := strings.Index(proto2MsgBeforeReserved, "reserved 2") + 2
	if items, err := snapMsgRes.Completions("app/main.proto", resPrefixOff); err != nil ||
		slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionMessageType && it.Label == "reserved" }) {
		t.Fatalf("Completions(`message\\n  re|served 2 to 5;`) leaked phantom message type `reserved`: (%+v, %v)", items, err)
	}
	if docSyms, err := snapMsgRes.DocumentSymbols("app/main.proto"); err != nil ||
		slices.ContainsFunc(docSyms, func(ds DocumentSymbol) bool {
			return slices.ContainsFunc(ds.Children, func(ch DocumentSymbol) bool { return ch.Name == "reserved" })
		}) {
		t.Fatalf("DocumentSymbols(`message\\n  reserved 2 to 5;`) leaked phantom child `reserved`: (%+v, %v)", docSyms, err)
	}

	// 13. Multi-line `local\n message` / `export\n message` visibility & leading doc preservation in swallowed blocks,
	//     stolen cross-newline names on Proto2 `GroupDecl` and multi-token field lines (`message\n dep.v1.Payload item = 2;`),
	//     and un-semicoloned `package` / `package app.` scope, Locate, DocumentSymbols, and SemanticTokens isolation.
	{
		brokenVisDep := []byte(`edition = "2024";
package vis.v1;
option java_multiple_files = true
local
  message SecretInternal {
  string secret = 1;
}
export message Outer {
  int32 a = 1
  // Leading doc on PublicNested
  export
    message PublicNested {
    string id = 1;
  }
}
`)
		callerApp := []byte(`edition = "2024";
package app.v1;
import "vis/dep.proto";
export message Use {
  vis.v1.
}
`)
		wsVis, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"vis/dep.proto":  brokenVisDep,
				"app/main.proto": callerApp,
			}),
			Files: []string{"vis/dep.proto", "app/main.proto"},
		})
		if err != nil {
			t.Fatalf("New(wsVis): %v", err)
		}
		snapVis := wsVis.Snapshot()
		useDotOff := strings.Index(string(callerApp), "vis.v1.") + len("vis.v1.")
		visItems, err := snapVis.Completions("app/main.proto", useDotOff)
		if err != nil {
			t.Fatalf("Completions(vis.v1.|): %v", err)
		}
		if slices.ContainsFunc(visItems, func(it CompletionItem) bool { return strings.Contains(it.Label, "SecretInternal") }) {
			t.Fatalf("recovered `local\\n message SecretInternal` leaked across files: %+v", visItems)
		}
		pubIdx := slices.IndexFunc(visItems, func(it CompletionItem) bool { return it.Label == "vis.v1.Outer.PublicNested" })
		if pubIdx < 0 {
			t.Fatalf("recovered `export\\n message PublicNested` missing from cross-file completions: %+v", visItems)
		}
		if !strings.Contains(visItems[pubIdx].Documentation, "Leading doc on PublicNested") {
			t.Fatalf("recovered `export\\n message PublicNested` lost leading doc comment: %+v", visItems[pubIdx])
		}
		pubNameOff := strings.Index(string(brokenVisDep), "message PublicNested") + len("message ") + 2
		hovPub, err := snapVis.Hover("vis/dep.proto", pubNameOff)
		if err != nil || hovPub == nil || !strings.Contains(hovPub.Documentation, "Leading doc on PublicNested") {
			t.Fatalf("Hover(PublicNested) = (%+v, %v), want leading doc preserved", hovPub, err)
		}
	}

	proto2GroupStolen := "syntax = \"proto2\";\npackage app.v1;\nmessage M {\n  optional int32 a = 1;\n  optional group\n  reserved 2 to 5;\n}\n"
	_, snapGrpStolen := newSnap(proto2GroupStolen)
	grpResOff := strings.Index(proto2GroupStolen, "reserved 2") + 2
	if items, err := snapGrpStolen.Completions("app/main.proto", grpResOff); err != nil ||
		slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionMessageType && it.Label == "reserved" }) {
		t.Fatalf("Completions(`optional group\\n re|served 2 to 5;`) leaked phantom group type: (%+v, %v)", items, err)
	}
	if docSyms, err := snapGrpStolen.DocumentSymbols("app/main.proto"); err != nil ||
		slices.ContainsFunc(docSyms, func(ds DocumentSymbol) bool {
			return slices.ContainsFunc(ds.Children, func(ch DocumentSymbol) bool { return ch.Name == "reserved" })
		}) {
		t.Fatalf("DocumentSymbols(`optional group\\n reserved 2 to 5;`) leaked phantom group child: (%+v, %v)", docSyms, err)
	}

	msgBeforeQualField := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  message\n  dep.v1.Payload item = 2;\n  d\n}\n"
	_, snapMsgQual := newSnap(msgBeforeQualField)
	dOff := strings.Index(msgBeforeQualField, "\n  d\n") + len("\n  d")
	if items, err := snapMsgQual.Completions("app/main.proto", dOff); err != nil ||
		slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Detail == "app.v1.M.dep" }) {
		t.Fatalf("Completions(`message\\n dep.v1.Payload item = 2;\\n d|`) leaked phantom `app.v1.M.dep`: (%+v, %v)", items, err)
	}
	depTokOff := strings.Index(msgBeforeQualField, "dep.v1.Payload") + 1
	if locDep, err := snapMsgQual.Locate("app/main.proto", depTokOff); err != nil || locDep.Kind == TargetSymbolDecl {
		t.Fatalf("Locate(`message\\n d|ep.v1.Payload`) = (%+v, %v), must NOT be TargetSymbolDecl", locDep, err)
	}

	barePkgMsg := "syntax = \"proto3\";\npackage\nmessage Foo {\n  int32 a = 1;\n}\n"
	_, snapBarePkg := newSnap(barePkgMsg)
	inFooOff := strings.Index(barePkgMsg, "int32 a = 1;")
	if locFoo, err := snapBarePkg.Locate("app/main.proto", inFooOff); err != nil || locFoo.EnclosingScope != "Foo" {
		t.Fatalf("Locate inside `package\\nmessage Foo` EnclosingScope = (%+v, %v), want \"Foo\"", locFoo, err)
	}
	msgWordOff := strings.Index(barePkgMsg, "message Foo") + 2
	if locMsgKw, err := snapBarePkg.Locate("app/main.proto", msgWordOff); err != nil || locMsgKw.Kind == TargetPackage {
		t.Fatalf("Locate(`package\\nm|essage Foo`) = (%+v, %v), must NOT be TargetPackage", locMsgKw, err)
	}
	if docSyms, err := snapBarePkg.DocumentSymbols("app/main.proto"); err != nil ||
		slices.ContainsFunc(docSyms, func(ds DocumentSymbol) bool { return ds.Kind == compile.SymbolPackage }) {
		t.Fatalf("DocumentSymbols(`package\\nmessage Foo`) emitted phantom package symbol: (%+v, %v)", docSyms, err)
	}
	semBare, err := snapBarePkg.SemanticTokens("app/main.proto")
	if err != nil {
		t.Fatalf("SemanticTokens: %v", err)
	}
	msgKwStart := strings.Index(barePkgMsg, "message Foo")
	if !slices.ContainsFunc(semBare, func(st SemanticToken) bool { return st.Span.Start == msgKwStart && st.Kind == SemKeyword }) {
		t.Fatalf("SemanticTokens(`package\\nmessage Foo`) did not classify `message` as SemKeyword: %+v", semBare)
	}

	pkgDotImpSrc := "edition = \"2024\";\npackage app.\nimport \"dep/opts.proto\";\nexport message Foo {\n  dep.v1.Pay\n}\n"
	_, snapPkgDotImp := newSnap(pkgDotImpSrc)
	payInFooOff := strings.Index(pkgDotImpSrc, "dep.v1.Pay") + len("dep.v1.Pay")
	if locInFoo, err := snapPkgDotImp.Locate("app/main.proto", payInFooOff); err != nil || locInFoo.EnclosingScope != "app.Foo" {
		t.Fatalf("Locate inside `package app.\\nimport ...\\nexport message Foo` EnclosingScope = (%+v, %v), want \"app.Foo\"", locInFoo, err)
	}
	if items, err := snapPkgDotImp.Completions("app/main.proto", payInFooOff); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == "dep.v1.Payload" && it.ImportPath == "" }) {
		t.Fatalf("Completions inside `package app.\\nimport \"dep/opts.proto\";` did not treat dep/opts.proto as already imported: (%+v, %v)", items, err)
	}
	impKwOff := strings.Index(pkgDotImpSrc, "import \"dep/opts.proto\"") + 2
	if locImpKw, err := snapPkgDotImp.Locate("app/main.proto", impKwOff); err != nil || locImpKw.Kind == TargetPackage {
		t.Fatalf("Locate(`package app.\\ni|mport`) = (%+v, %v), must NOT be TargetPackage", locImpKw, err)
	}
	impStrOff := strings.Index(pkgDotImpSrc, "\"dep/opts.proto\"") + 3
	if locImpStr, err := snapPkgDotImp.Locate("app/main.proto", impStrOff); err != nil || locImpStr.Kind != TargetImport || locImpStr.ImportPath != "dep/opts.proto" {
		t.Fatalf("Locate(`package app.\\nimport \"de|p/opts.proto\"`) = (%+v, %v), want TargetImport dep/opts.proto", locImpStr, err)
	}
	if refsImp, err := snapPkgDotImp.References("app/main.proto", impStrOff, false); err != nil || len(refsImp) != 1 || refsImp[0].File != "app/main.proto" {
		t.Fatalf("References(swallowed import) = (%+v, %v), want 1 location in app/main.proto", refsImp, err)
	}
	if refsToFile, err := snapPkgDotImp.ReferencesToFile("dep/opts.proto", false); err != nil || len(refsToFile) != 1 || refsToFile[0].File != "app/main.proto" {
		t.Fatalf("ReferencesToFile(swallowed import) = (%+v, %v), want 1 location in app/main.proto", refsToFile, err)
	}
	if hlImp, err := snapPkgDotImp.DocumentHighlights("app/main.proto", impStrOff); err != nil || len(hlImp) != 1 || hlImp[0].Kind != HighlightRead {
		t.Fatalf("DocumentHighlights(swallowed import) = (%+v, %v), want 1 HighlightRead", hlImp, err)
	}
	impQuoteStartOff := strings.Index(pkgDotImpSrc, "\"dep/opts.proto\";")
	impQuoteItems, err := snapPkgDotImp.Completions("app/main.proto", impQuoteStartOff)
	if err != nil {
		t.Fatalf("Completions(import |\"dep/opts.proto\";): %v", err)
	}
	wantTrailingEnd := impQuoteStartOff + len("\"dep/opts.proto\";")
	if !slices.ContainsFunc(impQuoteItems, func(it CompletionItem) bool {
		return it.Kind == CompletionImportPath && it.ReplaceSpan == (span.Span{Start: impQuoteStartOff, End: wantTrailingEnd})
	}) {
		t.Fatalf("Completions(swallowed `import |\"dep/opts.proto\";`) ReplaceSpan did not cover trailing path+semi: %+v", impQuoteItems)
	}

	proto3FakeOptImp := "syntax = \"proto3\";\nimport\noption \"dep/opts.proto\";\n"
	_, snapP3FakeOptImp := newSnap(proto3FakeOptImp)
	if refsFake, err := snapP3FakeOptImp.ReferencesToFile("dep/opts.proto", false); err != nil || len(refsFake) != 0 {
		t.Fatalf("ReferencesToFile(`syntax = \"proto3\";\\nimport\\noption \"dep/opts.proto\";`) = (%+v, %v), want empty", refsFake, err)
	}

	// 14. Literal-less `edition =` / `syntax =` headers before `package` & `import`,
	//     recovered-block `Rename` reserved collision + Proto2 `group` dual identity + `DocumentHighlights` + `SemanticTokens`,
	//     and multi-line Edition 2024 type/extension references to `local` / `export`.
	edEqPkgImpSrc := "edition =\npackage app.v1;\nimport \"dep/opts.proto\";\nmessage Foo {\n  optional dep.v1.Pay\n}\n"
	_, snapEdEq := newSnap(edEqPkgImpSrc)
	edEqFooBodyOff := strings.Index(edEqPkgImpSrc, "dep.v1.Pay") + len("dep.v1.Pay")
	if locEdEq, err := snapEdEq.Locate("app/main.proto", edEqFooBodyOff); err != nil || locEdEq.EnclosingScope != "app.v1.Foo" {
		t.Fatalf("Locate inside `edition =\\npackage app.v1;\\n...\\nmessage Foo` EnclosingScope = (%+v, %v), want \"app.v1.Foo\"", locEdEq, err)
	}
	if itemsEdEq, err := snapEdEq.Completions("app/main.proto", edEqFooBodyOff); err != nil ||
		!slices.ContainsFunc(itemsEdEq, func(it CompletionItem) bool { return it.Label == "dep.v1.Payload" && it.ImportPath == "" }) {
		t.Fatalf("Completions after `edition =\\n...\\nimport \"dep/opts.proto\";` did not see existing import: (%+v, %v)", itemsEdEq, err)
	}

	recReservedSrc := "edition = \"2024\";\npackage app.v1;\nexport message Outer {\n  string draft\n  export message Inner {\n    reserved foo;\n    string bar = 1 [deprecated = true];\n  }\n}\n"
	_, snapRecRes := newSnap(recReservedSrc)
	barOff := strings.Index(recReservedSrc, "bar = 1") + 1
	if _, renErr := snapRecRes.Rename("app/main.proto", barOff, "foo"); renErr == nil {
		t.Fatalf("Rename(bar -> reserved foo) inside recovered Inner succeeded, want ErrRenameConflict")
	}
	depOptOff := strings.Index(recReservedSrc, "deprecated = true") + 2
	if hlDep, err := snapRecRes.DocumentHighlights("app/main.proto", depOptOff); err != nil ||
		!slices.ContainsFunc(hlDep, func(h DocumentHighlight) bool { return h.Kind == HighlightWrite }) {
		t.Fatalf("DocumentHighlights([de|precated = true]) inside recovered Inner = (%+v, %v), want HighlightWrite", hlDep, err)
	}
	semRec, err := snapRecRes.SemanticTokens("app/main.proto")
	if err != nil {
		t.Fatalf("SemanticTokens(recReservedSrc): %v", err)
	}
	depOptStart := strings.Index(recReservedSrc, "deprecated = true")
	innerExportStart := strings.Index(recReservedSrc, "export message Inner")
	if !slices.ContainsFunc(semRec, func(st SemanticToken) bool { return st.Span.Start == depOptStart && st.Kind == SemDecorator }) ||
		!slices.ContainsFunc(semRec, func(st SemanticToken) bool { return st.Span.Start == innerExportStart && st.Kind == SemModifier }) {
		t.Fatalf("SemanticTokens inside recovered Inner missing SemDecorator/SemModifier: %+v", semRec)
	}

	recGroupSrc := "syntax = \"proto2\";\npackage app.v1;\nmessage Outer {\n  optional string draft\n  optional group MyGroup = 2 {\n    optional int32 id = 1;\n  }\n}\n"
	_, snapRecGrp := newSnap(recGroupSrc)
	myGrpOff := strings.Index(recGroupSrc, "MyGroup") + 2
	if prepGrp, err := snapRecGrp.PrepareRename("app/main.proto", myGrpOff); err != nil || prepGrp == nil || prepGrp.Placeholder != "MyGroup" {
		t.Fatalf("PrepareRename(MyGroup) inside recovered block = (%+v, %v), want Placeholder=\"MyGroup\"", prepGrp, err)
	}
	if _, badGrpErr := snapRecGrp.Rename("app/main.proto", myGrpOff, "lowercase_group"); badGrpErr == nil {
		t.Fatalf("Rename(MyGroup -> lowercase_group) inside recovered block succeeded, want capital-letter group error")
	}

	grpLowerNextLineSrc := "syntax = \"proto2\";\npackage app.v1;\nmessage Outer {\n  optional group\n  rep\n}\n"
	_, snapGrpLower := newSnap(grpLowerNextLineSrc)
	repOff := strings.Index(grpLowerNextLineSrc, "rep\n") + len("rep")
	repItems, err := snapGrpLower.Completions("app/main.proto", repOff)
	if err != nil || !slices.ContainsFunc(repItems, func(it CompletionItem) bool {
		return it.Kind == CompletionKeyword && it.Label == "repeated"
	}) || slices.ContainsFunc(repItems, func(it CompletionItem) bool {
		return it.Detail == "app.v1.Outer.rep"
	}) {
		t.Fatalf("Completions(`optional group\\n  rep|`) = (%+v, %v), want repeated keyword and no stolen group Outer.rep", repItems, err)
	}

	{
		legacyLocalDep := []byte(`syntax = "proto2";
package leg.v1;
import "google/protobuf/descriptor.proto";
message local {
  optional string v = 1;
  extensions 100 to 199;
}
extend google.protobuf.FileOptions {
  optional string local_opt = 50011;
}
extend google.protobuf.MessageOptions {
  optional string option = 50012;
}
`)
		ed2024MultiLineLocal := []byte(`edition = "2024";
package leg.v1;
import "leg/legacy.proto";

export message Box {
  option (
    option
  ) = "ok";
  int32 first = 1;
  leg.
    v1
    .local
    val = 2;
  string after_val = 
}

extend
  local {
  int32 ext_id = 101;
}

service Svc {
  rpc Call(
    local
  ) returns (
    leg.v1.
      local
  );
}
`)
		wsLocal, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"leg/legacy.proto": legacyLocalDep,
				"app/main.proto":   ed2024MultiLineLocal,
			}),
			Files:                  []string{"app/main.proto"},
			ReadOnlyFiles:          []string{"leg/legacy.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("New(wsLocal): %v", err)
		}
		snapLocal := wsLocal.Snapshot()
		srcStr := string(ed2024MultiLineLocal)

		// 14a. `le|g.\n    v1\n    .local\n    val = 2;`, `|leg...`, and `.local|` all keep full `leg.v1.local` ReplaceSpan,
		//      and at statement start (`|leg...`) in Edition 2024 `Box`, `CompletionMessageType` qualifies `leg.v1.local`.
		legStartOff := strings.Index(srcStr, "leg.\n    v1\n    .local\n    val")
		legPrefixOff := legStartOff + 2
		wantEnd := legStartOff + len("leg.\n    v1\n    .local")
		legStartItems, err := snapLocal.Completions("app/main.proto", legStartOff)
		if err != nil ||
			!slices.ContainsFunc(legStartItems, func(it CompletionItem) bool {
				return it.Kind == CompletionMessageType && it.Label == "leg.v1.local" && it.ReplaceSpan.End == wantEnd
			}) ||
			slices.ContainsFunc(legStartItems, func(it CompletionItem) bool {
				return it.Kind == CompletionMessageType && it.Label == "local"
			}) {
			t.Fatalf("Completions(`|leg.\\n v1\\n .local\\n val = 2;`) = (%+v, %v), want qualified leg.v1.local and no bare message_type local", legStartItems, err)
		}
		for _, probe := range []int{legPrefixOff, wantEnd} {
			legItems, err := snapLocal.Completions("app/main.proto", probe)
			if err != nil || !slices.ContainsFunc(legItems, func(it CompletionItem) bool {
				return it.Kind == CompletionMessageType && it.Label == "leg.v1.local" &&
					it.ReplaceSpan == (span.Span{Start: legStartOff, End: wantEnd})
			}) {
				t.Fatalf("Completions(probe=%d in multi-line leg.v1.local) = (%+v, %v), want ReplaceSpan=[%d..%d)",
					probe, legItems, err, legStartOff, wantEnd)
			}
		}
		afterValEqOff := strings.Index(srcStr, "string after_val = ") + len("string after_val = ")
		if itemsAfter, err := snapLocal.Completions("app/main.proto", afterValEqOff); err != nil || len(itemsAfter) != 1 || itemsAfter[0].Label != "3" {
			t.Fatalf("Completions(string after_val = |) after `leg.v1.\\n local val = 2;` = (%+v, %v), want 3", itemsAfter, err)
		}

		// 14b. `extend\n  loc|al {` completes extendee message type `local` (not top-level keyword).
		extLocOff := strings.Index(srcStr, "extend\n  local {") + len("extend\n  loc")
		extItems, err := snapLocal.Completions("app/main.proto", extLocOff)
		if err != nil || !slices.ContainsFunc(extItems, func(it CompletionItem) bool {
			return it.Kind == CompletionMessageType && it.Label == "local"
		}) {
			t.Fatalf("Completions(`extend\\n  loc|al {`) = (%+v, %v), want message_type local", extItems, err)
		}

		// 14c. `rpc Call(\n    loc|al\n  )` and `option (\n    opt|ion\n  ) = "ok";` complete inside `(...)`.
		rpcLocOff := strings.Index(srcStr, "rpc Call(\n    local") + len("rpc Call(\n    loc")
		rpcItems, err := snapLocal.Completions("app/main.proto", rpcLocOff)
		if err != nil || !slices.ContainsFunc(rpcItems, func(it CompletionItem) bool {
			return it.Kind == CompletionMessageType && it.Label == "local"
		}) {
			t.Fatalf("Completions(`rpc Call(\\n    loc|al\\n  )`) = (%+v, %v), want message_type local", rpcItems, err)
		}
		optParenOff := strings.Index(srcStr, "option (\n    option") + len("option (\n    opt")
		optParenItems, err := snapLocal.Completions("app/main.proto", optParenOff)
		if err != nil || !slices.ContainsFunc(optParenItems, func(it CompletionItem) bool {
			return it.Kind == CompletionOption && strings.Contains(it.Label, "option")
		}) {
			t.Fatalf("Completions(`option (\\n    opt|ion\\n  )`) = (%+v, %v), want custom option `(option)`", optParenItems, err)
		}
	}

	// 15. Prefix matching on syntax-qualified nested/package types (`map.Sub`, `local.Sub`, `.group.v1.Team`),
	//     qualified field types starting with non-block keywords (`rpc.Status`, `service.v1.Endpoint`, `oneof { message.v1.Item }`),
	//     right-edge `syntax|` / `edition|` keyword completion monotonicity, and `Rename` reserved-name checking across blanked pre-block statements.
	{
		for _, hdrStub := range []struct {
			src  string
			want string
		}{
			{"syntax\nmessage Foo {\n  int32 a = 1;\n}\n", "syntax"},
			{"edition\nmessage Foo {\n  int32 a = 1;\n}\n", "edition"},
		} {
			_, sHdr := newSnap(hdrStub.src)
			rightEdge := len(hdrStub.want)
			itemsHdr, err := sHdr.Completions("app/main.proto", rightEdge)
			if err != nil || !slices.ContainsFunc(itemsHdr, func(it CompletionItem) bool {
				return it.Kind == CompletionKeyword && it.KeywordRole == KeywordTopLevel && it.Label == hdrStub.want &&
					it.ReplaceSpan == (span.Span{Start: 0, End: rightEdge})
			}) {
				t.Fatalf("Completions(%q at right edge %d) = (%+v, %v), want top-level keyword %q",
					hdrStub.src, rightEdge, itemsHdr, err, hdrStub.want)
			}
		}

		blankedReservedSrc := "edition = \"2024\";\npackage app.v1;\nexport message Outer {\n  int32 broken =\n  reserved foo\n  reserved 10 to max\n  export message Inner {\n    int32 x = 1;\n  }\n  string bar = 1;\n}\n"
		_, snapBlankRes := newSnap(blankedReservedSrc)
		barBlankOff := strings.Index(blankedReservedSrc, "bar = 1") + 1
		if _, renErr := snapBlankRes.Rename("app/main.proto", barBlankOff, "foo"); renErr == nil {
			t.Fatalf("Rename(bar -> blanked reserved foo) succeeded, want ErrRenameConflict")
		}
		if _, renMaxErr := snapBlankRes.Rename("app/main.proto", barBlankOff, "max"); renMaxErr != nil {
			t.Fatalf("Rename(bar -> max with `reserved 10 to max`) failed unexpectedly: %v", renMaxErr)
		}

		wsQual, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"google/rpc/status.proto": []byte("syntax = \"proto3\";\npackage google.rpc;\nmessage Status { int32 code = 1; }\n"),
				"service/ep.proto":        []byte("edition = \"2024\";\npackage service.v1;\nexport message Endpoint { string h = 1; }\n"),
				"msgpkg/item.proto":       []byte("syntax = \"proto3\";\npackage message.v1;\nmessage Item { string k = 1; }\n"),
				"grppkg/team.proto":       []byte("edition = \"2024\";\npackage group.v1;\nexport message Team { string t = 1; }\n"),
				"local/nest.proto":        []byte("syntax = \"proto2\";\npackage google;\nmessage local { message Sub { optional string s = 1; } }\nmessage map { message Sub { optional string m = 1; } }\n"),
			}),
			Files:                  []string{},
			ReadOnlyFiles:          []string{"google/rpc/status.proto", "service/ep.proto", "msgpkg/item.proto", "grppkg/team.proto", "local/nest.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("New(wsQual): %v", err)
		}
		baseSnapQual := wsQual.Snapshot()

		checkPrefixOffers := func(bodyStub, wantLabel string) {
			t.Helper()
			tail := ""
			if strings.HasPrefix(bodyStub, "oneof ") {
				tail = "\n  }"
			}
			src := fmt.Sprintf("edition = \"2024\";\npackage google;\nimport \"google/rpc/status.proto\";\nimport \"service/ep.proto\";\nimport \"msgpkg/item.proto\";\nimport \"grppkg/team.proto\";\nimport \"local/nest.proto\";\nexport message Box {\n  %s%s\n}\n", bodyStub, tail)
			s, uErr := baseSnapQual.Create("app.proto", []byte(src))
			if uErr != nil {
				t.Fatalf("Create: %v", uErr)
			}
			off := strings.Index(src, "  "+bodyStub) + 2 + len(bodyStub)
			items, cErr := s.Completions("app.proto", off)
			idx := slices.IndexFunc(items, func(it CompletionItem) bool {
				return it.Kind == CompletionMessageType && it.Label == wantLabel
			})
			if cErr != nil || idx < 0 {
				t.Fatalf("Completions(%q) = (%+v, %v), want message_type %q", bodyStub, items, cErr, wantLabel)
			}
			chosen := items[idx]
			patched, aErr := ApplyEdits([]byte(src), []TextEdit{{Span: chosen.ReplaceSpan, NewText: chosen.InsertText + " probe_f = 1;"}})
			if aErr != nil {
				t.Fatalf("ApplyEdits(%q -> %+v): %v", bodyStub, chosen, aErr)
			}
			sPatched, uErr := s.Update("app.proto", patched)
			if uErr != nil {
				t.Fatalf("Update: %v", uErr)
			}
			res, compErr := sPatched.Compile([]string{"app.proto"}, CompileOptions{})
			if compErr != nil || res.HasErrors() {
				t.Fatalf("Completions(%q) -> ApplyEdits produced uncompilable output (span=%+v):\n%s\ndiags=%+v err=%v",
					bodyStub, chosen.ReplaceSpan, string(patched), res.Diagnostics(), compErr)
			}
		}
		for _, pref := range []string{"ma", "map", "map.", "map.S"} {
			checkPrefixOffers(pref, "google.map.Sub")
		}
		for _, pref := range []string{"lo", "local", "local.", "local.S"} {
			checkPrefixOffers(pref, "google.local.Sub")
		}
		for _, pref := range []string{"gr", "group.", "group.v1.T", "Te"} {
			checkPrefixOffers(pref, ".group.v1.Team")
		}
		checkPrefixOffers("rpc.\n    Sta", "rpc.Status")
		checkPrefixOffers("service.v1.\n    End", "service.v1.Endpoint")
		checkPrefixOffers("oneof pick {\n    message.", "message.v1.Item")

		rpcFieldSrc := []byte("edition = \"2024\";\npackage google;\nimport \"google/rpc/status.proto\";\nimport \"service/ep.proto\";\nexport message Resp {\n  int32 first = 1;\n  string draft\n  service.v1.Endpoint ep = 2\n  rpc.Status err = \n}\n")
		sRpc, err := baseSnapQual.Create("rpc.proto", rpcFieldSrc)
		if err != nil {
			t.Fatalf("Create(rpc.proto): %v", err)
		}
		rpcEqOff := strings.Index(string(rpcFieldSrc), "rpc.Status err = ") + len("rpc.Status err = ")
		rpcEqItems, err := sRpc.Completions("rpc.proto", rpcEqOff)
		if err != nil || len(rpcEqItems) != 1 || rpcEqItems[0].Kind != CompletionFieldNumber || rpcEqItems[0].Label != "3" {
			t.Fatalf("Completions(`rpc.Status err = |` after swallowed `service.v1.Endpoint ep = 2`) = (%+v, %v), want tag 3", rpcEqItems, err)
		}
		if nextTag, okTag, err := sRpc.NextMessageFieldNumber("rpc.proto", rpcEqOff); err != nil || !okTag || nextTag != 3 {
			t.Fatalf("NextMessageFieldNumber(`rpc.Status err = |`) = (%d, %v, %v), want (3, true, nil)", nextTag, okTag, err)
		}
		epOff := strings.Index(string(rpcFieldSrc), "service.v1.Endpoint ep") + 4
		if sugEp, okSug, err := sRpc.SuggestFieldNumber("rpc.proto", epOff); err != nil || !okSug || sugEp.NeedsQuickFix || sugEp.Number != 3 {
			t.Fatalf("SuggestFieldNumber(`service.v1.Endpoint ep = 2`) = (%+v, %v, %v), want Number=3 NeedsQuickFix=false", sugEp, okSug, err)
		}

		rpcCompactSrc := []byte("syntax = \"proto3\";\npackage google;\nimport \"google/rpc/status.proto\";\nmessage Resp {\n  rpc.Status err = 1 [dep\n}\n")
		sRpcCo, err := baseSnapQual.Create("rpcco.proto", rpcCompactSrc)
		if err != nil {
			t.Fatalf("Create(rpcco.proto): %v", err)
		}
		coOff := strings.Index(string(rpcCompactSrc), "[dep") + len("[dep")
		coItems, err := sRpcCo.Completions("rpcco.proto", coOff)
		if err != nil || !slices.ContainsFunc(coItems, func(it CompletionItem) bool {
			return it.Kind == CompletionOption && it.Label == "deprecated"
		}) {
			t.Fatalf("Completions(`rpc.Status err = 1 [dep|`) = (%+v, %v), want FieldOptions deprecated", coItems, err)
		}

		for i, badLHS := range []string{
			"syntax = \"proto3\";\nmessage M {\n  map.Sub field_x = \n}\n",
			"syntax = \"proto3\";\nmessage M {\n  string.Sub field_x = \n}\n",
			"syntax = \"proto2\";\nmessage M {\n  optional group.Sub field_x = \n}\n",
		} {
			fname := fmt.Sprintf("bad_lhs_%d.proto", i)
			sBad, err := baseSnapQual.Create(fname, []byte(badLHS))
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			eqOff := strings.Index(badLHS, "field_x = ") + len("field_x = ")
			badItems, err := sBad.Completions(fname, eqOff)
			if err != nil || slices.ContainsFunc(badItems, func(it CompletionItem) bool { return it.Kind == CompletionFieldNumber }) {
				t.Fatalf("Completions(%q) offered field number on invalid unrooted TypeRef: (%+v, %v)", badLHS, badItems, err)
			}
		}
		for i, goodRootedLHS := range []string{
			"syntax = \"proto3\";\nmessage M {\n  .map.Sub field_x = \n}\n",
			"syntax = \"proto3\";\nmessage M {\n  .string.Sub field_x = \n}\n",
			"syntax = \"proto2\";\nmessage M {\n  optional .group.Sub field_x = \n}\n",
		} {
			fname := fmt.Sprintf("good_rooted_lhs_%d.proto", i)
			sGood, err := baseSnapQual.Create(fname, []byte(goodRootedLHS))
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			eqOff := strings.Index(goodRootedLHS, "field_x = ") + len("field_x = ")
			goodItems, err := sGood.Completions(fname, eqOff)
			if err != nil || !slices.ContainsFunc(goodItems, func(it CompletionItem) bool {
				return it.Kind == CompletionFieldNumber && it.Label == "1"
			}) {
				t.Fatalf("Completions(%q) failed to offer tag 1 on valid rooted TypeRef: (%+v, %v)", goodRootedLHS, goodItems, err)
			}
		}

		// 16. Keyword-named dotted prefixes (`message.|`, `message.v1.It|`, `local |.Sub`),
		//     value-less aggregate field siblings, multi-line `repeated\n  local` Edition 2024
		//     types, concatenated `reserved` string literals, CST-fallback deprecation, and
		//     `SuggestedImports*` inside recovered blocks.
		for _, pref := range []string{"message.", "message.v1.", "message.v1.It"} {
			checkPrefixOffers(pref, ".message.v1.Item")
		}
		checkPrefixOffers("local .Sub", "google.local.Sub")

		for _, aggCase := range []struct {
			body string
			at   string
			want string
		}{
			{"sub\n    tiers: [TIER_F]", "TIER_F", "TIER_FAST"},
			{"sub\n    tit", "tit", "title: "},
			{"[type.googleapis.com/dep.v1.Payload]:\n    tiers: [TIER_F]", "TIER_F", "TIER_FAST"},
			{"[dep.v1.holder_note]\n    tiers: [TIER_S]", "TIER_S", "TIER_SAFE"},
		} {
			aggSrc := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nimport \"google/protobuf/any.proto\";\nexport message AggBox {\n  option (dep.v1.msg_opt_holder) = {\n    %s\n  };\n}\n", aggCase.body)
			_, sAgg := newSnap(aggSrc)
			aggOff := strings.LastIndex(aggSrc, aggCase.at) + len(aggCase.at)
			aggItems, aggErr := sAgg.Completions("app/main.proto", aggOff)
			if aggErr != nil || !slices.ContainsFunc(aggItems, func(it CompletionItem) bool {
				return it.InsertText == aggCase.want || it.Label == aggCase.want
			}) {
				t.Fatalf("Completions(aggregate %q at %q) = (%+v, %v), want %q", aggCase.body, aggCase.at, aggItems, aggErr, aggCase.want)
			}
		}

		repLocalSrc := []byte("edition = \"2024\";\npackage google;\nimport \"local/nest.proto\";\nexport message Box {\n  int32 first = 1;\n  repeated\n    local items = 2;\n}\n")
		sRepLoc, err := baseSnapQual.Create("reploc.proto", repLocalSrc)
		if err != nil {
			t.Fatalf("Create(reploc.proto): %v", err)
		}
		locTypeOff := strings.Index(string(repLocalSrc), "local items") + 3
		locTypeItems, err := sRepLoc.Completions("reploc.proto", locTypeOff)
		if err != nil || !slices.ContainsFunc(locTypeItems, func(it CompletionItem) bool {
			return it.Kind == CompletionMessageType && it.Label == "local"
		}) {
			t.Fatalf("Completions(`repeated\\n    loc|al items = 2;`) = (%+v, %v), want bare message_type local", locTypeItems, err)
		}
		if nextRepTag, okRepTag, err := sRepLoc.NextMessageFieldNumber("reploc.proto", locTypeOff); err != nil || !okRepTag || nextRepTag != 3 {
			t.Fatalf("NextMessageFieldNumber(`repeated\\n    local items = 2;`) = (%d, %v, %v), want (3, true, nil)", nextRepTag, okRepTag, err)
		}
		if sugRep, okSugRep, err := sRepLoc.SuggestFieldNumber("reploc.proto", locTypeOff); err != nil || !okSugRep || sugRep.NeedsQuickFix || sugRep.Number != 3 {
			t.Fatalf("SuggestFieldNumber(`repeated\\n    local items = 2;`) = (%+v, %v, %v), want Number=3 NeedsQuickFix=false", sugRep, okSugRep, err)
		}
		repLocalEqSrc := []byte("edition = \"2024\";\npackage google;\nimport \"local/nest.proto\";\nexport message Box {\n  int32 first = 1;\n  repeated\n    local items = \n}\n")
		sRepEq, err := baseSnapQual.Create("reploc_eq.proto", repLocalEqSrc)
		if err != nil {
			t.Fatalf("Create(reploc_eq.proto): %v", err)
		}
		repEqOff := strings.Index(string(repLocalEqSrc), "items = ") + len("items = ")
		repEqItems, err := sRepEq.Completions("reploc_eq.proto", repEqOff)
		if err != nil || len(repEqItems) != 1 || repEqItems[0].Label != "2" {
			t.Fatalf("Completions(`repeated\\n    local items = |`) = (%+v, %v), want tag 2", repEqItems, err)
		}

		concatResFieldNumSrc := []byte("syntax = \"proto3\";\nmessage M {\n  int32 a = 1;\n  reserved \"very_long_\"\n    \"field_name\"\n}\n")
		fnOff := strings.Index(string(concatResFieldNumSrc), "\"field_name\"") + 4
		if tag, ok := NextMessageFieldNumberInSource("concat_res.proto", concatResFieldNumSrc, fnOff); ok {
			t.Fatalf("NextMessageFieldNumberInSource inside multi-line concatenated reserved string = (%d, true), want false", tag)
		}

		concatResRenameSrc := "syntax = \"proto3\";\npackage app.v1;\nmessage M {\n  int32 broken =\n  reserved \"foo\" \"bar\";\n  string baz = 1;\n}\n"
		_, sConcatRen := newSnap(concatResRenameSrc)
		bazOff := strings.Index(concatResRenameSrc, "baz = 1") + 1
		if _, err := sConcatRen.Rename("app/main.proto", bazOff, "foobar"); err == nil {
			t.Fatalf("Rename(baz -> concatenated reserved \"foo\" \"bar\") succeeded, want ErrRenameConflict")
		}
		if _, err := sConcatRen.Rename("app/main.proto", bazOff, "foo"); err != nil {
			t.Fatalf("Rename(baz -> non-reserved prefix \"foo\" of \"foo\" \"bar\") failed unexpectedly: %v", err)
		}

		unmatDepSrc := "syntax = \"proto2\";\npackage app.v1;\nmessage OuterDep {\n  optional string draft\n  message DepInner {\n    option deprecated = true;\n    optional string old_f = 1 [deprecated = true];\n  }\n}\nextend Missing {\n  optional string old_ext = 1 [deprecated = true];\n}\n"
		_, sUnmatDep := newSnap(unmatDepSrc)
		for _, targetStr := range []string{"DepInner", "old_f", "old_ext"} {
			hOff := strings.Index(unmatDepSrc, targetStr) + 2
			hov, hErr := sUnmatDep.Hover("app/main.proto", hOff)
			if hErr != nil || hov == nil || hov.Descriptor != nil || !hov.Deprecated {
				t.Fatalf("Hover(%q) = (%+v, %v), want CST-fallback Descriptor=nil Deprecated=true", targetStr, hov, hErr)
			}
		}

		recSugImpSrc := "edition = \"2024\";\npackage app.v1;\nexport message Outer {\n  google.protobuf.Duration pre_dur\n  export message Inner {\n    google.protobuf.Timestamp ts = 1;\n  }\n}\n"
		_, sRecSug := newSnap(recSugImpSrc)
		tsOff := strings.Index(recSugImpSrc, "Timestamp") + 2
		if imps, err := sRecSug.SuggestedImports("app/main.proto", tsOff); err != nil || !slices.Equal(imps, []string{"google/protobuf/timestamp.proto"}) {
			t.Fatalf("SuggestedImports(recovered Inner Timestamp) = (%+v, %v), want [google/protobuf/timestamp.proto]", imps, err)
		}
		if spanImps, err := sRecSug.SuggestedImportsInSpan("app/main.proto", span.Span{Start: 0, End: len(recSugImpSrc)}); err != nil ||
			!slices.Equal(spanImps, []string{"google/protobuf/duration.proto", "google/protobuf/timestamp.proto"}) {
			t.Fatalf("SuggestedImportsInSpan(whole file across blanked+recovered) = (%+v, %v), want [duration.proto, timestamp.proto]", spanImps, err)
		}

		// 17. Adjacent aggregate value-to-bracket / error boundaries, aggregate completions
		//     inside recovered blocks, and multi-level nested blanked declaration/reference parity.
		adjIdentBrackSrc := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message AdjBox {\n  option (dep.v1.msg_opt_holder) = {\n    sub: { enabled: true[dep.v1.sub_note]: \"ok\" }\n  };\n}\n"
		_, sAdjIB := newSnap(adjIdentBrackSrc)
		trueEndOff := strings.Index(adjIdentBrackSrc, "true[") + len("true")
		trueItems, err := sAdjIB.Completions("app/main.proto", trueEndOff)
		if err != nil || !slices.ContainsFunc(trueItems, func(it CompletionItem) bool {
			return it.Label == "true" && it.ReplaceSpan == (span.Span{Start: trueEndOff - 4, End: trueEndOff})
		}) {
			t.Fatalf("Completions(`enabled: true|[dep.v1.sub_note]`) = (%+v, %v), want bool `true` replacing [true]", trueItems, err)
		}
		afterLBOff := trueEndOff + 1
		brackItems, err := sAdjIB.Completions("app/main.proto", afterLBOff)
		if err != nil || !slices.ContainsFunc(brackItems, func(it CompletionItem) bool {
			return strings.Contains(it.Label, "sub_note")
		}) {
			t.Fatalf("Completions(`enabled: true[|dep.v1.sub_note]`) = (%+v, %v), want sub_note extension", brackItems, err)
		}

		adjErrValSrc := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message AdjErrBox {\n  option (dep.v1.msg_opt_holder) = {\n    sub: { enabled: tr: \"x\" }\n  };\n}\n"
		_, sAdjErr := newSnap(adjErrValSrc)
		trEndOff := strings.Index(adjErrValSrc, "tr: ") + len("tr")
		trItems, err := sAdjErr.Completions("app/main.proto", trEndOff)
		if err != nil || !slices.ContainsFunc(trItems, func(it CompletionItem) bool {
			return it.Label == "true" && it.ReplaceSpan == (span.Span{Start: trEndOff - 2, End: trEndOff})
		}) {
			t.Fatalf("Completions(`enabled: tr|: \"x\"`) = (%+v, %v), want bool `true` replacing [tr]", trItems, err)
		}

		for _, adjLit := range []struct {
			glued  string
			spaced string
			anchor string
		}{
			{"count: 42[dep.v1.sub_note]: \"ok\"", "count: 42 [dep.v1.sub_note]: \"ok\"", "42"},
			{"count: -1[dep.v1.sub_note]: \"ok\"", "count: -1 [dep.v1.sub_note]: \"ok\"", "-1"},
		} {
			// Glued `42|[dep.v1.sub_note]` sits at the right edge of `42` (must NOT offer bare keys that glue `42label`),
			// while `42[|dep.v1.sub_note]` (`gluedLB+1`) completes `[dep.v1.sub_note]`, and spaced `42 |[dep.v1.sub_note]`
			// offers field-key completions at `|[`.
			litGluedSrc := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message LitBox {\n  option (dep.v1.msg_opt_holder) = {\n    sub: { %s }\n  };\n}\n", adjLit.glued)
			_, sLitG := newSnap(litGluedSrc)
			gluedLB := strings.Index(litGluedSrc, adjLit.anchor+"[") + len(adjLit.anchor)
			if gluedAtLB, gErr := sLitG.Completions("app/main.proto", gluedLB); gErr != nil || len(gluedAtLB) != 0 {
				t.Fatalf("Completions(glued %q at `42|[`) = (%+v, %v), want empty to prevent `42label` lexical glue", adjLit.glued, gluedAtLB, gErr)
			}
			afterGluedLB, agErr := sLitG.Completions("app/main.proto", gluedLB+1)
			if agErr != nil || !slices.ContainsFunc(afterGluedLB, func(it CompletionItem) bool {
				return strings.Contains(it.Label, "sub_note")
			}) {
				t.Fatalf("Completions(glued %q at `42[|`) = (%+v, %v), want sub_note extension", adjLit.glued, afterGluedLB, agErr)
			}
			litSpacedSrc := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message LitSpaced {\n  option (dep.v1.msg_opt_holder) = {\n    sub: { %s }\n  };\n}\n", adjLit.spaced)
			_, sLitS := newSnap(litSpacedSrc)
			spacedLB := strings.Index(litSpacedSrc, adjLit.anchor+" [") + len(adjLit.anchor) + 1
			spacedItems, sErr := sLitS.Completions("app/main.proto", spacedLB)
			if sErr != nil || !slices.ContainsFunc(spacedItems, func(it CompletionItem) bool {
				return it.Label == "label"
			}) {
				t.Fatalf("Completions(spaced %q at `|[`) = (%+v, %v), want field-key completion", adjLit.spaced, spacedItems, sErr)
			}
		}

		recAggSrc := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message Outer {\n  string pre_draft\n  export message Inner {\n    option (dep.v1.msg_opt_holder) = {\n      [dep.v1.holder_n\n      tiers: [TIER_F]\n    };\n  }\n}\n"
		_, sRecAgg := newSnap(recAggSrc)
		recBrackOff := strings.Index(recAggSrc, "holder_n") + len("holder_n")
		recBrackItems, err := sRecAgg.Completions("app/main.proto", recBrackOff)
		if err != nil || !slices.ContainsFunc(recBrackItems, func(it CompletionItem) bool {
			return strings.Contains(it.Label, "holder_note")
		}) {
			t.Fatalf("Completions(unclosed bracket inside recovered Inner) = (%+v, %v), want holder_note", recBrackItems, err)
		}
		recTierOff := strings.Index(recAggSrc, "TIER_F") + len("TIER_F")
		recTierItems, err := sRecAgg.Completions("app/main.proto", recTierOff)
		if err != nil || !slices.ContainsFunc(recTierItems, func(it CompletionItem) bool {
			return it.Label == "TIER_FAST"
		}) {
			t.Fatalf("Completions(reparsed array value after unclosed bracket inside recovered Inner) = (%+v, %v), want TIER_FAST", recTierItems, err)
		}

		nestedBlankSrc := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nimport \"google/protobuf/duration.proto\";\nexport message Outer {\n  google.protobuf.Timestamp outer_ts\n  export message Inner {\n    option deprecated = true\n    reserved inner_taken;\n    google.protobuf.Duration inner_dur = 1\n    export message Leaf {\n      google.protobuf.Empty leaf_e = 1;\n      int32 leaf_id = 2;\n    }\n  }\n}\n"
		_, sNested := newSnap(nestedBlankSrc)
		outerTSOff := strings.Index(nestedBlankSrc, "Timestamp") + 2
		innerDurTypeOff := strings.Index(nestedBlankSrc, "Duration inner_dur") + 2
		innerDurNameOff := strings.Index(nestedBlankSrc, "inner_dur") + 2
		leafEmptyOff := strings.Index(nestedBlankSrc, "Empty") + 2
		innerMsgOff := strings.Index(nestedBlankSrc, "Inner {") + 2

		for _, impCheck := range []struct {
			off  int
			want []string
		}{
			{outerTSOff, []string{"google/protobuf/timestamp.proto"}},
			{leafEmptyOff, []string{"google/protobuf/empty.proto"}},
		} {
			gotImp, impErr := sNested.SuggestedImports("app/main.proto", impCheck.off)
			if impErr != nil || !slices.Equal(gotImp, impCheck.want) {
				t.Fatalf("SuggestedImports(%d) = (%+v, %v), want %v", impCheck.off, gotImp, impErr, impCheck.want)
			}
		}
		if allImps, err := sNested.SuggestedImportsInSpan("app/main.proto", span.Span{Start: 0, End: len(nestedBlankSrc)}); err != nil ||
			!slices.Equal(allImps, []string{"google/protobuf/empty.proto", "google/protobuf/timestamp.proto"}) {
			t.Fatalf("SuggestedImportsInSpan(2-level nested blanked) = (%+v, %v), want [empty.proto, timestamp.proto]", allImps, err)
		}

		locDurType, err := sNested.Locate("app/main.proto", innerDurTypeOff)
		if err != nil || locDurType.Kind != TargetSymbolRef || locDurType.Symbol == nil || locDurType.Symbol.FullName != "google.protobuf.Duration" {
			t.Fatalf("Locate(2-level blanked Duration TypeRef) = (%+v, %v), want google.protobuf.Duration ref", locDurType, err)
		}
		locDurName, err := sNested.Locate("app/main.proto", innerDurNameOff)
		if err != nil || locDurName.Kind != TargetSymbolDecl || locDurName.Symbol == nil || locDurName.Symbol.FullName != "app.v1.Outer.Inner.inner_dur" {
			t.Fatalf("Locate(2-level blanked inner_dur decl) = (%+v, %v), want app.v1.Outer.Inner.inner_dur decl", locDurName, err)
		}
		hovInner, err := sNested.Hover("app/main.proto", innerMsgOff)
		if err != nil || hovInner == nil || !hovInner.Deprecated {
			t.Fatalf("Hover(Inner with blanked `option deprecated = true`) = (%+v, %v), want Deprecated=true", hovInner, err)
		}
		if _, err := sNested.Rename("app/main.proto", innerDurNameOff, "inner_taken"); err == nil {
			t.Fatalf("Rename(2-level blanked inner_dur -> reserved inner_taken) succeeded, want ErrRenameConflict")
		}
		docSyms, err := sNested.DocumentSymbols("app/main.proto")
		if err != nil {
			t.Fatalf("DocumentSymbols: %v", err)
		}
		var foundOuterTS, foundInnerDur, foundLeaf bool
		for _, sym := range docSyms {
			if sym.Name == "Outer" {
				for _, ch := range sym.Children {
					if ch.Name == "outer_ts" {
						foundOuterTS = true
					}
					if ch.Name == "Inner" {
						if !ch.Deprecated {
							t.Fatalf("DocumentSymbol Inner.Deprecated = false, want true")
						}
						for _, ich := range ch.Children {
							if ich.Name == "inner_dur" {
								foundInnerDur = true
							}
							if ich.Name == "Leaf" {
								foundLeaf = true
							}
						}
					}
				}
			}
		}
		if !foundOuterTS || !foundInnerDur || !foundLeaf {
			t.Fatalf("DocumentSymbols missing recovered hierarchy: outer_ts=%v inner_dur=%v Leaf=%v (%+v)", foundOuterTS, foundInnerDur, foundLeaf, docSyms)
		}
		semToks, err := sNested.SemanticTokens("app/main.proto")
		if err != nil || !slices.ContainsFunc(semToks, func(st SemanticToken) bool {
			return st.Span.Start <= innerDurTypeOff && innerDurTypeOff <= st.Span.End && st.Kind == SemType
		}) {
			t.Fatalf("SemanticTokens missing SemType on 2-level blanked Duration: (%+v, %v)", semToks, err)
		}
		selNested, err := sNested.SelectionRanges("app/main.proto", []int{innerDurNameOff})
		if err != nil || len(selNested) != 1 || len(selNested[0]) < 4 {
			t.Fatalf("SelectionRanges(2-level blanked inner_dur) = (%+v, %v), want >= 4 nested spans", selNested, err)
		}

		// Negative control: trailing dot `leg.v1.\n  export message Inner` must NOT hallucinate
		// a stolen `leg.v1.export` reference or SuggestedImports candidate across the newline!
		stolenDotSrc := []byte("edition = \"2024\";\npackage app.v1;\nexport message Outer {\n  leg.v1.\n  export message Inner {\n    int32 x = 1;\n  }\n}\n")
		wsStolen, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"leg/exp.proto":  []byte("syntax = \"proto2\";\npackage leg.v1;\nmessage export { optional string e = 1; }\n"),
				"app/main.proto": stolenDotSrc,
			}),
			Files:         []string{"app/main.proto"},
			ReadOnlyFiles: []string{"leg/exp.proto"},
		})
		if err != nil {
			t.Fatalf("New(wsStolen): %v", err)
		}
		sStolen := wsStolen.Snapshot()
		if imps, err := sStolen.SuggestedImportsInSpan("app/main.proto", span.Span{Start: 0, End: len(stolenDotSrc)}); err != nil || len(imps) != 0 {
			t.Fatalf("SuggestedImportsInSpan(stolen `leg.v1.\\n  export`) = (%+v, %v), want empty", imps, err)
		}
		stolenImpSrc := []byte("edition = \"2024\";\npackage app.v1;\nimport \"leg/exp.proto\";\nexport message Outer {\n  leg.v1.\n  export message Inner {\n    int32 x = 1;\n  }\n}\n")
		sStolenImp, err := sStolen.Update("app/main.proto", stolenImpSrc)
		if err != nil {
			t.Fatalf("Update(sStolenImp): %v", err)
		}
		legOff := strings.Index(string(stolenImpSrc), "leg.v1.") + 1
		if locStolen, err := sStolenImp.Locate("app/main.proto", legOff); err != nil || locStolen.Kind != TargetNone {
			t.Fatalf("Locate(imported stolen `leg.v1.\\n  export` at leg) = (%+v, %v), want TargetNone", locStolen, err)
		}
		legDotEnd := strings.Index(string(stolenImpSrc), "leg.v1.") + len("leg.v1.")
		selStolen, err := sStolenImp.SelectionRanges("app/main.proto", []int{legOff})
		if err != nil || len(selStolen) != 1 {
			t.Fatalf("SelectionRanges(stolen `leg.v1.\\n  export`): (%+v, %v)", selStolen, err)
		}
		for _, sp := range selStolen[0] {
			if sp.Start >= legOff-1 && sp.End > legDotEnd && sp.End < len(stolenImpSrc) {
				t.Fatalf("SelectionRanges(stolen `leg.v1.\\n  export`) leaked past tokenEnd=%d into recovered block: %+v (chain=%+v)", legDotEnd, sp, selStolen[0])
			}
		}

		// Single-line `extend app.v1.` and `rpc Draft( // draft note` before recovered blocks
		// must clamp declaration/symbol/folding/selection spans to `tokenEnd` (never `blankEnd`).
		extStubSrc := "edition = \"2024\";\npackage app.v1;\nextend app.v1.\nexport message Inner {\n  int32 x = 1;\n}\n"
		_, sExtStub := newSnap(extStubSrc)
		extFolds, err := sExtStub.FoldingRanges("app/main.proto")
		if err != nil {
			t.Fatalf("FoldingRanges(extStubSrc): %v", err)
		}
		innerStart := strings.Index(extStubSrc, "export message Inner")
		for _, fr := range extFolds {
			if fr.Span.Start < innerStart {
				t.Fatalf("FoldingRanges(single-line `extend app.v1.`) emitted phantom fold %+v before Inner (%d)", fr, innerStart)
			}
		}

		pkgAtZeroSrc := "package\nmessage Foo {\n  int32 x = 1;\n} // end\n"
		_, sPkgZero := newSnap(pkgAtZeroSrc)
		wantFileDeclEnd := strings.Index(pkgAtZeroSrc, "} // end") + 1
		selPkgZero, err := sPkgZero.SelectionRanges("app/main.proto", []int{2})
		if err != nil || len(selPkgZero) != 1 || len(selPkgZero[0]) != 3 ||
			selPkgZero[0][0] != (span.Span{Start: 0, End: len("package")}) ||
			selPkgZero[0][1] != (span.Span{Start: 0, End: wantFileDeclEnd}) ||
			selPkgZero[0][2] != (span.Span{Start: 0, End: len(pkgAtZeroSrc)}) {
			t.Fatalf("SelectionRanges(`package\\nmessage Foo`) = (%+v, %v), want [[0..7), [0..%d), [0..%d)]", selPkgZero, err, wantFileDeclEnd, len(pkgAtZeroSrc))
		}

		rpcStubCommentSrc := "syntax = \"proto3\";\npackage app.v1;\nimport \"dep/opts.proto\";\nservice Api {\n  rpc Draft( // draft note\n  rpc Live(dep.v1.Payload) returns (dep.v1.Payload) {\n    option deprecated = true;\n  }\n}\n"
		_, sRPCStub := newSnap(rpcStubCommentSrc)
		wantDraftEnd := strings.Index(rpcStubCommentSrc, "rpc Draft(") + len("rpc Draft(")
		rpcSyms, err := sRPCStub.DocumentSymbols("app/main.proto")
		if err != nil {
			t.Fatalf("DocumentSymbols(rpcStubCommentSrc): %v", err)
		}
		foundDraftSym := false
		for _, sym := range rpcSyms {
			if sym.Name == "Api" {
				for _, ch := range sym.Children {
					if ch.Name == "Draft" {
						foundDraftSym = true
						if ch.Span.End != wantDraftEnd {
							t.Fatalf("DocumentSymbol Draft.Span.End = %d, want tokenEnd %d", ch.Span.End, wantDraftEnd)
						}
					}
				}
			}
		}
		if !foundDraftSym {
			t.Fatalf("DocumentSymbols(rpcStubCommentSrc) missing Draft method: %+v", rpcSyms)
		}
		draftLoc, err := sRPCStub.Locate("app/main.proto", strings.Index(rpcStubCommentSrc, "Draft")+2)
		if err != nil || draftLoc.Symbol == nil || draftLoc.Symbol.Span.End != wantDraftEnd {
			t.Fatalf("Locate(Draft).Symbol = (%+v, %v), want Span.End=%d", draftLoc, err, wantDraftEnd)
		}
		liveStart := strings.Index(rpcStubCommentSrc, "rpc Live")
		rpcFolds, err := sRPCStub.FoldingRanges("app/main.proto")
		if err != nil {
			t.Fatalf("FoldingRanges(rpcStubCommentSrc): %v", err)
		}
		for _, fr := range rpcFolds {
			if fr.Span.Start > strings.Index(rpcStubCommentSrc, "service Api") && fr.Span.Start < liveStart {
				t.Fatalf("FoldingRanges(`rpc Draft( // draft note`) emitted phantom fold %+v", fr)
			}
		}
		noteOff := strings.Index(rpcStubCommentSrc, "draft note") + 2
		noteEnd := strings.Index(rpcStubCommentSrc, "// draft note") + len("// draft note")
		selNote, err := sRPCStub.SelectionRanges("app/main.proto", []int{noteOff})
		if err != nil || len(selNote) != 1 || len(selNote[0]) < 4 || selNote[0][1].End != noteEnd {
			t.Fatalf("SelectionRanges(`// draft note` on blanked line) = (%+v, %v), want comment span ending at %d", selNote, err, noteEnd)
		}
	}
}

func TestSwallowedBlockRecoveryDifferentialRapid(t *testing.T) {
	t.Parallel()

	depProto := []byte(`syntax = "proto2";
package dep.v1;
import "google/protobuf/descriptor.proto";
message Payload {
  optional string id = 1;
}
message Holder {
  optional string title = 1;
}
extend google.protobuf.MessageOptions {
  optional Holder msg_opt_holder = 50003;
}
`)

	topBrokenChoices := []string{
		"import \"dep/opts.proto\"",
		"option java_multiple_files = true",
		"option java_package =",
		"package app.",
		"extend app.v1.",
		"package",
	}
	msgBrokenChoices := []string{
		"string draft",
		"repeated string",
		"dep.v1.",
		"int32 broken =",
		"option deprecated = true",
		"option deprecated =",
		"string draft\n  /* multi-line\n     doc */",
		"int32 tagged = 90 [(f_opt) = {\n    id: \"1\"\n  }] ",
	}
	svcBrokenChoices := []string{
		"option deprecated = true",
		"option deprecated =",
		"rpc Draft(dep.v1.Payload) returns (dep.v1.Payload)",
		"rpc Draft( // draft note",
		"rpc Draft(dep.v1.Payload",
	}
	enumBrokenChoices := []string{
		"",
		"BROKEN =",
		"BROKEN",
		"option deprecated =",
	}

	rapid.Check(t, func(rt *rapid.T) {
		isEd2024 := rapid.Bool().Draw(rt, "is_ed2024")
		hdr := "syntax = \"proto3\";\n"
		vis := ""
		if isEd2024 {
			hdr = "edition = \"2024\";\n"
			if rapid.Bool().Draw(rt, "multiline_vis") {
				vis = "export\n  "
			} else {
				vis = "export "
			}
		}
		topStub := rapid.SampledFrom(topBrokenChoices).Draw(rt, "top_stub")
		pkgHdr := "package app.v1;\n"
		if topStub == "package app." {
			pkgHdr = ""
		}
		msgStub1 := rapid.SampledFrom(msgBrokenChoices).Draw(rt, "msg_stub1")
		msgStub2 := rapid.SampledFrom(msgBrokenChoices).Draw(rt, "msg_stub2")
		svcStub := rapid.SampledFrom(svcBrokenChoices).Draw(rt, "svc_stub")
		enumStub := rapid.SampledFrom(enumBrokenChoices).Draw(rt, "enum_stub")
		includeSwallowedReserved := rapid.Bool().Draw(rt, "swallowed_reserved")
		includeRootedAfterStub := rapid.Bool().Draw(rt, "rooted_after_stub")
		includeMultiLineMapAfterStub := rapid.Bool().Draw(rt, "multiline_map_after_stub")

		cleanStubPreservingOffsets := func(s string) string {
			if s == "package app." {
				return "package app;"
			}
			if strings.HasPrefix(s, "int32 tagged = 90 ") && strings.HasSuffix(s, " ") {
				return s[:len(s)-1] + ";"
			}
			b := []byte(s)
			for i, ch := range b {
				if ch != '\n' {
					b[i] = ' '
				}
			}
			return string(b)
		}

		extraOuterLines := ""
		if includeSwallowedReserved {
			extraOuterLines += "  reserved 2 to 4;\n"
			if isEd2024 {
				extraOuterLines += "  reserved swallowed_res;\n"
			} else {
				extraOuterLines += "  reserved \"swallowed_\" \"res\";\n"
			}
		}
		if includeRootedAfterStub {
			extraOuterLines += "  .dep.v1.Payload rooted_after = 5;\n"
		}
		if includeMultiLineMapAfterStub {
			extraOuterLines += "  map<string,\n    dep.v1\n    .Payload> ml_map = 6;\n"
		}

		buildSrc := func(clean bool) string {
			tLine := topStub
			m1 := msgStub1
			m2 := msgStub2
			s1 := svcStub
			e1 := enumStub
			if clean {
				tLine = cleanStubPreservingOffsets(topStub)
				m1 = cleanStubPreservingOffsets(msgStub1)
				m2 = cleanStubPreservingOffsets(msgStub2)
				s1 = cleanStubPreservingOffsets(svcStub)
				e1 = cleanStubPreservingOffsets(enumStub)
			}
			return fmt.Sprintf(`%s%simport "dep/opts.proto";
%s
%smessage Outer {
  int32 a = 1;
  %s
%s  %smessage Inner {
    option (dep.v1.msg_opt_holder) = { tit };
    google.protobuf.Timestamp sub_a = 1;
    int32 sub_b = 2;
    string sub_c = 
    %smessage Leaf {
      int32 leaf_a = 1;
    }
  }
  %s
  oneof outer_choice {
    string oc = 
  }
  enum Status {
    %s
    STATUS_ZERO = 0;
    reserved 1 to 2;
    STATUS_NEXT = 
  }
  int32 rename_probe = 98;
}

service Api {
  %s
  rpc Call(dep.v1.Payload) returns (dep.v1.Payload) {
    
  }
}
`, hdr, pkgHdr, tLine, vis, m1, extraOuterLines, vis, vis, m2, e1, s1)
		}

		brokenSrc := []byte(buildSrc(false))
		cleanSrc := []byte(buildSrc(true))
		if len(brokenSrc) != len(cleanSrc) {
			rt.Fatalf("length mismatch %d vs %d", len(brokenSrc), len(cleanSrc))
		}

		mkSnap := func(src []byte) *Snapshot {
			ws, err := New(Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"dep/opts.proto": depProto,
					"app/main.proto": src,
				}),
				Files:                  []string{"app/main.proto"},
				ReadOnlyFiles:          []string{"dep/opts.proto"},
				IncludeStandardImports: true,
			})
			if err != nil {
				rt.Fatalf("New: %v", err)
			}
			return ws.Snapshot()
		}

		sBroken := mkSnap(brokenSrc)
		sClean := mkSnap(cleanSrc)

		probes := []int{
			strings.Index(string(cleanSrc), "{ tit }") + len("{ tit"),
			strings.Index(string(cleanSrc), "string sub_c = ") + len("string sub_c = "),
			strings.Index(string(cleanSrc), "string oc = ") + len("string oc = "),
			strings.Index(string(cleanSrc), "STATUS_NEXT = ") + len("STATUS_NEXT = "),
			strings.Index(string(cleanSrc), "rpc Call(dep.v1.Payload) returns (dep.v1.Payload) {\n    ") + len("rpc Call(dep.v1.Payload) returns (dep.v1.Payload) {\n    "),
		}
		for _, off := range probes {
			locB, errB := sBroken.Locate("app/main.proto", off)
			locC, errC := sClean.Locate("app/main.proto", off)
			if errB != nil || errC != nil || locB.EnclosingScope != locC.EnclosingScope {
				rt.Fatalf("Locate(%d) EnclosingScope broken=%q (%v) vs clean=%q (%v)\nbroken:\n%s",
					off, locB.EnclosingScope, errB, locC.EnclosingScope, errC, string(brokenSrc))
			}

			itemsB, errB := sBroken.Completions("app/main.proto", off)
			itemsC, errC := sClean.Completions("app/main.proto", off)
			if errB != nil || errC != nil || len(itemsB) != len(itemsC) {
				rt.Fatalf("Completions(%d) count broken=%d (%v) vs clean=%d (%v)\nbrokenItems=%+v\ncleanItems=%+v\nbroken:\n%s",
					off, len(itemsB), errB, len(itemsC), errC, itemsB, itemsC, string(brokenSrc))
			}
			for i := range itemsC {
				if itemsB[i].Label != itemsC[i].Label || itemsB[i].Kind != itemsC[i].Kind ||
					itemsB[i].KeywordRole != itemsC[i].KeywordRole || itemsB[i].ReplaceSpan != itemsC[i].ReplaceSpan {
					rt.Fatalf("Completions(%d)[%d] broken=%+v vs clean=%+v", off, i, itemsB[i], itemsC[i])
				}
			}

			tagB, okB, _ := sBroken.NextMessageFieldNumber("app/main.proto", off)
			tagC, okC, _ := sClean.NextMessageFieldNumber("app/main.proto", off)
			if okB != okC || tagB != tagC {
				rt.Fatalf("NextMessageFieldNumber(%d) broken=(%d,%v) vs clean=(%d,%v)", off, tagB, okB, tagC, okC)
			}
		}

		tsProbeOff := strings.Index(string(cleanSrc), "google.protobuf.Timestamp") + len("google.protobuf.Time")
		sugImpB, sErrB := sBroken.SuggestedImports("app/main.proto", tsProbeOff)
		sugImpC, sErrC := sClean.SuggestedImports("app/main.proto", tsProbeOff)
		if sErrB != nil || sErrC != nil || !slices.Equal(sugImpB, sugImpC) || !slices.Equal(sugImpC, []string{"google/protobuf/timestamp.proto"}) {
			rt.Fatalf("SuggestedImports(%d) broken=(%+v,%v) vs clean=(%+v,%v)", tsProbeOff, sugImpB, sErrB, sugImpC, sErrC)
		}

		if includeSwallowedReserved {
			renOff := strings.Index(string(cleanSrc), "rename_probe = 98") + 2
			_, errRenB := sBroken.Rename("app/main.proto", renOff, "swallowed_res")
			_, errRenC := sClean.Rename("app/main.proto", renOff, "swallowed_res")
			if (errRenB == nil) != (errRenC == nil) || errRenB == nil {
				rt.Fatalf("Rename(rename_probe -> swallowed_res) brokenErr=%v vs cleanErr=%v\nbroken:\n%s",
					errRenB, errRenC, string(brokenSrc))
			}
		}

		// Universal laminar AST invariants across DocumentSymbols, FoldingRanges, and SelectionRanges
		// on `sBroken`: blanked pre-block statements must NEVER leak spans, phantom folds, or
		// stolen selection ancestors past their own line/token bounds into recovered blocks.
		docSymsB, dErr := sBroken.DocumentSymbols("app/main.proto")
		if dErr != nil {
			rt.Fatalf("DocumentSymbols: %v", dErr)
		}
		var checkSymHierarchy func(syms []DocumentSymbol)
		checkSymHierarchy = func(syms []DocumentSymbol) {
			for i, sym := range syms {
				if sym.Span.Start < 0 || sym.Span.End > len(brokenSrc) || sym.Span.End < sym.Span.Start ||
					sym.SelectionSpan.Start < sym.Span.Start || sym.SelectionSpan.End > sym.Span.End ||
					sym.SelectionSpan.End < sym.SelectionSpan.Start {
					rt.Fatalf("invalid DocumentSymbol span %+v\nbroken:\n%s", sym, string(brokenSrc))
				}
				if i > 0 && syms[i-1].Span.End > sym.Span.Start {
					rt.Fatalf("overlapping sibling DocumentSymbols %+v vs %+v\nbroken:\n%s", syms[i-1], sym, string(brokenSrc))
				}
				checkSymHierarchy(sym.Children)
			}
		}
		checkSymHierarchy(docSymsB)

		foldsB, fErr := sBroken.FoldingRanges("app/main.proto")
		if fErr != nil {
			rt.Fatalf("FoldingRanges: %v", fErr)
		}

		type stubWindow struct {
			text  string
			start int
		}
		topPos := strings.Index(string(brokenSrc), topStub+"\n"+vis+"message Outer")
		m2Pos := strings.Index(string(brokenSrc), "  "+msgStub2+"\n  oneof outer_choice") + 2
		s1Pos := strings.Index(string(brokenSrc), "  "+svcStub+"\n  rpc Call") + 2
		windows := []stubWindow{
			{text: topStub, start: topPos},
			{text: msgStub2, start: m2Pos},
			{text: svcStub, start: s1Pos},
		}
		if extraOuterLines == "" {
			m1Pos := strings.Index(string(brokenSrc), "  "+msgStub1+"\n  "+vis+"message Inner") + 2
			windows = append(windows, stubWindow{text: msgStub1, start: m1Pos})
		}
		for _, w := range windows {
			if w.start < 0 || len(w.text) == 0 {
				continue
			}
			wEnd := w.start + len(w.text)
			if !strings.Contains(w.text, "\n") {
				for _, fr := range foldsB {
					if fr.Kind == FoldRegion && fr.Span.Start >= w.start && fr.Span.Start < wEnd {
						rt.Fatalf("phantom FoldRegion %+v inside single-line blanked stub %q ([%d..%d))\nbroken:\n%s",
							fr, w.text, w.start, wEnd, string(brokenSrc))
					}
				}
			}
			probeOffs := []int{w.start, w.start + len(w.text)/2, wEnd}
			sels, selErr := sBroken.SelectionRanges("app/main.proto", probeOffs)
			if selErr != nil || len(sels) != len(probeOffs) {
				rt.Fatalf("SelectionRanges(%v): (%+v, %v)", probeOffs, sels, selErr)
			}
			for pi, chain := range sels {
				off := probeOffs[pi]
				for ci, sp := range chain {
					if sp.Start < 0 || sp.End > len(brokenSrc) || off < sp.Start || off > sp.End {
						rt.Fatalf("invalid SelectionRange[%d]=%+v at off=%d", ci, sp, off)
					}
					if ci > 0 && (sp.Start > chain[ci-1].Start || sp.End < chain[ci-1].End || sp == chain[ci-1]) {
						rt.Fatalf("non-expanding SelectionRange[%d]=%+v after %+v", ci, sp, chain[ci-1])
					}
					if sp.Start >= w.start && sp.End > wEnd && !(w.start == 0 && sp.End == len(brokenSrc)) {
						rt.Fatalf("SelectionRange %+v at off=%d leaked past stub %q ([%d..%d)) into recovered block\nbroken:\n%s",
							sp, off, w.text, w.start, wEnd, string(brokenSrc))
					}
				}
			}
		}
	})
}

func TestCrossNewlineStatementSegmentationAndPrefixTruncationRapid(t *testing.T) {
	t.Parallel()

	depProto := []byte(`syntax = "proto2";
package dep.v1;
import "google/protobuf/descriptor.proto";
message SubOpt {
  optional string label = 1;
  extensions 100 to 110;
}
extend SubOpt {
  optional string sub_note = 101;
}
message Holder {
  optional string title = 1;
  optional SubOpt sub = 2;
}
message Payload {
  optional string id = 1;
}
extend google.protobuf.MessageOptions {
  optional Holder msg_opt_holder = 50003;
}
`)

	// Full valid declarations from which we draw arbitrary `1..len(tokens)-1` incomplete prefixes `S1[:p]`.
	truncatableMsgDecls := []string{
		"optional .dep.v1.Payload pre_item = 80;",
		"repeated dep.v1.Payload pre_list = 81;",
		"optional group PreGrp = 87 { optional int32 gx = 1; }",
		"map<string, dep.v1.Payload> pre_map = 82;",
		"map<int32, string> pre_smap = 83;",
		"option (dep.v1.msg_opt_holder).sub.(dep.v1.sub_note) = \"ok\";",
		"option (dep.v1.msg_opt_holder) = { title: \"x\" };",
		"option deprecated = true;",
		"reserved 84 to 86;",
		"reserved \"legacy_name\";",
		"extensions 150 to 160;",
		"message Inner {}",
		"enum SubE { Z = 0; }",
		"oneof sub_o { string s = 99; }",
		"extend .dep.v1.SubOpt { optional int32 ext_x = 109; }",
	}

	type msgFollower struct {
		text          string
		syntaxChecks  []string // completed forms used only to ask `syntax.Parse` whether `S1[:p] + "\n  " + check` can be 1 legal statement
		probeDelta    int      // offset inside `text` to probe `Completions` / `Locate`
		sweepFieldTag bool     // sweep every byte offset across `text` for `NextMessageFieldNumber` parity
	}
	followers := []msgFollower{
		{text: "optional string keep = 2;", syntaxChecks: []string{"optional string keep = 2;"}, probeDelta: len("optional string keep = "), sweepFieldTag: true},
		{text: "int32 plain = 2;", syntaxChecks: []string{"int32 plain = 2;"}, probeDelta: len("int32 plain = "), sweepFieldTag: true},
		{text: ".dep.v1.Payload rooted = 2;", syntaxChecks: []string{".dep.v1.Payload rooted = 2;"}, probeDelta: len(".dep.v1.Payload rooted = "), sweepFieldTag: true},
		{text: "dep.v1.Payload qual = 2;", syntaxChecks: []string{"dep.v1.Payload qual = 2;"}, probeDelta: len("dep.v1.Payload qual = "), sweepFieldTag: true},
		{text: "map<string, int32> mp = 2;", syntaxChecks: []string{"map<string, int32> mp = 2;"}, probeDelta: len("map<string, int32> mp = "), sweepFieldTag: true},
		{text: "reserved 2 to 5;", syntaxChecks: []string{"reserved 2 to 5;"}, probeDelta: 2, sweepFieldTag: true},
		{text: "option ", syntaxChecks: []string{"option deprecated = false;"}, probeDelta: len("option "), sweepFieldTag: true},
		{text: "option (dep.v1.msg_opt_holder).title = \"hi\";", syntaxChecks: []string{"option (dep.v1.msg_opt_holder).title = \"hi\";"}, probeDelta: len("option ("), sweepFieldTag: true},
		{text: "int32 next_id = ", syntaxChecks: []string{"int32 next_id = 2;"}, probeDelta: len("int32 next_id = "), sweepFieldTag: true},
		{text: "Pay", syntaxChecks: []string{"Pay;", "Pay x = 2;", "Pay = 2 { optional int32 z = 1; }", "Pay { option deprecated = true; }", "Pay { optional int32 z = 2; }", "Pay { int32 z = 2; }", "Pay { Z = 0; }", "Pay> mp = 2;", "Pay) = true;", "Pay.Payload x = 2;", "Pay = \"x\";"}, probeDelta: len("Pay"), sweepFieldTag: true},
		{text: "rep", syntaxChecks: []string{"rep;", "rep x = 2;", "rep { option deprecated = true; }", "rep { optional int32 z = 2; }", "rep { int32 z = 2; }", "rep { Z = 0; }", "rep> mp = 2;", "rep) = true;", "rep.Payload x = 2;", "rep = \"x\";"}, probeDelta: len("rep"), sweepFieldTag: true},
		{text: "optional ", syntaxChecks: []string{"optional string x = 2;", "optional ;"}, probeDelta: len("optional "), sweepFieldTag: true},
		{text: "string", syntaxChecks: []string{"string x = 2;", "string;", "string, int32> mp = 2;", "string> mp = 2;"}, probeDelta: len("string"), sweepFieldTag: true},
		{text: "oneof choice {\n    string c = \n  }", syntaxChecks: []string{"oneof choice {\n    string c = 2;\n  }"}, probeDelta: len("oneof choice {\n    string c = "), sweepFieldTag: false},
	}

	extractDeclPrefix := func(hdr, vis, decl string, tokCount int) (string, bool) {
		wrapped := fmt.Sprintf("%s%smessage Tmp {\n  %s\n}\n", hdr, vis, decl)
		tree := syntax.Parse([]byte(wrapped), syntax.Options{File: "tmp.proto"})
		base := strings.Index(wrapped, decl)
		endLim := base + len(decl)
		var spans []span.Span
		for tok := range tree.Root().Tokens() {
			if tok.Kind() == token.KindEOF {
				break
			}
			sp := tok.Span()
			if sp.Start >= base && sp.End <= endLim {
				spans = append(spans, sp)
			}
		}
		if len(spans) < 2 {
			return "", false
		}
		k := min(max(1, tokCount), len(spans)-1)
		prefix := wrapped[base:spans[k-1].End]
		// Drop any `{` (so block starters stay unbraced) and any completed tag/range literals
		// so truncated stubs never introduce extra tags or unclosed `{` blocks vs `cleanSrc`.
		if bracePos := strings.Index(prefix, "{"); bracePos >= 0 {
			prefix = strings.TrimRight(prefix[:bracePos], " ")
		}
		if prefix == "" {
			return "", false
		}
		if strings.Contains(prefix, "8") || strings.Contains(prefix, "99") || strings.Contains(prefix, "109") || strings.Contains(prefix, "150") {
			eqPos := strings.Index(prefix, "=")
			if eqPos >= 0 {
				prefix = prefix[:eqPos+1]
			} else if strings.HasPrefix(prefix, "reserved") || strings.HasPrefix(prefix, "extensions") {
				prefix = strings.Fields(prefix)[0]
			}
		}
		return prefix, true
	}

	rapid.Check(t, func(rt *rapid.T) {
		modeIdx := rapid.IntRange(0, 3).Draw(rt, "mode")
		var hdr, vis string
		switch modeIdx {
		case 0:
			hdr = "syntax = \"proto2\";\n"
		case 1:
			hdr = "syntax = \"proto3\";\n"
		case 2:
			hdr = "edition = \"2023\";\n"
		case 3:
			hdr = "edition = \"2024\";\n"
			vis = "export "
		}

		decl := rapid.SampledFrom(truncatableMsgDecls).Draw(rt, "decl")
		switch {
		case modeIdx == 1 && strings.HasPrefix(decl, "extensions"):
			decl = "reserved 84 to 86;"
		case modeIdx == 1 && strings.HasPrefix(decl, "optional"):
			decl = "dep.v1.Payload pre_item = 80;"
		case modeIdx >= 2 && strings.HasPrefix(decl, "optional"):
			decl = "dep.v1.Payload pre_item = 80;"
		case modeIdx >= 2 && decl == "reserved \"legacy_name\";":
			decl = "reserved legacy_name;"
		case modeIdx >= 2 && strings.HasPrefix(decl, "extend "):
			decl = "extend .dep.v1.SubOpt { int32 ext_x = 109; }"
		case modeIdx == 3 && decl == "message Inner {}" && rapid.Bool().Draw(rt, "vis_inner_msg"):
			decl = "export message Inner {}"
		case modeIdx == 3 && decl == "enum SubE { Z = 0; }" && rapid.Bool().Draw(rt, "vis_inner_enum"):
			decl = "local enum SubE { Z = 0; }"
		}
		tokCut := rapid.IntRange(1, 14).Draw(rt, "tok_cut")
		stub, ok := extractDeclPrefix(hdr, vis, decl, tokCut)
		if !ok {
			return
		}

		fol := rapid.SampledFrom(followers).Draw(rt, "follower")
		if modeIdx >= 2 && strings.HasPrefix(fol.text, "optional ") {
			if fol.text == "optional " {
				fol.text = "repeated "
				fol.syntaxChecks = []string{"repeated string x = 2;", "repeated ;"}
				fol.probeDelta = len("repeated ")
			} else {
				fol.text = "string keep = 2;"
				fol.syntaxChecks = []string{"string keep = 2;"}
				fol.probeDelta = len("string keep = ")
			}
		}

		// Ground-truth grammar check: if `stub + "\n  " + chk` parses with ZERO syntax
		// diagnostics in `syntax.Parse` for any valid completion `chk` of `fol.text`, they
		// genuinely form a single valid multi-line statement in Protocol Buffers.
		for _, chk := range fol.syntaxChecks {
			joinedCheck := fmt.Sprintf("%spackage app.v1;\nimport \"dep/opts.proto\";\n%smessage Probe {\n  %s\n  %s\n}\n", hdr, vis, stub, chk)
			checkTree := syntax.Parse([]byte(joinedCheck), syntax.Options{File: "check.proto"})
			if len(checkTree.Diagnostics()) == 0 {
				return
			}
		}

		blankStub := make([]byte, len(stub))
		for i := range stub {
			if stub[i] == '\n' {
				blankStub[i] = '\n'
			} else {
				blankStub[i] = ' '
			}
		}

		buildBuf := func(s string) []byte {
			return []byte(fmt.Sprintf(`%spackage app.v1;
import "dep/opts.proto";
%smessage M {
  int32 a = 1;
  %s
  %s
  string tail_f = 
}
`, hdr, vis, s, fol.text))
		}

		brokenSrc := buildBuf(stub)
		cleanSrc := buildBuf(string(blankStub))
		if len(brokenSrc) != len(cleanSrc) {
			rt.Fatalf("length mismatch %d vs %d", len(brokenSrc), len(cleanSrc))
		}

		mkSnap := func(src []byte) *Snapshot {
			ws, err := New(Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"dep/opts.proto": depProto,
					"app/main.proto": src,
				}),
				Files:                  []string{"app/main.proto"},
				ReadOnlyFiles:          []string{"dep/opts.proto"},
				IncludeStandardImports: true,
			})
			if err != nil {
				rt.Fatalf("New: %v", err)
			}
			return ws.Snapshot()
		}

		sBroken := mkSnap(brokenSrc)
		sClean := mkSnap(cleanSrc)

		folStart := strings.Index(string(cleanSrc), "  "+fol.text+"\n  string tail_f") + 2
		probeOff := folStart + fol.probeDelta
		tailOff := strings.Index(string(cleanSrc), "string tail_f = ") + len("string tail_f = ")

		filterStubType := func(items []CompletionItem) []CompletionItem {
			if !strings.HasSuffix(stub, " Inner") && !strings.HasSuffix(stub, " SubE") && !strings.HasSuffix(stub, " PreGrp") && !strings.HasPrefix(stub, "optional group PreGrp") {
				return items
			}
			out := make([]CompletionItem, 0, len(items))
			for _, it := range items {
				if (strings.HasSuffix(stub, " Inner") && it.Detail == "app.v1.M.Inner") ||
					(strings.HasSuffix(stub, " SubE") && it.Detail == "app.v1.M.SubE") ||
					(strings.Contains(stub, "PreGrp") && it.Detail == "app.v1.M.PreGrp") {
					continue
				}
				out = append(out, it)
			}
			return out
		}

		for _, off := range []int{probeOff, tailOff} {
			rawB, errB := sBroken.Completions("app/main.proto", off)
			itemsC, errC := sClean.Completions("app/main.proto", off)
			itemsB := filterStubType(rawB)
			if errB != nil || errC != nil || len(itemsB) != len(itemsC) {
				rt.Fatalf("stub=%q fol=%q Completions(%d) broken=%d (%+v) vs clean=%d (%+v)\nbroken:\n%s",
					stub, fol.text, off, len(itemsB), itemsB, len(itemsC), itemsC, string(brokenSrc))
			}
			for i := range itemsC {
				if itemsB[i].Label != itemsC[i].Label || itemsB[i].Kind != itemsC[i].Kind ||
					itemsB[i].KeywordRole != itemsC[i].KeywordRole || itemsB[i].ReplaceSpan != itemsC[i].ReplaceSpan {
					rt.Fatalf("stub=%q fol=%q Completions(%d)[%d] broken=%+v vs clean=%+v",
						stub, fol.text, off, i, itemsB[i], itemsC[i])
				}
			}
		}

		if fol.sweepFieldTag {
			for off := folStart; off <= folStart+len(fol.text); off++ {
				tagB, okB := NextMessageFieldNumberInSource("app/main.proto", brokenSrc, off)
				tagC, okC := NextMessageFieldNumberInSource("app/main.proto", cleanSrc, off)
				if okB != okC || tagB != tagC {
					rt.Fatalf("stub=%q fol=%q NextMessageFieldNumberInSource(%d, %q) broken=(%d,%v) vs clean=(%d,%v)\nbroken:\n%s",
						stub, fol.text, off, string(brokenSrc[max(0, off-5):min(len(brokenSrc), off+5)]), tagB, okB, tagC, okC, string(brokenSrc))
				}
			}
		}

		// Verify `Locate` at `folStart+1` never hallucinates a stolen `TargetSymbolDecl` on `brokenSrc` when `cleanSrc` does not.
		if len(fol.text) >= 2 {
			locB, lErrB := sBroken.Locate("app/main.proto", folStart+1)
			locC, lErrC := sClean.Locate("app/main.proto", folStart+1)
			if lErrB != nil || lErrC != nil || (locB.Kind == TargetSymbolDecl) != (locC.Kind == TargetSymbolDecl) {
				rt.Fatalf("stub=%q fol=%q Locate(%d) broken=%+v (%v) vs clean=%+v (%v)\nbroken:\n%s",
					stub, fol.text, folStart+1, locB, lErrB, locC, lErrC, string(brokenSrc))
			}
		}
	})
}
