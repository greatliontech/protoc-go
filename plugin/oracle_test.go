//go:build protocgo_oracle

package plugin

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/internal/testoracle"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"
)

const helperEnvKey = "PROTOCGO_ORACLE_PLUGIN_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnvKey) == "1" {
		if err := runOraclePluginHelper(); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runOraclePluginHelper() error {
	rawIn, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	reqProto := &pluginpb.CodeGeneratorRequest{}
	if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(rawIn, reqProto); err != nil {
		return err
	}
	params := ParseParameters(reqProto.GetParameter())
	mode, _ := params.Get("mode")

	switch mode {
	case "capture":
		resp := &pluginpb.CodeGeneratorResponse{
			SupportedFeatures: proto.Uint64(FeatureProto3Optional | FeatureSupportsEditions),
			MinimumEdition:    proto.Int32(int32(edition.Proto2)),
			MaximumEdition:    proto.Int32(int32(edition.Edition2026)),
			File: []*pluginpb.CodeGeneratorResponse_File{{
				Name:    proto.String("captured.hex"),
				Content: proto.String(hex.EncodeToString(rawIn)),
			}},
		}
		out, err := proto.MarshalOptions{Deterministic: true}.Marshal(resp)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(out)
		return err

	case "no_p3opt":
		opts := DefaultRunOptions()
		opts.Capabilities = Capabilities{SupportedFeatures: FeatureNone}
		return Run(context.Background(), bytes.NewReader(rawIn), os.Stdout, opts, noopHandler)

	case "no_editions":
		opts := DefaultRunOptions()
		opts.Capabilities = Capabilities{SupportedFeatures: FeatureProto3Optional}
		return Run(context.Background(), bytes.NewReader(rawIn), os.Stdout, opts, noopHandler)

	case "max_2024":
		opts := DefaultRunOptions()
		opts.Capabilities = Capabilities{
			SupportedFeatures: FeatureProto3Optional | FeatureSupportsEditions,
			MinimumEdition:    edition.Proto2,
			MaximumEdition:    edition.Edition2024,
		}
		return Run(context.Background(), bytes.NewReader(rawIn), os.Stdout, opts, noopHandler)

	case "base":
		return Run(context.Background(), bytes.NewReader(rawIn), os.Stdout, DefaultRunOptions(), baseHelperHandler)

	case "base_no_meta":
		return Run(context.Background(), bytes.NewReader(rawIn), os.Stdout, DefaultRunOptions(), baseNoMetaHelperHandler)

	case "ins":
		respProto, err := Execute(context.Background(), reqProto, DefaultRunOptions(), insHelperHandler)
		if err != nil {
			return err
		}
		// Split the second insertion across an initial insertion chunk and an
		// unnamed continuation chunk to verify continuation-chunk parity on insertions!
		respProto = splitSecondFileIntoContinuationChunk(respProto)
		out, err := proto.MarshalOptions{Deterministic: true}.Marshal(respProto)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(out)
		return err

	default:
		return errors.New("unknown helper mode: " + mode)
	}
}

func noopHandler(_ context.Context, _ *Request, resp *Response) error {
	gf, err := resp.NewGeneratedFile("noop.txt")
	if err != nil {
		return err
	}
	gf.P("ok")
	return nil
}

func baseHelperHandler(ctx context.Context, req *Request, resp *Response) error {
	if err := baseNoMetaHelperHandler(ctx, req, resp); err != nil {
		return err
	}
	_, err := resp.EmitMetadataSidecar(resp.Files()[0])
	return err
}

func baseNoMetaHelperHandler(_ context.Context, req *Request, resp *Response) error {
	f := req.FilesToGenerate()[0]
	msg := f.Messages().Get(0)

	gf, err := resp.NewGeneratedFile("gen/model.txt")
	if err != nil {
		return err
	}
	gf.P("// Header")
	s0 := gf.Len()
	gf.Printf("type %s {\n", msg.Name())
	gf.Annotate(msg, span.Span{Start: s0 + 5, End: s0 + 5 + len(msg.Name())})
	gf.P("    // ", InsertionPointMarker("members"))
	sTail := gf.Len()
	gf.P("} /* ", InsertionPointMarker("inline_doc"), " */")
	gf.Annotate(msg, span.Span{Start: sTail, End: sTail + 1})
	return nil
}

