package plugin

import (
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/pluginpb"
	"pgregory.net/rapid"
)

func TestBuildRequestRetentionSplitOptionImportsAndHydration(t *testing.T) {
	t.Parallel()

	files := map[string][]byte{
		"acme/feat.proto": []byte(`edition = "2024";
package acme.feat;

import "google/protobuf/descriptor.proto";

export message CustomFeatures {
  bool strict_wire = 1 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    targets = TARGET_TYPE_MESSAGE,
    feature_support = {
      edition_introduced: EDITION_2023
    },
    edition_defaults = { edition: EDITION_LEGACY, value: "false" },
    edition_defaults = { edition: EDITION_2024, value: "true" }
  ];
}

extend google.protobuf.FeatureSet {
  CustomFeatures custom = 9991;
}
`),
		"acme/opt.proto": []byte(`edition = "2024";
package acme.opt;

import "google/protobuf/descriptor.proto";

extend google.protobuf.MessageOptions {
  // SourceNote extension doc.
  string source_note = 50001 [retention = RETENTION_SOURCE];
  string runtime_tag = 50002 [retention = RETENTION_RUNTIME];
}
`),
		"acme/dep.proto": []byte(`edition = "2024";
package acme.dep;

import "acme/feat.proto";
import option "acme/opt.proto";

// SharedDep doc comment.
export message SharedDep {
  option (acme.opt.source_note) = "kept_on_non_generated_dep";
  option (acme.opt.runtime_tag) = "dep_rt";
  string id = 1;
}
`),
		"acme/service.proto": []byte(`// File header comment on service.proto.
edition = "2024";
package acme.svc;

import "acme/dep.proto";
import "acme/feat.proto";
import option "acme/opt.proto";

option features.(acme.feat.custom).strict_wire = false;

// Account doc comment.
export message Account {
  option (acme.opt.source_note) = "stripped_from_proto_file_kept_in_source_fds";
  option (acme.opt.runtime_tag) = "acct_rt";
  // Owner identifier.
  acme.dep.SharedDep owner = 1; // inline trailing
}
`),
	}

	compOpts := compile.DefaultOptions()
	compOpts.Resolver = source.MustNewMap(files)
	compOpts.IncludeImports = true
	compOpts.IncludeSourceInfo = true
	compOpts.RetainSourceOptions = true

	compRes, err := compile.Compile([]string{"acme/service.proto"}, compOpts)
	if err != nil {
		t.Fatalf("compile.Compile: %v", err)
	}

	ver := &pluginpb.Version{Major: proto.Int32(1), Minor: proto.Int32(2), Patch: proto.Int32(3)}
	rawReq, err := BuildRequest(compRes, RequestOptions{
		FilesToGenerate:   []string{"acme/service.proto"},
		Parameter:         "paths=source_relative,lang=rust,lang=zig,annotate",
		CompilerVersion:   ver,
		IncludeSourceInfo: true,
	})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}

	// 1. Verify topological order across both `dependency` and `option_dependency`!
	var protoNames []string
	for _, fp := range rawReq.GetProtoFile() {
		protoNames = append(protoNames, fp.GetName())
	}
	idxOpt := slices.Index(protoNames, "acme/opt.proto")
	idxDep := slices.Index(protoNames, "acme/dep.proto")
	idxFeat := slices.Index(protoNames, "acme/feat.proto")
	idxSvc := slices.Index(protoNames, "acme/service.proto")
	if idxOpt < 0 || idxDep < 0 || idxFeat < 0 || idxSvc < 0 {
		t.Fatalf("missing expected files in proto_file: %v", protoNames)
	}
	if idxOpt >= idxDep || idxDep >= idxSvc || idxFeat >= idxSvc {
		t.Fatalf("proto_file violates dependency/option_dependency topological order: %v", protoNames)
	}

	// 2. Verify `source_file_descriptors` contains ONLY `file_to_generate` (`acme/service.proto`).
	if len(rawReq.GetSourceFileDescriptors()) != 1 || rawReq.GetSourceFileDescriptors()[0].GetName() != "acme/service.proto" {
		t.Fatalf("unexpected source_file_descriptors: %v", rawReq.GetSourceFileDescriptors())
	}

	// 3. Round-trip rawReq through wire bytes with an EMPTY extension registry (simulating subprocess stdin!)
	// and verify NewRequest hydrates custom options AND custom FeatureSet extensions cleanly!
	wireBytes, err := proto.Marshal(rawReq)
	if err != nil {
		t.Fatalf("proto.Marshal: %v", err)
	}
	wireDecoded := &pluginpb.CodeGeneratorRequest{}
	if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(wireBytes, wireDecoded); err != nil {
		t.Fatalf("proto.Unmarshal: %v", err)
	}

	hydrated, err := NewRequest(wireDecoded, DefaultHydrateOptions())
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}

	// Verify Parameters parsing!
	params := hydrated.Parameters()
	if !params.Has("annotate") || params.Has("missing") {
		t.Fatalf("unexpected Has() on Parameters: %+v", params.All())
	}
	if gotLang, ok := params.Get("lang"); !ok || gotLang != "zig" {
		t.Fatalf("Parameters.Get(lang) = (%q, %v), want (zig, true)", gotLang, ok)
	}
	if !slices.Equal(params.Values("lang"), []string{"rust", "zig"}) {
		t.Fatalf("Parameters.Values(lang) = %v", params.Values("lang"))
	}
	if len(params.All()) != 4 {
		t.Fatalf("Parameters.All() len = %d, want 4", len(params.All()))
	}
	if hydrated.Proto() == nil || !proto.Equal(hydrated.CompilerVersion(), ver) {
		t.Fatalf("hydrated Proto/CompilerVersion mismatch: %v", hydrated.CompilerVersion())
	}

	// Verify RETENTION_SOURCE split between SourceSet() and RuntimeSet():
	// - On generated `acme/service.proto`: `source_note` is present in SourceSet() and stripped in RuntimeSet()!
	// - On non-generated `acme/dep.proto`: `source_note` is preserved even in RuntimeSet()!
	srcNoteXT, err := hydrated.SourceSet().Types().FindExtensionByName("acme.opt.source_note")
	if err != nil {
		t.Fatalf("FindExtensionByName(source_note): %v", err)
	}
	svcSrc := hydrated.FilesToGenerate()[0]
	svcRt := hydrated.RuntimeFilesToGenerate()[0]
	acctSrc := svcSrc.Messages().ByName("Account")
	acctRt := svcRt.Messages().ByName("Account")
	if got := proto.GetExtension(acctSrc.Options(), srcNoteXT); got != "stripped_from_proto_file_kept_in_source_fds" {
		t.Fatalf("SourceSet Account source_note = %v", got)
	}
	if proto.HasExtension(acctRt.Options(), srcNoteXT) {
		t.Fatalf("RuntimeSet Account should have RETENTION_SOURCE source_note stripped!")
	}
	depRt, ok := hydrated.RuntimeSet().FileByPath("acme/dep.proto")
	if !ok {
		t.Fatalf("missing acme/dep.proto in RuntimeSet")
	}
	sharedDepRt := depRt.Messages().ByName("SharedDep")
	if got := proto.GetExtension(sharedDepRt.Options(), srcNoteXT); got != "kept_on_non_generated_dep" {
		t.Fatalf("non-generated dep in proto_file should retain RETENTION_SOURCE option, got %v", got)
	}

	// Verify custom FeatureSet extension (`acme.feat.custom`) was hydrated & resolved!
	featXT, err := hydrated.SourceSet().Types().FindExtensionByName("acme.feat.custom")
	if err != nil {
		t.Fatalf("FindExtensionByName(acme.feat.custom): %v", err)
	}
	depSrc, _ := hydrated.SourceSet().FileByPath("acme/dep.proto")
	depCustomFeat := proto.GetExtension(depSrc.ResolvedFeatures(), featXT).(protoreflect.ProtoMessage).ProtoReflect()
	svcCustomFeat := proto.GetExtension(svcSrc.ResolvedFeatures(), featXT).(protoreflect.ProtoMessage).ProtoReflect()
	strictFD := depCustomFeat.Descriptor().Fields().ByName("strict_wire")
	if !depCustomFeat.Get(strictFD).Bool() {
		t.Fatalf("expected Edition 2024 default strict_wire=true on dep.proto")
	}
	if svcCustomFeat.Get(strictFD).Bool() {
		t.Fatalf("expected overridden strict_wire=false on service.proto")
	}

	// Verify Comments() and SourcePath()!
	fileComms := hydrated.Comments(svcSrc)
	if !strings.Contains(fileComms.Leading, "File header comment") {
		t.Fatalf("unexpected file Comments: %+v", fileComms)
	}
	extComms := hydrated.Comments(srcNoteXT.TypeDescriptor())
	if !strings.Contains(extComms.Leading, "SourceNote extension doc.") {
		t.Fatalf("Comments(ExtensionTypeDescriptor) = %+v, want SourceNote extension doc", extComms)
	}
	ownerFD := acctSrc.Fields().ByName("owner")
	ownerComms := hydrated.Comments(ownerFD)
	if !strings.Contains(ownerComms.Leading, "Owner identifier.") || !strings.Contains(ownerComms.Trailing, "inline trailing") {
		t.Fatalf("unexpected field Comments: %+v", ownerComms)
	}
	if gotPath := SourcePath(ownerFD); !slices.Equal([]int32(gotPath), []int32{4, 0, 2, 0}) {
		t.Fatalf("SourcePath(Account.owner) = %v, want [4 0 2 0]", gotPath)
	}

	// Verify BuildRequestFromSet produces an equivalent CodeGeneratorRequest!
	fromSetReq, err := BuildRequestFromSet(compRes.Set(), RequestOptions{
		FilesToGenerate:   []string{"acme/service.proto"},
		Parameter:         rawReq.GetParameter(),
		CompilerVersion:   ver,
		IncludeSourceInfo: true,
	})
	if err != nil {
		t.Fatalf("BuildRequestFromSet: %v", err)
	}
	if !proto.Equal(rawReq, fromSetReq) {
		t.Fatalf("BuildRequest vs BuildRequestFromSet mismatch:\ngot:  %v\nwant: %v", fromSetReq, rawReq)
	}

	// Verify BuildRequest and BuildRequestFromSet also match on schemas with custom options
	// and built-in feature extensions when no custom FeatureSet extension is declared!
	noCustomFeatRes, err := compile.Compile([]string{"acme/plain.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/opt.proto": []byte(`syntax = "proto2";
package acme.opt;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  optional string src_note = 50001 [retention = RETENTION_SOURCE];
  optional string rt_note = 50002;
}
`),
			"acme/dep.proto": []byte(`edition = "2024";
package acme.dep;
import option "acme/opt.proto";
export message Dep {
  option (acme.opt.src_note) = "dep_src";
  option (acme.opt.rt_note) = "dep_rt";
}
`),
			"acme/plain.proto": []byte(`edition = "2024";
package acme.plain;
import "acme/dep.proto";
import "google/protobuf/go_features.proto";
import option "acme/opt.proto";
option features.(pb.go).api_level = API_OPAQUE;
export message Plain {
  option (acme.opt.src_note) = "plain_src";
  option (acme.opt.rt_note) = "plain_rt";
  acme.dep.Dep dep = 1;
}
`),
		}),
		IncludeStandardImports: true,
		IncludeImports:         true,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("compile.Compile(no custom FeatureSet ext): %v", err)
	}
	noCustomFeatReq, err := BuildRequest(noCustomFeatRes, RequestOptions{
		FilesToGenerate:   []string{"acme/plain.proto"},
		IncludeSourceInfo: true,
	})
	if err != nil {
		t.Fatalf("BuildRequest(no custom FeatureSet ext): %v", err)
	}
	noCustomFeatFromSet, err := BuildRequestFromSet(noCustomFeatRes.Set(), RequestOptions{
		FilesToGenerate:   []string{"acme/plain.proto"},
		IncludeSourceInfo: true,
	})
	if err != nil {
		t.Fatalf("BuildRequestFromSet(no custom FeatureSet ext): %v", err)
	}
	if !proto.Equal(noCustomFeatReq, noCustomFeatFromSet) {
		t.Fatalf("BuildRequest vs BuildRequestFromSet mismatch without custom FeatureSet extensions:\ngot:  %v\nwant: %v", noCustomFeatFromSet, noCustomFeatReq)
	}

	// Verify IncludeSourceInfo: false strips SourceCodeInfo identically on BuildRequest and BuildRequestFromSet!
	noSCIReq, err := BuildRequest(compRes, RequestOptions{
		FilesToGenerate:   []string{"acme/service.proto"},
		IncludeSourceInfo: false,
	})
	if err != nil {
		t.Fatalf("BuildRequest(IncludeSourceInfo=false): %v", err)
	}
	noSCIFromSet, err := BuildRequestFromSet(compRes.Set(), RequestOptions{
		FilesToGenerate:   []string{"acme/service.proto"},
		IncludeSourceInfo: false,
	})
	if err != nil {
		t.Fatalf("BuildRequestFromSet(IncludeSourceInfo=false): %v", err)
	}
	if !proto.Equal(noSCIReq, noSCIFromSet) {
		t.Fatalf("IncludeSourceInfo=false BuildRequest vs BuildRequestFromSet mismatch")
	}
	for _, fp := range noSCIReq.GetProtoFile() {
		if fp.GetSourceCodeInfo() != nil {
			t.Fatalf("expected nil SourceCodeInfo in proto_file when IncludeSourceInfo=false")
		}
	}
	for _, sfp := range noSCIReq.GetSourceFileDescriptors() {
		if sfp.GetSourceCodeInfo() != nil {
			t.Fatalf("expected nil SourceCodeInfo in source_file_descriptors when IncludeSourceInfo=false")
		}
	}

	// Verify BuildRequest with empty FilesToGenerate preserves reverse-topological caller entry order!
	revRes, err := compile.Compile([]string{"acme/service.proto", "acme/dep.proto"}, compOpts)
	if err != nil {
		t.Fatalf("compile.Compile(reverse entries): %v", err)
	}
	revReq, err := BuildRequest(revRes, DefaultRequestOptions())
	if err != nil {
		t.Fatalf("BuildRequest(default FilesToGenerate): %v", err)
	}
	if !slices.Equal(revReq.GetFileToGenerate(), []string{"acme/service.proto", "acme/dep.proto"}) {
		t.Fatalf("default FilesToGenerate = %v, want caller entry order [acme/service.proto acme/dep.proto]", revReq.GetFileToGenerate())
	}

	// Exhaustive SourcePath matrix across all descriptor kinds!
	spRes, err := compile.Compile([]string{"paths.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"paths.proto": []byte(`syntax = "proto2";
package sp;

enum TopEnum {
  TOP_ZERO = 0;
  TOP_ONE = 1;
}

message Outer {
  extensions 100 to 199;
  oneof choice {
    string pick_a = 1;
  }
  enum InnerEnum {
    IN_ZERO = 0;
  }
  message Inner {
    optional int32 leaf = 1;
  }
  extend Outer {
    optional string nested_ext = 101;
  }
}

extend Outer {
  optional int32 top_ext = 100;
}

service Api {
  rpc Call(Outer) returns (Outer);
}
`),
		}),
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("compile.Compile(paths.proto): %v", err)
	}
	spFile, _ := spRes.Set().FileByPath("paths.proto")
	if SourcePath(nil) != nil || SourcePath(spFile) != nil {
		t.Fatalf("SourcePath(nil/file) should be nil")
	}
	topEnum := spFile.Enums().ByName("TopEnum")
	outerMsg := spFile.Messages().ByName("Outer")
	innerEnum := outerMsg.Enums().ByName("InnerEnum")
	innerMsg := outerMsg.Messages().ByName("Inner")
	topExt := spFile.Extensions().ByName("top_ext")
	nestedExt := outerMsg.Extensions().ByName("nested_ext")
	topExtXT, _ := spRes.Set().Types().FindExtensionByName("sp.top_ext")
	apiSvc := spFile.Services().ByName("Api")
	pathChecks := []struct {
		name string
		desc protoreflect.Descriptor
		want []int32
	}{
		{"TopEnum", topEnum, []int32{5, 0}},
		{"TopEnum.TOP_ONE", topEnum.Values().ByName("TOP_ONE"), []int32{5, 0, 2, 1}},
		{"Outer", outerMsg, []int32{4, 0}},
		{"Outer.choice", outerMsg.Oneofs().ByName("choice"), []int32{4, 0, 8, 0}},
		{"Outer.pick_a", outerMsg.Fields().ByName("pick_a"), []int32{4, 0, 2, 0}},
		{"Outer.InnerEnum", innerEnum, []int32{4, 0, 4, 0}},
		{"Outer.InnerEnum.IN_ZERO", innerEnum.Values().ByName("IN_ZERO"), []int32{4, 0, 4, 0, 2, 0}},
		{"Outer.Inner", innerMsg, []int32{4, 0, 3, 0}},
		{"Outer.Inner.leaf", innerMsg.Fields().ByName("leaf"), []int32{4, 0, 3, 0, 2, 0}},
		{"Outer.nested_ext", nestedExt, []int32{4, 0, 6, 0}},
		{"top_ext", topExt, []int32{7, 0}},
		{"top_ext_xt", topExtXT.TypeDescriptor(), []int32{7, 0}},
		{"Api", apiSvc, []int32{6, 0}},
		{"Api.Call", apiSvc.Methods().ByName("Call"), []int32{6, 0, 2, 0}},
	}
	for _, pc := range pathChecks {
		if got := SourcePath(pc.desc); !slices.Equal([]int32(got), pc.want) {
			t.Fatalf("SourcePath(%s) = %v, want %v", pc.name, got, pc.want)
		}
	}

	// Error cases on BuildRequest / NewRequest!
	if _, err := BuildRequest(nil, DefaultRequestOptions()); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest on nil compile.Result, got %v", err)
	}
	if _, err := NewRequest(nil, DefaultHydrateOptions()); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest on nil CodeGeneratorRequest, got %v", err)
	}
	if _, err := NewRequest(&pluginpb.CodeGeneratorRequest{}, DefaultHydrateOptions()); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest on empty file_to_generate, got %v", err)
	}
}

func TestParseParametersAndTopologicalOrderInvarianceRapid(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 6).Draw(rt, "n_params")
		var parts []string
		wantLast := make(map[string]string)
		for i := range n {
			k := rapid.SampledFrom([]string{"paths", "module", "opt", "flag"}).Draw(rt, "k")
			hasVal := rapid.Bool().Draw(rt, "has_val")
			if hasVal {
				v := rapid.SampledFrom([]string{"a", "b=c", ""}).Draw(rt, "v")
				parts = append(parts, k+"="+v)
				wantLast[k] = v
			} else {
				parts = append(parts, k)
				wantLast[k] = ""
			}
			_ = i
		}
		raw := strings.Join(parts, ",")
		parsed := ParseParameters(raw)
		if parsed.Raw() != raw {
			rt.Fatalf("Raw() = %q, want %q", parsed.Raw(), raw)
		}
		for k, want := range wantLast {
			got, ok := parsed.Get(k)
			if !ok || got != want || !parsed.Has(k) {
				rt.Fatalf("Get(%q) = (%q, %v), want (%q, true)", k, got, ok, want)
			}
		}

		// Multi-entry topological ordering property: regardless of whether
		// FilesToGenerate is ["a.proto", "b.proto"] or ["b.proto", "a.proto"],
		// every dependency in proto_file MUST appear before its importer!
		reverseTargets := rapid.Bool().Draw(rt, "reverse_targets")
		targets := []string{"a.proto", "b.proto"}
		if reverseTargets {
			targets = []string{"b.proto", "a.proto"}
		}
		cRes, err := compile.Compile([]string{"a.proto", "b.proto"}, compile.Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a.proto": []byte("edition = \"2026\";\npackage p;\nexport message A { int32 x = 1; }\n"),
				"b.proto": []byte("edition = \"2026\";\npackage p;\nimport \"a.proto\";\nexport message B { A a = 1; }\n"),
			}),
			IncludeStandardImports: true,
			IncludeImports:         true,
			RetainSourceOptions:    true,
		})
		if err != nil {
			rt.Fatalf("Compile: %v", err)
		}
		req, err := BuildRequest(cRes, RequestOptions{FilesToGenerate: targets})
		if err != nil {
			rt.Fatalf("BuildRequest: %v", err)
		}
		if !slices.Equal(req.GetFileToGenerate(), targets) {
			rt.Fatalf("file_to_generate = %v, want exact caller order %v", req.GetFileToGenerate(), targets)
		}
		seen := make(map[string]bool)
		for _, fdp := range req.GetProtoFile() {
			for _, dep := range fdp.GetDependency() {
				if !seen[dep] {
					rt.Fatalf("dependency %q appeared after importer %q in %v", dep, fdp.GetName(), req.GetProtoFile())
				}
			}
			seen[fdp.GetName()] = true
		}
	})
}

func BenchmarkBuildAndHydrateRequest(b *testing.B) {
	cRes, err := compile.Compile([]string{"acme/service.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/common.proto":  []byte("edition = \"2024\";\npackage acme;\nexport message Item { string id = 1; }\n"),
			"acme/service.proto": []byte("edition = \"2024\";\npackage acme;\nimport \"acme/common.proto\";\nimport \"google/protobuf/timestamp.proto\";\nexport message Envelope { Item item = 1; google.protobuf.Timestamp ts = 2; }\nservice Api { rpc Send(Envelope) returns (Envelope); }\n"),
		}),
		IncludeStandardImports: true,
		IncludeImports:         true,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		b.Fatal(err)
	}
	reqOpts := RequestOptions{
		FilesToGenerate:   []string{"acme/service.proto"},
		Parameter:         "paths=source_relative",
		IncludeSourceInfo: true,
	}
	hydOpts := DefaultHydrateOptions()

	b.ReportAllocs()
	for b.Loop() {
		raw, err := BuildRequest(cRes, reqOpts)
		if err != nil {
			b.Fatal(err)
		}
		req, err := NewRequest(raw, hydOpts)
		if err != nil {
			b.Fatal(err)
		}
		runtime.KeepAlive(req)
	}
}

func BenchmarkBuildRequestMultiPlugin(b *testing.B) {
	cRes, err := compile.Compile([]string{"acme/service.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/opt.proto":     []byte("edition = \"2024\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { string src_note = 50001 [retention = RETENTION_SOURCE]; }\n"),
			"acme/common.proto":  []byte("edition = \"2024\";\npackage acme;\nimport option \"acme/opt.proto\";\nexport message Item { option (acme.src_note) = \"kept\"; string id = 1; }\n"),
			"acme/service.proto": []byte("edition = \"2024\";\npackage acme;\nimport \"acme/common.proto\";\nimport \"google/protobuf/timestamp.proto\";\nimport option \"acme/opt.proto\";\nexport message Envelope { option (acme.src_note) = \"stripped\"; Item item = 1; google.protobuf.Timestamp ts = 2; }\nservice Api { rpc Send(Envelope) returns (Envelope); }\n"),
		}),
		IncludeStandardImports: true,
		IncludeImports:         true,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		b.Fatal(err)
	}
	pluginOpts := []RequestOptions{
		{FilesToGenerate: []string{"acme/service.proto"}, Parameter: "paths=source_relative", IncludeSourceInfo: true},
		{FilesToGenerate: []string{"acme/service.proto"}, Parameter: "paths=source_relative,require_unimplemented_servers=false", IncludeSourceInfo: true},
		{FilesToGenerate: []string{"acme/service.proto"}, Parameter: "lang=go", IncludeSourceInfo: true},
		{FilesToGenerate: []string{"acme/service.proto"}, Parameter: "annotate_code", IncludeSourceInfo: true},
	}

	b.ReportAllocs()
	for b.Loop() {
		for _, opt := range pluginOpts {
			raw, err := BuildRequest(cRes, opt)
			if err != nil {
				b.Fatal(err)
			}
			runtime.KeepAlive(raw)
		}
	}
}

func TestBuildAndNewRequestDeduplicatesFilesToGenerate(t *testing.T) {
	t.Parallel()

	cRes, err := compile.Compile([]string{"a.proto", "b.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a.proto": []byte("syntax = \"proto3\";\npackage acme;\nmessage A { int32 x = 1; }\n"),
			"b.proto": []byte("syntax = \"proto3\";\npackage acme;\nimport \"a.proto\";\nmessage B { A a = 1; }\n"),
		}),
		IncludeStandardImports: true,
		IncludeImports:         true,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	dups := []string{"b.proto", "a.proto", "b.proto", "a.proto"}
	want := []string{"b.proto", "a.proto"}

	rawFromCompile, err := BuildRequest(cRes, RequestOptions{FilesToGenerate: dups})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if !slices.Equal(rawFromCompile.GetFileToGenerate(), want) {
		t.Fatalf("BuildRequest FileToGenerate = %v, want %v", rawFromCompile.GetFileToGenerate(), want)
	}

	rawFromSet, err := BuildRequestFromSet(cRes.Set(), RequestOptions{FilesToGenerate: dups})
	if err != nil {
		t.Fatalf("BuildRequestFromSet: %v", err)
	}
	if !slices.Equal(rawFromSet.GetFileToGenerate(), want) {
		t.Fatalf("BuildRequestFromSet FileToGenerate = %v, want %v", rawFromSet.GetFileToGenerate(), want)
	}

	rawWithDups := proto.Clone(rawFromCompile).(*pluginpb.CodeGeneratorRequest)
	rawWithDups.FileToGenerate = dups
	hydrated, err := NewRequest(rawWithDups, DefaultHydrateOptions())
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if !slices.Equal(hydrated.Proto().GetFileToGenerate(), want) {
		t.Fatalf("NewRequest Proto().FileToGenerate = %v, want %v", hydrated.Proto().GetFileToGenerate(), want)
	}
	if len(hydrated.FilesToGenerate()) != 2 || hydrated.FilesToGenerate()[0].Path() != "b.proto" || hydrated.FilesToGenerate()[1].Path() != "a.proto" {
		t.Fatalf("NewRequest FilesToGenerate() = %v, want [b.proto a.proto]", hydrated.FilesToGenerate())
	}
	if len(hydrated.RuntimeFilesToGenerate()) != 2 || hydrated.RuntimeFilesToGenerate()[0].Path() != "b.proto" || hydrated.RuntimeFilesToGenerate()[1].Path() != "a.proto" {
		t.Fatalf("NewRequest RuntimeFilesToGenerate() = %v, want [b.proto a.proto]", hydrated.RuntimeFilesToGenerate())
	}
}
