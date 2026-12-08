package compile_test

import (
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/syntax"
)

func FuzzCompileAndExtractSummary(f *testing.F) {
	f.Add([]byte("edition = \"2024\";\npackage acme;\nexport message M { string id = 1; }\n"))
	f.Add([]byte("syntax = \"proto2\";\nmessage G { optional group Item = 1 { required int32 x = 2; } }\n"))
	f.Add([]byte("syntax = \"proto3\";\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { string note = 50001; }\nmessage M { option (note) = \"hi\"; }\n"))
	f.Add([]byte("message Broken { map<int32,> bad = 0; option (x) = { [a]:"))

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 4096 {
			return
		}
		tr := syntax.Parse(raw, syntax.Options{File: "fuzz.proto"})
		sum1 := compile.ExtractSummary(tr)
		sum2 := compile.ExtractSummary(tr)
		if !sum1.Equal(sum2) {
			t.Fatalf("ExtractSummary non-deterministic")
		}

		res, err := compile.Compile([]string{"fuzz.proto"}, compile.Options{
			Resolver:               source.MustNewMap(map[string][]byte{"fuzz.proto": raw}),
			IncludeStandardImports: true,
			IncludeImports:         true,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    true,
			Partial:                true,
		})
		if err != nil || res == nil {
			t.Fatalf("Compile(Partial: true) on present fuzz.proto failed: (%v, %v)", res, err)
		}
		for _, d := range res.Diagnostics() {
			if d.File == "fuzz.proto" && (d.Span.Start < 0 || d.Span.End < d.Span.Start || d.Span.End > len(raw)) {
				t.Fatalf("out-of-bounds diagnostic span %v for input len %d: %v", d.Span, len(raw), d)
			}
			for _, lbl := range d.Labels {
				lblFile := lbl.File
				if lblFile == "" {
					lblFile = d.File
				}
				if lblFile == "fuzz.proto" &&
					(lbl.Span.Start < 0 || lbl.Span.End < lbl.Span.Start || lbl.Span.End > len(raw)) {
					t.Fatalf("out-of-bounds label span %v for input len %d: %v", lbl.Span, len(raw), d)
				}
			}
		}

		_ = res.DescriptorSet()
		if cf, ok := res.FileByPath("fuzz.proto"); ok && cf != nil {
			if srcProto := cf.SourceProto(); srcProto != nil {
				if sci := srcProto.GetSourceCodeInfo(); sci != nil {
					for _, loc := range sci.GetLocation() {
						sp := loc.GetSpan()
						if len(sp) != 3 && len(sp) != 4 {
							t.Fatalf("invalid SourceCodeInfo span len %d: %v", len(sp), sp)
						}
						for _, v := range sp {
							if v < 0 {
								t.Fatalf("negative SourceCodeInfo coordinate in %v", sp)
							}
						}
					}
				}
			}
			_ = cf.RuntimeProto()
		}
	})
}
