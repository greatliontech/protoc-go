package cst_test

import (
	"slices"
	"testing"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/token"
	"pgregory.net/rapid"
)

func buildSampleRedTree(tb interface{ Helper() }, src []byte) cst.Node {
	tb.Helper()
	toks, _ := token.Lex(src, token.DefaultOptions())
	b := cst.NewBuilder(src)
	b.StartNode(cst.KindFile)
	// Wrap pairs of non-EOF tokens into interior nodes to test multi-depth Red cursors.
	i := 0
	for i+1 < len(toks) {
		b.StartNode(cst.KindOptionAssign)
		b.AddToken(toks[i])
		i++
		if i+1 < len(toks) {
			b.AddToken(toks[i])
			i++
		}
		b.FinishNode()
	}
	b.AddToken(toks[len(toks)-1]) // KindEOF
	return cst.NewRoot(b.FinishRoot())
}

func TestRedZeroValuesAndNavigation(t *testing.T) {
	if !cst.NewRoot(nil).IsZero() {
		t.Fatal("NewRoot(nil) should be zero")
	}

	var zeroNode cst.Node
	if !zeroNode.IsZero() || zeroNode.Green() != nil || zeroNode.Kind() != cst.KindInvalid {
		t.Fatalf("unexpected zeroNode: %+v", zeroNode)
	}
	if zeroNode.Offset() != 0 || zeroNode.FullSpan() != (span.Span{}) || zeroNode.Span() != (span.Span{}) {
		t.Fatalf("unexpected zeroNode spans: %v %v", zeroNode.FullSpan(), zeroNode.Span())
	}
	if _, ok := zeroNode.Parent(); ok {
		t.Fatal("zeroNode.Parent() returned true")
	}
	if zeroNode.NumChildren() != 0 {
		t.Fatalf("zeroNode.NumChildren() = %d", zeroNode.NumChildren())
	}
	if !zeroNode.Equal(cst.Node{}) {
		t.Fatal("zeroNode.Equal(cst.Node{}) = false")
	}
	if _, ok := zeroNode.FirstChildNode(cst.KindFile); ok {
		t.Fatal("zeroNode.FirstChildNode returned true")
	}
	if _, ok := zeroNode.FirstChildToken(token.KindIdent); ok {
		t.Fatal("zeroNode.FirstChildToken returned true")
	}
	if _, ok := zeroNode.TokenAtOffset(0); ok {
		t.Fatal("zeroNode.TokenAtOffset returned true")
	}
	for range zeroNode.Children() {
		t.Fatal("zeroNode.Children yielded element")
	}
	for range zeroNode.ChildNodes() {
		t.Fatal("zeroNode.ChildNodes yielded node")
	}
	for range zeroNode.ChildTokens() {
		t.Fatal("zeroNode.ChildTokens yielded token")
	}
	for range zeroNode.Tokens() {
		t.Fatal("zeroNode.Tokens yielded token")
	}
	for range zeroNode.Ancestors() {
		t.Fatal("zeroNode.Ancestors yielded node")
	}

	defer func() {
		if recover() == nil {
			t.Fatal("zeroNode.Child(0) did not panic")
		}
	}()
	_ = zeroNode.Child(0)
}

func TestRedTokenAndElementZeroValues(t *testing.T) {
	var zt cst.Token
	if !zt.IsZero() || zt.Green() != nil || zt.Kind() != token.KindEOF || zt.Text() != "" {
		t.Fatalf("unexpected zero Token: %+v", zt)
	}
	if zt.Offset() != 0 || zt.FullSpan() != span.At(0) || zt.Span() != span.At(0) {
		t.Fatalf("unexpected zero Token spans")
	}
	if _, ok := zt.Parent(); ok {
		t.Fatal("zero Token.Parent() returned true")
	}
	if zt.LeadingCount() != 0 || zt.TrailingCount() != 0 || zt.LeadingSlice() != nil || zt.TrailingSlice() != nil {
		t.Fatal("zero Token trivia counts/slices non-empty")
	}
	for range zt.Leading() {
		t.Fatal("zero Token.Leading yielded")
	}
	for range zt.Trailing() {
		t.Fatal("zero Token.Trailing yielded")
	}

	var ze cst.Element
	if ze.IsNode() || ze.IsToken() || ze.FullSpan() != span.At(0) || ze.Span() != span.At(0) {
		t.Fatalf("unexpected zero Element: %+v", ze)
	}
	if _, ok := ze.AsNode(); ok {
		t.Fatal("zero Element.AsNode returned true")
	}
	if _, ok := ze.AsToken(); ok {
		t.Fatal("zero Element.AsToken returned true")
	}
}

