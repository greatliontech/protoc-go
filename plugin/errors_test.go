package plugin

import (
	"errors"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestErrorFormattingAndUnwrap(t *testing.T) {
	t.Parallel()

	var nilErr *Error
	if nilErr.Error() != "" || nilErr.Unwrap() != nil {
		t.Fatalf("nil *Error = (%q, %v), want empty", nilErr.Error(), nilErr.Unwrap())
	}

	cases := []struct {
		err      *Error
		wantSubs []string
		sentinel error
	}{
		{
			err: &Error{
				Plugin:         "protoc-gen-demo",
				File:           "api/service.txt",
				InsertionPoint: "methods",
				Reason:         "insertion point not found",
				Err:            ErrInsertionPoint,
			},
			wantSubs: []string{"protoc-gen-demo", "api/service.txt", "methods", "insertion point not found"},
			sentinel: ErrInsertionPoint,
		},
		{
			err: &Error{
				File:   "api/service.proto",
				Reason: "unsupported edition",
				Err:    ErrUnsupportedEdition,
			},
			wantSubs: []string{"plugin: api/service.proto: unsupported edition"},
			sentinel: ErrUnsupportedEdition,
		},
		{
			err: &Error{
				Plugin: "protoc-gen-custom",
				Err:    ErrInvalidResponse,
			},
			wantSubs: []string{"protoc-gen-custom", "invalid CodeGeneratorResponse"},
			sentinel: ErrInvalidResponse,
		},
		{
			err: &Error{
				File: "api/only_file.proto",
				Err:  ErrInvalidRequest,
			},
			wantSubs: []string{"plugin: api/only_file.proto: plugin: invalid CodeGeneratorRequest"},
			sentinel: ErrInvalidRequest,
		},
		{
			err:      &Error{},
			wantSubs: []string{"plugin"},
		},
	}

	for _, tc := range cases {
		got := tc.err.Error()
		for _, sub := range tc.wantSubs {
			if !strings.Contains(got, sub) {
				t.Fatalf("Error() = %q, missing %q", got, sub)
			}
		}
		if tc.sentinel != nil && !errors.Is(tc.err, tc.sentinel) {
			t.Fatalf("errors.Is(%v, %v) = false", tc.err, tc.sentinel)
		}
	}
}

func TestErrorRoundTripRapid(t *testing.T) {
	t.Parallel()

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

	rapid.Check(t, func(rt *rapid.T) {
		plug := rapid.SampledFrom([]string{"", "protoc-gen-x", "gen-doc"}).Draw(rt, "plug")
		file := rapid.SampledFrom([]string{"", "a/b.txt", "out.gen"}).Draw(rt, "file")
		ins := rapid.SampledFrom([]string{"", "scope", "imports"}).Draw(rt, "ins")
		reason := rapid.SampledFrom([]string{"", "bad state", "conflict"}).Draw(rt, "reason")
		sent := sentinels[rapid.IntRange(0, len(sentinels)-1).Draw(rt, "sent")]

		e := &Error{
			Plugin:         plug,
			File:           file,
			InsertionPoint: ins,
			Reason:         reason,
			Err:            sent,
		}
		if e.Error() == "" || strings.HasSuffix(e.Error(), ": ") {
			rt.Fatalf("non-nil *Error formatted invalidly: %q", e.Error())
		}
		if !errors.Is(e, sent) {
			rt.Fatalf("errors.Is failed for sentinel %v", sent)
		}
	})
}
