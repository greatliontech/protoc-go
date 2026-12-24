//go:build protocgo_oracle

package descriptor_test

import (
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/internal/testoracle"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestOracleRoundTripRetentionAndMessageSetWireParity(t *testing.T) {
	t.Parallel()

	oracle := testoracle.Require(t)

	files := map[string][]byte{
		"acme/opts.proto": []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";

export message AuditMeta {
  string public_tag = 1;
  string internal_note = 2 [retention = RETENTION_SOURCE];
}

extend google.protobuf.MessageOptions {
  string source_only_doc = 50001 [retention = RETENTION_SOURCE];
  AuditMeta audit = 50002;
}
`),
		"acme/mset.proto": []byte(`syntax = "proto2";
package acme;

message WireBus {
  option message_set_wire_format = true;
  extensions 4 to max;
}

message HighItem {
  optional string label = 1;
  optional int32 count = 2;
  optional float fval = 3 [default = 0.1234567];
  optional double dval = 4 [default = 0.1234567890123456];
  extend WireBus {
    optional HighItem message_set_extension = 2147483646;
  }
}
`),
		"acme/service.proto": []byte(`edition = "2026";
package acme;

import "acme/mset.proto";
import option "acme/opts.proto";

option features.enforce_naming_style = STYLE2026;

export message SearchRequest {
  option (acme.source_only_doc) = "stripped-along-with-empty-options";

  string query = 1;
  WireBus bus = 2 [features.message_encoding = DELIMITED];
}

export message SearchResponse {
  option (acme.audit) = {
    public_tag: "v1"
    internal_note: "redacted-at-runtime"
  };
  option features.enforce_proto_limits = LEGACY_NO_EXPLICIT_LIMITS;

  repeated string hits = 1;
}

local message InternalHelper {
  int32 secret = 1 [features.field_presence = LEGACY_REQUIRED];
}

service SearchService {
  rpc Search(SearchRequest) returns (SearchResponse);
}
`),
	}

	targets := []string{"acme/opts.proto", "acme/mset.proto", "acme/service.proto"}

	// 1. Compile WITH --retain_options AND --include_source_info via pinned oracle.
	sourceFDS, stderr, err := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
		Files:             files,
		Targets:           targets,
		StandardImports:   testoracle.StandardImportsBefore,
		IncludeImports:    true,
		IncludeSourceInfo: true,
		RetainOptions:     true,
	})
	if err != nil {
		t.Fatalf("oracle source-retention compile error: %v (%s)", err, stderr)
	}

	// 2. Compile WITHOUT --retain_options (runtime retention!) via pinned oracle.
	runtimeFDS, stderr, err := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
		Files:             files,
		Targets:           targets,
		StandardImports:   testoracle.StandardImportsBefore,
		IncludeImports:    true,
		IncludeSourceInfo: true,
		RetainOptions:     false,
	})
	if err != nil {
		t.Fatalf("oracle runtime-retention compile error: %v (%s)", err, stderr)
	}

	// 3. Materialize sourceFDS through descriptor.BuildFileDescriptorSet!
	set, err := descriptor.BuildFileDescriptorSet(sourceFDS, descriptor.DefaultBuildOptions())
	if err != nil {
		t.Fatalf("descriptor.BuildFileDescriptorSet error: %v", err)
	}

	hydrateWithSet := func(in *descriptorpb.FileDescriptorProto) *descriptorpb.FileDescriptorProto {
		t.Helper()
		w, mErr := proto.MarshalOptions{Deterministic: true}.Marshal(in)
		if mErr != nil {
			t.Fatal(mErr)
		}
		out := &descriptorpb.FileDescriptorProto{}
		if uErr := (proto.UnmarshalOptions{Resolver: set.Types()}).Unmarshal(w, out); uErr != nil {
			t.Fatal(uErr)
		}
		return out
	}

	// 4. Verify lossless source-retention ToSourceProto() AND exact runtime-retention ToRuntimeProto() against oracle!
	runtimeByPath := make(map[string]*descriptorpb.FileDescriptorProto)
	for _, fdp := range runtimeFDS.GetFile() {
		runtimeByPath[fdp.GetName()] = hydrateWithSet(fdp)
	}

	for _, origRaw := range sourceFDS.GetFile() {
		origFDP := hydrateWithSet(origRaw)
		f, ok := set.FileByPath(origFDP.GetName())
		if !ok {
			t.Fatalf("missing materialized file %q", origFDP.GetName())
		}
		gotSrc := f.ToSourceProto()
		if !proto.Equal(gotSrc, origFDP) {
			t.Fatalf("%s: ToSourceProto mismatch against oracle:\ngot:  %v\nwant: %v", origFDP.GetName(), gotSrc, origFDP)
		}

		wantRun, inRuntime := runtimeByPath[origFDP.GetName()]
		if !inRuntime {
			continue
		}
		gotRun := f.ToRuntimeProto()
		if !proto.Equal(gotRun, wantRun) {
			t.Fatalf("%s: ToRuntimeProto (StripSourceRetention) mismatch against oracle:\ngot:  %v\nwant: %v",
				origFDP.GetName(), gotRun, wantRun)
		}
	}

	// 5. Differential MessageSet wire encoding & decoding against `protoc --encode` and `protoc --decode`!
	encodeReq := testoracle.CompileRequest{
		Files:           files,
		Targets:         []string{"acme/mset.proto"},
		StandardImports: testoracle.StandardImportsBefore,
	}
	oracleWire, stderr, err := oracle.EncodeMessage(
		t.Context(),
		encodeReq,
		"acme.WireBus",
		[]byte("[acme.HighItem] { label: \"from-oracle\" count: 99 }\n"),
	)
	if err != nil {
		t.Fatalf("oracle.EncodeMessage(WireBus) error: %v (%s)", err, stderr)
	}

	busMT, err := set.Types().FindMessageByName("acme.WireBus")
	if err != nil {
		t.Fatal(err)
	}
	highExt, err := set.Types().FindExtensionByName("acme.HighItem")
	if err != nil {
		t.Fatal(err)
	}

	bus := busMT.New()
	if err := (proto.UnmarshalOptions{Resolver: set.Types()}).Unmarshal(oracleWire, bus.Interface()); err != nil {
		t.Fatalf("Unmarshal(oracleWire) error: %v", err)
	}
	gotItem := bus.Get(highExt.TypeDescriptor()).Message()
	if gotLabel := gotItem.Get(gotItem.Descriptor().Fields().ByName("label")).String(); gotLabel != "from-oracle" {
		t.Fatalf("label = %q, want from-oracle", gotLabel)
	}
	if gotCount := gotItem.Get(gotItem.Descriptor().Fields().ByName("count")).Int(); gotCount != 99 {
		t.Fatalf("count = %d, want 99", gotCount)
	}

	// Mutate in Go, marshal deterministically via our MessageSet protoiface.Methods, and decode via `protoc --decode`!
	gotItem.Set(gotItem.Descriptor().Fields().ByName("label"), protoreflect.ValueOfString("from-go"))
	goWire, err := proto.MarshalOptions{Deterministic: true}.Marshal(bus.Interface())
	if err != nil {
		t.Fatalf("Marshal(WireBus) error: %v", err)
	}
	decodedText, stderr, err := oracle.DecodeMessage(t.Context(), encodeReq, "acme.WireBus", goWire)
	if err != nil {
		t.Fatalf("oracle.DecodeMessage(goWire) error: %v (%s)", err, stderr)
	}
	if !strings.Contains(string(decodedText), "[acme.HighItem]") || !strings.Contains(string(decodedText), `"from-go"`) {
		t.Fatalf("unexpected protoc --decode output for Go-marshaled MessageSet:\n%s", decodedText)
	}
}
