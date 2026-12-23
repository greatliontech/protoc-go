package plugin

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"
	"pgregory.net/rapid"
)

func TestErrorFormattingAndUnwrap(t *testing.T) {
	t.Parallel()

	var nilErr *Error
	if nilErr.Error() != "" || nilErr.Unwrap() != nil {
		t.Fatalf("nil *Error = (%q, %v), want empty", nilErr.Error(), nilErr.Unwrap())
	}

	sentinels := []error{
		ErrInvalidRequest,
		ErrInvalidResponse,
		ErrUnsupportedFeature,
		ErrUnsupportedEdition,
		ErrDuplicateFile,
		ErrInsertionTarget,
		ErrInsertionPoint,
		ErrGeneratorFailure,
	}
	for i, s1 := range sentinels {
		if s1 == nil || s1.Error() == "" {
			t.Fatalf("sentinel[%d] is nil or empty", i)
		}
		for j, s2 := range sentinels {
			if (i == j) != errors.Is(s1, s2) {
				t.Fatalf("errors.Is(%v, %v) = %v, want %v", s1, s2, errors.Is(s1, s2), i == j)
			}
		}
	}

	causeErr := &source.PathError{Path: "../bad.proto", Reason: "parent traversal"}

	cases := []struct {
		name       string
		err        *Error
		wantSubs   []string
		wantUnwrap []error
	}{
		{
			name: "plugin_file_insertion_reason",
			err: &Error{
				Plugin:         "protoc-gen-demo",
				File:           "api/service.txt",
				InsertionPoint: "methods",
				Reason:         "insertion point not found",
				Err:            ErrInsertionPoint,
			},
			wantSubs:   []string{"protoc-gen-demo", "api/service.txt", "methods", "insertion point not found"},
			wantUnwrap: []error{ErrInsertionPoint},
		},
		{
			name: "file_reason_sentinel",
			err: &Error{
				File:   "api/service.proto",
				Reason: "unsupported edition",
				Err:    ErrUnsupportedEdition,
			},
			wantSubs:   []string{"plugin: api/service.proto: unsupported edition"},
			wantUnwrap: []error{ErrUnsupportedEdition},
		},
		{
			name: "plugin_sentinel_fallback",
			err: &Error{
				Plugin: "protoc-gen-custom",
				Err:    ErrInvalidResponse,
			},
			wantSubs:   []string{"protoc-gen-custom", "invalid CodeGeneratorResponse"},
			wantUnwrap: []error{ErrInvalidResponse},
		},
		{
			name: "file_sentinel_fallback",
			err: &Error{
				File: "api/only_file.proto",
				Err:  ErrInvalidRequest,
			},
			wantSubs:   []string{"plugin: api/only_file.proto: plugin: invalid CodeGeneratorRequest"},
			wantUnwrap: []error{ErrInvalidRequest},
		},
		{
			name: "file_insertion_without_reason_or_errors",
			err: &Error{
				Plugin:         "protoc-gen-demo",
				File:           "api/service.txt",
				InsertionPoint: "methods",
			},
			wantSubs:   []string{`protoc-gen-demo: api/service.txt (insertion_point "methods")`},
			wantUnwrap: nil,
		},
		{
			name: "file_without_reason_or_errors",
			err: &Error{
				File: "api/only_file.proto",
			},
			wantSubs:   []string{"plugin: api/only_file.proto"},
			wantUnwrap: nil,
		},
		{
			name: "reason_and_cause_multi_unwrap",
			err: &Error{
				Plugin: "protoc-gen-demo",
				File:   "../bad.proto",
				Reason: "invalid proto_file name",
				Err:    ErrInvalidRequest,
				Cause:  causeErr,
			},
			wantSubs:   []string{"protoc-gen-demo", "../bad.proto", "invalid proto_file name", "parent traversal"},
			wantUnwrap: []error{ErrInvalidRequest, causeErr},
		},
		{
			name: "cause_only_without_reason",
			err: &Error{
				Cause: causeErr,
			},
			wantSubs:   []string{"plugin:", "parent traversal"},
			wantUnwrap: []error{causeErr},
		},
		{
			name:       "zero_error",
			err:        &Error{},
			wantSubs:   []string{"plugin"},
			wantUnwrap: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.err.Error()
			for _, sub := range tc.wantSubs {
				if !strings.Contains(got, sub) {
					t.Fatalf("Error() = %q, missing %q", got, sub)
				}
			}
			gotUnwrap := tc.err.Unwrap()
			if !slices.Equal(gotUnwrap, tc.wantUnwrap) {
				t.Fatalf("Unwrap() = %v, want %v", gotUnwrap, tc.wantUnwrap)
			}
			for _, s := range sentinels {
				wantMatch := slices.Contains(tc.wantUnwrap, s)
				if errors.Is(tc.err, s) != wantMatch {
					t.Fatalf("errors.Is(%v, %v) = %v, want %v", tc.err, s, !wantMatch, wantMatch)
				}
			}
			wantCause := slices.Contains(tc.wantUnwrap, error(causeErr))
			if errors.Is(tc.err, source.ErrInvalidPath) != wantCause {
				t.Fatalf("errors.Is(err, source.ErrInvalidPath) = %v, want %v", !wantCause, wantCause)
			}
			var gotPathErr *source.PathError
			if errors.As(tc.err, &gotPathErr) != wantCause {
				t.Fatalf("errors.As(err, *source.PathError) = %v, want %v", !wantCause, wantCause)
			}
		})
	}
}

