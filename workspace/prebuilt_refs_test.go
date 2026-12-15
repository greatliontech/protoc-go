package workspace

import (
	"bytes"
	"testing"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func TestPrebuiltClosureAndOptionSchemaReachability(t *testing.T) {
	t.Parallel()

	initRuntimeSrc := []byte(`edition = "2024";
package pkg;

export message Placeholder {}
`)
	optSrc := []byte(`edition = "2024";
package pkg;

import "google/protobuf/descriptor.proto";
import "google/protobuf/any.proto";

export enum E1 {
  E1_ZERO = 0;
  SHARED_V = 1;
}

export message M {
  extend google.protobuf.MessageOptions {
    E1 tag = 50001 [retention = RETENTION_SOURCE];
  }
}

export message LegacyOuter {
  message NestedPayload {
    string id = 1;
  }
}

extend google.protobuf.MessageOptions {
  google.protobuf.Any src_any_opt = 50002 [retention = RETENTION_SOURCE];
}
`)
	consumerSrc := []byte(`edition = "2024";
package app;

import "pkg/a_runtime.proto";
import "pkg/b_opt.proto";

export message Use {
  option (pkg.M.tag) = SHARED_V;
  option (pkg.src_any_opt) = {
    [type.googleapis.com/pkg.LegacyOuter.NestedPayload]: {
      id: "nested"
    }
  };
  pkg.Placeholder ph = 1;
}
`)
	wsBuild, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"pkg/a_runtime.proto": initRuntimeSrc,
			"pkg/b_opt.proto":     optSrc,
			"app/consumer.proto":  consumerSrc,
		}),
		Files:                  []string{"pkg/a_runtime.proto", "pkg/b_opt.proto", "app/consumer.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	compRes, err := wsBuild.Snapshot().Compile([]string{"app/consumer.proto"}, CompileOptions{
		IncludeImports:      true,
		RetainSourceOptions: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	cf, ok := compRes.Set().FileByPath("app/consumer.proto")
	if !ok {
		t.Fatal("missing app/consumer.proto")
	}
	preSet, err := descriptor.BuildFileDescriptorSet(compRes.DescriptorSet(), descriptor.BuildOptions{
		Annotations: map[string]*descriptor.SourceAnnotations{
			"app/consumer.proto": {ReferencedSymbols: cf.ReferencedSymbols()},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	preDF, ok := preSet.FileByPath("app/consumer.proto")
	if !ok {
		t.Fatal("missing prebuilt app/consumer.proto")
	}

	activeRuntimeSrc := []byte(`edition = "2024";
package pkg;

export message Placeholder {}

export enum E2 {
  E2_ZERO = 0;
  SHARED_V = 1;
}

export message M {
  E2 tag = 1;
}
`)
	wsPre, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"pkg/a_runtime.proto": activeRuntimeSrc,
			"pkg/b_opt.proto":     optSrc,
		}),
		Files:                  []string{"pkg/a_runtime.proto", "pkg/b_opt.proto"},
		Descriptors:            preSet,
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap := wsPre.Snapshot()
	allRes := snap.compileAllVisiblePartial(false, "pkg/a_runtime.proto", "pkg/b_opt.proto")
	clInfo := snap.prebuiltClosureFiles(preDF, allRes)
	if !clInfo.runtimePaths["pkg/a_runtime.proto"] || !clInfo.runtimePaths["pkg/b_opt.proto"] {
		t.Fatalf("expected pkg/a_runtime.proto and pkg/b_opt.proto in runtimePaths: %+v", clInfo.runtimePaths)
	}

	refSyms := preDF.ReferencedSymbols()
	refSet := make(map[protoreflect.FullName]bool, len(refSyms))
	for _, fn := range refSyms {
		refSet[fn] = true
	}
	refEnums := make(map[protoreflect.FullName]bool)
	hasCtx := false
	reach := buildOptionSchemaReachability(preDF, clInfo, refSyms, refSet, nil, false, refEnums, &hasCtx)

	if !reach.reachableFieldContainers["pkg.LegacyOuter.NestedPayload"] {
		t.Fatalf("expected implicit VISIBILITY_LOCAL NestedPayload to be reachable through Any option: %+v", reach.reachableFieldContainers)
	}
	if reach.reachableFieldContainers["pkg.M"] {
		t.Fatalf("unreferenced runtime message pkg.M falsely marked as reachable field container: %+v", reach.reachableFieldContainers)
	}
	if !refEnums["pkg.E1"] || refEnums["pkg.E2"] {
		t.Fatalf("refEnums = %+v, want pkg.E1=true and pkg.E2=false", refEnums)
	}
	if !snap.prebuiltDescriptorReferencesPackage(preDF, "pkg", allRes) {
		t.Fatalf("expected prebuiltDescriptorReferencesPackage(pkg) == true")
	}

	e2ValOff := bytes.Index(activeRuntimeSrc, []byte("SHARED_V = 1")) + 2
	locE2, err := snap.Locate("pkg/a_runtime.proto", e2ValOff)
	if err != nil || locE2.Symbol == nil {
		t.Fatalf("Locate(E2.SHARED_V) = (%+v, %v)", locE2, err)
	}
	if snap.prebuiltDescriptorReferencesSymbol(preDF, locE2.Symbol, "", "", false, allRes) {
		t.Fatalf("prebuiltDescriptorReferencesSymbol falsely matched unreferenced E2.SHARED_V")
	}
}
