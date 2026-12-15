package workspace

import (
	"bytes"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func TestIndexCSTDeclarationsAndFileRefCollector(t *testing.T) {
	t.Parallel()

	depSrc := []byte(`edition = "2024";
package dep.v1;

import "google/protobuf/descriptor.proto";
import "google/protobuf/any.proto";

export message Outer {
  message LocalNested {
    string tag = 1;
  }
  export enum Kind {
    KIND_ZERO = 0;
    KIND_ONE = 1;
  }
}

extend google.protobuf.MessageOptions {
  google.protobuf.Any any_opt = 50001;
}
`)
	appSrc := []byte(`edition = "2024";
package app.v1;

import "dep/types.proto";

export message Consumer {
  option (dep.v1.any_opt) = {
    [type.googleapis.com/dep.v1.Outer.LocalNested]: {
      tag: "hello"
    }
  };
  dep.v1.Outer.Kind kind = 1;
}
`)
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep/types.proto": depSrc,
			"app/use.proto":   appSrc,
		}),
		Files:                  []string{"dep/types.proto", "app/use.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap := ws.Snapshot()
	allRes := snap.compileAllVisiblePartial(false, "app/use.proto")
	appTree, err := snap.Tree("app/use.proto")
	if err != nil {
		t.Fatal(err)
	}
	refs := snap.collectFileReferences("app/use.proto", appTree, allRes)

	var sawAnyNested, sawAnyTag, sawKindRef bool
	for _, r := range refs {
		switch {
		case r.targetFullName == "dep.v1.Outer.LocalNested" && r.targetKind == compile.SymbolMessage:
			sawAnyNested = true
			pkgSpan, ok := matchPackagePrefixSpan(r, "dep.v1")
			if !ok || string(appSrc[pkgSpan.Start:pkgSpan.End]) != "dep.v1" {
				t.Fatalf("matchPackagePrefixSpan(Any URL) = (%v, %v), want dep.v1", pkgSpan, ok)
			}
			parentSpan, ok := matchParentMessagePrefixSpan(r, "dep.v1.Outer")
			if !ok || string(appSrc[parentSpan.Start:parentSpan.End]) != "Outer" {
				t.Fatalf("matchParentMessagePrefixSpan(Any URL) = (%v, %v), want Outer", parentSpan, ok)
			}
			nestedOff := bytes.Index(appSrc, []byte("LocalNested")) + 2
			if segIdx := matchSegmentAtOffset(r.segs, nestedOff); segIdx != len(r.segs)-1 {
				t.Fatalf("matchSegmentAtOffset(LocalNested) = %d, want %d", segIdx, len(r.segs)-1)
			}
		case r.targetFullName == "dep.v1.Outer.LocalNested.tag" && r.targetKind == compile.SymbolField:
			sawAnyTag = true
		case r.targetFullName == "dep.v1.Outer.Kind" && r.targetKind == compile.SymbolEnum:
			sawKindRef = true
		}
	}
	if !sawAnyNested || !sawAnyTag || !sawKindRef {
		t.Fatalf("collectFileReferences flags: sawAnyNested=%v sawAnyTag=%v sawKindRef=%v (refs=%+v)",
			sawAnyNested, sawAnyTag, sawKindRef, refs)
	}

	depUnit, err := snap.parsedUnit("dep/types.proto")
	if err != nil {
		t.Fatal(err)
	}
	decls := indexCSTDeclarationsWithLayout(depUnit.cursorLayout())
	wantDecls := map[protoreflect.FullName]compile.SymbolKind{
		"dep.v1.Outer":                 compile.SymbolMessage,
		"dep.v1.Outer.LocalNested":     compile.SymbolMessage,
		"dep.v1.Outer.LocalNested.tag": compile.SymbolField,
		"dep.v1.Outer.Kind":            compile.SymbolEnum,
		"dep.v1.Outer.KIND_ONE":        compile.SymbolEnumValue,
		"dep.v1.any_opt":               compile.SymbolExtension,
	}
	for fn, wantKind := range wantDecls {
		found := false
		for _, d := range decls {
			if d.fullName == fn && d.kind == wantKind {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("indexCSTDeclarationsWithLayout missing (%q, %v)", fn, wantKind)
		}
	}
}