func TestErrorRoundTripRapid(t *testing.T) {
	t.Parallel()

	sentinels := []error{
		nil,
		ErrInvalidRequest,
		ErrInvalidResponse,
		ErrUnsupportedFeature,
		ErrUnsupportedEdition,
		ErrDuplicateFile,
		ErrInsertionTarget,
		ErrInsertionPoint,
		ErrGeneratorFailure,
	}
	pathCause := &source.PathError{Path: "../bad.proto", Reason: "parent traversal"}
	causes := []error{
		nil,
		source.ErrInvalidPath,
		descriptor.ErrInvalidDescriptor,
		protoregistry.NotFound,
		pathCause,
	}

	errGen := rapid.Custom(func(rt *rapid.T) *Error {
		return &Error{
			Plugin:         rapid.SampledFrom([]string{"", "protoc-gen-x", "gen-doc"}).Draw(rt, "plug"),
			File:           rapid.SampledFrom([]string{"", "a/b.txt", "out.gen"}).Draw(rt, "file"),
			InsertionPoint: rapid.SampledFrom([]string{"", "scope", "imports"}).Draw(rt, "ins"),
			Reason:         rapid.SampledFrom([]string{"", "bad state", "conflict"}).Draw(rt, "reason"),
			Err:            rapid.SampledFrom(sentinels).Draw(rt, "sent"),
			Cause:          rapid.SampledFrom(causes).Draw(rt, "cause"),
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		e := errGen.Draw(rt, "err")
		text := e.Error()
		if text == "" || strings.HasSuffix(text, ": ") {
			rt.Fatalf("non-nil *Error formatted invalidly: %q", text)
		}
		wantPrefix := "plugin"
		if e.Plugin != "" {
			wantPrefix = e.Plugin
		}
		if !strings.HasPrefix(text, wantPrefix) {
			rt.Fatalf("Error() = %q missing prefix %q", text, wantPrefix)
		}
		if e.File != "" && !strings.Contains(text, e.File) {
			rt.Fatalf("Error() = %q missing File %q", text, e.File)
		}
		if e.File != "" && e.InsertionPoint != "" && !strings.Contains(text, e.InsertionPoint) {
			rt.Fatalf("Error() = %q missing InsertionPoint %q", text, e.InsertionPoint)
		}
		if e.Reason != "" && !strings.Contains(text, e.Reason) {
			rt.Fatalf("Error() = %q missing Reason %q", text, e.Reason)
		}
		if e.Cause != nil && !strings.Contains(text, e.Cause.Error()) {
			rt.Fatalf("Error() = %q missing Cause %q", text, e.Cause.Error())
		}

		unwrapped := e.Unwrap()
		wantLen := 0
		if e.Err != nil {
			wantLen++
			if !errors.Is(e, e.Err) {
				rt.Fatalf("errors.Is(e, %v) = false", e.Err)
			}
		}
		if e.Cause != nil {
			wantLen++
			if !errors.Is(e, e.Cause) {
				rt.Fatalf("errors.Is(e, %v) = false", e.Cause)
			}
		}
		if len(unwrapped) != wantLen {
			rt.Fatalf("len(Unwrap()) = %d, want %d", len(unwrapped), wantLen)
		}
		if (e.Cause == pathCause) != errors.Is(e, pathCause) {
			rt.Fatalf("errors.Is(e, pathCause) mismatch")
		}
		var gotPlug *Error
		var errIface error = e
		if !errors.As(errIface, &gotPlug) || gotPlug != e {
			rt.Fatalf("errors.As(err, *Error) failed: got %v", gotPlug)
		}
	})
}

type failingWriter struct {
	err error
}

func (w failingWriter) Write([]byte) (int, error) {
	return 0, w.err
}

func TestBoundaryErrorCausePreservation(t *testing.T) {
	t.Parallel()

	cRes, err := compile.Compile([]string{"ok.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"ok.proto": []byte("syntax = \"proto3\";\npackage acme;\nmessage Ok { int32 id = 1; }\n"),
		}),
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	assertPlugCause := func(t *testing.T, label string, got error, wantSentinel, wantCause error) *Error {
		t.Helper()
		if got == nil {
			t.Fatalf("%s: got nil error, want %v + %v", label, wantSentinel, wantCause)
		}
		var plugErr *Error
		if !errors.As(got, &plugErr) {
			t.Fatalf("%s: errors.As(%T, *plugin.Error) = false", label, got)
		}
		if !errors.Is(got, wantSentinel) {
			t.Fatalf("%s: errors.Is(%v, %v) = false", label, got, wantSentinel)
		}
		if wantCause != nil && !errors.Is(got, wantCause) {
			t.Fatalf("%s: errors.Is(%v, %v) = false (Cause=%v)", label, got, wantCause, plugErr.Cause)
		}
		return plugErr
	}

	// 1. BuildRequest and BuildRequestFromSet target validation & lookup causes.
	assertPlugCause(t, "BuildRequest invalid target", func() error {
		_, e := BuildRequest(cRes, RequestOptions{FilesToGenerate: []string{"../bad.proto"}})
		return e
	}(), ErrInvalidRequest, source.ErrInvalidPath)

	assertPlugCause(t, "BuildRequest missing target", func() error {
		_, e := BuildRequest(cRes, RequestOptions{FilesToGenerate: []string{"missing.proto"}})
		return e
	}(), ErrInvalidRequest, protoregistry.NotFound)

	assertPlugCause(t, "BuildRequestFromSet invalid target", func() error {
		_, e := BuildRequestFromSet(cRes.Set(), RequestOptions{FilesToGenerate: []string{"../bad.proto"}})
		return e
	}(), ErrInvalidRequest, source.ErrInvalidPath)

	assertPlugCause(t, "BuildRequestFromSet missing target", func() error {
		_, e := BuildRequestFromSet(cRes.Set(), RequestOptions{FilesToGenerate: []string{"missing.proto"}})
		return e
	}(), ErrInvalidRequest, protoregistry.NotFound)

	// 2. NewRequest path validation and descriptor.BuildFileDescriptorSet causes.
	assertPlugCause(t, "NewRequest invalid proto_file", func() error {
		_, e := NewRequest(&pluginpb.CodeGeneratorRequest{
			FileToGenerate: []string{"ok.proto"},
			ProtoFile:      []*descriptorpb.FileDescriptorProto{{Name: proto.String("../bad.proto")}},
		}, DefaultHydrateOptions())
		return e
	}(), ErrInvalidRequest, source.ErrInvalidPath)

	assertPlugCause(t, "NewRequest invalid source_file_descriptors", func() error {
		_, e := NewRequest(&pluginpb.CodeGeneratorRequest{
			FileToGenerate:        []string{"ok.proto"},
			ProtoFile:             []*descriptorpb.FileDescriptorProto{{Name: proto.String("ok.proto")}},
			SourceFileDescriptors: []*descriptorpb.FileDescriptorProto{{Name: proto.String("../bad.proto")}},
		}, DefaultHydrateOptions())
		return e
	}(), ErrInvalidRequest, source.ErrInvalidPath)

	assertPlugCause(t, "NewRequest invalid file_to_generate", func() error {
		_, e := NewRequest(&pluginpb.CodeGeneratorRequest{
			FileToGenerate: []string{"../bad.proto"},
			ProtoFile:      []*descriptorpb.FileDescriptorProto{{Name: proto.String("ok.proto")}},
		}, DefaultHydrateOptions())
		return e
	}(), ErrInvalidRequest, source.ErrInvalidPath)

	assertPlugCause(t, "NewRequest runtimeSet unresolved import", func() error {
		_, e := NewRequest(&pluginpb.CodeGeneratorRequest{
			FileToGenerate: []string{"ok.proto"},
			ProtoFile: []*descriptorpb.FileDescriptorProto{{
				Name:       proto.String("ok.proto"),
				Syntax:     proto.String("proto3"),
				Dependency: []string{"missing_dep.proto"},
			}},
		}, DefaultHydrateOptions())
		return e
	}(), ErrInvalidRequest, descriptor.ErrUnresolvedImport)

	assertPlugCause(t, "NewRequest sourceSet unresolved import", func() error {
		_, e := NewRequest(&pluginpb.CodeGeneratorRequest{
			FileToGenerate: []string{"ok.proto"},
			ProtoFile: []*descriptorpb.FileDescriptorProto{{
				Name:   proto.String("ok.proto"),
				Syntax: proto.String("proto3"),
			}},
			SourceFileDescriptors: []*descriptorpb.FileDescriptorProto{{
				Name:       proto.String("ok.proto"),
				Syntax:     proto.String("proto3"),
				Dependency: []string{"missing_src_dep.proto"},
			}},
		}, DefaultHydrateOptions())
		return e
	}(), ErrInvalidRequest, descriptor.ErrUnresolvedImport)

	// 3. Response authoring, EmitMetadataSidecar, Run I/O + wire, UnmarshalResponse, and ApplyResponse causes.
	resp := NewResponse(DefaultCapabilities())
	assertPlugCause(t, "NewGeneratedFile invalid path", func() error {
		_, e := resp.NewGeneratedFile("../bad.txt")
		return e
	}(), ErrInvalidResponse, source.ErrInvalidPath)

	assertPlugCause(t, "NewInsertion invalid path", func() error {
		_, e := resp.NewInsertion("../bad.txt", "hook")
		return e
	}(), ErrInvalidResponse, source.ErrInvalidPath)

	assertPlugCause(t, "EmitMetadataSidecar nil GeneratedFile", func() error {
		_, e := resp.EmitMetadataSidecar(nil)
		return e
	}(), ErrInvalidResponse, nil)

	errMarshalBoom := errors.New("marshal failure")
	sidecarPlug := assertPlugCause(t, "encodeMetadataSidecar marshal failure", func() error {
		_, e := encodeMetadataSidecar("gen/out.rs.pb.meta", &descriptorpb.GeneratedCodeInfo{}, func(proto.Message) ([]byte, error) {
			return nil, errMarshalBoom
		})
		return e
	}(), ErrInvalidResponse, errMarshalBoom)
	if sidecarPlug.File != "gen/out.rs.pb.meta" {
		t.Fatalf("encodeMetadataSidecar File = %q, want gen/out.rs.pb.meta", sidecarPlug.File)
	}

	runOpts := DefaultRunOptions()
	runOpts.PluginName = "protoc-gen-cause"

	errReadBoom := errors.New("stdin read failure")
	readPlug := assertPlugCause(t, "Run reader failure",
		Run(t.Context(), iotest.ErrReader(errReadBoom), &bytes.Buffer{}, runOpts, func(context.Context, *Request, *Response) error {
			return nil
		}),
		ErrInvalidRequest, errReadBoom,
	)
	if readPlug.Plugin != "protoc-gen-cause" {
		t.Fatalf("Run reader failure Plugin = %q, want protoc-gen-cause", readPlug.Plugin)
	}

	assertPlugCause(t, "Run wire unmarshal failure",
		Run(t.Context(), bytes.NewReader([]byte{0xff, 0xff, 0xff}), &bytes.Buffer{}, runOpts, func(context.Context, *Request, *Response) error {
			return nil
		}),
		ErrInvalidRequest, proto.Error,
	)

	rawReq, err := BuildRequest(cRes, DefaultRequestOptions())
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	reqWire, err := proto.Marshal(rawReq)
	if err != nil {
		t.Fatalf("Marshal(rawReq): %v", err)
	}
	errWriteBoom := errors.New("stdout write failure")
	writePlug := assertPlugCause(t, "Run writer failure",
		Run(t.Context(), bytes.NewReader(reqWire), failingWriter{err: errWriteBoom}, runOpts, func(context.Context, *Request, *Response) error {
			return nil
		}),
		ErrInvalidResponse, errWriteBoom,
	)
	if writePlug.Plugin != "protoc-gen-cause" {
		t.Fatalf("Run writer failure Plugin = %q, want protoc-gen-cause", writePlug.Plugin)
	}

	encRespPlug := assertPlugCause(t, "writeEncodedResponse marshal failure",
		writeEncodedResponse("protoc-gen-cause", &bytes.Buffer{}, &pluginpb.CodeGeneratorResponse{}, func(proto.Message) ([]byte, error) {
			return nil, errMarshalBoom
		}),
		ErrInvalidResponse, errMarshalBoom,
	)
	if encRespPlug.Plugin != "protoc-gen-cause" {
		t.Fatalf("writeEncodedResponse Plugin = %q, want protoc-gen-cause", encRespPlug.Plugin)
	}

	assertPlugCause(t, "UnmarshalResponse invalid wire", func() error {
		_, e := UnmarshalResponse([]byte{0xff, 0xff, 0xff})
		return e
	}(), ErrInvalidResponse, proto.Error)

	assertPlugCause(t, "ApplyResponse invalid file path", func() error {
		_, e := ApplyResponse("protoc-gen-cause", nil, nil, &pluginpb.CodeGeneratorResponse{
			File: []*pluginpb.CodeGeneratorResponse_File{{
				Name:    proto.String("../bad.txt"),
				Content: proto.String("x"),
			}},
		})
		return e
	}(), ErrInvalidResponse, source.ErrInvalidPath)

	assertPlugCause(t, "ApplyResponse invalid insertion file path", func() error {
		_, e := ApplyResponse("protoc-gen-cause", nil, nil, &pluginpb.CodeGeneratorResponse{
			File: []*pluginpb.CodeGeneratorResponse_File{{
				Name:           proto.String("../bad.txt"),
				InsertionPoint: proto.String("hook"),
				Content:        proto.String("x"),
			}},
		})
		return e
	}(), ErrInvalidResponse, source.ErrInvalidPath)
}
