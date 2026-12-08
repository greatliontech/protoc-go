package descriptor_test

import (
	"testing"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/edition"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

func FuzzBuildFileDescriptorSetAndRetentionWire(f *testing.F) {
	seedFDS := &descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:    proto.String("a.proto"),
				Package: proto.String("acme"),
				Syntax:  proto.String("proto3"),
				MessageType: []*descriptorpb.DescriptorProto{
					{
						Name: proto.String("Item"),
						Field: []*descriptorpb.FieldDescriptorProto{
							{
								Name:     proto.String("id"),
								Number:   proto.Int32(1),
								Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
								Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
								JsonName: proto.String("id"),
							},
						},
					},
				},
			},
		},
	}
	if raw, err := proto.Marshal(seedFDS); err == nil {
		f.Add(raw)
	}
	f.Add([]byte{})
	f.Add([]byte{0x0a, 0x02, 0x0a, 0x00})

	f.Fuzz(func(t *testing.T, wire []byte) {
		if len(wire) > 8192 {
			return
		}
		fds := &descriptorpb.FileDescriptorSet{}
		if err := (proto.UnmarshalOptions{
			AllowPartial: true,
			Resolver:     new(protoregistry.Types),
		}).Unmarshal(wire, fds); err != nil {
			return
		}
		if len(fds.File) > 8 {
			fds.File = fds.File[:8]
		}
		set, err := descriptor.BuildFileDescriptorSet(fds, descriptor.BuildOptions{
			AllowUnstable: true,
		})
		var extResolver protoregistry.ExtensionTypeResolver
		if err == nil {
			if set == nil {
				t.Fatalf("BuildFileDescriptorSet returned nil set with nil error")
			}
			if len(set.Files()) != len(fds.File) {
				t.Fatalf("set.Files() len = %d, want %d", len(set.Files()), len(fds.File))
			}
			for _, fdp := range fds.File {
				if _, findErr := set.FindFileByPath(fdp.GetName()); findErr != nil {
					t.Fatalf("FindFileByPath(%q) failed after BuildFileDescriptorSet succeeded: %v", fdp.GetName(), findErr)
				}
			}
			extResolver = set.Types()
		}
		for _, fdp := range fds.File {
			if fdp == nil {
				continue
			}
			cloned := proto.Clone(fdp).(*descriptorpb.FileDescriptorProto)
			descriptor.HydrateOptions(cloned, extResolver)
			beforeStrip := proto.Clone(cloned).(*descriptorpb.FileDescriptorProto)
			stripped := descriptor.StripSourceRetention(cloned, extResolver)
			if stripped == nil {
				t.Fatalf("StripSourceRetention returned nil for non-nil input")
			}
			if !proto.Equal(cloned, beforeStrip) {
				t.Fatalf("StripSourceRetention mutated input FileDescriptorProto")
			}
			if opts := stripped.GetOptions(); opts != nil && opts.GetFeatures() != nil {
				if _, hasLimits := edition.GetEnforceProtoLimits(opts.GetFeatures()); hasLimits {
					t.Fatalf("StripSourceRetention left enforce_proto_limits on file FeatureSet")
				}
			}
		}
		msgOpts := &descriptorpb.MessageOptions{}
		descriptor.UnmarshalResilient(wire, msgOpts, extResolver)
	})
}