func insHelperHandler(_ context.Context, req *Request, resp *Response) error {
	f := req.FilesToGenerate()[0]
	msg := f.Messages().Get(0)
	fd0 := msg.Fields().Get(0)
	fd1 := msg.Fields().Get(1)

	ins1, err := resp.NewInsertion("gen/model.txt", "members")
	if err != nil {
		return err
	}
	ins1.P("// first member")
	b0 := ins1.Len()
	ins1.P("field ", fd0.Name(), ";")
	ins1.Annotate(fd0, span.Span{Start: b0 + 6, End: b0 + 6 + len(fd0.Name())})

	ins2, err := resp.NewInsertion("gen/model.txt", "members")
	if err != nil {
		return err
	}
	b1 := ins2.Len()
	ins2.Printf("field %s;", fd1.Name())
	ins2.Annotate(fd1, span.Span{Start: b1 + 6, End: b1 + 6 + len(fd1.Name())})

	insInline, err := resp.NewInsertion("gen/model.txt", "inline_doc")
	if err != nil {
		return err
	}
	insInline.Printf("// inline note")
	return nil
}

func splitSecondFileIntoContinuationChunk(in *pluginpb.CodeGeneratorResponse) *pluginpb.CodeGeneratorResponse {
	out := proto.Clone(in).(*pluginpb.CodeGeneratorResponse)
	if len(out.File) < 2 {
		return out
	}
	orig := out.File[1]
	text := orig.GetContent()
	mid := len(text) / 2
	firstHalf := proto.Clone(orig).(*pluginpb.CodeGeneratorResponse_File)
	firstHalf.Content = proto.String(text[:mid])
	secondHalf := &pluginpb.CodeGeneratorResponse_File{
		Content: proto.String(text[mid:]),
	}
	var rebuilt []*pluginpb.CodeGeneratorResponse_File
	rebuilt = append(rebuilt, out.File[0], firstHalf, secondHalf)
	rebuilt = append(rebuilt, out.File[2:]...)
	out.File = rebuilt
	return out
}

