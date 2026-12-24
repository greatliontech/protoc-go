package workspace

import (
	"errors"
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
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/proto"
	"pgregory.net/rapid"
)

func resolveCursorContainment(tree *syntax.Tree, offset int) cursorContainment {
	return resolveCursorContainmentWithPkg(tree, filePackage(tree), offset)
}

func analyzeCursor(tree *syntax.Tree, offset int) cursorContext {
	return analyzeCursorWithPkg(tree, filePackage(tree), offset)
}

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

	type cursorContainerSpec struct {
		label        string
		kind         cst.NodeKind
		scopeSuffix  string
		openPrefix   string
		closedSuffix string
		allowsNested bool
		allowsOneof  bool
	}

	containerGen := rapid.OneOf(
		rapid.Just(cursorContainerSpec{
			label:        "file",
			kind:         cst.KindFile,
			allowsNested: true,
		}),
		rapid.Just(cursorContainerSpec{
			label:        "message",
			kind:         cst.KindMessageDecl,
			scopeSuffix:  "Box",
			openPrefix:   "message Box {\n  ",
			closedSuffix: "}\n",
			allowsNested: true,
			allowsOneof:  true,
		}),
		rapid.Just(cursorContainerSpec{
			label:        "group",
			kind:         cst.KindGroupDecl,
			scopeSuffix:  "Box.Grp",
			openPrefix:   "message Box {\n  optional group Grp = 1 {\n    ",
			closedSuffix: "  }\n}\n",
			allowsNested: true,
			allowsOneof:  true,
		}),
		rapid.Just(cursorContainerSpec{
			label:        "oneof",
			kind:         cst.KindOneofDecl,
			scopeSuffix:  "Box",
			openPrefix:   "message Box {\n  oneof choice {\n    ",
			closedSuffix: "  }\n}\n",
		}),
		rapid.Just(cursorContainerSpec{
			label:        "extend",
			kind:         cst.KindExtendDecl,
			openPrefix:   "extend Target {\n  ",
			closedSuffix: "}\n",
		}),
		rapid.Just(cursorContainerSpec{
			label:        "enum",
			kind:         cst.KindEnumDecl,
			openPrefix:   "enum Kind {\n  KIND_ZERO = 0;\n  ",
			closedSuffix: "}\n",
		}),
		rapid.Just(cursorContainerSpec{
			label:        "service",
			kind:         cst.KindServiceDecl,
			openPrefix:   "service Api {\n  ",
			closedSuffix: "}\n",
		}),
		rapid.Just(cursorContainerSpec{
			label:        "method",
			kind:         cst.KindMethodDecl,
			openPrefix:   "service Api {\n  rpc Ping(Target) returns (Target) {\n    ",
			closedSuffix: "  }\n}\n",
		}),
	)

	assertCursorAndCompletionInvariants := func(
		rt *rapid.T,
		tree *syntax.Tree,
		snap *Snapshot,
		path string,
		src []byte,
		off int,
	) cursorContext {
		rt.Helper()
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

		items, cErr := snap.Completions(path, off)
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
		return ctx
	}

	// 1. Composable container x stub cursor containment and visibility property.
	rapid.Check(t, func(rt *rapid.T) {
		hdr := rapid.SampledFrom(headers).Draw(rt, "hdr")
		pkg := rapid.SampledFrom(pkgs).Draw(rt, "pkg")
		cont := containerGen.Draw(rt, "container")
		unclosed := rapid.Bool().Draw(rt, "unclosed")
		stub := rapid.SampledFrom(stubs).Draw(rt, "stub")
		extraFracs := rapid.SliceOfN(protogen.FracGen(), 0, 8).Draw(rt, "extra_fracs")

		var b strings.Builder
		b.WriteString(hdr)
		b.WriteString(pkg)
		b.WriteString("message Target {\n  optional int32 id = 1;\n}\n")
		b.WriteString(cont.openPrefix)
		stubIdx := b.Len()
		b.WriteString(stub)
		b.WriteByte('\n')
		if !unclosed {
			b.WriteString(cont.closedSuffix)
		}

		src := []byte(b.String())
		tree := syntax.Parse(src, syntax.Options{File: "rapid.proto"})
		ws, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"rapid.proto": src, "other.proto": []byte("syntax = \"proto3\";\npackage acme.v1;\nmessage Remote {}\n")}),
			Files:                  []string{"rapid.proto", "other.proto"},
			IncludeStandardImports: true,
			AllowUnstable:          true,
		})
		if err != nil {
			rt.Fatalf("New: %v", err)
		}
		snap := ws.Snapshot()

		var offsets []int
		for off := max(0, stubIdx-2); off <= min(len(src), stubIdx+len(stub)+2); off++ {
			offsets = append(offsets, off)
		}
		for _, frac := range extraFracs {
			offsets = append(offsets, protogen.ScaleFrac(frac, len(src)+1))
		}

		atLeast2024 := hdr == "edition = \"2024\";\n" || hdr == "edition = \"2026\";\n"
		hasStubBrace := strings.Contains(stub, "{")
		stubLBrace := -1
		stubRBrace := -1
		if hasStubBrace {
			stubLBrace = stubIdx + strings.Index(stub, "{") + 1
			stubRBrace = stubIdx + strings.LastIndex(stub, "}")
		}
		baseScope := ""
		if pkg != "" {
			baseScope = "acme.v1"
		}
		if cont.scopeSuffix != "" {
			if baseScope != "" {
				baseScope += "." + cont.scopeSuffix
			} else {
				baseScope = cont.scopeSuffix
			}
		}

		for _, off := range offsets {
			ctx := assertCursorAndCompletionInvariants(rt, tree, snap, "rapid.proto", src, off)

			if hasStubBrace && off >= stubLBrace && off <= stubRBrace {
				wantStubKind := cst.KindError
				wantStubScope := baseScope
				switch {
				case strings.Contains(stub, "oneof choice"):
					if cont.allowsOneof {
						wantStubKind = cst.KindOneofDecl
					}
				case strings.Contains(stub, "export message Nested"):
					if atLeast2024 && cont.allowsNested {
						wantStubKind = cst.KindMessageDecl
						if wantStubScope != "" {
							wantStubScope += ".Nested"
						} else {
							wantStubScope = "Nested"
						}
					}
				case strings.Contains(stub, "message Nested"):
					if cont.allowsNested {
						wantStubKind = cst.KindMessageDecl
						if wantStubScope != "" {
							wantStubScope += ".Nested"
						} else {
							wantStubScope = "Nested"
						}
					}
				}
				if ctx.blockKind != wantStubKind {
					rt.Fatalf("inside stub block (%q in container=%s hdr=%q) at off=%d: blockKind=%v, want %v\nsrc:\n%s",
						stub, cont.label, hdr, off, ctx.blockKind, wantStubKind, string(src))
				}
				if string(ctx.lexicalScope) != wantStubScope {
					rt.Fatalf("inside stub block (%q in container=%s hdr=%q) at off=%d: lexicalScope=%q, want %q",
						stub, cont.label, hdr, off, ctx.lexicalScope, wantStubScope)
				}
				wantStubVis := atLeast2024 && (wantStubKind == cst.KindFile || wantStubKind == cst.KindMessageDecl || wantStubKind == cst.KindGroupDecl)
				if ctx.allowsVisibility != wantStubVis {
					rt.Fatalf("allowsVisibility=%v, want %v", ctx.allowsVisibility, wantStubVis)
				}
			} else if off >= stubIdx && off <= stubIdx+len(stub) && !hasStubBrace {
				if ctx.blockKind != cont.kind {
					rt.Fatalf("in container=%s stub=%q at off=%d: blockKind=%v, want %v",
						cont.label, stub, off, ctx.blockKind, cont.kind)
				}
				wantBaseVis := atLeast2024 && (cont.kind == cst.KindFile || cont.kind == cst.KindMessageDecl || cont.kind == cst.KindGroupDecl)
				if ctx.allowsVisibility != wantBaseVis {
					rt.Fatalf("allowsVisibility=%v, want %v", ctx.allowsVisibility, wantBaseVis)
				}
			}
		}
	})

	// 2. Generated multi-fault AST recovery probes via protogen.SpliceDraftFaults.
	draftCfg := protogen.DefaultDraftConfig()
	draftCfg.AST.Path = "rapid_draft.proto"
	draftCfg.AST.AllowStandaloneImports = false
	draftCfg.AST.MaxImports = 0
	draftGen := protogen.SpliceDraftFaults(draftCfg)

	rapid.Check(t, func(rt *rapid.T) {
		df := draftGen.Draw(rt, "draft")
		extraFracs := rapid.SliceOfN(protogen.FracGen(), 0, 8).Draw(rt, "extra_fracs")

		src := []byte(df.BrokenSource)
		tree := syntax.Parse(src, syntax.Options{File: "rapid_draft.proto"})
		ws, err := New(Options{
			Resolver:               source.MustNewMap(map[string][]byte{"rapid_draft.proto": src}),
			Files:                  []string{"rapid_draft.proto"},
			IncludeStandardImports: true,
			AllowUnstable:          true,
		})
		if err != nil {
			rt.Fatalf("New(draft): %v", err)
		}
		snap := ws.Snapshot()

		for _, flt := range df.Faults {
			lo := max(0, flt.ByteOffset-2)
			hi := min(len(src), flt.ByteOffset+len(flt.Snippet)+2)
			for off := lo; off <= hi; off++ {
				assertCursorAndCompletionInvariants(rt, tree, snap, "rapid_draft.proto", src, off)
			}
		}
		for _, frac := range extraFracs {
			assertCursorAndCompletionInvariants(rt, tree, snap, "rapid_draft.proto", src, protogen.ScaleFrac(frac, len(src)+1))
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

	assertCleanCompile := func(tb fatalCheckTB, snap *Snapshot, label string, src []byte) {
		tb.Helper()
		sTest, err := snap.Update("app/main.proto", src)
		if err != nil {
			tb.Fatalf("%s: Update: %v", label, err)
		}
		res, err := sTest.Compile([]string{"app/main.proto"}, CompileOptions{})
		if err != nil {
			tb.Fatalf("%s: Compile error: %v\nsrc:\n%s", label, err, string(src))
		}
		if res.HasErrors() {
			tb.Fatalf("%s: unexpected compile diagnostics: %+v\nsrc:\n%s", label, res.Diagnostics(), string(src))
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
	newAppSnapshot := func(tb fatalCheckTB, src []byte) *Snapshot {
		tb.Helper()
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
				"app/main.proto":          src,
			}),
			Files:                  []string{"app/main.proto"},
			ReadOnlyFiles:          readOnlyDeps,
			IncludeStandardImports: true,
			AllowUnstable:          true,
		})
		if err != nil {
			tb.Fatalf("New: %v", err)
		}
		return ws.Snapshot()
	}

	lexLiveTokens := func(src string) []liveTok {
		lx := token.NewLexer([]byte(src), token.DefaultOptions())
		var toks []liveTok
		for {
			tk := lx.Next()
			if tk.Kind == token.KindEOF {
				break
			}
			toks = append(toks, liveTok{
				kind: tk.Kind,
				text: src[tk.Span.Start:tk.Span.End],
				sp:   tk.Span,
			})
		}
		return toks
	}

	collectCommentInteriors := func(src string) []span.Span {
		var spans []span.Span
		pos := 0
		for _, seg := range protogen.ScanSurface(src) {
			segLen := len(seg.Text)
			if seg.Kind == protogen.SegmentComment {
				if strings.HasPrefix(seg.Text, "/*") && strings.HasSuffix(seg.Text, "*/") && segLen >= 4 {
					cStart := pos + 1
					cEnd := pos + segLen - 1
					if cEnd > cStart {
						spans = append(spans, span.Span{Start: cStart, End: cEnd})
					}
				} else if strings.HasPrefix(seg.Text, "//") && segLen >= 2 {
					spans = append(spans, span.Span{Start: pos + 1, End: pos + segLen})
				}
			}
			pos += segLen
		}
		return spans
	}

	type tokProbeSpec struct {
		idxFrac uint16
		frac    uint16
	}

	applyGapTrivia := func(stage1 string, gapCycle []string, gapOverrides map[int]string, eofTail string) (string, []liveTok) {
		s1Toks := lexLiveTokens(stage1)
		if len(s1Toks) == 0 {
			return stage1 + eofTail, nil
		}
		var buf strings.Builder
		buf.Grow(len(stage1) + 64)
		buf.WriteString(stage1[:s1Toks[0].sp.Start])

		mutToks := make([]liveTok, 0, len(s1Toks))
		inTypeURL := false
		for i, tk := range s1Toks {
			if i > 0 {
				prev := s1Toks[i-1]
				if prev.text == "[" && i+2 < len(s1Toks) && tk.text == "type" {
					inTypeURL = true
				}
				if tk.text == "]" {
					inTypeURL = false
				}
				existingGap := stage1[prev.sp.End:tk.sp.Start]
				extraGap, hasExtra := gapOverrides[i]
				if !hasExtra && len(gapCycle) > 0 {
					extraGap = gapCycle[i%len(gapCycle)]
				}
				keepContiguousURL := inTypeURL && prev.text != "["
				if !keepContiguousURL && extraGap != "" {
					if existingGap == "" && needsSpaceBetween(prev.kind, prev.text, tk.kind, tk.text) {
						buf.WriteByte(' ')
					}
					buf.WriteString(existingGap)
					buf.WriteString(extraGap)
				} else {
					buf.WriteString(existingGap)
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
		buf.WriteString(stage1[s1Toks[len(s1Toks)-1].sp.End:])
		buf.WriteString(eofTail)
		return buf.String(), mutToks
	}

	verifyMetamorphicOracles := func(
		tb fatalCheckTB,
		origSrc string,
		snapOrig *Snapshot,
		wantNextOverride int32,
		mutText string,
		mutToks []liveTok,
		cmtFracs []uint16,
		sugFracs []uint16,
		tokProbes []tokProbeSpec,
		gapFracs []uint16,
		metaFracs []uint16,
	) {
		tb.Helper()
		origToks := lexLiveTokens(origSrc)
		if len(origToks) != len(mutToks) {
			tb.Fatalf("token count drift after trivia perturbation: orig=%d mut=%d\nmut:\n%s",
				len(origToks), len(mutToks), mutText)
		}
		mutSrc := []byte(mutText)
		snap := newAppSnapshot(tb, mutSrc)
		commentInteriorSpans := collectCommentInteriors(mutText)

		// Oracle 1: Trivia-perturbed source must compile cleanly with zero errors.
		assertCleanCompile(tb, snap, "baseline_trivia_mutated", mutSrc)

		// Oracle 2: Offsets strictly inside any comment MUST suppress Completions, NextMessageFieldNumber, and SuggestFieldNumber.
		for ci, csp := range commentInteriorSpans {
			frac := cmtFracs[ci%len(cmtFracs)]
			probe := csp.Start + protogen.ScaleFrac(frac, csp.End-csp.Start+1)
			if items, err := snap.Completions("app/main.proto", probe); err != nil || len(items) != 0 {
				tb.Fatalf("Completions inside comment at %d (%+v) = (%+v, %v), want empty\nsrc:\n%s",
					probe, csp, items, err, mutText)
			}
			if tag, ok, err := snap.NextMessageFieldNumber("app/main.proto", probe); err != nil || ok {
				tb.Fatalf("NextMessageFieldNumber inside comment at %d (%+v) = (%d, %v, %v), want false",
					probe, csp, tag, ok, err)
			}
			if sug, ok, err := snap.SuggestFieldNumber("app/main.proto", probe); err != nil || ok {
				tb.Fatalf("SuggestFieldNumber inside comment at %d (%+v) = (%+v, %v, %v), want false",
					probe, csp, sug, ok, err)
			}
		}

		// Oracle 3: SuggestFieldNumber on any non-comment offset of a valid file MUST NEVER report NeedsQuickFix=true,
		// and applying its renumbering edit MUST compile with zero errors!
		for _, rawFrac := range sugFracs {
			off := protogen.ScaleFrac(rawFrac, len(mutSrc)+1)
			sug, ok, err := snap.SuggestFieldNumber("app/main.proto", off)
			if err != nil {
				tb.Fatalf("SuggestFieldNumber(%d): %v", off, err)
			}
			if !ok {
				continue
			}
			if sug.NeedsQuickFix {
				tb.Fatalf("SuggestFieldNumber(%d) reported NeedsQuickFix=true (%+v) on already-valid file:\n%s",
					off, sug, mutText)
			}
			patched, err := ApplyEdits(mutSrc, []TextEdit{sug.Edit})
			if err != nil {
				tb.Fatalf("ApplyEdits(SuggestFieldNumber %+v): %v", sug, err)
			}
			assertCleanCompile(tb, snap, fmt.Sprintf("suggest_field_number_off_%d", off), patched)
		}

		// Oracle 4: Non-circular CST-ground-truth Completions & ApplyEdits -> Compile round-trip.
		tree := syntax.Parse(mutSrc, syntax.Options{File: "app/main.proto"})
		if len(mutToks) > 0 {
			for _, tp := range tokProbes {
				tk := mutToks[protogen.ScaleFrac(tp.idxFrac, len(mutToks))]
				probeOff := tk.sp.Start + protogen.ScaleFrac(tp.frac, tk.sp.End-tk.sp.Start+1)
				items, err := snap.Completions("app/main.proto", probeOff)
				if err != nil {
					tb.Fatalf("Completions(%d): %v", probeOff, err)
				}
				ctx := analyzeCursor(tree, probeOff)
				for _, it := range items {
					if it.ReplaceSpan.Start < 0 || it.ReplaceSpan.End < it.ReplaceSpan.Start || it.ReplaceSpan.End > len(mutSrc) ||
						probeOff < it.ReplaceSpan.Start || probeOff > it.ReplaceSpan.End {
						tb.Fatalf("invalid ReplaceSpan %+v at off=%d", it.ReplaceSpan, probeOff)
					}
					if (it.Kind == CompletionKeyword) != (it.KeywordRole != KeywordNone) {
						tb.Fatalf("KeywordRole invariant violated on %+v", it)
					}
					if ctx.hasActiveTok && ctx.activeTok.Kind() == token.KindIdent &&
						(it.ReplaceSpan.Start > ctx.activeTok.Span().Start || it.ReplaceSpan.End < ctx.activeTok.Span().End) {
						tb.Fatalf("truncated active-ident ReplaceSpan %+v for activeTok=%q (%+v) at off=%d item=%+v\nsrc:\n%s",
							it.ReplaceSpan, ctx.activeTok.Text(), ctx.activeTok.Span(), probeOff, it, mutText)
					}
				}

				if cstTok, hasCSTTok := cursorTokenAt(tree.Root(), probeOff); hasCSTTok {
					cstKind := cstTok.Kind()
					cstText := cstTok.Text()
					cstSpan := cstTok.Span()
					verifyGroundTruthRoundTrip := func(slotKind string, pred func(CompletionItem) bool) {
						tb.Helper()
						idx := slices.IndexFunc(items, func(it CompletionItem) bool {
							return it.ImportPath == "" && pred(it)
						})
						if idx < 0 {
							tb.Fatalf("%s at off=%d (tok=%q %+v): missing ground-truth candidate in %+v\nsrc:\n%s",
								slotKind, probeOff, cstText, cstSpan, items, mutText)
						}
						chosen := items[idx]
						patched, aErr := ApplyEdits(mutSrc, []TextEdit{{Span: chosen.ReplaceSpan, NewText: chosen.InsertText}})
						if aErr != nil {
							tb.Fatalf("%s ApplyEdits(%+v) error: %v", slotKind, chosen, aErr)
						}
						assertCleanCompile(tb, snap, fmt.Sprintf("%s_%s_at_%d", slotKind, chosen.Label, probeOff), patched)
					}

					for anc := range tokAncestorChain(cstTok) {
						switch anc.Kind() {
						case cst.KindTypeRef:
							trView, _ := syntax.CastTypeRef(anc)
							wantType := trView.Text()
							if wantType != "group" {
								verifyGroundTruthRoundTrip("TypeRef", func(it CompletionItem) bool {
									return it.InsertText == wantType || "."+it.InsertText == wantType
								})
							}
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

				for _, it := range items {
					if it.ImportPath == "" && it.Label == tk.text &&
						(it.Kind == CompletionEnumValue || it.KeywordRole == KeywordBoolLiteral || it.KeywordRole == KeywordStreamModifier) {
						patched, aErr := ApplyEdits(mutSrc, []TextEdit{{Span: it.ReplaceSpan, NewText: it.InsertText}})
						if aErr != nil {
							tb.Fatalf("ApplyEdits(%+v) error: %v", it, aErr)
						}
						assertCleanCompile(tb, snap, fmt.Sprintf("value_or_kw_%s_at_%d", it.Label, probeOff), patched)
					}
				}

				// Oracle 5: Truncated prefix at `probeOff` (`mutSrc[:probeOff]`) never panics or violates ReplaceSpan bounds.
				truncSrc := mutSrc[:probeOff]
				sTrunc, uErr := snap.Update("app/main.proto", truncSrc)
				if uErr != nil {
					tb.Fatalf("Update(trunc): %v", uErr)
				}
				tItems, cErr := sTrunc.Completions("app/main.proto", len(truncSrc))
				if cErr != nil {
					tb.Fatalf("Completions(trunc %d): %v", probeOff, cErr)
				}
				for _, it := range tItems {
					if it.ReplaceSpan.Start < 0 || it.ReplaceSpan.End < it.ReplaceSpan.Start || it.ReplaceSpan.End > len(truncSrc) ||
						len(truncSrc) < it.ReplaceSpan.Start || len(truncSrc) > it.ReplaceSpan.End {
						tb.Fatalf("trunc invalid ReplaceSpan %+v at len=%d", it.ReplaceSpan, len(truncSrc))
					}
				}
			}
		}

		// Oracle 4b: Whole-node non-comment span sweep across KindTypeRef, KindOptionNamePart, KindMessageFieldName, and KindSignedNumber.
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
		for si, so := range spanOracles {
			frac := gapFracs[si%len(gapFracs)]
			gapOff := so.sp.Start + protogen.ScaleFrac(frac, so.sp.End-so.sp.Start+1)
			if isInsideMutatedComment(gapOff) {
				continue
			}
			gItems, gErr := snap.Completions("app/main.proto", gapOff)
			if gErr != nil {
				tb.Fatalf("%s Completions(%d): %v", so.kind, gapOff, gErr)
			}
			gIdx := slices.IndexFunc(gItems, func(it CompletionItem) bool {
				return it.ImportPath == "" && so.match(it)
			})
			if gIdx < 0 {
				tb.Fatalf("%s at off=%d (%+v): missing ground-truth candidate in %+v\nsrc:\n%s",
					so.kind, gapOff, so.sp, gItems, mutText)
			}
			chosen := gItems[gIdx]
			patched, aErr := ApplyEdits(mutSrc, []TextEdit{{Span: chosen.ReplaceSpan, NewText: chosen.InsertText}})
			if aErr != nil {
				tb.Fatalf("%s ApplyEdits(%+v): %v", so.kind, chosen, aErr)
			}
			assertCleanCompile(tb, snap, fmt.Sprintf("%s_%s_at_%d", so.kind, chosen.Label, gapOff), patched)
		}

		// Oracle 6: Metamorphic `Locate` & `Hover` invariance across `origToks[k] <-> mutToks[k]`.
		if len(origToks) > 0 {
			for _, rawFrac := range metaFracs {
				k := protogen.ScaleFrac(rawFrac, len(origToks))
				if origToks[k].kind != token.KindIdent {
					continue
				}
				origLoc, err := snapOrig.Locate("app/main.proto", origToks[k].sp.Start)
				if err != nil {
					tb.Fatalf("orig Locate(%d): %v", origToks[k].sp.Start, err)
				}
				mutLoc, err := snap.Locate("app/main.proto", mutToks[k].sp.Start)
				if err != nil {
					tb.Fatalf("mut Locate(%d): %v", mutToks[k].sp.Start, err)
				}
				if origLoc.Kind != mutLoc.Kind || origLoc.EnclosingScope != mutLoc.EnclosingScope {
					tb.Fatalf("Locate metamorphic drift on %q: orig=(%v, %s) mut=(%v, %s)",
						origToks[k].text, origLoc.Kind, origLoc.EnclosingScope, mutLoc.Kind, mutLoc.EnclosingScope)
				}
				if (origLoc.Symbol == nil) != (mutLoc.Symbol == nil) ||
					(origLoc.Symbol != nil && (origLoc.Symbol.FullName != mutLoc.Symbol.FullName || origLoc.Symbol.Kind != mutLoc.Symbol.Kind || origLoc.Symbol.File != mutLoc.Symbol.File)) {
					tb.Fatalf("Locate Symbol metamorphic drift on %q: orig=%+v mut=%+v", origToks[k].text, origLoc.Symbol, mutLoc.Symbol)
				}

				origHov, err := snapOrig.Hover("app/main.proto", origToks[k].sp.Start)
				if err != nil {
					tb.Fatalf("orig Hover(%d): %v", origToks[k].sp.Start, err)
				}
				mutHov, err := snap.Hover("app/main.proto", mutToks[k].sp.Start)
				if err != nil {
					tb.Fatalf("mut Hover(%d): %v", mutToks[k].sp.Start, err)
				}
				if (origHov == nil) != (mutHov == nil) {
					tb.Fatalf("Hover nil drift on %q: orig=%+v mut=%+v", origToks[k].text, origHov, mutHov)
				}
				if origHov != nil {
					origFeatMD := formatHoverFeaturesMarkdown(origHov.Features, origHov.Kind, origHov.Descriptor)
					mutFeatMD := formatHoverFeaturesMarkdown(mutHov.Features, mutHov.Kind, mutHov.Descriptor)
					if origHov.FullName != mutHov.FullName || origHov.Kind != mutHov.Kind ||
						origHov.Signature != mutHov.Signature || origHov.WireInfo != mutHov.WireInfo ||
						!proto.Equal(origHov.Features, mutHov.Features) || origFeatMD != mutFeatMD {
						tb.Fatalf("Hover metadata drift on %q:\norig=%+v\nmut=%+v", origToks[k].text, origHov, mutHov)
					}
					if md := mutHov.Markdown(); md == "" || !strings.Contains(md, mutHov.Signature) {
						tb.Fatalf("Hover Markdown missing signature %q: %q", mutHov.Signature, md)
					}
				}
			}
		}

		// Oracle 7: NextMessageFieldNumber invariance + unimported completion + PlanImportEdit AND SuggestedImports + PlanImportEdit -> Compile!
		origTree := syntax.Parse([]byte(origSrc), syntax.Options{File: "app/main.proto"})
		wantNext := wantNextOverride
		if wantNext == 0 {
			for ch := range origTree.Root().ChildNodes() {
				if ch.Kind() == cst.KindMessageDecl {
					if rbOrig, okRB := findLastChildSymbol(ch, "}"); okRB {
						origTag, okOrig, oErr := snapOrig.NextMessageFieldNumber("app/main.proto", rbOrig.Span().Start)
						if oErr != nil || !okOrig {
							tb.Fatalf("orig NextMessageFieldNumber = (%d, %v, %v)", origTag, okOrig, oErr)
						}
						wantNext = origTag
					}
					break
				}
			}
		}
		for ch := range tree.Root().ChildNodes() {
			if ch.Kind() != cst.KindMessageDecl {
				continue
			}
			rb, hasRB := findLastChildSymbol(ch, "}")
			if !hasRB {
				continue
			}
			insAt := rb.Span().Start
			nextTag, okTag, tErr := snap.NextMessageFieldNumber("app/main.proto", insAt)
			if tErr != nil || !okTag || nextTag != wantNext {
				tb.Fatalf("NextMessageFieldNumber at message close = (%d, %v, %v), want (%d, true, nil)",
					nextTag, okTag, tErr, wantNext)
			}

			stubOpt := "  option (extra.v1.extra_msg"
			optBuf := slices.Concat(mutSrc[:insAt], []byte("\n"+stubOpt+" = \"ok\";\n"), mutSrc[insAt:])
			optCursor := insAt + 1 + len(stubOpt)
			sOpt, err := snap.Update("app/main.proto", optBuf)
			if err != nil {
				tb.Fatalf("Update(optBuf): %v", err)
			}
			optItems, err := sOpt.Completions("app/main.proto", optCursor)
			if err != nil {
				tb.Fatalf("Completions(optBuf): %v", err)
			}
			extraOptIdx := slices.IndexFunc(optItems, func(it CompletionItem) bool { return it.Label == "(extra.v1.extra_msg_note)" })
			if extraOptIdx < 0 || optItems[extraOptIdx].ImportPath != "dep/extra.proto" {
				tb.Fatalf("missing unimported (extra.v1.extra_msg_note) completion: %+v", optItems)
			}
			extraOptItem := optItems[extraOptIdx]
			impEdit, already, okImp, err := sOpt.PlanImportEdit("app/main.proto", extraOptItem.ImportPath)
			if err != nil || !okImp || already {
				tb.Fatalf("PlanImportEdit(%q) = (%+v, %v, %v, %v)", extraOptItem.ImportPath, impEdit, already, okImp, err)
			}
			patchedOpt, err := ApplyEdits(optBuf, []TextEdit{
				impEdit,
				{Span: extraOptItem.ReplaceSpan, NewText: extraOptItem.InsertText},
			})
			if err != nil {
				tb.Fatalf("ApplyEdits(unimported option + import): %v", err)
			}
			assertCleanCompile(tb, snap, "unimported_option_plus_plan_import_edit", patchedOpt)

			fullUnimpOpt := "\n  option (extra.v1.extra_msg_note) = \"ok\";\n"
			unimpBuf := slices.Concat(mutSrc[:insAt], []byte(fullUnimpOpt), mutSrc[insAt:])
			openParenOff := insAt + strings.Index(fullUnimpOpt, "(")
			sUnimp, err := snap.Update("app/main.proto", unimpBuf)
			if err != nil {
				tb.Fatalf("Update(unimpBuf): %v", err)
			}
			sugImps, err := sUnimp.SuggestedImports("app/main.proto", openParenOff)
			if err != nil || !slices.Contains(sugImps, "dep/extra.proto") {
				tb.Fatalf("SuggestedImports at '(' = (%v, %v), want dep/extra.proto", sugImps, err)
			}
			impEdit2, already2, okImp2, err := sUnimp.PlanImportEdit("app/main.proto", "dep/extra.proto")
			if err != nil || !okImp2 || already2 {
				tb.Fatalf("PlanImportEdit(SuggestedImports) = (%+v, %v, %v, %v)", impEdit2, already2, okImp2, err)
			}
			patchedSuggested, err := ApplyEdits(unimpBuf, []TextEdit{impEdit2})
			if err != nil {
				tb.Fatalf("ApplyEdits(SuggestedImports): %v", err)
			}
			assertCleanCompile(tb, snap, "suggested_imports_plus_plan_import_edit", patchedSuggested)
			break
		}
	}

	origSnaps := make(map[string]*Snapshot, len(templates))
	for _, tmpl := range templates {
		origSnaps[tmpl.name] = newAppSnapshot(t, []byte(tmpl.src))
	}

	// 1. Deterministic Any-URL & multi-edition template pass exercising inter-token
	// comment injection around `[type.googleapis.com/dep.v1.Payload]` brackets,
	// parenthesized custom options, negative enum values, and keyword packages.
	detCycle := []string{
		"",
		" /* option string fake = 1; */ ",
		"",
		"\r\n  ",
		" // line comment option map<string, int32> fake = 2;\n  ",
	}
	detTokProbes := make([]tokProbeSpec, 16)
	detMetaFracs := make([]uint16, 16)
	for i := range 16 {
		detTokProbes[i] = tokProbeSpec{idxFrac: uint16((i * 4099) & 0xffff), frac: uint16((i * 16417) & 0xffff)}
		detMetaFracs[i] = uint16((i * 5113) & 0xffff)
	}
	for _, tmpl := range templates {
		mutText, mutToks := applyGapTrivia(tmpl.src, detCycle, nil, "\n// trailing eof comment option message = 1;\n")
		verifyMetamorphicOracles(
			t,
			tmpl.src,
			origSnaps[tmpl.name],
			tmpl.wantNext,
			mutText,
			mutToks,
			[]uint16{0, 32768, 65535},
			[]uint16{0, 8192, 32768, 65535},
			detTokProbes,
			[]uint16{0, 32768, 65535},
			detMetaFracs,
		)
	}

	// 2. Composable shrink-monotonic rapid property over generated FileASTGen
	// schemas (index 0) and Any-URL / custom-option templates (index 1), using
	// protogen.PerturbTrivia + pre-drawn SliceOfN/MapOfN trivia slots with empty
	// default at index 0.
	astCfg := protogen.DefaultASTConfig()
	astCfg.Path = "app/main.proto"
	astCfg.AllowStandaloneImports = false
	astCfg.MaxImports = 0
	astCfg.MinMessages = 1
	astCfg.MaxMessages = 2
	astCfg.IncludeComments = true
	astFileGen := protogen.FileASTGen(astCfg)

	type triviaTargetDoc struct {
		name     string
		src      string
		wantNext int32
	}
	docGen := rapid.OneOf(
		rapid.Custom(func(rt *rapid.T) triviaTargetDoc {
			gf := astFileGen.Draw(rt, "ast_file")
			return triviaTargetDoc{src: gf.Source}
		}),
		rapid.Custom(func(rt *rapid.T) triviaTargetDoc {
			tmpl := rapid.SampledFrom(templates).Draw(rt, "tmpl")
			return triviaTargetDoc{
				name:     tmpl.name,
				src:      tmpl.src,
				wantNext: tmpl.wantNext,
			}
		}),
	)

	gapSlotGen := rapid.OneOf(
		rapid.Just(""),
		rapid.SampledFrom(triviaChoices),
	)
	eofTailGen := rapid.OneOf(
		rapid.Just(""),
		rapid.Just("\n// trailing eof comment option message = 1;\n"),
	)
	tokProbeGen := rapid.Custom(func(rt *rapid.T) tokProbeSpec {
		return tokProbeSpec{
			idxFrac: protogen.FracGen().Draw(rt, "tok_idx_frac"),
			frac:    protogen.FracGen().Draw(rt, "tok_frac"),
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		doc := docGen.Draw(rt, "doc")
		stage1 := protogen.PerturbTrivia(rt, doc.src, protogen.DefaultTriviaOptions())
		gapCycle := rapid.SliceOfN(gapSlotGen, 0, 16).Draw(rt, "gap_cycle")
		gapOverrides := rapid.MapOfN(rapid.IntRange(1, 512), gapSlotGen, 0, 8).Draw(rt, "gap_overrides")
		eofTail := eofTailGen.Draw(rt, "eof_tail")
		cmtFracs := rapid.SliceOfN(protogen.FracGen(), 1, 6).Draw(rt, "cmt_fracs")
		sugFracs := rapid.SliceOfN(protogen.FracGen(), 1, 8).Draw(rt, "sug_fracs")
		tokProbes := rapid.SliceOfN(tokProbeGen, 1, 12).Draw(rt, "tok_probes")
		gapFracs := rapid.SliceOfN(protogen.FracGen(), 1, 6).Draw(rt, "gap_fracs")
		metaFracs := rapid.SliceOfN(protogen.FracGen(), 1, 10).Draw(rt, "meta_fracs")

		snapOrig := origSnaps[doc.name]
		if snapOrig == nil {
			snapOrig = newAppSnapshot(rt, []byte(doc.src))
		}
		mutText, mutToks := applyGapTrivia(stage1, gapCycle, gapOverrides, eofTail)
		verifyMetamorphicOracles(
			rt,
			doc.src,
			snapOrig,
			doc.wantNext,
			mutText,
			mutToks,
			cmtFracs,
			sugFracs,
			tokProbes,
			gapFracs,
			metaFracs,
		)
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
	if _, renErr := snapRecRes.Rename("app/main.proto", barOff, "foo"); !errors.Is(renErr, ErrRenameConflict) {
		t.Fatalf("Rename(bar -> reserved foo) inside recovered Inner err = %v, want ErrRenameConflict", renErr)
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
	if _, badGrpErr := snapRecGrp.Rename("app/main.proto", myGrpOff, "lowercase_group"); !errors.Is(badGrpErr, ErrInvalidName) {
		t.Fatalf("Rename(MyGroup -> lowercase_group) inside recovered block err = %v, want ErrInvalidName", badGrpErr)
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
		if _, renErr := snapBlankRes.Rename("app/main.proto", barBlankOff, "foo"); !errors.Is(renErr, ErrRenameConflict) {
			t.Fatalf("Rename(bar -> blanked reserved foo) err = %v, want ErrRenameConflict", renErr)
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
		if _, err := sConcatRen.Rename("app/main.proto", bazOff, "foobar"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(baz -> concatenated reserved \"foo\" \"bar\") err = %v, want ErrRenameConflict", err)
		}
		if _, err := sConcatRen.Rename("app/main.proto", bazOff, "foo"); err != nil {
			t.Fatalf("Rename(baz -> non-reserved prefix \"foo\" of \"foo\" \"bar\") failed unexpectedly: %v", err)
		}

		unmatDepSrc := "syntax = \"proto2\";\npackage app.v1;\nmessage OuterDep {\n  optional string draft\n  message DepInner {\n    option deprecated = true;\n    optional string old_f = 1 [deprecated = true];\n  }\n}\nenum UnmatDepMsg { Z = 0; }\nmessage UnmatDepMsg {\n  option deprecated = true;\n  optional string unmat_old_f = 1 [deprecated = true];\n}\nextend Missing {\n  optional string old_ext = 1 [deprecated = true];\n}\n"
		_, sUnmatDep := newSnap(unmatDepSrc)
		for _, targetStr := range []string{"DepInner", "old_f"} {
			hOff := strings.Index(unmatDepSrc, targetStr) + 2
			hov, hErr := sUnmatDep.Hover("app/main.proto", hOff)
			if hErr != nil || hov == nil || hov.Descriptor == nil || !hov.Deprecated {
				t.Fatalf("Hover(recovered %q) = (%+v, %v), want materialized Descriptor!=nil Deprecated=true", targetStr, hov, hErr)
			}
		}
		for _, targetStr := range []string{"message UnmatDepMsg", "unmat_old_f", "old_ext"} {
			hOff := strings.Index(unmatDepSrc, targetStr) + 2
			if strings.HasPrefix(targetStr, "message ") {
				hOff = strings.Index(unmatDepSrc, targetStr) + len("message ") + 2
			}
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

		// Multi-line block comment `/*\n*/` (and `\v`/`\f` trivia) separating an unterminated
		// `option features.default_symbol_visibility = LOCAL_ALL`, `package`, or `import` header
		// from a following block declaration must preserve the header in single-tree CST recovery
		// rather than dropping it.
		for _, sep := range []string{"/*\n*/", "\v/*\n*/", "\f\n"} {
			localVisBlkSrc := []byte("edition = \"2024\";\npackage acme;\noption features.default_symbol_visibility = LOCAL_ALL" + sep + "message Secret {}\n")
			unsemiPkgBlkSrc := []byte("edition = \"2024\";\npackage acme" + sep + "export message PublicMsg {}\n")
			callerBlkSrc := []byte("edition = \"2024\";\npackage caller;\nmessage Box {\n  acme.Sec\n  acme.Secret s = 1;\n  acme.PublicMsg p = 2;\n}\n")
			importedCallerBlkSrc := []byte("edition = \"2024\";\npackage caller;\nimport \"acme/secret.proto\";\nimport \"acme/public.proto\"" + sep + "export message ImpBox {\n  acme.PublicMsg p = 1;\n  acme.Sec\n}\n")
			wsBlkVis, bErr := New(Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"acme/secret.proto":     localVisBlkSrc,
					"acme/public.proto":     unsemiPkgBlkSrc,
					"caller/app.proto":      callerBlkSrc,
					"caller/imported.proto": importedCallerBlkSrc,
				}),
				Files: []string{"acme/secret.proto", "acme/public.proto", "caller/app.proto", "caller/imported.proto"},
			})
			if bErr != nil {
				t.Fatal(bErr)
			}
			snapBlkVis := wsBlkVis.Snapshot()
			secOff := strings.Index(string(callerBlkSrc), "acme.Sec\n") + len("acme.Sec")
			blkCompItems, cErr := snapBlkVis.Completions("caller/app.proto", secOff)
			if cErr != nil {
				t.Fatal(cErr)
			}
			for _, it := range blkCompItems {
				if strings.Contains(it.Label, "Secret") {
					t.Fatalf("Completions leaked LOCAL_ALL Secret across %q separator: %+v", sep, it)
				}
			}
			secRefOff := strings.Index(string(callerBlkSrc), "acme.Secret") + len("acme.Sec")
			if sug, sErr := snapBlkVis.SuggestedImports("caller/app.proto", secRefOff); sErr != nil || len(sug) != 0 {
				t.Fatalf("SuggestedImports leaked LOCAL_ALL Secret across %q separator: (%v, %v)", sep, sug, sErr)
			}
			pubOff := strings.Index(string(callerBlkSrc), "acme.PublicMsg") + len("acme.Pub")
			pubSug, pErr := snapBlkVis.SuggestedImports("caller/app.proto", pubOff)
			if pErr != nil || !slices.Equal(pubSug, []string{"acme/public.proto"}) {
				t.Fatalf("SuggestedImports lost unsemicoloned package acme across %q separator: (%v, %v)", sep, pubSug, pErr)
			}
			impSecOff := strings.Index(string(importedCallerBlkSrc), "acme.Sec\n") + len("acme.Sec")
			impCompItems, icErr := snapBlkVis.Completions("caller/imported.proto", impSecOff)
			if icErr != nil {
				t.Fatal(icErr)
			}
			for _, it := range impCompItems {
				if strings.Contains(it.Label, "Secret") {
					t.Fatalf("imported Completions leaked LOCAL_ALL Secret across %q separator in single-tree CST recovery: %+v", sep, it)
				}
			}
			impPubOff := strings.Index(string(importedCallerBlkSrc), "acme.PublicMsg") + len("acme.Pub")
			impHov, hErr := snapBlkVis.Hover("caller/imported.proto", impPubOff)
			if hErr != nil || impHov == nil || impHov.Descriptor == nil || impHov.Descriptor.FullName() != "acme.PublicMsg" {
				t.Fatalf("Hover(acme.PublicMsg across %q separator in single-tree CST recovery) = (%+v, %v), want descriptor acme.PublicMsg", sep, impHov, hErr)
			}
			impDefs, dErr := snapBlkVis.Definition("caller/imported.proto", impPubOff)
			if dErr != nil || len(impDefs) != 1 || impDefs[0].File != "acme/public.proto" {
				t.Fatalf("Definition(acme.PublicMsg across %q separator in single-tree CST recovery) = (%+v, %v), want acme/public.proto", sep, impDefs, dErr)
			}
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
		if _, err := sNested.Rename("app/main.proto", innerDurNameOff, "inner_taken"); !errors.Is(err, ErrRenameConflict) {
			t.Fatalf("Rename(2-level blanked inner_dur -> reserved inner_taken) err = %v, want ErrRenameConflict", err)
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
		{text: "optional ", syntaxChecks: []string{"optional string x = 2;", "optional ;", "optional ) = true;", "optional = \"x\";"}, probeDelta: len("optional "), sweepFieldTag: true},
		{text: "string", syntaxChecks: []string{"string x = 2;", "string;", "string, int32> mp = 2;", "string> mp = 2;", "string) = true;", "string = \"x\";"}, probeDelta: len("string"), sweepFieldTag: true},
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

	proto3Decls := make([]string, 0, len(truncatableMsgDecls))
	ed2023Decls := make([]string, 0, len(truncatableMsgDecls))
	ed2024Decls := make([]string, 0, len(truncatableMsgDecls)+2)
	for _, d := range truncatableMsgDecls {
		switch {
		case strings.HasPrefix(d, "extensions"):
			proto3Decls = append(proto3Decls, "reserved 84 to 86;")
			ed2023Decls = append(ed2023Decls, d)
			ed2024Decls = append(ed2024Decls, d)
		case strings.HasPrefix(d, "optional"):
			proto3Decls = append(proto3Decls, "dep.v1.Payload pre_item = 80;")
			ed2023Decls = append(ed2023Decls, "dep.v1.Payload pre_item = 80;")
			ed2024Decls = append(ed2024Decls, "dep.v1.Payload pre_item = 80;")
		case d == "reserved \"legacy_name\";":
			proto3Decls = append(proto3Decls, d)
			ed2023Decls = append(ed2023Decls, "reserved legacy_name;")
			ed2024Decls = append(ed2024Decls, "reserved legacy_name;")
		case strings.HasPrefix(d, "extend "):
			proto3Decls = append(proto3Decls, d)
			ed2023Decls = append(ed2023Decls, "extend .dep.v1.SubOpt { int32 ext_x = 109; }")
			ed2024Decls = append(ed2024Decls, "extend .dep.v1.SubOpt { int32 ext_x = 109; }")
		default:
			proto3Decls = append(proto3Decls, d)
			ed2023Decls = append(ed2023Decls, d)
			ed2024Decls = append(ed2024Decls, d)
		}
	}
	ed2024Decls = append(ed2024Decls,
		"export message Inner {}",
		"local enum SubE { Z = 0; }",
	)

	editionsFollowers := make([]msgFollower, 0, len(followers))
	for _, f := range followers {
		if strings.HasPrefix(f.text, "optional ") {
			if f.text == "optional " {
				editionsFollowers = append(editionsFollowers, msgFollower{
					text:          "repeated ",
					syntaxChecks:  []string{"repeated string x = 2;", "repeated ;"},
					probeDelta:    len("repeated "),
					sweepFieldTag: f.sweepFieldTag,
				})
			} else {
				editionsFollowers = append(editionsFollowers, msgFollower{
					text:          "string keep = 2;",
					syntaxChecks:  []string{"string keep = 2;"},
					probeDelta:    len("string keep = "),
					sweepFieldTag: f.sweepFieldTag,
				})
			}
		} else {
			editionsFollowers = append(editionsFollowers, f)
		}
	}

	type truncScenario struct {
		hdr  string
		vis  string
		decl string
		fol  msgFollower
	}
	makeTruncScenarioGen := func(hdr, vis string, declPool []string, folPool []msgFollower) *rapid.Generator[truncScenario] {
		return rapid.Custom(func(rt *rapid.T) truncScenario {
			return truncScenario{
				hdr:  hdr,
				vis:  vis,
				decl: rapid.SampledFrom(declPool).Draw(rt, "decl"),
				fol:  rapid.SampledFrom(folPool).Draw(rt, "follower"),
			}
		})
	}
	scenarioGen := rapid.OneOf(
		makeTruncScenarioGen("syntax = \"proto3\";\n", "", proto3Decls, followers),
		makeTruncScenarioGen("syntax = \"proto2\";\n", "", truncatableMsgDecls, followers),
		makeTruncScenarioGen("edition = \"2023\";\n", "", ed2023Decls, editionsFollowers),
		makeTruncScenarioGen("edition = \"2024\";\n", "export ", ed2024Decls, editionsFollowers),
	)

	rapid.Check(t, func(rt *rapid.T) {
		sc := scenarioGen.Draw(rt, "scenario")
		tokCut := rapid.IntRange(1, 14).Draw(rt, "tok_cut")
		hdr := sc.hdr
		vis := sc.vis
		fol := sc.fol
		stub, ok := extractDeclPrefix(hdr, vis, sc.decl, tokCut)
		if !ok {
			return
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
			rt.Helper()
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

func TestOuterDelimScannerEnclosingBracesTerminateInnerUnclosedDelimiters(t *testing.T) {
	t.Parallel()

	depOptsSrc := []byte(`edition = "2024";
package dep.v1;
import "google/protobuf/descriptor.proto";

export message SubOpt {
  int32 count = 1;
}

export message BoxOpt {
  SubOpt sub = 1;
  repeated int32 items = 2;
  extensions 100 to 199;
}

extend BoxOpt {
  string ext_foo = 100;
}

extend google.protobuf.FieldOptions {
  BoxOpt box = 50001;
}

extend google.protobuf.MessageOptions {
  BoxOpt msg_box = 50002;
}

extend google.protobuf.FileOptions {
  string file_tag = 50003;
}

extend google.protobuf.EnumValueOptions {
  BoxOpt ev_box = 50004;
}

extend google.protobuf.ExtensionRangeOptions {
  BoxOpt ext_range_box = 50005;
}
`)

	newSnap := func(mainSrc string) *Snapshot {
		t.Helper()
		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dep/opts.proto": depOptsSrc,
				"app/main.proto": []byte(mainSrc),
			}),
			Files:                  []string{"app/main.proto"},
			ReadOnlyFiles:          []string{"dep/opts.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return ws.Snapshot()
	}

	// 1. Compact field option with unclosed `<` or `[` inside closed `{ ... }`:
	//    blank line below must offer NextMessageFieldNumberInSource == 2 and field-slot completions.
	for _, innerAgg := range []string{
		"{ sub: < count: 1 }",
		"{ [dep.v1.ext_foo }",
		"{ items: [1, 2 }",
	} {
		src := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [(dep.v1.box) = %s];\n  \n}\n", innerAgg)
		blankOff := strings.Index(src, ";\n  ") + len(";\n  ")
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), blankOff); !ok || tag != 2 {
			t.Fatalf("NextMessageFieldNumberInSource on blank line after %s = (%d, %v), want (2, true)", innerAgg, tag, ok)
		}
		items, err := newSnap(src).Completions("app/main.proto", blankOff)
		if err != nil || !slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
			t.Fatalf("Completions on blank line after %s = (%+v, %v), want message field type completions", innerAgg, items, err)
		}
	}

	// 2. Option declaration `option (...) = { sub: < count: 1 }; |`: Completions right after `;` must recover.
	for _, innerAgg := range []string{
		"{ sub: < count: 1 }",
		"{ [dep.v1.ext_foo }",
	} {
		src := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  option (dep.v1.msg_box) = %s; \n}\n", innerAgg)
		afterSemiOff := strings.Index(src, "; ") + len("; ")
		items, err := newSnap(src).Completions("app/main.proto", afterSemiOff)
		if err != nil || !slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "string" }) {
			t.Fatalf("Completions after `option (...) = %s; |` = (%+v, %v), want message body completions", innerAgg, items, err)
		}
	}

	// 3. Unsemicoloned `option (box) = { [dep.v1.ext_foo }` (and `{ (foo }` and `[(foo]`):
	//    next line and blank line below must NOT glue onto the closed `{ ... }` or `[...]`,
	//    whereas genuinely unclosed `(` and `[` DO continue onto the next line.
	for _, prevLine := range []string{
		"option (dep.v1.msg_box) = { [dep.v1.ext_foo }",
		"option (dep.v1.msg_box) = { (foo }",
		"string id = 1 [(foo]",
	} {
		src := fmt.Sprintf("syntax = \"proto2\";\npackage app.v1;\nimport \"dep/opts.proto\";\nmessage M {\n  %s\n  \n  optional \n}\n", prevLine)
		blankLineOff := strings.Index(src, prevLine+"\n  ") + len(prevLine+"\n  ")
		optKwEnd := strings.Index(src, "optional ") + len("optional")
		afterOptSpace := optKwEnd + 1
		snap := newSnap(src)
		blankItems, err := snap.Completions("app/main.proto", blankLineOff)
		if err != nil || !slices.ContainsFunc(blankItems, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "optional" }) {
			t.Fatalf("Completions(`%s\\n  |`) = (%+v, %v), want message-body keyword 'optional'", prevLine, blankItems, err)
		}
		kwItems, err := snap.Completions("app/main.proto", optKwEnd)
		if err != nil || !slices.ContainsFunc(kwItems, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "optional" }) {
			t.Fatalf("Completions(`%s\\n  optional|`) = (%+v, %v), want keyword 'optional'", prevLine, kwItems, err)
		}
		typeItems, err := snap.Completions("app/main.proto", afterOptSpace)
		if err != nil || !slices.ContainsFunc(typeItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
			t.Fatalf("Completions(`%s\\n  optional |`) = (%+v, %v), want field type completions", prevLine, typeItems, err)
		}
	}

	fileUnclosedParen := "edition = \"2024\";\npackage app.v1;\noption (dep\n  mes\n"
	if items, err := newSnap(fileUnclosedParen).Completions("app/main.proto", strings.Index(fileUnclosedParen, "mes")+len("mes")); err != nil ||
		slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(file-scope unclosed `option (dep\\n  mes|`) must not leak top-level keyword 'message', got (%+v, %v)", items, err)
	}
	fileClosedParen := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) = \"v\"\nmes\n"
	if items, err := newSnap(fileClosedParen).Completions("app/main.proto", strings.Index(fileClosedParen, "mes")+len("mes")); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(file-scope closed `option (...) = \"v\"\\nmes|`) = (%+v, %v), want keyword 'message'", items, err)
	}
	fileBraceInnerBrack := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) = { [dep.v1.ext_foo }\nmes\n"
	if items, err := newSnap(fileBraceInnerBrack).Completions("app/main.proto", strings.Index(fileBraceInnerBrack, "mes")+len("mes")); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(file-scope `option (...) = { [ext }\\nmes|`) = (%+v, %v), want keyword 'message'", items, err)
	}
	unclosedCompactNoComma := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [\n    deprecated = true\n    \n}\n"
	if items, err := newSnap(unclosedCompactNoComma).Completions("app/main.proto", strings.Index(unclosedCompactNoComma, "true\n    ")+len("true\n    ")); err != nil ||
		slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(blank line inside unclosed `[` without comma) must not leak field types, got (%+v, %v)", items, err)
	}
	unclosedCompactErrLine := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [\n    deprecated = true\n    123, (dep.v1.b\n}\n"
	if items, err := newSnap(unclosedCompactErrLine).Completions("app/main.proto", strings.Index(unclosedCompactErrLine, "(dep.v1.b")+len("(dep.v1.b")); err != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return strings.Contains(it.Label, "box") }) {
		t.Fatalf("Completions(next error line inside unclosed `[`) = (%+v, %v), want box", items, err)
	}

	// 4. Genuine `cst.KindError` direct children of `message M` (both closed and unclosed `{`, `[`, `= <`):
	//    field-slot suppression holds strictly across `[outerStart, end]` and recovers before `outerStart` and after `end`.
	for _, unclosedMid := range []string{
		"option (dep.v1.msg_box) = {",
		"string id = 1 [(dep.v1.box) = \"x\",",
		"123 = <",
		"123 [",
	} {
		src := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  %s\n    ", unclosedMid)
		insideBlankOff := len(src)
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), insideBlankOff); ok {
			t.Fatalf("false-positive NextMessageFieldNumberInSource=%d on blank line inside unclosed %q", tag, unclosedMid)
		}
	}

	nonEqAngleErr := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  123 = foo < bar\n  \n}\n"
	nonEqBlankOff := strings.Index(nonEqAngleErr, "123 = foo < bar\n  ") + len("123 = foo < bar\n  ")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(nonEqAngleErr), nonEqBlankOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource after `123 = foo < bar` = (%d, %v), want (2, true)", tag, ok)
	}

	closedAngleUnclosedBrackAtBodyEnd := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  123 = < [dep.v1.ext_foo >\n  \n}\n"
	afterClosedAngleOff := strings.Index(closedAngleUnclosedBrackAtBodyEnd, ">\n  ") + len(">\n  ")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(closedAngleUnclosedBrackAtBodyEnd), afterClosedAngleOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource after `123 = < [dep.v1.ext_foo >` = (%d, %v), want (2, true)", tag, ok)
	}

	for _, tc := range []struct {
		name      string
		midLine   string
		hasPreTok bool
		delimBeg  string
		wantTag   int32
	}{
		{
			name:      "err_node_compact_brace_unclosed_inner_bracket",
			midLine:   "[(dep.v1.box) = { [dep.v1.ext_foo }]",
			hasPreTok: false,
			delimBeg:  "[(dep.v1.box)",
			wantTag:   2,
		},
		{
			name:      "err_node_compact_angle_inner_bracket",
			midLine:   "123 [(dep.v1.box) = < [dep.v1.ext_foo]: \"x\" >]",
			hasPreTok: true,
			delimBeg:  "[(dep.v1.box)",
			wantTag:   2,
		},
		{
			name:      "err_node_outer_angle_nested_angle_and_unclosed_bracket",
			midLine:   "123 = < [dep.v1.ext_foo, sub: < count: 1 > >",
			hasPreTok: true,
			delimBeg:  "< [dep.v1.ext_foo",
			wantTag:   2,
		},
	} {
		src := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  %s\n  \n  string next_f = \n}\n", tc.midLine)
		midStart := strings.Index(src, tc.midLine)
		dStart := strings.Index(src, tc.delimBeg)
		dEnd := midStart + len(tc.midLine)
		afterBlankOff := dEnd + len("\n  ")
		if tc.hasPreTok {
			if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), midStart+1); !ok || tag != tc.wantTag {
				t.Fatalf("%s: NextMessageFieldNumberInSource before outerStart = (%d, %v), want (%d, true)", tc.name, tag, ok, tc.wantTag)
			}
		}
		for off := dStart; off <= dEnd; off++ {
			if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), off); ok {
				t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d inside %q at off=%d", tc.name, tag, tc.midLine, off)
			}
		}
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), afterBlankOff); !ok || tag != tc.wantTag {
			t.Fatalf("%s: NextMessageFieldNumberInSource on blank line after closed delim = (%d, %v), want (%d, true)", tc.name, tag, ok, tc.wantTag)
		}
		nextEqOff := strings.Index(src, "string next_f = ") + len("string next_f = ")
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), nextEqOff); !ok || tag != tc.wantTag {
			t.Fatalf("%s: NextMessageFieldNumberInSource(next_f = |) = (%d, %v), want (%d, true)", tc.name, tag, ok, tc.wantTag)
		}
		items, err := newSnap(src).Completions("app/main.proto", nextEqOff)
		if err != nil || len(items) != 1 || items[0].Label != fmt.Sprint(tc.wantTag) {
			t.Fatalf("%s: Completions(next_f = |) = (%+v, %v), want [%d]", tc.name, items, err, tc.wantTag)
		}
	}

	// 5. Cross-newline stolen leading-dot `.Type field = tag` after incomplete `option`, `option (`,
	//    `map<K, V`, and `extend` stubs (both in message body and inside `oneof`):
	//    preserves tag allocation, NextMessageFieldNumberInSource across `.Type`, and SuggestFieldNumberInSource.
	for _, stub := range []string{
		"option (dep.v1.msg_box)",
		"option (dep.v1",
		"map<string, dep",
		"extend .dep.v1",
	} {
		src := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  %s\n  .dep.v1.SubOpt rooted = 2;\n  string tail_f = \n}\n", stub)
		dotStart := strings.Index(src, ".dep.v1.SubOpt rooted = 2;")
		rootedEqOff := strings.Index(src, "rooted = 2;") + len("rooted = ")
		tailOff := strings.Index(src, "string tail_f = ") + len("string tail_f = ")
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), dotStart+2); !ok || tag != 3 {
			t.Fatalf("stub %q: NextMessageFieldNumberInSource inside stolen .Type = (%d, %v), want (3, true)", stub, tag, ok)
		}
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), tailOff); !ok || tag != 3 {
			t.Fatalf("stub %q: NextMessageFieldNumberInSource(tail_f = |) = (%d, %v), want (3, true)", stub, tag, ok)
		}
		if sug, ok := SuggestFieldNumberInSource("app/main.proto", []byte(src), dotStart+2); !ok || sug.NeedsQuickFix || sug.Number != 3 {
			t.Fatalf("stub %q: SuggestFieldNumberInSource(rooted = 2;) = (%+v, %v), want Number=3 NeedsQuickFix=false", stub, sug, ok)
		}
		snap := newSnap(src)
		rootedItems, err := snap.Completions("app/main.proto", rootedEqOff)
		if err != nil || len(rootedItems) != 1 || rootedItems[0].Label != "3" {
			t.Fatalf("stub %q: Completions(rooted = |2;) = (%+v, %v), want [3]", stub, rootedItems, err)
		}
		items, err := snap.Completions("app/main.proto", tailOff)
		if err != nil || len(items) != 1 || items[0].Label != "3" {
			t.Fatalf("stub %q: Completions(tail_f = |) = (%+v, %v), want [3]", stub, items, err)
		}
	}

	oneofSplitNegAndUntagged := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  oneof choice {\n    option (dep.v1.msg_box)\n    .dep.v1.SubOpt neg_f = -2;\n    option (dep.v1.msg_box)\n    .dep.v1.SubOpt bare_f\n  }\n}\n"
	negOff := strings.Index(oneofSplitNegAndUntagged, "neg_f = -2;") + 2
	if sugNeg, ok := SuggestFieldNumberInSource("app/main.proto", []byte(oneofSplitNegAndUntagged), negOff); !ok || !sugNeg.NeedsQuickFix || sugNeg.Number != 2 || sugNeg.Edit.NewText != "2" {
		t.Fatalf("SuggestFieldNumberInSource(oneof split neg_f = -2;) = (%+v, %v), want Number=2 NewText=2", sugNeg, ok)
	}
	bareOff := strings.Index(oneofSplitNegAndUntagged, "bare_f") + 2
	if sugBare, ok := SuggestFieldNumberInSource("app/main.proto", []byte(oneofSplitNegAndUntagged), bareOff); !ok || !sugBare.NeedsQuickFix || sugBare.Number != 2 || sugBare.Edit.NewText != " = 2;" {
		t.Fatalf("SuggestFieldNumberInSource(oneof split bare_f) = (%+v, %v), want Number=2 NewText=' = 2;'", sugBare, ok)
	}

	// 6. Outer `;` when `braceDepth == 0` terminates unclosed `[`, `(`, and `= <` spans,
	//    while `;` inside `{ ... }` (`braceDepth > 0`) preserves enclosing aggregate state.
	compactSemiTerm := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [deprecated = true;\n  \n}\n"
	beforeSemiOff := strings.Index(compactSemiTerm, "true;") + len("true")
	inOptOff := strings.Index(compactSemiTerm, "deprecated") + 3
	afterSemiImmOff := beforeSemiOff + 1
	afterSemiBlankOff := strings.Index(compactSemiTerm, ";\n  ") + len(";\n  ")
	for _, off := range []int{inOptOff, beforeSemiOff} {
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(compactSemiTerm), off); ok {
			t.Fatalf("false-positive NextMessageFieldNumberInSource=%d before `;` at off=%d", tag, off)
		}
	}
	snapCompactSemi := newSnap(compactSemiTerm)
	beforeSemiItems, err := snapCompactSemi.Completions("app/main.proto", beforeSemiOff)
	if err != nil || !slices.ContainsFunc(beforeSemiItems, func(it CompletionItem) bool { return it.Label == "true" }) ||
		slices.ContainsFunc(beforeSemiItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(`string id = 1 [deprecated = true|;`) = (%+v, %v), want bool option value without field types", beforeSemiItems, err)
	}
	for _, off := range []int{afterSemiImmOff, afterSemiBlankOff} {
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(compactSemiTerm), off); !ok || tag != 2 {
			t.Fatalf("NextMessageFieldNumberInSource after `;` at off=%d = (%d, %v), want (2, true)", off, tag, ok)
		}
	}
	afterSemiBlankItems, err := snapCompactSemi.Completions("app/main.proto", afterSemiBlankOff)
	if err != nil || !slices.ContainsFunc(afterSemiBlankItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) ||
		slices.ContainsFunc(afterSemiBlankItems, func(it CompletionItem) bool { return it.Label == "json_name" }) {
		t.Fatalf("Completions(blank line after `[deprecated = true;`) = (%+v, %v), want message field completions", afterSemiBlankItems, err)
	}

	// Spilled newline continuation before `;` inside unclosed `[` (`[deprecated = true,\n    foo;\n  \n}`):
	// offsets through `foo|;` in the trailing KindError must remain suppressed, while `foo;|` and blank line below recover.
	compactNewlineSemi := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [deprecated = true,\n    foo;\n  \n}\n"
	nlLeadOff := strings.Index(compactNewlineSemi, "    foo;") + 2
	nlBeforeSemiOff := strings.Index(compactNewlineSemi, "foo;") + len("foo")
	nlImmAfterSemiOff := nlBeforeSemiOff + 1
	nlAfterSemiBlankOff := strings.Index(compactNewlineSemi, ";\n  ") + len(";\n  ")
	for _, off := range []int{nlLeadOff, nlBeforeSemiOff} {
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(compactNewlineSemi), off); ok {
			t.Fatalf("false-positive NextMessageFieldNumberInSource=%d before newline `foo;` at off=%d", tag, off)
		}
	}
	for _, off := range []int{nlImmAfterSemiOff, nlAfterSemiBlankOff} {
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(compactNewlineSemi), off); !ok || tag != 2 {
			t.Fatalf("NextMessageFieldNumberInSource after newline `foo;` at off=%d = (%d, %v), want (2, true)", off, tag, ok)
		}
	}

	// Negative controls: `;` inside `{ ... }` (`braceDepth > 0`) is a textformat separator and must NOT
	// terminate either an outer unclosed `[` (`[(box) = { items: 1; }\n    |`) or an unclosed `{` (`123 { items: 1;\n    |`).
	semiInsideClosedBraceOpenBrack := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [(dep.v1.box) = {\n    items: 1;\n  }\n    \n}\n"
	afterClosedBraceStillInBrackOff := strings.Index(semiInsideClosedBraceOpenBrack, "  }\n    ") + len("  }\n    ")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(semiInsideClosedBraceOpenBrack), afterClosedBraceStillInBrackOff); ok {
		t.Fatalf("false-positive NextMessageFieldNumberInSource=%d on blank line inside unclosed `[` after `{ items: 1; }`", tag)
	}
	semiInsideUnclosedErrBrace := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  123 {\n    items: 1;\n    "
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(semiInsideUnclosedErrBrace), len(semiInsideUnclosedErrBrace)); ok {
		t.Fatalf("false-positive NextMessageFieldNumberInSource=%d inside unclosed `123 { items: 1;\\n    |`", tag)
	}

	for _, tc := range []struct {
		name     string
		errLine  string
		delimBeg string
	}{
		{name: "err_unclosed_brack_semi", errLine: "123 [ foo;", delimBeg: "[ foo;"},
		{name: "err_unclosed_angle_semi", errLine: "123 = < foo;", delimBeg: "< foo;"},
	} {
		src := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  %s\n  \n}\n", tc.errLine)
		errStart := strings.Index(src, tc.errLine)
		dStart := strings.Index(src, tc.delimBeg)
		semiPos := strings.Index(src, "foo;") + len("foo")
		blankOff := strings.Index(src, "foo;\n  ") + len("foo;\n  ")
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), errStart+1); !ok || tag != 2 {
			t.Fatalf("%s: NextMessageFieldNumberInSource before delim = (%d, %v), want (2, true)", tc.name, tag, ok)
		}
		for off := dStart; off <= semiPos; off++ {
			if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), off); ok {
				t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d before `;` at off=%d", tc.name, tag, off)
			}
		}
		for _, off := range []int{semiPos + 1, blankOff} {
			if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), off); !ok || tag != 2 {
				t.Fatalf("%s: NextMessageFieldNumberInSource after `;` at off=%d = (%d, %v), want (2, true)", tc.name, off, tag, ok)
			}
		}
		blankItems, cErr := newSnap(src).Completions("app/main.proto", blankOff)
		if cErr != nil || !slices.ContainsFunc(blankItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
			t.Fatalf("%s: Completions on blank line after `;` = (%+v, %v), want message field completions", tc.name, blankItems, cErr)
		}
	}

	// 7. KindError nodes with balanced `{ ... }` preceded by `[` or `= <` clamp at `}` across
	//    containment, statement-completion checks, two-node illegal blocks, and field-slot checks.
	for _, tc := range []struct {
		name    string
		errLine string
	}{
		{name: "err_brack_balanced_braces", errLine: "123 [ { }"},
		{name: "err_angle_balanced_braces", errLine: "123 = < { }"},
		{name: "two_node_option_brack_balanced_braces", errLine: "option (my_opt) [ { }"},
	} {
		src := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  %s\n  \n}\n", tc.errLine)
		tree := syntax.Parse([]byte(src), syntax.Options{File: "app/main.proto"})
		lineStart := strings.Index(src, tc.errLine)
		insideBraceOff := strings.Index(src, "{ }") + 2
		lineEnd := lineStart + len(tc.errLine)
		blankOff := lineEnd + len("\n  ")

		if contIn := resolveCursorContainment(tree, insideBraceOff); contIn.blockKind != cst.KindError {
			t.Fatalf("%s: containment inside `{ | }` = %v, want KindError", tc.name, contIn.blockKind)
		}
		if contAfter := resolveCursorContainment(tree, blankOff); contAfter.blockKind != cst.KindMessageDecl {
			t.Fatalf("%s: containment on blank line after `}` = %v, want KindMessageDecl", tc.name, contAfter.blockKind)
		}
		for off := lineStart; off <= lineEnd; off++ {
			if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), off); ok {
				t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d inside error line at off=%d", tc.name, tag, off)
			}
		}
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), blankOff); !ok || tag != 2 {
			t.Fatalf("%s: NextMessageFieldNumberInSource on blank line after `}` = (%d, %v), want (2, true)", tc.name, tag, ok)
		}
		blankItems, cErr := newSnap(src).Completions("app/main.proto", blankOff)
		if cErr != nil || !slices.ContainsFunc(blankItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
			t.Fatalf("%s: Completions on blank line after `}` = (%+v, %v), want message field completions", tc.name, blankItems, cErr)
		}
	}

	topLevelBrackBraces := "edition = \"2024\";\npackage app.v1;\n123 [ { }\n"
	topTree := syntax.Parse([]byte(topLevelBrackBraces), syntax.Options{File: "app/main.proto"})
	if contIn := resolveCursorContainment(topTree, strings.Index(topLevelBrackBraces, "{ }")+2); contIn.blockKind != cst.KindError {
		t.Fatalf("top-level `123 [ { | }` containment = %v, want KindError", contIn.blockKind)
	}
	if contAfter := resolveCursorContainment(topTree, len(topLevelBrackBraces)); contAfter.blockKind != cst.KindFile {
		t.Fatalf("top-level `123 [ { }\\n|` containment = %v, want KindFile", contAfter.blockKind)
	}
	topItems, err := newSnap(topLevelBrackBraces).Completions("app/main.proto", len(topLevelBrackBraces))
	if err != nil || !slices.ContainsFunc(topItems, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(top-level `123 [ { }\\n|`) = (%+v, %v), want top-level keyword 'message'", topItems, err)
	}
	topMes := topLevelBrackBraces + "mes\n"
	topMesItems, err := newSnap(topMes).Completions("app/main.proto", strings.Index(topMes, "mes")+len("mes"))
	if err != nil || !slices.ContainsFunc(topMesItems, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(top-level `123 [ { }\\nmes|`) = (%+v, %v), want top-level keyword 'message'", topMesItems, err)
	}

	// Negative controls: unclosed outer `{` with an inner closed `{ }` (`braceDepth == 1 != 0`) must NOT clamp at inner `}`!
	for _, unclosedLine := range []string{
		"123 [ { { }",
		"option (my_opt) [ { { }",
	} {
		src := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  %s\n  ", unclosedLine)
		tree := syntax.Parse([]byte(src), syntax.Options{File: "app/main.proto"})
		if cont := resolveCursorContainment(tree, len(src)); cont.blockKind != cst.KindError {
			t.Fatalf("unclosed %q containment at EOF = %v, want KindError", unclosedLine, cont.blockKind)
		}
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), len(src)); ok {
			t.Fatalf("false-positive NextMessageFieldNumberInSource=%d inside unclosed %q", tag, unclosedLine)
		}
		for ch := range tree.Root().ChildNodes() {
			if ch.Kind() == cst.KindMessageDecl {
				for mch := range ch.ChildNodes() {
					if mch.Kind() == cst.KindError && isBalancedBraceErrorNode(mch) {
						t.Fatalf("isBalancedBraceErrorNode(%q) = true on unclosed outer `{`", unclosedLine)
					}
				}
			}
		}
	}
	// Direct outerDelimScanner check: outer `;` resets `parenDepth` as well as `brackDepth` and `angleDepth`.
	parenSemiTree := syntax.Parse([]byte("syntax = \"proto3\";\nmessage M {\n  123 (foo;\n}\n"), syntax.Options{File: "p.proto"})
	for ch := range parenSemiTree.Root().ChildNodes() {
		if ch.Kind() == cst.KindMessageDecl {
			for mch := range ch.ChildNodes() {
				if mch.Kind() == cst.KindError {
					if got := scanNodeOuterDelims(mch); got.brackDepth() != 0 || got.parenDepth != 0 || got.brackState.angleDepth != 0 || got.braceDepth != 0 {
						t.Fatalf("scanNodeOuterDelims(`123 (foo;`) = %+v, want all depths 0", got)
					}
				}
			}
		}
	}

	// Spilled `edition_defaults = { ... }` KindError inside an outer unclosed `string id = 1 [` (`openBrackDepth == 1`)
	// must NOT clamp the outer unclosed `[` at `}` onto the blank line below or leak message-body completions.
	spilledBraceInsideOpenBrack := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [\n    deprecated = true\n    edition_defaults = {\n      edition: EDITION_2023,\n      value: \"foo\"\n    }\n    \n}\n"
	spilledBlankOff := strings.Index(spilledBraceInsideOpenBrack, "}\n    \n}") + len("}\n    ")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(spilledBraceInsideOpenBrack), spilledBlankOff); ok {
		t.Fatalf("false-positive NextMessageFieldNumberInSource=%d on blank line inside unclosed `[` below spilled `{ ... }`", tag)
	}
	if spilledItems, cErr := newSnap(spilledBraceInsideOpenBrack).Completions("app/main.proto", spilledBlankOff); cErr != nil || len(spilledItems) != 0 {
		t.Fatalf("Completions(blank line inside unclosed `[` below spilled `{ ... }`) = (%+v, %v), want empty without leaked field types/keywords", spilledItems, cErr)
	}

	// Single-line and multi-line unclosed `[` with spilled `{ ... }` (including inner `;` inside `{ ... }`,
	// leading indentation before a comma continuation on the next line, and group/enum/extensions equivalents)
	// must NOT leak enclosing block completions or field numbers.
	for _, tc := range []struct {
		name        string
		src         string
		cursorAfter string
		checkField  bool
	}{
		{
			name:        "single_line_spilled_brace_inside_open_brack",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [(dep.v1.box) { count: 1 } \n}\n",
			cursorAfter: "{ count: 1 } ",
			checkField:  true,
		},
		{
			name:        "spilled_brace_with_inner_semi_inside_open_brack",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [(dep.v1.box) {\n    items: 1;\n  }\n    \n}\n",
			cursorAfter: "  }\n    ",
			checkField:  true,
		},
		{
			name:        "indent_before_next_line_comma_after_spilled_brace",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [\n    deprecated = true\n    edition_defaults = { edition: EDITION_2023, value: \"foo\" }\n    , (dep.v1.box) = { count: 1 }\n}\n",
			cursorAfter: "value: \"foo\" }\n    ",
			checkField:  true,
		},
		{
			name:        "extensions_spilled_brace_inside_open_brack",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  extensions 10 to 20 [\n    declaration = { number: 10, full_name: \".app.v1.ext\", type: \".dep.v1.BoxOpt\" }\n    (dep.v1.ext_range_box) = { count: 1 }\n    \n}\n",
			cursorAfter: "{ count: 1 }\n    ",
			checkField:  true,
		},
		{
			name:        "proto2_group_spilled_brace_inside_open_brack",
			src:         "syntax = \"proto2\";\npackage app.v1;\nimport \"dep/opts.proto\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp = 2 [\n    deprecated = true\n    (dep.v1.box) { count: 1 }\n    \n}\n",
			cursorAfter: "{ count: 1 }\n    ",
			checkField:  true,
		},
		{
			name:        "enum_value_spilled_brace_inside_open_brack",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport enum E {\n  ZERO = 0 [\n    deprecated = true\n    (dep.v1.ev_box) = { count: 1 }\n    \n}\n",
			cursorAfter: "{ count: 1 }\n    ",
			checkField:  false,
		},
	} {
		off := strings.Index(tc.src, tc.cursorAfter) + len(tc.cursorAfter)
		if tc.checkField {
			if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(tc.src), off); ok {
				t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d at off=%d", tc.name, tag, off)
			}
		}
		items, cErr := newSnap(tc.src).Completions("app/main.proto", off)
		if cErr != nil || len(items) != 0 {
			t.Fatalf("%s: Completions = (%+v, %v), want empty without leaked block types/keywords", tc.name, items, cErr)
		}
	}

	// Compact-option continuation after `,` following a spilled `{ ... }` KindError inside unclosed `[`
	// across field, group, enum value, and `extensions` declarations (both parenthesized custom options and built-in options).
	for _, tc := range []struct {
		name        string
		src         string
		cursorAfter string
		wantLabel   string
	}{
		{
			name:        "field_multiline_spilled_brace_comma_custom_opt",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [\n    deprecated = true\n    edition_defaults = { edition: EDITION_2023, value: \"foo\" },\n    (dep.v1.b\n}\n",
			cursorAfter: "(dep.v1.b",
			wantLabel:   "(dep.v1.box)",
		},
		{
			name:        "field_singleline_spilled_brace_comma_custom_opt",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [(dep.v1.box) { count: 1 }, (dep.v1.b\n}\n",
			cursorAfter: ", (dep.v1.b",
			wantLabel:   "(dep.v1.box)",
		},
		{
			name:        "field_multiline_spilled_brace_comma_builtin_opt",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [\n    deprecated = true\n    edition_defaults = { edition: EDITION_2023, value: \"foo\" },\n    json_\n}\n",
			cursorAfter: "json_",
			wantLabel:   "json_name",
		},
		{
			name:        "group_singleline_spilled_brace_comma_custom_opt",
			src:         "syntax = \"proto2\";\npackage app.v1;\nimport \"dep/opts.proto\";\nmessage M {\n  optional group Grp = 1 [(dep.v1.box) { count: 1 }, (dep.v1.b\n}\n",
			cursorAfter: ", (dep.v1.b",
			wantLabel:   "(dep.v1.box)",
		},
		{
			name:        "enum_value_multiline_spilled_brace_comma_custom_opt",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport enum E {\n  ZERO = 0 [\n    deprecated = true\n    (dep.v1.ev_box) = { count: 1 },\n    (dep.v1.e\n}\n",
			cursorAfter: ",\n    (dep.v1.e",
			wantLabel:   "(dep.v1.ev_box)",
		},
		{
			name:        "enum_value_singleline_spilled_brace_comma_custom_opt",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport enum E {\n  ZERO = 0 [(dep.v1.ev_box) { count: 1 }, (dep.v1.e\n}\n",
			cursorAfter: ", (dep.v1.e",
			wantLabel:   "(dep.v1.ev_box)",
		},
		{
			name:        "enum_value_multiline_spilled_brace_comma_builtin_opt",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport enum E {\n  ZERO = 0 [\n    (dep.v1.ev_box) { count: 1 },\n    depre\n}\n",
			cursorAfter: "depre",
			wantLabel:   "deprecated",
		},
		{
			name:        "extensions_multiline_spilled_brace_comma_custom_opt",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  extensions 10 to 20 [\n    declaration = { number: 10, full_name: \".app.v1.ext\", type: \".dep.v1.BoxOpt\" }\n    (dep.v1.ext_range_box) = { count: 1 },\n    (dep.v1.ext_r\n}\n",
			cursorAfter: ",\n    (dep.v1.ext_r",
			wantLabel:   "(dep.v1.ext_range_box)",
		},
		{
			name:        "extensions_singleline_spilled_brace_comma_custom_opt",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  extensions 10 to 20 [(dep.v1.ext_range_box) { count: 1 }, (dep.v1.ext_r\n}\n",
			cursorAfter: ", (dep.v1.ext_r",
			wantLabel:   "(dep.v1.ext_range_box)",
		},
		{
			name:        "extensions_multiline_spilled_brace_comma_builtin_opt",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  extensions 10 to 20 [\n    (dep.v1.ext_range_box) { count: 1 },\n    verif\n}\n",
			cursorAfter: "verif",
			wantLabel:   "verification",
		},
		{
			name:        "field_spilled_error_before_outer_semi",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [deprecated = true,\n    (dep.v1.b;\n}\n",
			cursorAfter: "(dep.v1.b",
			wantLabel:   "(dep.v1.box)",
		},
	} {
		off := strings.Index(tc.src, tc.cursorAfter) + len(tc.cursorAfter)
		items, cErr := newSnap(tc.src).Completions("app/main.proto", off)
		if cErr != nil || !slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == tc.wantLabel }) {
			t.Fatalf("%s: Completions = (%+v, %v), want %q", tc.name, items, cErr, tc.wantLabel)
		}
		if slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
			t.Fatalf("%s: Completions leaked message scalar type 'int32': %+v", tc.name, items)
		}
	}

	// Paired negative controls:
	// - Closed `]` after spilled `{ ... }` stays quiet on the same line before `;`, recovers immediately after `;`,
	//   and recovers message-body field types/keywords on the next line even without `;` (including `optional ` and `mes`).
	// - `123 [ { }\n  ` (`inBrackDepth == 0`) clamps at `}` and recovers message-body completions on the next line.
	closedSpilledBrackNoSemi := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [(dep.v1.box) { count: 1 }] \n  \n}\n"
	sameLinePostCloseBrackOff := strings.Index(closedSpilledBrackNoSemi, "}] ") + len("}] ")
	if sameLineItems, cErr := newSnap(closedSpilledBrackNoSemi).Completions("app/main.proto", sameLinePostCloseBrackOff); cErr != nil || len(sameLineItems) != 0 {
		t.Fatalf("Completions(same-line post-`]` `[(dep.v1.box) { count: 1 }] |`) = (%+v, %v), want empty", sameLineItems, cErr)
	}
	nextLinePostCloseBrackOff := strings.Index(closedSpilledBrackNoSemi, "] \n  ") + len("] \n  ")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(closedSpilledBrackNoSemi), nextLinePostCloseBrackOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(next line after closed `[(dep.v1.box) { count: 1 }]`) = (%d, %v), want (2, true)", tag, ok)
	}
	nextLineClosedItems, err := newSnap(closedSpilledBrackNoSemi).Completions("app/main.proto", nextLinePostCloseBrackOff)
	if err != nil ||
		!slices.ContainsFunc(nextLineClosedItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) ||
		!slices.ContainsFunc(nextLineClosedItems, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "export" }) {
		t.Fatalf("Completions(next line after closed `[(dep.v1.box) { count: 1 }]`) = (%+v, %v), want message-body field types and keywords", nextLineClosedItems, err)
	}

	closedSpilledBrackWithSemi := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [(dep.v1.box) { count: 1 }]; \n}\n"
	betweenBrackAndSemiOff := strings.Index(closedSpilledBrackWithSemi, "]; ") + 1
	if betweenItems, cErr := newSnap(closedSpilledBrackWithSemi).Completions("app/main.proto", betweenBrackAndSemiOff); cErr != nil || len(betweenItems) != 0 {
		t.Fatalf("Completions(`[(dep.v1.box) { count: 1 }]|;`) = (%+v, %v), want empty", betweenItems, cErr)
	}
	afterSpilledSemiOff := betweenBrackAndSemiOff + 1
	if afterSemiItems, cErr := newSnap(closedSpilledBrackWithSemi).Completions("app/main.proto", afterSpilledSemiOff); cErr != nil ||
		!slices.ContainsFunc(afterSemiItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(`[(dep.v1.box) { count: 1 }];|`) = (%+v, %v), want message-body completions", afterSemiItems, cErr)
	}
	immAfterSpilledErrSemiOff := strings.Index(compactNewlineSemi, "foo;") + len("foo;")
	if immItems, cErr := newSnap(compactNewlineSemi).Completions("app/main.proto", immAfterSpilledErrSemiOff); cErr != nil ||
		!slices.ContainsFunc(immItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(`foo;|` inside spilled unclosed `[`) = (%+v, %v), want message-body completions", immItems, cErr)
	}

	proto2ClosedSpilledNextLineOpt := "syntax = \"proto2\";\npackage app.v1;\nimport \"dep/opts.proto\";\nmessage M {\n  optional string id = 1 [(dep.v1.box) { count: 1 }]\n  optional \n}\n"
	afterOptNextLineOff := strings.Index(proto2ClosedSpilledNextLineOpt, "\n  optional ") + len("\n  optional ")
	if optTypeItems, cErr := newSnap(proto2ClosedSpilledNextLineOpt).Completions("app/main.proto", afterOptNextLineOff); cErr != nil ||
		!slices.ContainsFunc(optTypeItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(Proto2 `[(dep.v1.box) { count: 1 }]\\n  optional |`) = (%+v, %v), want field type completions", optTypeItems, cErr)
	}
	closedSpilledNextLineMes := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [(dep.v1.box) { count: 1 }]\n  mes\n}\n"
	if mesItems, cErr := newSnap(closedSpilledNextLineMes).Completions("app/main.proto", strings.Index(closedSpilledNextLineMes, "mes")+len("mes")); cErr != nil ||
		!slices.ContainsFunc(mesItems, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(`[(dep.v1.box) { count: 1 }]\\n  mes|`) = (%+v, %v), want keyword 'message'", mesItems, cErr)
	}

	inMsgZeroBrackMes := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  123 [ { }\n  mes\n}\n"
	if zeroMesItems, cErr := newSnap(inMsgZeroBrackMes).Completions("app/main.proto", strings.Index(inMsgZeroBrackMes, "mes")+len("mes")); cErr != nil ||
		!slices.ContainsFunc(zeroMesItems, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(`123 [ { }\\n  mes|` in message) = (%+v, %v), want keyword 'message'", zeroMesItems, cErr)
	}
	reservedTrailingCommaType := "syntax = \"proto3\";\npackage app.v1;\nmessage M {\n  reserved 1,\n  str\n}\n"
	if resItems, cErr := newSnap(reservedTrailingCommaType).Completions("app/main.proto", strings.Index(reservedTrailingCommaType, "str")+len("str")); cErr != nil ||
		!slices.ContainsFunc(resItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "string" }) {
		t.Fatalf("Completions(`reserved 1,\\n  str|`) = (%+v, %v), want scalar type 'string'", resItems, cErr)
	}
	enumNextValAfterSpilledComma := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport enum E {\n  ZERO = 0 [\n    (dep.v1.ev_box) { count: 1 },\n    ONE = \n}\n"
	if evNumItems, cErr := newSnap(enumNextValAfterSpilledComma).Completions("app/main.proto", strings.Index(enumNextValAfterSpilledComma, "ONE = ")+len("ONE = ")); cErr != nil ||
		!slices.ContainsFunc(evNumItems, func(it CompletionItem) bool { return it.Kind == CompletionFieldNumber && it.Label == "1" }) {
		t.Fatalf("Completions(`ONE = |` after spilled enum option comma) = (%+v, %v), want enum value number '1'", evNumItems, cErr)
	}
	nonErrDeclResetsOpenBrack := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  string id = 1 [\n    deprecated = true\n  option deprecated = true;\n  { }\n  \n}\n"
	resetBlankOff := strings.Index(nonErrDeclResetsOpenBrack, "{ }\n  ") + len("{ }\n  ")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(nonErrDeclResetsOpenBrack), resetBlankOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(after non-error decl reset + `{ }`) = (%d, %v), want (2, true)", tag, ok)
	}
	if resetBlankItems, cErr := newSnap(nonErrDeclResetsOpenBrack).Completions("app/main.proto", resetBlankOff); cErr != nil ||
		!slices.ContainsFunc(resetBlankItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(blank line after non-error decl reset + `{ }`) = (%+v, %v), want message field completions", resetBlankItems, cErr)
	}

	topUnclosedNestedBrace := "edition = \"2024\";\npackage app.v1;\n123 [ { { }\n"
	if cont := resolveCursorContainment(syntax.Parse([]byte(topUnclosedNestedBrace), syntax.Options{File: "app/main.proto"}), len(topUnclosedNestedBrace)); cont.blockKind != cst.KindError {
		t.Fatalf("top-level unclosed `123 [ { { }\\n|` containment = %v, want KindError", cont.blockKind)
	}

	// Direct `advanceChildBrackState` verification on `cst.KindCompactOptions` (closed vs unclosed).
	compactOptsTree := syntax.Parse([]byte("edition = \"2024\";\nexport message M {\n  string a = 1 [deprecated = true];\n  string b = 2 [deprecated = true\n}\n"), syntax.Options{File: "app/main.proto"})
	var gotCompactDepths []int
	for ch := range compactOptsTree.Root().ChildNodes() {
		if ch.Kind() == cst.KindMessageDecl {
			for mch := range ch.ChildNodes() {
				for sub := range mch.ChildNodes() {
					if sub.Kind() == cst.KindCompactOptions {
						gotCompactDepths = append(gotCompactDepths, advanceChildBrackState(cst.Node{}, sub, cst.Node{}, childBrackState{}).total())
					}
				}
			}
		}
	}
	if !slices.Equal(gotCompactDepths, []int{0, 1}) {
		t.Fatalf("advanceChildBrackState(KindCompactOptions) = %v, want [0 1]", gotCompactDepths)
	}

	// Bare option identifiers on a new line after `,` inside unclosed `[` must suppress
	// NextMessageFieldNumberInSource across leading indent, start/end of identifier, and
	// trailing blank lines, and must preserve compact-option bracket state for subsequent `, (...)`.
	for _, tc := range []struct {
		name     string
		src      string
		ident    string
		hasBlank bool
	}{
		{
			name:     "field_spilled_comma_json_ident_and_blank_below",
			src:      "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [\n    deprecated = true\n    edition_defaults = { edition: EDITION_2023, value: \"foo\" },\n    json_\n    \n}\n",
			ident:    "json_",
			hasBlank: true,
		},
		{
			name:     "field_spilled_comma_json_ident_blank_above_next_field",
			src:      "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [\n    deprecated = true\n    edition_defaults = { edition: EDITION_2023, value: \"foo\" },\n    json_\n    \n  int32 next_f = 2;\n}\n",
			ident:    "json_",
			hasBlank: true,
		},
		{
			name:     "extensions_spilled_comma_verif_ident_and_blank_below",
			src:      "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  extensions 10 to 20 [\n    (dep.v1.ext_range_box) { count: 1 },\n    verif\n    \n}\n",
			ident:    "verif",
			hasBlank: true,
		},
	} {
		identStart := strings.Index(tc.src, tc.ident)
		identEnd := identStart + len(tc.ident)
		probes := []int{identStart - 2, identStart, identStart + 2, identEnd}
		if tc.hasBlank {
			probes = append(probes, identEnd+len("\n    "))
		}
		for _, off := range probes {
			if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(tc.src), off); ok {
				t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d at off=%d", tc.name, tag, off)
			}
		}
	}

	spilledBareOptMultilineCommentBeforeSemi := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  string id = 2 [\n    (dep.v1.box) { count: 1 },\n    json_ /*\n*/  ;\n}\n"
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(spilledBareOptMultilineCommentBeforeSemi), strings.Index(spilledBareOptMultilineCommentBeforeSemi, "int32 a")+3); !ok || tag != 3 {
		t.Fatalf("NextMessageFieldNumberInSource on earlier field `int32 a` = (%d, %v), want (3, true)", tag, ok)
	}
	beforeSemiAfterBlockCmtOff := strings.Index(spilledBareOptMultilineCommentBeforeSemi, "*/  ;") + len("*/ ")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(spilledBareOptMultilineCommentBeforeSemi), beforeSemiAfterBlockCmtOff); ok {
		t.Fatalf("false-positive NextMessageFieldNumberInSource=%d before `;` after cross-newline comment on bare option ident", tag)
	}
	afterSemiAfterBlockCmtOff := strings.Index(spilledBareOptMultilineCommentBeforeSemi, "*/  ;") + len("*/  ;")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(spilledBareOptMultilineCommentBeforeSemi), afterSemiAfterBlockCmtOff); !ok || tag != 3 {
		t.Fatalf("NextMessageFieldNumberInSource after `;` following bare option ident = (%d, %v), want (3, true)", tag, ok)
	}
	standaloneEmptySemiSrc := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  ;\n}\n"
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(standaloneEmptySemiSrc), strings.Index(standaloneEmptySemiSrc, "  ;")+1); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource before standalone `;` = (%d, %v), want (2, true)", tag, ok)
	}

	// Negative control: without a trailing `,` on `{ count: 1 }`, an identifier on the next line
	// starts a new field type stub rather than continuing compact options.
	spilledBraceNoCommaThenTypeStub := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [\n    (dep.v1.box) { count: 1 }\n    str\n}\n"
	noCommaStrOff := strings.LastIndex(spilledBraceNoCommaThenTypeStub, "str") + len("str")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(spilledBraceNoCommaThenTypeStub), noCommaStrOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(`{ count: 1 }\\n    str|`) = (%d, %v), want (2, true)", tag, ok)
	}
	if noCommaItems, cErr := newSnap(spilledBraceNoCommaThenTypeStub).Completions("app/main.proto", noCommaStrOff); cErr != nil ||
		!slices.ContainsFunc(noCommaItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "string" }) {
		t.Fatalf("Completions(`{ count: 1 }\\n    str|`) = (%+v, %v), want scalar type 'string'", noCommaItems, cErr)
	}

	// Direct `resolveCursorContainment(...).fieldSlotMsg` verification across bare option identifier bounds (`FullSpan.Start..cLimit`),
	// zero-indent start boundary (`FullSpan.Start == Span.Start`), and recovery on preceding/following fields.
	directBareOptZeroIndentSrc := "edition = \"2024\";\nexport message M {\n  string id = 1 [\n    (dep.v1.box) { count: 1 },\njson_\n}\n"
	directBareOptZeroIndentTree := syntax.Parse([]byte(directBareOptZeroIndentSrc), syntax.Options{File: "app/main.proto"})
	directBareOptEndSrc := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  string id = 2 [\n    (dep.v1.box) { count: 1 },\n    json_\n    \n}\n"
	directBareOptEndTree := syntax.Parse([]byte(directBareOptEndSrc), syntax.Options{File: "app/main.proto"})
	walkFieldSlotDirect := func(tr *syntax.Tree, off int) cst.Node {
		return resolveCursorContainment(tr, off).fieldSlotMsg
	}
	if got := walkFieldSlotDirect(directBareOptZeroIndentTree, strings.Index(directBareOptZeroIndentSrc, "json_")); !got.IsZero() {
		t.Fatalf("resolveCursorContainment.fieldSlotMsg accepted zero-indent `|json_` boundary")
	}
	if got := walkFieldSlotDirect(directBareOptEndTree, strings.Index(directBareOptEndSrc, "int32 a")+2); got.IsZero() {
		t.Fatalf("resolveCursorContainment.fieldSlotMsg rejected earlier field `int32 a`")
	}
	jsonLineFullStart := strings.Index(directBareOptEndSrc, ",\n") + len(",\n")
	msgCloseBraceStart := strings.LastIndex(directBareOptEndSrc, "}")
	for _, off := range []int{jsonLineFullStart, strings.Index(directBareOptEndSrc, "json_"), msgCloseBraceStart} {
		if got := walkFieldSlotDirect(directBareOptEndTree, off); !got.IsZero() {
			t.Fatalf("resolveCursorContainment.fieldSlotMsg accepted bare option ident span at off=%d", off)
		}
	}
	directBareOptNextFieldSrc := "edition = \"2024\";\nexport message M {\n  string id = 1 [\n    (dep.v1.box) { count: 1 },\n    json_\n  int32 next_f = 2;\n}\n"
	directBareOptNextFieldTree := syntax.Parse([]byte(directBareOptNextFieldSrc), syntax.Options{File: "app/main.proto"})
	if got := walkFieldSlotDirect(directBareOptNextFieldTree, strings.Index(directBareOptNextFieldSrc, "int32 next_f")+2); got.IsZero() {
		t.Fatalf("resolveCursorContainment.fieldSlotMsg failed to recover on `int32 next_f = 2;` after bare option ident")
	}

	// Next-line `KindError("456")` after `123 [ { }` (separate CST sibling across newline) must NOT inherit `errDepth`,
	// and unclosed outer `{` in `123 [ { { }` must leave `errSawBrace == false`.
	nextLineErrIntAfterBrackBrace := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  123 [ { }\n  456\n}\n"
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(nextLineErrIntAfterBrackBrace), strings.Index(nextLineErrIntAfterBrackBrace, "456")+1); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(`123 [ { }\\n  4|56`) = (%d, %v), want (2, true)", tag, ok)
	}
	unclosedNestedBraceStateTree := syntax.Parse([]byte("edition = \"2024\";\nexport message M {\n  123 [ { { }\n"), syntax.Options{File: "app/main.proto"})
	for ch := range unclosedNestedBraceStateTree.Root().ChildNodes() {
		if ch.Kind() == cst.KindMessageDecl {
			for mch := range ch.ChildNodes() {
				if mch.Kind() == cst.KindError {
					want := childBrackState{errDepth: 1, errSawBrace: false}
					if got := advanceChildBrackState(cst.Node{}, mch, cst.Node{}, childBrackState{}); got != want {
						t.Fatalf("advanceChildBrackState(`123 [ { { }`) = %+v, want %+v", got, want)
					}
				}
			}
		}
	}

	// Trailing unclosed `[` after `123 [ { } [` resets `errSawBrace = false` so the new `[` stays unclosed across newlines.
	reopenedErrBrackAfterBrace := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  123 [ { } [\n  \n}\n"
	reopenedBlankOff := strings.Index(reopenedErrBrackAfterBrace, "[\n  ") + len("[\n  ")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(reopenedErrBrackAfterBrace), reopenedBlankOff); ok {
		t.Fatalf("false-positive NextMessageFieldNumberInSource=%d on blank line inside `123 [ { } [`", tag)
	}
	if items, cErr := newSnap(reopenedErrBrackAfterBrace).Completions("app/main.proto", reopenedBlankOff); cErr != nil || len(items) != 0 {
		t.Fatalf("Completions(blank line inside `123 [ { } [`) = (%+v, %v), want empty", items, cErr)
	}

	for _, tc := range []struct {
		name        string
		src         string
		cursorAfter string
		wantLabel   string
	}{
		{
			name:        "field_bare_option_ident_then_next_line_comma_custom_opt",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [\n    (dep.v1.box) { count: 1 },\n    deprecated\n    , (dep.v1.b\n}\n",
			cursorAfter: ", (dep.v1.b",
			wantLabel:   "(dep.v1.box)",
		},
		{
			name:        "enum_value_bare_option_ident_then_next_line_comma_custom_opt",
			src:         "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport enum E {\n  ZERO = 0 [\n    (dep.v1.ev_box) { count: 1 },\n    deprecated\n    , (dep.v1.e\n}\n",
			cursorAfter: ", (dep.v1.e",
			wantLabel:   "(dep.v1.ev_box)",
		},
	} {
		off := strings.Index(tc.src, tc.cursorAfter) + len(tc.cursorAfter)
		items, cErr := newSnap(tc.src).Completions("app/main.proto", off)
		if cErr != nil || !slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == tc.wantLabel }) {
			t.Fatalf("%s: Completions = (%+v, %v), want %q", tc.name, items, cErr, tc.wantLabel)
		}
		if slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
			t.Fatalf("%s: Completions leaked message scalar type 'int32': %+v", tc.name, items)
		}
	}

	// Non-field/non-enum-value declaration (`option`) after `,` inside unclosed `[` must reset compact bracket state.
	commaThenOptionDecl := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  string id = 1 [\n    (dep.v1.box) { count: 1 },\n  option\n}\n"
	commaOptTree := syntax.Parse([]byte(commaThenOptionDecl), syntax.Options{File: "app/main.proto"})
	for ch := range commaOptTree.Root().ChildNodes() {
		if ch.Kind() == cst.KindMessageDecl {
			var state childBrackState
			var prev cst.Node
			var children []cst.Node
			for mch := range ch.ChildNodes() {
				children = append(children, mch)
			}
			for i, mch := range children {
				var next cst.Node
				if i+1 < len(children) {
					next = children[i+1]
				}
				state = advanceChildBrackState(prev, mch, next, state)
				prev = mch
			}
			if state != (childBrackState{}) {
				t.Fatalf("advanceChildBrackState after `option` decl = %+v, want zero state", state)
			}
		}
	}

	// Stray `KindError` `[` synchronized on `{ ... }`:
	// - Final child `123 [ { }` clamps `advanceChildBrackState` to zero when `nextCh` is zero.
	// - Same-line `123 { } ` recovers immediately after `}` on the same line, while `123 [ { } ` stays quiet on the same line.
	// - Same-line trailing `KindError` siblings (`123 [ { } 456`, `123 [ { } { }`, `123 [ { }  456`, `123 [ { } {\n  } 456`)
	//   suppress the error line itself and recover on the next line (both inside `message M` and at file scope).
	// - Merged `KindError("]\n  123 [ { }")` after closed `string id = 1 [(dep.v1.box) { count: 1 }]` recovers on the next line.
	finalErrBrackBraceTree := syntax.Parse([]byte("edition = \"2024\";\nexport message M {\n  123 [ { }\n}\n"), syntax.Options{File: "app/main.proto"})
	for ch := range finalErrBrackBraceTree.Root().ChildNodes() {
		if ch.Kind() == cst.KindMessageDecl {
			for mch := range ch.ChildNodes() {
				if mch.Kind() == cst.KindError {
					if got := advanceChildBrackState(cst.Node{}, mch, cst.Node{}, childBrackState{}); got != (childBrackState{}) {
						t.Fatalf("advanceChildBrackState(final `123 [ { }`) = %+v, want zero state", got)
					}
				}
			}
		}
	}

	sameLinePlainBraceErr := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  123 { } \n}\n"
	if items, cErr := newSnap(sameLinePlainBraceErr).Completions("app/main.proto", strings.Index(sameLinePlainBraceErr, "{ } ")+len("{ } ")); cErr != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(`123 { } |`) = (%+v, %v), want message field completions", items, cErr)
	}
	sameLineBrackBraceErr := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  123 [ { } \n}\n"
	for _, off := range []int{
		strings.Index(sameLineBrackBraceErr, "{ }") + len("{ }"),
		strings.Index(sameLineBrackBraceErr, "{ } ") + len("{ } "),
	} {
		if items, cErr := newSnap(sameLineBrackBraceErr).Completions("app/main.proto", off); cErr != nil || len(items) != 0 {
			t.Fatalf("Completions(`123 [ { }|` / `123 [ { } |` at off=%d) = (%+v, %v), want empty", off, items, cErr)
		}
	}

	for _, tc := range []struct {
		name      string
		errLines  string
		delimFrom string
	}{
		{name: "same_line_err_int_after_brack_brace", errLines: "123 [ { } 456", delimFrom: "[ { } 456"},
		{name: "same_line_two_spaces_err_int_after_brack_brace", errLines: "123 [ { }  456", delimFrom: "[ { }  456"},
		{name: "same_line_second_brace_after_brack_brace", errLines: "123 [ { } { }", delimFrom: "[ { } { }"},
		{name: "same_line_multiline_second_brace_then_int", errLines: "123 [ { } {\n  } 456", delimFrom: "[ { } {\n  } 456"},
		{name: "same_line_close_brack_after_brack_brace", errLines: "123 [ { } ]", delimFrom: "[ { } ]"},
		{name: "two_node_option_brack_brace_then_int", errLines: "option (my_opt) [ { } 456", delimFrom: "option (my_opt) [ { } 456"},
	} {
		msgSrc := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  %s\n  \n}\n", tc.errLines)
		dStart := strings.Index(msgSrc, tc.delimFrom)
		dEnd := strings.Index(msgSrc, tc.errLines) + len(tc.errLines)
		blankOff := dEnd + len("\n  ")
		for off := dStart; off <= dEnd; off++ {
			if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(msgSrc), off); ok {
				t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d on error line at off=%d", tc.name, tag, off)
			}
		}
		if sameEndItems, cErr := newSnap(msgSrc).Completions("app/main.proto", dEnd); cErr != nil || len(sameEndItems) != 0 {
			t.Fatalf("%s: Completions at end of error line = (%+v, %v), want empty", tc.name, sameEndItems, cErr)
		}
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(msgSrc), blankOff); !ok || tag != 2 {
			t.Fatalf("%s: NextMessageFieldNumberInSource on blank line = (%d, %v), want (2, true)", tc.name, tag, ok)
		}
		if blankItems, cErr := newSnap(msgSrc).Completions("app/main.proto", blankOff); cErr != nil ||
			!slices.ContainsFunc(blankItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
			t.Fatalf("%s: Completions on blank line = (%+v, %v), want message field completions", tc.name, blankItems, cErr)
		}

		fileSrc := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\n%s\nmes\n", tc.errLines)
		mesOff := strings.LastIndex(fileSrc, "mes") + len("mes")
		if fileItems, cErr := newSnap(fileSrc).Completions("app/main.proto", mesOff); cErr != nil ||
			!slices.ContainsFunc(fileItems, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
			t.Fatalf("%s: file-scope Completions at `mes|` = (%+v, %v), want 'message'", tc.name, fileItems, cErr)
		}
	}

	// Multi-line merged `KindError("456\n  789")` after `123 [ { }`: newline clamp inside `KindError`
	// resets `errDepth` and `errSawBrace`, allowing blank line below `789` (and `789` before a new `[`) to recover.
	multiLineTrailingErrAfterBrace := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  123 [ { } 456\n  789\n  \n}\n"
	multiLineTrailingTree := syntax.Parse([]byte(multiLineTrailingErrAfterBrace), syntax.Options{File: "app/main.proto"})
	if got := walkFieldSlotDirect(multiLineTrailingTree, strings.Index(multiLineTrailingErrAfterBrace, "456")+1); !got.IsZero() {
		t.Fatalf("resolveCursorContainment.fieldSlotMsg accepted `456` on `123 [ { } 456` line before newline clamp")
	}
	after789BlankOff := strings.Index(multiLineTrailingErrAfterBrace, "789\n  ") + len("789\n  ")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(multiLineTrailingErrAfterBrace), after789BlankOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(blank line below `123 [ { } 456\\n  789`) = (%d, %v), want (2, true)", tag, ok)
	}
	if items, cErr := newSnap(multiLineTrailingErrAfterBrace).Completions("app/main.proto", after789BlankOff); cErr != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(blank line below `123 [ { } 456\\n  789`) = (%+v, %v), want message field completions", items, cErr)
	}
	multiLineTrailingThenNewBrack := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  123 [ { } 456\n  789 [\n}\n"
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(multiLineTrailingThenNewBrack), strings.Index(multiLineTrailingThenNewBrack, "789")+1); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(`7|89 [` on new line after `123 [ { } 456`) = (%d, %v), want (2, true)", tag, ok)
	}
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(multiLineTrailingThenNewBrack), strings.Index(multiLineTrailingThenNewBrack, "789 [")+len("789 [")); ok {
		t.Fatalf("false-positive NextMessageFieldNumberInSource=%d inside reopened `789 [|`", tag)
	}

	for _, checkSrc := range []struct {
		name   string
		src    string
		needle string
	}{
		{
			name:   "newline_clamp_resets_errSawBrace",
			src:    "edition = \"2024\";\nexport message M {\n  123 [ { } 456\n  789 { } 999\n}\n",
			needle: "789",
		},
		{
			name:   "close_brack_resets_errSawBrace",
			src:    "edition = \"2024\";\nexport message M {\n  123 [ { } ] { } 999\n}\n",
			needle: "]",
		},
		{
			name:   "newline_clamp_resets_errAngle_and_errSawBrace",
			src:    "edition = \"2024\";\nexport message M {\n  123 = < { } 456\n  789 { } 999\n}\n",
			needle: "789",
		},
		{
			name:   "close_angle_resets_errAngle_and_errSawBrace",
			src:    "edition = \"2024\";\nexport message M {\n  123 = < { } > { } 999\n}\n",
			needle: ">",
		},
	} {
		tr := syntax.Parse([]byte(checkSrc.src), syntax.Options{File: "app/main.proto"})
		for ch := range tr.Root().ChildNodes() {
			if ch.Kind() == cst.KindMessageDecl {
				var children []cst.Node
				for mch := range ch.ChildNodes() {
					children = append(children, mch)
				}
				var st childBrackState
				var prev cst.Node
				for i, mch := range children {
					var next cst.Node
					if i+1 < len(children) {
						next = children[i+1]
					}
					st = advanceChildBrackState(prev, mch, next, st)
					prev = mch
					if mch.Kind() == cst.KindError && i+1 < len(children) && strings.Contains(string(mch.Green().Bytes()), checkSrc.needle) && st != (childBrackState{}) {
						t.Fatalf("%s: advanceChildBrackState = %+v, want zero state", checkSrc.name, st)
					}
				}
			}
		}
	}

	unclosedSecondBraceSrc := "edition = \"2024\";\nexport message M {\n  123 [ { } {\n  \n"
	unclosedSecondBraceTree := syntax.Parse([]byte(unclosedSecondBraceSrc), syntax.Options{File: "app/main.proto"})
	for ch := range unclosedSecondBraceTree.Root().ChildNodes() {
		if ch.Kind() == cst.KindMessageDecl {
			var errNodes []cst.Node
			for mch := range ch.ChildNodes() {
				if mch.Kind() == cst.KindError {
					errNodes = append(errNodes, mch)
				}
			}
			if len(errNodes) != 2 {
				t.Fatalf("expected 2 KindError children for `123 [ { } {`, got %d", len(errNodes))
			}
			inSecond := advanceChildBrackState(cst.Node{}, errNodes[0], errNodes[1], childBrackState{})
			if isCompletedChildBeforeOffset(unclosedSecondBraceTree.LineIndex(), errNodes[1], inSecond, len(unclosedSecondBraceSrc)) {
				t.Fatalf("isCompletedChildBeforeOffset returned true on unclosed second `{`")
			}
		}
	}

	// Merged `KindError("]\n  123 [ { }")` after closed spilled compact-options `]`:
	mergedCloseBrackThenErrBrace := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [(dep.v1.box) { count: 1 }]\n  123 [ { }\n  \n}\n"
	mergedErrStart := strings.Index(mergedCloseBrackThenErrBrace, "123 [ { }")
	mergedErrEnd := mergedErrStart + len("123 [ { }")
	mergedBlankOff := mergedErrEnd + len("\n  ")
	for off := mergedErrStart; off <= mergedErrEnd; off++ {
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(mergedCloseBrackThenErrBrace), off); ok {
			t.Fatalf("false-positive NextMessageFieldNumberInSource=%d inside merged `123 [ { }` line at off=%d", tag, off)
		}
	}
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(mergedCloseBrackThenErrBrace), mergedBlankOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(blank line after merged `]\\n  123 [ { }`) = (%d, %v), want (2, true)", tag, ok)
	}
	if mergedItems, cErr := newSnap(mergedCloseBrackThenErrBrace).Completions("app/main.proto", mergedBlankOff); cErr != nil ||
		!slices.ContainsFunc(mergedItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(blank line after merged `]\\n  123 [ { }`) = (%+v, %v), want message field completions", mergedItems, cErr)
	}

	mergedCloseBrackThenErrBraceMes := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [(dep.v1.box) { count: 1 }]\n  123 [ { }\n  mes\n}\n"
	mergedMesOff := strings.LastIndex(mergedCloseBrackThenErrBraceMes, "mes") + len("mes")
	if mergedMesItems, cErr := newSnap(mergedCloseBrackThenErrBraceMes).Completions("app/main.proto", mergedMesOff); cErr != nil ||
		!slices.ContainsFunc(mergedMesItems, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(`]\\n  123 [ { }\\n  mes|`) = (%+v, %v), want 'message'", mergedMesItems, cErr)
	}

	// Stray `KindError` `123 [(foo]` resets `parenDepth` when `errDepth` closes to 0 on `]`.
	errBrackUnclosedParen := "edition = \"2024\";\npackage app.v1;\n123 [(foo]\nmes\n"
	if items, cErr := newSnap(errBrackUnclosedParen).Completions("app/main.proto", strings.Index(errBrackUnclosedParen, "mes")+len("mes")); cErr != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(`123 [(foo]\\nmes|`) = (%+v, %v), want 'message'", items, cErr)
	}

	// Closing `>` on `= < (foo >` resets `parenDepth` to 0 when `angleDepth` reaches 0,
	// while nested `< (foo < bar >` (`angleDepth` 2 -> 1) keeps ` angleDepth > 0` until the outer `>`.
	closedAngleParenFile := "edition = \"2024\";\npackage app.v1;\n123 = < (foo >\nmes\n"
	if items, cErr := newSnap(closedAngleParenFile).Completions("app/main.proto", strings.Index(closedAngleParenFile, "mes")+len("mes")); cErr != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(`123 = < (foo >\\nmes|`) = (%+v, %v), want 'message'", items, cErr)
	}
	closedNestedAngleParenFile := "edition = \"2024\";\npackage app.v1;\n123 = < (foo = < bar > >\nmes\n"
	if items, cErr := newSnap(closedNestedAngleParenFile).Completions("app/main.proto", strings.Index(closedNestedAngleParenFile, "mes")+len("mes")); cErr != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(`123 = < (foo = < bar > >\\nmes|`) = (%+v, %v), want 'message'", items, cErr)
	}
	unclosedNestedAngleParenFile := "edition = \"2024\";\npackage app.v1;\n123 = < (foo = < bar >\nmes\n"
	if items, cErr := newSnap(unclosedNestedAngleParenFile).Completions("app/main.proto", strings.Index(unclosedNestedAngleParenFile, "mes")+len("mes")); cErr != nil ||
		slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(unclosed outer `<` in `123 = < (foo = < bar >\\nmes|`) leaked 'message': (%+v, %v)", items, cErr)
	}

	// Closing `}` (`braceDepth` 1 -> 0) resets `parenDepth` to 0 across `option (foo = [{ a: 1 }, bar\nmes|`
	// and `option (foo = { a: 1 }\nmes|`, while an unclosed outer `{` (`braceDepth` 2 -> 1) keeps the block open.
	for _, tc := range []struct {
		name string
		src  string
		want bool
	}{
		{
			name: "file_option_unclosed_paren_brack_brace_comma_tail_then_mes",
			src:  "edition = \"2024\";\npackage app.v1;\noption (foo = [{ a: 1 }, bar\nmes\n",
			want: true,
		},
		{
			name: "msg_option_unclosed_paren_brack_brace_comma_tail_then_mes",
			src:  "edition = \"2024\";\npackage app.v1;\nexport message M {\n  option (foo = [{ a: 1 }, bar\n  mes\n}\n",
			want: true,
		},
		{
			name: "file_option_unclosed_paren_nested_closed_braces_then_mes",
			src:  "edition = \"2024\";\npackage app.v1;\noption (foo = [{ a: { b: 1 } }, bar\nmes\n",
			want: true,
		},
		{
			name: "file_option_unclosed_paren_unclosed_outer_brace_then_mes",
			src:  "edition = \"2024\";\npackage app.v1;\noption (foo = [{ a: { b: 1 }, bar\nmes\n",
			want: false,
		},
	} {
		off := strings.LastIndex(tc.src, "mes") + len("mes")
		items, cErr := newSnap(tc.src).Completions("app/main.proto", off)
		if cErr != nil {
			t.Fatalf("%s: Completions error: %v", tc.name, cErr)
		}
		gotMes := slices.ContainsFunc(items, func(it CompletionItem) bool {
			return it.Kind == CompletionKeyword && it.Label == "message"
		})
		if gotMes != tc.want {
			t.Fatalf("%s: Completions contains 'message' = %v, want %v (items=%+v)", tc.name, gotMes, tc.want, items)
		}
	}

	// Negative-tagged Proto2 `group` header tails (`optional group Grp = -4 { ... }`) belong to the enclosing
	// message field slot across `[ch.Span().Start, lb.Span().Start)` outside `[...]`, while `[...]` and
	// `[lb.Span().Start, errEnd]` clear `fieldSlotMsg` (with `{ ... }` entering `cst.KindError` containment).
	for _, grpSrc := range []string{
		"syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp = -4 {\n    optional int32 inner = 1;\n  }\n}\n",
		"syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp =\n    -4 {\n    optional int32 inner = 1;\n  }\n}\n",
		"syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp = -4 [deprecated = true] {\n    optional int32 inner = 1;\n  }\n}\n",
	} {
		grpTree := syntax.Parse([]byte(grpSrc), syntax.Options{File: "grp.proto"})
		minusOff := strings.Index(grpSrc, "-4")
		lbraceOff := strings.LastIndex(grpSrc, "{")
		innerOff := strings.Index(grpSrc, "optional int32 inner") + 4
		grpCloseOff := strings.Index(grpSrc, "  }\n}") + len("  }")

		for _, off := range []int{minusOff, minusOff + 1, minusOff + 2} {
			cont := resolveCursorContainment(grpTree, off)
			if cont.blockKind != cst.KindMessageDecl || cont.fieldSlotMsg.IsZero() {
				t.Fatalf("negative group tag at off=%d: cont=(blockKind=%v, fieldSlotZero=%v), want MessageDecl with non-zero fieldSlotMsg",
					off, cont.blockKind, cont.fieldSlotMsg.IsZero())
			}
			if tag, ok := NextMessageFieldNumberInSource("grp.proto", []byte(grpSrc), off); !ok || tag != 2 {
				t.Fatalf("NextMessageFieldNumberInSource(negative group tag off=%d) = (%d, %v), want (2, true)", off, tag, ok)
			}
		}

		if contLB := resolveCursorContainment(grpTree, lbraceOff); !contLB.fieldSlotMsg.IsZero() {
			t.Fatalf("negative group tag at `{` (off=%d) must clear fieldSlotMsg", lbraceOff)
		}
		if tag, ok := NextMessageFieldNumberInSource("grp.proto", []byte(grpSrc), lbraceOff); ok {
			t.Fatalf("false-positive NextMessageFieldNumberInSource=%d at negative group `{`", tag)
		}
		if contInner := resolveCursorContainment(grpTree, innerOff); contInner.blockKind != cst.KindError || !contInner.fieldSlotMsg.IsZero() {
			t.Fatalf("inside negative group `{ ... }`: cont=(blockKind=%v, fieldSlotZero=%v), want KindError with zero fieldSlotMsg",
				contInner.blockKind, contInner.fieldSlotMsg.IsZero())
		}
		if tag, ok := NextMessageFieldNumberInSource("grp.proto", []byte(grpSrc), innerOff); ok {
			t.Fatalf("false-positive NextMessageFieldNumberInSource=%d inside negative group `{ ... }`", tag)
		}
		if contRB := resolveCursorContainment(grpTree, grpCloseOff); contRB.blockKind != cst.KindMessageDecl || !contRB.fieldSlotMsg.IsZero() {
			t.Fatalf("at negative group `}|`: cont=(blockKind=%v, fieldSlotZero=%v), want MessageDecl with zero fieldSlotMsg",
				contRB.blockKind, contRB.fieldSlotMsg.IsZero())
		}
		if strings.Contains(grpSrc, "[deprecated = true]") {
			inOptOff := strings.Index(grpSrc, "deprecated") + 3
			if tag, ok := NextMessageFieldNumberInSource("grp.proto", []byte(grpSrc), inOptOff); ok {
				t.Fatalf("false-positive NextMessageFieldNumberInSource=%d inside negative group `[deprecated = true]`", tag)
			}
		}
	}

	// Built-in `google.protobuf.EnumValueOptions` fields after `,` inside an unclosed enum-value `[`
	// continue compact options when no integer value is assigned, while `deprecated = 1;` and `ONE = |`
	// remain enum value declarations.
	for _, fieldName := range []string{"deprecated", "debug_redact", "features", "feature_support", "uninterpreted_option"} {
		if !isBuiltinEnumValueOptionField(fieldName) {
			t.Fatalf("isBuiltinEnumValueOptionField(%q) = false, want true", fieldName)
		}
	}
	for _, nonField := range []string{"", "ONE", "ZERO", "allow_alias", "json_name"} {
		if isBuiltinEnumValueOptionField(nonField) {
			t.Fatalf("isBuiltinEnumValueOptionField(%q) = true, want false", nonField)
		}
	}
	for _, tc := range []struct {
		name        string
		tailLine    string
		cursorAfter string
		wantBool    string
		forbidBool  string
		wantEnumNum string
	}{
		{
			name:        "deprecated_eq_blank",
			tailLine:    "deprecated = ",
			cursorAfter: "deprecated = ",
			wantBool:    "true",
		},
		{
			name:        "deprecated_eq_t_prefix",
			tailLine:    "deprecated = t",
			cursorAfter: "deprecated = t",
			wantBool:    "true",
			forbidBool:  "false",
		},
		{
			name:        "debug_redact_eq_blank",
			tailLine:    "debug_redact = ",
			cursorAfter: "debug_redact = ",
			wantBool:    "false",
		},
		{
			name:        "deprecated_eq_int_is_enum_value",
			tailLine:    "deprecated = 1;",
			cursorAfter: "deprecated = ",
			wantEnumNum: "2",
		},
		{
			name:        "non_option_ident_is_enum_value",
			tailLine:    "ONE = ",
			cursorAfter: "ONE = ",
			wantEnumNum: "1",
		},
	} {
		src := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport enum E {\n  ZERO = 0 [\n    (dep.v1.ev_box) { count: 1 },\n    %s\n}\n", tc.tailLine)
		off := strings.Index(src, tc.cursorAfter) + len(tc.cursorAfter)
		items, cErr := newSnap(src).Completions("app/main.proto", off)
		if cErr != nil {
			t.Fatalf("%s: Completions error: %v", tc.name, cErr)
		}
		if tc.wantBool != "" {
			if !slices.ContainsFunc(items, func(it CompletionItem) bool {
				return it.Kind == CompletionKeyword && it.KeywordRole == KeywordBoolLiteral && it.Label == tc.wantBool
			}) {
				t.Fatalf("%s: Completions = %+v, want bool literal %q", tc.name, items, tc.wantBool)
			}
			if slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionFieldNumber }) {
				t.Fatalf("%s: Completions leaked enum value number: %+v", tc.name, items)
			}
		}
		if tc.forbidBool != "" && slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == tc.forbidBool }) {
			t.Fatalf("%s: Completions unexpectedly offered %q: %+v", tc.name, tc.forbidBool, items)
		}
		if tc.wantEnumNum != "" {
			if !slices.ContainsFunc(items, func(it CompletionItem) bool {
				return it.Kind == CompletionFieldNumber && it.Label == tc.wantEnumNum
			}) {
				t.Fatalf("%s: Completions = %+v, want enum value number %q", tc.name, items, tc.wantEnumNum)
			}
			if slices.ContainsFunc(items, func(it CompletionItem) bool { return it.KeywordRole == KeywordBoolLiteral }) {
				t.Fatalf("%s: Completions leaked bool literal on enum value decl: %+v", tc.name, items)
			}
		}
	}

	// Non-group or non-`= -` `KindError` nodes with `{ ... }` must block `fieldSlotMsg` before `{` as well as `{ ... }`.
	for _, nonGroupNegBraceSrc := range []string{
		"syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  -4 {\n    optional int32 inner = 1;\n  }\n}\n",
		"syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional int32 x = -4 {\n    optional int32 inner = 1;\n  }\n}\n",
		"syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp\n  -4 {\n    optional int32 inner = 1;\n  }\n}\n",
	} {
		minusOff := strings.Index(nonGroupNegBraceSrc, "-4")
		for _, off := range []int{minusOff, minusOff + 1, minusOff + 2} {
			if tag, ok := NextMessageFieldNumberInSource("bad.proto", []byte(nonGroupNegBraceSrc), off); ok {
				t.Fatalf("false-positive NextMessageFieldNumberInSource=%d on non-group `-4 { ... }` at off=%d", tag, off)
			}
		}
	}
	nonMinusGroupErrBraceSrc := "syntax = \"proto2\";\nmessage M {\n  optional int32 a = 1;\n  optional group Grp = +4 {\n    optional int32 inner = 1;\n  }\n}\n"
	if tag, ok := NextMessageFieldNumberInSource("bad.proto", []byte(nonMinusGroupErrBraceSrc), strings.Index(nonMinusGroupErrBraceSrc, "+4")+1); ok {
		t.Fatalf("false-positive NextMessageFieldNumberInSource=%d on `optional group Grp = +4 { ... }`", tag)
	}

	// Direct `outerDelimScanner` verification that inner `}` (`braceDepth` 2 -> 1) preserves outer `parenDepth`,
	// whereas outer `}` (`braceDepth` 1 -> 0) resets `parenDepth` to 0.
	unclosedOuterBraceParenTree := syntax.Parse([]byte("edition = \"2024\";\noption (foo = { a: { b: 1 }\n"), syntax.Options{File: "p.proto"})
	var foundUnclosedParenErr bool
	for ch := range unclosedOuterBraceParenTree.Root().ChildNodes() {
		if ch.Kind() == cst.KindError {
			foundUnclosedParenErr = true
		}
	}
	if !foundUnclosedParenErr {
		t.Fatalf("expected KindError child for unclosed outer `{`")
	}
	var scanUnclosedOuter outerDelimScanner
	for tok := range unclosedOuterBraceParenTree.Root().Tokens() {
		if tok.Kind() != token.KindEOF {
			scanUnclosedOuter.step(tok)
		}
	}
	if scanUnclosedOuter.braceDepth != 1 || scanUnclosedOuter.parenDepth != 1 {
		t.Fatalf("outerDelimScanner(`option (foo = { a: { b: 1 }`) = (brace=%d, paren=%d), want (1, 1)",
			scanUnclosedOuter.braceDepth, scanUnclosedOuter.parenDepth)
	}

	// Exact `KindError` brace containment boundaries: `|{` and `}|` keep enclosing message `blockKind`,
	// while `{|` and `|}` enter `cst.KindError`.
	errBraceBoundSrc := "edition = \"2024\";\nexport message M {\n  123 { }\n}\n"
	errBraceBoundTree := syntax.Parse([]byte(errBraceBoundSrc), syntax.Options{File: "app/main.proto"})
	lbIdx := strings.Index(errBraceBoundSrc, "{ }")
	rbIdx := lbIdx + 2
	if got := resolveCursorContainment(errBraceBoundTree, lbIdx).blockKind; got != cst.KindMessageDecl {
		t.Fatalf("resolveCursorContainment at `|{` = %v, want KindMessageDecl", got)
	}
	if got := resolveCursorContainment(errBraceBoundTree, lbIdx+1).blockKind; got != cst.KindError {
		t.Fatalf("resolveCursorContainment at `{|` = %v, want KindError", got)
	}
	if got := resolveCursorContainment(errBraceBoundTree, rbIdx).blockKind; got != cst.KindError {
		t.Fatalf("resolveCursorContainment at `|}` = %v, want KindError", got)
	}
	if got := resolveCursorContainment(errBraceBoundTree, rbIdx+1).blockKind; got != cst.KindMessageDecl {
		t.Fatalf("resolveCursorContainment at `}|` = %v, want KindMessageDecl", got)
	}

	// Edition 2024+ `export` / `local` visibility starter vs Proto3 non-visibility identifier across newlines,
	// and unbraced block-header `KindError` (`service Svc`) vs non-block `KindError` (`package foo`) blank-line slot bounds.
	ed2024ExportNewline := "edition = \"2024\";\nexport\n  \n"
	ed2024ExportTree := syntax.Parse([]byte(ed2024ExportNewline), syntax.Options{File: "app/main.proto"})
	if ctx := analyzeCursor(ed2024ExportTree, strings.Index(ed2024ExportNewline, "\n  \n")+3); len(ctx.stmtToks) != 1 || ctx.stmtToks[0].Text() != "export" {
		t.Fatalf("Edition 2024 `export\\n  |` stmtToks = %+v, want [export]", ctx.stmtToks)
	}
	proto3ExportNewline := "syntax = \"proto3\";\nmessage M {\n  export\n  \n}\n"
	proto3ExportTree := syntax.Parse([]byte(proto3ExportNewline), syntax.Options{File: "app/main.proto"})
	if ctx := analyzeCursor(proto3ExportTree, strings.Index(proto3ExportNewline, "export\n  ")+len("export\n  ")); len(ctx.stmtToks) != 0 {
		t.Fatalf("Proto3 `export\\n  |` stmtToks = %+v, want empty", ctx.stmtToks)
	}
	unbracedServiceInMsg := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  export service Svc\n  \n}\n"
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(unbracedServiceInMsg), strings.Index(unbracedServiceInMsg, "export service Svc\n  ")+len("export service Svc\n  ")); ok {
		t.Fatalf("false-positive NextMessageFieldNumberInSource=%d on blank line under unbraced `export service Svc`", tag)
	}
	misplacedPackageInMsg := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  export package foo\n  \n}\n"
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(misplacedPackageInMsg), strings.Index(misplacedPackageInMsg, "export package foo\n  ")+len("export package foo\n  ")); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(blank line after misplaced `export package foo`) = (%d, %v), want (2, true)", tag, ok)
	}

	// Multiline `option (dep.v1.msg_box) = <\n  count: 1\n  |` and `\n  mes|` preserve `angleDepth > 0`
	// across `trimMultiLinePrefix` and blank-line cursor analysis, and recover once `>` closes.
	unclosedMultiLineOptAngleBlank := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    count: 1\n    \n}\n"
	optAngleBlankOff := strings.Index(unclosedMultiLineOptAngleBlank, "count: 1\n    ") + len("count: 1\n    ")
	optAngleBlankTree := syntax.Parse([]byte(unclosedMultiLineOptAngleBlank), syntax.Options{File: "app/main.proto"})
	if ctxOptAngle := analyzeCursor(optAngleBlankTree, optAngleBlankOff); len(ctxOptAngle.stmtToks) == 0 || ctxOptAngle.stmtToks[0].Text() != "option" {
		t.Fatalf("analyzeCursor(`option (...) = <\\n  count: 1\\n  |`).stmtToks = %+v, want rooted at 'option'", ctxOptAngle.stmtToks)
	}
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(unclosedMultiLineOptAngleBlank), optAngleBlankOff); ok {
		t.Fatalf("false-positive NextMessageFieldNumberInSource=%d inside unclosed multiline `option (...) = <`", tag)
	}
	if items, cErr := newSnap(unclosedMultiLineOptAngleBlank).Completions("app/main.proto", optAngleBlankOff); cErr != nil || len(items) != 0 {
		t.Fatalf("Completions(blank line inside unclosed multiline `option (...) = <`) = (%+v, %v), want empty", items, cErr)
	}

	unclosedFileOptAngleMes := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) = <\n  count: 1\n  mes\n"
	optAngleMesOff := strings.LastIndex(unclosedFileOptAngleMes, "mes") + len("mes")
	if items, cErr := newSnap(unclosedFileOptAngleMes).Completions("app/main.proto", optAngleMesOff); cErr != nil ||
		slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(file `option (...) = <\\n  count: 1\\n  mes|`) leaked 'message': (%+v, %v)", items, cErr)
	}
	closedFileOptAngleMes := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) = <\n  count: 1\n>\nmes\n"
	closedFileOptMesOff := strings.LastIndex(closedFileOptAngleMes, "mes") + len("mes")
	if items, cErr := newSnap(closedFileOptAngleMes).Completions("app/main.proto", closedFileOptMesOff); cErr != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(file `option (...) = <\\n  count: 1\\n>\\nmes|`) = (%+v, %v), want 'message'", items, cErr)
	}

	closedMultiLineOptAngle := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    count: 1\n  >\n  \n}\n"
	closedOptAngleBlankOff := strings.Index(closedMultiLineOptAngle, "  >\n  ") + len("  >\n  ")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(closedMultiLineOptAngle), closedOptAngleBlankOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(blank line after closed `option (...) = < ... >`) = (%d, %v), want (2, true)", tag, ok)
	}
	if items, cErr := newSnap(closedMultiLineOptAngle).Completions("app/main.proto", closedOptAngleBlankOff); cErr != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(blank line after closed `option (...) = < ... >`) = (%+v, %v), want field completions", items, cErr)
	}

	// `clampErrBrackAtNewline` also resets `angleDepth = 0` when clamping `123 [ { } = < 456` across a newline.
	fileErrBrackBraceThenAngle := "edition = \"2024\";\npackage app.v1;\n123 [ { } = < 456\nmes\n"
	fileErrBrackAngleMesOff := strings.LastIndex(fileErrBrackBraceThenAngle, "mes") + len("mes")
	if items, cErr := newSnap(fileErrBrackBraceThenAngle).Completions("app/main.proto", fileErrBrackAngleMesOff); cErr != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionKeyword && it.Label == "message" }) {
		t.Fatalf("Completions(file `123 [ { } = < 456\\nmes|`) = (%+v, %v), want 'message'", items, cErr)
	}
	msgErrBrackBraceThenAngleNextErr := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  123 [ { } = < 456\n  789\n}\n"
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(msgErrBrackBraceThenAngleNextErr), strings.Index(msgErrBrackBraceThenAngleNextErr, "789")+1); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(`123 [ { } = < 456\\n  7|89`) = (%d, %v), want (2, true)", tag, ok)
	}

	// Exact containment boundaries on two-node illegal blocks (`oneof { ... }`, `message\n  { ... }`, `optional enum Inner { ... }`):
	// header and `|{` / `}|` retain enclosing `cst.KindMessageDecl` with zero `fieldSlotMsg`, while `{|` .. `|}` enter `cst.KindError`.
	for _, twoNodeSrc := range []string{
		"syntax = \"proto3\";\nmessage Outer {\n  int32 a = 1;\n  oneof { int32 x = 2; }\n}\n",
		"edition = \"2024\";\nexport message Outer {\n  int32 a = 1;\n  message\n    { int32 x = 2; }\n}\n",
		"syntax = \"proto2\";\nmessage Outer {\n  optional int32 a = 1;\n  optional enum Inner { ZERO = 0; }\n}\n",
	} {
		trTN := syntax.Parse([]byte(twoNodeSrc), syntax.Options{File: "app/main.proto"})
		innerLB := strings.LastIndex(twoNodeSrc, "{")
		innerRB := strings.Index(twoNodeSrc[innerLB:], "}") + innerLB
		if contLB := resolveCursorContainment(trTN, innerLB); contLB.blockKind != cst.KindMessageDecl || !contLB.fieldSlotMsg.IsZero() {
			t.Fatalf("two-node at `|{`: cont=(%v, zero=%v), want (KindMessageDecl, true) in:\n%s", contLB.blockKind, contLB.fieldSlotMsg.IsZero(), twoNodeSrc)
		}
		if contIn := resolveCursorContainment(trTN, innerLB+1); contIn.blockKind != cst.KindError || !contIn.fieldSlotMsg.IsZero() {
			t.Fatalf("two-node at `{|`: cont=(%v, zero=%v), want (KindError, true) in:\n%s", contIn.blockKind, contIn.fieldSlotMsg.IsZero(), twoNodeSrc)
		}
		if contBeforeRB := resolveCursorContainment(trTN, innerRB); contBeforeRB.blockKind != cst.KindError || !contBeforeRB.fieldSlotMsg.IsZero() {
			t.Fatalf("two-node at `|}`: cont=(%v, zero=%v), want (KindError, true) in:\n%s", contBeforeRB.blockKind, contBeforeRB.fieldSlotMsg.IsZero(), twoNodeSrc)
		}
		if contAfterRB := resolveCursorContainment(trTN, innerRB+1); contAfterRB.blockKind != cst.KindMessageDecl || !contAfterRB.fieldSlotMsg.IsZero() {
			t.Fatalf("two-node at `}|`: cont=(%v, zero=%v), want (KindMessageDecl, true) in:\n%s", contAfterRB.blockKind, contAfterRB.fieldSlotMsg.IsZero(), twoNodeSrc)
		}
	}

	// Same-line and multi-line `option (...) = < ... >` (closed and unclosed, with `= <` and `=\n  <`,
	// and with nested `sub: { count: 1 }` splitting CST error siblings) across message and file scope.
	for _, tc := range []struct {
		name      string
		src       string
		spanStart string
		spanEnd   string
		closed    bool
	}{
		{
			name:      "msg_same_line_closed_angle_option",
			src:       "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) =   < count: 1 >\n  \n}\n",
			spanStart: "option (dep.v1.msg_box)",
			spanEnd:   "< count: 1 >",
			closed:    true,
		},
		{
			name:      "msg_newline_after_eq_closed_angle_option",
			src:       "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) =   \n    < count: 1 >\n  \n}\n",
			spanStart: "option (dep.v1.msg_box)",
			spanEnd:   "< count: 1 >",
			closed:    true,
		},
		{
			name:      "msg_nested_brace_closed_angle_option",
			src:       "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) =\n    <\n      sub: { count: 1 }, items: 2\n    >\n  \n}\n",
			spanStart: "option (dep.v1.msg_box)",
			spanEnd:   "    >",
			closed:    true,
		},
		{
			name:      "msg_same_line_unclosed_angle_option",
			src:       "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = < count: 1\n    \n}\n",
			spanStart: "option (dep.v1.msg_box)",
			spanEnd:   "    \n}",
			closed:    false,
		},
		{
			name:      "msg_newline_after_eq_unclosed_angle_option",
			src:       "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) =\n    <\n      count: 1\n    \n}\n",
			spanStart: "option (dep.v1.msg_box)",
			spanEnd:   "    \n}",
			closed:    false,
		},
		{
			name:      "msg_nested_brace_unclosed_angle_option",
			src:       "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }, items: 2\n    \n}\n",
			spanStart: "option (dep.v1.msg_box)",
			spanEnd:   "    \n}",
			closed:    false,
		},
	} {
		tr := syntax.Parse([]byte(tc.src), syntax.Options{File: "app/main.proto"})
		startOff := strings.Index(tc.src, tc.spanStart)
		endOff := strings.Index(tc.src, tc.spanEnd) + len(tc.spanEnd)
		if !tc.closed {
			endOff = strings.LastIndex(tc.src, "}")
		}
		for off := startOff; off <= endOff; off++ {
			if !resolveCursorContainment(tr, off).fieldSlotMsg.IsZero() {
				t.Fatalf("%s: resolveCursorContainment(off=%d %q).fieldSlotMsg non-zero inside option angle span",
					tc.name, off, tc.src[max(0, off-4):min(len(tc.src), off+4)])
			}
			if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(tc.src), off); ok {
				t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d at off=%d", tc.name, tag, off)
			}
		}
		if tc.closed {
			blankOff := strings.LastIndex(tc.src, ">\n  ") + len(">\n  ")
			if resolveCursorContainment(tr, blankOff).fieldSlotMsg.IsZero() {
				t.Fatalf("%s: resolveCursorContainment.fieldSlotMsg zero on blank line after closed `>`", tc.name)
			}
			if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(tc.src), blankOff); !ok || tag != 2 {
				t.Fatalf("%s: NextMessageFieldNumberInSource(blank line after `>`) = (%d, %v), want (2, true)", tc.name, tag, ok)
			}
			if items, cErr := newSnap(tc.src).Completions("app/main.proto", blankOff); cErr != nil ||
				!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
				t.Fatalf("%s: Completions(blank line after `>`) = (%+v, %v), want message field completions", tc.name, items, cErr)
			}
		} else {
			blankOff := strings.LastIndex(tc.src, "    \n}") + len("    ")
			if items, cErr := newSnap(tc.src).Completions("app/main.proto", blankOff); cErr != nil || len(items) != 0 {
				t.Fatalf("%s: Completions(blank line inside unclosed `<`) = (%+v, %v), want empty", tc.name, items, cErr)
			}
		}
	}

	// File-scope same-line, `=\n  <`, and nested `{ count: 1 }` angle-bracket options (closed vs unclosed).
	for _, tc := range []struct {
		name string
		src  string
		want bool
	}{
		{
			name: "file_same_line_closed_angle_option_then_mes",
			src:  "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) = < count: 1 >\nmes\n",
			want: true,
		},
		{
			name: "file_newline_after_eq_closed_angle_option_then_mes",
			src:  "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) =\n  < count: 1 >\nmes\n",
			want: true,
		},
		{
			name: "file_nested_brace_closed_angle_option_then_mes",
			src:  "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) = <\n  sub: { count: 1 }\n>\nmes\n",
			want: true,
		},
		{
			name: "file_same_line_unclosed_angle_option_then_mes",
			src:  "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) = < count: 1\nmes\n",
			want: false,
		},
		{
			name: "file_newline_after_eq_unclosed_angle_option_then_mes",
			src:  "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) =\n  <\n    count: 1\n  mes\n",
			want: false,
		},
		{
			name: "file_nested_brace_unclosed_angle_option_then_mes",
			src:  "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) = <\n  sub: { count: 1 }\n  count: 2\n  mes\n",
			want: false,
		},
	} {
		mesOff := strings.LastIndex(tc.src, "mes") + len("mes")
		items, cErr := newSnap(tc.src).Completions("app/main.proto", mesOff)
		if cErr != nil {
			t.Fatalf("%s: Completions error: %v", tc.name, cErr)
		}
		gotMes := slices.ContainsFunc(items, func(it CompletionItem) bool {
			return it.Kind == CompletionKeyword && it.Label == "message"
		})
		if gotMes != tc.want {
			t.Fatalf("%s: Completions contains 'message' = %v, want %v (items=%+v)", tc.name, gotMes, tc.want, items)
		}
	}

	// Standalone `;` (`KindEmptyDecl`) after nested `{ ... }` inside unclosed `option (...) = < ...`
	// suppresses `fieldSlotMsg` across leading trivia before `;` and recovers immediately after `;`.
	angleNestedBraceThenEmptySemi := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 } /*\n*/  ;\n}\n"
	beforeAngleSemiOff := strings.Index(angleNestedBraceThenEmptySemi, "*/  ;") + len("*/ ")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(angleNestedBraceThenEmptySemi), beforeAngleSemiOff); ok {
		t.Fatalf("false-positive NextMessageFieldNumberInSource=%d before `;` inside unclosed `option (...) = <`", tag)
	}
	afterAngleSemiOff := strings.Index(angleNestedBraceThenEmptySemi, "*/  ;") + len("*/  ;")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(angleNestedBraceThenEmptySemi), afterAngleSemiOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource after `;` closing `option (...) = <` = (%d, %v), want (2, true)", tag, ok)
	}

	// Column-0 `|int32 b = 2;` recovery immediately after `123 [\n`, `option (...) = <\n`, and `string a = 1 [\n`,
	// plus split compact options field-number suppression before `,` / `dep`.
	for _, col0Src := range []string{
		"edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  123 [\nint32 b = 2;\n}\n",
		"edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\nint32 b = 2;\n}\n",
		"edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  option (foo) =\nint32 b = 2;\n}\n",
		"edition = \"2024\";\npackage app.v1;\nexport message M {\n  string a = 1 [\nint32 b = 2;\n}\n",
	} {
		col0Off := strings.Index(col0Src, "\nint32 b = 2;") + 1
		trCol0 := syntax.Parse([]byte(col0Src), syntax.Options{File: "app/main.proto"})
		if resolveCursorContainment(trCol0, col0Off).fieldSlotMsg.IsZero() {
			t.Fatalf("column-0 `|int32 b = 2;` cleared fieldSlotMsg in:\n%s", col0Src)
		}
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(col0Src), col0Off); !ok || tag != 3 {
			t.Fatalf("NextMessageFieldNumberInSource(column-0 `|int32 b = 2;`) = (%d, %v), want (3, true) in:\n%s", tag, ok, col0Src)
		}
		if items, cErr := newSnap(col0Src).Completions("app/main.proto", col0Off); cErr != nil ||
			!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
			t.Fatalf("Completions(column-0 `|int32 b = 2;`) = (%+v, %v), want scalar type 'int32'", items, cErr)
		}
	}

	for _, splitCompactSrc := range []string{
		"edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  string id = 2 [(dep.v1.box) = < sub: { count: 1 }, items: ] >,\n    dep\n}\n",
		"edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  string id = 2 [(dep.v1.box) = < a: ], b: ] >,\n    dep\n}\n",
	} {
		depOff := strings.LastIndex(splitCompactSrc, "dep") + len("dep")
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(splitCompactSrc), depOff); ok {
			t.Fatalf("false-positive NextMessageFieldNumberInSource=%d on split compact option `dep|`", tag)
		}
	}

	// Boundary and negative controls for `outerStart`, `clampErrBrackAtNewline` on trailing `=`,
	// `canChildContinuePrevNode` on non-option `=`, and `isNewlineCompletedDecl`.
	leadingIndentBeforeBrack := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  [\n}\n"
	trLeadBrack := syntax.Parse([]byte(leadingIndentBeforeBrack), syntax.Options{File: "app/main.proto"})
	brackOff := strings.Index(leadingIndentBeforeBrack, "[")
	if resolveCursorContainment(trLeadBrack, brackOff-1).fieldSlotMsg.IsZero() {
		t.Fatalf("leading indent before `[` (` |[`) unexpectedly cleared fieldSlotMsg")
	}
	if !resolveCursorContainment(trLeadBrack, brackOff).fieldSlotMsg.IsZero() {
		t.Fatalf("at `|[` unexpectedly kept fieldSlotMsg")
	}

	optEqNonAngleThenBrack := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  option (foo) =\n    > [\n}\n"
	trOptNonAngle := syntax.Parse([]byte(optEqNonAngleThenBrack), syntax.Options{File: "app/main.proto"})
	gtOff := strings.Index(optEqNonAngleThenBrack, "> [")
	if resolveCursorContainment(trOptNonAngle, gtOff).fieldSlotMsg.IsZero() {
		t.Fatalf("`option (foo) =\\n    |> [` unexpectedly cleared fieldSlotMsg before `[`")
	}
	if !resolveCursorContainment(trOptNonAngle, gtOff+2).fieldSlotMsg.IsZero() {
		t.Fatalf("`option (foo) =\\n    > |[` unexpectedly kept fieldSlotMsg at `[`")
	}
	if ctxNA := analyzeCursor(trOptNonAngle, gtOff+1); len(ctxNA.stmtToks) != 1 || ctxNA.stmtToks[0].Text() != ">" {
		t.Fatalf("analyzeCursor(`option (foo) =\\n    >| [`).stmtToks = %+v, want [>]", ctxNA.stmtToks)
	}

	sameLineOptAngleBraceErr := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  option (dep.v1.msg_box) = < { } \n}\n"
	sameLineOptAngleBraceOff := strings.Index(sameLineOptAngleBraceErr, "{ } ") + len("{ } ")
	if items, cErr := newSnap(sameLineOptAngleBraceErr).Completions("app/main.proto", sameLineOptAngleBraceOff); cErr != nil || len(items) != 0 {
		t.Fatalf("Completions(`option (...) = < { } |`) = (%+v, %v), want empty on same line", items, cErr)
	}

	errBrackBraceEqNewlineAngle := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  123 [ { } =\n  < 456\n  789\n}\n"
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(errBrackBraceEqNewlineAngle), strings.Index(errBrackBraceEqNewlineAngle, "789")+1); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(`123 [ { } =\\n  < 456\\n  7|89`) = (%d, %v), want (2, true)", tag, ok)
	}

	reservedTrailingSpacesBeforeAngle := "edition = \"2024\";\nexport message M {\n  int32 a = 1;\n  reserved 5   \n< 123\n}\n"
	trResSpaces := syntax.Parse([]byte(reservedTrailingSpacesBeforeAngle), syntax.Options{File: "app/main.proto"})
	resSpaceOff := strings.Index(reservedTrailingSpacesBeforeAngle, "reserved 5   ") + len("reserved 5 ")
	if resolveCursorContainment(trResSpaces, resSpaceOff).fieldSlotMsg.IsZero() {
		t.Fatalf("trailing spaces after `reserved 5` before `\\n< 123` unexpectedly cleared fieldSlotMsg")
	}

	fieldEqNewlineAngle := "edition = \"2024\";\nexport message M {\n  int32 a =\n    < 123\n}\n"
	trFieldEqAngle := syntax.Parse([]byte(fieldEqNewlineAngle), syntax.Options{File: "app/main.proto"})
	angle123Off := strings.Index(fieldEqNewlineAngle, "123") + 1
	if ctxFA := analyzeCursor(trFieldEqAngle, angle123Off); len(ctxFA.stmtToks) > 0 && ctxFA.stmtToks[0].Text() == "int32" {
		t.Fatalf("analyzeCursor(`int32 a =\\n  < 1|23`) unexpectedly continued field decl across `<`: %+v", ctxFA.stmtToks)
	}

	unclosedExtCompactTree := syntax.Parse([]byte("edition = \"2024\";\nexport message M {\n  extensions 10 to 20 [\n    (dep.v1.ext_range_box)\n}\n"), syntax.Options{File: "app/main.proto"})
	var sawUnclosedExtDecl bool
	for ch := range unclosedExtCompactTree.Root().ChildNodes() {
		if ch.Kind() == cst.KindMessageDecl {
			for mch := range ch.ChildNodes() {
				if mch.Kind() == cst.KindExtensionsDecl {
					sawUnclosedExtDecl = true
					if isNewlineCompletedDecl(mch) {
						t.Fatalf("isNewlineCompletedDecl(unclosed `extensions 10 to 20 [`) = true, want false")
					}
				}
			}
		}
	}
	if !sawUnclosedExtDecl {
		t.Fatalf("missing KindExtensionsDecl in unclosedExtCompactTree")
	}
	if isNonFieldBlockStart(unclosedExtCompactTree.Root(), cst.Node{}, cst.Node{}, false) {
		t.Fatalf("isNonFieldBlockStart on empty nodes = true, want false")
	}

	// Keyword-named textformat fields (`string:`, `option:`, `message:`, `reserved:`) and comma-free
	// nested `{ count: 1 }` blocks followed by split textformat keys (`:`, `{`, `<`, `[`) or trailing
	// 1-token key stubs (`mes\n}`) inside `option (...) = < ... >` across message and file scopes.
	for _, tc := range []struct {
		name      string
		src       string
		spanStart string
		spanEnd   string
		closed    bool
	}{
		{
			name:      "msg_keyword_colon_fields_closed_angle_option",
			src:       "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    string: \"hello\"\n    option: 1\n    message: \"x\"\n    reserved: 1\n  >\n  \n}\n",
			spanStart: "option (dep.v1.msg_box)",
			spanEnd:   "  >",
			closed:    true,
		},
		{
			name:      "msg_keyword_colon_fields_unclosed_angle_option",
			src:       "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    string: \"hello\"\n    option: 1\n    message: \"x\"\n    reserved: 1\n    \n}\n",
			spanStart: "option (dep.v1.msg_box)",
			spanEnd:   "    \n}",
			closed:    false,
		},
		{
			name:      "msg_nested_brace_no_comma_then_items_closed_angle_option",
			src:       "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n    items: 2\n  >\n  \n}\n",
			spanStart: "option (dep.v1.msg_box)",
			spanEnd:   "  >",
			closed:    true,
		},
		{
			name:      "msg_nested_brace_no_comma_then_items_unclosed_angle_option",
			src:       "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n    items: 2\n    \n}\n",
			spanStart: "option (dep.v1.msg_box)",
			spanEnd:   "    \n}",
			closed:    false,
		},
		{
			name:      "msg_nested_brace_no_comma_blank_only_unclosed_angle_option",
			src:       "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n    \n}\n",
			spanStart: "option (dep.v1.msg_box)",
			spanEnd:   "    \n}",
			closed:    false,
		},
		{
			name:      "msg_nested_brace_then_keyword_and_colonless_keys_closed_angle_option",
			src:       "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n    message: { count: 1 }\n    sub { count: 1 }\n    subs [{ count: 1 }]\n    a: { count: 1 }\n    sub < count: 1 >\n    oneof: 1\n  >\n  \n}\n",
			spanStart: "option (dep.v1.msg_box)",
			spanEnd:   "  >",
			closed:    true,
		},
		{
			name:      "msg_nested_brace_col0_items_unclosed_angle_option",
			src:       "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\nitems: 2\n    \n}\n",
			spanStart: "option (dep.v1.msg_box)",
			spanEnd:   "    \n}",
			closed:    false,
		},
	} {
		tr := syntax.Parse([]byte(tc.src), syntax.Options{File: "app/main.proto"})
		snap := newSnap(tc.src)
		startOff := strings.Index(tc.src, tc.spanStart)
		endOff := strings.Index(tc.src, tc.spanEnd) + len(tc.spanEnd)
		if !tc.closed {
			endOff = strings.LastIndex(tc.src, "}")
		}
		for off := startOff; off <= endOff; off++ {
			if !resolveCursorContainment(tr, off).fieldSlotMsg.IsZero() {
				t.Fatalf("%s: resolveCursorContainment(off=%d %q).fieldSlotMsg non-zero inside option angle span",
					tc.name, off, tc.src[max(0, off-4):min(len(tc.src), off+4)])
			}
			if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(tc.src), off); ok {
				t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d at off=%d", tc.name, tag, off)
			}
		}
		if itemsIdx := strings.Index(tc.src, "items: 2"); itemsIdx >= 0 {
			for off := max(startOff, itemsIdx-2); off <= itemsIdx+len("items: 2"); off++ {
				if items, cErr := snap.Completions("app/main.proto", off); cErr != nil || len(items) != 0 {
					t.Fatalf("%s: Completions(off=%d on `items: 2`) = (%+v, %v), want empty", tc.name, off, items, cErr)
				}
			}
		}
		if tc.closed {
			blankOff := strings.LastIndex(tc.src, ">\n  ") + len(">\n  ")
			if resolveCursorContainment(tr, blankOff).fieldSlotMsg.IsZero() {
				t.Fatalf("%s: resolveCursorContainment.fieldSlotMsg zero on blank line after closed `>`", tc.name)
			}
			if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(tc.src), blankOff); !ok || tag != 2 {
				t.Fatalf("%s: NextMessageFieldNumberInSource(blank line after `>`) = (%d, %v), want (2, true)", tc.name, tag, ok)
			}
			if items, cErr := snap.Completions("app/main.proto", blankOff); cErr != nil ||
				!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
				t.Fatalf("%s: Completions(blank line after `>`) = (%+v, %v), want message field completions", tc.name, items, cErr)
			}
		} else {
			blankOff := strings.LastIndex(tc.src, "    \n}") + len("    ")
			if items, cErr := snap.Completions("app/main.proto", blankOff); cErr != nil || len(items) != 0 {
				t.Fatalf("%s: Completions(blank line inside unclosed `<`) = (%+v, %v), want empty", tc.name, items, cErr)
			}
		}
	}

	// Trailing 1-token key prefix (`mes`) inside unclosed `option (...) = < ...` in both message and file scope.
	for _, msgStubSrc := range []string{
		"edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    count: 1\n    mes\n}\n",
		"edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    option: 1\n    mes\n}\n",
		"edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n    mes\n}\n",
		"edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\nmes\n}\n",
	} {
		trStub := syntax.Parse([]byte(msgStubSrc), syntax.Options{File: "app/main.proto"})
		optStart := strings.Index(msgStubSrc, "option (dep.v1.msg_box)")
		closeBrace := strings.LastIndex(msgStubSrc, "}")
		for off := optStart; off <= closeBrace; off++ {
			if !resolveCursorContainment(trStub, off).fieldSlotMsg.IsZero() {
				t.Fatalf("message trailing stub: non-zero fieldSlotMsg at off=%d in:\n%s", off, msgStubSrc)
			}
			if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(msgStubSrc), off); ok {
				t.Fatalf("message trailing stub: false-positive NextMessageFieldNumberInSource=%d at off=%d in:\n%s", tag, off, msgStubSrc)
			}
		}
		mesEnd := strings.LastIndex(msgStubSrc, "mes") + len("mes")
		if items, cErr := newSnap(msgStubSrc).Completions("app/main.proto", mesEnd); cErr != nil || len(items) != 0 {
			t.Fatalf("message trailing stub: Completions(mes|) = (%+v, %v), want empty in:\n%s", items, cErr, msgStubSrc)
		}
	}

	for _, fileStub := range []struct {
		name string
		src  string
		want bool
	}{
		{
			name: "file_keyword_colon_fields_closed_angle_then_mes",
			src:  "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) = <\n  string: \"hello\"\n  option: 1\n  message: \"x\"\n>\nmes\n",
			want: true,
		},
		{
			name: "file_option_colon_unclosed_angle_then_mes",
			src:  "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) = <\n  option: 1\n  mes\n",
			want: false,
		},
		{
			name: "file_nested_brace_immediately_then_mes_unclosed_angle",
			src:  "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) = <\n  sub: { count: 1 }\n  mes\n",
			want: false,
		},
		{
			name: "file_nested_brace_then_message_kw_unclosed_angle",
			src:  "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) = <\n  sub: { count: 1 }\n  message\n",
			want: false,
		},
	} {
		target := "mes"
		if strings.HasSuffix(fileStub.src, "message\n") {
			target = "message"
		}
		off := strings.LastIndex(fileStub.src, target) + len(target)
		items, cErr := newSnap(fileStub.src).Completions("app/main.proto", off)
		if cErr != nil {
			t.Fatalf("%s: Completions error: %v", fileStub.name, cErr)
		}
		gotMes := slices.ContainsFunc(items, func(it CompletionItem) bool {
			return it.Kind == CompletionKeyword && it.Label == "message"
		})
		if gotMes != fileStub.want {
			t.Fatalf("%s: Completions contains 'message' = %v, want %v (items=%+v)", fileStub.name, gotMes, fileStub.want, items)
		}
	}

	// Negative controls:
	// 1. Multi-token declarations (even after a 1-token stub inside `<`) after nested `{ count: 1 }`
	//    inside unclosed `option (...) = <` escape cleanly while keeping the 1-token stub inside `<`.
	escapeAfterNestedBrace := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n  int32 b = 2;\n}\n"
	bFieldOff := strings.Index(escapeAfterNestedBrace, "int32 b = 2;")
	if resolveCursorContainment(syntax.Parse([]byte(escapeAfterNestedBrace), syntax.Options{File: "app/main.proto"}), bFieldOff).fieldSlotMsg.IsZero() {
		t.Fatal("multi-token `int32 b = 2;` after unclosed `< sub: { count: 1 }` unexpectedly cleared fieldSlotMsg")
	}
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(escapeAfterNestedBrace), bFieldOff); !ok || tag != 3 {
		t.Fatalf("NextMessageFieldNumberInSource(`|int32 b = 2;` after `< sub: { count: 1 }`) = (%d, %v), want (3, true)", tag, ok)
	}
	stubBeforeNextField := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n  mes\n  int32 b = 2;\n}\n"
	stubBeforeNextSnap := newSnap(stubBeforeNextField)
	stubMesEndOff := strings.Index(stubBeforeNextField, "\n  mes\n") + len("\n  mes")
	if items, cErr := stubBeforeNextSnap.Completions("app/main.proto", stubMesEndOff); cErr != nil || len(items) != 0 {
		t.Fatalf("Completions(`mes|` inside unclosed `<` before `int32 b = 2;`) = (%+v, %v), want empty", items, cErr)
	}
	stubBFieldOff := strings.Index(stubBeforeNextField, "int32 b = 2;")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(stubBeforeNextField), stubBFieldOff); !ok || tag != 3 {
		t.Fatalf("NextMessageFieldNumberInSource(`|int32 b = 2;` after `< ... mes`) = (%d, %v), want (3, true)", tag, ok)
	}

	// 2. Stray `123 [ { } = < { } export\n  : 1` (1-token KindError ident before newline `: 1`) clamps across newline.
	errBrackAngleSameLineExport := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  123 [ { } = < { } export\n  : 1\n}\n"
	errExportColonOff := strings.Index(errBrackAngleSameLineExport, ": 1") + 2
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(errBrackAngleSameLineExport), errExportColonOff); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(`123 [ { } = < { } export\\n  : |1`) = (%d, %v), want (2, true)", tag, ok)
	}

	// 3. Unclosed `option (foo) = <\n  sub: { count: 1 } =\n  option\n}` stays wrapped in one unclosed `KindOptionDecl`.
	eqBeforeSplitIdentTree := syntax.Parse([]byte("edition = \"2024\";\nexport message M {\n  option (foo) = <\n    sub: { count: 1 } =\n    option\n}\n"), syntax.Options{File: "app/main.proto"})
	for ch := range eqBeforeSplitIdentTree.Root().ChildNodes() {
		if ch.Kind() == cst.KindMessageDecl {
			var optDecls []cst.Node
			for mch := range ch.ChildNodes() {
				if mch.Kind() == cst.KindOptionDecl {
					optDecls = append(optDecls, mch)
				}
			}
			if len(optDecls) != 1 || !nodeHasUnclosedDelimiter(optDecls[0]) {
				t.Fatalf("expected 1 unclosed KindOptionDecl for `option (foo) = < ... option`, got %d", len(optDecls))
			}
		}
	}

	// 4. Column-0 key stub (`<\nmes\n}`) stops `descendCursorBlock` on `KindOptionDecl` with cleared
	//    `fieldSlotMsg`, and closed error angle `123 = < > { } ` / `123 = < { } > = <` resets `errAngle`
	//    and `errSawBrace` on `>`.
	col0SplitStub := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\nmes\n}\n"
	trCol0Stub := syntax.Parse([]byte(col0SplitStub), syntax.Options{File: "app/main.proto"})
	col0Cont, _, _, col0StubBrack := descendCursorBlock(trCol0Stub, "app.v1", strings.Index(col0SplitStub, "\nmes")+1, nil, nil)
	if !col0Cont.fieldSlotMsg.IsZero() || len(col0StubBrack) != 3 {
		t.Fatalf("descendCursorBlock(column-0 `|\\nmes` inside `<`) = (fieldSlotZero=%v, len=%d), want (true, 3)", col0Cont.fieldSlotMsg.IsZero(), len(col0StubBrack))
	}

	closedErrAngleThenBraceSameLine := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  123 = < > { } \n}\n"
	if items, cErr := newSnap(closedErrAngleThenBraceSameLine).Completions("app/main.proto", strings.Index(closedErrAngleThenBraceSameLine, "{ } ")+len("{ } ")); cErr != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(`123 = < > { } |`) = (%+v, %v), want message field completions", items, cErr)
	}
	reopenedErrAngleAfterBrace := "edition = \"2024\";\npackage app.v1;\nexport message M {\n  int32 a = 1;\n  123 = < { } > = <\n  \n}\n"
	reopenedErrAngleBlankOff := strings.Index(reopenedErrAngleAfterBrace, "= <\n  ") + len("= <\n  ")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(reopenedErrAngleAfterBrace), reopenedErrAngleBlankOff); ok {
		t.Fatalf("false-positive NextMessageFieldNumberInSource=%d inside reopened `123 = < { } > = <`", tag)
	}

	// Nested `extend Target { optional int32 ext = 100; }|` inside `message Outer` clears `fieldSlotMsg`
	// through `rb.Span().End` and restores `Outer` on the following line.
	nestedExtendInMsg := "syntax = \"proto2\";\nmessage Target { extensions 100 to 199; }\nmessage Outer {\n  optional int32 a = 1;\n  extend Target { optional int32 ext = 100; }\n  \n}\n"
	trNestedExt := syntax.Parse([]byte(nestedExtendInMsg), syntax.Options{File: "app/main.proto"})
	extStart := strings.Index(nestedExtendInMsg, "extend Target")
	extCloseEnd := strings.Index(nestedExtendInMsg, "100; }") + len("100; }")
	for off := extStart; off <= extCloseEnd; off++ {
		if !resolveCursorContainment(trNestedExt, off).fieldSlotMsg.IsZero() {
			t.Fatalf("nested extend inside message: non-zero fieldSlotMsg at off=%d (%q)",
				off, nestedExtendInMsg[max(0, off-6):min(len(nestedExtendInMsg), off+4)])
		}
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(nestedExtendInMsg), off); ok {
			t.Fatalf("nested extend inside message: false-positive NextMessageFieldNumberInSource=%d at off=%d", tag, off)
		}
	}
	afterNestedExtBlank := extCloseEnd + len("\n  ")
	if resolveCursorContainment(trNestedExt, afterNestedExtBlank).fieldSlotMsg.IsZero() {
		t.Fatal("blank line after nested extend inside message unexpectedly cleared fieldSlotMsg")
	}
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(nestedExtendInMsg), afterNestedExtBlank); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(blank line after nested extend) = (%d, %v), want (2, true)", tag, ok)
	}

	// Closed and unclosed `< ... >` options with interior `{ count: 1 }` followed by 1-token stubs
	// (`mes`, `res`, `rpc`, `option`, `message`, `mes` before `count: 2`), nested
	// `< inner: { count: 1 }\n  mes\n>`, and textformat lookalikes (`map < count: 1 >`, `optional` before `count: 2`,
	// `export` before `message: "hi"`) across all scopes, paired with escaping `map<string, int32>` and `optional int32`.
	for _, tc := range []struct {
		name       string
		src        string
		probeSub   string
		forbidKind CompletionKind
		forbidLbl  string
	}{
		{
			name:       "message_brace_then_mes_before_close_angle",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n    mes\n  >;\n}\n",
			probeSub:   "    mes",
			forbidKind: CompletionKeyword,
			forbidLbl:  "message",
		},
		{
			name:       "enum_brace_then_res_before_close_angle",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport enum E {\n  ZERO = 0;\n  option (dep.v1.enum_box) = <\n    sub: { count: 1 }\n    res\n  >;\n}\n",
			probeSub:   "    res",
			forbidKind: CompletionKeyword,
			forbidLbl:  "reserved",
		},
		{
			name:       "service_brace_then_rpc_before_close_angle",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message Req {}\nservice Svc {\n  option (dep.v1.svc_box) = <\n    sub: { count: 1 }\n    rpc\n  >;\n}\n",
			probeSub:   "    rpc",
			forbidKind: CompletionKeyword,
			forbidLbl:  "rpc",
		},
		{
			name:       "method_brace_then_option_before_close_angle",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message Req {}\nservice Svc {\n  rpc Call(Req) returns (Req) {\n    option (dep.v1.meth_box) = <\n      sub: { count: 1 }\n      option\n    >;\n  }\n}\n",
			probeSub:   "      option",
			forbidKind: CompletionKeyword,
			forbidLbl:  "option",
		},
		{
			name:       "file_brace_then_message_before_close_angle",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\noption (dep.v1.file_tag) = <\n  sub: { count: 1 }\n  message\n>;\n",
			probeSub:   "  message",
			forbidKind: CompletionKeyword,
			forbidLbl:  "message",
		},
		{
			name:       "message_brace_then_mes_then_count_closed",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n    mes\n    count: 2\n  >;\n}\n",
			probeSub:   "    mes",
			forbidKind: CompletionKeyword,
			forbidLbl:  "message",
		},
		{
			name:       "message_brace_then_mes_then_count_unclosed_trailing_blank",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n    mes\n    count: 2\n    \n}\n",
			probeSub:   "count: 2\n    ",
			forbidKind: CompletionScalarType,
			forbidLbl:  "int32",
		},
		{
			name:       "nested_inner_angle_closed_outer_angle_unclosed_blank",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    < inner: { count: 1 }\n      mes\n    >\n    \n}\n",
			probeSub:   "    >\n    ",
			forbidKind: CompletionScalarType,
			forbidLbl:  "int32",
		},
		{
			name:       "map_space_angle_lookalike_stays_inside_unclosed_angle",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n    map < count: 1 >\n    \n}\n",
			probeSub:   "map < count: 1 >\n    ",
			forbidKind: CompletionScalarType,
			forbidLbl:  "int32",
		},
		{
			name:       "optional_newline_count_colon_stays_inside_unclosed_angle",
			src:        "syntax = \"proto2\";\npackage app.v1;\nimport \"dep/opts.proto\";\nmessage M {\n  optional int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n    optional\n    count: 2\n    \n}\n",
			probeSub:   "count: 2\n    ",
			forbidKind: CompletionKeyword,
			forbidLbl:  "optional",
		},
		{
			name:       "edition_2024_export_newline_message_colon_stays_inside_unclosed_angle",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n    export\n    message: \"hi\"\n    \n}\n",
			probeSub:   "message: \"hi\"\n    ",
			forbidKind: CompletionScalarType,
			forbidLbl:  "int32",
		},
		{
			name:       "compact_unclosed_angle_after_brace_suppresses_field_options",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [(dep.v1.box) = <\n    sub: { count: 1 }\n    , dep\n}\n",
			probeSub:   ", dep",
			forbidKind: CompletionOption,
			forbidLbl:  "deprecated",
		},
	} {
		off := strings.Index(tc.src, tc.probeSub) + len(tc.probeSub)
		items, cErr := newSnap(tc.src).Completions("app/main.proto", off)
		if cErr != nil {
			t.Fatalf("%s: Completions error: %v", tc.name, cErr)
		}
		if slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == tc.forbidKind && it.Label == tc.forbidLbl }) {
			t.Fatalf("%s: Completions leaked %q: %+v", tc.name, tc.forbidLbl, items)
		}
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(tc.src), off); ok {
			t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d at off=%d", tc.name, tag, off)
		}
	}

	// Paired positive controls: `map<string, int32>` and `optional int32` fields escape unclosed `<`,
	// and `[123 = < { }\n  , dep\n}` clamps error `<` inside compact options so `, dep|` offers `deprecated`.
	escapeMapAndOptional := "syntax = \"proto2\";\npackage app.v1;\nimport \"dep/opts.proto\";\nmessage M {\n  optional int32 a = 1;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n  map<string, int32> m = 2;\n  option (dep.v1.msg_box) = <\n    sub: { count: 1 }\n  optional int32 b = 3;\n}\n"
	for _, want := range []struct {
		needle string
		tag    int32
	}{
		{needle: "map<string, int32> m = 2;", tag: 4},
		{needle: "optional int32 b = 3;", tag: 4},
	} {
		off := strings.Index(escapeMapAndOptional, want.needle) + 3
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(escapeMapAndOptional), off); !ok || tag != want.tag {
			t.Fatalf("NextMessageFieldNumberInSource(%q) = (%d, %v), want (%d, true)", want.needle, tag, ok, want.tag)
		}
	}
	errAngleInsideCompactSrc := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [123 = < { }\n    , dep\n}\n"
	errAngleCompactDepOff := strings.Index(errAngleInsideCompactSrc, ", dep") + len(", dep")
	if items, cErr := newSnap(errAngleInsideCompactSrc).Completions("app/main.proto", errAngleCompactDepOff); cErr != nil ||
		!slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Label == "deprecated" }) {
		t.Fatalf("Completions(`[123 = < { }\\n  , dep|`) = (%+v, %v), want 'deprecated'", items, cErr)
	}

	// Inter-sibling blank-line bound (`interChildBoundEnd`): blank line `"    |\n"` (and empty `"\n"`)
	// strictly above `int32 b = 2` blocks `fieldSlotMsg` under incomplete headers and unclosed
	// `<` / `[` options, while every column on `b`'s own line (including 0 blank lines `""`, both
	// indented `"|  int32 b = 2"` and unindented `"|int32 b = 2"`) remains unblocked.
	for _, hdr := range []struct {
		name   string
		header string
	}{
		{name: "export_service_svc", header: "  export service Svc"},
		{name: "export_service_svc_braced", header: "  export service Svc {"},
		{name: "message_sub", header: "  message Sub"},
		{name: "enum_e", header: "  enum E"},
		{name: "oneof_u", header: "  oneof u"},
		{name: "extend_m", header: "  extend M"},
		{name: "unclosed_angle_option", header: "  option (dep.v1.msg_box) = <\n    sub: { count: 1 }"},
		{name: "unclosed_angle_option_with_semi", header: "  option (dep.v1.msg_box) = <\n    count: 1;\n    sub: { count: 1 }"},
		{name: "unclosed_compact_open_brack", header: "  string id = 1 ["},
		{name: "unclosed_compact_comma_ident", header: "  string id = 4 [\n    (dep.v1.box) { count: 1 },\n    json_"},
	} {
		if hdr.name == "export_service_svc_braced" {
			// In real `.proto` text `export service Svc {` consumes until `}`, so verify closed
			// `export service Svc { }` here while synthetic unclosed `{` is verified right below.
			hdr.header = "  export service Svc { }"
		}
		for _, blankLine := range []string{"", "    \n", "\n"} {
			for _, bIndent := range []string{"  ", ""} {
				bLine := bIndent + "int32 b = 2;"
				src := fmt.Sprintf("edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n%s\n%s%s\n}\n", hdr.header, blankLine, bLine)
				tr := syntax.Parse([]byte(src), syntax.Options{File: "app/main.proto"})
				bLineStart := strings.Index(src, bLine+"\n}\n")
				if len(blankLine) > 0 {
					blankStart := bLineStart - len(blankLine)
					blankEnd := bLineStart - 1
					for off := blankStart; off <= blankEnd; off++ {
						if hdr.name == "export_service_svc_braced" {
							continue
						}
						if !resolveCursorContainment(tr, off).fieldSlotMsg.IsZero() {
							t.Fatalf("%s (blank=%q, indent=%q): non-zero fieldSlotMsg on blank line at off=%d", hdr.name, blankLine, bIndent, off)
						}
						if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), off); ok {
							t.Fatalf("%s (blank=%q, indent=%q): false-positive NextMessageFieldNumberInSource=%d on blank line at off=%d", hdr.name, blankLine, bIndent, tag, off)
						}
					}
				}
				wantNext := int32(3)
				if strings.Contains(hdr.header, "= 4") {
					wantNext = 5
				}
				for col := 0; col <= len(bIndent); col++ {
					bOff := bLineStart + col
					if resolveCursorContainment(tr, bOff).fieldSlotMsg.IsZero() {
						t.Fatalf("%s (blank=%q, indent=%q): zero fieldSlotMsg on `b` line at col=%d", hdr.name, blankLine, bIndent, col)
					}
					if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(src), bOff); !ok || tag != wantNext {
						t.Fatalf("%s (blank=%q, indent=%q): NextMessageFieldNumberInSource(col=%d) = (%d, %v), want (%d, true)",
							hdr.name, blankLine, bIndent, col, tag, ok, wantNext)
					}
				}
			}
		}
	}

	// Semicolon field separators inside closed, nested, compact, and unclosed `= < ... >` option aggregates,
	// paired with trailing-semicolon option escape before `int32 b = 2;`.
	for _, tc := range []struct {
		name       string
		src        string
		probeSub   string
		forbidKind CompletionKind
		forbidLbl  string
	}{
		{
			name:       "closed_angle_with_semicolon_separators_and_mes_stub",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    count: 1;\n    option: 2;\n    reserved: 3;\n    enum: 4;\n    mes\n  >;\n}\n",
			probeSub:   "    mes",
			forbidKind: CompletionKeyword,
			forbidLbl:  "message",
		},
		{
			name:       "nested_angle_with_semicolon_separators",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = < inner: < count: 1; items: 2 > >;\n}\n",
			probeSub:   "items: 2",
			forbidKind: CompletionScalarType,
			forbidLbl:  "int32",
		},
		{
			name:       "compact_angle_with_semicolon_separators",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1 [(dep.v1.box) = < count: 1; option: 2 >];\n}\n",
			probeSub:   "option: 2",
			forbidKind: CompletionOption,
			forbidLbl:  "deprecated",
		},
		{
			name:       "unclosed_angle_with_semicolon_separators_blocks_trailing_blank",
			src:        "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    count: 1;\n    items: 2\n    \n}\n",
			probeSub:   "items: 2\n    ",
			forbidKind: CompletionScalarType,
			forbidLbl:  "int32",
		},
	} {
		off := strings.Index(tc.src, tc.probeSub) + len(tc.probeSub)
		items, cErr := newSnap(tc.src).Completions("app/main.proto", off)
		if cErr != nil {
			t.Fatalf("%s: Completions error: %v", tc.name, cErr)
		}
		if slices.ContainsFunc(items, func(it CompletionItem) bool { return it.Kind == tc.forbidKind && it.Label == tc.forbidLbl }) {
			t.Fatalf("%s: Completions leaked %q: %+v", tc.name, tc.forbidLbl, items)
		}
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(tc.src), off); ok {
			t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d at off=%d", tc.name, tag, off)
		}
	}

	pairedTrailingSemiSrc := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  int32 a = 1;\n  option (dep.v1.msg_box) = <\n    count: 1;\n  int32 b = 2;\n}\n"
	for _, col := range []int{0, 1, 2} {
		bOff := strings.Index(pairedTrailingSemiSrc, "  int32 b = 2;") + col
		if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(pairedTrailingSemiSrc), bOff); !ok || tag != 3 {
			t.Fatalf("NextMessageFieldNumberInSource(after `option (...) = <\\n  count: 1;`, col=%d) = (%d, %v), want (3, true)", col, tag, ok)
		}
	}
	compactUnclosedAngleTrailingSemi := "edition = \"2024\";\npackage app.v1;\nimport \"dep/opts.proto\";\nexport message M {\n  string id = 1 [(dep.v1.box) = < count: 1 ];\n  \n}\n"
	afterCompactSemiBlank := strings.Index(compactUnclosedAngleTrailingSemi, "];\n  ") + len("];\n  ")
	if tag, ok := NextMessageFieldNumberInSource("app/main.proto", []byte(compactUnclosedAngleTrailingSemi), afterCompactSemiBlank); !ok || tag != 2 {
		t.Fatalf("NextMessageFieldNumberInSource(blank line after `[(dep.v1.box) = < count: 1 ];`) = (%d, %v), want (2, true)", tag, ok)
	}

	// Direct unit verification of `isInteriorAngleOptionSemi`, `outerDelimScanner` semicolon transitions,
	// and `interChildBoundEnd` boundary conditions.
	if isInteriorAngleOptionSemi(cst.Token{}) {
		t.Fatal("isInteriorAngleOptionSemi(zero token) = true, want false")
	}
	bareErrRoot := cst.NewRoot(cst.NewGreenNode(cst.KindError, []cst.GreenElement{
		cst.TokenElement(cst.NewGreenToken(token.KindSymbol, ";", nil, nil)),
	}))
	bareErrSemi, _ := bareErrRoot.FirstToken()
	if isInteriorAngleOptionSemi(bareErrSemi) {
		t.Fatal("isInteriorAngleOptionSemi(root KindError semicolon) = true, want false")
	}
	msgLitUnderOptRoot := cst.NewRoot(cst.NewGreenNode(cst.KindOptionDecl, []cst.GreenElement{
		cst.NodeElement(cst.NewGreenNode(cst.KindMessageLiteral, []cst.GreenElement{
			cst.TokenElement(cst.NewGreenToken(token.KindSymbol, ";", nil, nil)),
		})),
	}))
	msgLitSemi, _ := msgLitUnderOptRoot.FirstToken()
	if isInteriorAngleOptionSemi(msgLitSemi) {
		t.Fatal("isInteriorAngleOptionSemi(KindOptionDecl -> KindMessageLiteral semicolon) = true, want false")
	}
	optErrSemiRoot := cst.NewRoot(cst.NewGreenNode(cst.KindOptionAssign, []cst.GreenElement{
		cst.NodeElement(cst.NewGreenNode(cst.KindError, []cst.GreenElement{
			cst.TokenElement(cst.NewGreenToken(token.KindSymbol, "(", nil, nil)),
			cst.TokenElement(cst.NewGreenToken(token.KindSymbol, ";", nil, nil)),
		})),
	}))
	var optAssignToks []cst.Token
	for tk := range optErrSemiRoot.Tokens() {
		optAssignToks = append(optAssignToks, tk)
	}
	if !isInteriorAngleOptionSemi(optAssignToks[1]) {
		t.Fatal("isInteriorAngleOptionSemi(KindOptionAssign -> KindError semicolon) = false, want true")
	}
	// At angleDepth == 0, semicolon resets compactDepth even if parent is KindOptionAssign -> KindError.
	scanZeroAngle := newOuterDelimScanner(childBrackState{compactDepth: 1})
	scanZeroAngle.step(optAssignToks[0])
	scanZeroAngle.step(optAssignToks[1])
	if scanZeroAngle.brackState != (childBrackState{}) || scanZeroAngle.parenDepth != 0 {
		t.Fatalf("outerDelimScanner(angleDepth=0 semicolon) = (%+v, paren=%d), want zero", scanZeroAngle.brackState, scanZeroAngle.parenDepth)
	}
	// At errAngle == true, semicolon resets brackState even if parent is KindOptionAssign -> KindError.
	scanErrAngle := newOuterDelimScanner(childBrackState{compactDepth: 1, angleDepth: 1, errAngle: true})
	scanErrAngle.step(optAssignToks[0])
	scanErrAngle.step(optAssignToks[1])
	if scanErrAngle.brackState != (childBrackState{}) || scanErrAngle.parenDepth != 0 {
		t.Fatalf("outerDelimScanner(errAngle=true semicolon) = (%+v, paren=%d), want zero", scanErrAngle.brackState, scanErrAngle.parenDepth)
	}
	// At angleDepth > 0 && !errAngle, interior semicolon resets parenDepth while preserving compactDepth & angleDepth.
	scanOptAngle := newOuterDelimScanner(childBrackState{compactDepth: 1, angleDepth: 1})
	scanOptAngle.step(optAssignToks[0])
	if scanOptAngle.parenDepth != 1 {
		t.Fatalf("outerDelimScanner parenDepth after `(` = %d, want 1", scanOptAngle.parenDepth)
	}
	scanOptAngle.step(optAssignToks[1])
	if scanOptAngle.brackState.compactDepth != 1 || scanOptAngle.brackState.angleDepth != 1 || scanOptAngle.parenDepth != 0 {
		t.Fatalf("outerDelimScanner(interior angle semicolon) = (%+v, paren=%d), want compact=1 angle=1 paren=0",
			scanOptAngle.brackState, scanOptAngle.parenDepth)
	}
	if got := interChildBoundEnd(nil, 0, 7, optErrSemiRoot, 99); got != 7 {
		t.Fatalf("interChildBoundEnd(nil LineIndex, fsEnd=7, nextFS=0) = %d, want 7", got)
	}
	sameLineRoot := cst.NewRoot(cst.NewGreenNode(cst.KindMessageDecl, []cst.GreenElement{
		cst.TokenElement(cst.NewGreenToken(token.KindIdent, "a", nil, []cst.GreenTrivia{cst.NewGreenTrivia(token.TriviaWhitespace, " ")})),
		cst.NodeElement(cst.NewGreenNode(cst.KindFieldDecl, []cst.GreenElement{
			cst.TokenElement(cst.NewGreenToken(token.KindIdent, "b", nil, nil)),
		})),
	}))
	var sameLineNext cst.Node
	for sub := range sameLineRoot.ChildNodes() {
		sameLineNext = sub
	}
	if got := interChildBoundEnd(span.NewLineIndex([]byte("a b")), 1, 1, sameLineNext, 99); got != 2 {
		t.Fatalf("interChildBoundEnd(same line, fsEnd=1 < nextFS=2) = %d, want 2", got)
	}

	// Direct `checkTwoNodeIllegalBlock` + `interChildBoundEnd` verification on a synthetic two-node
	// unclosed `{` error block across 0, 1-empty, and 1-indented blank lines and indented/unindented `FieldDecl`.
	for _, blankLine := range []string{"", "    \n", "\n"} {
		for _, bIndent := range []string{"  ", ""} {
			synthSrc := "export\nservice Svc {\n" + blankLine + bIndent + "int32 b = 2;\n"
			synthLI := span.NewLineIndex([]byte(synthSrc))
			tokExport := cst.NewGreenToken(token.KindIdent, "export", nil, []cst.GreenTrivia{cst.NewGreenTrivia(token.TriviaNewline, "\n")})
			tokSvc := cst.NewGreenToken(token.KindIdent, "service", nil, []cst.GreenTrivia{cst.NewGreenTrivia(token.TriviaWhitespace, " ")})
			tokName := cst.NewGreenToken(token.KindIdent, "Svc", nil, []cst.GreenTrivia{cst.NewGreenTrivia(token.TriviaWhitespace, " ")})
			tokLB := cst.NewGreenToken(token.KindSymbol, "{", nil, []cst.GreenTrivia{cst.NewGreenTrivia(token.TriviaNewline, "\n")})
			var leadTrivia []cst.GreenTrivia
			if blankLine == "    \n" {
				leadTrivia = append(leadTrivia,
					cst.NewGreenTrivia(token.TriviaWhitespace, "    "),
					cst.NewGreenTrivia(token.TriviaNewline, "\n"),
				)
			} else if blankLine == "\n" {
				leadTrivia = append(leadTrivia, cst.NewGreenTrivia(token.TriviaNewline, "\n"))
			}
			if bIndent != "" {
				leadTrivia = append(leadTrivia, cst.NewGreenTrivia(token.TriviaWhitespace, bIndent))
			}
			tokInt32 := cst.NewGreenToken(token.KindIdent, "int32", leadTrivia, []cst.GreenTrivia{cst.NewGreenTrivia(token.TriviaWhitespace, " ")})
			tokB := cst.NewGreenToken(token.KindIdent, "b", nil, []cst.GreenTrivia{cst.NewGreenTrivia(token.TriviaWhitespace, " ")})
			tokEq := cst.NewGreenToken(token.KindSymbol, "=", nil, []cst.GreenTrivia{cst.NewGreenTrivia(token.TriviaWhitespace, " ")})
			tokTwo := cst.NewGreenToken(token.KindInt, "2", nil, nil)
			tokSemi := cst.NewGreenToken(token.KindSymbol, ";", nil, []cst.GreenTrivia{cst.NewGreenTrivia(token.TriviaNewline, "\n")})
			gErr0 := cst.NewGreenNode(cst.KindError, []cst.GreenElement{cst.TokenElement(tokExport)})
			gErr1 := cst.NewGreenNode(cst.KindError, []cst.GreenElement{cst.TokenElement(tokSvc), cst.TokenElement(tokName), cst.TokenElement(tokLB)})
			gField := cst.NewGreenNode(cst.KindFieldDecl, []cst.GreenElement{cst.TokenElement(tokInt32), cst.TokenElement(tokB), cst.TokenElement(tokEq), cst.TokenElement(tokTwo), cst.TokenElement(tokSemi)})
			gRoot := cst.NewGreenNode(cst.KindMessageDecl, []cst.GreenElement{cst.NodeElement(gErr0), cst.NodeElement(gErr1), cst.NodeElement(gField)})
			synthRoot := cst.NewRoot(gRoot)
			var synthKids []cst.Node
			for ch := range synthRoot.ChildNodes() {
				synthKids = append(synthKids, ch)
			}
			synthBLineOff := strings.Index(synthSrc, bIndent+"int32 b = 2;")
			if len(blankLine) > 0 {
				synthBlankOff := synthBLineOff - 1
				if h, enter, rej := checkTwoNodeIllegalBlock(synthRoot, synthLI, synthKids, 0, len(synthSrc), true, synthBlankOff); !h || !enter || !rej {
					t.Fatalf("checkTwoNodeIllegalBlock(blank=%q, indent=%q, blankOff) = (%v, %v, %v), want (true, true, true)", blankLine, bIndent, h, enter, rej)
				}
			}
			if h, enter, rej := checkTwoNodeIllegalBlock(synthRoot, synthLI, synthKids, 0, len(synthSrc), true, synthBLineOff); !h || enter || rej {
				t.Fatalf("checkTwoNodeIllegalBlock(blank=%q, indent=%q, col 0 of `b`) = (%v, %v, %v), want (true, false, false)", blankLine, bIndent, h, enter, rej)
			}
		}
	}
}
