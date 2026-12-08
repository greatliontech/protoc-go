package token_test

import (
	"bytes"
	"math"
	"testing"

	"github.com/greatliontech/protoc-go/token"
)

func FuzzLexerLosslessAndLiteralDecoders(f *testing.F) {
	f.Add([]byte("edition = \"2026\";\n// comment\nmessage M { string s = 1 [default = \"a\\n\\x41\\u0042\"]; }\n"))
	f.Add([]byte("\xef\xbb\xbf# hash comment\n0xdeadbeef 0777 1.5e-10 'single\\'quote' /* block */"))
	f.Add([]byte("\"unterminated\\"))
	f.Add([]byte("/* unterminated block"))

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 8192 {
			return
		}
		for _, mode := range []token.Mode{token.ModeProto, token.ModeTextFormat} {
			opts := token.DefaultOptions()
			opts.Mode = mode
			toks, diags := token.Lex(raw, opts)

			if len(toks) == 0 {
				t.Fatalf("mode %v lexer returned 0 tokens", mode)
			}
			lastTok := toks[len(toks)-1]
			if lastTok.Kind != token.KindEOF || lastTok.Span.Start != len(raw) || lastTok.Span.End != len(raw) {
				t.Fatalf("mode %v terminal token = %+v, want KindEOF at [%d..%d)", mode, lastTok, len(raw), len(raw))
			}
			for _, d := range diags {
				if d.Span.Start < 0 || d.Span.End < d.Span.Start || d.Span.End > len(raw) {
					t.Fatalf("mode %v diagnostic span out of bounds: %v (len=%d)", mode, d.Span, len(raw))
				}
			}

			var rebuilt bytes.Buffer
			rebuilt.Grow(len(raw))
			prevEnd := 0
			for _, tok := range toks {
				for _, tr := range tok.Leading {
					if tr.Span.Start != prevEnd || tr.Span.End < tr.Span.Start || tr.Span.End > len(raw) {
						t.Fatalf("mode %v leading trivia span out of sequence: %v (prevEnd=%d len=%d)", mode, tr.Span, prevEnd, len(raw))
					}
					rebuilt.Write(raw[tr.Span.Start:tr.Span.End])
					prevEnd = tr.Span.End
				}
				if tok.Span.Start != prevEnd || tok.Span.End < tok.Span.Start || tok.Span.End > len(raw) {
					t.Fatalf("mode %v token span out of sequence: %v (prevEnd=%d len=%d)", mode, tok.Span, prevEnd, len(raw))
				}
				rebuilt.Write(raw[tok.Span.Start:tok.Span.End])
				prevEnd = tok.Span.End
				if tok.Kind == token.KindString {
					_ = token.UnescapeString(tok.Bytes(raw))
				}
				for _, tr := range tok.Trailing {
					if tr.Span.Start != prevEnd || tr.Span.End < tr.Span.Start || tr.Span.End > len(raw) {
						t.Fatalf("mode %v trailing trivia span out of sequence: %v (prevEnd=%d len=%d)", mode, tr.Span, prevEnd, len(raw))
					}
					rebuilt.Write(raw[tr.Span.Start:tr.Span.End])
					prevEnd = tr.Span.End
				}
			}
			if !bytes.Equal(rebuilt.Bytes(), raw) {
				t.Fatalf("mode %v lexer failed lossless reconstruction: rebuilt len=%d want len=%d", mode, rebuilt.Len(), len(raw))
			}
		}

		// Exercise literal decoders directly on untrusted bytes.
		_ = token.UnescapeString(raw)
		quoted := make([]byte, 0, len(raw)+2)
		quoted = append(quoted, '"')
		quoted = append(quoted, raw...)
		quoted = append(quoted, '"')
		_ = token.UnescapeString(quoted)

		escaped := token.CEscapeBytes(raw)
		roundTrip, err := token.CUnescapeBytes(escaped)
		if err != nil || !bytes.Equal(roundTrip, raw) {
			t.Fatalf("CEscapeBytes/CUnescapeBytes round-trip failed: err=%v", err)
		}
		_, _ = token.CUnescapeBytes(string(raw))
		_, _ = token.ParseUintLiteral(string(raw), math.MaxUint64)
		if v, ok := token.ParseFloatLiteral(string(raw)); ok {
			_ = token.NarrowFloat32(v)
		}
		_ = token.IsIdent(string(raw))
	})
}