func TestRedSpansAncestorsIteratorsAndEquality(t *testing.T) {
	src := []byte("  /*a*/ syntax = \"proto3\"; // eol\n// eof\n")
	root := buildSampleRedTree(t, src)

	if root.Equal(cst.Node{}) || (cst.Node{}).Equal(root) {
		t.Fatal("non-zero root matched zero Node")
	}
	rootCopy := cst.NewRoot(root.Green())
	if !root.Equal(rootCopy) {
		t.Fatal("distinct Red roots over identical GreenNode at offset 0 should be Equal")
	}

	// Trimmed Span of root goes from 's' of "syntax" to ';' (excluding leading & trailing trivia).
	wantTrim := span.Span{Start: 8, End: 26}
	if root.Span() != wantTrim {
		t.Fatalf("root.Span() = %v (%q), want %v (%q)", root.Span(), src[root.Span().Start:root.Span().End], wantTrim, src[wantTrim.Start:wantTrim.End])
	}
	if root.FullSpan() != (span.Span{Start: 0, End: len(src)}) {
		t.Fatalf("root.FullSpan() = %v, want [0,%d)", root.FullSpan(), len(src))
	}

	firstChild, ok := root.FirstChildNode(cst.KindOptionAssign)
	if !ok {
		t.Fatal("FirstChildNode(KindOptionAssign) failed")
	}
	if _, ok := root.FirstChildNode(cst.KindServiceDecl); ok {
		t.Fatal("FirstChildNode(KindServiceDecl) unexpectedly succeeded")
	}
	eofChild, ok := root.FirstChildToken(token.KindEOF)
	if !ok || eofChild.Text() != "" {
		t.Fatalf("FirstChildToken(KindEOF) = %+v, %v", eofChild, ok)
	}
	if _, ok := root.FirstChildToken(token.KindInt); ok {
		t.Fatal("FirstChildToken(KindInt) unexpectedly succeeded")
	}

	synTok, ok := firstChild.FirstChildToken(token.KindIdent)
	if !ok || synTok.Text() != "syntax" {
		t.Fatalf("FirstChildToken(KindIdent) = %q, %v", synTok.Text(), ok)
	}
	pNode, ok := synTok.Parent()
	if !ok || !pNode.Equal(firstChild) {
		t.Fatalf("synTok.Parent() = %v, want firstChild", pNode)
	}

	var ancestorKinds []cst.NodeKind
	for anc := range pNode.Ancestors() {
		ancestorKinds = append(ancestorKinds, anc.Kind())
	}
	wantAnc := []cst.NodeKind{cst.KindOptionAssign, cst.KindFile}
	if !slices.Equal(ancestorKinds, wantAnc) {
		t.Fatalf("Ancestors = %v, want %v", ancestorKinds, wantAnc)
	}

	// Test early break on all iterators so range-func break paths are exercised.
	for range pNode.Ancestors() {
		break
	}
	for range root.Children() {
		break
	}
	for range root.ChildNodes() {
		break
	}
	for range root.ChildTokens() {
		break
	}
	for range root.Tokens() {
		break
	}
	for range synTok.Leading() {
		break
	}
	semiTok, _ := root.TokenAtOffset(25)
	for range semiTok.Trailing() {
		break
	}

	// Verify Trivia spans on Leading and Trailing match src slices verbatim.
	for _, tr := range synTok.LeadingSlice() {
		got := string(src[tr.Span().Start:tr.Span().End])
		if got != tr.Text() {
			t.Fatalf("leading trivia span text = %q, want %q", got, tr.Text())
		}
	}
	for _, tr := range semiTok.TrailingSlice() {
		got := string(src[tr.Span().Start:tr.Span().End])
		if got != tr.Text() {
			t.Fatalf("trailing trivia span text = %q, want %q", got, tr.Text())
		}
	}
}

