package workspace

import (
	"errors"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestRenameErrorFormattingAndUnwrap(t *testing.T) {
	t.Parallel()

	var nilErr *RenameError
	if got := nilErr.Error(); got != "<nil>" {
		t.Fatalf("nil RenameError.Error() = %q, want <nil>", got)
	}
	if nilErr.Unwrap() != nil {
		t.Fatalf("nil RenameError.Unwrap() = %v, want nil", nilErr.Unwrap())
	}
	if got := ErrInvalidEdit.Error(); got != "workspace: invalid text edit" {
		t.Fatalf("ErrInvalidEdit.Error() = %q, want %q", got, "workspace: invalid text edit")
	}

	cases := []struct {
		name     string
		err      *RenameError
		sentinel error
		wantSub  string
	}{
		{
			name: "with_target_and_path",
			err: &RenameError{
				Path:   "acme/v1/user.proto",
				Target: "acme.v1.User",
				Reason: "duplicate symbol",
				Err:    ErrRenameConflict,
			},
			sentinel: ErrRenameConflict,
			wantSub:  "workspace rename acme.v1.User (acme/v1/user.proto): duplicate symbol",
		},
		{
			name: "with_path_only",
			err: &RenameError{
				Path:   "google/protobuf/timestamp.proto",
				Reason: "cannot modify well-known type",
				Err:    ErrReadOnly,
			},
			sentinel: ErrReadOnly,
			wantSub:  "workspace rename (google/protobuf/timestamp.proto): cannot modify well-known type",
		},
		{
			name: "reason_only",
			err: &RenameError{
				Reason: "bad identifier",
				Err:    ErrInvalidName,
			},
			sentinel: ErrInvalidName,
			wantSub:  "workspace rename: bad identifier",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !errors.Is(tc.err, tc.sentinel) {
				t.Fatalf("errors.Is(%v, %v) = false, want true", tc.err, tc.sentinel)
			}
			var target *RenameError
			if !errors.As(tc.err, &target) || target != tc.err {
				t.Fatalf("errors.As failed: got %v", target)
			}
			if got := tc.err.Error(); !strings.Contains(got, tc.wantSub) {
				t.Fatalf("Error() = %q, want substring %q", got, tc.wantSub)
			}
		})
	}
}

func TestRenameErrorRapidRoundTrip(t *testing.T) {
	t.Parallel()

	sentinels := []error{ErrAlreadyExists, ErrReadOnly, ErrInvalidName, ErrRenameTarget, ErrRenameConflict, ErrInvalidEdit}
	rapid.Check(t, func(rt *rapid.T) {
		path := rapid.StringMatching(`[a-z]{0,8}(\.proto)?`).Draw(rt, "path")
		target := rapid.StringMatching(`[a-zA-Z]{0,10}`).Draw(rt, "target")
		reason := rapid.StringMatching(`[a-z ]{1,16}`).Draw(rt, "reason")
		sent := rapid.SampledFrom(sentinels).Draw(rt, "sentinel")

		re := &RenameError{Path: path, Target: target, Reason: reason, Err: sent}
		if !errors.Is(re, sent) {
			rt.Fatalf("errors.Is lost sentinel %v", sent)
		}
		msg := re.Error()
		if !strings.Contains(msg, reason) {
			rt.Fatalf("Error() %q missing reason %q", msg, reason)
		}
	})
}
