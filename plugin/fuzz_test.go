package plugin_test

import (
	"bytes"
	"testing"

	"github.com/greatliontech/protoc-go/plugin"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"
)

func FuzzUnmarshalAndApplyPluginWire(f *testing.F) {
	seedResp := &pluginpb.CodeGeneratorResponse{
		SupportedFeatures: proto.Uint64(plugin.FeatureProto3Optional | plugin.FeatureSupportsEditions),
		File: []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("gen/out.txt"), Content: proto.String("// @@protoc_insertion_point(hook)\n")},
			{Name: proto.String("gen/out.txt"), InsertionPoint: proto.String("hook"), Content: proto.String("inserted\n")},
		},
	}
	if raw, err := proto.Marshal(seedResp); err == nil {
		f.Add(raw, "paths=source_relative,lang=go")
	}
	f.Add([]byte{}, "k=v,flag,,a=b=c")
	f.Add([]byte{0x7a, 0x04, 0x0a, 0x02, 0x2e, 0x2e}, "")

	baseContent := "  // " + plugin.InsertionPointMarker("hook") + "\ntail\n"
	baseGCI := &descriptorpb.GeneratedCodeInfo{
		Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
			SourceFile: proto.String("a.proto"),
			Begin:      proto.Int32(int32(len("  // " + plugin.InsertionPointMarker("hook") + "\n"))),
			End:        proto.Int32(int32(len(baseContent) - 1)),
		}},
	}
	baseSet, err := plugin.ApplyResponse("seed-base", nil, nil, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{
			Name:              proto.String("base/seed.txt"),
			Content:           proto.String(baseContent),
			GeneratedCodeInfo: baseGCI,
		}},
	})
	if err != nil {
		f.Fatalf("seed base ApplyResponse: %v", err)
	}

	f.Fuzz(func(t *testing.T, wire []byte, param string) {
		if len(wire) > 2048 || len(param) > 1024 {
			return
		}
		if got := plugin.ParseParameters(param).Raw(); got != param {
			t.Fatalf("ParseParameters(%q).Raw() = %q", param, got)
		}

		rawReq := &pluginpb.CodeGeneratorRequest{}
		if err := (proto.UnmarshalOptions{
			AllowPartial: true,
			Resolver:     new(protoregistry.Types),
		}).Unmarshal(wire, rawReq); err == nil {
			if len(rawReq.ProtoFile) <= 8 && len(rawReq.FileToGenerate) <= 8 {
				if req, reqErr := plugin.NewRequest(rawReq, plugin.HydrateOptions{}); reqErr == nil {
					if len(req.FilesToGenerate()) != len(req.RuntimeFilesToGenerate()) {
						t.Fatalf("FilesToGenerate len %d != RuntimeFilesToGenerate len %d",
							len(req.FilesToGenerate()), len(req.RuntimeFilesToGenerate()))
					}
				}
			}
		}

		resp, err := plugin.UnmarshalResponse(wire)
		if err != nil {
			return
		}
		// Bound file count to prevent quadratic fuzz-worker amplification across repeated insertions.
		if len(resp.File) > 16 {
			resp.File = resp.File[:16]
		}
		base := baseSet.Clone()
		out, applyErr := plugin.ApplyResponse("fuzz-plugin", nil, base, resp)

		// Verify base OutputSet is never mutated on either success or error.
		if len(base.Files()) != 1 {
			t.Fatalf("ApplyResponse mutated base OutputSet file count: got %d, want 1", len(base.Files()))
		}
		seedFile, ok := base.File("base/seed.txt")
		if !ok || !bytes.Equal(seedFile.Bytes(), []byte(baseContent)) || !proto.Equal(seedFile.GeneratedCodeInfo(), baseGCI) {
			t.Fatalf("ApplyResponse mutated base OutputSet content or GeneratedCodeInfo")
		}

		if applyErr == nil {
			for _, f := range out.Files() {
				if err := source.ValidatePath(f.Name()); err != nil {
					t.Fatalf("ApplyResponse emitted invalid output path %q: %v", f.Name(), err)
				}
				if got, ok := out.File(f.Name()); !ok || got != f {
					t.Fatalf("OutputSet.File(%q) inconsistent with Files()", f.Name())
				}
			}
		}
	})
}