func TestCodeGeneratorRequestOracleParityAcrossEditionsAndRetention(t *testing.T) {
	t.Parallel()
	oracle := testoracle.Require(t)

	files := map[string][]byte{
		"acme/opts.proto": []byte(`edition = "2024";
package acme.opts;

import "google/protobuf/descriptor.proto";

extend google.protobuf.MessageOptions {
  string src_doc = 50001 [retention = RETENTION_SOURCE];
  string rt_tag = 50002 [retention = RETENTION_RUNTIME];
}
`),
		"acme/dep.proto": []byte(`// Non-generated dependency retaining RETENTION_SOURCE options in proto_file.
edition = "2024";
package acme.dep;

import option "acme/opts.proto";

export message Shared {
  option (acme.opts.src_doc) = "dep_src_kept";
  option (acme.opts.rt_tag) = "dep_rt_kept";
  string key = 1;
}
`),
		"acme/a_base.proto": []byte(`edition = "2026";
package acme.api;

import "acme/dep.proto";
import option "acme/opts.proto";

// Alpha message doc.
export message Alpha {
  option (acme.opts.src_doc) = "alpha_src_only";
  option (acme.opts.rt_tag) = "alpha_rt";
  acme.dep.Shared shared = 1;
}
`),
		"acme/b_top.proto": []byte(`edition = "2026";
package acme.api;

import "acme/a_base.proto";
import option "acme/opts.proto";

// Beta message doc.
export message Beta {
  option (acme.opts.src_doc) = "beta_src_only";
  Alpha alpha = 1;
}
`),
	}

	// Pass targets in reverse dependency order ("acme/b_top.proto" before "acme/a_base.proto")
	// to verify both `file_to_generate` caller-order preservation and topological `proto_file`!
	targets := []string{"acme/b_top.proto", "acme/a_base.proto"}
	param := "mode=capture,custom_key=val"

	outs, stderr, err := oracle.RunPlugins(t.Context(), testoracle.PluginRequest{
		Files:           files,
		Targets:         targets,
		StandardImports: testoracle.StandardImportsBefore,
		ExtraEnv:        []string{helperEnvKey + "=1"},
		Plugins: []testoracle.PluginDirective{{
			Name:      "capture",
			Parameter: param,
		}},
	})
	if err != nil {
		t.Fatalf("oracle.RunPlugins(capture) failed: %v\nstderr:\n%s", err, stderr)
	}

	oracleWire, err := hex.DecodeString(string(outs["captured.hex"]))
	if err != nil {
		t.Fatalf("hex.DecodeString: %v", err)
	}
	wantReq := &pluginpb.CodeGeneratorRequest{}
	if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(oracleWire, wantReq); err != nil {
		t.Fatalf("Unmarshal(wantReq): %v", err)
	}

	compOpts := compile.DefaultOptions()
	compOpts.Resolver = source.MustNewMap(files)
	compOpts.IncludeImports = true
	compOpts.IncludeSourceInfo = true
	compOpts.RetainSourceOptions = true

	compRes, err := compile.Compile(targets, compOpts)
	if err != nil {
		t.Fatalf("compile.Compile: %v", err)
	}

	gotReq, err := BuildRequest(compRes, RequestOptions{
		// Intentionally omit FilesToGenerate so BuildRequest exercises default
		// res.Entries() caller-order projection on reverse-topological targets!
		Parameter:         param,
		CompilerVersion:   wantReq.GetCompilerVersion(),
		IncludeSourceInfo: true,
	})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}

	// Re-unmarshal gotReq with an empty extension registry so unknown-field
	// representations match wire-for-wire!
	gotWire, err := proto.MarshalOptions{Deterministic: true}.Marshal(gotReq)
	if err != nil {
		t.Fatalf("Marshal(gotReq): %v", err)
	}
	gotNormalized := &pluginpb.CodeGeneratorRequest{}
	if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(gotWire, gotNormalized); err != nil {
		t.Fatalf("Unmarshal(gotNormalized): %v", err)
	}

	if !proto.Equal(gotNormalized, wantReq) {
		fmtText := prototext.MarshalOptions{Multiline: true, Resolver: new(protoregistry.Types)}
		t.Fatalf("CodeGeneratorRequest mismatch against reference compiler:\ngot:\n%s\nwant:\n%s",
			fmtText.Format(gotNormalized), fmtText.Format(wantReq))
	}
}

