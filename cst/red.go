package cst

import (
	"cmp"
	"iter"
	"slices"

	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/token"
)

// Trivia is a Red trivia piece pairing a GreenTrivia value with its exact
// byte-offset Span in a specific document root.
type Trivia struct {
	green  GreenTrivia
	offset int
}

// Kind returns the lexical TriviaKind of tr.
func (tr Trivia) Kind() token.TriviaKind {
	return tr.green.kind
}

// Text returns the raw verbatim text of tr.
func (tr Trivia) Text() string {
	return tr.green.text
}

// Span returns the half-open byte-offset Span of tr.
func (tr Trivia) Span() span.Span {
	return span.Span{Start: tr.offset, End: tr.offset + len(tr.green.text)}
}

// Token is a Red token cursor pairing a position-independent *GreenToken with
// its absolute byte offset and enclosing parent *Node.
type Token struct {
	green  *GreenToken
	offset int
	parent *nodeAnchor
}

// IsZero reports whether t is the zero Token value.
func (t Token) IsZero() bool {
	return t.green == nil
}

// Green returns the underlying position-independent *GreenToken.
func (t Token) Green() *GreenToken {
	return t.green
}

// Kind returns the lexical token.Kind of t.
func (t Token) Kind() token.Kind {
	if t.green == nil {
		return token.KindEOF
	}
	return t.green.kind
}

// Text returns t's raw token text (excluding Leading and Trailing trivia).
func (t Token) Text() string {
	if t.green == nil {
		return ""
	}
	return t.green.text
}

// Offset returns the byte offset where t's FullSpan begins (start of Leading
// trivia).
func (t Token) Offset() int {
	return t.offset
}

// FullSpan returns the byte Span enclosing t's Leading trivia, token text, and
// Trailing trivia.
func (t Token) FullSpan() span.Span {
	if t.green == nil {
		return span.At(t.offset)
	}
	return span.Span{Start: t.offset, End: t.offset + t.green.fullLen}
}

// Span returns the trivia-trimmed byte Span of t's substantive token text.
func (t Token) Span() span.Span {
	if t.green == nil {
		return span.At(t.offset)
	}
	start := t.offset + t.green.leadingLen
	return span.Span{Start: start, End: start + len(t.green.text)}
}

// Parent returns the enclosing Red Node of t, if any.
func (t Token) Parent() (Node, bool) {
	if t.parent == nil {
		return Node{}, false
	}
	return Node{anchor: t.parent}, true
}

// LeadingCount returns the number of Leading trivia items on t.
func (t Token) LeadingCount() int {
	if t.green == nil {
		return 0
	}
	return len(t.green.leading)
}

// TrailingCount returns the number of Trailing trivia items on t.
func (t Token) TrailingCount() int {
	if t.green == nil {
		return 0
	}
	return len(t.green.trailing)
}

// Leading yields all Leading Trivia items on t with their absolute byte Spans.
func (t Token) Leading() iter.Seq[Trivia] {
	return func(yield func(Trivia) bool) {
		if t.green == nil {
			return
		}
		off := t.offset
		for _, gtr := range t.green.leading {
			if !yield(Trivia{green: gtr, offset: off}) {
				return
			}
			off += len(gtr.text)
		}
	}
}

// Trailing yields all Trailing Trivia items on t with their absolute byte Spans.
func (t Token) Trailing() iter.Seq[Trivia] {
	return func(yield func(Trivia) bool) {
		if t.green == nil {
			return
		}
		off := t.offset + t.green.leadingLen + len(t.green.text)
		for _, gtr := range t.green.trailing {
			if !yield(Trivia{green: gtr, offset: off}) {
				return
			}
			off += len(gtr.text)
		}
	}
}

// LeadingSlice materializes all Leading Trivia items on t as a slice.
func (t Token) LeadingSlice() []Trivia {
	if t.green == nil || len(t.green.leading) == 0 {
		return nil
	}
	out := make([]Trivia, len(t.green.leading))
	off := t.offset
	for i, gtr := range t.green.leading {
		out[i] = Trivia{green: gtr, offset: off}
		off += len(gtr.text)
	}
	return out
}

// TrailingSlice materializes all Trailing Trivia items on t as a slice.
func (t Token) TrailingSlice() []Trivia {
	if t.green == nil || len(t.green.trailing) == 0 {
		return nil
	}
	out := make([]Trivia, len(t.green.trailing))
	off := t.offset + t.green.leadingLen + len(t.green.text)
	for i, gtr := range t.green.trailing {
		out[i] = Trivia{green: gtr, offset: off}
		off += len(gtr.text)
	}
	return out
}

