package cst_test

import (
	"bytes"
	"testing"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/token"
)

func FuzzCSTBuilderRedNavigationAndComments(f *testing.F) {
	f.Add([]byte("// leading\n/* block\n * mid\n */\nmessage M { int32 a = 1; // trailing\n}\n"), uint16(15))
	f.Add([]byte("/* a *//* b */\n\n// detached\n\n// attached\nfoo\n"), uint16(7))
	f.Add([]byte(""), uint16(0))
	f.Add([]byte("/// triple\r\n/*\r\n * crlf\r\n */"), uint16(4))

	f.Fuzz(func(t *testing.T, raw []byte, rawOff uint16) {
		if len(raw) > 4096 {
			return
		}
		toks, _ := token.Lex(raw, token.DefaultOptions())
		b := cst.NewBuilder(raw)
		b.StartNode(cst.KindFile)
		split := len(toks) / 2
		if split > 0 {
			b.StartNode(cst.KindError)
			for _, tok := range toks[:split] {
				b.AddToken(tok)
			}
			b.FinishNode()
		}
		for _, tok := range toks[split:] {
			b.AddToken(tok)
		}
		green := b.FinishRoot()

		if got := green.Bytes(); !bytes.Equal(got, raw) {
			t.Fatalf("CST Green.Bytes() failed verbatim round-trip")
		}
		root := cst.NewRoot(green)
		fs := root.FullSpan()
		if fs.Start != 0 || fs.End != len(raw) {
			t.Fatalf("root.FullSpan() = %v, want [0..%d)", fs, len(raw))
		}

		// Verify TokenAtOffset covers arbitrary valid offsets within [0, len(raw)].
		off := 0
		if len(raw) > 0 {
			off = int(rawOff) % (len(raw) + 1)
		}
		if tok, ok := root.TokenAtOffset(off); !ok {
			t.Fatalf("root.TokenAtOffset(%d) = false for non-empty tree (len=%d)", off, len(raw))
		} else {
			tfs := tok.FullSpan()
			if off < tfs.Start || off > tfs.End {
				t.Fatalf("TokenAtOffset(%d) returned token with FullSpan %v not covering offset", off, tfs)
			}
		}

		// Exercise HarvestBetween, CommentTracker, StripLineComment, and StripBlockComment.
		var prev cst.Token
		var tracker *cst.CommentTracker
		for tok := range root.Tokens() {
			if parent, ok := tok.Parent(); !ok {
				t.Fatalf("token %v missing parent node", tok.Kind())
			} else if pfs := parent.FullSpan(); tok.FullSpan().Start < pfs.Start || tok.FullSpan().End > pfs.End {
				t.Fatalf("token FullSpan %v outside parent FullSpan %v", tok.FullSpan(), pfs)
			}
			if tracker == nil {
				tracker = cst.NewCommentTracker(tok)
			}
			_, _, _ = cst.HarvestBetween(prev, tok)
			if !prev.IsZero() {
				_ = tracker.OnDeclarationEnd(prev, tok)
			}
			for tr := range tok.Leading() {
				switch tr.Kind() {
				case token.TriviaLineComment:
					_ = cst.StripLineComment(tr.Text(), true)
					_ = cst.StripLineComment(tr.Text(), false)
				case token.TriviaBlockComment:
					_ = cst.StripBlockComment(tr.Text())
				}
			}
			prev = tok
		}
		_ = cst.StripLineComment(string(raw), true)
		_ = cst.StripBlockComment(string(raw))
	})
}
