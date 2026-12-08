package compile

import (
	"errors"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/syntax"
)

func TestLoadClosureReachabilityTopologicalOrderAndPublicVsOptionDeps(t *testing.T) {
	t.Parallel()

	files := source.MustNewMap(map[string][]byte{
		"d.proto":       []byte(`edition = "2024"; package d;`),
		"c.proto":       []byte(`edition = "2024"; package c; import public "d.proto";`),
		"opt_pub.proto": []byte(`edition = "2024"; package op;`),
		"opt.proto":     []byte(`edition = "2024"; package o; import public "opt_pub.proto";`),
		"b.proto":       []byte(`edition = "2024"; package b; import public "c.proto"; import "priv.proto"; import option "opt.proto";`),
		"priv.proto":    []byte(`edition = "2024"; package priv;`),
		"a.proto":       []byte(`edition = "2024"; package a; import "b.proto"; import "google/protobuf/timestamp.proto"; import option "opt.proto";`),
		// Poison unimported file with broken syntax — must NEVER be read or parsed!
		"unimported_broken.proto": []byte(`@@@ NOT VALID PROTO @@@`),
	})

	closure, diags := loadClosure([]string{"a.proto"}, files, closureOptions{
		IncludeStandardImports: true,
	})
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}

	if _, touched := closure.ByPath["unimported_broken.proto"]; touched {
		t.Fatalf("LoadClosure touched unimported_broken.proto!")
	}

	// Verify post-order topological invariant: every dependency and option_dependency
	// appears strictly before its importer in closure.Order.
	pos := make(map[string]int, len(closure.Order))
	for i, lf := range closure.Order {
		pos[lf.Path] = i
	}
	for _, lf := range closure.Order {
		for _, dep := range lf.Dependencies {
			if pos[dep] >= pos[lf.Path] {
				t.Fatalf("dependency %s (%d) did not precede importer %s (%d)", dep, pos[dep], lf.Path, pos[lf.Path])
			}
		}
		for _, odep := range lf.OptionDependencies {
			if pos[odep] >= pos[lf.Path] {
				t.Fatalf("option_dependency %s (%d) did not precede importer %s (%d)", odep, pos[odep], lf.Path, pos[lf.Path])
			}
		}
	}

	a := closure.ByPath["a.proto"]
	// RuntimeDeps of a: b.proto, c.proto, d.proto, timestamp.proto — NOT priv.proto, NOT opt.proto!
	for _, wantRT := range []string{"b.proto", "c.proto", "d.proto", "google/protobuf/timestamp.proto"} {
		if !a.RuntimeDeps[wantRT] {
			t.Errorf("a.RuntimeDeps missing %s", wantRT)
		}
	}
	for _, notRT := range []string{"priv.proto", "opt.proto", "opt_pub.proto"} {
		if a.RuntimeDeps[notRT] {
			t.Errorf("a.RuntimeDeps unexpectedly contains %s", notRT)
		}
	}

	// OptionDeps of a: opt.proto AND opt_pub.proto (via `import public` behind `import option`!).
	for _, wantOpt := range []string{"opt.proto", "opt_pub.proto"} {
		if !a.OptionDeps[wantOpt] {
			t.Errorf("a.OptionDeps missing %s", wantOpt)
		}
	}

	// Verify `import public` NEVER forwards `option_dependency`:
	pubOptFiles := source.MustNewMap(map[string][]byte{
		"leaf_opt.proto": []byte(`edition = "2024";`),
		"reexport.proto": []byte(`edition = "2024"; import option "leaf_opt.proto";`),
		"top.proto":      []byte(`edition = "2024"; import public "reexport.proto";`),
		"consumer.proto": []byte(`edition = "2024"; import "top.proto";`),
	})
	c2, d2 := loadClosure([]string{"consumer.proto"}, pubOptFiles, closureOptions{})
	if len(d2) != 0 {
		t.Fatalf("unexpected diagnostics: %v", d2)
	}
	cons := c2.ByPath["consumer.proto"]
	if cons.RuntimeDeps["leaf_opt.proto"] || cons.OptionDeps["leaf_opt.proto"] {
		t.Fatalf("import public must NEVER forward option_dependency into downstream consumer")
	}
}