// Element is a Red child union holding either a Red Node or a Red Token.
type Element struct {
	node *nodeAnchor
	tok  Token
}

// IsNode reports whether e holds a Red Node.
func (e Element) IsNode() bool {
	return e.node != nil
}

// IsToken reports whether e holds a Red Token.
func (e Element) IsToken() bool {
	return e.tok.green != nil
}

// AsNode returns the underlying Red Node if e.IsNode().
func (e Element) AsNode() (Node, bool) {
	if e.node == nil {
		return Node{}, false
	}
	return Node{anchor: e.node}, true
}

// AsToken returns the underlying Red Token if e.IsToken().
func (e Element) AsToken() (Token, bool) {
	if e.tok.green == nil {
		return Token{}, false
	}
	return e.tok, true
}

// FullSpan returns the trivia-inclusive byte Span of e.
func (e Element) FullSpan() span.Span {
	if e.node != nil {
		return (Node{anchor: e.node}).FullSpan()
	}
	return e.tok.FullSpan()
}

// Span returns the trivia-trimmed byte Span of e.
func (e Element) Span() span.Span {
	if e.node != nil {
		return (Node{anchor: e.node}).Span()
	}
	return e.tok.Span()
}

// FirstToken returns the first non-EOF Token inside e in O(depth).
func (e Element) FirstToken() (Token, bool) {
	if e.tok.green != nil {
		if e.tok.green.kind == token.KindEOF {
			return Token{}, false
		}
		return e.tok, true
	}
	if e.node != nil {
		return (Node{anchor: e.node}).FirstToken()
	}
	return Token{}, false
}

// LastToken returns the last non-EOF Token inside e in O(depth).
func (e Element) LastToken() (Token, bool) {
	if e.tok.green != nil {
		if e.tok.green.kind == token.KindEOF {
			return Token{}, false
		}
		return e.tok, true
	}
	if e.node != nil {
		return (Node{anchor: e.node}).LastToken()
	}
	return Token{}, false
}

type nodeAnchor struct {
	green        *GreenNode
	offset       int
	parent       *nodeAnchor
	childAnchors []*nodeAnchor
}

// Node is an immutable Red syntax cursor pairing a *GreenNode with its absolute
// byte offset and parent chain, pre-populating interior child anchors in a
// contiguous slab on root creation for zero-allocation, race-free navigation.
type Node struct {
	anchor *nodeAnchor
}

const maxPreallocatedRedNodes = 65536

// NewRoot constructs a Red root Node anchored at byte offset 0 over green.
func NewRoot(green *GreenNode) Node {
	if green == nil {
		return Node{}
	}
	totalNodes, totalPtrSlots, ok := countRedSlabBudget(green)
	if !ok {
		return Node{
			anchor: &nodeAnchor{
				green:  green,
				offset: 0,
			},
		}
	}
	anchorSlab := make([]nodeAnchor, totalNodes)
	var ptrSlab []*nodeAnchor
	if totalPtrSlots > 0 {
		ptrSlab = make([]*nodeAnchor, totalPtrSlots)
	}
	anchorPos := 1
	ptrPos := 0
	rootAnchor := &anchorSlab[0]
	*rootAnchor = nodeAnchor{
		green:  green,
		offset: 0,
	}
	populateRedSlab(rootAnchor, anchorSlab, &anchorPos, ptrSlab, &ptrPos)
	return Node{anchor: rootAnchor}
}

func countRedSlabBudget(gn *GreenNode) (nodes int, ptrSlots int, ok bool) {
	var walk func(n *GreenNode) bool
	walk = func(n *GreenNode) bool {
		nodes++
		if nodes > maxPreallocatedRedNodes {
			return false
		}
		if n.nodeChildCnt > 0 {
			ptrSlots += len(n.children)
			for _, ch := range n.children {
				if ch.node != nil {
					if !walk(ch.node) {
						return false
					}
				}
			}
		}
		return true
	}
	if !walk(gn) {
		return 0, 0, false
	}
	return nodes, ptrSlots, true
}

func populateRedSlab(
	cur *nodeAnchor,
	anchorSlab []nodeAnchor,
	anchorPos *int,
	ptrSlab []*nodeAnchor,
	ptrPos *int,
) {
	gn := cur.green
	if gn.nodeChildCnt == 0 {
		return
	}
	n := len(gn.children)
	pStart := *ptrPos
	pEnd := pStart + n
	*ptrPos = pEnd
	childPtrs := ptrSlab[pStart:pEnd:pEnd]
	cur.childAnchors = childPtrs

	base := cur.offset
	for i, ch := range gn.children {
		if ch.node == nil {
			continue
		}
		idx := *anchorPos
		*anchorPos = idx + 1
		child := &anchorSlab[idx]
		*child = nodeAnchor{
			green:  ch.node,
			offset: base + gn.relOffsets[i],
			parent: cur,
		}
		childPtrs[i] = child
		populateRedSlab(child, anchorSlab, anchorPos, ptrSlab, ptrPos)
	}
}

