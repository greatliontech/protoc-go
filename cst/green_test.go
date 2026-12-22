package cst_test

import (
	"bytes"
	"testing"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/token"
	"pgregory.net/rapid"
)

func TestGreenTriviaAndTokenImmutability(t *testing.T) {
	lead := []cst.GreenTrivia{
		cst.NewGreenTrivia(token.TriviaWhitespace, "  "),
		cst.NewGreenTrivia(token.TriviaBlockComment, "/*hi*/"),
	}
	trail := []cst.GreenTrivia{
		cst.NewGreenTrivia(token.TriviaWhitespace, " "),
		cst.NewGreenTrivia(token.TriviaLineComment, "// tail"),
		cst.NewGreenTrivia(token.TriviaNewline, "\n"),
	}
	gt := cst.NewGreenToken(token.KindIdent, "message", lead, trail)

	// Mutating caller slices after construction must not affect GreenToken.
	lead[0] = cst.NewGreenTrivia(token.TriviaWhitespace, "\t\t\t")
	trail[1] = cst.NewGreenTrivia(token.TriviaLineComment, "// mutated")

	if gt.Kind() != token.KindIdent {
		t.Fatalf("Kind() = %v, want KindIdent", gt.Kind())
	}
	if gt.Text() != "message" || gt.TextLen() != 7 {
		t.Fatalf("Text() = %q (len %d), want %q (7)", gt.Text(), gt.TextLen(), "message")
	}
	if gt.LeadingCount() != 2 || gt.LeadingLen() != 8 {
		t.Fatalf("LeadingCount=%d LeadingLen=%d, want 2 and 8", gt.LeadingCount(), gt.LeadingLen())
	}
	if gt.LeadingAt(0).Kind() != token.TriviaWhitespace || gt.LeadingAt(0).Text() != "  " || gt.LeadingAt(0).Len() != 2 {
		t.Fatalf("LeadingAt(0) = %+v", gt.LeadingAt(0))
	}
	if gt.TrailingCount() != 3 || gt.TrailingLen() != 9 {
		t.Fatalf("TrailingCount=%d TrailingLen=%d, want 3 and 9", gt.TrailingCount(), gt.TrailingLen())
	}
	if gt.TrailingAt(1).Text() != "// tail" {
		t.Fatalf("TrailingAt(1).Text() = %q, want %q", gt.TrailingAt(1).Text(), "// tail")
	}
	if gt.FullLen() != 8+7+9 {
		t.Fatalf("FullLen() = %d, want 24", gt.FullLen())
	}

	var buf bytes.Buffer
	gt.WriteTo(&buf)
	want := "  /*hi*/message // tail\n"
	if buf.String() != want {
		t.Fatalf("WriteTo() = %q, want %q", buf.String(), want)
	}
}