func TestTokenAtOffsetEdgeCasesAndSyntheticTrees(t *testing.T) {
	// Empty GreenNode with zero tokens.
	emptyRoot := cst.NewRoot(cst.NewGreenNode(cst.KindFile, nil))
	if _, ok := emptyRoot.TokenAtOffset(0); ok {
		t.Fatal("expected empty root TokenAtOffset(0) to return false")
	}
	if _, ok := emptyRoot.FirstToken(); ok {
		t.Fatal("expected empty root FirstToken() to return false")
	}
	if _, ok := emptyRoot.LastToken(); ok {
		t.Fatal("expected empty root LastToken() to return false")
	}
	var zeroNode cst.Node
	if _, ok := zeroNode.FirstToken(); ok {
		t.Fatal("expected zero Node FirstToken() to return false")
	}
	if _, ok := zeroNode.LastToken(); ok {
		t.Fatal("expected zero Node LastToken() to return false")
	}
	var zeroElem cst.Element
	if _, ok := zeroElem.FirstToken(); ok || func() bool { _, ok2 := zeroElem.LastToken(); return ok2 }() {
		t.Fatal("expected zero Element FirstToken/LastToken to return false")
	}

	sampleSrc := []byte("syntax = \"proto3\";\nmessage Box { int32 id = 1; }\n")
	sampleRoot := buildSampleRedTree(t, sampleSrc)
	ft, okF := sampleRoot.FirstToken()
	lt, okL := sampleRoot.LastToken()
	if !okF || ft.Text() != "syntax" {
		t.Fatalf("FirstToken = (%q, %v), want (\"syntax\", true)", ft.Text(), okF)
	}
	if !okL || lt.Text() != "}" {
		t.Fatalf("LastToken = (%q, %v), want (\"}\", true)", lt.Text(), okL)
	}
	firstElem := sampleRoot.Child(0)
	if eft, ok := firstElem.FirstToken(); !ok || eft.Text() != "syntax" {
		t.Fatalf("Element.FirstToken = (%q, %v), want \"syntax\"", eft.Text(), ok)
	}
	if elt, ok := firstElem.LastToken(); !ok || elt.Text() != "=" {
		t.Fatalf("Element.LastToken = (%q, %v), want \"=\"", elt.Text(), ok)
	}
	eofElem := sampleRoot.Child(sampleRoot.NumChildren() - 1)
	if _, ok := eofElem.FirstToken(); ok {
		t.Fatal("EOF Element.FirstToken unexpectedly returned true")
	}
	if _, ok := eofElem.LastToken(); ok {
		t.Fatal("EOF Element.LastToken unexpectedly returned true")
	}

	// Synthetic tree with trailing 0-length interior GreenNode and no KindEOF.
	tokA := cst.NewGreenToken(token.KindIdent, "abc", nil, nil)
	emptySub := cst.NewGreenNode(cst.KindEmptyDecl, nil)
	synRoot := cst.NewRoot(cst.NewGreenNode(cst.KindFile, []cst.GreenElement{
		cst.NodeElement(emptySub),
		cst.TokenElement(tokA),
		cst.NodeElement(emptySub),
	}))
	if _, ok := synRoot.TokenAtOffset(-1); ok {
		t.Fatal("TokenAtOffset(-1) returned true")
	}
	if _, ok := synRoot.TokenAtOffset(4); ok {
		t.Fatal("TokenAtOffset(4) returned true")
	}
	for off := 0; off <= 3; off++ {
		got, ok := synRoot.TokenAtOffset(off)
		if !ok || got.Text() != "abc" {
			t.Fatalf("TokenAtOffset(%d) = (%q, %v), want (\"abc\", true)", off, got.Text(), ok)
		}
	}
}

func TestRapidTokenAtOffsetCoversEveryByte(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		src := rapid.SliceOfN(rapid.Byte(), 0, 200).Draw(rt, "src")
		root := buildSampleRedTree(rt, src)

		var allToks []cst.Token
		cursor := 0
		for tok := range root.Tokens() {
			fs := tok.FullSpan()
			if fs.Start != cursor {
				rt.Fatalf("token FullSpan gap/overlap: got Start=%d, want %d", fs.Start, cursor)
			}
			cursor = fs.End
			allToks = append(allToks, tok)
		}
		if cursor != len(src) {
			rt.Fatalf("tokens ended at %d, want %d", cursor, len(src))
		}

		for off := 0; off <= len(src); off++ {
			tok, ok := root.TokenAtOffset(off)
			if !ok {
				rt.Fatalf("TokenAtOffset(%d) returned false on len=%d", off, len(src))
			}
			fs := tok.FullSpan()
			if off < len(src) {
				if !fs.ContainsOffset(off) {
					rt.Fatalf("TokenAtOffset(%d) returned token with FullSpan %v not containing %d", off, fs, off)
				}
			} else {
				if fs.End != len(src) {
					rt.Fatalf("TokenAtOffset(len=%d) returned token ending at %d", len(src), fs.End)
				}
			}
		}
	})
}