func TestLoadClosureCyclesDuplicatesAndInvalidPaths(t *testing.T) {
	t.Parallel()

	// 1. Multi-file cycle across regular + option imports.
	cycFiles := source.MustNewMap(map[string][]byte{
		"a.proto": []byte(`edition = "2024"; import "b.proto";`),
		"b.proto": []byte(`edition = "2024"; import option "c.proto";`),
		"c.proto": []byte(`edition = "2024"; import "a.proto";`),
	})
	_, diags := loadClosure([]string{"a.proto"}, cycFiles, closureOptions{})
	if len(diags) == 0 {
		t.Fatalf("expected cycle diagnostic")
	}
	foundCycle := false
	for _, d := range diags {
		if d.Code == CodeImportCycle && strings.Contains(d.Message, "a.proto -> b.proto -> c.proto -> a.proto") {
			foundCycle = true
		}
	}
	if !foundCycle {
		t.Fatalf("missing exact cycle chain diagnostic: %v", diags)
	}

	// 2. Duplicate direct import across `import` and `import option`.
	dupFiles := source.MustNewMap(map[string][]byte{
		"dep.proto": []byte(`edition = "2024";`),
		"dup.proto": []byte(`edition = "2024"; import "dep.proto"; import option "dep.proto";`),
	})
	_, dupDiags := loadClosure([]string{"dup.proto"}, dupFiles, closureOptions{})
	if len(dupDiags) != 1 || dupDiags[0].Code != CodeImportDuplicate {
		t.Fatalf("expected CodeImportDuplicate, got %v", dupDiags)
	}

	// 3. Invalid non-canonical import path (`../escape.proto`).
	badPathFiles := source.MustNewMap(map[string][]byte{
		"main.proto": []byte(`syntax = "proto3"; import "../escape.proto";`),
	})
	_, pathDiags := loadClosure([]string{"main.proto"}, badPathFiles, closureOptions{})
	if len(pathDiags) != 1 || pathDiags[0].Code != CodeImportPath {
		t.Fatalf("expected CodeImportPath, got %v", pathDiags)
	}

	// 4. CanonicalWKT returns shared immutable AST and FileSummary for embedded WKTs.
	tr1, sum1, ok := CanonicalWKT("google/protobuf/api.proto")
	if !ok || tr1 == nil || sum1 == nil {
		t.Fatalf("CanonicalWKT(api) = (%v, %v, %v), want non-nil true", tr1, sum1, ok)
	}
	tr2, sum2, ok2 := CanonicalWKT("google/protobuf/api.proto")
	if !ok2 || tr1 != tr2 || sum1 != sum2 {
		t.Fatalf("CanonicalWKT did not return singleton pointers")
	}
	origFP := sum1.Fingerprint()
	apiImps := sum1.Imports()
	if len(apiImps) == 0 {
		t.Fatalf("expected google/protobuf/api.proto to have imports")
	}
	apiImps[0].Path = "corrupted.proto"
	if sum2.Imports()[0].Path == "corrupted.proto" || sum2.Fingerprint() != origFP {
		t.Fatalf("mutating CanonicalWKT Imports() slice corrupted shared FileSummary")
	}
	if trMiss, sumMiss, okMiss := CanonicalWKT("nonexistent.proto"); okMiss || trMiss != nil || sumMiss != nil {
		t.Fatalf("CanonicalWKT(nonexistent) = (%v, %v, %v), want nil, nil, false", trMiss, sumMiss, okMiss)
	}

	// 5. Shadowed WKT in caller resolver is opened exactly once (no double read),
	// including when opts.Trees holds the canonical WKT pointer or resolver returns a read error.
	openCounts := make(map[string]int)
	shadowRes := source.ResolverFunc(func(p string) ([]byte, error) {
		openCounts[p]++
		switch p {
		case "app.proto":
			return []byte(`syntax = "proto3"; import "google/protobuf/timestamp.proto";`), nil
		case "google/protobuf/timestamp.proto":
			return []byte(`syntax = "proto3"; package google.protobuf; message Timestamp { int64 custom_sec = 1; }`), nil
		default:
			return nil, source.ErrNotFound
		}
	})
	canonTS, _, _ := CanonicalWKT("google/protobuf/timestamp.proto")
	loaded, diags := loadClosure([]string{"app.proto"}, shadowRes, closureOptions{
		IncludeStandardImports: true,
		Trees: map[string]*syntax.Tree{
			"google/protobuf/timestamp.proto": canonTS,
		},
	})
	if len(diags) != 0 || len(loaded.Order) != 2 {
		t.Fatalf("loadClosure(shadowed WKT) = (%d files, %v), want (2, nil)", len(loaded.Order), diags)
	}
	if got := openCounts["google/protobuf/timestamp.proto"]; got != 1 {
		t.Fatalf("shadowed WKT Open count = %d, want 1", got)
	}
	if loaded.ByPath["google/protobuf/timestamp.proto"].Tree == canonTS {
		t.Fatal("shadowed WKT ignored caller override when opts.Trees held canonical WKT pointer")
	}

	errCounts := make(map[string]int)
	errRes := source.ResolverFunc(func(p string) ([]byte, error) {
		errCounts[p]++
		if p == "app.proto" {
			return []byte(`syntax = "proto3"; import "google/protobuf/timestamp.proto";`), nil
		}
		return nil, errors.New("disk permission denied")
	})
	_, errDiags := loadClosure([]string{"app.proto"}, errRes, closureOptions{
		IncludeStandardImports: true,
		Trees: map[string]*syntax.Tree{
			"google/protobuf/timestamp.proto": canonTS,
		},
	})
	if len(errDiags) == 0 {
		t.Fatal("expected non-ErrNotFound probe error to surface diagnostic")
	}
	if got := errCounts["google/protobuf/timestamp.proto"]; got != 1 {
		t.Fatalf("errored WKT probe Open count = %d, want 1", got)
	}
}
