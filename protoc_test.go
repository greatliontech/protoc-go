package protoc

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/format"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/workspace"
	"google.golang.org/protobuf/proto"
	"pgregory.net/rapid"
)

func TestCompileParseFormatAndNewWorkspaceEntryPoints(t *testing.T) {
	t.Parallel()

	rawSrc := []byte(`// Leading file doc.
edition = "2026";
package acme.v1;

import "google/protobuf/timestamp.proto";

export message Event {
  string   id = 1;
  google.protobuf.Timestamp occurred_at = 2;
}
`)

	// 1. Parse lossless round-trip and RequireSyntaxIdentifier option.
	tree := Parse(rawSrc, ParseOptions{File: "acme/v1/event.proto"})
	if len(tree.Diagnostics()) != 0 {
		t.Fatalf("Parse diagnostics: %v", tree.Diagnostics())
	}
	if !bytes.Equal(tree.Green().Bytes(), rawSrc) {
		t.Fatalf("Parse CST failed verbatim byte preservation")
	}
	if DefaultParseOptions() != (ParseOptions{}) {
		t.Fatalf("DefaultParseOptions() != zero value")
	}
	noSyntaxTree := Parse([]byte("message Legacy { optional int32 x = 1; }\n"), ParseOptions{
		File:                    "legacy.proto",
		RequireSyntaxIdentifier: true,
	})
	if len(noSyntaxTree.Diagnostics()) == 0 {
		t.Fatalf("expected missing syntax diagnostic when RequireSyntaxIdentifier=true")
	}

	// 2. Format idempotence and syntax-error rejection.
	formatted, err := Format(rawSrc)
	if err != nil {
		t.Fatalf("Format(rawSrc): %v", err)
	}
	formattedTwice, err := Format(formatted)
	if err != nil || !bytes.Equal(formatted, formattedTwice) {
		t.Fatalf("Format not idempotent: err=%v", err)
	}
	if _, err := Format([]byte("edition = \"2026\"; message Broken {")); !errors.Is(err, format.ErrParse) {
		t.Fatalf("expected format.ErrParse on invalid syntax, got %v", err)
	}

	// 3. Compile clean schema, context cancellation before/during load, and Partial mode.
	compOpts := DefaultCompileOptions()
	compOpts.Resolver = source.MustNewMap(map[string][]byte{
		"acme/v1/event.proto": formatted,
	})
	compOpts.IncludeSourceInfo = true
	compOpts.RetainSourceOptions = true

	res, err := Compile(t.Context(), []string{"acme/v1/event.proto"}, compOpts)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if res.HasErrors() || len(res.DirectFiles()) != 1 {
		t.Fatalf("unexpected Compile result: %v", res.Diagnostics())
	}
	evFile, ok := res.Set().FileByPath("acme/v1/event.proto")
	if !ok || evFile.Messages().ByName("Event") == nil {
		t.Fatalf("missing Event descriptor in compiled Set")
	}

	// Pre-canceled context returns context.Canceled immediately.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Compile(canceledCtx, []string{"acme/v1/event.proto"}, compOpts); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on pre-canceled context, got %v", err)
	}

	// Mid-load cancellation aborts closure loading before subsequent imports are opened!
	midCtx, midCancel := context.WithCancel(t.Context())
	depOpened := false
	cancelOnOpen := source.ResolverFunc(func(path string) ([]byte, error) {
		if path == "entry.proto" {
			midCancel()
			return []byte("edition = \"2026\";\nimport \"dep.proto\";\n"), nil
		}
		depOpened = true
		return []byte("edition = \"2026\";\n"), nil
	})
	midOpts := DefaultCompileOptions()
	midOpts.Resolver = cancelOnOpen
	if _, err := Compile(midCtx, []string{"entry.proto"}, midOpts); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on mid-load cancellation, got %v", err)
	}
	if depOpened {
		t.Fatalf("expected contextResolver.Open to abort before opening dep.proto")
	}

	// Nil context is accepted as non-canceled pure call.
	//nolint:staticcheck // intentionally verifying nil context guard
	if nilRes, err := Compile(nil, []string{"acme/v1/event.proto"}, compOpts); err != nil || nilRes == nil {
		t.Fatalf("Compile(nil ctx) = (%v, %v), want clean result", nilRes, err)
	}

	// Nil Resolver with IncludeStandardImports=true compiles standard WKTs cleanly.
	wktOnlyRes, err := Compile(t.Context(), []string{"google/protobuf/timestamp.proto"}, DefaultCompileOptions())
	if err != nil || wktOnlyRes.HasErrors() {
		t.Fatalf("Compile(timestamp.proto with nil Resolver) = (%v, %v)", wktOnlyRes, err)
	}

	// Partial mode returns (*compile.Result, nil) alongside syntax/semantic diagnostics.
	partialOpts := DefaultCompileOptions()
	partialOpts.Partial = true
	partialOpts.Resolver = source.MustNewMap(map[string][]byte{
		"broken.proto": []byte("edition = \"2026\";\nexport message Incomplete {\n  string id =\n"),
	})
	partialRes, err := Compile(t.Context(), []string{"broken.proto"}, partialOpts)
	if err != nil || partialRes == nil || !partialRes.HasErrors() || len(partialRes.Diagnostics()) == 0 {
		t.Fatalf("Compile(Partial=true) = (%v, %v), want non-nil result with diagnostics", partialRes, err)
	}

	// 4. NewWorkspace incremental snapshot equivalence.
	wsOpts := DefaultWorkspaceOptions()
	wsOpts.Resolver = compOpts.Resolver
	wsOpts.Files = []string{"acme/v1/event.proto"}
	ws, err := NewWorkspace(wsOpts)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	wsCompOpts := workspace.DefaultCompileOptions()
	wsCompOpts.IncludeSourceInfo = true
	wsComp, err := ws.Snapshot().Compile([]string{"acme/v1/event.proto"}, wsCompOpts)
	if err != nil || wsComp.HasErrors() {
		t.Fatalf("ws.Snapshot().Compile: (%v, %v)", wsComp, err)
	}
	if !proto.Equal(wsComp.DescriptorSet(), res.DescriptorSet()) {
		t.Fatalf("NewWorkspace.Compile DescriptorSet diverged from Compile")
	}
}