func TestInsertionPointsGeneratedCodeInfoAndCapabilitiesOracleParity(t *testing.T) {
	t.Parallel()
	oracle := testoracle.Require(t)

	ed2026Files := map[string][]byte{
		"order.proto": []byte(`edition = "2026";
package shop.v1;

export message Order {
  string order_id = 1;
  int64 total_cents = 2;
}
`),
	}

	// 1. Chained base + insertion plugins: verify exact generated text AND shifted `.pb.meta` GeneratedCodeInfo parity!
	oracleOuts, stderr, err := oracle.RunPlugins(t.Context(), testoracle.PluginRequest{
		Files:           ed2026Files,
		Targets:         []string{"order.proto"},
		StandardImports: testoracle.StandardImportsBefore,
		ExtraEnv:        []string{helperEnvKey + "=1"},
		Plugins: []testoracle.PluginDirective{
			{Name: "base", Parameter: "mode=base"},
			{Name: "ins", Parameter: "mode=ins"},
		},
	})
	if err != nil {
		t.Fatalf("oracle.RunPlugins(base+ins) failed: %v\nstderr:\n%s", err, stderr)
	}

	compRes, err := compile.Compile([]string{"order.proto"}, compile.Options{
		Resolver:               source.MustNewMap(ed2026Files),
		IncludeStandardImports: true,
		IncludeImports:         true,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("compile.Compile: %v", err)
	}
	rawReq, err := BuildRequest(compRes, DefaultRequestOptions())
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	hydrated, err := NewRequest(rawReq, DefaultHydrateOptions())
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}

	baseResp, err := Execute(t.Context(), rawReq, DefaultRunOptions(), baseHelperHandler)
	if err != nil {
		t.Fatalf("Execute(base): %v", err)
	}
	insResp, err := Execute(t.Context(), rawReq, DefaultRunOptions(), insHelperHandler)
	if err != nil {
		t.Fatalf("Execute(ins): %v", err)
	}
	insResp = splitSecondFileIntoContinuationChunk(insResp)
	out1, err := ApplyResponse("protoc-gen-base", hydrated.FilesToGenerate(), nil, baseResp)
	if err != nil {
		t.Fatalf("ApplyResponse(base): %v", err)
	}
	out2, err := ApplyResponse("protoc-gen-ins", hydrated.FilesToGenerate(), out1, insResp)
	if err != nil {
		t.Fatalf("ApplyResponse(ins): %v", err)
	}

	gotModel, ok := out2.File("gen/model.txt")
	if !ok {
		t.Fatalf("missing gen/model.txt in ApplyResponse output")
	}
	if gotModel.String() != string(oracleOuts["gen/model.txt"]) {
		t.Fatalf("spliced gen/model.txt mismatch against reference compiler:\ngot:\n%s\nwant:\n%s",
			gotModel.String(), oracleOuts["gen/model.txt"])
	}

	wantMeta := &descriptorpb.GeneratedCodeInfo{}
	if err := (prototext.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(oracleOuts["gen/model.txt.pb.meta"], wantMeta); err != nil {
		t.Fatalf("Unmarshal(oracle .pb.meta): %v", err)
	}
	if !proto.Equal(gotModel.GeneratedCodeInfo(), wantMeta) {
		fmtText := prototext.MarshalOptions{Multiline: true, Resolver: new(protoregistry.Types)}
		t.Fatalf("GeneratedCodeInfo shift mismatch against reference compiler:\ngot:\n%s\nwant:\n%s",
			fmtText.Format(gotModel.GeneratedCodeInfo()), fmtText.Format(wantMeta))
	}
	gotMetaSidecar, ok := out2.File("gen/model.txt.pb.meta")
	if !ok {
		t.Fatalf("missing gen/model.txt.pb.meta sidecar")
	}
	parsedGotSidecar := &descriptorpb.GeneratedCodeInfo{}
	if err := (prototext.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(gotMetaSidecar.Bytes(), parsedGotSidecar); err != nil {
		t.Fatalf("Unmarshal(got sidecar): %v", err)
	}
	if !proto.Equal(parsedGotSidecar, wantMeta) {
		t.Fatalf(".pb.meta sidecar GeneratedCodeInfo mismatch against reference compiler")
	}

	// 1b. Base plugin WITHOUT pre-existing `.pb.meta` + insertion plugin WITH GeneratedCodeInfo:
	// verify `.pb.meta` binary wire sidecar creation matches the reference compiler!
	oracleNoBaseMeta, stderrNoMeta, err := oracle.RunPlugins(t.Context(), testoracle.PluginRequest{
		Files:           ed2026Files,
		Targets:         []string{"order.proto"},
		StandardImports: testoracle.StandardImportsBefore,
		ExtraEnv:        []string{helperEnvKey + "=1"},
		Plugins: []testoracle.PluginDirective{
			{Name: "base", Parameter: "mode=base_no_meta"},
			{Name: "ins", Parameter: "mode=ins"},
		},
	})
	if err != nil {
		t.Fatalf("oracle.RunPlugins(base_no_meta+ins) failed: %v\nstderr:\n%s", err, stderrNoMeta)
	}
	baseNoMetaResp, err := Execute(t.Context(), rawReq, DefaultRunOptions(), baseNoMetaHelperHandler)
	if err != nil {
		t.Fatalf("Execute(base_no_meta): %v", err)
	}
	// Strip in-memory GeneratedCodeInfo on base file chunk to match subprocess wire protocol!
	for _, f := range baseNoMetaResp.File {
		f.GeneratedCodeInfo = nil
	}
	outNoMeta1, err := ApplyResponse("protoc-gen-base", hydrated.FilesToGenerate(), nil, baseNoMetaResp)
	if err != nil {
		t.Fatalf("ApplyResponse(base_no_meta): %v", err)
	}
	outNoMeta2, err := ApplyResponse("protoc-gen-ins", hydrated.FilesToGenerate(), outNoMeta1, insResp)
	if err != nil {
		t.Fatalf("ApplyResponse(ins onto base_no_meta): %v", err)
	}
	gotCreatedSidecar, ok := outNoMeta2.File("gen/model.txt.pb.meta")
	if !ok {
		t.Fatalf("expected gen/model.txt.pb.meta to be created by ApplyResponse")
	}
	wantWireMeta := &descriptorpb.GeneratedCodeInfo{}
	if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(oracleNoBaseMeta["gen/model.txt.pb.meta"], wantWireMeta); err != nil {
		t.Fatalf("Unmarshal(oracle wire .pb.meta): %v", err)
	}
	gotWireMeta := &descriptorpb.GeneratedCodeInfo{}
	if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(gotCreatedSidecar.Bytes(), gotWireMeta); err != nil {
		t.Fatalf("Unmarshal(got wire .pb.meta): %v", err)
	}
	if !proto.Equal(gotWireMeta, wantWireMeta) {
		fmtText := prototext.MarshalOptions{Multiline: true, Resolver: new(protoregistry.Types)}
		t.Fatalf("created binary wire .pb.meta mismatch against reference compiler:\ngot:\n%s\nwant:\n%s",
			fmtText.Format(gotWireMeta), fmtText.Format(wantWireMeta))
	}

	// 2. Capability gate rejection parity (`no_editions`, `max_2024`, and `no_p3opt`)!
	for _, rejectMode := range []string{"no_editions", "max_2024"} {
		_, _, oErr := oracle.RunPlugins(t.Context(), testoracle.PluginRequest{
			Files:           ed2026Files,
			Targets:         []string{"order.proto"},
			StandardImports: testoracle.StandardImportsBefore,
			ExtraEnv:        []string{helperEnvKey + "=1"},
			Plugins:         []testoracle.PluginDirective{{Name: "gate", Parameter: "mode=" + rejectMode}},
		})
		var oracleCompErr *testoracle.CompileError
		if !errors.As(oErr, &oracleCompErr) {
			t.Fatalf("oracle %s on Edition 2026 target err = %v, want *testoracle.CompileError", rejectMode, oErr)
		}
	}

	p3OptFiles := map[string][]byte{
		"p3.proto": []byte("syntax = \"proto3\";\npackage p3;\nmessage Item { optional string tag = 1; }\n"),
	}
	var p3OracleCompErr *testoracle.CompileError
	if _, _, oErr := oracle.RunPlugins(t.Context(), testoracle.PluginRequest{
		Files:           p3OptFiles,
		Targets:         []string{"p3.proto"},
		StandardImports: testoracle.StandardImportsBefore,
		ExtraEnv:        []string{helperEnvKey + "=1"},
		Plugins:         []testoracle.PluginDirective{{Name: "gate", Parameter: "mode=no_p3opt"}},
	}); !errors.As(oErr, &p3OracleCompErr) {
		t.Fatalf("oracle plugin lacking FEATURE_PROTO3_OPTIONAL err = %v, want *testoracle.CompileError", oErr)
	}
}
