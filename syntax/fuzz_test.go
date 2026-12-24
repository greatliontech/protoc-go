package syntax_test

import (
	"bytes"
	"testing"

	"github.com/greatliontech/protoc-go/syntax"
)

func FuzzParseLosslessAndAggregateRecovery(f *testing.F) {
	f.Add([]byte("edition = \"2026\";\npackage acme.v1;\nexport message M { string id = 1; }\n"), uint16(10))
	f.Add([]byte("syntax = \"proto2\";\nmessage G { optional group Item = 1 { required int32 x = 2; } }\n"), uint16(20))
	f.Add([]byte("\xef\xbb\xbfedition = \"2024\";\nimport option \"a.proto\";\nmessage A { option (x) = { [type.googleapis.com/p.T] { a: 1 } }; }\n"), uint16(30))
	f.Add([]byte("message Unclosed { map<string, int32> m = 1; reserved 1 to max;"), uint16(5))

	f.Fuzz(func(t *testing.T, raw []byte, rawOff uint16) {
		if len(raw) > 8192 {
			return
		}
		checkTree := func(label string, tr *syntax.Tree) {
			t.Helper()
			if got := tr.Green().Bytes(); !bytes.Equal(got, raw) {
				t.Fatalf("%s failed verbatim lossless round-trip", label)
			}
			root := tr.Root()
			if fs := root.FullSpan(); fs.Start != 0 || fs.End != len(raw) {
				t.Fatalf("%s Root().FullSpan() = %v, want [0..%d)", label, fs, len(raw))
			}
			for _, d := range tr.Diagnostics() {
				if d.Span.Start < 0 || d.Span.End < d.Span.Start || d.Span.End > len(raw) {
					t.Fatalf("%s diagnostic span out of bounds: %v (len=%d)", label, d.Span, len(raw))
				}
				for _, lbl := range d.Labels {
					if lbl.Span.Start < 0 || lbl.Span.End < lbl.Span.Start || lbl.Span.End > len(raw) {
						t.Fatalf("%s label span out of bounds: %v (len=%d)", label, lbl.Span, len(raw))
					}
				}
			}
			off := 0
			if len(raw) > 0 {
				off = int(rawOff) % (len(raw) + 1)
			}
			if tok, ok := root.TokenAtOffset(off); !ok {
				t.Fatalf("%s TokenAtOffset(%d) = false", label, off)
			} else if tfs := tok.FullSpan(); off < tfs.Start || off > tfs.End {
				t.Fatalf("%s TokenAtOffset(%d) FullSpan = %v", label, off, tfs)
			}
		}

		tr := syntax.Parse(raw, syntax.Options{File: "fuzz.proto"})
		checkTree("Parse", tr)
		fv := tr.View()
		for range fv.Imports() {
		}
		for range fv.Messages() {
		}
		for range fv.Enums() {
		}
		for range fv.Services() {
		}
		for range fv.Options() {
		}

		agg := syntax.ParseAggregate(raw, syntax.Options{File: "fuzz.textproto"})
		checkTree("ParseAggregate", agg)
	})
}