func (a *nodeAnchor) childElement(i int) Element {
	ch := a.green.children[i]
	off := a.offset + a.green.relOffsets[i]
	if ch.tok != nil {
		return Element{
			tok: Token{
				green:  ch.tok,
				offset: off,
				parent: a,
			},
		}
	}
	if a.childAnchors != nil {
		return Element{node: a.childAnchors[i]}
	}
	return Element{
		node: &nodeAnchor{
			green:  ch.node,
			offset: off,
			parent: a,
		},
	}
}

// Equal reports whether n and other point to the same CST node at the same
// byte offset.
func (n Node) Equal(other Node) bool {
	if n.anchor == other.anchor {
		return true
	}
	if n.anchor == nil || other.anchor == nil {
		return false
	}
	return n.anchor.green == other.anchor.green && n.anchor.offset == other.anchor.offset
}

// IsZero reports whether n is the zero Node value.
func (n Node) IsZero() bool {
	return n.anchor == nil
}

// Green returns the underlying position-independent *GreenNode.
func (n Node) Green() *GreenNode {
	if n.anchor == nil {
		return nil
	}
	return n.anchor.green
}

// Kind returns n's NodeKind (or KindInvalid if n.IsZero()).
func (n Node) Kind() NodeKind {
	if n.anchor == nil {
		return KindInvalid
	}
	return n.anchor.green.kind
}

// Offset returns the byte offset where n's FullSpan begins.
func (n Node) Offset() int {
	if n.anchor == nil {
		return 0
	}
	return n.anchor.offset
}

// FullSpan returns the trivia-inclusive byte Span of n in O(1).
func (n Node) FullSpan() span.Span {
	if n.anchor == nil {
		return span.Span{}
	}
	return span.Span{
		Start: n.anchor.offset,
		End:   n.anchor.offset + n.anchor.green.fullLen,
	}
}

// Span returns the trivia-trimmed byte Span of n (from the first non-EOF
// descendant token's start to the last non-EOF descendant token's end) in O(1).
func (n Node) Span() span.Span {
	if n.anchor == nil {
		return span.Span{}
	}
	return span.Span{
		Start: n.anchor.offset + n.anchor.green.leadTrim,
		End:   n.anchor.offset + n.anchor.green.trimEnd,
	}
}

// Parent returns n's enclosing parent Node, or (Node{}, false) at the root.
func (n Node) Parent() (Node, bool) {
	if n.anchor == nil || n.anchor.parent == nil {
		return Node{}, false
	}
	return Node{anchor: n.anchor.parent}, true
}

// Ancestors yields n followed by each enclosing Parent up to the root.
func (n Node) Ancestors() iter.Seq[Node] {
	return func(yield func(Node) bool) {
		for cur := n; !cur.IsZero(); {
			if !yield(cur) {
				return
			}
			parent, ok := cur.Parent()
			if !ok {
				return
			}
			cur = parent
		}
	}
}

// NumChildren returns the number of direct child elements of n.
func (n Node) NumChildren() int {
	if n.anchor == nil {
		return 0
	}
	return len(n.anchor.green.children)
}

// Child returns the i-th direct Red Element of n.
func (n Node) Child(i int) Element {
	if n.anchor == nil {
		panic("cst.Node.Child: zero Node")
	}
	return n.anchor.childElement(i)
}

// Children yields all direct Red Elements of n in source order.
func (n Node) Children() iter.Seq[Element] {
	return func(yield func(Element) bool) {
		if n.anchor == nil {
			return
		}
		for i := range n.anchor.green.children {
			if !yield(n.anchor.childElement(i)) {
				return
			}
		}
	}
}

// ChildNodes yields all direct interior Red Node children of n in source order.
func (n Node) ChildNodes() iter.Seq[Node] {
	return func(yield func(Node) bool) {
		if n.anchor == nil {
			return
		}
		for i, ch := range n.anchor.green.children {
			if ch.node == nil {
				continue
			}
			elem := n.anchor.childElement(i)
			if !yield(Node{anchor: elem.node}) {
				return
			}
		}
	}
}

