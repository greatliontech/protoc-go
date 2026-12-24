package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"
	"pgregory.net/rapid"
)

func TestRunExecuteCapabilitiesContinuationsInsertionsAndAnnotations(t *testing.T) {
	t.Parallel()

	compRes, err := compile.Compile([]string{"svc.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"svc.proto": []byte(`edition = "2026";
package acme.v1;

export message Order {
  string id = 1;
  int64 cents = 2;
}
`),
		}),
		IncludeStandardImports: true,
		IncludeImports:         true,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	rawReq, err := BuildRequest(compRes, DefaultRequestOptions())
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	reqWire, err := proto.Marshal(rawReq)
	if err != nil {
		t.Fatalf("Marshal(rawReq): %v", err)
	}

	// 1. Run base plugin over pure io.Reader / io.Writer!
	var baseOutBuf bytes.Buffer
	err = Run(t.Context(), bytes.NewReader(reqWire), &baseOutBuf, DefaultRunOptions(), func(_ context.Context, req *Request, resp *Response) error {
		f := req.FilesToGenerate()[0]
		orderMsg := f.Messages().ByName("Order")
		gf, err := resp.NewGeneratedFile("gen/order.rs")
		if err != nil {
			return err
		}
		gf.P("// Generated header")
		start := gf.Len()
		gf.Printf("pub struct %s {\n", orderMsg.Name())
		end := gf.Len()
		gf.AnnotateSemantic(orderMsg, descriptorpb.GeneratedCodeInfo_Annotation_SET, span.Span{Start: start, End: end})
		gf.P("    // ", InsertionPointMarker("fields"))
		tailStart := gf.Len()
		gf.P("} /* ", InsertionPointMarker("inline_traits"), " */")
		gf.Annotate(orderMsg, span.Span{Start: tailStart, End: tailStart + 1})

		// Skipped file must not appear in response!
		skipped, err := resp.NewGeneratedFile("gen/skipped.rs")
		if err != nil {
			return err
		}
		skipped.P("unused")
		skipped.Skip()

		if _, err := resp.EmitMetadataSidecar(gf); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Run(base): %v", err)
	}

	baseResp, err := UnmarshalResponse(baseOutBuf.Bytes())
	if err != nil {
		t.Fatalf("UnmarshalResponse(baseResp): %v", err)
	}
	if _, err := UnmarshalResponse([]byte{0xff, 0xff, 0xff}); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("expected ErrInvalidResponse on truncated wire response, got %v", err)
	}
	hydratedReq, _ := NewRequest(rawReq, DefaultHydrateOptions())
	outSet, err := ApplyResponse("protoc-gen-base", hydratedReq.FilesToGenerate(), nil, baseResp)
	if err != nil {
		t.Fatalf("ApplyResponse(base): %v", err)
	}
	if _, skippedPresent := outSet.File("gen/skipped.rs"); skippedPresent {
		t.Fatalf("skipped file leaked into OutputSet")
	}

	// 2. Run second plugin emitting TWO indented insertions to `fields` (preserving order!)
	// plus an inline `/* @@protoc_insertion_point(inline_traits) */` insertion!
	insResp, err := Execute(t.Context(), rawReq, DefaultRunOptions(), func(_ context.Context, req *Request, resp *Response) error {
		f := req.FilesToGenerate()[0]
		orderMsg := f.Messages().ByName("Order")
		idFD := orderMsg.Fields().ByName("id")
		centsFD := orderMsg.Fields().ByName("cents")

		ins1, err := resp.NewInsertion("gen/order.rs", "fields")
		if err != nil {
			return err
		}
		b1 := ins1.Len()
		ins1.P("pub id: String,")
		ins1.Annotate(idFD, span.Span{Start: b1 + 4, End: b1 + 6})

		ins2, err := resp.NewInsertion("gen/order.rs", "fields")
		if err != nil {
			return err
		}
		b2 := ins2.Len()
		ins2.Printf("pub cents: i64,") // intentionally omit trailing '\n' to test automatic newline termination!
		ins2.Annotate(centsFD, span.Span{Start: b2 + 4, End: b2 + 9})

		insInline, err := resp.NewInsertion("gen/order.rs", "inline_traits")
		if err != nil {
			return err
		}
		insInline.Printf("// impl Clone")
		return nil
	})
	if err != nil {
		t.Fatalf("Execute(ins): %v", err)
	}

	mergedSet, err := ApplyResponse("protoc-gen-ins", hydratedReq.FilesToGenerate(), outSet, insResp)
	if err != nil {
		t.Fatalf("ApplyResponse(ins): %v", err)
	}
	orderFile, ok := mergedSet.File("gen/order.rs")
	if !ok {
		t.Fatalf("missing gen/order.rs in mergedSet")
	}
	gotText := orderFile.String()
	wantBlock := "pub struct Order {\n    pub id: String,\n    pub cents: i64,\n    // @@protoc_insertion_point(fields)\n} // impl Clone\n/* @@protoc_insertion_point(inline_traits) */\n"
	if !strings.Contains(gotText, wantBlock) {
		t.Fatalf("unexpected spliced text:\ngot:\n%s\nwant substring:\n%s", gotText, wantBlock)
	}

	// Verify shifted GeneratedCodeInfo annotations point to exact slices in `gotText`!
	gci := orderFile.GeneratedCodeInfo()
	if gci == nil || len(gci.GetAnnotation()) != 4 {
		t.Fatalf("expected 4 merged GeneratedCodeInfo annotations, got %v", gci)
	}
	if got := gotText[gci.Annotation[1].GetBegin():gci.Annotation[1].GetEnd()]; got != "id" {
		t.Fatalf("shifted id annotation text = %q, want \"id\"", got)
	}
	if got := gotText[gci.Annotation[2].GetBegin():gci.Annotation[2].GetEnd()]; got != "cents" {
		t.Fatalf("shifted cents annotation text = %q, want \"cents\"", got)
	}
	if got := gotText[gci.Annotation[3].GetBegin():gci.Annotation[3].GetEnd()]; got != "}" {
		t.Fatalf("shifted post-insertion '}' annotation text = %q, want \"}\"", got)
	}

	// 3. Capability enforcement checks (`FEATURE_PROTO3_OPTIONAL`, `FEATURE_SUPPORTS_EDITIONS`, edition bounds)!
	if err := CheckCapabilities("gen-legacy", hydratedReq.FilesToGenerate(), &pluginpb.CodeGeneratorResponse{
		SupportedFeatures: proto.Uint64(FeatureProto3Optional),
	}); !errors.Is(err, ErrUnsupportedFeature) {
		t.Fatalf("expected ErrUnsupportedFeature when FEATURE_SUPPORTS_EDITIONS is missing, got %v", err)
	}
	if err := CheckCapabilities("gen-2024-only", hydratedReq.FilesToGenerate(), &pluginpb.CodeGeneratorResponse{
		SupportedFeatures: proto.Uint64(FeatureSupportsEditions),
		MinimumEdition:    proto.Int32(int32(edition.Edition2023)),
		MaximumEdition:    proto.Int32(int32(edition.Edition2024)),
	}); !errors.Is(err, ErrUnsupportedEdition) {
		t.Fatalf("expected ErrUnsupportedEdition when max edition < 2026, got %v", err)
	}
	// MinimumEdition rejection (`ed < minEd`)!
	ed2023Res, err := compile.Compile([]string{"ed23.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"ed23.proto": []byte("edition = \"2023\";\npackage acme;\nmessage M { int32 x = 1; }\n"),
		}),
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("Compile(ed23): %v", err)
	}
	ed23FD, _ := ed2023Res.Set().FileByPath("ed23.proto")
	if err := CheckCapabilities("gen-min-2024", []*descriptor.File{ed23FD}, &pluginpb.CodeGeneratorResponse{
		SupportedFeatures: proto.Uint64(FeatureSupportsEditions),
		MinimumEdition:    proto.Int32(int32(edition.Edition2024)),
		MaximumEdition:    proto.Int32(int32(edition.Edition2026)),
	}); !errors.Is(err, ErrUnsupportedEdition) {
		t.Fatalf("expected ErrUnsupportedEdition when target edition < min edition, got %v", err)
	}
	// `google/protobuf/*` files are exempt from CheckCapabilities edition gating!
	wktFD, ok := hydratedReq.RuntimeSet().FileByPath("google/protobuf/descriptor.proto")
	if !ok {
		wktComp, wErr := compile.Compile([]string{"google/protobuf/any.proto"}, compile.DefaultOptions())
		if wErr != nil {
			t.Fatalf("Compile(any.proto): %v", wErr)
		}
		wktFD, _ = wktComp.Set().FileByPath("google/protobuf/any.proto")
	}
	if err := CheckCapabilities("gen-no-editions-wkt", []*descriptor.File{wktFD}, &pluginpb.CodeGeneratorResponse{
		SupportedFeatures: proto.Uint64(FeatureNone),
	}); err != nil {
		t.Fatalf("expected google/protobuf/* target to be exempt from edition capability check, got %v", err)
	}

	// Nested proto3 optional requires FEATURE_PROTO3_OPTIONAL, whereas proto3 `extend` optional does not!
	p3NestedRes, err := compile.Compile([]string{"p3_nested.proto", "p3_ext.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"p3_nested.proto": []byte("syntax = \"proto3\";\npackage p3;\nmessage Outer { message Inner { optional int32 x = 1; } }\n"),
			"p3_ext.proto": []byte(`syntax = "proto3";
package p3;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  optional string note = 50010;
}
`),
		}),
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("Compile(p3_nested, p3_ext): %v", err)
	}
	p3NestedFD, _ := p3NestedRes.Set().FileByPath("p3_nested.proto")
	p3ExtFD, _ := p3NestedRes.Set().FileByPath("p3_ext.proto")
	if err := CheckCapabilities("gen-no-p3opt-nested", []*descriptor.File{p3NestedFD}, &pluginpb.CodeGeneratorResponse{
		SupportedFeatures: proto.Uint64(FeatureNone),
	}); !errors.Is(err, ErrUnsupportedFeature) {
		t.Fatalf("expected ErrUnsupportedFeature on nested proto3 optional, got %v", err)
	}
	if err := CheckCapabilities("gen-no-p3opt-ext", []*descriptor.File{p3ExtFD}, &pluginpb.CodeGeneratorResponse{
		SupportedFeatures: proto.Uint64(FeatureNone),
	}); err != nil {
		t.Fatalf("expected proto3 extend optional to succeed without FEATURE_PROTO3_OPTIONAL, got %v", err)
	}

	// 4. Unnamed continuation chunks, duplicate file refusal, missing insertion target/point, and error reporting!
	contSet, err := ApplyResponse("gen-cont", nil, nil, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("a/chunked.txt"), Content: proto.String("hello ")},
			{Content: proto.String("world\n")},
		},
	})
	if err != nil {
		t.Fatalf("ApplyResponse(continuation): %v", err)
	}
	if f, ok := contSet.File("a/chunked.txt"); !ok || f.String() != "hello world\n" {
		t.Fatalf("unexpected continuation content: %v", f)
	}
	if _, err := ApplyResponse("gen-bad", nil, nil, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{Content: proto.String("orphan")}},
	}); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("expected ErrInvalidResponse on unnamed first chunk, got %v", err)
	}
	if _, err := ApplyResponse("gen-dup", nil, nil, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("dup.txt"), Content: proto.String("1")},
			{Name: proto.String("dup.txt"), Content: proto.String("2")},
		},
	}); !errors.Is(err, ErrDuplicateFile) {
		t.Fatalf("expected ErrDuplicateFile, got %v", err)
	}
	if _, err := ApplyResponse("gen-no-target", nil, nil, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("missing.txt"), InsertionPoint: proto.String("pt"), Content: proto.String("x")},
		},
	}); !errors.Is(err, ErrInsertionTarget) {
		t.Fatalf("expected ErrInsertionTarget, got %v", err)
	}
	if _, err := ApplyResponse("gen-no-pt", nil, contSet, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("a/chunked.txt"), InsertionPoint: proto.String("nonexistent"), Content: proto.String("x")},
		},
	}); !errors.Is(err, ErrInsertionPoint) {
		t.Fatalf("expected ErrInsertionPoint, got %v", err)
	}
	errResp, err := Execute(t.Context(), rawReq, DefaultRunOptions(), func(_ context.Context, _ *Request, _ *Response) error {
		return errors.New("unsupported schema shape")
	})
	if err != nil || errResp.GetError() != "unsupported schema shape" {
		t.Fatalf("expected handler error in CodeGeneratorResponse.error, got (%v, %v)", errResp, err)
	}
	if _, err := ApplyResponse("gen-err", hydratedReq.FilesToGenerate(), nil, errResp); !errors.Is(err, ErrGeneratorFailure) {
		t.Fatalf("expected ErrGeneratorFailure on non-empty CodeGeneratorResponse.error, got %v", err)
	}
	// Bare error response (`SupportedFeatures == 0`, no edition bounds, even with partial `File` chunks)
	// against an Edition 2026 target MUST surface `ErrGeneratorFailure` without being masked by `ErrUnsupportedFeature`!
	_, bareErr := ApplyResponse("gen-bare-err", hydratedReq.FilesToGenerate(), nil, &pluginpb.CodeGeneratorResponse{
		Error: proto.String("invalid option foo=bar"),
		File:  []*pluginpb.CodeGeneratorResponse_File{{Content: proto.String("partial")}},
	})
	var barePlugErr *Error
	if !errors.Is(bareErr, ErrGeneratorFailure) || !errors.As(bareErr, &barePlugErr) ||
		barePlugErr.Plugin != "gen-bare-err" || barePlugErr.Reason != "invalid option foo=bar" {
		t.Fatalf("expected bare error response on editions target to report ErrGeneratorFailure with structured Plugin/Reason, got %v", bareErr)
	}
	// When `resp.Error == nil`, `ApplyResponse` MUST enforce `CheckCapabilities` ahead of chunk/insertion
	// processing and preserve `contSet` unmutated!
	contBefore := contSet.Files()[0].String()
	if _, err := ApplyResponse("gen-apply-no-editions", hydratedReq.FilesToGenerate(), contSet, &pluginpb.CodeGeneratorResponse{
		SupportedFeatures: proto.Uint64(FeatureProto3Optional),
		File:              []*pluginpb.CodeGeneratorResponse_File{{Content: proto.String("orphan")}},
	}); !errors.Is(err, ErrUnsupportedFeature) {
		t.Fatalf("expected ApplyResponse to enforce ErrUnsupportedFeature before chunk processing, got %v", err)
	}
	if _, err := ApplyResponse("gen-apply-max-2024", hydratedReq.FilesToGenerate(), contSet, &pluginpb.CodeGeneratorResponse{
		SupportedFeatures: proto.Uint64(FeatureSupportsEditions),
		MinimumEdition:    proto.Int32(int32(edition.Edition2023)),
		MaximumEdition:    proto.Int32(int32(edition.Edition2024)),
		File:              []*pluginpb.CodeGeneratorResponse_File{{Name: proto.String("a/chunked.txt"), Content: proto.String("dup")}},
	}); !errors.Is(err, ErrUnsupportedEdition) {
		t.Fatalf("expected ApplyResponse to enforce ErrUnsupportedEdition before duplicate-file processing, got %v", err)
	}
	if len(contSet.Files()) != 1 || contSet.Files()[0].String() != contBefore {
		t.Fatalf("ApplyResponse capability failure mutated caller base OutputSet!")
	}
	// Handler returning a non-nil error with empty `.Error()` string MUST still populate `CodeGeneratorResponse.error`
	// and fail closed in `ApplyResponse` with `ErrGeneratorFailure`!
	emptyMsgResp, err := Execute(t.Context(), rawReq, DefaultRunOptions(), func(_ context.Context, _ *Request, resp *Response) error {
		gf, _ := resp.NewGeneratedFile("partial.txt")
		gf.P("incomplete")
		return errors.New("")
	})
	if err != nil || emptyMsgResp.Error == nil || emptyMsgResp.GetError() == "" {
		t.Fatalf("expected Execute with empty-message handler error to populate non-empty Error, got (%v, %v)", emptyMsgResp, err)
	}
	if _, err := ApplyResponse("gen-empty-handler-err", hydratedReq.FilesToGenerate(), nil, emptyMsgResp); !errors.Is(err, ErrGeneratorFailure) {
		t.Fatalf("expected ErrGeneratorFailure from empty-message handler error, got %v", err)
	}
	// Explicit `resp.SetError` inside Handler takes precedence over a subsequent returned error!
	explicitOverrideResp, err := Execute(t.Context(), rawReq, DefaultRunOptions(), func(_ context.Context, _ *Request, resp *Response) error {
		resp.SetError("explicit plugin error")
		return errors.New("returned fallback error")
	})
	if err != nil || explicitOverrideResp.GetError() != "explicit plugin error" {
		t.Fatalf("expected explicit SetError to take precedence over returned error, got (%v, %v)", explicitOverrideResp, err)
	}
	// Explicitly present empty `error`, `name`, or `insertion_point` fields must fail closed!
	if _, err := ApplyResponse("gen-empty-err", nil, nil, &pluginpb.CodeGeneratorResponse{
		Error: proto.String(""),
	}); !errors.Is(err, ErrGeneratorFailure) {
		t.Fatalf("expected ErrGeneratorFailure on explicit empty error field, got %v", err)
	}
	if _, err := ApplyResponse("gen-empty-name", nil, contSet, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("a/ok.txt"), Content: proto.String("1")},
			{Name: proto.String(""), Content: proto.String("2")},
		},
	}); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("expected ErrInvalidResponse on explicit empty File.name, got %v", err)
	}
	if _, err := ApplyResponse("gen-empty-ins", nil, contSet, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("a/chunked.txt"), InsertionPoint: proto.String(""), Content: proto.String("x")},
		},
	}); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("expected ErrInvalidResponse on explicit empty File.insertion_point, got %v", err)
	}
	if _, err := ApplyResponse("gen-nil-file", nil, nil, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{nil},
	}); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("expected ErrInvalidResponse on nil File entry, got %v", err)
	}

	// Base file WITHOUT pre-existing `.pb.meta`: inserting with GeneratedCodeInfo annotations
	// creates `<file>.pb.meta` automatically with wire-encoded shifted annotations!
	noMetaBase, err := ApplyResponse("gen-no-meta-base", nil, nil, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("plain.rs"), Content: proto.String("mod p {\n  // @@protoc_insertion_point(defs)\n}\n")},
		},
	})
	if err != nil {
		t.Fatalf("ApplyResponse(no-meta-base): %v", err)
	}
	afterCreatedMeta, err := ApplyResponse("gen-create-meta", nil, noMetaBase, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{
			Name:           proto.String("plain.rs"),
			InsertionPoint: proto.String("defs"),
			Content:        proto.String("const X: i32 = 1;\n"),
			GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
				Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
					Path:       []int32{4, 0},
					SourceFile: proto.String("svc.proto"),
					Begin:      proto.Int32(6),
					End:        proto.Int32(7),
				}},
			},
		}},
	})
	if err != nil {
		t.Fatalf("ApplyResponse(create-meta): %v", err)
	}
	createdMetaFile, hasCreatedMeta := afterCreatedMeta.File("plain.rs.pb.meta")
	if !hasCreatedMeta {
		t.Fatalf("expected plain.rs.pb.meta sidecar to be created when insertion supplies GeneratedCodeInfo")
	}
	decodedCreatedMeta := &descriptorpb.GeneratedCodeInfo{}
	if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(createdMetaFile.Bytes(), decodedCreatedMeta); err != nil {
		t.Fatalf("Unmarshal(plain.rs.pb.meta): %v", err)
	}
	plainOut, _ := afterCreatedMeta.File("plain.rs")
	if len(decodedCreatedMeta.GetAnnotation()) != 1 ||
		plainOut.String()[decodedCreatedMeta.Annotation[0].GetBegin():decodedCreatedMeta.Annotation[0].GetEnd()] != "X" {
		t.Fatalf("created .pb.meta annotation mismatch: %v in %q", decodedCreatedMeta, plainOut.String())
	}

	// 5. Continuation chunks after an insertion chunk, nested/enclosing annotations, wire-format .pb.meta sidecar,
	// rollback atomicity on mid-stream failure, and context.Canceled propagation!
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Execute(cancelCtx, rawReq, DefaultRunOptions(), func(_ context.Context, _ *Request, _ *Response) error {
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from pre-canceled Execute, got %v", err)
	}
	if _, err := Execute(t.Context(), rawReq, DefaultRunOptions(), func(_ context.Context, _ *Request, _ *Response) error {
		return context.DeadlineExceeded
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded returned directly (not wrapped in Response.Error), got %v", err)
	}

	// Base file with enclosing span `[enclStart, enclEnd)` + binary wire `.pb.meta` sidecar!
	orderDesc := hydratedReq.FilesToGenerate()[0].Messages().ByName("Order")
	idDesc := orderDesc.Fields().ByName("id")
	enclText := "mod m {\n    // @@protoc_insertion_point(items)\n}\n"
	baseGCI := &descriptorpb.GeneratedCodeInfo{
		Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
			Path:       []int32{4, 0},
			SourceFile: proto.String("svc.proto"),
			Begin:      proto.Int32(0),
			End:        proto.Int32(int32(len(enclText) - 1)), // covers "mod m { ... }" across insertion point!
		}},
	}
	baseWireMeta, err := proto.MarshalOptions{Deterministic: true}.Marshal(baseGCI)
	if err != nil {
		t.Fatalf("Marshal(baseGCI): %v", err)
	}
	wireBaseSet, err := ApplyResponse("gen-wire-base", nil, nil, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("m.rs"), Content: proto.String(enclText), GeneratedCodeInfo: baseGCI},
			{Name: proto.String("m.rs.pb.meta"), Content: proto.String(string(baseWireMeta))},
		},
	})
	if err != nil {
		t.Fatalf("ApplyResponse(wire-base): %v", err)
	}
	snapBeforeErr := wireBaseSet.Files()[0].String()
	metaBeforeErr := bytes.Clone(wireBaseSet.Files()[1].Bytes())

	// Mid-stream failure after mutating m.rs in chunk 0 MUST leave wireBaseSet 100% unmutated!
	if _, err := ApplyResponse("gen-rollback", nil, wireBaseSet, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("m.rs"), InsertionPoint: proto.String("items"), Content: proto.String("let x = 1;\n")},
			{Name: proto.String("m.rs"), InsertionPoint: proto.String("missing_point"), Content: proto.String("boom\n")},
		},
	}); !errors.Is(err, ErrInsertionPoint) {
		t.Fatalf("expected ErrInsertionPoint on chunk 1, got %v", err)
	}
	if wireBaseSet.Files()[0].String() != snapBeforeErr || !bytes.Equal(wireBaseSet.Files()[1].Bytes(), metaBeforeErr) {
		t.Fatalf("failed ApplyResponse mutated caller's base OutputSet!")
	}

	// Insertion with unnamed continuation chunk AND inner-first nested multi-line annotations (`field` recorded before enclosing `struct`)!
	insFull := "struct Nested {\n  id: String,\n}\n"
	idSubIdx := strings.Index(insFull, "id: String,")
	insGCI := &descriptorpb.GeneratedCodeInfo{
		Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{
			{
				Path:       slices.Clone([]int32(SourcePath(idDesc))),
				SourceFile: proto.String("svc.proto"),
				Begin:      proto.Int32(int32(idSubIdx)),
				End:        proto.Int32(int32(idSubIdx + len("id: String,"))),
			},
			{
				Path:       slices.Clone([]int32(SourcePath(orderDesc))),
				SourceFile: proto.String("svc.proto"),
				Begin:      proto.Int32(0),
				End:        proto.Int32(int32(len(insFull) - 1)),
			},
		},
	}
	afterWireIns, err := ApplyResponse("gen-wire-ins", nil, wireBaseSet, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{
			{
				Name:              proto.String("m.rs"),
				InsertionPoint:    proto.String("items"),
				Content:           proto.String("struct Nested {\n"),
				GeneratedCodeInfo: insGCI,
			},
			{
				// Unnamed continuation chunk appended to active insertion stream!
				Content: proto.String("  id: String,\n}\n"),
			},
		},
	})
	if err != nil {
		t.Fatalf("ApplyResponse(wire-ins + continuation): %v", err)
	}
	mOut, _ := afterWireIns.File("m.rs")
	mText := mOut.String()
	mGCI := mOut.GeneratedCodeInfo()
	if len(mGCI.GetAnnotation()) != 3 {
		t.Fatalf("expected 3 annotations (enclosing base + 2 nested inserted), got %v", mGCI)
	}
	// Annotation 0 is enclosing base `mod m { ... }` whose End shifted across the indented insertion!
	if got := mText[mGCI.Annotation[0].GetBegin():mGCI.Annotation[0].GetEnd()]; !strings.HasPrefix(got, "mod m {") || !strings.HasSuffix(got, "}") {
		t.Fatalf("enclosing base annotation corrupted: %q", got)
	}
	// Annotation 1 (`id: String,`) and Annotation 2 (`struct Nested { ... }`) recorded inner-first!
	if got := mText[mGCI.Annotation[1].GetBegin():mGCI.Annotation[1].GetEnd()]; got != "id: String," {
		t.Fatalf("inner-first field annotation sliced %q, want \"id: String,\"", got)
	}
	wantOuter := "struct Nested {\n      id: String,\n    }"
	if got := mText[mGCI.Annotation[2].GetBegin():mGCI.Annotation[2].GetEnd()]; got != wantOuter {
		t.Fatalf("inner-first outer struct annotation sliced %q, want %q", got, wantOuter)
	}
	// Verify binary wire `.pb.meta` sidecar stayed valid binary wire and matches mGCI!
	mMetaFile, _ := afterWireIns.File("m.rs.pb.meta")
	decodedWireMeta := &descriptorpb.GeneratedCodeInfo{}
	if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(mMetaFile.Bytes(), decodedWireMeta); err != nil {
		t.Fatalf("binary wire .pb.meta failed wire Unmarshal: %v", err)
	}
	if !proto.Equal(decodedWireMeta, mGCI) {
		t.Fatalf("binary wire .pb.meta mismatch: got %v, want %v", decodedWireMeta, mGCI)
	}
}

type insertionPointPlan struct {
	indentSpaces int
	inlineMarker bool
}

type insertionChunkPlan struct {
	pointFrac       uint16
	headToken       string
	extraTokens     []string
	splitStream     bool
	trailingNewline bool
}

func TestInsertionSplicingPreservesOrderIndentationAndAnnotationSpansRapid(t *testing.T) {
	t.Parallel()

	compRes, err := compile.Compile([]string{"m.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"m.proto": []byte("syntax = \"proto3\";\npackage p;\nmessage M { int32 a = 1; int32 b = 2; }\n"),
		}),
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	mf, _ := compRes.Set().FileByPath("m.proto")
	msg := mf.Messages().ByName("M")

	tokGen := protogen.IdentGen("tok")
	pointPlanGen := rapid.Custom(func(rt *rapid.T) insertionPointPlan {
		return insertionPointPlan{
			indentSpaces: rapid.IntRange(0, 6).Draw(rt, "indent"),
			inlineMarker: rapid.Bool().Draw(rt, "inline_marker"),
		}
	})
	chunkPlanGen := rapid.Custom(func(rt *rapid.T) insertionChunkPlan {
		return insertionChunkPlan{
			pointFrac:       protogen.FracGen().Draw(rt, "point_frac"),
			headToken:       tokGen.Draw(rt, "head_tok"),
			extraTokens:     rapid.SliceOfN(tokGen, 0, 2).Draw(rt, "extra_toks"),
			splitStream:     rapid.Bool().Draw(rt, "split_stream"),
			trailingNewline: rapid.Bool().Draw(rt, "trailing_nl"),
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		points := rapid.SliceOfN(pointPlanGen, 1, 3).Draw(rt, "points")
		chunks := rapid.SliceOfN(chunkPlanGen, 1, 5).Draw(rt, "chunks")

		baseResp := NewResponse(DefaultCapabilities())
		gf, _ := baseResp.NewGeneratedFile("out.txt")
		headAnchor := "header_anchor"
		gf.P(headAnchor)
		gf.Annotate(msg, span.Span{Start: 0, End: len(headAnchor)})

		var baseAnns []string
		baseAnns = append(baseAnns, headAnchor)

		pointNames := make([]string, len(points))
		pointIndents := make([]string, len(points))
		for i, pt := range points {
			ptName := fmt.Sprintf("pt_%d", i)
			pointNames[i] = ptName
			if pt.inlineMarker {
				pointIndents[i] = ""
				gf.P(strings.Repeat(" ", pt.indentSpaces), "anchor(); /* ", InsertionPointMarker(ptName), " */")
			} else {
				ind := strings.Repeat(" ", pt.indentSpaces)
				pointIndents[i] = ind
				gf.P(ind, "// ", InsertionPointMarker(ptName))
			}
			midTok := fmt.Sprintf("between_%d", i)
			midStart := gf.Len()
			gf.P(midTok)
			gf.Annotate(msg, span.Span{Start: midStart, End: midStart + len(midTok)})
			baseAnns = append(baseAnns, midTok)
		}
		if _, err := baseResp.EmitMetadataSidecar(gf); err != nil {
			rt.Fatalf("EmitMetadataSidecar: %v", err)
		}
		builtBase, _ := baseResp.Build()

		curSet, err := ApplyResponse("base", []*descriptor.File{mf}, nil, builtBase)
		if err != nil {
			rt.Fatalf("ApplyResponse(base): %v", err)
		}

		insProto := &pluginpb.CodeGeneratorResponse{
			SupportedFeatures: proto.Uint64(DefaultCapabilities().SupportedFeatures),
		}
		insertedByPoint := make([][]string, len(points))
		orderedMarkersByPoint := make([][]string, len(points))

		for cIdx, ch := range chunks {
			pIdx := protogen.ScaleFrac(ch.pointFrac, len(points))
			effIndent := pointIndents[pIdx]
			insBuilder := NewResponse(DefaultCapabilities())
			insGF, err := insBuilder.NewInsertion("out.txt", pointNames[pIdx])
			if err != nil {
				rt.Fatalf("NewInsertion: %v", err)
			}

			uniqueTag := fmt.Sprintf("%s_c%d", ch.headToken, cIdx)
			orderedMarkersByPoint[pIdx] = append(orderedMarkersByPoint[pIdx], uniqueTag)

			if len(ch.extraTokens) == 0 {
				const prefix = "item "
				insGF.WriteString(prefix + uniqueTag)
				if ch.trailingNewline {
					insGF.WriteString("\n")
				}
				insGF.Annotate(msg, span.Span{Start: len(prefix), End: len(prefix) + len(uniqueTag)})
				insertedByPoint[pIdx] = append(insertedByPoint[pIdx], uniqueTag)
			} else {
				blockStart := insGF.Len()
				line0 := "fn " + uniqueTag + "() {\n"
				line1 := "  " + ch.extraTokens[0]
				insGF.WriteString(line0)
				insGF.WriteString(line1)
				blockEnd := insGF.Len()
				insGF.WriteString("\n")
				insGF.Annotate(msg, span.Span{Start: blockStart, End: blockEnd})
				insertedByPoint[pIdx] = append(insertedByPoint[pIdx], line0+effIndent+line1)

				for eIdx, extra := range ch.extraTokens[1:] {
					tailTok := fmt.Sprintf("%s_%d_%d", extra, cIdx, eIdx)
					tStart := insGF.Len() + len("  let ")
					insGF.WriteString("  let " + tailTok + "\n")
					insGF.Annotate(msg, span.Span{Start: tStart, End: tStart + len(tailTok)})
					insertedByPoint[pIdx] = append(insertedByPoint[pIdx], tailTok)
				}
				insGF.WriteString("}")
				if ch.trailingNewline {
					insGF.WriteString("\n")
				}
			}

			singleBuilt, _ := insBuilder.Build()
			fileChunk := singleBuilt.File[0]
			if ch.splitStream && len(fileChunk.GetContent()) > 1 {
				rawText := fileChunk.GetContent()
				mid := len(rawText) / 2
				first := proto.Clone(fileChunk).(*pluginpb.CodeGeneratorResponse_File)
				first.Content = proto.String(rawText[:mid])
				cont := &pluginpb.CodeGeneratorResponse_File{
					Content: proto.String(rawText[mid:]),
				}
				insProto.File = append(insProto.File, first, cont)
			} else {
				insProto.File = append(insProto.File, fileChunk)
			}
		}

		finalSet, err := ApplyResponse("ins", []*descriptor.File{mf}, curSet, insProto)
		if err != nil {
			rt.Fatalf("ApplyResponse(ins): %v", err)
		}
		finalFile, _ := finalSet.File("out.txt")
		text := finalFile.String()
		gci := finalFile.GeneratedCodeInfo()

		// Verify response-order preservation within every insertion point.
		for pIdx, seq := range orderedMarkersByPoint {
			prevPos := -1
			for _, marker := range seq {
				pos := strings.Index(text, marker)
				if pos <= prevPos {
					rt.Fatalf("point %d marker %q appeared at %d (prev %d) in:\n%s", pIdx, marker, pos, prevPos, text)
				}
				prevPos = pos
			}
		}

		// Expected merged annotation order: headAnchor, then for each point i its
		// spliced insertion annotations in response order followed by between_i.
		var wantSlices []string
		wantSlices = append(wantSlices, baseAnns[0])
		for pIdx := range points {
			wantSlices = append(wantSlices, insertedByPoint[pIdx]...)
			wantSlices = append(wantSlices, baseAnns[pIdx+1])
		}
		if len(gci.GetAnnotation()) != len(wantSlices) {
			rt.Fatalf("annotations len = %d, want %d", len(gci.GetAnnotation()), len(wantSlices))
		}
		for i, want := range wantSlices {
			ann := gci.Annotation[i]
			if got := text[ann.GetBegin():ann.GetEnd()]; got != want {
				rt.Fatalf("annotation[%d] sliced %q, want %q in:\n%s", i, got, want, text)
			}
		}

		metaFile, ok := finalSet.File("out.txt.pb.meta")
		if !ok {
			rt.Fatalf("missing out.txt.pb.meta sidecar")
		}
		parsedMeta := &descriptorpb.GeneratedCodeInfo{}
		if err := (prototext.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(metaFile.Bytes(), parsedMeta); err != nil {
			rt.Fatalf("Unmarshal(out.txt.pb.meta): %v", err)
		}
		if !proto.Equal(parsedMeta, gci) {
			rt.Fatalf("sidecar GeneratedCodeInfo diverged from in-memory GeneratedCodeInfo")
		}
	})
}