func TestRootFacadeEquivalenceRapid(t *testing.T) {
	t.Parallel()

	dagCfg := protogen.DefaultDAGConfig()
	dagCfg.MinFiles = 1
	dagCfg.MaxFiles = 4
	dagCfg.MaxImportsPerFile = 3
	dagCfg.AllowOptionImports = true
	dagCfg.IncludeComments = true
	dagGen := protogen.SchemaDAGGen(dagCfg)

	rapid.Check(t, func(rt *rapid.T) {
		dag := dagGen.Draw(rt, "dag")
		includeSourceInfo := rapid.Bool().Draw(rt, "include_source_info")
		retainSourceOpts := rapid.Bool().Draw(rt, "retain_source_opts")

		formattedMap := make(map[string][]byte, len(dag.Files))
		for _, gf := range dag.Files {
			raw := []byte(gf.Source)

			// Lossless Parse preservation.
			tree := Parse(raw, ParseOptions{
				File:                    gf.Path,
				RequireSyntaxIdentifier: true,
			})
			if len(tree.Diagnostics()) != 0 {
				rt.Fatalf("Parse(%s) diagnostics: %v", gf.Path, tree.Diagnostics())
			}
			if !bytes.Equal(tree.Green().Bytes(), raw) {
				rt.Fatalf("Parse(%s) failed verbatim preservation", gf.Path)
			}

			// Idempotent Format preservation.
			f1, err := Format(raw)
			if err != nil {
				rt.Fatalf("Format(%s): %v", gf.Path, err)
			}
			f2, err := Format(f1)
			if err != nil || !bytes.Equal(f1, f2) {
				rt.Fatalf("Format(%s) non-idempotent: err=%v", gf.Path, err)
			}
			formattedMap[gf.Path] = f1
		}

		resMap := source.MustNewMap(formattedMap)
		rootOpts := DefaultCompileOptions()
		rootOpts.Resolver = resMap
		rootOpts.IncludeSourceInfo = includeSourceInfo
		rootOpts.RetainSourceOptions = retainSourceOpts

		gotRoot, err := Compile(rt.Context(), dag.EntryPaths, rootOpts)
		if err != nil || gotRoot.HasErrors() {
			rt.Fatalf("protoc.Compile: (%v, %v)", gotRoot, err)
		}
		gotSub, err := compile.Compile(dag.EntryPaths, compile.Options{
			Resolver:               resMap,
			IncludeStandardImports: true,
			IncludeImports:         true,
			IncludeSourceInfo:      includeSourceInfo,
			RetainSourceOptions:    retainSourceOpts,
		})
		if err != nil || gotSub.HasErrors() {
			rt.Fatalf("compile.Compile: (%v, %v)", gotSub, err)
		}
		if !proto.Equal(gotRoot.DescriptorSet(), gotSub.DescriptorSet()) {
			rt.Fatalf("root Compile diverged from compile.Compile")
		}

		wsOpts := DefaultWorkspaceOptions()
		wsOpts.Resolver = resMap
		wsOpts.Files = dag.EntryPaths
		ws, err := NewWorkspace(wsOpts)
		if err != nil {
			rt.Fatalf("NewWorkspace: %v", err)
		}
		wsCompOpts := workspace.DefaultCompileOptions()
		wsCompOpts.IncludeImports = true
		wsCompOpts.IncludeSourceInfo = includeSourceInfo
		wsCompOpts.RetainSourceOptions = retainSourceOpts
		gotWS, err := ws.Snapshot().Compile(dag.EntryPaths, wsCompOpts)
		if err != nil || gotWS.HasErrors() {
			rt.Fatalf("ws.Snapshot().Compile: (%v, %v)", gotWS, err)
		}
		if !proto.Equal(gotWS.DescriptorSet(), gotRoot.DescriptorSet()) {
			rt.Fatalf("NewWorkspace.Snapshot().Compile diverged from protoc.Compile")
		}
	})
}