func TestGreenElementAndStructuralSharing(t *testing.T) {
	var zeroElem cst.GreenElement
	if zeroElem.IsNode() || zeroElem.IsToken() || zeroElem.FullLen() != 0 {
		t.Fatalf("zero GreenElement should be empty: %+v", zeroElem)
	}
	if _, ok := zeroElem.AsNode(); ok {
		t.Fatal("zero GreenElement.AsNode() returned true")
	}
	if _, ok := zeroElem.AsToken(); ok {
		t.Fatal("zero GreenElement.AsToken() returned true")
	}

	tokA := cst.NewGreenToken(token.KindIdent, "syntax", []cst.GreenTrivia{
		cst.NewGreenTrivia(token.TriviaWhitespace, " "),
	}, nil)
	tokEq := cst.NewGreenToken(token.KindSymbol, "=", []cst.GreenTrivia{
		cst.NewGreenTrivia(token.TriviaWhitespace, " "),
	}, nil)
	tokStr := cst.NewGreenToken(token.KindString, `"proto2"`, []cst.GreenTrivia{
		cst.NewGreenTrivia(token.TriviaWhitespace, " "),
	}, nil)
	tokSemi := cst.NewGreenToken(token.KindSymbol, ";", nil, []cst.GreenTrivia{
		cst.NewGreenTrivia(token.TriviaNewline, "\n"),
	})
	tokEOF := cst.NewGreenToken(token.KindEOF, "", []cst.GreenTrivia{
		cst.NewGreenTrivia(token.TriviaLineComment, "// end"),
	}, nil)

	strNode := cst.NewGreenNode(cst.KindStringLiteral, []cst.GreenElement{
		cst.TokenElement(tokStr),
	})
	children := []cst.GreenElement{
		cst.TokenElement(tokA),
		cst.TokenElement(tokEq),
		cst.NodeElement(strNode),
		cst.TokenElement(tokSemi),
	}
	decl := cst.NewGreenNode(cst.KindSyntaxDecl, children)
	// Mutate caller slice to verify defensive cloning.
	children[0] = cst.TokenElement(tokSemi)

	eofOnlyNode := cst.NewGreenNode(cst.KindEmptyDecl, nil)
	if eofOnlyNode.HasTokens() || eofOnlyNode.FullLen() != 0 {
		t.Fatalf("empty GreenNode: HasTokens=%v FullLen=%d", eofOnlyNode.HasTokens(), eofOnlyNode.FullLen())
	}

	root := cst.NewGreenNode(cst.KindFile, []cst.GreenElement{
		cst.NodeElement(eofOnlyNode),
		cst.NodeElement(decl),
		cst.TokenElement(tokEOF),
	})

	if !root.HasTokens() {
		t.Fatal("root.HasTokens() = false, want true")
	}
	wantText := " syntax = \"proto2\";\n// end"
	if root.Text() != wantText {
		t.Fatalf("root.Text() = %q, want %q", root.Text(), wantText)
	}
	if !bytes.Equal(root.Bytes(), []byte(wantText)) {
		t.Fatalf("root.Bytes() = %q, want %q", root.Bytes(), wantText)
	}
	if root.FullLen() != len(wantText) {
		t.Fatalf("root.FullLen() = %d, want %d", root.FullLen(), len(wantText))
	}

	// Replace `"proto2"` with `"proto3"` via WithChildReplaced and verify sibling
	// GreenTokens and GreenNodes are shared by pointer.
	tokStr3 := cst.NewGreenToken(token.KindString, `"proto3"`, []cst.GreenTrivia{
		cst.NewGreenTrivia(token.TriviaWhitespace, " "),
	}, nil)
	strNode3 := strNode.WithChildReplaced(0, cst.TokenElement(tokStr3))
	decl3 := decl.WithChildReplaced(2, cst.NodeElement(strNode3))
	root3 := root.WithChildReplaced(1, cst.NodeElement(decl3))

	if root.Text() != wantText {
		t.Fatalf("original root mutated: %q", root.Text())
	}
	wantText3 := " syntax = \"proto3\";\n// end"
	if root3.Text() != wantText3 {
		t.Fatalf("root3.Text() = %q, want %q", root3.Text(), wantText3)
	}
	sharedEOF, ok := root3.Child(2).AsToken()
	if !ok || sharedEOF != tokEOF {
		t.Fatal("expected sibling EOF GreenToken to be shared by pointer")
	}
	sharedEmpty, ok := root3.Child(0).AsNode()
	if !ok || sharedEmpty != eofOnlyNode {
		t.Fatal("expected sibling GreenNode to be shared by pointer")
	}
}

func TestBuilderCheckpointsAndSourceDetachment(t *testing.T) {
	raw := []byte("/*lead*/package foo.bar;\n")
	toks, diags := token.Lex(raw, token.DefaultOptions())
	if len(diags) != 0 {
		t.Fatalf("unexpected lex diags: %v", diags)
	}

	b := cst.NewBuilder(raw)
	// Mutate raw immediately after NewBuilder to prove Builder snapshots src.
	for i := range raw {
		raw[i] = 'X'
	}

	b.StartNode(cst.KindFile)
	declMark := b.Mark()
	b.AddToken(toks[0]) // "package"

	qualMark := b.Mark()
	b.AddToken(toks[1]) // "foo"
	b.StartNodeAt(qualMark, cst.KindQualifiedIdent)
	b.AddToken(toks[2]) // "."
	b.AddToken(toks[3]) // "bar"
	qualNode := b.FinishNode()

	b.StartNodeAt(declMark, cst.KindPackageDecl)
	b.AddToken(toks[4]) // ";"
	declNode := b.FinishNode()

	b.AddToken(toks[5]) // EOF
	root := b.FinishRoot()

	if qualNode.Kind() != cst.KindQualifiedIdent || qualNode.Text() != " foo.bar" {
		t.Fatalf("qualNode = %v %q", qualNode.Kind(), qualNode.Text())
	}
	if declNode.Kind() != cst.KindPackageDecl || declNode.NumChildren() != 3 {
		t.Fatalf("declNode = %v children=%d", declNode.Kind(), declNode.NumChildren())
	}
	if root.Text() != "/*lead*/package foo.bar;\n" {
		t.Fatalf("root.Text() = %q", root.Text())
	}

	// Verify AddGreenToken and AddNode reuse existing green pieces.
	b2 := cst.NewBuilder(nil)
	b2.StartNode(cst.KindFile)
	b2.AddNode(declNode)
	eofGT, _ := root.Child(1).AsToken()
	b2.AddGreenToken(eofGT)
	root2 := b2.FinishRoot()
	if root2.Text() != root.Text() {
		t.Fatalf("root2.Text() = %q, want %q", root2.Text(), root.Text())
	}
}

