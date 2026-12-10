package format_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/format"
)

func FuzzFormatIdempotenceAndCommentConservation(f *testing.F) {
	f.Add([]byte("// Header\nedition = \"2026\";\npackage acme;\nexport message Item {\n  string id = 1; // inline\n}\n"))
	f.Add([]byte("syntax = \"proto2\";\nmessage Legacy { optional group G = 1 { optional int32 a = 2 [default = 7]; } }\n"))
	f.Add([]byte("edition = \"2024\";\nimport \"a.proto\";\nimport option \"b.proto\";\nmessage M { option (x) = < a: 1 >; reserved foo, bar; }\n"))
	f.Add([]byte("syntax = \"proto3\";\nmessage M ///*\n{}\n"))
	f.Add([]byte("syntax = \"proto3\";\noption foo = // /* comment\n  \"a\"\n  \"b\";\n"))
	f.Add([]byte("edition = \"2024\";\nexport // pb:ignore MESSAGE_PASCAL_CASE\nmessage bad_msg { string x = 1 // pb:ignore FIELD_LOWER_SNAKE_CASE\n [deprecated = true]; }\n"))

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 8192 {
			return
		}
		formatted, err := format.FormatWithOptions(raw, format.Options{File: "fuzz.proto"})
		if err != nil {
			if !errors.Is(err, format.ErrParse) {
				t.Fatalf("FormatWithOptions error does not wrap format.ErrParse: %v", err)
			}
			var pe *format.ParseError
			if errors.As(err, &pe) {
				for _, d := range pe.Diagnostics {
					if d.Span.Start < 0 || d.Span.End < d.Span.Start || d.Span.End > len(raw) {
						t.Fatalf("ParseError diagnostic span out of bounds: %v (len=%d)", d.Span, len(raw))
					}
				}
			}
			return
		}
		if bytes.HasPrefix(formatted, []byte{0xEF, 0xBB, 0xBF}) {
			t.Fatalf("formatted output retained leading UTF-8 BOM")
		}
		if len(formatted) > 0 && (!bytes.HasSuffix(formatted, []byte{'\n'}) || bytes.HasSuffix(formatted, []byte("\n\n"))) {
			t.Fatalf("formatted output lacks single trailing newline: %q", string(formatted))
		}
		for i, line := range strings.Split(string(formatted), "\n") {
			if strings.TrimRight(line, " \t") != line {
				t.Fatalf("formatted line %d has trailing whitespace %q in:\n%s", i+1, line, string(formatted))
			}
		}
		again, err := format.FormatWithOptions(formatted, format.Options{File: "fuzz.proto"})
		if err != nil || !bytes.Equal(again, formatted) {
			t.Fatalf("Format non-idempotent: err=%v\n%s", err, firstDiff(again, formatted))
		}
		if a, b := extractComments(raw), extractComments(formatted); !slices.Equal(a, b) {
			t.Fatalf("Format failed comment conservation:\nin:  %q\nout: %q", a, b)
		}
	})
}