// ChildTokens yields all direct Red Token children of n in source order.
func (n Node) ChildTokens() iter.Seq[Token] {
	return func(yield func(Token) bool) {
		if n.anchor == nil {
			return
		}
		for i, ch := range n.anchor.green.children {
			if ch.tok == nil {
				continue
			}
			if !yield(n.anchor.childElement(i).tok) {
				return
			}
		}
	}
}

// FirstChildNode returns the first direct child Node matching kind.
func (n Node) FirstChildNode(kind NodeKind) (Node, bool) {
	if n.anchor == nil {
		return Node{}, false
	}
	for i, ch := range n.anchor.green.children {
		if ch.node != nil && ch.node.kind == kind {
			return Node{anchor: n.anchor.childElement(i).node}, true
		}
	}
	return Node{}, false
}

// FirstChildToken returns the first direct child Token matching kind.
func (n Node) FirstChildToken(kind token.Kind) (Token, bool) {
	if n.anchor == nil {
		return Token{}, false
	}
	for i, ch := range n.anchor.green.children {
		if ch.tok != nil && ch.tok.kind == kind {
			return n.anchor.childElement(i).tok, true
		}
	}
	return Token{}, false
}

// FirstToken returns the first non-EOF descendant Token under n in O(depth).
func (n Node) FirstToken() (Token, bool) {
	if n.anchor == nil {
		return Token{}, false
	}
	return firstNonEOFToken(n.anchor)
}

func firstNonEOFToken(a *nodeAnchor) (Token, bool) {
	for i := range a.green.children {
		el := a.childElement(i)
		if el.tok.green != nil {
			if el.tok.green.kind == token.KindEOF {
				continue
			}
			return el.tok, true
		}
		if tok, ok := firstNonEOFToken(el.node); ok {
			return tok, true
		}
	}
	return Token{}, false
}

// LastToken returns the last non-EOF descendant Token under n in O(depth).
func (n Node) LastToken() (Token, bool) {
	if n.anchor == nil {
		return Token{}, false
	}
	return lastNonEOFToken(n.anchor)
}

func lastNonEOFToken(a *nodeAnchor) (Token, bool) {
	for i := len(a.green.children) - 1; i >= 0; i-- {
		el := a.childElement(i)
		if el.tok.green != nil {
			if el.tok.green.kind == token.KindEOF {
				continue
			}
			return el.tok, true
		}
		if tok, ok := lastNonEOFToken(el.node); ok {
			return tok, true
		}
	}
	return Token{}, false
}

// Tokens yields every descendant Red Token under n in depth-first pre-order.
func (n Node) Tokens() iter.Seq[Token] {
	return func(yield func(Token) bool) {
		if n.anchor == nil {
			return
		}
		walkTokens(n.anchor, yield)
	}
}

func walkTokens(a *nodeAnchor, yield func(Token) bool) bool {
	for i := range a.green.children {
		el := a.childElement(i)
		if el.tok.green != nil {
			if !yield(el.tok) {
				return false
			}
			continue
		}
		if !walkTokens(el.node, yield) {
			return false
		}
	}
	return true
}

// TokenAtOffset finds the descendant Red Token whose FullSpan contains offset
// (returning the terminal zero-width token at n.FullSpan().End when
// offset == n.FullSpan().End). Returns (Token{}, false) if offset lies outside
// [n.FullSpan().Start, n.FullSpan().End] or n contains no tokens.
func (n Node) TokenAtOffset(offset int) (Token, bool) {
	if n.anchor == nil {
		return Token{}, false
	}
	full := n.FullSpan()
	if offset < full.Start || offset > full.End {
		return Token{}, false
	}
	return findTokenAtOffset(n.anchor, offset)
}

func findTokenAtOffset(a *nodeAnchor, offset int) (Token, bool) {
	count := len(a.green.children)
	if count == 0 {
		return Token{}, false
	}

	relOffsets := a.green.relOffsets
	relTarget := offset - a.offset
	pos, found := slices.BinarySearchFunc(relOffsets, relTarget, cmp.Compare)
	idx := pos
	if !found {
		idx = pos - 1
	}
	if idx < 0 {
		idx = 0
	}
	// Skip forward over any 0-length non-final children starting at offset so
	// offset < FullSpan.End lands on the non-empty token covering offset, while
	// offset == FullSpan.End reaches the terminal KindEOF token.
	for idx+1 < count && relOffsets[idx+1] <= relTarget {
		idx++
	}

	for ; idx >= 0; idx-- {
		el := a.childElement(idx)
		fs := el.FullSpan()
		if offset < fs.Start || offset > fs.End {
			continue
		}
		if el.tok.green != nil {
			return el.tok, true
		}
		if tok, ok := findTokenAtOffset(el.node, offset); ok {
			return tok, true
		}
	}
	return Token{}, false
}