func TestResponseGeneratedFileAndOutputFileAccessors(t *testing.T) {
	t.Parallel()

	resp := NewResponse(Capabilities{})
	if resp.Capabilities().SupportedFeatures != FeatureNone {
		t.Fatalf("expected zero initial capabilities")
	}
	wantCaps := DefaultCapabilities()
	resp.SetCapabilities(wantCaps)
	if resp.Capabilities() != wantCaps {
		t.Fatalf("Capabilities() = %+v, want %+v", resp.Capabilities(), wantCaps)
	}

	gf, err := resp.NewGeneratedFile("gen/a.txt")
	if err != nil {
		t.Fatalf("NewGeneratedFile: %v", err)
	}
	gf.WriteString("hello")
	if gf.InsertionPoint() != "" || gf.String() != "hello" || string(gf.Bytes()) != "hello" {
		t.Fatalf("GeneratedFile Bytes/String/InsertionPoint mismatch")
	}
	gf.Skip()
	if !gf.IsSkipped() {
		t.Fatalf("expected IsSkipped() == true")
	}
	gf.Unskip()
	if gf.IsSkipped() {
		t.Fatalf("expected IsSkipped() == false after Unskip()")
	}

	ins, err := resp.NewInsertion("gen/a.txt", "hook")
	if err != nil || ins.InsertionPoint() != "hook" {
		t.Fatalf("NewInsertion InsertionPoint() = (%q, %v)", ins.InsertionPoint(), err)
	}
	if len(resp.Files()) != 2 {
		t.Fatalf("resp.Files() len = %d, want 2", len(resp.Files()))
	}

	errResp := NewResponse(DefaultCapabilities())
	errResp.Errorf("bad option %q: %d", "foo", 7)
	if errResp.ErrorText() != `bad option "foo": 7` {
		t.Fatalf("ErrorText() = %q", errResp.ErrorText())
	}
	emptyDirectResp := NewResponse(DefaultCapabilities())
	emptyDirectResp.SetError("")
	if emptyDirectResp.ErrorText() == "" {
		t.Fatalf("SetError(\"\").ErrorText() = %q, want non-empty fallback", emptyDirectResp.ErrorText())
	}
	builtEmptyDirect, err := emptyDirectResp.Build()
	if err != nil || builtEmptyDirect.Error == nil || builtEmptyDirect.GetError() != emptyDirectResp.ErrorText() {
		t.Fatalf("SetError(\"\").Build() = (%v, %v), want Error %q", builtEmptyDirect, err, emptyDirectResp.ErrorText())
	}

	baseResp := NewResponse(DefaultCapabilities())
	baseGF, _ := baseResp.NewGeneratedFile("gen/out.txt")
	baseGF.P("ok")
	built, _ := baseResp.Build()
	outSet, err := ApplyResponse("test", nil, nil, built)
	if err != nil {
		t.Fatalf("ApplyResponse: %v", err)
	}
	if outSet.Files()[0].Name() != "gen/out.txt" {
		t.Fatalf("OutputFile.Name() = %q, want gen/out.txt", outSet.Files()[0].Name())
	}
}

