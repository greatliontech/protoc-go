package source

import (
	"errors"
	"strings"
	"testing"
)

func TestPathErrorFormattingAndUnwrap(t *testing.T) {
	t.Parallel()

	var nilErr *PathError
	if got := nilErr.Error(); got != "<nil>" {
		t.Fatalf("nil PathError.Error() = %q, want %q", got, "<nil>")
	}

	err := &PathError{Path: "../secret.proto", Reason: "path must not contain '..' segments"}
	if !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("errors.Is(%v, ErrInvalidPath) = false, want true", err)
	}
	if errors.Is(err, ErrNotFound) {
		t.Fatalf("errors.Is(%v, ErrNotFound) = true, want false", err)
	}
	if !strings.Contains(err.Error(), "../secret.proto") {
		t.Fatalf("PathError.Error() = %q, missing path", err.Error())
	}
}