func TestBuilderAndGreenPanics(t *testing.T) {
	mustPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatalf("%s did not panic", name)
			}
		}()
		fn()
	}

	mustPanic("NodeElement(nil)", func() { cst.NodeElement(nil) })
	mustPanic("TokenElement(nil)", func() { cst.TokenElement(nil) })
	mustPanic("NewGreenNode(zero element)", func() {
		cst.NewGreenNode(cst.KindFile, []cst.GreenElement{{}})
	})
	mustPanic("WithChildReplaced(zero element)", func() {
		tok := cst.NewGreenToken(token.KindIdent, "a", nil, nil)
		n := cst.NewGreenNode(cst.KindFile, []cst.GreenElement{cst.TokenElement(tok)})
		n.WithChildReplaced(0, cst.GreenElement{})
	})
	mustPanic("FinishNode without StartNode", func() {
		b := cst.NewBuilder(nil)
		b.FinishNode()
	})
	mustPanic("FinishRoot with 0 frames", func() {
		b := cst.NewBuilder(nil)
		b.FinishRoot()
	})
	mustPanic("FinishRoot with 2 open frames", func() {
		b := cst.NewBuilder(nil)
		b.StartNode(cst.KindFile)
		b.StartNode(cst.KindError)
		b.FinishRoot()
	})
	mustPanic("FinishRoot with stray element before root", func() {
		b := cst.NewBuilder(nil)
		b.AddGreenToken(cst.NewGreenToken(token.KindIdent, "x", nil, nil))
		b.StartNode(cst.KindFile)
		b.FinishRoot()
	})
	mustPanic("StartNodeAt before parent frame start", func() {
		b := cst.NewBuilder(nil)
		cp := b.Mark()
		b.AddGreenToken(cst.NewGreenToken(token.KindIdent, "x", nil, nil))
		b.StartNode(cst.KindMessageDecl)
		b.StartNodeAt(cp, cst.KindError)
	})
	mustPanic("StartNodeAt beyond stack end", func() {
		b := cst.NewBuilder(nil)
		b.StartNode(cst.KindFile)
		b.StartNodeAt(cst.Checkpoint(5), cst.KindError)
	})
}

type greenTreePlan struct {
	leafRun  int
	children []greenTreePlan
}

func greenTreePlanGen(depth int) *rapid.Generator[greenTreePlan] {
	leafGen := rapid.Custom(func(rt *rapid.T) greenTreePlan {
		return greenTreePlan{leafRun: rapid.IntRange(1, 4).Draw(rt, "run")}
	})
	if depth >= 3 {
		return leafGen
	}
	nestedGen := rapid.Custom(func(rt *rapid.T) greenTreePlan {
		subGen := rapid.Deferred(func() *rapid.Generator[greenTreePlan] {
			return greenTreePlanGen(depth + 1)
		})
		return greenTreePlan{
			children: rapid.SliceOfN(subGen, 1, 4).Draw(rt, "children"),
		}
	})
	return rapid.OneOf(leafGen, nestedGen)
}

func emitGreenTreePlans(b *cst.Builder, nonEOFToks []token.Token, cursor *int, plans []greenTreePlan) {
	for _, p := range plans {
		if *cursor >= len(nonEOFToks) {
			return
		}
		if len(p.children) == 0 {
			end := min(*cursor+max(p.leafRun, 1), len(nonEOFToks))
			for *cursor < end {
				b.AddToken(nonEOFToks[*cursor])
				*cursor++
			}
			continue
		}
		b.StartNode(cst.KindError)
		emitGreenTreePlans(b, nonEOFToks, cursor, p.children)
		b.FinishNode()
	}
}

func TestRapidGreenLosslessBytesAndSpans(t *testing.T) {
	plansGen := rapid.SliceOfN(greenTreePlanGen(0), 0, 16)
	rapid.Check(t, func(rt *rapid.T) {
		src := rapid.SliceOfN(rapid.Byte(), 0, 256).Draw(rt, "src")
		plans := plansGen.Draw(rt, "plans")
		toks, _ := token.Lex(src, token.DefaultOptions())

		b := cst.NewBuilder(src)
		b.StartNode(cst.KindFile)
		// Group non-EOF tokens into arbitrary multi-level nested chunks via a
		// composable recursive plan to exercise GreenNode fullLen/leadTrim/trimEnd
		// precomputation without coupling draws to token indices.
		nonEOFToks := toks[:len(toks)-1]
		cursor := 0
		emitGreenTreePlans(b, nonEOFToks, &cursor, plans)
		for cursor < len(nonEOFToks) {
			b.AddToken(nonEOFToks[cursor])
			cursor++
		}
		b.AddToken(toks[len(toks)-1])
		root := b.FinishRoot()

		if root.FullLen() != len(src) {
			rt.Fatalf("FullLen() = %d, want %d", root.FullLen(), len(src))
		}
		if !bytes.Equal(root.Bytes(), src) {
			rt.Fatalf("Bytes() mismatch:\ngot:  %x\nwant: %x", root.Bytes(), src)
		}
		if root.Text() != string(src) {
			rt.Fatalf("Text() mismatch")
		}
	})
}