func TestApplyResponseHardeningPathsCollisionsContinuationSidecarsAndBounds(t *testing.T) {
	t.Parallel()

	// 1. Nil *GeneratedFile receiver methods do not panic.
	var nilGF *GeneratedFile
	if _, err := nilGF.Write([]byte("x")); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("nil Write err = %v, want ErrInvalidResponse", err)
	}
	if _, err := nilGF.WriteString("x"); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("nil WriteString err = %v, want ErrInvalidResponse", err)
	}
	nilGF.P("safe")
	nilGF.Printf("%s", "safe")

	// 2. Non-portable output paths (drive letters, ADS, trailing dot/space, Windows devices).
	badPaths := []string{
		"C:/out.go",
		"sub/file.go:stream",
		"sub/trailing ",
		"sub/trailing.",
		"dir./file.go",
		"CON",
		"sub/nul.pb.go",
		"sub/COM1.go",
		"sub/lpt9.txt",
		"sub/CON .go",
		"sub/out\n.go",
		"sub/file\x1b.go",
		"sub/a<b.go",
		"sub/a>b.go",
		"sub/a*b.go",
		"sub/a?b.go",
		"sub/a|b.go",
		`sub/a"b.go`,
	}
	resp := NewResponse(DefaultCapabilities())
	for _, p := range badPaths {
		if _, err := resp.NewGeneratedFile(p); !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("NewGeneratedFile(%q) err = %v, want ErrInvalidResponse", p, err)
		}
		if _, err := resp.NewInsertion(p, "hook"); !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("NewInsertion(%q) err = %v, want ErrInvalidResponse", p, err)
		}
		if _, err := ApplyResponse("bad-path", nil, nil, &pluginpb.CodeGeneratorResponse{
			File: []*pluginpb.CodeGeneratorResponse_File{{Name: proto.String(p), Content: proto.String("x")}},
		}); !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("ApplyResponse(%q) err = %v, want ErrInvalidResponse", p, err)
		}
	}

	// 3. File-vs-directory prefix collisions rejected cleanly without mutating base.
	baseWithFile, err := ApplyResponse("base", nil, nil, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{Name: proto.String("pkg/item"), Content: proto.String("hello\n")}},
	})
	if err != nil {
		t.Fatalf("ApplyResponse(baseWithFile): %v", err)
	}
	if _, err := ApplyResponse("collide-child", nil, baseWithFile, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{Name: proto.String("pkg/item/child.go"), Content: proto.String("x")}},
	}); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("file-as-parent collision err = %v, want ErrInvalidResponse", err)
	}
	if _, err := ApplyResponse("collide-dir", nil, baseWithFile, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{Name: proto.String("pkg"), Content: proto.String("x")}},
	}); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("dir-as-file collision err = %v, want ErrInvalidResponse", err)
	}
	if len(baseWithFile.Files()) != 1 {
		t.Fatalf("base OutputSet mutated on collision error")
	}

	// 4. Unnamed continuation chunks merge GeneratedCodeInfo without mutating caller input.
	contInput := &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{
			{
				Name:    proto.String("stream.txt"),
				Content: proto.String("first "),
				GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
					Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
						SourceFile: proto.String("a.proto"),
						Begin:      proto.Int32(0),
						End:        proto.Int32(5),
					}},
				},
			},
			{
				Content: proto.String("second"),
				GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
					Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
						SourceFile: proto.String("a.proto"),
						Begin:      proto.Int32(6),
						End:        proto.Int32(12),
					}},
				},
			},
		},
	}
	streamOut, err := ApplyResponse("stream", nil, nil, contInput)
	if err != nil {
		t.Fatalf("ApplyResponse(continuation annotations): %v", err)
	}
	if len(contInput.File[0].GetGeneratedCodeInfo().GetAnnotation()) != 1 {
		t.Fatalf("ApplyResponse mutated caller input GeneratedCodeInfo slice")
	}
	sf, _ := streamOut.File("stream.txt")
	if got := len(sf.GeneratedCodeInfo().GetAnnotation()); got != 2 {
		t.Fatalf("continuation merged annotation count = %d, want 2", got)
	}

	// 5. Inserting into an annotated base file without a pre-existing .pb.meta creates
	//    .pb.meta preserving BOTH shifted base annotations and inserted annotations.
	baseAnnResp := &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{
			Name:    proto.String("gen.txt"),
			Content: proto.String("  // " + InsertionPointMarker("hook") + "\ntail\n"),
			GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
				Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
					SourceFile: proto.String("a.proto"),
					Begin:      proto.Int32(int32(len("  // " + InsertionPointMarker("hook") + "\n"))),
					End:        proto.Int32(int32(len("  // " + InsertionPointMarker("hook") + "\ntail"))),
				}},
			},
		}},
	}
	baseAnnOut, err := ApplyResponse("base-ann", nil, nil, baseAnnResp)
	if err != nil {
		t.Fatalf("ApplyResponse(base-ann): %v", err)
	}
	afterAnnIns, err := ApplyResponse("ins-ann", nil, baseAnnOut, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{
			Name:           proto.String("gen.txt"),
			InsertionPoint: proto.String("hook"),
			Content:        proto.String("added\n"),
			GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
				Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
					SourceFile: proto.String("a.proto"),
					Begin:      proto.Int32(0),
					End:        proto.Int32(5),
				}},
			},
		}},
	})
	if err != nil {
		t.Fatalf("ApplyResponse(ins-ann): %v", err)
	}
	genTxt, _ := afterAnnIns.File("gen.txt")
	genMeta, ok := afterAnnIns.File("gen.txt.pb.meta")
	if !ok {
		t.Fatalf("expected gen.txt.pb.meta to be created")
	}
	decodedMeta := &descriptorpb.GeneratedCodeInfo{}
	if err := (proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(genMeta.Bytes(), decodedMeta); err != nil {
		t.Fatalf("Unmarshal(gen.txt.pb.meta): %v", err)
	}
	if len(decodedMeta.GetAnnotation()) != 2 {
		t.Fatalf("created .pb.meta lost base annotation: got %v", decodedMeta)
	}
	if !proto.Equal(decodedMeta, genTxt.GeneratedCodeInfo()) {
		t.Fatalf("created .pb.meta != in-memory GeneratedCodeInfo")
	}
	if got := genTxt.String()[decodedMeta.Annotation[0].GetBegin():decodedMeta.Annotation[0].GetEnd()]; got != "added" {
		t.Fatalf("inserted annotation slice = %q, want %q", got, "added")
	}
	if got := genTxt.String()[decodedMeta.Annotation[1].GetBegin():decodedMeta.Annotation[1].GetEnd()]; got != "tail" {
		t.Fatalf("base annotation slice = %q, want %q", got, "tail")
	}

	// 6. Empty 0-byte .pb.meta sidecar stays textformat when updated by an insertion.
	emptySidecarBase, err := ApplyResponse("empty-sidecar", nil, nil, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("e.txt"), Content: proto.String("  // " + InsertionPointMarker("hook") + "\n")},
			{Name: proto.String("e.txt.pb.meta"), Content: proto.String("")},
		},
	})
	if err != nil {
		t.Fatalf("ApplyResponse(empty-sidecar): %v", err)
	}
	afterEmptySidecarIns, err := ApplyResponse("ins-empty-sidecar", nil, emptySidecarBase, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{
			Name:           proto.String("e.txt"),
			InsertionPoint: proto.String("hook"),
			Content:        proto.String("tok\n"),
			GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
				Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
					SourceFile: proto.String("a.proto"),
					Begin:      proto.Int32(0),
					End:        proto.Int32(3),
				}},
			},
		}},
	})
	if err != nil {
		t.Fatalf("ApplyResponse(ins-empty-sidecar): %v", err)
	}
	eMeta, _ := afterEmptySidecarIns.File("e.txt.pb.meta")
	txtGCI := &descriptorpb.GeneratedCodeInfo{}
	if err := (prototext.UnmarshalOptions{Resolver: new(protoregistry.Types)}).Unmarshal(eMeta.Bytes(), txtGCI); err != nil {
		t.Fatalf("empty .pb.meta was rewritten as binary instead of textformat: %v (raw=%q)", err, eMeta.String())
	}
	if len(txtGCI.GetAnnotation()) != 1 {
		t.Fatalf("textformat .pb.meta annotation count = %d, want 1", len(txtGCI.GetAnnotation()))
	}

	// 7. Empty insertion into indented marker must not add indent offset to annotations.
	afterEmptyIns, err := ApplyResponse("empty-ins", nil, emptySidecarBase, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{
			Name:           proto.String("e.txt"),
			InsertionPoint: proto.String("hook"),
			Content:        proto.String(""),
			GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
				Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
					SourceFile: proto.String("a.proto"),
					Begin:      proto.Int32(0),
					End:        proto.Int32(0),
				}},
			},
		}},
	})
	if err != nil {
		t.Fatalf("ApplyResponse(empty-ins): %v", err)
	}
	eOut, _ := afterEmptyIns.File("e.txt")
	if ann := eOut.GeneratedCodeInfo().GetAnnotation()[0]; ann.GetBegin() != 0 || ann.GetEnd() != 0 {
		t.Fatalf("empty insertion falsely shifted annotation by indent: begin=%d end=%d", ann.GetBegin(), ann.GetEnd())
	}

	// 8. Indent-amplification OOM DoS is rejected before allocating.
	ampBase, err := ApplyResponse("amp-base", nil, nil, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{
			Name:    proto.String("amp.txt"),
			Content: proto.String(strings.Repeat(" ", 64*1024) + "// " + InsertionPointMarker("hook") + "\n"),
		}},
	})
	if err != nil {
		t.Fatalf("ApplyResponse(amp-base): %v", err)
	}
	if _, err := ApplyResponse("amp-ins", nil, ampBase, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{
			Name:           proto.String("amp.txt"),
			InsertionPoint: proto.String("hook"),
			Content:        proto.String(strings.Repeat("\n", 2048)),
		}},
	}); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("indent amplification err = %v, want ErrInvalidResponse", err)
	}

	// 9. Shifted GeneratedCodeInfo int32 overflow, nil annotation, negative/inverted spans,
	//    and .pb.meta sidecar-vs-directory collision are rejected cleanly.
	invalidAnnCases := []struct {
		name string
		base *OutputSet
		resp *pluginpb.CodeGeneratorResponse
	}{
		{
			name: "int32 overflow on inserted annotation",
			base: emptySidecarBase,
			resp: &pluginpb.CodeGeneratorResponse{
				File: []*pluginpb.CodeGeneratorResponse_File{{
					Name:           proto.String("e.txt"),
					InsertionPoint: proto.String("hook"),
					Content:        proto.String("x\n"),
					GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
						Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
							SourceFile: proto.String("a.proto"),
							Begin:      proto.Int32(math.MaxInt32),
							End:        proto.Int32(math.MaxInt32),
						}},
					},
				}},
			},
		},
		{
			name: "nil annotation in continuation chunk",
			base: nil,
			resp: &pluginpb.CodeGeneratorResponse{
				File: []*pluginpb.CodeGeneratorResponse_File{
					{Name: proto.String("nilcont.txt"), Content: proto.String("a")},
					{Content: proto.String("b"), GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
						Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{nil},
					}},
				},
			},
		},
		{
			name: "nil annotation in insertion",
			base: emptySidecarBase,
			resp: &pluginpb.CodeGeneratorResponse{
				File: []*pluginpb.CodeGeneratorResponse_File{{
					Name:           proto.String("e.txt"),
					InsertionPoint: proto.String("hook"),
					Content:        proto.String("x\n"),
					GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
						Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{nil},
					},
				}},
			},
		},
		{
			name: "negative pre-shift begin on inserted annotation",
			base: emptySidecarBase,
			resp: &pluginpb.CodeGeneratorResponse{
				File: []*pluginpb.CodeGeneratorResponse_File{{
					Name:           proto.String("e.txt"),
					InsertionPoint: proto.String("hook"),
					Content:        proto.String("xyz\n"),
					GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
						Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
							SourceFile: proto.String("a.proto"),
							Begin:      proto.Int32(-1),
							End:        proto.Int32(2),
						}},
					},
				}},
			},
		},
		{
			name: "inverted pre-shift span on inserted annotation",
			base: emptySidecarBase,
			resp: &pluginpb.CodeGeneratorResponse{
				File: []*pluginpb.CodeGeneratorResponse_File{{
					Name:           proto.String("e.txt"),
					InsertionPoint: proto.String("hook"),
					Content:        proto.String("xyz\n"),
					GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
						Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
							SourceFile: proto.String("a.proto"),
							Begin:      proto.Int32(3),
							End:        proto.Int32(1),
						}},
					},
				}},
			},
		},
	}
	for _, tc := range invalidAnnCases {
		if _, err := ApplyResponse("invalid-ann", nil, tc.base, tc.resp); !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("%s: err = %v, want ErrInvalidResponse", tc.name, err)
		}
	}

	// Base file with inverted or nil annotation rejected during insertion shifting.
	badBaseAnn, err := ApplyResponse("bad-base-ann", nil, nil, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{
			Name:    proto.String("bad.txt"),
			Content: proto.String("// " + InsertionPointMarker("hook") + "\ntail\n"),
			GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
				Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
					SourceFile: proto.String("a.proto"),
					Begin:      proto.Int32(10),
					End:        proto.Int32(-5),
				}},
			},
		}},
	})
	if err != nil {
		t.Fatalf("ApplyResponse(bad-base-ann): %v", err)
	}
	if _, err := ApplyResponse("ins-bad-base", nil, badBaseAnn, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{
			Name:           proto.String("bad.txt"),
			InsertionPoint: proto.String("hook"),
			Content:        proto.String("added\n"),
		}},
	}); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("inverted base annotation err = %v, want ErrInvalidResponse", err)
	}

	// Sidecar `.pb.meta` path colliding with an existing directory is rejected cleanly.
	metaDirBase, err := ApplyResponse("meta-dir-base", nil, nil, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{
			{Name: proto.String("col.txt"), Content: proto.String("// " + InsertionPointMarker("hook") + "\n")},
			{Name: proto.String("col.txt.pb.meta/nested.txt"), Content: proto.String("occupies dir\n")},
		},
	})
	if err != nil {
		t.Fatalf("ApplyResponse(meta-dir-base): %v", err)
	}
	if _, err := ApplyResponse("ins-meta-dir", nil, metaDirBase, &pluginpb.CodeGeneratorResponse{
		File: []*pluginpb.CodeGeneratorResponse_File{{
			Name:           proto.String("col.txt"),
			InsertionPoint: proto.String("hook"),
			Content:        proto.String("tok\n"),
			GeneratedCodeInfo: &descriptorpb.GeneratedCodeInfo{
				Annotation: []*descriptorpb.GeneratedCodeInfo_Annotation{{
					SourceFile: proto.String("a.proto"),
					Begin:      proto.Int32(0),
					End:        proto.Int32(3),
				}},
			},
		}},
	}); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("sidecar-vs-directory collision err = %v, want ErrInvalidResponse", err)
	}
}
