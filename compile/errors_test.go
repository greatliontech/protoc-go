package compile

import (
	"errors"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/span"
)

type fatalTB interface {
	Helper()
	Fatalf(string, ...any)
}

func requireCompileErrorDiag(tb fatalTB, err error, wantCode diag.Code, wantFile string) []diag.Diagnostic {
	tb.Helper()
	var compErr *Error
	if !errors.As(err, &compErr) {
		tb.Fatalf("expected *compile.Error (%v), got %v", wantCode, err)
	}
	var matched []diag.Diagnostic
	for _, dg := range compErr.Diagnostics() {
		if dg.Severity != diag.SeverityError || dg.Code != wantCode {
			continue
		}
		if wantFile != "" && dg.File != wantFile {
			continue
		}
		matched = append(matched, dg)
	}
	if len(matched) == 0 {
		tb.Fatalf("missing error diagnostic code %v (file=%q) in %+v", wantCode, wantFile, compErr.Diagnostics())
	}
	return matched
}

func TestErrorFormattingAndCloning(t *testing.T) {
	t.Parallel()

	var nilErr *Error
	if nilErr.Error() != "compile: failed" || nilErr.Diagnostics() != nil {
		t.Fatalf("nil Error behavior mismatch: %q", nilErr.Error())
	}

	emptyErr := NewError(nil, nil)
	if emptyErr.Error() != "compile: failed" {
		t.Fatalf("empty Error.Error() = %q, want \"compile: failed\"", emptyErr.Error())
	}

	warnOnly := NewError([]diag.Diagnostic{
		{Severity: diag.SeverityWarning, Code: CodeImportUnused, File: "a.proto", Message: "unused"},
	}, nil)
	if !strings.Contains(warnOnly.Error(), "1 diagnostics") {
		t.Fatalf("warnOnly.Error() = %q", warnOnly.Error())
	}

	idx := span.NewLineIndex([]byte("syntax = \"proto3\";\nmessage Foo {}\n"))
	err := NewError([]diag.Diagnostic{
		{
			Severity: diag.SeverityError,
			Code:     CodeSymbolDuplicate,
			File:     "b.proto",
			Span:     span.Span{Start: 0, End: 3},
			Message:  "second",
		},
		{
			Severity: diag.SeverityError,
			Code:     CodeSymbolUndefined,
			File:     "a.proto",
			Span:     span.Span{Start: 19, End: 26},
			Message:  "first",
			Labels:   []diag.Label{{Span: span.Span{Start: 0, End: 6}, Message: "here"}},
		},
	}, map[string]*span.LineIndex{"a.proto": idx})

	formatted := err.Error()
	if !strings.HasPrefix(formatted, "a.proto:2:1: error: first") || !strings.Contains(formatted, "b.proto:") {
		t.Fatalf("Error.Error() sorting/formatting mismatch:\n%s", formatted)
	}

	got := err.Diagnostics()
	got[0].Labels[0].Message = "mutated"
	if err.Diagnostics()[0].Labels[0].Message == "mutated" {
		t.Fatalf("Error.Diagnostics() failed to defensively clone Labels")
	}
}
