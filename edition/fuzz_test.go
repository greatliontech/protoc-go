package edition_test

import (
	"testing"

	"github.com/greatliontech/protoc-go/edition"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

func FuzzEditionHeadersAndFeatureSetWire(f *testing.F) {
	defRes, err := edition.NewDefaultResolver(edition.Edition2024)
	if err != nil {
		f.Fatalf("NewDefaultResolver(Edition2024): %v", err)
	}
	if err := edition.ValidateMergedFeatures(defRes.Baseline()); err != nil {
		f.Fatalf("default baseline invalid: %v", err)
	}

	f.Add("proto2", []byte{})
	f.Add("2024", []byte{0x08, 0x01, 0x10, 0x01})
	f.Add("2026", []byte{0x48, 0x01})
	f.Add("LEGACY", []byte{})
	f.Add("MAX", []byte{})
	f.Add("unstable", []byte{0xff, 0xff, 0xff})

	f.Fuzz(func(t *testing.T, header string, wire []byte) {
		if len(header) > 256 || len(wire) > 4096 {
			return
		}
		if ed, err := edition.ParseSyntaxHeader(header); err == nil {
			if ed != edition.Proto2 && ed != edition.Proto3 {
				t.Fatalf("ParseSyntaxHeader(%q) returned non-syntax edition %v", header, ed)
			}
		}
		if ed, err := edition.ParseEditionHeader(header); err == nil {
			if ed == edition.Unknown || ed == edition.Proto2 || ed == edition.Proto3 {
				t.Fatalf("ParseEditionHeader(%q) returned forbidden edition %v", header, ed)
			}
			_ = ed.String()
			_ = ed.ShortName()
			_ = ed.Syntax()
			_, _ = ed.DescriptorSyntaxAndEdition()
		}

		fs := &descriptorpb.FeatureSet{}
		if err := (proto.UnmarshalOptions{
			AllowPartial: true,
			Resolver:     new(protoregistry.Types),
		}).Unmarshal(wire, fs); err == nil {
			orig := proto.Clone(fs).(*descriptorpb.FeatureSet)
			_ = edition.ValidateMergedFeatures(fs)
			if merged, err := defRes.Merge(nil, fs); err == nil {
				if err := edition.ValidateMergedFeatures(merged); err != nil {
					t.Fatalf("Merge(nil, fs) returned invalid FeatureSet: %v", err)
				}
			}
			if merged, err := defRes.Merge(fs, nil); err == nil {
				if err := edition.ValidateMergedFeatures(merged); err != nil {
					t.Fatalf("Merge(fs, nil) returned invalid FeatureSet: %v", err)
				}
			}
			if !proto.Equal(fs, orig) {
				t.Fatalf("Resolver.Merge mutated caller FeatureSet")
			}
		}

		defs := &descriptorpb.FeatureSetDefaults{}
		if err := (proto.UnmarshalOptions{
			AllowPartial: true,
			Resolver:     new(protoregistry.Types),
		}).Unmarshal(wire, defs); err == nil {
			if r2, err := edition.NewResolver(edition.Edition2024, defs); err == nil {
				if r2 == nil {
					t.Fatalf("NewResolver returned nil resolver without error")
				}
				if err := edition.ValidateMergedFeatures(r2.Baseline()); err != nil {
					t.Fatalf("NewResolver returned invalid baseline: %v", err)
				}
			}
		}
	})
}
