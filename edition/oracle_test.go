//go:build protocgo_oracle

package edition_test

import (
	"testing"

	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/internal/testoracle"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

func normalizeFeatureSetWire(t *testing.T, fs *descriptorpb.FeatureSet) *descriptorpb.FeatureSet {
	t.Helper()
	wire, err := proto.MarshalOptions{Deterministic: true}.Marshal(fs)
	if err != nil {
		t.Fatal(err)
	}
	out := &descriptorpb.FeatureSet{}
	if err := (proto.UnmarshalOptions{Resolver: edition.BuiltInExtensionResolver()}).Unmarshal(wire, out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOracleFeatureSetDefaultsEquivalence(t *testing.T) {
	t.Parallel()

	oracle := testoracle.Require(t)
	oracleDefs, stderr, err := oracle.CompileEditionDefaults(t.Context(), testoracle.EditionDefaultsRequest{
		StandardImports: testoracle.StandardImportsBefore,
		Targets: []string{
			"google/protobuf/descriptor.proto",
			"google/protobuf/cpp_features.proto",
			"google/protobuf/java_features.proto",
			"google/protobuf/go_features.proto",
			"google/protobuf/c_sharp_features.proto",
		},
	})
	if err != nil {
		t.Fatalf("oracle.CompileEditionDefaults error: %v (stderr: %s)", err, stderr)
	}

	gotDefs := edition.DefaultFeatureSetDefaults()
	if gotDefs.GetMinimumEdition() != oracleDefs.GetMinimumEdition() ||
		gotDefs.GetMaximumEdition() != oracleDefs.GetMaximumEdition() {
		t.Fatalf("bounds = [%v, %v], oracle = [%v, %v]",
			gotDefs.GetMinimumEdition(), gotDefs.GetMaximumEdition(),
			oracleDefs.GetMinimumEdition(), oracleDefs.GetMaximumEdition())
	}
	if len(gotDefs.GetDefaults()) != len(oracleDefs.GetDefaults()) {
		t.Fatalf("len(defaults) = %d, oracle = %d", len(gotDefs.GetDefaults()), len(oracleDefs.GetDefaults()))
	}

	for i := range gotDefs.GetDefaults() {
		g := gotDefs.GetDefaults()[i]
		w := oracleDefs.GetDefaults()[i]
		if g.GetEdition() != w.GetEdition() {
			t.Fatalf("defaults[%d].edition = %v, oracle = %v", i, g.GetEdition(), w.GetEdition())
		}
		gFixed := normalizeFeatureSetWire(t, g.GetFixedFeatures())
		wFixed := normalizeFeatureSetWire(t, w.GetFixedFeatures())
		if !proto.Equal(gFixed, wFixed) {
			t.Fatalf("edition %v fixed_features mismatch:\ngot:  %v\nwant: %v", g.GetEdition(), gFixed, wFixed)
		}
		gOver := normalizeFeatureSetWire(t, g.GetOverridableFeatures())
		wOver := normalizeFeatureSetWire(t, w.GetOverridableFeatures())
		if !proto.Equal(gOver, wOver) {
			t.Fatalf("edition %v overridable_features mismatch:\ngot:  %v\nwant: %v", g.GetEdition(), gOver, wOver)
		}
	}
}

func TestOracleCustomFeatureSetExtensionDefaultsParity(t *testing.T) {
	t.Parallel()

	oracle := testoracle.Require(t)
	customProto := []byte(`syntax = "proto2";
package acme.feat;
import "google/protobuf/descriptor.proto";

extend google.protobuf.FeatureSet {
  optional CustomFeatures custom = 9995;
}

message CustomFeatures {
  enum Mode {
    MODE_UNKNOWN = 0;
    MODE_LEGACY = 1;
    MODE_MODERN = 2;
  }
  optional Mode mode = 1 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    targets = TARGET_TYPE_MESSAGE,
    feature_support = {
      edition_introduced: EDITION_2024,
    },
    edition_defaults = { edition: EDITION_LEGACY, value: "MODE_LEGACY" },
    edition_defaults = { edition: EDITION_2026, value: "MODE_MODERN" }
  ];
}
`)
	files := map[string][]byte{"acme/custom_feat.proto": customProto}

	// Compile custom_feat.proto via oracle to obtain its FileDescriptorProto, then
	// compare oracle --edition_defaults_out against edition.CompileDefaults!
	fds, stderr, err := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
		Files:           files,
		Targets:         []string{"acme/custom_feat.proto"},
		StandardImports: testoracle.StandardImportsBefore,
		IncludeImports:  false,
		RetainOptions:   true,
	})
	if err != nil {
		t.Fatalf("CompileDescriptorSet error: %v (%s)", err, stderr)
	}
	reg := new(protoregistry.Files)
	if err := reg.RegisterFile(descriptorpb.File_google_protobuf_descriptor_proto); err != nil {
		t.Fatal(err)
	}
	customFD, err := protodesc.FileOptions{}.New(fds.GetFile()[0], reg)
	if err != nil {
		t.Fatalf("protodesc.New customFD error: %v", err)
	}
	customExt := customFD.Extensions().ByName("custom")

	oracleDefs, stderr, err := oracle.CompileEditionDefaults(t.Context(), testoracle.EditionDefaultsRequest{
		Files:           files,
		StandardImports: testoracle.StandardImportsBefore,
		Targets:         []string{"acme/custom_feat.proto"},
	})
	if err != nil {
		t.Fatalf("oracle.CompileEditionDefaults(custom) error: %v (%s)", err, stderr)
	}

	gotDefs, err := edition.CompileDefaults(edition.CompileOptions{
		MinimumEdition:                 edition.Proto2,
		MaximumEdition:                 edition.Edition2026,
		IncludeBuiltInLanguageFeatures: false,
	}, customExt)
	if err != nil {
		t.Fatalf("edition.CompileDefaults(custom) error: %v", err)
	}

	gotWire, err := proto.MarshalOptions{Deterministic: true}.Marshal(gotDefs)
	if err != nil {
		t.Fatal(err)
	}
	wantWire, err := proto.MarshalOptions{Deterministic: true}.Marshal(oracleDefs)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotWire) != string(wantWire) {
		t.Fatalf("custom FeatureSetDefaults wire mismatch:\ngot:  %x\nwant: %x", gotWire, wantWire)
	}
}
