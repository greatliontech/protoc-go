package format_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/format"
	"github.com/greatliontech/protoc-go/syntax"
)

func TestParseErrorFormattingAndUnwrap(t *testing.T) {
	t.Parallel()

	var nilErr *format.ParseError
	if got := nilErr.Error(); got != format.ErrParse.Error() {
		t.Fatalf("nil ParseError.Error() = %q, want %q", got, format.ErrParse.Error())
	}

	emptyErr := &format.ParseError{File: "broken.proto"}
	if !errors.Is(emptyErr, format.ErrParse) {
		t.Fatalf("errors.Is(emptyErr, ErrParse) = false")
	}
	if got := emptyErr.Error(); !strings.Contains(got, "broken.proto") {
		t.Fatalf("emptyErr.Error() = %q, want file prefix", got)
	}

	noFileErr := &format.ParseError{}
	if got := noFileErr.Error(); got != format.ErrParse.Error() {
		t.Fatalf("noFileErr.Error() = %q, want %q", got, format.ErrParse.Error())
	}

	_, err := format.FormatWithOptions([]byte("syntax = \"proto3\";\nmessage {\n"), format.Options{
		File: "svc/bad.proto",
	})
	if err == nil {
		t.Fatalf("expected error on invalid .proto")
	}
	if !errors.Is(err, format.ErrParse) {
		t.Fatalf("errors.Is(err, ErrParse) = false: %v", err)
	}
	var pe *format.ParseError
	if !errors.As(err, &pe) {
		t.Fatalf("expected *format.ParseError, got %T", err)
	}
	if pe.File != "svc/bad.proto" {
		t.Fatalf("pe.File = %q, want %q", pe.File, "svc/bad.proto")
	}
	if len(pe.Diagnostics) == 0 || pe.Diagnostics[0].Severity != diag.SeverityError {
		t.Fatalf("expected error diagnostics, got %+v", pe.Diagnostics)
	}
	if !strings.Contains(pe.Error(), "svc/bad.proto:2:") {
		t.Fatalf("expected 1-based line coordinate in %q", pe.Error())
	}

	// Refuses nil tree and all standalone textformat aggregate trees (including
	// comment-only `#` and empty aggregate trees).
	if _, err := format.FormatTree(nil); !errors.Is(err, format.ErrParse) {
		t.Fatalf("FormatTree(nil) = %v, want ErrParse", err)
	}
	for _, aggInput := range []string{
		"a: 1\nb: \"two\"\n",
		"# standalone textproto comment\n",
		"",
	} {
		aggTree := syntax.ParseAggregate([]byte(aggInput), syntax.DefaultOptions())
		if _, err := format.FormatTree(aggTree); !errors.Is(err, format.ErrParse) {
			t.Fatalf("FormatTree(ParseAggregate(%q)) = %v, want ErrParse", aggInput, err)
		}
	}

	// Refuses interior aggregate option syntax errors as well.
	if _, err := format.Format([]byte("syntax = \"proto3\";\noption (x) = { a: [1, 2,] };\n")); !errors.Is(err, format.ErrParse) {
		t.Fatalf("expected ErrParse on trailing comma inside aggregate array, got %v", err)
	}

	// Warnings (such as reserved non-identifier string names in Proto3) do NOT
	// block formatting.
	withWarning := []byte("syntax = \"proto3\";\n\nmessage M {\n  reserved \"not-an-ident\";\n}\n")
	got, err := format.Format(withWarning)
	if err != nil {
		t.Fatalf("unexpected error on warning-only input: %v", err)
	}
	if string(got) != string(withWarning) {
		t.Fatalf("got:\n%s\nwant:\n%s", got, withWarning)
	}
}
