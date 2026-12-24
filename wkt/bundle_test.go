package wkt

import (
	"errors"
	"slices"
	"testing"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestCanonical20FileBundleAndPreMaterializedDescriptors(t *testing.T) {
	t.Parallel()

	wantPaths := []string{
		"google/protobuf/any.proto",
		"google/protobuf/api.proto",
		"google/protobuf/c_sharp_features.proto",
		"google/protobuf/compiler/plugin.proto",
		"google/protobuf/cpp_features.proto",
		"google/protobuf/cpp_file_options.proto",
		"google/protobuf/cpp_options.proto",
		"google/protobuf/descriptor.proto",
		"google/protobuf/duration.proto",
		"google/protobuf/empty.proto",
		"google/protobuf/field_mask.proto",
		"google/protobuf/go_features.proto",
		"google/protobuf/java_features.proto",
		"google/protobuf/json_enumvalue_options.proto",
		"google/protobuf/json_options.proto",
		"google/protobuf/source_context.proto",
		"google/protobuf/struct.proto",
		"google/protobuf/timestamp.proto",
		"google/protobuf/type.proto",
		"google/protobuf/wrappers.proto",
	}

	gotPaths := Paths()
	if !slices.Equal(gotPaths, wantPaths) {
		t.Fatalf("Paths() (%d) = %v, want (%d) %v", len(gotPaths), gotPaths, len(wantPaths), wantPaths)
	}

	res := Resolver()
	for _, p := range wantPaths {
		if !Contains(p) {
			t.Fatalf("Contains(%q) = false, want true", p)
		}
		raw, err := res.Open(p)
		if err != nil || len(raw) == 0 {
			t.Fatalf("Resolver().Open(%q) = (%d bytes, %v)", p, len(raw), err)
		}
		f, ok := Lookup(p)
		if !ok || f == nil || f.Path() != p {
			t.Fatalf("Lookup(%q) = (%v, %v)", p, f, ok)
		}
		if f.SourceLocations().Len() == 0 {
			t.Fatalf("Lookup(%q).SourceLocations() is empty; expected SourceCodeInfo in embedded wkt.binpb", p)
		}
		rf, rok := LookupReflect(p)
		if !rok || rf != f {
			t.Fatalf("LookupReflect(%q) pointer mismatch", p)
		}
	}

	if Contains("google/protobuf/nonexistent.proto") {
		t.Fatalf("Contains(nonexistent) = true")
	}
	if _, err := res.Open("google/protobuf/nonexistent.proto"); !errors.Is(err, source.ErrNotFound) {
		t.Fatalf("Open(nonexistent) = %v, want ErrNotFound", err)
	}

	// Verify descriptor.proto includes Edition 2026 FeatureSet.enforce_proto_limits (field 9)
	// and json_enumvalue_options.proto is materialized at Edition 2024!
	descFile, _ := Lookup("google/protobuf/descriptor.proto")
	fsMsg := descFile.Messages().ByName("FeatureSet")
	if fsMsg == nil || fsMsg.Fields().ByNumber(9) == nil || fsMsg.Fields().ByNumber(9).Name() != "enforce_proto_limits" {
		t.Fatalf("embedded descriptor.proto missing FeatureSet.enforce_proto_limits = 9")
	}
	jsonEnumFile, _ := Lookup("google/protobuf/json_enumvalue_options.proto")
	if jsonEnumFile.EditionValue() != edition.Edition2024 {
		t.Fatalf("json_enumvalue_options.proto edition = %v, want Edition2024", jsonEnumFile.EditionValue())
	}

	// Verify FallbackResolver supplies omitted WKT imports cleanly to descriptor.BuildFileDescriptorSet!
	userFDP := &descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/event.proto"),
		Package:    proto.String("acme"),
		Syntax:     proto.String("proto3"),
		Dependency: []string{"google/protobuf/timestamp.proto", "google/protobuf/any.proto"},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("Event"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("at"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".google.protobuf.Timestamp"),
					},
					{
						Name:     proto.String("payload"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".google.protobuf.Any"),
					},
				},
			},
		},
	}
	userSet, err := descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{userFDP},
	}, descriptor.BuildOptions{Fallback: FallbackResolver()})
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet with wkt.FallbackResolver() error: %v", err)
	}
	if _, ok := userSet.FileByPath("acme/event.proto"); !ok {
		t.Fatalf("missing acme/event.proto in userSet")
	}
	if _, err := Files().FindFileByPath("google/protobuf/go_features.proto"); err != nil {
		t.Fatalf("Files().FindFileByPath(go_features.proto) error: %v", err)
	}
	if _, err := Types().FindExtensionByName("pb.csharp"); err != nil {
		t.Fatalf("Types().FindExtensionByName(pb.csharp) error: %v", err)
	}

	// Verify mutating a returned *protoregistry.Files from Files() or DescriptorSet().ProtoRegistry()
	// never pollutes subsequent WKT calls!
	extraFD, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:   proto.String("user/pollute.proto"),
		Syntax: proto.String("proto3"),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	fReg := Files()
	if err := fReg.RegisterFile(extraFD); err != nil {
		t.Fatal(err)
	}
	if _, err := Files().FindFileByPath("user/pollute.proto"); !errors.Is(err, protoregistry.NotFound) {
		t.Fatalf("mutating wkt.Files() polluted subsequent wkt.Files() calls: err=%v, want NotFound", err)
	}
	if _, err := FallbackResolver().FindFileByPath("user/pollute.proto"); !errors.Is(err, protoregistry.NotFound) {
		t.Fatalf("mutating wkt.Files() polluted wkt.FallbackResolver(): err=%v, want NotFound", err)
	}

	ds := DescriptorSet()
	if len(ds.Files()) == 0 {
		t.Fatalf("DescriptorSet().Files() returned empty slice")
	}
	if _, ok := ds.FileByPath("google/protobuf/descriptor.proto"); !ok {
		t.Fatalf("DescriptorSet() missing descriptor.proto")
	}
}
